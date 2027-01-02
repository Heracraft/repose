package guest

import (
	"context"
	"errors"
	"os"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

func (m *Manager) stopCmd(ctx context.Context, c *hostdv1.StopGuest) (*hostdv1.StopResult, *Error) {
	g, gerr := m.getGuest(c.GuestId)
	if gerr != nil {
		return nil, gerr
	}
	res := &hostdv1.StopResult{}
	switch g.State {
	case StateStopped:
		// A stop of a guest a host restart interrupted says its owner
		// wants it down: the mark goes, so nothing starts it (I-645).
		if g.Interrupted != nil {
			g.Interrupted = nil
			if err := m.d.State.PutGuest(g); err != nil {
				return nil, errf(CodeInternal, "state write: %v", err)
			}
			m.writeGuestJSON(g)
			m.refreshGuestGauge()
		}
		return res, nil
	case StateRunning, StateStarting, StateError, StateStopping:
	default:
		return nil, errf(CodeInvalidArgument, "guest is %s; stop needs running", g.State)
	}
	if !c.SnapshotFirst || g.State != StateRunning {
		cut, err := m.stopGuest(ctx, g, c.TimeoutS, c.DiscardRestSave)
		if err != nil {
			return nil, err
		}
		res.PowerCut = cut
		return res, nil
	}
	// The snapshot is fixed once taken, so the guest shuts down while it
	// uploads: the stop waits for the longer of the two, not their sum,
	// and the guest's hours end at the freeze instead of after the upload
	// (DECISIONS I-404). A freeze that fails stops nothing, as before.
	if _, _, err := m.snapshotTargets(c.UseRemoteStore); err != nil {
		return nil, err
	}
	start := m.d.Now()
	t, err := m.takeSnapshot(ctx, g, "stop")
	if err != nil {
		return nil, err
	}
	type upload struct {
		sr  *hostdv1.SnapshotResult
		err *Error
	}
	gSnap := *g
	up := make(chan upload, 1)
	go func() {
		sr, err := m.uploadSnapshot(ctx, &gSnap, t, c.PrevBlobPath, c.UseRemoteStore)
		up <- upload{sr, err}
	}()
	cut, stopErr := m.stopGuest(ctx, g, c.TimeoutS, c.DiscardRestSave)
	down := m.d.Now().Sub(start)
	res.PowerCut = cut
	u := <-up
	// What the stop waited for: the shutdown and the snapshot overlap, so
	// the later of down_ms and the snapshot is total_ms (I-404); "guest
	// stopped" and snapshot_done break each one down (DECISIONS I-571).
	m.log(g).Info("stop timings", "event", "guest_stop", "down_ms", down.Milliseconds(),
		"total_ms", m.d.Now().Sub(start).Milliseconds(), "snapshot_ok", u.err == nil)
	if u.err != nil && stopErr == nil {
		// The guest is down now: snapshot the stopped volume instead, the
		// path a stop takes when guestd cannot freeze (I-158).
		m.log(g).Warn("snapshot during stop failed; snapshotting the stopped volume", "event", "snapshot_fail", "code", u.err.Code)
		u.sr, u.err = m.snapshotGuest(ctx, g, "stop", c.PrevBlobPath, c.UseRemoteStore)
	}
	if stopErr != nil {
		return nil, stopErr
	}
	if u.err != nil {
		// The guest is down and its volume intact; only the snapshot is
		// missing (a full store: the Mac appliance's root, 2026-11-25).
		// The stop is what the user asked for and it happened, so it is
		// ok, and the reason there is no snapshot goes back with it
		// (DECISIONS I-1636), as a stop whose snapshot phase fails after
		// the guest is down already ends stopped (I-158).
		m.log(g).Warn("guest stopped without its snapshot", "event", "snapshot_fail", "code", u.err.Code)
		res.SnapshotError = u.err.Code + ": " + u.err.Message
		return res, nil
	}
	res.SnapshotId, res.BlobPath, res.Bytes, res.Sha256, res.BaseVersion = u.sr.SnapshotId, u.sr.BlobPath, u.sr.Bytes, u.sr.Sha256, u.sr.BaseVersion
	res.Format, res.UploadedBytes, res.LogicalBytes, res.Packs = u.sr.Format, u.sr.UploadedBytes, u.sr.LogicalBytes, u.sr.Packs
	return res, nil
}

// StopGuestdWait is how long a stop waits for a guestd that is away, one
// that restarts for an update most often, before it asks another way.
// ButtonWait is how long the guest has to shut down after its power button
// was pressed (DECISIONS I-2717).
const (
	StopGuestdWait = 5 * time.Second
	ButtonWait     = 30 * time.Second
)

// errNotAsked stands in for the wait that is skipped when no shutdown
// request reached guestd (I-950).
var errNotAsked = errors.New("no shutdown request was delivered")

// askGuestd asks guestd to shut the guest down and reports whether it took
// the request. A guestd that is away, or goes away with the request, has
// StopGuestdWait to come back. The guest's monitor must still run: it is
// what dials guestd again.
func (m *Manager) askGuestd(ctx context.Context, g *state.Guest, timeoutS uint32) bool {
	if m.monitorOf(g.GuestID) == nil {
		return false // nobody dials
	}
	end := time.Now().Add(m.cfg.StopGuestdWait)
	var gone vsockclient.Session
	for {
		sess, err := m.awaitSession(ctx, g.GuestID, time.Until(end), gone)
		if err != nil {
			return false
		}
		serr := sess.Shutdown(ctx, timeoutS)
		if serr == nil {
			return true
		}
		m.log(g).Warn("guestd shutdown request failed", "event", "guest_stop", "err", serr.Error())
		gone = sess
	}
}

// pressPower presses the guest's power button and waits for the guest to
// shut itself down. A paused guest cannot hear it.
func (m *Manager) pressPower(ctx context.Context, g *state.Guest) bool {
	sock := ch.APISocket(m.guestDir(g.GuestID))
	if info, err := m.d.CH.Info(ctx, sock); err != nil || ch.VMState(info) != ch.StateRunning {
		return false
	}
	if err := m.d.CH.PowerButton(ctx, sock); err != nil {
		m.log(g).Warn("power button not pressed", "event", "guest_stop", "err", err.Error())
		return false
	}
	wctx, cancel := context.WithTimeout(ctx, m.cfg.ButtonWait)
	defer cancel()
	return m.d.Systemd.WaitInactive(wctx, GuestUnit(g.GuestID)) == nil
}

// stopGuest shuts a guest down: guestd's Shutdown, else its power button,
// and only when neither brings it down the power is cut, by the hypervisor
// and then with SIGKILL. It reports that cut: what the guest had not yet
// written to its disk is lost then. The volume, root and address remain.
func (m *Manager) stopGuest(ctx context.Context, g *state.Guest, timeoutS uint32, discardRestSave bool) (cut bool, err *Error) {
	if timeoutS == 0 {
		timeoutS = m.cfg.StopTimeoutS
	}
	// When StopGuest asks to discard a frozen save (e.g. 14-day frozen
	// retention expiry, DECISIONS I-2582), acquire wakeLock(id) so we never
	// race with an in-flight freeze/thaw/sweep, and drop the rest save
	// without thawing: the disk was already synced at pause and snapshotted above.
	discarded := false
	if discardRestSave {
		l := m.wakeLock(g.GuestID)
		l.Lock()
		cur, gerr := m.getGuest(g.GuestID)
		if gerr == nil && m.restSaved(cur) {
			m.dropRestSaveWith(ctx, cur, "stop")
			g.Resting = nil
			discarded = true
		}
		l.Unlock()
	}
	if !discarded {
		if err := m.wakeIfResting(ctx, g, WakeReasonCommand); err != nil {
			m.log(g).Warn("guest not woken before the stop", "event", "guest_resting", "code", err.Code)
			if cur, gerr := m.getGuest(g.GuestID); gerr == nil && cur.State == StateStopped {
				// A frozen machine whose save could not be read back was
				// stopped by the wake (ReasonRestSaveLost): the stop is done.
				*g = *cur
				return false, nil
			}
			if m.restSaved(g) {
				// Frozen, and the thaw failed: the stop goes on without its
				// memory, as a stop of a machine that does not answer does.
				l := m.wakeLock(g.GuestID)
				l.Lock()
				m.dropRestSaveWith(ctx, g, "stop")
				l.Unlock()
			}
		}
	}
	if err := m.setState(g, StateStopping, ""); err != nil {
		return cut, errf(CodeInternal, "%v", err)
	}
	m.log(g).Info("stopping guest", "event", "guest_stop", "timeout_s", timeoutS)
	start := m.d.Now()
	escalated := "none" // or "button", "hypervisor", "kill": how the guest went down
	unit := GuestUnit(g.GuestID)
	// The monitor must not mistake this for an unexpected exit. Console
	// capture stays until the hypervisor is gone: ending it while the guest
	// prints its shutdown killed Cloud Hypervisor's serial thread, stalled
	// the guest's console and with it PID 1, and every such stop waited out
	// the whole timeout (DECISIONS I-186).
	var stopConsole func()
	// asked is whether guestd took a shutdown request. Waiting the whole
	// timeout for a graceful power-off nobody was asked for is 60
	// seconds of nothing (I-950).
	asked := false
	if active, _ := m.d.Systemd.IsActive(ctx, unit); active {
		asked = m.askGuestd(ctx, g, timeoutS)
	}
	if mon := m.removeMonitor(g.GuestID); mon != nil {
		stopConsole = mon.stopKeepConsole()
	}
	defer func() {
		if stopConsole != nil {
			stopConsole()
		}
	}()
	if active, _ := m.d.Systemd.IsActive(ctx, unit); active {
		err := errNotAsked
		if asked {
			wctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
			err = m.d.Systemd.WaitInactive(wctx, unit)
			cancel()
		}
		if err != nil {
			// Also when guestd took the request: one that was replaced a
			// moment later never passed it on.
			m.log(g).Info("pressing the guest's power button", "event", "guest_stop", "asked", asked)
			escalated = "button"
			if m.pressPower(ctx, g) {
				err = nil
			}
		}
		if err != nil && ctx.Err() != nil {
			return false, interrupted("stop")
		}
		if err != nil {
			cut = true
			m.log(g).Warn("guest did not shut down; cutting its power", "event", "guest_stop")
			escalated = "hypervisor"
			m.dropArriving(ctx, g)
			_ = m.d.CH.Shutdown(ctx, ch.APISocket(m.guestDir(g.GuestID))) // the next step kills the unit if this did nothing
			wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err = m.d.Systemd.WaitInactive(wctx, unit)
			cancel()
			if err != nil {
				escalated = "kill"
				m.log(g).Warn("killing hypervisor", "event", "guest_stop")
				if err := m.d.Systemd.Kill(ctx, unit); err != nil {
					if ctx.Err() != nil {
						// hostd itself is going down (a restart, an
						// update): the kill never ran. Not a failure of
						// the stop; the api resends it to the next hostd
						// (review-cli R2).
						return cut, interrupted("stop")
					}
					return cut, errf(CodeInternal, "systemctl kill: %v", err)
				}
			}
		}
	}
	if stopConsole != nil {
		stopConsole()
		stopConsole = nil
	}
	powerOff := m.d.Now().Sub(start)
	m.teardown(ctx, g)
	if err := m.setState(g, StateStopped, ""); err != nil {
		return cut, errf(CodeInternal, "%v", err)
	}
	m.log(g).Info("guest stopped", "event", "guest_stop", "power_off_ms", powerOff.Milliseconds(),
		"duration_ms", m.d.Now().Sub(start).Milliseconds(), "escalated", escalated)
	return cut, nil
}

func (m *Manager) destroy(ctx context.Context, c *hostdv1.DestroyGuest) *Error {
	g, gerr := m.getGuest(c.GuestId)
	if gerr != nil {
		return gerr
	}
	// A frozen machine is not thawed only to be destroyed: its save goes
	// first, and the stop below finds no hypervisor (DECISIONS I-1818).
	m.dropRestSave(ctx, g)
	if g.State == StateRunning || g.State == StateStarting || g.State == StateStopping {
		if _, err := m.stopGuest(ctx, g, 0, false); err != nil {
			return err
		}
	}
	if err := m.setState(g, StateDestroying, ""); err != nil {
		return errf(CodeInternal, "%v", err)
	}
	m.log(g).Info("destroying guest", "event", "guest_destroy", "keep_volume", c.KeepVolume)
	// The guest's last bytes were metered by the stop's final reading of
	// its tap and egress counter (finalSample, DECISIONS I-448, I-1063);
	// the counter is not read again, since nothing has run since.
	if err := m.d.Net.DelCounter(ctx, g.GuestID); err != nil {
		return errf(CodeInternal, "nft delete counter: %v", err)
	}
	if !c.KeepVolume {
		if err := m.d.LVM.RemoveVolume(ctx, VolumeName(g.GuestID)); err != nil {
			return lvmErr("lvremove", err)
		}
	}
	// A host without the Nix machinery has no GC roots to remove.
	if m.NixOn() {
		if err := m.d.Roots.Remove(g.GuestID); err != nil {
			return errf(CodeInternal, "gcroot: %v", err)
		}
		if err := m.d.Roots.Remove(goodRoot(g.GuestID)); err != nil {
			return errf(CodeInternal, "gcroot: %v", err)
		}
		// The project's revision roots go with the guest (host-conventions.md:
		// "removed on destroy"; DECISIONS I-115). A restore of a destroyed
		// project rebuilds its closure instead of expecting it in the store.
		if _, err := m.d.Roots.PruneRevisions(g.ProjectID, 0); err != nil {
			return errf(CodeInternal, "gcroot revisions: %v", err)
		}
	}
	// The tap went with the guest's stop; the address is free for the
	// next guest, so its neighbour entry goes too (DECISIONS I-1530).
	m.flushNeigh(ctx, g)
	if err := m.d.State.ReleaseIndex(g.GuestID); err != nil {
		return errf(CodeInternal, "release address: %v", err)
	}
	m.waitDiscardRest(ctx, g.GuestID) // the teardown may still be unmounting a save in it
	if err := os.RemoveAll(m.guestDir(g.GuestID)); err != nil {
		return errf(CodeInternal, "remove guest dir: %v", err)
	}
	m.forgetSecrets(g.GuestID)
	if m.d.Chunked != nil {
		if err := m.d.Chunked.DeleteIndex(g.ProjectID); err != nil {
			m.log(g).Warn("removing snapshot index cache", "event", "guest_destroy", "err", err.Error())
		}
	}
	if m.d.RemoteChunked != nil && m.d.RemoteChunked != m.d.Chunked {
		if err := m.d.RemoteChunked.DeleteIndex(g.ProjectID); err != nil {
			m.log(g).Warn("removing remote snapshot index cache", "event", "guest_destroy", "err", err.Error())
		}
	}
	m.curMu.Lock()
	delete(m.last, g.GuestID)
	m.curMu.Unlock()
	g.State = StateDestroyed
	m.emitEvent(&hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: g.GuestID, State: StateDestroyed}})
	m.log(g).Info("guest destroyed", "event", "guest_state", "state", StateDestroyed)
	if err := m.d.State.DeleteGuest(g.GuestID); err != nil {
		return errf(CodeInternal, "state delete: %v", err)
	}
	m.mu.Lock()
	delete(m.boots, g.GuestID)
	m.mu.Unlock()
	m.forgetBurst(g.GuestID)
	m.refreshGuestGauge()
	m.noteGone(g.ProjectID)
	if f := m.d.OnDestroyed; f != nil {
		go f()
	} else if p := m.onDestroyed.Load(); p != nil {
		go (*p)()
	}
	return nil
}

