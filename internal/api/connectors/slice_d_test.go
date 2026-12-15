package connectors_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/api/secrets"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/fakes/entra"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
	"github.com/heracraft/repose/internal/fakes/googlests"
	"github.com/heracraft/repose/internal/fakes/kv"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Slice D's connectors (GitHub, Cloudflare, Azure, GCP) against fakes.

// rewrite sends every request for a host in to to that fake's address, so
// the api's provider client reaches fakes for api.githubcopilot.com and
// mcp.cloudflare.com without changing the definitions' URLs.
type rewrite struct {
	to   map[string]string
	base http.RoundTripper
}

func (rw rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	if s := rw.to[r.URL.Host]; s != "" {
		u, _ := url.Parse(s)
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
	}
	return rw.base.RoundTrip(r)
}

// cloudflareMCP is a fake of Cloudflare's MCP server: initialize and
// tools/list for a token the fake proxy minted, 401 otherwise.
func cloudflareMCP(t *testing.T, seen *[]string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		*seen = append(*seen, m.Method)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer minted-") {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch m.Method {
		case "initialize":
			_, _ = w.Write([]byte(`event: message` + "\n" + `data: {"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2025-06-18","serverInfo":{"name":"cloudflare-api","version":"fake"},"capabilities":{"tools":{}}}}` + "\n\n"))
		case "tools/list":
			_, _ = w.Write([]byte(`data: {"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"tools":[{"name":"search","inputSchema":{"type":"object"}},{"name":"execute","inputSchema":{"type":"object"}}]}}` + "\n\n"))
		default:
			w.WriteHeader(202)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

type dEnv struct {
	*env
	gh     *fakegh.Fake
	key    *rsa.PrivateKey
	entra  *entra.Fake
	gsts   *googlests.Fake
	cfSeen []string
}

func newDEnv(t *testing.T) *dEnv {
	e := &dEnv{env: newEnv(t)}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	e.key = k
	e.gh = fakegh.New(&k.PublicKey, "Iv1.fakeclient")
	e.gh.SetNow(e.now)
	t.Cleanup(e.gh.Close)
	e.entra = entra.New(nil)
	t.Cleanup(e.entra.Close)
	e.gsts = googlests.New(nil)
	t.Cleanup(e.gsts.Close)
	cf := cloudflareMCP(t, &e.cfSeen)
	e.svc.Secrets = secrets.New(e.pool, kv.New())
	e.gh.SetClient("Iv1.fakeclient", "client-SECRET")
	e.svc.GitHub = &github.App{ID: "Iv1.fakeclient", Slug: "repose-test", ClientID: "Iv1.fakeclient", ClientSecret: "client-SECRET", Key: k,
		API: e.gh.URL(), Web: e.gh.URL(), Now: e.now}
	e.svc.Entra = &connectors.HTTPEntra{Authority: e.entra.URL()}
	e.svc.GoogleSTS = &connectors.HTTPGoogleSTS{Endpoint: e.gsts.URL()}
	e.svc.Provider = &http.Client{Timeout: 5 * time.Second, Transport: rewrite{to: map[string]string{
		"api.githubcopilot.com": e.gh.URL(), "mcp.cloudflare.com": cf.URL}, base: http.DefaultTransport}}
	return e
}

func (e *dEnv) delivery(name string) *hostdv1.ConnectorDelivery {
	e.t.Helper()
	ds, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, d := range ds {
		if d.Name == name {
			return d
		}
	}
	e.t.Fatalf("no delivery %s", name)
	return nil
}

func sortedCopy(xs []string) []string {
	out := append([]string(nil), xs...)
	sort.Strings(out)
	return out
}

func file(d *hostdv1.ConnectorDelivery, name string) string {
	for _, f := range d.Files {
		if f.Name == name {
			return string(f.Value)
		}
	}
	return ""
}

func envOf(d *hostdv1.ConnectorDelivery) map[string]string {
	m := map[string]string{}
	for _, x := range d.Env {
		m[x.Name] = x.Value
	}
	return m
}

var ghAllPerms = map[string]string{"contents": "write", "metadata": "read", "issues": "write", "pull_requests": "write", "actions": "read", "workflows": "write", "members": "read"}

// GitHub: install (the code proves the installer owns the installation),
// mint at grant start and 10 minutes before each hour, the token and the
// repositories on the machine and no GH_TOKEN, every token revoked at the
// grant's end; a typed installation id is refused.
func TestGitHubInstallMintRemintRevoke(t *testing.T) {
	e := newDEnv(t)
	e.gh.AddInstallation(fakegh.Installation{ID: 4242, Account: "acme", Org: true, Admins: []string{"owner"}, Repositories: []string{"acme/web", "acme/api"},
		Permissions: ghAllPerms, Users: []string{"owner"}})
	e.gh.AddInstallation(fakegh.Installation{ID: 999, Account: "victim", Repositories: []string{"victim/secret"},
		Permissions: map[string]string{"contents": "write", "metadata": "read"}, Users: []string{"victim"}})

	// A typed installation id never connects: only the install flow does.
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "github", Inputs: map[string]string{"installation_id": "999"}}); code(err) != "invalid" {
		t.Fatalf("typed install: %v", err)
	}
	// Someone else's installation id with my code: refused.
	e.gh.AddCode("code-1", "owner")
	if _, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "999", Code: "code-1"}); code(err) != "forbidden" {
		t.Fatalf("spoofed installation: %v", err)
	}
	e.gh.AddCode("code-2", "owner")
	v, err := e.svc.GitHubSetup(e.ctx, e.user, connectors.GitHubSetupInput{InstallationID: "4242", Code: "code-2"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "github" || v.Inputs["account"] != "acme" || v.Status != "ok" || len(v.Tools) != 2 {
		t.Fatalf("view %+v", v)
	}
	if e.gh.UserTokensRevoked != 1 {
		t.Fatalf("user tokens revoked %d, want 1 (the refused code's)", e.gh.UserTokensRevoked)
	}
	// The check made no child: the MCP cache came from the user token.
	if len(e.gh.Mints()) != 0 || len(e.gh.Revoked()) != 0 {
		t.Fatalf("check mints %d revoked %d", len(e.gh.Mints()), len(e.gh.Revoked()))
	}
	t.Logf("check: MCP calls %v", e.gh.MCPCalls())
	// Changing the installation through PATCH is refused.
	if _, err := e.svc.Patch(e.ctx, e.user, "github", connectors.PatchInput{Inputs: map[string]string{"installation_id": "999"}}); code(err) != "invalid" {
		t.Fatalf("patch installation: %v", err)
	}

	d := e.delivery("github")
	if d.Transport != "direct" || d.DirectOrigin != "https://api.githubcopilot.com" || d.DirectHeader != "Authorization" || d.DirectFormat != "Bearer %s" || d.Grant != "none" {
		t.Fatalf("delivery before a grant %+v", d)
	}

	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Scope: "editor", DurationS: 12 * 3600, Via: cn.ViaDashboard})
	if err != nil || gv.State != "live" {
		t.Fatalf("issue %+v %v", gv, err)
	}
	mints := e.gh.Mints()
	first := mints[len(mints)-1]
	if first.User != "owner" {
		t.Fatalf("the child acts as %q, not the user", first.User)
	}
	if first.Permissions["contents"] != "write" || first.Permissions["pull_requests"] != "write" || first.Permissions["workflows"] != "write" {
		t.Fatalf("editor permissions %v", first.Permissions)
	}
	d = e.delivery("github")
	if d.Grant != "live" || file(d, "token") != first.Token || file(d, "repositories") != "acme/api\nacme/web\n" {
		t.Fatalf("delivery %+v token %q repos %q", d, file(d, "token"), file(d, "repositories"))
	}
	for _, x := range d.Env {
		if x.Name == "GH_TOKEN" || x.Name == "GITHUB_TOKEN" || strings.Contains(x.Value, first.Token) {
			t.Fatalf("env carries a token: %v", d.Env)
		}
	}
	// Re-push makes no mint.
	for i := 0; i < 10; i++ {
		_ = e.delivery("github")
	}
	if n := len(e.gh.Mints()); n != 1 {
		t.Fatalf("pushes minted: %d", n)
	}
	// The child lives as long as the user token (8 hours). 11 minutes
	// before then: not due. 9: the user token is refreshed and the child
	// made again from the new one.
	e.advance(8*time.Hour - 11*time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.gh.Mints()); n != 1 {
		t.Fatalf("minted early: %d", n)
	}
	e.advance(2 * time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n, r := len(e.gh.Mints()), e.gh.Refreshes(); n != 2 || r != 1 {
		t.Fatalf("not minted again before the end: %d mints, %d refreshes", n, r)
	}
	second := e.gh.Mints()[1]
	if got := file(e.delivery("github"), "token"); got != second.Token {
		t.Fatalf("push after remint carries %q", got)
	}
	rows := e.rows("select name || ' ' || handle || ' ' || (ciphertext is not null)::text from connector_children order by created_at")
	t.Logf("connector_children after two mints:\n%s", strings.Join(rows, "\n"))
	if len(rows) != 2 || !strings.HasPrefix(rows[0], cn.MintName(gv.ConnectorID, gv.ID, 1)+" ") || !strings.HasPrefix(rows[1], cn.MintName(gv.ConnectorID, gv.ID, 2)+" ") {
		t.Fatalf("children %v", rows)
	}

	if err := e.svc.EndForProject(e.ctx, e.proj, cn.EndStopped); err != nil {
		t.Fatal(err)
	}
	rev := e.gh.Revoked()
	if got := strings.Join(sortedCopy(rev), ","); got != strings.Join(sortedCopy([]string{first.Token, second.Token}), ",") {
		t.Fatalf("revoked %v, want %s and %s", rev, first.Token, second.Token)
	}
	if n := e.count("select count(*) from connector_children where ciphertext is not null or revoked_at is null"); n != 0 {
		t.Fatalf("%d children keep a value or are unrevoked", n)
	}
	dump := e.dumpTables()
	for _, tok := range []string{first.Token, second.Token, "client-SECRET"} {
		if strings.Contains(dump, tok) || strings.Contains(e.svcLogs.b.String(), tok) {
			t.Fatalf("%s in rows or logs", tok)
		}
	}
	t.Logf("fake GitHub: mints %d, revoked %v", len(e.gh.Mints()), rev)

	// The App uninstalled: the next grant's mint breaks the connector.
	e.gh.RemoveInstallation(4242)
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "github", ProjectID: e.proj, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.svc.Get(e.ctx, e.user, "github"); v.Status != "broken" {
		t.Fatalf("after uninstall: %s", v.Status)
	}
}

