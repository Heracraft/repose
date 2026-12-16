package billing_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
)

func seedGitHubUser(t *testing.T, ctx context.Context, pool *db.Pool, handle string, ghID *int64, createdAt *time.Time, repos, activity *int) *store.User {
	t.Helper()
	uid := store.NewID()
	email := handle + "@example.com"
	now := time.Now().UTC()
	if _, err := pool.Exec(ctx, `insert into users (id, handle, email, github_login, github_user_id, github_created_at, github_public_repos, github_public_activity, github_checked_at, billing_status, project_limit)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'none', 100)`,
		uid, handle, email, handle, ghID, createdAt, repos, activity, now); err != nil {
		t.Fatalf("seed user %s: %v", handle, err)
	}
	u, err := store.GetUser(ctx, pool, uid)
	if err != nil {
		t.Fatalf("get user %s: %v", handle, err)
	}
	return u
}

func int64Ptr(v int64) *int64 { return &v }
func intPtr(v int) *int       { return &v }

type ctStopper struct {
	mu      sync.Mutex
	stopped []uuid.UUID
}

func (r *ctStopper) Enqueue(_ context.Context, _ store.Querier, n ops.NewOp, _ bool) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n.ProjectID != nil {
		r.stopped = append(r.stopped, *n.ProjectID)
	}
	return store.NewID(), nil
}

func (r *ctStopper) Kick() {}

