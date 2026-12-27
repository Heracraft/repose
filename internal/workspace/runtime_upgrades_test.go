package workspace

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStructuredAgentCommandAllSixCLIs(t *testing.T) {
	tmpDir := t.TempDir()
	imgPath := filepath.Join(tmpDir, "screen.png")
	// Minimal PNG header bytes so base64 encoding works deterministically.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	imgAtt := AttachmentRef{
		ID:      "att-1",
		Name:    "screen.png",
		Path:    imgPath,
		MIME:    "image/png",
		Size:    int64(len(pngBytes)),
		IsImage: true,
	}
	txtAtt := AttachmentRef{
		ID:   "att-2",
		Name: "notes.txt",
		Path: filepath.Join(tmpDir, "notes.txt"),
		MIME: "text/plain",
	}

	t.Run("claude supervised with effort, resume, fork, and base64 image stdin", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentClaude,
			Model:       "claude-opus-5-5",
			Effort:      EffortMax,
			AccessMode:  AccessSupervised,
			SessionID:   "sess-123",
			ForkSession: true,
			Prompt:      "Inspect screenshot",
			Attachments: []AttachmentRef{imgAtt, txtAtt},
		})
		if inv.Bin != "claude" || inv.Protocol != "claude" || !inv.KeepStdinOpen {
			t.Fatalf("unexpected claude invocation metadata: %+v", inv)
		}
		wantArgs := []string{
			"-p",
			"--input-format", "stream-json",
			"--output-format", "stream-json", "--replay-user-messages",
			"--verbose",
			"--model", "claude-opus-5-5",
			"--effort", "max",
			"--resume", "sess-123",
			"--fork-session",
			"--allow-dangerously-skip-permissions",
			"--permission-prompt-tool", "stdio",
			"--permission-mode", "default",
			"--settings", claudeAskSettings("", ""),
		}
		if !reflect.DeepEqual(inv.Args, wantArgs) {
			t.Fatalf("claude args mismatch:\n got=%#v\nwant=%#v", inv.Args, wantArgs)
		}

		var env struct {
			Type    string `json:"type"`
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Type   string `json:"type"`
					Text   string `json:"text"`
					Source *struct {
						Type      string `json:"type"`
						MediaType string `json:"media_type"`
						Data      string `json:"data"`
					} `json:"source"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(inv.StdinPayload, &env); err != nil {
			t.Fatalf("invalid claude stdin JSON: %v (%s)", err, string(inv.StdinPayload))
		}
		if env.Type != "user" || env.Message.Role != "user" || len(env.Message.Content) != 2 {
			t.Fatalf("unexpected stdin message shape: %+v", env)
		}
		if env.Message.Content[0].Type != "text" || !strings.Contains(env.Message.Content[0].Text, txtAtt.Path) {
			t.Fatalf("expected text block with non-image attachment path, got %+v", env.Message.Content[0])
		}
		imgBlk := env.Message.Content[1]
		if imgBlk.Type != "image" || imgBlk.Source == nil || imgBlk.Source.MediaType != "image/png" || imgBlk.Source.Data != base64.StdEncoding.EncodeToString(pngBytes) {
			t.Fatalf("unexpected base64 image block: %+v", imgBlk)
		}
	})

	t.Run("codex resume with json, effort, and -i image", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentCodex,
			Model:       "gpt-6.2-sol",
			Effort:      EffortHigh,
			AccessMode:  AccessFull,
			SessionID:   "thread-99",
			Prompt:      "Fix bug",
			Attachments: []AttachmentRef{imgAtt},
		})
		wantArgs := []string{
			"exec", "resume", "--json",
			"-m", "gpt-6.2-sol",
			"-c", "model_reasoning_effort=high",
			"--dangerously-bypass-approvals-and-sandbox",
			"-i", imgPath,
			"--", "thread-99", "Fix bug",
		}
		if inv.Bin != "codex" || !reflect.DeepEqual(inv.Args, wantArgs) {
			t.Fatalf("codex args mismatch:\n got=%#v\nwant=%#v", inv.Args, wantArgs)
		}
	})

	t.Run("agy stream-json omits conflicting effort, maps xhigh, and uses skip-permissions for full", func(t *testing.T) {
		// Effort-suffixed model must NOT pass --effort (agy 1.5.20 exits 1 on conflict).
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentAgy,
			Model:       "gemini-4-neon-high",
			Effort:      EffortHigh,
			AccessMode:  AccessPlan,
			SessionID:   "conv-77",
			Prompt:      "Review layout",
			Attachments: []AttachmentRef{imgAtt},
		})
		if inv.Bin != "agy" || inv.Protocol != "agy" {
			t.Fatalf("unexpected agy bin/protocol: %+v", inv)
		}
		joined := strings.Join(inv.Args, " ")
		if strings.Contains(joined, "--disable-slash-commands") {
			t.Fatalf("agy --mode plan must not pass --disable-slash-commands (agy 1.5.20 ignores --mode plan when set): %#v", inv.Args)
		}
		if strings.Contains(joined, "--effort") {
			t.Fatalf("agy effort-suffixed model must not pass --effort: %#v", inv.Args)
		}
		for _, want := range []string{"--output-format stream-json", "--model gemini-4-neon-high", "--mode plan", "--resume conv-77", "-p=Attached files:"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("agy args missing %q: %#v", want, inv.Args)
			}
		}

		// Orchestrator model must NOT pass --effort, and AccessFull passes --dangerously-skip-permissions.
		orch := buildStructuredAgentCommand(cliRunSpec{
			Agent:      AgentAgy,
			Model:      "gemini-pro-orchestrator",
			Effort:     EffortMax,
			AccessMode: AccessFull,
			Prompt:     "Run checks",
		})
		orchJoined := strings.Join(orch.Args, " ")
		if strings.Contains(orchJoined, "--effort") {
			t.Fatalf("agy orchestrator model must not pass --effort: %#v", orch.Args)
		}
		if !strings.Contains(orchJoined, "--dangerously-skip-permissions") {
			t.Fatalf("agy AccessFull must pass --dangerously-skip-permissions: %#v", orch.Args)
		}

		// Bare family model maps EffortXHigh and legacy EffortMax -> --effort xhigh.
		bareXHigh := buildStructuredAgentCommand(cliRunSpec{
			Agent:  AgentAgy,
			Model:  "gemini-4-neon",
			Effort: EffortXHigh,
			Prompt: "Hi",
		})
		if !strings.Contains(strings.Join(bareXHigh.Args, " "), "--effort xhigh") {
			t.Fatalf("agy bare model EffortXHigh must pass --effort xhigh: %#v", bareXHigh.Args)
		}
		bare := buildStructuredAgentCommand(cliRunSpec{
			Agent:  AgentAgy,
			Model:  "gemini-4-neon",
			Effort: EffortMax,
			Prompt: "Hi",
		})
		if !strings.Contains(strings.Join(bare.Args, " "), "--effort xhigh") {
			t.Fatalf("agy bare model EffortMax must pass --effort xhigh: %#v", bare.Args)
		}

		// Effort-suffixed model with a DIFFERENT explicit effort (e.g. delegate_task
		// inheriting gemini-4-neon-high with effort="low") strips the suffix and passes --effort.
		overridden := buildStructuredAgentCommand(cliRunSpec{
			Agent:  AgentAgy,
			Model:  "gemini-4-neon-high",
			Effort: EffortLow,
			Prompt: "Read files",
		})
		overriddenJoined := strings.Join(overridden.Args, " ")
		if !strings.Contains(overriddenJoined, "--model gemini-4-neon --effort low") {
			t.Fatalf("agy overridden effort must strip embedded suffix and pass --effort: %#v", overridden.Args)
		}
	})

	t.Run("gemini stream-json with resume and @attachment + derived include-directories", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentGemini,
			Model:       "gemini-2.5-pro",
			SessionID:   "gem-55",
			AccessMode:  AccessFull,
			Prompt:      "Check UI",
			Attachments: []AttachmentRef{imgAtt},
		})
		wantPrefix := []string{"-o", "stream-json", "-m", "gemini-2.5-pro", "--resume", "gem-55", "--approval-mode", "yolo", "--include-directories", tmpDir}
		if inv.Bin != "gemini" || len(inv.Args) != len(wantPrefix)+1 || !reflect.DeepEqual(inv.Args[:len(wantPrefix)], wantPrefix) {
			t.Fatalf("gemini args mismatch:\n got=%#v\nwantPrefix=%#v", inv.Args, wantPrefix)
		}
		lastArg := inv.Args[len(inv.Args)-1]
		if !strings.HasPrefix(lastArg, "-p=") || !strings.Contains(lastArg, "@"+imgPath) {
			t.Fatalf("gemini prompt missing -p= or @path: %q", lastArg)
		}
	})

	t.Run("opencode json with thinking, resume, and -f attachments", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentOpenCode,
			Model:       "anthropic/claude-opus-5-5",
			SessionID:   "ses_abc",
			Prompt:      "Explain diff",
			Attachments: []AttachmentRef{imgAtt},
		})
		wantArgs := []string{"run", "--format", "json", "--thinking", "-m", "anthropic/claude-opus-5-5", "-s", "ses_abc", "-f", imgPath, "--", "Explain diff"}
		if inv.Bin != "opencode" || !reflect.DeepEqual(inv.Args, wantArgs) {
			t.Fatalf("opencode args mismatch:\n got=%#v\nwant=%#v", inv.Args, wantArgs)
		}
	})

	t.Run("pi json with provider/model, thinking, session, and @attachment", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentPi,
			Model:       "anthropic/sonnet",
			Effort:      EffortMax,
			SessionID:   "pi-sess-1",
			Prompt:      "Summarize",
			Attachments: []AttachmentRef{imgAtt},
		})
		wantArgs := []string{"--mode", "json", "--provider", "anthropic", "--model", "sonnet", "--thinking", "max", "--session", "pi-sess-1", "--", "@" + imgPath, "Summarize"}
		if inv.Bin != "pi" || !reflect.DeepEqual(inv.Args, wantArgs) {
			t.Fatalf("pi args mismatch:\n got=%#v\nwant=%#v", inv.Args, wantArgs)
		}
	})
}

func TestStructuredStreamingAllSixCLIsAndFallback(t *testing.T) {
	binDir := t.TempDir()
	argsDir := t.TempDir()

	writeFake := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeFake("codex", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "`+filepath.Join(argsDir, "codex.log")+`"
echo '{"type":"thread.started","thread_id":"cx-thread-42"}'
echo '{"type":"item.completed","item":{"id":"r1","type":"reasoning","text":"Checking test failures first"}}'
echo '{"type":"item.completed","item":{"id":"c1","type":"command_execution","command":"go test ./...","aggregated_output":"PASS","exit_code":0,"status":"completed"}}'
echo '{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Codex reply ok."}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":8000,"output_tokens":95}}'
`)

	writeFake("agy", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "`+filepath.Join(argsDir, "agy.log")+`"
echo '{"event":"init","conversation_id":"agy-conv-88"}'
echo '{"event":"step_update","step_update":{"conversation_id":"agy-conv-88","step_index":1,"state":"ACTIVE","step_type":"thinking","thinking_delta":"Analyzing route handler"}}'
echo '{"event":"step_update","step_update":{"conversation_id":"agy-conv-88","step_index":1,"state":"DONE","step_type":"thinking"}}'
echo '{"event":"step_update","step_update":{"conversation_id":"agy-conv-88","step_index":2,"state":"DONE","step_type":"tool_call","tool_name":"read_file","args":{"Path":"server.go"},"output":"package workspace"}}'
echo '{"event":"step_update","step_update":{"conversation_id":"agy-conv-88","step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"Agy structured ok.","usage":{"input_tokens":5000,"output_tokens":44}}}'
echo '{"event":"result","result":{"conversation_id":"agy-conv-88","status":"SUCCESS","response":"Agy structured ok."}}'
`)

	writeFake("gemini", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "`+filepath.Join(argsDir, "gemini.log")+`"
echo '{"type":"init","session_id":"gem-sess-77"}'
echo '{"type":"tool_use","tool_id":"g1","tool_name":"read_file","parameters":{"path":"README.md"}}'
echo '{"type":"tool_result","tool_id":"g1","status":"success","output":"# Repose"}'
echo '{"type":"message","role":"assistant","content":"Gemini structured ok.","delta":true}'
echo '{"type":"result","status":"success","stats":{"input_tokens":3000,"cached":1000,"output_tokens":33}}'
`)

	writeFake("opencode", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "`+filepath.Join(argsDir, "opencode.log")+`"
echo '{"type":"step_start","sessionID":"ses_oc_55","part":{"id":"p0"}}'
echo '{"type":"reasoning","sessionID":"ses_oc_55","part":{"id":"p1","type":"reasoning","text":"Evaluating imports"}}'
echo '{"type":"tool_use","sessionID":"ses_oc_55","part":{"id":"p2","callID":"c2","tool":"bash","state":{"status":"completed","input":{"command":"ls"},"output":"go.mod"}}}'
echo '{"type":"text","sessionID":"ses_oc_55","part":{"id":"p3","type":"text","text":"OpenCode structured ok."}}'
echo '{"type":"step_finish","sessionID":"ses_oc_55","part":{"tokens":{"input":2000,"output":25,"reasoning":15,"cache":{"read":500}}}}'
`)

	writeFake("pi", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "`+filepath.Join(argsDir, "pi.log")+`"
echo '{"type":"session","version":3,"id":"pi-sess-66"}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"thinking_start"}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"Checking types"}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"thinking_end"}}'
echo '{"type":"tool_execution_start","toolCallId":"pt1","toolName":"read","args":{"path":"types.go"}}'
echo '{"type":"tool_execution_end","toolCallId":"pt1","isError":false,"result":{"content":[{"text":"package workspace"}]}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Pi structured ok."}}'
echo 'NON_JSON_FALLBACK_LINE'
echo '{"type":"message_end","message":{"usage":{"input":1500,"cacheRead":500,"output":20}}}'
`)

	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	broker := NewEventBroker()
	defer broker.Close()
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	fleet := NewFleetManager(homeDir, repoDir, false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(homeDir)
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()

	waitIdle := func(id string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			td, err := runner.GetThread(context.Background(), local, id)
			if err == nil && td.Status != "working" {
				return td
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for thread %s", id)
		return ThreadDetail{}
	}

	cases := []struct {
		agent        AgentKind
		wantReply    string
		wantThink    bool
		wantResumeID string
		logFile      string
	}{
		{AgentCodex, "Codex reply ok.", true, "cx-thread-42", "codex.log"},
		{AgentAgy, "Agy structured ok.", true, "agy-conv-88", "agy.log"},
		{AgentGemini, "Gemini structured ok.", false, "gem-sess-77", "gemini.log"},
		{AgentOpenCode, "OpenCode structured ok.", true, "ses_oc_55", "opencode.log"},
		{AgentPi, "Pi structured ok.\nNON_JSON_FALLBACK_LINE", true, "pi-sess-66", "pi.log"},
	}

	for _, tc := range cases {
		t.Run(string(tc.agent), func(t *testing.T) {
			td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
				Agent:      tc.agent,
				AccessMode: AccessFull,
				Effort:     EffortHigh,
				Prompt:     "Turn 1",
			})
			if err != nil {
				t.Fatalf("CreateThread(%s): %v", tc.agent, err)
			}
			done1 := waitIdle(td.ID)
			if done1.Status != "idle" {
				t.Fatalf("%s turn 1 status=%q md=%q", tc.agent, done1.Status, done1.Turns[0].AssistantMD)
			}
			if !strings.Contains(done1.Turns[0].AssistantMD, tc.wantReply) {
				t.Fatalf("%s reply=%q want substring %q", tc.agent, done1.Turns[0].AssistantMD, tc.wantReply)
			}
			if tc.wantThink {
				foundThink := false
				for _, st := range done1.Turns[0].Steps {
					if st.Kind == "think" && strings.TrimSpace(st.Output) != "" {
						foundThink = true
						break
					}
				}
				if !foundThink {
					t.Fatalf("%s expected a think ToolStep, got %+v", tc.agent, done1.Turns[0].Steps)
				}
			}
			rawJSON, _ := json.Marshal(done1)
			assertNoNullJSON(t, string(tc.agent)+" ThreadDetail", rawJSON)

			// Turn 2 must resume with captured session ID!
			if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
				Text: "Turn 2",
				Mode: "send",
			}); err != nil {
				t.Fatalf("%s SendMessage turn 2: %v", tc.agent, err)
			}
			_ = waitIdle(td.ID)

			logBytes, err := os.ReadFile(filepath.Join(argsDir, tc.logFile))
			if err != nil {
				t.Fatalf("read %s: %v", tc.logFile, err)
			}
			lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
			lastLine := lines[len(lines)-1]
			if !strings.Contains(lastLine, "Turn 2") || !strings.Contains(lastLine, tc.wantResumeID) {
				t.Fatalf("%s turn 2 missing resume ID %q in %q (all lines:\n%s)", tc.agent, tc.wantResumeID, lastLine, string(logBytes))
			}
		})
	}
}

