package connectors_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/questions"
	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestAutoRead verifies DECISIONS I-2344 across all security invariants:
//   - off by default;
//   - safe narrow :read auto-approves immediately with ViaAutomatic and a
//     quiet grant_auto_read event (zero outbox notifications), idempotent on
//     host resend;
//   - presets (viewer/editor), :edit scopes, and SensitiveRead scopes still ask;
//   - merging a safe :read into a live narrow :edit or SensitiveRead grant
//     caps duration at liveUntil when auto_extend is off (and falls back to
//     interactive ask when < 60s remain);
//   - live editor presets and AWS incompatible pairs (s3:edit + iam:read) are
//     never silently dropped;
//   - bare duration asks (empty --scope) do not auto-extend when auto_extend
//     is off.
func TestAutoRead(t *testing.T) {
	e := newExtendEnv(t)
	e.connectAWSBoth(t)

	// 1. Off by default: safe read asks interactively.
	qid := e.ask(t, "aws", "ec2:read", time.Hour)
	if q := e.question(t, qid); q.State != questions.StatePending {
		t.Fatalf("auto_read off must stay pending: %+v", q)
	}
	if _, err := e.qs.Cancel(e.ctx, e.user, qid, "dashboard"); err != nil {
		t.Fatal(err)
	}

	// 2. Turn on auto_read via Patch.
	on := true
	v, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{AutoRead: &on})
	if err != nil || !v.AutoRead || !v.HasNarrow {
		t.Fatalf("auto-read on: %+v %v", v, err)
	}

	// 3. Case A1 (no live grant): safe narrow :read auto-approves + quiet notice (idempotent on resend).
	var autoQID uuid.UUID
	for i := 0; i < 2; i++ {
		if i == 0 {
			autoQID = e.ask(t, "aws", "ec2:read,secretsmanager:read", 2*time.Hour)
		} else {
			if err := e.qs.OnQuestion(e.ctx, time.Now(), &hostdv1.AgentQuestion{
				GuestId: e.guest.String(), QuestionId: autoQID.String(), Agent: "claude",
				Text: "deploy the fix", TimeoutS: 600, GrantConnector: "aws",
				GrantScope: "ec2:read,secretsmanager:read", GrantDurationS: 2 * 3600,
			}); err != nil {
				t.Fatal(err)
			}
		}
		q := e.question(t, autoQID)
		if q.State != questions.StateAnswered || q.AnsweredVia == nil || *q.AnsweredVia != cn.ViaAutomatic {
			t.Fatalf("pass %d: auto-read question = %+v", i, q)
		}
		g := e.live(t, "aws")
		if g.scope != "ec2:read,secretsmanager:read" || g.via != cn.ViaAutomatic || g.expires.Sub(e.now()) != 2*time.Hour {
			t.Fatalf("pass %d: grant = %+v", i, g)
		}
		notices := e.events(t, questions.KindGrantAutoRead)
		if len(notices) != 1 || !strings.Contains(notices[0], "ec2:read,secretsmanager:read") {
			t.Fatalf("pass %d: notices = %q", i, notices)
		}
	}
	// Quiet notice: zero outbox rows queued for channels!
	var outbox int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1 and e.kind = $2", e.proj, questions.KindGrantAutoRead).Scan(&outbox); err != nil || outbox != 0 {
		t.Fatalf("grant_auto_read must NOT queue channel notifications: outbox=%d (%v)", outbox, err)
	}

	// 4. Case A2 (widening live safe :read): ec2:read,secretsmanager:read + cloudwatch:read -> auto-approved.
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "cloudwatch:read", 4*3600)
	if err != nil || !ask.Auto || !ask.AutoRead || ask.Scope != "cloudwatch:read,ec2:read,secretsmanager:read" || ask.DurationS != 4*3600 {
		t.Fatalf("widen safe read = %+v (%v)", ask, err)
	}

	// 5. Bare time extension (empty --scope) while AutoExtend is false MUST NOT auto-approve!
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "", 8*3600)
	if err != nil || ask.Auto || ask.AutoRead {
		t.Fatalf("bare time extension with auto_extend=false must not auto-approve: %+v (%v)", ask, err)
	}

	// 6. SensitiveRead, presets, and :edit MUST NOT auto-approve!
	for _, sc := range []string{"s3:read:my-bucket", "ssm:read:/prod", "dynamodb:read:users", "sqs:read:jobs", "viewer", "editor", "ec2:edit"} {
		ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", sc, 3600)
		if err != nil || ask.Auto || ask.AutoRead {
			t.Errorf("scope %q must NOT auto-read: %+v (%v)", sc, ask, err)
		}
	}

	// 7. Case B: Live narrow :edit grant (40m left) + safe :read ask for 8h ->
	//    auto-approved, unioned, AND duration CAPPED at 40m (2400s)!
	e.grant(t, "aws", "s3:edit:my-bucket", 40*time.Minute)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 8*3600)
	if err != nil || !ask.Auto || !ask.AutoRead || ask.Scope != "ec2:read,s3:edit:my-bucket" {
		t.Fatalf("live edit + safe read = %+v (%v)", ask, err)
	}
	if ask.DurationS != 40*60 {
		t.Fatalf("merged write+read duration must be capped at 2400s, got %ds", ask.DurationS)
	}

	// 7b. Live narrow :edit with < 60s left -> MUST fall back to normal ask!
	e.grant(t, "aws", "s3:edit:my-bucket", 2*time.Minute)
	e.exec("update connector_grants set expires_at = $1 where project_id = $2 and ended_at is null", e.now().Add(30*time.Second), e.proj)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 3600)
	if err != nil || ask.Auto || ask.AutoRead {
		t.Fatalf("live edit with <60s left must NOT auto-approve: %+v (%v)", ask, err)
	}

	// 7c. Live narrow SensitiveRead (40m left) + safe :read ask for 8h ->
	//     auto-approved, unioned, AND duration CAPPED at 40m!
	e.grant(t, "aws", "s3:read:my-bucket", 40*time.Minute)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 8*3600)
	if err != nil || !ask.Auto || !ask.AutoRead || ask.Scope != "ec2:read,s3:read:my-bucket" || ask.DurationS != 40*60 {
		t.Fatalf("live SensitiveRead + safe read must cap at 2400s: %+v (%v)", ask, err)
	}

	// 7d. Live narrow :edit + incompatible AWS viewerOnly safe read (iam:read) ->
	//     MUST NOT silently drop the live s3:edit grant!
	e.grant(t, "aws", "s3:edit:my-bucket", 40*time.Minute)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "iam:read", 3600)
	if err != nil || ask.Auto || ask.AutoRead {
		t.Fatalf("live s3:edit + incompatible iam:read must NOT auto-drop write grant: %+v (%v)", ask, err)
	}

	// 8. Case C: Live editor preset + safe :read -> MUST NOT auto-drop or extend editor!
	e.grant(t, "aws", "editor", 40*time.Minute)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 4*3600)
	if err != nil || ask.Auto || ask.AutoRead {
		t.Fatalf("live editor preset + safe read must NOT auto-approve: %+v (%v)", ask, err)
	}

	// 8b. Live viewer preset + safe :read -> MUST NOT silently revoke live viewer preset (B9)!
	e.grant(t, "aws", "viewer", 40*time.Minute)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 2*3600)
	if err != nil || ask.Auto || ask.AutoRead {
		t.Fatalf("live viewer preset + safe read must NOT auto-revoke viewer: %+v (%v)", ask, err)
	}

	// 9. Turn off auto_read and verify audit rows.
	off := false
	if v, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{AutoRead: &off}); err != nil || v.AutoRead {
		t.Fatalf("auto-read off: %+v %v", v, err)
	}
	var audits int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from audit_log where action = 'connector_auto_read'").Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("connector_auto_read audit rows = %d (%v)", audits, err)
	}
}

