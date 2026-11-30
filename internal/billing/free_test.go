package billing_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
)

// The Free plan (DECISIONS I-1814): an account with no plan owns one
// host, and every gated action on a machine there is let through, while
// the same action on repose's servers is refused. The two bugs of the
// proposal's §3.2 sit one boolean apart in Gate.check: the leak (a
// fleet machine let through) and the wedge (one path on the own host
// forgotten), so each path is asked both ways.

// ownHost adds a live host the account owns, created at the given time.
func ownHost(t *testing.T, pool *db.Pool, a account, name string, created time.Time) uuid.UUID {
	t.Helper()
	id := store.NewID()
	if _, err := pool.Exec(context.Background(), `insert into hosts (id, name, state, owner_account_id, created_at) values ($1, $2, 'ready', $3, $4)`,
		id, name, a.UserID, created); err != nil {
		t.Fatal(err)
	}
	return id
}

// projectOn adds a project placed on host.
func projectOn(t *testing.T, pool *db.Pool, a account, slug, state string, host *uuid.UUID) uuid.UUID {
	t.Helper()
	id := addProject(t, pool, a, slug, "large", state, 40<<30)
	if _, err := pool.Exec(context.Background(), "update projects set host_id = $2 where id = $1", id, host); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestFreeGateEveryPath(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	a := seedAccount(t, pool, "", "none", "", "")
	u := user(t, pool, a)

	if n, err := g.HostsAllowed(ctx, pool, u); err != nil || n != billing.FreeOwnHosts {
		t.Fatalf("Free may add %d hosts (%v), want 1", n, err)
	}
	if free, err := g.OnFree(ctx, pool, u); err != nil || !free {
		t.Fatalf("an account with no plan is on Free: %v %v", free, err)
	}
	if ok, err := g.FleetAllowed(ctx, pool, u.ID); err != nil || ok {
		t.Fatalf("Free may be placed on the fleet: %v %v; placement must keep it on its own host", ok, err)
	}

	// No host yet: every create is the fleet's, and the refusal names
	// both ways in.
	r := refusal(t, g.Check(ctx, u, billing.Request{Class: "large", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 40 << 30}))
	if r.Reason != billing.ReasonSubscriptionRequired || r.Message != "Choose a cloud plan at https://repose.run/billing, or add a Linux box or Mac mini of your own for free." {
		t.Fatalf("a create with no host: %+v", r)
	}

	host := ownHost(t, pool, a, "box", a.Period.Start)
	mine := projectOn(t, pool, a, "mine", "stopped", &host)
	fleet := projectOn(t, pool, a, "fleet", "stopped", nil)

	for _, c := range []struct {
		name     string
		own, flt billing.Request
	}{
		// POST /projects: placement puts it on the host (OwnHost), or the
		// account asked for repose's servers.
		{"create", billing.Request{Class: "xl", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 500 << 30, OwnHost: true},
			billing.Request{Class: "large", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 40 << 30}},
		// start, a wake that boots a stopped machine, and the api's own
		// resume after a host restart (lifecycle.Start).
		{"start", billing.Request{Class: "large", Project: mine}, billing.Request{Class: "large", Project: fleet}},
		{"resume", billing.Request{Class: "large", Project: mine, Resume: true}, billing.Request{Class: "large", Project: fleet, Resume: true}},
		// a class change and a grown disk (PATCH, POST /resize).
		{"class change", billing.Request{Class: "xl", Project: mine}, billing.Request{Class: "xl", Project: fleet}},
		{"grow disk", billing.Request{Disk: true, VolumeBytes: 900 << 30, Project: mine}, billing.Request{Disk: true, VolumeBytes: 60 << 30, Project: fleet}},
		// restore in place, and a copy of a snapshot kept where it lives.
		{"restore in place", billing.Request{Class: "large", Project: mine}, billing.Request{Class: "large", Project: fleet}},
		{"restore as new", billing.Request{Class: "large", Disk: true, AddHeldBytes: 10 << 30, VolumeBytes: 40 << 30, OwnHost: true},
			billing.Request{Class: "large", Disk: true, AddHeldBytes: 10 << 30, VolumeBytes: 40 << 30}},
	} {
		if err := g.Check(ctx, u, c.own); err != nil {
			t.Errorf("%s on the account's own host: %v, want it allowed (the wedge)", c.name, err)
		}
		if r := refusal(t, g.Check(ctx, u, c.flt)); r.Reason != billing.ReasonSubscriptionRequired ||
			r.Message != "Machines on repose's servers need a cloud plan. Choose one at https://repose.run/billing." {
			t.Errorf("%s on repose's servers: %+v, want subscription_required (the leak)", c.name, r)
		}
	}

	// Suspended still refuses on the own host.
	if _, err := pool.Exec(ctx, "update users set billing_status = 'suspended', suspended_at = now(), suspended_reason = 'abuse' where id = $1", a.UserID); err != nil {
		t.Fatal(err)
	}
	if r := refusal(t, g.Check(ctx, user(t, pool, a), billing.Request{Class: "large", Project: mine})); r.Reason != billing.ReasonSuspended {
		t.Fatalf("a suspended Free account: %+v", r)
	}
}

// A plan that ended on an account holding three hosts (I-1814, the
// owner's ruling of 2026-11-30): nothing is deleted, the machines on the
// oldest host keep running, the ones on the other two and on repose's
// servers are stopped with a snapshot, and a create or a start past the
// first host is refused naming the two to remove, until they are removed.
func TestCancelledMultiHostSubscriptionStopsExcessHostsAndKeepsSnapshots(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	stop := &stopRecorder{}
	w := billing.NewWebhooks(pool, withOwn(testConfig(f)), nop(), quiet())
	w.Now = at(time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC))
	w.Stop = stop
	a := seedAccount(t, pool, "", "none", "", "")
	start := a.Period.Start
	first := ownHost(t, pool, a, "mac-1", start)
	second := ownHost(t, pool, a, "box-2", start.Add(time.Hour))
	third := ownHost(t, pool, a, "box-3", start.Add(2*time.Hour))
	onFirst := projectOn(t, pool, a, "on-first", "running", &first)
	onSecond := projectOn(t, pool, a, "on-second", "running", &second)
	onThird := projectOn(t, pool, a, "on-third", "running", &third)
	onFleet := projectOn(t, pool, a, "on-fleet", "running", nil)
	snap := store.NewID()
	if _, err := pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason) values ($1, $2, $3, $4, 1, 'manual')`, snap, onThird, third, "snap/"+snap.String()); err != nil {
		t.Fatal(err)
	}

	must := func(kind string, data map[string]any) {
		t.Helper()
		if err := post(t, w, f, event(kind, data)); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	must("subscription.active", subData("sub_own", a, "prod_own_test", "active", nil))
	g := newGate(pool, f)
	if err := g.Check(ctx, user(t, pool, a), billing.Request{Class: "large", Project: onThird}); err != nil {
		t.Fatalf("on Own hardware every host runs: %v", err)
	}
	must("subscription.revoked", subData("sub_own", a, "prod_own_test", "canceled", nil))

	stopped := map[uuid.UUID]bool{}
	for _, c := range stop.calls {
		stopped[*c.ProjectID] = true
		if c.Params["snapshot"] != true || c.Params["reason"] != "billing" {
			t.Fatalf("a stop without a snapshot: %+v", c)
		}
	}
	if stopped[onFirst] || !stopped[onSecond] || !stopped[onThird] || !stopped[onFleet] || len(stop.calls) != 3 {
		t.Fatalf("stopped %v: want on-second, on-third and on-fleet, and on-first kept running", stopped)
	}
	var hosts, snaps int
	if err := pool.QueryRow(ctx, "select count(*) from hosts where owner_account_id = $1 and state = 'ready'", a.UserID).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from snapshots where id = $1 and deleted_at is null", snap).Scan(&snaps); err != nil {
		t.Fatal(err)
	}
	if hosts != 3 || snaps != 1 {
		t.Fatalf("after the end %d hosts and %d snapshots are left, want 3 and 1: nothing is deleted", hosts, snaps)
	}

	u := user(t, pool, a)
	const want = "Free includes one host of your own, and box-2 and box-3 are past it. Remove them, or choose a plan at https://repose.run/billing"
	if err := g.Check(ctx, u, billing.Request{Class: "large", Project: onFirst}); err != nil {
		t.Fatalf("a start on the oldest host: %v", err)
	}
	for name, req := range map[string]billing.Request{
		"start on box-3": {Class: "large", Project: onThird},
		"create":         {Class: "large", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 40 << 30, OwnHost: true},
	} {
		r := refusal(t, g.Check(ctx, u, req))
		if r.Reason != billing.ReasonHostLimit || r.Message != want || r.Detail["limit"] != 1 {
			t.Fatalf("%s: %+v", name, r)
		}
		if h, _ := r.Detail["hosts"].([]string); len(h) != 2 || h[0] != "box-2" || h[1] != "box-3" {
			t.Fatalf("%s names %v", name, r.Detail["hosts"])
		}
	}
	if r := refusal(t, g.Check(ctx, u, billing.Request{Class: "large", Project: onFleet})); r.Reason != billing.ReasonSubscriptionRequired {
		t.Fatalf("a start on repose's servers: %+v", r)
	}
	// One removed: the message names the one left.
	if _, err := pool.Exec(ctx, "update hosts set state = 'retired' where id = $1", second); err != nil {
		t.Fatal(err)
	}
	if r := refusal(t, g.Check(ctx, u, billing.Request{Class: "large", Project: onThird})); r.Message != "Free includes one host of your own, and box-3 is past it. Remove it, or choose a plan at https://repose.run/billing" {
		t.Fatalf("with one host past Free: %q", r.Message)
	}
	// Both removed: everything left runs.
	if _, err := pool.Exec(ctx, "update hosts set state = 'retired' where id = $1", third); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, u, billing.Request{Class: "large", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 40 << 30, OwnHost: true}); err != nil {
		t.Fatalf("a create at the limit: %v", err)
	}
}
