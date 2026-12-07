package connectors_test

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
)

// ENG-388, I-1948: an ask for a repository the connector does not reach
// is refused when the agent asks, naming the repository, so
// the owner is never asked for a grant that cannot be issued. A grant
// issued from the dashboard for one says the same.
func TestGitHubAskForAnUnreachedRepositorySaysWhy(t *testing.T) {
	e := newDEnv(t)
	e.connectGitHub(77, "acme", []string{"acme/infrastructure", "acme/payroll"}, map[string]map[string]string{"owner": {"acme/payroll": "pull"}})

	cases := []struct{ scope, want string }{
		{"repo:edit:acme/infra", "acme/infra"},
		{"repo:read:acmee/infrastructure", "acmee"},
		{"repo:edit:acme/payroll", "repo:read:acme/payroll"},
	}
	for _, c := range cases {
		ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-acme", c.scope, 0)
		if err != nil || !ask.Unknown || !strings.Contains(ask.Refused, c.want) {
			t.Fatalf("ask %s: %+v (%v), want refused with %q", c.scope, ask, err, c.want)
		}
		_, err = e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gh-acme", ProjectID: e.proj, Scope: c.scope, DurationS: 3600, Via: cn.ViaDashboard})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("grant %s: %v, want %q", c.scope, err, c.want)
		}
	}
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "gh-acme", "repo:edit:acme/infrastructure", 0); err != nil || ask.Unknown || ask.Refused != "" {
		t.Fatalf("an ask for a reached repository: %+v (%v)", ask, err)
	}
}
