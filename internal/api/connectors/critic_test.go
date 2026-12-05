package connectors_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/fakes/sts"
)

// Regression (critic cr-cn-api findings 2 and 3): the api is killed after the grant row is inserted (or after
// mint_count is counted) and before the credential is stored. The row has
// pending_reason null and no sealed child. Does the tick ever finish it?
func TestGrantFinishedAfterAKillBeforeItsCredential(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	e.connectGrafana()
	for _, name := range []string{"coolify", "grafana"} {
		g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: name, ProjectID: e.proj, Scope: map[string]string{"coolify": "", "grafana": "viewer"}[name], DurationS: 3600, Via: cn.ViaDashboard})
		if err != nil || g.State != "live" {
			t.Fatalf("%s %+v %v", name, g, err)
		}
		// Simulate the kill: the row as it stood before makeCredential finished.
		e.exec("delete from connector_children where grant_id = $1", uuid.MustParse(g.ID))
		// Issue inserts the grant pending ("creating"); a kill leaves it so.
		e.exec("update connector_grants set sealed_child = null, sealed_child_exp = null, pending_reason = 'creating', next_try_at = now() where id = $1", uuid.MustParse(g.ID))
	}
	d0, m0 := e.proxy.Calls(cpc.PathDerive), e.proxy.Calls(cpc.PathMint)
	for i := 0; i < 5; i++ {
		e.advance(time.Minute)
		if err := e.svc.Tick(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	gs, _ := e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	for _, g := range gs {
		t.Logf("after 5 ticks: %s state=%s", g.Connector, g.State)
		if g.State != "live" {
			t.Errorf("STUCK: %s grant stays %s after 5 ticks (derive %d->%d, mint %d->%d)", g.Connector, g.State, d0, e.proxy.Calls(cpc.PathDerive), m0, e.proxy.Calls(cpc.PathMint))
		}
	}
	// And a fresh Issue for the same connector? (ends the stuck one first)
}

// Regression (critic cr-cn-api findings 2 and 3): two Grafana connectors on the same Grafana service accounts
// (a second account name, or staging and production). The daily sweep of
// one revokes the other's live minted token.
func TestSweepLeavesAnotherConnectorsTokens(t *testing.T) {
	e := newEnv(t)
	e.connectGrafana()
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "grafana", Name: "grafana-ops", Inputs: map[string]string{"url": "https://grafana.example.com", "viewer_service_account_id": "7", "editor_service_account_id": "8"}, Token: grafanaToken}); err != nil {
		t.Fatal(err)
	}
	g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "grafana", ProjectID: e.proj, Scope: "viewer", DurationS: 3600, Via: cn.ViaDashboard})
	if err != nil || g.State != "live" {
		t.Fatalf("%+v %v", g, err)
	}
	if err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("revoked by the sweep: %v; live at provider: %v", e.proxy.Revoked(), e.proxy.Live())
	if len(e.proxy.Revoked()) > 0 {
		t.Errorf("HOLE: the sweep revoked a live grant's token: %v", e.proxy.Revoked())
	}
}

// Finding 8: disconnect while the proxy cannot revoke refuses, keeps the
// connector (and its parent, which the sweep needs), and ends its grants;
// with the proxy back it goes through and the token is revoked.
func TestDisconnectRefusedWhileTokensAreLive(t *testing.T) {
	e := newEnv(t)
	e.connectGrafana()
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "grafana", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	e.proxy.SetDown(true)
	err := e.svc.Disconnect(e.ctx, e.user, "grafana", false)
	if code(err) != "connector_tokens_live" {
		t.Fatalf("disconnect while the proxy is down: %v", err)
	}
	t.Logf("refused: %v", err)
	if _, err := e.svc.Get(e.ctx, e.user, "grafana"); err != nil {
		t.Fatalf("the connector went: %v", err)
	}
	gs, _ := e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	if gs[0].State != "ended" {
		t.Fatalf("grant %+v", gs[0])
	}
	e.proxy.SetDown(false)
	if err := e.svc.Disconnect(e.ctx, e.user, "grafana", false); err != nil {
		t.Fatal(err)
	}
	if len(e.proxy.Live()) != 0 || len(e.proxy.Revoked()) != 1 {
		t.Fatalf("live %v revoked %v", e.proxy.Live(), e.proxy.Revoked())
	}
}

