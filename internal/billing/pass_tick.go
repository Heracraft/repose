package billing

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/obs"
)

// PassTickResult is what one run of the hosted pass lifecycle jobs did.
type PassTickResult struct {
	Warned []uuid.UUID
	Ended  []Stopped
	Failed int
}

// passes runs the hosted pass lifecycle jobs on the dunning tick (DECISIONS
// I-2112): warn at 3 days and 1 day before ends_at (at most two emails), then
// snapshot and stop running machines when ends_at passes and mark closed_at.
func (d *Dunning) passes(ctx context.Context, now time.Time) PassTickResult {
	var res PassTickResult
	fail := func(step string, id uuid.UUID, err error) {
		res.Failed++
		d.log.Error("hosted pass step failed", "event", "pass_tick_fail", "step", step, "id", id.String(), "err", err.Error())
	}
	if !d.Enforce {
		return res
	}
	noPlan := `u.billing_status <> 'exempt' and u.deleted_at is null
		and not exists (select 1 from subscriptions s where s.user_id = u.id and s.status in ('trialing', 'active', 'past_due'))`

	// Warn: 3 days and 1 day before ends_at for invite passes (I-2112), and
	// 2 days (Day 5) and 1 day (Day 6) before ends_at for 7-day cardless cloud
	// trials (I-2362), at most two emails per pass.
	type warnRow struct {
		passID uuid.UUID
		userID uuid.UUID
		plan   string
		kind   string
		starts time.Time
		ends   time.Time
	}
	rows, err := d.pool.Query(ctx, `select up.id, up.user_id, up.plan, up.kind, up.starts_at, up.ends_at
		from user_passes up join users u on u.id = up.user_id
		where up.closed_at is null and up.ends_at > $1 and up.ends_at <= $2 and `+noPlan+`
		order by up.ends_at`, now, now.Add(PassWarnWindow))
	var warns []warnRow
	if err != nil {
		fail("warn", uuid.Nil, err)
	} else {
		warns, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (warnRow, error) {
			var x warnRow
			return x, r.Scan(&x.passID, &x.userID, &x.plan, &x.kind, &x.starts, &x.ends)
		})
		if err != nil {
			fail("warn", uuid.Nil, err)
		}
	}
	for _, w := range warns {
		isTrial := w.kind == PassKindCloudTrial
		if isTrial && w.ends.Sub(now) > CloudTrialWarnWindow {
			continue
		}
		want := 1
		if w.ends.Sub(now) <= 24*time.Hour {
			want = 2
		}
		n, err := accountEventCount(ctx, d.pool, w.userID, KindPassEnding, w.starts)
		if err != nil {
			fail("warn", w.userID, err)
			continue
		}
		if n >= want {
			continue
		}
		plan, _ := IsHostedPlan(w.plan)
		amount := d.passRenewalPrice(ctx, w.userID, plan)
		if _, err := events.InsertAccount(ctx, d.pool, w.userID, now, KindPassEnding, PassEndingPayload{
			Plan:        plan.ID,
			Trial:       isTrial,
			AmountCents: amount,
			EndsAt:      w.ends.UTC(),
		}); err != nil {
			fail("warn", w.userID, err)
			continue
		}
		res.Warned = append(res.Warned, w.userID)
	}

	// End: stop running machines with a snapshot; delete nothing; one email.
	// If the account already chose a paid plan, just mark closed_at.
	type endRow struct {
		passID uuid.UUID
		userID uuid.UUID
		handle string
		plan   string
		kind   string
		starts time.Time
		ends   time.Time
	}
	rows, err = d.pool.Query(ctx, `select up.id, up.user_id, u.handle, up.plan, up.kind, up.starts_at, up.ends_at
		from user_passes up join users u on u.id = up.user_id
		where up.closed_at is null and up.ends_at <= $1 and u.billing_status <> 'exempt' and u.deleted_at is null
		order by up.ends_at`, now)
	var ended []endRow
	if err != nil {
		fail("end", uuid.Nil, err)
	} else {
		ended, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (endRow, error) {
			var x endRow
			return x, r.Scan(&x.passID, &x.userID, &x.handle, &x.plan, &x.kind, &x.starts, &x.ends)
		})
		if err != nil {
			fail("end", uuid.Nil, err)
		}
	}
	for _, a := range ended {
		st, done, err := d.endPass(ctx, a.passID, a.userID, a.handle, a.plan, a.kind == PassKindCloudTrial, a.starts, a.ends, now)
		if err != nil {
			fail("end", a.userID, err)
			continue
		}
		if done && st != nil {
			res.Ended = append(res.Ended, *st)
		}
	}
	return res
}

