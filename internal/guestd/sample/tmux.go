package sample

import (
	"context"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/agentproc"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// Agents are the window names that mean an agent, from
// docs/interfaces/guest-conventions.md. Further instances of an agent get
// "<agent>-N" for any N >= 2 (DECISIONS I-253), which AgentOf also
// recognises.
var Agents = []string{"claude", "opencode", "codex", "gemini", "agy", "pi"}

// binaries and matchesBinary live in internal/agentproc, which is a leaf:
// the hook socket needs IsAgentCommand and must not link this package's
// generated protobuf to get it (DECISIONS I-729).
var binaries = agentproc.Binaries

// isAgentCommand reports whether comm is one of the process names the
// agent runs as.
func isAgentCommand(agent, comm string) bool { return agentproc.IsAgentCommand(agent, comm) }

// IsAgentCommand is isAgentCommand for callers outside this package.
// internal/agentproc is the one to import in a new caller.
func IsAgentCommand(agent, comm string) bool { return agentproc.IsAgentCommand(agent, comm) }

func matchesBinary(wants []string, name string) bool { return agentproc.Matches(wants, name) }

// HookedAgents are the agents whose turns are always reported by a real
// hook. gemini, agy and pi report through the platform extensions and
// the agy plugin (I-690, I-1762),
// which a user may replace, so they count as hooked once a hook from
// their window arrives; until then they fall back to the pane-idle
// heuristic, and the event says so ("gemini went idle"), and show
// running (I-694).
var HookedAgents = map[string]bool{"claude": true, "codex": true, "opencode": true}

// PromptHookedAgents are the agents whose prompts are always reported by a
// hook the base installs and the user cannot drop: Claude Code's merged
// settings and Codex's /etc/codex/config.toml (I-690). Their state comes
// from hooks from the start (I-694). Any other agent's does once its
// window sent a prompt hook; one that sends none stays running.
var PromptHookedAgents = map[string]bool{"claude": true, "codex": true}

// AgentOf maps a tmux window name to an agent name, or "" if the window is not
// an agent window. "claude" and "claude-2" are both claude.
// AgentByCommand is the agent whose program a pane's foreground process
// is, "" for none (I-421). Gemini's `node` is left out: a dev server is
// node too, so gemini counts only in a window named after it.
func AgentByCommand(comm string) string {
	if comm == "" {
		return ""
	}
	for _, a := range Agents {
		var wants []string
		for _, b := range binaries[a] {
			if b != "node" {
				wants = append(wants, b)
			}
		}
		if matchesBinary(wants, comm) {
			return a
		}
	}
	return ""
}

func AgentOf(window string) string {
	for _, a := range Agents {
		if window == a || strings.HasPrefix(window, a+"-") {
			rest := strings.TrimPrefix(window, a+"-")
			if window == a {
				return a
			}
			if rest != "" && allDigits(rest) {
				return a
			}
		}
	}
	return ""
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// tmuxWindow is one row of `tmux list-windows`.
type tmuxWindow struct {
	Name         string
	PanePID      int
	PaneCommand  string
	LastActivity int64  // unix seconds, 0 when tmux did not report it
	PaneID       string // immutable pane id, e.g. "%131" (I-2089)
	WindowID     string // immutable window id, e.g. "@131" (I-2089)
	WindowIndex  string // window index in session, e.g. "4" (I-2089)
	InMode       bool   // pane_in_mode == "1" (tmux copy-mode, I-2089)
	CWD          string // pane_current_path; local relay only, never logged or sent off-guest (I-2090)
}

// tmuxClient runs tmux as dev. tmux is the only thing guestd forks for on the
// sampling path, which is why the watcher caches the result.
type tmuxClient struct {
	paths sysdep.Paths
	run   sysdep.Runner
}

// tmuxFailure classifies a non-zero tmux exit into a bounded reason, so the
// failure is logged without the message, which carries the project slug.
// Silently reporting "no windows" for any of these is how a guest looks idle
// while an agent is working in it.
func tmuxFailure(stderr string) string {
	switch {
	case strings.Contains(stderr, "no server running"):
		return "server_down"
	case strings.Contains(stderr, "can't find session"), strings.Contains(stderr, "session not found"):
		return "session_missing"
	case strings.Contains(stderr, "error connecting"), strings.Contains(stderr, "Permission denied"):
		return "connect_failed"
	case strings.Contains(stderr, "not found"), strings.Contains(stderr, "No such file"):
		return "tmux_missing"
	default:
		return "other"
	}
}

// listWindows returns the windows of the project's session, and whether a
// tmux server is running at all.
func (t tmuxClient) listWindows(ctx context.Context, session string) ([]tmuxWindow, bool, error) {
	const format = "#{window_name}\t#{pane_pid}\t#{pane_current_command}\t#{window_activity}\t#{pane_id}\t#{window_id}\t#{window_index}\t#{pane_in_mode}\t#{pane_current_path}"
	res, err := t.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"tmux", "list-windows", "-t", session, "-F", format},
		User:      "dev",
		Env:       sysdep.TmuxEnv(t.paths, "dev"),
		MaxOutput: 32 << 10,
	})
	if err != nil {
		return nil, false, sysdep.Errf(sysdep.CodeInternal, "list tmux windows: %w", err)
	}
	if res.ExitCode != 0 {
		reason := tmuxFailure(string(res.Stderr))
		if reason == "server_down" {
			return nil, false, nil
		}
		if reason == "session_missing" {
			// The project is not set up yet; that is a state, not a fault.
			return nil, true, nil
		}
		return nil, true, sysdep.Errf(sysdep.CodeInternal,
			"list tmux windows: tmux exited %d (%s)", res.ExitCode, reason)
	}
	var out []tmuxWindow
	for _, line := range strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		pid, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		w := tmuxWindow{Name: parts[0], PanePID: pid, PaneCommand: parts[2]}
		if len(parts) > 3 {
			if ts, err := strconv.ParseInt(parts[3], 10, 64); err == nil {
				w.LastActivity = ts
			}
		}
		if len(parts) > 4 {
			w.PaneID = strings.TrimSpace(parts[4])
		}
		if len(parts) > 5 {
			w.WindowID = strings.TrimSpace(parts[5])
		}
		if len(parts) > 6 {
			w.WindowIndex = strings.TrimSpace(parts[6])
		}
		if len(parts) > 7 {
			w.InMode = strings.TrimSpace(parts[7]) == "1"
		}
		if len(parts) > 8 {
			w.CWD = strings.TrimSpace(parts[8])
		}
		out = append(out, w)
	}
	return out, true, nil
}

