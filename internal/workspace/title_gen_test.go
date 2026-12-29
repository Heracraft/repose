package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestTitleServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	threadsDir := t.TempDir()
	srv := NewServer(Config{
		RepoRoot:   repoDir,
		HomeDir:    homeDir,
		ThreadsDir: threadsDir,
		Mode:       "local",
		Demo:       false,
	})
	// Simulate local turn execution so unit tests do not invoke real CLIs for turns,
	// while still letting titleExecFn drive title generation deterministically.
	srv.runner.simulateLocal = true
	t.Cleanup(srv.Close)
	return srv, srv.fleet.LocalSlug(), threadsDir
}

func TestParseGeneratedThreadTitle(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantTitle  string
		wantRefine bool
		wantOK     bool
	}{
		{
			name:       "valid json no refine",
			raw:        `{"title":"Fix preview port detection","needsRefinement":false}`,
			wantTitle:  "Fix preview port detection",
			wantRefine: false,
			wantOK:     true,
		},
		{
			name:       "valid json needs refinement",
			raw:        `{"title":"Investigate issue","needsRefinement":true}`,
			wantTitle:  "Investigate issue",
			wantRefine: true,
			wantOK:     true,
		},
		{
			name:       "fenced json",
			raw:        "```json\n{\"title\": \"Add OAuth PKCE flow\", \"needsRefinement\": false}\n```",
			wantTitle:  "Add OAuth PKCE flow",
			wantRefine: false,
			wantOK:     true,
		},
		{
			name:       "embedded json with chatter",
			raw:        `Sure! {"title": "Migrate SQLite session store", "needsRefinement": false} Hope that helps.`,
			wantTitle:  "Migrate SQLite session store",
			wantRefine: false,
			wantOK:     true,
		},
		{
			name:       "plain text stripped wrappers and punctuation",
			raw:        "Title: **\"Fix login redirect loop.\"**\nExtra commentary line",
			wantTitle:  "Fix login redirect loop",
			wantRefine: false,
			wantOK:     true,
		},
		{
			name:   "rejects placeholder title",
			raw:    `{"title":"New thread","needsRefinement":false}`,
			wantOK: false,
		},
		{
			name:   "rejects literal word title",
			raw:    "Title: title",
			wantOK: false,
		},
		{
			name:   "rejects empty and malformed json",
			raw:    `{"foo":"bar"}`,
			wantOK: false,
		},
		{
			name:      "truncates overly long title on word boundary",
			raw:       `{"title":"Refactor workspace daemon event broker and preview proxy forwarding architecture across all agents","needsRefinement":false}`,
			wantTitle: "Refactor workspace daemon event broker and preview proxy forwarding…",
			wantOK:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTitle, gotRefine, gotOK := parseGeneratedThreadTitle(tc.raw)
			if gotOK != tc.wantOK {
				t.Fatalf("ok=%v, want %v (title=%q)", gotOK, tc.wantOK, gotTitle)
			}
			if !tc.wantOK {
				return
			}
			if gotTitle != tc.wantTitle {
				t.Fatalf("title=%q, want %q", gotTitle, tc.wantTitle)
			}
			if gotRefine != tc.wantRefine {
				t.Fatalf("needsRefinement=%v, want %v", gotRefine, tc.wantRefine)
			}
		})
	}
}

func waitForThreadTitle(t *testing.T, srv *Server, machine, threadID, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		td, err := srv.runner.GetThread(context.Background(), machine, threadID)
		if err == nil && td.Title == want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	td, err := srv.runner.GetThread(context.Background(), machine, threadID)
	got := ""
	if err == nil {
		got = td.Title
	}
	t.Fatalf("timed out waiting for thread %s title %q (got %q)", threadID, want, got)
}

