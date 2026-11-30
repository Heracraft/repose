package hooks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/heracraft/repose/internal/guestd/questions"
)

// desktopProc writes a /proc tree shaped like Claude Desktop's on
// shule-id (ENG-255): self (the hook) -> 400 sh -> 300 "2.1.330-3cc8a86"
// (Desktop's version-named CLI) -> 200 server -> 1.
func desktopProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(pid int, comm string, ppid, start int) {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, comm, ppid, start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(os.Getpid(), "repose-hook", 400, 900)
	write(400, "sh", 300, 850)
	write(300, "2.1.330-3cc8a86", 200, 777)
	write(200, "server", 1, 700)
	return root
}

func TestAgentOrAncestorFindsDesktopsCLI(t *testing.T) {
	root := desktopProc(t)
	if got := agentOrAncestor(root, os.Getpid(), "claude"); got != "300:777" {
		t.Fatalf("agentOrAncestor = %q, want Desktop's CLI 300:777", got)
	}
	// The binary walk still wins where it finds the agent.
	if got := agentOrAncestor(fakeProc(t), os.Getpid(), "claude"); got != "300:777" {
		t.Fatalf("a nix claude = %q", got)
	}
	if got := agentOrAncestor(root, os.Getpid(), "aider"); got != "" {
		t.Fatalf("an unknown agent = %q, want none", got)
	}
}

func TestAgentOrAncestorStopsAtALoginOrAService(t *testing.T) {
	root := desktopProc(t)
	for _, comm := range []string{"sshd-session", "systemd", "tmux: server", "guestd"} {
		stat := fmt.Sprintf("300 (%s) S 200 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 777 0 0\n", comm)
		if err := os.WriteFile(filepath.Join(root, "300", "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := agentOrAncestor(root, os.Getpid(), "claude"); got != "" {
			t.Errorf("a hook run from a shell under %q = %q, want no agent", comm, got)
		}
	}
}

type agentRecorder struct {
	mu   sync.Mutex
	rows []AgentHook
}

func (a *agentRecorder) sink(h AgentHook) { a.mu.Lock(); a.rows = append(a.rows, h); a.mu.Unlock() }
func (a *agentRecorder) all() []AgentHook {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]AgentHook(nil), a.rows...)
}

// TestWindowlessHooksGoToTheAgentSink (I-1676): a hook from no tmux pane
// goes to the agent sink with its process, session id and inbox; the
// prompt's text and a session hook's summary are dropped; a prompt
// closes the questions asked from that process. Nothing reaches the old
// sink.
func TestWindowlessHooksGoToTheAgentSink(t *testing.T) {
	s, rec, c := newHookServer(t, nil)
	s.SetProcRoot(desktopProc(t))
	ar := &agentRecorder{}
	s.SetAgentSink(ar.sink)
	store := questions.New(t.TempDir(), func(questions.Question) {}, quietLog(), nil)
	s.EnableAsk(store, rec.sink)
	mine, _ := store.Open("claude", "", "300:777", "q", nil, 0)

	for _, body := range []string{
		`{"agent":"claude","kind":"session_start","summary":"x","session_id":"08b87fc9-c37a-4bc4-b0af-a55bc5dfc98a"}`,
		`{"agent":"claude","kind":"prompt","summary":"secret prompt text","inbox":"/tmp/cc/inbox.sock"}`,
		`{"agent":"claude","kind":"completed","summary":"done"}`,
		`{"agent":"claude","kind":"session_end"}`,
	} {
		if resp := post(t, c, body); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("%s: status = %d", body, resp.StatusCode)
		}
	}
	got := ar.all()
	want := []AgentHook{
		{Agent: "claude", Kind: KindSessionStart, Proc: "300:777", SessionID: "08b87fc9-c37a-4bc4-b0af-a55bc5dfc98a", AppCLI: true},
		{Agent: "claude", Kind: KindPrompt, Proc: "300:777", Inbox: "/tmp/cc/inbox.sock", AppCLI: true},
		{Agent: "claude", Kind: "completed", Proc: "300:777", Summary: "done", AppCLI: true},
		{Agent: "claude", Kind: KindSessionEnd, Proc: "300:777", AppCLI: true},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("agent sink =\n %v\nwant\n %v", got, want)
	}
	if q, _ := store.Get(mine.ID); q.Open() {
		t.Fatalf("the prompt left its process's question open: %+v", q)
	}
	if rows := rec.all(); len(rows) != 0 {
		t.Fatalf("the old sink got %v", rows)
	}
}

