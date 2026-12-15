package connectors

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"golang.org/x/crypto/nacl/box"
)

// Payload classes (docs/interfaces/connector-proxy.md "Payload").
const (
	ClassParent = "parent"
	ClassChild  = "child"
)

// PayloadVersion is the payload's "v".
const PayloadVersion = 1

// InjectSpec is how and what the proxy injects: header, format and the
// credential itself. It exists only inside a sealed box.
type InjectSpec struct {
	Header string `json:"header"`
	Fmt    string `json:"fmt"`
	Token  string `json:"token"`
}

// SigV4Spec holds short-lived AWS credentials inside a sealed child so
// the connector proxy signs AWS API and MCP requests off the machine
// (DECISIONS I-1936). It exists only inside a sealed box.
type SigV4Spec struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token,omitempty"`
	Region          string `json:"region"`
	Partition       string `json:"partition,omitempty"` // aws, aws-cn, aws-us-gov; default aws
}

// AzureSpec holds a short-lived Entra ARM access token, optional data-plane
// audience tokens (keyed by audience key: storage, acr, openai, keyvault,
// logs), and an optional canonical narrow scope inside a sealed child so the
// connector proxy enforces Azure narrow scopes and injects bearer tokens off
// the machine (DECISIONS I-2338, I-2344). It exists only inside a sealed box.
type AzureSpec struct {
	Token    string            `json:"token"`
	Scope    string            `json:"scope,omitempty"`
	Tokens   map[string]string `json:"tokens,omitempty"`
	TenantID string            `json:"tenant_id,omitempty"`
}

// Check validates an AzureSpec before sealing or after opening a child.
func (a *AzureSpec) Check() error {
	if a == nil || a.Token == "" || strings.ContainsAny(a.Token, "\r\n\x00") {
		return errors.New("azure credential is missing or has a line break")
	}
	if a.Scope != "" {
		if strings.ContainsAny(a.Scope, "\r\n\x00") {
			return errors.New("azure scope has a line break")
		}
		def := Lookup(KindAzure)
		if def == nil || !def.IsNarrow(a.Scope) {
			return errors.New("azure scope is not a valid narrow scope")
		}
	}
	if a.TenantID != "" && !guidRe.MatchString(strings.ToLower(a.TenantID)) {
		return errors.New("azure tenant_id is not a valid GUID")
	}
	for k, v := range a.Tokens {
		if !ValidAzureAudienceKey(k) {
			return errors.New("azure data-plane audience key is not valid")
		}
		if v == "" || strings.ContainsAny(v, "\r\n\x00") {
			return errors.New("azure data-plane token is missing or has a line break")
		}
	}
	return nil
}

// Parent is a connector's long-lived credential, sealed by the api to the
// proxy's public key (DECISIONS I-1838). It never leaves the api and the
// proxy. Mint carries what minting needs (for Grafana, the service
// account id per scope).
type Parent struct {
	V           int               `json:"v"`
	Class       string            `json:"class"` // "parent"
	ConnectorID string            `json:"connector_id"`
	AccountID   string            `json:"account_id"`
	Kind        Kind              `json:"kind"`
	Upstream    string            `json:"upstream"` // origin, https://host[:port]
	Inject      InjectSpec        `json:"inject"`
	Mint        map[string]string `json:"mint,omitempty"`
}

// Child is what a guest holds for a relayed grant (proposal §5.3). Only the
// proxy makes one: MAC is HMAC-SHA256 under the proxy's seed-derived MAC
// key over Canonical(), and KID names the key that made it.
type Child struct {
	V           int         `json:"v"`
	Class       string      `json:"class"` // "child"
	SID         string      `json:"sid"`
	ConnectorID string      `json:"connector_id"`
	AccountID   string      `json:"account_id"`
	ProjectID   string      `json:"project_id"`
	GuestID     string      `json:"guest_id"`
	GrantID     string      `json:"grant_id"`
	Exp         int64       `json:"exp"`
	Upstream    string      `json:"upstream"`
	Inject      InjectSpec  `json:"inject"`
	SigV4       *SigV4Spec  `json:"sigv4,omitempty"`
	GitHub      *GitHubSpec `json:"github,omitempty"`
	Azure       *AzureSpec  `json:"azure,omitempty"`
	KID         string      `json:"kid"`
	MAC         string      `json:"mac,omitempty"`
}

// Canonical is the bytes a child's MAC covers: the child's JSON with mac
// empty (omitted), fields in the struct's order, no extra whitespace.
// encoding/json's struct encoding is deterministic, which is all the
// proxy, the only party that checks it, needs.
func (c Child) Canonical() ([]byte, error) {
	c.MAC = ""
	return json.Marshal(c)
}

