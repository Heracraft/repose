package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ---------- P0-1 & P2-1: CLI Flag Injection, SessionID Allowlist & Dynamic Gemini Include Dir ----------

func TestCLIFlagInjectionAndSessionIDValidation(t *testing.T) {
	badSessionIDs := []string{
		"--evil-injected-flag",
		"-x",
		"sess;rm -rf /",
		"sess with spaces",
		"sess\nnewline",
		strings.Repeat("a", 129),
	}
	agents := []AgentKind{AgentClaude, AgentCodex, AgentAgy, AgentGemini, AgentOpenCode, AgentPi}

	for _, ag := range agents {
		for _, badID := range badSessionIDs {
			inv := buildStructuredAgentCommand(cliRunSpec{
				Agent:      ag,
				AccessMode: AccessFull,
				SessionID:  badID,
				Prompt:     "hello",
			})
			for _, arg := range inv.Args {
				if arg == badID || strings.Contains(arg, badID) {
					t.Fatalf("agent %s emitted unsafe session ID %q in args %#v", ag, badID, inv.Args)
				}
				if arg == "--resume" || arg == "resume" || arg == "-s" || arg == "--session" || arg == "--fork" {
					t.Fatalf("agent %s emitted resume/fork flag %q for unsafe session ID %q: %#v", ag, arg, badID, inv.Args)
				}
			}
		}
	}

	// Verify leading-dash prompts cannot inject flags into any CLI.
	evilPrompts := []string{"--dangerously-bypass-approvals-and-sandbox", "- fix the bug", "-"}
	for _, prompt := range evilPrompts {
		t.Run("claude_"+prompt, func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{Agent: AgentClaude, AccessMode: AccessFull, Prompt: prompt})
			// Claude always sends the prompt via JSON stdin (--input-format stream-json), never as an argv flag.
			for _, arg := range inv.Args {
				if arg == prompt {
					t.Fatalf("claude leaked prompt into argv: %#v", inv.Args)
				}
			}
			if !strings.Contains(string(inv.StdinPayload), prompt) {
				t.Fatalf("claude stdin payload missing prompt %q: %s", prompt, string(inv.StdinPayload))
			}
		})
		t.Run("codex_"+prompt, func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{Agent: AgentCodex, AccessMode: AccessFull, Prompt: prompt})
			n := len(inv.Args)
			if n < 2 || inv.Args[n-2] != "--" || inv.Args[n-1] != prompt {
				t.Fatalf("codex missing -- terminator before prompt: %#v", inv.Args)
			}
		})
		t.Run("opencode_"+prompt, func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{Agent: AgentOpenCode, AccessMode: AccessFull, Prompt: prompt})
			n := len(inv.Args)
			if n < 2 || inv.Args[n-2] != "--" || inv.Args[n-1] != prompt {
				t.Fatalf("opencode missing -- terminator before prompt: %#v", inv.Args)
			}
		})
		t.Run("pi_"+prompt, func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{
				Agent:       AgentPi,
				AccessMode:  AccessFull,
				Prompt:      prompt,
				Attachments: []AttachmentRef{{Path: "/tmp/custom-paste/a.txt"}},
			})
			n := len(inv.Args)
			if n < 3 || inv.Args[n-3] != "--" || inv.Args[n-2] != "@/tmp/custom-paste/a.txt" || inv.Args[n-1] != prompt {
				t.Fatalf("pi missing -- terminator before @files and prompt: %#v", inv.Args)
			}
		})
		t.Run("gemini_"+prompt, func(t *testing.T) {
			inv := buildStructuredAgentCommand(cliRunSpec{Agent: AgentGemini, AccessMode: AccessFull, Prompt: prompt})
			last := inv.Args[len(inv.Args)-1]
			if last != "-p="+prompt {
				t.Fatalf("gemini must use -p=prompt, got %q in %#v", last, inv.Args)
			}
		})
	}

	// P2-1: Gemini --include-directories derived dynamically from spec.Attachments parent dirs.
	t.Run("gemini derives include-directories dynamically", func(t *testing.T) {
		dirA := filepath.Join(t.TempDir(), "custom-a")
		dirB := filepath.Join(t.TempDir(), "custom-b")
		inv := buildStructuredAgentCommand(cliRunSpec{
			Agent:  AgentGemini,
			Prompt: "check files",
			Attachments: []AttachmentRef{
				{Path: filepath.Join(dirA, "one.txt")},
				{Path: filepath.Join(dirA, "two.txt")},
				{Path: filepath.Join(dirB, "three.txt")},
			},
		})
		var gotDirs []string
		for i := 0; i+1 < len(inv.Args); i++ {
			if inv.Args[i] == "--include-directories" {
				gotDirs = append(gotDirs, inv.Args[i+1])
			}
		}
		wantDirs := []string{dirA, dirB}
		if !reflect.DeepEqual(gotDirs, wantDirs) {
			t.Fatalf("gemini --include-directories = %#v, want %#v (all args: %#v)", gotDirs, wantDirs, inv.Args)
		}
		for _, arg := range inv.Args {
			if arg == "/tmp/repose-paste" {
				t.Fatalf("gemini args should not hardcode /tmp/repose-paste: %#v", inv.Args)
			}
		}
	})
}

// ---------- P0-2: Codex Exec & Resume Across All 3 Access Modes ----------

