package sample

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/guestd/warn"
	"github.com/heracraft/repose/internal/multiplexer"
)

// Agent states, the enum of docs/interfaces/grpc-hostd.md's AgentProc.state.
const (
	StateWorking    = "working"
	StateIdle       = "idle"
	StateNeedsInput = "needs_input"
	StateUnknown    = "unknown"
	// StateRunning is an agent with no turn hooks whose process is
	// alive: whether it works or waits is not known (DECISIONS I-694).
	StateRunning = "running"
)

// Agent event kinds, the enum of the AgentEvent notify.
const (
	KindCompleted  = "completed"
	KindNeedsInput = "needs_input"
	KindError      = "error"
	// KindPrompt is the prompt-submit hook (I-690): the agent works from
	// it until the turn ends. It is a hook kind only, never an event.
	KindPrompt = "prompt"
	// KindResume is a turn the agent starts by itself (Claude Code's turn
	// after a background task finished): working, like a prompt, but it
	// closes no question. A hook kind only, never an event.
	KindResume = "resume"
	// kindQuiet is what a working window's record becomes once its pane
	// has printed nothing for PromptQuietAfter: idle until the next hook.
	// The watcher writes it; no hook sends it.
	kindQuiet = "quiet"
	// KindAgentPrompted records that a `repose say` reached the agent's
	// terminal (DECISIONS I-1144). It notifies nobody and carries the
	// sender, never the message. The watcher writes it; no hook sends it.
	KindAgentPrompted = "agent_prompted"
	// KindAgentNotPrompted records that a `repose say` that waited for
	// the end of a turn was dropped without going in (DECISIONS I-1764):
	// a dialog was on the screen, the window closed, or tmux kept
	// refusing. Its summary is the sentence the sender reads, never the
	// message, and the api ends the waiting message with it.
	KindAgentNotPrompted = "agent_not_prompted"
)

// hooksFile is where the hook states are kept across a guestd restart,
// under the run directory (a tmpfs): a turn in progress stays working.
const hooksFile = "agent-hooks.json"

// Warning kinds this package produces. tmux_down and herdr_down are each
// sent only when project.json names that multiplexer (DECISIONS I-507).
const (
	WarnTmuxDown   = "tmux_down"
	WarnHerdrDown  = "herdr_down"
	WarnDockerDown = "docker_down"
)

// Timings of the agent-state machine (docs/workstreams/04-guestd.md §5).
const (
	// Interval is how often the watcher refreshes tmux and docker. Sample
	// serves these signals from the watcher's cache rather than forking tmux
	// itself, which is what keeps a sample under the 20 ms budget.
	Interval = 5 * time.Second
	// IdleAfter is how long without CPU makes an agent idle rather than
	// unknown.
	IdleAfter = 30 * time.Second
	// HeuristicIdleAfter is how long without pane output makes a hookless
	// agent's turn count as finished (features/agents.md).
	HeuristicIdleAfter = 90 * time.Second
	// PromptQuietAfter is how long a working hooked agent's pane may print
	// nothing before the agent counts as idle (DECISIONS I-694, Built). An
	// agent's spinner prints through a turn, tool calls included; a turn
	// interrupted with Esc sends no turn end, and a pause on a background
	// dev server lasts as long as the server.
	PromptQuietAfter = 2 * time.Minute
	// StateDebounce is how long a new state must hold before it is announced.
	StateDebounce = 5 * time.Second
	// CacheStale is how old the cache may be before Sample reports partial.
	CacheStale = 3 * Interval
	// DockerGrace is how long after guestd starts a Docker socket that does
	// not answer is still Docker starting rather than Docker down. guestd no
	// longer waits for docker.service at boot (DECISIONS I-161), and dockerd
	// takes 2 to 3 s to answer on a small guest.
	DockerGrace = 60 * time.Second
	// SessionGrace is how long after guestd starts tmux_down and
	// herdr_down wait for this boot's SetupProject, which is what starts
	// the session unit (DECISIONS I-562). A guestd restarted on a running
	// machine gets no SetupProject, so the wait ends here.
	SessionGrace = 60 * time.Second
	// WarnRepeat is the least time between two warnings of one kind
	// (vsock-guestd.md, Notify), the same as the warn package's.
	WarnRepeat = warn.Repeat
)

// Emitter receives the watcher's notifications. The server's notify queue
// implements it and must not block.
type Emitter interface {
	AgentState(agent, window, state string)
	AgentEvent(agent, window, kind, summary string)
	Warn(kind, detail string)
}

// SlugSource gives the watcher the current project slug, which is the tmux
// session name. It changes at SetupProject.
type SlugSource interface{ Slug() string }

// MultiplexerSource is a SlugSource that also says which multiplexer
// project.json names (internal/multiplexer values, normalized). A
// SlugSource without it means tmux.
type MultiplexerSource interface {
	SlugSource
	Multiplexer() string
}

// SetupSource is a SlugSource that says whether SetupProject has run since
// guestd started. A SlugSource without it counts as set up.
type SetupSource interface {
	SetupDone() bool
}

// MaxActiveSessions caps per-window and per-process tracked active session IDs
// (DECISIONS I-2584). Past the cap, the oldest non-root entry is evicted.
const MaxActiveSessions = 32

// WorkspaceSignal is one live Workspace thread's minimal state for guest
// samples (DECISIONS I-2584). Thread titles and names stay local to the guest
// and never enter GuestSignals.
type WorkspaceSignal struct {
	ThreadID string
	Agent    string
	State    string
}

