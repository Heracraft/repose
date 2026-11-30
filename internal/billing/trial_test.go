package billing_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
)

// The Own hardware trial (DECISIONS I-1814, I-1816): 14 days with no card,
// kept in repose, once per account. During it every gated action on the
// account's own host passes and nothing on repose's servers does; after
// it, or after a plan ends, the own host's machines need a plan, in words
// that name Own hardware's $10. The two bugs of the proposal's §3.2 are
// one boolean apart in Gate.check, the leak (a fleet machine let through)
// and the wedge (one own-host path forgotten), so each path is asked both
// ways, in each state.

// ownHost adds a live host the account owns.
func ownHost(t *testing.T, pool *db.Pool, a account, name string) uuid.UUID {
	t.Helper()
	id := store.NewID()
	if _, err := pool.Exec(context.Background(), `insert into hosts (id, name, state, owner_account_id) values ($1, $2, 'ready', $3)`,
		id, name, a.UserID); err != nil {
		t.Fatal(err)
	}
	return id
}

// projectOn adds a project placed on host (nil: repose's servers).
func projectOn(t *testing.T, pool *db.Pool, a account, slug, state string, host *uuid.UUID) uuid.UUID {
	t.Helper()
	id := addProject(t, pool, a, slug, "large", state, 40<<30)
	if _, err := pool.Exec(context.Background(), "update projects set host_id = $2 where id = $1", id, host); err != nil {
		t.Fatal(err)
	}
	return id
}

// gatedPaths is every request the gate is asked for, on the account's own
// host and on repose's servers: create (placement puts it on the host:
// OwnHost), start (and a wake that boots a stopped machine), the api's
// resume after a host restart, a class change, a grown disk, a restore in
// place and a restore as a new machine.
func gatedPaths(mine, fleet uuid.UUID) []struct {
	name     string
	own, flt billing.Request
} {
	return []struct {
		name     string
		own, flt billing.Request
	}{
		{"create", billing.Request{Class: "xl", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 500 << 30, OwnHost: true},
			billing.Request{Class: "large", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 40 << 30}},
		{"start", billing.Request{Class: "large", Project: mine}, billing.Request{Class: "large", Project: fleet}},
		{"resume", billing.Request{Class: "large", Project: mine, Resume: true}, billing.Request{Class: "large", Project: fleet, Resume: true}},
		{"class change", billing.Request{Class: "xl", Project: mine}, billing.Request{Class: "xl", Project: fleet}},
		{"grow disk", billing.Request{Disk: true, VolumeBytes: 900 << 30, Project: mine}, billing.Request{Disk: true, VolumeBytes: 60 << 30, Project: fleet}},
		{"restore in place", billing.Request{Class: "large", Project: mine}, billing.Request{Class: "large", Project: fleet}},
		{"restore as new", billing.Request{Class: "large", Disk: true, AddHeldBytes: 10 << 30, VolumeBytes: 40 << 30, OwnHost: true},
			billing.Request{Class: "large", Disk: true, AddHeldBytes: 10 << 30, VolumeBytes: 40 << 30}},
	}
}

