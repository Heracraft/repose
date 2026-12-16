package billing_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db/testdb"
)

// TestLegacyProductMappingAndStoredPrice verifies POLAR_PRODUCT_LEGACY parsing,
// validation, webhook resolution, stored price_cents persistence, and legacy
// price propagation across ChargeCents, SubJSON, billing show, and emails
// (DECISIONS I-2358).
func TestLegacyProductMappingAndStoredPrice(t *testing.T) {
	// ParseLegacyProducts & Validate edge cases.
	for _, bad := range []string{
		"prod_a",
		"=solo",
		"prod_a=",
		"prod_a=gold",
		"prod_a=solo:",
		"prod_a=solo:week",
		"prod_a=own:year",
		"prod_a=solo:month:extra",
	} {
		if _, err := billing.ParseLegacyProducts(bad); err == nil {
			t.Errorf("ParseLegacyProducts(%q): expected error, got nil", bad)
		}
	}
	parsed, err := billing.ParseLegacyProducts("prod_solo_49=solo, prod_plus_89_yr=plus:year, prod_pro_169=pro:month")
	if err != nil {
		t.Fatalf("ParseLegacyProducts valid: %v", err)
	}
	if parsed["prod_solo_49"] != "solo" ||
		parsed["prod_plus_89_yr"] != "plus:year" ||
		parsed["prod_pro_169"] != "pro:month" {
		t.Fatalf("parsed legacy map: %+v", parsed)
	}

	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	cfg.ProductLegacy = map[string]string{
		"prod_solo_49":    "solo",
		"prod_plus_89_yr": "plus:year",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid config with legacy products: %v", err)
	}
	// Collision with an active product ID is refused at startup.
	dupCfg := cfg
	dupCfg.ProductLegacy = map[string]string{"prod_solo_test": "solo"}
	if err := dupCfg.Validate(); err == nil {
		t.Fatal("Validate accepted a legacy product colliding with an active product")
	}
	// Partially configured annual products are refused at startup (I-2360).
	partialAnn := cfg
	partialAnn.ProductPlusAnnual = ""
	if err := partialAnn.Validate(); err == nil {
		t.Fatal("Validate accepted partially configured POLAR_PRODUCT_*_ANNUAL")
	}

	w := billing.NewWebhooks(pool, cfg, nop(), quiet())
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	w.Now = at(now)
	ctx := context.Background()

	// Legacy Solo subscriber at $49/mo arrives via webhook on retired product ID.
	a := seedAccount(t, pool, "", "none", "large", "running")
	ev := event("subscription.created", subData("sub_legacy_49", a, "prod_solo_49", "trialing", map[string]any{
		"amount":             4900,
		"recurring_interval": "month",
	}))
	if err := post(t, w, f, ev); err != nil {
		t.Fatalf("legacy webhook created: %v", err)
	}
	sub, err := billing.GetSubscription(ctx, pool, "sub_legacy_49")
	if err != nil {
		t.Fatal(err)
	}
	if sub.Plan != "solo" || sub.BillingInterval != "month" || sub.PriceCents == nil || *sub.PriceCents != 4900 {
		t.Fatalf("legacy sub row: %+v", sub)
	}
	if got := sub.ChargeCents(now); got != 4900 {
		t.Fatalf("legacy ChargeCents = %d, want 4900", got)
	}
	j := billing.SubJSON(sub).(map[string]any)
	if j["price_cents"] != int64(4900) || j["next_charge_cents"] != int64(4900) || j["billing_interval"] != "month" {
		t.Fatalf("legacy SubJSON: %v", j)
	}

	// billing show reports the stored legacy price (4900 cents).
	acct, err := billing.LoadAccount(ctx, pool, a.UserID, now)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := acct.WriteTo(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "sub_legacy_49 solo trialing (month, 4900 cents, 1 seat(s))") {
		t.Fatalf("billing show missing legacy price:\n%s", out.String())
	}

	// trial_ending email quotes $49 (4900 cents), NOT the $29 launch list price.
	d := billing.NewDunning(pool, &stopRecorder{}, nil, cfg, nop(), quiet())
	d.Now = at(time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)) // 2 days before 2026-10-08 trial end
	if _, err := d.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if p := accountEmail(t, pool, a, "trial_ending", "Solo", "$49"); p["amount_cents"] != float64(4900) {
		t.Fatalf("trial_ending email should quote legacy $49: %v", p)
	}

	// Webhook renewal omitting `amount` preserves stored 4900 cents on same plan+interval.
	if err := post(t, w, f, event("subscription.active", subData("sub_legacy_49", a, "prod_solo_49", "active", map[string]any{
		"trial_start": nil, "trial_end": nil,
	}))); err != nil {
		t.Fatalf("legacy renewal without amount: %v", err)
	}
	sub, _ = billing.GetSubscription(ctx, pool, "sub_legacy_49")
	if sub.PriceCents == nil || *sub.PriceCents != 4900 {
		t.Fatalf("renewal without amount lost price_cents: %+v", sub)
	}

	// payment_failed email also quotes the legacy $49 price even when Polar omits
	// amount on subscription.past_due (verifying in-memory row merge after upsert).
	if err := post(t, w, f, event("subscription.past_due", subData("sub_legacy_49", a, "prod_solo_49", "past_due", nil))); err != nil {
		t.Fatal(err)
	}
	if p := accountEmail(t, pool, a, "payment_failed", "Solo"); p["amount_cents"] != float64(4900) {
		t.Fatalf("payment_failed email should quote legacy $49: %v", p)
	}

	// Moving to a new plan without `amount` clears stale legacy price_cents so it
	// falls back to the new plan's list price ($55) instead of keeping $49.
	if err := post(t, w, f, event("subscription.updated", subData("sub_legacy_49", a, "prod_plus_test", "active", nil))); err != nil {
		t.Fatal(err)
	}
	sub, _ = billing.GetSubscription(ctx, pool, "sub_legacy_49")
	if sub.Plan != "plus" || sub.PriceCents != nil || sub.ChargeCents(now) != 5500 {
		t.Fatalf("plan switch without amount kept stale price: %+v (charge=%d)", sub, sub.ChargeCents(now))
	}

	// Legacy annual product mapping resolves plan=plus, interval=year even if Polar omits recurring_interval.
	b := seedAccount(t, pool, "", "none", "", "")
	if err := post(t, w, f, event("subscription.created", subData("sub_legacy_yr", b, "prod_plus_89_yr", "active", map[string]any{
		"amount":               85440,
		"current_period_start": "2026-10-01T00:00:00Z",
		"current_period_end":   "2027-10-01T00:00:00Z",
	}))); err != nil {
		t.Fatalf("legacy annual webhook: %v", err)
	}
	subB, _ := billing.GetSubscription(ctx, pool, "sub_legacy_yr")
	if subB.Plan != "plus" || subB.BillingInterval != "year" || subB.PriceCents == nil || *subB.PriceCents != 85440 {
		t.Fatalf("legacy annual sub: %+v", subB)
	}
}

