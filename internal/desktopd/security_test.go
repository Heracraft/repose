package desktopd

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCORSRejectsArbitraryLoopbackPreviewOrigins(t *testing.T) {
	t.Parallel()

	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	h := authMiddleware(tok, nil, okHandler)

	// Trusted custom Electron renderer origin is allowed on GET and OPTIONS.
	for _, method := range []string{http.MethodGet, http.MethodOptions} {
		req := httptest.NewRequest(method, "/desktop/v1/health", nil)
		req.Header.Set("Origin", TrustedDesktopOrigin)
		if method == http.MethodGet {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		wantStatus := http.StatusOK
		if method == http.MethodOptions {
			wantStatus = http.StatusNoContent
		}
		if rec.Code != wantStatus {
			t.Fatalf("%s trusted origin status = %d, want %d", method, rec.Code, wantStatus)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != TrustedDesktopOrigin {
			t.Fatalf("%s ACAO = %q, want %q", method, got, TrustedDesktopOrigin)
		}
	}

	// Arbitrary loopback preview origins, opaque null, wrong custom host, and remote origins MUST be 403.
	disallowed := []string{
		"http://localhost:3000",
		"http://localhost:5173",
		"http://127.0.0.1:3000",
		"http://127.0.0.1:8080",
		"http://[::1]:3000",
		"https://localhost:3000",
		"null",
		"repose-app://evil",
		"https://evil.example.com",
	}
	for _, origin := range disallowed {
		for _, method := range []string{http.MethodGet, http.MethodOptions} {
			req := httptest.NewRequest(method, "/desktop/v1/fleet", nil)
			req.Header.Set("Origin", origin)
			req.Header.Set("Authorization", "Bearer "+tok)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s origin %q status = %d, want 403", method, origin, rec.Code)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("%s origin %q leaked ACAO = %q", method, origin, got)
			}
		}

		// WebSocket upgrade from a preview iframe origin must also be rejected before upgrade.
		wsReq := httptest.NewRequest(http.MethodGet, "/desktop/v1/machines/kanali/workspace/ws/v1/pty", nil)
		wsReq.Header.Set("Origin", origin)
		wsReq.Header.Set("Upgrade", "websocket")
		wsReq.Header.Set("Connection", "Upgrade")
		wsReq.Header.Set("Authorization", "Bearer "+tok)
		wsRec := httptest.NewRecorder()
		h.ServeHTTP(wsRec, wsReq)
		if wsRec.Code != http.StatusForbidden {
			t.Fatalf("WS origin %q status = %d, want 403", origin, wsRec.Code)
		}
	}
}

func TestCORSAllowsExplicitDevRendererOriginOnly(t *testing.T) {
	t.Parallel()

	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// Configure one explicit loopback dev origin plus a non-loopback origin (which must be ignored).
	h := authMiddleware(tok, []string{"http://127.0.0.1:5173/workspace", "https://evil.example.com"}, okHandler)

	// Explicitly configured dev origin -> 200 with exact ACAO.
	req := httptest.NewRequest(http.MethodGet, "/desktop/v1/health", nil)
	req.Header.Set("Origin", "http://127.0.0.1:5173")
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit dev origin status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://127.0.0.1:5173" {
		t.Fatalf("explicit dev origin ACAO = %q, want http://127.0.0.1:5173", got)
	}

	// repose-app://desktop remains allowed alongside dev origin.
	req = httptest.NewRequest(http.MethodGet, "/desktop/v1/health", nil)
	req.Header.Set("Origin", TrustedDesktopOrigin)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("trusted desktop origin status = %d, want 200", rec.Code)
	}

	// Other loopback preview ports and non-loopback origins remain rejected.
	for _, blocked := range []string{"http://localhost:3000", "http://127.0.0.1:3000", "http://localhost:5173", "https://evil.example.com"} {
		req := httptest.NewRequest(http.MethodGet, "/desktop/v1/health", nil)
		req.Header.Set("Origin", blocked)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("blocked origin %q status = %d, want 403", blocked, rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("blocked origin %q leaked ACAO = %q", blocked, got)
		}
	}
}
