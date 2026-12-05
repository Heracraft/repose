package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/questions"
	"github.com/heracraft/repose/internal/msglink"
)

// guestSide is the real guest half behind the commands: guestd's hook
// socket with the ask routes over a questions store, recording what it
// would send hostd.
type guestSide struct {
	socket string
	store  *questions.Store
	srv    *hooks.Server
	dir    string

	mu       sync.Mutex
	messages []string
	asked    []questions.Question
	// herdr resolves herdr pane ids as guestd's watcher would.
	herdr hooks.HerdrResolver
	// attached is what the presence source answers (I-1098).
	attached bool
	// noRelay: the hostd has not said it relays a secret's name (I-929).
	noRelay bool
	// slowEmit holds the POST that opens a question for this long, after
	// the question is open and answerable: a guestd that is answering,
	// slowly (ENG-105).
	slowEmit time.Duration
}

func newGuestSide(t *testing.T) *guestSide {
	t.Helper()
	g := &guestSide{socket: filepath.Join(t.TempDir(), "hooks.sock"), dir: t.TempDir()}
	g.start(t)
	t.Cleanup(func() { _ = g.srv.Close(context.Background()) })
	return g
}

// restart stops guestd and starts it again over the same question
// directory (a guestd restart) or an empty one (a reboot).
func (g *guestSide) restart(t *testing.T, reboot bool) {
	t.Helper()
	_ = g.srv.Close(context.Background())
	time.Sleep(200 * time.Millisecond)
	if reboot {
		g.dir = t.TempDir()
	}
	g.start(t)
}

func (g *guestSide) start(t *testing.T) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	g.store = questions.New(g.dir, func(q questions.Question) {
		g.mu.Lock()
		g.asked = append(g.asked, q)
		slow := g.slowEmit
		g.mu.Unlock()
		time.Sleep(slow)
	}, log, nil)
	srv := hooks.NewServer(g.socket, -1, func(string, string, string, string) {}, nil, log)
	srv.SetHerdrResolver(g.herdr)
	srv.SetSecretRelay(func() bool { return !g.noRelay })
	srv.SetGrantRelay(func() bool { return !g.noRelay })
	srv.SetGrantCheck(func(connector, scope string) string {
		switch {
		case connector != "coolify" && connector != "grafana":
			return "no_such_connector"
		case scope != "" && scope != "viewer" && scope != "editor":
			return "invalid_scope"
		}
		return ""
	})
	srv.SetPresence(func(context.Context) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.attached
	})
	srv.SetLinkSink(func(agent, window, kind, summary string, l msglink.Link) {
		g.mu.Lock()
		g.messages = append(g.messages, strings.Join([]string{agent, window, kind, summary, l.URL, l.Label}, "|"))
		g.mu.Unlock()
	})
	srv.EnableAsk(g.store, func(agent, window, kind, summary string) {
		g.mu.Lock()
		g.messages = append(g.messages, strings.Join([]string{agent, window, kind, summary}, "|"))
		g.mu.Unlock()
	})
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve() }()
	g.srv = srv
}

// distinctAsked is how many questions guestd opened: one id may be
// emitted twice (opened, then closed).
func (g *guestSide) distinctAsked() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	ids := map[string]bool{}
	for _, q := range g.asked {
		ids[q.ID] = true
	}
	return len(ids)
}

// open waits for the ask to reach guestd and returns it.
func (g *guestSide) open(t *testing.T) questions.Question {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := g.store.List(func(questions.Question) bool { return true }); len(p) > 0 {
			return p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the ask never reached guestd")
	return questions.Question{}
}

func withEnv(t *testing.T, kv ...string) {
	t.Helper()
	for i := 0; i < len(kv); i += 2 {
		t.Setenv(kv[i], kv[i+1])
	}
}

func TestIsSubPicksTheModeFromTheNameOrTheFirstWord(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"/run/current-system/sw/bin/repose-notify", "hi"}, "notify"},
		{[]string{"repose-ask", "q"}, "ask"},
		{[]string{"repose-hook", "ask", "q"}, "ask"},
		{[]string{"repose-hook", "notify"}, "notify"},
		{[]string{"/run/current-system/sw/bin/repose-presence"}, "presence"},
		{[]string{"repose-hook", "presence"}, "presence"},
		{[]string{"repose-hook", `{"hook_event_name":"Stop"}`}, ""},
		{[]string{"repose-hook"}, ""},
	} {
		if got, _ := isSub(c.argv); got != c.want {
			t.Errorf("%v: %q, want %q", c.argv, got, c.want)
		}
	}
}

