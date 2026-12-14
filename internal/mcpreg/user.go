package mcpreg

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// UserVersion is the version of ~/.repose/mcp/user.json this base reads and writes.
const UserVersion = 1

var (
	// ErrInvalidSpec reports a malformed user MCP server specification.
	ErrInvalidSpec = errors.New("invalid MCP server configuration")
	// ErrRawSecret reports an attempt to store a literal secret value instead of a ${SECRET_NAME} reference.
	ErrRawSecret = errors.New("raw secret values are not allowed; reference a Repose secret as ${SECRET_NAME}")
	// ErrProtectedServer reports an attempt to overwrite or delete a Repose-managed connector or built-in server.
	ErrProtectedServer = errors.New("cannot modify a Repose-managed connector or built-in server")
	// ErrNotFound reports a missing user-configured MCP server.
	ErrNotFound = errors.New("user MCP server not found")
)

// userReserved adds repose-mcp subcommands beyond Reserved so user-defined
// server names never collide with CLI verbs.
var userReserved = map[string]bool{
	"add":            true,
	"remove":         true,
	"enable":         true,
	"disable":        true,
	"list":           true,
	"connector":      true,
	"git-credential": true,
}

var (
	envKeyRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	strictRefRe = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)
	authRefRe   = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9_-]{0,31}\s+)?\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)
	rawPrefixRe = regexp.MustCompile(`^(?:sk-[A-Za-z0-9_-]{8,}|sk_(?:live|test)_[A-Za-z0-9]{8,}|ghp_[A-Za-z0-9]{10,}|gho_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|glpat-[A-Za-z0-9_-]{10,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{20,}|AKIA[0-9A-Z]{16})$`)
)

// UserConfig is ~/.repose/mcp/user.json, the single guest-side store for
// user-configured MCP servers synced across all six harnesses (DECISIONS I-2333).
type UserConfig struct {
	Version int               `json:"version"`
	Servers map[string]Server `json:"servers,omitempty"`
}

// UserServerSpec is the validated definition of a user-configured MCP server.
// Secret values are never accepted or stored here; credentials always use
// ${SECRET_NAME} references resolved from /run/repose/secrets at runtime.
type UserServerSpec struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"` // "http" | "sse" | "stdio"
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Enabled   bool              `json:"enabled"`
}

// UserFile is ~/.repose/mcp/user.json.
func (p Paths) UserFile() string { return filepath.Join(p.Dir(), "user.json") }