func TestCodexAllAccessModesNewAndResume(t *testing.T) {
	modes := []struct {
		mode    AccessMode
		wantCfg []string
		forbid  []string
	}{
		{
			mode:    AccessSupervised,
			wantCfg: []string{"-c", `sandbox_mode="danger-full-access"`, "-c", `approval_policy="untrusted"`},
			forbid:  []string{"-s", "--sandbox", "--full-auto", "--dangerously-bypass-approvals-and-sandbox"},
		},
		{
			mode:    AccessPlan,
			wantCfg: []string{"-c", `sandbox_mode="read-only"`},
			forbid:  []string{"-s", "--sandbox", "--full-auto", "--dangerously-bypass-approvals-and-sandbox"},
		},
		{
			mode:    AccessFull,
			wantCfg: []string{"--dangerously-bypass-approvals-and-sandbox"},
			forbid:  []string{"-s", "--sandbox", "--full-auto"},
		},
	}

	for _, tc := range modes {
		for _, sessID := range []string{"", "cx-sess-123"} {
			label := fmt.Sprintf("%s_resume=%v", tc.mode, sessID != "")
			t.Run(label, func(t *testing.T) {
				inv := buildStructuredAgentCommand(cliRunSpec{
					Agent:      AgentCodex,
					AccessMode: tc.mode,
					SessionID:  sessID,
					Prompt:     "- check status",
				})
				if inv.Bin != "codex" {
					t.Fatalf("expected bin codex, got %q", inv.Bin)
				}
				for _, bad := range tc.forbid {
					for _, a := range inv.Args {
						if a == bad {
							t.Fatalf("codex args contain forbidden flag %q: %#v", bad, inv.Args)
						}
					}
				}
				joined := strings.Join(inv.Args, " ")
				if sessID != "" {
					if len(inv.Args) < 3 || inv.Args[0] != "exec" || inv.Args[1] != "resume" || inv.Args[2] != "--json" {
						t.Fatalf("unexpected codex resume prefix: %#v", inv.Args)
					}
					n := len(inv.Args)
					if n < 3 || inv.Args[n-3] != "--" || inv.Args[n-2] != sessID || inv.Args[n-1] != "- check status" {
						t.Fatalf("unexpected codex resume positional tail: %#v", inv.Args)
					}
				} else {
					if len(inv.Args) < 2 || inv.Args[0] != "exec" || inv.Args[1] != "--json" {
						t.Fatalf("unexpected codex exec prefix: %#v", inv.Args)
					}
					n := len(inv.Args)
					if n < 2 || inv.Args[n-2] != "--" || inv.Args[n-1] != "- check status" {
						t.Fatalf("unexpected codex exec positional tail: %#v", inv.Args)
					}
				}
				if len(tc.wantCfg) > 0 {
					wantSub := strings.Join(tc.wantCfg, " ")
					if !strings.Contains(joined, wantSub) {
						t.Fatalf("codex args missing %q: %#v", wantSub, inv.Args)
					}
				}
			})
		}
	}

	// ForkSession with safe SessionID uses `codex exec fork`.
	inv := buildStructuredAgentCommand(cliRunSpec{
		Agent:       AgentCodex,
		AccessMode:  AccessPlan,
		SessionID:   "cx-sess-99",
		ForkSession: true,
		Prompt:      "try alternative",
	})
	if len(inv.Args) < 3 || inv.Args[0] != "exec" || inv.Args[1] != "fork" || inv.Args[2] != "--json" {
		t.Fatalf("expected codex exec fork prefix, got %#v", inv.Args)
	}
}

// ---------- P0-3: Claude Crash During Pending tool_exec Approval ----------

