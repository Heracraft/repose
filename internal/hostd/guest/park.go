package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/virtiofs"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// Guest park (DECISIONS I-652, I-653). When the host is about to restart,
// each running guest is paused and Cloud Hypervisor writes its memory and
// device state to an encrypted volume of its own; the hypervisor then
// exits with the guest still paused, so the guest's disk holds exactly
// what its memory expects. At hostd's next start, before the stream
// connects and before reconcile settles anything, each complete image is
// restored and resumed: processes, tmux and agents carry on where they
// were, and only connections that were open notice. Anything that does not
// restore falls through to reconcile as before (L6 starts it cold).
//
// The guest's bbolt state stays `running` across a park: there is no
// `parked` state (the enum in docs/interfaces/README.md is fixed), and a
// parked guest is a running guest whose hypervisor is between hosts.

// ParkConfig turns the park on and tunes it. The zero value is off.
type ParkConfig struct {
	Enabled bool
	// RecordDir holds one record per parked guest (root only):
	// /var/lib/repose/hostd/freeze on a host. Empty turns the park off
	// and leaves any image alone.
	RecordDir string
	// Deadline bounds a ParkAll: it is how much guest memory a host
	// restart can save, WriteRate times this, less the sync and the
	// settle. Guests that do not fit are left to the shutdown and lose
	// everything they were running, which is counted and alerted
	// (I-796). Default 240 s, which at host-01's measured 400 MB/s is
	// 96 GB, more than any memory its 64 GiB can place; the cost of
	// raising it is shutdown time, bounded by StopGrace below.
	Deadline time.Duration
	// StopGrace is how long past Deadline a ParkAll may still be
	// finishing snapshots it started, before it gives up waiting and
	// reports. It is the hard wall: a snapshot cannot be interrupted, so
	// without it a park waits snapshotTimeout per snapshot and
	// systemd's TimeoutStopSec cuts the ExecStop instead -- which kills
	// hostd before it counts or records anything, the one failure that
	// makes the whole count silent. Default 120 s; no flag, because
	// park.nix derives repose-guest-park.service's TimeoutStopSec
	// from the deadline and a 150 s margin, which this has to stay
	// inside.
	StopGrace time.Duration
	// Concurrency is how many snapshots write at once. Default 4: a
	// snapshot of a compressed image (I-685) spends its time in one core
	// compressing rather than waiting on the disk, so four at once finish
	// sooner than two (host-stg-01: four loaded guests parked in 38.8 s
	// against 45.3 s). Each guest is paused a little longer, and every one
	// of them is parked sooner, which is what its gap is made of.
	Concurrency int
	// RestoreConcurrency is how many images are read back at once.
	// Default 4, and never fewer than Concurrency: a restore decompresses
	// in one core per image, so a host whose disk made it lower the
	// park's concurrency still reads four back at once.
	RestoreConcurrency int
	// Settle is how long a ParkAll waits after asking the guests to drop
	// their caches, for free page reporting to hand the pages back so
	// they are not written (only with FreePageReporting). Default 5 s;
	// negative means none.
	Settle time.Duration
	// MaxAge is the oldest image a start restores; an older one is
	// discarded and the guest starts cold. Default 6 h, I-645's window.
	MaxAge time.Duration
	// UnwrapTimeout bounds how long a restore waits for the image key
	// (Key Vault) before the guest starts cold instead. Default 90 s.
	UnwrapTimeout time.Duration
	// RestoreTimeout bounds the hypervisor's restore (reading the image)
	// and guestd's first answer after the resume. Default 180 s;
	// `--park-restore-timeout` (repose.host.park.restoreTimeout)
	// raises it on a host whose images are larger or whose disk is
	// slower than that.
	//
	// A UnparkAll starts no restore later than UnwrapTimeout plus the
	// longer of this and what its own images take to read at WriteRate
	// after it began; the images left are discarded and those guests
	// start cold, so a slow restore never holds Hello back for long. The
	// read has to be budgeted from the same arithmetic as the write, or
	// a park spends the shutdown writing images the next boot throws
	// away and the guest cold-boots anyway, after a longer restart
	// instead of a shorter one (I-796).
	RestoreTimeout time.Duration
	// WriteRate is the rate in bytes per second a ParkAll assumes its
	// snapshots write guest memory at, until one of its own has finished
	// and shown the real one. It is measured on the disk the guest thin
	// pool is on, where the images are written: host-01's is 450 MB/s
	// (`dd oflag=direct` on a scratch thin volume, 2026-10-18) and it is
	// configured at 400; host-stg-01's is 125.
	//
	// The default of 100 MB/s is a floor for a host nobody has measured,
	// not a safe guess: understating the rate is what *skips* guests,
	// and a skipped guest loses everything it was running. Overstating
	// it risks a park that outlasts its deadline, which StopGrace
	// bounds and the counter reports. `--park-write-rate`
	// (repose.host.park.writeRateMBs) is how a host says its own
	// (I-796).
	WriteRate uint64
	// ResumeWait bounds how long a guest left paused by a park that did
	// not finish (a failed snapshot, or hostd restarted mid-park) is
	// retried until it runs again. Default 2 min.
	ResumeWait time.Duration
	// RestRecordDir holds one record per guest resting frozen, its save
	// on an encrypted volume (restfreeze.go, DECISIONS I-1818):
	// /var/lib/repose/hostd/rest on a host. Empty freezes nothing.
	RestRecordDir string
}

func (c ParkConfig) withDefaults() ParkConfig {
	if c.Deadline == 0 {
		c.Deadline = 240 * time.Second
	}
	if c.StopGrace == 0 {
		c.StopGrace = 120 * time.Second
	}
	if c.Concurrency == 0 {
		c.Concurrency = 4
	}
	if c.RestoreConcurrency == 0 {
		c.RestoreConcurrency = 4
	}
	if c.RestoreConcurrency < c.Concurrency {
		c.RestoreConcurrency = c.Concurrency
	}
	if c.Settle == 0 {
		c.Settle = 5 * time.Second
	}
	if c.Settle < 0 {
		c.Settle = 0
	}
	if c.MaxAge == 0 {
		c.MaxAge = 6 * time.Hour
	}
	if c.UnwrapTimeout == 0 {
		c.UnwrapTimeout = 90 * time.Second
	}
	if c.RestoreTimeout == 0 {
		c.RestoreTimeout = 180 * time.Second
	}
	if c.WriteRate == 0 {
		c.WriteRate = 100_000_000
	}
	if c.ResumeWait == 0 {
		c.ResumeWait = 2 * time.Minute
	}
	return c
}

// ParkImage is the image volume (park.Image on a host).
type ParkImage interface {
	Create(ctx context.Context, guestID string, size uint64, key []byte, dir string, uid, gid int) error
	Open(ctx context.Context, guestID string, key []byte, dir, fs string) error
	// FS names the filesystem Create makes, which the record keeps so a
	// restore mounts what is there (I-685).
	FS() string
	Close(ctx context.Context, guestID, dir string) error
	Remove(ctx context.Context, guestID, dir string) error
}

// ParkDeps are the park's host facilities.
type ParkDeps struct {
	Sealer park.Sealer
	// Own is a server of the account's own, which may save, wait for its
	// owner's word or not be able to (DECISIONS I-2722); nil elsewhere. It
	// thaws and restores what it saved whatever Own says now.
	Own   *OwnFreeze
	Image ParkImage
	// Fingerprint hashes the start of a guest volume (park.Fingerprint).
	Fingerprint func(dev string) (string, error)
	// DiskMark counts the writes to a guest volume (park.DiskMark); nil,
	// on a Mac, when they are not to be known.
	DiskMark func(dev string) (string, error)
	// BootID returns the host's boot id; nil reads the kernel's.
	BootID func() string
	// ImageBytes returns what an image directory holds on disk; nil
	// walks it.
	ImageBytes func(dir string) uint64
	// CanRestore reports whether parked guests can be restored now. False
	// holds them, records, images and state untouched, until
	// RestoreHeld finds it true: a Mac restores a save file only in the
	// user's unlocked session (DECISIONS I-1662, I-1666). Nil is always.
	CanRestore func(ctx context.Context) bool
	// SaveFailed is told of a save that was not written and of one that
	// did not come up again, before CanRestore is asked whether it may be
	// good all the same: a Mac that found both work with the screen locked
	// takes that back (DECISIONS I-2700). Nil elsewhere.
	SaveFailed func(ctx context.Context)
	// CanPark reports whether a running guest can be parked, with a fixed
	// reason when not: a Mac VM started with nobody logged in cannot
	// (I-1664). Nil is always.
	CanPark func(ctx context.Context, id string) (bool, string)
	// ImageEstimate is what a guest's park image will take, when the host
	// can tell better than the class's memory: on a Mac VZ writes the
	// memory the guest touched, about its VM's footprint, not its
	// configured size (three 12 GiB machines were refused a park on 47 GB
	// free, d2-lab 2026-11-26). ok false falls back to the class.
	ImageEstimate func(ctx context.Context, id string) (bytes uint64, ok bool)
	// GuestTouched says a park image is the guest's touched memory, so
	// the park asks each answering guest for MemTotal less MemFree and
	// counts that before ImageEstimate: VZ saves every page the guest has
	// written, and after a restore the VM's footprint is its whole
	// configured memory while its next save is the size of the last (lab
	// Mac, 2026-11-27: footprint 9414 MB for an 8 GiB machine, images
	// 1248, 1250 and 1252 MB; ENG-263, DECISIONS I-1680). False on Linux.
	GuestTouched bool
}

// ParkResult is one guest's outcome, for the operator and the log.
type ParkResult struct {
	GuestID string `json:"guest_id"`
	// Project is the guest's project slug, the name its user knows it by
	// (the control socket's caller prints it); empty from a hostd before
	// I-1682.
	Project string `json:"project,omitempty"`
	OK      bool   `json:"ok"`
	// Outcome is a fixed word: parked, unparked, skipped, failed, discarded.
	Outcome string `json:"outcome"`
	// Reason is a fixed phrase, never tenant text.
	Reason     string `json:"reason,omitempty"`
	Ms         int64  `json:"ms"`
	ImageBytes uint64 `json:"image_bytes,omitempty"`
}

// SkipNotRunning is a park result's reason for a guest that was not
// running.
const SkipNotRunning = "guest is not running"

// SkipParked is a park result's reason for a guest parked already.
const SkipParked = "guest already parked"

// Park result reasons the api reads (ops.notParkedSentence) to say what a
// machine that was not saved has lost (ENG-396, DECISIONS I-2006). Fixed
// phrases, never tenant text.
const (
	// ReasonParkVMEnded: the VM ended under the save (VZ's "The virtual
	// machine stopped unexpectedly"); its memory is lost, and the machine
	// boots again where the host does that (RestartOnExit).
	ReasonParkVMEnded = "snapshot failed; the VM ended"
	// ReasonParkStillPaused: the save failed and the VM did not resume;
	// it is paused, its memory still in it, and the next start of hostd
	// (or `hostd unpark`) resumes it.
	ReasonParkStillPaused = "snapshot failed; guest still paused"
	// ReasonParkUnfinished: a record of an earlier park of this machine
	// is still there while its VM runs, so no image of it is whole. It is
	// not saved, and is never counted as parked.
	ReasonParkUnfinished = "an earlier park of this machine did not finish"
)

// SkipLocked is a park result's reason on a Mac whose screen is locked: a
// save there fails and can end the VM, so nothing is saved until the user
// unlocks it (lab Mac, 2026-11-27; DECISIONS I-1682).
const SkipLocked = "this Mac's screen is locked"

