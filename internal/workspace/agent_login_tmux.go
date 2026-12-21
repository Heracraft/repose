package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	// defaultAgentLoginTmuxSocket names the private tmux server that holds login
	// panes. No command of this feature runs against the default tmux server,
	// where the user's agents live.
	defaultAgentLoginTmuxSocket = "repose-agent-login"

	// loginPaneCols is wide enough for every sign-in URL seen to fit on one line
	// (the Antigravity CLI's is 704 characters and it wraps its own output).
	loginPaneCols = 1000
	loginPaneRows = 50

	// loginTmuxTimeout bounds one tmux command (a client talking to the local
	// server; each takes single-digit milliseconds). It bounds nothing else.
	loginTmuxTimeout = 5 * time.Second

	// loginPaneWrapper runs the CLI, then prints the exit line and waits, because
	// a dead pane loses its screen. It is a constant: no tenant data enters it.
	// The CLI command is the wrapper's own positional parameters.
	loginPaneWrapper = `"$@"; printf '\n[repose-login-exit %s]\n' "$?"; exec sleep 1200`
)

// ErrAgentLoginTmuxSocket refuses a name for the private tmux server.
var ErrAgentLoginTmuxSocket = errors.New(`the agent login tmux socket name must not be empty, "default" or hold a slash`)

// ErrAgentLoginTmuxSocketShared refuses the production name for a daemon that
// runs beside the production one.
var ErrAgentLoginTmuxSocketShared = errors.New(`a daemon started with --isolate-dir must not use the tmux socket name "` + defaultAgentLoginTmuxSocket + `": it belongs to the machine's own daemon`)

// validAgentLoginTmuxSocket says whether name may be handed to `tmux -L`. The
// daemon runs kill-server on that socket at start and at stop, so it must
// never be the default server ("default" is the name tmux gives it), where
// the user's agents live, and never a path.
func validAgentLoginTmuxSocket(name string) bool {
	return name != "" && name != "default" && !strings.Contains(name, "/")
}

// MachineWorkspaceSocketPath is the machine's own daemon socket, the one
// systemd activates repose-workspace on and the api and guestd dial.
const MachineWorkspaceSocketPath = "/run/repose/workspace/workspace.sock"

// IsMachineWorkspaceSocket says whether path is the machine's own daemon
// socket.
func IsMachineWorkspaceSocket(path string) bool {
	path = strings.TrimSpace(path)
	return path != "" && filepath.Clean(path) == MachineWorkspaceSocketPath
}

// AgentLoginSocketSource is what decides the name of a daemon's private tmux
// server for agent logins.
type AgentLoginSocketSource struct {
	// Flag is --agent-login-tmux-socket, and FlagSet whether it was given.
	Flag    string
	FlagSet bool
	// IsolateDir is --isolate-dir: a daemon run beside the machine's own one.
	IsolateDir string
	// MachineSocket: this daemon serves the machine's own socket
	// (MachineWorkspaceSocketPath). It is the one daemon that takes the name
	// "repose-agent-login".
	MachineSocket bool
	// Listener names what any other daemon listens on, and so which daemon it
	// is across restarts: "unix:<path>", "tcp:<address>", or the identity of
	// a program that embeds the server. AgentLoginListenerIdentity builds it.
	Listener string
}

// AgentLoginListenerIdentity names a daemon by its listener: its Unix socket
// path when it has one, else its TCP address, else its preview address.
func AgentLoginListenerIdentity(socketPath, addr, previewAddr string) string {
	if p := strings.TrimSpace(socketPath); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		return "unix:" + filepath.Clean(p)
	}
	if a := strings.TrimSpace(addr); a != "" {
		return "tcp:" + a
	}
	if a := strings.TrimSpace(previewAddr); a != "" {
		return "tcp:" + a
	}
	return ""
}

func derivedAgentLoginTmuxSocket(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return defaultAgentLoginTmuxSocket + "-" + hex.EncodeToString(sum[:6])
}

