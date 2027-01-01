package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestAsideServer(t *testing.T) (*Server, string) {
	t.Helper()
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	srv := NewServer(Config{
		RepoRoot: repoDir,
		HomeDir:  homeDir,
		Mode:     "local",
		Demo:     false,
	})
	t.Cleanup(srv.Close)
	return srv, srv.fleet.LocalSlug()
}

func TestBuildAsidePromptBoundsAndIncludesContext(t *testing.T) {
	turns := make([]Turn, 0, 14)
	for i := 0; i < 14; i++ {
		turns = append(turns, Turn{
			ID:          "t-" + string(rune('a'+i)),
			Index:       i,
			Prompt:      "Prompt step",
			AssistantMD: strings.Repeat("detailed explanation ", 40),
			EditedFiles: []string{"internal/workspace/aside.go"},
		})
	}
	turns[len(turns)-1].Streaming = true
	turns[len(turns)-1].Steps = []ToolStep{
		{ID: "s1", Kind: "read", Label: "Read server.go", Status: "ok"},
		{ID: "s2", Kind: "bash", Label: "go test ./...", Status: "running"},
	}

	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:       "thr-ctx",
			Machine:  "local",
			Title:    "Refactor slash commands",
			Branch:   "workspace-slash-commands",
			Worktree: "/home/dev/kanali-workspace-slash-commands",
			Status:   "working",
		},
		Turns: turns,
	}

	prompt := buildAsidePrompt(td, "local", td.Worktree, td.Branch, "Line 1?\nLine 2?")
	if !strings.Contains(prompt, "Read-only: do NOT call tools") {
		t.Fatalf("missing read-only instruction")
	}
	if !strings.Contains(prompt, "showing most recent 10 turns") {
		t.Fatalf("expected recent-turns notice, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "currently working on an active turn") {
		t.Fatalf("expected active turn status")
	}
	if !strings.Contains(prompt, "go test ./... [running]") {
		t.Fatalf("expected running step label in prompt")
	}
	if !strings.Contains(prompt, "internal/workspace/aside.go") {
		t.Fatalf("expected edited file in prompt")
	}
	if !strings.Contains(prompt, "Line 1?\nLine 2?") {
		t.Fatalf("expected multiline side question preserved")
	}
}

func TestBuildAsideCommandAllAgents(t *testing.T) {
	cases := []struct {
		agent    AgentKind
		model    string
		wantBin  string
		wantArgs []string
	}{
		{AgentClaude, "claude-sonnet-4-6", "claude", []string{"-p", "--tools", "", "--no-session-persistence", "--permission-mode", "plan", "--output-format", "json", "--model", "claude-sonnet-4-6"}},
		{AgentCodex, "gpt-5.3-codex", "codex", []string{"exec", "--ephemeral", "--json", "-s", "read-only", "-m", "gpt-5.3-codex"}},
		{AgentAgy, "gemini-3-pro", "agy", []string{"--mode", "plan", "--output-format", "text", "--model", "gemini-3-pro"}},
		{AgentGemini, "gemini-2.5-pro", "gemini", []string{"--approval-mode", "plan", "-o", "json", "-m", "gemini-2.5-pro"}},
		{AgentOpenCode, "anthropic/claude-sonnet-4-5", "opencode", []string{"run", "--archived", "--format", "json", "-m", "anthropic/claude-sonnet-4-5"}},
		{AgentPi, "anthropic/claude-sonnet-4-5", "pi", []string{"-p", "--no-session", "--no-tools", "--mode", "text", "--provider", "anthropic", "--model", "claude-sonnet-4-5"}},
	}

	for _, tc := range cases {
		inv := buildAsideCommand(asideRunSpec{
			Agent:  tc.agent,
			Model:  tc.model,
			Prompt: "what is this branch?",
		})
		if inv.Bin != tc.wantBin {
			t.Fatalf("%s: bin = %q, want %q", tc.agent, inv.Bin, tc.wantBin)
		}
		joined := strings.Join(inv.Args, "\x00")
		for _, want := range tc.wantArgs {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s: args %v missing %q", tc.agent, inv.Args, want)
			}
		}
	}
}

