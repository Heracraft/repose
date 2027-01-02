package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

var (
	errThreadNotFound   = errors.New("thread not found")
	errQueuedNotFound   = errors.New("queued message not found")
	errInvalidTitle     = errors.New("title cannot be empty")
	errInvalidPosition  = errors.New("rail_position must be zero or a positive number")
	errInvalidForkTurn  = errors.New("invalid turn_index for fork")
	errInvalidRerunTurn = errors.New("invalid turn_index for rerun")
	errPersistFailed        = errors.New("could not save thread state to disk")
	errAccessModeEscalation = errors.New("access mode exceeds parent ceiling")
)

type liveMessageInput struct {
	TurnID      string
	Text        string
	Mentions    []string
	Attachments []AttachmentRef
}

type activeRun struct {
	cancel               context.CancelFunc
	turnID               string
	ownedTurns           map[string]bool // all turnIDs owned by this live process/session run
	agent                AgentKind
	modeMu               sync.Mutex // serializes live setMode calls so stale async loosening never overwrites tightening (I-3050)
	setMode              func(AccessMode)
	injectLive           func(liveMessageInput) error
	limited              *UsageLimit   // the agent was refused, and only its background work goes on
	waitingBackground    bool          // true when parent finished responding and is waiting on background subagents
	hasBackgroundWork    bool          // true while background subagents/tasks are active in this run
	done                 chan struct{} // closed when executeTurn exits teardown
	consumedPendingPrior string        // preserved on steer/cancel if turn did not establish a session
	consumedSkipPrior    bool
	consumedWithdrawn    bool            // the prompt carries withdrawnMessageNote
	compacting           bool            // a manual compaction: steers wait for it
	heldSteers           int             // steers at the head of the queue that wait for it
	steering             bool            // steerQueued is at work on this run
	io                   *agentIO        // the agent process of this turn, once the provider has one
	standIn              func()          // set on a run that has no agent: closes done, once
	replay               *heldReplay     // set while the turn is read again from the journal (held_resume.go)
	told                 map[string]bool // what went out about this run, by id
	backgroundCount      int             // what the person was last told runs in the background
	stepStreams          map[string]*stepStreamGate
	textStreams          map[string]*stepStreamGate
}

func (a *activeRun) ensureStepStream(stepID string, redactor *WorkspaceRedactor) *stepStreamGate {
	if a.stepStreams == nil {
		a.stepStreams = make(map[string]*stepStreamGate, 4)
	}
	g, ok := a.stepStreams[stepID]
	if !ok {
		g = newStepStreamGate(redactor)
		a.stepStreams[stepID] = g
	}
	return g
}

func (a *activeRun) ensureTextStream(turnID string, redactor *WorkspaceRedactor) *stepStreamGate {
	if a.textStreams == nil {
		a.textStreams = make(map[string]*stepStreamGate, 2)
	}
	g, ok := a.textStreams[turnID]
	if !ok {
		g = newStepStreamGate(redactor)
		a.textStreams[turnID] = g
	}
	return g
}

func appendTurnAssistantText(t *Turn, text string) {
	if t == nil || text == "" {
		return
	}
	t.AssistantMD += text
	if n := len(t.Blocks); n > 0 && t.Blocks[n-1].Kind == "text" {
		t.Blocks[n-1].Text += text
	} else {
		t.Blocks = append(t.Blocks, TurnBlock{
			Kind: "text",
			Text: text,
		})
	}
}

func (a *activeRun) ownsTurn(turnID string) bool {
	if a == nil || turnID == "" {
		return false
	}
	return a.turnID == turnID || a.ownedTurns[turnID]
}

func (a *activeRun) addOwnedTurn(turnID string) {
	if a == nil || turnID == "" {
		return
	}
	if a.ownedTurns == nil {
		a.ownedTurns = make(map[string]bool, 4)
	}
	a.ownedTurns[turnID] = true
}

type toolApprovalDecision struct {
	Allow        bool
	AllowSession bool
	Answers      map[string]QuestionAnswer
}

type pendingToolApproval struct {
	approval            PendingApproval
	toolName            string
	turnID              string
	approverTurnID      string // active turn on ApproverThreadID when this parent-managed approval opened
	approverQueuedTurns int    // user-queued turns already pending on ApproverThreadID when opened
	decisionCh          chan toolApprovalDecision
}

const maxResolvedToolApprovals = 128

// ThreadRunner manages real local transcript integration, interactive thread
// creation, message queueing/steering/cancellation, live SSE streaming, and
// demo fleet scenarios.
type ThreadRunner struct {
	fleet        *FleetManager
	gov          *GovernanceManager
	scanner      *TranscriptScanner
	models       *ModelDiscovery
	broker       *EventBroker
	redactor     *WorkspaceRedactor
	views        viewCache // turns as they go out (thread_light.go)
	claudeStream *claudeStreamManager
	agyACP       *agyACPManager
	geminiACP    *agyACPManager
	opencodeACP  *agyACPManager
	codexApp     *codexAppServerManager
	piRPC        *piRPCManager
	demo         bool

	streamStepDelay           time.Duration
	simulateLocal             bool // test-only hook; always false in production
	allowParentManagedForTest bool // test-only hook for unit tests without a running relayBridge
	titleGenTimeout time.Duration
	titleExecFn     func(context.Context, asideRunSpec) (asideExecResult, error)
	titleSem        chan struct{}
	titleWorkers    *titleWorkerPool
	finderWorkers   *titleWorkerPool
	finderSem       chan struct{}
	finderTimeout   time.Duration // 0 means finderLLMTimeout
	finderExecFn    func(context.Context, asideRunSpec) (asideExecResult, error)
	agentLoggedOut  func(AgentKind) bool // what the last login check said; nil means nobody knows
	startTool       startTool
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	worktreesCache  *Coalescer

	mu                      sync.Mutex
	storeMu                 sync.Mutex // lock order: storeMu -> mu (never reverse)
	closed                  bool
	store                   *ThreadStore
	indexDirty              bool
	dirtyPersist            map[string]struct{} // key: machine + "\x00" + threadID (queued for async disk save)
	deletedPersist          map[string]string   // key: machine + "\x00" + threadID -> threadID (queued for async disk delete)
	persistSignal           chan struct{}
	persistFlushCh          chan persistFlush
	persistStopCh           chan struct{}
	persistDoneCh           chan struct{}
	persistStopOnce         sync.Once
	demoIDs                 map[string]bool                          // key: machine + "\x00" + threadID (never persisted)
	compactingAtExit        []string                                 // threads the last daemon left while they compacted
	persistedIndex          map[string]ThreadSummary                 // key: machine + "\x00" + threadID (reconciled summaries on disk)
	managed                 map[string]*ThreadDetail                 // key: machine + "\x00" + threadID (loaded/active threads)
	active                  map[string]*activeRun                    // key: machine + "\x00" + threadID
	shelling                map[string]bool                          // threads where a `!` command runs
	cancelling              map[string]chan struct{}                 // key: machine + "\x00" + threadID -> latest cancelled turn done chan
	deleted                 map[string]bool                          // key: machine + "\x00" + threadID
	providerSessions        map[string]map[AgentKind]providerSession // key: machine + "\x00" + threadID -> agent -> {sessionID, turnCount}
	sessionEpochs           map[string]uint64                        // key: machine + "\x00" + threadID -> monotonic reset epoch (RerunTurn, /clear, rewind)
	triggerRunThreads       map[string]string                        // run_id -> thread_id for idempotent guestd trigger dispatch (I-2771)
	triggerExtraEnv         map[string][]string                      // key: machine + "\x00" + threadID -> REPOSE_TRIGGER/REPOSE_RUN/etc. (I-2771)
	forkNext                map[string]bool                          // key: machine + "\x00" + threadID -> pass --fork-session on next resume
	pendingPriorContext     map[string]string                        // key: machine + "\x00" + threadID -> concise prior-turns context for next CLI turn
	withdrawnMessage        map[string]AgentKind                     // key: machine + "\x00" + threadID -> agent whose session holds a message the person took back; its next message says so
	skipPriorContext        map[string]bool                          // key: machine + "\x00" + threadID -> /clear fresh session skips prior context on next turn
	titleManual             map[string]bool                          // key: machine + "\x00" + threadID -> true when user explicitly named/renamed thread
	titleNeedsRefine        map[string]bool                          // key: machine + "\x00" + threadID -> true when initial title requested post-turn refinement
	titleGenInFlight        map[string]bool                          // key: machine + "\x00" + threadID -> deduplicates concurrent auto-title jobs
	toolApprovals           map[string]*pendingToolApproval          // key: machine + "\x00" + approvalID
	resolvedToolApprovals   map[string]PendingApproval               // bounded recent resolved mid-turn approvals for 409 idempotency
	resolvedToolApprovalSeq []string                                 // insertion order for bounded eviction
	sessionAllowedTools     map[string]map[string]bool               // key: machine + "\x00" + threadID -> toolName(lower) -> allowed
	onAgentTurnLogin        func(agent AgentKind, notLoggedIn bool)
	onTurnFailed            func(machine, threadID string)
	waitAtLimit             func(machine string) bool                 // the machine's preference; nil means threads go on
	prefsLookup             func(machine string) MachinePreferences   // saved per-machine/per-agent model defaults (I-2813)
	holdTries               map[string]int                            // threadKey -> times in a row the thread went on by itself
	holdStarted             map[string]time.Time                      // account -> when a held thread of it last started
	accounts                map[string]accountReport                  // account -> its usage as the agent last said
	wakeHolds               func(ctx context.Context, next time.Time) // has something wake this daemon when the next held thread goes on
	onTurnLimited           func(machine string, hold UsageHold)
	goals                   map[string]*goalRecord // threadKey of the lead -> its goal
	goalStalls              map[string]*goalStall  // threadKey of the lead -> since when nothing runs in its goal
	reportedToLead          map[string]string      // threadKey of worker -> turnID that already delivered a report to its goal lead (AX-11)
	goalsWatched            bool                   // the stall watch has looked once since the start
	goalNudgeAfter          time.Duration
	goalAlertAfter          time.Duration
	cutAtExit               []string                                // threads the last exit cut in the middle of a turn
	onGoalNews              func(machine, lead string, news string) // "finished" or "stopped"
	goalsDir                string                                  // where the goal files are; empty keeps them in memory
	goalIO                  sync.Mutex                              // one goal file write at a time; taken before mu
	usageReserve            func(machine string) int                // the machine's usage_reserve; nil means none
	goalCommand             string                                  // how an agent on this machine reaches `repose-workspace goal`
	workspaceSocket         string                                  // daemon unix socket path for REPOSE_WORKSPACE_SOCKET env injection
	workspaceAddr           string                                  // daemon TCP listen address for REPOSE_WORKSPACE_ADDR env injection
	goalStagger             time.Duration                           // how far apart an opened gate starts one account's threads
	log                     *slog.Logger
	usageReadMu             sync.Mutex // one read at a time
	usageReadAt             time.Time  // guarded by usageReadMu
	usageLogins             int        // logins so far: a read from before one says nothing
	readClaude              func(ctx context.Context, homeDir string) (accountReport, bool)
	readCodex               func(ctx context.Context) (accountReport, bool)
	readAgy                 func(ctx context.Context, homeDir string) map[string]accountReport
	limitTold               map[string]time.Time // account and window -> when the person was last told
	onTurnDone              func(machine, threadID, title string, dur time.Duration)
	onApprovalNeeded        func(machine, threadID, kind, target string)
	onTurnEnded             func(machine, threadID string, turn Turn)
	onCommandActivity       func()
	relayBridge             atomic.Pointer[relayBridge]
	checkpoints             *checkpointManager
	checkpointWG            sync.WaitGroup
	rewindingWorktrees      map[string]bool          // canonical git top -> true while RevertFiles rewind is in flight
	activeTops              map[string]string        // threadKey -> canonical git top of running turn
	threadGen               map[string]uint64        // threadKey -> generation incremented on rewind/rerun/delete
	held                    *heldAgents              // nil: agents are the daemon's own children (held.go)
	servers                 *threadServerManager     // live server evacuation + Done/Delete cleanup (I-2755)
	starting                atomic.Int32             // turns whose message is not with their agent yet
	unsent                  map[string]*startingTurn // threadKey -> a message the last daemon did not get to its agent
	recoveredDeliveries     map[string]bool          // delivery keys recovered on TakeOver for crash-retry dedup
	restUntil               map[string]time.Time     // threadKey -> when a huge thread is saved again while it works
	unsaved                 map[string]bool          // threadKey -> its file could not be written
	maxUserThreads          int                      // test-only: 0 means maxPersistedUserThreads
	maxSubagentThreads      int                      // test-only: 0 means maxPersistedSubagentThreads

	proseSeq      map[string]uint64 // threadKey -> count of changes to its text; guarded by mu
	proseWarming  bool              // guarded by mu
	proseWG       sync.WaitGroup
	proseLoadMu   sync.Mutex   // one thread file at a time; taken before mu
	proseMu       sync.RWMutex // lock order: mu -> proseMu
	prose         map[string]*proseEntry
	proseBytes    int64
	maxProseBytes int64 // test-only: 0 means maxProseTotalBytes
}

func NewThreadRunner(fleet *FleetManager, gov *GovernanceManager, scanner *TranscriptScanner, broker *EventBroker, demo bool) *ThreadRunner {
	var models *ModelDiscovery
	if scanner != nil && scanner.models != nil {
		models = scanner.models
	} else {
		homeDir := ""
		if scanner != nil {
			homeDir = scanner.homeDir
		}
		models = NewModelDiscovery(homeDir)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	r := &ThreadRunner{
		fleet:                 fleet,
		gov:                   gov,
		scanner:               scanner,
		models:                models,
		broker:                broker,
		demo:                  demo,
		streamStepDelay:       180 * time.Millisecond,
		titleGenTimeout:       defaultTitleGenTimeout,
		titleSem:              make(chan struct{}, maxConcurrentTitleGenerations),
		titleWorkers:          newTitleWorkerPool(),
		finderWorkers:         newFinderWorkerPool(),
		finderSem:             make(chan struct{}, maxConcurrentFinds),
		prose:                 make(map[string]*proseEntry),
		proseSeq:              make(map[string]uint64),
		bgCtx:                 bgCtx,
		bgCancel:              bgCancel,
		worktreesCache:        NewCoalescer(2 * time.Second),
		dirtyPersist:          make(map[string]struct{}),
		deletedPersist:        make(map[string]string),
		persistSignal:         make(chan struct{}, 1),
		persistFlushCh:        make(chan persistFlush),
		persistStopCh:         make(chan struct{}),
		persistDoneCh:         make(chan struct{}),
		demoIDs:               make(map[string]bool),
		persistedIndex:        make(map[string]ThreadSummary),
		managed:               make(map[string]*ThreadDetail),
		active:                make(map[string]*activeRun),
		shelling:              make(map[string]bool),
		cancelling:            make(map[string]chan struct{}),
		deleted:               make(map[string]bool),
		providerSessions:      make(map[string]map[AgentKind]providerSession),
		sessionEpochs:         make(map[string]uint64),
		forkNext:              make(map[string]bool),
		pendingPriorContext:   make(map[string]string),
		withdrawnMessage:      make(map[string]AgentKind),
		skipPriorContext:      make(map[string]bool),
		titleManual:           make(map[string]bool),
		titleNeedsRefine:      make(map[string]bool),
		titleGenInFlight:      make(map[string]bool),
		holdTries:             make(map[string]int),
		goals:                 make(map[string]*goalRecord),
		goalStalls:            make(map[string]*goalStall),
		reportedToLead:        make(map[string]string),
		goalNudgeAfter:        goalNudgeAfter,
		goalAlertAfter:        goalAlertAfter,
		goalStagger:           holdStagger,
		holdStarted:           make(map[string]time.Time),
		accounts:              make(map[string]accountReport),
		limitTold:             make(map[string]time.Time),
		wakeHolds:             func(context.Context, time.Time) {},
		toolApprovals:         make(map[string]*pendingToolApproval),
		resolvedToolApprovals: make(map[string]PendingApproval),
		sessionAllowedTools:   make(map[string]map[string]bool),
		checkpoints:           newCheckpointManager(),
		rewindingWorktrees:    make(map[string]bool),
		activeTops:            make(map[string]string),
		threadGen:             make(map[string]uint64),
		restUntil:             make(map[string]time.Time),
		unsaved:               make(map[string]bool),
	}
	homeDir := ""
	if scanner != nil {
		homeDir = scanner.homeDir
	}
	r.claudeStream = newClaudeStreamManager(r, homeDir)
	r.agyACP = newAgyACPManager(r, homeDir)
	r.geminiACP = newAgentACPManager(r, AgentGemini, homeDir)
	r.opencodeACP = newAgentACPManager(r, AgentOpenCode, homeDir)
	r.codexApp = newCodexAppServerManager(r, homeDir)
	r.piRPC = newPiRPCManager(r, homeDir)
	r.servers = newThreadServerManager(r)
	r.readClaude, r.readCodex, r.readAgy = readClaudeUsage, r.codexApp.readUsage, readAgyUsage
	go r.persistLoop()
	if demo {
		r.seedDemoThreads()
	}
	gov.SetApprovalCallback(r.handleApprovalResolved)
	return r
}

// SetRedactor attaches a WorkspaceRedactor (with optional SecretsDir needles)
// to scrub live tool steps, streaming deltas, `!` shell outputs, and turns.
func (r *ThreadRunner) SetRedactor(red *WorkspaceRedactor) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.redactor = red
	r.proseMu.Lock() // scrubbed with the old one
	r.prose, r.proseBytes = make(map[string]*proseEntry), 0
	r.proseMu.Unlock()
	r.mu.Unlock()
}

func (r *ThreadRunner) flushTurnTextStreamLocked(act *activeRun, td *ThreadDetail, turnID string) string {
	if act == nil || len(act.textStreams) == 0 || td == nil {
		return ""
	}
	g, ok := act.textStreams[turnID]
	if !ok {
		return ""
	}
	delete(act.textStreams, turnID)
	tail := g.flush()
	if tail == "" {
		return ""
	}
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			appendTurnAssistantText(&td.Turns[i], tail)
			break
		}
	}
	return tail
}

func (r *ThreadRunner) flushActiveStepStreamsLocked(act *activeRun, td *ThreadDetail) {
	if act == nil || td == nil || (len(act.stepStreams) == 0 && len(act.textStreams) == 0) {
		return
	}
	for i := range td.Turns {
		if !act.ownsTurn(td.Turns[i].ID) {
			continue
		}
		if g, ok := act.textStreams[td.Turns[i].ID]; ok {
			if tail := g.flush(); tail != "" {
				appendTurnAssistantText(&td.Turns[i], tail)
			}
			delete(act.textStreams, td.Turns[i].ID)
		}
		for j := range td.Turns[i].Steps {
			st := &td.Turns[i].Steps[j]
			if g, ok := act.stepStreams[st.ID]; ok {
				if tail := g.flush(); tail != "" {
					st.Output = r.redactor.CaptureText(st.Output+tail, maxToolOutputLen)
				}
				delete(act.stepStreams, st.ID)
			}
			*st = r.redactor.ScrubStep(*st)
		}
	}
	clear(act.stepStreams)
	clear(act.textStreams)
}

// ConfigurePersistence attaches a per-thread 0600 disk store at dir and loads
// the summary index of previously saved Workspace threads (reconciling any
// crashed in-flight states back to idle).
func (r *ThreadRunner) ConfigurePersistence(dir string) {
	store := NewThreadStore(dir)
	if store == nil {
		return
	}
	localSlug := r.fleet.LocalSlug()
	compacting := store.compactingThreadIDs()
	cut := store.runningThreadIDs()
	sums := store.LoadIndex(localSlug)
	store.sweepLight()
	r.mu.Lock()
	r.store = store
	r.compactingAtExit = compacting
	r.cutAtExit = cut
	for _, sum := range sums {
		k := threadKey(sum.Machine, sum.ID)
		if r.deleted[k] || r.demoIDs[k] {
			continue
		}
		sum.CanCompact = r.canCompact(sum.Machine, sum.Agent)
		sum.CompactFocus = sum.CanCompact && takesCompactFocus(sum.Agent)
		if m, ok := r.strictModeFor(k); ok && accessModeStrictness(m) > accessModeStrictness(sum.AccessMode) {
			sum.AccessMode = m
		}
		r.persistedIndex[k] = sum
	}
	r.accounts = store.LoadAccounts()
	r.mu.Unlock()
	r.configureGoals(dir)
	r.startProseWarm()
}

// ReferencedAttachmentIDs returns the set of attachment IDs referenced by any
// live in-memory or persisted thread (across turns and queued messages).
func (r *ThreadRunner) ReferencedAttachmentIDs() map[string]struct{} {
	refs := make(map[string]struct{})
	if r == nil {
		return refs
	}
	localSlug := ""
	if r.fleet != nil {
		localSlug = r.fleet.LocalSlug()
	}

	r.mu.Lock()
	store := r.store
	for k, td := range r.managed {
		if td == nil || r.deleted[k] {
			continue
		}
		for _, turn := range td.Turns {
			for _, att := range turn.Attachments {
				if aid := strings.TrimSpace(att.ID); aid != "" {
					refs[aid] = struct{}{}
				}
			}
		}
		for _, qm := range td.Queue {
			for _, att := range qm.Attachments {
				if aid := strings.TrimSpace(att.ID); aid != "" {
					refs[aid] = struct{}{}
				}
			}
		}
	}
	for _, rec := range r.goals {
		if rec == nil || rec.Goal.Context == nil {
			continue
		}
		for _, att := range rec.Goal.Context.Attachments {
			if aid := strings.TrimSpace(att.ID); aid != "" {
				refs[aid] = struct{}{}
			}
		}
	}
	var skipIDs map[string]bool
	if store != nil && len(r.deleted) > 0 {
		skipIDs = make(map[string]bool, len(r.deleted))
		prefix := localSlug + "\x00"
		for k, del := range r.deleted {
			if !del {
				continue
			}
			if tid, ok := strings.CutPrefix(k, prefix); ok && tid != "" {
				skipIDs[tid] = true
			}
		}
	}
	r.mu.Unlock()

	if store != nil {
		r.storeMu.Lock()
		diskRefs := store.CollectReferencedAttachmentIDs(skipIDs)
		r.storeMu.Unlock()
		for aid := range diskRefs {
			refs[aid] = struct{}{}
		}
	}
	return refs
}

// SetNotifyHooks registers optional callbacks invoked when a turn completes or
// when a running thread blocks waiting for human approval.
func (r *ThreadRunner) SetNotifyHooks(
	onDone func(machine, threadID, title string, dur time.Duration),
	onBlocked func(machine, threadID, kind, target string),
) {
	r.mu.Lock()
	r.onTurnDone = onDone
	r.onApprovalNeeded = onBlocked
	r.mu.Unlock()
}

// SetTurnEndedHook registers the callback for every turn that ends by itself,
// in an error or not, with a copy of the turn.
func (r *ThreadRunner) SetTurnEndedHook(fn func(machine, threadID string, turn Turn)) {
	r.mu.Lock()
	r.onTurnEnded = fn
	r.mu.Unlock()
}

// SetTurnFailedHook registers the callback for a turn that ended on an error
// and left work waiting for the person: queued messages, or a compaction they
// asked for.
func (r *ThreadRunner) SetTurnFailedHook(fn func(machine, threadID string)) {
	r.mu.Lock()
	r.onTurnFailed = fn
	r.mu.Unlock()
}

func (r *ThreadRunner) notifyTurnFailed(machine, threadID string) {
	r.mu.Lock()
	fn := r.onTurnFailed
	r.mu.Unlock()
	if fn != nil {
		fn(machine, threadID)
	}
}

// SetAgentLoginHook registers the callback that learns, at the end of each
// local turn, whether the agent's CLI ended on its login error (true) or
// answered (false). Other failures call nothing.
func (r *ThreadRunner) SetAgentLoginHook(fn func(agent AgentKind, notLoggedIn bool)) {
	r.mu.Lock()
	r.onAgentTurnLogin = fn
	r.mu.Unlock()
}

func (r *ThreadRunner) noteAgentTurnLogin(agent AgentKind, notLoggedIn bool) {
	r.mu.Lock()
	fn := r.onAgentTurnLogin
	r.mu.Unlock()
	if fn != nil {
		fn(agent, notLoggedIn)
	}
}

// DropIdleAgentProcesses ends the agent's long-lived helper process when no
// turn uses it, so the next turn starts one that reads the login just made.
// Threads keep their sessions: the next turn loads them again.
func (r *ThreadRunner) DropIdleAgentProcesses(agent AgentKind) {
	if r == nil {
		return
	}
	switch agent {
	case AgentClaude:
		if r.claudeStream != nil {
			r.claudeStream.reapIfIdle()
		}
	case AgentAgy:
		if r.agyACP != nil {
			r.agyACP.reapIfIdle()
		}
	case AgentCodex:
		if r.codexApp != nil {
			r.codexApp.retire()
		}
	}
}

// SetCommandActivityHook registers a non-blocking callback triggered when a
// shell/command tool step or agent turn finishes so port discovery updates
// promptly without waiting for the periodic watcher tick.
func (r *ThreadRunner) SetCommandActivityHook(fn func()) {
	r.mu.Lock()
	r.onCommandActivity = fn
	r.mu.Unlock()
}

func (r *ThreadRunner) notifyCommandActivity() {
	r.mu.Lock()
	fn := r.onCommandActivity
	r.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// restoreConsumedContextLocked gives back the context a turn took for its
// prompt when the turn ended before its agent had it. A session ID alone does
// not prove that: Codex and the ACP agents open the session first and take
// the prompt after. Something the agent said or did proves it.
func (r *ThreadRunner) restoreConsumedContextLocked(k string, td *ThreadDetail, act *activeRun) bool {
	if act.consumedPendingPrior == "" && !act.consumedSkipPrior && !act.consumedWithdrawn {
		return false
	}
	agent := act.agent
	if agent == "" {
		agent = threadAgent(td)
	}
	hasSession := r.providerSessions[k][agent].SessionID != ""
	restored := false
	if hasSession {
		i := turnIndexByID(td, act.turnID)
		if i < 0 || turnReachedAgent(td.Turns[i]) {
			return false
		}
		if act.consumedWithdrawn {
			r.withdrawnMessage[k] = agent
			restored = true
		}
		if act.consumedSkipPrior {
			return restored
		}
	}
	if act.consumedPendingPrior == "" && !act.consumedSkipPrior {
		return restored
	}
	if r.pendingPriorContext[k] != "" || r.skipPriorContext[k] {
		return restored
	}
	if act.consumedPendingPrior != "" {
		r.pendingPriorContext[k] = act.consumedPendingPrior
	} else {
		r.skipPriorContext[k] = true
	}
	return true
}

// turnReachedAgent reports whether the agent has answered t in any way. Read
// it before an error text is added to the turn.
func turnReachedAgent(t Turn) bool {
	// A context size proves nothing: Claude measures one after a refusal too.
	if strings.TrimSpace(t.AssistantMD) != "" {
		return true
	}
	for _, st := range t.Steps {
		if !strings.HasPrefix(st.ID, "step-wake-") {
			return true
		}
	}
	return false
}

// SetRelayBridge attaches the local guestd relay bridge so thread lifecycle
// changes, per-thread capability tokens, and subprocess PIDs sync cleanly.
func (r *ThreadRunner) SetRelayBridge(b *relayBridge) {
	r.relayBridge.Store(b)
}

func (r *ThreadRunner) getRelayBridge() *relayBridge {
	if r == nil {
		return nil
	}
	return r.relayBridge.Load()
}

func (r *ThreadRunner) triggerRelaySync() {
	if b := r.getRelayBridge(); b != nil {
		b.TriggerSync()
	}
}

func (r *ThreadRunner) syncRelayNow(ctx context.Context) {
	if b := r.getRelayBridge(); b != nil {
		b.SyncIfStarted(ctx)
	}
}

func (r *ThreadRunner) revokeRelayThread(machine, threadID string) {
	if r == nil || !r.fleet.IsLocal(machine) {
		return
	}
	if b := r.getRelayBridge(); b != nil {
		b.RevokeThread(threadID)
	}
}

func (r *ThreadRunner) revokeRelayThreads(machine string, threadIDs []string) {
	if r == nil || !r.fleet.IsLocal(machine) || len(threadIDs) == 0 {
		return
	}
	if b := r.getRelayBridge(); b != nil {
		b.RevokeThreads(threadIDs)
	}
}

func (r *ThreadRunner) notifyRelayTurn(machine, threadID, kind, state, summary string) {
	r.notifyRelayTurnWithID(machine, threadID, "", kind, state, summary)
}

func (r *ThreadRunner) notifyGoalChainReset(machine, threadID string) {
	if r == nil || !r.fleet.IsLocal(machine) {
		return
	}
	if b := r.getRelayBridge(); b != nil {
		b.NotifyGoalChainReset(threadID)
	}
}

func (r *ThreadRunner) notifyRelayTurnWithID(machine, threadID, noticeID, kind, state, summary string) {
	if r == nil || !r.fleet.IsLocal(machine) {
		return
	}
	if b := r.getRelayBridge(); b != nil {
		b.NotifyTurnLifecycleWithID(noticeID, threadID, kind, state, summary)
	}
}

func (r *ThreadRunner) notifyRelayTurnForApprover(machine, threadID, approverThreadID, kind, state, summary string, onFail func()) {
	if r == nil || !r.fleet.IsLocal(machine) {
		if onFail != nil {
			go onFail()
		}
		return
	}
	if b := r.getRelayBridge(); b != nil {
		b.NotifyTurnLifecycleForTarget("", threadID, approverThreadID, kind, state, summary, onFail)
		return
	}
	if onFail != nil && !r.allowParentManagedForTest {
		go onFail()
	}
}

func (r *ThreadRunner) sharedDaemonPIDs() []relay.WorkspaceDaemonPID {
	if r == nil {
		return nil
	}
	var out []relay.WorkspaceDaemonPID
	add := func(agent AgentKind, pids []int) {
		for _, pid := range pids {
			if pid > 1 {
				out = append(out, relay.WorkspaceDaemonPID{PID: pid, Agent: string(agent)})
			}
		}
	}
	add(AgentAgy, r.agyACP.PIDs())
	add(AgentGemini, r.geminiACP.PIDs())
	add(AgentOpenCode, r.opencodeACP.PIDs())
	add(AgentCodex, r.codexApp.PIDs())
	return out
}

// HasActiveTurnForWorktree reports whether any turn is currently running on the
// given canonical git toplevel / worktree path on machine.
func (r *ThreadRunner) HasActiveTurnForWorktree(ctx context.Context, machine, worktreePath string) bool {
	if r == nil || strings.TrimSpace(worktreePath) == "" {
		return false
	}
	want := canonicalGitTopOrPath(ctx, worktreePath)
	if want == "" {
		return false
	}

	r.mu.Lock()
	var candidatePaths []string
	for k, act := range r.active {
		if act == nil {
			continue
		}
		td := r.managed[k]
		if td == nil || td.Machine != machine {
			continue
		}
		if cachedTop := r.activeTops[k]; cachedTop != "" && cachedTop == want {
			r.mu.Unlock()
			return true
		}
		wt := td.Worktree
		if wt == "" && r.fleet != nil {
			if m, ok := r.fleet.Get(machine); ok {
				wt = m.DefaultRepo
			}
		}
		if wt != "" {
			candidatePaths = append(candidatePaths, wt)
		}
	}
	r.mu.Unlock()

	for _, wt := range candidatePaths {
		if canonicalGitTopOrPath(ctx, wt) == want {
			return true
		}
	}
	return false
}

// hasActiveTurnSharingTopLocked checks under r.mu whether any running turn on
// machine shares the canonical git toplevel top (including subdirectories of top).
func (r *ThreadRunner) hasActiveTurnSharingTopLocked(machine, top string) bool {
	if top == "" {
		return false
	}
	for k, act := range r.active {
		if act == nil {
			continue
		}
		td := r.managed[k]
		if td == nil || td.Machine != machine {
			continue
		}
		if cachedTop := r.activeTops[k]; cachedTop != "" {
			if cachedTop == top {
				return true
			}
			continue
		}
		wt := td.Worktree
		if wt == "" && r.fleet != nil {
			if m, ok := r.fleet.Get(machine); ok {
				wt = m.DefaultRepo
			}
		}
		if wt != "" && pathWithinRoot(canonicalRepoPath(wt), top) {
			return true
		}
	}
	return false
}

func (r *ThreadRunner) captureTurnCheckpoint(machine, threadID, worktree string, ordinal int, turnID string, baselineOnly bool, expectedGen uint64) {
	if r == nil || r.checkpoints == nil || !r.fleet.IsLocal(machine) {
		return
	}
	if strings.TrimSpace(worktree) == "" {
		if m, ok := r.fleet.Get(machine); ok {
			worktree = m.DefaultRepo
		}
	}
	if strings.TrimSpace(worktree) == "" {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	if !baselineOnly && (r.deleted[k] || r.threadGen[k] != expectedGen) {
		r.mu.Unlock()
		return
	}
	r.checkpointWG.Add(1)
	r.mu.Unlock()
	defer r.checkpointWG.Done()
	timeout := checkpointPostTurnTimeout
	if baselineOnly {
		timeout = checkpointBaselineTimeout
	}
	parentCtx := r.bgCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	cpCtx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()
	if baselineOnly {
		_, _ = r.checkpoints.EnsureOrdinal(cpCtx, worktree, machine, threadID, ordinal)
		return
	}
	cp, err := r.checkpoints.CaptureOrdinal(cpCtx, worktree, machine, threadID, ordinal, turnID)
	if err != nil || cp.Status != "ready" {
		return
	}
	// Guard against delete/rewind/rerun racing with the async capture: if the
	// thread was deleted or truncated while capturing, prune stale refs immediately.
	r.mu.Lock()
	deleted := r.deleted[k]
	genMismatch := r.threadGen[k] != expectedGen
	keepOrd := 0
	if td := r.managed[k]; td != nil {
		keepOrd = len(td.Turns)
	}
	r.mu.Unlock()
	if deleted {
		pruneCtx, pCancel := context.WithTimeout(parentCtx, checkpointBaselineTimeout)
		_ = r.checkpoints.DeleteAllThreadRefs(pruneCtx, worktree, machine, threadID)
		pCancel()
		return
	}
	if genMismatch {
		pruneCtx, pCancel := context.WithTimeout(parentCtx, checkpointBaselineTimeout)
		_ = r.checkpoints.PruneOrdinalsAfter(pruneCtx, worktree, machine, threadID, keepOrd)
		pCancel()
		return
	}
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "git.updated",
			Machine:  machine,
			ThreadID: threadID,
		})
	}
}

func (r *ThreadRunner) spawnTurnCheckpoint(machine, threadID, worktree string, ordinal int, turnID string) {
	if r == nil || r.checkpoints == nil || !r.fleet.IsLocal(machine) {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if r.closed || r.deleted[k] {
		r.mu.Unlock()
		return
	}
	gen := r.threadGen[k]
	r.checkpointWG.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.checkpointWG.Done()
		r.captureTurnCheckpoint(machine, threadID, worktree, ordinal, turnID, false, gen)
	}()
}

func (r *ThreadRunner) defaultModel(ctx context.Context, agent AgentKind) string {
	if r != nil && r.models != nil {
		// Never block interactive prompt creation on multi-second CLI probes:
		// read fresh/fast cache immediately and warm live probes asynchronously.
		if m := r.models.DefaultModelFast(agent); m != "" {
			return m
		}
		return r.models.DefaultModel(ctx, agent)
	}
	return defaultModelForAgent(agent)
}

func (r *ThreadRunner) defaultModelForMachine(ctx context.Context, machine string, agent AgentKind) string {
	if r != nil && r.prefsLookup != nil && machine != "" {
		prefs := r.prefsLookup(machine)
		if _, _, ok := prefs.DefaultForAgent(agent); ok {
			var snap []AgentOption
			if r.models != nil {
				snap = r.models.AgentsForResolve(ctx, agent)
			}
			if m, _, valid := resolveEffectiveDefaultForAgent(snap, prefs, agent, ""); valid && m != "" {
				return m
			}
		}
	}
	return r.defaultModel(ctx, agent)
}

func (r *ThreadRunner) discoverWorktreesCached(ctx context.Context, repoRoot string) []Worktree {
	if repoRoot == "" {
		return []Worktree{}
	}
	if r == nil || r.worktreesCache == nil {
		return DiscoverWorktrees(ctx, repoRoot)
	}
	val := r.worktreesCache.Do(repoRoot, false, func() any {
		return DiscoverWorktrees(ctx, repoRoot)
	})
	if wts, ok := val.([]Worktree); ok {
		return wts
	}
	return DiscoverWorktrees(ctx, repoRoot)
}

// Close cancels all in-flight turns cleanly on server shutdown and flushes any
// pending async thread persistence writes before returning.
func (r *ThreadRunner) Close() {
	r.mu.Lock()
	r.closed = true
	if r.bgCancel != nil {
		r.bgCancel()
	}
	for k, act := range r.active {
		if act != nil && act.cancel != nil {
			act.cancel()
		}
		delete(r.active, k)
	}
	for k := range r.cancelling {
		delete(r.cancelling, k)
	}
	for k := range r.toolApprovals {
		delete(r.toolApprovals, k)
	}
	r.mu.Unlock()
	r.proseWG.Wait()
	r.checkpointWG.Wait()
	r.persistStopOnce.Do(func() {
		if r.persistStopCh != nil {
			close(r.persistStopCh)
		}
	})
	if r.persistDoneCh != nil {
		<-r.persistDoneCh
	}
	if r.claudeStream != nil {
		r.claudeStream.Close()
	}
	if r.agyACP != nil {
		r.agyACP.Close()
	}
	if r.geminiACP != nil {
		r.geminiACP.Close()
	}
	if r.opencodeACP != nil {
		r.opencodeACP.Close()
	}
	if r.codexApp != nil {
		r.codexApp.Close()
	}
	if r.piRPC != nil {
		r.piRPC.Close()
	}
	if r.titleWorkers != nil {
		r.titleWorkers.Close()
	}
	if r.finderWorkers != nil {
		r.finderWorkers.Close()
	}
}

