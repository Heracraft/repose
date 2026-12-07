package connectors_test

import (
	"strings"
	"testing"
)

// A new machine's clone of a GitHub repository (DECISIONS I-1968): in
// App mode the automatic grant must reach it, and every refusal names
// the repository; outside App mode the api lets the machine try.
func TestCloneCheck(t *testing.T) {
	e := newDEnv(t)
	const disk = 40 << 30

	// login mode: nothing to check, the name as asked.
	if got, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", disk); err != nil || got != "owner/web" {
		t.Fatalf("login mode: %q %v", got, err)
	}

	e.connectGitHub(4242, "owner", []string{"owner/Web"}, nil)
	if m := e.githubMode(); m != "app" {
		t.Fatalf("mode %q", m)
	}
	// Reached: GitHub's spelling comes back.
	if got, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", disk); err != nil || got != "owner/Web" {
		t.Fatalf("reached: %q %v", got, err)
	}
	// Not reached: I-1948's refusal, naming what is missing.
	for repo, named := range map[string]string{"owner/missing": "owner/missing", "stranger/web": "stranger"} {
		_, err := e.svc.CloneCheck(e.ctx, e.user, repo, disk)
		if code(err) != "invalid" || !strings.Contains(err.Error(), named) {
			t.Fatalf("%s: %v", repo, err)
		}
	}
	// A repository bigger than half the disk.
	e.exec(`update connectors set github_repos = jsonb_set(github_repos, '{0,size_kb}', to_jsonb(30 * 1024 * 1024)) where name = 'gh-owner'`)
	if _, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", disk); code(err) != "invalid" || !strings.Contains(err.Error(), "owner/Web") {
		t.Fatalf("too big: %v", err)
	}
	if _, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", 100<<30); err != nil {
		t.Fatalf("fits a bigger disk: %v", err)
	}
	// A connector kept to a project list gives a new machine nothing.
	e.exec(`insert into connector_projects (connector_id, project_id) select id, $1 from connectors where name = 'gh-owner'`, e.proj)
	if _, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", 100<<30); code(err) != "invalid" || !strings.Contains(err.Error(), "gh-owner") {
		t.Fatalf("listed connector: %v", err)
	}
	e.exec(`delete from connector_projects`)
	// The automatic grant turned off: the clone would have no access.
	if err := e.svc.SetGitHubAutomatic(e.ctx, e.user, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", 100<<30); code(err) != "invalid" {
		t.Fatalf("automatic off: %v", err)
	}
	if err := e.svc.SetGitHubAutomatic(e.ctx, e.user, true); err != nil {
		t.Fatal(err)
	}
	// A broken connector reaches nothing.
	e.exec(`update connectors set status = 'broken' where name = 'gh-owner'`)
	if _, err := e.svc.CloneCheck(e.ctx, e.user, "owner/web", 100<<30); code(err) != "connector_broken" {
		t.Fatalf("broken: %v", err)
	}
}