type hookRecord struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	// Prompted is set once the window's agent sent a prompt hook: from
	// then on its state comes from hooks (I-694). An older extension, or
	// an agent that reports turn ends only, stays running.
	Prompted bool `json:"prompted,omitempty"`
	// Session is the agent's own conversation id from the window's
	// hooks, and SessionProc the agent process ("pid:starttime") that
	// sent it, so a window of the same name with another agent never
	// resumes it (ENG-259). The restart reopen reads them through
	// sessionsFile instead of tmux's pane option.
	Session     string `json:"session,omitempty"`
	SessionProc string `json:"session_proc,omitempty"`
	// ActiveSessions tracks concurrent active conversation or subagent IDs
	// in this window (bounded at MaxActiveSessions), and RootSession is the
	// root turn's session ID (DECISIONS I-2584).
	ActiveSessions map[string]time.Time `json:"active_sessions,omitempty"`
	RootSession    string               `json:"root_session,omitempty"`
}

type windowState struct {
	agent      string
	windowName string
	// source is the multiplexer that reported the pane.
	source string
	// cumulative CPU of the pane's process tree at the last refresh
	lastCPU uint64
	// when the tree last consumed CPU
	lastActive time.Time
	// last tmux-reported pane activity, unix seconds
	lastActivity int64
	// current computed state and when it was first computed
	state      string
	stateSince time.Time
	// the last state announced to hostd
	announced string
	// whether the heuristic completion for this quiet period has been sent
	heuristicSent bool
	// agentID is the agent's process in the pane as "pid:starttime"
	// (DECISIONS I-1676), "" for a herdr pane or before it is found.
	agentID string
	// born is set for a window this guestd saw open, after its first
	// read of tmux: its agent's hooks since it started all reached this
	// guestd, so a Claude Code with no hook record has not reached its
	// prompt yet (I-1764). A window there at the first read may predate
	// guestd, and its missing record says nothing.
	born bool
	// seenAt is when this guestd first saw the window.
	seenAt time.Time
	// paneID and windowID are tmux's immutable "%N" and "@N" targets (I-2089).
	// panePID is tmux's pane_pid for that pane.
	paneID   string
	windowID string
	panePID  int
	// inMode is true while the tmux pane is in copy-mode (I-2089).
	inMode bool
	// cwd is tmux's pane_current_path; local relay only, never logged or
	// sent off the guest (I-2090).
	cwd string
}

// Watcher keeps the guest's signals fresh in the background so that a Sample
// is a read of memory plus one /proc walk.
type Watcher struct {
	paths  sysdep.Paths
	tmux   *tmuxSource
	herdr  *herdrSource
	procs  *procReader
	docker sysdep.Docker
	slugs  SlugSource
	emit   Emitter
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	windows map[string]*windowState
	hooks   map[string]hookRecord
	// agents is the registry of agents with no terminal, keyed by
	// "pid:starttime" (registry.go, DECISIONS I-1676).
	agents map[string]*agentRecord
	// idKey is WireID's key (registry.go).
	idKey     []byte
	clients   uint32
	lastInput int64 // unix seconds; see the refresh, and Signals
	// appInput is the last Desktop prompt's time (I-1774), which stands
	// in for the last input when tmux cannot be read.
	appInput   int64
	containers uint32
	dockerUp   bool
	tmuxUp     bool
	refreshed  time.Time
	// started is when the watcher was built; docker_down waits DockerGrace
	// from it unless the socket has answered once already.
	started    time.Time
	dockerSeen bool
	// agentPanes is the agent windows' pane pids and their agents, for the
	// OOM priority (I-200).
	agentPanes map[int]string
	// paneWindows is each of those panes' window, by name, so a done
	// trigger run's agent is left out of the protection (I-1941).
	paneWindows map[int]string
	// doneWindows asks the trigger registry which windows hold a done
	// run it keeps (SetDoneWindows, DECISIONS I-1941). nil means none.
	doneWindows func() map[string]bool
	// herdrKeys is each herdr pane id's key at the last refresh, tmuxKeys
	// the tmux windows' keys, and paneKeys each tmux "%N" pane id's key for
	// unambiguous hook resolution (I-506, I-2089).
	herdrKeys map[string]string
	tmuxKeys  map[string]bool
	paneKeys  map[string]string
	// herdrDropped is the herdr pane ids the last refresh left out because
	// an earlier pane had their key: a hook from one changes no state.
	herdrDropped map[string]bool
	// warned remembers which one-shot warnings have been sent, so tmux_down
	// and docker_down are announced once rather than every five seconds,
	// and warnedAt when each kind was last sent, so a condition that
	// flaps sends at most one per WarnRepeat.
	warned   map[string]bool
	warnedAt map[string]time.Time
	// herdrDown counts refreshes in a row that could not read herdr,
	// from the point the session warnings may go out (I-562).
	herdrDown int
	// pruneLoaded is set while the hook records read at start have not
	// met a refresh: the first good one drops those whose window is gone.
	pruneLoaded bool
	// strays is the stray-browser pass (stray.go, DECISIONS I-1124).
	strays *strayWatcher
	// pending is the one `repose say` waiting per window (I-1144), and
	// saidAlready the last SayRemembered say ids with what became of
	// them, so a resent command is not typed twice.
	pending     map[string]*pendingSay
	saidAlready map[string]SayOutcome
	saidOrder   []string
	// delivering is the windows a message is being typed into right now,
	// so Say and the refresh never type one twice.
	delivering map[string]bool
	// runWindows asks the trigger registry which windows hold its own
	// runs (SetRunWindows, I-1356). nil means none, which is what a
	// guestd without a runner has.
	runWindows func() map[string]bool
	// headlessRuns asks the trigger registry which windows hold active
	// headless trigger runs, mapped to trigger name (SetHeadlessRuns).
	// nil means none.
	headlessRuns func() map[string]string
	// self is the guestd binary `claude-inbox` runs from (SetSelf).
	self string
	// sayObs hears each say's fate (SetSayObserver, I-1786).
	sayObs SayObserver
	// panesRead is set after the first good read of tmux (windowState.born).
	panesRead bool
	// refreshMu serialises Refresh; never taken under mu.
	refreshMu sync.Mutex
	// sessionsBody is what sessionsFile last got, so a refresh writes it
	// only when it changes; sessionsWritten is whether it was written.
	sessionsBody    string
	sessionsWritten bool
	// wsSource returns live Workspace thread signals and Workspace-owned PIDs
	// from the agent relay (SetWorkspaceSource, DECISIONS I-2584). Never called
	// under mu.
	wsSource func() (peers []WorkspaceSignal, ownedPIDs map[int]bool)
}

