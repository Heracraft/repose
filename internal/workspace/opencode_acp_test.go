package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func installFakeOpenCodeACP(t *testing.T, script string) string {
	t.Helper()
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "opencode")
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake opencode: %v", err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	return binDir
}

// TestOpenCodeACPSteeringAndPromptRequiredFallback verifies DECISIONS I-2649:
//  1. Workspace opts into clientCapabilities._meta["opencode/child-session-updates"]
//     and detects _meta.steering.supported from opencode acp initialize.
//  2. Mid-turn Steer calls `_session/steering` (not session/cancel), switches
//     streaming output to the steered turn when outcome=="injected", and keeps
//     the same opencode acp PID alive.
//  3. When `_session/steering` races with turn completion and returns
//     outcome=="promptRequired", Workspace rolls back cleanly and dispatches the
//     user's message via normal session/prompt with zero message loss.
func TestOpenCodeACPSteeringAndPromptRequiredFallback(t *testing.T) {
	script := `#!/usr/bin/env python3
import json, os, sys, threading, time

if len(sys.argv) < 2 or sys.argv[1] != "acp":
    sys.exit(2)

pid = os.getpid()
sid = f"ses-oc-{pid}"
lock = threading.Lock()
steer_ev = threading.Event()
steered_text = [""]
in_prompt = False
prompt_count = 0

def send(obj):
    with lock:
        print(json.dumps(obj), flush=True)

def run_prompt(req_id, text):
    global in_prompt, prompt_count
    prompt_count += 1
    in_prompt = True
    steer_ev.clear()
    steered_text[0] = ""

    if "SLOW_STEER" in text:
        send({
            "jsonrpc": "2.0", "method": "session/update",
            "params": {"sessionId": sid, "update": {
                "sessionUpdate": "tool_call", "toolCallId": "tc-shell-1",
                "name": "shell", "kind": "execute", "status": "pending",
                "rawInput": {"command": "go test ./..."}
            }}
        })
        if steer_ev.wait(timeout=5.0):
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {"sessionId": sid, "update": {
                    "sessionUpdate": "tool_call_update", "toolCallId": "tc-shell-1",
                    "status": "completed", "rawOutput": {"output": "ok"}
                }}
            })
            # Emit steered chunk immediately with zero sleep to prove switchTurn is race-free.
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {"sessionId": sid, "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": f"PID={pid} STEERED={steered_text[0]}"}
                }}
            })
        in_prompt = False
        send({"jsonrpc": "2.0", "id": req_id, "result": {
            "stopReason": "end_turn",
            "usage": {"inputTokens": 120, "outputTokens": 40, "cachedReadTokens": 300, "cachedWriteTokens": 80}
        }})
        return

    if "RACE_PROMPT_REQUIRED" in text:
        send({
            "jsonrpc": "2.0", "method": "session/update",
            "params": {"sessionId": sid, "update": {
                "sessionUpdate": "tool_call", "toolCallId": "tc-race-1",
                "name": "read", "kind": "read", "status": "pending",
                "rawInput": {"path": "README.md"}
            }}
        })
        steer_ev.wait(timeout=4.0)
        send({
            "jsonrpc": "2.0", "method": "session/update",
            "params": {"sessionId": sid, "update": {
                "sessionUpdate": "agent_message_chunk",
                "content": {"type": "text", "text": f"PID={pid} RACE_TURN_DONE"}
            }}
        })
        in_prompt = False
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    send({
        "jsonrpc": "2.0", "method": "session/update",
        "params": {"sessionId": sid, "update": {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"PID={pid} NORMAL={text}"}
        }}
    })
    in_prompt = False
    send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    mid = msg.get("id")
    method = msg.get("method")
    params = msg.get("params") or {}
    if method == "initialize":
        caps = (params.get("clientCapabilities") or {}).get("_meta") or {}
        if caps.get("opencode/child-session-updates") is not True:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32602, "message": "missing child-session-updates opt-in"}})
            continue
        send({"jsonrpc": "2.0", "id": mid, "result": {
            "protocolVersion": 1,
            "agentCapabilities": {
                "loadSession": True,
                "sessionCapabilities": {"resume": {}, "close": {}, "fork": {}},
                "_meta": {"opencode/child-session-updates": True}
            },
            "_meta": {"steering": {"supported": True}},
            "agentInfo": {"name": "OpenCode", "version": "2.4.2"}
        }})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid, "configOptions": []}})
    elif method in ("session/set_mode", "session/set_config_option", "session/close"):
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif method == "session/prompt":
        txt = ""
        for blk in params.get("prompt") or []:
            if isinstance(blk, dict) and blk.get("type") == "text":
                txt += blk.get("text", "")
        threading.Thread(target=run_prompt, args=(mid, txt), daemon=True).start()
    elif method == "_session/steering":
        txt = ""
        for blk in params.get("prompt") or []:
            if isinstance(blk, dict) and blk.get("type") == "text":
                txt += blk.get("text", "")
        if "FALLBACK_NOW" in txt:
            # Simulate turn finishing right before steer arrives.
            steer_ev.set()
            send({"jsonrpc": "2.0", "id": mid, "result": {"outcome": "promptRequired", "reason": "noRunningTurn"}})
        else:
            steered_text[0] = txt
            send({"jsonrpc": "2.0", "id": mid, "result": {"outcome": "injected"}})
            steer_ev.set()
    elif method == "session/cancel":
        steer_ev.set()
`
	installFakeOpenCodeACP(t, script)

	repoDir := t.TempDir()
	homeDir := t.TempDir()
	broker := NewEventBroker()
	fleet := NewFleetManager(repoDir, homeDir, false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(homeDir), broker, false)
	t.Cleanup(runner.Close)

	ctx := context.Background()
	machine := fleet.LocalSlug()

	td, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:      "OpenCode Steer Test",
		Agent:      AgentOpenCode,
		AccessMode: AccessFull,
		Worktree:   repoDir,
		Prompt:     "SLOW_STEER",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Wait until Turn 1 has started its tool step.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := runner.GetThread(ctx, machine, td.ID)
		if len(cur.Turns) == 1 && len(cur.Turns[0].Steps) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Send live Steer mid-turn -> must call _session/steering and land on Turn 2!
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "CHANGE_DIRECTION", Mode: "steer"}); err != nil {
		t.Fatalf("SendMessage steer: %v", err)
	}

	waitIdle := func(wantTurns int) ThreadDetail {
		t.Helper()
		dl := time.Now().Add(6 * time.Second)
		for time.Now().Before(dl) {
			cur, err := runner.GetThread(ctx, machine, td.ID)
			if err == nil && cur.Status == "idle" && len(cur.Turns) == wantTurns {
				return cur
			}
			time.Sleep(25 * time.Millisecond)
		}
		cur, _ := runner.GetThread(ctx, machine, td.ID)
		t.Fatalf("timed out waiting for idle with %d turns; status=%q turns=%d", wantTurns, cur.Status, len(cur.Turns))
		return cur
	}

	afterSteer := waitIdle(2)
	if !strings.Contains(afterSteer.Turns[1].AssistantMD, "STEERED=CHANGE_DIRECTION") {
		t.Fatalf("expected steered reply on Turn 2, got Turn 1=%q Turn 2=%q",
			afterSteer.Turns[0].AssistantMD, afterSteer.Turns[1].AssistantMD)
	}
	// ContextTokens must include inputTokens(120) + cachedReadTokens(300) + cachedWriteTokens(80) = 500.
	if afterSteer.ContextTokens != 500 {
		t.Fatalf("expected ContextTokens=500 (including cachedWriteTokens), got %d", afterSteer.ContextTokens)
	}
	pidPrefix := strings.SplitN(afterSteer.Turns[1].AssistantMD, " ", 2)[0]

	// Now test the promptRequired race: Turn 3 starts, Steer hits promptRequired,
	// Workspace must cleanly fall back and execute FALLBACK_NOW on Turn 4 on the same PID.
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "RACE_PROMPT_REQUIRED", Mode: "send"}); err != nil {
		t.Fatalf("SendMessage Turn 3: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := runner.GetThread(ctx, machine, td.ID)
		if len(cur.Turns) == 3 && len(cur.Turns[2].Steps) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "FALLBACK_NOW", Mode: "steer"}); err != nil {
		t.Fatalf("SendMessage promptRequired steer: %v", err)
	}
	afterFallback := waitIdle(4)
	if !strings.Contains(afterFallback.Turns[3].AssistantMD, pidPrefix+" NORMAL=FALLBACK_NOW") {
		t.Fatalf("expected promptRequired fallback to deliver FALLBACK_NOW on Turn 4 with %s, got %q",
			pidPrefix, afterFallback.Turns[3].AssistantMD)
	}
}

