package connectors_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
	"github.com/heracraft/repose/internal/fakes/googlests"
)

// Regression tests from critic cr-cn-more round 2's probes
// (/mnt/nixstore/sharing/cr-cn-more/probes/probe2_cr_cn_more_test.go,
// run2.log), adapted to user tokens (DECISIONS I-1874): the owner-only
// rule and Members: read are gone.

// An organisation's member connects its installation on their own
// account, as themselves (DECISIONS I-1874): the owner who installed it
// and a member with read on one repository both connect, and each one's
// tokens reach only what that member reaches.
func TestOrgMembersConnectAsThemselves(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 80, Account: "acme", Org: true, Admins: []string{"boss"}, Repositories: []string{"acme/payroll", "acme/web"},
		Permissions: ghAllPerms, Users: []string{"boss", "intern"}, Access: map[string]map[string]string{"intern": {"acme/web": "pull"}}})
	e.gh.AddCode("c1", "boss")
	if v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "80", Code: "c1"}); err != nil || v.Inputs["owner"] != "boss" {
		t.Fatalf("owner: %+v %v", v, err)
	}
	other, proj := e.secondAccount("intern")
	e.gh.AddCode("c2", "intern")
	if v, err := e.svc.GitHubSetup(e.ctx, other, connectors.GitHubSetupInput{InstallationID: "80", Code: "c2"}); err != nil || v.Inputs["owner"] != "intern" {
		t.Fatalf("member: %+v %v", v, err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: other, Name: "github", ProjectID: proj, Scope: "editor", Via: cn.ViaDashboard}); code(err) != "invalid" {
		t.Fatalf("an editor grant for a member who pushes nowhere: %v", err)
	}
	before := len(e.gh.Mints())
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: other, Name: "github", ProjectID: proj, Scope: "viewer", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	ms := e.gh.Mints()[before:]
	if len(ms) != 1 || ms[0].User != "intern" || strings.Join(ms[0].Repositories, ",") != "acme/web" {
		t.Fatalf("the member's token: %+v", ms)
	}
}

// Someone who cannot see the installation on GitHub cannot connect it.
func TestOutsiderCannotConnectInstallation(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 77, Account: "acme", Org: true, Admins: []string{"acme-admin"}, Repositories: []string{"acme/web"},
		Permissions: ghAllPerms, Users: []string{"acme-admin"}})
	e.gh.AddCode("c-stranger", "stranger")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "77", Code: "c-stranger"}); code(err) != "forbidden" {
		t.Fatalf("outsider: %v", err)
	}
}