// NewWatcher builds a watcher. now may be nil for time.Now.
func NewWatcher(p sysdep.Paths, run sysdep.Runner, docker sysdep.Docker, slugs SlugSource, emit Emitter, log *slog.Logger, now func() time.Time) *Watcher {
	if now == nil {
		now = time.Now
	}
	uid, _ := sysdep.DevIdentity()
	w := &Watcher{
		paths:    p,
		tmux:     &tmuxSource{client: tmuxClient{paths: p, run: run}, slugs: slugs, uid: uid},
		herdr:    newHerdrSource(p, uid, log, now),
		procs:    newProcReader(p),
		docker:   docker,
		slugs:    slugs,
		emit:     emit,
		log:      log,
		now:      now,
		windows:  map[string]*windowState{},
		hooks:    map[string]hookRecord{},
		agents:   map[string]*agentRecord{},
		warned:   map[string]bool{},
		warnedAt: map[string]time.Time{},
		started:  now(),
	}
	w.loadHooks()
	w.loadAgentKey()
	w.loadAgents()
	w.loadSaid()
	return w
}

// loadHooks reads the hook states a previous guestd kept; a missing or
// damaged file is no records.
func (w *Watcher) loadHooks() {
	b, err := os.ReadFile(filepath.Join(w.paths.RunDir(), hooksFile))
	if err != nil {
		return
	}
	var recs map[string]hookRecord
	if json.Unmarshal(b, &recs) != nil {
		return
	}
	for k, r := range recs {
		trimActiveSessions(r.ActiveSessions, r.RootSession)
		w.hooks[k] = r
	}
	w.pruneLoaded = len(recs) > 0
}

// SetWorkspaceSource registers the Workspace peers snapshot provider
// (wired to relay.Relay.WorkspaceSignals in guestd, DECISIONS I-2584).
func (w *Watcher) SetWorkspaceSource(fn func() (peers []WorkspaceSignal, ownedPIDs map[int]bool)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wsSource = fn
}

// workspaceSignals reads the live Workspace peers snapshot outside w.mu so
// there is never a lock ordering dependency between Watcher and Relay.
func (w *Watcher) workspaceSignals() ([]WorkspaceSignal, map[int]bool) {
	w.mu.Lock()
	fn := w.wsSource
	w.mu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn()
}

// saveHooks keeps the hook states for the next guestd; called with mu
// held. Best effort: a failure costs a restart's memory of the states.
func (w *Watcher) saveHooks() {
	b, _ := json.Marshal(w.hooks) // plain map
	dir := w.paths.RunDir()
	tmp := filepath.Join(dir, hooksFile+".tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.log.Debug("could not keep the hook states", "event", "agent_state", "reason", "mkdir")
		return
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		w.log.Debug("could not keep the hook states", "event", "agent_state", "reason", "write")
		return
	}
	if err := os.Rename(tmp, filepath.Join(dir, hooksFile)); err != nil {
		w.log.Debug("could not keep the hook states", "event", "agent_state", "reason", "rename")
	}
}

// SetHerdrSocket points the herdr source at another socket path, and when
// uid is above 0 another peer uid (tests, where a temp root makes the
// conventional path too long for sun_path and the test user is not dev).
func (w *Watcher) SetHerdrSocket(path string, uid int) {
	w.herdr.mu.Lock()
	defer w.herdr.mu.Unlock()
	w.herdr.socket = path
	if uid > 0 {
		w.herdr.uid = uid
	}
}

// Run refreshes until ctx is done.
func (w *Watcher) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	w.Refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Refresh(ctx)
		}
	}
}

// Refresh does one pass. It is exported so tests drive it without a ticker.
func (w *Watcher) Refresh(ctx context.Context) {
	// One refresh at a time: Say reads the machine again for a window
	// opened since the last one (rv-guest pass 2 P3-6), beside Run's.
	w.refreshMu.Lock()
	defer w.refreshMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, Interval)
	defer cancel()

	w.refreshDocker(ctx)
	w.refreshPanes(ctx)
	w.refreshAgents()
	w.refreshProcs()
}

