package connectors_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	err := e.svc.Disconnect(e.ctx, e.user, "grafana")
	if code(err) != "unavailable" {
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
	if err := e.svc.Disconnect(e.ctx, e.user, "grafana"); err != nil {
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

// Finding 7: a federation token never outlives its grant.
func TestFederationTokenEndsWithTheGrant(t *testing.T) {
	e := newEnv(t)
	e.svc.STS = nil
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Inputs: map[string]string{"viewer_role_arn": "arn:aws:iam::123456789012:role/v"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, DurationS: 600, Via: cn.ViaCLI}); err != nil {
		t.Fatal(err)
	}
	set, _ := e.svc.ForGuest(e.ctx, e.proj)
	parts := strings.Split(string(set[0].Files[0].Value), ".")
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct{ Iat, Exp int64 }
	_ = json.Unmarshal(b, &c)
	if c.Exp-c.Iat != 600 {
		t.Fatalf("token life %d, want the grant's 600", c.Exp-c.Iat)
	}
}
