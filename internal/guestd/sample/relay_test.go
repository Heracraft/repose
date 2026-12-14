package sample

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// I-1786: the relay's address book is the windows and the registry's
// records, each with the agent_id `repose ps --json` prints, and a
// window's waiting message names its sender.
func TestRelayAgentsListsWindowsAndRecords(t *testing.T) {
	w, _, _, clk := sayFixture(t)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: "900:12345", Inbox: "/run/user/1000/cc-socks/900.sock"}, clk.now())
	got := w.RelayAgents()
	if len(got) != 2 {
		t.Fatalf("agents = %+v", got)
	}
	win, rec := got[0], got[1]
	if win.Window != "claude" || win.Reach != ReachTyped || win.Terminal != "tmux" || win.Proc == "" || win.ID == "" {
		t.Fatalf("window = %+v", win)
	}
	sig, _ := w.Signals()
	if sig.GetAgents()[0].GetAgentId() != win.ID {
		t.Fatalf("window id %q, Signals says %q", win.ID, sig.GetAgents()[0].GetAgentId())
	}
	if rec.Proc != "900:12345" || rec.Window != "" || rec.Reach != ReachInbox || rec.ID != w.WireID("900:12345") {
		t.Fatalf("record = %+v", rec)
	}

	if _, waiting := w.PendingSayFrom("claude"); waiting {
		t.Fatal("a message waits before any was sent")
	}
	w.RecordHook("claude", KindPrompt, clk.now().Add(time.Second))
	if _, err := w.Say(context.Background(), SayRequest{ID: "r1", Window: "claude", Text: "x", Sender: "codex w2 (a1)"}); err != nil {
		t.Fatal(err)
	}
	if who, waiting := w.PendingSayFrom("claude"); !waiting || who != "codex w2 (a1)" {
		t.Fatalf("pending = %q %v", who, waiting)
	}
}

type obsRec struct{ typing, typed, dropped []string }

func (o *obsRec) SayTyping(id string)     { o.typing = append(o.typing, id) }
func (o *obsRec) SayTyped(id string)      { o.typed = append(o.typed, id) }
func (o *obsRec) SayDropped(id, _ string) { o.dropped = append(o.dropped, id) }

// I-1786 (cr-relay pass 4): the observer hears SayTyping before the
// script and SayTyped after it; a waiting message a newer one replaces
// is dropped, but one being typed at that moment is not, since its own
// delivery reports it.
func TestSayTellsTheObserverWhatBecameOfEachMessage(t *testing.T) {
	w, _, _, clk := sayFixture(t)
	o := &obsRec{}
	w.SetSayObserver(o)
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Window: "claude", Text: "x", Sender: "a"}); err != nil {
		t.Fatal(err)
	}
	if len(o.typing) != 1 || o.typing[0] != "s1" || len(o.typed) != 1 || o.typed[0] != "s1" {
		t.Fatalf("observer = %+v", o)
	}
	w.RecordHook("claude", KindPrompt, clk.now().Add(time.Second))
	if _, err := w.Say(context.Background(), SayRequest{ID: "s2", Window: "claude", Text: "x", Sender: "a"}); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.delivering = map[string]bool{"claude": true} // s2 is being typed
	w.mu.Unlock()
	if _, err := w.Say(context.Background(), SayRequest{ID: "s3", Window: "claude", Text: "y", Sender: "b"}); err != nil {
		t.Fatal(err)
	}
	if len(o.dropped) != 0 {
		t.Fatalf("a message being typed was reported dropped: %+v", o)
	}
	w.mu.Lock()
	w.delivering = nil
	w.mu.Unlock()
	if _, err := w.Say(context.Background(), SayRequest{ID: "s4", Window: "claude", Text: "z", Sender: "c"}); err != nil {
		t.Fatal(err)
	}
	if len(o.dropped) != 1 || o.dropped[0] != "s3" {
		t.Fatalf("dropped = %v, want s3", o.dropped)
	}
}

// I-2089: two tmux windows sharing a name (e.g. automatic-rename naming two
// windows "agy") both appear in RelayAgents, resolve hooks unambiguously by
// pane id, and Say targets immutable "%pane_id" so tmux never rejects them.
func TestDuplicateWindowNamesUseImmutablePaneTargets(t *testing.T) {
	repo := t.TempDir()
	wt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git", "worktrees", "wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "worktrees", "wt", "HEAD"), []byte("ref: refs/heads/agent-relay-ux\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash"},
		{pid: 101, ppid: 100, comm: "agy", ticks: 50},
		{pid: 201, ppid: 100, comm: "agy", ticks: 50},
	}
	w, run, _, _, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = sysdep.RunResult{Stdout: []byte(
		"agy\t101\tagy\t0\t%10\t@10\t2\t0\t" + repo + "\n" +
			"agy\t201\tagy\t0\t%42\t@42\t4\t0\t" + wt + "\n",
	)}
	ctx := context.Background()
	w.Refresh(ctx)

	got := w.RelayAgents()
	if len(got) != 2 {
		t.Fatalf("RelayAgents = %+v, want 2 distinct agy windows", got)
	}
	if got[0].Window != "agy" || got[0].WindowID != "@10" || got[0].Pane != "%10" || got[0].PanePID != 101 || got[0].Branch != "main" {
		t.Fatalf("first agy = %+v", got[0])
	}
	if got[1].Window != "agy#4" || got[1].WindowID != "@42" || got[1].Pane != "%42" || got[1].PanePID != 201 || got[1].Branch != "agent-relay-ux" {
		t.Fatalf("second agy = %+v", got[1])
	}
	if k, err := w.WindowOfTmuxPane(ctx, "%42"); err != nil || k != "agy#4" {
		t.Fatalf("WindowOfTmuxPane(%%42) = %q, %v; want agy#4", k, err)
	}

	out, err := w.Say(ctx, SayRequest{ID: "dup-1", Window: "agy#4", Text: "check tests", Sender: "claude w1 (a1)"})
	if err != nil || out.State != SayDelivered {
		t.Fatalf("Say(agy#4) = %+v, %v", out, err)
	}
	scripts := submitted(run)
	if len(scripts) != 1 || !strings.Contains(scripts[0], "tmux send-keys -t '%42' -l -- \"$repose_pp\"") {
		t.Fatalf("scripts = %v, want immutable %%42 target", scripts)
	}
}

// I-2089: a pane in tmux copy-mode holds the message instead of injecting
// keystrokes into copy-mode, then delivers cleanly once copy-mode exits.
func TestSayHoldsWhilePaneInCopyMode(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash"},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50},
	}
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = sysdep.RunResult{Stdout: []byte("claude\t101\tclaude\t0\t%7\t@7\t1\t1\t/home/dev/kanali\n")}
	ctx := context.Background()
	w.Refresh(ctx)

	out, err := w.Say(ctx, SayRequest{ID: "cm-1", Window: "claude", Text: "hello", Sender: "agy shell (a1)"})
	if err != nil || out.State != SayWaiting {
		t.Fatalf("in copy-mode: Say = %+v, %v; want waiting", out, err)
	}
	if n := len(submitted(run)); n != 0 {
		t.Fatalf("typed %d times while pane was in copy-mode", n)
	}

	// User exits copy-mode; next refresh delivers cleanly to %7.
	run.Match["list-windows"] = sysdep.RunResult{Stdout: []byte("claude\t101\tclaude\t0\t%7\t@7\t1\t0\t/home/dev/kanali\n")}
	clk.advance(Interval)
	w.Refresh(ctx)
	if n := len(submitted(run)); n != 1 {
		t.Fatalf("after exiting copy-mode: typed %d times, want 1", n)
	}
}
