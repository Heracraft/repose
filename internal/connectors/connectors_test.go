package connectors_test

import (
	"crypto/rand"
	"encoding/json"
	"net"
	"sort"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/box"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/mcpreg"
)

func TestNameRule(t *testing.T) {
	for _, n := range []string{"coolify", "github-work", "aws", "g1"} {
		if !connectors.ValidName(n) {
			t.Errorf("%q refused", n)
		}
	}
	for _, n := range []string{"", "a", "Coolify", "1aws", "aws_x", "a-very-long-name-that-goes-past-32", "with space"} {
		if connectors.ValidName(n) {
			t.Errorf("%q accepted", n)
		}
	}
	for _, n := range []string{"sync", "run", "status", "hold", "help", "relay", "playwright", "chrome-devtools", "repose-agents"} {
		if !connectors.Reserved(n) {
			t.Errorf("%q not reserved", n)
		}
	}
	if connectors.Reserved("coolify") {
		t.Error("coolify reserved")
	}
}

// The copy of mcpreg.Reserved kept in connectors must equal it.
func TestReservedMirrorsMCPReg(t *testing.T) {
	var a, b []string
	a = connectors.MCPRegReserved()
	for k := range mcpreg.Reserved {
		b = append(b, k)
	}
	sort.Strings(a)
	sort.Strings(b)
	if strings.Join(a, ",") != strings.Join(b, ",") {
		t.Fatalf("connectors %v, mcpreg %v", a, b)
	}
}

func TestSuggestName(t *testing.T) {
	if got := connectors.SuggestName(connectors.KindGitHub, nil); got != "github" {
		t.Fatal(got)
	}
	if got := connectors.SuggestName(connectors.KindGitHub, []string{"github", "github-2"}); got != "github-3" {
		t.Fatal(got)
	}
}

func TestSealParentOpensOnlyWithTheProxyKey(t *testing.T) {
	pub, priv, _ := box.GenerateKey(rand.Reader)
	p := connectors.Parent{ConnectorID: "c1", AccountID: "u1", Kind: connectors.KindCoolify, Upstream: "https://dash.example.com", Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "tok-secret"}}
	sealed, err := connectors.SealParent(pub[:], p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "tok-secret") {
		t.Fatal("token visible in the sealed blob")
	}
	js, err := connectors.OpenSealed(sealed, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	var got connectors.Parent
	if err := json.Unmarshal(js, &got); err != nil {
		t.Fatal(err)
	}
	if got.Class != connectors.ClassParent || got.V != 1 || got.Inject.Token != "tok-secret" {
		t.Fatalf("%+v", got)
	}
	opub, opriv, _ := box.GenerateKey(rand.Reader)
	if _, err := connectors.OpenSealed(sealed, opub, opriv); err == nil {
		t.Fatal("opened with another key")
	}
}

func TestChildCanonicalLeavesOutTheMAC(t *testing.T) {
	c := connectors.Child{V: 1, Class: "child", SID: "s", MAC: "abc"}
	b, err := c.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "mac") {
		t.Fatal(string(b))
	}
}

