package trigger_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/trigger"
	"github.com/heracraft/repose/internal/multiplexer"
	"github.com/heracraft/repose/internal/triggerrun"
)

type fakeWorkspaceBridge struct {
	mu          sync.Mutex
	unavailable bool
	failErr     error
	startCalls  []trigger.WorkspaceTriggerReq
	cancelCalls []string
	states      map[string]string
	runThreads  map[string]string
	seq         atomic.Int64
}

func newFakeWorkspaceBridge() *fakeWorkspaceBridge {
	return &fakeWorkspaceBridge{
		states:     map[string]string{},
		runThreads: map[string]string{},
	}
}

func (f *fakeWorkspaceBridge) StartTrigger(_ context.Context, req trigger.WorkspaceTriggerReq) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unavailable {
		return "", trigger.ErrWorkspaceUnavailable
	}
	if f.failErr != nil {
		return "", f.failErr
	}
	f.startCalls = append(f.startCalls, req)
	if tid, ok := f.runThreads[req.RunID]; ok {
		return tid, nil
	}
	tid := fmt.Sprintf("thr-ws-%d", f.seq.Add(1))
	f.runThreads[req.RunID] = tid
	f.states[tid] = "working"
	return tid, nil
}

func (f *fakeWorkspaceBridge) CancelTrigger(_ context.Context, runID, threadID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelCalls = append(f.cancelCalls, runID+":"+threadID)
	if threadID != "" {
		f.states[threadID] = "idle"
	}
	return nil
}

func (f *fakeWorkspaceBridge) ThreadState(threadID string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.states[threadID]
	return st, ok
}

func (f *fakeWorkspaceBridge) setState(threadID, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if state == "" {
		delete(f.states, threadID)
		return
	}
	f.states[threadID] = state
}

func lastRunFor(h *harness, runID string) *guestdv1.TriggerRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.runs) - 1; i >= 0; i-- {
		if h.runs[i].RunId == runID {
			return h.runs[i]
		}
	}
	return nil
}

func TestWorkspaceInteractiveTriggerLifecycleAndDoneCallback(t *testing.T) {
	h := newHarness(t)
	ws := newFakeWorkspaceBridge()
	h.r.SetWorkspace(ws)

	tr := basic("triage")
	tr.Headless = false
	h.set(tr)
	h.writePrompt(".repose/triggers/triage.md", "Triage overnight alerts")

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "triage",
		RunID:   "run-ws-1",
		Source:  triggerrun.SourceRoute,
		Payload: []byte(`{"alert":"cpu-high"}`),
		Headers: map[string]string{"X-Test": "1"},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if res.State != triggerrun.StateWorking {
		t.Fatalf("state=%q want working", res.State)
	}
	if !strings.HasPrefix(res.Window, "ws:thr-ws-") {
		t.Fatalf("window=%q want ws:thr-ws-*", res.Window)
	}
	threadID := strings.TrimPrefix(res.Window, "ws:")

	ws.mu.Lock()
	if len(ws.startCalls) != 1 {
		ws.mu.Unlock()
		t.Fatalf("startCalls=%d want 1", len(ws.startCalls))
	}
	req := ws.startCalls[0]
	ws.mu.Unlock()
	if req.RunID != "run-ws-1" || req.TriggerName != "triage" || req.Agent != "claude" {
		t.Fatalf("unexpected trigger req: %+v", req)
	}
	if !strings.Contains(req.PayloadPreview, "cpu-high") {
		t.Fatalf("missing payload preview: %q", req.PayloadPreview)
	}
	if !strings.Contains(strings.Join(req.Env, "\n"), "REPOSE_RUN=run-ws-1") {
		t.Fatalf("missing REPOSE_RUN in env: %v", req.Env)
	}

	// Simulate repose-notify --done from inside the Workspace trigger thread.
	h.r.OnAgentEvent(res.Window, "agent_done", "Fixed 2 alerts", "https://example.com/pr/1", "PR #1")

	// Simulate repose-workspace reporting turn completion (twice to verify idempotency).
	h.r.OnWorkspaceTriggerDone("run-ws-1", threadID, "done", "", "")
	h.r.OnWorkspaceTriggerDone("run-ws-1", threadID, "done", "", "ignored duplicate")

	got := lastRunFor(h, "run-ws-1")
	if got == nil || got.State != triggerrun.StateDone {
		t.Fatalf("final report = %+v, want done", got)
	}
	if got.Summary != "Fixed 2 alerts" || got.LinkUrl != "https://example.com/pr/1" {
		t.Fatalf("expected summary+link from repose-notify --done, got %+v", got)
	}

	// Mark file must be removed once ended.
	markPath := filepath.Join(h.root, "run", "repose", "triggers", "run-ws-1")
	if _, err := os.Stat(markPath); !os.IsNotExist(err) {
		t.Fatalf("mark still exists after done: %v", err)
	}
}

