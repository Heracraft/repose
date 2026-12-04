package connproxy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

func parentFor(t *testing.T, pub *[32]byte) []byte {
	t.Helper()
	b, err := connectors.SealParent(pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindCoolify,
		Upstream: "https://dash.example.com", Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: goodTok}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestKeyLifecycle: first start generates, wraps, posts and prints the
// fingerprint; a restart with the pin unwraps; a restart with rows and no
// pin refuses; a row the api planted is refused; rotation opens old and
// new and seals with new; reseal moves a parent to the new key.
func TestKeyLifecycle(t *testing.T) {
	ctx := context.Background()
	st, w := &memStore{}, newMemWrap(t)
	now := func() time.Time { return time.Unix(1764500000, 0) }

	ring, res, err := LoadRing(ctx, st, w, nil, now)
	if err != nil || !res.Created || len(st.rows) != 1 || w.wraps != 1 || len(st.rows[0].ChainMAC) != 0 || st.rows[0].ActiveAt == 0 {
		t.Fatalf("first start: %v %+v rows=%d wraps=%d", err, res, len(st.rows), w.wraps)
	}
	if res.Fingerprint != connectors.Fingerprint(st.rows[0].BoxPublic) || !strings.HasPrefix(res.Fingerprint, "sha256:") {
		t.Fatalf("fingerprint %s", res.Fingerprint)
	}
	t.Logf("first start: created=%v rows=%d wraps=%d fingerprint to pin=%s", res.Created, len(st.rows), w.wraps, res.Fingerprint)
	pin := res.Fingerprint
	parent := parentFor(t, ring.Active().Pub)

	// A restart without the pin: refused, naming the fingerprint.
	if _, _, err := LoadRing(ctx, st, w, nil, now); err == nil || !strings.Contains(err.Error(), pin) {
		t.Fatalf("restart without pin: %v", err)
	} else {
		t.Logf("restart without the pin: %v", err)
	}
	// A restart with it unwraps the same key.
	ring2, res, err := LoadRing(ctx, st, w, []string{pin}, now)
	if err != nil || res.Created || w.unwraps != 1 || ring2.Active().ID != ring.Active().ID {
		t.Fatalf("restart: %v %+v unwraps=%d", err, res, w.unwraps)
	}
	if _, err := ring2.OpenParent(parent); err != nil {
		t.Fatalf("the restarted proxy cannot open a parent: %v", err)
	}
	t.Logf("restart with the pin: unwraps=%d anchor=%s keys=%d", w.unwraps, res.Anchor, res.Keys)

	// The api plants a row of its own: newer, active, wrapped with the
	// public wrapping key (which needs only Get), not chained.
	evil := &memStore{rows: append([]cpc.KeyRow(nil), st.rows...)}
	planter := &Ring{store: evil, wrap: w, now: func() time.Time { return now().Add(time.Hour) }}
	_, row, _ := planter.newKey(nil)
	evil.rows = append(evil.rows, row)
	if _, _, err := LoadRing(ctx, evil, w, []string{pin}, now); err == nil {
		t.Fatal("a planted row was accepted")
	} else {
		t.Logf("planted row: %v", err)
	}
	// Chained by a key the proxy does not hold: refused too.
	_, row2, _ := planter.newKey(&Key{mac: make([]byte, 32)})
	evil.rows = append(append([]cpc.KeyRow(nil), st.rows...), row2)
	if _, _, err := LoadRing(ctx, evil, w, []string{pin}, now); err == nil {
		t.Fatal("a row chained by a stranger was accepted")
	}
	// A pinned proxy that finds the rows gone refuses to make a new key.
	if _, _, err := LoadRing(ctx, &memStore{}, w, []string{pin}, now); err == nil {
		t.Fatal("a pinned proxy made a new key over no rows")
	} else {
		t.Logf("pinned, no rows: %v", err)
	}

	// Rotation.
	oldKID := ring2.Active().ID
	ring2.now = func() time.Time { return now().Add(24 * time.Hour) }
	k, err := ring2.Rotate(ctx)
	if err != nil || len(st.rows) != 2 || len(st.rows[1].ChainMAC) == 0 {
		t.Fatalf("rotate: %v rows=%d", err, len(st.rows))
	}
	if _, err := ring2.OpenParent(parent); err != nil {
		t.Fatalf("old parent after rotation: %v", err)
	}
	d, err := ring2.MakeChild(cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}, 0,
		"https://dash.example.com", connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "x"}, now())
	if err != nil || d.KID != k.ID {
		t.Fatalf("child after rotation: %v kid=%s want %s", err, d.KID, k.ID)
	}
	resealed, kid, err := ring2.Reseal(parent)
	if err != nil || kid != k.ID {
		t.Fatalf("reseal: %v %s", err, kid)
	}
	if _, err := connectors.OpenSealed(resealed, k.Pub, k.priv); err != nil {
		t.Fatalf("the resealed parent does not open with the new key alone: %v", err)
	}
	t.Logf("rotation: old kid=%s new kid=%s; old parent opens; new child kid=%s; reseal to kid=%s", oldKID, k.ID, d.KID, kid)

	// A third start: the chain checks from the new row back to the pin;
	// both keys open.
	ring3, res, err := LoadRing(ctx, st, w, []string{pin}, now)
	if err != nil || ring3.Active().ID != k.ID || res.Keys != 2 {
		t.Fatalf("after rotation: %v %+v", err, res)
	}
	// The old row retired (its seed dropped): the link to the new row can
	// no longer be checked, so the new key must be pinned too.
	st.rows[0].WrappedSeed, st.rows[0].RetiredAt = nil, now().Add(48*time.Hour).Unix()
	if _, _, err := LoadRing(ctx, st, w, []string{pin}, now); err == nil {
		t.Fatal("a retired root and an unpinned successor were accepted")
	} else {
		t.Logf("old key retired, only the root pinned: %v", err)
	}
	newPin := connectors.Fingerprint(k.Pub[:])
	ring4, res, err := LoadRing(ctx, st, w, []string{pin, newPin}, now)
	if err != nil || ring4.Active().ID != k.ID || res.Keys != 1 {
		t.Fatalf("with both pinned: %v %+v", err, res)
	}
	if _, err := ring4.OpenParent(parent); err == nil {
		t.Fatal("a parent sealed to the retired key still opens")
	}
	if _, err := ring4.OpenParent(resealed); err != nil {
		t.Fatalf("the resealed parent: %v", err)
	}
	t.Logf("with the new key pinned too: anchor=%s keys=%d; retired-key parent refused, resealed parent opens", res.Anchor, res.Keys)
}

// TestDeriveKeyIsStable: one seed always gives the same two keys, and the
// labels keep them apart.
func TestDeriveKeyIsStable(t *testing.T) {
	seed := make([]byte, SeedLen)
	for i := range seed {
		seed[i] = byte(i)
	}
	a, _ := DeriveKey("a", seed)
	b, _ := DeriveKey("b", seed)
	if *a.Pub != *b.Pub || string(a.mac) != string(b.mac) || string(a.priv[:]) == string(a.mac) {
		t.Fatal("derivation is not stable or the two keys are one")
	}
	if _, err := DeriveKey("c", seed[:31]); err == nil {
		t.Fatal("a short seed was taken")
	}
}