func TestClaudeMidTurnToolApprovalAllowOnceSessionAndDeny(t *testing.T) {
	binDir := t.TempDir()
	stdinLog := filepath.Join(t.TempDir(), "claude-stdin.log")

	// Interactive fake claude binary speaking the exact stdio control protocol.
	claudeScript := `#!/usr/bin/env bash
set -euo pipefail
# Read initial user NDJSON message from stdin
IFS= read -r user_msg
printf 'USER:%s\n' "$user_msg" >> "` + stdinLog + `"
echo '{"type":"system","subtype":"init","session_id":"claude-ctrl-1"}'

# 1. Request Bash approval (will be approved for session)
echo '{"type":"control_request","request_id":"req-bash-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"touch /tmp/probe1"},"description":"Create probe file"}}'
IFS= read -r resp1
printf 'RESP1:%s\n' "$resp1" >> "` + stdinLog + `"

# 2. Request Bash again (must be auto-allowed immediately by sessionAllowedTools!)
echo '{"type":"control_request","request_id":"req-bash-2","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"touch /tmp/probe2"},"description":"Create second probe"}}'
IFS= read -r resp2
printf 'RESP2:%s\n' "$resp2" >> "` + stdinLog + `"

# 3. Request Write (will be denied)
echo '{"type":"control_request","request_id":"req-write-1","request":{"subtype":"can_use_tool","tool_name":"Write","input":{"file_path":"secret.txt"},"description":"Write file"}}'
IFS= read -r resp3
printf 'RESP3:%s\n' "$resp3" >> "` + stdinLog + `"

echo '{"type":"assistant","session_id":"claude-ctrl-1","message":{"id":"m1","content":[{"type":"text","text":"Handled all approvals."}],"usage":{"input_tokens":1000,"output_tokens":50}}}'
echo '{"type":"result","subtype":"success","session_id":"claude-ctrl-1","result":"Handled all approvals."}'
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(claudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	var hookMu sync.Mutex
	var blockedEvents []string
	var doneEvents []string
	runner.SetNotifyHooks(
		func(machine, threadID, title string, dur time.Duration) {
			hookMu.Lock()
			doneEvents = append(doneEvents, threadID)
			hookMu.Unlock()
		},
		func(machine, threadID, kind, target string) {
			hookMu.Lock()
			blockedEvents = append(blockedEvents, kind+":"+target)
			hookMu.Unlock()
		},
	)

	local := fleet.LocalSlug()
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessSupervised,
		Prompt:     "Run probe commands",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	waitApproval := func(wantID string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if runner.HasPendingToolApproval(local, wantID) {
				cur, _ := runner.GetThread(context.Background(), local, td.ID)
				if cur.Status == "needs_you" && cur.Bucket == BucketNeedsYou {
					return cur
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for tool approval %s", wantID)
		return ThreadDetail{}
	}

	// 1. Wait for first Bash approval and grant for session.
	blocked1 := waitApproval("apr-tool-req-bash-1")
	if len(blocked1.PendingApprovals) == 0 || blocked1.PendingApprovals[0].Command != "touch /tmp/probe1" {
		t.Fatalf("unexpected pending approval: %+v", blocked1.PendingApprovals)
	}
	// Verify ListThreads also reports BucketNeedsYou!
	listed := runner.ListThreads(context.Background(), local, "")
	if len(listed) == 0 || listed[0].Bucket != BucketNeedsYou {
		t.Fatalf("expected ListThreads bucket=needs_you, got %+v", listed)
	}

	res1, err := runner.ResolveToolApproval(local, "apr-tool-req-bash-1", "allow_session")
	if err != nil {
		t.Fatalf("ResolveToolApproval allow_session: %v", err)
	}
	if res1.Approval.Status != "granted" || res1.Approval.DecisionScope != "session" {
		t.Fatalf("unexpected resolved approval 1: %+v", res1.Approval)
	}

	// 2. Second Bash request MUST auto-allow without blocking, jumping straight to Write approval!
	_ = waitApproval("apr-tool-req-write-1")
	if runner.HasPendingToolApproval(local, "apr-tool-req-bash-2") {
		t.Fatalf("second Bash request should have been auto-allowed by sessionAllowedTools")
	}

	// 3. Deny Write approval.
	res3, err := runner.ResolveToolApproval(local, "apr-tool-req-write-1", "deny")
	if err != nil {
		t.Fatalf("ResolveToolApproval deny: %v", err)
	}
	if res3.Approval.Status != "denied" {
		t.Fatalf("expected denied status, got %+v", res3.Approval)
	}

	// Wait for turn to finish cleanly.
	deadline := time.Now().Add(4 * time.Second)
	var final ThreadDetail
	for time.Now().Before(deadline) {
		final, _ = runner.GetThread(context.Background(), local, td.ID)
		if final.Status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.Status != "idle" || !strings.Contains(final.Turns[0].AssistantMD, "Handled all approvals.") {
		t.Fatalf("unexpected final thread state: status=%q md=%q", final.Status, final.Turns[0].AssistantMD)
	}

	rawStdin, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatalf("read stdin log: %v", err)
	}
	logLines := strings.Split(strings.TrimSpace(string(rawStdin)), "\n")
	checkResp := func(prefix, wantReqID, wantBehavior string) {
		t.Helper()
		for _, l := range logLines {
			if !strings.HasPrefix(l, prefix) {
				continue
			}
			var env struct {
				Type     string `json:"type"`
				Response struct {
					Subtype   string `json:"subtype"`
					RequestID string `json:"request_id"`
					Response  struct {
						Behavior     string         `json:"behavior"`
						UpdatedInput map[string]any `json:"updatedInput"`
						Message      string         `json:"message"`
					} `json:"response"`
				} `json:"response"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(l, prefix)), &env); err != nil {
				t.Fatalf("%s invalid json: %v (%s)", prefix, err, l)
			}
			if env.Type != "control_response" || env.Response.Subtype != "success" || env.Response.RequestID != wantReqID || env.Response.Response.Behavior != wantBehavior {
				t.Fatalf("%s unexpected control_response: %+v", prefix, env)
			}
			if wantBehavior == "allow" && len(env.Response.Response.UpdatedInput) == 0 {
				t.Fatalf("%s allow control_response missing updatedInput: %+v", prefix, env)
			}
			return
		}
		t.Fatalf("stdin log missing %s line:\n%s", prefix, string(rawStdin))
	}
	checkResp("RESP1:", "req-bash-1", "allow")
	checkResp("RESP2:", "req-bash-2", "allow")
	checkResp("RESP3:", "req-write-1", "deny")

	hookMu.Lock()
	defer hookMu.Unlock()
	if !reflect.DeepEqual(blockedEvents, []string{"tool_exec:Bash", "tool_exec:Write"}) {
		t.Fatalf("unexpected onApprovalNeeded events: %+v", blockedEvents)
	}
	if len(doneEvents) != 1 || doneEvents[0] != td.ID {
		t.Fatalf("unexpected onTurnDone events: %+v", doneEvents)
	}
}

