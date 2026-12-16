package sample

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/multiplexer"
)

// The agent registry (DECISIONS I-1676): the agents that run with no
// terminal repose can see, Claude Desktop's "Open in Claude" first among
// them (ENG-255). A record is one agent process, keyed "pid:starttime",
// made by the agent's own hooks and removed by its SessionEnd hook or
// when its process is gone. tmux windows and herdr panes stay the
// watcher's windows; a record whose process turns out to sit in an agent
// window is dropped, since the window already lists it.

// Hook kinds that only the registry reads. They never leave the guest.
const (
	// KindSessionStart is Claude Code's SessionStart: the agent is up
	// and waits at its prompt.
	KindSessionStart = "session_start"
	// KindSessionEnd is Claude Code's SessionEnd: the agent is gone.
	KindSessionEnd = "session_end"
)

// agentsFile keeps the registry across a guestd restart, beside
// hooksFile in the run directory (a tmpfs).
const agentsFile = "agents.json"

// agentKeyFile holds the key WireID hashes a process key with, beside
// agentsFile, so an agent keeps its id across a guestd restart.
const agentKeyFile = "agent-id.key"

// MaxAgentRecords caps the registry. A guest that reports more agents
// than this is reporting noise; the oldest records stay.
const MaxAgentRecords = 32

// WindowlessQuietAfter is how long a working agent with no terminal may
// go without a hook and without its process tree using CPU before it
// counts as idle. A window's agent has its pane's output for this
// (PromptQuietAfter); a windowless one has only its CPU, which a turn
// waiting on the model barely moves, so the wait is longer.
const WindowlessQuietAfter = 10 * time.Minute

// procKeyShape is "pid:starttime" as the hook socket makes it.
var procKeyShape = regexp.MustCompile(`^[1-9][0-9]{0,9}:[0-9]{1,20}$`)

// sessionShape is an agent's own conversation id (a UUID, Codex's thread
// id), the shape repose-hook already accepts (I-636).
var sessionShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// AgentHook is one hook from an agent the hook socket found no terminal
// for: its process key, its agent, the hook kind, and what the hook's
// payload said about the session. Never the prompt, never the summary.
type AgentHook struct {
	Agent string
	Kind  string
	// Proc is the agent's process as "pid:starttime".
	Proc string
	// SessionID is the agent's own conversation id, or "".
	SessionID string
	// Inbox is Claude Code's per-session socket path from its hook
	// environment (CLAUDE_CODE_MESSAGING_SOCKET), or "". Kept for `say`
	// (proposal item 7); never sent off the guest.
	Inbox string
	// InWindow is the hook socket's: a claude under a window's own
	// claude, a Remote Control session (DECISIONS I-1772). Its record is
	// kept although its process sits in the window's pane.
	// AppCLI is the hook socket's (hooks.AgentHook): a prompt counts as
	// having typed (I-1272) only from an app's own CLI (DECISIONS I-1774).
	AppCLI   bool
	InWindow bool
}

