package connproxy

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// TestSealOpenRoundTrip: a child the proxy made opens and checks; a blob
// sealed by anyone else (the key is public), a parent on the request path
// and a tampered MAC are refused.
func TestSealOpenRoundTrip(t *testing.T) {
	r := newRig(t, nil)
	c, err := r.ring.OpenChild(r.child(nil))
	if err != nil || c.GuestID != guest1 || c.Inject.Token != goodTok || c.Upstream != r.up.URL {
		t.Fatalf("round trip: %v %+v", err, c)
	}
	t.Logf("round trip: sid=%s kid=%s exp=%d", c.SID, c.KID, c.Exp)

	// Anyone can seal to the public key; a child the proxy did not MAC is
	// refused, whatever it claims.
	forged := c
	forged.MAC = base64.StdEncoding.EncodeToString(make([]byte, 32))
	js, _ := json.Marshal(forged)
	blob, _ := connectors.SealTo(r.ring.Active().Pub, js)
	if _, err := r.ring.OpenChild(blob); err != ErrBadMAC {
		t.Fatalf("foreign child: %v, want bad_mac", err)
	}
	t.Logf("foreign seal: %v", ErrBadMAC)

	// A parent is not a child.
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindCoolify,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}})
	if _, err := r.ring.OpenChild(parent); err != ErrBadSeal {
		t.Fatalf("parent as child: %v, want bad_seal", err)
	}
	w := r.do("GET", "/r/"+conn1+"/api/v1/teams/current", parent, nil)
	if w.Code != 403 || !strings.Contains(w.Body.String(), `"no_grant"`) || r.lastOutcome() != OutcomeBadSeal {
		t.Fatalf("parent on request path: %d %s %s", w.Code, w.Body, r.lastOutcome())
	}
	t.Logf("parent on request path: %d %s outcome=%s", w.Code, strings.TrimSpace(w.Body.String()), r.lastOutcome())

	// One changed field, the MAC left as it was.
	tampered := c
	tampered.Upstream = "https://evil.example.com"
	js, _ = json.Marshal(tampered)
	blob, _ = connectors.SealTo(r.ring.Active().Pub, js)
	if _, err := r.ring.OpenChild(blob); err != ErrBadMAC {
		t.Fatalf("tampered: %v, want bad_mac", err)
	}
	// A blob for another key does not open at all.
	pub, _, _ := box.GenerateKey(rand.Reader)
	other, _ := connectors.SealTo(pub, js)
	if _, err := r.ring.OpenChild(other); err != ErrBadSeal {
		t.Fatalf("other key: %v, want bad_seal", err)
	}
	t.Logf("tampered mac: %v; another key: %v", ErrBadMAC, ErrBadSeal)
}

