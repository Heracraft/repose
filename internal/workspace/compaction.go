package workspace

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Context compaction, the part every agent shares
// (docs/interfaces/workspace-compaction.md).
//
// An agent's stream reader reports what it sees with these. Each one is safe
// to call twice, takes the turn the reader runs on, and does nothing on a
// turn that is no longer live:
//
//	startCompaction   the agent began. A second call on a running one is a no-op.
//	finishCompaction  it worked. Call it again to add what arrived later (the
//	                  summary, a measured size); it only fills what is empty.
//	failCompaction    it did not work and the context is unchanged. One plain
//	                  sentence for the person.
//	stopCompaction    the person or a crash ended it.
//	dropCompaction    it never counted: the agent gave up at once because there
//	                  was too little to compact. The step disappears.
//	reportContext     measured context size, the model's window, the size the
//	                  agent compacts at by itself. Zero means "not said" and
//	                  changes nothing. The first size after a compaction becomes
//	                  that step's after_tokens, so report one soon after it.
//	                  Forget sizes read before a compaction: the turn's own
//	                  ContextTokens result is written last.
//
// A turn that ends for any reason closes a step still running as stopped, so
// a reader has no clean-up of its own.
//
// Manual compaction: put a nativeCompaction into nativeCompactors from an
// init() (compaction_claude.go, compaction_agents.go). That alone makes can_compact true and routes
// POST .../compact to it. Workspace has already opened the turn and its step,
// and closes both from the compactionOutcome; calling the helpers above from
// inside is allowed and lands on the same step. An agent with no entry
// answers compact_unsupported.

const (
	compactionStepKind   = "compaction"
	compactionStatusLine = "Compacting context"
	compactionTurnNote   = "Context compaction"

	compactionManual = "manual"
	compactionAuto   = "auto"

	maxCompactionSummaryBytes = 64 << 10
	maxCompactionErrorBytes   = 300
)

// compactionResult is what an agent says about a compaction that worked.
type compactionResult struct {
	Summary      string // Markdown, without the agent's notes to itself
	BeforeTokens int64
	AfterTokens  int64 // measured, system prompt and tools included; else 0
	DurationMs   int64 // 0: Workspace's own clock
}

// contextReport is a measurement. Zero fields are unknown.
type contextReport struct {
	Tokens        int64
	Window        int64
	AutoCompactAt int64 // negative: the agent said it does not compact by itself
}

// compactionRun is one manual compaction to carry out on Spec.SessionID.
type compactionRun struct {
	Machine, ThreadID, TurnID string
	Focus                     string     // what the person asked to keep, or ""
	Spec                      cliRunSpec // Prompt is "/compact" plus the focus
}

// compactionOutcome ends a manual compaction. With Err empty and Cancelled
// false it worked.
type compactionOutcome struct {
	Result         compactionResult
	Context        contextReport
	SessionID      string      // the session to go on with; "" keeps Spec.SessionID. Read on success only
	Err            string      // one plain sentence
	Cancelled      bool        // ctx ended it
	Limit          *UsageLimit // Err is the account's usage limit: the queue waits
	NotLoggedIn    bool        // Err is the CLI's own login error
	SessionInvalid bool        // the agent said Spec.SessionID is gone
}

type nativeCompaction func(r *ThreadRunner, ctx context.Context, run compactionRun) compactionOutcome

// nativeCompactors holds each agent's own compaction. Filled by init()
// functions, read-only after that.
var nativeCompactors = map[AgentKind]nativeCompaction{}

// canCompact reports whether a thread of agent on machine has a compaction of
// its own.
func (r *ThreadRunner) canCompact(machine string, agent AgentKind) bool {
	if agent == "" {
		agent = AgentClaude
	}
	return nativeCompactors[agent] != nil && !r.simulateLocal && r.fleet.IsLocal(machine)
}

// takesCompactFocus reports whether the agent's own compaction accepts what
// the person asked to keep. The others drop it, so Workspace neither offers a
// focus nor shows one.
func takesCompactFocus(agent AgentKind) bool {
	return agent == AgentClaude || agent == AgentPi
}

func newCompactionStep(trigger, focus string, now time.Time) ToolStep {
	return ToolStep{
		ID:     "step-compact-" + shortRandHex(5),
		Kind:   compactionStepKind,
		Label:  compactionStatusLine,
		Status: "running",
		Compaction: &Compaction{
			State:     CompactionRunning,
			Trigger:   trigger,
			Focus:     focus,
			StartedAt: now.UTC().Format(time.RFC3339Nano),
		},
	}
}

