package desktopd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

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
	reopened.EnqueueReconcile("billing-api", map[string]bool{})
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

// A light view has no long step text, and may lack turns: search would lose the
// words it had if it took the place of the thread.
func TestArchiveKnowsALightView(t *testing.T) {
	const p = "/api/v1/machines/kanali/threads/thr-1"
	for _, c := range []struct {
		path, query string
		want        passiveCaptureKind
	}{
		{p, "", passiveCaptureGetThread},
		{p, "view=light", passiveCaptureLightThread},
		{p, "view=light&have=3.abc", passiveCaptureLightThread},
		{p, "view=light&ahead=1", passiveCaptureNone},
		{p + "/turns", "from=0&to=3", passiveCaptureNone},
		{"/api/v1/threads", "machine=kanali", passiveCaptureListThreads},
	} {
		if got, _ := classifyWorkspaceArchiveRoute("GET", c.path, c.query); got != c.want {
			t.Errorf("GET %s?%s is captured as %d, want %d", c.path, c.query, got, c.want)
		}
	}
}

// A small thread's light answer is the thread, and is archived as it is. For one
// that left text out, the whole thread is asked for once, and archived.
func TestArchiveBehindALightAnswer(t *testing.T) {
	a, err := openThreadArchive(filepath.Join(t.TempDir(), "a.db"), archiveConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	answer := func(body string) *archiveTapResponseWriter {
		tap := &archiveTapResponseWriter{ResponseWriter: httptest.NewRecorder()}
		_, _ = tap.Write([]byte(body))
		return tap
	}
	var asked atomic.Int32
	whole := func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		tap := &archiveTapResponseWriter{ResponseWriter: w}
		_, _ = tap.Write([]byte(`{"thread":{"id":"big","updated_at":"2026-12-29T10:00:00Z","turns":[{"id":"t","steps":[{"id":"s","output":"needle"}]}]}}`))
		a.ingestCapturedResponse("m", passiveCaptureGetThread, "big", tap)
	}
	a.ingestLight("m", "small", answer(`{"thread":{"id":"small","updated_at":"2026-12-29T10:00:00Z","turns":[{"id":"t","assistant_md":"hello"}],"light":{"from":0,"total":1,"stubs":0}}}`), whole)
	const big = `{"thread":{"id":"big","updated_at":"2026-12-29T10:00:00Z","turns":[{"id":"t","steps":[{"id":"s","omitted":{"bytes":6,"fields":["output"]}}]}],"light":{"from":0,"total":1,"stubs":0}}}`
	a.ingestLight("m", "big", answer(big), whole)
	outputOf := func(id string) (string, bool) {
		_ = a.Flush(t.Context())
		td, ok, _ := a.GetThread("m", id)
		if !ok || len(td.Turns) != 1 {
			return "", false
		}
		if len(td.Turns[0].Steps) == 1 {
			return td.Turns[0].Steps[0].Output, true
		}
		return td.Turns[0].AssistantMD, true
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got, ok := outputOf("big"); ok && got == "needle" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the whole thread was not archived")
		}
	}
	if got, _ := outputOf("small"); got != "hello" {
		t.Errorf("small thread archived as %q", got)
	}
	a.ingestLight("m", "big", answer(big), whole)
	time.Sleep(50 * time.Millisecond)
	if n := asked.Load(); n != 1 {
		t.Errorf("the whole thread was asked for %d times, want 1", n)
	}
}

