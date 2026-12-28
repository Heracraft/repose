package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

// termRig is a server whose terminals are on a tmux server of the test's own, in
// a socket folder of the test's own: nothing here reaches the user's tmux.
type termRig struct {
	t    *testing.T
	s    *Server
	m    string
	repo string
	http *httptest.Server
}

func newTermRig(t *testing.T) *termRig {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	// t.TempDir can be longer than a unix socket's path may be.
	sockets, err := os.MkdirTemp("/tmp", "rt")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", sockets)
	t.Setenv("TMUX", "")
	t.Setenv("SHELL", "/bin/bash")
	home := t.TempDir()
	t.Setenv("HOME", home) // the shell under test reads no rc file of the user's
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("trap - DEBUG\nunset PROMPT_COMMAND HISTFILE\nPS1='ready> '\nclear\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	mustGit(t, repo, "init", "-q")
	s := NewServer(Config{
		HomeDir: home, RepoRoot: repo, Mode: "local", NoGuestdRelay: true,
		TerminalTmuxSocket: IsolatedTerminalTmuxSocket(filepath.Join(home, "state")),
		ScriptsPath:        filepath.Join(home, "state", "scripts.json"),
	})
	g := &termRig{t: t, s: s, m: s.fleet.LocalSlug(), repo: repo, http: httptest.NewServer(s.Handler())}
	t.Cleanup(func() {
		g.http.Close()
		s.Close()
		pids, _ := s.term.output(context.Background(), "list-panes", "-a", "-F", "#{pane_pid}")
		_ = s.term.run(context.Background(), "kill-server")
		// A shell that is still ending writes to the HOME that the test removes next.
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			alive := false
			for _, f := range strings.Fields(pids) {
				pid, _ := strconv.Atoi(f)
				alive = alive || pidAlive(pid)
			}
			if !alive {
				break
			}
		}
		_ = os.RemoveAll(sockets)
	})
	return g
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func (g *termRig) open(req CreateTerminalRequest) TerminalWindow {
	g.t.Helper()
	w, err := g.s.CreateTerminal(context.Background(), g.m, req)
	if err != nil {
		g.t.Fatal(err)
	}
	return w
}

func (g *termRig) window(id string) (TerminalWindow, bool) {
	for _, w := range g.s.ListTerminals(context.Background(), g.m) {
		if w.ID == id {
			return w, true
		}
	}
	return TerminalWindow{}, false
}

func (g *termRig) until(what string, ok func() bool) {
	g.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(40 * time.Millisecond) {
		if ok() {
			return
		}
	}
	g.t.Fatalf("waited for %s", what)
}

// page is a browser's side of the terminal socket.
type page struct {
	t    *testing.T
	conn net.Conn
	mu   sync.Mutex
	text bytes.Buffer
	msgs []paneServerMsg
	over string
	read int
	ack  bool
}

func (g *termRig) page(window string, cols, rows int) *page {
	g.t.Helper()
	return g.pageOf(window, cols, rows, "pane")
}

// pageOf opens a page's socket. proto "" is a page from before {"type":"pane"}, or a
// newer one without the acks when "pane!ack".
func (g *termRig) pageOf(window string, cols, rows int, proto string) *page {
	g.t.Helper()
	proto, quiet := strings.CutSuffix(proto, "!ack")
	conn, err := net.Dial("tcp", strings.TrimPrefix(g.http.URL, "http://"))
	if err != nil {
		g.t.Fatal(err)
	}
	q := url.Values{"machine": {g.m}, "window": {window}, "cols": {fmt.Sprint(cols)}, "rows": {fmt.Sprint(rows)}}
	if proto != "" {
		q.Set("proto", proto)
	}
	_, _ = fmt.Fprintf(conn, "GET /ws/v1/pty?%s HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", q.Encode())
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		g.t.Fatalf("no upgrade: %v %+v", err, resp)
	}
	p := &page{t: g.t, conn: conn, ack: proto != "" && !quiet}
	g.t.Cleanup(func() { _ = conn.Close() })
	go func() {
		for {
			op, payload, _, err := wsframe.ReadMessage(r, 16<<20, func(f wsframe.Frame) error {
				if f.Op == wsframe.OpClose {
					p.mu.Lock()
					p.over = "closed"
					if len(f.Payload) > 2 {
						p.over = string(f.Payload[2:])
					}
					p.mu.Unlock()
				}
				return nil
			})
			if err != nil {
				return
			}
			p.mu.Lock()
			if op == wsframe.OpText {
				var m paneServerMsg
				_ = json.Unmarshal(payload, &m)
				p.msgs = append(p.msgs, m)
			} else {
				p.text.Write(payload)
				p.read += len(payload)
			}
			ack := p.ack
			p.mu.Unlock()
			if ack && op == wsframe.OpBinary {
				p.control(ptyControlMsg{Type: "ack", Bytes: len(payload)})
			}
		}
	}()
	return p
}

func (p *page) frame(op byte, b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.conn.Write(wsframe.Encode(op, b, true))
}
func (p *page) types(s string) { p.frame(wsframe.OpBinary, []byte(s)) }
func (p *page) control(m ptyControlMsg) {
	b, _ := json.Marshal(m)
	p.frame(wsframe.OpText, b)
}

func (p *page) screen() string { p.mu.Lock(); defer p.mu.Unlock(); return p.text.String() }
func (p *page) ended() string  { p.mu.Lock(); defer p.mu.Unlock(); return p.over }