// refreshProcs re-applies the OOM priorities (I-200) every refresh, so a
// dev server an agent started is back to 0 within one interval. It runs
// whether or not the project's tmux session exists.
func (w *Watcher) refreshProcs() {
	// Read before the watcher's lock, as triggerRuns is: the runner holds
	// its own lock while it reads this watcher.
	done := w.triggerDone()
	w.mu.Lock()
	panes := w.agentPanes
	if len(done) > 0 {
		// A done trigger run's agent loses its protection, so the kernel
		// picks an idle trigger agent before the user's live session
		// (DECISIONS I-1941). Left out of the set, it is back at 0 within
		// this refresh like any other process of dev's, and stays there
		// while its run is done.
		kept := make(map[int]string, len(panes))
		for pid, agent := range panes {
			if !done[w.paneWindows[pid]] {
				kept[pid] = agent
			}
		}
		panes = kept
	}
	w.mu.Unlock()

	children, _ := w.procs.childIndex()
	devUID, _ := sysdep.DevIdentity()
	agents := w.procs.agentPIDs(children, panes)
	// herdr's server and the agents in its tree (I-505). The tree is
	// walked whatever project.json says: a server started by hand is
	// protected the same way.
	servers := w.procs.herdrServers(devUID)
	for pid := range w.procs.treeAgentPIDs(children, servers) {
		agents[pid] = true
	}
	// The Workspace daemon and its agents. The registry below leaves them
	// out, because Workspace reports its own threads (I-2584).
	for pid := range w.procs.workspacePIDs(devUID, children) {
		agents[pid] = true
	}
	// The agents with no terminal (DECISIONS I-1676): Claude Desktop's
	// process is not named claude, so only the registry knows it.
	for _, pid := range w.registryPIDs() {
		agents[pid] = true
	}
	if changes := w.procs.applyOOM(devUID, agents, servers); len(changes) > 0 {
		w.log.Debug("oom priority applied", "event", "oom_priority", "changed", len(changes))
	}
	if n := w.procs.applyNice(children, servers); n > 0 {
		w.log.Debug("herdr priority applied", "event", "oom_priority", "changed", n)
	}
	// The browser rules: the agent-working stamp the desktop's idle
	// check reads, and the stray-browser pass (stray.go, I-1122, I-1124).
	w.refreshBrowsers(devUID)
}

// sessionExpected is true once this guestd has run SetupProject, or
// SessionGrace after it started.
func (w *Watcher) sessionExpected() bool {
	if s, ok := w.slugs.(SetupSource); ok && !s.SetupDone() {
		return w.now().Sub(w.started) >= SessionGrace
	}
	return true
}

// multiplexer is what project.json names, tmux when the slug source cannot
// say.
func (w *Watcher) multiplexer() string {
	if m, ok := w.slugs.(MultiplexerSource); ok {
		return multiplexer.Normalize(m.Multiplexer())
	}
	return multiplexer.Tmux
}

func (w *Watcher) refreshDocker(ctx context.Context) {
	n, err := w.docker.RunningContainers(ctx)
	w.mu.Lock()
	if err != nil {
		w.dockerUp = false
		w.containers = 0
	} else {
		w.dockerUp = true
		w.dockerSeen = true
		w.containers = uint32(n)
	}
	up := w.dockerUp
	starting := !w.dockerSeen && w.now().Sub(w.started) < DockerGrace
	w.mu.Unlock()
	if !up && starting {
		return
	}
	w.oneShot(WarnDockerDown, !up, "the docker socket did not answer")
}

