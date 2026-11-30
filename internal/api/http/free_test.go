package httpapi_test

import (
	"testing"

	"github.com/heracraft/repose/internal/billing"
)

// TestFreeAccountDoesEverythingOnItsOwnHost is the Free plan end to end
// over HTTP (DECISIONS I-1814, the proposal's §3.2 wedge test): an
// account with no plan, billing enforced, owns one host and every action
// a machine has passes there: create, an agent, the browser view, rest
// and wake, stop and start, a class change, a grown disk, a snapshot, a
// restore in place and one as a new machine. A second host is refused
// 402 host_limit, and a machine on repose's servers subscription_required
// (the leak).
func TestFreeAccountDoesEverythingOnItsOwnHost(t *testing.T) {
	e := newHTTPProcessEnv(t, &fakeRelay{})
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-free", "free")
	e.subscribe(t, "sub-free", "") // signIn subscribes to Plus; Free is none
	var uid, hostName string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-free'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if err := e.h.Pool.QueryRow(ctx, "update hosts set owner_account_id = $1 where id = $2 returning name", uid, e.h.HostID).Scan(&hostName); err != nil {
		t.Fatal(err)
	}

	me := e.do(t, tok, "GET", "/me", nil)
	if l, _ := me.body["limits"].(map[string]any); l["hosts"] != float64(billing.FreeOwnHosts) {
		t.Fatalf("/me limits %v, want hosts 1", me.body["limits"])
	}
	// The second host: payment_required, the host it has named.
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	want := "Free includes one host of your own, and you have " + hostName + ". Own hardware adds more for $10 a month: https://repose.run/billing"
	if r.status != 402 || detailOf(t, r)["reason"] != "host_limit" || detailOf(t, r)["limit"] != float64(1) || errMessage(r) != want {
		t.Fatalf("a second host on Free: %d %s, want 402 host_limit %q", r.status, r.raw, want)
	}

	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "free-box", "class": "large"})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() {
		t.Fatalf("create on the own host: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create: %+v", op.Error)
	}
	// Repose's servers need a plan, asked for by name.
	if r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-fleet", "class": "small", "placement": "hosted"}); r.status != 402 ||
		detailOf(t, r)["reason"] != "subscription_required" || errMessage(r) != "Machines on repose's servers need a cloud plan. Choose one at https://repose.run/billing." {
		t.Fatalf("a machine on repose's servers on Free: %d %s", r.status, r.raw)
	}

	r = e.do(t, tok, "POST", "/projects/"+pid+"/agents", map[string]any{"agent": "codex"})
	if r.status != 202 {
		t.Fatalf("agent: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("agent op: %+v", op.Error)
	}
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/browser/view", nil); r.status != 200 {
		t.Fatalf("browser view: %d %s", r.status, r.raw)
	}
	restOnFake(t, e, pid)
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/wake", nil); r.status != 200 || r.body["was_resting"] != true {
		t.Fatalf("wake: %d %s", r.status, r.raw)
	}

	r = e.do(t, tok, "POST", "/projects/"+pid+"/snapshots", nil)
	if r.status != 202 && r.status != 200 {
		t.Fatalf("snapshot: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/stop", map[string]any{"snapshot": true})
	if r.status != 202 && r.status != 200 {
		t.Fatalf("stop: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)
	if r := e.do(t, tok, "PATCH", "/projects/"+pid, map[string]any{"class": "xl"}); r.status != 200 {
		t.Fatalf("class change: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(900) << 30}); r.status/100 != 2 {
		t.Fatalf("grow the disk past every plan's: %d %s", r.status, r.raw)
	} else if r.status == 202 {
		e.waitOp(t, r)
	}
	r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if r.status != 202 && r.status != 200 {
		t.Fatalf("start: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)

	snaps := e.do(t, tok, "GET", "/projects/"+pid+"/snapshots", nil)
	if snaps.status != 200 || len(snaps.list) == 0 {
		t.Fatalf("snapshots: %d %s", snaps.status, snaps.raw)
	}
	sid := snaps.list[0].(map[string]any)["id"].(string)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/snapshots/"+sid+"/restore", map[string]any{"as_new_project": "free-copy", "start": false})
	if r.status/100 != 2 {
		t.Fatalf("restore as a new machine: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/stop", nil)
	e.waitOp(t, r)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/snapshots/"+sid+"/restore", nil)
	if r.status/100 != 2 {
		t.Fatalf("restore in place: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)
	if r := e.do(t, tok, "POST", "/projects/restore", map[string]any{"slug": "free-box", "name": "free-again", "start": false}); r.status/100 != 2 {
		t.Fatalf("restore by name as a new machine: %d %s", r.status, r.raw)
	}
}
