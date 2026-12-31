// Package triggers owns a project's triggers and their runs
// (docs/features/triggers.md, DECISIONS I-1248..I-1262): the rows the CLI
// and the dashboard write, the clock that fires a schedule, the hand-off
// row a fire travels on, and the runs a machine reports back.
//
// Two things are deliberately absent from every row here. A trigger's
// prompt is a file in the machine and the row holds its path; an event's
// payload is a file in the machine and the row holds how many bytes there
// were. The privacy policy's sentence — repose never records the prompts
// you give an agent — is kept by the schema, not by a convention
// (I-1248).
//
// What is here as tenant content is a run's summary (the agent's own
// `repose-notify --done` words) and the one free-text reason, a gate's
// last line of stderr. Both are shown to the owner and never logged.
//
// A fire is a row and not a call. The api runs as two processes and only
// API_MODE=grpc holds a host's stream (I-87, I-163); I-1162 is the
// morning `say` answered machine_unreachable for every message because
// the http process sent the command. So the clock tick and the http
// process both write a `pending` run, and a worker in the grpc process
// claims it and sends RunTrigger.
package triggers

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/webhooks"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/triggerrun"
	"github.com/heracraft/repose/internal/triggerspec"
)

// The limits of features/triggers.md §10 (I-1262).
const (
	// MaxTriggers is the triggers one project may have.
	MaxTriggers = 20
	// RunsKept is how many runs a trigger keeps, which is what a route
	// keeps deliveries (I-1110).
	RunsKept = 20
	// MaxConcurrency is the most runs of one trigger that may work at
	// once. A `tiny` is held to one by ClampConcurrency.
	MaxConcurrency = 3
	// PayloadsKept is how many of a trigger's payloads the guest holds,
	// which is the runs it keeps: a surviving run with bytes has its
	// payload, so `payload_kept` is read off `payload_bytes` and is not a
	// flag anything has to clear.
	PayloadsKept = 20
	// DefaultTimeout and MaxTimeout bound a run.
	DefaultTimeout = time.Hour
	MaxTimeout     = 24 * time.Hour
	// SummaryCap and ReasonCap bound the two tenant-content fields.
	SummaryCap = 1 << 10
	ReasonCap  = 200
	// FiresPerHour is the most runs a route trigger is admitted an hour.
	// The receiver enforces it; the api carries it so one number is
	// written once.
	FiresPerHour = 60
	// PayloadCap is the webhook body cap, which bounds what a guest may
	// report a run's payload as.
	PayloadCap = 1 << 20
	// PromptPathCap bounds a stored prompt path.
	PromptPathCap = 200
	// WorkingGrace is the api's backstop: how long past a run's timeout
	// the api waits before giving up on a `working` row nobody has
	// reported. It is not a second timeout — the guest owns that, kills
	// the window itself, and stops the run's clock while a
	// `repose-ask` waits for the owner (I-1256), so a run may honestly
	// be open far longer than timeout_s. This is the "nobody has told
	// me anything in hours" case: a machine that went away, or a report
	// the notify budget dropped.
	WorkingGrace = 2 * time.Hour
)

// Stale is how long a row may sit in the hand-off, measured from the
// moment the worker last took it or put it back, before the worker fails
// it: past every waiter's window, so a fire cannot reach a machine long
// after the sender was told it did not (say's rule, I-1162).
//
// It is three passes and not one: at 40 seconds the pass that requeued a
// run to start its machine failed that same run on the next pass, and a
// `sending` row whose guest woke, ran a 10-second gate and answered was
// failed `unreachable` while its agent worked. A hand-off nobody takes
// for three passes is a worker that is gone, which is what this is for.
const Stale = 3 * TickInterval

// MaxWait is the ceiling on the whole hand-off, so a run that keeps
// waiting for something that never comes — a machine whose start never
// finishes, a project stuck in `starting` — ends instead of being put
// back for ever. Stale cannot see it, because every requeue restarts
// Stale's clock.
const MaxWait = 10 * time.Minute

// PromptCap is the prompt's own cap, the runner's: a file over it is
// `prompt_too_large`, so the api refuses the same size the machine
// would (I-1266).
const PromptCap = 64 << 10

// PromptHandoff is how long a prompt typed in a browser waits in the api
// for the machine. After it the text is forgotten whether the machine
// took it or not, and the trigger's first fire says the prompt file is
// missing, which is a row the user reads.
const PromptHandoff = 10 * time.Minute

