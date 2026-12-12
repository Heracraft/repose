package guest

import (
	"context"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/state"
)

// Burst cores (DECISIONS I-1126, reworked by I-1798). A guest of each
// class boots with more vCPUs than the class sells -- tiny 2, small 4,
// large 6, xl 8 -- and may use all of them whenever the host has the CPU.
// What keeps a guest's base whole on a busy host is not a cap: it is the
// guest's cgroup weight, which is proportional to the cores its class
// sells (I-737), and the placement rule that never commits more base
// cores than the host has (I-734). When the host has more demand than
// CPU, the kernel divides it by weight every few milliseconds, so every
// guest keeps at least its base and the rest goes by class; when it does
// not, nobody waits. The cores a tenant pays for are never taken away.
//
// I-1126 did this with a moving cpu.max instead: every guest held at its
// base and raised once a second while the whole host stayed under a gate.
// A cap is enforced per 100 ms period, so a large whose six vCPUs ran
// together spent its 200 ms in 33 and froze for the other 67, on a host
// that was two-thirds idle; every command in every guest paid it
// (2026-11-30, docs/research/cpu-share-2026-11-30.md).
//
// A cap is still written where a guest must not burst: an account past
// its period's allowance (SetBurst, I-1128) and a resting guest (I-818).
// It carries cpu.max.burst equal to its quota, so the guest's average is
// held to its base without freezing it on a spike (hostinfo.SetCgroupCPUMax).
//
// The loop reads every running guest's CPU time once a second, which is
// what meters burst for billing (I-1128), and reconciles each guest's
// cpu.max with what it should be, reading it back where it can: a daemon
// reload re-asserts the unit's own CPUQuota, the base, and the next tick
// lifts it again.

// FeatureBurst is the Hello feature that says this host boots guests at
// their class ceiling and runs the controller. An api sends no SetBurst
// to a host without it, and a host that says nothing boots every guest at
// its base, exactly as before.
const FeatureBurst = "burst"

// BurstTick is how often the controller reads the guests' CPU time and
// reconciles their caps.
const BurstTick = time.Second

// capUnlimited is the millicores value that means "no cap": cpu.max is
// "max". hostinfo.SetCgroupCPUMax and CgroupCPUMax both speak it.
const capUnlimited = 0

// burstState is the controller's memory between ticks.
type burstState struct {
	mu sync.Mutex
	// capMilli is each running guest's cap as the controller last wrote
	// it, in thousandths of a core; capUnlimited for none.
	capMilli map[string]uint64
	// usedUsec is each guest's last cpu.stat usage_usec.
	usedUsec map[string]uint64
	// allowed is the api's per-guest burst permission (SetBurst): false
	// once an account has used its period's allowance with overage off.
	// A guest absent from the map is allowed, which is the state a host
	// is in before the api has said anything.
	allowed map[string]bool
	// burstNS is burst CPU time not yet sent in a sample, in nanoseconds:
	// the time each guest used above its base share, summed per tick.
	burstNS map[string]uint64
	// last is when the previous tick read the counters.
	last time.Time
}

func newBurstState() *burstState {
	return &burstState{
		capMilli: map[string]uint64{},
		usedUsec: map[string]uint64{},
		allowed:  map[string]bool{},
		burstNS:  map[string]uint64{},
	}
}

// BurstAllowed reports whether this guest may burst. An unknown guest may:
// a host that has heard nothing from the api bursts, and the api stops it
// when the account's allowance runs out (DECISIONS I-1128).
func (m *Manager) BurstAllowed(guestID string) bool {
	if m.burst == nil {
		return false
	}
	m.burst.mu.Lock()
	v, ok := m.burst.allowed[guestID]
	m.burst.mu.Unlock()
	if ok {
		return v
	}
	// Not yet in this process's memory: the stored answer, so a hostd
	// restart keeps the api's withdrawal (DECISIONS I-1128).
	g, err := m.d.State.GetGuest(guestID)
	if err != nil || g == nil {
		return true
	}
	return !g.BurstDenied
}

// SetBurstAllowed records the api's permission for one guest and, when it
// is withdrawn, puts the guest back at its base in this call rather than
// at the next tick. It is a state, not an event: the same value twice
// changes nothing, which is what lets the api resend it (CLAUDE.md, "Every
// host and guest operation is idempotent").
func (m *Manager) SetBurstAllowed(guestID string, allowed bool) {
	if err := m.d.State.SetBurstAllowed(guestID, allowed); err != nil {
		m.d.Log.Warn("burst permission not stored", "event", "burst", "guest_id", guestID, "err", err.Error())
	}
	if m.burst == nil {
		return
	}
	m.burst.mu.Lock()
	m.burst.allowed[guestID] = allowed
	m.burst.mu.Unlock()
	if g, err := m.d.State.GetGuest(guestID); err == nil && g != nil && g.State == StateRunning {
		if m.restSaved(g) {
			// A frozen guest has no hypervisor or cgroup until its thaw
			// (DECISIONS I-1818, I-2098); the permission is stored above
			// and the first tick after the thaw applies it.
			m.forgetBurstUsage(guestID)
			return
		}
		m.writeBurstCap(guestID, m.burstCapFor(g))
	}
}

