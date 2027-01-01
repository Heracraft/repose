package httpapi

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsWorkspaceInteractiveRequest(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   bool
	}{
		// Passive polling and metadata GETs must NOT advance workspace_active_at.
		{http.MethodGet, "health", false},
		{http.MethodGet, "fleet", false},
		{http.MethodGet, "threads", false},
		{http.MethodGet, "machines/kanali/threads/digests", false},
		{http.MethodGet, "machines/kanali/ports", false},
		{http.MethodGet, "machines/kanali/terminals", false},
		{http.MethodGet, "machines/kanali/agents", false},
		{http.MethodGet, "machines/kanali/usage", false},
		{http.MethodGet, "machines/kanali/browser/status", false},
		{http.MethodGet, "machines/kanali/voice/status", false},
		{http.MethodGet, "machines/kanali/governance", false},
		{http.MethodGet, "machines/kanali/mcps", false},
		{http.MethodGet, "machines/kanali/preferences", false},
		{http.MethodPost, "health", false},

		// Explicit interactive reads and mutations DO advance workspace_active_at.
		{http.MethodPost, "threads", true},
		{http.MethodPost, "machines/kanali/threads/thr-1/messages", true},
		{http.MethodPatch, "machines/kanali/threads/thr-1", true},
		{http.MethodDelete, "machines/kanali/threads/thr-1", true},
		{http.MethodGet, "machines/kanali/threads/thr-1", true},
		{http.MethodGet, "machines/kanali/threads/thr-1/turns", true},
		{http.MethodGet, "machines/kanali/threads/thr-1/checkpoints/2/diff", true},
		{http.MethodGet, "machines/kanali/threads/search", true},
		{http.MethodGet, "machines/kanali/fs", true},
		{http.MethodGet, "machines/kanali/fs/raw", true},
		{http.MethodGet, "machines/kanali/files", true},
		{http.MethodGet, "machines/kanali/git", true},
		{http.MethodGet, "machines/kanali/git/diff", true},
		{http.MethodGet, "machines/kanali/git/branches", true},
		{http.MethodGet, "machines/kanali/attachments/att-1", true},
	}
	for _, tc := range cases {
		if got := isWorkspaceInteractiveRequest(tc.method, tc.path); got != tc.want {
			t.Errorf("isWorkspaceInteractiveRequest(%q, %q) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestSSEActivityReaderIgnoresKeepaliveAndDetectsRealEvents(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	now := t0
	var lastEvent atomic.Int64

	// 1. Keepalive comments only (including split across tiny chunk reads) must NOT stamp lastEvent.
	keepalives := ": keepalive\n\n: keepalive\r\n\r\n: another comment\n"
	r := newSSEActivityReader(io.NopCloser(strings.NewReader(keepalives)), func() time.Time { return now }, &lastEvent)
	buf := make([]byte, 3)
	for {
		_, err := r.Read(buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read keepalives: %v", err)
		}
	}
	if got := lastEvent.Load(); got != 0 {
		t.Fatalf("keepalive-only SSE stamped lastEvent = %d, want 0", got)
	}

	// 2. A real SSE event after keepalives MUST stamp lastEvent.
	now = t0.Add(3 * time.Minute)
	stream := ": keepalive\n\nevent: thread.delta\ndata: {\"ok\":true}\n\n"
	r2 := newSSEActivityReader(io.NopCloser(strings.NewReader(stream)), func() time.Time { return now }, &lastEvent)
	if _, err := io.ReadAll(r2); err != nil {
		t.Fatalf("read event stream: %v", err)
	}
	if got := lastEvent.Load(); got != now.UnixNano() {
		t.Fatalf("real SSE event lastEvent = %d, want %d", got, now.UnixNano())
	}
}