func TestAutoTitleInitialAndManualRenameProtection(t *testing.T) {
	srv, machine, threadsDir := newTestTitleServer(t)

	var calls atomic.Int32
	srv.runner.titleExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		calls.Add(1)
		if !strings.Contains(spec.Prompt, titleGenInitialHeader) {
			return asideExecResult{}, errors.New("expected initial title header")
		}
		return asideExecResult{
			AnswerMD: `{"title":"Fix preview port detection","needsRefinement":false}`,
		}, nil
	}

	// 1. Thread without explicit title auto-generates title asynchronously.
	td, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	_, err = srv.runner.SendMessage(context.Background(), machine, td.ID, SendMessageRequest{
		Text: "The preview tab fails to detect Vite servers running on ports above 10000 and needs a reload.",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitForThreadTitle(t, srv, machine, td.ID, "Fix preview port detection")

	// 2. Thread created with an explicit manual title must NOT be auto-titled.
	beforeCalls := calls.Load()
	tdManual, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
		Title: "Custom pinned name",
	})
	if err != nil {
		t.Fatalf("CreateThread manual: %v", err)
	}
	_, err = srv.runner.SendMessage(context.Background(), machine, tdManual.ID, SendMessageRequest{
		Text: "Investigate why memory spikes on host startup when ten guests boot simultaneously.",
	})
	if err != nil {
		t.Fatalf("SendMessage manual: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if calls.Load() != beforeCalls {
		t.Fatalf("expected no title generation for explicitly titled thread, calls went %d -> %d", beforeCalls, calls.Load())
	}
	gotManual, _ := srv.runner.GetThread(context.Background(), machine, tdManual.ID)
	if gotManual.Title != "Custom pinned name" {
		t.Fatalf("manual title mutated to %q", gotManual.Title)
	}

	// 3. Mid-flight manual rename must win over an in-flight background title generation.
	started := make(chan struct{})
	release := make(chan struct{})
	srv.runner.titleExecFn = func(_ context.Context, _ asideRunSpec) (asideExecResult, error) {
		close(started)
		<-release
		return asideExecResult{
			AnswerMD: `{"title":"Stale generated title","needsRefinement":false}`,
		}, nil
	}

	tdRace, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatalf("CreateThread race: %v", err)
	}
	_, err = srv.runner.SendMessage(context.Background(), machine, tdRace.ID, SendMessageRequest{
		Text: "Debug flaky websocket reconnection when laptop wakes up from sleep after an hour.",
	})
	if err != nil {
		t.Fatalf("SendMessage race: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("title generation did not start")
	}

	renamed := "Laptop wake WS fix"
	if _, err := srv.runner.UpdateThread(context.Background(), machine, tdRace.ID, UpdateThreadRequest{
		Title: &renamed,
	}); err != nil {
		t.Fatalf("UpdateThread rename: %v", err)
	}
	close(release)
	time.Sleep(80 * time.Millisecond)

	gotRace, _ := srv.runner.GetThread(context.Background(), machine, tdRace.ID)
	if gotRace.Title != renamed {
		t.Fatalf("expected manual rename %q to survive in-flight title gen, got %q", renamed, gotRace.Title)
	}

	// 4. TitleManual persists across ThreadStore reload.
	srv.runner.FlushPersistence()
	store := NewThreadStore(threadsDir)
	rec, ok := store.LoadThread(tdRace.ID, machine)
	if !ok {
		t.Fatalf("LoadThread(%s) returned false", tdRace.ID)
	}
	if !rec.TitleManual {
		t.Fatalf("expected TitleManual=true to be persisted for renamed thread %s", tdRace.ID)
	}
}

func TestAutoTitleTwoPhaseNeedsRefinement(t *testing.T) {
	srv, machine, _ := newTestTitleServer(t)

	var mu sync.Mutex
	var prompts []string
	srv.runner.titleExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		mu.Lock()
		prompts = append(prompts, spec.Prompt)
		idx := len(prompts)
		mu.Unlock()
		if idx == 1 {
			return asideExecResult{
				AnswerMD: `{"title":"Investigate issue","needsRefinement":true}`,
			}, nil
		}
		return asideExecResult{
			AnswerMD: `{"title":"Fix OAuth callback redirect loop","needsRefinement":false}`,
		}, nil
	}

	td, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	_, err = srv.runner.SendMessage(context.Background(), machine, td.ID, SendMessageRequest{
		Text: "fix this",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	waitForThreadTitle(t, srv, machine, td.ID, "Fix OAuth callback redirect loop")

	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("expected exactly 2 title gen calls (initial + 1 refinement), got %d", len(prompts))
	}
	if !strings.Contains(prompts[0], titleGenInitialHeader) {
		t.Fatalf("call 1 missing initial header")
	}
	if !strings.Contains(prompts[1], titleGenRegenerateHeader) {
		t.Fatalf("call 2 missing regenerate header")
	}
	if !strings.Contains(prompts[1], "USER (turn 1): fix this") {
		t.Fatalf("call 2 missing turn history: %s", prompts[1])
	}
}

