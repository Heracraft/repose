package snapshots

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

const (
	// DefaultScheduleInterval is how often the active off-site snapshot
	// scheduler evaluates running projects (DECISIONS I-3047).
	DefaultScheduleInterval = 15 * time.Minute
	// ActiveSnapshotCap is the maximum time an active off-site machine runs
	// without a new scheduled snapshot checkpoint (DECISIONS I-3047).
	ActiveSnapshotCap = 4 * time.Hour
	// QuietFlushRestMin is how long a machine must have been resting after
	// recent activity before a quiet-flush snapshot runs (DECISIONS I-3047).
	QuietFlushRestMin = 10 * time.Minute
	// QuietFlushMinGap is the minimum interval since the baseline before a
	// quiet-flush snapshot runs, avoiding rapid snapshot churn on short bursts.
	QuietFlushMinGap = 1 * time.Hour
	// ActivityCPUNsPerSample matches resting.CPUNsPerSample (15s CPU in a
	// 1-minute sample; pinned against resting.CPUNsPerSample in app tests to
	// avoid a snapshots -> resting -> idle -> billing -> hostmgr -> snapshots
	// import cycle).
	ActivityCPUNsPerSample = 15_000_000_000
	// ActivityDiskDeltaBytes is the minimum disk_used change since the baseline
	// that counts as activity even when SSH/tmux/agent/CPU samples are quiet.
	ActivityDiskDeltaBytes = 4 << 20 // 4 MiB
	// scheduledFailBackoff prevents retrying a failing scheduled snapshot every
	// 15 minutes and flooding notifications.
	scheduledFailBackoff = 1 * time.Hour
)

// UsedSampleSQL matches idle.UsedSQL (pinned against idle.UsedSQL in app tests
// because idle imports billing -> hostmgr -> snapshots).
const UsedSampleSQL = `(ssh_sessions > 0 or tmux_clients > 0 or not guestd_ok
	or exists (select 1 from jsonb_array_elements(coalesce(agents, '[]'::jsonb)) a
	           where coalesce(a->>'state', '') not in ('idle', 'needs_input')))`

// offSiteHostSQL matches hosts whose snapshots are stored off-site rather than
// on local host disk (DECISIONS I-3047, I-3048): fleet hosts and owned hosts
// with a BYO S3-compatible store attached.
const offSiteHostSQL = `(h.owner_account_id is null or h.snapshot_store_id is not null)`

// Scheduler drives activity-aware off-site snapshots for running projects
// (DECISIONS I-3047): one clock per project, capping active drift at 4 hours
// and flushing work 10 minutes into rest (minimum 1 hour since the last
// snapshot or unchanged check), while skipping idle/continuously resting
// machines and local-only owned hosts.
type Scheduler struct {
	pool   *db.Pool
	engine *ops.Engine
	log    *slog.Logger
	Now    func() time.Time
}

// NewScheduler builds an active off-site snapshot scheduler.
func NewScheduler(pool *db.Pool, engine *ops.Engine, log *slog.Logger) *Scheduler {
	if log == nil {
		log = obs.NewLogger(obs.LogOptions{Component: obs.ComponentAPI, Writer: io.Discard})
	}
	return &Scheduler{
		pool:   pool,
		engine: engine,
		log:    log.With("component", "api"),
		Now:    time.Now,
	}
}

