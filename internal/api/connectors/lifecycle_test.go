package connectors_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/oidc"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/fakes/sts"
)

// Connect, check, rename, replace and disconnect for Coolify and Grafana:
// the parent is sealed by the api to the proxy's key (the fake opens it)
// and checked through the proxy; the token appears in no row, no audit
// detail and no log line.
func TestConnectLifecycleCoolifyAndGrafana(t *testing.T) {
	e := newEnv(t)
	v := e.connectCoolify("coolify")
	if v.Status != "ok" || !v.HasToken || v.UpstreamMCP != "https://dash.example.com/mcp" || len(v.Tools) != 1 || !v.EnvDefault {
		t.Fatalf("coolify view %+v", v)
	}
	if e.proxy.Calls(cpc.PathCheck) != 1 {
		t.Fatalf("check calls %d", e.proxy.Calls(cpc.PathCheck))
	}
	var sealed []byte
	if err := e.pool.QueryRow(e.ctx, "select sealed from connectors where name = 'coolify'").Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	p, err := e.proxy.OpenParent(sealed)
	if err != nil || p.Inject.Token != coolifyToken || p.Upstream != "https://dash.example.com" || p.Kind != cn.KindCoolify {
		t.Fatalf("parent %+v %v", p, err)
	}
	g := e.connectGrafana()
	if g.Status != "ok" || len(g.Scopes) != 2 || !g.Scopes[0].Ready {
		t.Fatalf("grafana %+v", g)
	}
	_ = e.pool.QueryRow(e.ctx, "select sealed from connectors where name = 'grafana'").Scan(&sealed)
	if gp, err := e.proxy.OpenParent(sealed); err != nil || gp.Mint["viewer"] != "7" || gp.Mint["editor"] != "8" {
		t.Fatalf("grafana parent %+v %v", gp, err)
	}

	// The check again, then a bad token: refused, nothing stored.
	if _, err := e.svc.Check(e.ctx, e.user, "coolify"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Name: "coolify-2", Inputs: map[string]string{"url": "https://dash2.example.com"}, Token: "bad-token"}); code(err) != cn.APIErrCheckFailed {
		t.Fatalf("bad token: %v", err)
	}
	var n int
	_ = e.pool.QueryRow(e.ctx, "select count(*) from connectors where name = 'coolify-2'").Scan(&n)
	if n != 0 {
		t.Fatal("a failed check stored a row")
	}

	// Rename, replace the token, env default.
	newName := "coolify-prod"
	if v, err := e.svc.Patch(e.ctx, e.user, "coolify", connectors.PatchInput{Name: &newName}); err != nil || v.Name != newName {
		t.Fatalf("rename %+v %v", v, err)
	}
	tok := coolifyToken + "-v2"
	if _, err := e.svc.Patch(e.ctx, e.user, newName, connectors.PatchInput{Token: &tok}); err != nil {
		t.Fatal(err)
	}
	_ = e.pool.QueryRow(e.ctx, "select sealed from connectors where name = $1", newName).Scan(&sealed)
	if p, _ := e.proxy.OpenParent(sealed); p.Inject.Token != tok {
		t.Fatal("replace did not reseal")
	}
	bad := "bad-again"
	if _, err := e.svc.Patch(e.ctx, e.user, newName, connectors.PatchInput{Token: &bad}); code(err) != cn.APIErrCheckFailed {
		t.Fatalf("bad replace: %v", err)
	}
	_ = e.pool.QueryRow(e.ctx, "select sealed from connectors where name = $1", newName).Scan(&sealed)
	if p, _ := e.proxy.OpenParent(sealed); p.Inject.Token != tok {
		t.Fatal("a failed replace changed the token")
	}

	// Names: reserved, platform, taken (with a suggestion), malformed.
	for _, nm := range []string{"sync", "relay", "playwright", "chrome-devtools", "repose-agents"} {
		if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Name: nm, Inputs: map[string]string{"url": "https://x.example.com"}, Token: "t"}); code(err) != cn.APIErrNameReserved {
			t.Errorf("%s: %v", nm, err)
		}
	}
	_, err = e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "grafana", Name: "grafana", Inputs: map[string]string{"url": "https://g2.example.com", "viewer_service_account_id": "1"}, Token: "t"})
	var ce *connectors.Error
	if code(err) != cn.APIErrExists || !errorsAs(err, &ce) || ce.Detail["suggest"] != "grafana-2" {
		t.Fatalf("taken: %v %+v", err, ce)
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Name: "Bad_Name", Inputs: map[string]string{"url": "https://x.example.com"}, Token: "t"}); code(err) != "invalid" {
		t.Fatalf("malformed: %v", err)
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Name: "lan", Inputs: map[string]string{"url": "https://10.0.0.5"}, Token: "t"}); code(err) != "invalid" {
		t.Fatalf("private url: %v", err)
	}

	if err := e.svc.Disconnect(e.ctx, e.user, newName, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(e.ctx, e.user, newName); code(err) != "not_found" {
		t.Fatalf("after disconnect: %v", err)
	}

	dump := e.dumpTables()
	logs := e.svcLogs.b.String()
	for _, secret := range []string{coolifyToken, grafanaToken, tok, "bad-token"} {
		if strings.Contains(dump, secret) || strings.Contains(logs, secret) {
			t.Fatalf("token %q found in rows or logs", secret)
		}
	}
	for _, a := range []string{"connector_connect", "connector_rename", "connector_replace", "connector_disconnect"} {
		if !strings.Contains(dump, a) {
			t.Errorf("audit %s missing", a)
		}
	}
	t.Logf("rows and audit after connect, rename, replace, disconnect (no token in any):\n%s", dump)
	t.Logf("api log lines: %d, none carrying a token", strings.Count(logs, "\n"))
}

