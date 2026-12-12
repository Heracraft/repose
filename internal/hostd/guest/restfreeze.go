package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
// Making new saves and reading old ones are switched apart. Deps.RestBySave
// and RestSaveAfter (the freeze line) gate a new freeze only; a Linux
// hostd always reads, thaws and settles the saves it finds
// (Deps.RestEncrypted and ParkConfig.RestRecordDir are set whatever the
// switch), so a start with the freeze turned off, the idle pause rolled
// back or Key Vault unreachable keeps every frozen machine frozen.
//
// A host with no key to wrap the save's key with (an x86 host of the
// account's own: no Key Vault and no launcher) never freezes: a guest's
// memory is never written to disk unencrypted.

// ErrRestSaveLost is a thaw that found the save unusable for good: its
// key is gone or does not match, its volume is gone, the guest changed
// since the freeze, or the hypervisor exited while it read it. The save
// is removed; the machine's memory is gone and it is stopped with
// ReasonRestSaveLost (wakeByID).
var ErrRestSaveLost = errors.New("the machine's saved memory could not be read back")

// errNoKey is a thaw on a host whose park has no key now (switched off,
// or Key Vault not configured): the save is kept and the wake says so.
var errNoKey = errors.New("its saved memory waits for its server's key")

// ReasonRestSaveLost is the stop reason of a frozen machine whose save
// could not be read back: its next start boots it, with its disk as it
// was at the pause.
const ReasonRestSaveLost = "its saved memory could not be read back; it starts fresh"

// ReasonFreezeFailed is the stop reason of a machine whose freeze was
// snapshotted but whose save could not be kept (not synced, no record,
// hostd gone mid-snapshot with no way to finish it): a snapshotted VM is
// never resumed (I-652), so it stops, and its next start boots it.
const ReasonFreezeFailed = "its memory could not be saved; it starts fresh"

// Rest record states beside park.StateWriting (the volume is being made;
// the VM is not snapshotted, so it may still be resumed) and
// park.StateComplete: restSnapshotting is a VM vm.snapshot was asked of,
// which must never be resumed (I-652).
const restSnapshotting = "snapshotting"

// maxFreezeSnapshot bounds how long a freeze's snapshot may be estimated
// to take at the park's write rate. A wake that arrives during a freeze
// waits for it (the guest's wake lock), then for the thaw: a guest whose
// save would take longer stays paused (`too_large`).
const maxFreezeSnapshot = 60 * time.Second

// restSnapDir is where a Linux rest save's snapshot is written: a
// directory inside the save's mounted volume, so its presence also says
// the volume is still mounted from the boot that made it (reparkPaused's
// test).
func (m *Manager) restSnapDir(id string) string { return filepath.Join(m.restDir(id), "snap") }

// restSaveUnderway reports whether a freeze is writing this guest's
// memory now: its record exists and is not complete. ParkAll leaves such
// a guest to its freeze.
func (m *Manager) restSaveUnderway(id string) bool {
	if !m.encryptedRests() || m.restRecordDir() == "" {
		return false
	}
	r, err := m.restRecords().Get(id)
	return err == nil && r != nil && r.State != park.StateComplete
}

