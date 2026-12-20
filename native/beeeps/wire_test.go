//go:build !zphone_client

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	M "github.com/metacubex/sing/common/metadata"
	"github.com/quic-go/quic-go"
	"io"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestPublicIPv4(t *testing.T) {
	for _, s := range []string{"::ffff:1.1.1.1", "1.1.1.1"} {
		if !public(netip.MustParseAddr(s)) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"::ffff:10.1.2.3", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "100.64.0.1", "::1", "192.168.10.1"} {
		if public(netip.MustParseAddr(s)) {
			t.Fatal(s)
		}
	}
}

func TestSTUN(t *testing.T) {
	req := binding()
	b := append(append([]byte{}, req...), 0, 32, 0, 8, 0, 1, 1, 1, 0, 0, 0, 0)
	b[0] = 1
	b[3] = 12
	binary.BigEndian.PutUint32(b[28:], 0xc0000201^cookie)
	if ip, err := mapped(req, b); err != nil || ip != "192.0.2.1" {
		t.Fatal(ip, err)
	}
	for _, at := range []int{0, 2, 4, 10, 23, 25} {
		b[at] ^= 1
		if _, e := mapped(req, b); e == nil {
			t.Fatal("invalid STUN", at)
		}
		b[at] ^= 1
	}
}

func identity(t *testing.T) profile {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(17), DNSNames: []string{"test.invalid"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := x509.MarshalPKCS8PrivateKey(key)
	fp := sha256.Sum256(der)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return profile{CA: cert, Cert: cert, Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})), ServerName: "test.invalid", Password: "random-local-test-only", Allowed: []string{hex.EncodeToString(fp[:])}}
}
func TestPolicy(t *testing.T) {
	p := identity(t)
	p.Role = "client"
	p.Group = "classic"
	if _, err := p.secure(); err == nil {
		t.Fatal("classical downgrade")
	}
	p.TCP = []string{"127.0.0.1:99"}
	for _, dst := range []string{"127.0.0.1:99", "1.1.1.1:443"} {
		if _, err := p.dial(t.Context(), tcp, M.ParseSocksaddr(dst)); err != blocked {
			t.Fatal(dst)
		}
	}
	if _, _, err := parsePacket([]byte{0, 0, 1, 1, 0, 0, 0, 0, 0, 1}); err == nil {
		t.Fatal("fragment")
	}
}
func TestBoundHandoverWindow(t *testing.T) {
	s := &handoverSocket{}
	now := time.Now()
	for _, err := range []error{nil, net.ErrClosed, syscall.EACCES, syscall.ECONNREFUSED, syscall.EMSGSIZE} {
		if s.lost(err, now) {
			t.Fatalf("incorrectly masked %v", err)
		}
	}
	err := &net.OpError{Op: "write", Err: syscall.ENETUNREACH}
	if !s.lost(err, now) || !s.lost(err, now.Add(2*time.Second)) {
		t.Fatal("no handover window")
	}
	if s.lost(err, now.Add(2500*time.Millisecond)) || s.lost(err, now.Add(time.Minute)) {
		t.Fatal("permanent failure masked")
	}
}

func TestWatchDeadline(t *testing.T) {
	for _, tt := range []struct{ rtt, jitter, want time.Duration }{
		{0, 0, 1200}, {10, 10, 600}, {400, 150, 2000}, {1200, 900, 3200},
	} {
		got := watchDeadline(quic.ConnectionStats{SmoothedRTT: tt.rtt * time.Millisecond, MeanDeviation: tt.jitter * time.Millisecond})
		if got != tt.want*time.Millisecond {
			t.Fatalf("watch deadline: %v", got)
		}
	}
}

type testSocket struct {
	net.PacketConn
	blocked atomic.Pointer[string]
}

func (u *testSocket) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, a, err := u.PacketConn.ReadFrom(b)
		addr := u.blocked.Load()
		if err != nil || addr == nil || *addr != a.String() {
			return n, a, err
		}
	}
}