// Kinds of trigger.
const (
	KindRoute    = "route"
	KindSchedule = "schedule"
)

// The states, sources and reasons are internal/triggerrun's, which hostd
// and the CLI read too: a forked copy turned two real failures into
// unbounded tenant text (I-1256).
const (
	StatePending = triggerrun.StatePending
	StateSending = triggerrun.StateSending
	StateWorking = triggerrun.StateWorking
	StateDone    = triggerrun.StateDone
	StateFailed  = triggerrun.StateFailed
	StateTimeout = triggerrun.StateTimeout
	StateSkipped = triggerrun.StateSkipped
	Queued       = triggerrun.Queued

	SourceRoute = triggerrun.SourceRoute
	SourceClock = triggerrun.SourceClock
	SourceHand  = triggerrun.SourceHand
)

// Shown and Terminal are triggerrun's.
func Shown(state string) string  { return triggerrun.Shown(state) }
func Terminal(state string) bool { return triggerrun.Terminal(state) }

// The refusals a caller turns into its own message.
var (
	ErrInvalidName      = errors.New("a trigger name matches [a-z0-9-]{1,32}")
	ErrInvalidKind      = errors.New("a trigger fires on a route or on a schedule, not both")
	ErrInvalidDedupe    = errors.New("a dedupe key is header:NAME or json:FIELD")
	ErrDedupeOnSchedule = errors.New("--dedupe reads a delivery's header or body, so a schedule has nothing to read")
	ErrInvalidWorkdir   = errors.New("a workdir is checkout, worktree-N, ~/PATH or /PATH")
	ErrInvalidPrompt    = errors.New("a prompt path is relative to the working directory, with no `..` in it")
	ErrInvalidAgent     = errors.New("an agent is claude, codex, opencode, gemini, agy or pi")
	ErrInvalidTimeout   = fmt.Errorf("a timeout is 0 or up to %s", MaxTimeout)
	ErrAtPromptOnPi     = errors.New("pi reads a prompt that begins with @ as a file, so it cannot be a trigger's prompt")
	ErrPromptTooLarge   = fmt.Errorf("a prompt is at most %d bytes", PromptCap)
	ErrTooMany          = fmt.Errorf("a project may have %d triggers", MaxTriggers)
	ErrNotFound         = errors.New("no such trigger")
	ErrNoDoor           = errors.New("a new trigger fires on a route (--route) or on a schedule (--every)")
	ErrRunNotFound      = errors.New("no such run")
	ErrPayloadGone      = errors.New("that run's payload is no longer kept")
	ErrPayloadPath      = errors.New("a payload path is the file `repose triggers fire --payload` writes")
	ErrHerdr            = errors.New("a trigger starts an agent in a tmux window, which this machine does not run (it runs herdr)")
	ErrHeadlessAgy      = errors.New("agy (Antigravity CLI) has no one-shot form, so its trigger cannot be headless")
)

var (
	nameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	headerRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	jsonFldRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	workdirRe = regexp.MustCompile(`^(checkout|worktree-[1-9][0-9]?|~/[^\x00]{1,200}|/[^\x00]{1,200})$`)
)

// Agents are the six the base installs, as `repose run --agent` takes
// them.
var Agents = map[string]bool{"claude": true, "codex": true, "opencode": true, "gemini": true, "agy": true, "pi": true}

// inputErrors are the refusals a caller caused, which every surface
// turns into `invalid` and exit 2 rather than a 500 (round 3's blocker:
// a typed `--notify maybe` answered `internal`).
var inputErrors = []error{
	ErrInvalidName, ErrInvalidKind, ErrInvalidDedupe, ErrDedupeOnSchedule,
	ErrInvalidWorkdir, ErrInvalidPrompt, ErrInvalidAgent, ErrInvalidTimeout,
	ErrAtPromptOnPi, ErrPromptTooLarge, ErrTooMany, ErrPayloadPath, ErrPayloadGone, ErrNoDoor, ErrHerdr,
	ErrHeadlessAgy,
	// A route name and the route cap are the webhooks store's refusals,
	// which a trigger's `--route` can cause.
	webhooks.ErrInvalidName, webhooks.ErrTooMany,
}

