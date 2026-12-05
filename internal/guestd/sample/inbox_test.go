package sample

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

const desktopInbox = "/run/user/1000/cc-socks/501.sock"

// inboxCalls are the `guestd claude-inbox` runs the runner was asked
// for, as dev.
func inboxCalls(run *sysdep.FakeRunner) []sysdep.RunSpec {
	var out []sysdep.RunSpec
	for _, c := range run.Calls() {
		if len(c.Argv) == 2 && c.Argv[1] == "claude-inbox" {
			out = append(out, c)
		}
	}
	return out
}

// ENG-256, I-1766: a Claude Code with no terminal whose hooks gave its
// inbox (Claude Desktop's) takes `repose say`: posted to that socket by
// guestd's own binary run as dev, at once, as one JSON request on stdin
// that names the socket, the process and the say id, and records an
// agent_prompted event with the sender, never the text. Before, say
// refused it: "claude runs outside a terminal repose can type into".
func TestSayPostsToAWindowlessClaudesInbox(t *testing.T) {
	w, run, rec, clk, _ := newWatcherFixture(t, desktop)
	w.SetSelf("/usr/local/bin/guestd")
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox}, clk.now())

	out, err := w.Say(context.Background(), SayRequest{ID: "0199aaaa-0000-7000-8000-000000000001", Text: "run the tests", Sender: "heracraft", FromOwner: true})
	if err != nil {
		t.Fatalf("say: %v", err)
	}
	if out.State != SayDelivered || out.Window != "claude" {
		t.Fatalf("outcome = %+v, want delivered to claude", out)
	}
	calls := inboxCalls(run)
	if len(calls) != 1 {
		t.Fatalf("%d claude-inbox runs, want 1 (calls %v)", len(calls), run.Calls())
	}
	c := calls[0]
	if c.User != "dev" || c.Argv[0] != "/usr/local/bin/guestd" {
		t.Fatalf("ran %v as %q, want guestd claude-inbox as dev", c.Argv, c.User)
	}
	var req map[string]any
	if err := json.Unmarshal(c.Stdin, &req); err != nil {
		t.Fatalf("stdin %q: %v", c.Stdin, err)
	}
	if req["socket"] != desktopInbox || req["pid"] != float64(501) || req["msg_id"] != "0199aaaa-0000-7000-8000-000000000001" || req["text"] != "run the tests" || req["from"] != "uds:/run/repose/say-0199aaaa-0000-7000-8000-000000000001.sock" {
		t.Fatalf("request = %v", req)
	}
	if strings.Contains(strings.Join(c.Argv, " "), "run the tests") {
		t.Fatalf("the text is on the command line: %v", c.Argv)
	}
	_, events, _ := rec.snapshot()
	if len(events) != 1 || events[0] != "claude/claude=agent_prompted:heracraft" {
		t.Fatalf("events = %v, want one agent_prompted with the sender", events)
	}
	// A resent command is answered from the record, not posted twice.
	if _, err := w.Say(context.Background(), SayRequest{ID: "0199aaaa-0000-7000-8000-000000000001", Text: "run the tests", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	if n := len(inboxCalls(run)); n != 1 {
		t.Fatalf("%d posts after a resend, want 1", n)
	}
}

// The inbox is named by its agent_id, as `repose ps` shows it, and an
// agent with a window and one without are two agents: an unnamed say is
// refused naming both, the window first.
func TestSayPicksBetweenAWindowAndAnInbox(t *testing.T) {
	procs := append([]fakeProc{
		{pid: 100, ppid: 1, comm: "bash"},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50},
	}, desktop...)
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	w.Refresh(context.Background())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox}, clk.now())
	id := w.WireID(desktopID)

	_, err := w.Say(context.Background(), SayRequest{Text: "hello", FromOwner: true})
	want := "2 agents are running: claude, " + id + " (claude, no terminal). Name one with --agent"
	if err == nil || err.Error() != want || sysdep.CodeOf(err) != sysdep.CodeInvalidArgument {
		t.Fatalf("unnamed: %v, want %q", err, want)
	}
	out, err := w.Say(context.Background(), SayRequest{Window: id, Text: "hello", FromOwner: true})
	if err != nil || out.State != SayDelivered || len(inboxCalls(run)) != 1 {
		t.Fatalf("by id: %+v %v, %d posts", out, err, len(inboxCalls(run)))
	}
	// "claude" is the window's name, so it goes to the window.
	out, err = w.Say(context.Background(), SayRequest{Window: "claude", Text: "hello", FromOwner: true})
	if err != nil || out.Window != "claude" || len(inboxCalls(run)) != 1 || len(submitted(run)) != 1 {
		t.Fatalf("by window: %+v %v, %d posts, %d typed", out, err, len(inboxCalls(run)), len(submitted(run)))
	}
}

// A session gone from under its record (exit 3: no key file, nothing on
// the socket) is refused as no longer running, and nothing is recorded.
// An agent with no terminal and no inbox keeps I-1676's refusal.
func TestSayToAGoneInboxAndToNoInbox(t *testing.T) {
	w, run, rec, clk, _ := newWatcherFixture(t, desktop)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox}, clk.now())
	run.Match["claude-inbox"] = sysdep.RunResult{ExitCode: 3}
	_, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "hello", FromOwner: true})
	if err == nil || err.Error() != "claude is no longer running" || sysdep.CodeOf(err) != sysdep.CodeNotFound {
		t.Fatalf("gone: %v", err)
	}
	if _, events, _ := rec.snapshot(); len(events) != 0 {
		t.Fatalf("events = %v, want none", events)
	}

	w2, _, _, clk2, _ := newWatcherFixture(t, desktop)
	w2.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID}, clk2.now())
	if _, err := w2.Say(context.Background(), SayRequest{Text: "hello", FromOwner: true}); err == nil || err.Error() != "claude runs outside a terminal repose can type into" {
		t.Fatalf("no inbox: %v", err)
	}
}