// ValidateUserServerSpec validates spec and enforces the security invariant
// that no raw secret values are written into ~/.repose/mcp/user.json or any
// harness configuration.
func ValidateUserServerSpec(spec UserServerSpec) (UserServerSpec, error) {
	out := UserServerSpec{
		Name:      strings.TrimSpace(spec.Name),
		Transport: strings.ToLower(strings.TrimSpace(spec.Transport)),
		URL:       strings.TrimSpace(spec.URL),
		Command:   strings.TrimSpace(spec.Command),
		Enabled:   spec.Enabled,
	}
	if !ValidName(out.Name) || Reserved[out.Name] || userReserved[out.Name] {
		return UserServerSpec{}, fmt.Errorf("%w: name %q must be 1-64 letters, digits, underscores, or hyphens and not a reserved word", ErrInvalidSpec, out.Name)
	}
	switch out.Transport {
	case "http", "sse":
		if out.URL == "" {
			return UserServerSpec{}, fmt.Errorf("%w: URL is required for %s servers", ErrInvalidSpec, out.Transport)
		}
		if hasControlChar(out.URL) {
			return UserServerSpec{}, fmt.Errorf("%w: URL must not contain control characters", ErrInvalidSpec)
		}
		if err := validateRefsInString(out.URL); err != nil {
			return UserServerSpec{}, err
		}
		// Parse URL with placeholder substitutions for any ${SECRET_NAME} segments.
		parseable := strictRefRe.ReplaceAllString(out.URL, "placeholder")
		u, err := url.Parse(parseable)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return UserServerSpec{}, fmt.Errorf("%w: URL must be an http:// or https:// address with a host", ErrInvalidSpec)
		}
		if u.User != nil {
			return UserServerSpec{}, fmt.Errorf("%w: URL credentials must not be embedded directly", ErrRawSecret)
		}
		if err := validateURLQuerySecrets(out.URL); err != nil {
			return UserServerSpec{}, err
		}
		if len(spec.Headers) > 0 {
			out.Headers = make(map[string]string, len(spec.Headers))
			for rawK, rawV := range spec.Headers {
				k := strings.TrimSpace(rawK)
				v := strings.TrimSpace(rawV)
				if k == "" {
					return UserServerSpec{}, fmt.Errorf("%w: header name must not be empty", ErrInvalidSpec)
				}
				if hasControlChar(k) || hasControlChar(v) {
					return UserServerSpec{}, fmt.Errorf("%w: header %q must not contain control characters", ErrInvalidSpec, k)
				}
				if err := validateRefsInString(v); err != nil {
					return UserServerSpec{}, fmt.Errorf("%w: header %q: %v", ErrInvalidSpec, k, err)
				}
				if strings.EqualFold(k, "authorization") && v != "" && !authRefRe.MatchString(v) {
					return UserServerSpec{}, fmt.Errorf("%w: Authorization header must reference a Repose secret like Bearer ${SECRET_NAME}", ErrRawSecret)
				}
				if looksLikeSecretKey(k) && v != "" && (!hasSecretRef(v) || hasNonTrivialLiteralOutsideRefs(v)) {
					return UserServerSpec{}, fmt.Errorf("%w: header %q must reference a Repose secret as ${SECRET_NAME}", ErrRawSecret, k)
				}
				if hasRawTokenOutsideRefs(v) {
					return UserServerSpec{}, fmt.Errorf("%w: header %q looks like a literal token", ErrRawSecret, k)
				}
				out.Headers[k] = v
			}
		}
		out.Command = ""
		out.Args = nil
		out.Env = nil
	case "stdio":
		if out.Command == "" {
			return UserServerSpec{}, fmt.Errorf("%w: command is required for stdio servers", ErrInvalidSpec)
		}
		if hasControlChar(out.Command) {
			return UserServerSpec{}, fmt.Errorf("%w: command must not contain control characters", ErrInvalidSpec)
		}
		if err := validateRefsInString(out.Command); err != nil {
			return UserServerSpec{}, err
		}
		if len(spec.Args) > 0 {
			out.Args = make([]string, 0, len(spec.Args))
			for _, a := range spec.Args {
				if hasControlChar(a) {
					return UserServerSpec{}, fmt.Errorf("%w: arguments must not contain control characters", ErrInvalidSpec)
				}
				if err := validateRefsInString(a); err != nil {
					return UserServerSpec{}, err
				}
				if hasRawTokenOutsideRefs(a) {
					return UserServerSpec{}, fmt.Errorf("%w: command arguments must not contain literal tokens", ErrRawSecret)
				}
				out.Args = append(out.Args, a)
			}
		}
		if len(spec.Env) > 0 {
			out.Env = make(map[string]string, len(spec.Env))
			for rawK, rawV := range spec.Env {
				k := strings.TrimSpace(rawK)
				v := strings.TrimSpace(rawV)
				if !envKeyRe.MatchString(k) {
					return UserServerSpec{}, fmt.Errorf("%w: env variable name %q must match [A-Za-z_][A-Za-z0-9_]*", ErrInvalidSpec, k)
				}
				if hasControlChar(v) {
					return UserServerSpec{}, fmt.Errorf("%w: env value for %q must not contain control characters", ErrInvalidSpec, k)
				}
				if err := validateRefsInString(v); err != nil {
					return UserServerSpec{}, fmt.Errorf("%w: env %q: %v", ErrInvalidSpec, k, err)
				}
				if looksLikeSecretKey(k) && v != "" && (!hasSecretRef(v) || hasNonTrivialLiteralOutsideRefs(v)) {
					return UserServerSpec{}, fmt.Errorf("%w: env %q must reference a Repose secret as ${SECRET_NAME}", ErrRawSecret, k)
				}
				if hasRawTokenOutsideRefs(v) {
					return UserServerSpec{}, fmt.Errorf("%w: env %q looks like a literal token", ErrRawSecret, k)
				}
				out.Env[k] = v
			}
		}
		out.URL = ""
		out.Headers = nil
	default:
		return UserServerSpec{}, fmt.Errorf("%w: transport must be http, sse, or stdio", ErrInvalidSpec)
	}
	return out, nil
}

// ToServer converts spec into the canonical registry Server shape stored in user.json.
func (spec UserServerSpec) ToServer() Server {
	s := Server{"type": spec.Transport}
	switch spec.Transport {
	case "http", "sse":
		s["url"] = spec.URL
		if len(spec.Headers) > 0 {
			s["headers"] = anyMap(spec.Headers)
		}
	case "stdio":
		s["command"] = spec.Command
		if len(spec.Args) > 0 {
			s["args"] = anyStrings(spec.Args)
		}
		if len(spec.Env) > 0 {
			s["env"] = anyMap(spec.Env)
		}
	}
	if !spec.Enabled {
		s["disabled"] = true
	}
	return s
}

