package httpapi_test

import (
	"testing"

	httpapi "github.com/heracraft/repose/internal/api/http"

	"github.com/heracraft/repose/internal/api/ops"
)

// TestStartAgentRoute: POST /projects/{id}/agents starts the project's
// default agent, or the one asked for, in an agent op whose result says
// whether its window was already open; refuses what hostd would and a
// machine that is not running (DECISIONS I-1702).
func TestStartAgentRoute(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-agent", "agent")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "agents", "class": "small"})
	id := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create: %+v", op.Error)
	}
	if n := len(e.h.Fake.StartAgents()); n != 0 {
		t.Fatalf("a create without start_agent started %d agents", n)
	}
	// The default agent, claude, already runs in the fake guest.
	r = e.do(t, tok, "POST", "/projects/"+id+"/agents", nil)
	if r.status != 202 || r.body["agent"] != "claude" {
		t.Fatalf("start the default agent: %d %s", r.status, r.raw)
	}
	op := e.waitOp(t, r)
	if op.State != "done" || op.Kind != ops.KindAgent || op.Result["existed"] != true || op.Result["window"] != "claude" {
		t.Fatalf("agent op: %s %+v %v", op.State, op.Error, op.Result)
	}
	r = e.do(t, tok, "POST", "/projects/"+id+"/agents", map[string]any{"agent": "codex"})
	if op := e.waitOp(t, r); op.State != "done" || op.Result["existed"] != false || op.Result["agent"] != "codex" {
		t.Fatalf("start codex: %s %+v %v", op.State, op.Error, op.Result)
	}
	// remote_control is read and dropped for one release (I-2614): a
	// dashboard tab from before Remote Control left sends it, and gets
	// its agent and no refusal, with any agent.
	for i, body := range []map[string]any{
		{"agent": "claude", "remote_control": true},
		{"agent": "codex", "remote_control": true},
		{"remote_control": false},
	} {
		r = e.do(t, tok, "POST", "/projects/"+id+"/agents", body)
		if r.status != 202 {
			t.Fatalf("%v: %d %s, want 202", body, r.status, r.raw)
		}
		op := e.waitOp(t, r)
		if op.State != "done" {
			t.Fatalf("%v: %s %+v", body, op.State, op.Error)
		}
		if _, kept := op.Params["remote_control"]; kept {
			t.Fatalf("%v: the op kept remote_control", body)
		}
		if got := e.h.Fake.StartAgents(); len(got) != 3+i || got[2+i].GetSlug() != "agents" {
			t.Fatalf("commands %v", got)
		}
	}
	for _, c := range []struct {
		body   map[string]any
		status int
		reason string
	}{
		{map[string]any{"agent": "vim"}, 400, "agent"},
		// agy is on the Ubuntu base only, and this machine runs NixOS (I-1762).
		{map[string]any{"agent": "agy"}, 400, "agent_not_on_base"},
	} {
		if r := e.do(t, tok, "POST", "/projects/"+id+"/agents", c.body); r.status != c.status || detailOf(t, r)["reason"] != c.reason {
			t.Fatalf("%v: %d %s, want %d %s", c.body, r.status, r.raw, c.status, c.reason)
		}
	}
	// The decoder is strict, which is why remote_control is still read:
	// a field the api never had is a 400.
	if r := e.do(t, tok, "POST", "/projects/"+id+"/agents", map[string]any{"agent": "claude", "remote_controls": true}); r.status != 400 {
		t.Fatalf("an unknown field: %d %s, want 400", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/projects/"+id+"/agents", map[string]any{"agent": "agy"}); errMessage(r) != httpapi.MsgNoAgyOnNix {
		t.Fatalf("agy on NixOS: %d %s", r.status, r.raw)
	}
	// On the Ubuntu base agy starts as any other; a hostd from before agy
	// says so plainly rather than listing the agents it knows.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set guest_runtime = 'erofs' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", "/projects/"+id+"/agents", map[string]any{"agent": "agy"})
	if op := e.waitOp(t, r); op.State != "done" || op.Result["agent"] != "agy" {
		t.Fatalf("agy on the Ubuntu base: %s %+v %v", op.State, op.Error, op.Result)
	}
	e.h.Fake.SetStartAgentFailure("invalid_argument", "agent must be one of claude, opencode, codex, gemini, pi")
	r = e.do(t, tok, "POST", "/projects/"+id+"/agents", map[string]any{"agent": "agy"})
	if op := e.waitOp(t, r); op.State != "error" || op.Error["message"] != ops.AgentUnknownToHostMessage {
		t.Fatalf("a hostd from before agy: %s %+v", op.State, op.Error)
	}
	// A hostd from before StartAgent says so in words a user can act on.
	e.h.Fake.SetStartAgentFailure("invalid_argument", "unknown command")
	r = e.do(t, tok, "POST", "/projects/"+id+"/agents", map[string]any{"agent": "pi"})
	if op := e.waitOp(t, r); op.State != "error" || op.Error["message"] != ops.AgentOldHostMessage {
		t.Fatalf("an old hostd: %s %+v", op.State, op.Error)
	}
	e.h.Fake.SetStartAgentFailure("", "")
	e.waitOp(t, e.do(t, tok, "POST", "/projects/"+id+"/stop", nil))
	if r := e.do(t, tok, "POST", "/projects/"+id+"/agents", nil); r.status != 409 || detailOf(t, r)["reason"] != "not_running" {
		t.Fatalf("a stopped machine: %d %s, want 409 not_running", r.status, r.raw)
	}
}

