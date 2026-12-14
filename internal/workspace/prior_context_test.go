package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPriorContextSummaryKeepsMostRecentTurnsAndAccurateHeader(t *testing.T) {
	turns := make([]Turn, 72)
	for i := range turns {
		turns[i] = Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("User prompt %d: %s", i+1, strings.Repeat("context ", 30)),
			AssistantMD: fmt.Sprintf("Assistant reply %d: %s Closing check %d?", i+1, strings.Repeat("detail ", 50), i+1),
		}
	}
	turns[71].Prompt = `checkout "Repose outreach" on obsidian`
	turns[71].AssistantMD = "Reviewed outreach table.\n\nWant to draft the remaining 8 messages to finish today's batch of 10?"

	summary := buildPriorTurnsContextSummary(turns)
	if summary == "" {
		t.Fatal("expected non-empty summary")
	}
	if len(summary) > priorCtxMaxTotalBytes {
		t.Fatalf("summary exceeded max bytes: got %d, want <= %d", len(summary), priorCtxMaxTotalBytes)
	}
	if !utf8.ValidString(summary) {
		t.Fatalf("summary contains invalid UTF-8")
	}
	if !strings.Contains(summary, "Want to draft the remaining 8 messages to finish today's batch of 10?") {
		t.Fatalf("latest turn closing question missing from summary:\n%s", summary)
	}
	if !strings.Contains(summary, `Turn 72 — User: checkout "Repose outreach" on obsidian`) {
		t.Fatalf("latest turn prompt missing from summary:\n%s", summary)
	}
	if strings.Contains(summary, "Turn 1 — User:") {
		t.Fatalf("expected oldest turns to be omitted on 72-turn thread, got Turn 1 in summary:\n%s", summary)
	}

	re := regexp.MustCompile(`^Context summary from recent turns (\d+)\.\.(\d+) of this Workspace thread:\n`)
	m := re.FindStringSubmatch(summary)
	if m == nil {
		t.Fatalf("header did not match truthful omitted-turns format, got:\n%s", summary[:min(len(summary), 200)])
	}
	firstNum, _ := strconv.Atoi(m[1])
	lastNum, _ := strconv.Atoi(m[2])
	if lastNum != 72 || firstNum <= 1 || firstNum >= 72 {
		t.Fatalf("unexpected header range %d..%d", firstNum, lastNum)
	}
	firstMarker := fmt.Sprintf("Turn %d — User:", firstNum)
	prevMarker := fmt.Sprintf("Turn %d — User:", firstNum-1)
	if !strings.Contains(summary, firstMarker) {
		t.Fatalf("header claimed Turn %d is first included, but %q not found", firstNum, firstMarker)
	}
	if strings.Contains(summary, prevMarker) {
		t.Fatalf("omitted Turn %d unexpectedly present in summary", firstNum-1)
	}
	if !strings.HasSuffix(summary, priorCtxFooter) {
		t.Fatalf("footer was clipped or missing; tail=%q", summary[max(0, len(summary)-100):])
	}

	// Included turns must be ordered oldest-to-newest.
	idxFirst := strings.Index(summary, firstMarker)
	idx71 := strings.Index(summary, "Turn 71 — User:")
	idx72 := strings.Index(summary, "Turn 72 — User:")
	if idxFirst < 0 || idx71 < 0 || idx72 < 0 || idxFirst > idx71 || idx71 >= idx72 {
		t.Fatalf("turns out of chronological order (first=%d, idx71=%d, idx72=%d)", idxFirst, idx71, idx72)
	}
}

func TestPriorContextSummaryPreservesClosingQuestionWhenLatestReplyIsLong(t *testing.T) {
	opening := "OPENING_ANALYSIS: Here is the diagnosis of the outreach workflow."
	closing := "CLOSING_QUESTION: Should we send the remaining 8 outreach DMs now?"
	middle := strings.Repeat("Intermediate notes about messaging cadence and channels. ", 160) // ~9 KB
	turns := []Turn{
		{
			Index:       0,
			Prompt:      "Review outreach",
			AssistantMD: opening + "\n\n" + middle + "\n\n" + closing,
		},
	}

	summary := buildPriorTurnsContextSummary(turns)
	if !strings.Contains(summary, opening) {
		t.Fatalf("expected opening context preserved in middle-truncated latest reply:\n%s", summary)
	}
	if !strings.Contains(summary, closing) {
		t.Fatalf("expected closing question preserved in middle-truncated latest reply:\n%s", summary)
	}
	if !strings.Contains(summary, "\n[...]\n") {
		t.Fatalf("expected calm middle condensation marker on >4KB latest reply")
	}
	if !strings.HasPrefix(summary, "Context summary from earlier in this Workspace thread (turns 1..1):\n") {
		t.Fatalf("expected exact header for single-turn thread, got %q", summary[:min(len(summary), 100)])
	}
	if !strings.HasSuffix(summary, priorCtxFooter) {
		t.Fatalf("expected intact footer, tail=%q", summary[max(0, len(summary)-100):])
	}
}

