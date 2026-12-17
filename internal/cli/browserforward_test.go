//go:build !windows && !desktopd

package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// The forward process of `repose browser` (DECISIONS I-1962) against the
// fake guest's real sshd: it closes itself when nobody uses it, and it
// replaces an ssh that stopped answering without changing the laptop
// port.

// watchForTest runs `repose browser` for the fixture's project with the
// forward's timers set by the caller, and returns the laptop port and the
// forward's record.
func watchForTest(t *testing.T) (*runFixture, int, browserForward) {
	t.Helper()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
	}
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	f := newRunFixture(t, fake)
	if _, err := fake.CreateProject(testSlug, "small"); err != nil {
		t.Fatal(err)
	}
	_ = fakeGuestProfile(t, "s3cr3tpw")
	guestPort, _ := viewerStandIn(t, true)
	old := desktopGuestPort
	desktopGuestPort = guestPort
	t.Cleanup(func() { desktopGuestPort = old })
	out := &strings.Builder{}
	f.env.Out = out
	if err := BrowserCmd(context.Background(), f.env, testSlug, BrowserOptions{NoOpen: true}); err != nil {
		t.Fatalf("repose browser: %v", err)
	}
	st, ok := readBrowserForward(f.env, testSlug)
	if !ok || !st.Helper || st.PID <= 0 {
		t.Fatalf("forward record %+v ok=%v, want a forward process", st, ok)
	}
	if !strings.Contains(out.String(), fmt.Sprintf("http://localhost:%d/#p=", st.Port)) {
		t.Fatalf("printed %q, want the record's port %d", out.String(), st.Port)
	}
	t.Cleanup(func() { _ = stopBrowserForward(f.env, testSlug) })
	return f, st.Port, st
}

func portOpen(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// A forward with no connection for its idle period closes its port and
// forgets its record; one with a connection held open (a viewer tab)
// stays past it. Probe: with the idle check removed from
// runBrowserForward the port is still open after the wait.
func TestBrowserForwardClosesItselfWhenIdle(t *testing.T) {
	oldIdle := browserForwardIdle
	browserForwardIdle = 1500 * time.Millisecond
	t.Cleanup(func() { browserForwardIdle = oldIdle })
	f, port, _ := watchForTest(t)

	held, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // twice the idle period, a tab open throughout
	if _, ok := readBrowserForward(f.env, testSlug); !ok {
		t.Fatal("the forward closed while a connection was open")
	}
	_ = held.Close()

	// Watched through the record and not the port: a probe of the port
	// is a connection, which is use.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := readBrowserForward(f.env, testSlug); !ok {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, ok := readBrowserForward(f.env, testSlug); ok {
		t.Fatal("the forward is still recorded after the idle period")
	}
	time.Sleep(200 * time.Millisecond) // the listener closes as the process exits
	if portOpen(port) {
		t.Fatal("the idle forward still holds its port")
	}
}

// An ssh that still accepts on its port but answers nothing (stopped
// here with SIGSTOP; on a laptop, a connection that died while it slept)
// is found by the next connection and replaced; the laptop port and the
// record stay the same, so the link in the tab keeps working. Probe: with
// the healthz check in dialPort removed, nothing answers on the port
// again.
func TestBrowserForwardReplacesAnSSHThatStoppedAnswering(t *testing.T) {
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("no pgrep")
	}
	oldProbe := browserForwardProbeAfter
	browserForwardProbeAfter = 200 * time.Millisecond
	t.Cleanup(func() { browserForwardProbeAfter = oldProbe })
	f, port, st := watchForTest(t)

	sshPID := func() int {
		out, _ := exec.Command("pgrep", "-P", strconv.Itoa(st.PID), "-x", "ssh").Output()
		pid, _ := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]))
		return pid
	}
	first := sshPID()
	if first == 0 {
		t.Fatal("no ssh under the forward process")
	}
	if err := syscall.Kill(first, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(first, syscall.SIGCONT) })
	time.Sleep(300 * time.Millisecond) // past the probe age

	deadline := time.Now().Add(20 * time.Second)
	for !viewerHealthy(port) {
		if time.Now().After(deadline) {
			t.Fatal("the viewer never answered on the laptop port again")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if second := sshPID(); second == 0 || second == first {
		t.Fatalf("ssh %d then %d, want a new one", first, second)
	}
	if err := syscall.Kill(first, 0); err == nil {
		// Killed but maybe not yet reaped: a zombie answers signal 0.
		if b, _ := os.ReadFile("/proc/" + strconv.Itoa(first) + "/stat"); len(b) > 0 && !strings.Contains(string(b), ") Z") {
			t.Fatalf("the stopped ssh %d is still running", first)
		}
	}
	if now, ok := readBrowserForward(f.env, testSlug); !ok || now != st {
		t.Fatalf("record %+v, want %+v unchanged", now, st)
	}
}
