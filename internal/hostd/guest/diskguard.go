package guest

import (
	"context"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/state"
)

// The disk guard (DECISIONS I-1992). On a host the user owns every
// machine's disk is a thin volume in one pool, and together the disks may
// be larger than the pool. A pool that runs out of space fails the writes
// of every machine on it, not only the one that filled it: on the review's
// x86 box one machine's 100 GB write took the pool to 100 percent in 57 s,
// and the other machine's ext4 remounted read-only (ENG-395). So hostd
// watches the pool every OwnedDiskEvery. From OwnedDiskWatchPct it records,
// over OwnedDiskWindow, the pool's used bytes, each running guest's volume
// use (one lvs for the whole group) and the bytes each guest's cgroup
// wrote. At OwnedDiskStopPct, and only while the pool itself grew by
// OwnedDiskGrowthBytes over the window, it stops one running guest, as the
// memory guard stops the one whose memory grew (I-1650): killed, its disk
// kept, reported `stopped` with ReasonDiskFull. The guest is the one whose
// volume grew most when the volumes account for at least half the pool's
// growth; otherwise the pool grew under the volumes' shared snapshots
// (an owned host keeps them in the pool, I-1636), where a write to a
// shared block allocates in the pool and not in the volume, and the guest
// is the one that wrote most. Either way it must have grown or written
// OwnedDiskGrowthBytes. A pool that is full and still stops nobody, and a
// growth nobody can be named for stops nobody and is logged. If the pool
// is still growing past the mark OwnedDiskCooldown later, the next one
// goes. On a host repose runs the pool's operator answers (I-586), and
// nothing here runs.
const (
	OwnedDiskEvery       = 2 * time.Second
	OwnedDiskWatchPct    = 80
	OwnedDiskStopPct     = 90
	OwnedDiskWindow      = 30 * time.Second
	OwnedDiskGrowthBytes = 64 << 20
	OwnedDiskCooldown    = 5 * time.Second
)

// OwnedDiskFullPct is the pool use at which writes fail: the guests that
// ran then are marked DiskFault and the api hears disk_errors for each.
// lvs prints two decimals, so a full pool reads 100.00; a pool in
// out_of_data mode says so in its health whatever the percent.
const OwnedDiskFullPct = 99.99

// OwnedFsckTimeout bounds the e2fsck a start runs on a marked disk
// (Config.FsckTimeout). A check that runs out boots the guest unchecked
// with its mark kept, and the api hears disk_errors again with
// DiskCheckTimedOut once it has run OwnedDiskRetellAfter.
const OwnedFsckTimeout = 10 * time.Minute

// OwnedDiskRetellAfter is how long a guest booted unchecked runs before
// the api is told again: long enough that the start's own result, which
// clears the project's last error, has landed.
const OwnedDiskRetellAfter = 30 * time.Second

// DiskCheckTimedOut is the detail of a disk_errors warning for a guest
// whose disk check ran out of time at its boot.
const DiskCheckTimedOut = "disk check timed out"

// ReasonDiskFull is the GuestStateChanged reason of a guest the disk
// guard stopped (grpc-hostd.md, DECISIONS I-1992): `stopped`, its volume
// intact.
const ReasonDiskFull = "disk_full"

// WarnDiskErrors is the HostWarning kind, with guest_id, for a guest
// that ran while the pool was out of space (I-1992).
const WarnDiskErrors = "disk_errors"

// OwnedDiskMaxPct bounds one machine's disk on an owned host: a volume
// may grow to at most this share of the pool, the mark at which the
// guard stops a writer, so one machine filling its own disk alone never
// reaches the mark (I-1992).
const OwnedDiskMaxPct = OwnedDiskStopPct

// diskSample is one reading of a byte count: a volume's use, a cgroup's
// writes, or the pool's use.
type diskSample struct {
	at    time.Time
	bytes uint64
}

// volumeUser is an LVM that reads every volume's use in one call.
type volumeUser interface {
	VolumeUsage(ctx context.Context) (map[string]uint64, error)
}

