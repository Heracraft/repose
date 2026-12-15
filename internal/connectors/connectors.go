// Package connectors holds what every part of repose agrees on about a
// connector (DECISIONS I-1834): one provider account connected once to a
// repose account, used by a project's machine under a grant. It has the
// kinds, scopes, transports and states, the name rule, the plain errors an
// agent reads, the shape of the sealed payloads, the guest's
// /run/repose/connectors/mcp.json, and one Go definition per kind
// (coolify.go, grafana.go, aws.go; slice D adds github, cloudflare, azure
// and gcp). The design is docs/proposals/2026-11-30-connectors.md; the
// wire contracts are docs/interfaces/connector-proxy.md, grpc-hostd.md and
// vsock-guestd.md.
//
// The name is "connector" everywhere. Never "integration" for this
// feature: a second name for the same thing is how a grep misses half the
// uses.
package connectors

import (
	"regexp"
	"strings"
	"time"
)

// Kind is a provider.
type Kind string

// The seven kinds of stage 1 (DECISIONS I-1862).
const (
	KindCoolify    Kind = "coolify"
	KindGrafana    Kind = "grafana"
	KindAWS        Kind = "aws"
	KindGitHub     Kind = "github"
	KindCloudflare Kind = "cloudflare"
	KindAzure      Kind = "azure"
	KindGCP        Kind = "gcp"
)

// AllKinds are the kinds in the order the dashboard lists them: the
// owner's three first.
var AllKinds = []Kind{KindCoolify, KindGrafana, KindAWS, KindGitHub, KindCloudflare, KindAzure, KindGCP}

// ValidKind reports whether k is one of the seven.
func ValidKind(k string) bool {
	for _, x := range AllKinds {
		if string(x) == k {
			return true
		}
	}
	return false
}

// Method is how a grant's credential is made (proposal §2.1 "Delivery").
type Method string

const (
	// MethodRelay: a static parent token, relayed sealed through the proxy.
	MethodRelay Method = "relay"
	// MethodMint: a short-lived provider token minted per grant.
	MethodMint Method = "mint"
	// MethodFederate: an OIDC token from repose's issuer, nothing stored.
	MethodFederate Method = "federate"
)

// Transport is how the guest's shim reaches the connector's MCP server
// (ConnectorDelivery.transport).
type Transport string

const (
	// TransportRelay: an MCP session to http://127.0.0.1:9228/<name>/mcp,
	// which guestd relays through hostd to the proxy with the sealed child.
	TransportRelay Transport = "relay"
	// TransportDirect: an MCP session to 127.0.0.1:9228/<name>/mcp, which
	// guestd sends straight to the provider with the token file's value.
	TransportDirect Transport = "direct"
	// TransportLocal: the shim starts the pinned server in the guest.
	TransportLocal Transport = "local"
)

// Grant is a delivery's grant state (ConnectorDelivery.grant).
const (
	GrantNone    = "none"
	GrantPending = "pending"
	GrantLive    = "live"
)

// Connector status (connectors.status).
const (
	StatusOK       = "ok"
	StatusExpiring = "expiring"
	StatusBroken   = "broken"
)

// Delivery state (ConnectorDelivery.state).
const (
	StateOK            = "ok"
	StateBroken        = "broken"
	StateNotOnThisHost = "not_on_this_host"
)

// Why a grant ended (connector_grants.end_reason).
const (
	EndExpired      = "expired"
	EndRevoked      = "revoked"
	EndStopped      = "stopped"
	EndDestroyed    = "destroyed"
	EndRestored     = "restored"
	EndDisconnected = "disconnected"
	EndReplaced     = "replaced"
)

// EndReasons are every end_reason, for validation and db-schema.md.
var EndReasons = []string{EndExpired, EndRevoked, EndStopped, EndDestroyed, EndRestored, EndDisconnected, EndReplaced}

// How a grant was given (connector_grants.granted_via). ViaStanding is
// a standing grant the owner set; ViaAutomatic is App mode's grant of a
// machine's own GitHub repository, given without asking while the
// account's switch is on (DECISIONS I-1874, I-1908).
const (
	ViaDashboard = "dashboard"
	ViaLink      = "link"
	ViaCLI       = "cli"
	ViaStanding  = "standing"
	ViaAutomatic = "automatic"
)