// SkipArriving is a park result's reason for a guest that reads a base image
// still on its way to the host (DECISIONS I-2678): a hypervisor with a read
// that waits cannot be paused. It starts fresh after a restart.
const SkipArriving = "Ubuntu is still downloading to this host"

// ReasonHeldForUnlock is an unpark result's reason (outcome "held") for a
// guest whose restore the Mac refused because its session could not
// restore a save file at that moment; it is restored at the unlock.
const ReasonHeldForUnlock = "waits for the Mac's session to be unlocked"

// Fixed park reasons, the record's Reason.
const (
	ParkShutdown       = "shutdown"
	ParkOperator       = "operator"
	ParkScheduledEvent = "scheduled_event"
)

// imageMount is where a guest's image volume is mounted: inside the guest
// directory, so the hypervisor's sandbox (which shows it only that
// directory, I-51) sees it. A mount made there after the unit started
// reaches the unit through mount propagation; the experiments checked it
// with the unit's own sandbox properties.
// The leaf keeps its pre-I-1002 name for the same reason as the record
// directory: an image written before the rename is mounted back after it.
func (m *Manager) imageMount(id string) string { return filepath.Join(m.guestDir(id), "freeze") }

// snapDir is the snapshot directory inside the image.
func (m *Manager) snapDir(id string) string { return filepath.Join(m.imageMount(id), "snap") }

func (m *Manager) fcfg() ParkConfig {
	c := m.cfg.Park.withDefaults()
	if m.d.Park.Own != nil {
		c.WriteRate = ownRateUnmeasured
		if r := m.ownRate.get(); r > 0 {
			c.WriteRate = r
		}
	}
	return c
}

func (m *Manager) records() park.Store { return park.Store{Dir: m.fcfg().RecordDir} }

func (m *Manager) bootID() string {
	if m.d.Park.BootID != nil {
		return m.d.Park.BootID()
	}
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ParkEnabled reports whether this host parks guests.
func (m *Manager) ParkEnabled() bool {
	return m.restoresParks() && m.savesHeld() == ""
}

// restoresParks reports whether this host brings parked guests back.
func (m *Manager) restoresParks() bool {
	return m.cfg.Park.Enabled && m.cfg.Park.RecordDir != "" && m.d.Park.Sealer != nil && m.d.Park.Image != nil
}

// ParkAll parks every running guest, smallest first, within the
// configured deadline (ctx may end it sooner). It never stops a guest it
// did not park: those are left running for whatever comes next (the
// shutdown's clean stop, or nothing on an operator's park). One
// ParkAll, UnparkAll or SyncClocks runs at a time: a second park must
// not touch the first's images, and an unpark must not take an image the
// hypervisor is still writing.
func (m *Manager) ParkAll(ctx context.Context, reason string) []ParkResult {
	if !m.ParkEnabled() {
		return nil
	}
	fc := m.fcfg()
	start := m.d.Now()
	// The hard wall. ctx bounds what a park *starts*; this bounds what
	// it waits for, snapshots already running included, so the ExecStop
	// always returns before systemd's TimeoutStopSec cuts it. hostd
	// killed there would count nothing and write no tally, which is the
	// one way to lose a guest and have nothing say so (I-796).
	wall := start.Add(fc.Deadline + fc.StopGrace)
	ctx, cancel := context.WithTimeout(ctx, fc.Deadline)
	defer cancel()
	if !m.lockPark(ctx) {
		m.d.Log.Error("park skipped: another park or unpark outlasted the deadline", "event", "guest_park", "reason", reason)
		m.countSkipped(ctx, reason, "busy", nil)
		return nil
	}
	defer m.unlockPark()
	// Listed before the key is checked, so a park that cannot run still
	// counts the guests it leaves skipped (I-796).
	gs, err := m.d.State.ListGuests()
	if err != nil {
		// Nothing is counted here: without the list there is no telling
		// whether a running guest exists. HostdDown and the journal are
		// what report this one.
		m.d.Log.Error("park skipped: list guests", "event", "guest_park", "err", err.Error())
		return nil
	}
	var run []*state.Guest
	var freezing []string
	for _, g := range gs {
		if g.State != StateRunning {
			continue
		}
		if !m.unitRunning(ctx, g) {
			continue
		}
		if m.restSaveUnderway(g.GuestID) {
			// A freeze is writing its memory to disk now (DECISIONS
			// I-1818): its own save parks it. The park waits for it
			// below, after the others, so the shutdown that follows
			// never stops (or resumes, I-652) a VM mid-snapshot.
			freezing = append(freezing, g.GuestID)
			continue
		}
		run = append(run, g)
	}
	defer m.waitFreezes(freezing, wall)
	if err := m.d.Park.Sealer.Ready(); err != nil {
		m.d.Log.Error("park skipped: no image key", "event", "guest_park", "reason", reason, "err", err.Error())
		m.countSkipped(ctx, reason, "no_key", run)
		return nil
	}
	sort.SliceStable(run, func(i, j int) bool { return m.classOf(run[i].Class).MemMiB < m.classOf(run[j].Class).MemMiB })
	m.d.Log.Info("parking guests", "event", "guest_park", "reason", reason, "guests", len(run))

	// Room in the pool: an image takes at most the class's memory; stop
	// adding guests once the pool would pass the refuse threshold.
	room := m.parkRoom(ctx)
	if room >= 0 {
		room = max(min(room, m.underRoom()), 0)
	}
	results := make([]ParkResult, len(run))
	take := make([]bool, len(run))
	touched := m.touchedBytes(ctx, run)
	for i, g := range run {
		need := m.classOf(g.Class).MemMiB << 20
		if b := touched[i]; b > 0 {
			need = b + b/8 // an eighth over: the guest runs until it pauses
		} else if est := m.d.Park.ImageEstimate; est != nil {
			if b, ok := est(ctx, g.GuestID); ok {
				need = b + b/8
			}
		}
		if room >= 0 && need > uint64(room) {
			results[i] = ParkResult{GuestID: g.GuestID, Outcome: "skipped", Reason: "pool has no room for the image"}
			continue
		}
		if room >= 0 {
			room -= int64(need)
		}
		take[i] = true
	}

	// Every guest writes back its dirty pages while it still runs, all at
	// once: the sync is worth it whether it is parked or stopped next. A
	// guest that will be parked and has the balloon also drops its page
	// cache, so free page reporting hands those pages back and they are
	// not written into the image (a guest that read 2.5 GB wrote a 3.6 GB
	// image without, 1.6 GB with; docs/research/guest-freeze.md). Without
	// the balloon the dropped pages stay in the image anyway, so the
	// guest keeps its cache.
	var wg sync.WaitGroup
	var dropped atomic.Bool
	for i, g := range run {
		drop := take[i] && m.argsHaveBalloon(g.GuestID)
		wg.Add(1)
		go func(i int, g *state.Guest, drop bool) {
			defer wg.Done()
			// A resting guest (I-818) synced, and dropped its cache when
			// it has the balloon, at its pause: it cannot answer now, and
			// waiting out its 10 s would come off this park's deadline
			// and cost a later guest its image.
			if m.restingMark(g.GuestID) != nil {
				return
			}
			sess, serr := m.session(g.GuestID)
			if serr != nil {
				return
			}
			if take[i] && m.cfg.WipeFreed {
				m.wipe(ctx, g, sess, "park", 0, 3, wipeLeaveRestMiB, wipeMinMiB)
				return
			}
			dctx, dcancel := context.WithTimeout(ctx, 10*time.Second)
			defer dcancel()
			script := "sync"
			if drop {
				script = "sync; echo 3 > /proc/sys/vm/drop_caches; [ -w /proc/sys/vm/compact_memory ] && echo 1 > /proc/sys/vm/compact_memory || true"
			}
			if r, err := sess.Exec(dctx, []string{"/bin/sh", "-c", script}, 10, ""); err != nil || r.ExitCode != 0 {
				m.log(g).Warn("guest cache write-back failed before park", "event", "guest_park")
			} else if drop {
				dropped.Store(true)
			}
		}(i, g, drop)
	}
	wg.Wait()
	if fc.Settle > 0 && dropped.Load() {
		select {
		case <-time.After(fc.Settle):
		case <-ctx.Done():
		}
	}

	// A snapshot cannot be interrupted, so one that would run past the
	// deadline is not started: the shutdown unit's stop timeout is set
	// from the deadline, and a guest still paused when it passes would be
	// killed rather than stopped cleanly. The write rate starts at the
	// configured one and becomes the slowest this park's own snapshots
	// achieved once one has finished. A guest skipped here is left
	// running for the shutdown's clean stop.
	//
	// What a snapshot is admitted against is every snapshot already
	// admitted plus its own, not its own alone: Concurrency of them
	// share one disk, so four that each fit the deadline on their own
	// finish well past it together. Up to Concurrency start at the same
	// instant with the whole deadline ahead of them, so the rate a
	// finished snapshot teaches cannot correct that first batch -- on a
	// host with no more running guests than Concurrency, which is every
	// host repose runs today, nothing corrected it at all and the
	// deadline was enforced by systemd's SIGKILL (I-796).
	//
	// The slots are taken here, in run's order (smallest first), not by
	// the goroutines: those race for them, and the scheduler runs the
	// newest first, so the largest guest went first and a deadline that
	// could have held the small ones held it alone (host-stg-01,
	// 2026-10-12: 2 of 4 parked).
	rate := newWriteRate(fc.WriteRate)
	sem := make(chan struct{}, fc.Concurrency)
	for i, g := range run {
		if !take[i] {
			continue
		}
		if ctx.Err() == nil {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
			}
		}
		if ctx.Err() != nil {
			results[i] = ParkResult{GuestID: g.GuestID, Outcome: "skipped", Reason: "deadline passed"}
			continue
		}
		wg.Add(1)
		go func(i int, g *state.Guest) {
			defer wg.Done()
			id := g.GuestID
			defer func() { <-sem }()
			// The job runs on the guest's worker, after any command already
			// queued for it. Once it has started, its result is waited for
			// even past the deadline (the park then fails and resumes the
			// guest), so what is reported is what happened.
			done := make(chan ParkResult, 1)
			started := make(chan struct{})
			m.enqueue(id, job{internal: func(context.Context) {
				close(started)
				if ctx.Err() != nil {
					done <- ParkResult{GuestID: id, Outcome: "skipped", Reason: "deadline passed"}
					return
				}
				mem := m.memoryBytes(ctx, g)
				if b := touched[i]; b > 0 {
					// What the image will hold, the guest's own figure
					// (GuestTouched): on a Mac the hypervisor unit's
					// memory is repose-vm's, not the VM's.
					mem = b
				}
				if dl, ok := ctx.Deadline(); ok {
					if est, ok := rate.admit(mem, time.Until(dl)); !ok {
						m.log(g).Error("guest not parked: its snapshot would outlast the deadline", "event", "guest_park",
							"reason", reason, "estimate_ms", est.Milliseconds(), "left_ms", time.Until(dl).Milliseconds())
						done <- ParkResult{GuestID: id, Outcome: "skipped", Reason: "snapshot would outlast the deadline"}
						return
					}
				}
				r := m.parkGuest(ctx, id, reason, wall)
				rate.release(mem)
				if r.OK {
					// The rate learned is memory bytes over the
					// snapshot's whole duration, the units the estimate
					// is in. The image is compressed to about a fifth
					// (I-685), so a rate taken from image bytes would
					// teach a fifth of the truth and skip every guest
					// after the first.
					rate.observe(mem, time.Duration(r.Ms)*time.Millisecond)
				}
				done <- r
			}})
			select {
			case <-started:
				results[i] = <-done
			case <-ctx.Done():
				select {
				case <-started:
					results[i] = <-done
				default:
					results[i] = ParkResult{GuestID: id, Outcome: "skipped", Reason: "deadline passed"}
				}
			}
		}(i, g)
	}
	wg.Wait()
	n := 0
	for i, r := range results {
		if r.OK {
			n++
		}
		if i < len(run) {
			results[i].Project = run[i].ProjectSlug
		}
	}
	left := m.reportSkipped(reason, run, results)
	m.d.Log.Info("guests parked", "event", "guest_park", "reason", reason, "parked", n, "guests", len(run),
		"skipped", left, "duration_ms", m.d.Now().Sub(start).Milliseconds())
	return results
}

