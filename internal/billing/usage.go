package billing

import (
	"context"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
)

// The states that hold a plan's memory (PRICING.md "Memory": running, and
// the ones on the way to running).
const memoryStates = "'running','starting','restoring','creating','building'"

// FrozenSQL is true for a projects row p whose rest is frozen: its memory
// is saved to disk and the host has its RAM back, so it holds none of the
// plan's memory (DECISIONS I-1934). Only a tier its latest resting sample
// set during this rest counts (resting_tier_at at or after
// resting_since); a paused rest, an unknown tier, a tier from an earlier
// rest and a thaw in flight all count as holding memory, which is the
// safe side. Never null (coalesce): "not" of a null would drop a machine
// whose tier is unknown from the count.
const FrozenSQL = "coalesce(p.resting_since is not null and p.resting_tier = 'frozen' and p.resting_tier_at >= p.resting_since, false)"

// FreezingSQL is true for a running project with an open freeze op not
// superseded by an open wake op (DECISIONS I-2587). Like state = 'stopping',
// a freezing machine releases its plan memory slot immediately so another
// machine can open without waiting for the encrypted disk snapshot, while
// Gate.Thaw checks FrozenSQL or FreezingSQL before allowing a wake.
const FreezingSQL = "(p.state = 'running' and exists (select 1 from ops o where o.project_id = p.id and o.kind = 'freeze' and o.state in ('pending','running')) and not exists (select 1 from ops o where o.project_id = p.id and o.kind = 'wake' and o.state in ('pending','running')))"

// RunningProject is one machine using the plan's memory.
type RunningProject struct {
	ID           uuid.UUID
	Slug         string
	Class        string
	State        string
	RestingTier  string
	CanFreeze    bool
	FreezeReason string
}

// RunningMemory lists the user's machines that hold the plan's memory,
// with the GB they take; except excludes the project being acted on (a
// restart of a running project does not count itself twice). A machine
// on a host the account owns holds none of it (I-1364, I-1632): it ran
// there on the host's memory, and counting its class read Billing's
// Running as 8 GB a machine (pass2-dash N4, I-1658). Nor does a frozen
// machine (FrozenSQL, I-1934): its memory is on disk until a thaw, which
// passes the gate as a start does (Gate.Thaw).
//
// A machine that keeps crashing counts too, though it is down: hostd boots
// it again within ten minutes by itself (I-2683), past every gate. Two
// larges ran on an 8 GB plan that way (review of PR 211).
func RunningMemory(ctx context.Context, q store.Querier, userID uuid.UUID, except uuid.UUID) ([]RunningProject, int, error) {
	out, err := fleetMachines(ctx, q, userID, except, "(p.state in ("+memoryStates+") and not ("+FrozenSQL+" or "+FreezingSQL+") or "+startingSQL+" or "+ComesBackSQL+")")
	gb := 0
	for _, p := range out {
		gb += ClassMemoryGB(p.Class)
	}
	return out, gb, err
}

// FrozenMachines lists the user's frozen machines on repose's servers:
// running, resting with their memory on disk, and holding none of the
// plan's (I-1934). Billing lists them beside the memory figure, so the
// figure matches what the gate counts.
func FrozenMachines(ctx context.Context, q store.Querier, userID uuid.UUID) ([]RunningProject, error) {
	return fleetMachines(ctx, q, userID, uuid.Nil, "p.state in ("+memoryStates+") and "+FrozenSQL)
}

// ComesBackSQL is a crashed machine that its host will boot again by
// itself (store.Project.ComesBack in Go).
const ComesBackSQL = "(p.state = 'error' and starts_with(p.last_error, '" + store.CrashRetryCode + ":'))"

// startingSQL is a stopped or failed machine whose start is queued: the
// start passed the gate and holds the memory from then, not from the
// moment the engine marks it starting, so a second start or a thaw that
// takes LockPlanMemory after it counts it (I-1934).
const startingSQL = "(p.state in ('stopped','error') and exists (select 1 from ops o where o.project_id = p.id and o.kind = 'start' and o.state in ('pending','running')))"

