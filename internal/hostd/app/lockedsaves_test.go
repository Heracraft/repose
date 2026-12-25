package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/systemd"
	"github.com/heracraft/repose/internal/hostd/vzfake"
)

// lockedMac is a Mac whose screen and trial a test drives.
type lockedMac struct {
	*lockedSaves
	t      *testing.T
	now    time.Time
	tries  int
	answer error
	during func()
	open   bool
	lockID string
	short  bool
}

func newLockedMac(t *testing.T, file, on string) *lockedMac {
	m := &lockedMac{t: t, now: time.Unix(1_800_000_000, 0), lockID: "1"}
	m.lockedSaves = newLockedSaves(file, on, func() bool { return m.short }, slog.New(slog.DiscardHandler))
	m.try = func(context.Context) error {
		m.tries++
		if m.during != nil {
			m.during()
		}
		return m.answer
	}
	m.lock = func(context.Context) (bool, string) { return !m.open, m.lockID }
	return m
}

// see is the loop's look after d; a trial it starts has ended when it returns.
func (m *lockedMac) see(d time.Duration) {
	m.now = m.now.Add(d)
	m.step(context.Background(), !m.open, m.now)
	for m.running.Load() {
		time.Sleep(time.Millisecond)
	}
}

func (m *lockedMac) want(what string, tries int, works bool) {
	m.t.Helper()
	if m.tries != tries || m.works.Load() != works {
		m.t.Fatalf("%s: %d tries, works %v; want %d, %v", what, m.tries, m.works.Load(), tries, works)
	}
}

// The trial decides whether a user's machine is saved behind a locked
// screen, and on a Mac that cannot, such a save ends the machine: it runs
// only when the lock has settled, a failure changes nothing, and a pass
// holds for that build of macOS and that launcher alone.
func TestALockedMacSavesOnlyAfterItsTrial(t *testing.T) {
	file := filepath.Join(t.TempDir(), "locked-saves")
	m := newLockedMac(t, file, "26C91 a")
	m.answer = errors.New("permission denied")
	m.open = true
	m.see(time.Hour)
	m.open = false
	m.see(time.Second)
	m.see(12 * time.Second)
	m.want("the key may still be there", 0, false)
	m.short = true
	m.see(lockSettle)
	m.want("short of memory", 0, false)
	m.short = false
	m.see(lockProbeRetry)
	m.want("a failed trial", 1, false)
	m.answer = nil
	m.see(2 * lockProbeRetry)
	m.want("a passed trial", 2, true)
	if !newLockedMac(t, file, "26C91 a").works.Load() {
		t.Fatal("a restart of hostd forgot the trial")
	}
	for _, on := range []string{"27A1 a", "26C91 b", ""} {
		if newLockedMac(t, file, on).works.Load() {
			t.Fatalf("the trial of 26C91 a is taken for %q", on)
		}
	}
}

// Somebody at the Mac during the trial: it shows nothing (review of PR 226).
func TestATrialTheUserUnlockedShowsNothing(t *testing.T) {
	for what, during := range map[string]func(m *lockedMac){
		"unlocked at its end":          func(m *lockedMac) { m.open = true },
		"unlocked and locked again":    func(m *lockedMac) { m.lockID = "2" },
		"the loop saw the open screen": func(m *lockedMac) { m.unlocks.Add(1) },
	} {
		file := filepath.Join(t.TempDir(), "locked-saves")
		m := newLockedMac(t, file, "26C91 a")
		m.during = func() { during(m) }
		m.see(time.Second)
		m.see(lockSettle)
		m.want(what, 1, false)
		if newLockedMac(t, file, "26C91 a").works.Load() {
			t.Fatalf("%s: kept on disk", what)
		}
	}
}

func TestAMacThatCannotIsAskedLessAndLess(t *testing.T) {
	m := newLockedMac(t, filepath.Join(t.TempDir(), "locked-saves"), "24G90 a")
	m.answer = errors.New("permission denied")
	for range 24 * 60 {
		m.see(time.Minute)
	}
	if m.tries > 8 {
		t.Fatalf("%d trials in a day behind the lock", m.tries)
	}
}

// A machine that was lost, or whose save did not open, behind the lock
// after a trial that passed: nothing is saved there again.
func TestAMachinesFailureTakesTheTrialBack(t *testing.T) {
	file := filepath.Join(t.TempDir(), "locked-saves")
	m := newLockedMac(t, file, "26C91 a")
	m.see(time.Second)
	m.see(lockSettle)
	m.want("passed", 1, true)
	m.failed(false)
	m.want("a failure with the screen open says nothing about the lock", 1, true)
	m.failed(true)
	for _, m := range []*lockedMac{m, newLockedMac(t, file, "26C91 a")} {
		n := m.tries
		m.see(time.Second)
		m.see(48 * time.Hour)
		m.want("refuted", n, false)
	}
	if newLockedMac(t, file, "27A1 a").refuted.Load() {
		t.Fatal("a new macOS is not tried")
	}
}

func TestLockProbeAgainstBothKindsOfMac(t *testing.T) {
	images := t.TempDir()
	sd := systemd.NewFake()
	vz := vzfake.New()
	defer vz.Close()
	vz.OnExit = func(_ string, code int) { sd.Exit(lockProbeUnit, code) }
	sd.OnRun = func(_ string, argv []string) error { return vz.Start(argv) }
	p := lockProbe{dir: filepath.Join(images, "p"), images: images, units: sd, ch: &ch.HTTP{}, own: func(string) error { return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.run(ctx); !errors.Is(err, errNoProbeKernel) {
		t.Fatalf("no base image: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(images, "v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(images, "v1", "vmlinuz"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, locks := range []bool{false, true} { // the fake refuses under a lock, as macOS 15 does
		vz.SetLocked(locks)
		if err := p.run(ctx); (err != nil) != locks {
			t.Fatalf("a Mac that refuses %v: %v", locks, err)
		}
		if _, err := os.Stat(p.dir); !os.IsNotExist(err) {
			t.Fatal("the trial left its files")
		}
		if a, _ := sd.IsActive(ctx, lockProbeUnit); a {
			t.Fatal("the trial's VM still runs")
		}
	}
}

// launchd opens a job's log as the user and ends the job where it cannot:
// on the owner's Mac mini each trial of an installed hostd, which is root's,
// failed for that within 0.2 s, and its lab build as the user passed.
func TestEachVMsLogIsWhereItsUserReaches(t *testing.T) {
	for unit, want := range map[string]string{
		lockProbeUnit:    "/s/lock-probe/vm.log",
		"guest@g1":       "/g/g1/vm.log",
		"guest@../etc":   "",
		"something else": "",
	} {
		if got := vmLog("/g", "/s/lock-probe", unit); got != want {
			t.Errorf("%s logs to %q, want %q", unit, got, want)
		}
	}
}
