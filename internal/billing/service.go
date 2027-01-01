package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// Service is what the /billing routes call (api.md "Usage and billing"):
// the overview, checkout, plan changes, cancellation, the portal, the
// invoices and account deletion. It holds the Polar client, the seat
// count and the overage job. A nil *Service is billing disabled.
type Service struct {
	pool    *db.Pool
	polar   *Polar
	cfg     Config
	seats   waitlist.Seats
	overage *Overage
	log     *slog.Logger
	Now     func() time.Time
}

// NewService wires the routes' dependencies together.
func NewService(pool *db.Pool, polar *Polar, cfg Config, seats waitlist.Seats, overage *Overage, log *slog.Logger) *Service {
	return &Service{pool: pool, polar: polar, cfg: cfg, seats: seats, overage: overage, log: log.With("component", obs.ComponentAPI), Now: time.Now}
}

// Polar is the client, for the admin commands.
func (s *Service) Polar() *Polar { return s.polar }

// Seats is the seat count in use.
func (s *Service) Seats() waitlist.Seats { return s.seats }

// PlansForSale are the plans this deployment sells: the ones with a Polar
// product id (DECISIONS I-1364).
func (s *Service) PlansForSale() []Plan { return s.cfg.PlansForSale() }

// MsgAnnualToMonthlyUpgrade refuses upgrading tiers while simultaneously
// switching from annual to monthly billing, which would otherwise apply a
// prorated annual credit against a single monthly cycle (DECISIONS I-2360).
const MsgAnnualToMonthlyUpgrade = "upgrade on annual billing now, or switch your current plan to monthly at renewal"

// PlanChoices lists the plan ids this deployment sells as a refusal
// names them: "solo, plus and pro", or with the fourth product
// configured, "solo, plus, pro and own".
func PlanChoices(plans []Plan) string {
	ids := make([]string, 0, len(plans))
	for _, p := range plans {
		ids = append(ids, p.ID)
	}
	return joinAnd(ids)
}

// The refusals the routes map to conflict, invalid and waitlisted.
var (
	ErrUnknownPlan = errors.New("plan must be solo, plus, pro or own")
	// ErrInvalidInterval refuses an unknown billing interval on checkout or plan change.
	ErrInvalidInterval = errors.New("interval must be month or year")
	// ErrNotForSale is a plan the table has but this deployment does not
	// sell: no Polar product id is configured for it (DECISIONS I-1364).
	ErrNotForSale = errors.New("that plan is not for sale here")
	// ErrIntervalNotForSale is a valid plan and interval that this deployment
	// does not sell (for example Own hardware annual, or annual before
	// POLAR_PRODUCT_*_ANNUAL is configured; DECISIONS I-2360).
	ErrIntervalNotForSale     = errors.New("that billing interval is not available for this plan")
	ErrAnnualToMonthlyUpgrade = errors.New("cannot upgrade tier and switch from annual to monthly at once")
	ErrSubscribed             = errors.New("a subscription exists; change it with /billing/plan")
	ErrNoSubscription   = errors.New("the account has no subscription")
	ErrAlreadyCancelled = errors.New("the subscription is already cancelled")
	ErrNotCancelled     = errors.New("no cancellation is scheduled")
	ErrSamePlan         = errors.New("the account is on that plan already")
	ErrNoSeat           = errors.New("no free seat for the upgrade")
	ErrExempt           = errors.New("the account is billing-exempt")
	// ErrPaymentsDown is Polar failing to create a checkout: an error or
	// an answer with no url (DECISIONS I-1928). The api answers 502
	// payments_down and counts it for the CheckoutFailing alert.
	ErrPaymentsDown = errors.New("polar failed")
)

// WaitlistedError is the checkout refusal when the plan's seats are not
// free (503 waitlisted); the user is on the waitlist from then on.
type WaitlistedError struct {
	Place waitlist.Place
}

func (e *WaitlistedError) Error() string { return "waitlisted" }

// Message is the whole sentence the CLI and the dashboard show: the one
// builder every producer of it uses (waitlist.Message; I-294 (2)).
func (e *WaitlistedError) Message() string {
	return waitlist.Message(e.Place.Position, e.Place.Email)
}

