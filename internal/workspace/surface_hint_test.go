package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/heracraft/repose/internal/relaymcp"
)

var workspaceSurfaceHint = surfaceHint(relaymcp.ToolDelegate)

func TestWorkspaceSurfaceHintContentAndExclusions(t *testing.T) {
	for _, want := range []string{
		"Repose Workspace",
		"mermaid",
		"pele",
		"GFM tables",
		"GitHub alerts",
		"carousel",
		"file://",
	} {
		if !strings.Contains(workspaceSurfaceHint, want) {
			t.Fatalf("workspaceSurfaceHint missing %q", want)
		}
	}
	lower := strings.ToLower(workspaceSurfaceHint)
	for _, forbidden := range []string{
		"localhost:port",
		"cloudflared",
		"preview tab",
		"listening web server",
	} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("workspaceSurfaceHint must not contain %q", forbidden)
		}
	}
}

func TestBuildStructuredAgentCommandSurfaceHint(t *testing.T) {
	hint := workspaceSurfaceHint

	// Native system/developer instruction harnesses: claude, codex, pi.
	t.Run("claude passes --append-system-prompt on fresh and resumed turns", func(t *testing.T) {
		for _, sid := range []string{"", "sess-claude-1"} {
			inv := buildStructuredAgentCommand(cliRunSpec{
				Agent:       AgentClaude,
				SessionID:   sid,
				Prompt:      "Visualize the auth flow",
				SurfaceHint: hint,
			})
			idx := slices.Index(inv.Args, "--append-system-prompt")
			if idx < 0 || idx+1 >= len(inv.Args) || inv.Args[idx+1] != hint {
				t.Fatalf("sid=%q: expected --append-system-prompt with hint, got args=%v", sid, inv.Args)
			}
			if strings.Contains(string(inv.StdinPayload), workspaceSurfaceHintTag) {
				t.Fatalf("claude stdin payload must not wrap user prompt with inline hint tag")
			}
			if inv.InlineSurfaceHintApplied {
				t.Fatalf("claude should not mark InlineSurfaceHintApplied")
			}
		}
	})

	t.Run("codex exec passes developer_instructions config override", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentCodex,
			Prompt:      "Visualize the auth flow",
			SurfaceHint: hint,
		})
		wantCfg := codexDeveloperInstructionsConfigArg(hint)
		found := false
		for i := 0; i+1 < len(inv.Args); i++ {
			if inv.Args[i] == "-c" && inv.Args[i+1] == wantCfg {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected -c %q in codex exec args, got %v", wantCfg, inv.Args)
		}
		if inv.Args[len(inv.Args)-1] != "Visualize the auth flow" {
			t.Fatalf("codex prompt should stay clean, got %q", inv.Args[len(inv.Args)-1])
		}
	})

	t.Run("pi CLI passes --append-system-prompt", func(t *testing.T) {
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:       AgentPi,
			Prompt:      "Explain state machine",
			SurfaceHint: hint,
		})
		idx := slices.Index(inv.Args, "--append-system-prompt")
		if idx < 0 || idx+1 >= len(inv.Args) || inv.Args[idx+1] != hint {
			t.Fatalf("expected --append-system-prompt with hint, got args=%v", inv.Args)
		}
		if inv.Args[len(inv.Args)-1] != "Explain state machine" {
			t.Fatalf("pi prompt should stay clean, got %q", inv.Args[len(inv.Args)-1])
		}
	})

	// Inline Turn-1 fallback harnesses: agy, gemini, opencode.
	for _, agent := range []AgentKind{AgentAgy, AgentGemini, AgentOpenCode} {
		t.Run(string(agent)+" injects inline hint only when InlineSurfaceHint is true and skips slash commands", func(t *testing.T) {
			inv1 := buildStructuredAgentCommand(cliRunSpec{
				Agent:             agent,
				Prompt:            "Diagram the queue",
				SurfaceHint:       hint,
				InlineSurfaceHint: true,
			})
			if !inv1.InlineSurfaceHintApplied {
				t.Fatalf("%s Turn 1 should set InlineSurfaceHintApplied=true", agent)
			}
			lastArg1 := inv1.Args[len(inv1.Args)-1]
			if !strings.Contains(lastArg1, "<"+workspaceSurfaceHintTag+">") || !strings.Contains(lastArg1, "Diagram the queue") {
				t.Fatalf("%s Turn 1 prompt missing inline hint: %q", agent, lastArg1)
			}

			// Turn 2: InlineSurfaceHint false -> no repeat!
			inv2 := buildStructuredAgentCommand(cliRunSpec{
				Agent:             agent,
				SessionID:         "sess-1",
				Prompt:            "Now add retries",
				SurfaceHint:       hint,
				InlineSurfaceHint: false,
			})
			if inv2.InlineSurfaceHintApplied {
				t.Fatalf("%s Turn 2 must not re-inject inline hint", agent)
			}
			lastArg2 := inv2.Args[len(inv2.Args)-1]
			if strings.Contains(lastArg2, workspaceSurfaceHintTag) {
				t.Fatalf("%s Turn 2 prompt must not contain inline hint tag: %q", agent, lastArg2)
			}

			// Slash command: never inject inline hint, and preserve agy slash command flag behavior.
			invSlash := buildStructuredAgentCommand(cliRunSpec{
				Agent:             agent,
				Prompt:            "/compact focus on tests",
				SurfaceHint:       hint,
				InlineSurfaceHint: true,
			})
			if invSlash.InlineSurfaceHintApplied {
				t.Fatalf("%s slash command must not inject inline hint", agent)
			}
			if agent == AgentAgy && slices.Contains(invSlash.Args, "--disable-slash-commands") {
				t.Fatalf("agy slash command must keep slash commands enabled, got args=%v", invSlash.Args)
			}
		})
	}
}