func TestRepair(t *testing.T) {
	p := identity(t)
	p.Role = "server"
	cfg, err := p.secure()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sock := &testSocket{PacketConn: pc}
	defer sock.Close()
	l, err := quic.Listen(sock, cfg, options())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go accept(l, func(context.Context, byte, M.Socksaddr) (net.Conn, error) {
		t.Error("probe tried external dial")
		return nil, blocked
	})
	p.Role = "client"
	clientCfg, err := p.secure()
	if err != nil {
		t.Fatal(err)
	}
	c := &client{cfg: clientCfg, addr: l.Addr().String()}
	defer c.close()
	s, err := c.get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !s.pulse(time.Second) {
		t.Fatal("no reply")
	}
	block := func() {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(s.LocalAddr().(*net.UDPAddr).Port))
		sock.blocked.Store(&addr)
	}
	block()
	if s.pulse(150 * time.Millisecond) {
		t.Fatal("drop not applied")
	}
	sock.blocked.Store(nil)
	c.repair(s)
	if c.active != s || s.pathCount != 0 {
		t.Fatal("healthy connection replaced")
	}
	block()
	c.repair(s)
	if c.active != s || s.pathCount != 1 || !s.pulse(time.Second) {
		t.Fatal("did not preserve session")
	}
	s.pathCount = 8
	block()
	c.repair(s)
	if c.active == s || !c.active.pulse(time.Second) {
		t.Fatal("replacement failed")
	}
	c.repair(s)
	if c.connects != 2 {
		t.Fatal("retired session triggered another dial")
	}
}

func TestSession(t *testing.T) {
	p := identity(t)
	p.Role = "server"
	srv, err := p.secure()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := quic.ListenAddr("127.0.0.1:0", srv, options())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dst := M.ParseSocksaddr("example.org:443")
	go accept(listener, func(ctx context.Context, op byte, a M.Socksaddr) (net.Conn, error) {
		if a != dst {
			return nil, blocked
		}
		a1, b := net.Pipe()
		go func() {
			defer b.Close()
			data := make([]byte, maxUDP)
			for {
				n, e := b.Read(data)
				if e != nil {
					return
				}
				if _, e = b.Write(data[:n]); e != nil {
					return
				}
			}
		}()
		return a1, nil
	})
	p.Role = "client"
	cfg, err := p.secure()
	if err != nil {
		t.Fatal(err)
	}
	c := &client{addr: listener.Addr().String(), cfg: cfg}
	defer c.close()
	l, err := c.listen("127.0.0.1:0", p.Password)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p.Listen = l.Addr().String()
	wrong := p
	wrong.Password += "!"
	if _, _, err := local(wrong, tcp, dst); err == nil {
		t.Fatal("bad local credential")
	}
	testTCP := func() {
		conn, _, e := local(p, tcp, dst)
		if e != nil {
			t.Error(e)
			return
		}
		defer conn.Close()
		msg := bytes.Repeat([]byte{0x71}, 4096)
		conn.Write(msg)
		data := make([]byte, len(msg))
		if _, e = io.ReadFull(conn, data); e != nil || !bytes.Equal(data, msg) {
			t.Error("tcp echo", e)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Go(testTCP)
	}
	wg.Wait()
	if c.connects != 1 || !c.active.echo || c.group != tls.X25519MLKEM768.String() {
		t.Fatal(c.connects, c.group)
	}
	if _, _, e := local(p, tcp, M.ParseSocksaddr("other.invalid:443")); e == nil {
		t.Fatal("blocked target")
	}
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	ctrl, bind, err := local(p, udp, M.SocksaddrFromNet(u.LocalAddr()))
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	u.SetDeadline(time.Now().Add(4 * time.Second))
	for i, size := range []int{20, nativeSize, nativeSize + 1, 5000, 44, 80, 120} {
		if i > 0 {
			previous := c.active.LocalAddr().String()
			if i == 1 {
				// Loopback has no Android handles. Associate its validated test
				// path with a synthetic handle only for the selection step.
				path, err := c.active.probePath(0, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				c.active.standby = &standbyPath{network: 42, path: path, checked: time.Now().Add(-relayFresh)}
				c.prepareRelay(42)
				if c.active.standby == nil || c.active.standby.failures != 0 || time.Since(c.active.standby.checked) > time.Second {
					t.Fatal("failed to revalidate standby")
				}
				if c.active.LocalAddr().String() != previous || c.active.useStandby(17) {
					t.Fatal("standby took over before handoff")
				}
				if !c.active.useStandby(42) || c.active.standby != nil {
					t.Fatal("prepared path not used")
				}
			} else if err := c.migrate(0); err != nil {
				t.Fatal(i, err)
			}
			testTCP()
			if c.connects != 1 || c.active.LocalAddr().String() == previous {
				t.Fatal("session did not migrate", i, c.connects, previous, c.active.LocalAddr().String())
			}
		}
		packet, _ := udpPacket(dst, bytes.Repeat([]byte{0x76}, size))
		u.WriteToUDP(packet, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(bind.Port)})
		b := make([]byte, 8192)
		n, _, e := u.ReadFromUDP(b)
		if e != nil || !bytes.Equal(b[:n], packet) {
			t.Fatal(size, e)
		}
	}
	c.active.CloseWithError(0, "test disconnect")
	<-c.active.Context().Done()
	testTCP()
	if c.connects != 2 {
		t.Fatal("failed to reconnect")
	}
}