// ServerToUserSpec converts a stored Server entry back into a UserServerSpec.
func ServerToUserSpec(name string, s Server) UserServerSpec {
	t := transport(s)
	spec := UserServerSpec{
		Name:      name,
		Transport: t,
		Enabled:   !disabled(s),
	}
	switch t {
	case "http", "sse":
		spec.URL = str(s, "url")
		if h := strMap(s["headers"]); len(h) > 0 {
			spec.Headers = h
		}
	default:
		spec.Transport = "stdio"
		spec.Command = str(s, "command")
		if args := strs(s["args"]); len(args) > 0 {
			spec.Args = args
		}
		if env := strMap(s["env"]); len(env) > 0 {
			spec.Env = env
		}
	}
	return spec
}

// ListUserServers reads ~/.repose/mcp/user.json and returns all configured
// user MCP servers sorted by name.
func ListUserServers(p Paths) ([]UserServerSpec, error) {
	var cfg UserConfig
	if err := readJSON(p.UserFile(), &cfg); err != nil {
		return nil, err
	}
	if cfg.Version > UserVersion {
		return nil, fmt.Errorf("~/.repose/mcp/user.json is version %d, newer than this base reads", cfg.Version)
	}
	names := sortedKeys(cfg.Servers)
	out := make([]UserServerSpec, 0, len(names))
	for _, name := range names {
		if !ValidName(name) {
			continue
		}
		out = append(out, ServerToUserSpec(name, cfg.Servers[name]))
	}
	return out, nil
}

// UpsertUserServer validates spec, refuses overwriting any Repose-managed
// connector or platform server, writes ~/.repose/mcp/user.json, and syncs
// all six harnesses atomically under ~/.repose/mcp/.lock.
func UpsertUserServer(p Paths, spec UserServerSpec, stderr io.Writer) error {
	clean, err := ValidateUserServerSpec(spec)
	if err != nil {
		return err
	}
	warn := func(s string) {
		if stderr != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", s)
		}
	}
	return withSyncLock(p, warn, func() (bool, error) {
		reg := Load(p)
		if isProtectedName(reg, clean.Name) {
			return false, fmt.Errorf("%w: %s", ErrProtectedServer, clean.Name)
		}
		var cfg UserConfig
		if err := readJSON(p.UserFile(), &cfg); err != nil {
			return false, fmt.Errorf("cannot read ~/.repose/mcp/user.json: %w", err)
		}
		if cfg.Version > UserVersion {
			return false, fmt.Errorf("~/.repose/mcp/user.json is version %d, newer than this base reads", cfg.Version)
		}
		cfg.Version = UserVersion
		if cfg.Servers == nil {
			cfg.Servers = map[string]Server{}
		}
		cfg.Servers[clean.Name] = clean.ToServer()
		if err := writeJSONFile(p.UserFile(), cfg); err != nil {
			return false, fmt.Errorf("cannot write ~/.repose/mcp/user.json: %w", err)
		}
		return syncHoldingLock(p, Agents, warn), nil
	})
}

// RemoveUserServer removes a user-configured MCP server from
// ~/.repose/mcp/user.json and syncs all six harnesses so it is removed from
// every harness config where Repose wrote it. Repose-managed connectors and
// built-in platform servers are refused with ErrProtectedServer.
func RemoveUserServer(p Paths, name string, stderr io.Writer) error {
	name = strings.TrimSpace(name)
	if !ValidName(name) {
		return fmt.Errorf("%w: invalid server name %q", ErrInvalidSpec, name)
	}
	warn := func(s string) {
		if stderr != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", s)
		}
	}
	return withSyncLock(p, warn, func() (bool, error) {
		reg := Load(p)
		var cfg UserConfig
		if err := readJSON(p.UserFile(), &cfg); err != nil {
			return false, fmt.Errorf("cannot read ~/.repose/mcp/user.json: %w", err)
		}
		if _, exists := cfg.Servers[name]; !exists {
			if isProtectedName(reg, name) {
				return false, fmt.Errorf("%w: %s", ErrProtectedServer, name)
			}
			return false, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		delete(cfg.Servers, name)
		cfg.Version = UserVersion
		if err := writeJSONFile(p.UserFile(), cfg); err != nil {
			return false, fmt.Errorf("cannot write ~/.repose/mcp/user.json: %w", err)
		}
		return syncHoldingLock(p, Agents, warn), nil
	})
}

// SetUserServerEnabled toggles a user-configured MCP server on or off and
// syncs all six harnesses immediately.
func SetUserServerEnabled(p Paths, name string, enabled bool, stderr io.Writer) error {
	name = strings.TrimSpace(name)
	if !ValidName(name) {
		return fmt.Errorf("%w: invalid server name %q", ErrInvalidSpec, name)
	}
	warn := func(s string) {
		if stderr != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", s)
		}
	}
	return withSyncLock(p, warn, func() (bool, error) {
		var cfg UserConfig
		if err := readJSON(p.UserFile(), &cfg); err != nil {
			return false, fmt.Errorf("cannot read ~/.repose/mcp/user.json: %w", err)
		}
		srv, exists := cfg.Servers[name]
		if !exists {
			reg := Load(p)
			if isProtectedName(reg, name) {
				return false, fmt.Errorf("%w: %s", ErrProtectedServer, name)
			}
			return false, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		if enabled {
			delete(srv, "disabled")
		} else {
			srv["disabled"] = true
		}
		cfg.Servers[name] = srv
		cfg.Version = UserVersion
		if err := writeJSONFile(p.UserFile(), cfg); err != nil {
			return false, fmt.Errorf("cannot write ~/.repose/mcp/user.json: %w", err)
		}
		return syncHoldingLock(p, Agents, warn), nil
	})
}