func TestCleanUserPromptTextStripsWorkspaceSurfaceHint(t *testing.T) {
	wrapped, ok := prependInlineSurfaceHint("Visualize repose on Mac mini", workspaceSurfaceHint)
	if !ok {
		t.Fatal("expected inline surface hint to prepend")
	}
	// Never double-wrap.
	again, ok2 := prependInlineSurfaceHint(wrapped, workspaceSurfaceHint)
	if ok2 || again != wrapped {
		t.Fatalf("prependInlineSurfaceHint must be idempotent")
	}

	cleaned := cleanUserPromptText(wrapped)
	if cleaned != "Visualize repose on Mac mini" {
		t.Fatalf("cleanUserPromptText = %q, want %q", cleaned, "Visualize repose on Mac mini")
	}
}

func TestAsidePromptIncludesWorkspaceRenderingHintAndEnv(t *testing.T) {
	prompt := buildAsidePrompt(nil, "local", "/repo", "main", "Draw the request flow")
	if !strings.Contains(prompt, "mermaid/pele") || !strings.Contains(prompt, "file:///abs/path") {
		t.Fatalf("buildAsidePrompt missing Workspace rendering hint:\n%s", prompt)
	}
	if strings.Contains(strings.ToLower(prompt), "cloudflared") || strings.Contains(strings.ToLower(prompt), "preview tab") {
		t.Fatalf("buildAsidePrompt must not include preview/tunnel instructions")
	}

	// Verify execAsideCLI sets REPOSE_WORKSPACE=1 in child env.
	binDir := t.TempDir()
	envOut := filepath.Join(t.TempDir(), "aside-env.txt")
	fakeClaude := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\nprintf '%s' \"$REPOSE_WORKSPACE\" > " + envOut + "\nprintf '{\"result\":\"ok\"}\\n'\n"
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	res, err := execAsideCLI(context.Background(), asideRunSpec{
		Agent:   AgentClaude,
		WorkDir: t.TempDir(),
		HomeDir: t.TempDir(),
		Prompt:  "quick check",
	})
	if err != nil {
		t.Fatalf("execAsideCLI failed: %v", err)
	}
	if res.AnswerMD != "ok" {
		t.Fatalf("aside answer = %q, want ok", res.AnswerMD)
	}
	gotEnv, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatalf("read aside env: %v", err)
	}
	if string(gotEnv) != "1" {
		t.Fatalf("REPOSE_WORKSPACE in aside child = %q, want 1", string(gotEnv))
	}
}

