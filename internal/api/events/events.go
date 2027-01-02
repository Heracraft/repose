// Package events ingests hostd Event messages and the edge's HTTP hook
// path into the events table (05-control-plane-api.md §5.4, §5.9;
// 13-notifications.md §5.5): agent events are deduped, get an outbox row
// per enabled channel, and are rate-capped per project; guest state
// changes update the project; snapshot_done inserts a snapshots row;
// host warnings are logged and counted.
package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/msglink"
)

// Kinds that reach the user's channels. A turn end (completed) is an
// event and sets the agent's state, and notifies nobody: an agent says it
// is done on purpose with agent_done (DECISIONS I-688). base_updated is
// an event and notifies nobody either: a base that reached the machine
// asks nothing of the owner (DECISIONS I-1094); base_update_failed, which
// leaves the machine on its old base, still does. A permission prompt
// (needs_input) is an event, sets the agent's state and is in Messages,
// and notifies nobody (DECISIONS I-1744).
var notifyKinds = map[string]bool{
	"error":           true,
	"billing_stopped": true, "base_update_failed": true, "snapshot_failed": true, "host_moved": true,
	"destroy_failed": true,
	// A stop or freeze that failed; the CLI returned when it began (I-710, I-2587).
	"stop_failed":          true,
	"power_cut":            true, // a machine that did not shut down when asked (I-2717)
	"freeze_failed":        true,
	"notifications_paused": true,
	// A guest stopped because a miner was running (DECISIONS I-239).
	"abuse_stopped": true,
	// A machine on a host the user owns that repose stopped when the
	// host ran out of memory (DECISIONS I-1632, I-1650).
	OOMStoppedKind: true,
	// The whole machine ran out of memory and the kernel killed a
	// process in it, at most one an hour per project (DECISIONS I-1943).
	OOMKilledKind: true,
	// A machine on a host the user owns that repose stopped because it
	// was filling the host's disk pool, and the machines that ran while
	// the pool was out of space (DECISIONS I-1992).
	DiskStoppedKind: true, DiskErrorsKind: true,
	// A frozen machine that did not wake, its memory kept (I-2733).
	WakeFailedKind: true,
	// A machine that keeps crashing, once (DECISIONS I-2683).
	MachineCrashedKind: true,
	ConsoleBlockedKind: true,
	// repose-notify, repose-notify --done and repose-ask (DECISIONS
	// I-244, I-688).
	"agent_message": true, "agent_question": true, "agent_done": true,
	// A running machine nobody used for a day, once per idle stretch
	// (internal/api/idle, DECISIONS I-262).
	"idle_running": true,
	// A temporary machine an hour from its end, and its end (internal/api/
	// temp, DECISIONS I-347).
	"temp_expiring": true, "temp_destroyed": true,
	// A trigger's run that failed (DECISIONS I-1256). A run that ended well
	// notifies only what the agent itself sent.
	"trigger_failed": true,
	// The account's machine.nix did not build or apply on a project
	// (DECISIONS I-490).
	"personal_failed": true,
	// A start or forced reboot whose new system never reached Ready; the
	// machine runs its previous one (DECISIONS I-590).
	"boot_failed": true,
	// A connector's auto-extend gave an agent more time on a grant,
	// without asking (DECISIONS I-2050): the owner is told, as a tap
	// would have told them.
	"grant_extended": true,
}

// GuestKinds are the kinds a guest may report, over vsock or the edge's
// hook path: the hook kinds and repose-notify's message and done report
// (guestd's hooks package sends nothing else). Every other kind in notifyKinds is
// written by the api itself, and a guest that names one is refused, so a
// tenant's own code cannot send its owner mail worded as a platform notice
// or reach notifications_paused, which skips the dedupe and the hourly cap.
// KindAgentPrompted is the machine saying a `repose say` reached the
// agent's terminal (DECISIONS I-1144).
const KindAgentPrompted = "agent_prompted"

// KindAgentNotPrompted is the machine saying a `repose say` that waited
// for a turn's end was dropped without going in (DECISIONS I-1764): a
// dialog was on the screen, the window closed, or tmux kept refusing.
// It ends the waiting message with its summary, the sentence the sender
// reads, and is not stored as an event.
const KindAgentNotPrompted = "agent_not_prompted"

// agent_prompted (DECISIONS I-1144) is here too: the machine is the only
// one that knows when a `repose say` actually went into the terminal,
// because a message sent mid-turn waits for the end of the turn. It
// notifies nobody and its summary is the sender's name, never the text.
var GuestKinds = map[string]bool{"completed": true, "needs_input": true, "error": true, "agent_message": true, "agent_done": true, KindAgentPrompted: true}

// guestAgents are the agent names a guest may attribute an event to:
// guestd's six and "shell" for repose-notify and repose-ask run from a
// shell. The name reaches the notification's title and subject.
var guestAgents = map[string]bool{"claude": true, "opencode": true, "codex": true, "gemini": true, "agy": true, "pi": true, "shell": true}

// GuestAgent is the agent name to store for a guest-sourced event: the
// name itself when it is one guestd sends, else "".
func GuestAgent(name string) string {
	if guestAgents[name] {
		return name
	}
	return ""
}

// warningKinds are the host_warning kinds hostd sends, its own and the ones
// it relays from guestd (docs/interfaces/grpc-hostd.md, vsock-guestd.md).
// Any other kind is counted as "other": a label value outside a fixed set
// is a new Prometheus series per value (I-445).
var warningKinds = map[string]bool{
	"pool_high": true, "store_high": true, "build_queue_deep": true, "cache_unreachable": true,
	"guestd_lost": true, "freeze_timeout": true,
	"disk_high": true, "inotify_exhausted": true, "docker_down": true, "store_path_missing": true,
	"oom": true, "tmux_down": true, "herdr_down": true, "guest_other": true,
	// A resting guest that would not resume (DECISIONS I-818). Its own
	// kind, not guestd_lost: the operator's move is a wake, not a reboot,
	// and a reboot there costs the tenant every process the pause kept.
	"guest_wake_failed": true,
	// A guest that ran while an owned host's pool was out of space
	// (DECISIONS I-1992); the owner hears it as disk_errors.
	"disk_errors": true,
	// A guest that hangs on its console (DECISIONS I-2714); the owner
	// hears it.
	ConsoleBlockedKind: true,
}

// MaxWarningDetail caps a host warning's detail in the api log.
const MaxWarningDetail = 256

// Caps on the agent name and window name stored with an event.
const (
	MaxAgent  = 32
	MaxWindow = 64
)