// refreshPanes takes the union of both sources' agent panes (DECISIONS
// I-504) and runs the agent-state machine over it.
func (w *Watcher) refreshPanes(ctx context.Context) {
	if w.slugs.Slug() == "" {
		w.mu.Lock()
		w.refreshed = w.now()
		w.mu.Unlock()
		return
	}
	mux := w.multiplexer()

	tmuxPanes, tmuxUp, tmuxErr := w.tmux.Panes(ctx)
	if tmuxErr != nil {
		// The reason is in the error's message, which carries no session name.
		w.log.Warn("could not list tmux windows",
			"event", "agent_state", "error_code", sysdep.CodeOf(tmuxErr), "reason", tmuxErr.Error())
	}
	clients := uint32(0)
	lastInput := int64(0)
	if tmuxUp && tmuxErr == nil {
		var err error
		if clients, lastInput, err = w.tmux.clients(ctx); err != nil {
			w.log.Warn("could not list tmux clients",
				"event", "agent_state", "error_code", sysdep.CodeOf(err), "reason", err.Error())
		}
	}
	var splitPanes []tmuxPane
	if tmuxUp && tmuxErr == nil {
		var err error
		if splitPanes, err = w.tmux.client.listPanes(ctx, w.slugs.Slug()); err != nil {
			w.log.Warn("could not list tmux panes",
				"event", "agent_state", "error_code", sysdep.CodeOf(err), "reason", err.Error())
		}
	}
	herdrPanes, herdrUp, _ := w.herdr.Panes(ctx)

	// Only SetupProject starts the session unit, so before it neither
	// server is expected (I-562).
	gate := w.sessionExpected()
	w.mu.Lock()
	switch {
	case herdrUp || !gate:
		w.herdrDown = 0
	default:
		w.herdrDown++
	}
	herdrDown := w.herdrDown
	w.mu.Unlock()
	if tmuxErr == nil {
		w.oneShot(WarnTmuxDown, gate && mux == multiplexer.Tmux && !tmuxUp, "no tmux server is running for dev")
	}
	w.oneShot(WarnHerdrDown, mux == multiplexer.Herdr && herdrDown >= HerdrDownAfter,
		"herdr's socket did not answer")

	// One child index per refresh, shared by every window's tree walk.
	children, _ := w.procs.childIndex()

	now := w.now()
	type emission struct {
		agent, window, windowID, state, kind, summary string
		// tmux: the window is a live tmux window, whose StateOption
		// follows the state.
		tmux bool
	}
	type unsetTarget struct {
		window, windowID string
	}
	var states []emission
	var events []emission
	var unset []unsetTarget // tmux windows whose StateOption goes

	w.mu.Lock()
	if tmuxErr == nil {
		// A tmux that could not be read leaves the cache to age, so a
		// Sample goes partial instead of reporting stale windows as fresh.
		w.tmuxUp = tmuxUp
		w.clients = clients
		// The last input time only ever moves forward (I-1272): tmux
		// forgets a client the moment it detaches, and "nobody is
		// attached now" is not "nobody typed five seconds ago". A
		// watcher that has seen no input at all reports when it started
		// watching, so the field is zero only where there is no answer
		// -- tmux down, or a guestd from before I-1272 -- which is what
		// the api reads to fall back to the session counts.
		if lastInput > w.lastInput {
			w.lastInput = lastInput
		}
		w.refreshed = now
	}

	live := map[string]bool{}
	panes := map[int]string{} // an agent window's pane pid -> its agent
	paneWin := map[int]string{}
	tmuxKeys := map[string]bool{}
	paneKeys := map[string]string{}
	var all []Pane
	for _, p := range tmuxPanes {
		if !w.procs.treeHasAnyComm(children, p.RootPID, binaries[p.Agent]) {
			// A window named after an agent whose process is not running is
			// not an agent window; the user renamed a shell.
			continue
		}
		tmuxKeys[p.Key] = true
		if p.PaneID != "" {
			paneKeys[p.PaneID] = p.Key
		}
		all = append(all, p)
	}
	// herdr keys step aside for tmux windows. When tmux could not be read
	// its windows stand, so the names they had at the last good read are
	// still taken.
	taken := tmuxKeys
	if tmuxErr != nil {
		taken = w.tmuxKeys
	}
	herdrKeys := map[string]string{}
	herdrDropped := map[string]bool{}
	for _, p := range herdrPanes {
		p.Key = disambiguate(p.Key, taken)
		if live[p.Key] {
			// Two herdr agents with one name: the first is reported.
			herdrDropped[p.Ref] = true
			continue
		}
		live[p.Key] = true
		herdrKeys[p.Ref] = p.Key
		all = append(all, p)
	}
	for k := range tmuxKeys {
		live[k] = true
	}
	hooksBefore := len(w.hooks)
	hooksMoved := false
	if w.pruneLoaded && tmuxErr == nil {
		w.pruneLoaded = false
		for k := range w.hooks {
			if !live[k] {
				delete(w.hooks, k)
			}
		}
	}

	for _, p := range all {
		source := multiplexer.Tmux
		if p.RootPID == 0 {
			source = multiplexer.Herdr
		}
		ws := w.windows[p.Key]
		if ws == nil || ws.source != source {
			if ws != nil {
				// The key passes from one multiplexer's agent to the
				// other's: the hook recorded on it was the old agent's.
				delete(w.hooks, p.Key)
			}
			ws = &windowState{agent: p.Agent, windowName: p.Key, source: source, lastActive: now, stateSince: now, born: w.panesRead, seenAt: now}
			w.windows[p.Key] = ws
		}
		if old := w.herdrKeys[p.Ref]; source == multiplexer.Herdr && old != "" && old != p.Key {
			// The herdr agent changed key (the tmux window that took
			// its name closed): its hook goes with it.
			if rec, ok := w.hooks[old]; ok {
				w.hooks[p.Key] = rec
				delete(w.hooks, old)
				hooksMoved = true
			}
		}
		busy := false
		if p.RootPID > 0 {
			ws.paneID = p.PaneID
			ws.windowID = p.WindowID
			ws.panePID = p.RootPID
			ws.inMode = p.InMode
			ws.cwd = p.CWD
			panes[p.RootPID] = p.Agent
			paneWin[p.RootPID] = p.Key
			if pid, start, ok := splitProcKey(ws.agentID); !ok || w.procStart(pid) != start {
				ws.agentID = w.agentIDIn(children, p.RootPID, p.Agent)
			}
			cpu, ok := w.procs.treeCPU(children, p.RootPID)
			busy = ok && cpu > ws.lastCPU
			if busy {
				ws.lastCPU = cpu
				ws.lastActive = now
			} else if ok {
				ws.lastCPU = cpu
			}
			if p.Activity > ws.lastActivity {
				ws.lastActivity = p.Activity
				ws.heuristicSent = false
			}
		}

		if w.quieten(ws, now) {
			hooksMoved = true
		}
		state := w.computeState(ws, busy, p.Reported, now)
		if state != ws.state {
			ws.state = state
			ws.stateSince = now
		}
		if ws.state != ws.announced && now.Sub(ws.stateSince) >= StateDebounce {
			ws.announced = ws.state
			states = append(states, emission{agent: p.Agent, window: p.Key, windowID: ws.windowID, state: ws.state, tmux: source == multiplexer.Tmux})
		}

		if p.RootPID > 0 {
			if ev, summary, ok := w.heuristicCompletion(ws, p, now); ok {
				events = append(events, emission{agent: p.Agent, window: p.Key, kind: ev, summary: summary})
			}
		} else if p.Done && !HookedAgents[p.Agent] {
			// herdr saw the turn end (completion_seq rose, I-561).
			// Hooked agents report it through their hook, so nothing
			// arrives twice.
			events = append(events, emission{agent: p.Agent, window: p.Key, kind: KindCompleted, summary: p.Agent + " went idle"})
		}
	}
	for name, ws := range w.windows {
		if live[name] {
			continue
		}
		if tmuxErr != nil && ws.source == multiplexer.Tmux {
			continue // tmux could not be read; its windows stand
		}
		// The window is gone. Say so once, then forget it.
		if ws.announced != StateUnknown {
			states = append(states, emission{agent: ws.agent, window: name, state: StateUnknown})
		}
		if ws.source == multiplexer.Tmux && ws.announced != "" && ws.announced != StateUnknown {
			// The agent exited and its shell may keep the window open:
			// the window's StateOption goes, so neither the status line
			// nor `repose ps` shows the agent's last state (I-631).
			unset = append(unset, unsetTarget{window: name, windowID: ws.windowID})
		}
		delete(w.windows, name)
		delete(w.hooks, name)
	}
	if hooksMoved || len(w.hooks) != hooksBefore {
		// A record that went with its window, or moved, or quietened,
		// is kept that way across a restart too.
		w.saveHooks()
	}
	if tmuxErr == nil {
		// The OOM priority covers every pane of the session, not only each
		// agent window's active one (DECISIONS I-200): an agent in a split
		// pane, or in an inactive pane of the shell window, is protected
		// too. The windows' own panes above stay in, so a failed
		// list-panes protects no less than before.
		for _, pane := range splitPanes {
			if _, ok := panes[pane.PID]; ok {
				continue
			}
			for _, agent := range []string{AgentOf(pane.Window), AgentByCommand(pane.Command)} {
				if agent != "" && w.procs.treeHasAnyComm(children, pane.PID, binaries[agent]) {
					panes[pane.PID] = agent
					paneWin[pane.PID] = pane.Window
					break
				}
			}
		}
		w.agentPanes = panes
		w.paneWindows = paneWin
		w.tmuxKeys = tmuxKeys
		w.paneKeys = paneKeys
		w.panesRead = true
	}
	w.herdrKeys = herdrKeys
	w.herdrDropped = herdrDropped
	w.keepSessionsLocked()
	w.mu.Unlock()

	slug := w.slugs.Slug()
	for _, e := range states {
		w.log.Info("agent state changed", "event", "agent_state", "agent", e.agent, "state", e.state)
		w.emit.AgentState(e.agent, e.window, e.state)
		if e.tmux {
			if err := w.tmux.client.setWindowState(ctx, slug, e.window, e.windowID, e.state); err != nil {
				w.log.Debug("could not mark the tmux window's state",
					"event", "agent_state", "error_code", sysdep.CodeOf(err))
			}
		}
	}
	for _, u := range unset {
		// A window that closed altogether has nothing to unset; tmux
		// says so, and that is not worth more than a debug line.
		if err := w.tmux.client.unsetWindowState(ctx, slug, u.window, u.windowID); err != nil {
			w.log.Debug("could not clear the tmux window's state",
				"event", "agent_state", "error_code", sysdep.CodeOf(err))
		}
	}
	for _, e := range events {
		w.log.Info("agent event", "event", "agent_event", "agent", e.agent, "kind", e.kind)
		w.emit.AgentEvent(e.agent, e.window, e.kind, e.summary)
	}
	// After the states, so a message waiting on a turn that ended in
	// this refresh goes in now and not five seconds later (I-1144).
	w.drainSays(ctx, slug)
}

