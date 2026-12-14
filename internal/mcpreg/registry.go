// Package mcpreg is the guest's MCP registry (DECISIONS I-555): one list of
// MCP servers per machine, kept in ~/.repose/mcp/, rendered into each
// agent's own config by `repose-mcp sync AGENT`.
//
// Sources, in the order a name is claimed:
//
//	repose    /etc/repose/mcp.json, the platform servers (I-246)
//	forward   ~/.repose/mcp/forward/NAME.json, written by repose-mcp hold
//	laptop    ~/.repose/mcp/laptop.json "user", written by the CLI's carry
//	laptop    ~/.repose/mcp/laptop.json "projects", Claude Code local scope
//	repose    /run/repose/connectors/mcp.json, the account's connectors
//	          (I-1846), each the shim `repose-mcp connector NAME`; a
//	          laptop http server of a connector's URL is adopted (I-1848)
//
// A name already claimed is skipped for the later source. An entry in an
// agent's file belongs to repose only while its value equals what repose
// wrote (rendered.json), what it would write now, or a value an earlier
// base wrote (repose_retired); anything else under that name is the
// user's and stays. The layout is docs/interfaces/guest-conventions.md
// "MCP registry".
package mcpreg

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/heracraft/repose/internal/connectors"
)

// Agents are the six agents sync renders for, in display order.
var Agents = []string{"claude", "codex", "gemini", "agy", "opencode", "pi"}

// Where a server comes from, as `repose-mcp status --json` reports it.
const (
	FromRepose  = "repose"  // the platform, /etc/repose/mcp.json
	FromUser    = "user"    // added on the machine via repose-mcp / Workspace (~/.repose/mcp/user.json, I-2333)
	FromLaptop  = "laptop"  // carried from the laptop's Claude Code
	FromForward = "forward" // runs on the laptop, through repose-mcp NAME
	FromProject = "project" // a checkout's .mcp.json
	FromMachine = "machine" // added on the machine, in an agent's own config (I-558)
)

// nameRe is a server name repose renders: what every agent accepts as a
// key and the carry's classifier allows.
var nameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidName reports whether name can be rendered.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// Reserved are repose-mcp's own command words; a server of that name could
// not be started as `repose-mcp NAME`.
var Reserved = map[string]bool{"sync": true, "run": true, "status": true, "hold": true, "help": true, "relay": true}

// Server is a Claude Code `mcpServers` value: {type?, command, args, env}
// or {type: http|sse|ws, url, headers, oauth}.
type Server = map[string]any

// Skip is a laptop server the carry left behind, with its short reason.
type Skip struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Laptop is ~/.repose/mcp/laptop.json, written by the carry.
type Laptop struct {
	Version  int                          `json:"version"`
	User     map[string]Server            `json:"user,omitempty"`
	Projects map[string]map[string]Server `json:"projects,omitempty"`
	Skipped  []Skip                       `json:"skipped,omitempty"`
	Secrets  map[string][]string          `json:"secrets,omitempty"`
}

// Forward is ~/.repose/mcp/forward/NAME.json, written by repose-mcp hold.
type Forward struct {
	Version         int               `json:"version"`
	Name            string            `json:"name"`
	ProtocolVersion string            `json:"protocolVersion,omitempty"`
	Initialize      json.RawMessage   `json:"initialize,omitempty"`
	Tools           []json.RawMessage `json:"tools,omitempty"`
	Updated         string            `json:"updated,omitempty"`
}

// Platform is /etc/repose/mcp.json.
type Platform struct {
	MCPServers map[string]Server   `json:"mcpServers"`
	Retired    map[string][]Server `json:"repose_retired,omitempty"`
}

// Registry is everything sync renders.
type Registry struct {
	Platform Platform
	User     UserConfig
	Laptop   Laptop
	Forward  map[string]*Forward
	// Problems are the files Load left out, one line each.
	Problems []string
	// SecretsDir is /run/repose/secrets: a carried remote server whose
	// secret is missing there and in the environment is left out.
	SecretsDir string
	// Connectors are the connectors the project may use (I-1846), from
	// /run/repose/connectors/mcp.json.
	Connectors map[string]connectors.GuestEntry
	// NoMCP are connectors with no MCP server here (a kind without one, a
	// Coolify with MCP off): no agent gets them, status still lists them.
	NoMCP map[string]connectors.GuestEntry
	// ProjectNames are the server names of the checkouts' .mcp.json,
	// which win over a connector of the same name in Claude Code.
	ProjectNames map[string]bool
}

