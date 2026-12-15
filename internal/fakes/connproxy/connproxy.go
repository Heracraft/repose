// Package connproxy is a fake connector proxy for tests: an HTTP server
// with the management routes of docs/interfaces/connector-proxy.md, a real
// X25519 key, and a fake provider behind it. It opens the parents the api
// seals, so a test proves the api sealed to the right key; it makes real
// sealed children, MACed under its own key; it counts every call, keeps
// every mint and revoke, and can go down. It refuses what the proxy
// refuses: a blob that does not open (bad_seal), a child where a parent
// belongs, a parent where a child belongs, and a kind with no mint.
package connproxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/nacl/box"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

type key struct {
	kid  string
	pub  *[32]byte
	priv *[32]byte
	mac  []byte
}

// Mint is one mint the fake provider saw.
type Mint struct {
	Kind, Scope, Name, Handle, GrantID string
	SecondsToLive                      int64
	Token                              string
	Plaintext                          bool
}

// Fake is the fake proxy.
type Fake struct {
	srv *httptest.Server

	mu       sync.Mutex
	keys     []*key // [0] is active
	calls    map[string]int
	down     bool
	mints    []Mint
	revoked  []string
	live     map[string]Mint // provider children not yet revoked, by handle
	nextMint int
	now      func() time.Time
	// Cache is the MCP cache /v1/check returns for a check with mcp_path.
	Cache json.RawMessage
	// RevokeRefused makes the provider refuse every revoke, as it does
	// once the owner deleted the parent token there.
	RevokeRefused bool
	// FailMintAfter, when > 0, makes the n-th mint fail after it reached
	// the provider (the child exists, the answer is lost): the crash
	// between mint and insert that the daily sweep catches.
	FailMintAfter int
	// MCPOff: the provider's MCP server does not answer (a Coolify with
	// MCP off): a check with mcp_path fails at that path after every REST
	// check passed, as the proxy answers it.
	MCPOff bool
	// MCPStatus is the status a failing MCP path answers with: 404 (MCP
	// off) unless set; 502 is a provider that did not answer in time.
	MCPStatus int
}

// New starts a fake proxy. Close it with Close.
func New() *Fake {
	f := &Fake{calls: map[string]int{}, live: map[string]Mint{}, now: time.Now,
		Cache: json.RawMessage(`{"protocolVersion":"2025-06-18","initialize":{"serverInfo":{"name":"fake","version":"1"}},"tools":[{"name":"deploy","description":"Deploy an application"}],"fetched":"2026-11-30T00:00:00Z"}`)}
	f.keys = []*key{newKey()}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func newKey() *key {
	pub, priv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	m := make([]byte, 32)
	_, _ = rand.Read(m)
	return &key{kid: uuid.Must(uuid.NewV7()).String(), pub: pub, priv: priv, mac: m}
}

// URL is the fake's base URL.
func (f *Fake) URL() string { return f.srv.URL }

// Client is a connproxyclient.Client for the fake.
func (f *Fake) Client() *cpc.Client { return cpc.New(f.srv.URL, f.srv.Client()) }

// Close stops the fake.
func (f *Fake) Close() { f.srv.Close() }

// PublicKey is the active key's public half, which the api seals to.
func (f *Fake) PublicKey() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.keys[0].pub[:]...)
}

// KID is the active key's id.
func (f *Fake) KID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys[0].kid
}

// SetDown makes every request fail as an unreachable proxy does (the
// connection is closed with no answer).
func (f *Fake) SetDown(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

// SetNow replaces the fake's clock.
// SetMCPOff turns the provider's MCP server off or on.
func (f *Fake) SetMCPOff(off bool) { f.mu.Lock(); f.MCPOff = off; f.mu.Unlock() }

func (f *Fake) SetNow(now func() time.Time) {
	f.mu.Lock()
	f.now = now
	f.mu.Unlock()
}

// Calls is how many requests path has had (connproxyclient.Path*).
func (f *Fake) Calls(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

// Mints are every mint, in order.
func (f *Fake) Mints() []Mint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Mint(nil), f.mints...)
}

// Revoked are the handles revoked, in order.
func (f *Fake) Revoked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

