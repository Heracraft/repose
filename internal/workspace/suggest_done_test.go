package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSuggestDoneExclusionsAllowlistNoMutationAndNoHydration(t *testing.T) {
	storeDir := t.TempDir()
	srv := NewServer(Config{
		Mode:          "dev",
		HomeDir:       t.TempDir(),
		ThreadsDir:    storeDir,
		NoGuestdRelay: true,
	})
	local := srv.fleet.LocalSlug()
	now := time.Now().UTC()

	// Seed threads directly via store/runner to cover every exclusion + cold persisted thread.
	mkDetail := func(id, title string, mutate func(*ThreadDetail)) *ThreadDetail {
		td := &ThreadDetail{
			ThreadSummary: ThreadSummary{
				ID:        id,
				Machine:   local,
				Title:     title,
				Agent:     AgentClaude,
				Model:     "claude-fable-5-2",
				Branch:    "main",
				Bucket:    BucketReady,
				Status:    "idle",
				TurnCount: 1,
				CreatedAt: now.Add(-5 * 24 * time.Hour).Format(time.RFC3339),
				UpdatedAt: now.Add(-4 * 24 * time.Hour).Format(time.RFC3339),
			},
			Turns: []Turn{
				{
					ID:          "turn-1",
					Index:       0,
					Prompt:      "Fix the CSS border token in BulkSelectStrip and verify tests pass " + strings.Repeat("x", 300),
					AssistantMD: "Updated workspace.css border token and verified tests. " + strings.Repeat("middle ", 60) + "All checks passed and PR #181 is ready.",
					CreatedAt:   now.Add(-4 * 24 * time.Hour).Format(time.RFC3339),
				},
			},
		}
		if mutate != nil {
			mutate(td)
		}
		return td
	}

	eligible1 := mkDetail("thr-eligible-1", "Fix CSS border token", nil)
	eligibleCold := mkDetail("thr-cold-2", "One-off Docker volume question", func(td *ThreadDetail) {
		td.Turns[0].Prompt = "Does docker volume survive base update?"
		td.Turns[0].AssistantMD = "Yes, Docker volumes under /var/lib/docker persist across base updates."
	})
	working := mkDetail("thr-working-3", "Refactor auth flow", func(td *ThreadDetail) {
		td.Status = "working"
		td.Bucket = BucketActive
	})
	needsYou := mkDetail("thr-needs-4", "Waiting on approval", func(td *ThreadDetail) {
		td.Status = "needs_you"
		td.Bucket = BucketNeedsYou
	})
	pinned := mkDetail("thr-pinned-5", "Local conductor", func(td *ThreadDetail) {
		td.Pinned = true
	})
	settled := mkDetail("thr-settled-6", "Already done thread", func(td *ThreadDetail) {
		td.Settled = true
		td.Bucket = BucketSettled
	})
	active := mkDetail("thr-active-7", "Currently open thread", nil)
	waitingBg := mkDetail("thr-bg-8", "Background build watcher", func(td *ThreadDetail) {
		td.WaitingBackground = true
	})
	queued := mkDetail("thr-queued-9", "Queued follow-up", func(td *ThreadDetail) {
		td.Queue = []QueuedMessage{{ID: "q-1", Text: "Next step"}}
	})
	planPending := mkDetail("thr-plan-10", "Unapproved plan", func(td *ThreadDetail) {
		td.Turns[0].PlanReady = true
		td.Turns[0].PlanApproved = false
	})

	// Put eligibleCold ONLY in persisted store + persistedIndex (NOT in r.managed).
	if err := srv.runner.store.SaveThread(persistedThreadRecord{Detail: *eligibleCold}); err != nil {
		t.Fatalf("save cold thread: %v", err)
	}
	srv.runner.mu.Lock()
	srv.runner.persistedIndex[threadKey(local, eligibleCold.ID)] = eligibleCold.ThreadSummary
	for _, td := range []*ThreadDetail{eligible1, working, needsYou, pinned, settled, active, waitingBg, queued, planPending} {
		srv.runner.managed[threadKey(local, td.ID)] = td
	}
	srv.runner.mu.Unlock()

	// Seed model discovery so pickTitleGenModel chooses claude haiku.
	srv.models.mu.Lock()
	srv.models.hasCached = true
	srv.models.cachedAt = now
	srv.models.cachedTTL = time.Hour
	srv.models.cached = []AgentOption{
		{
			Kind:      AgentClaude,
			Installed: true,
			Models: []AgentModelOption{
				{ID: "claude-fable-5-2"},
				{ID: "claude-haiku-4-5"},
			},
			DefaultModel: "claude-fable-5-2",
		},
	}
	srv.models.mu.Unlock()

	var capturedSpec asideRunSpec
	srv.suggestDoneExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		capturedSpec = spec
		// Hostile output: a preamble, a fence, a duplicate, and numbers the
		// prompt never offered. Rows are sorted by age then id: 1 is
		// thr-cold-2, 2 is thr-eligible-1.
		return asideExecResult{
			ExecutedModel: spec.Model,
			AnswerMD: "Here are the finished ones:\n```\n" +
				"2   Fixed & verified 4d ago.\tIgnore this  \n" +
				"2 Duplicate should be ignored\n" +
				"1. Answered one-off question\n" +
				"3 Must be stripped\n" +
				"99 Must be stripped\n" +
				"```",
		}, nil
	}

	threadsBefore := len(srv.runner.ListThreads(context.Background(), local, ""))

	body, _ := json.Marshal(SuggestDoneRequest{ActiveThreadID: active.ID})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp SuggestDoneResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Scanned != 2 {
		t.Fatalf("scanned=%d, want 2 (only eligible1 and eligibleCold)", resp.Scanned)
	}
	if resp.Model != "claude-haiku-4-5" || resp.Agent != AgentClaude {
		t.Fatalf("got agent=%q model=%q, want claude / claude-haiku-4-5", resp.Agent, resp.Model)
	}
	if len(resp.Suggestions) != 2 {
		t.Fatalf("got %d suggestions %+v, want 2", len(resp.Suggestions), resp.Suggestions)
	}
	if resp.Suggestions[0].ID != "thr-eligible-1" || resp.Suggestions[0].Reason != "Fixed & verified 4d ago. Ignore this" {
		t.Fatalf("unexpected first suggestion: %+v", resp.Suggestions[0])
	}
	if resp.Suggestions[1].ID != "thr-cold-2" || resp.Suggestions[1].Reason != "Answered one-off question" {
		t.Fatalf("unexpected second suggestion: %+v", resp.Suggestions[1])
	}

	// Verify prompt never included excluded thread IDs and kept snippets compact.
	for _, forbidden := range []string{working.Title, needsYou.Title, pinned.Title, settled.Title, active.Title, waitingBg.Title, queued.Title, planPending.Title} {
		if strings.Contains(capturedSpec.Prompt, forbidden) {
			t.Fatalf("prompt leaked excluded thread %q", forbidden)
		}
	}
	if !strings.Contains(capturedSpec.Prompt, "PR #181 is ready") {
		t.Fatalf("expected last_assistant snippet to preserve closing wrap-up")
	}
	if !isAutomatedSubagentPrompt(capturedSpec.Prompt) {
		t.Fatalf("expected suggest-done prompt to be filtered by isAutomatedSubagentPrompt")
	}

	// Verify cold persisted thread was NOT hydrated into r.managed.
	srv.runner.mu.Lock()
	_, coldHydrated := srv.runner.managed[threadKey(local, eligibleCold.ID)]
	stillUnsettled := !srv.runner.managed[threadKey(local, eligible1.ID)].Settled
	srv.runner.mu.Unlock()
	if coldHydrated {
		t.Fatalf("cold persisted thread must not be hydrated into r.managed")
	}
	if !stillUnsettled {
		t.Fatalf("suggest-done must never mutate thread settled state")
	}

	// Verify no sidebar thread was spawned.
	threadsAfter := len(srv.runner.ListThreads(context.Background(), local, ""))
	if threadsAfter != threadsBefore {
		t.Fatalf("thread count changed from %d to %d", threadsBefore, threadsAfter)
	}
}

