package sample

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heracraft/repose/internal/multiplexer"
)

// What the agent relay (DECISIONS I-1786, internal/guestd/relay) reads
// from the watcher: every agent it could send to or hear from, and who
// a window's waiting message is from. The relay delivers through Say.

// Reach is how a message gets to an agent.
const (
	// ReachTyped: say's submit script types it into the agent's tmux
	// window.
	ReachTyped = "typed"
	// ReachInbox: say posts it to Claude Code's inbox socket (I-1766).
	ReachInbox = "inbox"
	// ReachWorkspace: delivered over the local Workspace bridge directly
	// into a repose-workspace thread (I-2340).
	ReachWorkspace = "workspace"
	// ReachNone: nothing reaches it (a herdr pane, an agent with no
	// terminal and no inbox).
	ReachNone = "none"
)

// RelayAgent is one agent as the relay sees it.
type RelayAgent struct {
	// Proc is the agent process as "pid:starttime", "" for a window
	// whose process the watcher has not found yet or a parked Workspace
	// thread with no live child process.
	Proc string
	// ID is the agent_id the agent is known by off the guest, the same
	// one `repose ps --json` prints, or the stable Workspace peer id.
	ID    string
	Agent string
	// Model is the active model ID for ReachWorkspace peers (I-2813).
	Model string
	// Name is an explicit readable peer slug (Workspace threads, I-2340);
	// empty for tmux/windowless peers, which use Window or Agent.
	Name string
	// Title is the human-readable Workspace thread title (local-only; never
	// logged or sent off the guest, I-2340).
	Title string
	// ThreadID is the Workspace thread id for ReachWorkspace peers (I-2340).
	ThreadID string
	// ParentThreadID, IsSubagent, and SubagentRole identify delegated child
	// subagents created via delegate_task (DECISIONS I-2645).
	ParentThreadID string
	IsSubagent     bool
	SubagentRole   string
	// PIDs are live subprocess PIDs currently owned by this Workspace thread
	// for deduplication and /proc sender attribution fallback (I-2340).
	PIDs []int
	// Window is the tmux window or herdr key, "" for an agent with no
	// terminal.
	Window string
	// WindowID is tmux's immutable window id ("@N", I-2089), "" for herdr
	// or an agent with no terminal. The relay keys session state and budgets
	// on it so `tmux rename-window` never resets them (ENG-319).
	WindowID string
	// PanePID is tmux's pane_pid for the window's pane, 0 for herdr or an
	// agent with no terminal. Used as a fallback caller-ownership anchor
	// before the watcher has resolved Proc (ENG-318).
	PanePID int
	// Terminal is "tmux", "herdr", "workspace" or "none".
	Terminal string
	State    string
	Reach    string
	// SessionID is the agent's own conversation id when its hooks gave
	// one.
	SessionID string
	// Trigger marks a window that holds a trigger's own run (I-1356).
	Trigger bool
	// Local-only context (I-2090, I-2632): returned on the local hook socket's
	// agents_list so peers tell sessions apart without guessing. Never
	// logged, persisted, or sent off the guest.
	Dir       string
	Branch    string
	Pane      string
	InMode    bool
	UpdatedAt string
	SpawnedBy string
}

// RelayAgents lists the guest's agents: windows by name, then the
// registry's records by id.
func (w *Watcher) RelayAgents() []RelayAgent {
	runs := w.triggerRuns() // before the lock, never under it
	w.mu.Lock()
	var out []RelayAgent
	var cwds []string
	names := make([]string, 0, len(w.windows))
	for name := range w.windows {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ws := w.windows[name]
		if ws.agent == "" {
			continue
		}
		p := w.windowProc(name, ws)
		a := RelayAgent{Proc: ws.agentID, ID: p.GetAgentId(), Agent: ws.agent, Window: name,
			WindowID: ws.windowID, PanePID: ws.panePID,
			Terminal: multiplexer.Tmux, State: ws.state, Reach: ReachTyped, Trigger: runs[name],
			SessionID: w.hooks[name].Session, Pane: ws.paneID, InMode: ws.inMode}
		if ws.source == multiplexer.Herdr {
			a.Terminal, a.Reach = multiplexer.Herdr, ReachNone
		}
		out = append(out, a)
		cwds = append(cwds, ws.cwd)
	}
	ids := make([]string, 0, len(w.agents))
	for id := range w.agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := w.agents[id]
		a := RelayAgent{Proc: id, ID: w.WireID(id), Agent: r.Agent, Terminal: "none", State: r.state,
			Reach: ReachNone, SessionID: r.SessionID}
		if r.Agent == "claude" && r.Inbox != "" {
			a.Reach = ReachInbox
		}
		out = append(out, a)
		cwds = append(cwds, "")
	}
	procRoot := w.paths.Proc()
	w.mu.Unlock()

	for i := range out {
		out[i].Dir, out[i].Branch = localAgentContext(cwds[i], procRoot, out[i].Proc)
	}
	return out
}

