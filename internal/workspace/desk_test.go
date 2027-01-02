package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// deskRig is a daemon on a git repository with one thread, a clock the test
// moves, and everything the daemon logs.
type deskRig struct {
	t       *testing.T
	s       *Server
	m       string
	repo    string
	threads string
	now     time.Time
	logs    *lockedBuffer
	thread  string
	head    string // the repository's one commit
}

// lockedBuffer takes the daemon's log lines while the test reads them.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newDeskRig(t *testing.T) *deskRig {
	t.Helper()
	base := t.TempDir()
	g := &deskRig{t: t, repo: filepath.Join(base, "home", "repo"), threads: filepath.Join(base, "threads"), logs: &lockedBuffer{}}
	if err := os.MkdirAll(filepath.Join(g.repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, g.repo, "init", "-q")
	g.write(g.repo, "src/ledger.mjs", strings.Repeat("export const a = 1;\n", 200))
	mustGit(t, g.repo, "add", "-A")
	mustGit(t, g.repo, "commit", "-q", "-m", "x")
	head, err := runGit(context.Background(), g.repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	g.head = strings.TrimSpace(head)
	g.now = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	g.start()
	t.Cleanup(func() { g.s.Close() })
	td, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{Title: "Fee rounding", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	g.thread = td.ID
	return g
}

func (g *deskRig) start() {
	g.s = NewServer(Config{
		HomeDir:       filepath.Dir(g.repo),
		RepoRoot:      g.repo,
		ThreadsDir:    g.threads,
		NoGuestdRelay: true,
		Logger:        slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	g.s.attention.nowFn = func() time.Time { return g.now }
	g.m = g.s.fleet.LocalSlug()
}

func (g *deskRig) write(root, rel, body string) string {
	g.t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		g.t.Fatal(err)
	}
	return p
}

func (g *deskRig) do(method, path string, body any) *httptest.ResponseRecorder {
	g.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "/api/v1/machines/"+g.m+path, rd)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	g.s.Handler().ServeHTTP(rec, req)
	return rec
}

func (g *deskRig) beat(req AttentionRequest) {
	g.t.Helper()
	if req.Kind == "" {
		req.Kind = "desktop"
	}
	if rec := g.do(http.MethodPut, "/attention", req); rec.Code != http.StatusOK {
		g.t.Fatalf("attention: %d %s", rec.Code, rec.Body)
	}
}

func (g *deskRig) desk(thread string) DeskResponse {
	g.t.Helper()
	rec := g.do(http.MethodGet, "/threads/"+thread+"/desk", nil)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("desk: %d %s", rec.Code, rec.Body)
	}
	var out DeskResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		g.t.Fatal(err)
	}
	return out
}

func (g *deskRig) add(thread string, req DeskAddRequest) (DeskAddResponse, *httptest.ResponseRecorder) {
	g.t.Helper()
	rec := g.do(http.MethodPost, "/threads/"+thread+"/desk/items", req)
	var out DeskAddResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out, rec
}

func (g *deskRig) mustAdd(thread string, req DeskAddRequest) DeskItem {
	g.t.Helper()
	out, rec := g.add(thread, req)
	if rec.Code != http.StatusCreated {
		g.t.Fatalf("add %+v: %d %s", req, rec.Code, rec.Body)
	}
	return out.Item
}

func (g *deskRig) at(d time.Duration) string { return g.now.Add(d).Format(time.RFC3339) }

