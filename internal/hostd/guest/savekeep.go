package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/state"
)

// A saved memory is removed when the machine woken from it has answered,
// or when its owner stops, restarts or destroys the machine, and for
// nothing else hostd meets on the way (DECISIONS I-2733). A command that
// failed, a hypervisor that ended and hostd's own stop say nothing of the
// save.
//
// Between "whole" (park.StateComplete) and gone a save is
//
//	read     in a hypervisor again, whose vCPUs never ran. Should that
//	         hypervisor end, the save still is the machine.
//	resumed  its vCPUs were let go. The save is the machine only while
//	         nothing was written to the disk since: old memory on a newer
//	         disk destroys the filesystem. DiskMark tells.
//
// On Linux the state is the record's; on a Mac it is the name of the
// save's directory, and a resumed save is never read again, since no such
// mark is to be had there.
const (
	saveRead    = "read"
	saveResumed = "resumed"
)

// saveDirs are the names of a Mac's save by its state.
var saveDirs = map[string]string{park.StateComplete: "rest", saveRead: "rest.read", saveResumed: "rest.resumed"}

func (m *Manager) saveDir(id, st string) string {
	return filepath.Join(m.guestDir(id), saveDirs[st])
}

// saveState is the state of a guest's save, "" for none.
func (m *Manager) saveState(id string) (string, error) {
	if m.encryptedRests() {
		if m.restRecordDir() == "" {
			return "", nil
		}
		r, err := m.restRecords().Get(id)
		if err != nil || r == nil {
			return "", err
		}
		return r.State, nil
	}
	for _, st := range []string{park.StateComplete, saveRead, saveResumed} {
		if _, err := os.Stat(filepath.Join(m.saveDir(id, st), "repose-vm.json")); err == nil {
			return st, nil
		}
	}
	return "", nil
}

// setSaveState moves a guest's save from one state to another.
func (m *Manager) setSaveState(id, from, to string) error {
	if !m.encryptedRests() {
		_ = os.RemoveAll(m.saveDir(id, to)) // an older one the move would trip over
		return os.Rename(m.saveDir(id, from), m.saveDir(id, to))
	}
	r, err := m.restRecords().Get(id)
	if err != nil {
		return err
	}
	if r == nil || r.State != from {
		return fmt.Errorf("the save is not %q", from)
	}
	r.State, r.DiskMark = to, ""
	if to == saveResumed && m.d.Park.DiskMark != nil {
		// Unread is empty, which matches nothing.
		r.DiskMark, _ = m.d.Park.DiskMark(m.d.LVM.DevPath(VolumeName(id)))
	}
	return m.restRecords().Put(r)
}

// errSnapshotted is a resume of a VM whose freeze was cut short after its
// snapshot began: it must not run again (I-652) before the freeze is done.
var errSnapshotted = errors.New("its memory is still being saved")

// lettingGo is called before a VM's vCPUs run: from here a save it was
// read from no longer fits the disk by itself. An error keeps them
// stopped.
func (m *Manager) lettingGo(id string) error {
	st, err := m.saveState(id)
	switch {
	case err != nil:
		return fmt.Errorf("rest record: %w", err)
	case st == restSnapshotting:
		return errSnapshotted
	case st == saveRead:
		return m.setSaveState(id, saveRead, saveResumed)
	}
	return nil
}

// awaitAnswer notes a guest whose save goes once it answers.
func (m *Manager) awaitAnswer(id string) {
	m.restMu.Lock()
	defer m.restMu.Unlock()
	if m.awaited == nil {
		m.awaited = map[string]bool{}
	}
	m.awaited[id] = true
}

// guestAnswered removes the save a guest was woken from: the guest has
// answered. Under its wake lock.
func (m *Manager) guestAnswered(id string) {
	m.restMu.Lock()
	waits := m.awaited[id]
	delete(m.awaited, id)
	m.restMu.Unlock()
	if waits {
		m.dropWokenSave(id)
	}
}

// guestAnsweredNow is guestAnswered for the sampler, which waits for no
// wake: a guest that is being woken is that wake's to settle.
func (m *Manager) guestAnsweredNow(id string) {
	m.restMu.Lock()
	waits := m.awaited[id]
	m.restMu.Unlock()
	if l := m.wakeLock(id); waits && l.TryLock() {
		defer l.Unlock()
		m.guestAnswered(id)
	}
}