func (g *termRig) sees(p *page, want string) {
	g.t.Helper()
	for end := time.Now().Add(15 * time.Second); !strings.Contains(p.screen(), want); time.Sleep(30 * time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatalf("waited for %q on the page, it ends in %q", want, tail(p.screen(), 400))
		}
	}
}

func tail(s string, n int) string { return s[max(0, len(s)-n):] }

func (p *page) messages() []paneServerMsg {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]paneServerMsg(nil), p.msgs...)
}

// A page from before {"type":"pane"} draws every text message on the screen, and one
// that does not ask must get none.
func TestAPageThatDoesNotAskGetsAPlainClient(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{})
	p := g.pageOf(w.ID, 100, 30, "")
	p.types("echo pl''ain; stty size\r")
	g.sees(p, "plain")
	g.sees(p, "30 100")
	p.control(ptyControlMsg{Type: "resize", Cols: 91, Rows: 23})
	g.until("the window to take the new size", func() bool {
		out, _ := g.s.term.output(t.Context(), "display-message", "-p", "-t", w.ID, "#{window_width}x#{window_height}")
		return out == "91x23"
	})
	// tmux tells the shell a moment after it takes the size itself.
	g.until("the shell to hear of it", func() bool {
		p.types("stty size\r")
		time.Sleep(200 * time.Millisecond)
		return strings.Contains(p.screen(), "23 91")
	})
	if m := p.messages(); len(m) != 0 {
		t.Fatalf("a page that did not ask got %+v", m)
	}
}

// A page that never says what it drew still gets everything.
func TestAPageThatNeverAcksGetsAllOutput(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{})
	p := g.pageOf(w.ID, 100, 30, "pane!ack")
	g.until("the first message", func() bool { return len(p.messages()) > 0 })
	if m := p.messages(); m[0].Type != "pane" {
		t.Fatalf("first message %+v", m[0])
	}
	p.types("yes 0123456789012345678901234567890123456789 | head -c 3000000; echo; echo d''one\r")
	g.sees(p, "done")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.read < 3_000_000 {
		t.Fatalf("got %d bytes of 3000000", p.read)
	}
}

func TestAnIsolatedDaemonLeavesTheUsersTmuxAlone(t *testing.T) {
	a, b := IsolatedTerminalTmuxSocket("/x/one"), IsolatedTerminalTmuxSocket("/x/two")
	if a == b || a != IsolatedTerminalTmuxSocket("/x/one/") || !strings.HasPrefix(a, "repose-term-") || IsolatedTerminalTmuxSocket(" ") != "" {
		t.Fatalf("names %q %q", a, b)
	}
	g := newTermRig(t)
	user := func(args ...string) string {
		out, _ := exec.Command("tmux", append([]string{"-f", "/dev/null"}, args...)...).CombinedOutput()
		return string(out)
	}
	user("new-session", "-d", "-s", g.m, "-n", "mine", "sleep 60")
	defer user("kill-server")
	before := user("list-windows", "-a", "-F", "#{session_name} #{window_id} #{window_name}")
	if !strings.Contains(before, "mine") {
		t.Fatalf("the user's tmux did not start: %q", before)
	}

	w := g.open(CreateTerminalRequest{Name: "shell"})
	if list := g.s.ListTerminals(t.Context(), g.m); len(list) != 1 || list[0].Name != "shell" {
		t.Fatalf("lists %+v", list)
	}
	p := g.page(w.ID, 80, 20)
	g.sees(p, "ready> ")
	if err := g.s.DeleteTerminal(t.Context(), g.m, w.ID); err != nil {
		t.Fatal(err)
	}
	ReapOrphanViews(g.s.term.socket, 0)
	if after := user("list-windows", "-a", "-F", "#{session_name} #{window_id} #{window_name}"); after != before {
		t.Fatalf("the user's tmux went from %q to %q", before, after)
	}
}

func TestATestNeverReachesTheUsersTmux(t *testing.T) {
	s := NewServer(Config{HomeDir: t.TempDir(), RepoRoot: t.TempDir(), NoGuestdRelay: true})
	defer s.Close()
	if err := s.term.run(t.Context(), "list-sessions"); err == nil {
		t.Fatal("ran on the default tmux server")
	}
}

// tmux 3.7c crashed when a view with destroy-unattached ended while another tmux
// command ran, and took every window of the server with it. The daemon runs tmux
// commands all the time.
func TestPagesComeAndGoWhileTmuxIsAsked(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Command: "sleep 300"})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					g.s.ListTerminals(context.Background(), g.m)
				}
			}
		}()
	}
	for i := range 25 {
		p := g.page(w.ID, 80+i%3, 20)
		g.sees(p, "sleep 300")
		_ = p.conn.Close()
		time.Sleep(20 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if got, ok := g.window(w.ID); !ok || !got.Running {
		out, err := g.s.term.command(context.Background(), "list-windows", "-a").CombinedOutput()
		t.Fatalf("the terminal is gone: %q, %v", out, err)
	}
	g.until("every view to end", func() bool {
		out, err := g.s.term.output(t.Context(), "list-sessions", "-F", "#{session_name}")
		return err == nil && !strings.Contains(out, wsViewSessionPrefix)
	})
}

// A page that opens a terminal gets all of what it wrote, not the last screen.
func TestAPageGetsTheWholeOutput(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Command: "seq -f 'line-%g' 1 900; printf 'caf\\303\\251 back\\\\slash\\n'"})
	p := g.page(w.ID, 80, 20)
	g.sees(p, "back\\slash")
	g.sees(p, "café")
	for _, want := range []string{"line-1\r\n", "line-450", "line-900"} {
		if !strings.Contains(strings.ReplaceAll(p.screen(), "\x1b[m", ""), want) {
			t.Errorf("a late page misses %q", want)
		}
	}
	p.types("seq -f 'live-%g' 1 900\r")
	g.sees(p, "live-900")
	if n := strings.Count(p.screen(), "live-"); n < 900 {
		t.Errorf("a page that was open got %d of 900 lines", n)
	}
	p.mu.Lock()
	first := p.msgs[0].Type
	p.mu.Unlock()
	if first != "pane" {
		t.Errorf("first message %q", first)
	}
}