// GuestEventsPerHour caps the guest-raised events (agent events and
// questions) stored per project per hour. hostd already limits a guest's
// notifications; this holds whatever reaches the api (I-445).
const GuestEventsPerHour = 600

// noDedupe are kinds the user sent on purpose, one notification each: two
// messages in a minute are two messages, and a question collapsed into an
// earlier one would never be answerable.
//
// `trigger_failed` is not one of them: features/notifications.md says it
// is collapsed by the 60-second dedupe on (project, kind) "like every
// platform kind", so a trigger failing in a loop costs one notification
// a minute and not thirty. Two triggers that fail inside the same minute
// are two rows in `repose events` either way; what the dedupe collapses
// is the notification.
var noDedupe = map[string]bool{"agent_message": true, "agent_question": true, "agent_done": true, "grant_extended": true}

// dedupes says a kind collapses a repeat within DedupeWindow: the
// notifying kinds a person did not send on purpose, and a turn end and a
// permission prompt, which notify nobody but are still one event per
// burst (DECISIONS I-1744).
func dedupes(kind string) bool {
	return (notifyKinds[kind] || kind == "completed" || kind == "needs_input") && kind != "notifications_paused" && !noDedupe[kind]
}

// QuestionHandler is the question store (internal/api/questions), which
// sits on top of this package.
type QuestionHandler interface {
	// OnQuestion records a guest's question and notifies the owner; an
	// error leaves the host event unacked, so it is sent again.
	OnQuestion(ctx context.Context, ts time.Time, q *hostdv1.AgentQuestion) error
	// GuestStopped cancels the project's pending questions: the asker went
	// down with its guest.
	GuestStopped(ctx context.Context, projectID uuid.UUID) error
}

// TriggerHandler is the trigger store (internal/api/triggers), which
// sits on top of this package.
type TriggerHandler interface {
	// OnRun records a machine's TriggerRun. It answers the stored run's
	// state words, whether this report ended the run, and whether the
	// trigger wants a failure notified; an error leaves the host event
	// unacked, so it is sent again.
	OnRun(ctx context.Context, projectID uuid.UUID, ev *hostdv1.TriggerRunEvent) (summary string, ended, notify bool, err error)
	// MachineStopped ends every run that was still working when the
	// project's machine stopped.
	MachineStopped(ctx context.Context, projectID uuid.UUID) error
}

// RestingHandler is the resting service (internal/api/resting), which
// sits on top of this package. A pause and a wake are the one host event
// that raises nothing a user reads: no event row, no notification (the
// idle-pause brief's S6, DECISIONS I-484, I-485, I-818). They are
// deliberately not GuestStateChanged -- the guest's state does not
// change, and that path would cancel the project's pending questions,
// which is exactly what an answer is supposed to wake the machine for.
type RestingHandler interface {
	OnEvent(ctx context.Context, hostID uuid.UUID, e *hostdv1.GuestResting)
}

// MaxSummary is the summary cap.
const MaxSummary = 1024

// DedupeWindow collapses repeats of one event.
const DedupeWindow = 60 * time.Second

// RatePerHour is the per-project notification cap.
const RatePerHour = 30

// Ingest writes events.
type Ingest struct {
	pool        *db.Pool
	m           *metrics.M
	log         *slog.Logger
	now         func() time.Time
	questions   QuestionHandler
	resting     RestingHandler
	says        SayHandler
	triggers    TriggerHandler
	triggerDone func(ctx context.Context, runID uuid.UUID)
	// connectorAuth hears a guest's connector_auth_failed (DECISIONS
	// I-1850); nil drops it.
	connectorAuth func(ctx context.Context, projectID, connectorID uuid.UUID)
}

// SayHandler is internal/api/say's Delivered and NotDelivered: the
// machine typed a `repose say` into an agent's terminal (DECISIONS
// I-1144), or dropped one that waited (I-1764), which is what closes a
// says row that was stored waiting. nil does nothing.
type SayHandler interface {
	Delivered(ctx context.Context, projectID uuid.UUID, window string)
	NotDelivered(ctx context.Context, projectID uuid.UUID, window, why string)
}

// SetQuestions installs the question store (before serving).
func (i *Ingest) SetQuestions(q QuestionHandler) { i.questions = q }

// SetResting installs the resting service (before serving).
func (i *Ingest) SetResting(r RestingHandler) { i.resting = r }

// SetSays installs the `repose say` store (before serving).
func (i *Ingest) SetSays(s SayHandler) { i.says = s }

// SetTriggers sets the trigger store, which records a machine's runs
// (DECISIONS I-1256). nil drops a TriggerRun event, which is an api
// configured without triggers.
func (i *Ingest) SetTriggers(t TriggerHandler) { i.triggers = t }

// SetTriggerDone sets what runs when a trigger's run ends: the app's
// --stop-after path (DECISIONS I-1252). nil does nothing.
func (i *Ingest) SetTriggerDone(f func(ctx context.Context, runID uuid.UUID)) { i.triggerDone = f }

// SetConnectorAuth sets what runs when a guest reports that a direct
// connector's provider refused its token (DECISIONS I-1850): the
// connectors service checks the connector is the project's account's and
// marks it broken. nil drops the event.
func (i *Ingest) SetConnectorAuth(f func(ctx context.Context, projectID, connectorID uuid.UUID)) {
	i.connectorAuth = f
}

// New builds an ingest.
func New(pool *db.Pool, m *metrics.M, log *slog.Logger) *Ingest {
	return &Ingest{pool: pool, m: m, log: log.With("component", "api"), now: time.Now}
}

// agentIDShape is an agent_id as guestd makes it for an agent with no
// terminal (sample.WireID, DECISIONS I-1676).
var agentIDShape = regexp.MustCompile(`^a[0-9a-f]{16}$`)

// Incoming describes an event to insert.
type Incoming struct {
	// ID, when set, is the event's id; a repeat insert with it is a
	// duplicate. Questions set it so their row can name the event first.
	ID          uuid.UUID
	ProjectID   uuid.UUID
	TS          time.Time
	Kind        string
	Agent       string
	Window      string
	Summary     string
	Source      string
	HostEventID string
	// LinkURL and LinkLabel are an agent's `--link` (DECISIONS I-931);
	// Insert checks them again and drops a link that fails.
	LinkURL   string
	LinkLabel string
	// AgentID is the agent_id of an agent with no terminal the event came
	// from (DECISIONS I-1784), whose events carry its name as the window;
	// Insert keeps it only in guestd's shape.
	AgentID string
	// NoNotify writes the row and queues nothing, for an event whose
	// kind notifies but whose own source says not to: a trigger with
	// `--no-notify` (DECISIONS I-1256). The kind stays the fact, so
	// `repose events` still reads a failure as a failure.
	NoNotify bool
}

