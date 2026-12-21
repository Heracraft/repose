package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 29, G: 78, B: 216, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

type repeatingReader struct {
	remaining int64
	b         byte
}

func (r *repeatingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := 0; i < n; i++ {
		p[i] = r.b
	}
	r.remaining -= int64(n)
	return n, nil
}

// ---------- #1 AttachmentStore Tests ----------

func TestAttachmentStoreValidPNGAndOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "paste")
	store := NewAttachmentStore(dir)

	pngBytes := makeTestPNG(t, 16, 12)
	att, err := store.Save("kanali", "screen shot (1).png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("Save valid png failed: %v", err)
	}
	if !attachmentIDRe.MatchString(att.ID) {
		t.Fatalf("unexpected attachment ID format: %q", att.ID)
	}
	if att.MIME != "image/png" || !att.IsImage || att.Kind != "image" {
		t.Fatalf("unexpected image metadata: %+v", att)
	}
	if att.Width != 16 || att.Height != 12 {
		t.Fatalf("expected 16x12 dimensions, got %dx%d", att.Width, att.Height)
	}
	if att.Size != int64(len(pngBytes)) {
		t.Fatalf("expected size %d, got %d", len(pngBytes), att.Size)
	}
	if att.PreviewURL != "/api/v1/machines/kanali/attachments/"+att.ID {
		t.Fatalf("unexpected preview url: %q", att.PreviewURL)
	}

	// Verify directory 0700 and file 0600 permissions.
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected dir mode 0700, got %04o", perm)
	}
	fileInfo, err := os.Stat(att.Path)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected file mode 0600, got %04o", perm)
	}

	// Open and serve image with hardened inline headers.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, att.PreviewURL, nil)
	if err := store.ServeAttachment(rec, req, "kanali", att.ID); err != nil {
		t.Fatalf("ServeAttachment failed: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; img-src 'self'" {
		t.Fatalf("unexpected image CSP: %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("unexpected nosniff header: %q", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
		t.Fatalf("expected inline disposition for PNG, got %q", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("served PNG bytes mismatch")
	}

	// Verify cold-start disk fallback in a fresh store instance.
	store2 := NewAttachmentStore(dir)
	opened, err := store2.Open("kanali", att.ID)
	if err != nil {
		t.Fatalf("Open after restart failed: %v", err)
	}
	if opened.Path != att.Path || opened.MIME != "image/png" || !opened.IsImage {
		t.Fatalf("unexpected opened metadata after restart: %+v", opened)
	}
}

func TestAttachmentStoreSavePNGBytesAndNonImageHeaders(t *testing.T) {
	store := NewAttachmentStore(t.TempDir())

	pngBytes := makeTestPNG(t, 8, 8)
	att, err := store.SavePNGBytes("kanali", "browser-shot", pngBytes)
	if err != nil {
		t.Fatalf("SavePNGBytes failed: %v", err)
	}
	if !strings.HasSuffix(att.Name, ".png") || !att.IsImage {
		t.Fatalf("unexpected SavePNGBytes result: %+v", att)
	}

	if _, err := store.SavePNGBytes("kanali", "bad.png", []byte("not-a-png")); !errors.Is(err, ErrAttachmentBlocked) {
		t.Fatalf("expected ErrAttachmentBlocked for non-PNG bytes, got %v", err)
	}

	// SVG must NEVER be marked IsImage and must be served as attachment + sandbox CSP.
	svgBody := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`
	svgAtt, err := store.Save("kanali", "diagram.svg", strings.NewReader(svgBody))
	if err != nil {
		t.Fatalf("Save svg failed: %v", err)
	}
	if svgAtt.IsImage {
		t.Fatalf("SVG must not be classified as safe raster image")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, svgAtt.PreviewURL, nil)
	if err := store.ServeAttachment(rec, req, "kanali", svgAtt.ID); err != nil {
		t.Fatalf("ServeAttachment svg failed: %v", err)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Fatalf("expected attachment disposition for SVG, got %q", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "sandbox") {
		t.Fatalf("expected sandbox CSP for non-image, got %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected nosniff, got %q", got)
	}
}

func TestAttachmentStoreSafetyRejections(t *testing.T) {
	store := NewAttachmentStore(t.TempDir())

	t.Run("over 50MB rejected", func(t *testing.T) {
		r := &repeatingReader{remaining: maxAttachmentBytes + 1, b: 'A'}
		_, err := store.Save("kanali", "huge.bin", r)
		if !errors.Is(err, ErrAttachmentTooLarge) {
			t.Fatalf("expected ErrAttachmentTooLarge, got %v", err)
		}
		// Ensure no leftover temp file remains.
		entries, _ := os.ReadDir(store.BaseDir())
		if len(entries) != 0 {
			t.Fatalf("expected 0 files left after rejected upload, found %d", len(entries))
		}
	})

	t.Run("hidden files rejected", func(t *testing.T) {
		for _, name := range []string{".env", ".env.local", ".npmrc", ".gitignore"} {
			_, err := store.Save("kanali", name, strings.NewReader("KEY=val"))
			if !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("expected ErrAttachmentBlocked for %q, got %v", name, err)
			}
		}
	})

	t.Run("private key filenames and headers rejected", func(t *testing.T) {
		blockedNames := []string{
			"server.pem",
			"tls.key",
			"cert.p12",
			"bundle.pfx",
			"putty.ppk",
			"id_rsa",
			"id_ed25519",
			"id_ecdsa",
			"id_rsa.bak",
			"credentials.json",
		}
		for _, name := range blockedNames {
			_, err := store.Save("kanali", name, strings.NewReader("placeholder"))
			if !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("expected ErrAttachmentBlocked for %q, got %v", name, err)
			}
		}

		// Innocent filename carrying OpenSSH / RSA private key content must be rejected.
		keyBodies := []string{
			"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjE=\n-----END OPENSSH PRIVATE KEY-----\n",
			"-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n-----END RSA PRIVATE KEY-----\n",
			"  \n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqh\n-----END PRIVATE KEY-----\n",
		}
		for i, body := range keyBodies {
			_, err := store.Save("kanali", fmt.Sprintf("notes-%d.txt", i), strings.NewReader(body))
			if !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("expected ErrAttachmentBlocked for private key body #%d, got %v", i, err)
			}
		}
	})

	t.Run("path traversal rejected", func(t *testing.T) {
		for _, bad := range []string{"../etc/passwd", "..\\windows\\win.ini", "sub/file.txt", "a/../b.png"} {
			_, err := store.Save("kanali", bad, strings.NewReader("hello"))
			if !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("expected ErrAttachmentBlocked for traversal %q, got %v", bad, err)
			}
		}
		for _, badID := range []string{"../etc/passwd", "att-../secret", "att-1234", "att-GGGGGGGGGGGGGGGG", ""} {
			_, err := store.Open("kanali", badID)
			if !errors.Is(err, ErrAttachmentNotFound) {
				t.Fatalf("expected ErrAttachmentNotFound for Open(%q), got %v", badID, err)
			}
		}
	})
}

func TestAttachmentStoreSweepOlderThan(t *testing.T) {
	store := NewAttachmentStore(t.TempDir())

	oldAtt, err := store.Save("kanali", "old.txt", strings.NewReader("old data"))
	if err != nil {
		t.Fatalf("save old: %v", err)
	}
	newAtt, err := store.Save("kanali", "fresh.txt", strings.NewReader("fresh data"))
	if err != nil {
		t.Fatalf("save fresh: %v", err)
	}

	// Backdate oldAtt by 25 hours.
	oldTime := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(oldAtt.Path, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	removed, err := store.SweepOlderThan(24 * time.Hour)
	if err != nil {
		t.Fatalf("SweepOlderThan: %v", err)
	}
	if removed != 1 {
		t.Fatalf("expected 1 removed file, got %d", removed)
	}

	if _, err := store.Open("kanali", oldAtt.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("expected old attachment to be gone, got %v", err)
	}
	if _, err := store.Open("kanali", newAtt.ID); err != nil {
		t.Fatalf("expected fresh attachment to remain, got %v", err)
	}
}

// ---------- #7 ScreenshotCapturer Tests ----------

func TestScreenshotCapturerCDPRoundTrip(t *testing.T) {
	wantPNG := makeTestPNG(t, 24, 18)
	b64PNG := base64.StdEncoding.EncodeToString(wantPNG)

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/devtools/page/TAB-1"
		targets := []cdpPageTarget{
			{
				ID:                   "SW-1",
				Type:                 "service_worker",
				Title:                "worker",
				URL:                  "http://127.0.0.1:3000/sw.js",
				WebSocketDebuggerURL: "ws" + strings.TrimPrefix(srvURL, "http") + "/devtools/worker/SW-1",
			},
			{
				ID:                   "TAB-1",
				Type:                 "page",
				Title:                "Billing Dashboard",
				URL:                  "http://127.0.0.1:3000/billing",
				WebSocketDebuggerURL: wsURL,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(targets)
	})
	mux.HandleFunc("/devtools/page/TAB-1", func(w http.ResponseWriter, r *http.Request) {
		conn, brw, err := wsframe.Accept(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer func() { _ = conn.Close() }()

		// Read client's Page.captureScreenshot request.
		op, payload, _, err := wsframe.ReadMessage(brw.Reader, 1<<20, func(f wsframe.Frame) error {
			return nil
		})
		if err != nil || op != wsframe.OpText {
			return
		}
		var req struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(payload, &req) != nil || req.Method != "Page.captureScreenshot" {
			return
		}

		// Send a ping and an unrelated CDP event first to verify client skips them cleanly.
		_, _ = conn.Write(wsframe.Encode(wsframe.OpPing, []byte("hi"), false))
		_, _ = conn.Write(wsframe.Encode(wsframe.OpText, []byte(`{"method":"Page.frameNavigated","params":{}}`), false))

		// Send the actual screenshot response.
		respJSON := fmt.Sprintf(`{"id":%d,"result":{"data":%q}}`, req.ID, b64PNG)
		_, _ = conn.Write(wsframe.Encode(wsframe.OpText, []byte(respJSON), false))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	cap := NewScreenshotCapturer()
	gotPNG, gotTitle, gotURL, err := cap.CaptureBrowserScreenshot(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("CaptureBrowserScreenshot failed: %v", err)
	}
	if !bytes.Equal(gotPNG, wantPNG) {
		t.Fatalf("captured PNG bytes mismatch (got %d bytes, want %d bytes)", len(gotPNG), len(wantPNG))
	}
	if gotTitle != "Billing Dashboard" {
		t.Fatalf("unexpected title: %q", gotTitle)
	}
	if gotURL != "http://127.0.0.1:3000/billing" {
		t.Fatalf("unexpected page URL: %q", gotURL)
	}
}

func TestScreenshotCapturerGuards(t *testing.T) {
	cap := NewScreenshotCapturer()

	// Non-loopback CDP URL must be rejected.
	if _, _, _, err := cap.CaptureBrowserScreenshot(context.Background(), "http://169.254.169.254:9224"); err == nil {
		t.Fatalf("expected non-loopback CDP URL to be rejected")
	}

	// Reserved and privileged preview ports must be refused.
	for _, port := range []int{80, 443, 1023, 5900, 9224, 9227, 4173, 4174, 70000} {
		if _, _, _, err := cap.CapturePreviewScreenshot(context.Background(), port); !errors.Is(err, ErrCapturePortRefused) {
			t.Fatalf("expected ErrCapturePortRefused for port %d, got %v", port, err)
		}
	}

	// Missing Chromium binary returns ErrChromiumUnavailable cleanly.
	cap.chromiumPath = filepath.Join(t.TempDir(), "does-not-exist-chromium")
	if _, _, _, err := cap.CapturePreviewScreenshot(context.Background(), 3456); !errors.Is(err, ErrChromiumUnavailable) {
		t.Fatalf("expected ErrChromiumUnavailable, got %v", err)
	}
}

func TestScreenshotCapturerPreviewSubprocess(t *testing.T) {
	// Serve a local HTML page on an ephemeral loopback port.
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><head><title>Preview App</title></head><body>ok</body></html>`)
	}))
	defer appSrv.Close()

	var port int
	if _, err := fmt.Sscanf(appSrv.URL, "http://127.0.0.1:%d", &port); err != nil || port < 1024 {
		t.Fatalf("unexpected test server url %q: %v", appSrv.URL, err)
	}

	wantPNG := makeTestPNG(t, 32, 20)
	pngSrc := filepath.Join(t.TempDir(), "fixture.png")
	if err := os.WriteFile(pngSrc, wantPNG, 0o600); err != nil {
		t.Fatalf("write fixture png: %v", err)
	}

	fakeChrome := filepath.Join(t.TempDir(), "fake-chromium.sh")
	script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    --screenshot=*)
      out="${arg#--screenshot=}"
      cp %q "$out"
      exit 0
      ;;
  esac
