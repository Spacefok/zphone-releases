//go:build !zphone_client

package main

import (
	"crypto/tls"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
)

// Only this temporary listener discards packets. Start after mutual TLS,
// not on startup or on an unauthenticated first packet.
type faultTarget struct {
	at   time.Time
	addr string
}
type faultSocket struct {
	net.PacketConn
	start atomic.Pointer[faultTarget]
	phase string
}

func (s *faultSocket) ReadFrom(buf []byte) (int, net.Addr, error) {
	for {
		n, peer, err := s.PacketConn.ReadFrom(buf)
		start := s.start.Load()
		if err != nil || start == nil {
			return n, peer, err
		}
		age := time.Since(start.at)
		phase := "NORMAL"
		switch {
		case age >= 36*time.Second && age < 54*time.Second:
			phase = "ONE_PATH"
		case age >= 90*time.Second && age < 99*time.Second:
			phase = "ALL_PATHS"
		}
		if phase != s.phase {
			fmt.Println("QA_" + phase)
			s.phase = phase
		}
		if phase == "ALL_PATHS" || (phase == "ONE_PATH" && start.addr == peer.String()) {
			continue
		}
		return n, peer, err
	}
}

func serveRoamingQA(p profile, cfg *tls.Config) error {
	udp, err := net.ListenPacket("udp4", p.Addr)
	if err != nil {
		return err
	}
	sock := &faultSocket{PacketConn: udp}
	defer sock.Close()
	l, err := quic.Listen(sock, cfg, options())
	if err != nil {
		return err
	}
	defer l.Close()
	return accept(l, p.dial, func(c *quic.Conn) {
		sock.start.CompareAndSwap(nil, &faultTarget{time.Now(), c.RemoteAddr().String()})
		watchPath(c)
	})
}
