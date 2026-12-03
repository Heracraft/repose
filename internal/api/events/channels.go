package events

import (
	"context"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
)

// Channel names, as events_outbox.channel, events.delivered's keys and
// questions.answered_via spell them.
const (
	ChannelEmail = "email"
	ChannelNtfy  = "ntfy"
	ChannelGChat = "gchat"
	// ChannelSlack is the Slack app (DECISIONS I-1800).
	ChannelSlack = "slack"
	// ChannelWebPush is browser notifications (DECISIONS I-1926): one
	// outbox row per event, sent to every browser the user turned on.
	ChannelWebPush = "webpush"
)

// Channels lists the channels a user's notifications go to, in the order
// their outbox rows are written: email when notify_email is on and the
// account has an address, ntfy when a URL is set, Google Chat when a
// webhook is set that Google has not refused (DECISIONS I-692), Slack when
// the app is installed and Slack has not refused it (I-1800), web push
// when a browser of the user's has turned it on (I-1926). Every
// place that queues a notification or counts the user's channels reads
// this one list (enqueue, InsertUserNotice, the questions store's
// no_channel check), so a new channel is added here once (DECISIONS I-691).
func Channels(ctx context.Context, q store.Querier, userID uuid.UUID) ([]string, error) {
	var email, ntfy, gchat, slack, push bool
	if err := q.QueryRow(ctx, `select u.notify_email and coalesce(u.email, '') <> '', coalesce(u.ntfy_url, '') <> '',
		coalesce(u.gchat_url, '') <> '' and u.gchat_broken_at is null,
		exists (select 1 from slack_installs s where s.user_id = u.id and s.broken_at is null),
		exists (select 1 from push_subscriptions ps where ps.user_id = u.id) from users u where u.id = $1`, userID).Scan(&email, &ntfy, &gchat, &slack, &push); err != nil {
		return nil, err
	}
	var out []string
	if email {
		out = append(out, ChannelEmail)
	}
	if ntfy {
		out = append(out, ChannelNtfy)
	}
	if gchat {
		out = append(out, ChannelGChat)
	}
	if slack {
		out = append(out, ChannelSlack)
	}
	if push {
		out = append(out, ChannelWebPush)
	}
	return out, nil
}

// DropQueued deletes the user's queued deliveries on channel: their
// projects' events and their user notices, never account mail, which is
// transactional and ignores the notify settings (I-269). Turning a channel
// off calls it, so nothing more reaches a channel the user just turned
// off (DECISIONS I-691: before, a queued machines_restarted notice, which
// names no project, still went out).
func DropQueued(ctx context.Context, q store.Querier, userID uuid.UUID, channel string) error {
	_, err := q.Exec(ctx, `delete from events_outbox o using events e left join projects p on p.id = e.project_id
		where o.event_id = e.id and o.channel = $2 and coalesce(p.user_id, e.user_id) = $1 and not (e.kind = any($3))`,
		userID, channel, accountKindList())
	return err
}

func accountKindList() []string {
	out := make([]string, 0, len(AccountKinds))
	for k := range AccountKinds {
		out = append(out, k)
	}
	return out
}
