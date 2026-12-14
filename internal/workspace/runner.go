package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	errThreadNotFound   = errors.New("thread not found")
	errQueuedNotFound   = errors.New("queued message not found")
	errInvalidTitle     = errors.New("title cannot be empty")
	errInvalidForkTurn  = errors.New("invalid turn_index for fork")
	errInvalidRerunTurn = errors.New("invalid turn_index for rerun")
)

type threadPatch struct {
	Title      *string
	Settled    *bool
	Pinned     *bool
	Agent      *AgentKind
	Model      *string
	Effort     *EffortLevel
	Worktree   *string
	Branch     *string
	AccessMode *AccessMode
}

type activeRun struct {
	cancel  context.CancelFunc
	turnID  string
	setMode func(AccessMode)
}

type toolApprovalDecision struct {
	Allow        bool
	AllowSession bool
}

type pendingToolApproval struct {
	approval   PendingApproval
	toolName   string
	turnID     string
	decisionCh chan toolApprovalDecision
}

// ThreadRunner manages real local transcript integration, interactive thread
// creation, message queueing/steering/cancellation, live SSE streaming, and
// demo fleet scenarios.
type ThreadRunner struct {
	fleet       *FleetManager
	gov         *GovernanceManager
	scanner     *TranscriptScanner
	models      *ModelDiscovery
	broker      *EventBroker
	agyACP      *agyACPManager
	geminiACP   *agyACPManager
	opencodeACP *agyACPManager
	codexApp    *codexAppServerManager
	piRPC       *piRPCManager
	demo        bool

	streamStepDelay time.Duration
	simulateLocal   bool // test-only hook; always false in production
	titleGenTimeout time.Duration
	titleExecFn     func(context.Context, asideRunSpec) (asideExecResult, error)
	titleSem        chan struct{}
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	worktreesCache  *Coalescer

	mu                  sync.Mutex
	storeMu             sync.Mutex // lock order: storeMu -> mu (never reverse)
	closed              bool
	store               *ThreadStore
	dirtyPersist        map[string]struct{}                      // key: machine + "\x00" + threadID (queued for async disk save)
	deletedPersist      map[string]string                        // key: machine + "\x00" + threadID -> threadID (queued for async disk delete)
	persistSignal       chan struct{}
	persistFlushCh      chan chan struct{}
	persistStopCh       chan struct{}
	persistDoneCh       chan struct{}
	persistStopOnce     sync.Once
	demoIDs             map[string]bool                          // key: machine + "\x00" + threadID (never persisted)
	persistedIndex      map[string]ThreadSummary                 // key: machine + "\x00" + threadID (reconciled summaries on disk)
	managed             map[string]*ThreadDetail                 // key: machine + "\x00" + threadID (loaded/active threads)
	patches             map[string]*threadPatch                  // key: machine + "\x00" + threadID
	active              map[string]*activeRun                    // key: machine + "\x00" + threadID
	deleted             map[string]bool                          // key: machine + "\x00" + threadID
	providerSessions    map[string]map[AgentKind]providerSession // key: machine + "\x00" + threadID -> agent -> {sessionID, turnCount}
	forkNext            map[string]bool                          // key: machine + "\x00" + threadID -> pass --fork-session on next resume
	pendingPriorContext map[string]string                        // key: machine + "\x00" + threadID -> concise prior-turns context for next CLI turn
	skipPriorContext    map[string]bool                          // key: machine + "\x00" + threadID -> /clear fresh session skips prior context on next turn
	titleManual         map[string]bool                          // key: machine + "\x00" + threadID -> true when user explicitly named/renamed thread
	titleNeedsRefine    map[string]bool                          // key: machine + "\x00" + threadID -> true when initial title requested post-turn refinement
	titleGenInFlight    map[string]bool                          // key: machine + "\x00" + threadID -> deduplicates concurrent auto-title jobs
	toolApprovals       map[string]*pendingToolApproval          // key: machine + "\x00" + approvalID
	sessionAllowedTools map[string]map[string]bool               // key: machine + "\x00" + threadID -> toolName(lower) -> allowed
	onTurnDone          func(machine, threadID, title string, dur time.Duration)
	onApprovalNeeded    func(machine, threadID, kind, target string)
	onCommandActivity   func()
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
		fleet:               fleet,
		gov:                 gov,
		scanner:             scanner,
		models:              models,
		broker:              broker,
		demo:                demo,
		streamStepDelay:     180 * time.Millisecond,
		titleGenTimeout:     defaultTitleGenTimeout,
		titleSem:            make(chan struct{}, maxConcurrentTitleGenerations),
		bgCtx:               bgCtx,
		bgCancel:            bgCancel,
		worktreesCache:      NewCoalescer(2 * time.Second),
		dirtyPersist:        make(map[string]struct{}),
		deletedPersist:      make(map[string]string),
		persistSignal:       make(chan struct{}, 1),
		persistFlushCh:      make(chan chan struct{}),
		persistStopCh:       make(chan struct{}),
		persistDoneCh:       make(chan struct{}),
		demoIDs:             make(map[string]bool),
		persistedIndex:      make(map[string]ThreadSummary),
		managed:             make(map[string]*ThreadDetail),
		patches:             make(map[string]*threadPatch),
		active:              make(map[string]*activeRun),
		deleted:             make(map[string]bool),
		providerSessions:    make(map[string]map[AgentKind]providerSession),
		forkNext:            make(map[string]bool),
		pendingPriorContext: make(map[string]string),
		skipPriorContext:    make(map[string]bool),
		titleManual:         make(map[string]bool),
		titleNeedsRefine:    make(map[string]bool),
		titleGenInFlight:    make(map[string]bool),
		toolApprovals:       make(map[string]*pendingToolApproval),
		sessionAllowedTools: make(map[string]map[string]bool),
	}
	homeDir := ""
	if scanner != nil {
		homeDir = scanner.homeDir
	}
	r.agyACP = newAgyACPManager(r, homeDir)
	r.geminiACP = newAgentACPManager(r, AgentGemini, homeDir)
	r.opencodeACP = newAgentACPManager(r, AgentOpenCode, homeDir)
	r.codexApp = newCodexAppServerManager(r, homeDir)
	r.piRPC = newPiRPCManager(r, homeDir)
	go r.persistLoop()
	if demo {
		r.seedDemoThreads()
	}
	gov.SetApprovalCallback(r.handleApprovalResolved)
	return r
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
	sums := store.LoadIndex(localSlug)
	r.mu.Lock()
	r.store = store
	for _, sum := range sums {
		k := threadKey(sum.Machine, sum.ID)
		if r.deleted[k] || r.demoIDs[k] {
			continue
		}
		r.persistedIndex[k] = sum
	}
	r.mu.Unlock()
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
	for k := range r.toolApprovals {
		delete(r.toolApprovals, k)
	}
	r.mu.Unlock()
	r.persistStopOnce.Do(func() {
		if r.persistStopCh != nil {
			close(r.persistStopCh)
		}
	})
	if r.persistDoneCh != nil {
		<-r.persistDoneCh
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
}

