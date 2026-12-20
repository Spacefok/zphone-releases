//go:build !zphone_client

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	M "github.com/metacubex/sing/common/metadata"
	"github.com/metacubex/sing/protocol/socks"
	"github.com/quic-go/quic-go"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const cookie = 0x2112a442

func runLab(p profile) {
	if p.Role == "pulse-check" || p.Role == "reflex-check" {
		mode := 4
		if p.Role == "reflex-check" {
			mode = 5
		}
		if err := echoRun(mode, 560); err != nil {
			fmt.Printf("FAILED mode=%d type=%T\n", mode, err)
			os.Exit(1)
		}
		return
	}
	if p.Role == "echo-check" {
		if !echoCheck(p.Rounds) {
			os.Exit(1)
		}
		return
	}
	echoQA := p.Role == "echo-qa" && p.VoiceQA && len(p.Allowed) == 1
	if echoQA {
		p.Role = "server"
	}
	roaming := p.Role == "roaming-qa" && p.VoiceQA && len(p.Allowed) == 1
	if roaming {
		p.Role = "server"
	}
	if p.Role == "voicecheck" {
		if !voiceCheck(p) {
			os.Exit(1)
		}
		return
	}
	if p.Role == "device" {
		if !deviceCheck(p) {
			os.Exit(1)
		}
		return
	}
	if p.Role == "awg" || p.Role == "core" {
		if !probe(p, nil) {
			os.Exit(1)
		}
		return
	}
	cfg, err := p.secure()
	if err != nil {
		os.Exit(2)
	}
	if p.Role == "server" {
		if echoQA {
			if serveEchoQA(p, cfg) != nil {
				os.Exit(3)
			}
			return
		}
		if roaming {
			if serveRoamingQA(p, cfg) != nil {
				os.Exit(3)
			}
			return
		}
		var observers []func(*quic.Conn)
		if p.VoiceQA {
			observers = append(observers, watchPath)
		}
		if serve(p, cfg, observers...) != nil {
			os.Exit(3)
		}
		return
	}
	if !probe(p, cfg) {
		os.Exit(1)
	}
}

// Keep one UDP association across Android route changes. Only issue anonymous
// STUN bindings, require the FIN exit, never record addresses or voice.
func voiceCheck(p profile) bool {
	if len(p.UDP) != 1 || p.Rounds < 1 || p.Rounds > 240 {
		return false
	}
	remote, err := net.ResolveUDPAddr("udp4", p.UDP[0])
	if err != nil || remote.Port != 19302 {
		return false
	}
	c, err := net.DialUDP("udp4", nil, remote)
	if err != nil {
		return false
	}
	defer c.Close()
	start := time.Now()
	var buf [2048]byte
	var last uint16
	ok, changes := 0, 0
	for i := 0; i < p.Rounds; i++ {
		time.Sleep(time.Until(start.Add(time.Duration(i) * 2 * time.Second)))
		req := binding()
		c.SetDeadline(time.Now().Add(1800 * time.Millisecond))
		_, err = c.Write(req)
		n := 0
		var ip string
		for err == nil {
			n, err = c.Read(buf[:])
			if err == nil {
				if addr, parseErr := mapped(req, buf[:n]); parseErr == nil {
					ip = addr
					break
				}
			}
		}
		if err != nil || !p.exit(ip) {
			fmt.Println("miss", i)
			continue
		}
		ok++
		for pos := 20; pos+4 <= n; {
			attr := binary.BigEndian.Uint16(buf[pos:])
			length := int(binary.BigEndian.Uint16(buf[pos+2:]))
			if pos+4+length > n {
				break
			}
			if attr == 0x20 && length == 8 && buf[pos+5] == 1 {
				token := binary.BigEndian.Uint16(buf[pos+6:])
				if last != 0 && token != last {
					changes++
				}
				last = token
				break
			}
			pos += 4 + (length+3)&^3
		}
		if i%15 == 0 {
			fmt.Println("verified", i+1, ok, "mapping changes", changes)
		}
	}
	fmt.Println("total", p.Rounds, "responses", ok, "mapping changes", changes)
	return ok == p.Rounds
}

var sessionSequence atomic.Uint64

