package guest

import (
	"context"
	"time"
)

// Page cache on an owned host whose memory runs short (DECISIONS I-2696).
// Each machine may use the host's whole memory (I-1626), and one that
// writes fills its own page cache as fast as it writes: 30 GB written took
// 27.9 of a host's 30.8 GB, and the kernel killed a neighbour for it (lab,
// 2026-12-24). The look was once a sample, under 1 GiB free, by then
// seconds too late.
//
// Under cacheFree the machine that took the most memory over the guard's
// window gives up its page cache, again and again until the host has room.
// One that took none is asked only under half of cacheFree, the largest
// first: a machine that reads the same files over and over keeps them
// beside one that writes. A machine whose drop gave back little holds
// programs' memory or pages its disk has not taken yet: it is let alone for
// a while. Nothing is limited and nothing stays set, so a hostd that goes
// away or back to an older one leaves no machine slowed. With hostd away
// the kernel's OOM killer is what is left, and it takes the machine that
// holds the most (OOMAdj).
const (
	// The host is short under the smaller of the two, a fifth of its memory.
	cacheFreeMax   = 6 << 30
	cacheFreeShare = 5
	// cacheMin is the least a machine holds to be asked.
	cacheMin = 1 << 30
	// cacheGave is a drop that helped. After one that did not a machine is
	// let alone for cacheNothing, and twice as long each time, up to
	// cacheMost: its programs need the little cache it has.
	cacheGave    = 512 << 20
	cacheNothing = 10 * time.Second
	cacheMost    = 5 * time.Minute
	// cacheTurn is how long the others wait for the one that was asked, so
	// a reader keeps its files while a writer lets go of its own; one that
	// does not answer holds them up no longer.
	cacheTurn = 6 * time.Second
	// cacheWait bounds one machine's answer; free page reporting then
	// hands the pages back within cacheSettle.
	cacheWait   = 20 * time.Second
	cacheSettle = 2 * time.Second
)

// cacheScript is dropScript without its sync, which would wait for the
// disk the machine is filling: written pages go now, the others next time.
const cacheScript = "echo 1 > /proc/sys/vm/drop_caches; if [ -w /proc/sys/vm/compact_memory ]; then echo 1 > /proc/sys/vm/compact_memory; fi"

// took is all the memory a guest took over its window, whatever it gave
// back meanwhile: a writer that has just let go of its cache still counts.
func took(h []memSample) (n uint64) {
	for i := 1; i < len(h); i++ {
		if h[i].bytes > h[i-1].bytes {
			n += h[i].bytes - h[i-1].bytes
		}
	}
	return n
}

// cacheAsk is when a guest may be asked again, and how long it was let
// alone after its last drop, 0 after one that helped.
type cacheAsk struct {
	next  time.Time
	alone time.Duration
}

func (m *Manager) cacheFree() uint64 {
	return min(uint64(cacheFreeMax), m.cfg.TotalMemBytes/cacheFreeShare)
}

// cacheTick is one look, with the memory guard's: free is what ownedFree
// read, and memHist what each running guest holds.
func (m *Manager) cacheTick(now time.Time, free uint64) {
	// Without free page reporting (a Mac) a guest's freed pages stay the
	// hypervisor's.
	if free >= m.cacheFree() || !m.cfg.FreePageReporting {
		return
	}
	o := &m.owned
	o.mu.Lock()
	for id := range o.cacheNext {
		if _, ok := o.memHist[id]; !ok {
			delete(o.cacheNext, id)
		}
	}
	low := free < m.cacheFree()/2
	if now.Before(o.cacheTurn) && !low {
		o.mu.Unlock()
		return
	}
	ask, held, grew, turn := "", uint64(0), uint64(0), time.Time{}
	for id, h := range o.memHist {
		if len(h) == 0 || now.Before(o.cacheNext[id].next) {
			continue
		}
		b, g := h[len(h)-1].bytes, took(h)
		if g < OwnedGuardGrowthBytes {
			if g = 0; !low {
				continue
			}
		}
		if b >= cacheMin && (g > grew || (g == grew && b > held)) {
			ask, held, grew = id, b, g
		}
	}
	if ask != "" {
		if o.cacheNext == nil {
			o.cacheNext = map[string]cacheAsk{}
		}
		o.cacheNext[ask] = cacheAsk{now.Add(cacheWait + cacheSettle), o.cacheNext[ask].alone} // until it answers
		o.cacheTurn = now.Add(cacheTurn)
		turn = o.cacheTurn
	}
	o.mu.Unlock()
	if ask == "" {
		return
	}
	// Off the guard's loop: no guest may hold it up.
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		m.pressCache(ask, held, free, turn)
	}()
}

// pressCache has one guest drop its page cache, notes whether that gave the
// host anything, and ends its turn.
func (m *Manager) pressCache(id string, held, free uint64, turn time.Time) {
	ctx, cancel := context.WithTimeout(m.ctx, cacheWait)
	defer cancel()
	t0 := m.d.Now()
	ok := false
	if sess, err := m.session(id); err == nil && m.restingMark(id) == nil && m.argsHaveBalloon(id) {
		r, xerr := sess.Exec(ctx, []string{"/bin/sh", "-c", cacheScript}, uint32(cacheWait/time.Second), "")
		ok = xerr == nil && r.GetExitCode() == 0
	}
	if ok {
		select {
		case <-ctx.Done():
		case <-time.After(cacheSettle):
		}
	}
	after := held
	if b, err := m.d.GuestMemory(id); err == nil {
		after = b
	}
	now, gave := m.d.Now(), held-min(held, after)
	m.owned.mu.Lock()
	if a, here := m.owned.cacheNext[id]; here {
		alone := time.Duration(0)
		if gave < cacheGave {
			alone = min(max(cacheNothing, 2*a.alone), cacheMost)
		}
		m.owned.cacheNext[id] = cacheAsk{now.Add(alone), alone}
	}
	if m.owned.cacheTurn.Equal(turn) {
		m.owned.cacheTurn = time.Time{}
	}
	m.owned.mu.Unlock()
	m.d.Log.Info("the host is short of memory: a guest dropped its page cache", "event", "guest_reclaim", "reason", "pressure",
		"guest_id", id, "free_bytes", free, "held_bytes", held, "gave_bytes", gave, "ok", ok, "duration_ms", now.Sub(t0).Milliseconds())
}
