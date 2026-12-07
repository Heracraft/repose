package connectors_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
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
