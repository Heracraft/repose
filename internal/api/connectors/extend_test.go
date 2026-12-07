package connectors_test

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/questions"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/fakes/sts"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// extendEnv is env with the questions service on top, the way the api
// wires them, and an owner with a channel on.
type extendEnv struct {
	*env
	qs *questions.Service
}

func newExtendEnv(t *testing.T) *extendEnv {
	e := newEnv(t)
	e.exec("update users set ntfy_url = 'https://ntfy.example/t' where id = $1", e.user)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	qs := questions.New(e.pool, events.New(e.pool, metrics.NewNop(), log), nil, log)
	qs.Grants = e.svc
	return &extendEnv{env: e, qs: qs}
}

// connectAWSBoth connects AWS with a viewer and an editor role, both
// trusting repose.
func (e *extendEnv) connectAWSBoth(t *testing.T) {
	t.Helper()
	viewer, editor := "arn:aws:iam::123456789012:role/v", "arn:aws:iam::123456789012:role/e"
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Name: "aws", Inputs: map[string]string{"viewer_role_arn": viewer, "editor_role_arn": editor}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range v.Scopes {
		role := viewer
		if sc.Name == "editor" {
			role = editor
		}
		e.sts.AddRole(role, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: sc.Sub})
	}
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); err != nil {
		t.Fatal(err)
	}
}

func (e *extendEnv) grant(t *testing.T, name, scope string, d time.Duration) *connectors.GrantView {
	t.Helper()
	g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: name, ProjectID: e.proj, Scope: scope, DurationS: int(d / time.Second), Via: cn.ViaCLI})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (e *extendEnv) ask(t *testing.T, name, scope string, d time.Duration) uuid.UUID {
	t.Helper()
	qid := uuid.Must(uuid.NewV7())
	if err := e.qs.OnQuestion(e.ctx, time.Now(), &hostdv1.AgentQuestion{GuestId: e.guest.String(), QuestionId: qid.String(), Agent: "claude", Text: "deploy the fix",
		TimeoutS: 600, GrantConnector: name, GrantScope: scope, GrantDurationS: uint32(d / time.Second)}); err != nil {
		t.Fatal(err)
	}
	return qid
}

type liveRow struct {
	id      uuid.UUID
	scope   string
	expires time.Time
	via     string
}

func (e *extendEnv) live(t *testing.T, name string) liveRow {
	t.Helper()
	var r liveRow
	if err := e.pool.QueryRow(e.ctx, `select g.id, g.scope, g.expires_at, g.granted_via from connector_grants g join connectors c on c.id = g.connector_id
		where c.name = $1 and g.project_id = $2 and g.ended_at is null`, name, e.proj).Scan(&r.id, &r.scope, &r.expires, &r.via); err != nil {
		t.Fatal(err)
	}
	return r
}

