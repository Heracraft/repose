package connectors_test

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
)

// TestGitHubStaleRepoIDRefreshesAndRetriesOn403 (DECISIONS I-2088):
// when a repository is deleted and recreated (changing its GitHub repository ID
// while keeping its name), connectors.github_repos holds the stale ID and
// passes name lookup. mintDirect must refresh github_repos once when
// /token/scoped refuses the stale ID and retry with the new ID instead of
// parking the grant in 15-minute provider_refused backoff. When the repository
// is gone from the installation, it surfaces pending_reason="no_repositories",
// and a passing Check retries pending grants immediately.
func TestGitHubStaleRepoIDRefreshesAndRetriesOn403(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(77, "acme", []string{"acme/repose-internal", "acme/repose"}, nil)

	// Simulate acme/repose being deleted and recreated: the cached github_repos
	// row still holds the old ID (1001) while GitHub now has acme/repose at a
	// different index/ID (1002, after adding another repo at index 1).
	e.gh.AddInstallation(fakegh.Installation{
		ID:           77,
		Account:      "acme",
		Org:          true,
		Admins:       []string{"owner"},
		Repositories: []string{"acme/repose-internal", "acme/other", "acme/repose"},
		Permissions:  ghAllPerms,
		Users:        []string{"owner"},
	})
	// Overwrite cached github_repos with a stale ID (9999) for acme/repose so
	// the first /token/scoped call is refused with a nonexistent repository_id.
	e.exec(`update connectors set github_repos = '[{"id":1000,"name":"acme/repose-internal","push":true,"target":"acme"},{"id":9999,"name":"acme/repose","push":true,"target":"acme"}]'::jsonb where name = 'gh-acme'`)

	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID:    e.user,
		Name:      "gh-acme",
		ProjectID: e.proj,
		Scope:     "repo:edit:acme/repose-internal,repo:edit:acme/repose",
		DurationS: 3600,
		Via:       cn.ViaDashboard,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if gv.State != cn.GrantLive || gv.PendingReason != "" {
		t.Fatalf("expected live grant after stale-ID refresh retry, got state=%q pending_reason=%q", gv.State, gv.PendingReason)
	}
	ms := e.gh.Mints()
	if len(ms) == 0 {
		t.Fatal("expected a minted scoped token")
	}
	last := ms[len(ms)-1]
	got := strings.Join(last.Repositories, ",")
	if !strings.Contains(got, "acme/repose-internal") || !strings.Contains(got, "acme/repose") {
		t.Fatalf("minted repos = %q, want both acme/repose-internal and acme/repose", got)
	}

	// Second scenario: acme/repose is removed from the installation while the
	// cache still lists it with a stale ID. mintDirect refreshes (updating
	// github_repos), sees it missing, and surfaces pending_reason="provider_refused"
	// on GrantView rather than hiding it behind "setting up".
	e.gh.AddInstallation(fakegh.Installation{
		ID:           77,
		Account:      "acme",
		Org:          true,
		Admins:       []string{"owner"},
		Repositories: []string{"acme/repose-internal"},
		Permissions:  ghAllPerms,
		Users:        []string{"owner"},
	})
	e.exec(`update connectors set github_repos = '[{"id":1000,"name":"acme/repose-internal","push":true,"target":"acme"},{"id":9999,"name":"acme/repose","push":true,"target":"acme"}]'::jsonb where name = 'gh-acme'`)

	gv2, err := e.svc.Issue(e.ctx, connectors.IssueInput{
		UserID:    e.user,
		Name:      "gh-acme",
		ProjectID: e.proj,
		Scope:     "repo:edit:acme/repose-internal,repo:edit:acme/repose",
		DurationS: 3600,
		Via:       cn.ViaDashboard,
	})
	if err != nil {
		t.Fatalf("Issue missing repo: %v", err)
	}
	if gv2.State != cn.GrantPending || gv2.PendingReason != "provider_refused" {
		t.Fatalf("expected pending provider_refused, got state=%q pending_reason=%q", gv2.State, gv2.PendingReason)
	}

	// Third scenario: owner re-adds acme/repose to the GitHub App and clicks
	// Refresh (Service.Check) while connector status is still 'ok'. The pending
	// grant must be retried immediately and become live.
	e.gh.AddInstallation(fakegh.Installation{
		ID:           77,
		Account:      "acme",
		Org:          true,
		Admins:       []string{"owner"},
		Repositories: []string{"acme/repose-internal", "acme/repose"},
		Permissions:  ghAllPerms,
		Users:        []string{"owner"},
	})
	if _, err := e.svc.Check(e.ctx, e.user, "gh-acme"); err != nil {
		t.Fatalf("Check: %v", err)
	}
	list, err := e.svc.Grants(e.ctx, e.user, "gh-acme")
	if err != nil {
		t.Fatal(err)
	}
	var found *connectors.GrantView
	for i := range list {
		if list[i].ID == gv2.ID {
			found = &list[i]
			break
		}
	}
	if found == nil || found.State != cn.GrantLive || found.PendingReason != "" {
		t.Fatalf("grant after Check = %+v, want live with empty pending_reason", found)
	}
}