// waitFreezes waits, until the park's wall at most, for the freezes that
// were under way when the park began to finish (their records complete,
// or gone after a failure): the shutdown after a park must not stop a VM
// mid-snapshot. A freeze is capped at an estimated minute of writing
// (maxFreezeSnapshot), well inside the park's deadline.
func (m *Manager) waitFreezes(ids []string, wall time.Time) {
	for _, id := range ids {
		for m.restSaveUnderway(id) {
			if !m.d.Now().Before(wall) {
				m.d.Log.Error("park done with a freeze still writing; that machine may lose its memory", "event", "guest_park", "guest_id", id)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// touchedBytes is, for each guest of run on a host whose park image is
// the guest's touched memory (ParkDeps.GuestTouched), MemTotal less
// MemFree as the guest reads it; 0 where it is not known (another host, a
// resting guest, one that does not answer within a few seconds), which
// the room then counts as before. The guests are asked at once.
func (m *Manager) touchedBytes(ctx context.Context, run []*state.Guest) []uint64 {
	out := make([]uint64, len(run))
	if !m.d.Park.GuestTouched {
		return out
	}
	var wg sync.WaitGroup
	for i, g := range run {
		if m.restingMark(g.GuestID) != nil {
			continue
		}
		sess, err := m.session(g.GuestID)
		if err != nil {
			continue
		}
		wg.Add(1)
		go func(i int, sess vsockclient.Session) {
			defer wg.Done()
			ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			r, err := sess.Exec(ectx, []string{"/bin/sh", "-c", "grep -E '^(MemTotal|MemFree):' /proc/meminfo"}, 5, "")
			if err != nil || r.ExitCode != 0 {
				return
			}
			out[i] = touchedFromMeminfo(r.Stdout)
		}(i, sess)
	}
	wg.Wait()
	return out
}

// touchedFromMeminfo is MemTotal less MemFree, in bytes, from those two
// /proc/meminfo lines; 0 when either is missing.
func touchedFromMeminfo(b []byte) uint64 {
	var total, free uint64
	var haveFree bool
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = n << 10
		case "MemFree:":
			free, haveFree = n<<10, true
		}
	}
	if total == 0 || !haveFree || free > total {
		return 0
	}
	return total - free
}

// A park that leaves a running guest skipped costs that guest
// everything it was running: a host restart then boots it cold, and no
// agent, process or tmux window survives. It used to be a Warn line and a
// row in a table nobody reads, and on 2026-10-18 host-01's xl guest was
// skipped and nobody was told (DECISIONS I-796). Every such path now
// counts repose_host_guest_park_skipped_total, which GuestNotParked
// alerts on, and logs at Error.

// skippedReason maps one result to the counter's reason, or "" when the
// guest kept its memory (parked) or had none to keep (not running, or
// already parked with an image of its own).
func skippedReason(r ParkResult) string {
	if r.OK {
		return ""
	}
	switch r.Outcome {
	case "failed":
		return "failed"
	case "skipped":
		switch r.Reason {
		case "pool has no room for the image":
			return "no_room"
		case "deadline passed":
			return "deadline"
		case "snapshot would outlast the deadline":
			return "estimate"
		case SkipArriving:
			return "image_arriving"
		case SkipLocked:
			return "locked"
		case SkipNoLogin:
			return "no_login"
		}
	}
	return ""
}

// reportSkipped counts and logs the guests a finished ParkAll left
// skipped, and returns how many there were. The sites that already log
// their own line (the estimate, a failure) are not logged twice.
func (m *Manager) reportSkipped(parkReason string, run []*state.Guest, results []ParkResult) int {
	logged := map[string]bool{"estimate": true, "failed": true}
	counts := map[string]int{}
	left := 0
	for i, r := range results {
		why := skippedReason(r)
		if why == "" {
			continue
		}
		counts[why]++
		left++
		if !logged[why] && i < len(run) {
			m.log(run[i]).Error("guest skipped; it starts cold and loses what it was running",
				"event", "guest_park", "reason", parkReason, "cause", why)
		}
	}
	m.count(parkReason, counts)
	return left
}

// countSkipped counts one reason for every guest in run (all of them,
// for a park that could not start at all). With run nil it lists the
// running guests itself, which is what the bail before the list needs.
func (m *Manager) countSkipped(ctx context.Context, parkReason, why string, run []*state.Guest) {
	if run == nil {
		// The bail that needs this is the one where the deadline passed
		// before the lock was taken, so ctx is already done and would
		// fail every IsActive: the listing gets its own short window.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		gs, err := m.d.State.ListGuests()
		if err != nil {
			return
		}
		for _, g := range gs {
			if g.State != StateRunning {
				continue
			}
			if !m.unitRunning(lctx, g) {
				continue
			}
			run = append(run, g)
		}
	}
	if len(run) == 0 {
		// Still recorded, so a park that left nothing behind clears
		// what an earlier one said (count's doc comment).
		m.count(parkReason, nil)
		return
	}
	m.count(parkReason, map[string]int{why: len(run)})
}

// count adds a park's tally to hostd's counter and to the running total
// beside the records. The total is what the next start publishes, because
// this process's counter never reaches a scrape: the host is going down
// behind a shutdown park. An operator's park is scraped like anything
// else, so it only moves the counter.
//
// It is called for every non-operator park, counts or none: a park
// that saved every guest is what clears what an earlier one left to say
// (a scheduled event that was then called off, whose tally would
// otherwise be read as a loss at a later reboot).
func (m *Manager) count(parkReason string, counts map[string]int) {
	if m.d.Metrics != nil {
		for why, n := range counts {
			m.d.Metrics.GuestParkSkipped.WithLabelValues(why).Add(float64(n))
		}
	}
	if parkReason == ParkOperator {
		return
	}
	last := park.ParkTally{HostBootID: m.bootID(), At: m.d.Now().UTC(), Reason: parkReason, Counts: counts}
	if err := m.records().AddSkipped(last); err != nil {
		m.d.Log.Warn("skipped tally not written", "event", "guest_park", "err", err.Error())
	}
}

// countDiscarded adds an unpark's losses to the counter and to the running
// total, for the same reason the park's are kept: an unpark runs before
// the metrics listener is up, so the first scrape of a new boot already
// has the loss in it and a per-process count would read the same at
// every reboot.
func (m *Manager) countDiscarded(counts map[string]int) {
	if m.d.Metrics != nil {
		for why, n := range counts {
			m.d.Metrics.GuestUnparkDiscarded.WithLabelValues(why).Add(float64(n))
		}
	}
	if len(counts) == 0 {
		return
	}
	if err := m.records().AddDiscarded(counts); err != nil {
		m.d.Log.Warn("discarded tally not written", "event", "guest_unpark", "err", err.Error())
	}
}

// replayTally publishes the running totals this host has kept, so the
// counters say what the host has lost rather than what this process saw.
// Once per process: hostd's start is the unpark that publishes them, and an
// operator's later `hostd unpark` must not add what this process counted.
// A start that only added the last park's counts would publish the same
// number after every reboot that lost the same guest, and increase() sees
// a repeat as no rise at all -- which is the silence the alert exists to
// end (I-796).
func (m *Manager) replayTally() {
	m.tallyOnce.Do(m.publishTally)
}

func (m *Manager) publishTally() {
	t, err := m.records().LoadTally()
	if err != nil {
		m.d.Log.Warn("park tally not read", "event", "guest_park", "err", err.Error())
		return
	}
	if m.d.Metrics != nil {
		for why, n := range t.Skipped {
			if n > 0 {
				m.d.Metrics.GuestParkSkipped.WithLabelValues(why).Add(float64(n))
			}
		}
		for why, n := range t.Discarded {
			if n > 0 {
				m.d.Metrics.GuestUnparkDiscarded.WithLabelValues(why).Add(float64(n))
			}
		}
	}
	// The host did restart after that park, so the guests it left
	// behind started cold. A park under this same boot id lost nothing
	// to a restart (a called-off event), and an empty one lost nothing
	// at all.
	if t.LastPark.HostBootID == m.bootID() {
		return
	}
	said := false
	for why, n := range t.LastPark.Counts {
		if n <= 0 {
			continue
		}
		m.d.Log.Error("guests the last park skipped started cold after the host restarted",
			"event", "guest_park", "reason", t.LastPark.Reason, "cause", why, "guests", n)
		said = true
	}
	// Said once: the totals stay, the counts behind this line go, or
	// every later start repeats a loss that happened at one restart.
	if said {
		if err := m.records().MarkLastParkReported(); err != nil {
			m.d.Log.Warn("park tally not written", "event", "guest_park", "err", err.Error())
		}
	}
}

// unitRunning reports whether a guest's hypervisor unit is up. A unit
// that cannot be asked -- dbus under a shutdown's load is where this
// happens -- counts as running: bbolt already says the guest is, and
// dropping it here is how one leaves a park neither parked nor counted
// nor logged, which reads to the operator as a success (I-796).
func (m *Manager) unitRunning(ctx context.Context, g *state.Guest) bool {
	a, err := m.d.Systemd.IsActive(ctx, GuestUnit(g.GuestID))
	if err != nil {
		m.log(g).Warn("guest unit state unreadable; taken as running for the park", "event", "guest_park", "err", err.Error())
		return true
	}
	return a
}

// lockPark takes the manager's park lock, or gives up when ctx ends.
func (m *Manager) lockPark(ctx context.Context) bool {
	select {
	case m.parkMu <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) unlockPark() { <-m.parkMu }

// writeRate is a ParkAll's estimate of how fast its snapshots write
// guest memory, and how much writing it has already committed to.
type writeRate struct {
	mu  sync.Mutex
	bps float64
	// owed is the memory bytes of admitted snapshots that have not
	// finished. The images share one disk, so this is the queue a new
	// snapshot waits behind.
	owed uint64
}

func newWriteRate(bps uint64) *writeRate { return &writeRate{bps: float64(max(bps, 1))} }

// dur is how long n bytes take at the current rate; the caller holds mu.
func (w *writeRate) dur(n uint64) time.Duration {
	return time.Duration(float64(n) / w.bps * float64(time.Second))
}

// admit reserves n bytes of writing when everything already admitted,
// plus this, still finishes within left; it returns the estimate either
// way. Refusing is what keeps the park inside its deadline: the guest
// is left running and counted.
func (w *writeRate) admit(n uint64, left time.Duration) (time.Duration, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	est := w.dur(w.owed + n)
	if est > left {
		return est, false
	}
	w.owed += n
	return est, true
}

// release gives back what a snapshot reserved, whatever became of it.
func (w *writeRate) release(n uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owed >= n {
		w.owed -= n
	} else {
		w.owed = 0
	}
}

// observe takes the rate a finished snapshot achieved: n bytes of guest
// memory over its whole duration, so the estimate errs long. It only ever
// lowers the rate -- the snapshots share one disk, so the slowest wins,
// and the host's own measurement is the ceiling. A snapshot that went
// faster than configured usually only means its guest's memory
// compressed well (I-685), which says nothing about the next guest's.
func (w *writeRate) observe(n uint64, d time.Duration) {
	if n == 0 || d <= 0 {
		return
	}
	r := float64(n) / d.Seconds()
	w.mu.Lock()
	defer w.mu.Unlock()
	if r < w.bps {
		w.bps = r
	}
}

// memoryBytes is what a guest's image will hold at most: the memory its
// hypervisor's unit holds (with free page reporting, what the guest
// uses), or the class's memory when that cannot be read.
func (m *Manager) memoryBytes(ctx context.Context, g *state.Guest) uint64 {
	class := (m.classOf(g.Class).MemMiB + 256) << 20
	props, err := m.d.Systemd.Show(ctx, GuestUnit(g.GuestID), "MemoryCurrent")
	if err != nil {
		return class
	}
	n, err := strconv.ParseUint(props["MemoryCurrent"], 10, 64)
	if err != nil || n == 0 || n > class {
		return class
	}
	return n
}

func (m *Manager) saveFailed(ctx context.Context) {
	if f := m.d.Park.SaveFailed; f != nil {
		f(ctx)
	}
}

// argsHaveBalloon reports whether the guest's hypervisor was started with
// the free page reporting balloon, from the argv hostd wrote at its boot.
// pausedAlready reports whether the guest's vCPUs are already stopped, so
// a park must not pause it again (I-818, S7). vm.info is the authority,
// since it is the hypervisor that refuses the second pause; the resting
// mark answers for a hypervisor that cannot be asked.
func (m *Manager) pausedAlready(ctx context.Context, g *state.Guest, sock string) bool {
	info, err := m.d.CH.Info(ctx, sock)
	if err == nil {
		return ch.VMState(info) == ch.StatePaused
	}
	return m.restingMark(g.GuestID) != nil || g.Resting != nil
}

func (m *Manager) argsHaveBalloon(id string) bool {
	b, err := os.ReadFile(filepath.Join(m.guestDir(id), "ch.args"))
	if err != nil {
		return false
	}
	return strings.Contains(string(b), "--balloon")
}

// parkRoom is how many bytes images may take before the pool passes its
// refuse threshold; -1 when the pool cannot be read (no limit is applied:
// a failed image write fails that guest's park alone).
func (m *Manager) parkRoom(ctx context.Context) int64 {
	size, free, err := m.d.LVM.PoolStats(ctx)
	if err != nil || size == 0 {
		return -1
	}
	used := size - free
	limit := uint64(float64(size) * m.cfg.PoolRefusePct / 100)
	if used >= limit {
		return 0
	}
	return int64(limit - used)
}

// parkGuest parks one guest. It runs on the guest's worker. wall is
// the hard wall of the ParkAll it belongs to (zero for none): nothing
// here waits past it, so the unit's ExecStop returns and the park gets
// to count and record what it left behind.
func (m *Manager) parkGuest(ctx context.Context, id, reason string, wall time.Time) ParkResult {
	start := m.d.Now()
	res := ParkResult{GuestID: id, Outcome: "failed"}
	g, gerr := m.getGuest(id)
	if gerr != nil {
		res.Reason = "guest not found"
		return res
	}
	if g.State != StateRunning {
		res.Outcome, res.Reason = "skipped", SkipNotRunning
		return res
	}
	if cp := m.d.Park.CanPark; cp != nil {
		if ok, why := cp(ctx, id); !ok {
			res.Outcome, res.Reason = "skipped", why
			return res
		}
	}
	// Checked again here, on the guest's worker: a guest parked since it
	// was listed has no hypervisor and a record, and a second park would
	// re-create (that is, remove) its finished image. A unit that cannot
	// be asked is taken as running, as at the listing: the park then
	// fails on the pause and is counted, rather than leaving the guest
	// out of the park and out of the tally.
	if !m.unitRunning(ctx, g) {
		res.Outcome, res.Reason = "skipped", SkipNotRunning
		return res
	}
	if m.onArriving(id) || m.onNBD(id) {
		res.Outcome, res.Reason = "skipped", SkipArriving
		return res
	}
	if r, _ := m.records().Get(id); r != nil {
		// Its hypervisor runs, so this record is not a finished park: a
		// park whose save failed and whose VM did not resume (the image
		// may still be written into, so it is not removed here), or one
		// from before a boot that did not remove it. Neither holds this
		// machine's memory. Counted as parked, it let `repose host
		// restart` restart a Mac whose machine then started cold, after
		// `repose ls` had said its memory was kept (review-mac,
		// 2026-12-06, ENG-396).
		res.Reason = ReasonParkUnfinished
		m.log(g).Error("park refused: an earlier park of this guest did not finish", "event", "guest_park", "record_state", r.State)
		return res
	}
	fz, ok := m.d.CH.(ch.Parker)
	if !ok {
		res.Reason = "hypervisor client cannot snapshot"
		return res
	}
	dir := m.guestDir(id)
	sock := ch.APISocket(dir)
	recs := m.records()
	key, err := park.NewKey()
	if err != nil {
		res.Reason = "no randomness for the image key"
		return res
	}
	defer park.Wipe(key)
	wrapped, keyID, err := m.d.Park.Sealer.Wrap(key)
	if err != nil {
		res.Reason = "image key could not be wrapped"
		m.log(g).Warn("park failed", "event", "guest_park", "reason", res.Reason, "err", err.Error())
		return res
	}
	chv := m.saveVersion(ctx, g, sock)
	rec := &park.Record{
		GuestID: id, State: park.StateWriting, Reason: reason, CreatedAt: m.d.Now().UTC(), HostBootID: m.bootID(),
		Closure: g.SystemClosure, BaseVersion: g.BaseVersion, Class: g.Class, VolumeBytes: g.VolumeBytes, Hypervisor: chv, FS: m.d.Park.Image.FS(),
		AuthShare: m.argsHaveAuthShare(id), KeyID: keyID, WrappedKey: wrapped, KeyCheck: park.KeyCheck(key),
	}
	if err := recs.Put(rec); err != nil {
		res.Reason = "record not written"
		m.log(g).Warn("park failed", "event", "guest_park", "reason", res.Reason, "err", err.Error())
		return res
	}
	fail := func(why string, err error) ParkResult {
		m.discardImage(context.WithoutCancel(ctx), id, why)
		res.Reason = why
		res.Ms = m.d.Now().Sub(start).Milliseconds()
		attrs := []any{"event", "guest_park", "reason", why}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
		}
		m.log(g).Error("park failed; guest keeps running", attrs...)
		return res
	}
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	uid, gid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		return fail("guest user unknown", err)
	}
	if err := m.d.Park.Image.Create(ctx, id, imageVolumeBytes(m.classOf(g.Class)), key, m.imageMount(id), uid, gid); err != nil {
		return fail("image volume not made", err)
	}
	if err := ensureDir(m.imageMount(id), 0o700, uid, gid); err != nil {
		return fail("image directory not made", err)
	}
	if err := ensureDir(m.snapDir(id), 0o700, uid, gid); err != nil {
		return fail("image directory not made", err)
	}

	// From here the guest is paused. A snapshot that fails resumes it: the
	// park is abandoned and the guest carries on as if nothing happened.
	//
	// A guest the idle pause left resting (I-818) is paused already.
	// Cloud Hypervisor refuses a second vm.pause, which here would
	// discard the image, count the guest skipped and leave it to
	// cold-boot and lose every process at the next host restart --
	// I-796's own incident, re-created by the pause. Such a guest is
	// snapshotted as it is.
	if !m.pausedAlready(ctx, g, sock) {
		if err := m.d.CH.Pause(ctx, sock); err != nil {
			return fail("pause failed", err)
		}
	}
	pausedAt := m.d.Now()
	// The hypervisor cannot be interrupted mid-snapshot, so the call is not
	// tied to the park's deadline: giving up on it early only leaves the
	// hypervisor busy and the guest paused. It is bounded by the park's
	// wall instead, and by snapshotTimeout when there is none -- waiting
	// past the wall is what gets hostd killed with nothing counted.
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), until(m.d.Now(), wall, snapshotTimeout, 0))
	err = fz.Snapshot(sctx, sock, m.snapDir(id))
	scancel()
	if err != nil {
		if !isGPUActiveSaveErr(err) {
			m.saveFailed(ctx)
		}
		if !m.resumeAfterFailedSnapshot(context.WithoutCancel(ctx), g, sock, wall) {
			if m.endIfVMEnded(context.WithoutCancel(ctx), g, sock) {
				// The VM is gone, so nothing writes into the image: the
				// park is settled now, record and image removed, and the
				// monitor (RestartOnExit, or the error state) takes the
				// guest whose VM ended. Its memory is lost, and the answer
				// says so (ENG-396).
				return fail(ReasonParkVMEnded, err)
			}
			// The hypervisor may still be writing into the image: it is not
			// removed under it. The `writing` record stays, so the next
			// UnparkAll (hostd's next start, or `hostd unpark`) resumes the
			// guest and removes the image then.
			res.Reason = ReasonParkStillPaused
			res.Ms = m.d.Now().Sub(start).Milliseconds()
			m.log(g).Error("park failed and the guest did not resume", "event", "guest_park", "err", err.Error())
			return res
		}
		return fail("snapshot failed", err)
	}
	snapMs := m.d.Now().Sub(pausedAt).Milliseconds()
	// The image is whole once it is on disk: recorded as such, a hostd
	// killed from here on (before the close below) leaves an image the
	// next start can finish and restore rather than discard.
	if err := syncDir(m.snapDir(id)); err != nil {
		m.log(g).Warn("image not synced after the snapshot", "event", "guest_park", "err", err.Error())
	} else {
		rec.State = park.StateWritten
		if err := recs.Put(rec); err != nil {
			m.log(g).Warn("record not marked written", "event", "guest_park", "err", err.Error())
		}
	}
	// The image is written; the rest (end the hypervisor, close the image,
	// mark the record) runs to the end even if the deadline has passed,
	// so the record never says less than what happened -- but not past
	// the wall. A record left at `written` is finished at the next start
	// (finishWrittenImage); a park systemd killed here is not.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), until(m.d.Now(), wall, 60*time.Second, 10*time.Second))
	defer cancel()

	if m.cutPark != nil && m.cutPark(id, "snapshot") {
		res.Reason = "cut"
		return res
	}

	// The hypervisor goes with the VM still paused; the monitor goes first
	// so the exit is not taken for a crash. Console capture stays until
	// the hypervisor is gone (I-186).
	var stopConsole func()
	if mon := m.removeMonitor(id); mon != nil {
		stopConsole = mon.stopKeepConsole()
	}
	_ = m.d.CH.Shutdown(ctx, sock) // the wait below kills the unit if this did nothing
	// A paused VM's hypervisor need not exit on vmm.shutdown; its memory is
	// in the image and its disk untouched since the pause, so it is killed
	// after a short wait instead of the stop path's 15 s.
	wctx, wcancel := context.WithTimeout(ctx, 3*time.Second)
	if err := m.d.Systemd.WaitInactive(wctx, GuestUnit(id)); err != nil {
		_ = m.d.Systemd.Kill(ctx, GuestUnit(id)) // the VM is paused and its snapshot written; nothing is lost
	}
	wcancel()
	if stopConsole != nil {
		stopConsole()
	}
	m.connWritten(id)
	m.teardownHypervisorKeep(ctx, g, true, true)
	if m.cutPark != nil && m.cutPark(id, "stopped") {
		res.Reason = "cut"
		return res
	}

	if m.d.Park.Fingerprint != nil {
		fp, err := m.d.Park.Fingerprint(m.d.LVM.DevPath(VolumeName(id)))
		if err != nil {
			// The image stays, but without a fingerprint it is never restored;
			// the guest is down now either way and starts cold.
			m.log(g).Warn("volume fingerprint not read; the image will not be restored", "event", "guest_park", "err", err.Error())
		}
		rec.Fingerprint = fp
	}
	rec.ImageBytes = m.imageBytes(m.snapDir(id))
	// Close flushes the image (umount) and drops its key from the kernel.
	if err := m.d.Park.Image.Close(ctx, id, m.imageMount(id)); err != nil {
		m.log(g).Warn("image not closed", "event", "guest_park", "err", err.Error())
		return fail("image not closed", err)
	}
	rec.State, rec.DoneAt = park.StateComplete, m.d.Now().UTC()
	if err := recs.Put(rec); err != nil {
		return fail("record not written", err)
	}
	// A guest the idle pause had left resting is not resting any more
	// (I-818): its memory is in the image, not resident, and a wake
	// cannot bring it back in milliseconds. The unpark's restore puts it
	// back to plain running, and the api's rule rests it again if it is
	// still idle.
	if g.Resting != nil {
		if err := m.setResting(g, nil, "parked"); err != nil {
			m.log(g).Warn("resting mark not cleared by the park", "event", "guest_resting", "err", err.Error())
		}
	}
	res.OK, res.Outcome, res.Reason = true, "parked", ""
	res.ImageBytes = rec.ImageBytes
	res.Ms = m.d.Now().Sub(start).Milliseconds()
	m.log(g).Info("guest parked", "event", "guest_park", "reason", reason, "class", g.Class,
		"snapshot_ms", snapMs, "duration_ms", res.Ms, "image_bytes", rec.ImageBytes)
	return res
}