// BurstNSDelta takes the burst nanoseconds counted for a guest since the
// last call and resets its counter. The sampler calls it once a minute, so
// a sample carries the whole minute's burst and nothing is counted twice.
func (m *Manager) BurstNSDelta(guestID string) uint64 {
	if m.burst == nil {
		return 0
	}
	m.burst.mu.Lock()
	defer m.burst.mu.Unlock()
	v := m.burst.burstNS[guestID]
	delete(m.burst.burstNS, guestID)
	return v
}

// BurstCapMillicores is the most CPU the guest may use now, in
// thousandths of a core: its class ceiling when it runs uncapped, its base
// when it is held there, 0 when the controller has written nothing for it.
// It is GuestSample.burst_cap_millicores.
func (m *Manager) BurstCapMillicores(guestID string) uint64 {
	if m.burst == nil {
		return 0
	}
	m.burst.mu.Lock()
	v, ok := m.burst.capMilli[guestID]
	m.burst.mu.Unlock()
	if !ok {
		return 0
	}
	if v != capUnlimited {
		return v
	}
	g, err := m.d.State.GetGuest(guestID)
	if err != nil || g == nil {
		return 0
	}
	return uint64(Classes[g.Class].CeilingVCPUs) * 1000
}

// forgetBurst drops a gone guest's controller state, so a destroyed id
// does not keep a cursor or an unsent burst delta for ever.
func (m *Manager) forgetBurst(guestID string) {
	if m.burst == nil {
		return
	}
	m.burst.mu.Lock()
	delete(m.burst.capMilli, guestID)
	delete(m.burst.usedUsec, guestID)
	delete(m.burst.burstNS, guestID)
	delete(m.burst.allowed, guestID)
	m.burst.mu.Unlock()
}

// BurstResetAll puts every running guest where it belongs at hostd's
// start, before the first tick: uncapped when it may burst, at its base
// when its account is past the allowance or it is resting. A hostd that
// died between a SetBurst and its write leaves nothing behind this.
func (m *Manager) BurstResetAll(ctx context.Context) {
	if m.burst == nil {
		return
	}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		m.d.Log.Error("burst: state read failed", "event", "burst", "err", err.Error())
		return
	}
	n := 0
	for _, g := range gs {
		if g.State != StateRunning || m.restSaved(g) {
			continue
		}
		if m.writeBurstCap(g.GuestID, m.burstCapFor(g)) {
			n++
		}
	}
	m.d.Log.Info("burst caps set", "event", "burst", "count", n)
}

// BurstLoop runs the controller until ctx ends. Nothing runs on a host
// without the feature: the caller does not start it.
func (m *Manager) BurstLoop(ctx context.Context) {
	m.BurstResetAll(ctx)
	t := time.NewTicker(BurstTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.BurstTickOnce(ctx)
		}
	}
}

// burstCapFor is the cap a running guest should have: none while it may
// burst, its base while its account is past the allowance (I-1128) or it
// is resting (I-818), and its base on a class with no ceiling above it.
func (m *Manager) burstCapFor(g *state.Guest) uint64 {
	class := Classes[g.Class]
	base := uint64(class.MilliVCPUs)
	if class.CeilingVCPUs*1000 <= class.MilliVCPUs {
		return base
	}
	if !m.BurstAllowed(g.GuestID) || m.restingMark(g.GuestID) != nil {
		return base
	}
	return capUnlimited
}

// BurstTickOnce is one pass of the controller: count the CPU time each
// running guest used above its base (I-1128) and put each guest's cap
// where burstCapFor says. Exported so a test can drive it tick by tick.
func (m *Manager) BurstTickOnce(ctx context.Context) {
	if m.burst == nil || m.d.CgroupCPUUsage == nil || m.d.SetCgroupCPUMax == nil {
		return
	}
	now := m.d.Now()
	gs, err := m.d.State.ListGuests()
	if err != nil {
		m.d.Log.Error("burst: state read failed", "event", "burst", "err", err.Error())
		return
	}
	m.burst.mu.Lock()
	dt := time.Duration(0)
	if !m.burst.last.IsZero() {
		dt = now.Sub(m.burst.last)
	}
	m.burst.last = now
	m.burst.mu.Unlock()
	dtUsec := uint64(dt.Microseconds())

	for _, g := range gs {
		if g.State != StateRunning || m.restSaved(g) {
			// A frozen guest has no hypervisor and no cgroup to cap
			// (DECISIONS I-1818); its thaw starts a unit at the base and
			// the next tick sets it.
			m.forgetBurstUsage(g.GuestID)
			continue
		}
		m.reconcileBurstCap(g.GuestID, m.burstCapFor(g))

		v, err := m.d.CgroupCPUUsage(GuestCgroup(g.GuestID))
		if err != nil {
			continue
		}
		base := uint64(Classes[g.Class].MilliVCPUs)
		m.burst.mu.Lock()
		prev, seen := m.burst.usedUsec[g.GuestID]
		m.burst.usedUsec[g.GuestID] = v
		if seen && dtUsec > 0 {
			// Burst is time above the base share, counted each tick
			// rather than from a minute's average: a guest that uses
			// three cores for thirty seconds and none for thirty
			// averages 1.5, which bills a small for half what it used
			// (proposal §8, DECISIONS I-1128).
			if d := counterDelta(prev, v); d*1000 > base*dtUsec {
				m.burst.burstNS[g.GuestID] += d*1000 - base*dtUsec
			}
		}
		m.burst.mu.Unlock()
	}
	m.gateMetric(true)
}