// computeState is the state machine of docs/workstreams/04-guestd.md §5,
// as DECISIONS I-694 left it. A state the multiplexer reports (herdr) is
// taken as is; a needs_input hook still wins. An agent with prompt hooks
// (PromptHookedAgents, or any agent whose window sent a prompt hook) is
// what its last hook says: working from a prompt, needs_input at a
// permission prompt, idle after the turn or a quiet pane, and idle before
// any hook, at its prompt. CPU says nothing: a dev server the agent
// started burns it too. Any other agent is running.
func (w *Watcher) computeState(ws *windowState, _ bool, reported string, _ time.Time) string {
	rec, hooked := w.hooks[keyFor(ws)]
	if hooked && rec.Kind == KindNeedsInput {
		return StateNeedsInput
	}
	if reported != "" {
		return reported
	}
	if !rec.Prompted && !PromptHookedAgents[ws.agent] {
		return StateRunning
	}
	return hookState(rec.Kind)
}

// quieten turns a working window's record into kindQuiet once its pane has
// printed nothing for PromptQuietAfter since the hook (I-694, Built): a
// turn interrupted with Esc sends no turn end, and a pause on a
// background task that never ends (a dev server) would otherwise stay
// working. Only a tmux pane's output counts, and only to leave working;
// a pane whose activity tmux did not report keeps its state. It reports
// whether the record changed.
func (w *Watcher) quieten(ws *windowState, now time.Time) bool {
	rec, ok := w.hooks[keyFor(ws)]
	if !ok || hookState(rec.Kind) != StateWorking || ws.lastActivity == 0 {
		return false
	}
	last := rec.At
	if a := time.Unix(ws.lastActivity, 0); a.After(last) {
		last = a
	}
	if now.Sub(last) < PromptQuietAfter {
		return false
	}
	rec.Kind, rec.At = kindQuiet, now
	rec.ActiveSessions = nil
	rec.RootSession = ""
	w.hooks[keyFor(ws)] = rec
	return true
}

// hookState is the agent state a hook kind leaves; "" (no hook yet) is
// idle.
func hookState(kind string) string {
	switch kind {
	case KindPrompt, KindResume:
		return StateWorking
	case KindNeedsInput:
		return StateNeedsInput
	default:
		return StateIdle
	}
}

// keyFor is the hook map key: the window name the hook reported.
func keyFor(ws *windowState) string { return ws.windowName }

// heuristicCompletion implements features/agents.md for agents with no
// completion hook in a tmux window: a quiet pane whose foreground process is
// still the agent has finished its turn, and the notification says "went
// idle" rather than "finished" so the user knows which mechanism spoke.
func (w *Watcher) heuristicCompletion(ws *windowState, p Pane, now time.Time) (kind, summary string, ok bool) {
	if _, hooked := w.hooks[keyFor(ws)]; hooked || HookedAgents[ws.agent] || ws.heuristicSent {
		// A window whose agent has reported through a hook (gemini and
		// pi through the platform extensions, I-690) ends its turns
		// through the hook.
		return "", "", false
	}
	if p.Command != "" && !isAgentCommand(ws.agent, p.Command) {
		return "", "", false
	}
	quiet := now.Sub(ws.lastActive)
	if ws.lastActivity > 0 {
		quiet = now.Sub(time.Unix(ws.lastActivity, 0))
	}
	if quiet < HeuristicIdleAfter {
		return "", "", false
	}
	ws.heuristicSent = true
	return KindCompleted, ws.agent + " went idle", true
}