// tmuxPane is one row of `tmux list-panes -s`.
type tmuxPane struct {
	Window  string
	PID     int
	Command string
}

// listPanes returns every pane of the project's session, in every window.
// list-windows reports only each window's active pane, so an agent in a
// split pane would be missed (DECISIONS I-200).
func (t tmuxClient) listPanes(ctx context.Context, session string) ([]tmuxPane, error) {
	const format = "#{window_name}\t#{pane_pid}\t#{pane_current_command}"
	res, err := t.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"tmux", "list-panes", "-s", "-t", session, "-F", format},
		User:      "dev",
		Env:       sysdep.TmuxEnv(t.paths, "dev"),
		MaxOutput: 64 << 10,
	})
	if err != nil {
		return nil, sysdep.Errf(sysdep.CodeInternal, "list tmux panes: %w", err)
	}
	if res.ExitCode != 0 {
		reason := tmuxFailure(string(res.Stderr))
		if reason == "server_down" || reason == "session_missing" {
			return nil, nil
		}
		return nil, sysdep.Errf(sysdep.CodeInternal,
			"list tmux panes: tmux exited %d (%s)", res.ExitCode, reason)
	}
	var out []tmuxPane
	for _, line := range strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		pid, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		out = append(out, tmuxPane{Window: parts[0], PID: pid, Command: parts[2]})
	}
	return out, nil
}

