package workspace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchThreadDetail_ScopesAndModes(t *testing.T) {
	td := ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-search-1",
			Machine:   "kanali",
			Title:     "Fix TokenRefresh race",
			UpdatedAt: "2026-12-20T14:00:00Z",
		},
		Turns: []Turn{
			{
				ID:     "turn-1",
				Index:  0,
				Prompt: "Please investigate why tokenRefresh fails on retry.",
				Steps: []ToolStep{
					{
						ID:       "step-1",
						Kind:     "bash",
						Label:    "Run auth tests",
						Command:  "go test ./internal/auth -run TestTokenRefresh",
						Output:   "FAIL: TokenRefresh returned stale nonce",
						FilePath: "internal/auth/refresh.go",
						Substeps: []ToolStep{
							{
								ID:     "sub-1",
								Kind:   "read",
								Label:  "Read refresh.go",
								Output: "func retryTokenRefresh() error { return nil }",
							},
						},
					},
				},
				AssistantMD: "Root cause: mutex released before TokenRefresh committed.",
			},
		},
	}

	// Case-insensitive substring across all scopes.
	m, err := CompileSearchMatcher("tokenrefresh", false, false, false)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	res, ok := SearchThreadDetail(td, m, SearchScopeAll)
	if !ok {
		t.Fatal("expected match")
	}
	if !res.TitleMatch {
		t.Fatal("expected TitleMatch=true")
	}
	if res.MatchCount < 5 {
		t.Fatalf("expected >=5 matches across title, prompt, reply, steps & substeps; got %d", res.MatchCount)
	}
	if len(res.Matches) != maxSnippetsPerThread {
		t.Fatalf("expected %d capped snippets, got %d", maxSnippetsPerThread, len(res.Matches))
	}

	// Case-sensitive search only hits exact TokenRefresh casing (not tokenRefresh).
	mCase, err := CompileSearchMatcher("TokenRefresh", true, false, false)
	if err != nil {
		t.Fatalf("compile case: %v", err)
	}
	resPromptCase, ok := SearchThreadDetail(td, mCase, SearchScopePrompts)
	if ok || resPromptCase.MatchCount != 0 {
		t.Fatalf("expected 0 case-sensitive matches in prompt, got %+v", resPromptCase)
	}
	resReplyCase, ok := SearchThreadDetail(td, mCase, SearchScopeReplies)
	if !ok || resReplyCase.MatchCount != 1 {
		t.Fatalf("expected 1 case-sensitive match in reply, got %+v", resReplyCase)
	}

	// Whole-word search rejects partial substring matches like "token" inside "tokenRefresh".
	mWord, err := CompileSearchMatcher("token", false, true, false)
	if err != nil {
		t.Fatalf("compile word: %v", err)
	}
	if _, ok := SearchThreadDetail(td, mWord, SearchScopeAll); ok {
		t.Fatal("expected whole-word search for 'token' not to match 'tokenRefresh'")
	}

	// Tools scope finds step & nested substep matches and excludes title/prompt/reply.
	mTools, err := CompileSearchMatcher("retryTokenRefresh", true, false, false)
	if err != nil {
		t.Fatalf("compile tools: %v", err)
	}
	resTools, ok := SearchThreadDetail(td, mTools, SearchScopeTools)
	if !ok || resTools.MatchCount != 1 {
		t.Fatalf("expected 1 match inside substep, got %+v", resTools)
	}
	if resTools.Matches[0].Source != "tool" || resTools.Matches[0].StepID != "sub-1" {
		t.Fatalf("expected substep source metadata, got %+v", resTools.Matches[0])
	}

	// Regex search with zero-width guard.
	mZero, err := CompileSearchMatcher("^|mutex", false, false, true)
	if err != nil {
		t.Fatalf("compile zero-width regex: %v", err)
	}
	resZero, ok := SearchThreadDetail(td, mZero, SearchScopeReplies)
	if !ok || resZero.MatchCount != 1 {
		t.Fatalf("expected 1 non-empty match for zero-width alternation, got %+v", resZero)
	}

	// Invalid regex returns ErrInvalidSearchQuery.
	if _, err := CompileSearchMatcher("[unclosed", false, false, true); err == nil {
		t.Fatal("expected error for invalid regex")
	}
}

