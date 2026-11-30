package sample

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// TestSessionsFileFollowsTheWindowsAgent (ENG-259, I-1772): a window's
// conversation id from its hooks is written for the restart reopen while
// the window runs the agent process that reported it, survives a guestd
// restart, and goes when another agent takes the window's name.
func TestSessionsFileFollowsTheWindowsAgent(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
	}
	w, run, rec, clk, p := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	ctx := context.Background()
	w.Refresh(ctx)
	file := filepath.Join(p.RunDir(), sessionsFile)
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", sessionsFile, err)
		}
		return string(b)
	}
	const id = "08b87fc9-c37a-4bc4-b0af-a55bc5dfc98a"
	w.RecordSession("claude", "101:11", id)
	w.RecordHook("claude", KindPrompt, clk.now())
	if got := read(); got != "claude\x1f"+id+"\n" {
		t.Fatalf("%s = %q", sessionsFile, got)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %o, want 644 so dev's save reads it", fi.Mode().Perm())
	}
	w.RecordSession("claude", "101:11", "not an id!")
	if got := read(); got != "claude\x1f"+id+"\n" {
		t.Fatalf("a bad id changed it: %q", got)
	}

	again := NewWatcher(p, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), rec, quietLog(), clk.now)
	again.Refresh(ctx)
	if got := read(); got != "claude\x1f"+id+"\n" {
		t.Fatalf("after a guestd restart = %q", got)
	}

	// Another claude in a window of the same name.
	writeProc(t, p, []fakeProc{{pid: 101, ppid: 100, comm: "claude", start: 77}})
	clk.advance(Interval)
	again.Refresh(ctx)
	if got := read(); got != "" {
		t.Fatalf("another agent's window kept the id: %q", got)
	}
}

// TestSessionsFileUnderConcurrentWriters (cr-registry F1): two windows'
// ids recorded at once, many times over, always leave the file with the
// last id of each. Before, the write happened after the lock was let go,
// through one temp file, and an older body could land last.
func TestSessionsFileUnderConcurrentWriters(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
		{pid: 200, ppid: 1, comm: "bash", start: 20},
		{pid: 201, ppid: 200, comm: "claude", ticks: 50, start: 21},
	}
	w, run, _, _, p := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"}, [4]string{"claude-2", "201", "claude", "0"})
	w.Refresh(context.Background())
	file := filepath.Join(p.RunDir(), sessionsFile)
	for round := 0; round < 3000; round++ {
		a := fmt.Sprintf("08b87fc9-c37a-4bc4-b0af-%012d", 2*round)
		b := fmt.Sprintf("08b87fc9-c37a-4bc4-b0af-%012d", 2*round+1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); w.RecordSession("claude", "101:11", a) }()
		go func() { defer wg.Done(); w.RecordSession("claude-2", "201:21", b) }()
		wg.Wait()
		got, _ := os.ReadFile(file)
		if want := "claude\x1f" + a + "\nclaude-2\x1f" + b + "\n"; string(got) != want {
			t.Fatalf("round %d: file = %q, want %q", round, got, want)
		}
	}
}

// TestWindowAgentProcForgetsAnEndedProcess (cr-registry F5): between two
// refreshes, a window's agent that ended is not the window's agent.
func TestWindowAgentProcForgetsAnEndedProcess(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
	}
	w, run, _, _, p := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	w.Refresh(context.Background())
	if got := w.WindowAgentProc("claude"); got != "101:11" {
		t.Fatalf("WindowAgentProc = %q", got)
	}
	if err := os.RemoveAll(p.ProcPID("101")); err != nil {
		t.Fatal(err)
	}
	if got := w.WindowAgentProc("claude"); got != "" {
		t.Fatalf("after its process ended = %q, want none", got)
	}
}
