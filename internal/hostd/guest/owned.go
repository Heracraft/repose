package guest

import (
	"context"
	"maps"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hostd/state"
)

// A host the user owns shares its memory between its guests (owner's
// ruling, 2026-11-25; DECISIONS I-1626). On such a host a guest has no
// size: every guest boots with the host's placeable memory and every
// vCPU, the guests share the host, and memory a guest is not using goes
// back to it (free page reporting, the idle guest's page cache dropped,
// the host's compressed swap). When memory truly runs out the kernel
// kills a guest, never the appliance's own services, and the most
// recently started guest first; hostd reports that guest stopped with
// ReasonOOMKilled.

// FeatureShared is the Hello feature an owned host's hostd names: its
// guests share the host and it reports real free memory, so the api
// places on it by that figure and not by class (the api's owned placement, PR #213). An owned host
// without it is a hostd from before I-1626 and keeps class arithmetic.
const FeatureShared = "shared"

// OwnedReserveBytes is what an owned host keeps for itself: what the
// appliance's own processes and the kernel hold with one idle guest
// running, measured on the lab Mac, plus a margin (DECISIONS I-1628):
// about 300 MB measured (the appliance's processes 131 MB, kernel slab,
// stacks and page tables 160 MB, the hypervisor's own 4 MB), 512 MiB
// kept. guests.slice's MemoryMax is the host's memory less this, and so
// is the memory each guest boots with.
const OwnedReserveBytes = 512 << 20

// OwnedStartFreeBytes is the free memory a guest needs to start on an
// owned host: what FreeMemBytes reports, the host's own figure, not a
// reservation (the api's scheduler.OwnedStartFreeBytes, PR #213;
// the two are one number).
const OwnedStartFreeBytes = 1 << 30

// ReasonOOMKilled is the GuestStateChanged reason of a guest the kernel's
// OOM killer stopped on an owned host: the guest is `stopped`, its volume
// intact, and the api names the host and the cause (agreed with the api
// side in the sharing program, 2026-11-25).
const ReasonOOMKilled = "oom_killed"

// OOMAdj is every owned guest's oom_score_adj. The kernel picks the process
// with the highest oom_score, its share of the host's memory in thousandths
// plus this: with one number for all, the guest that holds the most goes
// first (DECISIONS I-2696). The newest went first until then (I-1626), and
// a neighbour with 10 GB died for one that had taken 20 (lab, 2026-12-25).
// Every guest stays above the host's services, which keep systemd's 0 and,
// for hostd, -900.
const OOMAdj = 1000

// Reclaim on an owned host. A guest is idle when its hypervisor's unit
// used under IdleCPUShare of one vCPU over a sample, host-side: an idle
// 8-vCPU guest on the M4 appliance costs 4.7 percent of one there (the
// lab, 2026-11-25 19:01Z; 1.3 percent inside the guest), and a build or
// an agent at work costs whole vCPUs, so a tenth sits between them; IdleSamples such samples in a
// row drop its page cache once, until it is busy again. A host short of
// memory is cachepress.go's.
const (
	IdleCPUShare = 0.10
	IdleSamples  = 5
	// PressureFreeBytes free is when every machine of a Mac wipes.
	PressureFreeBytes = 1 << 30
)

// PressureEvery bounds how often that runs.
var PressureEvery = 5 * time.Minute

// dropScript is what dropGuestCache runs in the guest. compact_memory
// exists only in a kernel built with compaction.
const dropScript = "sync; echo 1 > /proc/sys/vm/drop_caches; if [ -w /proc/sys/vm/compact_memory ]; then echo 1 > /proc/sys/vm/compact_memory; fi"

// OwnedNestedMinVCPUs and OwnedNestedMaxVCPUs bound the vCPUs each guest
// of an owned host under a hypervisor boots with, one per physical core
// of the host (DECISIONS I-2821). On a server with 4 cores a Go build
// took 21.0 s at two, 12.5 s at four and 9.6 s at eight, and three at
// once 25.9, 25.1 and 30.9 s: above the cores, busy guests slow each
// other.
const (
	OwnedNestedMinVCPUs uint32 = 2
	OwnedNestedMaxVCPUs uint32 = 4
)