// freezeRoom is how many bytes rest saves may take: the thin pool stays
// below PoolWarnPct, where the api stops placing machines and hostd warns
// (I-586), and leaves the next host restart's park images room below
// PoolRefusePct, counted at each running guest's class memory (except),
// the park's own upper bound. -1 when the pool cannot be read; then
// nothing is frozen.
func (m *Manager) freezeRoom(ctx context.Context, except string) int64 {
	size, free, err := m.d.LVM.PoolStats(ctx)
	if err != nil || size == 0 {
		return -1
	}
	used := size - free
	warn := int64(float64(size)*m.cfg.PoolWarnPct/100) - int64(used)
	room := warn
	if m.ParkEnabled() {
		var parkNeed int64
		if gs, err := m.d.State.ListGuests(); err == nil {
			for _, g := range gs {
				if g.GuestID == except || g.State != StateRunning || m.restSaved(g) {
					continue
				}
				parkNeed += int64(m.classOf(g.Class).MemMiB) << 20
			}
		}
		if r := int64(float64(size)*m.cfg.PoolRefusePct/100) - int64(used) - parkNeed; r < room {
			room = r
		}
	}
	return max(room, 0)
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
// whether the guest now rests frozen; on any failure before the snapshot
// the guest stays paused, as it was. The park lock is held only while the
// volume and the record are made, never through the snapshot, so a host
// restart that lands during a freeze parks every other guest (the park
// leaves this one to its freeze: restSaveUnderway).
func (m *Manager) freezeRest(ctx context.Context, g *state.Guest, sock string) bool {
	fz, ok := m.d.CH.(ch.Parker)
	id := g.GuestID
	if !ok || m.d.Park.Sealer == nil || m.d.Park.Image == nil || m.restRecordDir() == "" {
		return m.hold(id, HeldNoKey)
	}
	if m.Stopping(ctx) {
		return false
	}
	if g.Resting != nil && g.Resting.StayPaused {
		return m.hold(id, HeldWebhook)
	}
	if m.cfg.Park.RecordDir != "" {
		if r, _ := m.records().Get(id); r != nil {
			return false // a park owns it
		}
	}
	fc := m.fcfg()
	need := m.memoryBytes(ctx, g)
	if atRate(need, fc.WriteRate) > maxFreezeSnapshot {
		m.log(g).Info("not frozen: its save would take too long to write; it rests paused", "event", "guest_resting", "need_bytes", need)
		m.countFreeze("too_large")
		return m.hold(id, HeldTooLarge)
	}
	if room := m.freezeRoom(ctx, id); room < 0 || need > uint64(room) {
		m.log(g).Info("not frozen: the host's disk has no room for the save; it rests paused", "event", "guest_resting",
			"need_bytes", need, "room_bytes", room)
		m.countFreeze("no_room")
		return m.hold(id, HeldNoRoom)
	}
	t0 := m.d.Now()
	key, err := park.NewKey()
	if err != nil {
		m.countFreeze("failed")
		return m.hold(id, HeldFailed)
	}
	defer park.Wipe(key)
	wrapped, keyID, err := m.d.Park.Sealer.Wrap(key)
	if err != nil {
		m.log(g).Warn("not frozen: the save's key could not be wrapped; it rests paused", "event", "guest_resting", "err", err.Error())
		m.countFreeze("failed")
		return m.hold(id, HeldFailed)
	}
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	uid, gid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		m.countFreeze("failed")
		return m.hold(id, HeldFailed)
	}
	chv, _ := m.d.CH.Version(ctx)
	rec := &park.Record{
		GuestID: id, State: park.StateWriting, Reason: "rest", CreatedAt: m.d.Now().UTC(), HostBootID: m.bootID(),
		Closure: g.SystemClosure, BaseVersion: g.BaseVersion, Class: g.Class, VolumeBytes: g.VolumeBytes, CHVersion: chv,
		FS: m.d.Park.Image.FS(), AuthShare: m.argsHaveAuthShare(id), KeyID: keyID, WrappedKey: wrapped, KeyCheck: park.KeyCheck(key),
	}
	recs := m.restRecords()
	fail := func(why string, err error) bool {
		m.discardRest(context.WithoutCancel(ctx), id)
		attrs := []any{"event", "guest_resting", "reason", why}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
		}
		m.log(g).Warn("not frozen; it rests paused", attrs...)
		m.countFreeze("failed")
		return m.hold(id, HeldFailed)
	}
	// The volume and the record, under the park lock.
	if !m.tryLockPark() {
		return false
	}
	setup := func() (string, error) {
		defer m.unlockPark()
		if err := recs.Put(rec); err != nil {
			return "record not written", err
		}
		if err := m.d.Park.Image.Create(ctx, restImageName(id), imageVolumeBytes(m.classOf(g.Class)), key, m.restDir(id), uid, gid); err != nil {
			return "save volume not made", err
		}
		if err := ensureDir(m.restDir(id), 0o700, uid, gid); err != nil {
			return "save directory not made", err
		}
		if err := ensureDir(m.restSnapDir(id), 0o700, uid, gid); err != nil {
			return "save directory not made", err
		}
		// From the next line on the VM may have been snapshotted, and a
		// hostd that dies now leaves a record that says so (I-652).
		rec.State = restSnapshotting
		if err := recs.Put(rec); err != nil {
			return "record not written", err
		}
		return "", nil
	}
	if why, err := setup(); why != "" {
		return fail(why, err)
	}
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
	err = fz.Snapshot(sctx, sock, m.restSnapDir(id))
	scancel()
	if err != nil {
		// A snapshot that failed leaves the VM paused and resumable, as
		// the park's resumeAfterFailedSnapshot relies on; one whose
		// hypervisor ended under it is the monitor's to settle.
		return fail("snapshot failed", err)
	}
	saved := m.d.Now()
	if why, err := m.completeRest(ctx, g, rec, sock); why != "" {
		m.log(g).Error("frozen machine's save not kept; the machine stops", "event", "guest_resting", "reason", why, "err", errText(err))
		_ = m.d.CH.Shutdown(ctx, sock)
		m.discardRest(context.WithoutCancel(ctx), id)
		m.loseRestWith(context.WithoutCancel(ctx), g, ReasonFreezeFailed)
		m.countFreeze("failed")
		return false
	}
	m.countFreeze("frozen")
	m.log(g).Info("guest frozen", "event", "guest_resting", "save_ms", saved.Sub(t0).Milliseconds(),
		"total_ms", m.d.Now().Sub(t0).Milliseconds(), "image_bytes", rec.ImageBytes)
	m.emitRestTier(g, TierFrozen, "frozen")
	return true
}