func TestRegenerateThreadTitleHTTP(t *testing.T) {
	srv, machine, _ := newTestTitleServer(t)

	// 1. 404 for unknown thread.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/threads/does-not-exist/regenerate-title", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown thread status=%d, want 404", rec.Code)
	}

	// 2. 400 for thread with zero turns.
	emptyTD, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/threads/"+emptyTD.ID+"/regenerate-title", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty thread status=%d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// 3. 200 on thread with turns — even if previously manually renamed.
	srv.runner.titleExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		if strings.Contains(spec.Prompt, titleGenRegenerateHeader) {
			return asideExecResult{AnswerMD: `{"title":"Regenerated durable title","needsRefinement":false}`}, nil
		}
		return asideExecResult{AnswerMD: `{"title":"Initial title","needsRefinement":false}`}, nil
	}
	td, err := srv.runner.CreateThread(context.Background(), machine, CreateThreadRequest{
		Agent: AgentClaude,
		Title: "Temporary manual label",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	_, err = srv.runner.SendMessage(context.Background(), machine, td.ID, SendMessageRequest{
		Text: "Audit token refresh race condition across concurrent API clients.",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/threads/"+td.ID+"/regenerate-title", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("regenerate status=%d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var payload struct {
		Thread ThreadSummary `json:"thread"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Thread.Title != "Regenerated durable title" {
		t.Fatalf("regenerated title=%q, want %q", payload.Thread.Title, "Regenerated durable title")
	}

	// 4. 502 when CLI fails.
	srv.runner.titleExecFn = func(_ context.Context, _ asideRunSpec) (asideExecResult, error) {
		return asideExecResult{}, errors.New("provider unavailable")
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+machine+"/threads/"+td.ID+"/regenerate-title", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("failed CLI status=%d, want 502", rec.Code)
	}
}

func TestAutomatedTitlePromptsFilteredFromTranscriptScanner(t *testing.T) {
	initial := buildInitialThreadTitlePrompt("repose", "Fix preview tabs", nil)
	if !isAutomatedSubagentPrompt(initial) {
		t.Fatalf("expected initial title prompt to be filtered from transcript scanner")
	}
	regen := buildRegenerateThreadTitlePrompt("Old", "repose", []Turn{{Prompt: "Fix preview tabs"}})
	if !isAutomatedSubagentPrompt(regen) {
		t.Fatalf("expected regenerate title prompt to be filtered from transcript scanner")
	}
	aside := buildAsidePrompt(nil, "local", "/repo", "main", "what port is open?")
	if !isAutomatedSubagentPrompt(aside) {
		t.Fatalf("expected aside prompt to be filtered from transcript scanner")
	}
	if isAutomatedSubagentPrompt("Help me refactor the authentication middleware.") {
		t.Fatalf("normal user prompt must not be filtered")
	}
}

func TestPickFastestTitleModel(t *testing.T) {
	t.Run("claude prefers newest haiku over dated older haiku", func(t *testing.T) {
		models := []AgentModelOption{
			{ID: "claude-haiku-4-5-20251001"},
			{ID: "claude-opus-5-6"},
			{ID: "claude-haiku-5-5"},
			{ID: "claude-sonnet-5-6"},
		}
		if got := pickFastestTitleModel(AgentClaude, models, "claude-opus-5-6"); got != "claude-haiku-5-5" {
			t.Fatalf("got %q, want claude-haiku-5-5", got)
		}
		if got := pickFastestTitleModel(AgentClaude, nil, "claude-opus-5-6"); got != "haiku" {
			t.Fatalf("empty catalog got %q, want haiku alias", got)
		}
	})

	t.Run("agy picks fast low tier instead of neon-high", func(t *testing.T) {
		models := []AgentModelOption{
			{ID: "gemini-4-neon-high"},
			{ID: "gemini-4-carbon-low"},
			{ID: "gemini-helium-low"},
			{ID: "gemini-4-hydrogen-low"},
			{ID: "claude-opus-5-5-high"},
		}
		if got := pickFastestTitleModel(AgentAgy, models, "gemini-4-neon-high"); got != "gemini-4-hydrogen-low" {
			t.Fatalf("got %q, want gemini-4-hydrogen-low", got)
		}
		withFlash := append(models, AgentModelOption{ID: "gemini-2.5-flash"}, AgentModelOption{ID: "gemini-2.5-flash-lite"})
		if got := pickFastestTitleModel(AgentAgy, withFlash, "gemini-4-neon-high"); got != "gemini-2.5-flash-lite" {
			t.Fatalf("got %q, want gemini-2.5-flash-lite", got)
		}
	})

	t.Run("codex picks mini or newest sol", func(t *testing.T) {
		models := []AgentModelOption{
			{ID: "gpt-5.6-sol"},
			{ID: "gpt-6.2-sol"},
			{ID: "gpt-6.2-astra"},
		}
		if got := pickFastestTitleModel(AgentCodex, models, "gpt-6.2-astra"); got != "gpt-6.2-sol" {
			t.Fatalf("got %q, want gpt-6.2-sol", got)
		}
		withMini := append(models, AgentModelOption{ID: "gpt-5.4-mini"})
		if got := pickFastestTitleModel(AgentCodex, withMini, "gpt-6.2-astra"); got != "gpt-5.4-mini" {
			t.Fatalf("got %q, want gpt-5.4-mini", got)
		}
	})

	t.Run("opencode and pi stay inside current model provider", func(t *testing.T) {
		models := []AgentModelOption{
			{ID: "google/gemini-2.5-flash-lite"},
			{ID: "anthropic/claude-opus-5-5"},
			{ID: "anthropic/claude-haiku-4-5"},
			{ID: "anthropic/claude-haiku-5-5"},
		}
		if got := pickFastestTitleModel(AgentOpenCode, models, "anthropic/claude-opus-5-5"); got != "anthropic/claude-haiku-5-5" {
			t.Fatalf("opencode got %q, want anthropic/claude-haiku-5-5", got)
		}
		if got := pickFastestTitleModel(AgentPi, models, "openai/o3"); got != "openai/o3" {
			t.Fatalf("pi without same-provider fast model got %q, want openai/o3", got)
		}
	})
}

func TestBuildTitleCommandStrippedFlags(t *testing.T) {
	claudeInv := buildTitleCommand(asideRunSpec{Agent: AgentClaude, Model: "claude-haiku-5-5", Prompt: "hello"})
	claudeJoined := strings.Join(claudeInv.Args, "\x00")
	for _, want := range []string{"--tools\x00", "--strict-mcp-config", "--disable-slash-commands", "--setting-sources\x00", "--no-chrome", "--effort\x00low", "--system-prompt", "--no-session-persistence", "--model\x00claude-haiku-5-5"} {
		if !strings.Contains(claudeJoined, want) {
			t.Fatalf("claude title args %v missing %q", claudeInv.Args, want)
		}
	}

	codexInv := buildTitleCommand(asideRunSpec{Agent: AgentCodex, Model: "gpt-6.2-sol", Prompt: "hello"})
	codexJoined := strings.Join(codexInv.Args, "\x00")
	for _, want := range []string{"--ephemeral", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules", "model_reasoning_effort=low", "-m\x00gpt-6.2-sol"} {
		if !strings.Contains(codexJoined, want) {
			t.Fatalf("codex title args %v missing %q", codexInv.Args, want)
		}
	}

	agyInv := buildTitleCommand(asideRunSpec{Agent: AgentAgy, Model: "gemini-4-hydrogen-low", Prompt: "hello"})
	agyJoined := strings.Join(agyInv.Args, "\x00")
	for _, want := range []string{"--disable-slash-commands", "--effort\x00low", "--model\x00gemini-4-hydrogen-low"} {
		if !strings.Contains(agyJoined, want) {
			t.Fatalf("agy title args %v missing %q", agyInv.Args, want)
		}
	}

	piInv := buildTitleCommand(asideRunSpec{Agent: AgentPi, Model: "anthropic/claude-haiku-5-5", Prompt: "hello"})
	piJoined := strings.Join(piInv.Args, "\x00")
	for _, want := range []string{"--no-session", "--no-tools", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-mcp", "--thinking\x00off", "--system-prompt", "--provider\x00anthropic", "--model\x00claude-haiku-5-5"} {
		if !strings.Contains(piJoined, want) {
			t.Fatalf("pi title args %v missing %q", piInv.Args, want)
		}
	}
}

func TestPickTitleGenModelDoesNotBlockOnColdDiscovery(t *testing.T) {
	homeDir := t.TempDir()
	md := NewModelDiscovery(homeDir)
	md.runCmdFn = func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, nil
		}
	}
	srv := NewServer(Config{
		RepoRoot:   t.TempDir(),
		HomeDir:    homeDir,
		ThreadsDir: t.TempDir(),
		Mode:       "local",
	})
	t.Cleanup(srv.Close)
	srv.runner.models = md

	start := time.Now()
	got := srv.runner.pickTitleGenModel(context.Background(), AgentClaude, "claude-opus-5-6")
	elapsed := time.Since(start)
	if got != "haiku" {
		t.Fatalf("got model %q, want haiku", got)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("pickTitleGenModel blocked for %v on cold discovery", elapsed)
	}
}

func TestTitleWorkerPoolClaudeReuseConcurrentFallbackAndIdleReap(t *testing.T) {
	dir := t.TempDir()
	spawnsFile := filepath.Join(dir, "spawns.log")
	oneshotFile := filepath.Join(dir, "oneshot.log")
	fakeClaude := filepath.Join(dir, "claude")
	script := `#!/usr/bin/env python3
import sys, json, os, time

args = sys.argv[1:]
is_stream = "--input-format" in args
if not is_stream:
    with open(` + `"` + oneshotFile + `"` + `, "a") as f:
        f.write("oneshot\n")
    print(json.dumps({"type":"result","result":"{\"title\":\"Concurrent fallback title\",\"needsRefinement\":false}","is_error":False,"modelUsage":{"claude-haiku-5-5":{}}}), flush=True)
    sys.exit(0)

with open(` + `"` + spawnsFile + `"` + `, "a") as f:
    f.write(f"{os.getpid()}\n")

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    text = msg.get("message", {}).get("content", "")
    if "SLOW_HOLD" in text:
        time.sleep(0.35)
    if "FORCE_ERR" in text:
        print(json.dumps({"type":"result","result":"simulated failure","is_error":True}), flush=True)
        continue
    title = "First warm title" if "FIRST" in text else "Second warm title"
    print(json.dumps({"type":"result","result":json.dumps({"title":title,"needsRefinement":False}),"is_error":False,"modelUsage":{"claude-haiku-5-5":{}}}), flush=True)
`
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	pool := newTitleWorkerPool()
	pool.idleTimeout = 150 * time.Millisecond
	pool.lookPath = func(bin string) (string, error) {
		if bin == "claude" {
			return fakeClaude, nil
		}
		return "", errors.New("not found")
	}
	t.Cleanup(pool.Close)

	// 1. Two consecutive calls reuse the exact same warm worker process.
	res1, err := pool.Run(context.Background(), asideRunSpec{Agent: AgentClaude, Model: "claude-haiku-5-5", Prompt: "FIRST prompt"})
	if err != nil {
		t.Fatalf("warm call 1 failed: %v", err)
	}
	t1, _, ok1 := parseGeneratedThreadTitle(res1.AnswerMD)
	if !ok1 || t1 != "First warm title" {
		t.Fatalf("warm call 1 title=%q ok=%v", t1, ok1)
	}
	pids := pool.PIDs()
	if len(pids) != 1 || pids[0] <= 1 {
		t.Fatalf("expected 1 warm worker PID, got %v", pids)
	}

	res2, err := pool.Run(context.Background(), asideRunSpec{Agent: AgentClaude, Model: "claude-haiku-5-5", Prompt: "SECOND prompt"})
	if err != nil {
		t.Fatalf("warm call 2 failed: %v", err)
	}
	t2, _, ok2 := parseGeneratedThreadTitle(res2.AnswerMD)
	if !ok2 || t2 != "Second warm title" {
		t.Fatalf("warm call 2 title=%q ok=%v", t2, ok2)
	}

	rawSpawns, _ := os.ReadFile(spawnsFile)
	if lines := strings.Split(strings.TrimSpace(string(rawSpawns)), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 warm worker spawn across 2 calls, got %d (%q)", len(lines), string(rawSpawns))
	}

	// 2. Concurrent call while warm worker is busy gets errTitleWorkerBusy immediately (no head-of-line stall).
	slowDone := make(chan error, 1)
	go func() {
		_, rerr := pool.Run(context.Background(), asideRunSpec{Agent: AgentClaude, Model: "claude-haiku-5-5", Prompt: "SLOW_HOLD FIRST"})
		slowDone <- rerr
	}()
	time.Sleep(40 * time.Millisecond)
	_, busyErr := pool.Run(context.Background(), asideRunSpec{Agent: AgentClaude, Model: "claude-haiku-5-5", Prompt: "concurrent"})
	if !errors.Is(busyErr, errTitleWorkerBusy) {
		t.Fatalf("expected errTitleWorkerBusy, got %v", busyErr)
	}
	if err := <-slowDone; err != nil {
		t.Fatalf("slow warm call failed: %v", err)
	}

	// 3. Idle timeout reaps the worker automatically.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(pool.PIDs()) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := pool.PIDs(); len(got) != 0 {
		t.Fatalf("expected warm worker to be reaped after idleTimeout, still had PIDs %v", got)
	}

	// 4. Error on warm worker evicts it cleanly and ThreadRunner falls back to one-shot CLI.
	srv := NewServer(Config{
		RepoRoot:   t.TempDir(),
		HomeDir:    t.TempDir(),
		ThreadsDir: t.TempDir(),
		Mode:       "local",
	})
	t.Cleanup(srv.Close)
	srv.runner.titleWorkers.lookPath = pool.lookPath
	gotTitle, _, err := srv.runner.runTitleGeneration(context.Background(), srv.fleet.LocalSlug(), AgentClaude, "claude-haiku-5-5", dir, "FORCE_ERR prompt")
	if err != nil {
		t.Fatalf("expected fallback to one-shot CLI on warm error, got err: %v", err)
	}
	if gotTitle != "Concurrent fallback title" {
		t.Fatalf("fallback title=%q, want Concurrent fallback title", gotTitle)
	}
	if _, err := os.Stat(oneshotFile); err != nil {
		t.Fatalf("expected one-shot fallback CLI to be invoked: %v", err)
	}
}

func TestTitleWorkerPoolAgyACPReuseAndPermissionDeny(t *testing.T) {
	dir := t.TempDir()
	spawnsFile := filepath.Join(dir, "agy_spawns.log")
	permDeniedFile := filepath.Join(dir, "perm_denied.log")
	fakeAgy := filepath.Join(dir, "agy")
	script := `#!/usr/bin/env python3
import sys, json, os

with open(` + `"` + spawnsFile + `"` + `, "a") as f:
    f.write(f"{os.getpid()}\n")

sess_n = 0
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    method = msg.get("method")
    mid = msg.get("id")
    if method == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"agentCapabilities":{"sessionCapabilities":{"close":{}}}}}), flush=True)
    elif method == "session/new":
        params = msg.get("params") or {}
        if params.get("mcpServers") != []:
            print(json.dumps({"jsonrpc":"2.0","id":mid,"error":{"code":-32000,"message":"mcpServers must be empty"}}), flush=True)
            continue
        sess_n += 1
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":f"s-{sess_n}"}}), flush=True)
    elif method == "session/set_config_option":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{}}), flush=True)
    elif method == "session/prompt":
        sid = (msg.get("params") or {}).get("sessionId")
        # Send an unexpected permission request to verify title worker denies it immediately.
        print(json.dumps({"jsonrpc":"2.0","id":999,"method":"session/request_permission","params":{"sessionId":sid}}), flush=True)
        reply_line = sys.stdin.readline().strip()
        reply = json.loads(reply_line)
        if ((reply.get("result") or {}).get("outcome") or {}).get("outcome") == "cancelled":
            with open(` + `"` + permDeniedFile + `"` + `, "a") as f:
                f.write("cancelled\n")
        title = f"Warm AGY title {sess_n}"
        print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":sid,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":json.dumps({"title":title,"needsRefinement":False})}}}}), flush=True)
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}}), flush=True)
    elif method == "session/close":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{}}), flush=True)
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}

	pool := newTitleWorkerPool()
	pool.lookPath = func(bin string) (string, error) {
		if bin == "agy" {
			return fakeAgy, nil
		}
		return "", errors.New("not found")
	}
	t.Cleanup(pool.Close)

	for i, want := range []string{"Warm AGY title 1", "Warm AGY title 2"} {
		res, err := pool.Run(context.Background(), asideRunSpec{Agent: AgentAgy, Model: "gemini-4-hydrogen-low", Prompt: "prompt"})
		if err != nil {
			t.Fatalf("agy warm call %d failed: %v", i+1, err)
		}
		got, _, ok := parseGeneratedThreadTitle(res.AnswerMD)
		if !ok || got != want {
			t.Fatalf("agy warm call %d: got %q (ok=%v), want %q", i+1, got, ok, want)
		}
	}

	rawSpawns, _ := os.ReadFile(spawnsFile)
	if lines := strings.Split(strings.TrimSpace(string(rawSpawns)), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 warm agy acp spawn across 2 calls, got %d", len(lines))
	}
	rawDenied, _ := os.ReadFile(permDeniedFile)
	if lines := strings.Split(strings.TrimSpace(string(rawDenied)), "\n"); len(lines) != 2 {
		t.Fatalf("expected 2 cancelled permission replies, got %q", string(rawDenied))
	}
}