// setActiveModeHook registers (or clears when fn is nil) a live mode-switch
// callback on the currently executing turn for (machine, threadID).
func (r *ThreadRunner) setActiveModeHook(machine, threadID, turnID string, fn func(AccessMode)) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if act, ok := r.active[k]; ok && act != nil && act.turnID == turnID {
		act.setMode = fn
	}
	r.mu.Unlock()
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
	r.providerSessions[k][agent] = providerSession{
		SessionID: sessionID,
		TurnCount: turnCount,
	}
}

// markPersistDirtyLocked queues (machine, id) for asynchronous coalesced disk
// persistence without cloning multi-megabyte thread histories on the request
// hot path. Caller must hold r.mu.
func (r *ThreadRunner) markPersistDirtyLocked(machine, id string) {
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

// FlushPersistence blocks until all previously queued disk persistence writes
// have completed. Safe to call concurrently or after Close.
func (r *ThreadRunner) FlushPersistence() {
	if r == nil || r.persistFlushCh == nil || r.persistDoneCh == nil {
		return
	}
	done := make(chan struct{})
	select {
	case r.persistFlushCh <- done:
		select {
		case <-done:
		case <-r.persistDoneCh:
		}
	case <-r.persistDoneCh:
	}
}

func (r *ThreadRunner) persistLoop() {
	defer close(r.persistDoneCh)
	for {
		select {
		case <-r.persistSignal:
			r.drainPersistBatch()
		case done := <-r.persistFlushCh:
			r.drainPersistBatch()
			close(done)
		case <-r.persistStopCh:
			r.drainPersistBatch()
			return
		}
	}
}

func (r *ThreadRunner) drainPersistBatch() {
	for {
		r.mu.Lock()
		store := r.store
		if store == nil || (len(r.dirtyPersist) == 0 && len(r.deletedPersist) == 0) {
			r.mu.Unlock()
			return
		}
		dirtyKeys := make([]string, 0, len(r.dirtyPersist))
		for k := range r.dirtyPersist {
			dirtyKeys = append(dirtyKeys, k)
			delete(r.dirtyPersist, k)
		}
		deletedIDs := make([]string, 0, len(r.deletedPersist))
		for k, id := range r.deletedPersist {
			deletedIDs = append(deletedIDs, id)
			delete(r.deletedPersist, k)
		}
		r.mu.Unlock()

		r.storeMu.Lock()
		for _, k := range dirtyKeys {
			r.mu.Lock()
			td, ok := r.managed[k]
			var rec persistedThreadRecord
			hasRec := false
			if ok && td != nil && !r.deleted[k] && !r.demoIDs[k] {
				cp := cloneThreadDetail(td)
				r.persistedIndex[k] = cp.ThreadSummary
				rec = persistedThreadRecord{
					Version:             threadStoreVersion,
					Detail:              cp,
					ProviderSessions:    cloneProviderSessions(r.providerSessions[k]),
					ForkNext:            r.forkNext[k],
					PendingPriorContext: r.pendingPriorContext[k],
					TitleManual:         r.titleManual[k],
				}
				hasRec = true
			}
			r.mu.Unlock()
			if hasRec {
				_ = store.SaveThread(rec)
			}
		}
		for _, id := range deletedIDs {
			store.DeleteThread(id)
		}
		r.mu.Lock()
		summaries := make([]ThreadSummary, 0, len(r.persistedIndex))
		for _, sum := range r.persistedIndex {
			summaries = append(summaries, sum)
		}
		r.mu.Unlock()
		_ = store.SaveIndex(summaries)
		r.storeMu.Unlock()
	}
}

func (r *ThreadRunner) prunePersistedLocked(keepKey string) []string {
	if len(r.persistedIndex) <= maxPersistedThreads {
		return nil
	}
	type candidate struct {
		key string
		sum ThreadSummary
	}
	cands := make([]candidate, 0, len(r.persistedIndex))
	for k, sum := range r.persistedIndex {
		if k == keepKey || sum.Pinned {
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
	excess := len(r.persistedIndex) - maxPersistedThreads
	if excess > len(cands) {
		excess = len(cands)
	}
	prunedIDs := make([]string, 0, excess)
	for i := 0; i < excess; i++ {
		c := cands[i]
		delete(r.persistedIndex, c.key)
		delete(r.managed, c.key)
		delete(r.patches, c.key)
		delete(r.providerSessions, c.key)
		delete(r.forkNext, c.key)
		delete(r.pendingPriorContext, c.key)
		delete(r.sessionAllowedTools, c.key)
		delete(r.titleManual, c.key)
		delete(r.titleNeedsRefine, c.key)
		prunedIDs = append(prunedIDs, c.sum.ID)
	}
	return prunedIDs
}

func threadKey(machine, id string) string {
	return machine + "\x00" + id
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
	for k, p := range r.patches {
		if r.deleted[k] {
			continue
		}
		if sum, exists := byKey[k]; exists {
			applyPatchToSummary(&sum, p)
			byKey[k] = sum
		}
	}
	r.mu.Unlock()

	// 3. Reconcile pending approvals (governance + live tool_exec) & bucket assignment.
	out := make([]ThreadSummary, 0, len(byKey))
	for _, sum := range byKey {
		approvals := r.approvalsForThread(sum.Machine, sum.ID)
		hasPending := false
		for _, a := range approvals {
			if a.Status == "pending" {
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
		if pa != nil && pa.approval.Machine == machine && pa.approval.ThreadID == threadID {
			toolAps = append(toolAps, pa.approval)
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

	r.mu.Lock()
	if r.deleted[k] {
		r.mu.Unlock()
		return ThreadDetail{}, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
	}
	if td, ok := r.managed[k]; ok {
		cp := cloneThreadDetail(td)
		r.mu.Unlock()
		cp.PendingApprovals = r.mergeThreadApprovals(machine, id, cp.PendingApprovals)
		return normalizeThreadDetail(cp), nil
	}
	store := r.store
	r.mu.Unlock()

	if store != nil && r.fleet.IsLocal(machine) {
		if td, ok := r.loadPersistedIntoManaged(store, machine, id); ok {
			r.mu.Lock()
			cp := cloneThreadDetail(td)
			r.mu.Unlock()
			cp.PendingApprovals = r.mergeThreadApprovals(machine, id, cp.PendingApprovals)
			return normalizeThreadDetail(cp), nil
		}
	}

	return ThreadDetail{}, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
}

func (r *ThreadRunner) loadPersistedIntoManaged(store *ThreadStore, machine, id string) (*ThreadDetail, bool) {
	rec, ok := store.LoadThread(id, machine)
	if !ok {
		return nil, false
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted[k] {
		return nil, false
	}
	if existing, exists := r.managed[k]; exists {
		return existing, true
	}
	td := cloneThreadDetail(&rec.Detail)
	if p := r.patches[k]; p != nil {
		applyPatchToSummary(&td.ThreadSummary, p)
	}
	r.managed[k] = &td
	r.persistedIndex[k] = td.ThreadSummary
	if len(rec.ProviderSessions) > 0 {
		r.providerSessions[k] = cloneProviderSessions(rec.ProviderSessions)
	}
	if rec.ForkNext {
		r.forkNext[k] = true
	}
	if rec.PendingPriorContext != "" {
		r.pendingPriorContext[k] = rec.PendingPriorContext
	}
	if rec.TitleManual {
		r.titleManual[k] = true
	}
	return &td, true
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
		model = r.defaultModel(ctx, agent)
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
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:         id,
			Machine:    machine,
			Title:      title,
			Agent:      agent,
			Model:      model,
			Effort:     effort,
			Worktree:   wtPath,
			Branch:     branch,
			AccessMode: access,
			Bucket:     BucketReady,
			Status:     "idle",
			UpdatedAt:  nowStr,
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
	if strings.TrimSpace(req.Prompt) == "" && len(req.Attachments) == 0 {
		r.markPersistDirtyLocked(machine, id)
	}
	r.mu.Unlock()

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
	return cp, nil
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
	var latestCtx, totalOut int64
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
			t.Steps = cloneToolSteps(t.Steps)
			t.Blocks = cloneSlice(t.Blocks)
			t.EditedFiles = cloneSlice(t.EditedFiles)
			t.Attachments = normalizeAttachmentRefs(t.Attachments)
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
			if t.ContextTokens > 0 {
				latestCtx = t.ContextTokens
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
			ContextTokens: latestCtx,
			OutputTokens:  totalOut,
			UpdatedAt:     nowStr,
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
		if ps, ok := r.providerSessions[srcKey][src.Agent]; ok && ps.SessionID != "" && ps.TurnCount == len(clonedTurns) {
			r.setProviderSessionLocked(newKey, src.Agent, ps.SessionID, ps.TurnCount)
			r.forkNext[newKey] = true
		}
	}
	if !r.forkNext[newKey] && len(clonedTurns) > 0 {
		r.pendingPriorContext[newKey] = buildPriorTurnsContextSummary(clonedTurns)
	}
	r.markPersistDirtyLocked(machine, newID)
	cp := cloneThreadDetail(td)
	r.mu.Unlock()

	r.publishThread(cp)
	return cp, nil
}

// DeleteThread deletes a managed thread or hides a local disk transcript cleanly.
func (r *ThreadRunner) DeleteThread(ctx context.Context, machine, id string) error {
	if _, err := r.GetThread(ctx, machine, id); err != nil {
		return err
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	if act, ok := r.active[k]; ok {
		if act != nil && act.cancel != nil {
			act.cancel()
		}
		delete(r.active, k)
	}
	cancelled := r.cancelThreadToolApprovalsLocked(machine, id, true)
	r.markPersistDeletedLocked(machine, id)
	delete(r.managed, k)
	delete(r.persistedIndex, k)
	delete(r.patches, k)
	delete(r.providerSessions, k)
	delete(r.forkNext, k)
	delete(r.pendingPriorContext, k)
	delete(r.sessionAllowedTools, k)
	delete(r.titleManual, k)
	delete(r.titleNeedsRefine, k)
	r.deleted[k] = true
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, id, cancelled)
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	return nil
}

// SendMessage handles send, steer, and queue without ever returning 409 Conflict.
func (r *ThreadRunner) SendMessage(ctx context.Context, machine, id string, req SendMessageRequest) (ThreadDetail, error) {
	detail, _, err := r.sendMessage(ctx, machine, id, req, true)
	return detail, err
}

// SendMessageCompact performs SendMessage in O(1) without deep-cloning full
// thread history, returning only the updated summary, affected turn, queue, and approvals.
func (r *ThreadRunner) SendMessageCompact(ctx context.Context, machine, id string, req SendMessageRequest) (CompactMutationResponse, error) {
	_, compact, err := r.sendMessage(ctx, machine, id, req, false)
	return compact, err
}

func (r *ThreadRunner) sendMessage(ctx context.Context, machine, id string, req SendMessageRequest, wantFull bool) (ThreadDetail, CompactMutationResponse, error) {
	text := strings.TrimSpace(req.Text)
	atts := normalizeAttachmentRefs(req.Attachments)
	if text == "" && len(atts) == 0 {
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("message text required")
	}
	mode := req.Mode
	if mode == "" {
		mode = "send"
	}

	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, err
	}

	k := threadKey(machine, id)
	r.mu.Lock()
	_, isRunning := r.active[k]

	// Only enqueue when a runner goroutine is actively executing this thread.
	// If r.active[k] == nil (for instance, a local disk transcript modified <25s ago
	// by an external tmux session), dispatch immediately so the message is never
	// stranded in UP NEXT forever.
	if isRunning && (mode == "queue" || mode == "send") {
		qm := QueuedMessage{
			ID:          "q-" + shortRandHex(4),
			Text:        text,
			Attachments: atts,
			CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		}
		td.Queue = append(td.Queue, qm)
		td.UpdatedAt = qm.CreatedAt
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

	var cancelledApprovals []PendingApproval
	if mode == "steer" && isRunning {
		if act := r.active[k]; act != nil {
			act.cancel()
		}
		delete(r.active, k)
		cancelledApprovals = r.cancelThreadToolApprovalsLocked(machine, id, false)
		if len(td.Turns) > 0 {
			last := &td.Turns[len(td.Turns)-1]
			last.Streaming = false
		}
	}

	if eff := normalizeEffort(req.Effort); eff != "" {
		td.Effort = eff
	}

	// Clear any previous PlanReady state whenever a new turn is dispatched (approve or revise).
	if len(td.Turns) > 0 {
		td.Turns[len(td.Turns)-1].PlanReady = false
	}

	var systemNote string
	if req.FreshSession {
		delete(r.providerSessions, k)
		delete(r.forkNext, k)
		delete(r.pendingPriorContext, k)
		r.skipPriorContext[k] = true
		systemNote = "Fresh session"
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
	td.Settled = false
	td.Status = "working"
	td.Bucket = BucketActive
	td.StatusLine = "Starting turn"
	nowStr := time.Now().UTC().Format(time.RFC3339)
	td.UpdatedAt = nowStr

	turnID := "turn-" + shortRandHex(5)
	newTurn := Turn{
		ID:          turnID,
		Index:       len(td.Turns),
		Prompt:      text,
		SystemNote:  systemNote,
		CreatedAt:   nowStr,
		Steps:       []ToolStep{},
		AssistantMD: "",
		Streaming:   true,
		EditedFiles: []string{},
		Attachments: atts,
		AccessMode:  td.AccessMode,
	}
	td.Turns = append(td.Turns, newTurn)
	td.TurnCount = len(td.Turns)

	runCtx, cancel := context.WithCancel(context.Background())
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID}

	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, len(td.Turns)-1)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	shouldAutoTitle := len(td.Turns) == 1 && !r.titleManual[k] && (text != "" || len(atts) > 0)
	initialExpectedTitle := td.Title
	r.mu.Unlock()

	// Dispatch the agent turn immediately before SSE fanout so agent startup
	// overlaps with client notification and HTTP response writes.
	go r.executeTurn(runCtx, machine, id, turnID, text, req.Mentions, atts)
	if shouldAutoTitle {
		go r.maybeGenerateInitialTitle(machine, id, initialExpectedTitle, text, atts)
	}
	r.publishCancelledToolApprovals(machine, id, cancelledApprovals)
	r.publishThreadPatch(compact)

	return cp, compact, nil
}

// RerunTurn cancels any active run on the thread, truncates turns from turnIndex
// onward, clears or forks the CLI session cleanly, and dispatches a fresh turn.
func (r *ThreadRunner) RerunTurn(ctx context.Context, machine, threadID string, turnIndex int, req RerunTurnRequest) (*ThreadDetail, error) {
	text := strings.TrimSpace(req.Text)
	atts := normalizeAttachmentRefs(req.Attachments)
	if text == "" && len(atts) == 0 {
		return nil, errors.New("message text required")
	}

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

	if act, ok := r.active[k]; ok {
		if act != nil && act.cancel != nil {
			act.cancel()
		}
		delete(r.active, k)
	}
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, threadID, true)

	// Collect any tool_exec approval IDs belonging to truncated turns so they are dropped cleanly.
	droppedApprovalIDs := make(map[string]bool)
	for i := turnIndex; i < len(td.Turns); i++ {
		if td.Turns[i].Approval != nil && td.Turns[i].Approval.Kind == "tool_exec" {
			droppedApprovalIDs[td.Turns[i].Approval.ID] = true
		}
	}
	if len(droppedApprovalIDs) > 0 {
		kept := td.PendingApprovals[:0]
		for _, a := range td.PendingApprovals {
			if droppedApprovalIDs[a.ID] {
				continue
			}
			kept = append(kept, a)
		}
		td.PendingApprovals = kept
	}

	td.Turns = append([]Turn{}, td.Turns[:turnIndex]...)
	td.Queue = []QueuedMessage{}

	var latestCtx, totalOut int64
	var diffAdd, diffDel int
	for i := range td.Turns {
		td.Turns[i].Index = i
		td.Turns[i].Streaming = false
		td.Turns[i].PlanReady = false
		if td.Turns[i].ContextTokens > 0 {
			latestCtx = td.Turns[i].ContextTokens
		}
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
	td.ContextTokens = latestCtx
	td.OutputTokens = totalOut

	// Always clear provider CLI sessions so truncated turns (turnIndex..N) never
	// leak into model context. When surviving turns 0..turnIndex-1 exist, inject
	// a concise summary of them into the rerun CLI prompt.
	delete(r.providerSessions, k)
	delete(r.forkNext, k)
	if turnIndex > 0 {
		r.pendingPriorContext[k] = buildPriorTurnsContextSummary(td.Turns)
	} else {
		delete(r.pendingPriorContext, k)
	}
	r.markPersistDirtyLocked(machine, threadID)
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)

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
	for _, q := range td.Queue {
		if q.ID == qid {
			found = true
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

// CompactThread compacts the thread's conversation context. For providers with
// native /compact on an active session (Claude Code and Antigravity CLI), it
// dispatches the provider's native /compact command; otherwise it summarizes
// prior turns into a fresh compacted handoff context and resets the session.
func (r *ThreadRunner) CompactThread(ctx context.Context, machine, id, instructions string) (ThreadDetail, error) {
	detail, _, err := r.compactThread(ctx, machine, id, instructions, true)
	return detail, err
}

// CompactThreadCompact performs CompactThread returning only the compact mutation payload.
func (r *ThreadRunner) CompactThreadCompact(ctx context.Context, machine, id, instructions string) (CompactMutationResponse, error) {
	_, compact, err := r.compactThread(ctx, machine, id, instructions, false)
	return compact, err
}

func (r *ThreadRunner) compactThread(ctx context.Context, machine, id, instructions string, wantFull bool) (ThreadDetail, CompactMutationResponse, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, CompactMutationResponse{}, err
	}
	k := threadKey(machine, id)
	instructions = strings.TrimSpace(instructions)

	r.mu.Lock()
	if _, running := r.active[k]; running {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("cannot compact while a turn is running")
	}
	if len(td.Turns) == 0 {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("nothing to compact yet")
	}

	agent := td.Agent
	if agent == "" {
		agent = AgentClaude
	}
	ps, hasSession := r.providerSessions[k][agent]
	useNative := r.fleet.IsLocal(machine) && !r.simulateLocal && hasSession && ps.SessionID != "" &&
		ps.TurnCount == len(td.Turns) && (agent == AgentAgy || agent == AgentClaude)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	if useNative {
		prompt := "/compact"
		if instructions != "" {
			prompt = "/compact " + instructions
		}
		td.Settled = false
		td.Status = "working"
		td.Bucket = BucketActive
		td.StatusLine = "Compacting context"
		td.UpdatedAt = nowStr

		turnID := "turn-" + shortRandHex(5)
		newTurn := Turn{
			ID:          turnID,
			Index:       len(td.Turns),
			Prompt:      prompt,
			SystemNote:  "Context compaction",
			CreatedAt:   nowStr,
			Steps:       []ToolStep{},
			AssistantMD: "",
			Streaming:   true,
			EditedFiles: []string{},
			AccessMode:  td.AccessMode,
		}
		td.Turns = append(td.Turns, newTurn)
		td.TurnCount = len(td.Turns)

		runCtx, cancel := context.WithCancel(context.Background())
		r.active[k] = &activeRun{cancel: cancel, turnID: turnID}

		r.markPersistDirtyLocked(machine, id)
		compact := buildCompactMutationLocked(td, len(td.Turns)-1)
		var cp ThreadDetail
		if wantFull {
			cp = cloneThreadDetail(td)
		}
		r.mu.Unlock()

		go r.executeTurn(runCtx, machine, id, turnID, prompt, nil, nil)
		r.publishThreadPatch(compact)
		return cp, compact, nil
	}

	// Structured local compaction fallback for providers without native /compact
	// or threads that have not established a provider session yet.
	summary := buildCompactedThreadSummary(td.Turns, instructions)
	delete(r.providerSessions, k)
	delete(r.forkNext, k)
	r.pendingPriorContext[k] = summary

	turnID := "turn-" + shortRandHex(5)
	note := "Context compacted"
	if instructions != "" {
		note = "Context compacted · " + truncateUTF8(instructions, 64)
	}
	compactedTurn := Turn{
		ID:          turnID,
		Index:       len(td.Turns),
		Prompt:      "",
		SystemNote:  note,
		CreatedAt:   nowStr,
		Steps:       []ToolStep{},
		AssistantMD: fmt.Sprintf("Compacted %d earlier turns into a fresh context summary. Your next message continues from this summary.", len(td.Turns)),
		Streaming:   false,
		EditedFiles: []string{},
		AccessMode:  td.AccessMode,
	}
	td.Turns = append(td.Turns, compactedTurn)
	td.TurnCount = len(td.Turns)
	td.ContextTokens = 0
	td.UpdatedAt = nowStr

	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, len(td.Turns)-1)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	r.mu.Unlock()

	r.publishThreadPatch(compact)
	return cp, compact, nil
}

// RunThreadShell executes an inline `!cmd` shell command inside the thread's
// active worktree and records it as a bash ToolStep turn visible to both the
// user and subsequent agent turns.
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
	if _, running := r.active[k]; running {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("wait for the current turn to finish before running a shell command")
	}
	workDir := r.fleet.LocalRepo()
	if td.Worktree != "" {
		workDir = td.Worktree
	}
	if !r.fleet.IsLocal(machine) || r.simulateLocal {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errors.New("inline shell commands are only available on the local machine")
	}
	r.mu.Unlock()

	out, code, durMs := execInlineShellCommand(ctx, workDir, cmdText)
	nowStr := time.Now().UTC().Format(time.RFC3339)
	status := "ok"
	errMsg := ""
	if code != 0 {
		status = "error"
		errMsg = fmt.Sprintf("exited with code %d", code)
	}
	exitCode := code
	step := ToolStep{
		ID:         "step-sh-" + shortRandHex(4),
		Kind:       "bash",
		Label:      "Run " + truncateUTF8(cmdText, 56),
		Command:    cmdText,
		Detail:     cmdText,
		Output:     out,
		ExitCode:   &exitCode,
		ErrorMsg:   errMsg,
		Status:     status,
		DurationMs: durMs,
	}

	r.mu.Lock()
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		return ThreadDetail{}, CompactMutationResponse{}, errThreadNotFound
	}
	if td.Title == "" || td.Title == "New thread" {
		td.Title = cleanThreadTitle("! " + cmdText)
	}
	turnID := "turn-" + shortRandHex(5)
	shellTurn := Turn{
		ID:          turnID,
		Index:       len(td.Turns),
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
	}
	td.Turns = append(td.Turns, shellTurn)
	td.TurnCount = len(td.Turns)
	td.UpdatedAt = nowStr
	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, len(td.Turns)-1)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	r.mu.Unlock()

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
	if act, ok := r.active[k]; ok {
		act.cancel()
		delete(r.active, k)
	}
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, id, false)
	turnIdx := -1
	if len(td.Turns) > 0 {
		turnIdx = len(td.Turns) - 1
		last := &td.Turns[turnIdx]
		if last.Streaming {
			last.Streaming = false
			for i := range last.Steps {
				if last.Steps[i].Status == "running" {
					last.Steps[i].Status = "error"
					last.Steps[i].Output = "Stopped by user"
				}
			}
			if last.AssistantMD == "" {
				last.AssistantMD = "_Turn stopped._"
			}
		}
	}
	td.Status = "idle"
	td.StatusLine = ""
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	r.markPersistDirtyLocked(machine, id)
	compact := buildCompactMutationLocked(td, turnIdx)
	var cp ThreadDetail
	if wantFull {
		cp = cloneThreadDetail(td)
	}
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, id, cancelledApprovals)
	r.publishThreadPatch(compact)
	return cp, compact, nil
}

// UpdateThread patches thread metadata (title, settled, pinned, agent, model, effort, worktree, access_mode).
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
	if req.Worktree != nil && r.fleet.IsLocal(machine) {
		wts := r.discoverWorktreesCached(ctx, r.fleet.LocalRepo())
		_, br := ResolveWorktreeForPath(*req.Worktree, wts)
		if br != "" {
			resolvedBranch = &br
		}
	}

	r.mu.Lock()
	p := r.patches[k]
	if p == nil {
		p = &threadPatch{}
		r.patches[k] = p
	}
	if trimmedTitle != nil {
		v := *trimmedTitle
		p.Title = &v
		r.titleManual[k] = true
		delete(r.titleNeedsRefine, k)
	}
	if req.Settled != nil {
		v := *req.Settled
		p.Settled = &v
	}
	if req.Pinned != nil {
		v := *req.Pinned
		p.Pinned = &v
	}
	if req.Agent != nil {
		v := *req.Agent
		p.Agent = &v
	}
	if req.Model != nil {
		v := *req.Model
		p.Model = &v
	} else if agentChanged && fallbackModel != "" {
		v := fallbackModel
		p.Model = &v
	}
	if req.Effort != nil {
		v := normalizeEffort(*req.Effort)
		p.Effort = &v
	} else if agentChanged {
		empty := EffortNone
		p.Effort = &empty
	}
	if req.Worktree != nil {
		v := *req.Worktree
		p.Worktree = &v
	}
	if resolvedBranch != nil {
		p.Branch = resolvedBranch
	}
	if req.AccessMode != nil {
		v := *req.AccessMode
		p.AccessMode = &v
	}

	if agentChanged {
		// Keep r.providerSessions[k] intact so switching providers and switching
		// back before sending a message preserves the native CLI session.
		// executeTurn validates TurnCount at dispatch time and hands off via
		// prior-turn context whenever the target provider lacks a current session.
		delete(r.sessionAllowedTools, k)
	}
	if modeChanged && *req.AccessMode != AccessFull {
		// Clear prior session-wide tool allowances when switching out of YOLO
		// into Ask first or Plan so subsequent tool calls actually pause/gate.
		delete(r.sessionAllowedTools, k)
	}

	applyPatchToSummary(&td.ThreadSummary, p)

	var autoApproved []PendingApproval
	var pendingWakes []chan toolApprovalDecision
	var liveSetMode func(AccessMode)
	var newMode AccessMode
	if modeChanged {
		newMode = *req.AccessMode
		if newMode == AccessFull {
			autoApproved, pendingWakes = r.autoApproveThreadToolApprovalsLocked(machine, id)
		}
		if act, ok := r.active[k]; ok && act != nil && act.setMode != nil {
			liveSetMode = act.setMode
		}
	}

	r.markPersistDirtyLocked(machine, id)
	summary := td.ThreadSummary
	r.mu.Unlock()

	if len(autoApproved) > 0 {
		r.publishAutoApprovedToolApprovals(machine, id, autoApproved)
	}
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.updated",
			Machine:  machine,
			ThreadID: id,
			Payload:  summary,
		})
	}
	if liveSetMode != nil || len(pendingWakes) > 0 {
		// Apply the live mode switch BEFORE unblocking any waiting approval
		// callback so the agent observes the new mode (e.g. Claude
		// set_permission_mode, ACP set_mode, Pi mode file) before issuing its
		// very next tool call.
		go func() {
			if liveSetMode != nil {
				liveSetMode(newMode)
			}
			for _, ch := range pendingWakes {
				select {
				case ch <- toolApprovalDecision{Allow: true, AllowSession: false}:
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
	r.mu.Lock()
	r.managed[k] = td
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID}
	r.markPersistDirtyLocked(machine, threadID)
	cp := cloneThreadDetail(td)
	r.mu.Unlock()

	// Publish thread.updated before governance.updated so subscribers can
	// immediately open GET /machines/{m}/threads/{thread_id} with zero race.
	r.publishThread(cp)
	r.gov.RecordTriggerRun(machine, run)
	go func(runRec TriggerRun) {
		start := time.Now()
		r.executeTurn(runCtx, machine, threadID, turnID, prompt, nil, nil)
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

// HasPendingToolApproval reports whether approvalID is an active mid-turn tool_exec approval.
func (r *ThreadRunner) HasPendingToolApproval(machine, approvalID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.toolApprovals[toolApprovalKey(machine, approvalID)]
	return ok
}

// PendingToolApprovals returns all pending mid-turn tool_exec approvals for machine (or all if machine == "").
func (r *ThreadRunner) PendingToolApprovals(machine string) []PendingApproval {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]PendingApproval, 0, len(r.toolApprovals))
	for _, pa := range r.toolApprovals {
		if pa != nil && pa.approval.Status == "pending" && (machine == "" || pa.approval.Machine == machine) {
			out = append(out, pa.approval)
		}
	}
	return out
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
			seen[pa.approval.ID] = true
			cancelled = append(cancelled, pa.approval)
			select {
			case pa.decisionCh <- toolApprovalDecision{Allow: false}:
			default:
			}
		}
	}

	if td, ok := r.managed[threadKey(machine, threadID)]; ok {
		for i := range td.Turns {
			if td.Turns[i].Approval != nil && td.Turns[i].Approval.Kind == "tool_exec" && td.Turns[i].Approval.Status == "pending" {
				td.Turns[i].Approval.Status = "denied"
				if !seen[td.Turns[i].Approval.ID] {
					seen[td.Turns[i].Approval.ID] = true
					cancelled = append(cancelled, *td.Turns[i].Approval)
				}
			}
		}
		if removeFromThread {
			kept := make([]PendingApproval, 0, len(td.PendingApprovals))
			for _, a := range td.PendingApprovals {
				if a.Kind == "tool_exec" && a.Status == "pending" {
					a.Status = "denied"
					if !seen[a.ID] {
						seen[a.ID] = true
						cancelled = append(cancelled, a)
					}
					continue
				}
				kept = append(kept, a)
			}
			td.PendingApprovals = kept
		} else {
			for i := range td.PendingApprovals {
				if td.PendingApprovals[i].Kind == "tool_exec" && td.PendingApprovals[i].Status == "pending" {
					td.PendingApprovals[i].Status = "denied"
					if !seen[td.PendingApprovals[i].ID] {
						seen[td.PendingApprovals[i].ID] = true
						cancelled = append(cancelled, td.PendingApprovals[i])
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
		if len(approved) > 0 && !otherPending && td.Status == "needs_you" {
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
	if r.broker != nil {
		for _, ap := range approved {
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

func markToolApprovalDeniedLocked(td *ThreadDetail, approvalID string) *PendingApproval {
	var updated *PendingApproval
	for i := range td.Turns {
		if td.Turns[i].Approval != nil && td.Turns[i].Approval.ID == approvalID && td.Turns[i].Approval.Status == "pending" {
			td.Turns[i].Approval.Status = "denied"
			cp := *td.Turns[i].Approval
			updated = &cp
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

func buildPriorTurnsContextSummary(turns []Turn) string {
	if len(turns) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Prior conversation context (turns 1..%d):\n", len(turns))
	const maxTotal = 4000
	for i, t := range turns {
		if b.Len() >= maxTotal {
			break
		}
		userMsg := truncateUTF8(strings.TrimSpace(t.Prompt), 400)
		asstMsg := truncateUTF8(strings.TrimSpace(t.AssistantMD), 600)
		fmt.Fprintf(&b, "\nTurn %d — User: %s\n", i+1, userMsg)
		if asstMsg != "" {
			fmt.Fprintf(&b, "Assistant: %s\n", asstMsg)
		}
	}
	b.WriteString("\nContinue from this point and respond to the next message:")
	return truncateUTF8(b.String(), maxTotal+256)
}

func (r *ThreadRunner) handleClaudeToolApproval(
	ctx context.Context,
	machine, threadID, turnID, requestID string,
	creq claudeControlRequest,
	stdinWriter *safeStdinWriter,
) bool {
	toolName := fallbackStr(creq.ToolName, creq.DisplayName)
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

	// Auto-allow immediately if the thread is in YOLO mode or user already
	// granted session-level approval for this tool on this thread.
	if r.currentAccessMode(machine, threadID, AccessSupervised) == AccessFull {
		return toolApprovalDecision{Allow: true, AllowSession: false}, false
	}
	if r.isToolAllowedForSession(machine, threadID, toolName) {
		return toolApprovalDecision{Allow: true, AllowSession: true}, false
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

	r.mu.Lock()
	// Re-check under lock so a concurrent UpdateThread -> AccessFull cannot race.
	if td, ok := r.managed[tk]; ok && td != nil && td.AccessMode == AccessFull {
		r.mu.Unlock()
		return toolApprovalDecision{Allow: true, AllowSession: false}, false
	}
	r.toolApprovals[ak] = pa
	var tdPatch CompactMutationResponse
	hasTD := false
	if td, ok := r.managed[tk]; ok {
		matchedTurnIdx := -1
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				apCopy := ap
				td.Turns[i].Approval = &apCopy
				matchedTurnIdx = i
				break
			}
		}
		td.PendingApprovals = append(td.PendingApprovals, ap)
		td.Status = "needs_you"
		td.Bucket = BucketNeedsYou
		td.StatusLine = "Waiting for approval: " + toolName
		td.UpdatedAt = ap.CreatedAt
		tdPatch = buildCompactMutationLocked(td, matchedTurnIdx)
		hasTD = true
	}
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
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
	if onBlocked != nil {
		onBlocked(machine, threadID, "tool_exec", toolName)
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
				if !hasPendingApprovalLocked(td) && td.Status == "needs_you" {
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

// ResolveToolApproval resolves a pending mid-turn tool_exec approval, writes
// the control_response to Claude's stdin pipe via the waiting channel, records
// session-scoped tool allowances, and flips the thread back to active.
func (r *ThreadRunner) ResolveToolApproval(machine, approvalID, decision string) (ApprovalDecisionResponse, error) {
	var allow, allowSession bool
	var status, decScope string

	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "allow_once", "grant":
		allow = true
		status = "granted"
		decScope = "once"
	case "allow_session":
		allow = true
		allowSession = true
		status = "granted"
		decScope = "session"
	case "deny":
		allow = false
		status = "denied"
	default:
		return ApprovalDecisionResponse{}, errors.New("decision must be allow_once, allow_session, grant, or deny")
	}

	ak := toolApprovalKey(machine, approvalID)
	r.mu.Lock()
	pa, ok := r.toolApprovals[ak]
	if !ok || pa == nil {
		r.mu.Unlock()
		return ApprovalDecisionResponse{}, fmt.Errorf("tool approval %q not found", approvalID)
	}
	delete(r.toolApprovals, ak)

	pa.approval.Status = status
	pa.approval.DecisionScope = decScope
	apCopy := pa.approval
	tk := threadKey(machine, pa.approval.ThreadID)

	if allow && allowSession && pa.toolName != "" {
		if r.sessionAllowedTools[tk] == nil {
			r.sessionAllowedTools[tk] = make(map[string]bool)
		}
		r.sessionAllowedTools[tk][strings.ToLower(pa.toolName)] = true
	}

	var tdPatch CompactMutationResponse
	hasTD := false
	if td, exists := r.managed[tk]; exists {
		matchedIdx := -1
		for i := range td.Turns {
			if td.Turns[i].Approval != nil && td.Turns[i].Approval.ID == approvalID {
				cp := apCopy
				td.Turns[i].Approval = &cp
				matchedIdx = i
			}
		}
		otherPending := false
		for i := range td.PendingApprovals {
			if td.PendingApprovals[i].ID == approvalID {
				td.PendingApprovals[i] = apCopy
			} else if td.PendingApprovals[i].Status == "pending" {
				otherPending = true
			}
		}
		if !otherPending {
			td.Status = "working"
			td.Bucket = BucketActive
			if allow {
				td.StatusLine = "Resuming after approval"
			} else {
				td.StatusLine = "Tool denied, continuing"
			}
		}
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		tdPatch = buildCompactMutationLocked(td, matchedIdx)
		hasTD = true
	}
	r.mu.Unlock()

	select {
	case pa.decisionCh <- toolApprovalDecision{Allow: allow, AllowSession: allowSession}:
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
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	if r.gov != nil {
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
		if td.Turns[i].Approval != nil && td.Turns[i].Approval.ID == ap.ID {
			cp := ap
			td.Turns[i].Approval = &cp
		}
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
	td.PendingApprovals = r.gov.ApprovalsForThread(ap.Machine, ap.ThreadID)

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

func (r *ThreadRunner) executeTurn(ctx context.Context, machine, threadID, turnID, prompt string, mentions []string, attachments []AttachmentRef) {
	start := time.Now()

	// Auto-wake resting or frozen machine before running the turn!
	if m, ok := r.fleet.Get(machine); ok && (m.Resting != nil || m.State != StateRunning) {
		wakeStep := ToolStep{
			ID:     "step-wake-" + shortRandHex(3),
			Kind:   "other",
			Label:  fmt.Sprintf("Wake %s from %s", machine, restingLabel(m)),
			Status: "running",
		}
		r.emitStep(machine, threadID, turnID, wakeStep)
		wakeMs, err := r.fleet.WakeAndWait(ctx, machine)
		if err != nil {
			wakeStep.Status = "error"
			r.emitStep(machine, threadID, turnID, wakeStep)
			return
		}
		wakeStep.Status = "ok"
		wakeStep.DurationMs = wakeMs
		wakeStep.Output = fmt.Sprintf("Machine awake in %dms", wakeMs)
		r.emitStep(machine, threadID, turnID, wakeStep)
	}

	// Local machine ALWAYS dispatches to the real installed agent CLI (even when --demo=true
	// overlays remote demo machines in the fleet). Only synthetic remote machines (or explicit
	// unit-test simulateLocal overrides) use simulated replies.
	if r.fleet.IsLocal(machine) && !r.simulateLocal {
		k := threadKey(machine, threadID)
		r.mu.Lock()
		td := r.managed[k]
		agent := AgentClaude
		if td != nil && td.Agent != "" {
			agent = td.Agent
		}
		priorCount := 0
		if td != nil && len(td.Turns) > 1 {
			priorCount = len(td.Turns) - 1
		}
		var sessID string
		var forkSess bool
		if ps, ok := r.providerSessions[k][agent]; ok && ps.SessionID != "" && ps.TurnCount == priorCount {
			sessID = ps.SessionID
			forkSess = r.forkNext[k]
		}
		effectivePrompt := prompt
		skipPrior := r.skipPriorContext[k]
		delete(r.skipPriorContext, k)
		priorCtx := r.pendingPriorContext[k]
		delete(r.pendingPriorContext, k)
		fallbackPriorCtx := ""
		if !skipPrior {
			fallbackPriorCtx = priorCtx
			if fallbackPriorCtx == "" && priorCount > 0 && td != nil {
				fallbackPriorCtx = buildPriorTurnsContextSummary(td.Turns[:priorCount])
			}
			if sessID == "" && priorCtx == "" {
				priorCtx = fallbackPriorCtx
			}
		} else {
			priorCtx = ""
		}
		if priorCtx != "" {
			effectivePrompt = priorCtx + "\n\n" + prompt
		}
		spec := cliRunSpec{
			Agent:        agent,
			WorkDir:      r.fleet.LocalRepo(),
			HomeDir:      r.scanner.homeDir,
			SessionID:    sessID,
			ForkSession:  forkSess,
			Prompt:       effectivePrompt,
			PriorContext: fallbackPriorCtx,
			Mentions:     mentions,
			Attachments:  attachments,
		}
		if td != nil {
			spec.Model = td.Model
			spec.Effort = td.Effort
			spec.AccessMode = td.AccessMode
			if td.Worktree != "" {
				spec.WorkDir = td.Worktree
			}
		}
		r.mu.Unlock()

		dispatchedPrompt, resolvedSkills := resolvePromptSkillDispatch(spec.Agent, spec.WorkDir, spec.HomeDir, prompt, priorCtx != "")
		if priorCtx != "" {
			spec.Prompt = priorCtx + "\n\n" + dispatchedPrompt
		} else {
			spec.Prompt = dispatchedPrompt
		}
		spec.Skills = resolvedSkills

		res := r.runLocalAgentCLI(ctx, machine, threadID, turnID, spec)
		if res.Cancelled {
			return
		}
		r.mu.Lock()
		completedTurns := priorCount + 1
		if tdCur := r.managed[k]; tdCur != nil && len(tdCur.Turns) > 0 {
			completedTurns = len(tdCur.Turns)
		}
		if res.ErrMsg == "" && res.SessionID != "" {
			r.setProviderSessionLocked(k, spec.Agent, res.SessionID, completedTurns)
			delete(r.forkNext, k)
		} else if res.ErrMsg != "" && spec.SessionID != "" && (res.SessionID == "" || res.SessionID == spec.SessionID) {
			// Stale/deleted external session (note: agy echoes back the invalid
			// --resume conversation_id in error results): drop so the next retry
			// starts fresh with prior-turn context instead of failing forever.
			delete(r.providerSessions[k], spec.Agent)
			delete(r.forkNext, k)
		} else if res.SessionID != "" && res.SessionID != spec.SessionID {
			r.setProviderSessionLocked(k, spec.Agent, res.SessionID, completedTurns)
			delete(r.forkNext, k)
		}
		r.mu.Unlock()
		durMs := time.Since(start).Milliseconds()
		if res.ErrMsg != "" {
			r.finishTurnError(machine, threadID, turnID, durMs, res.ContextTokens, res.OutputTokens, res.ErrMsg)
			return
		}
		r.finishTurn(machine, threadID, turnID, durMs, res.ContextTokens, res.OutputTokens, res.ExecutedModel)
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

func (r *ThreadRunner) emitStep(machine, threadID, turnID string, step ToolStep) {
	step = normalizeToolStep(step)
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				found := false
				for j := range td.Turns[i].Steps {
					if td.Turns[i].Steps[j].ID == step.ID {
						if len(step.Substeps) == 0 && len(td.Turns[i].Steps[j].Substeps) > 0 {
							step.Substeps = td.Turns[i].Steps[j].Substeps
						}
						td.Turns[i].Steps[j] = step
						found = true
						break
					}
				}
				if !found {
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
		td.StatusLine = step.Label
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	r.mu.Unlock()

	if r.broker != nil {
		stCopy := cloneToolStep(step)
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.delta",
			Machine:  machine,
			ThreadID: threadID,
			TurnID:   turnID,
			Step:     &stCopy,
		})
	}
	if (step.Kind == "bash" || step.Kind == "shell" || step.Kind == "command") &&
		step.Status != "" && step.Status != "running" {
		r.notifyCommandActivity()
	}
}

func (r *ThreadRunner) emitStepDelta(machine, threadID, turnID, stepID, delta string) {
	if delta == "" {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				for j := range td.Turns[i].Steps {
					if td.Turns[i].Steps[j].ID == stepID {
						td.Turns[i].Steps[j].Output = truncateUTF8(td.Turns[i].Steps[j].Output+delta, maxToolOutputLen)
						break
					}
				}
				break
			}
		}
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:      "thread.delta",
			Machine:   machine,
			ThreadID:  threadID,
			TurnID:    turnID,
			StepID:    stepID,
			StepDelta: delta,
		})
	}
}

func (r *ThreadRunner) emitSubstep(machine, threadID, turnID, parentStepID string, substep ToolStep) {
	substep = normalizeToolStep(substep)
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				for j := range td.Turns[i].Steps {
					if td.Turns[i].Steps[j].ID == parentStepID {
						appendSubstepCapped(&td.Turns[i].Steps[j], substep)
						break
					}
				}
				break
			}
		}
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	r.mu.Unlock()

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
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if td, ok := r.managed[k]; ok {
		for i := range td.Turns {
			if td.Turns[i].ID == turnID {
				td.Turns[i].AssistantMD += delta
				if delta != "" {
					blks := td.Turns[i].Blocks
					if n := len(blks); n > 0 && blks[n-1].Kind == "text" {
						blks[n-1].Text += delta
					} else {
						td.Turns[i].Blocks = append(blks, TurnBlock{
							Kind: "text",
							Text: delta,
						})
					}
				}
				break
			}
		}
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.delta",
			Machine:  machine,
			ThreadID: threadID,
			TurnID:   turnID,
			Delta:    delta,
		})
	}
}

func (r *ThreadRunner) finishTurn(machine, threadID, turnID string, durationMs, ctxTokens, outTokens int64, executedModel string) {
	k := threadKey(machine, threadID)
	var nextQueued QueuedMessage
	var hasNextQueued bool
	var title string
	var onDone func(machine, threadID, title string, dur time.Duration)

	r.mu.Lock()
	act, ok := r.active[k]
	if !ok || act == nil || act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	delete(r.active, k)
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, threadID, false)
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
		return
	}
	finishedIdx := -1
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			finishedIdx = i
			td.Turns[i].Streaming = false
			td.Turns[i].DurationMs = durationMs
			td.Turns[i].ContextTokens = ctxTokens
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
	td.ContextTokens = ctxTokens
	td.OutputTokens += outTokens
	td.Status = "idle"
	td.StatusLine = ""
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	title = td.Title
	onDone = r.onTurnDone

	if len(td.Queue) > 0 {
		nextQueued = td.Queue[0]
		hasNextQueued = true
		td.Queue = td.Queue[1:]
	}
	r.markPersistDirtyLocked(machine, threadID)
	compact := buildCompactMutationLocked(td, finishedIdx)
	shouldRefineTitle := r.titleNeedsRefine[k] && !r.titleManual[k] && len(td.Turns) > 0
	refineExpectedTitle := td.Title
	if shouldRefineTitle {
		delete(r.titleNeedsRefine, k)
	}
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
	r.publishThreadPatch(compact)
	r.notifyCommandActivity()
	if shouldRefineTitle {
		go r.maybeRefineThreadTitle(machine, threadID, refineExpectedTitle)
	}
	if onDone != nil {
		onDone(machine, threadID, title, time.Duration(durationMs)*time.Millisecond)
	}

	// Automatically drain the next queued follow-up message!
	if hasNextQueued {
		_, _ = r.SendMessageCompact(context.Background(), machine, threadID, SendMessageRequest{
			Text:        nextQueued.Text,
			Mode:        "send",
			Attachments: nextQueued.Attachments,
		})
	}
}

func (r *ThreadRunner) finishTurnError(machine, threadID, turnID string, durationMs, ctxTokens, outTokens int64, errMsg string) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	act, ok := r.active[k]
	if !ok || act == nil || act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	delete(r.active, k)
	cancelledApprovals := r.cancelThreadToolApprovalsLocked(machine, threadID, false)
	td, ok := r.managed[k]
	if !ok {
		r.mu.Unlock()
		r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
		return
	}
	failedIdx := -1
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			failedIdx = i
			td.Turns[i].Streaming = false
			td.Turns[i].DurationMs = durationMs
			if ctxTokens > 0 {
				td.Turns[i].ContextTokens = ctxTokens
			}
			if outTokens > 0 {
				td.Turns[i].OutputTokens = outTokens
			}
			for j := range td.Turns[i].Steps {
				if td.Turns[i].Steps[j].Status == "running" {
					td.Turns[i].Steps[j].Status = "error"
					if td.Turns[i].Steps[j].Output == "" {
						td.Turns[i].Steps[j].Output = errMsg
					}
				}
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
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	r.markPersistDirtyLocked(machine, threadID)
	compact := buildCompactMutationLocked(td, failedIdx)
	r.mu.Unlock()

	r.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
	r.publishThreadPatch(compact)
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
	if t.Approval != nil {
		ap := *t.Approval
		t.Approval = &ap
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
		q.Attachments = normalizeAttachmentRefs(q.Attachments)
		queue[i] = q
	}
	pending := cloneSlice(td.PendingApprovals)
	if pending == nil {
		pending = []PendingApproval{}
	}
	return normalizeCompactMutation(CompactMutationResponse{
		Summary:          sum,
		Turn:             turnCopy,
		Queue:            queue,
		PendingApprovals: pending,
	})
}

func applyPatchToSummary(sum *ThreadSummary, p *threadPatch) {
	if p == nil {
		return
	}
	if p.Title != nil && *p.Title != "" {
		sum.Title = *p.Title
	}
	if p.Settled != nil {
		sum.Settled = *p.Settled
		if sum.Settled {
			sum.Bucket = BucketSettled
		} else if sum.Status == "working" {
			sum.Bucket = BucketActive
		} else if sum.Status == "needs_you" {
			sum.Bucket = BucketNeedsYou
		} else {
			sum.Bucket = BucketReady
		}
	}
	if p.Pinned != nil {
		sum.Pinned = *p.Pinned
	}
	if p.Agent != nil {
		sum.Agent = *p.Agent
	}
	if p.Model != nil {
		sum.Model = *p.Model
	}
	if p.Effort != nil {
		sum.Effort = *p.Effort
	}
	if p.Worktree != nil {
		sum.Worktree = *p.Worktree
	}
	if p.Branch != nil {
		sum.Branch = *p.Branch
	}
	if p.AccessMode != nil {
		sum.AccessMode = *p.AccessMode
	}
}

func cloneThreadDetail(td *ThreadDetail) ThreadDetail {
	cp := *td
	cp.Turns = make([]Turn, len(td.Turns))
	for i, t := range td.Turns {
		t.Steps = cloneToolSteps(t.Steps)
		t.Blocks = cloneSlice(t.Blocks)
		t.EditedFiles = cloneSlice(t.EditedFiles)
		t.Attachments = normalizeAttachmentRefs(t.Attachments)
		if t.Approval != nil {
			ap := *t.Approval
			t.Approval = &ap
		}
		cp.Turns[i] = t
	}
	cp.Queue = make([]QueuedMessage, len(td.Queue))
	for i, q := range td.Queue {
		q.Attachments = normalizeAttachmentRefs(q.Attachments)
		cp.Queue[i] = q
	}
	cp.PendingApprovals = cloneSlice(td.PendingApprovals)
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

func restingLabel(m Machine) string {
	if m.Resting != nil {
		return string(m.Resting.Tier)
	}
	return string(m.State)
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