// Finding 5: an AWS connector saved before its roles is in setup: a failed
// check keeps it there and tells nobody; once it works, a later failure is
// broken and notified once.
func TestAWSSetupIsNotBroken(t *testing.T) {
	e := newEnv(t)
	notes := 0
	e.svc.Notify = func(context.Context, uuid.UUID, uuid.UUID, string) { notes++ }
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws"})
	if err != nil || v.StatusReason != connectors.ReasonSetup {
		t.Fatalf("connect with no roles: %+v %v", v, err)
	}
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); code(err) != cn.APIErrCheckFailed {
		t.Fatalf("check in setup: %v", err)
	}
	if got, _ := e.svc.Get(e.ctx, e.user, "aws"); got.StatusReason != connectors.ReasonSetup || notes != 0 {
		t.Fatalf("after a setup check: %+v notes %d", got, notes)
	}
	role := "arn:aws:iam::123456789012:role/v"
	e.sts.AddRole(role, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[0].Sub})
	if _, err := e.svc.Patch(e.ctx, e.user, "aws", connectors.PatchInput{Inputs: map[string]string{"viewer_role_arn": role}}); err != nil {
		t.Fatal(err)
	}
	e.sts.AddRole(role, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: "someone-else"})
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); code(err) != cn.APIErrCheckFailed {
		t.Fatalf("check after the trust changed: %v", err)
	}
	got, _ := e.svc.Get(e.ctx, e.user, "aws")
	if got.Status != "broken" || got.StatusReason != "check_failed" || notes != 1 {
		t.Fatalf("after it broke: %+v notes %d", got, notes)
	}
	if n := connectors.BrokenNotice(cn.KindAWS, "aws"); !strings.Contains(n, "refused its roles") || strings.Contains(n, "token") {
		t.Fatalf("notice %q", n)
	}
}

// A grant's AWS credentials end with it: assumed for the grant's time
// left, at least STS's 15 minutes and at most an hour (DECISIONS I-1914;
// before, the machine's federation token ended with the grant).
func TestFederationTokenEndsWithTheGrant(t *testing.T) {
	e := newEnv(t)
	viewer := "arn:aws:iam::123456789012:role/v"
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Inputs: map[string]string{"viewer_role_arn": viewer}})
	if err != nil {
		t.Fatal(err)
	}
	e.sts.AddRole(viewer, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[0].Sub})
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ grant, want int }{{600, 900}, {1800, 1800}, {6 * 3600, 3600}} {
		if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, DurationS: c.grant, Via: cn.ViaCLI}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.ForGuest(e.ctx, e.proj); err != nil {
			t.Fatal(err)
		}
		calls := e.sts.Calls()
		if got := calls[len(calls)-1].Seconds; got < c.want-2 || got > c.want {
			t.Fatalf("a %ds grant's credentials last %ds, want %d", c.grant, got, c.want)
		}
	}
}

// Round 2, N2: a provider that refuses every revoke (its parent deleted)
// gets a refusal naming the tokens left, and anyway goes through.
func TestDisconnectNamesTokensLeftAndGoesAnyway(t *testing.T) {
	e := newEnv(t)
	e.connectGrafana()
	g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "grafana", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaDashboard})
	if err != nil {
		t.Fatal(err)
	}
	e.proxy.RevokeRefused = true
	err = e.svc.Disconnect(e.ctx, e.user, "grafana", false)
	var ce *connectors.Error
	if !errorsAs(err, &ce) || ce.Code != "connector_tokens_live" || ce.Status != 409 {
		t.Fatalf("refusal: %v", err)
	}
	name := cn.MintName(g.ConnectorID, g.ID, 1)
	if left, _ := ce.Detail["tokens"].([]string); len(left) != 1 || left[0] != name || !strings.Contains(ce.Message, "Grafana") {
		t.Fatalf("detail %+v message %q", ce.Detail, ce.Message)
	}
	t.Logf("refused: %s", ce.Message)
	if err := e.svc.Disconnect(e.ctx, e.user, "grafana", true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(e.ctx, e.user, "grafana"); code(err) != "not_found" {
		t.Fatalf("after anyway: %v", err)
	}
	var detail string
	_ = e.pool.QueryRow(e.ctx, "select detail::text from audit_log where action = 'connector_disconnect'").Scan(&detail)
	if !strings.Contains(detail, name) {
		t.Fatalf("audit %s", detail)
	}
}

// Round 2, N3 and N4: a grant of a connector in setup says so; a new
// grant's lease outlasts the proxy client's timeout.
func TestIssueRefusalWordsAndCreatingLease(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Via: cn.ViaDashboard})
	if code(err) != "connector_broken" || !strings.Contains(err.Error(), "not set up yet") || strings.Contains(err.Error(), "token") {
		t.Fatalf("setup refusal: %v", err)
	}
	// The lease: while Issue's own derive runs, the row is not due for the
	// tick until 90 s after its start, past the client's 30 s timeout.
	e.connectCoolify("coolify")
	var lease float64
	e.svc.Proxy = leaseProbe{API: e.svc.Proxy, during: func() {
		_ = e.pool.QueryRow(e.ctx, "select extract(epoch from next_try_at - starts_at) from connector_grants where pending_reason = 'creating'").Scan(&lease)
	}}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "coolify", ProjectID: e.proj, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	if lease < 90 {
		t.Fatalf("lease %v s", lease)
	}
	t.Logf("a creating grant is due for the tick %v s after its start", lease)
}

