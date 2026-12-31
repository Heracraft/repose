package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type proseRig struct {
	t     *testing.T
	srv   *Server
	ts    *httptest.Server
	m     string
	dir   string
	store *ThreadStore
}

func newProseRig(t *testing.T, cfg Config, threads ...ThreadDetail) *proseRig {
	t.Helper()
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "threads")
	store := NewThreadStore(dir)
	var sums []ThreadSummary
	for _, td := range threads {
		if err := store.SaveThread(persistedThreadRecord{Detail: td}); err != nil {
			t.Fatal(err)
		}
		sums = append(sums, td.ThreadSummary)
	}
	if err := store.SaveIndex(sums); err != nil {
		t.Fatal(err)
	}
	cfg.RepoRoot, cfg.HomeDir, cfg.ThreadsDir = tmp, tmp, dir
	cfg.AttachmentDir, cfg.PrefsPath = filepath.Join(tmp, "att"), filepath.Join(tmp, "prefs.json")
	srv := NewServer(cfg)
	t.Cleanup(srv.Close)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.runner.proseWG.Wait()
	return &proseRig{t: t, srv: srv, ts: ts, m: srv.fleet.LocalSlug(), dir: dir, store: store}
}

func (g *proseRig) get(path string, out any) {
	g.t.Helper()
	resp, err := http.Get(g.ts.URL + "/api/v1/machines/" + g.m + path)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		g.t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		g.t.Fatal(err)
	}
}

func (g *proseRig) search(q, extra string) ThreadSearchResponse {
	g.t.Helper()
	var out ThreadSearchResponse
	g.get("/threads/search?snippets=0&q="+url.QueryEscape(q)+extra, &out)
	return out
}

func proseThread(id, title string, turns ...Turn) ThreadDetail {
	return ThreadDetail{ThreadSummary: ThreadSummary{ID: id, Machine: "x", Title: title, UpdatedAt: "2026-12-20T10:00:00Z"}, Turns: turns}
}

func TestSearchWithoutSnippetsReadsProseAndNamesTheTurn(t *testing.T) {
	g := newProseRig(t, Config{},
		proseThread("thr-a", "Gateway work",
			Turn{ID: "t0", Prompt: "look at the proxy", AssistantMD: "done", Steps: []ToolStep{{ID: "s", Kind: "bash", Output: "zebra_only_in_output"}}},
			Turn{ID: "t1", Index: 1, Prompt: "now the Nebula handshake", AssistantMD: "The nebula handshake holds"}),
		proseThread("thr-b", "Nebula title only", Turn{ID: "u0", Prompt: "hello"}))

	out := g.search("nebula", "")
	if len(out.Results) != 2 || out.IndexReady == nil || !*out.IndexReady {
		t.Fatalf("results: %+v", out)
	}
	if r := out.Results[0]; r.Thread.ID != "thr-b" || !r.TitleMatch || r.Matches[0].Source != "title" || r.Matches[0].TurnIdx != -1 {
		t.Fatalf("title match: %+v", r)
	}
	r := out.Results[1]
	if len(r.Matches) != 1 || r.Matches[0].TurnID != "t1" || r.Matches[0].TurnIdx != 1 || r.Matches[0].Source != "prompt" || r.Matches[0].Snippet != "" {
		t.Fatalf("body match: %+v", r)
	}
	if out := g.search("zebra_only_in_output", ""); len(out.Results) != 0 {
		t.Fatalf("tool output matched: %+v", out.Results)
	}
	if out := g.search("zebra_only_in_output", "&scope=tools"); len(out.Results) != 1 || out.Results[0].Matches[0].Snippet != "" || out.Results[0].Matches[0].StepID != "s" {
		t.Fatalf("tools scope: %+v", out.Results)
	}
	if out := g.search("nebula", "&scope=replies"); len(out.Results) != 1 || out.Results[0].Matches[0].Source != "reply" {
		t.Fatalf("replies scope: %+v", out.Results)
	}
	if out := g.search("Nebula", "&case=1&scope=replies"); len(out.Results) != 0 {
		t.Fatalf("case: %+v", out.Results)
	}
	if out := g.search("^|HOLDS", "&regex=1&scope=replies"); len(out.Results) != 1 {
		t.Fatalf("regex: %+v", out.Results)
	}
	// Without snippets=0 the search is the one it was.
	var full ThreadSearchResponse
	g.get("/threads/search?q=zebra_only_in_output", &full)
	if len(full.Results) != 1 || full.Results[0].Matches[0].Snippet == "" || full.IndexReady != nil {
		t.Fatalf("default search: %+v", full)
	}
}

