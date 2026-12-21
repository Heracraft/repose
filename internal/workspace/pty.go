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
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func isWSViewSession(name string) bool {
	return strings.HasPrefix(name, wsViewSessionPrefix)
}

// ReapOrphanViews kills unattached _repose-ws-* tmux linked view sessions older
// than minAge so crashed or abruptly dropped clients never leak sessions.
func ReapOrphanViews(minAge time.Duration) int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "list-sessions", "-F",
		"#{session_name}\t#{session_attached}\t#{"+wsViewTagOption+"}\t#{session_created}").Output()
	if err != nil {
		return 0
	}
	now := time.Now()
	reaped := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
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
		_ = exec.CommandContext(ctx, "tmux", "kill-session", "-t", "="+name).Run()
		reaped++
	}
	return reaped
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

	format := "#{session_name}\t#{window_index}\t#{window_name}\t#{window_active}\t#{pane_current_command}\t#{pane_current_path}\t#{window_id}"
	out, err := exec.CommandContext(ctx, "tmux", "list-windows", "-a", "-F", format).Output()
	if err != nil {
		return []TerminalWindow{}
	}

	type rawWin struct {
		sess    string
		idx     int
		name    string
		active  bool
		command string
		cwd     string
		winID   string
	}
	var parsed []rawWin
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 6 {
			continue
		}
		sess := parts[0]
		if isWSViewSession(sess) || strings.HasPrefix(sess, "_repose-cockpit-") {
			continue
		}
		idx, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		winID := ""
		if len(parts) >= 7 {
			winID = parts[6]
		}
		parsed = append(parsed, rawWin{
			sess:    sess,
			idx:     idx,
			name:    parts[2],
			active:  parts[3] == "1",
			command: parts[4],
			cwd:     parts[5],
			winID:   winID,
		})
	}

	// Prefer canonical base sessions over grouped '~' client sessions.
	sort.SliceStable(parsed, func(i, j int) bool {
		gi := strings.Contains(parsed[i].sess, "~")
		gj := strings.Contains(parsed[j].sess, "~")
		if gi != gj {
			return !gi
		}
		if parsed[i].sess != parsed[j].sess {
			return parsed[i].sess < parsed[j].sess
		}
		return parsed[i].idx < parsed[j].idx
	})

	seenKey := make(map[string]bool)
	seenWinID := make(map[string]bool)
	windows := make([]TerminalWindow, 0, len(parsed))
	for _, rw := range parsed {
		if !isSafeTmuxName(rw.sess) {
			continue
		}
		if isAgentTUICommand(rw.command) {
			continue
		}
		key := fmt.Sprintf("%s:%d", rw.sess, rw.idx)
		if seenKey[key] || (rw.winID != "" && seenWinID[rw.winID]) {
			continue
		}
		seenKey[key] = true
		if rw.winID != "" {
			seenWinID[rw.winID] = true
		}
		windows = append(windows, TerminalWindow{
			ID:      key,
			Name:    rw.name,
			CWD:     shortenPathForDisplay(rw.cwd, s.homeDir),
			Command: rw.command,
			Active:  rw.active,
		})
	}
	return windows
}

