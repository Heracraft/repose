package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestProviderSessionValidAcrossCancelSteerShellRestartAndTransientError(t *testing.T) {
	exit0 := 0
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:      "thr-continuity",
			Machine: "local",
			Agent:   AgentAgy,
		},
		Turns: []Turn{
			{ID: "turn-1", Index: 0, Prompt: "Draft X post", AssistantMD: "Draft 1", Agent: AgentAgy},
			{ID: "turn-2", Index: 1, Prompt: "Render PNG", AssistantMD: "", EditedFiles: []string{"render_card.py", "repose-x-card.png"}, Agent: AgentAgy},
			{
				ID:         "turn-3",
				Index:      2,
				Prompt:     "! git status --short",
				SystemNote: "Shell command",
				Steps: []ToolStep{{
					ID:       "step-sh-1",
					Kind:     "bash",
					Command:  "git status --short",
					Output:   "M render_card.py\n?? repose-x-card.png",
					ExitCode: &exit0,
					Status:   "ok",
				}},
			},
			{ID: "turn-4", Index: 3, Prompt: "Update card", AssistantMD: "_Turn stopped._", Agent: AgentAgy},
			{ID: "turn-5", Index: 4, Prompt: "Restart interrupted", SystemNote: "Interrupted when workspace restarted.", Agent: AgentAgy},
			{ID: "turn-6", Index: 5, Prompt: "Transient fail", AssistantMD: "Error: 429 rate limit exceeded", Agent: AgentAgy},
		},
	}

	ps := providerSession{SessionID: "549a4cf1-3da1-4884-927b-fe54e28b97fe", TurnCount: 1}
	valid, delta := providerSessionValidLocked(td, AgentAgy, ps, len(td.Turns))
	if !valid {
		t.Fatalf("expected warm native session to remain valid across same-agent cancel/shell/restart/error turns")
	}
	if !strings.Contains(delta, "git status --short") || !strings.Contains(delta, "M render_card.py") {
		t.Fatalf("expected shell command output in delta note, got:\n%s", delta)
	}
	if !strings.Contains(delta, "render_card.py") || !strings.Contains(delta, "repose-x-card.png") {
		t.Fatalf("expected interrupted turn edited files in delta note, got:\n%s", delta)
	}

	// Cross-provider turn MUST invalidate the old provider's native session.
	tdCross := cloneThreadDetail(td)
	tdCross.Turns = append(tdCross.Turns, Turn{
		ID:          "turn-7",
		Index:       6,
		Prompt:      "Review with Claude",
		AssistantMD: "Looks good",
		Agent:       AgentClaude,
	})
	if validCross, _ := providerSessionValidLocked(&tdCross, AgentAgy, ps, len(tdCross.Turns)); validCross {
		t.Fatalf("expected cross-provider turn by claude to invalidate agy native session")
	}

	// Explicit /clear Fresh session boundary MUST invalidate native session.
	tdClear := cloneThreadDetail(td)
	tdClear.Turns = append(tdClear.Turns, Turn{
		ID:         "turn-7",
		Index:      6,
		Prompt:     "Fresh topic",
		SystemNote: "Fresh session",
		Agent:      AgentAgy,
	})
	if validClear, _ := providerSessionValidLocked(&tdClear, AgentAgy, ps, len(tdClear.Turns)); validClear {
		t.Fatalf("expected Fresh session (/clear) boundary to invalidate native session")
	}
}

func TestPriorContextSummaryIncludesEditedFilesShellStepsAndZeroTruncatedWord(t *testing.T) {
	exit0 := 0
	turns := make([]Turn, 55)
	for i := 0; i < 52; i++ {
		turns[i] = Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("Turn %d prompt %s", i+1, strings.Repeat("details ", 40)),
			AssistantMD: fmt.Sprintf("Turn %d answer %s", i+1, strings.Repeat("analysis ", 50)),
		}
	}
	turns[52] = Turn{
		Index:      52,
		Prompt:     "! ls -la launch/",
		SystemNote: "Shell command",
		Steps: []ToolStep{{
			ID:       "sh-1",
			Kind:     "bash",
			Command:  "ls -la launch/",
			Output:   "repose-x-card.png 240KB",
			ExitCode: &exit0,
			Status:   "ok",
		}},
	}
	// Interrupted Turn 54 (like Founder loop Turn 44) with empty AssistantMD but real edits & tool steps!
	turns[53] = Turn{
		Index:       53,
		Prompt:      "gimme the PNG",
		AssistantMD: "",
		EditedFiles: []string{"/home/dev/launch/render_card.py", "/home/dev/launch/repose-x-card.png"},
		Steps: []ToolStep{{
			ID:       "st-1",
			Kind:     "write",
			Label:    "Write render_card.py",
			FilePath: "/home/dev/launch/render_card.py",
			Status:   "ok",
		}},
	}
	turns[54] = Turn{
		Index:       54,
		Prompt:      "No need for the header or footer",
		AssistantMD: "Removed header and footer from repose-x-card.png.",
		Attachments: []AttachmentRef{{Name: "Screenshot_20261213.png"}},
	}

	summary := buildPriorTurnsContextSummary(turns)
	if strings.Contains(strings.ToLower(summary), "truncated") {
		t.Fatalf("handoff summary must NOT contain alarming 'truncated' wording that triggers agent grep loops:\n%s", summary)
	}
	if !strings.Contains(summary, "Do not search ~/.repose") {
		t.Fatalf("handoff summary missing anti-transcript-grep instruction:\n%s", summary)
	}
	if !strings.Contains(summary, "repose-x-card.png") || !strings.Contains(summary, "render_card.py") {
		t.Fatalf("expected interrupted Turn 54 edited files preserved in summary:\n%s", summary)
	}
	if !strings.Contains(summary, "repose-x-card.png 240KB") {
		t.Fatalf("expected !cmd shell output preserved in summary:\n%s", summary)
	}
	if !strings.Contains(summary, "Screenshot_20261213.png") {
		t.Fatalf("expected recent attachment name preserved in summary:\n%s", summary)
	}
	if strings.Contains(summary, "Turn 1 — User:") {
		t.Fatalf("expected old Turn 1 omitted in favor of recent turns:\n%s", summary)
	}

	// Empty Fresh session turn must STILL act as a /clear boundary.
	withEmptyClear := []Turn{
		{Index: 0, Prompt: "SECRET_BEFORE_CLEAR", AssistantMD: "SECRET_ANS"},
		{Index: 1, Prompt: "", AssistantMD: "", SystemNote: "Fresh session"},
		{Index: 2, Prompt: "After clear prompt", AssistantMD: "After clear answer"},
	}
	cleared := buildPriorTurnsContextSummary(withEmptyClear)
	if strings.Contains(cleared, "SECRET_BEFORE_CLEAR") {
		t.Fatalf("empty Fresh session turn failed to block pre-/clear turns:\n%s", cleared)
	}
	if !strings.Contains(cleared, "After clear prompt") {
		t.Fatalf("post-clear turn missing:\n%s", cleared)
	}
}