// TestWindowedSessionHooks: a window's SessionStart reaches the sink
// with no summary, since it is what marks a Claude Code at its prompt
// (cr-say P2-2, I-1764); its SessionEnd goes nowhere; a window's
// completion is unchanged; neither reaches the agent registry.
func TestWindowedSessionHooks(t *testing.T) {
	s, rec, c := newHookServer(t, nil)
	s.SetProcRoot(desktopProc(t))
	ar := &agentRecorder{}
	s.SetAgentSink(ar.sink)
	post(t, c, `{"agent":"claude","kind":"session_start","window":"claude"}`)
	post(t, c, `{"agent":"claude","kind":"session_end","window":"claude"}`)
	post(t, c, `{"agent":"claude","kind":"completed","summary":"done","window":"claude"}`)
	if got := rec.all(); len(got) != 2 || got[0] != "claude|claude|session_start|" || got[1] != "claude|claude|completed|done" {
		t.Fatalf("old sink = %v", got)
	}
	if got := ar.all(); len(got) != 0 {
		t.Fatalf("agent sink = %v, want nothing from a window", got)
	}
}

// TestDesktopAskClosesOnItsNextPrompt (ENG-258, I-1768): a repose-ask
// from Desktop's version-named CLI is recorded under that CLI's process,
// the one its windowless prompt hook names, so the next prompt typed in
// Desktop closes it. A repose-ask that could not name its agent (no
// REPOSE_HOOK_AGENT in Desktop's shell, and no "claude" among its
// parents) is found through the registry and attributed to claude.
func TestDesktopAskClosesOnItsNextPrompt(t *testing.T) {
	for _, tc := range []struct{ name, agent string }{{"named", "claude"}, {"unnamed", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec, c := newHookServer(t, nil)
			s.SetProcRoot(desktopProc(t))
			s.SetAgentSink((&agentRecorder{}).sink)
			s.SetAgentLookup(func(proc string) string {
				if proc == "300:777" {
					return "claude"
				}
				return ""
			})
			store := questions.New(t.TempDir(), func(questions.Question) {}, quietLog(), nil)
			s.EnableAsk(store, rec.sink)

			resp, err := c.Post("http://guestd/ask", "application/json",
				strings.NewReader(`{"agent":"`+tc.agent+`","text":"which branch?","timeout_s":600}`))
			if err != nil {
				t.Fatal(err)
			}
			var st AskState
			_ = json.NewDecoder(resp.Body).Decode(&st)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("ask status = %d", resp.StatusCode)
			}
			q, _ := store.Get(st.ID)
			if q.AgentProc != "300:777" || q.Agent != "claude" {
				t.Fatalf("question asked from Desktop = agent %q proc %q, want claude under 300:777", q.Agent, q.AgentProc)
			}
			post(t, c, `{"agent":"claude","kind":"prompt"}`)
			if q, _ := store.Get(st.ID); q.Open() || q.Reason != questions.ReasonTerminal {
				t.Fatalf("Desktop's next prompt left its question %+v", q)
			}
		})
	}
}

// TestAskInAWindowKeepsTheBinaryWalk: in a tmux window, an ask under no
// agent binary keeps an empty process key, so the window's prompt still
// closes it by window (I-690).
func TestAskInAWindowKeepsTheBinaryWalk(t *testing.T) {
	s, rec, c := newHookServer(t, nil)
	s.SetProcRoot(desktopProc(t))
	store := questions.New(t.TempDir(), func(questions.Question) {}, quietLog(), nil)
	s.EnableAsk(store, rec.sink)
	resp, err := c.Post("http://guestd/ask", "application/json", strings.NewReader(`{"agent":"claude","window":"claude","text":"q","timeout_s":600}`))
	if err != nil {
		t.Fatal(err)
	}
	var st AskState
	_ = json.NewDecoder(resp.Body).Decode(&st)
	_ = resp.Body.Close()
	if q, _ := store.Get(st.ID); q.AgentProc != "" || q.Window != "claude" {
		t.Fatalf("windowed ask = %+v, want no process and window claude", q)
	}
}