func TestParseSubTakesFlagsAnywhere(t *testing.T) {
	withEnv(t, "REPOSE_HOOK_AGENT", "codex")
	o, err := parseSub([]string{"ok", "to", "push?", "--options", "yes, no", "--timeout=90", "--", "--literally"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(o.rest, " ") != "ok to push? --literally" || strings.Join(o.options, "|") != "yes|no" || o.timeout != 90*time.Second || o.agent != "codex" {
		t.Fatalf("parsed %+v", o)
	}
	if _, err := parseSub([]string{"--options", "a"}, false); err == nil {
		t.Fatal("repose-notify accepted --options")
	}
	for _, bad := range []string{"soon", "0", "25h"} {
		if _, err := parseSub([]string{"--timeout", bad, "q"}, true); err == nil {
			t.Errorf("--timeout %s accepted", bad)
		}
	}
}

func TestAgentInAncestryReadsCommOnly(t *testing.T) {
	proc := t.TempDir()
	write := func(pid, comm, stat string) {
		d := filepath.Join(proc, pid)
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "comm"), []byte(comm+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o644)
	}
	write("40", "bash", "40 (bash) S 30 40 40 0")
	write("30", ".claude-wrapped", "30 (.claude-wrapped) S 20 30 30 0")
	write("20", "tmux: server", "20 (tmux: server) S 1 20 20 0")
	if got := agentInAncestry(proc, 40); got != "claude" {
		t.Fatalf("agent = %q", got)
	}
	if got := agentInAncestry(proc, 20); got != "" {
		t.Fatalf("a shell outside any agent = %q", got)
	}
}

func TestNotifyPostsTheMessage(t *testing.T) {
	g := newGuestSide(t)
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "claude", "REPOSE_AGENT_WINDOW", "claude")
	var out, errb bytes.Buffer
	if code := runNotify([]string{"deploy", "is", "green"}, strings.NewReader(""), &out, &errb); code != ExitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if code := runNotify(nil, strings.NewReader("from stdin\n"), &out, &errb); code != ExitOK {
		t.Fatalf("stdin: exit %d: %s", code, errb.String())
	}
	g.mu.Lock()
	got := strings.Join(g.messages, "\n")
	g.mu.Unlock()
	if got != "claude|claude|agent_message|deploy is green\nclaude|claude|agent_message|from stdin" {
		t.Fatalf("messages:\n%s", got)
	}
	if code := runNotify(nil, strings.NewReader("  "), &out, &errb); code != ExitUsage {
		t.Fatalf("empty message: exit %d", code)
	}
	withEnv(t, "REPOSE_HOOK_SOCKET", filepath.Join(t.TempDir(), "none.sock"))
	if code := runNotify([]string{"x"}, strings.NewReader(""), &out, &errb); code != ExitError {
		t.Fatalf("no guestd: exit %d", code)
	}
}

// repose-notify in a herdr pane sends the pane as its window, so guestd
// attributes the message to the agent in it (DECISIONS I-506).
// An unresolved pane goes under the agent's name.
func TestNotifyNamesTheHerdrPane(t *testing.T) {
	g := &guestSide{socket: filepath.Join(t.TempDir(), "hooks.sock"), dir: t.TempDir()}
	g.herdr = func(_ context.Context, ref string) (string, bool) {
		if ref == "w1:p3" {
			return "claude-2", true
		}
		return "", false
	}
	g.start(t)
	t.Cleanup(func() { _ = g.srv.Close(context.Background()) })
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "claude", "REPOSE_AGENT_WINDOW", "",
		"TMUX_PANE", "", "HERDR_ENV", "1", "HERDR_PANE_ID", "w1:p3")
	var out, errb bytes.Buffer
	if code := runNotify([]string{"hi"}, strings.NewReader(""), &out, &errb); code != ExitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	withEnv(t, "HERDR_PANE_ID", "w9:p9")
	if code := runNotify([]string{"there"}, strings.NewReader(""), &out, &errb); code != ExitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	g.mu.Lock()
	got := strings.Join(g.messages, "\n")
	g.mu.Unlock()
	if got != "claude|claude-2|agent_message|hi\nclaude|claude|agent_message|there" {
		t.Fatalf("messages:\n%s", got)
	}
}

