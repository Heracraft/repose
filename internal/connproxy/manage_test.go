package connproxy

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// grafanaDouble is Grafana's service account token API.
type grafanaDouble struct {
	mu     sync.Mutex
	next   int
	tokens map[string]map[string]string // sa -> token id -> name
	keys   map[string]string            // token value -> "sa:id"
	parent string
	named  map[string][2]string // service account name -> {id, role}
	perms  string               // the parent token's permissions map
	made   int                  // service accounts created
}

func newGrafana() *grafanaDouble {
	return &grafanaDouble{tokens: map[string]map[string]string{"7": {}, "8": {}}, keys: map[string]string{}, parent: "glsa_parent",
		perms: `{"serviceaccounts:read":[],"serviceaccounts:write":[],"serviceaccounts:create":[]}`}
}

func (g *grafanaDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if auth != g.parent {
		// A minted child may read, never mint.
		if _, ok := g.keys[auth]; !ok || len(parts) >= 4 {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{"dashboards":[]}`)
		return
	}
	if r.URL.Path == "/api/access-control/user/permissions" {
		_, _ = io.WriteString(w, g.perms)
		return
	}
	if len(parts) == 2 && r.Method == "POST" {
		var in struct{ Name, Role string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if _, ok := g.named[in.Name]; ok {
			w.WriteHeader(400)
			return
		}
		g.made++
		id := fmt.Sprint(100 + g.made)
		if g.named == nil {
			g.named = map[string][2]string{}
		}
		g.named[in.Name] = [2]string{id, in.Role}
		g.tokens[id] = map[string]string{}
		_, _ = fmt.Fprintf(w, `{"id":%s,"name":%q,"role":%q}`, id, in.Name, in.Role)
		return
	}
	if len(parts) == 3 && parts[2] == "search" {
		var out []map[string]any
		for n, a := range g.named {
			if strings.Contains(n, r.URL.Query().Get("query")) {
				out = append(out, map[string]any{"id": json.Number(a[0]), "name": n, "role": a[1]})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"serviceAccounts": out})
		return
	}
	if len(parts) < 4 || parts[0] != "api" || parts[1] != "serviceaccounts" || parts[3] != "tokens" {
		_, _ = io.WriteString(w, `{"totalCount":2}`)
		return
	}
	sa := parts[2]
	if g.tokens[sa] == nil {
		w.WriteHeader(404)
		return
	}
	switch {
	case r.Method == "POST":
		var in struct {
			Name          string `json:"name"`
			SecondsToLive int64  `json:"secondsToLive"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.next++
		id := fmt.Sprint(g.next)
		g.tokens[sa][id] = in.Name
		key := "glsa_child_" + id
		g.keys[key] = sa + ":" + id
		_, _ = fmt.Fprintf(w, `{"id":%s,"name":%q,"key":%q}`, id, in.Name, key)
	case r.Method == "GET":
		var out []map[string]any
		for id, name := range g.tokens[sa] {
			out = append(out, map[string]any{"id": json.Number(id), "name": name})
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == "DELETE" && len(parts) == 5:
		if _, ok := g.tokens[sa][parts[4]]; !ok {
			w.WriteHeader(404)
			return
		}
		delete(g.tokens[sa], parts[4])
		for k, v := range g.keys {
			if v == sa+":"+parts[4] {
				delete(g.keys, k)
			}
		}
	}
}

func (r *rig) manage(path string, in any) (int, []byte) {
	r.t.Helper()
	b, _ := json.Marshal(in)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	w := httptest.NewRecorder()
	r.caller = cpc.CNAPI
	r.s.ServeHTTP(w, req)
	r.caller = hostA
	return w.Code, w.Body.Bytes()
}

// TestGrafanaMintRevokeSweep: a mint opens the parent, mints on the
// scope's service account under the given name, and answers a child
// sealed around the token, never the token; the child works on the
// request path; revoke deletes each handle (one already gone counts);
// sweep lists repose's children only.
func TestGrafanaMintRevokeSweep(t *testing.T) {
	g := newGrafana()
	r := newRig(t, g)
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindGrafana,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: g.parent}, Mint: map[string]string{"viewer": "7", "editor": "8"}})
	bind := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	name := connectors.MintName(conn1, grant1, 1)
	st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: "viewer", Name: name, SecondsToLive: 3600, Binding: bind})
	var mr cpc.MintResponse
	_ = json.Unmarshal(body, &mr)
	if st != 200 || mr.Handle != "7:1" || len(mr.Child) == 0 || mr.PlaintextToken != "" || strings.Contains(string(body), "glsa_child") {
		t.Fatalf("mint: %d %s", st, body)
	}
	t.Logf("mint: %d handle=%s sid=%s exp=%d token_expires=%d (no token in the answer)", st, mr.Handle, mr.SID, mr.Exp, mr.TokenExpires)
	if g.tokens["7"]["1"] != name {
		t.Fatalf("grafana holds %v", g.tokens)
	}
	// The child reads Grafana through the request path, the placeholder
	// token the local server sends dropped.
	w := r.do("GET", "/r/"+conn1+"/api/search", mr.Child, map[string]string{"Authorization": "Bearer " + connectors.Placeholder})
	if w.Code != 200 {
		t.Fatalf("relayed read: %d %s", w.Code, w.Body)
	}
	// Plaintext is refused for Grafana; an unknown kind is unsupported.
	if st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: "viewer", Name: name + "x", SecondsToLive: 60, Binding: bind, Plaintext: true}); st != 400 {
		t.Fatalf("plaintext: %d %s", st, body)
	}
	if st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "coolify", Scope: "viewer", Name: name + "y", SecondsToLive: 60, Binding: bind}); st != 400 || !strings.Contains(string(body), cpc.CodeUnsupported) {
		t.Fatalf("coolify mint: %d %s", st, body)
	}
	// A token the owner made, not repose's.
	g.tokens["8"]["99"] = "owner-made"
	_, _ = r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: "editor", Name: connectors.MintName(conn1, grant1, 2), SecondsToLive: 60, Binding: bind})
	st, body = r.manage(cpc.PathSweep, cpc.SweepRequest{Parent: parent, Kind: "grafana", Prefix: connectors.MintPrefixFor(conn1)})
	var sr cpc.SweepResponse
	_ = json.Unmarshal(body, &sr)
	if st != 200 || len(sr.Children) != 2 {
		t.Fatalf("sweep: %d %s", st, body)
	}
	t.Logf("sweep: %s", strings.TrimSpace(string(body)))
	st, body = r.manage(cpc.PathRevoke, cpc.RevokeRequest{Parent: parent, Kind: "grafana", Handles: []string{"7:1", "8:3", "7:404"}})
	var rr cpc.RevokeResponse
	_ = json.Unmarshal(body, &rr)
	if st != 200 || len(rr.Revoked) != 3 || len(rr.Failed) != 0 || len(g.tokens["7"]) != 0 || g.tokens["8"]["99"] != "owner-made" {
		t.Fatalf("revoke: %d %s grafana=%v", st, body, g.tokens)
	}
	t.Logf("revoke: %s; grafana keeps %v", strings.TrimSpace(string(body)), g.tokens)
	// A sweep under another prefix is refused: it would list the owner's.
	for _, pre := range []string{"owner", connectors.MintPrefix, connectors.MintPrefixFor("0193d000-0000-7000-8000-0000000000ff")} {
		if st, _ := r.manage(cpc.PathSweep, cpc.SweepRequest{Parent: parent, Kind: "grafana", Prefix: pre}); st != 400 {
			t.Fatalf("sweep under %q: %d, want 400", pre, st)
		}
	}
	if st, _ := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: "viewer", Name: connectors.MintName("0193d000-0000-7000-8000-0000000000ff", grant1, 9), SecondsToLive: 60, Binding: bind}); st != 400 {
		t.Fatalf("mint under another connector's prefix: %d", st)
	}
	if strings.Contains(r.logs.String(), "glsa_") {
		t.Fatal("a Grafana token reached the log")
	}
}

