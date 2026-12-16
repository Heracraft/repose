package billing

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// The egress overage (PRICING.md "Egress", DECISIONS I-289, I-604).
// Hourly, for every live subscription whose period ends within three
// hours and whose period has no line yet: GB over the allowance, recorded
// in overage_charges (the primary key makes a retry safe) and sent to
// Polar as one egress_overage event, which the plan product's metered
// price bills at two cents a GB on the renewal order. The event's
// external id is the subscription and period, so a resend after a failure
// is harmless and the next tick makes it. The same tick applies the hard
// stop: a user whose period egress passed four times the allowance has
// their machines on repose's servers stopped, and one egress_stopped
// email a period.

// ChargeWindow is how close to period_end the line is sent: Polar bills
// metered usage on the order it makes at the period's end, and an event
// it receives later lands on the next period's order.
const ChargeWindow = 3 * time.Hour

// Overage is the hourly job.
type Overage struct {
	pool   *db.Pool
	sender OverageSender
	cfg    Config
	stop   Stopper
	m      *metrics.M
	log    *slog.Logger
	// Enforce is BILLING_ENFORCE (§8): false sends the overage (money owed
	// is owed) but stops no machine.
	Enforce bool
	Now     func() time.Time
}

// NewOverage builds the job. A nil sender records lines but sends
// nothing, which is the disabled deploy.
func NewOverage(pool *db.Pool, sender OverageSender, cfg Config, stop Stopper, m *metrics.M, log *slog.Logger) *Overage {
	return &Overage{pool: pool, sender: sender, cfg: cfg, stop: stop, m: m, log: log.With("component", obs.ComponentAPI), Enforce: cfg.Enforce, Now: time.Now}
}

// Charge is one overage line the run sent or found already sent.
type Charge struct {
	SubscriptionID string
	UserID         uuid.UUID
	PeriodStart    time.Time
	EgressGB       int64
	Cents          int64
	// Ref is the external id Polar accepted the event under; "" while
	// it is not sent.
	Ref  string
	Sent bool
}

// Run does both halves and returns what it did.
func (o *Overage) Run(ctx context.Context) (charges []Charge, stopped []uuid.UUID, err error) {
	charges, err = o.chargeDue(ctx)
	if err != nil {
		return charges, nil, err
	}
	late, err := o.resendUnsent(ctx)
	charges = append(charges, late...)
	if err != nil {
		return charges, nil, err
	}
	stopped, err = o.hardStops(ctx)
	if err != nil {
		return charges, stopped, err
	}
	_, err = o.DiskOverPlan(ctx)
	return charges, stopped, err
}

