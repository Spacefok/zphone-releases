package main

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/quic-go/quic-go"
)

// Keep the app-level deadline above normal QUIC recovery, even on a jittery link.
func watchDeadline(st quic.ConnectionStats) time.Duration {
	if st.SmoothedRTT <= 0 {
		return 1200 * time.Millisecond
	}
	return min(3200*time.Millisecond, max(600*time.Millisecond, 2*(st.SmoothedRTT+4*st.MeanDeviation)))
}

func (s *session) pulse(timeout time.Duration) bool {
	st, err := s.OpenStream()
	if err != nil {
		// Stream exhaustion says nothing about reachability.
		return s.Context().Err() == nil
	}
	defer st.CancelRead(0)
	defer st.CancelWrite(0)
	st.SetDeadline(time.Now().Add(timeout))
	if _, err = st.Write([]byte{heartbeat}); err == nil {
		st.Close()
		var b [1]byte
		_, err = io.ReadFull(st, b[:])
		if err == nil {
			return b[0] == heartbeat
		}
	}
	// Older authenticated peers reject this operation with a stream reset.
	var reset *quic.StreamError
	return errors.As(err, &reset) && reset.Remote
}

const idlePoll = 2 * time.Second
const busyPoll = 500 * time.Millisecond

type pulseMonitor struct {
	last               quic.ConnectionStats
	suspect, busyUntil time.Time
	lastCheck          time.Time
}

// Other traffic and validation ACKs can keep the connection counters
// moving while an active bidirectional UDP flow has lost its return path.
type udpProgress struct {
	last        atomic.Int64
	outstanding atomic.Uint64
}

func (u *udpProgress) reply(now time.Time) {
	u.last.Store(int64(now.Sub(reflexOrigin)))
	u.outstanding.Store(0)
}

func (u *udpProgress) sent() { u.outstanding.Add(1) }

func (u *udpProgress) overdue(now time.Time, grace time.Duration) bool {
	last := u.last.Load()
	age := now.Sub(reflexOrigin) - time.Duration(last)
	return last > 0 && u.outstanding.Load() >= 5 && age >= grace && age < 3*time.Second
}

func (m *pulseMonitor) checkFlows(s *session, now time.Time) bool {
	if now.Sub(m.lastCheck) < 3*time.Second || now.After(m.busyUntil) {
		return false
	}
	grace := max(400*time.Millisecond, watchDeadline(m.last)/2)
	overdue := false
	s.packets.Range(func(_, value any) bool {
		overdue = value.(*flow).progress.overdue(now, grace)
		return !overdue
	})
	return overdue
}

// A sample that straddles the last send and its ACK is not a failure.
// Require a second quiet sample, even if QUIC has stopped transmitting.
func (m *pulseMonitor) sample(now time.Time, st quic.ConnectionStats, q *pathQuality) (time.Duration, bool) {
	prev := m.last
	m.last = st
	sent := st.PacketsSent > prev.PacketsSent
	if st.PacketsReceived != prev.PacketsReceived {
		m.suspect = time.Time{}
	} else if sent && m.suspect.IsZero() {
		m.suspect = now
	}
	if sent && st.PacketsSent-prev.PacketsSent >= 3 {
		m.busyUntil = now.Add(3 * time.Second)
	}
	if !m.suspect.IsZero() && now.Sub(m.suspect) >= watchDeadline(st)/2 {
		m.suspect = time.Time{}
		q.strengthen(now)
		return busyPoll, true
	}
	if !m.suspect.IsZero() || now.Before(m.busyUntil) || q.stressed(now) {
		return busyPoll, false
	}
	return idlePoll, false
}

func (c *client) watch(ctx context.Context) {
	tick := time.NewTimer(idlePoll)
	defer tick.Stop()
	var prev *session
	var monitor pulseMonitor
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.mu.Lock()
			s := c.active
			c.mu.Unlock()
			if s == nil || s.Context().Err() != nil {
				prev = nil
				tick.Reset(idlePoll)
				continue
			}
			if prev != s {
				prev = s
				monitor = pulseMonitor{}
			}
			now := time.Now()
			next, stalled := monitor.sample(now, s.ConnectionStats(), &s.quality)
			if stalled || monitor.checkFlows(s, now) {
				monitor.lastCheck = now
				monitor.suspect = time.Time{}
				c.relayEvent("PULSE")
				c.repair(s)
				monitor.last = s.ConnectionStats()
			} else if c.pathMu.TryLock() {
				if c.relayNetwork != 0 {
					c.checkRelay()
				}
				c.pathMu.Unlock()
			}
			tick.Reset(next)
		}
	}
}

func (c *client) repair(s *session) {
	// A mobile network change must not queue behind the initial heartbeat.
	epoch := s.quality.migrations.Load()
	timeout := watchDeadline(s.ConnectionStats())
	if s.Context().Err() != nil || s.pulse(timeout) {
		return
	}
	s.quality.strengthen(time.Now())
	c.pathMu.Lock()
	defer c.pathMu.Unlock()
	c.mu.Lock()
	current, network := c.active, c.network
	c.mu.Unlock()
	if current != s || s.Context().Err() != nil || epoch != s.quality.migrations.Load() {
		return
	}
	if s.switchPath(network, 2*timeout) == nil && s.pulse(timeout) {
		c.relayEvent("REPAIRED")
		return
	}
	if s.Context().Err() != nil || s.pulse(timeout) {
		return
	}

	// Keep serving the old socket while a spare authenticates. Never replay data.
	spare := &client{addr: c.addr, cfg: c.cfg, network: network, traceQA: c.traceQA}
	ctx, cancel := context.WithTimeout(s.Context(), 3*time.Second)
	defer cancel()
	candidate, err := spare.get(ctx)
	if err != nil {
		return
	}
	if !candidate.pulse(timeout) || s.pulse(timeout) {
		spare.close()
		return
	}
	c.mu.Lock()
	if c.active != s || candidate.Context().Err() != nil {
		c.mu.Unlock()
		spare.close()
		return
	}
	c.active = candidate
	c.connects++
	c.handshake, c.group = spare.handshake, spare.group
	c.mu.Unlock()
	s.CloseWithError(0, "")
}

// Never record the raw error: OS and transport messages can contain endpoints.
func stopReason(err error) string {
	var idle *quic.IdleTimeoutError
	var closed *quic.ApplicationError
	var op *net.OpError
	switch {
	case errors.As(err, &idle):
		return "idle"
	case errors.As(err, &closed):
		return "application"
	case errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	case errors.Is(err, syscall.ENETDOWN):
		return "network-down"
	case errors.Is(err, syscall.ECONNABORTED):
		return "aborted"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.EACCES):
		return "permission"
	case errors.As(err, &op) && op.Op == "write":
		return "write"
	case errors.As(err, &op) && op.Op == "read":
		return "read"
	case errors.Is(err, net.ErrClosed):
		return "closed"
	default:
		return "other"
	}
}
