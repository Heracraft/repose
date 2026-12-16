package waitlist

import (
	"context"
	"time"
)

// Place is a user's place on the waitlist, as `503 waitlisted` and
// `GET /billing` report it (DECISIONS I-290).
type Place struct {
	Position  int
	JoinedAt  time.Time
	Email     string
	InvitedAt *time.Time
	HoldUntil *time.Time
}

// DefaultTrialSeatPct is the default share of fleet seats that unpaid cardless
// cloud trials may occupy at once (DECISIONS I-2362).
const DefaultTrialSeatPct = 20

// TrialSeatBudget returns the maximum number of fleet seats unpaid cardless
// cloud trials may occupy simultaneously, ensuring paying subscribers are never
// starved when total >= 1 (DECISIONS I-2362).
func TrialSeatBudget(total, pct int) int {
	if pct <= 0 || total <= 1 {
		return 0
	}
	if pct >= 100 {
		return total
	}
	b := (total * pct) / 100
	if b < 1 {
		b = 1
	}
	if b >= total {
		b = total - 1
	}
	return b
}

// Count is the fleet's seats: Total from the ready, undrained hosts or
// SEATS_TOTAL, Held by live subscriptions, active passes, and unexpired
// invitations, Free their difference (never negative), Waiting the users on
// the list, plus TrialHeld and TrialTotal for the unpaid cloud trial budget.
type Count struct {
	Total      int
	Held       int
	Free       int
	Waiting    int
	TrialHeld  int
	TrialTotal int
}

// Seats is what checkout asks before it creates a Polar checkout, and
// what the webhook tells when a subscription arrives (DECISIONS I-289,
// I-290). The billing package consumes it; this package implements it.
type Seats interface {
	// Reserve says whether a checkout for `seats` seats may proceed for
	// this user right now; an invited user's own hold counts toward it.
	// When it may not, the user is on the waitlist afterwards (joining is
	// idempotent) and place describes their position.
	Reserve(ctx context.Context, userID string, seats int) (ok bool, place *Place, err error)
	// Fits is Reserve's answer without the join: whether `seats` seats
	// are free for this user now, own hold included. It writes nothing,
	// so a page that only reads (GET /billing) puts nobody on the list.
	Fits(ctx context.Context, userID string, seats int) (bool, error)
	// Converted records that the user's subscription arrived, freeing the
	// hold and keeping the row for the count. A user who was never on the
	// list is not an error.
	Converted(ctx context.Context, userID string) error
	// Count is the fleet's seat count for GET /billing and /public/seats.
	Count(ctx context.Context) (Count, error)
}