// imageVolumeBytes is the size of a guest's image volume: its memory, plus
// the device state, plus room for the filesystem itself. The volume is
// thin, so what it does not write costs nothing in the pool, and the
// headroom is what keeps the pathological image -- a guest whose memory is
// full of incompressible bytes -- from running the volume out of space:
// btrfs allocates data in chunks of up to 1 GiB and needs a metadata and a
// system chunk besides (I-685).
func imageVolumeBytes(class Class) uint64 {
	return (class.MemMiB + 1536) << 20
}

// snapshotTimeout bounds one vm.snapshot where no wall does: an xl
// guest's 16 GiB at 100 MB/s is under 3 minutes.
const snapshotTimeout = 10 * time.Minute

// atRate is how long n bytes take at bps bytes a second; zero bps reads
// as the default rate rather than forever.
func atRate(n, bps uint64) time.Duration {
	if bps == 0 {
		bps = 100_000_000
	}
	return time.Duration(float64(n) / float64(bps) * float64(time.Second))
}

// until is how long is left of wall, at most d and at least floor; d when
// wall is zero. It keeps a wait inside the park's hard wall. A floor of
// zero means a wait reached past the wall gets no time at all, which is
// the point; a floor above it buys the little a wait needs to finish
// something the next start would otherwise redo.
func until(now time.Time, wall time.Time, d, floor time.Duration) time.Duration {
	if wall.IsZero() {
		return d
	}
	left := wall.Sub(now)
	if left > d {
		left = d
	}
	if left < floor {
		left = floor
	}
	return left
}

