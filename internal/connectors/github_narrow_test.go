package connectors

import "testing"

func TestGitHubNarrowScopes(t *testing.T) {
	gh := Lookup(KindGitHub)
	if gh == nil {
		t.Fatal("github definition missing")
	}

	needs, canon, ok := gh.Narrow("repo:edit:Heracraft/repose-internal")
	if !ok || canon != "repo:edit:heracraft/repose-internal" || len(needs) != 1 {
		t.Fatalf("Narrow single = (%v, %q, %v)", needs, canon, ok)
	}
	if got := GitHubScopeBase(canon); got != "editor" {
		t.Fatalf("GitHubScopeBase(%q) = %q, want editor", canon, got)
	}
	if perms := GitHubPermissionsFor(canon); perms["contents"] != "write" || perms["actions"] != "read" {
		t.Fatalf("GitHubPermissionsFor(%q) = %v", canon, perms)
	}

	// actions:edit:<owner/repo> grants actions: write without repo contents write;
	// combining with repo:edit grants both; editor preset keeps actions: read.
	if perms := GitHubPermissionsFor("actions:edit:Heracraft/repose"); perms["actions"] != "write" || perms["metadata"] != "read" || perms["contents"] != "" {
		t.Fatalf("GitHubPermissionsFor(actions:edit) = %v", perms)
	}
	if perms := GitHubPermissionsFor("actions:read:Heracraft/repose"); perms["actions"] != "read" || perms["contents"] != "" {
		t.Fatalf("GitHubPermissionsFor(actions:read) = %v", perms)
	}
	if perms := GitHubPermissionsFor("repo:edit:Heracraft/repose-internal,actions:edit:Heracraft/repose"); perms["contents"] != "write" || perms["actions"] != "write" {
		t.Fatalf("GitHubPermissionsFor(repo:edit+actions:edit) = %v", perms)
	}
	if perms := GitHubPermissionsFor("repo:read:Heracraft/repose,actions:edit:Heracraft/repose"); perms["contents"] != "read" || perms["actions"] != "write" {
		t.Fatalf("GitHubPermissionsFor(repo:read+actions:edit) = %v", perms)
	}
	if perms := GitHubPermissionsFor("editor"); perms["actions"] != "read" {
		t.Fatalf("GitHubPermissionsFor(editor) actions = %q, want read", perms["actions"])
	}
	if gh.ScopeCovers("repo:edit:heracraft/repose", "actions:edit:heracraft/repose") {
		t.Fatal("repo:edit must not cover actions:edit")
	}
	if u, ok := gh.NarrowUnion("repo:edit:heracraft/repose", "actions:edit:Heracraft/repose"); !ok || u != "actions:edit:heracraft/repose,repo:edit:heracraft/repose" {
		t.Fatalf("NarrowUnion(repo+actions) = (%q, %v)", u, ok)
	}

	if _, _, ok := gh.Narrow("repo:read"); ok {
		t.Fatal("expected repo:read without owner/repo to be rejected")
	}
	if _, _, ok := gh.Narrow("repo:read:justname"); ok {
		t.Fatal("expected repo:read:justname without slash to be rejected")
	}

	// Widening from one repo to two repos unions them cleanly.
	u, ok := gh.NarrowUnion("repo:edit:heracraft/repose", "repo:edit:Heracraft/repose-internal")
	if !ok || u != "repo:edit:heracraft/repose,repo:edit:heracraft/repose-internal" {
		t.Fatalf("NarrowUnion = (%q, %v)", u, ok)
	}
	if !gh.ScopeCovers(u, "repo:read:heracraft/repose-internal") {
		t.Fatalf("expected %q to cover repo:read:heracraft/repose-internal", u)
	}
	if gh.ScopeCovers("repo:edit:heracraft/repose", "repo:edit:heracraft/repose-internal") {
		t.Fatal("single-repo grant must not cover a different repo")
	}
}

func TestSuggestGitHubName(t *testing.T) {
	if got := SuggestGitHubName("Heracraft", nil); got != "github" {
		t.Fatalf("first install = %q, want github", got)
	}
	if got := SuggestGitHubName("teKsafari", []string{"github"}); got != "github-teksafari" {
		t.Fatalf("second org install = %q, want github-teksafari", got)
	}
	if got := SuggestGitHubName("teKsafari", []string{"github", "github-teksafari"}); got != "github-2" {
		t.Fatalf("duplicate org name = %q, want github-2", got)
	}
	if got := SuggestGitHubName("My_Org.Name", []string{"github"}); got != "github-my-org-name" {
		t.Fatalf("slugged org = %q, want github-my-org-name", got)
	}
}
