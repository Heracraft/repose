// Package notify runs the notification outbox (05-control-plane-api.md
// §5.9, 13-notifications.md §5.5): undelivered rows are picked with
// `for update skip locked`, handed to the channel's sender, and marked
// delivered or retried on the documented schedule. Workstream 13 owns
// the senders' templates; the HTTP senders here carry the documented
// headers so delivery works from the first deploy.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/slack"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/eventverbs"
	"github.com/heracraft/repose/internal/msglink"
	"github.com/heracraft/repose/internal/ntfyurl"
)

// Message is one notification to deliver.
type Message struct {
	EventID uuid.UUID
	Kind    string
	Agent   string
	// Window is the agent's tmux window or herdr pane; At is when the
	// event happened. The question and done emails print both.
	Window  string
	At      time.Time
	Project string // slug
	Summary string
	Email   string
	NtfyURL string
	// GChatURL is the user's Google Chat webhook (I-692), a credential.
	GChatURL string
	// UserID is whose channels these are: Slack's sender finds the
	// install by it (I-1800).
	UserID    uuid.UUID
	Dashboard string
	// TZ is the user's IANA zone, for times a message states; "" is UTC.
	TZ string
	// Unsubscribe is the one-click link the email template embeds; empty
	// when no Unsubscriber is configured (dev) or the channel is not email.
	Unsubscribe string
	// ProjectID links the dashboard's project page.
	ProjectID uuid.UUID
	// Question is set on an agent_question (DECISIONS I-245).
	Question *QuestionLinks
	// Link is what the agent attached with `--link URL --label TEXT`
	// (DECISIONS I-931); the zero value is none. Every channel draws it
	// as a button that names its host.
	Link msglink.Link
	// Loc is the user's zone for the times an email prints; nil is UTC.
	Loc *time.Location
}

// QuestionLinks is what a question's notification carries beyond its text:
// one signed reply link per fixed option, for this message's channel.
type QuestionLinks struct {
	ID      uuid.UUID
	Options []string
	Replies []string // parallel to Options; empty when no signer is configured
	Expires time.Time
	// Secret is the named secret the question asks for (I-929). Such a
	// question has no reply links: its answer is a value, which only the
	// dashboard's form and `repose reply` take.
	Secret string
	// ConfirmURL is the dashboard's row for a grant whose scope is
	// approved only there (DECISIONS I-1876): every channel shows it as
	// a button after Deny.
	ConfirmURL string
	// Text is the question, set only on a question_closed for Slack,
	// whose update keeps it (I-1800).
	Text string
}

// ConfirmLabel is the button to a grant approved on the dashboard.
const ConfirmLabel = "Approve on the dashboard"

// AnswerURL is where the owner answers a question: the dashboard's
// Questions page, which lists every waiting one and answers it in place
// (I-693), since that is the page with the act (DECISIONS I-1096). A
// question that asks for a secret (I-929) keeps the project page with
// that question's form open, which is the only page that takes a value.
// For a message that is no question there is nothing to answer, and the
// value is the project's page: ntfy's Click header reads it.
func (m Message) AnswerURL() string {
	q := m.Question
	switch {
	case q == nil:
		return m.ProjectURL()
	case q.Secret != "":
		return m.ProjectURL() + "?answer=" + q.ID.String()
	}
	return m.Dashboard + "/questions"
}

// ProjectURL is the dashboard page of the message's project.
func (m Message) ProjectURL() string {
	if m.ProjectID == uuid.Nil {
		return m.Dashboard + "/projects"
	}
	return m.Dashboard + "/projects/" + m.ProjectID.String()
}

// Location is the user's zone, or UTC.
func (m Message) Location() *time.Location {
	if m.Loc != nil {
		return m.Loc
	}
	if m.TZ != "" {
		if l, err := time.LoadLocation(m.TZ); err == nil {
			return l
		}
	}
	return time.UTC
}

// Sender delivers on one channel.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// SenderFunc adapts a function.
type SenderFunc func(ctx context.Context, m Message) error

// Send implements Sender.
func (f SenderFunc) Send(ctx context.Context, m Message) error { return f(ctx, m) }

// Permanent wraps an error that must not be retried (a 4xx from ntfy).
type Permanent struct{ Err error }

func (p Permanent) Error() string { return p.Err.Error() }
func (p Permanent) Unwrap() error { return p.Err }

// backoff is the retry schedule; after the last attempt the row is
// marked failed (13-notifications.md §5.5, bounded by the 24 h in
// 05-control-plane-api.md §5.9).
var backoff = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 8 * time.Hour, 12 * time.Hour}

// Outbox is the worker.
type Outbox struct {
	pool      *db.Pool
	senders   map[string]Sender
	m         *metrics.M
	log       *slog.Logger
	Now       func() time.Time
	Dashboard string
	Interval  time.Duration
	// Unsub signs the email unsubscribe link; nil means no link is sent
	// (dev, or before the platform secret exists).
	Unsub *Unsubscriber
	// APIBase is the api's own public origin, which serves
	// GET /notify/unsubscribe; distinct from Dashboard.
	APIBase string
	// Workers is how many sends run at once (DECISIONS I-691). Rows of
	// one user's channel go in order on one lane, so a hanging endpoint
	// holds its own rows only.
	Workers int
	// QuestionCardPosted, when set, is called after a question's card
	// posts to Google Chat, so a question that closed while the card was
	// in flight still gets the close reply in its thread (I-692).
	QuestionCardPosted func(ctx context.Context, questionID uuid.UUID)

	mu       sync.Mutex
	lanes    map[laneKey]*lane
	inflight map[rowKey]bool
	sem      chan struct{}
	wg       sync.WaitGroup
}

// DefaultWorkers is Workers' default.
const DefaultWorkers = 8

// laneKey is one user's channel: its rows are sent in order.
type laneKey struct {
	user    uuid.UUID
	channel string
}

// rowKey is one outbox row.
type rowKey struct {
	event   uuid.UUID
	channel string
}

// lane is the rows of one laneKey waiting for their turn.
type lane struct{ rows []row }