func TestAsidePromptRecencyFirstFreshSessionAndOpenCodeReadOnly(t *testing.T) {
	manyFiles := make([]string, 80)
	for i := range manyFiles {
		manyFiles[i] = fmt.Sprintf("internal/pkg/edited_file_%03d.go", i)
	}
	turns := make([]Turn, 0, 20)
	turns = append(turns, Turn{
		Index:       0,
		Prompt:      "PRE_CLEAR_ASIDE_SECRET",
		AssistantMD: "PRE_CLEAR_ASIDE_ANS",
		EditedFiles: []string{"secret_pre_clear.go"},
	})
	turns = append(turns, Turn{
		Index:      1,
		SystemNote: "Fresh session",
	})
	for i := 2; i < 19; i++ {
		turns = append(turns, Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("Verbose prompt %d: %s", i+1, strings.Repeat("context ", 120)),
			AssistantMD: fmt.Sprintf("Verbose answer %d: %s", i+1, strings.Repeat("explanation ", 180)),
			EditedFiles: manyFiles,
		})
	}
	turns = append(turns, Turn{
		Index:       19,
		Prompt:      "FINAL_ACTIVE_TURN_PROMPT",
		AssistantMD: "FINAL_ACTIVE_PARTIAL_REPLY",
		Streaming:   true,
	})

	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-aside", Title: "Aside recency check", Status: "working"},
		Turns:         turns,
	}
	prompt := buildAsidePrompt(td, "kanali", "/home/dev/kanali", "main", "What is happening right now?")
	if strings.Contains(prompt, "PRE_CLEAR_ASIDE_SECRET") || strings.Contains(prompt, "secret_pre_clear.go") {
		t.Fatalf("/btw leaked pre-/clear history or edited files:\n%s", prompt)
	}
	if !strings.Contains(prompt, "FINAL_ACTIVE_TURN_PROMPT") || !strings.Contains(prompt, "FINAL_ACTIVE_PARTIAL_REPLY") {
		t.Fatalf("/btw dropped newest active streaming turn:\n%s", prompt)
	}
	if strings.Contains(strings.ToLower(prompt), "truncated") {
		t.Fatalf("/btw prompt should not emit alarming 'truncated' marker:\n%s", prompt)
	}

	// OpenCode /btw MUST enforce read-only plan mode + deny permissions.
	ocInv := buildAsideCommand(asideRunSpec{Agent: AgentOpenCode, Prompt: "hello"})
	hasPlan := false
	for i := 0; i < len(ocInv.Args)-1; i++ {
		if ocInv.Args[i] == "--agent" && ocInv.Args[i+1] == "plan" {
			hasPlan = true
			break
		}
	}
	if !hasPlan {
		t.Fatalf("expected opencode aside command to pass --agent plan, got args: %v", ocInv.Args)
	}
	hasDenyEnv := false
	for _, kv := range ocInv.Env {
		if strings.HasPrefix(kv, "OPENCODE_PERMISSION=") && strings.Contains(kv, "deny") {
			hasDenyEnv = true
			break
		}
	}
	if !hasDenyEnv {
		t.Fatalf("expected opencode aside command to set OPENCODE_PERMISSION deny env, got: %v", ocInv.Env)
	}
}

func TestStdinPipeDeadlockCancellationExitsPromptly(t *testing.T) {
	// Create a fake CLI binary named "claude" in a temp PATH that ignores stdin
	// and sleeps, exercising >64 KiB stdin payload cancellation without deadlock.
	tmpBinDir := t.TempDir()
	stubPath := filepath.Join(tmpBinDir, "claude")
	stubScript := "#!/bin/sh\nsleep 30\n"
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tmpBinDir+":"+os.Getenv("PATH"))

	runner := newTestRunnerForHardening(t, false)
	defer runner.Close()

	// Prompt > 200 KiB exceeds Linux 64 KiB pipe buffer so stdinWriter.WriteLine blocks in write(2).
	hugePrompt := strings.Repeat("A", 200*1024)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	res := runner.runStructuredAgentCLIOnce(ctx, runner.fleet.LocalSlug(), "thr-pipe", "turn-pipe", cliRunSpec{
		Agent:      AgentClaude,
		WorkDir:    t.TempDir(),
		HomeDir:    t.TempDir(),
		AccessMode: AccessFull,
		Prompt:     hugePrompt,
	})
	elapsed := time.Since(start)
	if !res.Cancelled {
		t.Fatalf("expected Cancelled=true, got %+v", res)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("cancellation deadlocked or stalled on blocked stdin pipe: elapsed=%v", elapsed)
	}
}

func TestInlineShellTimeoutKillsProcessGroupWithoutHang(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, code, _ := execInlineShellCommand(ctx, t.TempDir(), "sleep 30 & wait")
	elapsed := time.Since(start)
	if code == 0 {
		t.Fatalf("expected non-zero exit code on cancelled/timed-out inline shell")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("execInlineShellCommand hung waiting on orphaned child process: elapsed=%v", elapsed)
	}
}

func TestLateDeltasAfterCancelAreIgnored(t *testing.T) {
	runner := newTestRunnerForHardening(t, true)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "long task",
	})
	if err != nil {
		t.Fatal(err)
	}
	turnID := td.Turns[0].ID

	ch, unsub := runner.broker.Subscribe()
	defer unsub()

	stopped, err := runner.CancelTurn(context.Background(), local, td.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Status != "idle" {
		t.Fatalf("expected idle after cancel, got %q", stopped.Status)
	}
	// Drain the cancel event.
	for len(ch) > 0 {
		<-ch
	}

	// Late deltas from the cancelled goroutine MUST be ignored.
	runner.emitDelta(local, td.ID, turnID, "STALE_TEXT")
	runner.emitStep(local, td.ID, turnID, ToolStep{ID: "stale-step", Kind: "bash", Label: "Stale", Status: "running"})
	runner.emitStepDelta(local, td.ID, turnID, "stale-step", "stale output")

	select {
	case ev := <-ch:
		t.Fatalf("late delta after cancel leaked to SSE: %+v", ev)
	default:
	}

	after, err := runner.GetThread(context.Background(), local, td.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(after.Turns[0].AssistantMD, "STALE_TEXT") {
		t.Fatalf("late delta corrupted cancelled turn assistant_md: %q", after.Turns[0].AssistantMD)
	}
	if after.Status != "idle" {
		t.Fatalf("expected thread to stay idle, got %q", after.Status)
	}
}

func TestUpdateThreadSettledNotRevertedAfterFollowUp(t *testing.T) {
	runner := newTestRunnerForHardening(t, true)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "initial task",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Wait for simulated turn to finish.
	waitForRunnerThreadIdle(t, runner, local, td.ID, 3*time.Second)

	settled := true
	if _, err := runner.UpdateThread(context.Background(), local, td.ID, UpdateThreadRequest{Settled: &settled}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "continue work"}); err != nil {
		t.Fatal(err)
	}

	list := runner.ListThreads(context.Background(), local, "")
	for _, s := range list {
		if s.ID == td.ID {
			if s.Settled {
				t.Fatalf("stale patch reverted Settled back to true on active follow-up thread")
			}
			if s.Bucket == BucketSettled {
				t.Fatalf("stale patch reverted Bucket back to settled on active follow-up thread")
			}
			return
		}
	}
	t.Fatalf("thread %s not found in ListThreads", td.ID)
}