// TestAnnualCheckoutAnd2DPlanSwitching exercises annual checkouts, unconfigured
// annual safety, and the full 2D (plan x interval) transition matrix (DECISIONS I-2360).
func TestAnnualCheckoutAnd2DPlanSwitching(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	ctx := context.Background()

	// Unconfigured annual product IDs: Overview exposes annual_price_cents=0
	// and annual checkout returns ErrIntervalNotForSale.
	noAnnCfg := testConfig(f)
	noAnnCfg.ProductSoloAnnual = ""
	noAnnCfg.ProductPlusAnnual = ""
	noAnnCfg.ProductProAnnual = ""
	noAnnCfg.ProductOwn = "prod_own_test"
	if err := noAnnCfg.Validate(); err != nil {
		t.Fatalf("monthly-only config should validate: %v", err)
	}
	noAnnSvc := billing.NewService(pool, billing.NewPolar(noAnnCfg, quiet()), noAnnCfg, &billing.SubscriptionSeats{Pool: pool, Total: 30}, nil, quiet())
	u0 := seedAccount(t, pool, "", "none", "", "")
	ov0, err := noAnnSvc.Overview(ctx, user(t, pool, u0))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ov0["plans"].([]map[string]any) {
		if p["annual_price_cents"] != int64(0) {
			t.Fatalf("unconfigured annual should expose 0: %v", p)
		}
	}
	if _, err := noAnnSvc.CheckoutInterval(ctx, user(t, pool, u0), "solo", billing.IntervalYear, ""); !errors.Is(err, billing.ErrIntervalNotForSale) {
		t.Fatalf("unconfigured annual checkout: %v, want ErrIntervalNotForSale", err)
	}
	if _, err := noAnnSvc.CheckoutInterval(ctx, user(t, pool, u0), "solo", "week", ""); !errors.Is(err, billing.ErrInvalidInterval) {
		t.Fatalf("invalid interval checkout: %v, want ErrInvalidInterval", err)
	}
	if _, err := noAnnSvc.CheckoutInterval(ctx, user(t, pool, u0), "own", billing.IntervalYear, ""); !errors.Is(err, billing.ErrIntervalNotForSale) {
		t.Fatalf("own annual checkout: %v, want ErrIntervalNotForSale", err)
	}

	// Full annual-enabled service.
	s, _ := newService(t, pool, f, nil)

	// Fresh annual checkout selects prod_plus_annual_test.
	uAnn := seedAccount(t, pool, "", "none", "", "")
	if _, err := s.CheckoutInterval(ctx, user(t, pool, uAnn), "plus", billing.IntervalYear, ""); err != nil {
		t.Fatalf("annual checkout: %v", err)
	}
	chkBody := f.Bodies["POST /checkouts/"][0]
	if chkBody["products"].([]any)[0] != "prod_plus_annual_test" {
		t.Fatalf("annual checkout product: %v", chkBody)
	}

	// 2D plan/interval switching on a live subscriber starting on Solo/month.
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	f.AddSubscription(a.SubID, "ctm_"+a.Handle, "prod_solo_test", "active")

	// Same plan + same interval -> ErrSamePlan.
	if _, err := s.ChangePlanInterval(ctx, user(t, pool, a), "solo", billing.IntervalMonth); !errors.Is(err, billing.ErrSamePlan) {
		t.Fatalf("same plan+interval: %v", err)
	}

	// 1) Solo/month -> Solo/year: immediate invoice, no plan_changed email (same tier).
	ch, err := s.ChangePlanInterval(ctx, user(t, pool, a), "solo", billing.IntervalYear)
	if err != nil || ch.Plan != "solo" || ch.BillingInterval != "year" || ch.ScheduledPlan != nil || ch.ScheduledInterval != nil {
		t.Fatalf("solo mo->yr: %+v %v", ch, err)
	}
	patches := f.Bodies["PATCH /subscriptions/"+a.SubID]
	if patches[len(patches)-1]["product_id"] != "prod_solo_annual_test" || patches[len(patches)-1]["proration_behavior"] != "invoice" {
		t.Fatalf("solo mo->yr patch: %v", patches[len(patches)-1])
	}
	sub, _ := billing.GetSubscription(ctx, pool, a.SubID)
	if sub.BillingInterval != "year" || sub.PriceCents == nil || *sub.PriceCents != 27600 {
		t.Fatalf("db after solo mo->yr: %+v", sub)
	}
	if kinds := eventKinds(t, pool, a); len(kinds) != 0 {
		t.Fatalf("same-tier interval switch should not emit plan_changed: %v", kinds)
	}

	// 2) Solo/year -> Solo/month: scheduled next_period, preserved by webhook, undoable!
	ch, err = s.ChangePlanInterval(ctx, user(t, pool, a), "solo", billing.IntervalMonth)
	if err != nil || ch.Plan != "solo" || ch.BillingInterval != "year" || ch.ScheduledPlan == nil || *ch.ScheduledPlan != "solo" || ch.ScheduledInterval == nil || *ch.ScheduledInterval != "month" {
		t.Fatalf("solo yr->mo: %+v %v", ch, err)
	}
	patches = f.Bodies["PATCH /subscriptions/"+a.SubID]
	if patches[len(patches)-1]["product_id"] != "prod_solo_test" || patches[len(patches)-1]["proration_behavior"] != "next_period" {
		t.Fatalf("solo yr->mo patch: %v", patches[len(patches)-1])
	}
	// Webhook with same-plan pending_update preserves scheduled_plan + scheduled_interval.
	w := newHooks(t, pool, f, nil, nil)
	if err := post(t, w, f, event("subscription.updated", subData(a.SubID, a, "prod_solo_annual_test", "active", map[string]any{
		"amount":               27600,
		"recurring_interval":   "year",
		"current_period_start": "2026-10-01T00:00:00Z",
		"current_period_end":   "2027-10-01T00:00:00Z",
		"pending_update":       f.Sub(a.SubID)["pending_update"],
	}))); err != nil {
		t.Fatal(err)
	}
	sub, _ = billing.GetSubscription(ctx, pool, a.SubID)
	if sub.ScheduledPlan == nil || *sub.ScheduledPlan != "solo" || sub.ScheduledInterval == nil || *sub.ScheduledInterval != "month" {
		t.Fatalf("webhook dropped same-plan interval schedule: %+v", sub)
	}
	// Undo back to Solo/year clears both scheduled_plan and scheduled_interval.
	ch, err = s.ChangePlanInterval(ctx, user(t, pool, a), "solo", billing.IntervalYear)
	if err != nil || ch.ScheduledPlan != nil || ch.ScheduledInterval != nil {
		t.Fatalf("undo solo yr->mo: %+v %v", ch, err)
	}
	sub, _ = billing.GetSubscription(ctx, pool, a.SubID)
	if sub.ScheduledPlan != nil || sub.ScheduledInterval != nil {
		t.Fatalf("db still has scheduled change after undo: %+v", sub)
	}

	// 3a) Solo/year -> Plus/month (tier upgrade + interval downgrade) is refused
	// so an annual commitment cannot be shortened via immediate proration credit.
	if _, err := s.ChangePlanInterval(ctx, user(t, pool, a), "plus", billing.IntervalMonth); !errors.Is(err, billing.ErrAnnualToMonthlyUpgrade) {
		t.Fatalf("solo yr -> plus mo: %v, want ErrAnnualToMonthlyUpgrade", err)
	}

	// 3b) Solo/year -> Plus/year: immediate upgrade + plan_changed email.
	ch, err = s.ChangePlanInterval(ctx, user(t, pool, a), "plus", billing.IntervalYear)
	if err != nil || ch.Plan != "plus" || ch.BillingInterval != "year" || ch.ScheduledPlan != nil {
		t.Fatalf("solo yr -> plus yr: %+v %v", ch, err)
	}
	sub, _ = billing.GetSubscription(ctx, pool, a.SubID)
	if sub.Plan != "plus" || sub.BillingInterval != "year" || sub.Seats != 2 || sub.PriceCents == nil || *sub.PriceCents != 52800 {
		t.Fatalf("db after solo yr -> plus yr: %+v", sub)
	}
	if kinds := eventKinds(t, pool, a); len(kinds) != 1 || kinds[0] != "plan_changed" {
		t.Fatalf("expected plan_changed email on tier upgrade: %v", kinds)
	}

	// 4) Plus/year -> Solo/month with 16 GB running: refused with OverPlanError.
	second := addProject(t, pool, a, "second-lg", "large", "running", 20<<30)
	_, err = s.ChangePlanInterval(ctx, user(t, pool, a), "solo", billing.IntervalMonth)
	var over *billing.OverPlanError
	if !errors.As(err, &over) || over.RunningGB != 16 {
		t.Fatalf("plus yr -> solo mo while running 16 GB: %v", err)
	}
	// Stop the second machine -> scheduled for annual renewal.
	if _, err := pool.Exec(ctx, "update projects set state = 'stopped' where id = $1", second); err != nil {
		t.Fatal(err)
	}
	ch, err = s.ChangePlanInterval(ctx, user(t, pool, a), "solo", billing.IntervalMonth)
	if err != nil || ch.Plan != "plus" || ch.BillingInterval != "year" || ch.ScheduledPlan == nil || *ch.ScheduledPlan != "solo" || ch.ScheduledInterval == nil || *ch.ScheduledInterval != "month" {
		t.Fatalf("plus yr -> solo mo after stop: %+v %v", ch, err)
	}
}