// Compare the peer in RAM; never write a subscriber address to the lab log.
func watchPath(c *quic.Conn) {
	id := sessionSequence.Add(1)
	initial := c.RemoteAddr().(*net.UDPAddr).AddrPort()
	prev := initial
	fmt.Println("QA_CONNECTED", id)
	if c.ConnectionState().TLS.NegotiatedProtocol == reflexALPN {
		fmt.Println("QA_REFLEX", id)
	} else if c.ConnectionState().TLS.NegotiatedProtocol == echoALPN {
		fmt.Println("QA_ECHO", id)
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-c.Context().Done():
			fmt.Println("QA_END", id)
			return
		case <-tick.C:
			curr := c.RemoteAddr().(*net.UDPAddr).AddrPort()
			if curr == prev {
				continue
			}
			if curr.Addr() == prev.Addr() {
				fmt.Println("QA_NEW_PORT", id)
			} else if curr.Addr() == initial.Addr() {
				fmt.Println("QA_RETURN_IP", id)
			} else {
				fmt.Println("QA_NEW_IP", id)
			}
			prev = curr
		}
	}
}

// Runs as the Android shell UID through the QA VpnService, never via a PC proxy.
func deviceCheck(p profile) bool {
	start := time.Now()
	tr := &http.Transport{DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 5 * time.Second}
	res, err := client.Get("https://1.1.1.1/cdn-cgi/trace")
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			fmt.Println("FAIL timeout")
		} else if errors.Is(err, io.EOF) {
			fmt.Println("FAIL eof")
		} else {
			fmt.Println("FAIL connection")
		}
		return false
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8192))
	if err != nil || res.StatusCode != 200 {
		fmt.Println("FAIL http")
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "ip=") && p.exit(strings.TrimSpace(line[3:])) {
			fmt.Println("FIN", time.Since(start).Milliseconds())
			return true
		}
	}
	fmt.Println("FAIL exit")
	return false
}

var urls = []string{"", "https://1.1.1.1/cdn-cgi/trace", "https://www.google.com/generate_204", "https://www.youtube.com/generate_204", "https://discord.com/api/v10/gateway", "", "https://speed.cloudflare.com/__down?bytes=1000000"}
var labels = []string{"", "trace", "google", "youtube", "discord", "stun", "speed"}

func binding() []byte {
	b := make([]byte, 20)
	binary.BigEndian.PutUint16(b, 1)
	binary.BigEndian.PutUint32(b[4:], cookie)
	rand.Read(b[8:])
	return b
}

// RFC 8489 Binding success and XOR-MAPPED-ADDRESS for the IPv4 test path.
func mapped(req, b []byte) (string, error) {
	bad := errors.New("invalid STUN reply")
	if len(req) != 20 || len(b) < 20 || binary.BigEndian.Uint16(b) != 0x0101 ||
		int(binary.BigEndian.Uint16(b[2:])) != len(b)-20 || !bytes.Equal(req[4:], b[4:20]) {
		return "", bad
	}
	for pos := 20; pos+4 <= len(b); {
		a := binary.BigEndian.Uint16(b[pos:])
		n := int(binary.BigEndian.Uint16(b[pos+2:]))
		pos += 4
		if pos+n > len(b) {
			return "", bad
		}
		if a == 0x20 && n == 8 && b[pos+1] == 1 {
			var v [4]byte
			binary.BigEndian.PutUint32(v[:], binary.BigEndian.Uint32(b[pos+4:])^cookie)
			return netip.AddrFrom4(v).String(), nil
		}
		pos += (n + 3) &^ 3
	}
	return "", bad
}

type result struct {
	Round           int
	Target          string
	HandshakeMS     int64
	Group           string
	Bytes           int
	OpenMS, TotalMS int64
	Status          int
	Exit            bool
	Replies         int
	Error           string
}

func (p profile) exit(ip string) bool {
	for _, e := range p.Exits {
		if ip == e {
			return true
		}
	}
	return false
}