// TestAutoReadGitHubNoMixedEditEscalation verifies B1: because GitHub scoped
// installation tokens apply a single permissions map across every
// repository_id in the grant, auto-read must NEVER union a safe repo:read
// into a live repo:edit (or actions:edit) grant. Pure read-only unions across
// repositories still auto-approve.
func TestAutoReadGitHubNoMixedEditEscalation(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(77, "acme", []string{"acme/app", "acme/prod-infra"}, nil)
	on := true
	if v, err := e.svc.Patch(e.ctx, e.user, "gh-acme", connectors.PatchInput{AutoRead: &on}); err != nil || !v.AutoRead {
		t.Fatalf("github auto-read on: %+v %v", v, err)
	}

	// Pure read-only: no live grant -> auto-approved.
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-acme", "repo:read:acme/app", 3600)
	if err != nil || !ask.Auto || !ask.AutoRead {
		t.Fatalf("github safe read with no live grant = %+v (%v)", ask, err)
	}

	// Pure read-only union: live repo:read:acme/app + ask repo:read:acme/prod-infra -> auto-approved.
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID: e.user, Name: "gh-acme", ProjectID: e.proj,
		Scope: "repo:read:acme/app", DurationS: 3600, Via: cn.ViaDashboard,
	}); err != nil {
		t.Fatal(err)
	}
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "gh-acme", "repo:read:acme/prod-infra", 3600)
	if err != nil || !ask.Auto || !ask.AutoRead || ask.Scope != "repo:read:acme/app,repo:read:acme/prod-infra" {
		t.Fatalf("github pure read union = %+v (%v)", ask, err)
	}

	// Mixed edit + safe read: live repo:edit:acme/app + ask repo:read:acme/prod-infra -> MUST NOT auto-approve!
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID: e.user, Name: "gh-acme", ProjectID: e.proj,
		Scope: "repo:edit:acme/app", DurationS: 3600, Via: cn.ViaDashboard,
	}); err != nil {
		t.Fatal(err)
	}
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "gh-acme", "repo:read:acme/prod-infra", 3600)
	if err != nil || ask.Auto || ask.AutoRead {
		t.Fatalf("github live repo:edit + ask repo:read must NOT auto-approve (would escalate write to prod-infra): %+v (%v)", ask, err)
	}
}

