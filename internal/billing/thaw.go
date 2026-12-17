package billing

import (
	"context"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// LockPlanMemory serialises the decisions that put a machine into the
// plan's memory for one account (DECISIONS I-1934): a start and a thaw
// each take it in their transaction before they count, so two of them at
// once on a plan with room for one cannot both pass. It holds until the
// transaction ends.
func LockPlanMemory(ctx context.Context, tx db.Tx, userID uuid.UUID) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended('repose-plan-memory:' || $1::text, 0))", userID.String())
	return err
}

// Thaw is the plan-memory gate of a frozen machine's wake (DECISIONS
// I-1934). A frozen machine holds none of the plan's memory, so waking it
// asks for its class's memory as a start does, and is refused with the
// start's plan_limit sentence when the plan has no room. A machine that is
// awake, paused, or whose tier is unknown already counts, and passes.
//
// A thaw that passes claims the memory before it returns: the row stops
// reading frozen (resting_tier null, resting_tier_at now), so a second
// thaw or a start that takes the lock next counts this machine. A wake
// that then fails leaves the machine counted until its next resting
// sample says frozen again, which is the safe side.
//
// Only the memory question is asked. A past_due account's machines keep
// running (billing.md, day 0) and a frozen machine is a running one; a
// machine on a host the account owns, an exempt account, a plan that
// sells no fleet memory and an account with no live plan pass, as their
// machines hold no plan memory to run out of.
func (g *Gate) Thaw(ctx context.Context, projectID uuid.UUID) error {
	return g.ThawWith(ctx, projectID, nil)
}

// ThawWith is Thaw plus an optional callback run inside the LockPlanMemory
// transaction once the gate admits the wake (DECISIONS I-2587). Used by
// ops.Engine.Wake to enqueue KindWake atomically under LockPlanMemory so a
// waking machine with an in-flight KindFreeze op immediately counts toward
// plan memory again with zero race window.
func (g *Gate) ThawWith(ctx context.Context, projectID uuid.UUID, onAdmit func(tx db.Tx) error) error {
	if g == nil || g.pool == nil {
		return nil
	}
	var frozen, freezing bool
	var userID uuid.UUID
	err := g.pool.QueryRow(ctx, "select user_id, "+FrozenSQL+", "+FreezingSQL+" from projects p where id = $1", projectID).Scan(&userID, &frozen, &freezing)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !frozen && !freezing {
		if onAdmit == nil {
			return nil
		}
		return db.InTx(ctx, g.pool, onAdmit)
	}
	tx, err := g.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockPlanMemory(ctx, tx, userID); err != nil {
		return err
	}
	// Read again under the lock: another thaw of this machine may have
	// claimed it meanwhile, and it then counts already.
	var class string
	if err := tx.QueryRow(ctx, "select class, "+FrozenSQL+", "+FreezingSQL+" from projects p where id = $1", projectID).Scan(&class, &frozen, &freezing); err != nil {
		return err
	}
	if frozen || freezing {
		u, err := store.GetUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		r, err := g.thawRefusal(ctx, tx, u, projectID, class)
		if err != nil {
			return err
		}
		if r != nil {
			g.refused(u, r)
			return r
		}
		if frozen {
			if _, err := tx.Exec(ctx, "update projects set resting_tier = null, resting_tier_at = now() where id = $1", projectID); err != nil {
				return err
			}
		}
	}
	if onAdmit != nil {
		if err := onAdmit(tx); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// thawRefusal is Thaw's question, inside its lock.
func (g *Gate) thawRefusal(ctx context.Context, q store.Querier, u *store.User, projectID uuid.UUID, class string) (*Refusal, error) {
	if u.BillingStatus == "exempt" || !g.Enforce {
		return nil, nil
	}
	if own, err := OnOwnHost(ctx, q, projectID); err != nil || own {
		return nil, err
	}
	now := g.Now()
	url := g.cfg.BillingURL()
	var plan Plan
	isPass := false
	isTrial := false
	sub, err := LiveSubscription(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	switch {
	case sub != nil && g.Enabled:
		plan = sub.PlanFor(sub.Period(now).Start)
	default:
		pass, err := ActivePass(ctx, q, u.ID, now)
		if err != nil {
			return nil, err
		}
		if pass == nil {
			// Refuse waking a frozen fleet machine after a hosted pass has
			// expired (before the dunning tick finishes stopping it).
			if latest, err := LatestPass(ctx, q, u.ID); err != nil {
				return nil, err
			} else if latest != nil && latest.Ended(now) {
				return &Refusal{Reason: ReasonSubscriptionRequired, Message: PassNeedsPlanMessage(latest, url), Detail: map[string]any{"reason": ReasonSubscriptionRequired}}, nil
			}
			return nil, nil
		}
		plan = pass.EffectivePlan()
		isPass = true
		isTrial = pass.IsCloudTrial()
	}
	if !plan.SellsFleetMemory() {
		if fleet, err := OnFleetHost(ctx, q, projectID); err != nil {
			return nil, err
		} else if fleet {
			return g.HostedRefusal(plan.ID), nil
		}
		return nil, nil
	}
	return memoryRefusal(ctx, q, u.ID, plan, class, projectID, isPass, isTrial, url)
}