// Live are the provider children not revoked, sorted by handle.
func (f *Fake) Live() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for h := range f.live {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// OpenChild opens and checks a child the fake made, as the proxy would on
// the request path.
func (f *Fake) OpenChild(b []byte) (connectors.Child, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var c connectors.Child
	js, k, err := f.open(b)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(js, &c); err != nil {
		return c, err
	}
	if c.Class != connectors.ClassChild {
		return c, fmt.Errorf("not a child")
	}
	want := macOf(k.mac, c)
	if !hmac.Equal([]byte(want), []byte(c.MAC)) {
		return c, fmt.Errorf("bad mac")
	}
	return c, nil
}

// OpenParent opens a parent the api sealed.
func (f *Fake) OpenParent(b []byte) (connectors.Parent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var p connectors.Parent
	js, _, err := f.open(b)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(js, &p); err != nil {
		return p, err
	}
	if p.Class != connectors.ClassParent {
		return p, fmt.Errorf("not a parent")
	}
	return p, nil
}

func (f *Fake) open(b []byte) ([]byte, *key, error) {
	for _, k := range f.keys {
		if js, err := connectors.OpenSealed(b, k.pub, k.priv); err == nil {
			return js, k, nil
		}
	}
	return nil, nil, fmt.Errorf("does not open")
}

func macOf(mk []byte, c connectors.Child) string {
	js, _ := c.Canonical()
	m := hmac.New(sha256.New, mk)
	m.Write(js)
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(cpc.ErrorBody{Error: code, Message: msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls[r.URL.Path]++
	down := f.down
	f.mu.Unlock()
	if down {
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				_ = c.Close()
				return
			}
		}
		writeErr(w, http.StatusServiceUnavailable, "down", "down")
		return
	}
	dec := func(v any) bool {
		if err := json.NewDecoder(r.Body).Decode(v); err != nil {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "bad json")
			return false
		}
		return true
	}
	switch r.URL.Path {
	case cpc.PathHealth:
		f.mu.Lock()
		k := f.keys[0]
		f.mu.Unlock()
		writeJSON(w, cpc.HealthResponse{KID: k.kid, BoxPublic: k.pub[:], Fresh: true})
	case cpc.PathCheck:
		var req cpc.CheckRequest
		if !dec(&req) {
			return
		}
		p, err := f.OpenParent(req.Parent)
		if err != nil {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
			return
		}
		if strings.HasPrefix(p.Inject.Token, "bad") {
			path := ""
			if len(req.Checks) > 0 {
				path = req.Checks[0].Path
			}
			writeJSON(w, cpc.CheckResponse{OK: false, Code: cpc.CodeUpstreamAuth, Status: 401, Failed: path})
			return
		}
		if strings.Contains(p.Upstream, "unreachable") {
			writeJSON(w, cpc.CheckResponse{OK: false, Code: cpc.CodeUpstreamUnreachable})
			return
		}
		// A "lesser" token answers no permissions, as the real proxy
		// finds when a check's Need is missing (I-1878).
		if strings.HasPrefix(p.Inject.Token, "lesser") {
			for _, c := range req.Checks {
				if len(c.Need) > 0 {
					writeJSON(w, cpc.CheckResponse{OK: false, Code: cpc.CodeMissingPermission, Status: 200, Failed: c.Path, Missing: c.Need[0]})
					return
				}
			}
		}
		resp := cpc.CheckResponse{OK: true}
		f.mu.Lock()
		off, st := f.MCPOff, f.MCPStatus
		f.mu.Unlock()
		if st == 0 {
			st = 404
		}
		if req.MCPPath != "" && off {
			code := cpc.CodeUpstreamError
			if st == 0 || st >= 500 {
				code = cpc.CodeUpstreamUnreachable
			}
			writeJSON(w, cpc.CheckResponse{OK: false, Code: code, Status: st, Failed: req.MCPPath})
			return
		}
		if req.MCPPath != "" {
			resp.MCPCache = f.Cache
		}
		writeJSON(w, resp)
	case cpc.PathDerive:
		var req cpc.DeriveRequest
		if !dec(&req) {
			return
		}
		if req.GitHub != nil {
			// As the proxy (manage.go): a GitHub grant's tokens alone.
			if len(req.Parent) > 0 || len(req.Child) > 0 || req.SigV4 != nil || req.Azure != nil || req.GitHub.Check() != nil {
				writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "bad github")
				return
			}
			cp := connectors.GitHubSpec{Targets: append([]connectors.GitHubTarget(nil), req.GitHub.Targets...)}
			writeJSON(w, f.makeChildFull(req.Binding, req.Exp, connectors.GitHubMCPOrigin, connectors.InjectSpec{}, nil, &cp, nil))
			return
		}
		if req.Azure != nil {
			if len(req.Parent) > 0 || len(req.Child) > 0 || req.SigV4 != nil || req.Azure.Check() != nil {
				writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "bad azure")
				return
			}
			cp := *req.Azure
			writeJSON(w, f.makeChildFull(req.Binding, req.Exp, connectors.AzureARMOrigin, connectors.InjectSpec{}, nil, nil, &cp))
			return
		}
		if req.SigV4 != nil && len(req.Parent) == 0 && len(req.Child) == 0 {
			if req.SigV4.AccessKeyID == "" || req.SigV4.SecretAccessKey == "" || !connectors.ValidAWSRegion(req.SigV4.Region) {
				writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "bad sigv4")
				return
			}
			host, ok := connectors.AWSUpstreamHost("aws-mcp", req.SigV4.Region, req.SigV4.Partition)
			if !ok {
				host, ok = connectors.AWSUpstreamHost("sts", req.SigV4.Region, req.SigV4.Partition)
			}
			if !ok {
				writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "bad sigv4 host")
				return
			}
			writeJSON(w, f.sigV4Child(req.Binding, req.Exp, "https://"+host, req.SigV4))
			return
		}
		var inj connectors.InjectSpec
		var upstream string
		switch {
		case len(req.Parent) > 0 && len(req.Child) == 0 && req.SigV4 == nil:
			p, err := f.OpenParent(req.Parent)
			if err != nil {
				writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
				return
			}
			inj, upstream = p.Inject, p.Upstream
		case len(req.Child) > 0 && len(req.Parent) == 0 && req.SigV4 == nil:
			c, err := f.OpenChild(req.Child)
			if err != nil {
				writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
				return
			}
			inj, upstream = c.Inject, c.Upstream
		default:
			writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "one of parent, child or sigv4")
			return
		}
		writeJSON(w, f.child(req.Binding, req.Exp, upstream, inj))
	case cpc.PathMint:
		var req cpc.MintRequest
		if !dec(&req) {
			return
		}
		p, err := f.OpenParent(req.Parent)
		if err != nil {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
			return
		}
		if req.Kind != string(connectors.KindGrafana) && req.Kind != string(connectors.KindCloudflare) {
			writeErr(w, http.StatusBadRequest, cpc.CodeUnsupported, "no mint for "+req.Kind)
			return
		}
		if !strings.HasPrefix(req.Name, connectors.MintPrefix) {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "name")
			return
		}
		// As the proxy refuses (internal/connproxy manage.go): a relayed
		// kind's token never goes back in clear, the binding must name the
		// parent's connector and account, and a child lives at most a day
		// and an hour.
		if (req.Plaintext && req.Kind == string(connectors.KindGrafana)) || p.Kind != connectors.Kind(req.Kind) ||
			req.Binding.ConnectorID != p.ConnectorID || (p.AccountID != "" && req.Binding.AccountID != p.AccountID) ||
			req.SecondsToLive <= 0 || req.SecondsToLive > connectors.MaxGrantSeconds+3600 {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadRequest, "bad mint request")
			return
		}
		f.mu.Lock()
		f.nextMint++
		n := f.nextMint
		m := Mint{Kind: req.Kind, Scope: req.Scope, Name: req.Name, Handle: fmt.Sprintf("fake-%d", n), GrantID: req.Binding.GrantID, SecondsToLive: req.SecondsToLive, Token: "minted-" + hex.EncodeToString([]byte(req.Name)), Plaintext: req.Plaintext}
		for _, x := range f.mints {
			if x.Name == req.Name {
				f.mu.Unlock()
				writeErr(w, http.StatusConflict, cpc.CodeUpstreamError, "name already used")
				return
			}
		}
		f.mints = append(f.mints, m)
		f.live[m.Handle] = m
		failNow := f.FailMintAfter > 0 && n == f.FailMintAfter
		now := f.now()
		f.mu.Unlock()
		if failNow {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
		}
		resp := cpc.MintResponse{Handle: m.Handle, TokenExpires: now.Unix() + req.SecondsToLive}
		if !req.Plaintext {
			// As the proxy: the token sealed into a child unless the api
			// asks for it in clear (Cloudflare's check child).
			inj := p.Inject
			inj.Token = m.Token
			d := f.child(req.Binding, req.Exp, p.Upstream, inj)
			resp.Child, resp.SID, resp.Exp, resp.KID = d.Child, d.SID, d.Exp, d.KID
		}
		if req.Plaintext {
			resp.PlaintextToken = m.Token
		}
		writeJSON(w, resp)
	case cpc.PathRevoke:
		var req cpc.RevokeRequest
		if !dec(&req) {
			return
		}
		if _, err := f.OpenParent(req.Parent); err != nil {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
			return
		}
		f.mu.Lock()
		if f.RevokeRefused {
			f.mu.Unlock()
			var failed []cpc.RevokeFailed
			for _, h := range req.Handles {
				failed = append(failed, cpc.RevokeFailed{Handle: h, Code: cpc.CodeUpstreamAuth})
			}
			writeJSON(w, cpc.RevokeResponse{Revoked: []string{}, Failed: failed})
			return
		}
		f.revoked = append(f.revoked, req.Handles...)
		for _, h := range req.Handles {
			delete(f.live, h)
		}
		f.mu.Unlock()
		writeJSON(w, cpc.RevokeResponse{Revoked: req.Handles})
	case cpc.PathSweep:
		var req cpc.SweepRequest
		if !dec(&req) {
			return
		}
		p, err := f.OpenParent(req.Parent)
		if err != nil {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
			return
		}
		f.mu.Lock()
		var out []cpc.ProviderChild
		for h, m := range f.live {
			if strings.HasPrefix(m.Name, req.Prefix) && m.Kind == string(p.Kind) {
				out = append(out, cpc.ProviderChild{Handle: h, Name: m.Name})
			}
		}
		f.mu.Unlock()
		sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
		writeJSON(w, cpc.SweepResponse{Children: out})
	case cpc.PathReseal:
		var req cpc.ResealRequest
		if !dec(&req) {
			return
		}
		f.mu.Lock()
		js, _, err := f.open(req.Parent)
		k := f.keys[0]
		f.mu.Unlock()
		if err != nil {
			writeErr(w, http.StatusBadRequest, cpc.CodeBadSeal, err.Error())
			return
		}
		out, _ := connectors.SealTo(k.pub, js)
		writeJSON(w, cpc.ResealResponse{Parent: out, KID: k.kid})
	case cpc.PathRotate:
		k := newKey()
		f.mu.Lock()
		f.keys = append([]*key{k}, f.keys...)
		f.mu.Unlock()
		writeJSON(w, cpc.RotateResponse{KID: k.kid, BoxPublic: k.pub[:]})
	default:
		writeErr(w, http.StatusNotFound, "not_found", "no such route")
	}
}