func TestPriorContextSummaryPreservesLastSubstantiveReplyBehindNonSubstantiveTurns(t *testing.T) {
	substantiveOpening := "SUBSTANTIVE_START: Root cause found in runner."
	substantiveClosing := "SUBSTANTIVE_END: Want me to draft the remaining 8 outreach messages?"
	// ~2.5 KB reply fits inside recent cap (4000B) but would be truncated by older cap (600B).
	substantiveBody := substantiveOpening + "\n" + strings.Repeat("Detailed review point. ", 90) + "\n" + substantiveClosing

	turns := []Turn{
		{Index: 0, Prompt: "checkout outreach", AssistantMD: substantiveBody},
		{Index: 1, Prompt: "", SystemNote: "Context compacted", AssistantMD: "Compacted 1 earlier turns into a fresh context summary."},
		{Index: 2, Prompt: "yes", AssistantMD: "Error: transient upstream timeout"},
		{Index: 3, Prompt: "wait", AssistantMD: "_Turn stopped._"},
		{Index: 4, Prompt: "actually go ahead", AssistantMD: ""},
		{Index: 5, Prompt: "", AssistantMD: ""}, // trailing empty turn must not starve recent window
		{Index: 6, Prompt: "", AssistantMD: ""},
	}

	summary := buildPriorTurnsContextSummary(turns)
	if !strings.Contains(summary, substantiveOpening) || !strings.Contains(summary, substantiveClosing) {
		t.Fatalf("expected last substantive reply behind error/compacted/stopped/empty turns to stay intact:\n%s", summary)
	}
	if strings.Contains(summary, "\n[...]\n") {
		t.Fatalf("substantive reply of ~2.5 KB should not have been crushed to older 600B cap:\n%s", summary)
	}
	if !strings.Contains(summary, "Turn 5 — User: actually go ahead") {
		t.Fatalf("expected latest non-empty user turn kept:\n%s", summary)
	}
}

func TestPriorContextSummaryStopsAtFreshSessionBoundary(t *testing.T) {
	turns := []Turn{
		{Index: 0, Prompt: "PRE_CLEAR_SECRET_TOPIC", AssistantMD: "PRE_CLEAR_ANSWER"},
		{Index: 1, Prompt: "Fresh start prompt", SystemNote: "Fresh session", AssistantMD: "Started fresh."},
		{Index: 2, Prompt: "Follow-up after clear", AssistantMD: "_Turn stopped._"},
	}
	summary := buildPriorTurnsContextSummary(turns)
	if strings.Contains(summary, "PRE_CLEAR_SECRET_TOPIC") || strings.Contains(summary, "PRE_CLEAR_ANSWER") {
		t.Fatalf("summary leaked pre-/clear turns across Fresh session boundary:\n%s", summary)
	}
	if !strings.Contains(summary, "Fresh start prompt") || !strings.Contains(summary, "Follow-up after clear") {
		t.Fatalf("summary dropped post-/clear turns:\n%s", summary)
	}
	if strings.Contains(summary, "earlier turns omitted") {
		t.Fatalf("summary should not claim budget omission across explicit /clear boundary:\n%s", summary)
	}
}

