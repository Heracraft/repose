package mcpreg

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
)

// The connectors source (DECISIONS I-1846, I-1848): guestd writes
// /run/repose/connectors/mcp.json from the set the api pushes, and every
// connector the project may use renders as the stdio shim
// `repose-mcp connector NAME`, reported as from: repose with its
// connector's name. It claims a name last: the user's own entry of that
// name wins (a laptop server, a forward, a checkout's .mcp.json, an
// agent's own config), and a laptop http server whose URL is a
// connector's upstream MCP URL is adopted, rendered under the laptop's
// name as that connector's shim.

// fromConnector is a logical server that a connector renders. Status and
// Rendered.From report it as FromRepose.
const fromConnector = "connector"

// ConnectorsFile is the guest's /run/repose/connectors/mcp.json;
// REPOSE_CONNECTORS_DIR moves its directory (tests).
func ConnectorsFile() string {
	d := os.Getenv("REPOSE_CONNECTORS_DIR")
	if d == "" {
		d = connectors.GuestDir
	}
	return filepath.Join(d, "mcp.json")
}

// ConnectorCacheFile is ~/.repose/mcp/connector/NAME.json: what a local
// connector server last answered, which the shim answers from before it
// runs again.
func (p Paths) ConnectorCacheFile(name string) string {
	return filepath.Join(p.Dir(), "connector", name+".json")
}

// loadConnectors reads the connectors file into r.
func (r *Registry) loadConnectors(p Paths) {
	if p.Connectors == "" {
		return
	}
	var gf connectors.GuestFile
	if err := readJSON(p.Connectors, &gf); err != nil {
		r.Problems = append(r.Problems, "the machine's connectors file does not parse; connectors are left out until the next push")
		return
	}
	if gf.Version > 1 {
		r.Problems = append(r.Problems, "the machine's connectors file is newer than this base reads; connectors are left out until the machine's next update")
		return
	}
	r.Connectors = map[string]connectors.GuestEntry{}
	for name, e := range gf.Connectors {
		// A connector renders only with its mcpServers entry: guestd leaves
		// that out for a kind with no MCP server (GCP until measured).
		if _, mcp := gf.MCPServers[name]; !mcp {
			if connectors.ValidName(name) {
				if r.NoMCP == nil {
					r.NoMCP = map[string]connectors.GuestEntry{}
				}
				r.NoMCP[name] = e
			}
			continue
		}
		if connectors.ValidName(name) && !Reserved[name] {
			r.Connectors[name] = e
		}
	}
}

// projectNames reads the server names of each checkout's .mcp.json, which
// win over a connector of the same name in Claude Code.
func (r *Registry) loadProjectNames(p Paths) {
	if len(r.Connectors) == 0 {
		return
	}
	r.ProjectNames = map[string]bool{}
	for _, co := range Checkouts(p.Home) {
		for n := range jsonServers(filepath.Join(co, ".mcp.json"), "mcpServers") {
			r.ProjectNames[n] = true
		}
	}
}

// normURL is a URL as adoption compares it: scheme and host in lower
// case, the path without a trailing slash; query and fragment ignored.
func normURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimSuffix(u.EscapedPath(), "/")
}

// adopter is the connector whose upstream MCP URL a laptop server's URL
// is, or "".
func (r *Registry) adopter(s Server) string {
	if len(r.Connectors) == 0 || s == nil || transport(s) == "stdio" {
		return ""
	}
	u := normURL(str(s, "url"))
	if u == "" {
		return ""
	}
	// Only one connector may adopt: two accounts at one provider share its
	// MCP URL (every GitHub connector does), and which account the
	// laptop's server meant is not for repose to guess.
	found := ""
	for _, n := range sortedKeys(r.Connectors) {
		if up := normURL(r.Connectors[n].UpstreamMCP); up != "" && up == u {
			if found != "" {
				return ""
			}
			found = n
		}
	}
	return found
}

// renderConnector is agent's entry for the shim of connector.
func renderConnector(agent, connector string) any {
	switch agent {
	case "claude":
		return map[string]any{"type": "stdio", "command": Launcher, "args": []any{"connector", connector}}
	case "opencode":
		return map[string]any{"type": "local", "command": []any{Launcher, "connector", connector}}
	}
	return map[string]any{"command": Launcher, "args": []any{"connector", connector}}
}

// ConnectorState is the state part `repose-mcp status` shows on a
// connector's row (proposal §3.5).
func ConnectorState(e connectors.GuestEntry) string {
	switch {
	case e.State == connectors.StateNotOnThisHost && connectorRelayed(e):
		return "not on this host"
	case e.State == connectors.StateBroken:
		return "broken: replace it at " + connectors.SettingsURL
	case e.Grant == connectors.GrantPending:
		return "grant pending"
	case e.Grant == connectors.GrantLive:
		if t, err := time.Parse(time.RFC3339, e.GrantExpires); err == nil {
			return "grant ends " + t.UTC().Format("15:04") + " UTC"
		}
		return "grant live"
	}
	return "no grant"
}

func connectorRelayed(e connectors.GuestEntry) bool {
	if e.Transport == connectors.TransportRelay {
		return true
	}
	d := connectors.Lookup(e.Kind)
	return d != nil && d.Relayed
}

// fillConnectorStatus populates a connector row's kind, live scope, and
// accepted preset and narrow scopes (DECISIONS I-2088).
func fillConnectorStatus(r *ServerStatus, e connectors.GuestEntry) {
	if e.Kind != "" {
		r.Kind = string(e.Kind)
	}
	if e.Grant == connectors.GrantLive && e.Scope != "" {
		r.Scope = e.Scope
	}
	if d := connectors.Lookup(e.Kind); d != nil {
		r.Scopes = d.ScopeNames()
		r.NarrowScopes = d.NarrowSummary()
	}
}