func (g *deskRig) child(parent string) string {
	g.t.Helper()
	td, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{
		Title: "Worker", Agent: AgentClaude, ParentThreadID: parent, IsSubagent: true,
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return td.ID
}

func TestAttentionSaysWhereThePersonIs(t *testing.T) {
	g := newDeskRig(t)
	other, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{Title: "Other", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	if got := g.desk(g.thread).Person; got != PersonAway {
		t.Fatalf("no page: %s", got)
	}

	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0), FocusedThreadID: g.thread, OpenThreadIDs: []string{g.thread, other.ID}})
	if got := g.desk(g.thread).Person; got != PersonHere {
		t.Fatalf("focused with input: %s", got)
	}
	if got := g.desk(other.ID).Person; got != PersonElsewhere {
		t.Fatalf("open and not focused: %s", got)
	}

	// The thread held beside the focused one is on screen too.
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0), FocusedThreadID: g.thread, BesideThreadID: other.ID})
	if got := g.desk(other.ID).Person; got != PersonHere {
		t.Fatalf("beside: %s", got)
	}

	// Input older than 60 seconds: the page shows the thread and nobody types.
	g.now = g.now.Add(61 * time.Second)
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(-61 * time.Second), FocusedThreadID: g.thread})
	if got := g.desk(g.thread).Person; got != PersonElsewhere {
		t.Fatalf("stale input: %s", got)
	}

	// A hidden page says so once.
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: false, FocusedThreadID: g.thread})
	if got := g.desk(g.thread).Person; got != PersonAway {
		t.Fatalf("hidden: %s", got)
	}

	// A page that stops beating is gone after 90 seconds.
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0), FocusedThreadID: g.thread})
	g.now = g.now.Add(89 * time.Second)
	if n, _ := g.s.attention.counts(g.m); n != 1 {
		t.Fatalf("at 89 s: %d pages", n)
	}
	g.now = g.now.Add(2 * time.Second)
	if got := g.desk(g.thread).Person; got != PersonAway {
		t.Fatalf("expired: %s", got)
	}
	if n, _ := g.s.attention.counts(g.m); n != 0 {
		t.Fatalf("at 91 s: %d pages", n)
	}
}

func TestAttentionWithTwoPagesFollowsTheLatestInput(t *testing.T) {
	g := newDeskRig(t)
	other, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{Title: "Other", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(-30 * time.Second), FocusedThreadID: g.thread})
	g.beat(AttentionRequest{ClientID: "c-phone", Kind: "phone", Visible: true, InputAt: g.at(-5 * time.Second), FocusedThreadID: other.ID})
	if got := g.desk(g.thread).Person; got != PersonElsewhere {
		t.Fatalf("the phone had the last input: %s", got)
	}
	if got := g.desk(other.ID).Person; got != PersonHere {
		t.Fatalf("the phone's thread: %s", got)
	}
	// The phone goes dark: the laptop decides again.
	g.beat(AttentionRequest{ClientID: "c-phone", Kind: "phone", Visible: false})
	if got := g.desk(g.thread).Person; got != PersonHere {
		t.Fatalf("the laptop alone: %s", got)
	}
}