// AvailableSecrets returns the sorted secret NAMES present in secretsDir.
// It inspects filenames only and never reads secret file contents.
func AvailableSecrets(secretsDir string) []string {
	if secretsDir == "" {
		return []string{}
	}
	ents, err := os.ReadDir(secretsDir)
	if err != nil {
		return []string{}
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !envKeyRe.MatchString(name) {
			continue
		}
		// Skip internal sshd material names.
		switch name {
		case "ssh_host_ed25519_key", "user_ca":
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func isProtectedName(reg *Registry, name string) bool {
	if reg == nil {
		return false
	}
	if _, ok := reg.Platform.MCPServers[name]; ok {
		return true
	}
	if _, ok := reg.Forward[name]; ok {
		return true
	}
	if _, ok := reg.Connectors[name]; ok {
		return true
	}
	if _, ok := reg.NoMCP[name]; ok {
		return true
	}
	return false
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func hasSecretRef(s string) bool {
	return strictRefRe.MatchString(s)
}

func validateRefsInString(s string) error {
	if !strings.Contains(s, "${") {
		return nil
	}
	// Only strict ${SECRET_NAME} references are permitted; ${NAME:-default} is
	// disallowed so literal secrets cannot be smuggled in default values.
	rest := strictRefRe.ReplaceAllString(s, "")
	if strings.Contains(rest, "${") {
		return fmt.Errorf("%w: secret references must use strict ${SECRET_NAME} syntax without defaults", ErrInvalidSpec)
	}
	return nil
}

func validateURLQuerySecrets(rawURL string) error {
	// Split fragment first so query parsing only sees query params.
	base, frag, hasFrag := strings.Cut(rawURL, "#")
	if hasFrag && hasRawTokenOutsideRefs(frag) {
		return fmt.Errorf("%w: URL fragment looks like a literal token", ErrRawSecret)
	}
	_, rawQuery, hasQuery := strings.Cut(base, "?")
	if !hasQuery || rawQuery == "" {
		return nil
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return fmt.Errorf("%w: invalid URL query string", ErrInvalidSpec)
	}
	for k, vals := range q {
		for _, v := range vals {
			if looksLikeSecretKey(k) && v != "" && (!hasSecretRef(v) || hasNonTrivialLiteralOutsideRefs(v)) {
				return fmt.Errorf("%w: URL query parameter %q must reference a Repose secret as ${SECRET_NAME}", ErrRawSecret, k)
			}
			if hasRawTokenOutsideRefs(v) {
				return fmt.Errorf("%w: URL query parameter %q looks like a literal token", ErrRawSecret, k)
			}
		}
	}
	return nil
}

func looksLikeSecretKey(k string) bool {
	l := strings.ToLower(k)
	for _, tok := range []string{"token", "secret", "password", "passwd", "credential", "cookie", "api_key", "apikey", "api-key", "auth"} {
		if strings.Contains(l, tok) {
			return true
		}
	}
	return strings.HasSuffix(l, "_key") || strings.HasSuffix(l, "-key")
}

// hasRawTokenOutsideRefs checks non-ref portions of v (after stripping strict
// ${SECRET_NAME} placeholders) so mixing a literal token with a ${REF} cannot
// bypass raw-secret detection.
func hasRawTokenOutsideRefs(v string) bool {
	stripped := strings.TrimSpace(strictRefRe.ReplaceAllString(v, " "))
	if stripped == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(stripped), "bearer ") {
		if strings.TrimSpace(stripped[len("bearer "):]) != "" {
			return true
		}
	}
	for _, tok := range strings.Fields(stripped) {
		if rawPrefixRe.MatchString(tok) {
			return true
		}
	}
	return false
}

// hasNonTrivialLiteralOutsideRefs reports whether a secret-named header, env
// var, or query value carries literal credential text alongside a ${REF}
// (allowing only a single standard auth scheme prefix like "Bearer").
func hasNonTrivialLiteralOutsideRefs(v string) bool {
	stripped := strings.TrimSpace(strictRefRe.ReplaceAllString(v, ""))
	if stripped == "" {
		return false
	}
	switch strings.ToLower(stripped) {
	case "bearer", "token", "basic", "apikey":
		return false
	}
	return true
}
