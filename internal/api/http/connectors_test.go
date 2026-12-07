package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/api/questions"
	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// lastConnectors is the connector set of the last UpdateConnectors the
// fake host got for guest, and how many it got.
func lastConnectors(cmds []*hostdv1.Command, guest string) ([]*hostdv1.ConnectorDelivery, int) {
	var last []*hostdv1.ConnectorDelivery
	n := 0
	for _, c := range cmds {
		if u := c.GetUpdateConnectors(); u != nil && u.GuestId == guest {
			last, n = u.Connectors, n+1
		}
	}
	return last, n
}

func grantOf(set []*hostdv1.ConnectorDelivery, name string) string {
	for _, d := range set {
		if d.Name == name {
			return d.Grant
		}
	}
	return "absent"
}

// ntfyActions sends m through the real ntfy sender to a recorder and
// returns its Actions header, decoded.
func ntfyActionsOf(t *testing.T, m notify.Message) []map[string]any {
	t.Helper()
	var actions string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actions = r.Header.Get("Actions")
	}))
	defer srv.Close()
	m.NtfyURL = srv.URL + "/topic"
	if err := (&notify.Ntfy{HTTP: srv.Client()}).Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if actions != "" {
		if err := json.Unmarshal([]byte(actions), &out); err != nil {
			t.Fatalf("actions %q: %v", actions, err)
		}
	}
	t.Logf("ntfy Actions header: %s", actions)
	return out
}

