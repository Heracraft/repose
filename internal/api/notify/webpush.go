package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/webpush"
	"github.com/heracraft/repose/internal/db"
)

// WebPush sends a message to every browser the user turned browser
// notifications on in (DECISIONS I-1926). One outbox row reaches all of
// them: a browser the push service has forgotten (404 or 410) is deleted,
// and the row counts as sent when one browser took it, so a retry never
// shows a message twice on a browser that already has it.
type WebPush struct {
	Pool *db.Pool
	// Push is nil when WEBPUSH_VAPID_PRIVATE_KEY is unset: web push is
	// off and a send says it is not configured.
	Push *webpush.Sender
	Now  func() time.Time
}

// Enabled reports whether the server has a VAPID key.
func (w *WebPush) Enabled() bool { return w != nil && w.Push != nil }

// pushPayload is what the service worker (apps/web/static/push-sw.js)
// reads: it shows title and body, and a click opens url. A later message
// with the same tag replaces the earlier one on screen.
type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// maxPushBody keeps a payload well inside webpush.MaxPayload whatever the
// title and the URL are.
const maxPushBody = 2048

// pushTTL is how long a push service keeps a message for a browser that
// is offline: a question until it expires, everything else a day.
func pushTTL(m Message, now time.Time) time.Duration {
	if q := m.Question; q != nil && !q.Expires.IsZero() && m.Kind != QuestionClosedKind {
		if d := q.Expires.Sub(now); d < 24*time.Hour {
			return max(d, time.Minute)
		}
	}
	return 24 * time.Hour
}

// PushPayload is the JSON one message carries to the browser.
func PushPayload(m Message) ([]byte, error) {
	body := m.Summary
	if len(body) > maxPushBody {
		body = body[:maxPushBody]
		for !utf8.ValidString(body) {
			body = body[:len(body)-1]
		}
	}
	tag := "test"
	switch {
	case m.Question != nil && m.Question.ID != uuid.Nil:
		tag = "q-" + m.Question.ID.String()
	case m.EventID != uuid.Nil:
		tag = "e-" + m.EventID.String()
	}
	return json.Marshal(pushPayload{Title: Title(m), Body: body, URL: m.AnswerURL(), Tag: tag})
}

// Send implements Sender.
func (w *WebPush) Send(ctx context.Context, m Message) error {
	if !w.Enabled() {
		return fmt.Errorf("webpush: WEBPUSH_VAPID_PRIVATE_KEY not set: %w", ErrNotConfigured)
	}
	payload, err := PushPayload(m)
	if err != nil {
		return Permanent{err}
	}
	rows, err := w.Pool.Query(ctx, "select id, endpoint, p256dh, auth from push_subscriptions where user_id = $1 order by created_at", m.UserID)
	if err != nil {
		return err
	}
	type sub struct {
		id uuid.UUID
		s  webpush.Subscription
	}
	var subs []sub
	for rows.Next() {
		var s sub
		if err := rows.Scan(&s.id, &s.s.Endpoint, &s.s.P256dh, &s.s.Auth); err != nil {
			rows.Close()
			return err
		}
		subs = append(subs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(subs) == 0 {
		return Permanent{ErrNoBrowser}
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	urgency := webpush.UrgencyNormal
	if m.Kind == "agent_question" {
		urgency = webpush.UrgencyHigh
	}
	ttl := pushTTL(m, now())
	sent := 0
	var last error
	for _, s := range subs {
		err := w.Push.Send(ctx, s.s, payload, ttl, urgency)
		switch {
		case err == nil:
			sent++
			_, _ = w.Pool.Exec(ctx, "update push_subscriptions set last_ok_at = $2 where id = $1", s.id, now()) // a missed stamp costs nothing
		case errors.Is(err, webpush.ErrGone):
			// The browser unsubscribed or its data was cleared: the
			// push service will never take another message for it.
			if _, err := w.Pool.Exec(ctx, "delete from push_subscriptions where id = $1", s.id); err != nil {
				last = err
			}
		default:
			last = err
		}
	}
	if sent > 0 {
		return nil
	}
	var se *webpush.StatusError
	switch {
	case last == nil:
		return Permanent{ErrNoBrowser}
	case errors.As(last, &se) && se.Status != 429 && se.Status < 500:
		return Permanent{&statusError{"webpush", se.Status, ""}}
	case errors.As(last, &se):
		return &statusError{"webpush", se.Status, ""}
	}
	return last
}

// ErrNoBrowser is a user whose browsers have all turned notifications
// off, or never had them on.
var ErrNoBrowser = errors.New("no browser has notifications on")