func TestClosingThePageLeavesTheProgramRunning(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Name: "server"})
	p := g.page(w.ID, 90, 25)
	g.sees(p, "ready> ")
	p.types("printf 'size %s\\n' \"$(stty size)\"; sleep 300\r")
	g.sees(p, "size 25 90")
	g.until("the program to show", func() bool { got, ok := g.window(w.ID); return ok && got.Running && got.Command == "sleep" })

	_ = p.conn.Close()
	g.until("the view to go", func() bool {
		out, err := g.s.term.output(t.Context(), "list-sessions", "-F", "#{session_name}")
		return err == nil && !strings.Contains(out, wsViewSessionPrefix)
	})
	if got, ok := g.window(w.ID); !ok || !got.Running {
		out, err := g.s.term.command(context.Background(), "list-windows", "-a", "-F", "#{session_name} #{window_id} #{pane_current_command}").CombinedOutput()
		t.Fatalf("the program went with the page: %+v; tmux says %q, %v", got, out, err)
	}

	p = g.page(w.ID, 90, 25)
	g.sees(p, "size 25 90")
	p.types("\x03")
	g.until("the shell to be idle", func() bool { got, _ := g.window(w.ID); return !got.Running })
	p.control(ptyControlMsg{Type: "resize", Cols: 100, Rows: 30})
	p.types("until [ \"$(stty size)\" = '30 100' ]; do sleep 0.1; done; echo \"now $(stty size)\"\r")
	g.sees(p, "now 30 100")
	p.types("exit\r")
	g.until("the page to hear the end", func() bool { return p.ended() == "session ended" })
	if _, ok := g.window(w.ID); ok {
		t.Error("the window is still listed")
	}
	// A page that comes back for a closed window gets no other one.
	p = g.page(w.ID, 80, 20)
	g.until("the end", func() bool { return p.ended() == "session ended" })
}

func TestAFullScreenProgramComesBackAsItWas(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Command: `echo before; printf '\033[?1049h\033[?1h\033[2J\033[5;7HFULL'; sleep 300`})
	g.until("the program's screen", func() bool {
		out, _ := g.s.term.output(t.Context(), "display-message", "-p", "-t", w.ID, "#{alternate_on}")
		return out == "1"
	})
	p := g.page(w.ID, 80, 20)
	g.sees(p, "FULL")
	got := p.screen()
	alt := strings.Index(got, "\x1b[?1049h\x1b[H")
	if alt < 0 || !strings.Contains(got[:alt], "before") || !strings.Contains(got[alt:], "FULL") || !strings.Contains(got, "\x1b[?1h") || !strings.HasSuffix(got, "\x1b[5;11H") {
		t.Fatalf("drawn as %q", got)
	}
}

// A program that writes faster than the page draws must not fill the page's
// memory, nor go on without it: the page gets the end once it has caught up.
func TestASlowPageCatchesUp(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{})
	p := g.page(w.ID, 80, 20)
	g.sees(p, "ready> ")
	p.mu.Lock()
	p.ack = false
	p.mu.Unlock()
	p.types("yes 0123456789012345678901234567890123456789 | head -c 40000000; printf 'the-%s\\n' end\r")
	time.Sleep(4 * time.Second)
	p.mu.Lock()
	got := p.read
	p.ack = true
	p.mu.Unlock()
	if got > 3*paneUnackedStop {
		t.Errorf("%d bytes went to a page that drew none", got)
	}
	p.control(ptyControlMsg{Type: "ack", Bytes: got})
	g.sees(p, "the-end")
	p.mu.Lock()
	all := p.read
	p.mu.Unlock()
	if all > 30_000_000 {
		t.Errorf("the page got all %d bytes, and never skipped any", all)
	}
	p.types("echo still-here\r")
	g.sees(p, "still-here\r\n")
}

func TestUnescapePaneOutput(t *testing.T) {
	for in, want := range map[string]string{
		`plain`: "plain", `a\015\012b`: "a\r\nb", `\134\134`: `\\`, `\033[1m`: "\x1b[1m", `end\01`: `end\01`, "h\xc3\xa9": "hé",
	} {
		if got := string(unescapePaneOutput([]byte(in))); got != want {
			t.Errorf("%q gave %q, want %q", in, got, want)
		}
	}
}