// Hello.features and Ping.features words.
const (
	// FeatureForward: hostd listens on vsock 5300 and reaches the proxy.
	FeatureForward = "connector_forward"
	// FeatureGuest: the hostd relays WriteConnectors and the grant fields.
	FeatureGuest = "connectors"
	// FeatureGitHubRelay: the hostd's forward takes a GitHub push to 2 GiB
	// and, on a Mac, dials the proxy through its own WireGuard netstack
	// (ENG-399): the api relays GitHub only to a guest of such a host
	// (DECISIONS I-1982). A host without it gets GitHub's token shape.
	FeatureGitHubRelay = "github_relay"
	// FeatureWideProducts: hostd accepts up to MaxProducts (128) narrow
	// products per ConnectorDelivery instead of LegacyMaxProducts (32)
	// (DECISIONS I-2337).
	FeatureWideProducts = "connector_products_128"
)

// Guest-side constants (docs/interfaces/guest-conventions.md).
const (
	// GuestPort is guestd's loopback listener for the HTTP path.
	GuestPort = 9228
	// VsockPort is the port guestd dials on CID 2 for a relayed request.
	VsockPort = 5300
	// GuestDir holds the pushed set on the guest's tmpfs.
	GuestDir = "/run/repose/connectors"
	// Placeholder is the token a local server that insists on one gets;
	// the proxy strips it (proposal §8.2 rule 4).
	Placeholder = "repose-connector"
	// SealedFile is the sealed child's file name under GuestDir/<name>/.
	SealedFile = "sealed"
	// TokenFile is a minted child's or a federation token's file name.
	TokenFile = "token"
)

// Lifetimes (proposal §5.4, §10).
const (
	// ChildLifeSeconds is a sealed child's longest life: 12 h.
	ChildLifeSeconds = 12 * 3600
	// RederiveBeforeSeconds: a child is derived again 2 h before its exp.
	RederiveBeforeSeconds = 2 * 3600
	// RemintBeforeSeconds: a minted provider child is minted again 10
	// minutes before it expires.
	RemintBeforeSeconds = 600
	// FederationTokenSeconds: an issuer token lives 1 h.
	FederationTokenSeconds = 3600
	// FederationRefreshSeconds: the api pushes a fresh one every 30 min.
	FederationRefreshSeconds = 1800
	// DefaultGrantSeconds is a grant's length when the ask names none:
	// 1 h (DECISIONS I-1910; 4 h before).
	DefaultGrantSeconds = 3600
	// AutomaticGrantSeconds is App mode's automatic GitHub grant at a
	// machine's start: its first hour; after it an agent's ask for its
	// own repository is granted at once (I-1910).
	AutomaticGrantSeconds = 3600
	// MaxGrantSeconds is the longest grant: 24 h.
	MaxGrantSeconds = 24 * 3600
	// MaxPayloadBytes caps a sealed payload's JSON. Raised to 24,000 bytes
	// (32,064 bytes base64, fitting inside MaxSealedBytes = 32 KiB) so an
	// Azure sealed child can hold 1 ARM JWT + up to 5 data-plane JWTs + a
	// 10-part narrow scope (DECISIONS I-2344).
	MaxPayloadBytes = 24000
)