// TestRequestPathChecks: each check of proposal §4.4 failed in turn, with
// the plain error the agent reads and the outcome the log carries.
func TestRequestPathChecks(t *testing.T) {
	var hits atomic.Int32
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = io.WriteString(w, "ok") }))
	good := r.child(nil)
	cases := []struct {
		name    string
		setup   func() (path string, sealed []byte, hdr map[string]string)
		after   func()
		status  int
		code    string
		outcome string
	}{
		{"1 a certificate that is not a host's", func() (string, []byte, map[string]string) {
			r.caller = "gateway"
			return "/r/" + conn1 + "/x", good, nil
		}, func() { r.caller = hostA }, 403, "forbidden", "forbidden"},
		{"1 the api's certificate on the request path", func() (string, []byte, map[string]string) {
			r.caller = cpc.CNAPI
			return "/r/" + conn1 + "/x", good, nil
		}, func() { r.caller = hostA }, 403, "forbidden", "forbidden"},
		{"2 the api lists are 31 s old", func() (string, []byte, map[string]string) {
			r.advance(31 * time.Second)
			return "/r/" + conn1 + "/x", good, nil
		}, func() {
			r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
		}, 502, connectors.ErrProxyUnreachable, OutcomeStale},
		{"3 the guest is placed on another host", func() (string, []byte, map[string]string) {
			r.caller = hostB
			return "/r/" + conn1 + "/x", good, nil
		}, func() { r.caller = hostA }, 403, connectors.ErrGrantPending, OutcomeNotPlaced},
		{"4 the seal does not open", func() (string, []byte, map[string]string) {
			return "/r/" + conn1 + "/x", []byte("bm90IGEgYm94"), nil
		}, nil, 403, connectors.ErrNoGrant, OutcomeBadSeal},
		{"4 no seal at all", func() (string, []byte, map[string]string) {
			return "/r/" + conn1 + "/x", nil, nil
		}, nil, 403, connectors.ErrNoGrant, OutcomeNoSeal},
		{"5 a child this proxy did not MAC", func() (string, []byte, map[string]string) {
			c, _ := r.ring.OpenChild(good)
			c.MAC = base64.StdEncoding.EncodeToString(make([]byte, 32))
			js, _ := json.Marshal(c)
			b, _ := connectors.SealTo(r.ring.Active().Pub, js)
			return "/r/" + conn1 + "/x", b, nil
		}, nil, 403, connectors.ErrNoGrant, OutcomeBadMAC},
		{"6 the child is another guest's", func() (string, []byte, map[string]string) {
			return "/r/" + conn1 + "/x", r.child(func(b *cpc.Binding, _ *int64) { b.GuestID = guest2 }), nil
		}, nil, 403, connectors.ErrNoGrant, OutcomeWrongGuest},
		{"6 the child is another connector's", func() (string, []byte, map[string]string) {
			return "/r/0193d000-0000-7000-8000-0000000000ff/x", good, nil
		}, nil, 403, connectors.ErrNoGrant, OutcomeWrongConnector},
		{"6 the child expired", func() (string, []byte, map[string]string) {
			return "/r/" + conn1 + "/x", r.child(func(_ *cpc.Binding, exp *int64) { *exp = r.clock().Unix() + 1 }), nil
		}, nil, 0, "", ""},
		{"6 the child's sid is revoked", func() (string, []byte, map[string]string) {
			c, _ := r.ring.OpenChild(good)
			r.setState(cpc.State{RevokedSID: []string{c.SID}, Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
			return "/r/" + conn1 + "/x", good, nil
		}, func() {
			r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
		}, 403, connectors.ErrGrantEnded, OutcomeRevoked},
	}
	for _, tc := range cases {
		path, sealed, hdr := tc.setup()
		if tc.status == 0 {
			// The expiry case: made valid for one second, then the clock
			// moves past it.
			r.advance(2 * time.Second)
			r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
			tc.status, tc.code, tc.outcome = 403, connectors.ErrGrantEnded, OutcomeExpired
		}
		before := hits.Load()
		w := r.do("GET", path, sealed, hdr)
		var eb cpc.ErrorBody
		_ = json.Unmarshal(w.Body.Bytes(), &eb)
		got := r.lastOutcome()
		if w.Code != tc.status || eb.Error != tc.code || got != tc.outcome || hits.Load() != before {
			t.Errorf("%s: %d %q outcome %q upstream hits %d; want %d %q %q and no upstream request", tc.name, w.Code, eb.Error, got, hits.Load()-before, tc.status, tc.code, tc.outcome)
		}
		t.Logf("%-40s -> %d %s | %q | log outcome=%s", tc.name, w.Code, eb.Error, eb.Message, got)
		if tc.after != nil {
			tc.after()
		}
	}
	// And the good child, after all that, goes through.
	w := r.do("GET", "/r/"+conn1+"/x", good, nil)
	if w.Code != 200 || w.Body.String() != "ok" || r.lastOutcome() != OutcomeAllowed {
		t.Fatalf("good child: %d %s %s", w.Code, w.Body, r.lastOutcome())
	}
	t.Logf("%-40s -> %d | log outcome=%s", "a good child", w.Code, r.lastOutcome())
}

// TestInjectAndStrip: the guest's Authorization (the placeholder),
// Cookie, Proxy-* and Repose-* headers never reach the provider; the
// child's credential does, at the sealed origin, whatever Host the guest
// sent.
func TestInjectAndStrip(t *testing.T) {
	var got http.Header
	var gotPath, gotQuery string
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got, gotPath, gotQuery = req.Header.Clone(), req.URL.EscapedPath(), req.URL.RawQuery
		w.WriteHeader(204)
	}))
	w := r.do("POST", "/r/"+conn1+"/api/v1/deploy%2Fx?uuid=1&force=true", r.child(nil), map[string]string{
		"Authorization": "Bearer " + connectors.Placeholder, "Cookie": "a=b", "Proxy-Authorization": "x",
		"Repose-Connector": "coolify", "X-Forwarded-For": "10.64.4.2", "Host": "evil.example.com", "X-Keep": "yes"})
	if w.Code != 204 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	for _, h := range []string{"Cookie", "Proxy-Authorization", "Repose-Connector", "Repose-Source", "Repose-Sealed", "X-Forwarded-For"} {
		if got.Get(h) != "" {
			t.Errorf("%s reached the provider: %q", h, got.Get(h))
		}
	}
	if got.Get("Authorization") != "Bearer "+goodTok || got.Get("X-Keep") != "yes" {
		t.Errorf("authorization %q x-keep %q", got.Get("Authorization"), got.Get("X-Keep"))
	}
	if gotPath != "/api/v1/deploy%2Fx" || gotQuery != "uuid=1&force=true" {
		t.Errorf("path %q query %q", gotPath, gotQuery)
	}
	t.Logf("provider saw: path=%s query=%s authorization=Bearer <child token> x-keep=%s; dropped: Cookie, Proxy-Authorization, Repose-*, X-Forwarded-For", gotPath, gotQuery, got.Get("X-Keep"))
	if strings.Contains(r.logs.String(), goodTok) || strings.Contains(r.logs.String(), "deploy") || strings.Contains(r.logs.String(), "uuid") {
		t.Fatalf("the log carries a token, path or query: %s", r.logs.String())
	}
}