func (m *Manager) resize(ctx context.Context, c *hostdv1.ResizeVolume) *Error {
	g, gerr := m.getGuest(c.GuestId)
	if gerr != nil {
		return gerr
	}
	if c.NewBytes < g.VolumeBytes {
		return errf(CodeInvalidArgument, "volumes only grow")
	}
	if c.NewBytes > m.cfg.MaxVolumeBytes {
		return errf(CodeInvalidArgument, "volume_bytes %d above the %d maximum", c.NewBytes, m.cfg.MaxVolumeBytes)
	}
	if limit := m.ownedDiskMax(ctx); limit > 0 && c.NewBytes > g.VolumeBytes && c.NewBytes > limit {
		// One machine's disk on an owned host is at most the disk
		// guard's share of the pool (I-1992): a 1T disk on a 95 GiB pool
		// was accepted and its machine filled the pool (ENG-395). The
		// api refuses the same figure first; this is the host's own word.
		return errf(CodeInsufficientCapacity, "thin pool holds a disk of at most %d bytes on this host; %d asked", limit, c.NewBytes)
	}
	if m.d.FileVolumes && c.NewBytes > g.VolumeBytes && g.State != StateStopped {
		// VZ cannot resize an attached disk. Growing the file and
		// failing the hypervisor's resize left hostd's size and the api's
		// apart, and every later snapshot unrestorable (DECISIONS I-1666):
		// a grow is refused before anything changes, and done at stop.
		return errf(CodeInvalidArgument, "a machine on this host gets a bigger disk while it is stopped: stop it, resize, and start it again")
	}
	if c.NewBytes > g.VolumeBytes {
		if err := m.poolRoom(); err != nil {
			return err
		}
		if err := m.d.LVM.ExtendVolume(ctx, VolumeName(g.GuestID), c.NewBytes); err != nil {
			return lvmErr("lvextend", err)
		}
		g.VolumeBytes = c.NewBytes
		if err := m.d.State.PutGuest(g); err != nil {
			return errf(CodeInternal, "state write: %v", err)
		}
		m.writeGuestJSON(g)
	}
	if g.State == StateRunning {
		// The hypervisor read the volume's size when the guest started;
		// tell it about the new one before asking the guest to grow.
		if err := m.d.CH.ResizeDisk(ctx, ch.APISocket(m.guestDir(g.GuestID)), volumeDiskID(g), c.NewBytes); err != nil {
			return errf(CodeInternal, "cloud-hypervisor resize-disk: %v", err)
		}
		sess, err := m.sessionAwake(ctx, g)
		if err != nil {
			return err
		}
		if _, err := sess.GrowFs(ctx); err != nil {
			return errf(CodeInternal, "guestd GrowFs: %v", err)
		}
	}
	m.log(g).Info("volume resized", "event", "guest_resize", "volume_bytes", c.NewBytes)
	return nil
}

func (m *Manager) drain(context.Context) *Error {
	if err := m.d.State.SetDraining(true); err != nil {
		return errf(CodeInternal, "state write: %v", err)
	}
	m.d.Log.Info("host draining", "event", "host_drain")
	return nil
}

// Undrain clears the drain flag (operator subcommand).
func (m *Manager) Undrain() error {
	return m.d.State.SetDraining(false)
}
