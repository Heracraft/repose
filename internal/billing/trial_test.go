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

// ownHost adds a live host the account owns, joined.
func ownHost(t *testing.T, pool *db.Pool, a account, name string) uuid.UUID {
	t.Helper()
	id := store.NewID()
	if _, err := pool.Exec(context.Background(), `insert into hosts (id, name, state, owner_account_id, registered_at, last_heartbeat_at) values ($1, $2, 'ready', $3, now(), now())`,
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
	// Before the trial: three hosts may be added, and the account is kept
	// off repose's servers.
	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != billing.OwnTrialHosts {
		t.Fatalf("before the trial an account may add %d hosts (%v), want 3", n, err)
	}
	if ok, err := g.FleetAllowed(ctx, pool, u.ID); err != nil || ok {
		t.Fatalf("before the trial FleetAllowed %v %v, want false", ok, err)
	}
	// A host added but not joined starts nothing (cr-free P3-1).
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, state, owner_account_id) values ($1, 'waiting', 'registering', $2)`, store.NewID(), a.UserID); err != nil {
		t.Fatal(err)
	}
	if tr, err := g.StartOwnTrialIfDue(ctx, pool, u); err != nil || !tr.Available() {
		t.Fatalf("a host that has not joined started the trial: %+v %v", tr, err)
	}
	host := ownHost(t, pool, a, "box")
	mine := projectOn(t, pool, a, "mine", "stopped", &host)
	fleet := projectOn(t, pool, a, "fleet", "stopped", nil)

	// The first own-host check starts it, from the gate's clock.
	if err := g.Check(ctx, u, billing.Request{Class: "large", Project: mine}); err != nil {
		t.Fatalf("the first start on the joined host: %v", err)
	}
	u = user(t, pool, a)
	if want := g.Now().Add(14 * 24 * time.Hour); u.OwnTrialEndsAt == nil || !u.OwnTrialEndsAt.Equal(want) {
		t.Fatalf("trial ends %v, want %v", u.OwnTrialEndsAt, want)
	}

	// During the trial.
	if ok, err := g.FleetAllowed(ctx, pool, u.ID); err != nil || ok {
		t.Fatalf("in the trial the account may be placed on the fleet: %v %v; placement must keep it on its own host", ok, err)
	}
	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != 3 {
		t.Fatalf("in the trial an account may add %d hosts (%v), want 3", n, err)
	}
	if l := billing.LimitsAt(u, nil, g.Now()); l.Hosts != 3 {
		t.Fatalf("/me limits.hosts %d in the trial, want 3", l.Hosts)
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
	// with its price and the UTC day; no host may be added.
	g.Now = at(u.OwnTrialEndsAt.Add(time.Minute))
	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != 0 {
		t.Fatalf("after the trial an account may add %d hosts (%v), want 0", n, err)
	}
	if ok, err := g.FleetAllowed(ctx, pool, u.ID); err != nil || !ok {
		t.Fatalf("after the trial FleetAllowed %v %v; the gate refuses first", ok, err)
	}
	const ended = "Your Own hardware trial ended on 24 October. Own hardware is $10 a month: choose it at https://repose.run/billing."
	for _, c := range gatedPaths(mine, fleet) {
		if r := refusal(t, g.Check(ctx, u, c.own)); r.Reason != billing.ReasonSubscriptionRequired || r.Message != ended {
			t.Errorf("after the trial: %s on the own host: %+v", c.name, r)
		}
		if r := refusal(t, g.Check(ctx, u, c.flt)); r.Reason != billing.ReasonSubscriptionRequired || r.Message != fleetMsg {
			t.Errorf("after the trial: %s on repose's servers: %+v", c.name, r)
		}
	}
	// A second trial cannot start.
	if _, err := g.StartOwnTrialIfDue(ctx, pool, u); err != nil {
		t.Fatal(err)
	}
	if again := user(t, pool, a); !again.OwnTrialEndsAt.Equal(*u.OwnTrialEndsAt) {
		t.Fatalf("a second trial moved the end to %v", again.OwnTrialEndsAt)
	}

	// An account that had a host before the trial existed, or whose plan
	// ended, gets the trial at its first own-host check (cr-free P2-1).
	g.Now = at(time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC))
	b := seedAccount(t, pool, "own", "active", "", "")
	bhost := ownHost(t, pool, b, "mac-mini")
	bmine := projectOn(t, pool, b, "bmine", "stopped", &bhost)
	if _, err := pool.Exec(ctx, "update subscriptions set status = 'canceled' where id = $1", b.SubID); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, user(t, pool, b), billing.Request{Class: "large", Project: bmine}); err != nil {
		t.Fatalf("a host from before, with no plan: %v, want the trial", err)
	}
	if user(t, pool, b).OwnTrialEndsAt == nil {
		t.Fatal("no trial started for an account that had a host before")
	}
	// After that trial, the sentence with no date when none ran is the
	// exempt-free fallback; with a plan again it passes.
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = '2026-10-01T00:00:00Z' where id = $1", b.UserID); err != nil {
		t.Fatal(err)
	}
	if r := refusal(t, g.Check(ctx, user(t, pool, b), billing.Request{Class: "large", Project: bmine})); r.Message != "Your Own hardware trial ended on 1 October. Own hardware is $10 a month: choose it at https://repose.run/billing." {
		t.Fatalf("after b's trial: %q", r.Message)
	}
	if _, err := pool.Exec(ctx, "update subscriptions set status = 'active' where id = $1", b.SubID); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, user(t, pool, b), billing.Request{Class: "large", Project: bmine}); err != nil {
		t.Fatalf("a plan chosen again: %v", err)
	}
	// No trial for an account with a live plan, nor an exempt one.
	ex := seedAccount(t, pool, "", "exempt", "", "")
	ownHost(t, pool, ex, "ex-box")
	c := seedAccount(t, pool, "solo", "active", "", "")
	ownHost(t, pool, c, "c-box")
	for _, acct := range []account{ex, c} {
		if _, err := g.StartOwnTrialIfDue(ctx, pool, user(t, pool, acct)); err != nil {
			t.Fatal(err)
		}
		if user(t, pool, acct).OwnTrialEndsAt != nil {
			t.Fatal("a trial started for an account with a plan or an exempt one")
		}
	}
	if billing.OwnNeedsPlanMessage(billing.OwnTrial{}, g.Now(), "https://repose.run/billing") != "Your own hosts need a plan. Own hardware is $10 a month: choose it at https://repose.run/billing." {
		t.Fatal("the no-trial sentence")
	}
}

// The trial's jobs on the dunning tick (I-1814, I-1816): a joined host
// starts the trial; two warnings, three days and one day before the end;
// at the end the running machines are snapshotted and stopped, one email,
// nothing deleted, once; an account that chose a plan is left running; a
// lapsed account's host offline 30 days with nothing on it is marked
// removed so its address goes back; and one account's error does not stop
// the others.
func TestOwnTrialJobs(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	stop := &stopRecorder{}
	d := billing.NewDunning(pool, stop, events.New(pool, nop(), quiet()), withOwn(testConfig(f)), nop(), quiet())
	t0 := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)

	// Start: the tick starts the trial of an account whose host joined.
	a := seedAccount(t, pool, "", "none", "", "")
	h1, h2 := ownHost(t, pool, a, "box"), ownHost(t, pool, a, "mac-mini")
	d.Now = at(t0)
	res, err := d.Run(ctx)
	if err != nil || len(res.OwnTrials.Started) != 1 || res.OwnTrials.Started[0] != a.UserID {
		t.Fatalf("start: %+v %v", res.OwnTrials, err)
	}
	ends := t0.Add(14 * 24 * time.Hour)
	if u := user(t, pool, a); u.OwnTrialEndsAt == nil || !u.OwnTrialEndsAt.Equal(ends) {
		t.Fatalf("trial ends %v, want %v", u.OwnTrialEndsAt, ends)
	}
	running := []uuid.UUID{projectOn(t, pool, a, "one", "running", &h1), projectOn(t, pool, a, "two", "running", &h2)}
	stopped := projectOn(t, pool, a, "three", "stopped", &h1)
	snap := store.NewID()
	if _, err := pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason) values ($1, $2, $3, $4, 1, 'manual')`,
		snap, stopped, h1, "snap/"+snap.String()); err != nil {
		t.Fatal(err)
	}
	// A second account chose Own hardware during its trial.
	b := seedAccount(t, pool, "own", "active", "", "")
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = $2 where id = $1", b.UserID, ends); err != nil {
		t.Fatal(err)
	}
	bh := ownHost(t, pool, b, "box")
	bRunning := projectOn(t, pool, b, "kept", "running", &bh)

	warnings := func(acct account) int {
		var n int
		if err := pool.QueryRow(ctx, "select count(*) from events where user_id = $1 and kind = $2", acct.UserID, billing.KindOwnTrialEnding).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Warn: none at four days, one at three days (however often the tick
	// runs), a second at one day, and no more.
	for _, c := range []struct {
		before time.Duration
		want   int
	}{{4 * 24 * time.Hour, 0}, {3*24*time.Hour - time.Hour, 1}, {2 * 24 * time.Hour, 1}, {23 * time.Hour, 2}, {2 * time.Hour, 2}} {
		d.Now = at(ends.Add(-c.before))
		for i := 0; i < 2; i++ {
			if _, err := d.Run(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if n := warnings(a); n != c.want {
			t.Fatalf("%v before the end: %d warnings, want %d", c.before, n, c.want)
		}
		if n := warnings(b); n != 0 {
			t.Fatalf("a paying account was warned %d times", n)
		}
	}
	if len(stop.calls) != 0 {
		t.Fatalf("%d stops before the end", len(stop.calls))
	}

	// End.
	d.Now = at(ends.Add(time.Minute))
	res, err = d.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.OwnTrials.Ended) != 1 || res.OwnTrials.Ended[0].UserID != a.UserID || len(res.OwnTrials.Ended[0].Projects) != 2 {
		t.Fatalf("ended: %+v", res.OwnTrials.Ended)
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
	var hosts, snaps, projects, ended int
	if err := pool.QueryRow(ctx, "select count(*) from hosts where owner_account_id = $1 and state = 'ready'", a.UserID).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from snapshots where id = $1 and deleted_at is null", snap).Scan(&snaps); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from projects where user_id = $1 and destroyed_at is null", a.UserID).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from events where user_id = $1 and kind = $2", a.UserID, billing.KindOwnTrialEnded).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if hosts != 2 || snaps != 1 || projects != 3 || ended != 1 {
		t.Fatalf("after the end %d hosts, %d snapshots, %d projects, %d end emails: want 2, 1, 3, 1", hosts, snaps, projects, ended)
	}
	if userField(t, pool, a, "own_trial_closed_at") == "" || userField(t, pool, b, "own_trial_closed_at") == "" {
		t.Fatal("own_trial_closed_at not set")
	}
	if res, err := d.Run(ctx); err != nil || len(res.OwnTrials.Ended) != 0 || len(stop.calls) != 2 {
		t.Fatalf("a second run: %+v %v %d stops", res.OwnTrials, err, len(stop.calls))
	}

	// Release: 31 days on, the lapsed account's hosts have not answered.
	// The one holding machines keeps its address; the empty one is
	// marked removed; the paying account's host is untouched.
	h3 := ownHost(t, pool, a, "spare")
	if _, err := pool.Exec(ctx, "update hosts set last_heartbeat_at = $2 where owner_account_id in ($1, $3)", a.UserID, ends.Add(-time.Hour), b.UserID); err != nil {
		t.Fatal(err)
	}
	d.Now = at(ends.Add(31 * 24 * time.Hour))
	res, err = d.Run(ctx)
	if err != nil || len(res.OwnTrials.Released) != 1 || res.OwnTrials.Released[0] != h3 {
		t.Fatalf("released %v (%v), want spare alone", res.OwnTrials.Released, err)
	}
	for id, want := range map[uuid.UUID]string{h1: "ready", h2: "ready", h3: "retired", bh: "ready"} {
		var state string
		if err := pool.QueryRow(ctx, "select state from hosts where id = $1", id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != want {
			t.Fatalf("host %s is %s, want %s", id, state, want)
		}
	}
	if res.OwnTrials.Failed != 0 {
		t.Fatalf("%d steps failed", res.OwnTrials.Failed)
	}
}

// A plan cancelled during the account's Own hardware trial stops only the
// machines the trial does not allow (cr-free P3-2): the ones on repose's
// servers.
func TestPlanEndDuringTheOwnTrialKeepsOwnHostMachines(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	stop := &stopRecorder{}
	w := newHooks(t, pool, f, stop, nil) // Now: 2026-10-03 12:00 UTC
	a := seedAccount(t, pool, "", "none", "", "")
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = $2 where id = $1", a.UserID, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	h := ownHost(t, pool, a, "box")
	mine := projectOn(t, pool, a, "mine", "running", &h)
	fleet := projectOn(t, pool, a, "fleet", "running", nil)
	must := func(kind string, data map[string]any) {
		t.Helper()
		if err := post(t, w, f, event(kind, data)); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	must("subscription.active", subData("sub_solo_t", a, "prod_solo_test", "active", nil))
	must("subscription.revoked", subData("sub_solo_t", a, "prod_solo_test", "canceled", nil))
	if len(stop.calls) != 1 || *stop.calls[0].ProjectID != fleet {
		t.Fatalf("stops %+v: want the fleet machine alone, %s kept", stop.calls, mine)
	}
}

// Paying during the trial keeps the days left (cr-free P2-3): the Own
// hardware checkout carries them as its trial, rounded up; after the
// trial it carries none and turns the product's off.
func TestOwnCheckoutKeepsTheTrialDaysLeft(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	p := billing.NewPolar(withOwn(testConfig(f)), quiet())
	o := billing.NewOverage(pool, p, withOwn(testConfig(f)), &stopRecorder{}, nop(), quiet())
	svc := billing.NewService(pool, p, withOwn(testConfig(f)), &billing.SubscriptionSeats{Pool: pool, Total: 30}, o, quiet())
	a := seedAccount(t, pool, "", "none", "", "")
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = now() + interval '11 days 3 hours' where id = $1", a.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Checkout(ctx, user(t, pool, a), "own", ""); err != nil {
		t.Fatal(err)
	}
	body := f.Bodies["POST /checkouts/"][0]
	if body["trial_interval"] != "day" || body["trial_interval_count"] != float64(12) || body["allow_trial"] != nil {
		t.Fatalf("a checkout on day 3 of the trial: %v, want a 12-day trial", body)
	}
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = now() - interval '1 day' where id = $1", a.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Checkout(ctx, user(t, pool, a), "own", ""); err != nil {
		t.Fatal(err)
	}
	if body := f.Bodies["POST /checkouts/"][1]; body["allow_trial"] != false || body["trial_interval_count"] != nil {
		t.Fatalf("a checkout after the trial: %v, want no trial", body)
	}
}
