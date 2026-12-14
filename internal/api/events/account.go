package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// AccountKinds are the events that name a user and no project (0007,
// I-269; I-291): the emails about the account itself. Each is
// transactional mail, sent whatever notify_email says and without an
// unsubscribe link, because each answers something the user did or is
// about to be charged for (docs/features/notifications.md, "Account
// emails"). Their summary is a small JSON object of the fields the
// template renders, documented there per kind.
var AccountKinds = map[string]bool{
	"welcome":                true,
	"waitlist_joined":        true,
	"waitlist_invited":       true,
	"waitlist_expired":       true,
	"trial_ending":           true,
	"payment_failed":         true,
	"subscription_cancelled": true,
	"subscription_ended":     true,
	"plan_changed":           true,
	"egress_stopped":         true,
	"disk_over_plan":         true,
	// The Own hardware trial (I-1814, I-1816): a warning three days and
	// one day before it ends, and its end.
	"own_trial_ending": true,
	"own_trial_ended":  true,
	// Hosted trial passes (I-2111, I-2112): direct grant, warnings at three
	// days and one day left, and end.
	"pass_granted": true,
	"pass_ending":  true,
	"pass_ended":   true,
	// A channel stopped working (I-692): sent whatever notify_email says,
	// since the user may have no working channel left to hear it on.
	KindChannelBroken: true,
}

// KindChannelBroken is the account email sent once when Google refuses a
// user's Chat webhook. Its summary is {channel, space, since}.
const KindChannelBroken = "notify_channel_broken"

// ErrNotAccountKind is InsertAccount's answer to a kind outside
// AccountKinds: a project event written without a project would reach
// the outbox with no template for it.
var ErrNotAccountKind = errors.New("events: not an account kind")

