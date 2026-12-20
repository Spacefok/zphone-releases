package main

import (
	"crypto/subtle"
	"encoding/binary"
	"math/bits"
	"time"
)

// Only negotiated Echo sessions use the two bits above the 62-bit stream ID.
// Four consecutive small datagrams share one XOR repair symbol. No data waits
// for the group to fill. Large datagrams retain the original BEEEPS framing.
const (
	echoData     uint64 = 1 << 62
	echoParity   uint64 = 1 << 63
	echoFlags           = echoData | echoParity
	echoLimit           = 512
	echoSpan            = 120 * time.Millisecond
	echoLifetime        = 200 * time.Millisecond
)

type symbol struct {
	size uint16
	used int
	data [echoLimit]byte
}

func (s *symbol) add(length uint16, b []byte) {
	s.size ^= length
	s.used = max(s.used, len(b))
	subtle.XORBytes(s.data[:], s.data[:], b)
}

type echoSender struct {
	seq    uint32
	start  time.Time
	sum    symbol
	policy reflexPolicy
}

func (e *echoSender) send(id uint64, b []byte, now time.Time, emit func([]byte) error) error {
	// Sparse traffic must not consume protection slots in the next burst.
	if e.seq%4 != 0 && now.Sub(e.start) > echoSpan {
		e.seq = (e.seq + 3) &^ 3
	}
	seq := e.seq
	e.seq++
	if seq%4 == 0 {
		e.start = now
		e.sum = symbol{}
	}
	data := binary.BigEndian.AppendUint64(nil, id|echoData)
	data = binary.BigEndian.AppendUint32(data, seq)
	if err := emit(append(data, b...)); err != nil {
		return err
	}
	e.sum.add(uint16(len(b)), b)
	if seq%4 != 3 {
		return nil
	}
	parity := binary.BigEndian.AppendUint64(nil, id|echoParity)
	parity = binary.BigEndian.AppendUint32(parity, seq&^3)
	parity = binary.BigEndian.AppendUint16(parity, e.sum.size)
	parity = append(parity, e.sum.data[:e.sum.used]...)
	if e.policy.lean && seq/4%4 != 0 {
		e.policy.deferred.Store(&repairSymbol{seq &^ 3, e.start.Add(echoLifetime), parity})
		return nil
	}
	return emit(parity)
}

type echoGroup struct {
	base  uint32
	first time.Time
	seen  byte
	sum   symbol
}

// One writer per direction. A fixed replay window prevents a late original
// from delivering an already reconstructed packet a second time.
type echoReceiver struct {
	latest  uint32
	started bool
	groups  [8]echoGroup
	gaps    gapDetector
}

func (e *echoReceiver) push(kind uint64, b []byte, now time.Time, deliver func([]byte)) {
	if len(b) < 5 {
		return
	}
	seq := binary.BigEndian.Uint32(b)
	base := seq &^ 3
	b = b[4:]
	flag := byte(1 << (seq % 4))
	length := uint16(len(b))
	if kind == echoParity {
		if seq != base || len(b) < 3 {
			return
		}
		flag = 16
		length = binary.BigEndian.Uint16(b)
		b = b[2:]
	} else if kind != echoData {
		return
	}
	if len(b) > echoLimit {
		return
	}
	if !e.started || int32(base-e.latest) > 0 {
		e.latest = base
		e.started = true
	} else if e.latest-base >= uint32(4*len(e.groups)) {
		return
	}
	g := &e.groups[(base/4)%uint32(len(e.groups))]
	if g.first.IsZero() || g.base != base {
		*g = echoGroup{base: base, first: now}
	}
	if g.seen&flag != 0 {
		return
	}
	g.seen |= flag
	g.sum.add(length, b)
	if flag != 16 {
		deliver(b)
	}
	if g.seen&16 == 0 || bits.OnesCount8(g.seen) != 4 || now.Sub(g.first) > echoLifetime {
		return
	}
	n := int(g.sum.size)
	if n == 0 || n > g.sum.used {
		return
	}
	g.seen = 31
	deliver(append([]byte(nil), g.sum.data[:n]...))
}