func TestTheProseIndexAnswersWithoutTheFilesAndFollowsChanges(t *testing.T) {
	g := newProseRig(t, Config{},
		proseThread("thr-a", "one", Turn{ID: "t0", Prompt: "about walrus"}),
		proseThread("thr-b", "two", Turn{ID: "u0", Prompt: "about walrus too"}))
	r := g.srv.runner
	if td, err := r.GetThread(t.Context(), g.m, "thr-a"); err != nil || td.ID != "thr-a" {
		t.Fatal(err)
	}
	// The other file is gone, and its text is still in memory.
	if err := os.Remove(filepath.Join(g.dir, "thr-b.json")); err != nil {
		t.Fatal(err)
	}
	if out := g.search("walrus", ""); len(out.Results) != 2 {
		t.Fatalf("from memory: %+v", out.Results)
	}

	k := threadKey(g.m, "thr-a")
	r.mu.Lock()
	r.managed[k].Turns[0].AssistantMD = "a pelican answered"
	r.markPersistDirtyLocked(g.m, "thr-a")
	r.mu.Unlock()
	if out := g.search("pelican", ""); len(out.Results) != 1 {
		t.Fatalf("after a change: %+v", out.Results)
	}
	r.mu.Lock()
	r.managed[k].Turns[0].AssistantMD += ", then a heron" // as a streamed answer grows
	r.mu.Unlock()
	if out := g.search("heron", ""); len(out.Results) != 1 {
		t.Fatalf("while it streams: %+v", out.Results)
	}

	title := "renamed to osprey"
	if _, err := r.UpdateThread(t.Context(), g.m, "thr-a", UpdateThreadRequest{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if out := g.search("osprey", ""); len(out.Results) != 1 || !out.Results[0].TitleMatch {
		t.Fatalf("after a rename: %+v", out.Results)
	}
	if err := r.DeleteThread(t.Context(), g.m, "thr-a"); err != nil {
		t.Fatal(err)
	}
	r.FlushPersistence()
	if out := g.search("walrus", ""); len(out.Results) != 1 || out.Results[0].Thread.ID != "thr-b" {
		t.Fatalf("after a delete: %+v", out.Results)
	}
	if r.proseGet(k) != nil {
		t.Fatal("the deleted thread is still in the index")
	}
}

func TestASecretAddedLaterLeavesTheProseIndex(t *testing.T) {
	secrets := t.TempDir()
	const secret = "hunter2-swordfish-9912"
	long := strings.Repeat("word ", 28) + secret // the opening prompt is cut inside the secret
	g := newProseRig(t, Config{SecretsDir: secrets}, proseThread("thr-a", "keys", Turn{ID: "t0", Prompt: long}))
	if out := g.search(secret, ""); len(out.Results) != 1 {
		t.Fatalf("before: %+v", out.Results)
	}
	if err := os.WriteFile(filepath.Join(secrets, "TOKEN"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(secretRefreshMinInterval + 50*time.Millisecond)
	if out := g.search("hunter2", ""); len(out.Results) != 0 {
		t.Fatalf("the secret still matches: %+v", out.Results)
	}
	var d ThreadDigestsResponse
	g.get("/threads/digests", &d)
	if len(d.Digests) != 1 || strings.Contains(d.Digests[0].OpeningPrompt, "hunter") {
		t.Fatalf("digest: %+v", d.Digests)
	}
}

func TestAFullProseIndexStillFindsEveryThread(t *testing.T) {
	var threads []ThreadDetail
	for i := range 6 {
		td := proseThread(fmt.Sprintf("thr-%d", i), fmt.Sprintf("title %d", i), Turn{ID: "t0", Prompt: strings.Repeat("filler ", 2000) + "marmot"})
		td.Settled = i < 3
		td.UpdatedAt = fmt.Sprintf("2026-12-2%dT10:00:00Z", i)
		threads = append(threads, td)
	}
	g := newProseRig(t, Config{}, threads...)
	r := g.srv.runner
	r.mu.Lock()
	r.maxProseBytes = 60 << 10
	r.mu.Unlock()
	// A change to one thread makes room: the oldest settled threads go first.
	if _, err := r.GetThread(t.Context(), g.m, "thr-5"); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.markPersistDirtyLocked(g.m, "thr-5")
	r.mu.Unlock()
	r.FlushPersistence()
	if !r.proseGet(threadKey(g.m, "thr-0")).digestOnly || r.proseGet(threadKey(g.m, "thr-5")).digestOnly {
		t.Fatal("the wrong thread lost its text")
	}
	if r.proseBytes > 60<<10 {
		t.Fatalf("index holds %d bytes", r.proseBytes)
	}
	if out := g.search("marmot", ""); len(out.Results) != 6 {
		t.Fatalf("found %d of 6", len(out.Results))
	}

	// A thread longer than its share of the index is searched to its end.
	big := proseThread("thr-big", "big", Turn{ID: "t0", Prompt: strings.Repeat("x", maxProsePerThread)}, Turn{ID: "t1", Index: 1, Prompt: "wolverine"})
	p := BuildThreadProse(big, nil, maxProsePerThread)
	if !p.Truncated || p.Digest.LastPrompt != "wolverine" {
		t.Fatalf("truncated=%v last=%q", p.Truncated, p.Digest.LastPrompt)
	}
	g2 := newProseRig(t, Config{}, big)
	if out := g2.search("wolverine", ""); len(out.Results) != 1 || out.Results[0].Matches[0].TurnID != "t1" {
		t.Fatalf("past the cap: %+v", out.Results)
	}
}

func TestThreadDigests(t *testing.T) {
	sub := proseThread("thr-sub", "worker", Turn{ID: "t0", Prompt: "delegated"})
	sub.ParentThreadID, sub.IsSubagent = "thr-a", true
	a := proseThread("thr-a", "Fix login",
		Turn{ID: "t0", Prompt: "fix\n\nthe login " + strings.Repeat("é", 300), EditedFiles: []string{"a.go", "b.go"}},
		Turn{ID: "t1", Index: 1, Prompt: "and the logout", EditedFiles: []string{"c.go", "d.go", "e.go", "f.go"}},
		Turn{ID: "t2", Index: 2, Prompt: "worker finished", PeerOrigin: &PeerOrigin{FromID: "ws-1"}})
	a.Settled = true
	g := newProseRig(t, Config{}, a, sub)
	var out ThreadDigestsResponse
	g.get("/threads/digests", &out)
	if len(out.Digests) != 1 {
		t.Fatalf("digests: %+v", out.Digests)
	}
	d := out.Digests[0]
	if d.ID != "thr-a" || d.Machine != g.m || !d.Settled || d.UpdatedAt == "" {
		t.Fatalf("digest: %+v", d)
	}
	if n := len([]rune(d.OpeningPrompt)); n > 160 || !strings.HasPrefix(d.OpeningPrompt, "fix the login é") {
		t.Fatalf("opening prompt (%d runes): %q", n, d.OpeningPrompt)
	}
	if d.LastPrompt != "and the logout" {
		t.Fatalf("last prompt: %q", d.LastPrompt)
	}
	if !slices.Equal(d.EditedFiles, []string{"c.go", "d.go", "e.go", "f.go", "a.go"}) {
		t.Fatalf("files: %v", d.EditedFiles)
	}
}

func TestSubagentsAndUserThreadsHaveTheirOwnCaps(t *testing.T) {
	g := newProseRig(t, Config{})
	r := g.srv.runner
	r.mu.Lock()
	defer r.mu.Unlock()
	r.maxUserThreads, r.maxSubagentThreads = 4, 3
	add := func(id string, sub, settled, pinned bool, day int) {
		sum := ThreadSummary{ID: id, Machine: g.m, Settled: settled, Pinned: pinned, UpdatedAt: fmt.Sprintf("2026-12-%02dT10:00:00Z", day)}
		if sub {
			sum.ParentThreadID = "u1"
		}
		r.persistedIndex[threadKey(g.m, id)] = sum
	}
	add("u1", false, false, true, 1)
	add("u2", false, false, false, 2)
	add("u3", false, true, false, 9)
	add("u4", false, false, false, 4)
	for i := range 8 {
		add(fmt.Sprintf("s%d", i), true, i >= 6, false, 10+i)
	}
	if got := r.prunePersistedLocked(threadKey(g.m, "s0")); !slices.Equal(got, []string{"s6", "s7", "s1", "s2", "s3"}) {
		t.Fatalf("subagents over their cap: pruned %v", got)
	}
	add("u5", false, false, false, 5)
	add("u6", false, false, false, 6)
	if got := r.prunePersistedLocked(threadKey(g.m, "u6")); !slices.Equal(got, []string{"u3", "u2"}) {
		t.Fatalf("user threads over their cap: pruned %v", got)
	}
	if len(r.persistedIndex) != 7 {
		t.Fatalf("%d threads left, want 4 + 3", len(r.persistedIndex))
	}
	if maxPersistedUserThreads != 1000 || maxPersistedSubagentThreads != 200 {
		t.Fatal("the caps changed")
	}
}

func BenchmarkSearchProse(b *testing.B) {
	var segs []ProseSegment
	for i := range 40 {
		segs = append(segs, ProseSegment{TurnID: "t", TurnIdx: i, Source: "reply", Text: strings.Repeat("The gateway keeps a warm connection. ", 18)})
	}
	r := &ThreadRunner{prose: map[string]*proseEntry{}, proseSeq: map[string]uint64{}, persistedIndex: map[string]ThreadSummary{}, managed: map[string]*ThreadDetail{}, deleted: map[string]bool{}, store: &ThreadStore{}}
	for i := range 1000 {
		sum := ThreadSummary{ID: fmt.Sprint(i), Machine: "m"}
		k := threadKey("m", sum.ID)
		r.persistedIndex[k] = sum
		r.storeProse(k, newProseEntry(ThreadProse{Summary: sum, Segments: segs}, 0, 0, 0), true)
	}
	for b.Loop() {
		if out, err := r.SearchThreads(context.Background(), "m", "not in any thread", ThreadSearchOptions{NoSnippets: true}); err != nil || len(out.Results) != 0 {
			b.Fatal(err, len(out.Results))
		}
	}
}

func TestTheFileCheckNeverHidesAMatch(t *testing.T) {
	g := newProseRig(t, Config{}, proseThread("thr-a", "x", Turn{ID: "t0", Prompt: "hi", Steps: []ToolStep{{
		ID: "s", Kind: "bash", Output: "Alpha BETA\tif a < b && c > d {\"key\": 'C:\\dir'} Žluťoučký\u2028end",
	}}}))
	for _, q := range []string{"alpha beta", "a < b", "&&", `"key"`, `c:\dir`, "žluť", "ký\u2028end", "beta\tif", "'c"} {
		var out ThreadSearchResponse
		g.get("/threads/search?q="+url.QueryEscape(q), &out)
		if len(out.Results) != 1 {
			t.Errorf("%q is in the thread and was not found", q)
		}
	}
}
