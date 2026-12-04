package sample

import (
	"context"
	"testing"
)

// TestPresenceFromAnAppsPrompt (ENG-257, I-1774): only a prompt from an
// app's own CLI (Desktop) that repose did not deliver moves the last
// input. A `claude -p` a script runs is the agent's own binary and does
// not; the prompt a `repose say` delivered to the inbox does not; the
// typed prompt after it does.
func TestPresenceFromAnAppsPrompt(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, append(desktop, fakeProc{pid: 600, ppid: 1, comm: "claude", start: 5000}))
	w.Refresh(context.Background())
	w.mu.Lock()
	w.lastInput = 1
	w.mu.Unlock()
	input := func() int64 { w.mu.Lock(); defer w.mu.Unlock(); return w.lastInput }
	prompt := func(proc string, app bool) {
		clk.advance(Interval)
		w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: proc, AppCLI: app, Inbox: desktopInbox}, clk.now())
	}
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, AppCLI: true, Inbox: desktopInbox}, clk.now())

	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "run the tests", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	prompt(desktopID, true)
	if got := input(); got != 1 {
		t.Fatalf("the prompt a say delivered moved the last input to %d", got)
	}
	prompt(desktopID, true)
	typed := clk.now().Unix()
	if got := input(); got != typed {
		t.Fatalf("a prompt typed in Desktop left the last input at %d", got)
	}
	prompt("600:5000", false) // a script's claude -p
	if got := input(); got != typed {
		t.Fatalf("a script's claude -p moved the last input to %d", got)
	}
}