func TestOwnTrialGateEveryPath(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f) // Now: 2026-10-10 12:00 UTC
	const fleetMsg = "Choose a plan at https://repose.run/billing first."

	a := seedAccount(t, pool, "", "none", "", "")
	u := user(t, pool, a)
	// Before the trial: hosts may be added (the first starts it), and
	// nothing runs yet anywhere.
	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != billing.UnlimitedHosts {
		t.Fatalf("before the trial an account may add %d hosts (%v), want any number", n, err)
	}
	if err := g.StartOwnTrial(ctx, pool, u); err != nil {
		t.Fatal(err)
	}
	u = user(t, pool, a)
	if want := g.Now().Add(14 * 24 * time.Hour); u.OwnTrialEndsAt == nil || !u.OwnTrialEndsAt.Equal(want) {
		t.Fatalf("trial ends %v, want %v", u.OwnTrialEndsAt, want)
	}
	host := ownHost(t, pool, a, "box")
	mine := projectOn(t, pool, a, "mine", "stopped", &host)
	fleet := projectOn(t, pool, a, "fleet", "stopped", nil)

	// During the trial.
	if ok, err := g.FleetAllowed(ctx, pool, u.ID); err != nil || ok {
		t.Fatalf("in the trial the account may be placed on the fleet: %v %v; placement must keep it on its own host", ok, err)
	}
	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != billing.UnlimitedHosts {
		t.Fatalf("in the trial an account may add %d hosts (%v), want any number", n, err)
	}
	for _, c := range gatedPaths(mine, fleet) {
		if err := g.Check(ctx, u, c.own); err != nil {
			t.Errorf("trial: %s on the own host: %v, want it allowed (the wedge)", c.name, err)
		}
		if r := refusal(t, g.Check(ctx, u, c.flt)); r.Reason != billing.ReasonSubscriptionRequired || r.Message != fleetMsg {
			t.Errorf("trial: %s on repose's servers: %+v, want subscription_required (the leak)", c.name, r)
		}
	}

	// After the trial: the own host's machines need Own hardware, named
	// with its price; no host may be added; placement is as before.
	g.Now = at(u.OwnTrialEndsAt.Add(time.Minute))
	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != 0 {
		t.Fatalf("after the trial an account may add %d hosts (%v), want 0", n, err)
	}
	if ok, err := g.FleetAllowed(ctx, pool, u.ID); err != nil || !ok {
		t.Fatalf("after the trial FleetAllowed %v %v; the gate refuses first", ok, err)
	}
	const ended = "Your Own hardware trial ended on 24 October. Own hardware is $10 a month: choose it at https://repose.run/billing to start your machines again."
	for _, c := range gatedPaths(mine, fleet) {
		if r := refusal(t, g.Check(ctx, u, c.own)); r.Reason != billing.ReasonSubscriptionRequired || r.Message != ended {
			t.Errorf("after the trial: %s on the own host: %+v", c.name, r)
		}
		if r := refusal(t, g.Check(ctx, u, c.flt)); r.Reason != billing.ReasonSubscriptionRequired || r.Message != fleetMsg {
			t.Errorf("after the trial: %s on repose's servers: %+v", c.name, r)
		}
	}
	// A second trial cannot start.
	if err := g.StartOwnTrial(ctx, pool, u); err != nil {
		t.Fatal(err)
	}
	if again := user(t, pool, a); !again.OwnTrialEndsAt.Equal(*u.OwnTrialEndsAt) {
		t.Fatalf("a second trial moved the end to %v", again.OwnTrialEndsAt)
	}

	// After a plan ends, with no trial ever: the same refusal, without
	// the trial's date. Choosing a plan lifts it.
	b := seedAccount(t, pool, "own", "active", "", "")
	bhost := ownHost(t, pool, b, "mac-mini")
	bmine := projectOn(t, pool, b, "bmine", "stopped", &bhost)
	bfleet := projectOn(t, pool, b, "bfleet", "stopped", nil)
	if err := g.Check(ctx, user(t, pool, b), billing.Request{Class: "large", Project: bmine}); err != nil {
		t.Fatalf("on Own hardware: %v", err)
	}
	if _, err := pool.Exec(ctx, "update subscriptions set status = 'canceled' where id = $1", b.SubID); err != nil {
		t.Fatal(err)
	}
	const noPlan = "Machines on your own hosts need a plan. Own hardware is $10 a month: choose it at https://repose.run/billing to start your machines again."
	for _, c := range gatedPaths(bmine, bfleet) {
		if r := refusal(t, g.Check(ctx, user(t, pool, b), c.own)); r.Reason != billing.ReasonSubscriptionRequired || r.Message != noPlan {
			t.Errorf("after cancel: %s on the own host: %+v", c.name, r)
		}
	}
	if _, err := pool.Exec(ctx, "update subscriptions set status = 'active' where id = $1", b.SubID); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, user(t, pool, b), billing.Request{Class: "large", Project: bmine}); err != nil {
		t.Fatalf("a plan chosen again: %v", err)
	}

	// No trial for an account with a live plan, nor an exempt one.
	if err := g.StartOwnTrial(ctx, pool, user(t, pool, b)); err != nil {
		t.Fatal(err)
	}
	ex := seedAccount(t, pool, "", "exempt", "", "")
	if err := g.StartOwnTrial(ctx, pool, user(t, pool, ex)); err != nil {
		t.Fatal(err)
	}
	if user(t, pool, b).OwnTrialEndsAt != nil || user(t, pool, ex).OwnTrialEndsAt != nil {
		t.Fatal("a trial started for an account with a plan or an exempt one")
	}
}