// TestGrafanaAutoAccounts: a connector that names no service accounts
// mints on repose's own, made once per scope with the scope's role and
// found again after; sweep and revoke reach them; one with another role
// is refused (DECISIONS I-1878).
func TestGrafanaAutoAccounts(t *testing.T) {
	g := newGrafana()
	r := newRig(t, g)
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindGrafana,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: g.parent}})
	bind := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	var handles []string
	for i, scope := range []string{"viewer", "viewer", "editor"} {
		st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: scope, Name: connectors.MintName(conn1, grant1, i+1), SecondsToLive: 60, Binding: bind})
		var mr cpc.MintResponse
		_ = json.Unmarshal(body, &mr)
		if st != 200 || mr.Handle == "" {
			t.Fatalf("mint %s: %d %s", scope, st, body)
		}
		handles = append(handles, mr.Handle)
	}
	if g.made != 2 || g.named["repose-viewer"][1] != "Viewer" || g.named["repose-editor"][1] != "Editor" {
		t.Fatalf("accounts made %d: %v", g.made, g.named)
	}
	st, body := r.manage(cpc.PathSweep, cpc.SweepRequest{Parent: parent, Kind: "grafana", Prefix: connectors.MintPrefixFor(conn1)})
	var sr cpc.SweepResponse
	_ = json.Unmarshal(body, &sr)
	if st != 200 || len(sr.Children) != 3 {
		t.Fatalf("sweep: %d %s", st, body)
	}
	st, body = r.manage(cpc.PathRevoke, cpc.RevokeRequest{Parent: parent, Kind: "grafana", Handles: handles})
	var rr cpc.RevokeResponse
	_ = json.Unmarshal(body, &rr)
	if st != 200 || len(rr.Revoked) != 3 {
		t.Fatalf("revoke: %d %s", st, body)
	}
	// Not repose's account: refused.
	g.tokens["7"]["1"] = "owner-made"
	_, _ = r.manage(cpc.PathRevoke, cpc.RevokeRequest{Parent: parent, Kind: "grafana", Handles: []string{"7:1"}})
	if g.tokens["7"]["1"] != "owner-made" {
		t.Fatal("revoked on an account repose does not use")
	}
	g.named["repose-editor"] = [2]string{g.named["repose-editor"][0], "Admin"}
	if st, _ := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: "editor", Name: connectors.MintName(conn1, grant1, 9), SecondsToLive: 60, Binding: bind}); st == 200 {
		t.Fatal("minted on a repose-editor with another role")
	}
}