// Cloudflare: the parent sealed with api.cloudflare.com and the account
// id, checked through the proxy; the child minted on the proxy for the
// grant's whole life and kept there, sealed (DECISIONS I-1886): the
// machine gets the sealed child, the relay address and the placeholder,
// never a Cloudflare token; revoked at the end.
func TestCloudflareMintOnProxyRevoke(t *testing.T) {
	e := newDEnv(t)
	acct := "0123456789abcdef0123456789abcdef"
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "cloudflare", Inputs: map[string]string{"account_id": "not-an-id"}, Token: "cf-parent"}); code(err) != "invalid" {
		t.Fatalf("bad account id: %v", err)
	}
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "cloudflare", Inputs: map[string]string{"account_id": strings.ToUpper(acct)}, Token: "cf-parent-SECRET"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Inputs["account_id"] != acct || len(v.Tools) != 2 || v.UpstreamMCP != cn.CloudflareMCPURL {
		t.Fatalf("view %+v", v)
	}
	var sealed []byte
	_ = e.pool.QueryRow(e.ctx, "select sealed from connectors where name = 'cloudflare'").Scan(&sealed)
	p, err := e.proxy.OpenParent(sealed)
	if err != nil || p.Upstream != cn.CloudflareAPI || p.Mint["account_id"] != acct || p.Inject.Token != "cf-parent-SECRET" {
		t.Fatalf("parent %+v %v", p, err)
	}
	checkMints := e.proxy.Mints()
	if len(checkMints) != 1 || !checkMints[0].Plaintext || checkMints[0].SecondsToLive != 300 || !strings.HasPrefix(checkMints[0].Name, cn.MintPrefixFor(v.ID)+"check-") {
		t.Fatalf("check mint %+v", checkMints)
	}
	if rv := e.proxy.Revoked(); len(rv) != 1 || rv[0] != checkMints[0].Handle {
		t.Fatalf("check child not revoked: %v", rv)
	}
	t.Logf("check: cloudflare MCP saw %v", e.cfSeen)

	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "cloudflare", ProjectID: e.proj, Scope: "editor", DurationS: 6 * 3600, Via: cn.ViaDashboard})
	if err != nil || gv.State != "live" {
		t.Fatalf("issue %+v %v", gv, err)
	}
	m := e.proxy.Mints()[1]
	if m.Kind != "cloudflare" || m.Scope != "editor" || m.SecondsToLive != 6*3600 || m.Plaintext || m.Name != cn.MintName(gv.ConnectorID, gv.ID, 1) {
		t.Fatalf("grant mint %+v", m)
	}
	d := e.delivery("cloudflare")
	ev := envOf(d)
	if d.Grant != "live" || d.Transport != string(cn.TransportRelay) || len(d.Files) != 0 || d.DirectOrigin != "" || len(d.Sealed) == 0 ||
		ev["CLOUDFLARE_API_TOKEN"] != cn.Placeholder || ev["CLOUDFLARE_API_BASE_URL"] != "http://127.0.0.1:9228/cloudflare/client/v4" || ev["CLOUDFLARE_ACCOUNT_ID"] != acct {
		t.Fatalf("delivery %+v env %v", d, ev)
	}
	if c, err := e.proxy.OpenChild(d.Sealed); err != nil || c.Upstream != cn.CloudflareAPI || c.Inject.Token != m.Token {
		t.Fatalf("sealed child: upstream %q, holds the minted token %v, %v", c.Upstream, c.Inject.Token == m.Token, err)
	}
	if strings.Contains(d.String(), m.Token) {
		t.Fatal("the minted token is in the delivery")
	}
	// Re-pushes and ticks within the grant mint nothing more: the child
	// lives as long as the grant.
	for i := 0; i < 5; i++ {
		_ = e.delivery("cloudflare")
		e.advance(time.Hour)
		if err := e.svc.Tick(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.proxy.Mints()); n != 2 {
		t.Fatalf("mints %d", n)
	}
	if err := e.svc.Revoke(e.ctx, e.user, e.proj, mustUUID(t, gv.ID)); err != nil {
		t.Fatal(err)
	}
	rv := e.proxy.Revoked()
	if rv[len(rv)-1] != m.Handle {
		t.Fatalf("revoked %v, want %s last", rv, m.Handle)
	}
	if n := e.count("select count(*) from connector_children where ciphertext is not null"); n != 0 {
		t.Fatalf("%d stored values after the end", n)
	}
	if d := e.delivery("cloudflare"); d.Grant != "none" || len(d.Files) != 0 || len(d.Env) != 0 || len(d.Sealed) != 0 {
		t.Fatalf("after revoke %+v", d)
	}
	dump := e.dumpTables()
	if strings.Contains(dump, m.Token) || strings.Contains(dump, "cf-parent-SECRET") || strings.Contains(e.svcLogs.b.String(), m.Token) {
		t.Fatal("token in rows or logs")
	}
	t.Logf("fake proxy mints: %+v; revoked %v", e.proxy.Mints(), rv)
}

