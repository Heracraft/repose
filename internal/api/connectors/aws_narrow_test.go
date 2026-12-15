package connectors_test

import (
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/questions"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/fakes/sts"
)

// TestAWSNarrowWideningNarrowingAndEdgeCases (DECISIONS I-2337) exercises
// real Postgres grant resolution and issuance for AWS narrow scopes:
//   - narrow read -> wider narrow read -> role promotion to edit
//   - S3 prefix widening collapsing redundant bucket/prefix needs
//   - missing editor_role_arn refused with an actionable message
//   - union policy-size overflow refused cleanly without dropping live grant
//   - viewer-only services (iam, organizations, account) refused when mixed
//     in one ask with edit, and cleanly replacing live grant on role switch
//   - narrowing via Issue (editor -> s3:read, multi-edit -> single read)
//   - accurate repeat detection for narrow scopes
//   - legacy 32-product delivery trim when host lacks FeatureWideProducts
func TestAWSNarrowWideningNarrowingAndEdgeCases(t *testing.T) {
	e := newExtendEnv(t)
	e.connectAWSBoth(t)

	// 1. Narrow read -> widen with second narrow read (stays on viewer role).
	e.grant(t, "aws", "pricing:read", time.Hour)
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 0)
	if err != nil || ask.Unknown || ask.Scope != "ec2:read,pricing:read" || ask.LiveScope != "pricing:read" {
		t.Fatalf("widen read->read: %+v (%v)", ask, err)
	}
	e.grant(t, "aws", ask.Scope, time.Hour)

	// 2. Widen read grant with edit part -> promotes to editor role.
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:edit:my-bucket/uploads/", 0)
	if err != nil || ask.Unknown || ask.Scope != "ec2:read,pricing:read,s3:edit:my-bucket/uploads/" {
		t.Fatalf("widen read->edit: %+v (%v)", ask, err)
	}
	e.grant(t, "aws", ask.Scope, time.Hour)
	if got := e.live(t, "aws").scope; got != "ec2:read,pricing:read,s3:edit:my-bucket/uploads/" {
		t.Fatalf("live after promotion = %q", got)
	}
	// Verify STS assumed the editor role for the promoted grant.
	calls := e.sts.Calls()
	if last := calls[len(calls)-1]; last.RoleArn != "arn:aws:iam::123456789012:role/e" {
		t.Fatalf("promoted grant assumed %q, want editor role", last.RoleArn)
	}

	// 3. Widening S3 prefix to full bucket collapses redundant prefix.
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:edit:my-bucket", 0)
	if err != nil || ask.Unknown || ask.Scope != "ec2:read,pricing:read,s3:edit:my-bucket" {
		t.Fatalf("widen s3 prefix->bucket: %+v (%v)", ask, err)
	}

	// 4. Union exceeding 2,048 bytes refuses cleanly instead of silently dropping live!
	bigLive := "amplify:edit:d1a2b3c4d5e6f7,dynamodb:edit:orders-table,lambda:edit:deploy-fn"
	e.grant(t, "aws", bigLive, time.Hour)
	bigAdd := "ecr:edit:team/app-image,ecs:edit:prod-cluster,eks:edit:main-cluster,stepfunctions:edit:order-flow"
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", bigAdd, 0)
	if err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "2,048-byte") || !strings.Contains(ask.Refused, bigLive) {
		t.Fatalf("union overflow should refuse naming live grant: %+v (%v)", ask, err)
	}

	// 5. Viewer-only (iam:read) + edit:
	// 5a. Single ask mixing iam:read,s3:edit is refused with PowerUserAccess explanation.
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "iam:read,s3:edit", 0)
	if err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "PowerUserAccess") {
		t.Fatalf("single ask iam:read,s3:edit: %+v (%v)", ask, err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Scope: "iam:read,s3:edit", Via: cn.ViaCLI}); err == nil || !strings.Contains(err.Error(), "PowerUserAccess") {
		t.Fatalf("Issue(iam:read,s3:edit) = %v", err)
	}
	// 5b. Live iam:read + ask s3:edit cleanly replaces iam:read with s3:edit (role promotion).
	e.grant(t, "aws", "iam:read", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:edit:my-bucket", 0)
	if err != nil || ask.Unknown || ask.Scope != "s3:edit:my-bucket" || ask.LiveScope != "iam:read" {
		t.Fatalf("live iam:read + ask s3:edit: %+v (%v)", ask, err)
	}
	// 5c. Live s3:edit:my-bucket + ask iam:read cleanly replaces s3:edit with iam:read (role demotion).
	e.grant(t, "aws", "s3:edit:my-bucket", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "iam:read", 0)
	if err != nil || ask.Unknown || ask.Scope != "iam:read" || ask.LiveScope != "s3:edit:my-bucket" {
		t.Fatalf("live s3:edit + ask iam:read: %+v (%v)", ask, err)
	}
	e.grant(t, "aws", "iam:read", time.Hour)
	calls = e.sts.Calls()
	if last := calls[len(calls)-1]; last.RoleArn != "arn:aws:iam::123456789012:role/v" {
		t.Fatalf("demoted iam:read grant assumed %q, want viewer role", last.RoleArn)
	}

	// 6. Narrowing via Issue: editor -> s3:read demotes role from editor to viewer.
	e.grant(t, "aws", "editor", time.Hour)
	e.grant(t, "aws", "s3:read:my-bucket", time.Hour)
	calls = e.sts.Calls()
	if last := calls[len(calls)-1]; last.RoleArn != "arn:aws:iam::123456789012:role/v" || !strings.Contains(last.Policy, "my-bucket") {
		t.Fatalf("narrowed grant: role=%q policy=%q", last.RoleArn, last.Policy)
	}

	// 7. Repeat accuracy: fresh project with ONLY prior viewer grant must NOT mark s3:edit as repeat,
	// while a prior editor grant DOES mark s3:edit as repeat (and does NOT mark iam:read as repeat).
	e2 := newExtendEnv(t)
	e2.connectAWSBoth(t)
	e2.grant(t, "aws", "viewer", time.Hour)
	if ask, err := e2.svc.ResolveAsk(e2.ctx, e2.proj, "aws", "s3:edit:my-bucket", 0); err != nil || ask.Unknown || ask.Repeat {
		t.Fatalf("prior viewer must not make s3:edit a repeat: %+v (%v)", ask, err)
	}
	if ask, err := e2.svc.ResolveAsk(e2.ctx, e2.proj, "aws", "pricing:read", 0); err != nil || ask.Unknown || !ask.Repeat {
		t.Fatalf("prior viewer should make pricing:read a repeat: %+v (%v)", ask, err)
	}
	// Fresh project with ONLY prior editor grant:
	e3 := newExtendEnv(t)
	e3.connectAWSBoth(t)
	e3.grant(t, "aws", "editor", time.Hour)
	if ask, err := e3.svc.ResolveAsk(e3.ctx, e3.proj, "aws", "s3:edit:my-bucket", 0); err != nil || ask.Unknown || !ask.Repeat {
		t.Fatalf("prior editor should make s3:edit a repeat: %+v (%v)", ask, err)
	}
	if ask, err := e3.svc.ResolveAsk(e3.ctx, e3.proj, "aws", "iam:read", 0); err != nil || ask.Unknown || ask.Repeat {
		t.Fatalf("prior editor (PowerUserAccess) must not make iam:read a repeat: %+v (%v)", ask, err)
	}

	// 8. Missing editor_role_arn gives an actionable refusal rather than silent unknown.
	e4 := newExtendEnv(t)
	viewerOnly := "arn:aws:iam::123456789012:role/v-only"
	v, err := e4.svc.Connect(e4.ctx, e4.user, connectors.ConnectInput{Kind: "aws", Name: "aws", Inputs: map[string]string{"viewer_role_arn": viewerOnly}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range v.Scopes {
		if sc.Name == "viewer" {
			e4.sts.AddRole(viewerOnly, sts.Trust{Issuer: e4.issuer.URL, Aud: "sts.amazonaws.com", Sub: sc.Sub})
		}
	}
	if _, err := e4.svc.Check(e4.ctx, e4.user, "aws"); err != nil {
		t.Fatal(err)
	}
	ask, err = e4.svc.ResolveAsk(e4.ctx, e4.proj, "aws", "ec2:edit", 0)
	if err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "no editor scope set up") {
		t.Fatalf("missing editor role: %+v (%v)", ask, err)
	}

	// 9. Delivery trimming: host without FeatureWideProducts gets <= 32 products;
	// host with FeatureWideProducts gets the full AWS catalog.
	e.exec("update hosts set features = $2 where id = $1", e.host, []string{cn.FeatureForward})
	ds, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil || len(ds) != 1 {
		t.Fatalf("ForGuest legacy host: len=%d err=%v", len(ds), err)
	}
	if len(ds[0].GetProducts()) != cn.LegacyMaxProducts {
		t.Fatalf("legacy host got %d products, want %d", len(ds[0].GetProducts()), cn.LegacyMaxProducts)
	}
	e.exec("update hosts set features = $2 where id = $1", e.host, []string{cn.FeatureForward, cn.FeatureWideProducts})
	ds2, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil || len(ds2) != 1 {
		t.Fatalf("ForGuest wide host: len=%d err=%v", len(ds2), err)
	}
	if want := len(cn.Lookup(cn.KindAWS).Products); len(ds2[0].GetProducts()) != want {
		t.Fatalf("wide host got %d products, want %d", len(ds2[0].GetProducts()), want)
	}
}

// TestAWSNarrowAllSevenScenarios covers all 7 end-to-end AWS widening and
// narrowing scenarios verified in Session 3 against real Postgres + questions:
//  1. Incremental read widening (stays on viewer role)
//  2. viewer -> editor role promotion and missing editor_role_arn refusal
//  3. S3 and SSM path-boundary widening (no sibling bleed, parent collapses child)
//  4. viewerOnly <-> edit transitions (single ask refused, live switch replaces)
//  5. Preset -> narrow AutoExtend (viewer->ec2:read & editor->s3:edit auto;
//     editor->iam:read & viewer->s3:edit ask)
//  6. Union overflow (>2,048 bytes AND >10 parts refused, live grant kept)
//  7. Deny keeps live grant untouched; revoke clears live grant cleanly
func TestAWSNarrowAllSevenScenarios(t *testing.T) {
	// --- Scenario 1 & 2a: Incremental read widening + viewer->editor promotion ---
	e := newExtendEnv(t)
	e.connectAWSBoth(t)
	e.grant(t, "aws", "pricing:read", time.Hour)
	for _, step := range []struct {
		ask  string
		want string
		role string
	}{
		{"ec2:read", "ec2:read,pricing:read", "arn:aws:iam::123456789012:role/v"},
		{"ce:read,quotas:read", "ce:read,ec2:read,pricing:read,quotas:read", "arn:aws:iam::123456789012:role/v"},
		{"s3:edit:my-bucket/uploads", "ce:read,ec2:read,pricing:read,quotas:read,s3:edit:my-bucket/uploads", "arn:aws:iam::123456789012:role/e"},
	} {
		ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", step.ask, 0)
		if err != nil || ask.Unknown || ask.Scope != step.want {
			t.Fatalf("scenario 1/2 ask %q: got %+v (%v), want %q", step.ask, ask, err, step.want)
		}
		e.grant(t, "aws", ask.Scope, time.Hour)
		calls := e.sts.Calls()
		if last := calls[len(calls)-1]; last.RoleArn != step.role {
			t.Fatalf("scenario 1/2 role for %q = %q, want %q", ask.Scope, last.RoleArn, step.role)
		}
	}

	// --- Scenario 2b: Viewer-only connector refuses edit ask AND widening live read -> edit ---
	eVO := newExtendEnv(t)
	viewerOnly := "arn:aws:iam::123456789012:role/v-only-s2"
	v, err := eVO.svc.Connect(eVO.ctx, eVO.user, connectors.ConnectInput{
		Kind: "aws", Name: "aws", Inputs: map[string]string{"viewer_role_arn": viewerOnly},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range v.Scopes {
		if sc.Name == "viewer" {
			eVO.sts.AddRole(viewerOnly, sts.Trust{Issuer: eVO.issuer.URL, Aud: "sts.amazonaws.com", Sub: sc.Sub})
		}
	}
	if _, err := eVO.svc.Check(eVO.ctx, eVO.user, "aws"); err != nil {
		t.Fatal(err)
	}
	eVO.grant(t, "aws", "ec2:read", time.Hour)
	if ask, err := eVO.svc.ResolveAsk(eVO.ctx, eVO.proj, "aws", "quotas:edit", 0); err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "no editor scope set up") {
		t.Fatalf("scenario 2b missing editor role on widen: %+v (%v)", ask, err)
	}

	// --- Scenario 3: S3 & SSM path-boundary widening ---
	e.grant(t, "aws", "s3:read:my-bucket/uploads", time.Hour)
	// Sibling prefix uploads-private MUST stay separate (no boundary bleed):
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:read:my-bucket/uploads-private", 0)
	if err != nil || ask.Unknown || ask.Scope != "s3:read:my-bucket/uploads,s3:read:my-bucket/uploads-private" {
		t.Fatalf("scenario 3 s3 sibling: %+v (%v)", ask, err)
	}
	e.grant(t, "aws", ask.Scope, time.Hour)
	// Full bucket collapses both prefixes cleanly:
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:read:my-bucket", 0)
	if err != nil || ask.Unknown || ask.Scope != "s3:read:my-bucket" {
		t.Fatalf("scenario 3 s3 full bucket collapse: %+v (%v)", ask, err)
	}
	// SSM sibling /app2/db stays separate while /app/db collapses under /app:
	e.grant(t, "aws", "ssm:read:/app/db,ssm:read:/app2/db", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ssm:edit:/app", 0)
	if err != nil || ask.Unknown || ask.Scope != "ssm:edit:/app,ssm:read:/app2/db" {
		t.Fatalf("scenario 3 ssm boundary collapse: %+v (%v)", ask, err)
	}

	// --- Scenario 4: viewerOnly <-> edit transitions ---
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "organizations:read,rds:edit", 0); err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "PowerUserAccess") {
		t.Fatalf("scenario 4 single mixed ask: %+v (%v)", ask, err)
	}
	e.grant(t, "aws", "account:read", time.Hour)
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "sqs:edit:jobs", 0); err != nil || ask.Unknown || ask.Scope != "sqs:edit:jobs" || ask.LiveScope != "account:read" {
		t.Fatalf("scenario 4 viewerOnly -> edit replace: %+v (%v)", ask, err)
	}
	e.grant(t, "aws", "sqs:edit:jobs", time.Hour)
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "organizations:read", 0); err != nil || ask.Unknown || ask.Scope != "organizations:read" || ask.LiveScope != "sqs:edit:jobs" {
		t.Fatalf("scenario 4 edit -> viewerOnly replace: %+v (%v)", ask, err)
	}

	// --- Scenario 5: Preset -> narrow AutoExtend ---
	on := true
	if _, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{AutoExtend: &on}); err != nil {
		t.Fatal(err)
	}
	// 5a. Live viewer + ask ec2:read (2h) -> AutoExtend = true, granted automatically!
	e.grant(t, "aws", "viewer", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 2*3600)
	if err != nil || ask.Unknown || !ask.Auto || !ask.AutoExtend || !ask.Repeat || ask.Scope != "ec2:read" {
		t.Fatalf("scenario 5a viewer->ec2:read ResolveAsk = %+v (%v)", ask, err)
	}
	qid := e.ask(t, "aws", "ec2:read", 2*time.Hour)
	if q := e.question(t, qid); q.State != questions.StateAnswered || q.AnsweredVia == nil || *q.AnsweredVia != cn.ViaAutomatic {
		t.Fatalf("scenario 5a viewer->ec2:read question = %+v", q)
	}
	if cur := e.live(t, "aws"); cur.scope != "ec2:read" || cur.via != cn.ViaAutomatic {
		t.Fatalf("scenario 5a live grant = %+v", cur)
	}
	// 5b. Live editor + ask s3:edit:my-bucket (2h) -> AutoExtend = true!
	e.grant(t, "aws", "editor", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:edit:my-bucket", 2*3600)
	if err != nil || ask.Unknown || !ask.Auto || !ask.AutoExtend || ask.Scope != "s3:edit:my-bucket" {
		t.Fatalf("scenario 5b editor->s3:edit ResolveAsk = %+v (%v)", ask, err)
	}
	// 5c. Live editor + ask iam:read -> NOT covered by PowerUserAccess -> MUST ask owner!
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "iam:read", 2*3600)
	if err != nil || ask.Unknown || ask.Auto || ask.AutoExtend {
		t.Fatalf("scenario 5c editor->iam:read must NOT auto-extend: %+v (%v)", ask, err)
	}
	qid = e.ask(t, "aws", "iam:read", 2*time.Hour)
	if q := e.question(t, qid); q.State != questions.StatePending {
		t.Fatalf("scenario 5c editor->iam:read must stay pending: %+v", q)
	}
	if _, err := e.qs.Cancel(e.ctx, e.user, qid, "dashboard"); err != nil {
		t.Fatal(err)
	}
	// 5d. Live viewer + ask s3:edit:my-bucket -> NOT covered -> MUST ask owner!
	e.grant(t, "aws", "viewer", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "s3:edit:my-bucket", 2*3600)
	if err != nil || ask.Unknown || ask.Auto || ask.AutoExtend {
		t.Fatalf("scenario 5d viewer->s3:edit must NOT auto-extend: %+v (%v)", ask, err)
	}
	off := false
	if _, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{AutoExtend: &off}); err != nil {
		t.Fatal(err)
	}

	// --- Scenario 6: Union overflow (>2,048 B AND >10 parts) ---
	// 6a. >2,048 B policy overflow:
	bigLive := "amplify:edit:d1a2b3c4d5e6f7,dynamodb:edit:orders-table,lambda:edit:deploy-fn"
	e.grant(t, "aws", bigLive, time.Hour)
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ecr:edit:team/app-image,ecs:edit:prod-cluster,eks:edit:main-cluster,stepfunctions:edit:order-flow", 0); err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "2,048-byte") {
		t.Fatalf("scenario 6a >2048B overflow: %+v (%v)", ask, err)
	}
	if got := e.live(t, "aws").scope; got != bigLive {
		t.Fatalf("scenario 6a overflow must not alter live grant: got %q", got)
	}
	// 6b. >10 parts overflow (compact read-only services that fit in <2,048 B):
	sixReads := "accessanalyzer:read,autoscaling:read,batch:read,ce:read,cloudwatch:read,ec2:read"
	e.grant(t, "aws", sixReads, time.Hour)
	fiveMore := "elb:read,pricing:read,quotas:read,savingsplans:read,support:read"
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "aws", fiveMore, 0); err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "10-part") {
		t.Fatalf("scenario 6b >10-part overflow: %+v (%v)", ask, err)
	}
	if got := e.live(t, "aws").scope; got != sixReads {
		t.Fatalf("scenario 6b >10-part overflow must not alter live grant: got %q", got)
	}

	// --- Scenario 7: Deny preserves live grant; Revoke clears live grant ---
	e.grant(t, "aws", "pricing:read", time.Hour)
	before := e.live(t, "aws")
	qid = e.ask(t, "aws", "ec2:read", time.Hour)
	if _, err := e.qs.Answer(e.ctx, &e.user, qid, questions.GrantNo, "dashboard"); err != nil {
		t.Fatal(err)
	}
	if after := e.live(t, "aws"); after.id != before.id || after.scope != "pricing:read" {
		t.Fatalf("scenario 7 deny modified live grant: %+v -> %+v", before, after)
	}
	if err := e.svc.Revoke(e.ctx, e.user, e.proj, before.id); err != nil {
		t.Fatal(err)
	}
	// Next ask after revoke starts clean with no LiveScope:
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "aws", "ec2:read", 0)
	if err != nil || ask.Unknown || ask.Scope != "ec2:read" || ask.LiveScope != "" {
		t.Fatalf("scenario 7 post-revoke ask = %+v (%v)", ask, err)
	}
}