// OverPlanError refuses a downgrade the account would not fit in.
// DiskHeldBytes is what the projects' volumes hold (DECISIONS I-585).
type OverPlanError struct {
	RunningGB     int
	DiskHeldBytes int64
	Plan          Plan
}

func (e *OverPlanError) Error() string {
	return fmt.Sprintf("%d GB running and %s GB of disk held do not fit the %s plan (%d GB, %d GB)", e.RunningGB, fmtGB(e.DiskHeldBytes), e.Plan.Name, e.Plan.MemoryGB, e.Plan.DiskGB)
}

// DiskHeldGB is the held figure to a tenth of a GB.
func (e *OverPlanError) DiskHeldGB() float64 { return gbTenths(e.DiskHeldBytes) }

// HeldGBText is the held figure as the message prints it.
func (e *OverPlanError) HeldGBText() string { return fmtGB(e.DiskHeldBytes) }

// Overview is GET /billing.
func (s *Service) Overview(ctx context.Context, u *store.User) (map[string]any, error) {
	now := s.Now().UTC()
	sub, err := LiveSubscription(ctx, s.pool, u.ID)
	if err != nil {
		return nil, err
	}
	var pass *UserPass
	if sub == nil && u.BillingStatus != "exempt" {
		pass, err = LatestPass(ctx, s.pool, u.ID)
		if err != nil {
			return nil, err
		}
	}
	var period Period
	if sub != nil {
		period = sub.Period(now)
	} else if pass != nil && pass.Active(now) {
		period = pass.Period()
	} else {
		period = Period{Start: now.AddDate(0, 0, -30), End: now}
	}
	// With no subscription the account has no plan, and the usage block
	// names no plan's figures: memory_gb, disk_gb and egress_included_gb
	// are 0, which a client reads as "nothing caps this" (the
	// own-hardware shape, I-1364), and no overage is owed. sub.PlanFor on
	// a nil subscription answers Solo (PlanOrSolo), and the dashboard
	// measured a billing-exempt account against Solo's 8, 100 and 250,
	// said it was over and that creating was refused, then created
	// (DECISIONS I-1396). An active hosted pass (I-2111) uses its plan's
	// real limits with zero overage_cents (passes hard-stop at 1x egress).
	var plan Plan
	if sub != nil {
		plan = sub.PlanFor(period.Start)
	} else if pass != nil && pass.Active(now) {
		plan = pass.EffectivePlan()
	}
	usage, err := LoadUsage(ctx, s.pool, u.ID, plan, period)
	if err != nil {
		return nil, err
	}
	if sub == nil && pass != nil && pass.Active(now) {
		if pass.IsCloudTrial() {
			if live, err := PeriodEgressLive(ctx, s.pool, u.ID, period); err == nil {
				usage.EgressBytes = live
			}
		}
		usage.OverageGB = 0
		usage.OverageCents = 0
	}
	count, err := s.seats.Count(ctx)
	if err != nil {
		return nil, err
	}
	intro, err := s.introEligible(ctx, u)
	if err != nil {
		return nil, err
	}
	// Only the plans this deployment sells: a plan with no Polar product
	// id is not offered, which is how Own hardware stays off a
	// deployment that has not pasted POLAR_PRODUCT_OWN (I-1364).
	forSale := s.cfg.PlansForSale()
	plans := make([]map[string]any, 0, len(forSale))
	for _, p := range forSale {
		available := true
		switch {
		case p.Seats == 0:
			// A plan that holds no seat is always available, whatever the
			// fleet is doing (I-1364).
		case sub == nil || sub.Seats == 0:
			// Fits, never Reserve: reading the page puts nobody on the
			// waitlist and undoes nobody's lapse (I-1033). Own hardware holds
			// no fleet seat, so an invited waitlist holder keeps credit for
			// their held seat when upgrading to a hosted plan (I-2774).
			ok, err := s.seats.Fits(ctx, u.ID.String(), p.Seats)
			if err != nil {
				return nil, err
			}
			available = ok
		case p.Seats > sub.Seats:
			available = count.Total == 0 || count.Free >= p.Seats-sub.Seats
		}

		annualPriceCents := int64(0)
		if p.HasAnnual() && s.cfg.ForSaleInterval(p.ID, IntervalYear) {
			annualPriceCents = p.AnnualPriceCents
		}
		plans = append(plans, map[string]any{"id": p.ID, "name": p.Name, "price_cents": p.PriceCents, "annual_price_cents": annualPriceCents, "currency": p.Currency, "trial_days": p.TrialDays,
			"seats": p.Seats, "memory_gb": p.MemoryGB, "disk_gb": p.DiskGB, "egress_gb": p.EgressGB, "hosts": p.Hosts, "project_limit": ProjectCap, "available": available,
			"intro_price_cents": p.IntroCents, "intro_months": p.IntroMonths, "intro_egress_gb": p.IntroEgressGB})
	}
	place, err := WaitlistPlace(ctx, s.pool, u.ID)
	if err != nil {
		return nil, err
	}
	cloudTrial, err := EvaluateCloudTrial(ctx, s.pool, u, s.cfg, s.seats, now)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"subscription":   SubJSON(sub),
		"usage":          usage.JSON(),
		"plans":          plans,
		"intro_eligible": intro,
		"seats":          map[string]any{"total": count.Total, "held": count.Held, "free": count.Free, "waiting": count.Waiting, "trial_held": count.TrialHeld, "trial_total": count.TrialTotal},
		"waitlist":       place.JSON(),
		// The Own hardware trial (I-1814): 14 days, no card, once per
		// account. Not a plan row: it has no product and no checkout.
		"own_trial": OwnTrialOf(u).JSON(),
		// Hosted trial pass (I-2111): active or most recently ended pass, or null.
		"pass": pass.JSON(now),
		// Cardless 7-day Cloud Solo trial eligibility & caps (I-2361).
		"cloud_trial": cloudTrial.JSON(),
	}
	return out, nil
}

