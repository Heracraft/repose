package desktopd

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

	"github.com/heracraft/repose/internal/workspace"
)

func makeTestArchivedDetail(machine, id, title, prompt, reply, toolOut string, settled bool, updatedAt string) workspace.ThreadDetail {
	return workspace.ThreadDetail{
		ThreadSummary: workspace.ThreadSummary{
			ID:        id,
			Machine:   machine,
			Title:     title,
			Agent:     workspace.AgentClaude,
			Model:     "sonnet",
			Worktree:  "/home/dev/" + machine,
			Branch:    "main",
			Bucket:    workspace.BucketReady,
			Status:    "idle",
			Settled:   settled,
			TurnCount: 1,
			UpdatedAt: updatedAt,
		},
		Turns: []workspace.Turn{
			{
				ID:          "turn-1",
				Index:       0,
				Prompt:      prompt,
				CreatedAt:   updatedAt,
				AssistantMD: reply,
				Steps: []workspace.ToolStep{
					{
						ID:      "step-1",
						Kind:    "bash",
						Label:   "Run tests",
						Command: "go test ./...",
						Output:  toolOut,
						Status:  "ok",
					},
				},
			},
		},
	}
}

func TestThreadArchive_TrigramsParityReopenEvictAndClear(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "thread-archive.db")

	arch, err := openThreadArchive(dbPath, archiveConfig{
		MaxBytes:   4 << 20,
		MaxThreads: 10,
		SettledTTL: 90 * 24 * time.Hour,
	}, nil)
	if err != nil {
		t.Fatalf("openThreadArchive: %v", err)
	}

	// Verify 0600 file permissions.
	st, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("archive db perm = %o, want 0600", perm)
	}

	d1 := makeTestArchivedDetail(
		"billing-api",
		"thr-1",
		"Fix handleSearch(ctx) 🚀 regression",
		"Investigate err_timeout_42 in /v1/projects/billing",
		"Updated 🚀 handleSearch(ctx) to avoid nil deref",
		"PASS TestIdempotencyKey ok",
		false,
		"2026-12-27T10:00:00Z",
	)
	d2 := makeTestArchivedDetail(
		"old-worker",
		"thr-2",
		"Rotate database password",
		"Check pg_hba.conf",
		"Rotated credentials cleanly",
		"ok",
		true,
		"2026-12-26T10:00:00Z",
	)
	if err := arch.Put("billing-api", d1); err != nil {
		t.Fatalf("Put d1: %v", err)
	}
	if err := arch.Put("old-worker", d2); err != nil {
		t.Fatalf("Put d2: %v", err)
	}

	// Substring/symbol query (trigram narrowed) + exact UTF-16 parity with workspace.SearchThreadDetail.
	states := map[string]string{
		"billing-api": "stopped",
		"old-worker":  "frozen",
		"empty-box":   "stopped",
	}
	res, err := arch.Search(context.Background(), "handleSearch(ctx)", workspace.ThreadSearchOptions{Scope: workspace.SearchScopeAll}, states)
	if err != nil {
		t.Fatalf("Search literal: %v", err)
	}
	if len(res.Results) != 1 || res.Results[0].Thread.ID != "thr-1" {
		t.Fatalf("expected 1 hit thr-1, got %+v", res.Results)
	}
	if !res.Results[0].Cached || res.Results[0].MachineState != "stopped" {
		t.Fatalf("expected cached stopped hit, got %+v", res.Results[0])
	}
	if _, ok := res.CoveredMachines["billing-api"]; !ok {
		t.Fatal("expected billing-api in CoveredMachines")
	}
	if _, ok := res.CoveredMachines["old-worker"]; !ok {
		t.Fatal("expected old-worker in CoveredMachines")
	}
	if _, ok := res.CoveredMachines["empty-box"]; ok {
		t.Fatal("empty-box must not be in CoveredMachines")
	}

	// Verify exact UTF-16 offset parity with workspace.SearchThreadDetail on emoji-bearing text.
	matcher, err := workspace.CompileSearchMatcher("handleSearch(ctx)", false, false, false)
	if err != nil {
		t.Fatalf("CompileSearchMatcher: %v", err)
	}
	direct, ok := workspace.SearchThreadDetail(d1, matcher, workspace.SearchScopeAll)
	if !ok {
		t.Fatal("expected direct SearchThreadDetail match")
	}
	if len(res.Results[0].Matches) != len(direct.Matches) ||
		res.Results[0].Matches[0].MatchStart != direct.Matches[0].MatchStart ||
		res.Results[0].Matches[0].MatchEnd != direct.Matches[0].MatchEnd {
		t.Fatalf("UTF-16 offset mismatch: archive=%+v direct=%+v", res.Results[0].Matches, direct.Matches)
	}

	// Scope filtering (tools only).
	toolsRes, err := arch.Search(context.Background(), "TestIdempotencyKey", workspace.ThreadSearchOptions{
		Scope:         workspace.SearchScopeTools,
		CaseSensitive: true,
	}, states)
	if err != nil || len(toolsRes.Results) != 1 || toolsRes.Results[0].Matches[0].Source != "tool" {
		t.Fatalf("tools scope search failed: err=%v res=%+v", err, toolsRes.Results)
	}

	// Short (<3 byte) query scans meta cleanly without trigrams.
	shortRes, err := arch.Search(context.Background(), "ok", workspace.ThreadSearchOptions{
		Scope:     workspace.SearchScopeTools,
		WholeWord: true,
	}, states)
	if err != nil || len(shortRes.Results) != 2 {
		t.Fatalf("short query expected 2 hits, got err=%v n=%d", err, len(shortRes.Results))
	}

	// Regex query + invalid regex error.
	reRes, err := arch.Search(context.Background(), `err_timeout_\d+`, workspace.ThreadSearchOptions{
		Scope: workspace.SearchScopePrompts,
		Regex: true,
	}, states)
	if err != nil || len(reRes.Results) != 1 || reRes.Results[0].Thread.ID != "thr-1" {
		t.Fatalf("regex search failed: err=%v res=%+v", err, reRes.Results)
	}
	if _, err := arch.Search(context.Background(), "[broken", workspace.ThreadSearchOptions{Regex: true}, states); !errors.Is(err, workspace.ErrInvalidSearchQuery) {
		t.Fatalf("expected ErrInvalidSearchQuery for bad regex, got %v", err)
	}

	// Updating a thread removes stale trigrams.
	d1Updated := makeTestArchivedDetail("billing-api", "thr-1", "Clean title", "brand_new_token", "done", "", false, "2026-12-27T11:00:00Z")
	if err := arch.Put("billing-api", d1Updated); err != nil {
		t.Fatalf("Put update: %v", err)
	}
	staleRes, err := arch.Search(context.Background(), "err_timeout_42", workspace.ThreadSearchOptions{Scope: workspace.SearchScopeAll}, states)
	if err != nil || len(staleRes.Results) != 0 {
		t.Fatalf("stale trigram survived update: err=%v res=%+v", err, staleRes.Results)
	}
	freshRes, err := arch.Search(context.Background(), "brand_new_token", workspace.ThreadSearchOptions{Scope: workspace.SearchScopeAll}, states)
	if err != nil || len(freshRes.Results) != 1 {
		t.Fatalf("new token not indexed after update: err=%v res=%+v", err, freshRes.Results)
	}

	// Persistence across close/reopen.
	arch.Close()
	reopened, err := openThreadArchive(dbPath, archiveConfig{}, nil)
	if err != nil {
		t.Fatalf("reopen archive: %v", err)
	}
	defer reopened.Close()

	gotDetail, found, err := reopened.GetThread("billing-api", "thr-1")
	if err != nil || !found || gotDetail.Title != "Clean title" {
		t.Fatalf("GetThread after reopen: found=%v err=%v title=%q", found, err, gotDetail.Title)
	}
	idxMap, err := reopened.MachineUpdatedAtMap("billing-api")
	if err != nil || idxMap["thr-1"] == 0 {
		t.Fatalf("MachineUpdatedAtMap: err=%v map=%v", err, idxMap)
	}

	// Reconcile drops removed threads; PruneMachines drops destroyed machines.
	reopened.EnqueueReconcile("billing-api", map[string]struct{}{})
	reopened.EnqueuePruneMachines(map[string]struct{}{"billing-api": {}})
	if err := reopened.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if _, found, _ := reopened.GetThread("billing-api", "thr-1"); found {
		t.Fatal("reconcile did not remove deleted thread")
	}
	if _, found, _ := reopened.GetThread("old-worker", "thr-2"); found {
		t.Fatal("pruneMachines did not remove destroyed machine")
	}

	// Clear wipes everything synchronously.
	if err := reopened.Put("billing-api", d1); err != nil {
		t.Fatalf("Put before clear: %v", err)
	}
	if err := reopened.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, found, _ := reopened.GetThread("billing-api", "thr-1"); found {
		t.Fatal("Clear did not remove thread")
	}
	afterClear, err := reopened.Search(context.Background(), "handleSearch(ctx)", workspace.ThreadSearchOptions{}, states)
	if err != nil || len(afterClear.Results) != 0 {
		t.Fatalf("Clear left searchable results: %+v", afterClear.Results)
	}
}

