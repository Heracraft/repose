package sample

import (
	"context"
	"testing"
)

// TestPresenceFromAnAppsPrompt (ENG-257, I-1774): only a prompt from an
// app's own CLI (Desktop) that repose did not deliver moves the last
// input. A delivery's mark is used once and lapses
// after DeliveredWithin.
func TestPresenceFromAnAppsPrompt(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, append(desktop, fakeProc{pid: 600, ppid: 1, comm: "claude", start: 5000}))
	w.Refresh(context.Background())
	w.mu.Lock()
	w.lastInput = 1
	w.mu.Unlock()
	input := func() int64 { w.mu.Lock(); defer w.mu.Unlock(); return w.lastInput }
	prompt := func(proc string, app bool) {
		clk.advance(Interval)
		w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: proc, AppCLI: app}, clk.now())
	}

	prompt("600:5000", false) // a `claude -p` a script runs
	if got := input(); got != 1 {
		t.Fatalf("a script's claude -p moved the last input to %d", got)
	}
	w.MarkDelivered(desktopID, clk.now())
	prompt(desktopID, true)
	if got := input(); got != 1 {
		t.Fatalf("the prompt a say delivered moved the last input to %d", got)
	}
	prompt(desktopID, true) // the mark is used up
	if got := input(); got != clk.now().Unix() {
		t.Fatalf("a typed Desktop prompt left the last input at %d", got)
	}
	w.MarkDelivered(desktopID, clk.now())
	clk.advance(DeliveredWithin + Interval)
	prompt(desktopID, true)
	if got := input(); got != clk.now().Unix() {
		t.Fatalf("a mark older than %v still hid a typed prompt", DeliveredWithin)
	}
	w.MarkDelivered("not a proc", clk.now())
	if len(w.delivered) != 0 {
		t.Fatalf("marks = %v", w.delivered)
	}
}
