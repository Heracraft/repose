package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/state"
)

// The frozen tier of a rest on Linux (DECISIONS I-1818). A machine that
// has rested by pause past the freeze line is saved to an encrypted image
// volume of its own and its hypervisor ends, so the host has its RAM
// back; the wake (a thaw) unwraps the save's key, opens the volume,
// brings back what the hypervisor needs around it (tap, rules, virtiofsd,
// the login share), restores the VM with its vCPUs stopped and removes
// the save. The resume, the clock step and guestd's answer are the wake's
// own steps, as for any rest (pause.go).
//
// A host with no key to wrap the save's key with (an x86 host of the
// account's own: no Key Vault and no launcher) has no RestEncrypted, and
// its machines stay paused: a guest's memory is never written to disk
// unencrypted.

// ErrRestSaveLost is a thaw that found the save unusable for good: its
// key does not match the record, its volume is gone, or the hypervisor
// exited while it read it. The save is removed; the machine's memory is
// gone and it is stopped with ReasonRestSaveLost (wakeByID).
var ErrRestSaveLost = errors.New("the machine's saved memory could not be read back")

// ReasonRestSaveLost is the stop reason of a frozen machine whose save
// could not be read back: its next start boots it, with its disk as it
// was at the pause.
const ReasonRestSaveLost = "its saved memory could not be read back; it starts fresh"

// ReasonFreezeFailed is the stop reason of a machine whose freeze was
// snapshotted but whose save could not be kept (not synced, no record):
// a snapshotted VM cannot be resumed (I-652), so it stops, and its next
// start boots it.
const ReasonFreezeFailed = "its memory could not be saved; it starts fresh"

// freezeRoom is how many bytes rest saves may take before the thin pool
// passes PoolWarnPct: frozen machines never push the pool to where the api
// stops placing machines and hostd warns (I-586), so creates, the park's
// own images at a host restart and the volumes' growth keep the room they
// had. -1 when the pool cannot be read; then nothing is frozen.
func (m *Manager) freezeRoom(ctx context.Context) int64 {
	size, free, err := m.d.LVM.PoolStats(ctx)
	if err != nil || size == 0 {
		return -1
	}
	used := size - free
	limit := uint64(float64(size) * m.cfg.PoolWarnPct / 100)
	if used >= limit {
		return 0
	}
	return int64(limit - used)
}

// tryLockPark takes the park lock only when it is free: a freeze never
// waits behind a park or an unpark, which own the image volumes while
// they run; the next tick tries again.
func (m *Manager) tryLockPark() bool {
	select {
	case m.parkMu <- struct{}{}:
		return true
	default:
		return false
	}
}