// IsInputError reports whether err is one of the caller's own, including
// the plain ones Validate builds with errors.New.
func IsInputError(err error) bool {
	for _, e := range inputErrors {
		if errors.Is(err, e) {
			return true
		}
	}
	return errors.Is(err, triggerspec.ErrSpec) || errors.Is(err, errBadField)
}

// errBadField is the parent of Validate's one-line refusals, so a caller
// can tell a field it got wrong from an api that is broken.
var errBadField = errors.New("invalid field")

// ValidName reports whether name is a usable trigger name.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// ClampConcurrency holds a class to the agents its memory fits: a `tiny`
// is 2 GB, which holds one agent and one browser (I-1262).
func ClampConcurrency(class string, n int) int {
	if n < 1 {
		n = 1
	}
	if n > MaxConcurrency {
		n = MaxConcurrency
	}
	if class == "tiny" && n > 1 {
		return 1
	}
	return n
}

// PayloadDir is where `fire --payload` writes, and the only place a
// payload path may name: the api hands the path to the machine, so it is
// bounded to the trigger's own folder (I-1248).
func PayloadDir(name string) string { return "~/.repose/triggers/" + name + "/" }

// FirePayloadPath is the file `repose triggers fire --payload` writes.
func FirePayloadPath(name string) string { return PayloadDir(name) + "fire-payload" }

// ValidPayloadPath reports whether a path is the one `fire --payload`
// writes for that trigger.
func ValidPayloadPath(name, path string) bool { return path == FirePayloadPath(name) }

// ValidPromptPath bounds a prompt path: relative to the working
// directory, no `..`, no absolute path, no NUL. The prompt is the user's
// own file in their own machine, so this is not a privilege boundary; it
// keeps a stored path a path (features/triggers.md §2) and keeps
// `/etc/shadow` out of a row and a window's argv.
func ValidPromptPath(p string) bool {
	if p == "" || len(p) > PromptPathCap {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, "\x00") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

// ValidDedupe reads `header:NAME` or `json:FIELD`.
func ValidDedupe(s string) bool {
	kind, rest, ok := strings.Cut(s, ":")
	if !ok {
		return false
	}
	switch kind {
	case "header":
		return headerRe.MatchString(rest)
	case "json":
		return jsonFldRe.MatchString(rest)
	}
	return false
}

// Trigger is one row, with the newest run and the route's name where it
// has one.
type Trigger struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	Name      string
	Kind      string

	RouteID   *uuid.UUID
	RouteName string
	// RouteMade is whether `triggers add` made that route, which decides
	// whether `rm` takes it away again.
	RouteMade bool

	Spec     string
	Zone     string
	AnchorAt *time.Time
	NextAt   *time.Time

	PromptPath  string
	Workdir     string
	Agent       string
	TimeoutS    int
	Concurrency int
	Gate        string
	Dedupe      string
	Notify      string
	Enabled     bool
	AllowStart  bool
	StopAfter   bool
	CatchUp     bool
	// Headless runs the agent's one-shot form (I-1941).
	Headless  bool
	CreatedAt time.Time
	UpdatedAt time.Time

	// Last is the newest run, or nil for a trigger that never fired.
	Last *Run
}

// PayloadKept reports whether `fire --run` can replay this run: the
// guest keeps a payload for as long as the api keeps the run, so a row
// that survived retention and had bytes has its file (I-1262).
func (r Run) PayloadKept() bool { return r.PayloadBytes > 0 }

// Run is one run of a trigger.
type Run struct {
	ID           uuid.UUID
	ProjectID    uuid.UUID
	TriggerID    *uuid.UUID
	TriggerName  string
	Source       string
	State        string
	Reason       string
	Summary      string
	LinkURL      string
	LinkLabel    string
	Window       string
	DedupeKey    string
	DeliveryID   *uuid.UUID
	PayloadBytes int64
	// Skips is how many refusals this row stands for: an edge-side
	// refusal coalesces into one row per trigger, reason and hour
	// (I-1254), so a week of deliveries to a stopped machine cannot
	// evict the runs that ran.
	Skips          int
	StartedMachine bool
	// PayloadPath and DryRun are what the fire asked for, kept on the
	// row because the row is the hand-off between the api's two
	// processes (I-1162).
	PayloadPath string
	DryRun      bool
	// PayloadRun is the run whose payload this one replays: a fire's
	// `payload_run`, shown as `replay_of` (I-1898).
	PayloadRun *uuid.UUID
	// DuplicateOf is, on a duplicate skip, the run that first let the
	// event in; on the hour's coalesced row, the latest one (I-1898).
	DuplicateOf *uuid.UUID
	CommandID   *uuid.UUID
	StartedAt   *time.Time
	FinishedAt  *time.Time
	CreatedAt   time.Time
	// ProjectSlug is set only by the cross-project listing (AllRuns),
	// where a row has to say which machine it ran on.
	ProjectSlug string
	// Headless reports whether this run uses the agent's one-shot form
	// (DECISIONS I-2782), derived from its trigger (and false for ws: threads).
	Headless bool
}