// Insert stores an event with dedupe and outbox rows. inserted is false
// when it collapsed into an earlier one or was a duplicate.
func (i *Ingest) Insert(ctx context.Context, n Incoming) (id uuid.UUID, inserted bool, err error) {
	now := i.now()
	ts := n.TS
	var skew *int
	if ts.IsZero() || ts.Sub(now).Abs() > 5*time.Minute {
		if !ts.IsZero() {
			s := int(now.Sub(ts).Seconds())
			skew = &s
		}
		ts = now
	}
	// Text columns refuse a NUL and invalid UTF-8; one such event would
	// stay unacked and come back on every reconnect.
	n.Summary = store.CleanText(n.Summary, MaxSummary)
	n.Agent = store.CleanText(n.Agent, MaxAgent)
	n.Window = store.CleanText(n.Window, MaxWindow)
	var agent, window, hostEventID *string
	if n.Agent != "" {
		agent = &n.Agent
	}
	if n.Window != "" {
		window = &n.Window
	}
	if n.HostEventID != "" {
		hostEventID = &n.HostEventID
	}
	if n.Source == "" {
		n.Source = "host"
	}
	var linkURL, linkLabel *string
	if l, err := msglink.Check(n.LinkURL, n.LinkLabel); err == nil && l.Set() {
		linkURL = &l.URL
		if l.Label != "" {
			linkLabel = &l.Label
		}
	}
	// The edge's hook path is guest-raised too and shares the vsock
	// path's hourly cap; past it the event is dropped, as on vsock.
	if n.Source == "http" {
		capped, err := i.overGuestCap(ctx, n.ProjectID)
		if err != nil || capped {
			return uuid.Nil, false, err
		}
	}
	var agentID *string
	agentIDVal := ""
	if agentIDShape.MatchString(n.AgentID) {
		agentID = &n.AgentID
		agentIDVal = n.AgentID
	}
	err = db.InTx(ctx, i.pool, func(tx db.Tx) error {
		if dedupes(n.Kind) {
			// Collapse a repeat within the window, appending a new summary.
			// Include agent_id so windowless agents never dedupe with each
			// other or swallow a same-named tmux window's event (DECISIONS I-2584).
			var prevID uuid.UUID
			var prevSummary string
			err := tx.QueryRow(ctx, `select id, summary from events where project_id = $1 and coalesce(agent,'') = $2 and kind = $3 and ts > $4 and coalesce(tmux_window,'') = $5 and coalesce(agent_id,'') = $6 order by ts desc limit 1 for update`,
				n.ProjectID, n.Agent, n.Kind, ts.Add(-DedupeWindow), n.Window, agentIDVal).Scan(&prevID, &prevSummary)
			if err == nil {
				if n.Summary != "" && !strings.Contains(prevSummary, n.Summary) {
					merged := store.CleanText(prevSummary+"\n"+n.Summary, MaxSummary)
					if _, err := tx.Exec(ctx, "update events set summary = $2 where id = $1", prevID, merged); err != nil {
						return err
					}
				}
				id = prevID
				i.m.EventsTotal.WithLabelValues("deduped").Inc()
				return nil
			}
			if !db.IsNoRows(err) {
				return err
			}
		}
		id = n.ID
		if id == uuid.Nil {
			id = store.NewID()
		}
		tag, err := tx.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, agent, tmux_window, summary, source, skew_seconds, host_event_id, link_url, link_label, agent_id) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14) on conflict do nothing`,
			id, n.ProjectID, ts, ts.Unix(), n.Kind, agent, window, n.Summary, n.Source, skew, hostEventID, linkURL, linkLabel, agentID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			i.m.EventsTotal.WithLabelValues("duplicate").Inc()
			id = uuid.Nil
			return nil
		}
		inserted = true
		i.m.EventsTotal.WithLabelValues(n.Kind).Inc()
		if !notifyKinds[n.Kind] || n.NoNotify {
			return nil
		}
		return i.enqueue(ctx, tx, id, n.ProjectID, n.Kind, ts)
	})
	return id, inserted, err
}

// enqueue writes one outbox row per enabled channel, applying the
// per-project hourly cap with a single digest event past it.
func (i *Ingest) enqueue(ctx context.Context, tx db.Tx, eventID, projectID uuid.UUID, kind string, ts time.Time) error {
	var userID uuid.UUID
	var tz *string
	if err := tx.QueryRow(ctx, "select u.id, u.tz from users u join projects p on p.user_id = u.id where p.id = $1", projectID).Scan(&userID, &tz); err != nil {
		return err
	}
	channels, err := Channels(ctx, tx, userID)
	if err != nil {
		return err
	}
	if len(channels) == 0 {
		return nil
	}
	if !capExempt[kind] {
		capped, err := i.overNotifyCap(ctx, tx, projectID, ts, tz)
		if err != nil || capped {
			return err
		}
	}
	for _, ch := range channels {
		if _, err := tx.Exec(ctx, "insert into events_outbox (event_id, channel) values ($1, $2) on conflict do nothing", eventID, ch); err != nil {
			return err
		}
	}
	return nil
}

// capExempt are the kinds the hourly cap never holds: the digest that
// says the cap is on, and the out-of-memory notice, which comes at most
// once an hour and is the one a machine killing its own agents in a loop
// must not lose to the agents' own reports (DECISIONS I-1943).
var capExempt = map[string]bool{"notifications_paused": true, OOMKilledKind: true}

// queuedSQL picks the project's events of the hour before $2 that queued
// a delivery: a row still in the outbox, or a delivery result recorded on
// the event (sent, failed, held, dropped). The outbox row alone is not
// enough, since a sent row is deleted (DECISIONS I-691: counting only the
// outbox, the cap never fired).
const queuedSQL = `from events e where e.project_id = $1 and e.ts > $2 and e.kind <> 'notifications_paused'
	and (e.delivered <> '{}'::jsonb or exists (select 1 from events_outbox o where o.event_id = e.id))`

// overNotifyCap reports whether the project already queued RatePerHour
// notifications in the hour before ts, and writes the one
// notifications_paused event of that hour when it has.
func (i *Ingest) overNotifyCap(ctx context.Context, tx db.Tx, projectID uuid.UUID, ts time.Time, tz *string) (bool, error) {
	var recent int
	if err := tx.QueryRow(ctx, "select count(*) "+queuedSQL, projectID, ts.Add(-time.Hour)).Scan(&recent); err != nil {
		return false, err
	}
	if recent < RatePerHour {
		return false, nil
	}
	i.m.EventsTotal.WithLabelValues("rate_limited").Inc()
	var paused int
	if err := tx.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'notifications_paused' and ts > $2", projectID, ts.Add(-time.Hour)).Scan(&paused); err != nil {
		return true, err
	}
	if paused > 0 {
		return true, nil
	}
	// The window slides: the cap lifts when the oldest event that keeps
	// the count at RatePerHour is an hour old.
	var oldest time.Time
	if err := tx.QueryRow(ctx, "select e.ts "+queuedSQL+" order by e.ts limit 1 offset $3", projectID, ts.Add(-time.Hour), recent-RatePerHour).Scan(&oldest); err != nil {
		return true, err
	}
	did := store.NewID()
	if _, err := tx.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary, source) values ($1, $2, $3, $4, 'notifications_paused', $5, 'api')`,
		did, projectID, ts, ts.Unix(), PausedSummary(oldest.Add(time.Hour), tz)); err != nil {
		return true, err
	}
	var userID uuid.UUID
	if err := tx.QueryRow(ctx, "select user_id from projects where id = $1", projectID).Scan(&userID); err != nil {
		return true, err
	}
	channels, err := Channels(ctx, tx, userID)
	if err != nil {
		return true, err
	}
	for _, ch := range channels {
		if _, err := tx.Exec(ctx, "insert into events_outbox (event_id, channel) values ($1, $2)", did, ch); err != nil {
			return true, err
		}
	}
	return true, nil
}