func TestWorkspaceTriggerTimeoutPausesOnNeedsInputAndCancels(t *testing.T) {
	h := newHarness(t)
	ws := newFakeWorkspaceBridge()
	h.r.SetWorkspace(ws)

	tr := basic("audit")
	tr.Headless = false
	tr.TimeoutS = 60
	h.set(tr)
	h.writePrompt(".repose/triggers/audit.md", "Audit dependencies")

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "audit", RunID: "run-ws-timeout", Source: triggerrun.SourceClock,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	threadID := strings.TrimPrefix(res.Window, "ws:")

	// 40s working -> still running.
	h.now = h.now.Add(40 * time.Second)
	h.r.Sweep(context.Background())
	if got := lastRunFor(h, "run-ws-timeout"); got == nil || got.State != triggerrun.StateWorking {
		t.Fatalf("after 40s working: got %+v, want working", got)
	}

	// Thread waits for user approval (needs_input) for 5 minutes -> timeout clock pauses!
	ws.setState(threadID, "needs_input")
	h.now = h.now.Add(5 * time.Minute)
	h.r.Sweep(context.Background())
	if got := lastRunFor(h, "run-ws-timeout"); got == nil || got.State != triggerrun.StateWorking {
		t.Fatalf("needs_input should pause timeout clock, got %+v", got)
	}

	// Resume working for 30s -> total worked = 70s > 60s -> times out and cancels Workspace thread!
	ws.setState(threadID, "working")
	h.now = h.now.Add(30 * time.Second)
	h.r.Sweep(context.Background())
	got := lastRunFor(h, "run-ws-timeout")
	if got == nil || got.State != triggerrun.StateTimeout || got.Reason != triggerrun.ReasonTimeout {
		t.Fatalf("expected timeout after 70s worked, got %+v", got)
	}
	ws.mu.Lock()
	cancels := append([]string(nil), ws.cancelCalls...)
	ws.mu.Unlock()
	if len(cancels) != 1 || cancels[0] != "run-ws-timeout:"+threadID {
		t.Fatalf("expected CancelTrigger call for timed-out run, got %v", cancels)
	}
}

func TestWorkspaceTriggerReconcilesAcrossGuestdRestartWithoutTmux(t *testing.T) {
	h := newHarness(t)
	ws := newFakeWorkspaceBridge()
	h.r.SetWorkspace(ws)

	tr := basic("nightly")
	tr.Headless = false
	h.set(tr)
	h.writePrompt(".repose/triggers/nightly.md", "Run nightly tests")

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "nightly", RunID: "run-ws-rec", Source: triggerrun.SourceClock,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	threadID := strings.TrimPrefix(res.Window, "ws:")

	// Simulate guestd restart on a herdr machine with zero tmux windows.
	h2 := newHarnessAt(t, h.root)
	h2.mux = multiplexer.Herdr
	h2.now = h.now
	h2.r.SetWorkspace(ws)
	h2.set(tr)
	h2.r.Reconcile(context.Background())

	// Thread still working -> stays working on sweep.
	h2.now = h2.now.Add(10 * time.Second)
	h2.r.Sweep(context.Background())
	if got := lastRunFor(h2, "run-ws-rec"); got == nil || got.State != triggerrun.StateWorking {
		t.Fatalf("reconciled workspace run should stay working: %+v", got)
	}

	// Thread finishes while trigger-done was lost -> sweep reconciles to done!
	ws.setState(threadID, "idle")
	h2.now = h2.now.Add(10 * time.Second)
	h2.r.Sweep(context.Background())
	if got := lastRunFor(h2, "run-ws-rec"); got == nil || got.State != triggerrun.StateDone {
		t.Fatalf("expected sweep to close finished reconciled workspace run, got %+v", got)
	}
}

