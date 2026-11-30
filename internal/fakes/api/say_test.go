package api

import (
	"testing"
	"time"
)

// TestFakeListsSays (I-1604): GET /projects/:id/says answers as the api
// does: newest first, a replaced row moved to `replaced`, `limit`
// honoured and refused outside 1..100, another account's project not
// found; and SetSayReply ends the agent's turn with the reply.
func TestFakeListsSays(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p := mkProject(t, f, tok, "talk", "github.com/a/talk")
	path := "/v1/projects/" + p.ID + "/says"

	var empty struct{ Says []Say }
	call(t, f, "GET", path, tok, nil).json(t, &empty)
	if empty.Says == nil || len(empty.Says) != 0 {
		t.Fatalf("empty list = %#v, want says: []", empty.Says)
	}

	f.SetSayState("waiting", false)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/say", tok, map[string]string{"text": "first"}), 200)
	f.SetSayState("waiting", true)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/say", tok, map[string]string{"text": "second"}), 200)

	var got struct{ Says []Say }
	r := call(t, f, "GET", path, tok, nil)
	want(t, r, 200)
	r.json(t, &got)
	if len(got.Says) != 2 || got.Says[0].Text != "second" || got.Says[0].State != "waiting" ||
		got.Says[1].Text != "first" || got.Says[1].State != "replaced" {
		t.Fatalf("says = %+v", got.Says)
	}
	call(t, f, "GET", path+"?limit=1", tok, nil).json(t, &got)
	if len(got.Says) != 1 {
		t.Fatalf("limit=1 gave %d", len(got.Says))
	}
	for _, bad := range []string{"0", "101", "x"} {
		wantErr(t, call(t, f, "GET", path+"?limit="+bad, tok, nil), 400, "invalid")
	}

	f.SetSayState("delivered", false)
	f.SetSayReply("done", 10*time.Millisecond)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/say", tok, map[string]string{"text": "third"}), 200)
	deadline := time.Now().Add(2 * time.Second)
	for {
		var evs []Event
		call(t, f, "GET", "/v1/projects/"+p.ID+"/events?kind=completed", tok, nil).json(t, &evs)
		if len(evs) == 1 && evs[0].Summary == "done" && evs[0].Window == "claude" && evs[0].Agent == "claude" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reply event: %+v", evs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestFakeSaysKeepTheirReasonAndAgent (I-1784, rv-web P2-1, P3-3, P3-7):
// as the api, a failed message is listed with its reason and the
// machine's sentence; a message to a Claude Code with no terminal keeps
// the agent_id it went to; a windowless Claude whose hooks gave no inbox
// is served with inbox false (and refused); and a waiting message the
// machine dropped at the end of a turn moves to failed with its reason.
func TestFakeSaysKeepTheirReasonAndAgent(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p := mkProject(t, f, tok, "desk", "github.com/a/desk")
	f.SetAgents(p.ID, []AgentSignal{
		{Agent: "claude", Window: "claude", State: "idle", AgentID: "tmux:claude", Terminal: "tmux:claude"},
		{Agent: "claude", State: "idle", AgentID: "a0000000000000001", StartedAt: "2026-11-30T09:12:00Z"},
		{Agent: "claude", State: "idle", AgentID: "a0000000000000002", StartedAt: "2026-11-30T10:40:00Z"},
	})
	f.SetSayNoInbox("a0000000000000002")
	var proj struct {
		Signals struct{ Agents []AgentSignal }
	}
	call(t, f, "GET", "/v1/projects/"+p.ID, tok, nil).json(t, &proj)
	inbox := map[string]any{}
	for _, a := range proj.Signals.Agents {
		if a.Inbox != nil {
			inbox[a.AgentID] = *a.Inbox
		} else {
			inbox[a.AgentID] = nil
		}
	}
	if inbox["tmux:claude"] != nil || inbox["a0000000000000001"] != true || inbox["a0000000000000002"] != false {
		t.Fatalf("inbox = %v, want none for the window, true, false", inbox)
	}

	say := "/v1/projects/" + p.ID + "/say"
	var s Say
	r := call(t, f, "POST", say, tok, map[string]string{"text": "to one", "agent": "a0000000000000001"})
	want(t, r, 200)
	r.json(t, &s)
	if s.AgentID != "a0000000000000001" || s.Window != "claude" {
		t.Fatalf("say to desktop = %+v, want window claude and its agent_id", s)
	}
	wantErr(t, call(t, f, "POST", say, tok, map[string]string{"text": "to two", "agent": "a0000000000000002"}), 409, "conflict")

	f.SetSayState("waiting", false)
	want(t, call(t, f, "POST", say, tok, map[string]string{"text": "later", "agent": "claude"}), 200)
	why := "claude is asking you a question in its terminal, so your message was not typed. Answer it with `repose attach desk -w claude`, then send the message again"
	f.DropWaitingSay(p.ID, "claude", why)

	var got struct{ Says []Say }
	call(t, f, "GET", "/v1/projects/"+p.ID+"/says", tok, nil).json(t, &got)
	if len(got.Says) != 3 {
		t.Fatalf("says = %+v", got.Says)
	}
	dropped, refused, desk := got.Says[0], got.Says[1], got.Says[2]
	if dropped.State != "failed" || dropped.Reason != "not_prompted" || dropped.Detail != why {
		t.Errorf("dropped = %+v, want failed, not_prompted and the sentence", dropped)
	}
	if refused.State != "failed" || refused.Reason != "no_agent" || refused.Detail != "claude runs outside a terminal repose can type into" || refused.AgentID != "a0000000000000002" {
		t.Errorf("refused = %+v, want no_agent with the machine's sentence and its agent_id", refused)
	}
	if desk.Reason != "" || desk.Detail != "" {
		t.Errorf("delivered = %+v, want no reason", desk)
	}
}