type agentRecord struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	SessionID string    `json:"session_id,omitempty"`
	Inbox     string    `json:"inbox,omitempty"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
	// InWindow: a session under a window's own agent (I-1772).
	InWindow bool `json:"in_window,omitempty"`
	// ActiveSessions tracks concurrent active conversation or subagent IDs
	// on this standalone agent process (bounded at MaxActiveSessions), and
	// RootSession is the root turn's session ID (DECISIONS I-2584).
	ActiveSessions map[string]time.Time `json:"active_sessions,omitempty"`
	RootSession    string               `json:"root_session,omitempty"`

	pid        int
	start      string
	state      string
	stateSince time.Time
	announced  string
	lastCPU    uint64
	lastActive time.Time
	// Said is how many inbox deliveries (I-1766) have not yet been
	// matched to a prompt hook, SaidAt when the last one was armed. Kept
	// in agents.json, so a guestd restart between a delivery and its
	// prompt keeps the mark (cr-presence F3).
	Said   int       `json:"said,omitempty"`
	SaidAt time.Time `json:"said_at,omitempty"`
}

// AgentIDEmitter is an Emitter that also carries an agent's id with its
// state (DECISIONS I-1676). guestd's server is one; an Emitter without
// it gets the windowless agent's state with an empty window.
type AgentIDEmitter interface {
	AgentStateOf(agent, window, agentID, state string)
}

func splitProcKey(id string) (int, string, bool) {
	if !procKeyShape.MatchString(id) {
		return 0, "", false
	}
	pidS, start, _ := strings.Cut(id, ":")
	pid, err := strconv.Atoi(pidS)
	if err != nil {
		return 0, "", false
	}
	return pid, start, true
}

// loadAgentKey reads the id key a previous guestd made, or makes one.
// A run directory that cannot be written costs only the ids' stability
// across a restart.
func (w *Watcher) loadAgentKey() {
	path := filepath.Join(w.paths.RunDir(), agentKeyFile)
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		w.idKey = b
		return
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	w.idKey = key
	if os.MkdirAll(w.paths.RunDir(), 0o755) == nil {
		_ = os.WriteFile(path, key, 0o600)
	}
}

// WireID is the id an agent process is known by off the guest
// (DECISIONS I-1676, as amended): a keyed hash of its "pid:starttime",
// "a" and 16 hex digits, so no process number leaves the machine and the
// privacy policy's metering paragraph stays as it is. The key lives in
// the run directory and never leaves the guest.
func (w *Watcher) WireID(proc string) string {
	if proc == "" {
		return ""
	}
	mac := hmac.New(sha256.New, w.idKey)
	mac.Write([]byte(proc))
	return "a" + hex.EncodeToString(mac.Sum(nil))[:16]
}

// loadAgents reads the registry a previous guestd kept. Each record is
// checked against /proc at the next refresh, so a process that ended
// while guestd was down is dropped there.
func (w *Watcher) loadAgents() {
	b, err := os.ReadFile(filepath.Join(w.paths.RunDir(), agentsFile))
	if err != nil {
		return
	}
	var recs []*agentRecord
	if json.Unmarshal(b, &recs) != nil {
		return
	}
	now := w.now()
	for _, r := range recs {
		if r == nil || len(w.agents) >= MaxAgentRecords {
			continue
		}
		pid, start, ok := splitProcKey(r.ID)
		if !ok || !agentNames[r.Agent] {
			continue
		}
		r.pid, r.start = pid, start
		trimActiveSessions(r.ActiveSessions, r.RootSession)
		r.state, r.stateSince, r.lastActive = recordState(r.Kind), now, now
		w.agents[r.ID] = r
	}
}

// saveAgents keeps the registry for the next guestd; called with mu held.
func (w *Watcher) saveAgents() {
	recs := make([]*agentRecord, 0, len(w.agents))
	for _, r := range w.agents {
		recs = append(recs, r)
	}
	b, _ := json.Marshal(recs)
	dir := w.paths.RunDir()
	tmp := filepath.Join(dir, agentsFile+".tmp")
	if os.MkdirAll(dir, 0o755) != nil || os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, filepath.Join(dir, agentsFile)) != nil {
		w.log.Debug("could not keep the agent registry", "event", "agent_state", "reason", "write")
	}
}

// agentNames are the six agents a hook may name (the hook socket checks
// it first; this is the registry's own guard for the file it reads).
var agentNames = map[string]bool{"claude": true, "opencode": true, "codex": true, "gemini": true, "agy": true, "pi": true}

// recordState is the state a registry record's last hook leaves.
func recordState(kind string) string {
	if kind == KindNeedsInput {
		return StateNeedsInput
	}
	return hookState(kind)
}

// RecordAgentHook folds a hook from an agent with no terminal into the
// registry: SessionStart, or the first hook of any kind from a machine
// whose settings have no SessionStart, makes the record; every hook
// moves its state as a window's hook does; SessionEnd removes it.
// Returns false when a non-root subagent completed while another session on
// the same process is still active (DECISIONS I-2584).
func (w *Watcher) RecordAgentHook(h AgentHook, at time.Time) bool {
	pid, start, ok := splitProcKey(h.Proc)
	if !ok || !agentNames[h.Agent] {
		return false
	}
	// A prompt typed in Claude Desktop is the owner at the machine, as
	// typing in tmux is (DECISIONS I-1774), unless repose delivered it:
	// one call, so every delivery path (say, the relay) feeds the same
	// mark. It takes the lock itself, so it runs before it is held here.
	typed := h.Kind == KindPrompt && h.AppCLI && !w.TakeDelivered(h.Proc, at)
	var gone *agentRecord
	w.mu.Lock()
	if typed && at.Unix() > w.lastInput {
		w.lastInput = at.Unix()
	}
	if typed && at.Unix() > w.appInput {
		w.appInput = at.Unix()
	}
	r := w.agents[h.Proc]
	switch {
	case h.Kind == KindSessionEnd:
		if r != nil {
			delete(w.agents, h.Proc)
			gone = r
			w.saveAgents()
		}
		w.mu.Unlock()
		if gone != nil && gone.announced != "" && gone.announced != StateUnknown {
			w.announce(gone.Agent, gone.ID, StateUnknown)
		}
		return true
	case r == nil:
		if len(w.agents) >= MaxAgentRecords {
			w.mu.Unlock()
			w.log.Warn("too many agents with no terminal; this one is not listed", "event", "agent_state", "agent", h.Agent)
			return true
		}
		r = &agentRecord{ID: h.Proc, Agent: h.Agent, InWindow: h.InWindow, pid: pid, start: start, stateSince: at, lastActive: at}
		w.agents[h.Proc] = r
	}
	if validInbox(h.Inbox) {
		r.Inbox = h.Inbox
	}
	transition := applySessionHook(&r.ActiveSessions, &r.RootSession, h.Kind, h.SessionID, at)
	if sessionShape.MatchString(h.SessionID) && (r.RootSession == "" || h.SessionID == r.RootSession) {
		r.SessionID = h.SessionID
	}
	if !transition {
		if r.Kind == KindNeedsInput && (h.Kind == KindCompleted || h.Kind == KindError) {
			// A subagent that asked for input finished without firing a
			// resume hook; restore working while the remaining session runs.
			r.Kind, r.At = KindPrompt, at
			if r.state != StateWorking {
				r.state, r.stateSince = StateWorking, at
			}
		}
		w.saveAgents()
		w.mu.Unlock()
		return false
	}
	if h.Kind == KindCompleted && r.Said > 0 && at.Sub(r.SaidAt) > DeliveredSettle {
		// A turn ended and the delivery's own prompt never came (a
		// message the user's crossSessionInbound held or refused): the
		// mark must not eat their next real prompt (cr-relay P3-9).
		r.Said = 0
	}
	r.Kind, r.At = h.Kind, at
	if st := recordState(h.Kind); st != r.state {
		r.state, r.stateSince = st, at
	}
	w.saveAgents()
	w.mu.Unlock()
	return true
}

// validInbox accepts an absolute socket path of a sane length with no
// control bytes. It is the agent's own environment, so it is checked
// before guestd keeps it.
func validInbox(p string) bool {
	if p == "" || len(p) > 255 || !filepath.IsAbs(p) {
		return false
	}
	return !strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func (w *Watcher) announce(agent, id, state string) {
	w.log.Info("agent state changed", "event", "agent_state", "agent", agent, "state", state)
	if e, ok := w.emit.(AgentIDEmitter); ok {
		e.AgentStateOf(agent, "", w.WireID(id), state)
		return
	}
	w.emit.AgentState(agent, "", state)
}

// refreshAgents is the registry's part of a refresh: a record whose
// process is gone, or whose pid now runs another process, is removed; a
// record whose process sits in an agent window's pane is dropped, since
// the window lists it, unless it is a session under the window's agent
// (I-1772); a working record whose process tree has been
// still for WindowlessQuietAfter goes idle. It reads stat files only.
func (w *Watcher) refreshAgents() {
	_, ownedPIDs := w.workspaceSignals()

	w.mu.Lock()
	if len(w.agents) == 0 {
		w.mu.Unlock()
		return
	}
	panes := w.agentPanes
	// The windows' own agent processes: a record that is one of them is
	// listed by its window. A record whose process only sits under one
	// is too (a hook whose pane lookup failed), except a session Remote
	// Control's server spawned, which is its own (ENG-259).
	windowAgents := map[string]bool{}
	for _, ws := range w.windows {
		if ws.agentID != "" {
			windowAgents[ws.agentID] = true
		}
	}
	w.mu.Unlock()

	children, _ := w.procs.childIndex()
	now := w.now()
	type emission struct{ agent, id, state string }
	var out []emission

	w.mu.Lock()
	changed := false
	for id, r := range w.agents {
		if w.procStart(r.pid) != r.start {
			delete(w.agents, id)
			changed = true
			if r.announced != "" && r.announced != StateUnknown {
				out = append(out, emission{r.Agent, id, StateUnknown})
			}
			continue
		}
		if windowAgents[id] || (!r.InWindow && w.inAgentPane(r.pid, panes)) || (len(ownedPIDs) > 0 && w.inOwnedPIDs(r.pid, ownedPIDs)) {
			// The window or Workspace lists it authoritatively.
			delete(w.agents, id)
			changed = true
			continue
		}
		if cpu, ok := w.procs.treeCPU(children, r.pid); ok {
			if cpu > r.lastCPU {
				r.lastActive = now
			}
			r.lastCPU = cpu
		}
		if recordState(r.Kind) == StateWorking {
			last := r.At
			if r.lastActive.After(last) {
				last = r.lastActive
			}
			if now.Sub(last) >= WindowlessQuietAfter {
				r.Kind, r.At = kindQuiet, now
				r.ActiveSessions = nil
				r.RootSession = ""
				changed = true
			}
		}
		if st := recordState(r.Kind); st != r.state {
			r.state, r.stateSince = st, now
		}
		if r.state != r.announced && now.Sub(r.stateSince) >= StateDebounce {
			r.announced = r.state
			out = append(out, emission{r.Agent, id, r.state})
		}
	}
	if changed {
		w.saveAgents()
	}
	w.mu.Unlock()
	for _, e := range out {
		w.announce(e.agent, e.id, e.state)
	}
}

// procStart is field 22 of /proc/<pid>/stat, the process's start time in
// clock ticks since boot, or "" when there is no such process.
func (w *Watcher) procStart(pid int) string {
	_, start, ok := w.statParentStart(pid)
	if !ok {
		return ""
	}
	return start
}

// statParentStart reads a process's parent and start time from its stat
// file, and nothing else.
func (w *Watcher) statParentStart(pid int) (int, string, bool) {
	b, err := os.ReadFile(filepath.Join(w.paths.ProcPID(strconv.Itoa(pid)), "stat"))
	if err != nil {
		return 0, "", false
	}
	end := bytes.LastIndexByte(b, ')')
	if end < 0 {
		return 0, "", false
	}
	f := bytes.Fields(b[end+1:])
	if len(f) < 20 {
		return 0, "", false
	}
	ppid, err := strconv.Atoi(string(f[1]))
	if err != nil {
		return 0, "", false
	}
	return ppid, string(f[19]), true
}

// inAgentPane reports whether pid is an agent window's pane process or
// one of its descendants, walking up at most 32 parents.
func (w *Watcher) inAgentPane(pid int, panes map[int]string) bool {
	if len(panes) == 0 {
		return false
	}
	for i := 0; i < 32 && pid > 1; i++ {
		if _, ok := panes[pid]; ok {
			return true
		}
		ppid, _, ok := w.statParentStart(pid)
		if !ok {
			return false
		}
		pid = ppid
	}
	return false
}

// agentIDIn is the "pid:starttime" of the agent's own process in a pane's
// tree, the shallowest one whose name is one of the agent's binaries, or
// "" when none is found.
func (w *Watcher) agentIDIn(children map[int][]int, root int, agent string) string {
	for pid := range w.procs.agentPIDs(children, map[int]string{root: agent}) {
		if start := w.procStart(pid); start != "" {
			return strconv.Itoa(pid) + ":" + start
		}
	}
	return ""
}

// windowProc is what Signals reports for a window's agent; called with
// mu held.
func (w *Watcher) windowProc(name string, ws *windowState) *hostdv1.AgentProc {
	terminal := multiplexer.Tmux + ":" + name
	if ws.source == multiplexer.Herdr {
		terminal = multiplexer.Herdr + ":" + name
	}
	id := w.WireID(ws.agentID)
	if id == "" {
		id = terminal
	}
	return &hostdv1.AgentProc{Agent: ws.agent, TmuxWindow: name, State: ws.state, AgentId: id, Terminal: terminal}
}

// inOwnedPIDs reports whether pid or any of its /proc ancestors (reading only
// /proc/<pid>/stat, never cmdline or environ) is in owned (DECISIONS I-2584).
func (w *Watcher) inOwnedPIDs(pid int, owned map[int]bool) bool {
	if len(owned) == 0 || pid <= 1 {
		return false
	}
	for i := 0; i < 40 && pid > 1; i++ {
		if owned[pid] {
			return true
		}
		ppid, _, ok := w.statParentStart(pid)
		if !ok || ppid == pid {
			return false
		}
		pid = ppid
	}
	return false
}

// registryProcs is the registry's part of Signals; called with mu held.
// Each record carries when its process started and whether guestd holds
// its inbox socket (DECISIONS I-1784): two Claude Desktop sessions are
// otherwise the same "claude" to the person picking one. Records owned by
// repose-workspace are skipped because live Workspace peers are authoritative
// (DECISIONS I-2584).
func (w *Watcher) registryProcs(ownedPIDs map[int]bool) []*hostdv1.AgentProc {
	out := make([]*hostdv1.AgentProc, 0, len(w.agents))
	boot := w.bootTime()
	for id, r := range w.agents {
		if len(ownedPIDs) > 0 && w.inOwnedPIDs(r.pid, ownedPIDs) {
			continue
		}
		out = append(out, &hostdv1.AgentProc{Agent: r.Agent, State: r.state, AgentId: w.WireID(id),
			StartedUnix: startedUnix(boot, r.start), Inbox: r.Inbox != ""})
	}
	return out
}

// bootTime is the guest's boot time in Unix seconds, the btime line of
// /proc/stat, or 0 when it cannot be read. Read each time, not kept: the
// kernel adjusts it when the clock is set, as it is after a restore.
func (w *Watcher) bootTime() uint64 {
	b, err := os.ReadFile(filepath.Join(w.paths.Proc(), "stat"))
	if err != nil {
		return 0
	}
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		if v, ok := bytes.CutPrefix(line, []byte("btime ")); ok {
			n, err := strconv.ParseUint(string(bytes.TrimSpace(v)), 10, 64)
			if err == nil {
				return n
			}
		}
	}
	return 0
}

// startedUnix is when a process started, from the boot time and its
// start time in clock ticks since boot; 0 when either is unknown.
func startedUnix(boot uint64, start string) uint64 {
	ticks, err := strconv.ParseUint(start, 10, 64)
	if boot == 0 || err != nil {
		return 0
	}
	return boot + ticks/clockTicks
}

// AgentSession is the conversation id the registry holds for an agent
// process, or "" (tests, and the restart reopen of proposal item 8).
func (w *Watcher) AgentSession(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.agents[id]; r != nil {
		return r.SessionID
	}
	return ""
}

// RegistryAgent is the agent of the registry record for a process
// ("pid:starttime"), or "": how a repose-ask from Desktop's shell finds
// the agent it runs under (ENG-258).
func (w *Watcher) RegistryAgent(proc string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.agents[proc]; r != nil {
		return r.Agent
	}
	return ""
}

// registryPIDs is every registry record's pid, for the OOM priority
// (I-200): an agent with no terminal is protected as a pane's is.
func (w *Watcher) registryPIDs() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]int, 0, len(w.agents))
	for _, r := range w.agents {
		out = append(out, r.pid)
	}
	return out
}