// OwnedSliceCPUWeight is guests.slice's CPU weight on an owned host,
// half of system.slice's default 100, so the appliance's own services
// win the CPU they ask for (DECISIONS I-1640).
const OwnedSliceCPUWeight = 50

// ownedState is the reclaim's memory between samples.
type ownedState struct {
	mu         sync.Mutex
	idle       map[string]int  // guest id -> idle samples in a row
	dropped    map[string]bool // guest id -> cache dropped since it was last busy
	lastPress  time.Time
	lastSample time.Time
	// lowSince is when free memory went under the guard's floor, zero
	// while above it; lastGuard is the guard's last stop.
	lowSince, lastGuard time.Time
	// memHist is each running guest's memory over OwnedGuardWindow;
	// guarding the guests the guard has stopped and not yet seen go;
	// oomSeen the slice's oom_kill count already attributed.
	memHist  map[string][]memSample
	guarding map[string]bool
	// The disk guard's (diskguard.go, I-1992): its last look and last
	// stop; over OwnedDiskWindow the pool's used bytes, each running
	// guest's volume use and the bytes its cgroup wrote; each guest's
	// cgroup path; and the guests whose disk check did not finish at
	// their boot, with when they booted.
	lastDiskLook, lastDiskStop time.Time
	poolHist                   []diskSample
	diskHist, ioHist           map[string][]diskSample
	cgroups                    map[string]string
	unchecked                  map[string]time.Time
	lastUnattributed           time.Time
	// The memory guard's on a Mac (pressureguard.go): its last look, the
	// swap written over SwapWindow, since when macOS says critical, and
	// whether that was logged with no guest to stop.
	lastPressLook, criticalSince time.Time
	swapHist                     []memSample
	criticalTold                 bool
	oomSeen                      uint64
	// cacheNext is when each guest may be asked for its page cache again
	// (cachepress.go), and cacheTurn until when nobody else is.
	cacheNext map[string]cacheAsk
	cacheTurn time.Time
}

// classOf is the shape a guest of class boots with on this host: the
// class itself on the fleet, the host's whole shape on an owned host.
func (m *Manager) classOf(class string) Class {
	if m.cfg.Owned {
		return m.ownedClass()
	}
	return Classes[class]
}

// ownedClass is every vCPU the host has and its placeable memory: the
// host's memory less the reserve and the hypervisor's own overhead,
// rounded down to 128 MiB. No disk caps: the volume shares the pool.
func (m *Manager) ownedClass() Class {
	v := m.cfg.HostVCPUs
	if v == 0 {
		v = 1
	}
	var mib uint64
	if room := m.cfg.TotalMemBytes; room > m.cfg.HostReserveBytes+(OverheadMiB+128)<<20 {
		mib = (room-m.cfg.HostReserveBytes)>>20 - OverheadMiB
		mib -= mib % 128
	} else {
		mib = 128
	}
	if c := m.cfg.OwnedGuestMemMiB; c > 0 && mib > c {
		mib = c - c%128
	}
	return Class{VCPUs: v, MilliVCPUs: v * 1000, CeilingVCPUs: v, MemMiB: mib, Shared: true}
}

// ownedFreeBytes is the host's real free memory (DECISIONS I-1626): the
// kernel's MemAvailable, bounded by the room left under guests.slice's
// MemoryMax (total less the reserve, less what the slice holds).
// MemAvailable already leaves out what the appliance's processes hold, so
// the reserve is not taken from it a second time.
func (m *Manager) ownedFreeBytes() uint64 {
	free, _ := m.ownedFree()
	return free
}

