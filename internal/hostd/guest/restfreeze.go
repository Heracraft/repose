package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/virtiofs"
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

// FeatureFreeze is the Hello feature that says this hostd accepts
// FreezeGuest and can save a machine's memory to disk on demand
// (DECISIONS I-2581).
const FeatureFreeze = "freeze"

// ErrThawHostBusy is returned by thawRest when host RAM cannot admit the
// thawed guest even after auto-freezing eligible paused neighbors
// (DECISIONS I-2582). The save is kept intact and the caller may retry.
var ErrThawHostBusy = errors.New("not enough free memory on host to thaw guest; try again shortly")

// takesFreeze reports whether this hostd accepts FreezeGuest commands
// (Hello.features FeatureFreeze). On an owned x86 server with OwnFreeze it
// stays true even while saves are held (no_tpm, no_tools, off, no_key) so
// FreezeGuest reaches hostd for its real refusal reason and works at once
// after SetHostFreeze("on") without waiting for a reconnect (DECISIONS I-2722).
func (m *Manager) takesFreeze() bool {
	if _, ok := m.d.CH.(ch.Parker); !ok {
		return false
	}
	if m.encryptedRests() {
		return m.d.Park.Sealer != nil && m.d.Park.Image != nil && m.restRecordDir() != ""
	}
	return m.d.RestBySave != nil
}

// canFreeze reports whether this host can freeze a running guest right now
// (Linux with an encrypted rest save sealer and image volume, or Mac with
// VZ rest saves). Own x86 hosts whose saves are held return false.
func (m *Manager) canFreeze() bool {
	return m.takesFreeze() && m.savesHeld() == ""
}

// ErrRestSaveLost is a thaw that found nothing to thaw: the save's volume
// is not there. The machine's memory is gone and it is stopped with
// ReasonRestSaveLost (wakeByID). Every other failure keeps the save
// (savekeep.go).
var ErrRestSaveLost = errors.New("the machine's saved memory could not be read back")

// errNoKey is a thaw on a host whose park has no key now (switched off,
// or Key Vault not configured): the save is kept and the wake says so.
var errNoKey = errors.New("its saved memory waits for its server's key")

// errSaveMismatch is a save that does not fit the machine as it is now:
// its disk, system or key changed since the freeze. Restored, it would
// break the disk. Its owner decides.
var errSaveMismatch = errors.New("the save does not fit the machine")

// errNewerSave is a thaw on a host whose hypervisor is older than the one
// that wrote the save: the save is kept and the wake says so.
var errNewerSave = errors.New("its saved memory waits for a newer hypervisor on its server")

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
	return err == nil && r != nil && (r.State == park.StateWriting || r.State == restSnapshotting)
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
				if m.cfg.Owned {
					// On an owned host every guest's class is the host's whole
					// RAM (ownedClass), so summing class sizes across 3-4
					// machines over-reserves tens of GB (DECISIONS I-2722).
					// Use each running guest's actual RSS, matching ParkAll.
					parkNeed += int64(m.memoryBytes(ctx, g))
				} else {
					parkNeed += int64(m.classOf(g.Class).MemMiB) << 20
				}
			}
		}
		if m.cfg.Owned && m.cfg.TotalMemBytes > 0 && parkNeed > int64(m.cfg.TotalMemBytes) {
			parkNeed = int64(m.cfg.TotalMemBytes)
		}
		if r := int64(float64(size)*m.cfg.PoolRefusePct/100) - int64(used) - parkNeed; r < room {
			room = r
		}
	}
	return max(min(room, m.underRoom()), 0)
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
	ok, _, _ := m.freezeRestWith(ctx, g, sock, false)
	return ok
}