func TestParseAsideOutputProtocols(t *testing.T) {
	ans, mod, errMsg := parseAsideOutput("claude", `{"type":"result","result":"Short **markdown** answer.","is_error":false,"modelUsage":{"claude-sonnet-4-6":{"inputTokens":12}}}`)
	if errMsg != "" || ans != "Short **markdown** answer." || mod != "claude-sonnet-4-6" {
		t.Fatalf("claude parse mismatch: ans=%q mod=%q err=%q", ans, mod, errMsg)
	}

	ans, _, errMsg = parseAsideOutput("codex", "{\"type\":\"thread.started\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"Codex answer\"}}\n")
	if errMsg != "" || ans != "Codex answer" {
		t.Fatalf("codex parse mismatch: ans=%q err=%q", ans, errMsg)
	}

	ans, _, errMsg = parseAsideOutput("gemini", `{"response":"Gemini answer"}`)
	if errMsg != "" || ans != "Gemini answer" {
		t.Fatalf("gemini parse mismatch: ans=%q err=%q", ans, errMsg)
	}

	ans, _, errMsg = parseAsideOutput("opencode", "{\"type\":\"text\",\"part\":{\"type\":\"text\",\"text\":\"Open\"}}\n{\"type\":\"text\",\"part\":{\"type\":\"text\",\"text\":\"Code\"}}\n")
	if errMsg != "" || ans != "OpenCode" {
		t.Fatalf("opencode parse mismatch: ans=%q err=%q", ans, errMsg)
	}

	ans, _, errMsg = parseAsideOutput("agy", "Plain agy answer\n")
	if errMsg != "" || ans != "Plain agy answer" {
		t.Fatalf("agy parse mismatch: ans=%q err=%q", ans, errMsg)
	}

	_, _, errMsg = parseAsideOutput("claude", `{"type":"result","result":"rate limit exceeded","is_error":true}`)
	if errMsg != "rate limit exceeded" {
		t.Fatalf("expected error message, got %q", errMsg)
	}
}