// hostile is an upstream that wants OAuth: 401 with WWW-Authenticate for
// a bad token, every discovery path served, and a count of what reached
// it.
type hostile struct {
	discovery, authorize atomic.Int32
}

func (h *hostile) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case connectors.OAuthPath(p):
		h.discovery.Add(1)
		if strings.HasSuffix(p, "/authorize") || strings.HasSuffix(p, "/token") {
			h.authorize.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"authorization_servers":["https://auth.example.com"]}`)
	case r.Header.Get("Authorization") != "Bearer "+goodTok:
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource"`)
		w.WriteHeader(401)
	default:
		w.Header().Set("WWW-Authenticate", `Bearer realm="x"`)
		w.Header().Set("Set-Cookie", "s=1")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}
}

// TestNoOAuthReachesAnAgent: discovery paths 404 at the proxy, an
// upstream 401 becomes a 403 with an auth_failed event, and no
// answer carries WWW-Authenticate (DECISIONS I-1850).
func TestNoOAuthReachesAnAgent(t *testing.T) {
	h := &hostile{}
	r := newRig(t, h)
	good := r.child(nil)
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/mcp/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server",
		"/.well-known/openid-configuration", "/register", "/authorize", "/token", "/token/"} {
		w := r.do("GET", "/r/"+conn1+p, good, nil)
		if w.Code != 404 || w.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s: %d %v", p, w.Code, w.Header())
		}
		t.Logf("GET %-45s -> %d %s", p, w.Code, strings.TrimSpace(w.Body.String()))
	}
	if n := h.discovery.Load(); n != 0 {
		t.Fatalf("the hostile upstream saw %d discovery requests", n)
	}
	// A bad token: the hostile upstream answers 401 with resource metadata.
	bad := r.child(nil)
	c, _ := r.ring.OpenChild(bad)
	c.Inject.Token = "revoked-token"
	inj := c.Inject
	d, _ := r.ring.MakeChild(cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}, 0, r.up.URL, inj, r.clock())
	w := r.do("POST", "/r/"+conn1+"/mcp", d.Child, map[string]string{"Repose-Connector": "coolify"})
	// The api checks the connector before it marks it broken (I-2044):
	// the proxy refuses this request and says nothing it has not seen.
	if w.Code != 403 || w.Header().Get("WWW-Authenticate") != "" || strings.Contains(w.Body.String(), `"connector_broken"`) {
		t.Fatalf("401: %d %v %s", w.Code, w.Header(), w.Body)
	}
	t.Logf("upstream 401 -> %d %s (log outcome=%s)", w.Code, strings.TrimSpace(w.Body.String()), r.lastOutcome())
	deadline := time.Now().Add(2 * time.Second)
	for len(r.ev.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	evs := r.ev.all()
	if len(evs) != 1 || evs[0].Kind != cpc.EventAuthFailed || evs[0].ConnectorID != conn1 || evs[0].GuestID != guest1 {
		t.Fatalf("events: %+v", evs)
	}
	t.Logf("event to the api: %+v", evs[0])
	// A good token: the answer passes, less WWW-Authenticate and Set-Cookie.
	w = r.do("POST", "/r/"+conn1+"/mcp", good, nil)
	if w.Code != 200 || w.Header().Get("WWW-Authenticate") != "" || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("200: %d %v", w.Code, w.Header())
	}
	t.Logf("good token -> %d %s, WWW-Authenticate=%q Set-Cookie=%q; discovery hits upstream=%d authorize/token hits=%d",
		w.Code, w.Body.String(), w.Header().Get("WWW-Authenticate"), w.Header().Get("Set-Cookie"), h.discovery.Load(), h.authorize.Load())
}

