package connproxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestCloudflareMCPGoesToItsOwnHost: a child sealed with Cloudflare's API
// sends the MCP path to mcp.cloudflare.com and every other path to
// api.cloudflare.com, each with the child's token in place of the
// placeholder (DECISIONS I-1886). The guest names only the path.
func TestCloudflareMCPGoesToItsOwnHost(t *testing.T) {
	r := newRig(t, nil)
	var got []string
	r.s.Upstream = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		got = append(got, req.URL.Scheme+"://"+req.URL.Host+req.URL.Path+" "+req.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
	})
	b := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	d, err := r.ring.MakeChild(b, r.clock().Unix()+3600, connectors.CloudflareAPI,
		connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}, r.clock())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/mcp", "/mcp/sub", "/client/v4/accounts/a/workers/scripts", "/mcpx"} {
		if w := r.do("POST", cpc.RequestPathPrefix+conn1+p, d.Child, map[string]string{"Authorization": "Bearer " + connectors.Placeholder}); w.Code != 200 {
			t.Fatalf("%s: status %d %s", p, w.Code, w.Body)
		}
	}
	want := []string{
		"https://mcp.cloudflare.com/mcp Bearer " + goodTok,
		"https://mcp.cloudflare.com/mcp/sub Bearer " + goodTok,
		"https://api.cloudflare.com/client/v4/accounts/a/workers/scripts Bearer " + goodTok,
		"https://api.cloudflare.com/mcpx Bearer " + goodTok,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("upstream requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestRelayOriginOnlyMovesCloudflareMCP: no other sealed upstream is ever
// sent elsewhere, whatever the path.
func TestRelayOriginOnlyMovesCloudflareMCP(t *testing.T) {
	for _, c := range []struct{ up, sub, want string }{
		{connectors.CloudflareAPI, "/mcp", connectors.CloudflareMCPOrigin},
		{connectors.CloudflareAPI, "/client/v4/user", connectors.CloudflareAPI},
		{"https://coolify.example.com", "/mcp", "https://coolify.example.com"},
		{"https://grafana.example.com/grafana", "/mcp", "https://grafana.example.com/grafana"},
		{"https://api.cloudflare.com.example.com", "/mcp", "https://api.cloudflare.com.example.com"},
	} {
		if got := connectors.RelayOrigin(c.up, c.sub); got != c.want {
			t.Errorf("RelayOrigin(%q, %q) = %q, want %q", c.up, c.sub, got, c.want)
		}
	}
}
