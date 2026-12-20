package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	M "github.com/metacubex/sing/common/metadata"
	"github.com/metacubex/sing/common/varbin"
	v5 "github.com/metacubex/sing/protocol/socks/socks5"
	"github.com/quic-go/quic-go"
)

type client struct {
	addr         string
	cfg          *tls.Config
	mu           sync.Mutex
	pathMu       sync.Mutex // serialize network notifications and stalled-path recovery
	active       *session
	connects     int
	handshake    time.Duration
	lastDial     string
	group        string
	network      uint64
	relayNetwork uint64 // accessed under pathMu
	traceQA      bool
	overflow     []*client // Fixed before accepting connections; each peer dials lazily.
}

func (c *client) close() {
	for _, peer := range c.overflow {
		peer.closeSession()
	}
	c.closeSession()
}

func (c *client) closeSession() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil {
		c.active.CloseWithError(0, "")
		c.active = nil
	}
}

// Keep network notifications ordered, but validate paths in parallel so one
// slow session can't hold up the handoff for the others, including UDP.
func (c *client) forEachPeer(apply func(*client)) {
	var wg sync.WaitGroup
	for _, peer := range c.overflow {
		wg.Go(func() { apply(peer) })
	}
	apply(c)
	wg.Wait()
}

func (c *client) changeNetwork(network uint64) {
	c.forEachPeer(func(peer *client) {
		if err := peer.migrate(network); err != nil {
			// Another network may still be validating. Retry before re-dialing.
			time.Sleep(500 * time.Millisecond)
			if peer.migrate(network) != nil && peer.migrate(0) != nil {
				peer.closeSession()
			}
		}
	})
}

func openSocket(network uint64) (net.PacketConn, error) {
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return nil, err
	}
	if err = bindNetwork(sock, network); err != nil {
		sock.Close()
		return nil, err
	}
	if runtime.GOOS == "android" && network != 0 {
		return &handoverSocket{UDPConn: sock}, nil
	}
	return sock, nil
}
func (c *client) migrate(network uint64) error {
	c.pathMu.Lock()
	defer c.pathMu.Unlock()
	c.mu.Lock()
	c.network = network
	s := c.active
	c.mu.Unlock()
	if s == nil || s.Context().Err() != nil {
		return nil
	}
	if c.relayNetwork == network {
		c.relayNetwork = 0
	}
	if network != 0 && s.useStandby(network) {
		c.relayEvent("SWITCH")
		return nil
	}
	c.relayEvent("COLD")
	return s.switchPath(network, 4*time.Second)
}

func (s *session) probePath(network uint64, timeout time.Duration) (*quic.Path, error) {
	ctx, cancel := context.WithTimeout(s.Context(), timeout)
	defer cancel()
	socket, err := openSocket(network)
	if err != nil {
		return nil, err
	}
	tr := &quic.Transport{Conn: socket}
	dispose := func() { tr.Close(); socket.Close() }
	// quic-go keeps a receiver registered on each Transport until connection
	// close. Closing one early destroys the entire session. Bound this resource.
	if s.pathCount >= 8 {
		socket.Close()
		return nil, errors.New("path budget exhausted")
	}
	path, err := s.AddPath(tr)
	if err != nil {
		dispose()
		return nil, err
	}
	s.pathCount++
	context.AfterFunc(s.Context(), dispose)
	if err = path.Probe(ctx); err != nil {
		path.Close()
		return nil, err
	}
	return path, nil
}

func (s *session) switchPath(network uint64, timeout time.Duration) error {
	path, err := s.probePath(network, timeout)
	if err != nil {
		return err
	}
	return s.activate(path)
}

