package connectors_test

import (
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// tokenIn reports whether any of d's files, env or sealed bytes carry tok.
func tokenIn(d *hostdv1.ConnectorDelivery, tok string) bool {
	for _, f := range d.Files {
		if strings.Contains(string(f.Value), tok) {
			return true
		}
	}
	for _, x := range d.Env {
		if strings.Contains(x.Value, tok) {
			return true
		}
	}
	return strings.Contains(string(d.Sealed), tok)
}

// The ruling of 2026-12-06 (DECISIONS I-1982): a machine on a base that
// relays GitHub gets the grant's sealed child and the owners it covers,
// never a token; the child holds each owner's token for the proxy. A
// machine on an older base gets the token, for one release.
func TestGitHubGrantIsRelayedToANewBase(t *testing.T) {
	e := newDEnv(t)
	e.exec("insert into base_versions (version, nix_rev, released_at) values ('2026.12.01', 'a', $1), ('2026.12.06', 'b', $2)", e.now().Add(-48*time.Hour), e.now().Add(-time.Hour))
	e.exec("update projects set base_version = '2026.12.06' where id = $1", e.proj)
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 12 * 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	ms := e.gh.Mints()
	tok := ms[len(ms)-1].Token

	// The gate off (the const as shipped): the token, as before.
	d := e.delivery("gh-owner")
	if d.Transport != string(cn.TransportDirect) || file(d, cn.TokenFile) != tok {
		t.Fatalf("gate off: transport %q, token delivered %v", d.Transport, file(d, cn.TokenFile) == tok)
	}

	defer connectors.SetGitHubRelayMinBase("2026.12.06")()
	// A host whose hostd predates the relay (an x86 box installed with
	// no connector proxy, a Mac before ENG-399) reports no github_relay:
	// its new-base machine keeps the token, never not_on_this_host.
	if d = e.delivery("gh-owner"); d.Transport != string(cn.TransportDirect) || d.State != cn.StateOK || file(d, cn.TokenFile) != tok {
		t.Fatalf("host without github_relay: transport %q state %q", d.Transport, d.State)
	}
	e.exec("update hosts set features = $2 where id = $1", e.host, []string{cn.FeatureForward, "github_relay"})
	d = e.delivery("gh-owner")
	if d.Transport != string(cn.TransportRelay) || d.Grant != cn.GrantLive || len(d.Sealed) == 0 || d.DirectOrigin != "" {
		t.Fatalf("relayed delivery: transport %q grant %q sealed %d origin %q", d.Transport, d.Grant, len(d.Sealed), d.DirectOrigin)
	}
	if tokenIn(d, tok) || file(d, cn.TokenFile) != "" || file(d, cn.GitHubRepoTokensFile) != "" {
		t.Fatal("a relayed delivery carries the token")
	}
	if file(d, cn.GitHubOwnersFile) != "owner\n" || file(d, cn.GitHubRepositoriesFile) != "owner/web\n" {
		t.Fatalf("owners %q repositories %q", file(d, cn.GitHubOwnersFile), file(d, cn.GitHubRepositoriesFile))
	}
	c, err := e.proxy.OpenChild(d.Sealed)
	if err != nil {
		t.Fatal(err)
	}
	if c.GitHub == nil || len(c.GitHub.Targets) != 1 || c.GitHub.Targets[0].Owner != "owner" || c.GitHub.Targets[0].Token != tok || c.Upstream != cn.GitHubMCPOrigin {
		t.Fatalf("child: %+v", c.GitHub)
	}

	// An older base keeps the token for one release.
	e.exec("update projects set base_version = '2026.12.01' where id = $1", e.proj)
	if d = e.delivery("gh-owner"); d.Transport != string(cn.TransportDirect) || file(d, cn.TokenFile) != tok {
		t.Fatalf("old base: transport %q", d.Transport)
	}

	// The mint before the token ends seals a new child; the old one is
	// revoked.
	e.exec("update projects set base_version = '2026.12.06' where id = $1", e.proj)
	before := e.delivery("gh-owner").Sealed
	e.advance(8*time.Hour - 9*time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	after := e.delivery("gh-owner")
	if string(after.Sealed) == string(before) || len(after.Sealed) == 0 {
		t.Fatal("the remint made no new child")
	}
	if n := e.count("select count(*) from connector_seals where revoked_at is null"); n != 1 {
		t.Fatalf("%d live seals after the remint, want 1", n)
	}
	if ms = e.gh.Mints(); tokenIn(after, ms[len(ms)-1].Token) {
		t.Fatal("the reminted token reached the delivery")
	}
}

// A grant minted before the api relayed GitHub has a token but no sealed
// child: the next tick seals the tokens it has, with no mint, so a
// machine on the new base is not left without GitHub until the hour ends.
func TestGitHubGrantWithoutAChildGetsOne(t *testing.T) {
	e := newDEnv(t)
	e.exec("update hosts set features = $2 where id = $1", e.host, []string{cn.FeatureForward, "github_relay"})
	defer connectors.SetGitHubRelayMinBase("2026.12.06")()
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	e.exec("update connector_grants set sealed_child = null, sealed_child_exp = null")
	n := len(e.gh.Mints())
	for i := 0; i < 2; i++ {
		if err := e.svc.Tick(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.gh.Mints()) != n || e.count("select count(*) from connector_grants where sealed_child is not null") != 1 {
		t.Fatalf("mints %d -> %d, children %d", n, len(e.gh.Mints()), e.count("select count(*) from connector_grants where sealed_child is not null"))
	}
}

// With the gate on, a proxy that cannot seal (an outage, a rollback)
// costs GitHub no mint: the tokens stay, the tick retries the seal alone,
// and the seal lands once the proxy answers.
func TestGitHubSealFailureMintsNoMore(t *testing.T) {
	e := newDEnv(t)
	e.exec("update hosts set features = $2 where id = $1", e.host, []string{cn.FeatureForward, "github_relay"})
	defer connectors.SetGitHubRelayMinBase("2026.12.06")()
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	e.proxy.SetDown(true)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	n, r := len(e.gh.Mints()), len(e.gh.Revoked())
	for i := 0; i < 5; i++ {
		e.advance(31 * time.Second)
		if err := e.svc.Tick(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.gh.Mints()) != n || len(e.gh.Revoked()) != r {
		t.Fatalf("with the proxy down: mints %d -> %d, revoked %d -> %d", n, len(e.gh.Mints()), r, len(e.gh.Revoked()))
	}
	e.proxy.SetDown(false)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.gh.Mints()) != n || e.count("select count(*) from connector_grants where sealed_child is not null") != 1 {
		t.Fatalf("after the proxy came back: mints %d -> %d, sealed %d", n, len(e.gh.Mints()), e.count("select count(*) from connector_grants where sealed_child is not null"))
	}
}

// With no base relaying GitHub yet, a proxy that cannot seal (deployed
// after the api, or down) leaves the grant on its token.
func TestGitHubMintWithTheGateOffSurvivesTheProxy(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	e.proxy.SetDown(true)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	ms := e.gh.Mints()
	if d := e.delivery("gh-owner"); d.Grant != cn.GrantLive || file(d, cn.TokenFile) != ms[len(ms)-1].Token {
		t.Fatalf("grant %q with the proxy down", d.Grant)
	}
	n := len(ms)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.gh.Mints()) != n {
		t.Fatalf("the tick minted again with the gate off: %d", len(e.gh.Mints()))
	}
}

// A relayed GitHub request GitHub answers 401 for its own reasons (a
// private repository outside the grant, a tool the scope does not open)
// reaches the api as auth_failed. While GitHub still takes the grant's
// tokens, no token is minted again; a token GitHub dropped is.
func TestGitHubPathRefusalMintsNothing(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 12 * 3600, Via: cn.ViaDashboard})
	if err != nil {
		t.Fatal(err)
	}
	var sid string
	if err := e.pool.QueryRow(e.ctx, "select sid::text from connector_seals where grant_id = $1 and revoked_at is null", mustUUID(t, gv.ID)).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	refused := func() {
		t.Helper()
		e.advance(11 * time.Minute)
		if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: gv.ConnectorID, SID: sid, At: 1}); err != nil {
			t.Fatal(err)
		}
	}
	n := len(e.gh.Mints())
	refused()
	if len(e.gh.Mints()) != n {
		t.Fatalf("a refusal with live tokens minted again: %d -> %d", n, len(e.gh.Mints()))
	}
	ms := e.gh.Mints()
	if err := e.svc.GitHub.Revoke(e.ctx, ms[len(ms)-1].Token); err != nil {
		t.Fatal(err)
	}
	refused()
	if len(e.gh.Mints()) != n+1 {
		t.Fatalf("a dead token was not minted again: %d -> %d", n, len(e.gh.Mints()))
	}
}