func errorsAs(err error, target **connectors.Error) bool {
	ce, ok := err.(*connectors.Error)
	if ok {
		*target = ce
	}
	return ok
}

// The per-account gate refuses an account without connectors.
func TestGateRefusesAnAccountWithoutConnectors(t *testing.T) {
	e := newEnv(t)
	e.exec("update users set connectors_enabled = false where id = $1", e.user)
	if _, err := e.svc.List(e.ctx, e.user); code(err) != cn.APIErrNotEnabled {
		t.Fatalf("list: %v", err)
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "coolify", Inputs: map[string]string{"url": "https://x.example.com"}, Token: "t"}); code(err) != cn.APIErrNotEnabled {
		t.Fatalf("connect: %v", err)
	}
	if set, err := e.svc.ForGuest(e.ctx, e.proj); err != nil || len(set) != 0 {
		t.Fatalf("set %v %v", set, err)
	}
}

// F4: a grant stores its sealed child and its minted handle; ten re-pushes
// make no mint or derive; a child 2 h before its exp is derived again;
// each mint has a unique name and a row; the grant's end revokes every
// handle; the sweep revokes an orphan made by losing a mint's answer.
func TestF4StoredChildrenRepushedNotRemade(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	e.connectGrafana()
	cg, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "coolify", ProjectID: e.proj, DurationS: 20 * 3600, Via: cn.ViaDashboard})
	if err != nil || cg.State != "live" {
		t.Fatalf("coolify grant %+v %v", cg, err)
	}
	gg, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "grafana", ProjectID: e.proj, Scope: "viewer", DurationS: 20 * 3600, Via: cn.ViaDashboard})
	if err != nil || gg.State != "live" {
		t.Fatalf("grafana grant %+v %v", gg, err)
	}
	mints := e.proxy.Mints()
	if len(mints) != 1 || mints[0].Name != cn.MintName(gg.ConnectorID, gg.ID, 1) || mints[0].Scope != "viewer" {
		t.Fatalf("mints %+v", mints)
	}
	var handle string
	if err := e.pool.QueryRow(e.ctx, "select handle from connector_children where grant_id = $1", gg.ID).Scan(&handle); err != nil || handle != mints[0].Handle {
		t.Fatalf("child row %q %v", handle, err)
	}
	derive0, mint0 := e.proxy.Calls(cpc.PathDerive), e.proxy.Calls(cpc.PathMint)
	var first [][]byte
	for i := 0; i < 10; i++ {
		set, err := e.svc.ForGuest(e.ctx, e.proj)
		if err != nil {
			t.Fatal(err)
		}
		var sealed [][]byte
		for _, d := range set {
			if d.Grant != cn.GrantLive || len(d.Sealed) == 0 {
				t.Fatalf("delivery %s grant %s", d.Name, d.Grant)
			}
			sealed = append(sealed, d.Sealed)
		}
		if i == 0 {
			first = sealed
		} else if string(sealed[0]) != string(first[0]) || string(sealed[1]) != string(first[1]) {
			t.Fatal("a push sent a different child")
		}
	}
	if e.proxy.Calls(cpc.PathDerive) != derive0 || e.proxy.Calls(cpc.PathMint) != mint0 {
		t.Fatalf("pushes called the proxy: derive %d->%d mint %d->%d", derive0, e.proxy.Calls(cpc.PathDerive), mint0, e.proxy.Calls(cpc.PathMint))
	}
	t.Logf("ten pushes: derive calls %d -> %d, mint calls %d -> %d", derive0, e.proxy.Calls(cpc.PathDerive), mint0, e.proxy.Calls(cpc.PathMint))
	// The children's binding.
	ch, err := e.proxy.OpenChild(first[0])
	if err != nil || ch.GuestID != e.guest.String() || ch.ProjectID != e.proj.String() || ch.AccountID != e.user.String() {
		t.Fatalf("child %+v %v", ch, err)
	}
	// 10 h 30 m on, each child (12 h) is within 2 h of its exp: the tick
	// derives both again, around the same Grafana token, and mints nothing.
	e.advance(10*time.Hour + 30*time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.proxy.Calls(cpc.PathDerive) != derive0+2 || e.proxy.Calls(cpc.PathMint) != mint0 {
		t.Fatalf("rederive: derive %d mint %d", e.proxy.Calls(cpc.PathDerive), e.proxy.Calls(cpc.PathMint))
	}
	set, _ := e.svc.ForGuest(e.ctx, e.proj)
	var gch []byte
	for _, d := range set {
		if d.Name == "grafana" {
			gch = d.Sealed
		}
	}
	c2, err := e.proxy.OpenChild(gch)
	if err != nil || !strings.HasPrefix(c2.Inject.Token, "minted-") {
		t.Fatalf("rederived %+v %v", c2, err)
	}
	st, _ := e.svc.State(e.ctx)
	if len(st.RevokedSID) != 2 {
		t.Fatalf("the replaced children's sids are not revoked: %v", st.RevokedSID)
	}
	// The grant's end revokes every handle.
	if err := e.svc.Revoke(e.ctx, e.user, e.proj, uuid.MustParse(gg.ID)); err != nil {
		t.Fatal(err)
	}
	if rv := e.proxy.Revoked(); len(rv) != 1 || rv[0] != handle {
		t.Fatalf("revoked %v", rv)
	}
	t.Logf("fake revoke list after the grant's end: %v", e.proxy.Revoked())
	// A second grant mints again under a new, unique name, and its answer
	// is lost (the crash between mint and insert): the row is missing,
	// the provider has the child, the sweep revokes it.
	e.proxy.FailMintAfter = 2
	g2, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "grafana", ProjectID: e.proj, Scope: "editor", DurationS: 3600, Via: cn.ViaDashboard})
	if err != nil || g2.State != "pending" {
		t.Fatalf("lost mint: %+v %v", g2, err)
	}
	if live := e.proxy.Live(); len(live) != 1 {
		t.Fatalf("live at provider %v", live)
	}
	orphan := e.proxy.Live()[0]
	// The sweep leaves a grant's latest mint alone for ten minutes (it may
	// be about to be recorded); then it is an orphan.
	if err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.proxy.Revoked()) != 1 {
		t.Fatalf("a fresh mint was swept: %v", e.proxy.Revoked())
	}
	e.exec("update connector_grants set minted_at = now() - interval '11 minutes' where id = $1", uuid.MustParse(g2.ID))
	if err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	if rv := e.proxy.Revoked(); len(rv) != 2 || rv[1] != orphan {
		t.Fatalf("sweep revoked %v, orphan %s", rv, orphan)
	}
	t.Logf("sweep revoked the orphan %s; fake revoke list %v", orphan, e.proxy.Revoked())
	// The tick tries the pending grant again: a third, uniquely named mint.
	e.proxy.FailMintAfter = 0
	e.advance(time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	ms := e.proxy.Mints()
	names := map[string]bool{}
	for _, m := range ms {
		if names[m.Name] {
			t.Fatalf("mint name repeated: %s", m.Name)
		}
		names[m.Name] = true
	}
	if len(ms) != 3 || ms[2].Name != cn.MintName(g2.ConnectorID, g2.ID, 2) {
		t.Fatalf("mints %+v", ms)
	}
	var rows int
	_ = e.pool.QueryRow(e.ctx, "select count(*) from connector_children").Scan(&rows)
	if rows != 2 {
		t.Fatalf("children rows %d (one per recorded mint)", rows)
	}
	t.Logf("mint names: %v", keys(names))
	// Every connector table after connecting, granting, minting and
	// revoking: no token, parent or minted, in any row.
	dump := e.dumpTables()
	for _, secret := range []string{coolifyToken, grafanaToken, "minted-"} {
		if strings.Contains(dump, secret) {
			t.Fatalf("%q in the rows", secret)
		}
	}
	t.Logf("select over every connector table after grants (no token):\n%s", dump)
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A stop ends the machine's grants and puts their sids on the revocation
// list; a standing grant is issued at the next start.
func TestStopEndsGrantsAndStandingGrantAtStart(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "coolify", ProjectID: e.proj, Via: cn.ViaCLI})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EndForProject(e.ctx, e.proj, cn.EndStopped); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.State(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.RevokedSID) != 1 {
		t.Fatalf("revoked %v", st.RevokedSID)
	}
	gs, _ := e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	if len(gs) != 1 || gs[0].ID != g.ID || gs[0].State != "ended" || gs[0].EndReason != "stopped" {
		t.Fatalf("grants %+v", gs)
	}
	t.Logf("after stop: grant %s ended %s; revoked sids %v", gs[0].ID, gs[0].EndReason, st.RevokedSID)
	if _, err := e.svc.SetStanding(e.ctx, e.user, "coolify", []connectors.Standing{{ProjectID: e.proj, Scope: "full", MaxDurationS: 8 * 3600}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	gs, _ = e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	if gs[0].State != "live" || gs[0].GrantedVia != cn.ViaStanding || gs[0].ExpiresAt.Sub(gs[0].StartsAt) != 8*time.Hour {
		t.Fatalf("standing %+v", gs[0])
	}
	// A second start issues no second standing grant.
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	gs, _ = e.svc.ProjectGrants(e.ctx, e.user, e.proj)
	live := 0
	for _, x := range gs {
		if x.State == "live" {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("live grants %d", live)
	}
	t.Logf("standing grant issued at start: %s via %s for %s", gs[0].Scope, gs[0].GrantedVia, gs[0].ExpiresAt.Sub(gs[0].StartsAt))
}

// F9: with the proxy down a grant is pending and the set still goes out;
// when the proxy is back the tick makes it live. The state route is read
// from the database, so a fresh Service (an api restart) serves it.
func TestF9ProxyDownGrantPendingThenLive(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	old, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "coolify", ProjectID: e.proj, Via: cn.ViaCLI})
	if err != nil || old.State != "live" {
		t.Fatal(err)
	}
	e.connectGrafana()
	e.proxy.SetDown(true)
	g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "grafana", ProjectID: e.proj, Via: cn.ViaCLI})
	if err != nil || g.State != "pending" {
		t.Fatalf("down: %+v %v", g, err)
	}
	set, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range set {
		got[d.Name] = d.Grant
		if d.Name == "coolify" && len(d.Sealed) == 0 {
			t.Fatal("the stored child was not pushed while the proxy is down")
		}
	}
	if got["coolify"] != "live" || got["grafana"] != "pending" {
		t.Fatalf("set while down %v", got)
	}
	t.Logf("proxy down: set %v (stored child pushed, new grant pending)", got)
	e.proxy.SetDown(false)
	e.advance(time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	set, _ = e.svc.ForGuest(e.ctx, e.proj)
	for _, d := range set {
		got[d.Name] = d.Grant
	}
	if got["grafana"] != "live" {
		t.Fatalf("after the proxy came back %v", got)
	}
	t.Logf("proxy back, one tick: set %v", got)
	if err := e.svc.EndForProject(e.ctx, e.proj, cn.EndStopped); err != nil {
		t.Fatal(err)
	}
	fresh := &connectors.Service{Pool: e.pool, Now: e.now}
	st, err := fresh.State(e.ctx)
	if err != nil || len(st.RevokedSID) != 2 || len(st.Placements) != 1 || st.Placements[0].GuestID != e.guest.String() {
		t.Fatalf("restart state %+v %v", st, err)
	}
	b, _ := json.Marshal(st)
	t.Logf("a new Service (api restart) serves the state at once: %s", b)
}