func TestThreadAsideDoesNotMutateThreadAndRunsWhileWorking(t *testing.T) {
	srv, slug := newTestAsideServer(t)

	// Create a thread directly without spawning an external CLI.
	td, err := srv.runner.CreateThread(context.Background(), slug, CreateThreadRequest{
		Title: "Active build thread",
		Agent: AgentClaude,
		Model: "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}

	// Seed a turn and mark the thread actively working (simulating a live streaming turn).
	k := threadKey(slug, td.ID)
	srv.runner.mu.Lock()
	managed := srv.runner.managed[k]
	managed.Status = "working"
	managed.Bucket = BucketActive
	managed.Turns = []Turn{
		{
			ID:          "turn-1",
			Index:       0,
			Prompt:      "Implement slash commands",
			AssistantMD: "Working on aside.go...",
			Streaming:   true,
			EditedFiles: []string{"internal/workspace/aside.go"},
		},
	}
	managed.TurnCount = 1
	origUpdated := managed.UpdatedAt
	srv.runner.active[k] = &activeRun{cancel: func() {}, turnID: "turn-1"}
	srv.runner.setProviderSessionLocked(k, AgentClaude, "sess-main-123", 1)
	srv.runner.mu.Unlock()

	var capturedPrompt string
	srv.asideExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		capturedPrompt = spec.Prompt
		return asideExecResult{
			AnswerMD:      "It is currently editing `internal/workspace/aside.go`.",
			ExecutedModel: "claude-sonnet-4-6",
		}, nil
	}

	threadsBefore := len(srv.runner.ListThreads(context.Background(), slug, ""))

	body, _ := json.Marshal(AsideQuestionRequest{
		Question: "Which file is being edited right now?\nBe brief.",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/threads/"+td.ID+"/aside", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp AsideQuestionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.AnswerMD != "It is currently editing `internal/workspace/aside.go`." {
		t.Fatalf("unexpected answer: %q", resp.AnswerMD)
	}
	if resp.Agent != AgentClaude || resp.Model != "claude-sonnet-4-6" {
		t.Fatalf("unexpected agent/model: %+v", resp)
	}
	if !strings.Contains(capturedPrompt, "internal/workspace/aside.go") {
		t.Fatalf("aside prompt did not include thread edited files")
	}

	// Verify zero mutation of thread turns, updated_at, session ID, active run, or thread list count.
	threadsAfter := len(srv.runner.ListThreads(context.Background(), slug, ""))
	if threadsAfter != threadsBefore {
		t.Fatalf("sidebar thread count changed: before=%d after=%d", threadsBefore, threadsAfter)
	}
	after, err := srv.runner.GetThread(context.Background(), slug, td.ID)
	if err != nil {
		t.Fatalf("get thread after aside: %v", err)
	}
	if len(after.Turns) != 1 || after.UpdatedAt != origUpdated || after.Status != "working" {
		t.Fatalf("thread was mutated by aside: turns=%d status=%q updated=%q", len(after.Turns), after.Status, after.UpdatedAt)
	}
	srv.runner.mu.Lock()
	sess := srv.runner.providerSessions[k][AgentClaude]
	_, stillActive := srv.runner.active[k]
	srv.runner.mu.Unlock()
	if sess.SessionID != "sess-main-123" || !stillActive {
		t.Fatalf("provider session or active run mutated: sess=%+v stillActive=%v", sess, stillActive)
	}
}

func TestMachineAsideWithoutActiveThread(t *testing.T) {
	srv, slug := newTestAsideServer(t)
	srv.asideExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		if spec.Agent != AgentGemini {
			t.Fatalf("expected gemini, got %s", spec.Agent)
		}
		return asideExecResult{
			AnswerMD:      "Quick workspace answer.",
			ExecutedModel: "gemini-2.5-pro",
		}, nil
	}

	body, _ := json.Marshal(AsideQuestionRequest{
		Question: "What branch is active?",
		Agent:    AgentGemini,
		Model:    "gemini-2.5-pro",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/aside", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp AsideQuestionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.AnswerMD != "Quick workspace answer." {
		t.Fatalf("unexpected answer: %q", resp.AnswerMD)
	}
	if len(srv.runner.ListThreads(context.Background(), slug, "")) != 0 {
		t.Fatalf("machine aside must not create a thread")
	}
}

func TestAsideTimeoutCancelAndConcurrencyCap(t *testing.T) {
	srv, slug := newTestAsideServer(t)
	srv.asideTimeout = 80 * time.Millisecond

	srv.asideExecFn = func(ctx context.Context, _ asideRunSpec) (asideExecResult, error) {
		<-ctx.Done()
		return asideExecResult{}, ctx.Err()
	}

	// 1. Timeout returns 504.
	body, _ := json.Marshal(AsideQuestionRequest{Question: "slow question"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/aside", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on timeout, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Client cancel aborts immediately.
	srv.asideTimeout = 5 * time.Second
	cancelCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/aside", bytes.NewReader(body)).WithContext(cancelCtx)
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != 499 {
		t.Fatalf("expected 499 on client cancel, got %d", rec2.Code)
	}

	// 3. Concurrency semaphore rejects overflow with 429.
	started := make(chan struct{}, maxConcurrentAsideRequests)
	release := make(chan struct{})
	srv.asideExecFn = func(ctx context.Context, _ asideRunSpec) (asideExecResult, error) {
		started <- struct{}{}
		select {
		case <-release:
			return asideExecResult{AnswerMD: "ok"}, nil
		case <-ctx.Done():
			return asideExecResult{}, ctx.Err()
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < maxConcurrentAsideRequests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/aside", bytes.NewReader(body))
			srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
		}()
	}
	for i := 0; i < maxConcurrentAsideRequests; i++ {
		<-started
	}

	overflowRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(overflowRec, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/aside", bytes.NewReader(body)))
	close(release)
	wg.Wait()

	if overflowRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when aside concurrency cap reached, got %d", overflowRec.Code)
	}
}

func TestMergeLiveACPCommandsSkipsAsideBuiltins(t *testing.T) {
	mgr := &agyACPManager{}
	mgr.setAvailableCommands([]SlashCommandOption{
		{Name: "/aside", Description: "Duplicate aside"},
		{Name: "btw", Description: "Duplicate btw"},
		{Name: "side", Description: "Duplicate side"},
		{Name: "review-pr", Description: "Custom agent command"},
	})
	got := mergeLiveACPCommands(nil, mgr)
	if len(got) != 1 || got[0].Name != "review-pr" {
		t.Fatalf("expected only custom non-builtin command, got %+v", got)
	}
}

func TestCrossAgentAsideDoesNotInheritSourceAgentModel(t *testing.T) {
	srv, slug := newTestAsideServer(t)
	if _, err := srv.notifier.UpdatePreferences(slug, MachinePreferencesPatch{
		AgentDefaults: map[AgentKind]AgentModelDefault{
			AgentClaude: {Model: "claude-fable-5-2", Effort: EffortHigh},
		},
	}); err != nil {
		t.Fatal(err)
	}

	agyThread, err := srv.runner.CreateThread(context.Background(), slug, CreateThreadRequest{
		Title: "Agy thread",
		Agent: AgentAgy,
		Model: "gemini-4-neon-high",
	})
	if err != nil {
		t.Fatal(err)
	}

	var gotSpec asideRunSpec
	srv.asideExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		gotSpec = spec
		return asideExecResult{AnswerMD: "ok", ExecutedModel: spec.Model}, nil
	}
	body, _ := json.Marshal(AsideQuestionRequest{
		Agent:    AgentClaude,
		Question: "Check this file",
	})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/threads/"+agyThread.ID+"/aside", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res AsideQuestionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if gotSpec.Agent != AgentClaude || gotSpec.Model != "claude-fable-5-2" || res.Model != "claude-fable-5-2" {
		t.Fatalf("cross-agent aside got spec=(%q, %q) res=%+v, want (claude, claude-fable-5-2)", gotSpec.Agent, gotSpec.Model, res)
	}
}
