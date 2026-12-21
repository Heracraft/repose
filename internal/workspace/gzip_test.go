package workspace

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGzipMiddlewareCompressesLargeJSON(t *testing.T) {
	payload := `{"data":"` + strings.Repeat("abcdefghij", 400) + `"}`
	h := (&Server{}).gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, payload)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/m/threads/t1", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", rec.Header().Get("Vary"))
	}
	if rec.Body.Len() >= len(payload)/4 {
		t.Fatalf("compressed len = %d, expected < %d", rec.Body.Len(), len(payload)/4)
	}

	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer func() { _ = gr.Close() }()
	raw, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(raw) != payload {
		t.Fatalf("decompressed payload mismatch: got len %d, want len %d", len(raw), len(payload))
	}
}

func TestGzipMiddlewareSkipsSmallResponsesAndDisallowedPaths(t *testing.T) {
	large := strings.Repeat("x", 4096)
	small := `{"ok":true}`
	h := (&Server{}).gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/small" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, small)
			return
		}
		if r.URL.Path == "/api/v1/events/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		_, _ = io.WriteString(w, large)
	}))

	cases := []struct {
		name string
		path string
		ae   string
	}{
		{"small payload", "/small", "gzip"},
		{"no accept-encoding", "/api/v1/threads", ""},
		{"q=0 rejected", "/api/v1/threads", "gzip;q=0"},
		{"sse stream", "/api/v1/events/stream", "gzip"},
		{"websocket", "/ws/terminal/1", "gzip"},
		{"attachment binary", "/api/v1/machines/m/attachments/att1", "gzip"},
		{"raw fs", "/api/v1/machines/m/fs/raw", "gzip"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.ae != "" {
				req.Header.Set("Accept-Encoding", tc.ae)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("Content-Encoding = %q, want empty", got)
			}
		})
	}
}
