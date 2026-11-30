package connectors_test

import (
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
)

// Regression tests from critic cr-cn-more's probes
// (/mnt/nixstore/sharing/cr-cn-more/probes), each red on 421426c52.

func (e *dEnv) secondAccount(handle string) (uuid.UUID, uuid.UUID) {
	other, proj, guest := store.NewID(), store.NewID(), store.NewID()
	e.exec("insert into users (id, logto_sub, handle, email, billing_status, has_card, connectors_enabled) values ($1, $2, $3, $4, 'trial', true, true)", other, "sub-"+handle, handle, handle+"@example.com")
	e.exec("insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, guest_id) values ($1, $2, 'w2', 'w2', 'small', 'running', 1, $3, $4)", proj, other, e.host, guest)
	return other, proj
}

// P0-1: an organisation member who merely sees an installation (read on
// one repository) cannot connect it, on a fresh installation or on one
// another repose account holds; only the organisation's owner can, and
// only one repose account holds an installation.
func TestCriticOrgMemberCannotConnectInstallation(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 77, Account: "acme", Org: true, Admins: []string{"acme-admin"}, Repositories: []string{"acme/payroll", "acme/web"},
		Permissions: ghAllPerms, Users: []string{"acme-admin", "intern"}, Access: map[string]map[string]string{"intern": {"acme/web": "pull"}}})
	other, proj2 := e.secondAccount("intern")

	// The member first, on the fresh installation: refused, they do not
	// own it.
	e.gh.AddCode("c-intern-1", "intern")
	if _, err := e.svc.GitHubSetup(e.ctx, other, connectors.GitHubSetupInput{InstallationID: "77", Code: "c-intern-1"}); code(err) != "forbidden" {
		t.Fatalf("member on a fresh installation: %v", err)
	}
	// The owner connects it.
	e.gh.AddCode("c-admin", "acme-admin")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "77", Code: "c-admin"}); err != nil {
		t.Fatal(err)
	}
	// Then the member again, and even the owner from a second repose
	// account: one installation, one repose account.
	e.gh.AddCode("c-intern-2", "intern")
	if _, err := e.svc.GitHubSetup(e.ctx, other, connectors.GitHubSetupInput{InstallationID: "77", Code: "c-intern-2"}); code(err) != "installation_taken" {
		t.Fatalf("member on a held installation: %v", err)
	}
	e.gh.AddCode("c-admin-2", "acme-admin")
	if _, err := e.svc.GitHubSetup(e.ctx, other, connectors.GitHubSetupInput{InstallationID: "77", Code: "c-admin-2"}); code(err) != "installation_taken" {
		t.Fatalf("owner on a second account: %v", err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: other, Name: "github", ProjectID: proj2, Scope: "editor", Via: cn.ViaDashboard}); code(err) != "not_found" {
		t.Fatalf("the second account has a github connector: %v", err)
	}
	t.Logf("fake GitHub mints (the owner's check only): %d", len(e.gh.Mints()))
}

// P0-1: every token is minted for the repositories the connecting owner
// reaches; editor only for those they can push to.
func TestCriticTokensLimitedToOwnersRepositories(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 78, Account: "acme", Org: true, Admins: []string{"boss"}, Repositories: []string{"acme/payroll", "acme/web", "acme/legal"},
		Permissions: ghAllPerms, Users: []string{"boss"}, Access: map[string]map[string]string{"boss": {"acme/payroll": "pull"}}})
	e.gh.AddCode("c", "boss")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "78", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	for _, sc := range []string{"viewer", "editor"} {
		if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: sc, Via: cn.ViaDashboard}); err != nil {
			t.Fatal(err)
		}
		ms := e.gh.Mints()
		got := append([]string(nil), ms[len(ms)-1].Repositories...)
		sort.Strings(got)
		want := "acme/legal,acme/payroll,acme/web"
		if sc == "editor" {
			want = "acme/legal,acme/web"
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("%s token reaches %v, want %s", sc, got, want)
		}
		d := e.delivery("github")
		repos := file(d, "repositories")
		if sc == "viewer" && repos != "" || sc == "editor" && repos != "acme/legal\nacme/web\n" {
			t.Fatalf("%s repositories file %q", sc, repos)
		}
		t.Logf("%s token: %v; repositories file %q", sc, got, repos)
	}
}