// SubJSON is the `subscription` object of GET /billing, nil for none.
// next_charge_cents is what Polar charges at next_billed_at, and
// intro_until is when the introductory offer ends, null when the
// subscription has none (DECISIONS I-497, I-604).
func SubJSON(sub *Sub) any {
	if sub == nil {
		return nil
	}
	var next any
	if sub.NextBilledAt != nil {
		next = sub.ChargeCents(*sub.NextBilledAt)
	}
	var introUntil any
	if sub.Intro && sub.IntroUntil != nil {
		introUntil = sub.IntroUntil
	}
	return map[string]any{"id": sub.ID, "plan": sub.Plan, "status": sub.Status, "seats": sub.Seats,
		"price_cents": sub.CurrentPriceCents(), "billing_interval": sub.Interval(),
		"period_start": sub.PeriodStart, "period_end": sub.PeriodEnd,
		"next_billed_at": sub.NextBilledAt, "trial_end": sub.TrialEnd, "cancel_at": sub.CancelAt,
		"scheduled_plan": sub.ScheduledPlan, "scheduled_interval": sub.ScheduledInterval,
		"next_charge_cents": next, "intro_until": introUntil}
}

// introEligible reports whether a checkout by u now carries the
// introductory discount: the discount is configured, a place is left
// under the plan's IntroLimit, and u has never had a subscription
// (DECISIONS I-497, I-672).
func (s *Service) introEligible(ctx context.Context, u *store.User) (bool, error) {
	left, ok, err := s.IntroLeft(ctx)
	if err != nil || !ok || left == 0 {
		return false, err
	}
	ever, err := EverSubscribed(ctx, s.pool, u.ID)
	return !ever, err
}

// IntroLeft is how many places the introductory offer has left; ok is
// false when there is no offer (no discount configured, or no plan has an
// introductory price). An offer without a limit has left -1.
func (s *Service) IntroLeft(ctx context.Context) (left int, ok bool, err error) {
	plan, has := IntroPlan()
	if s.cfg.DiscountIntro == "" || !has {
		return 0, false, nil
	}
	if plan.IntroLimit == 0 {
		return -1, true, nil
	}
	taken, err := IntroTaken(ctx, s.pool)
	if err != nil {
		return 0, false, err
	}
	return max(0, plan.IntroLimit-taken), true, nil
}

// Checkout is POST /billing/checkout for a monthly plan.
func (s *Service) Checkout(ctx context.Context, u *store.User, planID, customerIP string) (checkoutURL string, err error) {
	return s.CheckoutInterval(ctx, u, planID, IntervalMonth, customerIP)
}

