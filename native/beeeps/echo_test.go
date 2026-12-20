//go:build !zphone_client

package main

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"github.com/quic-go/quic-go"
	"net"
	"testing"
	"time"
)

func TestLegacyNegotiation(t *testing.T) {
	for _, negotiated := range []string{alpn, echoALPN, reflexALPN} {
		for _, oldServer := range []bool{false, true} {
			p := identity(t)
			p.Role = "server"
			srv, err := p.secure()
			if err != nil {
				t.Fatal(err)
			}
			p.Role = "client"
			cli, err := p.secure()
			if err != nil {
				t.Fatal(err)
			}
			old := map[bool]*tls.Config{true: srv, false: cli}[oldServer]
			old.NextProtos = []string{negotiated}
			l, err := quic.ListenAddr("127.0.0.1:0", srv, options())
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			go accept(l, p.dial)
			c := client{addr: l.Addr().(*net.UDPAddr).String(), cfg: cli}
			s, err := c.get(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if s.echo != (negotiated != alpn) || s.reflex != (negotiated == reflexALPN) || !s.pulse(time.Second) {
				t.Fatal("legacy fallback failed")
			}
			c.close()
		}
	}
}

func TestEcho(t *testing.T) {
	var tx echoSender
	var wire [][]byte
	start := time.Now()
	send := func(b []byte) error { wire = append(wire, bytes.Clone(b)); return nil }
	packets := [][]byte{{17}, bytes.Repeat([]byte{27}, echoLimit), bytes.Repeat([]byte{42}, 88), {31, 10}}
	for i, b := range packets {
		if err := tx.send(12, b, start.Add(time.Duration(i)*20*time.Millisecond), send); err != nil {
			t.Fatal(err)
		}
		if len(wire) < i+1 {
			t.Fatal("echo deferred data")
		}
	}
	if len(wire) != 5 {
		t.Fatal("missing redundancy")
	}
	for lost := 0; lost < 5; lost++ {
		var rx echoReceiver
		seen := map[byte]int{}
		receive := func(i int) {
			w := wire[i]
			rx.push(binary.BigEndian.Uint64(w)&echoFlags, w[8:], start, func(b []byte) {
				for _, expected := range packets {
					if bytes.Equal(b, expected) {
						seen[b[0]]++
						return
					}
				}
				t.Fatal("corrupt payload")
			})
		}
		for _, i := range []int{4, 2, 2, 0, 3, 1, 4} {
			if i != lost {
				receive(i)
			}
		}
		if len(seen) != 4 {
			t.Fatalf("missing %d: %v", lost, seen)
		}
		receive(lost)
		for _, n := range seen {
			if n != 1 {
				t.Fatal("duplicate delivery")
			}
		}
	}
	var rx echoReceiver
	n := 0
	for _, i := range []int{0, 2, 4} {
		rx.push(binary.BigEndian.Uint64(wire[i])&echoFlags, wire[i][8:], start, func([]byte) { n++ })
	}
	if n != 2 {
		t.Fatal("cannot recover two erasures")
	}
	rx.push(echoData, wire[1][8:], start.Add(time.Second), func([]byte) { n++ })
	if n != 3 {
		t.Fatal("stale recovery")
	}
	wire = nil
	for i, b := range packets {
		tx.send(12, b, start.Add(time.Duration(i+1)*time.Second), send)
	}
	if len(wire) != 4 {
		t.Fatal("sparse packets should not generate parity")
	}
	wire = nil
	start = start.Add(6 * time.Second)
	for i, b := range packets {
		tx.send(12, b, start.Add(time.Duration(i)*20*time.Millisecond), send)
	}
	if len(wire) != 5 || binary.BigEndian.Uint32(wire[0][8:])%4 != 0 {
		t.Fatal("paused flow lost the first protection group")
	}
}
