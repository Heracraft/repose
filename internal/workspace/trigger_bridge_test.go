package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/guestd/trigger"
	"github.com/heracraft/repose/internal/triggerrun"
)

func testUnixHTTPClient(sock string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
}

// TestHostedModeRejectsLegacyLocalTriggerMutations verifies that hosted
// repose-workspace never stores or ticks in-VM triggers and refuses legacy
// mutation endpoints with 410 Gone (DECISIONS I-2771).
func TestHostedModeRejectsLegacyLocalTriggerMutations(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(Config{
		Mode:          "hosted",
		Demo:          false,
		HomeDir:       tmp,
		RepoRoot:      tmp,
		ThreadsDir:    filepath.Join(tmp, "threads"),
		PrefsPath:     filepath.Join(tmp, "prefs.json"),
		ScriptsPath:   filepath.Join(tmp, "scripts.json"),
		AttachmentDir: filepath.Join(tmp, "attachments"),
	})
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/v1/machines/" + local + "/triggers", CreateTriggerRequest{Name: "t", Kind: "schedule", Spec: "daily 03:00", Agent: AgentClaude, Prompt: "hi"}},
		{http.MethodPatch, "/api/v1/machines/" + local + "/triggers/trg-1", UpdateTriggerRequest{}},
		{http.MethodDelete, "/api/v1/machines/" + local + "/triggers/trg-1", nil},
	} {
		resp := doJSONRequest(t, tc.method, ts.URL+tc.path, tc.body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusGone {
			t.Fatalf("%s %s: status=%d, want 410 Gone", tc.method, tc.path, resp.StatusCode)
		}
	}

	// Ensure no workspace-triggers.json file was created anywhere under tmp.
	if _, err := os.Stat(filepath.Join(tmp, ".repose", "workspace-triggers.json")); !os.IsNotExist(err) {
		t.Fatalf("unexpected workspace-triggers.json created in hosted mode: %v", err)
	}
}

