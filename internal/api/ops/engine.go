// Package ops drives every long operation (05-control-plane-api.md §5.3,
// §5.4): an op is a row with a kind and a list of phases; each phase is
// one hostd command whose command_id is stored before it is sent, whose
// result lands in the row when it arrives, and which is rebuilt and
// re-sent with the same command_id after an api restart or on the host's
// next Hello. The command builders here are the only callers of
// secrets.DecryptForGuest.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/heracraft/repose/internal/api/buildlog"
	"github.com/heracraft/repose/internal/api/ca"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Sender delivers commands to hosts (hostmgr).
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
	Connected(hostID uuid.UUID) bool
}

// EventSink records a platform-originated event (13-notifications.md §2,
// "billing_stopped, base_updated, snapshot_failed, host_moved"). It is nil
// in the admin CLI's ad-hoc engine, where no user should be paged.
type EventSink interface {
	Platform(ctx context.Context, projectID uuid.UUID, kind, summary string) error
}

// Limits are the Build limits (DECISIONS R5-4).
type Limits struct {
	EvalS        uint32
	BuildS       uint32
	Cores        uint32
	ClosureBytes uint64
}

// DefaultLimits are the documented caps.
var DefaultLimits = Limits{EvalS: 60, BuildS: 1800, Cores: 8, ClosureBytes: 20 << 30}

// Config tunes the engine.
type Config struct {
	// BaseRef is the nix/ git revision used when no base_versions row
	// exists yet (dev); `repose-admin base publish` supersedes it.
	BaseRef string
	Limits  Limits
	// HostUnreachableGrace is how long an op waits for a silent host
	// before failing with host unreachable.
	HostUnreachableGrace time.Duration
	// KeyVaultRetry is how long a guest start retries a failed Key Vault.
	KeyVaultRetry time.Duration
	Lang          string
	// PlacementWait is how long a placement that found no host is tried
	// again while a guest being stopped would make room (default 3 min:
	// a stop's 60 s timeout plus heartbeats, I-408).
	PlacementWait time.Duration
	// TickInterval is the loop's poll when nothing wakes it (default
	// 500 ms). Enqueues and results in another process wake it through
	// Postgres NOTIFY instead (DECISIONS I-163).
	TickInterval time.Duration
	// MaxHostBuilds caps how many Build commands the engine has in flight
	// on one host at once (default DefaultMaxHostBuilds, matching hostd's
	// builder pool and leaving its 20-slot queue as headroom; DECISIONS
	// I-1454).
	MaxHostBuilds int
	// ThawHeadroomPct overrides scheduler.DefaultThawHeadroomPct (0..100)
	// for fleet hosts holding frozen guests (HOST_THAW_HEADROOM_PCT,
	// DECISIONS I-2582).
	ThawHeadroomPct *int
}

// DefaultMaxHostBuilds is the default per-host in-flight Build command
// cap (DECISIONS I-1454).
const DefaultMaxHostBuilds = 2

// notifyChannel is the Postgres channel a Kick in a process that is not
// driving the ops raises, so the process holding the ops lock wakes at
// once instead of at its next tick (I-163).
const notifyChannel = "repose_ops"

// Engine is the op driver.
// TriggerSet is internal/api/triggers' ForGuest: the project's whole
// set, as the guest reads it. An interface because the ops engine is
// below the trigger store and must not import it.
type TriggerSet interface {
	ForGuest(ctx context.Context, projectID uuid.UUID) ([]*hostdv1.Trigger, error)
}

// ConnectorSet is internal/api/connectors' side of the engine (DECISIONS
// I-1860): the guest's whole connector set for every create, start,
// restore and UpdateConnectors, and the grant ends and standing grants an
// op's end brings (grants end at a stop, a destroy and a restore; a start
// issues the standing ones, I-1852). An interface because the engine is
// below the connectors package.
type ConnectorSet interface {
	ForGuest(ctx context.Context, projectID uuid.UUID) ([]*hostdv1.ConnectorDelivery, error)
	OpFinished(ctx context.Context, kind string, projectID uuid.UUID)
}

// FleetPolicy answers whether an account's plan sells memory on the
// hosts repose runs (DECISIONS I-1366): false keeps every
// placement of that account on hardware it owns. An interface, like
// TriggerSet, because the ops engine is below internal/billing and must
// not import it; nil answers yes, which is an engine built without
// billing (the admin CLI's, the tests) and the behaviour before I-1366.
type FleetPolicy interface {
	FleetAllowed(ctx context.Context, q store.Querier, userID uuid.UUID) (bool, error)
}

// Thawer is the plan-memory gate of a frozen machine's wake
// (billing.Gate.Thaw, DECISIONS I-1934). Its refusal is an error with a
// PaymentRequired method that gives the sentence the user reads.
type Thawer interface {
	Thaw(ctx context.Context, projectID uuid.UUID) error
}

// PaymentRequired is a refusal of the billing gate seen from this
// package, which billing depends on: billing.Refusal.
type PaymentRequired interface {
	error
	PaymentRequired() string
}

type Engine struct {
	pool   *db.Pool
	send   Sender
	ca     *ca.CA
	sec    *secrets.Store
	logs   *buildlog.Store
	events EventSink
	m      *metrics.M
	log    *slog.Logger
	cfg    Config

	// triggers fills the trigger set every create, start and restore
	// carries (DECISIONS I-1248); nil sends none, which is an api
	// configured without triggers.
	triggers TriggerSet

	// connectors fills the connector set and hears each op's end
	// (DECISIONS I-1860); nil sends none.
	connectors ConnectorSet

	// fleet says whether an account may be placed on the hosts repose
	// runs (DECISIONS I-1366); nil says yes for every account.
	fleet FleetPolicy
	// thaw gates the wake of a frozen machine on the plan's memory
	// (I-1934); nil lets every wake through.
	thaw Thawer

	// afterOwnRefusal runs in PlaceNewOn after a pick an owned host
	// refused and before its figures are read; nil outside tests, which
	// use it to land a heartbeat in that window (ENG-214).
	afterOwnRefusal func(ctx context.Context)

	kick    chan struct{}
	driving atomic.Bool
	now     func() time.Time
	mu      sync.Mutex
	waiters map[uuid.UUID][]chan struct{}
	// onFinished is called after an op reaches done or error (events). Set
	// through SetOnFinished: callers install it after Run has started (the
	// base-bump job in app.go and the tests), so the engine goroutine reads
	// it concurrently.
	onFinishedMu sync.RWMutex
	onFinished   func(ctx context.Context, op *store.Op)
	// placeWaiting holds the ops whose placement wait was logged (I-408).
	placeWaiting sync.Map
}

// New builds an engine. events may be nil (the admin CLI's ad-hoc engine).
func New(pool *db.Pool, send Sender, c *ca.CA, sec *secrets.Store, logs *buildlog.Store, events EventSink, m *metrics.M, log *slog.Logger, cfg Config) *Engine {
	if cfg.Limits == (Limits{}) {
		cfg.Limits = DefaultLimits
	}
	if cfg.HostUnreachableGrace == 0 {
		cfg.HostUnreachableGrace = 10 * time.Minute
	}
	if cfg.KeyVaultRetry == 0 {
		cfg.KeyVaultRetry = 30 * time.Minute
	}
	if cfg.Lang == "" {
		cfg.Lang = "C.UTF-8"
	}
	if cfg.TickInterval == 0 {
		cfg.TickInterval = 500 * time.Millisecond
	}
	if cfg.PlacementWait == 0 {
		cfg.PlacementWait = 3 * time.Minute
	}
	if cfg.MaxHostBuilds <= 0 {
		cfg.MaxHostBuilds = DefaultMaxHostBuilds
	}
	return &Engine{pool: pool, send: send, ca: c, sec: sec, logs: logs, events: events, m: m, log: log.With("component", "api"), cfg: cfg,
		kick: make(chan struct{}, 1), now: time.Now, waiters: map[uuid.UUID][]chan struct{}{}}
}

