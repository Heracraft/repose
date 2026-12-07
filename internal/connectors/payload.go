package connectors

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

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

// GuestEntry is one connector in GuestFile.
type GuestEntry struct {
	ID           string    `json:"id"`
	Kind         Kind      `json:"kind"`
	Transport    Transport `json:"transport"`
	UpstreamMCP  string    `json:"upstream_mcp,omitempty"`
	Grant        string    `json:"grant"`
	GrantExpires string    `json:"grant_expires,omitempty"`
	Scope        string    `json:"scope,omitempty"`
	State        string    `json:"state"`
	Cache        *MCPCache `json:"cache,omitempty"`
}

// ShimServer is the mcpServers value every connector renders as: the
// stdio shim, command and args only, the shape a system layer allows
// (I-553). It holds no secret and no URL.
func ShimServer(name string) map[string]any {
	return map[string]any{"type": "stdio", "command": "repose-mcp", "args": []any{"connector", name}}
}