// diskGuarded reports whether the disk guard runs on this host: an owned
// host whose guests' disks are thin volumes (a Mac whose disks are files
// is not one).
func (m *Manager) diskGuarded() bool {
	return m.cfg.Owned && !m.d.FileVolumes
}

// window appends s to h and drops samples older than OwnedDiskWindow.
func window(h []diskSample, s diskSample) []diskSample {
	h = append(h, s)
	for len(h) > 0 && s.at.Sub(h[0].at) > OwnedDiskWindow {
		h = h[1:]
	}
	return h
}

// growth is the rise over a window: the last sample less the lowest.
func growth(h []diskSample) uint64 {
	if len(h) == 0 {
		return 0
	}
	low := h[0].bytes
	for _, s := range h {
		low = min(low, s.bytes)
	}
	return h[len(h)-1].bytes - low
}

// diskGuardTick is one look of the disk guard, at most every
// OwnedDiskEvery. A pool it cannot read stops nothing.
func (m *Manager) diskGuardTick(ctx context.Context) {
	if !m.diskGuarded() {
		return
	}
	now := m.d.Now()
	o := &m.owned
	o.mu.Lock()
	if !o.lastDiskLook.IsZero() && now.Sub(o.lastDiskLook) < OwnedDiskEvery {
		o.mu.Unlock()
		return
	}
	o.lastDiskLook = now
	o.mu.Unlock()
	m.retellUnchecked(now)
	p, err := m.d.LVM.PoolStatus(ctx)
	if err != nil || p.Size == 0 {
		return
	}
	pct := max(p.DataPct, p.MetadataPct)
	if p.Health == "out_of_data" || pct >= OwnedDiskFullPct {
		m.markDiskFault(ctx)
	}
	if pct < OwnedDiskWatchPct {
		o.mu.Lock()
		o.diskHist, o.ioHist, o.poolHist = nil, nil, nil
		o.mu.Unlock()
		return
	}
	m.recordDisks(ctx, now, uint64(float64(p.Size)*p.DataPct/100))
	if pct < OwnedDiskStopPct {
		return
	}
	o.mu.Lock()
	if !o.lastDiskStop.IsZero() && now.Sub(o.lastDiskStop) < OwnedDiskCooldown {
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()
	id, by, grew, poolGrew := m.diskVictim()
	if poolGrew < OwnedDiskGrowthBytes {
		return
	}
	if id == "" {
		o.mu.Lock()
		quiet := !o.lastUnattributed.IsZero() && now.Sub(o.lastUnattributed) < OwnedDiskWindow
		if !quiet {
			o.lastUnattributed = now
		}
		o.mu.Unlock()
		if !quiet {
			m.d.Log.Warn("thin pool growing past the guard's mark and no guest grew or wrote enough to name; nothing stopped",
				"event", "guest_disk_guard", "pool_pct", int(pct), "pool_grew_bytes", poolGrew)
		}
		return
	}
	o.mu.Lock()
	o.lastDiskStop = now
	if o.guarding == nil {
		o.guarding = map[string]bool{}
	}
	o.guarding[id] = true
	o.mu.Unlock()
	if g, err := m.d.State.GetGuest(id); err == nil {
		m.log(g).Warn("guest stopped: the host's disk pool is nearly full", "event", "guest_disk_guard", "pool_pct", int(pct), "by", by, "grew_bytes", grew, "pool_grew_bytes", poolGrew)
	}
	m.guardStop(ctx, id, ReasonDiskFull)
}

// recordDisks adds the pool's use, each running guest's volume use and
// each running guest's written bytes to their windows, and forgets
// guests that are no longer running. Volume use is one lvs for the whole
// group when the LVM can (volumeUser).
func (m *Manager) recordDisks(ctx context.Context, now time.Time, poolUsed uint64) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	vu, oneCall := m.d.LVM.(volumeUser)
	var all map[string]uint64
	if oneCall {
		all, _ = vu.VolumeUsage(ctx)
	}
	used, wrote := map[string]uint64{}, map[string]uint64{}
	for _, g := range gs {
		if g.State != StateRunning {
			continue
		}
		if oneCall {
			if b, ok := all[VolumeName(g.GuestID)]; ok {
				used[g.GuestID] = b
			}
		} else if _, b, err := m.d.LVM.VolumeStats(ctx, VolumeName(g.GuestID)); err == nil {
			used[g.GuestID] = b
		}
		if !m.restSaved(g) {
			if b, ok := m.cgroupWritten(ctx, g.GuestID); ok {
				wrote[g.GuestID] = b
			}
		}
	}
	o := &m.owned
	o.mu.Lock()
	defer o.mu.Unlock()
	o.poolHist = window(o.poolHist, diskSample{now, poolUsed})
	keep := func(h map[string][]diskSample, read map[string]uint64) map[string][]diskSample {
		if h == nil {
			h = map[string][]diskSample{}
		}
		for id := range h {
			if _, ok := read[id]; !ok {
				delete(h, id)
			}
		}
		for id, b := range read {
			h[id] = window(h[id], diskSample{now, b})
		}
		return h
	}
	o.diskHist = keep(o.diskHist, used)
	o.ioHist = keep(o.ioHist, wrote)
	for id := range o.cgroups {
		if _, ok := wrote[id]; !ok {
			if _, ok := used[id]; !ok {
				delete(o.cgroups, id)
			}
		}
	}
}

