package billing_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db/testdb"
)

// The overage line: egress over the allowance within three hours of the
// period's end is one egress_overage event, to the GB; a retry sends
// none; a period under the allowance sends none but is marked; a failure
// leaves the row unsent and the next run sends it under the same external
// id, brought up to the period's egress so far.
func TestOverageChargeOnce(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	p := billing.NewPolar(cfg, quiet())
	stop := &stopRecorder{}
	o := billing.NewOverage(pool, p, cfg, stop, nop(), quiet())
	ctx := context.Background()

	// Solo, 1050 GB this period (50 over), the period ends in two hours.
	a := seedAccount(t, pool, "solo", "active", "large", "stopped")
	for h := 0; h < 30; h++ {
		usageHour(t, pool, a.ProjectID, a.Period.Start.Add(time.Duration(h)*time.Hour), "large", 3600, 35<<30, a.Period)
	}
	o.Now = at(a.Period.End.Add(-2 * time.Hour))
	charges, stopped, err := o.Run(ctx)
	if err != nil || len(stopped) != 0 {
		t.Fatalf("run: %v %v", err, stopped)
	}
	ref := billing.OverageExternalID(a.SubID, a.Period.Start)
	if len(charges) != 1 || !charges[0].Sent || charges[0].Cents != 100 || charges[0].EgressGB != 50 || charges[0].Ref != ref {
		t.Fatalf("charges: %+v", charges)
	}
	ev := f.Events()[ref]
	md, _ := ev["metadata"].(map[string]any)
	if ev["name"] != billing.OverageEvent || ev["external_customer_id"] != a.UserID.String() || md["gb"] != float64(50) {
		t.Fatalf("event: %v", ev)
	}
	var n int
	if err := pool.QueryRow(ctx, "select count(*) from overage_charges where subscription_id = $1 and cents = 100 and sent_ref = $2", a.SubID, ref).Scan(&n); err != nil || n != 1 {
		t.Fatalf("overage_charges rows: %d %v", n, err)
	}
	sub, _ := billing.GetSubscription(ctx, pool, a.SubID)
	if sub.OverageChargedFor == nil || !sub.OverageChargedFor.Equal(a.Period.Start) {
		t.Fatalf("overage_charged_for: %v", sub.OverageChargedFor)
	}
	// A retry sends nothing.
	charges, _, err = o.Run(ctx)
	if err != nil || len(charges) != 0 || f.Count("POST /events/ingest") != 1 {
		t.Fatalf("retry: %+v %v (%d sends)", charges, err, f.Count("POST /events/ingest"))
	}
	// Even the direct call (overage-now, account deletion) finds the line
	// and does not send it again.
	c, err := o.ChargePeriod(ctx, sub)
	if err != nil || c.Sent || c.Ref != ref || f.Count("POST /events/ingest") != 1 {
		t.Fatalf("ChargePeriod on a charged period: %+v %v", c, err)
	}

	// Under the allowance: marked, nothing sent, no row.
	b := seedAccount(t, pool, "plus", "active", "large", "stopped")
	usageHour(t, pool, b.ProjectID, b.Period.Start, "large", 3600, 100<<30, b.Period)
	charges, _, err = o.Run(ctx)
	if err != nil || len(charges) != 1 || charges[0].Cents != 0 || charges[0].Sent {
		t.Fatalf("under allowance: %+v %v", charges, err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from overage_charges where subscription_id = $1", b.SubID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a zero line was recorded: %d", n)
	}
	sub, _ = billing.GetSubscription(ctx, pool, b.SubID)
	if sub.OverageChargedFor == nil {
		t.Fatal("period not marked")
	}

	// Not yet within the window: nothing.
	c2 := seedAccount(t, pool, "solo", "active", "large", "stopped")
	usageHour(t, pool, c2.ProjectID, c2.Period.Start, "large", 3600, 1150<<30, c2.Period)
	o.Now = at(c2.Period.End.Add(-5 * time.Hour))
	if charges, _, err = o.Run(ctx); err != nil || len(charges) != 0 {
		t.Fatalf("outside the window: %+v %v", charges, err)
	}

	// Polar refuses: the row stays unsent, the period is not marked, and
	// the next run sends it, with the egress that came since.
	o.Now = at(c2.Period.End.Add(-2 * time.Hour))
	f.Fail["POST /events/ingest"] = 3
	f.FailCode = 500
	p.Sleep = func(time.Duration) {}
	charges, _, err = o.Run(ctx)
	if err != nil || len(charges) != 0 {
		t.Fatalf("a failed send is logged, not returned: %+v %v", charges, err)
	}
	var sent *string
	if err := pool.QueryRow(ctx, "select sent_ref from overage_charges where subscription_id = $1", c2.SubID).Scan(&sent); err != nil || sent != nil {
		t.Fatalf("row after failure: %v %v", sent, err)
	}
	sub, _ = billing.GetSubscription(ctx, pool, c2.SubID)
	if sub.OverageChargedFor != nil {
		t.Fatal("a failed period was marked charged")
	}
	usageHour(t, pool, c2.ProjectID, c2.Period.Start.Add(time.Hour), "large", 3600, 10<<30, c2.Period)
	charges, _, err = o.Run(ctx)
	ref2 := billing.OverageExternalID(c2.SubID, c2.Period.Start)
	if err != nil || len(charges) != 1 || !charges[0].Sent || charges[0].EgressGB != 160 || charges[0].Cents != 320 || charges[0].Ref != ref2 {
		t.Fatalf("the resend: %+v %v", charges, err)
	}
	if md := f.Events()[ref2]["metadata"].(map[string]any); md["gb"] != float64(160) {
		t.Fatalf("resent event: %v", md)
	}
	sub, _ = billing.GetSubscription(ctx, pool, c2.SubID)
	if sub.OverageChargedFor == nil {
		t.Fatal("the period is marked once Polar has the line")
	}

	// Every send failed until the renewal: the line of the old period is
	// sent as recorded once Polar answers, under its own external id.
	e := seedAccount(t, pool, "solo", "active", "large", "stopped")
	usageHour(t, pool, e.ProjectID, e.Period.Start, "large", 3600, 1020<<30, e.Period)
	o.Now = at(e.Period.End.Add(-time.Hour))
	f.Fail["POST /events/ingest"] = 3
	if charges, _, err = o.Run(ctx); err != nil || len(charges) != 0 {
		t.Fatalf("failed send: %+v %v", charges, err)
	}
	next := e.Period.End.AddDate(0, 1, 0)
	if _, err := pool.Exec(ctx, "update subscriptions set period_start = $2, period_end = $3 where id = $1", e.SubID, e.Period.End, next); err != nil {
		t.Fatal(err)
	}
	o.Now = at(e.Period.End.Add(time.Hour))
	charges, _, err = o.Run(ctx)
	ref3 := billing.OverageExternalID(e.SubID, e.Period.Start)
	if err != nil || len(charges) != 1 || !charges[0].Sent || charges[0].Ref != ref3 || charges[0].Cents != 40 {
		t.Fatalf("late resend: %+v %v", charges, err)
	}
	if md := f.Events()[ref3]["metadata"].(map[string]any); md["gb"] != float64(20) {
		t.Fatalf("late event: %v", md)
	}
	if charges, _, _ = o.Run(ctx); len(charges) != 0 {
		t.Fatalf("resent twice: %+v", charges)
	}
}