func TestPlanReadyAndApprovePlanHandoff(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	runner.simulateLocal = true
	runner.streamStepDelay = 2 * time.Millisecond
	defer runner.Close()

	local := fleet.LocalSlug()
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessPlan,
		Prompt:     "Draft migration plan",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var cur ThreadDetail
	for time.Now().Before(deadline) {
		cur, _ = runner.GetThread(context.Background(), local, td.ID)
		if cur.Status == "idle" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !cur.Turns[0].PlanReady {
		t.Fatalf("expected PlanReady=true on completed plan turn, got %+v", cur.Turns[0])
	}

	// Approve plan & switch to supervised.
	afterApprove, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
		Text:           "Plan approved. Implement the plan.",
		Mode:           "send",
		ApprovePlan:    true,
		NextAccessMode: AccessSupervised,
	})
	if err != nil {
		t.Fatalf("SendMessage approve_plan: %v", err)
	}
	if afterApprove.AccessMode != AccessSupervised {
		t.Fatalf("expected AccessMode=supervised, got %q", afterApprove.AccessMode)
	}
	if !afterApprove.Turns[0].PlanApproved || afterApprove.Turns[0].PlanReady {
		t.Fatalf("expected turn 0 plan_approved=true plan_ready=false, got %+v", afterApprove.Turns[0])
	}
	if afterApprove.Turns[1].SystemNote != "Plan approved · Switched to Ask first" {
		t.Fatalf("unexpected system_note: %q", afterApprove.Turns[1].SystemNote)
	}
}

