//go:build !zphone_client

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"slices"
	"sync/atomic"
	"time"

	M "github.com/metacubex/sing/common/metadata"
	"github.com/quic-go/quic-go"
)

// These documentation addresses exist only in the authenticated test dialer.
// The server handles the echo locally; it never dials the benchmark address.
const benchHost = "192.0.2.1"
const benchBase = 31420
const frameSize = 160

type benchConn struct {
	net.Conn
	mode                  int
	dropped, wire, parity atomic.Int64
	hints                 atomic.Int64
}

func (b *benchConn) allowPacket(out bool, wire []byte) bool {
	b.wire.Add(int64(len(wire)))
	header := binary.BigEndian.Uint64(wire)
	if header&echoFlags == echoFlags {
		b.hints.Add(1)
		return true
	}
	if header&echoParity != 0 {
		b.parity.Add(1)
		return true
	}
	payload := wire[8:]
	if header&echoData != 0 && len(payload) >= 4 {
		payload = payload[4:]
	}
	if len(payload) == 8 && string(payload[:4]) == "DONE" {
		b.wire.Add(-int64(len(wire)))
	}
	if len(payload) != frameSize || string(payload[:4]) != "EQA1" {
		return true
	}
	i := binary.BigEndian.Uint32(payload[4:])
	if ((b.mode == 1 && !out) || (b.mode == 2 && out) || (b.mode == 5 && !out && i >= 160 && i < 320)) && i%16 == 1 {
		b.dropped.Add(1)
		return false
	}
	return true
}

// Drop only the current authenticated QA 4-tuple. A new UDP socket can
// validate immediately. Never change host routing, interfaces or firewall.
type pulseSocket struct {
	net.PacketConn
	peer  atomic.Pointer[quic.Conn]
	fault atomic.Pointer[faultTarget]
}

func (s *pulseSocket) ReadFrom(buf []byte) (int, net.Addr, error) {
	for {
		n, peer, err := s.PacketConn.ReadFrom(buf)
		target := s.fault.Load()
		if err != nil || target == nil || time.Since(target.at) >= 7*time.Second || peer.String() != target.addr {
			return n, peer, err
		}
	}
}

func serveEchoQA(p profile, cfg *tls.Config) error {
	pc, err := net.ListenPacket("udp4", p.Addr)
	if err != nil {
		return err
	}
	sock := &pulseSocket{PacketConn: pc}
	defer sock.Close()
	l, err := quic.Listen(sock, cfg, options())
	if err != nil {
		return err
	}
	defer l.Close()
	return accept(l, func(ctx context.Context, op byte, dst M.Socksaddr) (net.Conn, error) {
		if op != udp || dst.AddrString() != benchHost || dst.Port < benchBase || dst.Port > benchBase+5 {
			return p.dial(ctx, op, dst)
		}
		a, peer := net.Pipe()
		c := &benchConn{Conn: a, mode: int(dst.Port) - benchBase}
		go func() {
			defer peer.Close()
			buf := make([]byte, maxUDP)
			armed := false
			for {
				n, e := peer.Read(buf)
				if e != nil {
					return
				}
				if n == 8 && string(buf[:4]) == "DONE" {
					stats := binary.BigEndian.AppendUint64([]byte("STAT"), uint64(c.dropped.Load()))
					stats = binary.BigEndian.AppendUint64(stats, uint64(c.wire.Load()))
					stats = binary.BigEndian.AppendUint64(stats, uint64(c.parity.Load()))
					stats = binary.BigEndian.AppendUint64(stats, uint64(c.hints.Load()))
					if armed {
						stats = append(stats, 1)
					} else {
						stats = append(stats, 0)
					}
					if _, e = peer.Write(stats); e != nil {
						return
					}
					continue
				}
				if n == frameSize && string(buf[:4]) == "EQA1" {
					i := binary.BigEndian.Uint32(buf[4:])
					if c.mode == 4 && !armed && i >= 100 && i < 110 {
						if q := sock.peer.Load(); q != nil && q.Context().Err() == nil {
							sock.fault.Store(&faultTarget{time.Now(), q.RemoteAddr().String()})
							armed = true
							fmt.Println("QA_PULSE_DROP")
						}
					}
					if _, e = peer.Write(buf[:n]); e != nil {
						return
					}
				}
			}
		}()
		return c, nil
	}, func(q *quic.Conn) { sock.peer.Store(q); watchPath(q) })
}

