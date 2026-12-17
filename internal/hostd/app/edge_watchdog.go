package app

import "time"

const (
	// edgeStaleAfter is the handshake age threshold before a sending tunnel
	// with zero received bytes triggers a UDP rebind + DNS re-resolve
	// (DECISIONS I-1068, I-2595).
	edgeStaleAfter = 180 * time.Second
	// edgeRebindMinInterval caps consecutive successful rebinds.
	edgeRebindMinInterval = 600 * time.Second
)

// edgeWatchdog tracks WireGuard handshake age and byte counters to detect
// one-way NAT blackholes and edge DNS IP flips (DECISIONS I-1068, I-2595).
type edgeWatchdog struct {
	staleAfter  time.Duration
	minInterval time.Duration

	havePrev   bool
	prevRX     uint64
	prevTX     uint64
	lastRebind time.Time
}

func newEdgeWatchdog() *edgeWatchdog {
	return &edgeWatchdog{
		staleAfter:  edgeStaleAfter,
		minInterval: edgeRebindMinInterval,
	}
}

func (w *edgeWatchdog) reset() {
	w.havePrev = false
	w.prevRX = 0
	w.prevTX = 0
	w.lastRebind = time.Time{}
}

// shouldRebind updates the sample window and reports whether the tunnel looks
// one-way (sending with no reply past staleAfter) and is outside minInterval.
// Callers invoke markRebound(now) only when Rebind succeeds so transient DNS
// errors retry on the next health tick rather than waiting minInterval.
func (w *edgeWatchdog) shouldRebind(now time.Time, handshakeSec int64, rx, tx uint64) (bool, time.Duration) {
	var age time.Duration
	if handshakeSec > 0 {
		age = now.Sub(time.Unix(handshakeSec, 0))
		if age < 0 {
			age = 0
		}
	} else {
		age = w.staleAfter
	}
	if !w.havePrev {
		w.havePrev = true
		w.prevRX = rx
		w.prevTX = tx
		return false, age
	}
	oneWay := age >= w.staleAfter && tx > w.prevTX && rx <= w.prevRX
	w.prevRX = rx
	w.prevTX = tx
	if !oneWay {
		return false, age
	}
	if !w.lastRebind.IsZero() && now.Sub(w.lastRebind) < w.minInterval {
		return false, age
	}
	return true, age
}

func (w *edgeWatchdog) markRebound(now time.Time) {
	w.lastRebind = now
}