// ResolveAgentLoginTmuxSocket names a daemon's private tmux server, or
// returns an error the daemon must not start on.
//
// Every daemon runs kill-server on its name at start and at stop, so two
// daemons must never share one. The name "repose-agent-login" belongs to the
// daemon that serves the machine's own socket and to no other: a second
// daemon on the same machine (a dev run on a TCP port, a test harness, a
// server embedded in the desktop app) would otherwise end the first one's
// live logins when it starts. In order:
//
//   - a name given by flag wins, after the check: not empty, not "default",
//     no slash, and not the production name for a daemon with --isolate-dir;
//   - the daemon on the machine's own socket gets "repose-agent-login";
//   - a daemon with --isolate-dir gets a name derived from that directory;
//   - any other daemon gets a name derived from its listener.
//
// A derived name is the same at every start of the same daemon, so its
// start-time kill-server still ends the panes its last run left.
func ResolveAgentLoginTmuxSocket(src AgentLoginSocketSource) (string, error) {
	isolateDir := strings.TrimSpace(src.IsolateDir)
	if src.FlagSet {
		name := strings.TrimSpace(src.Flag)
		if !validAgentLoginTmuxSocket(name) {
			return "", ErrAgentLoginTmuxSocket
		}
		if isolateDir != "" && name == defaultAgentLoginTmuxSocket {
			return "", ErrAgentLoginTmuxSocketShared
		}
		return name, nil
	}
	if isolateDir != "" {
		abs, err := filepath.Abs(isolateDir)
		if err != nil {
			abs = isolateDir
		}
		return derivedAgentLoginTmuxSocket(filepath.Clean(abs)), nil
	}
	if src.MachineSocket {
		return defaultAgentLoginTmuxSocket, nil
	}
	return derivedAgentLoginTmuxSocket(strings.TrimSpace(src.Listener)), nil
}

// errLoginTmux is the only error the tmux driver returns. It never wraps
// tmux's output, which can hold a screen.
var errLoginTmux = errors.New("agent login: tmux command failed")

// loginTmux drives the private tmux server. Every call is
// `tmux -L <socket> -f /dev/null ...`: -f /dev/null keeps the user's
// ~/.tmux.conf and its plugins (logging, resurrect) from loading.
type loginTmux struct {
	socket string
	env    []string
	home   string
	// testOK lets a test run tmux through this driver. Without it no tmux
	// command runs under `go test`: a Server built by some other test, here or
	// in a package that embeds the server, would otherwise run kill-server on
	// a name a real daemon of the same machine may hold.
	testOK bool
}

func (t *loginTmux) command(ctx context.Context, args ...string) *exec.Cmd {
	if testing.Testing() && t.socket == defaultAgentLoginTmuxSocket {
		// A test on a repose machine would kill the production daemon's login
		// panes. Tests pass their own socket name.
		panic("agent login: a test used the production tmux socket name")
	}
	if !validAgentLoginTmuxSocket(t.socket) || (testing.Testing() && !t.testOK) {
		// Whatever configured this name, no tmux command runs on it: the
		// command fails before it starts.
		return &exec.Cmd{Err: errLoginTmux}
	}
	// tmux comes from the PATH the pane runs with, as the CLIs do.
	bin, err := lookPathIn("tmux", t.env)
	if err != nil {
		bin = "tmux"
	}
	full := append([]string{"-L", t.socket, "-f", "/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	cmd.Env = t.env
	cmd.Dir = t.home
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	return cmd
}

func (t *loginTmux) run(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), loginTmuxTimeout)
	defer cancel()
	if err := t.command(ctx, args...).Run(); err != nil {
		return errLoginTmux
	}
	return nil
}

func (t *loginTmux) output(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loginTmuxTimeout)
	defer cancel()
	cmd := t.command(ctx, args...)
	out := &limitedBuffer{max: 256 << 10}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return "", errLoginTmux
	}
	return out.buf.String(), nil
}

func loginSessionName(agent AgentKind) string { return "login-" + string(agent) }

// loginPaneTarget names the session's one pane, with an exact session match.
func loginPaneTarget(agent AgentKind) string { return "=" + loginSessionName(agent) + ":" }