// P1-1: a viewer grant carries no repositories file, so git keeps the
// user's gh login for every repository (the probe, kept).
func TestCriticViewerGrantLeavesGitToGh(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 4242, Account: "owner", Repositories: []string{"owner/web"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddCode("c", "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	d := e.delivery("github")
	if file(d, "repositories") != "" || file(d, "token") == "" {
		t.Fatalf("viewer grant: repositories %q token set %v", file(d, "repositories"), file(d, "token") != "")
	}
}

// P1-2: one 401 from a machine does not break a healthy GitHub connector:
// the api mints a fresh token first, and breaks it only when GitHub
// refuses that too (the probe, kept, and its other half).
func TestCriticGitHubAuthFailedChecksFirst(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 4242, Account: "owner", Repositories: []string{"owner/web"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddCode("c", "owner")
	v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242", Code: "c"})
	if err != nil {
		t.Fatal(err)
	}
	uid := uuid.MustParse(v.ID)
	if err := e.svc.AuthFailed(e.ctx, uid); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.svc.Get(e.ctx, e.user, "github"); v.Status != "ok" {
		t.Fatalf("one 401 broke a healthy connector: %s", v.Status)
	}
	e.advance(2 * time.Minute) // one check a minute per connector
	e.gh.RemoveInstallation(4242)
	if err := e.svc.AuthFailed(e.ctx, uid); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.svc.Get(e.ctx, e.user, "github"); v.Status != "broken" {
		t.Fatalf("after uninstall: %s", v.Status)
	}
}

// P2-1: GitHub's rate limit is not a refusal of the installation.
func TestCriticRateLimitIsNotGone(t *testing.T) {
	if github.Gone(&github.Error{Status: http.StatusForbidden, RateLimited: true}) {
		t.Fatal("a rate-limited 403 counts as gone")
	}
	if !github.Gone(&github.Error{Status: http.StatusForbidden}) {
		t.Fatal("a 403 without the rate limit headers is not gone")
	}
}

// P3-8: back from a change made on GitHub without a code: an installation
// this account holds is refreshed; nothing new connects without one.
func TestCriticSetupWithoutCode(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 4242, Account: "owner", Repositories: []string{"owner/web"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddInstallation(fakegh.Installation{ID: 5, Account: "owner", Repositories: []string{"owner/x"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "5"}); code(err) != "invalid" {
		t.Fatalf("new installation without a code: %v", err)
	}
	e.gh.AddCode("c", "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	if v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242"}); err != nil || v.Name != "github" {
		t.Fatalf("refresh without a code: %+v %v", v, err)
	}
}

// cr-cn-proxy P3-B: a refusal of one grant's minted child, while the
// parent (or the App) still works, re-mints that grant's child under the
// next name and revokes the dead handle; the connector stays ok. Grafana
// through the proxy's auth_failed event (by seal id), Cloudflare and
// GitHub through the guest's report; an event naming no child re-mints
// nothing.
func TestCriticRefusedChildIsMintedAgain(t *testing.T) {
	e := newDEnv(t)
	e.connectGrafana()
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "cloudflare", Inputs: map[string]string{"account_id": "0123456789abcdef0123456789abcdef"}, Token: "cf-parent"}); err != nil {
		t.Fatal(err)
	}
	e.gh.AddInstallation(fakegh.Installation{ID: 4242, Account: "owner", Repositories: []string{"owner/web"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddCode("c", "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	grants := map[string]*connectors.GrantView{}
	for _, n := range []string{"grafana", "cloudflare", "github"} {
		gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: n, ProjectID: e.proj, Scope: "viewer", Via: cn.ViaDashboard})
		if err != nil || gv.State != "live" {
			t.Fatalf("%s: %+v %v", n, gv, err)
		}
		grants[n] = gv
	}
	// Past the minute between checks and the window between re-mints.
	e.advance(11 * time.Minute)
	handles := func(n string) []string {
		return e.rows("select handle || ' ' || coalesce(revoked_at::text, 'live') from connector_children where grant_id = $1 order by created_at", mustUUID(t, grants[n].ID))
	}
	// An event with no seal id: checked, nothing minted again.
	g0 := handles("grafana")
	if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: grants["grafana"].ConnectorID, At: 1}); err != nil {
		t.Fatal(err)
	}
	if got := handles("grafana"); len(got) != len(g0) {
		t.Fatalf("an event without a child re-minted: %v", got)
	}
	e.advance(2 * time.Minute)
	// Grafana, by the failed child's seal id.
	var sid string
	if err := e.pool.QueryRow(e.ctx, "select sid::text from connector_seals where grant_id = $1 and revoked_at is null", mustUUID(t, grants["grafana"].ID)).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: grants["grafana"].ConnectorID, SID: sid, At: 1}); err != nil {
		t.Fatal(err)
	}
	// Cloudflare and GitHub, from the machine.
	for _, n := range []string{"cloudflare", "github"} {
		e.svc.GuestAuthFailed(e.ctx, e.proj, mustUUID(t, grants[n].ConnectorID))
	}
	for _, n := range []string{"grafana", "cloudflare", "github"} {
		hs := handles(n)
		t.Logf("%s children after the refusal: %v", n, hs)
		if len(hs) != 2 || strings.HasSuffix(hs[0], " live") || !strings.HasSuffix(hs[1], " live") {
			t.Fatalf("%s: want the dead child revoked and a new live one, got %v", n, hs)
		}
		if v, _ := e.svc.Get(e.ctx, e.user, n); v.Status != "ok" {
			t.Fatalf("%s broke: %s", n, v.Status)
		}
		d := e.delivery(n)
		if d.Grant != "live" {
			t.Fatalf("%s delivery after re-mint: %s", n, d.Grant)
		}
	}
	var ns []string
	for _, m := range e.proxy.Mints() {
		ns = append(ns, m.Name[len(m.Name)-2:])
	}
	t.Logf("proxy mint name suffixes: %v; proxy revoked %v; GitHub revoked %d", ns, e.proxy.Revoked(), len(e.gh.Revoked()))
}