// The routes, the refusals, and a grant question end to end: a first grant
// carries no one-tap button and is granted on the dashboard; the grant
// reaches the machine as UpdateConnectors; a repeat carries Grant and Deny
// as one-tap buttons; a question for a connector that does not exist
// closes no_connector.
func TestConnectorRoutesAndGrantQuestions(t *testing.T) {
	a := newAskEnv(t, "cnq")
	pid := a.p.ID.String()
	guest := a.p.GuestID.String()
	if r := a.do(t, a.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"ntfy_url": "https://ntfy.example/topic"}}); r.status != 200 {
		t.Fatalf("set ntfy: %d %s", r.status, r.raw)
	}
	r := a.do(t, a.tok, "GET", "/connectors/kinds", nil)
	if r.status != 200 || !strings.Contains(string(r.raw), `"kind":"coolify"`) || !strings.Contains(string(r.raw), `"kind":"aws"`) {
		t.Fatalf("kinds: %d %s", r.status, r.raw)
	}
	r = a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://dash.example.com"}, "token": "cool-tok-1"})
	if r.status != 201 || r.body["name"] != "coolify" || r.body["status"] != "ok" || strings.Contains(string(r.raw), "cool-tok-1") {
		t.Fatalf("connect: %d %s", r.status, r.raw)
	}
	for name, want := range map[string]string{"sync": "connector_name_reserved", "playwright": "connector_name_reserved", "coolify": "connector_exists"} {
		r = a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "coolify", "name": name, "inputs": map[string]string{"url": "https://d2.example.com"}, "token": "x"})
		e, _ := r.body["error"].(map[string]any)
		if e["code"] != want {
			t.Fatalf("%s: %d %s", name, r.status, r.raw)
		}
		t.Logf("POST /me/connectors name=%s: %d %s", name, r.status, strings.TrimSpace(string(r.raw)))
	}
	r = a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "coolify", "name": "c2", "inputs": map[string]string{"url": "https://d2.example.com"}, "token": "bad-token"})
	if e, _ := r.body["error"].(map[string]any); r.status != 422 || e["code"] != "connector_check_failed" {
		t.Fatalf("bad token: %d %s", r.status, r.raw)
	}

	// The connector reached the running machine with no grant.
	a.h.WaitIdle(a.p.ID)
	set, n := lastConnectors(a.h.Fake.Commands(), guest)
	if n == 0 || grantOf(set, "coolify") != cn.GrantNone {
		t.Fatalf("after connect: %d pushes, %v", n, set)
	}

	// A first grant question (I-1876): one tap, Grant and Deny, and the
	// message leads with repose's facts, the agent's sentence after.
	q1 := uuid.Must(uuid.NewV7())
	a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q1.String(), Agent: "claude", Text: "deploy the fix", TimeoutS: 600, GrantConnector: "coolify"})
	a.h.WaitFor("the grant question", func() bool {
		var n int
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from questions q join events e on e.id = q.event_id where q.id = $1", q1).Scan(&n)
		return n == 1
	})
	m := a.outboxMessage(t, "ntfy", a.eventOf(t, q1))
	acts := ntfyActionsOf(t, m)
	if len(acts) != 2 || acts[0]["action"] != "http" || acts[0]["label"] != questions.GrantYes || m.Question.ConfirmURL != "" {
		t.Fatalf("first grant buttons: %v %q", acts, m.Question.ConfirmURL)
	}
	if facts := questions.GrantFacts("coolify", "full", "", a.p.Slug, cn.DefaultGrantSeconds); !strings.HasPrefix(m.Summary, facts) || !strings.Contains(m.Summary, "deploy the fix") {
		t.Fatalf("summary %q does not lead with %q", m.Summary, facts)
	}
	r = a.do(t, a.tok, "GET", "/projects/"+pid+"/questions", nil)
	if !strings.Contains(string(r.raw), `"grant":{"connector_id"`) || !strings.Contains(string(r.raw), `"confirm":false`) {
		t.Fatalf("question view: %s", r.raw)
	}
	r = a.do(t, a.tok, "POST", "/projects/"+pid+"/questions/"+q1.String()+"/answer", map[string]any{"answer": "Grant"})
	if r.status != 200 || r.body["answer"] != "granted" {
		t.Fatalf("dashboard grant: %d %s", r.status, r.raw)
	}
	a.h.WaitIdle(a.p.ID)
	set, _ = lastConnectors(a.h.Fake.Commands(), guest)
	if grantOf(set, "coolify") != cn.GrantLive {
		t.Fatalf("after the grant: %v", set)
	}
	// The close goes out two seconds after the grant, so the set is at
	// the machine first; the worker's passes are driven by hand here.
	a.h.WaitFor("the answer at the guest", func() bool {
		_ = a.h.Questions.Once(a.h.Ctx)
		aq := a.h.Fake.Answer(q1.String())
		return aq != nil && aq.Status == "answered" && aq.Answer == "granted"
	})
	r = a.do(t, a.tok, "GET", "/projects/"+pid+"/connector-grants", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("grants: %d %s", r.status, r.raw)
	}
	g0 := r.list[0].(map[string]any)
	if g0["state"] != "live" || g0["granted_via"] != "dashboard" {
		t.Fatalf("grant %v", g0)
	}
	// Revoke it on the dashboard; the machine's set loses the grant.
	if r := a.do(t, a.tok, "DELETE", "/projects/"+pid+"/connector-grants/"+g0["id"].(string), nil); r.status != 204 {
		t.Fatalf("revoke: %d %s", r.status, r.raw)
	}
	a.h.WaitIdle(a.p.ID)
	set, _ = lastConnectors(a.h.Fake.Commands(), guest)
	if grantOf(set, "coolify") != cn.GrantNone {
		t.Fatalf("after revoke: %v", set)
	}

	// A repeat: Grant and Deny as one-tap buttons; the Grant link grants.
	q2 := uuid.Must(uuid.NewV7())
	a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q2.String(), Agent: "claude", Text: "deploy again", TimeoutS: 600, GrantConnector: "coolify"})
	a.h.WaitFor("the repeat question", func() bool {
		var n int
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from questions q join events e on e.id = q.event_id where q.id = $1", q2).Scan(&n)
		return n == 1
	})
	m = a.outboxMessage(t, "ntfy", a.eventOf(t, q2))
	acts = ntfyActionsOf(t, m)
	if len(acts) != 2 || acts[0]["action"] != "http" || acts[0]["label"] != "Grant" || acts[1]["label"] != "Deny" {
		t.Fatalf("repeat buttons: %v", acts)
	}
	if code, page := postForm(t, m.Question.Replies[0]); code != 200 {
		t.Fatalf("one tap: %d %s", code, page)
	}
	a.h.WaitIdle(a.p.ID)
	r = a.do(t, a.tok, "GET", "/projects/"+pid+"/connector-grants", nil)
	if g := r.list[0].(map[string]any); g["state"] != "live" || g["granted_via"] != "link" {
		t.Fatalf("one-tap grant %v", g)
	}

	// A scope marked Confirm: Deny in the channel, the dashboard's row as
	// a button, and a Grant from a channel refused with that link.
	d := cn.Lookup("coolify")
	d.Scopes[0].Confirm = true
	t.Cleanup(func() { d.Scopes[0].Confirm = false })
	q4 := uuid.Must(uuid.NewV7())
	a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q4.String(), Agent: "claude", Text: "deploy once more", TimeoutS: 600, GrantConnector: "coolify"})
	a.h.WaitFor("the confirm question", func() bool {
		var n int
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from questions q join events e on e.id = q.event_id where q.id = $1", q4).Scan(&n)
		return n == 1
	})
	m = a.outboxMessage(t, "ntfy", a.eventOf(t, q4))
	acts = ntfyActionsOf(t, m)
	if len(acts) != 2 || acts[0]["label"] != questions.GrantNo || acts[1]["action"] != "view" || !strings.HasSuffix(m.Question.ConfirmURL, "/questions#q-"+q4.String()) {
		t.Fatalf("confirm buttons: %v %q", acts, m.Question.ConfirmURL)
	}
	if _, err := a.h.Questions.Answer(a.h.Ctx, nil, q4, questions.GrantYes, "slack"); err != questions.ErrGrantConfirm {
		t.Fatalf("a confirm grant from slack: %v", err)
	}
	r = a.do(t, a.tok, "POST", "/projects/"+pid+"/questions/"+q4.String()+"/answer", map[string]any{"answer": questions.GrantYes})
	if r.status != 200 || r.body["answer"] != "granted" {
		t.Fatalf("dashboard confirm: %d %s", r.status, r.raw)
	}
	d.Scopes[0].Confirm = false
	a.h.WaitIdle(a.p.ID)

	// A connector that does not exist closes no_connector.
	q3 := uuid.Must(uuid.NewV7())
	a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q3.String(), Agent: "claude", Text: "x", TimeoutS: 600, GrantConnector: "nope"})
	a.h.WaitFor("the no_connector close", func() bool {
		_ = a.h.Questions.Once(a.h.Ctx)
		aq := a.h.Fake.Answer(q3.String())
		return aq != nil && aq.Status == "no_connector"
	})

	// A stop ends the grant and its sid is on the revocation list.
	if op := a.waitOp(t, a.do(t, a.tok, "POST", "/projects/"+pid+"/stop", nil)); op.State != "done" {
		t.Fatalf("stop: %+v", op)
	}
	st, err := a.h.Connectors.State(a.h.Ctx)
	if err != nil || len(st.RevokedSID) < 2 {
		t.Fatalf("revoked after stop %v %v", st.RevokedSID, err)
	}
	r = a.do(t, a.tok, "GET", "/projects/"+pid+"/connector-grants", nil)
	if g := r.list[0].(map[string]any); g["state"] != "live" {
		for _, x := range r.list {
			if x.(map[string]any)["state"] == "live" {
				t.Fatalf("a live grant after stop: %v", x)
			}
		}
	}
	t.Logf("after stop: revoked sids %d, grants %s", len(st.RevokedSID), strings.TrimSpace(string(r.raw)))
}