func TestPriorContextSummaryHandlesEmptyAndSystemNoteTurns(t *testing.T) {
	if got := buildPriorTurnsContextSummary(nil); got != "" {
		t.Fatalf("expected empty string for nil turns, got %q", got)
	}
	if got := buildPriorTurnsContextSummary([]Turn{{}, {Prompt: "   ", AssistantMD: "\n\t"}}); got != "" {
		t.Fatalf("expected empty string for all-empty turns, got %q", got)
	}

	turns := []Turn{
		{Index: 0, Prompt: "", AssistantMD: ""},
		{Index: 1, Prompt: "", SystemNote: "Context compacted", AssistantMD: "Compacted 10 turns."},
		{Index: 2, Prompt: "Next step", AssistantMD: "Ready."},
	}
	summary := buildPriorTurnsContextSummary(turns)
	if strings.Contains(summary, "earlier turns omitted") {
		t.Fatalf("header must not claim earlier turns were omitted when only empty turns were skipped:\n%s", summary)
	}
	if !strings.Contains(summary, "Context summary from earlier in this Workspace thread (turns 2..3):\n") {
		t.Fatalf("expected accurate non-omitted range header, got:\n%s", summary)
	}
	if !strings.Contains(summary, "Turn 2 — Context compacted\nAssistant: Compacted 10 turns.") {
		t.Fatalf("expected system-note turn rendered cleanly:\n%s", summary)
	}
}