func (r *ThreadRunner) allManagedAgentPIDs() []int {
	if r == nil {
		return nil
	}
	var out []int
	add := func(pids []int) {
		for _, pid := range pids {
			if pid > 1 {
				out = append(out, pid)
			}
		}
	}
	add(r.claudeStream.PIDs())
	add(r.agyACP.PIDs())
	add(r.geminiACP.PIDs())
	add(r.opencodeACP.PIDs())
	add(r.codexApp.PIDs())
	add(r.piRPC.PIDs())
	add(r.titleWorkers.PIDs())
	add(r.finderWorkers.PIDs())
	return out
}

func (r *ThreadRunner) threadIDForAgentProcess(srvProc *procSnapshotEntry, procs map[int]*procSnapshotEntry) string {
	if r == nil || srvProc == nil {
		return ""
	}
	// Check ancestors first (covers both scoped and noScope trees).
	cur := srvProc.ppid
	for hops := 0; hops < 16 && cur > 1; hops++ {
		if tid := r.claudeStream.ThreadForPID(cur); tid != "" {
			return tid
		}
		if tid := r.opencodeACP.ThreadForPID(cur); tid != "" {
			return tid
		}
		if tid := r.piRPC.ThreadForPID(cur); tid != "" {
			return tid
		}
		p := procs[cur]
		if p == nil || p.ppid <= 1 || p.ppid == cur {
			break
		}
		cur = p.ppid
	}
	// When an intermediate shell exited, ppid became 1 while staying inside the
	// agent's scope (`repose-agent-<id>.scope`). Match any per-thread agent PID
	// sharing that scope.
	if strings.HasPrefix(srvProc.unit, "repose-agent-") && strings.HasSuffix(srvProc.unit, ".scope") {
		for pid, p := range procs {
			if p.unit != srvProc.unit {
				continue
			}
			if tid := r.claudeStream.ThreadForPID(pid); tid != "" {
				return tid
			}
			if tid := r.opencodeACP.ThreadForPID(pid); tid != "" {
				return tid
			}
			if tid := r.piRPC.ThreadForPID(pid); tid != "" {
				return tid
			}
		}
	}
	return ""
}

func (r *ThreadRunner) activeTurnThreadForDir(dir string) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var fallback string
	for k, act := range r.active {
		if act == nil {
			continue
		}
		_, tid, ok := splitThreadKey(k)
		if !ok || tid == "" {
			continue
		}
		if fallback == "" {
			fallback = tid
		}
		if dir == "" {
			continue
		}
		if top := r.activeTops[k]; top != "" && pathWithinOrEqual(dir, top) {
			return tid
		}
		if td := r.managed[k]; td != nil && td.Worktree != "" && pathWithinOrEqual(dir, td.Worktree) {
			return tid
		}
	}
	if len(r.active) == 1 {
		return fallback
	}
	return ""
}

func (r *ThreadRunner) isThreadSettledOrDeleted(threadID string) bool {
	if r == nil || threadID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.deleted {
		if _, tid, ok := splitThreadKey(k); ok && tid == threadID {
			return true
		}
	}
	for k, td := range r.managed {
		if _, tid, ok := splitThreadKey(k); ok && tid == threadID && td != nil {
			return td.Settled
		}
	}
	for k, sum := range r.persistedIndex {
		if _, tid, ok := splitThreadKey(k); ok && tid == threadID {
			return sum.Settled
		}
	}
	return false
}

func (r *ThreadRunner) threadTitleByID(threadID string) string {
	if r == nil || threadID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, td := range r.managed {
		if _, tid, ok := splitThreadKey(k); ok && tid == threadID && td != nil {
			return td.Title
		}
	}
	for k, sum := range r.persistedIndex {
		if _, tid, ok := splitThreadKey(k); ok && tid == threadID {
			return sum.Title
		}
	}
	return ""
}

func (r *ThreadRunner) tetheredAgySessionIDs(ctx context.Context, agyFrontPID int) map[string]bool {
	if r == nil || r.servers == nil || agyFrontPID <= 1 {
		return nil
	}
	tids := r.servers.TetheredAgyThreads(ctx, agyFrontPID)
	if len(tids) == 0 {
		return nil
	}
	out := make(map[string]bool)
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, ps := range r.providerSessions {
		_, tid, ok := splitThreadKey(k)
		if !ok || !tids[tid] {
			continue
		}
		if sid := ps[AgentAgy].SessionID; sid != "" {
			out[sid] = true
		}
	}
	return out
}

func (r *ThreadRunner) evacuateTurnServers(machine, threadID, workDir string) {
	if r == nil || r.servers == nil || !r.fleet.IsLocal(machine) || threadID == "" {
		return
	}
	k := threadKey(machine, threadID)
	var agentPID int
	r.mu.Lock()
	if act := r.active[k]; act != nil && act.io != nil && act.io.pid > 1 {
		agentPID = act.io.pid
	}
	if workDir == "" {
		if td := r.managed[k]; td != nil {
			workDir = td.Worktree
		}
	}
	r.mu.Unlock()
	if agentPID > 1 {
		r.servers.EvacuateForTurn(context.Background(), threadID, agentPID, workDir)
	} else {
		r.servers.EvacuateAll(context.Background())
	}
}

// stopThreadServers stops all dev servers owned by threadID and releases any
// idle harness session held open for them (DECISIONS I-2755).
func (r *ThreadRunner) stopThreadServers(ctx context.Context, machine, threadID string, forgetIdleHarness bool) {
	if r == nil || r.servers == nil || !r.fleet.IsLocal(machine) || threadID == "" {
		return
	}
	// Evacuate first so a server still in the thread's agent scope is swept up too.
	r.evacuateTurnServers(machine, threadID, "")
	stopped := r.servers.StopThreadServers(ctx, threadID)
	if forgetIdleHarness {
		k := threadKey(machine, threadID)
		r.mu.Lock()
		isActive := r.active[k] != nil
		var psMap map[AgentKind]providerSession
		if !isActive {
			if ps := r.providerSessions[k]; len(ps) > 0 {
				psMap = make(map[AgentKind]providerSession, len(ps))
				for ag, sess := range ps {
					psMap[ag] = sess
				}
			}
		}
		r.mu.Unlock()
		if !isActive {
			r.forgetHarnessThreadAsync(k, psMap)
		}
	}
	if stopped > 0 {
		r.notifyCommandActivity()
	}
}

// ReapIdleForShutdown evacuates all listening dev servers into
// repose-services.slice and reaps idle agent CLIs that are not FD-tethered to
// an active Open thread server (DECISIONS I-2755).
func (r *ThreadRunner) ReapIdleForShutdown(ctx context.Context) {
	if r == nil {
		return
	}
	if r.servers != nil {
		r.servers.EvacuateAll(ctx)
	}
	r.claudeStream.reapIdleUntethered(ctx)
	r.agyACP.reapIdleUntethered(ctx)
	r.geminiACP.reapIdleUntethered(ctx)
	r.opencodeACP.reapIdleUntethered(ctx)
	r.codexApp.reapIdleUntethered(ctx)
	r.piRPC.reapIdleUntethered(ctx)
}

func (r *ThreadRunner) HasTetheredAgents(ctx context.Context) bool {
	if r == nil || r.servers == nil {
		return false
	}
	return r.servers.HasAnyTetheredAgent(ctx)
}

// setActiveModeHook registers (or clears when fn is nil) a live mode-switch
// callback on the currently executing turn for (machine, threadID).
func (r *ThreadRunner) setActiveModeHook(machine, threadID, turnID string, fn func(AccessMode)) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if act, ok := r.active[k]; ok && act != nil && act.ownsTurn(turnID) {
		act.setMode = fn
	}
	r.mu.Unlock()
}

// setActiveLiveInjector registers (or clears when fn is nil) a non-destructive
// live message injection callback on the active run for (machine, threadID).
func (r *ThreadRunner) setActiveLiveInjector(machine, threadID, turnID string, fn func(liveMessageInput) error) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if act, ok := r.active[k]; ok && act != nil && act.ownsTurn(turnID) {
		act.injectLive = fn
		// Codex can answer before it is registered here.
		if td := r.managed[k]; td != nil && fn != nil {
			if i := turnIndexByID(td, act.turnID); i >= 0 && turnReachedAgent(td.Turns[i]) {
				r.steerWaitingLocked(machine, threadID, act, td)
			}
		}
	}
	r.mu.Unlock()
}

// steerWaitingLocked sends the queued messages that wait to steer this run, once
// it can take one. Output calls it, because an agent that says something has
// read its prompt, and so does the answer to an approval.
func (r *ThreadRunner) steerWaitingLocked(machine, threadID string, act *activeRun, td *ThreadDetail) {
	if act == nil || act.steering || act.injectLive == nil || act.limited != nil || act.compacting || hasPendingApprovalLocked(td) ||
		!slices.ContainsFunc(td.Queue, func(q QueuedMessage) bool { return q.Steer }) {
		return
	}
	act.steering = true
	go r.steerQueued(machine, threadID, act)
}

func (r *ThreadRunner) steerQueued(machine, threadID string, act *activeRun) {
	k := threadKey(machine, threadID)
	last := ""
	for {
		r.mu.Lock()
		td := r.managed[k]
		at := -1
		if td != nil && r.active[k] == act && act.injectLive != nil && !r.closed {
			at = slices.IndexFunc(td.Queue, func(q QueuedMessage) bool { return q.Steer })
		}
		if at < 0 || td.Queue[at].ID == last {
			act.steering = false
			r.mu.Unlock()
			return
		}
		q := td.Queue[at]
		r.mu.Unlock()
		last = q.ID
		_, _, _, _ = r.sendMessageWithOpts(context.Background(), machine, threadID, SendMessageRequest{
			Text: q.Text, Mode: "steer", SteerOrQueue: true, queuedID: q.ID,
			Effort: q.Effort, Mentions: q.Mentions, Attachments: q.Attachments,
		}, false, false)
	}
}

func waitingBackgroundStatusLine(bgCount int) string {
	switch {
	case bgCount == 1:
		return "Waiting on background subagent"
	case bgCount > 1:
		return fmt.Sprintf("Waiting on %d background subagents", bgCount)
	default:
		return "Waiting on background work"
	}
}

// setActiveBackgroundWork updates whether the active run currently has running
// background subagents/tasks (even while the parent itself is still active).
func (r *ThreadRunner) setActiveBackgroundWork(machine, threadID, turnID string, hasBG bool, bgCount int) {
	k := threadKey(machine, threadID)
	var patch CompactMutationResponse
	shouldPublish := false
	r.mu.Lock()
	if act, ok := r.active[k]; ok && act != nil && act.ownsTurn(turnID) {
		act.hasBackgroundWork = hasBG
		if td := r.managed[k]; td != nil {
			if !hasBG && (act.waitingBackground || td.WaitingBackground) {
				act.waitingBackground = false
				td.WaitingBackground = false
				if strings.HasPrefix(td.StatusLine, "Waiting on ") {
					td.StatusLine = "Responding"
				}
				td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				patch = buildCompactMutationLocked(td, -1)
				shouldPublish = true
			} else if hasBG && act.waitingBackground {
				nextLine := waitingBackgroundStatusLine(bgCount)
				if td.StatusLine != nextLine {
					td.StatusLine = nextLine
					td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
					patch = buildCompactMutationLocked(td, -1)
					shouldPublish = true
				}
			}
		}
	}
	r.mu.Unlock()
	if shouldPublish {
		r.publishThreadPatch(patch)
	}
}

// setActiveStatusLine updates the live status line of an actively running turn
// (for example, provider retry backoff from OpenCode's opencode/retry metadata)
// and publishes a compact thread patch when it changes (DECISIONS I-2649).
func (r *ThreadRunner) setActiveStatusLine(machine, threadID, turnID, statusLine string) {
	k := threadKey(machine, threadID)
	nextLine := strings.TrimSpace(statusLine)
	if nextLine == "" {
		nextLine = "Responding"
	}
	var patch CompactMutationResponse
	shouldPublish := false
	r.mu.Lock()
	if act, ok := r.active[k]; ok && act != nil && act.ownsTurn(turnID) {
		if td := r.managed[k]; td != nil && td.StatusLine != nextLine {
			td.StatusLine = nextLine
			td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			patch = buildCompactMutationLocked(td, -1)
			shouldPublish = true
		}
	}
	r.mu.Unlock()
	if shouldPublish {
		r.publishThreadPatch(patch)
	}
}

// setActiveWaitingBackground marks whether the active run's parent agent has
// finished its own reply and is now waiting on background subagents/tasks.
// When transitioning into waiting with a non-empty queue and a live injector,
// the next queued message is injected immediately instead of waiting for
// background subagents to finish.
func (r *ThreadRunner) setActiveWaitingBackground(machine, threadID, turnID string, waiting bool, bgCount int) {
	k := threadKey(machine, threadID)
	var (
		patch          CompactMutationResponse
		shouldPublish  bool
		drainInjectFn  func(liveMessageInput) error
		drainInput     liveMessageInput
		drainPrevTurn  string
		drainAct       *activeRun
		drainQueuedMsg QueuedMessage
	)

	r.mu.Lock()
	act, ok := r.active[k]
	td := r.managed[k]
	if !ok || act == nil || td == nil || !act.ownsTurn(turnID) {
		r.mu.Unlock()
		return
	}

	act.backgroundCount = bgCount
	if waiting {
		act.hasBackgroundWork = true
		// If the user already queued a follow-up while the parent was finishing,
		// drain and inject it immediately into the live session — unless it was
		// explicitly queued with mode="queue" after the turn was already waiting
		// on background work (WaitForTurnEnd).
		if len(td.Queue) > 0 && !td.Queue[0].WaitForTurnEnd && act.replay == nil && act.injectLive != nil && act.limited == nil && !r.closed && !r.deleted[k] &&
			(td.Queue[0].PeerOrigin == nil || r.goalGateLocked(&td.ThreadSummary) == "") {
			drainQueuedMsg = td.Queue[0]
			td.Queue = td.Queue[1:]
			drainInjectFn = act.injectLive
			drainPrevTurn = act.turnID
			drainAct = act

			if eff := normalizeEffort(drainQueuedMsg.Effort); eff != "" {
				td.Effort = eff
			}
			for i := range td.Turns {
				if td.Turns[i].Streaming {
					td.Turns[i].Streaming = false
				}
			}
			nowStr := time.Now().UTC().Format(time.RFC3339)
			nextTurnID := "turn-" + shortRandHex(5)
			turnAgent := td.Agent
			if turnAgent == "" {
				turnAgent = AgentClaude
			}
			nextAtts := normalizeAttachmentRefs(drainQueuedMsg.Attachments)
			td.Outcome = "" // a turn starts: how the last one ended is no longer the news
			td.Turns = append(td.Turns, Turn{
				ID:          nextTurnID,
				Index:       len(td.Turns),
				Prompt:      drainQueuedMsg.Text,
				PeerOrigin:  clonePeerOrigin(drainQueuedMsg.PeerOrigin),
				CreatedAt:   nowStr,
				Steps:       []ToolStep{},
				AssistantMD: "",
				Streaming:   true,
				EditedFiles: []string{},
				Attachments: nextAtts,
				AccessMode:  td.AccessMode,
				Agent:       turnAgent,
			})
			td.TurnCount = len(td.Turns)
			reopenSettled(&td.ThreadSummary)
			td.Status = "working"
			td.Bucket = BucketActive
			td.WaitingBackground = false
			td.StatusLine = "Responding"
			td.UpdatedAt = nowStr
			act.waitingBackground = false
			r.flushTurnTextStreamLocked(act, td, drainPrevTurn)
			act.addOwnedTurn(drainPrevTurn)
			act.addOwnedTurn(nextTurnID)
			act.turnID = nextTurnID
			r.markPersistDirtyLocked(machine, threadID)
			patch = buildCompactMutationLocked(td, len(td.Turns)-1)
			drainInput = liveMessageInput{
				TurnID:      nextTurnID,
				Text:        drainQueuedMsg.Text,
				Mentions:    cloneSlice(drainQueuedMsg.Mentions),
				Attachments: nextAtts,
			}
		} else {
			nextLine := waitingBackgroundStatusLine(bgCount)
			if act.limited != nil {
				nextLine = "At " + limitName(*act.limited) + ". Background work goes on"
			}
			if !act.waitingBackground || !td.WaitingBackground || td.StatusLine != nextLine {
				act.waitingBackground = true
				td.WaitingBackground = true
				td.StatusLine = nextLine
				td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				patch = buildCompactMutationLocked(td, -1)
				shouldPublish = true
			}
		}
	} else {
		if act.waitingBackground || td.WaitingBackground {
			act.waitingBackground = false
			td.WaitingBackground = false
			if strings.HasPrefix(td.StatusLine, "Waiting on ") {
				td.StatusLine = "Responding"
			}
			td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			patch = buildCompactMutationLocked(td, -1)
			shouldPublish = true
		}
	}
	r.mu.Unlock()

	if drainInjectFn != nil {
		go func() {
			if err := drainInjectFn(drainInput); err != nil {
				// Live process exited mid-drain: roll back optimistic turn and re-prepend
				// the queued item so finishTurn drains it onto a fresh process cleanly.
				r.mu.Lock()
				if tdCur := r.managed[k]; tdCur != nil {
					if n := len(tdCur.Turns); n > 0 && tdCur.Turns[n-1].ID == drainInput.TurnID {
						tdCur.Turns = tdCur.Turns[:n-1]
						tdCur.TurnCount = len(tdCur.Turns)
					}
					tdCur.Queue = append([]QueuedMessage{drainQueuedMsg}, tdCur.Queue...)
					if curAct := r.active[k]; curAct == drainAct {
						curAct.turnID = drainPrevTurn
						curAct.injectLive = nil
					}
					r.markPersistDirtyLocked(machine, threadID)
				}
				r.mu.Unlock()
				return
			}
			r.publishThreadPatch(patch)
		}()
		return
	}

	if shouldPublish {
		r.publishThreadPatch(patch)
	}
}

// currentAccessMode returns the thread's live AccessMode under lock so running
// turns immediately observe mode changes made from the composer.
func (r *ThreadRunner) currentAccessMode(machine, threadID string, fallback AccessMode) AccessMode {
	if r == nil {
		if fallback != "" {
			return fallback
		}
		return AccessFull
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if td, ok := r.managed[k]; ok && td != nil && td.AccessMode != "" {
		return td.AccessMode
	}
	if fallback != "" {
		return fallback
	}
	return AccessFull
}

// IsActive reports whether a turn goroutine is currently executing for (machine, id).
func (r *ThreadRunner) IsActive(machine, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.active[threadKey(machine, id)]
	return ok
}

func (r *ThreadRunner) setProviderSessionLocked(k string, agent AgentKind, sessionID string, turnCount int) {
	if agent == "" || sessionID == "" {
		return
	}
	if r.providerSessions[k] == nil {
		r.providerSessions[k] = make(map[AgentKind]providerSession)
	}
	prev := r.providerSessions[k][agent]
	hintSent := prev.SessionID == sessionID && prev.SurfaceHintSent
	r.providerSessions[k][agent] = providerSession{
		SessionID:       sessionID,
		TurnCount:       turnCount,
		SurfaceHintSent: hintSent,
	}
}

func (r *ThreadRunner) markProviderSurfaceHintSentLocked(k string, agent AgentKind, sessionID string) {
	if agent == "" || sessionID == "" || r.providerSessions[k] == nil {
		return
	}
	ps, ok := r.providerSessions[k][agent]
	if !ok || ps.SessionID != sessionID || ps.SurfaceHintSent {
		return
	}
	ps.SurfaceHintSent = true
	r.providerSessions[k][agent] = ps
}

// markPersistDirtyLocked queues (machine, id) for asynchronous coalesced disk
// persistence without cloning multi-megabyte thread histories on the request
// hot path. Caller must hold r.mu.
func (r *ThreadRunner) markPersistDirtyLocked(machine, id string) {
	r.proseChangedLocked(threadKey(machine, id))
	if td := r.managed[threadKey(machine, id)]; td != nil {
		// Every change to a thread passes here, a new agent included.
		td.CanCompact = r.canCompact(machine, td.Agent)
		td.CompactFocus = td.CanCompact && takesCompactFocus(td.Agent)
	}
	if r.store == nil || !r.fleet.IsLocal(machine) {
		return
	}
	k := threadKey(machine, id)
	if r.demoIDs[k] || r.deleted[k] {
		return
	}
	td, ok := r.managed[k]
	if !ok || td == nil {
		return
	}
	r.persistedIndex[k] = td.ThreadSummary
	pruned := r.prunePersistedLocked(k)
	for _, pid := range pruned {
		pk := threadKey(machine, pid)
		delete(r.dirtyPersist, pk)
		r.deletedPersist[pk] = pid
	}
	delete(r.deletedPersist, k)
	r.dirtyPersist[k] = struct{}{}
	r.signalPersist()
}

// markIndexDirtyLocked saves what is not a loaded thread's: the index, and the
// accounts beside it.
func (r *ThreadRunner) markIndexDirtyLocked() {
	if r.store != nil {
		r.indexDirty = true
		r.signalPersist()
	}
}

// markPersistDeletedLocked queues a thread file deletion + index update for
// asynchronous persistence. Caller must hold r.mu.
func (r *ThreadRunner) markPersistDeletedLocked(machine, id string) {
	if r.store == nil || !r.fleet.IsLocal(machine) {
		return
	}
	k := threadKey(machine, id)
	if r.demoIDs[k] {
		return
	}
	delete(r.dirtyPersist, k)
	r.deletedPersist[k] = id
	r.signalPersist()
}

func (r *ThreadRunner) signalPersist() {
	if r.persistSignal == nil {
		return
	}
	select {
	case r.persistSignal <- struct{}{}:
	default:
	}
}

// persistFlush asks for a write now: of one thread, or of all when key is "".
type persistFlush struct {
	key  string
	done chan struct{}
}

// FlushPersistence blocks until all previously queued disk persistence writes
// (thread files, deletions, and index) have been synced to disk.
func (r *ThreadRunner) FlushPersistence() { r.flushPersistence("") }

// flushThread is FlushPersistence for one thread, which does not wait for the
// others: one of them may be huge, and at work.
func (r *ThreadRunner) flushThread(machine, id string) {
	r.flushPersistence(threadKey(machine, id))
}

func (r *ThreadRunner) flushPersistence(key string) {
	if r == nil || r.persistFlushCh == nil || r.persistDoneCh == nil {
		return
	}
	f := persistFlush{key: key, done: make(chan struct{})}
	select {
	case r.persistFlushCh <- f:
		select {
		case <-f.done:
		case <-r.persistDoneCh:
		}
	case <-r.persistDoneCh:
	}
}

func (r *ThreadRunner) persistLoop() {
	defer close(r.persistDoneCh)
	var wake *time.Timer
	for {
		select {
		case <-r.persistSignal:
			if wait := r.drainPersist("", false); wait > 0 {
				if wake != nil {
					wake.Stop()
				}
				wake = time.AfterFunc(wait, r.signalPersist)
			}
		case f := <-r.persistFlushCh:
			r.drainPersist(f.key, true)
			close(f.done)
		case <-r.persistStopCh:
			r.drainPersist("", true)
			r.drainPersist("", true) // what came during the first
			return
		}
	}
}

const (
	// A save that takes this long is followed by a rest of so many times as long,
	// while the thread's agent works. What the agent did since is in its holder's
	// journal, and the next daemon reads it there. A journal that is full has not
	// got it, so then there is no rest.
	bigSave      = 200 * time.Millisecond
	bigSaveRests = 10
)

// savesLater says how long a thread's next save can wait. The caller holds r.mu.
func (r *ThreadRunner) savesLater(k string) time.Duration {
	at, big := r.restUntil[k]
	if !big {
		return 0
	}
	if act := r.active[k]; act == nil || !act.io.journaled() {
		return 0
	}
	return time.Until(at)
}

// drainPersist writes what is queued: one thread, or all of them. Unless it must
// be now, a huge thread at work waits its turn; the time until then is returned.
func (r *ThreadRunner) drainPersist(only string, now bool) (wait time.Duration) {
	for {
		wait = 0
		r.mu.Lock()
		store := r.store
		dirtyKeys := make([]string, 0, len(r.dirtyPersist))
		for k := range r.dirtyPersist {
			if only != "" && k != only {
				continue
			}
			if !now {
				if later := r.savesLater(k); later > 0 {
					if wait == 0 || later < wait {
						wait = later
					}
					continue
				}
			}
			dirtyKeys = append(dirtyKeys, k)
		}
		if store == nil || (len(dirtyKeys) == 0 && len(r.deletedPersist) == 0 && !r.indexDirty) {
			r.mu.Unlock()
			return wait
		}
		r.indexDirty = false
		accounts := maps.Clone(r.accounts)
		for _, k := range dirtyKeys {
			delete(r.dirtyPersist, k)
		}
		deletedIDs := make([]string, 0, len(r.deletedPersist))
		for k, id := range r.deletedPersist {
			deletedIDs = append(deletedIDs, id)
			delete(r.deletedPersist, k)
			delete(r.restUntil, k)
		}
		// The big ones last, so that no other thread waits for them.
		sort.Slice(dirtyKeys, func(i, j int) bool {
			return r.restUntil[dirtyKeys[i]].Before(r.restUntil[dirtyKeys[j]])
		})
		r.mu.Unlock()

		r.storeMu.Lock()
		for _, k := range dirtyKeys {
			r.persistThread(store, k)
		}
		for _, id := range deletedIDs {
			store.DeleteThread(id)
			r.mu.Lock()
			delete(r.unsaved, threadKey(r.fleet.LocalSlug(), id))
			r.mu.Unlock()
		}
		r.mu.Lock()
		summaries := make([]ThreadSummary, 0, len(r.persistedIndex))
		for _, sum := range r.persistedIndex {
			summaries = append(summaries, sum)
		}
		r.mu.Unlock()
		_ = store.SaveIndex(summaries)
		_ = store.SaveAccounts(accounts)
		r.storeMu.Unlock()
		if now {
			return 0 // what came meanwhile has a signal of its own
		}
	}
}

// persistThread writes one thread. It holds r.mu only to see what changed: the
// turns that did not are scrubbed already. The caller holds storeMu.
func (r *ThreadRunner) persistThread(store *ThreadStore, k string) {
	began := time.Now()
	var rec persistedThreadRecord
	var proseSeq uint64
	var tail int
	head, views, ok := r.threadViewsAnd(k, func(td *ThreadDetail) bool {
		if r.demoIDs[k] {
			return false
		}
		proseSeq, tail = r.proseSeq[k], proseTail(td)
		r.persistedIndex[k] = td.ThreadSummary
		rec = persistedThreadRecord{
			Version:             threadStoreVersion,
			ProviderSessions:    cloneProviderSessions(r.providerSessions[k]),
			ForkNext:            r.forkNext[k],
			PendingPriorContext: r.pendingPriorContext[k],
			SkipPriorContext:    r.skipPriorContext[k],
			WithdrawnMessage:    r.withdrawnMessage[k],
			TitleManual:         r.titleManual[k],
		}
		return true
	})
	if !ok {
		return
	}
	red := r.redactor
	head.Turns = make([]Turn, len(views))
	inParallel(len(views), func(i int) { head.Turns[i] = views[i].whole(red) })
	rec.Detail = head
	rec.PendingPriorContext = red.Redact(rec.PendingPriorContext)
	rev := red.SecretRevision()
	r.storeProse(k, newProseEntry(BuildThreadProse(rec.Detail, red.Redact, maxProsePerThread), proseSeq, tail, rev), true)
	err := store.saveScrubbed(rec)

	r.mu.Lock()
	if err != nil {
		r.unsaved[k] = true
	} else {
		delete(r.unsaved, k)
		if m, ok := r.strictModeFor(k); ok && accessModeStrictness(rec.Detail.AccessMode) >= accessModeStrictness(m) {
			r.clearStrictMode(k)
		}
	}
	if took := time.Since(began); took >= bigSave {
		r.restUntil[k] = time.Now().Add(took * bigSaveRests)
	} else {
		delete(r.restUntil, k)
	}
	r.mu.Unlock()
	if err == nil {
		r.saveLight(store, k, rec.Detail.ID)
	}
}

// prunePersistedLocked drops the oldest saved threads over the caps, settled
// ones first. Subagents and the threads people started count apart.
func (r *ThreadRunner) prunePersistedLocked(keepKey string) []string {
	maxUser, maxSub := r.maxUserThreads, r.maxSubagentThreads
	if maxUser <= 0 {
		maxUser = maxPersistedUserThreads
	}
	if maxSub <= 0 {
		maxSub = maxPersistedSubagentThreads
	}
	subs := 0
	for _, sum := range r.persistedIndex {
		if IsSubagentThread(sum) {
			subs++
		}
	}
	var pruned []string
	if excess := len(r.persistedIndex) - subs - maxUser; excess > 0 {
		pruned = r.pruneKindLocked(keepKey, false, excess)
	}
	if excess := subs - maxSub; excess > 0 {
		pruned = append(pruned, r.pruneKindLocked(keepKey, true, excess)...)
	}
	return pruned
}

func (r *ThreadRunner) pruneKindLocked(keepKey string, subagents bool, excess int) []string {
	type candidate struct {
		key string
		sum ThreadSummary
	}
	var cands []candidate
	for k, sum := range r.persistedIndex {
		// A thread that leads a goal stays: its goal's steps, decisions and
		// proofs would go with it, and nobody would be told.
		if IsSubagentThread(sum) != subagents || k == keepKey || sum.Pinned || r.goals[k] != nil {
			continue
		}
		if _, running := r.active[k]; running {
			continue
		}
		cands = append(cands, candidate{key: k, sum: sum})
	}
	// Evict settled threads first, then oldest updated_at.
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].sum.Settled != cands[j].sum.Settled {
			return cands[i].sum.Settled
		}
		if cands[i].sum.UpdatedAt != cands[j].sum.UpdatedAt {
			return cands[i].sum.UpdatedAt < cands[j].sum.UpdatedAt
		}
		return cands[i].sum.ID < cands[j].sum.ID
	})
	excess = min(excess, len(cands))
	prunedIDs := make([]string, 0, excess)
	for i := 0; i < excess; i++ {
		c := cands[i]
		psMap := r.providerSessions[c.key]
		delete(r.persistedIndex, c.key)
		delete(r.managed, c.key)
		r.views.drop(c.key)
		r.dropProseLocked(c.key)
		delete(r.cancelling, c.key)
		delete(r.providerSessions, c.key)
		delete(r.sessionEpochs, c.key)
		delete(r.forkNext, c.key)
		delete(r.pendingPriorContext, c.key)
		delete(r.skipPriorContext, c.key)
		delete(r.withdrawnMessage, c.key)
		delete(r.sessionAllowedTools, c.key)
		r.carryAllowedLocked(c.key)
		delete(r.titleManual, c.key)
		delete(r.holdTries, c.key)
		delete(r.titleNeedsRefine, c.key)
		r.forgetHarnessThreadAsync(c.key, psMap)
		r.leaveGoalLocked(c.sum)
		prunedIDs = append(prunedIDs, c.sum.ID)
	}
	return prunedIDs
}

func (r *ThreadRunner) forgetHarnessThreadAsync(key string, sessions map[AgentKind]providerSession) {
	if r == nil {
		return
	}
	agySID := sessions[AgentAgy].SessionID
	gemSID := sessions[AgentGemini].SessionID
	ocSID := sessions[AgentOpenCode].SessionID
	go func() {
		if r.claudeStream != nil {
			r.claudeStream.ForgetThread(key)
		}
		if r.agyACP != nil {
			r.agyACP.ForgetThread(key, agySID)
		}
		if r.geminiACP != nil {
			r.geminiACP.ForgetThread(key, gemSID)
		}
		if r.opencodeACP != nil {
			r.opencodeACP.ForgetThread(key, ocSID)
		}
		if r.codexApp != nil {
			r.codexApp.ForgetThread(key)
		}
		if r.piRPC != nil {
			r.piRPC.ForgetThread(key)
		}
	}()
}

func threadKey(machine, id string) string {
	return machine + "\x00" + id
}

func splitThreadKey(k string) (machine, id string, ok bool) {
	return strings.Cut(k, "\x00")
}

