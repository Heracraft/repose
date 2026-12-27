package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