func TestAllTransportsDeliverWorkspaceEnvAndSurfaceHint(t *testing.T) {
	t.Run("claude CLI passes --append-system-prompt and REPOSE_WORKSPACE=1", func(t *testing.T) {
		binDir := t.TempDir()
		logPath := filepath.Join(t.TempDir(), "claude-cli.json")
		fakeClaude := filepath.Join(binDir, "claude")
		script := `#!/usr/bin/env python3
import json, os, sys
with open(` + `"` + logPath + `"` + `, "w") as f:
    json.dump({"argv": sys.argv[1:], "REPOSE_WORKSPACE": os.environ.get("REPOSE_WORKSPACE", "")}, f)
print(json.dumps({"type": "system", "subtype": "init", "session_id": "cl-sess-1"}), flush=True)
print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "hello"}]}}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "cl-sess-1", "result": "hello"}), flush=True)
`
		if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		broker := NewEventBroker()
		defer broker.Close()
		fleet := NewFleetManager(t.TempDir(), "", false, broker)
		gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
		scanner := NewTranscriptScanner(t.TempDir())
		runner := NewThreadRunner(fleet, gov, scanner, broker, false)
		defer runner.Close()

		res := runner.runStructuredAgentCLIOnce(context.Background(), fleet.LocalSlug(), "thr-cl", "t1", cliRunSpec{
			Agent:       AgentClaude,
			WorkDir:     t.TempDir(),
			HomeDir:     t.TempDir(),
			Prompt:      "Diagram the flow",
			SurfaceHint: workspaceSurfaceHint,
		})
		if res.ErrMsg != "" || res.SessionID != "cl-sess-1" {
			t.Fatalf("claude CLI failed: res=%+v", res)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			Argv []string `json:"argv"`
			Env  string   `json:"REPOSE_WORKSPACE"`
		}
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Env != "1" {
			t.Fatalf("REPOSE_WORKSPACE in claude CLI = %q, want 1", rec.Env)
		}
		idx := slices.Index(rec.Argv, "--append-system-prompt")
		if idx < 0 || idx+1 >= len(rec.Argv) || rec.Argv[idx+1] != workspaceSurfaceHint {
			t.Fatalf("claude CLI missing --append-system-prompt hint: %v", rec.Argv)
		}
	})

	t.Run("codex app-server sends developerInstructions on start and resume with REPOSE_WORKSPACE=1", func(t *testing.T) {
		binDir := t.TempDir()
		logPath := filepath.Join(t.TempDir(), "codex-rpc.jsonl")
		fakeCodex := filepath.Join(binDir, "codex")
		script := `#!/usr/bin/env python3
import json, os, sys
log_path = ` + `"` + logPath + `"` + `
with open(log_path, "a") as f:
    f.write(json.dumps({"event": "start", "REPOSE_WORKSPACE": os.environ.get("REPOSE_WORKSPACE", "")}) + "\n")
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    method = msg.get("method", "")
    mid = msg.get("id")
    params = msg.get("params") or {}
    if method in ("thread/start", "thread/resume", "thread/fork"):
        with open(log_path, "a") as f:
            f.write(json.dumps({"method": method, "developerInstructions": params.get("developerInstructions", "")}) + "\n")
    if method == "initialize":
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}), flush=True)
    elif method == "config/read":
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"config": {}}}), flush=True)
    elif method in ("thread/start", "thread/resume", "thread/fork"):
        tid = params.get("threadId") or "thr-codex-1"
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"thread": {"id": tid}}}), flush=True)
    elif method == "turn/start":
        tid = params.get("threadId", "thr-codex-1")
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"turn": {"id": "turn-1"}}}), flush=True)
        print(json.dumps({"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": {"threadId": tid, "itemId": "m1", "delta": "hi"}}), flush=True)
        print(json.dumps({"jsonrpc": "2.0", "method": "turn/completed", "params": {"threadId": tid, "turn": {"id": "turn-1", "status": "completed"}}}), flush=True)
`
		if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		broker := NewEventBroker()
		defer broker.Close()
		fleet := NewFleetManager(t.TempDir(), "", false, broker)
		gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
		scanner := NewTranscriptScanner(t.TempDir())
		runner := NewThreadRunner(fleet, gov, scanner, broker, false)
		defer runner.Close()

		res1, err := runner.codexApp.RunTurn(context.Background(), fleet.LocalSlug(), "thr-1", "turn-1", cliRunSpec{
			Agent:       AgentCodex,
			WorkDir:     t.TempDir(),
			HomeDir:     t.TempDir(),
			Prompt:      "First prompt",
			SurfaceHint: workspaceSurfaceHint,
		})
		if err != nil || res1.ErrMsg != "" || res1.SessionID != "thr-codex-1" {
			t.Fatalf("codex turn 1 failed: res=%+v err=%v", res1, err)
		}
		res2, err := runner.codexApp.RunTurn(context.Background(), fleet.LocalSlug(), "thr-1", "turn-2", cliRunSpec{
			Agent:       AgentCodex,
			SessionID:   "thr-codex-1",
			WorkDir:     t.TempDir(),
			HomeDir:     t.TempDir(),
			Prompt:      "Second prompt",
			SurfaceHint: workspaceSurfaceHint,
		})
		if err != nil || res2.ErrMsg != "" {
			t.Fatalf("codex turn 2 failed: res=%+v err=%v", res2, err)
		}

		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		sawEnv := false
		sawStart := false
		sawResume := false
		for _, line := range lines {
			var rec map[string]string
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("bad log line %q: %v", line, err)
			}
			if rec["event"] == "start" && rec["REPOSE_WORKSPACE"] == "1" {
				sawEnv = true
			}
			if rec["method"] == "thread/start" && rec["developerInstructions"] == workspaceSurfaceHint {
				sawStart = true
			}
			if rec["method"] == "thread/resume" && rec["developerInstructions"] == workspaceSurfaceHint {
				sawResume = true
			}
		}
		if !sawEnv || !sawStart || !sawResume {
			t.Fatalf("codex checks failed: sawEnv=%v sawStart=%v sawResume=%v\nlog:\n%s", sawEnv, sawStart, sawResume, string(data))
		}
	})

	t.Run("pi RPC passes --append-system-prompt and REPOSE_WORKSPACE=1", func(t *testing.T) {
		binDir := t.TempDir()
		logPath := filepath.Join(t.TempDir(), "pi-rpc.json")
		fakePi := filepath.Join(binDir, "pi")
		script := `#!/usr/bin/env python3
import json, os, sys
with open(` + `"` + logPath + `"` + `, "w") as f:
    json.dump({"argv": sys.argv[1:], "REPOSE_WORKSPACE": os.environ.get("REPOSE_WORKSPACE", "")}, f)
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    t = msg.get("type")
    if t == "get_state":
        print(json.dumps({"id": msg.get("id"), "type": "response", "command": "get_state", "success": True, "data": {"sessionId": "pi-sess-1"}}), flush=True)
    elif t == "prompt":
        print(json.dumps({"id": msg.get("id"), "type": "response", "command": "prompt", "success": True, "data": {"disposition": "started"}}), flush=True)
        print(json.dumps({"type": "message_update", "assistantMessageEvent": {"type": "text_delta", "delta": "done"}}), flush=True)
        print(json.dumps({"type": "agent_settled", "aborted": False}), flush=True)
        break
`
		if err := os.WriteFile(fakePi, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		broker := NewEventBroker()
		defer broker.Close()
		fleet := NewFleetManager(t.TempDir(), "", false, broker)
		gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
		scanner := NewTranscriptScanner(t.TempDir())
		runner := NewThreadRunner(fleet, gov, scanner, broker, false)
		defer runner.Close()

		res, err := runner.piRPC.RunTurn(context.Background(), fleet.LocalSlug(), "thr-pi", "turn-1", cliRunSpec{
			Agent:       AgentPi,
			WorkDir:     t.TempDir(),
			HomeDir:     t.TempDir(),
			Prompt:      "Hello pi",
			SurfaceHint: workspaceSurfaceHint,
		})
		if err != nil || res.ErrMsg != "" {
			t.Fatalf("pi RPC failed: res=%+v err=%v", res, err)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			Argv []string `json:"argv"`
			Env  string   `json:"REPOSE_WORKSPACE"`
		}
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Env != "1" {
			t.Fatalf("REPOSE_WORKSPACE in pi RPC = %q, want 1", rec.Env)
		}
		idx := slices.Index(rec.Argv, "--append-system-prompt")
		if idx < 0 || idx+1 >= len(rec.Argv) || rec.Argv[idx+1] != workspaceSurfaceHint {
			t.Fatalf("pi RPC missing --append-system-prompt hint: %v", rec.Argv)
		}
	})

	t.Run("ACP sends inline hint once on Turn 1, skips Turn 2, and re-sends on stale-session fallback", func(t *testing.T) {
		binDir := t.TempDir()
		logPath := filepath.Join(t.TempDir(), "acp-prompts.jsonl")
		fakeAgy := filepath.Join(binDir, "agy")
		script := `#!/usr/bin/env python3
import json, os, sys
log_path = ` + `"` + logPath + `"` + `
with open(log_path, "a") as f:
    f.write(json.dumps({"event": "start", "REPOSE_WORKSPACE": os.environ.get("REPOSE_WORKSPACE", "")}) + "\n")
next_sid = 0
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    method = msg.get("method", "")
    mid = msg.get("id")
    params = msg.get("params") or {}
    if method == "initialize":
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1, "agentCapabilities": {"loadSession": True}}}), flush=True)
    elif method == "session/new":
        next_sid += 1
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": f"acp-sess-{next_sid}"}}), flush=True)
    elif method == "session/load":
        sid = params.get("sessionId", "")
        if sid == "stale-session":
            print(json.dumps({"jsonrpc": "2.0", "id": mid, "error": {"code": -32000, "message": "session not found"}}), flush=True)
        else:
            print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid}}), flush=True)
    elif method == "session/prompt":
        sid = params.get("sessionId", "")
        blocks = params.get("prompt") or []
        text = "".join(b.get("text", "") for b in blocks if b.get("type") == "text")
        with open(log_path, "a") as f:
            f.write(json.dumps({"sessionId": sid, "text": text}) + "\n")
        print(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "ok"}}}}), flush=True)
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}}), flush=True)
    elif mid is not None:
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}), flush=True)
`
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		broker := NewEventBroker()
		defer broker.Close()
		fleet := NewFleetManager(t.TempDir(), "", false, broker)
		gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
		scanner := NewTranscriptScanner(t.TempDir())
		runner := NewThreadRunner(fleet, gov, scanner, broker, false)
		defer runner.Close()

		workDir := t.TempDir()
		homeDir := t.TempDir()

		// Turn 1 (fresh session): must inject inline hint and report SurfaceHintSent=true.
		r1, err := runner.agyACP.RunTurn(context.Background(), fleet.LocalSlug(), "thr-acp", "t1", cliRunSpec{
			Agent:             AgentAgy,
			WorkDir:           workDir,
			HomeDir:           homeDir,
			Prompt:            "Visualize repose",
			RawPrompt:         "Visualize repose",
			SurfaceHint:       workspaceSurfaceHint,
			InlineSurfaceHint: true,
		})
		if err != nil || r1.ErrMsg != "" || !r1.SurfaceHintSent || r1.SessionID != "acp-sess-1" {
			t.Fatalf("ACP turn 1 failed: res=%+v err=%v", r1, err)
		}

		// Turn 2 (resumed warm session): InlineSurfaceHint=false -> must NOT repeat hint!
		r2, err := runner.agyACP.RunTurn(context.Background(), fleet.LocalSlug(), "thr-acp", "t2", cliRunSpec{
			Agent:             AgentAgy,
			SessionID:         r1.SessionID,
			WorkDir:           workDir,
			HomeDir:           homeDir,
			Prompt:            "Follow-up question",
			RawPrompt:         "Follow-up question",
			SurfaceHint:       workspaceSurfaceHint,
			InlineSurfaceHint: false,
		})
		if err != nil || r2.ErrMsg != "" || r2.SurfaceHintSent {
			t.Fatalf("ACP turn 2 failed: res=%+v err=%v", r2, err)
		}

		// Turn 3 (stale session -> falls back to session/new): MUST inject hint on new session even though InlineSurfaceHint was false!
		r3, err := runner.agyACP.RunTurn(context.Background(), fleet.LocalSlug(), "thr-acp", "t3", cliRunSpec{
			Agent:             AgentAgy,
			SessionID:         "stale-session",
			WorkDir:           workDir,
			HomeDir:           homeDir,
			Prompt:            "After stale fallback",
			RawPrompt:         "After stale fallback",
			SurfaceHint:       workspaceSurfaceHint,
			InlineSurfaceHint: false,
		})
		if err != nil || r3.ErrMsg != "" || !r3.SurfaceHintSent || r3.SessionID != "acp-sess-2" {
			t.Fatalf("ACP stale fallback failed: res=%+v err=%v", r3, err)
		}

		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		var sawEnv bool
		var prompts []string
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var rec map[string]string
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatal(err)
			}
			if rec["event"] == "start" && rec["REPOSE_WORKSPACE"] == "1" {
				sawEnv = true
			}
			if txt, ok := rec["text"]; ok {
				prompts = append(prompts, txt)
			}
		}
		if !sawEnv {
			t.Fatalf("expected REPOSE_WORKSPACE=1 in ACP process env")
		}
		if len(prompts) != 3 {
			t.Fatalf("expected 3 ACP prompts, got %d", len(prompts))
		}
		if !strings.Contains(prompts[0], "<"+workspaceSurfaceHintTag+">") {
			t.Fatalf("Turn 1 prompt missing surface hint: %q", prompts[0])
		}
		if strings.Contains(prompts[1], workspaceSurfaceHintTag) {
			t.Fatalf("Turn 2 prompt must not repeat surface hint: %q", prompts[1])
		}
		if !strings.Contains(prompts[2], "<"+workspaceSurfaceHintTag+">") {
			t.Fatalf("Stale-session fallback prompt missing surface hint: %q", prompts[2])
		}
	})
}

