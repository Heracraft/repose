package workspace

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readLoginTurnFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "agentlogin", "turns", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTurnLoginErrorCode(t *testing.T) {
	cases := []struct {
		name  string
		agent AgentKind
		res   cliRunResult
		want  string
	}{
		{"claude stream flag", AgentClaude, cliRunResult{ErrMsg: "anything", AuthFailed: true}, turnErrorCodeNotLoggedIn},
		{"claude text", AgentClaude, cliRunResult{ErrMsg: "Not logged in · Please run /login"}, turnErrorCodeNotLoggedIn},
		{"claude rate limit", AgentClaude, cliRunResult{ErrMsg: "API Error: 429 rate limit"}, ""},
		{"claude answered", AgentClaude, cliRunResult{AuthFailed: true}, ""},
		{"claude cancelled", AgentClaude, cliRunResult{ErrMsg: "Not logged in · Please run /login", Cancelled: true}, ""},
		{"codex 401", AgentCodex, cliRunResult{ErrMsg: "ERROR: unexpected status 401 Unauthorized: Missing bearer or basic authentication in header"}, turnErrorCodeNotLoggedIn},
		{"codex logged out, the real turn error", AgentCodex, cliRunResult{ErrMsg: strings.TrimSpace(readLoginTurnFixture(t, "codex-0.172-logged-out.txt"))}, turnErrorCodeNotLoggedIn},
		{"codex 500", AgentCodex, cliRunResult{ErrMsg: "unexpected status 500 Internal Server Error"}, ""},
		// A 401 that is not Codex's own missing login: a wrong key for a custom
		// provider, and an MCP server that refuses. Codex is logged in.
		{"codex custom provider key", AgentCodex, cliRunResult{ErrMsg: "unexpected status 401 Unauthorized: Incorrect API key provided: sk-xxxx, url: https://llm.example.com/v1/responses"}, ""},
		{"codex MCP server 401", AgentCodex, cliRunResult{ErrMsg: "MCP client for `linear` failed to start: handshake failed: 401 Unauthorized | stream disconnected before completion"}, ""},
		{"codex bare 401", AgentCodex, cliRunResult{ErrMsg: "401 Unauthorized"}, ""},
		{"agy not signed in", AgentAgy, cliRunResult{ErrMsg: acpNotSignedInMessage}, turnErrorCodeNotLoggedIn},
		{"agy other", AgentAgy, cliRunResult{ErrMsg: "agent command failed"}, ""},
		// The rule is per CLI: another agent's phrase means nothing.
		{"gemini with claude's text", AgentGemini, cliRunResult{ErrMsg: "Not logged in · Please run /login", AuthFailed: true}, ""},
		{"agy with codex's text", AgentAgy, cliRunResult{ErrMsg: "401 Unauthorized"}, ""},
	}
	for _, tc := range cases {
		if got := turnLoginErrorCode(tc.agent, tc.res); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, msg := range []string{"Authentication required", "user is not authenticated", "Please sign in first"} {
		if got := formatACPError("", &acpRPCError{Message: msg}); got != acpNotSignedInMessage {
			t.Errorf("formatACPError(%q) = %q", msg, got)
		}
	}
	if got := formatACPError("", &acpRPCError{Message: "model overloaded"}); got == acpNotSignedInMessage {
		t.Error("an unrelated ACP error reads as not signed in")
	}
}

// TestAgentLoginFailedTurnSetsTheOverride runs real turns of the fake Claude
// Code and the fake Codex through the runner: logged out, each ends with
// error_code not_logged_in and marks the agent; logged in again, the next
// turn answers and clears the mark.
func TestAgentLoginFailedTurnSetsTheOverride(t *testing.T) {
	tmuxBin := requireTmux(t)
	tools := t.TempDir()
	if err := os.Symlink(tmuxBin, filepath.Join(tools, "tmux")); err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("", "al")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	home := t.TempDir()
	t.Setenv("PATH", strings.Join([]string{fakeLoginBinDir(t), tools, "/usr/bin", "/bin"}, string(os.PathListSeparator)))
	t.Setenv("HOME", home)
	t.Setenv("TMUX_TMPDIR", sockDir)

	logs := &syncBuffer{}
	srv := NewServer(Config{
		HomeDir:              home,
		RepoRoot:             t.TempDir(),
		ThreadsDir:           t.TempDir(),
		AttachmentDir:        t.TempDir(),
		NoGuestdRelay:        true,
		AgentLoginTmuxSocket: "al-test-" + shortRandHex(5),
		Logger:               slog.New(slog.NewJSONHandler(logs, nil)),
	})
	t.Cleanup(srv.Close)
	local := srv.fleet.LocalSlug()
	ctx := context.Background()

	waitIdle := func(id string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			td, err := srv.runner.GetThread(ctx, local, id)
			if err == nil && td.Status != "working" && len(td.Turns) > 0 && !td.Turns[len(td.Turns)-1].Streaming {
				return td
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for thread %s", id)
		return ThreadDetail{}
	}
	login := func(agent AgentKind) AgentLoginEntry {
		return srv.agentLogins.entry(ctx, loginRecipeFor(agent), false)
	}

	for _, agent := range []AgentKind{AgentClaude, AgentCodex} {
		if e := login(agent); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceStatus {
			t.Fatalf("%s before any turn: %s from %s", agent, e.Login, e.LoginSource)
		}
		td, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Agent: agent, AccessMode: AccessFull, Prompt: "hello"})
		if err != nil {
			t.Fatalf("CreateThread(%s): %v", agent, err)
		}
		failed := waitIdle(td.ID)
		turn := failed.Turns[len(failed.Turns)-1]
		if failed.Status != "error" || turn.ErrorCode != turnErrorCodeNotLoggedIn || turn.Agent != agent {
			t.Fatalf("%s logged out: status %q error_code %q agent %q text %q", agent, failed.Status, turn.ErrorCode, turn.Agent, turn.AssistantMD)
		}
		if !strings.Contains(turn.AssistantMD, "Error: ") {
			t.Errorf("%s: the turn's text lost the CLI's message: %q", agent, turn.AssistantMD)
		}
		if e := login(agent); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
			t.Errorf("%s after the failed turn: %s from %s, want not_logged_in from turn", agent, e.Login, e.LoginSource)
		}
	}

	// Claude Code logs in outside Workspace (the fake's marker). Its status
	// command read not_logged_in after the failed turn, so once it reads
	// logged_in the mark from the turn ends, with no turn and no attempt.
	if err := os.MkdirAll(filepath.Join(home, ".fake-agent-login"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".fake-agent-login", "claude"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srv.agentLogins.forgetProbe(AgentClaude) // the status cache's 30 seconds pass
	if e := login(AgentClaude); e.Login != loginLoggedIn || e.LoginSource != loginSourceStatus {
		t.Fatalf("claude after a login elsewhere: %s from %s, want logged_in from status", e.Login, e.LoginSource)
	}
	td, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Agent: AgentClaude, AccessMode: AccessFull, Prompt: "hello again"})
	if err != nil {
		t.Fatal(err)
	}
	ok := waitIdle(td.ID)
	turn := ok.Turns[len(ok.Turns)-1]
	if ok.Status == "error" || turn.ErrorCode != "" || !strings.Contains(turn.AssistantMD, "You are logged in") {
		t.Fatalf("claude logged in: status %q error_code %q text %q", ok.Status, turn.ErrorCode, turn.AssistantMD)
	}
	if e := login(AgentClaude); e.Login != loginLoggedIn || e.LoginSource != loginSourceStatus {
		t.Errorf("claude after a turn that answered: %s from %s", e.Login, e.LoginSource)
	}
	// Codex's mark is its own.
	if e := login(AgentCodex); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
		t.Errorf("codex: %s from %s", e.Login, e.LoginSource)
	}
}