// The daily sweep keeps relayed bytes per minute 90 days, as metering
// samples, and a seal id a week past its child's expiry; it keeps a
// revoked seal whose child is still within its exp, which the proxy's
// revocation list needs.
func TestSweepDropsConnectorRowsPastRetention(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 3600, Via: cn.ViaDashboard})
	if err != nil {
		t.Fatal(err)
	}
	g := mustUUID(t, gv.ID)
	now := e.now()
	e.exec("insert into connector_egress (project_id, minute, bytes_in, bytes_out) values ($1, $2, 1, 1), ($1, $3, 1, 1)", e.proj, now.Add(-91*24*time.Hour), now.Add(-89*24*time.Hour))
	e.exec("insert into connector_seals (sid, grant_id, guest_id, expires_at, revoked_at) values (gen_random_uuid(), $1, $2, $3, $3), (gen_random_uuid(), $1, $2, $4, $5)",
		g, e.guest, now.Add(-8*24*time.Hour), now.Add(time.Hour), now)
	seals := e.count("select count(*) from connector_seals")
	if err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_egress"); n != 1 {
		t.Fatalf("%d egress minutes left, want 1", n)
	}
	if n := e.count("select count(*) from connector_seals"); n != seals-1 {
		t.Fatalf("%d seals left, want %d", n, seals-1)
	}
	if n := e.count("select count(*) from connector_seals where revoked_at is not null and expires_at > now()"); n == 0 {
		t.Fatal("a revoked seal still within its exp went")
	}
}