// TestCreateStartsTheAgent: a create with start_agent ends by starting
// agent_default, and an agent that does not start leaves the machine made
// with the reason in the op's result (DECISIONS I-1702).
func TestCreateStartsTheAgent(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-made", "made")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "made", "class": "small", "agent_default": "opencode", "start_agent": true})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	made := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" || op.Result["agent"] != "opencode" || op.Result["existed"] != false {
		t.Fatalf("create with an agent: %s %+v %v", op.State, op.Error, op.Result)
	}
	if got := e.h.Fake.StartAgents(); len(got) != 1 || got[0].GetAgent() != "opencode" {
		t.Fatalf("commands %v", got)
	}
	e.h.Fake.SetStartAgentFailure("no_terminal", "the machine's tmux session did not start within 60 seconds")
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "made-2", "class": "small", "start_agent": true, "remote_control": true})
	op := e.waitOp(t, r)
	if op.State != "done" || op.Result["agent_error"] != "no_terminal: the machine's tmux session did not start within 60 seconds" {
		t.Fatalf("a create whose agent did not start: %s %+v %v", op.State, op.Error, op.Result)
	}
	// remote_control alone was a 400 while it meant something; read and
	// dropped, it is a plain create that starts no agent (I-2614).
	before := len(e.h.Fake.StartAgents())
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "made-3", "class": "small", "remote_control": true})
	if r.status != 201 {
		t.Fatalf("remote_control without start_agent: %d %s, want 201", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" || len(e.h.Fake.StartAgents()) != before {
		t.Fatalf("remote_control without start_agent: %s %+v, %d agents started", op.State, op.Error, len(e.h.Fake.StartAgents())-before)
	}
	// agy as the default of a machine on the NixOS base, started now or
	// not, at create and at PATCH (review pass 1): refused, nothing stored.
	if r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "made-4", "class": "small", "agent_default": "agy"}); r.status != 400 || detailOf(t, r)["reason"] != "agent_not_on_base" || errMessage(r) != httpapi.MsgNoAgyForNewNix {
		t.Fatalf("create with agent_default agy on NixOS: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "PATCH", "/projects/"+made, map[string]any{"agent_default": "agy"}); r.status != 400 || errMessage(r) != httpapi.MsgNoAgyOnNix {
		t.Fatalf("PATCH agent_default agy on NixOS: %d %s", r.status, r.raw)
	}
	if got := e.do(t, tok, "GET", "/projects/"+made, nil).body["agent_default"]; got != "opencode" {
		t.Fatalf("agent_default after the refused PATCH = %v", got)
	}
}