func TestAttentionRefusesJunkAndCapsPages(t *testing.T) {
	g := newDeskRig(t)
	many := make([]string, attentionMaxOpen+1)
	for i := range many {
		many[i] = fmt.Sprintf("thr-%d", i)
	}
	for name, req := range map[string]AttentionRequest{
		"no client":    {Kind: "desktop"},
		"long client":  {ClientID: strings.Repeat("c", 65), Kind: "desktop"},
		"odd client":   {ClientID: "c/../x", Kind: "desktop"},
		"odd kind":     {ClientID: "c-1", Kind: "watch"},
		"odd thread":   {ClientID: "c-1", Kind: "desktop", FocusedThreadID: "thr/1"},
		"odd open":     {ClientID: "c-1", Kind: "desktop", OpenThreadIDs: []string{"a b"}},
		"too many":     {ClientID: "c-1", Kind: "desktop", OpenThreadIDs: many},
		"odd input_at": {ClientID: "c-1", Kind: "desktop", InputAt: "yesterday"},
	} {
		if rec := g.do(http.MethodPut, "/attention", req); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := g.do(http.MethodPut, "/attention", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("empty body: %d", rec.Code)
	}
	for i := 0; i < attentionMaxClients+4; i++ {
		g.now = g.now.Add(time.Second)
		g.beat(AttentionRequest{ClientID: fmt.Sprintf("c-%d", i), Visible: true})
	}
	if n, _ := g.s.attention.counts(g.m); n != attentionMaxClients {
		t.Fatalf("%d pages kept", n)
	}
	g.s.attention.mu.Lock()
	_, oldest := g.s.attention.clients[g.m]["c-0"]
	_, newest := g.s.attention.clients[g.m][fmt.Sprintf("c-%d", attentionMaxClients+3)]
	g.s.attention.mu.Unlock()
	if oldest || !newest {
		t.Fatalf("the oldest beat stays: %v, the newest: %v", oldest, newest)
	}
}

func TestDeskViewRoundTripAndItsEnd(t *testing.T) {
	g := newDeskRig(t)
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0), FocusedThreadID: g.thread, OpenThreadIDs: []string{g.thread}})
	view := DeskViewRequest{
		ClientID: "c-laptop",
		Surface:  "file",
		Files:    []DeskFile{{Path: "src/ledger.mjs", Lines: "12-40", Shown: true}, {Path: "docs/ARCHITECTURE.md"}},
		Preview:  &DeskPreview{Port: 4310, Path: "/api/summary"},
		Terminal: &DeskTerminal{Name: "dev", Running: true, Open: true},
	}
	rec := g.do(http.MethodPut, "/threads/"+g.thread+"/desk", view)
	if rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	got := g.desk(g.thread)
	if got.View == nil || got.View.ClientKind != "desktop" || got.View.Surface != "file" || len(got.View.Files) != 2 ||
		!got.View.Files[0].Shown || got.View.Files[0].Lines != "12-40" ||
		got.View.Preview == nil || got.View.Preview.Port != 4310 || got.View.Preview.Path != "/api/summary" ||
		got.View.Terminal == nil || got.View.Terminal.Name != "dev" || !got.View.Terminal.Running {
		t.Fatalf("view: %+v", got.View)
	}
	if got.Items == nil {
		t.Fatal("items must be a list")
	}

	// A later PUT replaces the page's view whole.
	rec = g.do(http.MethodPut, "/threads/"+g.thread+"/desk", DeskViewRequest{ClientID: "c-laptop", Surface: "preview", Preview: &DeskPreview{Port: 4310}})
	if rec.Code != http.StatusOK {
		t.Fatalf("put: %d", rec.Code)
	}
	if got := g.desk(g.thread); got.View == nil || len(got.View.Files) != 0 || got.View.Terminal != nil || got.View.Surface != "preview" {
		t.Fatalf("replaced view: %+v", got.View)
	}

	// The page closes the tab: its next beat no longer lists the thread.
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0)})
	if got := g.desk(g.thread); got.View != nil {
		t.Fatalf("view after the tab closed: %+v", got.View)
	}

	// The laptop sleeps: the view goes with the page's record.
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0), FocusedThreadID: g.thread})
	g.do(http.MethodPut, "/threads/"+g.thread+"/desk", view)
	g.now = g.now.Add(60 * time.Second)
	if got := g.desk(g.thread); got.View == nil {
		t.Fatal("view gone at 60 s")
	}
	g.now = g.now.Add(31 * time.Second)
	if got := g.desk(g.thread); got.View != nil || got.Person != PersonAway {
		t.Fatalf("after 91 s: %s %+v", got.Person, got.View)
	}

	for name, bad := range map[string]DeskViewRequest{
		"no client":   {Surface: "file"},
		"odd surface": {ClientID: "c-1", Surface: "sidebar"},
		"empty file":  {ClientID: "c-1", Files: []DeskFile{{Path: " "}}},
		"odd lines":   {ClientID: "c-1", Files: []DeskFile{{Path: "a", Lines: "9-2"}}},
		"odd port":    {ClientID: "c-1", Preview: &DeskPreview{Port: 70000}},
		"odd side":    {ClientID: "c-1", SideThreadID: "a/b"},
		"odd seen":    {ClientID: "c-1", SeenItemIDs: []string{"../x"}},
	} {
		if rec := g.do(http.MethodPut, "/threads/"+g.thread+"/desk", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := g.do(http.MethodGet, "/threads/thr-nobody/desk", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown thread: %d", rec.Code)
	}
}

func TestDeskViewKeepsTwelveFilesAndTheShownOne(t *testing.T) {
	g := newDeskRig(t)
	files := make([]DeskFile, 15)
	for i := range files {
		files[i] = DeskFile{Path: fmt.Sprintf("src/f%d.mjs", i)}
	}
	files[14].Shown = true
	g.do(http.MethodPut, "/threads/"+g.thread+"/desk", DeskViewRequest{ClientID: "c-1", Surface: "file", Files: files})
	got := g.desk(g.thread)
	if got.View == nil || len(got.View.Files) != deskMaxFiles || got.View.Files[deskMaxFiles-1].Path != "src/f14.mjs" {
		t.Fatalf("files: %+v", got.View)
	}
}

func TestDeskViewComesFromThePageThatDecides(t *testing.T) {
	g := newDeskRig(t)
	g.beat(AttentionRequest{ClientID: "c-a", Visible: true, InputAt: g.at(-20 * time.Second), FocusedThreadID: g.thread})
	g.beat(AttentionRequest{ClientID: "c-b", Visible: true, InputAt: g.at(-2 * time.Second), FocusedThreadID: g.thread})
	g.do(http.MethodPut, "/threads/"+g.thread+"/desk", DeskViewRequest{ClientID: "c-a", Surface: "file", Files: []DeskFile{{Path: "a.txt"}}})
	if got := g.desk(g.thread); got.View == nil || got.View.Files[0].Path != "a.txt" {
		t.Fatalf("the only view there is: %+v", got.View)
	}
	g.do(http.MethodPut, "/threads/"+g.thread+"/desk", DeskViewRequest{ClientID: "c-b", Surface: "file", Files: []DeskFile{{Path: "b.txt"}}})
	if got := g.desk(g.thread); got.View == nil || got.View.Files[0].Path != "b.txt" {
		t.Fatalf("the window with the last input: %+v", got.View)
	}
}

func TestDeskItemsOfEachKind(t *testing.T) {
	g := newDeskRig(t)
	other, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{Title: "Other", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	sub, unsub := g.s.broker.Subscribe()
	defer unsub()

	file := g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: filepath.Join(g.repo, "src", "ledger.mjs"), Lines: "88-120", Note: "  the rounding\nfix  "})
	if file.Path != "src/ledger.mjs" || file.Lines != "88-120" || file.Note != "the rounding fix" || file.Seen || file.FromThreadID != "" ||
		!strings.HasPrefix(file.ID, "dk-") || canonicalRepoPath(file.Worktree) != canonicalRepoPath(g.repo) {
		t.Fatalf("file item: %+v", file)
	}
	deadline := time.After(2 * time.Second)
	for got := false; !got; {
		select {
		case ev := <-sub:
			if ev.Type != "desk.updated" {
				continue
			}
			got = true
			counts, _ := ev.Payload.(map[string]int)
			if ev.ThreadID != g.thread || ev.Machine != g.m || counts["unseen"] != 1 || counts["total"] != 1 {
				t.Fatalf("event: %+v", ev)
			}
			if raw, _ := json.Marshal(ev); strings.Contains(string(raw), "ledger") || strings.Contains(string(raw), "rounding") {
				t.Fatalf("the event carries a path or a note: %s", raw)
			}
		case <-deadline:
			t.Fatal("no desk.updated")
		}
	}

	// A path relative to the thread's checkout works too.
	rel := g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: "src/ledger.mjs"})
	if rel.Path != "src/ledger.mjs" || rel.Lines != "" {
		t.Fatalf("relative: %+v", rel)
	}
	port := g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 4310, URLPath: "/api/summary"})
	if port.Port != 4310 || port.URLPath != "/api/summary" {
		t.Fatalf("port item: %+v", port)
	}
	commit := g.mustAdd(g.thread, DeskAddRequest{Kind: "commit", SHA: strings.ToUpper(g.head[:9])})
	if commit.SHA != g.head[:9] {
		t.Fatalf("commit item: %+v", commit)
	}
	thread := g.mustAdd(g.thread, DeskAddRequest{Kind: "thread", ThreadID: other.ID})
	if thread.ThreadID != other.ID {
		t.Fatalf("thread item: %+v", thread)
	}
	long := g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 8080, Note: strings.Repeat("é", 300)})
	if n := len([]rune(long.Note)); n != deskNoteRunes {
		t.Fatalf("note of %d runes", n)
	}

	for name, bad := range map[string]DeskAddRequest{
		"no kind":       {},
		"port 0":        {Kind: "port"},
		"port high":     {Kind: "port", Port: 65536},
		"url path":      {Kind: "port", Port: 80, URLPath: "api"},
		"short sha":     {Kind: "commit", SHA: "a3f9c2"},
		"odd sha":       {Kind: "commit", SHA: "zzzzzzzz"},
		"no thread":     {Kind: "thread", ThreadID: "thr-nobody"},
		"itself":        {Kind: "thread", ThreadID: g.thread},
		"odd lines":     {Kind: "file", Path: "src/ledger.mjs", Lines: "12-"},
		"lines reverse": {Kind: "file", Path: "src/ledger.mjs", Lines: "40-12"},
		"lines past":    {Kind: "file", Path: "src/ledger.mjs", Lines: "9000-9999"},
		"end past":      {Kind: "file", Path: "src/ledger.mjs", Lines: "190-201"},
		"folder lines":  {Kind: "file", Path: "src", Lines: "1"},
		"no commit":     {Kind: "commit", SHA: "deadbeefdead"},
		"path up":       {Kind: "port", Port: 80, URLPath: "/../../x"},
	} {
		if _, rec := g.add(g.thread, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	got := g.desk(g.thread)
	if len(got.Items) != 6 {
		t.Fatalf("%d items", len(got.Items))
	}
	sum := g.summary(g.thread)
	if sum.DeskUnseen != 6 {
		t.Fatalf("desk_unseen %d", sum.DeskUnseen)
	}

	// Remove one, then all.
	rec := g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items?id="+port.ID, nil)
	if rec.Code != http.StatusOK || len(g.desk(g.thread).Items) != 5 {
		t.Fatalf("remove: %d", rec.Code)
	}
	if rec := g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items?id="+port.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("remove again: %d", rec.Code)
	}
	if rec := g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("remove nothing: %d", rec.Code)
	}
	if rec := g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items?all=1", nil); rec.Code != http.StatusOK || len(g.desk(g.thread).Items) != 0 {
		t.Fatalf("remove all: %d", rec.Code)
	}
	if sum := g.summary(g.thread); sum.DeskUnseen != 0 || len(sum.DeskItems) != 0 {
		t.Fatalf("summary after all were removed: %+v", sum.DeskItems)
	}
}