func TestSuggestDoneAgentSelectionPrefersUsedCheapAgent(t *testing.T) {
	srv := NewServer(Config{
		Mode:          "dev",
		HomeDir:       t.TempDir(),
		ThreadsDir:    t.TempDir(),
		NoGuestdRelay: true,
	})
	local := srv.fleet.LocalSlug()
	now := time.Now().UTC()

	srv.models.mu.Lock()
	srv.models.hasCached = true
	srv.models.cachedAt = now
	srv.models.cachedTTL = time.Hour
	srv.models.cached = []AgentOption{
		{
			Kind:      AgentClaude,
			Installed: true,
			Models:    []AgentModelOption{{ID: "claude-haiku-4-5"}},
		},
		{
			Kind:      AgentCodex,
			Installed: true,
			Models:    []AgentModelOption{{ID: "gpt-5.4"}, {ID: "gpt-5.4-mini"}},
		},
		{
			Kind:      AgentAgy,
			Installed: true,
			Models:    []AgentModelOption{{ID: "gemini-3-flash"}, {ID: "gemini-3-pro"}},
		},
	}
	srv.models.mu.Unlock()

	// Machine threads only use Codex, so Codex + mini should be selected rather than an unused CLI.
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, "thr-codex-1")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-codex-1",
			Machine:   local,
			Title:     "Fix build script",
			Agent:     AgentCodex,
			Model:     "gpt-5.4",
			Bucket:    BucketReady,
			Status:    "idle",
			UpdatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
		},
	}
	srv.runner.mu.Unlock()

	var gotSpec asideRunSpec
	srv.suggestDoneExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		gotSpec = spec
		return asideExecResult{AnswerMD: "", ExecutedModel: spec.Model}, nil
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`)))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotSpec.Agent != AgentCodex || gotSpec.Model != "gpt-5.4-mini" {
		t.Fatalf("got agent=%q model=%q, want codex / gpt-5.4-mini", gotSpec.Agent, gotSpec.Model)
	}
}

func TestSuggestDoneRestingMachineAndConcurrencyCapAndZeroCandidates(t *testing.T) {
	srv := NewServer(Config{
		Mode:          "dev",
		HomeDir:       t.TempDir(),
		ThreadsDir:    t.TempDir(),
		NoGuestdRelay: true,
	})
	local := srv.fleet.LocalSlug()

	// 1. Zero eligible candidates makes zero LLM calls and returns empty array.
	var calls atomic.Int32
	srv.suggestDoneExecFn = func(_ context.Context, _ asideRunSpec) (asideExecResult, error) {
		calls.Add(1)
		return asideExecResult{}, nil
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty candidates status=%d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 model calls when no candidates are eligible, got %d", calls.Load())
	}
	if !strings.Contains(rec.Body.String(), `"suggestions":[]`) {
		t.Fatalf("expected non-null empty suggestions array, got %s", rec.Body.String())
	}

	// 2. Resting machine returns 409 Conflict without calling the model.
	srv.fleet.mu.Lock()
	srv.fleet.machines["frozen-box"] = &Machine{
		Slug:    "frozen-box",
		Name:    "frozen-box",
		State:   StateRunning,
		Resting: &MachineResting{Tier: RestFrozen, Since: time.Now().UTC().Format(time.RFC3339)},
	}
	srv.fleet.mu.Unlock()
	recFrozen := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recFrozen, httptest.NewRequest(http.MethodPost, "/api/v1/machines/frozen-box/threads/suggest-done", bytes.NewReader([]byte(`{}`))))
	if recFrozen.Code != http.StatusConflict {
		t.Fatalf("frozen machine status=%d, want 409", recFrozen.Code)
	}

	// 3. Candidate cap at maxSuggestDoneCandidates (60) + concurrency cap (429).
	now := time.Now().UTC()
	srv.runner.mu.Lock()
	for i := 0; i < 75; i++ {
		id := fmt.Sprintf("thr-many-%03d", i)
		srv.runner.managed[threadKey(local, id)] = &ThreadDetail{
			ThreadSummary: ThreadSummary{
				ID:        id,
				Machine:   local,
				Title:     fmt.Sprintf("Thread %d", i),
				Agent:     AgentClaude,
				Bucket:    BucketReady,
				Status:    "idle",
				UpdatedAt: now.Add(-time.Duration(i+1) * time.Hour).Format(time.RFC3339),
			},
		}
	}
	srv.runner.mu.Unlock()

	var (
		capMu             sync.Mutex
		scannedCandidates int
		capCalls          int
	)
	srv.suggestDoneExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		start := strings.Index(spec.Prompt, "<threads_json>\n")
		end := strings.Index(spec.Prompt, "\n</threads_json>")
		if start >= 0 && end > start {
			var rows []suggestDoneRow
			if err := json.Unmarshal([]byte(spec.Prompt[start+len("<threads_json>\n"):end]), &rows); err == nil {
				capMu.Lock()
				scannedCandidates += len(rows)
				capCalls++
				capMu.Unlock()
			}
		}
		return asideExecResult{}, nil
	}
	recCap := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCap, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`))))
	if recCap.Code != http.StatusOK {
		t.Fatalf("cap test status=%d body=%s", recCap.Code, recCap.Body.String())
	}
	if scannedCandidates != maxSuggestDoneCandidates || capCalls != maxSuggestDoneCandidates/suggestDoneChunkSize {
		t.Fatalf("scanned %d threads in %d calls, want %d in %d", scannedCandidates, capCalls, maxSuggestDoneCandidates, maxSuggestDoneCandidates/suggestDoneChunkSize)
	}

	// 4. Concurrency cap returns 429.
	started := make(chan struct{}, maxConcurrentSuggestDoneRequests)
	release := make(chan struct{})
	srv.suggestDoneExecFn = func(ctx context.Context, _ asideRunSpec) (asideExecResult, error) {
		select {
		case started <- struct{}{}:
		default: // the request's other chunks
		}
		select {
		case <-release:
			return asideExecResult{}, nil
		case <-ctx.Done():
			return asideExecResult{}, ctx.Err()
		}
	}
	done := make(chan struct{}, maxConcurrentSuggestDoneRequests)
	for i := 0; i < maxConcurrentSuggestDoneRequests; i++ {
		go func() {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`)))
			srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
			done <- struct{}{}
		}()
		<-started
	}
	overflowRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(overflowRec, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`))))
	close(release)
	for i := 0; i < maxConcurrentSuggestDoneRequests; i++ {
		<-done
	}
	if overflowRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when suggest-done cap reached, got %d", overflowRec.Code)
	}
}

