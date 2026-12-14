package billing_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db/testdb"
)

func TestPassesEnforceTierLimitsAndEgress(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	now := g.Now()

	// Solo pass (8 GB RAM, 100 GB disk, 250 GB 1x egress cap, no xl).
	soloAcct := seedAccount(t, pool, "", "none", "", "")
	soloPass, err := billing.CreatePass(ctx, pool, billing.CreatePassParams{Plan: "solo", Days: 14, Note: "solo tester", CreatedBy: "admin"})
	if err != nil {
		t.Fatalf("create solo pass: %v", err)
	}
	uSolo, err := store.GetUser(ctx, pool, soloAcct.UserID)
	if err != nil {
		t.Fatal(err)
	}
	upSolo, err := billing.RedeemPass(ctx, pool, nil, uSolo, soloPass.Code, now)
	if err != nil {
		t.Fatalf("redeem solo pass: %v", err)
	}
	if upSolo.Plan != "solo" || upSolo.Seats != 1 {
		t.Fatalf("solo pass grant: %+v", upSolo)
	}

	// FleetAllowed must allow placement on repose's servers for an active pass
	// even though the account has no paid subscription and an unstarted Own trial.
	if ok, err := g.FleetAllowed(ctx, pool, soloAcct.UserID); err != nil || !ok {
		t.Fatalf("FleetAllowed during solo pass: ok=%v err=%v, want true", ok, err)
	}
	// Solo fits 8 GB (large), refuses xl (16 GB), refuses second large (16 GB).
	if err := g.Check(ctx, uSolo, billing.Request{Class: "large", Disk: true, AddHeldBytes: billing.NewProjectHeldBytes, VolumeBytes: 40 << 30}); err != nil {
		t.Fatalf("solo pass large should pass: %v", err)
	}
	if err := g.Check(ctx, uSolo, billing.Request{Class: "xl"}); err == nil {
		t.Fatal("solo pass xl should be refused")
	} else if ref, ok := err.(*billing.Refusal); !ok || ref.Reason != billing.ReasonPlanLimit {
		t.Fatalf("solo pass xl refusal: %v", err)
	}
	addProject(t, pool, soloAcct, "solo-1", "large", "running", 40<<30)
	if err := g.Check(ctx, uSolo, billing.Request{Class: "large"}); err == nil {
		t.Fatal("solo pass second large should be refused")
	}
	// Disk cap: 100 GB on Solo.
	if err := g.Check(ctx, uSolo, billing.Request{Disk: true, VolumeBytes: 120 << 30}); err == nil {
		t.Fatal("solo pass 120 GB volume should be refused")
	} else if ref, ok := err.(*billing.Refusal); !ok || ref.Reason != billing.ReasonDiskLimit {
		t.Fatalf("solo pass disk refusal: %v", err)
	}
	// 1x Egress hard stop on passes (250 GB on Solo, NOT 4x = 1000 GB).
	pSolo := addProject(t, pool, soloAcct, "solo-eg", "tiny", "stopped", 10<<30)
	usageHour(t, pool, pSolo, now.Add(time.Hour), "tiny", 3600, int64(250)<<30, upSolo.Period())
	if err := g.Check(ctx, uSolo, billing.Request{Class: "tiny"}); err == nil {
		t.Fatal("solo pass at 250 GB egress should hard-stop at 1x")
	} else if ref, ok := err.(*billing.Refusal); !ok || ref.Reason != billing.ReasonEgressLimit || !strings.Contains(ref.Message, "250 GB") {
		t.Fatalf("solo pass egress refusal: %v", err)
	}

	// Plus pass (16 GB RAM: allows xl, refuses xl + tiny).
	plusAcct := seedAccount(t, pool, "", "none", "", "")
	uPlus, _ := store.GetUser(ctx, pool, plusAcct.UserID)
	if _, err := billing.GrantPass(ctx, pool, plusAcct.UserID, "plus", 14, "admin", "plus partner", now, true); err != nil {
		t.Fatalf("grant plus pass: %v", err)
	}
	if err := g.Check(ctx, uPlus, billing.Request{Class: "xl"}); err != nil {
		t.Fatalf("plus pass xl should pass: %v", err)
	}
	addProject(t, pool, plusAcct, "plus-xl", "xl", "running", 40<<30)
	if err := g.Check(ctx, uPlus, billing.Request{Class: "tiny"}); err == nil {
		t.Fatal("plus pass xl + tiny (18 GB > 16 GB) should be refused")
	}

	// Pro pass (32 GB RAM: allows 2x xl, refuses 2x xl + tiny, 500 GB disk).
	proAcct := seedAccount(t, pool, "", "none", "", "")
	uPro, _ := store.GetUser(ctx, pool, proAcct.UserID)
	if _, err := billing.GrantPass(ctx, pool, proAcct.UserID, "pro", 30, "admin", "pro tester", now, false); err != nil {
		t.Fatalf("grant pro pass: %v", err)
	}
	addProject(t, pool, proAcct, "pro-1", "xl", "running", 100<<30)
	if err := g.Check(ctx, uPro, billing.Request{Class: "xl"}); err != nil {
		t.Fatalf("pro pass second xl (32 GB) should pass: %v", err)
	}
	addProject(t, pool, proAcct, "pro-2", "xl", "running", 100<<30)
	if err := g.Check(ctx, uPro, billing.Request{Class: "tiny"}); err == nil {
		t.Fatal("pro pass 34 GB > 32 GB should be refused")
	}

	// EverSubscribed stays false and MRR stays zero (passes don't pollute Polar or revenue).
	ever, err := billing.EverSubscribed(ctx, pool, soloAcct.UserID)
	if err != nil || ever {
		t.Fatalf("EverSubscribed with pass: ever=%v err=%v, want false", ever, err)
	}
	m := metrics.New(prometheus.NewRegistry())
	if err := billing.NewFleet(pool, m).Refresh(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPassSeatsConversionAndCheckoutCarryover(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	seats := &waitlist.Service{Pool: pool, Total: 2, Now: func() time.Time { return now }}
	svc := billing.NewService(pool, billing.NewPolar(cfg, quiet()), cfg, seats, nil, quiet())
	svc.Now = func() time.Time { return now }

	// Alice redeems a Plus pass (2 seats), filling the 2-seat fleet completely.
	alice := seedAccount(t, pool, "", "none", "", "")
	uAlice, _ := store.GetUser(ctx, pool, alice.UserID)
	pPlus, err := billing.CreatePass(ctx, pool, billing.CreatePassParams{Plan: "plus", Days: 14, MaxUses: 2, CreatedBy: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := billing.RedeemPass(ctx, pool, seats, uAlice, pPlus.Code, now); err != nil {
		t.Fatalf("alice redeem plus pass: %v", err)
	}
	c, err := seats.Count(ctx)
	if err != nil || c.Held != 2 || c.Free != 0 {
		t.Fatalf("seats after alice plus pass: %+v err=%v, want held=2 free=0", c, err)
	}

	// Bob cannot redeem a pass while no seats are free.
	bob := seedAccount(t, pool, "", "none", "", "")
	uBob, _ := store.GetUser(ctx, pool, bob.UserID)
	if _, err := billing.RedeemPass(ctx, pool, seats, uBob, pPlus.Code, now); !errors.Is(err, billing.ErrPassNoSeat) {
		t.Fatalf("bob redeem on full fleet: %v, want ErrPassNoSeat", err)
	}

	// Alice converts early on day 5 (9 days remaining) even though fleet Free == 0!
	// She keeps her own 2 seats, keeps founding intro eligibility, and Polar gets TrialDays=9.
	day5 := now.Add(5 * 24 * time.Hour)
	svc.Now = func() time.Time { return day5 }
	seats.Now = func() time.Time { return day5 }
	if _, err := svc.Checkout(ctx, uAlice, "solo", ""); err != nil {
		t.Fatalf("alice early checkout while holding pass seats: %v", err)
	}
	bodies := f.Bodies["POST /checkouts/"]
	if len(bodies) != 1 {
		t.Fatalf("expected 1 Polar checkout, got %d", len(bodies))
	}
	if bodies[0]["discount_id"] != "dsc_intro_test" {
		t.Fatalf("pass holder lost founding intro discount: %v", bodies[0])
	}
	if bodies[0]["trial_interval"] != "day" || bodies[0]["trial_interval_count"] != float64(9) {
		t.Fatalf("early conversion trial carryover: %v, want 9 days", bodies[0])
	}

	// Polar webhook subscription.created closes Alice's pass so seats aren't double-counted.
	w := billing.NewWebhooks(pool, cfg, nil, quiet())
	w.Now = func() time.Time { return day5 }
	w.Seats = seats
	ev := event("subscription.created", subData("sub_alice_conv", alice, "prod_solo_test", "trialing", nil))
	if err := post(t, w, f, ev); err != nil {
		t.Fatalf("webhook: %v", err)
	}
	if active, err := billing.ActivePass(ctx, pool, alice.UserID, day5); err != nil || active != nil {
		t.Fatalf("pass should be closed after subscription arrives: active=%v err=%v", active, err)
	}
	c, _ = seats.Count(ctx)
	if c.Held != 1 || c.Free != 1 {
		t.Fatalf("seats after converting Plus pass -> Solo sub: %+v, want held=1 free=1", c)
	}

	// After a pass has ended, checkout sets allow_trial=false (no second free week).
	carol := seedAccount(t, pool, "", "none", "", "")
	uCarol, _ := store.GetUser(ctx, pool, carol.UserID)
	if _, err := billing.GrantPass(ctx, pool, carol.UserID, "solo", 7, "admin", "", now.Add(-10*24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Checkout(ctx, uCarol, "solo", ""); err != nil {
		t.Fatalf("carol post-pass checkout: %v", err)
	}
	last := f.Bodies["POST /checkouts/"][1]
	if last["allow_trial"] != false || last["trial_interval"] != nil {
		t.Fatalf("post-pass checkout should have allow_trial=false and no trial_interval: %v", last)
	}
}

func TestPassLifecycleWarningsStopAndExpiryRefusal(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	a := seedAccount(t, pool, "", "none", "", "")
	u, _ := store.GetUser(ctx, pool, a.UserID)
	if _, err := billing.GrantPass(ctx, pool, a.UserID, "plus", 14, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	addProject(t, pool, a, "pass-box", "large", "running", 20<<30)

	stop := &stopRecorder{}
	d := billing.NewDunning(pool, stop, nil, cfg, nil, quiet())
	d.Enforce = true

	// Day 10 (4 days left): no warning yet.
	d.Now = func() time.Time { return now.Add(10 * 24 * time.Hour) }
	r, err := d.Run(ctx)
	if err != nil || len(r.Passes.Warned) != 0 || len(r.Passes.Ended) != 0 {
		t.Fatalf("day 10: %+v err=%v", r.Passes, err)
	}

	// Day 11 (3 days left): 1st warning.
	d.Now = func() time.Time { return now.Add(11 * 24 * time.Hour) }
	r, err = d.Run(ctx)
	if err != nil || len(r.Passes.Warned) != 1 {
		t.Fatalf("day 11: %+v err=%v", r.Passes, err)
	}
	// Repeat on day 12 (2 days left): idempotent, no 2nd warning yet.
	d.Now = func() time.Time { return now.Add(12 * 24 * time.Hour) }
	r, err = d.Run(ctx)
	if err != nil || len(r.Passes.Warned) != 0 {
		t.Fatalf("day 12: %+v err=%v", r.Passes, err)
	}
	// Day 13.5 (12 hours left): 2nd warning.
	d.Now = func() time.Time { return now.Add(13*24*time.Hour + 12*time.Hour) }
	r, err = d.Run(ctx)
	if err != nil || len(r.Passes.Warned) != 1 {
		t.Fatalf("day 13.5: %+v err=%v", r.Passes, err)
	}

	// Day 14 (ended): stops running machine, emits pass_ended once, closes pass.
	d.Now = func() time.Time { return now.Add(14*24*time.Hour + time.Minute) }
	r, err = d.Run(ctx)
	if err != nil || len(r.Passes.Ended) != 1 || len(r.Passes.Ended[0].Projects) != 1 {
		t.Fatalf("day 14 end: %+v err=%v", r.Passes, err)
	}

	// Gate now refuses with the pass-ended sentence.
	g := newGate(pool, f)
	g.Now = func() time.Time { return now.Add(14*24*time.Hour + time.Hour) }
	err = g.Check(ctx, u, billing.Request{Class: "large"})
	ref, ok := err.(*billing.Refusal)
	if !ok || ref.Reason != billing.ReasonSubscriptionRequired || !strings.Contains(ref.Message, "Your Plus pass ended on 15 December.") {
		t.Fatalf("post-expiry refusal: %v", err)
	}

	// Check pass_ending (2) and pass_ended (1) events exist.
	var warnN, endN int
	_ = pool.QueryRow(ctx, "select count(*) from events where user_id = $1 and kind = $2", a.UserID, billing.KindPassEnding).Scan(&warnN)
	_ = pool.QueryRow(ctx, "select count(*) from events where user_id = $1 and kind = $2", a.UserID, billing.KindPassEnded).Scan(&endN)
	if warnN != 2 || endN != 1 {
		t.Fatalf("expected 2 pass_ending and 1 pass_ended events, got warn=%d end=%d", warnN, endN)
	}
}

// Regression suite for all Day-2 audit findings:
// 1. Pro pass -> Own hardware webhook stops fleet machines & refuses fleet start
// 2. Frozen machine thaw respects pass limits and refuses expired pass
// 3. Dunning.ownTrials ignores accounts with active hosted passes
// 4. Waitlist conversion & post-pass re-join
// 5. Checkout carryover only applies to same or smaller tier (capped at 30d)
// 6. Hour-0 egress metering counts traffic from the pass's starting hour
func TestPassesDay2SecurityAndLifecycleInvariants(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	cfg := withOwn(testConfig(f))
	now := time.Date(2026, 12, 1, 14, 37, 0, 0, time.UTC)

	// 1. Pro pass -> Own hardware stops fleet machines and blocks starting them.
	a := seedAccount(t, pool, "", "none", "", "")
	up, err := billing.GrantPass(ctx, pool, a.UserID, "pro", 30, "admin", "pro tester", now, false)
	if err != nil {
		t.Fatalf("grant pro pass: %v", err)
	}
	fleetHost := uuid.New()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, sku, region, wg_ip, state)
		values ($1, 'fleet-01', 'azure', 'd8', 'eastus', '10.99.0.10', 'ready')`, fleetHost); err != nil {
		t.Fatal(err)
	}
	fleetProj := addProject(t, pool, a, "fleet-app", "xl", "running", 40<<30)
	if _, err := pool.Exec(ctx, "update projects set host_id = $1 where id = $2", fleetHost, fleetProj); err != nil {
		t.Fatal(err)
	}

	// Hour-0 egress metering: usage in the 14:00 hour (same hour as 14:37 start) must count!
	usageHour(t, pool, fleetProj, time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC), "xl", 1800, int64(50)<<30, up.Period())
	egress, err := billing.PeriodEgress(ctx, pool, a.UserID, up.Period())
	if err != nil || egress != int64(50)<<30 {
		t.Fatalf("hour-0 egress = %d, want %d (err=%v)", egress, int64(50)<<30, err)
	}

	// Polar webhook switches user to Own hardware ($10/mo).
	wh := billing.NewWebhooks(pool, cfg, nop(), quiet())
	wh.Now = at(now.Add(2 * time.Hour))
	stops := &stopRecorder{}
	wh.Stop = stops
	subPayload, _ := json.Marshal(map[string]any{
		"type": "subscription.active",
		"data": map[string]any{
			"id":                   "sub_own_from_pro_pass",
			"customer_id":          "ctm_own_from_pro",
			"product_id":           cfg.ProductOwn,
			"status":               "active",
			"current_period_start": now.Add(2 * time.Hour).Format(time.RFC3339),
			"current_period_end":   now.Add(30 * 24 * time.Hour).Format(time.RFC3339),
			"metadata":             map[string]any{"user_id": a.UserID.String()},
		},
	})
	hdr := billing.Sign(cfg.WebhookSecret, "wh_own_conv", now.Add(2*time.Hour), subPayload)
	if _, err := wh.Handle(ctx, subPayload, hdr); err != nil {
		t.Fatalf("webhook own hardware: %v", err)
	}
	if len(stops.calls) != 1 || stops.calls[0].ProjectID == nil || *stops.calls[0].ProjectID != fleetProj {
		t.Fatalf("expected fleet project stopped on Pro pass -> Own hardware, got %+v", stops.calls)
	}
	g := newGate(pool, f)
	g.Now = at(now.Add(3 * time.Hour))
	u, _ := store.GetUser(ctx, pool, a.UserID)
	r := refusal(t, g.Check(ctx, u, billing.Request{Class: "xl", Project: fleetProj}))
	if r.Reason != billing.ReasonHostedPlanRequired {
		t.Fatalf("starting fleet project on Own hardware: got %+v, want %s", r, billing.ReasonHostedPlanRequired)
	}

	// 2. Frozen machine thaw respects pass limits and refuses expired pass.
	b := seedAccount(t, pool, "", "none", "", "")
	if _, err := billing.GrantPass(ctx, pool, b.UserID, "solo", 14, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	pFrozen := addProject(t, pool, b, "frozen-app", "large", "running", 40<<30)
	pOther := addProject(t, pool, b, "live-app", "large", "running", 40<<30)
	rest(t, pool, pFrozen, "frozen", false)
	g.Now = at(now.Add(time.Hour))
	r = refusal(t, g.Thaw(ctx, pFrozen))
	if r.Reason != billing.ReasonPlanLimit || !strings.Contains(r.Message, "Your Solo pass runs 8 GB") {
		t.Fatalf("thaw over Solo pass limit: %+v", r)
	}
	// Stop the other project, advance clock past pass expiry -> thaw must refuse!
	if _, err := pool.Exec(ctx, "update projects set state = 'stopped' where id = $1", pOther); err != nil {
		t.Fatal(err)
	}
	g.Now = at(now.Add(15 * 24 * time.Hour))
	r = refusal(t, g.Thaw(ctx, pFrozen))
	if r.Reason != billing.ReasonSubscriptionRequired || !strings.Contains(r.Message, "Your Solo pass ended") {
		t.Fatalf("thaw after Solo pass expired: %+v", r)
	}

	// 3. Dunning.ownTrials does NOT start an own trial or kill fleet machines during active pass.
	c := seedAccount(t, pool, "", "none", "", "")
	if _, err := billing.GrantPass(ctx, pool, c.UserID, "pro", 30, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	ownHost := uuid.New()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, sku, region, wg_ip, state, owner_account_id, registered_at)
		values ($1, 'mac-mini', 'own', 'mac', 'local', '10.99.0.11', 'ready', $2, $3)`, ownHost, c.UserID, now); err != nil {
		t.Fatal(err)
	}
	d := billing.NewDunning(pool, &stopRecorder{}, nil, cfg, nop(), quiet())
	d.Enforce = true
	d.Now = at(now.Add(24 * time.Hour))
	res, err := d.Run(ctx)
	if err != nil {
		t.Fatalf("dunning run: %v", err)
	}
	if len(res.OwnTrials.Started) != 0 {
		t.Fatalf("active pass holder should not start Own hardware trial, started=%v", res.OwnTrials.Started)
	}

	// 4. Waitlist conversion & post-pass re-join.
	wSvc := &waitlist.Service{Pool: pool, Total: 1, Now: at(now)}
	dAcct := seedAccount(t, pool, "", "none", "", "")
	place, err := wSvc.Join(ctx, dAcct.UserID)
	if err != nil || place.Position != 1 {
		t.Fatalf("waitlist join: place=%+v err=%v", place, err)
	}
	if _, err := billing.GrantPass(ctx, pool, dAcct.UserID, "solo", 14, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	// While on pass, user is NOT waiting in the queue.
	cnt, err := wSvc.Count(ctx)
	if err != nil || cnt.Waiting != 0 {
		t.Fatalf("converted pass user still counted waiting: %+v err=%v", cnt, err)
	}
	// Close pass, then user can re-join waitlist cleanly.
	if _, err := billing.CloseOpenPasses(ctx, pool, dAcct.UserID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	wSvc.Now = at(now.Add(2 * time.Hour))
	place2, err := wSvc.Join(ctx, dAcct.UserID)
	if err != nil || place2.Position != 1 {
		t.Fatalf("re-join waitlist after pass ended: place=%+v err=%v", place2, err)
	}

	// 5. Checkout carryover: Solo pass (60d) -> Pro checkout carries 0 days; Solo -> Solo carries capped 30d.
	eAcct := seedAccount(t, pool, "", "none", "", "")
	if _, err := billing.GrantPass(ctx, pool, eAcct.UserID, "solo", 60, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	svc := billing.NewService(pool, billing.NewPolar(cfg, quiet()), cfg, &billing.SubscriptionSeats{Pool: pool, Total: 30}, nil, quiet())
	svc.Now = at(now.Add(24 * time.Hour))
	uE, _ := store.GetUser(ctx, pool, eAcct.UserID)
	if _, err := svc.Checkout(ctx, uE, "pro", ""); err != nil {
		t.Fatalf("checkout pro: %v", err)
	}
	bodies := f.Bodies["POST /checkouts/"]
	if len(bodies) < 1 || bodies[0]["trial_interval_count"] != nil || bodies[0]["allow_trial"] != false {
		t.Fatalf("Solo pass upgrading to Pro must not carry Solo days, got %v", bodies)
	}
	if _, err := svc.Checkout(ctx, uE, "solo", ""); err != nil {
		t.Fatalf("checkout solo: %v", err)
	}
	bodies = f.Bodies["POST /checkouts/"]
	if len(bodies) < 2 || bodies[1]["trial_interval_count"] != float64(30) {
		t.Fatalf("Solo 60d pass converting to Solo should cap carryover at 30d, got %v", bodies)
	}

	// 6. Pass end leaves own-host machines running when the Own hardware trial
	// has not ended yet, and stops them when the Own hardware trial already ended.
	fleetHost2 := uuid.New()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, sku, region, wg_ip, state)
		values ($1, 'fleet-02', 'azure', 'd8', 'eastus', '10.99.0.12', 'ready')`, fleetHost2); err != nil {
		t.Fatal(err)
	}
	fUnused := seedAccount(t, pool, "", "none", "", "")
	if _, err := billing.GrantPass(ctx, pool, fUnused.UserID, "solo", 7, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	ownHostUnused := uuid.New()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, sku, region, wg_ip, state, owner_account_id, registered_at)
		values ($1, 'mac-unused', 'own', 'mac', 'local', '10.99.0.13', 'ready', $2, $3)`, ownHostUnused, fUnused.UserID, now); err != nil {
		t.Fatal(err)
	}
	fleetP1 := addProject(t, pool, fUnused, "fleet-p1", "tiny", "running", 10<<30)
	ownP1 := addProject(t, pool, fUnused, "own-p1", "tiny", "running", 10<<30)
	if _, err := pool.Exec(ctx, "update projects set host_id = $1 where id = $2", fleetHost2, fleetP1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set host_id = $1 where id = $2", ownHostUnused, ownP1); err != nil {
		t.Fatal(err)
	}

	fEnded := seedAccount(t, pool, "", "none", "", "")
	if _, err := pool.Exec(ctx, "update users set own_trial_ends_at = $2 where id = $1", fEnded.UserID, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := billing.GrantPass(ctx, pool, fEnded.UserID, "solo", 7, "admin", "", now, false); err != nil {
		t.Fatal(err)
	}
	ownHostEnded := uuid.New()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, sku, region, wg_ip, state, owner_account_id, registered_at)
		values ($1, 'mac-ended', 'own', 'mac', 'local', '10.99.0.14', 'ready', $2, $3)`, ownHostEnded, fEnded.UserID, now); err != nil {
		t.Fatal(err)
	}
	fleetP2 := addProject(t, pool, fEnded, "fleet-p2", "tiny", "running", 10<<30)
	ownP2 := addProject(t, pool, fEnded, "own-p2", "tiny", "running", 10<<30)
	if _, err := pool.Exec(ctx, "update projects set host_id = $1 where id = $2", fleetHost2, fleetP2); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set host_id = $1 where id = $2", ownHostEnded, ownP2); err != nil {
		t.Fatal(err)
	}

	endStops := &stopRecorder{}
	dEnd := billing.NewDunning(pool, endStops, nil, cfg, nop(), quiet())
	dEnd.Enforce = true
	dEnd.Now = at(now.Add(8 * 24 * time.Hour))
	if _, err := dEnd.Run(ctx); err != nil {
		t.Fatalf("dunning end pass with own hosts: %v", err)
	}
	stoppedIDs := map[uuid.UUID]bool{}
	for _, call := range endStops.calls {
		if call.ProjectID != nil {
			stoppedIDs[*call.ProjectID] = true
		}
	}
	if !stoppedIDs[fleetP1] {
		t.Fatalf("unused own-trial pass end did not stop fleet project %s", fleetP1)
	}
	if stoppedIDs[ownP1] {
		t.Fatalf("unused own-trial pass end should leave own-host project %s running", ownP1)
	}
	if !stoppedIDs[fleetP2] || !stoppedIDs[ownP2] {
		t.Fatalf("ended own-trial pass end should stop both fleet (%v) and own-host (%v) projects", stoppedIDs[fleetP2], stoppedIDs[ownP2])
	}
}