// ask runs repose-ask in the background and returns its result channel.
func ask(args []string, sigs chan os.Signal) (<-chan int, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runAsk(args, strings.NewReader(""), &out, &errb, sigs) }()
	return done, &out, &errb
}

// syncBuf is a buffer a test may read while repose-ask writes it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// askWatched runs repose-ask with output a test may read as it goes.
func askWatched(args []string) (<-chan int, *syncBuf, *syncBuf) {
	out, errb := &syncBuf{}, &syncBuf{}
	done := make(chan int, 1)
	go func() { done <- runAsk(args, strings.NewReader(""), out, errb, make(chan os.Signal)) }()
	return done, out, errb
}

// waitForLine waits until repose-ask has written want on stderr.
func waitForLine(t *testing.T, b *syncBuf, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(b.String(), want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("repose-ask never wrote %q; stderr %q", want, b.String())
}

func waitExit(t *testing.T, done <-chan int) int {
	t.Helper()
	select {
	case c := <-done:
		return c
	case <-time.After(15 * time.Second):
		t.Fatal("repose-ask did not return")
		return -1
	}
}

func TestAskExitCodes(t *testing.T) {
	old := pollWait
	pollWait = 1
	t.Cleanup(func() { pollWait = old })
	g := newGuestSide(t)
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")

	t.Run("answered prints the answer", func(t *testing.T) {
		done, out, errb := ask([]string{"Drop the legacy table?", "--options", "yes,no"}, make(chan os.Signal))
		q := g.open(t)
		if q.Text != "Drop the legacy table?" || strings.Join(q.Options, ",") != "yes,no" {
			t.Fatalf("asked %+v", q)
		}
		if err := g.store.Answer(q.ID, questions.StateAnswered, "yes"); err != nil {
			t.Fatal(err)
		}
		if c := waitExit(t, done); c != ExitOK || out.String() != "yes\n" {
			t.Fatalf("exit %d stdout %q stderr %q", c, out, errb)
		}
	})
	for _, c := range []struct {
		status string
		want   int
	}{
		{questions.StateExpired, ExitTimeout},
		{questions.StateNoChannel, ExitNoChannel},
		{questions.StateCancelled, ExitCancelled},
	} {
		t.Run(c.status, func(t *testing.T) {
			done, out, _ := ask([]string{"q?"}, make(chan os.Signal))
			q := g.open(t)
			_ = g.store.Answer(q.ID, c.status, "")
			if got := waitExit(t, done); got != c.want || out.Len() != 0 {
				t.Fatalf("exit %d stdout %q, want %d", got, out, c.want)
			}
		})
	}
	t.Run("a guestd restart keeps the question", func(t *testing.T) {
		done, out, _ := ask([]string{"q?"}, make(chan os.Signal))
		q := g.open(t)
		g.restart(t, false)
		if err := g.store.Answer(q.ID, questions.StateAnswered, "after the restart"); err != nil {
			t.Fatalf("the restarted guestd does not know the question: %v", err)
		}
		if got := waitExit(t, done); got != ExitOK || out.String() != "after the restart\n" {
			t.Fatalf("exit %d stdout %q", got, out)
		}
	})
	t.Run("a guest that forgot the question", func(t *testing.T) {
		done, _, errb := ask([]string{"q?"}, make(chan os.Signal))
		g.open(t)
		// A reboot empties the tmpfs: the new guestd does not know the id.
		g.restart(t, true)
		if got := waitExit(t, done); got != ExitCancelled || !strings.Contains(errb.String(), "gone") {
			t.Fatalf("exit %d stderr %q", got, errb)
		}
	})
	t.Run("interrupt cancels the question", func(t *testing.T) {
		sigs := make(chan os.Signal, 1)
		done, _, _ := ask([]string{"q?"}, sigs)
		q := g.open(t)
		sigs <- syscall.SIGINT
		if got := waitExit(t, done); got != ExitInterrupted {
			t.Fatalf("exit %d", got)
		}
		if got, _ := g.store.Get(q.ID); got.State != questions.StateCancelled || got.Reason != questions.ReasonInterrupted {
			t.Fatalf("question after ^C: %+v", got)
		}
	})
	// I-690: the user answered in the agent's terminal (exit 6), or the
	// agent took the question back (exit 5).
	for _, c := range []struct {
		reason, msg string
		want        int
	}{
		{questions.ReasonTerminal, "repose-ask: the user answered in the terminal\n", ExitAnsweredInTerminal},
		{questions.ReasonWithdrawn, "repose-ask: the question was withdrawn\n", ExitCancelled},
	} {
		t.Run(c.reason, func(t *testing.T) {
			done, out, errb := ask([]string{"q?"}, make(chan os.Signal))
			q := g.open(t)
			g.store.CloseWhere(func(o questions.Question) bool { return o.ID == q.ID }, c.reason)
			// The first line names the question, for --cancel ID.
			want := "repose-ask: asked " + q.ID + "\n" + c.msg
			if got := waitExit(t, done); got != c.want || out.Len() != 0 || errb.String() != want {
				t.Fatalf("exit %d stdout %q stderr %q, want %d %q", got, out, errb, c.want, want)
			}
		})
	}
	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{{}, {"q", "--options", "a,b,c,d"}, {"q", "--timeout", "never"}, {"--all"}, {"--cancel", "a", "b"}, {"--cancel", "--options", "a"}} {
			done, _, _ := ask(args, make(chan os.Signal))
			if got := waitExit(t, done); got != ExitUsage {
				t.Errorf("%v: exit %d", args, got)
			}
		}
	})
}