// F1: a fake STS enforces trust policies pinned to each scope's sub; a
// viewer token's AssumeRoleWithWebIdentity on the editor role is
// AccessDenied and an editor token succeeds. Also the AWS connect check.
func TestF1ScopeInSubIsEnforced(t *testing.T) {
	e := newEnv(t)
	// The connector's id is fixed only after connect; trust is set with
	// the sub the dashboard shows, so add roles after.
	viewer, editor := "arn:aws:iam::123456789012:role/repose-viewer", "arn:aws:iam::123456789012:role/repose-editor"
	// Before the roles trust repose, the connector is saved broken: its
	// trust names its id, which exists only once it is saved.
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Inputs: map[string]string{"viewer_role_arn": viewer, "editor_role_arn": editor}})
	if err != nil || v.Status != "broken" || v.StatusReason != connectors.ReasonSetup {
		t.Fatalf("untrusted: %+v %v", v, err)
	}
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); code(err) != cn.APIErrCheckFailed {
		t.Fatalf("check before trust: %v", err)
	}
	setup, err := e.svc.SetupFor(e.ctx, e.user, "aws")
	if err != nil || len(setup.Scopes) != 2 || setup.Scopes[1].Sub != v.Scopes[1].Sub || !strings.Contains(setup.Template, "'"+strings.TrimPrefix(e.issuer.URL, "https://")+":sub': "+v.Scopes[1].Sub) {
		t.Fatalf("setup %+v %v", setup, err)
	}
	t.Logf("CloudFormation template for the scopes:\n%s", setup.Template)
	e.sts.AddRole(viewer, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[0].Sub})
	e.sts.AddRole(editor, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[1].Sub})
	if _, err := e.svc.Check(e.ctx, e.user, "aws"); err != nil {
		t.Fatalf("check with trust: %v", err)
	}
	g, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaCLI})
	if err != nil || g.State != "live" {
		t.Fatalf("grant %+v %v", g, err)
	}
	files := func() (map[string]string, map[string]string) {
		set, _ := e.svc.ForGuest(e.ctx, e.proj)
		f, env := map[string]string{}, map[string]string{}
		for _, d := range set {
			if d.Name == "aws" {
				for _, x := range d.Files {
					f[x.Name] = string(x.Value)
				}
				for _, x := range d.Env {
					env[x.Name] = x.Value
				}
			}
		}
		return f, env
	}
	last := func() sts.Call {
		calls := e.sts.Calls()
		return calls[len(calls)-1]
	}
	// The machine gets a sealed child and a non-secret config file, never
	// AWS credentials or the federation token (DECISIONS I-1914, I-1936).
	delivery := func() (map[string]string, map[string]string, []byte) {
		set, err := e.svc.ForGuest(e.ctx, e.proj)
		if err != nil {
			t.Fatal(err)
		}
		f, env := map[string]string{}, map[string]string{}
		var sealed []byte
		for _, d := range set {
			if d.Name == "aws" {
				sealed = d.Sealed
				for _, x := range d.Files {
					f[x.Name] = string(x.Value)
				}
				for _, x := range d.Env {
					env[x.Name] = x.Value
				}
			}
		}
		return f, env, sealed
	}
	f, env, sealed := delivery()
	if _, has := f["token"]; has || f["credentials.json"] != "" || len(f) != 1 || !strings.Contains(f["config"], "addressing_style = path") {
		t.Fatalf("files %v", f)
	}
	ch, err := e.proxy.OpenChild(sealed)
	if err != nil || ch.SigV4 == nil || !strings.HasPrefix(ch.SigV4.AccessKeyID, "ASIAFAKE") {
		t.Fatalf("sealed child: %+v err=%v", ch, err)
	}
	if env["AWS_ENDPOINT_URL"] != "http://127.0.0.1:9228/aws" || env["AWS_ACCESS_KEY_ID"] != cn.Placeholder ||
		env["AWS_SECRET_ACCESS_KEY"] != cn.Placeholder || env["AWS_CONFIG_FILE"] != "/run/repose/connectors/aws/config" ||
		env["AWS_REGION"] != "us-east-1" || env["AWS_ROLE_ARN"] != "" || env["AWS_WEB_IDENTITY_TOKEN_FILE"] != "" {
		t.Fatalf("env %v", env)
	}
	if c := last(); c.RoleArn != viewer || c.Policy != "" || c.Seconds != 3600 {
		t.Fatalf("the viewer grant's assume: %+v", c)
	}

	// Trust stays pinned to each preset's sub.
	signer := e.svc.Issuer
	c := &connectors.HTTPSTS{Endpoint: e.sts.URL()}
	viewTok, _, err := signer.Token(e.ctx, oidc.Claims{Sub: cn.FederationSub(v.ID, "viewer"), Aud: "sts.amazonaws.com"})
	if err != nil {
		t.Fatal(err)
	}
	err = c.AssumeRole(e.ctx, editor, viewTok, "test")
	var se *connectors.STSError
	if !asSTS(err, &se) || se.Code != "AccessDenied" {
		t.Fatalf("viewer token on editor role: %v", err)
	}
	if err := c.AssumeRole(e.ctx, viewer, viewTok, "test"); err != nil {
		t.Fatalf("viewer on viewer: %v", err)
	}
	edTok, _, err := signer.Token(e.ctx, oidc.Claims{Sub: cn.FederationSub(v.ID, "editor"), Aud: "sts.amazonaws.com"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AssumeRole(e.ctx, editor, edTok, "test"); err != nil {
		t.Fatalf("editor on editor: %v", err)
	}

	// A narrow grant rides on the role its parts need, with a session
	// policy of exactly them: reads on the viewer role, an edit on the
	// editor's (I-1914).
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Scope: "s3:read:my-bucket/logs", Via: cn.ViaCLI}); err != nil {
		t.Fatal(err)
	}
	if _, _, sealed = delivery(); len(sealed) == 0 {
		t.Fatalf("narrow read: no sealed child")
	}
	if c := last(); c.RoleArn != viewer || !strings.Contains(c.Policy, `"arn:aws:s3:::my-bucket"`) || !strings.Contains(c.Policy, `"s3:prefix":["logs","logs/*"]`) ||
		!strings.Contains(c.Policy, `"arn:aws:s3:::my-bucket/logs"`) || !strings.Contains(c.Policy, `"arn:aws:s3:::my-bucket/logs/*"`) || strings.Contains(c.Policy, "s3:PutObject") || strings.Contains(c.Policy, "ListAllMyBuckets") {
		t.Fatalf("narrow read assume: role %s policy %s", c.RoleArn, c.Policy)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, Scope: "lambda:edit:deploy-fn", Via: cn.ViaCLI}); err != nil {
		t.Fatal(err)
	}
	if _, _, sealed = delivery(); len(sealed) == 0 {
		t.Fatalf("narrow edit: no sealed child")
	}
	_ = files
	if c := last(); c.RoleArn != editor || !strings.Contains(c.Policy, `"lambda:UpdateFunctionCode"`) ||
		!strings.Contains(c.Policy, `"arn:aws:lambda:us-east-1:123456789012:function:deploy-fn"`) || strings.Contains(c.Policy, "lambda:ListFunctions") {
		t.Fatalf("narrow edit assume: role %s policy %s", c.RoleArn, c.Policy)
	}
	for _, call := range e.sts.Calls() {
		t.Logf("sts: role=%s sub=%s ok=%v code=%s policy=%dB", call.RoleArn[strings.LastIndex(call.RoleArn, "/")+1:], call.Sub, call.OK, call.Code, len(call.Policy))
	}
	_ = g
}

