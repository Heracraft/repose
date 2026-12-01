package connectors_test

import (
	"net/http"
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
// run2.log), adapted: an organisation installation now needs the App's
// Organization "Members: read".

var orgPermsNoMembers = map[string]string{"contents": "write", "metadata": "read", "issues": "write", "pull_requests": "write", "actions": "read", "workflows": "write"}

// P1-A: without Members: read, an organisation cannot connect, and the
// owner reads why in plain words; with it, the owner connects.
func TestCritic2OrgNeedsMembersRead(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 80, Account: "acme", Org: true, Admins: []string{"boss"}, Repositories: []string{"acme/web"}, Permissions: orgPermsNoMembers, Users: []string{"boss"}})
	e.gh.AddCode("c1", "boss")
	_, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "80", Code: "c1"})
	var ce *connectors.Error
	if !errorsAs(err, &ce) || ce.Status != http.StatusBadRequest || ce.Message != "Repose's GitHub app may not read acme's members yet. An owner approves its new permissions in the organisation's settings on GitHub, under GitHub Apps; then connect again." {
		t.Fatalf("without Members: read: %v", err)
	}
	e.gh.AddInstallation(fakegh.Installation{ID: 80, Account: "acme", Org: true, Admins: []string{"boss"}, Repositories: []string{"acme/web"}, Permissions: ghAllPerms, Users: []string{"boss"}})
	e.gh.AddCode("c2", "boss")
	v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "80", Code: "c2"})
	if err != nil || v.Inputs["owner"] != "boss" || v.Inputs["org"] != "true" {
		t.Fatalf("with Members: read: %+v %v", v, err)
	}
}

// R1, kept: an organisation member with read on one repository on a
// second repose account cannot connect.
func TestCritic2OrgReadMemberRefused(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 77, Account: "acme", Org: true, Admins: []string{"acme-admin"}, Repositories: []string{"acme/payroll", "acme/web"},
		Permissions: ghAllPerms, Users: []string{"acme-admin", "intern"}, Access: map[string]map[string]string{"intern": {"acme/web": "pull"}}})
	other, _ := e.secondAccount("intern")
	e.gh.AddCode("c-intern", "intern")
	if _, err := e.svc.GitHubSetup(e.ctx, other, connectors.GitHubSetupInput{InstallationID: "77", Code: "c-intern"}); code(err) != "forbidden" {
		t.Fatalf("org read member: %v", err)
	}
}

// N1 (P1-B): an owner who left the organisation mints nothing more: the
// next mint asks GitHub, breaks the connector owner_left, and stops.
// Another owner then takes the installation over.
func TestCritic2DepartedOwnerStopsMinting(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 78, Account: "acme", Org: true, Admins: []string{"acme-admin", "cto"}, Repositories: []string{"acme/payroll"},
		Permissions: ghAllPerms, Users: []string{"acme-admin", "cto"}})
	e.gh.AddCode("c", "acme-admin")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "78", Code: "c"}); err != nil {
		t.Fatal(err)
	}
	// The organisation removes them.
	e.gh.AddInstallation(fakegh.Installation{ID: 78, Account: "acme", Org: true, Admins: []string{"cto"}, Repositories: []string{"acme/payroll"},
		Permissions: ghAllPerms, Users: []string{"cto"}})
	before := len(e.gh.Mints())
	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "editor", Via: cn.ViaDashboard})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range e.gh.Mints()[before:] {
		if m.Permissions["contents"] != "" {
			t.Fatalf("a removed owner's account was minted %v", m.Permissions)
		}
	}
	v, _ := e.svc.Get(e.ctx, e.user, "github")
	if gv.State == "live" || v.Status != "broken" || v.StatusReason != connectors.ReasonOwnerLeft {
		t.Fatalf("grant %s, connector %s/%s", gv.State, v.Status, v.StatusReason)
	}
	if d := e.delivery("github"); d.Grant == "live" || file(d, "token") != "" {
		t.Fatalf("machine still has a token: %+v", d)
	}
	// The organisation's other owner takes it over on their account; the
	// old connector goes.
	other, _ := e.secondAccount("cto")
	e.gh.AddCode("c-cto", "cto")
	nv, err := e.svc.GitHubSetup(e.ctx, other, connectors.GitHubSetupInput{InstallationID: "78", Code: "c-cto"})
	if err != nil || nv.Inputs["owner"] != "cto" {
		t.Fatalf("takeover: %+v %v", nv, err)
	}
	if _, err := e.svc.Get(e.ctx, e.user, "github"); code(err) != "not_found" {
		t.Fatalf("the departed owner's connector stays: %v", err)
	}
	t.Logf("mints after removal: %d, none with contents; takeover by cto ok", len(e.gh.Mints())-before)
}

// N2 (P2-A): ten reports from one machine within a second make at most
// one check and one re-mint; the window then lets the next one through.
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
	for i := 0; i < 10; i++ {
		e.svc.GuestAuthFailed(e.ctx, e.proj, uuid.MustParse(v.ID))
	}
	if n := len(e.gh.Mints()) - before; n != 2 {
		t.Fatalf("10 reports made %d GitHub mints, want 2 (one check, one re-mint)", n)
	}
	// A minute on, a report checks again but the grant was just minted.
	e.advance(2 * time.Minute)
	before = len(e.gh.Mints())
	e.svc.GuestAuthFailed(e.ctx, e.proj, uuid.MustParse(v.ID))
	if n := len(e.gh.Mints()) - before; n != 1 {
		t.Fatalf("a report inside the re-mint window made %d mints, want the check's 1", n)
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