type leaseProbe struct {
	cpc.API
	during func()
}

func (l leaseProbe) Derive(ctx context.Context, req cpc.DeriveRequest) (cpc.DeriveResponse, error) {
	l.during()
	return l.API.Derive(ctx, req)
}

// ENG-334: a role whose trust stops naming repose is refused at the
// grant's assume. The machine gets the connector as broken in the same
// push, not a grant "being set up" until it ends; the owner is told once
// and the dashboard shows it broken. Once the trust is fixed, a passing
// check pushes machines and the grant goes live.
func TestAWSRoleRefusedAtGrantIsBroken(t *testing.T) {
	e := newEnv(t)
	notes := 0
	e.svc.Notify = func(context.Context, uuid.UUID, uuid.UUID, string) { notes++ }
	role := "arn:aws:iam::123456789012:role/v"
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Inputs: map[string]string{"viewer_role_arn": role}})
	if err != nil {
		t.Fatal(err)
	}
	trust := sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[0].Sub}
	e.sts.AddRole(role, trust)
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); err != nil {
		t.Fatal(err)
	}
	// The customer edits the trust policy: it no longer names this sub.
	e.sts.AddRole(role, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: "someone-else"})
	pushes := func() int { e.mu.Lock(); defer e.mu.Unlock(); return e.pushes[e.proj] }
	before := pushes()
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaCLI}); err != nil {
		t.Fatal(err)
	}
	delivery := func() (state, grant string, files int, sealed int) {
		t.Helper()
		set, err := e.svc.ForGuest(e.ctx, e.proj)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range set {
			if d.Name == "aws" {
				return d.State, d.Grant, len(d.Files), len(d.Sealed)
			}
		}
		t.Fatal("no aws delivery")
		return
	}
	if st, g, n, s := delivery(); st != cn.StateBroken || g == cn.GrantLive || n != 0 || s != 0 {
		t.Fatalf("refused role delivered state %s grant %s files %d sealed %d", st, g, n, s)
	}
	got, _ := e.svc.Get(e.ctx, e.user, "aws")
	if got.Status != "broken" || got.StatusReason != "auth_failed" || notes != 1 || pushes() <= before {
		t.Fatalf("after the refusal: %+v notes %d pushes %d->%d", got, notes, before, pushes())
	}
	// A second push asks STS no more and tells nobody again.
	calls := len(e.sts.Calls())
	if st, _, _, _ := delivery(); st != cn.StateBroken || len(e.sts.Calls()) != calls || notes != 1 {
		t.Fatalf("second push: state %s, sts calls %d->%d, notes %d", st, calls, len(e.sts.Calls()), notes)
	}
	// Fixed: the check passes, tick retries the pending grant, the grant is live.
	e.sts.AddRole(role, trust)
	before = pushes()
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); err != nil {
		t.Fatal(err)
	}
	if pushes() <= before {
		t.Fatal("a broken connector that passed its check was not pushed")
	}
	if st, g, n, s := delivery(); st != cn.StateOK || g != cn.GrantLive || n != 1 || s == 0 {
		t.Fatalf("after the fix: state %s grant %s files %d sealed %d", st, g, n, s)
	}
}

// ENG-334: STS not answering is no refusal: the grant stays pending and
// the connector is not broken.
func TestAWSSTSDownIsNotBroken(t *testing.T) {
	e := newEnv(t)
	role := "arn:aws:iam::123456789012:role/v"
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Inputs: map[string]string{"viewer_role_arn": role}})
	if err != nil {
		t.Fatal(err)
	}
	e.sts.AddRole(role, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[0].Sub})
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); err != nil {
		t.Fatal(err)
	}
	e.svc.STS = &connectors.HTTPSTS{Endpoint: "http://127.0.0.1:1/"}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaCLI}); err != nil {
		t.Fatal(err)
	}
	set, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range set {
		if d.Name == "aws" && (d.State != cn.StateOK || d.Grant != cn.GrantPending) {
			t.Fatalf("sts down: state %s grant %s", d.State, d.Grant)
		}
	}
	if got, _ := e.svc.Get(e.ctx, e.user, "aws"); got.Status != "ok" {
		t.Fatalf("sts down marked %+v", got)
	}
}