// resumeAfterFailedSnapshot brings a guest back from the pause of a park
// that failed, or that a hostd restart cut short. The hypervisor may still
// be busy with the snapshot (its API answers nothing until it is done), so
// the resume is retried until vm.info says Running, for up to ResumeWait
// and never past wall (zero for none). It reports whether the guest runs;
// one left paused keeps its `writing` record and the next start resumes
// or finishes it.
func (m *Manager) resumeAfterFailedSnapshot(ctx context.Context, g *state.Guest, sock string, wall time.Time) bool {
	deadline := m.d.Now().Add(until(m.d.Now(), wall, m.fcfg().ResumeWait, 0))
	if err := m.lettingGo(g.GuestID); err != nil {
		m.log(g).Error("guest left paused after a park that did not finish", "event", "guest_park", "err", err.Error())
		return false
	}
	var last error
	for m.d.Now().Before(deadline) {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		last = m.d.CH.Resume(rctx, sock)
		info, ierr := m.d.CH.Info(rctx, sock)
		cancel()
		if ierr == nil && strings.Contains(string(info), `"Running"`) {
			m.log(g).Info("guest resumed after a park that did not finish", "event", "guest_park")
			// A guest the idle pause had left resting runs again now
			// (I-818): the mark would otherwise silence its samples for
			// a guest whose vCPUs are going. The api's rule pauses it
			// again at its next tick if it is still idle.
			if g.Resting != nil {
				if err := m.setResting(g, nil, "resumed"); err != nil {
					m.log(g).Warn("resting mark not cleared after the resume", "event", "guest_resting", "err", err.Error())
				}
			}
			return true
		}
		if ierr != nil {
			last = ierr
		}
		// A VM that ended under the failed snapshot (a save on a locked
		// Mac does that, I-1682) will never resume: waiting out
		// ResumeWait for it held `repose host restart` for 120 s. Its
		// launcher may outlive it and answer vm.info with Shutdown, as
		// the review Mac's did for four minutes (ENG-396).
		if a, aerr := m.d.Systemd.IsActive(ctx, GuestUnit(g.GuestID)); (aerr == nil && !a) || (ierr == nil && ch.VMState(info) == vmStateShutdown) {
			m.log(g).Error("guest ended under a park that did not finish", "event", "guest_park", "err", errText(last))
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
	}
	msg := "no answer"
	if last != nil {
		msg = last.Error()
	}
	m.log(g).Error("guest left paused after a park that did not finish", "event", "guest_park", "err", msg)
	return false
}

// dropStaleParkRecord removes a park record, and its image, at a cold
// boot of g: what the machine held in memory before this boot is gone,
// so no image of it can be restored, and a record left behind is what
// the next park took for a finished one (ENG-396, DECISIONS I-2006). A
// held guest stops being held: its image would no longer match its disk.
func (m *Manager) dropStaleParkRecord(ctx context.Context, g *state.Guest) {
	if m.cfg.Park.RecordDir == "" {
		return
	}
	r, err := m.records().Get(g.GuestID)
	if err != nil || r == nil {
		return
	}
	m.mu.Lock()
	delete(m.held, g.GuestID)
	m.mu.Unlock()
	m.log(g).Warn("park record from before this boot removed", "event", "guest_park", "record_state", r.State)
	m.discardImage(context.WithoutCancel(ctx), g.GuestID, "guest booted again")
}

// vmStateShutdown is vm.info's state of a VM that has stopped: Cloud
// Hypervisor's after vm.shutdown, and the Mac launcher's for a VZ VM that
// stopped or failed (cmd/repose-vm stateName).
const vmStateShutdown = "Shutdown"

// endIfVMEnded reports whether g's VM has ended: its unit is down, or its
// hypervisor still runs and says the VM is Shutdown. In that second case
// the unit is killed, so the process holding nothing goes and the guest's
// monitor takes the exit as it takes any other (RestartOnExit boots it
// again on a Mac): a stopped VM under a live job read as "still paused"
// and as running, and was neither (review-mac, 2026-12-06, ENG-396).
func (m *Manager) endIfVMEnded(ctx context.Context, g *state.Guest, sock string) bool {
	unit := GuestUnit(g.GuestID)
	a, aerr := m.d.Systemd.IsActive(ctx, unit)
	if aerr == nil && !a {
		return true
	}
	ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
	info, ierr := m.d.CH.Info(ictx, sock)
	cancel()
	if ierr != nil || ch.VMState(info) != vmStateShutdown {
		return false
	}
	m.log(g).Error("guest VM stopped under a live hypervisor; ending its unit", "event", "guest_park")
	_ = m.d.Systemd.Kill(ctx, unit) // a kill that fails leaves the unit to the monitor's own watch
	return true
}

// argsHaveAuthShare reports whether the guest's hypervisor was started
// with the login share, from the argv hostd wrote at its boot.
func (m *Manager) argsHaveAuthShare(id string) bool {
	b, err := os.ReadFile(filepath.Join(m.guestDir(id), "ch.args"))
	if err != nil {
		return false
	}
	return strings.Contains(string(b), "tag="+m.cfg.AuthTag+",")
}

func (m *Manager) imageBytes(dir string) uint64 {
	if m.d.Park.ImageBytes != nil {
		return m.d.Park.ImageBytes(dir)
	}
	var n uint64
	_ = filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error { // a size for the log; unreadable entries count zero
		if err == nil && fi.Mode().IsRegular() {
			n += diskBytes(fi)
		}
		return nil
	})
	return n
}

// discardImage removes a guest's image and its record; why is a fixed
// phrase for the log.
func (m *Manager) discardImage(ctx context.Context, id, why string) {
	if m.d.Park.Image != nil {
		if err := m.d.Park.Image.Remove(ctx, id, m.imageMount(id)); err != nil {
			m.d.Log.Warn("parked image not removed", "event", "park_discard", "guest_id", id, "err", err.Error())
			return
		}
	}
	_ = os.Remove(m.imageMount(id)) // the empty mount point; absent is fine
	if err := m.records().Delete(id); err != nil {
		m.d.Log.Warn("park record not removed", "event", "park_discard", "guest_id", id, "err", err.Error())
		return
	}
	m.d.Log.Info("parked image discarded", "event", "park_discard", "guest_id", id, "reason", why)
}

