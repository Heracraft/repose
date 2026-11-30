package connectors_test

// Regression (customer review rv-cli P1-1): a standing grant on a machine that keeps
// running past the standing grant's length. The owner's 3 a.m. Grafana
// first responder on an always-on machine.

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
)

func TestStandingGrantStaysLiveOnALongRunningMachine(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	if _, err := e.svc.SetStanding(e.ctx, e.user, "coolify", []connectors.Standing{{ProjectID: e.proj, Scope: "full", MaxDurationS: 8 * 3600}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	live := func() int {
		gs, _ := e.svc.ProjectGrants(e.ctx, e.user, e.proj)
		n := 0
		for _, g := range gs {
			if g.State == "live" {
				n++
			}
		}
		return n
	}
	t.Logf("t=0 after start: live grants %d", live())
	e.advance(8*time.Hour + time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("t=8h01m, machine still running, after Tick: live grants %d", live())
	e.advance(19 * time.Hour)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("t=27h01m, machine still running, after Tick: live grants %d", live())
	if live() == 0 {
		t.Errorf("standing grant for coolify (token): no live grant while the machine runs on; a triggered agent now has no grant until the next start (granted_via %s only at start)", cn.ViaStanding)
	}
}

// rv-web P2-1: narrowing the project list keeps the standing grant,
// paused; ticking the project back gives it again at the next tick.
func TestNarrowingPausesStandingGrants(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	if _, err := e.svc.SetStanding(e.ctx, e.user, "coolify", []connectors.Standing{{ProjectID: e.proj, Scope: "full", MaxDurationS: 3600}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	other := uuid.New()
	e.exec("insert into projects (id, user_id, name, slug, class, state, volume_bytes) values ($1, $2, 'other', 'other', 'small', 'stopped', 1)", other, e.user)
	v, err := e.svc.SetProjects(e.ctx, e.user, "coolify", []uuid.UUID{other})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Standing) != 1 || !v.Standing[0].Paused {
		t.Fatalf("standing after narrowing: %+v", v.Standing)
	}
	gs, _ := e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	if gs[0].State != "ended" {
		t.Fatalf("live grant after narrowing: %+v", gs[0])
	}
	_ = e.svc.Tick(e.ctx)
	if gs, _ := e.svc.ProjectGrants(e.ctx, e.user, e.proj); gs[0].State != "ended" {
		t.Fatal("a paused standing grant was issued")
	}
	if v, err = e.svc.SetProjects(e.ctx, e.user, "coolify", []uuid.UUID{other, e.proj}); err != nil || v.Standing[0].Paused {
		t.Fatalf("tick back: %+v %v", v, err)
	}
	_ = e.svc.Tick(e.ctx)
	gs, _ = e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	if gs[0].State != "live" || gs[0].GrantedVia != cn.ViaStanding {
		t.Fatalf("after ticking back: %+v", gs[0])
	}
}

// rv-web P2-5 and P3-1, rv-cli P2-4 and P2-3: a refused AWS check keeps the
// ARNs; unticking the env default hands it to the kind's other connector;
// unknown keys are refused naming the keys; a setup connector says what is
// next.
func TestReviewInputsAndDefaults(t *testing.T) {
	e := newEnv(t)
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws"})
	if err != nil || !strings.Contains(v.Next, "Not set up yet") || !strings.Contains(v.Next, "/settings/connectors/aws") {
		t.Fatalf("setup next: %+v %v", v, err)
	}
	role := "arn:aws:iam::123456789012:role/repose-viewer"
	if _, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{Inputs: map[string]string{"viewer_role_arn": role}}); code(err) != cn.APIErrCheckFailed {
		t.Fatalf("refused check: %v", err)
	}
	got, _ := e.svc.Get(e.ctx, e.user, "aws")
	if got.Inputs["viewer_role_arn"] != role || got.StatusReason != connectors.ReasonSetup {
		t.Fatalf("ARN not kept: %+v", got)
	}
	_, err = e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Name: "aws-2", Inputs: map[string]string{"url": "https://x.example.com"}})
	if code(err) != "invalid" || !strings.Contains(err.Error(), "take no url") || !strings.Contains(err.Error(), "viewer_role_arn") {
		t.Fatalf("unknown key: %v", err)
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Name: "aws-2", Inputs: map[string]string{"region": "mars-1"}}); code(err) != "invalid" || !strings.Contains(err.Error(), "(region)") {
		t.Fatalf("bad region: %v", err)
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Name: "c1", Token: "t"}); code(err) != "invalid" || !strings.Contains(err.Error(), "(url)") {
		t.Fatalf("missing url names its key: %v", err)
	}
	e.svc.STS = nil
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Name: "aws-2", Inputs: map[string]string{"viewer_role_arn": role}}); err != nil {
		t.Fatal(err)
	}
	f := false
	if _, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{EnvDefault: &f}); err != nil {
		t.Fatal(err)
	}
	a2, _ := e.svc.Get(e.ctx, e.user, "aws-2")
	if !a2.EnvDefault || !a2.HasEnv {
		t.Fatalf("default not handed on: %+v", a2)
	}
}

// rv-web P3-3: a disconnect closes the connector's open grant questions
// as no_connector.
func TestDisconnectClosesGrantQuestions(t *testing.T) {
	e := newEnv(t)
	v := e.connectCoolify("coolify")
	qid := uuid.New()
	e.exec(`insert into questions (id, project_id, guest_id, event_id, agent, text, options, state, expires_at, grant_connector_id, grant_scope, grant_duration_s)
		values ($1, $2, $3, $4, 'claude', 'deploy', '{}', 'pending', now() + interval '10 minutes', $5, 'full', 3600)`, qid, e.proj, e.guest, uuid.New(), uuid.MustParse(v.ID))
	if err := e.svc.Disconnect(e.ctx, e.user, "coolify", false); err != nil {
		t.Fatal(err)
	}
	var st string
	_ = e.pool.QueryRow(e.ctx, "select state from questions where id = $1", qid).Scan(&st)
	if st != "no_connector" {
		t.Fatalf("question %s", st)
	}
}
