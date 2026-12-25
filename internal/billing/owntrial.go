package billing

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/obs"
)

// The Own hardware trial's jobs on the dunning tick (DECISIONS I-1814,
// I-1816): start the trial of an account whose host has joined, warn
// before it ends, act on its end, and take back the address of a lapsed
// account's long-offline host. Every one is idempotent and goes account
// by account: one account's error is logged and the next goes on.

// Account kinds of the Own hardware trial (account emails, I-291).
const (
	// KindOwnTrialEnding is the warning, three days and one day before
	// the end: at most two (ENG-282's spirit of few messages).
	KindOwnTrialEnding = "own_trial_ending"
	// KindOwnTrialEnded is the end, once, with what stopped.
	KindOwnTrialEnded = "own_trial_ended"
)

// OwnTrialEndingPayload is own_trial_ending's and own_trial_ended's
// summary: when the trial ends or ended, the plan, and its price.
type OwnTrialEndingPayload struct {
	Plan        string    `json:"plan"`
	AmountCents int64     `json:"amount_cents"`
	EndsAt      time.Time `json:"ends_at"`
	// Stopped is how many running machines the end stopped (ended only).
	Stopped int `json:"stopped,omitempty"`
}

// OwnTrialResult is what one run of the jobs did.
type OwnTrialResult struct {
	Started  []uuid.UUID
	Warned   []uuid.UUID
	Ended    []Stopped
	Released []uuid.UUID // hosts whose address was taken back
	Failed   int         // accounts or hosts whose step failed, logged
}

func (d *Dunning) ownTrials(ctx context.Context, now time.Time) OwnTrialResult {
	var res OwnTrialResult
	fail := func(step string, id uuid.UUID, err error) {
		res.Failed++
		d.log.Error("own-hardware trial step failed", "event", "own_trial_fail", "step", step, "id", id.String(), "err", err.Error())
	}
	if !d.Enforce {
		return res
	}
	noPlan := `billing_status <> 'exempt' and deleted_at is null
		and not exists (select 1 from subscriptions s where s.user_id = users.id and s.status in ('trialing', 'active', 'past_due'))`
	noPassAt := func(param string) string {
		return ` and not exists (select 1 from user_passes up where up.user_id = users.id and up.closed_at is null and up.ends_at > ` + param + `)`
	}

	// Start: a host of the account's has joined (cr-free P3-1), and no
	// machine has asked the gate yet (it starts the trial too).
	ids, err := d.ids(ctx, `select id from users where own_trial_ends_at is null and `+noPlan+noPassAt("$1")+`
		and exists (select 1 from hosts h where h.owner_account_id = users.id and h.registered_at is not null and h.state not in ('retired', 'lost'))`, now)
	if err != nil {
		fail("start", uuid.Nil, err)
	}
	for _, id := range ids {
		if _, err := StartOwnTrial(ctx, d.pool, id, now); err != nil {
			fail("start", id, err)
			continue
		}
		res.Started = append(res.Started, id)
	}

	// Warn: three days and one day before the end, two at most.
	type due struct {
		id   uuid.UUID
		ends time.Time
	}
	rows, err := d.pool.Query(ctx, `select id, own_trial_ends_at from users where own_trial_ends_at > $1 and own_trial_ends_at <= $2
		and own_trial_closed_at is null and `+noPlan+noPassAt("$1"), now, now.Add(3*24*time.Hour))
	var warn []due
	if err != nil {
		fail("warn", uuid.Nil, err)
	} else {
		warn, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
			var x due
			return x, r.Scan(&x.id, &x.ends)
		})
		if err != nil {
			fail("warn", uuid.Nil, err)
		}
	}
	for _, a := range warn {
		want := 1
		if a.ends.Sub(now) <= 24*time.Hour {
			want = 2
		}
		n, err := accountEventCount(ctx, d.pool, a.id, KindOwnTrialEnding, a.ends.Add(-OwnTrialDays*24*time.Hour))
		if err != nil {
			fail("warn", a.id, err)
			continue
		}
		if n >= want {
			continue
		}
		if _, err := events.InsertAccount(ctx, d.pool, a.id, now, KindOwnTrialEnding, ownTrialPayload(a.ends, 0)); err != nil {
			fail("warn", a.id, err)
			continue
		}
		res.Warned = append(res.Warned, a.id)
	}

	// End: stop the running machines with a snapshot, as day 3 does;
	// delete nothing; one email. An account that chose a plan by then is
	// only marked.
	type ended struct {
		id     uuid.UUID
		handle string
		ends   time.Time
	}
	rows, err = d.pool.Query(ctx, `select id, handle, own_trial_ends_at from users where own_trial_ends_at <= $1 and own_trial_closed_at is null
		and billing_status <> 'exempt' and deleted_at is null order by own_trial_ends_at`, now)
	var over []ended
	if err != nil {
		fail("end", uuid.Nil, err)
	} else {
		over, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ended, error) {
			var x ended
			return x, r.Scan(&x.id, &x.handle, &x.ends)
		})
		if err != nil {
			fail("end", uuid.Nil, err)
		}
	}
	for _, a := range over {
		st, done, err := d.endOwnTrial(ctx, a.id, a.handle, a.ends, now)
		if err != nil {
			fail("end", a.id, err)
			continue
		}
		if done && st != nil {
			res.Ended = append(res.Ended, *st)
		}
	}

	// Release: a host of an account with no plan and no trial left,
	// offline LapsedHostDays, with no live machine on it, is marked
	// removed so its address goes back to the pool (cr-free P1-1). Its
	// row, its snapshots and the account's machines elsewhere stay; the
	// box comes back with `repose host add NAME`, which takes the row
	// back with new addresses.
	hrows, err := d.pool.Query(ctx, `update hosts h set state = 'retired', draining = true,
		    cert_serial = null, prev_cert_serial = null, join_token_hash = null, running_guests = 0
		  where h.owner_account_id is not null and h.state not in ('retired', 'lost')
		    and coalesce(h.last_heartbeat_at, h.registered_at, h.created_at) < $1
		    and not exists (select 1 from projects p where p.host_id = h.id and p.destroyed_at is null)
		    and exists (select 1 from users where users.id = h.owner_account_id and `+noPlan+noPassAt("$2")+`
		                and (own_trial_ends_at is null or own_trial_ends_at <= $2))
		returning h.id`, now.Add(-LapsedHostDays*24*time.Hour), now)
	if err != nil {
		fail("release", uuid.Nil, err)
	} else {
		released, err := pgx.CollectRows(hrows, pgx.RowTo[uuid.UUID])
		if err != nil {
			fail("release", uuid.Nil, err)
		}
		for _, id := range released {
			d.log.Info("host of a lapsed account removed after 30 days offline", "event", "host_lapsed", "host_id", id.String())
		}
		if len(released) > 0 {
			if err := hostmgr.NotifyPeers(ctx, d.pool); err != nil {
				fail("release_notify", uuid.Nil, err)
			}
		}
		res.Released = released
	}
	return res
}