// completeRest finishes a save whose snapshot is written: synced, the
// record complete, the hypervisor and its surroundings ended (the monitor
// stays and reads the ended unit as a frozen guest), the guest's volume
// fingerprinted for the thaw, the save's volume closed. It returns why
// the save cannot be kept, or "": past a written snapshot the VM can
// only be ended, never resumed (I-652).
func (m *Manager) completeRest(ctx context.Context, g *state.Guest, rec *park.Record, sock string) (string, error) {
	id := g.GuestID
	if err := syncDir(m.restSnapDir(id)); err != nil {
		return "save not synced", err
	}
	rec.ImageBytes = m.imageBytes(m.restSnapDir(id))
	// Complete before the hypervisor ends: from here the save is the
	// machine's memory, and a hostd that dies before the end below finds
	// a frozen guest at its next start (settleRestSaves ends the VM).
	rec.State, rec.DoneAt = park.StateComplete, m.d.Now().UTC()
	if err := m.restRecords().Put(rec); err != nil {
		return "record not written", err
	}
	m.endFrozenHypervisor(ctx, g, sock)
	if fpf := m.d.Park.Fingerprint; fpf != nil {
		if fp, err := fpf(m.d.LVM.DevPath(VolumeName(id))); err == nil {
			rec.Fingerprint = fp
			if err := m.restRecords().Put(rec); err != nil {
				m.log(g).Warn("save's volume fingerprint not recorded; the thaw checks without it", "event", "guest_resting", "err", err.Error())
			}
		}
	}
	if err := m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id)); err != nil {
		// The save is written and synced; the thaw closes it before it
		// opens it again.
		m.log(g).Warn("save volume not closed after the freeze", "event", "guest_resting", "err", err.Error())
	}
	return "", nil
}

// endFrozenHypervisor ends a saved guest's hypervisor and what it had
// around it, with no final sample: the machine stays running (frozen).
func (m *Manager) endFrozenHypervisor(ctx context.Context, g *state.Guest, sock string) {
	_ = m.d.CH.Shutdown(ctx, sock) // the wait below kills what does not end
	wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	if err := m.d.Systemd.WaitInactive(wctx, GuestUnit(g.GuestID)); err != nil {
		_ = m.d.Systemd.Kill(ctx, GuestUnit(g.GuestID)) // paused and saved; nothing is lost
	}
	cancel()
	m.teardownHypervisor(ctx, g, false)
}

