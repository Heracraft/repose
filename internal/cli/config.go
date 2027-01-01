package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

const defaultAPIURL = "https://api.repose.run/v1"
const defaultLogtoIssuer = "https://accounts.herakraft.co" // the owner's Logto (DECISIONS I-84); /oidc is appended
// defaultLogtoClientID is the App ID Logto assigned to the `repose-cli`
// Native application. Logto identifies applications by this opaque id, not
// by name; "repose-cli" as client_id answered oidc.invalid_client at the
// M2 gate (DECISIONS I-99). Public, like the dashboard's PUBLIC_LOGTO_APP_ID.
const defaultLogtoClientID = "jccig5bb3i4d78bq4farv"

// apiResource is the audience an access token is asked for, and it keeps
// the old name on purpose. Logto identifies an API resource by this opaque
// string, not by where the api answers; every installed CLI sends it and
// every token already issued carries it, so changing it would lock out
// every release before this one until its user updated (DECISIONS I-1156).
const apiResource = "https://api.repose.herakraft.co"

// billingURL is where a plan is chosen or changed; the api's gate names
// the same page. Every line that names it uses this.
const billingURL = "https://repose.run/billing"

// Config is config.toml (docs/interfaces/cli-config.md).
type Config struct {
	APIURL string `toml:"api_url"`
	// "gateway" was here, read and never used; an old file that sets it
	// still loads, since unknown keys are ignored (DECISIONS I-242).
	// DefaultSize is the size of new projects (I-621). DefaultClass is
	// its old name, read for a release; default_size wins over it.
	DefaultSize  string `toml:"default_size"`
	DefaultClass string `toml:"default_class"`
	// DefaultGPU enables opt-in Apple Silicon GPU passthrough on new
	// machines (DECISIONS I-2808). Off by default.
	DefaultGPU   bool   `toml:"default_gpu"`
	DefaultAgent string `toml:"default_agent"`
	// Editor is what `repose code` opens when neither --editor nor
	// $REPOSE_EDITOR names one: code, cursor, zed or claude (I-622, I-1606).
	Editor string `toml:"editor"`
	// DefaultMultiplexer is the multiplexer of projects `run` creates,
	// tmux or herdr; empty lets the CLI pick (DECISIONS I-502).
	DefaultMultiplexer string `toml:"default_multiplexer"`
	// SyncExclude is sync.exclude. TOML spells that as a [sync] table
	// with an exclude key (Sync, merged in by loadConfig); the quoted
	// top-level key "sync.exclude" is what this tag matched before and
	// still works (DECISIONS I-241).
	SyncExclude []string `toml:"sync.exclude"`
	Sync        struct {
		Exclude []string `toml:"exclude"`
	} `toml:"sync"`
	LogtoIssuer string `toml:"logto_issuer"`
	// LogtoClientID overrides the built-in App ID for a different Logto
	// (staging, a fork). Public.
	LogtoClientID string `toml:"logto_client_id"`
	// Logins is the [logins] table: which of the laptop's logins `run`
	// leaves on the laptop (logins.go, DECISIONS I-422).
	Logins LoginsConfig `toml:"logins"`
	// MCP is the [mcp] table: forward lists the laptop's MCP servers
	// forwarded whenever you're attached (`repose mcp forward`, DECISIONS
	// I-557).
	MCP MCPConfig `toml:"mcp"`
	// Forward is the [forward] table: reverse lists the laptop's ports
	// lent to the machine's localhost whenever you're attached
	// (DECISIONS I-1104).
	Forward ForwardConfig `toml:"forward"`
	// Projects holds per-project tables, keyed by the project's name:
	// [projects.NAME.logins] replaces [logins] for that project, and
	// [projects.NAME.mcp] forward and [projects.NAME.forward] reverse
	// add to [mcp] forward and [forward] reverse.
	Projects map[string]ProjectConfig `toml:"projects"`

	// warnings are the file's keys and values repose does not read, one
	// sentence each, which newEnv prints once on stderr (DECISIONS
	// I-2074). The file still loads: a key a newer CLI added must not
	// stop an older one.
	warnings []string
}

