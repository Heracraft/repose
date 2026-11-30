package httpapi_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// I-1786: the agent relay's machine switch is on by default, PUT turns it
// off and back on, the next start carries it in project_json, and the
// count is of the last day's deliveries an agent sent, not the owner's
// says.
func TestAgentRelaySwitchAndCount(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-relay", "relaysw")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "rl", "class": "small"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create: %+v", op.Error)
	}
	// A machine on the NixOS base has no relay: both routes say so.
	if g := e.do(t, tok, "GET", "/projects/"+pid+"/relay", nil); g.status != 409 || errCode(g) != "conflict" || !strings.Contains(string(g.raw), "runs the NixOS base, which has no agent relay") {
		t.Fatalf("nix get: %d %s", g.status, g.raw)
	}
	if g := e.do(t, tok, "PUT", "/projects/"+pid+"/relay", map[string]any{"on": false}); g.status != 409 {
		t.Fatalf("nix put: %d %s", g.status, g.raw)
	}
	if _, err := e.h.Pool.Exec(ctx, "update projects set guest_runtime = 'erofs' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	if pj := e.lastProjectJSON(t, pid); pj["agent_relay"] != true {
		t.Fatalf("create project_json: %v", pj)
	}

	now := time.Now().UTC()
	for _, ev := range []struct {
		summary string
		ago     time.Duration
	}{
		{"codex w2 (a1b2c3d4e)", time.Minute},
		{"claude (a99887766)", time.Hour},
		{"relaysw", time.Minute},                 // the owner's say
		{"codex w2 (a1b2c3d4e)", 25 * time.Hour}, // older than a day
		{"claude w1 (not an id)", time.Minute},   // not the relay's shape
	} {
		ts := now.Add(-ev.ago)
		if _, err := e.h.Pool.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary, source)
			values ($1, $2, $3, $4, 'agent_prompted', $5, 'guest')`, uuid.New(), uuid.MustParse(pid), ts, ts.Unix(), ev.summary); err != nil {
			t.Fatal(err)
		}
	}

	g := e.do(t, tok, "GET", "/projects/"+pid+"/relay", nil)
	if g.status != 200 || g.body["on"] != true || g.body["messages_24h"] != float64(2) {
		t.Fatalf("get: %d %s", g.status, g.raw)
	}
	if b := e.do(t, tok, "PUT", "/projects/"+pid+"/relay", map[string]any{}); b.status != 400 || errCode(b) != "invalid" {
		t.Fatalf("put without on: %d %s", b.status, b.raw)
	}
	off := e.do(t, tok, "PUT", "/projects/"+pid+"/relay", map[string]any{"on": false})
	if off.status != 200 || off.body["on"] != false || off.body["messages_24h"] != float64(2) {
		t.Fatalf("put off: %d %s", off.status, off.raw)
	}
	if p := e.h.Project(uuid.MustParse(pid)); p.AgentRelay {
		t.Fatal("agent_relay was not stored")
	}
	// Another account's project is not reachable.
	other := e.signIn(t, "sub-relay2", "relaysw2")
	if x := e.do(t, other, "GET", "/projects/"+pid+"/relay", nil); x.status != 404 {
		t.Fatalf("another account: %d %s", x.status, x.raw)
	}
	// The next start carries the switch in project_json too (the start
	// path is the Nix one here; the erofs start writes the same file).
	if _, err := e.h.Pool.Exec(ctx, "update projects set guest_runtime = 'nix' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	if s := e.do(t, tok, "POST", "/projects/"+pid+"/stop", nil); s.status != 202 && s.status != 200 {
		t.Fatalf("stop: %d %s", s.status, s.raw)
	} else if op := e.waitOp(t, s); op.State != "done" {
		t.Fatalf("stop: %+v", op.Error)
	}
	st := e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if op := e.waitOp(t, st); op.State != "done" {
		t.Fatalf("start: %d %s %+v", st.status, st.raw, op.Error)
	}
	if pj := e.lastProjectJSON(t, pid); pj["agent_relay"] != false {
		t.Fatalf("start project_json: %v", pj)
	}
}
