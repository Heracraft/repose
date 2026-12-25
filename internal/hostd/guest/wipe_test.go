package guest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// macHarness is an owned 16 GiB host that wipes and reads macOS's
// pressure, as adaptMac sets it. wipes records each wipe's arguments:
// held, least, leave, drop, reset.
type macHarness struct {
	*ownedHarness
	now     time.Time
	mu      sync.Mutex
	wipes   [][]string
	onWipe  func()
	level   atomic.Int64
	swapped atomic.Uint64
	use     atomic.Uint64
}

func newMacHarness(t *testing.T) *macHarness {
	t.Helper()
	h := &macHarness{now: time.Unix(1_800_000_000, 0)}
	h.ownedHarness = newOwnedHarnessWith(t, func(c *Config) { c.WipeFreed, c.FreePageReporting = true, false })
	h.level.Store(1)
	h.use.Store(1 << 30)
	h.m.d.MemPressure = func() (int, uint64, uint64, error) {
		if h.memErr.Load() {
			return 0, 0, 0, errors.New("unreadable")
		}
		return int(h.level.Load()), h.swapped.Load(), 14 << 30, nil
	}
	h.m.d.HeldBytes = func(context.Context, string) (uint64, bool) { return 5 << 30, true }
	h.gopts.OnSample = func() *guestdv1.SampleResult {
		return &guestdv1.SampleResult{Signals: &hostdv1.GuestSignals{GuestdOk: true}, MemUsedBytes: h.use.Load()}
	}
	h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if len(argv) < 8 || argv[3] != "repose-wipe" {
			return nil
		}
		h.mu.Lock()
		h.wipes = append(h.wipes, argv[4:])
		f := h.onWipe
		h.mu.Unlock()
		if f != nil {
			f()
		}
		return &guestdv1.ExecResult{Stdout: []byte("3000 3000\n")}
	}
	h.clock.Store(h.now.UnixNano())
	return h
}

func (h *macHarness) pass(d time.Duration) {
	h.now = h.now.Add(d)
	h.clock.Store(h.now.UnixNano())
}

// wiped waits for n wipes in all and returns the last one's arguments.
func (h *macHarness) wiped(n int) []string {
	h.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		got := slices.Clone(h.wipes)
		h.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) {
			time.Sleep(50 * time.Millisecond)
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.wipes) != n {
				h.t.Fatalf("%d wipes, want %d: %v", len(h.wipes), n, h.wipes)
			}
			if n == 0 {
				return nil
			}
			return h.wipes[n-1]
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The script on this machine, asked for more than it can have: it must
// parse, read /proc and write nothing.
func TestWipeScriptLeavesAloneWhatIsNotWorthIt(t *testing.T) {
	out, err := exec.Command("/bin/sh", "-c", wipeScript, "repose-wipe", "1", "999999999", "512", "0").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "0 0" {
		t.Fatalf("%q, %v", out, err)
	}
}

func TestAMacWipesBeforeAPause(t *testing.T) {
	h := newMacHarness(t)
	h.create(gid1)
	h.pauseOK(gid1)
	// Held is the VM's 5 GiB less what the VM takes for itself.
	if a := h.wiped(1); a[0] != "4870" || a[2] != "100" || a[3] != "3" {
		t.Fatalf("wipe before a pause: %v", a)
	}
}

func TestAUserWhoComesDuringTheWipeKeepsTheMachineAwake(t *testing.T) {
	h := newMacHarness(t)
	var ssh atomic.Uint32
	h.gopts.OnSample = func() *guestdv1.SampleResult {
		return &guestdv1.SampleResult{Signals: &hostdv1.GuestSignals{GuestdOk: true, SshSessions: ssh.Load()}}
	}
	h.onWipe = func() { ssh.Store(1) }
	h.create(gid1)
	res := h.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1, Reason: PauseReasonIdle}))
	if p := res.GetPause(); p.GetPaused() || p.GetWhyNot() != whyInUse {
		t.Fatalf("pause: %+v", p)
	}
}

func TestAWorkingGuestIsAskedAfterEachSample(t *testing.T) {
	h := newMacHarness(t)
	h.create(gid1)
	h.m.CollectSamples(context.Background())
	if a := h.wiped(1); a[0] != "4870" || a[1] != "1024" || a[2] != "512" || a[3] != "0" {
		t.Fatalf("a working guest's wipe: %v", a)
	}
	h.pauseOK(gid1)
	h.m.CollectSamples(context.Background())
	h.wiped(2) // the pause's own; a resting guest is not asked
}