// Input is what a caller asks for. A nil pointer leaves a field as it is
// on a trigger that already exists, which is what `add` on an existing
// name does (the webhooks rule, I-1110).
type Input struct {
	Name string
	Kind string

	Route string
	Spec  string
	Zone  string

	PromptPath *string
	// Prompt is the prompt's TEXT, which a browser types and has no SSH
	// to write with (I-1266). It is never stored on the trigger row and
	// never logged: the api carries it to the machine and forgets it.
	Prompt      *string
	Workdir     *string
	Agent       *string
	TimeoutS    *int
	Concurrency *int
	Gate        *string
	Dedupe      *string
	Notify      *string
	Enabled     *bool
	AllowStart  *bool
	StopAfter   *bool
	CatchUp     *bool
	Headless    *bool
}

// Validate checks everything that does not need the database. class is
// the project's class, for ClampConcurrency; zone is the caller's zone
// for a spec that names none (I-104's order: the spec, then the project,
// then the laptop, then UTC — the caller resolves the first three and
// passes what is left).
func (in *Input) Validate(class string) (triggerspec.Spec, error) {
	var spec triggerspec.Spec
	if !ValidName(in.Name) {
		return spec, ErrInvalidName
	}
	switch {
	case in.Kind == "" && in.Route == "" && in.Spec == "":
		// The door is left as it is: `repose triggers on|off`, and an
		// `add` on a trigger that exists which names only flags. The
		// store refuses this for a name that does not exist.
	case in.Kind == KindRoute && in.Spec == "":
		if !webhooks.ValidName(in.Route) {
			return spec, webhooks.ErrInvalidName
		}
	case in.Kind == KindSchedule && in.Route == "":
		s, err := triggerspec.Parse(in.Spec, in.Zone)
		if err != nil {
			return spec, err
		}
		spec = s
	default:
		return spec, ErrInvalidKind
	}
	if in.Workdir != nil && !workdirRe.MatchString(*in.Workdir) {
		return spec, ErrInvalidWorkdir
	}
	if in.PromptPath != nil && !ValidPromptPath(*in.PromptPath) {
		return spec, ErrInvalidPrompt
	}
	if in.Prompt != nil && len(*in.Prompt) > PromptCap {
		return spec, ErrPromptTooLarge
	}
	// pi reads a prompt that begins with @ as a file to include, so the
	// one prompt form it refuses is caught while the user is still
	// typing rather than at 03:00 (I-780). The CLI checks the same pair.
	if in.Prompt != nil && in.Agent != nil && *in.Agent == "pi" &&
		strings.HasPrefix(strings.TrimSpace(*in.Prompt), "@") {
		return spec, ErrAtPromptOnPi
	}
	if in.Agent != nil && *in.Agent != "" && !Agents[*in.Agent] {
		return spec, ErrInvalidAgent
	}
	// 0 is the ceiling, which is what `--timeout 0` means in the help
	// and the docs. It is normalized here rather than meant three ways:
	// the runner read 0 as "never kill it", and the api's backstop then
	// buried the run at two hours as `unreachable`.
	if in.TimeoutS != nil && *in.TimeoutS == 0 {
		max := int(MaxTimeout.Seconds())
		in.TimeoutS = &max
	}
	if in.TimeoutS != nil && (*in.TimeoutS < 0 || time.Duration(*in.TimeoutS)*time.Second > MaxTimeout) {
		return spec, ErrInvalidTimeout
	}
	if in.Notify != nil && *in.Notify != "failed" && *in.Notify != "never" {
		return spec, fmt.Errorf("%w: --notify is failed or never", errBadField)
	}
	if in.Dedupe != nil && *in.Dedupe != "" {
		if !ValidDedupe(*in.Dedupe) {
			return spec, ErrInvalidDedupe
		}
		// A dedupe key is read off a delivery, so a schedule carrying one
		// is a flag that can never do anything.
		if in.Kind == KindSchedule {
			return spec, ErrDedupeOnSchedule
		}
	}
	if in.Concurrency != nil {
		n := ClampConcurrency(class, *in.Concurrency)
		if *in.Concurrency < 1 || *in.Concurrency > MaxConcurrency {
			return spec, fmt.Errorf("%w: --concurrency is 1 to %d", errBadField, MaxConcurrency)
		}
		in.Concurrency = &n
	}
	return spec, nil
}

