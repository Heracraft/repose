package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// Sub is a subscriptions row: the record of a Polar subscription
// (db-schema.md). users.billing_status is a projection of Status.
type Sub struct {
	ID                string     `db:"id"`
	UserID            uuid.UUID  `db:"user_id"`
	CustomerID        string     `db:"customer_id"`
	Plan              string     `db:"plan"`
	Status            string     `db:"status"`
	Seats             int        `db:"seats"`
	// PriceCents is the subscription's recurring list price in cents as
	// reported by Polar (DECISIONS I-2358). Null on rows written before
	// migration 0088 until their next webhook populates it.
	PriceCents *int64 `db:"price_cents"`
	// BillingInterval is "month" or "year" (DECISIONS I-2360).
	BillingInterval   string     `db:"billing_interval"`
	PeriodStart       *time.Time `db:"period_start"`
	PeriodEnd         *time.Time `db:"period_end"`
	NextBilledAt      *time.Time `db:"next_billed_at"`
	TrialEnd          *time.Time `db:"trial_end"`
	CancelAt          *time.Time `db:"cancel_at"`
	ScheduledPlan     *string    `db:"scheduled_plan"`
	ScheduledInterval *string    `db:"scheduled_interval"`
	OverageChargedFor *time.Time `db:"overage_charged_for"`
	// Intro is whether the subscription carries the introductory discount
	// (DECISIONS I-497), and IntroUntil when it ends: the first charged
	// period plus IntroMonths (DECISIONS I-604); nil when unknown.
	Intro      bool       `db:"intro"`
	IntroUntil *time.Time `db:"intro_until"`
	// SourceModifiedAt is Polar's modified_at of the newest payload
	// applied; an older one delivered late is skipped.
	SourceModifiedAt *time.Time `db:"source_modified_at"`
	CreatedAt        time.Time  `db:"created_at"`
	UpdatedAt        time.Time  `db:"updated_at"`
}

const subCols = `id, user_id, customer_id, plan, status, seats, price_cents, billing_interval, period_start, period_end, next_billed_at, trial_end, cancel_at, scheduled_plan, scheduled_interval, overage_charged_for, intro, intro_until, source_modified_at, created_at, updated_at`

// Subscription statuses, Polar's words (unpaid is stored as canceled).
const (
	StatusTrialing = "trialing"
	StatusActive   = "active"
	StatusPastDue  = "past_due"
	StatusPaused   = "paused"
	StatusCanceled = "canceled"
)

// LiveStatuses are the statuses that hold a seat and buy compute
// (DECISIONS I-290).
var LiveStatuses = []string{StatusTrialing, StatusActive, StatusPastDue}

// IsLive reports whether a status buys compute.
func IsLive(status string) bool {
	return status == StatusTrialing || status == StatusActive || status == StatusPastDue
}

// Live is the subscription in the live set.
func (s *Sub) Live() bool { return s != nil && IsLive(s.Status) }

// PlanOrSolo is the plan, defaulting so arithmetic never divides by an
// unknown plan.
func (s *Sub) PlanOrSolo() Plan {
	if s != nil {
		if p, ok := PlanByID(s.Plan); ok {
			return p
		}
	}
	return Solo
}

// Interval returns the subscription's billing interval: "year" or "month".
func (s *Sub) Interval() string {
	if s != nil && s.BillingInterval == IntervalYear {
		return IntervalYear
	}
	return IntervalMonth
}

// BillingPeriod returns the subscription's full Polar billing cycle (one month
// on monthly plans, one year on annual plans), or the calendar month fallback.
func (s *Sub) BillingPeriod(at time.Time) Period {
	if s != nil && s.PeriodStart != nil && s.PeriodEnd != nil && s.PeriodEnd.After(*s.PeriodStart) {
		return Period{Start: s.PeriodStart.UTC(), End: s.PeriodEnd.UTC()}
	}
	if s != nil && s.PeriodStart != nil {
		return PeriodFor(*s.PeriodStart, at)
	}
	return PeriodFor(time.Time{}, at)
}

// Period is the subscription's current monthly usage period (for egress
// allowances, hard stops, overage lines, and burst). On a monthly subscription
// this is Polar's [period_start, period_end); on an annual subscription it is
// the monthly sub-window anchored at period_start and clamped to
// [period_start, period_end] (DECISIONS I-2360).
func (s *Sub) Period(at time.Time) Period {
	if s != nil && s.PeriodStart != nil && s.PeriodEnd != nil && s.PeriodEnd.After(*s.PeriodStart) {
		ps, pe := s.PeriodStart.UTC(), s.PeriodEnd.UTC()
		if s.Interval() != IntervalYear {
			return Period{Start: ps, End: pe}
		}
		at = at.UTC()
		if at.Before(ps) {
			at = ps
		} else if !at.Before(pe) {
			at = pe.Add(-time.Nanosecond)
		}
		p := PeriodFor(ps, at)
		if p.Start.Before(ps) {
			p.Start = ps
		}
		if p.End.After(pe) {
			p.End = pe
		}
		return p
	}
	if s != nil && s.PeriodStart != nil {
		return PeriodFor(*s.PeriodStart, at)
	}
	return PeriodFor(time.Time{}, at)
}