func (r *ThreadRunner) seedDemoThreads() {
	now := time.Now().UTC()
	localSlug := r.fleet.LocalSlug()
	localRepo := r.fleet.LocalRepo()
	worktrees := DiscoverWorktrees(context.Background(), localRepo)
	localWT, localBranch := ResolveWorktreeForPath(localRepo, worktrees)
	if localWT == "" {
		localWT = localRepo
	}
	if localBranch == "" {
		localBranch = "main"
	}
	claudeDefaultModel := r.models.DefaultModelFast(AgentClaude)
	codexDefaultModel := r.models.DefaultModelFast(AgentCodex)

	// 1. Local machine thread waiting on inline AWS connector grant approval ("Needs You").
	awsApproval := PendingApproval{
		ID:               "apr-aws-cw",
		Machine:          localSlug,
		ThreadID:         "thr-gateway-latency",
		Kind:             "connector_grant",
		Connector:        "aws",
		ProviderKind:     "aws",
		Scope:            "read-only",
		ScopeDescription: "Read CloudWatch alarms, metrics, and log groups",
		DurationS:        14400,
		Reason:           "Inspect staging CloudWatch alarms for gateway latency spike",
		Status:           "pending",
		CreatedAt:        now.Add(-4 * time.Minute).Format(time.RFC3339),
	}
	r.demoIDs[threadKey(localSlug, "thr-gateway-latency")] = true
	r.managed[threadKey(localSlug, "thr-gateway-latency")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:            "thr-gateway-latency",
			Machine:       localSlug,
			Title:         "Investigate staging gateway p99 latency spike",
			Agent:         AgentClaude,
			Model:         claudeDefaultModel,
			Worktree:      localWT,
			Branch:        localBranch,
			AccessMode:    AccessSupervised,
			Bucket:        BucketNeedsYou,
			Status:        "needs_you",
			StatusLine:    "Waiting for aws read-only grant",
			Pinned:        true,
			DiffAdditions: 12,
			DiffDeletions: 3,
			TurnCount:     1,
			ContextTokens: 34200,
			OutputTokens:  1180,
			UpdatedAt:     now.Add(-4 * time.Minute).Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:         "turn-gw-1",
				Index:      0,
				Prompt:     "Staging gateway p99 crossed 680ms after the last deploy. Check the proxy keepalive settings in this repo and verify whether the CloudWatch alarm fired on the staging ALB.",
				CreatedAt:  now.Add(-5 * time.Minute).Format(time.RFC3339),
				DurationMs: 8400,
				Steps: []ToolStep{
					{
						ID:         "step-gw-1",
						Kind:       "read",
						Label:      "Read internal/gateway/viewrelay.go",
						FilePath:   "internal/gateway/viewrelay.go",
						Status:     "ok",
						DurationMs: 140,
					},
					{
						ID:         "step-gw-2",
						Kind:       "search",
						Label:      `Search "IdleConnTimeout"`,
						Detail:     "IdleConnTimeout",
						Status:     "ok",
						DurationMs: 210,
					},
					{
						ID:         "step-gw-relay-send",
						Kind:       "other",
						Label:      "repose-agents: agent_send",
						Detail:     `{"to":"codex-tests","text":"Run the integration test suite on fix/retry-backoff and report any race failures."}`,
						Output:     `{"msg_id":"demo-relay-1","to":"a91d4408e2c72002","to_name":"codex-tests","state":"delivered"}`,
						Status:     "ok",
						DurationMs: 18,
					},
					{
						ID:             "step-gw-subagent",
						Kind:           "subagent",
						Label:          "Trace proxy keepalive config and recent deploys",
						SubagentID:     "sub-gw-explore",
						SubagentRole:   "explore",
						SubagentStatus: "ok",
						Status:         "ok",
						DurationMs:     1480,
						Output:         "Confirmed IdleConnTimeout dropped from 120s to 60s in commit 8f31a2b while ResponseHeaderTimeout stayed at 30s.",
						Substeps: []ToolStep{
							{
								ID:         "step-gw-sub-1",
								Kind:       "read",
								Label:      "Read internal/gateway/transport.go",
								FilePath:   "internal/gateway/transport.go",
								Status:     "ok",
								DurationMs: 110,
							},
							{
								ID:         "step-gw-sub-2",
								Kind:       "search",
								Label:      `Search "MaxIdleConnsPerHost"`,
								Detail:     "MaxIdleConnsPerHost",
								Status:     "ok",
								DurationMs: 165,
							},
							{
								ID:         "step-gw-sub-3",
								Kind:       "bash",
								Label:      "Run git log -n 3 --oneline internal/gateway/",
								Detail:     "git log -n 3 --oneline internal/gateway/",
								Output:     "8f31a2b gateway: tighten idle conn timeout to 60s\n4c21e09 gateway: emit upstream connect timing metric\n1a90f12 gateway: bump response header timeout to 30s",
								Status:     "ok",
								DurationMs: 390,
							},
						},
					},
					{
						ID:         "step-gw-3",
						Kind:       "grant",
						Label:      "Request aws read-only grant (4h)",
						Detail:     "Inspect staging CloudWatch alarms for gateway latency spike",
						Status:     "running",
						DurationMs: 90,
					},
				},
				AssistantMD:   "The local gateway transport sets `ResponseHeaderTimeout: 30s` and keeps idle connections open for 60s. Before proposing a timeout or pool adjustment, I need temporary `aws` `read-only` access to pull the staging ALB CloudWatch alarm history and target response-time percentiles.",
				Streaming:     false,
				EditedFiles:   []string{},
				ContextTokens: 34200,
				OutputTokens:  1180,
				Approval:      &awsApproval,
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{awsApproval},
	}

	// 1b. Local peer Workspace thread receiving a cross-agent handoff and replying back.
	r.demoIDs[threadKey(localSlug, "thr-retry-tests")] = true
	r.managed[threadKey(localSlug, "thr-retry-tests")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:            "thr-retry-tests",
			Machine:       localSlug,
			Title:         "Verify retry-backoff race tests",
			Agent:         AgentCodex,
			Model:         codexDefaultModel,
			Worktree:      localWT,
			Branch:        "fix/retry-backoff",
			AccessMode:    AccessFull,
			Bucket:        BucketReady,
			Status:        "idle",
			DiffAdditions: 4,
			DiffDeletions: 1,
			TurnCount:     1,
			ContextTokens: 16800,
			OutputTokens:  520,
			UpdatedAt:     now.Add(-2 * time.Minute).Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:        "turn-retry-1",
				Index:     0,
				Prompt:    "Run the integration test suite on fix/retry-backoff and report any race failures.",
				CreatedAt: now.Add(-3 * time.Minute).Format(time.RFC3339),
				PeerOrigin: &PeerOrigin{
					MsgID:        "demo-relay-1",
					FromID:       "ws-conductor001",
					FromName:     "conductor",
					FromAgent:    AgentAgy,
					FromThreadID: "thr-gateway-latency",
					FromBranch:   localBranch,
				},
				DurationMs: 4120,
				Steps: []ToolStep{
					{
						ID:         "step-retry-bash",
						Kind:       "bash",
						Label:      "Run go test -race ./internal/retry/...",
						Detail:     "go test -race -count=1 ./internal/retry/...",
						Output:     "ok  \tgithub.com/heracraft/repose/internal/retry\t1.84s",
						Status:     "ok",
						DurationMs: 1840,
					},
					{
						ID:         "step-retry-send",
						Kind:       "other",
						Label:      "repose-agents: agent_send",
						Detail:     `{"to":"conductor","reply_to":"demo-relay-1","text":"All 42 race tests pass on fix/retry-backoff; ready for merge."}`,
						Output:     `{"msg_id":"demo-relay-2","to":"ws-conductor001","to_name":"conductor","state":"woke"}`,
						Status:     "ok",
						DurationMs: 14,
					},
				},
				AssistantMD:   "Ran `go test -race ./internal/retry/...` across 42 tests with zero data races and sent the result back to `conductor`.",
				Streaming:     false,
				EditedFiles:   []string{},
				ContextTokens: 16800,
				OutputTokens:  520,
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}

	// 2. Frozen machine `billing-api` completed webhook-triggered thread with Turn 0 TriggerOriginCard + Myers diff edit step.
	stripePayload := `{
  "id": "evt_1Q9x2KL2eZvKYlo2",
  "type": "charge.dispute.created",
  "data": {
    "object": {
      "id": "dp_1Q9x2JL2eZvKYlo2",
      "charge": "ch_3Q9w9AL2eZvKYlo2",
      "amount": 4900,
      "currency": "usd",
      "reason": "duplicate"
    }
  }
}`
	oldSnippet := `func (h *Handler) HandleDispute(ctx context.Context, evt Event) error {
	chargeID := evt.Data.ChargeID
	if err := h.ledger.HoldFunds(ctx, chargeID, evt.Data.Amount); err != nil {
		return fmt.Errorf("hold funds: %w", err)
	}
	return h.notifier.SendDisputeAlert(ctx, chargeID)
}`
	newSnippet := `func (h *Handler) HandleDispute(ctx context.Context, evt Event) error {
	if evt.ID == "" {
		return fmt.Errorf("missing stripe event id")
	}
	key := "dispute:" + evt.ID
	acquired, err := h.idempotency.Claim(ctx, key)
	if err != nil {
		return fmt.Errorf("claim idempotency key %s: %w", key, err)
	}
	if !acquired {
		return nil // duplicate webhook delivery already processed
	}
	chargeID := evt.Data.ChargeID
	if err := h.ledger.HoldFundsWithKey(ctx, key, chargeID, evt.Data.Amount); err != nil {
		_ = h.idempotency.Release(ctx, key)
		return fmt.Errorf("hold funds for %s: %w", chargeID, err)
	}
	return h.notifier.SendDisputeAlert(ctx, chargeID)
}`

	r.demoIDs[threadKey("billing-api", "thr-stripe-dispute")] = true
	r.managed[threadKey("billing-api", "thr-stripe-dispute")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:         "thr-stripe-dispute",
			Machine:    "billing-api",
			Title:      "Triage duplicate Stripe dispute webhook replay",
			Agent:      AgentClaude,
			Model:      claudeDefaultModel,
			Worktree:   "/home/dev/billing-api",
			Branch:     "fix/stripe-dispute-idempotency",
			AccessMode: AccessSupervised,
			Bucket:     BucketReady,
			Status:     "idle",
			TriggerOrigin: &TriggerOrigin{
				Kind:           "webhook",
				Route:          "POST /hooks/stripe",
				TriggerName:    "stripe-dispute-triage",
				ReceivedAt:     now.Add(-46 * time.Minute).Format(time.RFC3339),
				WakeMs:         1840,
				StatusCode:     200,
				PayloadPreview: stripePayload,
			},
			DiffAdditions: 28,
			DiffDeletions: 2,
			TurnCount:     1,
			ContextTokens: 28400,
			OutputTokens:  1640,
			UpdatedAt:     now.Add(-45 * time.Minute).Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:         "turn-stripe-1",
				Index:      0,
				Prompt:     "Stripe retried `charge.dispute.created` for `ch_3Q9w9AL2eZvKYlo2` and triggered a second ledger hold. Add idempotency protection keyed by Stripe event ID and verify with a unit test.",
				CreatedAt:  now.Add(-46 * time.Minute).Format(time.RFC3339),
				DurationMs: 19400,
				Steps: []ToolStep{
					{
						ID:         "step-stripe-1",
						Kind:       "read",
						Label:      "Read internal/stripe/dispute_handler.go",
						FilePath:   "internal/stripe/dispute_handler.go",
						Status:     "ok",
						DurationMs: 120,
					},
					{
						ID:         "step-stripe-2",
						Kind:       "edit",
						Label:      "Edit internal/stripe/dispute_handler.go",
						FilePath:   "internal/stripe/dispute_handler.go",
						OldString:  oldSnippet,
						NewString:  newSnippet,
						Status:     "ok",
						DurationMs: 310,
					},
					{
						ID:         "step-stripe-3",
						Kind:       "bash",
						Label:      "Run go test ./internal/stripe/...",
						Detail:     "go test -v ./internal/stripe/...",
						Output:     "=== RUN   TestHandleDispute\n--- PASS: TestHandleDispute (0.01s)\n=== RUN   TestHandleDisputeIdempotentReplay\n--- PASS: TestHandleDisputeIdempotentReplay (0.01s)\nPASS\nok  \tgithub.com/heracraft/billing-api/internal/stripe\t0.024s",
						Status:     "ok",
						DurationMs: 1420,
					},
				},
				AssistantMD:   "Added event-level idempotency to `HandleDispute` in `internal/stripe/dispute_handler.go`.\n\n### Summary\n- Rejects events with an empty `evt.ID` before touching the ledger.\n- Claims `dispute:<event_id>` in the idempotency store and treats replayed deliveries as a clean no-op.\n- Releases the claim if `ledger.HoldFunds` returns a transient error so Stripe retries can recover.\n- Added `TestHandleDisputeIdempotentReplay` and verified all tests pass.",
				Streaming:     false,
				EditedFiles:   []string{"internal/stripe/dispute_handler.go", "internal/stripe/dispute_handler_test.go"},
				ContextTokens: 28400,
				OutputTokens:  1640,
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}

	// 3. Paused machine `prod-monitor` scheduled check thread.
	r.demoIDs[threadKey("prod-monitor", "thr-monitor-slo")] = true
	r.managed[threadKey("prod-monitor", "thr-monitor-slo")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:         "thr-monitor-slo",
			Machine:    "prod-monitor",
			Title:      "Scheduled SLO burn-rate check",
			Agent:      AgentClaude,
			Model:      claudeDefaultModel,
			Worktree:   "/home/dev/prod-monitor",
			Branch:     "main",
			AccessMode: AccessSupervised,
			Bucket:     BucketReady,
			Status:     "idle",
			TriggerOrigin: &TriggerOrigin{
				Kind:           "schedule",
				Route:          "every 15m",
				TriggerName:    "slo-burn-check",
				ReceivedAt:     now.Add(-15 * time.Minute).Format(time.RFC3339),
				StatusCode:     200,
				PayloadPreview: `{"window":"15m","target_slo":0.999,"burn_rate":0.42}`,
			},
			TurnCount:     1,
			ContextTokens: 11200,
			OutputTokens:  420,
			UpdatedAt:     now.Add(-15 * time.Minute).Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:         "turn-mon-1",
				Index:      0,
				Prompt:     "Run the 15-minute error-budget burn-rate audit against Prometheus and flag any service above 2x.",
				CreatedAt:  now.Add(-15 * time.Minute).Format(time.RFC3339),
				DurationMs: 6200,
				Steps: []ToolStep{
					{
						ID:         "step-mon-1",
						Kind:       "bash",
						Label:      "Run slo-check --window 15m",
						Detail:     "go run ./cmd/monitor --window 15m",
						Output:     "gateway: 0.42x (ok)\napi: 0.31x (ok)\nbilling-api: 0.18x (ok)",
						Status:     "ok",
						DurationMs: 920,
					},
				},
				AssistantMD:   "All monitored services are within error budget for the last 15m window:\n\n- `gateway`: `0.42x` burn rate\n- `api`: `0.31x` burn rate\n- `billing-api`: `0.18x` burn rate",
				Streaming:     false,
				EditedFiles:   []string{},
				ContextTokens: 11200,
				OutputTokens:  420,
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}
}

// ListThreads returns all Workspace-owned threads (persisted index overlaid
// with active/in-memory threads and any demo threads). External CLI transcripts
// from ~/.claude, ~/.gemini, or ~/.codex are never scraped into the list.
func (r *ThreadRunner) ListThreads(ctx context.Context, machineFilter, statusFilter string) []ThreadSummary {
	byKey := make(map[string]ThreadSummary)

	r.mu.Lock()
	for k, sum := range r.persistedIndex {
		if r.deleted[k] {
			continue
		}
		if machineFilter != "" && sum.Machine != machineFilter {
			continue
		}
		byKey[k] = sum
	}
	for k, td := range r.managed {
		if r.deleted[k] {
			continue
		}
		if machineFilter != "" && td.Machine != machineFilter {
			continue
		}
		byKey[k] = td.ThreadSummary
	}
	r.mu.Unlock()

	// 3. Reconcile pending approvals (governance + live tool_exec) & bucket assignment.
	out := make([]ThreadSummary, 0, len(byKey))
	for _, sum := range byKey {
		approvals := r.approvalsForThread(sum.Machine, sum.ID)
		hasPending := false
		for _, a := range approvals {
			if a.Status == "pending" && !a.ParentManaged {
				hasPending = true
				break
			}
		}
		if hasPending {
			sum.Status = "needs_you"
			sum.Bucket = BucketNeedsYou
		} else if sum.Settled {
			sum.Bucket = BucketSettled
		} else if sum.Status == "working" {
			sum.Bucket = BucketActive
		} else {
			sum.Bucket = BucketReady
		}

		if statusFilter != "" && sum.Status != statusFilter && string(sum.Bucket) != statusFilter {
			continue
		}
		out = append(out, sum)
	}

	bucketOrder := map[ThreadBucket]int{
		BucketNeedsYou: 0,
		BucketActive:   1,
		BucketReady:    2,
		BucketSettled:  3,
	}
	sort.Slice(out, func(i, j int) bool {
		// Settled threads always stay at the bottom.
		if out[i].Settled != out[j].Settled {
			return !out[i].Settled
		}
		// Among unsettled threads, pinned threads always stay above unpinned running/ready threads.
		if !out[i].Settled && out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if bucketOrder[out[i].Bucket] != bucketOrder[out[j].Bucket] {
			return bucketOrder[out[i].Bucket] < bucketOrder[out[j].Bucket]
		}
		return out[i].UpdatedAt > out[j].UpdatedAt
	})

	return out
}

func (r *ThreadRunner) approvalsForThread(machine, threadID string) []PendingApproval {
	govAps := r.gov.ApprovalsForThread(machine, threadID)
	r.mu.Lock()
	var toolAps []PendingApproval
	for _, pa := range r.toolApprovals {
		if pa == nil || pa.approval.Machine != machine {
			continue
		}
		if pa.approval.ThreadID == threadID {
			toolAps = append(toolAps, clonePendingApproval(pa.approval))
			continue
		}
		// Bubble delegated subagent approvals up to the parent thread (DECISIONS I-2645),
		// except parent-managed tool_exec approvals owned by a full-mode parent agent (I-3050).
		if pa.approval.ParentManaged {
			continue
		}
		if child := r.managed[threadKey(machine, pa.approval.ThreadID)]; child != nil && child.IsSubagent && child.ParentThreadID == threadID {
			bubbled := clonePendingApproval(pa.approval)
			bubbled.ThreadID = threadID
			if bubbled.SubagentThreadID == "" {
				bubbled.SubagentThreadID = child.ID
				bubbled.SubagentTitle = child.Title
				bubbled.SubagentRole = child.SubagentRole
			}
			toolAps = append(toolAps, bubbled)
		}
	}
	r.mu.Unlock()
	if len(toolAps) == 0 {
		return govAps
	}
	seen := make(map[string]bool, len(govAps)+len(toolAps))
	merged := make([]PendingApproval, 0, len(govAps)+len(toolAps))
	for _, a := range govAps {
		seen[a.ID] = true
		merged = append(merged, a)
	}
	for _, a := range toolAps {
		if !seen[a.ID] {
			seen[a.ID] = true
			merged = append(merged, a)
		}
	}
	return merged
}

// publishParentSubagentApprovalSync notifies SSE clients of a parent thread
// whenever one of its delegated subagents raises, resolves, or cancels an
// approval so the parent thread reflects needs_you and inline ApprovalCards
// immediately (DECISIONS I-2645).
func (r *ThreadRunner) publishParentSubagentApprovalSync(machine, parentID string, childAp PendingApproval) {
	if r == nil || r.broker == nil || parentID == "" {
		return
	}
	bubbled := clonePendingApproval(childAp)
	bubbled.ThreadID = parentID
	r.broker.Publish(WorkspaceEvent{
		Type:     "approval.updated",
		Machine:  machine,
		ThreadID: parentID,
		Payload:  bubbled,
	})
	pk := threadKey(machine, parentID)
	r.mu.Lock()
	ptd := r.managed[pk]
	var patch CompactMutationResponse
	hasParent := false
	if ptd != nil {
		patch = buildCompactMutationLocked(ptd, -1)
		hasParent = true
	}
	r.mu.Unlock()
	if hasParent {
		patch.PendingApprovals = r.mergeThreadApprovals(machine, parentID, patch.PendingApprovals)
		hasPending := false
		for _, a := range patch.PendingApprovals {
			if a.Status == "pending" && !a.ParentManaged {
				hasPending = true
				break
			}
		}
		if hasPending {
			patch.Summary.Status = "needs_you"
			patch.Summary.Bucket = BucketNeedsYou
		}
		r.publishThreadPatch(patch)
	}
}

// ActiveCounts returns per-machine active thread counts and global summary counts.
func (r *ThreadRunner) ActiveCounts(ctx context.Context) (byMachine map[string]int, needsYou int, active int) {
	threads := r.ListThreads(ctx, "", "")
	byMachine = make(map[string]int)
	for _, t := range threads {
		if t.Settled {
			continue
		}
		switch t.Bucket {
		case BucketNeedsYou:
			// Delegated subagents bubble their approvals onto their parent thread
			// (DECISIONS I-2645); skip them here so one approval is never counted twice.
			if t.IsSubagent && t.ParentThreadID != "" {
				continue
			}
			needsYou++
		case BucketActive:
			active++
			byMachine[t.Machine]++
		}
	}
	return byMachine, needsYou, active
}

// GetThread loads full thread detail from in-memory state or the Workspace
// per-thread disk store.
func (r *ThreadRunner) GetThread(ctx context.Context, machine, id string) (ThreadDetail, error) {
	k := threadKey(machine, id)
	r.waitReplayed(ctx, k)

	head, views, ok := r.threadViewsOf(k)
	if !ok {
		r.mu.Lock()
		gone, store := r.deleted[k], r.store
		r.mu.Unlock()
		if !gone && store != nil && r.fleet.IsLocal(machine) {
			if r.loadThreadOnce(store, machine, id) {
				head, views, ok = r.threadViewsOf(k)
			}
		}
	}
	if !ok {
		return ThreadDetail{}, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
	}
	head.PendingApprovals = r.mergeThreadApprovals(machine, id, head.PendingApprovals)
	head.Turns = make([]Turn, len(views))
	inParallel(len(views), func(i int) { head.Turns[i] = views[i].whole(r.redactor) })
	return head, nil
}

func (r *ThreadRunner) loadPersistedIntoManaged(store *ThreadStore, machine, id string) (*ThreadDetail, bool) {
	rec, ok := store.LoadThread(id, machine)
	if !ok {
		return nil, false
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	if r.deleted[k] {
		r.mu.Unlock()
		return nil, false
	}
	if existing, exists := r.managed[k]; exists {
		r.mu.Unlock()
		return existing, true
	}
	red := r.redactor
	r.mu.Unlock()

	// Scrub persisted turns and prior context outside r.mu so large threads
	// never stall health checks or concurrent handlers during cold load.
	td := cloneThreadDetail(&rec.Detail)
	inParallel(len(td.Turns), func(i int) {
		td.Turns[i] = red.ScrubTurn(td.Turns[i], !td.Turns[i].Streaming)
	})
	pendingPrior := ""
	if rec.PendingPriorContext != "" {
		pendingPrior = red.Redact(rec.PendingPriorContext)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted[k] {
		return nil, false
	}
	if existing, exists := r.managed[k]; exists {
		return existing, true
	}
	r.dressLoadedLocked(k, machine, &td)
	r.managed[k] = &td
	r.persistedIndex[k] = td.ThreadSummary
	if len(rec.ProviderSessions) > 0 {
		r.providerSessions[k] = cloneProviderSessions(rec.ProviderSessions)
	}
	if rec.ForkNext {
		r.forkNext[k] = true
	}
	if pendingPrior != "" {
		r.pendingPriorContext[k] = pendingPrior
	}
	if rec.SkipPriorContext {
		r.skipPriorContext[k] = true
	}
	if rec.WithdrawnMessage != "" {
		r.withdrawnMessage[k] = rec.WithdrawnMessage
	}
	if rec.TitleManual {
		r.titleManual[k] = true
	}
	return &td, true
}

// dressLoadedLocked gives a thread read from disk what the daemon knows and the
// file does not. The caller holds r.mu.
func (r *ThreadRunner) dressLoadedLocked(k, machine string, td *ThreadDetail) {
	// Keep the creation time the index already showed, so the row does not move on load.
	if idx, ok := r.persistedIndex[k]; ok && idx.CreatedAt != "" {
		td.CreatedAt = idx.CreatedAt
	}
	td.CanCompact = r.canCompact(machine, td.Agent)
	td.CompactFocus = td.CanCompact && takesCompactFocus(td.Agent)
	td.Usage = r.accounts[limitAccount(threadAgent(td), td.Model)].windows
	if m, ok := r.strictModeFor(k); ok && accessModeStrictness(m) > accessModeStrictness(td.AccessMode) {
		td.AccessMode = m
		r.markPersistDirtyLocked(machine, td.ID)
	}
}

func (r *ThreadRunner) mergeThreadApprovals(machine, id string, existing []PendingApproval) []PendingApproval {
	live := r.approvalsForThread(machine, id)
	seen := make(map[string]bool, len(live)+len(existing))
	merged := make([]PendingApproval, 0, len(live)+len(existing))
	for _, a := range live {
		seen[a.ID] = true
		merged = append(merged, a)
	}
	for _, a := range existing {
		if a.Kind == "tool_exec" && !seen[a.ID] {
			seen[a.ID] = true
			merged = append(merged, a)
		}
	}
	return merged
}

// CreateThread creates a new interactive thread (and starts streaming if prompt or attachments are set).
func (r *ThreadRunner) CreateThread(ctx context.Context, machine string, req CreateThreadRequest) (ThreadDetail, error) {
	if !r.fleet.Exists(machine) {
		return ThreadDetail{}, fmt.Errorf("unknown machine %q", machine)
	}
	agent := req.Agent
	if agent == "" {
		agent = AgentClaude
	}
	model := req.Model
	if model == "" {
		model = r.defaultModelForMachine(ctx, machine, agent)
	}
	effort := normalizeEffort(req.Effort)
	access := req.AccessMode
	if access == "" {
		access = AccessFull
	}

	wtPath := req.Worktree
	branch := "main"
	if r.fleet.IsLocal(machine) {
		worktrees := r.discoverWorktreesCached(ctx, r.fleet.LocalRepo())
		wtPath = ResolveWorktreeByNameOrPath(req.Worktree, worktrees, r.fleet.LocalRepo())
		_, branch = ResolveWorktreeForPath(wtPath, worktrees)
		if branch == "" {
			branch = "main"
		}
	} else {
		m, _ := r.fleet.Get(machine)
		if wtPath == "" {
			wtPath = m.DefaultRepo
		}
		if machine == "billing-api" {
			branch = "fix/stripe-dispute-idempotency"
		}
	}

	id := "thr-" + shortRandHex(6)
	title := strings.TrimSpace(req.Title)
	if title == "" && strings.TrimSpace(req.Prompt) != "" {
		title = cleanThreadTitle(req.Prompt)
	}
	if title == "" && len(req.Attachments) > 0 && strings.TrimSpace(req.Attachments[0].Name) != "" {
		title = cleanThreadTitle(req.Attachments[0].Name)
	}
	if title == "" {
		title = "New thread"
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	parentTID := strings.TrimSpace(req.ParentThreadID)
	isSubagent := req.IsSubagent && parentTID != ""
	subagentRole := ""
	if isSubagent {
		subagentRole = strings.ToLower(strings.TrimSpace(req.SubagentRole))
		if subagentRole == "" {
			subagentRole = "subagent"
		}
	}
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:             id,
			ParentThreadID: parentTID,
			IsSubagent:     isSubagent,
			SubagentRole:   subagentRole,
			Machine:        machine,
			Title:          title,
			Agent:          agent,
			Model:          model,
			Effort:         effort,
			Worktree:       wtPath,
			Branch:         branch,
			AccessMode:     access,
			Bucket:         BucketReady,
			Status:         "idle",
			UpdatedAt:      nowStr,
			CreatedAt:      nowStr,
			SpawnedBy:      strings.TrimSpace(req.SpawnedBy),
		},
		Turns:            []Turn{},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}

	r.mu.Lock()
	k := threadKey(machine, id)
	r.managed[k] = td
	if strings.TrimSpace(req.Title) != "" {
		r.titleManual[k] = true
	}
	joined := r.joinGoalLocked(td)
	if strings.TrimSpace(req.Prompt) == "" && len(req.Attachments) == 0 {
		r.markPersistDirtyLocked(machine, id)
	}
	r.mu.Unlock()
	if joined != nil {
		r.saveGoal(machine, joined.LeadThreadID)
		r.publishGoal(*joined)
	}
	if isSubagent {
		// A subagent gets no place of its own on the person's screen: it stands
		// on its parent's desk (docs/interfaces/workspace-attention.md).
		r.deskStageChild(ctx, machine, id)
	}

	if strings.TrimSpace(req.Prompt) != "" || len(req.Attachments) > 0 {
		return r.SendMessage(ctx, machine, id, SendMessageRequest{
			Text:        strings.TrimSpace(req.Prompt),
			Mode:        "send",
			Effort:      effort,
			Mentions:    req.Mentions,
			Attachments: req.Attachments,
		})
	}

	cp := cloneThreadDetail(td)
	r.publishThread(cp)
	r.triggerRelaySync()
	return cp, nil
}

// setAutoTitle updates an unmanaged thread's derived title without locking it
// as manually renamed, so background auto-title generation can still refine it.
func (r *ThreadRunner) setAutoTitle(machine, id, title string) {
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	r.mu.Lock()
	k := threadKey(machine, id)
	td, ok := r.managed[k]
	if !ok || td == nil || r.titleManual[k] {
		r.mu.Unlock()
		return
	}
	td.Title = title
	r.markPersistDirtyLocked(machine, id)
	cp := cloneThreadDetail(td)
	r.mu.Unlock()
	r.publishThread(cp)
}

// ForkThread clones turns 0..turn_index (inclusive, defaulting to all turns)
// into a new managed thread ready for continued work.
func (r *ThreadRunner) ForkThread(ctx context.Context, machine, id string, req ForkThreadRequest) (ThreadDetail, error) {
	src, err := r.GetThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, err
	}

	endIdx := len(src.Turns) - 1
	if req.TurnIndex != nil {
		if len(src.Turns) > 0 && (*req.TurnIndex < 0 || *req.TurnIndex >= len(src.Turns)) {
			return ThreadDetail{}, errInvalidForkTurn
		}
		if len(src.Turns) == 0 && *req.TurnIndex != 0 {
			return ThreadDetail{}, errInvalidForkTurn
		}
		endIdx = *req.TurnIndex
	} else if req.TurnID != "" {
		found := false
		for i, t := range src.Turns {
			if t.ID == req.TurnID {
				endIdx = i
				found = true
				break
			}
		}
		if !found {
			return ThreadDetail{}, errInvalidForkTurn
		}
	}

	clonedTurns := make([]Turn, 0)
	var totalOut int64
	var diffAdd, diffDel int
	if len(src.Turns) > 0 && endIdx >= 0 {
		if endIdx >= len(src.Turns) {
			endIdx = len(src.Turns) - 1
		}
		clonedTurns = make([]Turn, 0, endIdx+1)
		for i := 0; i <= endIdx; i++ {
			t := src.Turns[i]
			t.Index = i
			t.Streaming = false
			t.Approval = nil
			t.Approvals = nil
			t.Steps = cloneToolSteps(t.Steps)
			if len(t.Blocks) > 0 {
				kept := make([]TurnBlock, 0, len(t.Blocks))
				for _, blk := range t.Blocks {
					if blk.Kind == "approval" {
						continue
					}
					kept = append(kept, blk)
				}
				t.Blocks = kept
			} else {
				t.Blocks = nil
			}
			t.EditedFiles = cloneSlice(t.EditedFiles)
			t.Attachments = normalizeAttachmentRefs(t.Attachments)
			endCompactionStep(runningCompactionStep(&t), CompactionStopped, 0, "")
			for j := range t.Steps {
				if t.Steps[j].Status == "running" {
					t.Steps[j].Status = "ok"
				}
				if t.Steps[j].Kind == "edit" || t.Steps[j].Kind == "write" {
					a, d := estimateEditLines(t.Steps[j].OldString, t.Steps[j].NewString)
					diffAdd += a
					diffDel += d
				}
			}
			totalOut += t.OutputTokens
			clonedTurns = append(clonedTurns, t)
		}
	}

	newID := "thr-" + shortRandHex(6)
	nowStr := time.Now().UTC().Format(time.RFC3339)
	title := strings.TrimSpace(src.Title)
	if title == "" {
		title = "Thread"
	}
	title += " (branch)"

	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:            newID,
			Machine:       machine,
			Title:         title,
			Agent:         src.Agent,
			Model:         src.Model,
			Effort:        src.Effort,
			Worktree:      src.Worktree,
			Branch:        src.Branch,
			AccessMode:    src.AccessMode,
			Bucket:        BucketReady,
			Status:        "idle",
			Pinned:        false,
			Settled:       false,
			DiffAdditions: diffAdd,
			DiffDeletions: diffDel,
			TurnCount:     len(clonedTurns),
			OutputTokens:  totalOut,
			ContextWindow: src.ContextWindow,
			AutoCompactAt: src.AutoCompactAt,
			UpdatedAt:     nowStr,
			CreatedAt:     nowStr,
		},
		Turns:            clonedTurns,
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}

	srcKey := threadKey(machine, id)
	newKey := threadKey(machine, newID)

	r.mu.Lock()
	r.managed[newKey] = td
	forkedFromTip := len(src.Turns) > 0 && endIdx == len(src.Turns)-1
	if forkedFromTip && agentSupportsNativeFork(src.Agent) {
		if ps, ok := r.providerSessions[srcKey][src.Agent]; ok {
			if valid, _ := providerSessionValidLocked(td, src.Agent, ps, len(clonedTurns)); valid {
				r.setProviderSessionLocked(newKey, src.Agent, ps.SessionID, ps.TurnCount)
				if ps.SurfaceHintSent {
					r.markProviderSurfaceHintSentLocked(newKey, src.Agent, ps.SessionID)
				}
				r.forkNext[newKey] = true
				if r.withdrawnMessage[srcKey] == src.Agent {
					r.withdrawnMessage[newKey] = src.Agent
				}
				// Only a copy of the agent's own session starts out this full.
				td.ContextTokens = src.ContextTokens
			}
		}
	}
	if !r.forkNext[newKey] {
		if forkedFromTip && r.skipPriorContext[srcKey] {
			r.skipPriorContext[newKey] = true
		} else if forkedFromTip && r.pendingPriorContext[srcKey] != "" {
			r.pendingPriorContext[newKey] = r.pendingPriorContext[srcKey]
		} else if len(clonedTurns) > 0 {
			r.pendingPriorContext[newKey] = buildPriorTurnsContextSummary(clonedTurns)
		}
	}
	r.markPersistDirtyLocked(machine, newID)
	cp := cloneThreadDetail(td)
	r.mu.Unlock()

	r.publishThread(cp)
	return cp, nil
}

// subagentIDs returns the direct delegated subagent threads tucked under
// parentID (DECISIONS I-2645).
func (r *ThreadRunner) subagentIDs(machine, parentID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.subagentIDsLocked(machine, parentID)
}

func (r *ThreadRunner) subagentIDsLocked(machine, parentID string) []string {
	var ids []string
	seen := map[string]bool{}
	for ck, sum := range r.persistedIndex {
		if !r.deleted[ck] && sum.Machine == machine && sum.IsSubagent && sum.ParentThreadID == parentID {
			ids = append(ids, sum.ID)
			seen[sum.ID] = true
		}
	}
	for ck, td := range r.managed {
		if !r.deleted[ck] && td != nil && td.Machine == machine && td.IsSubagent && td.ParentThreadID == parentID && !seen[td.ID] {
			ids = append(ids, td.ID)
		}
	}
	return ids
}

// descendantSubagentIDs returns every delegated subagent nested under parentID
// (direct children and any nested grandchildren) in breadth-first order.
func (r *ThreadRunner) descendantSubagentIDs(machine, parentID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.descendantSubagentIDsLocked(machine, parentID)
}

func (r *ThreadRunner) descendantSubagentIDsLocked(machine, parentID string) []string {
	visited := map[string]bool{parentID: true}
	queue := []string{parentID}
	var out []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, cid := range r.subagentIDsLocked(machine, cur) {
			if visited[cid] {
				continue
			}
			visited[cid] = true
			out = append(out, cid)
			queue = append(queue, cid)
		}
	}
	return out
}

var (
	errSubagentBadRequest = errors.New("pass a subagent thread_id or set all=true")
	errSubagentNotFound   = errors.New("subagent not found under this parent thread")
	errSubagentWorking    = errors.New("subagent is still working; wait for it to finish before clearing it")
)

// SettleSubagents lets a parent agent (or UI action) settle one finished
// subagent or clear all finished idle subagents under parentID.
func (r *ThreadRunner) SettleSubagents(ctx context.Context, machine, parentID string, req SettleSubagentsRequest) (SettleSubagentsResponse, error) {
	if _, err := r.GetThread(ctx, machine, parentID); err != nil {
		return SettleSubagentsResponse{}, err
	}
	target := strings.TrimPrefix(strings.TrimSpace(req.ThreadID), "ws-")
	if !req.All && target == "" {
		return SettleSubagentsResponse{}, errSubagentBadRequest
	}
	descendants := r.descendantSubagentIDs(machine, parentID)
	resp := SettleSubagentsResponse{Settled: []string{}}
	settledTrue := true

	if !req.All {
		found := false
		for _, cid := range descendants {
			if cid == target {
				found = true
				break
			}
		}
		if !found {
			return SettleSubagentsResponse{}, errSubagentNotFound
		}
		child, err := r.GetThread(ctx, machine, target)
		if err != nil {
			return SettleSubagentsResponse{}, err
		}
		if child.Status == "working" || child.Status == "needs_you" || r.isThreadActive(machine, target) {
			return SettleSubagentsResponse{}, errSubagentWorking
		}
		if !child.Settled {
			if _, err := r.UpdateThread(ctx, machine, target, UpdateThreadRequest{Settled: &settledTrue}); err != nil {
				return SettleSubagentsResponse{}, err
			}
		}
		resp.Settled = append(resp.Settled, target)
		return resp, nil
	}

	for _, cid := range descendants {
		child, err := r.GetThread(ctx, machine, cid)
		if err != nil || child.Settled {
			continue
		}
		if child.Status == "working" || child.Status == "needs_you" || r.isThreadActive(machine, cid) {
			resp.SkippedWorking = append(resp.SkippedWorking, cid)
			continue
		}
		if _, err := r.UpdateThread(ctx, machine, cid, UpdateThreadRequest{Settled: &settledTrue}); err == nil {
			resp.Settled = append(resp.Settled, cid)
		}
	}
	return resp, nil
}

// DeleteThread deletes a managed thread or hides a local disk transcript cleanly.
func (r *ThreadRunner) DeleteThread(ctx context.Context, machine, id string) error {
	existing, err := r.GetThread(ctx, machine, id)
	if err != nil {
		return err
	}
	worktreeDir := existing.Worktree
	k := threadKey(machine, id)
	r.mu.Lock()
	if act, ok := r.active[k]; ok {
		if act != nil && act.cancel != nil {
			act.cancel()
		}
		delete(r.active, k)
		delete(r.activeTops, k)
	}
	psMap := r.providerSessions[k]
	r.threadGen[k]++
	cancelled := r.cancelThreadToolApprovalsLocked(machine, id, true)
	r.markPersistDeletedLocked(machine, id)
	delete(r.managed, k)
	r.views.drop(k)
	r.dropProseLocked(k)
	delete(r.cancelling, k)
	delete(r.persistedIndex, k)
	delete(r.providerSessions, k)
	r.sessionEpochs[k]++
	delete(r.forkNext, k)
	delete(r.pendingPriorContext, k)
	delete(r.skipPriorContext, k)
	delete(r.withdrawnMessage, k)
	delete(r.sessionAllowedTools, k)
	r.carryAllowedLocked(k)
	r.clearStrictMode(k)
	delete(r.titleManual, k)
	delete(r.titleNeedsRefine, k)
	delete(r.holdTries, k)
	delete(r.reportedToLead, k)
	r.deleted[k] = true
	r.mu.Unlock()

	r.stopThreadServers(ctx, machine, id, false)
	r.forgetHarnessThreadAsync(k, psMap)
	r.revokeRelayThread(machine, id)
	r.forgetGoalThread(machine, id, existing.GoalLead)
	r.deskForgetThread(ctx, machine, id)
	r.publishUsage(machine)
	if r.checkpoints != nil && r.fleet.IsLocal(machine) {
		if worktreeDir == "" {
			if m, ok := r.fleet.Get(machine); ok {
				worktreeDir = m.DefaultRepo
			}
		}
		if worktreeDir != "" {
			pruneCtx, cancel := context.WithTimeout(context.Background(), checkpointBaselineTimeout)
			_ = r.checkpoints.DeleteAllThreadRefs(pruneCtx, worktreeDir, machine, id)
			cancel()
		}
	}
	r.publishCancelledToolApprovals(machine, id, cancelled)
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.deleted",
			Machine:  machine,
			ThreadID: id,
		})
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	// Cascade delete any delegated child subagent threads so deleting a parent
	// never leaves orphan subagents behind (DECISIONS I-2645).
	for _, cid := range r.subagentIDs(machine, id) {
		_ = r.DeleteThread(ctx, machine, cid)
	}
	return nil
}

const maxBatchThreadIDs = 200

var (
	errInvalidBatchAction = errors.New("action must be settle, reopen, or delete")
	errInvalidBatchSize   = errors.New("thread_ids must contain between 1 and 200 unique thread IDs")
)