func (g *deskRig) summary(id string) ThreadSummary {
	g.t.Helper()
	td, err := g.s.runner.GetThread(context.Background(), g.m, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return td.ThreadSummary
}

func TestDeskFileStaysInsideTheProject(t *testing.T) {
	g := newDeskRig(t)
	outside := filepath.Join(filepath.Dir(g.repo), "outside")
	secret := g.write(outside, "secret.txt", "no")
	if err := os.Symlink(secret, filepath.Join(g.repo, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(g.repo, "linkdir")); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"dot dot":              "../outside/secret.txt",
		"dot dot inside":       filepath.Join(g.repo, "src", "..", "..", "outside", "secret.txt"),
		"absolute outside":     secret,
		"etc":                  "/etc/hostname",
		"symlink to a file":    filepath.Join(g.repo, "link.txt"),
		"through a symlink":    filepath.Join(g.repo, "linkdir", "secret.txt"),
		"missing and outside":  filepath.Join(outside, "nothing.txt"),
		"control character":    "src/led\x00ger.mjs",
		"overlong":             strings.Repeat("a/", deskMaxPathBytes),
		"empty":                " ",
		"home of someone else": "~root/.ssh/id_rsa",
	} {
		_, rec := g.add(g.thread, DeskAddRequest{Kind: "file", Path: path})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
			continue
		}
		var e struct{ Code, Error string }
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if e.Code != "outside_project" && e.Code != "invalid_path" && e.Code != "no_file" {
			t.Errorf("%s: code %q", name, e.Code)
		}
		if strings.Contains(e.Error, "secret") || strings.Contains(e.Error, filepath.Dir(g.repo)) {
			t.Errorf("%s: the answer repeats the path: %q", name, e.Error)
		}
	}
	// A file that is not there, inside the project, is said to be missing.
	_, rec := g.add(g.thread, DeskAddRequest{Kind: "file", Path: "src/nothing.mjs"})
	var e struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != http.StatusBadRequest || e.Code != "no_file" {
		t.Fatalf("missing inside: %d %s", rec.Code, rec.Body)
	}
	if n := len(g.desk(g.thread).Items); n != 0 {
		t.Fatalf("%d items after refusals", n)
	}

	// Names that tmux or a shell would read are plain names here.
	for _, name := range []string{"src/#(touch pwned).mjs", "src/c#Sharp;", "src/a b;", "src/$(id).txt"} {
		g.write(g.repo, name, "x")
		item := g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: filepath.Join(g.repo, name)})
		if item.Path != name {
			t.Errorf("%q stored as %q", name, item.Path)
		}
	}
	if _, err := os.Stat(filepath.Join(g.repo, "pwned")); err == nil {
		t.Fatal("a name ran as a command")
	}

	// A linked worktree is a sibling of the checkout and still the project.
	wt := filepath.Join(filepath.Dir(g.repo), "repo-billing-fix")
	mustGit(t, g.repo, "worktree", "add", "-q", "-b", "fix/refund", wt)
	g.write(wt, "src/refund.mjs", "a\nb\nc\n")
	item := g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: filepath.Join(wt, "src", "refund.mjs"), Lines: "3"})
	if item.Path != "src/refund.mjs" || canonicalRepoPath(item.Worktree) != canonicalRepoPath(wt) {
		t.Fatalf("worktree item: %+v", item)
	}
	// A folder of the project goes on the desk as a folder.
	if dir := g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: filepath.Join(g.repo, "src")}); dir.Path != "src" {
		t.Fatalf("folder item: %+v", dir)
	}
	// Another repository beside the checkout is not the project.
	strange := filepath.Join(filepath.Dir(g.repo), "strange")
	g.write(strange, "a.txt", "x")
	mustGit(t, strange, "init", "-q")
	if _, rec := g.add(g.thread, DeskAddRequest{Kind: "file", Path: filepath.Join(strange, "a.txt")}); rec.Code != http.StatusBadRequest {
		t.Fatalf("another repository: %d", rec.Code)
	}
}