// The hard stop: four times the allowance stops the running machines once
// per period with an egress_stopped email; the gate then refuses.
func TestEgressHardStop(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	stop := &stopRecorder{}
	o := billing.NewOverage(pool, nil, cfg, stop, nop(), quiet())
	ctx := context.Background()
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	other := addProject(t, pool, a, "sleeping", "small", "stopped", 20<<30)
	o.Now = at(a.Period.Start.Add(10 * 24 * time.Hour))

	usageHour(t, pool, a.ProjectID, a.Period.Start.Add(time.Hour), "large", 3600, 3999<<30, a.Period)
	_, stopped, err := o.Run(ctx)
	if err != nil || len(stopped) != 0 || len(stop.calls) != 0 {
		t.Fatalf("under the ceiling: %v %v", stopped, err)
	}
	usageHour(t, pool, a.ProjectID, a.Period.Start.Add(2*time.Hour), "large", 3600, 1<<30, a.Period)
	_, stopped, err = o.Run(ctx)
	if err != nil || len(stopped) != 1 || stopped[0] != a.UserID {
		t.Fatalf("at the ceiling: %v %v", stopped, err)
	}
	if len(stop.calls) != 1 || *stop.calls[0].ProjectID != a.ProjectID || stop.calls[0].Params["reason"] != "billing" || stop.calls[0].Params["snapshot"] != true || stop.kicks != 1 {
		t.Fatalf("stop calls: %+v", stop.calls)
	}
	if k := eventKinds(t, pool, a); len(k) != 1 || k[0] != "egress_stopped" {
		t.Fatalf("events %v", k)
	}
	if p := accountEmail(t, pool, a, "egress_stopped", "Solo", "4000 GB", "1000 GB", "1 November 2026 at 00:00 UTC"); p["plan"] != "solo" || p["limit_gb"] != float64(1000) || p["egress_gb"] != float64(4000) {
		t.Fatalf("payload %v", p)
	}
	if outboxEmails(t, pool, a) != 1 {
		t.Fatalf("%d emails queued, want 1", outboxEmails(t, pool, a))
	}
	// The email goes once a period. A second run while the machine is
	// still stopping sends no second email and no second stop.
	_, stopped, err = o.Run(ctx)
	if err != nil || len(stopped) != 0 || len(stop.calls) != 1 || len(eventKinds(t, pool, a)) != 1 {
		t.Fatalf("second run: %v %v %d", stopped, err, len(stop.calls))
	}
	// The gate refuses until period_end.
	g := billing.NewGate(pool, cfg, nop(), quiet())
	g.Now = o.Now
	r := refusal(t, g.Check(ctx, user(t, pool, a), billing.Request{Class: "small", Project: other}))
	if r.Reason != "egress_limit" {
		t.Fatalf("gate after the stop: %+v", r)
	}
	// BILLING_ENFORCE=false: the ceiling is logged, nothing stops.
	b := seedAccount(t, pool, "plus", "active", "large", "running")
	usageHour(t, pool, b.ProjectID, b.Period.Start.Add(time.Hour), "large", 3600, 8000<<30, b.Period)
	o.Enforce = false
	_, stopped, err = o.Run(ctx)
	if err != nil || len(stopped) != 0 || len(stop.calls) != 1 || len(eventKinds(t, pool, b)) != 0 {
		t.Fatalf("enforce off: %v %v", stopped, err)
	}
}

