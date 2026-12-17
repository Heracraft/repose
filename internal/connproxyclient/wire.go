// Package connproxyclient is the connector proxy's wire contract
// (docs/interfaces/connector-proxy.md) and the api's client for its
// management routes. The proxy (internal/connproxy, cmd/connector-proxy)
// decodes the same types; the fake is internal/fakes/connproxy.
//
// Every route is JSON over HTTP/2 with mutual TLS. The management routes
// take the api's client certificate (common name connector-api) only. A
// sealed value is the standard base64 of a NaCl sealed box, carried as a
// JSON string. Errors are {"error": code, "message": text}.
package connproxyclient

import (
	"encoding/json"

	"github.com/heracraft/repose/internal/connectors"
)

// Management routes, api certificate only.
const (
	PathCheck  = "/v1/check"
	PathDerive = "/v1/derive"
	PathMint   = "/v1/mint"
	PathRevoke = "/v1/revoke"
	PathSweep  = "/v1/sweep"
	PathReseal = "/v1/reseal"
	PathRotate = "/v1/rotate"
	PathHealth = "/v1/health"
)

// RequestPathPrefix is the relayed request path, host certificate only:
// /r/<connector id>/<path>.
const RequestPathPrefix = "/r/"

// API routes the proxy calls, over mutual TLS with its own certificate
// (common name connector-proxy).
const (
	APIPathState      = "/internal/connector-proxy/state"
	APIPathKeys       = "/internal/connector-proxy/keys"
	APIPathKeysRewrap = "/internal/connector-proxy/keys/rewrap"
	APIPathEvents     = "/internal/connector-proxy/events"
)

// Certificate common names (pki.RequireClientName's rule).
const (
	CNAPI   = "connector-api"
	CNProxy = "connector-proxy"
)

// Error codes on the management routes. The request path answers the
// agent-facing codes of internal/connectors (no_grant, proxy_unreachable,
// connector_broken, upstream_unreachable, ...).
const (
	CodeBadRequest          = "bad_request"
	CodeBadSeal             = "bad_seal"             // does not open with any key, or wrong class
	CodeUpstreamUnreachable = "upstream_unreachable" // dial, TLS or timeout
	CodeUpstreamAuth        = "upstream_auth_failed" // the provider answered 401 or 403
	CodeUpstreamError       = "upstream_error"       // any other non-2xx
	CodeUnsupported         = "unsupported"          // the kind has no such operation
	CodeKeysUnavailable     = "keys_unavailable"     // the proxy has no unwrapped key yet
	CodeMissingPermission   = "missing_permission"   // a check's answer lacked a Need key
)

// Binding is who a child is for (proposal §5.3).
type Binding struct {
	AccountID   string `json:"account_id"`
	ProjectID   string `json:"project_id"`
	GuestID     string `json:"guest_id"`
	ConnectorID string `json:"connector_id"`
	GrantID     string `json:"grant_id"`
}

// CheckRequest runs a connector's connect check with its sealed parent:
// each Checks request must answer 2xx; MCPPath, when set, is called with
// initialize and tools/list and the answers come back as the cache.
type CheckRequest struct {
	ConnectorID string  `json:"connector_id"`
	Kind        string  `json:"kind"`
	Parent      []byte  `json:"parent"`
	Checks      []Check `json:"checks"`
	MCPPath     string  `json:"mcp_path,omitempty"`
}

// Check is one request of a connect check.
type Check struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Need: keys the JSON object answered must have; the first missing
	// one is CheckResponse.Missing, code missing_permission.
	Need []string `json:"need,omitempty"`
}

// CheckResponse: OK, or the failing check's code and the upstream status.
type CheckResponse struct {
	OK       bool            `json:"ok"`
	Code     string          `json:"code,omitempty"`
	Status   int             `json:"status,omitempty"`
	Failed   string          `json:"failed,omitempty"`  // the path that failed
	Missing  string          `json:"missing,omitempty"` // the Need key the answer lacked
	MCPCache json.RawMessage `json:"mcp_cache,omitempty"`
}