// UnparkAll restores every parked guest that can be. Reconcile calls it
// first, so the guests it restores are running when the stream sends
// Hello; the rest are discarded and reconcile treats them as it always
// has. Without the park turned on it still cleans up images a host left
// behind, and restores none.
//
// It runs in two steps, so its length does not grow with the number of
// images when Key Vault is slow or down: every image is checked and its
// key unwrapped at once, under one UnwrapTimeout; then the images are
// restored, Concurrency at a time, and an image whose restore has not
// started UnwrapTimeout + RestoreTimeout after UnparkAll began is discarded
// (that guest starts cold).
func (m *Manager) UnparkAll(ctx context.Context) []ParkResult {
	if m.cfg.Park.RecordDir == "" {
		return nil
	}
	if !m.lockPark(ctx) {
		return nil
	}
	defer m.unlockPark()
	m.replayTally()
	fc := m.fcfg()
	begin := time.Now()
	recs := m.records()
	ids, err := recs.List()
	if err != nil {
		m.d.Log.Warn("park records not listed", "event", "guest_unpark", "err", err.Error())
		return nil
	}
	m.sweepImageVolumes(ctx, ids)
	if len(ids) == 0 {
		return nil
	}
	if cr := m.d.Park.CanRestore; cr != nil && !cr(ctx) {
		// Only a finished image waits for the session. A park that never
		// finished (its record still `writing`: the snapshot failed, or the
		// VM died under it, as a save on a locked Mac does) has nothing to
		// restore, so it is settled now as it is anywhere: its image
		// discarded, its guest resumed or left to reconcile. Held, such a
		// record carried no park time and was thrown away at once as
		// "parked more than 6 hours", its machine stopped (lab Mac,
		// 2026-11-27).
		m.mu.Lock()
		m.held = map[string]bool{}
		var settle []string
		for _, id := range ids {
			if r, err := recs.Get(id); err == nil && r != nil && (r.State == park.StateComplete || r.State == park.StateWritten) {
				m.held[id] = true
			} else {
				settle = append(settle, id)
			}
		}
		n := len(m.held)
		m.mu.Unlock()
		if n > 0 {
			m.d.Log.Warn("parked guests held until they can be restored", "event", "guest_unpark", "images", n)
		}
		if len(settle) == 0 {
			return nil
		}
		ids = settle
	}
	results := make([]ParkResult, len(ids))
	preps := make([]*unparkPrep, len(ids))
	uctx, ucancel := context.WithTimeout(ctx, fc.UnwrapTimeout)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			preps[i], results[i] = m.prepareUnpark(ctx, uctx, id)
		}(i, id)
	}
	wg.Wait()
	ucancel()

	// What an unpark has to read back is what the park wrote, so its
	// window comes from the same arithmetic: RestoreTimeout for the
	// surroundings of every restore (the shares, the image open, guestd's
	// first answer) plus however long the images themselves take to read
	// at the host's rate. A window fixed while the park side's budget
	// grew is how a host spends its shutdown writing images the next boot
	// throws away (I-796).
	var total uint64
	for _, p := range preps {
		if p != nil {
			total += p.rec.ImageBytes
		}
	}
	window, wcancel := context.WithDeadline(ctx, begin.Add(fc.UnwrapTimeout+fc.RestoreTimeout+atRate(total, fc.WriteRate)))
	defer wcancel()
	sem := make(chan struct{}, fc.RestoreConcurrency)
	for i, p := range preps {
		if p == nil {
			continue
		}
		wg.Add(1)
		go func(i int, p *unparkPrep) {
			defer wg.Done()
			defer park.Wipe(p.key)
			select {
			case sem <- struct{}{}:
			case <-window.Done():
				if m.keptForNextHostd(ctx, &results[i]) {
					results[i].GuestID = p.g.GuestID
					return
				}
				m.discardImage(ctx, p.g.GuestID, "restore window passed")
				results[i] = ParkResult{GuestID: p.g.GuestID, Outcome: "discarded", Reason: "restore window passed"}
				return
			}
			defer func() { <-sem }()
			if window.Err() != nil {
				if m.keptForNextHostd(ctx, &results[i]) {
					results[i].GuestID = p.g.GuestID
					return
				}
				m.discardImage(ctx, p.g.GuestID, "restore window passed")
				results[i] = ParkResult{GuestID: p.g.GuestID, Outcome: "discarded", Reason: "restore window passed"}
				return
			}
			results[i] = m.unparkGuest(ctx, p)
		}(i, p)
	}
	wg.Wait()
	n := 0
	for _, r := range results {
		if r.OK {
			n++
		}
	}
	m.reportDiscarded(results)
	m.d.Log.Info("parked guests restored", "event", "guest_unpark", "restored", n, "images", len(ids),
		"duration_ms", time.Since(begin).Milliseconds())
	return results
}

// A guest whose image an unpark discards loses exactly what a guest the
// park never took loses: the host comes back, the api starts it cold,
// and its agents, tmux windows and open files are gone. The park half
// of that was counted and the restore half was a Warn line, so the
// incident I-796 exists to end stayed silent whenever the loss happened
// on the way back.

// unparkDiscardedReason maps one unpark result to the counter's reason, or ""
// when nothing was lost: a guest that stopped, moved host or came back
// running on its own had no memory owed to it.
func unparkDiscardedReason(r ParkResult) string {
	if r.OK || r.Outcome != "discarded" {
		return ""
	}
	switch r.Reason {
	case "image incomplete", "record unreadable":
		return "incomplete"
	case "image older than the restore window":
		return "too_old"
	case "closure changed since the park", "base changed since the park", "base image missing since the park", "class changed since the park",
		"volume resized since the park", "guest volume changed since the park",
		"no volume fingerprint", "hypervisor version changed since the park":
		return "changed"
	case "image key unavailable", "image key does not match":
		return "no_key"
	case "restore window passed":
		return "window"
	case "restore failed", "image volume not opened", "guest volume unavailable",
		"hypervisor client cannot restore", ReasonUnparkVMEnded:
		return "failed"
	}
	// "guest already running" (it was resumed), "guest no longer on this
	// host", "guest state changed since the park" (it was stopped or
	// destroyed meanwhile), "park turned off", "restored".
	return ""
}

// reportDiscarded counts and logs the guests an unpark could not give their
// memory back to.
func (m *Manager) reportDiscarded(results []ParkResult) {
	counts := map[string]int{}
	for _, r := range results {
		why := unparkDiscardedReason(r)
		if why == "" {
			continue
		}
		counts[why]++
		m.d.Log.Error("parked guest not restored; it starts cold and loses what it was running",
			"event", "guest_unpark", "guest_id", r.GuestID, "cause", why, "detail", r.Reason)
	}
	m.countDiscarded(counts)
}

// sweepImageVolumes removes image volumes with no record: a hostd that
// died between lvcreate and the record, or a record removed by hand.
func (m *Manager) sweepImageVolumes(ctx context.Context, ids []string) {
	if m.d.Park.Image == nil {
		return
	}
	have := map[string]bool{}
	for _, id := range ids {
		have[id] = true
	}
	vols, err := m.d.LVM.ListVolumes(ctx)
	if err != nil {
		return
	}
	for _, v := range vols {
		// park.LVName's prefix, which stays `frz-` on purpose (I-1002):
		// this is the match that would silently stop finding leftovers.
		id, ok := strings.CutPrefix(v, "frz-")
		if !ok || have[id] || strings.HasPrefix(id, restImagePrefix) {
			// frz-rst-<id> is a frozen guest's rest save, which its own
			// records claim (settleRestSaves, DECISIONS I-1818).
			continue
		}
		m.discardImage(ctx, id, "no record")
	}
}

// ReasonUnparkVMEnded is an unpark's reason for an image whose VM ended
// under its park: there is nothing to resume and no whole image.
const ReasonUnparkVMEnded = "the VM ended under the park"

// unparkPrep is an image that passed its checks, with its key unwrapped.
type unparkPrep struct {
	g     *state.Guest
	rec   *park.Record
	key   []byte
	start time.Time
	// phases are the preparation's timings (activate, fingerprint,
	// unwrap), logged with the restore's so the whole unpark is accounted
	// for: on the Mac the restore's own phases summed to 1.3 s of a 7.8 s
	// unpark, and nothing named the rest (research doc §9).
	phases []any
}

// prepareUnpark checks one image and unwraps its key (uctx bounds the
// unwrap). It returns the prep for a restore, or nil and the image's
// result when it was discarded or kept.
func (m *Manager) prepareUnpark(ctx, uctx context.Context, id string) (*unparkPrep, ParkResult) {
	start := m.d.Now()
	t0 := start
	var phases []any
	phase := func(name string) {
		now := m.d.Now()
		phases = append(phases, name+"_ms", now.Sub(t0).Milliseconds())
		t0 = now
	}
	res := ParkResult{GuestID: id, Outcome: "discarded"}
	fc := m.fcfg()
	rec, err := m.records().Get(id)
	if err != nil || rec == nil {
		m.discardImage(ctx, id, "record unreadable")
		res.Reason = "record unreadable"
		return nil, res
	}
	discard := func(why string) (*unparkPrep, ParkResult) {
		if m.keptForNextHostd(ctx, &res) {
			return nil, res
		}
		m.discardImage(ctx, id, why)
		res.Reason = why
		res.Ms = m.d.Now().Sub(start).Milliseconds()
		return nil, res
	}
	g, gerr := m.getGuest(id)
	// A guest whose hypervisor still runs was never parked to the end: hostd
	// stopped mid-park (crash, OOM, a switch restarting it), or a
	// snapshot failed and the resume did not take. Its VM may be paused,
	// and its hypervisor may still be writing the image. A VM a snapshot
	// has been taken of must not simply be resumed: its virtio-fs stops
	// answering (Cloud Hypervisor 53 with virtiofsd 1.14, host-stg-01
	// 2026-10-12: every program run from /nix/store hung until the guest
	// was restored from an image). So once the hypervisor answers and the
	// VM is paused, its park is done again from the start of the
	// snapshot and the guest restored below. Only when that cannot be
	// done is it resumed; the image is removed once the guest runs, and
	// otherwise kept with its record for the next start to try again.
	reparked := gerr == nil && m.restoresParks() && m.reparkPaused(ctx, g, rec)
	if a, aerr := m.d.Systemd.IsActive(ctx, GuestUnit(id)); aerr != nil {
		if m.keptForNextHostd(ctx, &res) {
			return nil, res
		}
		res.Outcome, res.Reason = "skipped", "unit status unreadable; image kept"
		res.Ms = m.d.Now().Sub(start).Milliseconds()
		return nil, res
	} else if a && !reparked {
		sock := ch.APISocket(m.guestDir(id))
		if !m.resumeAfterFailedSnapshot(ctx, g, sock, time.Time{}) {
			if m.endIfVMEnded(ctx, g, sock) {
				// Nothing is left to resume or restore: a record kept
				// here was taken for a park by every later one (ENG-396).
				return discard(ReasonUnparkVMEnded)
			}
			res.Outcome, res.Reason = "skipped", "guest still paused; image kept"
			res.Ms = m.d.Now().Sub(start).Milliseconds()
			return nil, res
		}
		return discard("guest already running")
	}
	if gerr == nil && rec.State == park.StateWritten && m.restoresParks() {
		if why := m.finishWrittenImage(ctx, g, rec); why != "" {
			return discard(why)
		}
	}
	switch {
	case gerr != nil:
		return discard("guest no longer on this host")
	case !m.restoresParks():
		return discard("park turned off")
	case rec.State != park.StateComplete:
		return discard("image incomplete")
	case m.d.Now().Sub(rec.DoneAt) > fc.MaxAge:
		return discard("image older than the restore window")
	case g.State != StateRunning:
		// Anything that ran on the guest since (stop, start, destroy,
		// restore) went through a state that is not running.
		return discard("guest state changed since the park")
	case rec.Fingerprint == "":
		return discard("no volume fingerprint")
	}
	why, serr := m.imageStale(ctx, g, rec, phase)
	for try := 0; serr != nil && try < 2 && ctx.Err() == nil; try++ {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
		why, serr = m.imageStale(ctx, g, rec, phase)
	}
	if serr != nil {
		m.log(g).Warn("image not checked", "event", "guest_unpark", "err", serr.Error())
		why = volumeUnavailable
	}
	if why != "" {
		return discard(why)
	}
	if _, ok := m.d.CH.(ch.Parker); !ok {
		return discard("hypervisor client cannot restore")
	}
	key, err := m.unwrapWithRetry(uctx, rec)
	if err != nil {
		m.log(g).Warn("image key not unwrapped", "event", "guest_unpark", "err", err.Error())
		return discard("image key unavailable")
	}
	if park.KeyCheck(key) != rec.KeyCheck {
		park.Wipe(key)
		return discard("image key does not match")
	}
	phase("unwrap")
	return &unparkPrep{g: g, rec: rec, key: key, start: start, phases: phases}, ParkResult{}
}

