package billing

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// Account is one user's billing state in one place: what `repose-admin
// billing show` prints and what the sandbox runbook reads its evidence
// from (docs/ops/M4-GATE.md): the subscription, the plan, the period, the
// period's hours, disk and egress, and the overage arithmetic.
type Account struct {
	At           time.Time
	Handle       string
	UserID       uuid.UUID
	Status       string
	HasCard      bool
	Customer     string
	Sub          *Sub
	Pass         *UserPass
	PassActive   bool
	Plan         Plan
	Period       Period
	PastDueSince *time.Time
	SuspendedAt  *time.Time
	Limits       Limits
	Usage        Usage
	Hours        map[string]int64
	Overage      []OverageRow
	Place        *Place
}

// OverageRow is one overage_charges row.
type OverageRow struct {
	PeriodStart time.Time
	EgressGB    int64
	Cents       int64
	// SentRef is the external id Polar accepted the line under; "" while
	// it is not sent.
	SentRef   string
	CreatedAt time.Time
}

// LoadAccount reads the account from the database alone.
func LoadAccount(ctx context.Context, pool *db.Pool, userID uuid.UUID, at time.Time) (Account, error) {
	u, err := store.GetUser(ctx, pool, userID)
	if err != nil {
		return Account{}, err
	}
	a := Account{At: at, Handle: u.Handle, UserID: u.ID, Status: u.BillingStatus, HasCard: u.HasCard, PastDueSince: u.PastDueSince, SuspendedAt: u.SuspendedAt}
	if u.BillingCustomerID != nil {
		a.Customer = *u.BillingCustomerID
	}
	if a.Sub, err = LiveSubscription(ctx, pool, u.ID); err != nil {
		return a, err
	}
	if a.Pass, err = LatestPass(ctx, pool, u.ID); err != nil {
		return a, err
	}
	liveSub := a.Sub
	if a.Sub == nil {
		if a.Sub, err = LatestSubscription(ctx, pool, u.ID); err != nil {
			return a, err
		}
	}
	if liveSub == nil && a.Pass != nil && a.Pass.Active(at) {
		a.PassActive = true
		a.Period = a.Pass.Period()
		a.Plan = a.Pass.PlanInfo()
		a.Limits = LimitsAtWithPass(u, nil, a.Pass, at)
	} else {
		a.Period = a.Sub.Period(at)
		a.Plan = a.Sub.PlanFor(a.Period.Start)
		a.Limits = LimitsAtWithPass(u, liveSub, a.Pass, at)
	}
	if a.Usage, err = LoadUsage(ctx, pool, u.ID, a.Plan, a.Period); err != nil {
		return a, err
	}
	if a.PassActive {
		a.Usage.OverageGB = 0
		a.Usage.OverageCents = 0
	}
	if a.Hours, err = PeriodHours(ctx, pool, u.ID, a.Period); err != nil {
		return a, err
	}
	if a.Place, err = WaitlistPlace(ctx, pool, u.ID); err != nil {
		return a, err
	}
	if a.Sub != nil {
		rows, err := pool.Query(ctx, "select period_start, egress_gb::bigint, cents, coalesce(sent_ref, ''), created_at from overage_charges where subscription_id = $1 order by period_start desc limit 6", a.Sub.ID)
		if err != nil {
			return a, err
		}
		defer rows.Close()
		for rows.Next() {
			var o OverageRow
			if err := rows.Scan(&o.PeriodStart, &o.EgressGB, &o.Cents, &o.SentRef, &o.CreatedAt); err != nil {
				return a, err
			}
			a.Overage = append(a.Overage, o)
		}
		return a, rows.Err()
	}
	return a, nil
}

