package guest

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func countState(h *harness, id, want string) int {
	n := 0
	for _, s := range h.rec.states(id) {
		if s == want {
			n++
		}
	}
	return n
}

// crashOnce ends the machine's hypervisor and waits for the state to reach
// want once more.
func crashOnce(t *testing.T, h *harness, want string) {
	t.Helper()
	before := countState(h, gid1, want)
	h.sd.Exit(GuestUnit(gid1), 0)
	waitState(t, h, want, before)
}

func waitState(t *testing.T, h *harness, want string, before int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for countState(h, gid1, want) == before {
		if time.Now().After(deadline) {
			t.Fatalf("not %s: state %s %q", want, h.guest(gid1).State, h.guest(gid1).Reason)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A machine whose hypervisor ends by itself boots again at once, three
// times; then it is in error, said once as crash_loop, and booted every
// ten minutes. A crash after such a boot waits for the next one, and a
// start of the user's begins the count anew (DECISIONS I-1664, I-2683).
func TestACrashedMachineIsBootedAgain(t *testing.T) {
	h := newHarness(t, nil)
	h.m.d.RestartOnExit = true
	var ahead atomic.Int64
	h.m.d.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	h.create(gid1)
	for range restartBudget {
		crashOnce(t, h, StateRunning)
	}
	if countState(h, gid1, StateError) != 0 {
		t.Fatal("went through error while restarting")
	}
	crashOnce(t, h, StateError)
	if g := h.guest(gid1); g.Reason != ReasonCrashLoop || g.Crashed == nil {
		t.Fatalf("past the quick tries: %q %+v", g.Reason, g.Crashed)
	}
	h.m.CollectSamples(context.Background())
	time.Sleep(100 * time.Millisecond)
	if st := h.guest(gid1).State; st != StateError {
		t.Fatalf("booted before its time: %s", st)
	}
	n := countState(h, gid1, StateRunning)
	ahead.Add(int64(crashRetry + time.Second))
	h.m.CollectSamples(context.Background())
	waitState(t, h, StateRunning, n)
	crashOnce(t, h, StateError)
	if r := h.guest(gid1).Reason; r != ReasonCrashedAgain {
		t.Fatalf("a later try that did not last: %q", r)
	}
	h.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if h.guest(gid1).Crashed != nil {
		t.Fatal("the user's start kept the crash record")
	}
	crashOnce(t, h, StateRunning)
}

// A reboot from inside ends the hypervisor too. It is no crash, and its
// user may do it more than three times (I-2683).
func TestAMachineRebootedFromInsideComesBack(t *testing.T) {
	h := newHarness(t, nil)
	h.m.d.RestartOnExit = true
	h.create(gid1)
	if err := os.WriteFile(h.m.consoleLog(gid1), []byte("[ 9.8] reboot: Restarting system\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range restartBudget + 2 {
		crashOnce(t, h, StateRunning)
	}
	if countState(h, gid1, StateError) != 0 {
		t.Fatal("a reboot counted as a crash")
	}
}

// A machine that dies too slowly for the ten minutes is told too, once.
func TestSlowCrashesAreTold(t *testing.T) {
	h := newHarness(t, nil)
	var ahead time.Duration
	h.m.d.Now = func() time.Time { return time.Unix(1_800_000_000, 0).Add(ahead) }
	boots := 0
	for ; h.m.mayRestart(gid1, false); boots++ {
		ahead += 2 * time.Hour
		if boots > 100 {
			t.Fatal("never told")
		}
	}
	if boots != crashesADay {
		t.Fatalf("told after %d boots", boots)
	}
}

// A machine that was shut down from inside, and one hostd holds no ssh
// identity for, are not booted. The status of the exit is 0 throughout:
// that is what a real systemd answers for a unit it has dropped.
func TestNotBootedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		console string
		late    bool // written after the hypervisor ended
		forget  bool
		want    string
	}{
		"shut down from inside":    {"[ 9.8] reboot: Power down\r\n", false, false, ReasonHypervisorExited + " 0"},
		"the last words late":      {"[ 9.8] reboot: Power down\r\n", true, false, ReasonHypervisorExited + " 0"},
		"a note after them":        {"[ 9.8] reboot: Power down\r\n\n[repose: 9 bytes of console output dropped]\n", false, false, ReasonHypervisorExited + " 0"},
		"failed writes after them": {"[ 9.8] reboot: Power down\r\n" + strings.Repeat("[ 9.9] Buffer I/O error on device vdb, logical block 1093120\r\n", 200), false, false, ReasonHypervisorExited + " 0"},
		"no console":               {"[ 9.8] working\n\n" + consoleReleased + "\n", false, false, ReasonHypervisorExited + " 0"},
		"no identity":              {"[ 9.8] working\n", false, true, ReasonCrashGaveUp},
	} {
		h := newHarness(t, nil)
		h.m.d.RestartOnExit = true
		h.create(gid1)
		write := func() {
			if err := os.WriteFile(h.m.consoleLog(gid1), []byte(c.console), 0o600); err != nil {
				t.Error(err)
			}
		}
		if c.late {
			time.AfterFunc(300*time.Millisecond, write)
		} else {
			write()
		}
		if c.forget {
			h.m.mu.Lock()
			delete(h.m.secrets, gid1)
			h.m.mu.Unlock()
		}
		h.sd.Exit(GuestUnit(gid1), 0)
		waitState(t, h, StateError, 0)
		if r := h.guest(gid1).Reason; r != c.want {
			t.Errorf("%s: %q", name, r)
		}
	}
}

// On a Mac a VM whose launchd job ends before guestd answers fails the
// boot at once, saying the process ended and its status. The lab Mac's
// first create (2026-11-27) waited out the whole 5-minute ready window for
// a job launchd had ended with status 78, and then said only that guestd
// never answered.
func TestBootFailsWhenTheVMProcessEnds(t *testing.T) {
	h := newHarnessWith(t, func(c *Config) { c.ReadyTimeout = time.Minute }, nil)
	h.m.d.RestartOnExit = true
	h.noBoot[gid1] = true
	run := h.sd.OnRun
	h.sd.OnRun = func(unit string, argv []string) error {
		err := run(unit, argv)
		go func() {
			time.Sleep(100 * time.Millisecond)
			h.sd.Exit(unit, 78)
		}()
		return err
	}
	req := createReq(gid1)
	req.SystemClosure = h.closure
	t0 := time.Now()
	res := h.run(cmd(req))
	if res.Ok || !strings.Contains(res.Error.Message, "the VM's process ended before guestd answered (exit status 78)") {
		t.Fatalf("create: ok %v %+v", res.Ok, res.Error)
	}
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("the boot failed after %s; the ready window is a minute and the process ended at once", d)
	}
}