// UpdateConnectors and the start's connectors field: at a change, at a
// start, at every 30-minute federation token; a resent command_id gets
// the stored result.
func TestUpdateConnectorsPushSites(t *testing.T) {
	// The clock and the issuer go in before the engine starts: the engine
	// reads them from its own goroutine.
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	signer, _ := oidc.NewLocalSigner("k")
	iss := oidc.New("https://id.repose.test", signer)
	iss.Now = now
	a := newAskEnvOpts(t, "cnpush", apitest.Options{Connectors: func(s *connectors.Service) {
		s.Issuer = iss
		s.Now = now
		s.STS = &stubSTS{now: now}
	}})
	pid := a.p.ID.String()
	guest := a.p.GuestID.String()
	r := a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "aws", "inputs": map[string]string{"viewer_role_arn": "arn:aws:iam::123456789012:role/v"}})
	if r.status != 201 {
		t.Fatalf("aws: %d %s", r.status, r.raw)
	}
	a.h.WaitIdle(a.p.ID)
	_, n0 := lastConnectors(a.h.Fake.Commands(), guest)
	if n0 == 0 {
		t.Fatal("no UpdateConnectors at the change")
	}
	r = a.do(t, a.tok, "POST", "/projects/"+pid+"/connector-grants", map[string]any{"connector": "aws", "scope": "viewer", "duration_s": 7200})
	if r.status != 201 || r.body["state"] != "live" {
		t.Fatalf("grant: %d %s", r.status, r.raw)
	}
	a.h.WaitIdle(a.p.ID)
	set, n1 := lastConnectors(a.h.Fake.Commands(), guest)
	if n1 != n0+1 || grantOf(set, "aws") != cn.GrantLive || len(set[0].Files) != 1 || len(set[0].Sealed) == 0 || len(set[0].Env) != 6 {
		t.Fatalf("after grant: %d %+v", n1, set)
	}
	sealed1 := string(set[0].Sealed)
	// 36 minutes on (within 25m of STS expiry), the tick seals fresh
	// credentials and pushes; the env is unchanged (DECISIONS I-1936).
	clock.Add(int64(36 * time.Minute))
	if err := a.h.Connectors.Tick(a.h.Ctx); err != nil {
		t.Fatal(err)
	}
	a.h.WaitIdle(a.p.ID)
	set2, n2 := lastConnectors(a.h.Fake.Commands(), guest)
	if n2 != n1+1 || sealed1 == "" || string(set2[0].Sealed) == sealed1 {
		t.Fatalf("refresh push: %d", n2)
	}
	for i := range set[0].Env {
		if set[0].Env[i].Value != set2[0].Env[i].Value {
			t.Fatalf("env changed on refresh: %v -> %v", set[0].Env[i], set2[0].Env[i])
		}
	}
	t.Logf("UpdateConnectors count: %d after connect, %d after grant, %d after the 30-minute tick; env stable %v", n0, n1, n2, envNames(set2[0].Env))
	// A resent command_id returns the stored result and changes nothing.
	var cmd *hostdv1.Command
	for _, c := range a.h.Fake.Commands() {
		if c.GetUpdateConnectors() != nil {
			cmd = c
		}
	}
	r1 := a.h.Fake.Execute(cmd)
	r2 := a.h.Fake.Execute(cmd)
	if !r1.Ok || r1 != r2 {
		t.Fatalf("resend: %+v %+v", r1, r2)
	}
	t.Logf("resent command_id %s: stored result returned (ok=%v, same=%v)", cmd.CommandId, r2.Ok, r1 == r2)
	// Stop and start: the start carries the set; the grant ended at stop.
	if op := a.waitOp(t, a.do(t, a.tok, "POST", "/projects/"+pid+"/stop", nil)); op.State != "done" {
		t.Fatalf("stop %+v", op)
	}
	if op := a.waitOp(t, a.do(t, a.tok, "POST", "/projects/"+pid+"/start", nil)); op.State != "done" {
		t.Fatalf("start %+v", op)
	}
	var start *hostdv1.StartGuest
	for _, c := range a.h.Fake.Commands() {
		if s := c.GetStartGuest(); s != nil {
			start = s
		}
	}
	if start == nil || len(start.Connectors) != 1 || start.Connectors[0].Name != "aws" || start.Connectors[0].Grant != cn.GrantNone {
		t.Fatalf("StartGuest connectors %+v", start)
	}
	var create *hostdv1.CreateGuest
	for _, c := range a.h.Fake.Commands() {
		if s := c.GetCreateGuest(); s != nil && s.GuestId == guest {
			create = s
		}
	}
	if create == nil {
		t.Fatal("no CreateGuest")
	}
	t.Logf("StartGuest carried %d connector(s): %s grant=%s", len(start.Connectors), start.Connectors[0].Name, start.Connectors[0].Grant)
	// A standing grant is issued at the start that follows.
	if r := a.do(t, a.tok, "PUT", "/me/connectors/aws/standing", map[string]any{"standing": []map[string]any{{"project_id": pid, "scope": "viewer", "max_duration_s": 28800}}}); r.status != 200 {
		t.Fatalf("standing: %d %s", r.status, r.raw)
	}
	if op := a.waitOp(t, a.do(t, a.tok, "POST", "/projects/"+pid+"/stop", nil)); op.State != "done" {
		t.Fatalf("stop %+v", op)
	}
	if op := a.waitOp(t, a.do(t, a.tok, "POST", "/projects/"+pid+"/start", nil)); op.State != "done" {
		t.Fatalf("start %+v", op)
	}
	a.h.WaitIdle(a.p.ID)
	// The standing grant lands after the start op is done; under a loaded
	// full suite the list was read first (r20261207-2), so wait for it.
	a.h.WaitFor("the standing grant listed first", func() bool {
		r = a.do(t, a.tok, "GET", "/projects/"+pid+"/connector-grants", nil)
		if len(r.list) == 0 {
			return false
		}
		g, _ := r.list[0].(map[string]any)
		return g["granted_via"] == "standing"
	})
	set, _ = lastConnectors(a.h.Fake.Commands(), guest)
	if grantOf(set, "aws") != cn.GrantLive {
		t.Fatalf("standing grant not live after start: %v", set)
	}
}

