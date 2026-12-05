package connectors

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Probe (critic cr-cn-guest): a web page the guest's browser loads (the
// agents drive Chromium) can send a request to 127.0.0.1:9228, or reach
// it after DNS rebinding with Host: evil.example. guestd attaches the
// sealed child and the proxy adds the token. A loopback-only service that
// spends a credential should refuse a foreign Host and a cross-site
// Origin / Sec-Fetch-Site.
func TestProbeForeignHostOrOriginIsRefused(t *testing.T) {
	h, _ := newTestHandler(t)
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}}
	h.DialHost = host.dial
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{coolify("live", "U0VBTEVE")}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		hdr  map[string]string
		host string
	}{
		{"dns rebinding: Host evil.example", nil, "evil.example:9228"},
		{"cross-site fetch: Origin https://evil.example", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, ""},
	}
	for _, c := range cases {
		before := host.dials.Load()
		req, _ := http.NewRequest("POST", base+"/coolify/api/v1/deploy?uuid=x", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "text/plain")
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		if c.host != "" {
			req.Host = c.host
		}
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		t.Logf("%s: status %d, hostd dials %d", c.name, resp.StatusCode, host.dials.Load()-before)
		if host.dials.Load() != before {
			t.Errorf("%s: relayed to the proxy with the sealed child (status %d)", c.name, resp.StatusCode)
		}
	}
}

// Probe (critic cr-cn-guest): env.json carries a direct connector's env,
// which for Cloudflare is CLOUDFLARE_API_TOKEN={token} (slice D). It is
// written 0444, readable by every user in the guest; the proposal's
// §3.3 says connector files are 0400 dev.
func TestProbeEnvJSONIsNotWorldReadable(t *testing.T) {
	h, _ := newTestHandler(t)
	d := &hostdv1.ConnectorDelivery{Name: "cloudflare", ConnectorId: "c2", Kind: "cloudflare", Transport: "direct", Grant: "live", State: "ok",
		DirectOrigin: "https://mcp.cloudflare.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s",
		Env: []*hostdv1.ConnectorEnv{{Name: "CLOUDFLARE_API_TOKEN", Value: "cf-child-token"}}}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{d}); err != nil {
		t.Fatal(err)
	}
	m := mode(t, filepath.Join(h.Dir(), "cloudflare", "env.json"))
	t.Logf("env.json mode %o", m)
	if m&0o004 != 0 {
		t.Errorf("env.json with a token value is world-readable (%o)", m)
	}
}

// Probe (critic cr-cn-guest): after a guestd restart (a base switch that
// upgrades guestd) a direct connector's origin, header and format are
// gone, so GitHub and Cloudflare answer "The connector proxy did not
// answer" until the next UpdateConnectors. hostd re-sends the set only
// at boot and on UpdateConnectors, not at a reconnect.
func TestProbeDirectSurvivesRestart(t *testing.T) {
	h, p := newTestHandler(t)
	d := &hostdv1.ConnectorDelivery{Name: "github", ConnectorId: "c3", Kind: "github", Transport: "direct", Grant: "live", State: "ok",
		DirectOrigin: "https://api.githubcopilot.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s",
		Files: []*hostdv1.ConnectorFile{{Name: "token", Value: []byte("ghs_x")}}}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{d}); err != nil {
		t.Fatal(err)
	}
	h2 := New(p, nil, quiet(), nil)
	h2.Restore()
	e, ok, _ := h2.lookup("github")
	t.Logf("restored: ok=%v origin=%q header=%q", ok, e.DirectOrigin, e.DirectHeader)
	if !ok || e.DirectOrigin == "" {
		t.Errorf("the direct connector lost its origin across a guestd restart; calls read proxy_unreachable")
	}
}