// lastCompactionStep returns the newest compaction step of a turn, or nil.
func lastCompactionStep(turn *Turn) *ToolStep {
	if turn == nil {
		return nil
	}
	for i := len(turn.Steps) - 1; i >= 0; i-- {
		if turn.Steps[i].Compaction != nil {
			return &turn.Steps[i]
		}
	}
	return nil
}

func runningCompactionStep(turn *Turn) *ToolStep {
	if st := lastCompactionStep(turn); st != nil && st.Compaction.State == CompactionRunning {
		return st
	}
	return nil
}

// endCompactionStep moves a running step to its end state. A step that has
// ended stays as it is. durationMs 0 reads the clock, negative is unknown.
func endCompactionStep(st *ToolStep, state CompactionState, durationMs int64, errText string) bool {
	if st == nil || st.Compaction == nil || st.Compaction.State != CompactionRunning {
		return false
	}
	c := st.Compaction
	if durationMs == 0 {
		if started, err := time.Parse(time.RFC3339Nano, c.StartedAt); err == nil {
			durationMs = time.Since(started).Milliseconds()
		}
	}
	c.State = state
	c.DurationMs = max(durationMs, 0)
	st.DurationMs = c.DurationMs
	switch state {
	case CompactionDone:
		st.Status, st.Label = "ok", "Context compacted"
	case CompactionFailed:
		c.Error = captureToolOutput(strings.TrimSpace(errText), maxCompactionErrorBytes)
		st.Status, st.Label, st.ErrorMsg = "error", "Compaction failed", c.Error
	default:
		st.Status, st.Label = "error", "Compaction stopped"
	}
	return true
}

// withLiveTurn runs fn on a turn that is still streaming, or on an earlier one
// of the same live process: a steer beside a background task moves the run to
// a new turn while the compaction goes on in the old one. When fn changed
// something it publishes the thread's summary and the turn's compaction step.
// The turn itself can hold megabytes of tool output, and a copy of it could
// overtake text that is streaming.
func (r *ThreadRunner) withLiveTurn(machine, threadID, turnID string, fn func(td *ThreadDetail, turn *Turn) bool) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	td := r.managed[k]
	act := r.active[k]
	if td == nil || (act != nil && !act.ownsTurn(turnID)) {
		r.mu.Unlock()
		return
	}
	idx := turnIndexByID(td, turnID)
	earlier := act != nil && act.turnID != turnID // owned, checked above
	if idx < 0 || (!td.Turns[idx].Streaming && !earlier) || !fn(td, &td.Turns[idx]) {
		r.mu.Unlock()
		return
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	r.markPersistDirtyLocked(machine, threadID)
	patch := buildCompactMutationLocked(td, -1)
	var step *ToolStep
	if st := lastCompactionStep(&td.Turns[idx]); st != nil {
		c := cloneToolStep(*st)
		step = &c
	}
	r.mu.Unlock()
	if step != nil && r.broker != nil {
		r.broker.Publish(WorkspaceEvent{Type: "thread.delta", Machine: machine, ThreadID: threadID, TurnID: turnID, Step: step})
	}
	r.publishThreadPatch(patch)
}

// stopOwnedCompactionsLocked closes what still runs on the earlier turns of a
// run that ended, and returns the events that tell the clients.
func stopOwnedCompactionsLocked(td *ThreadDetail, act *activeRun) []WorkspaceEvent {
	var events []WorkspaceEvent
	for i := range td.Turns {
		turn := &td.Turns[i]
		if turn.ID == act.turnID || !act.ownedTurns[turn.ID] {
			continue
		}
		if st := runningCompactionStep(turn); endCompactionStep(st, CompactionStopped, 0, "") {
			step := cloneToolStep(*st)
			events = append(events, WorkspaceEvent{Type: "thread.delta", Machine: td.Machine, ThreadID: td.ID, TurnID: turn.ID, Step: &step})
		}
	}
	return events
}

func (r *ThreadRunner) publishEvents(events []WorkspaceEvent) {
	if r.broker == nil {
		return
	}
	for _, ev := range events {
		r.broker.Publish(ev)
	}
}