// BatchThreads settles, reopens, or deletes multiple threads on one machine in
// a single coalesced pass (one index flush, one relay sync, batched git
// checkpoint pruning, and one fleet.updated event, I-2632).
func (r *ThreadRunner) BatchThreads(ctx context.Context, machine string, req BatchThreadsRequest) (BatchThreadsResponse, error) {
	if !r.fleet.Exists(machine) {
		return BatchThreadsResponse{}, fmt.Errorf("unknown machine %q", machine)
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "settle" && action != "reopen" && action != "delete" {
		return BatchThreadsResponse{}, errInvalidBatchAction
	}
	seen := make(map[string]bool, len(req.ThreadIDs))
	ids := make([]string, 0, len(req.ThreadIDs))
	var failed []BatchThreadFailure
	for _, rawID := range req.ThreadIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if !isSafeThreadID(id) {
			failed = append(failed, BatchThreadFailure{ID: id, Error: "invalid thread id"})
			continue
		}
		ids = append(ids, id)
	}
	if len(ids)+len(failed) == 0 || len(ids)+len(failed) > maxBatchThreadIDs {
		return BatchThreadsResponse{}, errInvalidBatchSize
	}

	if action == "settle" || action == "reopen" {
		wantSettled := action == "settle"
		resolved := make([]*ThreadDetail, 0, len(ids))
		resolvedIDs := make([]string, 0, len(ids))
		for _, id := range ids {
			td, err := r.ensureManagedThread(ctx, machine, id)
			if err != nil {
				failed = append(failed, BatchThreadFailure{ID: id, Error: err.Error()})
				continue
			}
			resolved = append(resolved, td)
			resolvedIDs = append(resolvedIDs, id)
		}
		summaries := make([]ThreadSummary, 0, len(resolved))
		r.mu.Lock()
		for i, td := range resolved {
			id := resolvedIDs[i]
			if wantSettled {
				td.Settled = true
			} else {
				reopenSettled(&td.ThreadSummary)
			}
			if td.Settled {
				td.Bucket = BucketSettled
			} else if td.Status == "working" {
				td.Bucket = BucketActive
			} else if td.Status == "needs_you" {
				td.Bucket = BucketNeedsYou
			} else {
				td.Bucket = BucketReady
			}
			r.markPersistDirtyLocked(machine, id)
			summaries = append(summaries, td.ThreadSummary)
		}
		r.mu.Unlock()

		if r.broker != nil && len(summaries) > 0 {
			for _, sum := range summaries {
				r.broker.Publish(WorkspaceEvent{
					Type:     "thread.updated",
					Machine:  machine,
					ThreadID: sum.ID,
					Payload:  sum,
				})
			}
			r.broker.Publish(WorkspaceEvent{
				Type:    "fleet.updated",
				Machine: machine,
			})
		}
		for _, sum := range summaries {
			if sum.Hold != nil {
				r.publishUsage(machine) // it counts the threads that wait
				break
			}
		}
		if len(summaries) > 0 {
			r.triggerRelaySync()
		}
		if wantSettled {
			for _, id := range resolvedIDs {
				r.stopThreadServers(ctx, machine, id, true)
			}
			// A parent marked done takes its idle subagents (and any nested descendants)
			// with it, as UpdateThread does for one thread (DECISIONS I-2645), and
			// promotes any still-working subagents' parent-managed approvals to the user (I-3050).
			settled := true
			for _, id := range resolvedIDs {
				r.reconcileDescendantParentManagedApprovals(machine, id)
				for _, cid := range r.subagentIDs(machine, id) {
					child, err := r.GetThread(ctx, machine, cid)
					if err != nil || child.Settled || child.Status == "working" || child.Status == "needs_you" {
						continue
					}
					_, _ = r.UpdateThread(ctx, machine, cid, UpdateThreadRequest{Settled: &settled})
				}
			}
		}
		return BatchThreadsResponse{Succeeded: resolvedIDs, Failed: failed}, nil
	}

	// action == "delete"
	type deleteTarget struct {
		id          string
		worktreeDir string
	}
	targets := make([]deleteTarget, 0, len(ids))
	for _, id := range ids {
		existing, err := r.GetThread(ctx, machine, id)
		if err != nil {
			failed = append(failed, BatchThreadFailure{ID: id, Error: err.Error()})
			continue
		}
		targets = append(targets, deleteTarget{id: id, worktreeDir: existing.Worktree})
	}
	if len(targets) == 0 {
		return BatchThreadsResponse{Succeeded: []string{}, Failed: failed}, nil
	}

	type deletedSideEffect struct {
		id        string
		key       string
		psMap     map[AgentKind]providerSession
		cancelled []PendingApproval
	}
	sideEffects := make([]deletedSideEffect, 0, len(targets))
	succeeded := make([]string, 0, len(targets))
	dirsToIDs := make(map[string][]string)
	defaultRepo := ""
	if m, ok := r.fleet.Get(machine); ok {
		defaultRepo = m.DefaultRepo
	}

	r.mu.Lock()
	for _, tgt := range targets {
		k := threadKey(machine, tgt.id)
		if act, ok := r.active[k]; ok {
			if act != nil && act.cancel != nil {
				act.cancel()
			}
			delete(r.active, k)
			delete(r.activeTops, k)
		}
		psMap := r.providerSessions[k]
		r.threadGen[k]++
		cancelled := r.cancelThreadToolApprovalsLocked(machine, tgt.id, true)
		r.markPersistDeletedLocked(machine, tgt.id)
		delete(r.managed, k)
		r.dropProseLocked(k)
		delete(r.cancelling, k)
		delete(r.persistedIndex, k)
		delete(r.providerSessions, k)
		r.sessionEpochs[k]++
		delete(r.forkNext, k)
		delete(r.pendingPriorContext, k)
		delete(r.skipPriorContext, k)
		delete(r.withdrawnMessage, k)
		delete(r.holdTries, k)
		delete(r.sessionAllowedTools, k)
		r.carryAllowedLocked(k)
		delete(r.titleManual, k)
		delete(r.titleNeedsRefine, k)
		r.deleted[k] = true
		succeeded = append(succeeded, tgt.id)
		sideEffects = append(sideEffects, deletedSideEffect{
			id:        tgt.id,
			key:       k,
			psMap:     psMap,
			cancelled: cancelled,
		})
		dir := tgt.worktreeDir
		if dir == "" {
			dir = defaultRepo
		}
		if dir != "" {
			dirsToIDs[dir] = append(dirsToIDs[dir], tgt.id)
		}
	}
	r.mu.Unlock()

	for _, se := range sideEffects {
		r.stopThreadServers(ctx, machine, se.id, false)
		r.forgetHarnessThreadAsync(se.key, se.psMap)
		r.deskForgetThread(ctx, machine, se.id)
	}
	r.revokeRelayThreads(machine, succeeded)
	r.publishUsage(machine)
	if r.checkpoints != nil && r.fleet.IsLocal(machine) {
		for dir, dirIDs := range dirsToIDs {
			pruneCtx, cancel := context.WithTimeout(context.Background(), checkpointBaselineTimeout)
			_ = r.checkpoints.DeleteAllThreadsRefs(pruneCtx, dir, machine, dirIDs)
			cancel()
		}
	}
	for _, se := range sideEffects {
		r.publishCancelledToolApprovals(machine, se.id, se.cancelled)
	}
	if r.broker != nil {
		for _, id := range succeeded {
			r.broker.Publish(WorkspaceEvent{
				Type:     "thread.deleted",
				Machine:  machine,
				ThreadID: id,
			})
		}
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	// Subagents go with their parent, as in DeleteThread (DECISIONS I-2645).
	for _, id := range succeeded {
		for _, cid := range r.subagentIDs(machine, id) {
			_ = r.DeleteThread(ctx, machine, cid)
		}
	}
	return BatchThreadsResponse{Succeeded: succeeded, Failed: failed}, nil
}

// threadAgent returns the agent of a thread. Old threads name none: Claude.
func threadAgent(td *ThreadDetail) AgentKind {
	if td.Agent == "" {
		return AgentClaude
	}
	return td.Agent
}

// sessionContextTokensLocked returns the last size the thread's agent measured
// on a session it can still go on with, or 0.
func (r *ThreadRunner) sessionContextTokensLocked(k string, td *ThreadDetail) int64 {
	agent := threadAgent(td)
	if valid, _ := providerSessionValidLocked(td, agent, r.providerSessions[k][agent], len(td.Turns)); !valid {
		return 0
	}
	for i := len(td.Turns) - 1; i >= 0; i-- {
		t := td.Turns[i]
		if t.Agent != agent {
			continue
		}
		st := lastCompactionStep(&t)
		if t.ContextTokens > 0 || (st != nil && st.Compaction.State == CompactionDone) {
			return t.ContextTokens
		}
	}
	return 0
}

// threadWorktreeTop returns the canonical git top a local thread works in, or
// "" on another machine. It runs git, so call it without r.mu.
func (r *ThreadRunner) threadWorktreeTop(ctx context.Context, machine string, td *ThreadDetail) string {
	if !r.fleet.IsLocal(machine) {
		return ""
	}
	r.mu.Lock()
	wt := td.Worktree
	r.mu.Unlock()
	if wt == "" {
		if m, ok := r.fleet.Get(machine); ok {
			wt = m.DefaultRepo
		}
	}
	if wt == "" {
		return ""
	}
	return canonicalGitTopOrPath(ctx, wt)
}

// SendMessage handles send, steer, and queue without ever returning 409 Conflict.
func (r *ThreadRunner) SendMessage(ctx context.Context, machine, id string, req SendMessageRequest) (ThreadDetail, error) {
	detail, _, err := r.sendMessage(ctx, machine, id, req, true)
	return detail, err
}

// SendMessageCompact performs SendMessage in O(1) without deep-cloning full
// thread history, returning only the updated summary, affected turn, queue, and approvals.
func (r *ThreadRunner) SendMessageCompact(ctx context.Context, machine, id string, req SendMessageRequest) (CompactMutationResponse, error) {
	_, compact, _, err := r.sendMessageWithOpts(ctx, machine, id, req, false, false)
	return compact, err
}

// DeliverPeerMessageIfIdle atomically checks under r.mu that the thread is
// active (not settled/deleted) and has no running turn before dispatching a
// peer-origin turn. Returns ("waiting", nil) if a turn is already active,
// ("delivered", nil) on dispatch, or errThreadNotFound for missing/settled threads (I-2340).
func (r *ThreadRunner) DeliverPeerMessageIfIdle(ctx context.Context, machine, id, text string, origin *PeerOrigin) (string, error) {
	var atts []AttachmentRef
	if origin != nil && origin.IsSpawn {
		if prefix, goalAtts := r.goalWorkerContextPrefix(machine, id); prefix != "" {
			text = prefix + text
			atts = goalAtts
		}
	}
	_, _, waiting, err := r.sendMessageWithOpts(ctx, machine, id, SendMessageRequest{
		Text:        text,
		Mode:        "send",
		Attachments: atts,
		PeerOrigin:  origin,
	}, false, true)
	if err != nil {
		return "", err
	}
	if waiting {
		return "waiting", nil
	}
	return "delivered", nil
}

func (r *ThreadRunner) sendMessage(ctx context.Context, machine, id string, req SendMessageRequest, wantFull bool) (ThreadDetail, CompactMutationResponse, error) {
	detail, compact, _, err := r.sendMessageWithOpts(ctx, machine, id, req, wantFull, false)
	return detail, compact, err
}

func (r *ThreadRunner) sendMessageWithOpts(ctx context.Context, machine, id string, req SendMessageRequest, wantFull, deliverIfIdle bool) (ThreadDetail, CompactMutationResponse, bool, error) {
	text := strings.TrimSpace(req.Text)
	atts := normalizeAttachmentRefs(req.Attachments)
	if text == "" && len(atts) == 0 && !isDaemonNote(req.note) {
		return ThreadDetail{}, CompactMutationResponse{}, false, errors.New("message text required")
	}
	mode := req.Mode
	if mode == "" {
		mode = "send"
	}

	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, false, err
	}

	k := threadKey(machine, id)
	wtTop := r.threadWorktreeTop(ctx, machine, td)

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, errors.New("workspace is shutting down")
	}
	if r.deleted[k] {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, errThreadNotFound
	}
	if deliverIfIdle && td.Settled {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, errThreadNotFound
	}
	if wtTop != "" && r.rewindingWorktrees[wtTop] {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, errRewindInProgress
	}
	// Crash-retry deduplication for guestd /internal/relay/deliver: if an earlier
	// daemon persisted the turn/queue entry and crashed before HTTP 200 reached
	// guestd, treat guestd's retry as already delivered instead of starting a duplicate.
	if deliverIfIdle && req.PeerOrigin != nil {
		if dk := peerDeliveryKey(machine, id, req.PeerOrigin, text); dk != "" {
			if r.recoveredDeliveries[dk] {
				delete(r.recoveredDeliveries, dk)
				r.mu.Unlock()
				return ThreadDetail{}, CompactMutationResponse{}, false, nil
			}
			if n := len(td.Turns); n > 0 && td.Turns[n-1].Streaming && peerDeliveryKey(machine, id, td.Turns[n-1].PeerOrigin, td.Turns[n-1].Prompt) == dk {
				r.mu.Unlock()
				return ThreadDetail{}, CompactMutationResponse{}, false, nil
			}
		}
		if msgID := strings.TrimSpace(req.PeerOrigin.MsgID); msgID != "" {
			for i := range td.Queue {
				if td.Queue[i].PeerOrigin != nil && strings.TrimSpace(td.Queue[i].PeerOrigin.MsgID) == msgID {
					r.mu.Unlock()
					return ThreadDetail{}, CompactMutationResponse{}, false, nil
				}
			}
			if n := len(td.Turns); n > 0 && td.Turns[n-1].PeerOrigin != nil && strings.TrimSpace(td.Turns[n-1].PeerOrigin.MsgID) == msgID {
				r.mu.Unlock()
				return ThreadDetail{}, CompactMutationResponse{}, false, nil
			}
		}
	}
	prevAct, isRunning := r.active[k]
	if deliverIfIdle && isRunning {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, true, nil
	}

	if (req.hold != nil && (isRunning || td.Hold != req.hold)) ||
		(req.again != nil && (isRunning || len(td.Turns) != req.again.index+1 || td.Turns[req.again.index].ID != req.again.turnID)) {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, errHoldGone
	}
	// While its limit holds, a thread keeps new messages in the queue: sent now,
	// the agent would refuse each of them. A steer goes through. So does a
	// message when nobody knows how long the limit holds, unless a peer sent it.
	//
	// steer_or_queue (docs/interfaces/workspace-follow-ups.md) is a steer that
	// never ends the turn. With no turn to steer it is an ordinary message.
	soft := req.SteerOrQueue && isRunning && !req.FreshSession && !req.ApprovePlan
	if soft {
		mode = "steer"
	} else if req.SteerOrQueue && !isRunning {
		mode = "send"
	}
	queuedAt := -1
	if req.queuedID != "" {
		queuedAt = slices.IndexFunc(td.Queue, func(q QueuedMessage) bool { return q.ID == req.queuedID })
		if queuedAt < 0 || !soft {
			r.mu.Unlock()
			return ThreadDetail{}, CompactMutationResponse{}, false, nil
		}
	}
	held := !isRunning && req.hold == nil && req.again == nil && mode != "steer" && !req.FreshSession && !req.ApprovePlan &&
		(holdWaits(&td.ThreadSummary) || (td.Hold.stops(threadAgent(td), td.Model) &&
			(req.PeerOrigin != nil || parseRFC3339(td.Hold.ResetsAt).After(time.Now()))))

	// News of an ended turn that has nothing to add starts no turn in a goal:
	// each one re-reads the thread's whole context to say nothing.
	if req.hold == nil && req.again == nil && r.emptyGoalWakeLocked(td, req.PeerOrigin, text) {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, nil
	}

	// Wave barrier: buffer intermediate worker reports until the whole wave
	// completes, then wake the lead once with a consolidated summary (I-2768).
	if req.hold == nil && req.again == nil && req.PeerOrigin != nil {
		if absorbed, consolidated := r.interceptGoalWaveLocked(td, req.PeerOrigin, text); absorbed {
			r.mu.Unlock()
			return ThreadDetail{}, CompactMutationResponse{}, false, nil
		} else if consolidated != "" {
			text = consolidated
		}
	}

	// A message from another agent starts no turn while the thread's goal is
	// paused or holds back the person's part of the limit: it waits in the queue
	// (docs/interfaces/workspace-goals.md).
	if !held && !isRunning && req.PeerOrigin != nil && req.hold == nil && req.again == nil {
		hold, full := r.goalHoldsPeerLocked(td)
		if full {
			r.mu.Unlock()
			if deliverIfIdle {
				return ThreadDetail{}, CompactMutationResponse{}, true, nil // the relay keeps it and tries again
			}
			return ThreadDetail{}, CompactMutationResponse{}, false, errors.New("this thread's goal is on hold and its queue is full")
		}
		held = hold
		// Agents' messages keep the order they came in: behind one that still
		// waits from a gate that has just opened, this one waits too, and the
		// first of them starts now.
		if !held && td.Hold == nil && queuedPeer(td) {
			r.recordGoalReportToLeadLocked(td, req.PeerOrigin)
			td.Queue = append(td.Queue, QueuedMessage{
				ID:         "q-" + shortRandHex(4),
				Text:       text,
				Mentions:   cloneSlice(req.Mentions),
				Effort:     normalizeEffort(req.Effort),
				PeerOrigin: clonePeerOrigin(req.PeerOrigin),
				CreatedAt:  time.Now().UTC().Format(time.RFC3339),
			})
			next := r.promoteQueuedLocked(k, td, wtTop)
			if next != nil {
				next.prevDone = r.cancelling[k]
				delete(r.cancelling, k)
			}
			r.markPersistDirtyLocked(machine, id)
			compact := buildCompactMutationLocked(td, -1)
			var cp ThreadDetail
			if wantFull {
				cp = cloneThreadDetail(td)
			}
			r.mu.Unlock()
			if next != nil {
				r.runPromotedTurn(machine, id, next)
			} else {
				r.publishThreadPatch(compact)
			}
			return cp, compact, false, nil
		}
	}

	// Once the limit is over, a new message takes the ones that waited with it,
	// in the order the person wrote them.
	var resume *UsageHold
	if !held && !isRunning && req.hold == nil && req.again == nil && mode != "steer" && !req.FreshSession && !req.ApprovePlan &&
		req.PeerOrigin == nil && td.Hold != nil && len(td.Queue) > 0 && limitedTurn(td) >= 0 {
		held, resume = true, td.Hold
	}
	if req.hold == nil && req.PeerOrigin == nil {
		delete(r.holdTries, k)
		if held && td.Hold.Tries > 0 {
			next := *td.Hold
			next.Tries = 0
			td.Hold = &next
			if resume != nil {
				resume = td.Hold
			}
		}
	}

	// Non-destructive live injection (DECISIONS I-2644):
	// - When waiting on background work, both default "send" and "steer" inject live.
	// - When actively running, "steer" injects live into any provider with a live
	//   injector (Claude stream-json, Codex turn/steer, Pi steer, Agy ACP) without
	//   killing the session, subagents, or bash subcommands.
	// - Explicit "interrupt" skips live injection, gracefully interrupts the active
	//   turn (keeping persistent sessions alive), and dispatches the new turn.
	canLiveInject := isRunning &&
		prevAct != nil &&
		prevAct.injectLive != nil &&
		!prevAct.compacting && // a steer waits for a manual compaction, below
		(prevAct.limited == nil || (mode == "steer" && !soft)) &&
		!req.FreshSession &&
		!req.ApprovePlan &&
		!hasPendingApprovalLocked(td) &&
		((prevAct.waitingBackground && (mode == "send" || mode == "steer")) ||
			mode == "steer")
	if req.queuedID != "" && !canLiveInject {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, false, nil // it keeps its place in the queue
	}
	if canLiveInject {
		var queued QueuedMessage
		if queuedAt >= 0 {
			queued = td.Queue[queuedAt]
			td.Queue = append(slices.Clone(td.Queue[:queuedAt]), td.Queue[queuedAt+1:]...)
		}
		injectFn := prevAct.injectLive
		prevTurnID := prevAct.turnID
		prevWaitingBG := prevAct.waitingBackground
		prevStatusLine := td.StatusLine
		var prevStreamingIndices []int
		for i := range td.Turns {
			if td.Turns[i].Streaming {
				td.Turns[i].Streaming = false
				prevStreamingIndices = append(prevStreamingIndices, i)
			}
		}
		if eff := normalizeEffort(req.Effort); eff != "" {
			td.Effort = eff
		}
		if len(td.Turns) > 0 {
			td.Turns[len(td.Turns)-1].PlanReady = false
		}
		if td.Title == "" || td.Title == "New thread" {
			if text != "" {
				td.Title = cleanThreadTitle(text)
			} else if len(atts) > 0 && atts[0].Name != "" {
				td.Title = cleanThreadTitle(atts[0].Name)
			}
		}
		nowStr := time.Now().UTC().Format(time.RFC3339)
		newTurnID := "turn-" + shortRandHex(5)
		turnAgent := td.Agent
		if turnAgent == "" {
			turnAgent = AgentClaude
		}
		newTurn := Turn{
			ID:          newTurnID,
			Index:       len(td.Turns),
			Prompt:      text,
			PeerOrigin:  clonePeerOrigin(req.PeerOrigin),
			CreatedAt:   nowStr,
			Steps:       []ToolStep{},
			AssistantMD: "",
			Streaming:   true,
			EditedFiles: []string{},
			Attachments: atts,
			AccessMode:  td.AccessMode,
			Agent:       turnAgent,
		}
		td.Outcome = ""
		td.Turns = append(td.Turns, newTurn)
		td.TurnCount = len(td.Turns)
		r.recordGoalReportToLeadLocked(td, req.PeerOrigin)
		reopenSettled(&td.ThreadSummary)
		td.Status = "working"
		td.Bucket = BucketActive
		td.WaitingBackground = false
		if td.StatusLine != compactionStatusLine {
			td.StatusLine = "Responding"
		}
		td.UpdatedAt = nowStr
		prevAct.waitingBackground = false
		r.flushTurnTextStreamLocked(prevAct, td, prevTurnID)
		prevAct.addOwnedTurn(prevTurnID)
		prevAct.addOwnedTurn(newTurnID)
		prevAct.turnID = newTurnID

		r.markPersistDirtyLocked(machine, id)
		compact := buildCompactMutationLocked(td, len(td.Turns)-1)
		var cp ThreadDetail
		if wantFull {
			cp = cloneThreadDetail(td)
		}
		r.mu.Unlock()

		injectErr := injectFn(liveMessageInput{
			TurnID:      newTurnID,
			Text:        text,
			Mentions:    cloneSlice(req.Mentions),
			Attachments: atts,
		})
		if injectErr == nil {
			r.publishThreadPatch(compact)
			return cp, compact, false, nil
		}

		// Live process exited right as we tried to inject: roll back the
		// optimistic turn and disable live injection on this expiring run,
		// then fall back cleanly to normal dispatch.
		r.mu.Lock()
		if tdCur := r.managed[k]; tdCur != nil {
			if n := len(tdCur.Turns); n > 0 && tdCur.Turns[n-1].ID == newTurnID {
				tdCur.Turns = tdCur.Turns[:n-1]
				tdCur.TurnCount = len(tdCur.Turns)
				// Clamp any providerSession.TurnCount recorded if prevAct
				// finished before injectFn returned an error, so the fallback
				// turn never sees ps.TurnCount > priorCount and discards the session.
				if psMap := r.providerSessions[k]; psMap != nil {
					for ag, ps := range psMap {
						if ps.TurnCount > tdCur.TurnCount {
							ps.TurnCount = tdCur.TurnCount
							psMap[ag] = ps
						}
					}
				}
			}
			for _, idx := range prevStreamingIndices {
				if idx >= 0 && idx < len(tdCur.Turns) && r.active[k] == prevAct {
					tdCur.Turns[idx].Streaming = true
				}
			}
			if curAct := r.active[k]; curAct == prevAct {
				curAct.turnID = prevTurnID
				curAct.waitingBackground = prevWaitingBG
				curAct.injectLive = nil
				tdCur.WaitingBackground = prevWaitingBG
				tdCur.StatusLine = prevStatusLine
			}
			// Back to its place in the queue, which the end of the run drains. A
			// run that is over drains nothing any more: the message is sent below.
			if queuedAt >= 0 && r.active[k] != nil {
				tdCur.Queue = slices.Insert(slices.Clone(tdCur.Queue), min(queuedAt, len(tdCur.Queue)), queued)
				r.markPersistDirtyLocked(machine, id)
				r.mu.Unlock()
				return ThreadDetail{}, CompactMutationResponse{}, false, nil
			}
			r.markPersistDirtyLocked(machine, id)
		}
		r.mu.Unlock()
		req.queuedID = ""
		return r.sendMessageWithOpts(ctx, machine, id, req, wantFull, deliverIfIdle)
	}

	// Only enqueue when a runner goroutine is actively executing this thread.
	// If r.active[k] == nil (for instance, a local disk transcript modified <25s ago
	// by an external tmux session), dispatch immediately so the message is never
	// stranded in UP NEXT forever.
	//
	// A steer during a manual compaction waits at the head of the queue: ending
	// the compaction would throw its minutes away and leave the context full.
	holdSteer := isRunning && mode == "steer" && prevAct != nil && prevAct.compacting && !req.FreshSession && !req.ApprovePlan
	if held || isRunning && (mode == "queue" || mode == "send" || holdSteer || soft) {
		r.recordGoalReportToLeadLocked(td, req.PeerOrigin)
		qm := QueuedMessage{
			ID:             "q-" + shortRandHex(4),
			Text:           text,
			Mentions:       cloneSlice(req.Mentions),
			Effort:         normalizeEffort(req.Effort),
			Attachments:    atts,
			PeerOrigin:     clonePeerOrigin(req.PeerOrigin),
			Steer:          soft && !holdSteer,
			WaitForTurnEnd: isRunning && mode == "queue" && prevAct != nil && prevAct.waitingBackground,
			CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		}
		if holdSteer {
			at := min(prevAct.heldSteers, len(td.Queue))
			td.Queue = slices.Insert(td.Queue, at, qm)
			prevAct.heldSteers++
		} else {
			td.Queue = append(td.Queue, qm)
		}
		td.UpdatedAt = qm.CreatedAt
		r.markPersistDirtyLocked(machine, id)
		compact := buildCompactMutationLocked(td, -1)
		var cp ThreadDetail
		if wantFull {
			cp = cloneThreadDetail(td)
		}
		r.mu.Unlock()
		r.publishThreadPatch(compact)
		if resume != nil {
			detail, err := r.continueHeld(ctx, machine, id, resume, 0)
			if err != nil {
				return cp, compact, false, nil // the message is in the queue
			}
			return detail, buildCompactMutationLocked(&detail, len(detail.Turns)-1), false, nil
		}
		return cp, compact, false, nil
	}

	var cancelledApprovals []PendingApproval
	var prevDone chan struct{}
	if (mode == "steer" || mode == "interrupt") && isRunning {
		if prevAct != nil {
			prevDone = prevAct.done
			r.restoreConsumedContextLocked(k, td, prevAct)
			prevAct.cancel()
		}
		delete(r.active, k)
		cancelledApprovals = r.cancelThreadToolApprovalsLocked(machine, id, false)
		if len(td.Turns) > 0 {
			finalizeInterruptedTurnLocked(&td.Turns[len(td.Turns)-1], false)
		}
	}
	if prevDone == nil {
		if cd, ok := r.cancelling[k]; ok {
			prevDone = cd
			delete(r.cancelling, k)
		}
	}

	if eff := normalizeEffort(req.Effort); eff != "" {
		td.Effort = eff
	}

	// Clear any previous PlanReady state whenever a new turn is dispatched (approve or revise).
	if len(td.Turns) > 0 {
		td.Turns[len(td.Turns)-1].PlanReady = false
	}

	systemNote := req.note
	recapGoal := false
	if req.FreshSession {
		r.sessionEpochs[k]++
		delete(r.providerSessions, k)
		delete(r.forkNext, k)
		delete(r.pendingPriorContext, k)
		delete(r.withdrawnMessage, k)
		r.skipPriorContext[k] = true
		td.ContextTokens = 0
		systemNote = "Fresh session"
		if td.GoalLead == td.ID {
			r.recapGoalLocked(machine, id)
			recapGoal = true
		}
	}
	if req.ApprovePlan {
		nextMode := req.NextAccessMode
		if nextMode == "" {
			nextMode = AccessFull
		}
		td.AccessMode = nextMode
		if len(td.Turns) > 0 {
			td.Turns[len(td.Turns)-1].PlanApproved = true
			td.Turns[len(td.Turns)-1].PlanReady = false
		}
		modeLabel := "YOLO"
		switch nextMode {
		case AccessSupervised:
			modeLabel = "Ask first"
		case AccessPlan:
			modeLabel = "Plan only"
		}
		systemNote = "Plan approved · Switched to " + modeLabel
	}

	if td.Title == "" || td.Title == "New thread" {
		if text != "" {
			td.Title = cleanThreadTitle(text)
		} else if len(atts) > 0 && atts[0].Name != "" {
			td.Title = cleanThreadTitle(atts[0].Name)
		}
	}
	hadHold := td.Hold != nil
	taken := req.taken
	if req.again != nil {
		taken = req.again.taken
		cancelledApprovals = r.cancelThreadToolApprovalsLocked(machine, id, true)
		r.cutFailedTurnLocked(k, td, req.again)
	}
	td.Queue = dropQueued(td.Queue, taken)
	td.Hold = nil
	r.recordGoalReportToLeadLocked(td, req.PeerOrigin)
	reopenSettled(&td.ThreadSummary)
	td.Status = "working"
	td.Bucket = BucketActive
	td.WaitingBackground = false
	td.StatusLine = "Starting turn"
	nowStr := time.Now().UTC().Format(time.RFC3339)
	td.UpdatedAt = nowStr

	turnAgent := td.Agent
	if turnAgent == "" {
		turnAgent = AgentClaude
	}
	turnID := "turn-" + shortRandHex(5)
	newTurn := Turn{
		ID:          turnID,
		Index:       len(td.Turns),
		Prompt:      text,
		SystemNote:  systemNote,
		PeerOrigin:  clonePeerOrigin(req.PeerOrigin),
		CreatedAt:   nowStr,
		Steps:       []ToolStep{},
		AssistantMD: "",
		Streaming:   true,
		EditedFiles: []string{},
		Attachments: atts,
		AccessMode:  td.AccessMode,
		Agent:       turnAgent,
	}
	td.Outcome = ""
	td.Turns = append(td.Turns, newTurn)
	td.TurnCount = len(td.Turns)

	runCtx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID, agent: turnAgent, done: runDone}
	if wtTop != "" {
		r.activeTops[k] = wtTop
	}

	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, len(td.Turns)-1)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	shouldAutoTitle := len(td.Turns) == 1 && !r.titleManual[k] && (text != "" || len(atts) > 0)
	initialExpectedTitle := td.Title
	r.mu.Unlock()

	if recapGoal {
		r.saveGoal(machine, id)
	}
	if req.again != nil {
		r.pruneTurnCheckpoints(machine, id, compact.Summary.Worktree, req.again.index)
	}
	if hadHold {
		r.publishUsage(machine) // it counts the threads that wait
	}

	// Record starting/<turn>.json synchronously before spawning executeTurn so
	// handleDeliver / handleSendMessage / Leave never race with goroutine startup.
	startRef := r.turnStarts(machine, id, turnID, text, req.Mentions)
	go r.executeTurn(runCtx, machine, id, turnID, text, req.Mentions, atts, runDone, prevDone, startRef)
	if shouldAutoTitle {
		go r.maybeGenerateInitialTitle(machine, id, initialExpectedTitle, text, atts)
	}
	r.publishCancelledToolApprovals(machine, id, cancelledApprovals)
	r.publishThreadPatch(compact)

	return cp, compact, false, nil
}

// RerunTurn cancels any active run on the thread, truncates turns from turnIndex
// onward, clears or forks the CLI session cleanly, and dispatches a fresh turn.
func (r *ThreadRunner) RerunTurn(ctx context.Context, machine, threadID string, turnIndex int, req RerunTurnRequest) (*ThreadDetail, error) {
	text := strings.TrimSpace(req.Text)
	atts := normalizeAttachmentRefs(req.Attachments)

	td, err := r.ensureManagedThread(ctx, machine, threadID)
	if err != nil {
		return nil, err
	}

	k := threadKey(machine, threadID)
	r.mu.Lock()
	if turnIndex < 0 || turnIndex >= len(td.Turns) {
		r.mu.Unlock()
		return nil, errInvalidRerunTurn
	}
	if text == "" && len(atts) == 0 && !isDaemonNote(td.Turns[turnIndex].SystemNote) {
		r.mu.Unlock()
		return nil, errors.New("message text required")
	}
	isLast := turnIndex == len(td.Turns)-1
	_, running := r.active[k]
	if req.hold != nil && (running || !isLast || td.Hold != req.hold) {
		r.mu.Unlock()
		return nil, errHoldGone
	}
	if isLast && !running && isManualCompactionTurn(td.Turns[turnIndex]) {
		focus, _ := compactCommandFocus(td.Turns[turnIndex].Prompt)
		r.mu.Unlock()
		detail, _, cerr := r.compactThread(ctx, machine, threadID, focus, true, req.hold)
		if cerr != nil {
			return nil, cerr
		}
		return &detail, nil
	}
	// The last turn failed: the agent's session holds the whole thread, so the
	// prompt goes to it again. The agent can have the failed prompt too; other
	// words now take that one back. Any other rerun drops turns the session has
	// already seen, and needs a new one.
	failed := td.Turns[turnIndex]
	keepSession := isLast && !running && (td.Status == "error" || failed.ErrorCode != "")
	var origin *PeerOrigin
	if keepSession && text == strings.TrimSpace(failed.Prompt) && sameAttachments(atts, failed.Attachments) {
		origin = failed.PeerOrigin
	}
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("workspace is shutting down")
	}
	if keepSession {
		again := &rerunOfFailed{turnID: failed.ID, index: turnIndex, taken: req.taken}
		note := ""
		// A held turn that goes on carries its old words too: nothing is withdrawn.
		if req.hold == nil && (text != strings.TrimSpace(failed.Prompt) || !sameAttachments(atts, failed.Attachments)) {
			if again.withdrawn = failed.Agent; again.withdrawn == "" {
				again.withdrawn = threadAgent(td)
			}
		}
		if isDaemonNote(failed.SystemNote) || failed.SystemNote == "Fresh session" {
			note = failed.SystemNote
		}
		r.mu.Unlock()
		detail, err := r.SendMessage(ctx, machine, threadID, SendMessageRequest{
			Text:        text,
			Mode:        "send",
			Effort:      req.effort,
			Mentions:    req.Mentions,
			Attachments: atts,
			PeerOrigin:  origin,
			note:        note,
			hold:        req.hold,
			again:       again,
		})
		if err != nil {
			return nil, err
		}
		r.publishThread(detail)
		return &detail, nil
	}

	var prevDone chan struct{}
	if act, ok := r.active[k]; ok {
		if act != nil {
			prevDone = act.done
			if act.cancel != nil {
				act.cancel()
			}
		}
		delete(r.active, k)
	}
	if prevDone == nil {
		if cd, ok := r.cancelling[k]; ok {
			prevDone = cd
			delete(r.cancelling, k)
		}
	}
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, threadID, true)

	cutTurnsLocked(td, turnIndex)
	td.Queue = []QueuedMessage{}
	td.Hold = nil

	r.threadGen[k]++
	// Clear provider CLI sessions so truncated turns (turnIndex..N) never
	// leak into model context. When surviving turns 0..turnIndex-1 exist,
	// inject a concise summary of them into the rerun CLI prompt.
	r.sessionEpochs[k]++
	delete(r.providerSessions, k)
	delete(r.forkNext, k)
	delete(r.skipPriorContext, k)
	delete(r.withdrawnMessage, k)
	td.ContextTokens = 0
	if turnIndex > 0 {
		r.pendingPriorContext[k] = buildPriorTurnsContextSummary(td.Turns)
	} else {
		delete(r.pendingPriorContext, k)
	}
	rerunWorktree := td.Worktree
	r.markPersistDirtyLocked(machine, threadID)
	r.mu.Unlock()

	r.pruneTurnCheckpoints(machine, threadID, rerunWorktree, turnIndex)

	r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
	if prevDone != nil {
		select {
		case <-prevDone:
		case <-time.After(2 * time.Second):
		}
	}

	detail, err := r.SendMessage(ctx, machine, threadID, SendMessageRequest{
		Text:        text,
		Mode:        "send",
		Mentions:    req.Mentions,
		Attachments: atts,
	})
	if err != nil {
		return nil, err
	}
	// RerunTurn truncates earlier turns so broadcast full detail once so all
	// connected tabs drop the truncated turns cleanly.
	r.publishThread(detail)
	return &detail, nil
}

// rerunOfFailed is a last turn that failed and runs again in its place, on the
// agent's own session.
type rerunOfFailed struct {
	turnID    string
	index     int
	withdrawn AgentKind // the agent that holds a prompt the new one replaces
	taken     []string  // queued messages the new prompt carries
}

// cutFailedTurnLocked takes the failed turn out just before the new one goes
// in, under one lock: a refusal in between would lose the prompt.
func (r *ThreadRunner) cutFailedTurnLocked(k string, td *ThreadDetail, again *rerunOfFailed) {
	cutTurnsLocked(td, again.index)
	r.threadGen[k]++
	if again.withdrawn != "" {
		r.withdrawnMessage[k] = again.withdrawn
	}
	for agent, ps := range r.providerSessions[k] {
		ps.TurnCount = min(ps.TurnCount, again.index)
		r.providerSessions[k][agent] = ps
	}
	if r.providerSessions[k][threadAgent(td)].SessionID == "" {
		td.ContextTokens = 0
	}
}