func (f *Fake) child(b cpc.Binding, exp int64, upstream string, inj connectors.InjectSpec) cpc.DeriveResponse {
	return f.makeChild(b, exp, upstream, inj, nil)
}

func (f *Fake) sigV4Child(b cpc.Binding, exp int64, upstream string, sv *connectors.SigV4Spec) cpc.DeriveResponse {
	cp := *sv
	if cp.Partition == "" {
		cp.Partition = "aws"
	}
	return f.makeChild(b, exp, upstream, connectors.InjectSpec{}, &cp)
}

func (f *Fake) makeChild(b cpc.Binding, exp int64, upstream string, inj connectors.InjectSpec, sv *connectors.SigV4Spec) cpc.DeriveResponse {
	return f.makeChildFull(b, exp, upstream, inj, sv, nil, nil)
}

func (f *Fake) makeChildFull(b cpc.Binding, exp int64, upstream string, inj connectors.InjectSpec, sv *connectors.SigV4Spec, gs *connectors.GitHubSpec, az *connectors.AzureSpec) cpc.DeriveResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.keys[0]
	if max := f.now().Unix() + connectors.ChildLifeSeconds; exp == 0 || exp > max {
		exp = max
	}
	c := connectors.Child{V: 1, Class: connectors.ClassChild, SID: uuid.Must(uuid.NewV7()).String(),
		ConnectorID: b.ConnectorID, AccountID: b.AccountID, ProjectID: b.ProjectID, GuestID: b.GuestID, GrantID: b.GrantID,
		Exp: exp, Upstream: upstream, Inject: inj, SigV4: sv, GitHub: gs, Azure: az, KID: k.kid}
	c.MAC = macOf(k.mac, c)
	js, _ := json.Marshal(c)
	sealed, _ := connectors.SealTo(k.pub, js)
	return cpc.DeriveResponse{Child: sealed, SID: c.SID, Exp: exp, KID: k.kid}
}
