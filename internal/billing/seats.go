package billing

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/db"
)

// SubscriptionSeats is the stand-in waitlist.Seats until the seats
// workstream's implementation (I-290) takes its place at merge: it counts
// the seats live subscriptions and active hosted passes hold against
// SEATS_TOTAL (0 = unlimited) and never waitlists anyone. ok is free >=
// seats (crediting the user's own active pass) and place is nil.
type SubscriptionSeats struct {
	Pool         *db.Pool
	Total        int
	TrialSeatPct int
}

// Reserve says whether the plan's seats are free.
func (s *SubscriptionSeats) Reserve(ctx context.Context, userID string, seats int) (bool, *waitlist.Place, error) {
	if s.Total <= 0 {
		return true, nil, nil
	}
	c, err := s.Count(ctx)
	if err != nil {
		return false, nil, err
	}
	own := 0
	if uid, err := uuid.Parse(userID); err == nil {
		if up, err := ActivePass(ctx, s.Pool, uid, time.Now()); err == nil && up != nil {
			own = up.Seats
		}
	}
	return c.Free+own >= seats, nil, nil
}

// Fits is Reserve: this stub never waitlists, so the two agree.
func (s *SubscriptionSeats) Fits(ctx context.Context, userID string, seats int) (bool, error) {
	ok, _, err := s.Reserve(ctx, userID, seats)
	return ok, err
}

// Converted is a no-op: this stub keeps no invitations.
func (s *SubscriptionSeats) Converted(context.Context, string) error { return nil }

// Count is the fleet's seat count from subscriptions and active passes.
func (s *SubscriptionSeats) Count(ctx context.Context) (waitlist.Count, error) {
	c := waitlist.Count{Total: s.Total}
	if err := s.Pool.QueryRow(ctx, `select
		(select coalesce(sum(seats), 0) from subscriptions where status in ('trialing','active','past_due'))::integer
		+ (select coalesce(sum(up.seats), 0) from user_passes up join users u on u.id = up.user_id
		   where up.closed_at is null and up.ends_at > now()
		     and u.billing_status <> 'exempt' and u.deleted_at is null and u.cancelled_at is null and u.suspended_at is null
		     and not exists (select 1 from subscriptions s where s.user_id = up.user_id and s.status in ('trialing','active','past_due')))::integer,
		(select coalesce(sum(up.seats), 0) from user_passes up join users u on u.id = up.user_id
		   where up.kind = 'cloud_trial' and up.closed_at is null and up.ends_at > now()
		     and u.billing_status <> 'exempt' and u.deleted_at is null and u.cancelled_at is null and u.suspended_at is null
		     and not exists (select 1 from subscriptions s where s.user_id = up.user_id and s.status in ('trialing','active','past_due')))::integer`).Scan(&c.Held, &c.TrialHeld); err != nil {
		return c, err
	}
	if err := s.Pool.QueryRow(ctx, "select count(*)::integer from waitlist where invited_at is null and converted_at is null and lapsed_at is null").Scan(&c.Waiting); err != nil {
		return c, err
	}
	pct := s.TrialSeatPct
	if pct == 0 {
		pct = waitlist.DefaultTrialSeatPct
	} else if pct < 0 {
		pct = 0
	}
	if s.Total > 0 {
		c.Free = max(s.Total-c.Held, 0)
		c.TrialTotal = waitlist.TrialSeatBudget(s.Total, pct)
	}
	return c, nil
}
