package guest

import (
	"context"
	"time"
)

// The memory guard on a Mac (DECISIONS I-2698). macOS compresses and
// swaps before it runs out, so no figure of free memory says when it is
// short: with 3.9 GB in swap and 150 MB/s written to it, a 16 GB Mac
// still had 1.7 GB "free" and every agent went on (the owner's Mac mini,
// 2026-12-24). hostd therefore reads what macOS says itself. At warn,
// the machines give their memory back (ownedReclaim, SaveRests). A Mac
// that keeps swapping is reported short of memory (MemoryShort), for the
// user to act on. Only at critical, where macOS begins to end programs by
// itself and a VM is the largest one it finds, does hostd stop a machine:
// the one whose use grew most over the window. When none grew, the memory
// went to something else on the Mac, and no machine is stopped for it.
const (
	PressureLook = 5 * time.Second
	// PressureCriticalHold is how long macOS says critical before a
	// machine is stopped.
	PressureCriticalHold = 30 * time.Second
	// SwapWindow and SwapShortBytes: a Mac that wrote this much to swap
	// over the window is short of memory.
	SwapWindow     = time.Minute
	SwapShortBytes = 512 << 20
)

// macOS's kern.memorystatus_vm_pressure_level.
const (
	pressureWarn     = 2
	pressureCritical = 4
)

// MemoryShort reports whether the host has been swapping for want of
// memory over the last minute (Heartbeat.memory_short).
func (m *Manager) MemoryShort() bool { return m.memoryShort.Load() }

// pressureGuardTick is one look of the guard, at most every PressureLook.
// An unreadable pressure stops nothing and says nothing.
func (m *Manager) pressureGuardTick(ctx context.Context) {
	now := m.d.Now()
	o := &m.owned
	o.mu.Lock()
	if now.Sub(o.lastPressLook) < PressureLook {
		o.mu.Unlock()
		return
	}
	o.lastPressLook = now
	o.mu.Unlock()
	level, swapped, held, err := m.d.MemPressure()
	if err != nil {
		return
	}
	m.othersHeld.Store(held - min(held, m.vmsHeld.Load()))
	if level >= pressureWarn {
		m.recordOwnUse(ctx, now)
	}
	o.mu.Lock()
	o.swapHist = append(o.swapHist, memSample{now, swapped})
	for now.Sub(o.swapHist[0].at) > SwapWindow {
		o.swapHist = o.swapHist[1:]
	}
	short := level >= pressureWarn && swapped > o.swapHist[0].bytes && swapped-o.swapHist[0].bytes >= SwapShortBytes
	if level < pressureCritical {
		o.criticalSince, o.criticalTold = time.Time{}, false
	} else if o.criticalSince.IsZero() {
		o.criticalSince = now
	}
	due := !o.criticalSince.IsZero() && now.Sub(o.criticalSince) >= PressureCriticalHold && now.Sub(o.lastGuard) >= PressureCriticalHold
	told := o.criticalTold
	o.mu.Unlock()
	if m.memoryShort.Swap(short) != short {
		m.d.Log.Info("host memory short changed", "event", "host_memory_short", "short", short, "level", level)
	}
	if short && m.d.Voice != nil {
		m.d.Voice.Evict("memory_short")
	}
	if !due {
		return
	}
	id, grew := m.grewMost(now)
	if grew < OwnedGuardGrowthBytes {
		if !told {
			m.d.Log.Warn("the host is out of memory and no guest is growing: none stopped", "event", "guest_memory_guard")
			o.mu.Lock()
			o.criticalTold = true
			o.mu.Unlock()
		}
		return
	}
	m.guardOOMStop(ctx, now, id, "grew", grew)
}

// recordOwnUse adds what each awake guest says it uses now to its window.
// Its own figure: what macOS holds for a VM stays at the VM's peak and
// shows no growth. Resting guests are dropped from the window, and a guest
// in the middle of a wipe is skipped since the wipe reads as use.
func (m *Manager) recordOwnUse(ctx context.Context, now time.Time) {
	running, err := m.guestsWithMemory()
	if err != nil {
		return
	}
	read := map[string]uint64{}
	for id := range running {
		if m.restingMark(id) != nil {
			delete(running, id)
			continue
		}
		if m.wiping(id) {
			continue
		}
		sess, serr := m.session(id)
		if serr != nil {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		r, err := sess.Sample(sctx)
		cancel()
		if err == nil && r.GetMemUsedBytes() > 0 {
			read[id] = min(r.GetMemUsedBytes(), maxGuestMem)
		}
	}
	m.recordUse(now, running, read)
}
