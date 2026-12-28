package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// termTagOption marks a window that Workspace opened. Its tab stays when an
	// agent CLI runs in it; other windows with an agent are the agent's own.
	termTagOption = "@repose_ws_term"
	// termScriptOption and termScriptDirOption say which saved script a window
	// was opened for, and in which folder.
	termScriptOption    = "@repose_ws_script"
	termScriptDirOption = "@repose_ws_script_dir"

	isolatedTermSocketPrefix = "repose-term-"
	termCommandTimeout       = 5 * time.Second
	termPromptWait           = 3 * time.Second
	promptSettles            = 200 * time.Millisecond
)

var errTermTmux = errors.New("terminals: no tmux server for this daemon")

// termTmux runs tmux for the Terminal panel. With no socket it is the user's own
// tmux server, the one `repose attach` shows. A daemon with --isolate-dir has a
// server of its own, so it neither lists nor closes the machine's windows.
type termTmux struct {
	socket string
}

// IsolatedTerminalTmuxSocket names the tmux server of a daemon that runs with
// --isolate-dir. The same folder gives the same name, so its shells are still
// there after that daemon restarts.
func IsolatedTerminalTmuxSocket(isolateDir string) string {
	dir := strings.TrimSpace(isolateDir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return isolatedTermSocketPrefix + hex.EncodeToString(sum[:6])
}

func (t *termTmux) command(ctx context.Context, args ...string) *exec.Cmd {
	if t == nil || strings.Contains(t.socket, "/") || (testing.Testing() && t.socket == "") {
		// A test on a repose machine would type into the user's own windows.
		return &exec.Cmd{Err: errTermTmux}
	}
	if t.socket == "" {
		return exec.CommandContext(ctx, "tmux", args...)
	}
	// The user's tmux.conf stays out: a plugin there can restore or save sessions.
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-L", t.socket, "-f", "/dev/null"}, args...)...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_PANE=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

func (t *termTmux) run(ctx context.Context, args ...string) error {
	return t.command(ctx, args...).Run()
}

func (t *termTmux) output(ctx context.Context, args ...string) (string, error) {
	out, err := t.command(ctx, args...).Output()
	return strings.TrimRight(string(out), "\n"), err
}

// tmuxFolder writes a path for -c. tmux reads formats in it: #S is the session's
// name, and #(...) runs a command. And a ";" that ends an argument ends the tmux
// command, unless a backslash stands before it.
func tmuxFolder(dir string) string {
	dir = strings.ReplaceAll(dir, "#", "##")
	if rest, ok := strings.CutSuffix(dir, ";"); ok {
		return rest + `\;`
	}
	return dir
}

// newSessionArgs puts the options a server of our own needs before its first
// session. The user's server has them from its tmux.conf.
func (t *termTmux) newSessionArgs(args ...string) []string {
	if t.socket == "" {
		return args
	}
	return append([]string{
		"set-option", "-g", "default-terminal", "tmux-256color", ";",
		"set-option", "-g", "history-limit", "50000", ";",
		"set-option", "-s", "escape-time", "10", ";",
	}, args...)
}

// typeLine types text at the prompt of target and presses Enter. The text goes
// in by stdin: an argument that ends in ";" would end the tmux command, and
// every argument shows in ps.
func (t *termTmux) typeLine(ctx context.Context, target, text string) error {
	buf := "repose-ws-" + shortRandHex(4)
	load := t.command(ctx, "load-buffer", "-b", buf, "-")
	load.Stdin = strings.NewReader(text)
	if err := load.Run(); err != nil {
		return err
	}
	paste := []string{"paste-buffer", "-d", "-r", "-b", buf, "-t", target}
	if strings.Contains(text, "\n") {
		paste = append(paste, "-p") // one paste, not one command per line
	}
	if err := t.run(ctx, paste...); err != nil {
		_ = t.run(context.WithoutCancel(ctx), "delete-buffer", "-b", buf)
		return err
	}
	return t.run(ctx, "send-keys", "-t", target, "Enter")
}

// waitPrompt waits until the shell has drawn something and then stood still for a
// moment, so that what is typed lands after its prompt and shows once.
func (t *termTmux) waitPrompt(ctx context.Context, target string) {
	deadline := time.Now().Add(termPromptWait)
	last, since := "", time.Now()
	for time.Now().Before(deadline) && ctx.Err() == nil {
		out, err := t.output(ctx, "display-message", "-p", "-t", target, "#{cursor_x} #{cursor_y} #{history_size}", ";", "capture-pane", "-p", "-t", target)
		if err != nil {
			return
		}
		if out != last {
			last, since = out, time.Now()
		}
		_, screen, _ := strings.Cut(out, "\n")
		if strings.TrimSpace(screen) != "" && time.Since(since) >= promptSettles {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
}

// waitIdle reports whether the shell of target has its prompt back within d.
func (t *termTmux) waitIdle(ctx context.Context, target string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		out, err := t.output(ctx, "display-message", "-p", "-t", target, "#{pane_pid}\t#{pane_current_command}")
		if err != nil {
			return false
		}
		pid, name, _ := strings.Cut(out, "\t")
		n, _ := strconv.Atoi(pid)
		if !paneBusy(n, name) {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(60 * time.Millisecond)
	}
}

// paneBusy reports whether something other than the pane's own shell has the
// terminal.
func paneBusy(panePID int, command string) bool {
	if runtime.GOOS == "linux" && panePID > 0 {
		if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", panePID)); err == nil {
			if pgrp, tpgid, ok := parseStatForeground(string(raw)); ok {
				return tpgid > 0 && tpgid != pgrp
			}
		}
	}
	return !isShellName(command)
}

// promptGrace is how long a shell of the shell counts as its prompt being drawn.
const promptGrace = 1500 * time.Millisecond

// paneRunning is paneBusy for a list that people see: a prompt that runs a few
// commands of its own (starship, git) is no program of the user's.
func paneRunning(panePID int, command string) bool {
	if !paneBusy(panePID, command) {
		return false
	}
	if runtime.GOOS != "linux" || (!isShellName(command) && command != "starship") {
		return true
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", panePID))
	if err != nil {
		return true
	}
	_, tpgid, ok := parseStatForeground(string(raw))
	if !ok {
		return true
	}
	age, ok := procAge(tpgid)
	return ok && age > promptGrace
}

// procAge is how long a process has run, from its start in ticks after boot
// (field 22 of its stat; Linux counts 100 a second for user space).
func procAge(pid int) (time.Duration, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	up, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	stat := string(raw)
	f := strings.Fields(stat[strings.LastIndex(stat, ")")+1:])
	u := strings.Fields(string(up))
	if len(f) < 20 || len(u) == 0 {
		return 0, false
	}
	ticks, err1 := strconv.ParseInt(f[19], 10, 64)
	secs, err2 := strconv.ParseFloat(u[0], 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return time.Duration(secs*float64(time.Second)) - time.Duration(ticks)*10*time.Millisecond, true
}

// parseStatForeground reads pgrp and tpgid from /proc/PID/stat.
func parseStatForeground(stat string) (pgrp, tpgid int, ok bool) {
	end := strings.LastIndex(stat, ")")
	if end < 0 {
		return 0, 0, false
	}
	f := strings.Fields(stat[end+1:]) // state ppid pgrp session tty_nr tpgid
	if len(f) < 6 {
		return 0, 0, false
	}
	pgrp, err1 := strconv.Atoi(f[2])
	tpgid, err2 := strconv.Atoi(f[5])
	return pgrp, tpgid, err1 == nil && err2 == nil
}

func isShellName(command string) bool {
	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(command)), "-") {
	case "", "bash", "zsh", "fish", "sh", "dash", "ksh", "nu", "xonsh", "elvish", "tcsh":
		return true
	}
	return false
}

// parseWindowID accepts tmux's own window id ("@12"), which tmux never gives to
// another window. An index ("todo-app:2") can move when a window before it closes.
func parseWindowID(id string) (string, bool) {
	id = strings.TrimSpace(id)
	n, found := strings.CutPrefix(id, "@")
	if !found || n == "" || len(n) > 9 {
		return "", false
	}
	for _, r := range n {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return id, true
}

// resolveWindow turns the id a page sends into a live window's id. Pages from
// before window ids send "session:index".
func (t *termTmux) resolveWindow(ctx context.Context, id string) (string, bool) {
	target := ""
	if win, ok := parseWindowID(id); ok {
		target = win
	} else if sess, idx, ok := parseWindowTarget(id); ok {
		target = fmt.Sprintf("=%s:%d", sess, idx)
	} else {
		return "", false
	}
	out, err := t.output(ctx, "display-message", "-p", "-t", target, "#{window_id}")
	if err != nil {
		return "", false
	}
	win, ok := parseWindowID(out)
	if ok && strings.HasPrefix(target, "@") && win != target {
		return "", false
	}
	return win, ok
}