// cgroupWritten is the bytes guest id's hypervisor cgroup has written,
// its path read from systemd once and kept while the guest runs.
func (m *Manager) cgroupWritten(ctx context.Context, id string) (uint64, bool) {
	if m.d.CgroupIOWritten == nil {
		return 0, false
	}
	o := &m.owned
	o.mu.Lock()
	cg := o.cgroups[id]
	o.mu.Unlock()
	if cg == "" {
		props, err := m.d.Systemd.Show(ctx, GuestUnit(id), "ControlGroup")
		if err != nil || props["ControlGroup"] == "" {
			return 0, false
		}
		cg = props["ControlGroup"]
		o.mu.Lock()
		if o.cgroups == nil {
			o.cgroups = map[string]string{}
		}
		o.cgroups[id] = cg
		o.mu.Unlock()
	}
	b, err := m.d.CgroupIOWritten(cg)
	if err != nil {
		o.mu.Lock()
		delete(o.cgroups, id)
		o.mu.Unlock()
		return 0, false
	}
	return b, true
}

// diskVictim is the running guest to stop and what named it ("volume" or
// "writes"), with its growth and the pool's over the window. It names
// nobody unless the pool grew OwnedDiskGrowthBytes, and nobody who grew
// or wrote less than that. A guest already being stopped is never named
// again.
func (m *Manager) diskVictim() (id, by string, grew, poolGrew uint64) {
	o := &m.owned
	o.mu.Lock()
	defer o.mu.Unlock()
	poolGrew = growth(o.poolHist)
	if poolGrew < OwnedDiskGrowthBytes {
		return "", "", 0, poolGrew
	}
	top := func(h map[string][]diskSample) (string, uint64, uint64) {
		var best string
		var most, sum uint64
		for gid, s := range h {
			if o.guarding[gid] {
				continue
			}
			g := growth(s)
			sum += g
			if g > most || (g == most && gid < best) {
				best, most = gid, g
			}
		}
		return best, most, sum
	}
	vid, vgrew, vsum := top(o.diskHist)
	if vsum*2 >= poolGrew {
		if vgrew >= OwnedDiskGrowthBytes {
			return vid, "volume", vgrew, poolGrew
		}
		return "", "", 0, poolGrew
	}
	wid, wrote, _ := top(o.ioHist)
	if wrote >= OwnedDiskGrowthBytes {
		return wid, "writes", wrote, poolGrew
	}
	return "", "", 0, poolGrew
}

// markDiskFault marks every running guest DiskFault once and tells the
// api (disk_errors). The mark is in bbolt, so a hostd restart neither
// loses it nor tells the api twice.
func (m *Manager) markDiskFault(ctx context.Context) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	for _, g := range gs {
		if g.State != StateRunning || g.DiskFault || m.restSaved(g) {
			continue
		}
		g.DiskFault = true
		if err := m.d.State.PutGuest(g); err != nil {
			continue
		}
		m.writeGuestJSON(g)
		m.log(g).Warn("the host's disk pool ran out of space while this guest ran", "event", "guest_disk_fault")
		m.emitEvent(&hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: WarnDiskErrors, GuestId: g.GuestID,
			Detail: "the thin pool ran out of space while the guest ran"}})
	}
}