func (e *extendEnv) question(t *testing.T, qid uuid.UUID) *questions.Question {
	t.Helper()
	q, err := e.qs.Get(e.ctx, nil, qid)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// events of kind for the project, with their summaries.
func (e *extendEnv) events(t *testing.T, kind string) []string {
	t.Helper()
	rows, err := e.pool.Query(e.ctx, "select summary from events where project_id = $1 and kind = $2", e.proj, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// TestGrantExtensionAsksTheOwner is DECISIONS I-2048: an ask while the
// machine has a live grant is an extension question that names the live
// grant; Grant replaces it (end reason replaced), Deny leaves it as it
// was; an ask with no scope keeps the live grant's scope.
func TestGrantExtensionAsksTheOwner(t *testing.T) {
	e := newExtendEnv(t)
	e.connectGrafana()
	e.grant(t, "grafana", "editor", time.Hour)
	before := e.live(t, "grafana")

	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "grafana", "", 24*3600)
	if err != nil || ask.Scope != "editor" || ask.LiveScope != "editor" || !ask.LiveUntil.Equal(before.expires) || ask.Auto {
		t.Fatalf("no scope named on a live editor grant: %+v %v", ask, err)
	}

	qid := e.ask(t, "grafana", "editor", 24*time.Hour)
	q := e.question(t, qid)
	if q.State != questions.StatePending || q.Grant == nil || q.Grant.LiveScope != "editor" || q.Grant.LiveUntil == nil || !q.Grant.LiveUntil.Equal(before.expires) {
		t.Fatalf("extension question: %+v grant %+v", q, q.Grant)
	}
	qs := e.events(t, "agent_question")
	if len(qs) != 1 || !strings.Contains(qs[0], questions.UTCTime(before.expires)) {
		t.Fatalf("the owner's question names the live grant's end: %q", qs)
	}
	t.Logf("question: %q", qs[0])

	// Deny: the live grant stays as it was.
	if _, err := e.qs.Answer(e.ctx, &e.user, qid, questions.GrantNo, "dashboard"); err != nil {
		t.Fatal(err)
	}
	if after := e.live(t, "grafana"); after.id != before.id || !after.expires.Equal(before.expires) {
		t.Fatalf("a no changed the live grant: %+v -> %+v", before, after)
	}

	// Grant (a second machine-side ask after the cool-off): the live
	// grant is replaced by one 24 hours long.
	e.exec("update questions set answered_at = now() - interval '11 minutes' where id = $1", qid)
	qid = e.ask(t, "grafana", "editor", 24*time.Hour)
	if _, err := e.qs.Answer(e.ctx, &e.user, qid, questions.GrantYes, "dashboard"); err != nil {
		t.Fatal(err)
	}
	after := e.live(t, "grafana")
	if after.id == before.id || after.scope != "editor" || after.expires.Sub(e.now()) != 24*time.Hour {
		t.Fatalf("granted: %+v", after)
	}
	var reason string
	if err := e.pool.QueryRow(e.ctx, "select end_reason from connector_grants where id = $1", before.id).Scan(&reason); err != nil || reason != cn.EndReplaced {
		t.Fatalf("the old grant ended %q (%v)", reason, err)
	}
	if n := e.events(t, questions.KindGrantExtended); len(n) != 0 {
		t.Fatalf("a tapped extension sends no automatic notice: %q", n)
	}
}

// TestAutoExtend is DECISIONS I-2050: with the connector's auto-extend on,
// an ask for more time at the live grant's scope is granted with nobody
// asked, through a dashboard-only scope too, and the owner gets one
// notice; a wider scope, or an ask with no live grant, still asks.
func TestAutoExtend(t *testing.T) {
	e := newExtendEnv(t)
	e.connectAWSBoth(t)
	on := true
	v, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{AutoExtend: &on})
	if err != nil || !v.AutoExtend {
		t.Fatalf("auto-extend on: %+v %v", v, err)
	}

	// No live grant: an ordinary question.
	qid := e.ask(t, "aws", "viewer", time.Hour)
	if q := e.question(t, qid); q.State != questions.StatePending || q.Grant.LiveScope != "" {
		t.Fatalf("no live grant: %+v", q)
	}
	if _, err := e.qs.Cancel(e.ctx, e.user, qid, "dashboard"); err != nil {
		t.Fatal(err)
	}

	// Live editor until an hour from now; the agent asks for 24 hours.
	e.grant(t, "aws", "editor", time.Hour)
	before := e.live(t, "aws")
	for i := 0; i < 2; i++ { // the second is the host's resend
		qid = func() uuid.UUID {
			if i == 0 {
				return e.ask(t, "aws", "editor", 24*time.Hour)
			}
			if err := e.qs.OnQuestion(e.ctx, time.Now(), &hostdv1.AgentQuestion{GuestId: e.guest.String(), QuestionId: qid.String(), Agent: "claude", Text: "deploy the fix",
				TimeoutS: 600, GrantConnector: "aws", GrantScope: "editor", GrantDurationS: 24 * 3600}); err != nil {
				t.Fatal(err)
			}
			return qid
		}()
		q := e.question(t, qid)
		if q.State != questions.StateAnswered || q.AnsweredVia == nil || *q.AnsweredVia != cn.ViaAutomatic {
			t.Fatalf("pass %d: auto-extended question %+v", i, q)
		}
		after := e.live(t, "aws")
		if after.id == before.id || after.scope != "editor" || after.via != cn.ViaAutomatic || after.expires.Sub(e.now()) != 24*time.Hour {
			t.Fatalf("pass %d: grant %+v", i, after)
		}
		notices := e.events(t, questions.KindGrantExtended)
		if len(notices) != 1 || !strings.Contains(notices[0], questions.UTCTime(before.expires)) || !strings.Contains(notices[0], "deploy the fix") {
			t.Fatalf("pass %d: notices %q", i, notices)
		}
		if i == 0 {
			t.Logf("notice: %q", notices[0])
		}
	}
	var outbox int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1 and e.kind = $2", e.proj, questions.KindGrantExtended).Scan(&outbox); err != nil || outbox != 1 {
		t.Fatalf("the notice is queued for the owner's channel: %d (%v)", outbox, err)
	}

	// Live viewer; the agent asks for editor: a wider scope always asks.
	e.grant(t, "aws", "viewer", time.Hour)
	qid = e.ask(t, "aws", "editor", 2*time.Hour)
	if q := e.question(t, qid); q.State != questions.StatePending || q.Grant.LiveScope != "viewer" || !q.Grant.Confirm {
		t.Fatalf("a wider scope: %+v %+v", q, q.Grant)
	}
	if e.live(t, "aws").scope != "viewer" {
		t.Fatal("a wider ask changed the live grant before an answer")
	}

	off := false
	if v, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{AutoExtend: &off}); err != nil || v.AutoExtend {
		t.Fatalf("auto-extend off: %+v %v", v, err)
	}
	var audits int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from audit_log where action = 'connector_auto_extend'").Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audit rows %d (%v)", audits, err)
	}
}