// TestAdoptCheckoutWhenACloneArrivesLate covers a machine made from the
// dashboard: the daemon starts in $HOME before guestd has cloned the
// repository, and the first thread after the clone must work in it.
func TestAdoptCheckoutWhenACloneArrivesLate(t *testing.T) {
	home := t.TempDir()
	checkout := filepath.Join(home, "project")
	newServer := func(root string, pinned bool) *Server {
		srv := NewServer(Config{
			HomeDir:        home,
			RepoRoot:       root,
			RepoRootPinned: pinned,
			ThreadsDir:     t.TempDir(),
			AttachmentDir:  t.TempDir(),
			NoGuestdRelay:  true,
		})
		t.Cleanup(srv.Close)
		return srv
	}
	ctx := context.Background()

	srv := newServer(home, false)
	if srv.checkoutFn != nil {
		t.Fatal("a test server asks the machine for its checkout; it would adopt the developer's own")
	}
	found := ""
	asks := 0
	srv.checkoutFn = func(context.Context) string { asks++; return found }
	events, unsub := srv.broker.Subscribe()
	defer unsub()

	if srv.adoptCheckout(ctx, true) || srv.repoRootPath() != home {
		t.Fatal("adopted a checkout that does not exist")
	}
	// Thread creation asks at most every few seconds.
	for i := 0; i < 5; i++ {
		srv.adoptCheckout(ctx, false)
	}
	if asks != 1 {
		t.Fatalf("%d asks in a burst, want the forced one alone", asks)
	}
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	found = checkout
	if !srv.adoptCheckout(ctx, true) {
		t.Fatal("did not adopt the checkout that appeared")
	}
	if got := srv.repoRootPath(); got != checkout {
		t.Fatalf("root %q, want the checkout", got)
	}
	if m, ok := srv.fleet.Get(srv.fleet.LocalSlug()); !ok || m.DefaultRepo != checkout {
		t.Fatalf("the machine's default repo is %q", m.DefaultRepo)
	}
	select {
	case ev := <-events:
		if ev.Type != "git.updated" {
			t.Errorf("event %s, want git.updated", ev.Type)
		}
	case <-time.After(time.Second):
		t.Error("no event after the adoption")
	}
	// Adopted once: a root that is a checkout never moves again.
	found = filepath.Join(home, "elsewhere")
	before := asks
	if srv.adoptCheckout(ctx, true) || asks != before || srv.repoRootPath() != checkout {
		t.Fatal("a root that is a checkout was asked for again")
	}

	// A root pinned by --repo stays, even when it is the home directory.
	pinned := newServer(home, true)
	pinned.checkoutFn = func(context.Context) string { return checkout }
	if pinned.adoptCheckout(ctx, true) || pinned.repoRootPath() != home {
		t.Fatal("a pinned root moved")
	}
}