// freezeRest is saveRest on a host whose saves are encrypted. It reports
// whether the guest now rests frozen; on any failure before the
// hypervisor ends the guest stays paused, as it was.
func (m *Manager) freezeRest(ctx context.Context, g *state.Guest, sock string) bool {
	fz, ok := m.d.CH.(ch.Parker)
	if !ok || m.d.Park.Sealer == nil || m.d.Park.Image == nil || m.cfg.Park.RestRecordDir == "" {
		return false
	}
	if m.Stopping(ctx) {
		return false
	}
	if !m.tryLockPark() {
		return false
	}
	defer m.unlockPark()
	id := g.GuestID
	if m.cfg.Park.RecordDir != "" {
		if r, _ := m.records().Get(id); r != nil {
			return false // a park owns it
		}
	}
	need := m.memoryBytes(ctx, g)
	if room := m.freezeRoom(ctx); room < 0 || need > uint64(room) {
		m.log(g).Info("not frozen: the host's disk has no room for the save; it rests paused", "event", "guest_resting",
			"need_bytes", need, "room_bytes", room)
		m.countFreeze("no_room")
		return false
	}
	t0 := m.d.Now()
	key, err := park.NewKey()
	if err != nil {
		m.countFreeze("failed")
		return false
	}
	defer park.Wipe(key)
	wrapped, keyID, err := m.d.Park.Sealer.Wrap(key)
	if err != nil {
		m.log(g).Warn("not frozen: the save's key could not be wrapped; it rests paused", "event", "guest_resting", "err", err.Error())
		m.countFreeze("failed")
		return false
	}
	chv, _ := m.d.CH.Version(ctx)
	rec := &park.Record{
		GuestID: id, State: park.StateWriting, Reason: "rest", CreatedAt: m.d.Now().UTC(), HostBootID: m.bootID(),
		Closure: g.SystemClosure, BaseVersion: g.BaseVersion, Class: g.Class, VolumeBytes: g.VolumeBytes, CHVersion: chv,
		FS: m.d.Park.Image.FS(), AuthShare: m.argsHaveAuthShare(id), KeyID: keyID, WrappedKey: wrapped, KeyCheck: park.KeyCheck(key),
	}
	recs := m.restRecords()
	if err := recs.Put(rec); err != nil {
		m.log(g).Warn("not frozen: record not written; it rests paused", "event", "guest_resting", "err", err.Error())
		m.countFreeze("failed")
		return false
	}
	fail := func(why string, err error) bool {
		m.discardRest(context.WithoutCancel(ctx), id)
		attrs := []any{"event", "guest_resting", "reason", why}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
		}
		m.log(g).Warn("not frozen; it rests paused", attrs...)
		m.countFreeze("failed")
		return false
	}
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	uid, gid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		return fail("guest user unknown", err)
	}
	if err := m.d.Park.Image.Create(ctx, restImageName(id), imageVolumeBytes(m.classOf(g.Class)), key, m.restDir(id), uid, gid); err != nil {
		return fail("save volume not made", err)
	}
	if err := ensureDir(m.restDir(id), 0o700, uid, gid); err != nil {
		return fail("save directory not made", err)
	}
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
	err = fz.Snapshot(sctx, sock, m.restDir(id))
	scancel()
	if err != nil {
		// Cloud Hypervisor leaves the VM paused when a snapshot fails; one
		// whose hypervisor ended under it is the monitor's to settle.
		return fail("snapshot failed", err)
	}
	saved := m.d.Now()
	// From here the VM has been snapshotted and must not be resumed: a
	// snapshotted VM's virtio-fs stops answering (I-652). A save that
	// cannot be kept now ends the machine instead, its disk as the pause
	// left it.
	lostAfterSnapshot := func(why string, err error) bool {
		m.log(g).Error("frozen machine's save not kept; the machine stops", "event", "guest_resting", "reason", why, "err", err.Error())
		_ = m.d.CH.Shutdown(ctx, sock)
		m.discardRest(context.WithoutCancel(ctx), id)
		m.loseRestWith(context.WithoutCancel(ctx), g, ReasonFreezeFailed)
		m.countFreeze("failed")
		return false
	}
	if err := syncDir(m.restDir(id)); err != nil {
		return lostAfterSnapshot("save not synced", err)
	}
	rec.ImageBytes = m.imageBytes(m.restDir(id))
	// Complete before the hypervisor ends: from here the save is the
	// machine's memory, and a hostd that dies before the end below finds
	// a frozen guest at its next start rather than a dead one.
	rec.State, rec.DoneAt = park.StateComplete, m.d.Now().UTC()
	if err := recs.Put(rec); err != nil {
		return lostAfterSnapshot("record not written", err)
	}
	_ = m.d.CH.Shutdown(ctx, sock) // the wait below kills what does not end
	wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	if err := m.d.Systemd.WaitInactive(wctx, GuestUnit(id)); err != nil {
		_ = m.d.Systemd.Kill(ctx, GuestUnit(id)) // paused and saved; nothing is lost
	}
	cancel()
	// What the hypervisor had around it goes too; the monitor stays, and
	// reads the ended unit as a frozen guest (restSaved).
	m.teardownHypervisor(ctx, g)
	if err := m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id)); err != nil {
		// The save is written and synced; only the key is still in the
		// kernel until the thaw closes it again.
		m.log(g).Warn("save volume not closed after the freeze", "event", "guest_resting", "err", err.Error())
	}
	m.countFreeze("frozen")
	m.log(g).Info("guest frozen", "event", "guest_resting", "save_ms", saved.Sub(t0).Milliseconds(),
		"total_ms", m.d.Now().Sub(t0).Milliseconds(), "image_bytes", rec.ImageBytes)
	return true
}