// ownedFree is ownedFreeBytes, with ok false when /proc/meminfo could not
// be read (the guard acts only on a reading).
func (m *Manager) ownedFree() (uint64, bool) {
	if m.d.MemInfo == nil {
		return 0, false
	}
	total := m.cfg.TotalMemBytes
	t, avail, err := m.d.MemInfo()
	if err != nil {
		return 0, false
	}
	if t > 0 {
		total = t
	}
	if total <= m.cfg.HostReserveBytes {
		return 0, true
	}
	room := total - m.cfg.HostReserveBytes
	if m.d.GuestsSliceMemory != nil {
		if used, err := m.d.GuestsSliceMemory(); err == nil {
			if used >= room {
				return 0, true
			}
			room -= used
		}
	}
	return min(avail, room), true
}

// ownedRoom refuses a start or a create on an owned host that has less
// than OwnedStartFreeBytes free. The words "not enough free memory" are
// what the api maps to its sentence naming the host.
func (m *Manager) ownedRoom() *Error {
	if free := m.FreeMemBytes(); free < OwnedStartFreeBytes {
		return errf(CodeInsufficientCapacity, "not enough free memory: %d MiB free on this host, a machine starts with %d MiB", free>>20, uint64(OwnedStartFreeBytes)>>20)
	}
	return m.ownedCPURoom()
}

// OwnedThawFreeBytes is what a thaw leaves free on an owned host. A thaw
// takes all of a guest's memory within a second, where a start grows.
const OwnedThawFreeBytes = 512 << 20

// ownedThawFits reports whether a guest that held need bytes when it was
// saved fits beside what the host runs and the thaws under way. admitMu is
// held. A host whose memory cannot be read lets it through, as before: the
// guard and the OOM order are still there.
func (m *Manager) ownedThawFits(need uint64) bool {
	free, ok := m.ownedFree()
	if !ok {
		return true
	}
	for _, b := range m.thawing {
		need += b
	}
	return free >= need+OwnedThawFreeBytes
}

// ownedCPURoom refuses a start or a create on an owned host run with
// --owned-max-vcpus when the guests that hold vCPUs (every one not
// stopped, failed or destroyed) and the new one would boot with more than
// that together. Each counts at today's per-guest figure. Without the flag
// free memory alone decides (DECISIONS I-2821).
func (m *Manager) ownedCPURoom() *Error {
	limit, per := m.cfg.OwnedMaxVCPUs, m.ownedClass().VCPUs
	if limit == 0 {
		return nil
	}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return errf(CodeInternal, "listing guests: %v", err)
	}
	var taken uint32
	for _, g := range gs {
		switch g.State {
		case StateStopped, StateError, StateDestroying, StateDestroyed:
			continue
		}
		taken += per
	}
	if taken+per > limit {
		return errf(CodeInsufficientCapacity, "not enough free CPU: %d of %d vCPUs taken by running machines on this host, a machine starts with %d", taken, limit, per)
	}
	return nil
}

// memRoom is the memory refusal of a create, a restore and a start: a
// class's reservation on the fleet, real free memory on an owned host.
func (m *Manager) memRoom(class string) *Error {
	if m.cfg.Owned {
		return m.ownedRoom()
	}
	if m.FreeMemBytes() < (Classes[class].MemMiB+OverheadMiB)<<20 {
		return errf(CodeInsufficientCapacity, "not enough free memory for a %s guest", class)
	}
	return nil
}

// memRoomWait is memRoom, waiting for any in-flight freeze on a tight fleet
// host to finish releasing RAM before refusing a same-host async swap
// create/start (DECISIONS I-2587).
func (m *Manager) memRoomWait(ctx context.Context, class string) *Error {
	if err := m.memRoom(class); err == nil || m.cfg.Owned {
		return err
	}
	m.waitForInFlightFreeze(ctx, func() bool { return m.memRoom(class) == nil })
	return m.memRoom(class)
}