func TestDeskSameTargetReplacesAndTwelveIsTheCap(t *testing.T) {
	g := newDeskRig(t)
	first := g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 3000})
	g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 3001})
	g.seen(g.thread, first.ID)
	again := g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 3000, Note: "again"})
	items := g.desk(g.thread).Items
	if len(items) != 2 || items[1].ID != again.ID || items[1].Seen || items[1].Note != "again" || items[0].Port != 3001 {
		t.Fatalf("after the same target: %+v", items)
	}
	// Lines are part of the target: two ranges of one file are two items.
	g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: "src/ledger.mjs", Lines: "1-5"})
	g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: "src/ledger.mjs", Lines: "9-12"})
	if n := len(g.desk(g.thread).Items); n != 4 {
		t.Fatalf("%d items", n)
	}
	g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items?all=1", nil)

	var ids []string
	for i := 0; i < deskMaxItems; i++ {
		ids = append(ids, g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 4000 + i}).ID)
	}
	// With nothing seen, the oldest goes.
	g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 5000})
	items = g.desk(g.thread).Items
	if len(items) != deskMaxItems || items[0].ID != ids[1] {
		t.Fatalf("oldest stays: %d items, first %s", len(items), items[0].ID)
	}
	// With one seen, that one goes before an older unseen one.
	g.seen(g.thread, ids[5])
	g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 5001})
	items = g.desk(g.thread).Items
	if len(items) != deskMaxItems || items[0].ID != ids[1] {
		t.Fatalf("an unseen item went: first %s", items[0].ID)
	}
	for _, it := range items {
		if it.ID == ids[5] {
			t.Fatal("the seen item stayed")
		}
	}
}