// InsertAccount writes a user-only event and its email outbox row in the
// caller's transaction (or on the pool), so an invitation, an expiry or a
// new account and its email are one commit. payload is marshalled into
// events.summary; nil writes an empty summary. The outbox row is written
// only when the user has an address: account mail ignores notify_email,
// which the outbox worker knows from the kind. The event id is returned.
func InsertAccount(ctx context.Context, q store.Querier, userID uuid.UUID, ts time.Time, kind string, payload any) (uuid.UUID, error) {
	if !AccountKinds[kind] {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrNotAccountKind, kind)
	}
	summary := ""
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return uuid.Nil, err
		}
		summary = string(b)
	}
	id := store.NewID()
	if _, err := q.Exec(ctx, `insert into events (id, project_id, user_id, ts, ts_second, kind, summary, source) values ($1, null, $2, $3, $4, $5, $6, 'api')`,
		id, userID, ts, ts.Unix(), kind, summary); err != nil {
		return uuid.Nil, err
	}
	var email *string
	if err := q.QueryRow(ctx, "select email from users where id = $1", userID).Scan(&email); err != nil {
		return uuid.Nil, err
	}
	if email != nil && *email != "" {
		if _, err := q.Exec(ctx, "insert into events_outbox (event_id, channel) values ($1, 'email')", id); err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

// Account is InsertAccount on the ingest's pool at its clock, for
// producers outside a transaction (the plan emails of I-291).
func (i *Ingest) Account(ctx context.Context, userID uuid.UUID, kind string, payload any) (uuid.UUID, error) {
	id, err := InsertAccount(ctx, i.pool, userID, i.now(), kind, payload)
	if err == nil {
		i.m.EventsTotal.WithLabelValues(kind).Inc()
	}
	return id, err
}

// UserNoticeKinds are the notifications that name a user and no project
// but are not account mail: a platform event that touched several of the
// user's machines at once, told once rather than once per machine. Unlike
// AccountKinds they follow the user's channels: email only with
// notify_email on (and the unsubscribe link), ntfy when a URL is set. The
// summary is the plain text of the notice. machines_restarted is the
// server under the user's machines restarting (DECISIONS I-645).
var UserNoticeKinds = map[string]bool{
	"machines_restarted": true,
	// A connector's provider refused its token (DECISIONS I-1850): told
	// once, until the owner replaces it or the check passes again.
	KindConnectorBroken: true,
	// A host of the user's own past most of its disk pool (DECISIONS
	// I-1992): told once a day per host while it stays there.
	HostDiskHighKind: true,
	// A host of the user's own stopped answering, and answers again
	// (DECISIONS I-2058): one notice per owner per sweep, naming the
	// hosts.
	HostOfflineKind: true,
	HostBackKind:    true,
}

// KindConnectorBroken is the notice a broken connector sends once.
const KindConnectorBroken = "connector_broken"

// ErrNotUserNoticeKind is InsertUserNotice's answer to another kind.
var ErrNotUserNoticeKind = errors.New("events: not a user notice kind")

// InsertUserNotice writes a user-only notice and an outbox row per
// channel the user has on, in the caller's transaction, and returns the
// event id. With no channel on, the event is still written.
func InsertUserNotice(ctx context.Context, q store.Querier, userID uuid.UUID, ts time.Time, kind, summary string) (uuid.UUID, error) {
	if !UserNoticeKinds[kind] {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrNotUserNoticeKind, kind)
	}
	id := store.NewID()
	if _, err := q.Exec(ctx, `insert into events (id, project_id, user_id, ts, ts_second, kind, summary, source) values ($1, null, $2, $3, $4, $5, $6, 'api')`,
		id, userID, ts, ts.Unix(), kind, store.CleanText(summary, MaxNoticeSummary)); err != nil {
		return uuid.Nil, err
	}
	channels, err := Channels(ctx, q, userID)
	if err != nil {
		return uuid.Nil, err
	}
	for _, ch := range channels {
		if _, err := q.Exec(ctx, "insert into events_outbox (event_id, channel) values ($1, $2)", id, ch); err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

// MaxNoticeSummary caps a user notice's text: one line per machine of a
// user's, which can pass the 1 KB of a project event.
const MaxNoticeSummary = 8192

// InsertProjectQuiet writes a project event that notifies nobody (a kind
// outside the notifying set, such as host_restarted, DECISIONS I-645) in
// the caller's transaction, so it commits with whatever it records.
func InsertProjectQuiet(ctx context.Context, q store.Querier, projectID uuid.UUID, ts time.Time, kind, summary string) error {
	if notifyKinds[kind] {
		return fmt.Errorf("events: %s notifies; use Insert", kind)
	}
	_, err := q.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary, source) values ($1, $2, $3, $4, $5, $6, 'api')`,
		store.NewID(), projectID, ts, ts.Unix(), kind, store.CleanText(summary, MaxSummary))
	return err
}

// QuestionClosedKind says how a question closed, to the channels whose
// message asked it: a reply in its Google Chat thread, since Chat cannot
// edit the card that asked it (DECISIONS I-692), and the Slack message
// updated in place (I-1800). It is a user-only event, so no project's
// events list shows it, and its outbox rows are those channels' only. The
// summary is a QuestionClosed object.
const QuestionClosedKind = "question_closed"

// QuestionClosed is a question_closed event's summary.
type QuestionClosed struct {
	QuestionID uuid.UUID `json:"question_id"`
	Text       string    `json:"text"`
}

// closeChannels are the channels a question's close is said on.
var closeChannels = map[string]bool{ChannelGChat: true, ChannelSlack: true}

// InsertQuestionClosed queues the close of a question on each of
// channels (gchat, slack) that is still on for the user. There is one
// question_closed event per question: a later call adds the rows of a
// channel the first one did not name (a Slack message that posted after
// the close was first said in Chat) and never a second row for a channel
// that already has one or was already sent. It reports whether it queued
// anything.
func InsertQuestionClosed(ctx context.Context, q store.Querier, userID uuid.UUID, ts time.Time, c QuestionClosed, channels ...string) (bool, error) {
	if len(channels) == 0 {
		channels = []string{ChannelGChat} // the shape before I-1800
	}
	chans, err := Channels(ctx, q, userID)
	if err != nil {
		return false, err
	}
	var on []string
	for _, ch := range chans {
		if closeChannels[ch] && slices.Contains(channels, ch) {
			on = append(on, ch)
		}
	}
	if len(on) == 0 {
		return false, nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return false, err
	}
	var id uuid.UUID
	err = q.QueryRow(ctx, `select id from events where user_id = $1 and kind = $2 and summary::jsonb->>'question_id' = $3`, userID, QuestionClosedKind, c.QuestionID.String()).Scan(&id)
	switch {
	case db.IsNoRows(err):
		id = store.NewID()
		tag, err := q.Exec(ctx, `insert into events (id, project_id, user_id, ts, ts_second, kind, summary, source)
			select $1, null, $2, $3, $4, $5, $6, 'api'
			where not exists (select 1 from events where user_id = $2 and kind = $5 and summary::jsonb->>'question_id' = $7)`,
			id, userID, ts, ts.Unix(), QuestionClosedKind, string(b), c.QuestionID.String())
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
	case err != nil:
		return false, err
	}
	queued := false
	for _, ch := range on {
		tag, err := q.Exec(ctx, `insert into events_outbox (event_id, channel) select $1, $2
			where not exists (select 1 from events where id = $1 and delivered ? $2) on conflict do nothing`, id, ch)
		if err != nil {
			return false, err
		}
		queued = queued || tag.RowsAffected() > 0
	}
	return queued, nil
}
