package connproxy_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/fakes/connproxy"
)

func TestFakeRoundTrip(t *testing.T) {
	f := connproxy.New()
	defer f.Close()
	c := f.Client()
	ctx := context.Background()
	parent, err := connectors.SealParent(f.PublicKey(), connectors.Parent{ConnectorID: "c1", Kind: connectors.KindGrafana, Upstream: "https://g.example.com", Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "admin"}})
	if err != nil {
		t.Fatal(err)
	}
	chk, err := c.Check(ctx, cpc.CheckRequest{ConnectorID: "c1", Kind: "grafana", Parent: parent, MCPPath: "/mcp"})
	if err != nil || !chk.OK || len(chk.MCPCache) == 0 {
		t.Fatalf("check %+v %v", chk, err)
	}
	b := cpc.Binding{AccountID: "u", ProjectID: "p", GuestID: "g", ConnectorID: "c1", GrantID: "gr"}
	m, err := c.Mint(ctx, cpc.MintRequest{Parent: parent, Kind: "grafana", Scope: "viewer", Name: connectors.MintName("c1", "gr", 1), SecondsToLive: 3600, Binding: b, Exp: time.Now().Add(time.Hour).Unix()})
	if err != nil || m.Handle == "" || len(m.Child) == 0 || m.PlaintextToken != "" {
		t.Fatalf("mint %+v %v", m, err)
	}
	ch, err := f.OpenChild(m.Child)
	if err != nil || ch.GuestID != "g" || !strings.HasPrefix(ch.Inject.Token, "minted-") {
		t.Fatalf("child %+v %v", ch, err)
	}
	// A re-derive around the same token keeps it.
	d, err := c.Derive(ctx, cpc.DeriveRequest{Child: m.Child, Binding: b, Exp: time.Now().Add(48 * time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	ch2, _ := f.OpenChild(d.Child)
	if ch2.Inject.Token != ch.Inject.Token || ch2.SID == ch.SID || d.Exp > time.Now().Unix()+connectors.ChildLifeSeconds {
		t.Fatalf("rederive %+v", ch2)
	}
	// A parent where a child belongs, and garbage, are refused.
	if _, err := c.Derive(ctx, cpc.DeriveRequest{Child: parent, Binding: b}); !cpc.IsCode(err, cpc.CodeBadSeal) {
		t.Fatalf("parent as child: %v", err)
	}
	if _, err := c.Mint(ctx, cpc.MintRequest{Parent: []byte("bm9wZQ=="), Kind: "grafana", Name: "repose-x-1"}); !cpc.IsCode(err, cpc.CodeBadSeal) {
		t.Fatalf("garbage: %v", err)
	}
	sw, _ := c.Sweep(ctx, cpc.SweepRequest{Parent: parent, Kind: "grafana", Prefix: connectors.MintPrefix})
	if len(sw.Children) != 1 {
		t.Fatalf("sweep %+v", sw)
	}
	if _, err := c.Revoke(ctx, cpc.RevokeRequest{Parent: parent, Kind: "grafana", Handles: []string{m.Handle}}); err != nil {
		t.Fatal(err)
	}
	if len(f.Live()) != 0 || f.Revoked()[0] != m.Handle {
		t.Fatal("revoke")
	}
	f.SetDown(true)
	if _, err := c.Health(ctx); !errors.Is(err, cpc.ErrUnreachable) {
		t.Fatalf("down: %v", err)
	}
	f.SetDown(false)
	// Rotation: the old parent reseals to the new key.
	old := f.KID()
	if _, err := c.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	rs, err := c.Reseal(ctx, cpc.ResealRequest{Parent: parent})
	if err != nil || rs.KID == old {
		t.Fatalf("reseal %+v %v", rs, err)
	}
	if f.Calls(cpc.PathMint) != 2 {
		t.Fatalf("mint calls %d", f.Calls(cpc.PathMint))
	}
}