// PublicKeyLen is an X25519 public key's length.
const PublicKeyLen = 32

// SealParent seals p to the proxy's X25519 public key with NaCl's
// anonymous sealed box and returns the standard base64 of the box, as the
// Tokenizer does (secret.go Seal). Anyone may seal; only the proxy opens.
func SealParent(pub []byte, p Parent) ([]byte, error) {
	if len(pub) != PublicKeyLen {
		return nil, errors.New("connectors: proxy public key must be 32 bytes")
	}
	p.V = PayloadVersion
	p.Class = ClassParent
	if p.ConnectorID == "" || p.Upstream == "" || p.Inject.Token == "" {
		return nil, errors.New("connectors: a parent needs a connector id, an upstream and a token")
	}
	js, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if len(js) > MaxPayloadBytes {
		return nil, fmt.Errorf("connectors: parent is %d bytes, over %d", len(js), MaxPayloadBytes)
	}
	var k [32]byte
	copy(k[:], pub)
	sealed, err := box.SealAnonymous(nil, js, &k, rand.Reader)
	if err != nil {
		return nil, err
	}
	out := make([]byte, base64.StdEncoding.EncodedLen(len(sealed)))
	base64.StdEncoding.Encode(out, sealed)
	return out, nil
}

// OpenSealed opens a sealed box made by SealParent or by the proxy with the
// X25519 key pair (pub, priv). The proxy and the test fakes use it; the
// api never holds priv.
func OpenSealed(b []byte, pub, priv *[32]byte) ([]byte, error) {
	raw := make([]byte, base64.StdEncoding.DecodedLen(len(b)))
	n, err := base64.StdEncoding.Decode(raw, b)
	if err != nil {
		return nil, errors.New("connectors: sealed payload is not base64")
	}
	out, ok := box.OpenAnonymous(nil, raw[:n], pub, priv)
	if !ok {
		return nil, errors.New("connectors: sealed payload does not open")
	}
	return out, nil
}

// SealTo seals plaintext to pub, base64 standard. The proxy seals children
// with it.
func SealTo(pub *[32]byte, plaintext []byte) ([]byte, error) {
	sealed, err := box.SealAnonymous(nil, plaintext, pub, rand.Reader)
	if err != nil {
		return nil, err
	}
	out := make([]byte, base64.StdEncoding.EncodedLen(len(sealed)))
	base64.StdEncoding.Encode(out, sealed)
	return out, nil
}

// Fingerprint is a public key's fingerprint as the proxy prints it and as
// CONNECTOR_PROXY_ROOT_KEY pins it: "sha256:" and the lower-case hex of
// SHA-256 over the 32 key bytes.
func Fingerprint(pub []byte) string {
	h := sha256.Sum256(pub)
	return "sha256:" + hex.EncodeToString(h[:])
}

// MCPCache is a connector's cached MCP answers (connectors.mcp_cache,
// ConnectorDelivery.mcp_cache): what the shim answers initialize and
// tools/list from before it has a session (DECISIONS I-1846).
type MCPCache struct {
	ProtocolVersion string            `json:"protocolVersion,omitempty"`
	Initialize      json.RawMessage   `json:"initialize,omitempty"`
	Tools           []json.RawMessage `json:"tools,omitempty"`
	Fetched         string            `json:"fetched,omitempty"` // RFC 3339
}

// GuestFile is /run/repose/connectors/mcp.json, written by guestd from the
// pushed set (proposal §3.1). It has /etc/repose/mcp.json's shape plus a
// connectors map that sync, the shim and `repose-mcp status` read.
type GuestFile struct {
	Version    int                       `json:"version"`
	MCPServers map[string]map[string]any `json:"mcpServers"`
	Connectors map[string]GuestEntry     `json:"connectors"`
}

// ProductSpec is one narrow-scope product in GuestEntry (DECISIONS I-2097),
// persisted in /run/repose/connectors/mcp.json from ConnectorDelivery.products.
type ProductSpec struct {
	Name            string   `json:"name"`
	Access          []string `json:"access,omitempty"`           // empty means ["read", "edit"]
	Resource        string   `json:"resource,omitempty"`         // display label, e.g. "owner/repo"
	ResourcePattern string   `json:"resource_pattern,omitempty"` // RE2 regex
	ResourceNeeded  bool     `json:"resource_needed,omitempty"`
	Fold            bool     `json:"fold,omitempty"`
}