func clearCompactionStatusLine(td *ThreadDetail) {
	if td.StatusLine == compactionStatusLine {
		td.StatusLine = "Responding"
	}
}

func (r *ThreadRunner) startCompaction(machine, threadID, turnID, trigger, focus string) {
	r.withLiveTurn(machine, threadID, turnID, func(td *ThreadDetail, turn *Turn) bool {
		if runningCompactionStep(turn) != nil {
			return false
		}
		st := newCompactionStep(trigger, focus, time.Now())
		st.Compaction.BeforeTokens = td.ContextTokens
		turn.Steps = append(turn.Steps, st)
		turn.Blocks = append(turn.Blocks, TurnBlock{Kind: "step", StepID: st.ID})
		td.StatusLine = compactionStatusLine
		return true
	})
}

func (r *ThreadRunner) finishCompaction(machine, threadID, turnID string, res compactionResult) {
	r.withLiveTurn(machine, threadID, turnID, func(td *ThreadDetail, turn *Turn) bool {
		// A turn read again: the lead was owed its reminder then, and the goal's
		// file has it (saveRecap).
		if act := r.active[threadKey(machine, threadID)]; act == nil || act.replay == nil {
			r.recapGoalLocked(machine, threadID)
		}
		return finishCompactionLocked(td, turn, res)
	})
	r.saveRecap(machine, threadID)
}

func finishCompactionLocked(td *ThreadDetail, turn *Turn, res compactionResult) bool {
	st := lastCompactionStep(turn)
	if st == nil {
		return false
	}
	changed := endCompactionStep(st, CompactionDone, res.DurationMs, "")
	if changed {
		clearCompactionStatusLine(td)
		// The size from before no longer describes this thread.
		td.ContextTokens = 0
		turn.ContextTokens = 0
	}
	c := st.Compaction
	if c.State != CompactionDone {
		return changed
	}
	if s := strings.TrimSpace(res.Summary); s != "" && c.Summary == "" {
		c.Summary = captureToolOutput(s, maxCompactionSummaryBytes)
		changed = true
	}
	if res.BeforeTokens > 0 && c.BeforeTokens != res.BeforeTokens {
		c.BeforeTokens = res.BeforeTokens
		changed = true
	}
	if res.AfterTokens > 0 && c.AfterTokens == 0 {
		applyContextLocked(td, turn, contextReport{Tokens: res.AfterTokens})
		changed = true
	}
	return changed
}

func (r *ThreadRunner) failCompaction(machine, threadID, turnID, errText string) {
	r.endCompaction(machine, threadID, turnID, CompactionFailed, errText)
}

func (r *ThreadRunner) stopCompaction(machine, threadID, turnID string) {
	r.endCompaction(machine, threadID, turnID, CompactionStopped, "")
}

func (r *ThreadRunner) endCompaction(machine, threadID, turnID string, state CompactionState, errText string) {
	r.withLiveTurn(machine, threadID, turnID, func(td *ThreadDetail, turn *Turn) bool {
		if !endCompactionStep(runningCompactionStep(turn), state, 0, errText) {
			return false
		}
		clearCompactionStatusLine(td)
		return true
	})
}

func (r *ThreadRunner) dropCompaction(machine, threadID, turnID string) {
	dropped := false
	r.withLiveTurn(machine, threadID, turnID, func(td *ThreadDetail, turn *Turn) bool {
		st := runningCompactionStep(turn)
		if st == nil {
			return false
		}
		id := st.ID
		steps := make([]ToolStep, 0, len(turn.Steps))
		for _, s := range turn.Steps {
			if s.ID != id {
				steps = append(steps, s)
			}
		}
		blocks := make([]TurnBlock, 0, len(turn.Blocks))
		for _, b := range turn.Blocks {
			if b.StepID != id {
				blocks = append(blocks, b)
			}
		}
		turn.Steps, turn.Blocks = steps, blocks
		clearCompactionStatusLine(td)
		dropped = true
		return true
	})
	if !dropped {
		return
	}
	// A client that saw the step only loses it with the whole turn.
	r.mu.Lock()
	td := r.managed[threadKey(machine, threadID)]
	if td == nil {
		r.mu.Unlock()
		return
	}
	patch := buildCompactMutationLocked(td, turnIndexByID(td, turnID))
	r.mu.Unlock()
	r.publishThreadPatch(patch)
}