// NewOp describes an op to enqueue.
type NewOp struct {
	Kind       string
	ProjectID  *uuid.UUID
	HostID     *uuid.UUID
	Params     map[string]any
	Phases     []string
	RevisionID *uuid.UUID
	SnapshotID *uuid.UUID
	AuditID    *uuid.UUID
}

// ErrOpInProgress is returned when a project already has an open op.
var ErrOpInProgress = errors.New("an operation is in progress")

// OpInProgressError is ErrOpInProgress with the open op's kind, so the
// refusal names it: "An operation is in progress." named neither the
// operation nor what to do (review 2026-12-06, DECISIONS I-2040).
type OpInProgressError struct{ Kind string }

func (e *OpInProgressError) Error() string        { return ErrOpInProgress.Error() }
func (e *OpInProgressError) Is(target error) bool { return target == ErrOpInProgress }

// OpKindWords is how a refusal names an op of each kind, with its
// article: "a snapshot", "an agent start".
func OpKindWords(kind string) string {
	w := opKindNoun(kind)
	if strings.ContainsRune("aeiou", rune(w[0])) {
		return "an " + w
	}
	return "a " + w
}

func opKindNoun(kind string) string {
	switch kind {
	case KindCreate:
		return "creation"
	case KindUpdateSecrets:
		return "secrets update"
	case KindUpdateConnectors:
		return "connectors update"
	case KindHostRestart:
		return "host restart"
	case KindApply:
		return "config apply"
	case KindBuild:
		return "config build"
	case KindExec:
		return "command"
	case KindAgent:
		return "agent start"
	case KindDrain:
		return "move to another host"
	case "":
		return "operation"
	}
	return kind
}

// Enqueue inserts a pending op inside q. A project with an open op refuses
// a second one unless allowQueue is set (secrets pushes queue behind).
//
// The count runs under the project's row lock, so two transactions that
// each find no open op cannot both enqueue one: a user's start or rm and
// the resume tick's start (DECISIONS I-645) serialise on it, and the
// second sees the first's op. Called on the pool, the lock lasts only the
// statement.
func (e *Engine) Enqueue(ctx context.Context, q store.Querier, n NewOp, allowQueue bool) (uuid.UUID, error) {
	if n.ProjectID != nil && !allowQueue {
		if _, err := q.Exec(ctx, "select 1 from projects where id = $1 for update", *n.ProjectID); err != nil {
			return uuid.Nil, err
		}
		var open *string
		if err := q.QueryRow(ctx, "select (select kind from ops where project_id = $1 and state in ('pending','running') order by id limit 1)", *n.ProjectID).Scan(&open); err != nil {
			return uuid.Nil, err
		}
		if open != nil {
			return uuid.Nil, &OpInProgressError{Kind: *open}
		}
	}
	params := n.Params
	if params == nil {
		params = map[string]any{}
	}
	ph := make([]any, len(n.Phases))
	for i, p := range n.Phases {
		ph[i] = p
	}
	params["phases"] = ph
	id := store.NewID()
	// clock_timestamp, not now(): two ops queued in one transaction (a
	// start and the personal build that follows it, I-490) get distinct,
	// ordered times, and the loop runs a project's ops in that order.
	_, err := q.Exec(ctx, `insert into ops (id, project_id, host_id, kind, state, params, revision_id, snapshot_id, audit_id, created_at) values ($1, $2, $3, $4, 'pending', $5, $6, $7, $8, clock_timestamp())`,
		id, n.ProjectID, n.HostID, n.Kind, params, n.RevisionID, n.SnapshotID, n.AuditID)
	if err != nil {
		return uuid.Nil, err
	}
	e.m.OpsOpen.WithLabelValues(n.Kind).Inc()
	return id, nil
}

// Kick wakes the loop. The api and api-grpc each have an engine and only
// the one holding the ops lock drives; a Kick in the other (an enqueue in
// the api while api-grpc drives, a result in api-grpc while the api
// drives) reaches the driver through NOTIFY.
func (e *Engine) Kick() {
	if !e.driving.Load() {
		go e.notifyDriver()
	}
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

func (e *Engine) notifyDriver() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := e.pool.Exec(ctx, "select pg_notify($1, '')", notifyChannel); err != nil {
		e.log.Warn("ops notify failed; the driver's tick covers it", "event", "ops_notify_fail", "err", err.Error())
	}
}