func TestEventBrokerSignalsResyncOnBackpressureDrop(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()

	srv := httptest.NewServer(broker)
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Wait until subscribed.
	deadline := time.Now().Add(2 * time.Second)
	for broker.ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if broker.ClientCount() != 1 {
		t.Fatalf("expected 1 SSE client, got %d", broker.ClientCount())
	}

	// Overflow sseClientBuffer (128) while client is paused.
	for i := 0; i < sseClientBuffer+50; i++ {
		broker.Publish(WorkspaceEvent{Type: "thread.delta", Delta: "x"})
	}

	buf := make([]byte, 64*1024)
	var collected strings.Builder
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for !strings.Contains(collected.String(), "event: resync.required") {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				collected.Write(buf[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	select {
	case <-readDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("did not receive resync.required after backpressure drop; got %d bytes", collected.Len())
	}
}

func TestCoalescerForgetInvalidatesInFlightAndHandlesPanic(t *testing.T) {
	c := NewCoalescer(5 * time.Second)

	started := make(chan struct{})
	release := make(chan struct{})
	var firstResult any
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstResult = c.Do("git:repo", false, func() any {
			close(started)
			<-release
			return "stale-v1"
		})
	}()
	<-started
	// Mutation happens while Do("git:repo") is in flight!
	c.Forget("git:")
	close(release)
	wg.Wait()
	if firstResult != "stale-v1" {
		t.Fatalf("expected in-flight caller to get stale-v1, got %v", firstResult)
	}
	// Next call MUST recompute, NOT receive stale-v1 from cache!
	got := c.Do("git:repo", false, func() any { return "fresh-v2" })
	if got != "fresh-v2" {
		t.Fatalf("Forget failed to invalidate in-flight entry: got %v, want fresh-v2", got)
	}

	// Panic safety: a panicking fn must NOT poison cache with nil.
	func() {
		defer func() { _ = recover() }()
		_ = c.Do("panic:key", false, func() any { panic("boom") })
	}()
	afterPanic := c.Do("panic:key", false, func() any { return "recovered-ok" })
	if afterPanic != "recovered-ok" {
		t.Fatalf("panic poisoned cache: got %v, want recovered-ok", afterPanic)
	}
}

func TestThreadStoreLoadIndexReconcilesOrphanThreadFile(t *testing.T) {
	dir := t.TempDir()
	store := NewThreadStore(dir)

	// Save thread A + index.
	recA := persistedThreadRecord{
		Version: threadStoreVersion,
		Detail: ThreadDetail{
			ThreadSummary: ThreadSummary{ID: "thr-aaaa1111", Machine: "kanali", Title: "A", UpdatedAt: "2026-12-14T00:00:01Z"},
		},
	}
	if err := store.SaveThread(recA); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex([]ThreadSummary{recA.Detail.ThreadSummary}); err != nil {
		t.Fatal(err)
	}

	// Simulate crash after SaveThread(B) before SaveIndex!
	recB := persistedThreadRecord{
		Version: threadStoreVersion,
		Detail: ThreadDetail{
			ThreadSummary: ThreadSummary{ID: "thr-bbbb2222", Machine: "kanali", Title: "Orphan B", UpdatedAt: "2026-12-14T00:00:02Z"},
		},
	}
	if err := store.SaveThread(recB); err != nil {
		t.Fatal(err)
	}

	loaded := store.LoadIndex("kanali")
	foundB := false
	for _, s := range loaded {
		if s.ID == "thr-bbbb2222" {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("LoadIndex lost orphaned thread thr-bbbb2222: got %+v", loaded)
	}
}

func TestTruncateUTF8AndInlineNeverExceedMaxBytes(t *testing.T) {
	input := "Hello 🚀日本語 world " + strings.Repeat("αβγδε ", 60)
	for _, capBytes := range []int{0, 1, 2, 3, 4, 5, 10, 50, 119, 120, 121, 140, 200} {
		g1 := truncateUTF8(input, capBytes)
		if len(g1) > capBytes {
			t.Fatalf("truncateUTF8 cap=%d exceeded: len=%d (%q)", capBytes, len(g1), g1)
		}
		if !utf8.ValidString(g1) {
			t.Fatalf("truncateUTF8 cap=%d invalid UTF-8", capBytes)
		}
		g2 := truncateInlineUTF8(input, capBytes)
		if len(g2) > capBytes {
			t.Fatalf("truncateInlineUTF8 cap=%d exceeded: len=%d (%q)", capBytes, len(g2), g2)
		}
		if !utf8.ValidString(g2) {
			t.Fatalf("truncateInlineUTF8 cap=%d invalid UTF-8", capBytes)
		}
		if strings.ContainsRune(g2, '\n') {
			t.Fatalf("truncateInlineUTF8 cap=%d inserted newline: %q", capBytes, g2)
		}
	}
}

func TestPendingApprovalsPrunedAndQueuedMentionsPreserved(t *testing.T) {
	td := &ThreadDetail{}
	for i := 0; i < 15; i++ {
		td.PendingApprovals = append(td.PendingApprovals, PendingApproval{
			ID:     fmt.Sprintf("apr-%02d", i),
			Status: "granted",
		})
	}
	td.PendingApprovals = append(td.PendingApprovals, PendingApproval{
		ID:     "apr-pending",
		Status: "pending",
	})
	pruneResolvedApprovalsLocked(td)
	if len(td.PendingApprovals) != 9 {
		t.Fatalf("expected 8 resolved + 1 pending = 9 approvals, got %d", len(td.PendingApprovals))
	}
	if td.PendingApprovals[len(td.PendingApprovals)-1].ID != "apr-pending" {
		t.Fatalf("pending approval was dropped during pruning")
	}

	// Verify cloneThreadDetail preserves QueuedMessage Mentions & Effort.
	td.Queue = []QueuedMessage{{
		ID:       "q-1",
		Text:     "check this",
		Mentions: []string{"internal/workspace/runner.go"},
		Effort:   EffortHigh,
	}}
	cp := cloneThreadDetail(td)
	if len(cp.Queue) != 1 || len(cp.Queue[0].Mentions) != 1 || cp.Queue[0].Mentions[0] != "internal/workspace/runner.go" || cp.Queue[0].Effort != EffortHigh {
		t.Fatalf("QueuedMessage Mentions/Effort lost on clone: %+v", cp.Queue)
	}
}

func TestAgyACPCapabilityParsingAndDualProcEviction(t *testing.T) {
	raw := `{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{},"fork":{},"close":{}}}}`
	var initResp struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			SessionCapabilities map[string]any `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := json.Unmarshal([]byte(raw), &initResp); err != nil {
		t.Fatal(err)
	}
	if _, ok := initResp.AgentCapabilities.SessionCapabilities["resume"]; !ok {
		t.Fatal("missing resume cap")
	}
	if _, ok := initResp.AgentCapabilities.SessionCapabilities["fork"]; !ok {
		t.Fatal("missing fork cap")
	}

	p := &agyACPProcess{
		loaded:     map[string]bool{"sess-1": true},
		configOpts: map[string][]acpConfigOption{"sess-1": {{ID: "model", CurrentValue: "neon"}}},
		closed:     true, // avoid spawning RPC call in unit test
	}
	p.evictSession("sess-1")
	if p.loaded["sess-1"] || len(p.configOpts["sess-1"]) > 0 {
		t.Fatal("evictSession did not clear loaded and configOpts")
	}
}

func TestTitleGenHistoryBoundsAndHydratorFastForward(t *testing.T) {
	turns := make([]Turn, 40)
	for i := range turns {
		turns[i] = Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("Prompt %d 🚀日本語 %s", i+1, strings.Repeat("word ", 40)),
			AssistantMD: fmt.Sprintf("Reply %d 🚀日本語 %s", i+1, strings.Repeat("answer ", 40)),
		}
	}
	hist := formatThreadTitleHistory(turns, 2000)
	if !utf8.ValidString(hist) {
		t.Fatal("formatThreadTitleHistory produced invalid UTF-8")
	}
	if len(hist) > 2100 {
		t.Fatalf("formatThreadTitleHistory exceeded budget: %d", len(hist))
	}
	if !strings.Contains(hist, "Prompt 40") {
		t.Fatalf("formatThreadTitleHistory dropped newest turn 40:\n%s", hist)
	}

	// Verify hydrator.fastForwardToEOF skips existing bytes in O(1) without reading.
	home := t.TempDir()
	sid := "11111111-2222-3333-4444-555555555555"
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat(`{"step_index":1,"type":"PLANNER_RESPONSE","model":"old-model"}`+"\n", 200)
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newAgyTranscriptHydrator(home)
	h.setConversation(sid)
	h.fastForwardToEOF()
	if h.offset != int64(len(payload)) {
		t.Fatalf("expected offset=%d, got %d", len(payload), h.offset)
	}
	if h.lastExecutedModel != "" {
		t.Fatalf("fastForwardToEOF must not parse prior turns, got model=%q", h.lastExecutedModel)
	}
}

func TestDeleteThreadEmitsThreadDeletedEvent(t *testing.T) {
	runner := newTestRunnerForHardening(t, true)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "delete me",
	})
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub := runner.broker.Subscribe()
	defer unsub()

	if err := runner.DeleteThread(context.Background(), local, td.ID); err != nil {
		t.Fatal(err)
	}
	sawDeleted := false
	timeout := time.After(1 * time.Second)
	for !sawDeleted {
		select {
		case ev := <-ch:
			if ev.Type == "thread.deleted" && ev.ThreadID == td.ID {
				sawDeleted = true
			}
		case <-timeout:
			t.Fatalf("expected thread.deleted event for %s", td.ID)
		}
	}
}

func TestReadFileCappedSmallAndLarge(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.txt")
	if err := os.WriteFile(small, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, trunc := readFileCapped(small, 256<<10)
	if trunc || string(b) != "hello world" {
		t.Fatalf("small file mismatch: trunc=%v got=%q", trunc, string(b))
	}

	large := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(large, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	b2, trunc2 := readFileCapped(large, 1024)
	if !trunc2 || len(b2) != 1024 {
		t.Fatalf("large file mismatch: trunc=%v len=%d", trunc2, len(b2))
	}
}

func BenchmarkReadFileCappedSmallFiles(b *testing.B) {
	dir := b.TempDir()
	p := filepath.Join(dir, "tiny.go")
	_ = os.WriteFile(p, []byte("package main\nfunc main() {}\n"), 0o600)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = readFileCapped(p, 256<<10)
	}
}

func BenchmarkBuildPriorTurnsContextSummary72Turns(b *testing.B) {
	turns := make([]Turn, 72)
	for i := range turns {
		turns[i] = Turn{
			Index:       i,
			Prompt:      fmt.Sprintf("Turn %d: %s", i+1, strings.Repeat("context ", 40)),
			AssistantMD: fmt.Sprintf("Answer %d: %s", i+1, strings.Repeat("details ", 60)),
			EditedFiles: []string{"internal/workspace/runner.go"},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = buildPriorTurnsContextSummary(turns)
	}
}

// Keep unused sync/atomic import guard clean if extended.
var _ = atomic.Int64{}

func newTestRunnerForHardening(t *testing.T, simulateLocal bool) *ThreadRunner {
	t.Helper()
	repo := t.TempDir()
	home := t.TempDir()
	broker := NewEventBroker()
	fleet := NewFleetManager("local", repo, false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(home)
	r := NewThreadRunner(fleet, gov, scanner, broker, false)
	r.simulateLocal = simulateLocal
	r.streamStepDelay = 10 * time.Millisecond
	return r
}

func waitForRunnerThreadIdle(t *testing.T, r *ThreadRunner, machine, id string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		td, err := r.GetThread(context.Background(), machine, id)
		if err == nil && td.Status != "working" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("thread %s did not reach idle within %v", id, timeout)
}

func writeFakeExecutable(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file %s did not appear within %v", path, timeout)
}

// Regression test for Findings 1 & 6: reset boundaries (/clear, non-native /compact),
// restart-interrupted cross-provider turns, and legacy pre-upgrade turns.
func TestProviderSessionValidLockedResetBoundariesAndLegacyTurns(t *testing.T) {
	// 1. Non-native "Context compacted" turn invalidates prior session both when
	// intervening and when it is the latest turn before priorCount.
	tdCompact := &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-compact", Machine: "local", Agent: AgentClaude},
		Turns: []Turn{
			{ID: "t0", Index: 0, Prompt: "old", AssistantMD: "ans", Agent: AgentClaude},
			{ID: "t1", Index: 1, Prompt: "", SystemNote: "Context compacted", AssistantMD: "Compacted 1 earlier turns", Agent: ""},
			{ID: "t2", Index: 2, Prompt: "after compact", Agent: AgentClaude},
		},
	}
	if valid, _ := providerSessionValidLocked(tdCompact, AgentClaude, providerSession{SessionID: "sid-old", TurnCount: 1}, 2); valid {
		t.Fatal("expected non-native Context compacted turn to invalidate pre-compact session")
	}
	if valid, _ := providerSessionValidLocked(tdCompact, AgentClaude, providerSession{SessionID: "sid-old", TurnCount: 2}, 2); valid {
		t.Fatal("expected latest Context compacted turn to invalidate session even when TurnCount == priorCount")
	}

	// 2. Latest turn itself having "Fresh session" (/clear) invalidates even when ps.TurnCount == priorCount.
	tdClearLatest := &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-clear", Machine: "local", Agent: AgentClaude},
		Turns: []Turn{
			{ID: "t0", Index: 0, Prompt: "old", AssistantMD: "ans", Agent: AgentClaude},
			{ID: "t1", Index: 1, Prompt: "fresh topic", SystemNote: "Fresh session", Agent: AgentClaude},
		},
	}
	if valid, _ := providerSessionValidLocked(tdClearLatest, AgentClaude, providerSession{SessionID: "sid-old", TurnCount: 1}, 1); valid {
		t.Fatal("expected current Fresh session turn to invalidate pre-clear session")
	}
	// Once Turn 1 completes with a NEW post-clear session (TurnCount == 2), Turn 2 MUST resume it.
	tdClearFollowup := cloneThreadDetail(tdClearLatest)
	tdClearFollowup.Turns = append(tdClearFollowup.Turns, Turn{ID: "t2", Index: 2, Prompt: "follow up", Agent: AgentClaude})
	if valid, _ := providerSessionValidLocked(&tdClearFollowup, AgentClaude, providerSession{SessionID: "sid-post-clear", TurnCount: 2}, 2); !valid {
		t.Fatal("expected post-clear Turn 2 to resume Turn 1's new session")
	}

	// 3. Restart-interrupted turn by ANOTHER provider MUST invalidate Claude's session.
	tdRestartCross := &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-restart", Machine: "local", Agent: AgentClaude},
		Turns: []Turn{
			{ID: "t0", Index: 0, Prompt: "claude work", AssistantMD: "done", Agent: AgentClaude},
			{ID: "t1", Index: 1, Prompt: "codex work", SystemNote: "Interrupted when workspace restarted.", EditedFiles: []string{"main.go"}, Agent: AgentCodex},
		},
	}
	if valid, _ := providerSessionValidLocked(tdRestartCross, AgentClaude, providerSession{SessionID: "sid-claude", TurnCount: 1}, 2); valid {
		t.Fatal("expected restart-interrupted cross-provider turn to invalidate Claude session")
	}

	// 4. Legacy pre-upgrade turn (Agent == "") with substantive output or edits after ps.TurnCount
	// invalidates cautiously, while a normal single-provider upgrade (TurnCount == priorCount) stays valid.
	tdLegacyUpgrade := &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-legacy", Machine: "local", Agent: AgentClaude},
		Turns: []Turn{
			{ID: "t0", Index: 0, Prompt: "pre-upgrade", AssistantMD: "done"},
		},
	}
	if valid, _ := providerSessionValidLocked(tdLegacyUpgrade, AgentClaude, providerSession{SessionID: "sid-legacy", TurnCount: 1}, 1); !valid {
		t.Fatal("expected single-provider legacy upgrade with TurnCount == priorCount to remain valid")
	}
	tdLegacyCross := &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-legacy-cross", Machine: "local", Agent: AgentClaude},
		Turns: []Turn{
			{ID: "t0", Index: 0, Prompt: "claude", AssistantMD: "done"},
			{ID: "t1", Index: 1, Prompt: "unattributed substantive turn", AssistantMD: "Real answer from another provider"},
		},
	}
	if valid, _ := providerSessionValidLocked(tdLegacyCross, AgentClaude, providerSession{SessionID: "sid-legacy", TurnCount: 1}, 2); valid {
		t.Fatal("expected unattributed legacy substantive turn after TurnCount to invalidate session cautiously")
	}
}

// Regression test for Finding 1: slow cancelled/superseded turns must not resurrect
// deleted sessions or overwrite newer providerSessions after RerunTurn, /clear, or non-native /compact.
func TestCancelledTurnCannotResurrectSessionAfterRerunClearOrCompact(t *testing.T) {
	t.Run("rerun_turn_slow_cancelled_turn", func(t *testing.T) {
		tmpBin := t.TempDir()
		stateDir := t.TempDir()
		// Call 1 ignores SIGINT and sleeps 2.25s on SIGINT before emitting sid-stale-1
		// (exceeding RerunTurn's 2s wait so Turn 0's rerun starts while Call 1 is still finishing).
		// Call 2 emits sid-rerun-2 immediately and finishes.
		script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))

if n == 1:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    open(os.path.join(state, "call1_started"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    time.sleep(2.2)
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-stale-1"}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-stale-1", "is_error": False}), flush=True)
    open(os.path.join(state, "call1_done"), "w").write("1")
    sys.exit(0)
else:
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-rerun-2"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "rerun ok"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-rerun-2", "is_error": False}), flush=True)
`, stateDir)
		writeFakeExecutable(t, tmpBin, "claude", script)
		t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

		runner := newTestRunnerForHardening(t, false)
		defer runner.Close()
		local := runner.fleet.LocalSlug()

		td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:  AgentClaude,
			Prompt: "original turn",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

		if _, err := runner.RerunTurn(context.Background(), local, td.ID, 0, RerunTurnRequest{Text: "rerun prompt"}); err != nil {
			t.Fatal(err)
		}
		waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)
		waitForFile(t, filepath.Join(stateDir, "call1_done"), 4*time.Second)
		time.Sleep(100 * time.Millisecond)

		k := threadKey(local, td.ID)
		runner.mu.Lock()
		got := runner.providerSessions[k][AgentClaude]
		runner.mu.Unlock()
		if got.SessionID != "sid-rerun-2" {
			t.Fatalf("slow cancelled turn clobbered rerun session: got %+v, want sid-rerun-2", got)
		}
	})

	t.Run("cancel_then_fresh_session_clear", func(t *testing.T) {
		tmpBin := t.TempDir()
		stateDir := t.TempDir()
		script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))
