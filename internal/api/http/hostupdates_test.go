package httpapi_test

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/store"
)

// GET /public/hostd-channel serves the signed channel as stored, with no
// token, and 404 before one is published (DECISIONS I-2064).
func TestHostdChannelIsPublic(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "", "GET", "/public/hostd-channel", nil)
	if r.status != 404 {
		t.Fatalf("no channel: %d %s, want 404", r.status, r.raw)
	}
	body := `{"seq": 1, "target": "2026.12.2", "percent": 5, "previous": "2026.12.1", "floor": "2026.12.1", "halt": false, "security": false, "signed_at": 1, "signature": "x"}`
	if err := store.SetSetting(e.h.Ctx, e.h.Pool, hostupdate.ChannelSetting, body); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "", "GET", "/public/hostd-channel", nil)
	if r.status != 200 || string(r.raw) != body {
		t.Fatalf("channel: %d %s, want the stored bytes", r.status, r.raw)
	}
}

// An owner holds updates on a host of theirs for 1 to 168 hours; a host
// whose hostd cannot hold is refused by name; GET /hosts shows the hold,
// the hostd version and the last update (DECISIONS I-2065, I-2066).
func TestUpdateHoldOnAnOwnedHost(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-hold", "hold")
	uid := e.exempt(t, "sub-hold")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, name = 'home-box', features = '{}' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	path := "/hosts/" + e.h.HostID.String() + "/update-hold"
	r := e.do(t, tok, "PUT", path, map[string]any{"hours": 24})
	if r.status != 409 || errDetail(r, "reason") != "update_hold_unsupported" || !strings.Contains(errMessage(r), "home-box") {
		t.Fatalf("a hostd without update_hold: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set features = '{update_hold}', hostd_version = '2026.12.2',
		update_outcome = 'rolled_back', update_version = '2026.12.3', update_from = '2026.12.2', update_at = now() where id = $1`, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	for _, h := range []int{0, 169} {
		if r := e.do(t, tok, "PUT", path, map[string]any{"hours": h}); r.status != 400 || errDetail(r, "reason") != "hours" {
			t.Fatalf("%d hours: %d %s, want 400", h, r.status, r.raw)
		}
	}
	r = e.do(t, tok, "PUT", path, map[string]any{"hours": 24})
	if r.status != 200 || r.body["update_hold_until"] == nil {
		t.Fatalf("hold: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "GET", "/hosts", nil)
	for _, want := range []string{`"update_hold_until":`, `"hostd_version":"2026.12.2"`, `"outcome":"rolled_back"`, `"version":"2026.12.3"`} {
		if !strings.Contains(string(r.raw), want) {
			t.Errorf("GET /hosts has no %s: %s", want, r.raw)
		}
	}
	if r := e.do(t, tok, "DELETE", path, nil); r.status != 204 {
		t.Fatalf("clear: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "GET", "/hosts", nil)
	if strings.Contains(string(r.raw), `"update_hold_until"`) {
		t.Fatalf("a cleared hold is still listed: %s", r.raw)
	}
	// Another account's host is not found.
	other := e.signIn(t, "sub-other", "other")
	e.exempt(t, "sub-other")
	if r := e.do(t, other, "PUT", path, map[string]any{"hours": 24}); r.status != 404 {
		t.Fatalf("another account's host: %d %s, want 404", r.status, r.raw)
	}
	// Registering host returns 409 host_not_registered; retired/lost host returns 404.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'registering' where id = $1", e.h.HostID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "PUT", path, map[string]any{"hours": 24}); r.status != 409 || errDetail(r, "reason") != "host_not_registered" {
		t.Fatalf("registering host: %d %s, want 409 host_not_registered", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'retired' where id = $1", e.h.HostID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "PUT", path, map[string]any{"hours": 24}); r.status != 404 {
		t.Fatalf("retired host PUT: %d %s, want 404", r.status, r.raw)
	}
	if r := e.do(t, tok, "DELETE", path, nil); r.status != 404 {
		t.Fatalf("retired host DELETE: %d %s, want 404", r.status, r.raw)
	}
}