// TestNoGuestdRelayKeepsOffTheHooksSocket covers a dev daemon beside the
// machine's own one (--isolate-dir): guestd holds one Workspace registration
// per machine, so the second daemon must send it nothing.
func TestNoGuestdRelayKeepsOffTheHooksSocket(t *testing.T) {
	srv := NewServer(Config{
		HomeDir:       t.TempDir(),
		RepoRoot:      t.TempDir(),
		ThreadsDir:    t.TempDir(),
		AttachmentDir: t.TempDir(),
		NoGuestdRelay: true,
	})
	t.Cleanup(srv.Close)
	if srv.hooksSocketPath != "" {
		t.Fatalf("hooks socket %q, want none", srv.hooksSocketPath)
	}
	ctx := context.Background()
	if srv.relayBridge.postToGuestd(ctx, "/relay/workspace/sync", map[string]any{}) {
		t.Error("a sync reached guestd")
	}
	if _, available, enabled := srv.fetchHooksRelayAgents(ctx); available || enabled {
		t.Error("the relay view asked guestd")
	}
	if _, _, ok := srv.postHooksRelaySend(ctx, RelaySendRequest{}); ok {
		t.Error("a relay send reached guestd")
	}
	// The default still talks to guestd.
	plain := NewServer(Config{HomeDir: t.TempDir(), RepoRoot: t.TempDir(), ThreadsDir: t.TempDir(), AttachmentDir: t.TempDir()})
	t.Cleanup(plain.Close)
	if plain.hooksSocketPath != defaultHooksSocketPath {
		t.Errorf("default hooks socket %q", plain.hooksSocketPath)
	}
}