func openTestArchive(t *testing.T, path string) *threadArchive {
	t.Helper()
	arch, err := openThreadArchive(path, archiveConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(arch.Close)
	return arch
}

func archiveHits(t *testing.T, arch *threadArchive, q string, opts workspace.ThreadSearchOptions) []string {
	t.Helper()
	out, err := arch.Search(t.Context(), q, opts, map[string]string{"box": "stopped"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range out.Results {
		ids = append(ids, r.Thread.ID)
	}
	slices.Sort(ids)
	return ids
}

// manyTrigrams is text with more trigrams than the archive keeps for a thread.
func manyTrigrams() string {
	const abc = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b strings.Builder
	for _, x := range abc {
		for _, y := range abc {
			for _, z := range abc {
				b.WriteString(string([]rune{x, y, z}))
			}
		}
	}
	return b.String()[:archiveMaxStepOutputBytes]
}

func TestReconcileKeepsDoneThreads(t *testing.T) {
	arch := openTestArchive(t, filepath.Join(t.TempDir(), "a.db"))
	for _, th := range []struct {
		id      string
		settled bool
	}{{"done", true}, {"open", false}, {"done-later", false}, {"live", true}} {
		if err := arch.Put("box", makeTestArchivedDetail("box", th.id, th.id, "walrus", "", "", th.settled, "2026-12-01T10:00:00Z")); err != nil {
			t.Fatal(err)
		}
	}
	arch.EnqueueReconcile("box", map[string]bool{"done": true, "open": false, "done-later": true, "live": true})
	arch.EnqueueReconcile("box", map[string]bool{"live": true})
	if err := arch.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	fast := workspace.ThreadSearchOptions{NoSnippets: true}
	if got := archiveHits(t, arch, "walrus", fast); !slices.Equal(got, []string{"done", "done-later", "live"}) {
		t.Fatalf("after the reconcile: %v", got)
	}
	// While the machine runs, only the threads it dropped come from here.
	pruned, err := arch.SearchPruned(t.Context(), "walrus", fast, []string{"box"})
	if err != nil || len(pruned.Results) != 2 || !pruned.Results[0].Cached || !pruned.Results[0].Thread.Settled {
		t.Fatalf("pruned: %v %+v", err, pruned.Results)
	}
	if td, ok, _ := arch.GetThread("box", "done-later"); !ok || !td.Settled {
		t.Fatalf("done-later: found=%v settled=%v", ok, td.Settled)
	}
	arch.EnqueueDelete("box", "done")
	if err := arch.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := archiveHits(t, arch, "walrus", fast); !slices.Equal(got, []string{"done-later", "live"}) {
		t.Fatalf("after the delete: %v", got)
	}
}

func TestDeletesReachDoneThreads(t *testing.T) {
	arch := openTestArchive(t, filepath.Join(t.TempDir(), "a.db"))
	for _, id := range []string{"parent", "child", "grandchild", "other", "kept"} {
		td := makeTestArchivedDetail("box", id, id, "walrus", "", "", true, "2026-12-01T10:00:00Z")
		td.ParentThreadID = map[string]string{"child": "parent", "grandchild": "child"}[id]
		if err := arch.Put("box", td); err != nil {
			t.Fatal(err)
		}
	}
	arch.EnqueueDelete("box", "parent")
	const body = `{"action":"delete","thread_ids":["other","kept"]}`
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	kind, tid := classifyArchiveRequest(req, "/api/v1/machines/box/threads/batch", "")
	if left, _ := io.ReadAll(req.Body); kind != passiveCaptureBatchDelete || string(left) != body {
		t.Fatalf("kind %v, the guest gets %q", kind, left)
	}
	tap := &archiveTapResponseWriter{ResponseWriter: httptest.NewRecorder()}
	_, _ = tap.Write([]byte(`{"succeeded":["other"],"failed":[{"id":"kept","error":"busy"}]}`))
	arch.ingestCapturedResponse("box", kind, tid, tap)
	if err := arch.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := archiveHits(t, arch, "walrus", workspace.ThreadSearchOptions{}); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("left: %v", got)
	}
	settle := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"settle","thread_ids":["kept"]}`))
	if kind, _ := classifyArchiveRequest(settle, "/api/v1/machines/box/threads/batch", ""); kind != passiveCaptureNone {
		t.Fatal("a batch that settles was taken for a delete")
	}
	if kind, _ := classifyWorkspaceArchiveRoute(http.MethodGet, "/api/v1/machines/box/threads/digests", ""); kind != passiveCaptureNone {
		t.Fatal("the digests were taken for a thread")
	}
}

func TestThreadsOverTheTrigramCapAreStillFound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	arch := openTestArchive(t, path)
	big := makeTestArchivedDetail("box", "big", "big", "Zürich walrus", "", manyTrigrams(), false, "2026-12-01T10:00:00Z")
	big.Turns[0].Steps = append(big.Turns[0].Steps, workspace.ToolStep{ID: "s2", Output: "ÿþ-needle"})
	if tris, proseCapped, capped := extractThreadTrigrams(big); !capped || proseCapped || len(tris) != archiveMaxTrigramsPerThread {
		t.Fatalf("%d trigrams, capped %v, prose %v", len(tris), capped, proseCapped)
	}
	wordy := makeTestArchivedDetail("box", "wordy", "wordy", manyTrigrams()[:16<<10], manyTrigrams()[16<<10:]+" ÿþ-prose", "", false, "2026-12-01T10:00:00Z")
	wordy.Turns[0].Prompt += strings.Repeat("ÀÈÌ ÒÙÁ ÉÍÓ ", 20)
	for _, td := range []workspace.ThreadDetail{big, wordy, makeTestArchivedDetail("box", "small", "small", "nothing", "", "", false, "2026-12-01T10:00:00Z")} {
		if err := arch.Put("box", td); err != nil {
			t.Fatal(err)
		}
	}
	fast := workspace.ThreadSearchOptions{NoSnippets: true}
	check := func() {
		t.Helper()
		if got := archiveHits(t, arch, "ÿþ-needle", workspace.ThreadSearchOptions{}); !slices.Equal(got, []string{"big"}) {
			t.Fatalf("tool output past the cap: %v", got)
		}
		if got := archiveHits(t, arch, "zürich", fast); !slices.Equal(got, []string{"big"}) {
			t.Fatalf("prose of a capped thread: %v", got)
		}
		if got := archiveHits(t, arch, "ÿþ-prose", fast); !slices.Equal(got, []string{"wordy"}) {
			t.Fatalf("prose past the cap: %v", got)
		}
		if got := archiveHits(t, arch, "ÿþ-needle", fast); len(got) != 0 {
			t.Fatalf("tool output in a search of prose: %v", got)
		}
	}
	check()

	// An archive from before the prose bucket gets one, and its caps, on open.
	arch.Close()
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(bucketArchiveProse); err != nil {
			return err
		}
		b := tx.Bucket(bucketArchiveMeta)
		old := map[string][]byte{}
		_ = b.ForEach(func(k, v []byte) error {
			var m archiveMeta
			_ = json.Unmarshal(v, &m)
			m.TrigramsCapped, m.ProseTrigramsCapped = false, false
			old[string(k)], _ = json.Marshal(m)
			return nil
		})
		for k, v := range old {
			if err := b.Put([]byte(k), v); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	arch = openTestArchive(t, path)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		n := 0
		_ = arch.db.View(func(tx *bolt.Tx) error { n = tx.Bucket(bucketArchiveProse).Stats().KeyN; return nil })
		if n == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 3 threads have a prose record", n)
		}
	}
	check()
}

func TestSearchWithoutSnippetsReadsTheProseBucket(t *testing.T) {
	arch := openTestArchive(t, filepath.Join(t.TempDir(), "a.db"))
	sub := makeTestArchivedDetail("box", "sub", "worker", "delegated", "", "", true, "2026-12-01T10:00:00Z")
	sub.ParentThreadID = "a"
	a := makeTestArchivedDetail("box", "a", "Fix login", "why does OAuth loop", "a redirect", "zebra_output", false, "2026-12-02T10:00:00Z")
	for _, td := range []workspace.ThreadDetail{a, sub} {
		if err := arch.Put("box", td); err != nil {
			t.Fatal(err)
		}
	}
	// Without the compressed threads the answers have to come from the bucket.
	if err := arch.db.Update(func(tx *bolt.Tx) error {
		for _, id := range []string{"a", "sub"} {
			if err := tx.Bucket(bucketArchiveBlobs).Delete([]byte(archiveKey("box", id))); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, err := arch.Search(t.Context(), "oauth", workspace.ThreadSearchOptions{NoSnippets: true}, map[string]string{"box": "frozen"})
	if err != nil || len(out.Results) != 1 {
		t.Fatalf("%v %+v", err, out.Results)
	}
	if m := out.Results[0].Matches[0]; m.TurnID != "turn-1" || m.Source != "prompt" || m.Snippet != "" {
		t.Fatalf("match: %+v", m)
	}
	if got := archiveHits(t, arch, "zebra_output", workspace.ThreadSearchOptions{NoSnippets: true}); len(got) != 0 {
		t.Fatalf("tool output matched: %v", got)
	}
	digests, err := arch.ListDigests("box")
	if err != nil || len(digests) != 1 || digests[0].ID != "a" || digests[0].OpeningPrompt != "why does OAuth loop" {
		t.Fatalf("digests: %v %+v", err, digests)
	}
	if digests, _ := arch.ListDigests("elsewhere"); len(digests) != 0 {
		t.Fatalf("another machine's digests: %+v", digests)
	}
}

func TestCloudDigestsAndFind(t *testing.T) {
	var liveState atomic.Value
	liveState.Store("running")
	var finds, wokeStopped atomic.Int32
	var findStatus atomic.Int32
	findStatus.Store(http.StatusOK)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "p-live", "name": "live-box", "slug": "live-box", "state": liveState.Load(), "class": "small"},
				{"id": "p-stop", "name": "stop-box", "slug": "stop-box", "state": "stopped", "class": "small"},
			})
		case r.URL.Path == "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/v1/projects/p-stop/"):
			wokeStopped.Add(1)
			w.WriteHeader(http.StatusConflict)
		case r.URL.Path == "/v1/projects/p-live/workspace/machines/live-box/threads/search":
			if r.URL.Query().Get("snippets") != "0" {
				t.Errorf("the guest was asked for snippets")
			}
			_, _ = w.Write([]byte(`{"results":[],"index_ready":false}`))
		case r.URL.Path == "/v1/projects/p-live/workspace/machines/live-box/threads/digests":
			_, _ = w.Write([]byte(`{"digests":[{"machine":"live-box","id":"l1","title":"Live","updated_at":"2026-12-05T00:00:00Z","edited_files":[]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/p-live/workspace/machines/live-box/threads/find":
			finds.Add(1)
			if st := int(findStatus.Load()); st != http.StatusOK {
				w.WriteHeader(st)
				return
			}
			var req workspace.FindThreadsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Candidates) != 3 {
				t.Errorf("find body: %v, %d candidates", err, len(req.Candidates))
			}
			_, _ = w.Write([]byte(`{"hits":[{"key":"stop-box:s1","machine":"evil","id":"s1"},{"key":"made:up"}],"model":"claude-haiku-5-5"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	_, cb, info, base := startCloudTestServer(t, ts.URL+"/v1")
	for _, td := range []workspace.ThreadDetail{
		makeTestArchivedDetail("stop-box", "s1", "Walrus migration", "move the walrus", "", "", false, "2026-12-04T00:00:00Z"),
		makeTestArchivedDetail("live-box", "l1", "Old copy of Live", "walrus", "", "", false, "2026-12-01T00:00:00Z"),
		makeTestArchivedDetail("live-box", "l0", "Dropped", "walrus", "", "", true, "2026-11-01T00:00:00Z"),
	} {
		if err := cb.archive.Put(td.Machine, td); err != nil {
			t.Fatal(err)
		}
	}
	cb.archive.EnqueueReconcile("live-box", map[string]bool{"l1": false})
	if err := cb.archive.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}

	resp, raw := desktopReq(t, http.MethodGet, base+"/desktop/v1/search/digests", info.Token, "")
	var digests workspace.ThreadDigestsResponse
	if err := json.Unmarshal(raw, &digests); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("digests: %d %s", resp.StatusCode, raw)
	}
	var titles []string
	for _, d := range digests.Digests {
		titles = append(titles, d.Title)
	}
	if !slices.Equal(titles, []string{"Live", "Walrus migration", "Dropped"}) {
		t.Fatalf("digests: %v", titles)
	}

	_, raw = desktopReq(t, http.MethodGet, base+"/desktop/v1/search/threads?snippets=0&q=walrus", info.Token, "")
	var found workspace.ThreadSearchResponse
	if err := json.Unmarshal(raw, &found); err != nil || found.IndexReady == nil || *found.IndexReady {
		t.Fatalf("search: %v %s", err, raw)
	}
	if len(found.Results) != 2 || found.Results[0].Thread.ID != "s1" || found.Results[1].Thread.ID != "l0" {
		t.Fatalf("search results: %s", raw)
	}

	find := func(body string) workspace.FindThreadsResponse {
		t.Helper()
		resp, raw := desktopReq(t, http.MethodPost, base+"/desktop/v1/search/find", info.Token, body)
		var out workspace.FindThreadsResponse
		if err := json.Unmarshal(raw, &out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("find: %d %s", resp.StatusCode, raw)
		}
		return out
	}
	want := []workspace.FindThreadHit{{Key: "stop-box:s1", Machine: "stop-box", ID: "s1"}}
	if out := find(`{"query":"the walrus one"}`); out.Fallback || out.Model != "claude-haiku-5-5" || !slices.Equal(out.Hits, want) {
		t.Fatalf("find: %+v", out)
	}
	const withCandidates = `{"query":"walrus","candidates":[{"key":"stop-box:s1","machine":"stop-box","id":"s1","title":"Walrus migration"},{"key":"x:y","machine":"x","id":"y","title":"no"}]}`
	findStatus.Store(http.StatusNotFound) // an older Workspace
	if out := find(withCandidates); !out.Fallback || out.Model != "" || !slices.Equal(out.Hits, want) {
		t.Fatalf("find on an older machine: %+v", out)
	}
	findStatus.Store(http.StatusOK)
	finds.Store(0)
	liveState.Store("stopped")
	cb.invalidateMetadataCache()
	if _, err := cb.fleetWithForce(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if out := find(withCandidates); !out.Fallback || !slices.Equal(out.Hits, want) {
		t.Fatalf("find with every machine at rest: %+v", out)
	}
	if finds.Load() != 0 || wokeStopped.Load() != 0 {
		t.Fatalf("resting machines were asked: %d finds, %d others", finds.Load(), wokeStopped.Load())
	}
	if resp, _ := desktopReq(t, http.MethodPost, base+"/desktop/v1/search/find", info.Token, `{"query":" "}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty query: %d", resp.StatusCode)
	}
}

func TestDemoAndLocalDigestsAndFind(t *testing.T) {
	_, demoInfo, demoBase := startDemoServer(t)
	local, err := NewServer(Config{Mode: "local", ListenAddr: "127.0.0.1:0", LocalDir: t.TempDir(), ArchivePath: filepath.Join(t.TempDir(), "a.db")})
	if err != nil {
		t.Fatal(err)
	}
	localInfo, err := local.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Shutdown(context.Background()) })
	for name, at := range map[string]struct{ base, token string }{"demo": {demoBase, demoInfo.Token}, "local": {"http://" + localInfo.Addr, localInfo.Token}} {
		var digests workspace.ThreadDigestsResponse
		resp, raw := desktopReq(t, http.MethodGet, at.base+"/desktop/v1/search/digests", at.token, "")
		if err := json.Unmarshal(raw, &digests); err != nil || resp.StatusCode != http.StatusOK || digests.Digests == nil {
			t.Fatalf("%s digests: %d %s", name, resp.StatusCode, raw)
		}
		if name == "demo" && len(digests.Digests) == 0 {
			t.Fatal("the demo has no digests")
		}
		var out workspace.FindThreadsResponse
		resp, raw = desktopReq(t, http.MethodPost, at.base+"/desktop/v1/search/find", at.token, `{"query":"walrus","candidates":[{"key":"k","machine":"m","id":"i","title":"walrus"}]}`)
		if err := json.Unmarshal(raw, &out); err != nil || resp.StatusCode != http.StatusOK || !out.Fallback || len(out.Hits) != 1 || out.Hits[0].Key != "k" {
			t.Fatalf("%s find: %d %s", name, resp.StatusCode, raw)
		}
	}
}