// reconcileBurstCap writes want when the guest's cpu.max is not already
// it: read back from the cgroup where hostd can, so a daemon reload that
// put the unit's base back is undone, and from the controller's memory
// where it cannot.
func (m *Manager) reconcileBurstCap(guestID string, want uint64) {
	if m.d.CgroupCPUMax != nil {
		if cur, err := m.d.CgroupCPUMax(GuestCgroup(guestID)); err == nil {
			m.burst.mu.Lock()
			last, seen := m.burst.capMilli[guestID]
			m.burst.mu.Unlock()
			if cur == want && seen && last == want {
				return
			}
			if cur != want {
				m.forgetBurstCap(guestID)
			}
		}
	}
	m.writeBurstCap(guestID, want)
}

func (m *Manager) gateMetric(open bool) {
	if m.d.Metrics == nil {
		return
	}
	v := 0.0
	if open {
		v = 1
	}
	m.d.Metrics.BurstGateOpen.Set(v)
}

func (m *Manager) forgetBurstUsage(guestID string) {
	m.burst.mu.Lock()
	delete(m.burst.usedUsec, guestID)
	delete(m.burst.capMilli, guestID)
	m.burst.mu.Unlock()
}

func (m *Manager) forgetBurstCap(guestID string) {
	m.burst.mu.Lock()
	delete(m.burst.capMilli, guestID)
	m.burst.mu.Unlock()
}

// writeBurstCap writes a guest's cpu.max when it differs from the cap the
// controller last wrote, and records it; milli is capUnlimited for none.
// It reports whether it wrote.
func (m *Manager) writeBurstCap(guestID string, milli uint64) bool {
	if m.burst == nil || m.d.SetCgroupCPUMax == nil {
		return false
	}
	m.burst.mu.Lock()
	cur, seen := m.burst.capMilli[guestID]
	m.burst.mu.Unlock()
	if seen && cur == milli {
		return false
	}
	if err := m.d.SetCgroupCPUMax(GuestCgroup(guestID), milli); err != nil {
		m.d.Log.Warn("burst: cpu.max not written", "event", "burst", "guest_id", guestID, "err", err.Error())
		return false
	}
	m.burst.mu.Lock()
	m.burst.capMilli[guestID] = milli
	m.burst.mu.Unlock()
	if m.d.Metrics != nil {
		m.d.Metrics.BurstCapMillicores.Set(float64(milli))
	}
	return true
}

// GuestCgroup is a guest unit's cgroup path under the unified hierarchy.
// guest@<id> sets Slice=guests.slice (unit.go), so the path is fixed and
// the controller does not spend a `systemctl show` per guest per second to
// learn it.
func GuestCgroup(guestID string) string { return "/guests.slice/" + GuestUnit(guestID) + ".service" }

// bootVCPUs is the vCPU count a guest of this class boots with: its
// ceiling on a host that bursts, the base its class sells on every other
// host (DECISIONS I-1126). The hypervisor takes one number and cannot
// change it on a running guest, so the ceiling has to be there from the
// first boot and the cgroup is what holds the guest to its base. A guest
// started before the flag went on keeps the count it has until its next
// cold start -- a park and restore carries the saved state's count, as
// I-784 recorded -- and runs at its base, which is what it has today.
func (m *Manager) bootVCPUs(class Class) uint32 {
	if m.cfg.Burst && class.CeilingVCPUs > class.VCPUs {
		return class.CeilingVCPUs
	}
	return class.VCPUs
}

// setBurst answers the api's SetBurst (DECISIONS I-1128). A host without
// the feature refuses it, so an api that sends one to a host whose Hello
// never named `burst` learns so rather than believing the guest is held
// at its base. An unknown guest is not found; everything else is the
// state write, which is idempotent.
func (m *Manager) setBurst(c *hostdv1.SetBurst) *Error {
	if c.GuestId == "" {
		return errf(CodeInvalidArgument, "guest_id is required")
	}
	if m.burst == nil {
		return errf(CodeInvalidArgument, "this host does not burst")
	}
	g, err := m.d.State.GetGuest(c.GuestId)
	if err != nil || g == nil {
		return errf(CodeNotFound, "no such guest")
	}
	m.SetBurstAllowed(c.GuestId, c.Allowed)
	m.d.Log.Info("burst permission set", "event", "burst", "guest_id", c.GuestId, "allowed", c.Allowed)
	return nil
}
