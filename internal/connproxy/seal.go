package connproxy

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Errors that open and check payloads, each a log outcome
// (docs/ops/OBSERVABILITY.md "Connector proxy").
var (
	// ErrBadSeal: the blob does not open with any key, is not JSON, is
	// too large, or is the wrong class.
	ErrBadSeal = errors.New("bad_seal")
	// ErrBadMAC: a child that opens but was not made by this proxy.
	ErrBadMAC = errors.New("bad_mac")
)

// maxSealedB64 caps a sealed blob before it is decoded: an 8 KiB payload
// plus the box's 48 bytes, in base64.
var maxSealedB64 = base64.StdEncoding.EncodedLen(connectors.MaxPayloadBytes + 48)

// openAny opens b with each key that opens, the active one first, and
// returns the plaintext and the key that opened it.
func (r *Ring) openAny(b []byte) ([]byte, *Key, error) {
	if len(b) == 0 || len(b) > maxSealedB64 {
		return nil, nil, ErrBadSeal
	}
	for _, k := range r.Open() {
		if js, err := connectors.OpenSealed(b, k.Pub, k.priv); err == nil {
			if len(js) > connectors.MaxPayloadBytes {
				return nil, nil, ErrBadSeal
			}
			return js, k, nil
		}
	}
	return nil, nil, ErrBadSeal
}

// OpenParent opens a parent: class parent, a connector id, an https
// origin and a credential. Only the management routes call it.
func (r *Ring) OpenParent(b []byte) (connectors.Parent, error) {
	var p connectors.Parent
	js, _, err := r.openAny(b)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(js, &p); err != nil {
		return p, ErrBadSeal
	}
	if p.Class != connectors.ClassParent || p.V != connectors.PayloadVersion || p.ConnectorID == "" || p.Inject.Token == "" {
		return p, ErrBadSeal
	}
	if err := checkOrigin(p.Upstream); err != nil {
		return p, ErrBadSeal
	}
	if err := checkInject(p.Inject); err != nil {
		return p, ErrBadSeal
	}
	return p, nil
}

// OpenChild opens a child and checks its MAC under the key that opened
// it: a blob sealed by anyone but this proxy (anyone can seal, the key is
// public) fails here, so a guest cannot make the control plane an egress
// for its own traffic (proposal §4.4 item 5).
func (r *Ring) OpenChild(b []byte) (connectors.Child, error) {
	var c connectors.Child
	js, k, err := r.openAny(b)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(js, &c); err != nil {
		return c, ErrBadSeal
	}
	if c.Class != connectors.ClassChild || c.V != connectors.PayloadVersion {
		return c, ErrBadSeal
	}
	got, err := base64.StdEncoding.DecodeString(c.MAC)
	if err != nil || c.KID != k.ID {
		return c, ErrBadMAC
	}
	want, err := k.MACChild(c)
	if err != nil || !hmac.Equal(got, want) {
		return c, ErrBadMAC
	}
	// A child the proxy made always passed these; checked again so a
	// change to the making side cannot widen the request path.
	if checkOrigin(c.Upstream) != nil {
		return c, ErrBadSeal
	}
	kinds := 0
	if c.SigV4 != nil {
		kinds++
	}
	if c.GitHub != nil {
		kinds++
	}
	if c.Azure != nil {
		kinds++
	}
	if kinds > 1 {
		return c, ErrBadSeal
	}
	switch {
	case c.SigV4 != nil:
		if checkSigV4(c.SigV4) != nil || c.Inject != (connectors.InjectSpec{}) {
			return c, ErrBadSeal
		}
	case c.GitHub != nil:
		if c.GitHub.Check() != nil || c.Inject != (connectors.InjectSpec{}) {
			return c, ErrBadSeal
		}
	case c.Azure != nil:
		if c.Azure.Check() != nil || c.Inject != (connectors.InjectSpec{}) {
			return c, ErrBadSeal
		}
	case checkInject(c.Inject) != nil:
		return c, ErrBadSeal
	}
	return c, nil
}