// listen turns NOTIFYs on notifyChannel into kicks until ctx ends. A lost
// connection only costs latency: the ticker still drives every op.
func (e *Engine) listen(ctx context.Context) {
	for ctx.Err() == nil {
		conn, err := e.pool.Acquire(ctx)
		if err != nil {
			return
		}
		if _, err := conn.Exec(ctx, "listen "+notifyChannel); err == nil {
			for {
				if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
					break
				}
				select {
				case e.kick <- struct{}{}:
				default:
				}
			}
		}
		// A connection that failed mid-wait is not returned to the pool
		// still listening.
		_ = conn.Conn().Close(context.Background())
		conn.Release()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// Run drives ops until ctx ends. Only one replica drives at a time
// (advisory lock); the others poll for the lock.
func (e *Engine) Run(ctx context.Context) {
	for {
		release, ok, err := db.TryLock(ctx, e.pool, db.LockOps)
		if err != nil {
			e.log.Error("ops lock", "event", "ops_lock_fail", "err", err.Error())
		}
		if ok {
			e.loop(ctx)
			release()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (e *Engine) loop(ctx context.Context) {
	e.driving.Store(true)
	defer e.driving.Store(false)
	lctx, stopListen := context.WithCancel(ctx)
	defer stopListen()
	go e.listen(lctx)
	t := time.NewTicker(e.cfg.TickInterval)
	defer t.Stop()
	for {
		e.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-e.kick:
		}
	}
}

// Tick advances every op that has work: pending, a result waiting, or a
// phase not yet sent; then applies timeouts. Exposed for tests.
func (e *Engine) Tick(ctx context.Context) {
	e.redestroyOnGoneHosts(ctx)
	rows, err := e.pool.Query(ctx, `select distinct on (coalesce(project_id, id)) id from ops
		where state in ('pending','running') order by coalesce(project_id, id), created_at, id`)
	if err != nil {
		e.log.Error("ops query", "event", "ops_query_fail", "err", err.Error())
		return
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	var waiting []*store.Op
	for _, id := range ids {
		op, err := store.GetOp(ctx, e.pool, id)
		if err != nil {
			continue
		}
		if op.State == "running" && op.CommandID != nil && op.CommandResult == nil {
			e.checkTimeout(ctx, op)
			continue
		}
		if op.CommandResult != nil {
			e.advance(ctx, op)
			continue
		}
		waiting = append(waiting, op)
	}
	slices.SortFunc(waiting, func(a, b *store.Op) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	for _, op := range waiting {
		e.advance(ctx, op)
	}
}

func phaseTimeout(phase string) time.Duration {
	switch phase {
	case "build":
		return 40 * time.Minute
	case "restore":
		return 60 * time.Minute
	case "stop_guest", "snapshot":
		return 30 * time.Minute
	case PhaseWake:
		return 5 * time.Minute
	case PhaseFreezeGuest:
		// Explicit freeze snapshots up to 16 GiB to encrypted disk (bounded
		// by hostd's 60 s estimate plus Key Vault wrap / fsync); 3 minutes
		// rides out a slow write while failing promptly if the host vanishes.
		return 3 * time.Minute
	default:
		return 10 * time.Minute
	}
}

// hostFreezes reports whether a host's Hello named the freeze or host_freeze
// feature (DECISIONS I-2581, I-2722).
func (e *Engine) hostFreezes(ctx context.Context, hostID uuid.UUID) (bool, error) {
	var ok bool
	err := e.pool.QueryRow(ctx, "select 'freeze' = any(features) or 'host_freeze' = any(features) from hosts where id = $1", hostID).Scan(&ok)
	if db.IsNoRows(err) {
		return false, nil
	}
	return ok, err
}

// hostPauses reports whether a host's Hello named the pause feature
// (DECISIONS I-818). Read as raw SQL: store.Host carries no features
// field.
func (e *Engine) hostPauses(ctx context.Context, hostID uuid.UUID) (bool, error) {
	var ok bool
	err := e.pool.QueryRow(ctx, "select 'pause' = any(features) from hosts where id = $1", hostID).Scan(&ok)
	if db.IsNoRows(err) {
		return false, nil
	}
	return ok, err
}

// hostGone reports whether nobody expects this host back: `lost` (an
// operator ran `hosts mark-lost`) or `retired`. Deliberately NOT
// `unreachable`, which is a host that may answer again in a minute
// (DECISIONS I-924).
func (e *Engine) hostGone(ctx context.Context, hostID uuid.UUID) (bool, error) {
	var state string
	err := e.pool.QueryRow(ctx, "select state from hosts where id = $1", hostID).Scan(&state)
	if db.IsNoRows(err) {
		return true, nil // the row is gone; so is the host
	}
	return state == "lost" || state == "retired", err
}

// ownHostMemoryRefusal is the sentence for hostd's "not enough free
// memory" on a host the user owns (DECISIONS I-1586): the host's name
// and the free memory its hostd last reported. Since I-1630 a machine
// there has no size, and hostd starts one when it has
// scheduler.OwnedStartFreeBytes free, so the sentence names that figure
// and no class; a hostd that does not share yet (no SharedFeature) admits
// by class, and the sentence is I-1586's. ok is false for a host repose runs, which keeps
// humanError's sentence, and when the rows cannot be read.
func (e *Engine) ownHostMemoryRefusal(ctx context.Context, hostID, projectID uuid.UUID) (string, bool) {
	return e.ownHostFullRefusal(ctx, hostID, projectID)
}

// ownHostFullRefusal is the sentence for a host of the user's own that
// had no room for a start (its memory, or on a Mac the memory its
// running machines hold, I-1666): the host as the user knows it, that it
// is full, and the machines to stop (I-1724). On a Mac, where each machine
// holds the memory its start gave it, the sentence says how much, and it
// names a paused machine as the one to stop before one that works
// (I-2699). ok is false for a host repose runs, when nothing runs there
// and when the rows cannot be read.
func (e *Engine) ownHostFullRefusal(ctx context.Context, hostID, projectID uuid.UUID) (string, bool) {
	name, arch, on, ok := e.ownHostRunning(ctx, hostID, projectID)
	if !ok {
		return "", false
	}
	return ownLabel(name, arch) + " " + fullWhy(on), true
}

// hostMachine is a machine on a host of the user's own that a start there
// competes with.
type hostMachine struct {
	slug   string
	paused bool
	// mem is what its start gave it, 0 on a host that does not size each
	// start.
	mem int64
}

// fullWhy is the words after a full host's name. on has the paused ones
// first.
func fullWhy(on []hostMachine) string {
	if len(on) == 0 || len(on) > 5 { // past five the names are a list to read, not an answer
		return "is full. Stop a machine there"
	}
	var all, paused, holds []string
	sized := true
	for _, m := range on {
		all = append(all, m.slug)
		sized = sized && m.mem > 0
		h := gbText(m.mem)
		if m.paused {
			paused = append(paused, m.slug)
			h = "paused, " + h
		}
		holds = append(holds, m.slug+" ("+h+")")
	}
	stop := all
	if len(paused) > 0 {
		stop = paused
	}
	verb := "hold"
	if len(on) == 1 {
		verb = "holds"
	}
	switch {
	case sized:
		return "is full: " + andWords(holds) + " " + verb + " its memory. Stop " + orList(stop)
	case len(paused) == len(on) && len(on) == 1:
		return "is full: " + all[0] + " is paused there and holds its memory. Stop it"
	case len(paused) == len(on):
		// Machines that rest still hold their memory on a Mac until they
		// are saved (a locked Mac keeps them paused, I-1666): "running" was
		// false there and named nothing to stop (review pass 2, P1-2).
		return "is full: " + andWords(all) + " are paused there and hold its memory. Stop one of them"
	}
	return "is full. " + stopWhich(all)
}

// andWords is "a and b", "a, b and c".
func andWords(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// ownHostRunning is a host of the user's own's name and arch and the
// other machines that hold its memory: the paused ones first, then the
// largest. One resting as a save holds none and is left out.
func (e *Engine) ownHostRunning(ctx context.Context, hostID, projectID uuid.UUID) (name string, arch *string, on []hostMachine, ok bool) {
	err := e.pool.QueryRow(ctx, "select name, arch from hosts where id = $1 and owner_account_id is not null", hostID).Scan(&name, &arch)
	if err != nil {
		return "", nil, nil, false
	}
	rows, err := e.pool.Query(ctx, `select slug, resting_since is not null, coalesce((vm_size->>'mem_mib')::bigint, 0) << 20 from projects
		 where host_id = $1 and id <> $2 and destroyed_at is null and state in ('creating', 'building', 'starting', 'running', 'restoring')
		   and not (resting_since is not null and coalesce(resting_tier, '') = 'frozen' and resting_tier_at >= resting_since)
		 order by 2 desc, 3 desc, slug`, hostID, projectID)
	if err != nil {
		return "", nil, nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var m hostMachine
		if err := rows.Scan(&m.slug, &m.paused, &m.mem); err != nil {
			return "", nil, nil, false
		}
		on = append(on, m)
	}
	return name, arch, on, rows.Err() == nil
}

// stopWhich is the action for a full host: stop the machine running
// there, by name.
func stopWhich(slugs []string) string {
	switch len(slugs) {
	case 0:
		return "Stop a machine there"
	case 1:
		return "Stop " + slugs[0] + " there"
	}
	return "Stop " + orList(slugs) + " there"
}

// orList is "a", "a or b", "a, b or c".
func orList(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " or " + s[len(s)-1]
}

// ownHostCPURefusal is the sentence for hostd's "not enough free CPU" on
// a host the user owns (DECISIONS I-1640, I-1654): the host's name and
// the machines running there, which are what a user stops to make room.
// ok is false for a host repose runs and when the rows cannot be read.
func (e *Engine) ownHostCPURefusal(ctx context.Context, hostID, projectID uuid.UUID) (string, bool) {
	name, arch, on, ok := e.ownHostRunning(ctx, hostID, projectID)
	if !ok {
		return "", false
	}
	slugs := make([]string, len(on))
	for i, m := range on {
		slugs[i] = m.slug
	}
	return ownLabel(name, arch) + " is running as many machines as it can. " + stopWhich(slugs), true
}

// elsewhere is the second way out of a create an owned host refused for
// room (I-1654): repose's servers, when the account's plan runs machines
// there. A start stays where its disk is, so it has none.
func (e *Engine) elsewhere(ctx context.Context, op *store.Op) string {
	if op.Kind != KindCreate || op.ProjectID == nil {
		return ""
	}
	p, err := store.GetProject(ctx, e.pool, *op.ProjectID)
	if err != nil {
		return ""
	}
	t, err := e.target(ctx, e.pool, p)
	if err != nil || !t.Fleet {
		return ""
	}
	return ", or run it on repose's servers: repose run --host repose"
}

// restingNow reports whether the api believes the op's project rests.
func (e *Engine) restingNow(ctx context.Context, op *store.Op) bool {
	if op.ProjectID == nil {
		return false
	}
	var resting bool
	if err := e.pool.QueryRow(ctx, "select resting_since is not null from projects where id = $1", *op.ProjectID).Scan(&resting); err != nil {
		return false
	}
	return resting
}

func phases(op *store.Op) []string {
	raw, _ := op.Params["phases"].([]any)
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		if s, ok := r.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func currentPhase(op *store.Op) string {
	ph := phases(op)
	if op.Step < len(ph) {
		return ph[op.Step]
	}
	return ""
}

// dropForGoneHost ends an op's in-flight phase on a host nobody expects
// back (I-1548): the command is forgotten and the op moves to its next
// phase, which the next pass builds and, the host being gone, skips.
func (e *Engine) dropForGoneHost(ctx context.Context, op *store.Op) {
	e.log.Info("phase dropped: host gone", "event", "op_host_gone", "op_id", op.ID.String(), "kind", op.Kind, "phase", currentPhase(op))
	if _, err := e.pool.Exec(ctx, "update ops set step = step + 1, command_id = null, sent_at = null, command_result = null where id = $1 and step = $2", op.ID, op.Step); err != nil {
		e.log.Error("op host-gone step", "event", "op_fail", "op_id", op.ID.String(), "err", err.Error())
		return
	}
	e.Kick()
}

// redestroyOnGoneHosts enqueues a fresh destroy for every live project on
// a host that is lost or retired whose newest op is a destroy that failed
// with host_unreachable (DECISIONS I-1548): it failed while the host was only unreachable, and a
// destroy now finishes without the host. Each is enqueued at most once,
// since the new op is then the newest.
func (e *Engine) redestroyOnGoneHosts(ctx context.Context) {
	rows, err := e.pool.Query(ctx, `select p.id from projects p
		  join hosts h on h.id = p.host_id
		 where p.destroyed_at is null and h.state in ('lost', 'retired')
		   and exists (select 1 from ops o where o.id = (select n.id from ops n where n.project_id = p.id order by n.created_at desc, n.id desc limit 1)
		               and o.kind = 'destroy' and o.state = 'error' and o.error->>'code' = 'host_unreachable')`)
	if err != nil {
		return
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, pid := range ids {
		p, err := store.GetProject(ctx, e.pool, pid)
		if err != nil {
			continue
		}
		id := pid
		err = db.InTx(ctx, e.pool, func(tx db.Tx) error {
			opID, err := e.Enqueue(ctx, tx, NewOp{Kind: KindDestroy, ProjectID: &id, Params: map[string]any{"host_gone": true}, Phases: PlanDestroy(p)}, false)
			if err != nil {
				return err
			}
			// The platform re-runs a destroy someone asked for, whose
			// host is gone; the first run's row names who (DECISIONS
			// I-1952).
			_, err = store.Audit(ctx, tx, "system", "project_destroy", pid.String(), map[string]any{"state": p.State, "op_id": opID.String(), "reason": "host_gone"})
			return err
		})
		if err == nil {
			e.log.Info("destroy re-run: host gone", "event", "guest_destroy_retry", "project_id", pid.String())
		}
	}
}

func (e *Engine) checkTimeout(ctx context.Context, op *store.Op) {
	if op.SentAt == nil {
		return
	}
	age := e.now().Sub(*op.SentAt)
	if op.HostID != nil && op.Kind == KindDestroy {
		// A destroy whose host became lost or retired while
		// its command waited: nothing will answer, and nothing needs to,
		// so the phase is dropped and the plan goes on without the host
		// at once, where every later phase skips (DECISIONS I-1548).
		// A destroy enqueued while its host was only unreachable used to
		// fail here as host_unreachable and leave the row in error.
		if gone, err := e.hostGone(ctx, *op.HostID); err == nil && gone {
			e.dropForGoneHost(ctx, op)
			return
		}
	}
	if op.HostID != nil {
		h, err := store.GetHost(ctx, e.pool, *op.HostID)
		// `lost` and `retired` join `unreachable` here: an op addressed
		// to a host nobody expects back should fail in the grace window
		// rather than wait out a 30-minute phase timeout (I-924).
		if err == nil && (h.State == "unreachable" || h.State == "lost" || h.State == "retired") && age > e.cfg.HostUnreachableGrace {
			e.fail(ctx, op, "host_unreachable", "host unreachable")
			return
		}
	}
	if limit := e.timeoutFor(ctx, op); age > limit {
		e.fail(ctx, op, "timeout", fmt.Sprintf("%s did not complete in %s", currentPhase(op), limit))
	}
}

// timeoutFor is the current phase's timeout: phaseTimeout, except an
// erofs machine's apply_config or create_guest, which may run ApplyMenu
// and take MenuApplyTimeout (DECISIONS I-1558, I-2085).
func (e *Engine) timeoutFor(ctx context.Context, op *store.Op) time.Duration {
	ph := currentPhase(op)
	if (ph == PhaseApplyConfig || ph == PhaseCreateGuest) && op.ProjectID != nil {
		if p, err := store.GetProject(ctx, e.pool, *op.ProjectID); err == nil && isErofs(p) {
			return MenuApplyTimeout
		}
	}
	return phaseTimeout(ph)
}

// MenuApplyTimeout is an erofs machine's apply_config phase (DECISIONS
// I-1558): past hostd's own bound on an ApplyMenu (vsockclient
// MenuTimeout, 65 minutes), so hostd always answers first, with guestd's
// reason or with its own two-minute silence guard. It used the default
// 10 minutes until then, which cut off an apt install slowed by an agent
// working in the machine while hostd and guestd still waited (ENG-184:
// `config add postgresql` failed `timeout` at 10 min on the Mac).
const MenuApplyTimeout = 70 * time.Minute

// advance processes a waiting result and sends the next phase.
func (e *Engine) advance(ctx context.Context, op *store.Op) {
	log := e.log.With("op_id", op.ID.String(), "kind", op.Kind)
	if op.ProjectID != nil {
		log = log.With("project_id", op.ProjectID.String())
	}
	if op.State == "pending" {
		if _, err := e.pool.Exec(ctx, "update ops set state = 'running', started_at = now() where id = $1 and state = 'pending'", op.ID); err != nil {
			log.Error("op start", "event", "op_fail", "err", err.Error())
			return
		}
		op.State = "running"
	}
	if op.CommandResult != nil {
		res, err := decodeResult(op.CommandResult)
		if err != nil {
			e.fail(ctx, op, "internal", "malformed command result")
			return
		}
		if op.CommandID != nil {
			e.logs.Unbind(op.CommandID.String())
		}
		e.m.CommandsTotal.WithLabelValues(currentPhase(op), resultLabel(res)).Inc()
		if !res.Ok && res.Error != nil && res.Error.Code == "not_found" && op.Kind == KindRestore && currentPhase(op) == PhaseDestroyGuest {
			// The guest a restore replaces is already gone (a restore
			// that failed before hostd recorded its guest): what the
			// phase was for is done (DECISIONS I-461).
			res = &hostdv1.Result{CommandId: res.CommandId, Ok: true}
		}
		if !res.Ok && currentPhase(op) == PhaseWake && endsTheGuest(op.Kind) {
			// A stop or a destroy must not be blocked by the wake it
			// opens with (DECISIONS I-918). The wake is there so the
			// guest can take a shutdown request and be snapshotted
			// cleanly; hostd's own stopGuest already re-does it and says
			// so -- "A wake that fails changes nothing here: the
			// escalation below stops the guest either way" -- then falls
			// through guestd, the hypervisor and finally the unit.
			//
			// Failing the op here put the only documented recovery for a
			// guest that will not wake (RUNBOOK GuestWakeFailed step 5,
			// stop then start) behind the wake itself. On 2026-10-30 an
			// owner's `repose stop job` answered `guest_unresponsive`
			// while their machine stayed frozen and unreachable.
			// log already carries op_id, kind and project_id.
			log.Warn("wake failed before a stop; stopping anyway", "event", "guest_wake_fail",
				"cause", res.GetError().GetCode())
			res = &hostdv1.Result{CommandId: res.CommandId, Ok: true}
		}
		if !res.Ok {
			code, msg, line, pline := "internal", "command failed", 0, 0
			if res.Error != nil {
				code, msg, line, pline = res.Error.Code, res.Error.Message, int(res.Error.FragmentLine), int(res.Error.PersonalLine)
			}
			// A boot that never reached Ready carries the end of the
			// guest's console, which `repose logs --kind console` shows
			// its owner (I-592); it is never logged.
			if tail := res.Error.GetConsoleTail(); tail != "" {
				if err := e.setResult(ctx, op, map[string]any{"console": tail}); err != nil {
					log.Warn("console tail not stored", "event", "op_console", "err", err.Error())
				}
			}
			if e.recoverFrom(ctx, op, code) {
				return
			}
			if e.skipFullPoolSnapshot(ctx, op, code, msg) {
				return
			}
			if e.retryBuildQueueFull(ctx, op, code, msg) {
				return
			}
			if e.skipFailedApply(ctx, op, code, msg) {
				return
			}
			if e.skipFailedAgentStart(ctx, op, code, msg) {
				return
			}
			if currentPhase(op) == PhaseWake && code == "insufficient_capacity" {
				// Host RAM was full during thaw; hostd kept the save intact
				// (DECISIONS I-2582). Immediately restore resting_tier='frozen'
				// (which billing.Gate.Thaw had cleared) so plan memory is not
				// falsely pinned until the next minute sample.
				if op.ProjectID != nil {
					if _, rerr := e.pool.Exec(ctx, `update projects
						set resting_tier = 'frozen',
						    resting_tier_at = greatest(coalesce(resting_tier_at, now()), resting_since)
						where id = $1 and state = 'running' and resting_since is not null`, *op.ProjectID); rerr != nil {
						log.Warn("frozen tier not restored after host_busy thaw", "event", "guest_wake_fail", "err", rerr.Error())
					}
				}
				e.failWithLines(ctx, op, CodeHostBusy, msg, line, pline)
				return
			}
			e.failWithLines(ctx, op, code, msg, line, pline)
			return
		}
		ph := currentPhase(op)
		if err := e.onResult(ctx, op, ph, res); err != nil {
			// A result hostd answered ok that still ends the op with
			// the user's reason (a host restart refused because a
			// machine could not be parked, I-1690).
			var re *resultRefusal
			if errors.As(err, &re) {
				e.fail(ctx, op, re.code, re.msg)
				return
			}
			log.Error("result handling failed", "event", "op_fail", "phase", ph, "err", err.Error())
			e.fail(ctx, op, "internal", "result handling failed: "+err.Error())
			return
		}
		op.Step++
		op.CommandID, op.CommandResult, op.SentAt = nil, nil, nil
		if _, err := e.pool.Exec(ctx, "update ops set step = $2, command_id = null, command_result = null, sent_at = null where id = $1", op.ID, op.Step); err != nil {
			log.Error("op step", "event", "op_fail", "err", err.Error())
			return
		}
		if ph == PhaseBuild {
			e.Kick()
		}
	}
	for {
		ph := currentPhase(op)
		if ph == "" {
			e.finish(ctx, op)
			return
		}
		cmd, hostID, skip, err := e.buildCommand(ctx, op, ph)
		if err != nil {
			var oe *opError
			if errors.As(err, &oe) {
				e.failWithLine(ctx, op, oe.code, oe.msg, oe.line)
				return
			}
			if errors.Is(err, errPlacementWait) || errors.Is(err, errBuildWait) {
				return // next tick places or dispatches again
			}
			if errors.Is(err, secrets.ErrKeyServiceUnavailable) {
				e.m.KeyVaultErrorsTotal.Inc()
				if op.StartedAt != nil && e.now().Sub(*op.StartedAt) > e.cfg.KeyVaultRetry {
					e.fail(ctx, op, "internal", "key service unavailable")
					return
				}
				log.Warn("key service unavailable; retrying", "event", "op_retry", "phase", ph)
				return // next tick retries
			}
			log.Error("command build failed", "event", "op_fail", "phase", ph, "err", err.Error())
			e.fail(ctx, op, "internal", err.Error())
			return
		}
		if skip {
			op.Step++
			if _, err := e.pool.Exec(ctx, "update ops set step = $2 where id = $1", op.ID, op.Step); err != nil {
				return
			}
			continue
		}
		if op.CommandID == nil {
			id := uuid.MustParse(cmd.CommandId)
			op.CommandID = &id
		}
		cmd.CommandId = op.CommandID.String()
		op.HostID = &hostID
		now := e.now()
		op.SentAt = &now
		if _, err := e.pool.Exec(ctx, "update ops set command_id = $2, host_id = $3, sent_at = $4, params = $5 where id = $1", op.ID, *op.CommandID, hostID, now, op.Params); err != nil {
			log.Error("op send record", "event", "op_fail", "err", err.Error())
			return
		}
		if logsLines(ph) {
			e.logs.Bind(cmd.CommandId, op.ID, hostID)
		}
		if ph == PhaseApplyConfig && op.Kind == KindBuild && slices.Contains(phases(op), PhaseBuild) {
			// The build's log goes on into its apply, so a client
			// streaming it learns the phase changed (DECISIONS I-320).
			if err := e.logs.Note(ctx, op.ID, ApplyLogLine); err != nil {
				log.Warn("build log note failed", "event", "buildlog_note_fail", "err", err.Error())
			}
		}
		if err := e.send.Send(ctx, hostID, cmd); err != nil {
			log.Warn("host not connected; command queued for the next Hello", "event", "command_queued", "host_id", hostID.String(), "phase", ph)
		}
		return
	}
}

func resultLabel(r *hostdv1.Result) string {
	if r.Ok {
		return "ok"
	}
	if r.Error != nil && r.Error.Code != "" {
		return r.Error.Code
	}
	return "error"
}

func decodeResult(m map[string]any) (*hostdv1.Result, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	r := &hostdv1.Result{}
	if err := protojson.Unmarshal(b, r); err != nil {
		return nil, err
	}
	return r, nil
}

// OnResult stores a host's result on its op and wakes the loop. A result
// for an unknown or already finished command is ignored (duplicate).
func (e *Engine) OnResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) {
	id, err := uuid.Parse(r.CommandId)
	if err != nil {
		return
	}
	b, err := protojson.Marshal(r)
	if err != nil {
		return
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return
	}
	tag, err := e.pool.Exec(ctx, "update ops set command_result = $2 where command_id = $1 and host_id = $3 and state = 'running' and command_result is null", id, m, hostID)
	if err != nil {
		e.log.Error("result store", "event", "command_result", "command_id", r.CommandId, "err", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		e.log.Info("duplicate or unknown result ignored", "event", "command_result", "command_id", r.CommandId, "host_id", hostID.String())
		return
	}
	e.log.Info("command result", "event", "command_result", "command_id", r.CommandId, "host_id", hostID.String(), "result", resultLabel(r))
	e.Kick()
}

// OnHello reconciles guest states from the host's view and re-sends every
// unfinished command on that host with its stored command_id.
func (e *Engine) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	known := map[uuid.UUID]bool{}
	for _, g := range h.Guests {
		gid, err := uuid.Parse(g.GuestId)
		if err != nil {
			continue
		}
		known[gid] = true
		// A host's word counts only for its own guests (I-447).
		p, err := store.GetProjectOnHost(ctx, e.pool, gid, hostID)
		if errors.Is(err, store.ErrOtherHost) {
			if e.m != nil {
				e.m.HostReportsRefused.WithLabelValues("foreign_guest").Inc()
			}
			e.log.Warn("host reports a guest placed elsewhere", "event", "foreign_guest", "host_id", hostID.String(), "guest_id", g.GuestId)
			continue
		}
		if err != nil {
			e.log.Warn("host reports a guest the api does not know", "event", "reconcile_orphan", "host_id", hostID.String(), "guest_id", g.GuestId, "state", g.State)
			continue
		}
		open, _ := store.OpenOpsForProject(ctx, e.pool, p.ID)
		if len(open) > 0 {
			continue // the op's result settles the state and the address
		}
		// The host's word on its own guest's address (I-720): Hello is
		// the only message that carries one for a guest the api has no
		// result for.
		e.recordGuestAddress(ctx, p, g.GetIp(), g.GetVsockCid(), "hello", nil)
		if settled(g.State) && settled(p.State) && g.State != p.State && p.GuestID != nil {
			// The read above is a shortcut; the write checks again, in
			// one step with it, that no op opened since (I-1954).
			wrote, err := store.SetProjectStateIfIdle(ctx, e.pool, p.ID, *p.GuestID, p.State, g.State)
			switch {
			case err != nil:
				e.log.Error("reconcile update", "event", "reconcile", "err", err.Error())
			case wrote:
				e.log.Info("reconciling project state from Hello", "event", "reconcile", "project_id", p.ID.String(), "from", p.State, "to", g.State)
			default:
				e.log.Info("project state left to the op that opened", "event", "reconcile", "project_id", p.ID.String(), "from", p.State, "to", g.State)
			}
		}
	}
	projects, _ := store.ListProjectsOnHost(ctx, e.pool, hostID)
	for _, p := range projects {
		if p.GuestID != nil && !known[*p.GuestID] && p.State == "running" {
			// Only while no op is open, checked and written in one step:
			// an op that opens between a read and a write here settles
			// the state itself, and an "error" written under it would
			// stand until its result (ENG-146, DECISIONS I-1954).
			wrote, err := store.SetProjectStateIfIdle(ctx, e.pool, p.ID, *p.GuestID, "running", "error")
			if err != nil {
				e.log.Error("reconcile update", "event", "reconcile_missing", "project_id", p.ID.String(), "err", err.Error())
			} else if wrote {
				e.log.Warn("host no longer has a running project's guest", "event", "reconcile_missing", "project_id", p.ID.String())
			}
		}
		// A project left holding the address of a guest a failed in-place
		// restore destroyed (rows from before I-461) lets go of it. Hello
		// alone is not the evidence, since a partial Hello or a hostd that
		// lost its state would also leave a live guest out: the project's
		// newest restore must have finished its destroy_guest phase and
		// failed after it, which is also what makes start refuse it.
		if p.GuestID != nil && !known[*p.GuestID] && p.State == "error" && p.GuestIP != nil {
			open, _ := store.OpenOpsForProject(ctx, e.pool, p.ID)
			rf, err := unfinishedRestore(ctx, e.pool, p.ID)
			if len(open) == 0 && err == nil && rf.destroyedOld {
				e.log.Warn("releasing the address of a guest a failed restore destroyed", "event", "reconcile_missing", "project_id", p.ID.String())
				e.releaseGuestAddress(ctx, &p)
			}
		}
	}
	rows, err := e.pool.Query(ctx, "select id from ops where host_id = $1 and state = 'running' and command_id is not null and command_result is null order by created_at", hostID)
	if err != nil {
		return
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		op, err := store.GetOp(ctx, e.pool, id)
		if err != nil {
			continue
		}
		cmd, hid, skip, err := e.buildCommand(ctx, op, currentPhase(op))
		if err != nil || skip || hid != hostID {
			continue
		}
		cmd.CommandId = op.CommandID.String()
		if logsLines(currentPhase(op)) {
			e.logs.Bind(cmd.CommandId, op.ID, hostID)
		}
		e.log.Info("re-sending unfinished command after Hello", "event", "command_resend", "op_id", op.ID.String(), "command_id", cmd.CommandId)
		_ = e.send.Send(ctx, hostID, cmd) // a failed send is retried on the next Hello
	}
	e.Kick()
}

// recordGuestAddress writes the address the host reports for a project's
// guest when the project row does not hold it, or holds another one
// (DECISIONS I-720).
//
// Until this, projects.guest_ip had exactly one writer: the
// CreateResult/RestoreResult phase. A create or restore that failed after
// the guest had booted, and every start after it, left the row NULL with
// a guest the gateway could have reached — teksafari-org, 2026-10-13,
// which a hand-written UPDATE cleared. The host is the authority for its
// own guests' addresses: it allocates them inside the disjoint /22 the
// api handed it at registration (hostmgr.allocate) and keeps the
// allocation in bbolt across a stop, so a row that disagrees with the
// host is a stale row. A stopped guest keeps its address here; the
// gateway routes on state, not on whether an address is recorded.
//
// Idempotent, per CLAUDE.md's reconcile rule: it writes only when the row
// differs, and the write names the guest, so a destroy or a restore that
// moved the guest in between is not overwritten by it. src is where the
// address came from, for the log line: "hello" or "start".
//
// exceptOp is the op this write belongs to, or nil for a write that
// belongs to no op. The UPDATE refuses while any *other* op is open on
// the project, in the statement rather than before it (DECISIONS I-1444,
// ENG-111): the caller's own check-then-write left a window an op could
// open inside, and CI found it. A start passes its own op, because the
// address it carries is that op's result and the op is still running
// when the result is applied.
// guestAddrOnHost reports whether ip is one of the host's guest addresses:
// inside the range the api gave it, and neither the range's first address
// nor the host's own (the next). A host reports its guests' addresses, so
// a hostile owned host could otherwise claim another host's (ENG-284,
// I-1368): the unique index would then refuse that host's own guest, and
// hooks from that address would be credited to the wrong project.
func (e *Engine) guestAddrOnHost(ctx context.Context, hostID *uuid.UUID, ip netip.Addr) bool {
	if hostID == nil {
		return false
	}
	h, err := store.GetHost(ctx, e.pool, *hostID)
	if err != nil || h.GuestCIDR == nil {
		return false
	}
	pfx := h.GuestCIDR.Masked()
	return pfx.Contains(ip) && ip != pfx.Addr() && ip != pfx.Addr().Next()
}

// refuseGuestAddress counts and logs an address outside the host's range;
// the address stays out of the line (docs/ops/OBSERVABILITY.md §5).
func (e *Engine) refuseGuestAddress(p *store.Project, src string) {
	if e.m != nil {
		e.m.HostReportsRefused.WithLabelValues("foreign_guest").Inc()
	}
	host := ""
	if p.HostID != nil {
		host = p.HostID.String()
	}
	e.log.Warn("host reports an address outside its guest range", "event", "foreign_guest", "from", src, "host_id", host, "project_id", p.ID.String())
}

func (e *Engine) recordGuestAddress(ctx context.Context, p *store.Project, ipStr string, cidRaw uint32, src string, exceptOp *uuid.UUID) {
	if p.GuestID == nil {
		return
	}
	ip, err := netip.ParseAddr(ipStr)
	if err != nil {
		return // no address for this guest, or a hostd too old to send one
	}
	var cid *int32
	if c := int32(cidRaw); c != 0 {
		cid = &c
	}
	if !e.guestAddrOnHost(ctx, p.HostID, ip) {
		e.refuseGuestAddress(p, src)
		return
	}
	haveIP := p.GuestIP != nil && *p.GuestIP == ip
	haveCID := cid == nil || (p.VsockCID != nil && *p.VsockCID == *cid)
	if haveIP && haveCID {
		return
	}
	// The addresses themselves stay out of the log line
	// (docs/ops/OBSERVABILITY.md §5): ids, states and which way it moved.
	change := "learned"
	if p.GuestIP != nil {
		change = "corrected"
	}
	e.log.Info("recording the address the host reports for a guest", "event", "guest_address", "change", change, "from", src,
		"project_id", p.ID.String(), "guest_id", p.GuestID.String(), "state", p.State)
	// One statement decides and writes. The `not exists` is the guard the
	// Hello reconcile used to apply as a separate read (I-720), which an
	// op opening in between could not be seen by.
	tag, err := e.pool.Exec(ctx,
		`update projects set guest_ip = $3, vsock_cid = coalesce($4, vsock_cid)
		   where id = $1 and guest_id = $2 and destroyed_at is null
		     and not exists (
		       select 1 from ops
		        where project_id = $1 and state in ('pending', 'running')
		          and ($5::uuid is null or id <> $5))`,
		p.ID, *p.GuestID, ip.String(), cid, exceptOp)
	if err != nil {
		// A unique violation is I-723's index catching two live projects
		// claiming one address: the row stays as it was and the next
		// Hello tries again, rather than two logins relaying to one
		// guest.
		e.log.Warn("the address the host reports was not recorded", "event", "guest_address", "from", src, "project_id", p.ID.String(), "guest_id", p.GuestID.String(), "err", err.Error())
		return
	}
	// No row matched, so nothing was written and the caller's copy must
	// not pretend otherwise: an op opened, or the guest moved, or the
	// project was destroyed, between the read that produced p and now.
	// Before I-1444 the in-memory fields were set either way, which made
	// a refused write look applied for the rest of the reconcile.
	if tag.RowsAffected() == 0 {
		e.log.Info("the address the host reports was not recorded: the project moved on", "event", "guest_address", "change", "held", "from", src,
			"project_id", p.ID.String(), "guest_id", p.GuestID.String(), "state", p.State)
		return
	}
	p.GuestIP = &ip
	if cid != nil {
		p.VsockCID = cid // coalesce kept the old one when the host sent none
	}
}

// releaseGuestAddress clears the address of a guest a failed in-place
// restore destroyed, with the open-op test in the statement for the same
// reason the write has it (DECISIONS I-1444).
//
// This clears the two columns recordGuestAddress writes, so leaving it as
// a read followed by an UPDATE would have left the same window open in
// the worse direction: a running op that needs guest_ip loses it, rather
// than gaining a stale one. The caller's other two conditions stay in Go
// -- one of them is a second query -- because neither is a race; only the
// open-op test was.
func (e *Engine) releaseGuestAddress(ctx context.Context, p *store.Project) {
	if p.GuestID == nil {
		return
	}
	// Best effort, as it was: the next Hello tries again.
	tag, err := e.pool.Exec(ctx,
		`update projects set guest_ip = null, vsock_cid = null
		   where id = $1 and guest_id = $2 and state = 'error'
		     and not exists (
		       select 1 from ops
		        where project_id = $1 and state in ('pending', 'running'))`,
		p.ID, *p.GuestID)
	if err != nil {
		e.log.Warn("the address of a destroyed guest was not released", "event", "reconcile_missing", "project_id", p.ID.String(), "err", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		e.log.Info("the address of a destroyed guest was not released: the project moved on", "event", "reconcile_missing", "change", "held",
			"project_id", p.ID.String(), "guest_id", p.GuestID.String(), "state", p.State)
		return
	}
	p.GuestIP = nil
	p.VsockCID = nil
}

func settled(state string) bool {
	return state == "running" || state == "stopped" || state == "error"
}

type opError struct {
	code, msg string
	line      int
}

func (o *opError) Error() string { return o.code + ": " + o.msg }

func errCapacity() error { return &opError{code: "capacity", msg: "no host with capacity"} }

// errPlacementWait is a placement that found no host now but will on a
// later tick: a guest being stopped holds the memory it needs. The op
// stays where it is and the next tick places it again (I-408).
var errPlacementWait = errors.New("placement waits for a guest being stopped")

// errBuildWait is a build phase waiting because its host already has
// MaxHostBuilds Build commands in flight (DECISIONS I-1454).
var errBuildWait = errors.New("build waits for an in-flight build on the host")

// retryBuildQueueFull turns hostd's "build queue full" refusal during
// PhaseBuild into retryable backpressure rather than a permanently failed
// op and revision (DECISIONS I-1454).
func (e *Engine) retryBuildQueueFull(ctx context.Context, op *store.Op, code, msg string) bool {
	if currentPhase(op) != PhaseBuild || code != "insufficient_capacity" || !strings.Contains(msg, "build queue full") {
		return false
	}
	op.CommandID, op.CommandResult, op.SentAt = nil, nil, nil
	if _, err := e.pool.Exec(ctx, "update ops set command_id = null, command_result = null, sent_at = null where id = $1", op.ID); err != nil {
		e.log.Error("op build backpressure record", "event", "op_fail", "op_id", op.ID.String(), "err", err.Error())
		return false
	}
	e.log.Warn("host build queue full; waiting to retry", "event", "op_retry", "op_id", op.ID.String(), "phase", PhaseBuild)
	return true
}

// placementWaits reports whether op's failed placement is tried again:
// for up to PlacementWait from the op's creation, while a guest being
// stopped would make room (scheduler.Freeing). The first wait is logged
// once per op.
func (e *Engine) placementWaits(ctx context.Context, op *store.Op, p *store.Project) bool {
	if e.now().Sub(op.CreatedAt) >= e.cfg.PlacementWait {
		return false
	}
	t, err := e.target(ctx, e.pool, p)
	if err != nil {
		return false
	}
	ok, err := scheduler.Freeing(ctx, e.pool, t, p.Class, p.HeldBytes(), p.VolumeBytes, e.now())
	if err != nil || !ok {
		return false
	}
	if _, logged := e.placeWaiting.LoadOrStore(op.ID, true); !logged {
		e.log.Info("placement waits for a guest being stopped", "event", "schedule_wait",
			"op_id", op.ID.String(), "project_id", p.ID.String(), "class", p.Class)
	}
	return true
}

func (e *Engine) fail(ctx context.Context, op *store.Op, code, msg string) {
	e.failWithLine(ctx, op, code, msg, 0)
}

func (e *Engine) failWithLine(ctx context.Context, op *store.Op, code, msg string, line int) {
	e.failWithLines(ctx, op, code, msg, line, 0)
}

// failWithLines is failWithLine with the line in the personal layer
// (machine.nix, DECISIONS I-490) beside the fragment's.
func (e *Engine) failWithLines(ctx context.Context, op *store.Op, code, msg string, line, personalLine int) {
	if op.CommandID != nil {
		e.logs.Unbind(op.CommandID.String())
	}
	// A failed build's message carries the tail of the builder's log,
	// which goes through the same redaction as the log lines.
	msg = e.logs.Redact(op.ID, msg)
	e.logs.ClearRedactions(op.ID)
	e.placeWaiting.Delete(op.ID)
	errObj := map[string]any{"code": code, "message": msg}
	// The user reads message; the host's own wording names internal ids
	// and stays in detail for operators (I-159).
	// Whether the host this op was addressed to is one nobody expects
	// back: it changes what the sentence can honestly tell the user to do
	// (DECISIONS I-1418).
	gone := false
	if op.HostID != nil {
		if g, err := e.hostGone(ctx, *op.HostID); err == nil {
			gone = g
		}
	}
	hostMsg := msg
	human, ok := e.baseError(ctx, op, code, msg)
	if !ok {
		human, ok = humanError(op.Kind, currentPhase(op), code, msg, gone)
	}
	if ok {
		errObj["message"], errObj["detail"] = human, msg
		msg = human
	}
	// A start or create that hostd refused for memory on a host the user
	// owns names that host and hostd's own figures (I-1586).
	if code == "insufficient_capacity" && strings.Contains(hostMsg, "not enough free memory") && op.HostID != nil && op.ProjectID != nil {
		if own, ok := e.ownHostMemoryRefusal(ctx, *op.HostID, *op.ProjectID); ok {
			own += e.elsewhere(ctx, op)
			errObj["message"], errObj["detail"] = own, hostMsg
			msg = own
		}
	}
	// A Mac that had none of its memory left for a start (I-1666) says
	// it is full, by its name, and the machines to stop (I-1724).
	if code == "insufficient_capacity" && strings.Contains(hostMsg, "machines running on this host hold") && op.HostID != nil && op.ProjectID != nil {
		if own, ok := e.ownHostFullRefusal(ctx, *op.HostID, *op.ProjectID); ok {
			own += e.elsewhere(ctx, op)
			errObj["message"], errObj["detail"] = own, hostMsg
			msg = own
		}
	}
	// One refused for its cores (I-1640) names the host, the machines
	// that hold them and both ways out (I-1654).
	if code == "insufficient_capacity" && strings.Contains(hostMsg, "not enough free CPU") && op.HostID != nil && op.ProjectID != nil {
		if own, ok := e.ownHostCPURefusal(ctx, *op.HostID, *op.ProjectID); ok {
			own += e.elsewhere(ctx, op)
			errObj["message"], errObj["detail"] = own, hostMsg
			msg = own
		}
	}
	if line > 0 {
		errObj["fragment_line"] = line
	}
	if personalLine > 0 {
		errObj["personal_line"] = personalLine
	}
	// Side effects first (project state, revision status), then the op row:
	// clients poll the op row and read the project the moment it says
	// error, so the reverse order let them see a failed op on a project
	// still "creating" (CI, 2026-09-20).
	e.onFail(ctx, op, code, msg, line, personalLine)
	if _, err := e.pool.Exec(ctx, "update ops set state = 'error', error = $2, finished_at = now() where id = $1", op.ID, errObj); err != nil {
		e.log.Error("op fail record", "event", "op_fail", "op_id", op.ID.String(), "err", err.Error())
	}
	e.log.Warn("op failed", "event", "op_fail", "op_id", op.ID.String(), "kind", op.Kind, "phase", currentPhase(op), "code", code)
	e.m.OpsTotal.WithLabelValues(op.Kind, "error").Inc()
	e.m.OpsOpen.WithLabelValues(op.Kind).Dec()
	if code == "capacity" {
		e.m.ScheduleTotal.WithLabelValues("capacity").Inc()
	}
	op.State = "error"
	op.Error = errObj
	e.notifyWaiters(op)
	if f := e.finishedHook(); f != nil {
		f(ctx, op)
	}
	e.Kick()
}

func (e *Engine) finish(ctx context.Context, op *store.Op) {
	e.logs.ClearRedactions(op.ID)
	e.placeWaiting.Delete(op.ID)
	if op.Kind == KindDestroy && op.ProjectID != nil {
		// A destroy with no phases (no guest to stop or destroy) still
		// ends with the project destroyed (I-124).
		if err := e.markDestroyed(ctx, op, *op.ProjectID); err != nil {
			e.log.Error("destroy finalise", "event", "op_done", "op_id", op.ID.String(), "err", err.Error())
		}
	}
	if _, err := e.pool.Exec(ctx, "update ops set state = 'done', finished_at = now(), result = coalesce(result, '{}'::jsonb), reboot_required = $2 where id = $1", op.ID, op.RebootRequired); err != nil {
		e.log.Error("op done record", "event", "op_done", "op_id", op.ID.String(), "err", err.Error())
	}
	e.log.Info("op done", "event", "op_done", "op_id", op.ID.String(), "kind", op.Kind)
	e.m.OpsTotal.WithLabelValues(op.Kind, "done").Inc()
	e.m.OpsOpen.WithLabelValues(op.Kind).Dec()
	if op.Kind == "build" || op.Kind == "create" {
		if op.StartedAt != nil {
			e.m.BuildDuration.WithLabelValues("ok").Observe(e.now().Sub(*op.StartedAt).Seconds())
		}
	}
	op.State = "done"
	e.notifyWaiters(op)
	if e.connectors != nil && op.ProjectID != nil {
		e.connectors.OpFinished(ctx, op.Kind, *op.ProjectID)
	}
	if f := e.finishedHook(); f != nil {
		f(ctx, op)
	}
	e.Kick()
}

func (e *Engine) notifyWaiters(op *store.Op) {
	e.mu.Lock()
	ws := e.waiters[op.ID]
	delete(e.waiters, op.ID)
	e.mu.Unlock()
	for _, w := range ws {
		close(w)
	}
}

// Wait blocks until the op finishes or ctx ends and returns the row.
func (e *Engine) Wait(ctx context.Context, id uuid.UUID) (*store.Op, error) {
	for {
		op, err := store.GetOp(ctx, e.pool, id)
		if err != nil {
			return nil, err
		}
		if op.State == "done" || op.State == "error" {
			return op, nil
		}
		ch := make(chan struct{})
		e.mu.Lock()
		e.waiters[id] = append(e.waiters[id], ch)
		e.mu.Unlock()
		removeWaiter := func() {
			e.mu.Lock()
			ws := e.waiters[id]
			for i, w := range ws {
				if w == ch {
					ws = append(ws[:i], ws[i+1:]...)
					break
				}
			}
			if len(ws) == 0 {
				delete(e.waiters, id)
			} else {
				e.waiters[id] = ws
			}
			e.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			removeWaiter()
			return op, ctx.Err()
		case <-ch:
		case <-time.After(time.Second):
			removeWaiter()
		}
	}
}

// setResult merges fields into ops.result.
func (e *Engine) setResult(ctx context.Context, op *store.Op, fields map[string]any) error {
	_, err := e.pool.Exec(ctx, "update ops set result = coalesce(result, '{}'::jsonb) || $2::jsonb where id = $1", op.ID, fields)
	return err
}

// SetOnFinished installs the hook called after an op reaches done or error.
// Safe to call while the engine is running.
// SetTriggers gives the engine the trigger set to deliver, as app.go
// installs the other sinks after New.
func (e *Engine) SetTriggers(t TriggerSet) { e.triggers = t }

// SetConnectors installs the connector set (DECISIONS I-1860). Call it
// before Run.
func (e *Engine) SetConnectors(c ConnectorSet) { e.connectors = c }

// SetFleetPolicy gives the engine the plan question placement asks
// (DECISIONS I-1366), installed after New as the other sinks are.
func (e *Engine) SetFleetPolicy(f FleetPolicy) { e.fleet = f }

// SetThawer gives the engine the gate a frozen machine's wake passes
// (DECISIONS I-1934).
func (e *Engine) SetThawer(t Thawer) { e.thaw = t }

// target is who a placement is for: the project's account, what the
// project asked for, and whether its plan sells fleet memory
// (DECISIONS I-1366).
func (e *Engine) target(ctx context.Context, q store.Querier, p *store.Project) (scheduler.Target, error) {
	t := scheduler.Target{
		Account:         p.UserID,
		Hosted:          p.Placement == "hosted",
		Fleet:           true,
		Runtime:         store.NormalizeRuntime(p.GuestRuntime),
		ThawHeadroomPct: e.cfg.ThawHeadroomPct,
		GPU:             p.GPU,
	}
	if t.Runtime == store.RuntimeErofs {
		arches, err := ErofsHostArches(ctx, q)
		if err != nil {
			return t, err
		}
		t.Arches = arches
	}
	if e.fleet == nil {
		return t, nil
	}
	ok, err := e.fleet.FleetAllowed(ctx, q, p.UserID)
	if err != nil {
		return t, err
	}
	t.Fleet = ok
	return t, nil
}

func (e *Engine) SetOnFinished(f func(ctx context.Context, op *store.Op)) {
	e.onFinishedMu.Lock()
	defer e.onFinishedMu.Unlock()
	e.onFinished = f
}

func (e *Engine) finishedHook() func(ctx context.Context, op *store.Op) {
	e.onFinishedMu.RLock()
	defer e.onFinishedMu.RUnlock()
	return e.onFinished
}

// logsLines is a phase whose command streams BuildLog lines into the op's
// log: a build's Nix output, and an apply_config's, which on an erofs
// guest carries guestd's ApplyMenu lines (DECISIONS I-1536). Without the
// binding the store refuses every line, and a menu change showed nothing
// between its start and its end. A create and a start also say how much of
// the base image is there while they wait for it (I-2677).
func logsLines(phase string) bool {
	return phase == PhaseBuild || phase == PhaseApplyConfig || phase == PhaseCreateGuest || phase == PhaseStartGuest
}