done
exit 1
`, pngSrc)
	if err := os.WriteFile(fakeChrome, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake chromium: %v", err)
	}

	cap := NewScreenshotCapturer()
	cap.chromiumPath = fakeChrome

	gotPNG, gotTitle, gotURL, err := cap.CapturePreviewScreenshot(context.Background(), port)
	if err != nil {
		t.Fatalf("CapturePreviewScreenshot failed: %v", err)
	}
	if !bytes.Equal(gotPNG, wantPNG) {
		t.Fatalf("captured preview PNG mismatch")
	}
	if gotTitle != "Preview App" {
		t.Fatalf("expected title 'Preview App', got %q", gotTitle)
	}
	if gotURL != fmt.Sprintf("http://127.0.0.1:%d/", port) {
		t.Fatalf("unexpected page URL: %q", gotURL)
	}
}

// ---------- #10 WorkspaceNotifier Tests ----------

func TestWorkspaceNotifierPrivacyPresenceAndRateLimit(t *testing.T) {
	prefsFile := filepath.Join(t.TempDir(), "workspace-prefs.json")
	notifier := NewWorkspaceNotifier(prefsFile)

	now := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	notifier.nowFn = func() time.Time { return now }

	var mu sync.Mutex
	presenceState := "attached"
	presenceCalls := 0
	var sentCalls [][]string

	notifier.presenceFn = func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		presenceCalls++
		return presenceState, nil
	}
	notifier.notifyFn = func(ctx context.Context, args []string) error {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]string, len(args))
		copy(cp, args)
		sentCalls = append(sentCalls, cp)
		return nil
	}

	// 1. Default preference is false: nothing fires even when away.
	presenceState = "away"
	if sent, err := notifier.NotifyApprovalNeeded(context.Background(), "kanali", "thr-1", "secret-prompt-text"); err != nil || sent {
		t.Fatalf("expected suppressed when notify_when_away=false, got sent=%v err=%v", sent, err)
	}

	// 2. Enable preference and verify persistence on reload.
	if prefs, err := notifier.SetNotifyWhenAway("kanali", true); err != nil || !prefs.NotifyWhenAway {
		t.Fatalf("SetNotifyWhenAway failed: %+v %v", prefs, err)
	}
	reloaded := NewWorkspaceNotifier(prefsFile)
	if !reloaded.NotifyWhenAway("kanali") {
		t.Fatalf("expected preference to persist across reload")
	}

	// 3. While attached: suppressed.
	presenceState = "attached"
	if sent, err := notifier.NotifyApprovalNeeded(context.Background(), "kanali", "thr-1", "bash: rm -rf /secret"); err != nil || sent {
		t.Fatalf("expected suppressed while attached, got sent=%v err=%v", sent, err)
	}
	// Presence cache should hold "attached" for 30s without re-calling presenceFn.
	now = now.Add(10 * time.Second)
	if sent, err := notifier.NotifyApprovalNeeded(context.Background(), "kanali", "thr-1", "tool_exec"); err != nil || sent {
		t.Fatalf("expected cached attached suppression, got sent=%v err=%v", sent, err)
	}
	if presenceCalls != 1 {
		t.Fatalf("expected 1 cached presence call within 30s, got %d", presenceCalls)
	}

	// 4. Advance past 30s cache TTL, switch to away.
	now = now.Add(25 * time.Second)
	presenceState = "away"

	// Turn done < 15s must not fire.
	if sent, err := notifier.NotifyTurnDone(context.Background(), "kanali", "thr-1", 14*time.Second); err != nil || sent {
		t.Fatalf("expected <15s turn suppressed, got sent=%v err=%v", sent, err)
	}

	// Approval needed fires with ZERO tenant content!
	secretKind := "tool_exec: curl -H 'Authorization: Bearer sk-live-SUPERSECRET'"
	if sent, err := notifier.NotifyApprovalNeeded(context.Background(), "kanali", "thr-secret-thread", secretKind); err != nil || !sent {
		t.Fatalf("expected approval notification to fire when away, got sent=%v err=%v", sent, err)
	}
	if len(sentCalls) != 1 {
		t.Fatalf("expected 1 notification call, got %d", len(sentCalls))
	}
	joined := strings.Join(sentCalls[0], " ")
	if joined != "Repose Workspace: kanali needs approval" {
		t.Fatalf("unexpected approval notification args: %q", joined)
	}
	for _, forbidden := range []string{"sk-live", "SUPERSECRET", "curl", "Authorization", "thr-secret-thread"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("privacy violation: notification leaked %q in %q", forbidden, joined)
		}
	}

	// 5. Same thread within 60s rate limit is suppressed.
	now = now.Add(20 * time.Second)
	if sent, err := notifier.NotifyTurnDone(context.Background(), "kanali", "thr-secret-thread", 45*time.Second); err != nil || sent {
		t.Fatalf("expected 60s per-thread rate limit to suppress, got sent=%v err=%v", sent, err)
	}

	// Different thread is NOT rate-limited.
	if sent, err := notifier.NotifyTurnDone(context.Background(), "kanali", "thr-other", 20*time.Second); err != nil || !sent {
		t.Fatalf("expected different thread to fire, got sent=%v err=%v", sent, err)
	}
	if len(sentCalls) != 2 {
		t.Fatalf("expected 2 total notifications, got %d", len(sentCalls))
	}
	if len(sentCalls[1]) != 2 || sentCalls[1][0] != "--done" || sentCalls[1][1] != "Repose Workspace: kanali finished a run" {
		t.Fatalf("unexpected turn-done args: %#v", sentCalls[1])
	}

	// After 60s window expires, original thread can notify again.
	now = now.Add(45 * time.Second)
	if sent, err := notifier.NotifyTurnDone(context.Background(), "kanali", "thr-secret-thread", 30*time.Second); err != nil || !sent {
		t.Fatalf("expected notification after 60s window, got sent=%v err=%v", sent, err)
	}
	if len(sentCalls) != 3 {
		t.Fatalf("expected 3 total notifications, got %d", len(sentCalls))
	}
}

// ---------- #10 GovernanceManager Trigger CRUD & Preferences Tests ----------

func TestGovernanceTriggerCRUDAndPreferences(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	sub, unsub := broker.Subscribe()
	defer unsub()

	gm := NewGovernanceManager("kanali", true, broker)

	drainEvent := func(t *testing.T) WorkspaceEvent {
		t.Helper()
		select {
		case ev := <-sub:
			return ev
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for governance.updated SSE event")
			return WorkspaceEvent{}
		}
	}

	// Validation errors.
	if _, err := gm.CreateTrigger("kanali", "", "hourly", "claude", "check builds"); err == nil {
		t.Fatal("expected error for empty trigger name")
	}
	if _, err := gm.CreateTrigger("kanali", "bad", "hourly; rm -rf /", "claude", "check builds"); err == nil {
		t.Fatal("expected error for shell metacharacters in spec")
	}
	if _, err := gm.CreateTrigger("kanali", "bad-agent", "every 15m", "unknown-bot", "check builds"); err == nil {
		t.Fatal("expected error for unknown agent")
	}
	if _, err := gm.CreateTrigger("kanali", "no-prompt", "0 9 * * 1-5", "claude", "   "); err == nil {
		t.Fatal("expected error for empty prompt")
	}

	// Create schedule trigger.
	trg, err := gm.CreateTrigger("kanali", "Morning triage", "daily 08:00 UTC", "claude", "Check failed builds and summarize root causes")
	if err != nil {
		t.Fatalf("CreateTrigger failed: %v", err)
	}
	if !strings.HasPrefix(trg.ID, "trg-") || trg.Kind != "schedule" || !trg.Enabled || trg.Agent != AgentClaude {
		t.Fatalf("unexpected created trigger: %+v", trg)
	}
	if gotPrompt := gm.TriggerPrompt("kanali", trg.ID); gotPrompt != "Check failed builds and summarize root causes" {
		t.Fatalf("unexpected stored prompt: %q", gotPrompt)
	}
	if ev := drainEvent(t); ev.Type != "governance.updated" || ev.Machine != "kanali" {
		t.Fatalf("unexpected SSE event on CreateTrigger: %+v", ev)
	}

	// Update trigger: pause (enabled=false), rename, change cron spec.
	disabled := false
	newName := "Weekday triage"
	newSpec := "0 9 * * 1-5"
	updated, err := gm.UpdateTrigger("kanali", trg.ID, &disabled, &newName, &newSpec)
	if err != nil {
		t.Fatalf("UpdateTrigger failed: %v", err)
	}
	if updated.Enabled || updated.Name != newName || updated.Spec != newSpec {
		t.Fatalf("unexpected updated trigger: %+v", updated)
	}
	if ev := drainEvent(t); ev.Type != "governance.updated" {
		t.Fatalf("unexpected SSE event on UpdateTrigger: %+v", ev)
	}

	// Verify persisted state via FindTrigger.
	found, ok := gm.FindTrigger("kanali", trg.ID)
	if !ok || found.Enabled || found.Name != newName || found.Spec != newSpec {
		t.Fatalf("FindTrigger returned stale state: ok=%v trg=%+v", ok, found)
	}

	// Delete trigger.
	if err := gm.DeleteTrigger("kanali", trg.ID); err != nil {
		t.Fatalf("DeleteTrigger failed: %v", err)
	}
	if ev := drainEvent(t); ev.Type != "governance.updated" {
		t.Fatalf("unexpected SSE event on DeleteTrigger: %+v", ev)
	}
	if _, ok := gm.FindTrigger("kanali", trg.ID); ok {
		t.Fatal("expected deleted trigger to be absent")
	}
	if got := gm.TriggerPrompt("kanali", trg.ID); got != "" {
		t.Fatalf("expected deleted trigger prompt to be cleared, got %q", got)
	}
	if err := gm.DeleteTrigger("kanali", trg.ID); err == nil {
		t.Fatal("expected error when deleting already-deleted trigger")
	}

	// Preferences round-trip.
	if p := gm.GetPreferences("kanali"); p.NotifyWhenAway {
		t.Fatal("expected NotifyWhenAway default false")
	}
	if p, err := gm.SetPreferences("kanali", MachinePreferences{NotifyWhenAway: true}); err != nil || !p.NotifyWhenAway {
		t.Fatalf("SetPreferences failed: %+v %v", p, err)
	}
	if ev := drainEvent(t); ev.Type != "governance.updated" {
		t.Fatalf("unexpected SSE event on SetPreferences: %+v", ev)
	}
	if p := gm.GetPreferences("kanali"); !p.NotifyWhenAway {
		t.Fatal("expected NotifyWhenAway=true after update")
	}
}

func TestUpdateThreadSubscribed(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	runner.mu.Lock()
	runner.managed[threadKey(local, "thr-sub")] = &ThreadDetail{ThreadSummary: ThreadSummary{ID: "thr-sub", Machine: local, Status: "idle"}}
	runner.mu.Unlock()

	on := true
	sum, err := runner.UpdateThread(context.Background(), local, "thr-sub", UpdateThreadRequest{Subscribed: &on})
	if err != nil || !sum.Subscribed {
		t.Fatalf("subscribe: sum=%+v err=%v", sum, err)
	}
	pin := true
	if sum, err = runner.UpdateThread(context.Background(), local, "thr-sub", UpdateThreadRequest{Pinned: &pin}); err != nil || !sum.Subscribed {
		t.Fatalf("a patch without subscribed must keep it: sum=%+v err=%v", sum, err)
	}
	off := false
	if sum, err = runner.UpdateThread(context.Background(), local, "thr-sub", UpdateThreadRequest{Subscribed: &off}); err != nil || sum.Subscribed {
		t.Fatalf("unsubscribe: sum=%+v err=%v", sum, err)
	}
}

func TestUpdateThreadRailPlace(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	runner.mu.Lock()
	runner.managed[threadKey(local, "thr-rail")] = &ThreadDetail{ThreadSummary: ThreadSummary{ID: "thr-rail", Machine: local, Status: "idle", CreatedAt: "2026-12-14T01:00:00Z"}}
	runner.mu.Unlock()
	ctx := context.Background()

	pos := 1797000000000.5
	sum, err := runner.UpdateThread(ctx, local, "thr-rail", UpdateThreadRequest{RailPosition: &pos})
	if err != nil || sum.RailPosition != pos {
		t.Fatalf("set position: sum=%+v err=%v", sum, err)
	}
	bad := -1.0
	if _, err := runner.UpdateThread(ctx, local, "thr-rail", UpdateThreadRequest{RailPosition: &bad}); !errors.Is(err, errInvalidPosition) {
		t.Fatalf("negative position: err=%v", err)
	}

	settle := true
	if sum, err = runner.UpdateThread(ctx, local, "thr-rail", UpdateThreadRequest{Settled: &settle}); err != nil || sum.UnsettledAt != "" {
		t.Fatalf("settle: sum=%+v err=%v", sum, err)
	}
	reopen := false
	sum, err = runner.UpdateThread(ctx, local, "thr-rail", UpdateThreadRequest{Settled: &reopen})
	if err != nil || sum.UnsettledAt == "" || sum.RailPosition != 0 || sum.CreatedAt != "2026-12-14T01:00:00Z" {
		t.Fatalf("reopen must stamp unsettled_at, drop the position and keep created_at: sum=%+v err=%v", sum, err)
	}
	stamp := sum.UnsettledAt
	if sum, err = runner.UpdateThread(ctx, local, "thr-rail", UpdateThreadRequest{Settled: &reopen}); err != nil || sum.UnsettledAt != stamp {
		t.Fatalf("unsettling an open thread must not move it: sum=%+v err=%v", sum, err)
	}
}

func TestNormalizeThreadDetailBackfillsCreatedAt(t *testing.T) {
	td := normalizeThreadDetail(ThreadDetail{
		ThreadSummary: ThreadSummary{UpdatedAt: "2026-12-14T07:00:00Z"},
		Turns:         []Turn{{CreatedAt: "2026-12-14T01:00:00Z"}},
	})
	if td.CreatedAt != "2026-12-14T01:00:00Z" {
		t.Fatalf("created_at = %q, want first prompt time", td.CreatedAt)
	}
	empty := normalizeThreadDetail(ThreadDetail{ThreadSummary: ThreadSummary{UpdatedAt: "2026-12-14T07:00:00Z"}})
	if empty.CreatedAt != "2026-12-14T07:00:00Z" {
		t.Fatalf("created_at = %q, want updated_at fallback", empty.CreatedAt)
	}
}