// ENG-257's marker: the prompt hook an inbox delivery starts carries
// nothing that says it was not typed, so the registry remembers the
// delivery. TakeDelivered answers true once per delivery, for that
// process only, and not after DeliveredWithin.
func TestTakeDeliveredMarksTheSaysPrompt(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox}, clk.now())
	if w.TakeDelivered(desktopID, clk.now()) {
		t.Fatal("a prompt with no delivery before it is marked")
	}
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "hello", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	if w.TakeDelivered("999:1", clk.now()) {
		t.Fatal("another process's prompt is marked")
	}
	if !w.TakeDelivered(desktopID, clk.now().Add(time.Second)) {
		t.Fatal("the delivered message's prompt is not marked")
	}
	if w.TakeDelivered(desktopID, clk.now().Add(2*time.Second)) {
		t.Fatal("the next prompt, typed, is marked too")
	}
	if _, err := w.Say(context.Background(), SayRequest{ID: "s2", Text: "again", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	if w.TakeDelivered(desktopID, clk.now().Add(DeliveredWithin+time.Second)) {
		t.Fatal("a prompt long after the delivery is marked")
	}
}

// A Remote Control session under a window's own claude (I-1772) has an
// inbox too, but the window is how the user names that agent: an unnamed
// say goes to the window, not a two-agent refusal, and the session's
// agent_id still reaches its inbox.
func TestSayLeavesARemoteControlSessionToItsWindow(t *testing.T) {
	procs := append([]fakeProc{
		{pid: 100, ppid: 1, comm: "bash"},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50},
	}, desktop...)
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	w.Refresh(context.Background())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox, InWindow: true}, clk.now())

	out, err := w.Say(context.Background(), SayRequest{Text: "hello", FromOwner: true})
	if err != nil || out.Window != "claude" || len(submitted(run)) != 1 || len(inboxCalls(run)) != 0 {
		t.Fatalf("unnamed: %+v %v, %d typed, %d posted", out, err, len(submitted(run)), len(inboxCalls(run)))
	}
	if _, err := w.Say(context.Background(), SayRequest{Window: w.WireID(desktopID), Text: "hello", FromOwner: true}); err != nil || len(inboxCalls(run)) != 1 {
		t.Fatalf("by id: %v, %d posted", err, len(inboxCalls(run)))
	}
}

// cr-relay P3-9: the delivery's own prompt hook fires before the turn's
// Stop, idle or mid-turn (measured on 2.1.330 and 2.1.332). A Stop that
// finds the mark still armed, past DeliveredSettle, clears it, so a
// message the session held never eats the user's next real prompt; a Stop
// that races the delivery keeps it.
func TestATurnEndClearsAnUnusedDeliveryMark(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	hook := func(kind string, at time.Time) {
		w.RecordAgentHook(AgentHook{Agent: "claude", Kind: kind, Proc: desktopID, Inbox: desktopInbox}, at)
	}
	hook(KindSessionStart, clk.now())
	if _, err := w.Say(context.Background(), SayRequest{ID: "s1", Text: "hello", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	hook(KindCompleted, clk.now().Add(2*time.Second)) // races the delivery
	hook(KindCompleted, clk.now().Add(DeliveredSettle+time.Second))
	if w.TakeDelivered(desktopID, clk.now().Add(DeliveredSettle+2*time.Second)) {
		t.Fatal("the user's next prompt after a turn end is taken as the delivery")
	}

	w2, _, _, clk2, _ := newWatcherFixture(t, desktop)
	w2.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox}, clk2.now())
	if _, err := w2.Say(context.Background(), SayRequest{ID: "s1", Text: "hello", FromOwner: true}); err != nil {
		t.Fatal(err)
	}
	w2.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindCompleted, Proc: desktopID}, clk2.now().Add(2*time.Second))
	if !w2.TakeDelivered(desktopID, clk2.now().Add(3*time.Second)) {
		t.Fatal("a Stop that raced the delivery cleared its mark")
	}
}

// cr-say second pass P1: an owner's second "continue" is a second message.
// Claude Code drops a repeat by sender and text, so two say ids with the
// same text go out under two senders.
func TestTwoSaysWithOneTextAreTwoSenders(t *testing.T) {
	w, run, _, clk, _ := newWatcherFixture(t, desktop)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: desktopInbox}, clk.now())
	for _, id := range []string{"0199aaaa-0000-7000-8000-00000000000a", "0199aaaa-0000-7000-8000-00000000000b"} {
		if _, err := w.Say(context.Background(), SayRequest{ID: id, Text: "continue", FromOwner: true}); err != nil {
			t.Fatal(err)
		}
	}
	calls := inboxCalls(run)
	if len(calls) != 2 {
		t.Fatalf("%d posts, want 2", len(calls))
	}
	var from [2]string
	for i, c := range calls {
		var req map[string]any
		if err := json.Unmarshal(c.Stdin, &req); err != nil {
			t.Fatal(err)
		}
		from[i], _ = req["from"].(string)
	}
	if from[0] == from[1] || from[0] == "" {
		t.Fatalf("senders %q and %q, want two", from[0], from[1])
	}
}