// TestAutoReadRefusedOnNonNarrowKind verifies P3 and Connect-time auto_read:
// enabling --auto-read on a connector kind without narrow scopes is refused on
// both Connect and Patch, while narrow-capable kinds persist AutoRead at Connect.
func TestAutoReadRefusedOnNonNarrowKind(t *testing.T) {
	e := newExtendEnv(t)
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{
		Kind:     string(cn.KindCoolify),
		Name:     "coolify-bad",
		Inputs:   map[string]string{"url": "https://coolify.example.com"},
		Token:    "tok",
		AutoRead: true,
	}); err == nil || !strings.Contains(err.Error(), "narrow scopes") {
		t.Fatalf("expected narrow scopes refusal for coolify Connect AutoRead=true, got %v", err)
	}
	e.connectCoolify("coolify")
	on := true
	if _, err := e.svc.Patch(e.ctx, e.user, "coolify", connectors.PatchInput{AutoRead: &on}); err == nil || !strings.Contains(err.Error(), "narrow scopes") {
		t.Fatalf("expected narrow scopes refusal for coolify --auto-read on, got %v", err)
	}
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{
		Kind:     string(cn.KindAzure),
		Name:     "azure-ar",
		Inputs:   map[string]string{"tenant_id": "00000000-0000-0000-0000-000000000001"},
		AutoRead: true,
	})
	if err != nil || !v.AutoRead || !v.HasNarrow {
		t.Fatalf("azure Connect with AutoRead=true: %+v (%v)", v, err)
	}
}