// Paths are the files the registry reads and writes. Tests point them at a
// temporary directory.
type Paths struct {
	Home       string // the agent user's home
	Platform   string // /etc/repose/mcp.json
	SecretsDir string // /run/repose/secrets
	SocketDir  string // /run/repose/mcp, where a forward's socket lives
	Etc        string // root of the agents' system layers, "/" in a guest
	Connectors string // /run/repose/connectors/mcp.json; "" reads none
}

// DefaultPaths are the guest's paths for home. REPOSE_SECRETS_DIR moves the
// secrets directory and REPOSE_MCP_SOCKET_DIR the forward's sockets, for
// tests.
func DefaultPaths(home string) Paths {
	p := Paths{
		Home:       home,
		Platform:   "/etc/repose/mcp.json",
		SecretsDir: "/run/repose/secrets",
		SocketDir:  "/run/repose/mcp",
		Etc:        "/",
		Connectors: ConnectorsFile(),
	}
	if d := os.Getenv("REPOSE_SECRETS_DIR"); d != "" {
		p.SecretsDir = d
	}
	if d := os.Getenv("REPOSE_MCP_SOCKET_DIR"); d != "" {
		p.SocketDir = d
	}
	return p
}

// Dir is ~/.repose/mcp.
func (p Paths) Dir() string { return filepath.Join(p.Home, ".repose", "mcp") }

func (p Paths) laptopFile() string   { return filepath.Join(p.Dir(), "laptop.json") }
func (p Paths) forwardDir() string   { return filepath.Join(p.Dir(), "forward") }
func (p Paths) renderedFile() string { return filepath.Join(p.Dir(), "rendered.json") }
func (p Paths) agentFile(agent string) string {
	return filepath.Join(p.Dir(), "agents", agent+".json")
}
func (p Paths) etc(rel string) string { return filepath.Join(p.Etc, rel) }

// The registry files' versions this base reads; a newer one is left out
// with a problem line, never misread.
const (
	LaptopVersion   = 1
	ForwardVersion  = 1
	RenderedVersion = 1
)

// Load reads the registry. Missing files are empty sources. A file that
// does not parse, or that a newer CLI or base wrote in a shape this base
// does not know, costs only its own servers: it is left out and named in
// Problems, and every other source (the platform servers above all) still
// renders.
func Load(p Paths) *Registry {
	r := &Registry{Forward: map[string]*Forward{}, SecretsDir: p.SecretsDir}
	problem := func(s string) { r.Problems = append(r.Problems, s) }
	var plat Platform
	if err := readJSON(p.Platform, &plat); err != nil {
		problem(fmt.Sprintf("%s does not parse (%v); the browser servers are left out", p.Platform, err))
	} else {
		r.Platform = plat
	}
	var usr UserConfig
	switch err := readJSON(p.UserFile(), &usr); {
	case err != nil:
		problem(fmt.Sprintf("~/.repose/mcp/user.json does not parse (%v); user MCP servers are left out until rewritten", err))
	case usr.Version > UserVersion:
		problem(fmt.Sprintf("~/.repose/mcp/user.json is version %d, newer than this base reads; user MCP servers are left out until the machine's next update", usr.Version))
	default:
		r.User = usr
	}
	var lap Laptop
	switch err := readJSON(p.laptopFile(), &lap); {
	case err != nil:
		problem(fmt.Sprintf("~/.repose/mcp/laptop.json does not parse (%v); servers from your laptop are left out until the next repose run or attach rewrites it", err))
	case lap.Version > LaptopVersion:
		problem(fmt.Sprintf("~/.repose/mcp/laptop.json is version %d, newer than this base reads; servers from your laptop are left out until the machine's next update", lap.Version))
	default:
		r.Laptop = lap
	}
	ents, err := os.ReadDir(p.forwardDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		problem(fmt.Sprintf("cannot read ~/.repose/mcp/forward (%v); forwarded servers are left out", err))
	}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || !ValidName(name) {
			continue
		}
		var f Forward
		switch err := readJSON(filepath.Join(p.forwardDir(), e.Name()), &f); {
		case err != nil:
			problem(fmt.Sprintf("~/.repose/mcp/forward/%s does not parse (%v); %s is left out until repose mcp forward %s runs again", e.Name(), err, name, name))
		case f.Version > ForwardVersion:
			problem(fmt.Sprintf("~/.repose/mcp/forward/%s is version %d, newer than this base reads; %s is left out until the machine's next update", e.Name(), f.Version, name))
		default:
			r.Forward[name] = &f
		}
	}
	r.loadConnectors(p)
	r.loadProjectNames(p)
	return r
}

