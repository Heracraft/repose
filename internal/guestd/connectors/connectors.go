// Package connectors is the guest's half of connectors (DECISIONS I-1844,
// I-1846, I-1850, I-1860): WriteConnectors, which writes the pushed set to
// /run/repose/connectors/ on the tmpfs, and the listener on
// 127.0.0.1:9228 that the connector shim, scripts and local servers reach a
// connector through. A relayed connector's request leaves the guest over
// vsock to hostd (CID 2, port 5300) with the sealed child the guest cannot
// open; a direct connector's request goes straight to the provider with
// the minted token from the connector's file.
//
// Nothing here logs a path, a header, a body, a connector's name (the user
// chose it) or a URL: connector ids, outcomes, statuses and durations only
// (docs/ops/OBSERVABILITY.md).
package connectors

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// Limits of docs/interfaces/vsock-guestd.md "WriteConnectors", shared
// with hostd, which checks each entry by the same rule (DECISIONS I-1950).
const (
	MaxSealedBytes = connectors.MaxSealedBytes
	MaxFileBytes   = connectors.MaxFileBytes
	// MaxConnectors bounds one set; an account has far fewer.
	MaxConnectors = connectors.MaxConnectors
)

// envFile is the file under a connector's directory holding the
// delivery's env, which the shim gives a local server: stable values, but
// a direct kind's may be a token minted for the grant's life (Cloudflare),
// so it is 0400 dev like the token files (proposal §3.3).
const envFile = connectors.EnvFile

// directFile holds a direct connector's origin, header and format, which
// are not secret and not in mcp.json, so a guestd restart serves the
// connector without waiting for the next push.
const directFile = connectors.DirectFile

// Entry is one connector as guestd holds it: the delivery's fields the
// listener needs, read back from disk after a restart.
type Entry struct {
	Name           string
	ID             string
	Kind           string
	Transport      string
	Grant          string
	GrantExpires   int64
	State          string
	Scope          string
	UpstreamMCP    string
	DirectOrigin   string
	DirectHeader   string
	DirectFormat   string
	HasSealed      bool
	EnvDefault     bool
	Title          string
	Method         connectors.Method
	Relayed        *bool
	HasMCP         *bool
	Scopes         []string
	Products       []connectors.ProductSpec
	NarrowReadBase string
	NarrowEditBase string
}

// guestEntry builds a connectors.GuestEntry view of e for data-driven
// metadata helpers (DECISIONS I-2097).
func (e *Entry) guestEntry() connectors.GuestEntry {
	ge := connectors.GuestEntry{
		ID:             e.ID,
		Kind:           connectors.Kind(e.Kind),
		Transport:      connectors.Transport(e.Transport),
		UpstreamMCP:    e.UpstreamMCP,
		Grant:          e.Grant,
		Scope:          e.Scope,
		State:          e.State,
		EnvDefault:     e.EnvDefault,
		Title:          e.Title,
		Method:         e.Method,
		Relayed:        e.Relayed,
		HasMCP:         e.HasMCP,
		Scopes:         e.Scopes,
		Products:       e.Products,
		NarrowReadBase: e.NarrowReadBase,
		NarrowEditBase: e.NarrowEditBase,
	}
	if e.GrantExpires > 0 {
		ge.GrantExpires = time.Unix(e.GrantExpires, 0).UTC().Format(time.RFC3339)
	}
	return ge
}

// relayed reports whether the connector's HTTP path goes through the
// connector proxy: a relay transport, delivered relayed metadata, or a local
// server of a relayed kind (Grafana's mcp-grafana pointed at 9228).
func (e *Entry) relayed() bool {
	return e.guestEntry().IsRelayed()
}