// TestRemoteControlSessionHooksGoToTheRegistry (ENG-259, I-1772): a hook
// from a claude process under the window's own claude (a session Remote
// Control's server spawned, which inherits the server's TMUX_PANE) goes
// to the agent sink under its own process; a hook from the window's own
// agent stays the window's, and its conversation id goes to the session
// sink with its process.
func TestRemoteControlSessionHooksGoToTheRegistry(t *testing.T) {
	root := t.TempDir()
	write := func(pid int, comm string, ppid, start int) {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, comm, ppid, start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(os.Getpid(), "repose-hook", 400, 900)
	write(400, "sh", 140, 850)
	write(140, "claude", 101, 40)
	write(101, "claude", 100, 11)
	write(100, "bash", 1, 10)

	s, rec, c := newHookServer(t, nil)
	s.SetProcRoot(root)
	ar := &agentRecorder{}
	s.SetAgentSink(ar.sink)
	windowAgent := "101:11"
	s.SetWindowProc(func(w string) string {
		if w == "remote-control" {
			return windowAgent
		}
		return ""
	})
	var sessions []string
	s.SetSessionSink(func(w, proc, id string) { sessions = append(sessions, w+"|"+proc+"|"+id) })

	post(t, c, `{"agent":"claude","kind":"prompt","window":"remote-control","session_id":"aaaa-1"}`)
	if got := ar.all(); len(got) != 1 || got[0].Proc != "140:40" || got[0].Kind != KindPrompt || got[0].SessionID != "aaaa-1" || !got[0].InWindow || got[0].AppCLI {
		t.Fatalf("agent sink = %v, want the session's prompt under 140:40", got)
	}
	if got := rec.all(); len(got) != 0 {
		t.Fatalf("the window sink got %v", got)
	}
	if len(sessions) != 0 {
		t.Fatalf("a session's id went to the window: %v", sessions)
	}

	// The same hook from the window's own agent.
	windowAgent = "140:40"
	post(t, c, `{"agent":"claude","kind":"prompt","window":"remote-control","session_id":"bbbb-2"}`)
	if got := rec.all(); len(got) != 1 || got[0] != "claude|remote-control|prompt|" {
		t.Fatalf("window sink = %v", got)
	}
	if len(sessions) != 1 || sessions[0] != "remote-control|140:40|bbbb-2" {
		t.Fatalf("session sink = %v", sessions)
	}
}

// TestGeminisRelaunchStaysItsWindow (I-1772): Gemini CLI relaunches
// itself as a child node, so a hook from that child is the window's own
// agent, not a second one.
func TestGeminisRelaunchStaysItsWindow(t *testing.T) {
	root := t.TempDir()
	write := func(pid int, comm string, ppid, start int) {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, comm, ppid, start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(os.Getpid(), "repose-hook", 400, 900)
	write(400, "sh", 140, 850)
	write(140, "node", 101, 40)
	write(101, "node", 100, 11)
	write(100, "bash", 1, 10)
	s, rec, c := newHookServer(t, nil)
	s.SetProcRoot(root)
	ar := &agentRecorder{}
	s.SetAgentSink(ar.sink)
	s.SetWindowProc(func(string) string { return "101:11" })
	post(t, c, `{"agent":"gemini","kind":"prompt","window":"gemini"}`)
	if got := rec.all(); len(got) != 1 || got[0] != "gemini|gemini|prompt|" {
		t.Fatalf("window sink = %v, want the window's prompt", got)
	}
	if got := ar.all(); len(got) != 0 {
		t.Fatalf("agent sink = %v, want nothing", got)
	}
}

// TestCodexSessionIsKeptWithItsWindow (cr-registry F2): Codex's hooks run
// in its app-server, so its id goes to the session sink with no process,
// and the window keeps it while it lives.
func TestCodexSessionIsKeptWithItsWindow(t *testing.T) {
	s, _, c := newHookServer(t, nil)
	s.SetProcRoot(fakeProc(t))
	s.SetAgentSink((&agentRecorder{}).sink)
	var sessions []string
	s.SetSessionSink(func(w, proc, id string) { sessions = append(sessions, w+"|"+proc+"|"+id) })
	post(t, c, `{"agent":"codex","kind":"prompt","window":"codex","session_id":"019a-thread"}`)
	if len(sessions) != 1 || sessions[0] != "codex||019a-thread" {
		t.Fatalf("session sink = %v", sessions)
	}
}

// TestDesktopCLIIsMatchedByItsShape (cr-presence F5): Desktop's CLI is
// named for its version and build, in ccd-cli; a user's own claude named
// for its version alone, the Agent SDK's node, or a Desktop-shaped name
// in another directory is not an app's CLI.
func TestDesktopCLIIsMatchedByItsShape(t *testing.T) {
	root := t.TempDir()
	write := func(pid int, comm, exe string) {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 77 0 0\n", pid, comm)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		if exe != "" {
			if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(10, "2.1.330-3cc8a86", "/home/dev/.claude/remote/ccd-cli/2.1.330-3cc8a8679c34")
	write(11, "2.1.330-3cc8a86", "")
	write(12, "2.1.330", "/home/dev/.local/share/claude/versions/2.1.330")
	write(13, "node", "/usr/bin/node")
	write(14, "2.1.330-3cc8a86", "/home/dev/bin/2.1.330-3cc8a8679c34")
	for proc, want := range map[string]bool{"10:77": true, "11:77": true, "12:77": false, "13:77": false, "14:77": false, "x": false} {
		if got := desktopCLI(root, proc); got != want {
			t.Errorf("desktopCLI(%s) = %v, want %v", proc, got, want)
		}
	}
}
