package connectors_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
)

// GitHub mode per account and App mode's automatic grant (DECISIONS
// I-1872, I-1874, I-1908).

func (e *dEnv) githubMode() string {
	e.t.Helper()
	var m string
	if err := e.pool.QueryRow(e.ctx, "select github_mode from users where id = $1", e.user).Scan(&m); err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *dEnv) connectGitHub(id int64, account string, repos []string, access map[string]map[string]string) {
	e.t.Helper()
	e.gh.AddInstallation(fakegh.Installation{ID: id, Account: account, Org: account != "owner", Admins: []string{"owner"}, Repositories: repos,
		Permissions: ghAllPerms, Users: []string{"owner"}, Access: access})
	code := "code-" + account
	e.gh.AddCode(code, "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: strings.TrimSpace(itoa(id)), Code: code, Name: "gh-" + account}); err != nil {
		e.t.Fatal(err)
	}
}

func itoa(n int64) string {
	var b []byte
	for n > 0 || len(b) == 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// The App mode needs a working GitHub connector; connecting sets it;
// outside it no GitHub grant is made; leaving it ends the live ones; the
// last connector gone leaves none, never login.
func TestGitHubModeSwitches(t *testing.T) {
	e := newDEnv(t)
	e.exec("update projects set remote_url = 'github.com/owner/web' where id = $1", e.proj)
	if m := e.githubMode(); m != "login" {
		t.Fatalf("a new account's mode is %q", m)
	}
	if err := e.svc.SetGitHubMode(e.ctx, e.user, "app"); code(err) != "github_not_connected" {
		t.Fatalf("app without a connector: %v", err)
	}
	if err := e.svc.SetGitHubMode(e.ctx, e.user, "bot"); code(err) != "invalid" {
		t.Fatalf("an unknown mode: %v", err)
	}
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if m := e.githubMode(); m != "app" {
		t.Fatalf("connecting left the mode %q", m)
	}
	if err := e.svc.SetGitHubMode(e.ctx, e.user, "login"); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null"); n != 0 {
		t.Fatalf("%d GitHub grants live in login mode", n)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaDashboard}); code(err) != "github_mode_off" {
		t.Fatalf("a GitHub grant in login mode: %v", err)
	}
	if err := e.svc.SetGitHubMode(e.ctx, e.user, "app"); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null and github_repo = 'owner/web'"); n != 1 {
		t.Fatalf("entering app mode issued %d automatic grants, want 1", n)
	}
	if err := e.svc.Disconnect(e.ctx, e.user, "gh-owner", false); err != nil {
		t.Fatal(err)
	}
	if m := e.githubMode(); m != "none" {
		t.Fatalf("after the last GitHub connector went the mode is %q", m)
	}
}

// A machine in App mode pushes to its own project's repository without
// asking, and to nothing else; gh uses that token. An agent's grant
// reaches the same repository, never the rest (I-1882); the automatic
// one comes back after it.
func TestGitHubDefaultGrantIsTheProjectsRepository(t *testing.T) {
	e := newDEnv(t)
	e.exec("update projects set remote_url = 'github.com/acme/web' where id = $1", e.proj)
	e.connectGitHub(4242, "owner", []string{"owner/notes"}, nil)
	e.connectGitHub(77, "acme", []string{"acme/web", "acme/api", "acme/payroll"}, map[string]map[string]string{"owner": {"acme/payroll": "pull"}})
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	ms := e.gh.Mints()
	if len(ms) != 1 {
		t.Fatalf("%d children made at start, want 1", len(ms))
	}
	if ms[0].User != "owner" || strings.Join(ms[0].Repositories, ",") != "acme/web" || ms[0].Permissions["contents"] != "write" {
		t.Fatalf("the default child: %+v", ms[0])
	}
	d := e.delivery("gh-acme")
	if file(d, "token") != ms[0].Token || file(d, "repositories") != "acme/web\n" || file(d, cn.GitHubGhUserFile) != "owner" {
		t.Fatalf("delivery: token %v repositories %q gh-user %q", file(d, "token") != "", file(d, "repositories"), file(d, cn.GitHubGhUserFile))
	}
	if d := e.delivery("gh-owner"); d.Grant == "live" || file(d, cn.GitHubGhUserFile) != "" {
		t.Fatalf("the other installation was granted: %+v", d)
	}

	// The agent asks and is given it: the project's own repository only.
	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-acme", ProjectID: e.proj, Scope: "viewer", DurationS: 3600, Via: cn.ViaDashboard})
	if err != nil {
		t.Fatal(err)
	}
	ms = e.gh.Mints()
	if got := strings.Join(sortedCopy(ms[len(ms)-1].Repositories), ","); got != "acme/web" {
		t.Fatalf("the agent's grant reaches %s", got)
	}
	if file(e.delivery("gh-acme"), cn.GitHubGhUserFile) != "owner" {
		t.Fatal("gh lost the token under the wider grant")
	}
	_ = e.svc.Tick(e.ctx)
	if n := e.count("select count(*) from connector_grants where ended_at is null"); n != 1 {
		t.Fatalf("%d live grants under the wider one, want 1", n)
	}
	// It ends, and nothing comes back on its own: an agent asks, and its
	// ask for its own repository is granted at once, at editor (I-1910);
	// one for a connector that does not reach it waits for a tap.
	if err := e.svc.Revoke(e.ctx, e.user, e.proj, uuid.MustParse(gv.ID)); err != nil {
		t.Fatal(err)
	}
	_ = e.svc.Tick(e.ctx)
	if n := e.count("select count(*) from connector_grants where ended_at is null"); n != 0 {
		t.Fatalf("%d grants came back with nobody asking", n)
	}
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-acme", "", 0)
	if err != nil || !ask.Auto || ask.Scope != "editor" || ask.DurationS != cn.DefaultGrantSeconds {
		t.Fatalf("the agent's ask: %+v (%v)", ask, err)
	}
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-owner", "", 0); err != nil || ask.Unknown || ask.Auto {
		t.Fatalf("an ask of a connector that does not reach the repository: %+v (%v)", ask, err)
	}
}

