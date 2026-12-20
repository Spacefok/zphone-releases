package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	M "github.com/metacubex/sing/common/metadata"
	"github.com/quic-go/quic-go"
)

const (
	tcp        = 1
	heartbeat  = 2
	udp        = 3
	maxUDP     = 65507
	nativeSize = 1100
	setup      = 8 * time.Second
	idle       = 2 * time.Minute
)

var blocked = errors.New("destination not allowed")

func options() *quic.Config {
	return &quic.Config{EnableDatagrams: true, InitialPacketSize: 1200, HandshakeIdleTimeout: 5 * time.Second,
		MaxIdleTimeout: 35 * time.Second, KeepAlivePeriod: 12 * time.Second,
		MaxIncomingStreams: 64, MaxIncomingUniStreams: -1,
		MaxStreamReceiveWindow: 2 << 20, MaxConnectionReceiveWindow: 8 << 20}
}

// One encrypted QUIC connection owns all stream IDs and the datagram dispatcher.
type session struct {
	*quic.Conn
	packets   sync.Map // stream ID -> flow
	path      *quic.Path
	standby   *standbyPath
	pathCount int
	echo      bool
	reflex    bool
	quality   pathQuality
}

func wrap(c *quic.Conn) *session {
	name := c.ConnectionState().TLS.NegotiatedProtocol
	s := &session{Conn: c, echo: name == echoALPN || name == reflexALPN, reflex: name == reflexALPN}
	go func() {
		for {
			b, err := c.ReceiveDatagram(c.Context())
			if err != nil {
				return
			}
			if len(b) < 8 || len(b) > nativeSize+8 {
				continue
			}
			header := binary.BigEndian.Uint64(b)
			if v, ok := s.packets.Load(header &^ echoFlags); ok {
				f := v.(*flow)
				if f.filter != nil && !f.filter(false, b) {
					continue
				}
				if kind := header & echoFlags; kind == 0 {
					f.offer(b[8:])
				} else if kind == echoFlags {
					if s.reflex && len(b) == 13 && b[8] == lossHint {
						now := time.Now()
						s.quality.strengthen(now)
						if repair := f.tx.policy.take(binary.BigEndian.Uint32(b[9:]), now); repair != nil {
							s.quality.dispatch(f, repair)
						}
					}
				} else if s.echo {
					if f.rx == nil {
						f.rx = new(echoReceiver)
					}
					now := time.Now()
					expected := f.rx.gaps.last + 1
					if s.reflex && kind == echoData && len(b) >= 13 && len(b) <= echoLimit+12 &&
						f.rx.gaps.observe(binary.BigEndian.Uint32(b[8:]), now) {
						// Never delay delivery waiting for a feedback packet to arrive.
						s.quality.strengthen(now)
						hint := binary.BigEndian.AppendUint64(nil, header|echoFlags)
						s.quality.dispatch(f, binary.BigEndian.AppendUint32(append(hint, lossHint), expected&^3))
					}
					f.rx.push(kind, b[8:], now, f.offer)
				}
			}
		}
	}()
	return s
}

type flow struct {
	progress udpProgress
	owner    *session
	st       *quic.Stream
	in       chan []byte
	done     chan struct{}
	once     sync.Once
	tx       *echoSender
	rx       *echoReceiver
	filter   func(bool, []byte) bool
}

func (s *session) register(st *quic.Stream, filter func(bool, []byte) bool) *flow {
	f := &flow{owner: s, st: st, in: make(chan []byte, 32), done: make(chan struct{}), filter: filter}
	// Feedback may arrive before the first local datagram.
	if s.reflex {
		f.tx = new(echoSender)
	}
	s.packets.Store(uint64(st.StreamID()), f)
	return f
}
func (f *flow) close() {
	f.once.Do(func() {
		f.owner.packets.Delete(uint64(f.st.StreamID()))
		close(f.done)
		f.st.CancelRead(0)
		f.st.CancelWrite(0)
	})
}
func (f *flow) offer(b []byte) {
	f.progress.reply(time.Now())
	select {
	case f.in <- b:
	default:
	}
}

func (f *flow) emit(w []byte) error {
	if f.filter != nil && !f.filter(true, w) {
		return nil
	}
	return f.owner.SendDatagram(w)
}

