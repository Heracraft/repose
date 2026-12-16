package resting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// DefaultFrozenRetentionDays is how long a fleet machine may stay frozen
// before repose snapshots its disk and stops it to reclaim its encrypted
// memory save volume (frz-rst-*) on the host thin pool (DECISIONS I-2582).
const DefaultFrozenRetentionDays = 14

// frozenExpireBatch caps how many expired frozen machines one sweep tick
// enqueues so a large wave never floods hostd snapshot uploads.
const frozenExpireBatch = 10

// frozenExpireRetryBackoff avoids looping on a broken stop every minute.
const frozenExpireRetryBackoff = time.Hour

// FrozenExpirer stops fleet machines that have remained frozen longer
// than Retention (default 14 days), taking a disk snapshot and discarding
// the encrypted rest save without thawing (DECISIONS I-2582).
type FrozenExpirer struct {
	Pool      *db.Pool
	Engine    *ops.Engine
	Events    *events.Ingest
	Log       *slog.Logger
	Retention time.Duration
}

// Run finds fleet machines frozen longer than Retention and enqueues a
// snapshot-and-stop op (PlanStopFrozen with discard_rest_save=true) for
// up to frozenExpireBatch of them. Returns how many stops were enqueued.
func (f *FrozenExpirer) Run(ctx context.Context, now time.Time) (int, error) {
	if f == nil || f.Pool == nil || f.Engine == nil || f.Retention <= 0 {
		return 0, nil
	}
	cutoff := now.Add(-f.Retention)
	retryAfter := now.Add(-frozenExpireRetryBackoff)
	rows, err := f.Pool.Query(ctx, `
		select p.id
		  from projects p
		  join hosts h on h.id = p.host_id
		 where p.destroyed_at is null
		   and p.state = 'running'
		   and h.owner_account_id is null
		   and h.state = 'ready'
		   and p.resting_since is not null
		   and p.resting_tier = 'frozen'
		   and p.resting_tier_at >= p.resting_since
		   and p.resting_tier_at <= $1
		   and not exists (
		         select 1 from ops o
		          where o.project_id = p.id
		            and o.state in ('pending', 'running')
		       )
		   and not exists (
		         select 1 from ops o
		          where o.project_id = p.id
		            and o.kind = 'stop'
		            and o.state = 'error'
		            and o.finished_at is not null
		            and o.finished_at > $2
		       )
		 order by p.resting_tier_at asc
		 limit $3`, cutoff, retryAfter, frozenExpireBatch)
	if err != nil {
		return 0, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	stopped := 0
	for _, id := range ids {
		enqueued, err := f.expireOne(ctx, id, now, cutoff)
		if err != nil {
			if f.Log != nil {
				f.Log.Warn("frozen retention stop failed", "event", "frozen_expire_fail", "project_id", id.String(), "err", err.Error())
			}
			continue
		}
		if enqueued {
			stopped++
		}
	}
	if stopped > 0 {
		f.Engine.Kick()
	}
	return stopped, nil
}

func (f *FrozenExpirer) expireOne(ctx context.Context, projectID uuid.UUID, now, cutoff time.Time) (bool, error) {
	var slug string
	var enqueued bool
	err := db.InTx(ctx, f.Pool, func(tx db.Tx) error {
		p, err := store.GetProjectForUpdate(ctx, tx, projectID)
		if err != nil {
			return err
		}
		if p.State != "running" || p.DestroyedAt != nil || p.RestingSince == nil || p.RestingTier == nil || *p.RestingTier != "frozen" || p.RestingTierAt == nil {
			return nil
		}
		if p.RestingTierAt.Before(*p.RestingSince) || p.RestingTierAt.After(cutoff) {
			return nil
		}
		slug = p.Slug
		days := max(1, int(f.Retention/(24*time.Hour)))
		opID, err := f.Engine.Enqueue(ctx, tx, ops.NewOp{
			Kind:      ops.KindStop,
			ProjectID: &projectID,
			Params: map[string]any{
				"snapshot":          true,
				"discard_rest_save": true,
				"reason":            "frozen_expired",
			},
			Phases: ops.PlanStopFrozen(),
		}, false)
		if err != nil {
			if errors.Is(err, ops.ErrOpInProgress) {
				return nil
			}
			return err
		}
		if _, err := store.Audit(ctx, tx, "system", "project_stop", projectID.String(), map[string]any{
			"op_id":          opID.String(),
			"reason":         "frozen_expired",
			"retention_days": days,
		}); err != nil {
			return err
		}
		enqueued = true
		return nil
	})
	if err != nil || !enqueued {
		return false, err
	}
	if f.Events != nil {
		days := max(1, int(f.Retention/(24*time.Hour)))
		summary := fmt.Sprintf("repose stopped %s after %d days frozen and saved a disk snapshot. Start it anytime to pick up from disk.", slug, days)
		if _, _, err := f.Events.Insert(ctx, events.Incoming{
			ProjectID: projectID,
			TS:        now,
			Kind:      "frozen_expired",
			Summary:   summary,
			Source:    "api",
		}); err != nil && f.Log != nil {
			f.Log.Warn("frozen_expired event not written", "event", "frozen_expire_event_fail", "project_id", projectID.String(), "err", err.Error())
		}
	}
	if f.Log != nil {
		f.Log.Info("enqueued snapshot-and-stop for expired frozen machine", "event", "frozen_expired", "project_id", projectID.String())
	}
	return true, nil
}