func TestCloudArchive_PassiveIngestStopSearchReadOnlyAndLogoutWipe(t *testing.T) {
	var (
		mu              sync.Mutex
		stopBoxState    = "running"
		stopBoxGuestHit atomic.Int32
	)
	stopDetail := makeTestArchivedDetail(
		"stop-box",
		"thr-s1",
		"Nebula migration audit",
		"Audit nebula_secret_handshake on stop-box",
		"Verified nebula_secret_handshake succeeds cleanly.",
		"ok",
		false,
		"2026-12-28T10:00:00Z",
	)
	liveDetail := makeTestArchivedDetail(
		"live-box",
		"thr-l1",
		"Live search check",
		"Test nebula_secret_handshake on live-box",
		"Live reply matched.",
		"",
		false,
		"2026-12-28T11:00:00Z",
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects":
			mu.Lock()
			st := stopBoxState
			mu.Unlock()
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "p-live", "name": "live-box", "slug": "live-box", "state": "running", "class": "small"},
				{"id": "p-stop", "name": "stop-box", "slug": "stop-box", "state": st, "class": "small"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/p-stop/workspace/machines/stop-box/threads/thr-s1":
			mu.Lock()
			st := stopBoxState
			mu.Unlock()
			if st != "running" {
				stopBoxGuestHit.Add(1)
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"machine_not_running","message":"stopped"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"thread": stopDetail})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/projects/p-stop/workspace/"):
			stopBoxGuestHit.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"machine_not_running","message":"stopped"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/p-live/workspace/machines/live-box/threads/search":
			q := r.URL.Query().Get("q")
			res, _ := workspace.SearchThreadDetails(r.Context(), []workspace.ThreadDetail{liveDetail}, q, workspace.ThreadSearchOptions{Scope: workspace.SearchScopeAll})
			_ = json.NewEncoder(w).Encode(res)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"unknown route"}}`))
		}
	}))
	defer ts.Close()

	_, _, info, base := startCloudTestServer(t, ts.URL+"/v1")

	// 1. Fetch fleet while both machines run, then proxy GET /threads/thr-s1 on stop-box (passively archived!).
	resp, raw := desktopReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fleet: %d %s", resp.StatusCode, raw)
	}
	resp, raw = desktopReq(t, http.MethodGet, base+"/desktop/v1/machines/stop-box/workspace/api/v1/machines/stop-box/threads/thr-s1", info.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "nebula_secret_handshake") {
		t.Fatalf("proxy get thread: %d %s", resp.StatusCode, raw)
	}

	// Wait briefly for async writer goroutine to commit thr-s1 to bbolt.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rIdx, bodyIdx := desktopReq(t, http.MethodGet, base+"/desktop/v1/archive/machines/stop-box/index", info.Token, "")
		if rIdx.StatusCode == http.StatusOK && strings.Contains(string(bodyIdx), "thr-s1") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 2. Stop stop-box on the cloud side and invalidate cached fleet.
	mu.Lock()
	stopBoxState = "stopped"
	mu.Unlock()
	// Wait past metadata cache TTL or hit search after cache refresh; force refresh by waiting/calling directly via a fresh cloud server isn't needed if we update fleet — wait: cloudProjectsTTL is 5s, so let's query archive directly AND test search with a fresh stop-box state.
	// Also test GET /desktop/v1/archive/machines/stop-box/threads/thr-s1 right away!
	resp, raw = desktopReq(t, http.MethodGet, base+"/desktop/v1/archive/machines/stop-box/threads/thr-s1", info.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"cached":true`) || !strings.Contains(string(raw), "Nebula migration audit") {
		t.Fatalf("get archived thread: %d %s", resp.StatusCode, raw)
	}

	// Invalidate fleet cache by hitting SearchThreads after setting stopBoxState on a fresh server sharing the same archive file!
	// Even better: call Logout on a separate test below; first verify unified search with a stopped machine directly via a second Server pointing at the same XDG_STATE_HOME!
	_, _, info2, base2 := startCloudTestServer(t, ts.URL+"/v1")
	_ = info2
	_ = base2
	// Note: startCloudTestServer uses its own temp HOME/XDG_STATE_HOME, so let's instead wait for fleet cache or directly search after stop:
	// Wait: let's check desktopReq on base after 200ms? No, let's test the full SearchThreads flow with a stopped machine directly using Server with ArchivePath!
	archiveFile := filepath.Join(t.TempDir(), "shared-archive.db")
	srv1, err := NewServer(Config{
		Mode:        "cloud",
		APIURL:      ts.URL + "/v1",
		ArchivePath: archiveFile,
		ListenAddr:  "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("NewServer srv1: %v", err)
	}
	infoS1, err := srv1.Start()
	if err != nil {
		t.Fatalf("srv1.Start: %v", err)
	}
	// Seed stop-box thread into shared archive via Put, then search with stop-box stopped!
	cb1 := srv1.backend.(*cloudBackend)
	if err := cb1.archive.Put("stop-box", stopDetail); err != nil {
		t.Fatalf("seed archive: %v", err)
	}
	stopBoxGuestHit.Store(0)

	sBase := "http://" + infoS1.Addr
	resp, raw = desktopReq(t, http.MethodGet, sBase+"/desktop/v1/search/threads?q=nebula_secret_handshake", infoS1.Token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search threads: %d %s", resp.StatusCode, raw)
	}
	var searchOut workspace.ThreadSearchResponse
	if err := json.Unmarshal(raw, &searchOut); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if len(searchOut.Results) != 2 {
		t.Fatalf("expected 2 results (live-box + stopped stop-box), got %d: %s", len(searchOut.Results), raw)
	}
	if searchOut.RestingTotal != 1 || searchOut.RestingSearched != 1 || searchOut.RestingUncached != 0 {
		t.Fatalf("unexpected resting counts: total=%d searched=%d uncached=%d", searchOut.RestingTotal, searchOut.RestingSearched, searchOut.RestingUncached)
	}
	if stopBoxGuestHit.Load() != 0 {
		t.Fatalf("stopped machine was contacted %d times during search", stopBoxGuestHit.Load())
	}
	foundStopped := false
	for _, r := range searchOut.Results {
		if r.Thread.Machine == "stop-box" && r.Thread.ID == "thr-s1" && r.Cached && r.MachineState == "stopped" {
			foundStopped = true
		}
	}
	if !foundStopped {
		t.Fatalf("missing cached stopped hit in results: %+v", searchOut.Results)
	}

	// 3. Logout wipes the local bbolt archive completely.
	resp, raw = desktopReq(t, http.MethodPost, sBase+"/desktop/v1/auth/logout", infoS1.Token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout: %d %s", resp.StatusCode, raw)
	}
	resp, raw = desktopReq(t, http.MethodGet, sBase+"/desktop/v1/archive/machines/stop-box/threads/thr-s1", infoS1.Token, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after logout wipe, got %d %s", resp.StatusCode, raw)
	}
	_ = srv1.Shutdown(context.Background())
}

func TestDemoSearchAndArchiveRoutes(t *testing.T) {
	_, info, base := startDemoServer(t)
	resp, raw := desktopReq(t, http.MethodGet, base+"/desktop/v1/search/threads?q=gateway", info.Token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("demo search: %d %s", resp.StatusCode, raw)
	}
	var out workspace.ThreadSearchResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode demo search: %v", err)
	}
	if out.Query != "gateway" {
		t.Fatalf("query = %q, want gateway", out.Query)
	}
	// Invalid regex returns 400.
	resp, _ = desktopReq(t, http.MethodGet, base+"/desktop/v1/search/threads?regex=1&q=%5Bbroken", info.Token, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid regex, got %d", resp.StatusCode)
	}
}
