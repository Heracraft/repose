package httpapi_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// TestWindowlessAgentsCarryTheirStartAndInbox (I-1784, rv-web P2-1,
// P3-3): GET /projects/:id lists an agent with no terminal with when it
// started and whether its machine can post to its inbox, so the
// dashboard can tell two Claude Desktop sessions apart and leave out one
// it cannot reach. A window's agent carries neither.
func TestWindowlessAgentsCarryTheirStartAndInbox(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-desk", "desk")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "two-desk", "class": "small"})
	if r.status/100 != 2 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	var createOp string
	if err := e.h.Pool.QueryRow(ctx, "select id::text from ops where project_id = $1 and kind = 'create'", pid).Scan(&createOp); err != nil {
		t.Fatal(err)
	}
	if op := e.h.WaitOp(uuid.MustParse(createOp)); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	e.h.WaitIdle(uuid.MustParse(pid))
	p := e.h.Project(uuid.MustParse(pid))
	agents := `[{"agent":"claude","window":"claude","state":"idle","agent_id":"tmux:claude","terminal":"tmux:claude"},
		{"agent":"claude","window":"","state":"idle","agent_id":"a0000000000000001","terminal":"","started_at":"2026-11-30T09:12:00Z","inbox":"true"},
		{"agent":"claude","window":"","state":"working","agent_id":"a0000000000000002","terminal":"","started_at":"2026-11-30T10:40:00Z"}]`
	if _, err := e.h.Pool.Exec(ctx, "insert into meter_samples (ts, project_id, host_id, state, class, guestd_ok, agents) values (now(), $1, $2, 'running', 'small', true, $3::jsonb)", pid, p.HostID, agents); err != nil {
		t.Fatal(err)
	}
	g := e.do(t, tok, "GET", "/projects/"+pid, nil)
	sig, _ := g.body["signals"].(map[string]any)
	list, _ := sig["agents"].([]any)
	if len(list) != 3 {
		t.Fatalf("agents: %s", g.raw)
	}
	win, a1, a2 := list[0].(map[string]any), list[1].(map[string]any), list[2].(map[string]any)
	if _, ok := win["started_at"]; ok {
		t.Errorf("window agent has started_at: %v", win)
	}
	if win["inbox"] != nil {
		t.Errorf("window agent has inbox: %v", win)
	}
	if a1["started_at"] != "2026-11-30T09:12:00Z" || a1["inbox"] != true {
		t.Errorf("first windowless = %v, want started_at and inbox true", a1)
	}
	if a2["started_at"] != "2026-11-30T10:40:00Z" || a2["inbox"] != false {
		t.Errorf("second windowless = %v, want started_at and inbox false", a2)
	}
	// An event from one of them names it by its agent_id (I-1784).
	if _, err := e.h.Pool.Exec(ctx, "insert into events (id, project_id, ts, ts_second, kind, agent, summary, source, agent_id) values ($1, $2, now(), 1, 'completed', 'claude', 'done', 'host', 'a0000000000000002')", uuid.Must(uuid.NewV7()), pid); err != nil {
		t.Fatal(err)
	}
	ev := e.do(t, tok, "GET", "/projects/"+pid+"/events?kind=completed", nil)
	var list2 []map[string]any
	if err := json.Unmarshal(ev.raw, &list2); err != nil || len(list2) != 1 || list2[0]["agent_id"] != "a0000000000000002" {
		t.Errorf("events = %s, want one with agent_id a0000000000000002", ev.raw)
	}
}