func TestATabStaysWhenAnAgentRunsInIt(t *testing.T) {
	g := newTermRig(t)
	bin := t.TempDir()
	if err := os.Symlink("/bin/sleep", filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	w := g.open(CreateTerminalRequest{Command: filepath.Join(bin, "claude") + " 300"})
	g.until("the agent to run", func() bool { got, _ := g.window(w.ID); return got.Command == "claude" })
	// The same program in a window that Workspace did not open is an agent's.
	if err := g.s.term.run(t.Context(), "new-window", "-d", "-n", "other", filepath.Join(bin, "claude")+" 300"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	list := g.s.ListTerminals(t.Context(), g.m)
	if len(list) != 1 || list[0].ID != w.ID {
		t.Fatalf("lists %+v", list)
	}
	out, _ := g.s.term.output(t.Context(), "list-windows", "-a", "-F", "#{window_id} #{window_name}")
	for _, line := range strings.Split(out, "\n") {
		if id, name, _ := strings.Cut(line, " "); name == "other" && g.s.DeleteTerminal(t.Context(), g.m, id) == nil {
			t.Error("closed a window of an agent")
		}
	}
	if err := g.s.DeleteTerminal(t.Context(), g.m, w.ID); err != nil {
		t.Error(err)
	}
}

// The commands a prompt runs are no program of the user's; a script in bash is.
func TestAPromptIsNotAProgram(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Command: "bash -c 'sleep 1; :'; bash -c 'while :; do read -t 1 x; done'"})
	time.Sleep(400 * time.Millisecond)
	g.until("the loop to count as running", func() bool { got, _ := g.window(w.ID); return got.Running && got.Command == "bash" })
	if age, ok := procAge(os.Getpid()); !ok || age <= 0 || age > time.Hour {
		t.Errorf("this test is %v old", age)
	}
	short := g.open(CreateTerminalRequest{Command: "bash -c 'read -t 0.8 x'"})
	for range 8 {
		if got, _ := g.window(short.ID); got.Running {
			t.Error("a short shell command showed as running")
		}
		time.Sleep(80 * time.Millisecond)
	}
}

func TestTerminalCommandsAreTypedAsGiven(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Command: `echo "a;b" 'c $HOME' -- ;`})
	p := g.page(w.ID, 80, 20)
	g.sees(p, "a;b c $HOME --")
	for _, bad := range []string{"echo \x1b[31m", "a\x00b", strings.Repeat("x", maxTerminalCommand+1)} {
		if _, err := g.s.CreateTerminal(t.Context(), g.m, CreateTerminalRequest{Command: bad}); err == nil {
			t.Errorf("typed %.20q", bad)
		}
	}
}

func TestAPortKnowsItsTerminal(t *testing.T) {
	g := newTermRig(t)
	w := g.open(CreateTerminalRequest{Command: "python3 -m http.server 0 --bind 127.0.0.1"})
	var port ListeningPort
	g.until("the server's port", func() bool {
		for _, p := range g.s.ListPortsFresh(t.Context(), g.m) {
			if p.TerminalID == w.ID {
				port = p
				return p.HTTPOK
			}
		}
		return false
	})
	if port.Port == 0 || port.TmuxWindow != "shell" {
		t.Fatalf("port %+v", port)
	}
}

func TestSavedScripts(t *testing.T) {
	st := &scriptStore{path: filepath.Join(t.TempDir(), "sub", "scripts.json")}
	repo := t.TempDir()
	dev, err := st.save(repo, WorkspaceScript{Name: " dev ", Command: "npm run dev", CWD: "./web/", Hotkey: "1", PreviewPort: 5173})
	if err != nil || dev.ID == "" || dev.Name != "dev" || dev.CWD != "web" {
		t.Fatalf("saved %+v, %v", dev, err)
	}
	for name, bad := range map[string]WorkspaceScript{
		"no name":       {Command: "x"},
		"no command":    {Name: "x"},
		"two lines":     {Name: "x", Command: "a\nb"},
		"escape":        {Name: "x", Command: "a\x1b"},
		"outside":       {Name: "x", Command: "a", CWD: "../other"},
		"absolute":      {Name: "x", Command: "a", CWD: "/etc"},
		"hotkey":        {Name: "x", Command: "a", Hotkey: "0"},
		"taken hotkey":  {Name: "x", Command: "a", Hotkey: "1"},
		"taken name":    {Name: "DEV", Command: "a"},
		"port":          {Name: "x", Command: "a", PreviewPort: 80},
		"an unknown id": {ID: "sc-none", Name: "x", Command: "a"},
	} {
		if _, err := st.save(repo, bad); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	dev.Command = "pnpm dev"
	if _, err := st.save(repo, dev); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.list(repo); len(list) != 1 || list[0] != dev {
		t.Fatalf("lists %+v", list)
	}
	if fi, err := os.Stat(st.path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi, err)
	}

	// What a newer daemon wrote stays, and a file that does not parse is not replaced.
	raw, _ := os.ReadFile(st.path)
	_ = os.WriteFile(st.path, bytes.Replace(raw, []byte(`"repos"`), []byte(`"later": 1, "repos"`), 1), 0o600)
	if _, err := st.save(repo, WorkspaceScript{Name: "test", Command: "npm test"}); err != nil {
		t.Fatal(err)
	}
	if raw, _ = os.ReadFile(st.path); !bytes.Contains(raw, []byte(`"later"`)) {
		t.Error("lost a field of a newer daemon")
	}
	_ = os.WriteFile(st.path, []byte("{broken"), 0o600)
	if _, err := st.save(repo, WorkspaceScript{Name: "x", Command: "y"}); err == nil {
		t.Error("wrote over a file it could not read")
	}
}

