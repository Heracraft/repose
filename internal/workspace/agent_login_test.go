package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// loginRig is one agentLoginManager over the fake CLIs in
// testdata/agentlogin/cli, real tmux on a socket of its own, a temp HOME, and
// everything the manager could leak into: its log, its events.
type loginRig struct {
	t       *testing.T
	m       *agentLoginManager
	home    string
	sockDir string
	socket  string
	env     []string
	logs    *syncBuffer
	broker  *EventBroker

	evMu   sync.Mutex
	events []WorkspaceEvent
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// requireTmux fails the test when tmux is missing. It never skips: a skipped
// test here once read as a pass.
func requireTmux(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatalf("agent login tests need tmux on PATH: %v", err)
	}
	return bin
}

func fakeLoginBinDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "agentlogin", "cli"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func fastLoginTimings() agentLoginTimings {
	return agentLoginTimings{
		startPoll:     40 * time.Millisecond,
		livePoll:      80 * time.Millisecond,
		urlTimeout:    4 * time.Second,
		lifetime:      30 * time.Second,
		verifyWindow:  3 * time.Second,
		statusTimeout: 2 * time.Second,
		statusEvery:   150 * time.Millisecond,
		awaitStatus:   200 * time.Millisecond,
		signedInAfter: 400 * time.Millisecond,
		keepTerminal:  time.Minute,
		probeTTL:      30 * time.Second,
		rateWindow:    10 * time.Minute,
		rateMax:       6,
		startWait:     6 * time.Second,
		reapGrace:     time.Second,
	}
}

// newLoginRig builds a manager whose PATH holds the fake CLIs, tmux and the
// system tools, and nothing else: the real agent CLIs of the machine the test
// runs on are out of reach.
func newLoginRig(t *testing.T, extraEnv ...string) *loginRig {
	t.Helper()
	tmuxBin := requireTmux(t)
	home := t.TempDir()
	tools := t.TempDir()
	if err := os.Symlink(tmuxBin, filepath.Join(tools, "tmux")); err != nil {
		t.Fatal(err)
	}
	// tmux keeps its socket under TMUX_TMPDIR. A short directory of the test's
	// own stays under the socket path limit and leaves nothing in /tmp/tmux-*.
	sockDir, err := os.MkdirTemp("", "al")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	env := []string{
		"TMUX_TMPDIR=" + sockDir,
		"PATH=" + strings.Join([]string{fakeLoginBinDir(t), tools, "/usr/bin", "/bin"}, string(os.PathListSeparator)),
		"HOME=" + home,
		"LANG=C.UTF-8",
		"TERM=xterm-256color",
		"REPOSE=1",
		"BROWSER=" + filepath.Join(home, "browser-must-not-run"),
	}
	env = append(env, extraEnv...)
	rig := &loginRig{
		t:       t,
		home:    home,
		sockDir: sockDir,
		socket:  "al-test-" + shortRandHex(5),
		env:     env,
		logs:    &syncBuffer{},
		broker:  NewEventBroker(),
	}
	ch, unsub := rig.broker.Subscribe()
	collected := make(chan struct{})
	go func() {
		defer close(collected)
		for ev := range ch {
			rig.evMu.Lock()
			rig.events = append(rig.events, ev)
			rig.evMu.Unlock()
		}
	}()
	rig.m = newAgentLoginManager(agentLoginConfig{
		log:         slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		broker:      rig.broker,
		machine:     "test-machine",
		home:        home,
		tmuxSocket:  rig.socket,
		env:         env,
		tmuxInTests: true,
	})
	rig.m.t = fastLoginTimings()
	t.Cleanup(func() {
		rig.m.Close()
		rig.tmux("kill-server")
		unsub()
		<-collected
	})
	return rig
}

// tmux runs a tmux command on the rig's own socket and returns its output.
func (r *loginRig) tmux(args ...string) string {
	full := append([]string{"-L", r.socket, "-f", "/dev/null"}, args...)
	cmd := exec.Command("tmux", full...)
	cmd.Env = r.env
	out, _ := cmd.CombinedOutput()
	return string(out)
}