func TestCloudTrialEligibilityAndAntiDoubleDip(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	oldGH := now.AddDate(0, 0, -120)
	newGH := now.AddDate(0, 0, -30)
	cfg := billing.Config{Enforce: true}
	seats := &waitlist.Service{Pool: pool, Total: 10, Now: func() time.Time { return now }}

	// 1. Eligible developer: >= 90d GitHub age and >= 1 public repo.
	alice := seedGitHubUser(t, ctx, pool, "alice", int64Ptr(1001), &oldGH, intPtr(3), intPtr(3))
	st, err := billing.EvaluateCloudTrial(ctx, pool, alice, cfg, seats, now)
	if err != nil {
		t.Fatalf("evaluate alice: %v", err)
	}
	if !st.Eligible || st.Reason != billing.CloudTrialReasonEligible || st.Days != 7 || st.DiskGB != 50 || st.EgressGB != 25 || st.MemoryGB != 8 {
		t.Fatalf("alice status = %+v, want eligible 7d 8GB/50GB/25GB", st)
	}

	// 2. Fresh GitHub account (< 90 days) -> ineligible (github_too_new).
	fresh := seedGitHubUser(t, ctx, pool, "fresh", int64Ptr(1002), &newGH, intPtr(5), intPtr(5))
	st, err = billing.EvaluateCloudTrial(ctx, pool, fresh, cfg, seats, now)
	if err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonGitHubTooNew {
		t.Fatalf("fresh status = %+v err=%v, want github_too_new", st, err)
	}

	// 3. Zero public activity -> ineligible (github_no_activity).
	empty := seedGitHubUser(t, ctx, pool, "empty", int64Ptr(1003), &oldGH, intPtr(0), intPtr(0))
	st, err = billing.EvaluateCloudTrial(ctx, pool, empty, cfg, seats, now)
	if err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonGitHubNoActivity {
		t.Fatalf("empty status = %+v err=%v, want github_no_activity", st, err)
	}

	// 4. Email-only account (no github_user_id) -> ineligible (no_github).
	emailOnly := seedGitHubUser(t, ctx, pool, "mailonly", nil, nil, nil, nil)
	st, err = billing.EvaluateCloudTrial(ctx, pool, emailOnly, cfg, seats, now)
	if err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonNoGitHub {
		t.Fatalf("emailOnly status = %+v err=%v, want no_github", st, err)
	}

	// 5. Missing created_at / unverified metadata -> fail closed (github_unverified).
	unverified := seedGitHubUser(t, ctx, pool, "unverified", int64Ptr(1004), nil, intPtr(2), intPtr(2))
	st, err = billing.EvaluateCloudTrial(ctx, pool, unverified, cfg, seats, now)
	if err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonGitHubUnverified {
		t.Fatalf("unverified status = %+v err=%v, want github_unverified", st, err)
	}

	// 6. Concurrent activation race: only 1 of 5 goroutines succeeds.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if up, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, alice, now); err == nil && up != nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent activations won = %d, want 1", wins.Load())
	}

	// 7. Handle rename + new account with same immutable github_user_id (1001)
	// MUST be blocked by cloud_trial_claims.
	aliceRenamed := seedGitHubUser(t, ctx, pool, "alice-renamed", int64Ptr(1001), &oldGH, intPtr(5), intPtr(5))
	st, err = billing.EvaluateCloudTrial(ctx, pool, aliceRenamed, cfg, seats, now)
	if err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonAlreadyUsed {
		t.Fatalf("aliceRenamed status = %+v err=%v, want already_used", st, err)
	}
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, aliceRenamed, now); !errors.Is(err, billing.ErrCloudTrialAlreadyUsed) {
		t.Fatalf("activate aliceRenamed err = %v, want ErrCloudTrialAlreadyUsed", err)
	}

	// 8. Even after deleting Alice's original user row, cloud_trial_claims persists.
	if _, err := pool.Exec(ctx, "delete from users where id = $1", alice.ID); err != nil {
		t.Fatalf("delete alice: %v", err)
	}
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, aliceRenamed, now); !errors.Is(err, billing.ErrCloudTrialAlreadyUsed) {
		t.Fatalf("activate after original account delete err = %v, want ErrCloudTrialAlreadyUsed", err)
	}

	// 9. Account with prior canceled subscription -> blocked (had_subscription).
	priorSub := seedGitHubUser(t, ctx, pool, "priorsub", int64Ptr(1005), &oldGH, intPtr(2), intPtr(2))
	if _, err := pool.Exec(ctx, `insert into subscriptions (id, user_id, customer_id, plan, status, seats, provider) values ('sub-old', $1, 'ctm-old', 'solo', 'canceled', 1, 'polar')`, priorSub.ID); err != nil {
		t.Fatalf("insert prior sub: %v", err)
	}
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, priorSub, now); !errors.Is(err, billing.ErrCloudTrialHadSubscription) {
		t.Fatalf("prior sub err = %v, want ErrCloudTrialHadSubscription", err)
	}

	// 10. Account with prior invite pass -> blocked (had_pass).
	priorPass := seedGitHubUser(t, ctx, pool, "priorpass", int64Ptr(1006), &oldGH, intPtr(2), intPtr(2))
	if _, err := billing.GrantPass(ctx, pool, priorPass.ID, "solo", 7, "op", "", now.AddDate(0, 0, -20), false); err != nil {
		t.Fatalf("grant prior pass: %v", err)
	}
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, priorPass, now); !errors.Is(err, billing.ErrCloudTrialHadPass) {
		t.Fatalf("prior pass err = %v, want ErrCloudTrialHadPass", err)
	}
}

