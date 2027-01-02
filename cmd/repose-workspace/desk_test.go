package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/workspace"
)

func TestParseDeskTarget(t *testing.T) {
	cwd := t.TempDir()
	files := map[string]bool{
		filepath.Join(cwd, "src/ledger.mjs"): true,
		filepath.Join(cwd, "4310"):           true,
		filepath.Join(cwd, "deadbeef"):       true,
		filepath.Join(cwd, "notes:12"):       true,
		"/abs/file.go":                       true,
	}
	exists := func(p string) bool { return files[p] }
	for target, want := range map[string]workspace.DeskAddRequest{
		"src/ledger.mjs":          {Kind: "file", Path: filepath.Join(cwd, "src/ledger.mjs")},
		"./src/../src/ledger.mjs": {Kind: "file", Path: filepath.Join(cwd, "src/ledger.mjs")},
		"src/ledger.mjs:88":       {Kind: "file", Path: filepath.Join(cwd, "src/ledger.mjs"), Lines: "88"},
		"src/ledger.mjs:88-120":   {Kind: "file", Path: filepath.Join(cwd, "src/ledger.mjs"), Lines: "88-120"},
		"/abs/file.go:3":          {Kind: "file", Path: "/abs/file.go", Lines: "3"},
		"notes:12":                {Kind: "file", Path: filepath.Join(cwd, "notes:12")},
		":4310":                   {Kind: "port", Port: 4310},
		":4310/":                  {Kind: "port", Port: 4310, URLPath: "/"},
		":4310/api/summary":       {Kind: "port", Port: 4310, URLPath: "/api/summary"},
		"8080":                    {Kind: "port", Port: 8080},
		"4310":                    {Kind: "file", Path: filepath.Join(cwd, "4310")},
		"a3f9c21":                 {Kind: "commit", SHA: "a3f9c21"},
		"A3F9C21D00":              {Kind: "commit", SHA: "a3f9c21d00"},
		"deadbeef":                {Kind: "file", Path: filepath.Join(cwd, "deadbeef")},
		"1234567":                 {Kind: "commit", SHA: "1234567"},
		"thr-0a1b2c3d4e5f":        {Kind: "thread", ThreadID: "thr-0a1b2c3d4e5f"},
		"thr-worker-refund-2":     {Kind: "thread", ThreadID: "thr-worker-refund-2"},
		"missing.txt":             {Kind: "file", Path: filepath.Join(cwd, "missing.txt")},
		"missing.txt:4-9":         {Kind: "file", Path: filepath.Join(cwd, "missing.txt"), Lines: "4-9"},
		"../up.txt":               {Kind: "file", Path: filepath.Join(filepath.Dir(cwd), "up.txt")},
	} {
		got, reason := parseDeskTarget(target, cwd, exists)
		if reason != "" || got != want {
			t.Errorf("%q: got %+v (%q), want %+v", target, got, reason, want)
		}
	}
	for _, target := range []string{"", "  ", ":", ":0", ":65536", ":port", ":-1"} {
		if _, reason := parseDeskTarget(target, cwd, exists); reason == "" {
			t.Errorf("%q: no refusal", target)
		}
	}
}

// fakeDeskDaemon answers the desk routes and keeps what the command sent.
type fakeDeskDaemon struct {
	features []string
	desk     workspace.DeskResponse
	refuse   string

	method, path, query string
	add                 workspace.DeskAddRequest
	handoff             workspace.HandoffRequest
	evicted             []workspace.DeskItem
}

