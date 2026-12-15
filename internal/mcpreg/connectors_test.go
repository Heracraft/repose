package mcpreg

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
)

// TestConnectorsStatus (I-1846, I-1848): after a sync of the "connectors"
// case, status reports each connector from repose with its connector and
// grant state, the user's entry of the same name wins with `yours wins`,
// the laptop server of a connector's URL is adopted under its own name,
// and an agent's own entry keeps its name for that agent.
func TestConnectorsStatus(t *testing.T) {
	caseDir := filepath.Join("testdata", "render", "connectors")
	home := t.TempDir()
	copyTree(t, filepath.Join(caseDir, "in", "home"), home)
	p := testPaths(t, caseDir, home)
	var stderr bytes.Buffer
	Sync(p, Agents, &stderr)
	st, err := ReadStatus(p)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]ServerStatus{}
	for _, r := range st.Servers {
		rows[r.Name+"/"+r.From] = r
		t.Logf("%-13s %-7s %-10s %-40s %s %v", r.Name, r.From, r.Connector, strings.Join(r.Agents, " "), r.State, r.Skipped)
	}
	check := func(key, conn, state string, agents int) {
		t.Helper()
		r, ok := rows[key]
		if !ok {
			t.Fatalf("no row %s", key)
		}
		if r.Connector != conn || !strings.Contains(r.State, state) || len(r.Agents) != agents {
			t.Errorf("%s: connector %q state %q agents %v", key, r.Connector, r.State, r.Agents)
		}
	}
	check("coolify-read/repose", "coolify-read", "no grant", 6)
	check("dash/laptop", "coolify", "through connector coolify", 6)
	check("grafana/repose", "grafana", "yours wins: laptop", 0)
	check("grafana/laptop", "", "", 6)
	check("aws/repose", "aws", "no grant", 5)
	if r := rows["aws/repose"]; r.Skipped["claude"] != "yours wins: claude's own config" {
		t.Errorf("aws for claude: %v", r.Skipped)
	}
	if _, ok := rows["coolify/repose"]; ok {
		t.Error("the adopted connector also has a row of its own")
	}
	if r := rows["dash/laptop"]; len(r.Needs) != 0 {
		t.Errorf("the adopted server still needs %v", r.Needs)
	}
	// Connector rows carry kind, scopes, and narrow_scopes (I-2088).
	if r := rows["aws/repose"]; r.Kind != "aws" || strings.Join(r.Scopes, ",") != "viewer,editor" || len(r.NarrowScopes) == 0 {
		t.Errorf("aws status metadata: kind=%q scopes=%v narrow=%v", r.Kind, r.Scopes, r.NarrowScopes)
	}
	if r := rows["coolify-read/repose"]; r.Kind != "coolify" || strings.Join(r.Scopes, ",") != "full" || len(r.NarrowScopes) != 0 {
		t.Errorf("coolify-read status metadata: kind=%q scopes=%v narrow=%v", r.Kind, r.Scopes, r.NarrowScopes)
	}
}

func TestConnectorsStatusLiveScopeAndNoMCP(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "connectors.json"), `{"version":1,"mcpServers":{"github":{"command":"repose-mcp","args":["connector","github"]}},"connectors":{"github":{"id":"g1","kind":"github","transport":"direct","grant":"live","grant_expires":"2099-01-01T00:00:00Z","scope":"repo:edit:acme/app","state":"ok"},"gcp":{"id":"p1","kind":"gcp","transport":"local","grant":"none","state":"ok"}}}`)
	p := Paths{Home: home, Platform: filepath.Join(root, "none.json"), SecretsDir: filepath.Join(root, "s"), SocketDir: root, Etc: root, Connectors: filepath.Join(root, "connectors.json")}
	st, err := ReadStatus(p)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ServerStatus{}
	for _, r := range st.Servers {
		byName[r.Name] = r
	}
	gh := byName["github"]
	if gh.Kind != "github" || gh.Scope != "repo:edit:acme/app" || strings.Join(gh.Scopes, ",") != "viewer,editor" || strings.Join(gh.NarrowScopes, ",") != "actions:<read|edit>:<owner/repo>,repo:<read|edit>:<owner/repo>" {
		t.Fatalf("github row: %+v", gh)
	}
	gcp := byName["gcp"]
	if gcp.Kind != "gcp" || gcp.Scope != "" || strings.Join(gcp.Scopes, ",") != "viewer,editor" || len(gcp.NarrowScopes) != 0 {
		t.Fatalf("gcp row: %+v", gcp)
	}
}

// TestConnectorState: the state parts of proposal §3.5.
func TestConnectorState(t *testing.T) {
	for want, e := range map[string]connectors.GuestEntry{
		"no grant":             {Kind: "coolify", Transport: "relay", Grant: "none", State: "ok"},
		"grant pending":        {Kind: "coolify", Transport: "relay", Grant: "pending", State: "ok"},
		"grant ends 18:00 UTC": {Kind: "coolify", Transport: "relay", Grant: "live", GrantExpires: "2026-11-30T18:00:00Z", State: "ok"},
		"broken: replace it at https://repose.run/connectors": {Kind: "coolify", Transport: "relay", Grant: "live", State: "broken"},
		"not on this host": {Kind: "grafana", Transport: "local", Grant: "none", State: "not_on_this_host"},
	} {
		if got := ConnectorState(e); got != want {
			t.Errorf("%+v: %q, want %q", e, got, want)
		}
	}
	// GCP needs no proxy: on a host without one it is not "not on this host".
	if got := ConnectorState(connectors.GuestEntry{Kind: "gcp", Transport: "local", Grant: "none", State: "not_on_this_host"}); got != "no grant" {
		t.Errorf("gcp: %q", got)
	}
	// Azure is relayed (I-2338): on a host without connector_forward it is "not on this host".
	if got := ConnectorState(connectors.GuestEntry{Kind: "azure", Transport: "local", Grant: "none", State: "not_on_this_host"}); got != "not on this host" {
		t.Errorf("azure: %q", got)
	}
	// AWS is relayed (I-1936): on a host without connector_forward it is "not on this host".
	if got := ConnectorState(connectors.GuestEntry{Kind: "aws", Transport: "relay", Grant: "none", State: "not_on_this_host"}); got != "not on this host" {
		t.Errorf("aws: %q", got)
	}
}