func TestRerunTurnTruncatesAndDispatches(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	runner.simulateLocal = true
	runner.streamStepDelay = 2 * time.Millisecond
	defer runner.Close()

	local := fleet.LocalSlug()
	waitIdle := func(id string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := runner.GetThread(context.Background(), local, id)
			if cur.Status == "idle" {
				return cur
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for idle")
		return ThreadDetail{}
	}

	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "Turn 0",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = waitIdle(td.ID)

	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "Turn 1", Mode: "send"}); err != nil {
		t.Fatal(err)
	}
	_ = waitIdle(td.ID)

	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "Turn 2", Mode: "send"}); err != nil {
		t.Fatal(err)
	}
	before := waitIdle(td.ID)
	if len(before.Turns) != 3 {
		t.Fatalf("expected 3 turns, got %d", len(before.Turns))
	}

	// Seed a session ID to verify clear behavior on rerun.
	k := threadKey(local, td.ID)
	runner.mu.Lock()
	runner.setProviderSessionLocked(k, AgentClaude, "sess-before-rerun", 3)
	runner.mu.Unlock()

	// Out-of-bounds index must fail cleanly.
	if _, err := runner.RerunTurn(context.Background(), local, td.ID, 5, RerunTurnRequest{Text: "Bad"}); err == nil {
		t.Fatalf("expected error on out-of-range turnIndex")
	}

	// Rerun from turn 1 -> keeps turn 0, replaces turns 1 & 2, clears stale CLI session
	// (so discarded turns 1..2 never leak into CLI context) and prepares concise prior context.
	att := AttachmentRef{ID: "att-r1", Name: "log.txt", Path: "/tmp/repose-paste/log.txt", Size: 42}
	rerun1, err := runner.RerunTurn(context.Background(), local, td.ID, 1, RerunTurnRequest{
		Text:        "Edited turn 1",
		Attachments: []AttachmentRef{att},
	})
	if err != nil {
		t.Fatalf("RerunTurn(1): %v", err)
	}
	if len(rerun1.Turns) != 2 || rerun1.Turns[0].Prompt != "Turn 0" || rerun1.Turns[1].Prompt != "Edited turn 1" {
		t.Fatalf("unexpected turns after rerun(1): %+v", rerun1.Turns)
	}
	if len(rerun1.Turns[1].Attachments) != 1 || rerun1.Turns[1].Attachments[0].ID != "att-r1" {
		t.Fatalf("expected attachments preserved on rerun turn: %+v", rerun1.Turns[1].Attachments)
	}
	runner.mu.Lock()
	sessAfter1 := runner.providerSessions[k][AgentClaude].SessionID
	priorCtx1 := runner.pendingPriorContext[k]
	runner.mu.Unlock()
	if sessAfter1 != "" {
		t.Fatalf("expected stale session cleared on rerun(1), got %q", sessAfter1)
	}
	if !strings.Contains(priorCtx1, "Turn 0") {
		t.Fatalf("expected concise prior-turn summary containing Turn 0, got %q", priorCtx1)
	}
	_ = waitIdle(td.ID)

	// Rerun from turn 0 -> clears stale session ID.
	rerun0, err := runner.RerunTurn(context.Background(), local, td.ID, 0, RerunTurnRequest{Text: "Fresh turn 0"})
	if err != nil {
		t.Fatalf("RerunTurn(0): %v", err)
	}
	if len(rerun0.Turns) != 1 || rerun0.Turns[0].Prompt != "Fresh turn 0" {
		t.Fatalf("unexpected turns after rerun(0): %+v", rerun0.Turns)
	}
	runner.mu.Lock()
	sessAfter := runner.providerSessions[k][AgentClaude].SessionID
	runner.mu.Unlock()
	if sessAfter != "" {
		t.Fatalf("expected stale session cleared on rerun(0), got %q", sessAfter)
	}
	_ = waitIdle(td.ID)
}