func benchFrame(i int, start time.Time) []byte {
	b := binary.BigEndian.AppendUint32([]byte("EQA1"), uint32(i))
	b = binary.BigEndian.AppendUint64(b, uint64(time.Since(start)))
	return append(b, bytes.Repeat([]byte{byte(i)}, frameSize-len(b))...)
}

func echoCheck(rounds int) bool {
	if rounds < 16 || rounds > 6000 {
		return false
	}
	modes := []int{0, 1, 2}
	if rounds > 500 {
		modes = []int{3}
	}
	for _, mode := range modes {
		if err := echoRun(mode, rounds); err != nil {
			fmt.Printf("FAILED mode=%d type=%T\n", mode, err)
			return false
		}
	}
	return true
}

func echoRun(mode, count int) error {
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(benchHost), Port: benchBase + mode})
	if err != nil {
		return err
	}
	defer conn.Close()
	var buf [1024]byte
	// Warm up the association with a packet that cannot be a loss target.
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err = conn.Write(benchFrame(count+16, time.Now())); err != nil {
		return err
	}
	if _, err = conn.Read(buf[:]); err != nil {
		return err
	}
	time.Sleep(180 * time.Millisecond)
	start := time.Now()
	done := make(chan error, 1)
	conn.SetDeadline(start.Add(time.Duration(count)*20*time.Millisecond + 1200*time.Millisecond))
	go func() {
		for i := 0; i < count; i++ {
			time.Sleep(time.Until(start.Add(time.Duration(i) * 20 * time.Millisecond)))
			if _, e := conn.Write(benchFrame(i, start)); e != nil {
				done <- e
				return
			}
		}
		done <- nil
	}()
	seen := make([]bool, count)
	latencies := make([]int, 0, count)
	dup, invalid := 0, 0
	var last, maxGap time.Duration
	for {
		n, e := conn.Read(buf[:])
		if e != nil {
			if ne, ok := e.(net.Error); ok && ne.Timeout() {
				break
			}
			return e
		}
		now := time.Since(start)
		if n != frameSize || string(buf[:4]) != "EQA1" {
			invalid++
			continue
		}
		i := int(binary.BigEndian.Uint32(buf[4:]))
		sent := time.Duration(binary.BigEndian.Uint64(buf[8:]))
		if i >= count || sent < 0 || now < sent || !bytes.Equal(buf[16:n], bytes.Repeat([]byte{byte(i)}, n-16)) {
			invalid++
			continue
		}
		if seen[i] {
			dup++
			continue
		}
		seen[i] = true
		latencies = append(latencies, int((now - sent).Milliseconds()))
		maxGap = max(maxGap, now-last)
		last = now
	}
	if err = <-done; err != nil {
		return err
	}
	if len(latencies) == 0 {
		return io.ErrNoProgress
	}
	slices.Sort(latencies)
	fmt.Printf("mode=%d received=%d/%d duplicates=%d invalid=%d median=%d p95=%d gap=%d", mode, len(latencies), count, dup, invalid, latencies[len(latencies)/2], latencies[(len(latencies)-1)*95/100], maxGap.Milliseconds())
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err = conn.Write([]byte("DONE0000")); err != nil {
		return err
	}
	n, err := conn.Read(buf[:])
	if err != nil {
		return err
	}
	if n != 37 || string(buf[:4]) != "STAT" {
		return io.ErrUnexpectedEOF
	}
	fmt.Printf(" dropped=%d bytes=%d parity=%d hints=%d armed=%d\n", binary.BigEndian.Uint64(buf[4:]), binary.BigEndian.Uint64(buf[12:]), binary.BigEndian.Uint64(buf[20:]), binary.BigEndian.Uint64(buf[28:]), buf[36])
	if mode == 4 && buf[36] != 1 {
		return io.ErrNoProgress
	}
	if invalid != 0 || dup != 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}