// thawRest is restoreRest on a host whose saves are encrypted: the VM is
// restored with its vCPUs stopped and the save removed. A transient
// failure (no key on the host now, Key Vault not answering, the
// surroundings not made, the read too slow) keeps the save, so a later
// wake tries again; ErrRestSaveLost removes it.
func (m *Manager) thawRest(ctx context.Context, g *state.Guest, sock string) (time.Duration, error) {
	id := g.GuestID
	rec, err := m.restRecords().Get(id)
	if err != nil || rec == nil || rec.State != park.StateComplete {
		return 0, errors.New("no rest save to thaw")
	}
	lost := func(why string, err error) (time.Duration, error) {
		m.discardRest(context.WithoutCancel(ctx), id)
		attrs := []any{"event", "guest_resting", "reason", why}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
		}
		m.log(g).Error("rest save lost", attrs...)
		return 0, ErrRestSaveLost
	}
	if a, _ := m.d.Systemd.IsActive(ctx, GuestUnit(id)); a {
		// A hypervisor that outlived the freeze's end (hostd died between
		// the complete record and the shutdown): it has been
		// snapshotted, so it is ended, never resumed (I-652), and the
		// thaw below restores the save.
		m.endFrozenHypervisor(ctx, g, sock)
	}
	if why := m.imageStale(ctx, g, rec, nil); why != "" {
		return lost(why, nil)
	}
	if m.d.Park.Sealer == nil {
		return 0, errNoKey
	}
	fc := m.fcfg()
	t0 := m.d.Now()
	uctx, ucancel := context.WithTimeout(ctx, fc.UnwrapTimeout)
	key, err := m.d.Park.Sealer.Unwrap(uctx, rec.WrappedKey, rec.KeyID)
	ucancel()
	if err != nil {
		if park.KeyGone(err) {
			return lost("the save's key is gone", err)
		}
		// Kept for the next wake: Key Vault not answering, or refusing
		// this host's identity (403), which an operator can fix. The
		// user reads the plain line; the log has the vault's answer.
		m.log(g).Warn("the save's key was not unwrapped; the save is kept", "event", "guest_resting", "err", err.Error())
		return 0, fmt.Errorf("%w: %v", errNoKey, err)
	}
	defer park.Wipe(key)
	if park.KeyCheck(key) != rec.KeyCheck {
		return lost("key does not match the record", nil)
	}
	// A mount a failed close left behind would make the open fail busy.
	_ = m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id))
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
		m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
		unmount()
		return 0, err
	}
	props := GuestUnitProps(m.classOf(g.Class), m.cfg.GuestUser, m.cfg.GuestsDir, dir, m.d.LVM.DevPath(VolumeName(id)), m.unitBundle(g))
	if err := m.d.Systemd.Run(ctx, GuestUnit(id), props, ch.RestoreArgs(dir, m.restSnapDir(id))); err != nil {
		m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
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
			m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
			return lost("the hypervisor exited during the thaw", nil)
		}
		select {
		case <-rctx.Done():
			m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
			unmount()
			return 0, errors.New("the rest save was not read back in time")
		case <-time.After(20 * time.Millisecond):
		}
	}
	took := m.d.Now().Sub(t0)
	// Read into the VM. The record goes first, so a save whose volume is
	// not removed now is an orphan the next settle removes, never a
	// "frozen" mark on a guest that runs.
	if err := m.restRecords().Delete(id); err != nil {
		m.log(g).Warn("rest save record not removed after the thaw", "event", "guest_resting", "err", err.Error())
	}
	m.discardRest(ctx, id)
	m.rebindDue.Store(id, true)
	return took, nil
}