// fleetMachines is the user's live machines on repose's servers that
// match cond, except one.
func fleetMachines(ctx context.Context, q store.Querier, userID uuid.UUID, except uuid.UUID, cond string) ([]RunningProject, error) {
	rows, err := q.Query(ctx, `select p.id, p.slug, p.class, p.state,
		       case when p.resting_since is null then ''
		            when `+FrozenSQL+` then 'frozen'
		            else 'paused' end as resting_tier,
		       coalesce('freeze' = any(h.features), false) as host_freezes
		  from projects p
		  left join hosts h on h.id = p.host_id
		 where p.user_id = $1 and p.destroyed_at is null and p.id <> $2
		   and not `+ownHostSQL+` and `+cond+`
		 order by p.created_at, p.slug`, userID, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunningProject
	for rows.Next() {
		var p RunningProject
		var hostFreezes bool
		if err := rows.Scan(&p.ID, &p.Slug, &p.Class, &p.State, &p.RestingTier, &hostFreezes); err != nil {
			return nil, err
		}
		switch {
		case p.State != "running":
			p.FreezeReason = p.State
		case !hostFreezes:
			p.FreezeReason = "no_freeze_support"
		default:
			p.CanFreeze = true
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// HeldSQL is the bytes a projects row counts against the plan's disk
// (DECISIONS I-585): the bytes its volume holds, measured or estimated,
// else the volume's size. store.Project.HeldBytes is the same in Go.
const HeldSQL = "coalesce(disk_held_bytes, volume_bytes)"

// NewProjectHeldBytes is what a new project's volume is counted at until
// its first sample: a fresh volume held 0.14 to 1.4 GB in its first
// minute on prod (40 creates, 2026-10-07), most under 0.5 GB.
const NewProjectHeldBytes int64 = 1 << 30

// HeldDisk is the bytes the user's live projects' volumes hold, and how
// many projects that is. A project being destroyed is left out, as it
// is from the project count (DECISIONS I-300): its volume goes when the
// destroy finishes. The disk size of each is only the ceiling it may
// grow to and does not count (I-585).
func HeldDisk(ctx context.Context, q store.Querier, userID uuid.UUID) (int64, int, error) {
	var bytes int64
	var n int
	err := q.QueryRow(ctx, "select coalesce(sum("+HeldSQL+"), 0)::bigint, count(*) from projects where user_id = $1 and destroyed_at is null and state <> 'destroying'", userID).Scan(&bytes, &n)
	return bytes, n, err
}

// ownHostSQL is true for a projects row p that lives on a host its
// account owns: RunningMemory's term, and HeldFleetDisk's.
const ownHostSQL = "exists (select 1 from hosts h where h.id = p.host_id and h.owner_account_id = p.user_id)"

// HeldFleetDisk is HeldDisk for what a plan's disk counts: the projects
// on repose's servers, since a machine on a host the account owns holds
// that host's disk and none of the plan's (DECISIONS I-1704). The count
// is of every live project, as HeldDisk's.
func HeldFleetDisk(ctx context.Context, q store.Querier, userID uuid.UUID) (int64, int, error) {
	var bytes int64
	var n int
	err := q.QueryRow(ctx, "select coalesce(sum("+HeldSQL+") filter (where not "+ownHostSQL+"), 0)::bigint, count(*) from projects p where user_id = $1 and destroyed_at is null and state <> 'destroying'", userID).Scan(&bytes, &n)
	return bytes, n, err
}

// PeriodEgress sums the egress bytes of the user's projects over the
// period's hours as usage_hours recorded them (destroyed projects
// included: their bytes were sent).
func PeriodEgress(ctx context.Context, q store.Querier, userID uuid.UUID, p Period) (int64, error) {
	var bytes int64
	err := q.QueryRow(ctx, `select coalesce(sum(u.egress_bytes), 0) from usage_hours u join projects p on p.id = u.project_id
		where p.user_id = $1 and u.hour >= $2 and u.hour < $3`, userID, p.Start, p.End).Scan(&bytes)
	return bytes, err
}

// PeriodEgressLive sums rolled-up usage_hours plus any unrolled current-hour
// fleet internet egress (coalesce(m.net_egress, m.net_tx), matching Rollup.Hour
// and excluding SSH/SCP/Workspace tap traffic per I-1063) and unrolled
// webhook_egress without double-counting, so tight cardless trial egress caps
// (25 GB) stop within minutes rather than waiting for the hourly rollup
// (DECISIONS I-2362).
func PeriodEgressLive(ctx context.Context, q store.Querier, userID uuid.UUID, p Period) (int64, error) {
	var bytes int64
	err := q.QueryRow(ctx, `with rolled as (
		select u.project_id, max(u.hour) + interval '1 hour' as next_hour, sum(u.egress_bytes) as bytes
		from usage_hours u join projects p on p.id = u.project_id
		where p.user_id = $1 and u.hour >= $2 and u.hour < $3
		group by u.project_id
	)
	select coalesce((select sum(bytes) from rolled), 0)::bigint
	  + coalesce((
		select sum(coalesce(m.net_egress, m.net_tx))
		from meter_samples m
		join projects p on p.id = m.project_id
		left join hosts h on h.id = m.host_id
		left join rolled r on r.project_id = p.id
		where p.user_id = $1
		  and (h.owner_account_id is null)
		  and m.ts >= coalesce(r.next_hour, $2)
		  and m.ts < $3
	), 0)::bigint
	  + coalesce((
		select sum(w.bytes)
		from webhook_egress w
		join projects p on p.id = w.project_id
		left join rolled r on r.project_id = p.id
		where p.user_id = $1
		  and w.hour >= coalesce(r.next_hour, $2)
		  and w.hour < $3
	), 0)::bigint`, userID, p.Start, p.End).Scan(&bytes)
	return bytes, err
}

// PeriodHours sums the running seconds per class over the period.
func PeriodHours(ctx context.Context, q store.Querier, userID uuid.UUID, p Period) (map[string]int64, error) {
	rows, err := q.Query(ctx, `select u.class, coalesce(sum(u.running_seconds), 0) from usage_hours u join projects p on p.id = u.project_id
		where p.user_id = $1 and u.hour >= $2 and u.hour < $3 group by u.class`, userID, p.Start, p.End)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var class string
		var secs int64
		if err := rows.Scan(&class, &secs); err != nil {
			return nil, err
		}
		out[class] = secs
	}
	return out, rows.Err()
}

// GBCeil rounds bytes up to whole GB.
func GBCeil(bytes int64) int64 {
	if bytes <= 0 {
		return 0
	}
	return (bytes + (1<<30 - 1)) >> 30
}

// Usage is the `usage` block of GET /billing and what the gate and the
// overage job read: this period's memory, disk and egress against the plan.
type Usage struct {
	Plan      Plan
	Period    Period
	RunningGB int
	Running   []RunningProject
	// Frozen is the machines resting with their memory on disk, which
	// RunningGB leaves out (I-1934).
	Frozen           []RunningProject
	DiskHeldBytes    int64
	Projects         int
	EgressBytes      int64
	EgressIncludedGB int
	OverageGB        int64
	OverageCents     int64
}

// LoadUsage reads one user's usage for a plan and period.
func LoadUsage(ctx context.Context, q store.Querier, userID uuid.UUID, plan Plan, p Period) (Usage, error) {
	u := Usage{Plan: plan, Period: p, EgressIncludedGB: plan.EgressGB}
	var err error
	if u.Running, u.RunningGB, err = RunningMemory(ctx, q, userID, uuid.Nil); err != nil {
		return u, err
	}
	if u.Frozen, err = FrozenMachines(ctx, q, userID); err != nil {
		return u, err
	}
	// A plan that sells disk is measured on its servers' disk alone
	// (I-1704); Own hardware's figure is what its hosts hold.
	held := HeldDisk
	if plan.DiskGB > 0 {
		held = HeldFleetDisk
	}
	if u.DiskHeldBytes, u.Projects, err = held(ctx, q, userID); err != nil {
		return u, err
	}
	if u.EgressBytes, err = PeriodEgress(ctx, q, userID, p); err != nil {
		return u, err
	}
	u.OverageGB, u.OverageCents = OverageCents(plan, u.EgressBytes)
	return u, nil
}

// DiskHeldGB is the held bytes in GB to one decimal, as /billing shows
// them.
func (u Usage) DiskHeldGB() float64 { return gbTenths(u.DiskHeldBytes) }

// DiskOver reports whether the projects hold more than the plan's disk.
// A plan that sells no disk has nothing to be over: the host the user
// owns has the disk, and its own size is the limit (DECISIONS I-1364).
// The question is the plan's disk, not its host count, so a plan that
// sold both a host and fleet disk is still measured against that disk.
func (u Usage) DiskOver() bool {
	return u.Plan.DiskGB > 0 && u.DiskHeldBytes > int64(u.Plan.DiskGB)<<30
}

// gbTenths is bytes in GB rounded up to a tenth, so a figure over the
// plan never reads as equal to it.
func gbTenths(bytes int64) float64 {
	if bytes <= 0 {
		return 0
	}
	return float64((bytes*10+(1<<30-1))>>30) / 10
}

// EgressStopped reports whether the period's egress passed the plan's
// hard stop (PRICING.md "Egress": four times the allowance). A plan that
// meters no egress never stops: the bytes left the user's own network.
func (u Usage) EgressStopped() bool {
	return u.Plan.EgressStops(u.EgressBytes)
}

// JSON is the `usage` object of GET /billing (api.md).
func (u Usage) JSON() map[string]any {
	return map[string]any{
		"running_gb": u.RunningGB, "memory_gb": u.Plan.MemoryGB,
		// disk_allocated_gb carries the held figure for one release, so an
		// older client compares the number the gate does (I-585).
		"disk_held_gb": u.DiskHeldGB(), "disk_allocated_gb": GBCeil(u.DiskHeldBytes), "disk_gb": u.Plan.DiskGB,
		"egress_gb": float64(u.EgressBytes) / (1 << 30), "egress_included_gb": u.EgressIncludedGB,
		"overage_cents": u.OverageCents, "projects": u.Projects, "project_limit": ProjectCap,
		"frozen":       frozenSlugs(u.Frozen),
		"period_start": u.Period.Start, "period_end": u.Period.End,
	}
}

// frozenSlugs is usage.frozen: the slugs of the frozen machines, never
// null.
func frozenSlugs(ps []RunningProject) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Slug)
	}
	return out
}