// DiskOverPlan writes a disk_over_plan email for every user whose
// projects hold more than the plan's disk, once per period (DECISIONS
// I-585). Nothing is stopped: the gate refuses what would add bytes
// (create, restore, growing a disk) until they hold less. It
// returns the users it wrote to.
func (o *Overage) DiskOverPlan(ctx context.Context) ([]uuid.UUID, error) {
	now := o.Now().UTC()
	rows, err := o.pool.Query(ctx, "select "+subCols+" from subscriptions where status in ('trialing','active','past_due') order by created_at")
	if err != nil {
		return nil, err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Sub])
	if err != nil {
		return nil, err
	}
	var told []uuid.UUID
	for i := range subs {
		sub := &subs[i]
		period := sub.Period(now)
		plan := sub.PlanFor(period.Start)
		if plan.DiskGB == 0 {
			// The plan sells no disk of ours: the host's own disk is the
			// limit, so there is nothing to be over (DECISIONS I-1364).
			// Keyed on the disk the plan sells, not on its host count, so
			// a plan that sold both still gets the email.
			continue
		}
		held, _, err := HeldFleetDisk(ctx, o.pool, sub.UserID)
		if err != nil {
			return told, err
		}
		if held <= int64(plan.DiskGB)<<30 {
			continue
		}
		n, err := accountEventCount(ctx, o.pool, sub.UserID, KindDiskOverPlan, period.Start)
		if err != nil {
			return told, err
		}
		if n > 0 {
			continue
		}
		if _, err := events.InsertAccount(ctx, o.pool, sub.UserID, now, KindDiskOverPlan, DiskOverPlanPayload{Plan: plan.ID, HeldGB: gbTenths(held), LimitGB: plan.DiskGB}); err != nil {
			return told, err
		}
		o.log.Info("projects hold more than the plan's disk", "event", obs.EventBillingDiskOverPlan, "user_id", sub.UserID.String(), "plan", plan.ID)
		told = append(told, sub.UserID)
	}
	// Active hosted passes (I-2112): notify once per pass if disk exceeds plan.
	prows, err := o.pool.Query(ctx, `select `+userPassCols+` from user_passes up
		where up.closed_at is null and up.ends_at > $1
		  and exists (select 1 from users u where u.id = up.user_id and u.billing_status <> 'exempt' and u.deleted_at is null)
		  and not exists (select 1 from subscriptions s where s.user_id = up.user_id and s.status in ('trialing','active','past_due'))
		order by up.created_at`, now)
	if err != nil {
		return told, err
	}
	passes, err := pgx.CollectRows(prows, pgx.RowToStructByName[UserPass])
	if err != nil {
		return told, err
	}
	for i := range passes {
		up := &passes[i]
		plan := up.EffectivePlan()
		if plan.DiskGB == 0 {
			continue
		}
		held, _, err := HeldFleetDisk(ctx, o.pool, up.UserID)
		if err != nil {
			return told, err
		}
		if held <= int64(plan.DiskGB)<<30 {
			continue
		}
		n, err := accountEventCount(ctx, o.pool, up.UserID, KindDiskOverPlan, up.StartsAt.UTC())
		if err != nil {
			return told, err
		}
		if n > 0 {
			continue
		}
		if _, err := events.InsertAccount(ctx, o.pool, up.UserID, now, KindDiskOverPlan, DiskOverPlanPayload{Plan: plan.ID, HeldGB: gbTenths(held), LimitGB: plan.DiskGB}); err != nil {
			return told, err
		}
		o.log.Info("projects hold more than the pass's disk", "event", obs.EventBillingDiskOverPlan, "user_id", up.UserID.String(), "plan", plan.ID)
		told = append(told, up.UserID)
	}
	return told, nil
}

// chargeDue sends the line for every subscription whose current monthly usage
// window is about to end (or, on an annual subscription, whose previous
// monthly usage window closed while the job was down).
func (o *Overage) chargeDue(ctx context.Context) ([]Charge, error) {
	now := o.Now().UTC()
	rows, err := o.pool.Query(ctx, "select "+subCols+` from subscriptions where status in ('trialing','active','past_due')
		and period_end is not null and period_start is not null
		and (
			(billing_interval <> 'year' and period_end <= $1 and (overage_charged_for is null or overage_charged_for <> period_start))
			or billing_interval = 'year'
		)
		order by next_billed_at`, now.Add(ChargeWindow))
	if err != nil {
		return nil, fmt.Errorf("list subscriptions about to bill: %w", err)
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Sub])
	if err != nil {
		return nil, err
	}
	var out []Charge
	chargeOne := func(sub *Sub, period Period) bool {
		c, err := o.chargeWindow(ctx, sub, period)
		if err != nil {
			if o.m != nil {
				o.m.BillingOverageChargesTotal.WithLabelValues("error").Inc()
			}
			o.log.Error("overage charge failed", "event", obs.EventOverageCharged, "user_id", sub.UserID.String(), "result", "error", "err", err.Error())
			return false
		}
		if c != nil {
			out = append(out, *c)
		}
		return true
	}
	for i := range subs {
		sub := &subs[i]
		if sub.Interval() == IntervalYear {
			if prev, ok := sub.PrevUsagePeriod(now); ok && (sub.OverageChargedFor == nil || sub.OverageChargedFor.Before(prev.Start)) {
				if chargeOne(sub, prev) {
					prevStart := prev.Start
					sub.OverageChargedFor = &prevStart
				}
			}
			cur := sub.Period(now)
			if !cur.End.After(now.Add(ChargeWindow)) && (sub.OverageChargedFor == nil || sub.OverageChargedFor.Before(cur.Start)) {
				chargeOne(sub, cur)
			}
			continue
		}
		chargeOne(sub, sub.Period(now))
	}
	return out, nil
}