// TestConnectorsProjectMCPWinsForClaude: a checkout's .mcp.json server of
// a connector's name keeps it in Claude Code.
func TestConnectorsProjectMCPWinsForClaude(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(home, ".repose/checkout"), "app\n")
	writeFile(t, filepath.Join(home, "app/.mcp.json"), `{"mcpServers":{"coolify":{"command":"x"}}}`)
	writeFile(t, filepath.Join(root, "connectors.json"), `{"version":1,"mcpServers":{"coolify":{"command":"repose-mcp","args":["connector","coolify"]}},"connectors":{"coolify":{"id":"c1","kind":"coolify","transport":"relay","grant":"none","state":"ok"}}}`)
	p := Paths{Home: home, Platform: filepath.Join(root, "none.json"), SecretsDir: filepath.Join(root, "s"), SocketDir: root, Etc: root, Connectors: filepath.Join(root, "connectors.json")}
	r := Load(p)
	claude := r.Render("claude")
	if _, ok := claude.User["coolify"]; ok {
		t.Fatal("claude got the connector over the checkout's server")
	}
	if codex := r.Render("codex"); codex.User["coolify"] == nil {
		t.Fatal("codex lacks the connector")
	}
	st, _ := ReadStatus(p)
	for _, s := range st.Servers {
		if s.Name == "coolify" && s.From == FromRepose && s.Skipped["claude"] != "yours wins: the checkout's .mcp.json" {
			t.Errorf("claude's reason: %v", s.Skipped)
		}
	}
}

// TestReservedAgreesWithConnectors: a connector name the api allows is
// one repose-mcp can serve (internal/connectors keeps a copy of Reserved).
func TestReservedAgreesWithConnectors(t *testing.T) {
	copyOf := connectors.MCPRegReserved()
	if len(copyOf) != len(Reserved) {
		t.Fatalf("internal/connectors has %v, mcpreg %v", copyOf, Reserved)
	}
	for _, n := range copyOf {
		if !Reserved[n] {
			t.Errorf("%s is reserved in internal/connectors only", n)
		}
	}
	for _, w := range []string{"connector", "git-credential"} {
		if !connectors.Reserved(w) {
			t.Errorf("repose-mcp's word %s is not a reserved connector name", w)
		}
	}
}

// TestConnectorWithoutMCPEntryIsNotRendered: a connector guestd wrote with
// no mcpServers entry (a kind with no MCP server) reaches no agent.
func TestConnectorWithoutMCPEntryIsNotRendered(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "connectors.json"), `{"version":1,"mcpServers":{},"connectors":{"gcp":{"id":"c9","kind":"gcp","transport":"local","grant":"live","state":"ok"}}}`)
	p := Paths{Home: home, Platform: filepath.Join(root, "none.json"), SecretsDir: filepath.Join(root, "s"), SocketDir: root, Etc: root, Connectors: filepath.Join(root, "connectors.json")}
	for _, a := range Agents {
		if v := Load(p).Render(a).User["gcp"]; v != nil {
			t.Fatalf("%s got gcp: %v", a, v)
		}
	}
}

// TestNoMCPConnectorHasARow: a Coolify with MCP off (no mcpServers entry)
// reaches no agent but shows in status with its grant.
func TestNoMCPConnectorHasARow(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "connectors.json"), `{"version":1,"mcpServers":{},"connectors":{"coolify":{"id":"c1","kind":"coolify","transport":"relay","grant":"none","state":"ok"}}}`)
	p := Paths{Home: home, Platform: filepath.Join(root, "none.json"), SecretsDir: filepath.Join(root, "s"), SocketDir: root, Etc: root, Connectors: filepath.Join(root, "connectors.json")}
	st, err := ReadStatus(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st.Servers {
		if s.Name == "coolify" && s.Connector == "coolify" && s.State == "no MCP server; no grant" && len(s.Agents) == 0 {
			return
		}
	}
	t.Fatalf("no row: %+v", st.Servers)
}

// TestAdoptionNeedsOneMatch (critic P3-7): two connectors of one MCP URL
// adopt nothing; the laptop's server stays the laptop's.
func TestAdoptionNeedsOneMatch(t *testing.T) {
	r := &Registry{Connectors: map[string]connectors.GuestEntry{
		"github":      {UpstreamMCP: "https://api.githubcopilot.com/mcp/"},
		"github-work": {UpstreamMCP: "https://api.githubcopilot.com/mcp/"},
		"coolify":     {UpstreamMCP: "https://dash.example.com/mcp"},
	}}
	if got := r.adopter(Server{"type": "http", "url": "https://api.githubcopilot.com/mcp"}); got != "" {
		t.Fatalf("adopted by %s", got)
	}
	if got := r.adopter(Server{"type": "http", "url": "https://dash.example.com/mcp/"}); got != "coolify" {
		t.Fatalf("coolify: %q", got)
	}
}