func TestClaudeCrashDuringPendingToolApprovalNoLeakOrZombie(t *testing.T) {
	binDir := t.TempDir()
	fakeClaude := `#!/usr/bin/env bash
read -r _init
echo '{"type":"system","subtype":"init","session_id":"claude-crash-1"}'
echo '{"type":"control_request","request_id":"req-crash-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"rm -rf /tmp/x"},"description":"Run shell command"}}'
exit 1
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	srv := NewServer(Config{
		RepoRoot:      t.TempDir(),
		HomeDir:       t.TempDir(),
		AttachmentDir: t.TempDir(),
		Demo:          false,
	})
	defer srv.Close()

	local := srv.fleet.LocalSlug()
	start := time.Now()
	td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessSupervised,
		Prompt:     "Run something",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var final ThreadDetail
	for time.Now().Before(deadline) {
		got, gerr := srv.runner.GetThread(context.Background(), local, td.ID)
		if gerr == nil && got.Status != "working" && got.Status != "needs_you" {
			final = got
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	elapsed := time.Since(start)
	if final.ID == "" {
		cur, _ := srv.runner.GetThread(context.Background(), local, td.ID)
		t.Fatalf("thread stuck after %v: status=%q bucket=%q pending=%+v", elapsed, cur.Status, cur.Bucket, cur.PendingApprovals)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("expected fast completion (<2s), took %v", elapsed)
	}
	if final.Status != "error" || final.Bucket == BucketNeedsYou {
		t.Fatalf("expected thread exited needs_you cleanly with error status, got status=%q bucket=%q", final.Status, final.Bucket)
	}
	if pending := srv.runner.PendingToolApprovals(local); len(pending) != 0 {
		t.Fatalf("expected 0 pending tool approvals in runner, got %+v", pending)
	}
	for _, a := range final.PendingApprovals {
		if a.Status == "pending" {
			t.Fatalf("expected 0 pending approvals on thread, got %+v", final.PendingApprovals)
		}
	}
	gov := srv.gov.Get(local)
	for _, a := range gov.PendingApprovals {
		if a.Status == "pending" {
			t.Fatalf("expected 0 pending approvals in governance, got %+v", gov.PendingApprovals)
		}
	}
	fleet := srv.buildFleetResponse(context.Background(), nil, srv.runner.ListThreads(context.Background(), "", ""))
	if fleet.NeedsYouCount != 0 {
		t.Fatalf("expected fleet NeedsYouCount=0, got %d", fleet.NeedsYouCount)
	}
}

// ---------- P0-4 & P1-10: CancelTurn, Steer, RerunTurn Clear Ghost tool_exec Approvals & governance.updated SSE ----------

func TestCancelSteerAndRerunClearGhostToolApprovalsAndGovSSE(t *testing.T) {
	binDir := t.TempDir()
	// First invocation emits control_request and blocks waiting for decision on stdin.
	// Marker file tracks subsequent invocations so steer/rerun complete cleanly!
	markerFile := filepath.Join(t.TempDir(), "block-mode")
	if err := os.WriteFile(markerFile, []byte("block"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeClaude := `#!/usr/bin/env bash
read -r _init
if [ -f "` + markerFile + `" ]; then
  echo '{"type":"system","subtype":"init","session_id":"claude-ghost-1"}'
  echo '{"type":"control_request","request_id":"req-ghost-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},"description":"Run ls"}}'
  read -r _resp || true
  sleep 30
  exit 0
fi
echo '{"type":"system","subtype":"init","session_id":"claude-ghost-2"}'
echo '{"type":"assistant","message":{"id":"m2","content":[{"type":"text","text":"Replacement done."}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"Replacement done."}'
`
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	assertZeroPending := func(t *testing.T, srv *Server, local, threadID string) {
		t.Helper()
		if p := srv.runner.PendingToolApprovals(local); len(p) != 0 {
			t.Fatalf("runner still has pending tool approvals: %+v", p)
		}
		td, err := srv.runner.GetThread(context.Background(), local, threadID)
		if err != nil {
			t.Fatalf("GetThread: %v", err)
		}
		for _, a := range td.PendingApprovals {
			if a.Status == "pending" {
				t.Fatalf("GetThread still has pending approval: %+v", td.PendingApprovals)
			}
		}
		for _, turn := range td.Turns {
			if turn.Approval != nil && turn.Approval.Status == "pending" {
				t.Fatalf("turn %s still has pending approval: %+v", turn.ID, turn.Approval)
			}
		}
		gov := srv.gov.Get(local)
		for _, a := range gov.PendingApprovals {
			if a.Status == "pending" {
				t.Fatalf("GetGovernance still has pending approval: %+v", gov.PendingApprovals)
			}
		}
		fleet := srv.buildFleetResponse(context.Background(), nil, srv.runner.ListThreads(context.Background(), "", ""))
		if fleet.NeedsYouCount != 0 {
			t.Fatalf("Fleet NeedsYouCount = %d, want 0", fleet.NeedsYouCount)
		}
	}

	waitForPending := func(t *testing.T, srv *Server, local string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if len(srv.runner.PendingToolApprovals(local)) > 0 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for pending tool_exec approval")
	}

	for _, action := range []string{"cancel", "steer", "rerun"} {
		t.Run(action, func(t *testing.T) {
			if err := os.WriteFile(markerFile, []byte("block"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := NewServer(Config{
				RepoRoot:      t.TempDir(),
				HomeDir:       t.TempDir(),
				AttachmentDir: t.TempDir(),
				Demo:          false,
			})
			defer srv.Close()
			local := srv.fleet.LocalSlug()

			sub, unsub := srv.broker.Subscribe()
			defer unsub()

			td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
				Agent:      AgentClaude,
				AccessMode: AccessSupervised,
				Prompt:     "First turn",
			})
			if err != nil {
				t.Fatalf("CreateThread: %v", err)
			}
			waitForPending(t, srv, local)

			// P1-10: While tool_exec approval is pending, a governance mutation must emit
			// governance.updated SSE that STILL includes the live tool_exec approval!
			drainCh := func() {
				for {
					select {
					case <-sub:
					default:
						return
					}
				}
			}
			drainCh()
			if _, err := srv.gov.SetPreferences(local, MachinePreferences{NotifyWhenAway: true}); err != nil {
				t.Fatalf("SetPreferences: %v", err)
			}
			sawToolApprovalInGovSSE := false
			select {
			case ev := <-sub:
				if ev.Type == "governance.updated" {
					if g, ok := ev.Payload.(MachineGovernance); ok {
						for _, a := range g.PendingApprovals {
							if a.Kind == "tool_exec" && a.Status == "pending" {
								sawToolApprovalInGovSSE = true
							}
						}
					}
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for governance.updated SSE")
			}
			if !sawToolApprovalInGovSSE {
				t.Fatal("P1-10 regression: governance.updated SSE wiped active tool_exec approval")
			}

			drainCh()
			// Allow replacement turn (for steer/rerun) to finish cleanly.
			_ = os.Remove(markerFile)

			switch action {
			case "cancel":
				if _, err := srv.runner.CancelTurn(context.Background(), local, td.ID); err != nil {
					t.Fatalf("CancelTurn: %v", err)
				}
			case "steer":
				if _, err := srv.runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
					Text: "Steered prompt",
					Mode: "steer",
				}); err != nil {
					t.Fatalf("SendMessage(steer): %v", err)
				}
			case "rerun":
				if _, err := srv.runner.RerunTurn(context.Background(), local, td.ID, 0, RerunTurnRequest{
					Text: "Rerun prompt",
				}); err != nil {
					t.Fatalf("RerunTurn: %v", err)
				}
			}

			// Verify approval.updated (status=denied) and fleet.updated SSE events fired.
			var sawApprovalDenied, sawFleetUpdated bool
			evDeadline := time.After(time.Second)
			for !sawApprovalDenied || !sawFleetUpdated {
				select {
				case ev := <-sub:
					if ev.Type == "approval.updated" {
						if ap, ok := ev.Payload.(PendingApproval); ok && ap.Status == "denied" {
							sawApprovalDenied = true
						}
					}
					if ev.Type == "fleet.updated" {
						sawFleetUpdated = true
					}
				case <-evDeadline:
					t.Fatalf("missing SSE events after %s: approvalDenied=%v fleetUpdated=%v", action, sawApprovalDenied, sawFleetUpdated)
				}
			}

			// Wait for replacement turn on steer/rerun to finish.
			if action != "cancel" {
				dl := time.Now().Add(2 * time.Second)
				for time.Now().Before(dl) {
					cur, _ := srv.runner.GetThread(context.Background(), local, td.ID)
					if cur.Status != "working" {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
			}

			assertZeroPending(t, srv, local, td.ID)
		})
	}
}

// ---------- P0-5 & P1-12: Persisted Schedules, Strict Validation, Scheduler Loop, Run Status & Webhook Isolation ----------

func TestPersistedSchedulesSchedulerLoopValidationAndRunStatus(t *testing.T) {
	t.Run("strict schedule validation", func(t *testing.T) {
		validSpecs := []string{
			"hourly", "daily", "weekly", "monthly",
			"every 15m", "every 2h", "daily 08:00 UTC", "daily 23:59",
			"0 9 * * 1-5", "*/15 * * * *", "0 0 1,15 * *", "30 4 * * 0", "30 4 * * 7",
			"*:0/15", "*:5/10", "*-*-* 03:00", "*-*-* 03:00:00",
			"Mon..Fri 09:00", "Mon,Wed,Fri 08:30:00", "Sun 00:00",
		}
		for _, spec := range validSpecs {
			if err := validateScheduleSpec(spec); err != nil {
				t.Errorf("expected valid spec %q, got error: %v", spec, err)
			}
		}

		invalidSpecs := []string{
			"", ":", "foo:bar", "99:99", "25:00",
			"999 999 999 999 999", "--- --- --- --- ---",
			"60 * * * *", "* 24 * * *", "0 0 0 * *", "0 0 * 13 *", "0 0 * * 8",
			"*/0 * * * *", "5-2 * * * *", "1,,2 * * * *",
			"*-*-* 25:00", "*:0/0", "*:60/5",
			"Mon..Foo 09:00", "Mon 99:00", "every 0m", "every 5d",
			"hourly; rm -rf /",
		}
		for _, spec := range invalidSpecs {
			if err := validateScheduleSpec(spec); err == nil {
				t.Errorf("expected invalid spec %q to fail validation", spec)
			}
		}
	})

	t.Run("persistence across restart", func(t *testing.T) {
		trigPath := filepath.Join(t.TempDir(), "workspace-triggers.json")
		gm1 := NewGovernanceManager("kanali", false, nil)
		gm1.ConfigureTriggersPersistence(trigPath)

		created, err := gm1.CreateTrigger("kanali", "Nightly checks", "0 3 * * *", "claude", "Run full audit")
		if err != nil {
			t.Fatalf("CreateTrigger: %v", err)
		}
		// Delete a second trigger and verify the deletion persists too.
		doomed, err := gm1.CreateTrigger("kanali", "Weekly sweep", "0 4 * * 1", "claude", "Sweep")
		if err != nil {
			t.Fatalf("CreateTrigger: %v", err)
		}
		if err := gm1.DeleteTrigger("kanali", doomed.ID); err != nil {
			t.Fatalf("DeleteTrigger: %v", err)
		}

		// Verify file mode is 0600.
		info, err := os.Stat(trigPath)
		if err != nil {
			t.Fatalf("stat triggers file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected triggers file mode 0600, got %04o", perm)
		}

		// Reload in a brand new GovernanceManager (simulating restart).
		gm2 := NewGovernanceManager("kanali", false, nil)
		gm2.ConfigureTriggersPersistence(trigPath)

		got, ok := gm2.FindTrigger("kanali", created.ID)
		if !ok {
			t.Fatalf("persisted trigger %s lost after restart", created.ID)
		}
		if got.Name != "Nightly checks" || got.Spec != "0 3 * * *" || !got.Enabled {
			t.Fatalf("unexpected reloaded trigger: %+v", got)
		}
		if p := gm2.TriggerPrompt("kanali", created.ID); p != "Run full audit" {
			t.Fatalf("persisted prompt lost after restart: got %q", p)
		}
		if _, exists := gm2.FindTrigger("kanali", doomed.ID); exists {
			t.Fatal("deleted trigger reappeared after restart")
		}
	})

	t.Run("demo fixtures never reach the triggers file", func(t *testing.T) {
		trigPath := filepath.Join(t.TempDir(), "workspace-triggers.json")
		demo := NewGovernanceManager("kanali", true, nil)
		demo.ConfigureTriggersPersistence(trigPath)
		if err := demo.DeleteTrigger("kanali", demoTriggerNightlyAudit); err != nil {
			t.Fatalf("DeleteTrigger: %v", err)
		}
		if _, err := os.Stat(trigPath); !os.IsNotExist(err) {
			t.Fatalf("demo manager wrote the triggers file (stat err = %v)", err)
		}
	})

	t.Run("due-time matching and at-most-once firing", func(t *testing.T) {
		gm := NewGovernanceManager("kanali", false, nil)
		t1, err := gm.CreateTrigger("kanali", "Quarter hour", "*/15 * * * *", "claude", "check metrics")
		if err != nil {
			t.Fatal(err)
		}
		t2, err := gm.CreateTrigger("kanali", "Weekday 09:00", "Mon..Fri 09:00", "claude", "morning standup")
		if err != nil {
			t.Fatal(err)
		}
		tDisabled, err := gm.CreateTrigger("kanali", "Paused job", "* * * * *", "claude", "never run")
		if err != nil {
			t.Fatal(err)
		}
		off := false
		if _, err := gm.UpdateTrigger("kanali", tDisabled.ID, &off, nil, nil); err != nil {
			t.Fatal(err)
		}

		// Monday 2026-12-07 09:00 UTC -> both t1 (min 00) and t2 (Mon 09:00) are due; tDisabled is NOT.
		since := time.Date(2026, 12, 7, 8, 59, 30, 0, time.UTC)
		now := time.Date(2026, 12, 7, 9, 0, 10, 0, time.UTC)
		due := gm.ClaimDueScheduledTriggers(since, now)
		if len(due) != 2 {
			t.Fatalf("expected 2 due triggers at Mon 09:00, got %d: %+v", len(due), due)
		}
		ids := map[string]bool{due[0].Trigger.ID: true, due[1].Trigger.ID: true}
		if !ids[t1.ID] || !ids[t2.ID] || ids[tDisabled.ID] {
			t.Fatalf("unexpected due trigger IDs: %+v", ids)
		}

		// Second tick within the same minute window MUST NOT double-fire!
		dueAgain := gm.ClaimDueScheduledTriggers(since, time.Date(2026, 12, 7, 9, 0, 40, 0, time.UTC))
		if len(dueAgain) != 0 {
			t.Fatalf("expected 0 triggers on second tick in same minute, got %+v", dueAgain)
		}

		// Sunday 2026-12-06 09:00 UTC -> only t1 matches (t2 is Mon..Fri).
		gmSun := NewGovernanceManager("kanali", false, nil)
		tSun1, _ := gmSun.CreateTrigger("kanali", "Quarter", "*:0/15", "claude", "check")
		_, _ = gmSun.CreateTrigger("kanali", "Weekdays", "Mon..Fri 09:00", "claude", "standup")
		dueSun := gmSun.ClaimDueScheduledTriggers(
			time.Date(2026, 12, 6, 8, 59, 0, 0, time.UTC),
			time.Date(2026, 12, 6, 9, 0, 5, 0, time.UTC),
		)
		if len(dueSun) != 1 || dueSun[0].Trigger.ID != tSun1.ID {
			t.Fatalf("expected only *:0/15 due on Sunday 09:00, got %+v", dueSun)
		}
	})

	t.Run("FireTrigger records error status on failed CLI and never clobbers webhooks", func(t *testing.T) {
		binDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/usr/bin/env bash\necho 'boom' >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

		srv := NewServer(Config{
			RepoRoot:      t.TempDir(),
			HomeDir:       t.TempDir(),
			AttachmentDir: t.TempDir(),
			Demo:          true,
		})
		defer srv.Close()
		local := srv.fleet.LocalSlug()

		// Snapshot original webhook LastDeliveryAt before firing a schedule trigger.
		govBefore := srv.gov.Get(local)
		if len(govBefore.Webhooks) == 0 {
			t.Fatal("expected demo webhooks on local machine")
		}
		origWHDelivery := make(map[string]string, len(govBefore.Webhooks))
		for _, wh := range govBefore.Webhooks {
			origWHDelivery[wh.ID] = wh.LastDeliveryAt
		}

		trg, err := srv.gov.CreateTrigger(local, "Failing job", "hourly", "claude", "run failing check")
		if err != nil {
			t.Fatal(err)
		}
		res, err := srv.runner.FireTrigger(context.Background(), local, trg.ID, FireTriggerRequest{})
		if err != nil {
			t.Fatalf("FireTrigger: %v", err)
		}

		// Wait until trigger run status settles from "running".
		deadline := time.Now().Add(3 * time.Second)
		var finalStatus string
		for time.Now().Before(deadline) {
			if found, ok := srv.gov.FindTrigger(local, trg.ID); ok && found.LastRun != nil && found.LastRun.Status != "running" {
				finalStatus = found.LastRun.Status
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if finalStatus != "error" {
			t.Fatalf("expected failed trigger run status=\"error\", got %q (thread %s)", finalStatus, res.ThreadID)
		}

		// Verify schedule run did NOT clobber any webhook LastDeliveryAt.
		govAfter := srv.gov.Get(local)
		for _, wh := range govAfter.Webhooks {
			if wh.LastDeliveryAt != origWHDelivery[wh.ID] {
				t.Fatalf("schedule trigger clobbered webhook %s LastDeliveryAt: %q -> %q", wh.ID, origWHDelivery[wh.ID], wh.LastDeliveryAt)
			}
		}
	})
}

// ---------- P0-6 & P2-3: Attachment Store Hardening ----------

func TestAttachmentStoreHardeningIDORSymlinkMIMEAndSecrets(t *testing.T) {
	t.Run("cross-machine IDOR rejected in Open, Resolve, and HTTP ServeAttachment", func(t *testing.T) {
		srv := newUpgradeTestServer(t, true)
		defer srv.Close()
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()

		machineA := srv.fleet.LocalSlug()
		machineB := "billing-api"

		pngBytes := makeTestPNG(t, 12, 12)
		att, err := srv.attachments.Save(machineA, "secret-shot.png", bytes.NewReader(pngBytes))
		if err != nil {
			t.Fatalf("Save on machineA: %v", err)
		}

		// Same machine succeeds.
		if _, err := srv.attachments.Open(machineA, att.ID); err != nil {
			t.Fatalf("Open on owning machineA failed: %v", err)
		}
		// Different machine MUST fail in Open, Resolve, and HTTP GET.
		if _, err := srv.attachments.Open(machineB, att.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected ErrAttachmentNotFound on cross-machine Open, got %v", err)
		}
		if _, err := srv.attachments.Resolve(machineB, att.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected ErrAttachmentNotFound on cross-machine Resolve, got %v", err)
		}
		resp, err := http.Get(ts.URL + "/api/v1/machines/" + machineB + "/attachments/" + att.ID)
		if err != nil {
			t.Fatalf("GET cross-machine: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for cross-machine attachment GET, got %d", resp.StatusCode)
		}
	})

	t.Run("symlink file and symlink baseDir rejected", func(t *testing.T) {
		base := t.TempDir()
		store := NewAttachmentStore(base)
		mdir := filepath.Join(base, "kanali")
		if err := os.MkdirAll(mdir, 0o700); err != nil {
			t.Fatal(err)
		}
		secretFile := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(secretFile, []byte("top secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		symlinkID := "att-0123456789abcdef"
		linkPath := filepath.Join(mdir, symlinkID+"-leak.txt")
		if err := os.Symlink(secretFile, linkPath); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Open("kanali", symlinkID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected symlink attachment rejected with ErrAttachmentNotFound, got %v", err)
		}

		// Symlinked baseDir must also be rejected on Save and Open.
		realDir := t.TempDir()
		linkBase := filepath.Join(t.TempDir(), "paste-link")
		if err := os.Symlink(realDir, linkBase); err != nil {
			t.Fatal(err)
		}
		linkStore := NewAttachmentStore(linkBase)
		if _, err := linkStore.Save("kanali", "ok.txt", strings.NewReader("hello")); !errors.Is(err, ErrAttachmentBlocked) {
			t.Fatalf("expected ErrAttachmentBlocked for symlink baseDir, got %v", err)
		}
	})

	t.Run("fake .png (SVG, text, truncated magic) never marked IsImage", func(t *testing.T) {
		store := NewAttachmentStore(t.TempDir())
		fakeCases := []struct {
			name string
			body []byte
		}{
			{"payload.png", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
			{"plain.png", []byte("just plain text masquerading as a png")},
			{"trunc.png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}},
		}
		for _, tc := range fakeCases {
			att, err := store.Save("kanali", tc.name, bytes.NewReader(tc.body))
			if err != nil {
				t.Fatalf("Save %s: %v", tc.name, err)
			}
			if att.IsImage || att.Kind == "image" || isSafeRasterImageMIME(att.MIME) {
				t.Fatalf("fake raster %s must NOT be classified as image: %+v", tc.name, att)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, att.PreviewURL, nil)
			if err := store.ServeAttachment(rec, req, "kanali", att.ID); err != nil {
				t.Fatalf("ServeAttachment %s: %v", tc.name, err)
			}
			if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;") {
				t.Fatalf("expected attachment disposition for fake %s, got %q", tc.name, rec.Header().Get("Content-Disposition"))
			}
			if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
				t.Fatalf("expected sandbox CSP for fake %s, got %q", tc.name, rec.Header().Get("Content-Security-Policy"))
			}
		}
	})

	t.Run("expanded secret filename and 4KB key header blocking", func(t *testing.T) {
		store := NewAttachmentStore(t.TempDir())
		for _, name := range []string{"prod.env", "test.env", "staging.env.local"} {
			if _, err := store.Save("kanali", name, strings.NewReader("API_KEY=123")); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("expected ErrAttachmentBlocked for %q, got %v", name, err)
			}
		}

		// AGE secret key and PuTTY private key headers.
		for i, body := range []string{
			"AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ",
			"PuTTY-User-Key-File-2: ssh-rsa\nEncryption: none\n",
			// Combined cert (>1200 bytes) followed by RSA private key within 4096-byte sniff window!
			"-----BEGIN CERTIFICATE-----\n" + strings.Repeat("A", 1400) + "\n-----END CERTIFICATE-----\n-----BEGIN RSA PRIVATE KEY-----\nMIIE...\n",
		} {
			if _, err := store.Save("kanali", fmt.Sprintf("key-%d.txt", i), strings.NewReader(body)); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("expected ErrAttachmentBlocked for key body #%d, got %v", i, err)
			}
		}
	})
}

// ---------- P1-1: Superseded Turn Cannot Clobber Replacement or Drain Queue ----------

func TestSupersededTurnCannotClobberReplacementOrDrainQueue(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	k := threadKey(local, "thr-race")
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:      "thr-race",
			Machine: local,
			Status:  "working",
			Bucket:  BucketActive,
		},
		Turns: []Turn{
			{ID: "turn-old", Index: 0, Prompt: "old", Streaming: false},
			{ID: "turn-new", Index: 1, Prompt: "new", Streaming: true},
		},
		Queue: []QueuedMessage{
			{ID: "q-keep", Text: "follow up"},
		},
	}
	runner.mu.Lock()
	runner.managed[k] = td
	runner.active[k] = &activeRun{turnID: "turn-new", cancel: func() {}}
	runner.mu.Unlock()

	// Superseded turn-old calls finishTurn and finishTurnError -> BOTH must be no-ops!
	runner.finishTurn(local, "thr-race", "turn-old", 100, 10, 5, "")
	runner.finishTurnError(local, "thr-race", "turn-old", 100, 10, 5, "stale error")

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if runner.active[k] == nil || runner.active[k].turnID != "turn-new" {
		t.Fatalf("superseded turn clobbered r.active: %+v", runner.active[k])
	}
	if td.Status != "working" || td.Bucket != BucketActive {
		t.Fatalf("superseded turn clobbered thread state: status=%q bucket=%q", td.Status, td.Bucket)
	}
	if len(td.Queue) != 1 || td.Queue[0].ID != "q-keep" {
		t.Fatalf("superseded turn drained queue prematurely: %+v", td.Queue)
	}
}

// ---------- P1-2: Claude Stream Consumer Deduplicates stream_event + assistant ----------

func TestClaudeStreamNoDuplicateTextOrThinking(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	k := threadKey(local, "thr-dedup")
	runner.mu.Lock()
	runner.managed[k] = &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-dedup", Machine: local, Status: "working", Bucket: BucketActive},
		Turns:         []Turn{{ID: "turn-1", Index: 0, Streaming: true, Steps: []ToolStep{}}},
	}
	runner.mu.Unlock()

	stream := strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_01"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Deep thought."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"text"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Final answer."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":1}}`,
		`{"type":"assistant","message":{"id":"msg_01","content":[{"type":"thinking","thinking":"Deep thought."},{"type":"text","text":"Final answer."}],"usage":{"input_tokens":100,"output_tokens":20}}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"Final answer."}`,
	}, "\n") + "\n"

	done := make(chan struct{})
	close(done)
	res := runner.consumeClaudeStreamJSON(context.Background(), strings.NewReader(stream), nil, done, local, "thr-dedup", "turn-1", t.TempDir(), t.TempDir())
	if res.ErrMsg != "" {
		t.Fatalf("unexpected err: %q", res.ErrMsg)
	}

	td, err := runner.GetThread(context.Background(), local, "thr-dedup")
	if err != nil {
		t.Fatal(err)
	}
	if td.Turns[0].AssistantMD != "Final answer." {
		t.Fatalf("expected deduplicated AssistantMD %q, got %q", "Final answer.", td.Turns[0].AssistantMD)
	}
	thinkCount := 0
	for _, st := range td.Turns[0].Steps {
		if st.Kind == "think" {
			thinkCount++
		}
	}
	if thinkCount != 1 {
		t.Fatalf("expected exactly 1 thinking step, got %d (%+v)", thinkCount, td.Turns[0].Steps)
	}
}