// Projects that come to hold more than the plan's disk get one
// disk_over_plan email a period, and nothing is stopped (DECISIONS I-585).
func TestDiskOverPlanEmail(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	stop := &stopRecorder{}
	o := billing.NewOverage(pool, nil, testConfig(f), stop, nop(), quiet())
	ctx := context.Background()
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	o.Now = at(a.Period.Start.Add(10 * 24 * time.Hour))
	held(t, pool, a.ProjectID, 100<<30)
	if told, err := o.DiskOverPlan(ctx); err != nil || len(told) != 0 {
		t.Fatalf("at the plan's disk: %v %v", told, err)
	}
	other := addProject(t, pool, a, "other", "large", "stopped", 40<<30)
	held(t, pool, other, 12<<30+400<<20)
	if _, _, err := o.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if k := eventKinds(t, pool, a); len(k) != 1 || k[0] != "disk_over_plan" {
		t.Fatalf("events %v", k)
	}
	if p := accountEmail(t, pool, a, "disk_over_plan", "112.4 GB", "Solo includes 100 GB of disk", "keep running and starting"); p["plan"] != "solo" || p["held_gb"] != 112.4 || p["limit_gb"] != float64(100) {
		t.Fatalf("payload %v", p)
	}
	if len(stop.calls) != 0 {
		t.Fatalf("a machine was stopped for the disk: %+v", stop.calls)
	}
	// Once a period.
	if told, err := o.DiskOverPlan(ctx); err != nil || len(told) != 0 || len(eventKinds(t, pool, a)) != 1 {
		t.Fatalf("second run: %v %v", told, err)
	}
}