// readJSON decodes path into v; a missing or empty file leaves v as it is.
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	return json.Unmarshal(b, v)
}

// logical is one server in the merged list, before any agent's rendering.
type logical struct {
	Name    string
	From    string
	Project string // checkout path, for a laptop local-scope server
	Server  Server
	// Connector is the connector this server renders as: its own name for
	// fromConnector, the adopting connector for an adopted laptop server.
	Connector string
}

// list is the merged list, each name once, in claim order: machine,
// forward, laptop user, laptop projects (paths sorted). With perProject
// (Claude Code's local scope), a project server is kept per checkout
// unless the machine or a forward holds its name; otherwise the user scope
// and then the first checkout in path order keep a name.
// taken lists the names skipped because an earlier source holds them.
func (r *Registry) list(perProject bool) (out []logical, taken []Skip) {
	seen := map[string]bool{}
	claimedBy := map[string]string{}
	adopted := map[string]bool{}
	add := func(l logical) {
		if !ValidName(l.Name) || Reserved[l.Name] {
			taken = append(taken, Skip{l.Name, "a name repose cannot give a server"})
			return
		}
		if seen[l.Name] {
			taken = append(taken, Skip{l.Name, "another server has this name"})
			return
		}
		seen[l.Name] = true
		claimedBy[l.Name] = l.From
		if l.Connector != "" && l.From == FromLaptop {
			adopted[l.Connector] = true
		}
		out = append(out, l)
	}
	for _, n := range sortedKeys(r.Platform.MCPServers) {
		add(logical{Name: n, From: FromRepose, Server: r.Platform.MCPServers[n]})
	}
	for _, n := range sortedKeys(r.Forward) {
		add(logical{Name: n, From: FromForward})
	}
	for _, n := range sortedKeys(r.User.Servers) {
		srv := r.User.Servers[n]
		if disabled(srv) {
			continue
		}
		add(logical{Name: n, From: FromUser, Server: srv})
	}
	// Claude Code's local scope overrides its user scope, so with
	// perProject a project server only gives way to the machine's and the
	// forwarded ones, as on the laptop.
	base := map[string]bool{}
	if perProject {
		for k := range seen {
			base[k] = true
		}
	}
	for _, n := range sortedKeys(r.Laptop.User) {
		add(logical{Name: n, From: FromLaptop, Server: r.Laptop.User[n], Connector: r.adopter(r.Laptop.User[n])})
	}
	if !perProject {
		for k := range seen {
			base[k] = true
		}
	}
	projSeen := map[string]bool{}
	for _, path := range sortedKeys(r.Laptop.Projects) {
		for _, n := range sortedKeys(r.Laptop.Projects[path]) {
			l := logical{Name: n, From: FromLaptop, Project: path, Server: r.Laptop.Projects[path][n], Connector: r.adopter(r.Laptop.Projects[path][n])}
			if !ValidName(n) || Reserved[n] {
				taken = append(taken, Skip{n, "a name repose cannot give a server"})
				continue
			}
			if base[n] || (!perProject && projSeen[n]) {
				taken = append(taken, Skip{n, "another server has this name"})
				continue
			}
			projSeen[n] = true
			seen[n] = true
			if _, ok := claimedBy[n]; !ok {
				claimedBy[n] = FromLaptop
			}
			if l.Connector != "" {
				adopted[l.Connector] = true
			}
			out = append(out, l)
		}
	}
	// Connectors claim a name last: the user's entry of the same name
	// wins (I-1848), and an adopted connector is not rendered twice.
	for _, n := range sortedKeys(r.Connectors) {
		if adopted[n] {
			continue
		}
		if seen[n] {
			taken = append(taken, Skip{n, YoursWins(claimedBy[n])})
			continue
		}
		seen[n] = true
		out = append(out, logical{Name: n, From: fromConnector, Connector: n})
	}
	return out, taken
}