// PrevUsagePeriod returns the immediately preceding monthly usage window inside
// the current annual billing cycle, if one exists.
func (s *Sub) PrevUsagePeriod(at time.Time) (Period, bool) {
	if s == nil || s.Interval() != IntervalYear || s.PeriodStart == nil || s.PeriodEnd == nil || !s.PeriodEnd.After(*s.PeriodStart) {
		return Period{}, false
	}
	cur := s.Period(at)
	ps := s.PeriodStart.UTC()
	if !cur.Start.After(ps) {
		return Period{}, false
	}
	return s.Period(cur.Start.Add(-time.Nanosecond)), true
}

// LiveSubscription returns the user's live subscription, or nil.
func LiveSubscription(ctx context.Context, q store.Querier, userID uuid.UUID) (*Sub, error) {
	rows, err := q.Query(ctx, "select "+subCols+" from subscriptions where user_id = $1 and status in ('trialing','active','past_due') order by created_at desc limit 1", userID)
	if err != nil {
		return nil, err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Sub])
	if err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return nil, nil
	}
	return &subs[0], nil
}

// EverSubscribed reports whether the user has had any subscription, in
// any status. Only a first subscription gets the introductory price
// (DECISIONS I-497).
func EverSubscribed(ctx context.Context, q store.Querier, userID uuid.UUID) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, "select exists (select 1 from subscriptions where user_id = $1)", userID).Scan(&ok)
	return ok, err
}

// IntroTaken counts the subscriptions, in any status, that carry the
// introductory discount: what IntroLimit caps (DECISIONS I-672). Leaving
// Solo clears a subscription's flag, so an upgrade gives its place back.
func IntroTaken(ctx context.Context, q store.Querier) (int, error) {
	var n int
	err := q.QueryRow(ctx, "select count(*) from subscriptions where intro").Scan(&n)
	return n, err
}

// IntroAt reports whether the introductory offer covers at: the
// subscription carries the introductory discount, its plan has an
// introductory price, and at is before the discount's end (or the end is
// not known).
func (s *Sub) IntroAt(at time.Time) bool {
	return s != nil && s.Intro && s.PlanOrSolo().HasIntro() && (s.IntroUntil == nil || at.Before(*s.IntroUntil))
}

// CurrentPriceCents returns the subscription's recurring list price in cents:
// the price Polar reported for this subscription (honoring legacy prices,
// DECISIONS I-2358), falling back to the current catalog price for the plan
// and interval when unknown.
func (s *Sub) CurrentPriceCents() int64 {
	if s != nil && s.PriceCents != nil && *s.PriceCents > 0 {
		return *s.PriceCents
	}
	return s.PlanOrSolo().PriceForInterval(s.Interval())
}

// ChargeCents is what Polar charges for the subscription at at: the scheduled
// plan and interval's price from the period end on, when a change is scheduled;
// else the introductory price while the offer runs; else the subscription's
// stored price from Polar (or the current list price for its plan and interval).
func (s *Sub) ChargeCents(at time.Time) int64 {
	if s != nil && (s.ScheduledPlan != nil || s.ScheduledInterval != nil) && s.PeriodEnd != nil && !at.Before(*s.PeriodEnd) {
		targetPlan := s.PlanOrSolo()
		if s.ScheduledPlan != nil {
			if p, ok := PlanByID(*s.ScheduledPlan); ok {
				targetPlan = p
			}
		}
		targetInterval := s.Interval()
		if s.ScheduledInterval != nil && ValidInterval(*s.ScheduledInterval) {
			targetInterval = *s.ScheduledInterval
		}
		return targetPlan.PriceForInterval(targetInterval)
	}
	plan := s.PlanOrSolo()
	if s.IntroAt(at) {
		return plan.IntroCents
	}
	return s.CurrentPriceCents()
}

// PlanFor is the plan as it applies to the period starting at start: the
// introductory egress allowance while the offer covers that period
// (DECISIONS I-497), else the plan as it is. Egress arithmetic (the
// overage line, the hard stop, the gate, GET /billing) reads this.
func (s *Sub) PlanFor(start time.Time) Plan {
	plan := s.PlanOrSolo()
	if s.IntroAt(start) && plan.IntroEgressGB > 0 {
		plan.EgressGB = plan.IntroEgressGB
	}
	return plan
}

// GetSubscription reads one row by Polar id; db.ErrNotFound when absent.
func GetSubscription(ctx context.Context, q store.Querier, id string) (*Sub, error) {
	rows, err := q.Query(ctx, "select "+subCols+" from subscriptions where id = $1", id)
	if err != nil {
		return nil, err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Sub])
	if err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return nil, db.ErrNotFound
	}
	return &subs[0], nil
}

// LatestSubscription is the user's newest row of any status, or nil.
func LatestSubscription(ctx context.Context, q store.Querier, userID uuid.UUID) (*Sub, error) {
	rows, err := q.Query(ctx, "select "+subCols+" from subscriptions where user_id = $1 order by created_at desc limit 1", userID)
	if err != nil {
		return nil, err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Sub])
	if err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return nil, nil
	}
	return &subs[0], nil
}

