package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/questions"
)

func quietLog() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

type sinkRecorder struct {
	mu   sync.Mutex
	rows []string
}

func (s *sinkRecorder) sink(agent, window, kind, summary string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, strings.Join([]string{agent, window, kind, summary}, "|"))
}

func (s *sinkRecorder) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rows...)
}

func newHookServer(t *testing.T, resolve WindowResolver) (*Server, *sinkRecorder, *http.Client) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hooks.sock")
	rec := &sinkRecorder{}
	// The test process is not root, so it cannot chown the socket to the dev
	// group; the mode and ownership are asserted in the NixOS VM test.
	s := NewServer(path, -1, rec.sink, resolve, quietLog())
	if err := s.Listen(); err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = s.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Close(ctx)
	})

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
		},
	}
	return s, rec, client
}

func post(t *testing.T, c *http.Client, body string) *http.Response {
	t.Helper()
	resp, err := c.Post("http://guestd/", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestHookAccepted(t *testing.T) {
	_, rec, c := newHookServer(t, nil)
	resp := post(t, c, `{"agent":"claude","kind":"completed","summary":"done","window":"claude"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	if got := rec.all(); len(got) != 1 || got[0] != "claude|claude|completed|done" {
		t.Fatalf("relayed = %v", got)
	}
}

func TestHookSocketModeIs0660(t *testing.T) {
	s, _, _ := newHookServer(t, nil)
	fi, err := os.Stat(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode = %o, want 660 so only the dev group may post", fi.Mode().Perm())
	}
}

func TestHookRejections(t *testing.T) {
	_, rec, c := newHookServer(t, nil)
	cases := map[string]string{
		"malformed json": `{"agent":`,
		"unknown agent":  `{"agent":"aider","kind":"completed"}`,
		"unknown kind":   `{"agent":"claude","kind":"thinking"}`,
	}
	for name, body := range cases {
		resp := post(t, c, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, resp.StatusCode)
		}
	}
	if got := rec.all(); len(got) != 0 {
		t.Fatalf("a rejected hook was relayed: %v", got)
	}
}

func TestHookMethodNotAllowed(t *testing.T) {
	_, _, c := newHookServer(t, nil)
	resp, err := c.Get("http://guestd/")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // test
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", resp.StatusCode)
	}
}

func TestSummaryIsTruncatedAtTheCap(t *testing.T) {
	_, rec, c := newHookServer(t, nil)
	body, err := json.Marshal(Payload{
		Agent: "codex", Kind: "completed", Window: "codex",
		Summary: strings.Repeat("x", SummaryCap+500),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := post(t, c, string(body))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	parts := strings.SplitN(rec.all()[0], "|", 4)
	if len(parts[3]) != SummaryCap {
		t.Fatalf("summary length = %d, want %d", len(parts[3]), SummaryCap)
	}
}

func TestWindowIsEmptyOutsideTmux(t *testing.T) {
	// No window in the payload, and the resolver cannot find one (a herdr
	// pane, a script): the event still reaches the sink, because a
	// notification the user does not get is worse than one with a less
	// precise window, and the window stays empty so the sink does not take
	// the agent's name for a tmux window.
	_, rec, c := newHookServer(t, func(context.Context, string) (string, error) {
		return "", os.ErrNotExist
	})
	post(t, c, `{"agent":"pi","kind":"needs_input","summary":"?"}`)
	got := rec.all()
	if len(got) != 1 || !strings.HasPrefix(got[0], "pi||needs_input|") {
		t.Fatalf("relayed = %v", got)
	}
}

// TestHelperPost is not a test. It is the child process
// TestWindowIsResolvedFromTheCallersPane runs so that the peer of the socket
// is a process with a TMUX_PANE this test chose, which is the only way to
// exercise the SO_PEERCRED path deterministically.
func TestHelperPost(t *testing.T) {
	if os.Getenv("REPOSE_HOOK_HELPER") != "1" {
		t.Skip("helper process")
	}
	socket := os.Getenv("REPOSE_HOOK_SOCKET")
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		},
	}
	resp, err := client.Post("http://guestd/", "application/json",
		strings.NewReader(`{"agent":"claude","kind":"completed","summary":"ok"}`))
	if err != nil {
		t.Fatalf("helper post: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // helper
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("helper status = %d", resp.StatusCode)
	}
}

func TestWindowIsResolvedFromTheCallersPane(t *testing.T) {
	var (
		mu      sync.Mutex
		gotPane string
	)
	s, rec, _ := newHookServer(t, func(_ context.Context, pane string) (string, error) {
		mu.Lock()
		gotPane = pane
		mu.Unlock()
		return "claude-2", nil
	})

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperPost$", "-test.v")
	cmd.Env = append(os.Environ(),
		"REPOSE_HOOK_HELPER=1",
		"REPOSE_HOOK_SOCKET="+s.Addr(),
		"TMUX_PANE=%7",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper process: %v\n%s", err, out)
	}

	mu.Lock()
	pane := gotPane
	mu.Unlock()
	if pane != "%7" {
		t.Fatalf("pane = %q, want %%7 read from the caller's own environment through SO_PEERCRED", pane)
	}
	got := rec.all()
	if len(got) != 1 || !strings.HasPrefix(got[0], "claude|claude-2|") {
		t.Fatalf("relayed = %v, want the resolved window", got)
	}
}

func TestOversizedBodyIsRejected(t *testing.T) {
	_, rec, c := newHookServer(t, nil)
	var b bytes.Buffer
	b.WriteString(`{"agent":"claude","kind":"completed","summary":"`)
	b.WriteString(strings.Repeat("x", 128<<10))
	b.WriteString(`"}`)
	resp, err := c.Post("http://guestd/", "application/json", &b)
	if err == nil {
		defer resp.Body.Close() //nolint:errcheck // test
		if resp.StatusCode == http.StatusNoContent {
			t.Fatal("a body larger than the reader's limit was accepted")
		}
	}
	if got := rec.all(); len(got) != 0 {
		t.Fatalf("an oversized hook was relayed: %v", got)
	}
}

func TestCloseRemovesTheSocket(t *testing.T) {
	s, _, _ := newHookServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(s.Addr()); !os.IsNotExist(err) {
		t.Fatal("the socket was left behind, so a restart would fail to bind")
	}
}

// fakeProc writes a /proc tree in which the test process's parent chain
// is self -> 400 (bash) -> 300 (.claude-wrapped, starttime 777) -> 1.
func fakeProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(pid int, comm string, ppid int, start int) {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Fields after the comm: state ppid pgrp session tty tpgid flags
		// minflt cminflt majflt cmajflt utime stime cutime cstime priority
		// nice threads itrealvalue starttime.
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, comm, ppid, start)
		_ = os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644)
	}
	write(os.Getpid(), "hooks.test", 400, 900)
	write(400, "bash", 300, 800)
	write(300, ".claude-wrapped", 1, 777)
	return root
}

func TestAgentProcIsTheNearestAgentAncestor(t *testing.T) {
	root := fakeProc(t)
	if got := agentProc(root, os.Getpid(), "claude"); got != "300:777" {
		t.Fatalf("agentProc = %q, want 300:777", got)
	}
	if got := agentProc(root, os.Getpid(), "codex"); got != "" {
		t.Fatalf("a codex caller under claude = %q, want none", got)
	}
	if got := agentProc(root, os.Getpid(), "shell"); got != "" {
		t.Fatalf("shell = %q, want none", got)
	}
	// Gemini CLI: node, whose comm is MainThread; the exe link says node.
	_ = os.WriteFile(filepath.Join(root, "300", "stat"), []byte("300 (MainThread) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 777 0 0\n"), 0o644)
	if err := os.Symlink("/nix/store/x-nodejs/bin/node", filepath.Join(root, "300", "exe")); err != nil {
		t.Fatal(err)
	}
	if got := agentProc(root, os.Getpid(), "gemini"); got != "300:777" {
		t.Fatalf("gemini as node = %q", got)
	}
}

// TestPromptClosesTheCallersQuestions (I-690): a prompt hook closes the
// open questions of the agent process it runs under, as terminal, and
// is passed to the sink as kind prompt without its text.
func TestPromptClosesTheCallersQuestions(t *testing.T) {
	s, rec, c := newHookServer(t, nil)
	s.SetProcRoot(fakeProc(t))
	var mu sync.Mutex
	var emitted []questions.Question
	store := questions.New(t.TempDir(), func(q questions.Question) { mu.Lock(); emitted = append(emitted, q); mu.Unlock() }, quietLog(), nil)
	s.EnableAsk(store, rec.sink)
	mine, _ := store.Open("claude", "claude", "300:777", "q", nil, 0)
	other, _ := store.Open("claude", "claude-2", "301:1", "q", nil, 0)

	resp := post(t, c, `{"agent":"claude","kind":"prompt","summary":"secret prompt text","window":"claude"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got, _ := store.Get(mine.ID); got.State != questions.StateCancelled || got.Reason != questions.ReasonTerminal {
		t.Fatalf("mine = %+v", got)
	}
	if got, _ := store.Get(other.ID); !got.Open() {
		t.Fatalf("another agent's question closed: %+v", got)
	}
	if got := rec.all(); len(got) != 1 || got[0] != "claude|claude|prompt|" {
		t.Fatalf("sink = %v, want the prompt without its text", got)
	}
}

// TestPromptLeavesAGrantAskOpen (I-2068): a prompt closes the agent's
// plain question as terminal and leaves its grant question open, since
// nothing typed in a terminal grants access. Both prompt paths: a
// window's agent, and an agent with no terminal.
func TestPromptLeavesAGrantAskOpen(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"window", `{"agent":"claude","kind":"prompt","summary":"go ahead","window":"claude"}`},
		{"windowless", `{"agent":"claude","kind":"prompt","summary":"go ahead"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec, c := newHookServer(t, nil)
			if tc.name == "window" {
				s.SetProcRoot(fakeProc(t))
			} else {
				s.SetProcRoot(desktopProc(t))
				s.SetAgentSink((&agentRecorder{}).sink)
			}
			store := questions.New(t.TempDir(), func(questions.Question) {}, quietLog(), nil)
			s.EnableAsk(store, rec.sink)
			plain, _ := store.Open("claude", "claude", "300:777", "which branch?", nil, 0)
			grant, _, err := store.OpenAsk(questions.Question{Agent: "claude", Window: "claude", AgentProc: "300:777",
				Text: "read the issues", Grant: "github"}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if resp := post(t, c, tc.body); resp.StatusCode != http.StatusNoContent {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			if got, _ := store.Get(plain.ID); got.State != questions.StateCancelled || got.Reason != questions.ReasonTerminal {
				t.Fatalf("plain question = %+v, want cancelled as terminal", got)
			}
			if got, _ := store.Get(grant.ID); !got.Open() {
				t.Fatalf("grant question = state %q reason %q, want open", got.State, got.Reason)
			}
		})
	}
}

// TestPromptFallsBackToTheWindow: with no agent ancestor, a prompt closes
// the questions asked from its window.
func TestPromptFallsBackToTheWindow(t *testing.T) {
	s, rec, c := newHookServer(t, nil)
	store := questions.New(t.TempDir(), func(questions.Question) {}, quietLog(), nil)
	s.EnableAsk(store, rec.sink)
	s.SetProcRoot(t.TempDir())
	inWin, _ := store.Open("claude", "claude", "", "q", nil, 0)
	elsewhere, _ := store.Open("claude", "claude-2", "", "q", nil, 0)
	post(t, c, `{"agent":"claude","kind":"prompt","window":"claude"}`)
	if got, _ := store.Get(inWin.ID); got.Reason != questions.ReasonTerminal {
		t.Fatalf("window match = %+v", got)
	}
	if got, _ := store.Get(elsewhere.ID); !got.Open() {
		t.Fatalf("another window's question closed: %+v", got)
	}
}

// TestOpenAnswersAfterSlowWork is the guestd half of ENG-105: opening a
// question is real work (a tmpfs write, the window lookup, the relay to
// hostd), and the hook socket's own write deadline must not be shorter
// than that work can take on a loaded guest. When it is, guestd holds
// the question the owner will answer and cannot tell the asker its id.
func TestOpenAnswersAfterSlowWork(t *testing.T) {
	old := WriteWait
	WriteWait = 300 * time.Millisecond
	t.Cleanup(func() { WriteWait = old })

	s, _, client := newHookServer(t, nil)
	store := questions.New(t.TempDir(), func(questions.Question) {
		time.Sleep(time.Second) // longer than WriteWait, shorter than OpenWait
	}, quietLog(), nil)
	s.EnableAsk(store, func(string, string, string, string) {})

	body, _ := json.Marshal(AskPayload{Agent: "claude", Text: "Drop the legacy table?", TimeoutS: 180})
	resp, err := client.Post("http://guestd/ask", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the asker never got the answer to its open: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // test
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the answer to the open was cut off: %v", err)
	}
	var st AskState
	if resp.StatusCode != http.StatusCreated || json.Unmarshal(out, &st) != nil || st.ID == "" {
		t.Fatalf("POST /ask answered %d %q", resp.StatusCode, out)
	}
	if q, err := store.Get(st.ID); err != nil || q.State != questions.StateOpen {
		t.Fatalf("the question guestd answered with is not open: %+v %v", q, err)
	}
}

// TestRetriedOpenAsksOnce: an asker whose POST /ask got no answer sends
// it again with the same request_id. guestd answers with the question it
// already opened. Without this the owner is asked the same question
// twice, once for every attempt (ENG-105, DECISIONS I-1404).
func TestRetriedOpenAsksOnce(t *testing.T) {
	s, _, client := newHookServer(t, nil)
	var opened []string
	store := questions.New(t.TempDir(), func(q questions.Question) { opened = append(opened, q.ID) }, quietLog(), nil)
	s.EnableAsk(store, func(string, string, string, string) {})

	post := func() AskState {
		t.Helper()
		body, _ := json.Marshal(AskPayload{Agent: "claude", Text: "Drop the legacy table?", TimeoutS: 180, RequestID: "01a1f600-0000-7000-8000-000000000001"})
		resp, err := client.Post("http://guestd/ask", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close() //nolint:errcheck // test
		var st AskState
		if err := json.NewDecoder(resp.Body).Decode(&st); err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST /ask answered %d: %v", resp.StatusCode, err)
		}
		return st
	}

	first, second := post(), post()
	if first.ID == "" || second.ID != first.ID {
		t.Fatalf("the retry opened %q, the first %q: the owner was asked twice", second.ID, first.ID)
	}
	if len(opened) != 1 {
		t.Fatalf("%d questions announced to the owner, want 1: %v", len(opened), opened)
	}
	// A different request id is a different question.
	body, _ := json.Marshal(AskPayload{Agent: "claude", Text: "Drop the legacy table?", TimeoutS: 180, RequestID: "01a1f600-0000-7000-8000-000000000002"})
	resp, err := client.Post("http://guestd/ask", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test
	var third AskState
	_ = json.NewDecoder(resp.Body).Decode(&third)
	if third.ID == first.ID || len(opened) != 2 {
		t.Fatalf("a second question was not opened: %q, announced %v", third.ID, opened)
	}
}

// TestHookSinkReceivesSessionID verifies DECISIONS I-2584: SetHookSink forwards
// the payload's session_id on prompt, resume, session_start, session_end,
// completed, error, and needs_input hooks, and returning false from HookSink
// gates SetRelayObserver without TOCTOU races.
func TestHookSinkReceivesSessionID(t *testing.T) {
	s, _, c := newHookServer(t, nil)
	var mu sync.Mutex
	var got []string
	var relayGot []string
	var sessGot []string
	s.SetHookSink(func(agent, window, kind, summary, sessionID string) bool {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, strings.Join([]string{agent, window, kind, summary, sessionID}, "|"))
		// Simulate absorbed non-root subagent completion returning false.
		return kind != "completed" || sessionID != "conv-child"
	})
	s.SetRelayObserver(func(_ int, window, kind, summary string) {
		mu.Lock()
		defer mu.Unlock()
		relayGot = append(relayGot, strings.Join([]string{window, kind, summary}, "|"))
	})
	s.SetSessionSink(func(window, _, sessionID string) {
		mu.Lock()
		defer mu.Unlock()
		sessGot = append(sessGot, window+"|"+sessionID)
	})

	payloads := []string{
		`{"agent":"agy","kind":"prompt","window":"agy","session_id":"conv-parent"}`,
		`{"agent":"agy","kind":"resume","window":"agy","session_id":"conv-child"}`,
		`{"agent":"agy","kind":"completed","window":"agy","summary":"sub","session_id":"conv-child"}`,
		`{"agent":"agy","kind":"needs_input","window":"agy","summary":"ask","session_id":"conv-parent"}`,
		`{"agent":"agy","kind":"error","window":"agy","summary":"err","session_id":"conv-parent"}`,
		`{"agent":"claude","kind":"session_start","window":"claude","session_id":"conv-start"}`,
		`{"agent":"claude","kind":"session_end","window":"claude","session_id":"conv-start"}`,
	}
	for _, p := range payloads {
		resp := post(t, c, p)
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("post %s: status = %d, want 204", p, resp.StatusCode)
		}
	}

	want := []string{
		"agy|agy|prompt||conv-parent",
		"agy|agy|resume||conv-child",
		"agy|agy|completed|sub|conv-child",
		"agy|agy|needs_input|ask|conv-parent",
		"agy|agy|error|err|conv-parent",
		"claude|claude|session_start||conv-start",
		"claude|claude|session_end||conv-start",
	}
	wantRelay := []string{
		"agy|prompt|",
		"agy|resume|",
		"agy|needs_input|ask",
		"agy|error|err",
		"claude|session_start|",
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(want) {
		t.Fatalf("got %d hooks %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("hook %d = %q, want %q", i, got[i], want[i])
		}
	}
	if len(relayGot) != len(wantRelay) {
		t.Fatalf("relay observer got %v, want %v", relayGot, wantRelay)
	}
	for i := range wantRelay {
		if relayGot[i] != wantRelay[i] {
			t.Errorf("relay %d = %q, want %q", i, relayGot[i], wantRelay[i])
		}
	}
	// SessionEnd must not overwrite sessionSink.
	for _, row := range sessGot {
		if row == "claude|conv-start" {
			// Should appear once (from session_start), not twice.
			continue
		}
	}
	countStart := 0
	for _, row := range sessGot {
		if row == "claude|conv-start" {
			countStart++
		}
	}
	if countStart != 1 {
		t.Fatalf("claude|conv-start recorded %d times in sessionSink (%v), want 1", countStart, sessGot)
	}
}

// TestAWaitingAskDoesNotHoldTheEnd: the next guestd serves only when this one has
// ended, so a poll of 25 s would leave the machine without one for as long.
func TestAWaitingAskDoesNotHoldTheEnd(t *testing.T) {
	s, _, client := newHookServer(t, nil)
	store := questions.New(t.TempDir(), func(questions.Question) {}, quietLog(), nil)
	s.EnableAsk(store, func(string, string, string, string) {})
	q, err := store.Open("claude", "", "", "Drop the legacy table?", nil, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan AskState, 1)
	go func() {
		var st AskState
		if resp, err := client.Get("http://guestd/ask/" + q.ID + "?wait=25"); err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&st)
			_ = resp.Body.Close()
		}
		got <- st
	}()
	time.Sleep(200 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal("the poll held the end:", err)
	}
	if st := <-got; st.State != questions.StateOpen {
		t.Fatalf("the asker heard %+v", st)
	}
}