// App mode's grant of a machine's own repository is recorded as
// automatic, never standing; the account's switch turns it off and on; a
// standing grant the owner sets is still one; the connect's switch to the
// App is audited (I-1908).
func TestGitHubAutomaticGrantSwitch(t *testing.T) {
	e := newDEnv(t)
	e.exec("update projects set remote_url = 'github.com/owner/web' where id = $1", e.proj)
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if n := e.count("select count(*) from audit_log where action = 'github_mode' and detail->>'to' = 'app' and detail->>'by' = 'connect'"); n != 1 {
		t.Fatalf("the connect's switch to the App left %d audit rows, want 1", n)
	}
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null and granted_via = 'automatic' and github_repo = 'owner/web'"); n != 1 {
		t.Fatalf("%d live automatic grants, want 1", n)
	}
	if file(e.delivery("gh-owner"), cn.GitHubAskFile) != "" {
		t.Fatal("a live grant's delivery carries the ask line")
	}
	if n := e.count("select count(*) from connector_grants where granted_via = 'standing'"); n != 0 {
		t.Fatalf("%d grants recorded as standing with no standing grant set", n)
	}
	// The first hour, and nothing renews it (I-1910).
	if n := e.count("select count(*) from connector_grants where ended_at is null and abs(extract(epoch from expires_at - starts_at) - 3600) < 5"); n != 1 {
		t.Fatalf("%d one-hour automatic grants, want 1", n)
	}
	e.advance(50 * time.Minute)
	_ = e.svc.Tick(e.ctx)
	if n := e.count("select count(*) from connector_grants"); n != 1 {
		t.Fatalf("near its end the tick made %d grants, want the one", n)
	}

	// Off: the live one ends, and neither a start nor the tick gives it back.
	if err := e.svc.SetGitHubAutomatic(e.ctx, e.user, false); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null"); n != 0 {
		t.Fatalf("%d grants live with the switch off", n)
	}
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	_ = e.svc.Tick(e.ctx)
	if n := e.count("select count(*) from connector_grants where ended_at is null"); n != 0 {
		t.Fatalf("%d grants came back with the switch off", n)
	}
	if n := e.count("select count(*) from audit_log where action = 'github_automatic' and detail->>'to' = 'false'"); n != 1 {
		t.Fatalf("turning it off left %d audit rows, want 1", n)
	}
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-owner", "", 0); err != nil || ask.Auto || ask.Scope != "viewer" {
		t.Fatalf("an ask with the switch off: %+v (%v)", ask, err)
	}
	// No grant in App mode: git's helper has a line to print; outside
	// App mode gh answers, and it has none.
	if !strings.Contains(file(e.delivery("gh-owner"), cn.GitHubAskFile), "repose-ask --grant gh-owner") {
		t.Fatal("no grant in App mode: no ask line")
	}
	if err := e.svc.SetGitHubMode(e.ctx, e.user, "login"); err != nil {
		t.Fatal(err)
	}
	if file(e.delivery("gh-owner"), cn.GitHubAskFile) != "" {
		t.Fatal("login mode carries the ask line")
	}
	if err := e.svc.SetGitHubMode(e.ctx, e.user, "app"); err != nil {
		t.Fatal(err)
	}

	// A standing grant the owner sets is recorded as one.
	if _, err := e.svc.SetStanding(e.ctx, e.user, "gh-owner", []connectors.Standing{{ProjectID: e.proj, Scope: "viewer"}}); err != nil {
		t.Fatal(err)
	}
	_ = e.svc.Tick(e.ctx)
	if n := e.count("select count(*) from connector_grants where ended_at is null and granted_via = 'standing'"); n != 1 {
		t.Fatalf("the owner's standing grant: %d live, want 1", n)
	}
	if _, err := e.svc.SetStanding(e.ctx, e.user, "gh-owner", nil); err != nil {
		t.Fatal(err)
	}
	e.exec("update connector_grants set ended_at = now(), end_reason = 'revoked' where ended_at is null")

	// On: the running machine gets it now, not at the next tick.
	if err := e.svc.SetGitHubAutomatic(e.ctx, e.user, true); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null and granted_via = 'automatic'"); n != 1 {
		t.Fatalf("turning it on issued %d automatic grants, want 1", n)
	}
}