// Owner ruling 2026-11-30: a Coolify connector works with MCP off. The
// check finds the REST API but no MCP server, the connector is ok with
// mcp_off, machines get no MCP entry (mcp_off on the delivery) and
// COOLIFY_URL at the relay's base with no token; a later check that finds
// MCP on clears it and pushes.
func TestCoolifyWithoutMCP(t *testing.T) {
	e := newDEnv(t)
	e.proxy.SetMCPOff(true)
	v := e.connectCoolify("coolify")
	if v.Status != "ok" || !v.MCPOff {
		t.Fatalf("connect with MCP off: %+v", v)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "coolify", ProjectID: e.proj, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	d := e.delivery("coolify")
	ev := envOf(d)
	if !d.McpOff || d.Grant != "live" || ev["COOLIFY_URL"] != "http://127.0.0.1:9228/coolify" || len(d.Sealed) == 0 {
		t.Fatalf("delivery %+v env %v", d, ev)
	}
	for k, val := range ev {
		if strings.Contains(val, coolifyToken) {
			t.Fatalf("env %s carries the token", k)
		}
	}
	e.mu.Lock()
	before := e.pushes[e.proj]
	e.mu.Unlock()
	e.proxy.SetMCPOff(false)
	v, err := e.svc.Check(e.ctx, e.user, "coolify")
	if err != nil || v.MCPOff || len(v.Tools) == 0 {
		t.Fatalf("check with MCP on: %+v %v", v, err)
	}
	if d := e.delivery("coolify"); d.McpOff {
		t.Fatal("delivery keeps mcp_off after MCP came on")
	}
	e.mu.Lock()
	after := e.pushes[e.proj]
	e.mu.Unlock()
	if after <= before {
		t.Fatal("MCP coming on pushed nothing")
	}
	// And off again.
	e.proxy.SetMCPOff(true)
	if v, err := e.svc.Check(e.ctx, e.user, "coolify"); err != nil || !v.MCPOff || v.Status != "ok" {
		t.Fatalf("check with MCP off again: %+v %v", v, err)
	}
}