open(os.path.join(state, f"args_{n}"), "w").write(" ".join(sys.argv[1:]))

if n == 1:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    open(os.path.join(state, "call1_started"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    time.sleep(0.15)
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-pre-clear"}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-pre-clear", "is_error": False}), flush=True)
    sys.exit(0)
else:
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-post-clear"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "fresh ok"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-post-clear", "is_error": False}), flush=True)
`, stateDir)
		writeFakeExecutable(t, tmpBin, "claude", script)
		t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

		runner := newTestRunnerForHardening(t, false)
		defer runner.Close()
		local := runner.fleet.LocalSlug()

		td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:  AgentClaude,
			Prompt: "before clear",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

		if _, err := runner.CancelTurn(context.Background(), local, td.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{
			Text:         "after clear",
			FreshSession: true,
		}); err != nil {
			t.Fatal(err)
		}
		waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)

		args2, err := os.ReadFile(filepath.Join(stateDir, "args_2"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(args2), "--resume") {
			t.Fatalf("/clear turn resumed pre-clear session: args=%q", string(args2))
		}
		k := threadKey(local, td.ID)
		runner.mu.Lock()
		got := runner.providerSessions[k][AgentClaude]
		runner.mu.Unlock()
		if got.SessionID != "sid-post-clear" {
			t.Fatalf("expected sid-post-clear, got %+v", got)
		}
	})

	t.Run("cancel_then_non_native_compact", func(t *testing.T) {
		tmpBin := t.TempDir()
		stateDir := t.TempDir()
		script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
got_sig = [False]
def on_sig(signum, frame):
    got_sig[0] = True
signal.signal(signal.SIGINT, on_sig)
signal.signal(signal.SIGTERM, on_sig)
open(os.path.join(state, "call1_started"), "w").write("1")
while not got_sig[0]:
    time.sleep(0.02)
time.sleep(0.2)
print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-pre-compact"}), flush=True)
print(json.dumps({"type": "result", "session_id": "sid-pre-compact", "is_error": False}), flush=True)
open(os.path.join(state, "call1_done"), "w").write("1")
sys.exit(0)
`, stateDir)
		writeFakeExecutable(t, tmpBin, "claude", script)
		t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

		runner := newTestRunnerForHardening(t, false)
		defer runner.Close()
		local := runner.fleet.LocalSlug()

		td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
			Agent:  AgentClaude,
			Prompt: "before compact",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

		if _, err := runner.CancelTurn(context.Background(), local, td.ID); err != nil {
			t.Fatal(err)
		}
		// No provider session exists yet -> CompactThread takes the non-native compaction branch.
		if _, err := runner.CompactThread(context.Background(), local, td.ID, "focus on tests"); err != nil {
			t.Fatal(err)
		}
		waitForFile(t, filepath.Join(stateDir, "call1_done"), 3*time.Second)
		time.Sleep(100 * time.Millisecond)

		k := threadKey(local, td.ID)
		runner.mu.Lock()
		got := runner.providerSessions[k][AgentClaude]
		pending := runner.pendingPriorContext[k]
		runner.mu.Unlock()
		if got.SessionID != "" {
			t.Fatalf("cancelled turn resurrected pre-compact session %q after non-native CompactThread", got.SessionID)
		}
		if pending == "" {
			t.Fatal("non-native CompactThread pendingPriorContext was lost")
		}
	})
}