func asSTS(err error, target **connectors.STSError) bool {
	se, ok := err.(*connectors.STSError)
	if ok {
		*target = se
	}
	return ok
}

// An AWS grant longer than an hour refreshes its sealed STS credentials
// 25 minutes before the 1-hour session ends, and not before.
func TestFederationRefreshEveryThirtyMinutes(t *testing.T) {
	e := newEnv(t)
	e.connectAWS(t, "aws")
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "aws", ProjectID: e.proj, DurationS: 7200, Via: cn.ViaCLI}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ForGuest(e.ctx, e.proj); err != nil { // the start's push
		t.Fatal(err)
	}
	before := e.pushes[e.proj]
	e.advance(10 * time.Minute)
	_ = e.svc.Tick(e.ctx)
	if e.pushes[e.proj] != before {
		t.Fatal("pushed after 10 minutes")
	}
	e.advance(26 * time.Minute)
	_ = e.svc.Tick(e.ctx)
	if e.pushes[e.proj] != before+1 {
		t.Fatalf("no push after 36 minutes: %d", e.pushes[e.proj])
	}
	t.Logf("pushes: %d at start, %d after 10 min, %d after 36 min", before, before, e.pushes[e.proj])
}

// A guest of a host without connector_forward gets relayed connectors as
// not_on_this_host and AWS as usual.
func TestNotOnThisHost(t *testing.T) {
	e := newEnv(t)
	e.exec("update hosts set features = '{}' where id = $1", e.host)
	e.connectCoolify("coolify")
	set, _ := e.svc.ForGuest(e.ctx, e.proj)
	if len(set) != 1 || set[0].State != cn.StateNotOnThisHost || len(set[0].Sealed) != 0 {
		t.Fatalf("%+v", set)
	}
}