// CheckoutInterval is POST /billing/checkout: the seat first, then the Polar
// checkout for planID and interval ("month" or "year"; empty defaults to
// "month"). customerIP is the browser's address, for the tax country.
func (s *Service) CheckoutInterval(ctx context.Context, u *store.User, planID, interval, customerIP string) (checkoutURL string, err error) {
	if interval == "" {
		interval = IntervalMonth
	}
	if !ValidInterval(interval) {
		return "", ErrInvalidInterval
	}
	plan, ok := PlanByID(planID)
	if !ok {
		return "", ErrUnknownPlan
	}
	if s.seats == nil || s.polar == nil {
		return "", ErrDisabled
	}
	if !s.cfg.ForSale(plan.ID) {
		return "", ErrNotForSale
	}
	if !s.cfg.ForSaleInterval(plan.ID, interval) {
		return "", ErrIntervalNotForSale
	}
	// Before Reserve: an exempt account has no plan to choose, so a
	// checkout must not put it on the waitlist and hold a seat that
	// nothing will ever convert (I-1090).
	if u.BillingStatus == "exempt" {
		return "", ErrExempt
	}
	sub, err := LiveSubscription(ctx, s.pool, u.ID)
	if err != nil {
		return "", err
	}
	if sub != nil {
		return "", ErrSubscribed
	}
	// A plan that holds no seat does not ask for one: an owned host is
	// outside the seat count and the waitlist (DECISIONS I-1364), and
	// asking anyway would both refuse the checkout on a full fleet and
	// put the user on the waitlist, because waitlist.Service.fits reads a
	// request for 0 seats as a request for 1.
	free, place := true, (*waitlist.Place)(nil)
	if plan.Seats > 0 {
		var err error
		free, place, err = s.seats.Reserve(ctx, u.ID.String(), plan.Seats)
		if err != nil {
			return "", err
		}
	}
	if !free {
		p := waitlist.Place{}
		if place != nil {
			p = *place
		}
		if p.Email == "" && u.Email != nil {
			p.Email = *u.Email
		}
		s.log.Info("checkout waitlisted", "event", "waitlist_join", "user_id", u.ID.String(), "position", p.Position)
		return "", &WaitlistedError{Place: p}
	}
	if u.Email == nil || *u.Email == "" {
		return "", errors.New("the account has no email address; Polar needs one for the customer")
	}
	discount := ""
	if plan.HasIntro() && interval == IntervalMonth {
		ok, err := s.introEligible(ctx, u)
		if err != nil {
			return "", err
		}
		if ok {
			discount = s.cfg.DiscountIntro
		}
	}
	billingURL := s.cfg.BillingURL()
	now := s.Now()
	noTrial, trialDays, err := s.checkoutTrial(ctx, u, plan, now)
	if err != nil {
		return "", err
	}
	co, err := s.polar.CreateCheckout(ctx, CheckoutRequest{ProductID: s.cfg.PlanProductFor(plan.ID, interval), UserID: u.ID, Email: *u.Email, DiscountID: discount,
		CustomerIP: customerIP, SuccessURL: billingURL + "?checkout=done", ReturnURL: billingURL, NoTrial: noTrial, TrialDays: trialDays})
	if err != nil {
		return "", fmt.Errorf("create the checkout: %w: %w", ErrPaymentsDown, err)
	}
	if co.URL == "" {
		return "", fmt.Errorf("create the checkout: %w: Polar answered no url", ErrPaymentsDown)
	}
	s.log.Info("checkout created", "event", "billing_checkout", "user_id", u.ID.String(), "plan", plan.ID, "interval", interval, "intro", discount != "")
	return co.URL, nil
}

// PlanChange is POST /billing/plan's answer.
type PlanChange struct {
	Plan              string
	BillingInterval   string
	ScheduledPlan     *string
	ScheduledInterval *string
	EffectiveAt       time.Time
}

// ChangePlan moves the account between plans keeping its current billing interval.
func (s *Service) ChangePlan(ctx context.Context, u *store.User, planID string) (PlanChange, error) {
	return s.ChangePlanInterval(ctx, u, planID, "")
}