// Store is the service behind the triggers.
type Store struct {
	pool  *db.Pool
	hooks *webhooks.Store
	// m counts a run when it ends (DECISIONS I-1256); nil counts none.
	m *metrics.M
	// events raises the endings the api writes itself, as
	// internal/api/questions raises a question's (I-1256). nil raises
	// none, which is a store in a test that is not watching for them.
	events *events.Ingest
	// done is what runs when an ending the api wrote itself is written:
	// app.StopAfterRun, so `--stop-after` holds for the endings the
	// machine never reports (a skip, a stale hand-off, a stop).
	done func(ctx context.Context, runID uuid.UUID)
	now  func() time.Time
}

// SetEvents gives the store the ingest, which app.go installs after New
// because the ingest is built first; SetMetrics gives it the registry.
func (s *Store) SetEvents(e *events.Ingest) { s.events = e }
func (s *Store) SetMetrics(m *metrics.M)    { s.m = m }

// SetDone gives the store what to run when it writes an ending itself,
// which is the same `--stop-after` the guest's own report triggers.
func (s *Store) SetDone(f func(ctx context.Context, runID uuid.UUID)) { s.done = f }

// counted records a run that ended: the door it came in and how it
// went, and how long it took when it worked.
func (s *Store) counted(r Run) {
	if s.m == nil || !Terminal(r.State) {
		return
	}
	s.m.TriggerRuns.WithLabelValues(r.Source, r.State).Inc() // label `kind`
	if r.StartedAt != nil && r.FinishedAt != nil {
		s.m.TriggerRunSeconds.Observe(r.FinishedAt.Sub(*r.StartedAt).Seconds())
	}
}

// New builds a store. hooks may be nil on an api with no webhook routes
// configured, and a route trigger is then refused rather than half made.
func New(pool *db.Pool, hooks *webhooks.Store) *Store {
	return &Store{pool: pool, hooks: hooks, now: time.Now}
}

// SetNow is for tests.
func (s *Store) SetNow(f func() time.Time) { s.now = f }

const selectTrigger = `select t.id, t.project_id, t.name, t.kind, t.route_id, coalesce(r.name, ''), t.route_made,
		coalesce(t.spec, ''), coalesce(t.zone, ''), t.anchor_at, t.next_at,
		t.prompt_path, t.workdir, coalesce(t.agent, ''), t.timeout_s, t.concurrency,
		coalesce(t.gate, ''), coalesce(t.dedupe, ''), t.notify,
		t.enabled, t.allow_start, t.stop_after, t.catch_up, t.headless, t.created_at, t.updated_at
	from triggers t left join webhook_routes r on r.id = t.route_id`