func (g *deskRig) seen(thread string, ids ...string) DeskResponse {
	g.t.Helper()
	rec := g.do(http.MethodPut, "/threads/"+thread+"/desk", DeskViewRequest{ClientID: "c-laptop", SeenItemIDs: ids})
	if rec.Code != http.StatusOK {
		g.t.Fatalf("seen: %d %s", rec.Code, rec.Body)
	}
	var out DeskResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestDeskSeenExpiryAndReload(t *testing.T) {
	g := newDeskRig(t)
	old := g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 3000})
	looked := g.mustAdd(g.thread, DeskAddRequest{Kind: "commit", SHA: g.head[:7], Note: "the fix"})

	sub, unsub := g.s.broker.Subscribe()
	out := g.seen(g.thread, looked.ID, "dk-nothing")
	unsub()
	if len(out.Items) != 2 || out.Items[0].Seen || !out.Items[1].Seen || out.Items[1].SeenAt == "" {
		t.Fatalf("after seen: %+v", out.Items)
	}
	var saw bool
	for ev := range sub {
		if ev.Type == "desk.updated" {
			saw = true
			if counts, _ := ev.Payload.(map[string]int); counts["unseen"] != 1 || counts["total"] != 2 {
				t.Fatalf("event counts: %+v", ev.Payload)
			}
		}
	}
	if !saw {
		t.Fatal("no desk.updated for seen")
	}
	if sum := g.summary(g.thread); sum.DeskUnseen != 1 {
		t.Fatalf("desk_unseen %d", sum.DeskUnseen)
	}

	// The items wait with the thread while the daemon is away.
	g.s.runner.FlushPersistence()
	g.s.Close()
	g.start()
	items := g.desk(g.thread).Items
	if len(items) != 2 || items[0].ID != old.ID || items[1].Note != "the fix" || !items[1].Seen {
		t.Fatalf("after a restart: %+v", items)
	}
	var listed bool
	for _, sum := range g.s.runner.ListThreads(context.Background(), g.m, "") {
		if sum.ID == g.thread {
			listed = sum.DeskUnseen == 1
		}
	}
	if !listed {
		t.Fatal("the thread list lost desk_unseen")
	}

	// An item nobody opened goes after seven days; one that was opened stays.
	g.now = g.now.Add(7*24*time.Hour + time.Minute)
	items = g.desk(g.thread).Items
	if len(items) != 1 || items[0].ID != looked.ID {
		t.Fatalf("after seven days: %+v", items)
	}
	if sum := g.summary(g.thread); sum.DeskUnseen != 0 || len(sum.DeskItems) != 1 {
		t.Fatalf("summary after expiry: %d unseen, %d items", sum.DeskUnseen, len(sum.DeskItems))
	}
}

