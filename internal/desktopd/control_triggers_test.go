package desktopd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestControlRelayTriggersAndWebhooks verifies that Repose Desktop's closed
// /desktop/v1/control/ relay allowlists control-plane trigger and webhook
// routes (including 64 KiB prompts) while still blocking unlisted routes
// (DECISIONS I-2771).
func TestControlRelayTriggersAndWebhooks(t *testing.T) {
	const pid = "11111111-2222-3333-4444-555555555555"

	var saw []string
	var lastBody []byte
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := r.URL.Path
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		saw = append(saw, r.Method+" "+path)
		if r.Body != nil {
			lastBody, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/"+pid+"/triggers":
			_, _ = w.Write([]byte(`[{"trigger_id":"t1","name":"nightly","kind":"schedule","headless":true}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/"+pid+"/triggers":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"trigger_id":"t1","name":"nightly","kind":"schedule","headless":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/"+pid+"/trigger-runs":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/"+pid+"/triggers/nightly/fire":
			_, _ = w.Write([]byte(`{"run_id":"r1","trigger":"nightly","state":"queued"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/projects/"+pid+"/triggers/nightly":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/"+pid+"/webhooks":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/"+pid+"/webhooks/gh/rotate":
			_, _ = w.Write([]byte(`{"name":"gh","url":"https://hook.example/new"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	// Verify route matcher directly for every allowed and disallowed path.
	allowed := []struct {
		method string
		rest   string
	}{
		{http.MethodGet, "projects/" + pid + "/triggers"},
		{http.MethodGet, "projects/" + pid + "/triggers/nightly"},
		{http.MethodPost, "projects/" + pid + "/triggers"},
		{http.MethodDelete, "projects/" + pid + "/triggers/nightly"},
		{http.MethodPost, "projects/" + pid + "/triggers/nightly/fire"},
		{http.MethodGet, "projects/" + pid + "/trigger-runs"},
		{http.MethodGet, "projects/" + pid + "/webhooks"},
		{http.MethodPost, "projects/" + pid + "/webhooks"},
		{http.MethodDelete, "projects/" + pid + "/webhooks/gh"},
		{http.MethodPost, "projects/" + pid + "/webhooks/gh/rotate"},
	}
	for _, tc := range allowed {
		rt, ok := controlRouteFor(tc.method, tc.rest)
		if !ok {
			t.Fatalf("expected controlRouteFor(%s, %s) to be allowed", tc.method, tc.rest)
		}
		if tc.method == http.MethodPost && strings.HasSuffix(tc.rest, "/triggers") && rt.maxBody < 64<<10 {
			t.Fatalf("POST triggers maxBody=%d too small for 64 KiB prompts", rt.maxBody)
		}
	}

	disallowed := []struct {
		method string
		rest   string
	}{
		{http.MethodGet, "projects/" + pid + "/secrets"},
		{http.MethodDelete, "projects/" + pid + "/triggers/BAD_NAME"},
		{http.MethodPost, "projects/" + pid + "/triggers/../secrets"},
		{http.MethodPut, "projects/" + pid + "/triggers"},
		{http.MethodGet, "tokens"},
	}
	for _, tc := range disallowed {
		if _, ok := controlRouteFor(tc.method, tc.rest); ok {
			t.Fatalf("expected controlRouteFor(%s, %s) to be refused", tc.method, tc.rest)
		}
	}

	// Verify 64 KiB prompt JSON marshaling stays under controlRelayTriggerMaxBody.
	bigPrompt := strings.Repeat("a", 64<<10)
	payload, _ := json.Marshal(map[string]any{
		"name": "nightly", "kind": "schedule", "spec": "daily 03:00", "prompt": bigPrompt,
	})
	if int64(len(payload)) > controlRelayTriggerMaxBody {
		t.Fatalf("64 KiB prompt JSON (%d bytes) exceeds controlRelayTriggerMaxBody (%d)", len(payload), controlRelayTriggerMaxBody)
	}
	_ = bytes.NewReader(payload)
	_ = saw
	_ = lastBody
}