// CreateTerminal opens a new tmux shell window and returns it.
func (s *Server) CreateTerminal(ctx context.Context, machine string, req CreateTerminalRequest) (TerminalWindow, error) {
	if !s.fleet.IsLocal(machine) {
		name := sanitizeWindowName(req.Name)
		if name == "" {
			name = "shell"
		}
		return TerminalWindow{
			ID:      fmt.Sprintf("%s:%d", machine, time.Now().Unix()%100+1),
			Name:    name,
			CWD:     fallbackStr(req.CWD, "/home/dev/"+machine),
			Command: "bash",
			Active:  true,
		}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	dir := strings.TrimSpace(expandHome(req.CWD))
	if dir == "" {
		dir = s.repoRootPath()
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = s.repoRootPath()
	}
	winName := sanitizeWindowName(req.Name)
	if winName == "" {
		winName = "shell"
	}

	// Pick existing primary session or create one named after the local slug.
	sess := s.fleet.LocalSlug()
	if existing := s.ListTerminals(ctx, machine); len(existing) > 0 {
		if base, _, ok := parseWindowTarget(existing[0].ID); ok {
			sess = base
		}
	}

	if exec.CommandContext(ctx, "tmux", "has-session", "-t", "="+sess).Run() != nil {
		out, err := exec.CommandContext(ctx, "tmux", "new-session", "-d", "-P", "-F", "#{session_name}\t#{window_index}\t#{window_name}\t#{pane_current_command}\t#{pane_current_path}", "-s", sess, "-n", winName, "-c", dir).CombinedOutput()
		if err != nil {
			return TerminalWindow{}, fmt.Errorf("tmux new-session: %s", strings.TrimSpace(string(out)))
		}
		if w, ok := parseCreatedWindow(string(out), s.homeDir); ok {
			return w, nil
		}
		return TerminalWindow{ID: sess + ":0", Name: winName, CWD: shortenPathForDisplay(dir, s.homeDir), Command: "bash", Active: true}, nil
	}

	out, err := exec.CommandContext(ctx, "tmux", "new-window", "-P", "-F", "#{session_name}\t#{window_index}\t#{window_name}\t#{pane_current_command}\t#{pane_current_path}", "-t", sess+":", "-n", winName, "-c", dir).CombinedOutput()
	if err != nil {
		return TerminalWindow{}, fmt.Errorf("tmux new-window: %s", strings.TrimSpace(string(out)))
	}
	if w, ok := parseCreatedWindow(string(out), s.homeDir); ok {
		return w, nil
	}
	return TerminalWindow{ID: sess + ":0", Name: winName, CWD: shortenPathForDisplay(dir, s.homeDir), Command: "bash", Active: true}, nil
}

// DeleteTerminal closes a tmux window cleanly.
func (s *Server) DeleteTerminal(ctx context.Context, machine, windowID string) error {
	if !s.fleet.IsLocal(machine) {
		return nil
	}
	sess, idx, ok := parseWindowTarget(windowID)
	if !ok {
		return errors.New("invalid terminal window id")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	target := fmt.Sprintf("%s:%d", sess, idx)
	if out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", target, "#{pane_current_command}").Output(); err == nil {
		if isAgentTUICommand(string(out)) {
			return errors.New("cannot close a window running an active agent")
		}
	}
	return exec.CommandContext(ctx, "tmux", "kill-window", "-t", target).Run()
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

// HandlePTYWS upgrades /ws/v1/pty?machine=&window=&cols=&rows= and bridges a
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

	var sess string
	var winIdx int
	var ok bool
	if isLocal {
		sess, winIdx, ok = parseWindowTarget(winParam)
		if !ok {
			// Fall back to first existing tmux window or create a new shell window.
			existing := s.ListTerminals(r.Context(), machine)
			if len(existing) > 0 {
				sess, winIdx, ok = parseWindowTarget(existing[0].ID)
			}
			if !ok {
				created, err := s.CreateTerminal(r.Context(), machine, CreateTerminalRequest{Name: "shell"})
				if err == nil {
					sess, winIdx, ok = parseWindowTarget(created.ID)
				}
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

	var cmd *exec.Cmd
	var viewSess string

	if isLocal && ok {
		var randBytes [6]byte
		_, _ = rand.Read(randBytes[:])
		viewSess = wsViewSessionPrefix + hex.EncodeToString(randBytes[:])
		script := wsViewAttachScript(sess, viewSess, winIdx)
		cmd = exec.Command("bash", "-c", script)
		cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	} else {
		// Interactive fallback shell (when tmux is unavailable or on demo machine).
		cmd = exec.Command("bash", "--noprofile", "--norc", "-i")
		cmd.Dir = s.repoRootPath()
		cmd.Env = append(os.Environ(),
			"TERM=xterm-256color",
			"COLORTERM=truecolor",
			fmt.Sprintf("PS1=dev@%s:\\w$ ", machine),
		)
	}

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		_ = writeWSFrame(conn, wsframe.OpBinary, []byte("Failed to open terminal: "+err.Error()+"\r\n"))
		return
	}

	defer func() {
		_ = ptmx.Close()
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		_ = cmd.Wait()
		if viewSess != "" {
			killView := func() {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				_ = exec.CommandContext(ctx, "tmux", "kill-session", "-t", "="+viewSess).Run()
			}
			killView()
			time.AfterFunc(2*time.Second, killView)
		}
	}()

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

	ptyDone := make(chan struct{})
	wsDone := make(chan struct{})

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
				if len(payload) > 0 {
					_, _ = ptmx.Write(payload)
				}
			case wsframe.OpText:
				var ctrl ptyControlMsg
				if json.Unmarshal(payload, &ctrl) == nil && ctrl.Type == "resize" {
					if ctrl.Cols >= 10 && ctrl.Cols <= 400 && ctrl.Rows >= 4 && ctrl.Rows <= 200 {
						_ = pty.Setsize(ptmx, &pty.Winsize{Cols: ctrl.Cols, Rows: ctrl.Rows})
					}
				} else if len(payload) > 0 {
					_, _ = ptmx.Write(payload)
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

func wsViewAttachScript(base, view string, idx int) string {
	b, v := shellQuote(base), shellQuote(view)
	return fmt.Sprintf(
		`tmux new-session -d -t %[5]s -s %[2]s \; set-option -t %[2]s %[4]s 1 \; set-option -t %[2]s status off `+
			`&& tmux select-window -t %[2]s:%[3]d `+
			`&& exec tmux attach-session -t %[2]s \; set-option -t %[2]s destroy-unattached on; `+
			`printf 'tmux window %%s:%%d is gone.\r\n' %[1]s %[3]d; tmux kill-session -t %[2]s 2>/dev/null; exit 1`,
		b, v, idx, wsViewTagOption, shellQuote("="+base))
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

func parseCreatedWindow(out, homeDir string) (TerminalWindow, bool) {
	parts := strings.Split(strings.TrimSpace(out), "\t")
	if len(parts) < 5 {
		return TerminalWindow{}, false
	}
	idx, err := strconv.Atoi(parts[1])
	if err != nil {
		return TerminalWindow{}, false
	}
	return TerminalWindow{
		ID:      fmt.Sprintf("%s:%d", parts[0], idx),
		Name:    parts[2],
		Command: parts[3],
		CWD:     shortenPathForDisplay(parts[4], homeDir),
		Active:  true,
	}, true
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

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func wsCloseBody(code uint16, reason string) []byte {
	return append([]byte{byte(code >> 8), byte(code)}, reason...)
}

func writeWSFrame(c net.Conn, op byte, payload []byte) error {
	_, err := c.Write(wsframe.Encode(op, payload, false))
	return err
}