// The hard stop is for repose's servers (DECISIONS I-1704): at four times
// a hosted plan's allowance it stops the machines there and leaves the
// ones on a host the account owns running, and the gate answers the same
// way, refusing a start on repose's servers and letting the own host's
// machines start. A machine on repose's servers that runs again after
// the stop (an op was open at the stop's tick, or it was still being
// made) is stopped at the next tick, since the gate would refuse its
// start; the email still goes once a period.
func TestEgressHardStopLeavesOwnHosts(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	stop := &stopRecorder{}
	o := billing.NewOverage(pool, nil, cfg, stop, nop(), quiet())
	g := billing.NewGate(pool, cfg, nop(), quiet())
	ctx := context.Background()
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	mac := ownHost(t, pool, a, "mac-mini")
	ownRunning := projectOn(t, pool, a, "own-running", "running", &mac)
	ownStopped := projectOn(t, pool, a, "own-stopped", "stopped", &mac)
	making := projectOn(t, pool, a, "making", "creating", nil)
	o.Now = at(a.Period.Start.Add(10 * 24 * time.Hour))
	g.Now = o.Now
	usageHour(t, pool, a.ProjectID, a.Period.Start.Add(time.Hour), "large", 3600, 4000<<30, a.Period)

	_, stopped, err := o.Run(ctx)
	if err != nil || len(stopped) != 1 || stopped[0] != a.UserID {
		t.Fatalf("at the ceiling: %v %v", stopped, err)
	}
	if len(stop.calls) != 1 || *stop.calls[0].ProjectID != a.ProjectID {
		for _, c := range stop.calls {
			if *c.ProjectID == ownRunning {
				t.Errorf("the machine on the account's own host was stopped for egress")
			}
		}
		t.Fatalf("stop calls: %d, want the one on repose's servers", len(stop.calls))
	}
	u := user(t, pool, a)
	if r := refusal(t, g.Check(ctx, u, billing.Request{Class: "large", Project: a.ProjectID})); r.Reason != billing.ReasonEgressLimit {
		t.Fatalf("start on repose's servers after the stop: %+v", r)
	}
	if err := g.Check(ctx, u, billing.Request{Class: "large", Project: ownStopped}); err != nil {
		t.Fatalf("start on the own host after the stop: %v", err)
	}

	// The stop finished; the machine being made came up running.
	if _, err := pool.Exec(ctx, "update ops set state = 'done' where project_id = $1", a.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set state = case when id = $1 then 'stopped' else 'running' end where id in ($1, $2)", a.ProjectID, making); err != nil {
		t.Fatal(err)
	}
	if _, stopped, err = o.Run(ctx); err != nil || len(stopped) != 0 {
		t.Fatalf("second run: %v %v", stopped, err)
	}
	if len(stop.calls) != 2 || *stop.calls[1].ProjectID != making {
		t.Fatalf("second run's stop calls: %d, want the machine that came up on repose's servers", len(stop.calls))
	}
	if k := eventKinds(t, pool, a); len(k) != 1 || k[0] != "egress_stopped" {
		t.Fatalf("events %v, want one egress_stopped", k)
	}

	// A billing-exempt account is never refused by the gate, so nothing
	// of it is stopped either.
	x := seedAccount(t, pool, "solo", "exempt", "large", "running")
	usageHour(t, pool, x.ProjectID, x.Period.Start.Add(time.Hour), "large", 3600, 4000<<30, x.Period)
	if err := g.Check(ctx, user(t, pool, x), billing.Request{Class: "large", Project: x.ProjectID}); err != nil {
		t.Fatalf("exempt start: %v", err)
	}
	if _, stopped, err = o.Run(ctx); err != nil || len(stopped) != 0 || len(stop.calls) != 2 {
		t.Fatalf("exempt account stopped: %v %v %d", stopped, err, len(stop.calls))
	}
}

type failingOverageSender struct {
	err error
}

func (f failingOverageSender) SendOverage(context.Context, uuid.UUID, string, int64, time.Time) error {
	return f.err
}

func TestOveragePolarErrorLogsNoBuyerEmail(t *testing.T) {
	pool := testdb.Open(t)
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	const buyerEmail = "overage-buyer@example.com"
	sender := failingOverageSender{err: &billing.PolarError{
		Status: 422,
		Type:   "validation_error",
		Detail: "customer " + buyerEmail + " rejected",
	}}
	o := billing.NewOverage(pool, sender, cfg, nil, nop(), log)
	ctx := context.Background()

	a := seedAccount(t, pool, "solo", "active", "large", "stopped")
	usageHour(t, pool, a.ProjectID, a.Period.Start, "large", 3600, 1050<<30, a.Period)
	o.Now = at(a.Period.End.Add(-time.Hour))
	if _, _, err := o.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Move into next period so resendUnsent also runs and logs the Polar error.
	next := a.Period.End.AddDate(0, 1, 0)
	if _, err := pool.Exec(ctx, "update subscriptions set period_start = $2, period_end = $3 where id = $1", a.SubID, a.Period.End, next); err != nil {
		t.Fatal(err)
	}
	o.Now = at(a.Period.End.Add(time.Hour))
	if _, _, err := o.Run(ctx); err != nil {
		t.Fatalf("Run resend: %v", err)
	}
	out := logs.String()
	if !strings.Contains(out, "overage charge failed") || !strings.Contains(out, "overage resend failed") {
		t.Fatalf("expected both charge and resend failures in logs: %s", out)
	}
	if strings.Contains(out, buyerEmail) {
		t.Fatalf("overage logs leaked buyer email from PolarError.Detail: %s", out)
	}
}
