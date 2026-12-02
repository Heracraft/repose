package connectors_test

import (
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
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

// TestNarrowGrantRefusalMintsNothing (DECISIONS I-1916): a refusal of a
// narrow Cloudflare grant's token, whose provider answers 401 for a product
// the token does not hold, is checked but mints nothing again: the token
// is alive, and the scope is the reason.
func TestNarrowGrantRefusalMintsNothing(t *testing.T) {
	e := newDEnv(t)
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{Kind: "cloudflare", Inputs: map[string]string{"account_id": "0123456789abcdef0123456789abcdef"}, Token: "cf-parent"}); err != nil {
		t.Fatal(err)
	}
	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "cloudflare", ProjectID: e.proj, Scope: "dns:read", Via: cn.ViaDashboard})
	if err != nil || gv.State != "live" {
		t.Fatalf("grant %+v %v", gv, err)
	}
	e.advance(11 * time.Minute)
	children := func() string {
		return strings.Join(e.rows("select handle || ' ' || coalesce(revoked_at::text, 'live') from connector_children where grant_id = $1 order by created_at", mustUUID(t, gv.ID)), "; ")
	}
	before := children()
	var sid string
	if err := e.pool.QueryRow(e.ctx, "select sid::text from connector_seals where grant_id = $1 and revoked_at is null", mustUUID(t, gv.ID)).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Event(e.ctx, cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: gv.ConnectorID, SID: sid, At: 1}); err != nil {
		t.Fatal(err)
	}
	if after := children(); after != before {
		t.Fatalf("a narrow grant's refusal minted again: %s, was %s", after, before)
	}
	if v, _ := e.svc.Get(e.ctx, e.user, "cloudflare"); v.Status != "ok" {
		t.Fatalf("the connector broke: %s", v.Status)
	}
}
