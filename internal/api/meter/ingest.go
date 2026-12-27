// Package meter ingests Samples into meter_samples and proc_samples and
// rolls them up hourly into usage_hours (05-control-plane-api.md §5.4,
// §5.10). Samples are append-only and never read on a request path; the
// rollup reads them once.
package meter

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/abuse"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Ingest writes samples.
type Ingest struct {
	pool *db.Pool
	m    *metrics.M
	log  *slog.Logger

	// Watched names are stored from below the top slice of a sample
	// (DECISIONS I-1826); app sets it from the abuse list.
	Watched func(comm string) bool

	mu      sync.Mutex
	guests  map[uuid.UUID]guestEntry
	months  map[string]bool
	nowFunc func() time.Time
}

type guestEntry struct {
	project uuid.UUID
	host    uuid.UUID
	seen    time.Time
}

// New builds an ingest.
func New(pool *db.Pool, m *metrics.M, log *slog.Logger) *Ingest {
	return &Ingest{pool: pool, m: m, log: log.With("component", "api"), Watched: abuse.Default.Watched, guests: map[uuid.UUID]guestEntry{}, months: map[string]bool{}, nowFunc: time.Now}
}

// project resolves a sampled guest to its project, only when the project
// is placed on the reporting host (DECISIONS I-447).
func (i *Ingest) project(ctx context.Context, hostID uuid.UUID, guestID string) (uuid.UUID, bool) {
	gid, err := uuid.Parse(guestID)
	if err != nil {
		return uuid.Nil, false
	}
	i.mu.Lock()
	e, ok := i.guests[gid]
	i.mu.Unlock()
	if ok && e.host == hostID && i.nowFunc().Sub(e.seen) < 10*time.Minute {
		return e.project, true
	}
	p, err := store.GetProjectOnHost(ctx, i.pool, gid, hostID)
	if err != nil {
		if errors.Is(err, store.ErrOtherHost) {
			i.m.HostReportsRefused.WithLabelValues("foreign_guest").Inc()
		}
		return uuid.Nil, false
	}
	i.mu.Lock()
	i.guests[gid] = guestEntry{project: p.ID, host: hostID, seen: i.nowFunc()}
	i.mu.Unlock()
	return p.ID, true
}

func (i *Ingest) ensureMonth(ctx context.Context, ts time.Time) error {
	key := ts.UTC().Format("2006-01")
	i.mu.Lock()
	ok := i.months[key]
	i.mu.Unlock()
	if ok {
		return nil
	}
	if err := db.EnsurePartitions(ctx, i.pool, ts); err != nil {
		return err
	}
	i.mu.Lock()
	i.months[key] = true
	i.mu.Unlock()
	return nil
}

// Caps on what a guest reported in a sample. hostd caps the same; these
// hold whatever reaches the api.
const (
	maxAgents = 32
	maxProcs  = 128
	// storedProcs is guestd's top slice by CPU (sample.TopProcs).
	storedProcs = 50
	maxComm     = 16
	maxAgent    = 32
	maxWindow   = 64
	// maxAgentID bounds agent_id and terminal (DECISIONS I-1676).
	maxAgentID = 72
	// maxPressureUs is an hour of CPU pressure in microseconds: more than
	// one sample can hold (DECISIONS I-493).
	maxPressureUs = 3_600_000_000
	// maxMemUsed is a tebibyte, past any class.
	maxMemUsed = 1 << 40
	// maxBurstNs is an hour of burst in nanoseconds on four cores above
	// the base, which is more than the widest class can have used
	// between two samples. hostd bounds it per class already (DECISIONS
	// I-1126); this holds whatever reaches the api.
	maxBurstNs = 4 * 3_600 * 1_000_000_000
)

