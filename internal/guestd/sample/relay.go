package sample

import (
	"sort"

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
	// ReachNone: nothing reaches it (a herdr pane, an agent with no
	// terminal and no inbox).
	ReachNone = "none"
)

// RelayAgent is one agent as the relay sees it.
type RelayAgent struct {
	// Proc is the agent process as "pid:starttime", "" for a window
	// whose process the watcher has not found yet.
	Proc string
	// ID is the agent_id the agent is known by off the guest, the same
	// one `repose ps --json` prints.
	ID    string
	Agent string
	// Window is the tmux window or herdr key, "" for an agent with no
	// terminal.
	Window string
	// Terminal is "tmux", "herdr" or "none".
	Terminal string
	State    string
	Reach    string
	// SessionID is the agent's own conversation id when its hooks gave
	// one.
	SessionID string
	// Trigger marks a window that holds a trigger's own run (I-1356).
	Trigger bool
}

// RelayAgents lists the guest's agents: windows by name, then the
// registry's records by id.
func (w *Watcher) RelayAgents() []RelayAgent {
	runs := w.triggerRuns() // before the lock, never under it
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []RelayAgent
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
			Terminal: multiplexer.Tmux, State: ws.state, Reach: ReachTyped, Trigger: runs[name],
			SessionID: w.hooks[name].Session}
		if ws.source == multiplexer.Herdr {
			a.Terminal, a.Reach = multiplexer.Herdr, ReachNone
		}
		out = append(out, a)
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
	}
	return out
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