// New builds an outbox with the given channel senders.
func New(pool *db.Pool, senders map[string]Sender, m *metrics.M, log *slog.Logger) *Outbox {
	return &Outbox{pool: pool, senders: senders, m: m, log: log.With("component", "api"), Now: time.Now, Dashboard: "https://repose.run", APIBase: "https://api.repose.run", Interval: 2 * time.Second,
		Workers: DefaultWorkers, lanes: map[laneKey]*lane{}, inflight: map[rowKey]bool{}}
}

// GaugeInterval is how often every replica sets the outbox gauges.
const GaugeInterval = 15 * time.Second

// Run polls until ctx ends, under the outbox advisory lock. The gauges
// are set on every replica on their own ticker, whether or not it holds
// the lock and whether or not its passes succeed, so a worker that is
// stuck, failing or not running shows as lag (I-691).
func (o *Outbox) Run(ctx context.Context) {
	go o.gaugeLoop(ctx)
	for {
		release, ok, err := db.TryLock(ctx, o.pool, db.LockOutbox)
		if err != nil {
			o.log.Error("outbox lock", "event", "notify_fail", "err", err.Error())
		}
		if ok {
			t := time.NewTicker(o.Interval)
			for {
				// A pass does not wait for its sends: a slow lane keeps
				// sending while the next pass picks up everyone else's rows.
				if _, err := o.pass(ctx); err != nil && ctx.Err() == nil {
					o.log.Error("outbox pass", "event", "notify_fail", "err", err.Error())
				}
				select {
				case <-ctx.Done():
					t.Stop()
					o.wg.Wait()
					release()
					return
				case <-t.C:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

type row struct {
	eventID     uuid.UUID
	channel     string
	attempts    int
	kind        string
	agent       *string
	window      *string
	summary     string
	slug        string
	email       *string
	ntfy        *string
	gchat       *string
	gchatBroken *time.Time
	notifyEmail bool
	holdSecs    int // the user's own hold, 0 for off (I-1282)
	userID      uuid.UUID
	eventTS     time.Time
	projectID   uuid.UUID
	questionID  *uuid.UUID
	qState      *string
	options     []string
	expires     *time.Time
	secret      *string // the named secret a question asks for (I-929)
	grantScope  *string // a grant question's scope and connector kind (I-1876)
	grantKind   *string
	linkURL     *string // the agent's --link (I-931)
	linkLabel   *string
	delivered   *string // this channel's delivered value, if any
	tz          *string // the user's zone, for the times an email prints
}

// Once delivers every due row, waits for the sends, and returns how many
// rows it picked.
func (o *Outbox) Once(ctx context.Context) (int, error) {
	n, err := o.pass(ctx)
	o.wg.Wait()
	o.Gauges(ctx)
	return n, err
}

// pass picks the due rows that are not already on a lane and hands them
// to their lanes.
func (o *Outbox) pass(ctx context.Context) (int, error) {
	now := o.Now()
	o.mu.Lock()
	if o.lanes == nil {
		o.lanes, o.inflight = map[laneKey]*lane{}, map[rowKey]bool{}
	}
	busy := make([]string, 0, len(o.inflight))
	for k := range o.inflight {
		busy = append(busy, k.event.String()+"/"+k.channel)
	}
	o.mu.Unlock()
	var rows []row
	err := db.InTx(ctx, o.pool, func(tx db.Tx) error {
		// An event names its project, or (0007, I-269) only its user.
		rs, err := tx.Query(ctx, `select o.event_id, o.channel, o.attempts, e.kind, e.agent, e.tmux_window, e.summary, e.ts, coalesce(p.slug, ''), u.id, u.email, u.ntfy_url, u.gchat_url, u.gchat_broken_at, u.notify_email, u.notify_hold_seconds, coalesce(p.id, '00000000-0000-0000-0000-000000000000'::uuid), q.id, q.state, q.options, q.expires_at, q.secret_name, e.link_url, e.link_label, e.delivered ->> o.channel, u.tz, q.grant_scope, (select c.kind from connectors c where c.id = q.grant_connector_id)
			from events_outbox o join events e on e.id = o.event_id left join projects p on p.id = e.project_id join users u on u.id = coalesce(p.user_id, e.user_id)
			left join questions q on q.event_id = e.id
			where o.next_at <= $1 and not (o.event_id::text || '/' || o.channel = any($2::text[]))
			order by o.next_at limit 100 for update of o skip locked`, now, busy)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.eventID, &r.channel, &r.attempts, &r.kind, &r.agent, &r.window, &r.summary, &r.eventTS, &r.slug, &r.userID, &r.email, &r.ntfy, &r.gchat, &r.gchatBroken, &r.notifyEmail, &r.holdSecs, &r.projectID, &r.questionID, &r.qState, &r.options, &r.expires, &r.secret, &r.linkURL, &r.linkLabel, &r.delivered, &r.tz, &r.grantScope, &r.grantKind); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		if err := rs.Err(); err != nil {
			return err
		}
		// Hold the rows out of other workers' reach for the delivery window.
		for _, r := range rows {
			if _, err := tx.Exec(ctx, "update events_outbox set next_at = $3 where event_id = $1 and channel = $2", r.eventID, r.channel, now.Add(time.Minute)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	o.dispatch(ctx, rows)
	return len(rows), nil
}

// dispatch appends each row to its lane, starting a lane that is idle.
// At most Workers sends run at once across lanes.
func (o *Outbox) dispatch(ctx context.Context, rows []row) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sem == nil {
		w := o.Workers
		if w <= 0 {
			w = DefaultWorkers
		}
		o.sem = make(chan struct{}, w)
	}
	for _, r := range rows {
		o.inflight[rowKey{r.eventID, r.channel}] = true
		k := laneKey{r.userID, r.channel}
		if l, ok := o.lanes[k]; ok {
			l.rows = append(l.rows, r)
			continue
		}
		o.lanes[k] = &lane{rows: []row{r}}
		o.wg.Add(1)
		go o.runLane(ctx, k)
	}
}

// runLane sends a lane's rows one at a time, in order, until it is empty.
func (o *Outbox) runLane(ctx context.Context, k laneKey) {
	defer o.wg.Done()
	for {
		o.mu.Lock()
		l := o.lanes[k]
		// At shutdown the rows left wait for the next worker: their
		// next_at is a minute on, and no attempt is counted.
		if len(l.rows) == 0 || ctx.Err() != nil {
			for _, r := range l.rows {
				delete(o.inflight, rowKey{r.eventID, r.channel})
			}
			delete(o.lanes, k)
			o.mu.Unlock()
			return
		}
		r := l.rows[0]
		l.rows = l.rows[1:]
		ids := make([]uuid.UUID, 0, len(l.rows)+1)
		ids = append(ids, r.eventID)
		for _, w := range l.rows {
			ids = append(ids, w.eventID)
		}
		o.mu.Unlock()
		o.keepOnLane(ctx, k.channel, ids)
		o.sem <- struct{}{}
		o.deliver(ctx, r)
		<-o.sem
		o.mu.Lock()
		delete(o.inflight, rowKey{r.eventID, r.channel})
		o.mu.Unlock()
	}
}

func (o *Outbox) deliver(ctx context.Context, r row) {
	if r.channel == "gchat" {
		// Read again: a refusal earlier in this pass marks the channel
		// broken, and the rest of the batch must see it (I-692).
		if err := o.pool.QueryRow(ctx, "select gchat_url, gchat_broken_at from users where id = $1", r.userID).Scan(&r.gchat, &r.gchatBroken); err != nil {
			o.mark(ctx, r, errors.New("user lookup failed"), false)
			return
		}
	}
	// A permission prompt notifies nobody (DECISIONS I-1744). A row an api
	// from before it queued goes without a word on the event, as a
	// disabled channel's does below: "it was over by then" would not be
	// true, and a prompt now carries no delivery line at all. A retry's
	// "error: <why>" from before the upgrade is cleared with it.
	if r.kind == "needs_input" {
		_ = db.InTx(ctx, o.pool, func(tx db.Tx) error { // best effort; it is re-picked and dropped again otherwise
			if _, err := tx.Exec(ctx, "update events set delivered = delivered - $2::text where id = $1", r.eventID, r.channel); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "delete from events_outbox where event_id = $1 and channel = $2", r.eventID, r.channel)
			return err
		})
		return
	}
	channelOff := false
	if r.channel == events.ChannelSlack {
		// Slack stops at an install that is gone or broken (I-1800).
		if err := o.pool.QueryRow(ctx, "select not exists (select 1 from slack_installs where user_id = $1 and broken_at is null)", r.userID).Scan(&channelOff); err != nil {
			o.mark(ctx, r, errors.New("user lookup failed"), false)
			return
		}
	}
	if r.channel == events.ChannelWebPush {
		// Web push stops when the user's last browser is gone (I-1926).
		if err := o.pool.QueryRow(ctx, "select not exists (select 1 from push_subscriptions where user_id = $1)", r.userID).Scan(&channelOff); err != nil {
			o.mark(ctx, r, errors.New("user lookup failed"), false)
			return
		}
	}
	// A channel disabled since the row was queued is dropped. Account
	// mail is transactional and ignores notify_email (I-269, I-291).
	if (r.channel == "email" && ((!r.notifyEmail && !transactional(r.kind)) || r.email == nil || *r.email == "")) || (r.channel == "ntfy" && (r.ntfy == nil || *r.ntfy == "")) ||
		// Google Chat stops at a webhook Google refused (I-692).
		(r.channel == "gchat" && (r.gchat == nil || *r.gchat == "" || r.gchatBroken != nil)) || channelOff {
		_, _ = o.pool.Exec(ctx, "delete from events_outbox where event_id = $1 and channel = $2", r.eventID, r.channel) // best effort; it is re-picked and dropped again otherwise
		return
	}
	// A row whose news is over is dropped on every channel, held or not:
	// a question card whose question closed while it waited would show
	// buttons that answer nothing (I-689, I-692).
	if agentKinds[r.kind] && r.projectID != uuid.Nil {
		if over, err := o.resolved(ctx, r); err != nil {
			o.log.Error("outbox resolved check", "event", "notify_fail", "channel", r.channel, "kind", r.kind, "err", err.Error())
			return // the row's next_at already moved a minute on; it is tried again then
		} else if over {
			o.drop(ctx, r)
			return
		}
		now := o.Now()
		hold := time.Duration(r.holdSecs) * time.Second
		if until := r.eventTS.Add(hold); hold > 0 && heldKinds[r.kind] && now.Before(until) {
			present, err := o.present(ctx, r.projectID, now)
			if err != nil {
				o.log.Error("outbox presence check", "event", "notify_fail", "channel", r.channel, "kind", r.kind, "err", err.Error())
				return
			}
			if present {
				next := now.Add(HoldStep)
				if next.After(until) {
					next = until
				}
				o.hold(ctx, r, next)
				return
			}
		}
	}
	s := o.senders[r.channel]
	if s == nil {
		o.mark(ctx, r, ErrNotConfigured, true)
		return
	}
	m := Message{EventID: r.eventID, Kind: r.kind, Project: r.slug, Summary: r.summary, Dashboard: o.Dashboard, ProjectID: r.projectID, At: r.eventTS, UserID: r.userID}
	if r.tz != nil && *r.tz != "" {
		if l, err := time.LoadLocation(*r.tz); err == nil {
			m.Loc = l
		}
	}
	if r.window != nil {
		m.Window = *r.window
	}
	if r.questionID != nil && r.expires != nil {
		q := &QuestionLinks{ID: *r.questionID, Options: r.options, Expires: *r.expires}
		if r.secret != nil {
			q.Secret = *r.secret
		}
		if r.grantScope != nil && r.grantKind != nil {
			if d := connectors.Lookup(connectors.Kind(*r.grantKind)); d != nil && d.Confirms(*r.grantScope) {
				q.ConfirmURL = strings.TrimRight(o.Dashboard, "/") + "/questions#q-" + q.ID.String()
			}
		}
		if o.Unsub != nil {
			for i := range r.options {
				q.Replies = append(q.Replies, o.Unsub.ReplyURL(o.APIBase, q.ID, i, q.Expires, r.channel))
			}
		}
		m.Question = q
	}
	if r.agent != nil {
		m.Agent = *r.agent
	}
	if r.linkURL != nil {
		label := ""
		if r.linkLabel != nil {
			label = *r.linkLabel
		}
		// Checked on the way in; checked again, since a button is drawn
		// from it.
		if l, err := msglink.Check(*r.linkURL, label); err == nil {
			m.Link = l
		}
	}
	if r.email != nil {
		m.Email = *r.email
	}
	if r.ntfy != nil {
		m.NtfyURL = *r.ntfy
	}
	if r.gchat != nil && r.channel == "gchat" {
		m.GChatURL = *r.gchat
	}
	if r.tz != nil {
		m.TZ = *r.tz
	}
	if r.kind == events.QuestionClosedKind {
		// The reply in a question's Chat thread (I-692): its summary
		// names the question and says how it closed.
		var c events.QuestionClosed
		if err := json.Unmarshal([]byte(r.summary), &c); err != nil || c.QuestionID == uuid.Nil {
			o.mark(ctx, r, errors.New("malformed question_closed"), true)
			return
		}
		m.Summary = c.Text
		m.Question = &QuestionLinks{ID: c.QuestionID}
		if r.channel == events.ChannelSlack {
			// The Slack message is replaced, so the update says again
			// who asked what (I-1800).
			var secret *string
			var opts int
			if err := o.pool.QueryRow(ctx, `select p.slug, q.agent, q.text, q.secret_name, coalesce(array_length(q.options, 1), 0) from questions q join projects p on p.id = q.project_id where q.id = $1`, c.QuestionID).
				Scan(&m.Project, &m.Agent, &m.Question.Text, &secret, &opts); err != nil && !db.IsNoRows(err) {
				o.mark(ctx, r, errors.New("question lookup failed"), false)
				return
			}
			if secret != nil {
				m.Question.Secret = *secret
			}
			if opts == 0 && secret == nil {
				// A written answer is never posted where others may read
				// it (I-1800): the line says where it came from, not what
				// it was. Chat's thread reply keeps I-692's words.
				m.Summary = SlackCloseLine(m.Summary)
			}
		}
	}
	if r.channel == "email" && o.Unsub != nil && !transactional(r.kind) {
		// The link's expiry runs from the event, not the clock, so a
		// retry under the same Idempotency-Key sends the same bytes;
		// Resend answers 409 to a reused key with another body (I-691).
		base := r.eventTS
		if base.IsZero() {
			base = o.Now()
		}
		m.Unsubscribe = o.Unsub.URL(o.APIBase, r.userID, base)
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err := s.Send(sctx, m)
	cancel()
	var broken *ErrChannelBroken
	if errors.As(err, &broken) && r.channel == "gchat" {
		o.markBroken(ctx, r.userID, m.GChatURL)
	}
	var perm Permanent
	o.mark(ctx, r, err, errors.As(err, &perm))
	if err == nil && (r.channel == "gchat" || r.channel == events.ChannelSlack) && r.questionID != nil && r.kind != events.QuestionClosedKind && o.QuestionCardPosted != nil {
		o.QuestionCardPosted(ctx, *r.questionID)
	}
}

// markBroken records that Google refused the user's Chat webhook, once:
// the first refusal of the URL still saved sets gchat_broken_at and writes
// one notify_channel_broken account email in the same transaction, so the
// user hears of it even with notify_email off. A URL saved since is not
// marked by a refusal of the old one.
func (o *Outbox) markBroken(ctx context.Context, userID uuid.UUID, gchatURL string) {
	now := o.Now()
	err := db.InTx(ctx, o.pool, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, "update users set gchat_broken_at = $3 where id = $1 and gchat_url = $2 and gchat_broken_at is null", userID, gchatURL, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		_, err = events.InsertAccount(ctx, tx, userID, now, events.KindChannelBroken, map[string]any{"channel": "gchat", "space": GChatSpace(gchatURL), "since": now.UTC().Format(time.RFC3339)})
		return err
	})
	if err != nil {
		o.log.Error("mark channel broken", "event", "notify_fail", "channel", "gchat", "err", err.Error())
		return
	}
	o.log.Warn("notification channel refused", "event", "notify_fail", "channel", "gchat", "user_id", userID.String())
}

// agentKinds are what an agent reports to its owner (DECISIONS I-689): a
// row of one of them is dropped when its news is over by the time it
// would go. Platform and account kinds are never dropped or held.
var agentKinds = map[string]bool{"agent_question": true, "agent_done": true, "agent_message": true, "error": true}

// heldKinds are the agent kinds held while the owner is at the machine.
// A question is not one of them (DECISIONS I-1242, amending I-689): an
// agent stopped until the owner acts, and the hold stopped it for as long
// as it ran. What is left is the reports, which can wait.
var heldKinds = map[string]bool{"agent_done": true, "agent_message": true, "error": true}

// The hold (DECISIONS I-689, shortened by I-1274): a row of a held kind
// waits HoldStep at a time while the owner is present, for at most
// MaxHold from its event. DefaultHold is MaxHold for a user who has not
// set their own (I-1282); a user's own 0 turns the hold off.
const (
	HoldStep    = 30 * time.Second
	MaxHold     = 2 * time.Minute
	DefaultHold = MaxHold
)

// MaxHoldSeconds is the longest hold a user may set, which is the schema's
// CHECK in 0045 and what the api and the CLI refuse past.
const MaxHoldSeconds = 3600

// Presence (I-1272). The owner is at the machine when the project's
// latest sample is at most PresenceFresh old and that sample says
// somebody typed in the guest's tmux within InputIdle. A guest that
// reports no input time (one from before I-1272) falls back to
// FallbackPresent: a tmux client or an SSH session, I-689's rule, which
// counts an attached-but-idle session as presence.
const (
	PresenceFresh = 2 * time.Minute
	InputIdle     = 5 * time.Minute
)

// present says the project's owner is at the machine now: the latest
// sample is fresh and somebody typed in the guest's tmux within
// InputIdle (I-1272). A sample with no last_input_at comes from a guest
// or a host from before I-1272 and is read by I-689's rule instead.
func (o *Outbox) present(ctx context.Context, projectID uuid.UUID, now time.Time) (bool, error) {
	var ts time.Time
	var lastInput *time.Time
	var n int
	err := o.pool.QueryRow(ctx, "select ts, last_input_at, tmux_clients + ssh_sessions from meter_samples where project_id = $1 order by ts desc limit 1", projectID).Scan(&ts, &lastInput, &n)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if now.Sub(ts) > PresenceFresh {
		return false, nil
	}
	if lastInput == nil {
		return n > 0, nil // I-689's rule, for a guest that reports no input time
	}
	return now.Sub(*lastInput) <= InputIdle, nil
}

// resolved says what a row reports is over: its question is no longer
// pending (answered anywhere, withdrawn, expired). It reads the
// question's state now, not at pick time: a row can wait on its lane
// behind slow sends, and the question may close meanwhile (I-689).
//
// A permission prompt (`needs_input`) notifies nobody since I-1744,
// which supersedes I-1278's rule for it; pass removes a row an older api
// queued for one before it gets here.
func (o *Outbox) resolved(ctx context.Context, r row) (bool, error) {
	switch r.kind {
	case "agent_question":
		if r.questionID == nil {
			return false, nil
		}
		var state string
		err := o.pool.QueryRow(ctx, "select state from questions where id = $1", *r.questionID).Scan(&state)
		if db.IsNoRows(err) {
			return r.qState != nil && *r.qState != "pending", nil
		}
		return err == nil && state != "pending", err
	}
	return false, nil
}

// hold moves a row's next_at on without counting an attempt and records
// "held" on the event.
func (o *Outbox) hold(ctx context.Context, r row, next time.Time) {
	_ = db.InTx(ctx, o.pool, func(tx db.Tx) error { // best effort: the row's next_at already moved a minute on
		if _, err := tx.Exec(ctx, "update events_outbox set next_at = $3 where event_id = $1 and channel = $2", r.eventID, r.channel, next); err != nil {
			return err
		}
		if r.delivered != nil && *r.delivered == DeliveredHeld {
			return nil
		}
		_, err := tx.Exec(ctx, "update events set delivered = delivered || jsonb_build_object($2::text, $3::text) where id = $1", r.eventID, r.channel, DeliveredHeld)
		return err
	})
	if r.delivered == nil || *r.delivered != DeliveredHeld {
		o.m.NotifyTotal.WithLabelValues(r.channel, "held").Inc()
		o.log.Info("notification held", "event", "notify_hold", "channel", r.channel, "kind", r.kind)
	}
}

// drop deletes a row whose news is over and records "dropped: resolved".
func (o *Outbox) drop(ctx context.Context, r row) {
	o.m.NotifyTotal.WithLabelValues(r.channel, "dropped").Inc()
	o.log.Info("notification dropped", "event", "notify_drop", "channel", r.channel, "kind", r.kind)
	_ = db.InTx(ctx, o.pool, func(tx db.Tx) error { // best effort: re-picked and dropped again otherwise
		if _, err := tx.Exec(ctx, "update events set delivered = delivered || jsonb_build_object($2::text, $3::text) where id = $1", r.eventID, r.channel, DeliveredDropped); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "delete from events_outbox where event_id = $1 and channel = $2", r.eventID, r.channel)
		return err
	})
}

// The delivered values of the hold (DECISIONS I-689), beside a send time,
// "error: <why>" and "failed: <why>".
const (
	DeliveredHeld    = "held"
	DeliveredDropped = "dropped: resolved"
)

func (o *Outbox) mark(ctx context.Context, r row, err error, permanent bool) {
	now := o.Now()
	if err == nil {
		o.m.NotifyTotal.WithLabelValues(r.channel, "ok").Inc()
		if !r.eventTS.IsZero() {
			o.m.NotifyDeliveryLatencySeconds.Observe(now.Sub(r.eventTS).Seconds())
		}
		o.log.Info("notification sent", "event", "notify_send", "channel", r.channel, "kind", r.kind)
		_ = db.InTx(ctx, o.pool, func(tx db.Tx) error { // a failed mark re-sends once; the delivered key is idempotent
			if _, err := tx.Exec(ctx, "update events set delivered = delivered || jsonb_build_object($2::text, $3::text) where id = $1", r.eventID, r.channel, now.UTC().Format(time.RFC3339)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "delete from events_outbox where event_id = $1 and channel = $2", r.eventID, r.channel)
			return err
		})
		return
	}
	attempts := r.attempts + 1
	// Never err.Error(): a network error carries the URL it dialled (an
	// ntfy topic), and delivered is returned by the events route
	// (DECISIONS I-691).
	reason := sendFailure(err)
	if permanent || attempts > len(backoff) {
		o.m.NotifyTotal.WithLabelValues(r.channel, "failed").Inc()
		o.log.Warn("notification failed", "event", "notify_fail", "channel", r.channel, "kind", r.kind, "attempts", attempts)
		_ = db.InTx(ctx, o.pool, func(tx db.Tx) error { // see above
			if _, err := tx.Exec(ctx, "update events set delivered = delivered || jsonb_build_object($2::text, $3::text) where id = $1", r.eventID, r.channel, "failed: "+reason); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "delete from events_outbox where event_id = $1 and channel = $2", r.eventID, r.channel)
			return err
		})
		return
	}
	o.m.NotifyTotal.WithLabelValues(r.channel, "retry").Inc()
	next := now.Add(backoff[attempts-1])
	_, _ = o.pool.Exec(ctx, "update events_outbox set attempts = $3, next_at = $4, last_error = $5 where event_id = $1 and channel = $2", r.eventID, r.channel, attempts, next, reason) // best effort; the held row is re-picked in a minute
	_, _ = o.pool.Exec(ctx, "update events set delivered = delivered || jsonb_build_object($2::text, $3::text) where id = $1", r.eventID, r.channel, "error: "+reason)
}

// keepOnLane moves the next_at of rows waiting on a live lane a minute on
// before each send, so they stay out of the lag: a lane slowed by one
// user's hanging server delays its own rows only, and pages nobody
// (I-691). Rows of a worker that died come due a minute after its last
// send and are picked up again.
func (o *Outbox) keepOnLane(ctx context.Context, channel string, ids []uuid.UUID) {
	until := o.Now().Add(time.Minute)
	_, _ = o.pool.Exec(ctx, "update events_outbox set next_at = $3 where channel = $1 and event_id = any($2) and next_at < $3", channel, ids, until) // best effort; a row it misses only shows as lag
}

// gaugeLoop sets the gauges every GaugeInterval until ctx ends.
func (o *Outbox) gaugeLoop(ctx context.Context) {
	t := time.NewTicker(GaugeInterval)
	defer t.Stop()
	for {
		o.Gauges(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Gauges sets the outbox depth and lag gauges from the table.
func (o *Outbox) Gauges(ctx context.Context) {
	// The lag is how long the oldest due row has waited for a send: a
	// held row, a retry waiting out its backoff and a row being sent
	// (next_at moved a minute on) are not due (DECISIONS I-691).
	var depth int
	var oldest *time.Time
	if err := o.pool.QueryRow(ctx, "select count(*), min(next_at) filter (where next_at <= $1) from events_outbox", o.Now()).Scan(&depth, &oldest); err == nil {
		o.m.OutboxDepth.Set(float64(depth))
		if oldest != nil {
			o.m.OutboxLagSeconds.Set(o.Now().Sub(*oldest).Seconds())
		} else {
			o.m.OutboxLagSeconds.Set(0)
		}
	}
}

// transactional kinds are account mail: sent whatever notify_email says
// and without an unsubscribe link, since each answers something the user
// did or is about to be charged for (DECISIONS I-269, I-291). The list is
// events.AccountKinds, so a producer and the outbox cannot disagree.
func transactional(kind string) bool { return events.AccountKinds[kind] }

// Title renders the one-line title of a message: what the ntfy Title
// header and ordinary email subjects use.
func Title(m Message) string {
	if m.Kind == TestKind {
		return "repose: test"
	}
	// A user notice names no project: its subject is its title (I-645).
	if events.UserNoticeKinds[m.Kind] {
		return Subject(m)
	}
	// The CLI's `repose events` says the same words (I-634).
	verb := eventverbs.Verb(m.Kind)
	if q := m.Question; q != nil && q.Secret != "" && m.Kind != QuestionClosedKind {
		verb += " for " + q.Secret
	}
	if m.Agent != "" {
		return fmt.Sprintf("%s: %s %s", m.Project, m.Agent, verb)
	}
	return fmt.Sprintf("%s: %s", m.Project, verb)
}

// platformSubjects are the dedicated subject lines DESIGN.md §13 and
// 13-notifications.md §5.6 give platform-originated events: the user, not
// an agent, is what changed state, so "<project>: <verb>" reads wrong. The
// account kinds (I-291) name no project at all.
var platformSubjects = map[string]string{
	"billing_stopped":        "Your machines were stopped: a payment failed",
	"abuse_stopped":          "Your machine was stopped: a cryptocurrency miner was running",
	"power_cut":              "Your machine did not shut down, so repose cut its power",
	"oom_stopped":            "Your machine was stopped: your host ran out of memory",
	"disk_stopped":           "Your machine was stopped: your host's disk is nearly full",
	"machine_crashed":        "Your machine keeps crashing",
	"wake_failed":            "Your frozen machine did not wake",
	"console_blocked":        "Your machine hangs and needs a restart",
	"disk_errors":            "Your machine's disk may be read-only: your host's disk filled up",
	"host_disk_high":         "Your host's disk is filling up",
	"host_offline":           "Your host is offline",
	"host_back":              "Your host is back online",
	"welcome":                "Welcome to repose",
	"waitlist_joined":        "You're on the waitlist",
	"waitlist_invited":       "A seat is yours for 72 hours",
	"waitlist_expired":       "Your seat hold ran out",
	"trial_ending":           "Your free week ends soon",
	"own_trial_ending":       "Your Own hardware trial ends soon",
	"own_trial_ended":        "Your Own hardware trial has ended",
	"pass_granted":           "Your repose pass is active",
	"pass_ending":            "Your repose pass is ending",
	"pass_ended":             "Your repose pass ended",
	"payment_failed":         "Your payment failed",
	"subscription_cancelled": "Your plan is ending",
	"subscription_ended":     "Your plan has ended",
	"plan_changed":           "Your plan changed",
	"egress_stopped":         "Your machines were stopped: egress limit",
	"disk_over_plan":         "Your projects hold more than your plan's disk",
	"machines_restarted":     "The server running your machines restarted",
	"connector_broken":       "A connector stopped working",
	"notify_channel_broken":  "Google Chat notifications stopped",
}

// hostPlurals are the subjects of a host notice that names more than one
// host, whose summary opens "<n> of your hosts" (DECISIONS I-2058).
var hostPlurals = map[string]string{
	"host_offline": "Your hosts are offline",
	"host_back":    "Your hosts are back online",
}

// Subject is the email subject line: Title for agent events, the
// documented wording for platform events.
func Subject(m Message) string {
	if m.Kind == events.KindChannelBroken && strings.Contains(m.Summary, `"channel":"slack"`) {
		return "Slack notifications stopped" // I-1800; the payload names the channel
	}
	if m.Kind == "pass_ending" && strings.Contains(m.Summary, `"trial":true`) {
		return "Your repose free trial ends soon"
	}
	if m.Kind == "pass_ended" && strings.Contains(m.Summary, `"trial":true`) {
		return "Your repose free trial ended"
	}
	if m.Kind == "abuse_stopped" && strings.Contains(m.Summary, "free cloud trial") {
		if strings.HasPrefix(m.Summary, "stopped:") {
			return "Your machine was stopped: sustained unattended CPU"
		}
		return "Your machine was frozen: sustained unattended CPU"
	}
	// A host notice that names several hosts says so (I-2058).
	if plural, ok := hostPlurals[m.Kind]; ok && !strings.HasPrefix(m.Summary, "Your host ") {
		return plural
	}
	if s, ok := platformSubjects[m.Kind]; ok {
		return s
	}
	return Title(m)
}

// Email sends through Resend's HTTP API.
type Email struct {
	APIKey string
	From   string
	HTTP   *http.Client
	URL    string
}

// Send implements Sender.
func (e *Email) Send(ctx context.Context, m Message) error {
	if e.APIKey == "" {
		return fmt.Errorf("email: RESEND_API_KEY not set: %w", ErrNotConfigured)
	}
	if m.Email == "" {
		return Permanent{errors.New("email: user has no address")}
	}
	from := e.From
	if from == "" {
		from = "repose <notify@mailing.repose.run>"
	}
	url := e.URL
	if url == "" {
		url = "https://api.resend.com/emails"
	}
	// One HTML and one text rendering of the same content, in one call
	// (DECISIONS I-291); a client that shows neither still has the subject.
	r, err := Render(m)
	if err != nil {
		return Permanent{fmt.Errorf("email: render %s: %w: %w", m.Kind, ErrRender, err)}
	}
	// No "[repose]" before the subject: the From name already says it, and
	// the brackets cost a phone a third of the line it shows (I-934).
	body := map[string]any{"from": from, "to": []string{m.Email}, "subject": r.Subject, "html": r.HTML, "text": r.Text}
	if m.Unsubscribe != "" {
		// RFC 8058 one-click: the mail client POSTs to the link itself.
		body["headers"] = map[string]string{"List-Unsubscribe": "<" + m.Unsubscribe + ">", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click"}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+e.APIKey)
	req.Header.Set("Content-Type", "application/json")
	// A send that timed out after Resend took it, or a failed mark after a
	// sent one, is retried; the key makes Resend take it once (I-691).
	if m.EventID != uuid.Nil {
		req.Header.Set("Idempotency-Key", m.EventID.String()+"/email")
	}
	client := e.HTTP
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close() // status is all we need
	// A 409 on a keyed request is Resend saying the key is still in
	// flight or was used with another body, not a refusal of the mail:
	// retried, the in-flight one finishes and the same body is answered
	// with the first result.
	if resp.StatusCode >= 500 || resp.StatusCode == 429 || (resp.StatusCode == http.StatusConflict && req.Header.Get("Idempotency-Key") != "") {
		return &statusError{"email", resp.StatusCode, ""}
	}
	if resp.StatusCode >= 400 {
		return Permanent{&statusError{"email", resp.StatusCode, ""}}
	}
	return nil
}

// Ntfy posts to the user's ntfy URL.
type Ntfy struct {
	HTTP *http.Client
}

// Send implements Sender.
func (n *Ntfy) Send(ctx context.Context, m Message) error {
	if m.NtfyURL == "" {
		return Permanent{errors.New("ntfy: no url")}
	}
	// An http://ntfy.sh URL saved before the api refused http goes over
	// https; another http:// server keeps its notices (I-2040's day-2
	// amendment).
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ntfyurl.Sendable(m.NtfyURL), strings.NewReader(m.Summary))
	if err != nil {
		return Permanent{err}
	}
	req.Header.Set("Title", Title(m))
	// Priority says the urgency; no tag, since ntfy shows tags as emoji
	// (DECISIONS I-691).
	req.Header.Set("Priority", ntfyPriority(m.Kind))
	req.Header.Set("Click", m.AnswerURL())
	if a := ntfyActions(m); a != "" {
		req.Header.Set("Actions", a)
	}
	// The URL is the user's: the default client reaches public addresses
	// only and follows no redirect (I-444).
	client := n.HTTP
	if client == nil {
		client = ntfyClient()
	}
	resp, err := client.Do(req)
	for _, refused := range []error{ErrNonPublicAddress, ErrRedirect} {
		if errors.Is(err, refused) {
			return Permanent{fmt.Errorf("ntfy: %w", refused)}
		}
	}
	if err != nil {
		return err
	}
	_ = resp.Body.Close() // status is all we need
	if resp.StatusCode >= 500 || resp.StatusCode == 429 {
		return &statusError{"ntfy", resp.StatusCode, ""}
	}
	if resp.StatusCode >= 400 {
		return Permanent{&statusError{"ntfy", resp.StatusCode, ""}}
	}
	return nil
}

// ntfyPriority is 5 for a question, which waits on the owner, 4 for a done report, a
// failure or a host restart (which may have left machines stopped,
// I-645), 3 for the rest (a message, a platform notice).
func ntfyPriority(kind string) string {
	switch kind {
	case "agent_question":
		return "5"
	case "agent_done", "error", "snapshot_failed", "base_update_failed", "billing_stopped", "destroy_failed", "stop_failed", "power_cut", "freeze_failed", "abuse_stopped", "oom_stopped", "oom_killed", "machine_crashed", "wake_failed", "disk_stopped", "disk_errors", "console_blocked", "host_disk_high", "host_offline", "personal_failed", "boot_failed", "machines_restarted", "trigger_failed", "connector_broken":
		return "4"
	}
	return "3"
}

// ntfyAction is one entry of ntfy's JSON action list.
type ntfyAction struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	URL    string `json:"url"`
	Method string `json:"method,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
}

// ntfyActions renders a question's buttons as ntfy's JSON action list, which
// the Actions header accepts as well as the comma format and which needs no
// quoting rules for an option containing a comma or a semicolon: an http
// button per option POSTing its signed reply link, or one view button to
// the project page when the question takes free text; then the agent's
// link (I-931), while ntfy's three actions last. A message without a link
// has none. Non-ASCII is escaped so the header stays ASCII.
func ntfyActions(m Message) string {
	q := m.Question
	var acts []ntfyAction
	switch {
	case q == nil:
		// A message: a tap opens the project; the link has its button.
	case len(q.Options) > 0 && len(q.Replies) == len(q.Options):
		for i, o := range q.Options {
			acts = append(acts, ntfyAction{Action: "http", Label: o, URL: q.Replies[i], Method: "POST", Clear: true})
		}
		if q.ConfirmURL != "" {
			acts = append(acts, ntfyAction{Action: "view", Label: ConfirmLabel, URL: q.ConfirmURL})
		}
	default:
		label := "Answer"
		if q.Secret != "" {
			label = "Enter " + q.Secret
		}
		acts = append(acts, ntfyAction{Action: "view", Label: label, URL: m.AnswerURL()})
	}
	// The agent's link (I-931), within ntfy's three actions: a question
	// with three options keeps its answers and shows no link.
	if m.Link.Set() && m.Kind != QuestionClosedKind && len(acts) < 3 {
		acts = append(acts, ntfyAction{Action: "view", Label: m.Link.ButtonFit(64), URL: m.Link.URL})
	}
	if len(acts) == 0 {
		return ""
	}
	b, err := json.Marshal(acts)
	if err != nil {
		return ""
	}
	return asciiJSON(string(b))
}

// asciiJSON escapes every non-ASCII rune of a JSON text as \uXXXX.
func asciiJSON(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x80:
			b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			fmt.Fprintf(&b, "\\u%04x\\u%04x", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

// Test sends a test message directly through every configured channel
// of the user and returns per-channel results (POST /me/notify-test).
func (o *Outbox) Test(ctx context.Context, u *store.User) map[string]string {
	out := map[string]string{}
	m := Message{Kind: TestKind, Summary: "This is a test from repose.", Dashboard: o.Dashboard}
	if u.Email != nil {
		m.Email = *u.Email
	}
	if u.NtfyURL != nil {
		m.NtfyURL = *u.NtfyURL
	}
	if u.GChatURL != nil {
		m.GChatURL = *u.GChatURL
	}
	if u.TZ != nil {
		m.TZ = *u.TZ
	}
	if u.NotifyEmail && m.Email != "" {
		out["email"], _ = o.try(ctx, "email", m)
	}
	if m.NtfyURL != "" {
		var why string
		if out["ntfy"], why = o.try(ctx, "ntfy", m); why != "" {
			// The URL is the user's, so why it failed is theirs to fix
			// (DECISIONS I-622): ntfy_error says it in a few words.
			out["ntfy_error"] = why
		}
	}
	// A broken Google Chat webhook is tried too: a test that gets through
	// clears the mark, and one Google refuses marks it (I-692).
	if m.GChatURL != "" {
		var why string
		gm := m
		gm.EventID = uuid.New()
		var err error
		if out["gchat"], why, err = o.tryErr(ctx, "gchat", gm); why != "" {
			out["gchat_error"] = why
		}
		var broken *ErrChannelBroken
		switch {
		case err == nil && u.GChatBrokenAt != nil:
			if _, err := o.pool.Exec(ctx, "update users set gchat_broken_at = null where id = $1 and gchat_url = $2", u.ID, m.GChatURL); err != nil {
				o.log.Error("clear channel broken", "event", "notify_fail", "channel", "gchat", "err", err.Error())
			}
		case errors.As(err, &broken):
			o.markBroken(ctx, u.ID, m.GChatURL)
		}
	}
	// Slack is tried when the app is installed, broken or not: a test
	// that gets through clears the mark (I-1800).
	if sl, ok := o.senders[events.ChannelSlack].(*Slack); ok && sl.Svc.Enabled() {
		if _, err := sl.Svc.Get(ctx, u.ID); err == nil {
			sm := m
			sm.UserID = u.ID
			var why string
			if out["slack"], why = o.try(ctx, events.ChannelSlack, sm); why != "" {
				out["slack_error"] = why
			}
		}
	}
	// Web push goes to every browser that has it on (I-1926); a browser
	// the push service has forgotten is removed by the send.
	if wp, ok := o.senders[events.ChannelWebPush].(*WebPush); ok && wp.Enabled() {
		var n int
		if err := o.pool.QueryRow(ctx, "select count(*) from push_subscriptions where user_id = $1", u.ID).Scan(&n); err == nil && n > 0 {
			pm := m
			pm.UserID = u.ID
			var why string
			if out["webpush"], why = o.try(ctx, events.ChannelWebPush, pm); why != "" {
				out["webpush_error"] = why
			}
		}
	}
	return out
}

// try sends m on channel: "ok", or "error" with why in a few words.
func (o *Outbox) try(ctx context.Context, channel string, m Message) (string, string) {
	res, why, _ := o.tryErr(ctx, channel, m)
	return res, why
}

// tryErr is try, with the send's error.
func (o *Outbox) tryErr(ctx context.Context, channel string, m Message) (string, string, error) {
	s := o.senders[channel]
	if s == nil {
		return "error", "not configured on this server", errors.New("no sender")
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.Send(sctx, m); err != nil {
		o.log.Warn("notify test failed", "event", "notify_fail", "channel", channel)
		return "error", sendFailure(err), err
	}
	return "ok", "", nil
}

// TestKind is the kind of POST /me/notify-test's message, titled
// "repose: test" (DECISIONS I-691). It is never an event.
const TestKind = "test"

// Errors a send names without the URL.
var (
	ErrNotConfigured = errors.New("not configured on this server")
	ErrRender        = errors.New("the message did not render")
)

// sendFailure is a failed send in a few words a user can act on: the
// status the server answered, or why there was none. Never the URL. It is
// what events.delivered stores and what the test route answers.
func sendFailure(err error) string {
	var status *statusError
	var dns *net.DNSError
	var broken *ErrChannelBroken
	var slackErr *slack.APIError
	switch {
	case errors.Is(err, ErrNotConfigured):
		return "not configured on this server"
	case errors.Is(err, ErrRender):
		return "the message did not render"
	case errors.As(err, &broken):
		return fmt.Sprintf("the server answered %d: the webhook was deleted, or its space removed it", broken.Code)
	case errors.As(err, &slackErr):
		return "Slack answered " + slackErr.Code
	case errors.Is(err, slack.ErrNotConnected):
		return "Slack is not connected"
	case errors.Is(err, ErrNoBrowser):
		return "no browser has notifications on"
	case errors.As(err, &status):
		return fmt.Sprintf("the server answered %d", status.code)
	case errors.Is(err, ErrNonPublicAddress):
		return "the address is not on the public internet"
	case errors.Is(err, ErrRedirect):
		return "the server redirects, and repose follows no redirect"
	case errors.Is(err, context.DeadlineExceeded):
		return "no answer within 15 seconds"
	case errors.As(err, &dns):
		return "the host name does not resolve"
	}
	return "could not connect"
}

// statusError is an HTTP answer a sender treats as a failure.
type statusError struct {
	channel string
	code    int
	// detail is the provider's own reason, decoded from its body and
	// never the body itself, for the operator log (I-922).
	detail string
}

func (e *statusError) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("%s: status %d", e.channel, e.code)
	}
	return fmt.Sprintf("%s: status %d: %s", e.channel, e.code, e.detail)
}
