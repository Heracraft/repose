package workspace

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestLocalRunner(t *testing.T) (*ThreadRunner, string) {
	t.Helper()
	r := newTestRunnerForHardening(t, false)
	t.Cleanup(func() { r.Close() })
	return r, r.fleet.LocalSlug()
}

// TestClaudeWaitingBackgroundLiveInjectPreservesSubagent verifies that when
// Claude finishes its parent reply while a background subagent is still running:
//  1. Thread enters WaitingBackground=true instead of forcing Interrupt.
//  2. Default Mode:"send" injects the user's follow-up directly into the open
//     Claude stdin without queueing and without killing the background subagent.
//  3. Turn 1's background subagent keeps streaming substeps and completes on
//     Turn 1 while Turn 2 answers immediately on the same live process.
func TestClaudeWaitingBackgroundLiveInjectPreservesSubagent(t *testing.T) {
	binDir := t.TempDir()
	pidLog := filepath.Join(binDir, "pids.log")
	script := `#!/usr/bin/env python3
import json, os, sys, time

with open(` + "`" + pidLog + "`" + `, "a") as f:
    f.write(f"{os.getpid()}\n")

def emit(obj):
    print(json.dumps(obj), flush=True)

# Read Turn 1 prompt from stdin.
line1 = sys.stdin.readline()
if not line1:
    sys.exit(0)

emit({"type": "system", "subtype": "init", "session_id": "sid-bg-live-1"})
emit({"type": "assistant", "message": {"id": "m1", "content": [
    {"type": "tool_use", "id": "toolu_bg1", "name": "Agent", "input": {"description": "Run slow checks", "subagent_type": "explore", "prompt": "Check repo"}}
]}})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": [{"task_id": "task-bg1", "task_type": "local_agent"}]})
emit({"type": "system", "subtype": "task_started", "task_id": "task-bg1", "tool_use_id": "toolu_bg1", "description": "Run slow checks", "subagent_type": "explore", "is_backgrounded": True})
emit({"type": "user", "message": {"content": [{"type": "tool_result", "tool_use_id": "toolu_bg1", "content": "Async agent launched successfully. (internal metadata)"}]}})
emit({"type": "assistant", "message": {"id": "m2", "content": [{"type": "text", "text": "Launched background check and waiting."}]}})
emit({"type": "result", "session_id": "sid-bg-live-1", "is_error": False, "result": "Launched background check and waiting."})

# Wait for live-injected Turn 2 user message on the SAME open stdin!
line2 = sys.stdin.readline()
if not line2:
    sys.exit(2)
msg2 = json.loads(line2)
emit({"type": "system", "subtype": "init", "session_id": "sid-bg-live-1"})
emit({"type": "assistant", "message": {"id": "m3", "content": [{"type": "text", "text": "Answer: 42"}]}})
emit({"type": "result", "session_id": "sid-bg-live-1", "is_error": False, "result": "Answer: 42"})

# Background subagent continues working on Turn 1's step and completes!
emit({"type": "assistant", "parent_tool_use_id": "toolu_bg1", "message": {"id": "sub-m1", "content": [
    {"type": "tool_use", "id": "subcall-1", "name": "Bash", "input": {"command": "echo ok"}}
]}})
emit({"type": "user", "parent_tool_use_id": "toolu_bg1", "message": {"content": [
    {"type": "tool_result", "tool_use_id": "subcall-1", "content": "ok"}
]}})
emit({"type": "system", "subtype": "task_notification", "task_id": "task-bg1", "tool_use_id": "toolu_bg1", "status": "completed", "summary": "BG_SUBAGENT_OK"})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": []})

# Parent wakes up to report background completion and finishes.
emit({"type": "system", "subtype": "init", "session_id": "sid-bg-live-1"})
emit({"type": "assistant", "message": {"id": "m4", "content": [{"type": "text", "text": "Background check finished: BG_SUBAGENT_OK"}]}})
emit({"type": "result", "session_id": "sid-bg-live-1", "is_error": False, "result": "Background check finished: BG_SUBAGENT_OK"})
`
	claudePath := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudePath, []byte(strings.ReplaceAll(script, "`", `"`)), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner, local := newTestLocalRunner(t)
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Prompt:     "Run checks in background",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Wait for Turn 1 to enter WaitingBackground=true.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.Status == "working" && cur.WaitingBackground {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cur, err := runner.GetThread(context.Background(), local, td.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if !cur.WaitingBackground {
		t.Fatalf("expected WaitingBackground=true while background subagent runs, got status=%q line=%q", cur.Status, cur.StatusLine)
	}
	if !strings.Contains(cur.StatusLine, "Waiting on background") {
		t.Fatalf("expected waiting status line, got %q", cur.StatusLine)
	}

	// Send a normal follow-up (Mode:"send"): must inject live immediately (NOT queue!).
	afterSend, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text: "What is 19+23?",
		Mode: "send",
	})
	if err != nil {
		t.Fatalf("SendMessage live inject: %v", err)
	}
	if len(afterSend.Queue) != 0 {
		t.Fatalf("expected live-injected message not to queue, got queue=%+v", afterSend.Queue)
	}
	if len(afterSend.Turns) != 2 {
		t.Fatalf("expected 2 turns immediately after live inject, got %d", len(afterSend.Turns))
	}

	// Wait for the whole run (Turn 2 + background subagent + wakeup) to complete cleanly.
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err = runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.Status == "idle" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur.Status != "idle" || cur.WaitingBackground {
		t.Fatalf("expected idle & waiting_background=false after completion, got status=%q waiting=%v", cur.Status, cur.WaitingBackground)
	}
	if len(cur.Turns) != 2 {
		t.Fatalf("expected 2 turns at completion, got %d", len(cur.Turns))
	}

	// Verify ONLY ONE claude process ever ran (live injection reused the live process).
	pidRaw, err := os.ReadFile(pidLog)
	if err != nil {
		t.Fatalf("read pidLog: %v", err)
	}
	pids := strings.Fields(strings.TrimSpace(string(pidRaw)))
	if len(pids) != 1 {
		t.Fatalf("expected single live claude process (no kill/respawn), got %d launches: %v", len(pids), pids)
	}

	// Verify Turn 1's background subagent received its child substep AND completed cleanly.
	t1 := cur.Turns[0]
	if t1.Streaming {
		t.Fatalf("expected Turn 1 streaming=false")
	}
	var bgStep *ToolStep
	for i := range t1.Steps {
		if t1.Steps[i].Kind == "subagent" {
			bgStep = &t1.Steps[i]
			break
		}
	}
	if bgStep == nil {
		t.Fatalf("expected subagent step on Turn 1, got steps=%+v", t1.Steps)
	}
	if bgStep.Status != "ok" || bgStep.SubagentStatus != "ok" || bgStep.Output != "BG_SUBAGENT_OK" {
		t.Fatalf("expected Turn 1 subagent to finish cleanly with BG_SUBAGENT_OK, got %+v", *bgStep)
	}
	if len(bgStep.Substeps) != 1 || bgStep.Substeps[0].Status != "ok" {
		t.Fatalf("expected Turn 1 subagent to retain its child substep after Turn 2 injection, got %+v", bgStep.Substeps)
	}

	// Verify Turn 2 got BOTH the immediate answer and the wakeup completion.
	t2 := cur.Turns[1]
	if t2.Streaming {
		t.Fatalf("expected Turn 2 streaming=false")
	}
	if !strings.Contains(t2.AssistantMD, "Answer: 42") || !strings.Contains(t2.AssistantMD, "BG_SUBAGENT_OK") {
		t.Fatalf("expected Turn 2 reply to include immediate answer and background wakeup, got %q", t2.AssistantMD)
	}
}