// ResolveHerdr maps a hook's herdr pane id to the key its agent is reported
// under (DECISIONS I-506): the last refresh's key, else a fresh read of
// herdr's agents. ok is false for a pane no agent is in, for a pane whose
// key another herdr pane holds, and for an id that is too long or holds a
// character outside [A-Za-z0-9:_-].
func (w *Watcher) ResolveHerdr(ctx context.Context, ref string) (string, bool) {
	if !ValidHerdrRef(ref) {
		return "", false
	}
	w.mu.Lock()
	key, ok := w.herdrKeys[ref]
	dropped := w.herdrDropped[ref]
	tmuxKeys := w.tmuxKeys
	w.mu.Unlock()
	if ok {
		return key, true
	}
	if dropped {
		return "", false
	}
	base, ok := w.herdr.Resolve(ctx, ref)
	if !ok {
		return "", false
	}
	key = disambiguate(base, tmuxKeys)
	w.mu.Lock()
	defer w.mu.Unlock()
	for other, k := range w.herdrKeys {
		if k == key && other != ref {
			// A new pane with the name of a reported one.
			return "", false
		}
	}
	return key, true
}

// WindowOfTmuxPane resolves a tmux pane id ($TMUX_PANE) to its watcher key.
// Checking paneKeys first resolves duplicate window names unambiguously
// without forking tmux (I-2089).
func (w *Watcher) WindowOfTmuxPane(ctx context.Context, pane string) (string, error) {
	if pane != "" {
		w.mu.Lock()
		k := w.paneKeys[pane]
		w.mu.Unlock()
		if k != "" {
			return k, nil
		}
	}
	return w.tmux.client.windowOfPane(ctx, pane)
}

// oneShot sends a warning the first time a condition becomes true and rearms
// when it clears. A kind sent less than WarnRepeat ago waits: the
// condition, if it holds then, sends once the time has passed (I-562).
func (w *Watcher) oneShot(kind string, bad bool, detail string) {
	now := w.now()
	w.mu.Lock()
	send := false
	switch {
	case !bad:
		w.warned[kind] = false
	case w.warned[kind]:
	default:
		last, ok := w.warnedAt[kind]
		if !ok || now.Sub(last) >= WarnRepeat {
			send = true
			w.warned[kind] = true
			w.warnedAt[kind] = now
		}
	}
	w.mu.Unlock()
	if send {
		w.log.Warn(detail, "event", "warning", "kind", kind)
		w.emit.Warn(kind, detail)
	}
}

// applySessionHook updates activeSessions and rootSession for an incoming hook
// and reports whether the record's Kind should transition to kind (DECISIONS
// I-2584). Non-terminal hooks or hooks without a valid session_id preserve
// legacy single-slot transitions. For prompt/resume with a valid session_id:
//   - *root is set iff activeSessions is empty, so a subagent prompt after a
//     parent resume can never hijack RootSession.
// For completed/error/session_end with a valid session_id:
//   - If session_id matches rootSession, all active sessions clear and the
//     record transitions to idle.
//   - Otherwise session_id is removed from activeSessions, and the record
//     transitions to idle only when activeSessions becomes empty.
// For session_start:
//   - Clears activeSessions and rootSession and transitions to idle so
//     switching sessions (/clear, /resume, restart after Esc) never pins a
//     dead RootSession.
func applySessionHook(active *map[string]time.Time, root *string, kind, sessionID string, at time.Time) bool {
	if !sessionShape.MatchString(sessionID) {
		sessionID = ""
	}
	switch kind {
	case KindPrompt, KindResume:
		if sessionID != "" {
			if *active == nil {
				*active = make(map[string]time.Time)
			}
			if len(*active) == 0 {
				*root = sessionID
			}
			addActiveSession(*active, *root, sessionID, at)
		}
		return true
	case KindCompleted, KindError, KindSessionEnd:
		if sessionID == "" {
			*active = nil
			*root = ""
			return true
		}
		if *root != "" && sessionID == *root {
			*active = nil
			*root = ""
			return true
		}
		delete(*active, sessionID)
		if len(*active) == 0 {
			*active = nil
			*root = ""
			return true
		}
		return false
	case KindSessionStart:
		*active = nil
		*root = ""
		return true
	default:
		return true
	}
}

func addActiveSession(m map[string]time.Time, root, sid string, at time.Time) {
	if _, exists := m[sid]; !exists {
		trimActiveSessionsTo(m, root, MaxActiveSessions-1)
	}
	m[sid] = at
}

func trimActiveSessions(m map[string]time.Time, root string) {
	trimActiveSessionsTo(m, root, MaxActiveSessions)
}

func trimActiveSessionsTo(m map[string]time.Time, root string, limit int) {
	for len(m) > limit {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, t := range m {
			if k == root {
				continue
			}
			if first || t.Before(oldestAt) || (t.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt, first = k, t, false
			}
		}
		if oldestKey == "" {
			// Only root remains (unreachable unless limit == 0).
			break
		}
		delete(m, oldestKey)
	}
}

// RecordHook folds an agent hook without a session id into the state machine:
// a prompt or a resume makes the window working, a needs_input hook
// needs_input, a completion or an error idle (I-694). A prompt or a completion
// changes the state at once rather than at the next refresh.
func (w *Watcher) RecordHook(window, kind string, at time.Time) {
	w.RecordHookSession(window, kind, "", at)
}