func TestCheckURL(t *testing.T) {
	ok := map[string]string{
		"https://dash.example.com/":        "https://dash.example.com",
		"https://grafana.example.com:8443": "https://grafana.example.com:8443",
		"https://8.8.8.8":                  "https://8.8.8.8",
	}
	for in, want := range ok {
		got, err := connectors.CheckURL(in)
		if err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"http://dash.example.com", "https://10.0.0.1", "https://100.64.0.1", "https://168.63.129.16", "https://localhost", "https://api.repose.run", "https://u:p@x.example.com", "https://x.example.com/?a=1", "dash.example.com", "https://intranet"} {
		if _, err := connectors.CheckURL(in); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
	if connectors.PublicIP(net.ParseIP("169.254.169.254")) {
		t.Error("metadata address public")
	}
}

func TestMessagesAreTheProposalsWords(t *testing.T) {
	if got := connectors.Message(connectors.ErrNoGrant, "coolify", ""); got != `This machine has no grant for the coolify connector. Ask for one: repose-ask --grant coolify "<why>"` {
		t.Fatal(got)
	}
	if got := connectors.Message(connectors.ErrUpstreamUnreachable, "coolify", "dash.example.com"); got != "dash.example.com did not answer." {
		t.Fatal(got)
	}
	if connectors.HTTPStatus(connectors.ErrNoGrant) != 403 || connectors.HTTPStatus(connectors.ErrProxyUnreachable) != 502 {
		t.Fatal("status")
	}
}

func TestMessageForAndScopeHelp(t *testing.T) {
	// Coolify has a single preset ("full"), so MessageFor keeps Message unchanged.
	if got, want := connectors.MessageFor(connectors.KindCoolify, connectors.ErrNoGrant, "coolify", ""), connectors.Message(connectors.ErrNoGrant, "coolify", ""); got != want {
		t.Fatalf("coolify: %q, want %q", got, want)
	}
	// GitHub, AWS, and Cloudflare surface --scope and narrow scope syntax.
	for _, tc := range []struct {
		kind connectors.Kind
		name string
		code string
		want []string
	}{
		{connectors.KindGitHub, "github", connectors.ErrNoGrant, []string{"repose-ask --grant github --scope <scope>", "repo:<read|edit>:<owner/repo>", "presets: viewer, editor"}},
		{connectors.KindAWS, "aws", connectors.ErrNoGrant, []string{"repose-ask --grant aws --scope <scope>", "<product>:<read|edit>[:<resource>]", "pricing:read", "s3", "repose-mcp status --json", "presets: viewer, editor"}},
		{connectors.KindCloudflare, "cloudflare", connectors.ErrGrantEnded, []string{"Ask again: repose-ask --grant cloudflare --scope <scope>", "dns:<read|edit>[:<zone>]", "workers:<read|edit>"}},
		{connectors.KindGrafana, "grafana", connectors.ErrNoGrant, []string{"repose-ask --grant grafana --scope <scope>", "presets: viewer, editor"}},
	} {
		got := connectors.MessageFor(tc.kind, tc.code, tc.name, "")
		for _, sub := range tc.want {
			if !strings.Contains(got, sub) {
				t.Errorf("%s/%s: %q missing %q", tc.kind, tc.code, got, sub)
			}
		}
	}
	// GitHubRepoMessage names the exact repository when valid.
	if got := connectors.GitHubRepoMessage(connectors.ErrNoGrant, "github", "Heracraft/repose"); !strings.Contains(got, "--scope repo:edit:Heracraft/repose") || !strings.Contains(got, "repo:read:Heracraft/repose") {
		t.Fatalf("GitHubRepoMessage no_grant: %q", got)
	}
	if got := connectors.GitHubRepoMessage(connectors.ErrGrantEnded, "github", "Heracraft/repose"); !strings.Contains(got, "Ask again for Heracraft/repose") || !strings.Contains(got, "--scope repo:edit:Heracraft/repose") {
		t.Fatalf("GitHubRepoMessage grant_ended: %q", got)
	}
	if got := connectors.GitHubRepoMessage(connectors.ErrNoGrant, "github", ""); !strings.Contains(got, "repo:<read|edit>:<owner/repo>") {
		t.Fatalf("GitHubRepoMessage empty repo fallback: %q", got)
	}
	// GitHubRepoOfGitPath extracts owner/repo cleanly.
	for in, want := range map[string]string{
		"/Heracraft/repose.git/info/refs":         "Heracraft/repose",
		"/Heracraft/repose-internal/git-receive":  "Heracraft/repose-internal",
		"/only-owner":                             "",
		"/../escape.git/info/refs":                "",
	} {
		if got := connectors.GitHubRepoOfGitPath(in); got != want {
			t.Errorf("GitHubRepoOfGitPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOAuthPaths(t *testing.T) {
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/mcp/.well-known/oauth-authorization-server", "/.well-known/openid-configuration", "/register", "/authorize", "/token/"} {
		if !connectors.OAuthPath(p) {
			t.Errorf("%s not refused", p)
		}
	}
	for _, p := range []string{"/mcp", "/api/v1/teams/current", "/api/token-info"} {
		if connectors.OAuthPath(p) {
			t.Errorf("%s refused", p)
		}
	}
}

func TestDefinitions(t *testing.T) {
	got := connectors.Built()
	if len(got) < 3 || got[0] != connectors.KindCoolify || got[1] != connectors.KindGrafana || got[2] != connectors.KindAWS {
		t.Fatalf("built %v", got)
	}
	g := connectors.Lookup(connectors.KindGrafana)
	// No service account ids: repose makes its own (I-1878).
	in, err := g.Normalize(map[string]string{"url": "https://grafana.example.com"})
	if err != nil || !g.ScopeUsable("viewer", in) || !g.ScopeUsable("editor", in) {
		t.Fatalf("grafana with no ids: %v %v", in, err)
	}
	in, err = g.Normalize(map[string]string{"url": "https://grafana.example.com/", "viewer_service_account_id": "7"})
	if err != nil {
		t.Fatal(err)
	}
	if !g.ScopeUsable("viewer", in) || !g.ScopeUsable("editor", in) {
		t.Fatalf("scopes %v", in)
	}
	a := connectors.Lookup(connectors.KindAWS)
	in, err = a.Normalize(map[string]string{"viewer_role_arn": "arn:aws:iam::123456789012:role/repose-viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if in["audience"] != "sts.amazonaws.com" {
		t.Fatalf("%v", in)
	}
	if _, err := a.Normalize(map[string]string{"viewer_role_arn": "nope"}); err == nil {
		t.Fatal("bad arn accepted")
	}
	if connectors.FederationSub("abc", "viewer") != "repose:connector:abc:scope:viewer" {
		t.Fatal("sub")
	}
	if connectors.MintName("c1", "g1", 2) != "repose-c1-g1-2" {
		t.Fatal("mint name")
	}
	if g, n, ok := connectors.ParseMintName("c1", "repose-c1-0193-ab-7"); !ok || g != "0193-ab" || n != 7 {
		t.Fatalf("parse %q %d %v", g, n, ok)
	}
	if _, _, ok := connectors.ParseMintName("c1", "repose-c2-g-1"); ok {
		t.Fatal("another connector's name parsed")
	}
}