func scanTrigger(rows pgx.Rows) (Trigger, error) {
	var t Trigger
	err := rows.Scan(&t.ID, &t.ProjectID, &t.Name, &t.Kind, &t.RouteID, &t.RouteName, &t.RouteMade,
		&t.Spec, &t.Zone, &t.AnchorAt, &t.NextAt,
		&t.PromptPath, &t.Workdir, &t.Agent, &t.TimeoutS, &t.Concurrency,
		&t.Gate, &t.Dedupe, &t.Notify,
		&t.Enabled, &t.AllowStart, &t.StopAfter, &t.CatchUp, &t.Headless, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

// List returns a project's triggers by name, each with its newest run.
func (s *Store) List(ctx context.Context, projectID uuid.UUID) ([]Trigger, error) {
	rows, err := s.pool.Query(ctx, selectTrigger+` where t.project_id = $1 order by t.name`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Trigger
	for rows.Next() {
		t, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	last, err := s.lastRuns(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if r, ok := last[out[i].ID]; ok {
			out[i].Last = r
		}
	}
	return out, nil
}

// Get returns one trigger by name.
func (s *Store) Get(ctx context.Context, projectID uuid.UUID, name string) (Trigger, error) {
	rows, err := s.pool.Query(ctx, selectTrigger+` where t.project_id = $1 and t.name = $2`, projectID, name)
	if err != nil {
		return Trigger{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Trigger{}, err
		}
		return Trigger{}, ErrNotFound
	}
	t, err := scanTrigger(rows)
	if err != nil {
		return Trigger{}, err
	}
	rows.Close()
	last, err := s.lastRun(ctx, t.ID)
	if err != nil {
		return Trigger{}, err
	}
	t.Last = last
	return t, nil
}

// lastRun is one trigger's newest run.
func (s *Store) lastRun(ctx context.Context, triggerID uuid.UUID) (*Run, error) {
	rows, err := s.pool.Query(ctx, `select `+runColsR+`, `+runHeadlessExpr+runFromJoin+`
		where r.trigger_id = $1 order by r.created_at desc limit 1`, triggerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	r, err := scanRunHeadless(rows)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// lastRuns is the newest run of each of a project's triggers, in one
// query: a list of twenty triggers is not twenty round trips.
func (s *Store) lastRuns(ctx context.Context, projectID uuid.UUID) (map[uuid.UUID]*Run, error) {
	rows, err := s.pool.Query(ctx, `select distinct on (r.trigger_id) `+runColsR+`, `+runHeadlessExpr+runFromJoin+`
		where r.project_id = $1 and r.trigger_id is not null
		order by r.trigger_id, r.created_at desc`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]*Run{}
	for rows.Next() {
		r, err := scanRunHeadless(rows)
		if err != nil {
			return nil, err
		}
		if r.TriggerID != nil {
			run := r
			out[*r.TriggerID] = &run
		}
	}
	return out, rows.Err()
}

const runCols = `id, project_id, trigger_id, trigger_name, source, state, coalesce(reason, ''),
	coalesce(summary, ''), coalesce(link_url, ''), coalesce(link_label, ''),
	coalesce(tmux_window, ''), coalesce(dedupe_key, ''), delivery_id,
	payload_bytes, skips, started_machine, coalesce(payload_path, ''), dry_run, payload_run,
	duplicate_of, command_id, started_at, finished_at, created_at`

// runColsR is runCols with every column qualified to the run, for the
// one query that joins `projects` onto `trigger_runs`. The two tables
// share `id`, `state` and `created_at`, so the unqualified list is
// "column reference \"id\" is ambiguous" (SQLSTATE 42702) — which is
// how the cross-project listing shipped answering 500 to every call
// (2026-11-17, found by the release's own live check). The two lists
// are held to the same columns in the same order by
// TestTheJoinedColumnListIsTheOtherOne.
const runColsR = `r.id, r.project_id, r.trigger_id, r.trigger_name, r.source, r.state, coalesce(r.reason, ''),
	coalesce(r.summary, ''), coalesce(r.link_url, ''), coalesce(r.link_label, ''),
	coalesce(r.tmux_window, ''), coalesce(r.dedupe_key, ''), r.delivery_id,
	r.payload_bytes, r.skips, r.started_machine, coalesce(r.payload_path, ''), r.dry_run, r.payload_run,
	r.duplicate_of, r.command_id, r.started_at, r.finished_at, r.created_at`

// RunColsForTest and RunColsRForTest are the two column lists, for the
// test that holds them to the same columns in the same order.
const RunColsForTest, RunColsRForTest = runCols, runColsR

const runHeadlessExpr = `case when r.tmux_window like 'ws:%' then false else coalesce(t.headless, false) end`
const runFromJoin = ` from trigger_runs r left join triggers t on t.id = r.trigger_id`

// scanRunWith reads a run and one more column, for a query that joins
// something onto it.
func scanRunWith(rows pgx.Rows, r *Run, extra *string) error {
	return rows.Scan(&r.ID, &r.ProjectID, &r.TriggerID, &r.TriggerName, &r.Source, &r.State,
		&r.Reason, &r.Summary, &r.LinkURL, &r.LinkLabel, &r.Window, &r.DedupeKey, &r.DeliveryID,
		&r.PayloadBytes, &r.Skips, &r.StartedMachine, &r.PayloadPath, &r.DryRun, &r.PayloadRun,
		&r.DuplicateOf, &r.CommandID, &r.StartedAt, &r.FinishedAt, &r.CreatedAt, extra)
}

func scanRun(rows pgx.Rows) (Run, error) {
	var r Run
	err := rows.Scan(&r.ID, &r.ProjectID, &r.TriggerID, &r.TriggerName, &r.Source, &r.State,
		&r.Reason, &r.Summary, &r.LinkURL, &r.LinkLabel, &r.Window, &r.DedupeKey, &r.DeliveryID,
		&r.PayloadBytes, &r.Skips, &r.StartedMachine, &r.PayloadPath, &r.DryRun, &r.PayloadRun,
		&r.DuplicateOf, &r.CommandID, &r.StartedAt, &r.FinishedAt, &r.CreatedAt)
	return r, err
}

func scanRunHeadless(rows pgx.Rows) (Run, error) {
	var r Run
	err := rows.Scan(&r.ID, &r.ProjectID, &r.TriggerID, &r.TriggerName, &r.Source, &r.State,
		&r.Reason, &r.Summary, &r.LinkURL, &r.LinkLabel, &r.Window, &r.DedupeKey, &r.DeliveryID,
		&r.PayloadBytes, &r.Skips, &r.StartedMachine, &r.PayloadPath, &r.DryRun, &r.PayloadRun,
		&r.DuplicateOf, &r.CommandID, &r.StartedAt, &r.FinishedAt, &r.CreatedAt, &r.Headless)
	return r, err
}

func scanRunHeadlessWith(rows pgx.Rows, r *Run, extra *string) error {
	return rows.Scan(&r.ID, &r.ProjectID, &r.TriggerID, &r.TriggerName, &r.Source, &r.State,
		&r.Reason, &r.Summary, &r.LinkURL, &r.LinkLabel, &r.Window, &r.DedupeKey, &r.DeliveryID,
		&r.PayloadBytes, &r.Skips, &r.StartedMachine, &r.PayloadPath, &r.DryRun, &r.PayloadRun,
		&r.DuplicateOf, &r.CommandID, &r.StartedAt, &r.FinishedAt, &r.CreatedAt, &r.Headless, extra)
}

// AllRuns lists the user's runs across every project, newest first, each
// with its project's slug. "What did my agents do last night" is the
// question the whole layer exists for, and a per-project listing cannot
// answer it: `repose triggers runs --all` and the dashboard read this,
// as they read the cross-project listings of questions and snapshots.
func (s *Store) AllRuns(ctx context.Context, userID uuid.UUID, limit int) ([]Run, error) {
	if limit < 1 || limit > 200 {
		limit = RunsKept
	}
	rows, err := s.pool.Query(ctx, `select `+runColsR+`, `+runHeadlessExpr+`, p.slug
		from trigger_runs r
		left join triggers t on t.id = r.trigger_id
		join projects p on p.id = r.project_id
		where p.user_id = $1 and p.state <> 'destroyed'
		order by r.created_at desc limit $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := scanRunHeadlessWith(rows, &r, &r.ProjectSlug); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Runs lists a project's runs, newest first. trigger empty means every
// trigger's.
func (s *Store) Runs(ctx context.Context, projectID uuid.UUID, trigger string, limit int) ([]Run, error) {
	if limit < 1 || limit > 200 {
		limit = RunsKept
	}
	q := `select ` + runColsR + `, ` + runHeadlessExpr + runFromJoin + ` where r.project_id = $1`
	args := []any{projectID}
	if trigger != "" {
		// By the trigger's id, which is what trigger_runs_trigger holds;
		// the name is kept on the row for a run whose trigger is gone,
		// and such a run is nobody's to list by name.
		q += ` and (r.trigger_id = (select id from triggers where project_id = $1 and name = $2)
			or (r.trigger_id is null and r.trigger_name = $2))`
		args = append(args, trigger)
	}
	q += fmt.Sprintf(` order by r.created_at desc limit %d`, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRunHeadless(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRun returns one run of a project.
func (s *Store) GetRun(ctx context.Context, projectID, runID uuid.UUID) (Run, error) {
	rows, err := s.pool.Query(ctx, `select `+runColsR+`, `+runHeadlessExpr+runFromJoin+` where r.project_id = $1 and r.id = $2`, projectID, runID)
	if err != nil {
		return Run{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Run{}, err
		}
		return Run{}, ErrRunNotFound
	}
	return scanRunHeadless(rows)
}