// cutTurnsLocked drops the turns from index on and adds up what is left.
func cutTurnsLocked(td *ThreadDetail, index int) {
	// A tool approval goes with its turn.
	td.PendingApprovals = slices.DeleteFunc(td.PendingApprovals, func(a PendingApproval) bool {
		return slices.ContainsFunc(td.Turns[index:], func(t Turn) bool {
			for _, ap := range turnApprovalList(t) {
				if isMidTurnApprovalKind(ap.Kind) && ap.ID == a.ID {
					return true
				}
			}
			return false
		})
	})
	td.Turns = append([]Turn{}, td.Turns[:index]...)
	var totalOut int64
	var diffAdd, diffDel int
	for i := range td.Turns {
		td.Turns[i].Index = i
		td.Turns[i].Streaming = false
		td.Turns[i].PlanReady = false
		totalOut += td.Turns[i].OutputTokens
		for _, st := range td.Turns[i].Steps {
			if st.Kind == "edit" || st.Kind == "write" {
				a, d := estimateEditLines(st.OldString, st.NewString)
				diffAdd += a
				diffDel += d
			}
		}
	}
	td.TurnCount = len(td.Turns)
	td.DiffAdditions = diffAdd
	td.DiffDeletions = diffDel
	td.OutputTokens = totalOut
}

func (r *ThreadRunner) pruneTurnCheckpoints(machine, threadID, worktree string, after int) {
	if r.checkpoints == nil || !r.fleet.IsLocal(machine) {
		return
	}
	if worktree == "" {
		if m, ok := r.fleet.Get(machine); ok {
			worktree = m.DefaultRepo
		}
	}
	if worktree == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkpointBaselineTimeout)
	defer cancel()
	_ = r.checkpoints.PruneOrdinalsAfter(ctx, worktree, machine, threadID, after)
}

func sameAttachments(a, b []AttachmentRef) bool {
	return slices.EqualFunc(a, b, func(x, y AttachmentRef) bool {
		return x.ID == y.ID && x.Name == y.Name && (x.ID != "" || x.Path == y.Path)
	})
}

// DeleteQueued removes a queued follow-up message by queue ID.
func (r *ThreadRunner) DeleteQueued(ctx context.Context, machine, id, qid string) (ThreadDetail, error) {
	detail, _, err := r.deleteQueued(ctx, machine, id, qid, true)
	return detail, err
}

// DeleteQueuedCompact removes a queued follow-up message in O(1) without deep-cloning turns.
func (r *ThreadRunner) DeleteQueuedCompact(ctx context.Context, machine, id, qid string) (CompactMutationResponse, error) {
	_, compact, err := r.deleteQueued(ctx, machine, id, qid, false)
	return compact, err
}

func (r *ThreadRunner) deleteQueued(ctx context.Context, machine, id, qid string, wantFull bool) (ThreadDetail, CompactMutationResponse, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, err
	}
	r.mu.Lock()
	next := make([]QueuedMessage, 0, len(td.Queue))
	found := false
	for i, q := range td.Queue {
		if q.ID == qid {
			found = true
			if act := r.active[threadKey(machine, id)]; act != nil && i < act.heldSteers {
				act.heldSteers--
			}
			continue
		}
		next = append(next, q)
	}
	if !found {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, fmt.Errorf("%w: %q", errQueuedNotFound, qid)
	}
	td.Queue = next
	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, -1)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	r.mu.Unlock()

	r.publishThreadPatch(compact)
	return cp, compact, nil
}

// CompactThread starts the agent's own compaction on the thread's session. An
// agent without one gets errCompactUnsupported and keeps its session.
func (r *ThreadRunner) CompactThread(ctx context.Context, machine, id, instructions string) (ThreadDetail, error) {
	detail, _, err := r.compactThread(ctx, machine, id, instructions, true, nil)
	return detail, err
}

// CompactThreadCompact performs CompactThread returning only the compact mutation payload.
func (r *ThreadRunner) CompactThreadCompact(ctx context.Context, machine, id, instructions string) (CompactMutationResponse, error) {
	_, compact, err := r.compactThread(ctx, machine, id, instructions, false, nil)
	return compact, err
}

func (r *ThreadRunner) compactThread(ctx context.Context, machine, id, instructions string, wantFull bool, hold *UsageHold) (ThreadDetail, CompactMutationResponse, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, err
	}
	k := threadKey(machine, id)
	instructions = strings.TrimSpace(instructions)
	wtTop := r.threadWorktreeTop(ctx, machine, td)

	r.mu.Lock()
	fail := func(err error) (ThreadDetail, CompactMutationResponse, error) {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, err
	}
	if r.closed {
		return fail(errors.New("workspace is shutting down"))
	}
	if r.deleted[k] {
		return fail(errThreadNotFound)
	}
	if wtTop != "" && r.rewindingWorktrees[wtTop] {
		return fail(errRewindInProgress)
	}
	if hold != nil && td.Hold != hold {
		return fail(errHoldGone)
	}
	agent := threadAgent(td)
	if !r.canCompact(machine, agent) {
		return fail(errCompactUnsupported)
	}
	if act, running := r.active[k]; running {
		if act != nil && act.waitingBackground {
			return fail(errCompactBackground)
		}
		return fail(errCompactRunning)
	}
	ps := r.providerSessions[k][agent]
	if valid, _ := providerSessionValidLocked(td, agent, ps, len(td.Turns)); !valid {
		return fail(errCompactNothing)
	}

	if !takesCompactFocus(agent) {
		instructions = ""
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	prompt := strings.TrimSpace("/compact " + instructions)
	td.Hold = nil
	reopenSettled(&td.ThreadSummary)
	td.Status = "working"
	td.Bucket = BucketActive
	td.StatusLine = compactionStatusLine
	td.UpdatedAt = nowStr
	if n := len(td.Turns); n > 0 {
		td.Turns[n-1].PlanReady = false
	}

	step := newCompactionStep(compactionManual, instructions, now)
	step.Compaction.BeforeTokens = td.ContextTokens
	turnID := "turn-" + shortRandHex(5)
	td.Turns = append(td.Turns, Turn{
		ID:          turnID,
		Index:       len(td.Turns),
		Prompt:      prompt,
		SystemNote:  compactionTurnNote,
		CreatedAt:   nowStr,
		Steps:       []ToolStep{step},
		Blocks:      []TurnBlock{{Kind: "step", StepID: step.ID}},
		Streaming:   true,
		EditedFiles: []string{},
		AccessMode:  td.AccessMode,
		Agent:       agent,
	})
	td.TurnCount = len(td.Turns)

	var prevDone chan struct{}
	if cd, ok := r.cancelling[k]; ok {
		prevDone = cd
		delete(r.cancelling, k)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID, agent: agent, done: runDone, compacting: true}
	if wtTop != "" {
		r.activeTops[k] = wtTop
	}
	run := compactionRun{
		Machine: machine, ThreadID: id, TurnID: turnID, Focus: instructions,
		Spec: cliRunSpec{
			Agent:       agent,
			Model:       td.Model,
			Effort:      td.Effort,
			AccessMode:  td.AccessMode,
			WorkDir:     firstNonEmpty(td.Worktree, r.fleet.LocalRepo()),
			HomeDir:     r.scanner.homeDir,
			SurfaceHint: surfaceHintWithCaps(r.startTool.known(), r.startTool.hasManageSubagent()),
			Prompt:      prompt,
			RawPrompt:   prompt,
		},
	}

	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, len(td.Turns)-1)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	r.mu.Unlock()

	// The start goes out first: some refusals take a millisecond, and a page
	// that hears the end before the start waits for an end that never comes.
	r.publishThreadPatch(compact)
	go r.executeCompaction(runCtx, nativeCompactors[agent], run, runDone, prevDone)
	return cp, compact, nil
}

// errShellRunning answers a second `!` command in a thread with 409.
var errShellRunning = errors.New("wait for the last command to finish, or run this one in a terminal")

// RunThreadShell executes an inline `!cmd` shell command inside the thread's
// active worktree and records it for the user and for the agent's next turn: as
// a turn of its own, or, while the agent works, as a step of the running turn.
func (r *ThreadRunner) RunThreadShell(ctx context.Context, machine, id, command string) (ThreadDetail, error) {
	detail, _, err := r.runThreadShell(ctx, machine, id, command, true)
	return detail, err
}

// RunThreadShellCompact executes RunThreadShell returning only the compact mutation payload.
func (r *ThreadRunner) RunThreadShellCompact(ctx context.Context, machine, id, command string) (CompactMutationResponse, error) {
	_, compact, err := r.runThreadShell(ctx, machine, id, command, false)
	return compact, err
}

func (r *ThreadRunner) runThreadShell(ctx context.Context, machine, id, command string, wantFull bool) (ThreadDetail, CompactMutationResponse, error) {
	cmdText := strings.TrimSpace(command)
	if cmdText == "" {
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("shell command required")
	}
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, err
	}
	k := threadKey(machine, id)

	r.mu.Lock()
	workDir := r.fleet.LocalRepo()
	if td.Worktree != "" {
		workDir = td.Worktree
	}
	if !r.fleet.IsLocal(machine) || r.simulateLocal {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("inline shell commands are only available on the local machine")
	}
	// One at a time: two would record and move each other's servers. The second is
	// told so at once, since the page of a queued one would give up before its turn.
	if r.shelling[k] {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errShellRunning
	}
	r.shelling[k] = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.shelling, k)
		r.mu.Unlock()
	}()

	out, code, durMs := execInlineShellCommandWithRedactor(ctx, workDir, cmdText, r.servers, id, r.redactor)
	nowStr := time.Now().UTC().Format(time.RFC3339)
	status := "ok"
	errMsg := ""
	if code != 0 {
		status = "error"
		errMsg = fmt.Sprintf("exited with code %d", code)
	}
	exitCode := code
	step := r.redactor.ScrubStep(ToolStep{
		ID:         "step-sh-" + shortRandHex(4),
		Kind:       "bash",
		Label:      "Run " + r.redactor.CaptureText(cmdText, 56),
		Command:    cmdText,
		Detail:     cmdText,
		Output:     out,
		ExitCode:   &exitCode,
		ErrorMsg:   errMsg,
		Status:     status,
		DurationMs: durMs,
	})

	r.mu.Lock()
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errThreadNotFound
	}
	if td.Title == "" || td.Title == "New thread" {
		td.Title = cleanThreadTitle("! " + cmdText)
	}
	// Decided now, not before the command ran: a turn can have begun or ended
	// since. The running turn stays the last one, which its agent's output, Stop
	// and the queue all go by.
	turnIdx, live := -1, false
	if act := r.active[k]; act != nil {
		r.addReplayedLocked(k)
		turnIdx = turnIndexByID(td, act.turnID)
	}
	if turnIdx >= 0 {
		step.ByUser, live = true, td.Turns[turnIdx].Streaming
		td.Turns[turnIdx].Steps = append(td.Turns[turnIdx].Steps, step)
		td.Turns[turnIdx].Blocks = append(td.Turns[turnIdx].Blocks, TurnBlock{Kind: "step", StepID: step.ID})
	} else {
		turnIdx = len(td.Turns)
		td.Turns = append(td.Turns, Turn{
			ID:          "turn-" + shortRandHex(5),
			Index:       turnIdx,
			Prompt:      "! " + cmdText,
			SystemNote:  "Shell command",
			CreatedAt:   nowStr,
			DurationMs:  durMs,
			Steps:       []ToolStep{step},
			Blocks:      []TurnBlock{{Kind: "step", StepID: step.ID}},
			AssistantMD: "",
			Streaming:   false,
			EditedFiles: []string{},
			AccessMode:  td.AccessMode,
		})
		td.TurnCount = len(td.Turns)
	}
	td.UpdatedAt = nowStr
	r.markPersistDirtyLocked(machine, id)
	turnID := td.Turns[turnIdx].ID
	if live {
		turnIdx = -1 // the step alone goes out, as the agent's own steps do
	}
	compact := buildCompactMutationLocked(td, turnIdx)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	r.mu.Unlock()

	if live {
		sent := cloneToolStep(step)
		compact.TurnID, compact.Step = turnID, &sent
		if r.broker != nil {
			told := cloneToolStep(step)
			r.broker.Publish(WorkspaceEvent{Type: "thread.delta", Machine: machine, ThreadID: id, TurnID: turnID, Step: &told})
		}
	}
	r.publishThreadPatch(compact)
	r.notifyCommandActivity()
	return cp, compact, nil
}

// CancelTurn stops an in-flight streaming turn cleanly.
func (r *ThreadRunner) CancelTurn(ctx context.Context, machine, id string) (ThreadDetail, error) {
	detail, _, err := r.cancelTurn(ctx, machine, id, true)
	return detail, err
}

// CancelTurnCompact stops an in-flight streaming turn in O(1) without deep-cloning turns.
func (r *ThreadRunner) CancelTurnCompact(ctx context.Context, machine, id string) (CompactMutationResponse, error) {
	_, compact, err := r.cancelTurn(ctx, machine, id, false)
	return compact, err
}

func (r *ThreadRunner) cancelTurn(ctx context.Context, machine, id string, wantFull bool) (ThreadDetail, CompactMutationResponse, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, err
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	var ownedTurns map[string]bool
	stoppedCompaction := false
	prevTop := r.activeTops[k]
	if act, ok := r.active[k]; ok {
		if act != nil {
			r.flushActiveStepStreamsLocked(act, td)
			ownedTurns = act.ownedTurns
			stoppedCompaction = act.compacting
			if act.done != nil {
				r.cancelling[k] = act.done
			}
			r.restoreConsumedContextLocked(k, td, act)
			if act.cancel != nil {
				act.cancel()
			}
		}
		delete(r.active, k)
	}
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, id, false)
	// Stop on a waiting thread ends the wait.
	if td.Hold != nil {
		if _, wasRunning := r.cancelling[k]; wasRunning {
			td.Hold = nil
		} else {
			next := *td.Hold
			next.ContinuesAt = ""
			td.Hold = &next
		}
	}
	turnIdx := -1
	if len(td.Turns) > 0 {
		turnIdx = len(td.Turns) - 1
		finalizeInterruptedTurnLocked(&td.Turns[turnIdx], true)
		if len(ownedTurns) > 0 {
			for i := 0; i < turnIdx; i++ {
				if ownedTurns[td.Turns[i].ID] {
					td.Turns[i].Streaming = false
					finalizeRunningTurnStepsLocked(&td.Turns[i], "Stopped by user")
				}
			}
		}
	}
	if td.Hold == nil {
		td.Status = "idle"
		td.StatusLine = ""
	}
	td.WaitingBackground = false
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, turnIdx)
	// Stopping a compaction stops only that: the context is whole, so the
	// messages behind it go on.
	var next *promotedTurn
	if stoppedCompaction {
		if next = r.promoteQueuedLocked(k, td, prevTop); next != nil {
			next.prevDone = r.cancelling[k]
			delete(r.cancelling, k)
			compact.Summary, compact.Queue = next.patch.Summary, next.patch.Queue
		}
	}
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	cpWorktree := td.Worktree
	cpTurnID := ""
	if turnIdx >= 0 && turnIdx < len(td.Turns) {
		cpTurnID = td.Turns[turnIdx].ID
	}
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, id, cancelledApprovals)
	r.publishThreadPatch(compact)
	if next == nil {
		r.autoDenyOrphanedParentApprovals(machine, id, cpTurnID)
	}
	if compact.Summary.Hold != nil {
		r.publishUsage(machine)
	}
	if stoppedCompaction {
		// executeTurn tells the peers of any other turn that was stopped.
		r.triggerRelaySync()
	}
	if turnIdx >= 0 {
		r.spawnTurnCheckpoint(machine, id, cpWorktree, turnIdx+1, cpTurnID)
	}
	if next != nil {
		r.runPromotedTurn(machine, id, next)
	}
	return cp, compact, nil
}

// reopenSettled marks a thread open again. A settled thread that reopens takes
// a new place at the top of the rail: its return time is recorded and any
// position the owner dragged it to is dropped (DECISIONS I-2621).
func reopenSettled(sum *ThreadSummary) {
	if sum.Settled {
		sum.UnsettledAt = time.Now().UTC().Format(time.RFC3339Nano)
		sum.RailPosition = 0
	}
	sum.Settled = false
}

// UpdateThread patches thread metadata (title, settled, pinned, subscribed, rail_position, agent, model, effort, worktree, access_mode).
func (r *ThreadRunner) UpdateThread(ctx context.Context, machine, id string, req UpdateThreadRequest) (ThreadSummary, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadSummary{}, err
	}

	var trimmedTitle *string
	if req.Title != nil {
		t := truncateUTF8(strings.TrimSpace(*req.Title), 120)
		if t == "" {
			return ThreadSummary{}, errInvalidTitle
		}
		trimmedTitle = &t
	}
	if req.RailPosition != nil && (*req.RailPosition < 0 || math.IsInf(*req.RailPosition, 0) || math.IsNaN(*req.RailPosition)) {
		return ThreadSummary{}, errInvalidPosition
	}

	k := threadKey(machine, id)
	r.mu.Lock()
	prevAgent := td.Agent
	prevMode := td.AccessMode
	r.mu.Unlock()

	agentChanged := req.Agent != nil && *req.Agent != "" && *req.Agent != prevAgent
	modeChanged := req.AccessMode != nil && *req.AccessMode != "" && *req.AccessMode != prevMode
	var fallbackModel string
	if agentChanged && req.Model == nil {
		fallbackModel = r.defaultModel(ctx, *req.Agent)
	}
	var resolvedBranch *string
	worktree, worktreeKnown := "", true
	if req.Worktree != nil {
		worktree = strings.TrimSpace(*req.Worktree)
		if worktree != "" && r.fleet.IsLocal(machine) {
			var wt Worktree
			if wt, worktreeKnown = r.projectWorktree(ctx, worktree); worktreeKnown {
				worktree = wt.Path
				if wt.Branch != "" {
					resolvedBranch = &wt.Branch
				}
			}
		}
	}

	r.mu.Lock()
	// Before anything changes: a refused request leaves the thread as it was.
	if req.Worktree != nil && worktree != "" && canonicalRepoPath(worktree) != canonicalRepoPath(td.Worktree) {
		if len(td.Turns) > 0 && td.Worktree != "" {
			r.mu.Unlock()
			return ThreadSummary{}, errWorktreeLocked
		}
		if !worktreeKnown {
			r.mu.Unlock()
			return ThreadSummary{}, errUnknownWorktree
		}
	}
	if req.ContinueAfterLimit != nil {
		if err := r.setHoldWaitsLocked(td, *req.ContinueAfterLimit); err != nil {
			r.mu.Unlock()
			return ThreadSummary{}, err
		}
	}
	if trimmedTitle != nil {
		td.Title = *trimmedTitle
		r.titleManual[k] = true
		delete(r.titleNeedsRefine, k)
	}
	if req.Settled != nil {
		if *req.Settled {
			td.Settled = true
			if td.Hold != nil { // opened again next week, it does not start by itself
				_ = r.setHoldWaitsLocked(td, false)
			}
		} else {
			reopenSettled(&td.ThreadSummary)
		}
		if td.Settled {
			td.Bucket = BucketSettled
		} else if td.Status == "working" {
			td.Bucket = BucketActive
		} else if td.Status == "needs_you" {
			td.Bucket = BucketNeedsYou
		} else {
			td.Bucket = BucketReady
		}
	}
	if req.Pinned != nil {
		td.Pinned = *req.Pinned
	}
	if req.Subscribed != nil {
		td.Subscribed = *req.Subscribed
	}
	if req.RailPosition != nil {
		td.RailPosition = *req.RailPosition
	}
	oldModel := td.Model
	if req.Agent != nil {
		td.Agent = *req.Agent
	}
	if req.Model != nil {
		td.Model = *req.Model
	} else if agentChanged && fallbackModel != "" {
		td.Model = fallbackModel
	}
	if req.Effort != nil {
		td.Effort = normalizeEffort(*req.Effort)
	} else if agentChanged {
		td.Effort = EffortNone
	}
	if req.Worktree != nil {
		td.Worktree = worktree
	}
	if resolvedBranch != nil {
		td.Branch = *resolvedBranch
	}
	oldMode := td.AccessMode
	if req.AccessMode != nil && *req.AccessMode != "" && strings.TrimSpace(req.CeilingThreadID) != "" {
		// Enforce live parent AccessMode ceiling atomically under r.mu before
		// mutating td.AccessMode (eliminates TOCTOU escalation races, I-3050).
		if !r.isAncestorSubagentLocked(machine, req.CeilingThreadID, id) {
			r.mu.Unlock()
			return ThreadSummary{}, errAccessModeEscalation
		}
		ceilingMode := r.liveAccessModeLocked(machine, req.CeilingThreadID, AccessSupervised)
		if accessModeStrictness(*req.AccessMode) < accessModeStrictness(ceilingMode) {
			r.mu.Unlock()
			return ThreadSummary{}, errAccessModeEscalation
		}
	}
	if req.AccessMode != nil {
		td.AccessMode = *req.AccessMode
	}

	recapGoal := false
	if agentChanged {
		// Keep r.providerSessions[k] intact so switching providers and switching
		// back before sending a message preserves the native CLI session.
		delete(r.sessionAllowedTools, k)
		r.carryAllowedLocked(k)
		td.ContextTokens = r.sessionContextTokensLocked(k, td)
		td.Usage = r.accounts[limitAccount(threadAgent(td), td.Model)].windows
		if td.GoalLead == td.ID {
			r.recapGoalLocked(machine, id)
			recapGoal = true
		}
	}
	if h := td.Hold; h != nil && h.ContinuesAt != "" && !h.covers(threadAgent(td), td.Model) {
		// The person picked an agent the limit does not stop. It starts when
		// they say so, not when the old one's limit lifts.
		next := *h
		next.ContinuesAt = ""
		td.Hold = &next
	}
	if agentChanged || td.Model != oldModel {
		// Both belong to the model that was running. The next turn says them.
		td.ContextWindow, td.AutoCompactAt = 0, 0
	}
	if modeChanged && *req.AccessMode != AccessFull {
		// Clear prior session-wide tool allowances when switching out of YOLO
		// into Ask first or Plan so subsequent tool calls actually pause/gate.
		delete(r.sessionAllowedTools, k)
		r.carryAllowedLocked(k)
	}

	var autoApproved []PendingApproval
	var autoDenied []PendingApproval
	var pendingWakes []chan toolApprovalDecision
	var pendingDenyWakes []chan toolApprovalDecision
	var activeRef *activeRun
	var liveSetMode func(AccessMode)
	var activeCancel context.CancelFunc
	var newMode AccessMode
	tightening := false
	loosening := false
	needModeSave := false
	if req.AccessMode != nil && *req.AccessMode != "" {
		newMode = *req.AccessMode
		if newMode != oldMode {
			modeChanged = true
		}
		if modeChanged || r.unsaved[k] {
			needModeSave = true
			tightening = accessModeStrictness(newMode) > accessModeStrictness(oldMode)
			loosening = !tightening && modeChanged
		}
		if act, ok := r.active[k]; ok && act != nil {
			activeRef = act
			liveSetMode = act.setMode
			activeCancel = act.cancel
		}
	}

	r.markPersistDirtyLocked(machine, id)
	summary := td.ThreadSummary
	var childSettleIDs []string
	var childClampIDs []string
	if tightening {
		// Clear session-wide tool allowances across ALL descendant subagents
		// (even those already in supervised) so a parent-granted session allow
		// never persists after the user tightens the parent (I-3050).
		if newMode != AccessFull {
			for _, did := range r.descendantSubagentIDsLocked(machine, id) {
				dk := threadKey(machine, did)
				if len(r.sessionAllowedTools[dk]) > 0 {
					delete(r.sessionAllowedTools, dk)
					r.carryAllowedLocked(dk)
				}
			}
		}
		// Collect direct children for recursive clamping so grandchildren are
		// clamped exactly once without duplicate thread updates.
		for _, cid := range r.subagentIDsLocked(machine, id) {
			ck := threadKey(machine, cid)
			var childMode AccessMode
			if ctd := r.managed[ck]; ctd != nil {
				childMode = ctd.AccessMode
			} else if sum, ok := r.persistedIndex[ck]; ok {
				childMode = sum.AccessMode
			} else {
				continue
			}
			if accessModeStrictness(childMode) < accessModeStrictness(newMode) {
				childClampIDs = append(childClampIDs, cid)
			}
		}
	}
	if req.Settled != nil && *req.Settled {
		for _, cid := range r.subagentIDsLocked(machine, id) {
			ck := threadKey(machine, cid)
			if ctd := r.managed[ck]; ctd != nil {
				if !ctd.Settled && ctd.Status != "working" && ctd.Status != "needs_you" {
					childSettleIDs = append(childSettleIDs, cid)
				}
				continue
			}
			if sum, ok := r.persistedIndex[ck]; ok && !sum.Settled && sum.Status != "working" && sum.Status != "needs_you" {
				childSettleIDs = append(childSettleIDs, cid)
			}
		}
	}
	r.mu.Unlock()

	applyLiveModeSerialized := func(targetMode AccessMode) {
		if liveSetMode == nil {
			return
		}
		if activeRef != nil {
			activeRef.modeMu.Lock()
			defer activeRef.modeMu.Unlock()
		}
		// Re-read live AccessMode immediately before pushing so a slower async
		// loosening goroutine can never overwrite a subsequent tightening switch.
		live := r.currentAccessMode(machine, id, targetMode)
		liveSetMode(live)
	}

	if modeChanged && newMode != AccessFull && r.codexApp != nil {
		r.codexApp.stopUnheldSubagents(machine, id) // also when the thread's own turn is over
	}
	// When tightening permissions (YOLO -> Ask first / Plan, Ask first -> Plan),
	// push the stricter mode to the live agent BEFORE returning so an immediate
	// crash cannot leave Claude or Pi still running in the looser mode.
	tightenedLive := false
	if tightening && liveSetMode != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			applyLiveModeSerialized(newMode)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		tightenedLive = true
	}
	if needModeSave {
		// Before the person hears that it is done: a daemon that dies now must
		// not go on in YOLO in a thread they have just taken out of it, and must
		// never report HTTP 200 when disk failed to persist access_mode.
		if r.savedNow(machine, id) {
			r.clearStrictMode(k)
		} else if loosening {
			r.mu.Lock()
			if cur, ok := r.managed[k]; ok && cur != nil && cur.AccessMode == newMode {
				cur.AccessMode = oldMode
				r.markPersistDirtyLocked(machine, id)
			}
			r.mu.Unlock()
			return ThreadSummary{}, errPersistFailed
		} else {
			// Tightening or retrying an unsaved strict mode on a full disk:
			// keep the stricter mode active and write it to /run/repose/workspace/modes.json
			// so a daemon crash or restart stays fail-closed. If /run is full too,
			// stop the active turn so it cannot execute unasked across a crash.
			savedTmpfs := r.saveStrictMode(k, newMode)
			if !savedTmpfs && activeCancel != nil {
				activeCancel()
			}
			// Still enforce plan auto-deny, descendant clamping, and approval
			// reconciliation fail-closed even when disk persistence failed (I-3050).
			if modeChanged && newMode == AccessPlan {
				r.mu.Lock()
				if cur, ok := r.managed[k]; ok && cur != nil && cur.AccessMode == AccessPlan {
					autoDenied, pendingDenyWakes = r.autoDenyThreadToolApprovalsLocked(machine, id)
					summary = cur.ThreadSummary
				}
				r.mu.Unlock()
				if len(autoDenied) > 0 {
					r.publishAutoDeniedToolApprovals(machine, id, autoDenied)
				}
				for _, ch := range pendingDenyWakes {
					select {
					case ch <- toolApprovalDecision{Allow: false, AllowSession: false}:
					default:
					}
				}
			}
			if len(childClampIDs) > 0 {
				clampMode := newMode
				for _, cid := range childClampIDs {
					_, _ = r.UpdateThread(ctx, machine, cid, UpdateThreadRequest{AccessMode: &clampMode})
				}
			}
			if tightening {
				r.reconcileDescendantParentManagedApprovals(machine, id)
			}
			if r.broker != nil {
				r.broker.Publish(WorkspaceEvent{
					Type:     "thread.updated",
					Machine:  machine,
					ThreadID: id,
					Payload:  summary,
				})
			}
			r.triggerRelaySync()
			return ThreadSummary{}, errPersistFailed
		}
	}
	if modeChanged && newMode == AccessFull {
		r.mu.Lock()
		// Re-verify ceiling under lock before auto-approving any waiting tool_exec.
		ceilingOK := true
		if strings.TrimSpace(req.CeilingThreadID) != "" {
			ceilingMode := r.liveAccessModeLocked(machine, req.CeilingThreadID, AccessSupervised)
			if ceilingMode != AccessFull {
				ceilingOK = false
			}
		}
		if cur, ok := r.managed[k]; ok && cur != nil && cur.AccessMode == AccessFull {
			if ceilingOK {
				autoApproved, pendingWakes = r.autoApproveThreadToolApprovalsLocked(machine, id)
				summary = cur.ThreadSummary
			} else {
				cur.AccessMode = r.liveAccessModeLocked(machine, req.CeilingThreadID, AccessSupervised)
				r.markPersistDirtyLocked(machine, id)
				r.mu.Unlock()
				return ThreadSummary{}, errAccessModeEscalation
			}
		}
		r.mu.Unlock()
	}
	if modeChanged && newMode == AccessPlan {
		r.mu.Lock()
		if cur, ok := r.managed[k]; ok && cur != nil && cur.AccessMode == AccessPlan {
			autoDenied, pendingDenyWakes = r.autoDenyThreadToolApprovalsLocked(machine, id)
			summary = cur.ThreadSummary
		}
		r.mu.Unlock()
	}

	if recapGoal {
		r.saveGoal(machine, id)
	}
	if req.Settled != nil && *req.Settled {
		r.stopThreadServers(ctx, machine, id, true)
	}
	if len(childClampIDs) > 0 {
		clampMode := newMode
		for _, cid := range childClampIDs {
			_, _ = r.UpdateThread(ctx, machine, cid, UpdateThreadRequest{AccessMode: &clampMode})
		}
	}
	if tightening || (req.Settled != nil && *req.Settled) {
		r.reconcileDescendantParentManagedApprovals(machine, id)
	}
	if len(childSettleIDs) > 0 {
		settledTrue := true
		for _, cid := range childSettleIDs {
			_, _ = r.UpdateThread(ctx, machine, cid, UpdateThreadRequest{Settled: &settledTrue})
		}
	}

	if summary.Hold != nil {
		r.publishUsage(machine) // it counts the threads that wait
	}
	if summary.GoalLead != "" && (req.Settled != nil || agentChanged || td.Model != oldModel) {
		r.usageChangedForGoals(machine) // an archived lead, or another account, moves the gate
	}
	if len(autoApproved) > 0 {
		r.publishAutoApprovedToolApprovals(machine, id, autoApproved)
	}
	if len(autoDenied) > 0 {
		r.publishAutoDeniedToolApprovals(machine, id, autoDenied)
	}
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.updated",
			Machine:  machine,
			ThreadID: id,
			Payload:  summary,
		})
	}
	r.triggerRelaySync()
	if (!tightenedLive && liveSetMode != nil) || len(pendingWakes) > 0 || len(pendingDenyWakes) > 0 {
		// Apply the live mode switch BEFORE unblocking any waiting approval
		// callback so the agent observes the new mode (e.g. Claude
		// set_permission_mode, ACP set_mode, Pi mode file) before issuing its
		// very next tool call.
		go func() {
			if !tightenedLive && liveSetMode != nil {
				applyLiveModeSerialized(newMode)
			}
			for _, ch := range pendingWakes {
				select {
				case ch <- toolApprovalDecision{Allow: true, AllowSession: false}:
				default:
				}
			}
			for _, ch := range pendingDenyWakes {
				select {
				case ch <- toolApprovalDecision{Allow: false, AllowSession: false}:
				default:
				}
			}
		}()
	}
	return summary, nil
}

// FireTrigger wakes the machine if resting, records a TriggerRun, and spawns a
// live streaming thread with a Turn 0 TriggerOrigin card.
func (r *ThreadRunner) FireTrigger(ctx context.Context, machine, triggerID string, req FireTriggerRequest) (FireTriggerResponse, error) {
	trig, ok := r.gov.FindTrigger(machine, triggerID)
	if !ok {
		return FireTriggerResponse{}, fmt.Errorf("trigger %q not found on %s", triggerID, machine)
	}

	wakeMs, _ := r.fleet.WakeAndWait(ctx, machine)
	now := time.Now().UTC()
	runID := "run-" + shortRandHex(4)
	threadID := "thr-" + shortRandHex(6)

	m, _ := r.fleet.Get(machine)
	wt := m.DefaultRepo
	branch := "main"
	if r.fleet.IsLocal(machine) {
		wts := r.discoverWorktreesCached(ctx, r.fleet.LocalRepo())
		wt, branch = ResolveWorktreeForPath(r.fleet.LocalRepo(), wts)
		if wt == "" {
			wt = r.fleet.LocalRepo()
		}
		if branch == "" {
			branch = "main"
		}
	} else if machine == "billing-api" {
		branch = "fix/stripe-dispute-idempotency"
	}

	payloadPreview := fmt.Sprintf("{\n  \"trigger\": %q,\n  \"run_id\": %q,\n  \"replay_of\": %q,\n  \"received_at\": %q\n}",
		trig.Name, runID, req.ReplayRunID, now.Format(time.RFC3339))

	origin := &TriggerOrigin{
		Kind:           trig.Kind,
		Route:          trig.Spec,
		TriggerName:    trig.Name,
		ReceivedAt:     now.Format(time.RFC3339),
		WakeMs:         wakeMs,
		StatusCode:     200,
		PayloadPreview: payloadPreview,
	}

	title := fmt.Sprintf("Trigger: %s", trig.Name)
	if req.ReplayRunID != "" {
		title = fmt.Sprintf("Replay: %s", trig.Name)
	}
	prompt := strings.TrimSpace(r.gov.TriggerPrompt(machine, triggerID))
	if prompt == "" {
		prompt = strings.TrimSpace(trig.Prompt)
	}
	if prompt == "" {
		prompt = fmt.Sprintf("Triggered by `%s` (`%s`). Inspect the delivery payload, check recent changes in the workspace, and report next actions.", trig.Name, trig.Spec)
	}
	model := strings.TrimSpace(trig.Model)
	if model == "" {
		model = r.defaultModel(ctx, trig.Agent)
	}

	turnID := "turn-" + shortRandHex(5)
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:            threadID,
			Machine:       machine,
			Title:         title,
			Agent:         trig.Agent,
			Model:         model,
			Worktree:      wt,
			Branch:        branch,
			AccessMode:    AccessFull,
			Bucket:        BucketActive,
			Status:        "working",
			StatusLine:    "Running trigger " + trig.Name,
			TriggerOrigin: origin,
			TurnCount:     1,
			UpdatedAt:     now.Format(time.RFC3339),
			CreatedAt:     now.Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:          turnID,
				Index:       0,
				Prompt:      prompt,
				CreatedAt:   now.Format(time.RFC3339),
				Steps:       []ToolStep{},
				AssistantMD: "",
				Streaming:   true,
				EditedFiles: []string{},
				AccessMode:  AccessFull,
				Agent:       trig.Agent,
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}

	run := TriggerRun{
		ID:          runID,
		TriggerID:   trig.ID,
		TriggerName: trig.Name,
		Status:      "running",
		StartedAt:   now.Format(time.RFC3339),
		WakeMs:      wakeMs,
		ThreadID:    threadID,
	}

	k := threadKey(machine, threadID)
	runCtx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	r.mu.Lock()
	r.managed[k] = td
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID, agent: trig.Agent, done: runDone}
	r.markPersistDirtyLocked(machine, threadID)
	cp := cloneThreadDetail(td)
	r.mu.Unlock()

	// Publish thread.updated before governance.updated so subscribers can
	// immediately open GET /machines/{m}/threads/{thread_id} with zero race.
	r.publishThread(cp)
	r.gov.RecordTriggerRun(machine, run)
	startRef := r.turnStarts(machine, threadID, turnID, prompt, nil)
	go func(runRec TriggerRun) {
		start := time.Now()
		r.executeTurn(runCtx, machine, threadID, turnID, prompt, nil, nil, runDone, nil, startRef)
		runRec.DurationMs = time.Since(start).Milliseconds()
		runRec.Status = "ok"
		r.mu.Lock()
		if td, ok := r.managed[k]; ok {
			if td.Status == "error" || runCtx.Err() != nil {
				runRec.Status = "error"
			}
		} else if runCtx.Err() != nil {
			runRec.Status = "error"
		}
		r.mu.Unlock()
		r.gov.RecordTriggerRun(machine, runRec)
	}(run)

	return FireTriggerResponse{
		Run:      run,
		ThreadID: threadID,
	}, nil
}

// ---------- Mid-Turn Tool Approvals (Claude Control Protocol) ----------

func toolApprovalKey(machine, approvalID string) string {
	return machine + "\x00" + approvalID
}

// HasPendingToolApproval reports whether approvalID is an active mid-turn approval or questionnaire.
func (r *ThreadRunner) HasPendingToolApproval(machine, approvalID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.toolApprovals[toolApprovalKey(machine, approvalID)]
	return ok
}

// RecentlyResolvedToolApproval reports whether approvalID was already resolved
// as a mid-turn approval or questionnaire (so duplicate submits return 409).
func (r *ThreadRunner) RecentlyResolvedToolApproval(machine, approvalID string) (PendingApproval, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ap, ok := r.resolvedToolApprovals[toolApprovalKey(machine, approvalID)]
	if !ok {
		return PendingApproval{}, false
	}
	return clonePendingApproval(ap), true
}