// A user who revokes the App on GitHub stops every mint: the next refresh
// is refused, the connector breaks signin_needed, the machine keeps no
// token, and connecting again fixes it.
func TestRevokedAuthorizationNeedsSignIn(t *testing.T) {
	e := newDEnv(t)
	e.exec("update projects set remote_url = 'github.com/owner/web' where id = $1", e.proj)
	e.gh.AddInstallation(fakegh.Installation{ID: 78, Account: "owner", Repositories: []string{"owner/web"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddCode("c", "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "78", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	// A day's grant, live when the user token's refresh is due (a token is
	// refreshed only for a live grant).
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "editor", DurationS: 24 * 3600, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	e.gh.RevokeAuthorization("owner")
	e.advance(8 * time.Hour)
	_ = e.svc.Tick(e.ctx)
	v, _ := e.svc.Get(e.ctx, e.user, "github")
	if v.Status != "broken" || v.StatusReason != connectors.ReasonSignInNeeded {
		t.Fatalf("connector %s/%s", v.Status, v.StatusReason)
	}
	if d := e.delivery("github"); file(d, "token") != "" {
		t.Fatalf("machine still has a token: %+v", d)
	}
	e.gh.AddCode("c2", "owner")
	if v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "78", Code: "c2"}); err != nil || v.Status != "ok" {
		t.Fatalf("connect again: %+v %v", v, err)
	}
}

// N2 (P2-A): ten reports from one machine within a second make at most
// one re-mint; the check itself mints nothing (it uses the user token).
func TestCritic2GuestReportsRemintBounded(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 79, Account: "owner", Repositories: []string{"owner/web"}, Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddCode("c", "owner")
	v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "79", Code: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "editor", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	e.advance(11 * time.Minute)
	before := len(e.gh.Mints())
	// The child is dead at GitHub: a refusal of a live one mints nothing
	// (DECISIONS I-1982).
	if err := e.svc.GitHub.Revoke(e.ctx, e.gh.Mints()[before-1].Token); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		e.svc.GuestAuthFailed(e.ctx, e.proj, uuid.MustParse(v.ID))
	}
	if n := len(e.gh.Mints()) - before; n != 1 {
		t.Fatalf("10 reports made %d GitHub mints, want 1 re-mint", n)
	}
	// A minute on, a report checks again but the grant was just minted.
	e.advance(2 * time.Minute)
	before = len(e.gh.Mints())
	e.svc.GuestAuthFailed(e.ctx, e.proj, uuid.MustParse(v.ID))
	if n := len(e.gh.Mints()) - before; n != 0 {
		t.Fatalf("a report inside the re-mint window made %d mints, want 0", n)
	}
}

// P3-a: an editor grant for an owner who can push to nothing is refused
// in plain words, not left pending.
func TestCritic2EditorWithNothingToPush(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 81, Account: "acme", Org: true, Admins: []string{"boss"}, Repositories: []string{"acme/web"},
		Permissions: ghAllPerms, Users: []string{"boss"}, Access: map[string]map[string]string{"boss": {"acme/web": "pull"}}})
	e.gh.AddCode("c", "boss")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "81", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "editor", Via: cn.ViaDashboard})
	var ce *connectors.Error
	if !errorsAs(err, &ce) || ce.Message != "You can push to none of this installation's repositories, so an editor grant would reach nothing. Grant viewer, or change repositories on GitHub." {
		t.Fatalf("editor with nothing to push: %v", err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "viewer", Via: cn.ViaDashboard}); err != nil {
		t.Fatalf("viewer: %v", err)
	}
}

// P3-b: only a plain "not here" from the MCP path sets mcp_off; a
// provider that did not answer in time leaves the connector as it was.
func TestCritic2CoolifyMCPTransientKeepsEntry(t *testing.T) {
	e := newDEnv(t)
	e.connectCoolify("coolify")
	e.proxy.MCPStatus = 502
	e.proxy.SetMCPOff(true)
	v, err := e.svc.Check(e.ctx, e.user, "coolify")
	if err != nil || v.MCPOff || v.Status != "ok" {
		t.Fatalf("a 502 at /mcp: %+v %v", v, err)
	}
	e.proxy.MCPStatus = 404
	if v, err := e.svc.Check(e.ctx, e.user, "coolify"); err != nil || !v.MCPOff {
		t.Fatalf("a 404 at /mcp: %+v %v", v, err)
	}
	e.proxy.MCPStatus = 502
	if v, err := e.svc.Check(e.ctx, e.user, "coolify"); err != nil || !v.MCPOff {
		t.Fatalf("a 502 after a 404 changed mcp_off: %+v %v", v, err)
	}
}

// P3-c: a second GCP connector on the first one's provider is refused.
func TestCritic2GCPProviderPerConnector(t *testing.T) {
	e := newDEnv(t)
	prov := "projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose"
	e.gsts.AddProvider("//iam.googleapis.com/"+prov, googlests.Provider{Issuer: e.issuer.URL})
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "gcp", Inputs: map[string]string{"audience": prov}}); err != nil {
		t.Fatal(err)
	}
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "gcp", Name: "gcp-2", Inputs: map[string]string{"audience": prov}})
	if err != nil || v.Status != "broken" {
		t.Fatalf("second connector on one provider: %+v %v", v, err)
	}
	if _, err := e.svc.Check(e.ctx, e.user, "gcp-2"); err == nil || err.Error() != "Another connector uses that provider. Each Google Cloud connector needs a provider of its own in the pool." {
		t.Fatalf("check: %v", err)
	}
}