func fmtT(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// WriteTo prints the account as a two-column table.
func (a Account) WriteTo(w io.Writer) (int64, error) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	row := func(k, v string) { _, _ = fmt.Fprintf(tw, "%s\t%s\n", k, v) }
	row("handle", a.Handle)
	row("billing", a.Status)
	row("has_card", fmt.Sprint(a.HasCard))
	row("polar customer", orDash(a.Customer))
	if a.Sub == nil {
		row("subscription", "- (no plan chosen)")
	} else {
		row("subscription", fmt.Sprintf("%s %s %s (%s, %d cents, %d seat(s))", a.Sub.ID, a.Sub.Plan, a.Sub.Status, a.Sub.Interval(), a.Sub.CurrentPriceCents(), a.Sub.Seats))
		row("  next billed", fmtT(a.Sub.NextBilledAt))
		row("  trial ends", fmtT(a.Sub.TrialEnd))
		row("  cancels at", fmtT(a.Sub.CancelAt))
		if a.Sub.ScheduledPlan != nil || a.Sub.ScheduledInterval != nil {
			sp := a.Sub.Plan
			if a.Sub.ScheduledPlan != nil {
				sp = *a.Sub.ScheduledPlan
			}
			si := a.Sub.Interval()
			if a.Sub.ScheduledInterval != nil {
				si = *a.Sub.ScheduledInterval
			}
			row("  scheduled plan", fmt.Sprintf("%s (%s)", sp, si))
		}
		row("  overage charged for", fmtT(a.Sub.OverageChargedFor))
	}
	if a.Pass != nil {
		at := a.At
		if at.IsZero() {
			at = time.Now()
		}
		state := "ended"
		if a.Pass.Active(at) {
			state = fmt.Sprintf("active, %dd left", a.Pass.DaysLeft(at))
		}
		line := fmt.Sprintf("%s %s (%d seat(s), %s to %s, via %s)", a.Pass.Plan, state, a.Pass.Seats, a.Pass.StartsAt.UTC().Format("2006-01-02"), a.Pass.EndsAt.UTC().Format("2006-01-02"), orDash(a.Pass.GrantedBy))
		if a.Pass.Note != "" {
			line += " — " + a.Pass.Note
		}
		row("pass", line)
	}
	row("past due since", fmtT(a.PastDueSince))
	row("suspended", fmtT(a.SuspendedAt))
	// Each row says what the plan actually sells: a plan with a host and
	// no fleet memory has no figures to print against, and one that sold
	// both would print both.
	if !a.Plan.SellsFleetMemory() {
		row("limits", fmt.Sprintf("%d projects, xl %d, %s of their own; no memory, disk or egress limit from the plan", a.Limits.Projects, a.Limits.XL, HostsPhrase(a.Limits.Hosts)))
	} else {
		row("limits", fmt.Sprintf("%d projects, xl %d, %d GB running, %d GB disk, %d GB egress, %s of their own", a.Limits.Projects, a.Limits.XL, a.Limits.MemoryGB, a.Limits.DiskGB, a.Limits.EgressGB, HostsPhrase(a.Limits.Hosts)))
	}
	if a.Place != nil {
		row("waitlist", fmt.Sprintf("position %d, joined %s, invited %s, hold until %s", a.Place.Position, a.Place.JoinedAt.UTC().Format(time.RFC3339), fmtT(a.Place.InvitedAt), fmtT(a.Place.HoldUntil)))
	}
	row("period", a.Period.Start.Format(time.RFC3339)+" to "+a.Period.End.Format(time.RFC3339))
	slugs := make([]string, 0, len(a.Usage.Running))
	for _, p := range a.Usage.Running {
		slugs = append(slugs, p.Slug+" ("+p.Class+")")
	}
	if a.Plan.SellsFleetMemory() {
		row("  running memory", fmt.Sprintf("%d of %d GB: %s", a.Usage.RunningGB, a.Plan.MemoryGB, orDash(strings.Join(slugs, ", "))))
	} else {
		// The plan caps none of this; it is what the account holds on its
		// own host (DECISIONS I-1364).
		row("  running memory", fmt.Sprintf("%d GB, no plan limit: %s", a.Usage.RunningGB, orDash(strings.Join(slugs, ", "))))
	}
	if a.Plan.DiskGB > 0 {
		row("  disk held", fmt.Sprintf("%s of %d GB over %d project(s)", fmtGB(a.Usage.DiskHeldBytes), a.Plan.DiskGB, a.Usage.Projects))
	} else {
		row("  disk held", fmt.Sprintf("%s GB over %d project(s), no plan limit", fmtGB(a.Usage.DiskHeldBytes), a.Usage.Projects))
	}
	for _, c := range []string{"tiny", "small", "large", "xl"} {
		if secs := a.Hours[c]; secs > 0 {
			row("  hours "+c, fmt.Sprintf("%.1f", float64(secs)/3600))
		}
	}
	if a.Plan.EgressMetered() {
		if a.PassActive {
			row("  egress", fmt.Sprintf("%.2f GB of %d GB included; hard stop at %d GB (1x, pass)", float64(a.Usage.EgressBytes)/(1<<30), a.Plan.EgressGB, a.Plan.EgressGB))
			row("  overage", "none (pass)")
		} else {
			row("  egress", fmt.Sprintf("%.2f GB of %d GB included; hard stop at %d GB", float64(a.Usage.EgressBytes)/(1<<30), a.Plan.EgressGB, a.Plan.EgressHardStopBytes()>>30))
			row("  overage", fmt.Sprintf("ceil(%.2f - %d) = %d GB x %d cents = %d cents", float64(a.Usage.EgressBytes)/(1<<30), a.Plan.EgressGB, a.Usage.OverageGB, OveragePerGBCents, a.Usage.OverageCents))
		}
	} else {
		row("  egress", fmt.Sprintf("%.2f GB; not metered on the %s plan (it leaves the user's own network)", float64(a.Usage.EgressBytes)/(1<<30), a.Plan.Name))
		row("  overage", "none: the plan meters no egress")
	}
	for i, o := range a.Overage {
		k := ""
		if i == 0 {
			k = "overage lines"
		}
		row(k, fmt.Sprintf("%s: %d GB, %d cents, sent %s", o.PeriodStart.UTC().Format("2006-01-02"), o.EgressGB, o.Cents, orDash(o.SentRef)))
	}
	return 0, tw.Flush()
}