func (r *loginRig) eventsJSON() string {
	r.evMu.Lock()
	defer r.evMu.Unlock()
	raw, err := json.Marshal(r.events)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

// waitEvents polls until the collected events hold every want. finish
// publishes after it has killed the pane, a moment after the state reads done.
func (r *loginRig) waitEvents(want ...string) string {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		events := r.eventsJSON()
		missing := ""
		for _, w := range want {
			if !strings.Contains(events, w) {
				missing = w
				break
			}
		}
		if missing == "" {
			return events
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("events lack %s\n%s", missing, events)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *loginRig) start(agent AgentKind) AgentLoginEntry {
	r.t.Helper()
	e, joined, lerr := r.m.Start(context.Background(), agent, "")
	if lerr != nil {
		r.t.Fatalf("start %s: %s (%d)", agent, lerr.code, lerr.status)
	}
	if joined {
		r.t.Fatalf("start %s joined an attempt, want a new one", agent)
	}
	return e
}

func (r *loginRig) get(agent AgentKind) AgentLoginEntry {
	return r.m.entry(context.Background(), loginRecipeFor(agent), true)
}

// waitState polls until the agent's attempt reaches one of want, and fails
// with the state it stopped in.
func (r *loginRig) waitState(agent AgentKind, within time.Duration, want ...string) AgentLoginEntry {
	r.t.Helper()
	deadline := time.Now().Add(within)
	var last AgentLoginEntry
	for {
		last = r.get(agent)
		if last.Attempt != nil {
			for _, w := range want {
				if last.Attempt.State == w {
					return last
				}
			}
		}
		if time.Now().After(deadline) {
			state, code := "(no attempt)", ""
			if last.Attempt != nil {
				state, code = last.Attempt.State, last.Attempt.ErrorCode
			}
			r.t.Fatalf("%s attempt is %s %q after %s, want one of %v", agent, state, code, within, want)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// waitChange polls the agent's attempt until ok says so.
func (r *loginRig) waitChange(agent AgentKind, within time.Duration, ok func(*AgentLoginAttempt) bool) AgentLoginEntry {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		e := r.get(agent)
		if e.Attempt != nil && ok(e.Attempt) {
			return e
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s attempt did not change within %s: %+v", agent, within, e.Attempt)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func (r *loginRig) code(agent AgentKind, attemptID, code string) (AgentLoginEntry, *agentLoginError) {
	return r.m.DeliverCode(context.Background(), agent, attemptID, hideText(code))
}

func (r *loginRig) noSessionLeft(agent AgentKind) {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for r.m.tmux.hasSession(agent) {
		if time.Now().After(deadline) {
			r.t.Fatalf("tmux session for %s is still there after the attempt ended", agent)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func wantAttempt(t *testing.T, e AgentLoginEntry, state, errorCode string) {
	t.Helper()
	if e.Attempt == nil {
		t.Fatalf("no attempt, want %s %q", state, errorCode)
	}
	if e.Attempt.State != state || e.Attempt.ErrorCode != errorCode {
		t.Fatalf("attempt is %s %q, want %s %q", e.Attempt.State, e.Attempt.ErrorCode, state, errorCode)
	}
}

func TestAgentLoginListFreshHome(t *testing.T) {
	rig := newLoginRig(t)
	entries := rig.m.List(context.Background())
	got := map[AgentKind]AgentLoginEntry{}
	for _, e := range entries {
		got[e.Agent] = e
	}
	if len(entries) != 6 {
		t.Fatalf("list has %d agents, want 6", len(entries))
	}
	for _, agent := range []AgentKind{AgentClaude, AgentCodex, AgentAgy} {
		e := got[agent]
		if !e.Installed || e.Login != loginNotLoggedIn || e.LoginSource != loginSourceStatus || e.CheckedAt == "" || e.Attempt != nil {
			t.Errorf("%s: %+v, want installed, not_logged_in from status, no attempt", agent, e)
		}
		if len(e.Methods) == 0 || e.SecretNames != nil {
			t.Errorf("%s: methods %v secret names %v", agent, e.Methods, e.SecretNames)
		}
	}
	if got[AgentClaude].Flow != loginFlowPasteCode || got[AgentCodex].Flow != loginFlowDeviceCode || got[AgentAgy].Flow != loginFlowPasteCode {
		t.Errorf("flows: %s %s %s", got[AgentClaude].Flow, got[AgentCodex].Flow, got[AgentAgy].Flow)
	}
	for _, agent := range []AgentKind{AgentGemini, AgentOpenCode, AgentPi} {
		e := got[agent]
		if e.Flow != loginFlowSecret || e.Login != loginUnknown || e.SecretNames == nil || e.Methods != nil || e.LoginSource != "" {
			t.Errorf("%s: %+v, want flow secret, login unknown", agent, e)
		}
	}
	if names := *got[AgentGemini].SecretNames; len(names) != 1 || names[0] != "GEMINI_API_KEY" {
		t.Errorf("gemini secret names %v", names)
	}
	raw, err := json.Marshal(got[AgentOpenCode])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"secret_names":[]`) || !strings.Contains(string(raw), `"attempt":null`) {
		t.Errorf("opencode entry JSON %s, want an empty secret_names list and a null attempt", raw)
	}
}

func TestAgentLoginClaudePasteCodeReachesDone(t *testing.T) {
	rig := newLoginRig(t)
	e := rig.start(AgentClaude)
	wantAttempt(t, e, attemptAwaitingUser, "")
	if !e.Attempt.NeedsCode || !strings.HasPrefix(e.Attempt.URL, "https://claude.ai/oauth/authorize?") || e.Attempt.DeviceCode != "" {
		t.Fatalf("awaiting attempt %+v, want a claude.ai URL and needs_code", e.Attempt)
	}
	if got := strings.TrimSpace(rig.tmux("show-environment", "-t", loginSessionName(AgentClaude), "BROWSER")); got != "BROWSER=/bin/true" {
		t.Fatalf("pane BROWSER is %q, want BROWSER=/bin/true", got)
	}
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	done := rig.waitState(AgentClaude, 8*time.Second, attemptDone, attemptFailed)
	wantAttempt(t, done, attemptDone, "")
	if done.Login != loginLoggedIn || done.Attempt.URL != "" {
		t.Fatalf("after done: login %s url %q", done.Login, done.Attempt.URL)
	}
	rig.noSessionLeft(AgentClaude)
	if _, err := os.Stat(filepath.Join(rig.home, "browser-must-not-run")); err == nil {
		t.Fatal("the pane ran the daemon's BROWSER")
	}
}

func TestAgentLoginClaudeUnknownSuccessTextAndLiveCLIStillDone(t *testing.T) {
	t.Parallel()
	// The fake prints made-up text after a good code and stays alive: no real
	// success screen is known, so done must come from the status command.
	rig := newLoginRig(t, "FAKE_LOGIN_AFTER_CODE=stay")
	e := rig.start(AgentClaude)
	wantAttempt(t, e, attemptAwaitingUser, "")
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	wantAttempt(t, rig.waitState(AgentClaude, 8*time.Second, attemptDone, attemptFailed), attemptDone, "")
	rig.noSessionLeft(AgentClaude)
}

func TestAgentLoginClaudeServerRefusal(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentClaude)
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "wrong#code"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	failed := rig.waitState(AgentClaude, 8*time.Second, attemptDone, attemptFailed)
	wantAttempt(t, failed, attemptFailed, loginErrCodeRejected)
	if failed.Login != loginNotLoggedIn {
		t.Fatalf("login after a refusal is %s", failed.Login)
	}
	rig.noSessionLeft(AgentClaude)
}

func TestAgentLoginClaudeIncompleteCodeAsksAgain(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentClaude)
	firstURL := e.Attempt.URL
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "cut-off-code"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	deadline := time.Now().Add(6 * time.Second)
	var again AgentLoginEntry
	for {
		again = rig.get(AgentClaude)
		if again.Attempt.State == attemptAwaitingUser && again.Attempt.LastError != "" {
			break
		}
		if time.Now().After(deadline) || !isLiveAttemptState(again.Attempt.State) {
			t.Fatalf("attempt is %s %q last_error %q, want awaiting_user with code_incomplete", again.Attempt.State, again.Attempt.ErrorCode, again.Attempt.LastError)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if again.Attempt.LastError != loginLastErrCodeIncomplete || !again.Attempt.NeedsCode || again.Attempt.ID != e.Attempt.ID {
		t.Fatalf("after the re-prompt: %+v", again.Attempt)
	}
	if again.Attempt.URL != firstURL {
		t.Fatalf("the URL after the re-prompt differs from the first one")
	}
	if strings.Contains(again.Attempt.URL, "cut-off-code") {
		t.Fatal("the echoed code reached the URL field")
	}
	sub, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state")
	if lerr != nil {
		t.Fatalf("second code: %s", lerr.code)
	}
	if sub.Attempt.LastError != "" {
		t.Fatalf("last_error after the next submit is %q, want none", sub.Attempt.LastError)
	}
	wantAttempt(t, rig.waitState(AgentClaude, 8*time.Second, attemptDone, attemptFailed), attemptDone, "")
}

func TestAgentLoginClaudeRetriesAreBounded(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentClaude)
	for i := 0; i <= maxLoginCodeRetries; i++ {
		got := rig.waitState(AgentClaude, 6*time.Second, attemptAwaitingUser, attemptFailed)
		if got.Attempt.State != attemptAwaitingUser {
			t.Fatalf("round %d: attempt ended %s %q", i, got.Attempt.State, got.Attempt.ErrorCode)
		}
		if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "cut-off-code"); lerr != nil {
			t.Fatalf("round %d: %s", i, lerr.code)
		}
		rig.waitChange(AgentClaude, 6*time.Second, func(a *AgentLoginAttempt) bool {
			return a.State == attemptFailed || (a.State == attemptAwaitingUser && a.LastError != "")
		})
	}
	wantAttempt(t, rig.waitState(AgentClaude, 6*time.Second, attemptFailed), attemptFailed, loginErrCodeRejected)
}

func TestAgentLoginStatusNeverGoodIsABoundedFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		agent AgentKind
		after string
		code  string
		want  string
	}{
		// The CLI ended with status 0 and its status command stays logged out.
		{"claude exits 0", AgentClaude, "nostatus", "GOOD-code#state", loginErrStillNotLoggedIn},
		// The CLI took the code, printed nothing and stays alive.
		{"claude hangs", AgentClaude, "hang", "GOOD-code#state", loginErrUnexpectedScreen},
		{"codex exits 0", AgentCodex, "nostatus", "", loginErrStillNotLoggedIn},
		// agy stays in an unknown screen and `agy models` keeps saying sign in.
		{"agy stays alive", AgentAgy, "nostatus", "GOOD-code", loginErrUnexpectedScreen},
		{"agy hangs", AgentAgy, "hang", "GOOD-code", loginErrUnexpectedScreen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t, "FAKE_LOGIN_AFTER_CODE="+tc.after, "FAKE_LOGIN_DEVICE_AFTER=1")
			e := rig.start(tc.agent)
			wantAttempt(t, e, attemptAwaitingUser, "")
			began := time.Now()
			if tc.code != "" {
				if _, lerr := rig.code(tc.agent, e.Attempt.ID, tc.code); lerr != nil {
					t.Fatalf("code: %s", lerr.code)
				}
			}
			failed := rig.waitState(tc.agent, 12*time.Second, attemptDone, attemptFailed, attemptExpired)
			wantAttempt(t, failed, attemptFailed, tc.want)
			if took := time.Since(began); took > 9*time.Second {
				t.Fatalf("the failure took %s, want it inside the verify window", took)
			}
			if failed.Login == loginLoggedIn {
				t.Fatal("login reads logged_in after a failed attempt")
			}
			rig.noSessionLeft(tc.agent)
		})
	}
}

func TestAgentLoginCodexDeviceCode(t *testing.T) {
	t.Parallel()
	for _, after := range []string{"exit", "stay"} {
		t.Run(after, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t, "FAKE_LOGIN_DEVICE_AFTER=1", "FAKE_LOGIN_AFTER_CODE="+after)
			e := rig.start(AgentCodex)
			wantAttempt(t, e, attemptAwaitingUser, "")
			if e.Attempt.URL != codexDeviceURL || e.Attempt.DeviceCode != "FAKE-C0DE1" || e.Attempt.NeedsCode {
				t.Fatalf("awaiting attempt %+v", e.Attempt)
			}
			if _, lerr := rig.code(AgentCodex, e.Attempt.ID, "anything"); lerr == nil || lerr.code != "not_awaiting_code" {
				t.Fatalf("a code for a device flow: %v, want not_awaiting_code", lerr)
			}
			done := rig.waitState(AgentCodex, 10*time.Second, attemptDone, attemptFailed)
			wantAttempt(t, done, attemptDone, "")
			if done.Attempt.DeviceCode != "" || done.Attempt.URL != "" {
				t.Fatalf("a finished attempt still carries the URL or the device code")
			}
			rig.noSessionLeft(AgentCodex)
		})
	}
}

func TestAgentLoginAgyMenuThenCode(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentAgy)
	wantAttempt(t, e, attemptAwaitingUser, "")
	if !strings.HasPrefix(e.Attempt.URL, "https://accounts.google.com/o/oauth2/auth?") || len(e.Attempt.URL) < 600 || !e.Attempt.NeedsCode {
		t.Fatalf("awaiting attempt: needs_code %v, url length %d", e.Attempt.NeedsCode, len(e.Attempt.URL))
	}
	if strings.ContainsAny(e.Attempt.URL, " \n") {
		t.Fatal("the URL holds a space or a newline")
	}
	if _, lerr := rig.code(AgentAgy, e.Attempt.ID, "GOOD-code"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	// The fake agy stays alive in a made-up screen, as the real one stays in
	// its interface: done comes from `agy models`.
	wantAttempt(t, rig.waitState(AgentAgy, 8*time.Second, attemptDone, attemptFailed), attemptDone, "")
	rig.noSessionLeft(AgentAgy)
}

func TestAgentLoginAgyRefusesCode(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentAgy)
	if _, lerr := rig.code(AgentAgy, e.Attempt.ID, "wrong-code"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	wantAttempt(t, rig.waitState(AgentAgy, 8*time.Second, attemptDone, attemptFailed), attemptFailed, loginErrCodeRejected)
	rig.noSessionLeft(AgentAgy)
}

func TestAgentLoginAgyAlreadyLoggedIn(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	if err := os.MkdirAll(filepath.Join(rig.home, ".fake-agent-login"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.home, ".fake-agent-login", "agy"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// agy has no login subcommand: logged in, it opens straight into its
	// interface. The attempt ends done on the status command, with no URL.
	e := rig.start(AgentAgy)
	wantAttempt(t, e, attemptDone, "")
	rig.noSessionLeft(AgentAgy)
}

func TestAgentLoginStartFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		agent AgentKind
		env   string
		want  string
	}{
		{"claude exits early", AgentClaude, "FAKE_LOGIN_EXIT_EARLY=1", loginErrStartFailed},
		{"codex exits early", AgentCodex, "FAKE_LOGIN_EXIT_EARLY=1", loginErrStartFailed},
		{"agy exits early", AgentAgy, "FAKE_LOGIN_EXIT_EARLY=1", loginErrStartFailed},
		{"claude changed screen", AgentClaude, "FAKE_LOGIN_CHANGED_SCREEN=1", loginErrUnexpectedScreen},
		{"codex changed screen", AgentCodex, "FAKE_LOGIN_CHANGED_SCREEN=1", loginErrUnexpectedScreen},
		{"agy changed menu", AgentAgy, "FAKE_LOGIN_CHANGED_SCREEN=1", loginErrUnexpectedScreen},
		{"claude prints nothing", AgentClaude, "FAKE_LOGIN_SLOW_START=60", loginErrStartFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t, tc.env)
			e := rig.start(tc.agent)
			wantAttempt(t, e, attemptFailed, tc.want)
			if e.Attempt.URL != "" {
				t.Fatal("a failed attempt carries a URL")
			}
			rig.noSessionLeft(tc.agent)
		})
	}
}

func TestAgentLoginSlowStartStillStarts(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t, "FAKE_LOGIN_SLOW_START=1")
	wantAttempt(t, rig.start(AgentClaude), attemptAwaitingUser, "")
}

func TestAgentLoginSecondTabJoins(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t, "FAKE_LOGIN_SLOW_START=1")
	type result struct {
		e      AgentLoginEntry
		joined bool
		err    *agentLoginError
	}
	results := make(chan result, 4)
	for i := 0; i < 4; i++ {
		go func() {
			e, joined, lerr := rig.m.Start(context.Background(), AgentClaude, "")
			results <- result{e, joined, lerr}
		}()
	}
	ids := map[string]bool{}
	started := 0
	for i := 0; i < 4; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("start: %s", r.err.code)
		}
		wantAttempt(t, r.e, attemptAwaitingUser, "")
		ids[r.e.Attempt.ID] = true
		if !r.joined {
			started++
		}
	}
	if len(ids) != 1 || started != 1 {
		t.Fatalf("4 racing starts made %d attempts and %d of them started one, want 1 and 1", len(ids), started)
	}
	if sessions := strings.Count(rig.tmux("list-sessions", "-F", "#{session_name}"), "login-"); sessions != 1 {
		t.Fatalf("%d login sessions, want 1", sessions)
	}
}

func TestAgentLoginTwoAgentsAtOnce(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t, "FAKE_LOGIN_DEVICE_AFTER=never")
	claude := rig.start(AgentClaude)
	codex := rig.start(AgentCodex)
	agy := rig.start(AgentAgy)
	wantAttempt(t, claude, attemptAwaitingUser, "")
	wantAttempt(t, codex, attemptAwaitingUser, "")
	wantAttempt(t, agy, attemptAwaitingUser, "")
	if got := rig.m.LiveAttempts(); got != 3 {
		t.Fatalf("LiveAttempts is %d, want 3", got)
	}
	if _, lerr := rig.code(AgentClaude, claude.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatalf("claude code: %s", lerr.code)
	}
	wantAttempt(t, rig.waitState(AgentClaude, 8*time.Second, attemptDone, attemptFailed), attemptDone, "")
	// The other two are untouched by claude's end.
	wantAttempt(t, rig.get(AgentCodex), attemptAwaitingUser, "")
	wantAttempt(t, rig.get(AgentAgy), attemptAwaitingUser, "")
	if _, lerr := rig.m.Cancel(context.Background(), AgentCodex); lerr != nil {
		t.Fatal(lerr.code)
	}
	wantAttempt(t, rig.get(AgentCodex), attemptCancelled, "")
	wantAttempt(t, rig.get(AgentAgy), attemptAwaitingUser, "")
	if got := rig.m.LiveAttempts(); got != 1 {
		t.Fatalf("LiveAttempts is %d, want 1", got)
	}
}

func TestAgentLoginCancel(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	if e, lerr := rig.m.Cancel(context.Background(), AgentClaude); lerr != nil || e.Attempt != nil {
		t.Fatalf("cancel with nothing live: %v %+v", lerr, e.Attempt)
	}
	e := rig.start(AgentClaude)
	got, lerr := rig.m.Cancel(context.Background(), AgentClaude)
	if lerr != nil {
		t.Fatal(lerr.code)
	}
	wantAttempt(t, got, attemptCancelled, "")
	rig.noSessionLeft(AgentClaude)
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr == nil || lerr.code != "no_attempt" {
		t.Fatalf("a code after cancel: %v, want no_attempt", lerr)
	}
	// A new start replaces the kept attempt.
	next := rig.start(AgentClaude)
	if next.Attempt.ID == e.Attempt.ID {
		t.Fatal("the new attempt has the cancelled one's id")
	}
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr == nil || lerr.code != "attempt_mismatch" {
		t.Fatalf("a code for the older attempt: %v, want attempt_mismatch", lerr)
	}
}

func TestAgentLoginExpiresWhileThePersonIsAway(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	rig.m.t.lifetime = 1200 * time.Millisecond
	e := rig.start(AgentClaude)
	wantAttempt(t, e, attemptAwaitingUser, "")
	expired := rig.waitState(AgentClaude, 6*time.Second, attemptExpired, attemptFailed, attemptDone)
	wantAttempt(t, expired, attemptExpired, "")
	rig.noSessionLeft(AgentClaude)
	// The person comes back from the vendor's page with a code.
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr == nil || lerr.code != "no_attempt" {
		t.Fatalf("a code after expiry: %v, want no_attempt", lerr)
	}
	if got := rig.m.LiveAttempts(); got != 0 {
		t.Fatalf("LiveAttempts is %d after expiry", got)
	}
}

func TestAgentLoginCodexValidityShortensTheAttempt(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t, "FAKE_LOGIN_DEVICE_AFTER=never")
	rig.m.t.lifetime = 2 * time.Hour
	e := rig.start(AgentCodex)
	started, err1 := time.Parse(time.RFC3339, e.Attempt.StartedAt)
	expires, err2 := time.Parse(time.RFC3339, e.Attempt.ExpiresAt)
	if err1 != nil || err2 != nil {
		t.Fatalf("times: %v %v", err1, err2)
	}
	if got := expires.Sub(started); got != 15*time.Minute {
		t.Fatalf("expires %s after the start, want the 15 minutes the CLI printed", got)
	}
}

func TestAgentLoginInvalidCodes(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentClaude)
	for name, code := range map[string]string{
		"empty":       "",
		"newline":     "GOOD\ncode",
		"carriage":    "GOOD\rcode",
		"escape":      "GOOD\x1b[Acode",
		"tab":         "GOOD\tcode",
		"non-ascii":   "GOOD-cöde",
		"too long":    strings.Repeat("a", maxAgentLoginCodeBytes+1),
		"exit marker": "GOOD [repose-login-exit 0]",
	} {
		if _, lerr := rig.code(AgentClaude, e.Attempt.ID, code); lerr == nil || lerr.code != "invalid_code" || lerr.status != 400 {
			t.Errorf("%s: %v, want invalid_code", name, lerr)
		}
	}
	wantAttempt(t, rig.get(AgentClaude), attemptAwaitingUser, "")
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, strings.Repeat("a", maxAgentLoginCodeBytes)); lerr != nil {
		t.Fatalf("a 2048-byte code: %s", lerr.code)
	}
}

func TestAgentLoginStartRefusals(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	ctx := context.Background()
	if _, _, lerr := rig.m.Start(ctx, AgentKind("nope"), ""); lerr == nil || lerr.code != "unknown_agent" || lerr.status != 404 {
		t.Errorf("unknown agent: %v", lerr)
	}
	if _, _, lerr := rig.m.Start(ctx, AgentGemini, ""); lerr == nil || lerr.code != "agent_not_installed" || lerr.status != 409 {
		t.Errorf("gemini is not on the rig's PATH: %v", lerr)
	}
	if _, _, lerr := rig.m.Start(ctx, AgentClaude, "console"); lerr == nil || lerr.code != "login_flow_unsupported" || lerr.status != 409 {
		t.Errorf("a method outside methods: %v", lerr)
	}
	// A secret-flow agent that is installed.
	tools := t.TempDir()
	if err := os.WriteFile(filepath.Join(tools, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	withGemini := newLoginRig(t, "PATH="+tools+string(os.PathListSeparator)+"/usr/bin:/bin")
	if _, _, lerr := withGemini.m.Start(ctx, AgentGemini, ""); lerr == nil || lerr.code != "login_flow_unsupported" {
		t.Errorf("a secret flow: %v", lerr)
	}
	// claude is not there, and neither is tmux.
	fake := fakeLoginBinDir(t)
	noTmux := newLoginRig(t, "PATH="+fake+string(os.PathListSeparator)+"/nonexistent")
	if _, _, lerr := noTmux.m.Start(ctx, AgentClaude, ""); lerr == nil || lerr.code != "tmux_unavailable" || lerr.status != 503 {
		t.Errorf("no tmux: %v", lerr)
	}
}

func TestAgentLoginRateLimit(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	ctx := context.Background()
	for i := 0; i < rig.m.t.rateMax; i++ {
		rig.start(AgentClaude)
		if _, lerr := rig.m.Cancel(ctx, AgentClaude); lerr != nil {
			t.Fatal(lerr.code)
		}
	}
	if _, _, lerr := rig.m.Start(ctx, AgentClaude, ""); lerr == nil || lerr.code != "login_rate_limited" || lerr.status != 429 {
		t.Fatalf("start %d: %v, want login_rate_limited", rig.m.t.rateMax+1, lerr)
	}
	// Another agent has its own count.
	rig.start(AgentAgy)
}

func TestAgentLoginStatusCommandThatHangs(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t, "FAKE_LOGIN_STATUS_HANG=1")
	rig.m.t.statusTimeout = 500 * time.Millisecond
	began := time.Now()
	entries := rig.m.List(context.Background())
	if took := time.Since(began); took > 4*time.Second {
		t.Fatalf("the list took %s with hanging status commands", took)
	}
	for _, e := range entries {
		if e.Installed && e.Flow != loginFlowSecret && e.Login != loginUnknown {
			t.Errorf("%s: login %s, want unknown", e.Agent, e.Login)
		}
	}
	// An attempt still starts, and a cancel does not wait for the status
	// command.
	e := rig.start(AgentClaude)
	wantAttempt(t, e, attemptAwaitingUser, "")
	began = time.Now()
	if _, lerr := rig.m.Cancel(context.Background(), AgentClaude); lerr != nil {
		t.Fatal(lerr.code)
	}
	if took := time.Since(began); took > 4*time.Second {
		t.Fatalf("cancel took %s", took)
	}
}

func TestAgentLoginReconcileEndsLeftoverPanes(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	rig.tmux("new-session", "-d", "-s", "login-claude", "--", "/bin/sh", "-c", "sleep 300")
	if !rig.m.tmux.hasSession(AgentClaude) {
		t.Fatal("could not make a leftover session")
	}
	rig.m.Reconcile()
	if rig.m.tmux.hasSession(AgentClaude) {
		t.Fatal("the leftover session survived Reconcile")
	}
	wantAttempt(t, rig.start(AgentClaude), attemptAwaitingUser, "")
}

func TestAgentLoginCloseEndsLiveAttempts(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t, "FAKE_LOGIN_DEVICE_AFTER=never")
	rig.start(AgentClaude)
	rig.start(AgentCodex)
	rig.m.Close()
	if out := rig.tmux("list-sessions"); strings.Contains(out, "login-") {
		t.Fatalf("sessions after Close: %s", out)
	}
	if got := rig.m.LiveAttempts(); got != 0 {
		t.Fatalf("LiveAttempts after Close: %d", got)
	}
	if _, _, lerr := rig.m.Start(context.Background(), AgentClaude, ""); lerr == nil || lerr.status != 503 {
		t.Fatalf("start after Close: %v", lerr)
	}
}

func TestAgentLoginPaneProcessesAreGoneAfterTheAttempt(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	if procStartTime(os.Getpid()) == "" {
		t.Skip("needs /proc; tmux was found")
	}
	rig.start(AgentAgy)
	pid := rig.m.tmux.panePID(AgentAgy)
	if pid <= 1 {
		t.Fatalf("pane pid %d", pid)
	}
	if _, lerr := rig.m.Cancel(context.Background(), AgentAgy); lerr != nil {
		t.Fatal(lerr.code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for procStartTime(pid) != "" {
		if time.Now().After(deadline) {
			t.Fatalf("the pane's shell (pid %d) is still alive after cancel", pid)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestAgentLoginTurnOverride(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	if err := os.MkdirAll(filepath.Join(rig.home, ".fake-agent-login"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.home, ".fake-agent-login", "claude"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if e := rig.get(AgentClaude); e.Login != loginLoggedIn || e.LoginSource != loginSourceStatus {
		t.Fatalf("before the turn: %s from %s", e.Login, e.LoginSource)
	}
	// A turn says not logged in while the status command says logged in: a
	// revoked token on the login share. The turn wins.
	rig.m.NoteTurnNotLoggedIn(AgentClaude)
	if e := rig.get(AgentClaude); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn || e.CheckedAt == "" {
		t.Fatalf("after the failed turn: %s from %s", e.Login, e.LoginSource)
	}
	rig.m.NoteTurnOK(AgentClaude)
	if e := rig.get(AgentClaude); e.Login != loginLoggedIn || e.LoginSource != loginSourceStatus {
		t.Fatalf("after a good turn: %s from %s", e.Login, e.LoginSource)
	}
	// An attempt that ends done clears it too. The status command said logged
	// in before the attempt, so done needs the CLI's exit 0 as well.
	rig.m.NoteTurnNotLoggedIn(AgentClaude)
	e := rig.start(AgentClaude)
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatal(lerr.code)
	}
	done := rig.waitState(AgentClaude, 8*time.Second, attemptDone, attemptFailed)
	wantAttempt(t, done, attemptDone, "")
	if done.Login != loginLoggedIn || done.LoginSource != loginSourceStatus {
		t.Fatalf("after done: %s from %s", done.Login, done.LoginSource)
	}
	rig.waitEvents(
		`"type":"agent_login.updated"`,
		`"payload":{"agent":"claude","login":"not_logged_in"}`,
		`"payload":{"agent":"claude","login":"logged_in","attempt_state":"done"}`,
	)
}

func TestAgentLoginStaleLoginNeedsTheCLIsExit(t *testing.T) {
	t.Parallel()
	// The status command says logged in before and after (a stale token), and
	// the CLI stays alive after the code: nothing proves the login, so the
	// attempt must not end done.
	rig := newLoginRig(t, "FAKE_LOGIN_AFTER_CODE=stay")
	if err := os.MkdirAll(filepath.Join(rig.home, ".fake-agent-login"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.home, ".fake-agent-login", "claude"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := rig.start(AgentClaude)
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatal(lerr.code)
	}
	wantAttempt(t, rig.waitState(AgentClaude, 10*time.Second, attemptDone, attemptFailed), attemptFailed, loginErrUnexpectedScreen)
}

func TestAgentLoginEventsAndLogLines(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	e := rig.start(AgentClaude)
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatal(lerr.code)
	}
	rig.waitState(AgentClaude, 8*time.Second, attemptDone)
	rig.waitEvents(`"attempt_state":"done"`)
	rig.evMu.Lock()
	var states []string
	for _, ev := range rig.events {
		if ev.Type != agentLoginEventType || ev.Machine != "test-machine" {
			t.Errorf("event %+v", ev)
			continue
		}
		p, ok := ev.Payload.(agentLoginEventPayload)
		if !ok {
			t.Fatalf("payload type %T", ev.Payload)
		}
		if p.AttemptState != "" && (len(states) == 0 || states[len(states)-1] != p.AttemptState) {
			states = append(states, p.AttemptState)
		}
	}
	rig.evMu.Unlock()
	if got := strings.Join(states, " "); got != "starting awaiting_user submitting verifying done" {
		t.Errorf("event states: %s", got)
	}
	for _, line := range strings.Split(strings.TrimSpace(rig.logs.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] != "agent_login" {
			t.Errorf("log message %v", rec["msg"])
		}
		for k := range rec {
			switch k {
			case "time", "level", "msg", "event", "agent", "state", "error_code", "duration_ms":
			default:
				t.Errorf("log line has field %q: %s", k, line)
			}
		}
	}
}

func TestAgentLoginACodeInTheLastMinuteStillGetsItsAnswer(t *testing.T) {
	t.Parallel()
	// The lifetime bounds the wait for the person. A code that arrives just
	// before it ends is judged by the verify window, not cut off as expired.
	rig := newLoginRig(t, "FAKE_LOGIN_AFTER_CODE=nostatus")
	rig.m.t.lifetime = 1500 * time.Millisecond
	e := rig.start(AgentClaude)
	time.Sleep(900 * time.Millisecond)
	if _, lerr := rig.code(AgentClaude, e.Attempt.ID, "GOOD-code#state"); lerr != nil {
		t.Fatalf("code: %s", lerr.code)
	}
	ended := rig.waitState(AgentClaude, 10*time.Second, attemptDone, attemptFailed, attemptExpired)
	wantAttempt(t, ended, attemptFailed, loginErrStillNotLoggedIn)
}

// TestAgentLoginACodeNeverLandsInTheNextAttempt races a code post against a
// cancel and a new start from another tab. The session name is the same for
// both attempts, so without the pane lock the first attempt's code could be
// typed into the second one's pane.
func TestAgentLoginACodeNeverLandsInTheNextAttempt(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	rig.m.t.rateMax = 100
	ctx := context.Background()
	for round := 0; round < 8; round++ {
		first := rig.start(AgentClaude)
		wantAttempt(t, first, attemptAwaitingUser, "")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = rig.code(AgentClaude, first.Attempt.ID, "stale-code-of-the-first-attempt")
		}()
		go func() {
			defer wg.Done()
			_, _ = rig.m.Cancel(ctx, AgentClaude)
		}()
		wg.Wait()
		// Whatever order they ran in, the first attempt is over or about to be.
		_, _ = rig.m.Cancel(ctx, AgentClaude)
		second := rig.start(AgentClaude)
		wantAttempt(t, second, attemptAwaitingUser, "")
		if second.Attempt.ID == first.Attempt.ID {
			t.Fatal("the second attempt has the first one's id")
		}
		text, err := rig.m.tmux.capture(AgentClaude)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "stale-code") {
			t.Fatalf("round %d: the first attempt's code is on the second attempt's screen", round)
		}
		time.Sleep(150 * time.Millisecond)
		wantAttempt(t, rig.get(AgentClaude), attemptAwaitingUser, "")
		if _, lerr := rig.m.Cancel(ctx, AgentClaude); lerr != nil {
			t.Fatal(lerr.code)
		}
	}
}

func TestAgentLoginEnvHasNoOuterTmux(t *testing.T) {
	m := newAgentLoginManager(agentLoginConfig{
		home:       t.TempDir(),
		tmuxSocket: "al-test-" + shortRandHex(5),
		env:        []string{"PATH=/usr/bin:/bin", "TMUX=/tmp/tmux-1000/default,1,0", "TMUX_PANE=%3", "HOME=/somewhere/else"},
	})
	defer m.Close()
	for _, kv := range m.env {
		if strings.HasPrefix(kv, "TMUX") {
			t.Errorf("the login env holds %s", kv)
		}
		if strings.HasPrefix(kv, "HOME=") && kv != "HOME="+m.home {
			t.Errorf("HOME is %s", kv)
		}
	}
}

func TestResolveAgentLoginTmuxSocket(t *testing.T) {
	resolve := func(src AgentLoginSocketSource) string {
		t.Helper()
		name, err := ResolveAgentLoginTmuxSocket(src)
		if err != nil {
			t.Fatalf("%+v: %v", src, err)
		}
		if !validAgentLoginTmuxSocket(name) {
			t.Fatalf("%+v resolved to %q, which is no valid name", src, name)
		}
		return name
	}
	// A name given by flag: the default server's name, an empty name and a
	// path are refused. The daemon runs kill-server on this socket.
	for _, bad := range []string{"default", " default ", "", "   ", "a/b", "/tmp/tmux-1000/default", "../default"} {
		if name, err := ResolveAgentLoginTmuxSocket(AgentLoginSocketSource{Flag: bad, FlagSet: true, MachineSocket: true}); err == nil {
			t.Errorf("flag %q resolved to %q, want a refusal", bad, name)
		}
	}
	// A name given by flag wins over everything else.
	if got := resolve(AgentLoginSocketSource{Flag: " repose-agent-login-dev-5740 ", FlagSet: true, IsolateDir: "/x/state", Listener: "tcp:127.0.0.1:5741"}); got != "repose-agent-login-dev-5740" {
		t.Errorf("an explicit name: %q", got)
	}
	// Only the daemon on the machine's own socket takes the production name.
	if got := resolve(AgentLoginSocketSource{MachineSocket: true, Listener: "unix:" + MachineWorkspaceSocketPath}); got != defaultAgentLoginTmuxSocket {
		t.Errorf("the machine's own daemon: %q, want %q", got, defaultAgentLoginTmuxSocket)
	}
	// Every other daemon gets a name of its own from its listener: the same
	// at every start, another for another listener, never the production one.
	tcp := resolve(AgentLoginSocketSource{Listener: AgentLoginListenerIdentity("", "127.0.0.1:4173", "127.0.0.1:4174")})
	tcpAgain := resolve(AgentLoginSocketSource{Listener: AgentLoginListenerIdentity("", "127.0.0.1:4173", "")})
	otherTCP := resolve(AgentLoginSocketSource{Listener: AgentLoginListenerIdentity("", "127.0.0.1:5173", "")})
	unix := resolve(AgentLoginSocketSource{Listener: AgentLoginListenerIdentity("/tmp/e2e/alpha.sock", "127.0.0.1:4173", "")})
	previewOnly := resolve(AgentLoginSocketSource{Listener: AgentLoginListenerIdentity("", "", "127.0.0.1:4174")})
	none := resolve(AgentLoginSocketSource{})
	derived := map[string]string{"tcp": tcp, "other tcp": otherTCP, "unix": unix, "preview only": previewOnly, "no listener": none}
	seen := map[string]string{}
	for what, name := range derived {
		if name == defaultAgentLoginTmuxSocket || !strings.HasPrefix(name, defaultAgentLoginTmuxSocket+"-") {
			t.Errorf("%s: %q, want a derived name and never the production one", what, name)
		}
		if other, dup := seen[name]; dup {
			t.Errorf("%s and %s share the name %q", what, other, name)
		}
		seen[name] = what
	}
	if tcp != tcpAgain {
		t.Errorf("the same TCP daemon got two names: %q and %q", tcp, tcpAgain)
	}
	// A daemon beside the machine's own one: a name from its directory, stable
	// per directory, whatever its listener, and never the production name.
	one := resolve(AgentLoginSocketSource{IsolateDir: "/home/dev/.local/state/preview/one", Listener: "tcp:127.0.0.1:5741"})
	again := resolve(AgentLoginSocketSource{IsolateDir: "/home/dev/.local/state/preview/one/", Listener: "tcp:127.0.0.1:9999"})
	two := resolve(AgentLoginSocketSource{IsolateDir: "/home/dev/.local/state/preview/two"})
	onMachineSocket := resolve(AgentLoginSocketSource{IsolateDir: "/home/dev/.local/state/preview/one", MachineSocket: true})
	if one == defaultAgentLoginTmuxSocket || two == defaultAgentLoginTmuxSocket || one == two || one != again || onMachineSocket != one {
		t.Errorf("isolate-dir names %q %q %q %q: want one name per directory, never the production one", one, again, two, onMachineSocket)
	}
	if name, err := ResolveAgentLoginTmuxSocket(AgentLoginSocketSource{Flag: defaultAgentLoginTmuxSocket, FlagSet: true, IsolateDir: "/x/state"}); err == nil {
		t.Errorf("the production name with an isolate dir resolved to %q", name)
	}
	if !IsMachineWorkspaceSocket("/run/repose/workspace/workspace.sock") || !IsMachineWorkspaceSocket("/run/repose/workspace/./workspace.sock") || IsMachineWorkspaceSocket("/tmp/workspace.sock") || IsMachineWorkspaceSocket("") {
		t.Error("IsMachineWorkspaceSocket is wrong")
	}
}

// TestSecondDaemonNeverNamesTheProductionTmuxSocket: a daemon on a TCP
// listener with default flags, and a server embedded in another program,
// run their start-time kill-server on a name of their own. A recorder named
// tmux is the only tmux on PATH, so no real tmux runs whatever the outcome.
func TestSecondDaemonNeverNamesTheProductionTmuxSocket(t *testing.T) {
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "tmux-calls.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + record + "\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	home, repo := t.TempDir(), t.TempDir()
	start := func(cfg Config) string {
		t.Helper()
		cfg.HomeDir, cfg.ThreadsDir, cfg.AttachmentDir, cfg.NoGuestdRelay = home, t.TempDir(), t.TempDir(), true
		if cfg.RepoRoot == "" {
			cfg.RepoRoot = repo
		}
		srv := NewServer(cfg)
		srv.agentLogins.tmux.testOK = true // the recorder, not tmux
		srv.ReconcileAgentLogins()         // what cmd/repose-workspace runs at start
		name := srv.AgentLoginTmuxSocket()
		srv.Close()
		return name
	}
	// A server that a test builds without saying so runs no tmux at all: the
	// tests of every package that embeds the server build one.
	quiet := NewServer(Config{Addr: "127.0.0.1:4173", HomeDir: home, RepoRoot: repo, ThreadsDir: t.TempDir(), AttachmentDir: t.TempDir(), NoGuestdRelay: true})
	quiet.ReconcileAgentLogins()
	quiet.Close()
	if raw, err := os.ReadFile(record); err == nil && len(raw) > 0 {
		t.Fatalf("a server built by a test ran tmux:\n%s", raw)
	}
	// What cmd/repose-workspace passes for `repose-workspace` with default
	// flags (--addr 127.0.0.1:4173), and what a caller that passes no name
	// gets for the same listener.
	fromFlags, err := ResolveAgentLoginTmuxSocket(AgentLoginSocketSource{Listener: AgentLoginListenerIdentity("", "127.0.0.1:4173", "127.0.0.1:4174")})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{
		"tcp daemon, name from its flags": start(Config{Addr: "127.0.0.1:4173", AgentLoginTmuxSocket: fromFlags}),
		"tcp daemon, no name given":       start(Config{Addr: "127.0.0.1:4173"}),
		"unix socket daemon":              start(Config{SocketPath: filepath.Join(t.TempDir(), "alpha.sock"), Mode: "hosted"}),
		"embedded server":                 start(Config{Mode: "local"}),
		"embedded server, again":          start(Config{Mode: "local"}),
		"embedded server, another repo":   start(Config{Mode: "local", RepoRoot: t.TempDir()}),
	}
	// A caller that passes no name gets no production name from the server,
	// whatever its config says: only the daemon's main, which knows it holds
	// the machine's own socket, resolves that. No server is built for this
	// one: a test names no production path in a server it starts.
	if name := agentLoginTmuxSocketFor(Config{SocketPath: MachineWorkspaceSocketPath, Mode: "hosted"}); name == defaultAgentLoginTmuxSocket {
		t.Errorf("a server with no name given took the production name")
	}
	for what, name := range names {
		if name == defaultAgentLoginTmuxSocket || !strings.HasPrefix(name, defaultAgentLoginTmuxSocket+"-") {
			t.Errorf("%s: socket name %q, want a derived one", what, name)
		}
	}
	if names["tcp daemon, name from its flags"] != names["tcp daemon, no name given"] {
		t.Errorf("the TCP daemon has two names: %q and %q", names["tcp daemon, name from its flags"], names["tcp daemon, no name given"])
	}
	if names["embedded server"] != names["embedded server, again"] {
		t.Error("an embedded server's name changed between two starts: its start would not clear its own leftover panes")
	}
	if names["embedded server"] == names["embedded server, another repo"] || names["embedded server"] == names["tcp daemon, no name given"] {
		t.Error("two different servers share a tmux socket name")
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("the recorder saw no tmux command: %v", err)
	}
	calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(calls) < len(names) {
		t.Fatalf("the recorder saw %d tmux commands for %d servers:\n%s", len(calls), len(names), raw)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "-L "+defaultAgentLoginTmuxSocket+" ") {
			t.Errorf("a tmux command named the production socket: %s", call)
		}
		if !strings.HasSuffix(call, " kill-server") {
			t.Errorf("unexpected tmux command: %s", call)
		}
	}
	if want := "-L " + fromFlags + " -f /dev/null kill-server"; !strings.Contains(string(raw), want) {
		t.Errorf("no %q among the recorded commands:\n%s", want, raw)
	}
}

// TestAgentLoginNeverRunsTmuxOnAnUnsafeSocket puts a recorder named tmux on
// the manager's PATH, so no real tmux runs whatever the outcome, and checks
// that a manager configured with the default server's name runs nothing: not
// the kill-server of Reconcile and Close, and no attempt.
func TestAgentLoginNeverRunsTmuxOnAnUnsafeSocket(t *testing.T) {
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "tmux-calls.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + record + "\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := func() string {
		raw, err := os.ReadFile(record)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(raw)
	}
	env := []string{"PATH=" + strings.Join([]string{fakeLoginBinDir(t), bin, "/usr/bin", "/bin"}, string(os.PathListSeparator)), "TMUX_TMPDIR=" + t.TempDir()}
	for _, name := range []string{"default", "a/b"} {
		m := newAgentLoginManager(agentLoginConfig{home: t.TempDir(), tmuxSocket: name, env: env, tmuxInTests: true})
		m.t = fastLoginTimings()
		m.Reconcile()
		e, _, lerr := m.Start(context.Background(), AgentClaude, "")
		if lerr != nil {
			t.Fatalf("%q: start refused with %s; want an attempt that fails to start", name, lerr.code)
		}
		if e.Attempt == nil || e.Attempt.State != attemptFailed || e.Attempt.ErrorCode != loginErrStartFailed {
			t.Errorf("%q: attempt %+v, want failed start_failed", name, e.Attempt)
		}
		m.Close()
		if got := calls(); got != "" {
			t.Fatalf("tmux ran on the socket %q:\n%s", name, got)
		}
	}
	// The recorder does see a manager with a name of its own.
	m := newAgentLoginManager(agentLoginConfig{home: t.TempDir(), tmuxSocket: "al-test-recorded", env: env, tmuxInTests: true})
	m.Reconcile()
	m.Close()
	if got := calls(); !strings.Contains(got, "-L al-test-recorded -f /dev/null kill-server") {
		t.Fatalf("the recorder saw no kill-server for a safe name:\n%s", got)
	}
}

func TestAgentLoginOverrideEndsAfterALoginElsewhere(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	marker := filepath.Join(rig.home, ".fake-agent-login", "claude")
	// A turn fails on the login error and the status command agrees.
	rig.m.NoteTurnNotLoggedIn(AgentClaude)
	if e := rig.get(AgentClaude); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
		t.Fatalf("after the failed turn: %s from %s", e.Login, e.LoginSource)
	}
	// The person logs in over SSH, or on another machine that shares the
	// login. No turn runs here and no attempt.
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Inside the status cache's life the row still shows the mark.
	if e := rig.get(AgentClaude); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
		t.Fatalf("before the status command runs again: %s from %s", e.Login, e.LoginSource)
	}
	rig.m.forgetProbe(AgentClaude) // the cache's 30 seconds pass
	if e := rig.get(AgentClaude); e.Login != loginLoggedIn || e.LoginSource != loginSourceStatus {
		t.Fatalf("after the status command read logged_in: %s from %s, want logged_in from status", e.Login, e.LoginSource)
	}
	rig.waitEvents(`"payload":{"agent":"claude","login":"logged_in"}`)
}

func TestAgentLoginOverrideStaysWhileStatusNeverReadLoggedOut(t *testing.T) {
	t.Parallel()
	// The revoked token: the status command reads logged_in before the
	// failing turn and ever after. That proves nothing, so the mark stays
	// until a turn answers.
	rig := newLoginRig(t)
	marker := filepath.Join(rig.home, ".fake-agent-login", "claude")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.m.NoteTurnNotLoggedIn(AgentClaude)
	for i := 0; i < 3; i++ {
		rig.m.forgetProbe(AgentClaude)
		if e := rig.get(AgentClaude); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
			t.Fatalf("read %d: %s from %s, want the turn's mark", i, e.Login, e.LoginSource)
		}
	}
	rig.m.NoteTurnOK(AgentClaude)
	if e := rig.get(AgentClaude); e.Login != loginLoggedIn || e.LoginSource != loginSourceStatus {
		t.Fatalf("after a turn answered: %s from %s", e.Login, e.LoginSource)
	}
}

func TestAgentLoginOverrideIgnoresAnAnswerAskedBeforeTheMark(t *testing.T) {
	t.Parallel()
	// A status command that started before the failing turn and says
	// not_logged_in after it must not count as "seen logged out since".
	rig := newLoginRig(t)
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	answers := make(chan int, 4)
	rig.m.runStatus = func(ctx context.Context, bin string, args []string) (int, []byte, []byte, error) {
		started <- struct{}{}
		<-release
		exit := <-answers
		if exit == 0 {
			return 0, []byte(`{"loggedIn": true}`), nil, nil
		}
		return 1, []byte(`{"loggedIn": false}`), nil, nil
	}
	first := make(chan AgentLoginEntry, 1)
	go func() { first <- rig.get(AgentClaude) }()
	<-started // the status command runs, asked before any mark
	time.Sleep(5 * time.Millisecond)
	rig.m.NoteTurnNotLoggedIn(AgentClaude)
	answers <- 1 // not_logged_in, from before the mark
	release <- struct{}{}
	if e := <-first; e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
		t.Fatalf("with the mark set: %s from %s", e.Login, e.LoginSource)
	}
	// Asked after the mark, the status command reads logged_in. It was never
	// seen logged out since the mark, so the mark stays.
	rig.m.forgetProbe(AgentClaude)
	answers <- 0
	go func() { release <- struct{}{} }()
	if e := rig.get(AgentClaude); e.Login != loginNotLoggedIn || e.LoginSource != loginSourceTurn {
		t.Fatalf("a logged_in answer after an old not_logged_in one ended the mark: %s from %s", e.Login, e.LoginSource)
	}
}