// The proxy's auth_failed is checked first (critic cr-cn-proxy P2-4): with a
// token the provider still takes, nothing is marked; with one it refuses,
// the connector is broken and the owner told once; a passing check clears it.
func TestAuthFailedIsCheckedBeforeBroken(t *testing.T) {
	e := newEnv(t)
	v := e.connectCoolify("coolify")
	var notes int
	e.svc.Notify = func(_ ctxT, _ uuid.UUID, _ uuid.UUID, _ string) { notes++ }
	checks := e.proxy.Calls(cpc.PathCheck)
	if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: v.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Get(e.ctx, e.user, "coolify"); got.Status != "ok" || notes != 0 || e.proxy.Calls(cpc.PathCheck) != checks+1 {
		t.Fatalf("a refusal the check does not confirm: %s notes %d", got.Status, notes)
	}
	// The token dies at the provider.
	bad, err := cn.SealParent(e.proxy.PublicKey(), cn.Parent{ConnectorID: v.ID, AccountID: e.user.String(), Kind: cn.KindCoolify, Upstream: "https://dash.example.com", Inject: cn.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "bad-dead"}})
	if err != nil {
		t.Fatal(err)
	}
	e.exec("update connectors set sealed = $2 where id = $1", uuid.MustParse(v.ID), bad)
	for i := 0; i < 3; i++ {
		if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: v.ID}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := e.svc.Get(e.ctx, e.user, "coolify")
	if got.Status != "broken" || notes != 1 {
		t.Fatalf("status %s notes %d", got.Status, notes)
	}
	set, _ := e.svc.ForGuest(e.ctx, e.proj)
	if set[0].State != cn.StateBroken {
		t.Fatalf("delivery state %s", set[0].State)
	}
	// The proxy down: inconclusive, nothing changes.
	e.exec("update connectors set status = 'ok', status_reason = null, notified_at = null where id = $1", uuid.MustParse(v.ID))
	e.proxy.SetDown(true)
	if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: v.ID}); err != nil {
		t.Fatal(err)
	}
	e.proxy.SetDown(false)
	if got, _ := e.svc.Get(e.ctx, e.user, "coolify"); got.Status != "ok" {
		t.Fatalf("an inconclusive check marked it %s", got.Status)
	}
}