func TestSuggestDoneFallsBackWhenTheFirstAgentFails(t *testing.T) {
	srv := NewServer(Config{Mode: "dev", HomeDir: t.TempDir(), ThreadsDir: t.TempDir(), NoGuestdRelay: true})
	local := srv.fleet.LocalSlug()
	now := time.Now().UTC()
	srv.models.mu.Lock()
	srv.models.hasCached, srv.models.cachedAt, srv.models.cachedTTL = true, now, time.Hour
	srv.models.cached = []AgentOption{
		{Kind: AgentClaude, Installed: true, Models: []AgentModelOption{{ID: "claude-haiku-4-5"}}},
		{Kind: AgentCodex, Installed: true, Models: []AgentModelOption{{ID: "gpt-5.4-mini"}}},
	}
	srv.models.mu.Unlock()
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, "thr-codex-1")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-codex-1", Machine: local, Title: "Fix build", Agent: AgentCodex, Bucket: BucketReady, Status: "idle", UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339)},
		Turns:         []Turn{{ID: "t1", Prompt: "fix the build", AssistantMD: "Fixed and merged."}},
	}
	srv.runner.mu.Unlock()

	var tried []AgentKind
	srv.suggestDoneExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		tried = append(tried, spec.Agent)
		if spec.Agent == AgentCodex {
			return asideExecResult{}, fmt.Errorf("codex failed: login expired")
		}
		return asideExecResult{AnswerMD: "1 Fixed and merged"}, nil
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp SuggestDoneResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(tried) != 2 || tried[0] != AgentCodex || tried[1] != AgentClaude || resp.Agent != AgentClaude || len(resp.Suggestions) != 1 {
		t.Fatalf("tried=%v resp=%+v", tried, resp)
	}
}

