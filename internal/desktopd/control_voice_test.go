package desktopd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestControlRouteForAllowsVoiceRoutes(t *testing.T) {
	const id = "0194e000-0000-7000-8000-000000000001"
	cases := []struct {
		method, rest string
		want         bool
	}{
		{http.MethodPut, "hosts/" + id + "/voice", true},
		{http.MethodGet, "voice/status", true},
		{http.MethodPost, "voice/warm", true},
		{http.MethodPost, "voice/transcribe", true},
		{http.MethodDelete, "voice/transcribe", false},
		{http.MethodPut, "hosts/not-a-uuid/voice", false},
	}
	for _, tc := range cases {
		if _, got := controlRouteFor(tc.method, tc.rest); got != tc.want {
			t.Errorf("controlRouteFor(%s, %q) = %v, want %v", tc.method, tc.rest, got, tc.want)
		}
	}
}

func TestDesktopVoiceRelayCloudAndLocal(t *testing.T) {
	wav := make([]byte, 64)
	copy(wav[0:4], "RIFF")
	copy(wav[8:12], "WAVE")
	b64 := base64.StdEncoding.EncodeToString(wav)

	// 1. Local Desktop mode: relays /desktop/v1/control/voice/* to local workspace
	//    and converts JSON audio_base64 to raw audio/wav for repose-workspace.
	var gotLocalCT string
	var gotLocalBody []byte
	localWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/voice/status":
			_, _ = w.Write([]byte(`{"available":true,"ready":true,"backend":"hex-local-gpu","model":"parakeet_unified_en"}`))
		case "/api/v1/voice/warm":
			_, _ = w.Write([]byte(`{"ready":true,"model":"parakeet_unified_en","warm_ms":15}`))
		case "/api/v1/voice/transcribe":
			gotLocalCT = r.Header.Get("Content-Type")
			gotLocalBody, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"transcript":"local desktop dictation","duration_ms":900,"inference_ms":45,"backend":"hex-local-gpu","model":"parakeet_unified_en"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer localWS.Close()

	srv, err := NewServer(Config{
		Mode:         "local",
		WorkspaceURL: localWS.URL,
		Token:        "test-desktop-tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.backend.Close()

	// GET /desktop/v1/control/voice/status
	req := httptest.NewRequest(http.MethodGet, "/desktop/v1/control/voice/status", nil)
	req.Header.Set("Authorization", "Bearer test-desktop-tok")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"available":true`) {
		t.Fatalf("local voice/status: %d %s", rec.Code, rec.Body.String())
	}

	// POST /desktop/v1/control/voice/transcribe (JSON base64 -> raw audio/wav)
	payload, _ := json.Marshal(map[string]string{"audio_base64": b64})
	req2 := httptest.NewRequest(http.MethodPost, "/desktop/v1/control/voice/transcribe", bytes.NewReader(payload))
	req2.Header.Set("Authorization", "Bearer test-desktop-tok")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "local desktop dictation") {
		t.Fatalf("local voice/transcribe: %d %s", rec2.Code, rec2.Body.String())
	}
	if gotLocalCT != "audio/wav" || !bytes.Equal(gotLocalBody, wav) {
		t.Fatalf("local workspace got ct=%q len=%d, want audio/wav len=%d", gotLocalCT, len(gotLocalBody), len(wav))
	}
}