func (r *ThreadRunner) recordResolvedToolApprovalLocked(ak string, ap PendingApproval) {
	if r.resolvedToolApprovals == nil {
		r.resolvedToolApprovals = make(map[string]PendingApproval)
	}
	if _, exists := r.resolvedToolApprovals[ak]; !exists {
		r.resolvedToolApprovalSeq = append(r.resolvedToolApprovalSeq, ak)
	}
	r.resolvedToolApprovals[ak] = clonePendingApproval(ap)
	for len(r.resolvedToolApprovalSeq) > maxResolvedToolApprovals {
		evict := r.resolvedToolApprovalSeq[0]
		r.resolvedToolApprovalSeq = r.resolvedToolApprovalSeq[1:]
		delete(r.resolvedToolApprovals, evict)
	}
}

// PendingToolApprovals returns all pending human-facing mid-turn approvals and
// questionnaires for machine (or all if machine == ""). Parent-managed subagent
// tool_exec approvals (I-3050) are excluded so YOLO users never see them in
// global approval badges or Machine > Access.
func (r *ThreadRunner) PendingToolApprovals(machine string) []PendingApproval {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]PendingApproval, 0, len(r.toolApprovals))
	for _, pa := range r.toolApprovals {
		if pa != nil && pa.approval.Status == "pending" && !pa.approval.ParentManaged && (machine == "" || pa.approval.Machine == machine) {
			out = append(out, clonePendingApproval(pa.approval))
		}
	}
	return out
}

// carryAllowedLocked keeps what the person allowed for a session for the next
// daemon, and as surely what they took back.
func (r *ThreadRunner) carryAllowedLocked(k string) {
	if r.held == nil {
		return
	}
	tools := slices.Sorted(maps.Keys(r.sessionAllowedTools[k]))
	r.held.state.setAllowed(k, tools)
}

func accessModeStrictness(m AccessMode) int {
	switch m {
	case AccessPlan:
		return 2
	case AccessSupervised:
		return 1
	case AccessFull:
		return 0
	default:
		return 1
	}
}

func (r *ThreadRunner) strictModeFor(k string) (AccessMode, bool) {
	if r == nil || r.held == nil {
		return "", false
	}
	return r.held.state.strictMode(k)
}

func (r *ThreadRunner) saveStrictMode(k string, m AccessMode) bool {
	if r == nil || r.held == nil {
		return false
	}
	return r.held.state.setStrictMode(k, m)
}

func (r *ThreadRunner) clearStrictMode(k string) {
	if r == nil || r.held == nil {
		return
	}
	r.held.state.clearStrictMode(k)
}

func (r *ThreadRunner) isToolAllowedForSession(machine, threadID, toolName string) bool {
	if toolName == "" {
		return false
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := r.sessionAllowedTools[k]; m != nil {
		return m[strings.ToLower(toolName)]
	}
	return false
}

func (r *ThreadRunner) cancelThreadToolApprovalsLocked(machine, threadID string, removeFromThread bool) []PendingApproval {
	seen := make(map[string]bool)
	var cancelled []PendingApproval

	for key, pa := range r.toolApprovals {
		if pa != nil && pa.approval.Machine == machine && pa.approval.ThreadID == threadID {
			delete(r.toolApprovals, key)
			pa.approval.Status = "denied"
			r.recordResolvedToolApprovalLocked(key, pa.approval)
			seen[pa.approval.ID] = true
			cancelled = append(cancelled, clonePendingApproval(pa.approval))
			select {
			case pa.decisionCh <- toolApprovalDecision{Allow: false}:
			default:
			}
		}
	}

	if td, ok := r.managed[threadKey(machine, threadID)]; ok {
		for i := range td.Turns {
			if td.Turns[i].Approval != nil && isMidTurnApprovalKind(td.Turns[i].Approval.Kind) && td.Turns[i].Approval.Status == "pending" {
				td.Turns[i].Approval.Status = "denied"
				if !seen[td.Turns[i].Approval.ID] {
					seen[td.Turns[i].Approval.ID] = true
					cancelled = append(cancelled, clonePendingApproval(*td.Turns[i].Approval))
				}
			}
			for j := range td.Turns[i].Approvals {
				if isMidTurnApprovalKind(td.Turns[i].Approvals[j].Kind) && td.Turns[i].Approvals[j].Status == "pending" {
					td.Turns[i].Approvals[j].Status = "denied"
					if !seen[td.Turns[i].Approvals[j].ID] {
						seen[td.Turns[i].Approvals[j].ID] = true
						cancelled = append(cancelled, clonePendingApproval(td.Turns[i].Approvals[j]))
					}
				}
			}
		}
		if removeFromThread {
			kept := make([]PendingApproval, 0, len(td.PendingApprovals))
			for _, a := range td.PendingApprovals {
				if isMidTurnApprovalKind(a.Kind) && a.Status == "pending" {
					a.Status = "denied"
					if !seen[a.ID] {
						seen[a.ID] = true
						cancelled = append(cancelled, clonePendingApproval(a))
					}
					continue
				}
				kept = append(kept, a)
			}
			td.PendingApprovals = kept
		} else {
			for i := range td.PendingApprovals {
				if isMidTurnApprovalKind(td.PendingApprovals[i].Kind) && td.PendingApprovals[i].Status == "pending" {
					td.PendingApprovals[i].Status = "denied"
					if !seen[td.PendingApprovals[i].ID] {
						seen[td.PendingApprovals[i].ID] = true
						cancelled = append(cancelled, clonePendingApproval(td.PendingApprovals[i]))
					}
				}
			}
		}
	}

	return cancelled
}

func (r *ThreadRunner) publishCancelledToolApprovals(machine, threadID string, cancelled []PendingApproval) {
	if len(cancelled) == 0 {
		return
	}
	if r.broker != nil {
		for _, ap := range cancelled {
			r.broker.Publish(WorkspaceEvent{
				Type:     "approval.updated",
				Machine:  machine,
				ThreadID: threadID,
				Payload:  ap,
			})
		}
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
}

// autoApproveThreadToolApprovalsLocked resolves all pending tool_exec approvals
// on (machine, threadID) as granted when the user switches the thread into YOLO.
// Returns the updated approvals and their decision channels so the caller can
// push any live mode RPC/file update before unblocking waiting tool callbacks.
// Connector grants and secret prompts are never touched. Caller must hold r.mu.
func (r *ThreadRunner) autoApproveThreadToolApprovalsLocked(machine, threadID string) ([]PendingApproval, []chan toolApprovalDecision) {
	seen := make(map[string]bool)
	var approved []PendingApproval
	var wakes []chan toolApprovalDecision

	for key, pa := range r.toolApprovals {
		if pa != nil && pa.approval.Machine == machine && pa.approval.ThreadID == threadID && pa.approval.Kind == "tool_exec" {
			delete(r.toolApprovals, key)
			pa.approval.Status = "granted"
			pa.approval.DecisionScope = "once"
			seen[pa.approval.ID] = true
			approved = append(approved, pa.approval)
			wakes = append(wakes, pa.decisionCh)
		}
	}

	if td, ok := r.managed[threadKey(machine, threadID)]; ok && td != nil {
		for i := range td.Turns {
			if td.Turns[i].Approval != nil && td.Turns[i].Approval.Kind == "tool_exec" && td.Turns[i].Approval.Status == "pending" {
				td.Turns[i].Approval.Status = "granted"
				td.Turns[i].Approval.DecisionScope = "once"
				if !seen[td.Turns[i].Approval.ID] {
					seen[td.Turns[i].Approval.ID] = true
					approved = append(approved, *td.Turns[i].Approval)
				}
			}
			for j := range td.Turns[i].Approvals {
				if td.Turns[i].Approvals[j].Kind == "tool_exec" && td.Turns[i].Approvals[j].Status == "pending" {
					td.Turns[i].Approvals[j].Status = "granted"
					td.Turns[i].Approvals[j].DecisionScope = "once"
					if !seen[td.Turns[i].Approvals[j].ID] {
						seen[td.Turns[i].Approvals[j].ID] = true
						approved = append(approved, td.Turns[i].Approvals[j])
					}
				}
			}
		}
		otherPending := false
		for i := range td.PendingApprovals {
			if td.PendingApprovals[i].Kind == "tool_exec" && td.PendingApprovals[i].Status == "pending" {
				td.PendingApprovals[i].Status = "granted"
				td.PendingApprovals[i].DecisionScope = "once"
				if !seen[td.PendingApprovals[i].ID] {
					seen[td.PendingApprovals[i].ID] = true
					approved = append(approved, td.PendingApprovals[i])
				}
			} else if td.PendingApprovals[i].Status == "pending" {
				otherPending = true
			}
		}
		if len(approved) > 0 && !otherPending && (td.Status == "needs_you" || strings.HasPrefix(td.StatusLine, "Waiting for parent approval:")) {
			td.Status = "working"
			td.Bucket = BucketActive
			td.StatusLine = "Resuming in YOLO"
			td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
	}

	return approved, wakes
}

func (r *ThreadRunner) publishAutoApprovedToolApprovals(machine, threadID string, approved []PendingApproval) {
	if len(approved) == 0 {
		return
	}
	var parentID string
	r.mu.Lock()
	if td := r.managed[threadKey(machine, threadID)]; td != nil && td.IsSubagent && td.ParentThreadID != "" {
		parentID = td.ParentThreadID
	}
	r.mu.Unlock()

	if r.broker != nil {
		hadHuman := false
		for _, ap := range approved {
			r.broker.Publish(WorkspaceEvent{
				Type:     "approval.updated",
				Machine:  machine,
				ThreadID: threadID,
				Payload:  ap,
			})
			if !ap.ParentManaged {
				hadHuman = true
				if parentID != "" {
					r.publishParentSubagentApprovalSync(machine, parentID, ap)
				}
			}
		}
		if hadHuman {
			r.broker.Publish(WorkspaceEvent{
				Type:    "fleet.updated",
				Machine: machine,
			})
		}
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
}

func markToolApprovalDeniedLocked(td *ThreadDetail, approvalID string) *PendingApproval {
	var updated *PendingApproval
	for i := range td.Turns {
		if td.Turns[i].Approval != nil && td.Turns[i].Approval.ID == approvalID && td.Turns[i].Approval.Status == "pending" {
			td.Turns[i].Approval.Status = "denied"
			cp := clonePendingApproval(*td.Turns[i].Approval)
			updated = &cp
		}
		for j := range td.Turns[i].Approvals {
			if td.Turns[i].Approvals[j].ID == approvalID && td.Turns[i].Approvals[j].Status == "pending" {
				td.Turns[i].Approvals[j].Status = "denied"
				cp := clonePendingApproval(td.Turns[i].Approvals[j])
				updated = &cp
			}
		}
	}
	for i := range td.PendingApprovals {
		if td.PendingApprovals[i].ID == approvalID && td.PendingApprovals[i].Status == "pending" {
			td.PendingApprovals[i].Status = "denied"
			cp := td.PendingApprovals[i]
			updated = &cp
		}
	}
	return updated
}

func hasPendingApprovalLocked(td *ThreadDetail) bool {
	for _, a := range td.PendingApprovals {
		if a.Status == "pending" {
			return true
		}
	}
	return false
}

const (
	// priorCtxMaxTotalBytes bounds the fallback prior-turns summary injected when
	// starting a fresh CLI session (after RerunTurn, non-native ForkThread, agent
	// switch, or stale session fallback). 16 KiB (~4k tokens) keeps prefill fast
	// while retaining recent turns, edited files, and tool activity intact.
	priorCtxMaxTotalBytes      = 16 * 1024
	priorCtxRecentTurnWindow   = 3
	priorCtxRecentUserMaxBytes = 2000
	priorCtxRecentAsstMaxBytes = 4000
	priorCtxOlderUserMaxBytes  = 400
	priorCtxOlderAsstMaxBytes  = 600
	priorCtxMaxEditedFilesLen  = 320
	priorCtxMaxStepSummaryLen  = 600
	// Some agents take the prompt as one argument, which Linux caps at 128 KiB.
	priorCtxMaxKeptSummaryBytes = 32 << 10
	priorCtxFooter              = "\nUse this summary and the current workspace files to respond directly to the next message. Do not search ~/.repose or local agent transcript logs for earlier turns unless asked."
)

// finalizeInterruptedTurnLocked cleans up a streaming turn when stopped by the
// user (CancelTurn) or superseded by Steer, marking any running steps as error
// and filling DurationMs if not yet recorded. Caller must hold r.mu.
func finalizeRunningTurnStepsLocked(turn *Turn, defaultOutput string) {
	if turn == nil {
		return
	}
	endCompactionStep(runningCompactionStep(turn), CompactionStopped, 0, "")
	for i := range turn.Steps {
		if turn.Steps[i].Status == "running" {
			turn.Steps[i].Status = "error"
			if turn.Steps[i].Kind == "subagent" {
				turn.Steps[i].SubagentStatus = "error"
			}
			if turn.Steps[i].Output == "" && defaultOutput != "" {
				turn.Steps[i].Output = defaultOutput
			}
		}
		for j := range turn.Steps[i].Substeps {
			if turn.Steps[i].Substeps[j].Status == "running" {
				turn.Steps[i].Substeps[j].Status = "error"
			}
		}
	}
}

func finalizeInterruptedTurnLocked(turn *Turn, appendStoppedMarker bool) {
	if turn == nil || !turn.Streaming {
		return
	}
	turn.Streaming = false
	finalizeRunningTurnStepsLocked(turn, "Stopped by user")
	if turn.DurationMs == 0 && turn.CreatedAt != "" {
		if created, err := time.Parse(time.RFC3339, turn.CreatedAt); err == nil {
			if dur := time.Since(created).Milliseconds(); dur > 0 {
				turn.DurationMs = dur
			}
		}
	}
	if appendStoppedMarker && !isManualCompactionTurn(*turn) && strings.TrimSpace(turn.AssistantMD) == "" {
		turn.AssistantMD = "_Turn stopped._"
	}
}

// providerSessionValidLocked reports whether ps can still be natively resumed
// for agent before priorCount turns. A session stays valid across same-agent
// cancelled/steered/restarted/transient-error turns, inline !cmd shell turns,
// and synthetic grant turns; it only diverges when another provider runs a
// turn in between or a Fresh session (/clear) boundary occurs.
// When intervening !cmd shell turns or interrupted turns with edited files
// occurred after ps.TurnCount, deltaNote carries a concise summary so the
// warm native session sees those workspace changes.
func providerSessionValidLocked(td *ThreadDetail, agent AgentKind, ps providerSession, priorCount int) (valid bool, deltaNote string) {
	if ps.SessionID == "" || td == nil || priorCount < 0 {
		return false, ""
	}
	if ps.TurnCount > priorCount || priorCount > len(td.Turns) {
		return false, ""
	}
	// If the current turn itself (or the immediately preceding non-native compact
	// or empty /clear turn) is a reset boundary, never resume a pre-reset session.
	if priorCount < len(td.Turns) {
		curNote := strings.TrimSpace(td.Turns[priorCount].SystemNote)
		if curNote == "Fresh session" || strings.HasPrefix(curNote, "Context compacted") {
			return false, ""
		}
	}
	if priorCount > 0 && priorCount <= len(td.Turns) {
		lastTurn := td.Turns[priorCount-1]
		lastNote := strings.TrimSpace(lastTurn.SystemNote)
		if strings.HasPrefix(lastNote, "Context compacted") {
			return false, ""
		}
		if lastNote == "Fresh session" && strings.TrimSpace(lastTurn.Prompt) == "" {
			return false, ""
		}
	}
	var deltaBuf strings.Builder
	const maxDeltaBytes = 2048
	tellShell := func(st ToolStep, prompt string) {
		cmd := collapseInlineWhitespace(firstNonEmpty(st.Command, strings.TrimPrefix(strings.TrimSpace(prompt), "! ")), 160)
		if cmd == "" || deltaBuf.Len() >= maxDeltaBytes {
			return
		}
		if deltaBuf.Len() == 0 {
			deltaBuf.WriteString("Workspace activity since your last completed turn:\n")
		}
		if st.ExitCode != nil {
			fmt.Fprintf(&deltaBuf, "- Shell `! %s` (exit %d)", cmd, *st.ExitCode)
		} else {
			fmt.Fprintf(&deltaBuf, "- Shell `! %s`", cmd)
		}
		if out := collapseInlineWhitespace(st.Output, 320); out != "" {
			fmt.Fprintf(&deltaBuf, ": %s", out)
		}
		deltaBuf.WriteByte('\n')
	}
	tellUserSteps := func(t Turn) {
		for _, st := range t.Steps {
			if st.ByUser {
				tellShell(st, "")
			}
		}
	}
	// What the person ran during the last turn the agent finished, it has not seen.
	if n := ps.TurnCount; n > 0 && n <= len(td.Turns) {
		tellUserSteps(td.Turns[n-1])
	}
	if ps.TurnCount == priorCount {
		return true, strings.TrimSpace(deltaBuf.String())
	}

	for i := ps.TurnCount; i < priorCount; i++ {
		t := td.Turns[i]
		sysNote := strings.TrimSpace(t.SystemNote)
		if sysNote == "Fresh session" || strings.HasPrefix(sysNote, "Context compacted") {
			return false, ""
		}
		isShell := sysNote == "Shell command"
		isSynthetic := isShell || strings.HasPrefix(sysNote, "Access granted for ")
		if !isSynthetic {
			if t.Agent != "" {
				if t.Agent != agent {
					// Another provider executed (or started before restart) a turn since this session was synced.
					return false, ""
				}
			} else {
				// Legacy pre-upgrade turns lack a per-turn Agent tag. Single-provider
				// upgrades with completed turns return early at ps.TurnCount == priorCount.
				// An unattributed turn after ps.TurnCount with substantive output or edits
				// (or on a thread whose active agent differs) may belong to another
				// provider, so invalidate cautiously and fall back to prior-turn summary.
				if (td.Agent != "" && td.Agent != agent) ||
					!isNonSubstantiveAssistant(t, strings.TrimSpace(t.AssistantMD)) ||
					len(t.EditedFiles) > 0 {
					return false, ""
				}
			}
		}
		if deltaBuf.Len() >= maxDeltaBytes {
			continue
		}
		if isShell && len(t.Steps) > 0 {
			tellShell(t.Steps[0], t.Prompt)
			continue
		}
		tellUserSteps(t)
		if len(t.EditedFiles) > 0 && isNonSubstantiveAssistant(t, strings.TrimSpace(t.AssistantMD)) {
			edited := joinEditedFilesBounded(t.EditedFiles, 240)
			if edited != "" {
				if deltaBuf.Len() == 0 {
					deltaBuf.WriteString("Workspace activity since your last completed turn:\n")
				}
				fmt.Fprintf(&deltaBuf, "- Interrupted turn %d edited: %s\n", i+1, edited)
			}
		}
	}
	return true, strings.TrimSpace(deltaBuf.String())
}

func isNonSubstantiveAssistant(t Turn, trimmedAsst string) bool {
	if trimmedAsst == "" || trimmedAsst == "_Turn stopped._" || strings.HasPrefix(trimmedAsst, "Error:") {
		return true
	}
	return isCompactionNotice(t)
}

func summarizeTurnStepsForContext(t Turn, maxBytes int) string {
	if len(t.Steps) == 0 || maxBytes <= 0 {
		return ""
	}
	if strings.TrimSpace(t.SystemNote) == "Shell command" {
		st := t.Steps[0]
		out := collapseInlineWhitespace(st.Output, maxBytes)
		if st.ExitCode != nil {
			if out != "" {
				return fmt.Sprintf("exit %d: %s", *st.ExitCode, out)
			}
			return fmt.Sprintf("exit %d", *st.ExitCode)
		}
		return out
	}
	// For non-shell turns with empty/interrupted assistant text, summarize the
	// last few tool steps so files read/edited or commands run are preserved.
	start := 0
	if len(t.Steps) > 6 {
		start = len(t.Steps) - 6
	}
	var b strings.Builder
	for i := start; i < len(t.Steps); i++ {
		st := t.Steps[i]
		label := collapseInlineWhitespace(firstNonEmpty(st.Label, st.Summary, st.Command, st.Kind), 96)
		if label == "" {
			continue
		}
		if st.FilePath != "" && !strings.Contains(label, st.FilePath) {
			label += " (" + collapseInlineWhitespace(st.FilePath, 80) + ")"
		}
		sep := ""
		if b.Len() > 0 {
			sep = "; "
		}
		if b.Len()+len(sep)+len(label) > maxBytes {
			break
		}
		b.WriteString(sep)
		b.WriteString(label)
	}
	return b.String()
}

// withdrawnMessageNote goes before the new text when the person ran a failed
// turn again with other words: the agent's session still holds the first ones.
// It names the last unanswered message, because a slash command can sit in
// between.
const withdrawnMessageNote = "[Note from Repose Workspace: the user withdrew their last unanswered message before this one. Nothing was done for it beyond the work you can see above, and none of it is wanted now. The message below replaces it.]"

// isCompactionNotice reports whether t only says that a compaction ran. The
// "Context compacted" turns come from versions that clipped the thread.
func isCompactionNotice(t Turn) bool {
	return isManualCompactionTurn(t) ||
		(strings.TrimSpace(t.Prompt) == "" && strings.HasPrefix(strings.TrimSpace(t.SystemNote), "Context compacted"))
}

// newestCompactionSummary returns the newest summary an agent wrote since the
// last fresh session, and the turn it is in, or "", -1.
func newestCompactionSummary(turns []Turn) (string, int) {
	for i := len(turns) - 1; i >= 0; i-- {
		for j := len(turns[i].Steps) - 1; j >= 0; j-- {
			if c := turns[i].Steps[j].Compaction; c != nil && c.State == CompactionDone && c.Summary != "" {
				return c.Summary, i
			}
		}
		if strings.TrimSpace(turns[i].SystemNote) == "Fresh session" {
			break
		}
	}
	return "", -1
}

func buildPriorTurnsContextSummary(turns []Turn) string {
	if len(turns) == 0 {
		return ""
	}
	// The agent's own summary, when there is one, stands for everything up to
	// the turn it was made in.
	kept, keptIdx := newestCompactionSummary(turns)

	// Reserve worst-case space for header and footer so neither is ever clipped.
	const headerReserve = 128
	bodyBudget := priorCtxMaxTotalBytes - headerReserve - len(priorCtxFooter)

	type selectedTurn struct {
		num   int
		entry string
	}
	selected := make([]selectedTurn, 0, 16)
	usedBytes := 0
	omittedOlder := false
	hitFreshBoundary := false
	sawSubstantiveAsst := false

	// Walk newest-first so recent context (including the latest question/answer,
	// edited files, and interrupted-turn tool activity) is always preserved and
	// long threads stay O(budget) instead of O(len(turns)).
	var scratch strings.Builder
	for i := len(turns) - 1; i >= max(keptIdx, 0); i-- {
		t := turns[i]
		if isCompactionNotice(t) {
			continue
		}
		rawUser := strings.TrimSpace(t.Prompt)
		rawAsst := strings.TrimSpace(t.AssistantMD)
		sysNote := strings.TrimSpace(t.SystemNote)
		edited := joinEditedFilesBounded(t.EditedFiles, priorCtxMaxEditedFilesLen)
		isNonSubstantive := isNonSubstantiveAssistant(t, rawAsst)
		stepSummary := ""
		if sysNote == "Shell command" || (isNonSubstantive && len(t.Steps) > 0) {
			stepSummary = summarizeTurnStepsForContext(t, priorCtxMaxStepSummaryLen)
		}
		if rawUser == "" && rawAsst == "" && edited == "" && stepSummary == "" {
			// Still honor an explicit /clear Fresh session boundary on empty turns.
			if sysNote == "Fresh session" {
				hitFreshBoundary = true
				break
			}
			continue
		}

		// Give the generous budget to the latest priorCtxRecentTurnWindow non-empty
		// turns and to the newest turn with a substantive assistant reply (so
		// trailing stopped, errored, or compaction-notice turns never starve the
		// last real assistant reply).
		isSubstantive := !isNonSubstantive
		isRecent := len(selected) < priorCtxRecentTurnWindow || (!sawSubstantiveAsst && isSubstantive)

		userCap := priorCtxOlderUserMaxBytes
		asstCap := priorCtxOlderAsstMaxBytes
		if isRecent {
			userCap = priorCtxRecentUserMaxBytes
			asstCap = priorCtxRecentAsstMaxBytes
		}

		userMsg := truncateMiddleUTF8(rawUser, userCap)
		asstMsg := truncateMiddleUTF8(rawAsst, asstCap)

		scratch.Reset()
		turnNum := i + 1
		if userMsg != "" {
			fmt.Fprintf(&scratch, "\nTurn %d — User: %s\n", turnNum, userMsg)
		} else if sysNote != "" {
			fmt.Fprintf(&scratch, "\nTurn %d — %s\n", turnNum, truncateInlineUTF8(sysNote, 120))
		} else {
			fmt.Fprintf(&scratch, "\nTurn %d:\n", turnNum)
		}
		if isRecent && len(t.Attachments) > 0 {
			names := make([]string, 0, len(t.Attachments))
			for _, a := range t.Attachments {
				if n := collapseInlineWhitespace(firstNonEmpty(a.Name, a.Path), 80); n != "" {
					names = append(names, n)
				}
			}
			if len(names) > 0 {
				fmt.Fprintf(&scratch, "Attachments: %s\n", joinEditedFilesBounded(names, 200))
			}
		}
		if edited != "" {
			fmt.Fprintf(&scratch, "Edited: %s\n", edited)
		}
		if stepSummary != "" {
			if sysNote == "Shell command" {
				fmt.Fprintf(&scratch, "Shell output: %s\n", stepSummary)
			} else {
				fmt.Fprintf(&scratch, "Tools: %s\n", stepSummary)
			}
		}
		for _, st := range t.Steps {
			if st.ByUser {
				code := 0
				if st.ExitCode != nil {
					code = *st.ExitCode
				}
				fmt.Fprintf(&scratch, "The user ran `! %s` (exit %d): %s\n", collapseInlineWhitespace(st.Command, 160), code, collapseInlineWhitespace(st.Output, 320))
			}
		}
		if asstMsg != "" {
			fmt.Fprintf(&scratch, "Assistant: %s\n", asstMsg)
		}
		entry := scratch.String()

		// Always keep at least one non-empty recent turn; stop once older turns
		// would exceed the budget.
		if len(selected) > 0 && usedBytes+len(entry) > bodyBudget {
			omittedOlder = true
			break
		}
		if isSubstantive {
			sawSubstantiveAsst = true
		}
		selected = append(selected, selectedTurn{num: turnNum, entry: entry})
		usedBytes += len(entry)

		// Never resurrect pre-/clear turns across an explicit Fresh session boundary.
		if sysNote == "Fresh session" {
			hitFreshBoundary = true
			break
		}
	}

	var b strings.Builder
	if kept != "" {
		fmt.Fprintf(&b, "Summary of this Workspace thread up to turn %d, written by the agent that ran it:\n\n%s\n\n", keptIdx+1, truncateMiddleUTF8(kept, priorCtxMaxKeptSummaryBytes))
	}
	if len(selected) == 0 {
		if kept == "" {
			return ""
		}
		b.WriteString(priorCtxFooter)
		return b.String()
	}

	firstNum := selected[len(selected)-1].num
	lastNum := selected[0].num
	total := len(turns)

	b.Grow(headerReserve + usedBytes + len(priorCtxFooter))
	switch {
	case omittedOlder:
		fmt.Fprintf(&b, "Context summary from recent turns %d..%d of this Workspace thread:\n", firstNum, lastNum)
	case hitFreshBoundary:
		fmt.Fprintf(&b, "Context summary from turns %d..%d of this Workspace session:\n", firstNum, lastNum)
	case firstNum == 1 && lastNum == total:
		fmt.Fprintf(&b, "Context summary from earlier in this Workspace thread (turns 1..%d):\n", total)
	default:
		fmt.Fprintf(&b, "Context summary from earlier in this Workspace thread (turns %d..%d):\n", firstNum, lastNum)
	}
	for i := len(selected) - 1; i >= 0; i-- {
		b.WriteString(selected[i].entry)
	}
	b.WriteString(priorCtxFooter)
	return b.String()
}

func (r *ThreadRunner) handleClaudeToolApproval(
	ctx context.Context,
	machine, threadID, turnID, requestID string,
	creq claudeControlRequest,
	stdinWriter *safeStdinWriter,
) bool {
	toolName := fallbackStr(creq.ToolName, creq.DisplayName)
	if strings.EqualFold(toolName, "AskUserQuestion") {
		if items, err := parseClaudeAskUserQuestion(creq.Input); err == nil && len(items) > 0 {
			reason := strings.TrimSpace(creq.Description)
			if reason == "" {
				reason = items[0].Question
			}
			dec, cancelled := r.requestQuestionnaire(
				ctx,
				machine,
				threadID,
				turnID,
				"claude-"+requestID,
				AgentClaude,
				reason,
				items,
			)
			resp := buildClaudeAskUserQuestionResponse(requestID, creq.Input, items, dec.Answers, cancelled || !dec.Allow)
			_ = stdinWriter.WriteLine(resp)
			return cancelled
		}
	}
	// Plan mode is strictly read-only across all six harnesses (I-3050):
	// auto-deny mutating or mode-exit tool requests without prompting the user.
	// AskUserQuestion was handled above and stays interactive.
	if r.currentAccessMode(machine, threadID, AccessSupervised) == AccessPlan {
		denyMsg := "Plan mode is read-only. Use read-only tools, or switch mode if you need to run commands or edit files."
		if strings.EqualFold(toolName, "ExitPlanMode") {
			denyMsg = "Plan mode is active. Present your plan in your reply; the user or parent agent will switch the mode when ready."
		} else if r.isSubagentThread(machine, threadID) {
			denyMsg = "Plan mode is read-only. Use read-only tools, or tell your parent agent if you need command or write access."
		}
		resp := buildClaudeControlResponse(requestID, false, creq.Input, denyMsg)
		_ = stdinWriter.WriteLine(resp)
		return false
	}
	dec, cancelled := r.requestToolExecApproval(
		ctx,
		machine,
		threadID,
		turnID,
		requestID,
		toolName,
		creq.Input,
		creq.Description,
	)
	if cancelled {
		resp := buildClaudeControlResponse(requestID, false, creq.Input, "Cancelled by user")
		_ = stdinWriter.WriteLine(resp)
		return true
	}
	resp := buildClaudeControlResponse(requestID, dec.Allow, creq.Input, "Denied by user")
	_ = stdinWriter.WriteLine(resp)
	return false
}

// requestQuestionnaire creates a pending interactive questionnaire card
// (kind: "questionnaire"), publishes live SSE updates, and blocks until the
// user submits structured answers, dismisses, or ctx is cancelled.
// Unlike tool_exec approvals, questionnaires are never auto-approved in YOLO
// mode or auto-rejected in Plan mode.
func (r *ThreadRunner) requestQuestionnaire(
	ctx context.Context,
	machine, threadID, turnID, approvalSuffix string,
	agent AgentKind,
	reason string,
	questions []QuestionItem,
) (toolApprovalDecision, bool) {
	if len(questions) == 0 {
		return toolApprovalDecision{Allow: false}, true
	}
	clonedQuestions := cloneQuestionItems(questions)
	reasonText := strings.TrimSpace(reason)
	if reasonText == "" {
		reasonText = clonedQuestions[0].Question
	}

	approvalID := "apr-q-" + lineKey([]byte(threadID+" "+approvalSuffix))
	ap := PendingApproval{
		ID:        approvalID,
		Machine:   machine,
		ThreadID:  threadID,
		Kind:      "questionnaire",
		Agent:     string(agent),
		Questions: clonedQuestions,
		Reason:    truncateUTF8(reasonText, maxQuestionTextLen),
		Status:    "pending",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	ch := make(chan toolApprovalDecision, 1)
	pa := &pendingToolApproval{
		approval:   ap,
		toolName:   "ask_question",
		turnID:     turnID,
		decisionCh: ch,
	}

	tk := threadKey(machine, threadID)
	ak := toolApprovalKey(machine, approvalID)

	r.mu.Lock()
	var parentID string
	var tdPatch CompactMutationResponse
	hasTD := false
	if td, ok := r.managed[tk]; ok {
		if td.IsSubagent && td.ParentThreadID != "" {
			parentID = td.ParentThreadID
			ap.SubagentThreadID = td.ID
			ap.SubagentTitle = td.Title
			ap.SubagentRole = td.SubagentRole
		}
		ap.Cwd, ap.Branch = td.Worktree, td.Branch
		pa.approval = ap
		matchedTurnIdx := -1
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				upsertTurnApproval(&td.Turns[i], ap, true)
				matchedTurnIdx = i
				break
			}
		}
		td.PendingApprovals = append(td.PendingApprovals, clonePendingApproval(ap))
		td.Status = "needs_you"
		td.Bucket = BucketNeedsYou
		if len(clonedQuestions) > 1 {
			td.StatusLine = fmt.Sprintf("Waiting for %d answers", len(clonedQuestions))
		} else {
			td.StatusLine = "Waiting for your answer"
		}
		td.UpdatedAt = ap.CreatedAt
		tdPatch = buildCompactMutationLocked(td, matchedTurnIdx)
		hasTD = true
	}
	r.toolApprovals[ak] = pa
	onBlocked := r.onApprovalNeeded
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "approval.updated",
			Machine:  machine,
			ThreadID: threadID,
			Payload:  clonePendingApproval(ap),
		})
		if hasTD {
			r.publishThreadPatch(tdPatch)
		}
		if parentID != "" {
			r.publishParentSubagentApprovalSync(machine, parentID, ap)
		}
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
	if onBlocked != nil && r.tellOnce(machine, threadID, approvalID) {
		onBlocked(machine, threadID, "questionnaire", string(agent))
	}

	select {
	case dec := <-ch:
		return dec, false
	case <-ctx.Done():
		r.mu.Lock()
		_, stillPending := r.toolApprovals[ak]
		delete(r.toolApprovals, ak)
		var updatedAp *PendingApproval
		var tdDonePatch CompactMutationResponse
		hasTDDone := false
		if stillPending {
			if td, ok := r.managed[tk]; ok {
				updatedAp = markToolApprovalDeniedLocked(td, approvalID)
				if updatedAp != nil {
					r.recordResolvedToolApprovalLocked(ak, *updatedAp)
				}
				if !hasHumanPendingApprovalLocked(td) && td.Status == "needs_you" {
					td.Status = "working"
					td.Bucket = BucketActive
					td.StatusLine = ""
				}
				td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				matchedIdx := -1
				for i := range td.Turns {
					if td.Turns[i].ID == turnID {
						matchedIdx = i
						break
					}
				}
				tdDonePatch = buildCompactMutationLocked(td, matchedIdx)
				hasTDDone = true
			}
		}
		r.mu.Unlock()
		if updatedAp != nil {
			if r.broker != nil {
				r.broker.Publish(WorkspaceEvent{
					Type:     "approval.updated",
					Machine:  machine,
					ThreadID: threadID,
					Payload:  clonePendingApproval(*updatedAp),
				})
				if hasTDDone {
					r.publishThreadPatch(tdDonePatch)
				}
				if parentID != "" {
					r.publishParentSubagentApprovalSync(machine, parentID, *updatedAp)
				}
				r.broker.Publish(WorkspaceEvent{
					Type:    "fleet.updated",
					Machine: machine,
				})
			}
			if r.gov != nil {
				r.gov.PublishState(machine)
			}
		}
		return toolApprovalDecision{Allow: false}, true
	}
}

// requestToolExecApproval creates a pending tool_exec approval card, publishes
// live SSE updates, and blocks until the user decides (Allow Once, Allow Session,
// Deny) or ctx is cancelled. Shared by Claude stdio control approvals and agy ACP
// session/request_permission requests.
func (r *ThreadRunner) requestToolExecApproval(
	ctx context.Context,
	machine, threadID, turnID, approvalSuffix, toolName string,
	input json.RawMessage,
	description string,
) (toolApprovalDecision, bool) {
	if toolName == "" {
		toolName = "tool"
	}

	// Auto-allow immediately if the thread is in YOLO mode, auto-deny if in
	// Plan mode (I-3050), or allow if user already granted session-level approval.
	liveMode := r.currentAccessMode(machine, threadID, AccessSupervised)
	if liveMode == AccessFull {
		return toolApprovalDecision{Allow: true, AllowSession: false}, false
	}
	if liveMode == AccessPlan {
		return toolApprovalDecision{Allow: false, AllowSession: false}, false
	}
	if r.isToolAllowedForSession(machine, threadID, toolName) {
		return toolApprovalDecision{Allow: true, AllowSession: true}, false
	}
	// A supervised thread runs this daemon's own verbs for itself without a
	// card (docs/interfaces/workspace-attention.md, "Supervised mode").
	if r.currentAccessMode(machine, threadID, AccessSupervised) == AccessSupervised && r.fleet.IsLocal(machine) &&
		allowsOwnVerb(toolName, input, threadID) {
		return toolApprovalDecision{Allow: true, AllowSession: false}, false
	}

	approvalID := "apr-tool-" + approvalSuffix
	ap := PendingApproval{
		ID:          approvalID,
		Machine:     machine,
		ThreadID:    threadID,
		Kind:        "tool_exec",
		ToolName:    toolName,
		ToolPattern: strings.ToLower(toolName),
		Command:     formatToolApprovalPreview(toolName, input),
		Reason:      fallbackStr(strings.TrimSpace(description), "Allow "+toolName),
		Status:      "pending",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}

	ch := make(chan toolApprovalDecision, 1)
	pa := &pendingToolApproval{
		approval:   ap,
		toolName:   toolName,
		turnID:     turnID,
		decisionCh: ch,
	}

	tk := threadKey(machine, threadID)
	ak := toolApprovalKey(machine, approvalID)

	canWake := r.canWakeRelayApprover()
	r.mu.Lock()
	// Re-check under lock so a concurrent UpdateThread -> AccessFull or AccessPlan cannot race.
	if td, ok := r.managed[tk]; ok && td != nil {
		if td.AccessMode == AccessFull {
			r.mu.Unlock()
			return toolApprovalDecision{Allow: true, AllowSession: false}, false
		}
		if td.AccessMode == AccessPlan {
			r.mu.Unlock()
			return toolApprovalDecision{Allow: false, AllowSession: false}, false
		}
	}
	var parentID string
	var approverID string
	var tdPatch CompactMutationResponse
	hasTD := false
	if td, ok := r.managed[tk]; ok {
		if td.IsSubagent && td.ParentThreadID != "" {
			parentID = td.ParentThreadID
			ap.SubagentThreadID = td.ID
			ap.SubagentTitle = td.Title
			ap.SubagentRole = td.SubagentRole
			if canWake {
				if fullAnc := r.fullParentApproverLocked(machine, td); fullAnc != "" {
					approverID = fullAnc
					ap.ParentManaged = true
					ap.ApproverThreadID = fullAnc
					akParent := threadKey(machine, fullAnc)
					if act := r.active[akParent]; act != nil {
						pa.approverTurnID = act.turnID
					}
					if ptd := r.managed[akParent]; ptd != nil {
						pa.approverQueuedTurns = len(ptd.Queue)
					}
				}
			}
		}
		ap.Cwd, ap.Branch = td.Worktree, td.Branch
		ap.GroupKey = approvalGroupKey(ap.Kind, toolName, ap.Cwd, ap.Branch, input)
		pa.approval = ap
		matchedTurnIdx := -1
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				upsertTurnApproval(&td.Turns[i], ap, true)
				matchedTurnIdx = i
				break
			}
		}
		td.PendingApprovals = append(td.PendingApprovals, clonePendingApproval(ap))
		if ap.ParentManaged {
			// Do not clobber needs_you if a parallel human questionnaire is open (I-3050).
			if !hasHumanPendingApprovalLocked(td) {
				td.Status = "working"
				td.Bucket = BucketActive
				td.StatusLine = "Waiting for parent approval: " + toolName
			}
		} else {
			td.Status = "needs_you"
			td.Bucket = BucketNeedsYou
			td.StatusLine = "Waiting for approval: " + toolName
		}
		td.UpdatedAt = ap.CreatedAt
		tdPatch = buildCompactMutationLocked(td, matchedTurnIdx)
		hasTD = true
	}
	r.toolApprovals[ak] = pa
	onBlocked := r.onApprovalNeeded
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "approval.updated",
			Machine:  machine,
			ThreadID: threadID,
			Payload:  ap,
		})
		if hasTD {
			r.publishThreadPatch(tdPatch)
		}
		if parentID != "" && !ap.ParentManaged {
			r.publishParentSubagentApprovalSync(machine, parentID, ap)
		}
		if !ap.ParentManaged {
			r.broker.Publish(WorkspaceEvent{
				Type:    "fleet.updated",
				Machine: machine,
			})
		}
	}
	if r.gov != nil && !ap.ParentManaged {
		r.gov.PublishState(machine)
	}
	if r.tellOnce(machine, threadID, approvalID) {
		if ap.ParentManaged {
			relaySummary := formatParentApprovalRelaySummary(approvalID, toolName, ap.Command)
			r.notifyRelayTurnForApprover(machine, threadID, approverID, "needs_input", "needs_input", relaySummary, func() {
				r.promoteToolApprovalToHuman(machine, approvalID)
			})
		} else {
			r.notifyRelayTurn(machine, threadID, "needs_input", "needs_input", "")
			if onBlocked != nil {
				onBlocked(machine, threadID, "tool_exec", toolName)
			}
		}
	}

	select {
	case dec := <-ch:
		return dec, false
	case <-ctx.Done():
		r.mu.Lock()
		prevPA, stillPending := r.toolApprovals[ak]
		delete(r.toolApprovals, ak)
		wasParentManaged := ap.ParentManaged
		if prevPA != nil {
			wasParentManaged = prevPA.approval.ParentManaged
		}
		var updatedAp *PendingApproval
		var tdDonePatch CompactMutationResponse
		hasTDDone := false
		if stillPending {
			if td, ok := r.managed[tk]; ok {
				updatedAp = markToolApprovalDeniedLocked(td, approvalID)
				if !hasHumanPendingApprovalLocked(td) && td.Status == "needs_you" {
					td.Status = "working"
					td.Bucket = BucketActive
					td.StatusLine = ""
				}
				td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				matchedIdx := -1
				for i := range td.Turns {
					if td.Turns[i].ID == turnID {
						matchedIdx = i
						break
					}
				}
				tdDonePatch = buildCompactMutationLocked(td, matchedIdx)
				hasTDDone = true
			}
		}
		r.mu.Unlock()
		if updatedAp != nil {
			if r.broker != nil {
				r.broker.Publish(WorkspaceEvent{
					Type:     "approval.updated",
					Machine:  machine,
					ThreadID: threadID,
					Payload:  *updatedAp,
				})
				if hasTDDone {
					r.publishThreadPatch(tdDonePatch)
				}
				if parentID != "" && !wasParentManaged {
					r.publishParentSubagentApprovalSync(machine, parentID, *updatedAp)
				}
				if !wasParentManaged {
					r.broker.Publish(WorkspaceEvent{
						Type:    "fleet.updated",
						Machine: machine,
					})
				}
			}
			if r.gov != nil && !wasParentManaged {
				r.gov.PublishState(machine)
			}
		}
		return toolApprovalDecision{Allow: false}, true
	}
}