// GuestEntry is one connector in GuestFile.
type GuestEntry struct {
	ID             string        `json:"id"`
	Kind           Kind          `json:"kind"`
	Transport      Transport     `json:"transport"`
	UpstreamMCP    string        `json:"upstream_mcp,omitempty"`
	Grant          string        `json:"grant"`
	GrantExpires   string        `json:"grant_expires,omitempty"`
	Scope          string        `json:"scope,omitempty"`
	State          string        `json:"state"`
	EnvDefault     bool          `json:"env_default,omitempty"`
	Cache          *MCPCache     `json:"cache,omitempty"`
	Title          string        `json:"title,omitempty"`
	Method         Method        `json:"method,omitempty"`
	Relayed        *bool         `json:"relayed,omitempty"`
	HasMCP         *bool         `json:"has_mcp,omitempty"`
	Scopes         []string      `json:"scopes,omitempty"`
	Products       []ProductSpec `json:"products,omitempty"`
	NarrowReadBase string        `json:"narrow_read_base,omitempty"`
	NarrowEditBase string        `json:"narrow_edit_base,omitempty"`
}

// Clone returns a deep copy of e's metadata slices and pointers so callers
// holding a snapshot do not alias live state.
func (e GuestEntry) Clone() GuestEntry {
	if e.Relayed != nil {
		v := *e.Relayed
		e.Relayed = &v
	}
	if e.HasMCP != nil {
		v := *e.HasMCP
		e.HasMCP = &v
	}
	if e.Scopes != nil {
		e.Scopes = append([]string(nil), e.Scopes...)
	}
	if e.Products != nil {
		ps := make([]ProductSpec, len(e.Products))
		for i, p := range e.Products {
			if p.Access != nil {
				p.Access = append([]string(nil), p.Access...)
			}
			ps[i] = p
		}
		e.Products = ps
	}
	return e
}

// DisplayTitle is the connector's human-readable provider title, preferring
// delivered metadata and falling back to Lookup(e.Kind) for older APIs.
func (e GuestEntry) DisplayTitle() string {
	if e.Title != "" {
		return e.Title
	}
	if d := Lookup(e.Kind); d != nil {
		return d.Title
	}
	return ""
}

// IsRelayed reports whether requests for e relay through the connector proxy,
// preferring delivered metadata and falling back to Lookup(e.Kind).
func (e GuestEntry) IsRelayed() bool {
	if e.Transport == TransportRelay {
		return true
	}
	if e.Relayed != nil {
		return *e.Relayed
	}
	if d := Lookup(e.Kind); d != nil {
		return d.Relayed
	}
	return false
}

// EffectiveMethod is the credential method (relay, mint, federate),
// preferring delivered metadata and falling back to Lookup(e.Kind).
func (e GuestEntry) EffectiveMethod() Method {
	if e.Method != "" {
		return e.Method
	}
	if d := Lookup(e.Kind); d != nil {
		return d.Method
	}
	return ""
}

// HasScopeMetadata reports whether e carries API-delivered scope metadata.
func (e GuestEntry) HasScopeMetadata() bool {
	return len(e.Scopes) > 0 || len(e.Products) > 0
}

// KnowsScopes reports whether e has scope rules either from delivered
// metadata or from a compiled-in Definition fallback.
func (e GuestEntry) KnowsScopes() bool {
	return e.HasScopeMetadata() || Lookup(e.Kind) != nil
}

// ScopeNames returns e's ordered preset scopes, preferring delivered metadata
// and falling back to Lookup(e.Kind) when absent.
func (e GuestEntry) ScopeNames() []string {
	if e.HasScopeMetadata() {
		if len(e.Scopes) == 0 {
			return nil
		}
		return append([]string(nil), e.Scopes...)
	}
	if d := Lookup(e.Kind); d != nil {
		return d.ScopeNames()
	}
	return nil
}

// NarrowSummary returns the sorted product:access[:resource] patterns e accepts,
// preferring delivered metadata and falling back to Lookup(e.Kind) when absent.
func (e GuestEntry) NarrowSummary() []string {
	if e.HasScopeMetadata() {
		if len(e.Products) == 0 {
			return nil
		}
		ps := append([]ProductSpec(nil), e.Products...)
		sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, formatProductSummary(p.Name, p.Access, p.Resource, p.ResourceNeeded))
		}
		return out
	}
	if d := Lookup(e.Kind); d != nil {
		return d.NarrowSummary()
	}
	return nil
}

// ScopeHelp is one plain line naming e's narrow scopes and preset scopes.
func (e GuestEntry) ScopeHelp() string {
	return formatScopeHelp(e.NarrowSummary(), e.ScopeNames())
}

// ScopeHintFor returns targeted syntax guidance when invalidScope names known
// products of e, else e.ScopeHelp() (DECISIONS I-2337).
func (e GuestEntry) ScopeHintFor(invalidScope string) string {
	return formatScopeHint(invalidScope, e.NarrowSummary(), e.ScopeNames())
}

