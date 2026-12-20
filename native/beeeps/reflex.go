package main

import (
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
)

// Both high bits identify an authenticated, flow-scoped control datagram.
// It can only request ordinary Echo protection, never a network change.
const lossHint byte = 1

type gapDetector struct {
	last         uint32
	at, reported time.Time
}

func (g *gapDetector) observe(seq uint32, now time.Time) bool {
	if !g.at.IsZero() && int32(seq-g.last) <= 0 {
		return false
	}
	// A paused sender may skip the tail of an unfinished group.
	gap := !g.at.IsZero() && seq != g.last+1 && now.Sub(g.at) <= echoSpan
	g.last, g.at = seq, now
	if !gap || now.Sub(g.reported) < 350*time.Millisecond {
		return false
	}
	g.reported = now
	return true
}

// Sender, receiver and the path monitor run on different goroutines.
// Use monotonic time so clock corrections cannot pin the session in one mode.
var reflexOrigin = time.Now()

type pathQuality struct {
	until      atomic.Int64
	pending    atomic.Bool
	migrations atomic.Uint64
}

// QUIC's datagram queue can block. Coalesce hints rather than blocking
// the receive loop or spawning an unbounded number of feedback writers.
func (q *pathQuality) dispatch(f *flow, wire []byte) {
	if !q.pending.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer q.pending.Store(false)
		_ = f.emit(wire)
	}()
}
func (q *pathQuality) strengthen(now time.Time) {
	until := int64(now.Sub(reflexOrigin) + 2*time.Second)
	for prev := q.until.Load(); prev < until; prev = q.until.Load() {
		if q.until.CompareAndSwap(prev, until) {
			return
		}
	}
}
func (q *pathQuality) stressed(now time.Time) bool {
	return q.until.Load() > int64(now.Sub(reflexOrigin))
}

type reflexPolicy struct {
	deferred      atomic.Pointer[repairSymbol]
	last, sampled time.Time
	lost          uint64
	clean         int
	lean          bool
}

// Keep only the newest skipped repair symbol, not the original packets.
// The opposite direction can request it once while recovery is still useful.
type repairSymbol struct {
	base    uint32
	expires time.Time
	wire    []byte
}

func (p *reflexPolicy) take(base uint32, now time.Time) []byte {
	r := p.deferred.Load()
	if r == nil || r.base != base || !now.Before(r.expires) || !p.deferred.CompareAndSwap(r, nil) {
		return nil
	}
	return r.wire
}

func (p *reflexPolicy) inspect(st quic.ConnectionStats, now time.Time, q *pathQuality) {
	// QUIC can retract a loss estimate after reordered packets arrive.
	if !p.sampled.IsZero() && (st.PacketsLost > p.lost ||
		(st.MeanDeviation > 35*time.Millisecond && st.MeanDeviation*3 > st.SmoothedRTT)) {
		q.strengthen(now)
	}
	p.sampled, p.lost = now, st.PacketsLost
}

func (e *echoSender) adapt(s *session, now time.Time) {
	p := &e.policy
	if now.Sub(p.sampled) >= 500*time.Millisecond {
		p.inspect(s.ConnectionStats(), now, &s.quality)
	}
	// Start protected, boost immediately (even mid-group), relax only
	// after twelve complete groups with no new loss or path change.
	if now.Sub(p.last) > echoSpan || s.quality.stressed(now) {
		p.clean, p.lean = 0, false
	} else if e.seq%4 == 0 && p.clean < 12 {
		p.clean++
		p.lean = p.clean == 12
	}
	p.last = now
}