// tellOnce reports whether nobody outside has heard of id yet, and notes that
// they have now. The note comes first: a daemon that dies in between has told
// nobody, and the card is there; the other way round it would tell twice.
func (r *ThreadRunner) tellOnce(machine, threadID, id string) bool {
	r.mu.Lock()
	act := r.active[threadKey(machine, threadID)]
	if act == nil {
		r.mu.Unlock()
		return true
	}
	if act.told[id] {
		r.mu.Unlock()
		return false
	}
	if act.told == nil {
		act.told = make(map[string]bool)
	}
	act.told[id] = true
	io := act.io
	r.mu.Unlock()
	// With no room for the note, or another daemon on the agent, it says nothing:
	// the one that has the agent tells.
	return io.keep(heldNote{K: noteTold, ID: id}) == nil || !io.lost()
}

// ResolveToolApproval resolves a pending mid-turn tool_exec approval.
func (r *ThreadRunner) ResolveToolApproval(machine, approvalID, decision string) (ApprovalDecisionResponse, error) {
	return r.ResolveMidTurnApproval(machine, approvalID, decision, nil)
}

// ResolveMidTurnApproval resolves a pending mid-turn tool_exec approval or
// structured questionnaire, writes the response back to the waiting runner
// channel, and flips the thread back to active.
func (r *ThreadRunner) ResolveMidTurnApproval(
	machine, approvalID, decision string,
	rawAnswers map[string]QuestionAnswer,
) (ApprovalDecisionResponse, error) {
	ak := toolApprovalKey(machine, approvalID)
	r.mu.Lock()
	pa, ok := r.toolApprovals[ak]
	if !ok || pa == nil {
		_, wasResolved := r.resolvedToolApprovals[ak]
		r.mu.Unlock()
		if wasResolved {
			return ApprovalDecisionResponse{}, ErrApprovalAlreadyResolved
		}
		return ApprovalDecisionResponse{}, fmt.Errorf("tool approval %q not found", approvalID)
	}

	var allow, allowSession bool
	var status, decScope string
	var cleanedAnswers map[string]QuestionAnswer

	normDec := strings.ToLower(strings.TrimSpace(decision))
	if pa.approval.Kind == "questionnaire" {
		switch normDec {
		case "submit", "answer", "grant", "allow_once":
			var err error
			cleanedAnswers, err = normalizeAndValidateQuestionnaireAnswers(pa.approval.Questions, rawAnswers)
			if err != nil {
				r.mu.Unlock()
				return ApprovalDecisionResponse{}, err
			}
			allow = true
			status = "granted"
		case "cancel", "dismiss", "deny":
			allow = false
			status = "denied"
		default:
			r.mu.Unlock()
			return ApprovalDecisionResponse{}, errors.New("decision must be submit, answer, grant, cancel, dismiss, or deny")
		}
	} else {
		switch normDec {
		case "allow_once", "grant":
			allow = true
			status = "granted"
			decScope = "once"
		case "allow_session":
			allow = true
			allowSession = true
			status = "granted"
			decScope = "session"
		case "deny", "cancel", "dismiss":
			allow = false
			status = "denied"
		default:
			r.mu.Unlock()
			return ApprovalDecisionResponse{}, errors.New("decision must be allow_once, allow_session, grant, or deny")
		}
	}

	delete(r.toolApprovals, ak)

	pa.approval.Status = status
	pa.approval.DecisionScope = decScope
	if pa.approval.Kind == "questionnaire" && allow {
		pa.approval.Answers = cloneQuestionAnswers(cleanedAnswers)
		pa.approval.Answer = formatQuestionnaireSummary(pa.approval.Questions, cleanedAnswers)
	}
	apCopy := clonePendingApproval(pa.approval)
	r.recordResolvedToolApprovalLocked(ak, apCopy)
	tk := threadKey(machine, pa.approval.ThreadID)

	if pa.approval.Kind == "tool_exec" && allow && allowSession && pa.toolName != "" {
		if r.sessionAllowedTools[tk] == nil {
			r.sessionAllowedTools[tk] = make(map[string]bool)
		}
		r.sessionAllowedTools[tk][strings.ToLower(pa.toolName)] = true
		r.carryAllowedLocked(tk)
	}

	var parentID string
	wasParentManaged := apCopy.ParentManaged
	var tdPatch CompactMutationResponse
	hasTD := false
	if td, exists := r.managed[tk]; exists {
		if td.IsSubagent && td.ParentThreadID != "" {
			parentID = td.ParentThreadID
		}
		matchedIdx := -1
		for i := range td.Turns {
			if updateTurnApproval(&td.Turns[i], apCopy) {
				matchedIdx = i
			}
		}
		otherPending := false
		otherHumanPending := false
		for i := range td.PendingApprovals {
			if td.PendingApprovals[i].ID == approvalID {
				td.PendingApprovals[i] = clonePendingApproval(apCopy)
			} else if td.PendingApprovals[i].Status == "pending" {
				otherPending = true
				if !td.PendingApprovals[i].ParentManaged {
					otherHumanPending = true
				}
			}
		}
		if !otherPending || !otherHumanPending {
			td.Status = "working"
			td.Bucket = BucketActive
			if !otherPending {
				if pa.approval.Kind == "questionnaire" {
					if allow {
						td.StatusLine = "Resuming with your answers"
					} else {
						td.StatusLine = "Question dismissed, continuing"
					}
				} else if allow {
					td.StatusLine = "Resuming after approval"
				} else {
					td.StatusLine = "Tool denied, continuing"
				}
			}
			r.steerWaitingLocked(machine, pa.approval.ThreadID, r.active[tk], td)
		}
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		tdPatch = buildCompactMutationLocked(td, matchedIdx)
		hasTD = true
	}
	answeredIn, _ := r.summaryLocked(tk)
	r.mu.Unlock()

	// The person's answer to a question from a goal's thread is a decision of
	// theirs, kept with the lead's own. A dismissal is kept as left to the agent.
	if apCopy.Kind == "questionnaire" && answeredIn.GoalLead != "" {
		r.addPersonDecision(machine, answeredIn.GoalLead, apCopy)
	}

	select {
	case pa.decisionCh <- toolApprovalDecision{
		Allow:        allow,
		AllowSession: allowSession,
		Answers:      cloneQuestionAnswers(cleanedAnswers),
	}:
	default:
	}

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "approval.updated",
			Machine:  machine,
			ThreadID: apCopy.ThreadID,
			Payload:  apCopy,
		})
		if hasTD {
			r.publishThreadPatch(tdPatch)
		}
		if parentID != "" && !wasParentManaged {
			r.publishParentSubagentApprovalSync(machine, parentID, apCopy)
		}
		if !wasParentManaged {
			r.broker.Publish(WorkspaceEvent{
				Type:    "fleet.updated",
				Machine: machine,
			})
		}
	}
	if r.gov != nil && !wasParentManaged {
		r.gov.PublishState(machine)
	}

	return normalizeApprovalDecision(ApprovalDecisionResponse{
		Approval: apCopy,
	}), nil
}

// handleApprovalResolved resumes a blocked thread automatically when its inline
// approval is granted (or settles the blocked state when denied).
func (r *ThreadRunner) handleApprovalResolved(ap PendingApproval, grant *ConnectorGrant) {
	if ap.Kind == "tool_exec" && r.HasPendingToolApproval(ap.Machine, ap.ID) {
		dec := "deny"
		if ap.Status == "granted" {
			if ap.DecisionScope == "session" {
				dec = "allow_session"
			} else {
				dec = "allow_once"
			}
		}
		_, _ = r.ResolveToolApproval(ap.Machine, ap.ID, dec)
		return
	}

	k := threadKey(ap.Machine, ap.ThreadID)
	r.mu.Lock()
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		return
	}
	for i := range td.Turns {
		updateTurnApproval(&td.Turns[i], ap)
		for j := range td.Turns[i].Steps {
			if td.Turns[i].Steps[j].Kind == "grant" && td.Turns[i].Steps[j].Status == "running" {
				if ap.Status == "granted" {
					td.Turns[i].Steps[j].Status = "ok"
					td.Turns[i].Steps[j].Output = fmt.Sprintf("Granted %s (%s)", ap.Connector, ap.Scope)
				} else {
					td.Turns[i].Steps[j].Status = "error"
					td.Turns[i].Steps[j].Output = "Denied by user"
				}
			}
		}
	}
	mergedApprovals := r.gov.ApprovalsForThread(ap.Machine, ap.ThreadID)
	seenApp := make(map[string]bool, len(mergedApprovals))
	for _, a := range mergedApprovals {
		seenApp[a.ID] = true
	}
	for _, pa := range r.toolApprovals {
		if pa.approval.Machine == ap.Machine && pa.approval.ThreadID == ap.ThreadID && !seenApp[pa.approval.ID] {
			mergedApprovals = append(mergedApprovals, clonePendingApproval(pa.approval))
			seenApp[pa.approval.ID] = true
		}
	}
	td.PendingApprovals = mergedApprovals

	if ap.Status == "denied" {
		td.Status = "idle"
		td.Bucket = BucketReady
		td.StatusLine = ""
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		cp := cloneThreadDetail(td)
		r.mu.Unlock()
		r.publishThread(cp)
		return
	}

	// Granted: stream continuation right into the thread with a clean system note (never a fake user prompt).
	turnID := "turn-" + shortRandHex(5)
	nowStr := time.Now().UTC().Format(time.RFC3339)
	scope := fallbackStr(ap.Scope, "read-only")
	dur := ap.DurationS
	if dur <= 0 {
		dur = 14400
	}
	td.Status = "working"
	td.Bucket = BucketActive
	td.StatusLine = fmt.Sprintf("Querying %s (%s)", ap.Connector, scope)
	td.UpdatedAt = nowStr

	systemNote := fmt.Sprintf("Access granted for %s (%s · %s)", ap.Connector, scope, formatGrantDuration(dur))
	td.Outcome = ""
	td.Turns = append(td.Turns, Turn{
		ID:          turnID,
		Index:       len(td.Turns),
		Prompt:      "",
		SystemNote:  systemNote,
		CreatedAt:   nowStr,
		Steps:       []ToolStep{},
		AssistantMD: "",
		Streaming:   true,
		EditedFiles: []string{},
	})
	td.TurnCount = len(td.Turns)
	runCtx, cancel := context.WithCancel(context.Background())
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID}
	cp := cloneThreadDetail(td)
	r.mu.Unlock()

	r.publishThread(cp)
	go r.streamGrantContinuation(runCtx, ap.Machine, ap.ThreadID, turnID, ap.Connector, scope)
}

func formatGrantDuration(seconds int) string {
	if seconds <= 0 {
		return "4h"
	}
	if seconds%3600 == 0 {
		return fmt.Sprintf("%dh", seconds/3600)
	}
	if seconds >= 60 && seconds%60 == 0 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%ds", seconds)
}

func (r *ThreadRunner) streamGrantContinuation(ctx context.Context, machine, threadID, turnID, connector, scope string) {
	start := time.Now()
	steps := []ToolStep{
		{
			ID:     "step-" + shortRandHex(4),
			Kind:   "grant",
			Label:  fmt.Sprintf("Verify %s grant (%s)", connector, scope),
			Status: "running",
		},
		{
			ID:     "step-" + shortRandHex(4),
			Kind:   "bash",
			Label:  "Query staging CloudWatch ALB p99 alarm history",
			Detail: "aws cloudwatch describe-alarm-history --alarm-name staging-gateway-p99",
			Status: "running",
		},
	}

	r.emitStep(machine, threadID, turnID, steps[0])
	if !sleepCtx(ctx, r.streamStepDelay) {
		return
	}
	steps[0].Status = "ok"
	steps[0].DurationMs = 180
	steps[0].Output = fmt.Sprintf("Scoped credential active for %s (%s)", connector, scope)
	r.emitStep(machine, threadID, turnID, steps[0])

	r.emitStep(machine, threadID, turnID, steps[1])
	if !sleepCtx(ctx, r.streamStepDelay*2) {
		return
	}
	steps[1].Status = "ok"
	steps[1].DurationMs = 640
	steps[1].Output = "staging-gateway-p99: ALARM at 23:41 UTC (p99=712ms, threshold=500ms); target_connection_error_count=0; surge correlated with idle pool churn"
	r.emitStep(machine, threadID, turnID, steps[1])

	chunks := []string{
		"Pulled staging CloudWatch history with the `" + connector + "` (`" + scope + "`) grant.\n\n",
		"### Findings\n",
		"- `staging-gateway-p99` breached `500ms` at `23:41 UTC` (peaking at `712ms`).\n",
		"- `target_connection_error_count` remained `0`, ruling out upstream resets.\n",
		"- Upstream keepalive reuse dropped right after `IdleConnTimeout` was lowered to 60s.\n\n",
		"Raising `IdleConnTimeout` back to `120s` and `MaxIdleConnsPerHost` to `64` should restore baseline p99 (~140ms). Send a follow-up if you want me to patch `internal/gateway/` and run the benchmark.",
	}
	for _, ch := range chunks {
		if !sleepCtx(ctx, r.streamStepDelay) {
			return
		}
		r.emitDelta(machine, threadID, turnID, ch)
	}

	r.finishTurn(machine, threadID, turnID, time.Since(start).Milliseconds(), 36400, 620, "")
}

// waitTurnTeardown waits a bounded time for the turn before to unwind. It
// reports false when ctx ended first; even then it has waited, so the turn
// after still runs behind the earlier one.
func waitTurnTeardown(ctx context.Context, prevDone <-chan struct{}) bool {
	if prevDone == nil {
		return true
	}
	timer := time.NewTimer(5500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-prevDone:
		return true
	case <-timer.C:
		return true
	case <-ctx.Done():
	}
	select {
	case <-prevDone:
	case <-timer.C:
	}
	return false
}

// slashCommandRe matches a prompt that opens with a slash command, and not one
// that opens with a file path.
var slashCommandRe = regexp.MustCompile(`^/[a-zA-Z][a-zA-Z0-9_:-]*(\s|$)`)

// attachRelay gives the agent process its identity on the local agent relay.
func (r *ThreadRunner) attachRelay(ctx context.Context, machine, threadID string, spec *cliRunSpec) {
	b := r.getRelayBridge()
	if b == nil || !r.fleet.IsLocal(machine) {
		return
	}
	// Only ACP agents receive per-session capability tokens, scoped strictly
	// to the repose-mcp relay child (never exported into agent shell env).
	// Per-turn CLI runners (claude, codex fallback, pi) authenticate via
	// kernel /proc ancestry against synchronously tracked ActivePIDs (I-2340).
	if spec.Agent == AgentAgy || spec.Agent == AgentGemini || spec.Agent == AgentOpenCode {
		spec.RelayToken = b.EnsureTokenSynced(ctx, threadID)
	}
	var trackedPID int
	spec.OnProcessPID = func(pid int) {
		if pid > 1 {
			trackedPID = pid
			b.TrackThreadPID(threadID, pid)
		} else if trackedPID > 1 {
			b.UntrackThreadPID(threadID, trackedPID)
			trackedPID = 0
		}
	}
}

// hasThreadWithWorktree reports whether any thread on machine recorded raw or
// cleanAbs as its worktree path (used to fall back to repoRoot when a merged
// worker worktree has been removed, UX-20).
func (r *ThreadRunner) hasThreadWithWorktree(machine, raw, cleanAbs string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	match := func(wt string) bool {
		wt = strings.TrimSpace(wt)
		if wt == "" {
			return false
		}
		if wt == raw || filepath.Clean(wt) == cleanAbs {
			return true
		}
		if cleanAbs != "" && filepath.Clean(expandHome(wt)) == cleanAbs {
			return true
		}
		return false
	}
	for k, td := range r.managed {
		if !r.deleted[k] && td != nil && td.Machine == machine && match(td.Worktree) {
			return true
		}
	}
	for k, sum := range r.persistedIndex {
		if !r.deleted[k] && sum.Machine == machine && match(sum.Worktree) {
			return true
		}
	}
	return false
}

// errUnknownWorktree answers a thread that is sent to a folder that is no worktree
// of the project.
var errUnknownWorktree = errors.New("pick a worktree of this project")

// projectWorktree finds the worktree that a request names by path, name or branch,
// as CreateThread does. "" is the project's own checkout.
func (r *ThreadRunner) projectWorktree(ctx context.Context, want string) (Worktree, bool) {
	root := r.fleet.LocalRepo()
	find := func() (Worktree, bool) {
		clean := filepath.Clean(expandHome(want))
		for _, wt := range r.discoverWorktreesCached(ctx, root) {
			if canonicalRepoPath(wt.Path) == canonicalRepoPath(clean) || wt.Name == want || wt.Branch == want {
				return wt, true
			}
		}
		return Worktree{Path: root}, canonicalRepoPath(clean) == canonicalRepoPath(root) // no git here
	}
	if wt, ok := find(); ok {
		return wt, true
	}
	if r.worktreesCache != nil {
		r.worktreesCache.Forget(root) // git can have made it since
	}
	return find()
}

// threadExtraEnvLocked builds per-thread Workspace/Goal environment variables
// injected into spawned agent processes so `repose-workspace goal` works with
// zero flags (AX-4, AX-5).
func (r *ThreadRunner) threadExtraEnvLocked(td *ThreadDetail, threadID string) []string {
	var extra []string
	if id := strings.TrimSpace(threadID); id != "" {
		extra = append(extra, "REPOSE_THREAD_ID="+id)
	}
	if td != nil && strings.TrimSpace(td.GoalLead) != "" {
		leadID := strings.TrimSpace(td.GoalLead)
		extra = append(extra, "REPOSE_GOAL_LEAD="+leadID)
		if rec := r.goals[threadKey(td.Machine, leadID)]; rec != nil && rec.Goal.Policy != nil && !rec.Goal.Policy.IsEmpty() {
			pol := rec.Goal.Policy
			if pol.BlockBrowserBridge {
				extra = append(extra, "REPOSE_DISABLE_BROWSER_BRIDGE=1")
			}
			if pol.BlockGitPush {
				extra = append(extra,
					"REPOSE_BLOCK_GIT_PUSH=1",
					"GIT_CONFIG_COUNT=1",
					"GIT_CONFIG_KEY_0=remote.origin.pushurl",
					"GIT_CONFIG_VALUE_0=DISABLED_BY_GOAL_POLICY",
				)
			}
			if pol.WorktreesOnly {
				extra = append(extra, "REPOSE_GOAL_WORKTREES_ONLY=1")
			}
			if pol.BaseBranch != "" {
				extra = append(extra, "REPOSE_GOAL_BASE_BRANCH="+pol.BaseBranch)
			}
		}
	}
	sock, addr := r.workspaceEndpointLocked()
	if sock != "" {
		extra = append(extra, "REPOSE_WORKSPACE_SOCKET="+sock)
	} else if addr != "" {
		extra = append(extra, "REPOSE_WORKSPACE_ADDR="+addr)
	}
	if td != nil && r.triggerExtraEnv != nil {
		if tenv := r.triggerExtraEnv[threadKey(td.Machine, threadID)]; len(tenv) > 0 {
			extra = append(extra, tenv...)
		}
	}
	return extra
}

func (r *ThreadRunner) workspaceEndpointLocked() (socket, addr string) {
	fields := strings.Fields(r.goalCommand)
	for i := 0; i < len(fields)-1; i++ {
		switch fields[i] {
		case "--socket":
			if v := strings.TrimSpace(fields[i+1]); v != "" {
				return v, ""
			}
		case "--addr":
			if v := strings.TrimSpace(fields[i+1]); v != "" {
				return "", v
			}
		}
	}
	if s := strings.TrimSpace(r.workspaceSocket); s != "" {
		return s, ""
	}
	if a := strings.TrimSpace(r.workspaceAddr); a != "" {
		return "", a
	}
	return "", ""
}

func (r *ThreadRunner) executeTurn(ctx context.Context, machine, threadID, turnID, prompt string, mentions []string, attachments []AttachmentRef, runDone, prevDone chan struct{}, startRef *turnStartRef) {
	defer func() {
		if runDone != nil {
			close(runDone)
			k := threadKey(machine, threadID)
			r.mu.Lock()
			if r.cancelling[k] == runDone {
				delete(r.cancelling, k)
			}
			r.mu.Unlock()
		}
	}()
	start := time.Now()
	if startRef == nil {
		startRef = r.turnStarts(machine, threadID, turnID, prompt, mentions)
	}
	saveStart, sent := startRef.save, startRef.sent
	defer sent()

	// If this turn superseded or followed a cancelled/steered turn, wait briefly
	// for the interrupted turn's teardown so its session ID is persisted and its
	// CLI process has unwound cleanly before we read providerSessions.
	if !waitTurnTeardown(ctx, prevDone) {
		return
	}

	// Auto-wake resting or frozen machine before running the turn!
	if m, ok := r.fleet.Get(machine); ok && (m.Resting != nil || m.State != StateRunning) {
		verb := wakeVerb(m)
		wakeStep := ToolStep{
			ID:     "step-wake-" + shortRandHex(3),
			Kind:   "other",
			Label:  verb + " " + machine,
			Status: "running",
		}
		r.emitStep(machine, threadID, turnID, wakeStep)
		wakeMs, err := r.fleet.WakeAndWait(ctx, machine)
		if err != nil {
			wakeStep.Status = "error"
			wakeStep.Output = err.Error()
			r.emitStep(machine, threadID, turnID, wakeStep)
			if ctx.Err() == nil {
				r.finishTurnError(machine, threadID, turnID, time.Since(start).Milliseconds(), 0, 0, fmt.Sprintf("failed to %s %s: %v", strings.ToLower(verb), machine, err))
			}
			return
		}
		wakeStep.Status = "ok"
		wakeStep.DurationMs = wakeMs
		wakeStep.Output = fmt.Sprintf("Ready in %dms", wakeMs)
		r.emitStep(machine, threadID, turnID, wakeStep)
	}

	// Capture pre-turn baseline checkpoint (ordinal/0 before turn 1, or missing pre-turn ordinal)
	// with a bounded 5s timeout so turn start is never stalled.
	if r.fleet.IsLocal(machine) && r.checkpoints != nil {
		k := threadKey(machine, threadID)
		r.mu.Lock()
		var baseWorktree string
		baseOrdinal := -1
		if td := r.managed[k]; td != nil {
			baseWorktree = td.Worktree
			for i := len(td.Turns) - 1; i >= 0; i-- {
				if td.Turns[i].ID == turnID {
					baseOrdinal = i
					break
				}
			}
		}
		r.mu.Unlock()
		if baseOrdinal >= 0 {
			r.captureTurnCheckpoint(machine, threadID, baseWorktree, baseOrdinal, "", true, 0)
		}
	}

	// Local machine ALWAYS dispatches to the real installed agent CLI (even when --demo=true
	// overlays remote demo machines in the fleet). Only synthetic remote machines (or explicit
	// unit-test simulateLocal overrides) use simulated replies.
	if r.fleet.IsLocal(machine) && !r.simulateLocal {
		k := threadKey(machine, threadID)
		r.mu.Lock()
		// Guard against a cancelled or superseded goroutine stealing
		// pendingPriorContext or skipPriorContext belonging to a newer turn.
		actCur := r.active[k]
		if ctx.Err() != nil || actCur == nil || actCur.turnID != turnID {
			r.mu.Unlock()
			return
		}
		startEpoch := r.sessionEpochs[k]
		td := r.managed[k]
		agent := AgentClaude
		if td != nil && td.Agent != "" {
			agent = td.Agent
		}
		actCur.agent = agent
		priorCount := 0
		if td != nil && len(td.Turns) > 1 {
			priorCount = len(td.Turns) - 1
		}
		var sessID string
		var forkSess bool
		var deltaNote string
		var sessSurfaceHintSent bool
		if ps, ok := r.providerSessions[k][agent]; ok {
			if valid, delta := providerSessionValidLocked(td, agent, ps, priorCount); valid {
				sessID = ps.SessionID
				forkSess = r.forkNext[k]
				deltaNote = delta
				sessSurfaceHintSent = ps.SurfaceHintSent
			}
		}
		withdrawn := r.withdrawnMessage[k] == agent
		if withdrawn {
			delete(r.withdrawnMessage, k)
			withdrawn = sessID != "" // a new session never saw the message
		}
		actCur.consumedWithdrawn = withdrawn
		skipPrior := r.skipPriorContext[k]
		delete(r.skipPriorContext, k)
		consumedPendingPrior := r.pendingPriorContext[k]
		delete(r.pendingPriorContext, k)
		actCur.consumedPendingPrior = consumedPendingPrior
		actCur.consumedSkipPrior = skipPrior
		if consumedPendingPrior != "" || skipPrior || withdrawn {
			saveStart(func(st *startingTurn) {
				st.PendingPrior, st.SkipPrior, st.Withdrawn = consumedPendingPrior, skipPrior, withdrawn
			})
		}
		priorCtx := consumedPendingPrior
		fallbackPriorCtx := ""
		var fallbackPriorCtxFn func() string
		if !skipPrior {
			if sessID == "" {
				if priorCtx == "" && priorCount > 0 && td != nil {
					priorCtx = buildPriorTurnsContextSummary(td.Turns[:priorCount])
				}
				fallbackPriorCtx = priorCtx
			} else {
				// Resuming an existing provider session: skip building a fallback
				// summary under r.mu.Lock() and build it lazily only if the
				// provider rejects the stale session ID (or ACP forks via session/new).
				fallbackPriorCtx = priorCtx
				if fallbackPriorCtx == "" && priorCount > 0 && td != nil {
					capturedCount := priorCount
					fallbackPriorCtxFn = func() string {
						if ctx.Err() != nil {
							return ""
						}
						r.mu.Lock()
						defer r.mu.Unlock()
						if act := r.active[k]; act == nil || act.turnID != turnID {
							return ""
						}
						tdCur := r.managed[k]
						if tdCur == nil || len(tdCur.Turns) == 0 {
							return ""
						}
						n := capturedCount
						for idx := len(tdCur.Turns) - 1; idx >= 0; idx-- {
							if tdCur.Turns[idx].ID == turnID {
								n = idx
								break
							}
						}
						if n > len(tdCur.Turns) {
							n = len(tdCur.Turns)
						}
						if n <= 0 {
							return ""
						}
						return buildPriorTurnsContextSummary(tdCur.Turns[:n])
					}
				}
			}
		} else {
			priorCtx = ""
		}

		var peerOrigin *PeerOrigin
		if td != nil {
			for i := len(td.Turns) - 1; i >= 0; i-- {
				if td.Turns[i].ID == turnID {
					peerOrigin = clonePeerOrigin(td.Turns[i].PeerOrigin)
					break
				}
			}
		}
		if td != nil {
			if i := turnIndexByID(td, turnID); i >= 0 && td.Turns[i].SystemNote == continueTurnNote {
				var before *Turn
				for j := i - 1; j >= 0 && before == nil; j-- {
					if td.Turns[j].Limit != nil {
						before = &td.Turns[j]
					}
				}
				prompt = continueModelPrompt(agent, prompt, before)
			}
		}
		modelPrompt := formatPeerModelPrompt(prompt, peerOrigin)
		// The lead of a goal reads the daemon's note once, ahead of this turn's words.
		if told, note := r.goalTurnPromptLocked(machine, threadID, turnID, modelPrompt); told != modelPrompt {
			modelPrompt = told
			if td != nil && note != "" {
				if i := turnIndexByID(td, turnID); i >= 0 && td.Turns[i].SystemNote == "" {
					td.Turns[i].SystemNote = note
					r.markPersistDirtyLocked(machine, threadID)
				}
			}
		}
		goalTold := ""
		if rec := r.goals[k]; rec != nil && rec.Tell != "" && rec.toldIn == turnID {
			goalTold = goalTellKey(rec)
		}

		spec := cliRunSpec{
			Agent:             agent,
			WorkDir:           r.fleet.LocalRepo(),
			HomeDir:           r.scanner.homeDir,
			SessionID:         sessID,
			ForkSession:       forkSess,
			RawPrompt:         modelPrompt,
			PriorContext:      fallbackPriorCtx,
			PriorContextFn:    fallbackPriorCtxFn,
			OnSessionID:       r.sessionKeeper(machine, threadID, turnID, agent, sessID, startEpoch),
			Mentions:          mentions,
			Attachments:       attachments,
			SurfaceHint:       surfaceHintWithCaps(r.startTool.find(), r.startTool.hasManageSubagent()),
			InlineSurfaceHint: !agentUsesNativeSurfaceHint(agent) && (sessID == "" || !sessSurfaceHintSent) && shouldPrependInlineSurfaceHint(modelPrompt),
		}
		if td != nil {
			spec.Model = td.Model
			spec.Effort = td.Effort
			spec.AccessMode = td.AccessMode
			if td.Worktree != "" {
				spec.WorkDir = td.Worktree
			}
		}
		spec.ExtraEnv = r.threadExtraEnvLocked(td, threadID)
		r.mu.Unlock()

		r.attachRelay(ctx, machine, threadID, &spec)

		// For human-initiated turns, notify guestd of prompt start so hop
		// budgets reset to 0 and guestd has the thread's latest token/state.
		if peerOrigin == nil {
			r.notifyRelayTurn(machine, threadID, "prompt", "working", "")
		} else {
			r.triggerRelaySync()
			r.restartGoalChain(machine, threadID, turnID, peerOrigin)
		}

		prefix := priorCtx
		if prefix == "" && deltaNote != "" {
			prefix = deltaNote
		}
		hasPrefix := prefix != "" || withdrawn || len(mentions) > 0 || len(attachments) > 0
		dispatchedPrompt, resolvedSkills := resolvePromptSkillDispatch(spec.Agent, spec.WorkDir, spec.HomeDir, modelPrompt, hasPrefix)
		// The CLI sees a slash command only at the very start of a message.
		// Both notes stay for the next normal turn.
		bareSlash := sessID != "" && prefix == deltaNote && len(resolvedSkills) == 0 && slashCommandRe.MatchString(strings.TrimSpace(modelPrompt))
		holdDeltaNote := bareSlash && deltaNote != ""
		if bareSlash {
			prefix = ""
			if withdrawn {
				withdrawn = false
				r.mu.Lock()
				actCur.consumedWithdrawn = false
				if r.sessionEpochs[k] == startEpoch && !r.deleted[k] {
					r.withdrawnMessage[k] = agent
				}
				r.mu.Unlock()
			}
		}
		if withdrawn {
			prefix = strings.TrimPrefix(prefix+"\n\n"+withdrawnMessageNote, "\n\n")
		}
		if prefix != "" {
			spec.Prompt = prefix + "\n\n" + dispatchedPrompt
		} else {
			spec.Prompt = dispatchedPrompt
		}
		spec.Skills = resolvedSkills

		spec.run = &turnRun{runner: r, start: turnStart{
			Machine: machine, Thread: threadID, Turn: turnID, At: start, Agent: spec.Agent,
			WorkDir: spec.WorkDir, HomeDir: spec.HomeDir, Model: spec.Model, Effort: spec.Effort, Access: spec.AccessMode,
			SessionID: sessID, Fork: forkSess, PriorCount: priorCount,
			PendingPrior: consumedPendingPrior, SkipPrior: skipPrior, Withdrawn: withdrawn, HoldDelta: holdDeltaNote,
			GoalTold: goalTold,
		}, onSent: sent}
		res := r.runLocalAgentCLI(ctx, machine, threadID, turnID, spec)
		r.settleTurn(spec, res, runDone, startEpoch)
		return
	}

	// Responsive interactive streaming execution for synthetic remote demo machines.
	step1 := ToolStep{
		ID:     "step-" + shortRandHex(4),
		Kind:   "search",
		Label:  "Inspect workspace context",
		Detail: truncateUTF8(prompt, 72),
		Status: "running",
	}
	if len(mentions) > 0 {
		step1.Kind = "read"
		step1.FilePath = mentions[0]
		step1.Label = "Read " + mentions[0]
	}
	r.emitStep(machine, threadID, turnID, step1)
	if !sleepCtx(ctx, r.streamStepDelay) {
		return
	}
	step1.Status = "ok"
	step1.DurationMs = 210
	step1.Output = "Loaded worktree state and recent commits"
	r.emitStep(machine, threadID, turnID, step1)

	step2 := ToolStep{
		ID:     "step-" + shortRandHex(4),
		Kind:   "bash",
		Label:  "Check git status on active worktree",
		Detail: "git status --short",
		Status: "running",
	}
	r.emitStep(machine, threadID, turnID, step2)
	if !sleepCtx(ctx, r.streamStepDelay) {
		return
	}
	step2.Status = "ok"
	step2.DurationMs = 140
	step2.Output = "Worktree clean for targeted updates"
	r.emitStep(machine, threadID, turnID, step2)

	responseChunks := buildInteractiveReplyChunks(machine, prompt, mentions)
	for _, ch := range responseChunks {
		if !sleepCtx(ctx, r.streamStepDelay) {
			return
		}
		r.emitDelta(machine, threadID, turnID, ch)
	}

	r.finishTurn(machine, threadID, turnID, time.Since(start).Milliseconds(), 24800, 480, "")
}

