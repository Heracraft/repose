package mcpreg

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Status is `repose-mcp status --json` (docs/interfaces/guest-conventions.md
// "MCP registry"): every MCP server an agent on the machine has, or that
// the registry holds and no agent got, read from the files alone.
type Status struct {
	Version int            `json:"version"`
	Agents  []string       `json:"agents"`
	Servers []ServerStatus `json:"servers"`
	// Problems are registry files left out, one line each (Load).
	Problems []string `json:"problems,omitempty"`
}

// ServerStatus is one row: a server name from one source.
type ServerStatus struct {
	Name     string            `json:"name"`
	From     string            `json:"from"`
	Agents   []string          `json:"agents"`
	State    string            `json:"state"`
	Needs    []string          `json:"needs,omitempty"`
	Missing  []string          `json:"missing,omitempty"`
	Skipped  map[string]string `json:"skipped,omitempty"`
	Checkout string            `json:"checkout,omitempty"`
	// Connector is the connector the row comes from or was adopted by
	// (DECISIONS I-1846, I-1848).
	Connector string `json:"connector,omitempty"`
	// Kind, Title, Scope, Scopes and NarrowScopes describe a connector row so
	// agents discover accepted scopes locally (DECISIONS I-2088, I-2097).
	Kind         string   `json:"kind,omitempty"`
	Title        string   `json:"title,omitempty"`
	Scope        string   `json:"scope,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	NarrowScopes []string `json:"narrow_scopes,omitempty"`
	// Disabled is true for a user-configured server toggled off in user.json.
	Disabled bool `json:"disabled,omitempty"`
}

// layer is where an agent's entry was found.
type found struct {
	name     string
	from     string
	checkout string
}

// ReadStatus reads every agent's config and the registry. It starts no
// server and writes nothing.
func ReadStatus(p Paths) (*Status, error) {
	reg := Load(p)
	rendered, rproblem := readRendered(p)
	checkouts := Checkouts(p.Home)
	st := &Status{Version: 1, Agents: Agents, Problems: reg.Problems}
	if rproblem != "" {
		st.Problems = append(st.Problems, rproblem)
	}
	type key struct{ name, from, checkout string }
	rows := map[key]*ServerStatus{}
	row := func(k key) *ServerStatus {
		r := rows[k]
		if r == nil {
			r = &ServerStatus{Name: k.name, From: k.from, Checkout: k.checkout, Agents: []string{}}
			rows[k] = r
		}
		return r
	}
	wants := map[string]*Rendered{}
	foundBy := map[string][]found{}
	for _, agent := range Agents {
		want := reg.Render(agent)
		wants[agent] = want
		prev := rendered.Agents[agent]
		if prev == nil {
			prev = &agentRecord{}
		}
		// fromOf attributes an entry of the agent's own files: repose's
		// while it equals what repose renders or rendered, else the user's.
		fromOf := func(name string, v any, checkout string) string {
			if checkout != "" {
				if w, ok := want.Projects[checkout][name]; ok && equal(v, w) {
					return FromLaptop
				}
				if w, ok := prev.Projects[checkout][name]; ok && equal(v, w) {
					return FromLaptop
				}
				for _, r := range want.ProjectLegacy[checkout][name] {
					if equal(v, r) {
						return FromLaptop
					}
				}
				return FromMachine
			}
			if w, ok := want.User[name]; ok && equal(v, w) {
				return want.From[name]
			}
			if w, ok := prev.User[name]; ok && equal(v, w) {
				if f, ok := want.From[name]; ok {
					return f
				}
				return FromLaptop
			}
			for _, r := range want.Retired[name] {
				if equal(v, r) {
					return FromRepose
				}
			}
			for _, r := range want.Legacy[name] {
				if equal(v, r) {
					return FromLaptop
				}
			}
			return FromMachine
		}
		entries := agentEntries(p, agent, checkouts, fromOf)
		foundBy[agent] = entries
		for _, f := range entries {
			r := row(key(f))
			if !contains(r.Agents, agent) {
				r.Agents = append(r.Agents, agent)
			}
		}
	}
	// Registry servers no agent has still get a row, so the reason shows.
	all, taken := reg.list(true)
	for _, l := range all {
		from := l.From
		if from == fromConnector {
			from = FromRepose
		}
		k := key{l.Name, from, ""}
		if l.Project != "" {
			k.checkout = l.Project
		}
		if _, ok := rows[k]; ok {
			continue
		}
		if l.From == FromRepose {
			// pi before its MCP release, or an agent the user turned it
			// off in: no row of its own unless someone has it.
			continue
		}
		row(k)
	}
	// Disabled user servers stay visible in status so callers can toggle them back on.
	for _, n := range sortedKeys(reg.User.Servers) {
		srv := reg.User.Servers[n]
		if !disabled(srv) || !ValidName(n) {
			continue
		}
		r := row(key{n, FromUser, ""})
		r.Disabled = true
		if r.State == "" {
			r.State = "disabled"
		}
	}
	// A connector with no MCP server here still has a row, so the user
	// sees it and its grant.
	for name, e := range reg.NoMCP {
		r := row(key{name, FromRepose, ""})
		r.Connector = name
		fillConnectorStatus(r, e)
		r.State = "no MCP server; " + ConnectorState(e)
	}
	// A connector whose name the user's own entry holds gets a row that
	// says so (I-1848).
	for _, t := range taken {
		if _, ok := reg.Connectors[t.Name]; ok && strings.HasPrefix(t.Reason, YoursWinsPrefix) {
			r := row(key{t.Name, FromRepose, ""})
			r.Connector = t.Name
			if r.State == "" {
				r.State = t.Reason
			}
		}
	}
	for _, s := range reg.Laptop.Skipped {
		if _, ok := reg.Forward[s.Name]; ok {
			// Left on the laptop and forwarded from there: the forward's
			// row says all of it.
			continue
		}
		r := row(key{s.Name, FromLaptop, ""})
		if r.State == "" {
			r.State = s.Reason
		}
	}
	laptopServer := func(name, checkout string) Server {
		if checkout != "" {
			return reg.Laptop.Projects[checkout][name]
		}
		s, _ := reg.LaptopServer(name)
		return s
	}
	for k, r := range rows {
		var parts []string
		if r.State != "" {
			parts = append(parts, r.State)
		}
		switch k.from {
		case FromUser:
			if s := reg.User.Servers[k.name]; s != nil && !disabled(s) {
				r.Needs = Needs(s, p.SecretsDir)
				if transport(s) == "stdio" {
					raw := str(s, "command")
					cmd := Expand(raw, p.SecretsDir)
					if _, err := exec.LookPath(cmd); err != nil && cmd != "" {
						r.Missing = []string{raw}
					}
				}
			}
		case FromLaptop:
			if s := laptopServer(k.name, k.checkout); s != nil {
				r.Needs = Needs(s, p.SecretsDir)
				if transport(s) == "stdio" {
					// Missing names the command as written: the expanded
					// form may hold a secret's value.
					raw := str(s, "command")
					cmd := Expand(raw, p.SecretsDir)
					if _, err := exec.LookPath(cmd); err != nil && cmd != "" {
						r.Missing = []string{raw}
					}
				}
			}
		case FromForward:
			if p.LaptopAway(k.name, time.Now()) {
				parts = append(parts, "laptop not connected")
			}
		}
		// Connectors (proposal §3.5): the delivery's state, or the
		// connector that adopted a laptop server.
		conn := ""
		for _, agent := range Agents {
			if c := wants[agent].Connector[k.name]; c != "" && (wants[agent].From[k.name] == k.from || k.checkout != "") {
				conn = c
				break
			}
		}
		if conn == "" && r.Connector != "" {
			conn = r.Connector
		}
		if e, ok := reg.Connectors[conn]; ok && conn != "" {
			r.Connector = conn
			fillConnectorStatus(r, e)
			r.Needs = nil // an adopted server drops the laptop's headers
			r.Missing = nil
			if k.from == FromRepose && !strings.HasPrefix(r.State, YoursWinsPrefix) {
				parts = append(parts, ConnectorState(e))
			} else if k.from != FromRepose {
				parts = append(parts, "through connector "+conn)
			}
		}
		needsSkip := ""
		if len(r.Needs) > 0 {
			parts = append(parts, "needs "+strings.Join(r.Needs, ", "))
			needsSkip = NeedsReason(r.Needs)
		}
		for _, m := range r.Missing {
			parts = append(parts, m+" missing")
		}
		if k.from != FromMachine && k.from != FromProject && !r.Disabled {
			for _, agent := range Agents {
				if contains(r.Agents, agent) {
					continue
				}
				reason := ""
				for _, s := range wants[agent].Skipped {
					if s.Name == k.name {
						reason = s.Reason
						break
					}
				}
				if _, meant := wants[agent].User[k.name]; reason == "" && meant {
					reason = heldReason(p, rendered.Agents[agent], agent, k.name)
				}
				if strings.HasPrefix(reason, YoursWinsPrefix) && (r.Connector == "" || k.from != FromRepose) {
					reason = "" // a connector's skip, not this row's
				}
				if r.Connector != "" && k.from == FromRepose {
					if strings.HasPrefix(r.State, YoursWinsPrefix) {
						continue // said once for every agent
					}
					if reason == "" || strings.HasPrefix(reason, YoursWinsPrefix) {
						// The agent's own entry of that name keeps it.
						for _, f := range foundBy[agent] {
							if f.name == k.name && f.from == FromProject {
								reason = YoursWins(FromProject)
								break
							}
							if f.name == k.name && f.from == FromMachine {
								reason = YoursWinsPrefix + agent + "'s own config"
								break
							}
						}
					}
				}
				if reason != "" {
					if r.Skipped == nil {
						r.Skipped = map[string]string{}
					}
					r.Skipped[agent] = reason
					if reason != needsSkip {
						// "needs X" above says it once for every agent.
						parts = append(parts, agent+": "+reason)
					}
				}
			}
		}
		r.State = strings.Join(parts, "; ")
		sort.Slice(r.Agents, func(i, j int) bool { return agentRank(r.Agents[i]) < agentRank(r.Agents[j]) })
		st.Servers = append(st.Servers, *r)
	}
	sort.Slice(st.Servers, func(i, j int) bool {
		a, b := st.Servers[i], st.Servers[j]
		if fromRank(a.From) != fromRank(b.From) {
			return fromRank(a.From) < fromRank(b.From)
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Checkout < b.Checkout
	})
	if st.Servers == nil {
		st.Servers = []ServerStatus{}
	}
	return st, nil
}

// heldReason is why agent lacks name although sync meant to give it: a
// file repose leaves alone (DECISIONS I-555).
func heldReason(p Paths, rec *agentRecord, agent, name string) string {
	switch agent {
	case "codex":
		if codexLink(p) {
			return "~/.codex/config.toml is a link, which repose does not write"
		}
		if _, held := rec.held()[name]; held {
			return "~/.codex/config.toml holds it in a form repose does not edit"
		}
	case "opencode":
		if _, held := rec.held()[name]; held {
			return "~/.config/opencode/opencode.json has comments, which a rewrite would lose"
		}
	}
	return ""
}

// codexLink reports whether ~/.codex/config.toml is a symbolic link,
// which sync leaves to whatever made it.
func codexLink(p Paths) bool {
	st, err := os.Lstat(filepath.Join(p.Home, ".codex", "config.toml"))
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

func fromRank(f string) int {
	for i, x := range []string{FromRepose, FromUser, FromLaptop, FromProject, FromForward, FromMachine} {
		if x == f {
			return i
		}
	}
	return 99
}

func agentRank(a string) int {
	for i, x := range Agents {
		if x == a {
			return i
		}
	}
	return 99
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// jsonServers reads key (a JSON object of servers) from a JSON file;
// anything unreadable is empty.
func jsonServers(path string, keys ...string) map[string]any {
	b, ok, _ := readFile(path)
	if !ok {
		return nil
	}
	if strings.HasSuffix(path, ".jsonc") {
		b = stripJSONC(b)
	}
	doc, err := parseObject(b)
	if err != nil {
		// opencode reads comments and trailing commas in a .json too.
		if doc, err = parseObject(stripJSONC(b)); err != nil {
			return nil
		}
	}
	for _, key := range keys {
		if doc, err = doc.child(key); err != nil || doc == nil {
			return nil
		}
	}
	return rawMap(doc)
}

// opencodeServers are one opencode config file's MCP servers in both
// spellings: `mcp.NAME`, which version 1 took and version 2 still merges,
// and version 2's own `mcp.servers.NAME` (DECISIONS I-1050).
func opencodeServers(path string) map[string]any {
	out := map[string]any{}
	for n, v := range jsonServers(path, "mcp") {
		if n != "servers" {
			out[n] = v
		}
	}
	for n, v := range jsonServers(path, "mcp", "servers") {
		out[n] = v
	}
	return out
}

func decoded(v any) map[string]any {
	var m map[string]any
	switch x := v.(type) {
	case json.RawMessage:
		_ = json.Unmarshal(x, &m) // not an object: no fields
	case map[string]any:
		m = x
	}
	return m
}

func disabled(v any) bool {
	m := decoded(v)
	if e, ok := m["enabled"].(bool); ok && !e {
		return true
	}
	// opencode 2's spelling (DECISIONS I-1050); version 1 took
	// `enabled: false` and no other agent takes this one.
	d, ok := m["disabled"].(bool)
	return ok && d
}

// agentEntries are the servers agent has, with where each came from. The
// precedence between layers is the agent's own (DECISIONS I-553, I-555).
func agentEntries(p Paths, agent string, checkouts []string, fromOf func(string, any, string) string) []found {
	var out []found
	home := p.Home
	switch agent {
	case "claude":
		for n, v := range jsonServers(filepath.Join(home, ".claude.json"), "mcpServers") {
			out = append(out, found{n, fromOf(n, v, ""), ""})
		}
		b, ok, _ := readFile(filepath.Join(home, ".claude.json"))
		var doc struct {
			Projects map[string]struct {
				MCPServers map[string]json.RawMessage `json:"mcpServers"`
			} `json:"projects"`
		}
		if ok && json.Unmarshal(b, &doc) == nil {
			for _, co := range checkouts {
				for n, v := range doc.Projects[co].MCPServers {
					out = append(out, found{n, fromOf(n, v, co), co})
				}
			}
		}
		for _, co := range checkouts {
			for n := range jsonServers(filepath.Join(co, ".mcp.json"), "mcpServers") {
				out = append(out, found{n, FromProject, co})
			}
		}
	case "codex":
		final := map[string]found{}
		if b, ok, _ := readFile(p.etc("etc/codex/config.toml")); ok {
			if sys, err := codexServers(string(b)); err == nil {
				for n := range sys {
					final[n] = found{n, FromRepose, ""}
				}
			}
		}
		if b, ok, _ := readFile(filepath.Join(home, ".codex", "config.toml")); ok {
			if user, err := codexServers(string(b)); err == nil {
				for n, v := range user {
					if disabled(v) {
						delete(final, n)
						continue
					}
					if _, sys := final[n]; sys && !hasAny(v, "command", "url") {
						continue // a field override of the platform entry
					}
					final[n] = found{n, fromOf(n, v, ""), ""}
				}
			}
		}
		out = appendFound(out, final)
	case "gemini":
		final := map[string]found{}
		var sys struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		_ = readJSON(p.etc("etc/gemini-cli/system-defaults.json"), &sys) // unreadable: no system servers
		for n := range sys.MCPServers {
			final[n] = found{n, FromRepose, ""}
		}
		exts, _ := os.ReadDir(filepath.Join(home, ".gemini", "extensions"))
		for _, e := range exts {
			for n, v := range jsonServers(filepath.Join(home, ".gemini", "extensions", e.Name(), "gemini-extension.json"), "mcpServers") {
				if e.Name() == GeminiExtension {
					final[n] = found{n, fromOf(n, v, ""), ""}
				} else {
					final[n] = found{n, FromMachine, ""}
				}
			}
		}
		settings := filepath.Join(home, ".gemini", "settings.json")
		for n := range jsonServers(settings, "mcpServers") {
			final[n] = found{n, FromMachine, ""}
		}
		var s struct {
			MCP struct {
				Excluded []string `json:"excluded"`
			} `json:"mcp"`
		}
		_ = readJSON(settings, &s) // unreadable: nothing excluded
		for _, n := range s.MCP.Excluded {
			delete(final, n)
		}
		out = appendFound(out, final)
	case "agy":
		// The platform plugin's servers, then the registry's plugin, then
		// any other plugin's and the user's own mcp_config.json
		// (DECISIONS I-1760, I-1762).
		final := map[string]found{}
		for n := range jsonServers(p.etc("etc/repose/antigravity-plugin/mcp_config.json"), "mcpServers") {
			final[n] = found{n, FromRepose, ""}
		}
		plugins, _ := os.ReadDir(filepath.Join(home, ".gemini", "config", "plugins"))
		for _, e := range plugins {
			if e.Name() == "repose" {
				continue // the platform plugin's link, read above
			}
			for n, v := range jsonServers(filepath.Join(home, ".gemini", "config", "plugins", e.Name(), "mcp_config.json"), "mcpServers") {
				if e.Name() == AgyPlugin {
					final[n] = found{n, fromOf(n, v, ""), ""}
				} else {
					final[n] = found{n, FromMachine, ""}
				}
			}
		}
		for n := range jsonServers(filepath.Join(home, ".gemini", "config", "mcp_config.json"), "mcpServers") {
			final[n] = found{n, FromMachine, ""}
		}
		out = appendFound(out, final)
	case "opencode":
		final := map[string]found{}
		off := map[string]bool{}
		dir := filepath.Join(home, ".config", "opencode")
		// opencode 2 loads both of the reader's global files and no longer
		// the config.json an earlier base wrote (I-1050). repose merges
		// into the .json, the platform servers included (/etc/opencode
		// would outrank the reader's `disabled`), so an entry there is
		// told apart by what repose rendered, as for codex; the .jsonc is
		// the reader's alone.
		for n, v := range opencodeServers(filepath.Join(dir, "opencode.json")) {
			if disabled(v) {
				off[n] = true
			}
			if hasAny(v, "command", "url") {
				final[n] = found{n, fromOf(n, v, ""), ""}
			}
		}
		for n, v := range opencodeServers(filepath.Join(dir, "opencode.jsonc")) {
			if disabled(v) {
				off[n] = true
			}
			if hasAny(v, "command", "url") {
				final[n] = found{n, FromMachine, ""}
			}
		}
		for n := range off {
			if off[n] {
				delete(final, n)
			}
		}
		out = appendFound(out, final)
	case "pi":
		final := map[string]found{}
		if b, ok, _ := readFile(p.etc("etc/repose/pi-extension.js")); ok && strings.Contains(string(b), "registerMcpServer") {
			for n := range jsonServers(p.Platform, "mcpServers") {
				final[n] = found{n, FromRepose, ""}
			}
			for n, v := range jsonServers(p.agentFile("pi"), "mcpServers") {
				final[n] = found{n, fromOf(n, v, ""), ""}
			}
		}
		piDir := os.Getenv("PI_CODING_AGENT_DIR")
		if piDir == "" {
			piDir = filepath.Join(home, ".pi", "agent")
		}
		for n, v := range jsonServers(filepath.Join(piDir, "mcp.json"), "mcpServers") {
			if disabled(v) {
				delete(final, n)
				continue
			}
			final[n] = found{n, FromMachine, ""}
		}
		out = appendFound(out, final)
	}
	return out
}

func hasAny(v any, keys ...string) bool {
	m := decoded(v)
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func appendFound(out []found, m map[string]found) []found {
	for _, n := range sortedKeys(m) {
		out = append(out, m[n])
	}
	return out
}