// staleHypervisor is imageStale's word for a save a newer hypervisor
// wrote than this host now has.
const staleHypervisor = "written by a newer hypervisor"

// saveVersion is the version of the hypervisor that is about to write g's
// save, for its record.
func (m *Manager) saveVersion(ctx context.Context, g *state.Guest, sock string) string {
	vctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	v, err := m.d.CH.RunningVersion(vctx, sock)
	if err != nil {
		// Unknown is written as the installed one, and never left out: a
		// record with no version reads as the oldest.
		m.log(g).Warn("the running hypervisor did not say its version", "event", "guest_resting", "err", err.Error())
		v, _ = m.d.CH.Version(ctx)
	}
	return v
}

// opensSave reports whether the hypervisor this host starts reads rec's
// save (DECISIONS I-2695).
func (m *Manager) opensSave(ctx context.Context, rec *park.Record) bool {
	v, err := m.d.CH.Version(ctx)
	return err != nil || v == "" || ch.Opens(v, rec.Hypervisor)
}

// imageStale is the check a memory image passes before it is restored
// into a guest, shared by the park's restore and a frozen guest's thaw
// (DECISIONS I-1818): the guest's closure, base, base image, class and
// volume size are what they were when the image was written, the
// hypervisor reads the version that wrote it, and the guest's volume is there with
// the fingerprint the image recorded (an empty one is not checked; the
// park refuses that before). It returns why the image cannot be used, or
// "". phase, when not nil, is told "activate" and "fingerprint".
//
// An error is a check that gave no answer, which says nothing of the image.
func (m *Manager) imageStale(ctx context.Context, g *state.Guest, rec *park.Record, phase func(string)) (string, error) {
	if phase == nil {
		phase = func(string) {}
	}
	id := g.GuestID
	switch {
	case rec.Closure != g.SystemClosure:
		return "closure changed since the park", nil
	case rec.BaseVersion != g.BaseVersion:
		return "base changed since the park", nil
	case isErofs(g) && (m.d.Images == nil || !m.d.Images.Has(g.BaseVersion)):
		// The hypervisor's image names the bundle's files; without them
		// the restore cannot open its disks (I-1480).
		return "base image missing since the park", nil
	case rec.Class != g.Class:
		return "class changed since the park", nil
	case rec.VolumeBytes != g.VolumeBytes:
		return "volume resized since the park", nil
	}
	if !m.opensSave(ctx, rec) {
		return staleHypervisor, nil
	}
	if ok, err := m.d.LVM.VolumeExists(ctx, VolumeName(id)); err != nil {
		return "", err
	} else if !ok {
		return volumeUnavailable, nil
	}
	if err := m.d.LVM.Activate(ctx, VolumeName(id)); err != nil {
		return "", err
	}
	phase("activate")
	if rec.Fingerprint != "" {
		if m.d.Park.Fingerprint == nil {
			return "no volume fingerprint", nil
		}
		if fp, err := m.d.Park.Fingerprint(m.d.LVM.DevPath(VolumeName(id))); err != nil {
			return "", err
		} else if fp != rec.Fingerprint {
			return "guest volume changed since the park", nil
		}
		phase("fingerprint")
	}
	return "", nil
}

const volumeUnavailable = "guest volume unavailable"