// Run evaluates eligible projects every `every` under db.LockSnapshotScheduler
// until ctx ends.
func (s *Scheduler) Run(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = DefaultScheduleInterval
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		release, ok, err := db.TryLock(ctx, s.pool, db.LockSnapshotScheduler)
		if err == nil && ok {
			if _, err := s.Once(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("snapshot scheduler", "event", "snapshot_schedule_fail", "err", err.Error())
			}
			release()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type scheduleCandidate struct {
	projectID    uuid.UUID
	hostID       uuid.UUID
	startedAt    *time.Time
	createdAt    time.Time
	restingSince *time.Time
	lastCheckAt  *time.Time
	lastSnapAt   *time.Time
}

// Once scans running projects on online off-site hosts and enqueues at most
// one scheduled snapshot op per host for projects that had real activity since
// their baseline and hit either the 4-hour active cap or the 10-minute quiet
// flush window. Returns the project IDs for which a snapshot op was enqueued.
func (s *Scheduler) Once(ctx context.Context) ([]uuid.UUID, error) {
	if s == nil || s.pool == nil || s.engine == nil {
		return nil, nil
	}
	now := s.Now()
	failCutoff := now.Add(-scheduledFailBackoff)
	rows, err := s.pool.Query(ctx, `
		select p.id, p.host_id, p.started_at, p.created_at, p.resting_since, p.last_snapshot_check_at,
		       (select max(sn.taken_at) from snapshots sn
		         where sn.project_id = p.id and sn.deleted_at is null and sn.gone_with_host is null) as last_snap_at
		  from projects p
		  join hosts h on h.id = p.host_id
		 where p.state = 'running'
		   and p.destroyed_at is null
		   and not p.host_unreachable
		   and p.guest_id is not null
		   and h.state = 'ready'
		   and `+offSiteHostSQL+`
		   and not exists (
		         select 1 from ops o
		          where o.project_id = p.id
		            and o.state in ('pending', 'running')
		            and o.kind in ('snapshot', 'stop', 'destroy', 'restore', 'move', 'drain')
		       )
		   and not exists (
		         select 1 from ops o
		          where o.project_id = p.id
		            and o.kind = 'snapshot'
		            and o.params->>'reason' = 'scheduled'
		            and o.state = 'error'
		            and o.finished_at is not null
		            and o.finished_at > $1
		       )
		   and not exists (
		         select 1
		           from ops o
		           join projects p2 on p2.id = o.project_id
		          where coalesce(o.host_id, p2.host_id) = h.id
		            and o.kind = 'snapshot'
		            and o.state in ('pending', 'running')
		            and o.params->>'reason' = 'scheduled'
		       )
		 order by coalesce(
		            greatest(
		              (select max(sn.taken_at) from snapshots sn
		                where sn.project_id = p.id and sn.deleted_at is null and sn.gone_with_host is null),
		              p.last_snapshot_check_at,
		              p.started_at
		            ),
		            p.created_at
		          ) asc, p.id asc`, failCutoff)
	if err != nil {
		return nil, err
	}
	var cands []scheduleCandidate
	for rows.Next() {
		var c scheduleCandidate
		if err := rows.Scan(&c.projectID, &c.hostID, &c.startedAt, &c.createdAt, &c.restingSince, &c.lastCheckAt, &c.lastSnapAt); err != nil {
			rows.Close()
			return nil, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	enqueuedHosts := make(map[uuid.UUID]bool)
	var enqueued []uuid.UUID
	for _, c := range cands {
		if enqueuedHosts[c.hostID] {
			continue
		}
		baseline := latestTime(c.lastSnapAt, c.lastCheckAt, c.startedAt)
		if baseline.IsZero() {
			baseline = c.createdAt
		}
		age := now.Sub(baseline)
		activeCapDue := age >= ActiveSnapshotCap
		quietFlushDue := c.restingSince != nil && now.Sub(*c.restingSince) >= QuietFlushRestMin && age >= QuietFlushMinGap
		if !activeCapDue && !quietFlushDue {
			continue
		}
		if c.restingSince != nil && !c.restingSince.After(baseline) {
			// Resting continuously since before the baseline: no new work.
			continue
		}
		active, err := s.hadActivitySince(ctx, c.projectID, baseline, now)
		if err != nil {
			return enqueued, err
		}
		if !active {
			continue
		}

		pid := c.projectID
		var opID uuid.UUID
		err = db.InTx(ctx, s.pool, func(tx db.Tx) error {
			var eerr error
			opID, eerr = s.engine.Enqueue(ctx, tx, ops.NewOp{
				Kind:      ops.KindSnapshot,
				ProjectID: &pid,
				Params:    map[string]any{"reason": "scheduled"},
				Phases:    ops.PlanScheduledSnapshot(),
			}, false)
			return eerr
		})
		if err != nil {
			if errors.Is(err, ops.ErrOpInProgress) {
				continue
			}
			return enqueued, err
		}
		enqueuedHosts[c.hostID] = true
		enqueued = append(enqueued, pid)
		trigger := "active_cap"
		if !activeCapDue {
			trigger = "quiet_flush"
		}
		s.log.Info("scheduled snapshot enqueued", "event", "snapshot_scheduled",
			"project_id", pid.String(), "host_id", c.hostID.String(), "op_id", opID.String(), "trigger", trigger)
	}
	if len(enqueued) > 0 {
		s.engine.Kick()
	}
	return enqueued, nil
}

// hadActivitySince reports whether any meter_samples row for projectID in
// (baseline, now] shows interactive/agent use (idle.UsedSQL), CPU above
// resting.CPUNsPerSample, or a disk_used shift of at least ActivityDiskDeltaBytes.
func (s *Scheduler) hadActivitySince(ctx context.Context, projectID uuid.UUID, baseline, now time.Time) (bool, error) {
	var active bool
	err := s.pool.QueryRow(ctx, `
		with pre as (
			select disk_used
			  from meter_samples
			 where project_id = $1 and ts <= $2 and disk_used > 0
			 order by ts desc
			 limit 1
		), win as (
			select cpu_ns, disk_used,
			       `+UsedSampleSQL+` as used,
			       first_value(disk_used) over (order by ts asc) as first_disk_used
			  from meter_samples
			 where project_id = $1 and ts > $2 and ts <= $5
		)
		select exists (
			select 1 from win
			 where used
			    or cpu_ns > $3
			    or abs(disk_used - first_disk_used) >= $4
			    or (disk_used > 0 and exists (select 1 from pre where abs(win.disk_used - pre.disk_used) >= $4))
		)`,
		projectID, baseline, int64(ActivityCPUNsPerSample), int64(ActivityDiskDeltaBytes), now,
	).Scan(&active)
	return active, err
}

func latestTime(ts ...*time.Time) time.Time {
	var best time.Time
	for _, t := range ts {
		if t != nil && t.After(best) {
			best = *t
		}
	}
	return best
}