// narrowProductsFor compiles only the ProductSpecs referenced by scopes,
// avoiding scanning all products and acquiring patternCacheMu for unrelated
// services on hot guest-side checks (DECISIONS I-2337).
func (e GuestEntry) narrowProductsFor(scopes ...string) map[string]NarrowProduct {
	if len(e.Products) == 0 {
		return nil
	}
	var want map[string]bool
	for _, sc := range scopes {
		for _, part := range strings.Split(sc, ",") {
			prod, _, ok := strings.Cut(strings.TrimSpace(part), ":")
			if !ok || prod == "" {
				continue
			}
			if want == nil {
				want = make(map[string]bool, 4)
			}
			want[strings.ToLower(prod)] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	out := make(map[string]NarrowProduct, len(want))
	for _, p := range e.Products {
		if !want[p.Name] {
			continue
		}
		np := NarrowProduct{
			Access:         p.Access,
			Resource:       p.Resource,
			ResourceNeeded: p.ResourceNeeded,
			Fold:           p.Fold,
		}
		if p.ResourcePattern != "" {
			re, err := SafeCompilePattern(p.ResourcePattern)
			if err != nil {
				continue
			}
			np.ResourceRe = re
		}
		if e.Kind == KindAWS {
			if ap, ok := awsProducts[p.Name]; ok {
				np.ResourceCovers = ap.ResourceCovers
			}
		}
		out[p.Name] = np
		if len(out) == len(want) {
			break
		}
	}
	return out
}

// HasScope reports whether s is accepted by e's preset or narrow scope rules.
// When e carries delivered metadata, it is authoritative over Lookup(e.Kind) so
// newly added products or scopes on the API work immediately without a guest
// rebuild (DECISIONS I-2097).
func (e GuestEntry) HasScope(s string) bool {
	if e.HasScopeMetadata() {
		for _, sc := range e.Scopes {
			if sc == s {
				return true
			}
		}
		_, _, ok := ParseNarrow(s, e.narrowProductsFor(s))
		return ok
	}
	if d := Lookup(e.Kind); d != nil {
		return d.HasScope(s)
	}
	return false
}

// NarrowBaseOf returns the preset scope that narrow scope s rides on, or "".
func (e GuestEntry) NarrowBaseOf(s string) string {
	if e.HasScopeMetadata() {
		if e.NarrowReadBase == "" && e.NarrowEditBase == "" {
			return ""
		}
		needs, _, ok := ParseNarrow(s, e.narrowProductsFor(s))
		if !ok {
			return ""
		}
		for _, n := range needs {
			if n.Access == "edit" {
				if e.NarrowEditBase != "" {
					return e.NarrowEditBase
				}
				return e.NarrowReadBase
			}
		}
		return e.NarrowReadBase
	}
	if d := Lookup(e.Kind); d != nil {
		return d.NarrowBaseOf(s)
	}
	return ""
}

// ScopeCovers reports whether a live grant at have covers want, using
// delivered narrow-scope rules when present and falling back to Lookup(e.Kind).
func (e GuestEntry) ScopeCovers(have, want string) bool {
	if have == want {
		return true
	}
	if e.HasScopeMetadata() {
		if slices.Contains(e.Scopes, have) {
			if d := Lookup(e.Kind); d != nil && d.PresetCovers != nil {
				wantNeeds, _, wantOK := ParseNarrow(want, e.narrowProductsFor(want))
				return wantOK && d.PresetCovers(have, wantNeeds)
			}
			return false
		}
		prods := e.narrowProductsFor(have, want)
		if len(prods) == 0 {
			return false
		}
		haveNeeds, haveCanon, haveOK := ParseNarrow(have, prods)
		wantNeeds, wantCanon, wantOK := ParseNarrow(want, prods)
		if !haveOK || !wantOK {
			return false
		}
		if haveCanon == wantCanon {
			return true
		}
		for _, wn := range wantNeeds {
			covered := false
			for _, hn := range haveNeeds {
				if needCovers(hn, wn, prods) {
					covered = true
					break
				}
			}
			if !covered {
				return false
			}
		}
		return true
	}
	if d := Lookup(e.Kind); d != nil {
		return d.ScopeCovers(have, want)
	}
	return false
}

// ShimServer is the mcpServers value every connector renders as: the
// stdio shim, command and args only, the shape a system layer allows
// (I-553). It holds no secret and no URL.
func ShimServer(name string) map[string]any {
	return map[string]any{"type": "stdio", "command": "repose-mcp", "args": []any{"connector", name}}
}