func TestDeskChildStandsOnItsRootsDesk(t *testing.T) {
	g := newDeskRig(t)
	sub, unsub := g.s.broker.Subscribe()
	child := g.child(g.thread)
	grandchild := g.child(child)
	unsub()
	var staged int
	for ev := range sub {
		if ev.Type == "desk.updated" && ev.ThreadID == g.thread {
			staged++
		}
	}
	if staged != 2 {
		t.Fatalf("%d desk.updated for two new subagents", staged)
	}

	// The daemon put both on the root's desk by itself.
	items := g.desk(g.thread).Items
	if len(items) != 2 || items[0].Kind != "thread" || items[0].ThreadID != child || items[1].ThreadID != grandchild || items[0].Seen {
		t.Fatalf("after two subagents: %+v", items)
	}
	if n := len(g.summary(child).DeskItems); n != 0 {
		t.Fatalf("the child has a desk of its own: %d items", n)
	}

	// What a child puts on its desk lands on the root's, with the child's name on it.
	mine := g.mustAdd(child, DeskAddRequest{Kind: "file", Path: "src/ledger.mjs", Lines: "4"})
	deep := g.mustAdd(grandchild, DeskAddRequest{Kind: "port", Port: 4310})
	if mine.FromThreadID != child || deep.FromThreadID != grandchild {
		t.Fatalf("from: %q %q", mine.FromThreadID, deep.FromThreadID)
	}
	if n := len(g.desk(g.thread).Items); n != 4 {
		t.Fatalf("root sees %d items", n)
	}
	// The child reads back what it put there, and whether the person looked.
	own := g.desk(child)
	if own.ThreadID != child || len(own.Items) != 1 || own.Items[0].ID != mine.ID || own.Items[0].Seen {
		t.Fatalf("child's view: %+v", own.Items)
	}
	g.seen(g.thread, mine.ID)
	if own := g.desk(child); !own.Items[0].Seen {
		t.Fatal("the child cannot read seen back")
	}

	// A child takes off only what it put there.
	if rec := g.do(http.MethodDelete, "/threads/"+child+"/desk/items?id="+deep.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("a child removed another's item: %d", rec.Code)
	}
	if rec := g.do(http.MethodDelete, "/threads/"+child+"/desk/items?all=1", nil); rec.Code != http.StatusOK {
		t.Fatalf("child clears its own: %d", rec.Code)
	}
	if n := len(g.desk(g.thread).Items); n != 3 {
		t.Fatalf("root has %d items after the child cleared its own", n)
	}

	// Deleting a child takes its item and what it put there off the desk.
	g.mustAdd(grandchild, DeskAddRequest{Kind: "commit", SHA: g.head})
	if err := g.s.runner.DeleteThread(context.Background(), g.m, grandchild); err != nil {
		t.Fatal(err)
	}
	items = g.desk(g.thread).Items
	if len(items) != 1 || items[0].ThreadID != child {
		t.Fatalf("after the grandchild went: %+v", items)
	}
	// A batch delete does the same.
	rec := g.do(http.MethodPost, "/threads/batch", BatchThreadsRequest{Action: "delete", ThreadIDs: []string{child}})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch: %d %s", rec.Code, rec.Body)
	}
	if n := len(g.desk(g.thread).Items); n != 0 {
		t.Fatalf("after the child went: %d items", n)
	}

	// Deleting the thread drops its desk with it.
	g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 4310})
	if err := g.s.runner.DeleteThread(context.Background(), g.m, g.thread); err != nil {
		t.Fatal(err)
	}
	if rec := g.do(http.MethodGet, "/threads/"+g.thread+"/desk", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("desk of a deleted thread: %d", rec.Code)
	}
}