// Handler writes the set and serves 9228.
type Handler struct {
	handed handed
	paths sysdep.Paths
	run   sysdep.Runner
	log   *slog.Logger
	uid   int
	gid   int
	now   func() time.Time

	// RefreshEnv rewrites the file BASH_ENV loads from the secrets and the
	// connectors' env (secrets.Handler.RefreshEnv). Nil in tests that do
	// not look at env.
	RefreshEnv func(ctx context.Context) error
	// Sync renders the connectors into each agent's config, as dev. Nil is
	// `repose-mcp sync` for the agents already rendered for.
	Sync func(ctx context.Context)
	// DialHost opens one connection to hostd's vsock port 5300. Nil is the
	// real vsock dial.
	DialHost func(ctx context.Context) (netConn, error)
	// AuthFailed tells the api a direct connector's provider refused the
	// token (the ConnectorAuthFailed notification). Nil drops it.
	AuthFailed func(connectorID string)

	mu  sync.RWMutex
	set map[string]*Entry
	// ended are connectors whose live grant went away in this boot, so a
	// call reads grant_ended rather than no_grant.
	ended map[string]bool
	// authReported is, per connector id, the token value's hash already
	// reported as refused, so one bad token is reported once.
	authReported map[string]string
	// mcpSessions caches upstream Mcp-Session-Id per secondary GitHub org
	// token hash when a multi-org unified grant routes tools/call across
	// targets (capped at 32 entries).
	mcpSessions map[string]string

	// ghProxy holds the ephemeral CA and api.github.com leaf cert for the
	// loopback CONNECT proxy; the optional override fields are for tests.
	ghProxy           ghProxyTLS
	azProxy           azProxyTLS
	azProxyPort       int // optional test override for GuestPort (9228) in azure-cli.env
	ghSystemCA        string
	ghAPIUpstream     string
	ghClient          *http.Client
	ghPassthroughDial func(ctx context.Context, network, addr string) (net.Conn, error)

	discovery discoveryCounter
}

// New builds the handler. uid and gid own the files dev reads; a real
// guest passes dev's.
func New(p sysdep.Paths, run sysdep.Runner, log *slog.Logger, now func() time.Time) *Handler {
	uid, gid := sysdep.DevIdentity()
	if now == nil {
		now = time.Now
	}
	return &Handler{paths: p, run: run, log: log, uid: uid, gid: gid, now: now,
		set: map[string]*Entry{}, ended: map[string]bool{}, authReported: map[string]string{}, mcpSessions: map[string]string{}}
}

// Dir is /run/repose/connectors.
func (h *Handler) Dir() string { return filepath.Join(h.paths.RunDir(), "connectors") }

// EnvRowsFile is where the connectors' env rows wait for the secrets
// handler, which merges them into the file BASH_ENV loads.
func EnvRowsFile(p sysdep.Paths) string { return filepath.Join(p.RunDir(), "connectors-env.json") }

// EnvRow is one exported connector env value.
type EnvRow struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ReadEnvRows reads the connectors' env rows; a missing or unreadable file
// is none.
func ReadEnvRows(p sysdep.Paths) []EnvRow {
	b, err := os.ReadFile(EnvRowsFile(p))
	if err != nil {
		return nil
	}
	var rows []EnvRow
	if json.Unmarshal(b, &rows) != nil {
		return nil
	}
	out := rows[:0]
	for _, r := range rows {
		if connectors.ValidEnvName(r.Name) && !strings.ContainsRune(r.Value, 0) {
			out = append(out, r)
		}
	}
	return out
}

// Validate checks the whole batch (the fake guestd mirrors it) before
// anything is written: one bad entry refuses the batch. hostd holds such
// an entry back before it sends (DECISIONS I-1950), so a refusal here is
// a hostd and a guestd that disagree on the rule.
func Validate(list []*hostdv1.ConnectorDelivery) error {
	if err := connectors.CheckSet(list); err != nil {
		return sysdep.Invalid("%s", err.Detail)
	}
	for _, c := range list {
		if err := connectors.CheckDelivery(c); err != nil {
			return sysdep.Invalid("%s", err.Detail)
		}
	}
	return nil
}