func (r *ThreadRunner) reportContext(machine, threadID, turnID string, rep contextReport) {
	r.withLiveTurn(machine, threadID, turnID, func(td *ThreadDetail, turn *Turn) bool {
		return applyContextLocked(td, turn, rep)
	})
}

func applyContextLocked(td *ThreadDetail, turn *Turn, rep contextReport) bool {
	changed := false
	if rep.Window > 0 && td.ContextWindow != rep.Window {
		td.ContextWindow = rep.Window
		changed = true
	}
	if at := max(rep.AutoCompactAt, 0); rep.AutoCompactAt != 0 && td.AutoCompactAt != at {
		td.AutoCompactAt = at
		changed = true
	}
	if rep.Tokens <= 0 {
		return changed
	}
	if td.ContextTokens != rep.Tokens || turn.ContextTokens != rep.Tokens {
		td.ContextTokens = rep.Tokens
		turn.ContextTokens = rep.Tokens
		changed = true
	}
	if st := lastCompactionStep(turn); st != nil && st.Compaction.State == CompactionDone && st.Compaction.AfterTokens == 0 {
		st.Compaction.AfterTokens = rep.Tokens
		changed = true
	}
	return changed
}

var (
	errCompactUnsupported = errors.New("you can't compact here: this agent has no compaction of its own")
	errCompactRunning     = errors.New("wait for this turn to end before you compact")
	errCompactBackground  = errors.New("a background task still runs in this thread: stop it, or wait for it to end, before you compact")
	errCompactNothing     = errors.New("you have nothing to compact yet: your next message starts a new session")
)

// compactByPrompt sends the agent "/compact" as a message. It cannot tell a
// refusal from a success, so an agent that reports more gets its own entry.
func compactByPrompt(r *ThreadRunner, ctx context.Context, run compactionRun) compactionOutcome {
	res := r.runLocalAgentCLI(ctx, run.Machine, run.ThreadID, run.TurnID, run.Spec)
	return compactionOutcome{
		Context:        contextReport{Tokens: res.ContextTokens},
		SessionID:      res.SessionID,
		Err:            res.ErrMsg,
		Cancelled:      res.Cancelled,
		SessionInvalid: res.SessionInvalid,
		Limit:          res.Limit,
		NotLoggedIn:    turnLoginErrorCode(run.Spec.Agent, res) != "",
	}
}

// executeCompaction runs one manual compaction from the turn compactThread
// opened to its end, on the thread's own session.
func (r *ThreadRunner) executeCompaction(ctx context.Context, compact nativeCompaction, run compactionRun, runDone, prevDone chan struct{}) {
	machine, threadID, turnID := run.Machine, run.ThreadID, run.TurnID
	k := threadKey(machine, threadID)
	defer func() {
		close(runDone)
		r.mu.Lock()
		if r.cancelling[k] == runDone {
			delete(r.cancelling, k)
		}
		r.mu.Unlock()
	}()
	start := time.Now()
	r.starting.Add(1)
	sent := sync.OnceFunc(func() { r.starting.Add(-1) })
	defer sent()
	if !waitTurnTeardown(ctx, prevDone) {
		return
	}

	r.mu.Lock()
	act, td := r.active[k], r.managed[k]
	if ctx.Err() != nil || td == nil || act == nil || act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	epoch := r.sessionEpochs[k]
	agent := run.Spec.Agent
	// The stopped turn waited for above may have moved the session on.
	ps := r.providerSessions[k][agent]
	run.Spec.SessionID = ps.SessionID
	run.Spec.ForkSession = r.forkNext[k]
	worktree, ordinal := td.Worktree, len(td.Turns)-1
	r.mu.Unlock()

	if r.checkpoints != nil {
		r.captureTurnCheckpoint(machine, threadID, worktree, ordinal, "", true, 0)
	}
	r.attachRelay(ctx, machine, threadID, &run.Spec)
	r.triggerRelaySync()
	run.Spec.run = &turnRun{runner: r, start: turnStart{
		Machine: machine, Thread: threadID, Turn: turnID, At: start, Agent: agent, Compact: true, Focus: run.Focus,
		WorkDir: run.Spec.WorkDir, HomeDir: run.Spec.HomeDir, Model: run.Spec.Model, Effort: run.Spec.Effort, Access: run.Spec.AccessMode,
		SessionID: run.Spec.SessionID, Fork: run.Spec.ForkSession,
	}, onSent: sent}

	r.settleCompaction(run, compact(r, ctx, run), epoch)
}