// MakeChild builds, MACs and seals a child with the active key. exp is
// capped at now + 12 h; zero means the cap.
func (r *Ring) MakeChild(b cpc.Binding, exp int64, upstream string, inj connectors.InjectSpec, now time.Time) (cpc.DeriveResponse, error) {
	if err := checkInject(inj); err != nil {
		return cpc.DeriveResponse{}, err
	}
	return r.makeChild(b, exp, upstream, inj, nil, nil, nil, now)
}

// MakeSigV4Child builds, MACs and seals a child holding short-lived AWS
// STS credentials for SigV4 signing (DECISIONS I-1936).
func (r *Ring) MakeSigV4Child(b cpc.Binding, exp int64, upstream string, sv *connectors.SigV4Spec, now time.Time) (cpc.DeriveResponse, error) {
	if err := checkSigV4(sv); err != nil {
		return cpc.DeriveResponse{}, err
	}
	cp := *sv
	if cp.Partition == "" {
		cp.Partition = "aws"
	}
	return r.makeChild(b, exp, upstream, connectors.InjectSpec{}, &cp, nil, nil, now)
}

// MakeGitHubChild builds, MACs and seals a child holding a GitHub grant's
// scoped tokens by owner (DECISIONS I-1982). Its upstream is GitHub's MCP
// server; the other GitHub hosts it reaches are fixed in code.
func (r *Ring) MakeGitHubChild(b cpc.Binding, exp int64, gs *connectors.GitHubSpec, now time.Time) (cpc.DeriveResponse, error) {
	if err := gs.Check(); err != nil {
		return cpc.DeriveResponse{}, err
	}
	cp := connectors.GitHubSpec{Targets: append([]connectors.GitHubTarget(nil), gs.Targets...)}
	return r.makeChild(b, exp, connectors.GitHubMCPOrigin, connectors.InjectSpec{}, nil, &cp, nil, now)
}

// MakeAzureChild builds, MACs and seals a child holding a short-lived Entra
// ARM access token and optional canonical narrow scope (DECISIONS I-2338).
func (r *Ring) MakeAzureChild(b cpc.Binding, exp int64, az *connectors.AzureSpec, now time.Time) (cpc.DeriveResponse, error) {
	if err := az.Check(); err != nil {
		return cpc.DeriveResponse{}, err
	}
	cp := *az
	if len(az.Tokens) > 0 {
		cp.Tokens = make(map[string]string, len(az.Tokens))
		for k, v := range az.Tokens {
			cp.Tokens[k] = v
		}
	}
	if cp.Scope != "" {
		if def := connectors.Lookup(connectors.KindAzure); def != nil {
			cp.Scope = def.CanonicalScope(cp.Scope)
		}
	}
	return r.makeChild(b, exp, connectors.AzureARMOrigin, connectors.InjectSpec{}, nil, nil, &cp, now)
}