// reparkPaused finishes the park of a guest whose hypervisor outlived
// hostd mid-park with the VM paused: it snapshots again into the image
// still mounted from that park, stops the hypervisor and completes the
// record, so the guest is restored from the image rather than resumed. It
// reports whether it did; false leaves the guest to the resume.
func (m *Manager) reparkPaused(ctx context.Context, g *state.Guest, rec *park.Record) bool {
	id := g.GuestID
	if a, _ := m.d.Systemd.IsActive(ctx, GuestUnit(id)); !a {
		return false
	}
	fz, ok := m.d.CH.(ch.Parker)
	if !ok {
		return false
	}
	// The image is still mounted only in the boot that made it.
	if fi, err := os.Stat(m.snapDir(id)); err != nil || !fi.IsDir() {
		return false
	}
	sock := ch.APISocket(m.guestDir(id))
	// A hypervisor mid-snapshot answers nothing until it is done.
	deadline := m.d.Now().Add(m.fcfg().ResumeWait)
	paused := false
	for m.d.Now().Before(deadline) {
		ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
		info, err := m.d.CH.Info(ictx, sock)
		cancel()
		if err == nil {
			paused = strings.Contains(string(info), `"Paused"`)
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
	if err := os.RemoveAll(m.snapDir(id)); err != nil {
		return false
	}
	if err := ensureDir(m.snapDir(id), 0o700, uid, gid); err != nil {
		return false
	}
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
	err = fz.Snapshot(sctx, sock, m.snapDir(id))
	scancel()
	if err != nil {
		if !isGPUActiveSaveErr(err) {
			m.saveFailed(ctx)
		}
		m.log(g).Warn("snapshot after a park cut short failed", "event", "guest_unpark", "err", err.Error())
		return false
	}
	if err := syncDir(m.snapDir(id)); err != nil {
		return false
	}
	rec.State = park.StateWritten
	if err := m.records().Put(rec); err != nil {
		return false
	}
	if mon := m.removeMonitor(id); mon != nil {
		mon.stop()
	}
	_ = m.d.CH.Shutdown(ctx, sock)
	wctx, wcancel := context.WithTimeout(ctx, 3*time.Second)
	if err := m.d.Systemd.WaitInactive(wctx, GuestUnit(id)); err != nil {
		_ = m.d.Systemd.Kill(ctx, GuestUnit(id))
	}
	wcancel()
	m.log(g).Info("paused guest parked again after hostd restarted", "event", "guest_unpark")
	return true
}

// finishWrittenImage does what a park killed after its snapshot did
// not: the hypervisor is gone (checked by the caller), so the guest's
// leftovers go, the volume is fingerprinted (nothing wrote to it since the
// pause), the image is closed and the record marked complete. It returns
// why the image cannot be used, or "".
func (m *Manager) finishWrittenImage(ctx context.Context, g *state.Guest, rec *park.Record) string {
	id := g.GuestID
	m.teardown(ctx, g)
	if rec.ImageBytes == 0 {
		rec.ImageBytes = m.imageBytes(m.snapDir(id))
	}
	if err := m.d.Park.Image.Close(ctx, id, m.imageMount(id)); err != nil {
		m.log(g).Warn("image not closed", "event", "guest_unpark", "err", err.Error())
		return "image not closed"
	}
	if m.d.Park.Fingerprint == nil {
		return "no volume fingerprint"
	}
	if err := m.d.LVM.Activate(ctx, VolumeName(id)); err != nil {
		return "guest volume unavailable"
	}
	fp, err := m.d.Park.Fingerprint(m.d.LVM.DevPath(VolumeName(id)))
	if err != nil {
		return "no volume fingerprint"
	}
	rec.Fingerprint = fp
	rec.State, rec.DoneAt = park.StateComplete, m.d.Now().UTC()
	if err := m.records().Put(rec); err != nil {
		return "record not written"
	}
	m.log(g).Info("park finished after hostd restarted", "event", "guest_unpark")
	return ""
}

// syncDir flushes the filesystem holding dir (syncfs).
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only handle
	return syncfs(f)
}

// keptForNextHostd reports whether hostd is being stopped: whatever failed
// then failed for that, and the next hostd restores the image (I-2733).
func (m *Manager) keptForNextHostd(ctx context.Context, res *ParkResult) bool {
	if ctx.Err() == nil {
		return false
	}
	res.Outcome, res.Reason = "skipped", "hostd is stopping; image kept"
	return true
}

// unparkGuest restores one checked image, or discards it.
func (m *Manager) unparkGuest(ctx context.Context, p *unparkPrep) ParkResult {
	g, rec, id := p.g, p.rec, p.g.GuestID
	res := ParkResult{GuestID: id, Outcome: "discarded"}
	discard := func(why string) ParkResult {
		if m.keptForNextHostd(ctx, &res) {
			return res
		}
		m.discardImage(ctx, id, why)
		res.Reason = why
		res.Ms = m.d.Now().Sub(p.start).Milliseconds()
		return res
	}
	t0 := m.d.Now()
	phases := p.phases
	phase := func(name string) {
		now := m.d.Now()
		phases = append(phases, name+"_ms", now.Sub(t0).Milliseconds())
		t0 = now
	}
	if err := m.d.Park.Image.Open(ctx, id, p.key, m.imageMount(id), rec.FS); err != nil {
		m.log(g).Warn("image not opened", "event", "guest_unpark", "err", err.Error())
		return discard("image volume not opened")
	}
	phase("image_open")
	if err := m.restoreGuest(ctx, g, rec); err != nil {
		if m.keptForNextHostd(ctx, &res) {
			return res // its hypervisor too: the next hostd settles both (prepareUnpark)
		}
		m.teardown(context.WithoutCancel(ctx), g)
		m.saveFailed(ctx)
		if cr := m.d.Park.CanRestore; cr != nil && !cr(ctx) {
			// A Mac whose session locked after it was read: VZ refuses the
			// save file until the unlock (I-1662). The image is as good as
			// one never tried, so it is held for RestoreHeld like one, and
			// the machine keeps its memory (vz_test.go).
			if err := m.d.Park.Image.Close(ctx, id, m.imageMount(id)); err != nil {
				m.log(g).Warn("image not closed after a refused restore", "event", "guest_unpark", "err", err.Error())
			}
			m.mu.Lock()
			if m.held == nil {
				m.held = map[string]bool{}
			}
			m.held[id] = true
			m.mu.Unlock()
			m.log(g).Warn("restore refused while the session cannot restore; held until it can", "event", "guest_unpark", "err", err.Error())
			res.Outcome, res.Reason = "held", ReasonHeldForUnlock
			res.Ms = m.d.Now().Sub(p.start).Milliseconds()
			return res
		}
		m.log(g).Warn("restore failed; the guest starts cold", "event", "guest_unpark", "err", err.Error())
		return discard("restore failed")
	}
	phase("restore")
	m.discardImage(ctx, id, "restored")
	phase("discard")
	m.zeroRestored(id)
	res.OK, res.Outcome, res.Reason = true, "unparked", ""
	res.Ms = m.d.Now().Sub(p.start).Milliseconds()
	m.log(g).Info("guest restored from its parked image", append([]any{"event", "guest_unpark", "class", g.Class,
		"duration_ms", res.Ms, "parked_s", int64(m.d.Now().Sub(rec.DoneAt).Seconds()), "image_bytes", rec.ImageBytes}, phases...)...)
	return res
}

func (m *Manager) unwrapWithRetry(ctx context.Context, rec *park.Record) ([]byte, error) {
	uctx := park.WithUnwrapAudit(ctx, rec.GuestID, park.UnwrapReasonUnpark)
	var last error
	for {
		k, err := m.d.Park.Sealer.Unwrap(uctx, rec.WrappedKey, rec.KeyID)
		if err == nil {
			return k, nil
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, errors.Join(last, ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
}

// restoreGuest brings back the hypervisor's surroundings as boot does
// (tap, rules, shape, the store share, the login share), starts the
// hypervisor from the image, resumes the VM and waits for guestd.
func (m *Manager) restoreGuest(ctx context.Context, g *state.Guest, rec *park.Record) error {
	fc := m.fcfg()
	dir := m.guestDir(g.GuestID)
	// Phase timings, so a slow restore says which part was slow; they are
	// durations and ids only (OBSERVABILITY.md).
	t0 := m.d.Now()
	phases := make([]any, 0, 12)
	phase := func(name string) {
		now := m.d.Now()
		phases = append(phases, name+"_ms", now.Sub(t0).Milliseconds())
		t0 = now
	}
	if err := m.restoreSurroundings(ctx, g, rec.AuthShare, phase); err != nil {
		return err
	}
	props := GuestUnitProps(m.classOf(g.Class), m.cfg.GuestUser, m.cfg.GuestsDir, dir, m.d.LVM.DevPath(VolumeName(g.GuestID)), m.unitBundle(g))
	argv := ch.RestoreArgs(dir, m.snapDir(g.GuestID))
	if m.d.FileVolumes {
		// A Mac: the save file is read ahead beside VZ's restore, as a
		// rest save's is (restsave.go, I-1682). Linux reads its image as
		// it always has.
		readAhead(m.snapDir(g.GuestID))
	}
	if err := m.d.Systemd.Run(ctx, GuestUnit(g.GuestID), props, argv); err != nil {
		return fmt.Errorf("hypervisor: %w", err)
	}
	sock := ch.APISocket(dir)
	rctx, rcancel := context.WithTimeout(ctx, fc.RestoreTimeout+atRate(rec.ImageBytes, fc.WriteRate))
	defer rcancel()
	for {
		if _, err := m.d.CH.Info(rctx, sock); err == nil {
			break
		}
		if a, aerr := m.d.Systemd.IsActive(rctx, GuestUnit(g.GuestID)); aerr == nil && !a {
			return errors.New("hypervisor exited during the restore")
		}
		select {
		case <-rctx.Done():
			return errors.New("restore did not finish in time")
		case <-time.After(20 * time.Millisecond):
		}
	}
	phase("image_read")
	// The image has been read into the guest's memory: close it now, so
	// its key leaves the kernel before the guest runs again.
	if err := m.d.Park.Image.Close(ctx, g.GuestID, m.imageMount(g.GuestID)); err != nil {
		m.log(g).Warn("image not closed after the restore", "event", "guest_unpark", "err", err.Error())
	}
	if err := m.lettingGo(g.GuestID); err != nil {
		return err
	}
	if err := m.d.CH.Resume(ctx, sock); err != nil {
		return fmt.Errorf("resume: %w", err)
	}
	phase("resume")
	mon := m.startMonitor(g)
	sess, err := mon.waitReady(rctx, fc.RestoreTimeout)
	if err != nil {
		mon.stop()
		m.removeMonitor(g.GuestID)
		return fmt.Errorf("guestd after the resume: %w", err)
	}
	// The guest's clock stopped with it; set it to the host's (I-233 saw it
	// 10 s behind after a short park; after a host restart it is minutes).
	now := m.d.Now()
	sec := strconv.FormatFloat(float64(now.UnixNano())/1e9, 'f', 6, 64)
	if r, err := sess.Exec(ctx, []string{"date", "-u", "-s", "@" + sec}, 10, ""); err != nil || r.ExitCode != 0 {
		m.log(g).Warn("guest clock not set after the restore", "event", "guest_unpark")
	}
	m.nudge(g, sess, nudgeUnpark)
	m.rebindAuthShare(ctx, g, sess)
	phase("guestd")
	m.log(g).Info("restore phases", append([]any{"event", "guest_unpark"}, phases...)...)
	m.markGood(g, g.SystemClosure)
	if err := m.setState(g, StateRunning, "restored from a parked image"); err != nil {
		return err
	}
	return nil
}

// restoreSurroundings brings back what a guest's hypervisor needs around
// it before a restore, as boot makes it: the guest directory, the tap,
// its rules and shape, the store share and view, and the login share when
// the image has one; stale sockets go. The park's restore and a frozen
// guest's thaw (restfreeze.go) share it.
func (m *Manager) restoreSurroundings(ctx context.Context, g *state.Guest, authShare bool, phase func(string)) error {
	dir := m.guestDir(g.GuestID)
	if err := m.prepareGuestDir(dir); err != nil {
		return err
	}
	return m.restoreSurroundingsPrepared(ctx, g, authShare, phase)
}

// restoreSurroundingsPrepared brings back everything around the hypervisor
// assuming prepareGuestDir(m.guestDir(g.GuestID)) has already run, so thawRest
// can run it concurrently with Sealer.Unwrap + Image.Open without racing on
// guestDir creation or permissions (DECISIONS I-2353).
func (m *Manager) restoreSurroundingsPrepared(ctx context.Context, g *state.Guest, authShare bool, phase func(string)) error {
	dir := m.guestDir(g.GuestID)
	if err := m.d.Net.AddTap(ctx, g.Tap); err != nil {
		return fmt.Errorf("tap: %w", err)
	}
	m.resetCursor(g.GuestID)
	// A port the park kept has its counters, and the park's final sample
	// has sent them; a new tap's start at zero.
	_, _, _ = m.advanceNet(g.GuestID, g.Tap)
	if err := m.d.Net.AddGuestRules(ctx, g.GuestID, g.IP, g.MAC, g.Tap); err != nil {
		return fmt.Errorf("guest rules: %w", err)
	}
	m.baselineEgress(ctx, g.GuestID)
	if err := m.d.Net.Shape(ctx, g.Tap, m.cfg.EgressMbit, m.cfg.DownloadMbit); err != nil {
		return fmt.Errorf("shape: %w", err)
	}
	phase("net")
	// An erofs guest has no store share or store view to bring back: its
	// root is the bundle's rootfs.erofs, a disk in the image (I-1480).
	if !isErofs(g) {
		vcfg := virtiofs.Config{SharedDir: m.cfg.StoreExport, User: m.cfg.VirtiofsUser, Group: m.cfg.VirtiofsUser, SocketGroup: m.cfg.GuestUser, Binary: m.cfg.VirtiofsBinary}
		if err := virtiofs.Start(ctx, m.d.Systemd, vcfg, g.GuestID, ch.VirtiofsSocket(dir)); err != nil {
			return fmt.Errorf("virtiofsd: %w", err)
		}
		if err := m.waitSocket(ctx, virtiofs.Unit(g.GuestID), ch.VirtiofsSocket(dir)); err != nil {
			return fmt.Errorf("virtiofsd: %w", err)
		}
		phase("virtiofsd")
		if err := m.extendView(ctx, g.GuestID, m.viewClosures(g)); err != nil {
			return fmt.Errorf("store view: %w", err)
		}
		phase("store_view")
	}
	if authShare && !m.startAuthShare(ctx, g, dir) {
		return errors.New("the login share the image has did not start")
	}
	for _, s := range []string{"ch.sock", "vsock.sock"} {
		_ = os.Remove(filepath.Join(dir, s)) // the hypervisor makes them anew; a stale one fails its bind
	}
	return nil
}

// SyncClocks sets every running guest's clock to the host's, after the
// host itself was paused (an Azure Park event): the guests were paused
// with it and their clocks fell behind by the same time.
func (m *Manager) SyncClocks(ctx context.Context) {
	if !m.lockPark(ctx) {
		return
	}
	defer m.unlockPark()
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	for _, g := range gs {
		if g.State != StateRunning {
			continue
		}
		// A resting guest cannot answer, and does not need to: its clock
		// is set by its wake (I-818), which is the only thing that lets
		// anything in it read a clock again.
		if m.restingMark(g.GuestID) != nil {
			continue
		}
		sess, serr := m.session(g.GuestID)
		if serr != nil {
			continue
		}
		sec := strconv.FormatFloat(float64(m.d.Now().UnixNano())/1e9, 'f', 6, 64)
		if r, err := sess.Exec(ctx, []string{"date", "-u", "-s", "@" + sec}, 10, ""); err != nil || r.ExitCode != 0 {
			m.log(g).Warn("guest clock not set", "event", "clock_sync")
		}
	}
}

// diskBytes is what a file holds on disk (its blocks), not its length:
// the memory file is as long as the guest's RAM and mostly holes.
func diskBytes(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Blocks) * 512
	}
	return uint64(fi.Size())
}

// isHeld reports whether a parked guest waits for CanRestore: reconcile
// leaves it as the park left it.
func (m *Manager) isHeld(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held[id]
}

// RestoreHeld restores the parked guests UnparkAll held, once CanRestore
// says they can be, through a reconcile (whose UnparkAll restores them and
// settles any it could not). It reports whether it ran.
func (m *Manager) RestoreHeld(ctx context.Context) (bool, error) {
	m.expireHeld(ctx)
	m.mu.Lock()
	n := len(m.held)
	m.mu.Unlock()
	if n == 0 || m.d.Park.CanRestore == nil || !m.d.Park.CanRestore(ctx) {
		return false, nil
	}
	m.mu.Lock()
	m.held = nil
	m.mu.Unlock()
	m.d.Log.Info("restoring held parked guests", "event", "guest_unpark", "images", n)
	err := m.Reconcile(ctx)
	if err == nil {
		m.fanOutWorkspaceSync()
	}
	return true, err
}

// HeldGuests is how many parked guests wait for CanRestore.
func (m *Manager) HeldGuests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.held)
}

// parkedAt is when r's park finished, or when it began for a record that
// has no finish time (a `written` image whose close never ran).
func parkedAt(r *park.Record) time.Time {
	if !r.DoneAt.IsZero() {
		return r.DoneAt
	}
	return r.CreatedAt
}

// heldSince is when a held guest was parked, unix seconds, or 0 when it
// is not held (I-1672).
func (m *Manager) heldSince(id string) int64 {
	if !m.isHeld(id) {
		return 0
	}
	r, err := m.records().Get(id)
	if err != nil || r == nil {
		return 0
	}
	return parkedAt(r).Unix()
}

// ReasonHeldTooLong is the stop reason of a held guest whose image passed
// the park's MaxAge without a login (I-653, I-1386): its memory is gone and
// its next start boots it.
const ReasonHeldTooLong = "parked more than 6 hours with no login; it starts fresh"

// expireHeld applies the park's age limit to held guests (I-653: an image
// is removed once read, and after six hours whether read or not; I-1386
// keeps it for a host the customer owns). A held guest's image is never
// read by a start, so without this it would wait for a login forever. Its
// image goes and the guest is stopped with ReasonHeldTooLong; the api's
// own resume window is six hours too (resume.Window), so a start is the
// user's.
func (m *Manager) expireHeld(ctx context.Context) {
	m.mu.Lock()
	ids := make([]string, 0, len(m.held))
	for id := range m.held {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	maxAge := m.fcfg().MaxAge
	for _, id := range ids {
		r, err := m.records().Get(id)
		if err != nil || r == nil || m.d.Now().Sub(parkedAt(r)) <= maxAge {
			continue
		}
		m.discardImage(ctx, id, "held past the age limit")
		m.mu.Lock()
		delete(m.held, id)
		m.mu.Unlock()
		g, gerr := m.getGuest(id)
		if gerr != nil {
			continue
		}
		m.teardown(ctx, g)
		if err := m.setState(g, StateStopped, ReasonHeldTooLong); err != nil {
			m.log(g).Warn("held guest past the age limit not stopped", "event", "guest_unpark", "err", err.Error())
			continue
		}
		m.log(g).Warn("parked guest held past the age limit; its memory is not kept", "event", "guest_unpark", "parked_s", int64(m.d.Now().Sub(parkedAt(r)).Seconds()))
	}
}

// errText is err's text, or "no answer" for none.
func errText(err error) string {
	if err == nil {
		return "no answer"
	}
	return err.Error()
}