// settleCompaction ends the turn of a manual compaction from its outcome. The
// daemon that began it can be another one (held_resume.go).
func (r *ThreadRunner) settleCompaction(run compactionRun, out compactionOutcome, epoch uint64) {
	machine, threadID, turnID := run.Machine, run.ThreadID, run.TurnID
	k := threadKey(machine, threadID)
	agent := run.Spec.Agent
	defer func() {
		r.saveRecap(machine, threadID)
		run.Spec.run.ended()
	}()

	r.mu.Lock()
	act, td := r.active[k], r.managed[k]
	if td == nil || r.deleted[k] || turnIndexByID(td, turnID) < 0 || r.sessionEpochs[k] != epoch {
		// The thread was reset or rewound: there is nothing left to report on.
		r.mu.Unlock()
		return
	}
	ps := r.providerSessions[k][agent]
	worktree := td.Worktree
	worked := out.Err == "" && !out.Cancelled
	if act == nil || act.turnID != turnID {
		// Stopped, and cancelTurn closed the turn. When the agent finished in
		// the same moment the context did change, so the step says so.
		if !worked {
			r.mu.Unlock()
			return
		}
		idx := turnIndexByID(td, turnID)
		if st := lastCompactionStep(&td.Turns[idx]); st != nil {
			st.Compaction.State = CompactionRunning
		}
		finishCompactionLocked(td, &td.Turns[idx], out.Result)
		r.recapGoalLocked(machine, threadID)
		applyContextLocked(td, &td.Turns[idx], out.Context)
		r.markPersistDirtyLocked(machine, threadID)
		patch := buildCompactMutationLocked(td, idx)
		r.mu.Unlock()
		r.publishThreadPatch(patch)
		return
	}
	if worked {
		// TurnCount stays: shell commands and interrupted edits since the last
		// real turn are still news to the agent.
		if sid := out.SessionID; isSafeSessionID(sid) && sid != ps.SessionID {
			ps.SessionID = sid
			r.providerSessions[k][agent] = ps
			delete(r.forkNext, k)
		}
	} else if out.SessionInvalid {
		delete(r.providerSessions[k], agent)
		delete(r.forkNext, k)
	}
	if out.Limit != nil && out.Err != "" {
		r.mu.Unlock()
		r.holdThread(machine, threadID, turnID, run.Spec.Model, out.Limit)
		r.mu.Lock()
		if act, td = r.active[k], r.managed[k]; act == nil || td == nil || act.turnID != turnID {
			r.mu.Unlock() // stopped in between, and cancelTurn closed the turn
			return
		}
	}
	if worked {
		delete(r.holdTries, k)
	}
	idx := turnIndexByID(td, turnID)
	closeCompactionTurnLocked(td, &td.Turns[idx], out, time.Since(run.Spec.run.start.At).Milliseconds())
	if out.Err == "" && !out.Cancelled {
		r.recapGoalLocked(machine, threadID)
	}
	prevTop := r.activeTops[k]
	delete(r.active, k)
	delete(r.activeTops, k)
	patch := buildCompactMutationLocked(td, idx)
	// The context is whole after a failure, so the queue goes on. On a usage
	// limit every queued message would fail the same way.
	var next *promotedTurn
	if out.Limit == nil {
		next = r.promoteQueuedLocked(k, td, prevTop)
	}
	gen := r.threadGen[k]
	r.markPersistDirtyLocked(machine, threadID)
	r.mu.Unlock()

	r.publishThreadPatch(patch)
	if next != nil && act.io.held() {
		r.writeStarting(machine, threadID, next.turnID, next.msg.Text, next.msg.Mentions)
	}
	r.saveBeforeTelling(act, machine, threadID)
	r.triggerRelaySync()
	if out.NotLoggedIn || worked {
		r.noteAgentTurnLogin(agent, out.NotLoggedIn)
	}
	if worked {
		r.liftHolds(machine, agent, &run.Spec.Model, run.Spec.run.start.At)
	}
	if next == nil {
		if out.Limit != nil && out.Err != "" {
			r.publishUsage(machine)
			if patch.Summary.Hold != nil {
				r.notifyLimited(machine, *patch.Summary.Hold)
			}
		} else if !worked {
			r.notifyTurnFailed(machine, threadID)
		}
		r.spawnTurnCheckpoint(machine, threadID, worktree, idx+1, turnID)
		return
	}
	r.captureTurnCheckpoint(machine, threadID, worktree, idx+1, turnID, false, gen)
	r.runPromotedTurn(machine, threadID, next)
}