// When the trial ends with no plan (I-1816): running machines are
// snapshotted and stopped, a billing_stopped event says why and what it
// costs, nothing is deleted, and the job runs once. An account that chose
// a plan by then is left running.
func TestOwnTrialEndStopsMachinesAndDeletesNothing(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	stop := &stopRecorder{}
	d := billing.NewDunning(pool, stop, events.New(pool, nop(), quiet()), withOwn(testConfig(f)), nop(), quiet())
	g := newGate(pool, f)

	a := seedAccount(t, pool, "", "none", "", "")
	if err := g.StartOwnTrial(ctx, pool, user(t, pool, a)); err != nil {
		t.Fatal(err)
	}
	h1, h2 := ownHost(t, pool, a, "box"), ownHost(t, pool, a, "mac-mini")
	running := []uuid.UUID{projectOn(t, pool, a, "one", "running", &h1), projectOn(t, pool, a, "two", "running", &h2)}
	stopped := projectOn(t, pool, a, "three", "stopped", &h1)
	snap := store.NewID()
	if _, err := pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason) values ($1, $2, $3, $4, 1, 'manual')`,
		snap, stopped, h1, "snap/"+snap.String()); err != nil {
		t.Fatal(err)
	}
	// A second account chose Own hardware during its trial.
	b := seedAccount(t, pool, "own", "active", "", "")
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = $2 where id = $1", b.UserID, g.Now().Add(14*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	bh := ownHost(t, pool, b, "box")
	bRunning := projectOn(t, pool, b, "kept", "running", &bh)

	// Before the end: nothing.
	d.Now = at(g.Now().Add(13 * 24 * time.Hour))
	if res, err := d.Run(ctx); err != nil || len(res.OwnTrialsEnded) != 0 || len(stop.calls) != 0 {
		t.Fatalf("before the end: %+v %v %d stops", res, err, len(stop.calls))
	}
	d.Now = at(g.Now().Add(14*24*time.Hour + time.Minute))
	res, err := d.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.OwnTrialsEnded) != 1 || res.OwnTrialsEnded[0].UserID != a.UserID || len(res.OwnTrialsEnded[0].Projects) != 2 {
		t.Fatalf("ended: %+v", res.OwnTrialsEnded)
	}
	got := map[uuid.UUID]bool{}
	for _, c := range stop.calls {
		got[*c.ProjectID] = true
		if c.Params["snapshot"] != true || c.Params["reason"] != "billing" {
			t.Fatalf("a stop without a snapshot: %+v", c)
		}
	}
	if !got[running[0]] || !got[running[1]] || got[bRunning] || len(stop.calls) != 2 {
		t.Fatalf("stopped %v: want one and two, and the account with a plan left running", got)
	}
	var hosts, snaps, projects int
	if err := pool.QueryRow(ctx, "select count(*) from hosts where owner_account_id = $1 and state = 'ready'", a.UserID).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from snapshots where id = $1 and deleted_at is null", snap).Scan(&snaps); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from projects where user_id = $1 and destroyed_at is null", a.UserID).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if hosts != 2 || snaps != 1 || projects != 3 {
		t.Fatalf("after the end %d hosts, %d snapshots, %d projects: want 2, 1, 3, nothing deleted", hosts, snaps, projects)
	}
	var stoppedEvents int
	if err := pool.QueryRow(ctx, "select count(*) from events where project_id = any($1) and kind = $2 and summary like '%Own hardware trial ended%$10 a month%'",
		running, billing.KindBillingStopped).Scan(&stoppedEvents); err != nil {
		t.Fatal(err)
	}
	if stoppedEvents != 2 {
		t.Fatalf("%d billing_stopped events naming the trial and the price, want 2", stoppedEvents)
	}
	if userField(t, pool, a, "own_trial_closed_at") == "" || userField(t, pool, b, "own_trial_closed_at") == "" {
		t.Fatal("own_trial_closed_at not set")
	}
	// Once.
	if res, err := d.Run(ctx); err != nil || len(res.OwnTrialsEnded) != 0 || len(stop.calls) != 2 {
		t.Fatalf("a second run: %+v %v %d stops", res, err, len(stop.calls))
	}
}