// TestThreadKeepsItsDirectoryWhenACloneArrivesLate is the browser-only
// onboarding path: a person opens Workspace while the machine's clone still
// runs, starts a thread in $HOME and gets a reply, and then the daemon adopts
// the checkout. The thread recorded its directory when it was made
// (ThreadSummary.Worktree), so its next turn runs in $HOME again and resumes
// the same session; the CLIs keep sessions by working directory, and a
// resume from the checkout would find none. A thread made after the adoption
// starts in the checkout.
func TestThreadKeepsItsDirectoryWhenACloneArrivesLate(t *testing.T) {
	binDir := t.TempDir()
	logDir := t.TempDir()
	// Each fake writes one line per run: its directory, its arguments, and
	// the first line of its stdin (Claude Code takes the prompt there). Tabs
	// and newlines inside them become spaces.
	writeFake := func(name, stream string) {
		t.Helper()
		script := `#!/usr/bin/env bash
flat() { printf '%s' "$1" | tr '\n\t' '  '; }
first=""
if [ "$(basename "$0")" = claude ]; then IFS= read -r -t 5 first; fi
printf '%s\t%s\t%s\n' "$(pwd -P)" "$(flat "$*")" "$(flat "$first")" >> "` + filepath.Join(logDir, name+".log") + `"
` + stream
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFake("claude", `echo '{"type":"system","subtype":"init","session_id":"cl-sess-11"}'
echo '{"type":"assistant","message":{"id":"m1","type":"message","role":"assistant","content":[{"type":"text","text":"Claude ok."}]},"session_id":"cl-sess-11"}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"Claude ok.","session_id":"cl-sess-11"}'
`)
	writeFake("codex", `echo '{"type":"thread.started","thread_id":"cx-thread-42"}'
echo '{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Codex ok."}}'
echo '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}'
`)
	writeFake("agy", `echo '{"event":"init","conversation_id":"agy-conv-88"}'
echo '{"event":"step_update","step_update":{"conversation_id":"agy-conv-88","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"Agy ok."}}'
echo '{"event":"result","result":{"conversation_id":"agy-conv-88","status":"SUCCESS","response":"Agy ok."}}'
`)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	realPath := func(p string) string {
		t.Helper()
		out, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	home := realPath(t.TempDir())
	checkout := filepath.Join(home, "project")
	srv := NewServer(Config{
		HomeDir:       home,
		RepoRoot:      home,
		ThreadsDir:    t.TempDir(),
		AttachmentDir: t.TempDir(),
		NoGuestdRelay: true,
	})
	t.Cleanup(srv.Close)
	found := ""
	srv.checkoutFn = func(context.Context) string { return found }
	local := srv.fleet.LocalSlug()
	ctx := context.Background()

	waitIdle := func(id string) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			td, err := srv.runner.GetThread(ctx, local, id)
			if err == nil && td.Status != "working" && len(td.Turns) > 0 && !td.Turns[len(td.Turns)-1].Streaming {
				return td
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for thread %s", id)
		return ThreadDetail{}
	}
	// turnLine returns the directory and the arguments of the CLI run that
	// carried prompt. Title generation and model probes run the same binary
	// with other arguments.
	turnLine := func(agent AgentKind, prompt string) (dir, args string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(logDir, string(agent)+".log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if d, rest, ok := strings.Cut(line, "\t"); ok && strings.Contains(rest, prompt) && !strings.Contains(rest, titleGenInitialHeader) {
				dir, args = d, rest
			}
		}
		if dir == "" {
			t.Fatalf("%s: no CLI run carried %q:\n%s", agent, prompt, raw)
		}
		return dir, args
	}

	cases := []struct {
		agent   AgentKind
		session string
	}{
		{AgentClaude, "cl-sess-11"},
		{AgentCodex, "cx-thread-42"},
		{AgentAgy, "agy-conv-88"},
	}
	early := map[AgentKind]string{}
	for _, tc := range cases {
		td, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Agent: tc.agent, AccessMode: AccessFull, Prompt: "early-first-turn"})
		if err != nil {
			t.Fatalf("CreateThread(%s): %v", tc.agent, err)
		}
		done := waitIdle(td.ID)
		if done.Status == "error" {
			t.Fatalf("%s first turn: %q", tc.agent, done.Turns[0].AssistantMD)
		}
		if done.Worktree != home {
			t.Fatalf("%s: the thread recorded %q as its directory, want the home directory", tc.agent, done.Worktree)
		}
		if dir, args := turnLine(tc.agent, "early-first-turn"); dir != home || strings.Contains(args, tc.session) {
			t.Fatalf("%s first turn ran in %q with %q, want the home directory and no session", tc.agent, dir, args)
		}
		early[tc.agent] = td.ID
	}

	// The clone ends: the daemon adopts the checkout.
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	found = checkout
	if !srv.adoptCheckout(ctx, true) || srv.repoRootPath() != checkout {
		t.Fatalf("the checkout was not adopted; root is %q", srv.repoRootPath())
	}

	for _, tc := range cases {
		// The person's second message in the thread they already have.
		if _, err := srv.runner.SendMessage(ctx, local, early[tc.agent], SendMessageRequest{Text: "early-second-turn", Mode: "send"}); err != nil {
			t.Fatalf("%s second turn: %v", tc.agent, err)
		}
		done := waitIdle(early[tc.agent])
		if done.Status == "error" || len(done.Turns) != 2 {
			t.Fatalf("%s second turn: status %q, %d turns", tc.agent, done.Status, len(done.Turns))
		}
		if done.Worktree != home {
			t.Errorf("%s: the thread's directory moved to %q", tc.agent, done.Worktree)
		}
		dir, args := turnLine(tc.agent, "early-second-turn")
		if dir != home {
			t.Errorf("%s: the second turn ran in %q, want the home directory its first turn ran in", tc.agent, dir)
		}
		if !strings.Contains(args, tc.session) {
			t.Errorf("%s: the second turn did not resume session %s: %q", tc.agent, tc.session, args)
		}

		// A thread made after the adoption works in the checkout, from scratch.
		fresh, err := srv.runner.CreateThread(ctx, local, CreateThreadRequest{Agent: tc.agent, AccessMode: AccessFull, Prompt: "late-first-turn"})
		if err != nil {
			t.Fatalf("CreateThread(%s) after adoption: %v", tc.agent, err)
		}
		freshDone := waitIdle(fresh.ID)
		if freshDone.Worktree != checkout {
			t.Errorf("%s: a new thread recorded %q, want the checkout", tc.agent, freshDone.Worktree)
		}
		if dir, args := turnLine(tc.agent, "late-first-turn"); dir != checkout || strings.Contains(args, tc.session) {
			t.Errorf("%s: a new thread's first turn ran in %q with %q, want the checkout and no session", tc.agent, dir, args)
		}
	}
}