func (s *session) activate(path *quic.Path) error {
	if err := path.Switch(); err != nil {
		path.Close()
		return err
	}
	if s.path != nil {
		s.path.Close()
	}
	s.path = path
	s.quality.migrations.Add(1)
	s.quality.strengthen(time.Now())
	return nil
}
func (c *client) get(ctx context.Context) (*session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil && c.active.Context().Err() == nil {
		return c.active, nil
	}
	start := time.Now()
	// A reusable Transport supplies non-zero connection IDs for path migration.
	remote, err := net.ResolveUDPAddr("udp4", c.addr)
	if err != nil {
		return nil, err
	}
	sock, err := openSocket(c.network)
	if err != nil && c.network != 0 {
		sock, err = openSocket(0)
	}
	if err != nil {
		return nil, err
	}
	tr := &quic.Transport{Conn: sock}
	dispose := func() { tr.Close(); sock.Close() }
	q, err := tr.Dial(ctx, remote, c.cfg, options())
	if err != nil {
		dispose()
		c.lastDial = fmt.Sprintf("QUIC %T", err)
		if ctx.Err() != nil {
			c.lastDial = "QUIC handshake deadline"
		}
		return nil, err
	}
	c.lastDial = ""
	context.AfterFunc(q.Context(), dispose)
	state := q.ConnectionState()
	if !state.SupportsDatagrams.Remote || !supported(state.TLS.NegotiatedProtocol) {
		q.CloseWithError(1, "incompatible peer")
		return nil, errors.New("protocol mismatch")
	}
	c.handshake = time.Since(start)
	c.group = state.TLS.CurveID.String()
	c.connects++
	c.active = wrap(q)
	if c.traceQA {
		context.AfterFunc(q.Context(), func() {
			fmt.Fprintln(os.Stderr, "QA_CLOSE", time.Now().UnixMilli(), stopReason(context.Cause(q.Context())))
		})
	}
	return c.active, nil
}

// Deployed peers allow 64 concurrent streams per session. Only try another
// session before any data is sent, and only on an explicit stream limit.
func (c *client) openStream(ctx context.Context) (*session, *quic.Stream, error) {
	peer := c
	for i := 0; ; i++ {
		s, err := peer.get(ctx)
		if err != nil {
			return nil, nil, err
		}
		if i == len(c.overflow) {
			st, err := s.OpenStreamSync(ctx)
			return s, st, err
		}
		st, err := s.OpenStream()
		var full *quic.StreamLimitReachedError
		if !errors.As(err, &full) {
			return s, st, err
		}
		peer = c.overflow[i]
	}
}

func (c *client) open(op byte, dst M.Socksaddr) (*quic.Stream, *flow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), setup)
	defer cancel()
	s, st, err := c.openStream(ctx)
	if err != nil {
		return nil, nil, err
	}
	st.SetDeadline(time.Now().Add(setup))
	head := bytes.NewBuffer([]byte{op})
	err = M.SocksaddrSerializer.WriteAddrPort(head, dst)
	if err == nil {
		_, err = st.Write(head.Bytes())
	}
	var reply [1]byte
	if err == nil {
		_, err = io.ReadFull(st, reply[:])
	}
	if err == nil && reply[0] != 0 {
		err = blocked
	}
	if err != nil {
		st.CancelRead(0)
		st.CancelWrite(0)
		return nil, nil, err
	}
	st.SetDeadline(time.Time{})
	if op == udp {
		f := s.register(st, nil)
		go f.readFrames()
		return st, f, nil
	}
	return st, nil, nil
}
func udpPacket(dst M.Socksaddr, payload []byte) ([]byte, error) {
	b := bytes.NewBuffer([]byte{0, 0, 0})
	if err := M.SocksaddrSerializer.WriteAddrPort(b, dst); err != nil {
		return nil, err
	}
	return append(b.Bytes(), payload...), nil
}
func parsePacket(b []byte) (M.Socksaddr, []byte, error) {
	if len(b) < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
		return M.Socksaddr{}, nil, errors.New("invalid or fragmented SOCKS datagram")
	}
	r := bytes.NewBuffer(b[3:])
	dst, err := M.SocksaddrSerializer.ReadAddrPort(r)
	return dst, r.Bytes(), err
}
func reply(conn net.Conn, code byte, bind net.Addr) error {
	return v5.WriteResponse(conn, v5.Response{ReplyCode: code, Bind: M.SocksaddrFromNet(bind)})
}