// dropWokenSave removes a save that is not whole: one its machine was
// read from, or one a freeze did not finish. A whole one is a frozen
// machine's, and is dropRestSave's.
func (m *Manager) dropWokenSave(id string) {
	st, err := m.saveState(id)
	if err != nil || st == "" || st == park.StateComplete {
		return
	}
	if !m.encryptedRests() {
		removing := filepath.Join(m.guestDir(id), fmt.Sprintf("rest.removing-%d", m.d.Now().UnixNano()))
		if err := os.Rename(m.saveDir(id, st), removing); err != nil {
			_ = os.RemoveAll(m.saveDir(id, st))
			return
		}
		m.startAsyncRemoveDir(id, removing)
		return
	}
	// The record goes first, so a hostd that dies now leaves a volume
	// nobody claims, which the next start removes (I-2353).
	if err := m.restRecords().Delete(id); err != nil {
		m.d.Log.Warn("rest save record not removed", "event", "guest_resting", "guest_id", id, "err", err.Error())
		return
	}
	m.startAsyncDiscardRest(id)
}

// undoWake puts a guest whose hypervisor ended before the guest answered
// back to frozen, when its save still is the machine. It reports whether
// it did; otherwise the save is worth nothing any more. Under the guest's
// wake lock.
func (m *Manager) undoWake(ctx context.Context, g *state.Guest) bool {
	id := g.GuestID
	st, err := m.saveState(id)
	if err != nil || (st != saveRead && st != saveResumed) {
		return false
	}
	if a, aerr := m.d.Systemd.IsActive(ctx, GuestUnit(id)); aerr != nil || a {
		return false
	}
	if st == saveResumed && !m.diskUntouched(id) {
		m.log(g).Error("the hypervisor ended before the guest answered, and the guest had written to its disk; its saved memory no longer fits", "event", "guest_resting")
		return false
	}
	m.waitDiscardRest(ctx, id) // the save's volume may still be closing
	if m.encryptedRests() && m.d.Park.Image != nil {
		// A hostd killed between saveRead and its background close leaves the
		// dm-crypt volume open; close it now so its key leaves the kernel.
		_ = m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id))
	}
	if err := m.setSaveState(id, st, park.StateComplete); err != nil {
		m.log(g).Error("frozen guest's save not taken back", "event", "guest_resting", "err", err.Error())
		return false
	}
	m.restMu.Lock()
	delete(m.awaited, id)
	m.restMu.Unlock()
	if m.encryptedRests() {
		m.teardownHypervisor(ctx, g, false)
	} else {
		// repose-vm registers its frame peer on the Mac switch before
		// restoring; detach it so incoming connections still trigger OnWake.
		m.detachNet(g)
	}
	if g.Resting == nil {
		if err := m.setResting(g, &state.Resting{Since: m.d.Now(), Reason: "wake_undone"}, "wake_undone"); err != nil {
			m.log(g).Error("frozen guest's mark not written", "event", "guest_resting", "err", err.Error())
		}
	} else {
		m.emitRestTier(g, TierFrozen, "wake_undone")
	}
	m.log(g).Warn("the hypervisor ended before the guest answered; the guest is frozen again, its memory kept", "event", "guest_resting", "save_was", st)
	return true
}

// diskUntouched reports whether nothing was written to a guest's volume
// since its vCPUs were let go.
func (m *Manager) diskUntouched(id string) bool {
	if !m.encryptedRests() || m.d.Park.DiskMark == nil {
		return false
	}
	r, err := m.restRecords().Get(id)
	if err != nil || r == nil || r.DiskMark == "" {
		return false
	}
	now, err := m.d.Park.DiskMark(m.d.LVM.DevPath(VolumeName(id)))
	return err == nil && now == r.DiskMark
}

// settleWoken is a hostd start's look at a save whose machine was coming
// back when the last hostd ended. It reports whether the save stays and
// whether settling could not complete because unit state was unreadable
// (unsettled). Under the guest's wake lock.
func (m *Manager) settleWoken(ctx context.Context, g *state.Guest) (keep, unsettled bool) {
	id := g.GuestID
	active, err := m.d.Systemd.IsActive(ctx, GuestUnit(id))
	switch {
	case err != nil:
		return true, true // no answer is no reason; caller must not reconcile it down
	case active:
		if m.encryptedRests() && m.d.Park.Image != nil {
			// A hostd killed between saveRead and its background close leaves
			// the dm-crypt mapping open; close it so its key leaves the kernel.
			_ = m.d.Park.Image.Close(ctx, restImageName(id), m.restDir(id))
		}
		// It rests paused or runs, as reconcileResting finds it.
		m.awaitAnswer(id)
		m.rebindDue.Store(id, true)
		return true, false
	}
	return m.undoWake(ctx, g), false
}

// tellUnwoken names to the owner a frozen machine that did not wake.
// Its save is kept, and each wake tries again.
func (m *Manager) tellUnwoken(id, detail string) {
	m.d.Log.Warn("host warning", "event", "host_warning", "kind", "guest_wake_failed")
	m.emitEvent(&hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "guest_wake_failed", GuestId: id, Detail: detail}})
}
