package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/hostd/ch"
)

// Saves with the screen locked (DECISIONS I-2700). VZ encrypts each save
// with a key macOS keeps for the user. On macOS 15.8 that key was out of
// reach once the screen had been locked for some seconds: a restore was
// refused and a save ended the VM (I-1662, I-1682). On 27.3.1 both work.
// Nothing Apple documents says since when, or on which Macs, and a wrong
// guess ends a user's machine, so hostd tries it with a VM of its own that
// boots a bare kernel: saved, ended, restored and resumed while the screen
// is locked. What it finds holds for that build of macOS and that VM
// launcher and is kept across restarts of hostd: an update of either is
// tried anew. Until then, and where it fails, a locked Mac saves and
// restores nothing, as before.

const (
	// lockProbeUnit is the trial VM's unit, which no guest's name matches.
	lockProbeUnit = "lock-probe"
	// lockSettle is how long the screen has been locked before the trial:
	// macOS 15.8 still handed the key out 7.6 s after the lock and no
	// longer after 11.4 (I-1682), and a trial inside that would lie.
	lockSettle = time.Minute
	// lockProbeRetry is how long after a trial that failed, or that a Mac
	// short of memory put off, the next one may run. Each failure doubles
	// it, up to lockProbeMost: a Mac that cannot do it is not asked 144
	// times a day.
	lockProbeRetry = 10 * time.Minute
	lockProbeMost  = 24 * time.Hour
)

// errNoProbeKernel is a trial with no kernel on the host yet.
var errNoProbeKernel = errors.New("no base image on this Mac yet")

// lockedSaves is what this Mac is known to do with its screen locked.
type lockedSaves struct {
	// file holds what a trial passed on; on is the same of today, ""
	// when it cannot be read, which tries nothing (savesOn).
	file, on string
	try      func(ctx context.Context) error
	// lock reads the screen now: whether it is locked, and which lock it
	// is, so that one unlocked and locked again is not taken for the same.
	lock func(ctx context.Context) (locked bool, id string)
	// tight says macOS is short of memory: the trial waits.
	tight func() bool
	log   *slog.Logger

	works atomic.Bool
	// refuted is a trial that passed and a machine's save or restore that
	// then failed: nothing is tried again on this macOS and launcher.
	refuted atomic.Bool
	// The loop's own: since when the screen is locked, when the next
	// trial may run and how long the one after waits, and whether one runs.
	since, next time.Time
	wait        atomic.Int64
	running     atomic.Bool
	// unlocks counts the times the loop saw the screen open.
	unlocks atomic.Int64
}

func newLockedSaves(file, on string, tight func() bool, log *slog.Logger) *lockedSaves {
	l := &lockedSaves{file: file, on: on, tight: tight, log: log}
	b, _ := os.ReadFile(file) // none: nothing is known
	was := strings.TrimSpace(string(b))
	l.works.Store(on != "" && was == on)
	l.refuted.Store(on != "" && was == refutedPrefix+on)
	return l
}

const refutedPrefix = "refuted "

func (l *lockedSaves) keep(s string) {
	if err := os.WriteFile(l.file, []byte(s+"\n"), 0o600); err != nil {
		l.log.Warn("the locked screen's trial is not kept", "event", "locked_saves", "err", err.Error())
	}
}

// step is one look of the loop: locked is whether the user is logged in at
// the Mac with the screen locked.
func (l *lockedSaves) step(ctx context.Context, locked bool, now time.Time) {
	if !locked {
		l.since = time.Time{}
		l.unlocks.Add(1)
		return
	}
	if l.since.IsZero() {
		l.since = now
		if t := now.Add(lockSettle); t.After(l.next) {
			l.next = t
		}
	}
	if l.works.Load() || l.refuted.Load() || l.on == "" || now.Before(l.next) || l.running.Load() {
		return
	}
	wait := max(time.Duration(l.wait.Load()), lockProbeRetry)
	l.next = now.Add(wait)
	if l.tight() {
		return
	}
	l.running.Store(true)
	go func() {
		defer l.running.Store(false)
		l.trial(ctx, wait)
	}()
}

// trial runs the trial and keeps what it shows. It shows nothing unless
// the screen was locked from before it began until after it ended: a Mac
// unlocked meanwhile saves and restores whatever it does behind a lock.
func (l *lockedSaves) trial(ctx context.Context, wait time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	unlocks := l.unlocks.Load()
	before, id := l.lock(ctx)
	if !before {
		return
	}
	t0 := time.Now()
	err := l.try(ctx)
	took := time.Since(t0).Milliseconds()
	after, idAfter := l.lock(ctx)
	switch {
	case !after || idAfter != id || l.unlocks.Load() != unlocks:
		l.log.Info("the screen was unlocked during the trial, which shows nothing", "event", "locked_saves", "took_ms", took)
		return
	case err != nil:
		if !errors.Is(err, errNoProbeKernel) {
			l.wait.Store(int64(min(2*wait, lockProbeMost)))
		}
		l.log.Info("machines are not saved while the screen is locked", "event", "locked_saves", "works", false, "took_ms", took, "err", err.Error())
		return
	}
	l.keep(l.on)
	l.works.Store(true)
	l.log.Info("machines are saved while the screen is locked too", "event", "locked_saves", "works", true, "took_ms", took)
}