// The proxy's state names each live host's certificate serials, current
// and previous, and lists placements on those hosts only (critic
// cr-cn-proxy P3-5).
func TestStateNamesHostSerials(t *testing.T) {
	e := newEnv(t)
	lost := uuid.New()
	e.exec("insert into hosts (id, name, state, cert_serial) values ($1, 'host-lost', 'lost', '77')", lost)
	e.exec("insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, guest_id) values ($1, $2, 'gone', 'gone', 'small', 'running', 1, $3, $4)", uuid.New(), e.user, lost, uuid.New())
	st, err := e.svc.State(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Hosts) != 1 || st.Hosts[0].HostID != e.host.String() || strings.Join(st.Hosts[0].CertSerials, ",") != "1001,1000" {
		t.Fatalf("hosts %+v", st.Hosts)
	}
	if len(st.Placements) != 1 || st.Placements[0].HostID != e.host.String() {
		t.Fatalf("placements %+v", st.Placements)
	}
	b, _ := json.Marshal(st)
	t.Logf("state: %s", b)
}

type ctxT = context.Context

// Every live federated delivery carries its env (its shim needs it); only
// the kind's env default is marked env_default.
func TestEnvOnEveryLiveGrantDefaultMarked(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"aws", "aws-2"} {
		e.connectAWS(t, n)
		if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: n, ProjectID: e.proj, Via: cn.ViaCLI}); err != nil {
			t.Fatal(err)
		}
	}
	set, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil || len(set) != 2 {
		t.Fatal(err)
	}
	for _, d := range set {
		if len(d.Env) != 6 || d.EnvDefault != (d.Name == "aws") {
			t.Fatalf("%s env %d default %v", d.Name, len(d.Env), d.EnvDefault)
		}
		t.Logf("%s: env %d names, env_default %v, %s=%s", d.Name, len(d.Env), d.EnvDefault, d.Env[0].Name, d.Env[0].Value)
	}
}