// discardRest removes a guest's rest save: its image volume, its mount
// point and its record. On a Mac it is the save's directory.
func (m *Manager) discardRest(ctx context.Context, id string) {
	if !m.encryptedRests() {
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
	if m.restRecordDir() == "" {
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

// settleRestSaves runs at reconcile, before any guest is settled, on
// every Linux host whatever the freeze switch (the saves a hostd made
// before are read whether or not this one makes new ones):
//   - a record with no resting guest goes with its volume;
//   - `writing` (no snapshot asked): removed; a VM still up rests paused;
//   - `snapshotting` (hostd died during vm.snapshot): the VM must not be
//     resumed (I-652). With its hypervisor up and the save's volume still
//     mounted, the snapshot is taken again and the freeze finished, as the
//     park's reparkPaused does; otherwise the machine stops with
//     ReasonFreezeFailed;
//   - `complete` with its hypervisor still up (hostd died before the end):
//     the hypervisor is ended and the guest rests frozen;
//   - a frz-rst- volume no record claims goes.
func (m *Manager) settleRestSaves(ctx context.Context) {
	if !m.encryptedRests() || m.restRecordDir() == "" {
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
		if rerr != nil || r == nil {
			m.d.Log.Warn("rest save record unreadable; removed", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
			continue
		}
		if gerr != nil || g == nil || g.State != StateRunning || g.Resting == nil {
			m.d.Log.Info("rest save of a guest that is not resting removed", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
			continue
		}
		active, _ := m.d.Systemd.IsActive(ctx, GuestUnit(id))
		sock := ch.APISocket(m.guestDir(id))
		switch {
		case r.State == park.StateWriting:
			m.d.Log.Warn("rest save left before its snapshot removed; the guest rests paused if its VM still runs", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
		case r.State == restSnapshotting:
			if active && m.resnapshotRest(ctx, g, r, sock) {
				m.log(g).Info("freeze cut short by a hostd restart finished; the guest rests frozen", "event", "guest_resting")
				have[id] = true
				continue
			}
			m.log(g).Error("freeze cut short and not finished; the machine stops", "event", "guest_resting")
			if active {
				_ = m.d.CH.Shutdown(ctx, sock)
			}
			m.discardRest(ctx, id)
			m.loseRestWith(ctx, g, ReasonFreezeFailed)
		case r.State == park.StateComplete && active:
			m.log(g).Info("frozen guest's hypervisor outlived its freeze; ended", "event", "guest_resting")
			m.endFrozenHypervisor(ctx, g, sock)
			have[id] = true
		case r.State == park.StateComplete:
			have[id] = true
		default:
			m.discardRest(ctx, id)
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

// resnapshotRest finishes a freeze hostd was cut off from mid-snapshot:
// once the hypervisor answers with the VM paused, and the save's volume is
// still mounted from this boot, the snapshot is taken again into it and
// the freeze completed. It reports whether it did.
func (m *Manager) resnapshotRest(ctx context.Context, g *state.Guest, rec *park.Record, sock string) bool {
	fz, ok := m.d.CH.(ch.Parker)
	if !ok {
		return false
	}
	id := g.GuestID
	if fi, err := os.Stat(m.restSnapDir(id)); err != nil || !fi.IsDir() {
		return false
	}
	deadline := m.d.Now().Add(m.fcfg().ResumeWait)
	paused := false
	for m.d.Now().Before(deadline) {
		ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
		info, err := m.d.CH.Info(ictx, sock)
		cancel()
		if err == nil {
			paused = ch.VMState(info) == ch.StatePaused
			break
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
	}
	if !paused {
		return false
	}
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	uid, gid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		return false
	}
	if err := os.RemoveAll(m.restSnapDir(id)); err != nil {
		return false
	}
	if err := ensureDir(m.restSnapDir(id), 0o700, uid, gid); err != nil {
		return false
	}
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
	err = fz.Snapshot(sctx, sock, m.restSnapDir(id))
	scancel()
	if err != nil {
		m.log(g).Warn("snapshot after a freeze cut short failed", "event", "guest_resting", "err", err.Error())
		return false
	}
	if why, err := m.completeRest(ctx, g, rec, sock); why != "" {
		m.log(g).Warn("freeze cut short not completed", "event", "guest_resting", "reason", why, "err", errText(err))
		return false
	}
	return true
}

// Why a guest resting paused past the freeze line is not frozen
// (GuestSample.freeze_held, ENG-402, DECISIONS I-2022). Two machines of
// the owner's stayed paused for eleven hours and nothing said why: the
// reasons below were a log line every 30 s, a counter, or nothing at all
// (a webhook URL's rest, a host with no key). Each is now the sample's
// word, which `repose ls --json`, `repose status` and the project's
// events carry.
const (
	// HeldWebhook is a rest that stays paused because the machine has a
	// webhook URL (PauseGuest.stay_paused, I-1818).
	HeldWebhook = "webhook"
	// HeldNoKey is a host with no key to wrap a save's key with (an x86
	// host of the account's own): it never freezes (I-1818).
	HeldNoKey = "no_key"
	// HeldTooLarge is a save that would take over maxFreezeSnapshot to
	// write at the park's write rate.
	HeldTooLarge = "too_large"
	// HeldNoRoom is a host whose pool has no room for the save.
	HeldNoRoom = "no_room"
	// HeldFailed is a freeze that failed; the next waits FreezeRetry.
	HeldFailed = "failed"
)

// FreezeRetry is how long a guest whose freeze failed waits before the
// freeze loop tries it again. A failure made and removed a volume, and
// may have asked Key Vault to wrap a key; at the loop's 30 s that was
// 120 tries an hour for a fault that rarely clears in a minute. The
// cheap refusals (too_large, no_room) are asked again at every tick,
// since a wake elsewhere can make room.
var FreezeRetry = 10 * time.Minute

// freezeHold is one guest's last freeze refusal: its word, and the
// earliest time the next freeze may try.
type freezeHold struct {
	why   string
	retry time.Time
}

// hold records why a freeze of id did not happen, and returns false for
// freezeRest's caller. A failure waits FreezeRetry; every other word may
// be tried at the next tick.
func (m *Manager) hold(id, why string) bool {
	h := freezeHold{why: why}
	if why == HeldFailed {
		h.retry = m.d.Now().Add(FreezeRetry)
	}
	m.restMu.Lock()
	if _, resting := m.restingNow[id]; resting {
		m.freezeHolds[id] = h
	}
	m.restMu.Unlock()
	return false
}

// freezeDue reports whether the freeze loop may try id now: not while a
// failed freeze waits out FreezeRetry.
func (m *Manager) freezeDue(id string) bool {
	m.restMu.Lock()
	h := m.freezeHolds[id]
	m.restMu.Unlock()
	return h.retry.IsZero() || !m.d.Now().Before(h.retry)
}

// freezeHeld is GuestSample.freeze_held for g: why a guest resting
// paused past the freeze line is not frozen, "" while it is not resting,
// before the line, once frozen, and on a host whose saves are not
// Linux's (a Mac keeps its own rest by save, I-1682). The line is
// FreezeLine where the freeze is off (no key), so a host of the user's
// own says so once its machines have rested as long as a frozen one
// would have.
func (m *Manager) freezeHeld(g *state.Guest) string {
	if !m.encryptedRests() || g.Resting == nil || m.restSaved(g) {
		return ""
	}
	line := m.d.RestSaveAfter
	if line <= 0 {
		line = m.d.FreezeLine
	}
	if line <= 0 || m.d.Now().Sub(g.Resting.Since) < line {
		return ""
	}
	switch {
	case g.Resting.StayPaused:
		return HeldWebhook
	case m.d.RestBySave == nil:
		return HeldNoKey
	}
	m.restMu.Lock()
	defer m.restMu.Unlock()
	return m.freezeHolds[g.GuestID].why
}

// countFreeze counts a freeze's outcome: frozen, no_room, too_large or
// failed.
func (m *Manager) countFreeze(result string) {
	if m.d.Metrics != nil {
		m.d.Metrics.GuestFreeze.WithLabelValues(result).Inc()
	}
}