// LastsFor reports whether a live grant that ends at expires covers an
// ask, at now, for asked more (0: DefaultGrantSeconds): it ends no
// earlier than a tenth of asked before the asked end (DECISIONS I-2048).
// The tenth lets an agent repeat its ask without asking the owner for a
// few minutes more each time.
func LastsFor(expires, now time.Time, asked time.Duration) bool {
	if asked <= 0 {
		asked = DefaultGrantSeconds * time.Second
	}
	if asked > MaxGrantSeconds*time.Second {
		asked = MaxGrantSeconds * time.Second
	}
	return !expires.Before(now.Add(asked - asked/10))
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// mcpregReserved mirrors internal/mcpreg.Reserved: repose-mcp's own
// command words. internal/mcpreg's test asserts the two agree.
var mcpregReserved = []string{"sync", "run", "status", "hold", "help", "relay"}

// PlatformNames are the MCP servers the guest image ships in
// /etc/repose/mcp.json, plus repose's own words a connector may not take.
var PlatformNames = []string{"playwright", "chrome-devtools", "repose-agents", "repose", "connector", "git-credential"}

// ValidName reports whether name matches the connector name rule's shape
// (DECISIONS I-1834): ^[a-z][a-z0-9-]{1,31}$.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// Reserved reports whether name is a repose-mcp command word or a
// platform server's name, which `connector_name_reserved` refuses.
func Reserved(name string) bool {
	for _, n := range mcpregReserved {
		if n == name {
			return true
		}
	}
	for _, n := range PlatformNames {
		if n == name {
			return true
		}
	}
	return false
}

// MCPRegReserved returns the copy of mcpreg.Reserved kept here, for the
// test that keeps the two the same.
func MCPRegReserved() []string { return append([]string(nil), mcpregReserved...) }

// SuggestName proposes a free name for kind given the names the account
// already uses: the kind itself, else <kind>-2, <kind>-3, ...
func SuggestName(kind Kind, taken []string) string { return SuggestFrom(string(kind), taken) }

// SuggestFrom proposes a free name like name: name itself, else name-2,
// name-3, ... (a trailing -N of name is replaced, not stacked).
func SuggestFrom(name string, taken []string) string {
	if i := strings.LastIndexByte(name, '-'); i > 0 && strings.Trim(name[i+1:], "0123456789") == "" && i+1 < len(name) {
		name = name[:i]
	}
	kind := Kind(name)
	used := map[string]bool{}
	for _, t := range taken {
		used[t] = true
	}
	if !used[string(kind)] {
		return string(kind)
	}
	for i := 2; ; i++ {
		n := string(kind) + "-" + itoa(i)
		if !used[n] {
			return n
		}
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	return string(b[p:])
}

// Agent-facing error codes (proposal §8.3, DECISIONS I-1850). guestd, the
// shim and the proxy answer these; on the HTTP path as
// {"error": code, "message": text} with HTTP 403 or 502.
const (
	ErrNoGrant             = "no_grant"
	ErrGrantPending        = "grant_pending"
	ErrConnectorBroken     = "connector_broken"
	ErrGrantEnded          = "grant_ended"
	ErrProxyUnreachable    = "proxy_unreachable"
	ErrUpstreamUnreachable = "upstream_unreachable"
	ErrNotOnThisHost       = "not_on_this_host"
)

// API error codes (docs/interfaces/api.md, DECISIONS I-1834, I-1862).
const (
	APIErrExists       = "connector_exists"
	APIErrNameReserved = "connector_name_reserved"
	APIErrCheckFailed  = "connector_check_failed"
	APIErrNotEnabled   = "connectors_not_enabled"
	APIErrUnknownKind  = "invalid"
	APIErrNoSuchGrant  = "not_found"
	APIErrNotFound     = "not_found"
	APIErrNotAllowed   = "connector_not_allowed"
)

// SettingsURL is where the owner fixes a connector.
const SettingsURL = "https://repose.run/connectors"

// HTTPStatus is the HTTP status an agent-facing code answers with on the
// guest's HTTP path: 403 for a grant problem, 502 for a path problem.
func HTTPStatus(code string) int {
	switch code {
	case ErrNoGrant, ErrGrantPending, ErrGrantEnded, ErrNotOnThisHost:
		return 403
	default:
		return 502
	}
}

// Message is the plain text an agent reads for code, for the connector
// named name; host is the upstream's host name, used by
// upstream_unreachable only. The texts are proposal §8.3's, word for word.
func Message(code, name, host string) string {
	switch code {
	case ErrNoGrant:
		return "This machine has no grant for the " + name + " connector. Ask for one: repose-ask --grant " + name + ` "<why>"`
	case ErrGrantPending:
		return "The grant for the " + name + " connector is being set up. Try again in a minute."
	case ErrConnectorBroken:
		return "The " + name + " connector's token stopped working. The account owner can replace it at " + SettingsURL + "."
	case ErrGrantEnded:
		return "The grant for the " + name + " connector ended. Ask again: repose-ask --grant " + name + ` "<why>"`
	case ErrProxyUnreachable:
		return "The connector proxy did not answer. Try again in a minute."
	case ErrUpstreamUnreachable:
		if host == "" {
			host = "The provider"
		}
		return host + " did not answer."
	case ErrNotOnThisHost:
		return "The " + name + " connector does not work on machines on this host yet."
	}
	return "The " + name + " connector failed."
}

// MessageFor is Message with scope guidance for kind on no_grant and
// grant_ended (DECISIONS I-2088): connectors with narrow scopes or several
// presets name --scope and their accepted scopes so an agent asks for the
// narrowest scope rather than guessing a broad preset. Connectors with one
// preset (Coolify) or an unknown kind keep Message unchanged.
func MessageFor(kind Kind, code, name, host string) string {
	return MessageForEntry(GuestEntry{Kind: kind}, code, name, host)
}

// MessageForEntry is MessageFor using delivered metadata from e when present
// and falling back to Lookup(e.Kind) for older APIs (DECISIONS I-2097).
func MessageForEntry(e GuestEntry, code, name, host string) string {
	if code == ErrUpstreamUnreachable && host == "" {
		host = e.DisplayTitle()
	}
	if code == ErrConnectorBroken {
		return BrokenMessageForEntry(e, name, e.Scope)
	}
	if code != ErrNoGrant && code != ErrGrantEnded {
		return Message(code, name, host)
	}
	narrow := e.NarrowSummary()
	presets := e.ScopeNames()
	if len(narrow) == 0 && len(presets) <= 1 {
		return Message(code, name, host)
	}
	help := formatScopeHelp(narrow, presets)
	if help == "" {
		return Message(code, name, host)
	}
	if code == ErrNoGrant {
		return "This machine has no grant for the " + name + " connector. Ask for one: repose-ask --grant " + name + ` --scope <scope> "<why>" (` + help + ")."
	}
	return "The grant for the " + name + " connector ended. Ask again: repose-ask --grant " + name + ` --scope <scope> "<why>" (` + help + ")."
}

// GitHubRepoMessage is MessageFor for a GitHub connector when the request
// already names owner/repo (git-credential, ghrelay; DECISIONS I-2088): it
// prints the exact repo:edit:owner/repo (and repo:read:owner/repo) command so
// an agent never asks for editor across every repository.
func GitHubRepoMessage(code, name, repo string) string {
	if (code == ErrNoGrant || code == ErrGrantEnded) && ValidGitHubRepo(repo) {
		if code == ErrNoGrant {
			return "This machine has no grant for the " + name + " connector. Ask for " + repo + ": repose-ask --grant " + name + " --scope repo:edit:" + repo + ` "<why>" (or repo:read:` + repo + ")."
		}
		return "The grant for the " + name + " connector ended. Ask again for " + repo + ": repose-ask --grant " + name + " --scope repo:edit:" + repo + ` "<why>" (or repo:read:` + repo + ")."
	}
	return MessageFor(KindGitHub, code, name, "")
}

// BrokenMessage is Message(ErrConnectorBroken) in a kind's own words: a
// federated connector has no token to replace, its provider refused its
// roles (ENG-334). scope names the role when the grant has one.
func BrokenMessage(kind Kind, name, scope string) string {
	return BrokenMessageForEntry(GuestEntry{Kind: kind}, name, scope)
}

// BrokenMessageForEntry is BrokenMessage using delivered metadata from e when
// present and falling back to Lookup(e.Kind) for older APIs (DECISIONS I-2097).
func BrokenMessageForEntry(e GuestEntry, name, scope string) string {
	if e.EffectiveMethod() != MethodFederate {
		return Message(ErrConnectorBroken, name, "")
	}
	title := e.DisplayTitle()
	if title == "" {
		return Message(ErrConnectorBroken, name, "")
	}
	if b := e.NarrowBaseOf(scope); b != "" {
		scope = b
	}
	if scope != "" && e.HasScope(scope) {
		return title + " refused the " + name + " connector's " + scope + " role. The account owner can check its trust at " + SettingsURL + "."
	}
	return title + " refused the " + name + " connector's roles. The account owner can check them at " + SettingsURL + "."
}

// OAuthPath reports whether path (the part after /<name> on guestd's
// listener, or after /r/<id> on the proxy) is one guestd and the proxy
// answer 404 to, so no agent or script starts OAuth (proposal §8.2 rule 2,
// DECISIONS I-1850).
func OAuthPath(path string) bool {
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration"} {
		if strings.Contains(path, p) {
			return true
		}
	}
	switch strings.TrimSuffix(path, "/") {
	case "/register", "/authorize", "/token":
		return true
	}
	return false
}

// StripHeaders are the request headers guestd and the proxy drop from
// whatever the guest sent, before adding their own (proposal §4.1, §4.4
// item 9). Prefixes end in "-".
var StripHeaders = []string{"Authorization", "Cookie", "Proxy-", "Repose-", "X-Repose-"}

// Header names on the relayed path.
const (
	HeaderSealed    = "Repose-Sealed"
	HeaderSource    = "Repose-Source"
	HeaderAWSTarget = "Repose-AWS-Target"
)

// SessionName is AWS_ROLE_SESSION_NAME for a guest: repose- and the last
// 8 hex digits of its id (a UUIDv7's first digits are its time, so the
// last ones tell guests apart).
func SessionName(guestID string) string {
	g := strings.ReplaceAll(guestID, "-", "")
	if len(g) > 8 {
		g = g[len(g)-8:]
	}
	return "repose-" + g
}
