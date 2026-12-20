//go:build !zphone_client

package main

import (
	"encoding/binary"
	"github.com/quic-go/quic-go"
	"testing"
	"time"
)

func TestReflexCadence(t *testing.T) {
	now := time.Now()
	s := &session{reflex: true}
	var e echoSender
	parity, data := 0, 0
	emit := func(w []byte) error {
		if binary.BigEndian.Uint64(w)&echoParity != 0 {
			parity++
		} else {
			data++
		}
		return nil
	}
	send := func(n int) {
		for range n {
			now = now.Add(20 * time.Millisecond)
			e.policy.inspect(quic.ConnectionStats{}, now, &s.quality)
			e.adapt(s, now)
			if err := e.send(0, []byte{7}, now, emit); err != nil {
				t.Fatal(err)
			}
		}
	}
	send(80)
	if data != 80 || parity != 14 || !e.policy.lean {
		t.Fatalf("clean: %d / %d", data, parity)
	}
	send(6)
	s.quality.strengthen(now)
	send(10)
	if data != 96 || parity != 18 || e.policy.lean {
		t.Fatalf("boost: %d / %d", data, parity)
	}
	send(170)
	if !e.policy.lean {
		t.Fatal("did not return to economy")
	}
	now = now.Add(time.Second)
	send(1)
	if e.policy.lean {
		t.Fatal("stale policy after pause")
	}
}

func TestDeferredEcho(t *testing.T) {
	now := time.Now()
	var e echoSender
	e.seq = 4
	e.policy.lean = true
	var rx echoReceiver
	var received []byte
	deliver := func(b []byte) { received = append(received, b[0]) }
	for i := range 4 {
		err := e.send(0, []byte{byte(i)}, now, func(w []byte) error {
			if len(w) != 13 {
				t.Fatal("unexpected repair")
			}
			if i != 1 {
				rx.push(echoData, w[8:], now, deliver)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if e.policy.take(0, now) != nil || len(received) != 3 {
		t.Fatal("wrong group")
	}
	w := e.policy.take(4, now.Add(90*time.Millisecond))
	if len(w) != 15 || e.policy.take(4, now) != nil {
		t.Fatal("missing or repeated repair")
	}
	rx.push(echoParity, w[8:], now.Add(110*time.Millisecond), deliver)
	if len(received) != 4 || received[3] != 1 {
		t.Fatal("first loss not restored")
	}
	e.policy.deferred.Store(&repairSymbol{8, now.Add(echoLifetime), w})
	if e.policy.take(8, now.Add(echoLifetime)) != nil {
		t.Fatal("late repair")
	}
}

func TestReflexFeedback(t *testing.T) {
	var g gapDetector
	now := time.Now()
	for _, x := range []struct {
		seq  uint32
		ms   int
		want bool
	}{
		{0, 0, false}, {2, 40, true}, {1, 45, false}, {2, 50, false}, {4, 80, false},
		{12, 500, false}, {14, 540, true}, {15, 560, false},
	} {
		if g.observe(x.seq, now.Add(time.Duration(x.ms)*time.Millisecond)) != x.want {
			t.Fatal(x)
		}
	}
	var policy reflexPolicy
	var q pathQuality
	policy.inspect(quic.ConnectionStats{PacketsLost: 2}, now, &q)
	policy.inspect(quic.ConnectionStats{PacketsLost: 1}, now, &q)
	if q.stressed(now) {
		t.Fatal("retracted loss is not a new loss")
	}
	policy.inspect(quic.ConnectionStats{PacketsLost: 2}, now, &q)
	if !q.stressed(now) || q.stressed(now.Add(3*time.Second)) {
		t.Fatal("loss hold")
	}
	now = now.Add(4 * time.Second)
	policy.inspect(quic.ConnectionStats{SmoothedRTT: 90 * time.Millisecond, MeanDeviation: 40 * time.Millisecond}, now, &q)
	if !q.stressed(now) {
		t.Fatal("jitter did not trigger protection")
	}
}

func TestPulseActivity(t *testing.T) {
	var m pulseMonitor
	var q pathQuality
	start := time.Now()
	for i, x := range []struct {
		sent, recv uint64
		wait       time.Duration
		probe      bool
	}{
		{0, 0, idlePoll, false}, {10, 8, busyPoll, false},
		{11, 8, busyPoll, false}, {11, 9, busyPoll, false},
		{12, 9, busyPoll, false}, {12, 9, busyPoll, true},
		{12, 9, busyPoll, false},
	} {
		wait, probe := m.sample(start.Add(time.Duration(i)*busyPoll), quic.ConnectionStats{
			SmoothedRTT: 50 * time.Millisecond, PacketsSent: x.sent, PacketsReceived: x.recv}, &q)
		if wait != x.wait || probe != x.probe {
			t.Fatal(i, wait, probe)
		}
	}
	wait, probe := m.sample(start.Add(10*time.Second), m.last, &q)
	if wait != idlePoll || probe {
		t.Fatal("busy loop when idle")
	}
}

func TestPulseDistinguishesRepliesFromUnrelatedACKs(t *testing.T) {
	now := time.Now()
	var s session
	f := new(flow)
	s.packets.Store(0, f)
	m := pulseMonitor{busyUntil: now.Add(8 * time.Second), last: quic.ConnectionStats{SmoothedRTT: 50 * time.Millisecond}}
	send := func() {
		for range 6 {
			f.progress.sent()
		}
	}
	send()
	if m.checkFlows(&s, now) {
		t.Fatal("one way stream")
	}
	f.progress.reply(now)
	send()
	if m.checkFlows(&s, now.Add(200*time.Millisecond)) {
		t.Fatal("premature probe")
	}
	m.last.PacketsReceived++
	if !m.checkFlows(&s, now.Add(time.Second)) {
		t.Fatal("missed silent flow")
	}
	m.lastCheck = now.Add(time.Second)
	if m.checkFlows(&s, now.Add(2*time.Second)) {
		t.Fatal("probe storm")
	}
	if m.checkFlows(&s, now.Add(5*time.Second)) {
		t.Fatal("stale flow")
	}
	f.progress.reply(now.Add(6 * time.Second))
	if m.checkFlows(&s, now.Add(7*time.Second)) {
		t.Fatal("outstanding count did not reset")
	}
}