// YoursWinsPrefix starts the state of a connector whose name the user's
// own entry holds.
const YoursWinsPrefix = "yours wins: "

// YoursWins is that state for an entry from source from.
func YoursWins(from string) string {
	switch from {
	case FromProject:
		return YoursWinsPrefix + "the checkout's .mcp.json"
	case FromForward, FromLaptop:
		return YoursWinsPrefix + "laptop"
	}
	return YoursWinsPrefix + from
}

// RunnableServerIn is the user or carried server `repose-mcp run NAME [CHECKOUT]`
// starts: a user-configured server in ~/.repose/mcp/user.json (when enabled),
// else checkout's own server of that name, else LaptopServer's choice.
func (r *Registry) RunnableServerIn(name, checkout string) (Server, bool) {
	if s, ok := r.User.Servers[name]; ok && s != nil && !disabled(s) {
		return s, true
	}
	return r.LaptopServerIn(name, checkout)
}

// LaptopServerIn is the carried server `repose-mcp run NAME CHECKOUT`
// starts: checkout's own server of that name, which Claude Code's project
// entry names, else LaptopServer's choice.
func (r *Registry) LaptopServerIn(name, checkout string) (Server, bool) {
	if checkout != "" {
		if s, ok := r.Laptop.Projects[checkout][name]; ok && s != nil {
			return s, true
		}
	}
	return r.LaptopServer(name)
}

// LaptopServer is the carried server `repose-mcp run NAME` starts: the user
// scope's, else the first checkout's in path order, the same choice sync
// makes for agents without a per-folder scope.
func (r *Registry) LaptopServer(name string) (Server, bool) {
	ls, _ := r.list(false)
	for _, l := range ls {
		if l.Name == name && l.From == FromLaptop {
			return l.Server, true
		}
	}
	return nil, false
}

// Checkouts are the checkout and the other checkouts of the machine
// (docs/interfaces/guest-conventions.md "The checkout", "Other
// checkouts"), as real paths, the checkout first.
func Checkouts(home string) []string {
	var names []string
	if b, err := os.ReadFile(filepath.Join(home, ".repose", "checkout")); err == nil {
		names = append(names, strings.TrimSpace(string(b)))
	} else {
		var pj struct {
			Slug string `json:"slug"`
		}
		if readJSON(filepath.Join(home, ".repose", "project.json"), &pj) == nil && pj.Slug != "" {
			names = append(names, pj.Slug)
		}
	}
	if b, err := os.ReadFile(filepath.Join(home, ".repose", "checkouts")); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			names = append(names, strings.TrimSpace(l))
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" || strings.ContainsRune(n, '/') || strings.HasPrefix(n, ".") {
			continue
		}
		d, err := filepath.EvalSymlinks(filepath.Join(home, n))
		if err != nil || seen[d] {
			continue
		}
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// transport is a server's kind: stdio, http, sse, ws, or what its type says.
func transport(s Server) string {
	if t, _ := s["type"].(string); t != "" {
		return t
	}
	if _, ok := s["url"]; ok {
		return "http"
	}
	return "stdio"
}

func str(s Server, k string) string {
	v, _ := s[k].(string)
	return v
}

func strs(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else {
				out = append(out, fmt.Sprint(e))
			}
		}
		return out
	}
	return nil
}

func strMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, e := range m {
		if s, ok := e.(string); ok {
			out[k] = s
		} else {
			out[k] = fmt.Sprint(e)
		}
	}
	return out
}

func sortedStrings(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