// TestAnnualMonthlyEgressWindowsOverageAndCloseAccount verifies that annual
// subscriptions still measure egress, hard-stops, rollups, overage charges,
// missed-window recovery, failed-send retries, and account-closure overage
// preservation on monthly sub-windows (DECISIONS I-2360).
func TestAnnualMonthlyEgressWindowsOverageAndCloseAccount(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	p := billing.NewPolar(cfg, quiet())
	p.Sleep = func(time.Duration) {}
	stop := &stopRecorder{}
	o := billing.NewOverage(pool, p, cfg, stop, nop(), quiet())
	g := billing.NewGate(pool, cfg, nop(), quiet())
	ctx := context.Background()

	// Seed an annual Solo subscriber: 2026-10-01 -> 2027-10-01.
	a := seedAccount(t, pool, "solo", "active", "large", "stopped")
	yrStart := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	yrEnd := time.Date(2027, 10, 1, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `update subscriptions set billing_interval = 'year', price_cents = 27600, period_start = $2, period_end = $3, next_billed_at = $3 where id = $1`, a.SubID, yrStart, yrEnd); err != nil {
		t.Fatal(err)
	}
	f.AddSubscription(a.SubID, "ctm_"+a.Handle, "prod_solo_annual_test", "active")

	sub, _ := billing.GetSubscription(ctx, pool, a.SubID)
	oct15 := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	nov15 := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	m1 := sub.Period(oct15)
	m2 := sub.Period(nov15)
	if !m1.Start.Equal(yrStart) || !m1.End.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("annual month 1 period: %+v", m1)
	}
	if !m2.Start.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) || !m2.End.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("annual month 2 period: %+v", m2)
	}
	if bp := sub.BillingPeriod(oct15); !bp.Start.Equal(yrStart) || !bp.End.Equal(yrEnd) {
		t.Fatalf("annual BillingPeriod: %+v", bp)
	}

	// Rollup stamps Month 1 bounds, NOT the full annual cycle.
	hourM1 := time.Date(2026, 10, 10, 5, 0, 0, 0, time.UTC)
	ensurePartitions(t, pool, hourM1, hourM1)
	sample(t, pool, a.ProjectID, hourM1, "running", "large", 40<<30, 1<<20)
	r := billing.NewRollup(pool, nop(), quiet())
	r.Now = at(hourM1.Add(2 * time.Hour))
	rows, err := r.Hour(ctx, hourM1)
	if err != nil {
		t.Fatal(err)
	}
	gotRow := rowFor(t, rows, a.ProjectID.String())
	if !gotRow.Period.Start.Equal(m1.Start) || !gotRow.Period.End.Equal(m1.End) {
		t.Fatalf("annual rollup stamped wrong period: %+v, want %+v", gotRow.Period, m1)
	}

	// Hard stop in Month 1 (4000 GB in Oct) blocks in Oct, resets in Nov!
	usageHour(t, pool, a.ProjectID, time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC), "large", 3600, 4000<<30, m1)
	g.Now = at(oct15)
	if ref := refusal(t, g.Check(ctx, user(t, pool, a), billing.Request{Class: "large", Project: a.ProjectID})); ref.Reason != billing.ReasonEgressLimit {
		t.Fatalf("annual month 1 hard stop: %+v", ref)
	}
	g.Now = at(nov15)
	if err := g.Check(ctx, user(t, pool, a), billing.Request{Class: "large", Project: a.ProjectID}); err != nil {
		t.Fatalf("annual month 2 should reset egress allowance: %v", err)
	}

	// Overage missed Month 1 end (e.g. job was down) -> recovers Month 1 in Month 2!
	o.Now = at(time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC))
	charges, _, err := o.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refM1 := billing.OverageExternalID(a.SubID, m1.Start)
	if len(charges) != 1 || !charges[0].Sent || charges[0].Ref != refM1 || charges[0].EgressGB != 3001 || charges[0].Cents != 6002 {
		t.Fatalf("missed annual month 1 recovery: %+v", charges)
	}
	// Running again in Month 2 does not re-send Month 1.
	if again, _, err := o.Run(ctx); err != nil || len(again) != 0 {
		t.Fatalf("month 1 re-sent: %+v %v", again, err)
	}

	// CloseAccount in Month 2 (0 GB in Month 2, but Month 1 has unbilled overage
	// in the same annual billing cycle) must cancel at period end, NOT revoke!
	svc := billing.NewService(pool, p, cfg, &billing.SubscriptionSeats{Pool: pool, Total: 30}, o, quiet())
	svc.Now = at(nov15)
	o.Now = svc.Now
	if err := svc.CloseAccount(ctx, a.UserID); err != nil {
		t.Fatalf("CloseAccount annual with prior-month overage: %v", err)
	}
	if f.Count("PATCH /subscriptions/"+a.SubID) != 1 || f.Count("DELETE /subscriptions/"+a.SubID) != 0 {
		t.Fatalf("annual CloseAccount with cycle overage should cancel_at_period_end, not revoke: %v", f.Requests)
	}

	// Failed send in Month 1 on another annual account is retried by resendUnsent in Month 2.
	b := seedAccount(t, pool, "solo", "active", "large", "stopped")
	if _, err := pool.Exec(ctx, `update subscriptions set billing_interval = 'year', price_cents = 27600, period_start = $2, period_end = $3, next_billed_at = $3 where id = $1`, b.SubID, yrStart, yrEnd); err != nil {
		t.Fatal(err)
	}
	usageHour(t, pool, b.ProjectID, time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC), "large", 3600, 1050<<30, m1)
	o.Now = at(m1.End.Add(-time.Hour))
	f.Fail["POST /events/ingest"] = 3
	f.FailCode = 500
	if charges, _, err := o.Run(ctx); err != nil || len(charges) != 0 {
		t.Fatalf("expected failed send in month 1: %+v %v", charges, err)
	}
	// Advance into Month 2 after Polar recovers -> resendUnsent delivers Month 1's row.
	o.Now = at(time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC))
	charges, _, err = o.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refB := billing.OverageExternalID(b.SubID, m1.Start)
	if len(charges) != 1 || !charges[0].Sent || charges[0].Ref != refB || charges[0].EgressGB != 50 || charges[0].Cents != 100 {
		t.Fatalf("annual month 1 retry in month 2: %+v", charges)
	}
	// CloseAccount early in Month 2 BEFORE Overage.Run has recorded Month 1's row
	// still charges Month 1 and cancels at period_end instead of revoking!
	c := seedAccount(t, pool, "solo", "active", "large", "stopped")
	if _, err := pool.Exec(ctx, `update subscriptions set billing_interval = 'year', price_cents = 27600, period_start = $2, period_end = $3, next_billed_at = $3 where id = $1`, c.SubID, yrStart, yrEnd); err != nil {
		t.Fatal(err)
	}
	f.AddSubscription(c.SubID, "ctm_"+c.Handle, "prod_solo_annual_test", "active")
	usageHour(t, pool, c.ProjectID, time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC), "large", 3600, 1200<<30, m1)
	o.Now = at(time.Date(2026, 11, 1, 0, 15, 0, 0, time.UTC))
	svc.Now = o.Now
	if err := svc.CloseAccount(ctx, c.UserID); err != nil {
		t.Fatalf("CloseAccount annual with unrecorded Month 1 overage: %v", err)
	}
	if f.Count("PATCH /subscriptions/"+c.SubID) != 1 || f.Count("DELETE /subscriptions/"+c.SubID) != 0 {
		t.Fatalf("CloseAccount forfeited unrecorded Month 1 overage: %v", f.Requests)
	}

	// SyncSubscriptionPrices backfills NULL price_cents from Polar for pre-0088 live rows.
	legacyNull := seedAccount(t, pool, "solo", "active", "", "")
	f.AddSubscription(legacyNull.SubID, "ctm_"+legacyNull.Handle, "prod_solo_test", "active")
	f.Sub(legacyNull.SubID)["amount"] = 4900
	updated, skipped, err := billing.SyncSubscriptionPrices(ctx, pool, p)
	if err != nil || updated != 1 || skipped != 0 {
		t.Fatalf("SyncSubscriptionPrices: updated=%d skipped=%d err=%v", updated, skipped, err)
	}
	syncedSub, _ := billing.GetSubscription(ctx, pool, legacyNull.SubID)
	if syncedSub.PriceCents == nil || *syncedSub.PriceCents != 4900 {
		t.Fatalf("synced price_cents: %+v", syncedSub)
	}
}