func TestWorkspaceTriggerFallsBackToTmuxWhenUnavailable(t *testing.T) {
	h := newHarness(t)
	ws := newFakeWorkspaceBridge()
	ws.unavailable = true
	h.r.SetWorkspace(ws)

	tr := basic("fallback")
	tr.Headless = false
	h.set(tr)
	h.writePrompt(".repose/triggers/fallback.md", "Check status")

	res, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "fallback", RunID: "run-fb-1", Source: triggerrun.SourceClock,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if res.State != triggerrun.StateWorking || res.Window != "t-fallback" {
		t.Fatalf("expected tmux fallback window t-fallback, got state=%q window=%q", res.State, res.Window)
	}
}

func TestWorkspaceTriggerConcurrentBurstStress(t *testing.T) {
	h := newHarness(t)
	ws := newFakeWorkspaceBridge()
	h.r.SetWorkspace(ws)

	tr := basic("burst")
	tr.Headless = false
	tr.Concurrency = 3
	h.set(tr)
	h.writePrompt(".repose/triggers/burst.md", "Handle webhook burst")

	const total = 40
	var wg sync.WaitGroup
	var working, skipped atomic.Int32
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := h.r.Start(context.Background(), trigger.Request{
				Trigger: "burst",
				RunID:   fmt.Sprintf("run-burst-%02d", idx),
				Source:  triggerrun.SourceRoute,
				Payload: []byte(fmt.Sprintf(`{"seq":%d}`, idx)),
			})
			if err != nil {
				t.Errorf("Start %d: %v", idx, err)
				return
			}
			switch res.State {
			case triggerrun.StateWorking:
				working.Add(1)
			case triggerrun.StateSkipped:
				skipped.Add(1)
			default:
				t.Errorf("unexpected state %q for run %d", res.State, idx)
			}
		}(i)
	}
	wg.Wait()

	if working.Load() != 3 {
		t.Fatalf("concurrency=3 violated: working=%d skipped=%d", working.Load(), skipped.Load())
	}
	if skipped.Load() != total-3 {
		t.Fatalf("expected %d skipped, got %d", total-3, skipped.Load())
	}

	// Verify idempotent replay of an active run_id returns working without spawning a new thread.
	ws.mu.Lock()
	var activeRunID, activeThreadID string
	for rid, tid := range ws.runThreads {
		activeRunID, activeThreadID = rid, tid
		break
	}
	beforeStarts := len(ws.startCalls)
	ws.mu.Unlock()

	dupRes, err := h.r.Start(context.Background(), trigger.Request{
		Trigger: "burst", RunID: activeRunID, Source: triggerrun.SourceRoute,
	})
	if err != nil || dupRes.State != triggerrun.StateWorking || dupRes.Window != "ws:"+activeThreadID {
		t.Fatalf("duplicate active run_id = (%+v, %v), want ws:%s", dupRes, err, activeThreadID)
	}
	ws.mu.Lock()
	afterStarts := len(ws.startCalls)
	ws.mu.Unlock()
	if afterStarts != beforeStarts {
		t.Fatalf("duplicate run_id triggered extra workspace spawn: %d -> %d", beforeStarts, afterStarts)
	}

	// Verify mark JSON carries workspace=true and thread_id.
	raw, err := os.ReadFile(filepath.Join(h.root, "run", "repose", "triggers", activeRunID))
	if err != nil {
		t.Fatalf("read mark: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal mark: %v", err)
	}
	if m["workspace"] != true || m["thread_id"] != activeThreadID {
		t.Fatalf("mark missing workspace/thread_id: %s", string(raw))
	}
}