// MCPConfig is an [mcp] table.
type MCPConfig struct {
	Forward []string `toml:"forward"`
}

// ForwardConfig is a [forward] table. Reverse is read as written, a
// list of numbers and "MACHINE:LAPTOP" strings mixed; loadConfig refuses
// the file when an entry is not one of those or not a port that may be
// lent (reverse.go).
type ForwardConfig struct {
	Reverse []any `toml:"reverse"`
}

// LoginsConfig is a [logins] table. Skip is nil when the table does not
// set it, and empty when it says to copy everything: a project's
// `skip = []` overrides a global list.
type LoginsConfig struct {
	Skip *[]string `toml:"skip"`
}

// ProjectConfig is one [projects.NAME] table.
type ProjectConfig struct {
	GPU     *bool         `toml:"gpu"`
	Logins  LoginsConfig  `toml:"logins"`
	MCP     MCPConfig     `toml:"mcp"`
	Forward ForwardConfig `toml:"forward"`
}

// projectGPU returns whether new machines for slug opt into Apple Silicon GPU
// from config.toml ([projects.NAME] gpu overrides default_gpu, DECISIONS I-2808).
func (c Config) projectGPU(slug string) bool {
	if p, ok := c.Projects[slug]; ok && p.GPU != nil {
		return *p.GPU
	}
	return c.DefaultGPU
}