// PausedSummary is the notifications_paused text: the cap and the time it
// lifts, in the user's zone when they set one.
func PausedSummary(until time.Time, tz *string) string {
	loc := time.UTC
	if tz != nil && *tz != "" {
		if l, err := time.LoadLocation(*tz); err == nil {
			loc = l
		}
	}
	return fmt.Sprintf("%d notifications in the last hour. Paused until %s.", RatePerHour, until.In(loc).Format("15:04 MST"))
}

// OOMReason is the GuestStateChanged reason hostd sends with `stopped`
// for a guest on a host the user owns that the kernel's OOM killer
// ended (grpc-hostd.md, DECISIONS I-1626, I-1632).
const OOMReason = "oom_killed"

// OOMStoppedKind is the event, and the last_error code, of such a stop:
// the user is told which machine stopped and why, where a stopped
// machine's reason shows and on their channels (DECISIONS I-1632).
const OOMStoppedKind = "oom_stopped"

// OOMStoppedMessage is the sentence after the code: the host's name, what
// happened and what brings the machine back. The host is the user's own,
// so it is named. Who stopped it is repose: on the Mac appliance hostd's
// memory guard does it before the kernel would (I-1650), and where the
// kernel's OOM killer is faster, the machine it picks is the one hostd's
// order puts first (I-1626), so "the kernel stopped" was true of neither
// (the lab's 03:14Z run, I-1654). It does not say which machine is
// chosen: hostd takes the one whose memory grew most, and the newest only
// when none grew (I-1650), so "the machine started last" was false of a
// runaway in an older one (pass-2 B1).
func OOMStoppedMessage(host, slug string) string {
	return "stopped: your host " + host + " ran out of memory, so repose stopped " + slug +
		" to keep the others running. `repose start " + slug + "` starts it again"
}

// oomStopped records a stop the OOM killer made: last_error on the
// stopped project, which the CLI and the dashboard show as they show
// abuse_stopped, and an oom_stopped event, which notifies. A host of
// repose's never sends the reason (the fleet keeps `error`), and one that
// did is answered as any stop.
func (i *Ingest) oomStopped(ctx context.Context, hostID uuid.UUID, p *store.Project) error {
	var host string
	err := i.pool.QueryRow(ctx, "select name from hosts where id = $1 and owner_account_id is not null", hostID).Scan(&host)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	msg := OOMStoppedMessage(host, p.Slug)
	if _, err := i.pool.Exec(ctx, "update projects set last_error = $2 where id = $1", p.ID, OOMStoppedKind+": "+msg); err != nil {
		return err
	}
	i.log.Warn("guest stopped: host out of memory", "event", "guest_state", "project_id", p.ID.String(), "host_id", hostID.String(), "reason", OOMReason)
	return i.Platform(ctx, p.ID, OOMStoppedKind, msg)
}

// OOMKilledKind is the owner's notice that the whole machine ran out of
// memory and the kernel killed a process in it (DECISIONS I-1943).
const OOMKilledKind = "oom_killed"

// OOMNoticeEvery is the least time between two oom_killed events of a
// project.
const OOMNoticeEvery = time.Hour

// processShape is a process name as hostd forwards it (I-1943).
var processShape = regexp.MustCompile(`^[A-Za-z0-9._-]{1,15}$`)

// OOMKilledMessage is the oom_killed summary: the machine, its memory
// (gb 0 for a machine with no size, on a host of the account's own that
// shares its memory, I-1630), the process the kernel killed (left out
// when unknown, as when it found nothing to kill), and what you can do: open the machine's page, or resize to
// next, the next larger class ("" on xl and on a host of the account's
// own, where the clause is left out).
func OOMKilledMessage(slug string, gb int, process, next string) string {
	size := ""
	if gb > 0 {
		size = fmt.Sprintf(" (%d GB)", gb)
	}
	msg := "out of memory on " + slug + size
	if process != "" {
		msg += ": the kernel killed " + process
	}
	msg += ". Open the machine's page to see what holds the memory"
	if next != "" {
		msg += ", or run repose resize " + slug + " --size " + next
	}
	return msg + "."
}

// classOrder is the size classes smallest first (DESIGN.md §5).
var classOrder = []string{"tiny", "small", "large", "xl"}

// nextClass is the class after class, or "" for xl and an unknown class.
func nextClass(class string) string {
	for k, c := range classOrder[:len(classOrder)-1] {
		if c == class {
			return classOrder[k+1]
		}
	}
	return ""
}