// levelOOM gives each running guest's hypervisor OOMAdj. A unit starts with
// it; this is for the guests an older hostd put in an order.
func (m *Manager) levelOOM(ctx context.Context) {
	if !m.cfg.Owned || m.d.SetOOMScoreAdj == nil {
		return
	}
	for _, r := range m.runningByAge(ctx) {
		if err := m.d.SetOOMScoreAdj(r.pid, OOMAdj); err != nil {
			m.d.Log.Warn("oom score not set", "event", "guest_oom_order", "guest_id", r.id, "err", err.Error())
		}
	}
}

// ownedReclaim drops the page cache of a guest of an owned host once it
// was idle for IdleSamples samples in a row, and has every machine of a Mac
// that is short of memory wipe what it freed. cpu is
// each sampled guest's CPU time since the last sample, for the running
// guests that answered one. Each drop runs on its own goroutine: the
// sampler never waits on a guest.
func (m *Manager) ownedReclaim(ctx context.Context, cpu map[string]uint64) {
	if !m.cfg.Owned {
		return
	}
	o := &m.owned
	now := m.d.Now()
	// A Mac's machines wipe what they freed when the Mac is short (wipe.go);
	// on Linux the page cache under pressure is cachepress.go's.
	press := m.cfg.WipeFreed && (m.FreeMemBytes() < PressureFreeBytes || (m.d.MemoryTight != nil && m.d.MemoryTight()))
	o.mu.Lock()
	secs := now.Sub(o.lastSample).Seconds()
	first := o.lastSample.IsZero()
	o.lastSample = now
	if first || secs <= 0 {
		// The first sample's CPU deltas start from nothing.
		o.mu.Unlock()
		return
	}
	if press && now.Sub(o.lastPress) < PressureEvery {
		press = false
	}
	if press {
		o.lastPress = now
	}
	var idle, all []string
	for id, ns := range cpu {
		all = append(all, id)
		if float64(ns) < IdleCPUShare*secs*1e9 {
			o.idle[id]++
		} else {
			o.idle[id], o.dropped[id] = 0, false
		}
		if o.idle[id] >= IdleSamples && !o.dropped[id] {
			o.dropped[id] = true
			idle = append(idle, id)
		}
	}
	for id := range o.idle {
		if _, ok := cpu[id]; !ok {
			delete(o.idle, id)
			delete(o.dropped, id)
		}
	}
	o.mu.Unlock()
	targets, why := idle, "idle"
	if press {
		targets, why = all, "pressure"
	}
	sort.Strings(targets)
	for _, id := range targets {
		go m.dropGuestCache(ctx, id, why)
	}
}

// dropGuestCache asks a guest with the balloon to write back and drop its
// page cache and then compact its free memory, so free page reporting
// hands the pages back to the host (the pause's write-back, pause.go).
// The compaction is the larger half: free page reporting returns only
// free blocks of 2 MiB or more (page_reporting_order 9), and on the M4 a
// large guest idle after builds held 6.28 GiB on the host, 4.24 after the
// drop and 1.82 after the compaction (the lab, 2026-11-25). A guest
// without the balloon keeps its cache: its dropped pages would stay with
// the hypervisor anyway. On a Mac the guest wipes its free memory instead
// (wipe.go).
func (m *Manager) dropGuestCache(ctx context.Context, id, why string) {
	if m.cfg.WipeFreed {
		m.wipeByID(ctx, id, why, 0, 1, wipeLeaveWorkMiB, wipeMinMiB)
		return
	}
	if !m.argsHaveBalloon(id) || m.restingMark(id) != nil {
		return
	}
	sess, err := m.session(id)
	if err != nil {
		return
	}
	dctx, cancel := context.WithTimeout(ctx, PrepareTimeout)
	defer cancel()
	r, xerr := sess.Exec(dctx, []string{"/bin/sh", "-c", dropScript}, uint32(PrepareTimeout/time.Second), "")
	result := "ok"
	if xerr != nil || r.GetExitCode() != 0 {
		result = "failed"
	}
	m.d.Log.Info("guest page cache dropped", "event", "guest_reclaim", "guest_id", id, "reason", why, "result", result)
}

