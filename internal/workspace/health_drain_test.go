package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthResponseRuntimeFieldsAndBusyWork(t *testing.T) {
	srv := NewServer(Config{
		HomeDir:  t.TempDir(),
		RepoRoot: t.TempDir(),
		Mode:     "hosted",
		Version:  "2026.12.11.42",
		Demo:     false,
	})
	defer srv.Close()

	getHealth := func() HealthResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/health status = %d", rec.Code)
		}
		var h HealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatalf("decode health: %v", err)
		}
		return h
	}

	h := getHealth()
	if !h.OK || h.Mode != "hosted" || h.Version != "2026.12.11.42" || !h.SupportsDrainSignal {
		t.Fatalf("unexpected initial health: %+v", h)
	}
	if h.ActiveTurns != 0 || h.AgyACPActive || h.SSEClients != 0 || h.PTYSessions != 0 || h.BrowserSessions != 0 || h.Draining {
		t.Fatalf("expected idle zero counts, got: %+v", h)
	}
	if srv.HasBusyWork() {
		t.Fatal("expected HasBusyWork() == false when idle")
	}

	// Connected SSE subscriber must NOT count as busy work for hot-swap drain.
	_, unsub := srv.broker.Subscribe()
	defer unsub()
	h = getHealth()
	if h.SSEClients != 1 {
		t.Fatalf("sse_clients = %d, want 1", h.SSEClients)
	}
	if srv.HasBusyWork() {
		t.Fatal("idle SSE client must not block hot-swap drain")
	}
	if !srv.HasActiveWork() {
		t.Fatal("SSE client should still count as active work for idle timeout")
	}

	// Active agy ACP turn marks agy_acp_active and active_turns > 0.
	srv.runner.agyACP.beginTurn()
	h = getHealth()
	if !h.AgyACPActive || h.ActiveTurns != 1 {
		t.Fatalf("during agy ACP turn: active_turns=%d agy_acp_active=%v", h.ActiveTurns, h.AgyACPActive)
	}
	if !srv.HasBusyWork() {
		t.Fatal("expected HasBusyWork() == true during agy ACP turn")
	}
	srv.runner.agyACP.endTurn()
	h = getHealth()
	if h.AgyACPActive || h.ActiveTurns != 0 {
		t.Fatalf("after agy ACP turn: active_turns=%d agy_acp_active=%v", h.ActiveTurns, h.AgyACPActive)
	}

	// Active PTY and browser WebSockets count as busy work.
	srv.ptySessions.Add(1)
	if !srv.HasBusyWork() || getHealth().PTYSessions != 1 {
		t.Fatal("expected pty_sessions == 1 and HasBusyWork() == true")
	}
	srv.ptySessions.Add(-1)

	srv.browserSessions.Add(1)
	if !srv.HasBusyWork() || getHealth().BrowserSessions != 1 {
		t.Fatal("expected browser_sessions == 1 and HasBusyWork() == true")
	}
	srv.browserSessions.Add(-1)

	// Draining flag reflected in /api/v1/health.
	srv.SetDraining(true)
	if !getHealth().Draining {
		t.Fatal("expected draining == true in health response")
	}
}

func TestNotifyRestartingDeliversEventAndClosesSSE(t *testing.T) {
	srv := NewServer(Config{
		HomeDir:  t.TempDir(),
		RepoRoot: t.TempDir(),
		Mode:     "hosted",
		Version:  "2026.12.11.1",
		Demo:     false,
	})
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Wait until the broker registers the subscriber.
	deadline := time.Now().Add(2 * time.Second)
	for srv.broker.ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.broker.ClientCount() != 1 {
		t.Fatalf("sse clients = %d, want 1", srv.broker.ClientCount())
	}

	srv.NotifyRestarting()

	scanner := bufio.NewScanner(resp.Body)
	gotEvent := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "daemon.restarting") {
			gotEvent = true
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("SSE stream read error: %v", err)
	}
	if !gotEvent {
		t.Fatal("expected daemon.restarting SSE event before stream closed")
	}
}