// ---------- P1-3: Oversized (>8 MiB) and Raw JSON Lines Never Dumped Into AssistantMD ----------

func TestOversizedAndRawJSONLinesNotDumpedToAssistantMD(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), t.TempDir(), false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(t.TempDir()), broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	k := threadKey(local, "thr-bigjson")
	runner.mu.Lock()
	runner.managed[k] = &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-bigjson", Machine: local, Status: "working", Bucket: BucketActive},
		Turns:         []Turn{{ID: "turn-1", Index: 0, Streaming: true, Steps: []ToolStep{}}},
	}
	runner.mu.Unlock()

	// Build a >8 MiB JSON line + untyped JSON object + malformed JSON + valid assistant message.
	var payload bytes.Buffer
	payload.WriteString(`{"type":"user","blob":"`)
	payload.Write(bytes.Repeat([]byte("X"), (8<<20)+1024))
	payload.WriteString("\"}\n")
	payload.WriteString("{\"untyped_debug\":true,\"secret\":123}\n")
	payload.WriteString("{\"broken_json\":\n")
	payload.WriteString("{\"type\":\"assistant\",\"message\":{\"id\":\"m1\",\"content\":[{\"type\":\"text\",\"text\":\"Clean reply.\"}]}}\n")

	done := make(chan struct{})
	close(done)
	_ = runner.consumeClaudeStreamJSON(context.Background(), &payload, nil, done, local, "thr-bigjson", "turn-1", t.TempDir(), t.TempDir())

	td, err := runner.GetThread(context.Background(), local, "thr-bigjson")
	if err != nil {
		t.Fatal(err)
	}
	if td.Turns[0].AssistantMD != "Clean reply." {
		t.Fatalf("raw/truncated JSON leaked into AssistantMD: got len=%d preview=%q", len(td.Turns[0].AssistantMD), truncateUTF8(td.Turns[0].AssistantMD, 200))
	}
}