// TestAskBinaryUnderItsOwnName runs the built binary under the name
// repose-ask, as the guest base installs it, against a guestd whose
// question times out.
func TestAskBinaryUnderItsOwnName(t *testing.T) {
	g := newGuestSide(t)
	bin := buildHook(t)
	link := filepath.Join(t.TempDir(), "repose-ask")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "--timeout", "1s", "still there?")
	cmd.Env = append(os.Environ(), "REPOSE_HOOK_SOCKET="+g.socket)
	go func() {
		for i := 0; i < 400; i++ {
			g.store.Sweep()
			time.Sleep(10 * time.Millisecond)
		}
	}()
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err == nil || !errorsAs(err, &ee) || ee.ExitCode() != ExitTimeout {
		t.Fatalf("exit %v, want %d; output %s", err, ExitTimeout, out)
	}
	if !strings.Contains(string(out), "no answer before the timeout") {
		t.Fatalf("output %s", out)
	}
}

func errorsAs(err error, target **exec.ExitError) bool {
	e, ok := err.(*exec.ExitError) //nolint:errorlint // exec returns it unwrapped
	if ok {
		*target = e
	}
	return ok
}

// TestNotifyDone (I-688): --done sends kind agent_done.
func TestNotifyDone(t *testing.T) {
	g := newGuestSide(t)
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "claude", "REPOSE_AGENT_WINDOW", "claude")
	var out, errb bytes.Buffer
	if code := runNotify([]string{"--done", "PR 12 is up"}, strings.NewReader(""), &out, &errb); code != ExitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	g.mu.Lock()
	got := strings.Join(g.messages, "\n")
	g.mu.Unlock()
	if got != "claude|claude|agent_done|PR 12 is up" {
		t.Fatalf("messages: %s", got)
	}
}