// The proxy's minute of egress per project is added up per minute.
func TestEgressEventsAddUp(t *testing.T) {
	e := newEnv(t)
	at := e.clock.Unix()
	req := cpc.EventsRequest{Events: []cpc.Event{
		{Kind: cpc.EventEgress, ProjectID: e.proj.String(), BytesIn: 1000, BytesOut: 200, At: at},
		{Kind: cpc.EventEgress, ProjectID: e.proj.String(), BytesIn: 500, BytesOut: 50, At: at},
		{Kind: cpc.EventEgress, ProjectID: uuid.New().String(), BytesIn: 9, BytesOut: 9, At: at},
	}}
	if err := e.svc.Events(e.ctx, req); err != nil {
		t.Fatal(err)
	}
	var in, out int64
	if err := e.pool.QueryRow(e.ctx, "select bytes_in, bytes_out from connector_egress where project_id = $1", e.proj).Scan(&in, &out); err != nil || in != 1500 || out != 250 {
		t.Fatalf("egress %d %d %v", in, out, err)
	}
	if err := e.svc.Events(e.ctx, cpc.EventsRequest{Event: cpc.Event{Kind: "nope"}}); code(err) != "invalid" {
		t.Fatalf("unknown kind: %v", err)
	}
	t.Logf("connector_egress for the minute: in %d out %d (a destroyed project's line dropped)", in, out)
}

// connectAWS connects an AWS connector name whose viewer role trusts
// repose, checked: its grants assume the role (DECISIONS I-1914).
func (e *env) connectAWS(t *testing.T, name string) {
	t.Helper()
	role := "arn:aws:iam::123456789012:role/" + name
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "aws", Name: name, Inputs: map[string]string{"viewer_role_arn": role}})
	if err != nil {
		t.Fatal(err)
	}
	e.sts.AddRole(role, sts.Trust{Issuer: e.issuer.URL, Aud: "sts.amazonaws.com", Sub: v.Scopes[0].Sub})
	if _, err := e.svc.Check(e.ctx, e.user, name); err != nil {
		t.Fatal(err)
	}
}
