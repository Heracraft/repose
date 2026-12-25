package workspace

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestYOLODefaultsAcrossCreateApproveTriggerAndTranscript(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	repo := t.TempDir()
	home := t.TempDir()
	fleet := NewFleetManager(repo, "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(home)
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	runner.simulateLocal = true
	runner.streamStepDelay = 2 * time.Millisecond
	defer runner.Close()

	local := fleet.LocalSlug()

	// 1. CreateThread defaults to YOLO (AccessFull).
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if td.AccessMode != AccessFull {
		t.Fatalf("expected default AccessMode=full (YOLO), got %q", td.AccessMode)
	}

	// 2. ApprovePlan with no explicit NextAccessMode transitions to YOLO.
	planTD, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentCodex,
		AccessMode: AccessPlan,
		Prompt:     "Draft rollout plan",
	})
	if err != nil {
		t.Fatalf("CreateThread plan: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := runner.GetThread(context.Background(), local, planTD.ID)
		if cur.Status == "idle" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	afterApprove, err := runner.SendMessage(context.Background(), local, planTD.ID, SendMessageRequest{
		Text:        "Proceed with plan",
		Mode:        "send",
		ApprovePlan: true,
	})
	if err != nil {
		t.Fatalf("SendMessage approve_plan: %v", err)
	}
	if afterApprove.AccessMode != AccessFull {
		t.Fatalf("expected plan approval default AccessMode=full, got %q", afterApprove.AccessMode)
	}
	if afterApprove.Turns[1].SystemNote != "Plan approved · Switched to YOLO" {
		t.Fatalf("unexpected plan approve system note: %q", afterApprove.Turns[1].SystemNote)
	}

	// 3. FireTrigger spawns thread in YOLO.
	trig, err := gov.CreateTrigger(local, "nightly-check", "0 3 * * *", string(AgentClaude), "Run checks")
	if err != nil {
		t.Fatalf("CreateTrigger: %v", err)
	}
	fired, err := runner.FireTrigger(context.Background(), local, trig.ID, FireTriggerRequest{})
	if err != nil {
		t.Fatalf("FireTrigger: %v", err)
	}
	trigTD, err := runner.GetThread(context.Background(), local, fired.ThreadID)
	if err != nil {
		t.Fatalf("GetThread trigger: %v", err)
	}
	if trigTD.AccessMode != AccessFull {
		t.Fatalf("expected trigger thread AccessMode=full, got %q", trigTD.AccessMode)
	}
}

func TestTrueYOLOFlagsAcrossAllSixCLIs(t *testing.T) {
	cases := []struct {
		agent   AgentKind
		wantArg string
		wantEnv string
		planArg string
	}{
		{AgentClaude, "--allow-dangerously-skip-permissions", "", "--permission-mode plan"},
		{AgentAgy, "--dangerously-skip-permissions", "", "--mode plan"},
		{AgentCodex, "--dangerously-bypass-approvals-and-sandbox", "", `sandbox_mode="read-only"`},
		{AgentGemini, "--approval-mode yolo", "", "--approval-mode plan"},
		{AgentOpenCode, "--auto", `OPENCODE_PERMISSION={"*":"allow"}`, "--agent plan"},
		{AgentPi, "--approve", "", "--tools read,grep,find,ls"},
	}
	for _, tc := range cases {
		t.Run(string(tc.agent)+"_yolo", func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{
				Agent:      tc.agent,
				AccessMode: AccessFull,
				Prompt:     "Run tests",
			})
			joined := strings.Join(inv.Args, " ")
			if !strings.Contains(joined, tc.wantArg) {
				t.Fatalf("%s YOLO missing %q in args: %#v", tc.agent, tc.wantArg, inv.Args)
			}
			if tc.agent == AgentClaude && !strings.Contains(joined, "--permission-mode bypassPermissions") {
				t.Fatalf("claude YOLO missing bypassPermissions: %#v", inv.Args)
			}
			if tc.wantEnv != "" {
				found := false
				for _, kv := range inv.Env {
					if kv == tc.wantEnv {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("%s YOLO missing env %q: %#v", tc.agent, tc.wantEnv, inv.Env)
				}
			}
		})
		t.Run(string(tc.agent)+"_plan", func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{
				Agent:      tc.agent,
				AccessMode: AccessPlan,
				Prompt:     "Draft plan",
			})
			joined := strings.Join(inv.Args, " ")
			if !strings.Contains(joined, tc.planArg) {
				t.Fatalf("%s plan missing %q in args: %#v", tc.agent, tc.planArg, inv.Args)
			}
		})
	}
}