// failed takes the finding back: a machine's save or its restore did not
// work with the screen locked. A save that would not open is then kept for
// the unlock, as on a Mac that was never tried (guest.ErrLockedRestore).
func (l *lockedSaves) failed(locked bool) {
	if !locked || !l.works.Swap(false) {
		return
	}
	l.log.Error("a machine could not be saved or restored with the screen locked; none is saved until the unlock", "event", "locked_saves", "works", false)
	l.refuted.Store(true)
	l.keep(refutedPrefix + l.on)
}

// probeUnits is what the trial needs of launchd.
type probeUnits interface {
	Run(ctx context.Context, unit string, props []string, argv []string) error
	Stop(ctx context.Context, unit string) error
	IsActive(ctx context.Context, unit string) (bool, error)
	WaitInactive(ctx context.Context, unit string) error
}

// lockProbe runs the trial in dir, which it makes and removes. images is
// where the base images are; own gives a file to the user the VMs run as.
type lockProbe struct {
	dir, images string
	units       probeUnits
	ch          interface {
		ch.Client
		ch.Parker
	}
	own func(path string) error
}

// vmLog is where a VM's launchd job logs: a place its user reaches, or
// launchd ends the job before the launcher runs. "" is launchd's own
// directory, which under a root hostd is not one.
func vmLog(guestsDir, probeDir, unit string) string {
	if unit == lockProbeUnit {
		return filepath.Join(probeDir, "vm.log")
	}
	if id, ok := strings.CutPrefix(unit, "guest@"); ok && id != "" && !strings.ContainsAny(id, "/.") {
		return filepath.Join(guestsDir, id, "vm.log")
	}
	return ""
}

func (p lockProbe) run(ctx context.Context) error {
	kernels, _ := filepath.Glob(filepath.Join(p.images, "*", "vmlinuz")) // the pattern is well formed
	if len(kernels) == 0 {
		return errNoProbeKernel
	}
	kernel := kernels[len(kernels)-1]
	p.end(ctx)
	defer p.end(context.WithoutCancel(ctx))
	save := filepath.Join(p.dir, "save")
	for _, d := range []string{p.dir, save} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := p.own(d); err != nil {
			return err
		}
	}
	// The VM's one NIC ends in a socket nobody reads. Its address is named:
	// VZ restores only into the same devices, and would pick a new one.
	port := filepath.Join(p.dir, "probe.sock")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: port, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := p.own(port); err != nil {
		return err
	}
	sock := ch.APISocket(p.dir)
	if err := p.units.Run(ctx, lockProbeUnit, nil, []string{"cloud-hypervisor", "--api-socket", sock,
		"--kernel", kernel, "--initramfs", filepath.Join(filepath.Dir(kernel), "initramfs.img"),
		"--cmdline", "console=hvc0", "--cpus", "boot=1", "--memory", "size=512M", "--net", "tap=probe,mac=52:54:00:00:00:01"}); err != nil {
		return err
	}
	if err := p.reach(ctx, sock, ch.StateRunning); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	if err := p.ch.Pause(ctx, sock); err != nil {
		return fmt.Errorf("pause: %w", err)
	}
	if err := p.ch.Snapshot(ctx, sock, save); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	_ = p.ch.Shutdown(ctx, sock) // the wait below says whether it ended
	if err := p.units.WaitInactive(ctx, lockProbeUnit); err != nil {
		return fmt.Errorf("end: %w", err)
	}
	_ = os.Remove(sock) // the launcher makes it anew
	if err := p.units.Run(ctx, lockProbeUnit, nil, ch.RestoreArgs(p.dir, save)); err != nil {
		return err
	}
	if err := p.reach(ctx, sock, ch.StatePaused); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err := p.ch.Resume(ctx, sock); err != nil {
		return fmt.Errorf("resume: %w", err)
	}
	return nil
}

// reach waits for the trial VM to be in state.
func (p lockProbe) reach(ctx context.Context, sock, state string) error {
	for {
		if info, err := p.ch.Info(ctx, sock); err == nil && ch.VMState(info) == state {
			return nil
		}
		if a, _ := p.units.IsActive(ctx, lockProbeUnit); !a {
			return errors.New("the trial VM ended")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// end removes the trial's VM and files, a killed trial's too.
func (p lockProbe) end(ctx context.Context) {
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = p.units.Stop(sctx, lockProbeUnit) // the next trial clears what is left
	_ = os.RemoveAll(p.dir)
}