// freezeRestWith performs an encrypted rest save. When explicit is true
// (FreezeGuest command), StayPaused (webhook auto-freeze hold) is bypassed
// because the owner explicitly requested freezing this machine (DECISIONS
// I-2581). Returns (frozen, whyNot, stuck), where stuck is a snapshot that
// was taken and not finished: the guest rests paused and must not be
// resumed before a freeze succeeds (I-652).
func (m *Manager) freezeRestWith(ctx context.Context, g *state.Guest, sock string, explicit bool) (bool, string, bool) {
	fz, ok := m.d.CH.(ch.Parker)
	id := g.GuestID
	if why := m.savesHeld(); why != "" {
		m.hold(id, why)
		return false, why, false
	}
	if !ok || m.d.Park.Sealer == nil || m.d.Park.Image == nil || m.restRecordDir() == "" {
		m.hold(id, HeldNoKey)
		return false, HeldNoKey, false
	}
	if m.Stopping(ctx) {
		return false, whyHostStopping, false
	}
	if !explicit && g.Resting != nil && g.Resting.StayPaused {
		m.hold(id, HeldWebhook)
		return false, HeldWebhook, false
	}
	if m.cfg.Park.RecordDir != "" {
		if r, _ := m.records().Get(id); r != nil {
			return false, whyParked, false // a park owns it
		}
	}
	// Wait for any previous async post-thaw volume removal for this guest so
	// we neither miscount pool space nor race lvremove with lvcreate (I-2353).
	if !m.waitDiscardRest(ctx, id) {
		if m.Stopping(ctx) {
			return false, whyHostStopping, false
		}
		return false, HeldFailed, false
	}
	fc := m.fcfg()
	need := m.memoryBytes(ctx, g)
	if atRate(need, fc.WriteRate) > maxFreezeSnapshot {
		m.log(g).Info("not frozen: its save would take too long to write; it rests paused", "event", "guest_resting", "need_bytes", need)
		m.countFreeze("too_large")
		m.hold(id, HeldTooLarge)
		return false, HeldTooLarge, false
	}
	if room := m.freezeRoom(ctx, id); room < 0 || need > uint64(room) {
		m.log(g).Info("not frozen: the host's disk has no room for the save; it rests paused", "event", "guest_resting",
			"need_bytes", need, "room_bytes", room)
		m.countFreeze("no_room")
		m.hold(id, HeldNoRoom)
		return false, HeldNoRoom, false
	}
	m.admitMu.Lock()
	m.freezing[id] = true
	m.admitMu.Unlock()
	defer func() {
		m.admitMu.Lock()
		delete(m.freezing, id)
		m.notifyFreezeDoneLocked()
		m.admitMu.Unlock()
	}()
	t0 := m.d.Now()
	key, err := park.NewKey()
	if err != nil {
		m.countFreeze("failed")
		m.hold(id, HeldFailed)
		return false, HeldFailed, false
	}
	defer park.Wipe(key)
	wrapped, keyID, err := m.d.Park.Sealer.Wrap(key)
	if err != nil {
		m.log(g).Warn("not frozen: the save's key could not be wrapped; it rests paused", "event", "guest_resting", "err", err.Error())
		m.countFreeze("failed")
		m.hold(id, HeldFailed)
		return false, HeldFailed, false
	}
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	uid, gid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		m.countFreeze("failed")
		m.hold(id, HeldFailed)
		return false, HeldFailed, false
	}
	chv := m.saveVersion(ctx, g, sock)
	rec := &park.Record{
		GuestID: id, State: park.StateWriting, Reason: "rest", CreatedAt: m.d.Now().UTC(), HostBootID: m.bootID(),
		Closure: g.SystemClosure, BaseVersion: g.BaseVersion, Class: g.Class, VolumeBytes: g.VolumeBytes, Hypervisor: chv,
		FS: m.d.Park.Image.FS(), AuthShare: m.argsHaveAuthShare(id), KeyID: keyID, WrappedKey: wrapped, KeyCheck: park.KeyCheck(key),
		MemoryBytes: need,
	}
	recs := m.restRecords()
	prior, err := m.saveState(id)
	if err != nil {
		m.log(g).Warn("not frozen: its rest record could not be read", "event", "guest_resting", "err", err.Error())
		m.hold(id, HeldFailed)
		return false, HeldFailed, false
	}
	fail := func(why string, err error) (bool, string, bool) {
		if prior == restSnapshotting {
			// Still a VM that must not run before it is saved (I-652): keep
			// the record in restSnapshotting while dropping the failed volume.
			rec.State = restSnapshotting
			if perr := recs.Put(rec); perr != nil {
				m.log(g).Error("rest record not written", "event", "guest_resting", "err", perr.Error())
			}
			if m.d.Park.Image != nil {
				_ = m.d.Park.Image.Remove(context.WithoutCancel(ctx), restImageName(id), m.restDir(id))
			}
		} else {
			m.discardRest(context.WithoutCancel(ctx), id)
		}
		attrs := []any{"event", "guest_resting", "reason", why}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
		}
		m.log(g).Warn("not frozen; it rests paused", attrs...)
		m.countFreeze("failed")
		m.hold(id, HeldFailed)
		return false, HeldFailed, false
	}
	// The volume and the record, under the park lock.
	if !m.tryLockPark() {
		return false, whyParked, false
	}
	setup := func() (string, error) {
		defer m.unlockPark()
		if prior == restSnapshotting {
			// Keep the record in restSnapshotting across the volume recreate so
			// a hostd kill here never lets the next start resume a snapshotted
			// VM (I-652).
			rec.State = restSnapshotting
			if err := recs.Put(rec); err != nil {
				return "record not written", err
			}
			if m.d.Park.Image != nil {
				_ = m.d.Park.Image.Remove(ctx, restImageName(id), m.restDir(id))
			}
		} else {
			if prior != "" {
				// The save it was last read from, or the rest of a freeze that
				// did not finish. The machine is in its hypervisor, whole.
				m.discardRest(ctx, id)
			}
			if err := recs.Put(rec); err != nil {
				return "record not written", err
			}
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
		if rec.State != restSnapshotting {
			rec.State = restSnapshotting
			if err := recs.Put(rec); err != nil {
				return "record not written", err
			}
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
	m.ownRate.saw(need, saved.Sub(t0))
	if why, err := m.completeRest(ctx, g, rec, sock); why != "" {
		// The machine is still whole in its hypervisor, which must not run
		// on (I-652): it rests paused, its record says so, and the next
		// tick or wake saves it again.
		m.log(g).Error("not frozen: its save was not finished; it rests paused", "event", "guest_resting", "reason", why, "err", errText(err))
		m.countFreeze("failed")
		m.hold(id, HeldFailed)
		return false, HeldFailed, true
	}
	m.countFreeze("frozen")
	m.log(g).Info("guest frozen", "event", "guest_resting", "save_ms", saved.Sub(t0).Milliseconds(),
		"total_ms", m.d.Now().Sub(t0).Milliseconds(), "image_bytes", rec.ImageBytes)
	m.emitRestTier(g, TierFrozen, "frozen")
	return true, "", false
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
// restored with its vCPUs stopped, and the save waits for the machine's
// answer (savekeep.go). A failure keeps the save, so a later wake tries
// again; only a save whose volume is not there is lost.
func (m *Manager) thawRest(ctx context.Context, g *state.Guest, sock string) (time.Duration, error) {
	id := g.GuestID
	if !m.waitDiscardRest(ctx, id) {
		return 0, ctx.Err()
	}
	rec, err := m.restRecords().Get(id)
	if err != nil || rec == nil || rec.State != park.StateComplete {
		return 0, errors.New("no rest save to thaw")
	}
	kept := func(why string, err error) (time.Duration, error) {
		m.log(g).Error("frozen machine not thawed; its save is kept", "event", "guest_resting", "reason", why, "err", errText(err))
		return 0, fmt.Errorf("%w: %s", errSaveMismatch, why)
	}
	if a, err := m.d.Systemd.IsActive(ctx, GuestUnit(id)); err != nil {
		return 0, err
	} else if a {
		// A hypervisor that outlived the freeze's end (hostd died between
		// the complete record and the shutdown): it has been
		// snapshotted, so it is ended, never resumed (I-652), and the
		// thaw below restores the save.
		m.endFrozenHypervisor(ctx, g, sock)
	}
	if !m.opensSave(ctx, rec) {
		// The hypervisor went back to an older one. The save is good, and
		// opens again when the host has the newer one.
		return 0, errNewerSave
	}
	if why, err := m.imageStale(ctx, g, rec, nil); err != nil {
		return 0, fmt.Errorf("the machine was not checked against its save: %w", err)
	} else if why != "" {
		return kept(why, nil)
	}
	if m.d.Park.Sealer == nil {
		return 0, errNoKey
	}
	releaseThaw, err := m.admitThaw(ctx, g, rec)
	if err != nil {
		return 0, err
	}
	defer releaseThaw()
	fc := m.fcfg()
	t0 := m.d.Now()
	dir := m.guestDir(id)
	if err := m.prepareGuestDir(dir); err != nil {
		return 0, err
	}
	// Run independent thaw setup concurrently (DECISIONS I-2353):
	//  - Sealer.Unwrap + Image.Open (Key Vault + lvchange + cryptsetup + mount)
	//  - restoreSurroundingsPrepared (tap + nftables + tc + virtiofsd + auth share)
	subCtx, subCancel := context.WithCancel(ctx)
	var (
		wg           sync.WaitGroup
		imgAttempted bool
		imgWhy       string
		volumeGone   bool
		imgErr       error
		surrErr      error
		imgMs        int64
		surrMs       int64
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		st := m.d.Now()
		uctx, ucancel := context.WithTimeout(subCtx, fc.UnwrapTimeout)
		uctx = park.WithUnwrapAudit(uctx, id, park.UnwrapReasonThaw)
		key, uerr := m.d.Park.Sealer.Unwrap(uctx, rec.WrappedKey, rec.KeyID)
		ucancel()
		if uerr != nil {
			if park.KeyGone(uerr) {
				imgWhy, imgErr = "the save's key is gone", uerr
			} else {
				// Kept for the next wake: Key Vault not answering, or refusing
				// this host's identity (403), which an operator can fix. The
				// user reads the plain line; the log has the vault's answer.
				m.log(g).Warn("the save's key was not unwrapped; the save is kept", "event", "guest_resting", "err", uerr.Error())
				imgErr = fmt.Errorf("%w: %v", errNoKey, uerr)
			}
			subCancel()
			return
		}
		defer park.Wipe(key)
		if park.KeyCheck(key) != rec.KeyCheck {
			imgWhy = "key does not match the record"
			subCancel()
			return
		}
		// A mount a failed close left behind would make the open fail busy.
		_ = m.d.Park.Image.Close(subCtx, restImageName(id), m.restDir(id))
		imgAttempted = true
		if oerr := m.d.Park.Image.Open(subCtx, restImageName(id), key, m.restDir(id), rec.FS); oerr != nil {
			if ok, verr := m.d.LVM.VolumeExists(context.WithoutCancel(ctx), park.LVName(restImageName(id))); verr == nil && !ok {
				volumeGone, imgErr = true, oerr
			} else {
				imgErr = fmt.Errorf("save volume not opened: %w", oerr)
			}
			subCancel()
			return
		}
		imgMs = m.d.Now().Sub(st).Milliseconds()
	}()
	go func() {
		defer wg.Done()
		st := m.d.Now()
		if err := m.restoreSurroundingsPrepared(subCtx, g, rec.AuthShare, func(string) {}); err != nil {
			surrErr = err
			subCancel()
			return
		}
		surrMs = m.d.Now().Sub(st).Milliseconds()
	}()
	wg.Wait()
	subCancel()

	unmount := func() {
		if err := m.d.Park.Image.Close(context.WithoutCancel(ctx), restImageName(id), m.restDir(id)); err != nil {
			m.log(g).Warn("save volume not closed", "event", "guest_resting", "err", err.Error())
		}
	}
	if ctx.Err() != nil {
		// hostd is being stopped. What is there now stays for the next one,
		// which takes it down and thaws anew.
		return 0, ctx.Err()
	}
	if imgWhy != "" || imgErr != nil || surrErr != nil {
		m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
		if imgAttempted {
			unmount()
		}
		if volumeGone {
			// Leave the record to loseRestWith, which stops the monitor
			// first: it must not find an ended unit with no save.
			m.log(g).Error("rest save lost", "event", "guest_resting", "reason", "save volume missing", "err", errText(imgErr))
			return 0, ErrRestSaveLost
		}
		if imgWhy != "" {
			return kept(imgWhy, imgErr)
		}
		if imgErr != nil {
			return 0, imgErr
		}
		return 0, surrErr
	}

	tRestore := m.d.Now()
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
		if a, err := m.d.Systemd.IsActive(rctx, GuestUnit(id)); err == nil && !a {
			m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
			unmount()
			return 0, errors.New("the hypervisor ended before the save was read")
		}
		select {
		case <-rctx.Done():
			if ctx.Err() != nil {
				return 0, ctx.Err() // as above
			}
			m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
			unmount()
			return 0, errors.New("the rest save was not read back in time")
		case <-time.After(20 * time.Millisecond):
		}
	}
	now := m.d.Now()
	took := now.Sub(t0)
	chRestoreMs := now.Sub(tRestore).Milliseconds()
	// Read into the VM. The record says so before anything else happens: a
	// `complete` one beside a running VM would have the next hostd end it.
	// The volume is closed now, so its key leaves the kernel, off the
	// wake's critical path (I-2353), and removed once the machine answered.
	if err := m.setSaveState(id, park.StateComplete, saveRead); err != nil {
		m.teardownHypervisor(context.WithoutCancel(ctx), g, false)
		unmount()
		return 0, fmt.Errorf("rest record: %w", err)
	}
	m.awaitAnswer(id)
	m.startAsyncRestCleanup(id, func(cctx context.Context) {
		if err := m.d.Park.Image.Close(cctx, restImageName(id), m.restDir(id)); err != nil {
			m.d.Log.Warn("save volume not closed", "event", "guest_resting", "guest_id", id, "err", err.Error())
		}
	})
	m.rebindDue.Store(id, true)
	m.log(g).Info("thaw phases", "event", "guest_resting",
		"unwrap_open_ms", imgMs, "surroundings_ms", surrMs,
		"ch_restore_ms", chRestoreMs, "total_ms", took.Milliseconds(),
		"image_bytes", rec.ImageBytes)
	return took, nil
}

// startAsyncDiscardRest removes a thawed guest's rest image volume in the
// background after its record was already deleted synchronously (I-2353).
// Never touches restRecords() so it cannot race a subsequent freeze record.
// Retries transiently busy unmount/lvremove calls and queues any persistent
// failure in retryDiscard so SaveRests reaps it without waiting for a restart.
func (m *Manager) startAsyncDiscardRest(id string) {
	m.startAsyncRestCleanup(id, func(ctx context.Context) {
		if m.d.Park.Image == nil {
			_ = os.Remove(m.restDir(id))
			return
		}
		backoffs := []time.Duration{250 * time.Millisecond, time.Second, 3 * time.Second}
		var err error
		for attempt := 0; attempt <= len(backoffs); attempt++ {
			if err = m.d.Park.Image.Remove(ctx, restImageName(id), m.restDir(id)); err == nil {
				_ = os.Remove(m.restDir(id))
				m.restMu.Lock()
				delete(m.retryDiscard, id)
				m.restMu.Unlock()
				return
			}
			if attempt == len(backoffs) {
				break
			}
			select {
			case <-time.After(backoffs[attempt]):
			case <-ctx.Done():
				return
			}
		}
		m.d.Log.Warn("rest save volume not removed; will retry", "event", "guest_resting", "guest_id", id, "err", err.Error())
		m.restMu.Lock()
		if m.retryDiscard == nil {
			m.retryDiscard = map[string]bool{}
		}
		m.retryDiscard[id] = true
		m.restMu.Unlock()
	})
}

// retryFailedRestDiscards reaps any frz-rst-* volumes whose async post-thaw
// removal failed all immediate retries, skipping any guest that now has a live
// rest record or an active discard in flight (DECISIONS I-2353).
func (m *Manager) retryFailedRestDiscards(ctx context.Context) {
	if !m.encryptedRests() || m.d.Park.Image == nil {
		return
	}
	m.restMu.Lock()
	if len(m.retryDiscard) == 0 {
		m.restMu.Unlock()
		return
	}
	ids := make([]string, 0, len(m.retryDiscard))
	for id := range m.retryDiscard {
		if m.restDiscard[id] == nil {
			ids = append(ids, id)
		}
	}
	m.restMu.Unlock()
	for _, id := range ids {
		l := m.wakeLock(id)
		l.Lock()
		if m.restRecordDir() != "" {
			if r, err := m.restRecords().Get(id); err == nil && r != nil {
				m.restMu.Lock()
				delete(m.retryDiscard, id)
				m.restMu.Unlock()
				l.Unlock()
				continue
			}
		}
		if err := m.d.Park.Image.Remove(ctx, restImageName(id), m.restDir(id)); err == nil {
			_ = os.Remove(m.restDir(id))
			m.restMu.Lock()
			delete(m.retryDiscard, id)
			m.restMu.Unlock()
		}
		l.Unlock()
	}
}

// startAsyncRemoveDir deletes a renamed save directory in the background on
// non-encrypted hosts (Mac) off the wake critical path (DECISIONS I-2353).
func (m *Manager) startAsyncRemoveDir(id, dir string) {
	m.startAsyncRestCleanup(id, func(context.Context) {
		_ = os.RemoveAll(dir)
	})
}

func (m *Manager) startAsyncRestCleanup(id string, fn func(context.Context)) {
	done := make(chan struct{})
	m.restMu.Lock()
	if m.restDiscard == nil {
		m.restDiscard = map[string]chan struct{}{}
	}
	prev := m.restDiscard[id]
	m.restDiscard[id] = done
	m.restMu.Unlock()
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		defer func() {
			m.restMu.Lock()
			if m.restDiscard[id] == done {
				delete(m.restDiscard, id)
			}
			m.restMu.Unlock()
			close(done)
		}()
		if prev != nil {
			<-prev
		}
		base := m.ctx
		if base == nil {
			base = context.Background()
		}
		dctx, cancel := context.WithTimeout(base, 60*time.Second)
		defer cancel()
		fn(dctx)
	}()
}

// waitDiscardRest waits for any in-flight async rest-save cleanup of guest id
// to finish before a new freeze, thaw or destroy touches the same volume or
// directory (DECISIONS I-2353). Returns false only if ctx ends first.
func (m *Manager) waitDiscardRest(ctx context.Context, id string) bool {
	m.restMu.Lock()
	done := m.restDiscard[id]
	m.restMu.Unlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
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
// Waits for any in-flight async post-thaw cleanup first so a destroy right
// after a thaw never hits EBUSY removing guestDir (DECISIONS I-2353).
func (m *Manager) dropRestSave(ctx context.Context, g *state.Guest) {
	m.dropRestSaveWith(ctx, g, "destroy")
}

func (m *Manager) dropRestSaveWith(ctx context.Context, g *state.Guest, reason string) {
	m.waitDiscardRest(ctx, g.GuestID)
	if !m.restSaved(g) {
		return
	}
	// Stop the monitor before deleting the save record so checkUnits cannot
	// see an inactive hypervisor with no save and fire unexpectedExit before
	// the caller transitions the guest out of running.
	if mon := m.removeMonitor(g.GuestID); mon != nil {
		mon.stop()
	}
	m.discardRest(ctx, g.GuestID)
	if err := m.setResting(g, nil, reason); err != nil {
		m.log(g).Warn("resting mark not cleared before "+reason, "event", "guest_resting", "err", err.Error())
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
	m.discardRest(context.WithoutCancel(ctx), g.GuestID)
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
//     park's reparkPaused does. When that fails it rests paused, and the
//     next tick or wake saves it anew. With no hypervisor there is neither
//     machine nor save, and it stops with ReasonFreezeFailed;
//   - `read` and `resumed`: a wake the last hostd did not see through
//     (settleWoken);
//   - `complete` with its hypervisor still up (hostd died before the end):
//     the hypervisor is ended and the guest rests frozen;
//   - a frz-rst- volume no record claims goes.
//
// It returns guest IDs whose save could not be settled (e.g. a transient
// IsActive or read error, or an in-flight wake holding wakeLock) so Reconcile
// does not run reconcileGuest and drop an unsettled save.
func (m *Manager) settleRestSaves(ctx context.Context) map[string]bool {
	// Reap any renamed save dirs left by a crash during async post-thaw removal.
	if matches, err := filepath.Glob(filepath.Join(m.cfg.GuestsDir, "*", "rest.removing-*")); err == nil {
		for _, p := range matches {
			_ = os.RemoveAll(p)
		}
	}
	if !m.encryptedRests() {
		return m.settleWokenDirs(ctx)
	}
	if m.restRecordDir() == "" {
		return nil
	}
	recs := m.restRecords()
	ids, err := recs.List()
	if err != nil {
		m.d.Log.Warn("rest save records not listed", "event", "guest_resting", "err", err.Error())
		return nil
	}
	have := map[string]bool{}
	unsettled := map[string]bool{}
	var locks []*sync.Mutex
	defer func() {
		for _, l := range locks {
			l.Unlock()
		}
	}()
	for _, id := range ids {
		// A wake or a freeze under way, when a reconcile runs later than
		// hostd's start, is not to be settled under its feet.
		l := m.wakeLock(id)
		if !l.TryLock() {
			have[id] = true
			unsettled[id] = true
			continue
		}
		locks = append(locks, l)
		r, rerr := recs.Get(id)
		g, gerr := m.d.State.GetGuest(id)
		gone := errors.Is(gerr, state.ErrNotFound)
		if !gone && (rerr != nil || r == nil || gerr != nil) {
			m.d.Log.Error("rest save not settled: its record or its guest could not be read", "event", "guest_resting", "guest_id", id, "err", errText(errors.Join(rerr, gerr)))
			have[id] = true
			unsettled[id] = true
			continue
		}
		woken := !gone && rerr == nil && (r.State == saveRead || r.State == saveResumed)
		if gone || g.State != StateRunning || (g.Resting == nil && !woken) {
			m.d.Log.Info("rest save of a guest that is not resting removed", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
			continue
		}
		active, aerr := m.d.Systemd.IsActive(ctx, GuestUnit(id))
		if aerr != nil {
			m.log(g).Error("rest save not settled: its unit could not be asked", "event", "guest_resting", "err", aerr.Error())
			have[id] = true
			unsettled[id] = true
			continue
		}
		sock := ch.APISocket(m.guestDir(id))
		switch {
		case woken:
			keep, uns := m.settleWoken(ctx, g)
			if uns {
				have[id] = true
				unsettled[id] = true
				continue
			}
			if keep {
				have[id] = true
				continue
			}
			// Its disk went on without it. It goes down as any machine
			// whose hypervisor ended (reconcileGuest).
			m.discardRest(ctx, id)
			if g.Resting != nil {
				if err := m.setResting(g, nil, "reconciled"); err != nil {
					m.log(g).Warn("resting mark not cleared", "event", "guest_resting", "err", err.Error())
				}
			}
		case r.State == park.StateWriting:
			m.d.Log.Warn("rest save left before its snapshot removed; the guest rests paused if its VM still runs", "event", "guest_resting", "guest_id", id)
			m.discardRest(ctx, id)
		case r.State == restSnapshotting:
			if active && m.resnapshotRest(ctx, g, r, sock) {
				m.log(g).Info("freeze cut short by a hostd restart finished; the guest rests frozen", "event", "guest_resting")
				have[id] = true
				continue
			}
			if active {
				m.log(g).Error("freeze cut short and not finished; the guest rests paused until it is saved anew", "event", "guest_resting")
				have[id] = true
				continue
			}
			m.log(g).Error("the hypervisor ended during its freeze; the machine stops", "event", "guest_resting")
			m.discardRest(ctx, id)
			m.loseRestWith(ctx, g, ReasonFreezeFailed)
		case r.State == park.StateComplete && active:
			m.log(g).Info("frozen guest's hypervisor outlived its freeze; ended", "event", "guest_resting")
			m.endFrozenHypervisor(ctx, g, sock)
			if m.d.Park.Image != nil {
				_ = m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id))
			}
			have[id] = true
		case r.State == park.StateComplete:
			// A hostd stopped mid-thaw (after Image.Open / AddTap, before Run)
			// or after Put(complete) before Image.Close can leave the dm-crypt
			// mapping open or surroundings up beside an inactive frozen guest.
			if m.d.Park.Image != nil {
				_ = m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id))
			}
			m.teardownFrozenSurroundings(ctx, g)
			have[id] = true
		default:
			m.discardRest(ctx, id)
		}
	}
	if m.d.Park.Image == nil {
		return unsettled
	}
	vols, err := m.d.LVM.ListVolumes(ctx)
	if err != nil {
		return unsettled
	}
	for _, v := range vols {
		id, ok := strings.CutPrefix(v, "frz-"+restImagePrefix)
		if !ok || have[id] {
			continue
		}
		m.d.Log.Info("rest save volume with no record removed", "event", "guest_resting", "guest_id", id)
		m.discardRest(ctx, id)
	}
	return unsettled
}

// teardownFrozenSurroundings cleans up a tap, firewall rules or virtiofsd left
// up beside an inactive frozen guest when hostd stopped mid-thaw before Run.
func (m *Manager) teardownFrozenSurroundings(ctx context.Context, g *state.Guest) {
	if ok, _ := m.d.Net.TapExists(ctx, g.Tap); ok {
		m.teardownHypervisor(ctx, g, false)
		return
	}
	if v, _ := m.d.Systemd.IsActive(ctx, virtiofs.Unit(g.GuestID)); v {
		_ = virtiofs.Stop(ctx, m.d.Systemd, g.GuestID)
	}
	if v, _ := m.d.Systemd.IsActive(ctx, virtiofs.AuthUnit(g.GuestID)); v {
		_ = virtiofs.StopAuth(ctx, m.d.Systemd, g.GuestID)
	}
}

// settleWokenDirs is settleRestSaves on a Mac: the saves whose machines
// were coming back, plus any launcher still running beside a whole save.
func (m *Manager) settleWokenDirs(ctx context.Context) map[string]bool {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil
	}
	unsettled := map[string]bool{}
	for _, g := range gs {
		l := m.wakeLock(g.GuestID)
		if !l.TryLock() {
			if st, _ := m.saveState(g.GuestID); st != "" {
				unsettled[g.GuestID] = true
			}
			continue // a wake under way settles its own
		}
		st, _ := m.saveState(g.GuestID)
		switch st {
		case saveRead, saveResumed:
			if g.State != StateRunning {
				m.dropWokenSave(g.GuestID)
			} else {
				keep, uns := m.settleWoken(ctx, g)
				if uns {
					unsettled[g.GuestID] = true
				} else if !keep {
					m.dropWokenSave(g.GuestID)
				}
			}
		case park.StateComplete:
			if g.State == StateRunning && g.Resting != nil {
				active, aerr := m.d.Systemd.IsActive(ctx, GuestUnit(g.GuestID))
				if aerr != nil {
					m.log(g).Error("rest save not settled: its unit could not be asked", "event", "guest_resting", "err", aerr.Error())
					unsettled[g.GuestID] = true
				} else if active {
					m.log(g).Info("frozen guest's hypervisor outlived its freeze or restore; ended", "event", "guest_resting")
					if err := m.endMacFrozenHypervisor(ctx, g, ch.APISocket(m.guestDir(g.GuestID))); err != nil {
						m.log(g).Warn("frozen guest's hypervisor did not end at reconcile", "event", "guest_resting", "err", err.Error())
						unsettled[g.GuestID] = true
					}
				}
			}
		}
		l.Unlock()
	}
	return unsettled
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
// guestFreezeAfter returns the effective freeze line for g: the shorter of
// hostLine and g.Resting.FreezeAfterS (when positive, DECISIONS I-2362).
func (m *Manager) guestFreezeAfter(g *state.Guest, hostLine time.Duration) time.Duration {
	line := hostLine
	if g != nil && g.Resting != nil && g.Resting.FreezeAfterS > 0 {
		override := time.Duration(g.Resting.FreezeAfterS) * time.Second
		if line <= 0 || override < line {
			line = override
		}
	}
	return line
}

func (m *Manager) freezeHeld(g *state.Guest) string {
	if !m.encryptedRests() || g.Resting == nil || m.restSaved(g) {
		return ""
	}
	line := m.d.RestSaveAfter
	if line <= 0 {
		line = m.d.FreezeLine
	}
	line = m.guestFreezeAfter(g, line)
	if line <= 0 || m.d.Now().Sub(g.Resting.Since) < line {
		return ""
	}
	switch {
	case g.Resting.StayPaused:
		return HeldWebhook
	case m.savesHeld() != "":
		return m.savesHeld()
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

// isThawing reports whether id currently holds an in-flight thaw memory
// admission (DECISIONS I-2582).
func (m *Manager) isThawing(id string) bool {
	m.admitMu.Lock()
	_, ok := m.thawing[id]
	m.admitMu.Unlock()
	return ok
}

// notifyFreezeDoneLocked wakes every waiter blocked in waitForInFlightFreeze.
// Caller holds m.admitMu.
func (m *Manager) notifyFreezeDoneLocked() {
	if m.freezeDone != nil {
		close(m.freezeDone)
		m.freezeDone = nil
	}
}

// waitForInFlightFreeze waits while at least one guest on this host is in
// m.freezing until tryFn() returns true, no freezes remain in flight, or ctx
// (bounded by maxFreezeSnapshot+30s) expires (DECISIONS I-2587). Prevents a
// same-host async swap from failing spuriously with host_busy or
// insufficient_capacity when the victim is releasing RAM right beside it.
func (m *Manager) waitForInFlightFreeze(ctx context.Context, tryFn func() bool) bool {
	if tryFn() {
		return true
	}
	wctx, cancel := context.WithTimeout(ctx, maxFreezeSnapshot+30*time.Second)
	defer cancel()
	for {
		m.admitMu.Lock()
		if len(m.freezing) == 0 {
			m.admitMu.Unlock()
			return tryFn()
		}
		if m.freezeDone == nil {
			m.freezeDone = make(chan struct{})
		}
		ch := m.freezeDone
		m.admitMu.Unlock()
		select {
		case <-ch:
			if tryFn() {
				return true
			}
		case <-wctx.Done():
			return tryFn()
		}
	}
}

// admitThaw checks that this host has physical and logical RAM headroom
// to restore a frozen guest without risking host OOM (DECISIONS I-2582).
// On a fleet host whose RAM is tight, it first waits for any in-flight
// freeze on this host to finish releasing RAM (I-2587), then auto-freezes
// eligible paused neighbors (oldest paused first, respecting StayPaused)
// until the guest fits, or returns ErrThawHostBusy with the save left intact.
func (m *Manager) admitThaw(ctx context.Context, g *state.Guest, rec *park.Record) (func(), error) {
	need := (m.classOf(g.Class).MemMiB + OverheadMiB) << 20
	if m.cfg.Owned && rec.MemoryBytes > 0 {
		// Guests on an owned host share its memory and reserve none, so
		// what counts is what this one had when it was saved.
		need = rec.MemoryBytes
	}
	if m.tryAdmitThaw(g.GuestID, need) {
		return func() { m.releaseThaw(g.GuestID) }, nil
	}
	// Host RAM is tight: serialise eviction across concurrent thaws so
	// two thaws never double-evict more neighbors than necessary.
	m.evictMu.Lock()
	defer m.evictMu.Unlock()
	if m.waitForInFlightFreeze(ctx, func() bool { return m.tryAdmitThaw(g.GuestID, need) }) {
		return func() { m.releaseThaw(g.GuestID) }, nil
	}
	m.evictPausedForThaw(ctx, g.GuestID, need)
	if m.tryAdmitThaw(g.GuestID, need) {
		return func() { m.releaseThaw(g.GuestID) }, nil
	}
	return nil, ErrThawHostBusy
}

// tryAdmitThaw atomically verifies logical active RAM and kernel
// MemAvailable bounds under admitMu, reserving need in m.thawing[id].
func (m *Manager) tryAdmitThaw(id string, need uint64) bool {
	m.admitMu.Lock()
	defer m.admitMu.Unlock()
	if _, already := m.thawing[id]; already {
		return true
	}
	if m.cfg.Owned {
		if !m.ownedThawFits(need) {
			return false
		}
		m.thawing[id] = need
		return true
	}
	total := m.cfg.TotalMemBytes
	var avail uint64
	if m.d.MemInfo != nil {
		if t, a, err := m.d.MemInfo(); err == nil {
			if t > 0 {
				total = t
			}
			avail = a
		}
	}
	// Logical bound: total - hostReserve - activeReserved (including other
	// in-flight thaws) must accommodate need.
	activeReserved := m.reservedBytesWithThawing(m.thawing, m.freezing)
	if total < m.cfg.HostReserveBytes+activeReserved+need {
		return false
	}
	// Kernel reality bound: when MemAvailable is known, never let concurrent
	// thaws drive kernel MemAvailable below kernelFloor (at most 2 GiB or
	// half of HostReserveBytes).
	if avail > 0 {
		var inFlight uint64
		for _, b := range m.thawing {
			inFlight += b
		}
		kernelFloor := min(uint64(2<<30), m.cfg.HostReserveBytes/2)
		if avail < inFlight+need+kernelFloor {
			return false
		}
	}
	m.thawing[id] = need
	return true
}

func (m *Manager) releaseThaw(id string) {
	m.admitMu.Lock()
	delete(m.thawing, id)
	m.admitMu.Unlock()
}

// evictPausedForThaw freezes eligible paused neighbors on this host
// (oldest paused first, respecting StayPaused and FreezeRetry) until
// tryAdmitThaw would succeed or no eligible neighbors remain. Called with
// m.evictMu held and m.admitMu NOT held.
func (m *Manager) evictPausedForThaw(ctx context.Context, thawingID string, need uint64) {
	if !m.canFreeze() {
		return
	}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	var cands []*state.Guest
	for _, other := range gs {
		if other.GuestID == thawingID || other.State != StateRunning || other.Resting == nil {
			continue
		}
		if other.Resting.StayPaused || m.restSaved(other) || m.isThawing(other.GuestID) {
			continue
		}
		if m.commandInFlight(other.GuestID, "") || !m.freezeDue(other.GuestID) {
			continue
		}
		cands = append(cands, other)
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].Resting.Since.Before(cands[j].Resting.Since)
	})
	for _, other := range cands {
		if ctx.Err() != nil {
			return
		}
		id := other.GuestID
		l := m.wakeLock(id)
		// Non-blocking TryLock prevents any AB-BA cycle with a concurrent
		// wakeByID(id) that already holds wakeLock(id) and waits on evictMu.
		if !l.TryLock() {
			continue
		}
		cur, gerr := m.getGuest(id)
		var froze bool
		if gerr == nil && cur.State == StateRunning && cur.Resting != nil && !cur.Resting.StayPaused && !m.restSaved(cur) && m.unitRunning(ctx, cur) {
			m.log(cur).Info("auto-freezing paused neighbor to make RAM room for thaw", "event", "guest_resting", "for_guest_id", thawingID)
			froze = m.saveRest(ctx, cur, ch.APISocket(m.guestDir(id)))
		}
		l.Unlock()
		if froze {
			// Check whether enough room is now available without reserving yet
			// (the caller immediately calls tryAdmitThaw after we return).
			if m.thawRoomAvailable(thawingID, need) {
				return
			}
		}
	}
}

// thawRoomAvailable checks the same bounds as tryAdmitThaw without
// mutating m.thawing.
func (m *Manager) thawRoomAvailable(id string, need uint64) bool {
	m.admitMu.Lock()
	defer m.admitMu.Unlock()
	if m.cfg.Owned {
		return m.ownedThawFits(need)
	}
	total := m.cfg.TotalMemBytes
	var avail uint64
	if m.d.MemInfo != nil {
		if t, a, err := m.d.MemInfo(); err == nil {
			if t > 0 {
				total = t
			}
			avail = a
		}
	}
	activeReserved := m.reservedBytesWithThawing(m.thawing, m.freezing)
	if total < m.cfg.HostReserveBytes+activeReserved+need {
		return false
	}
	if avail > 0 {
		var inFlight uint64
		for _, b := range m.thawing {
			inFlight += b
		}
		kernelFloor := min(uint64(2<<30), m.cfg.HostReserveBytes/2)
		if avail < inFlight+need+kernelFloor {
			return false
		}
	}
	return true
}

// freezeCmd handles FreezeGuest: pauses an awake guest (if needed) and
// saves its memory to disk encrypted so its RAM is freed immediately
// (DECISIONS I-2581). Pre-flight checks run before pausing so a refusal
// leaves an awake guest completely intact; if the save fails before
// vm.snapshot, an awake guest is resumed cleanly.
func (m *Manager) freezeCmd(ctx context.Context, commandID string, c *hostdv1.FreezeGuest) (*hostdv1.FreezeResult, *Error) {
	if c.GuestId == "" {
		return nil, errf(CodeInvalidArgument, "guest_id required")
	}
	reason := c.Reason
	if reason == "" {
		reason = "freeze"
	}
	id := c.GuestId
	l := m.wakeLock(id)
	l.Lock()
	defer l.Unlock()

	g, gerr := m.getGuest(id)
	if gerr != nil {
		return nil, gerr
	}
	refuse := func(why string) (*hostdv1.FreezeResult, *Error) {
		m.log(g).Info("explicit freeze refused", "event", "guest_resting", "reason", reason, "why_not", why)
		return &hostdv1.FreezeResult{Frozen: false, WhyNot: why}, nil
	}
	if m.Stopping(ctx) {
		return refuse(whyHostStopping)
	}
	if g.State != StateRunning {
		return refuse(whyNotRunning)
	}
	if m.restSaved(g) {
		at := m.d.Now().Unix()
		if g.Resting != nil && !g.Resting.Since.IsZero() {
			at = g.Resting.Since.Unix()
		}
		return &hostdv1.FreezeResult{Frozen: true, AlreadyFrozen: true, At: at}, nil
	}
	if m.commandInFlight(id, commandID) {
		return refuse(whyCommandInFlight)
	}
	if m.onArriving(id) || m.onNBD(id) {
		return refuse(whyImageArriving)
	}
	if m.fcfg().RecordDir != "" {
		if r, _ := m.records().Get(id); r != nil {
			return refuse(whyParked)
		}
	}
	// Pre-flight capability checks BEFORE touching an awake guest so a
	// refusal leaves the running machine untouched.
	wasAwake := g.Resting == nil
	hasBalloon := m.argsHaveBalloon(id)
	if m.encryptedRests() {
		if why := m.savesHeld(); why != "" {
			return refuse(why)
		}
		if _, ok := m.d.CH.(ch.Parker); !ok || m.d.Park.Sealer == nil || m.d.Park.Image == nil || m.restRecordDir() == "" {
			return refuse(HeldNoKey)
		}
		// Fast-fail unreadable/empty thin pool immediately, and when no
		// balloon drain will run check size and room before touching the guest.
		room := m.freezeRoom(ctx, id)
		if room <= 0 {
			return refuse(HeldNoRoom)
		}
		if !wasAwake || !hasBalloon || m.cfg.Park.Settle < 0 {
			need := m.memoryBytes(ctx, g)
			if atRate(need, m.fcfg().WriteRate) > maxFreezeSnapshot {
				return refuse(HeldTooLarge)
			}
			if need > uint64(room) {
				return refuse(HeldNoRoom)
			}
		}
	} else {
		if _, ok := m.d.CH.(ch.Parker); !ok || m.d.RestBySave == nil {
			return refuse(HeldNoKey)
		}
		if !m.d.RestBySave(ctx, id) {
			return refuse("screen_locked")
		}
	}

	sock := ch.APISocket(m.guestDir(id))
	if wasAwake {
		sess, serr := m.session(id)
		if serr != nil {
			return refuse(whyGuestUnreachable)
		}
		// Dropped caches leave the host before the snapshot's size is
		// checked and the guest pauses (DECISIONS I-2353, I-2587): it
		// shrinks freeze images and thaws 2-3x and avoids false too_large
		// refusals on cache-heavy guests.
		if m.writeBackForRest(ctx, commandID, g, sess, "freeze") {
			if m.Stopping(ctx) {
				return refuse(whyHostStopping)
			}
			if m.commandInFlight(id, commandID) {
				return refuse(whyCommandInFlight)
			}
		}
		if m.encryptedRests() {
			need := m.memoryBytes(ctx, g)
			if atRate(need, m.fcfg().WriteRate) > maxFreezeSnapshot {
				return refuse(HeldTooLarge)
			}
			if room := m.freezeRoom(ctx, id); room < 0 || need > uint64(room) {
				return refuse(HeldNoRoom)
			}
		}
		// Never arm a local timer wake for an explicit/swap freeze: the guest
		// must stay frozen until explicitly woken through the API billing gate.
		at := m.d.Now()
		mark := &state.Resting{Since: at, Reason: reason}
		if err := m.setResting(g, mark, reason); err != nil {
			return nil, errf(CodeInternal, "state write: %v", err)
		}
		if err := m.d.CH.Pause(ctx, sock); err != nil {
			if cerr := m.setResting(g, nil, "freeze_failed"); cerr != nil {
				m.log(g).Error("resting mark not cleared after failed pause in freeze", "event", "guest_resting", "err", cerr.Error())
			}
			return nil, errf(CodeInternal, "cloud-hypervisor vm.pause: %v", err)
		}
	} else {
		// Also cancel any previously armed idle timer wake so an explicitly
		// frozen paused machine cannot locally self-thaw past plan memory.
		m.restMu.Lock()
		if t := m.timerWakes[id]; t != nil {
			t.Stop()
			delete(m.timerWakes, id)
		}
		m.restMu.Unlock()
	}

	var frozen bool
	var whyNot string
	var stuck bool
	if m.encryptedRests() {
		frozen, whyNot, stuck = m.freezeRestWith(ctx, g, sock, true)
	} else {
		frozen = m.saveRest(ctx, g, sock)
		if !frozen {
			whyNot = HeldFailed
		}
	}
	if frozen {
		return &hostdv1.FreezeResult{Frozen: true, At: m.d.Now().Unix()}, nil
	}
	if stuck {
		return nil, errf(CodeInternal, "%v; it rests paused and the next wake finishes the save", errSnapshotted)
	}
	// Pre-snapshot failure: if the guest was awake before this command,
	// resume it with an uncancelled context so it stays intact and running
	// even if the caller's request context expired (DECISIONS I-2581).
	if wasAwake {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), m.fcfg().ResumeWait)
		rerr := m.resumeVM(rctx, g, sock)
		rcancel()
		if rerr != nil {
			m.log(g).Warn("could not resume guest after failed explicit freeze; guest stays paused", "event", "guest_resting", "err", rerr.Error())
		} else {
			if cerr := m.setResting(g, nil, "freeze_failed"); cerr != nil {
				m.log(g).Warn("resting mark not cleared after resuming guest", "event", "guest_resting", "err", cerr.Error())
			}
			m.pokeMonitor(id)
		}
	}
	if whyNot == "" {
		whyNot = HeldFailed
	}
	return refuse(whyNot)
}