// The held figure of a Mac's machine: the VM's footprint without the
// zeros, never more than the VM and never less than the guest uses.
func TestHeldLeavesOutTheZeros(t *testing.T) {
	h := newMacHarness(t)
	h.create(gid1)
	g, err := h.m.d.State.GetGuest(gid1)
	if err != nil {
		t.Fatal(err)
	}
	g.MemMiB = 8192
	const gib = 1 << 30
	see := func(what string, footprint, used, want uint64) {
		t.Helper()
		if got := h.m.heldNow(g, footprint, used); got != want {
			t.Fatalf("%s: %d MiB, want %d", what, got>>20, want>>20)
		}
	}
	const vm = wipeVMMiB << 20
	see("never wiped", 6*gib, gib, 6*gib)
	h.m.setZero(gid1, 4*gib)
	see("4 GiB of zeros", 6*gib, gib, 2*gib)
	see("some of what is free was never touched", 4*gib, gib, gib+vm)
	see("the zeros are written over", 8*gib, 7*gib, 7*gib+vm)
	see("and stay so", 8*gib, gib, 7*gib)
	h.m.zeroRestored(gid1)
	see("restored: macOS counts more than the VM has", 10*gib, 2*gib, 2*gib+vm)
	h.m.forgetWipes(gid1)
	see("a new VM", 2*gib, gib, 2*gib)
}

func TestWipeReanchorsAfterRestoreWithoutRunningDD(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing string
	}{
		{"prior_smaller_wipe", "100 2000\n"},
		{"fresh_no_state_file", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stateFile := filepath.Join(dir, "repose-wiped")
			if tc.existing != "" {
				if err := os.WriteFile(stateFile, []byte(tc.existing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			fakeMeminfo := filepath.Join(dir, "meminfo")
			fakeVmstat := filepath.Join(dir, "vmstat")
			if err := os.WriteFile(fakeMeminfo, []byte("MemTotal:        8114176 kB\nMemFree:         7680000 kB\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fakeVmstat, []byte("pgfree 25600000\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			h := newMacHarness(t)
			h.use.Store(400 << 20)
			h.m.d.HeldBytes = func(context.Context, string) (uint64, bool) { return 9700 << 20, true }
			var ranDD atomic.Bool
			h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
				if len(argv) < 9 || argv[3] != "repose-wipe" {
					return nil
				}
				h.mu.Lock()
				h.wipes = append(h.wipes, argv[4:])
				h.mu.Unlock()
				script := strings.ReplaceAll(argv[2], "/run/repose-wiped", stateFile)
				script = strings.ReplaceAll(script, "/proc/meminfo", fakeMeminfo)
				script = strings.ReplaceAll(script, "/proc/vmstat", fakeVmstat)
				script = strings.ReplaceAll(script,
					`( echo 1000 > /proc/self/oom_score_adj && exec dd if=/dev/zero of=/dev/null bs="${n}M" count=1 iflag=fullblock status=none ) || exit 3`,
					`echo "RAN_DD" >&2; exit 9`)
				c := exec.Command("/bin/sh", append([]string{"-c", script, "repose-wipe"}, argv[4:]...)...)
				out, err := c.CombinedOutput()
				if strings.Contains(string(out), "RAN_DD") {
					ranDD.Store(true)
				}
				if err != nil {
					return &guestdv1.ExecResult{ExitCode: 1, Stderr: out}
				}
				return &guestdv1.ExecResult{Stdout: out}
			}
			h.create(gid1)
			g, err := h.m.d.State.GetGuest(gid1)
			if err != nil {
				t.Fatal(err)
			}
			g.MemMiB = 8192
			if err := h.m.d.State.PutGuest(g); err != nil {
				t.Fatal(err)
			}

			h.m.zeroRestored(gid1)
			s1 := h.m.CollectSamples(context.Background())
			a1 := h.wiped(1)
			if a1[4] != "1" {
				t.Fatalf("first post-restore wipe reset arg = %q, want 1", a1[4])
			}
			if ranDD.Load() {
				t.Fatal("post-restore re-anchor ran dd over zero pages")
			}
			if got := s1.Guests[0].MemRssBytes >> 20; got > 1024 {
				t.Fatalf("sample 1 held = %d MiB, want <= 1024", got)
			}

			s2 := h.m.CollectSamples(context.Background())
			a2 := h.wiped(2)
			if a2[4] != "0" {
				t.Fatalf("second wipe reset arg = %q, want 0", a2[4])
			}
			if ranDD.Load() {
				t.Fatal("second wipe ran dd when nothing was freed")
			}
			if got := s2.Guests[0].MemRssBytes >> 20; got > 1024 {
				t.Fatalf("sample 2 held = %d MiB, want <= 1024 (zeroRestored clobbered)", got)
			}
			raw, err := os.ReadFile(stateFile)
			if err != nil || strings.TrimSpace(string(raw)) != "100000 7500" {
				t.Fatalf("anchored state file = %q, err=%v; want \"100000 7500\"", string(raw), err)
			}
		})
	}
}

func TestWipeScriptHandlesTruncatedOrCorruptStateFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"empty", ""},
		{"newline_only", "\n"},
		{"partial_number", "12345 \n"},
		{"corrupt_tokens", "bad junk\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stateFile := filepath.Join(dir, "repose-wiped")
			if err := os.WriteFile(stateFile, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			script := strings.ReplaceAll(wipeScript, "/run/repose-wiped", stateFile)
			out, err := exec.Command("/bin/sh", "-c", script, "repose-wipe", "1", "999999999", "512", "0", "0").CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "0 0" {
				t.Fatalf("state %q -> out=%q err=%v; want \"0 0\"", tc.content, string(out), err)
			}
		})
	}
}