// TestGrafanaCheckNeedsPermissions: the connect check passes for a token
// that may make service accounts and tokens, and names the first missing
// permission for one that may not (I-1878).
func TestGrafanaCheckNeedsPermissions(t *testing.T) {
	g := newGrafana()
	r := newRig(t, g)
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindGrafana,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: g.parent}})
	d := connectors.Lookup(connectors.KindGrafana)
	check := func() cpc.CheckResponse {
		req := cpc.CheckRequest{ConnectorID: conn1, Kind: "grafana", Parent: parent}
		for _, c := range d.Checks {
			req.Checks = append(req.Checks, cpc.Check{Method: c.Method, Path: c.Path, Need: d.CheckNeed(c, map[string]string{})})
		}
		_, body := r.manage(cpc.PathCheck, req)
		var cr cpc.CheckResponse
		_ = json.Unmarshal(body, &cr)
		return cr
	}
	if cr := check(); !cr.OK {
		t.Fatalf("admin token: %+v", cr)
	}
	g.perms = `{"serviceaccounts:read":[],"serviceaccounts:write":[]}`
	if cr := check(); cr.OK || cr.Code != cpc.CodeMissingPermission || cr.Missing != "serviceaccounts:create" {
		t.Fatalf("token without create: %+v", cr)
	}
	// With both ids given, create is not needed.
	in := map[string]string{"viewer_service_account_id": "7", "editor_service_account_id": "8"}
	for _, c := range d.Checks {
		for _, k := range d.CheckNeed(c, in) {
			if k == "serviceaccounts:create" {
				t.Fatal("create needed though both ids are given")
			}
		}
	}
}