func (f *fakeDeskDaemon) serve(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"local_machine": "box", "features": f.features})
			return
		}
		f.method, f.path, f.query = r.Method, r.URL.Path, r.URL.RawQuery
		if f.refuse != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": f.refuse, "code": "outside_project"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(f.desk)
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &f.add)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(workspace.DeskAddResponse{Item: workspace.DeskItem{
				ID: "dk-1a2b3c4d", Kind: f.add.Kind, Path: "src/ledger.mjs", Lines: f.add.Lines, Port: f.add.Port, URLPath: f.add.URLPath,
			}, Evicted: f.evicted})
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &f.handoff)
			_ = json.NewEncoder(w).Encode(workspace.HandoffResponse{ThreadID: "thr-own"})
		case http.MethodDelete:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []workspace.DeskItem{}})
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("REPOSE_THREAD_ID", "thr-own")
	t.Setenv("REPOSE_WORKSPACE_SOCKET", "")
	t.Setenv("REPOSE_WORKSPACE_ADDR", strings.TrimPrefix(srv.URL, "http://"))
}

func runDeskCmd(args ...string) (code int, out, errOut string) {
	var stdout, stderr bytes.Buffer
	code = runDesk(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func runHereCmd(args ...string) (code int, out, errOut string) {
	var stdout, stderr bytes.Buffer
	code = runHere(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func runHandoffCmd(args ...string) (code int, out, errOut string) {
	var stdout, stderr bytes.Buffer
	code = runHandoff(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestHerePrintsOneLabelledLinePerThing(t *testing.T) {
	f := &fakeDeskDaemon{features: []string{"attention", "desk"}}
	four, two := 4, 2
	f.desk = workspace.DeskResponse{
		ThreadID: "thr-own",
		Person:   "here",
		Presence: workspace.DeskPresence{OnThread: "this", InputAgeS: &four, BeatAgeS: &two, VisiblePages: 2, OtherWindow: true},
		View: &workspace.DeskView{
			ClientKind: "desktop",
			Surface:    "file",
			AgeS:       2,
			Files:      []workspace.DeskFile{{Path: "src/ledger.mjs", Lines: "12-40", Shown: true}, {Path: "docs/ARCHITECTURE.md"}},
			Preview:    &workspace.DeskPreview{Port: 4310, Path: "/api/summary"},
			Terminal:   &workspace.DeskTerminal{Name: "dev", Running: true, Open: true},
		},
		Items: []workspace.DeskItem{
			{ID: "dk-1", Kind: "file", Path: "src/auth.mjs", Lines: "1-18", Seen: true},
			{ID: "dk-2", Kind: "commit", SHA: "a3f9c21d00aa"},
			{ID: "dk-3", Kind: "file", Path: "test/ledger.test.mjs", Lines: "13-16", Source: workspace.DeskSourceTurn},
		},
		Requests: []workspace.DeskRequest{{ID: "apr-1", Kind: "tool_exec", ToolName: "Bash", AgeS: 185}},
		Workers: []workspace.DeskWorker{
			{ThreadID: "thr-8c1e", Title: "Fee check", Status: "needs_you", Handoff: &workspace.Handoff{Line: "Fee fix passes. Need your OK to push.", Source: "agent"}},
			{ThreadID: "thr-9d2f", Title: "Recon", Status: "idle", Outcome: "failed"},
		},
	}
	f.serve(t)

	code, out, errOut := runHereCmd()
	if code != 0 || errOut != "" {
		t.Fatalf("here: %d %q", code, errOut)
	}
	if f.method != http.MethodGet || f.path != "/api/v1/machines/box/threads/thr-own/desk" {
		t.Fatalf("request: %s %s", f.method, f.path)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	// Every line starts in the same column: a label of at most eight letters, or none.
	wantLabels := []string{"person", "beside", "window", "staged", "", "", "request", "worker", ""}
	if len(lines) != len(wantLabels) {
		t.Fatalf("%d lines:\n%s", len(lines), out)
	}
	for i, line := range lines {
		if len(line) < 10 || strings.TrimSpace(line[:9]) != wantLabels[i] || line[9] == ' ' {
			t.Errorf("line %d: %q", i, line)
		}
	}
	for i, want := range [][]string{
		{"on this thread", "4 s"},
		{"src/ledger.mjs 12-40 (shown, 2 s ago)", "docs/ARCHITECTURE.md", "preview 4310 /api/summary", "terminal dev (running)"},
		{"second window"},
		{"src/auth.mjs 1-18", "· seen"},
		{"a3f9c21", "not seen"},
		{"test/ledger.test.mjs 13-16", "not seen", "from the turn"},
		{"Bash", "3 min"},
		{"thr-8c1e", "waiting", `"Fee fix passes. Need your OK to push."`},
		{"thr-9d2f", "failed"},
	} {
		for _, word := range want {
			if !strings.Contains(lines[i], word) {
				t.Errorf("line %d lacks %q: %q", i, word, lines[i])
			}
		}
	}
	if strings.Contains(lines[4], "a3f9c21d") {
		t.Errorf("a commit shows in full: %q", lines[4])
	}
	if strings.Contains(lines[3], "from the turn") || strings.Contains(lines[4], "from the turn") {
		t.Errorf("an agent's item reads as the turn's:\n%s", out)
	}

	// Bare desk prints the same.
	if _, deskOut, _ := runDeskCmd(); deskOut != out {
		t.Fatalf("desk and here differ:\n%s\n%s", deskOut, out)
	}

	// Where the person is, in facts.
	idle, far := 200, 12
	for want, p := range map[string]workspace.DeskPresence{
		"no page open":                       {OnThread: "none"},
		"on this thread, idle 3 min":         {OnThread: "this", InputAgeS: &idle, VisiblePages: 1},
		"on another thread, active 12 s ago": {OnThread: "other", InputAgeS: &far, VisiblePages: 1},
		"on another thread, idle 3 min":      {OnThread: "other", InputAgeS: &idle, VisiblePages: 1},
		"on this thread, active 4 s ago":     {OnThread: "this", InputAgeS: &four, VisiblePages: 1},
	} {
		f.desk = workspace.DeskResponse{ThreadID: "thr-own", Person: "elsewhere", Presence: p, Items: []workspace.DeskItem{}}
		if code, out, _ := runHereCmd(); code != 0 || strings.TrimSpace(strings.TrimPrefix(out, "person")) != want || strings.Count(out, "\n") != 1 {
			t.Errorf("presence %+v printed %q, want %q", p, out, want)
		}
	}

	// A daemon from before presence sends the word alone, and it is printed.
	f.desk = workspace.DeskResponse{ThreadID: "thr-own", Person: "away", Items: []workspace.DeskItem{}}
	if code, out, _ := runHereCmd("--thread", "thr-other"); code != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(out, "away") {
		t.Fatalf("empty desk: %d %q", code, out)
	}
	if f.path != "/api/v1/machines/box/threads/thr-other/desk" {
		t.Fatalf("--thread: %s", f.path)
	}

	// --json is the daemon's answer as it came.
	code, out, _ = runHereCmd("--json")
	var back workspace.DeskResponse
	if code != 0 || json.Unmarshal([]byte(out), &back) != nil || back.Person != "away" {
		t.Fatalf("--json: %d %q", code, out)
	}
	if code, out, errOut := runHereCmd("extra"); code != 1 || out != "" || !strings.HasPrefix(errOut, "usage: repose-workspace here") {
		t.Fatalf("here with a word: %d %q %q", code, out, errOut)
	}
}

func TestHandoffWritesOneLine(t *testing.T) {
	f := &fakeDeskDaemon{features: []string{"desk", "handoff"}}
	f.serve(t)

	code, out, errOut := runHandoffCmd("Fee fix passes. Need your OK to push.", "--needs", "answer")
	if code != 0 || errOut != "" || strings.Count(out, "\n") != 1 {
		t.Fatalf("handoff: %d %q %q", code, out, errOut)
	}
	if f.method != http.MethodPut || f.path != "/api/v1/machines/box/threads/thr-own/handoff" {
		t.Fatalf("request: %s %s", f.method, f.path)
	}
	if want := (workspace.HandoffRequest{Line: "Fee fix passes. Need your OK to push.", Needs: "answer"}); f.handoff != want {
		t.Fatalf("sent %+v", f.handoff)
	}
	// The flag may come first, and the line may be all there is.
	f.handoff = workspace.HandoffRequest{}
	if code, _, errOut := runHandoffCmd("--needs=nothing", "Done."); code != 0 || f.handoff.Needs != "nothing" || f.handoff.Line != "Done." {
		t.Fatalf("flag first: %d %q %+v", code, errOut, f.handoff)
	}
	f.handoff = workspace.HandoffRequest{}
	if code, _, _ := runHandoffCmd("--clear"); code != 0 || !f.handoff.Clear || f.handoff.Line != "" {
		t.Fatalf("clear: %d %+v", code, f.handoff)
	}

	f.path = ""
	for _, args := range [][]string{
		{},
		{"  "},
		{"a", "b"},
		{"a", "--needs", "everything"},
		{"--clear", "a"},
		{"--clear", "--needs", "answer"},
		{"--nope"},
	} {
		if code, out, errOut := runHandoffCmd(args...); code != 1 || out != "" || !strings.HasPrefix(errOut, "usage: repose-workspace handoff") {
			t.Errorf("%v: %d %q %q", args, code, out, errOut)
		}
	}
	// A thread writes its own line: another thread's is refused before the daemon hears of it.
	if code, out, errOut := runHandoffCmd("x", "--thread", "thr-other"); code != 1 || out != "" || strings.Count(errOut, "\n") != 1 || strings.HasPrefix(errOut, "usage") {
		t.Fatalf("another thread: %d %q %q", code, out, errOut)
	}
	if f.path != "" {
		t.Fatalf("the daemon was asked: %s", f.path)
	}
	// Outside a thread a person may name any thread.
	t.Setenv("REPOSE_THREAD_ID", "")
	if code, _, errOut := runHandoffCmd("x", "--thread", "thr-other"); code != 0 || f.path != "/api/v1/machines/box/threads/thr-other/handoff" {
		t.Fatalf("outside a thread: %d %q %s", code, errOut, f.path)
	}
	t.Setenv("REPOSE_THREAD_ID", "thr-own")

	// A daemon without the word is not asked.
	f.features, f.path = []string{"desk"}, ""
	if code, _, errOut := runHandoffCmd("x"); code != 1 || strings.Count(errOut, "\n") != 1 || f.path != "" {
		t.Fatalf("old daemon: %d %q (asked %q)", code, errOut, f.path)
	}
}

func TestDeskAddAndRemove(t *testing.T) {
	f := &fakeDeskDaemon{features: []string{"desk"}}
	f.serve(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "ledger.mjs"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	cwd, _ := os.Getwd()

	code, out, errOut := runDeskCmd("add", "src/ledger.mjs:88-120", "--note", "the rounding fix")
	if code != 0 || errOut != "" {
		t.Fatalf("add: %d %q", code, errOut)
	}
	want := workspace.DeskAddRequest{Kind: "file", Path: filepath.Join(cwd, "src", "ledger.mjs"), Lines: "88-120", Note: "the rounding fix"}
	if f.method != http.MethodPost || f.path != "/api/v1/machines/box/threads/thr-own/desk/items" || f.add != want {
		t.Fatalf("request: %s %s %+v", f.method, f.path, f.add)
	}
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "dk-1a2b3c4d") || !strings.Contains(out, "src/ledger.mjs") || strings.Contains(out, "Pushed out") {
		t.Fatalf("add printed %q", out)
	}

	// A full desk let something go: the add says what, and whether it was seen.
	f.evicted = []workspace.DeskItem{
		{ID: "dk-old", Kind: "file", Path: "src/x.mjs", Lines: "1-3"},
		{ID: "dk-older", Kind: "port", Port: 3000, Seen: true},
	}
	_, out, _ = runDeskCmd("add", "src/ledger.mjs")
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "Pushed out: src/x.mjs 1-3, not seen.") || !strings.Contains(out, "Pushed out: 3000, seen.") {
		t.Fatalf("add with evictions printed %q", out)
	}
	f.evicted = nil

	// A thread writes to its own desk: another thread's is refused before the daemon hears of it.
	f.path = ""
	for _, args := range [][]string{{"add", "src/ledger.mjs", "--thread", "thr-other"}, {"remove", "dk-1", "--thread=thr-other"}} {
		if code, out, errOut := runDeskCmd(args...); code != 1 || out != "" || strings.Count(errOut, "\n") != 1 || f.path != "" {
			t.Fatalf("%v: %d %q %q (asked %q)", args, code, out, errOut, f.path)
		}
	}
	if code, _, _ := runDeskCmd("add", "src/ledger.mjs", "--thread", "thr-own"); code != 0 {
		t.Fatal("the thread's own id was refused")
	}

	// Flags may come before the verb.
	f.add = workspace.DeskAddRequest{}
	if code, _, errOut := runDeskCmd("--note", "the app", "add", ":4310/api/summary"); code != 0 {
		t.Fatalf("add port: %d %q", code, errOut)
	}
	if want := (workspace.DeskAddRequest{Kind: "port", Port: 4310, URLPath: "/api/summary", Note: "the app"}); f.add != want {
		t.Fatalf("port request: %+v", f.add)
	}

	if code, out, errOut := runDeskCmd("remove", "dk-1a2b3c4d"); code != 0 || strings.Count(out, "\n") != 1 || errOut != "" {
		t.Fatalf("remove: %d %q %q", code, out, errOut)
	}
	if f.method != http.MethodDelete || f.query != "id=dk-1a2b3c4d" {
		t.Fatalf("remove request: %s ?%s", f.method, f.query)
	}

	// The daemon's refusal is the one line the agent reads.
	f.refuse = "Put a file of this project on the desk."
	code, out, errOut = runDeskCmd("add", "/etc/hostname")
	if code != 1 || out != "" || strings.TrimSpace(errOut) != f.refuse {
		t.Fatalf("refusal: %d %q %q", code, out, errOut)
	}
}

func TestDeskUsageAndOldDaemons(t *testing.T) {
	f := &fakeDeskDaemon{features: []string{"goals"}}
	f.serve(t)
	// A daemon without the word is not asked for a desk.
	code, out, errOut := runDeskCmd()
	if code != 1 || out != "" || strings.Count(errOut, "\n") != 1 || f.path != "" {
		t.Fatalf("old daemon: %d %q %q (asked %q)", code, out, errOut, f.path)
	}

	f.features = []string{"desk"}
	for _, args := range [][]string{
		{"add"},
		{"add", "a", "b"},
		{"remove"},
		{"open", "x"},
		{"show", "x"},
		{"--nope"},
	} {
		if code, out, errOut := runDeskCmd(args...); code != 1 || out != "" || !strings.HasPrefix(errOut, "usage: repose-workspace desk") {
			t.Errorf("%v: %d %q %q", args, code, out, errOut)
		}
	}

	t.Setenv("REPOSE_THREAD_ID", "")
	if code, _, errOut := runDeskCmd(); code != 1 || strings.Count(errOut, "\n") != 1 || strings.HasPrefix(errOut, "usage") {
		t.Fatalf("no thread: %d %q", code, errOut)
	}

	// Nobody listens.
	t.Setenv("REPOSE_THREAD_ID", "thr-own")
	t.Setenv("REPOSE_WORKSPACE_ADDR", "127.0.0.1:1")
	if code, _, errOut := runDeskCmd(); code != 1 || strings.Count(errOut, "\n") != 1 {
		t.Fatalf("no daemon: %d %q", code, errOut)
	}
}