// thawRest is restoreRest on a host whose saves are encrypted: the VM is
// restored with its vCPUs stopped and the save removed. A transient
// failure (the key not unwrapped, the hypervisor's surroundings not
// made, the read too slow) keeps the save, so a later wake tries again;
// ErrRestSaveLost removes it.
func (m *Manager) thawRest(ctx context.Context, g *state.Guest, sock string) (time.Duration, error) {
	id := g.GuestID
	rec, err := m.restRecords().Get(id)
	if err != nil || rec == nil || rec.State != park.StateComplete {
		return 0, errors.New("no rest save to thaw")
	}
	fc := m.fcfg()
	t0 := m.d.Now()
	uctx, ucancel := context.WithTimeout(ctx, fc.UnwrapTimeout)
	key, err := m.d.Park.Sealer.Unwrap(uctx, rec.WrappedKey, rec.KeyID)
	ucancel()
	if err != nil {
		return 0, fmt.Errorf("the save's key was not unwrapped: %w", err)
	}
	defer park.Wipe(key)
	lost := func(why string, err error) (time.Duration, error) {
		m.discardRest(context.WithoutCancel(ctx), id)
		attrs := []any{"event", "guest_resting", "reason", why}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
		}
		m.log(g).Error("rest save lost", attrs...)
		return 0, ErrRestSaveLost
	}
	if park.KeyCheck(key) != rec.KeyCheck {
		return lost("key does not match the record", nil)
	}
	if err := m.d.Park.Image.Open(ctx, restImageName(id), key, m.restDir(id), rec.FS); err != nil {
		if ok, verr := m.d.LVM.VolumeExists(ctx, park.LVName(restImageName(id))); verr == nil && !ok {
			return lost("save volume missing", err)
		}
		return 0, fmt.Errorf("save volume not opened: %w", err)
	}
	unmount := func() {
		if err := m.d.Park.Image.Close(context.WithoutCancel(ctx), restImageName(id), m.restDir(id)); err != nil {
			m.log(g).Warn("save volume not closed", "event", "guest_resting", "err", err.Error())
		}
	}
	dir := m.guestDir(id)
	if err := m.restoreSurroundings(ctx, g, rec.AuthShare, func(string) {}); err != nil {
		m.teardownHypervisor(context.WithoutCancel(ctx), g)
		unmount()
		return 0, err
	}
	props := GuestUnitProps(m.classOf(g.Class), m.cfg.GuestUser, m.cfg.GuestsDir, dir, m.d.LVM.DevPath(VolumeName(id)), m.unitBundle(g))
	if err := m.d.Systemd.Run(ctx, GuestUnit(id), props, ch.RestoreArgs(dir, m.restDir(id))); err != nil {
		m.teardownHypervisor(context.WithoutCancel(ctx), g)
		unmount()
		return 0, fmt.Errorf("hypervisor: %w", err)
	}
	rctx, cancel := context.WithTimeout(ctx, fc.RestoreTimeout+atRate(rec.ImageBytes, fc.WriteRate))
	defer cancel()
	for {
		if _, err := m.d.CH.Info(rctx, sock); err == nil {
			break
		}
		if a, _ := m.d.Systemd.IsActive(rctx, GuestUnit(id)); !a {
			m.teardownHypervisor(context.WithoutCancel(ctx), g)
			return lost("the hypervisor exited during the thaw", nil)
		}
		select {
		case <-rctx.Done():
			m.teardownHypervisor(context.WithoutCancel(ctx), g)
			unmount()
			return 0, errors.New("the rest save was not read back in time")
		case <-time.After(20 * time.Millisecond):
		}
	}
	took := m.d.Now().Sub(t0)
	// Read into the VM: the volume goes, and its key leaves the kernel,
	// before the guest runs again.
	m.discardRest(ctx, id)
	m.rebindDue.Store(id, true)
	return took, nil
}

