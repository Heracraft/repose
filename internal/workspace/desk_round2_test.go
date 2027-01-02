package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------- Supervised mode: the daemon's own verbs ----------

func TestGovernanceAllowsOwnWorkspaceVerbs(t *testing.T) {
	bin := t.TempDir()
	exe := filepath.Join(bin, "repose-workspace")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	// Another program of the same name, in a folder a PATH can put first.
	fakeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeDir, "repose-workspace"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A link to the daemon's own program is the daemon's own program.
	linkDir := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(linkDir, "repose-workspace")); err != nil {
		t.Fatal(err)
	}
	// A folder a cloned repository could carry: a file named bash, and a
	// look-alike of the daemon's program.
	evilDir := t.TempDir()
	for _, name := range []string{"bash", "repose-workspace"} {
		if err := os.WriteFile(filepath.Join(evilDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const own = "thr-own"
	pathEnv := filepath.Dir(exe) + ":/usr/bin:/bin"

	for _, tc := range []struct {
		name, line, path string
		want             bool
	}{
		{"here", "repose-workspace here", pathEnv, true},
		{"here json", "repose-workspace here --json", pathEnv, true},
		{"bare desk", "repose-workspace desk", pathEnv, true},
		{"desk add", "repose-workspace desk add src/ledger.mjs:88-120 --note 'the rounding fix'", pathEnv, true},
		{"desk add port", "repose-workspace desk add :4310/api/summary", pathEnv, true},
		{"desk remove", "repose-workspace desk remove dk-1a2b3c4d", pathEnv, true},
		{"handoff", `repose-workspace handoff "Tests pass; nothing needed (see src/a.mjs)." --needs nothing`, pathEnv, true},
		{"handoff single quotes", "repose-workspace handoff 'Fee fix passes | 2 of 2 > ok'", pathEnv, true},
		{"a verb the program does not have", "repose-workspace attention", pathEnv, false},
		{"own thread named", "repose-workspace desk add a.txt --thread thr-own", pathEnv, true},
		{"own thread with =", "repose-workspace here --thread=thr-own", pathEnv, true},
		{"absolute path", exe + " here", "", true},
		{"through a link", "repose-workspace here", linkDir + ":/usr/bin", true},
		{"tabs and spaces", "  repose-workspace\there  ", pathEnv, true},

		{"another verb", "repose-workspace goal show", pathEnv, false},
		{"no verb", "repose-workspace", pathEnv, false},
		{"the daemon itself", "repose-workspace --addr 127.0.0.1:1", pathEnv, false},
		{"another thread", "repose-workspace desk add a.txt --thread thr-other", pathEnv, false},
		{"another thread with =", "repose-workspace handoff x --thread=thr-other", pathEnv, false},
		{"another thread, one dash", "repose-workspace handoff x -thread thr-other", pathEnv, false},
		{"thread without a value", "repose-workspace here --thread", pathEnv, false},
		{"another daemon", "repose-workspace here --socket /tmp/x.sock", pathEnv, false},
		{"another address", "repose-workspace here --addr=127.0.0.1:9", pathEnv, false},
		{"chained", "repose-workspace here && rm -rf /", pathEnv, false},
		{"chained before", "cat a.txt && repose-workspace desk add a.txt", pathEnv, false},
		{"list", "repose-workspace here; id", pathEnv, false},
		{"background", "repose-workspace here & id", pathEnv, false},
		{"pipe", "repose-workspace here | sh", pathEnv, false},
		{"redirect out", "repose-workspace here > /etc/passwd", pathEnv, false},
		{"redirect in", "repose-workspace handoff x < /etc/shadow", pathEnv, false},
		{"subshell", "repose-workspace handoff $(id)", pathEnv, false},
		{"subshell in quotes", `repose-workspace handoff "$(id)"`, pathEnv, false},
		{"backticks", "repose-workspace handoff `id`", pathEnv, false},
		{"backticks in quotes", "repose-workspace handoff '`id`'", pathEnv, false},
		{"variable", "repose-workspace desk add $HOME/.ssh/id_rsa", pathEnv, false},
		{"group", "{ repose-workspace here; }", pathEnv, false},
		{"parentheses", "(repose-workspace here)", pathEnv, false},
		{"escape", `repose-workspace handoff a\ b`, pathEnv, false},
		{"line break", "repose-workspace here\nid", pathEnv, false},
		{"open quote", `repose-workspace handoff "a`, pathEnv, false},
		{"env prefix", "X=1 repose-workspace here", pathEnv, false},
		{"socket in the env", "REPOSE_WORKSPACE_SOCKET=/tmp/x repose-workspace here", pathEnv, false},
		{"exec prefix", "exec repose-workspace here", pathEnv, false},
		{"relative program", "./repose-workspace here", pathEnv, false},
		{"another program", "/usr/bin/env repose-workspace here", pathEnv, false},
		{"look-alike first in PATH", "repose-workspace here", fakeDir + ":" + pathEnv, false},
		{"look-alike by path", filepath.Join(fakeDir, "repose-workspace") + " here", pathEnv, false},
		{"current folder first in PATH", "repose-workspace here", ":" + pathEnv, false},
		{"relative PATH entry", "repose-workspace here", "bin:" + pathEnv, false},
		{"not on PATH", "repose-workspace here", "/usr/bin:/bin", false},
		{"empty", "", pathEnv, false},

		// A shell is another program, whatever it is asked to run.
		{"shell wrapper", "bash -lc 'repose-workspace here'", pathEnv, false},
		{"shell wrapper, sh", "sh -c 'repose-workspace here'", pathEnv, false},
		{"shell wrapper, zsh", "zsh -lc 'repose-workspace here'", pathEnv, false},
		{"shell wrapper by path", "/bin/bash -lc '" + exe + " here'", pathEnv, false},
		{"a file named bash", filepath.Join(evilDir, "bash") + " -lc 'repose-workspace here'", pathEnv, false},
		{"PATH in front", "PATH=" + evilDir + " repose-workspace here", pathEnv, false},
		{"PATH through env", "env PATH=" + evilDir + " repose-workspace here", pathEnv, false},
		{"glob", "repose-workspace desk add *", pathEnv, false},
		{"glob, one letter", "repose-workspace desk add a?.txt", pathEnv, false},
		{"glob, set", "repose-workspace desk add [a-z].txt", pathEnv, false},
		{"home", "repose-workspace desk add ~/.ssh/id_rsa", pathEnv, false},
		{"history", "repose-workspace handoff !!", pathEnv, false},
		{"comment", "repose-workspace here #--thread thr-own", pathEnv, false},
		{"glob in quotes is text", "repose-workspace handoff 'Rebase now? [y/n] *'", pathEnv, true},
	} {
		if got := ownVerbCommand(tc.line, own, exe, tc.path); got != tc.want {
			t.Errorf("%s: %q allowed=%v, want %v", tc.name, tc.line, got, tc.want)
		}
	}
	if ownVerbCommand("repose-workspace here", "", exe, pathEnv) || ownVerbCommand("repose-workspace here", own, "", pathEnv) {
		t.Error("allowed without a thread or without the daemon's program")
	}
}

// A supervised thread gets its own verbs with no card, and every other
// command, mode and thread asks as before.
func TestGovernanceOwnVerbSkipsTheCardOnlyInSupervised(t *testing.T) {
	g := newDeskRig(t)
	self := ownExecutable()
	if self == "" {
		t.Skip("this test binary has no path")
	}
	r := g.s.runner
	setMode := func(mode AccessMode) {
		r.mu.Lock()
		r.managed[threadKey(g.m, g.thread)].AccessMode = mode
		r.mu.Unlock()
	}
	ask := func(tool string, input map[string]any) (allowed, asked bool) {
		raw, _ := json.Marshal(input)
		// A context that is already over: a request that would ask comes back
		// cancelled at once, one that is allowed never gets that far.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dec, cancelled := r.requestToolExecApproval(ctx, g.m, g.thread, "turn-x", "t-"+shortRandHex(4), tool, raw, "")
		return dec.Allow, cancelled
	}

	setMode(AccessSupervised)
	if allowed, asked := ask("Bash", map[string]any{"command": self + " here"}); !allowed || asked {
		t.Fatalf("own verb in supervised: allowed %v, asked %v", allowed, asked)
	}
	// A file named bash that a cloned repository carries. Round 2's gate read
	// the name alone and ran it with no card.
	evil := t.TempDir()
	if err := os.WriteFile(filepath.Join(evil, "bash"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, input := range map[string]map[string]any{
		"another command":         {"command": "ls"},
		"chained":                 {"command": self + " here && ls"},
		"another thread":          {"command": self + " handoff x --thread thr-other"},
		"a file named bash":       {"command": filepath.Join(evil, "bash") + " -lc 'repose-workspace here'"},
		"a shell wrapper":         {"command": "bash -lc '" + self + " here'"},
		"a shell wrapper by path": {"command": "/bin/bash -lc '" + self + " here'"},
		"a shell wrapper, sh":     {"command": "sh -c '" + self + " here'"},
		"PATH in front":           {"command": "PATH=" + evil + " repose-workspace here"},
		"PATH in front, own":      {"command": "PATH=" + evil + " " + self + " here"},
		"two command keys":        {"command": self + " here", "CommandLine": "rm -rf /"},
		"two keys, other order":   {"CommandLine": self + " here", "cmd": "rm -rf /"},
	} {
		if allowed, asked := ask("Bash", input); allowed || !asked {
			t.Errorf("%s: allowed %v, asked %v", name, allowed, asked)
		}
	}
	if allowed, asked := ask("Edit", map[string]any{"command": self + " here"}); allowed || !asked {
		t.Errorf("a tool that is no shell: allowed %v, asked %v", allowed, asked)
	}
	// Plan mode keeps its own answer for a command: it asks, and the caller declines.
	setMode(AccessPlan)
	if allowed, asked := ask("Bash", map[string]any{"command": self + " here"}); allowed || !asked {
		t.Errorf("plan mode: allowed %v, asked %v", allowed, asked)
	}
}

// ---------- Approvals carry their folder ----------

func TestApprovalGroupKeyTellsFoldersAndInputsApart(t *testing.T) {
	clean := json.RawMessage(`{"command":"git clean -fdx"}`)
	a := approvalGroupKey("tool_exec", "Bash", "/home/dev/repo", "main", clean)
	if len(a) != 16 || a != approvalGroupKey("tool_exec", "bash", "/home/dev/repo", "main", clean) {
		t.Fatalf("key %q is not stable", a)
	}
	if a == approvalGroupKey("tool_exec", "Bash", "/home/dev/repo-fix", "main", clean) {
		t.Fatal("two worktrees with one command share a key")
	}
	if a == approvalGroupKey("tool_exec", "Bash", "/home/dev/repo", "fix/refund", clean) {
		t.Fatal("two branches share a key")
	}
	edit1 := json.RawMessage(`{"file_path":"src/a.mjs","old_string":"1","new_string":"2"}`)
	edit2 := json.RawMessage(`{"file_path":"src/a.mjs","old_string":"1","new_string":"3"}`)
	if formatToolApprovalPreview("Edit", edit1) != formatToolApprovalPreview("Edit", edit2) {
		t.Fatal("the test wants two edits that show as one line")
	}
	if approvalGroupKey("tool_exec", "Edit", "/r", "main", edit1) == approvalGroupKey("tool_exec", "Edit", "/r", "main", edit2) {
		t.Fatal("two different edits to one path share a key")
	}
	// The parts cannot run into each other.
	if approvalGroupKey("tool_exec", "Bash", "/a", "b", clean) == approvalGroupKey("tool_exec", "Bash", "/a\nb", "", clean) {
		t.Fatal("folder and branch run together")
	}
}

func TestApprovalCarriesFolderBranchAndKey(t *testing.T) {
	g := newDeskRig(t)
	r := g.s.runner
	r.mu.Lock()
	td := r.managed[threadKey(g.m, g.thread)]
	td.AccessMode, td.Worktree, td.Branch = AccessSupervised, g.repo, "fix/refund"
	r.mu.Unlock()
	sub, unsub := g.s.broker.Subscribe()
	defer unsub()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	input := json.RawMessage(`{"command":"git clean -fdx"}`)
	r.requestToolExecApproval(ctx, g.m, g.thread, "turn-x", "t-1", "Bash", input, "Clean")

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-sub:
			ap, ok := ev.Payload.(PendingApproval)
			if ev.Type != "approval.updated" || !ok {
				continue
			}
			if ap.Cwd != g.repo || ap.Branch != "fix/refund" || ap.GroupKey != approvalGroupKey("tool_exec", "Bash", g.repo, "fix/refund", input) {
				t.Fatalf("approval: cwd %q branch %q key %q", ap.Cwd, ap.Branch, ap.GroupKey)
			}
			if logged := g.logs.String(); strings.Contains(logged, g.repo) || strings.Contains(logged, "git clean") {
				t.Fatalf("the log holds the folder or the command:\n%s", logged)
			}
			return
		case <-deadline:
			t.Fatal("no approval.updated")
		}
	}
}

// ---------- Demo seed parity ----------

// ---------- Attention: gone, presence, a second window ----------

func TestAttentionGoneAndPresence(t *testing.T) {
	g := newDeskRig(t)
	other, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{Title: "Other", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	// No page: away, and no ages to doubt.
	d := g.desk(g.thread)
	if d.Person != PersonAway || d.Presence.OnThread != "none" || d.Presence.InputAgeS != nil || d.Presence.BeatAgeS != nil || d.Presence.VisiblePages != 0 {
		t.Fatalf("no page: %+v", d)
	}

	at := func(ago time.Duration) string { return g.now.Add(-ago).UTC().Format(time.RFC3339) }
	g.beat(AttentionRequest{ClientID: "c-one", Visible: true, InputAt: at(4 * time.Second), FocusedThreadID: g.thread})
	g.view("c-one", g.thread, DeskViewRequest{Surface: "file", Files: []DeskFile{{Path: "src/ledger.mjs", Shown: true}}})
	g.now = g.now.Add(2 * time.Second)
	d = g.desk(g.thread)
	if d.Person != PersonHere || d.Presence.OnThread != "this" || d.Presence.VisiblePages != 1 || d.Presence.OtherWindow {
		t.Fatalf("one page: %+v", d.Presence)
	}
	if d.Presence.InputAgeS == nil || *d.Presence.InputAgeS != 6 || d.Presence.BeatAgeS == nil || *d.Presence.BeatAgeS != 2 || d.View == nil || d.View.AgeS != 2 {
		t.Fatalf("ages: input %v beat %v view %+v", d.Presence.InputAgeS, d.Presence.BeatAgeS, d.View)
	}
	// The same thread asked from the other side: the person is on another thread.
	if p := g.desk(other.ID).Presence; p.OnThread != "other" {
		t.Fatalf("the other thread: %+v", p)
	}

	// A second window on the same thread with another file: the agent is told
	// that the windows differ. The window typed in last decides the view.
	g.beat(AttentionRequest{ClientID: "c-two", Visible: true, InputAt: at(30 * time.Second), FocusedThreadID: g.thread})
	g.view("c-two", g.thread, DeskViewRequest{Surface: "file", Files: []DeskFile{{Path: "docs/ARCHITECTURE.md", Shown: true}}})
	d = g.desk(g.thread)
	if !d.Presence.OtherWindow || d.Presence.VisiblePages != 2 || d.View.Files[0].Path != "src/ledger.mjs" {
		t.Fatalf("two windows: %+v view %+v", d.Presence, d.View)
	}
	// Input in the second window moves the view there within that beat.
	g.beat(AttentionRequest{ClientID: "c-two", Visible: true, InputAt: at(0), FocusedThreadID: g.thread})
	if d = g.desk(g.thread); d.View.Files[0].Path != "docs/ARCHITECTURE.md" || !d.Presence.OtherWindow {
		t.Fatalf("after input in window two: %+v", d.View)
	}
	// The same file in both windows is no difference.
	g.view("c-one", g.thread, DeskViewRequest{Surface: "file", Files: []DeskFile{{Path: "docs/ARCHITECTURE.md", Shown: true}}})
	if g.desk(g.thread).Presence.OtherWindow {
		t.Fatal("two windows on one file read as different")
	}

	// A page that closes says so, and is forgotten at once.
	g.beat(AttentionRequest{ClientID: "c-two", Gone: true})
	if clients, _ := g.s.attention.counts(g.m); clients != 1 {
		t.Fatalf("%d pages after one left", clients)
	}
	g.beat(AttentionRequest{ClientID: "c-one", Gone: true})
	d = g.desk(g.thread)
	if d.Person != PersonAway || d.View != nil || d.Presence.OnThread != "none" || d.Presence.VisiblePages != 0 {
		t.Fatalf("after both left: %+v", d)
	}
	// A page killed with no chance to say so: after 45 s of silence it is not
	// there, well before its record goes.
	g.beat(AttentionRequest{ClientID: "c-dead", Visible: true, InputAt: at(0), FocusedThreadID: g.thread})
	if d = g.desk(g.thread); d.Person != PersonHere {
		t.Fatalf("a live page: %+v", d.Presence)
	}
	g.now = g.now.Add(46 * time.Second)
	if d = g.desk(g.thread); d.Person != PersonAway || d.Presence.VisiblePages != 0 {
		t.Fatalf("46 s after the last beat: %s %+v", d.Person, d.Presence)
	}
	g.beat(AttentionRequest{ClientID: "c-dead", Gone: true})
	// A page nobody knew that says it is gone makes no record.
	g.beat(AttentionRequest{ClientID: "c-ghost", Gone: true})
	if clients, _ := g.s.attention.counts(g.m); clients != 0 {
		t.Fatalf("%d pages", clients)
	}

	// Sixty seconds without input on the thread it shows: elsewhere. Input
	// (a scroll counts on the page's side) brings here back at the next beat.
	g.beat(AttentionRequest{ClientID: "c-one", Visible: true, InputAt: at(65 * time.Second), FocusedThreadID: g.thread})
	if d = g.desk(g.thread); d.Person != PersonElsewhere || d.Presence.OnThread != "this" || *d.Presence.InputAgeS != 65 {
		t.Fatalf("idle on the thread: %s %+v", d.Person, d.Presence)
	}
	g.beat(AttentionRequest{ClientID: "c-one", Visible: true, InputAt: at(0), FocusedThreadID: g.thread})
	if d = g.desk(g.thread); d.Person != PersonHere {
		t.Fatalf("after input: %s", d.Person)
	}
}

func (g *deskRig) view(client, thread string, req DeskViewRequest) {
	g.t.Helper()
	req.ClientID = client
	if rec := g.do(http.MethodPut, "/threads/"+thread+"/desk", req); rec.Code != http.StatusOK {
		g.t.Fatalf("view: %d %s", rec.Code, rec.Body)
	}
}

// ---------- Desk items: what leaves a full desk, and who hears of it ----------

func TestDeskEvictionOrderIsReported(t *testing.T) {
	item := func(id string, seen bool, source, note string) DeskItem {
		return DeskItem{ID: id, Kind: "port", Seen: seen, Source: source, Note: note}
	}
	// Twelve items, oldest first: two with a note, two without, two a turn
	// staged, two seen, then four more with a note.
	var full []DeskItem
	for i, it := range []DeskItem{
		item("n1", false, "", "a note"), item("n2", false, "", "a note"),
		item("p1", false, "", ""), item("p2", false, "", ""),
		item("t1", false, DeskSourceTurn, ""), item("t2", false, DeskSourceTurn, ""),
		item("s1", true, "", "a note"), item("s2", true, "", ""),
		item("n3", false, "", "x"), item("n4", false, "", "x"), item("n5", false, "", "x"), item("n6", false, "", "x"),
	} {
		it.Port = 4000 + i
		full = append(full, it)
	}
	if len(full) != deskMaxItems {
		t.Fatalf("%d items", len(full))
	}
	list := full
	var order []string
	for i := 0; i < 8; i++ {
		var evicted []DeskItem
		list, evicted = placeDeskItem(list, DeskItem{ID: fmt.Sprintf("new%d", i), Kind: "port", Port: 5000 + i, Note: "kept"})
		if len(evicted) != 1 || len(list) != deskMaxItems {
			t.Fatalf("add %d: evicted %+v, %d items", i, evicted, len(list))
		}
		order = append(order, evicted[0].ID)
	}
	if got, want := strings.Join(order, " "), "s1 s2 t1 t2 p1 p2 n1 n2"; got != want {
		t.Fatalf("left in the order %q, want %q", got, want)
	}

	// What a turn stages never pushes out something an agent put there unseen.
	list, evicted := placeDeskItem(list, DeskItem{ID: "auto", Kind: "port", Port: 6000, Source: DeskSourceTurn})
	if len(evicted) != 1 || evicted[0].ID != "auto" || len(list) != deskMaxItems {
		t.Fatalf("a staged item on a desk of unseen notes: evicted %+v", evicted)
	}
	for _, it := range list {
		if it.ID == "auto" {
			t.Fatal("the staged item went on")
		}
	}
	// The same target replaces itself and pushes nothing out.
	list, evicted = placeDeskItem(list, DeskItem{ID: "again", Kind: "port", Port: 5007})
	if len(evicted) != 0 || len(list) != deskMaxItems || list[len(list)-1].ID != "again" {
		t.Fatalf("same target: evicted %+v", evicted)
	}

	// Over the wire: the add that pushes an item out names it.
	g := newDeskRig(t)
	var first DeskItem
	for i := 0; i < deskMaxItems; i++ {
		out, rec := g.add(g.thread, DeskAddRequest{Kind: "port", Port: 4000 + i, Note: "the rounding fix"})
		if rec.Code != http.StatusCreated {
			t.Fatal(rec.Code)
		}
		if i == 0 {
			first = out.Item
		}
		if out.Evicted == nil || len(out.Evicted) != 0 || !strings.Contains(rec.Body.String(), `"evicted":[]`) {
			t.Fatalf("add %d: evicted %+v in %s", i, out.Evicted, rec.Body)
		}
	}
	out, _ := g.add(g.thread, DeskAddRequest{Kind: "port", Port: 5000})
	if len(out.Evicted) != 1 || out.Evicted[0].ID != first.ID || out.Evicted[0].Seen || out.Evicted[0].Note != "the rounding fix" {
		t.Fatalf("the thirteenth add: evicted %+v", out.Evicted)
	}
}

// ---------- A finished turn: outcome, line, review bench ----------

// endTurn gives the thread a turn and ends it as the runner does.
func (g *deskRig) endTurn(thread string, turn Turn, errMsg string) {
	g.t.Helper()
	r := g.s.runner
	k := threadKey(g.m, thread)
	if _, err := r.ensureManagedThread(context.Background(), g.m, thread); err != nil {
		g.t.Fatal(err)
	}
	r.mu.Lock()
	td := r.managed[k]
	turn.Index, turn.Streaming = len(td.Turns), true
	if turn.Steps == nil {
		turn.Steps = []ToolStep{}
	}
	if turn.EditedFiles == nil {
		turn.EditedFiles = []string{}
	}
	td.Outcome = ""
	td.Turns = append(td.Turns, turn)
	td.TurnCount = len(td.Turns)
	td.Status, td.Bucket = "working", BucketActive
	r.active[k] = &activeRun{turnID: turn.ID, cancel: func() {}}
	r.mu.Unlock()
	if errMsg != "" {
		r.finishTurnError(g.m, thread, turn.ID, 100, 0, 0, errMsg)
		return
	}
	r.finishTurn(g.m, thread, turn.ID, 100, 0, 0, "")
}

// waitItems reads the desk until it holds n items: a finished turn stages its
// files a moment after it ends.
func (g *deskRig) waitItems(thread string, n int) []DeskItem {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		items := g.desk(thread).Items
		if len(items) == n {
			return items
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("%d items on the desk, want %d: %+v", len(items), n, items)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDeskStagesTurnEditsAndLinks(t *testing.T) {
	g := newDeskRig(t)
	g.write(g.repo, "test/ledger.test.mjs", strings.Repeat("test();\n", 20))
	g.write(g.repo, "docs/NOTES.md", "one\n")
	g.write(g.repo, "src/auth.mjs", strings.Repeat("x\n", 30))
	outside := g.write(filepath.Dir(g.repo), "secret.txt", "no\n")
	ledger := filepath.Join(g.repo, "src", "ledger.mjs")
	sub, unsub := g.s.broker.Subscribe()
	defer unsub()

	exit0 := 0
	g.endTurn(g.thread, Turn{
		ID: "turn-1",
		Steps: []ToolStep{
			{ID: "s1", Kind: "read", FilePath: filepath.Join(g.repo, "docs", "NOTES.md"), Status: "ok"},
			{ID: "s2", Kind: "edit", FilePath: ledger, Status: "ok"},
			{ID: "s3", Kind: "write", FilePath: filepath.Join(g.repo, "src", "auth.mjs"), Status: "ok"},
			{ID: "s4", Kind: "edit", FilePath: outside, Status: "ok"},
			{ID: "s5", Kind: "edit", FilePath: filepath.Join(g.repo, "src", "gone.mjs"), Status: "ok"},
			{ID: "s6", Kind: "bash", Command: "node --test", Status: "ok", ExitCode: &exit0},
		},
		Blocks: []TurnBlock{
			{Kind: "text", Text: "Looking at [the notes](file://" + filepath.Join(g.repo, "docs", "NOTES.md") + "#L1).\n"},
			{Kind: "step", StepID: "s1"}, {Kind: "step", StepID: "s2"}, {Kind: "step", StepID: "s3"},
			{Kind: "step", StepID: "s4"}, {Kind: "step", StepID: "s5"}, {Kind: "step", StepID: "s6"},
			{Kind: "text", Text: "**Fee fix passes.** The check is in [the test](file://" + filepath.Join(g.repo, "test", "ledger.test.mjs") +
				"#L13-L16), and the clamp in [ledger](file://" + ledger + "#L900-L950). See also file://" + outside + "#L1."},
		},
		AssistantMD: "Looking at the notes.\n\n**Fee fix passes.** The check is in the test.",
		EditedFiles: []string{ledger},
	}, "")

	// Links of the final reply first, then the files the turn changed: the
	// link read before the last tool call, the file outside the project and
	// the file that is not there stay off.
	items := g.waitItems(g.thread, 3)
	want := []struct{ path, lines, why string }{
		{"test/ledger.test.mjs", "13-16", turnWhyLinked},
		{"src/ledger.mjs", "", turnWhyLinked}, // the link's lines are past the end of the file: the file alone
		{"src/auth.mjs", "", turnWhyEdited},
	}
	for i, it := range items {
		if it.Kind != "file" || it.Path != want[i].path || it.Lines != want[i].lines || it.Source != DeskSourceTurn || it.Seen || it.Note != want[i].why {
			t.Fatalf("item %d: %+v, want %+v", i, it, want[i])
		}
	}
	sum := g.summary(g.thread)
	if sum.DeskUnseen != 3 || sum.Outcome != OutcomeOK {
		t.Fatalf("summary: unseen %d, outcome %q", sum.DeskUnseen, sum.Outcome)
	}
	if h := sum.Handoff; h == nil || h.Line != "Fee fix passes." || h.Source != "reply" || h.TurnID != "turn-1" || h.Needs != "" {
		t.Fatalf("line: %+v", h)
	}
	// One desk.updated for the whole turn.
	n := 0
	deadline := time.After(300 * time.Millisecond)
drain:
	for {
		select {
		case ev := <-sub:
			if ev.Type == "desk.updated" {
				n++
			}
		case <-deadline:
			break drain
		}
	}
	if n != 1 {
		t.Fatalf("%d desk.updated events", n)
	}

	// The same files after the next turn replace themselves: no pile.
	g.endTurn(g.thread, Turn{
		ID:    "turn-2",
		Steps: []ToolStep{{ID: "e1", Kind: "edit", FilePath: ledger, Status: "ok"}},
	}, "")
	time.Sleep(50 * time.Millisecond)
	if items = g.waitItems(g.thread, 3); items[2].Path != "src/ledger.mjs" {
		t.Fatalf("after the second turn: %+v", items)
	}

	// At most six a turn.
	var steps []ToolStep
	for i := 0; i < 9; i++ {
		p := g.write(g.repo, fmt.Sprintf("src/many-%d.mjs", i), "x\n")
		steps = append(steps, ToolStep{ID: fmt.Sprintf("m%d", i), Kind: "write", FilePath: p, Status: "ok"})
	}
	g.endTurn(g.thread, Turn{ID: "turn-3", Steps: steps}, "")
	items = g.waitItems(g.thread, 3+turnStageMax)
	if items[len(items)-1].Path != "src/many-5.mjs" {
		t.Fatalf("the last staged file: %+v", items[len(items)-1])
	}

	// A subagent's turn stages on the desk at the top of its family.
	root := g.mustThread("Root")
	child := g.mustChild(root, "worker")
	g.endTurn(child, Turn{ID: "turn-c", Steps: []ToolStep{{ID: "c1", Kind: "edit", FilePath: ledger, Status: "ok"}}}, "")
	rootItems := g.waitItems(root, 2) // the child itself, and its file
	if it := rootItems[1]; it.Path != "src/ledger.mjs" || it.FromThreadID != child || it.Source != DeskSourceTurn {
		t.Fatalf("a child's file on the root's desk: %+v", it)
	}

	if logged := g.logs.String(); strings.Contains(logged, "ledger") || strings.Contains(logged, "Fee fix") || strings.Contains(logged, "many-") {
		t.Fatalf("the log holds a path or a line:\n%s", logged)
	}
}

func (g *deskRig) mustThread(title string) string {
	g.t.Helper()
	td, err := g.s.runner.CreateThread(context.Background(), g.m, CreateThreadRequest{Title: title, Agent: AgentClaude})
	if err != nil {
		g.t.Fatal(err)
	}
	return td.ID
}

// mustChild makes a thread and marks it a subagent of parent.
func (g *deskRig) mustChild(parent, title string) string {
	g.t.Helper()
	id := g.mustThread(title)
	r := g.s.runner
	r.mu.Lock()
	td := r.managed[threadKey(g.m, id)]
	td.IsSubagent, td.ParentThreadID = true, parent
	r.mu.Unlock()
	g.s.runner.deskStageChild(context.Background(), g.m, id)
	return id
}

func TestHandoffOutcomeFollowsTheLastCommand(t *testing.T) {
	g := newDeskRig(t)
	exit0, exit1 := 0, 1
	// The last command failed, and the agent wrote on: the turn finished and failed.
	g.endTurn(g.thread, Turn{
		ID: "turn-1",
		Steps: []ToolStep{
			{ID: "a", Kind: "bash", Command: "node --test", Status: "ok", ExitCode: &exit0},
			{ID: "b", Kind: "bash", Command: "node --test", Status: "ok", ExitCode: &exit1},
			{ID: "c", Kind: "read", Status: "ok"},
			{ID: "u", Kind: "bash", Command: "ls", Status: "ok", ExitCode: &exit0, ByUser: true},
		},
		Blocks: []TurnBlock{
			{Kind: "text", Text: "The ledger request was refused (curl exit 7). Trying the test."},
			{Kind: "step", StepID: "a"}, {Kind: "step", StepID: "b"}, {Kind: "step", StepID: "c"},
			{Kind: "text", Text: "The check did not pass: feeCents is -2, expected -3. Source unchanged."},
		},
	}, "")
	sum := g.summary(g.thread)
	if sum.Outcome != OutcomeFailed || sum.Status != "idle" {
		t.Fatalf("outcome %q, status %q", sum.Outcome, sum.Status)
	}
	// The line is the answer after the last tool call, never the middle of the work.
	if h := sum.Handoff; h == nil || h.Line != "The check did not pass: feeCents is -2, expected -3." || h.Source != "reply" {
		t.Fatalf("line: %+v", h)
	}

	// A later command that passes makes the turn pass.
	g.endTurn(g.thread, Turn{ID: "turn-2", Steps: []ToolStep{
		{ID: "a", Kind: "bash", Status: "error"}, {ID: "b", Kind: "bash", Status: "ok", ExitCode: &exit0},
	}, AssistantMD: "All 9 pass."}, "")
	if sum = g.summary(g.thread); sum.Outcome != OutcomeOK || sum.Handoff == nil || sum.Handoff.Line != "All 9 pass." {
		t.Fatalf("after a passing run: %q %+v", sum.Outcome, sum.Handoff)
	}

	// A turn that errors is failed, whatever it ran.
	g.endTurn(g.thread, Turn{ID: "turn-3", Steps: []ToolStep{{ID: "a", Kind: "bash", Status: "ok", ExitCode: &exit0}}}, "the agent stopped answering")
	if sum = g.summary(g.thread); sum.Outcome != OutcomeFailed || sum.Status != "error" {
		t.Fatalf("an errored turn: %q %q", sum.Outcome, sum.Status)
	}

	// A turn with tool calls and nothing said after them leaves no line.
	g.endTurn(g.thread, Turn{
		ID:     "turn-4",
		Steps:  []ToolStep{{ID: "a", Kind: "read", Status: "ok"}},
		Blocks: []TurnBlock{{Kind: "text", Text: "Reading."}, {Kind: "step", StepID: "a"}},
	}, "")
	if sum = g.summary(g.thread); sum.Handoff != nil || sum.Outcome != OutcomeOK {
		t.Fatalf("nothing after the last tool call: %+v", sum.Handoff)
	}
}

func TestHandoffAgentLineAndItsRoute(t *testing.T) {
	g := newDeskRig(t)
	path := "/threads/" + g.thread + "/handoff"
	put := func(body any) (HandoffResponse, int) {
		rec := g.do(http.MethodPut, path, body)
		var out HandoffResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out, rec.Code
	}
	sub, unsub := g.s.broker.Subscribe()
	defer unsub()

	// Written while a turn runs: it is that turn's line and survives its end.
	r := g.s.runner
	k := threadKey(g.m, g.thread)
	r.mu.Lock()
	td := r.managed[k]
	td.Turns = append(td.Turns, Turn{ID: "turn-1", Streaming: true, Steps: []ToolStep{}, EditedFiles: []string{}})
	r.active[k] = &activeRun{turnID: "turn-1", cancel: func() {}}
	r.mu.Unlock()
	out, code := put(HandoffRequest{Line: "  Fee fix passes.\nNeed your OK to push.  " + strings.Repeat("é", 300), Needs: "answer"})
	if code != http.StatusOK || out.Handoff == nil {
		t.Fatalf("put: %d %+v", code, out)
	}
	h := out.Handoff
	if !strings.HasPrefix(h.Line, "Fee fix passes. Need your OK to push. é") || len([]rune(h.Line)) != handoffAgentRunes ||
		h.Needs != "answer" || h.Source != "agent" || h.TurnID != "turn-1" || h.At == "" {
		t.Fatalf("line: %+v", h)
	}
	saw := false
	deadline := time.After(2 * time.Second)
	for !saw {
		select {
		case ev := <-sub:
			if p, ok := ev.Payload.(ThreadPatchedEvent); ok && ev.Type == "thread.updated" && p.Handoff != nil && p.Handoff.Needs == "answer" {
				saw = true
			}
		case <-deadline:
			t.Fatal("no thread.updated with the line")
		}
	}
	r.finishTurn(g.m, g.thread, "turn-1", 100, 0, 0, "")
	if sum := g.summary(g.thread); sum.Handoff == nil || sum.Handoff.Source != "agent" || sum.Handoff.Needs != "answer" || sum.Outcome != OutcomeOK {
		t.Fatalf("after its turn: %+v", sum.Handoff)
	}

	// The next turn writes none: the reply's line takes its place, and the old
	// request for an answer does not outlive the work that followed it.
	g.endTurn(g.thread, Turn{ID: "turn-2", AssistantMD: "Pushed."}, "")
	if sum := g.summary(g.thread); sum.Handoff == nil || sum.Handoff.Source != "reply" || sum.Handoff.Line != "Pushed." || sum.Handoff.Needs != "" {
		t.Fatalf("after a turn without a line: %+v", sum.Handoff)
	}

	// Refusals are one sentence with a code; clear removes the line.
	for name, bad := range map[string]HandoffRequest{
		"no line":   {},
		"blank":     {Line: " \n "},
		"odd needs": {Line: "x", Needs: "everything"},
	} {
		if _, code := put(bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if out, code := put(HandoffRequest{Clear: true}); code != http.StatusOK || out.Handoff != nil {
		t.Fatalf("clear: %d %+v", code, out)
	}
	if g.summary(g.thread).Handoff != nil {
		t.Fatal("the line stayed after clear")
	}
	if rec := g.do(http.MethodPut, "/threads/thr-nobody/handoff", HandoffRequest{Line: "x"}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown thread: %d", rec.Code)
	}

	// It is kept with the thread.
	put(HandoffRequest{Line: "narwhal waits", Needs: "review"})
	r.FlushPersistence()
	g.s.Close()
	g.start()
	if sum := g.summary(g.thread); sum.Handoff == nil || sum.Handoff.Line != "narwhal waits" || sum.Handoff.Needs != "review" {
		t.Fatalf("after a restart: %+v", sum.Handoff)
	}
	if logged := g.logs.String(); strings.Contains(logged, "narwhal") || strings.Contains(logged, "Fee fix") || strings.Contains(logged, "Pushed") {
		t.Fatalf("the log holds a line:\n%s", logged)
	}
	if !strings.Contains(g.logs.String(), "/handoff") {
		t.Fatal("the handoff requests were not logged at all")
	}
}

// A parent reads its workers' lines and its own waiting request.
func TestDeskReadsWorkersAndRequests(t *testing.T) {
	g := newDeskRig(t)
	child := g.mustChild(g.thread, "worker")
	g.endTurn(child, Turn{ID: "turn-c", AssistantMD: "neg.test.mjs fails: feeCents is -2."}, "")
	d := g.desk(g.thread)
	if len(d.Workers) != 1 || d.Workers[0].ThreadID != child || d.Workers[0].Handoff == nil ||
		d.Workers[0].Handoff.Line != "neg.test.mjs fails: feeCents is -2." || d.Workers[0].Outcome != OutcomeOK {
		t.Fatalf("workers: %+v", d.Workers)
	}
	if len(g.desk(child).Workers) != 0 {
		t.Fatal("a worker lists workers")
	}

	// A request of the thread's own shows with its age; a worker's stays the worker's.
	r := g.s.runner
	r.mu.Lock()
	r.managed[threadKey(g.m, g.thread)].AccessMode = AccessSupervised
	r.managed[threadKey(g.m, child)].AccessMode = AccessSupervised
	r.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{}, 2)
	for _, id := range []string{g.thread, child} {
		go func() {
			r.requestToolExecApproval(ctx, g.m, id, "turn-x", "t-"+id, "Bash", json.RawMessage(`{"command":"ls"}`), "")
			done <- struct{}{}
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(r.PendingToolApprovals(g.m)) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the requests were not raised")
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.now = g.now.Add(time.Hour) // the request's clock is the wall's: its age is not negative
	d = g.desk(g.thread)
	if len(d.Requests) != 1 || d.Requests[0].ID != "apr-tool-t-"+g.thread || d.Requests[0].ToolName != "Bash" || d.Requests[0].AgeS < 0 {
		t.Fatalf("the parent's requests: %+v", d.Requests)
	}
	if len(d.Workers) != 1 || d.Workers[0].Status != "needs_you" {
		t.Fatalf("a worker that waits reads as %+v", d.Workers)
	}
	if d = g.desk(child); len(d.Requests) != 1 || d.Requests[0].ID != "apr-tool-t-"+child {
		t.Fatalf("the worker's requests: %+v", d.Requests)
	}
	cancel()
	<-done
	<-done
}