// ChangePlanInterval moves the account between plans and/or billing intervals
// (DECISIONS I-2360): tier upgrades and monthly-to-annual switches on the same
// tier take effect at once (prorated by Polar); tier downgrades and
// annual-to-monthly switches take effect at period_end after checking fit.
func (s *Service) ChangePlanInterval(ctx context.Context, u *store.User, planID, interval string) (PlanChange, error) {
	if interval != "" && !ValidInterval(interval) {
		return PlanChange{}, ErrInvalidInterval
	}
	target, ok := PlanByID(planID)
	if !ok {
		return PlanChange{}, ErrUnknownPlan
	}
	if s.polar == nil {
		return PlanChange{}, ErrDisabled
	}
	if !s.cfg.ForSale(target.ID) {
		return PlanChange{}, ErrNotForSale
	}
	sub, err := LiveSubscription(ctx, s.pool, u.ID)
	if err != nil {
		return PlanChange{}, err
	}
	if sub == nil {
		return PlanChange{}, ErrNoSubscription
	}
	current := sub.PlanOrSolo()
	curInterval := sub.Interval()
	if interval == "" {
		interval = curInterval
		// Switching from an annual hosted plan to a monthly-only plan (Own
		// hardware) with no explicit interval defaults to monthly (I-2774).
		if !s.cfg.ForSaleInterval(target.ID, interval) && s.cfg.ForSaleInterval(target.ID, IntervalMonth) {
			interval = IntervalMonth
		}
	}
	if !s.cfg.ForSaleInterval(target.ID, interval) {
		return PlanChange{}, ErrIntervalNotForSale
	}
	hasScheduled := sub.ScheduledPlan != nil || sub.ScheduledInterval != nil
	if current.ID == target.ID && curInterval == interval {
		if !hasScheduled {
			return PlanChange{}, ErrSamePlan
		}
		// Undo a scheduled change: Polar drops the pending update.
		if _, err := s.polar.ClearPendingUpdate(ctx, sub.ID); err != nil {
			return PlanChange{}, fmt.Errorf("undo the scheduled downgrade: %w", err)
		}
		if _, err := s.pool.Exec(ctx, "update subscriptions set scheduled_plan = null, scheduled_interval = null where id = $1", sub.ID); err != nil {
			return PlanChange{}, err
		}
		return PlanChange{Plan: current.ID, BillingInterval: curInterval, EffectiveAt: s.Now().UTC()}, nil
	}
	now := s.Now().UTC()
	if curInterval == IntervalYear && interval == IntervalMonth && target.Seats > current.Seats {
		return PlanChange{}, ErrAnnualToMonthlyUpgrade
	}
	immediate := target.Seats > current.Seats || (target.Seats == current.Seats && curInterval == IntervalMonth && interval == IntervalYear)
	if immediate {
		if target.Seats > current.Seats && s.seats != nil {
			if current.Seats == 0 {
				// Own hardware holds no fleet seat; credit any active waitlist
				// invitation the user already holds (DECISIONS I-2774).
				ok, err := s.seats.Fits(ctx, u.ID.String(), target.Seats)
				if err != nil {
					return PlanChange{}, err
				}
				if !ok {
					return PlanChange{}, ErrNoSeat
				}
			} else if count, err := s.seats.Count(ctx); err != nil {
				return PlanChange{}, err
			} else if count.Total > 0 && count.Free < target.Seats-current.Seats {
				return PlanChange{}, ErrNoSeat
			}
		}
		// Any immediate product change (tier upgrade or annual switch) ends any
		// grandfathered introductory discount at Polar as well as in the row.
		dropDiscount := sub.Intro || (target.ID != current.ID && current.HasIntro())
		updated, err := s.polar.ChangeProduct(ctx, sub.ID, s.cfg.PlanProductFor(target.ID, interval), ProrateInvoice, dropDiscount)
		if err != nil {
			return PlanChange{}, fmt.Errorf("upgrade the subscription: %w", err)
		}
		newPrice := target.PriceForInterval(interval)
		var newPS, newPE *time.Time
		if updated != nil {
			if updated.Amount > 0 {
				newPrice = updated.Amount
			}
			newPS = polarTime(updated.CurrentPeriodStart)
			newPE = polarTime(updated.CurrentPeriodEnd)
		}
		// The webhook writes the same; writing it here too means the
		// answer and the next /me agree without waiting for it.
		err = db.InTx(ctx, s.pool, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `update subscriptions
				set plan = $2, seats = $3, billing_interval = $4, price_cents = $5,
				    period_start = coalesce($6, period_start),
				    period_end = coalesce($7, period_end),
				    next_billed_at = case when cancel_at is null then coalesce($7, next_billed_at) else next_billed_at end,
				    scheduled_plan = null, scheduled_interval = null, intro = false, intro_until = null
				where id = $1`, sub.ID, target.ID, target.Seats, interval, newPrice, newPS, newPE); err != nil {
				return err
			}
			if current.ID != target.ID {
				_, err := events.InsertAccount(ctx, tx, u.ID, now, KindPlanChanged, PlanChangedPayload{FromPlan: current.ID, ToPlan: target.ID, EffectiveAt: now})
				return err
			}
			return nil
		})
		if err != nil {
			return PlanChange{}, err
		}
		if current.Seats == 0 && target.Seats > 0 && s.seats != nil {
			if err := s.seats.Converted(ctx, u.ID.String()); err != nil {
				s.log.Warn("record waitlist conversion after upgrade failed", "event", "waitlist_convert_error", "user_id", u.ID.String(), "err", err.Error())
			}
		}
		return PlanChange{Plan: target.ID, BillingInterval: interval, EffectiveAt: now}, nil
	}
	// A downgrade or annual-to-monthly switch. Moving to a smaller hosted tier
	// requires fitting its memory and disk now; moving to Own hardware applies at
	// period_end and the webhook stops fleet machines with a snapshot then while
	// keeping own-host machines running (DECISIONS I-2774).
	if target.Seats < current.Seats && target.SellsFleetMemory() {
		usage, err := LoadUsage(ctx, s.pool, u.ID, target, sub.Period(now))
		if err != nil {
			return PlanChange{}, err
		}
		if usage.RunningGB > target.MemoryGB || usage.DiskOver() {
			return PlanChange{}, &OverPlanError{RunningGB: usage.RunningGB, DiskHeldBytes: usage.DiskHeldBytes, Plan: target}
		}
	}
	if _, err := s.polar.ChangeProduct(ctx, sub.ID, s.cfg.PlanProductFor(target.ID, interval), ProrateNextPeriod, false); err != nil {
		return PlanChange{}, fmt.Errorf("schedule the downgrade: %w", err)
	}
	if _, err := s.pool.Exec(ctx, "update subscriptions set scheduled_plan = $2, scheduled_interval = $3 where id = $1", sub.ID, target.ID, interval); err != nil {
		return PlanChange{}, err
	}
	effective := now
	if sub.PeriodEnd != nil {
		effective = sub.PeriodEnd.UTC()
	}
	sp, si := target.ID, interval
	return PlanChange{Plan: current.ID, BillingInterval: curInterval, ScheduledPlan: &sp, ScheduledInterval: &si, EffectiveAt: effective}, nil
}

