package httpapi_test

import (
	"testing"

	"github.com/google/uuid"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Regression (critic cr-cn-api finding 1): a project-bound API token with the agents scope answers a
// FIRST grant question (which the design says only the dashboard may
// confirm) and the grant is issued.
func TestTokenCannotAnswerAGrantQuestion(t *testing.T) {
	a := newAskEnv(t, "crit")
	pid := a.p.ID.String()
	guest := a.p.GuestID.String()
	r := a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://dash.example.com"}, "token": "cool-tok-1"})
	if r.status != 201 {
		t.Fatalf("connect: %d %s", r.status, r.raw)
	}
	r = a.do(t, a.tok, "POST", "/me/tokens", map[string]any{"name": "agent", "scopes": []string{"agents"}, "project_id": pid})
	if r.status != 201 {
		t.Fatalf("token: %d %s", r.status, r.raw)
	}
	api := r.body["token"].(string)
	// The token may not grant directly (tokenNever):
	r = a.do(t, api, "POST", "/projects/"+pid+"/connector-grants", map[string]any{"connector": "coolify"})
	t.Logf("direct grant with token: %d %s", r.status, r.raw)
	q1 := uuid.Must(uuid.NewV7())
	a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q1.String(), Agent: "claude", Text: "x", TimeoutS: 600, GrantConnector: "coolify", GrantScope: ""})
	a.h.WaitFor("q", func() bool {
		var n int
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from questions where id = $1", q1).Scan(&n)
		return n == 1
	})
	r = a.do(t, api, "POST", "/projects/"+pid+"/questions/"+q1.String()+"/answer", map[string]any{"answer": "Grant"})
	t.Logf("first-grant answer with agents token: %d %s", r.status, r.raw)
	if e, _ := r.body["error"].(map[string]any); r.status != 403 || e["code"] != "forbidden" {
		t.Errorf("a token's grant answer: %d %s", r.status, r.raw)
	}
	// Even claiming via cli, and Deny too: no grant answer from a token.
	for _, b := range []map[string]any{{"answer": "Grant", "via": "cli"}, {"answer": "Deny"}} {
		if r := a.do(t, api, "POST", "/projects/"+pid+"/questions/"+q1.String()+"/answer", b); r.status != 403 {
			t.Errorf("token answer %v: %d %s", b, r.status, r.raw)
		}
	}
	r = a.do(t, a.tok, "GET", "/projects/"+pid+"/connector-grants", nil)
	t.Logf("grants after: %d %s", r.status, r.raw)
	if len(r.list) > 0 {
		t.Errorf("HOLE: a token confirmed a first grant: %v", r.list[0])
	}
}