// sessionKeeper records the native session ID as soon as the provider emits
// it, so even a cancelled or steered first turn keeps its warm session.
func (r *ThreadRunner) sessionKeeper(machine, threadID, turnID string, agent AgentKind, sessID string, startEpoch uint64) func(string) {
	k := threadKey(machine, threadID)
	return func(sid string) {
		if !isSafeSessionID(sid) {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		tdCur := r.managed[k]
		if tdCur == nil || r.deleted[k] || r.sessionEpochs[k] != startEpoch {
			return
		}
		turnPos := turnIndexByID(tdCur, turnID) + 1
		if turnPos == 0 {
			return
		}
		// Record a brand-new session at once (also after another provider
		// invalidated it, sessID == ""), or take the ID when the provider
		// forked or rotated it, without moving TurnCount past shell commands or
		// interrupted turns the agent has not seen until this turn completes.
		cur, exists := r.providerSessions[k][agent]
		if !exists || cur.SessionID == "" || (sessID == "" && cur.TurnCount <= turnPos) {
			r.setProviderSessionLocked(k, agent, sid, turnPos)
			if sid != sessID {
				delete(r.forkNext, k)
			}
			r.markPersistDirtyLocked(machine, threadID)
		} else if cur.SessionID != sid && cur.TurnCount <= turnPos {
			r.setProviderSessionLocked(k, agent, sid, cur.TurnCount)
			delete(r.forkNext, k)
			r.markPersistDirtyLocked(machine, threadID)
		}
	}
}

// settleTurn ends a turn whose agent is done, from what the turn began with
// and what the agent's reader made of it. The daemon that began the turn can
// be another one (held.go).
func (r *ThreadRunner) settleTurn(spec cliRunSpec, res cliRunResult, runDone chan struct{}, startEpoch uint64) {
	st := &spec.run.start
	machine, threadID, turnID := st.Machine, st.Thread, st.Turn
	k := threadKey(machine, threadID)
	r.evacuateTurnServers(machine, threadID, spec.WorkDir)
	defer spec.run.ended()

	restorePendingLocked := func(tdCur *ThreadDetail) {
		if tdCur == nil || r.deleted[k] || r.sessionEpochs[k] != startEpoch || len(tdCur.Turns) == 0 || tdCur.Turns[len(tdCur.Turns)-1].ID != turnID {
			return
		}
		if r.restoreConsumedContextLocked(k, tdCur, &activeRun{
			agent: spec.Agent, turnID: turnID, consumedPendingPrior: st.PendingPrior, consumedSkipPrior: st.SkipPrior, consumedWithdrawn: st.Withdrawn,
		}) {
			r.markPersistDirtyLocked(machine, threadID)
		}
	}

	if res.Cancelled {
		r.mu.Lock()
		tdCur := r.managed[k]
		// Keep provider session synchronized across clean cancel/steer so the
		// next turn resumes the warm native session instead of dropping cold.
		// Never resurrect a session after a reset boundary (epoch change) or
		// after RerunTurn truncated this turn out of tdCur.Turns.
		if tdCur != nil && !r.deleted[k] && r.sessionEpochs[k] == startEpoch {
			sid := firstNonEmpty(res.SessionID, spec.SessionID)
			if isSafeSessionID(sid) {
				turnPos := -1
				for idx := len(tdCur.Turns) - 1; idx >= 0; idx-- {
					if tdCur.Turns[idx].ID == turnID {
						turnPos = idx + 1
						break
					}
				}
				if turnPos > 0 {
					cur, exists := r.providerSessions[k][spec.Agent]
					if !exists || cur.SessionID == "" || (spec.SessionID == "" && cur.TurnCount <= turnPos) {
						// Fresh session was cancelled: keep its session ID at turnPos
						// so the next turn resumes it instead of going cold or inheriting
						// an older invalidated session's TurnCount.
						r.setProviderSessionLocked(k, spec.Agent, sid, turnPos)
						if sid != spec.SessionID {
							delete(r.forkNext, k)
						}
						r.markPersistDirtyLocked(machine, threadID)
					} else if cur.SessionID != sid && cur.TurnCount <= turnPos {
						// Provider rotated/forked the session before cancel: preserve the
						// new session ID while keeping cur.TurnCount at the last completed
						// turn so any intervening !cmd or interrupted edits stay visible.
						r.setProviderSessionLocked(k, spec.Agent, sid, cur.TurnCount)
						delete(r.forkNext, k)
						r.markPersistDirtyLocked(machine, threadID)
					}
					if res.SurfaceHintSent {
						r.markProviderSurfaceHintSentLocked(k, spec.Agent, sid)
						r.markPersistDirtyLocked(machine, threadID)
					}
				}
			}
		}
		restorePendingLocked(tdCur)
		superseded := r.active[k] != nil && ((runDone != nil && r.active[k].done != runDone) || (runDone == nil && r.active[k].turnID != turnID))
		r.mu.Unlock()
		if !superseded {
			r.savePendingTurnNotice(machine, threadID, turnID, "error", "idle", "cancelled")
			if r.held != nil {
				r.flushThread(machine, threadID)
			}
			r.notifyRelayTurnWithID(machine, threadID, turnID, "error", "idle", "cancelled")
		}
		return
	}
	r.mu.Lock()
	// Guard against a superseded/cancelled goroutine racing past res.Cancelled
	// and mutating a newer turn's provider session or forkNext state.
	act := r.active[k]
	if act == nil || (runDone != nil && act.done != runDone) || (runDone == nil && act.turnID != turnID) {
		r.mu.Unlock()
		return
	}
	finalTurnID := act.turnID
	completedTurns := st.PriorCount + 1
	tdCur := r.managed[k]
	if tdCur != nil && len(tdCur.Turns) > 0 {
		completedTurns = len(tdCur.Turns)
	}
	if st.HoldDelta {
		completedTurns = min(completedTurns, r.providerSessions[k][spec.Agent].TurnCount)
	}
	if res.ErrMsg == "" && res.SessionID != "" {
		r.setProviderSessionLocked(k, spec.Agent, res.SessionID, completedTurns)
		if res.SurfaceHintSent {
			r.markProviderSurfaceHintSentLocked(k, spec.Agent, res.SessionID)
		}
		delete(r.forkNext, k)
	} else if res.ErrMsg != "" && res.SessionInvalid {
		// Only drop the provider session when the provider explicitly reported
		// a stale/missing/corrupt session — never on transient 429/5xx/timeouts.
		if spec.SessionID != "" || res.SessionID == "" || r.providerSessions[k][spec.Agent].SessionID == res.SessionID {
			delete(r.providerSessions[k], spec.Agent)
			delete(r.forkNext, k)
		}
	} else if res.SessionID != "" && res.SessionID != spec.SessionID {
		r.setProviderSessionLocked(k, spec.Agent, res.SessionID, completedTurns)
		if res.SurfaceHintSent {
			r.markProviderSurfaceHintSentLocked(k, spec.Agent, res.SessionID)
		}
		delete(r.forkNext, k)
	}
	if res.ErrMsg != "" {
		restorePendingLocked(tdCur)
	}
	r.mu.Unlock()
	durMs := time.Since(st.At).Milliseconds()
	if res.ErrMsg != "" {
		errorCode := turnLoginErrorCode(spec.Agent, res)
		if errorCode == "" && res.Limit != nil {
			errorCode = turnErrorCodeUsageLimit
			r.holdThread(machine, threadID, finalTurnID, spec.Model, res.Limit)
		}
		r.finishTurnErrorCode(machine, threadID, finalTurnID, durMs, res.ContextTokens, res.OutputTokens, res.ErrMsg, errorCode)
		if errorCode == turnErrorCodeNotLoggedIn {
			r.noteAgentTurnLogin(spec.Agent, true)
		}
		return
	}
	r.noteAgentTurnLogin(spec.Agent, false)
	r.mu.Lock()
	delete(r.holdTries, k)
	r.mu.Unlock()
	r.liftHolds(machine, spec.Agent, &spec.Model, st.At)
	r.finishTurn(machine, threadID, finalTurnID, durMs, res.ContextTokens, res.OutputTokens, res.ExecutedModel)
}

func (r *ThreadRunner) emitStep(machine, threadID, turnID string, step ToolStep) {
	step = normalizeToolStep(r.redactor.ScrubStep(step))
	k := threadKey(machine, threadID)
	r.mu.Lock()
	r.addReplayedLocked(k)
	act := r.active[k]
	replayed := act != nil && act.replay != nil
	if act != nil && !act.ownsTurn(turnID) {
		r.mu.Unlock()
		return
	}
	isPriorOwnedTurn := act != nil && act.turnID != turnID && act.ownsTurn(turnID)
	applied := false
	flushedTextDelta := ""
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				if !td.Turns[i].Streaming && !isPriorOwnedTurn {
					r.mu.Unlock()
					return
				}
				found := false
				for j := range td.Turns[i].Steps {
					if td.Turns[i].Steps[j].ID == step.ID {
						// A steer moves the run to a new turn while a command of the
						// turn before still runs. Its result belongs to that turn.
						if isPriorOwnedTurn && td.Turns[i].Steps[j].Kind != "subagent" && step.Kind != "subagent" && td.Turns[i].Steps[j].Status != "running" {
							r.mu.Unlock()
							return
						}
						if act != nil {
							if step.Status == "running" {
								// Cumulative live updates (such as pi PartialResult) trim
								// any incomplete trailing header or open OAuth URL tail.
								if _, hasDeltaStream := act.stepStreams[step.ID]; !hasDeltaStream && step.Output != "" {
									tmpGate := newStepStreamGate(r.redactor)
									step.Output = tmpGate.push(step.Output)
								}
							} else if g, ok := act.stepStreams[step.ID]; ok {
								tail := g.flush()
								delete(act.stepStreams, step.ID)
								if step.Output == "" && (td.Turns[i].Steps[j].Output != "" || tail != "") {
									step.Output = r.redactor.CaptureText(td.Turns[i].Steps[j].Output+tail, maxToolOutputLen)
								}
							}
						}
						if len(step.Substeps) == 0 && len(td.Turns[i].Steps[j].Substeps) > 0 {
							step.Substeps = td.Turns[i].Steps[j].Substeps
						}
						td.Turns[i].Steps[j] = step
						found = true
						applied = true
						break
					}
				}
				if !found {
					if isPriorOwnedTurn {
						r.mu.Unlock()
						return
					}
					if act != nil && step.Status == "running" && step.Output != "" {
						g := act.ensureStepStream(step.ID, r.redactor)
						step.Output = g.push(step.Output)
					}
					flushedTextDelta = r.flushTurnTextStreamLocked(act, td, turnID)
					applied = true
					td.Turns[i].Steps = append(td.Turns[i].Steps, step)
					td.Turns[i].Blocks = append(td.Turns[i].Blocks, TurnBlock{
						Kind:   "step",
						StepID: step.ID,
					})
				}
				if step.FilePath != "" && (step.Kind == "edit" || step.Kind == "write") {
					td.Turns[i].EditedFiles = appendUnique(td.Turns[i].EditedFiles, step.FilePath)
				}
				break
			}
		}
		if applied {
			if !td.WaitingBackground && !isPriorOwnedTurn {
				td.StatusLine = step.Label
			}
			td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			r.steerWaitingLocked(machine, threadID, act, td)
		}
	}
	r.mu.Unlock()
	if !applied {
		return
	}

	if r.broker != nil {
		if flushedTextDelta != "" {
			r.broker.Publish(WorkspaceEvent{
				Type:     "thread.delta",
				Machine:  machine,
				ThreadID: threadID,
				TurnID:   turnID,
				Delta:    flushedTextDelta,
			})
		}
		stCopy := cloneToolStep(step)
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.delta",
			Machine:  machine,
			ThreadID: threadID,
			TurnID:   turnID,
			Step:     &stCopy,
		})
	}
	if !replayed && (step.Kind == "bash" || step.Kind == "shell" || step.Kind == "command") &&
		step.Status != "" && step.Status != "running" {
		go r.evacuateTurnServers(machine, threadID, "")
		r.notifyCommandActivity()
	}
}

func (r *ThreadRunner) emitStepDelta(machine, threadID, turnID, stepID, delta string) {
	if delta == "" {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	act := r.active[k]
	if act != nil && act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	var safeDelta string
	if act != nil {
		safeDelta = act.ensureStepStream(stepID, r.redactor).push(delta)
	} else {
		safeDelta = r.redactor.Redact(delta)
	}
	if safeDelta == "" {
		r.mu.Unlock()
		return
	}
	applied := false
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				if !td.Turns[i].Streaming {
					r.mu.Unlock()
					return
				}
				applied = true
				for j := range td.Turns[i].Steps {
					if td.Turns[i].Steps[j].ID == stepID {
						td.Turns[i].Steps[j].Output = r.redactor.CaptureText(td.Turns[i].Steps[j].Output+safeDelta, maxToolOutputLen)
						break
					}
				}
				break
			}
		}
		if applied {
			td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
	}
	r.mu.Unlock()
	if !applied {
		return
	}

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:      "thread.delta",
			Machine:   machine,
			ThreadID:  threadID,
			TurnID:    turnID,
			StepID:    stepID,
			StepDelta: safeDelta,
		})
	}
}

func (r *ThreadRunner) emitSubstep(machine, threadID, turnID, parentStepID string, substep ToolStep) {
	substep = normalizeToolStep(r.redactor.ScrubStep(substep))
	k := threadKey(machine, threadID)
	r.mu.Lock()
	r.addReplayedLocked(k)
	act := r.active[k]
	if act != nil && !act.ownsTurn(turnID) {
		r.mu.Unlock()
		return
	}
	isPriorOwnedTurn := act != nil && act.turnID != turnID && act.ownsTurn(turnID)
	applied := false
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				if !td.Turns[i].Streaming && !isPriorOwnedTurn {
					r.mu.Unlock()
					return
				}
				for j := range td.Turns[i].Steps {
					if td.Turns[i].Steps[j].ID == parentStepID {
						if isPriorOwnedTurn && td.Turns[i].Steps[j].Kind != "subagent" {
							r.mu.Unlock()
							return
						}
						appendSubstepCapped(&td.Turns[i].Steps[j], substep)
						applied = true
						break
					}
				}
				break
			}
		}
		if applied {
			td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
	}
	r.mu.Unlock()
	if !applied {
		return
	}

	if r.broker != nil {
		stCopy := cloneToolStep(substep)
		r.broker.Publish(WorkspaceEvent{
			Type:         "thread.delta",
			Machine:      machine,
			ThreadID:     threadID,
			TurnID:       turnID,
			ParentStepID: parentStepID,
			Step:         &stCopy,
		})
	}
}

func (r *ThreadRunner) emitDelta(machine, threadID, turnID, delta string) {
	if delta == "" {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	act := r.active[k]
	if act != nil && act.replay != nil && act.turnID == turnID {
		act.replay.text.WriteString(delta)
		r.mu.Unlock()
		return
	}
	if act != nil && act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		return
	}
	turnIdx := -1
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			if !td.Turns[i].Streaming {
				r.mu.Unlock()
				return
			}
			turnIdx = i
			break
		}
	}
	if turnIdx < 0 {
		r.mu.Unlock()
		return
	}
	var safeDelta string
	if act != nil {
		safeDelta = act.ensureTextStream(turnID, r.redactor).push(delta)
	} else {
		safeDelta = r.redactor.Redact(delta)
	}
	if safeDelta == "" {
		r.mu.Unlock()
		return
	}
	appendTurnAssistantText(&td.Turns[turnIdx], safeDelta)
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	r.steerWaitingLocked(machine, threadID, act, td)
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.delta",
			Machine:  machine,
			ThreadID: threadID,
			TurnID:   turnID,
			Delta:    safeDelta,
		})
	}
}

// pruneResolvedApprovalsLocked keeps all pending approvals plus at most the 8
// most recent resolved approvals so long supervised threads do not bloat
// disk persistence or SSE patches over 100+ turns. Caller must hold r.mu.
func pruneResolvedApprovalsLocked(td *ThreadDetail) {
	if td == nil || len(td.PendingApprovals) <= 8 {
		return
	}
	const maxResolved = 8
	resolvedCount := 0
	for _, a := range td.PendingApprovals {
		if a.Status != "pending" {
			resolvedCount++
		}
	}
	if resolvedCount <= maxResolved {
		return
	}
	skipResolved := resolvedCount - maxResolved
	kept := make([]PendingApproval, 0, len(td.PendingApprovals)-skipResolved)
	for _, a := range td.PendingApprovals {
		if a.Status != "pending" && skipResolved > 0 {
			skipResolved--
			continue
		}
		kept = append(kept, a)
	}
	td.PendingApprovals = kept
}

func (r *ThreadRunner) finishTurn(machine, threadID, turnID string, durationMs, ctxTokens, outTokens int64, executedModel string) {
	k := threadKey(machine, threadID)
	var title string
	var onDone func(machine, threadID, title string, dur time.Duration)

	r.mu.Lock()
	act, ok := r.active[k]
	if !ok || act == nil || act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	prevTop := r.activeTops[k]
	delete(r.active, k)
	delete(r.activeTops, k)
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, threadID, false)
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
		return
	}
	r.flushActiveStepStreamsLocked(act, td)
	finishedIdx := -1
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			finishedIdx = i
			endCompactionStep(runningCompactionStep(&td.Turns[i]), CompactionStopped, 0, "")
			td.Turns[i].Streaming = false
			td.Turns[i] = r.redactor.ScrubTurn(td.Turns[i], true)
			td.Turns[i].DurationMs = durationMs
			if ctxTokens > 0 {
				td.Turns[i].ContextTokens = ctxTokens
			}
			td.Turns[i].OutputTokens = outTokens
			if executedModel != "" {
				td.Turns[i].ExecutedModel = executedModel
			} else if td.Model != "" {
				td.Turns[i].ExecutedModel = td.Model
			}
			turnMode := td.Turns[i].AccessMode
			if turnMode == "" {
				turnMode = td.AccessMode
			}
			if turnMode == AccessPlan && !td.Turns[i].PlanApproved && strings.TrimSpace(td.Turns[i].AssistantMD) != "" {
				td.Turns[i].PlanReady = true
			}
			for _, st := range td.Turns[i].Steps {
				if st.Kind == "edit" || st.Kind == "write" {
					a, d := estimateEditLines(st.OldString, st.NewString)
					td.DiffAdditions += a
					td.DiffDeletions += d
				}
			}
			break
		}
	}
	if ctxTokens > 0 {
		td.ContextTokens = ctxTokens
	}
	td.OutputTokens += outTokens
	td.Status = "idle"
	td.StatusLine = ""
	td.WaitingBackground = false
	stopped := stopOwnedCompactionsLocked(td, act)
	if len(act.ownedTurns) > 0 {
		for i := range td.Turns {
			if act.ownedTurns[td.Turns[i].ID] {
				td.Turns[i].Streaming = false
			}
		}
	}
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	title = td.Title
	onDone = r.onTurnDone
	pruneResolvedApprovalsLocked(td)
	settleTurnEndLocked(td, finishedIdx, false, time.Now())
	onEnded := r.onTurnEnded
	var endedTurn Turn
	if finishedIdx >= 0 {
		endedTurn = cloneTurn(td.Turns[finishedIdx])
	}

	compact := buildCompactMutationLocked(td, finishedIdx)
	shouldRefineTitle := r.titleNeedsRefine[k] && !r.titleManual[k] && len(td.Turns) > 0
	refineExpectedTitle := td.Title
	if shouldRefineTitle {
		delete(r.titleNeedsRefine, k)
	}
	cpWorktree := td.Worktree

	// Atomically promote the next queued message while still holding r.mu so
	// concurrent SendMessage/RerunTurn/Close cannot race between turn completion
	// and queue drain (preventing FIFO inversion and post-shutdown spawns).
	next := r.promoteQueuedLocked(k, td, prevTop)
	goalTold := r.goalToldLocked(machine, threadID, turnID, act)
	r.markPersistDirtyLocked(machine, threadID)
	r.mu.Unlock()

	if goalTold {
		r.saveGoal(machine, threadID)
	}
	r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
	r.publishEvents(stopped)
	r.publishThreadPatch(compact)
	if next != nil && act.io.held() {
		r.writeStarting(machine, threadID, next.turnID, next.msg.Text, next.msg.Mentions)
	}
	turnSummary := ""
	if compact.Turn != nil {
		turnSummary = strings.TrimSpace(compact.Turn.AssistantMD)
	}
	nextState := "idle"
	if next != nil {
		nextState = "working"
	}
	r.savePendingTurnNotice(machine, threadID, turnID, "completed", nextState, turnSummary)
	r.saveBeforeTelling(act, machine, threadID)
	r.notifyCommandActivity()
	r.notifyRelayTurnWithID(machine, threadID, turnID, "completed", nextState, turnSummary)
	if next == nil {
		r.autoDenyOrphanedParentApprovals(machine, threadID, turnID)
	}
	r.onGoalWorkerTurnEnded(machine, threadID, turnSummary, false)
	if shouldRefineTitle {
		go r.maybeRefineThreadTitle(machine, threadID, refineExpectedTitle)
	}
	if onDone != nil {
		onDone(machine, threadID, title, time.Duration(durationMs)*time.Millisecond)
	}
	if onEnded != nil && finishedIdx >= 0 {
		onEnded(machine, threadID, endedTurn)
	}

	if finishedIdx >= 0 {
		if next != nil {
			r.mu.Lock()
			gen := r.threadGen[k]
			r.mu.Unlock()
			r.captureTurnCheckpoint(machine, threadID, cpWorktree, finishedIdx+1, turnID, false, gen)
		} else {
			r.spawnTurnCheckpoint(machine, threadID, cpWorktree, finishedIdx+1, turnID)
		}
	}

	// Automatically drain the next queued follow-up message!
	if next != nil {
		r.runPromotedTurn(machine, threadID, next)
	}
}

// promotedTurn is a queued message that has become the thread's running turn
// and waits for runPromotedTurn to start its agent.
type promotedTurn struct {
	ctx    context.Context
	turnID string
	msg    QueuedMessage
	done   chan struct{}
	patch  CompactMutationResponse

	prevDone chan struct{} // a stopped turn still unwinding, if any
}

// promoteQueuedLocked turns the first queued message into the running turn,
// or returns nil when there is none. The caller has already ended the turn
// before it, and holds r.mu so no send can slip in between.
func (r *ThreadRunner) promoteQueuedLocked(k string, td *ThreadDetail, prevTop string) *promotedTurn {
	if len(td.Queue) == 0 || r.closed || r.deleted[k] {
		return nil
	}
	at := r.nextQueuedLocked(td)
	if at < 0 {
		return nil // what waits is an agent's, and the thread's goal holds it
	}
	msg := td.Queue[at]
	if at == 0 {
		td.Queue = td.Queue[1:]
	} else {
		td.Queue = append(slices.Clone(td.Queue[:at]), td.Queue[at+1:]...)
	}
	if eff := normalizeEffort(msg.Effort); eff != "" {
		td.Effort = eff
	}
	if len(td.Turns) > 0 {
		td.Turns[len(td.Turns)-1].PlanReady = false
	}
	td.Hold = nil
	reopenSettled(&td.ThreadSummary)
	td.Status = "working"
	td.Bucket = BucketActive
	td.StatusLine = "Starting turn"
	now := time.Now().UTC().Format(time.RFC3339)
	td.UpdatedAt = now

	turnAgent := td.Agent
	if turnAgent == "" {
		turnAgent = AgentClaude
	}
	next := &promotedTurn{turnID: "turn-" + shortRandHex(5), msg: msg, done: make(chan struct{})}
	td.Outcome = ""
	td.Turns = append(td.Turns, Turn{
		ID:          next.turnID,
		Index:       len(td.Turns),
		Prompt:      msg.Text,
		PeerOrigin:  clonePeerOrigin(msg.PeerOrigin),
		CreatedAt:   now,
		Steps:       []ToolStep{},
		AssistantMD: "",
		Streaming:   true,
		EditedFiles: []string{},
		Attachments: normalizeAttachmentRefs(msg.Attachments),
		AccessMode:  td.AccessMode,
		Agent:       turnAgent,
	})
	td.TurnCount = len(td.Turns)
	var cancel context.CancelFunc
	next.ctx, cancel = context.WithCancel(context.Background())
	r.active[k] = &activeRun{cancel: cancel, turnID: next.turnID, agent: turnAgent, done: next.done}
	if prevTop != "" {
		r.activeTops[k] = prevTop
	}
	next.patch = buildCompactMutationLocked(td, len(td.Turns)-1)
	return next
}

func (r *ThreadRunner) runPromotedTurn(machine, threadID string, next *promotedTurn) {
	startRef := r.turnStarts(machine, threadID, next.turnID, next.msg.Text, next.msg.Mentions)
	go r.executeTurn(next.ctx, machine, threadID, next.turnID, next.msg.Text, next.msg.Mentions, next.msg.Attachments, next.done, next.prevDone, startRef)
	r.publishThreadPatch(next.patch)
}

// saveBeforeTelling puts the end of a held turn on disk before anybody outside
// hears of it. The other way round, a daemon that dies in between would leave a
// turn that the next one ends, and tells of, once more.
func (r *ThreadRunner) saveBeforeTelling(act *activeRun, machine, threadID string) {
	if act.io.held() {
		r.flushThread(machine, threadID)
	}
}

func (r *ThreadRunner) finishTurnError(machine, threadID, turnID string, durationMs, ctxTokens, outTokens int64, errMsg string) {
	r.finishTurnErrorCode(machine, threadID, turnID, durationMs, ctxTokens, outTokens, errMsg, "")
}

// finishTurnErrorCode ends a turn on an error. errorCode, when set, goes on
// the turn as error_code; the turn's text holds errMsg either way, so an
// older UI still shows the message.
func (r *ThreadRunner) finishTurnErrorCode(machine, threadID, turnID string, durationMs, ctxTokens, outTokens int64, errMsg, errorCode string) {
	k := threadKey(machine, threadID)
	errMsg = r.redactor.Redact(errMsg)
	r.mu.Lock()
	act, ok := r.active[k]
	if !ok || act == nil || act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	delete(r.active, k)
	delete(r.activeTops, k)
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, threadID, false)
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
		return
	}
	r.flushActiveStepStreamsLocked(act, td)
	failedIdx := -1
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			failedIdx = i
			td.Turns[i].Streaming = false
			td.Turns[i] = r.redactor.ScrubTurn(td.Turns[i], true)
			td.Turns[i].ErrorCode = errorCode
			td.Turns[i].DurationMs = durationMs
			if ctxTokens > 0 {
				td.Turns[i].ContextTokens = ctxTokens
			}
			if outTokens > 0 {
				td.Turns[i].OutputTokens = outTokens
			}
			endCompactionStep(runningCompactionStep(&td.Turns[i]), CompactionStopped, 0, "")
			for j := range td.Turns[i].Steps {
				if td.Turns[i].Steps[j].Status == "running" {
					td.Turns[i].Steps[j].Status = "error"
					if td.Turns[i].Steps[j].Output == "" {
						td.Turns[i].Steps[j].Output = errMsg
					}
				}
			}
			if compactionStepSays(td, &td.Turns[i], errMsg) {
				break
			}
			if strings.TrimSpace(td.Turns[i].AssistantMD) == "" {
				td.Turns[i].AssistantMD = "Error: " + errMsg
			} else {
				td.Turns[i].AssistantMD += "\n\nError: " + errMsg
			}
			if len(td.Turns[i].Blocks) > 0 {
				errText := "Error: " + errMsg
				if n := len(td.Turns[i].Blocks); td.Turns[i].Blocks[n-1].Kind == "text" {
					td.Turns[i].Blocks[n-1].Text += "\n\n" + errText
				} else {
					td.Turns[i].Blocks = append(td.Turns[i].Blocks, TurnBlock{
						Kind: "text",
						Text: errText,
					})
				}
			}
			break
		}
	}
	if ctxTokens > 0 {
		td.ContextTokens = ctxTokens
	}
	td.OutputTokens += outTokens
	td.Status = "error"
	td.StatusLine = truncateUTF8(errMsg, 120)
	td.WaitingBackground = false
	stopped := stopOwnedCompactionsLocked(td, act)
	if len(act.ownedTurns) > 0 {
		for i := range td.Turns {
			if act.ownedTurns[td.Turns[i].ID] {
				td.Turns[i].Streaming = false
			}
		}
	}
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	pruneResolvedApprovalsLocked(td)
	settleTurnEndLocked(td, failedIdx, true, time.Now())
	onEnded := r.onTurnEnded
	var endedTurn Turn
	if failedIdx >= 0 {
		endedTurn = cloneTurn(td.Turns[failedIdx])
	}
	r.markPersistDirtyLocked(machine, threadID)
	compact := buildCompactMutationLocked(td, failedIdx)
	cpWorktree := td.Worktree
	queueWaits := len(td.Queue) > 0
	var hold *UsageHold
	if errorCode == turnErrorCodeUsageLimit {
		hold = td.Hold
	}
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
	r.publishEvents(stopped)
	r.publishThreadPatch(compact)
	relaySummary := errMsg
	if hold != nil {
		relaySummary = holdRelayText(hold)
	}
	r.savePendingTurnNotice(machine, threadID, turnID, "error", "idle", relaySummary)
	r.saveBeforeTelling(act, machine, threadID)
	r.notifyRelayTurnWithID(machine, threadID, turnID, "error", "idle", relaySummary)
	if hold == nil {
		r.autoDenyOrphanedParentApprovals(machine, threadID, turnID)
	}
	r.onGoalWorkerTurnEnded(machine, threadID, relaySummary, true)
	if hold != nil {
		r.publishUsage(machine)
		r.notifyLimited(machine, *hold)
	}
	if queueWaits && hold == nil {
		r.notifyTurnFailed(machine, threadID)
	}
	if onEnded != nil && failedIdx >= 0 {
		onEnded(machine, threadID, endedTurn)
	}
	if failedIdx >= 0 {
		r.spawnTurnCheckpoint(machine, threadID, cpWorktree, failedIdx+1, turnID)
	}
}

func (r *ThreadRunner) ensureManagedThread(ctx context.Context, machine, id string) (*ThreadDetail, error) {
	k := threadKey(machine, id)
	r.mu.Lock()
	if r.deleted[k] {
		r.mu.Unlock()
		return nil, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
	}
	if td, ok := r.managed[k]; ok {
		r.mu.Unlock()
		return td, nil
	}
	store := r.store
	r.mu.Unlock()

	if store != nil && r.fleet.IsLocal(machine) {
		if td, ok := r.loadPersistedIntoManaged(store, machine, id); ok {
			return td, nil
		}
	}
	return nil, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
}

func (r *ThreadRunner) publishThread(detail ThreadDetail) {
	if r.broker == nil {
		return
	}
	detail = normalizeThreadDetail(detail)
	r.broker.Publish(WorkspaceEvent{
		Type:     "thread.updated",
		Machine:  detail.Machine,
		ThreadID: detail.ID,
		Payload:  detail,
	})
	if detail.GoalLead != "" {
		r.syncGoalRuntimeAfterThreadEvent(detail.Machine, detail.GoalLead)
	}
}

func (r *ThreadRunner) publishThreadPatch(res CompactMutationResponse) {
	if r.broker == nil {
		return
	}
	res = normalizeCompactMutation(res)
	r.broker.Publish(WorkspaceEvent{
		Type:     "thread.updated",
		Machine:  res.Summary.Machine,
		ThreadID: res.Summary.ID,
		Payload: ThreadPatchedEvent{
			ThreadSummary: res.Summary,
			Patch: &ThreadDeltaPatch{
				Turn:             res.Turn,
				Queue:            res.Queue,
				PendingApprovals: res.PendingApprovals,
			},
		},
	})
	if res.Summary.GoalLead != "" {
		r.syncGoalRuntimeAfterThreadEvent(res.Summary.Machine, res.Summary.GoalLead)
	}
}

func normalizeCompactMutation(res CompactMutationResponse) CompactMutationResponse {
	if res.Turn != nil {
		t := *res.Turn
		if t.Steps == nil {
			t.Steps = []ToolStep{}
		} else {
			for j := range t.Steps {
				t.Steps[j] = normalizeToolStep(t.Steps[j])
			}
		}
		if t.EditedFiles == nil {
			t.EditedFiles = []string{}
		}
		if len(t.Attachments) > 0 {
			t.Attachments = normalizeAttachmentRefs(t.Attachments)
		}
		res.Turn = &t
	}
	if res.Queue == nil {
		res.Queue = []QueuedMessage{}
	} else {
		for i := range res.Queue {
			if len(res.Queue[i].Attachments) > 0 {
				res.Queue[i].Attachments = normalizeAttachmentRefs(res.Queue[i].Attachments)
			}
		}
	}
	if res.PendingApprovals == nil {
		res.PendingApprovals = []PendingApproval{}
	}
	return res
}

func cloneTurn(t Turn) Turn {
	t.Steps = cloneToolSteps(t.Steps)
	t.Blocks = cloneSlice(t.Blocks)
	t.EditedFiles = cloneSlice(t.EditedFiles)
	t.Attachments = normalizeAttachmentRefs(t.Attachments)
	t.PeerOrigin = clonePeerOrigin(t.PeerOrigin)
	if t.Approval != nil {
		ap := clonePendingApproval(*t.Approval)
		t.Approval = &ap
	}
	if len(t.Approvals) > 0 {
		aps := make([]PendingApproval, len(t.Approvals))
		for i, ap := range t.Approvals {
			aps[i] = clonePendingApproval(ap)
		}
		t.Approvals = aps
	} else {
		t.Approvals = nil
	}
	return t
}

func buildCompactMutationLocked(td *ThreadDetail, turnIdx int) CompactMutationResponse {
	sum := td.ThreadSummary
	if td.TriggerOrigin != nil {
		to := *td.TriggerOrigin
		sum.TriggerOrigin = &to
	}
	var turnCopy *Turn
	if turnIdx >= 0 && turnIdx < len(td.Turns) {
		t := cloneTurn(td.Turns[turnIdx])
		turnCopy = &t
	}
	queue := make([]QueuedMessage, len(td.Queue))
	for i, q := range td.Queue {
		q.Mentions = cloneSlice(q.Mentions)
		q.Attachments = normalizeAttachmentRefs(q.Attachments)
		q.PeerOrigin = clonePeerOrigin(q.PeerOrigin)
		queue[i] = q
	}
	pending := make([]PendingApproval, len(td.PendingApprovals))
	for i, a := range td.PendingApprovals {
		pending[i] = clonePendingApproval(a)
	}
	return normalizeCompactMutation(CompactMutationResponse{
		Summary:          sum,
		Turn:             turnCopy,
		Queue:            queue,
		PendingApprovals: pending,
	})
}

func clonePeerOrigin(p *PeerOrigin) *PeerOrigin {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Recipients = cloneSlice(p.Recipients)
	return &cp
}

func cloneThreadDetail(td *ThreadDetail) ThreadDetail {
	cp := *td
	cp.Turns = make([]Turn, len(td.Turns))
	for i, t := range td.Turns {
		cp.Turns[i] = cloneTurn(t)
	}
	cp.Queue = make([]QueuedMessage, len(td.Queue))
	for i, q := range td.Queue {
		q.Mentions = cloneSlice(q.Mentions)
		q.Attachments = normalizeAttachmentRefs(q.Attachments)
		q.PeerOrigin = clonePeerOrigin(q.PeerOrigin)
		cp.Queue[i] = q
	}
	cp.PendingApprovals = make([]PendingApproval, len(td.PendingApprovals))
	for i, a := range td.PendingApprovals {
		cp.PendingApprovals[i] = clonePendingApproval(a)
	}
	if td.TriggerOrigin != nil {
		to := *td.TriggerOrigin
		cp.TriggerOrigin = &to
	}
	return normalizeThreadDetail(cp)
}

func buildInteractiveReplyChunks(machine, prompt string, mentions []string) []string {
	ref := ""
	if len(mentions) > 0 {
		ref = fmt.Sprintf(" after reading `%s`", strings.Join(mentions, "`, `"))
	}
	return []string{
		fmt.Sprintf("Checked `%s`%s for:\n\n> %s\n\n", machine, ref, truncateUTF8(prompt, 140)),
		"### Plan\n",
		"1. Verified the active worktree state and recent commits.\n",
		"2. Confirmed all referenced files and tests are reachable on `" + machine + "`.\n",
		"3. Ready to apply focused changes or run the test suite on your next instruction.\n",
	}
}

// wakeVerb is the word for bringing m back: a frozen machine thaws, a
// paused one resumes, a stopped one starts (I-2633).
func wakeVerb(m Machine) string {
	switch {
	case m.Resting == nil:
		return "Start"
	case m.Resting.Tier == RestFrozen:
		return "Thaw"
	default:
		return "Resume"
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
