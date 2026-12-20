package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/quic-go/quic-go"
)

type standbyPath struct {
	network  uint64
	path     *quic.Path
	checked  time.Time
	retryAt  time.Time
	failures int
}

const relayFresh = 20 * time.Second

func (c *client) relayEvent(name string) {
	if c.traceQA {
		fmt.Fprintln(os.Stderr, "QA_RELAY", time.Now().UnixMilli(), name)
	}
}

// Only send QUIC validation traffic on a second physical network. The Android
// default-network notification, not a probe, authorizes a data path switch.
func (c *client) prepareRelay(network uint64) {
	c.pathMu.Lock()
	defer c.pathMu.Unlock()
	c.relayNetwork = network
	c.checkRelay()
}

func (c *client) checkRelay() {
	c.mu.Lock()
	s, current := c.active, c.network
	c.mu.Unlock()
	if s == nil || s.Context().Err() != nil {
		return
	}
	network := c.relayNetwork
	if r := s.standby; r != nil {
		if r.network != network || current == network {
			r.path.Close()
			s.standby = nil
		} else {
			interval := relayFresh / 2
			if s.quality.stressed(time.Now()) {
				interval /= 2
			}
			if time.Since(r.checked) < interval || time.Now().Before(r.retryAt) {
				return
			}
			ctx, cancel := context.WithTimeout(s.Context(), time.Second)
			defer cancel()
			if r.path.Probe(ctx) == nil {
				r.checked = time.Now()
				r.failures = 0
				c.relayEvent("REFRESH")
				return
			}
			// A temporary failure on a sleeping radio does not require another
			// socket. Revalidate this path, without switching onto it unproven.
			r.failures++
			if r.failures < 3 {
				r.retryAt = time.Now().Add(time.Duration(r.failures) * 3 * time.Second)
				c.relayEvent("RETRY")
				return
			}
			r.path.Close()
			s.standby = nil
			c.relayNetwork = 0
			c.relayEvent("EXPIRED")
			return
		}
	}
	// Reserve the last path for an actual migration, not speculation.
	if network == 0 || current == network || s.pathCount >= 7 {
		return
	}
	path, err := s.probePath(network, time.Second)
	if err != nil {
		c.relayNetwork = 0
		c.relayEvent("UNAVAILABLE")
		return
	}
	s.standby = &standbyPath{network: network, path: path, checked: time.Now()}
	c.relayEvent("READY")
}

func (s *session) useStandby(network uint64) bool {
	r := s.standby
	if r == nil || r.network != network {
		return false
	}
	s.standby = nil
	if r.failures != 0 || time.Since(r.checked) > relayFresh {
		r.path.Close()
		return false
	}
	return s.activate(r.path) == nil
}