// Write replaces the guest's connectors with list, the whole set
// (DECISIONS I-1860). Validation comes first, so a bad batch writes
// nothing. A connector absent from the set is removed with its directory.
func (h *Handler) Write(ctx context.Context, list []*hostdv1.ConnectorDelivery) error {
	if err := Validate(list); err != nil {
		return err
	}
	dir := h.Dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "create connectors directory: %w", err)
	}
	_ = os.Chmod(dir, 0o755) // a directory an earlier boot made stricter
	gf := connectors.GuestFile{Version: 1, MCPServers: map[string]map[string]any{}, Connectors: map[string]connectors.GuestEntry{}}
	next := map[string]*Entry{}
	var rows []EnvRow
	envTaken := map[string]bool{}
	anyDefault := false
	for _, c := range list {
		anyDefault = anyDefault || c.GetEnvDefault()
	}
	ghName, ghHosts := h.ghHostsFor(list)
	for _, c := range list {
		var hosts []byte
		if c.GetName() == ghName {
			hosts = ghHosts
		}
		e, err := h.writeOne(c, hosts)
		if err != nil {
			return err
		}
		next[e.Name] = e
		// A kind with no MCP server (GCP or delivered has_mcp=false), or a
		// provider whose MCP server did not answer (a Coolify with MCP off),
		// is not rendered into agents (DECISIONS I-2097).
		hasMCP := true
		if c.HasMcp != nil {
			hasMCP = c.GetHasMcp()
		} else if d := connectors.Lookup(connectors.Kind(e.Kind)); d != nil {
			hasMCP = d.HasMCP()
		}
		if hasMCP && !c.GetMcpOff() {
			gf.MCPServers[e.Name] = connectors.ShimServer(e.Name)
		}
		ge := e.guestEntry()
		if len(c.GetMcpCache()) > 0 {
			var mc connectors.MCPCache
			if json.Unmarshal(c.GetMcpCache(), &mc) == nil {
				ge.Cache = &mc
			}
		}
		gf.Connectors[e.Name] = ge
		// Every live delivery carries env for its own shim; only the env
		// default's joins the file BASH_ENV loads, and of two that set one
		// name the first keeps it.
		if envDefault(c, anyDefault) {
			for _, v := range c.GetEnv() {
				if !envTaken[v.GetName()] {
					envTaken[v.GetName()] = true
					rows = append(rows, EnvRow{v.GetName(), v.GetValue()})
				}
			}
		}
	}
	removed, err := h.removeAbsent(next)
	if err != nil {
		return err
	}
	// git's helpers first: a connector that shows live in mcp.json has its
	// git path in place.
	if err := h.writeGitConfig(list); err != nil {
		return err
	}
	h.linkGhHosts(ghName)

	// Commit the live set and write proxy CA bundles before mcp.json so an
	// agent or mcpshim process that notices mcp.json immediately finds the
	// CA bundle on disk and the active relay entries in memory.
	h.mu.Lock()
	for name, old := range h.set {
		if n, ok := next[name]; old.Grant == connectors.GrantLive && (!ok || n.Grant != connectors.GrantLive) {
			h.ended[name] = true
		} else if ok && n.Grant == connectors.GrantLive {
			delete(h.ended, name)
		}
	}
	for name := range next {
		if next[name].Grant == connectors.GrantLive {
			delete(h.ended, name)
		}
	}
	h.set = next
	h.mcpSessions = map[string]string{}
	h.mu.Unlock()
	h.syncGitHubProxyCA()
	h.syncAzureProxyCA()

	b, err := json.MarshalIndent(gf, "", "  ")
	if err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "encode connectors file: %w", err)
	}
	// dev reads it (sync, the shim, repose-mcp status); it holds no secret.
	if err := sysdep.WriteFileAtomic(filepath.Join(dir, "mcp.json"), append(b, '\n'), 0o644, 0, 0); err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "write connectors file: %w", err)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	rb, _ := json.Marshal(rows)
	if rows == nil {
		rb = []byte("[]")
	}
	if err := sysdep.WriteFileAtomic(EnvRowsFile(h.paths), rb, 0o600, 0, 0); err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "write connectors env: %w", err)
	}

	if h.RefreshEnv != nil {
		if err := h.RefreshEnv(ctx); err != nil {
			return err
		}
	}
	h.sync(ctx)
	live := 0
	for _, e := range next {
		if e.Grant == connectors.GrantLive {
			live++
		}
	}
	h.log.Info("connectors written", "event", "write_connectors", "count", len(next), "live", live, "removed", removed, "env_rows", len(rows))
	return nil
}