func (c *client) associate(conn net.Conn, requested M.Socksaddr) {
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		reply(conn, 1, conn.LocalAddr())
		return
	}
	defer u.Close()
	if reply(conn, 0, u.LocalAddr()) != nil {
		return
	}
	conn.SetDeadline(time.Time{})
	go func() { io.Copy(io.Discard, conn); u.Close() }()
	flows := make(map[M.Socksaddr]*flow)
	defer func() {
		for _, f := range flows {
			f.close()
		}
	}()
	var peer *net.UDPAddr
	buf := make([]byte, maxUDP)
	for {
		n, src, err := u.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if !src.IP.IsLoopback() || (requested.Port != 0 && int(requested.Port) != src.Port) || (peer != nil && peer.Port != src.Port) {
			continue
		}
		dst, data, err := parsePacket(buf[:n])
		if err != nil {
			continue
		}
		if peer == nil {
			peer = src
		}
		f := flows[dst]
		if f != nil {
			select {
			case <-f.done:
				f = nil
			default:
			}
		}
		if f == nil {
			for key, item := range flows {
				select {
				case <-item.done:
					delete(flows, key)
				default:
				}
			}
			if len(flows) >= 32 {
				continue
			}
			_, f, err = c.open(udp, dst)
			if err != nil {
				continue
			}
			flows[dst] = f
			go f.deliver(func(b []byte) error {
				packet, err := udpPacket(dst, b)
				if err != nil {
					return err
				}
				_, err = u.WriteToUDP(packet, src)
				return err
			})
		}
		if f.send(data) != nil {
			f.close()
		}
	}
}
func (c *client) handleLocal(conn net.Conn, password string) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(setup))
	rd := varbin.StubReader(conn)
	req, err := v5.ReadAuthRequest(rd)
	if err != nil {
		return
	}
	if !slices.Contains(req.Methods, v5.AuthTypeUsernamePassword) {
		v5.WriteAuthResponse(conn, v5.AuthResponse{Method: v5.AuthTypeNoAcceptedMethods})
		return
	}
	if v5.WriteAuthResponse(conn, v5.AuthResponse{Method: v5.AuthTypeUsernamePassword}) != nil {
		return
	}
	a, err := v5.ReadUsernamePasswordAuthRequest(rd)
	if err != nil || a.Username != "zphone" || subtle.ConstantTimeCompare([]byte(a.Password), []byte(password)) != 1 {
		v5.WriteUsernamePasswordAuthResponse(conn, v5.UsernamePasswordAuthResponse{Status: 1})
		return
	}
	if v5.WriteUsernamePasswordAuthResponse(conn, v5.UsernamePasswordAuthResponse{}) != nil {
		return
	}
	r, err := v5.ReadRequest(rd)
	if err != nil {
		return
	}
	switch r.Command {
	case tcp:
		st, _, err := c.open(tcp, r.Destination)
		if err != nil {
			reply(conn, 5, conn.LocalAddr())
			return
		}
		if reply(conn, 0, conn.LocalAddr()) != nil {
			st.CancelRead(0)
			st.CancelWrite(0)
			return
		}
		conn.SetDeadline(time.Time{})
		bridge(st, conn)
	case udp:
		c.associate(conn, r.Destination)
	default:
		reply(conn, 7, conn.LocalAddr())
	}
}
func (c *client) listen(address, secret string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" || len(secret) < 20 || len(secret) > 255 {
		return nil, errors.New("need loopback and local credentials")
	}
	l, err := net.Listen("tcp4", address)
	if err != nil {
		return nil, err
	}
	const maxSessions = 4
	if len(c.overflow) == 0 {
		for range maxSessions - 1 {
			c.overflow = append(c.overflow, &client{addr: c.addr, cfg: c.cfg, traceQA: c.traceQA})
		}
	}
	slots := make(chan struct{}, 64*(1+len(c.overflow)))
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				go func() { defer func() { <-slots }(); c.handleLocal(conn, secret) }()
			default:
				conn.Close()
			}
		}
	}()
	return l, nil
}
func proxy(p profile, cfg *tls.Config) error {
	c := &client{addr: p.Addr, cfg: cfg, traceQA: p.VoiceQA}
	defer c.close()
	l, err := c.listen(p.Listen, p.Password)
	if err != nil {
		return err
	}
	defer l.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go c.watch(ctx)
	for _, peer := range c.overflow {
		go peer.watch(ctx)
	}
	// The QA parent owns stdin. Losing the parent must not leave a local listener.
	if os.Args[1] == "-" {
		go func() {
			defer stop()
			input := bufio.NewScanner(os.Stdin)
			for input.Scan() {
				if value, ok := strings.CutPrefix(input.Text(), "standby "); ok {
					if network, err := strconv.ParseUint(value, 10, 64); err == nil {
						c.forEachPeer(func(peer *client) { peer.prepareRelay(network) })
					}
					continue
				}
				if value, ok := strings.CutPrefix(input.Text(), "migrate "); ok {
					network, err := strconv.ParseUint(value, 10, 64)
					if err != nil {
						continue
					}
					c.changeNetwork(network)
				}
			}
		}()
	}
	fmt.Println(l.Addr().String())
	<-ctx.Done()
	return nil
}