func TestTheMacGuardStopsOnlyAGrowingGuestAndOnlyAtCritical(t *testing.T) {
	h := newMacHarness(t)
	h.create(gid1)
	look := func(n int) {
		for range n {
			h.pass(PressureLook)
			h.m.guardTick(context.Background())
		}
	}
	state := func() string {
		g, err := h.m.d.State.GetGuest(gid1)
		if err != nil {
			t.Fatal(err)
		}
		return g.State
	}
	h.avail.Store(0) // no figure of free memory stops a machine on a Mac
	h.level.Store(pressureWarn)
	for range 24 {
		h.swapped.Add(100 << 20)
		h.use.Add(100 << 20)
		look(1)
	}
	if state() != StateRunning || !h.m.MemoryShort() {
		t.Fatalf("at warn: %s, short %v", state(), h.m.MemoryShort())
	}
	// The one VM holds 5 of the 14 GiB that programs hold.
	h.m.CollectSamples(context.Background())
	h.wiped(1) // the sample's own; a guest in a wipe is not measured
	h.swapped.Add(SwapShortBytes)
	look(1)
	if hb := h.m.Heartbeat(); !hb.MemoryShort || hb.OtherProgramsBytes != 9<<30 {
		t.Fatalf("heartbeat: short %v, other programs %d MiB", hb.MemoryShort, hb.OtherProgramsBytes>>20)
	}
	h.level.Store(pressureCritical)
	look(24) // nothing grows
	if state() != StateRunning || h.m.MemoryShort() {
		t.Fatalf("critical and nobody grows: %s, short %v", state(), h.m.MemoryShort())
	}
	h.memErr.Store(true)
	look(24)
	h.memErr.Store(false)
	for range 7 {
		h.use.Add(200 << 20)
		look(1)
	}
	deadline := time.Now().Add(5 * time.Second)
	for state() != StateStopped && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if state() != StateStopped {
		t.Fatalf("critical and it grows: %s", state())
	}
}

func TestMacGuardDoesNotKillIdlePausedGuestFromStaleHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait time.Duration
	}{
		{"after_30m_paused", 30 * time.Minute},
		{"within_guard_window", 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMacHarness(t)
			h.create(gid1)
			h.create(gid2)
			look := func(n int) {
				for range n {
					h.pass(PressureLook)
					h.m.guardTick(context.Background())
				}
			}
			stateOf := func(id string) string {
				g, err := h.m.d.State.GetGuest(id)
				if err != nil {
					t.Fatal(err)
				}
				return g.State
			}

			// Brief warn pressure while both guests grow by 700 MiB.
			h.level.Store(pressureWarn)
			h.use.Store(300 << 20)
			look(1)
			h.use.Store(1000 << 20)
			look(1)

			// gid1 goes idle and pauses.
			h.level.Store(1)
			h.pauseOK(gid1)
			h.pass(tc.wait)

			// Another Mac program drives critical pressure while gid1 is paused
			// and gid2 is steady. Neither may be stopped.
			h.use.Store(700 << 20)
			h.level.Store(pressureCritical)
			look(10)
			time.Sleep(150 * time.Millisecond)

			if s1 := stateOf(gid1); s1 != StateRunning {
				t.Fatalf("paused guest %s stopped (%s) under critical pressure", gid1, s1)
			}
			if s2 := stateOf(gid2); s2 != StateRunning {
				t.Fatalf("steady guest %s stopped (%s) under critical pressure", gid2, s2)
			}
		})
	}
}