// oomKilled writes a project's oom_killed event and its notifications,
// unless one was written in the last OOMNoticeEvery. The check and the
// insert are one transaction under the project's row lock, so a hostd
// resend after a lost ack, or the same warning at two api replicas,
// makes one event.
func (i *Ingest) oomKilled(ctx context.Context, hostID uuid.UUID, p *store.Project, w *hostdv1.HostWarning, hostEventID string) error {
	var owned, shares bool
	err := i.pool.QueryRow(ctx, "select owner_account_id is not null, owner_account_id is not null and $2 = any(features) from hosts where id = $1", hostID, scheduler.SharedFeature).Scan(&owned, &shares)
	if err != nil && !db.IsNoRows(err) {
		return err
	}
	gb := 0
	if !shares {
		gb = int(scheduler.ClassRAM(p.Class) >> 30)
	}
	next := ""
	if !owned {
		next = nextClass(p.Class)
	}
	process := w.GetProcess()
	if !processShape.MatchString(process) {
		process = ""
	}
	msg := OOMKilledMessage(p.Slug, gb, process, next)
	now := i.now()
	var evID *string
	if hostEventID != "" {
		evID = &hostEventID
	}
	return db.InTx(ctx, i.pool, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, "select 1 from projects where id = $1 for update", p.ID); err != nil {
			return err
		}
		var recent bool
		if err := tx.QueryRow(ctx, "select exists (select 1 from events where project_id = $1 and kind = $2 and ts > $3)",
			p.ID, OOMKilledKind, now.Add(-OOMNoticeEvery)).Scan(&recent); err != nil {
			return err
		}
		if recent {
			return nil
		}
		id := store.NewID()
		tag, err := tx.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary, source, host_event_id) values ($1, $2, $3, $4, $5, $6, 'api', $7) on conflict do nothing`,
			id, p.ID, now, now.Unix(), OOMKilledKind, msg, evID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		i.m.EventsTotal.WithLabelValues(OOMKilledKind).Inc()
		i.log.Warn("guest out of memory", "event", "oom_killed", "project_id", p.ID.String(), "host_id", hostID.String(), "process", process, "kills", w.GetKills())
		return i.enqueue(ctx, tx, id, p.ID, OOMKilledKind, now)
	})
}

// OnEvent handles a hostd Event and reports whether to ack it.
func (i *Ingest) OnEvent(ctx context.Context, hostID uuid.UUID, ev *hostdv1.Event) bool {
	ts := time.Unix(ev.Ts, 0)
	switch e := ev.Ev.(type) {
	case *hostdv1.Event_GuestStateChanged:
		p, err := i.projectOnHost(ctx, hostID, e.GuestStateChanged.GuestId)
		if err != nil {
			if !i.lookupSettled(err) {
				return false
			}
			if !errors.Is(err, store.ErrOtherHost) {
				i.log.Warn("state change for unknown guest", "event", "guest_state", "host_id", hostID.String(), "guest_id", e.GuestStateChanged.GuestId)
			}
			return true
		}
		open, _ := store.OpenOpsForProject(ctx, i.pool, p.ID)
		st := e.GuestStateChanged.State
		if len(open) == 0 && p.State != st && p.State != "destroyed" && validState(st) {
			if err := store.SetProjectState(ctx, i.pool, p.ID, st); err != nil {
				i.log.Error("state update", "event", "guest_state", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
			i.log.Info("guest state from host", "event", "guest_state", "project_id", p.ID.String(), "state", st, "reason", e.GuestStateChanged.Reason)
			// The reason shown with an error state is this one, never an
			// older error left by an op the guest survived (a failed
			// config build showed as the cause of a later crash).
			if st == "error" {
				reason := "internal: the environment stopped unexpectedly"
				if r := e.GuestStateChanged.Reason; r != "" {
					reason += " (" + r + ")"
				}
				_, _ = i.pool.Exec(ctx, "update projects set last_error = $2 where id = $1", p.ID, reason) // best effort; the event below carries the state
			}
			if st == "stopped" && e.GuestStateChanged.Reason == OOMReason {
				if err := i.oomStopped(ctx, hostID, p); err != nil {
					i.log.Error("out of memory stop", "event", "guest_state", "project_id", p.ID.String(), "err", err.Error())
					return false
				}
			}
			if st == "stopped" && e.GuestStateChanged.Reason == DiskFullReason {
				if err := i.diskStopped(ctx, hostID, p); err != nil {
					i.log.Error("disk guard stop", "event", "guest_state", "project_id", p.ID.String(), "err", err.Error())
					return false
				}
			}
		}
		if len(open) == 0 && st == "error" && p.State != "destroyed" {
			// Outside the change above: a try that failed at its boot has
			// said `error` once already.
			if _, err := i.crashed(ctx, hostID, p, e.GuestStateChanged.Reason, ev.EventId); err != nil {
				i.log.Error("crashed machine", "event", "guest_state", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		if st == "running" {
			// It lasts no longer than the crash does.
			_, _ = i.pool.Exec(ctx, "update projects set last_error = null where id = $1 and last_error like $2", p.ID, MachineCrashedKind+":%") // best effort; the next start clears it too
		}
		// A restore over the project replaces its guest: the old one is
		// destroyed on the host, and the project lives on. "machine
		// destroyed" in the project's history then reads as the project
		// gone (ENG-425); the restore's own states say what happened.
		if !restoreReplacesGuest(open, st) {
			_, _, err = i.Insert(ctx, Incoming{ProjectID: p.ID, TS: ts, Kind: "guest_state_changed", Summary: st, Source: "host", HostEventID: ev.EventId})
			if err != nil {
				i.log.Error("state event insert", "event", "guest_state", "err", err.Error())
				return false
			}
		}
		if i.questions != nil && st != "running" && st != "starting" && st != "creating" && st != "building" {
			if err := i.questions.GuestStopped(ctx, p.ID); err != nil {
				i.log.Error("cancel questions of a stopped guest", "event", "agent_question", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		// A run still working went down with the machine (I-1256). Without
		// this the row stays `working` for ever, a `fire --wait` burns its
		// window, and the unused notice reads that row as use.
		if i.triggers != nil && st != "running" && st != "starting" {
			if err := i.triggers.MachineStopped(ctx, p.ID); err != nil {
				i.log.Error("end the runs of a stopped machine", "event", "trigger_run", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		return true
	case *hostdv1.Event_GuestResting:
		// The marker on the row, within seconds of the pause, and nothing
		// else: no row a user reads, no notification, no state change
		// (I-818).
		if i.resting != nil {
			i.resting.OnEvent(ctx, hostID, e.GuestResting)
		}
		return true
	case *hostdv1.Event_AgentQuestion:
		if i.questions == nil {
			return true
		}
		p, err := i.projectOnHost(ctx, hostID, e.AgentQuestion.GuestId)
		if err != nil {
			return i.lookupSettled(err)
		}
		// A close (a state set) is never capped: it ends a question the
		// cap already let in.
		if e.AgentQuestion.State == "" {
			if capped, err := i.overGuestCap(ctx, p.ID); err != nil {
				i.log.Error("guest event count", "event", "agent_question", "err", err.Error())
				return false
			} else if capped {
				return true
			}
		}
		if err := i.questions.OnQuestion(ctx, ts, e.AgentQuestion); err != nil {
			i.log.Error("agent question insert", "event", "agent_question", "err", err.Error())
			return false
		}
		return true
	case *hostdv1.Event_AgentEvent:
		p, err := i.projectOnHost(ctx, hostID, e.AgentEvent.GuestId)
		if err != nil {
			return i.lookupSettled(err)
		}
		kind := e.AgentEvent.Kind
		if kind == KindAgentNotPrompted {
			if i.says != nil {
				i.says.NotDelivered(ctx, p.ID, store.CleanText(e.AgentEvent.TmuxWindow, MaxWindow), store.CleanText(e.AgentEvent.Summary, MaxSummary))
			}
			return true
		}
		if !GuestKinds[kind] {
			kind = "error"
		}
		if capped, err := i.overGuestCap(ctx, p.ID); err != nil {
			i.log.Error("guest event count", "event", "agent_event", "err", err.Error())
			return false
		} else if capped {
			return true
		}
		_, _, err = i.Insert(ctx, Incoming{ProjectID: p.ID, TS: ts, Kind: kind, Agent: GuestAgent(store.CleanText(e.AgentEvent.Agent, MaxAgent)), Window: e.AgentEvent.TmuxWindow, Summary: e.AgentEvent.Summary, Source: "host", HostEventID: ev.EventId,
			LinkURL: e.AgentEvent.GetLinkUrl(), LinkLabel: e.AgentEvent.GetLinkLabel(), AgentID: e.AgentEvent.GetAgentId()})
		if err != nil {
			i.log.Error("agent event insert", "event", "agent_event", "err", err.Error())
			return false
		}
		if kind == KindAgentPrompted && i.says != nil {
			// The machine typed a message in; a says row stored
			// `waiting` stops waiting (I-1144).
			i.says.Delivered(ctx, p.ID, store.CleanText(e.AgentEvent.TmuxWindow, MaxWindow))
		}
		return true
	case *hostdv1.Event_TriggerRun:
		// A trigger's run (DECISIONS I-1256). The run row is the store's;
		// the event row is what `repose events` and the Events tab show,
		// and a failed run is the one that notifies.
		if i.triggers == nil {
			return true
		}
		p, err := i.projectOnHost(ctx, hostID, e.TriggerRun.GuestId)
		if err != nil {
			return i.lookupSettled(err)
		}
		summary, ended, notify, err := i.triggers.OnRun(ctx, p.ID, e.TriggerRun)
		if err != nil {
			i.log.Error("trigger run", "event", "trigger_run", "err", err.Error())
			return false
		}
		if !ended {
			// A run that only started is on the row and on the screens
			// that poll it; one event per run, at its end.
			return true
		}
		// A run whose own fire started the machine and whose trigger says
		// --stop-after: the app stops it, because a stop is an op.
		if i.triggerDone != nil {
			if id, err := uuid.Parse(e.TriggerRun.GetRunId()); err == nil {
				i.triggerDone(ctx, id)
			}
		}
		if capped, err := i.overGuestCap(ctx, p.ID); err != nil {
			i.log.Error("guest event count", "event", "trigger_run", "err", err.Error())
			return false
		} else if capped {
			return true
		}
		// The kind is the fact: a failed run is `trigger_failed` whether
		// or not it notifies, because `repose events` and the Events tab
		// must not read a failure as a success. `--no-notify` turns off
		// the notification, which is what NoNotify below does.
		kind := "trigger_run"
		switch e.TriggerRun.GetState() {
		case "failed", "timeout":
			kind = "trigger_failed"
		}
		if _, _, err := i.Insert(ctx, Incoming{ProjectID: p.ID, TS: ts, Kind: kind, NoNotify: !notify,
			Window: store.CleanText(e.TriggerRun.GetWindow(), MaxWindow), Summary: summary,
			Source: "host", HostEventID: ev.EventId,
			LinkURL: e.TriggerRun.GetLinkUrl(), LinkLabel: e.TriggerRun.GetLinkLabel()}); err != nil {
			i.log.Error("trigger event insert", "event", "trigger_run", "err", err.Error())
			return false
		}
		return true
	case *hostdv1.Event_SnapshotDone:
		p, err := i.projectOnHost(ctx, hostID, e.SnapshotDone.GuestId)
		if err != nil {
			return i.lookupSettled(err)
		}
		if e.SnapshotDone.GetUnchanged() {
			if _, err := i.pool.Exec(ctx, "update projects set last_snapshot_check_at = now() where id = $1", p.ID); err != nil {
				i.log.Error("snapshot unchanged check update", "event", "snapshot_done", "err", err.Error())
				return false
			}
			return true
		}
		if e.SnapshotDone.BlobPath == "" {
			return true
		}
		if !SnapshotPathOf(p, e.SnapshotDone.BlobPath) {
			i.m.HostReportsRefused.WithLabelValues("bad_snapshot").Inc()
			i.log.Warn("snapshot path outside the project's prefix", "event", "snapshot_done", "host_id", hostID.String(), "project_id", p.ID.String())
			return true
		}
		if now := i.now(); ts.After(now) {
			ts = now
		}
		format := e.SnapshotDone.GetFormat()
		if format == "" {
			format = "extents"
		}
		var uploadedBytes *int64
		if u := e.SnapshotDone.GetUploadedBytes(); u > 0 {
			v := int64(u)
			uploadedBytes = &v
		}
		var snapStoreID *uuid.UUID
		var storageBackend string
		var hostOwner *uuid.UUID
		if err := i.pool.QueryRow(ctx, "select owner_account_id, snapshot_store_id from hosts where id = $1", hostID).Scan(&hostOwner, &snapStoreID); err != nil && !db.IsNoRows(err) {
			i.log.Error("snapshot event host store lookup", "event", "snapshot_done", "err", err.Error())
			return false
		}
		if hostOwner != nil && snapStoreID != nil {
			storageBackend = "byo_s3"
		} else {
			snapStoreID = nil
		}
		packs := make([]store.SnapshotPack, 0, len(e.SnapshotDone.GetPacks()))
		for _, pk := range e.SnapshotDone.GetPacks() {
			if pk == nil {
				continue
			}
			packs = append(packs, store.SnapshotPack{
				BlobPath:        pk.GetBlobPath(),
				Bytes:           int64(pk.GetBytes()),
				Sha256:          pk.GetSha256(),
				SnapshotStoreID: snapStoreID,
				StorageBackend:  storageBackend,
			})
		}
		snapBytes := int64(e.SnapshotDone.Bytes)
		if lb := e.SnapshotDone.GetLogicalBytes(); lb > 0 {
			snapBytes = int64(lb)
		}
		var skippedPacks int
		err = db.InTx(ctx, i.pool, func(tx db.Tx) error {
			// The digest fills a row the command's result wrote first (I-462).
			var snapID uuid.UUID
			err := tx.QueryRow(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, sha256, base_version, format, uploaded_bytes, snapshot_store_id, storage_backend)
				values ($1, $2, $3, $4, $5, 'scheduled', $6, nullif($7, ''), coalesce(nullif($8, ''), (select base_version from projects where id = $2)), $9, $10, $11, nullif($12, ''))
				on conflict (blob_path) do update
				  set sha256 = coalesce(snapshots.sha256, excluded.sha256),
				      format = case when snapshots.format = 'extents' and excluded.format <> 'extents' then excluded.format else snapshots.format end,
				      uploaded_bytes = coalesce(snapshots.uploaded_bytes, excluded.uploaded_bytes),
				      snapshot_store_id = coalesce(snapshots.snapshot_store_id, excluded.snapshot_store_id),
				      storage_backend = coalesce(snapshots.storage_backend, excluded.storage_backend)
				where snapshots.project_id = excluded.project_id
				returning id`,
				store.NewID(), p.ID, p.HostID, e.SnapshotDone.BlobPath, snapBytes, ts, e.SnapshotDone.Sha256, e.SnapshotDone.BaseVersion, format, uploadedBytes, snapStoreID, storageBackend).Scan(&snapID)
			if db.IsNoRows(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if len(packs) > 0 {
				skippedPacks, err = store.RecordSnapshotPacks(ctx, tx, p, snapID, packs)
				return err
			}
			return nil
		})
		if err != nil {
			i.log.Error("snapshot event insert", "event", "snapshot_done", "err", err.Error())
			return false
		}
		if skippedPacks > 0 {
			i.m.HostReportsRefused.WithLabelValues("bad_snapshot").Inc()
			i.log.Warn("snapshot pack path outside the project's prefix", "event", "snapshot_done", "host_id", hostID.String(), "project_id", p.ID.String(), "skipped", skippedPacks)
		}
		return true
	case *hostdv1.Event_ConnectorAuthFailed:
		if i.connectorAuth == nil {
			return true
		}
		p, err := i.projectOnHost(ctx, hostID, e.ConnectorAuthFailed.GuestId)
		if err != nil {
			return i.lookupSettled(err)
		}
		cid, err := uuid.Parse(e.ConnectorAuthFailed.ConnectorId)
		if err != nil {
			return true
		}
		i.connectorAuth(ctx, p.ID, cid)
		return true
	case *hostdv1.Event_HostWarning:
		kind := e.HostWarning.Kind
		if !warningKinds[kind] {
			kind = "other"
		}
		i.m.HostWarningsTotal.WithLabelValues(kind).Inc()
		// hostd writes the detail (a guest's is rebuilt from its numbers
		// and process name); the cap and cleaning hold it to one short line
		// whatever a host sends.
		i.log.Warn("host warning", "event", "host_warning", "host_id", hostID.String(), "kind", kind, "detail", cleanLine(e.HostWarning.Detail, MaxWarningDetail))
		// The whole machine out of memory is the owner's to hear, at most
		// once an hour (DECISIONS I-1943). A container or service at its
		// own limit, and an older hostd's warning, which names no guest,
		// stay the operator's.
		if kind == "disk_errors" && e.HostWarning.GetGuestId() != "" {
			p, err := i.projectOnHost(ctx, hostID, e.HostWarning.GetGuestId())
			if err != nil {
				return i.lookupSettled(err)
			}
			if err := i.diskErrors(ctx, hostID, p, e.HostWarning.Detail == DiskCheckTimedOut); err != nil {
				i.log.Error("disk errors notice", "event", "guest_disk_fault", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		if kind == "guest_wake_failed" && e.HostWarning.GetGuestId() != "" {
			// A frozen machine whose memory hostd keeps and could not wake.
			// An older hostd names no guest here.
			p, err := i.projectOnHost(ctx, hostID, e.HostWarning.GetGuestId())
			if err != nil {
				return i.lookupSettled(err)
			}
			if err := i.wakeFailed(ctx, p); err != nil {
				i.log.Error("failed wake notice", "event", "guest_wake_fail", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		if kind == ConsoleBlockedKind && e.HostWarning.GetGuestId() != "" {
			p, err := i.projectOnHost(ctx, hostID, e.HostWarning.GetGuestId())
			if err != nil {
				return i.lookupSettled(err)
			}
			if err := i.consoleBlocked(ctx, p); err != nil {
				i.log.Error("console notice", "event", "host_warning", "kind", kind, "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		if kind == "pool_high" {
			if err := i.hostDiskHigh(ctx, hostID); err != nil {
				i.log.Error("host disk notice", "event", "host_disk_high", "host_id", hostID.String(), "err", err.Error())
				return false
			}
		}
		if kind == "oom" && e.HostWarning.GetWholeMachine() && e.HostWarning.GetGuestId() != "" {
			p, err := i.projectOnHost(ctx, hostID, e.HostWarning.GetGuestId())
			if err != nil {
				return i.lookupSettled(err)
			}
			if err := i.oomKilled(ctx, hostID, p, e.HostWarning, ev.EventId); err != nil {
				i.log.Error("out of memory notice", "event", "oom_killed", "project_id", p.ID.String(), "err", err.Error())
				return false
			}
		}
		return true
	case *hostdv1.Event_OperatorLogin:
		// The audit row 14 §5 requires for every operator SSH login
		// (I-140). The host re-sends an event whose ack was lost, so the
		// host event id in the detail is what keeps it to one row.
		// Actor is always the authenticated host identity, never the
		// host-reported key_id or fingerprint, so a compromised owned host
		// cannot forge arbitrary audit actors (ENG-320).
		ol := e.OperatorLogin
		actor := "host:" + hostID.String()
		detail := map[string]any{"pam_type": ol.PamType, "user_present": ol.UserPresent, "key_id": ol.KeyId, "serial": ol.Serial, "key_fingerprint": ol.KeyFingerprint, "host_event_id": ev.EventId, "ts": ts.UTC().Format(time.RFC3339)}
		inserted := false
		err := db.InTx(ctx, i.pool, func(tx db.Tx) error {
			// Serialize concurrent duplicate deliveries of the same
			// (hostID, host_event_id) within the transaction so check+insert
			// is atomic without requiring a new unique index migration.
			if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended('operator_login:' || $1 || ':' || $2, 0))", hostID.String(), ev.EventId); err != nil {
				return err
			}
			var dup bool
			if err := tx.QueryRow(ctx, "select exists(select 1 from audit_log where action = 'operator_login' and target = $1 and detail->>'host_event_id' = $2)", hostID.String(), ev.EventId).Scan(&dup); err != nil {
				return err
			}
			if dup {
				return nil
			}
			if _, err := store.Audit(ctx, tx, actor, "operator_login", hostID.String(), detail); err != nil {
				return err
			}
			inserted = true
			return nil
		})
		if err != nil {
			i.log.Error("operator login audit insert", "event", "operator_login", "err", err.Error())
			return false
		}
		if inserted {
			i.log.Log(ctx, slog.Level(2), "operator login", "event", "operator_login", "host_id", hostID.String(), "key_id", ol.KeyId, "cert_serial", ol.Serial)
		}
		return true
	}
	return true
}

func validState(s string) bool {
	switch s {
	case "creating", "building", "starting", "running", "stopping", "stopped", "restoring", "destroying", "destroyed", "error":
		return true
	}
	return false
}

// errBadGuestID is projectOnHost's answer to a guest id that is not a UUID.
var errBadGuestID = errors.New("guest id is not a uuid")

// lookupSettled says whether an event whose projectOnHost failed is to be
// acked: yes when the answer is final (an id that is not a UUID, no such
// guest, a guest on another host), no on a database error, so hostd sends
// the event again (I-1943).
func (i *Ingest) lookupSettled(err error) bool {
	if errors.Is(err, errBadGuestID) || errors.Is(err, db.ErrNotFound) || db.IsNoRows(err) || errors.Is(err, store.ErrOtherHost) {
		return true
	}
	i.log.Error("guest lookup", "event", "host_event", "err", err.Error())
	return false
}

// projectOnHost resolves a guest the host reported, counting and dropping
// one that is not on that host (I-447).
func (i *Ingest) projectOnHost(ctx context.Context, hostID uuid.UUID, guestID string) (*store.Project, error) {
	gid, err := uuid.Parse(guestID)
	if err != nil {
		return nil, errBadGuestID
	}
	p, err := store.GetProjectOnHost(ctx, i.pool, gid, hostID)
	if errors.Is(err, store.ErrOtherHost) {
		i.m.HostReportsRefused.WithLabelValues("foreign_guest").Inc()
		i.log.Warn("host reported a guest that is not on it", "event", "foreign_guest", "host_id", hostID.String(), "guest_id", guestID)
	}
	return p, err
}

// overGuestCap reports whether the project already stored
// GuestEventsPerHour guest-raised events in the last hour, counting those
// that came over vsock (source host) and over the edge's hook path
// (source http) together.
func (i *Ingest) overGuestCap(ctx context.Context, projectID uuid.UUID) (bool, error) {
	var n int
	err := i.pool.QueryRow(ctx, `select count(*) from (select 1 from events where project_id = $1 and ts > $2 and source in ('host', 'http')
		and kind in ('completed','needs_input','error','agent_message','agent_question','agent_done') limit $3) x`,
		projectID, i.now().Add(-time.Hour), GuestEventsPerHour).Scan(&n)
	if err != nil {
		return false, err
	}
	if n >= GuestEventsPerHour {
		i.m.HostReportsRefused.WithLabelValues("project_cap").Inc()
		return true, nil
	}
	return false, nil
}

// SnapshotPathOf reports whether a snapshot blob path is one hostd writes
// for the project: <user_id>/<project_id>/<name> or, for a guest created
// without a user id, <project_id>/<name>.
func SnapshotPathOf(p *store.Project, blobPath string) bool {
	parts := strings.Split(blobPath, "/")
	name := parts[len(parts)-1]
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(name, ".img.zst") {
		return false
	}
	switch len(parts) {
	case 3:
		return parts[0] == p.UserID.String() && parts[1] == p.ID.String()
	case 2:
		return parts[0] == p.ID.String()
	}
	return false
}

func cleanLine(s string, n int) string {
	return store.CleanText(strings.NewReplacer("\n", " ", "\t", " ").Replace(s), n)
}

// ErrNotGuestKind is FromEdge's answer to a kind a guest may not report.
var ErrNotGuestKind = errors.New("unknown event kind")

// FromEdge handles a hook event that arrived over HTTP through the edge
// (I-4): the source ip maps to a project.
func (i *Ingest) FromEdge(ctx context.Context, sourceIP, agent, kind, summary string) (uuid.UUID, error) {
	ip, err := netip.ParseAddr(sourceIP)
	if err != nil {
		return uuid.Nil, errors.New("source_ip is not an address")
	}
	p, err := store.GetProjectByGuestIP(ctx, i.pool, ip)
	if err != nil {
		return uuid.Nil, err
	}
	if !GuestKinds[kind] {
		return uuid.Nil, ErrNotGuestKind
	}
	id, _, err := i.Insert(ctx, Incoming{ProjectID: p.ID, TS: i.now(), Kind: kind, Agent: GuestAgent(agent), Summary: summary, Source: "http"})
	return id, err
}

// Platform inserts an api-originated event (billing_stopped,
// base_updated, ...).
func (i *Ingest) Platform(ctx context.Context, projectID uuid.UUID, kind, summary string) error {
	_, _, err := i.Insert(ctx, Incoming{ProjectID: projectID, TS: i.now(), Kind: kind, Summary: summary, Source: "api"})
	return err
}

// restoreReplacesGuest reports whether a guest's state is the old guest
// going under a restore over its project (ENG-425): `destroying` or
// `destroyed` while the project's restore is open. A destroy of the
// project itself is a destroy op, and its events stay.
func restoreReplacesGuest(open []store.Op, state string) bool {
	if state != "destroying" && state != "destroyed" {
		return false
	}
	for _, o := range open {
		if o.Kind == ops.KindRestore {
			return true
		}
	}
	return false
}