// ChargePeriod computes and, when over, sends the current period's line
// for one subscription, then marks the period charged. It is what the
// tick, `repose-admin billing overage-now` and account deletion call. A
// period whose line Polar already accepted is not sent twice: the
// recorded row is returned as found. A line recorded but not accepted
// (Polar failed) is brought up to the period's egress so far and sent.
func (o *Overage) ChargePeriod(ctx context.Context, sub *Sub) (*Charge, error) {
	if sub.PeriodStart == nil {
		return nil, nil
	}
	now := o.Now().UTC()
	var prevCharge *Charge
	if sub.Interval() == IntervalYear {
		if prev, ok := sub.PrevUsagePeriod(now); ok && (sub.OverageChargedFor == nil || sub.OverageChargedFor.Before(prev.Start)) {
			c, err := o.chargeWindow(ctx, sub, prev)
			if err != nil {
				return nil, err
			}
			prevCharge = c
			prevStart := prev.Start
			sub.OverageChargedFor = &prevStart
		}
	}
	curCharge, err := o.chargeWindow(ctx, sub, sub.Period(now))
	if err != nil {
		return nil, err
	}
	if curCharge != nil && curCharge.Cents > 0 {
		return curCharge, nil
	}
	if prevCharge != nil && prevCharge.Cents > 0 {
		return prevCharge, nil
	}
	return curCharge, nil
}

func (o *Overage) chargeWindow(ctx context.Context, sub *Sub, period Period) (*Charge, error) {
	plan := sub.PlanFor(period.Start)
	egress, err := PeriodEgress(ctx, o.pool, sub.UserID, period)
	if err != nil {
		return nil, err
	}
	overGB, cents := OverageCents(plan, egress)
	c := &Charge{SubscriptionID: sub.ID, UserID: sub.UserID, PeriodStart: period.Start, EgressGB: overGB, Cents: cents}
	if cents > 0 {
		var sentRef *string
		err := db.InTx(ctx, o.pool, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `insert into overage_charges (subscription_id, period_start, egress_gb, cents) values ($1, $2, $3, $4)
				on conflict (subscription_id, period_start) do update set egress_gb = excluded.egress_gb, cents = excluded.cents
				where overage_charges.sent_ref is null`, sub.ID, period.Start, overGB, cents); err != nil {
				return err
			}
			var gb, cc int64
			if err := tx.QueryRow(ctx, "select egress_gb::bigint, cents, sent_ref from overage_charges where subscription_id = $1 and period_start = $2", sub.ID, period.Start).Scan(&gb, &cc, &sentRef); err != nil {
				return err
			}
			c.EgressGB, c.Cents = gb, cc
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("record the overage line: %w", err)
		}
		switch {
		case sentRef != nil:
			c.Ref = *sentRef
		case o.sender != nil:
			ref := OverageExternalID(sub.ID, period.Start)
			if err := o.sender.SendOverage(ctx, sub.UserID, ref, c.EgressGB, period.Start); err != nil {
				// The row stays with no sent_ref and the period unmarked,
				// so the next tick sends it again under the same external
				// id (RUNBOOK "Overage charge failed").
				return nil, fmt.Errorf("send the overage to Polar: %w", err)
			}
			if _, err := o.pool.Exec(ctx, "update overage_charges set sent_ref = $3 where subscription_id = $1 and period_start = $2", sub.ID, period.Start, ref); err != nil {
				return nil, err
			}
			c.Sent, c.Ref = true, ref
			if o.m != nil {
				o.m.BillingOverageChargesTotal.WithLabelValues("ok").Inc()
			}
			o.log.Info("overage charged", "event", obs.EventOverageCharged, "user_id", sub.UserID.String(), "result", "ok", "cents", c.Cents, "gb", c.EgressGB)
		default:
			o.log.Warn("overage line recorded but Polar is not configured", "event", obs.EventOverageCharged, "user_id", sub.UserID.String(), "result", "disabled", "cents", c.Cents)
		}
	}
	if _, err := o.pool.Exec(ctx, "update subscriptions set overage_charged_for = greatest(coalesce(overage_charged_for, $2), $2) where id = $1", sub.ID, period.Start); err != nil {
		return nil, err
	}
	return c, nil
}