// RecordHookSession folds an agent hook with its optional session_id into the
// state machine (I-694, I-2584). It returns false when a non-root subagent
// completed while another session in the same window is still active.
func (w *Watcher) RecordHookSession(window, kind, sessionID string, at time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if window == "" {
		return false
	}
	old := w.hooks[window]
	active := old.ActiveSessions
	root := old.RootSession
	if !applySessionHook(&active, &root, kind, sessionID, at) {
		old.ActiveSessions = active
		old.RootSession = root
		if old.Kind == KindNeedsInput && (kind == KindCompleted || kind == KindError || kind == KindSessionEnd) {
			// A subagent that asked for input finished without firing a
			// resume hook; restore working while the remaining session runs.
			old.Kind, old.At = KindPrompt, at
			if ws, ok := w.windows[window]; ok && ws.state != StateWorking {
				ws.state = StateWorking
				ws.stateSince = at
			}
		}
		w.hooks[window] = old
		w.saveHooks()
		return false
	}
	prompted := old.Prompted || kind == KindPrompt || kind == KindResume
	w.hooks[window] = hookRecord{
		Kind:           kind,
		At:             at,
		Prompted:       prompted,
		Session:        old.Session,
		SessionProc:    old.SessionProc,
		ActiveSessions: active,
		RootSession:    root,
	}
	w.saveHooks()
	if ws, ok := w.windows[window]; ok && kind != KindNeedsInput {
		if st := hookState(kind); ws.state != st {
			ws.state = st
			ws.stateSince = at
		}
	}
	return true
}

// WindowAgent is the agent state in a window and whether an agent is
// there at all, which is what a trigger's supervisor reads to tell a
// turn that ended from a window whose agent went away (DECISIONS
// I-1256).
func (w *Watcher) WindowAgent(window string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ws, ok := w.windows[window]
	if !ok || ws.agent == "" {
		return "", false
	}
	return ws.state, true
}

// lastInputUnix is what GuestSignals.last_input_unix carries: when
// somebody last typed in the guest's tmux (DECISIONS I-1272), or, while
// nobody has yet, when this watcher started. Zero means there is no
// answer -- tmux has never been readable -- and the api reads that as
// "fall back to the session counts", so it must not be returned for a
// machine nobody has merely touched yet. Call it under w.mu.
func (w *Watcher) lastInputUnix() uint64 {
	if !w.tmuxUp {
		// No tmux to read (a herdr machine): a recent Desktop prompt is
		// still an answer; otherwise 0, and the api keeps the session
		// counts there (cr-presence F2, I-1774).
		if w.appInput > 0 && w.now().Unix()-w.appInput < int64(AppInputHold/time.Second) {
			return uint64(w.appInput)
		}
		return 0
	}
	if w.lastInput > 0 {
		return uint64(w.lastInput)
	}
	if w.started.IsZero() {
		return 0
	}
	return uint64(w.started.Unix())
}

func signalStatePriority(state string) int {
	switch state {
	case StateWorking:
		return 0
	case StateNeedsInput:
		return 1
	case StateRunning:
		return 2
	case StateIdle:
		return 3
	default:
		return 4
	}
}

// Signals returns the cached guest signals and whether the cache is fresh.
func (w *Watcher) Signals() (*hostdv1.GuestSignals, bool) {
	wsPeers, ownedPIDs := w.workspaceSignals()

	w.mu.Lock()
	defer w.mu.Unlock()
	sig := &hostdv1.GuestSignals{
		TmuxClients:      w.clients,
		DockerContainers: w.containers,
		GuestdOk:         true,
		LastInputUnix:    w.lastInputUnix(),
	}
	for name, ws := range w.windows {
		sig.Agents = append(sig.Agents, w.windowProc(name, ws))
	}
	sig.Agents = append(sig.Agents, w.registryProcs(ownedPIDs)...)
	if len(wsPeers) > 0 {
		seenWS := make(map[string]bool, len(wsPeers))
		for _, p := range wsPeers {
			if p.ThreadID == "" || seenWS[p.ThreadID] || !agentNames[p.Agent] {
				continue
			}
			seenWS[p.ThreadID] = true
			st := p.State
			switch st {
			case StateWorking, StateNeedsInput, StateIdle, StateRunning, StateUnknown:
			default:
				st = StateIdle
			}
			sig.Agents = append(sig.Agents, &hostdv1.AgentProc{
				Agent:   p.Agent,
				State:   st,
				AgentId: w.WireID("ws:" + p.ThreadID),
			})
		}
	}
	// Active entries (working, needs_input, running) sort ahead of idle so
	// hostd's 32-entry capAgentProcs truncation never drops active threads
	// behind idle ones (DECISIONS I-2584). Within a priority tier, windows sort
	// by name before terminal-less agents by id.
	sort.Slice(sig.Agents, func(i, j int) bool {
		a, b := sig.Agents[i], sig.Agents[j]
		if pa, pb := signalStatePriority(a.GetState()), signalStatePriority(b.GetState()); pa != pb {
			return pa < pb
		}
		if (a.GetTmuxWindow() == "") != (b.GetTmuxWindow() == "") {
			return a.GetTmuxWindow() != ""
		}
		if a.GetTmuxWindow() != b.GetTmuxWindow() {
			return a.GetTmuxWindow() < b.GetTmuxWindow()
		}
		return a.GetAgentId() < b.GetAgentId()
	})
	fresh := !w.refreshed.IsZero() && w.now().Sub(w.refreshed) <= CacheStale
	return sig, fresh
}