func local(p profile, op byte, dst M.Socksaddr) (net.Conn, M.Socksaddr, error) {
	c, err := net.DialTimeout("tcp4", p.Listen, setup)
	if err != nil {
		return nil, M.Socksaddr{}, err
	}
	c.SetDeadline(time.Now().Add(14 * time.Second))
	name := ""
	if p.Password != "" {
		name = "zphone"
	}
	resp, err := socks.ClientHandshake5(c, op, dst, name, p.Password)
	if err != nil {
		c.Close()
		return nil, M.Socksaddr{}, err
	}
	return c, resp.Bind, nil
}
func testUDP(p profile, r *result) error {
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer u.Close()
	ctrl, bind, err := local(p, udp, M.SocksaddrFromNet(u.LocalAddr()))
	if err != nil {
		return err
	}
	defer ctrl.Close()
	dst := M.ParseSocksaddr(p.UDP[0])
	peer := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(bind.Port)}
	for i := 0; i < 5; i++ {
		req := binding()
		payload, err := udpPacket(dst, req)
		if err != nil {
			return err
		}
		if _, err = u.WriteToUDP(payload, peer); err != nil {
			return err
		}
		u.SetReadDeadline(time.Now().Add(4 * time.Second))
		buf := make([]byte, 2048)
		n, src, err := u.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		target, b, err := parsePacket(buf[:n])
		if err != nil || src.Port != peer.Port || target != dst {
			return errors.New("unexpected UDP peer")
		}
		ip, err := mapped(req, b)
		if err != nil {
			return err
		}
		if !p.exit(ip) {
			return errors.New("wrong UDP exit")
		}
		r.Replies++
	}
	r.Exit = true
	return nil
}
func check(p profile, id int, r *result) error {
	if id == 5 {
		return testUDP(p, r)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	i := id - 1
	if id == 6 {
		i = 4
	}
	c, _, err := local(p, tcp, M.ParseSocksaddr(p.TCP[i]))
	if err != nil {
		return err
	}
	defer c.Close()
	r.OpenMS = time.Since(start).Milliseconds()
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
		return c, nil
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, "GET", urls[id], nil)
	if err != nil {
		return err
	}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	r.Status = res.StatusCode
	if id == 6 {
		n, err := io.Copy(io.Discard, io.LimitReader(res.Body, 1000001))
		r.Bytes = int(n)
		if err != nil || n != 1000000 || r.Status != 200 {
			return errors.New("short response")
		}
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 65536))
	if err != nil {
		return err
	}
	if id == 1 {
		for _, l := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(l, "ip=") {
				r.Exit = p.exit(strings.TrimSpace(l[3:]))
			}
		}
		if !r.Exit {
			return errors.New("wrong HTTPS exit")
		}
	}
	if id == 4 {
		var gateway struct{ URL string }
		if json.Unmarshal(data, &gateway) != nil || !strings.HasPrefix(gateway.URL, "wss://") {
			return errors.New("gateway unavailable")
		}
	}
	if (id == 2 || id == 3) && r.Status != 204 {
		return errors.New("expected HTTP 204")
	}
	if (id == 1 || id == 4) && r.Status != 200 {
		return errors.New("expected HTTP 200")
	}
	return nil
}

func probe(p profile, cfg *tls.Config) bool {
	if len(p.TCP) != 5 || len(p.UDP) != 1 {
		return false
	}
	c := &client{addr: p.Addr, cfg: cfg}
	defer c.close()
	if p.Role == "denied" {
		_, _, err := c.open(tcp, M.ParseSocksaddr(p.TCP[0]))
		var te *quic.TransportError
		rejected := errors.As(err, &te) && te.Remote && te.ErrorCode >= 0x100 && te.ErrorCode < 0x200
		fmt.Println("mTLS peer denied:", rejected)
		return rejected
	}
	if p.Role != "awg" && p.Role != "core" {
		l, err := c.listen("127.0.0.1:0", p.Password)
		if err != nil {
			return false
		}
		defer l.Close()
		p.Listen = l.Addr().String()
	}
	good := true
	enc := json.NewEncoder(os.Stdout)
	for n := 1; n <= p.Rounds; n++ {
		for id := 1; id <= 6; id++ {
			r := result{Round: n, Target: labels[id]}
			start := time.Now()
			if err := check(p, id, &r); err != nil {
				good = false
				r.Error = fmt.Sprintf("%T", err)
				for _, word := range []string{"timeout", "EOF", "certificate", "wrong UDP exit", "wrong HTTPS exit", "STUN", "reset", "gateway unavailable", "refused", "short response", "unexpected UDP peer", "rejected"} {
					if strings.Contains(err.Error(), word) {
						r.Error = word
						break
					}
				}
			}
			r.TotalMS = time.Since(start).Milliseconds()
			c.mu.Lock()
			r.Group = c.group
			r.HandshakeMS = c.handshake.Milliseconds()
			if r.Error != "" && c.lastDial != "" {
				r.Error = c.lastDial
			}
			c.mu.Unlock()
			enc.Encode(r)
			if id == 1 && !r.Exit {
				return false
			}
			if p.Group == "classic" {
				break
			}
		}
	}
	return good
}
