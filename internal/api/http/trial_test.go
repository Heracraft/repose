package httpapi_test

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/billing"
)

// TestOwnTrialDoesEverythingOnItsOwnHost is the Own hardware trial end
// to end over HTTP (DECISIONS I-1814, I-1816; the proposal's §3.2 wedge
// test): an account with no plan, billing enforced, starts its 14-day
// trial with its first host, and every action a machine has passes on
// that host: create, an agent, the browser view, rest and wake, stop and
// start, a class change, a grown disk, a snapshot, a restore in place and
// one as a new machine. A machine on repose's servers is refused (the
// leak). Once the trial has ended a start and a new host are refused with
// Own hardware's price, nothing is deleted, and choosing the plan starts
// the machine again.
func TestOwnTrialDoesEverythingOnItsOwnHost(t *testing.T) {
	e := newHTTPProcessEnv(t, &fakeRelay{})
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-free", "free")
	e.subscribe(t, "sub-free", "") // signIn subscribes to Plus; this account has no plan
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-free'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	me := e.do(t, tok, "GET", "/me", nil)
	trial, _ := me.body["billing"].(map[string]any)["own_trial"].(map[string]any)
	if trial["days"] != float64(billing.OwnTrialDays) || trial["ends_at"] != nil {
		t.Fatalf("/me own_trial before a host: %v, want 14 days, not started", trial)
	}
	// A host added, not yet joined: the trial waits for it (cr-free P3-1).
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "box-2"}); r.status != 201 {
		t.Fatalf("a first host with no plan: %d %s, want 201", r.status, r.raw)
	}
	me = e.do(t, tok, "GET", "/me", nil)
	trial, _ = me.body["billing"].(map[string]any)["own_trial"].(map[string]any)
	if l, _ := me.body["limits"].(map[string]any); trial["ends_at"] != nil || l["hosts"] != float64(billing.OwnTrialHosts) {
		t.Fatalf("/me after an added host: own_trial %v limits %v, want not started and 3 hosts", trial, l)
	}
	// The env's own host is the account's and has joined; the first
	// machine there starts the trial.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}

	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "free-box", "class": "large"})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() {
		t.Fatalf("create on the own host: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	me = e.do(t, tok, "GET", "/me", nil)
	if trial, _ = me.body["billing"].(map[string]any)["own_trial"].(map[string]any); trial["ends_at"] == nil {
		t.Fatalf("/me own_trial after the first machine: %v, want it started", trial)
	}
	// Three hosts in the trial: the fourth is refused with the price.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set registered_at = now() where name = 'box-2' and owner_account_id = $1", uid); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "box-3"}); r.status != 201 {
		t.Fatalf("a third host in the trial: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "box-4"}); r.status != 402 || detailOf(t, r)["reason"] != "host_limit" ||
		!strings.HasPrefix(errMessage(r), "Your trial includes 3 hosts of your own, and you have ") ||
		!strings.HasSuffix(errMessage(r), "Own hardware is $10 a month for any number: choose it at https://repose.run/billing.") {
		t.Fatalf("a fourth host in the trial: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create: %+v", op.Error)
	}
	// Repose's servers need a plan, asked for by name.
	if r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-fleet", "class": "small", "placement": "hosted"}); r.status != 402 ||
		detailOf(t, r)["reason"] != "subscription_required" || errMessage(r) != "Choose a plan at https://repose.run/billing first." {
		t.Fatalf("a machine on repose's servers in the trial: %d %s", r.status, r.raw)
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

	// The trial ends. A start is refused naming Own hardware's price, a
	// host cannot be added, and nothing is deleted.
	r = e.do(t, tok, "POST", "/projects/"+pid+"/stop", nil)
	e.waitOp(t, r)
	if _, err := e.h.Pool.Exec(ctx, "update users set own_trial_ends_at = now() - interval '1 minute' where id = $1", uid); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if r.status != 402 || detailOf(t, r)["reason"] != "subscription_required" || !strings.HasPrefix(errMessage(r), "Your Own hardware trial ended on ") ||
		!strings.HasSuffix(errMessage(r), "Own hardware is $10 a month: choose it at https://repose.run/billing.") {
		t.Fatalf("a start after the trial: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"}); r.status != 402 || detailOf(t, r)["reason"] != "own_hardware_plan_required" {
		t.Fatalf("a host after the trial: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "GET", "/projects", nil); r.status != 200 || len(r.list) != 3 {
		t.Fatalf("projects after the trial: %d, %d listed, want the 3 kept", r.status, len(r.list))
	}
	// Choosing Own hardware starts it again.
	e.subscribe(t, "sub-free", "own")
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/start", nil); r.status != 202 && r.status != 200 {
		t.Fatalf("a start on Own hardware: %d %s", r.status, r.raw)
	}
}