func TestLiveModeSwitchAllSixHarnesses(t *testing.T) {
	waitForPendingToolApproval := func(t *testing.T, r *ThreadRunner, machine, threadID string) PendingApproval {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			td, err := r.GetThread(context.Background(), machine, threadID)
			if err == nil {
				for _, a := range td.PendingApprovals {
					if a.Kind == "tool_exec" && a.Status == "pending" {
						return a
					}
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for pending tool_exec approval on thread %s", threadID)
		return PendingApproval{}
	}

	waitThreadIdle := func(t *testing.T, r *ThreadRunner, machine, threadID string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			td, err := r.GetThread(context.Background(), machine, threadID)
			if err == nil && td.Status != "working" && td.Status != "needs_you" {
				return td
			}
			time.Sleep(15 * time.Millisecond)
		}
		td, _ := r.GetThread(context.Background(), machine, threadID)
		t.Fatalf("timed out waiting for thread %s idle (status=%q)", threadID, td.Status)
		return ThreadDetail{}
	}

	// 1. CLAUDE: Ask first -> YOLO mid-turn auto-approves pending can_use_tool AND sends set_permission_mode!
	t.Run("claude_live_bidirectional", func(t *testing.T) {
		binDir := t.TempDir()
		stdinLog := filepath.Join(t.TempDir(), "claude-stdin.jsonl")
		script := `#!/usr/bin/env python3
import json, sys
log = open(` + jsonQuote(stdinLog) + `, "a", buffering=1)
# Read initial user prompt
first = sys.stdin.readline()
log.write(first)
print(json.dumps({"type":"system","subtype":"init","session_id":"cl-live-1"}), flush=True)
# Emit can_use_tool control request while in Ask first
print(json.dumps({"type":"control_request","request_id":"cr-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"echo hi"},"description":"Run echo"}}), flush=True)
saw_allow = False
saw_set_bypass = False
for line in sys.stdin:
    log.write(line)
    msg = json.loads(line)
    if msg.get("type") == "control_response" and msg.get("response", {}).get("request_id") == "cr-1":
        if msg["response"]["response"]["behavior"] == "allow":
            saw_allow = True
    if msg.get("type") == "control_request" and msg.get("request", {}).get("subtype") == "set_permission_mode":
        mode = msg["request"].get("mode")
        print(json.dumps({"type":"control_response","response":{"subtype":"success","request_id":msg["request_id"],"response":{"mode":mode}}}), flush=True)
        if mode == "bypassPermissions":
            saw_set_bypass = True
    if saw_allow and saw_set_bypass:
        break
print(json.dumps({"type":"assistant","session_id":"cl-live-1","message":{"id":"m1","model":"claude-opus-5-5","content":[{"type":"text","text":"CLAUDE_LIVE_OK"}]}}), flush=True)
print(json.dumps({"type":"result","session_id":"cl-live-1","result":"CLAUDE_LIVE_OK"}), flush=True)
`
		if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
		defer srv.Close()
		local := srv.fleet.LocalSlug()

		td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:      AgentClaude,
			AccessMode: AccessSupervised,
			Prompt:     "Run echo",
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = waitForPendingToolApproval(t, srv.runner, local, td.ID)

		// Flip Ask first -> YOLO mid-turn via UpdateThread!
		yolo := AccessFull
		if _, err := srv.runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{AccessMode: &yolo}); err != nil {
			t.Fatal(err)
		}

		done := waitThreadIdle(t, srv.runner, local, td.ID)
		if !strings.Contains(done.Turns[0].AssistantMD, "CLAUDE_LIVE_OK") {
			t.Fatalf("expected CLAUDE_LIVE_OK, got %q (status=%q)", done.Turns[0].AssistantMD, done.Status)
		}
		raw, _ := os.ReadFile(stdinLog)
		if !strings.Contains(string(raw), `"set_permission_mode"`) || !strings.Contains(string(raw), `"bypassPermissions"`) {
			t.Fatalf("expected live set_permission_mode bypassPermissions on claude stdin, got:\n%s", string(raw))
		}
	})

	// 2. AGY, GEMINI, OPENCODE: shared ACP live bidirectional switching!
	acpStubScript := func(agent AgentKind, argsLog, rpcLog string) string {
		return `#!/usr/bin/env python3
import json, os, sys
if os.environ.get("OPENCODE_CONFIG_CONTENT"):  # what the real one does with the access gate
    for entry in json.loads(os.environ["OPENCODE_CONFIG_CONTENT"])["plugins"]:
        open(entry["options"]["modeFile"] + ".ready", "w").close()
open(` + jsonQuote(argsLog) + `, "a").write(" ".join(sys.argv[1:]) + "\n")
rlog = open(` + jsonQuote(rpcLog) + `, "a", buffering=1)
in_prompt = False
prompt_id = None
saw_perm_allow = False
saw_mode_switch = False
for line in sys.stdin:
    rlog.write(line)
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif method == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"acp-sess-1","configOptions":[{"id":"mode","currentValue":"default","options":[{"value":"default","name":"Default"},{"value":"auto","name":"Auto"},{"value":"plan","name":"Plan"}]}]}}), flush=True)
    elif method in ("session/set_config_option", "session/set_mode", "session/set_model"):
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{}}), flush=True)
        if in_prompt and method in ("session/set_config_option", "session/set_mode"):
            saw_mode_switch = True
            if saw_perm_allow:
                print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"acp-sess-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ACP_LIVE_OK"}}}}), flush=True)
                print(json.dumps({"jsonrpc":"2.0","id":prompt_id,"result":{"stopReason":"end_turn"}}), flush=True)
                in_prompt = False
    elif method == "session/prompt":
        in_prompt = True
        prompt_id = mid
        # Request tool permission mid-turn
        print(json.dumps({"jsonrpc":"2.0","id":"perm-1","method":"session/request_permission","params":{"sessionId":"acp-sess-1","toolCall":{"toolCallId":"tc-1","name":"run_command","args":{"CommandLine":"ls"}},"options":[{"optionId":"allow_once","name":"Allow once","kind":"allow_once"},{"optionId":"reject_once","name":"Deny","kind":"reject_once"}]}}), flush=True)
    elif mid == "perm-1" and "result" in msg:
        if msg["result"].get("outcome", {}).get("optionId") == "allow_once":
            saw_perm_allow = True
            if saw_mode_switch:
                print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"acp-sess-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ACP_LIVE_OK"}}}}), flush=True)
                print(json.dumps({"jsonrpc":"2.0","id":prompt_id,"result":{"stopReason":"end_turn"}}), flush=True)
                in_prompt = False
`
	}

	for _, tc := range []struct {
		agent        AgentKind
		bin          string
		wantSwitchTo string
	}{
		{AgentAgy, "agy", `"value":"auto"`},
		{AgentGemini, "gemini", `"modeId":"yolo"`},
		{AgentOpenCode, "opencode", `"modeId":"build"`},
	} {
		t.Run(string(tc.agent)+"_acp_live_switch", func(t *testing.T) {
			binDir := t.TempDir()
			argsLog := filepath.Join(t.TempDir(), tc.bin+"-args.log")
			rpcLog := filepath.Join(t.TempDir(), tc.bin+"-rpc.jsonl")
			if err := os.WriteFile(filepath.Join(binDir, tc.bin), []byte(acpStubScript(tc.agent, argsLog, rpcLog)), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

			srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
			defer srv.Close()
			local := srv.fleet.LocalSlug()

			td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
				Agent:      tc.agent,
				AccessMode: AccessSupervised,
				Prompt:     "List files",
			})
			if err != nil {
				t.Fatal(err)
			}
			_ = waitForPendingToolApproval(t, srv.runner, local, td.ID)

			yolo := AccessFull
			if _, err := srv.runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{AccessMode: &yolo}); err != nil {
				t.Fatal(err)
			}

			done := waitThreadIdle(t, srv.runner, local, td.ID)
			if !strings.Contains(done.Turns[0].AssistantMD, "ACP_LIVE_OK") {
				t.Fatalf("%s expected ACP_LIVE_OK, got %q (status=%q)", tc.agent, done.Turns[0].AssistantMD, done.Status)
			}
			rawRPC, _ := os.ReadFile(rpcLog)
			if !strings.Contains(string(rawRPC), tc.wantSwitchTo) {
				t.Fatalf("%s expected live mode RPC containing %s, got:\n%s", tc.agent, tc.wantSwitchTo, string(rawRPC))
			}

			// Verify agy YOLO turn spawns agy acp with --dangerously-skip-permissions.
			if tc.agent == AgentAgy {
				if _, err := srv.runner.agyACP.ensureProcess(context.Background(), filepath.Join(binDir, "agy"), false); err != nil {
					t.Fatalf("agy yolo process: %v", err)
				}
				rawArgs, _ := os.ReadFile(argsLog)
				if !strings.Contains(string(rawArgs), "--dangerously-skip-permissions") {
					t.Fatalf("expected agy YOLO ACP server args to include --dangerously-skip-permissions, got:\n%s", string(rawArgs))
				}
			}
		})
	}

	// 3. CODEX app-server: Ask first -> YOLO auto-approves, then YOLO -> Plan declines!
	t.Run("codex_app_server_live_bidirectional", func(t *testing.T) {
		binDir := t.TempDir()
		script := `#!/usr/bin/env python3
import json, sys
for line in sys.stdin:
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"userAgent":"fake"}}), flush=True)
    elif method == "config/read":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"config":{}}}), flush=True)
    elif method == "thread/start":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"thread":{"id":"cx-thr-1"}}}), flush=True)
    elif method == "turn/start":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"turn":{"id":"cx-turn-1"}}}), flush=True)
        # First command request while in Ask first -> waits for live flip to YOLO
        print(json.dumps({"jsonrpc":"2.0","id":"apr-1","method":"item/commandExecution/requestApproval","params":{"threadId":"cx-thr-1","turnId":"cx-turn-1","itemId":"it-1","command":"echo step1"}}), flush=True)
    elif mid == "apr-1" and "result" in msg:
        if msg["result"].get("decision") == "accept":
            # Second command request while already in YOLO -> auto-accepts immediately!
            print(json.dumps({"jsonrpc":"2.0","id":"apr-2","method":"item/commandExecution/requestApproval","params":{"threadId":"cx-thr-1","turnId":"cx-turn-1","itemId":"it-2","command":"echo step2"}}), flush=True)
    elif mid == "apr-2" and "result" in msg:
        if msg["result"].get("decision") == "accept":
            print(json.dumps({"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"cx-thr-1","turnId":"cx-turn-1","itemId":"am-1","delta":"CODEX_APP_LIVE_OK"}}), flush=True)
            print(json.dumps({"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"cx-thr-1","turn":{"id":"cx-turn-1","status":"completed"}}}), flush=True)
`
		if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
		defer srv.Close()
		local := srv.fleet.LocalSlug()

		td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:      AgentCodex,
			AccessMode: AccessSupervised,
			Prompt:     "Run two commands",
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = waitForPendingToolApproval(t, srv.runner, local, td.ID)

		// Flip Ask first -> YOLO mid-turn: apr-1 auto-approves AND apr-2 auto-approves with zero card!
		yolo := AccessFull
		if _, err := srv.runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{AccessMode: &yolo}); err != nil {
			t.Fatal(err)
		}
		done := waitThreadIdle(t, srv.runner, local, td.ID)
		if !strings.Contains(done.Turns[0].AssistantMD, "CODEX_APP_LIVE_OK") {
			t.Fatalf("expected CODEX_APP_LIVE_OK, got %q (status=%q)", done.Turns[0].AssistantMD, done.Status)
		}

		// Also verify sink live YOLO -> Plan switch returns decline immediately.
		plan := AccessPlan
		if _, err := srv.runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{AccessMode: &plan}); err != nil {
			t.Fatal(err)
		}
		sink := &codexTurnSink{
			ctx:      context.Background(),
			runner:   srv.runner,
			machine:  local,
			threadID: td.ID,
			turnID:   "turn-plan",
			access:   AccessFull,
		}
		dec := sink.handleApprovalRequest("r-plan", "item/commandExecution/requestApproval", json.RawMessage(`{"command":"rm -rf foo"}`))
		if dec["decision"] != "decline" {
			t.Fatalf("expected live YOLO->Plan codex decision=decline, got %+v", dec)
		}
	})

	// 4. PI RPC: live REPOSE_WORKSPACE_MODE_FILE updates + extension_ui_request Ask first -> YOLO!
	t.Run("pi_rpc_live_bidirectional", func(t *testing.T) {
		binDir := t.TempDir()
		script := `#!/usr/bin/env python3
import json, os, sys
mode_file = os.environ.get("REPOSE_WORKSPACE_MODE_FILE", "")
for line in sys.stdin:
    msg = json.loads(line)
    t = msg.get("type")
    if t == "get_state":
        print(json.dumps({"id":msg.get("id"),"type":"response","command":"get_state","success":True,"data":{"sessionId":"pi-rpc-1"}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id":msg.get("id"),"type":"response","command":"prompt","success":True,"data":{"disposition":"started"}}), flush=True)
        # Emit tool approval dialog while in Ask first
        print(json.dumps({"type":"extension_ui_request","id":"ui-1","method":"confirm","title":"repose:tool_approval","message":json.dumps({"tool":"bash","input":{"command":"echo pi"}})}), flush=True)
    elif t == "extension_ui_response" and msg.get("id") == "ui-1":
        if msg.get("confirmed") is True:
            cur_mode = open(mode_file).read().strip() if mode_file and os.path.exists(mode_file) else ""
            print(json.dumps({"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"PI_RPC_LIVE_OK:" + cur_mode}}), flush=True)
            print(json.dumps({"type":"agent_settled","aborted":False}), flush=True)
            break
`
		if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
		defer srv.Close()
		local := srv.fleet.LocalSlug()

		td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:      AgentPi,
			AccessMode: AccessSupervised,
			Prompt:     "Run echo pi",
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = waitForPendingToolApproval(t, srv.runner, local, td.ID)

		yolo := AccessFull
		if _, err := srv.runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{AccessMode: &yolo}); err != nil {
			t.Fatal(err)
		}
		done := waitThreadIdle(t, srv.runner, local, td.ID)
		if !strings.Contains(done.Turns[0].AssistantMD, "PI_RPC_LIVE_OK:full") {
			t.Fatalf("expected PI_RPC_LIVE_OK:full, got %q (status=%q)", done.Turns[0].AssistantMD, done.Status)
		}
	})

	// 5. Connector grants are NEVER auto-approved when switching a thread to YOLO.
	t.Run("connector_grant_never_auto_approved_by_yolo", func(t *testing.T) {
		srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir()})
		defer srv.Close()
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		local := srv.fleet.LocalSlug()

		td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:      AgentClaude,
			AccessMode: AccessSupervised,
		})
		if err != nil {
			t.Fatal(err)
		}
		srv.gov.mu.Lock()
		st := srv.gov.machines[local]
		if st == nil {
			st = &machineGovState{}
			srv.gov.machines[local] = st
		}
		st.approvals = append(st.approvals, PendingApproval{
			ID:        "apr-conn-1",
			Machine:   local,
			ThreadID:  td.ID,
			Kind:      "connector_grant",
			Connector: "aws",
			Scope:     "s3:read",
			Status:    "pending",
		})
		srv.gov.mu.Unlock()

		yolo := AccessFull
		if _, err := srv.runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{AccessMode: &yolo}); err != nil {
			t.Fatal(err)
		}
		after, err := srv.runner.GetThread(context.Background(), local, td.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(after.PendingApprovals) != 1 || after.PendingApprovals[0].Status != "pending" {
			t.Fatalf("connector_grant must stay pending after YOLO switch, got %+v", after.PendingApprovals)
		}
	})
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