// writeOne writes one connector's directory: the sealed child 0400 root,
// each file, env.json and gh's hosts.yml (when ghHosts is set) 0400 dev,
// direct.json 0644 root, and removes files that left.
func (h *Handler) writeOne(c *hostdv1.ConnectorDelivery, ghHosts []byte) (*Entry, error) {
	d := filepath.Join(h.Dir(), c.GetName())
	if err := os.MkdirAll(d, 0o755); err != nil {
		return nil, sysdep.Errf(sysdep.CodeInternal, "create connector directory: %w", err)
	}
	keep := map[string]bool{envFile: true, LastFailureFile: true}
	if connectors.Kind(c.GetKind()) == connectors.KindAzure && c.GetGrant() == connectors.GrantLive {
		azCfg := filepath.Join(d, azConfigDirName)
		if err := os.MkdirAll(azCfg, 0o700); err == nil {
			_ = os.Chown(azCfg, h.uid, h.gid)
			keep[azConfigDirName] = true
		}
	}
	if c.GetTransport() == string(connectors.TransportDirect) {
		db, _ := json.Marshal(directSpec{Origin: c.GetDirectOrigin(), Header: c.GetDirectHeader(), Format: c.GetDirectFormat()})
		if err := sysdep.WriteFileAtomic(filepath.Join(d, directFile), db, 0o644, 0, 0); err != nil {
			return nil, sysdep.Errf(sysdep.CodeInternal, "write connector origin: %w", err)
		}
		keep[directFile] = true
	}
	if len(c.GetSealed()) > 0 {
		if err := sysdep.WriteFileAtomic(filepath.Join(d, connectors.SealedFile), c.GetSealed(), 0o400, 0, 0); err != nil {
			return nil, sysdep.Errf(sysdep.CodeInternal, "write sealed child: %w", err)
		}
		keep[connectors.SealedFile] = true
	}
	for _, f := range c.GetFiles() {
		if err := sysdep.WriteFileAtomic(filepath.Join(d, f.GetName()), f.GetValue(), 0o400, h.uid, h.gid); err != nil {
			return nil, sysdep.Errf(sysdep.CodeInternal, "write connector file: %w", err)
		}
		keep[f.GetName()] = true
	}
	if ghHosts != nil {
		if err := sysdep.WriteFileAtomic(filepath.Join(d, ghHostsFile), ghHosts, 0o400, h.uid, h.gid); err != nil {
			return nil, sysdep.Errf(sysdep.CodeInternal, "write gh login: %w", err)
		}
		keep[ghHostsFile] = true
	}
	env := map[string]string{}
	for _, e := range c.GetEnv() {
		env[e.GetName()] = e.GetValue()
	}
	eb, _ := json.Marshal(env)
	if err := sysdep.WriteFileAtomic(filepath.Join(d, envFile), eb, 0o400, h.uid, h.gid); err != nil {
		return nil, sysdep.Errf(sysdep.CodeInternal, "write connector env: %w", err)
	}
	ents, err := os.ReadDir(d)
	if err != nil {
		return nil, sysdep.Errf(sysdep.CodeInternal, "list connector directory: %w", err)
	}
	for _, de := range ents {
		if !keep[de.Name()] {
			if err := os.RemoveAll(filepath.Join(d, de.Name())); err != nil {
				return nil, sysdep.Errf(sysdep.CodeInternal, "remove connector file: %w", err)
			}
		}
	}
	var relayedPtr, hasMCPPtr *bool
	if c.Relayed != nil {
		v := c.GetRelayed()
		relayedPtr = &v
	}
	if c.HasMcp != nil {
		v := c.GetHasMcp()
		hasMCPPtr = &v
	}
	var scopes []string
	if len(c.GetScopes()) > 0 {
		scopes = append([]string(nil), c.GetScopes()...)
	}
	return &Entry{
		Name: c.GetName(), ID: c.GetConnectorId(), Kind: c.GetKind(), Transport: c.GetTransport(),
		Grant: c.GetGrant(), GrantExpires: c.GetGrantExpiresUnix(), State: c.GetState(), Scope: c.GetScope(),
		UpstreamMCP: c.GetUpstreamMcp(), DirectOrigin: c.GetDirectOrigin(), DirectHeader: c.GetDirectHeader(),
		DirectFormat: c.GetDirectFormat(), HasSealed: len(c.GetSealed()) > 0, EnvDefault: c.GetEnvDefault(),
		Title: c.GetTitle(), Method: connectors.Method(c.GetMethod()), Relayed: relayedPtr, HasMCP: hasMCPPtr,
		Scopes: scopes, Products: connectors.ProductSpecsFromDelivery(c),
		NarrowReadBase: c.GetNarrowReadBase(), NarrowEditBase: c.GetNarrowEditBase(),
	}, nil
}

