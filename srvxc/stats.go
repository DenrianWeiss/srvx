package srvxc

import "sync/atomic"

// StreamStats counts local stream payload bytes, excluding the srvxd framing.
// TXFallback is the subset of TXPlain sent because a shared slot was busy.
// RXPlain includes ordinary frames chosen by the relay for any reason.
type StreamStats struct {
	TXRing, TXPlain, TXFallback, RXRing, RXPlain uint64
}

type streamCounters struct {
	txRing, txPlain, txFallback, rxRing, rxPlain atomic.Uint64
}

func (s *Stream) Stats() StreamStats {
	return StreamStats{TXRing: s.stats.txRing.Load(), TXPlain: s.stats.txPlain.Load(),
		TXFallback: s.stats.txFallback.Load(), RXRing: s.stats.rxRing.Load(), RXPlain: s.stats.rxPlain.Load()}
}

func (s *Stream) countRead(n int) {
	if s.rxFrame {
		s.stats.rxRing.Add(uint64(n))
	} else {
		s.stats.rxPlain.Add(uint64(n))
	}
}