// Regression test for Finding 2: stale/corrupt session errors during prompt/turn execution
// in ACP, Codex app-server, and Pi RPC must set SessionInvalid (and evictSession in ACP).
func TestHarnessStaleSessionSetsSessionInvalidAndEvicts(t *testing.T) {
	t.Run("acp_prompt_stale_error_evicts_and_marks_invalid", func(t *testing.T) {
		tmpBin := t.TempDir()
		script := `#!/usr/bin/env python3
import json, sys

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method")
    if method == "initialize":
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1, "agentCapabilities": {"sessionCapabilities": {"load": {}, "close": {}}}}}
        print(json.dumps(resp), flush=True)
    elif method == "session/load":
        sid = msg["params"]["sessionId"]
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid}}), flush=True)
    elif method == "session/prompt":
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "error": {"code": -32000, "message": "session not found: corrupted transcript"}}), flush=True)
    elif method == "session/close":
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}), flush=True)
    elif mid is not None:
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}), flush=True)
`
		writeFakeExecutable(t, tmpBin, "agy", script)
		t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

		runner := newTestRunnerForHardening(t, false)
		defer runner.Close()

		res, err := runner.agyACP.RunTurn(context.Background(), "local", "thr-acp-stale", "turn-1", cliRunSpec{
			Agent:      AgentAgy,
			WorkDir:    t.TempDir(),
			HomeDir:    t.TempDir(),
			SessionID:  "sess-corrupt-1",
			Prompt:     "hello",
			AccessMode: AccessFull,
		})
		if err != nil {
			t.Fatalf("unexpected ACP fallback error: %v", err)
		}
		if !res.SessionInvalid {
			t.Fatalf("expected res.SessionInvalid=true on stale session/prompt error, got %+v", res)
		}
		if res.ErrMsg == "" {
			t.Fatalf("expected non-empty ErrMsg, got %+v", res)
		}
		runner.agyACP.mu.Lock()
		proc := runner.agyACP.proc
		runner.agyACP.mu.Unlock()
		if proc != nil {
			proc.mu.Lock()
			stillLoaded := proc.loaded["sess-corrupt-1"]
			proc.mu.Unlock()
			if stillLoaded {
				t.Fatal("ACP process failed to evict stale session via evictSession")
			}
		}
	})

	t.Run("codex_appserver_turn_start_and_completed_stale_error", func(t *testing.T) {
		tmpBin := t.TempDir()
		script := `#!/usr/bin/env python3
import json, sys

mode = "turn_start_err"
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method")
    if method == "initialize":
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"serverInfo": {"name": "fake-codex"}}}), flush=True)
    elif method == "thread/resume":
        tid = msg["params"]["threadId"]
        print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"thread": {"id": tid}}}), flush=True)
    elif method == "turn/start":
        tid = msg["params"]["threadId"]
        if tid == "codex-stale-start":
            print(json.dumps({"jsonrpc": "2.0", "id": mid, "error": {"code": -32000, "message": "thread not found"}}), flush=True)
        else:
            print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"turn": {"id": "cturn-1"}}}), flush=True)
            print(json.dumps({"jsonrpc": "2.0", "method": "turn/completed", "params": {"threadId": tid, "turn": {"status": "failed", "error": {"message": "unexpected tool_use_id in thread"}}}}), flush=True)
`
		writeFakeExecutable(t, tmpBin, "codex", script)
		t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

		runner := newTestRunnerForHardening(t, false)
		defer runner.Close()

		res1, err := runner.codexApp.RunTurn(context.Background(), "local", "thr-cx-1", "turn-1", cliRunSpec{
			Agent:      AgentCodex,
			WorkDir:    t.TempDir(),
			HomeDir:    t.TempDir(),
			SessionID:  "codex-stale-start",
			Prompt:     "hello",
			AccessMode: AccessFull,
		})
		if err != nil {
			t.Fatalf("unexpected codex error: %v", err)
		}
		if !res1.SessionInvalid {
			t.Fatalf("expected SessionInvalid=true on turn/start stale error, got %+v", res1)
		}

		res2, err := runner.codexApp.RunTurn(context.Background(), "local", "thr-cx-2", "turn-2", cliRunSpec{
			Agent:      AgentCodex,
			WorkDir:    t.TempDir(),
			HomeDir:    t.TempDir(),
			SessionID:  "codex-stale-completed",
			Prompt:     "hello",
			AccessMode: AccessFull,
		})
		if err != nil {
			t.Fatalf("unexpected codex error: %v", err)
		}
		if !res2.SessionInvalid {
			t.Fatalf("expected SessionInvalid=true on turn/completed stale error, got %+v", res2)
		}
	})

	t.Run("pi_rpc_stale_prompt_and_retry_failure_sets_session_invalid", func(t *testing.T) {
		tmpBin := t.TempDir()
		script := `#!/usr/bin/env python3
import json, sys

args = sys.argv[1:]
has_session = "--session" in args
sid = args[args.index("--session") + 1] if has_session else ""

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mtype = msg.get("type")
    if mtype == "get_state":
        if has_session:
            print(json.dumps({"id": msg["id"], "type": "response", "command": "get_state", "success": True, "data": {"sessionId": sid}}), flush=True)
        else:
            # Fresh retry fails without establishing a new session ID.
            print(json.dumps({"id": msg["id"], "type": "response", "command": "get_state", "success": True, "data": {"sessionId": ""}}), flush=True)
    elif mtype == "prompt":
        if has_session and sid == "pi-stale-prompt":
            print(json.dumps({"id": msg["id"], "type": "response", "command": "prompt", "success": False, "error": "session not found"}), flush=True)
            break
        elif has_session and sid == "pi-stale-msg-end":
            print(json.dumps({"id": msg["id"], "type": "response", "command": "prompt", "success": True}), flush=True)
            print(json.dumps({"type": "message_end", "message": {"stopReason": "error", "errorMessage": "invalid session state"}}), flush=True)
            print(json.dumps({"type": "agent_settled"}), flush=True)
            break
        else:
            print(json.dumps({"id": msg["id"], "type": "response", "command": "prompt", "success": False, "error": "upstream 503"}), flush=True)
            break
`
		writeFakeExecutable(t, tmpBin, "pi", script)
		t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

		runner := newTestRunnerForHardening(t, false)
		defer runner.Close()

		for _, sid := range []string{"pi-stale-prompt", "pi-stale-msg-end"} {
			res, err := runner.piRPC.RunTurn(context.Background(), "local", "thr-pi-"+sid, "turn-1", cliRunSpec{
				Agent:      AgentPi,
				WorkDir:    t.TempDir(),
				HomeDir:    t.TempDir(),
				SessionID:  sid,
				Prompt:     "hello",
				AccessMode: AccessFull,
			})
			if err != nil {
				t.Fatalf("sid=%s unexpected pi error: %v", sid, err)
			}
			if !res.SessionInvalid {
				t.Fatalf("sid=%s expected SessionInvalid=true when stale session and fresh retry without SessionID fail, got %+v", sid, res)
			}
		}
	})
}

