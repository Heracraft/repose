package sample

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/agentprompt"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// sayFixture is one claude window the watcher has seen, with the tmux
// submit script recorded rather than run.
func sayFixture(t *testing.T) (*Watcher, *sysdep.FakeRunner, *recorder, *clock) {
	t.Helper()
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash"},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50},
	}
	w, run, rec, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	w.Refresh(context.Background())
	return w, run, rec, clk
}

// submitted returns the submit scripts the runner was asked to run, in
// order. Each is one `sh -c <script>` as dev.
func submitted(run *sysdep.FakeRunner) []string {
	var out []string
	for _, c := range run.Calls() {
		if len(c.Argv) == 3 && c.Argv[0] == "sh" && c.Argv[1] == "-c" && strings.Contains(c.Argv[2], "repose_pp=") {
			out = append(out, c.Argv[2])
		}
	}
	return out
}

// I-1144: an agent at its prompt gets the message at once, through the
// submit script of I-752, into its own window, and the delivery is an
// agent_prompted event carrying the sender and never the text.
func TestSayReachesAnIdleAgentAtOnce(t *testing.T) {
	w, run, rec, _ := sayFixture(t)
	out, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "run the tests", Sender: "heracraft", FromOwner: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != SayDelivered || out.Window != "claude" || out.Replaced {
		t.Fatalf("outcome = %+v, want delivered in claude", out)
	}
	scripts := submitted(run)
	if len(scripts) != 1 {
		t.Fatalf("%d submit scripts, want 1", len(scripts))
	}
	s := scripts[0]
	for _, want := range []string{
		"repose_pp='run the tests'",
		"tmux send-keys -t '=todo-app:=claude' -l -- \"$repose_pp\"",
		"tmux send-keys -t '=todo-app:=claude' Enter",
		"tmux capture-pane -p -t '=todo-app:=claude'",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("script has no %q:\n%s", want, s)
		}
	}
	_, events, _ := rec.snapshot()
	if len(events) != 1 || events[0] != "claude/claude=agent_prompted:heracraft" {
		t.Fatalf("events = %v, want one agent_prompted carrying the sender", events)
	}
	for _, e := range events {
		if strings.Contains(e, "run the tests") {
			t.Fatalf("the message is in an event: %q", e)
		}
	}
	if n := w.PendingSays(); n != 0 {
		t.Fatalf("%d messages still waiting", n)
	}
}

