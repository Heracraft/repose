package notify_test

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/webpush"
	"github.com/heracraft/repose/internal/db/testdb"
)

// pushService is a push service: it answers each path with the status
// set for it and counts what it was sent.
type pushService struct {
	mu     sync.Mutex
	status map[string]int
	got    map[string]int
	enc    map[string]string
}

func (p *pushService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got[r.URL.Path]++
	p.enc[r.URL.Path] = r.Header.Get("Content-Encoding") + " " + r.Header.Get("Urgency")
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s := p.status[r.URL.Path]
	if s == 0 {
		s = http.StatusCreated
	}
	w.WriteHeader(s)
}

func browserKeys(t *testing.T) (p256dh, auth string) {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]byte, 16)
	_, _ = rand.Read(a)
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(a)
}

func vapidKeys(t *testing.T) *webpush.Keys {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := priv.Bytes()
	k, err := webpush.ParseKey(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestWebPushChannel (I-1926): an event reaches every browser of the user
// on one outbox row; a browser the push service forgot (410) is deleted;
// the row is sent when one browser took it, and fails with the user's
// words when none is left.
func TestWebPushChannel(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	m := metrics.NewNop()
	uid, pid := seed(t, pool, "")
	if _, err := pool.Exec(ctx, "update users set notify_email = false where id = $1", uid); err != nil {
		t.Fatal(err)
	}
	ps := &pushService{status: map[string]int{"/gone": http.StatusGone}, got: map[string]int{}, enc: map[string]string{}}
	srv := httptest.NewTLSServer(ps)
	defer srv.Close()
	for _, path := range []string{"/live", "/gone"} {
		p, a := browserKeys(t)
		if _, err := pool.Exec(ctx, "insert into push_subscriptions (id, user_id, endpoint, p256dh, auth, label) values ($1, $2, $3, $4, $5, 'Chrome on Linux')", store.NewID(), uid, srv.URL+path, p, a); err != nil {
			t.Fatal(err)
		}
	}
	if ch, err := events.Channels(ctx, pool, mustUUID(uid)); err != nil || len(ch) != 1 || ch[0] != events.ChannelWebPush {
		t.Fatalf("channels %v %v", ch, err)
	}
	wp := &notify.WebPush{Pool: pool, Push: &webpush.Sender{Keys: vapidKeys(t), Subject: "https://repose.run", HTTP: srv.Client()}}
	now := time.Now()
	ob := notify.New(pool, map[string]notify.Sender{events.ChannelWebPush: wp}, m, log)
	ob.Now = func() time.Time { return now }
	ing := events.New(pool, m, log)
	id, _, err := ing.Insert(ctx, events.Incoming{ProjectID: mustUUID(pid), TS: now, Kind: "agent_done", Agent: "claude", Summary: "Added auth flow"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if n, err := ob.Once(ctx); err != nil || n != 1 {
		t.Fatalf("pass %d %v", n, err)
	}
	if ps.got["/live"] != 1 || ps.got["/gone"] != 1 || ps.enc["/live"] != "aes128gcm normal" {
		t.Fatalf("push service saw %v %v", ps.got, ps.enc)
	}
	var left int
	_ = pool.QueryRow(ctx, "select count(*) from push_subscriptions where user_id = $1", uid).Scan(&left)
	if left != 1 {
		t.Fatalf("%d browsers left, want the live one", left)
	}
	var delivered string
	if err := pool.QueryRow(ctx, "select coalesce(delivered ->> 'webpush', '') from events where id = $1", id).Scan(&delivered); err != nil || delivered == "" || strings.HasPrefix(delivered, "error") || strings.HasPrefix(delivered, "failed") {
		t.Fatalf("delivered %q %v", delivered, err)
	}
	if strings.Contains(delivered, srv.URL) {
		t.Fatal("delivered names the endpoint")
	}

	// A question is urgent; and once the last browser is forgotten the
	// row fails in the user's words, and the channel is gone.
	ps.mu.Lock()
	ps.status["/live"] = http.StatusNotFound
	ps.mu.Unlock()
	id2, _, err := ing.Insert(ctx, events.Incoming{ProjectID: mustUUID(pid), TS: now, Kind: "agent_message", Agent: "claude", Summary: "second"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := ob.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select coalesce(delivered ->> 'webpush', '') from events where id = $1", id2).Scan(&delivered); err != nil || delivered != "failed: no browser has notifications on" {
		t.Fatalf("delivered %q %v", delivered, err)
	}
	if ch, _ := events.Channels(ctx, pool, mustUUID(uid)); len(ch) != 0 {
		t.Fatalf("channels after the last browser went: %v", ch)
	}
}

// PushPayload is what the service worker reads: the title ntfy shows, the
// summary, where a click goes, and a tag per question.
func TestPushPayload(t *testing.T) {
	q := mustUUID(store.NewID().String())
	b, err := notify.PushPayload(notify.Message{Kind: "agent_question", Agent: "claude", Project: "todo-app", Summary: strings.Repeat("é", 2000), Dashboard: "https://repose.run",
		Question: &notify.QuestionLinks{ID: q, Expires: time.Now().Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	var p struct{ Title, Body, URL, Tag string }
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if p.Title != "todo-app: claude asks" || p.URL != "https://repose.run/questions" || p.Tag != "q-"+q.String() || len(p.Body) > 2048 || len(b) > webpush.MaxPayload {
		t.Fatalf("payload %+v (%d bytes)", p, len(b))
	}
}