// Large packets travel in length-prefixed frames on the associated stream.
// Small packets (including realtime audio) never wait for retransmissions.
func (f *flow) send(b []byte) error {
	if len(b) > maxUDP {
		return errors.New("oversize UDP")
	}
	f.progress.sent()
	if f.owner.echo && len(b) > 0 && len(b) <= echoLimit {
		if f.tx == nil {
			f.tx = new(echoSender)
		}
		now := time.Now()
		if f.owner.reflex {
			f.tx.adapt(f.owner, now)
		}
		return f.tx.send(uint64(f.st.StreamID()), b, now, f.emit)
	}
	if len(b) <= nativeSize {
		wire := binary.BigEndian.AppendUint64(nil, uint64(f.st.StreamID()))
		return f.emit(append(wire, b...))
	}
	f.st.SetWriteDeadline(time.Now().Add(setup))
	_, err := f.st.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...))
	return err
}
func (f *flow) readFrames() {
	defer f.close()
	var head [2]byte
	for {
		if _, err := io.ReadFull(f.st, head[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(head[:]))
		if n <= nativeSize || n > maxUDP {
			return
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(f.st, b); err != nil {
			return
		}
		f.offer(b)
	}
}
func (f *flow) deliver(write func([]byte) error) {
	defer f.close()
	timer := time.NewTimer(idle)
	defer timer.Stop()
	for {
		select {
		case <-f.done:
			return
		case <-timer.C:
			return
		case b := <-f.in:
			if write(b) != nil {
				return
			}
			timer.Reset(idle)
		}
	}
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(prefix).Contains(ip) {
			return false
		}
	}
	return true
}

type dialFunc func(context.Context, byte, M.Socksaddr) (net.Conn, error)

func (p profile) dial(ctx context.Context, op byte, dst M.Socksaddr) (net.Conn, error) {
	list, network := p.TCP, "tcp4"
	if op == udp {
		list, network = p.UDP, "udp4"
	}
	// Only the short-lived, authenticated Discord fixture enables dynamic targets.
	voice := p.VoiceQA && (dst.Port == 443 || op == udp && dst.Port >= 1024)
	if dst.Port == 0 || !(voice || slices.Contains(list, dst.String())) {
		return nil, blocked
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", dst.AddrString())
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !public(ip) || slices.Contains(p.Exits, ip.Unmap().String()) {
			continue
		}
		d := net.Dialer{Timeout: 3 * time.Second}
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), strconv.Itoa(int(dst.Port))))
		if err == nil {
			return conn, nil
		}
	}
	return nil, blocked
}

// Half-close the sending side after EOF; a response may follow the request FIN.
func bridge(st *quic.Stream, c net.Conn) {
	defer st.CancelRead(0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := io.Copy(c, st); err != nil {
			c.SetDeadline(time.Now())
			return
		}
		if t, ok := c.(*net.TCPConn); ok {
			t.CloseWrite()
		}
		c.SetReadDeadline(time.Now().Add(idle))
	}()
	_, err := io.Copy(st, c)
	if err != nil {
		st.CancelWrite(1)
		st.CancelRead(1)
		c.SetDeadline(time.Now())
	} else {
		st.Close()
		st.SetReadDeadline(time.Now().Add(idle))
		c.SetWriteDeadline(time.Now().Add(idle))
	}
	<-done
}
func (s *session) handle(st *quic.Stream, dial dialFunc) {
	st.SetDeadline(time.Now().Add(setup))
	var h [1]byte
	_, err := io.ReadFull(st, h[:])
	if err == nil && h[0] == heartbeat {
		// Local to the authenticated session; never opens an outbound connection.
		st.Write([]byte{heartbeat})
		st.Close()
		st.CancelRead(0)
		return
	}
	if err != nil || (h[0] != tcp && h[0] != udp) {
		st.CancelRead(1)
		st.CancelWrite(1)
		return
	}
	dst, err := M.SocksaddrSerializer.ReadAddrPort(st)
	if err != nil {
		st.CancelRead(1)
		st.CancelWrite(1)
		return
	}
	ctx, cancel := context.WithTimeout(s.Context(), setup)
	defer cancel()
	c, err := dial(ctx, h[0], dst)
	if err != nil {
		st.Write([]byte{2})
		st.Close()
		st.CancelRead(0)
		return
	}
	defer c.Close()
	stop := context.AfterFunc(s.Context(), func() { c.Close() })
	defer stop()
	var f *flow
	if h[0] == udp {
		var filter func(bool, []byte) bool
		if simulated, ok := c.(interface{ allowPacket(bool, []byte) bool }); ok {
			filter = simulated.allowPacket
		}
		f = s.register(st, filter)
		defer f.close()
	}
	if _, err = st.Write([]byte{0}); err != nil {
		st.CancelRead(1)
		st.CancelWrite(1)
		return
	}
	st.SetDeadline(time.Time{})
	if f == nil {
		bridge(st, c)
		return
	}
	go f.readFrames()
	go func() {
		defer f.close()
		buf := make([]byte, maxUDP)
		for {
			n, err := c.Read(buf)
			if err != nil || f.send(buf[:n]) != nil {
				return
			}
		}
	}()
	f.deliver(func(b []byte) error { _, err := c.Write(b); return err })
}
func accept(l *quic.Listener, dial dialFunc, observers ...func(*quic.Conn)) error {
	return acceptLimit(l, dial, 8, 64, observers...)
}

func acceptLimit(l *quic.Listener, dial dialFunc, connections, concurrentStreams int, observers ...func(*quic.Conn)) error {
	slots := make(chan struct{}, connections)
	streams := make(chan struct{}, concurrentStreams)
	for {
		c, err := l.Accept(context.Background())
		if err != nil {
			return err
		}
		if !c.ConnectionState().SupportsDatagrams.Remote {
			c.CloseWithError(1, "datagrams required")
			continue
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				s := wrap(c)
				for _, observe := range observers {
					go observe(c)
				}
				for {
					st, err := c.AcceptStream(c.Context())
					if err != nil {
						return
					}
					select {
					case streams <- struct{}{}:
						go func() { defer func() { <-streams }(); s.handle(st, dial) }()
					default:
						st.CancelRead(2)
						st.CancelWrite(2)
					}
				}
			}()
		default:
			c.CloseWithError(2, "busy")
		}
	}
}
func serve(p profile, cfg *tls.Config, observers ...func(*quic.Conn)) error {
	l, err := quic.ListenAddr(p.Addr, cfg, options())
	if err != nil {
		return err
	}
	defer l.Close()
	return accept(l, p.dial, observers...)
}