// OnSamples stores one Samples message. Rows are inserted with ON
// CONFLICT DO NOTHING so a message hostd re-sends after a reconnect is
// harmless. Each guest's rows go in their own batch, so a row Postgres
// refuses costs that guest's sample only, and a guest whose rows are
// refused still gets its host-measured row (DECISIONS I-446).
func (i *Ingest) OnSamples(ctx context.Context, hostID uuid.UUID, s *hostdv1.Samples) {
	ts := time.Unix(s.Ts, 0).UTC()
	if s.Ts == 0 {
		ts = i.nowFunc().UTC()
	}
	if err := i.ensureMonth(ctx, ts); err != nil {
		i.log.Error("sample partition", "event", "samples_fail", "err", err.Error())
		return
	}
	for _, g := range s.Guests {
		pid, ok := i.project(ctx, hostID, g.GuestId)
		if !ok {
			continue
		}
		err := i.insertGuest(ctx, hostID, ts, pid, g, true)
		if err == nil {
			continue
		}
		i.log.Error("sample insert", "event", "samples_fail", "host_id", hostID.String(), "project_id", pid.String(), "err", err.Error())
		// The guest's own fields were refused: the host-measured ones
		// still count (running time, egress, disk).
		if err := i.insertGuest(ctx, hostID, ts, pid, g, false); err != nil {
			i.m.SamplesFailed.WithLabelValues("insert").Inc()
			i.log.Error("sample insert", "event", "samples_fail", "host_id", hostID.String(), "project_id", pid.String(), "err", err.Error())
			continue
		}
		i.m.SamplesFailed.WithLabelValues("guest_fields").Inc()
	}
}

