//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// `repose say` against the fake api (DECISIONS I-1144): the three lines
// a sender reads, and the refusals.

func sayTestEnv(t *testing.T) (*Env, *Project, *fakeapi.Fake, *discardWriter) {
	t.Helper()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, p := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out, e.ErrOut = out, &discardWriter{}
	return e, p, fake, out
}

// TestSayToAnIdleAgent: the message reaches the agent and the line names
// the window it went to, once, with nothing after it.
func TestSayToAnIdleAgent(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	if err := SayCmd(context.Background(), e, p.Name, "", "run the tests before you commit"); err != nil {
		t.Fatalf("say: %v", err)
	}
	if got := out.buf.String(); got != "Sent to claude.\n" {
		t.Fatalf("output = %q", got)
	}
	says := fake.Says()
	if len(says) != 1 || says[0].Text != "run the tests before you commit" || says[0].Window != "claude" {
		t.Fatalf("the api got %+v", says)
	}
}

// TestSayToAWorkingAgent: the message waits, and the line says when it
// goes in rather than leaving the sender to guess.
func TestSayToAWorkingAgent(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	fake.SetSayState("waiting", false)
	if err := SayCmd(context.Background(), e, p.Name, "", "and squash the fixups"); err != nil {
		t.Fatalf("say: %v", err)
	}
	if got := out.buf.String(); got != "claude is working. Your message goes in at the end of the turn.\n" {
		t.Fatalf("output = %q", got)
	}

	// A second one while the first waits says what became of the first.
	out.buf.Reset()
	fake.SetSayState("waiting", true)
	if err := SayCmd(context.Background(), e, p.Name, "", "no, leave them"); err != nil {
		t.Fatalf("say: %v", err)
	}
	want := "claude is working. Your message goes in at the end of the turn, in place of the one that was waiting.\n"
	if got := out.buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

// TestSayNamesTheAgentsWhenThereIsMoreThanOne: the refusal is the
// machine's own sentence, which lists the windows, so the sender can
// pick one with --agent and does not have to go and look.
func TestSayNamesTheAgentsWhenThereIsMoreThanOne(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	fake.SetSayAgents("claude", "codex-2")
	err := SayCmd(context.Background(), e, p.Name, "", "hello")
	if err == nil {
		t.Fatal("a machine with two agents took a message that named neither")
	}
	if !strings.Contains(err.Error(), "claude") || !strings.Contains(err.Error(), "codex-2") {
		t.Fatalf("refusal %q names neither window", err)
	}
	if out.buf.Len() != 0 {
		t.Fatalf("a refusal printed on stdout: %q", out.buf.String())
	}
	// The api keeps a refused message as `failed` (cr-say P3-6).
	if s := fake.Says(); len(s) != 1 || s[0].State != "failed" {
		t.Fatalf("stored for a refused say: %+v, want one failed row", s)
	}

	// Named, it goes through.
	if err := SayCmd(context.Background(), e, p.Name, "codex-2", "hello"); err != nil {
		t.Fatalf("say --agent: %v", err)
	}
	if got := out.buf.String(); got != "Sent to codex-2.\n" {
		t.Fatalf("output = %q", got)
	}
}

// TestSayWithNoAgentOrNoMachine: a machine running no agent, and one
// that is not running, are both refused before anything is typed.
func TestSayWithNoAgentOrNoMachine(t *testing.T) {
	e, p, fake, _ := sayTestEnv(t)
	fake.SetSayAgents()
	if err := SayCmd(context.Background(), e, p.Name, "", "hello"); err == nil || !strings.Contains(err.Error(), "No agent is running") {
		t.Fatalf("with no agent: %v", err)
	}
	var usage cobraUsageError
	if err := SayCmd(context.Background(), e, p.Name, "", "  "); !errors.As(err, &usage) {
		t.Fatalf("an empty message: %v, want a usage error (exit 2)", err)
	}
}

// I-2782: when a headless trigger run is working and no interactive agent
// exists, repose say prints the actionable headless trigger refusal directly.
func TestSayWhileHeadlessTriggerWorking(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	fake.SetSayAgents()
	fake.SetHeadlessMinBase("2026.12.05")
	fake.SetBaseVersion(p.ID, "2026.12.10")
	headless := true
	if _, err := e.Client.PutTrigger(context.Background(), p.ID, TriggerInput{
		Name: "ops-worker", Kind: "schedule", Spec: "daily 03:00", Headless: &headless,
	}); err != nil {
		t.Fatalf("add trigger: %v", err)
	}
	fake.AddTriggerRun(p.ID, "ops-worker", fakeapi.FakeTriggerRun{
		Source: "hand", State: "working", Window: "t-ops-worker",
	})
	err := SayCmd(context.Background(), e, p.Name, "", "status?")
	if err == nil {
		t.Fatal("expected refusal while headless trigger is working")
	}
	want := "Trigger ops-worker is running headless (one-shot) and takes no messages. Fire a new trigger run, or start an interactive agent session to message it."
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if out.buf.Len() != 0 {
		t.Fatalf("unexpected stdout: %q", out.buf.String())
	}
}

// TestSayToAnAgentAtItsDialog (ENG-232, I-1764): the machine typed
// nothing because the Enter would have answered the agent's dialog, and
// the sender reads the machine's sentence as one line, with no code.
func TestSayToAnAgentAtItsDialog(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	fake.SetSayDialog("trust")
	err := SayCmd(context.Background(), e, p.Name, "", "run the tests")
	want := "claude is asking whether you trust the folder it started in, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again."
	if err == nil || err.Error() != want {
		t.Fatalf("refusal %v, want %q", err, want)
	}
	if s := fake.Says(); out.buf.Len() != 0 || len(s) != 1 || s[0].State != "failed" {
		t.Fatalf("stdout %q, stored %+v", out.buf.String(), s)
	}
}

// TestSayToAClaudeWithNoTerminal (ENG-256, I-1766): a Claude Code with
// no terminal is named by its agent_id and takes the message through
// its inbox, which the line names by the agent.
func TestSayToAClaudeWithNoTerminal(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	fake.SetAgents(p.ID, []fakeapi.AgentSignal{{Agent: "claude", State: "idle", AgentID: "a3e81b07c4d29f560"}})
	if err := SayCmd(context.Background(), e, p.Name, "a3e81b07c4d29f560", "run the tests"); err != nil {
		t.Fatalf("say: %v", err)
	}
	if got := out.buf.String(); got != "Sent to claude.\n" {
		t.Fatalf("output = %q", got)
	}
	if s := fake.Says(); len(s) != 1 || s[0].Window != "claude" {
		t.Fatalf("the api got %+v", s)
	}
}

// Review pass 1, rv-cli P3-4: a refusal that starts with a window's name
// keeps it as the name it is ("claude-2 is asking ...", not "Claude-2").
func TestSayRefusalKeepsTheWindowName(t *testing.T) {
	for in, want := range map[string]string{
		"claude-2 is asking you a question in its terminal": "claude-2 is asking you a question in its terminal",
		"agy has not finished starting":                     "agy has not finished starting",
		"t-nightly is asking whether you trust the folder":  "t-nightly is asking whether you trust the folder",
		"no agent is running on this machine":               "No agent is running on this machine",
	} {
		if got := sayRefusalLine(in); got != want {
			t.Errorf("sayRefusalLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// Review pass 1, rv-cli P3-6: a message over 4 KB is the sender's to
// shorten: one sentence, exit 2, and nothing sent.
func TestSayRefusesATooLongMessageItself(t *testing.T) {
	e, p, fake, _ := sayTestEnv(t)
	err := SayCmd(context.Background(), e, p.Name, "", strings.Repeat("x", 5000))
	var usage cobraUsageError
	if !errors.As(err, &usage) || err.Error() != "A message is at most 4 KB; this one is 5000 bytes." {
		t.Fatalf("5000 bytes: %v, want a usage error (exit 2) with one sentence", err)
	}
	if n := len(fake.Says()); n != 0 {
		t.Fatalf("%d stored", n)
	}
}

// Review pass 1, rv-cli P3-5: a say to a stopped machine exits 5, as the
// exit-code table says and cli.md now says too.
func TestSayToAStoppedMachineExits5(t *testing.T) {
	e, p, fake, _ := sayTestEnv(t)
	fake.SetState(p.ID, "stopped")
	if err := SayCmd(context.Background(), e, p.Name, "", "hello"); exitCodeOf(err) != 5 {
		t.Fatalf("a stopped machine: %v (exit %d), want exit 5", err, exitCodeOf(err))
	}
}

// Review pass 1, rv-cli P3-10: the fake answers as guestd does. A Claude
// Code with no terminal is the one agent when it is the only one, and
// the delivery is an agent_prompted event; beside a window, the refusal
// names both, the windowless one by its agent_id; a Claude that has not
// finished starting is refused in guestd's words.
func TestSayAgainstTheFakeMirrorsGuestd(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	desktop := fakeapi.AgentSignal{Agent: "claude", State: "idle", AgentID: "a3e81b07c4d29f560"}
	fake.SetSayAgents()
	fake.SetAgents(p.ID, []fakeapi.AgentSignal{desktop})
	if err := SayCmd(context.Background(), e, p.Name, "", "run the tests"); err != nil || out.buf.String() != "Sent to claude.\n" {
		t.Fatalf("the only agent, windowless: %v %q", err, out.buf.String())
	}
	if n := countEvents(fake, p.ID, "agent_prompted"); n != 1 {
		t.Fatalf("%d agent_prompted events, want 1", n)
	}

	fake.SetSayAgents("claude")
	err := SayCmd(context.Background(), e, p.Name, "", "hello")
	if err == nil || !strings.Contains(err.Error(), "claude, a3e81b07c4d29f560 (claude, no terminal)") {
		t.Fatalf("a window and a windowless claude: %v", err)
	}

	fake.SetSayDialog("setup")
	t.Cleanup(func() { fake.SetSayDialog("") })
	err = SayCmd(context.Background(), e, p.Name, "claude", "hello")
	if err == nil || !strings.HasPrefix(err.Error(), "claude has not finished starting, so your message was not typed.") {
		t.Fatalf("not started: %v", err)
	}
}

func countEvents(fake *fakeapi.Fake, projectID, kind string) int {
	n := 0
	for _, k := range fake.EventKinds(projectID) {
		if k == kind {
			n++
		}
	}
	return n
}
