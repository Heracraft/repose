package webhook

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// lb-sec F7 (ENG-284): the edge's forwarding fields are the only ones the
// app sees. A sender's X-Forwarded-For used to arrive ahead of the edge's,
// so an app reading the first value took the sender's word for its address.
func TestSenderForwardingHeadersAreDropped(t *testing.T) {
	hp := newHarness(t)
	r := hp.post([]byte("{}"), map[string]string{
		"X-Forwarded-For": "6.6.6.6", "X-Forwarded-Host": "evil.test", "X-Forwarded-Proto": "http",
		"Forwarded": "for=6.6.6.6", "X-Real-Ip": "6.6.6.6",
	})
	if w := hp.do(r); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	got := hp.app.requests()[0]
	if v := got.header.Values("X-Forwarded-For"); len(v) != 1 || v[0] != "54.187.174.169" {
		t.Fatalf("X-Forwarded-For = %v", v)
	}
	if v := got.header.Values("X-Forwarded-Host"); len(v) != 1 || v[0] != "hooks.test" {
		t.Fatalf("X-Forwarded-Host = %v", v)
	}
	if v := got.header.Values("X-Forwarded-Proto"); len(v) != 1 || v[0] != "https" {
		t.Fatalf("X-Forwarded-Proto = %v", v)
	}
	if got.header.Get("Forwarded") != "" || got.header.Get("X-Real-Ip") != "" {
		t.Fatalf("a sender's forwarding field reached the app: %v", got.header)
	}
}

// lb-sec F8 (ENG-284): with Expect: 100-continue passed on, the app's
// interim 100 was read as its answer, so a 401 for a bad signature reached
// the provider as success and was never retried.
func TestExpectContinueDoesNotHideTheAppsStatus(t *testing.T) {
	hp := newHarness(t)
	hp.app.answer(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	w := hp.do(hp.post([]byte(`{"a":1}`), map[string]string{"Expect": "100-continue", "Content-Type": "application/json"}))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want the app's 401", w.Code)
	}
}

// lb-sec F9 (ENG-284): the path after the token stays under the route's
// path; a dot segment, plain or encoded, or an encoded slash is a 404 and
// reaches no machine.
func TestDotSegmentsAfterTheTokenAreRefused(t *testing.T) {
	for _, rest := range []string{"/../../admin", "/%2e%2e/admin", "/%2E%2E/admin", "/a/./b", "/a%2f..%2fadmin", "/a%5c..", "/.."} {
		hp := newHarness(t)
		r := httptest.NewRequest(http.MethodPost, "https://hooks.test"+hp.url(rest), nil)
		r.RemoteAddr = "54.187.174.169:51234"
		if w := hp.do(r); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", rest, w.Code)
		}
		if n := len(hp.app.requests()); n != 0 || hp.dial.dials.Load() != 0 {
			t.Errorf("%s: the app got %d requests, %d dials", rest, n, hp.dial.dials.Load())
		}
	}
	// An ordinary sub-path still goes through.
	hp := newHarness(t)
	r := httptest.NewRequest(http.MethodGet, "https://hooks.test"+hp.url("/sub/a.b..c"), nil)
	r.RemoteAddr = "54.187.174.169:51234"
	if w := hp.do(r); w.Code != 200 {
		t.Fatalf("a sub-path with dots in a name: %d", w.Code)
	}
}

// lb-sec F10 (ENG-284): a route table that has not refreshed for longer
// than StaleAfter stops serving, so a route the user removed or rotated
// does not stay live for as long as the refresh keeps failing.
func TestAStaleTableServesNothing(t *testing.T) {
	hp := newHarness(t)
	hp.now = hp.now.Add(StaleAfter + time.Minute)
	w := hp.do(hp.post([]byte("{}"), nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", w.Code)
	}
	if hp.dial.dials.Load() != 0 {
		t.Fatal("a stale table dialled a machine")
	}
}