// insertGuest stores one guest's sample. With guestFields false the row
// carries only what the host measured, and no process rows.
func (i *Ingest) insertGuest(ctx context.Context, hostID uuid.UUID, ts time.Time, pid uuid.UUID, g *hostdv1.GuestSample, guestFields bool) error {
	sig := g.Signals
	if sig == nil || !guestFields {
		sig = &hostdv1.GuestSignals{GuestdOk: sig != nil && sig.GuestdOk}
	}
	agents := []map[string]string{}
	for _, a := range sig.Agents {
		if len(agents) == maxAgents {
			break
		}
		row := map[string]string{"agent": store.CleanText(a.Agent, maxAgent), "window": store.CleanText(a.TmuxWindow, maxWindow), "state": store.CleanText(a.State, maxAgent)}
		if id := store.CleanText(a.AgentId, maxAgentID); id != "" {
			row["agent_id"] = id
			row["terminal"] = store.CleanText(a.Terminal, maxAgentID)
		}
		// An agent with no terminal: when it started and whether its
		// machine can post to its inbox (I-1784).
		if a.TmuxWindow == "" && a.StartedUnix > 0 && a.StartedUnix < 1<<40 {
			row["started_at"] = time.Unix(int64(a.StartedUnix), 0).UTC().Format(time.RFC3339)
		}
		if a.TmuxWindow == "" && a.Inbox {
			row["inbox"] = "true"
		}
		agents = append(agents, AgentRow(row))
	}
	aj, _ := json.Marshal(agents)
	// The guest's CPU pressure is guest-written, so it goes with the other
	// guest fields; the host CPU wait is host-measured (DECISIONS I-493).
	// hostd already bounds the pressure delta; the clamp here keeps a
	// value past int64 from refusing the row.
	var pressure, memUsed, rootUsed, rootSize int64
	if guestFields {
		pressure = int64(min(g.CpuPressureUsDelta, maxPressureUs))
		memUsed = int64(min(g.GuestMemUsedBytes, maxMemUsed))
		rootUsed, rootSize = rootFS(g)
	}
	batch := &pgx.Batch{}
	// resting is the marker on the minute (0030, DECISIONS I-818), never a
	// state: `state` stays what hostd sent, which is `running` for a
	// paused guest, because that is what bills the minute
	// (billing/rollup.go) and what the plan's memory counts. False from a
	// hostd older than I-818.
	// net_egress is null from a hostd older than I-1063, which billing
	// reads as "use net_tx".
	var egress *int64
	if g.NetEgressBytesDelta != nil {
		v := int64(g.GetNetEgressBytesDelta())
		egress = &v
	}
	// burst_cpu_ns is null from a hostd older than I-1126 and from every
	// host without the `burst` feature, which billing reads as no burst.
	// It is host-measured, so it sits outside the guestFields block: a
	// retry that drops the guest-written figures keeps it.
	var burst *int64
	if g.BurstCpuNsDelta != nil {
		v := int64(min(g.GetBurstCpuNsDelta(), maxBurstNs))
		burst = &v
	}
	// When somebody last typed in the guest (DECISIONS I-1272), which the
	// notification hold reads. Null from a guestd or a hostd from before
	// it, where the hold falls back to the session counts beside it.
	var lastInput *time.Time
	if u := sig.GetLastInputUnix(); u > 0 {
		t := time.Unix(int64(u), 0).UTC()
		lastInput = &t
	}
	// parked_waiting_since (DECISIONS I-1672): a machine parked on a Mac,
	// waiting for its user's login. Kept only from a host an account owns
	// (the subselect is null for a fleet host), so a fleet row never says
	// it whatever a sample carries.
	var parked *time.Time
	if u := g.GetParkedWaitingSince(); u > 0 {
		t := time.Unix(u, 0).UTC()
		parked = &t
	}
	// waits_for (DECISIONS I-1682): what a machine's memory, in a save
	// file on a Mac, waits for: "unlock" or "login"; null otherwise. Kept,
	// as parked is, only from a host an account owns, and only the two
	// words hostd sends.
	var waits *string
	if w := g.GetWaitsFor(); w == "unlock" || w == "login" {
		waits = &w
	}
	// resting_tier (DECISIONS I-1818): paused or frozen, only on a
	// resting minute and only the two words hostd sends; null otherwise
	// and from a hostd older than it, which reads as paused.
	var tier *string
	if t := g.GetRestingTier(); g.Resting && (t == "paused" || t == "frozen") {
		tier = &t
	}
	held := FreezeHeld(g)
	batch.Queue(`insert into meter_samples (ts, project_id, host_id, state, class, cpu_ns, mem_rss, net_tx, net_rx, disk_alloc, disk_used, ssh_sessions, tmux_clients, agents, docker_containers, guestd_ok, cpu_pressure_us, host_cpu_wait_us, mem_used, root_used, root_size, resting, net_egress, burst_cpu_ns, last_input_at, parked_waiting_since, waits_for, resting_tier, freeze_held)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,
				(select $26::timestamptz from hosts where id = $3 and owner_account_id is not null),
				(select $27::text from hosts where id = $3 and owner_account_id is not null), $28, $29) on conflict do nothing`,
		ts, pid, hostID, g.State, g.Class, int64(g.CpuNsDelta), int64(g.MemRssBytes), int64(g.NetTxBytesDelta), int64(g.NetRxBytesDelta), int64(g.DiskAllocBytes), int64(g.DiskUsedBytes),
		int32(sig.SshSessions), int32(sig.TmuxClients), aj, int32(sig.DockerContainers), sig.GuestdOk, pressure, int64(min(g.HostCpuWaitUsDelta, maxPressureUs)), memUsed, rootUsed, rootSize, g.Resting, egress, burst, lastInput, parked, waits, tier, held)
	if tier != nil {
		// The plan's memory leaves a frozen machine out (DECISIONS
		// I-1934): the gate reads the tier from the row, set here from a
		// resting minute. A sample older than the tier already recorded,
		// or than a thaw's claim (resting_tier_at), leaves it, so a late
		// "frozen" cannot undo a thaw that already counted the machine.
		batch.Queue(`update projects set resting_tier = $2, resting_tier_at = $3
			where id = $1 and resting_since is not null and resting_since <= $3
			  and (resting_tier_at is null or resting_tier_at < $3)
			  and (resting_tier is distinct from $2 or resting_tier_at is null or resting_tier_at < resting_since)`, pid, *tier, ts)
	}
	if held, ok := heldBytes(g); ok {
		// The plan's disk counts this figure (DECISIONS I-585); a sample
		// older than the one already recorded leaves it, and a late one
		// leaves a destroyed project's last measure (I-1952).
		batch.Queue("update projects set disk_held_bytes = $2, disk_held_at = $3 where id = $1 and destroyed_at is null and (disk_held_at is null or disk_held_at < $3)", pid, held, ts)
	}
	if v := g.GetVm(); v != nil && v.Vcpus > 0 && v.MemMib > 0 && g.State == "running" {
		// What the running machine's VM got (DECISIONS I-1680), as the
		// start's result said it; a sample corrects a result the api
		// missed. Kept only from a host an account owns, as parked is.
		vj, _ := json.Marshal(store.VMSize{VCPUs: v.Vcpus, MemMiB: v.MemMib, FullVCPUs: max(v.FullVcpus, v.Vcpus), FullMemMiB: max(v.FullMemMib, v.MemMib)})
		batch.Queue(`update projects set vm_size = $2::jsonb where id = $1 and state = 'running' and vm_size is distinct from $2::jsonb
			and exists (select 1 from hosts where id = $3 and owner_account_id is not null)`, pid, string(vj), hostID)
	}
	if g.NamesFailed != nil && g.State == "running" {
		// Whether the machine can look up names (DECISIONS I-2680); a
		// sample without it leaves what the start's result said.
		batch.Queue(`update projects set names_failed = $2 where id = $1 and state = 'running' and names_failed is distinct from $2
			and exists (select 1 from hosts where id = $3 and owner_account_id is not null)`, pid, g.GetNamesFailed(), hostID)
	}
	if guestFields {
		// guestd sends its top storedProcs by CPU first, then the
		// watched names, then more by CPU for the abuse check to read
		// (DECISIONS I-1826); only the top and the watched are stored.
		seen := map[string]bool{}
		for n, p := range g.Procs {
			if n == maxProcs {
				break
			}
			comm := store.CleanText(p.Comm, maxComm)
			watchedOnly := n >= storedProcs
			if comm == "" || seen[comm] || (watchedOnly && !i.Watched(comm)) {
				continue
			}
			seen[comm] = true
			// A row below the top is the abuse list's alone, and the
			// user's samples never show it (cr-sec P2-1).
			batch.Queue("insert into proc_samples (ts, project_id, comm, cpu_ns, rss, watched) values ($1,$2,$3,$4,$5,$6) on conflict do nothing", ts, pid, comm, int64(p.CpuNsDelta), int64(p.RssBytes), watchedOnly)
		}
	}
	return i.pool.SendBatch(ctx, batch).Close()
}