// Cancel is POST /billing/cancel: the subscription ends at period_end
// (during the trial, at trial_end); machines run until then.
func (s *Service) Cancel(ctx context.Context, u *store.User) (cancelAt time.Time, err error) {
	if s.polar == nil {
		return cancelAt, ErrDisabled
	}
	sub, err := LiveSubscription(ctx, s.pool, u.ID)
	if err != nil {
		return cancelAt, err
	}
	if sub == nil {
		return cancelAt, ErrNoSubscription
	}
	if sub.CancelAt != nil {
		return cancelAt, ErrAlreadyCancelled
	}
	ps, err := s.polar.SetCancelAtPeriodEnd(ctx, sub.ID, true)
	if err != nil {
		return cancelAt, fmt.Errorf("cancel the subscription: %w", err)
	}
	cancelAt = s.Now().UTC()
	if t := ps.CancelAt(); t != nil {
		cancelAt = *t
	} else if sub.PeriodEnd != nil {
		cancelAt = sub.PeriodEnd.UTC()
	}
	plan := sub.PlanOrSolo()
	err = db.InTx(ctx, s.pool, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, "update subscriptions set cancel_at = $2 where id = $1", sub.ID, cancelAt); err != nil {
			return err
		}
		_, err := events.InsertAccount(ctx, tx, u.ID, s.Now().UTC(), KindSubscriptionCancelled, SubscriptionCancelledPayload{Plan: plan.ID, EndsAt: cancelAt})
		return err
	})
	return cancelAt, err
}