// Azure: one federated credential per scope in the setup; in a fake Entra
// holding exactly those, a viewer token is refused by the editor's
// identity (AADSTS700213) and accepted by its own; the connect check
// fails until the credentials exist; the machine gets the token file and
// the env WorkloadIdentityCredential reads.
func TestAzureCredentialPerScopeFakeEntra(t *testing.T) {
	e := newDEnv(t)
	e.exec("insert into base_versions (version, nix_rev, released_at) values ('2026.12.15', 'a', $1)", e.now().Add(-time.Hour))
	e.exec("update projects set base_version = '2026.12.15' where id = $1", e.proj)
	defer connectors.SetAzureRelayMinBase("2026.12.15")()
	viewer, editor := "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "azure", Inputs: map[string]string{
		"tenant_id": "AAAAAAAA-0000-0000-0000-000000000000", "viewer_client_id": viewer, "editor_client_id": editor}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "broken" || v.StatusReason != connectors.ReasonSetup || v.Inputs["tenant_id"] != "aaaaaaaa-0000-0000-0000-000000000000" || v.Inputs["audience"] != cn.AzureAudience {
		t.Fatalf("before the credentials exist: %+v", v)
	}
	st, err := e.svc.SetupFor(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Scopes) != 2 || st.Scopes[0].Sub == st.Scopes[1].Sub || st.CommandsTitle != "Azure CLI" {
		t.Fatalf("setup %+v", st)
	}
	for _, sc := range st.Scopes {
		var c entra.Credential
		if err := json.Unmarshal([]byte(sc.Credential), &c); err != nil {
			t.Fatal(err)
		}
		if c.Subject != sc.Sub || c.Issuer != st.Issuer || len(c.Audiences) != 1 || c.Audiences[0] != cn.AzureAudience {
			t.Fatalf("credential %+v", c)
		}
		if !strings.Contains(st.Commands, "az ad app federated-credential create --id "+sc.ClientID) {
			t.Fatalf("commands lack %s:\n%s", sc.ClientID, st.Commands)
		}
		if err := e.entra.AddCredential(sc.ClientID, c); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("setup commands:\n%s", st.Commands)
	if v, err := e.svc.Check(e.ctx, e.user, "azure"); err != nil || v.Status != "ok" {
		t.Fatalf("check with the credentials: %+v %v", v, err)
	}
	// The viewer's token against the editor's identity, and its own.
	cross := &connectors.HTTPEntra{Authority: e.entra.URL()}
	tok := e.issuerToken(cn.FederationSub(v.ID, "viewer"), cn.AzureAudience)
	_, err = cross.Exchange(e.ctx, v.Inputs["tenant_id"], editor, tok)
	var ee *connectors.EntraError
	if !errorsAsEntra(err, &ee) || ee.AADSTS != "AADSTS700213" {
		t.Fatalf("viewer token at the editor identity: %v", err)
	}
	if _, err := cross.Exchange(e.ctx, v.Inputs["tenant_id"], viewer, tok); err != nil {
		t.Fatalf("viewer token at its own identity: %v", err)
	}
	t.Logf("fake Entra calls: %+v", e.entra.Calls())

	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "azure", ProjectID: e.proj, Scope: "editor", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	d := e.delivery("azure")
	ev := envOf(d)
	if d.Grant != "live" || len(d.Sealed) == 0 || len(d.Files) != 0 ||
		ev["AZURE_CLIENT_ID"] != editor || ev["AZURE_TENANT_ID"] != v.Inputs["tenant_id"] ||
		ev["IDENTITY_ENDPOINT"] != "http://127.0.0.1:9228/azure/msi/token" ||
		ev["IDENTITY_HEADER"] != cn.Placeholder {
		t.Fatalf("delivery %+v env %v", d, ev)
	}
	if _, hasTok := ev["AZURE_FEDERATED_TOKEN_FILE"]; hasTok {
		t.Fatalf("azure delivery must not expose federation token file: %v", ev)
	}
	c, err := e.proxy.OpenChild(d.Sealed)
	if err != nil || c.Upstream != cn.AzureARMOrigin || c.Azure == nil || !strings.HasPrefix(c.Azure.Token, "eyFAKE-") || c.Azure.Scope != "" {
		t.Fatalf("sealed azure child: %+v (%v)", c, err)
	}
	if strings.Contains(d.String(), c.Azure.Token) {
		t.Fatal("entra access token leaked into delivery")
	}
}