// DeriveRequest asks for a child bound to Binding with exp. Exactly one of
// Parent (a relayed connector's static token), Child (an earlier child of
// the same grant, whose credential is kept: Grafana's minted token,
// re-derived every 12 h), SigV4 (short-lived AWS STS credentials,
// DECISIONS I-1936), GitHub (a grant's scoped GitHub tokens by owner,
// DECISIONS I-1982) or Azure (a short-lived Entra access token and optional
// narrow scope, DECISIONS I-2338) is set.
type DeriveRequest struct {
	Parent  []byte                 `json:"parent,omitempty"`
	Child   []byte                 `json:"child,omitempty"`
	SigV4   *connectors.SigV4Spec  `json:"sigv4,omitempty"`
	GitHub  *connectors.GitHubSpec `json:"github,omitempty"`
	Azure   *connectors.AzureSpec  `json:"azure,omitempty"`
	Binding Binding                `json:"binding"`
	Exp     int64                  `json:"exp"` // unix seconds; the proxy caps it at now + 12 h
}

// DeriveResponse is the new child, sealed and MACed by the proxy.
type DeriveResponse struct {
	Child []byte `json:"child"`
	SID   string `json:"sid"`
	Exp   int64  `json:"exp"`
	KID   string `json:"kid"`
}

// MintRequest asks the proxy to mint a provider child from the parent
// (Grafana service account tokens; Cloudflare tokens in slice D), named
// Name (connectors.MintName), living SecondsToLive.
type MintRequest struct {
	Parent        []byte  `json:"parent"`
	Kind          string  `json:"kind"`
	Scope         string  `json:"scope"`
	Name          string  `json:"name"`
	SecondsToLive int64   `json:"seconds_to_live"`
	Binding       Binding `json:"binding"`
	// Exp is the sealed child's exp (min of the grant's end and now +
	// 12 h); the provider token lives SecondsToLive.
	Exp int64 `json:"exp"`
	// Plaintext asks for the minted token back in clear (Cloudflare, whose
	// token the guest needs for wrangler). Never for Grafana.
	Plaintext bool `json:"plaintext,omitempty"`
}

// MintResponse is the minted child: its provider handle (an id, never the
// value), the sealed child for a relayed kind, and the plaintext only when
// asked for.
type MintResponse struct {
	Handle         string `json:"handle"`
	Child          []byte `json:"child,omitempty"`
	SID            string `json:"sid,omitempty"`
	Exp            int64  `json:"exp,omitempty"`
	KID            string `json:"kid,omitempty"`
	TokenExpires   int64  `json:"token_expires"` // the provider token's expiry, unix seconds
	PlaintextToken string `json:"plaintext_token,omitempty"`
}

// RevokeRequest deletes provider children by handle with the parent.
type RevokeRequest struct {
	Parent  []byte   `json:"parent"`
	Kind    string   `json:"kind"`
	Handles []string `json:"handles"`
}

// RevokeResponse: Revoked includes handles the provider no longer had.
type RevokeResponse struct {
	Revoked []string       `json:"revoked"`
	Failed  []RevokeFailed `json:"failed,omitempty"`
}

// RevokeFailed is one handle that could not be revoked, with its code.
type RevokeFailed struct {
	Handle string `json:"handle"`
	Code   string `json:"code"`
}

// SweepRequest lists the provider's children whose name starts with
// Prefix (connectors.MintPrefix).
type SweepRequest struct {
	Parent []byte `json:"parent"`
	Kind   string `json:"kind"`
	Prefix string `json:"prefix"`
}

// SweepResponse lists them; the api revokes each with no live row.
type SweepResponse struct {
	Children []ProviderChild `json:"children"`
}

// ProviderChild is one provider-side token repose minted.
type ProviderChild struct {
	Handle  string `json:"handle"`
	Name    string `json:"name"`
	Expires int64  `json:"expires,omitempty"`
}

// ResealRequest opens Parent with any key the proxy holds and seals it to
// the active key (after a rotation).
type ResealRequest struct {
	Parent []byte `json:"parent"`
}

// ResealResponse is the parent sealed to the active key.
type ResealResponse struct {
	Parent []byte `json:"parent"`
	KID    string `json:"kid"`
}

// RotateResponse names the new active key.
type RotateResponse struct {
	KID       string `json:"kid"`
	BoxPublic []byte `json:"box_public"`
}

