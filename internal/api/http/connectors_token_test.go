package httpapi_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/questions"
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

// grantsProbe reads the question's row while the grant is being issued.
type grantsProbe struct {
	questions.Grants
	during func(qid uuid.UUID)
}

func (g grantsProbe) IssueFromQuestion(ctx context.Context, projectID, questionID, connectorID uuid.UUID, scope string, durationS int, via string) (uuid.UUID, error) {
	g.during(questionID)
	return g.Grants.IssueFromQuestion(ctx, projectID, questionID, connectorID, scope, durationS, via)
}

// Critic cr-cn-api round 2, N1: while the grant is issued, the claimed
// question already has a close time (a minute out), so a crash there
// still delivers it; and a token's dismissal is recorded as the token's.
func TestGrantClaimHasAFallbackAndTokenDismissIsTheTokens(t *testing.T) {
	a := newAskEnv(t, "cnclaim")
	pid := a.p.ID.String()
	guest := a.p.GuestID.String()
	if r := a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://dash.example.com"}, "token": "t"}); r.status != 201 {
		t.Fatal(r.status)
	}
	var fallback *time.Time
	orig := a.h.Questions.Grants
	a.h.Questions.Grants = grantsProbe{Grants: orig, during: func(qid uuid.UUID) {
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select deliver_next_at from questions where id = $1", qid).Scan(&fallback)
	}}
	defer func() { a.h.Questions.Grants = orig }()
	ask := func() uuid.UUID {
		q := uuid.Must(uuid.NewV7())
		a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q.String(), Agent: "claude", Text: "x", TimeoutS: 600, GrantConnector: "coolify"})
		a.h.WaitFor("q", func() bool {
			var n int
			_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from questions where id = $1", q).Scan(&n)
			return n == 1
		})
		return q
	}
	q1 := ask()
	if r := a.do(t, a.tok, "POST", "/projects/"+pid+"/questions/"+q1.String()+"/answer", map[string]any{"answer": "Grant"}); r.status != 200 {
		t.Fatalf("grant %d %s", r.status, r.raw)
	}
	if fallback == nil || time.Until(*fallback) < 30*time.Second {
		t.Fatalf("no fallback close time while issuing: %v", fallback)
	}
	t.Logf("while the grant was issued the close was due at %s", fallback.Format(time.RFC3339))
	r := a.do(t, a.tok, "POST", "/me/tokens", map[string]any{"name": "agent2", "scopes": []string{"agents"}, "project_id": pid})
	api := r.body["token"].(string)
	q2 := ask()
	if r := a.do(t, api, "POST", "/projects/"+pid+"/questions/"+q2.String()+"/cancel", map[string]any{"via": "dashboard"}); r.status != 200 || r.body["answered_via"] != "token" {
		t.Fatalf("token dismiss: %d %s", r.status, r.raw)
	}
}