func TestTruncateMiddleUTF8RespectsByteCapAndRuneBoundaries(t *testing.T) {
	// Multi-byte emoji (4 bytes) and CJK (3 bytes) mixed across cut boundaries.
	headMarker := "HEAD_🚀"
	tailMarker := "日本語_TAIL"
	s := headMarker + strings.Repeat("🚀日本語test", 80) + tailMarker
	for _, capBytes := range []int{0, 10, 44, 45, 100, 250, 600} {
		got := truncateMiddleUTF8(s, capBytes)
		if len(got) > capBytes {
			t.Fatalf("cap=%d: len(got)=%d exceeds cap", capBytes, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("cap=%d: invalid UTF-8 produced: %q", capBytes, got)
		}
		if capBytes == 0 && got != "" {
			t.Fatalf("cap=0: got %q, want empty", got)
		}
		if capBytes >= 100 {
			if !strings.Contains(got, "\n[...]\n") {
				t.Fatalf("cap=%d: expected calm middle condensation marker, got %q", capBytes, got)
			}
			if !strings.HasPrefix(got, headMarker) {
				t.Fatalf("cap=%d: expected head preserved, got %q", capBytes, got)
			}
			if !strings.HasSuffix(got, tailMarker) {
				t.Fatalf("cap=%d: expected tail preserved, got %q", capBytes, got)
			}
		}
	}
	short := "hello 🌍"
	if got := truncateMiddleUTF8(short, 100); got != short {
		t.Fatalf("short string modified: got %q, want %q", got, short)
	}
}

func TestCollapseInlineWhitespacePreservesMiddleOnWhitespaceHeavyInput(t *testing.T) {
	// Whitespace-heavy string exceeding 4*maxBytes whose collapsed form fits easily in maxBytes.
	wsHeavy := "A" + strings.Repeat(" \t\n", 400) + "CRITICAL_DECISION" + strings.Repeat(" \n", 500) + "B"
	got := collapseInlineWhitespace(wsHeavy, 240)
	if got != "A CRITICAL_DECISION B" {
		t.Fatalf("whitespace-heavy input lost middle content or injected bogus marker: got %q", got)
	}

	// Pathological > 64 KiB input stays bounded and preserves both ends.
	huge := "HUGE_START " + strings.Repeat("payload ", 12000) + " HUGE_END"
	gotHuge := collapseInlineWhitespace(huge, 120)
	if len(gotHuge) > 120 || !utf8.ValidString(gotHuge) {
		t.Fatalf("huge collapsed output invalid or over cap (len=%d): %q", len(gotHuge), gotHuge)
	}
	if !strings.HasPrefix(gotHuge, "HUGE_START") || !strings.HasSuffix(gotHuge, "HUGE_END") {
		t.Fatalf("huge collapsed output lost head or tail: %q", gotHuge)
	}
}

func TestRerunTurnOnLongThreadDeliversImmediatePrecedingTurnAndClearsSkipFlag(t *testing.T) {
	binDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "codex-long-args.log")
	fakeCodex := `#!/usr/bin/env bash
printf '===INVOCATION===\n%s\n' "$*" >> "` + argsLog + `"
echo '{"type":"thread.started","thread_id":"cx-long-live"}'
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

	td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentCodex,
		AccessMode: AccessFull,
		Title:      "Long thread rerun",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 60 turns where Turn 50 has a distinctive closing question and Turns 51..60 will be discarded.
	k := threadKey(local, td.ID)
	srv.runner.mu.Lock()
	managed := srv.runner.managed[k]
	for i := 0; i < 60; i++ {
		managed.Turns = append(managed.Turns, Turn{
			ID:          fmt.Sprintf("turn-%d", i+1),
			Index:       i,
			Prompt:      fmt.Sprintf("Prompt #%d %s", i+1, strings.Repeat("alpha ", 40)),
			AssistantMD: fmt.Sprintf("Reply #%d %s", i+1, strings.Repeat("beta ", 60)),
			CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		})
	}
	managed.Turns[49].Prompt = "Check outreach plan"
	managed.Turns[49].AssistantMD = "Drafted plan.\n\nUNIQUE_TURN_50_QUESTION: Ready to draft 8 DMs?"
	managed.Turns[50].Prompt = "DISCARDED_TURN_51_PROMPT"
	managed.TurnCount = len(managed.Turns)
	srv.runner.setProviderSessionLocked(k, AgentCodex, "cx-stale-60", 60)
	// Also simulate a prior /clear flag that must NOT suppress RerunTurn's surviving context.
	srv.runner.skipPriorContext[k] = true
	srv.runner.mu.Unlock()

	rerun, err := srv.runner.RerunTurn(context.Background(), local, td.ID, 50, RerunTurnRequest{Text: "yes"})
	if err != nil {
		t.Fatalf("RerunTurn(50): %v", err)
	}
	if len(rerun.Turns) != 51 {
		t.Fatalf("expected 51 turns after rerun(50), got %d", len(rerun.Turns))
	}

	idle := false
	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		got, err := srv.runner.GetThread(context.Background(), local, td.ID)
		if err == nil && got.Status != "working" {
			idle = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !idle {
		t.Fatalf("timed out waiting for rerun turn to finish")
	}

	rawLog, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read codex args log: %v", err)
	}
	invocation := string(rawLog)
	if strings.Contains(invocation, "cx-stale-60") {
		t.Fatalf("rerun must not resume stale session: %q", invocation)
	}
	if !strings.Contains(invocation, "UNIQUE_TURN_50_QUESTION: Ready to draft 8 DMs?") {
		t.Fatalf("rerun CLI prompt missing Turn 50 closing question:\n%s", invocation)
	}
	if strings.Contains(invocation, "DISCARDED_TURN_51_PROMPT") {
		t.Fatalf("rerun CLI prompt leaked discarded turn 51:\n%s", invocation)
	}
	if strings.Contains(invocation, "Prompt #1 ") {
		t.Fatalf("expected oldest turns omitted rather than keeping head:\n%s", invocation)
	}
}

func TestCompactThreadClearsSkipFlagAndRestoresSummaryOnFailedNextTurn(t *testing.T) {
	binDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "codex-compact-args.log")
	failFlag := filepath.Join(t.TempDir(), "fail-once")
	if err := os.WriteFile(failFlag, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeCodex := `#!/usr/bin/env bash
if [ "$1" = "app-server" ]; then
  exit 1
fi
printf '===INVOCATION===\n%s\n' "$*" >> "` + argsLog + `"
if [ -f "` + failFlag + `" ]; then
  rm -f "` + failFlag + `"
  echo "transient failure" >&2
  exit 1
fi
echo '{"type":"thread.started","thread_id":"cx-compact-live"}'
echo '{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Recovered with compacted summary."}}'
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

	waitIdle := func(id string) {
		t.Helper()
		dl := time.Now().Add(4 * time.Second)
		for time.Now().Before(dl) {
			got, err := srv.runner.GetThread(context.Background(), local, id)
			if err == nil && got.Status != "working" {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for thread %s to go idle", id)
	}

	td, err := srv.runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:      AgentCodex,
		AccessMode: AccessFull,
		Title:      "Compact restore test",
	})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(local, td.ID)
	srv.runner.mu.Lock()
	srv.runner.managed[k].Turns = []Turn{
		{ID: "t1", Index: 0, Prompt: "Refactor auth", AssistantMD: "Auth routes updated.", EditedFiles: []string{"internal/auth/routes.go"}},
	}
	srv.runner.managed[k].TurnCount = 1
	// Stale /clear flag must be cleared by CompactThread.
	srv.runner.skipPriorContext[k] = true
	srv.runner.mu.Unlock()

	if _, err := srv.runner.CompactThread(context.Background(), local, td.ID, "keep auth routes"); err != nil {
		t.Fatalf("CompactThread: %v", err)
	}

	// First turn after compact fails: pending compacted summary must be restored for retry.
	if _, err := srv.runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "Continue", Mode: "send"}); err != nil {
		t.Fatalf("SendMessage(1): %v", err)
	}
	waitIdle(td.ID)

	// Retry turn succeeds and must still receive the compacted summary + focus instruction.
	if _, err := srv.runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "Continue retry", Mode: "send"}); err != nil {
		t.Fatalf("SendMessage(2): %v", err)
	}
	waitIdle(td.ID)

	rawLog, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	invocations := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(rawLog)), "===INVOCATION===\n"), "===INVOCATION===\n")
	if len(invocations) < 2 {
		t.Fatalf("expected 2 invocations, got %d:\n%s", len(invocations), string(rawLog))
	}
	if !strings.Contains(invocations[1], "focus: keep auth routes") {
		t.Fatalf("compacted focus instruction lost after failed turn:\n%s", invocations[1])
	}
}