// I-1144: a working agent is not typed into. The message waits and goes
// in at the refresh that sees the turn end.
func TestSayWaitsForTheEndOfTheTurn(t *testing.T) {
	w, run, rec, clk := sayFixture(t)
	ctx := context.Background()
	w.RecordHook("claude", KindPrompt, clk.now())

	out, err := w.Say(ctx, SayRequest{ID: "s1", Text: "and squash the fixups", Sender: "heracraft", FromOwner: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != SayWaiting || out.Window != "claude" {
		t.Fatalf("outcome = %+v, want waiting", out)
	}
	if n := len(submitted(run)); n != 0 {
		t.Fatalf("%d submit scripts while the agent works, want none", n)
	}
	// A refresh while it still works changes nothing.
	clk.advance(Interval)
	w.Refresh(ctx)
	if n := len(submitted(run)); n != 0 {
		t.Fatalf("%d submit scripts after a refresh mid-turn, want none", n)
	}
	if _, events, _ := rec.snapshot(); len(events) != 0 {
		t.Fatalf("events mid-turn = %v, want none", events)
	}

	// The turn ends; the next refresh delivers.
	w.RecordHook("claude", KindCompleted, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	scripts := submitted(run)
	if len(scripts) != 1 || !strings.Contains(scripts[0], "repose_pp='and squash the fixups'") {
		t.Fatalf("after the turn: %d scripts %v", len(scripts), scripts)
	}
	_, events, _ := rec.snapshot()
	if len(events) != 1 || events[0] != "claude/claude=agent_prompted:heracraft" {
		t.Fatalf("events = %v, want one agent_prompted", events)
	}
	if n := w.PendingSays(); n != 0 {
		t.Fatalf("%d messages still waiting", n)
	}
}

// I-1144: one message waits per window. A second replaces it, says so,
// and only the newer one is typed in.
func TestASecondMessageReplacesTheWaitingOne(t *testing.T) {
	w, run, _, clk := sayFixture(t)
	ctx := context.Background()
	w.RecordHook("claude", KindPrompt, clk.now())

	if _, err := w.Say(ctx, SayRequest{ID: "s1", Text: "first", Sender: "heracraft", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	out, err := w.Say(ctx, SayRequest{ID: "s2", Text: "second", Sender: "heracraft", FromOwner: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Replaced || out.State != SayWaiting {
		t.Fatalf("outcome = %+v, want waiting and replaced", out)
	}
	if n := w.PendingSays(); n != 1 {
		t.Fatalf("%d messages waiting, want 1", n)
	}
	w.RecordHook("claude", KindCompleted, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	scripts := submitted(run)
	if len(scripts) != 1 {
		t.Fatalf("%d submit scripts, want 1", len(scripts))
	}
	if strings.Contains(scripts[0], "repose_pp='first'") || !strings.Contains(scripts[0], "repose_pp='second'") {
		t.Fatalf("the older message was typed in:\n%s", scripts[0])
	}
}

// I-1144: a say_id the guest has already answered is answered from the
// record, so a command hostd or the api resends types nothing twice.
func TestARepeatedSayIdIsNotTypedTwice(t *testing.T) {
	w, run, _, _ := sayFixture(t)
	ctx := context.Background()
	first, err := w.Say(ctx, SayRequest{ID: "s1", Text: "run the tests", Sender: "heracraft", FromOwner: true})
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.Say(ctx, SayRequest{ID: "s1", Text: "run the tests", Sender: "heracraft", FromOwner: true})
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("repeat answered %+v, want the stored %+v", again, first)
	}
	if n := len(submitted(run)); n != 1 {
		t.Fatalf("%d submit scripts for one say_id, want 1", n)
	}
}

// I-1144: the window. One agent needs no name; a name that is not there
// and a machine with several both refuse by naming the windows.
func TestSayPicksTheWindowOrNamesThem(t *testing.T) {
	ctx := context.Background()

	t.Run("no agent", func(t *testing.T) {
		w, _, _, _, _ := newWatcherFixture(t, []fakeProc{{pid: 100, ppid: 1, comm: "bash"}})
		w.Refresh(ctx)
		_, err := w.Say(ctx, SayRequest{ID: "s1", Text: "hi", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != "not_found" {
			t.Fatalf("err = %v (%s), want not_found", err, sysdep.CodeOf(err))
		}
	})

	t.Run("a window that is not there", func(t *testing.T) {
		w, _, _, _ := sayFixture(t)
		_, err := w.Say(ctx, SayRequest{ID: "s1", Window: "codex", Text: "hi", FromOwner: true})
		if err == nil || !strings.Contains(err.Error(), "claude") {
			t.Fatalf("err = %v, want the refusal to name claude", err)
		}
	})

	t.Run("several agents", func(t *testing.T) {
		procs := []fakeProc{
			{pid: 100, ppid: 1, comm: "bash"},
			{pid: 101, ppid: 100, comm: "claude", ticks: 50},
			{pid: 201, ppid: 100, comm: "codex", ticks: 50},
		}
		w, run, _, _, _ := newWatcherFixture(t, procs)
		run.Match["list-windows"] = tmuxOutput(
			[4]string{"claude", "101", "claude", "0"},
			[4]string{"codex", "201", "codex", "0"},
		)
		w.Refresh(ctx)
		_, err := w.Say(ctx, SayRequest{ID: "s1", Text: "hi", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != "invalid_argument" {
			t.Fatalf("err = %v (%s), want invalid_argument", err, sysdep.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "claude") || !strings.Contains(err.Error(), "codex") {
			t.Fatalf("refusal %q names neither window", err)
		}
		// Named, it goes to that one.
		out, err := w.Say(ctx, SayRequest{ID: "s2", Window: "codex", Text: "hi", FromOwner: true})
		if err != nil || out.Window != "codex" {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		scripts := submitted(run)
		if len(scripts) != 1 || !strings.Contains(scripts[0], "=todo-app:=codex") {
			t.Fatalf("scripts = %v", scripts)
		}
	})
}

// sayWindows is a watcher that has seen one claude pane in each of these
// windows, with runs the windows the trigger registry calls its own.
func sayWindows(t *testing.T, runs []string, windows ...string) (*Watcher, *sysdep.FakeRunner) {
	t.Helper()
	procs := []fakeProc{{pid: 100, ppid: 1, comm: "bash"}}
	var rows [][4]string
	for i, name := range windows {
		pid := 101 + i
		procs = append(procs, fakeProc{pid: pid, ppid: 100, comm: "claude", ticks: 50})
		rows = append(rows, [4]string{name, strconv.Itoa(pid), "claude", "0"})
	}
	w, run, _, _, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput(rows...)
	set := map[string]bool{}
	for _, r := range runs {
		set[r] = true
	}
	w.SetRunWindows(func() map[string]bool { return set })
	w.Refresh(context.Background())
	return w, run
}

// I-1356: the pick is the agents the dashboard lists, less the windows
// the trigger registry says are its runs'. So the one agent on a machine
// gets the message whatever its window is named, a window the user named
// `t-...` is the user's own, and a run beside the user's agent still does
// not take the owner's message (I-1256).
func TestSayPicksAnAgentTheDashboardLists(t *testing.T) {
	ctx := context.Background()

	t.Run("the only agent is a trigger run", func(t *testing.T) {
		w, run := sayWindows(t, []string{"t-dash1"}, "t-dash1")
		out, err := w.Say(ctx, SayRequest{ID: "s1", Text: "stop there", FromOwner: true})
		if err != nil {
			t.Fatalf("err = %v (%s), want the message delivered", err, sysdep.CodeOf(err))
		}
		if out.State != SayDelivered || out.Window != "t-dash1" {
			t.Fatalf("outcome = %+v, want delivered in t-dash1", out)
		}
		scripts := submitted(run)
		if len(scripts) != 1 || !strings.Contains(scripts[0], "=todo-app:=t-dash1") {
			t.Fatalf("scripts = %v", scripts)
		}
	})

	t.Run("a window the user named t-", func(t *testing.T) {
		w, run := sayWindows(t, nil, "claude", "t-notes")
		_, err := w.Say(ctx, SayRequest{ID: "s1", Text: "stop there", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != "invalid_argument" {
			t.Fatalf("err = %v (%s), want invalid_argument", err, sysdep.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "claude") || !strings.Contains(err.Error(), "t-notes") {
			t.Fatalf("refusal %q does not name both windows", err)
		}
		if n := len(submitted(run)); n != 0 {
			t.Fatalf("%d submit scripts, want none", n)
		}
	})

	t.Run("a run beside the user's own agent", func(t *testing.T) {
		w, run := sayWindows(t, []string{"t-apply"}, "claude", "t-apply")
		out, err := w.Say(ctx, SayRequest{ID: "s1", Text: "stop there", FromOwner: true})
		if err != nil || out.Window != "claude" {
			t.Fatalf("out = %+v, err = %v, want the message in claude", out, err)
		}
		scripts := submitted(run)
		if len(scripts) != 1 || !strings.Contains(scripts[0], "=todo-app:=claude") {
			t.Fatalf("scripts = %v", scripts)
		}
	})

	// Review 2026-12-06 (I-2040): three windows read "2 agents are
	// running: claude, t-hook1", while --agent reaches the third too.
	// The refusal counts and names every agent running.
	t.Run("several of mine beside a run", func(t *testing.T) {
		w, _ := sayWindows(t, []string{"t-apply"}, "claude", "t-hook1", "t-apply")
		_, err := w.Say(ctx, SayRequest{ID: "s1", Text: "stop there", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != "invalid_argument" {
			t.Fatalf("err = %v (%s), want invalid_argument", err, sysdep.CodeOf(err))
		}
		for _, n := range []string{"3 ", "claude", "t-hook1", "t-apply"} {
			if !strings.Contains(err.Error(), n) {
				t.Errorf("refusal %q lacks %q", err, n)
			}
		}
	})

	t.Run("several runs and nothing else", func(t *testing.T) {
		w, run := sayWindows(t, []string{"t-apply", "t-sweep"}, "t-apply", "t-sweep")
		_, err := w.Say(ctx, SayRequest{ID: "s1", Text: "stop there", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != "invalid_argument" {
			t.Fatalf("err = %v (%s), want invalid_argument", err, sysdep.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "t-apply") || !strings.Contains(err.Error(), "t-sweep") {
			t.Fatalf("refusal %q does not name both runs", err)
		}
		if n := len(submitted(run)); n != 0 {
			t.Fatalf("%d submit scripts, want none", n)
		}
	})
}

// I-1144: the sender is named to the agent only when it is not the
// project's owner. Today it always is, so nothing is prefixed.
func TestOnlyAnotherSenderIsNamedToTheAgent(t *testing.T) {
	owner := SayText(SayRequest{Text: "ship it", Sender: "heracraft", FromOwner: true})
	if owner != "ship it" {
		t.Fatalf("the owner's own message = %q", owner)
	}
	other := SayText(SayRequest{Text: "ship it", Sender: "dana", FromOwner: false})
	if other != "[from dana] ship it" {
		t.Fatalf("another sender's message = %q", other)
	}
}

// I-1144: a message is tenant content. A refusal of an empty or
// oversized one names no text, and nothing of the message is typed.
func TestSayRefusesAnEmptyOrOversizedMessage(t *testing.T) {
	w, run, _, _ := sayFixture(t)
	ctx := context.Background()
	if _, err := w.Say(ctx, SayRequest{ID: "s1", Text: "   ", FromOwner: true}); err == nil {
		t.Fatal("an empty message was taken")
	}
	long := strings.Repeat("x", SayTextCap+1)
	_, err := w.Say(ctx, SayRequest{ID: "s2", Text: long, FromOwner: true})
	if err == nil || sysdep.CodeOf(err) != "invalid_argument" {
		t.Fatalf("err = %v (%s), want invalid_argument", err, sysdep.CodeOf(err))
	}
	if strings.Contains(err.Error(), long[:64]) {
		t.Fatalf("the refusal quotes the message: %v", err)
	}
	if n := len(submitted(run)); n != 0 {
		t.Fatalf("%d submit scripts for refused messages", n)
	}
}

// I-1144: a window that closed with a message still waiting drops it
// rather than keeping it for whatever opens with that name next.
func TestAWaitingMessageGoesWithItsWindow(t *testing.T) {
	w, run, _, clk := sayFixture(t)
	ctx := context.Background()
	w.RecordHook("claude", KindPrompt, clk.now())
	if _, err := w.Say(ctx, SayRequest{ID: "s1", Text: "first", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	run.Match["list-windows"] = tmuxOutput()
	clk.advance(Interval)
	w.Refresh(ctx)
	if n := w.PendingSays(); n != 0 {
		t.Fatalf("%d messages waiting after the window closed", n)
	}
	if n := len(submitted(run)); n != 0 {
		t.Fatalf("%d submit scripts after the window closed", n)
	}
}

// ENG-232, I-1764, cr-say P1-1: a Claude Code at a dialog an Enter
// answers reads idle (trust: no hook yet) or needs_input (AskUserQuestion,
// plan approval, a permission prompt: Notification permission_prompt).
// The submit script reads the screen first (agentprompt.Guard) and exits
// with the dialog's code; say refuses in one sentence that names the
// dialog and the command that reaches it, keeps nothing waiting and
// records no delivery.
func TestSayRefusesAnAgentAtItsDialog(t *testing.T) {
	for _, tc := range []struct {
		exit  int
		state string
		want  string
	}{
		{agentprompt.ExitTrustDialog, KindCompleted, "claude is asking whether you trust the folder it started in, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again"},
		{agentprompt.ExitMCPDialog, KindCompleted, "claude is asking whether to use an MCP server from the checkout's .mcp.json, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again"},
		{agentprompt.ExitQuestionDialog, KindNeedsInput, "claude is asking you a question in its terminal, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again"},
		{agentprompt.ExitSetupScreen, KindCompleted, "claude has not finished starting, so your message was not typed. Finish its setup with `repose attach todo-app -w claude`, then send the message again"},
	} {
		w, run, rec, clk := sayFixture(t)
		w.RecordHook("claude", tc.state, clk.now())
		run.Match["repose_pp="] = sysdep.RunResult{ExitCode: tc.exit}
		out, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "run the tests", Sender: "heracraft", FromOwner: true})
		if err == nil {
			t.Fatalf("exit %d: outcome %+v, want a refusal", tc.exit, out)
		}
		if sysdep.CodeOf(err) != CodeAtDialog || err.Error() != tc.want {
			t.Fatalf("exit %d: refusal %q (%s), want %q (%s)", tc.exit, err.Error(), sysdep.CodeOf(err), tc.want, CodeAtDialog)
		}
		scripts := submitted(run)
		if len(scripts) != 1 {
			t.Fatalf("%d submit scripts, want 1", len(scripts))
		}
		if g, s := strings.Index(scripts[0], "capture-pane"), strings.Index(scripts[0], "send-keys"); g < 0 || s < 0 || g > s {
			t.Fatalf("the screen is not read before the typing:\n%s", scripts[0])
		}
		if _, events, _ := rec.snapshot(); len(events) != 0 {
			t.Fatalf("events = %v, want no delivery", events)
		}
		if n := w.PendingSays(); n != 0 {
			t.Fatalf("%d messages waiting on a dialog, want none", n)
		}
		// A resent command is refused again, not answered "delivered".
		if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "run the tests", FromOwner: true}); sysdep.CodeOf(err) != CodeAtDialog {
			t.Fatalf("resent: %v, want the refusal again", err)
		}
	}
}

// cr-say P2-2: a Claude Code this guestd saw start has sent no
// SessionStart until it reaches its prompt: before that it shows its
// trust dialog or its setup screens (theme, login), which an Enter
// answers. say refuses it without typing; once SessionStart comes, the
// message goes in.
func TestSayRefusesAClaudeThatHasNotStarted(t *testing.T) {
	procs := []fakeProc{{pid: 100, ppid: 1, comm: "bash"}, {pid: 101, ppid: 100, comm: "claude", ticks: 50}}
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	ctx := context.Background()
	w.Refresh(ctx) // the first read of tmux: no window yet
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	clk.advance(Interval)
	w.Refresh(ctx)

	_, err := w.Say(ctx, SayRequest{ID: "s1", Text: "run the tests", FromOwner: true})
	want := "claude has not finished starting, so your message was not typed. Finish its setup with `repose attach todo-app -w claude`, then send the message again"
	if err == nil || err.Error() != want || sysdep.CodeOf(err) != CodeAtDialog {
		t.Fatalf("before SessionStart: %v, want %q", err, want)
	}
	if n := len(submitted(run)); n != 0 {
		t.Fatalf("%d submit scripts before SessionStart, want none", n)
	}
	// cr-say second pass P3-e: a Claude with hooks off never sends one;
	// past StartGrace the screen decides, and the guard is in the script.
	clk.advance(StartGrace)
	if out, err := w.Say(ctx, SayRequest{ID: "s3", Text: "run the tests", FromOwner: true}); err != nil || out.State != SayDelivered || len(submitted(run)) != 1 {
		t.Fatalf("past the grace with no hook: %+v %v, %d scripts", out, err, len(submitted(run)))
	}
	w.RecordHook("claude", "session_start", clk.now())
	out, err := w.Say(ctx, SayRequest{ID: "s2", Text: "run the tests", FromOwner: true})
	if err != nil || out.State != SayDelivered || len(submitted(run)) != 2 {
		t.Fatalf("after SessionStart: %+v %v, %d scripts", out, err, len(submitted(run)))
	}
}

// cr-say P2-3: a message that waited for the end of a turn and met a
// dialog is not dropped in silence: the agent_not_prompted event carries
// the sentence, which ends the message's row in the api.
func TestADrainedRefusalEndsTheMessage(t *testing.T) {
	w, run, rec, clk := sayFixture(t)
	ctx := context.Background()
	w.RecordHook("claude", KindPrompt, clk.now())
	if out, err := w.Say(ctx, SayRequest{ID: "s1", Text: "and squash the fixups", Sender: "heracraft", FromOwner: true}); err != nil || out.State != SayWaiting {
		t.Fatalf("say: %+v %v", out, err)
	}
	run.Match["repose_pp="] = sysdep.RunResult{ExitCode: agentprompt.ExitQuestionDialog}
	w.RecordHook("claude", KindNeedsInput, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	_, events, _ := rec.snapshot()
	want := "claude/claude=agent_not_prompted:claude is asking you a question in its terminal, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again"
	if len(events) != 1 || events[0] != want {
		t.Fatalf("events = %q, want %q", events, want)
	}
	if n := w.PendingSays(); n != 0 {
		t.Fatalf("%d messages still waiting", n)
	}
	for _, e := range events {
		if strings.Contains(e, "squash") {
			t.Fatalf("the message is in an event: %q", e)
		}
	}
}

// Review pass 1, rv-guest P1-1, P2-2: a fresh Gemini CLI, agy, opencode
// or pi reads `running` until its first prompt hook, which only a typed
// prompt brings, so a say that waited for "the end of the turn" waited
// for ever. An agent window with no hook record at all goes through the
// guard at once: typed at its prompt, refused at a first-run screen.
func TestSayReachesAFreshAgentWithNoHookYet(t *testing.T) {
	procs := []fakeProc{{pid: 100, ppid: 1, comm: "bash"}, {pid: 101, ppid: 100, comm: "pi", ticks: 50}}
	w, run, rec, _, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"pi", "101", "pi", "0"})
	ctx := context.Background()
	w.Refresh(ctx)
	out, err := w.Say(ctx, SayRequest{ID: "s1", Text: "run the tests", Sender: "heracraft", FromOwner: true})
	if err != nil || out.State != SayDelivered || len(submitted(run)) != 1 {
		t.Fatalf("a fresh pi: %+v %v, %d scripts, want delivered now", out, err, len(submitted(run)))
	}
	if _, events, _ := rec.snapshot(); len(events) != 1 || events[0] != "pi/pi=agent_prompted:heracraft" {
		t.Fatalf("events = %v", events)
	}
	// At a first-run screen the guard refuses with the attach sentence.
	run.Match["repose_pp="] = sysdep.RunResult{ExitCode: agentprompt.ExitSetupScreen}
	if _, err := w.Say(ctx, SayRequest{ID: "s2", Text: "again", FromOwner: true}); sysdep.CodeOf(err) != CodeAtDialog {
		t.Fatalf("at a first-run screen: %v, want at_dialog", err)
	}
}

// Review pass 1, rv-guest P2-4: a say id answered before a guestd
// restart is answered from the record after it, not typed a second time.
func TestARepeatedSayIdSurvivesARestart(t *testing.T) {
	procs := []fakeProc{{pid: 100, ppid: 1, comm: "bash"}, {pid: 101, ppid: 100, comm: "claude", ticks: 50}}
	w, run, _, clk, paths := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	w.Refresh(context.Background())
	if out, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "run the tests", FromOwner: true}); err != nil || out.State != SayDelivered {
		t.Fatalf("say: %+v %v", out, err)
	}
	// guestd restarts: a new watcher over the same run directory.
	w2 := NewWatcher(paths, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), &recorder{}, quietLog(), clk.now)
	w2.Refresh(context.Background())
	out, err := w2.Say(context.Background(), SayRequest{ID: "s1", Text: "run the tests", FromOwner: true})
	if err != nil || out.State != SayDelivered || out.Window != "claude" {
		t.Fatalf("resent after a restart: %+v %v", out, err)
	}
	if n := len(submitted(run)); n != 1 {
		t.Fatalf("%d submit scripts, want 1: the resend was typed again", n)
	}
}

// rv-guest pass 2 P3-5: a resent say id answers the message's current
// state: one that waited and went in at the turn's end is delivered.
func TestAResentSayIdAnswersTheCurrentState(t *testing.T) {
	w, run, _, clk := sayFixture(t)
	ctx := context.Background()
	w.RecordHook("claude", KindPrompt, clk.now())
	if out, _ := w.Say(ctx, SayRequest{ID: "s1", Text: "and squash", FromOwner: true}); out.State != SayWaiting {
		t.Fatalf("first: %+v", out)
	}
	w.RecordHook("claude", KindCompleted, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	out, err := w.Say(ctx, SayRequest{ID: "s1", Text: "and squash", FromOwner: true})
	if err != nil || out.State != SayDelivered || len(submitted(run)) != 1 {
		t.Fatalf("resent after it went in: %+v %v, %d scripts", out, err, len(submitted(run)))
	}
}

// rv-guest pass 2 P3-6: a window opened since the last refresh is read
// again before say refuses it as "no agent in window ...".
func TestSayReadsAWindowOpenedSinceTheLastRefresh(t *testing.T) {
	procs := []fakeProc{{pid: 100, ppid: 1, comm: "bash"}, {pid: 101, ppid: 100, comm: "opencode", ticks: 50}}
	w, run, _, _, _ := newWatcherFixture(t, procs)
	ctx := context.Background()
	w.Refresh(ctx) // no window yet
	run.Match["list-windows"] = tmuxOutput([4]string{"opencode", "101", "opencode", "0"})
	out, err := w.Say(ctx, SayRequest{ID: "s1", Window: "opencode", Text: "hello", FromOwner: true})
	if err != nil || out.Window != "opencode" {
		t.Fatalf("a window opened a moment ago: %+v %v", out, err)
	}
	if _, err := w.Say(ctx, SayRequest{ID: "s2", Window: "nope", Text: "hello", FromOwner: true}); sysdep.CodeOf(err) != sysdep.CodeNotFound {
		t.Fatalf("a window that is not there: %v", err)
	}
}

// I-2782: a headless one-shot trigger run takes no /say messages. When one is
// working and no interactive agent exists, Say returns headless_trigger naming
// the trigger instead of "no agent is running on this machine". When a headless
// run appears in w.windows, it is excluded from interactive picks. When an
// interactive agent runs beside a headless trigger, unnamed Say reaches the
// interactive agent while targeting the headless trigger refuses cleanly.
func TestSayWhileHeadlessTriggerIsWorking(t *testing.T) {
	ctx := context.Background()

	t.Run("sole headless trigger with no interactive window", func(t *testing.T) {
		w, run, _, _, _ := newWatcherFixture(t, []fakeProc{{pid: 100, ppid: 1, comm: "bash"}})
		w.SetHeadlessRuns(func() map[string]string { return map[string]string{"t-ops-worker": "ops-worker"} })
		w.Refresh(ctx)
		_, err := w.Say(ctx, SayRequest{ID: "h1", Text: "status?", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != CodeHeadlessTrigger {
			t.Fatalf("err = %v (%s), want headless_trigger", err, sysdep.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "ops-worker") || !strings.Contains(err.Error(), "headless") {
			t.Fatalf("message = %q, want trigger name and headless explanation", err.Error())
		}
		if strings.Contains(err.Error(), "--") || strings.Contains(err.Error(), "`") {
			t.Fatalf("message = %q must not contain CLI flags or backticks", err.Error())
		}
		if len(submitted(run)) != 0 {
			t.Fatalf("typed into a headless run")
		}
	})

	t.Run("multiple headless triggers deduplicated and sorted", func(t *testing.T) {
		w, _, _, _, _ := newWatcherFixture(t, []fakeProc{{pid: 100, ppid: 1, comm: "bash"}})
		w.SetHeadlessRuns(func() map[string]string {
			return map[string]string{
				"t-worker":   "worker",
				"t-worker_2": "worker",
				"t-audit":    "audit",
			}
		})
		w.Refresh(ctx)
		_, err := w.Say(ctx, SayRequest{ID: "h2", Text: "hello", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != CodeHeadlessTrigger {
			t.Fatalf("err = %v (%s), want headless_trigger", err, sysdep.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "Triggers audit and worker are running headless") {
			t.Fatalf("message = %q, want sorted deduplicated trigger names", err.Error())
		}
	})

	t.Run("headless run window present in tmux is never typed into", func(t *testing.T) {
		w, run := sayWindows(t, []string{"t-ops"}, "t-ops")
		w.SetHeadlessRuns(func() map[string]string { return map[string]string{"t-ops": "ops"} })
		_, err := w.Say(ctx, SayRequest{ID: "h3", Text: "hello", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != CodeHeadlessTrigger {
			t.Fatalf("err = %v (%s), want headless_trigger", err, sysdep.CodeOf(err))
		}
		if len(submitted(run)) != 0 {
			t.Fatalf("typed into a headless run window: %v", submitted(run))
		}
	})

	t.Run("interactive agent beside a headless trigger", func(t *testing.T) {
		w, run := sayWindows(t, []string{"t-sweep"}, "claude", "t-sweep")
		w.SetHeadlessRuns(func() map[string]string { return map[string]string{"t-sweep": "sweep"} })

		// Unnamed say reaches the interactive claude window.
		out, err := w.Say(ctx, SayRequest{ID: "h4", Text: "hi claude", FromOwner: true})
		if err != nil || out.Window != "claude" {
			t.Fatalf("unnamed say = %+v, err = %v, want delivered to claude", out, err)
		}
		if len(submitted(run)) != 1 {
			t.Fatalf("submitted = %d, want 1", len(submitted(run)))
		}

		// Targeting the headless window or trigger name refuses with headless_trigger.
		for _, target := range []string{"t-sweep", "sweep"} {
			_, err := w.Say(ctx, SayRequest{ID: "h5-" + target, Window: target, Text: "hi", FromOwner: true})
			if err == nil || sysdep.CodeOf(err) != CodeHeadlessTrigger || !strings.Contains(err.Error(), "sweep") {
				t.Fatalf("target %q: err = %v (%s), want headless_trigger naming sweep", target, err, sysdep.CodeOf(err))
			}
		}

		// Targeting an unrelated missing window keeps not_found naming claude.
		_, err = w.Say(ctx, SayRequest{ID: "h6", Window: "codex", Text: "hi", FromOwner: true})
		if err == nil || sysdep.CodeOf(err) != sysdep.CodeNotFound || !strings.Contains(err.Error(), "claude") {
			t.Fatalf("target codex: err = %v (%s), want not_found naming claude", err, sysdep.CodeOf(err))
		}
	})
}
