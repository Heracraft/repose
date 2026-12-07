package sample

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// lastInputOnWire is what the api reads: Signals' last_input_unix.
func lastInputOnWire(t *testing.T, w *Watcher) uint64 {
	t.Helper()
	sig, _ := w.Signals()
	return sig.GetLastInputUnix()
}

func desktopWatcher(t *testing.T) (*Watcher, *sysdep.FakeRunner, *clock, sysdep.Paths) {
	t.Helper()
	w, run, _, clk, p := newWatcherFixture(t, desktop)
	w.Refresh(context.Background())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, AppCLI: true, Inbox: desktopInbox}, clk.now())
	return w, run, clk, p
}

func desktopPrompt(w *Watcher, at time.Time) {
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID, AppCLI: true, Inbox: desktopInbox}, at)
}

// TestDeliveredPromptBeforeTheInboxPostReturns (cr-presence F1): an idle
// Claude starts the delivered message's turn, and its prompt hook fires,
// while `claude-inbox` is still running. That prompt is not typing, and
// the user's own prompt after it is.
func TestDeliveredPromptBeforeTheInboxPostReturns(t *testing.T) {
	w, run, clk, _ := desktopWatcher(t)
	before := lastInputOnWire(t, w)
	clk.advance(time.Second)
	run.Hook = func(s sysdep.RunSpec) {
		if len(s.Argv) > 1 && s.Argv[len(s.Argv)-1] == InboxSubcommand {
			desktopPrompt(w, clk.now())
		}
	}
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "x", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	run.Hook = nil
	if got := lastInputOnWire(t, w); got != before {
		t.Fatalf("the delivered prompt, fired during the post, moved the last input %d -> %d", before, got)
	}
	clk.advance(5 * time.Second)
	desktopPrompt(w, clk.now())
	if got := lastInputOnWire(t, w); got != uint64(clk.now().Unix()) {
		t.Fatalf("the user's prompt 5 s later left the last input at %d, want %d", got, clk.now().Unix())
	}
}

// TestFailedPostLeavesNoMark (F1): a post that fails takes its mark back,
// so the user's next prompt counts.
func TestFailedPostLeavesNoMark(t *testing.T) {
	w, run, clk, _ := desktopWatcher(t)
	run.Match[InboxSubcommand] = sysdep.RunResult{ExitCode: InboxExitGone}
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "x", FromOwner: true}); err == nil {
		t.Fatal("a gone inbox delivered")
	}
	clk.advance(time.Second)
	desktopPrompt(w, clk.now())
	if got := lastInputOnWire(t, w); got != uint64(clk.now().Unix()) {
		t.Fatalf("after a failed post the user's prompt left the last input at %d", got)
	}
}

// TestDesktopPromptWithNoTmux (F2): a machine whose tmux cannot be read
// (a herdr machine) still sends a recent Desktop prompt's time; with no
// Desktop prompt in the last InputHold it sends 0, the api's "no answer",
// as before.
func TestDesktopPromptWithNoTmux(t *testing.T) {
	w, _, clk, p := desktopWatcher(t)
	uid, _ := sysdep.DevIdentity()
	_ = os.Remove(p.TmuxSocket(uid))
	clk.advance(Interval)
	w.Refresh(context.Background())
	if got := lastInputOnWire(t, w); got != 0 {
		t.Fatalf("no tmux and no Desktop prompt: %d, want 0", got)
	}
	desktopPrompt(w, clk.now())
	if got := lastInputOnWire(t, w); got != uint64(clk.now().Unix()) {
		t.Fatalf("no tmux: a Desktop prompt sent %d, want %d", got, clk.now().Unix())
	}
	clk.advance(AppInputHold + time.Second)
	if got := lastInputOnWire(t, w); got != 0 {
		t.Fatalf("no tmux, an old Desktop prompt: %d, want 0", got)
	}
}

// TestDeliveryMarkSurvivesAGuestdRestart (F3).
func TestDeliveryMarkSurvivesAGuestdRestart(t *testing.T) {
	w, run, clk, p := desktopWatcher(t)
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "x", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	again := NewWatcher(p, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), &recorder{}, quietLog(), clk.now)
	again.Refresh(context.Background())
	before := lastInputOnWire(t, again)
	desktopPrompt(again, clk.now().Add(time.Second))
	if got := lastInputOnWire(t, again); got != before {
		t.Fatalf("after a restart the delivered prompt moved the last input %d -> %d", before, got)
	}
}

// TestDeliveryToABusySessionOutlastsTwoMinutes (F4): a message delivered
// mid-turn is read at the next tool round, which can be minutes away;
// the mark holds while the turn works and goes at its Stop.
func TestDeliveryToABusySessionOutlastsTwoMinutes(t *testing.T) {
	w, _, clk, _ := desktopWatcher(t)
	desktopPrompt(w, clk.now()) // the user's turn, working
	typed := lastInputOnWire(t, w)
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "x", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	clk.advance(5 * time.Minute)
	desktopPrompt(w, clk.now()) // the delivered message, at the next tool round
	if got := lastInputOnWire(t, w); got != typed {
		t.Fatalf("a delivery read 5 min into a busy turn moved the last input %d -> %d", typed, got)
	}
}