func (d *Dunning) passRenewalPrice(ctx context.Context, userID uuid.UUID, plan Plan) int64 {
	if plan.HasIntro() && d.cfg.DiscountIntro != "" {
		ever, err := EverSubscribed(ctx, d.pool, userID)
		if err == nil && !ever {
			taken, err := IntroTaken(ctx, d.pool)
			if err == nil && (plan.IntroLimit == 0 || taken < plan.IntroLimit) {
				return plan.IntroCents
			}
		}
	}
	return plan.PriceCents
}

func (d *Dunning) endPass(ctx context.Context, passID, userID uuid.UUID, handle, planID string, isTrial bool, starts, ends, now time.Time) (*Stopped, bool, error) {
	sub, err := LiveSubscription(ctx, d.pool, userID)
	if err != nil {
		return nil, false, err
	}
	var st *Stopped
	if sub == nil {
		u, err := store.GetUser(ctx, d.pool, userID)
		if err != nil {
			return nil, false, err
		}
		// Leave own-host machines running whenever the gate would still let
		// them start (Own hardware trial unused or still running, I-1814).
		// Stop them too if the Own hardware trial already ended (stop.go
		// invariant).
		fleetOnly := !OwnTrialOf(u).Ended(now)
		stopped, err := stopUserMachinesOn(ctx, d.pool, d.stop, d.m, d.log, userID, StopReasonPass, fleetOnly)
		if err != nil {
			return nil, false, err
		}
		st = &Stopped{UserID: userID, Handle: handle, Projects: stopped}
		var left int
		leftSQL := `select count(*) from projects p where p.user_id = $1 and p.destroyed_at is null and (p.state in ('running', 'starting') or `+ComesBackSQL+`)
			and not exists (select 1 from ops o where o.project_id = p.id and o.kind = 'stop' and o.state in ('pending', 'running'))`
		if fleetOnly {
			leftSQL += ` and (p.host_id is null or not exists (select 1 from hosts h where h.id = p.host_id and h.owner_account_id = $1))`
		}
		if err := d.pool.QueryRow(ctx, leftSQL, userID).Scan(&left); err != nil {
			return st, false, err
		}
		if left > 0 {
			return st, false, nil
		}
		n, err := accountEventCount(ctx, d.pool, userID, KindPassEnded, starts)
		if err != nil {
			return st, false, err
		}
		if n == 0 {
			plan, _ := IsHostedPlan(planID)
			ret := ends.UTC().Add(RetentionDays * 24 * time.Hour)
			if _, err := events.InsertAccount(ctx, d.pool, userID, now, KindPassEnded, PassEndingPayload{
				Plan:           plan.ID,
				Trial:          isTrial,
				AmountCents:    d.passRenewalPrice(ctx, userID, plan),
				EndsAt:         ends.UTC(),
				RetentionUntil: &ret,
				Stopped:        len(stopped),
			}); err != nil {
				return st, false, err
			}
		}
		d.log.Info("hosted pass ended", "event", obs.EventBillingStopped, "user_id", userID.String(), "projects", len(stopped), "reason", StopReasonPass)
	}
	if _, err := d.pool.Exec(ctx, "update user_passes set closed_at = $2 where id = $1 and closed_at is null", passID, now); err != nil {
		return st, false, err
	}
	return st, true, nil
}