// oomExit reports whether a guest unit that is no longer active was ended
// by the OOM killer: systemd sets Result=oom-kill when the kernel killed
// a process of the unit, whichever OOM it was (the guest's own, the
// slice's or the host's).
func (m *Manager) oomExit(ctx context.Context, g *state.Guest) bool {
	if props, err := m.d.Systemd.Show(ctx, GuestUnit(g.GuestID), "Result"); err == nil && props["Result"] == "oom-kill" {
		return true
	}
	// The appliance kernel's memory cgroup OOM kill left Result as it was
	// and the hypervisor's exit status 0 (pass-2 B1); guests.slice counts
	// it in memory.events, which outlives the dead guest's own cgroup.
	return m.sliceOOMKilled()
}

// sliceOOMKilled reports whether guests.slice's oom_kill count rose since
// hostd last attributed one, and takes the rise (DECISIONS I-1650).
func (m *Manager) sliceOOMKilled() bool {
	if m.d.SliceOOMKills == nil {
		return false
	}
	n, err := m.d.SliceOOMKills()
	if err != nil {
		return false
	}
	o := &m.owned
	o.mu.Lock()
	defer o.mu.Unlock()
	if n > o.oomSeen {
		o.oomSeen = n
		return true
	}
	return false
}

// initOOMSeen takes guests.slice's oom_kill count at hostd's start, so a
// kill from before it is not counted against a later death.
func (m *Manager) initOOMSeen() {
	if m.d.SliceOOMKills == nil {
		return
	}
	if n, err := m.d.SliceOOMKills(); err == nil {
		m.owned.mu.Lock()
		m.owned.oomSeen = n
		m.owned.mu.Unlock()
	}
}

// oomStopped records a guest the OOM killer took on an owned host: torn
// down like any dead guest, and `stopped` with ReasonOOMKilled rather
// than `error`, since nothing is wrong with it and a start brings it back.
func (m *Manager) oomStopped(ctx context.Context, id string) {
	m.guardStoppedUnit(ctx, id, ReasonOOMKilled, GuestUnit(id))
}

// guardStopped is oomStopped with the reason of the guard that stopped
// it: ReasonOOMKilled, or ReasonDiskFull for the disk guard (I-1992).
func (m *Manager) guardStopped(ctx context.Context, id, reason string) {
	m.guardStoppedUnit(ctx, id, reason, "")
}

func (m *Manager) guardStoppedUnit(ctx context.Context, id, reason, exitedUnit string) {
	g, err := m.d.State.GetGuest(id)
	if err != nil || g.State != StateRunning {
		return
	}
	if m.Stopping(ctx) {
		m.log(g).Warn("guest stopped by the host shutdown", "event", "guest_interrupted")
		return
	}
	if m.staleOrUndoneExit(ctx, g, exitedUnit, reason == ReasonOOMKilled) {
		return // already frozen, superseded by an active unit, or woken into a full host and rolled back
	}
	msg := "guest stopped by the OOM killer"
	if reason == ReasonDiskFull {
		msg = "guest stopped by the disk guard"
	}
	m.log(g).Warn(msg, "event", "guest_state", "reason", reason)
	m.teardown(ctx, g)
	_ = m.setState(g, StateStopped, reason) // logged inside; nothing else to do on failure
}

// The memory guard (DECISIONS I-1650). On the M4 appliance a guests.slice
// at its MemoryMax neither swapped guest RAM nor OOM-killed a guest: every
// guest hung (the lab, 2026-11-26 01:46Z). So hostd does not wait for the
// kernel: free memory (FreeMemBytes) under OwnedGuardFloorBytes for
// OwnedGuardHold stops one running guest: the one whose memory grew most
// over OwnedGuardWindow, at least OwnedGuardGrowthBytes, else the newest,
// the one I-1626's OOM order would take. A guest it stops reads as the
// OOM killer's. If free memory is still short OwnedGuardCooldown later it
// stops the next by the same rule at once: the kernel's own OOM kill came
// 9-13 s after a stop that took the wrong guest (pass-2 B1).
const (
	OwnedGuardFloorBytes  = 512 << 20
	OwnedGuardHold        = 5 * time.Second
	OwnedGuardCooldown    = 5 * time.Second
	OwnedGuardWindow      = 30 * time.Second
	OwnedGuardGrowthBytes = 512 << 20
)