// heldBytes is the bytes the guest's volume holds as the host measured
// them: the thin volume's allocated blocks (lvs data_percent of its
// size), sampled for a stopped guest as for a running one. ok is false
// when the sample has none (lvs failed, or a stopping guest's last
// network sample) or one that cannot be true (more than the volume).
// FreezeHolds are the words GuestSample.freeze_held may carry (ENG-402,
// DECISIONS I-2022): why a machine resting paused past the freeze line
// is not frozen.
var FreezeHolds = map[string]bool{"webhook": true, "no_key": true, "too_large": true, "no_room": true, "failed": true, "off": true, "no_tpm": true, "no_tools": true}

// FreezeHeld is the sample's freeze_held to keep: one of FreezeHolds, on
// a paused resting minute only; nil otherwise, as from a hostd older
// than I-2022.
func FreezeHeld(g *hostdv1.GuestSample) *string {
	if w := g.GetFreezeHeld(); g.Resting && g.GetRestingTier() != "frozen" && FreezeHolds[w] {
		return &w
	}
	return nil
}

func heldBytes(g *hostdv1.GuestSample) (int64, bool) {
	if g.DiskUsedBytes == 0 || g.DiskUsedBytes > g.DiskAllocBytes || g.DiskAllocBytes > math.MaxInt64 {
		return 0, false
	}
	return int64(g.DiskUsedBytes), true
}