// TestAskCancel (I-690): --cancel withdraws the caller's own open
// questions, --cancel ID one, --cancel --all every one, and each prints
// how many it closed; the askers exit 5.
func TestAskCancel(t *testing.T) {
	old := pollWait
	pollWait = 1
	t.Cleanup(func() { pollWait = old })
	g := newGuestSide(t)
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "claude", "REPOSE_AGENT_WINDOW", "claude")
	cancel := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runAsk(append([]string{"--cancel"}, args...), strings.NewReader(""), &out, &errb, make(chan os.Signal))
		return code, out.String(), errb.String()
	}
	waitOpen := func(n int) []questions.Question {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if p := g.store.List(func(questions.Question) bool { return true }); len(p) == n {
				return p
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("never %d open", n)
		return nil
	}

	mine1, _, _ := ask([]string{"one?"}, make(chan os.Signal))
	mine2, _, _ := ask([]string{"two?"}, make(chan os.Signal))
	waitOpen(2)
	withEnv(t, "REPOSE_HOOK_AGENT", "codex", "REPOSE_AGENT_WINDOW", "codex")
	theirs, _, _ := ask([]string{"three?"}, make(chan os.Signal))
	waitOpen(3)
	withEnv(t, "REPOSE_HOOK_AGENT", "claude", "REPOSE_AGENT_WINDOW", "claude")
	if code, out, errb := cancel(); code != ExitOK || out != "withdrew 2 questions\n" {
		t.Fatalf("--cancel: %d %q %q", code, out, errb)
	}
	for _, d := range []<-chan int{mine1, mine2} {
		if got := waitExit(t, d); got != ExitCancelled {
			t.Fatalf("a withdrawn asker exited %d", got)
		}
	}
	left := waitOpen(1)
	if code, _, errb := cancel("0199aaaa-0000-7000-8000-000000000000"); code != ExitError || !strings.Contains(errb, "no open question") {
		t.Fatalf("--cancel unknown: %d %q", code, errb)
	}
	if code, out, _ := cancel(left[0].ID); code != ExitOK || out != "withdrew 1 question\n" {
		t.Fatalf("--cancel ID: %d %q", code, out)
	}
	if got := waitExit(t, theirs); got != ExitCancelled {
		t.Fatalf("exit %d", got)
	}
	if got, _ := g.store.Get(left[0].ID); got.Reason != questions.ReasonWithdrawn {
		t.Fatalf("reason %q", got.Reason)
	}
	if code, out, _ := cancel("--all"); code != ExitOK || out != "withdrew 0 questions\n" {
		t.Fatalf("--cancel --all: %d %q", code, out)
	}
}

// TestAskSecret is `repose-ask --secret NAME` (DECISIONS I-929): guestd
// takes it as a secret question, an answer text that arrives anyway is
// never printed or kept, and the exit says whether the secret reached
// the machine.
func TestAskSecret(t *testing.T) {
	old := pollWait
	pollWait = 1
	t.Cleanup(func() { pollWait = old })
	g := newGuestSide(t)
	dir := t.TempDir()
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "", "REPOSE_SECRETS_DIR", dir)

	t.Run("set: exit 0, nothing on stdout", func(t *testing.T) {
		done, out, errb := ask([]string{"--secret", "STRIPE_KEY", "Stripe", "dashboard"}, make(chan os.Signal))
		q := g.open(t)
		if q.Secret != "STRIPE_KEY" || q.Text != "Stripe dashboard" || len(q.Options) != 0 {
			t.Fatalf("asked %+v", q)
		}
		if err := os.WriteFile(filepath.Join(dir, "STRIPE_KEY"), []byte("sk_test_NEVER"), 0o400); err != nil {
			t.Fatal(err)
		}
		// A hostd must send no answer for it; one that does is dropped.
		if err := g.store.Answer(q.ID, questions.StateAnswered, "sk_test_NEVER"); err != nil {
			t.Fatal(err)
		}
		if c := waitExit(t, done); c != ExitOK || out.Len() != 0 || !strings.Contains(errb.String(), "STRIPE_KEY is set") {
			t.Fatalf("exit %d stdout %q stderr %q", c, out, errb)
		}
		if got, _ := g.store.Get(q.ID); got.Answer != "" {
			t.Fatalf("guestd kept an answer for a secret question: %q", got.Answer)
		}
		b, _ := os.ReadFile(filepath.Join(g.dir, q.ID+".json"))
		if strings.Contains(string(b), "NEVER") || strings.Contains(errb.String(), "NEVER") {
			t.Fatal("the value reached the question file or stderr")
		}
	})
	t.Run("answered but not on the machine: exit 1", func(t *testing.T) {
		done, out, errb := ask([]string{"--secret", "MISSING_KEY", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateAnswered, "")
		if c := waitExit(t, done); c != ExitError || out.Len() != 0 || !strings.Contains(errb.String(), "has not reached this machine") {
			t.Fatalf("exit %d stdout %q stderr %q", c, out, errb)
		}
	})
	t.Run("a hostd that drops the name: refused before anyone is asked", func(t *testing.T) {
		g.noRelay = true
		defer func() { g.noRelay = false }()
		n := len(g.asked)
		done, _, errb := ask([]string{"--secret", "KEY", "why"}, make(chan os.Signal))
		if c := waitExit(t, done); c != ExitError || !strings.Contains(errb.String(), "repose secrets set KEY") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
		if len(g.asked) != n {
			t.Fatal("the question reached hostd")
		}
	})
	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{
			{"--secret", "lower", "why"},
			{"--secret", "BASH_ENV", "why"},
			{"--secret", "KEY", "--options", "a,b", "why"},
			{"--secret", "KEY"},
			{"--cancel", "--secret", "KEY"},
		} {
			done, _, _ := ask(args, make(chan os.Signal))
			if got := waitExit(t, done); got != ExitUsage {
				t.Errorf("%v: exit %d", args, got)
			}
		}
	})
}