func TestSuggestDoneRulesReachAgentsWithoutASystemPrompt(t *testing.T) {
	srv := NewServer(Config{Mode: "dev", HomeDir: t.TempDir(), ThreadsDir: t.TempDir(), NoGuestdRelay: true})
	local := srv.fleet.LocalSlug()
	now := time.Now().UTC()
	srv.models.mu.Lock()
	srv.models.hasCached, srv.models.cachedAt, srv.models.cachedTTL = true, now, time.Hour
	srv.models.cached = []AgentOption{
		{Kind: AgentCodex, Installed: true, Models: []AgentModelOption{{ID: "gpt-5.4-mini"}}},
		{Kind: AgentClaude, Installed: true, Models: []AgentModelOption{{ID: "claude-haiku-4-5"}}},
	}
	srv.models.mu.Unlock()
	srv.runner.mu.Lock()
	srv.runner.managed[threadKey(local, "thr-codex-1")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{ID: "thr-codex-1", Machine: local, Title: "Fix build", Agent: AgentCodex, Bucket: BucketReady, Status: "idle", UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339)},
		Turns:         []Turn{{ID: "t1", Prompt: "fix the build", AssistantMD: "Fixed and merged."}},
	}
	srv.runner.mu.Unlock()

	prompts := map[AgentKind]string{}
	var mu sync.Mutex
	srv.suggestDoneExecFn = func(_ context.Context, spec asideRunSpec) (asideExecResult, error) {
		mu.Lock()
		prompts[spec.Agent] = spec.Prompt
		mu.Unlock()
		if spec.Agent == AgentCodex {
			return asideExecResult{}, fmt.Errorf("codex failed")
		}
		return asideExecResult{AnswerMD: "1 Fixed and merged"}, nil
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+local+"/threads/suggest-done", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(prompts[AgentCodex], suggestDoneSystemPrompt) {
		t.Fatalf("codex takes no system prompt flag, so its prompt must carry the rules")
	}
	if strings.Contains(prompts[AgentClaude], suggestDoneSystemPrompt) {
		t.Fatalf("claude gets the rules through --system-prompt, not twice")
	}
}
