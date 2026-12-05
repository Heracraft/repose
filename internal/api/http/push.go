package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/webpush"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// Browser notifications (DECISIONS I-1926): a browser that turned them on
// from Settings → Notifications sends its PushSubscription here, and the
// outbox's web push channel sends to every browser the user has.

// MaxPushDevices is how many browsers one account may turn on.
const MaxPushDevices = 20

// endpointHash names a subscription without its endpoint, which is a
// capability URL: the page hashes its own browser's endpoint the same way
// to find its row.
func endpointHash(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:8])
}

// pushJSON is GET /me's notify.push: null when the server has no VAPID
// key, else the key a browser subscribes with and the browsers that are
// on, newest first.
func (s *Server) pushJSON(ctx context.Context, u *store.User) (any, error) {
	if !s.d.WebPush.Enabled() {
		return nil, nil
	}
	rows, err := s.d.Pool.Query(ctx, "select id, endpoint, label, created_at from push_subscriptions where user_id = $1 order by created_at desc", u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var endpoint, label string
		var created time.Time
		if err := rows.Scan(&id, &endpoint, &label, &created); err != nil {
			return nil, err
		}
		devices = append(devices, map[string]any{"id": id, "label": label, "created_at": created.UTC(), "endpoint_hash": endpointHash(endpoint)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"public_key": s.d.WebPush.Push.Keys.Public, "devices": devices}, nil
}

// addPushSubscription is POST /me/push-subscriptions: {endpoint, keys:
// {p256dh, auth}} → 201 {id, label, created_at, endpoint_hash}. The same
// endpoint again is the same browser: its keys are replaced and it moves
// to this account, so a browser signed into another account first does
// not notify both.
func (s *Server) addPushSubscription(w http.ResponseWriter, r *http.Request) error {
	if !s.d.WebPush.Enabled() {
		return errf("unavailable", "Browser notifications are not set up on this server.")
	}
	u := userFrom(r.Context())
	var body struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	sub := webpush.Subscription{Endpoint: body.Endpoint, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth}
	if err := webpush.CheckSubscription(sub); err != nil {
		return errf("invalid", "%s", err.Error())
	}
	label := browserLabel(r.UserAgent())
	var id uuid.UUID
	var created time.Time
	err := db.InTx(r.Context(), s.d.Pool, func(tx db.Tx) error {
		var n int
		if err := tx.QueryRow(r.Context(), "select count(*) from push_subscriptions where user_id = $1 and endpoint <> $2", u.ID, sub.Endpoint).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPushDevices {
			return errf("invalid", "You have browser notifications on in %d browsers, the most an account can have. Turn one off first.", MaxPushDevices)
		}
		return tx.QueryRow(r.Context(), `insert into push_subscriptions (id, user_id, endpoint, p256dh, auth, label) values ($1, $2, $3, $4, $5, $6)
			on conflict (endpoint) do update set user_id = excluded.user_id, p256dh = excluded.p256dh, auth = excluded.auth, label = excluded.label
			returning id, created_at`, store.NewID(), u.ID, sub.Endpoint, sub.P256dh, sub.Auth, label).Scan(&id, &created)
	})
	if err != nil {
		return err
	}
	obs.Logger(r.Context(), s.d.Log).Info("browser notifications on", "event", "webpush_subscribe", "user_id", u.ID.String(), "device_id", id.String())
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "label": label, "created_at": created.UTC(), "endpoint_hash": endpointHash(sub.Endpoint)})
	return nil
}

// deletePushSubscription is DELETE /me/push-subscriptions/{id}: the
// browser is off. With the last one gone, the queued web push rows go
// too, as turning any channel off drops its queue (I-691).
func (s *Server) deletePushSubscription(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return errf("not_found", "no such browser")
	}
	err = db.InTx(r.Context(), s.d.Pool, func(tx db.Tx) error {
		tag, err := tx.Exec(r.Context(), "delete from push_subscriptions where id = $1 and user_id = $2", id, u.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errf("not_found", "no such browser")
		}
		var left bool
		if err := tx.QueryRow(r.Context(), "select exists (select 1 from push_subscriptions where user_id = $1)", u.ID).Scan(&left); err != nil {
			return err
		}
		if !left {
			return events.DropQueued(r.Context(), tx, u.ID, events.ChannelWebPush)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// browserLabel names a browser in a few words from its User-Agent
// ("Chrome on macOS"), which is all the row keeps of it.
func browserLabel(ua string) string {
	browser := "Browser"
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Chrome/"), strings.Contains(ua, "CriOS/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	}
	os := ""
	switch {
	case strings.Contains(ua, "iPhone"):
		os = "iPhone"
	case strings.Contains(ua, "iPad"):
		os = "iPad"
	case strings.Contains(ua, "Android"):
		os = "Android"
	case strings.Contains(ua, "Mac OS X"), strings.Contains(ua, "Macintosh"):
		os = "macOS"
	case strings.Contains(ua, "Windows"):
		os = "Windows"
	case strings.Contains(ua, "CrOS"):
		os = "ChromeOS"
	case strings.Contains(ua, "Linux"):
		os = "Linux"
	}
	if os == "" {
		return browser
	}
	return browser + " on " + os
}