// listClients counts attached tmux clients for the session: those on it
// and those on a session grouped with it, which is where each attach puts
// its terminal (DECISIONS I-1067). It also returns the newest
// `client_activity` among them, which tmux moves on when a client sends
// input: when somebody last typed in this machine (DECISIONS I-1272).
// It is a time, never what was typed.
func (t tmuxClient) listClients(ctx context.Context, session string) (uint32, int64, bool, error) {
	res, err := t.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"tmux", "list-clients", "-F", "#{session_name}\t#{session_group}\t#{client_activity}"},
		User:      "dev",
		Env:       sysdep.TmuxEnv(t.paths, "dev"),
		MaxOutput: 8 << 10,
	})
	if err != nil {
		return 0, 0, false, sysdep.Errf(sysdep.CodeInternal, "list tmux clients: %w", err)
	}
	if res.ExitCode != 0 {
		reason := tmuxFailure(string(res.Stderr))
		if reason == "server_down" {
			return 0, 0, false, nil
		}
		if reason == "session_missing" {
			return 0, 0, true, nil
		}
		return 0, 0, true, sysdep.Errf(sysdep.CodeInternal,
			"list tmux clients: tmux exited %d (%s)", res.ExitCode, reason)
	}
	var n uint32
	var newest int64
	for _, line := range strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n") {
		name, rest, _ := strings.Cut(line, "\t")
		group, activity, _ := strings.Cut(rest, "\t")
		if name != session && group != session {
			continue
		}
		n++
		// A tmux too old for client_activity, or a client that has none,
		// leaves the count alone and the time to the others.
		if ts, err := strconv.ParseInt(strings.TrimSpace(activity), 10, 64); err == nil && ts > newest {
			newest = ts
		}
	}
	return n, newest, true, nil
}

// windowOfPane resolves a tmux pane id (the $TMUX_PANE of a hook's caller) to
// its window name.
func (t tmuxClient) windowOfPane(ctx context.Context, pane string) (string, error) {
	res, err := t.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"tmux", "display-message", "-p", "-t", pane, "#{window_name}"},
		User:      "dev",
		Env:       sysdep.TmuxEnv(t.paths, "dev"),
		MaxOutput: 4 << 10,
	})
	if err != nil {
		return "", sysdep.Errf(sysdep.CodeInternal, "resolve tmux pane: %w", err)
	}
	if res.ExitCode != 0 {
		return "", sysdep.NotFound("resolve tmux pane: tmux exited %d", res.ExitCode)
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

// StateOption is the tmux window option guestd keeps an agent window's
// state in (DECISIONS I-606, guest-conventions.md "tmux"): `repose ps`
// reads it as STATE, and the status line marks a window that waits for
// input. It is set when the announced state changes, so a guestd that
// restarts sets it again within StateDebounce.
const StateOption = "@repose-state"

// setWindowState sets StateOption on window of session; best effort. Uses
// windowID ("@N") when known so duplicate window names never fail (I-2089),
// else the exact session:window name.
func (t tmuxClient) setWindowState(ctx context.Context, session, window, windowID, state string) error {
	target := "=" + session + ":=" + window
	if windowID != "" {
		target = windowID
	}
	return t.windowOption(ctx, []string{"tmux", "set-option", "-w", "-t", target, StateOption, state})
}

// unsetWindowState removes StateOption from window of session: the
// window no longer runs an agent (I-631). Best effort.
func (t tmuxClient) unsetWindowState(ctx context.Context, session, window, windowID string) error {
	target := "=" + session + ":=" + window
	if windowID != "" {
		target = windowID
	}
	return t.windowOption(ctx, []string{"tmux", "set-option", "-wu", "-t", target, StateOption})
}

func (t tmuxClient) windowOption(ctx context.Context, argv []string) error {
	res, err := t.run.Run(ctx, sysdep.RunSpec{
		Argv:      argv,
		User:      "dev",
		Env:       sysdep.TmuxEnv(t.paths, "dev"),
		MaxOutput: 4 << 10,
	})
	if err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "set tmux window state: %w", err)
	}
	if res.ExitCode != 0 {
		return sysdep.Errf(sysdep.CodeInternal, "set tmux window state: tmux exited %d (%s)", res.ExitCode, tmuxFailure(string(res.Stderr)))
	}
	return nil
}
