package connectors_test

import (
	"testing"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
)

// TestCloudflareNarrowAsksAddUp (DECISIONS I-1912): a narrow scope is
// stored and minted in its canonical form; a part no product has is no
// scope; an ask on a machine that holds a narrow grant asks for both.
func TestCloudflareNarrowAsksAddUp(t *testing.T) {
	e := newDEnv(t)
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "cloudflare", Inputs: map[string]string{"account_id": "0123456789abcdef0123456789abcdef"}, Token: "cf-parent"}); err != nil {
		t.Fatal(err)
	}
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "cloudflare", "Workers:Edit", 0)
	if err != nil || ask.Unknown || ask.Scope != "workers:edit" {
		t.Fatalf("a narrow ask: %+v (%v)", ask, err)
	}
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "cloudflare", "workers:admin", 0); err != nil || !ask.Unknown {
		t.Fatalf("workers:admin: %+v (%v)", ask, err)
	}
	if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "cloudflare", ProjectID: e.proj, Scope: "Workers:Edit", Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	ms := e.proxy.Mints()
	if len(ms) == 0 || ms[len(ms)-1].Scope != "workers:edit" {
		t.Fatalf("minted %+v", ms)
	}
	if n := e.count("select count(*) from connector_grants where ended_at is null and scope = 'workers:edit'"); n != 1 {
		t.Fatalf("%d live workers:edit grants", n)
	}
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "cloudflare", "dns:edit:Example.com", 0)
	if err != nil || ask.Scope != "dns:edit:example.com,workers:edit" {
		t.Fatalf("the second ask: %+v (%v)", ask, err)
	}
	if ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "cloudflare", "viewer", 0); err != nil || ask.Scope != "viewer" {
		t.Fatalf("a preset beside a narrow grant: %+v (%v)", ask, err)
	}
}
