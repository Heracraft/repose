package workspace

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"
	"time"
)

func TestResolveAgyACPConfig(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		effort      EffortLevel
		access      AccessMode
		wantModel   string
		wantThought string
		wantMode    string
	}{
		{
			name:        "orchestrator carbon omits thought_level even with stale effort max",
			model:       "gemini-pro-orchestrator",
			effort:      EffortMax,
			access:      AccessFull,
			wantModel:   "gemini-pro-orchestrator",
			wantThought: "",
			wantMode:    "auto",
		},
		{
			name:        "orchestrator neon omits thought_level in plan mode",
			model:       "gemini-pro-orchestrator-neon",
			effort:      EffortHigh,
			access:      AccessPlan,
			wantModel:   "gemini-pro-orchestrator-neon",
			wantThought: "",
			wantMode:    "plan",
		},
		{
			name:        "neon xhigh variant splits into base model + xhigh thought_level",
			model:       "gemini-4-neon-xhigh",
			effort:      EffortMax,
			access:      AccessSupervised,
			wantModel:   "gemini-4-neon",
			wantThought: "xhigh",
			wantMode:    "default",
		},
		{
			name:        "carbon low variant defaults to embedded effort when effort unset",
			model:       "gemini-4-carbon-low",
			effort:      "",
			access:      AccessFull,
			wantModel:   "gemini-4-carbon",
			wantThought: "low",
			wantMode:    "auto",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, th, mode := resolveAgyACPConfig(tc.model, tc.effort, tc.access)
			if m != tc.wantModel || th != tc.wantThought || mode != tc.wantMode {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", m, th, mode, tc.wantModel, tc.wantThought, tc.wantMode)
			}
		})
	}
}

func TestACPTurnSinkHandlesToolCallUpdateWithContentArray(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	sink := &acpTurnSink{
		ctx:       context.Background(),
		runner:    runner,
		machine:   fleet.LocalSlug(),
		threadID:  "thr-acp-test",
		turnID:    "turn-1",
		workDir:   "/repo",
		homeDir:   "/home/dev",
		access:    AccessFull,
		stepsByID: make(map[string]ToolStep),
	}

	// Regression test for real agy 1.5.20 wire shape: tool_call_update carries content as an array.
	bashUpdate := json.RawMessage(`{
		"sessionUpdate": "tool_call_update",
		"toolCallId": "call_bash_1",
		"name": "run_command",
		"args": {"CommandLine": "echo hi", "toolSummary": "Echo hi"},
		"status": "completed",
		"kind": "execute",
		"rawOutput": {"output": "Created At: 2026-12-11T01:30:27-05:00\nCompleted At: 2026-12-11T01:30:27-05:00\nCommand exited with code 0.\n\nCommand output:\nhi\r\n", "exit_code": 0},
		"content": [{"type": "content", "content": {"type": "text", "text": "Command output:\nhi"}}]
	}`)
	sink.handleUpdate(bashUpdate)

	st, ok := sink.stepsByID["call_bash_1"]
	if !ok {
		t.Fatal("expected call_bash_1 step to be recorded")
	}
	if st.Status != "ok" || st.ExitCode == nil || *st.ExitCode != 0 || st.Output != "hi" {
		t.Fatalf("unexpected bash step: %+v", st)
	}

	// Verify structured diff content block on edit_file.
	editUpdate := json.RawMessage(`{
		"sessionUpdate": "tool_call_update",
		"toolCallId": "call_edit_1",
		"name": "edit_file",
		"args": {"Path": "/repo/main.go"},
		"status": "completed",
		"kind": "edit",
		"content": [{"type": "diff", "path": "/repo/main.go", "oldText": "oldLine", "newText": "newLine"}]
	}`)
	sink.handleUpdate(editUpdate)

	est, ok := sink.stepsByID["call_edit_1"]
	if !ok || est.OldString != "oldLine" || est.NewString != "newLine" || est.FilePath != "main.go" {
		t.Fatalf("unexpected edit diff step: %+v", est)
	}
}

func TestPinnedThreadsSortAboveRunningThreads(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	now := time.Now().UTC()
	runner.mu.Lock()
	runner.managed[threadKey(local, "thr-pinned-idle")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-pinned-idle",
			Machine:   local,
			Title:     "Pinned Idle",
			Status:    "idle",
			Bucket:    BucketReady,
			Pinned:    true,
			UpdatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
		},
	}
	runner.managed[threadKey(local, "thr-working")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-working",
			Machine:   local,
			Title:     "Running Task",
			Status:    "working",
			Bucket:    BucketActive,
			Pinned:    false,
			UpdatedAt: now.Format(time.RFC3339),
		},
	}
	runner.toolApprovals[toolApprovalKey(local, "apr-1")] = &pendingToolApproval{
		approval: PendingApproval{ID: "apr-1", Machine: local, ThreadID: "thr-needs-you", Kind: "tool_exec", Status: "pending"},
	}
	runner.managed[threadKey(local, "thr-needs-you")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-needs-you",
			Machine:   local,
			Title:     "Needs Approval",
			Status:    "needs_you",
			Bucket:    BucketNeedsYou,
			Pinned:    false,
			UpdatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
		},
		PendingApprovals: []PendingApproval{{ID: "apr-1", Status: "pending"}},
	}
	runner.managed[threadKey(local, "thr-settled-pinned")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-settled-pinned",
			Machine:   local,
			Title:     "Done Pinned",
			Status:    "idle",
			Bucket:    BucketSettled,
			Settled:   true,
			Pinned:    true,
			UpdatedAt: now.Format(time.RFC3339),
		},
	}
	runner.mu.Unlock()

	list := runner.ListThreads(context.Background(), local, "")
	if len(list) != 4 {
		t.Fatalf("expected 4 threads, got %d", len(list))
	}
	wantOrder := []string{"thr-pinned-idle", "thr-needs-you", "thr-working", "thr-settled-pinned"}
	for i, want := range wantOrder {
		if list[i].ID != want {
			t.Fatalf("index %d: got %q, want %q (full order: %+v)", i, list[i].ID, want, list)
		}
	}
}

func TestAgyACPIdleReaperClosesProcess(t *testing.T) {
	mgr := newAgyACPManager(nil, "")
	mgr.idleTimeout = 80 * time.Millisecond
	defer mgr.Close()

	// Spawn a lightweight sleep subprocess to prove the idle reaper actually kills it.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	proc := &agyACPProcess{
		cmd:     cmd,
		pid:     cmd.Process.Pid,
		pending: make(map[string]chan acpRPCMessage),
		sinks:   make(map[string]*acpTurnSink),
		loaded:  make(map[string]bool),
		deadCh:  make(chan struct{}),
	}
	go proc.waitLoop()

	mgr.mu.Lock()
	mgr.proc = proc
	mgr.mu.Unlock()

	mgr.beginTurn()
	mgr.endTurn()

	select {
	case <-proc.deadCh:
	case <-time.After(3 * time.Second):
		proc.shutdown()
		t.Fatal("expected idle reaper to shut down agyACPProcess after idleTimeout")
	}
}