func TestNestedSubagentAndThinkingTranscriptParsing(t *testing.T) {
	wts := []Worktree{{Path: "/home/dev/repo", Name: "repo", Branch: "main", IsPrimary: true}}

	// Build a Claude transcript with a thinking block, an Agent subagent call,
	// 25 sidechain tool calls (including a nested grandchild Agent call) to verify
	// 20-substep capping and max 2-level flattening!
	lines := []string{
		`{"type":"user","cwd":"/home/dev/repo","timestamp":"2026-12-09T00:00:01Z","uuid":"u1","message":{"role":"user","content":"Audit gateway timeouts"}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:02Z","uuid":"a1","message":{"id":"m1","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"First delegate codebase exploration to a subagent."},{"type":"tool_use","id":"sub1","name":"Agent","input":{"subagent_type":"explore","description":"Search gateway keepalive settings"}}],"usage":{"input_tokens":5000,"output_tokens":100}}}`,
		`{"type":"assistant","isSidechain":true,"parentToolUseID":"sub1","timestamp":"2026-12-09T00:00:03Z","message":{"id":"sm0","content":[{"type":"tool_use","id":"grandchild","name":"Task","input":{"subagent_type":"reviewer","description":"Check TLS timeouts"}}]}}`,
	}
	for i := 0; i < 24; i++ {
		lines = append(lines, fmt.Sprintf(
			`{"type":"assistant","isSidechain":true,"parentToolUseID":"sub1","timestamp":"2026-12-09T00:00:04Z","message":{"id":"sm%d","content":[{"type":"tool_use","id":"sc%d","name":"Read","input":{"file_path":"/home/dev/repo/file%d.go"}}]}}`,
			i+1, i, i,
		))
	}
	lines = append(lines,
		`{"type":"user","isSidechain":true,"parentToolUseID":"sub1","timestamp":"2026-12-09T00:00:05Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sc0","content":"package gateway"}]}}`,
		`{"type":"user","timestamp":"2026-12-09T00:00:06Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sub1","content":"Found IdleConnTimeout=60s"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-09T00:00:07Z","message":{"id":"m2","model":"claude-opus-5-5","content":[{"type":"text","text":"Audit complete."}],"usage":{"input_tokens":6000,"output_tokens":80}}}`,
	)

	td, err := ParseClaudeTranscript(strings.NewReader(strings.Join(lines, "\n")), "sess-sub", "local", "/home/dev", "", wts, "/home/dev/repo", false)
	if err != nil {
		t.Fatalf("ParseClaudeTranscript: %v", err)
	}
	if len(td.Turns) != 1 || len(td.Turns[0].Steps) != 2 {
		t.Fatalf("expected 1 turn with 2 top-level steps (think + subagent), got %+v", td.Turns)
	}
	think := td.Turns[0].Steps[0]
	if think.Kind != "think" || think.Label != "Thought" || !strings.Contains(think.Output, "delegate codebase exploration") {
		t.Fatalf("unexpected think step: %+v", think)
	}
	sub := td.Turns[0].Steps[1]
	if sub.Kind != "subagent" || sub.SubagentRole != "explore" || sub.SubagentStatus != "ok" {
		t.Fatalf("unexpected subagent step: %+v", sub)
	}
	if len(sub.Substeps) != maxSubagentSubsteps {
		t.Fatalf("expected substeps capped to %d, got %d", maxSubagentSubsteps, len(sub.Substeps))
	}
	// Grandchild subagent must be flattened to level 2 with role prefix and no sub-substeps.
	if sub.Substeps[0].Kind == "subagent" || !strings.HasPrefix(sub.Substeps[0].Label, "reviewer:") || len(sub.Substeps[0].Substeps) != 0 {
		t.Fatalf("expected flattened grandchild step, got %+v", sub.Substeps[0])
	}
	if sub.Substeps[1].Output != "package gateway" || sub.Substeps[1].Status != "ok" {
		t.Fatalf("expected sidechain tool_result attached to substep 1, got %+v", sub.Substeps[1])
	}

	// Test Agy transcript with thinking + invoke_subagent + child step correlation.
	agyLines := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-09T00:00:01Z","content":"<USER_REQUEST>Check build</USER_REQUEST>"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:02Z","thinking":"Need to spawn builder subagent","tool_calls":[{"id":"ag-sub-1","name":"invoke_subagent","args":{"role":"builder","task":"Run go vet"}}]}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:03Z","parent_tool_call_id":"ag-sub-1","tool_calls":[{"id":"ag-child-1","name":"run_command","args":{"CommandLine":"go vet ./..."}}]}`,
		`{"step_index":4,"type":"GENERIC","status":"OK","content":"go vet clean"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":"2026-12-09T00:00:04Z","content":"Build is green."}`,
	}, "\n")
	agyTD, err := ParseAgyTranscript(strings.NewReader(agyLines), "agy-sub", "local", "/home/dev", wts, "/home/dev/repo", false)
	if err != nil {
		t.Fatalf("ParseAgyTranscript: %v", err)
	}
	if len(agyTD.Turns) != 1 || len(agyTD.Turns[0].Steps) != 2 {
		t.Fatalf("expected 2 agy top-level steps (think + subagent), got %+v", agyTD.Turns[0].Steps)
	}
	if agyTD.Turns[0].Steps[0].Kind != "think" || agyTD.Turns[0].Steps[1].Kind != "subagent" || len(agyTD.Turns[0].Steps[1].Substeps) != 1 {
		t.Fatalf("unexpected agy think/subagent structure: %+v", agyTD.Turns[0].Steps)
	}

	// Verify demo thread thr-gateway-latency includes nested subagent with 3 child steps (read, search, bash) and zero null JSON.
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), true, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), true, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, true)
	defer runner.Close()

	gw, err := runner.GetThread(context.Background(), fleet.LocalSlug(), "thr-gateway-latency")
	if err != nil {
		t.Fatalf("GetThread(thr-gateway-latency): %v", err)
	}
	var foundDemoSub *ToolStep
	for i := range gw.Turns[0].Steps {
		if gw.Turns[0].Steps[i].Kind == "subagent" {
			foundDemoSub = &gw.Turns[0].Steps[i]
			break
		}
	}
	if foundDemoSub == nil || len(foundDemoSub.Substeps) != 3 {
		t.Fatalf("expected demo subagent step with 3 child steps, got %+v", gw.Turns[0].Steps)
	}
	if foundDemoSub.Substeps[0].Kind != "read" || foundDemoSub.Substeps[1].Kind != "search" || foundDemoSub.Substeps[2].Kind != "bash" {
		t.Fatalf("expected read/search/bash demo substeps, got %+v", foundDemoSub.Substeps)
	}
	rawGW, _ := json.Marshal(gw)
	assertNoNullJSON(t, "thr-gateway-latency demo", rawGW)
}