// TestClaudeQueuedMessageAutoDrainsOnBackgroundWait verifies that a message
// queued while the parent is still finishing its launch response is drained and
// live-injected immediately once the parent yields to background subagents.
func TestClaudeQueuedMessageAutoDrainsOnBackgroundWait(t *testing.T) {
	binDir := t.TempDir()
	gateFile := filepath.Join(binDir, "release.gate")
	pidLog := filepath.Join(binDir, "pids.log")
	script := `#!/usr/bin/env python3
import json, os, sys, time

with open(` + `"` + pidLog + `"` + `, "a") as f:
    f.write(f"{os.getpid()}\n")

def emit(obj):
    print(json.dumps(obj), flush=True)

_ = sys.stdin.readline()
emit({"type": "system", "subtype": "init", "session_id": "sid-bg-drain-1"})
emit({"type": "assistant", "message": {"id": "m1", "content": [
    {"type": "tool_use", "id": "toolu_bg2", "name": "Agent", "input": {"description": "Slow worker", "subagent_type": "explore"}}
]}})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": [{"task_id": "task-bg2", "task_type": "local_agent"}]})
emit({"type": "system", "subtype": "task_started", "task_id": "task-bg2", "tool_use_id": "toolu_bg2", "is_backgrounded": True})
emit({"type": "user", "message": {"content": [{"type": "tool_result", "tool_use_id": "toolu_bg2", "content": "Async agent launched successfully."}]}})

# Hold parent active until test queues a message, then emit result #1.
while not os.path.exists(` + `"` + gateFile + `"` + `):
    time.sleep(0.02)

emit({"type": "assistant", "message": {"id": "m2", "content": [{"type": "text", "text": "Waiting now."}]}})
emit({"type": "result", "session_id": "sid-bg-drain-1", "is_error": False, "result": "Waiting now."})

# Queued message should auto-drain onto stdin immediately without waiting for bg task!
line2 = sys.stdin.readline()
if not line2:
    sys.exit(2)
emit({"type": "system", "subtype": "init", "session_id": "sid-bg-drain-1"})
emit({"type": "assistant", "message": {"id": "m3", "content": [{"type": "text", "text": "Drained queued msg live!"}]}})
emit({"type": "result", "session_id": "sid-bg-drain-1", "is_error": False, "result": "Drained queued msg live!"})

emit({"type": "system", "subtype": "task_notification", "task_id": "task-bg2", "tool_use_id": "toolu_bg2", "status": "completed", "summary": "WORKER_DONE"})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": []})
emit({"type": "assistant", "message": {"id": "m4", "content": [{"type": "text", "text": "All done."}]}})
emit({"type": "result", "session_id": "sid-bg-drain-1", "is_error": False, "result": "All done."})
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner, local := newTestLocalRunner(t)
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Prompt:     "Launch worker",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Wait for subagent step to appear (parent still active, not yet yielded).
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := runner.GetThread(context.Background(), local, td.ID)
		if err == nil && len(cur.Turns) == 1 && len(cur.Turns[0].Steps) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Enqueue while parent is still active.
	queued, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text: "Queued while launching",
		Mode: "queue",
	})
	if err != nil {
		t.Fatalf("SendMessage(queue): %v", err)
	}
	if len(queued.Queue) != 1 {
		t.Fatalf("expected 1 queued item, got %d", len(queued.Queue))
	}

	// Release parent to emit result #1 (enter background wait).
	if err := os.WriteFile(gateFile, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(8 * time.Second)
	var cur ThreadDetail
	for time.Now().Before(deadline) {
		cur, err = runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.Status == "idle" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur.Status != "idle" {
		t.Fatalf("expected idle after completion, got %q", cur.Status)
	}
	if len(cur.Turns) != 2 || !strings.Contains(cur.Turns[1].AssistantMD, "Drained queued msg live!") {
		t.Fatalf("expected queued message auto-drained onto Turn 2, got turns=%+v", cur.Turns)
	}
	pidRaw, _ := os.ReadFile(pidLog)
	if len(strings.Fields(strings.TrimSpace(string(pidRaw)))) != 1 {
		t.Fatalf("expected single live claude process, got %q", string(pidRaw))
	}
}

// TestClaudeSteerWithBackgroundSubagentDoesNotKillProcess verifies that
// Mode:"steer" while background subagents are active injects onto stdin without
// cancelling or killing the running background subagent.
func TestClaudeSteerWithBackgroundSubagentDoesNotKillProcess(t *testing.T) {
	binDir := t.TempDir()
	pidLog := filepath.Join(binDir, "pids.log")
	script := `#!/usr/bin/env python3
import json, os, signal, sys

with open(` + `"` + pidLog + `"` + `, "a") as f:
    f.write(f"{os.getpid()}\n")

def emit(obj):
    print(json.dumps(obj), flush=True)

_ = sys.stdin.readline()
emit({"type": "system", "subtype": "init", "session_id": "sid-bg-steer-1"})
emit({"type": "assistant", "message": {"id": "m1", "content": [
    {"type": "tool_use", "id": "toolu_bg3", "name": "Agent", "input": {"description": "BG worker", "subagent_type": "explore"}}
]}})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": [{"task_id": "task-bg3", "task_type": "local_agent"}]})
emit({"type": "system", "subtype": "task_started", "task_id": "task-bg3", "tool_use_id": "toolu_bg3", "is_backgrounded": True})
emit({"type": "user", "message": {"content": [{"type": "tool_result", "tool_use_id": "toolu_bg3", "content": "Async agent launched successfully."}]}})

# Wait for steer message on stdin (must NOT receive control_request:interrupt or SIGINT).
line2 = sys.stdin.readline()
if not line2:
    sys.exit(2)
ev2 = json.loads(line2)
if ev2.get("type") != "user":
    sys.exit(3)

emit({"type": "assistant", "message": {"id": "m2", "content": [{"type": "text", "text": "Steered live without killing subagent!"}]}})
emit({"type": "system", "subtype": "task_notification", "task_id": "task-bg3", "tool_use_id": "toolu_bg3", "status": "completed", "summary": "BG_STILL_ALIVE"})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": []})
emit({"type": "result", "session_id": "sid-bg-steer-1", "is_error": False, "result": "Steered live without killing subagent!"})
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner, local := newTestLocalRunner(t)
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Prompt:     "Start background work",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Wait until background subagent is registered (parent still active, NOT waiting yet).
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := runner.GetThread(context.Background(), local, td.ID)
		if err == nil && len(cur.Turns) == 1 && len(cur.Turns[0].Steps) > 0 && cur.Turns[0].Steps[0].SubagentStatus == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text: "Also check docs",
		Mode: "steer",
	}); err != nil {
		t.Fatalf("SendMessage(steer): %v", err)
	}

	deadline = time.Now().Add(8 * time.Second)
	var cur ThreadDetail
	for time.Now().Before(deadline) {
		cur, err = runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.Status == "idle" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur.Status != "idle" {
		t.Fatalf("expected idle after live steer completion, got status=%q", cur.Status)
	}
	if len(cur.Turns) != 2 {
		t.Fatalf("expected 2 turns, got %d", len(cur.Turns))
	}
	if cur.Turns[0].Steps[0].Status != "ok" || cur.Turns[0].Steps[0].Output != "BG_STILL_ALIVE" {
		t.Fatalf("expected Turn 1 background subagent to survive steer, got %+v", cur.Turns[0].Steps[0])
	}
	if !strings.Contains(cur.Turns[1].AssistantMD, "Steered live without killing subagent!") {
		t.Fatalf("expected Turn 2 response, got %q", cur.Turns[1].AssistantMD)
	}
	pidRaw, _ := os.ReadFile(pidLog)
	if len(strings.Fields(strings.TrimSpace(string(pidRaw)))) != 1 {
		t.Fatalf("expected single claude process (no cancel/respawn), got %q", string(pidRaw))
	}
}