// ---------- P1-4: RerunTurn (turnIndex > 0) Rewinds CLI Session & Injects Surviving Prior Context ----------

func TestRerunTurnRewindsCLISessionAndInjectsPriorContext(t *testing.T) {
	binDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "codex-args.log")
	fakeCodex := `#!/usr/bin/env bash
printf '===INVOCATION===\n%s\n' "$*" >> "` + argsLog + `"
echo '{"type":"thread.started","thread_id":"cx-sess-live"}'
echo '{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Acknowledged."}}'
echo '{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":10}}'
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(fakeCodex), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	srv := NewServer(Config{
		RepoRoot:      t.TempDir(),
		HomeDir:       t.TempDir(),
		AttachmentDir: t.TempDir(),
		Demo:          false,
	})
	defer srv.Close()
	local := srv.fleet.LocalSlug()

	waitIdle := func(id string) ThreadDetail {
		t.Helper()
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			got, err := srv.runner.GetThread(context.Background(), local, id)
			if err == nil && got.Status != "working" {
				return got
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for thread %s", id)
		return ThreadDetail{}
	}

	td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentCodex,
		AccessMode: AccessFull,
		Prompt:     "Alpha initial prompt",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(td.ID)

	if _, err := srv.runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "Beta discarded turn", Mode: "send"}); err != nil {
		t.Fatal(err)
	}
	waitIdle(td.ID)

	rerun, err := srv.runner.RerunTurn(context.Background(), local, td.ID, 1, RerunTurnRequest{Text: "Gamma edited turn"})
	if err != nil {
		t.Fatalf("RerunTurn(1): %v", err)
	}
	waitIdle(td.ID)

	// UI-stored turn prompt must stay clean ("Gamma edited turn").
	if len(rerun.Turns) != 2 || rerun.Turns[1].Prompt != "Gamma edited turn" {
		t.Fatalf("expected clean stored turn prompt, got %+v", rerun.Turns)
	}

	rawLog, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	invocations := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(rawLog)), "===INVOCATION===\n"), "===INVOCATION===\n")
	if len(invocations) < 3 {
		t.Fatalf("expected 3 codex invocations, got %d:\n%s", len(invocations), string(rawLog))
	}
	rerunInvocation := invocations[len(invocations)-1]
	if strings.Contains(rerunInvocation, "resume") || strings.Contains(rerunInvocation, "cx-sess-live") {
		t.Fatalf("rerun(1) must NOT resume stale session carrying discarded turns: %q", rerunInvocation)
	}
	if !strings.Contains(rerunInvocation, "Alpha initial prompt") || !strings.Contains(rerunInvocation, "Gamma edited turn") {
		t.Fatalf("rerun(1) CLI prompt missing surviving turn 0 context or edited prompt: %q", rerunInvocation)
	}
	if strings.Contains(rerunInvocation, "Beta discarded turn") {
		t.Fatalf("rerun(1) CLI prompt leaked discarded turn text: %q", rerunInvocation)
	}
}

// ---------- P1-5: SSRF Redirect Bypass Blocked in ScreenshotCapturer ----------

func TestScreenshotCapturerBlocksCDPRedirects(t *testing.T) {
	redirectTargetHit := false
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHit = true
		_, _ = io.WriteString(w, `[]`)
	}))
	defer targetSrv.Close()

	cdpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL, http.StatusFound)
	}))
	defer cdpSrv.Close()

	cap := NewScreenshotCapturer()
	_, _, _, err := cap.CaptureBrowserScreenshot(context.Background(), cdpSrv.URL)
	if err == nil {
		t.Fatal("expected error when CDP /json returns 302 redirect")
	}
	if redirectTargetHit {
		t.Fatal("SSRF regression: ScreenshotCapturer followed HTTP redirect on CDP /json")
	}
}

// ---------- P1-6 & P1-9: DeleteQueued 404 on Missing QID & PlanReady Cleared on Revise ----------

func TestDeleteQueuedMissingReturns404AndPlanReadyClearedOnRevise(t *testing.T) {
	srv := newUpgradeTestServer(t, false)
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// Create a Plan-mode thread and let turn 0 finish -> PlanReady must become true.
	createResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessPlan,
		Prompt:     "Draft migration plan",
	})
	var created struct {
		Thread ThreadDetail `json:"thread"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	_ = createResp.Body.Close()

	afterTurn0 := waitForThreadIdle(t, ts.URL, local, created.Thread.ID)
	if len(afterTurn0.Turns) != 1 || !afterTurn0.Turns[0].PlanReady {
		t.Fatalf("expected turn 0 PlanReady=true in plan mode, got %+v", afterTurn0.Turns)
	}

	// P1-6: Deleting a non-existent / already-drained queue ID must return 404 Not Found.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/machines/"+local+"/threads/"+created.Thread.ID+"/queue/q-nonexistent", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE missing queue item: %v", err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for missing qid, got %d", delResp.StatusCode)
	}

	// P1-9: Sending a revision follow-up (ApprovePlan=false) must clear PlanReady on turn 0.
	revResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads/"+created.Thread.ID+"/messages", SendMessageRequest{
		Text:        "Revise step 2 to keep zero downtime",
		Mode:        "send",
		ApprovePlan: false,
	})
	var revised struct {
		Thread ThreadDetail `json:"thread"`
	}
	_ = json.NewDecoder(revResp.Body).Decode(&revised)
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK for revise message, got %d", revResp.StatusCode)
	}
	if len(revised.Thread.Turns) < 2 || revised.Thread.Turns[0].PlanReady {
		t.Fatalf("P1-9 regression: turn 0 PlanReady not cleared on revision dispatch: %+v", revised.Thread.Turns)
	}
	waitForThreadIdle(t, ts.URL, local, created.Thread.ID)
}