func TestMacGuardDoesNotKillSteadyGuestWhenSampleUnavailable(t *testing.T) {
	h := newMacHarness(t)
	var failSample atomic.Bool
	h.gopts.OnSample = func() *guestdv1.SampleResult {
		if failSample.Load() {
			return &guestdv1.SampleResult{Signals: &hostdv1.GuestSignals{GuestdOk: true}, MemUsedBytes: 0}
		}
		return &guestdv1.SampleResult{Signals: &hostdv1.GuestSignals{GuestdOk: true}, MemUsedBytes: h.use.Load()}
	}
	h.create(gid1)
	look := func(n int) {
		for range n {
			h.pass(PressureLook)
			h.m.guardTick(context.Background())
		}
	}

	// Brief warn while guest grows +700 MiB.
	h.level.Store(pressureWarn)
	h.use.Store(300 << 20)
	look(1)
	h.use.Store(1000 << 20)
	look(1)

	// Return to normal for 10 minutes.
	h.level.Store(1)
	look(1)
	h.pass(10 * time.Minute)

	// Critical hits while guest Sample returns 0 / times out.
	failSample.Store(true)
	h.level.Store(pressureCritical)
	look(10)
	time.Sleep(150 * time.Millisecond)

	g, err := h.m.d.State.GetGuest(gid1)
	if err != nil {
		t.Fatal(err)
	}
	if g.State != StateRunning {
		t.Fatalf("guest stopped (%s, reason=%s) from stale 10m history when Sample unavailable", g.State, g.Reason)
	}
}

func TestOthersHeldUsesHeldAfterZerosOnRestoredVM(t *testing.T) {
	h := newMacHarness(t)
	h.create(gid1)
	g, err := h.m.d.State.GetGuest(gid1)
	if err != nil {
		t.Fatal(err)
	}
	g.MemMiB = 8192
	if err := h.m.d.State.PutGuest(g); err != nil {
		t.Fatal(err)
	}

	// Restored 8 GiB VM: uses 400 MiB in RAM, phys_footprint is 9.7 GiB.
	h.use.Store(400 << 20)
	h.m.d.HeldBytes = func(context.Context, string) (uint64, bool) { return 9700 << 20, true }
	h.m.zeroRestored(gid1)

	// macOS anonymous+packed = 8500 MiB (VM ~650 MiB + other Mac program ~7850 MiB).
	h.m.d.MemPressure = func() (int, uint64, uint64, error) {
		return pressureWarn, h.swapped.Load(), 8500 << 20, nil
	}

	s := h.m.CollectSamples(context.Background())
	vmReported := s.Guests[0].MemRssBytes >> 20
	if vmReported != 650 {
		t.Fatalf("reported VM held = %d MiB, want 650", vmReported)
	}

	h.pass(PressureLook)
	h.m.guardTick(context.Background())
	h.swapped.Add(SwapShortBytes)
	h.pass(PressureLook)
	h.m.guardTick(context.Background())

	hb := h.m.Heartbeat()
	othersMiB := hb.OtherProgramsBytes >> 20
	if !hb.MemoryShort {
		t.Fatalf("MemoryShort = false, want true")
	}
	if othersMiB != 7850 {
		t.Fatalf("OtherProgramsBytes = %d MiB, want 7850 (vmReported=%d MiB)", othersMiB, vmReported)
	}
}

func TestMacGuardHandlesDecreasingSwapoutsWithoutUnderflow(t *testing.T) {
	h := newMacHarness(t)
	h.level.Store(pressureWarn)
	h.swapped.Store(1000 << 20)
	h.pass(PressureLook)
	h.m.guardTick(context.Background())
	h.swapped.Store(900 << 20)
	h.pass(PressureLook)
	h.m.guardTick(context.Background())
	if h.m.MemoryShort() {
		t.Fatalf("MemoryShort = true after swapouts decreased (uint64 underflow)")
	}
}