// rootFS is the guest's root filesystem from a sample (DECISIONS I-567),
// kept only when it can be true: a size no larger than the volume and used
// no larger than the size, as hostd already bounds it. Both 0 otherwise,
// and for a hostd or guest older than I-567.
func rootFS(g *hostdv1.GuestSample) (used, size int64) {
	if g.RootSizeBytes == 0 || g.RootSizeBytes > g.DiskAllocBytes || g.RootUsedBytes > g.RootSizeBytes || g.DiskAllocBytes > math.MaxInt64 {
		return 0, 0
	}
	return int64(g.RootUsedBytes), int64(g.RootSizeBytes)
}

// Latest is the newest sample of a project, for GET /projects/:id.
type Latest struct {
	TS               time.Time
	State            string
	SSHSessions      int
	TmuxClients      int
	Agents           []map[string]string
	DockerContainers int
	DiskUsed         int64
	GuestdOK         bool
	// RootUsed and RootSize are the guest's root filesystem (I-567); 0
	// when the sample did not carry it.
	RootUsed, RootSize int64
	// Resting: the guest was paused when this minute was sampled
	// (I-818). Its state is still `running` and its guest-written signals
	// are the last ones read before the pause.
	Resting bool
	// MemUsed is memory in use as the guest sees it (I-493), 0 when the
	// guest did not say: what a machine on a host the user owns shows in
	// place of a size (I-1632).
	MemUsed int64
	// ParkedWaitingSince is when the machine was parked, while it waits
	// for its Mac's user to log in (I-1672); nil when it is not.
	ParkedWaitingSince *time.Time
	// MemRss is what the host gives up for the machine: on a Mac its VM's
	// footprint, 0 while it rests as a save (I-1712).
	MemRss int64
	// WaitsFor is what the machine's memory, in a save file on a Mac,
	// waits for: "unlock" or "login" (I-1682); "" when nothing.
	WaitsFor string
	// RestingTier is the tier of a resting machine's rest: "paused" or
	// "frozen" (DECISIONS I-1818); "" when not resting or from a hostd
	// older than it.
	RestingTier string
	// FreezeHeld is why a machine resting paused past the freeze line is
	// not frozen, one of FreezeHolds (I-2022); "" otherwise.
	FreezeHeld string
}

// LatestSample reads the newest sample; ok=false when there is none.
func LatestSample(ctx context.Context, q store.Querier, projectID uuid.UUID) (*Latest, bool, error) {
	var l Latest
	var agents []byte
	err := q.QueryRow(ctx, "select ts, state, ssh_sessions, tmux_clients, agents, docker_containers, disk_used, guestd_ok, root_used, root_size, resting, mem_used, parked_waiting_since, coalesce(waits_for, ''), mem_rss, coalesce(resting_tier, ''), coalesce(freeze_held, '') from meter_samples where project_id = $1 order by ts desc limit 1", projectID).
		Scan(&l.TS, &l.State, &l.SSHSessions, &l.TmuxClients, &agents, &l.DockerContainers, &l.DiskUsed, &l.GuestdOK, &l.RootUsed, &l.RootSize, &l.Resting, &l.MemUsed, &l.ParkedWaitingSince, &l.WaitsFor, &l.MemRss, &l.RestingTier, &l.FreezeHeld)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	_ = json.Unmarshal(agents, &l.Agents) // stored by us; malformed means empty
	return &l, true, nil
}

// AgentRow fills in agent_id and terminal for an agent an older guestd
// reported, or a row stored before DECISIONS I-1676: such an agent was
// always a window, so its terminal is "tmux:<window>" and that is its id
// too. One release of mixed guests lists the same agents as before; a
// herdr pane's key reads as a tmux window until its guestd is new.
func AgentRow(a map[string]string) map[string]string {
	if a["agent_id"] != "" || a["window"] == "" {
		return a
	}
	out := make(map[string]string, len(a)+2)
	for k, v := range a {
		out[k] = v
	}
	out["agent_id"] = "tmux:" + a["window"]
	out["terminal"] = "tmux:" + a["window"]
	return out
}
