package connectors_test

import (
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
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