// closeCompactionTurnLocked ends the turn of a manual compaction. The step
// says how it went; the turn carries no text of its own.
func closeCompactionTurnLocked(td *ThreadDetail, turn *Turn, out compactionOutcome, durationMs int64) {
	switch {
	case out.Cancelled:
		endCompactionStep(runningCompactionStep(turn), CompactionStopped, durationMs, "")
	case out.Err != "":
		endCompactionStep(runningCompactionStep(turn), CompactionFailed, durationMs, out.Err)
	default:
		finishCompactionLocked(td, turn, out.Result)
	}
	applyContextLocked(td, turn, out.Context)
	if out.NotLoggedIn {
		turn.ErrorCode = turnErrorCodeNotLoggedIn
	}
	if out.Limit != nil && out.Err != "" {
		turn.ErrorCode = turnErrorCodeUsageLimit
	}
	turn.Streaming = false
	turn.DurationMs = durationMs
	td.Status = "idle"
	td.StatusLine = ""
	if st := lastCompactionStep(turn); st != nil && st.Compaction.State != CompactionDone {
		// The person did not end it, cancelTurn would have. Idle reads as
		// completed.
		td.Status = "error"
		td.StatusLine = truncateUTF8(firstNonEmpty(st.Compaction.Error, st.Label), 120)
	}
	td.WaitingBackground = false
	td.Bucket = BucketReady
	if td.Settled {
		td.Bucket = BucketSettled
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
}

// compactCommandFocus reads "/compact [focus]".
func compactCommandFocus(prompt string) (focus string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(prompt), "/compact")
	if !found || (rest != "" && !unicode.IsSpace(rune(rest[0]))) {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// compactionStepSays reports whether a turn's error is the one its compaction
// step already shows.
func compactionStepSays(td *ThreadDetail, turn *Turn, errMsg string) bool {
	st := lastCompactionStep(turn)
	if st == nil || st.Compaction.State != CompactionFailed {
		return false
	}
	agent := turn.Agent
	if agent == "" {
		agent = threadAgent(td)
	}
	plain := compactionErrorText(agent, errMsg)
	if agent == AgentClaude {
		plain = claudeCompactionError(errMsg)
	}
	shown := st.Compaction.Error
	return shown == truncateUTF8(errMsg, maxCompactionErrorBytes) || shown == truncateUTF8(plain, maxCompactionErrorBytes)
}

// isManualCompactionTurn reports whether t is a turn that only compacts.
func isManualCompactionTurn(t Turn) bool {
	return t.SystemNote == compactionTurnNote
}

func turnIndexByID(td *ThreadDetail, turnID string) int {
	for i := len(td.Turns) - 1; i >= 0; i-- {
		if td.Turns[i].ID == turnID {
			return i
		}
	}
	return -1
}

// ResumeQueuesAfterRestart goes on with the messages queued behind a manual
// compaction that ended with the daemon. Its step says stopped, the context is
// whole, and nothing else would start them. Call it once the server runs.
func (r *ThreadRunner) ResumeQueuesAfterRestart(ctx context.Context) {
	r.mu.Lock()
	ids := r.compactingAtExit
	r.compactingAtExit = nil
	r.mu.Unlock()
	machine := r.fleet.LocalSlug()
	for _, id := range ids {
		td, err := r.ensureManagedThread(ctx, machine, id)
		if err != nil {
			continue
		}
		k := threadKey(machine, id)
		top := r.threadWorktreeTop(ctx, machine, td)
		r.mu.Lock()
		var next *promotedTurn
		if n := len(td.Turns); r.active[k] == nil && n > 0 && isManualCompactionTurn(td.Turns[n-1]) {
			next = r.promoteQueuedLocked(k, td, top)
			r.markPersistDirtyLocked(machine, id)
		}
		r.mu.Unlock()
		if next != nil {
			r.runPromotedTurn(machine, id, next)
		}
	}
}