// upsertSubscription writes a row from Polar's view of it and returns the
// row as it was before (nil when new), so the caller can tell what changed.
func upsertSubscription(ctx context.Context, q store.Querier, s Sub) (*Sub, error) {
	prev, err := GetSubscription(ctx, q, s.ID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, db.ErrNotFound) {
		prev = nil
	}
	interval := s.BillingInterval
	if !ValidInterval(interval) {
		interval = IntervalMonth
	}
	_, err = q.Exec(ctx, `insert into subscriptions (id, user_id, customer_id, plan, status, seats, price_cents, billing_interval, period_start, period_end, next_billed_at, trial_end, cancel_at, scheduled_plan, scheduled_interval, intro, intro_until, source_modified_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		on conflict (id) do update set customer_id = excluded.customer_id, plan = excluded.plan, status = excluded.status,
		seats = excluded.seats,
		price_cents = coalesce(excluded.price_cents, case when subscriptions.plan = excluded.plan and subscriptions.billing_interval = excluded.billing_interval then subscriptions.price_cents else null end),
		billing_interval = excluded.billing_interval,
		period_start = excluded.period_start, period_end = excluded.period_end, next_billed_at = excluded.next_billed_at,
		trial_end = excluded.trial_end, cancel_at = excluded.cancel_at, scheduled_plan = excluded.scheduled_plan,
		scheduled_interval = excluded.scheduled_interval,
		intro = excluded.intro, intro_until = coalesce(excluded.intro_until, case when excluded.intro and subscriptions.intro then subscriptions.intro_until else null end),
		source_modified_at = coalesce(excluded.source_modified_at, subscriptions.source_modified_at)`,
		s.ID, s.UserID, s.CustomerID, s.Plan, s.Status, s.Seats, s.PriceCents, interval, s.PeriodStart, s.PeriodEnd, s.NextBilledAt, s.TrialEnd, s.CancelAt, s.ScheduledPlan, s.ScheduledInterval, s.Intro, s.IntroUntil, s.SourceModifiedAt)
	if err != nil {
		return prev, err
	}
	return prev, nil
}

// projectStatus writes users.billing_status from a subscription status:
// trialing -> trial, active -> active, past_due -> past_due (with
// past_due_since kept from the first failure), canceled and paused ->
// none. A suspended account stays suspended until a payment clears it;
// an exempt one is never touched.
func projectStatus(ctx context.Context, q store.Querier, userID uuid.UUID, status string, now time.Time) error {
	var set string
	switch status {
	case StatusTrialing:
		set = "billing_status = 'trial', past_due_since = null"
	case StatusActive:
		set = "billing_status = 'active', past_due_since = null"
	case StatusPastDue:
		set = "billing_status = 'past_due', past_due_since = coalesce(past_due_since, $2::timestamptz)"
	case StatusCanceled, StatusPaused:
		set = "billing_status = 'none', past_due_since = null"
	default:
		return nil
	}
	// $2 is referenced by the past_due branch alone; the cast keeps the
	// parameter in every statement so the argument count matches.
	_, err := q.Exec(ctx, "update users set "+set+", has_card = true where id = $1 and billing_status not in ('exempt', 'suspended') and $2::timestamptz is not null", userID, now.UTC())
	if err != nil || (status != StatusCanceled && status != StatusPaused) {
		return err
	}
	// A subscription that ended (Polar revokes after its last retry) takes
	// a billing suspension with it: the account has no plan and can check
	// out again; its machines stay stopped. An operator's stays.
	_, err = q.Exec(ctx, `update users set billing_status = 'none', past_due_since = null, suspended_at = null, suspended_reason = null
		where id = $1 and billing_status = 'suspended' and suspended_reason = 'billing'`, userID)
	return err
}

// SyncSubscriptionPrices backfills price_cents and billing_interval from Polar
// for every live subscription whose price_cents is still NULL (for example,
// rows created before migration 0088; DECISIONS I-2358). Returns the count of
// rows updated and skipped (when Polar returned no amount or 404).
func SyncSubscriptionPrices(ctx context.Context, pool *db.Pool, polar *Polar) (updated, skipped int, err error) {
	rows, err := pool.Query(ctx, "select id from subscriptions where status in ('trialing','active','past_due') and price_cents is null order by created_at")
	if err != nil {
		return 0, 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		ps, err := polar.GetSubscription(ctx, id)
		if err != nil {
			var pe *PolarError
			if errors.As(err, &pe) && pe.Status == 404 {
				skipped++
				continue
			}
			return updated, skipped, fmt.Errorf("fetch polar subscription %s: %w", id, err)
		}
		if ps == nil || ps.Amount <= 0 {
			skipped++
			continue
		}
		iv := ps.Interval()
		if !ValidInterval(iv) {
			iv = IntervalMonth
		}
		if _, err := pool.Exec(ctx, `update subscriptions set price_cents = $2, billing_interval = $3 where id = $1 and price_cents is null`, id, ps.Amount, iv); err != nil {
			return updated, skipped, err
		}
		updated++
	}
	return updated, skipped, nil
}