// HealthResponse is the proxy's state: its active key and whether its
// copy of the api's lists is fresh (younger than 30 s).
type HealthResponse struct {
	KID       string `json:"kid"`
	BoxPublic []byte `json:"box_public"`
	Fresh     bool   `json:"fresh"`
	StateAge  int64  `json:"state_age_ms"`
}

// State is what the api serves the proxy every 5 s
// (GET /internal/connector-proxy/state): the revoked seal ids and where
// each running guest is placed.
type State struct {
	At         int64       `json:"at"` // unix ms, the api's clock
	RevokedSID []string    `json:"revoked_sids"`
	Placements []Placement `json:"placements"`
	// Hosts are the hosts neither lost nor retired, with the serials of
	// their current and previous client certificate, so the proxy refuses a
	// certificate the api replaced or a retired host's (critic
	// cr-cn-proxy P3-5). A placement is listed only on such a host.
	Hosts []HostCert `json:"hosts"`
}

// HostCert is one host's certificate serials: the decimal serial the
// api's CA issued (x509 SerialNumber.String()), current first, then the
// one it replaced until the host first used the new one; empty strings are
// left out.
type HostCert struct {
	HostID      string   `json:"host_id"`
	CertSerials []string `json:"cert_serials"`
}

// Placement is one guest on one host.
type Placement struct {
	GuestID string `json:"guest_id"`
	HostID  string `json:"host_id"`
}

// KeyRow is one connector_proxy_keys row as the api serves and takes it
// (GET, POST /internal/connector-proxy/keys). The api stores it and never
// opens it: WrappedSeed is wrapped by Key Vault's connector-wrap key, and
// ChainMAC is the previous active seed's MAC over the row's public key,
// id and creation time.
type KeyRow struct {
	ID           string `json:"id"`
	BoxPublic    []byte `json:"box_public"`
	WrappedSeed  []byte `json:"wrapped_seed,omitempty"`
	ChainMAC     []byte `json:"chain_mac,omitempty"`
	KVKeyVersion string `json:"kv_key_version"`
	CreatedAt    int64  `json:"created_at"` // unix seconds
	ActiveAt     int64  `json:"active_at,omitempty"`
	RetiredAt    int64  `json:"retired_at,omitempty"`
}

// KeysResponse is every key row, newest first.
type KeysResponse struct {
	Keys []KeyRow `json:"keys"`
}

// RewrapKeyRequest atomically updates (wrapped_seed, kv_key_version) on an
// existing non-retired connector_proxy_keys row when its current kv_key_version
// matches ExpectedKVKeyVersion, never altering box_public or chain_mac
// (DECISIONS I-2592, I-2594).
type RewrapKeyRequest struct {
	ID                   string `json:"id"`
	ExpectedKVKeyVersion string `json:"expected_kv_key_version"`
	WrappedSeed          []byte `json:"wrapped_seed"`
	KVKeyVersion         string `json:"kv_key_version"`
}

// Event kinds the proxy posts (POST /internal/connector-proxy/events).
const (
	EventAuthFailed = "auth_failed" // the provider answered 401 to an injected credential
	// EventEgress is a minute's relayed bytes for one project, which count
	// toward its egress (DECISIONS I-1864). The proxy sends one per project
	// per minute that had traffic.
	EventEgress = "egress"
)

// Event is one thing the proxy tells the api. Ids only.
type Event struct {
	Kind        string `json:"kind"`
	ConnectorID string `json:"connector_id"`
	GuestID     string `json:"guest_id,omitempty"`
	SID         string `json:"sid,omitempty"`
	At          int64  `json:"at"`
	// egress only: the project and the minute's bytes, request bodies to
	// the provider (out) and answers from it (in).
	ProjectID string `json:"project_id,omitempty"`
	BytesIn   int64  `json:"bytes_in,omitempty"`
	BytesOut  int64  `json:"bytes_out,omitempty"`
}

// EventsRequest is POST /internal/connector-proxy/events: one event, or a
// batch of them in Events (the minute's egress for every project).
type EventsRequest struct {
	Event
	Events []Event `json:"events,omitempty"`
}

// ErrorBody is every error answer.
type ErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}
