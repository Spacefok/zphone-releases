package main

import (
	"errors"
	"net"
	"sync"
	"syscall"
	"time"
)

// Android can remove the bound Wi-Fi route before delivering the new
// NetworkCallback. A single failed send would close every QUIC stream.
// Model this as loss only on that socket, for one bounded handover window.
// No ACK is generated: reliable data still requires a reply from the peer.
type handoverSocket struct {
	*net.UDPConn
	mu    sync.Mutex
	until time.Time
}

func (s *handoverSocket) lost(err error, now time.Time) bool {
	if !errors.Is(err, syscall.ENETUNREACH) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.until.IsZero() {
		s.until = now.Add(2500 * time.Millisecond)
	}
	return now.Before(s.until)
}

func (s *handoverSocket) WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (int, int, error) {
	n, m, err := s.UDPConn.WriteMsgUDP(b, oob, addr)
	if n == 0 && err != nil && s.lost(err, time.Now()) {
		return len(b), len(oob), nil
	}
	return n, m, err
}

func (s *handoverSocket) WriteTo(b []byte, addr net.Addr) (int, error) {
	n, err := s.UDPConn.WriteTo(b, addr)
	if n == 0 && err != nil && s.lost(err, time.Now()) {
		return len(b), nil
	}
	return n, err
}