func (r *Ring) makeChild(b cpc.Binding, exp int64, upstream string, inj connectors.InjectSpec, sv *connectors.SigV4Spec, gs *connectors.GitHubSpec, az *connectors.AzureSpec, now time.Time) (cpc.DeriveResponse, error) {
	if b.AccountID == "" || b.ProjectID == "" || b.GuestID == "" || b.ConnectorID == "" || b.GrantID == "" {
		return cpc.DeriveResponse{}, errors.New("binding needs account, project, guest, connector and grant ids")
	}
	if max := now.Unix() + connectors.ChildLifeSeconds; exp == 0 || exp > max {
		exp = max
	}
	if exp <= now.Unix() {
		return cpc.DeriveResponse{}, errors.New("exp is in the past")
	}
	if err := checkOrigin(upstream); err != nil {
		return cpc.DeriveResponse{}, err
	}
	k := r.Active()
	c := connectors.Child{V: connectors.PayloadVersion, Class: connectors.ClassChild, SID: uuid.Must(uuid.NewV7()).String(),
		ConnectorID: b.ConnectorID, AccountID: b.AccountID, ProjectID: b.ProjectID, GuestID: b.GuestID, GrantID: b.GrantID,
		Exp: exp, Upstream: upstream, Inject: inj, SigV4: sv, GitHub: gs, Azure: az, KID: k.ID}
	mac, err := k.MACChild(c)
	if err != nil {
		return cpc.DeriveResponse{}, err
	}
	c.MAC = base64.StdEncoding.EncodeToString(mac)
	js, err := json.Marshal(c)
	if err != nil {
		return cpc.DeriveResponse{}, err
	}
	if len(js) > connectors.MaxPayloadBytes {
		return cpc.DeriveResponse{}, fmt.Errorf("child is %d bytes, over %d", len(js), connectors.MaxPayloadBytes)
	}
	sealed, err := connectors.SealTo(k.Pub, js)
	if err != nil {
		return cpc.DeriveResponse{}, err
	}
	return cpc.DeriveResponse{Child: sealed, SID: c.SID, Exp: exp, KID: k.ID}, nil
}

// Reseal opens a parent with any key and seals its plaintext to the
// active one (after a rotation).
func (r *Ring) Reseal(b []byte) ([]byte, string, error) {
	if _, err := r.OpenParent(b); err != nil {
		return nil, "", err
	}
	js, _, err := r.openAny(b)
	if err != nil {
		return nil, "", err
	}
	defer wipe(js)
	k := r.Active()
	out, err := connectors.SealTo(k.Pub, js)
	return out, k.ID, err
}

// checkOrigin accepts an https base URL (https://host[:port][/path], the
// connector's address as the owner entered it) and nothing else: no
// query, fragment or user info. The guest's path is appended to it, so
// the sealed host is the only host (proposal §5.2 item 1).
func checkOrigin(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.Contains(u.Path, "..") {
		return errors.New("upstream must be an https base URL")
	}
	return nil
}

// checkInject accepts a header that is a token and not one the proxy
// owns, a format with exactly one %s, and a credential with no line
// breaks.
func checkInject(in connectors.InjectSpec) error {
	h := textproto.CanonicalMIMEHeaderKey(in.Header)
	if h == "" || !validToken(h) || hopByHop[h] || h == "Host" || strings.HasPrefix(h, "Repose-") || strings.HasPrefix(h, "Proxy-") {
		return errors.New("inject header is not allowed")
	}
	if strings.Count(in.Fmt, "%s") != 1 || strings.Count(in.Fmt, "%") != 1 {
		return errors.New("inject format needs one %s")
	}
	if in.Token == "" || strings.ContainsAny(in.Token+in.Fmt, "\r\n\x00") {
		return errors.New("inject token is empty or has a line break")
	}
	return nil
}

func checkSigV4(sv *connectors.SigV4Spec) error {
	if sv == nil || sv.AccessKeyID == "" || sv.SecretAccessKey == "" {
		return errors.New("sigv4 needs access key and secret key")
	}
	if strings.ContainsAny(sv.AccessKeyID+sv.SecretAccessKey+sv.SessionToken, "\r\n\x00") {
		return errors.New("sigv4 credential has a line break")
	}
	if !connectors.ValidAWSRegion(sv.Region) || !connectors.ValidAWSPartition(sv.Partition) {
		return errors.New("sigv4 region or partition is not valid")
	}
	return nil
}

// injectValue is the header's value: the format with the credential in
// place of its one %s (not Sprintf: the format comes from a payload).
func injectValue(in connectors.InjectSpec) string {
	return strings.Replace(in.Fmt, "%s", in.Token, 1)
}

func validToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("()<>@,;:\\\"/[]?={}", c) >= 0 {
			return false
		}
	}
	return s != ""
}