// start creates the session and runs argv in its one pane. BROWSER=/bin/true
// keeps the guest's URL helper from writing the sign-in URL to
// ~/.cache/repose/open-urls and from opening it on an attached laptop.
func (t *loginTmux) start(agent AgentKind, argv []string) error {
	args := []string{
		"set-option", "-g", "history-limit", "0", ";",
		"set-option", "-g", "status", "off", ";",
		"new-session", "-d", "-s", loginSessionName(agent),
		"-x", strconv.Itoa(loginPaneCols), "-y", strconv.Itoa(loginPaneRows),
		"-c", t.home, "-e", "BROWSER=/bin/true", "--",
		"/bin/sh", "-c", loginPaneWrapper, "repose-agent-login",
	}
	return t.run(append(args, argv...)...)
}

// capture returns the pane's visible screen, with tmux's own wraps joined.
// The caller hands the text to a parser and to nothing else.
func (t *loginTmux) capture(agent AgentKind) (string, error) {
	return t.output("capture-pane", "-p", "-J", "-t", loginPaneTarget(agent))
}

// panePID returns the pid of the pane's wrapper shell, the leader of the
// CLI's process group.
func (t *loginTmux) panePID(agent AgentKind) int {
	out, err := t.output("display-message", "-p", "-t", loginPaneTarget(agent), "#{pane_pid}")
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(out))
	return pid
}

// paste types code into the pane and presses Enter. The code travels on
// stdin to load-buffer, so no argv holds it; paste-buffer -d deletes the
// buffer, and the deferred delete covers a paste that failed.
func (t *loginTmux) paste(agent AgentKind, attemptID string, code hiddenText) error {
	buf := "code-" + attemptID
	ctx, cancel := context.WithTimeout(context.Background(), loginTmuxTimeout)
	defer cancel()
	load := t.command(ctx, "load-buffer", "-b", buf, "-")
	load.Stdin = strings.NewReader(code.reveal())
	if err := load.Run(); err != nil {
		return errLoginTmux
	}
	defer func() { _ = t.run("delete-buffer", "-b", buf) }()
	if err := t.run("paste-buffer", "-d", "-p", "-b", buf, "-t", loginPaneTarget(agent)); err != nil {
		return err
	}
	return t.sendEnter(agent)
}

func (t *loginTmux) sendEnter(agent AgentKind) error {
	return t.run("send-keys", "-t", loginPaneTarget(agent), "Enter")
}

func (t *loginTmux) hasSession(agent AgentKind) bool {
	return t.run("has-session", "-t", "="+loginSessionName(agent)) == nil
}

func (t *loginTmux) killSession(agent AgentKind) {
	_ = t.run("kill-session", "-t", "="+loginSessionName(agent))
}

// killServer ends the private server and every login pane on it. "No server
// running" is the usual answer and is not an error.
func (t *loginTmux) killServer() {
	_ = t.run("kill-server")
}

// procStartTime reads a process's start time (field 22 of /proc/<pid>/stat),
// which with the pid names one process for good. It returns "" off Linux.
func procStartTime(pid int) string {
	if pid <= 1 {
		return ""
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	s := string(raw)
	// The command name is in parentheses and may hold spaces.
	if i := strings.LastIndexByte(s, ')'); i >= 0 {
		fields := strings.Fields(s[i+1:])
		if len(fields) > 19 {
			return fields[19]
		}
	}
	return ""
}

// reapLoginProcessGroup kills what is left of a login pane's process group
// once the session is gone. A CLI that ignores the hangup tmux sends would
// otherwise stay for good. pid is the pane's wrapper shell, the group's
// leader, and startTime is its start time read when the pane started.
func reapLoginProcessGroup(pid int, startTime string, grace time.Duration) {
	if pid <= 1 || startTime == "" {
		return
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if syscall.Kill(-pid, 0) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The kernel keeps a pid number out of use while a process group still
	// carries it, so a group that outlived its leader is still the login's.
	// A live process under that pid with another start time is a new one that
	// took the number after the whole group ended: leave it alone.
	if now := procStartTime(pid); now != "" && now != startTime {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