// TestBootstrapDetectsRetiredProductsAsLegacy verifies that polar-bootstrap
// creates new monthly & annual products, detects both unarchived and archived
// retired repose products (including annual ones with empty recurring_interval),
// and emits POLAR_PRODUCT_LEGACY + POLAR_PRODUCT_*_ANNUAL in EnvBlock.
func TestBootstrapDetectsRetiredProductsAsLegacy(t *testing.T) {
	f := newFakePolar()
	defer f.Close()
	// Pre-seed retired repose products: archived $49 Solo, unarchived $89 Plus,
	// and archived annual Plus with empty recurring_interval.
	f.products["prod_old_solo_49"] = map[string]any{
		"id": "prod_old_solo_49", "name": "repose Solo", "is_archived": true,
		"recurring_interval": "month",
		"metadata":           map[string]any{"repose": "plan-solo-4900"},
		"prices":             []any{},
	}
	f.products["prod_old_plus_89"] = map[string]any{
		"id": "prod_old_plus_89", "name": "repose Plus", "is_archived": false,
		"recurring_interval": "month",
		"metadata":           map[string]any{"repose": "plan-plus-8900"},
		"prices":             []any{},
	}
	f.products["prod_old_plus_yr"] = map[string]any{
		"id": "prod_old_plus_yr", "name": "repose Plus Annual", "is_archived": true,
		"recurring_interval": "",
		"metadata":           map[string]any{"repose": "plan-plus-annual-85440"},
		"prices":             []any{},
	}

	p := billing.NewPolar(billing.Config{AccessToken: "polar_oat_boot", Env: billing.EnvSandbox, BaseURL: f.URL()}, quiet())
	r, err := billing.Bootstrap(context.Background(), p, billing.BootstrapOptions{WebhookURL: "https://api.example/v1/billing/webhook"})
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if r.LegacyProducts["prod_old_solo_49"] != "solo" || r.LegacyProducts["prod_old_plus_89"] != "plus" || r.LegacyProducts["prod_old_plus_yr"] != "plus:year" {
		t.Fatalf("legacy products not detected: %+v", r.LegacyProducts)
	}
	env := r.EnvBlock()
	for _, want := range []string{
		"POLAR_PRODUCT_SOLO=" + r.ProductSolo,
		"POLAR_PRODUCT_SOLO_ANNUAL=" + r.ProductSoloAnnual,
		"POLAR_PRODUCT_PLUS_ANNUAL=" + r.ProductPlusAnnual,
		"POLAR_PRODUCT_PRO_ANNUAL=" + r.ProductProAnnual,
		"POLAR_PRODUCT_LEGACY=prod_old_plus_89=plus,prod_old_plus_yr=plus:year,prod_old_solo_49=solo",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("EnvBlock missing %q:\n%s", want, env)
		}
	}
}