func TestCloudTrialCapsFastEgressAndSeatBudget(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	oldGH := now.AddDate(0, 0, -200)
	log := quiet()
	cfg := billing.Config{Enforce: true}

	// 10-seat fleet with 20% trial budget -> max 2 unpaid trial seats.
	seats := &waitlist.Service{Pool: pool, Total: 10, TrialSeatPct: 20, Now: func() time.Time { return now }}
	u1 := seedGitHubUser(t, ctx, pool, "t1", int64Ptr(2001), &oldGH, intPtr(2), intPtr(2))
	u2 := seedGitHubUser(t, ctx, pool, "t2", int64Ptr(2002), &oldGH, intPtr(2), intPtr(2))
	u3 := seedGitHubUser(t, ctx, pool, "t3", int64Ptr(2003), &oldGH, intPtr(2), intPtr(2))

	// 1-seat empty fleet must reserve 0 unpaid trial seats (protecting the sole paying seat).
	tinySeats := &waitlist.Service{Pool: pool, Total: 1, TrialSeatPct: 20, Now: func() time.Time { return now }}
	if st, err := billing.EvaluateCloudTrial(ctx, pool, u1, cfg, tinySeats, now); err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonTrialSeatsFull || !st.CardAvailable {
		t.Fatalf("1-seat empty fleet trial status = %+v err=%v, want trial_seats_full with CardAvailable=true", st, err)
	}

	// Last free seat must be reserved for paying subscribers (even if TrialHeld < TrialTotal).
	nearFullSeats := &waitlist.Service{Pool: pool, Total: 2, TrialSeatPct: 50, Now: func() time.Time { return now }}
	if _, err := billing.GrantPass(ctx, pool, u3.ID, "solo", 7, "op", "", now, false); err != nil {
		t.Fatal(err)
	}
	if st, err := billing.EvaluateCloudTrial(ctx, pool, u1, cfg, nearFullSeats, now); err != nil || st.Eligible || st.Reason != billing.CloudTrialReasonTrialSeatsFull || !st.CardAvailable {
		t.Fatalf("last free seat status = %+v err=%v, want trial_seats_full with CardAvailable=true", st, err)
	}
	// Clear u3's temporary pass before continuing with the 10-seat fleet check.
	if _, err := pool.Exec(ctx, `delete from user_passes where user_id = $1`, u3.ID); err != nil {
		t.Fatal(err)
	}

	p1, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, u1, now)
	if err != nil {
		t.Fatalf("t1 activate: %v", err)
	}
	if !p1.IsCloudTrial() || p1.EffectivePlan().DiskGB != 50 || p1.EffectivePlan().EgressGB != 25 {
		t.Fatalf("p1 effective plan = %+v", p1.EffectivePlan())
	}
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, u2, now); err != nil {
		t.Fatalf("t2 activate: %v", err)
	}
	// 3rd trial hits 20% budget, yet paying checkout MUST still fit.
	_, st3, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, u3, now)
	if !errors.Is(err, billing.ErrCloudTrialSeatsFull) {
		t.Fatalf("t3 activate err = %v, want ErrCloudTrialSeatsFull", err)
	}
	if !st3.CardAvailable || st3.SeatsAvailable {
		t.Fatalf("t3 status = %+v, want CardAvailable=true SeatsAvailable=false", st3)
	}
	if ok, err := seats.Fits(ctx, u3.ID.String(), 1); err != nil || !ok {
		t.Fatalf("paying subscriber Fits = %v %v, want true (trials must never starve paying seats)", ok, err)
	}

	// Gate enforces 8 GB RAM, 50 GB disk, and 25 GB live egress.
	gate := billing.NewGate(pool, cfg, nil, log)
	gate.Now = func() time.Time { return now }

	// 8 GB large + 40 GB volume passes; 16 GB xl refused; 60 GB disk refused.
	if err := gate.Check(ctx, u1, billing.Request{Class: "large", Disk: true, AddHeldBytes: 1 << 30, VolumeBytes: 40 << 30}); err != nil {
		t.Fatalf("40GB large should pass: %v", err)
	}
	if err := gate.Check(ctx, u1, billing.Request{Class: "xl", Disk: true, AddHeldBytes: 1 << 30, VolumeBytes: 40 << 30}); err == nil {
		t.Fatalf("xl should be refused on 8GB Solo trial")
	}
	if err := gate.Check(ctx, u1, billing.Request{Class: "small", Disk: true, AddHeldBytes: 1 << 30, VolumeBytes: 60 << 30}); err == nil {
		t.Fatalf("60GB volume should be refused on 50GB trial disk cap")
	}

	// Live unrolled egress: seed a fleet host + project + 26 GB in meter_samples
	// (no usage_hours rows yet). Fast HardStopCloudTrials + Gate must stop it.
	hostID := store.NewID()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, state, mem_bytes, cores, vcpus, pool_bytes, pool_free_bytes) values ($1, 'fleet-1', 'ready', $2, 16, 32, $3, $3)`,
		hostID, int64(64)<<30, int64(500)<<30); err != nil {
		t.Fatalf("seed host: %v", err)
	}
	projID := store.NewID()
	if _, err := pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, started_at)
		values ($1, $2, 'app', 'app', 'large', 'running', $3, $4, $5)`,
		projID, u1.ID, int64(40)<<30, hostID, now); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into meter_samples (ts, project_id, host_id, class, state, net_tx, guestd_ok)
		values ($1, $2, $3, 'large', 'running', $4, true)`,
		now.Add(5*time.Minute), projID, hostID, int64(26)<<30); err != nil {
		t.Fatalf("seed meter sample: %v", err)
	}
	// Gate immediately refuses new start due to 25 GB live egress cap.
	var ref *billing.Refusal
	err = gate.Check(ctx, u1, billing.Request{Class: "small"})
	if !errors.As(err, &ref) || ref.Reason != billing.ReasonEgressLimit || !strings.Contains(ref.Message, "25 GB") {
		t.Fatalf("gate live egress refusal = %v, want egress_limit naming 25 GB", err)
	}
	// Fast HardStopCloudTrials stops running machine and emits egress_stopped with trial=true.
	stopper := &ctStopper{}
	ov := billing.NewOverage(pool, nil, cfg, stopper, nil, log)
	ov.Now = func() time.Time { return now.Add(6 * time.Minute) }
	stopped, err := ov.HardStopCloudTrials(ctx)
	if err != nil {
		t.Fatalf("HardStopCloudTrials: %v", err)
	}
	if len(stopped) != 1 || stopped[0] != u1.ID || len(stopper.stopped) != 1 || stopper.stopped[0] != projID {
		t.Fatalf("stopped users=%v projects=%v, want u1/projID", stopped, stopper.stopped)
	}
	var egressEvCount int
	if err := pool.QueryRow(ctx, `select count(*) from events where user_id = $1 and kind = 'egress_stopped' and summary like '%"trial":true%'`, u1.ID).Scan(&egressEvCount); err != nil || egressEvCount != 1 {
		t.Fatalf("egress_stopped trial events = %d err=%v, want 1", egressEvCount, err)
	}
}

func TestCloudTrialDay5Day6RemindersDay7ExpiryAndCarryover(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	day0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	oldGH := day0.AddDate(0, 0, -180)
	log := quiet()
	fp := newFakePolar()
	defer fp.Close()
	cfg := testConfig(fp)

	// Part A: Day 5 & Day 6 reminders + Day 7 expiry snapshot-stop.
	alice := seedGitHubUser(t, ctx, pool, "lifecycle-alice", int64Ptr(3001), &oldGH, intPtr(4), intPtr(4))
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, nil, cfg, alice, day0); err != nil {
		t.Fatalf("activate: %v", err)
	}
	hostID := store.NewID()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, state, mem_bytes, cores, vcpus, pool_bytes, pool_free_bytes) values ($1, 'fleet-lc', 'ready', $2, 16, 32, $3, $3)`,
		hostID, int64(64)<<30, int64(500)<<30); err != nil {
		t.Fatalf("seed host: %v", err)
	}
	projID := store.NewID()
	if _, err := pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, started_at)
		values ($1, $2, 'api', 'api', 'large', 'running', $3, $4, $5)`,
		projID, alice.ID, int64(40)<<30, hostID, day0); err != nil {
		t.Fatalf("seed project: %v", err)
	}

	stopper := &ctStopper{}
	dunning := billing.NewDunning(pool, stopper, events.New(pool, nil, log), cfg, nil, log)

	// Day 4 (72h remaining): 0 reminders for 7-day cloud trial.
	dunning.Now = func() time.Time { return day0.Add(4 * 24 * time.Hour) }
	res, err := dunning.Run(ctx)
	if err != nil {
		t.Fatalf("day 4 dunning: %v", err)
	}
	if len(res.Passes.Warned) != 0 {
		t.Fatalf("day 4 warned = %v, want 0", res.Passes.Warned)
	}

	// Day 5 (48h remaining): 1st reminder with trial: true.
	dunning.Now = func() time.Time { return day0.Add(5 * 24 * time.Hour) }
	res, err = dunning.Run(ctx)
	if err != nil {
		t.Fatalf("day 5 dunning: %v", err)
	}
	if len(res.Passes.Warned) != 1 {
		t.Fatalf("day 5 warned = %v, want 1", res.Passes.Warned)
	}
	if res2, err := dunning.Run(ctx); err != nil || len(res2.Passes.Warned) != 0 {
		t.Fatalf("day 5 repeat warned = %v err=%v, want 0", res2.Passes.Warned, err)
	}

	// Day 6 (24h remaining): 2nd reminder.
	dunning.Now = func() time.Time { return day0.Add(6 * 24 * time.Hour) }
	res, err = dunning.Run(ctx)
	if err != nil {
		t.Fatalf("day 6 dunning: %v", err)
	}
	if len(res.Passes.Warned) != 1 {
		t.Fatalf("day 6 warned = %v, want 1", res.Passes.Warned)
	}

	// Day 7 (expired): stops running machine with snapshot, emits pass_ended, closes pass.
	// Simulate the stop op finishing by updating project state to stopped after enqueue.
	dunning.Now = func() time.Time { return day0.Add(7 * 24 * time.Hour) }
	if _, err := pool.Exec(ctx, "update projects set state = 'stopped' where id = $1", projID); err != nil {
		t.Fatal(err)
	}
	res, err = dunning.Run(ctx)
	if err != nil {
		t.Fatalf("day 7 dunning: %v", err)
	}
	if len(res.Passes.Ended) != 1 {
		t.Fatalf("day 7 ended=%+v, want 1", res.Passes.Ended)
	}
	var endedCount int
	if err := pool.QueryRow(ctx, `select count(*) from events where user_id = $1 and kind = 'pass_ended' and summary like '%"trial":true%'`, alice.ID).Scan(&endedCount); err != nil || endedCount != 1 {
		t.Fatalf("pass_ended trial events = %d err=%v, want 1", endedCount, err)
	}
	gate := billing.NewGate(pool, cfg, nil, log)
	gate.Now = func() time.Time { return day0.Add(8 * 24 * time.Hour) }
	var ref *billing.Refusal
	err = gate.Check(ctx, alice, billing.Request{Class: "large", Project: projID})
	if !errors.As(err, &ref) || ref.Reason != billing.ReasonSubscriptionRequired || !strings.Contains(ref.Message, "Solo free trial ended") {
		t.Fatalf("post-expiry gate = %v, want subscription_required naming Solo free trial ended", err)
	}

	// Part B: Early checkout on Day 3 carries remaining 4 days onto Solo;
	// post-expiry checkout on Day 8 sets allow_trial = false (no double free week).
	seats := &waitlist.Service{Pool: pool, Total: 10, Now: func() time.Time { return day0.Add(3 * 24 * time.Hour) }}
	svc := billing.NewService(pool, billing.NewPolar(cfg, log), cfg, seats, nil, log)

	bob := seedGitHubUser(t, ctx, pool, "carryover-bob", int64Ptr(3002), &oldGH, intPtr(4), intPtr(4))
	if _, _, err := billing.ActivateCloudTrial(ctx, pool, seats, cfg, bob, day0); err != nil {
		t.Fatalf("activate bob: %v", err)
	}
	svc.Now = func() time.Time { return day0.Add(3 * 24 * time.Hour) }
	if _, err := svc.Checkout(ctx, bob, "solo", ""); err != nil {
		t.Fatalf("bob early solo checkout: %v", err)
	}
	bodies := fp.Bodies["POST /checkouts/"]
	co := bodies[len(bodies)-1]
	if co["trial_interval"] != "day" || co["trial_interval_count"] != float64(4) {
		t.Fatalf("early Solo carryover checkout = %+v, want trial_interval=day trial_interval_count=4", co)
	}

	// Post-expiry checkout for alice on Day 8: allow_trial must be false!
	svc.Now = func() time.Time { return day0.Add(8 * 24 * time.Hour) }
	if _, err := svc.Checkout(ctx, alice, "solo", ""); err != nil {
		t.Fatalf("alice post-expiry solo checkout: %v", err)
	}
	bodies = fp.Bodies["POST /checkouts/"]
	co2 := bodies[len(bodies)-1]
	if co2["allow_trial"] != false {
		t.Fatalf("post-expiry checkout = %+v, want allow_trial=false", co2)
	}
}