// TestNotifyAndAskLink is `--link URL --label TEXT` (DECISIONS I-931): it
// travels with the message or the question, and a link the rule refuses
// is exit 2 before anything is sent.
func TestNotifyAndAskLink(t *testing.T) {
	old := pollWait
	pollWait = 1
	t.Cleanup(func() { pollWait = old })
	g := newGuestSide(t)
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "claude", "REPOSE_AGENT_WINDOW", "claude")
	var out, errb bytes.Buffer
	if code := runNotify([]string{"--done", "--link", "http://localhost:8742/out/a.html", "--label", "Compare  resumes", "resume", "done"}, strings.NewReader(""), &out, &errb); code != ExitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	g.mu.Lock()
	got := strings.Join(g.messages, "\n")
	g.mu.Unlock()
	if got != "claude|claude|agent_done|resume done|http://localhost:8742/out/a.html|Compare resumes" {
		t.Fatalf("messages: %q", got)
	}
	for _, args := range [][]string{
		{"--link", "javascript:alert(1)", "x"},
		{"--link", "https://bank.example@evil.example/", "x"},
		{"--label", "no link", "x"},
		{"--link", "localhost:3000", "x"},
	} {
		errb.Reset()
		if code := runNotify(args, strings.NewReader(""), &out, &errb); code != ExitUsage || errb.Len() == 0 {
			t.Errorf("%v: exit %d %q", args, code, errb.String())
		}
	}
	g.mu.Lock()
	n := len(g.messages)
	g.mu.Unlock()
	if n != 1 {
		t.Fatalf("a refused link sent a message: %d", n)
	}

	done, _, _ := ask([]string{"--link", "https://github.com/h/r/pull/12", "--label", "PR 12", "Merge it?", "--options", "yes,no"}, make(chan os.Signal))
	q := g.open(t)
	if q.LinkURL != "https://github.com/h/r/pull/12" || q.LinkLabel != "PR 12" {
		t.Fatalf("asked %+v", q)
	}
	g.mu.Lock()
	sent := g.asked[len(g.asked)-1]
	g.mu.Unlock()
	if sent.LinkURL != q.LinkURL {
		t.Fatalf("announced %+v", sent)
	}
	_ = g.store.Answer(q.ID, questions.StateAnswered, "yes")
	if c := waitExit(t, done); c != ExitOK {
		t.Fatalf("exit %d", c)
	}
	adone, _, _ := ask([]string{"--link", "ftp://x.example/", "q?"}, make(chan os.Signal))
	if c := waitExit(t, adone); c != ExitUsage {
		t.Fatalf("bad link on ask: exit %d", c)
	}
}