// TestDeriveAndCheck: derive binds a child to its connector and account;
// a child re-derives around the same credential; check reads the MCP
// lists through an event stream.
func TestDeriveAndCheck(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/teams/current", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodTok {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{"id":0}`)
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"protocolVersion\":\"2025-06-18\",\"serverInfo\":{\"name\":\"coolify\"}}}\n\n", m.ID)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "s1" {
				w.WriteHeader(400)
				return
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"deploy"},{"name":"list_apps"}]}}`, m.ID)
		}
	})
	r := newRig(t, mux)
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindCoolify,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}})
	st, body := r.manage(cpc.PathCheck, cpc.CheckRequest{ConnectorID: conn1, Kind: "coolify", Parent: parent,
		Checks: []cpc.Check{{Method: "GET", Path: "/api/v1/teams/current"}}, MCPPath: "/mcp"})
	var cr cpc.CheckResponse
	_ = json.Unmarshal(body, &cr)
	var cache connectors.MCPCache
	_ = json.Unmarshal(cr.MCPCache, &cache)
	if st != 200 || !cr.OK || len(cache.Tools) != 2 || cache.ProtocolVersion != "2025-06-18" {
		t.Fatalf("check: %d %s", st, body)
	}
	t.Logf("check: ok=%v tools=%d protocol=%s", cr.OK, len(cache.Tools), cache.ProtocolVersion)
	// A bad token fails the check with upstream_auth_failed.
	badParent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindCoolify,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "bad"}})
	_, body = r.manage(cpc.PathCheck, cpc.CheckRequest{ConnectorID: conn1, Kind: "coolify", Parent: badParent, Checks: []cpc.Check{{Method: "GET", Path: "/api/v1/teams/current"}}})
	_ = json.Unmarshal(body, &cr)
	if cr.OK || cr.Code != cpc.CodeUpstreamAuth || cr.Status != 401 {
		t.Fatalf("bad check: %s", body)
	}
	t.Logf("bad token check: %s", strings.TrimSpace(string(body)))

	bind := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	st, body = r.manage(cpc.PathDerive, cpc.DeriveRequest{Parent: parent, Binding: bind, Exp: r.clock().Unix() + 48*3600})
	var dr cpc.DeriveResponse
	_ = json.Unmarshal(body, &dr)
	if st != 200 || dr.Exp != r.clock().Unix()+connectors.ChildLifeSeconds {
		t.Fatalf("derive: %d %s (exp must be capped at 12 h)", st, body)
	}
	st, body = r.manage(cpc.PathDerive, cpc.DeriveRequest{Child: dr.Child, Binding: bind})
	var dr2 cpc.DeriveResponse
	_ = json.Unmarshal(body, &dr2)
	if st != 200 || dr2.SID == dr.SID {
		t.Fatalf("re-derive: %d %s", st, body)
	}
	t.Logf("derive: exp capped to now+12h; re-derive from the child: new sid %s", dr2.SID)
	// Another connector's binding, both of parent and child, a parent and
	// a child together, a child where a parent belongs (mint) are refused.
	other := bind
	other.ConnectorID = "0193d000-0000-7000-8000-0000000000ff"
	for i, req := range []any{cpc.DeriveRequest{Parent: parent, Binding: other}, cpc.DeriveRequest{Child: dr.Child, Binding: other},
		cpc.DeriveRequest{Parent: parent, Child: dr.Child, Binding: bind}} {
		if st, body := r.manage(cpc.PathDerive, req); st != 400 {
			t.Fatalf("refusal %d: %d %s", i, st, body)
		}
	}
	if st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: dr.Child, Kind: "grafana", Name: connectors.MintName(conn1, "x", 1), SecondsToLive: 1, Binding: bind}); st != 400 || !strings.Contains(string(body), cpc.CodeBadSeal) {
		t.Fatalf("child as parent: %d %s", st, body)
	}
}

// TestCallersByCertificate runs the proxy behind real mutual TLS with
// certificates from one CA: the api's reaches only the management routes,
// a host's only the request path, any other (the gateway's) nothing, and
// no certificate fails the handshake.
func TestCallersByCertificate(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	r.s.Caller, r.s.Serial = nil, nil
	ca, err := pki.Generate("repose test ca")
	if err != nil {
		t.Fatal(err)
	}
	srvCert, _ := ca.ServerTLS("127.0.0.1")
	ts := httptest.NewUnstartedServer(r.s)
	ts.TLS = TLSConfig(srvCert, ca.Pool())
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	hc, _ := ca.ClientTLS(hostA)
	leaf, _ := x509.ParseCertificate(hc.Certificate[0])
	r.extraSerials = []string{leaf.SerialNumber.String()}
	r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
	client := func(cn string) *http.Client {
		cfg := &tls.Config{RootCAs: ca.Pool(), MinVersion: tls.VersionTLS13}
		switch {
		case cn == "stale:"+hostA:
			c, _ := ca.ClientTLS(hostA)
			cfg.Certificates = []tls.Certificate{c}
		case cn == hostA:
			cfg.Certificates = []tls.Certificate{hc}
		case cn != "":
			c, _ := ca.ClientTLS(cn)
			cfg.Certificates = []tls.Certificate{c}
		}
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: true}}
	}
	get := func(cn, path string, sealed []byte) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.Header.Set(connectors.HeaderSource, "guest="+guest1)
		if sealed != nil {
			req.Header.Set(connectors.HeaderSealed, string(sealed))
		}
		resp, err := client(cn).Do(req)
		if err != nil {
			return 0, "handshake refused"
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode, resp.Proto
	}
	child := r.child(nil)
	for _, tc := range []struct {
		cn, path string
		want     int
	}{
		{cpc.CNAPI, cpc.PathHealth, 200},
		{cpc.CNAPI, "/r/" + conn1 + "/x", 403},
		{hostA, "/r/" + conn1 + "/x", 200},
		{hostA, cpc.PathHealth, 403},
		{"gateway", "/r/" + conn1 + "/x", 403},
		{"gateway", cpc.PathHealth, 403},
		{"", cpc.PathHealth, 0},
		// A second certificate for the same host the api does not list:
		// replaced, or a lost host's.
		{"stale:" + hostA, "/r/" + conn1 + "/x", 403},
	} {
		st, proto := get(tc.cn, tc.path, child)
		if st != tc.want {
			t.Errorf("%q %s: %d, want %d", tc.cn, tc.path, st, tc.want)
		}
		t.Logf("client cn=%-38q %-48s -> %d %s", tc.cn, tc.path, st, proto)
	}
}

// TestMintedKindsNeverDeriveFromTheParent (critic P3-3, P3-4): a Grafana
// parent (a token that makes tokens) never goes into a child through
// /v1/derive; a revoke handle naming a service account that is not the
// connector's is refused.
func TestMintedKindsNeverDeriveFromTheParent(t *testing.T) {
	g := newGrafana()
	g.tokens["9"] = map[string]string{"5": "someone-elses"}
	r := newRig(t, g)
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindGrafana,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: g.parent}, Mint: map[string]string{"viewer": "7", "editor": "8"}})
	bind := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	if st, body := r.manage(cpc.PathDerive, cpc.DeriveRequest{Parent: parent, Binding: bind}); st != 400 || !strings.Contains(string(body), cpc.CodeUnsupported) {
		t.Fatalf("derive from a Grafana parent: %d %s", st, body)
	}
	_, body := r.manage(cpc.PathRevoke, cpc.RevokeRequest{Parent: parent, Kind: "grafana", Handles: []string{"9:5"}})
	var rr cpc.RevokeResponse
	_ = json.Unmarshal(body, &rr)
	if len(rr.Revoked) != 0 || len(rr.Failed) != 1 || g.tokens["9"]["5"] == "" {
		t.Fatalf("revoke of another account's token: %s, grafana %v", body, g.tokens["9"])
	}
	t.Logf("derive from a Grafana parent refused; revoke 9:5 -> %s", strings.TrimSpace(string(body)))
}
