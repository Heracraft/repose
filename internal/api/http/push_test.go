package httpapi_test

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/heracraft/repose/internal/api/events"
	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/webpush"
)

func pushBrowser(t *testing.T, endpoint string) map[string]any {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]byte, 16)
	_, _ = rand.Read(a)
	return map[string]any{"endpoint": endpoint, "keys": map[string]any{
		"p256dh": base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(a)}}
}

// TestPushRoutesOff (I-1926): a server with no VAPID key starts, says push
// is off, and refuses a subscription.
func TestPushRoutesOff(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-pushoff", "pushoff")
	r := e.do(t, tok, "GET", "/me", nil)
	if n := r.body["notify"].(map[string]any); n["push"] != nil {
		t.Fatalf("push without a key: %v", n["push"])
	}
	if r := e.do(t, tok, "POST", "/me/push-subscriptions", pushBrowser(t, "https://push.example.test/x")); r.status != 503 || errCode(r) != "unavailable" {
		t.Fatalf("subscribe without a key: %d %s", r.status, r.raw)
	}
}

// TestPushRoutes (I-1926): a browser turns notifications on, /me lists it
// by its endpoint's hash and never the endpoint, the test reaches it, and
// a push service that forgot it removes it.
func TestPushRoutes(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusCreated)
	var hits atomic.Int32
	ps := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer ps.Close()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	raw, _ := priv.Bytes()
	keys, err := webpush.ParseKey(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, nil, func(d *httpapi.Deps) {
		wp := &notify.WebPush{Pool: d.Pool, Push: &webpush.Sender{Keys: keys, Subject: "https://repose.run", HTTP: ps.Client()}}
		d.WebPush = wp
		d.Outbox = notify.New(d.Pool, map[string]notify.Sender{events.ChannelWebPush: wp}, d.Metrics, d.Log)
	})
	tok := e.signIn(t, "sub-push", "push")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update users set notify_email = false where logto_sub = 'sub-push'"); err != nil {
		t.Fatal(err)
	}
	endpoint := ps.URL + "/fcm/send/abc"
	b := pushBrowser(t, endpoint)
	r := e.do(t, tok, "POST", "/me/push-subscriptions", b)
	if r.status != 201 || r.body["id"] == "" || r.body["endpoint_hash"] == "" || strings.Contains(string(r.raw), endpoint) {
		t.Fatalf("subscribe: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	// The same browser again is the same row.
	if r := e.do(t, tok, "POST", "/me/push-subscriptions", pushBrowser(t, endpoint)); r.status != 201 || r.body["id"] != id {
		t.Fatalf("resubscribe: %d %s", r.status, r.raw)
	}
	for _, bad := range []map[string]any{
		pushBrowser(t, "http://push.example.test/x"),
		{"endpoint": "https://push.example.test/x", "keys": map[string]any{"p256dh": "AAAA", "auth": "AAAA"}},
	} {
		if r := e.do(t, tok, "POST", "/me/push-subscriptions", bad); r.status != 400 {
			t.Fatalf("bad subscription: %d %s", r.status, r.raw)
		}
	}
	r = e.do(t, tok, "GET", "/me", nil)
	push := r.body["notify"].(map[string]any)["push"].(map[string]any)
	devs := push["devices"].([]any)
	if push["public_key"] != keys.Public || len(devs) != 1 || devs[0].(map[string]any)["id"] != id || strings.Contains(string(r.raw), endpoint) {
		t.Fatalf("me: %s", r.raw)
	}
	if r := e.do(t, tok, "POST", "/me/notify-test", nil); r.status != 200 || r.body["webpush"] != "ok" || hits.Load() != 1 {
		t.Fatalf("test: %d %s (hits %d)", r.status, r.raw, hits.Load())
	}
	// The push service forgot the browser: the test says so and the row goes.
	status.Store(http.StatusGone)
	if r := e.do(t, tok, "POST", "/me/notify-test", nil); r.body["webpush"] != "error" || r.body["webpush_error"] != "no browser has notifications on" {
		t.Fatalf("test after 410: %s", r.raw)
	}
	r = e.do(t, tok, "GET", "/me", nil)
	if devs := r.body["notify"].(map[string]any)["push"].(map[string]any)["devices"].([]any); len(devs) != 0 {
		t.Fatalf("a forgotten browser stays: %v", devs)
	}
	// Turning one off, and another account's id is not found.
	status.Store(http.StatusCreated)
	r = e.do(t, tok, "POST", "/me/push-subscriptions", pushBrowser(t, endpoint))
	id = r.body["id"].(string)
	other := e.signIn(t, "sub-push2", "push2")
	if r := e.do(t, other, "DELETE", "/me/push-subscriptions/"+id, nil); r.status != 404 {
		t.Fatalf("another account's browser: %d", r.status)
	}
	if r := e.do(t, tok, "DELETE", "/me/push-subscriptions/"+id, nil); r.status != 204 {
		t.Fatalf("delete: %d %s", r.status, r.raw)
	}
	if strings.Contains(e.logs.String(), endpoint) {
		t.Fatal("the endpoint reached the log")
	}
}
