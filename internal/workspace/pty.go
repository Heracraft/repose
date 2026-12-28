package workspace

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/heracraft/repose/internal/wsframe"
)

const (
	wsViewSessionPrefix = "_repose-ws-"
	wsViewTagOption     = "@repose_ws_view"

	ptyPingEvery    = 20 * time.Second
	ptyReadTimeout  = 60 * time.Second
	ptyWriteTimeout = 10 * time.Second
)

type ptyControlMsg struct {
	Type  string `json:"type"` // resize | ack
	Cols  uint16 `json:"cols"`
	Rows  uint16 `json:"rows"`
	Bytes int    `json:"bytes"` // ack: drawn since the last one
}

func isWSViewSession(name string) bool {
	return strings.HasPrefix(name, wsViewSessionPrefix)
}

// ReapOrphanViews kills unattached _repose-ws-* tmux linked view sessions older
// than minAge so crashed or abruptly dropped clients never leak sessions. socket
// names the daemon's own tmux server, "" for the user's.
func ReapOrphanViews(socket string, minAge time.Duration) int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	term := &termTmux{socket: socket}
	out, err := term.output(ctx, "list-sessions", "-F",
		"#{session_name}\t#{session_attached}\t#{"+wsViewTagOption+"}\t#{session_created}")
	if err != nil {
		return 0
	}
	now := time.Now()
	reaped := 0
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) != 4 {
			continue
		}
		name, attached, tag, created := parts[0], parts[1], parts[2], parts[3]
		if !isWSViewSession(name) || tag != "1" || attached != "0" {
			continue
		}
		if ts, err := strconv.ParseInt(created, 10, 64); err == nil && now.Sub(time.Unix(ts, 0)) < minAge {
			continue
		}
		_ = term.run(ctx, "kill-session", "-t", "="+name)
		reaped++
	}
	return reaped
}

// termWindow is a TerminalWindow with what the daemon alone needs.
type termWindow struct {
	TerminalWindow
	session   string
	sessionID string // "$3": the only form of a session that is a safe target
	index     int
	panePID   int
	front     bool // the pane that its window shows, in a list of panes
	tagged    bool
	scriptDir string // scriptDirKey of the folder
}

// termPlain is a tmux format modifier: a space for each control character.
const termPlain = "s/[\x01-\x1f\x7f]/ /:"

// termWindowFormat has one line for each window or pane. Names and paths can hold
// what separates the fields, so tmux takes control characters out of them.
const termWindowFormat = "#{" + termPlain + "session_name}\t#{window_index}\t#{" + termPlain + "window_name}\t#{window_active}\t#{" + termPlain + "pane_current_command}\t#{window_id}\t#{pane_pid}\t#{" +
	termTagOption + "}\t#{" + termScriptOption + "}\t#{" + termScriptDirOption + "}\t#{session_id}\t#{pane_active}\t#{" + termPlain + "pane_current_path}"

func (s *Server) parseTermWindow(line string) (termWindow, bool) {
	p := strings.SplitN(line, "\t", 13)
	if len(p) < 13 {
		return termWindow{}, false
	}
	idx, err := strconv.Atoi(p[1])
	win, ok := parseWindowID(p[5])
	if err != nil || !ok {
		return termWindow{}, false
	}
	pid, _ := strconv.Atoi(p[6])
	return termWindow{
		TerminalWindow: TerminalWindow{
			ID:       win,
			Name:     p[2],
			CWD:      shortenPathForDisplay(p[12], s.homeDir),
			Command:  p[4],
			Active:   p[3] == "1",
			Running:  paneRunning(pid, p[4]),
			ScriptID: p[8],
		},
		session:   p[0],
		sessionID: p[10],
		index:     idx,
		panePID:   pid,
		front:     p[11] == "1",
		tagged:    p[7] == "1",
		scriptDir: p[9],
	}, true
}

// listPanes asks tmux once for all that the port scan and the list of terminals need.
func (s *Server) listPanes(ctx context.Context) []termWindow {
	out, err := s.term.output(ctx, "list-panes", "-a", "-F", termWindowFormat)
	if err != nil {
		return nil
	}
	var panes []termWindow
	for _, line := range strings.Split(out, "\n") {
		if w, ok := s.parseTermWindow(line); ok && !isWSViewSession(w.session) {
			panes = append(panes, w)
		}
	}
	return panes
}