func TestAgyACPStaleSessionAndForkInvokeLazyPriorContext(t *testing.T) {
	binDir := t.TempDir()
	promptLog := filepath.Join(t.TempDir(), "acp-prompts.log")
	// Fake ACP binary speaking JSON-RPC over stdio:
	// - session/load returns error for "stale-sess" and succeeds for "good-sess"
	// - session/new returns "fresh-sess"
	// - session/prompt records the prompt text and finishes cleanly
	fakeACP := `#!/usr/bin/env python3
import json, sys

log_path = ` + strconv.Quote(promptLog) + `
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    params = msg.get("params") or {}
    if method == "initialize":
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1, "agentCapabilities": {"loadSession": True}}}
    elif method == "session/load":
        sid = params.get("sessionId", "")
        if sid == "good-sess":
            resp = {"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid}}
        else:
            resp = {"jsonrpc": "2.0", "id": mid, "error": {"code": -32000, "message": "session not found"}}
    elif method == "session/new":
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"sessionId": "fresh-sess"}}
    elif method == "session/prompt":
        prompt_parts = params.get("prompt") or []
        text = "\n".join(p.get("text", "") for p in prompt_parts if isinstance(p, dict))
        with open(log_path, "a") as f:
            f.write("===PROMPT===\n" + text + "\n")
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}}
    else:
        resp = {"jsonrpc": "2.0", "id": mid, "result": {}}
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`
	binPath := filepath.Join(binDir, "agy")
	if err := os.WriteFile(binPath, []byte(fakeACP), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	homeDir := t.TempDir()
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(homeDir)
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()
	mgr := newAgyACPManager(runner, homeDir)
	defer mgr.Close()

	workDir := t.TempDir()

	// 1. Valid resume hot path: PriorContextFn must NOT be invoked.
	var hotCalls atomic.Int32
	resGood, err := mgr.RunTurn(context.Background(), fleet.LocalSlug(), "thr-1", "turn-1", cliRunSpec{
		Agent:      AgentAgy,
		WorkDir:    workDir,
		HomeDir:    homeDir,
		AccessMode: AccessFull,
		SessionID:  "good-sess",
		Prompt:     "Normal resumed turn",
		PriorContextFn: func() string {
			hotCalls.Add(1)
			return "SHOULD_NOT_BE_BUILT"
		},
	})
	if err != nil || resGood.ErrMsg != "" {
		t.Fatalf("good resume failed: err=%v res=%+v", err, resGood)
	}
	if hotCalls.Load() != 0 {
		t.Fatalf("expected PriorContextFn not called on healthy session/load, got %d calls", hotCalls.Load())
	}

	// 2. Stale session fallback: session/load fails -> PriorContextFn IS invoked on session/new.
	var staleCalls atomic.Int32
	resStale, err := mgr.RunTurn(context.Background(), fleet.LocalSlug(), "thr-2", "turn-2", cliRunSpec{
		Agent:      AgentAgy,
		WorkDir:    workDir,
		HomeDir:    homeDir,
		AccessMode: AccessFull,
		SessionID:  "stale-sess",
		Prompt:     "yes",
		PriorContextFn: func() string {
			staleCalls.Add(1)
			return "LAZY_TAIL_CONTEXT_TURN_72"
		},
	})
	if err != nil || resStale.ErrMsg != "" {
		t.Fatalf("stale fallback failed: err=%v res=%+v", err, resStale)
	}
	if staleCalls.Load() != 1 {
		t.Fatalf("expected PriorContextFn called once on stale session fallback, got %d", staleCalls.Load())
	}

	// 3. ACP ForkSession=true (e.g. OpenCode fork from tip): opens session/new WITH lazy prior context.
	var forkCalls atomic.Int32
	resFork, err := mgr.RunTurn(context.Background(), fleet.LocalSlug(), "thr-3", "turn-3", cliRunSpec{
		Agent:       AgentOpenCode,
		WorkDir:     workDir,
		HomeDir:     homeDir,
		AccessMode:  AccessFull,
		SessionID:   "good-sess",
		ForkSession: true,
		Prompt:      "Forked branch question",
		PriorContextFn: func() string {
			forkCalls.Add(1)
			return "FORK_PRIOR_CONTEXT_SUMMARY"
		},
	})
	if err != nil || resFork.ErrMsg != "" {
		t.Fatalf("fork session failed: err=%v res=%+v", err, resFork)
	}
	if forkCalls.Load() != 1 {
		t.Fatalf("expected PriorContextFn called once on ACP ForkSession, got %d", forkCalls.Load())
	}

	rawPrompts, err := os.ReadFile(promptLog)
	if err != nil {
		t.Fatal(err)
	}
	prompts := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(rawPrompts)), "===PROMPT===\n"), "===PROMPT===\n")
	if len(prompts) != 3 {
		t.Fatalf("expected 3 recorded prompts, got %d:\n%s", len(prompts), string(rawPrompts))
	}
	if strings.Contains(prompts[0], "SHOULD_NOT_BE_BUILT") {
		t.Fatalf("healthy resumed turn should not contain prior context: %q", prompts[0])
	}
	if !strings.Contains(prompts[1], "LAZY_TAIL_CONTEXT_TURN_72") {
		t.Fatalf("stale session fallback missing lazy prior context: %q", prompts[1])
	}
	if !strings.Contains(prompts[2], "FORK_PRIOR_CONTEXT_SUMMARY") {
		t.Fatalf("ACP forked turn missing prior context: %q", prompts[2])
	}
}