// TestControlPlaneTriggerBridgeIdempotentConcurrentStress exercises
// POST /internal/relay/trigger over the real Unix callback socket under
// concurrent duplicate run_id bursts and verifies idempotency, TriggerOrigin,
// env var injection, and completion callback delivery to guestd hooks.sock.
func TestControlPlaneTriggerBridgeIdempotentConcurrentStress(t *testing.T) {
	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")

	// Stand up a fake guestd hooks.sock receiving /relay/workspace/sync, /turn, and /trigger-done.
	var doneMu sync.Mutex
	var doneEvents []ControlPlaneTriggerDoneRequest
	doneCh := make(chan ControlPlaneTriggerDoneRequest, 8)

	hooksMux := http.NewServeMux()
	hooksMux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksMux.HandleFunc("POST /relay/workspace/turn", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksMux.HandleFunc("POST /relay/workspace/trigger-done", func(w http.ResponseWriter, r *http.Request) {
		var ev ControlPlaneTriggerDoneRequest
		if err := json.NewDecoder(r.Body).Decode(&ev); err == nil {
			doneMu.Lock()
			doneEvents = append(doneEvents, ev)
			doneMu.Unlock()
			select {
			case doneCh <- ev:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksLn, err := ListenUnixSocket(hooksSock)
	if err != nil {
		t.Fatalf("listen hooks: %v", err)
	}
	hooksSrv := &http.Server{Handler: hooksMux}
	go func() { _ = hooksSrv.Serve(hooksLn) }()
	defer func() {
		_ = hooksSrv.Close()
		_ = os.Remove(hooksSock)
	}()

	srv := NewServer(Config{
		Mode:              "local",
		Demo:              false,
		HomeDir:           tmp,
		RepoRoot:          tmp,
		ThreadsDir:        filepath.Join(tmp, "threads"),
		PrefsPath:         filepath.Join(tmp, "prefs.json"),
		ScriptsPath:       filepath.Join(tmp, "scripts.json"),
		AttachmentDir:     filepath.Join(tmp, "attachments"),
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 2 * time.Millisecond
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	defer srv.Close()
	srv.relayBridge.Start(runCtx)

	// Wait briefly for relayBridge to bind its Unix socket.
	deadline := time.Now().Add(3 * time.Second)
	for srv.relayBridge.SocketPath() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.relayBridge.SocketPath() == "" {
		t.Fatal("relayBridge did not bind socket")
	}

	client := testUnixHTTPClient(bridgeSock, 5*time.Second)

	reqBody := ControlPlaneTriggerRequest{
		RunID:          "run-idem-42",
		TriggerName:    "sentry-triage",
		Kind:           "route",
		Source:         "route",
		Agent:          "claude",
		Workdir:        tmp,
		Prompt:         "Inspect the Sentry alert and fix it.",
		PayloadPreview: `{"issue":"NPE in checkout"}`,
		Env: []string{
			"REPOSE_TRIGGER=sentry-triage",
			"REPOSE_RUN=run-idem-42",
			"REPOSE_SOURCE=route",
			"REPOSE_PAYLOAD=/tmp/payload.json",
		},
		TimeoutS: 3600,
	}
	rawReq, _ := json.Marshal(reqBody)

	// Fire 20 concurrent identical run_id requests -> must converge on ONE thread_id!
	const burst = 20
	results := make([]string, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := client.Post("http://workspace/internal/relay/trigger", "application/json", bytes.NewReader(rawReq))
			if err != nil {
				t.Errorf("post %d: %v", idx, err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("post %d: status=%d", idx, resp.StatusCode)
				return
			}
			var out ControlPlaneTriggerResponse
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				t.Errorf("decode %d: %v", idx, err)
				return
			}
			results[idx] = out.ThreadID
		}(i)
	}
	wg.Wait()

	firstTID := results[0]
	if firstTID == "" {
		t.Fatal("expected non-empty thread_id")
	}
	for i, tid := range results {
		if tid != firstTID {
			t.Fatalf("idempotency broken at %d: got %q, want %q", i, tid, firstTID)
		}
	}

	// Verify TriggerOrigin and extra env vars on the spawned thread.
	local := srv.fleet.LocalSlug()
	td, err := srv.runner.GetThread(context.Background(), local, firstTID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if td.TriggerOrigin == nil || td.TriggerOrigin.TriggerName != "sentry-triage" || td.TriggerOrigin.Kind != "webhook" {
		t.Fatalf("unexpected TriggerOrigin: %+v", td.TriggerOrigin)
	}
	if td.AccessMode != AccessFull {
		t.Fatalf("expected AccessFull on trigger thread, got %q", td.AccessMode)
	}
	srv.runner.mu.Lock()
	extraEnv := srv.runner.threadExtraEnvLocked(&td, firstTID)
	srv.runner.mu.Unlock()
	joined := strings.Join(extraEnv, "\n")
	for _, want := range []string{"REPOSE_TRIGGER=sentry-triage", "REPOSE_RUN=run-idem-42", "REPOSE_WINDOW=ws:" + firstTID} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in threadExtraEnv: %v", want, extraEnv)
		}
	}

	// Wait for Turn 0 completion callback to arrive at guestd hooks.sock!
	select {
	case ev := <-doneCh:
		if ev.RunID != "run-idem-42" || ev.ThreadID != firstTID || ev.State != "done" {
			t.Fatalf("unexpected trigger-done event: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for /relay/workspace/trigger-done callback")
	}

	// Verify trigger-cancel endpoint responds 200 OK cleanly.
	cancelBody, _ := json.Marshal(ControlPlaneTriggerCancelRequest{RunID: "run-idem-42", ThreadID: firstTID})
	cResp, err := client.Post("http://workspace/internal/relay/trigger-cancel", "application/json", bytes.NewReader(cancelBody))
	if err != nil {
		t.Fatalf("trigger-cancel: %v", err)
	}
	_ = cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("trigger-cancel status=%d want 200", cResp.StatusCode)
	}
}

type e2eTriggerAgents struct{}

func (e2eTriggerAgents) WindowAgent(string) (string, bool) { return "", false }
func (e2eTriggerAgents) QuestionOpen(string) bool          { return false }
func (e2eTriggerAgents) CancelQuestions(string)            {}

type e2eTriggerWorkspace struct{ r *relay.Relay }

func (w e2eTriggerWorkspace) StartTrigger(ctx context.Context, req trigger.WorkspaceTriggerReq) (string, error) {
	resp, err := w.r.DispatchWorkspaceTrigger(ctx, relay.WorkspaceTriggerRequest{
		RunID:          req.RunID,
		TriggerName:    req.TriggerName,
		Kind:           req.Kind,
		Source:         req.Source,
		Agent:          req.Agent,
		Workdir:        req.Workdir,
		Prompt:         req.Prompt,
		PayloadPath:    req.PayloadPath,
		HeadersPath:    req.HeadersPath,
		PayloadPreview: req.PayloadPreview,
		ReplayOf:       req.ReplayOf,
		Env:            req.Env,
		TimeoutS:       req.TimeoutS,
	})
	if err != nil {
		return "", err
	}
	return resp.ThreadID, nil
}
func (w e2eTriggerWorkspace) CancelTrigger(ctx context.Context, runID, threadID string) error {
	return w.r.CancelWorkspaceTrigger(ctx, runID, threadID)
}
func (w e2eTriggerWorkspace) ThreadState(threadID string) (string, bool) {
	return w.r.WorkspaceThreadState(threadID)
}

// TestEndToEndGuestdTriggerToWorkspaceThreadAndBack wires real guestd/trigger,
// guestd/relay, guestd/hooks, and repose-workspace over real Unix sockets and
// verifies an interactive trigger fires end-to-end: guestd -> relayBridge ->
// Workspace thread execution -> /relay/workspace/trigger-done -> TriggerRun proto.
func TestEndToEndGuestdTriggerToWorkspaceThreadAndBack(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	checkout := filepath.Join(root, "home", "dev", "demo")
	for _, d := range []string{
		filepath.Join(root, "run", "repose"),
		filepath.Join(checkout, ".repose", "triggers"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(checkout, ".repose", "triggers", "nightly.md"), []byte("Run nightly check"), 0o644); err != nil {
		t.Fatal(err)
	}

	hooksSock := filepath.Join(tmp, "hooks.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")
	logger := slog.New(slog.DiscardHandler)

	// 1. Real guestd relay + hooks.Server + trigger.Runner.
	rl := relay.New(relay.Config{
		Source:                  stubRelaySource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: tmp,
		VerifyWorkspaceCaller:   func(int) bool { return true },
		Log:                     logger,
	})

	emittedCh := make(chan *guestdv1.TriggerRun, 8)
	trRunner := trigger.New(
		sysdep.Paths{Root: root},
		sysdep.NewFakeRunner(),
		e2eTriggerAgents{},
		func() trigger.Project { return trigger.Project{Slug: "demo", Checkout: "demo"} },
		func(ev *guestdv1.TriggerRun) { emittedCh <- ev },
		logger,
		time.Now,
	)
	trRunner.SetWorkspace(e2eTriggerWorkspace{r: rl})
	rl.SetWorkspaceTriggerDoneSink(func(ev relay.WorkspaceTriggerDoneRequest) {
		trRunner.OnWorkspaceTriggerDone(ev.RunID, ev.ThreadID, ev.State, ev.Reason, ev.Summary)
	})
	trRunner.SetTriggers([]trigger.Trigger{{
		Name:        "nightly",
		Kind:        "schedule",
		PromptPath:  ".repose/triggers/nightly.md",
		Workdir:     "checkout",
		Agent:       "claude",
		TimeoutS:    3600,
		Concurrency: 1,
		Enabled:     true,
		Headless:    false,
	}})

	hs := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, logger)
	hs.SetRelay(rl)
	if err := hs.Listen(); err != nil {
		t.Fatalf("hooks.Listen: %v", err)
	}
	go func() { _ = hs.Serve() }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Close(shutCtx)
	}()
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go rl.Run(runCtx)

	// 2. Real workspace.Server wired to hooksSock and bridgeSock.
	srv := NewServer(Config{
		Mode:              "local",
		Demo:              false,
		HomeDir:           filepath.Join(root, "home", "dev"),
		RepoRoot:          checkout,
		ThreadsDir:        filepath.Join(tmp, "threads"),
		PrefsPath:         filepath.Join(tmp, "prefs.json"),
		ScriptsPath:       filepath.Join(tmp, "scripts.json"),
		AttachmentDir:     filepath.Join(tmp, "attachments"),
		RelayBridgeSocket: bridgeSock,
		Logger:            logger,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 2 * time.Millisecond
	defer srv.Close()
	srv.relayBridge.Start(runCtx)
	srv.relayBridge.SyncNow(runCtx)

	// 3. Fire interactive trigger via guestd/trigger.Runner.Start!
	res, err := trRunner.Start(runCtx, trigger.Request{
		Trigger: "nightly",
		RunID:   "run-e2e-1",
		Source:  triggerrun.SourceClock,
	})
	if err != nil {
		t.Fatalf("trRunner.Start: %v", err)
	}
	if res.State != triggerrun.StateWorking || !strings.HasPrefix(res.Window, "ws:thr-") {
		t.Fatalf("unexpected Start result: %+v", res)
	}
	threadID := strings.TrimPrefix(res.Window, "ws:")

	// 4. Verify guestd emits working then done TriggerRun proto events!
	var sawWorking, sawDone bool
	timeout := time.After(6 * time.Second)
	for !sawDone {
		select {
		case ev := <-emittedCh:
			if ev.RunId != "run-e2e-1" {
				continue
			}
			if ev.Window != "ws:"+threadID {
				t.Fatalf("expected Window=ws:%s, got %q", threadID, ev.Window)
			}
			if ev.State == triggerrun.StateWorking {
				sawWorking = true
			}
			if ev.State == triggerrun.StateDone {
				sawDone = true
			}
		case <-timeout:
			t.Fatalf("timed out waiting for end-to-end TriggerRun done (sawWorking=%v)", sawWorking)
		}
	}
	if !sawWorking {
		t.Fatal("expected working event before done")
	}

	// 5. Verify the Workspace thread exists and finished cleanly.
	td, err := srv.runner.GetThread(runCtx, srv.fleet.LocalSlug(), threadID)
	if err != nil {
		t.Fatalf("GetThread(%s): %v", threadID, err)
	}
	if td.TriggerOrigin == nil || td.TriggerOrigin.TriggerName != "nightly" {
		t.Fatalf("missing TriggerOrigin on e2e thread: %+v", td.TriggerOrigin)
	}
}