func TestProviderSessionPreservesAndResetsSurfaceHintSent(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	k := threadKey(fleet.LocalSlug(), "thr-hint-state")
	runner.mu.Lock()
	runner.setProviderSessionLocked(k, AgentAgy, "sess-a", 1)
	if runner.providerSessions[k][AgentAgy].SurfaceHintSent {
		t.Fatal("fresh session should start with SurfaceHintSent=false")
	}
	runner.markProviderSurfaceHintSentLocked(k, AgentAgy, "sess-a")
	if !runner.providerSessions[k][AgentAgy].SurfaceHintSent {
		t.Fatal("expected SurfaceHintSent=true after mark")
	}
	// Updating turnCount on the SAME session preserves SurfaceHintSent.
	runner.setProviderSessionLocked(k, AgentAgy, "sess-a", 2)
	if !runner.providerSessions[k][AgentAgy].SurfaceHintSent {
		t.Fatal("updating same session must preserve SurfaceHintSent=true")
	}
	// Rotating to a NEW session resets SurfaceHintSent to false.
	runner.setProviderSessionLocked(k, AgentAgy, "sess-b", 3)
	if runner.providerSessions[k][AgentAgy].SurfaceHintSent {
		t.Fatal("new session ID must reset SurfaceHintSent=false")
	}
	runner.mu.Unlock()
}

// A command of an agent reads BASH_ENV, which brings the machine's current
// secrets, also when the agent gives it a socket as stdin.
func TestAnAgentsShellReadsBashEnv(t *testing.T) {
	bashEnv := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(bashEnv, []byte("LATE=yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	stdin, other := os.NewFile(uintptr(pair[0]), "stdin"), os.NewFile(uintptr(pair[1]), "other")
	defer func() { _ = stdin.Close(); _ = other.Close() }()
	cmd := exec.Command("bash", "-c", "echo $LATE")
	cmd.Env = withWorkspaceEnv([]string{"PATH=" + os.Getenv("PATH"), "BASH_ENV=" + bashEnv})
	cmd.Stdin = stdin
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "yes" {
		t.Errorf("bash read no BASH_ENV: %q %v", out, err)
	}
}