// memSample is one reading of a guest's memory.
type memSample struct {
	at    time.Time
	bytes uint64
}

// guardLoop runs the guard on an owned host until the manager stops.
func (m *Manager) guardLoop() {
	defer m.wg.Done()
	every := m.cfg.OwnedGuardEvery
	if every <= 0 {
		every = time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
			m.guardTick(m.ctx)
		}
	}
}

// guardTick is one look of the memory guard. An unreadable
// /proc/meminfo stops nothing.
func (m *Manager) guardTick(ctx context.Context) {
	if !m.cfg.Owned {
		return
	}
	m.diskGuardTick(ctx)
	if m.d.MemPressure != nil {
		m.pressureGuardTick(ctx)
		return
	}
	now := m.d.Now()
	m.recordGuestMemory(now)
	free, ok := m.ownedFree()
	if ok {
		m.cacheTick(now, free)
	}
	o := &m.owned
	o.mu.Lock()
	if !ok || free >= OwnedGuardFloorBytes {
		o.lowSince = time.Time{}
		o.mu.Unlock()
		return
	}
	if o.lowSince.IsZero() {
		o.lowSince = now
	}
	if now.Sub(o.lowSince) < OwnedGuardHold || (!o.lastGuard.IsZero() && now.Sub(o.lastGuard) < OwnedGuardCooldown) {
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()
	if id, why, grew := m.guardVictim(ctx); id != "" {
		m.guardOOMStop(ctx, now, id, why, grew)
	}
}

// guardOOMStop stops guest id for the memory guard; why and grew are how
// it was chosen.
func (m *Manager) guardOOMStop(ctx context.Context, now time.Time, id, why string, grew uint64) {
	o := &m.owned
	o.mu.Lock()
	o.lastGuard = now
	if o.guarding == nil {
		o.guarding = map[string]bool{}
	}
	o.guarding[id] = true
	o.mu.Unlock()
	if g, err := m.d.State.GetGuest(id); err == nil {
		m.log(g).Warn("guest stopped: the host is out of memory", "event", "guest_memory_guard", "free_bytes", m.FreeMemBytes(), "chosen", why, "grew_bytes", grew)
	}
	m.guardStop(ctx, id, ReasonOOMKilled)
}

// guardStop is a guard's stop of guest id (the memory guard's, I-1650,
// and the disk guard's, I-1992). Off the guest's queue: a hung guest's
// own job may never end. The monitor goes first, so the kill reads as
// this stop and not as a hypervisor that died; the teardown and the
// report, `stopped` with reason, are queued.
func (m *Manager) guardStop(ctx context.Context, id, reason string) {
	if mon := m.removeMonitor(id); mon != nil {
		mon.stop()
	}
	_ = m.d.Systemd.Kill(ctx, GuestUnit(id)) // best effort; the teardown stops the unit too
	m.enqueue(id, job{internal: func(ctx context.Context) { m.guardStopped(ctx, id, reason) }})
}

// recordGuestMemory adds each running guest's memory to its window and
// forgets guests that are no longer running.
func (m *Manager) recordGuestMemory(now time.Time) {
	if m.d.GuestMemory == nil {
		return
	}
	running, err := m.guestsWithMemory()
	if err != nil {
		return
	}
	read := map[string]uint64{}
	for id := range running {
		if b, err := m.d.GuestMemory(id); err == nil {
			read[id] = b
		}
	}
	m.recordUse(now, running, read)
}

// guestsWithMemory are the guests that run and are not saved.
func (m *Manager) guestsWithMemory() (map[string]bool, error) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, g := range gs {
		if g.State == StateRunning && !m.restSaved(g) {
			running[g.GuestID] = true
		}
	}
	return running, nil
}