// mcpForward is what the session helper forwards for the project named
// slug: [mcp] forward, then [projects.NAME.mcp] forward, each name once.
func (c Config) mcpForward(slug string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range append(append([]string{}, c.MCP.Forward...), c.Projects[slug].MCP.Forward...) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// forwardReverse is what the session helper lends for the project named
// slug: [forward] reverse, then [projects.NAME.forward] reverse, each
// machine port once, as mcpForward merges the MCP lists. The entries
// are known good: loadConfig refused the file otherwise.
func (c Config) forwardReverse(slug string) []reverseForward {
	raw := append(append([]any{}, c.Forward.Reverse...), c.Projects[slug].Forward.Reverse...)
	rs, _ := parseReverseList("forward.reverse", raw)
	return rs
}

func defaultConfig() Config {
	return Config{
		APIURL:        defaultAPIURL,
		DefaultClass:  "large",
		DefaultAgent:  "claude",
		LogtoIssuer:   defaultLogtoIssuer,
		LogtoClientID: defaultLogtoClientID,
	}
}

func configPath(dir string) string { return filepath.Join(dir, "config.toml") }

func loadConfig(dir string) (Config, error) {
	cfg := defaultConfig()
	b, err := os.ReadFile(configPath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	md, err := toml.Decode(string(b), &cfg)
	if err != nil {
		return cfg, exitf(ExitUsage, "%s: %v", configPath(dir), err)
	}
	cfg.warnings = configWarnings(configPath(dir), md, cfg)
	if cfg.APIURL == "" {
		cfg.APIURL = defaultAPIURL
	}
	cfg.SyncExclude = append(cfg.SyncExclude, cfg.Sync.Exclude...)
	if cfg.DefaultSize != "" {
		cfg.DefaultClass = cfg.DefaultSize
	}
	if cfg.LogtoIssuer == "" {
		cfg.LogtoIssuer = defaultLogtoIssuer
	}
	if cfg.LogtoClientID == "" {
		cfg.LogtoClientID = defaultLogtoClientID
	}
	// As default_multiplexer below. Without it an unknown size went
	// straight into the create request and came back as an api refusal
	// naming a value the user never typed on that command, once per
	// machine, for as long as the file said it (I-922).
	if cfg.DefaultClass != "" {
		if _, ok := classSpecs[cfg.DefaultClass]; !ok {
			key := "default_size"
			if cfg.DefaultSize == "" {
				key = "default_class"
			}
			return cfg, exitf(ExitUsage, "%s: %s is %q; it takes %s", configPath(dir), key, cfg.DefaultClass, classList())
		}
	}
	if cfg.DefaultMultiplexer != "" && !validMultiplexer(cfg.DefaultMultiplexer) {
		return cfg, exitf(ExitUsage, "%s: default_multiplexer is %q; it takes %s", configPath(dir), cfg.DefaultMultiplexer, strings.Join(multiplexerNames, " or "))
	}
	// A refused reverse forward fails the load, so every command exits 2
	// naming the file: one dropped in silence would read as a broken
	// forward, which is why the Windows line exists (I-1104).
	if _, msg := parseReverseList("forward.reverse", cfg.Forward.Reverse); msg != "" {
		return cfg, exitf(ExitUsage, "%s: %s", configPath(dir), msg)
	}
	names := make([]string, 0, len(cfg.Projects))
	for name := range cfg.Projects {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		key := "projects." + name + ".forward.reverse"
		if _, msg := parseReverseList(key, cfg.Projects[name].Forward.Reverse); msg != "" {
			return cfg, exitf(ExitUsage, "%s: %s", configPath(dir), msg)
		}
		merged := append(append([]any{}, cfg.Forward.Reverse...), cfg.Projects[name].Forward.Reverse...)
		if _, msg := parseReverseList(key, merged); msg != "" {
			return cfg, exitf(ExitUsage, "%s: %s", configPath(dir), msg)
		}
	}
	return cfg, nil
}

// retiredConfigKeys were read by an earlier CLI and are left alone
// without a word: "gateway" was read and never used (DECISIONS I-242),
// and "remote_control" turned on Claude Code's Remote Control until that
// left repose (I-2614). An earlier CLI's carry marker for that switch,
// `remote-control` in the guest's ~/.repose/carry, is read by nothing.
var retiredConfigKeys = map[string]bool{"gateway": true, "remote_control": true}

// retiredConfigKey reports whether k is a key an earlier CLI read: one of
// retiredConfigKeys at the top level, or `remote_control` in a
// [projects.NAME] table, where that key also lived (I-1136).
func retiredConfigKey(k toml.Key) bool {
	switch {
	case len(k) == 1:
		return retiredConfigKeys[k[0]]
	case len(k) == 3 && k[0] == "projects":
		return k[2] == "remote_control"
	}
	return false
}

// configWarnings names each key of config.toml that repose does not read
// (a typo such as defualt_size) and a default_agent it does not know.
func configWarnings(path string, md toml.MetaData, cfg Config) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range md.Undecoded() {
		// A table repose does not know is named once, not with each key
		// in it.
		name := k.String()
		if len(k) > 1 && !isKnownConfigTable(k[0]) {
			name = k[0]
		}
		if seen[name] || retiredConfigKey(k) {
			continue
		}
		seen[name] = true
		out = append(out, fmt.Sprintf("%s: repose doesn't read %s, so it changes nothing.", path, name))
	}
	if a := cfg.DefaultAgent; a != "" && !isAgent(a) {
		// run leaves an unknown agent out of the create request, so the
		// project gets the api's default (run.go, I-241).
		out = append(out, fmt.Sprintf("%s: default_agent is %q, which repose ignores; it takes %s.", path, a, orList(agentNames)))
	}
	// An unknown editor is refused where it is used, by `repose code`.
	return out
}

// isKnownConfigTable reports whether name is one of config.toml's tables.
func isKnownConfigTable(name string) bool {
	switch name {
	case "sync", "logins", "mcp", "forward", "projects":
		return true
	}
	return false
}

// orList is "a, b or c".
func orList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// configWarned keeps the warnings to one print per run, however often
// the file is read.
var configWarned sync.Once

// warnConfig prints cfg's warnings on w, once per run.
func warnConfig(w io.Writer, cfg Config) {
	if len(cfg.warnings) == 0 {
		return
	}
	configWarned.Do(func() {
		for _, s := range cfg.warnings {
			_, _ = fmt.Fprintln(w, "warning: "+s)
		}
	})
}

// Credentials is credentials.json. On macOS the refresh token lives in the
// keychain and this file holds only the issuer; RefreshToken is empty on
// disk there (07-cli.md §9: "cat credentials.json on macOS shows no
// refresh token").
type Credentials struct {
	RefreshToken string    `json:"refresh_token,omitempty"`
	AccessToken  string    `json:"access_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
	LogtoIssuer  string    `json:"logto_issuer"`
	// LogtoClientID is the client_id the refresh token was issued to, so a
	// refresh needs no config. Empty in files written before v0.1.1: the
	// token source falls back to the built-in id.
	LogtoClientID string `json:"logto_client_id,omitempty"`
}

// clientIDOrDefault returns the credentials' client id, or the built-in one
// for credentials written before the field existed.
func (c Credentials) clientIDOrDefault() string {
	if c.LogtoClientID != "" {
		return c.LogtoClientID
	}
	return defaultLogtoClientID
}

func credentialsPath(dir string) string { return filepath.Join(dir, "credentials.json") }

func loadCredentials(dir string) (Credentials, bool, error) {
	b, err := os.ReadFile(credentialsPath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return Credentials{}, false, nil
		}
		return Credentials{}, false, err
	}
	// A file that is not JSON, or names no login server, is no login: no
	// token in it can be used or renewed. Every command then says "Not
	// logged in" (exit 3), `repose login` writes a good one over it, and
	// `repose logout --purge` removes it (DECISIONS I-2074).
	var c Credentials
	if err := json.Unmarshal(b, &c); err != nil || c.LogtoIssuer == "" {
		return Credentials{}, false, nil
	}
	if c.RefreshToken == "" {
		if tok, ok := keychainGet(c.LogtoIssuer); ok {
			c.RefreshToken = tok
		}
	}
	return c, true, nil
}

func saveCredentials(dir string, c Credentials) error {
	onDisk := c
	if keychainAvailable() {
		if err := keychainSet(c.LogtoIssuer, c.RefreshToken); err != nil {
			return err
		}
		onDisk.RefreshToken = ""
	}
	b, err := json.MarshalIndent(onDisk, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(credentialsPath(dir), b, 0o600)
}

func deleteCredentials(dir string) error {
	if keychainAvailable() {
		if c, ok, _ := loadCredentials(dir); ok {
			_ = keychainDelete(c.LogtoIssuer)
		}
	}
	err := os.Remove(credentialsPath(dir))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ProjectsCache is projects.json: a local cache of (user, remote) -> project
// and directory -> project for projects named on run, regenerable from GET
// /projects.
type ProjectsCache struct {
	ByRemote map[string]CachedProject `json:"-"` // top-level keys, merged into MarshalJSON
	ByDir    map[string]string        `json:"by_dir"`
	// Checkouts maps a laptop folder `repose run --on` added to a machine
	// to that machine and the checkout's name there (DECISIONS I-480).
	// Such a folder is never in ByDir: a CLI from before I-480 does not
	// read this key, finds nothing for the folder, and makes it a machine
	// of its own instead of syncing it over the machine's checkout.
	Checkouts map[string]CachedCheckout `json:"checkouts,omitempty"`
	// Folders maps each laptop folder whose `repose` remote the CLI
	// pointed at a machine to that machine's project id (DECISIONS
	// I-638), so `status` run elsewhere counts there, and `stop -w`
	// fetches there before it removes a worktree. Never read to pick a project: resolve does not see it.
	Folders map[string]string `json:"folders,omitempty"`

	// base is the file as this process loaded it. A save applies only what
	// this process changed since (added, updated, removed) to the file as it
	// is on disk then, under a lock, so concurrent `repose run`s in
	// different directories merge instead of the last writer erasing the
	// others' entries.
	base *ProjectsCache
}

// CachedCheckout is one entry of ProjectsCache.Checkouts.
type CachedCheckout struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"checkout"`
}

// CachedProject is one entry of ProjectsCache.ByRemote.
type CachedProject struct {
	ProjectID string `json:"project_id"`
	Slug      string `json:"slug"`
	Name      string `json:"name"`
}

func newProjectsCache() ProjectsCache {
	return ProjectsCache{ByRemote: map[string]CachedProject{}, ByDir: map[string]string{}, Checkouts: map[string]CachedCheckout{}, Folders: map[string]string{}}
}

func projectsPath(dir string) string { return filepath.Join(dir, "projects.json") }

func (c ProjectsCache) MarshalJSON() ([]byte, error) {
	m := map[string]any{"by_dir": c.ByDir}
	if len(c.Checkouts) > 0 {
		m["checkouts"] = c.Checkouts
	}
	if len(c.Folders) > 0 {
		m["folders"] = c.Folders
	}
	for k, v := range c.ByRemote {
		m[k] = v
	}
	return json.Marshal(m)
}

func (c *ProjectsCache) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*c = newProjectsCache()
	for k, v := range raw {
		if k == "by_dir" {
			if err := json.Unmarshal(v, &c.ByDir); err != nil {
				return err
			}
			continue
		}
		if k == "checkouts" {
			// A CLI from before I-480 reads this key as a remote and writes
			// it back as one ({"project_id": "", ...}); that, or anything
			// else unreadable, is no checkouts rather than an unreadable
			// cache.
			if err := json.Unmarshal(v, &c.Checkouts); err != nil || c.Checkouts == nil {
				c.Checkouts = map[string]CachedCheckout{}
			}
			continue
		}
		if k == "folders" {
			// Like checkouts: an older CLI writes it back as a remote,
			// which reads as no folders.
			if err := json.Unmarshal(v, &c.Folders); err != nil || c.Folders == nil {
				c.Folders = map[string]string{}
			}
			continue
		}
		var p CachedProject
		if err := json.Unmarshal(v, &p); err != nil {
			return err
		}
		c.ByRemote[k] = p
	}
	return nil
}