func TestResolvePriorContextFallsBackLazily(t *testing.T) {
	called := 0
	spec := cliRunSpec{
		PriorContextFn: func() string {
			called++
			return "lazy-prior-summary"
		},
	}
	if got := spec.resolvePriorContext(); got != "lazy-prior-summary" || called != 1 {
		t.Fatalf("resolvePriorContext() = %q (called=%d), want lazy-prior-summary (called=1)", got, called)
	}

	// Explicit PriorContext wins without invoking PriorContextFn.
	called = 0
	specWithStatic := cliRunSpec{
		PriorContext: "explicit-prior-summary",
		PriorContextFn: func() string {
			called++
			return "should-not-run"
		},
	}
	if got := specWithStatic.resolvePriorContext(); got != "explicit-prior-summary" || called != 0 {
		t.Fatalf("resolvePriorContext() = %q (called=%d), want explicit-prior-summary (called=0)", got, called)
	}
}

func TestCompactedThreadSummaryRetainsNewestTurnsWithoutTailClipping(t *testing.T) {
	turns := make([]Turn, 25)
	for i := range turns {
		turns[i] = Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("Task %d: %s", i+1, strings.Repeat("word ", 60)),
			AssistantMD: fmt.Sprintf("Done %d: %s END_MARKER_%d", i+1, strings.Repeat("details ", 80), i+1),
			EditedFiles: []string{fmt.Sprintf("internal/pkg/file_%d.go", i+1)},
		}
	}
	turns[24].Prompt = "Final compaction task"
	turns[24].AssistantMD = "Summary start. " + strings.Repeat("Middle body. ", 200) + " FINAL_CLOSING_DECISION_25"

	longFocus := strings.Repeat("keep auth and billing invariants intact ", 6) // > 160 bytes
	summary := buildCompactedThreadSummary(turns, longFocus)
	if len(summary) > compactedSummaryMaxTotalBytes {
		t.Fatalf("compacted summary exceeded cap: got %d, want <= %d", len(summary), compactedSummaryMaxTotalBytes)
	}
	if !utf8.ValidString(summary) {
		t.Fatalf("compacted summary contains invalid UTF-8")
	}
	// Focus header line must remain single-line (no newline injected by truncation).
	headerLine := strings.SplitN(summary, "\n", 2)[0]
	if !strings.Contains(headerLine, "(focus: ") || !strings.HasSuffix(headerLine, "):") {
		t.Fatalf("focus header corrupted or wrapped across lines: %q", headerLine)
	}
	if !strings.Contains(summary, "FINAL_CLOSING_DECISION_25") {
		t.Fatalf("latest turn closing text was clipped from compacted summary:\n%s", summary)
	}
	if !strings.Contains(summary, "internal/pkg/file_25.go") {
		t.Fatalf("latest turn edited file missing from compacted summary:\n%s", summary)
	}
	if !strings.Contains(summary, "earlier turns summarized out)\n") {
		t.Fatalf("expected omitted turns note for 25-turn thread:\n%s", summary)
	}
	if strings.Contains(summary, "Task 1:") {
		t.Fatalf("expected oldest turns omitted in compacted summary:\n%s", summary)
	}
	idx24 := strings.Index(summary, "Task 24:")
	idx25 := strings.Index(summary, "Final compaction task")
	if idx24 < 0 || idx25 < 0 || idx24 >= idx25 {
		t.Fatalf("expected chronological order (idx24=%d, idx25=%d)", idx24, idx25)
	}
}