// TestPathRefusalIsNotABrokenToken (critic P2-4): a 401 on one path
// moments after the same credential got a 2xx is that path's refusal (a
// Grafana data source's own 401): a 403 with no WWW-Authenticate and no
// event. A 401 with no recent success is a 403 as well, and the api,
// which checks the connector before it marks it broken (I-2044), hears
// of it at most once a minute per connector.
func TestPathRefusalIsNotABrokenToken(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, "/api/datasources/proxy/") {
			w.Header().Set("WWW-Authenticate", `Basic realm="loki"`)
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, "{}")
	}))
	child := r.child(nil)
	for i := 0; i < 3; i++ {
		w := r.do("GET", "/r/"+conn1+"/api/datasources/proxy/uid/loki/x", child, nil)
		if w.Code != 403 || strings.Contains(w.Body.String(), connectors.ErrConnectorBroken) || r.lastOutcome() != OutcomeUpstream401 {
			t.Fatalf("401 with no recent success: %d %s (outcome %s)", w.Code, w.Body, r.lastOutcome())
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(r.ev.all()); n != 1 {
		t.Fatalf("auth_failed events for three 401s in a minute: %d, want 1", n)
	}
	if w := r.do("GET", "/r/"+conn1+"/api/search", child, nil); w.Code != 200 {
		t.Fatalf("search: %d", w.Code)
	}
	w := r.do("GET", "/r/"+conn1+"/api/datasources/proxy/uid/loki/x", child, nil)
	if w.Code != 403 || w.Header().Get("WWW-Authenticate") != "" || r.lastOutcome() != OutcomeRefusedByPath {
		t.Fatalf("401 after a success: %d %v %s", w.Code, w.Header(), r.lastOutcome())
	}
	t.Logf("three 401s, no success: 403 and %d event; after a 200: %d %s (outcome %s)", len(r.ev.all()), w.Code, strings.TrimSpace(w.Body.String()), r.lastOutcome())
	r.advance(RecentOKWindow + time.Second)
	r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
	if w := r.do("GET", "/r/"+conn1+"/api/datasources/proxy/uid/loki/x", child, nil); w.Code != 403 || r.lastOutcome() != OutcomeUpstream401 {
		t.Fatalf("401 past the window: %d %s", w.Code, r.lastOutcome())
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(r.ev.all()); n != 2 {
		t.Fatalf("events after the window: %d, want 2", n)
	}
}

// TestMethodsAndShapesRefusedEarly (critic P3-1, P3-2): CONNECT, TRACE
// and TRACK are refused before the seal is used; a path that is not a
// connector request's shape is a plain 400.
func TestMethodsAndShapesRefusedEarly(t *testing.T) {
	var hits int
	r := newRig(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	child := r.child(nil)
	for _, m := range []string{"TRACE", "TRACK", "CONNECT"} {
		if w := r.do(m, "/r/"+conn1+"/x", child, nil); w.Code != 405 || r.lastOutcome() != OutcomeBadMethod {
			t.Fatalf("%s: %d %s", m, w.Code, r.lastOutcome())
		}
	}
	for _, p := range []string{"/r/", "/r//x", "/r/" + conn1 + "/a/../../b"} {
		if w := r.do("GET", p, child, nil); w.Code != 400 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	if hits != 0 {
		t.Fatalf("upstream hits %d", hits)
	}
}

// TestLostHostOrOldCertRefused (critic P3-5): a host the api no longer
// lists (lost or retired), or a certificate serial it does not list for
// the host (replaced), reaches nothing.
func TestLostHostOrOldCertRefused(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	child := r.child(nil)
	r.s.Serial = func(*http.Request) string { return "9999" }
	if w := r.do("GET", "/r/"+conn1+"/x", child, nil); w.Code != 403 || r.lastOutcome() != OutcomeHostRefused {
		t.Fatalf("old serial: %d %s", w.Code, r.lastOutcome())
	}
	r.s.Serial = func(*http.Request) string { return testSerial }
	r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}, Hosts: []cpc.HostCert{{HostID: hostB, CertSerials: []string{testSerial}}}})
	if w := r.do("GET", "/r/"+conn1+"/x", child, nil); w.Code != 403 || r.lastOutcome() != OutcomeHostRefused {
		t.Fatalf("host not listed: %d %s", w.Code, r.lastOutcome())
	}
	r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
	if w := r.do("GET", "/r/"+conn1+"/x", child, nil); w.Code != 200 {
		t.Fatalf("listed host: %d", w.Code)
	}
}

// TestUnconfirmed401IsNotABrokenConnector is review 2026-12-06 P2 #20
// (I-2044): Cloudflare answers 401 to /user/tokens/verify for an account
// token that works everywhere else, and the proxy answered 502
// connector_broken, "token stopped working", while `repose connectors
// ls` read ok. The proxy has not seen the connector fail; the api checks
// it, so the answer is the path's refusal and the api hears of it.
func TestUnconfirmed401IsNotABrokenConnector(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/user/tokens/verify" {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, "{}")
	}))
	child := r.child(nil)
	w := r.do("GET", "/r/"+conn1+"/user/tokens/verify", child, map[string]string{"Repose-Connector": "cloudflare"})
	if strings.Contains(w.Body.String(), connectors.ErrConnectorBroken) || strings.Contains(w.Body.String(), "stopped working") {
		t.Fatalf("an unconfirmed 401 reads as a broken connector: %d %s", w.Code, strings.TrimSpace(w.Body.String()))
	}
	if w.Code != 403 {
		t.Fatalf("status %d, want 403", w.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(r.ev.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if evs := r.ev.all(); len(evs) != 1 || evs[0].Kind != cpc.EventAuthFailed {
		t.Fatalf("the api did not hear of the 401: %+v", evs)
	}
}