// A project with no remote (made on the dashboard) gets nothing without
// asking (I-1882); one whose remote no connector reaches, or on another
// host, gets none either.
func TestGitHubDefaultGrantWithoutARemote(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(4242, "owner", []string{"owner/web", "owner/api"}, nil)
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	if ms := e.gh.Mints(); len(ms) != 0 {
		t.Fatalf("no remote: %+v", ms)
	}
	for _, remote := range []string{"github.com/someone/else", "gitlab.com/owner/web"} {
		e.exec("update connector_grants set ended_at = now(), end_reason = 'revoked' where ended_at is null")
		e.exec("update projects set remote_url = $2 where id = $1", e.proj, remote)
		before := len(e.gh.Mints())
		if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
			t.Fatal(err)
		}
		if n := len(e.gh.Mints()) - before; n != 0 {
			t.Fatalf("remote %s got %d children", remote, n)
		}
	}
}

// GitHub may end a child when its parent user token is refreshed: every
// live child made before the refresh is made again at the next tick.
func TestGitHubChildrenMadeAgainAfterRefresh(t *testing.T) {
	e := newDEnv(t)
	e.gh.KillChildrenOnRefresh = true
	e.connectGitHub(4242, "owner", []string{"owner/web"}, nil)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "editor", DurationS: 12 * 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	first := file(e.delivery("gh-owner"), "token")
	// Something else refreshes the user token: a connect check 7h40m on.
	e.advance(7*time.Hour + 40*time.Minute)
	if _, err := e.svc.Check(e.ctx, e.user, "gh-owner"); err != nil {
		t.Fatal(err)
	}
	if e.gh.Refreshes() != 1 {
		t.Fatalf("refreshes %d", e.gh.Refreshes())
	}
	_ = e.svc.Tick(e.ctx)
	second := file(e.delivery("gh-owner"), "token")
	if second == "" || second == first {
		t.Fatalf("the child was not made again after the refresh: %q", second)
	}
}

// One grant GitHub refuses (here a repository the installation lost after
// the connector listed it) waits on its own; the connector keeps working
// and nothing marks it broken (I-1882, the live failure of 2026-12-01).
func TestGitHubRefusalIsTheGrants(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(4242, "owner", []string{"owner/web", "owner/api"}, nil)
	e.gh.AddInstallation(fakegh.Installation{ID: 4242, Account: "owner", Admins: []string{"owner"}, Repositories: []string{"owner/web"},
		Permissions: ghAllPerms, Users: []string{"owner"}})
	// A narrow grant names its repository, so GitHub refuses the one the
	// installation lost (a whole-account grant names none, I-1946).
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "repo:read:owner/api", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null and pending_reason = 'provider_refused'"); n != 1 {
		t.Fatalf("%d grants wait on GitHub's refusal, want 1", n)
	}
	_ = e.svc.Tick(e.ctx)
	if v, _ := e.svc.Get(e.ctx, e.user, "gh-owner"); v.Status != "ok" {
		t.Fatalf("one refused grant broke the connector: %s/%s", v.Status, v.StatusReason)
	}
}

// A temporary machine made in a checkout of a GitHub repository reaches
// that repository as any project does: its checkout_remote stands in for
// the remote_url it never has (DECISIONS I-1918, I-347).
func TestGitHubAutomaticGrantOnATemporaryMachine(t *testing.T) {
	e := newDEnv(t)
	e.exec("update projects set remote_url = null, checkout_remote = 'github.com/owner/web', expires_at = now() + interval '1 hour' where id = $1", e.proj)
	e.connectGitHub(4242, "owner", []string{"owner/web", "owner/api"}, nil)
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null and granted_via = 'automatic' and github_repo = 'owner/web'"); n != 1 {
		t.Fatalf("%d automatic grants of owner/web, want 1", n)
	}
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-owner", "", 0); err != nil || !ask.Auto {
		t.Fatalf("the agent's ask: %+v (%v)", ask, err)
	}
}