// removeAbsent deletes the directory of every connector not in next.
func (h *Handler) removeAbsent(next map[string]*Entry) (int, error) {
	ents, err := os.ReadDir(h.Dir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, sysdep.Errf(sysdep.CodeInternal, "list connectors directory: %w", err)
	}
	n := 0
	for _, de := range ents {
		if !de.IsDir() || !connectors.ValidName(de.Name()) || next[de.Name()] != nil {
			continue
		}
		if err := os.RemoveAll(filepath.Join(h.Dir(), de.Name())); err != nil {
			return n, sysdep.Errf(sysdep.CodeInternal, "remove withdrawn connector: %w", err)
		}
		n++
	}
	return n, nil
}

// Restore reads the set back after a guestd restart (proposal §4.6): the
// files are on the tmpfs, so the listener answers as before, and dev's
// link to gh's hosts.yml still resolves. After a boot the tmpfs is empty,
// so a link into it dangles until the next push; it is removed here, and
// that push links it again if a delivery still carries `gh-user`.
func (h *Handler) Restore() {
	h.unlinkGhHosts(filepath.Join(h.ghConfigDir(), ghHostsFile), true)
	b, err := os.ReadFile(filepath.Join(h.Dir(), "mcp.json"))
	if err != nil {
		return
	}
	var gf connectors.GuestFile
	if json.Unmarshal(b, &gf) != nil {
		h.log.Warn("connectors file unreadable; waiting for the next push", "event", "write_connectors")
		return
	}
	set := map[string]*Entry{}
	for name, ge := range gf.Connectors {
		if !connectors.ValidName(name) {
			continue
		}
		ge = ge.Clone()
		e := &Entry{Name: name, ID: ge.ID, Kind: string(ge.Kind), Transport: string(ge.Transport), Grant: ge.Grant,
			State: ge.State, Scope: ge.Scope, UpstreamMCP: ge.UpstreamMCP, EnvDefault: ge.EnvDefault,
			Title: ge.Title, Method: ge.Method, Relayed: ge.Relayed, HasMCP: ge.HasMCP,
			Scopes: ge.Scopes, Products: ge.Products,
			NarrowReadBase: ge.NarrowReadBase, NarrowEditBase: ge.NarrowEditBase}
		if t, err := time.Parse(time.RFC3339, ge.GrantExpires); err == nil {
			e.GrantExpires = t.Unix()
		}
		if _, err := os.Stat(filepath.Join(h.Dir(), name, connectors.SealedFile)); err == nil {
			e.HasSealed = true
		}
		set[name] = e
	}
	// A direct connector's origin, header and format come back from
	// direct.json; hostd re-sends the set only at a start and on a change.
	for name, e := range set {
		if e.Transport != string(connectors.TransportDirect) {
			continue
		}
		var ds directSpec
		if b, err := os.ReadFile(filepath.Join(h.Dir(), name, directFile)); err == nil && json.Unmarshal(b, &ds) == nil {
			e.DirectOrigin, e.DirectHeader, e.DirectFormat = ds.Origin, ds.Header, ds.Format
		}
	}
	h.mu.Lock()
	h.set = set
	h.mu.Unlock()
	h.syncGitHubProxyCA()
	h.syncAzureProxyCA()
}