// recordUse adds one reading of the guests' memory to their windows,
// drops samples older than OwnedGuardWindow, and forgets the guests
// that no longer run.
func (m *Manager) recordUse(now time.Time, running map[string]bool, read map[string]uint64) {
	o := &m.owned
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.memHist == nil {
		o.memHist = map[string][]memSample{}
	}
	maps.DeleteFunc(o.memHist, func(id string, _ []memSample) bool { return !running[id] })
	maps.DeleteFunc(o.guarding, func(id string, _ bool) bool { return !running[id] })
	for id, h := range o.memHist {
		for len(h) > 0 && now.Sub(h[0].at) > OwnedGuardWindow {
			h = h[1:]
		}
		if len(h) == 0 {
			delete(o.memHist, id)
		} else {
			o.memHist[id] = h
		}
	}
	for id, b := range read {
		if !running[id] {
			continue
		}
		h := append(o.memHist[id], memSample{now, b})
		for len(h) > 0 && now.Sub(h[0].at) > OwnedGuardWindow {
			h = h[1:]
		}
		o.memHist[id] = h
	}
}

// grewIn is how much a guest's memory grew over its window: the newest
// reading less the lowest.
func grewIn(h []memSample) uint64 {
	low := h[0].bytes
	for _, s := range h {
		low = min(low, s.bytes)
	}
	return h[len(h)-1].bytes - low
}

// guardVictim is the guest the guard stops: the one whose memory grew most
// over the window (its newest reading less its lowest), when that is at
// least OwnedGuardGrowthBytes, else the newest running guest. A guest
// already being stopped is never chosen again.
func (m *Manager) guardVictim(ctx context.Context) (id, why string, grew uint64) {
	if id, grew := m.grewMost(m.d.Now()); id != "" && grew >= OwnedGuardGrowthBytes {
		return id, "grew", grew
	}
	m.owned.mu.Lock()
	guarding := maps.Clone(m.owned.guarding)
	m.owned.mu.Unlock()
	for _, r := range m.runningByAge(ctx) {
		if !guarding[r.id] {
			return r.id, "newest", 0
		}
	}
	return "", "", 0
}

// grewMost is the guest whose memory grew most over the window and is not
// being stopped already, "" when there is no reading.
func (m *Manager) grewMost(now time.Time) (id string, grew uint64) {
	o := &m.owned
	o.mu.Lock()
	defer o.mu.Unlock()
	for gid, h := range o.memHist {
		for len(h) > 0 && now.Sub(h[0].at) > OwnedGuardWindow {
			h = h[1:]
		}
		if len(h) == 0 {
			delete(o.memHist, gid)
			continue
		}
		o.memHist[gid] = h
		if o.guarding[gid] {
			continue
		}
		if g := grewIn(h); g > grew || (g == grew && gid < id) {
			id, grew = gid, g
		}
	}
	return id, grew
}

// ranked is a running guest with its hypervisor's pid and start.
type ranked struct {
	id  string
	pid int
	at  uint64
}

// runningByAge lists the running guests, newest first.
func (m *Manager) runningByAge(ctx context.Context) []ranked {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil
	}
	var run []ranked
	for _, g := range gs {
		if g.State != StateRunning || m.restSaved(g) {
			continue
		}
		props, err := m.d.Systemd.Show(ctx, GuestUnit(g.GuestID), "MainPID", "ActiveEnterTimestampMonotonic")
		if err != nil {
			continue
		}
		pid, _ := strconv.Atoi(props["MainPID"])
		at, _ := strconv.ParseUint(props["ActiveEnterTimestampMonotonic"], 10, 64)
		if pid <= 0 {
			continue
		}
		run = append(run, ranked{id: g.GuestID, pid: pid, at: at})
	}
	sort.SliceStable(run, func(i, j int) bool {
		if run[i].at != run[j].at {
			return run[i].at > run[j].at
		}
		return run[i].id < run[j].id
	})
	return run
}
