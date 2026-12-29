package httpapi_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/store"
)

// A trigger's headless setting over the real schema and routes
// (DECISIONS I-1941): additive in and out, refused on a base whose
// guestd predates it, never refused when turned off, refused for agy
// (named or the project's default), and carried to the machine.
func TestTriggerHeadless(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-headless", "headless")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = $1", "sub-headless").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, "hl")
	path := "/projects/" + p.ID.String() + "/triggers"

	now := time.Now()
	if _, err := e.h.Pool.Exec(ctx, "insert into base_versions (version, nix_rev, released_at) values ('2026.12.01', 'a1', $1), ('2026.12.05', 'b2', $2)",
		now.Add(-48*time.Hour), now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "update projects set base_version = '2026.12.01' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}

	// On a base older than headlessMinBase, omitted headless falls back to
	// interactive (false) so legacy machines keep working (I-2771).
	r := e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md"})
	if r.status != 201 || r.body["headless"] != false {
		t.Fatalf("add without headless on old base: %d %s", r.status, r.raw)
	}

	// headlessMinBase empty: every base is refused, with needs "".
	defer httpapi.SetHeadlessMinBase("")()
	r = e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "headless": true})
	if d := gateDetail(r); d == nil || d["needs"] != "" || d["base_version"] != "2026.12.01" {
		t.Fatalf("headless with no min base: %d %s", r.status, r.raw)
	}

	// A min base newer than the machine's: 409 naming both.
	httpapi.SetHeadlessMinBase("2026.12.05")
	r = e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "headless": true})
	d := gateDetail(r)
	if d == nil || d["needs"] != "2026.12.05" ||
		r.body["error"].(map[string]any)["message"] != "hl runs base 2026.12.01; a headless trigger needs 2026.12.05 or newer." {
		t.Fatalf("headless on an old base: %d %s", r.status, r.raw)
	}
	// Off is never gated.
	if r := e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "headless": false}); r.status != 200 || r.body["headless"] != false {
		t.Fatalf("headless off on an old base: %d %s", r.status, r.raw)
	}
	// herdr's gate keeps its own words and its own min base.
	defer httpapi.SetHerdrMinBase("")()
	if r := e.do(t, tok, "PATCH", "/projects/"+p.ID.String(), map[string]any{"multiplexer": "herdr"}); r.body["error"].(map[string]any)["message"] != "herdr is not available yet." {
		t.Fatalf("the herdr gate changed its words: %d %s", r.status, r.raw)
	}

	// On the base that carries it: stored, answered, listed and sent.
	if _, err := e.h.Pool.Exec(ctx, "update projects set base_version = '2026.12.05' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "headless": true}); r.status != 200 || r.body["headless"] != true {
		t.Fatalf("headless on a new base: %d %s", r.status, r.raw)
	}
	// An edit that does not name it leaves it on.
	if r := e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "concurrency": 2}); r.body["headless"] != true {
		t.Fatalf("an edit without headless turned it off: %s", r.raw)
	}
	if g := e.do(t, tok, "GET", path+"/sweep", nil); g.body["headless"] != true {
		t.Fatalf("GET after headless: %s", g.raw)
	}
	set, err := e.h.Triggers.ForGuest(ctx, p.ID)
	if err != nil || len(set) != 1 || !set[0].GetHeadless() {
		t.Fatalf("SetTriggers lost headless: %v %v", set, err)
	}

	// agy has no one-shot form: refused when the project's default is
	// agy and the trigger names none.
	if _, err := e.h.Pool.Exec(ctx, "update projects set guest_runtime = 'erofs', agent_default = 'agy' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", path, map[string]any{"name": "other", "kind": "schedule", "spec": "daily 04:00", "prompt_path": "p.md", "headless": true})
	if r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("headless with agy as the default: %d %s", r.status, r.raw)
	}
	// And when the edit names agy on a headless trigger.
	r = e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "agent": "agy"})
	if r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("agy on a headless trigger: %d %s", r.status, r.raw)
	}
	// Turning it off on the same request is fine.
	if r := e.do(t, tok, "POST", path, map[string]any{"name": "sweep", "agent": "agy", "headless": false}); r.status != 200 {
		t.Fatalf("agy with headless off: %d %s", r.status, r.raw)
	}
	// On a modern base with agy as project default, omitting headless
	// auto-defaults to interactive (false) instead of failing (I-2771).
	r = e.do(t, tok, "POST", path, map[string]any{"name": "agy-def", "kind": "schedule", "spec": "daily 05:00", "prompt_path": "p.md"})
	if r.status != 201 || r.body["headless"] != false {
		t.Fatalf("agy default with omitted headless: %d %s", r.status, r.raw)
	}
	// Switching project default back to claude: new triggers default to
	// headless=true (non-interactive) when omitted (I-2771).
	if _, err := e.h.Pool.Exec(ctx, "update projects set agent_default = 'claude' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", path, map[string]any{"name": "bg-def", "kind": "schedule", "spec": "daily 06:00", "prompt_path": "p.md"})
	if r.status != 201 || r.body["headless"] != true {
		t.Fatalf("modern base default headless: %d %s", r.status, r.raw)
	}
}