// localAgentContext derives the short directory label and git branch for
// one local agent from its tmux cwd (or /proc/<pid>/cwd when absent) and
// .git/HEAD (supporting linked worktrees). Pure filesystem reads, no git
// subprocess fork; never logged or sent off-guest (I-2090).
func localAgentContext(cwd, procRoot, proc string) (dir, branch string) {
	if cwd == "" && proc != "" && procRoot != "" {
		if pid, _, ok := strings.Cut(proc, ":"); ok && pid != "" {
			if target, err := os.Readlink(filepath.Join(procRoot, pid, "cwd")); err == nil {
				cwd = target
			}
		}
	}
	cwd = filepath.Clean(strings.TrimSpace(cwd))
	if cwd == "" || cwd == "." {
		return "", ""
	}
	dir = shortDir(cwd)
	branch = gitBranchAt(cwd)
	return dir, branch
}

func shortDir(cwd string) string {
	const devHome = "/home/dev"
	if cwd == devHome {
		return "."
	}
	if rel, ok := strings.CutPrefix(cwd, devHome+"/"); ok && rel != "" {
		return rel
	}
	return filepath.Base(cwd)
}

func gitBranchAt(cwd string) string {
	dir := cwd
	for range 8 {
		dotGit := filepath.Join(dir, ".git")
		fi, err := os.Stat(dotGit)
		if err == nil {
			gitDir := dotGit
			if !fi.IsDir() {
				b, err := os.ReadFile(dotGit)
				if err != nil {
					return ""
				}
				line := strings.TrimSpace(string(b))
				rest, ok := strings.CutPrefix(line, "gitdir:")
				if !ok {
					return ""
				}
				gitDir = strings.TrimSpace(rest)
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(dir, gitDir)
				}
			}
			headBytes, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
			if err != nil {
				return ""
			}
			head := strings.TrimSpace(string(headBytes))
			if ref, ok := strings.CutPrefix(head, "ref:"); ok {
				ref = strings.TrimSpace(ref)
				return strings.TrimPrefix(ref, "refs/heads/")
			}
			if len(head) >= 8 {
				return head[:8]
			}
			return head
		}
		parent := filepath.Dir(dir)
		if parent == dir || dir == "/home/dev" {
			break
		}
		dir = parent
	}
	return ""
}

// PendingSayFrom is the sender of the message waiting on a window, and
// whether one waits: the relay refuses to replace another sender's
// waiting message (I-1786).
func (w *Watcher) PendingSayFrom(window string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.pending[window]
	if p == nil {
		return "", false
	}
	return p.sender, true
}

// SayObserver hears what became of each say by its id (the agent relay,
// I-1786): Typed when the message went into the agent's terminal or
// inbox, at once or at a turn's end; Dropped, with the sentence a sender
// reads, when a waiting message never went in (a dialog, its window
// closed, tmux kept refusing, or a newer message took its place).
// Neither is called under the watcher's lock.
type SayObserver interface {
	// SayTyping is called just before the message is typed or posted:
	// the agent's prompt hook can fire before the typing returns.
	SayTyping(sayID string)
	SayTyped(sayID string)
	SayDropped(sayID, why string)
}

// SetSayObserver sets the observer; nil is none.
func (w *Watcher) SetSayObserver(o SayObserver) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sayObs = o
}

func (w *Watcher) observer() SayObserver {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sayObs
}

func (w *Watcher) sayTyping(id string) {
	if o := w.observer(); o != nil && id != "" {
		o.SayTyping(id)
	}
}

func (w *Watcher) sayTyped(id string) {
	if o := w.observer(); o != nil && id != "" {
		o.SayTyped(id)
	}
}

func (w *Watcher) sayDropped(id, why string) {
	if o := w.observer(); o != nil && id != "" {
		o.SayDropped(id, why)
	}
}