// resendUnsent sends every recorded line of an earlier usage window that Polar
// never accepted, as recorded and under its own external id: a period
// whose sends all failed until its renewal lands on the next renewal
// order rather than being lost (Polar bills an event by when it arrives).
func (o *Overage) resendUnsent(ctx context.Context) ([]Charge, error) {
	if o.sender == nil {
		return nil, nil
	}
	now := o.Now().UTC()
	rows, err := o.pool.Query(ctx, `select c.subscription_id, s.user_id, c.period_start, c.egress_gb::bigint, c.cents,
		s.status, s.billing_interval, s.period_start, s.period_end
		from overage_charges c join subscriptions s on s.id = c.subscription_id
		where c.sent_ref is null and s.provider = 'polar'
		order by c.period_start`)
	if err != nil {
		return nil, fmt.Errorf("list unsent overage lines: %w", err)
	}
	var pending []Charge
	for rows.Next() {
		var c Charge
		var status, interval string
		var ps, pe *time.Time
		if err := rows.Scan(&c.SubscriptionID, &c.UserID, &c.PeriodStart, &c.EgressGB, &c.Cents, &status, &interval, &ps, &pe); err != nil {
			rows.Close()
			return nil, err
		}
		if IsLive(status) && ps != nil {
			sub := &Sub{BillingInterval: interval, PeriodStart: ps, PeriodEnd: pe}
			if !c.PeriodStart.UTC().Before(sub.Period(now).Start) {
				// Still inside this usage window; chargeDue handles it.
				continue
			}
		}
		pending = append(pending, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Charge
	for _, c := range pending {
		ref := OverageExternalID(c.SubscriptionID, c.PeriodStart)
		if err := o.sender.SendOverage(ctx, c.UserID, ref, c.EgressGB, c.PeriodStart); err != nil {
			if o.m != nil {
				o.m.BillingOverageChargesTotal.WithLabelValues("error").Inc()
			}
			o.log.Error("overage resend failed", "event", obs.EventOverageCharged, "user_id", c.UserID.String(), "result", "error", "err", err.Error())
			continue
		}
		if _, err := o.pool.Exec(ctx, "update overage_charges set sent_ref = $3 where subscription_id = $1 and period_start = $2", c.SubscriptionID, c.PeriodStart, ref); err != nil {
			return out, err
		}
		if o.m != nil {
			o.m.BillingOverageChargesTotal.WithLabelValues("ok").Inc()
		}
		o.log.Info("overage charged late", "event", obs.EventOverageCharged, "user_id", c.UserID.String(), "result", "ok", "cents", c.Cents, "gb", c.EgressGB)
		c.Sent, c.Ref = true, ref
		out = append(out, c)
	}
	return out, nil
}

// hardStops stops the machines on repose's servers of every user whose
// period egress passed the plan's ceiling, and records the
// egress_stopped event once a period; it returns the users it recorded
// the event for. The gate refuses those machines' starts with
// egress_limit until period_end or an upgrade, and the stop asks what
// the gate asks (DECISIONS I-2082): a machine on a host the account owns
// is never stopped, since its traffic left the user's own network and
// the gate lets it start (I-1704); a billing-exempt account is never
// stopped, since the gate lets it start; and the stop runs on every tick
// while the account is over, so a machine on repose's servers that runs
// again (an op was open at the first stop, or it was still being made)
// does not run out the period that the gate would refuse it.
func (o *Overage) hardStops(ctx context.Context) ([]uuid.UUID, error) {
	now := o.Now().UTC()
	rows, err := o.pool.Query(ctx, "select "+subCols+" from subscriptions where status in ('trialing','active','past_due') order by created_at")
	if err != nil {
		return nil, err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Sub])
	if err != nil {
		return nil, err
	}
	var stopped []uuid.UUID
	for i := range subs {
		sub := &subs[i]
		period := sub.Period(now)
		plan := sub.PlanFor(period.Start)
		if !plan.EgressMetered() {
			// An own-hardware plan has no allowance and so no ceiling: the
			// bytes left the user's own network (DECISIONS I-1364).
			continue
		}
		egress, err := PeriodEgress(ctx, o.pool, sub.UserID, period)
		if err != nil {
			return stopped, err
		}
		if !plan.EgressStops(egress) {
			continue
		}
		u, err := store.GetUser(ctx, o.pool, sub.UserID)
		if err != nil {
			return stopped, err
		}
		if u.BillingStatus == "exempt" {
			continue
		}
		n, err := accountEventCount(ctx, o.pool, sub.UserID, KindEgressStopped, period.Start)
		if err != nil {
			return stopped, err
		}
		if !o.Enforce {
			if n == 0 {
				o.log.Warn("BILLING_ENFORCE=false: egress ceiling passed, machines not stopped", "event", obs.EventBillingStopped, "user_id", sub.UserID.String(), "reason", StopReasonEgress, "enforced", false)
			}
			continue
		}
		if o.stop != nil {
			if _, err := stopUserMachinesOn(ctx, o.pool, o.stop, o.m, o.log, sub.UserID, StopReasonEgress, true); err != nil {
				return stopped, err
			}
		}
		if n > 0 {
			continue
		}
		if _, err := events.InsertAccount(ctx, o.pool, sub.UserID, now, KindEgressStopped, egressStopped(plan, egress, period)); err != nil {
			return stopped, err
		}
		stopped = append(stopped, sub.UserID)
	}
	// Active hosted passes and cardless cloud trials hard-stop at 1x their
	// effective egress cap (I-2112, I-2362): no card exists for metered overage.
	passStopped, err := o.hardStopPasses(ctx, now, false)
	stopped = append(stopped, passStopped...)
	return stopped, err
}

// HardStopCloudTrials runs the fast egress hard-stop check for active cardless
// cloud trials using PeriodEgressLive (usage_hours + unrolled meter_samples) so
// a 200 Mbit/s egress flood stops within minutes of crossing 25 GB instead of
// waiting for the hourly rollup (DECISIONS I-2362).
func (o *Overage) HardStopCloudTrials(ctx context.Context) ([]uuid.UUID, error) {
	return o.hardStopPasses(ctx, o.Now().UTC(), true)
}

func (o *Overage) hardStopPasses(ctx context.Context, now time.Time, cloudTrialsOnly bool) ([]uuid.UUID, error) {
	kindCond := ""
	if cloudTrialsOnly {
		kindCond = " and up.kind = 'cloud_trial'"
	}
	prows, err := o.pool.Query(ctx, `select `+userPassCols+` from user_passes up
		where up.closed_at is null and up.ends_at > $1`+kindCond+`
		  and exists (select 1 from users u where u.id = up.user_id and u.billing_status <> 'exempt' and u.deleted_at is null)
		  and not exists (select 1 from subscriptions s where s.user_id = up.user_id and s.status in ('trialing','active','past_due'))
		order by up.created_at`, now)
	if err != nil {
		return nil, err
	}
	passes, err := pgx.CollectRows(prows, pgx.RowToStructByName[UserPass])
	if err != nil {
		return nil, err
	}
	var stopped []uuid.UUID
	for i := range passes {
		up := &passes[i]
		period := up.Period()
		plan := up.EffectivePlan()
		var egress int64
		if up.IsCloudTrial() {
			egress, err = PeriodEgressLive(ctx, o.pool, up.UserID, period)
		} else {
			egress, err = PeriodEgress(ctx, o.pool, up.UserID, period)
		}
		if err != nil {
			return stopped, err
		}
		if !PassEgressStops(plan, egress) {
			continue
		}
		u, err := store.GetUser(ctx, o.pool, up.UserID)
		if err != nil {
			return stopped, err
		}
		if u.BillingStatus == "exempt" {
			continue
		}
		n, err := accountEventCount(ctx, o.pool, up.UserID, KindEgressStopped, period.Start)
		if err != nil {
			return stopped, err
		}
		if !o.Enforce {
			if n == 0 {
				o.log.Warn("BILLING_ENFORCE=false: pass egress limit reached, machines not stopped", "event", obs.EventBillingStopped, "user_id", up.UserID.String(), "reason", StopReasonEgress, "enforced", false)
			}
			continue
		}
		if o.stop != nil {
			if _, err := stopUserMachinesOn(ctx, o.pool, o.stop, o.m, o.log, up.UserID, StopReasonEgress, true); err != nil {
				return stopped, err
			}
		}
		if n > 0 {
			continue
		}
		p := egressStopped(plan, egress, period)
		p.Pass = true
		p.Trial = up.IsCloudTrial()
		if _, err := events.InsertAccount(ctx, o.pool, up.UserID, now, KindEgressStopped, p); err != nil {
			return stopped, err
		}
		stopped = append(stopped, up.UserID)
	}
	return stopped, nil
}