func envNames(es []*hostdv1.ConnectorEnv) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Name)
	}
	return out
}

// The gate: an account without connectors is refused on every route.
func TestConnectorsGate(t *testing.T) {
	a := newAskEnv(t, "cngate")
	a.h.Connectors.Gate.Store(true)
	defer a.h.Connectors.Gate.Store(false)
	r := a.do(t, a.tok, "GET", "/me/connectors", nil)
	if e, _ := r.body["error"].(map[string]any); r.status != 403 || e["code"] != "connectors_not_enabled" {
		t.Fatalf("gate: %d %s", r.status, r.raw)
	}
	t.Logf("GET /me/connectors with the gate shut: %d %s", r.status, strings.TrimSpace(string(r.raw)))
}

// Critic cr-cn-api finding 6: a second grant question while one is open
// closes duplicate (repose-ask exits 7). I-2051: after a Dismiss or a Deny
// the next ask reaches the owner; the sixth counted ask in a minute closes
// rate_limited, and the guest gets the status with the seconds to wait.
func TestGrantQuestionDuplicateRetryAndLimit(t *testing.T) {
	a := newAskEnv(t, "cndup")
	pid := a.p.ID.String()
	guest := a.p.GuestID.String()
	if r := a.do(t, a.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"ntfy_url": "https://ntfy.example/topic"}}); r.status != 200 {
		t.Fatal(r.status)
	}
	if r := a.do(t, a.tok, "POST", "/me/connectors", map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://dash.example.com"}, "token": "t"}); r.status != 201 {
		t.Fatalf("connect %d %s", r.status, r.raw)
	}
	ask := func() uuid.UUID {
		q := uuid.Must(uuid.NewV7())
		a.h.Fake.Ask(&hostdv1.AgentQuestion{GuestId: guest, QuestionId: q.String(), Agent: "claude", Text: "x", TimeoutS: 600, GrantConnector: "coolify"})
		a.h.WaitFor("the question row", func() bool {
			var n int
			_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from questions where id = $1", q).Scan(&n)
			return n == 1
		})
		return q
	}
	state := func(q uuid.UUID) string {
		var s string
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select state from questions where id = $1", q).Scan(&s)
		return s
	}
	qa := ask()
	qb := ask()
	if state(qa) != "pending" || state(qb) != "duplicate" {
		t.Fatalf("duplicate: %s %s", state(qa), state(qb))
	}
	a.h.WaitFor("the duplicate close at the guest", func() bool {
		_ = a.h.Questions.Once(a.h.Ctx)
		aq := a.h.Fake.Answer(qb.String())
		return aq != nil && aq.Status == "duplicate"
	})
	if r := a.do(t, a.tok, "POST", "/projects/"+pid+"/questions/"+qa.String()+"/cancel", nil); r.status != 200 {
		t.Fatalf("dismiss %d %s", r.status, r.raw)
	}
	qc := ask()
	if state(qc) != "pending" {
		t.Fatalf("after a dismiss: %s", state(qc))
	}
	deny := func(q uuid.UUID) {
		t.Helper()
		if r := a.do(t, a.tok, "POST", "/projects/"+pid+"/questions/"+q.String()+"/answer", map[string]any{"answer": "Deny"}); r.status != 200 {
			t.Fatalf("deny %d %s", r.status, r.raw)
		}
	}
	deny(qc)
	// Counted so far: qa and qc; the duplicate qb is not.
	for i := 3; i <= 5; i++ {
		q := ask()
		if state(q) != "pending" {
			t.Fatalf("ask %d after a deny: %s", i, state(q))
		}
		deny(q)
	}
	limited := ask()
	if state(limited) != "rate_limited" {
		t.Fatalf("sixth counted ask in a minute: %s", state(limited))
	}
	a.h.WaitFor("the rate_limited close at the guest", func() bool {
		_ = a.h.Questions.Once(a.h.Ctx)
		aq := a.h.Fake.Answer(limited.String())
		if aq == nil || aq.Status != "rate_limited" {
			return false
		}
		wait, err := strconv.Atoi(aq.Answer)
		return err == nil && wait >= 1 && wait <= 60
	})
}

// stubSTS assumes any role, with numbered credentials that last what was
// asked from now (DECISIONS I-1914).
type stubSTS struct {
	n   atomic.Int64
	now func() time.Time
}

func (s *stubSTS) AssumeRole(context.Context, string, string, string) error { return nil }

func (s *stubSTS) Credentials(_ context.Context, _, _, _, _ string, secs int) (*connectors.AWSCreds, error) {
	n := s.n.Add(1)
	return &connectors.AWSCreds{AccessKeyID: fmt.Sprintf("ASIASTUB%d", n), SecretAccessKey: "s", SessionToken: "t", Expiration: s.now().Add(time.Duration(secs) * time.Second)}, nil
}