// lookup returns a copy of the named entry.
func (h *Handler) lookup(name string) (Entry, bool, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	e, ok := h.set[name]
	if !ok {
		return Entry{}, false, false
	}
	return *e, true, h.ended[name]
}

// sync renders the set into the agents' configs.
func (h *Handler) sync(ctx context.Context) {
	if h.Sync != nil {
		h.Sync(ctx)
		return
	}
	if h.run == nil {
		return
	}
	agents := renderedAgents(h.paths)
	if len(agents) == 0 {
		// No agent has started on this machine yet; agent-setup syncs
		// each one before its first start.
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := h.run.Run(ctx, sysdep.RunSpec{
		Argv:      append([]string{"repose-mcp", "sync"}, agents...),
		User:      "dev",
		Env:       sysdep.DevEnv(h.paths, "dev"),
		MaxOutput: 8 << 10,
	})
	switch {
	case err != nil:
		h.log.Warn("connectors not rendered for agents", "event", "write_connectors", "error_code", sysdep.CodeOf(err))
	case res.ExitCode != 0:
		h.log.Warn("connectors not rendered for agents", "event", "write_connectors", "exit_code", res.ExitCode)
	}
}

// renderedAgents are the agents `repose-mcp sync` has rendered for on this
// machine (mcpreg.RenderedAgents, read here without importing the agent
// side): the keys of ~dev/.repose/mcp/rendered.json's agents.
func renderedAgents(p sysdep.Paths) []string {
	b, err := os.ReadFile(filepath.Join(p.Home(), ".repose", "mcp", "rendered.json"))
	if err != nil {
		return nil
	}
	var rf struct {
		Agents map[string]json.RawMessage `json:"agents"`
	}
	if json.Unmarshal(b, &rf) != nil {
		return nil
	}
	known := map[string]bool{"claude": true, "codex": true, "gemini": true, "agy": true, "opencode": true, "pi": true}
	var out []string
	for a := range rf.Agents {
		if known[a] {
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return out
}

// CheckGrantAsk answers whether a `repose-ask --grant` may ask for
// connector at scope (DECISIONS I-1852): "" when it may, else the code
// repose-ask turns into exit 8. A connector the project may not use is
// not in the set the api pushes, so it reads as no such connector.
func (h *Handler) CheckGrantAsk(connector, scope string) string {
	e, ok, _ := h.lookup(connector)
	if !ok {
		return "no_such_connector"
	}
	if scope == "" {
		return ""
	}
	ge := e.guestEntry()
	if ge.KnowsScopes() && !ge.HasScope(scope) {
		return "invalid_scope"
	}
	return ""
}

// envDefault reports whether c's env joins the file BASH_ENV loads: the
// kind's env default's (ConnectorDelivery.env_default). An api from before
// that field sends env for the default alone and marks none, so a set
// with no delivery marked counts every delivery's env as the default's.
func envDefault(c *hostdv1.ConnectorDelivery, anyDefault bool) bool {
	return c.GetEnvDefault() || !anyDefault
}

// directSpec is direct.json.
type directSpec struct {
	Origin string `json:"origin"`
	Header string `json:"header"`
	Format string `json:"format"`
}