func TestDetectedScripts(t *testing.T) {
	g := newTermRig(t)
	write := func(name, body string) {
		p := filepath.Join(g.repo, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{"scripts":{"build":"x","dev":"x","predev":"x","prepare":"x","bad name":"x"}}`)
	write("pnpm-lock.yaml", "")
	write("relay/package.json", `{"packageManager":"yarn@4.1.0","scripts":{"start":"x"}}`)
	write("node_modules/dep/package.json", `{"scripts":{"no":"x"}}`)
	write("Makefile", "CC := gcc\n.PHONY: test\ntest: deps\n\tgo test\nmain.o: main.c\n%.o: %.c\n")
	write("server/justfile", "set shell := ['bash']\nport := '1'\nserve port='80':\n  x\ndeploy target:\n  x\n_hidden:\n  x\n[private]\ninner:\n  x\nlint *args:\n  x\n")
	res, err := g.s.ListScripts(t.Context(), g.m, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range res.Detected {
		got = append(got, d.CWD+"|"+d.Command+"|"+d.Source)
	}
	want := "|pnpm run dev|package.json |pnpm run build|package.json |make test|Makefile relay|yarn run start|package.json server|just serve|justfile server|just lint|justfile"
	if strings.Join(got, " ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), want)
	}
}

func TestAScriptRunsOnceAndRestarts(t *testing.T) {
	g := newTermRig(t)
	mustGit(t, g.repo, "commit", "-q", "--allow-empty", "-m", "x")
	other := filepath.Join(t.TempDir(), "wt")
	mustGit(t, g.repo, "worktree", "add", "-q", "-b", "other", other)

	call := func(method, path string, body, into any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, g.http.URL+"/api/v1/machines/"+g.m+path, bytes.NewReader(b))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if into != nil {
			_ = json.NewDecoder(resp.Body).Decode(into)
		}
		return resp.StatusCode
	}
	var saved struct{ Script WorkspaceScript }
	if code := call("POST", "/scripts", SaveScriptRequest{WorkspaceScript: WorkspaceScript{Name: "dev server", Command: "pwd; echo run-$$; sleep 300"}}, &saved); code != 200 {
		t.Fatalf("save: %d", code)
	}
	id := saved.Script.ID

	var first, again, restarted, elsewhere RunScriptResponse
	call("POST", "/scripts/"+id+"/run", RunScriptRequest{}, &first)
	if first.Window.Name != "dev-server" || first.Window.ScriptID != id || first.AlreadyRunning {
		t.Fatalf("ran as %+v", first)
	}
	g.until("it to run", func() bool { w, _ := g.window(first.Window.ID); return w.Command == "sleep" && w.ScriptID == id })
	call("POST", "/scripts/"+id+"/run", RunScriptRequest{}, &again)
	if !again.AlreadyRunning || again.Window.ID != first.Window.ID {
		t.Fatalf("a second click ran %+v", again)
	}
	pid := func() string {
		out, _ := g.s.term.output(t.Context(), "display-message", "-p", "-t", first.Window.ID, "#{pane_pid}")
		kids, _ := os.ReadFile("/proc/" + out + "/task/" + out + "/children")
		return strings.TrimSpace(string(kids))
	}
	old := pid()
	call("POST", "/scripts/"+id+"/run", RunScriptRequest{Restart: true}, &restarted)
	if restarted.Window.ID != first.Window.ID || restarted.AlreadyRunning {
		t.Fatalf("restarted as %+v", restarted)
	}
	g.until("another process", func() bool { p := pid(); return p != "" && p != old })

	// A linked worktree has the same scripts, and runs them in its own folder.
	var list ScriptsResponse
	call("GET", "/scripts?worktree="+url.QueryEscape(other), nil, &list)
	if len(list.Scripts) != 1 || list.Scripts[0].ID != id {
		t.Fatalf("the worktree lists %+v", list)
	}
	call("POST", "/scripts/"+id+"/run", RunScriptRequest{Worktree: other}, &elsewhere)
	if elsewhere.Window.ID == first.Window.ID || elsewhere.AlreadyRunning {
		t.Fatalf("the worktree ran it in %+v", elsewhere)
	}

	if code := call("DELETE", "/scripts/"+id, nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if w, ok := g.window(first.Window.ID); !ok || !w.Running {
		t.Error("deleting the script stopped it")
	}
	if code := call("POST", "/scripts/"+id+"/run", RunScriptRequest{}, nil); code != 404 {
		t.Errorf("ran a deleted script: %d", code)
	}
}

func TestAShellCommandRunsBesideATurn(t *testing.T) {
	g := newCompactionRig(t, "steered", "ok")
	g.send("send", "work")
	g.c.hanging()

	for i := range 4 {
		res, err := g.r.RunThreadShellCompact(context.Background(), g.m, g.id, fmt.Sprintf("echo beside-%d; pwd; exit %d", i, i))
		if err != nil {
			t.Fatalf("mid-turn: %v", err)
		}
		if res.Turn != nil || res.TurnID == "" || res.Step == nil || !res.Step.ByUser || res.Summary.Status != "working" {
			t.Errorf("answered %+v", res)
		}
	}
	d := g.get()
	if len(d.Turns) != 2 || !d.Turns[1].Streaming {
		t.Fatalf("the running turn is not the last one: %q", prompts(d))
	}
	g.send("steer", "also this") // ends the scripted turn
	g.idle()

	d = g.get()
	mine := 0
	for _, st := range d.Turns[1].Steps {
		if !st.ByUser {
			continue
		}
		mine++
		if st.ExitCode == nil || !strings.Contains(st.Output, "beside-") || !strings.Contains(st.Output, g.r.fleet.LocalRepo()) {
			t.Errorf("step %+v", st)
		}
		if (*st.ExitCode == 0) != (st.Status == "ok") {
			t.Errorf("exit %d has status %q", *st.ExitCode, st.Status)
		}
	}
	if mine != 4 || len(d.Turns[1].Blocks) < 4 {
		t.Fatalf("the turn kept %d of 4 commands", mine)
	}

	// With no turn running it is a turn of its own, as before.
	if _, err := g.r.RunThreadShell(t.Context(), g.m, g.id, "echo alone"); err != nil {
		t.Fatal(err)
	}
	if last := g.last(); last.Prompt != "! echo alone" || last.Steps[0].ByUser {
		t.Fatalf("last turn %+v", last)
	}
}

// Two commands in one thread would record and move each other's servers. The
// second hears so at once, and another thread is free.
func TestOneShellCommandAtATimeInAThread(t *testing.T) {
	g := newCompactionRig(t, "ok", "ok")
	other, err := g.r.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	marks := t.TempDir()
	const n = 12
	var ran, refused atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			// mkdir fails when another command of this thread is inside.
			_, err := g.r.RunThreadShellCompact(context.Background(), g.m, g.id, fmt.Sprintf("mkdir %[1]s/in && sleep 0.4 && rmdir %[1]s/in && touch %[1]s/ran-%[2]d", marks, i))
			switch {
			case err == nil:
				ran.Add(1)
			case errors.Is(err, errShellRunning):
				refused.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	close(start)
	if _, err := g.r.RunThreadShell(t.Context(), g.m, other.ID, "true"); err != nil {
		t.Errorf("another thread had to wait: %v", err)
	}
	wg.Wait()
	done, _ := filepath.Glob(filepath.Join(marks, "ran-*"))
	if int(ran.Load()) != len(done) || ran.Load() == 0 || ran.Load()+refused.Load() != n {
		t.Fatalf("%d ran, %d were refused, %d finished alone", ran.Load(), refused.Load(), len(done))
	}
	if _, err := g.r.RunThreadShell(t.Context(), g.m, g.id, "true"); err != nil {
		t.Fatalf("the thread stayed blocked: %v", err)
	}
	g.r.mu.Lock()
	defer g.r.mu.Unlock()
	if len(g.r.shelling) != 0 {
		t.Errorf("left behind: %v", g.r.shelling)
	}
}

// The person's step and the agent's words and steps arrive in any order, and the
// turn keeps each once, in the order they came.
func TestAShellStepAmongTheAgentsOwn(t *testing.T) {
	g := newCompactionRig(t, "steered", "ok")
	g.send("send", "work")
	g.c.hanging()
	turn := g.last().ID
	step := func(id, status string) {
		g.r.emitStep(g.m, g.id, turn, ToolStep{ID: id, Kind: "bash", Command: id, Status: status})
	}
	base := len(g.last().Blocks)
	events, stopEvents := g.r.broker.Subscribe()
	defer stopEvents()

	g.r.emitDelta(g.m, g.id, turn, "before ")
	step("agent-1", "running")
	if _, err := g.r.RunThreadShell(t.Context(), g.m, g.id, "echo mine"); err != nil {
		t.Fatal(err)
	}
	step("agent-1", "ok") // the end of a step that began before
	g.r.emitDelta(g.m, g.id, turn, "after ")
	step("agent-2", "ok")

	// Pages hear of the command once, as one step, between the agent's words.
	var heard []string
	for more := true; more; {
		select {
		case ev := <-events:
			switch {
			case ev.Type == "thread.delta" && ev.Step != nil && ev.Step.ByUser:
				heard = append(heard, "mine")
			case ev.Type == "thread.delta" && ev.Delta != "":
				heard = append(heard, strings.TrimSpace(ev.Delta))
			case ev.Type == "thread.updated":
				if p, ok := ev.Payload.(ThreadPatchedEvent); ok && p.Patch != nil && p.Patch.Turn != nil && p.Patch.Turn.ID == turn {
					heard = append(heard, "whole turn")
				}
			}
		default:
			more = false
		}
	}
	if got := strings.Join(heard, "|"); got != "before|mine|after" {
		t.Errorf("pages heard %q", got)
	}

	// And with the agent writing all through it.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				g.r.emitDelta(g.m, g.id, turn, "x")
				// Not bash: the end of each one looks for servers, thousands of times here.
				g.r.emitStep(g.m, g.id, turn, ToolStep{ID: fmt.Sprintf("busy-%d", i%5), Kind: "read", Status: "ok"})
				time.Sleep(time.Millisecond)
			}
		}
	}()
	for range 5 {
		res, err := g.r.RunThreadShellCompact(t.Context(), g.m, g.id, "echo busy")
		if err != nil {
			t.Fatal(err)
		}
		if res.Turn != nil || res.TurnID != turn || res.Step == nil {
			t.Fatalf("answered with the whole turn, which races the agent's words: %+v", res)
		}
	}
	close(stop)
	wg.Wait()

	got := g.last()
	mine, seen := 0, map[string]int{}
	for _, st := range got.Steps {
		seen[st.ID]++
		if st.ByUser {
			mine++
		}
	}
	for _, b := range got.Blocks {
		if b.Kind == "step" {
			seen[b.StepID]++
		}
	}
	for id, n := range seen {
		if n != 2 {
			t.Errorf("step %s is there %d times in steps and blocks, want once in each", id, n)
		}
	}
	if mine != 6 {
		t.Errorf("the turn has %d of the 6 commands", mine)
	}
	var order []string
	for _, b := range got.Blocks[base:] {
		if len(order) == 5 {
			break
		}
		if b.Kind == "text" {
			order = append(order, strings.TrimRight(b.Text, "x"))
		} else if strings.HasPrefix(b.StepID, "step-sh-") {
			order = append(order, "mine")
		} else {
			order = append(order, b.StepID)
		}
	}
	if want := "before |agent-1|mine|after |agent-2"; strings.Join(order, "|") != want {
		t.Errorf("order %q, want %q", strings.Join(order, "|"), want)
	}
	g.send("steer", "also this")
	g.idle()
}

func TestATurnReadAgainKeepsThePersonsCommands(t *testing.T) {
	for name, turn := range map[string]Turn{
		"nothing in it":    {},
		"only the agent's": {Steps: []ToolStep{{ID: "a"}}, Blocks: []TurnBlock{{Kind: "step", StepID: "a"}}, AssistantMD: "x"},
	} {
		emptyForReplay(&turn)
		if turn.Steps == nil || len(turn.Steps) != 0 || len(turn.Blocks) != 0 || turn.AssistantMD != "" || turn.EditedFiles == nil {
			t.Errorf("%s: %+v", name, turn)
		}
	}
	turn := Turn{Steps: []ToolStep{{ID: "a"}, {ID: "mine", ByUser: true}, {ID: "b"}}}
	emptyForReplay(&turn)
	if len(turn.Steps) != 1 || turn.Steps[0].ID != "mine" || len(turn.Blocks) != 1 || turn.Blocks[0].StepID != "mine" {
		t.Errorf("kept %+v %+v", turn.Steps, turn.Blocks)
	}
}

func TestTerminalsStayInTheProject(t *testing.T) {
	g := newTermRig(t)
	mustGit(t, g.repo, "commit", "-q", "--allow-empty", "-m", "x")
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, g.repo, "worktree", "add", "-q", "-b", "wt", wt)
	inside, outside, threads := filepath.Join(g.repo, "web"), t.TempDir(), t.TempDir()
	for _, d := range []string{inside, filepath.Join(wt, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(g.repo, "link")); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	mustGit(t, other, "init", "-q")
	// A thread's own word for where it works opens nothing.
	td, err := g.s.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	g.s.runner.mu.Lock()
	g.s.runner.managed[threadKey(g.m, td.ID)].Worktree = threads
	g.s.runner.mu.Unlock()

	for _, dir := range []string{"", g.repo, inside, wt, filepath.Join(wt, "sub")} {
		if _, err := g.s.projectDir(t.Context(), dir); err != nil {
			t.Errorf("%q: %v", dir, err)
		}
	}
	for _, dir := range []string{"/etc", outside, other, threads, filepath.Join(g.repo, "link"), g.repo + "/../..", "web", "~/.ssh", filepath.Join(g.repo, "gone"), g.repo + "\n/web"} {
		if _, err := g.s.CreateTerminal(t.Context(), g.m, CreateTerminalRequest{CWD: dir, Command: "true"}); err == nil {
			t.Errorf("opened a terminal in %q", dir)
		}
		if _, err := g.s.ListScripts(t.Context(), g.m, dir); err == nil {
			t.Errorf("read scripts in %q", dir)
		}
	}
	if n := len(g.s.ListTerminals(t.Context(), g.m)); n != 0 {
		t.Errorf("%d windows opened", n)
	}
}

// tmux reads formats in a folder's name, and ends its command at a last ";".
func TestAFolderNameIsOnlyAName(t *testing.T) {
	g := newTermRig(t)
	t.Chdir(t.TempDir()) // where a command in a name would leave its mark
	names := []string{"plain", "c#Sharp", "#(touch r2-marker)", "#{session_name}", "##", "semi;", ";", `back\;`, "a b", "%Y", "-c"}
	for i, name := range names {
		dir := filepath.Join(g.repo, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		at := func(w TerminalWindow) string {
			out, _ := g.s.term.output(t.Context(), "display-message", "-p", "-t", w.ID, "#{pane_current_path}")
			return out
		}
		// The first is new-session's, the next new-window's.
		for _, how := range []string{"new-session", "new-window"} {
			w := g.open(CreateTerminalRequest{CWD: dir})
			g.until(fmt.Sprintf("%s to open in %q, is in %q", how, name, at(w)), func() bool { return at(w) == dir })
		}
		saved, err := g.s.scripts.save(g.repo, WorkspaceScript{Name: fmt.Sprint("s", i), Command: "pwd > here", CWD: name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.s.RunScript(t.Context(), g.m, saved.ID, RunScriptRequest{}); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		g.until(fmt.Sprintf("the script to run in %q", name), func() bool {
			b, _ := os.ReadFile(filepath.Join(dir, "here"))
			return strings.TrimSpace(string(b)) == dir
		})
		_ = g.s.term.run(context.Background(), "kill-server")
	}
	for _, dir := range []string{".", g.repo, g.s.homeDir} {
		if _, err := os.Stat(filepath.Join(dir, "r2-marker")); err == nil {
			t.Fatalf("a folder's name ran as a command in %s", dir)
		}
	}
}

// A thread cannot be sent out of the project, and so cannot take a terminal along.
func TestAThreadStaysInTheProject(t *testing.T) {
	g := newTermRig(t)
	mustGit(t, g.repo, "commit", "-q", "--allow-empty", "-m", "x")
	td, err := g.s.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude, Title: "before"})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) int {
		w := httptest.NewRecorder()
		g.s.Handler().ServeHTTP(w, httptest.NewRequest(method, "/api/v1/machines/"+g.m+path, strings.NewReader(body)))
		return w.Code
	}
	patch := func(worktree string) int {
		b, _ := json.Marshal(map[string]string{"worktree": worktree, "title": "after"})
		return do("PATCH", "/threads/"+td.ID, string(b))
	}
	get := func() ThreadDetail {
		d, err := g.s.runner.GetThread(t.Context(), g.m, td.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, dir := range []string{"/", "/etc", t.TempDir(), g.repo + "/..", "no-such-branch"} {
		if code := patch(dir); code != http.StatusBadRequest {
			t.Errorf("sent the thread to %q: %d", dir, code)
		}
	}
	if d := get(); d.Worktree != g.repo || d.Title != "before" {
		t.Errorf("a refused request changed the thread: %q in %q", d.Title, d.Worktree)
	}
	if code := do("POST", "/terminals", `{"cwd":"/etc","command":"pwd"}`); code != http.StatusBadRequest {
		t.Errorf("terminal in /etc: %d", code)
	}
	if code := do("GET", "/scripts?worktree=/etc", ""); code != http.StatusBadRequest {
		t.Errorf("scripts of /etc: %d", code)
	}

	// A worktree that git made a moment ago is the project's.
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, g.repo, "worktree", "add", "-q", "-b", "side", wt)
	if code := patch(wt); code != http.StatusOK || get().Worktree != wt || get().Branch != "side" {
		t.Errorf("a new worktree: %d, %q on %q", code, get().Worktree, get().Branch)
	}
	if code := do("POST", "/terminals", fmt.Sprintf(`{"cwd":%q}`, wt)); code != http.StatusOK {
		t.Errorf("terminal in the worktree: %d", code)
	}
	if code := patch(g.repo); code != http.StatusOK || get().Worktree != g.repo {
		t.Errorf("back to the checkout: %d, %q", code, get().Worktree)
	}
}

// The panel lists the user's own windows, and tmux lets them have any name.
func TestOddNamesAreListed(t *testing.T) {
	g := newTermRig(t)
	dir := filepath.Join(t.TempDir(), "a\tb\nc")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := g.s.term.run(t.Context(), g.s.term.newSessionArgs("new-session", "-d", "-s", "my project: x", "-n", "two words; :1", "-c", dir)...); err != nil {
		t.Fatal(err)
	}
	list := g.s.ListTerminals(t.Context(), g.m)
	if len(list) != 1 || list[0].Name != "two words; :1" || !strings.HasSuffix(list[0].CWD, "a b c") {
		t.Fatalf("lists %+v", list)
	}
	// A new terminal joins that session, and its name is no target.
	w := g.open(CreateTerminalRequest{})
	out, _ := g.s.term.output(t.Context(), "list-windows", "-a", "-F", "#{session_name}|#{window_id}")
	if !strings.Contains(out, "my project: x|"+w.ID) {
		t.Fatalf("opened in %q", out)
	}
	p := g.page(list[0].ID, 80, 20)
	g.sees(p, "ready> ")
}

func TestScriptRoutesSayNo(t *testing.T) {
	g := newTermRig(t)
	st := g.s.scripts
	first, err := st.save(g.repo, WorkspaceScript{Name: "dev", Command: "one"})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) int {
		w := httptest.NewRecorder()
		g.s.Handler().ServeHTTP(w, httptest.NewRequest(method, "/api/v1/machines/"+path, strings.NewReader(body)))
		return w.Code
	}
	// A POST adds: an id in its body changes nothing.
	if code := do("POST", g.m+"/scripts", fmt.Sprintf(`{"id":%q,"name":"other","command":"two"}`, first.ID)); code != 200 {
		t.Fatalf("add: %d", code)
	}
	list, _ := st.list(g.repo)
	if len(list) != 2 || list[0] != first || list[1].ID == first.ID {
		t.Fatalf("lists %+v", list)
	}
	demo := NewServer(Config{HomeDir: t.TempDir(), RepoRoot: t.TempDir(), Demo: true, NoGuestdRelay: true})
	defer demo.Close()
	for _, m := range demo.fleet.List(nil, nil, nil) {
		if demo.fleet.IsLocal(m.Slug) {
			continue
		}
		w := httptest.NewRecorder()
		demo.Handler().ServeHTTP(w, httptest.NewRequest("DELETE", "/api/v1/machines/"+m.Slug+"/scripts/sc-1", nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("delete on %s: %d", m.Slug, w.Code)
		}
		if _, err := demo.CreateTerminal(t.Context(), m.Slug, CreateTerminalRequest{Command: "a\x00"}); err == nil {
			t.Errorf("%s took a control character", m.Slug)
		}
		if win, _ := demo.CreateTerminal(t.Context(), m.Slug, CreateTerminalRequest{CWD: "/etc"}); win.CWD == "/etc" {
			t.Errorf("%s gave back the folder it was sent", m.Slug)
		}
	}
}

func TestDetectionStopsInTime(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte("all:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := detectScripts(ctx, dir); len(got) != 0 {
		t.Errorf("went on after its time: %+v", got)
	}
}

// The agent did not see what the person ran beside its turn, so its next turn
// says it.
func TestTheNextTurnHearsWhatRanBesideTheLast(t *testing.T) {
	one := 1
	td := &ThreadDetail{Turns: []Turn{
		{ID: "a", Agent: AgentClaude, AssistantMD: "done", Steps: []ToolStep{
			{ID: "1", Kind: "bash", Command: "agent-ran"},
			{ID: "2", Kind: "bash", Command: "npm test", Output: "2 failed", ExitCode: &one, ByUser: true},
		}},
		{ID: "b"},
	}}
	ok, note := providerSessionValidLocked(td, AgentClaude, providerSession{SessionID: "s", TurnCount: 1}, 1)
	if !ok || !strings.Contains(note, "`! npm test` (exit 1): 2 failed") || strings.Contains(note, "agent-ran") {
		t.Fatalf("valid %v, note %q", ok, note)
	}
	if sum := buildPriorTurnsContextSummary(td.Turns[:1]); !strings.Contains(sum, "The user ran `! npm test` (exit 1): 2 failed") {
		t.Fatalf("a new session hears %q", sum)
	}
}