// TestOpenCodeACPChildSubagentStreamingRetryAndErrors verifies DECISIONS I-2649:
//  1. opencode/session/child_update notifications attach child tool calls as
//     nested Substeps under the parent subagent step without leaking child
//     markdown into the parent reply.
//  2. OpenCode's native `subagent` tool completes as Status=="ok" with Output
//     populated (never stuck "running" like the agy hydrator path).
//  3. `session_info_update` with `_meta["opencode/retry"]` updates and clears
//     the live StatusLine.
//  4. `formatACPErrorForAgent(AgentOpenCode, ...)` reports OpenCode auth errors
//     without blaming Antigravity CLI.
func TestOpenCodeACPChildSubagentStreamingRetryAndErrors(t *testing.T) {
	script := `#!/usr/bin/env python3
import json, os, sys, threading, time

if len(sys.argv) < 2 or sys.argv[1] != "acp":
    sys.exit(2)

sid = "ses-oc-child-test"
child_sid = "ses-oc-child-1"
nested_sid = "ses-oc-child-2"

def send(obj):
    print(json.dumps(obj), flush=True)

def run_prompt(req_id):
    # 1. Emit provider retry backoff, then clear it.
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
        "sessionUpdate": "session_info_update",
        "_meta": {"opencode/retry": {"attempt": 2, "nextRetryAt": "2026-12-22T15:00:00Z"}}
    }}})
    time.sleep(0.06)
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
        "sessionUpdate": "session_info_update",
        "_meta": {"opencode/retry": None}
    }}})

    # 2. Parent invokes OpenCode's native 'subagent' tool using OpenCode's real
    # two-frame sequence: Frame 1 (St) has name="subagent", kind="think", rawInput={};
    # Frame 2 (Lt) omits name and sends kind="think" + populated rawInput!
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
        "sessionUpdate": "tool_call", "toolCallId": "tc-sub-1",
        "name": "subagent", "kind": "think", "status": "pending",
        "rawInput": {}
    }}})
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
        "sessionUpdate": "tool_call_update", "toolCallId": "tc-sub-1",
        "kind": "think", "status": "in_progress",
        "rawInput": {"description": "Audit auth routes", "role": "reviewer"}
    }}})

    # 3. Child session lifecycle + nested tool call + child assistant text (must NOT leak to parent!).
    send({"jsonrpc": "2.0", "method": "opencode/session/child_update", "params": {
        "rootSessionId": sid, "childSessionId": child_sid, "parentSessionId": sid,
        "depth": 1, "title": "Audit auth routes", "type": "status", "status": "running"
    }})
    send({"jsonrpc": "2.0", "method": "opencode/session/child_update", "params": {
        "rootSessionId": sid, "childSessionId": child_sid, "parentSessionId": sid,
        "depth": 1, "title": "Audit auth routes", "type": "update",
        "update": {
            "sessionUpdate": "tool_call", "toolCallId": f"{child_sid}:tc-read-1",
            "name": "read", "kind": "read", "status": "pending",
            "rawInput": {"path": "internal/auth.go"}
        }
    }})
    send({"jsonrpc": "2.0", "method": "opencode/session/child_update", "params": {
        "rootSessionId": sid, "childSessionId": child_sid, "parentSessionId": sid,
        "depth": 1, "title": "Audit auth routes", "type": "update",
        "update": {
            "sessionUpdate": "tool_call_update", "toolCallId": f"{child_sid}:tc-read-1",
            "status": "completed", "rawOutput": {"output": "package auth"}
        }
    }})
    # Depth-2 nested child tool call should fold cleanly under depth-1 subagent step.
    send({"jsonrpc": "2.0", "method": "opencode/session/child_update", "params": {
        "rootSessionId": sid, "childSessionId": nested_sid, "parentSessionId": child_sid,
        "depth": 2, "title": "Nested check", "type": "update",
        "update": {
            "sessionUpdate": "tool_call", "toolCallId": f"{nested_sid}:tc-grep-1",
            "name": "grep", "kind": "search", "status": "completed",
            "rawInput": {"pattern": "JWT"}
        }
    }})
    send({"jsonrpc": "2.0", "method": "opencode/session/child_update", "params": {
        "rootSessionId": sid, "childSessionId": child_sid, "parentSessionId": sid,
        "depth": 1, "title": "Audit auth routes", "type": "update",
        "update": {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "CHILD_PRIVATE_SUMMARY"}
        }
    }})
    send({"jsonrpc": "2.0", "method": "opencode/session/child_update", "params": {
        "rootSessionId": sid, "childSessionId": child_sid, "parentSessionId": sid,
        "depth": 1, "title": "Audit auth routes", "type": "status", "status": "completed"
    }})

    # 4. Parent completes 'subagent' tool + writes its own clean final answer.
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
        "sessionUpdate": "tool_call_update", "toolCallId": "tc-sub-1",
        "status": "completed",
        "rawOutput": {"metadata": {"sessionId": child_sid}}
    }}})
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
        "sessionUpdate": "agent_message_chunk",
        "content": {"type": "text", "text": "PARENT_FINAL_ANSWER"}
    }}})
    send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    mid = msg.get("id")
    method = msg.get("method")
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": mid, "result": {
            "protocolVersion": 1,
            "agentCapabilities": {
                "loadSession": True,
                "_meta": {"opencode/child-session-updates": True}
            },
            "_meta": {"steering": {"supported": True}}
        }})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid, "configOptions": []}})
    elif method in ("session/set_mode", "session/set_config_option", "session/close"):
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif method == "session/prompt":
        threading.Thread(target=run_prompt, args=(mid,), daemon=True).start()
`
	installFakeOpenCodeACP(t, script)

	repoDir := t.TempDir()
	homeDir := t.TempDir()
	broker := NewEventBroker()
	evCh, unsub := broker.Subscribe()
	defer unsub()

	fleet := NewFleetManager(repoDir, homeDir, false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(homeDir), broker, false)
	t.Cleanup(runner.Close)

	ctx := context.Background()
	machine := fleet.LocalSlug()

	td, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:      "OpenCode Subagent Test",
		Agent:      AgentOpenCode,
		AccessMode: AccessFull,
		Worktree:   repoDir,
		Prompt:     "Review auth routes with a subagent",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	sawRetryStatus := false
	deadline := time.Now().Add(6 * time.Second)
	var final ThreadDetail
	for time.Now().Before(deadline) {
		for {
			select {
			case ev := <-evCh:
				if ev.Type == "thread.updated" {
					if raw, err := json.Marshal(ev.Payload); err == nil && strings.Contains(string(raw), "Retrying (attempt 2)") {
						sawRetryStatus = true
					}
				}
			default:
				goto checkDone
			}
		}
	checkDone:
		cur, err := runner.GetThread(ctx, machine, td.ID)
		if err == nil && cur.Status == "idle" && len(cur.Turns) == 1 {
			final = cur
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final.ID == "" {
		t.Fatal("timed out waiting for OpenCode turn to finish")
	}
	if !sawRetryStatus {
		t.Errorf("expected thread.patch with Retrying (attempt 2) status line from opencode/retry")
	}

	turn := final.Turns[0]
	if strings.Contains(turn.AssistantMD, "CHILD_PRIVATE_SUMMARY") {
		t.Fatalf("child subagent text leaked into parent AssistantMD: %q", turn.AssistantMD)
	}
	if !strings.Contains(turn.AssistantMD, "PARENT_FINAL_ANSWER") {
		t.Fatalf("expected PARENT_FINAL_ANSWER in AssistantMD, got %q", turn.AssistantMD)
	}

	var subStep *ToolStep
	for i := range turn.Steps {
		if turn.Steps[i].Kind == "subagent" {
			subStep = &turn.Steps[i]
			break
		}
	}
	if subStep == nil {
		t.Fatalf("expected a Kind=subagent step in turn.Steps, got %+v", turn.Steps)
	}
	if subStep.Status != "ok" || subStep.SubagentStatus != "ok" {
		t.Fatalf("expected OpenCode subagent step to finish ok (not stuck running), got status=%q subagentStatus=%q",
			subStep.Status, subStep.SubagentStatus)
	}
	if !strings.Contains(subStep.Output, "CHILD_PRIVATE_SUMMARY") {
		t.Fatalf("expected subagent step Output to capture CHILD_PRIVATE_SUMMARY, got %q", subStep.Output)
	}
	if len(subStep.Substeps) < 2 {
		t.Fatalf("expected depth-1 Read and depth-2 Grep folded into subagent Substeps, got %+v", subStep.Substeps)
	}

	// Verify OpenCode auth error message never blames Antigravity CLI.
	authMsg := formatACPErrorForAgent(AgentOpenCode, "", &acpRPCError{Code: -32000, Message: "Authentication required"})
	if strings.Contains(strings.ToLower(authMsg), "antigravity") || !strings.Contains(authMsg, "opencode auth login") {
		t.Fatalf("unexpected OpenCode auth error message: %q", authMsg)
	}
}