// ids runs a query of one uuid column.
func (d *Dunning) ids(ctx context.Context, sql string, args ...any) ([]uuid.UUID, error) {
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// ownTrialPayload is own_trial_ending's and own_trial_ended's summary.
func ownTrialPayload(ends time.Time, stopped int) OwnTrialEndingPayload {
	p := OwnTrialEndingPayload{Plan: Own.ID, AmountCents: Own.PriceCents, EndsAt: ends.UTC(), Stopped: stopped}
	if plan, ok := OwnPlan(); ok {
		p.Plan, p.AmountCents = plan.ID, plan.PriceCents
	}
	return p
}

// endOwnTrial acts on one ended trial. done is false while a machine is
// still running without a stop on its way (an op in progress), so the
// next tick takes it; own_trial_closed_at is set once done.
func (d *Dunning) endOwnTrial(ctx context.Context, userID uuid.UUID, handle string, ends, now time.Time) (*Stopped, bool, error) {
	sub, err := LiveSubscription(ctx, d.pool, userID)
	if err != nil {
		return nil, false, err
	}
	pass, err := ActivePass(ctx, d.pool, userID, now)
	if err != nil {
		return nil, false, err
	}
	var st *Stopped
	if sub == nil && pass == nil {
		stopped, err := stopUserMachines(ctx, d.pool, d.stop, d.m, d.log, userID, StopReasonOwnTrial)
		if err != nil {
			return nil, false, err
		}
		st = &Stopped{UserID: userID, Handle: handle, Projects: stopped}
		var left int
		if err := d.pool.QueryRow(ctx, `select count(*) from projects p where p.user_id = $1 and p.destroyed_at is null and (p.state in ('running', 'starting') or `+ComesBackSQL+`)
			and not exists (select 1 from ops o where o.project_id = p.id and o.kind = 'stop' and o.state in ('pending', 'running'))`, userID).Scan(&left); err != nil {
			return st, false, err
		}
		if left > 0 {
			return st, false, nil
		}
		n, err := accountEventCount(ctx, d.pool, userID, KindOwnTrialEnded, ends.Add(-OwnTrialDays*24*time.Hour))
		if err != nil {
			return st, false, err
		}
		if n == 0 {
			if _, err := events.InsertAccount(ctx, d.pool, userID, now, KindOwnTrialEnded, ownTrialPayload(ends, len(stopped))); err != nil {
				return st, false, err
			}
		}
		d.log.Info("own-hardware trial ended", "event", obs.EventBillingStopped, "user_id", userID.String(), "projects", len(stopped), "reason", StopReasonOwnTrial)
	}
	if _, err := d.pool.Exec(ctx, "update users set own_trial_closed_at = $2 where id = $1 and own_trial_closed_at is null", userID, now); err != nil {
		return st, false, err
	}
	return st, true, nil
}