// Regression test for Finding 6: claude -> codex -> claude (cancelled) -> claude
// must record TurnCount=turnPos (3, not 1) for the fresh cancelled claude turn so
// Turn 3 resumes the new claude session instead of falling cold.
func TestCrossProviderSwitchBackCancelPreservesFreshTurnCount(t *testing.T) {
	tmpBin := t.TempDir()
	stateDir := t.TempDir()
	script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))
open(os.path.join(state, f"args_{n}"), "w").write(" ".join(sys.argv[1:]))

if n == 1:
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-claude-1"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "turn 0"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-claude-1", "is_error": False}), flush=True)
elif n == 2:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-claude-2"}), flush=True)
    open(os.path.join(state, "turn2_ready"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    sys.exit(0)
else:
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-claude-2"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "turn 3 ok"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-claude-2", "is_error": False}), flush=True)
`, stateDir)
	writeFakeExecutable(t, tmpBin, "claude", script)
	t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

	runner := newTestRunnerForHardening(t, false)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	// Turn 0: Claude establishes sid-claude-1 (TurnCount=1).
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "claude turn 0",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)

	// Turn 1: simulate a completed Codex turn in between.
	k := threadKey(local, td.ID)
	runner.mu.Lock()
	runner.managed[k].Turns = append(runner.managed[k].Turns, Turn{
		ID:          "turn-codex-1",
		Index:       1,
		Prompt:      "codex turn 1",
		AssistantMD: "codex answer",
		Agent:       AgentCodex,
	})
	runner.managed[k].TurnCount = 2
	runner.mu.Unlock()

	// Turn 2: switch back to Claude -> must start fresh (no --resume), emit sid-claude-2, then cancel.
	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "claude turn 2"}); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(stateDir, "turn2_ready"), 3*time.Second)
	// Wait briefly so onSessionID records sid-claude-2 before cancel.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runner.mu.Lock()
		sid := runner.providerSessions[k][AgentClaude].SessionID
		runner.mu.Unlock()
		if sid == "sid-claude-2" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := runner.CancelTurn(context.Background(), local, td.ID); err != nil {
		t.Fatal(err)
	}

	runner.mu.Lock()
	psAfterCancel := runner.providerSessions[k][AgentClaude]
	runner.mu.Unlock()
	if psAfterCancel.SessionID != "sid-claude-2" || psAfterCancel.TurnCount != 3 {
		t.Fatalf("cancelled fresh switch-back turn recorded %+v, want SessionID=sid-claude-2 TurnCount=3", psAfterCancel)
	}

	// Turn 3: follow-up Claude turn MUST resume sid-claude-2!
	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "claude turn 3"}); err != nil {
		t.Fatal(err)
	}
	waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)

	args2, _ := os.ReadFile(filepath.Join(stateDir, "args_2"))
	if strings.Contains(string(args2), "--resume") {
		t.Fatalf("Turn 2 should have started fresh after Codex turn, got args: %q", string(args2))
	}
	args3, err := os.ReadFile(filepath.Join(stateDir, "args_3"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args3), "--resume sid-claude-2") {
		t.Fatalf("Turn 3 did not resume sid-claude-2 after cancelled switch-back: args=%q", string(args3))
	}
}

// Regression test for Finding 7: CancelTurn followed immediately by SendMessage
// must wait for the cancelled turn's teardown barrier and preserve pending prior context.
func TestCancelTurnTeardownBarrierAndPendingPriorContext(t *testing.T) {
	tmpBin := t.TempDir()
	stateDir := t.TempDir()
	script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))

if n == 1:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    open(os.path.join(state, "call1_started"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    time.sleep(0.25)
    open(os.path.join(state, "call1_exited"), "w").write("1")
    sys.exit(0)
else:
    saw_exit = os.path.exists(os.path.join(state, "call1_exited"))
    open(os.path.join(state, "call2_saw_call1_exited"), "w").write("1" if saw_exit else "0")
    first_line = sys.stdin.readline()
    open(os.path.join(state, "call2_stdin"), "w").write(first_line)
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-after-cancel"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "ok"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-after-cancel", "is_error": False}), flush=True)
`, stateDir)
	writeFakeExecutable(t, tmpBin, "claude", script)
	t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

	runner := newTestRunnerForHardening(t, false)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(local, td.ID)
	runner.mu.Lock()
	runner.pendingPriorContext[k] = "COMPACTED_CONTEXT_PRESERVED_ON_CANCEL"
	runner.mu.Unlock()

	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "first prompt"}); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

	// Cancel Turn 0 and IMMEDIATELY send Turn 1 during Turn 0's 250ms teardown.
	if _, err := runner.CancelTurn(context.Background(), local, td.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "second prompt"}); err != nil {
		t.Fatal(err)
	}
	waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)

	sawExit, err := os.ReadFile(filepath.Join(stateDir, "call2_saw_call1_exited"))
	if err != nil {
		t.Fatal(err)
	}
	if string(sawExit) != "1" {
		t.Fatal("SendMessage after CancelTurn launched CLI before cancelled turn finished teardown")
	}
	call2Stdin, err := os.ReadFile(filepath.Join(stateDir, "call2_stdin"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(call2Stdin), "COMPACTED_CONTEXT_PRESERVED_ON_CANCEL") {
		t.Fatalf("pendingPriorContext was lost across CancelTurn + immediate SendMessage: stdin=%q", string(call2Stdin))
	}
}