// checkDiskFault runs e2fsck -fp on a guest's volume before a boot when
// the pool ran out of space while it last ran (I-1992), for at most
// Config.FsckTimeout. Exit codes 0 to 3 are a filesystem e2fsck left
// clean, and the mark goes; 4 and up are errors only a person can fix,
// and the guest boots as it is, its mark kept for the next start. A check
// that runs out of time, or fails to run, boots the guest too, its mark
// kept, and the api hears disk_errors again once the guest has run
// OwnedDiskRetellAfter (retellUnchecked), so the project does not read
// as running with nothing wrong.
func (m *Manager) checkDiskFault(ctx context.Context, g *state.Guest) {
	if !g.DiskFault || m.d.FileVolumes {
		return
	}
	vol := VolumeName(g.GuestID)
	if err := m.d.LVM.Activate(ctx, vol); err != nil {
		m.log(g).Warn("volume not checked: it did not activate", "event", "guest_fsck", "err", err.Error())
		m.markUnchecked(g.GuestID)
		return
	}
	fctx, cancel := context.WithTimeout(ctx, m.cfg.FsckTimeout)
	defer cancel()
	code, err := m.d.LVM.Fsck(fctx, vol)
	if fctx.Err() != nil && ctx.Err() == nil {
		m.log(g).Warn("volume check ran out of time; the guest boots unchecked and is checked again at its next start",
			"event", "guest_fsck", "timeout", m.cfg.FsckTimeout.String())
		m.markUnchecked(g.GuestID)
		return
	}
	if err != nil {
		m.log(g).Warn("volume not checked", "event", "guest_fsck", "err", err.Error())
		m.markUnchecked(g.GuestID)
		return
	}
	m.log(g).Info("volume checked after the pool ran out of space", "event", "guest_fsck", "exit", code)
	if code < 0 || code >= 4 {
		return
	}
	g.DiskFault = false
	if err := m.d.State.PutGuest(g); err == nil {
		m.writeGuestJSON(g)
	}
}

// markUnchecked notes that guest id boots with its disk unchecked.
func (m *Manager) markUnchecked(id string) {
	o := &m.owned
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.unchecked == nil {
		o.unchecked = map[string]time.Time{}
	}
	o.unchecked[id] = m.d.Now()
}

// retellUnchecked sends disk_errors with DiskCheckTimedOut for each guest
// that booted unchecked and has run OwnedDiskRetellAfter since, once per
// boot. A guest that stopped meanwhile is forgotten: its next start
// checks again.
func (m *Manager) retellUnchecked(now time.Time) {
	o := &m.owned
	o.mu.Lock()
	due := []string{}
	for id, at := range o.unchecked {
		if now.Sub(at) >= OwnedDiskRetellAfter {
			due = append(due, id)
			delete(o.unchecked, id)
		}
	}
	o.mu.Unlock()
	for _, id := range due {
		g, err := m.d.State.GetGuest(id)
		if err != nil || g.State != StateRunning || !g.DiskFault {
			continue
		}
		m.emitEvent(&hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: WarnDiskErrors, GuestId: id, Detail: DiskCheckTimedOut}})
	}
}

// ownedDiskMax is the largest disk one guest may have on this owned
// host: OwnedDiskMaxPct of the pool, or 0 when it cannot be read or the
// host is not one the disk guard watches.
func (m *Manager) ownedDiskMax(ctx context.Context) uint64 {
	if !m.diskGuarded() {
		return 0
	}
	p, err := m.d.LVM.PoolStatus(ctx)
	if err != nil {
		return 0
	}
	return OwnedDiskLimit(p)
}

// OwnedDiskLimit is OwnedDiskMaxPct of the pool p, in whole GiB: the
// figure the api's refusal names is the same number (I-1992).
func OwnedDiskLimit(p lvm.PoolState) uint64 {
	return p.Size * OwnedDiskMaxPct / 100 >> 30 << 30
}