func (s *Server) listTermWindows(ctx context.Context) []termWindow {
	return windowsOfPanes(s.listPanes(ctx))
}

// windowsOfPanes is what the Terminal panel shows of all panes.
func windowsOfPanes(panes []termWindow) []termWindow {
	var parsed []termWindow
	for _, w := range panes {
		if w.front && !strings.HasPrefix(w.session, "_repose-cockpit-") {
			parsed = append(parsed, w)
		}
	}

	// Prefer canonical base sessions over grouped '~' client sessions.
	sort.SliceStable(parsed, func(i, j int) bool {
		gi := strings.Contains(parsed[i].session, "~")
		gj := strings.Contains(parsed[j].session, "~")
		if gi != gj {
			return !gi
		}
		if parsed[i].session != parsed[j].session {
			return parsed[i].session < parsed[j].session
		}
		return parsed[i].index < parsed[j].index
	})

	seen := make(map[string]bool, len(parsed))
	windows := parsed[:0]
	for _, w := range parsed {
		if seen[w.ID] || (!w.tagged && isAgentTUICommand(w.Command)) {
			continue
		}
		seen[w.ID] = true
		windows = append(windows, w)
	}
	return windows
}

// ListTerminals returns active tmux windows on the local machine (or synthetic
// shell tabs for non-local demo machines).
func (s *Server) ListTerminals(ctx context.Context, machine string) []TerminalWindow {
	if !s.fleet.IsLocal(machine) {
		m, ok := s.fleet.Get(machine)
		if !ok || m.State != StateRunning || m.Resting != nil {
			return []TerminalWindow{}
		}
		return []TerminalWindow{
			{
				ID:      machine + ":0",
				Name:    "shell",
				CWD:     m.DefaultRepo,
				Command: "bash",
				Active:  true,
			},
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return terminalWindows(s.listTermWindows(ctx))
}

func terminalWindows(list []termWindow) []TerminalWindow {
	windows := make([]TerminalWindow, 0, len(list))
	for _, w := range list {
		windows = append(windows, w.TerminalWindow)
	}
	return windows
}

// CreateTerminal opens a new tmux shell window and returns it. With a command
// it types that at the window's first prompt.
func (s *Server) CreateTerminal(ctx context.Context, machine string, req CreateTerminalRequest) (TerminalWindow, error) {
	command, err := cleanTerminalCommand(req.Command)
	if err != nil {
		return TerminalWindow{}, err
	}
	if !s.fleet.IsLocal(machine) {
		// A machine of the demo has no folders to look at: its checkout is all it has.
		name := sanitizeWindowName(req.Name)
		if name == "" {
			name = "shell"
		}
		return TerminalWindow{
			ID:      fmt.Sprintf("%s:%d", machine, time.Now().Unix()%100+1),
			Name:    name,
			CWD:     "/home/dev/" + machine,
			Command: "bash",
			Active:  true,
		}, nil
	}
	dir, err := s.projectDir(ctx, req.CWD)
	if err != nil {
		return TerminalWindow{}, err
	}
	w, err := s.openTermWindow(ctx, req.Name, dir, nil)
	if err != nil || command == "" {
		return w.TerminalWindow, err
	}
	if err := s.typeInWindow(ctx, &w, command); err != nil {
		return TerminalWindow{}, err
	}
	return w.TerminalWindow, nil
}

// maxTerminalCommand bounds a command that is typed for the user.
const maxTerminalCommand = 4000

func cleanTerminalCommand(command string) (string, error) {
	command = strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n"))
	if len(command) > maxTerminalCommand {
		return "", fmt.Errorf("the command is longer than %d characters", maxTerminalCommand)
	}
	for _, r := range command {
		if (r < ' ' && r != '\n' && r != '\t') || r == 0x7f {
			return "", errors.New("the command holds a control character")
		}
	}
	return command, nil
}

var (
	errOutsideProject = errors.New("open a folder of this project")
	errFolderGone     = errors.New("this folder no longer exists")
)

// projectDir checks a folder that a page names for a terminal or a script. It is
// the checkout, a linked worktree of the same repository, or a folder inside one of
// them. Worktrees are siblings of the checkout, so "under the project root" alone
// would shut out most threads. What a thread says about itself counts for nothing.
func (s *Server) projectDir(ctx context.Context, dir string) (string, error) {
	root := s.repoRootPath()
	dir = strings.TrimSpace(expandHome(dir))
	if dir == "" {
		return root, nil
	}
	if !filepath.IsAbs(dir) || hasControlChars(dir) {
		return "", errOutsideProject
	}
	dir = filepath.Clean(dir)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errFolderGone
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", errFolderGone
	}
	if canonRoot, err := filepath.EvalSymlinks(root); err == nil && isWithinDir(real, canonRoot) {
		return dir, nil
	}
	if home := s.gitHome(ctx, root); home != "" && home == s.gitHome(ctx, real) {
		return dir, nil
	}
	return "", errOutsideProject
}

// gitHome is the git folder that all worktrees of dir's repository share, "" when
// dir is in none.
func (s *Server) gitHome(ctx context.Context, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// openTermWindow opens a window named name in dir, tagged as Workspace's own,
// with the given extra window options. The caller has checked dir.
func (s *Server) openTermWindow(ctx context.Context, name, dir string, options map[string]string) (termWindow, error) {
	ctx, cancel := context.WithTimeout(ctx, termCommandTimeout)
	defer cancel()
	winName := sanitizeWindowName(name)
	if winName == "" {
		winName = "shell"
	}

	if _, err := exec.LookPath("tmux"); err != nil {
		return termWindow{}, errors.New("install tmux on this machine to open terminals")
	}
	// Two pages that open the first window at once must not both make the session.
	s.termMu.Lock()
	defer s.termMu.Unlock()

	// Pick existing primary session or create one named after the local slug.
	sess := s.fleet.LocalSlug()
	target := ""
	if existing := s.listTermWindows(ctx); len(existing) > 0 {
		target = existing[0].sessionID
	} else if s.term.run(ctx, "has-session", "-t", "="+sess) == nil {
		target = "=" + sess
	}

	var args []string
	if target == "" {
		args = s.term.newSessionArgs("new-session", "-d", "-P", "-F", termWindowFormat, "-s", sess, "-n", winName, "-c", tmuxFolder(dir))
	} else {
		// -d: a laptop attached to this session stays on its own window.
		args = []string{"new-window", "-d", "-P", "-F", termWindowFormat, "-t", target + ":", "-n", winName, "-c", tmuxFolder(dir)}
	}
	out, err := s.term.output(ctx, args...)
	if err != nil {
		return termWindow{}, errors.New("tmux could not open a window")
	}
	w, ok := s.parseTermWindow(out)
	if !ok {
		return termWindow{}, errors.New("tmux could not open a window")
	}
	w.tagged, w.Active, w.Running = true, true, false
	if w.CWD == "" {
		w.CWD = shortenPathForDisplay(dir, s.homeDir)
	}
	tag := []string{"set-option", "-w", "-t", w.ID, termTagOption, "1"}
	for k, v := range options {
		tag = append(tag, ";", "set-option", "-w", "-t", w.ID, k, v)
	}
	if err := s.term.run(ctx, tag...); err != nil {
		return termWindow{}, errors.New("tmux could not open a window")
	}
	return w, nil
}

func (s *Server) typeInWindow(ctx context.Context, w *termWindow, command string) error {
	ctx, cancel := context.WithTimeout(ctx, termPromptWait+termCommandTimeout)
	defer cancel()
	s.term.waitPrompt(ctx, w.ID)
	if err := s.term.typeLine(ctx, w.ID, command); err != nil {
		return errors.New("tmux could not type the command")
	}
	w.Running = true
	s.TriggerPortsScan()
	return nil
}

// DeleteTerminal closes a tmux window cleanly.
func (s *Server) DeleteTerminal(ctx context.Context, machine, windowID string) error {
	if !s.fleet.IsLocal(machine) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	win, ok := s.term.resolveWindow(ctx, windowID)
	if !ok {
		if _, isID := parseWindowID(windowID); isID {
			return nil // closed already
		}
		return errors.New("invalid terminal window id")
	}
	out, err := s.term.output(ctx, "display-message", "-p", "-t", win, "#{pane_current_command}\t#{"+termTagOption+"}")
	if command, tag, _ := strings.Cut(out, "\t"); err == nil && tag != "1" && isAgentTUICommand(command) {
		return errors.New("cannot close a window running an active agent")
	}
	if err := s.term.run(ctx, "kill-window", "-t", win); err != nil {
		return errors.New("tmux could not close the window")
	}
	s.TriggerPortsScan()
	return nil
}

func isAgentTUICommand(cmd string) bool {
	l := strings.ToLower(strings.TrimSpace(cmd))
	if l == "" {
		return false
	}
	if matchAgentKind(l) != "" {
		return true
	}
	for _, name := range []string{"claude", ".claude", "agy", "codex", ".codex", "opencode", "gemini", "pi"} {
		if l == name || strings.HasPrefix(l, name+"-") || strings.HasPrefix(l, name+".") {
			return true
		}
	}
	return false
}

// HandlePTYWS upgrades /ws/v1/pty?machine=&window=&cols=&rows=&proto= and bridges a
// linked tmux view session over a PTY using internal/wsframe.
func (s *Server) HandlePTYWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	machine := q.Get("machine")
	if machine == "" {
		machine = s.fleet.LocalSlug()
	}
	if !isSafeSlug(machine) || !s.fleet.Exists(machine) {
		http.Error(w, "invalid machine", http.StatusBadRequest)
		return
	}

	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	if cols < 10 || cols > 400 {
		cols = 120
	}
	if rows < 4 || rows > 200 {
		rows = 30
	}

	isLocal := s.fleet.IsLocal(machine)
	winParam := strings.TrimSpace(q.Get("window"))

	win, ok := "", false
	if isLocal {
		win, ok = s.term.resolveWindow(r.Context(), winParam)
		if _, isID := parseWindowID(winParam); !ok && !isID {
			// Fall back to first existing tmux window or create a new shell window.
			if existing := s.ListTerminals(r.Context(), machine); len(existing) > 0 {
				win, ok = existing[0].ID, true
			} else if created, err := s.openTermWindow(r.Context(), "shell", s.repoRootPath(), nil); err == nil {
				win, ok = created.ID, true
			}
		}
	}

	conn, brw, err := wsframe.Accept(w, r)
	if err != nil {
		return
	}
	s.ptySessions.Add(1)
	defer s.ptySessions.Add(-1)
	defer func() { _ = conn.Close() }()

	var writeMu sync.Mutex
	closeSent := false
	sendWS := func(op byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if closeSent {
			return net.ErrClosed
		}
		if op == wsframe.OpClose {
			closeSent = true
		}
		_ = conn.SetWriteDeadline(time.Now().Add(ptyWriteTimeout))
		return writeWSFrame(conn, op, payload)
	}

	if _, isID := parseWindowID(winParam); isLocal && isID && !ok {
		_ = sendWS(wsframe.OpClose, wsCloseBody(1000, "session ended"))
		return
	}

	ptyDone := make(chan struct{})
	wsDone := make(chan struct{})
	var input func([]byte)
	var control func(ptyControlMsg)

	var pane *paneStream
	// Only a page that asks: one from before it writes any text message on the screen.
	if isLocal && ok && q.Get("proto") == "pane" {
		pane, _ = s.term.openPane(r.Context(), win, cols, rows, sendWS)
	}
	if pane != nil {
		defer pane.close()
		input = pane.input
		control = func(c ptyControlMsg) {
			if c.Type == "ack" {
				pane.acked(c.Bytes)
			} else {
				pane.resize(int(c.Cols), int(c.Rows))
			}
		}
		go func() {
			defer close(ptyDone)
			_ = pane.run()
		}()
	} else {
		ptmx, end, err := s.attachPlain(machine, win, cols, rows)
		if err != nil {
			_ = sendWS(wsframe.OpBinary, []byte("Failed to open terminal: "+err.Error()+"\r\n"))
			return
		}
		defer end()
		input = func(b []byte) { _, _ = ptmx.Write(b) }
		control = func(c ptyControlMsg) {
			if c.Type == "resize" {
				_ = pty.Setsize(ptmx, &pty.Winsize{Cols: c.Cols, Rows: c.Rows})
			}
		}
		go func() {
			defer close(ptyDone)
			buf := make([]byte, 32<<10)
			for {
				n, rerr := ptmx.Read(buf)
				if n > 0 {
					if sendWS(wsframe.OpBinary, buf[:n]) != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
	}

	go func() {
		defer close(wsDone)
		reader := brw.Reader
		if reader == nil {
			reader = bufio.NewReader(conn)
		}
		for {
			_ = conn.SetReadDeadline(time.Now().Add(ptyReadTimeout))
			op, payload, _, rerr := wsframe.ReadMessage(reader, 1<<20, func(f wsframe.Frame) error {
				_ = conn.SetReadDeadline(time.Now().Add(ptyReadTimeout))
				switch f.Op {
				case wsframe.OpPing:
					return sendWS(wsframe.OpPong, f.Payload)
				case wsframe.OpClose:
					_ = sendWS(wsframe.OpClose, nil)
					return io.EOF
				}
				return nil
			})
			if rerr != nil {
				return
			}
			switch op {
			case wsframe.OpBinary:
				input(payload)
			case wsframe.OpText:
				var ctrl ptyControlMsg
				if json.Unmarshal(payload, &ctrl) != nil {
					input(payload)
					continue
				}
				if ctrl.Type == "ack" || (ctrl.Type == "resize" && ctrl.Cols >= 10 && ctrl.Cols <= 400 && ctrl.Rows >= 4 && ctrl.Rows <= 200) {
					control(ctrl)
				}
			}
		}
	}()

	ping := time.NewTicker(ptyPingEvery)
	defer ping.Stop()
	for {
		select {
		case <-ptyDone:
			_ = sendWS(wsframe.OpClose, wsCloseBody(1000, "session ended"))
			return
		case <-wsDone:
			return
		case <-ping.C:
			if sendWS(wsframe.OpPing, nil) != nil {
				return
			}
		}
	}
}

// attachPlain runs a tmux client on a PTY: for a window that is split into
// panes, for a tmux without control mode, and, with no window, a shell of its own.
func (s *Server) attachPlain(machine, win string, cols, rows int) (*os.File, func(), error) {
	var cmd *exec.Cmd
	view := ""
	if win != "" {
		var b [6]byte
		_, _ = rand.Read(b[:])
		view = wsViewSessionPrefix + hex.EncodeToString(b[:])
		ctx, cancel := context.WithTimeout(context.Background(), termCommandTimeout)
		defer cancel()
		// The page has no scrollback of a client that redraws one screen, so
		// tmux takes the wheel.
		if err := s.term.run(ctx, "new-session", "-d", "-s", view, "exec sleep 30", ";",
			"set-option", "-t", view, wsViewTagOption, "1", ";",
			"set-option", "-t", view, "destroy-unattached", "off", ";", // openPane says why
			"set-option", "-t", view, "status", "off", ";",
			"set-option", "-t", view, "mouse", "on", ";",
			"link-window", "-k", "-s", win, "-t", view+":^"); err != nil {
			s.term.endView(view)
			return nil, nil, errors.New("the window is gone")
		}
		cmd = s.term.command(context.Background(), "attach-session", "-t", "="+view)
	} else {
		cmd = exec.Command("bash", "--noprofile", "--norc", "-i")
		cmd.Dir = s.repoRootPath()
		cmd.Env = append(os.Environ(), fmt.Sprintf("PS1=dev@%s:\\w$ ", machine))
	}
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		if view != "" {
			s.term.endView(view)
		}
		return nil, nil, err
	}
	return ptmx, func() {
		_ = ptmx.Close()
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		_ = cmd.Wait()
		if view != "" {
			s.term.endView(view)
		}
	}, nil
}

func parseWindowTarget(id string) (session string, index int, ok bool) {
	sess, idxStr, found := strings.Cut(strings.TrimSpace(id), ":")
	if !found || !isSafeTmuxName(sess) || isWSViewSession(sess) {
		return "", 0, false
	}
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 || idx > 999 {
		return "", 0, false
	}
	return sess, idx, true
}

func sanitizeWindowName(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('-')
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func isSafeTmuxName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

func wsCloseBody(code uint16, reason string) []byte {
	return append([]byte{byte(code >> 8), byte(code)}, reason...)
}

func writeWSFrame(c net.Conn, op byte, payload []byte) error {
	_, err := c.Write(wsframe.Encode(op, payload, false))
	return err
}