// Regression test for Finding 9: an orphaned setsid background child holding Pi's
// stdout open must not hang runTurnOnce on <-readDone or deadlock sessMu.
func TestPiRPCOrphanedSetsidChildDoesNotDeadlockSessMu(t *testing.T) {
	tmpBin := t.TempDir()
	script := `#!/usr/bin/env python3
import json, os, subprocess, sys, time

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mtype = msg.get("type")
    if mtype == "get_state":
        # Spawn a detached setsid child that inherits stdout and stays open.
        subprocess.Popen(["sleep", "30"], start_new_session=True, stdout=sys.stdout, stderr=subprocess.DEVNULL)
        print(json.dumps({"id": msg["id"], "type": "response", "command": "get_state", "success": True, "data": {"sessionId": "pi-orphan-1"}}), flush=True)
    elif mtype == "prompt":
        print(json.dumps({"id": msg["id"], "type": "response", "command": "prompt", "success": True}), flush=True)
        # Wait until aborted/killed.
        time.sleep(30)
`
	writeFakeExecutable(t, tmpBin, "pi", script)
	t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

	runner := newTestRunnerForHardening(t, false)
	defer runner.Close()

	ctx1, cancel1 := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel1()
	}()

	start := time.Now()
	res1, err := runner.piRPC.RunTurn(ctx1, "local", "thr-pi-orphan", "turn-1", cliRunSpec{
		Agent:      AgentPi,
		WorkDir:    t.TempDir(),
		HomeDir:    t.TempDir(),
		Prompt:     "hello",
		AccessMode: AccessFull,
	})
	if err != nil {
		t.Fatalf("unexpected pi rpc error: %v", err)
	}
	if !res1.Cancelled {
		t.Fatalf("expected Cancelled=true, got %+v", res1)
	}
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("piRPC RunTurn hung on orphaned setsid stdout child: elapsed=%v", elapsed)
	}

	// Verify sessMu was cleanly released by starting a second call on the same thread.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	res2, err := runner.piRPC.RunTurn(ctx2, "local", "thr-pi-orphan", "turn-2", cliRunSpec{
		Agent:      AgentPi,
		WorkDir:    t.TempDir(),
		HomeDir:    t.TempDir(),
		Prompt:     "second",
		AccessMode: AccessFull,
	})
	if err != nil {
		t.Fatalf("second pi rpc error: %v", err)
	}
	if !res2.Cancelled {
		t.Fatalf("expected second cancelled call, got %+v", res2)
	}
}

