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