func TestCompactedThreadSummaryEdgeCases(t *testing.T) {
	// 1. Leading empty turns must not produce a bogus omitted-turns line.
	withLeadingEmpty := []Turn{
		{},
		{Prompt: "Only real turn", AssistantMD: "Done."},
	}
	s1 := buildCompactedThreadSummary(withLeadingEmpty, "")
	if strings.Contains(s1, "omitted") {
		t.Fatalf("leading empty turn should not emit omitted notice:\n%s", s1)
	}

	// 2. Exactly 1 omitted turn uses singular grammar.
	seventeen := make([]Turn, 17)
	for i := range seventeen {
		seventeen[i] = Turn{Prompt: fmt.Sprintf("P%d", i+1), AssistantMD: fmt.Sprintf("A%d", i+1)}
	}
	s17 := buildCompactedThreadSummary(seventeen, "")
	if !strings.Contains(s17, "(1 earlier turn summarized out)\n") {
		t.Fatalf("expected singular omitted notice for 17 turns, got:\n%s", s17)
	}

	// 3. Huge EditedFiles slice + empty entries stays bounded on filename boundaries.
	manyFiles := make([]string, 0, 1005)
	manyFiles = append(manyFiles, "", "   ", "\n")
	for i := 0; i < 1000; i++ {
		manyFiles = append(manyFiles, fmt.Sprintf("internal/pkg/file_%04d.go", i))
	}
	sFiles := buildCompactedThreadSummary([]Turn{{Prompt: "Big edit", EditedFiles: manyFiles, AssistantMD: "Ok."}}, "")
	if !strings.Contains(sFiles, "more\n") || !strings.Contains(sFiles, "internal/pkg/file_0000.go") {
		t.Fatalf("expected bounded EditedFiles with +N more suffix:\n%s", sFiles)
	}
	if len(sFiles) > 1024 {
		t.Fatalf("EditedFiles blew up compacted summary size: %d bytes", len(sFiles))
	}

	// 4. Trailing stopped turn does not crush preceding substantive reply.
	substantive := "KEEP_START " + strings.Repeat("important context ", 35) + " KEEP_END"
	sStopped := buildCompactedThreadSummary([]Turn{
		{Prompt: "Design", AssistantMD: substantive},
		{Prompt: "yes", AssistantMD: "_Turn stopped._"},
	}, "")
	if !strings.Contains(sStopped, "KEEP_START") || !strings.Contains(sStopped, "KEEP_END") {
		t.Fatalf("substantive reply behind stopped turn was crushed:\n%s", sStopped)
	}
}

func BenchmarkBuildPriorTurnsContextSummary500Turns(b *testing.B) {
	turns := make([]Turn, 500)
	longAsst := strings.Repeat("Detailed diagnostic output and code review notes. ", 200) // ~10 KB each
	for i := range turns {
		turns[i] = Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("Turn %d user request %s", i+1, strings.Repeat("info ", 40)),
			AssistantMD: fmt.Sprintf("Turn %d reply: %s Final question %d?", i+1, longAsst, i+1),
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := buildPriorTurnsContextSummary(turns)
		if len(s) == 0 {
			b.Fatal("empty summary")
		}
	}
}