func loadProjectsCache(dir string) (ProjectsCache, error) {
	b, err := os.ReadFile(projectsPath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return newProjectsCache(), nil
		}
		return newProjectsCache(), err
	}
	c := newProjectsCache()
	if err := json.Unmarshal(b, &c); err != nil {
		return newProjectsCache(), err
	}
	snap := c.clone()
	c.base = &snap
	return c, nil
}

func (c ProjectsCache) clone() ProjectsCache {
	out := newProjectsCache()
	for k, v := range c.ByRemote {
		out.ByRemote[k] = v
	}
	for k, v := range c.ByDir {
		out.ByDir[k] = v
	}
	for k, v := range c.Checkouts {
		out.Checkouts[k] = v
	}
	for k, v := range c.Folders {
		out.Folders[k] = v
	}
	return out
}

// mergeInto applies c's changes relative to its base onto disk.
func (c ProjectsCache) mergeInto(disk ProjectsCache) ProjectsCache {
	base := newProjectsCache()
	if c.base != nil {
		base = *c.base
	}
	for k, v := range c.ByRemote {
		if old, ok := base.ByRemote[k]; !ok || old != v {
			disk.ByRemote[k] = v
		}
	}
	for k := range base.ByRemote {
		if _, ok := c.ByRemote[k]; !ok {
			delete(disk.ByRemote, k)
		}
	}
	for k, v := range c.ByDir {
		if old, ok := base.ByDir[k]; !ok || old != v {
			disk.ByDir[k] = v
		}
	}
	for k := range base.ByDir {
		if _, ok := c.ByDir[k]; !ok {
			delete(disk.ByDir, k)
		}
	}
	for k, v := range c.Checkouts {
		if old, ok := base.Checkouts[k]; !ok || old != v {
			disk.Checkouts[k] = v
		}
	}
	for k := range base.Checkouts {
		if _, ok := c.Checkouts[k]; !ok {
			delete(disk.Checkouts, k)
		}
	}
	for k, v := range c.Folders {
		if old, ok := base.Folders[k]; !ok || old != v {
			disk.Folders[k] = v
		}
	}
	for k := range base.Folders {
		if _, ok := c.Folders[k]; !ok {
			delete(disk.Folders, k)
		}
	}
	return disk
}

func saveProjectsCache(dir string, c ProjectsCache) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(projectsPath(dir) + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := loadProjectsCache(dir)
	if err != nil {
		// An unreadable file is replaced by this process's view, as before.
		disk = newProjectsCache()
	}
	merged := c.mergeInto(disk)
	b, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(projectsPath(dir), b, 0o600)
}
