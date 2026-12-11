package connectors_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
)

// ENG-387, I-1946: GitHub takes at most 50 repository_ids in a scoped
// token. A whole-account grant (no remote, a preset scope) names none and
// reaches every repository the user reaches there; a narrow grant still
// names its own.
func TestGitHubWholeAccountGrantNamesNoRepositories(t *testing.T) {
	e := newDEnv(t)
	var repos []string
	for i := 0; i < 111; i++ {
		repos = append(repos, fmt.Sprintf("owner/r%03d", i))
	}
	e.connectGitHub(4242, "owner", repos, nil)

	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "viewer", DurationS: 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	ms := e.gh.Mints()
	if len(ms) != 1 || len(ms[0].Repositories) != 111 {
		t.Fatalf("whole-account child: %d mints, last reaches %d repositories", len(ms), len(ms[len(ms)-1].Repositories))
	}
	d := e.delivery("gh-owner")
	if d.Grant != cn.GrantLive || strings.Count(file(d, "repositories"), "\n") != 111 {
		t.Fatalf("delivery: grant %q, %d repositories", d.Grant, strings.Count(file(d, "repositories"), "\n"))
	}

	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-owner", ProjectID: e.proj, Scope: "repo:read:owner/r007", DurationS: 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	ms = e.gh.Mints()
	if got := strings.Join(ms[len(ms)-1].Repositories, ","); got != "owner/r007" {
		t.Fatalf("narrow child reaches %q", got)
	}
}

// I-2091: actions:edit:<owner/repo> mints actions: write without pulling
// actions: write into editor or repo:edit grants for installations that
// have not approved Actions write on GitHub.
func TestGitHubActionsNarrowScopeMintsActionsWrite(t *testing.T) {
	e := newDEnv(t)
	// 1. Un-upgraded installation (actions: read only): repo:edit still succeeds.
	e.connectGitHub(4242, "owner", []string{"owner/app", "owner/other"}, nil)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID: e.user, Name: "gh-owner", ProjectID: e.proj,
		Scope: "repo:edit:owner/app", DurationS: 3600, Via: cn.ViaDashboard,
	}); err != nil {
		t.Fatal(err)
	}
	ms := e.gh.Mints()
	if len(ms) != 1 || ms[0].Permissions["actions"] != "read" {
		t.Fatalf("un-upgraded repo:edit mints = %+v, want 1 mint with actions=read", ms)
	}

	// 2. Upgraded installation (actions: write approved): actions:edit mints actions=write.
	upgraded := make(map[string]string, len(ghAllPerms))
	for k, v := range ghAllPerms {
		upgraded[k] = v
	}
	upgraded["actions"] = "write"
	e.gh.AddInstallation(fakegh.Installation{
		ID: 4243, Account: "acme", Org: true, Admins: []string{"owner"},
		Repositories: []string{"acme/app", "acme/other"},
		Permissions:  upgraded, Users: []string{"owner"},
	})
	e.gh.AddCode("code-acme", "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{
		InstallationID: "4243", Code: "code-acme", Name: "gh-acme",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID: e.user, Name: "gh-acme", ProjectID: e.proj,
		Scope: "actions:edit:acme/app", DurationS: 3600, Via: cn.ViaDashboard,
	}); err != nil {
		t.Fatal(err)
	}
	ms = e.gh.Mints()
	if len(ms) < 2 {
		t.Fatalf("expected actions:edit mint, got %d total mints", len(ms))
	}
	last := ms[len(ms)-1]
	if got := strings.Join(last.Repositories, ","); got != "acme/app" {
		t.Fatalf("actions:edit repositories = %q, want acme/app", got)
	}
	if last.Permissions["actions"] != "write" || last.Permissions["metadata"] != "read" || last.Permissions["contents"] != "" {
		t.Fatalf("actions:edit permissions = %v, want actions=write metadata=read only", last.Permissions)
	}

	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID: e.user, Name: "gh-acme", ProjectID: e.proj,
		Scope: "repo:edit:acme/app,actions:edit:acme/app", DurationS: 3600, Via: cn.ViaDashboard,
	}); err != nil {
		t.Fatal(err)
	}
	ms = e.gh.Mints()
	last = ms[len(ms)-1]
	if last.Permissions["contents"] != "write" || last.Permissions["actions"] != "write" {
		t.Fatalf("repo:edit+actions:edit permissions = %v, want contents=write and actions=write", last.Permissions)
	}
}