// Resume is POST /billing/resume: undo a scheduled cancellation.
func (s *Service) Resume(ctx context.Context, u *store.User) (*Sub, error) {
	if s.polar == nil {
		return nil, ErrDisabled
	}
	sub, err := LiveSubscription(ctx, s.pool, u.ID)
	if err != nil {
		return nil, err
	}
	if sub == nil {
		return nil, ErrNoSubscription
	}
	if sub.CancelAt == nil {
		return nil, ErrNotCancelled
	}
	if _, err := s.polar.SetCancelAtPeriodEnd(ctx, sub.ID, false); err != nil {
		return nil, fmt.Errorf("remove the scheduled cancellation: %w", err)
	}
	if _, err := s.pool.Exec(ctx, "update subscriptions set cancel_at = null where id = $1", sub.ID); err != nil {
		return nil, err
	}
	sub.CancelAt = nil
	return sub, nil
}

// Portal is POST /billing/portal: Polar's customer portal. Polar has no
// deep link for the payment method, so purpose is accepted and the same
// portal answers it. Polar knows a user only after their first checkout.
func (s *Service) Portal(ctx context.Context, u *store.User, purpose string) (string, error) {
	if s.polar == nil {
		return "", ErrDisabled
	}
	if u.BillingCustomerID == nil || *u.BillingCustomerID == "" {
		ever, err := EverSubscribed(ctx, s.pool, u.ID)
		if err != nil {
			return "", err
		}
		if !ever {
			return "", ErrNoSubscription
		}
	}
	url, err := s.polar.CustomerPortal(ctx, u.ID, s.cfg.PortalReturnURL)
	if IsPolarStatus(err, 404) || IsPolarStatus(err, 422) {
		return "", ErrNoSubscription
	}
	if err != nil {
		return "", fmt.Errorf("open the customer portal: %w", err)
	}
	return url, nil
}

// Invoices is GET /billing/invoices: Polar's orders for the user, newest
// first, up to 24, in the shape the dashboard has always read. An order
// whose invoice Polar has not generated yet gets no PDF link this time
// and is asked for one, which a later listing shows.
func (s *Service) Invoices(ctx context.Context, u *store.User) ([]map[string]any, error) {
	if s.polar == nil {
		return nil, ErrDisabled
	}
	out := []map[string]any{}
	if u.BillingCustomerID == nil || *u.BillingCustomerID == "" {
		return out, nil
	}
	orders, err := s.polar.ListOrders(ctx, u.ID)
	if err != nil {
		return nil, fmt.Errorf("list the orders: %w", err)
	}
	// At most three generation requests a listing: Polar's rate limit is
	// the account's, and a refused one is asked again on a later listing.
	generate := 3
	for _, o := range orders {
		if o.Status == "draft" || o.Status == "void" {
			continue
		}
		inv := map[string]any{"id": o.ID, "number": o.InvoiceNumber, "status": o.Status, "currency": strings.ToUpper(o.Currency),
			"amount_cents": o.TotalAmount, "subtotal_cents": o.NetAmount, "tax_cents": o.TaxAmount, "created_at": o.CreatedAt,
			"period_start": nil, "period_end": nil, "hosted_url": nil, "pdf_url": nil}
		if o.IsInvoiceGenerated {
			if pdf, err := s.polar.OrderInvoiceURL(ctx, o.ID); err == nil && pdf != "" {
				inv["pdf_url"], inv["hosted_url"] = pdf, pdf
			}
		} else if o.Status != "pending" && generate > 0 {
			generate--
			if err := s.polar.GenerateOrderInvoice(ctx, o.ID); err != nil {
				s.log.Warn("invoice generation refused", "event", "billing_invoice", "user_id", u.ID.String(), "result", "error", "err", err.Error())
			}
		}
		out = append(out, inv)
	}
	return out, nil
}