// What a page or an agent sends about the screen is the tenant's: no path,
// note, title or file name reaches the log.
func TestDeskAndAttentionLogNothingOfTheTenants(t *testing.T) {
	g := newDeskRig(t)
	g.write(g.repo, "src/zebra-quartz.mjs", "x")
	g.beat(AttentionRequest{ClientID: "c-laptop", Visible: true, InputAt: g.at(0), FocusedThreadID: g.thread, OpenThreadIDs: []string{g.thread}})
	g.do(http.MethodPut, "/threads/"+g.thread+"/desk", DeskViewRequest{
		ClientID: "c-laptop", Surface: "file",
		Files:    []DeskFile{{Path: "src/zebra-quartz.mjs", Worktree: "/home/dev/walrus-tree", Shown: true}},
		Preview:  &DeskPreview{Port: 4310, Path: "/ocelot/summary"},
		Terminal: &DeskTerminal{Name: "narwhal-dev", Running: true, Open: true},
	})
	item := g.mustAdd(g.thread, DeskAddRequest{Kind: "file", Path: "src/zebra-quartz.mjs", Note: "the pelican note"})
	g.mustAdd(g.thread, DeskAddRequest{Kind: "port", Port: 4310, URLPath: "/ocelot/summary"})
	g.add(g.thread, DeskAddRequest{Kind: "file", Path: "/etc/zebra-quartz"})
	g.add(g.thread, DeskAddRequest{Kind: "file", Path: "src/missing-zebra-quartz.mjs"})
	g.seen(g.thread, item.ID)
	g.desk(g.thread)
	g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items?id="+item.ID, nil)
	g.do(http.MethodDelete, "/threads/"+g.thread+"/desk/items?all=1", nil)
	// Round 2: lines and commits that are refused, the agent's line, a turn
	// that ends and stages what it changed, a request with its folder, and a
	// page that says it is gone.
	g.add(g.thread, DeskAddRequest{Kind: "file", Path: "src/zebra-quartz.mjs", Lines: "900-950"})
	g.add(g.thread, DeskAddRequest{Kind: "commit", SHA: "deadbeefdead"})
	g.add(g.thread, DeskAddRequest{Kind: "port", Port: 4310, URLPath: "/ocelot/../x"})
	g.do(http.MethodPut, "/threads/"+g.thread+"/handoff", HandoffRequest{Line: "the heron line", Needs: "answer"})
	g.endTurn(g.thread, Turn{
		ID:          "turn-private",
		Steps:       []ToolStep{{ID: "s", Kind: "edit", FilePath: filepath.Join(g.repo, "src", "zebra-quartz.mjs"), Status: "ok"}},
		AssistantMD: "The osprey answer. See file://" + filepath.Join(g.repo, "src", "zebra-quartz.mjs") + "#L1.",
	}, "")
	g.waitItems(g.thread, 1)
	g.s.runner.mu.Lock()
	g.s.runner.managed[threadKey(g.m, g.thread)].AccessMode = AccessSupervised
	g.s.runner.managed[threadKey(g.m, g.thread)].Worktree = filepath.Join(g.repo, "walrus-tree")
	g.s.runner.mu.Unlock()
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	g.s.runner.requestToolExecApproval(gone, g.m, g.thread, "turn-private", "t-private", "Bash", json.RawMessage(`{"command":"cat ocelot.txt"}`), "")
	g.desk(g.thread)
	g.beat(AttentionRequest{ClientID: "c-laptop", Gone: true})
	g.s.runner.FlushPersistence()

	logged := g.logs.String()
	if !strings.Contains(logged, "/attention") || !strings.Contains(logged, "/desk/items") || !strings.Contains(logged, "/handoff") {
		t.Fatalf("the requests were not logged at all:\n%s", logged)
	}
	for _, private := range []string{"zebra", "quartz", "walrus", "ocelot", "narwhal", "pelican", "heron", "osprey", "deadbeef", "Fee rounding", "all=1", item.ID} {
		if strings.Contains(logged, private) {
			t.Errorf("the log holds %q:\n%s", private, logged)
		}
	}
}

func TestSurfaceHintNamesTheDeskCommands(t *testing.T) {
	for _, tool := range []string{"", "delegate_task", "spawn_agent"} {
		hint := surfaceHint(tool)
		if !strings.Contains(hint, "`repose-workspace here`") || !strings.Contains(hint, "`repose-workspace desk add ") ||
			!strings.Contains(hint, "`repose-workspace handoff ") {
			t.Fatalf("start tool %q: the hint lacks the desk commands", tool)
		}
	}
}