// SweepOrphanRestSaves removes any frz-rst-* LV that has no matching
// record on disk and is not currently being frozen or thawed. Prevents
// Day-2 orphan volume accumulation on long-running hosts that never
// restart (DECISIONS I-2582).
func (m *Manager) SweepOrphanRestSaves(ctx context.Context) int {
	if !m.encryptedRests() || m.restRecordDir() == "" || m.d.Park.Image == nil || m.d.LVM == nil {
		return 0
	}
	ids, err := m.restRecords().List()
	if err != nil {
		return 0
	}
	have := make(map[string]bool, len(ids))
	for _, id := range ids {
		have[id] = true
	}
	vols, err := m.d.LVM.ListVolumes(ctx)
	if err != nil {
		return 0
	}
	removed := 0
	for _, v := range vols {
		id, ok := strings.CutPrefix(v, "frz-"+restImagePrefix)
		if !ok || have[id] {
			continue
		}
		// Acquire wakeLock(id) non-blockingly so we never race with an active
		// freeze, thaw, or stop discarding the same guest's rest save.
		l := m.wakeLock(id)
		if !l.TryLock() {
			continue
		}
		m.admitMu.Lock()
		busy := m.freezing[id] || m.thawing[id] > 0
		m.admitMu.Unlock()
		if !busy {
			if r, _ := m.restRecords().Get(id); r == nil {
				m.d.Log.Info("sweeping orphan rest save volume", "event", "guest_resting", "guest_id", id)
				m.discardRest(ctx, id)
				removed++
			}
		}
		l.Unlock()
	}
	return removed
}