func TestModelEffortLevelsAndNormalization(t *testing.T) {
	claude := applyModelCapabilities(AgentClaude, []AgentModelOption{{ID: "claude-opus-5-5", Label: "Opus 5.5"}})
	codex := applyModelCapabilities(AgentCodex, []AgentModelOption{{ID: "gpt-6.2-sol", Label: "GPT 6.2"}})
	agy := applyModelCapabilities(AgentAgy, []AgentModelOption{
		{ID: "gemini-pro-orchestrator", Label: "Orchestrator (Carbon)"},
		{ID: "gemini-4-neon-low", Label: "Neon Low"},
		{ID: "gemini-4-neon-medium", Label: "Neon Medium"},
		{ID: "gemini-4-neon-high", Label: "Neon High"},
		{ID: "gemini-4-neon-xhigh", Label: "Neon XHigh"},
		{ID: "gemini-4-carbon-low", Label: "Carbon Low"},
		{ID: "gemini-4-carbon-high", Label: "Carbon High"},
	})
	pi := applyModelCapabilities(AgentPi, []AgentModelOption{{ID: "anthropic/sonnet", Label: "sonnet"}})
	gemini := applyModelCapabilities(AgentGemini, []AgentModelOption{{ID: "gemini-2.5-pro", Label: "Gemini 2.5 Pro"}})
	oc := applyModelCapabilities(AgentOpenCode, []AgentModelOption{{ID: "openai/gpt-5", Label: "gpt-5"}})

	want5 := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
	want4XHigh := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}
	if !reflect.DeepEqual(claude[0].EffortLevels, want5) || claude[0].DefaultEffort != EffortHigh {
		t.Fatalf("unexpected claude effort: %+v", claude[0])
	}
	if !reflect.DeepEqual(codex[0].EffortLevels, want4XHigh) || codex[0].DefaultEffort != EffortMedium {
		t.Fatalf("unexpected codex effort: %+v", codex[0])
	}
	if len(agy[0].EffortLevels) != 0 || agy[0].DefaultEffort != "" {
		t.Fatalf("expected empty effort levels for agy orchestrator: %+v", agy[0])
	}
	if !reflect.DeepEqual(agy[2].EffortLevels, want4XHigh) || agy[2].DefaultEffort != EffortMedium {
		t.Fatalf("unexpected agy neon effort: %+v", agy[2])
	}
	if agy[4].DefaultEffort != EffortXHigh {
		t.Fatalf("expected agy neon-xhigh default effort xhigh, got %+v", agy[4])
	}
	if !reflect.DeepEqual(agy[5].EffortLevels, []EffortLevel{EffortLow, EffortHigh}) || agy[5].DefaultEffort != EffortLow {
		t.Fatalf("unexpected agy carbon effort: %+v", agy[5])
	}
	if !reflect.DeepEqual(pi[0].EffortLevels, want5) || pi[0].DefaultEffort != EffortMedium {
		t.Fatalf("unexpected pi effort: %+v", pi[0])
	}
	if len(gemini[0].EffortLevels) != 0 || len(oc[0].EffortLevels) != 0 {
		t.Fatalf("expected empty effort levels for gemini/opencode: gemini=%+v opencode=%+v", gemini[0], oc[0])
	}

	// Ensure normalized agents, turns, and events serialize with zero JSON null values.
	agentsRaw, _ := json.Marshal(normalizeAgents([]AgentOption{
		{Kind: AgentClaude, Label: "Claude Code", Installed: true, Models: claude},
		{Kind: AgentGemini, Label: "Gemini CLI", Installed: true, Models: gemini},
	}))
	assertNoNullJSON(t, "normalizeAgents", agentsRaw)

	evRaw, _ := json.Marshal(normalizeWorkspaceEvent(WorkspaceEvent{
		Type:      "thread.delta",
		Machine:   "local",
		ThreadID:  "thr-1",
		TurnID:    "turn-1",
		StepID:    "step-1",
		StepDelta: "thinking...",
		Step: &ToolStep{
			ID:       "step-1",
			Kind:     "subagent",
			Label:    "Explore",
			Status:   "running",
			Substeps: []ToolStep{},
		},
	}))
	assertNoNullJSON(t, "normalizeWorkspaceEvent", evRaw)
}