// TestAskWaitsForASlowGuestd is ENG-105, found on a published build on an
// M4 Mac: `repose-ask --timeout 3m` exited non-zero in seconds with
// "guestd is not answering", while the question reached the owner and
// `repose reply` answered it -- so the agent carried on as if the owner
// had said nothing. The only deadline that may end an ask is the user's
// own --timeout.
func TestAskWaitsForASlowGuestd(t *testing.T) {
	old := pollWait
	pollWait = 1
	t.Cleanup(func() { pollWait = old })
	g := newGuestSide(t)
	// guestd opens the question, then takes longer than the hook POST's
	// old 3 s constant to answer the asker.
	g.slowEmit = 5 * time.Second
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")

	start := time.Now()
	done, out, errb := ask([]string{"Drop the legacy table?", "--timeout", "3m"}, make(chan os.Signal))
	q := g.open(t)
	if err := g.store.Answer(q.ID, questions.StateAnswered, "yes"); err != nil {
		t.Fatal(err)
	}
	code := waitExit(t, done)
	t.Logf("exit %d after %s; stdout %q stderr %q", code, time.Since(start).Round(100*time.Millisecond), out, errb)
	if code != ExitOK || out.String() != "yes\n" {
		t.Fatalf("exit %d stdout %q stderr %q, want 0 and the answer", code, out, errb)
	}
	if n := g.distinctAsked(); n != 1 {
		t.Fatalf("%d questions opened, want exactly one", n)
	}
}

// TestAskSaysWhetherTheQuestionWasEverAsked is the second half of
// ENG-105 (DECISIONS I-1406). Exit 1 used to mean both "the question was
// never asked" and "the question is open and nobody is waiting for it",
// which a caller cannot tell apart -- and an agent that reads the second
// as the first carries on as if the owner had said nothing.
func TestAskSaysWhetherTheQuestionWasEverAsked(t *testing.T) {
	oldPoll, oldLost, oldRetry := pollWait, LostAfter, retryEvery
	pollWait, LostAfter, retryEvery = 1, time.Second, 50*time.Millisecond
	t.Cleanup(func() { pollWait, LostAfter, retryEvery = oldPoll, oldLost, oldRetry })

	t.Run("never asked is 1", func(t *testing.T) {
		// No guestd at that path, and none arrives within the budget.
		withEnv(t, "REPOSE_HOOK_SOCKET", filepath.Join(t.TempDir(), "absent.sock"),
			"REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")
		done, out, errb := ask([]string{"q?", "--timeout", "3m"}, make(chan os.Signal))
		code := waitExit(t, done)
		if code != ExitError || out.Len() != 0 || !strings.Contains(errb.String(), "is not answering") {
			t.Fatalf("exit %d stdout %q stderr %q, want 1 and that guestd is not answering", code, out, errb)
		}
		if strings.Contains(errb.String(), "asked ") {
			t.Fatalf("it said it asked a question when none was opened: %q", errb)
		}
	})

	t.Run("asked and open with nothing waiting is 7", func(t *testing.T) {
		g := newGuestSide(t)
		withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")
		done, out, errb := ask([]string{"q?", "--timeout", "3m"}, make(chan os.Signal))
		q := g.open(t)
		// guestd goes away while the question is open and unanswered:
		// the owner still has it, and may still answer it.
		_ = g.srv.Close(context.Background())
		code := waitExit(t, done)
		if code != ExitAskedNotAnswered || out.Len() != 0 {
			t.Fatalf("exit %d stdout %q stderr %q, want %d", code, out, errb, ExitAskedNotAnswered)
		}
		// The id is how the caller withdraws it or names it to a human.
		if !strings.Contains(errb.String(), q.ID) || !strings.Contains(errb.String(), "unanswered") {
			t.Fatalf("stderr %q names neither the question nor its state", errb)
		}
		if got, _ := g.store.Get(q.ID); got.State != questions.StateOpen {
			t.Fatalf("the question was closed behind the owner's back: %+v", got)
		}
	})
}

// TestAskAdoptsItsOwnOpenQuestion: when the answer to the open is lost,
// the question may already be open. Asking again would put the same
// question to the owner twice; reporting failure is ENG-105. The asker
// takes up the one it already asked.
func TestAskAdoptsItsOwnOpenQuestion(t *testing.T) {
	oldPoll, oldCall := pollWait, AskCall
	pollWait, AskCall = 1, 300*time.Millisecond
	t.Cleanup(func() { pollWait, AskCall = oldPoll, oldCall })
	g := newGuestSide(t)
	// The question is open before this sleep; only the answer to the
	// POST is lost, which is the race the fix is about.
	g.slowEmit = time.Second
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")

	done, out, errb := askWatched([]string{"Drop the legacy table?", "--timeout", "3m"})
	q := g.open(t)
	// The owner answers after the asker has taken the question up, as a
	// human answering in 12 to 20 s does.
	waitForLine(t, errb, "asked "+q.ID)
	if err := g.store.Answer(q.ID, questions.StateAnswered, "yes"); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, done); code != ExitOK || out.String() != "yes\n" {
		t.Fatalf("exit %d stdout %q stderr %q, want 0 and the answer", code, out, errb.String())
	}
	if n := g.distinctAsked(); n != 1 {
		t.Fatalf("%d questions opened, want exactly one: the owner was asked twice", n)
	}
}