// discardRest removes a guest's rest save: its image volume, its mount
// point and its record. On a Mac it is the save's directory.
func (m *Manager) discardRest(ctx context.Context, id string) {
	if !m.d.RestEncrypted {
		_ = os.RemoveAll(m.restDir(id))
		return
	}
	if m.d.Park.Image != nil {
		if err := m.d.Park.Image.Remove(ctx, restImageName(id), m.restDir(id)); err != nil {
			m.d.Log.Warn("rest save volume not removed", "event", "guest_resting", "guest_id", id, "err", err.Error())
			return
		}
	}
	_ = os.Remove(m.restDir(id)) // the empty mount point; absent is fine
	if m.cfg.Park.RestRecordDir == "" {
		return
	}
	if err := m.restRecords().Delete(id); err != nil {
		m.d.Log.Warn("rest save record not removed", "event", "guest_resting", "guest_id", id, "err", err.Error())
	}
}

// dropRestSave ends a frozen guest's rest without a thaw, before its
// destroy: the save is removed and the resting mark cleared, so the stop
// that follows finds a guest with no hypervisor and nothing to wake.
func (m *Manager) dropRestSave(ctx context.Context, g *state.Guest) {
	if !m.restSaved(g) {
		return
	}
	m.discardRest(ctx, g.GuestID)
	if err := m.setResting(g, nil, "destroy"); err != nil {
		m.log(g).Warn("resting mark not cleared before the destroy", "event", "guest_resting", "err", err.Error())
	}
}

// loseRest stops a frozen guest whose save is gone (ErrRestSaveLost): its
// memory cannot come back, and its next start boots it.
func (m *Manager) loseRest(ctx context.Context, g *state.Guest) {
	m.loseRestWith(ctx, g, ReasonRestSaveLost)
}

// loseRestWith is loseRest with the stop's reason.
func (m *Manager) loseRestWith(ctx context.Context, g *state.Guest, reason string) {
	m.teardown(ctx, g)
	g.Resting = nil
	m.noteResting(g.GuestID, nil)
	if err := m.setState(g, StateStopped, reason); err != nil {
		m.log(g).Warn("frozen machine whose save was lost not stopped", "event", "guest_resting", "err", err.Error())
	}
}

// settleRestSaves runs at reconcile, before any guest is settled, on a
// host whose saves are encrypted: a record a freeze left `writing` (hostd
// died mid-save) is removed with its volume, and the guest rests paused
// if its hypervisor still runs, or is reconciled as one that ended
// otherwise; a record with no guest, or whose guest is not running, goes
// with its volume; a volume no record claims goes too.
func (m *Manager) settleRestSaves(ctx context.Context) {
	if !m.d.RestEncrypted || m.cfg.Park.RestRecordDir == "" {
		return
	}
	recs := m.restRecords()
	ids, err := recs.List()
	if err != nil {
		m.d.Log.Warn("rest save records not listed", "event", "guest_resting", "err", err.Error())
		return
	}
	have := map[string]bool{}
	for _, id := range ids {
		r, rerr := recs.Get(id)
		g, gerr := m.d.State.GetGuest(id)
		switch {
		case rerr != nil || r == nil:
			m.d.Log.Warn("rest save record unreadable; removed", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
		case gerr != nil || g == nil || g.State != StateRunning || g.Resting == nil:
			m.d.Log.Info("rest save of a guest that is not resting removed", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
		case r.State != park.StateComplete:
			m.d.Log.Warn("rest save left unfinished removed; the guest rests paused if its VM still runs", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
		default:
			have[id] = true
		}
	}
	if m.d.Park.Image == nil {
		return
	}
	vols, err := m.d.LVM.ListVolumes(ctx)
	if err != nil {
		return
	}
	for _, v := range vols {
		id, ok := strings.CutPrefix(v, "frz-"+restImagePrefix)
		if !ok || have[id] {
			continue
		}
		m.d.Log.Info("rest save volume with no record removed", "event", "guest_resting", "guest_id", id)
		m.discardRest(ctx, id)
	}
}

// countFreeze counts a freeze's outcome: frozen, no_room or failed.
func (m *Manager) countFreeze(result string) {
	if m.d.Metrics != nil {
		m.d.Metrics.GuestFreeze.WithLabelValues(result).Inc()
	}
}
