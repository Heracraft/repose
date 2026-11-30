package sample

import (
	"context"
	"testing"
	"time"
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