// TestAskTakesUpItsQuestionWhenTheOpenRanOutOfTime: with a --timeout
// shorter than the open takes, the budget for opening is gone before any
// POST is answered. The question may still be open, and the owner may
// be reading it, so the asker takes it up rather than report it unasked
// (ENG-105, DECISIONS I-1404).
func TestAskTakesUpItsQuestionWhenTheOpenRanOutOfTime(t *testing.T) {
	oldPoll, oldCall := pollWait, AskCall
	pollWait, AskCall = 1, 30*time.Second
	t.Cleanup(func() { pollWait, AskCall = oldPoll, oldCall })
	g := newGuestSide(t)
	g.slowEmit = 5 * time.Second
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")

	// The whole budget for the open is 2 s, which runs out while
	// guestd's POST handler is still in the question's announcement.
	done, out, errb := askWatched([]string{"Drop the legacy table?", "--timeout", "2s"})
	q := g.open(t)
	waitForLine(t, errb, "asked "+q.ID)
	if err := g.store.Answer(q.ID, questions.StateAnswered, "yes"); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, done); code != ExitOK || out.String() != "yes\n" {
		t.Fatalf("exit %d stdout %q stderr %q, want 0 and the answer", code, out, errb.String())
	}
	if n := g.distinctAsked(); n != 1 {
		t.Fatalf("%d questions opened, want exactly one", n)
	}
}

// TestAskInterruptedWhileOpening: the open may now take minutes, so a
// Ctrl-C during it has to land rather than wait out the budget, and if
// an abandoned attempt opened a question the interrupt takes it back.
func TestAskInterruptedWhileOpening(t *testing.T) {
	oldLost, oldRetry := LostAfter, retryEvery
	LostAfter, retryEvery = 2*time.Minute, 50*time.Millisecond
	t.Cleanup(func() { LostAfter, retryEvery = oldLost, oldRetry })

	t.Run("no guestd, nothing asked", func(t *testing.T) {
		withEnv(t, "REPOSE_HOOK_SOCKET", filepath.Join(t.TempDir(), "absent.sock"),
			"REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")
		sigs := make(chan os.Signal, 1)
		done, _, errb := ask([]string{"q?", "--timeout", "3m"}, sigs)
		time.Sleep(150 * time.Millisecond) // it is retrying the open
		sigs <- syscall.SIGINT
		if code := waitExit(t, done); code != ExitInterrupted {
			t.Fatalf("exit %d stderr %q, want %d", code, errb, ExitInterrupted)
		}
		if !strings.Contains(errb.String(), "no question was asked") {
			t.Fatalf("stderr %q does not say that nothing was asked", errb)
		}
	})

	t.Run("an abandoned open is taken back", func(t *testing.T) {
		oldCall := AskCall
		AskCall = 200 * time.Millisecond
		t.Cleanup(func() { AskCall = oldCall })
		g := newGuestSide(t)
		g.slowEmit = 3 * time.Second
		withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "")
		sigs := make(chan os.Signal, 1)
		done, _, errb := ask([]string{"q?", "--timeout", "3m"}, sigs)
		q := g.open(t)
		sigs <- syscall.SIGINT
		if code := waitExit(t, done); code != ExitInterrupted {
			t.Fatalf("exit %d stderr %q, want %d", code, errb, ExitInterrupted)
		}
		if got, _ := g.store.Get(q.ID); got.State != questions.StateCancelled || got.Reason != questions.ReasonInterrupted {
			t.Fatalf("the question the owner holds after ^C: %+v", got)
		}
	})
}