// Regression test for Finding 10: rapid back-to-back Steer (Turn 1 -> Turn 2 -> Turn 3)
// must keep Turn 3 serialized behind Turn 1's teardown even when Turn 2 is cancelled
// while still awaiting Turn 1's done channel.
func TestRapidBackToBackSteerSerializesBehindFirstTeardown(t *testing.T) {
	tmpBin := t.TempDir()
	stateDir := t.TempDir()
	script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))

if n == 1:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    open(os.path.join(state, "call1_started"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    time.sleep(0.3)
    open(os.path.join(state, "call1_exited"), "w").write("1")
    sys.exit(0)
else:
    saw_exit = os.path.exists(os.path.join(state, "call1_exited"))
    open(os.path.join(state, "final_saw_call1_exited"), "w").write("1" if saw_exit else "0")
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-steer-final"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "steered ok"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-steer-final", "is_error": False}), flush=True)
`, stateDir)
	writeFakeExecutable(t, tmpBin, "claude", script)
	t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

	runner := newTestRunnerForHardening(t, false)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "turn 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

	// Rapid back-to-back steers while Turn 1 is still in its 300ms teardown.
	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "turn 2", Mode: "steer"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "turn 3", Mode: "steer"}); err != nil {
		t.Fatal(err)
	}

	waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)

	sawExit, err := os.ReadFile(filepath.Join(stateDir, "final_saw_call1_exited"))
	if err != nil {
		t.Fatal(err)
	}
	if string(sawExit) != "1" {
		t.Fatal("Turn 3 started before Turn 1 finished teardown across rapid back-to-back steer")
	}
}

// Regression test for Finding 11: FireTrigger must populate Agent and AccessMode on Turn 0.
func TestFireTriggerPopulatesTurnZeroAgentAndAccessMode(t *testing.T) {
	runner := newTestRunnerForHardening(t, true)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	trig, err := runner.gov.CreateTrigger(local, "nightly-audit", "daily", string(AgentCodex), "audit repo")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.FireTrigger(context.Background(), local, trig.ID, FireTriggerRequest{})
	if err != nil {
		t.Fatal(err)
	}
	td, err := runner.GetThread(context.Background(), local, resp.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(td.Turns) == 0 {
		t.Fatal("expected trigger Turn 0")
	}
	if td.Turns[0].Agent != AgentCodex {
		t.Fatalf("trigger Turn 0 Agent = %q, want %q", td.Turns[0].Agent, AgentCodex)
	}
	if td.Turns[0].AccessMode != AccessFull {
		t.Fatalf("trigger Turn 0 AccessMode = %q, want %q", td.Turns[0].AccessMode, AccessFull)
	}
	waitForRunnerThreadIdle(t, runner, local, resp.ThreadID, 3*time.Second)
}

// Regression test: a slow-cancelling fresh Turn 1 (sessID == "", turnPos == 1)
// whose teardown outlasts prevDone must not overwrite Turn 2's newer session
// ({sid-turn2-new, TurnCount: 2}) via either onSessionID or res.Cancelled.
func TestSlowCancelledFreshTurnCannotOverwriteNewerTurnSession(t *testing.T) {
	tmpBin := t.TempDir()
	stateDir := t.TempDir()
	script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, sys, time

state = %q
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))

if n == 1:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    open(os.path.join(state, "call1_started"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    # Wait until Turn 2 has completed and recorded its session before emitting Turn 1's late session ID.
    deadline = time.time() + 1.5
    while not os.path.exists(os.path.join(state, "call2_done")) and time.time() < deadline:
        time.sleep(0.02)
    time.sleep(0.05)
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-turn1-late"}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-turn1-late", "is_error": False}), flush=True)
    open(os.path.join(state, "call1_done"), "w").write("1")
    sys.exit(0)
else:
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-turn2-new"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "turn 2 ok"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-turn2-new", "is_error": False}), flush=True)
    open(os.path.join(state, "call2_done"), "w").write("1")
`, stateDir)
	writeFakeExecutable(t, tmpBin, "claude", script)
	t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

	runner := newTestRunnerForHardening(t, false)
	defer runner.Close()
	local := runner.fleet.LocalSlug()

	// Turn 0 (turnPos=1) starts fresh (sessID == "").
	td, err := runner.CreateThread(context.Background(), local, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "slow turn 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

	if _, err := runner.CancelTurn(context.Background(), local, td.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate prevDone timeout expiring so Turn 2 runs while Turn 1 is still winding down.
	k := threadKey(local, td.ID)
	runner.mu.Lock()
	delete(runner.cancelling, k)
	runner.mu.Unlock()

	if _, err := runner.SendMessage(context.Background(), local, td.ID, SendMessageRequest{Text: "turn 2"}); err != nil {
		t.Fatal(err)
	}
	waitForRunnerThreadIdle(t, runner, local, td.ID, 5*time.Second)
	waitForFile(t, filepath.Join(stateDir, "call1_done"), 3*time.Second)
	time.Sleep(100 * time.Millisecond)

	runner.mu.Lock()
	got := runner.providerSessions[k][AgentClaude]
	runner.mu.Unlock()
	if got.SessionID != "sid-turn2-new" || got.TurnCount != 2 {
		t.Fatalf("slow-cancelling Turn 1 overwrote Turn 2 session: got %+v, want {SessionID:sid-turn2-new TurnCount:2}", got)
	}
}