func TestBuildSearchSnippet_UTF16Offsets(t *testing.T) {
	// Leading surrogate-pair emoji (2 UTF-16 code units, 4 UTF-8 bytes).
	text := "🚀 deploy pipeline failed on gateway_tls handshake timeout"
	start := strings.Index(text, "gateway_tls")
	end := start + len("gateway_tls")
	snippet, ms, me := buildSearchSnippet(text, start, end)
	// Verify UTF-16 code unit count matches JS String.prototype.slice offsets.
	wantStart := utf16CodeUnitLen(snippet[:strings.Index(snippet, "gateway_tls")])
	wantEnd := wantStart + len("gateway_tls")
	if ms != wantStart || me != wantEnd {
		t.Fatalf("snippet=%q got [%d,%d] want [%d,%d]", snippet, ms, me, wantStart, wantEnd)
	}
}

func TestHandleSearchThreads_MemoryAndPersistedDisk(t *testing.T) {
	tmp := t.TempDir()
	threadsDir := filepath.Join(tmp, "threads")
	store := NewThreadStore(threadsDir)

	// Persist a cold thread to disk that is NOT loaded into r.managed.
	coldDetail := ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-cold-disk",
			Machine:   "local-box",
			Title:     "Cold persisted thread",
			UpdatedAt: "2026-12-19T10:00:00Z",
		},
		Turns: []Turn{
			{
				ID:          "t-cold-1",
				Index:       0,
				Prompt:      "Why did nebula_handshake fail?",
				AssistantMD: "Check certificate rotation in nebula_handshake.",
			},
		},
	}
	if err := store.SaveThread(persistedThreadRecord{Detail: coldDetail}); err != nil {
		t.Fatalf("SaveThread: %v", err)
	}
	if err := store.SaveIndex([]ThreadSummary{coldDetail.ThreadSummary}); err != nil {
		t.Fatalf("SaveIndex: %v", err)
	}

	srv := NewServer(Config{
		RepoRoot:      tmp,
		HomeDir:       tmp,
		AttachmentDir: filepath.Join(tmp, "att"),
		ThreadsDir:    threadsDir,
		PrefsPath:     filepath.Join(tmp, "prefs.json"),
		Demo:          false,
	})
	defer srv.Close()
	local := srv.fleet.LocalSlug()

	// Add a hot in-memory thread with a title match so it ranks above the cold thread.
	hotDetail := ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-hot-mem",
			Machine:   local,
			Title:     "Debug nebula_handshake timeout",
			UpdatedAt: "2026-12-20T12:00:00Z",
		},
		Turns: []Turn{
			{
				ID:     "t-hot-1",
				Index:  0,
				Prompt: "Inspect live logs.",
			},
		},
	}
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, hotDetail.ID)] = &hotDetail
	srv.runner.mu.Unlock()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Search hits both hot and cold threads without loading cold thread into r.managed.
	resp, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/threads/search?q=" + url.QueryEscape("nebula_handshake"))
	if err != nil {
		t.Fatalf("GET search: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var out ThreadSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.TotalThreads != 2 || len(out.Results) != 2 {
		t.Fatalf("expected 2 matching threads, got %+v", out)
	}
	if out.Results[0].Thread.ID != "thr-hot-mem" || !out.Results[0].TitleMatch {
		t.Fatalf("expected title-matched hot thread first, got %+v", out.Results[0])
	}
	if out.Results[1].Thread.ID != "thr-cold-disk" || out.Results[1].MatchCount != 2 {
		t.Fatalf("expected cold persisted thread second with 2 matches, got %+v", out.Results[1])
	}

	// Verify searching cold threads did not bloat r.managed.
	srv.runner.mu.Lock()
	_, loadedCold := srv.runner.managed[threadKey(local, "thr-cold-disk")]
	srv.runner.mu.Unlock()
	if loadedCold {
		t.Fatal("searching persisted disk threads should not hydrate r.managed")
	}

	// Invalid regex returns 400.
	badResp, err := http.Get(ts.URL + "/api/v1/machines/" + local + "/threads/search?regex=1&q=" + url.QueryEscape("[broken"))
	if err != nil {
		t.Fatalf("GET invalid regex: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid regex status = %d, want 400", badResp.StatusCode)
	}
}