// TestAgyACPLiveInjectPreservesSubagent verifies that agy ACP enters
// WaitingBackground while waiting on a running subagent and injects a follow-up
// session/prompt WITHOUT sending session/cancel.
func TestAgyACPLiveInjectPreservesSubagent(t *testing.T) {
	binDir := t.TempDir()
	cancelLog := filepath.Join(binDir, "cancels.log")
	script := `#!/usr/bin/env python3
import json, sys, threading

def send(obj):
    print(json.dumps(obj), flush=True)

prompt_ids = []

for raw in sys.stdin:
    line = raw.strip()
    if not line:
        continue
    msg = json.loads(line)
    method = msg.get("method", "")
    rid = msg.get("id")
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1, "agentCapabilities": {"loadSession": True}}})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": "agy-sess-bg-1"}})
    elif method == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": rid, "result": {"configOptions": []}})
    elif method == "session/cancel":
        with open(` + `"` + cancelLog + `"` + `, "a") as f:
            f.write("cancelled\n")
        for pid in prompt_ids:
            send({"jsonrpc": "2.0", "id": pid, "result": {"stopReason": "cancelled"}})
        prompt_ids.clear()
    elif method == "session/prompt":
        prompt_ids.append(rid)
        if len(prompt_ids) == 1:
            # Launch background subagent + emit initial parent reply, leaving prompt 1 open.
            send({"jsonrpc": "2.0", "method": "session/update", "params": {
                "sessionId": "agy-sess-bg-1",
                "update": {"sessionUpdate": "tool_call", "toolCallId": "call-sub-1", "name": "invoke_subagent", "status": "in_progress", "args": {"Role": "Researcher", "TypeName": "research"}}
            }})
            send({"jsonrpc": "2.0", "method": "session/update", "params": {
                "sessionId": "agy-sess-bg-1",
                "update": {"sessionUpdate": "tool_call_update", "toolCallId": "call-sub-1", "name": "invoke_subagent", "status": "completed"}
            }})
            send({"jsonrpc": "2.0", "method": "session/update", "params": {
                "sessionId": "agy-sess-bg-1",
                "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Waiting on researcher."}}
            }})
        elif len(prompt_ids) == 2:
            # Resolve prompt 1 with end_turn (matching live agy 1.5.20 behavior),
            # answer Turn 2 immediately, then resolve prompt 2 cleanly.
            send({"jsonrpc": "2.0", "id": prompt_ids[0], "result": {"stopReason": "end_turn"}})
            send({"jsonrpc": "2.0", "method": "session/update", "params": {
                "sessionId": "agy-sess-bg-1",
                "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Live follow-up answered!"}}
            }})
            send({"jsonrpc": "2.0", "id": prompt_ids[1], "result": {"stopReason": "end_turn"}})
`
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner, local := newTestLocalRunner(t)
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentAgy,
		AccessMode: AccessFull,
		Prompt:     "Start research subagent",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Wait for quiescence ticker (~900ms) to mark WaitingBackground=true.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.Status == "working" && cur.WaitingBackground {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	cur, err := runner.GetThread(context.Background(), local, td.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if !cur.WaitingBackground {
		t.Fatalf("expected agy ACP thread to enter WaitingBackground=true, got status=%q line=%q", cur.Status, cur.StatusLine)
	}

	// Normal Mode:"send" injects a second session/prompt without session/cancel.
	afterSend, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text: "Quick follow-up",
		Mode: "send",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if len(afterSend.Turns) != 2 || len(afterSend.Queue) != 0 {
		t.Fatalf("expected live-injected Turn 2 with empty queue, got turns=%d queue=%d", len(afterSend.Turns), len(afterSend.Queue))
	}

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, err = runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.Status == "idle" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if cur.Status != "idle" || cur.WaitingBackground {
		t.Fatalf("expected idle after agy live inject completion, got status=%q waiting=%v", cur.Status, cur.WaitingBackground)
	}
	if len(cur.Turns) != 2 || !strings.Contains(cur.Turns[1].AssistantMD, "Live follow-up answered!") {
		t.Fatalf("expected Turn 2 live reply, got turns=%+v", cur.Turns)
	}
	if raw, err := os.ReadFile(cancelLog); err == nil && len(raw) > 0 {
		t.Fatalf("expected ZERO session/cancel notifications on live inject, got: %q", string(raw))
	}
}

// TestCancelTurnWhileWaitingBackgroundStopsAllOwnedTurns verifies that explicit
// Stop (CancelTurn) clears WaitingBackground and finalizes running subagent
// steps across both the active turn and earlier owned turns.
func TestCancelTurnWhileWaitingBackgroundStopsAllOwnedTurns(t *testing.T) {
	binDir := t.TempDir()
	script := `#!/usr/bin/env python3
import json, sys, time

def emit(obj):
    print(json.dumps(obj), flush=True)

_ = sys.stdin.readline()
emit({"type": "system", "subtype": "init", "session_id": "sid-bg-cancel-1"})
emit({"type": "assistant", "message": {"id": "m1", "content": [
    {"type": "tool_use", "id": "toolu_bg_c1", "name": "Agent", "input": {"description": "Long worker", "subagent_type": "explore"}}
]}})
emit({"type": "system", "subtype": "background_tasks_changed", "tasks": [{"task_id": "task-bg-c1", "task_type": "local_agent"}]})
emit({"type": "system", "subtype": "task_started", "task_id": "task-bg-c1", "tool_use_id": "toolu_bg_c1", "is_backgrounded": True})
emit({"type": "user", "message": {"content": [{"type": "tool_result", "tool_use_id": "toolu_bg_c1", "content": "Async agent launched successfully."}]}})
emit({"type": "assistant", "message": {"id": "m2", "content": [{"type": "text", "text": "Waiting on worker."}]}})
emit({"type": "result", "session_id": "sid-bg-cancel-1", "is_error": False, "result": "Waiting on worker."})

# Keep open until cancelled.
_ = sys.stdin.readline()
emit({"type": "assistant", "message": {"id": "m3", "content": [{"type": "text", "text": "Turn 2 reply"}]}})
emit({"type": "result", "session_id": "sid-bg-cancel-1", "is_error": False, "result": "Turn 2 reply"})
time.sleep(30)
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner, local := newTestLocalRunner(t)
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Prompt:     "Run long worker",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.WaitingBackground {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text: "Quick follow-up",
		Mode: "send",
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := runner.GetThread(context.Background(), local, td.ID)
		if err == nil && cur.WaitingBackground && len(cur.Turns) == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	cancelled, err := runner.CancelTurn(context.Background(), local, td.ID)
	if err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if cancelled.Status != "idle" || cancelled.WaitingBackground {
		t.Fatalf("expected idle & waiting_background=false after CancelTurn, got status=%q waiting=%v", cancelled.Status, cancelled.WaitingBackground)
	}
	if len(cancelled.Turns) != 2 {
		t.Fatalf("expected 2 turns, got %d", len(cancelled.Turns))
	}
	if cancelled.Turns[0].Steps[0].Status == "running" {
		t.Fatalf("expected Turn 1 running subagent step finalized on CancelTurn, got %+v", cancelled.Turns[0].Steps[0])
	}
}

// TestLiveInjectRollbackFallbackWhenProcessExits verifies that if injectLive
// fails due to a teardown race (e.g. io.ErrClosedPipe), SendMessage rolls back
// the optimistic turn cleanly and falls back without losing the message.
func TestLiveInjectRollbackFallbackWhenProcessExits(t *testing.T) {
	r := newTestRunnerForHardening(t, true)
	t.Cleanup(func() { r.Close() })
	local := r.fleet.LocalSlug()

	td, err := r.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Prompt:     "Initial turn",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	waitForRunnerThreadIdle(t, r, local, td.ID, 5*time.Second)

	k := threadKey(local, td.ID)
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.mu.Lock()
	r.managed[k].Status = "working"
	r.managed[k].WaitingBackground = true
	r.active[k] = &activeRun{
		cancel:            cancel,
		turnID:            r.managed[k].Turns[0].ID,
		agent:             AgentClaude,
		waitingBackground: true,
		hasBackgroundWork: true,
		injectLive: func(liveMessageInput) error {
			return io.ErrClosedPipe
		},
	}
	r.mu.Unlock()

	after, err := r.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text: "Must not be lost",
		Mode: "send",
	})
	if err != nil {
		t.Fatalf("SendMessage fallback: %v", err)
	}
	// Since the synthetic activeRun remained active with injectLive cleared,
	// fallback enqueues cleanly without leaving a duplicate phantom turn.
	if len(after.Turns) != 1 || len(after.Queue) != 1 || after.Queue[0].Text != "Must not be lost" {
		t.Fatalf("expected rollback to 1 turn + 1 queued fallback message, got turns=%d queue=%+v", len(after.Turns), after.Queue)
	}
}
