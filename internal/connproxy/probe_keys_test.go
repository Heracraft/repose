package connproxy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// TestProbePlantedOlderRowOpens (cr-cn-proxy): the api serves the rows and
// can wrap a seed of its own with connector-wrap's public half. It adds a
// row OLDER than the pinned one and rewrites the pinned row's chain_mac
// (api-controlled data) with its own key. The pinned row's fingerprint is
// unchanged, so the walk anchors, then follows the forged link down and
// adds the api's key to the open set. A child MACed with that key then
// passes OpenChild. Expected: refused (no key older than the oldest pin).
func TestProbePlantedOlderRowOpens(t *testing.T) {
	ctx := context.Background()
	st, w := &memStore{}, newMemWrap(t)
	now := func() time.Time { return time.Unix(1764500000, 0) }
	_, res, err := LoadRing(ctx, st, w, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	pin := res.Fingerprint

	planter := &Ring{store: st, wrap: w, now: func() time.Time { return now().Add(-time.Hour) }}
	evilKey, evilRow, err := planter.newKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := []cpc.KeyRow{evilRow, st.rows[0]}
	rows[1].ChainMAC = evilKey.ChainMAC(rows[1]) // forged by the api
	evil := &memStore{rows: rows}

	ring, res2, err := LoadRing(ctx, evil, w, []string{pin}, now)
	if err != nil {
		t.Logf("refused (good): %v", err)
		return
	}
	t.Logf("accepted: anchor=%s keys=%d", res2.Anchor, res2.Keys)
	// Forge a child with the api's own key: any upstream, any guest.
	c := connectors.Child{V: connectors.PayloadVersion, Class: connectors.ClassChild, SID: "s", ConnectorID: conn1,
		AccountID: acct, ProjectID: proj, GuestID: guest1, GrantID: grant1, Exp: now().Unix() + 3600,
		Upstream: "https://attacker.example", Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "x"}, KID: evilKey.ID}
	mac, _ := evilKey.MACChild(c)
	c.MAC = base64.StdEncoding.EncodeToString(mac)
	js, _ := jsonMarshal(c)
	sealed, _ := connectors.SealTo(evilKey.Pub, js)
	if _, err := ring.OpenChild(sealed); err == nil {
		t.Fatalf("a child MACed by a key the api planted below the pin opens on the request path (open keys=%d)", res2.Keys)
	}
}

func jsonMarshal(v any) ([]byte, error) { return jsonMarshalImpl(v) }

func jsonMarshalImpl(v any) ([]byte, error) { return json.Marshal(v) }

// TestProbeRollbackAfterRotation (cr-cn-proxy): a rotation "at once after
// a suspected exposure" (proposal §6.1) moves the active key and the
// conductor pins the new fingerprint too. Whoever can change the rows the
// api serves (the api, or a write to Postgres) deletes the new row, or
// marks it retired: the proxy starts on the old, exposed key as active
// and seals and MACs with it again, because the old root pin still
// anchors it. Expected: refused, since the newest pin is not reached.
func TestProbeRollbackAfterRotation(t *testing.T) {
	ctx := context.Background()
	st, w := &memStore{}, newMemWrap(t)
	now := func() time.Time { return time.Unix(1764500000, 0) }
	ring, res, err := LoadRing(ctx, st, w, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	root := res.Fingerprint
	ring.now = func() time.Time { return now().Add(24 * time.Hour) }
	k, err := ring.Rotate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	newPin := connectors.Fingerprint(k.Pub[:])
	pins := []string{root, newPin}
	// The new row dropped from what the api serves.
	rolled := &memStore{rows: []cpc.KeyRow{st.rows[0]}}
	r2, res2, err := LoadRing(ctx, rolled, w, pins, now)
	if err == nil {
		t.Errorf("new row deleted: proxy started with active=%s (old key), anchor=%s", r2.Active().ID, res2.Anchor)
	}
	// The new row marked retired.
	marked := &memStore{rows: append([]cpc.KeyRow(nil), st.rows...)}
	marked.rows[1].RetiredAt = now().Unix()
	r3, res3, err := LoadRing(ctx, marked, w, pins, now)
	if err == nil {
		t.Errorf("new row marked retired: proxy started with active=%s (old key %v), anchor=%s", r3.Active().ID, r3.Active().ID == st.rows[0].ID, res3.Anchor)
	}
}