func (e *dEnv) rows(q string, args ...any) []string {
	e.t.Helper()
	rs, err := e.pool.Query(e.ctx, q, args...)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var s string
		if err := rs.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (e *dEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// issuerToken signs a federation token with the service's issuer.
func (e *dEnv) issuerToken(sub, aud string) string {
	e.t.Helper()
	tok, _, err := e.svc.Issuer.Token(e.ctx, oidc.Claims{Sub: sub, Aud: aud})
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func mustUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	u, err := uuid.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func errorsAsEntra(err error, target **connectors.EntraError) bool {
	e, ok := err.(*connectors.EntraError)
	if ok {
		*target = e
	}
	return ok
}

// GCP: the provider's name in any spelling becomes the token's audience;
// the setup names one principal:// per scope; the machine gets the token,
// an external_account file pointing at it, and the env names; Google's
// STS (fake) accepts the token for the provider.
func TestGCPExternalAccountAndPrincipals(t *testing.T) {
	e := newDEnv(t)
	prov := "projects/123456789012/locations/global/workloadIdentityPools/repose-pool/providers/repose-oidc"
	e.gsts.AddProvider("//iam.googleapis.com/"+prov, googlests.Provider{Issuer: e.issuer.URL})
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "gcp", Inputs: map[string]string{"audience": "projects/x/pools"}}); code(err) != "invalid" {
		t.Fatalf("bad provider: %v", err)
	}
	v, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "gcp", Inputs: map[string]string{"audience": "//iam.googleapis.com/" + prov,
		"editor_service_account": "deployer@my-proj.iam.gserviceaccount.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "ok" || v.Inputs["audience"] != "https://iam.googleapis.com/"+prov {
		t.Fatalf("view %+v", v)
	}
	if c := e.gsts.Calls(); len(c) != 1 || !c[0].OK || c[0].Subject != cn.FederationSub(v.ID, "viewer") {
		t.Fatalf("sts calls %+v", c)
	}
	st, err := e.svc.SetupFor(e.ctx, e.user, "gcp")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"viewer": "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/repose-pool/subject/" + cn.FederationSub(v.ID, "viewer"),
		"editor": "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/repose-pool/subject/" + cn.FederationSub(v.ID, "editor"),
	}
	for _, sc := range st.Scopes {
		if sc.Principal != want[sc.Name] || !strings.Contains(st.Commands, sc.Principal) {
			t.Fatalf("scope %s principal %q", sc.Name, sc.Principal)
		}
	}
	if !strings.Contains(st.Commands, `--attribute-condition="assertion.sub.startsWith('repose:connector:`+v.ID+`:')"`) {
		t.Fatalf("no attribute condition:\n%s", st.Commands)
	}
	t.Logf("setup commands:\n%s", st.Commands)

	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "gcp", ProjectID: e.proj, Scope: "editor", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	d := e.delivery("gcp")
	ev := envOf(d)
	creds := file(d, cn.GCPCredentialsFile)
	var ea map[string]any
	if err := json.Unmarshal([]byte(creds), &ea); err != nil {
		t.Fatalf("credentials %q: %v", creds, err)
	}
	src, _ := ea["credential_source"].(map[string]any)
	if d.Grant != "live" || ea["type"] != "external_account" || ea["audience"] != "//iam.googleapis.com/"+prov || src["file"] != "/run/repose/connectors/gcp/token" ||
		ea["service_account_impersonation_url"] != "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/deployer@my-proj.iam.gserviceaccount.com:generateAccessToken" ||
		ev["GOOGLE_APPLICATION_CREDENTIALS"] != "/run/repose/connectors/gcp/credentials.json" || ev["CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE"] != "/run/repose/connectors/gcp/credentials.json" {
		t.Fatalf("delivery %+v env %v creds %s", d, ev, creds)
	}
	t.Logf("credentials.json:\n%s", creds)
	if err := (&connectors.HTTPGoogleSTS{Endpoint: e.gsts.URL()}).Exchange(e.ctx, "//iam.googleapis.com/"+prov, file(d, "token")); err != nil {
		t.Fatalf("pushed token at Google STS: %v", err)
	}
	if def := cn.Lookup(cn.KindGCP); def.HasMCP() {
		t.Fatal("gcp renders an MCP entry before a Google MCP server is measured")
	}
}
