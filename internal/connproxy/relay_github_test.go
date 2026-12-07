package connproxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// deriveGitHub asks the proxy for a GitHub child as the api does.
func deriveGitHub(t *testing.T, rg *rig, spec *connectors.GitHubSpec, extra func(*cpc.DeriveRequest)) (*httptest.ResponseRecorder, cpc.DeriveResponse) {
	t.Helper()
	req := cpc.DeriveRequest{
		GitHub:  spec,
		Binding: cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1},
		Exp:     rg.clock().Unix() + 3600,
	}
	if extra != nil {
		extra(&req)
	}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	rg.s.manage(w, httptest.NewRequest(http.MethodPost, cpc.PathDerive, bytes.NewReader(body)))
	var dr cpc.DeriveResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &dr); err != nil {
			t.Fatal(err)
		}
	}
	return w, dr
}

// DECISIONS I-1982: a GitHub child carries one token per owner; the proxy
// picks the one the request names, adds it in the form the host takes,
// and reaches only GitHub's three hosts and its MCP server. The caller's
// Authorization never reaches GitHub.
func TestRelayGitHubByOwnerAndHost(t *testing.T) {
	type seen struct{ host, path, auth string }
	var got []seen
	rg := newRig(t, nil)
	rg.s.Upstream = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		got = append(got, seen{req.URL.Host, req.URL.Path, req.Header.Get("Authorization")})
		if req.Body != nil {
			_, _ = io.Copy(io.Discard, req.Body)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	spec := &connectors.GitHubSpec{Targets: []connectors.GitHubTarget{{Owner: "acme", Token: "ghu_acme"}, {Owner: "beta", Token: "ghu_beta"}}}
	w, dr := deriveGitHub(t, rg, spec, nil)
	if w.Code != 200 {
		t.Fatalf("derive: %d %s", w.Code, w.Body.String())
	}
	if bytes.Contains(dr.Child, []byte("ghu_")) {
		t.Fatal("a token is readable in the child")
	}
	basic := func(tok string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	}
	cases := []struct {
		host, owner, path string
		want              seen
	}{
		{"github.com", "beta", "/beta/lib.git/info/refs", seen{"github.com", "/beta/lib.git/info/refs", basic("ghu_beta")}},
		{"api.github.com", "", "/user", seen{"api.github.com", "/user", "Bearer ghu_acme"}},
		{"uploads.github.com", "beta", "/repos/beta/lib/releases/1/assets", seen{"uploads.github.com", "/repos/beta/lib/releases/1/assets", "Bearer ghu_beta"}},
		{"api.github.com", "stranger", "/repos/stranger/x", seen{"api.github.com", "/repos/stranger/x", "Bearer ghu_acme"}},
		{"", "beta", "/mcp/", seen{"api.githubcopilot.com", "/mcp/", "Bearer ghu_beta"}},
	}
	for _, c := range cases {
		hdr := map[string]string{"Authorization": "token repose-connector"}
		if c.host != "" {
			hdr[connectors.HeaderGitHubHost] = c.host
		}
		if c.owner != "" {
			hdr[connectors.HeaderGitHubOwner] = c.owner
		}
		got = nil
		w := rg.do(http.MethodGet, "/r/"+conn1+c.path, dr.Child, hdr)
		if w.Code != 200 || len(got) != 1 || got[0] != c.want {
			t.Fatalf("%s %s: %d %+v, want %+v (%s)", c.host, c.owner, w.Code, got, c.want, w.Body.String())
		}
	}
	// Any other host is refused before anything leaves.
	got = nil
	w = rg.do(http.MethodGet, "/r/"+conn1+"/x", dr.Child, map[string]string{connectors.HeaderGitHubHost: "evil.example.com"})
	if w.Code != http.StatusBadRequest || len(got) != 0 {
		t.Fatalf("other host: %d %+v", w.Code, got)
	}
}

// A push's pack may pass the 10 MiB cap other relayed bodies keep; the
// API's bodies may not.
func TestRelayGitHubPushBodyCap(t *testing.T) {
	rg := newRig(t, nil)
	var n int64
	rg.s.Upstream = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var err error
		if n, err = io.Copy(io.Discard, req.Body); err != nil {
			return nil, err // as net/http's transport does
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	_, dr := deriveGitHub(t, rg, &connectors.GitHubSpec{Targets: []connectors.GitHubTarget{{Owner: "acme", Token: "ghu_acme"}}}, nil)
	big := strings.Repeat("x", 11<<20)
	send := func(host string) int {
		req := httptest.NewRequest(http.MethodPost, "/r/"+conn1+"/acme/app.git/git-receive-pack", strings.NewReader(big))
		req.ContentLength = int64(len(big))
		req.Header.Set(connectors.HeaderSource, "guest="+guest1)
		req.Header.Set(connectors.HeaderSealed, string(dr.Child))
		req.Header.Set(connectors.HeaderGitHubHost, host)
		w := httptest.NewRecorder()
		rg.s.ServeHTTP(w, req)
		return w.Code
	}
	if code := send("github.com"); code != 200 || n != int64(len(big)) {
		t.Fatalf("push of 11 MiB: %d, %d bytes reached GitHub", code, n)
	}
	n = 0
	if code := send("api.github.com"); code == 200 || n == int64(len(big)) {
		t.Fatalf("api body of 11 MiB: %d, %d bytes", code, n)
	}
}

// The proxy refuses a GitHub spec it should not seal.
func TestDeriveGitHubRefusals(t *testing.T) {
	rg := newRig(t, nil)
	for name, c := range map[string]struct {
		spec  *connectors.GitHubSpec
		extra func(*cpc.DeriveRequest)
	}{
		"no target":    {&connectors.GitHubSpec{}, nil},
		"owner twice":  {&connectors.GitHubSpec{Targets: []connectors.GitHubTarget{{Owner: "a", Token: "t"}, {Owner: "a", Token: "u"}}}, nil},
		"upper owner":  {&connectors.GitHubSpec{Targets: []connectors.GitHubTarget{{Owner: "Acme", Token: "t"}}}, nil},
		"token spaces": {&connectors.GitHubSpec{Targets: []connectors.GitHubTarget{{Owner: "a", Token: "t t"}}}, nil},
		"with sigv4": {&connectors.GitHubSpec{Targets: []connectors.GitHubTarget{{Owner: "a", Token: "t"}}}, func(r *cpc.DeriveRequest) {
			r.SigV4 = &connectors.SigV4Spec{AccessKeyID: "A", SecretAccessKey: "s", Region: "us-east-1", Partition: "aws"}
		}},
	} {
		if w, _ := deriveGitHub(t, rg, c.spec, c.extra); w.Code == 200 {
			t.Errorf("%s: derived", name)
		}
	}
}