// CloseAccount is DELETE /me's billing half: send any pending egress
// overage for the current period first, then end the subscription. With
// no overage it is revoked at once; with some it is cancelled at the
// period's end, because Polar bills metered usage only on the order a
// period's end makes and a revoke makes none (DECISIONS I-604). No new
// period is charged either way. A user without a subscription has
// nothing to do here.
func (s *Service) CloseAccount(ctx context.Context, userID uuid.UUID) error {
	now := s.Now().UTC()
	if _, err := CloseOpenPasses(ctx, s.pool, userID, now); err != nil {
		return err
	}
	sub, err := LiveSubscription(ctx, s.pool, userID)
	if err != nil {
		return err
	}
	if sub == nil {
		return nil
	}
	if s.polar == nil {
		return ErrDisabled
	}
	owed := false
	if s.overage != nil {
		c, err := s.overage.ChargePeriod(ctx, sub)
		if err != nil {
			return fmt.Errorf("send the pending overage before cancelling: %w", err)
		}
		owed = c != nil && c.Cents > 0
	}
	// On an annual subscription, metered overage events from earlier months of
	// the same billing cycle are billed on the annual order at period_end, so
	// revoking immediately would forfeit them (DECISIONS I-2360).
	if !owed && sub.Interval() == IntervalYear && sub.PeriodStart != nil {
		if err := s.pool.QueryRow(ctx, "select exists (select 1 from overage_charges where subscription_id = $1 and period_start >= $2 and cents > 0)", sub.ID, sub.PeriodStart.UTC()).Scan(&owed); err != nil {
			return fmt.Errorf("check annual overage charges before cancelling: %w", err)
		}
	}
	if owed {
		ps, err := s.polar.SetCancelAtPeriodEnd(ctx, sub.ID, true)
		if err != nil && !endedAtPolar(err) {
			return fmt.Errorf("cancel the subscription: %w", err)
		}
		cancelAt := now
		if ps != nil {
			if t := ps.CancelAt(); t != nil {
				cancelAt = *t
			}
		}
		_, err = s.pool.Exec(ctx, "update subscriptions set cancel_at = $2 where id = $1", sub.ID, cancelAt)
		return err
	}
	if _, err := s.polar.RevokeSubscription(ctx, sub.ID); err != nil && !endedAtPolar(err) {
		return fmt.Errorf("revoke the subscription: %w", err)
	}
	_, err = s.pool.Exec(ctx, "update subscriptions set status = 'canceled', cancel_at = $2 where id = $1", sub.ID, now)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "update users set billing_status = 'none' where id = $1 and billing_status <> 'exempt'", userID)
	return err
}

// endedAtPolar reports whether Polar refused because the subscription is
// already gone or already cancelled, which for account deletion is done.
func endedAtPolar(err error) bool {
	var pe *PolarError
	return errors.As(err, &pe) && (pe.Status == 404 || pe.Type == "AlreadyCanceledSubscription")
}

// checkoutTrial decides Polar's trial flags for a new checkout:
//   - Own hardware: NoTrial always; if the Own hardware trial is running,
//     carry its remaining whole days (I-1814, cr-free P2-3).
//   - Hosted plans: if an active hosted pass is running, carry its remaining
//     whole days so converting early keeps the pass's days; if the account
//     already had a hosted pass that ended, skip the extra Polar free week
//     (NoTrial = true); otherwise use the Polar product's own trial (I-2112).
func (s *Service) checkoutTrial(ctx context.Context, u *store.User, plan Plan, now time.Time) (noTrial bool, trialDays int, err error) {
	if plan.OwnHardware() {
		return plan.TrialDays == 0, trialLeft(u, plan, now), nil
	}
	pass, err := LatestPass(ctx, s.pool, u.ID)
	if err != nil {
		return false, 0, err
	}
	if pass != nil {
		// Carry remaining days only onto the same or smaller hosted tier
		// (capped at 30 days) so a Solo pass cannot become 60 free days of Pro.
		if left := pass.DaysLeft(now); left > 0 && plan.Seats <= pass.Seats {
			return true, min(left, 30), nil
		}
		return true, 0, nil
	}
	return plan.TrialDays == 0, 0, nil
}

// trialLeft is the whole days, rounded up, left of u's Own hardware trial
// when it checks out Own hardware during it, which the checkout carries as
// its own trial so paying early keeps them (I-1814, cr-free P2-3); 0
// otherwise.
func trialLeft(u *store.User, plan Plan, now time.Time) int {
	t := OwnTrialOf(u)
	if !plan.OwnHardware() || !t.Running(now) {
		return 0
	}
	return int(math.Ceil(t.EndsAt.Sub(now).Hours() / 24))
}
