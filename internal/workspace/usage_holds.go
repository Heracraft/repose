package workspace

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
)

// A thread a usage limit stopped waits here, and goes on by itself when the
// limit lifts (docs/interfaces/workspace-usage-limits.md). The hold is on the
// thread's summary, so the index holds everything a restarted daemon needs.

const (
	// holdGrace is how long after the reset a thread goes on. The agent's clock
	// and this machine's differ by a few seconds.
	holdGrace = 45 * time.Second
	// holdStagger keeps threads of one account apart. The first one finds out
	// whether the limit lifted, before the others start.
	holdStagger = 20 * time.Second
	// holdHorizon is the longest wait a thread goes on from without being asked.
	// Past it the work can be out of date, so the person says so.
	holdHorizon = 12 * time.Hour
	// maxHoldTries is how often in a row a thread goes on by itself. A turn that
	// ends well, or a message from the person, starts the count again. Without
	// it one bad run could spend a week's limit while nobody looks.
	maxHoldTries = 4
	holdTick     = 5 * time.Second
	// limitTellAgain is how long one notification covers an account's limit.
	limitTellAgain = time.Hour
)

// holdRetryWait is the wait before each next try when the agent named a reset
// that had passed, and refused all the same.
var holdRetryWait = [...]time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour}

var (
	errNotHeld  = errors.New("no usage limit holds this thread")
	errHoldGone = errors.New("this thread already went on")
	errNoReset  = errors.New("the agent did not say when this limit lifts")
)

// UsageHold is a thread that waits at a usage limit. A hold is replaced and
// never changed in place: its pointer says whether it is still the same one.
type UsageHold struct {
	UsageLimit
	Since string `json:"since"`
	// ContinuesAt is when the daemon continues the thread. Empty means that it
	// waits for the person.
	ContinuesAt string `json:"continues_at,omitempty"`
	// Lifted is set when the limit went before its time: a turn on the same
	// account worked, or the person logged in again.
	Lifted bool `json:"lifted,omitempty"`
	// Asked says that the person chose the wait. The rule on how late a thread
	// goes on by itself, and the machine's wait_at_limit, do not end it.
	Asked bool `json:"asked,omitempty"`
	// Tries counts how often in a row the thread went on by itself.
	Tries int `json:"tries,omitempty"`
	// OnModel is the thread's model when the limit stopped it.
	OnModel string `json:"on_model,omitempty"`
}

func parseRFC3339(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func wallRFC3339(t time.Time) string { return t.UTC().Round(0).Format(time.RFC3339) }

// holdSinceFormat keeps the parts of a second, all of them: whether a limit came
// before or after something else is the question asked of it, and it sorts.
const holdSinceFormat = "2006-01-02T15:04:05.000000Z07:00"

// limitAccount names the account a limit belongs to. opencode and pi hold one
// per provider, and the provider is the first part of their model names.
// agy's one login holds a limit per model family, so each family counts as an
// account of its own.
func limitAccount(agent AgentKind, model string) string {
	if agent == AgentAgy {
		return string(agent) + "/" + agyFamily(model)
	}
	if agent == AgentOpenCode || agent == AgentPi {
		provider, _, _ := strings.Cut(model, "/")
		return string(agent) + "/" + provider
	}
	return string(agent)
}

// stops reports whether the hold's limit also refuses this agent and model.
func (h *UsageHold) stops(agent AgentKind, model string) bool {
	return h != nil && !h.Lifted && h.covers(agent, model)
}

// covers is stops for a hold whose limit can have lifted.
func (h *UsageHold) covers(agent AgentKind, model string) bool {
	if h.Agent != agent {
		return false
	}
	if h.Window == "model" {
		if h.Model != "" && strings.Contains(strings.ToLower(model), strings.ToLower(h.Model)) {
			return true
		}
		return h.OnModel == model
	}
	return limitAccount(agent, h.OnModel) == limitAccount(agent, model)
}

// holdWaits reports whether the thread waits to go on by itself.
func holdWaits(sum *ThreadSummary) bool {
	return !sum.Settled && sum.Hold != nil && sum.Hold.ContinuesAt != "" &&
		sum.Hold.covers(threadSummaryAgent(sum), sum.Model)
}

func threadSummaryAgent(sum *ThreadSummary) AgentKind {
	if sum.Agent == "" {
		return AgentClaude
	}
	return sum.Agent
}

// newHold decides whether the thread goes on by itself, and when.
func newHold(limit UsageLimit, model string, tries int, auto bool, now time.Time) *UsageHold {
	h := &UsageHold{UsageLimit: limit, Since: now.UTC().Format(holdSinceFormat), OnModel: model, Tries: tries}
	reset := parseRFC3339(limit.ResetsAt)
	if !auto || reset.IsZero() || tries >= maxHoldTries || reset.Sub(now) > holdHorizon {
		return h
	}
	at := reset.Add(holdGrace)
	if !reset.After(now) {
		at = now.Add(holdRetryWait[min(tries, len(holdRetryWait)-1)])
	}
	h.ContinuesAt = wallRFC3339(at)
	return h
}

// holdThread keeps a thread a limit stopped, and puts the other threads that
// wait on the same account behind the newest word on when it lifts.
func (r *ThreadRunner) holdThread(machine, threadID, turnID, model string, limit *UsageLimit) {
	k := threadKey(machine, threadID)
	now := time.Now()
	auto := r.waitAtLimit == nil || !r.waitAtLimit(machine)
	r.mu.Lock()
	td, act := r.managed[k], r.active[k]
	if td == nil || act == nil || act.turnID != turnID {
		r.mu.Unlock()
		return
	}
	tries := r.holdTries[k]
	for i := range td.Turns {
		if td.Turns[i].ID == turnID {
			td.Turns[i].Limit = limit
		}
	}
	hold := newHold(*limit, model, tries, auto, now)
	td.Hold = hold
	r.mu.Unlock()

	if !parseRFC3339(limit.ResetsAt).After(now) {
		return
	}
	r.eachHeld(machine, func(sum *ThreadSummary) *UsageHold {
		h := sum.Hold
		reset := parseRFC3339(limit.ResetsAt)
		if sum.ID == threadID || !hold.stops(h.Agent, h.OnModel) || (!h.Lifted && !reset.After(parseRFC3339(h.ResetsAt))) {
			return nil
		}
		next := newHold(*limit, h.OnModel, h.Tries, h.ContinuesAt != "", now)
		if h.Asked && h.ContinuesAt != "" {
			next.ContinuesAt = wallRFC3339(reset.Add(holdGrace))
		}
		next.Since, next.Asked = h.Since, h.Asked
		return next
	})
}

// eachHeld runs change on every held thread of the machine, loaded or not, and
// keeps the hold it returns. nil leaves the thread as it is.
func (r *ThreadRunner) eachHeld(machine string, change func(*ThreadSummary) *UsageHold) {
	r.mu.Lock()
	var ids []string
	for k, sum := range r.persistedIndex {
		if sum.Hold != nil && sum.Machine == machine && r.managed[k] == nil && !r.deleted[k] && change(&sum) != nil {
			ids = append(ids, sum.ID)
		}
	}
	r.mu.Unlock()
	for _, id := range ids {
		_, _ = r.ensureManagedThread(context.Background(), machine, id)
	}

	r.mu.Lock()
	var changed []ThreadSummary
	for k, td := range r.managed {
		if td.Hold == nil || td.Machine != machine || r.deleted[k] || r.active[k] != nil {
			continue
		}
		if next := change(&td.ThreadSummary); next != nil {
			td.Hold = next
			r.markPersistDirtyLocked(machine, td.ID)
			changed = append(changed, td.ThreadSummary)
		}
	}
	r.mu.Unlock()
	for _, sum := range changed {
		r.publishSummary(sum)
	}
	if len(changed) > 0 {
		r.publishUsage(machine)
	}
}

// heldLocked returns the held threads of the machine, loaded or not.
func (r *ThreadRunner) heldLocked(machine string) []ThreadSummary {
	var out []ThreadSummary
	for k, sum := range r.persistedIndex {
		if r.managed[k] == nil && sum.Hold != nil && sum.Machine == machine && !r.deleted[k] {
			out = append(out, sum)
		}
	}
	for k, td := range r.managed {
		if td.Hold != nil && td.Machine == machine && !r.deleted[k] && r.active[k] == nil {
			out = append(out, td.ThreadSummary)
		}
	}
	return out
}

// accountLimitedLocked reports whether a limit refuses the model right now, as
// far as the held threads know.
func (r *ThreadRunner) accountLimitedLocked(machine string, agent AgentKind, model string) bool {
	now := time.Now()
	return slices.ContainsFunc(r.heldLocked(machine), func(sum ThreadSummary) bool {
		reset := parseRFC3339(sum.Hold.ResetsAt)
		return sum.Hold.stops(agent, model) && reset.After(now)
	})
}

func (r *ThreadRunner) publishSummary(sum ThreadSummary) {
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{Type: "thread.updated", Machine: sum.Machine, ThreadID: sum.ID, Payload: sum})
	}
	if sum.GoalLead != "" {
		r.syncGoalRuntimeAfterThreadEvent(sum.Machine, sum.GoalLead)
	}
}

// liftHolds frees the threads an account's limit held, because the account
// works again. A nil model means the whole agent, after a login. A turn that
// was already running when the limit came proves nothing, so started counts.
func (r *ThreadRunner) liftHolds(machine string, agent AgentKind, model *string, started time.Time) {
	now := time.Now()
	r.eachHeld(machine, func(sum *ThreadSummary) *UsageHold {
		h := sum.Hold
		if h.Lifted || h.Agent != agent || !parseRFC3339(h.Since).Before(started) {
			return nil
		}
		if model != nil && !h.stops(agent, *model) {
			return nil
		}
		next := *h
		next.Lifted = true
		if next.ContinuesAt != "" {
			next.ContinuesAt = wallRFC3339(now)
		}
		return &next
	})
}

// setHoldWaitsLocked turns the wait of one held thread on or off.
func (r *ThreadRunner) setHoldWaitsLocked(td *ThreadDetail, on bool) error {
	if td.Hold == nil {
		return errNotHeld
	}
	next := *td.Hold
	next.ContinuesAt, next.Asked = "", false
	if on {
		reset := parseRFC3339(next.ResetsAt)
		if reset.IsZero() {
			return errNoReset
		}
		at := reset.Add(holdGrace)
		if now := time.Now(); at.Before(now) {
			at = now
		}
		next.ContinuesAt = wallRFC3339(at)
		next.Tries, next.Asked = 0, true
		delete(r.holdTries, threadKey(td.Machine, td.ID))
	}
	td.Hold = &next
	return nil
}

// ---------- going on ----------

// watchHolds continues each thread when its time comes. It compares wall
// clocks: a machine that slept through the time goes on when it wakes.
func (r *ThreadRunner) watchHolds(ctx context.Context) {
	tick := time.NewTicker(holdTick)
	defer tick.Stop()
	for {
		r.settleGoalHolds(ctx, r.fleet.LocalSlug())
		r.continueDueHolds(ctx, time.Now())
		r.watchGoalStalls(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (r *ThreadRunner) continueDueHolds(ctx context.Context, now time.Time) {
	machine := r.fleet.LocalSlug()
	now = now.Round(0)
	// Whether a thread at a goal's gate goes on depends on its queue, so a due
	// one that nobody loaded is loaded first.
	r.mu.Lock()
	var gated []string
	for _, sum := range r.heldLocked(machine) {
		if holdWaits(&sum) && r.managed[threadKey(machine, sum.ID)] == nil && r.goalGateLocked(&sum) != "" &&
			!parseRFC3339(sum.Hold.ContinuesAt).After(now) {
			gated = append(gated, sum.ID)
		}
	}
	r.mu.Unlock()
	for _, id := range gated {
		_, _ = r.ensureManagedThread(ctx, machine, id)
	}
	r.mu.Lock()
	var due []ThreadSummary
	var next time.Time
	if r.closed {
		r.mu.Unlock()
		return
	}
	for _, sum := range r.heldLocked(machine) {
		if !holdWaits(&sum) {
			continue
		}
		// A thread whose goal is paused, or keeps the person's part of the
		// limit, stays due and goes on when that gate opens. What the person
		// typed while it waited always runs, so that takes it through.
		if r.goalGateLocked(&sum) != "" {
			td := r.managed[threadKey(machine, sum.ID)]
			if td == nil || td.Hold == nil {
				continue
			}
			if typed, _ := typedWhileHeld(td); len(typed) == 0 {
				continue
			}
		}
		at := parseRFC3339(sum.Hold.ContinuesAt)
		if !at.After(now) {
			due = append(due, sum)
		} else if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	sort.Slice(due, func(a, b int) bool {
		if due[a].Hold.Since != due[b].Hold.Since {
			return due[a].Hold.Since < due[b].Hold.Since
		}
		return due[a].ID < due[b].ID
	})
	var start []ThreadSummary
	for _, sum := range due {
		account := limitAccount(sum.Hold.Agent, sum.Hold.OnModel)
		if last, ok := r.holdStarted[account]; ok && now.Sub(last) < holdStagger && !now.Before(last) {
			if at := now.Add(holdStagger); next.IsZero() || at.Before(next) {
				next = at.Truncate(time.Minute).Add(time.Minute) // steady, so the timer is not set again each tick
			}
			continue
		}
		r.holdStarted[account] = now
		start = append(start, sum)
	}
	r.mu.Unlock()
	for _, sum := range start {
		_, err := r.continueHeld(ctx, sum.Machine, sum.ID, sum.Hold, sum.Hold.Tries+1)
		if err != nil && !errors.Is(err, errHoldGone) && !errors.Is(err, errRewindInProgress) {
			r.stopWaiting(sum)
		}
	}
	if len(start) > 0 {
		r.publishUsage(machine)
	}
	r.wakeHolds(ctx, next)
}

// stopWaiting leaves a thread that could not start to the person. Left due, it
// would take the account's turn every time and keep the others from theirs.
func (r *ThreadRunner) stopWaiting(sum ThreadSummary) {
	k := threadKey(sum.Machine, sum.ID)
	next := *sum.Hold
	next.ContinuesAt = ""
	r.mu.Lock()
	if r.closed || r.deleted[k] {
		r.mu.Unlock()
		return
	}
	if td := r.managed[k]; td != nil {
		if td.Hold == nil || td.Hold.Since != next.Since {
			r.mu.Unlock()
			return
		}
		td.Hold = &next
		sum = td.ThreadSummary
	} else {
		sum.Hold = &next
		r.persistedIndex[k] = sum
	}
	r.markPersistDirtyLocked(sum.Machine, sum.ID)
	r.markIndexDirtyLocked()
	r.mu.Unlock()
	r.publishSummary(sum)
	r.publishUsage(sum.Machine)
}

// endUnaskedWaits is the machine's wait_at_limit coming on.
func (r *ThreadRunner) endUnaskedWaits(machine string) {
	r.eachHeld(machine, func(sum *ThreadSummary) *UsageHold {
		if sum.Hold.ContinuesAt == "" || sum.Hold.Asked {
			return nil
		}
		next := *sum.Hold
		next.ContinuesAt = ""
		return &next
	})
}

const (
	// continueTurnNote marks a turn that asks for the rest of the limited one.
	// Its prompt is what the person wrote meanwhile, or empty: the words that
	// ask for the rest are ours, and go to the agent alone.
	continueTurnNote   = "Continued after a usage limit"
	continuePrompt     = "Continue where you left off. A usage limit stopped you before you finished."
	continueTyped      = "I wrote this while you were stopped, and it comes first:"
	continueHandedOver = "Take over this work. The agent before you stopped at its usage limit before it finished. Its changes are in the working tree: read them, then finish what I last asked for."
)

// turnDidWork reports whether the agent got anywhere before the limit.
func turnDidWork(t *Turn) bool {
	if len(t.EditedFiles) > 0 {
		return true
	}
	for i := range t.Steps {
		if t.Steps[i].Kind != "think" && t.Steps[i].Compaction == nil && !strings.HasPrefix(t.Steps[i].ID, "step-wake-") {
			return true
		}
	}
	text := "\n" + t.AssistantMD
	if i := strings.LastIndex(text, "\nError:"); i >= 0 {
		text = text[:i]
	}
	return strings.TrimSpace(text) != ""
}

// limitedTurn is the turn the limit stopped: the last one that is not a shell
// command the person ran while the thread waited.
func limitedTurn(td *ThreadDetail) int {
	for i := len(td.Turns) - 1; i >= 0; i-- {
		if td.Turns[i].Limit != nil {
			return i
		}
		if strings.TrimSpace(td.Turns[i].SystemNote) != "Shell command" {
			break
		}
	}
	return -1
}

// ContinueThread goes on now with a thread a usage limit stopped, on the
// agent the request names or the thread's own.
func (r *ThreadRunner) ContinueThread(ctx context.Context, machine, id string, req ContinueThreadRequest) (ThreadDetail, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, err
	}
	r.mu.Lock()
	hold := td.Hold
	held := hold != nil && limitedTurn(td) >= 0 && r.active[threadKey(machine, id)] == nil
	r.mu.Unlock()
	if !held {
		return ThreadDetail{}, errNotHeld
	}
	if req != (ContinueThreadRequest{}) {
		if _, err := r.UpdateThread(ctx, machine, id, UpdateThreadRequest{Agent: req.Agent, Model: req.Model, Effort: req.Effort}); err != nil {
			return ThreadDetail{}, err
		}
	}
	defer r.publishUsage(machine)
	return r.continueHeld(ctx, machine, id, hold, 0)
}

// continueHeld starts the thread again where the limit stopped it. A turn that
// had done nothing runs again in its place. One that had done work keeps it,
// and a new turn asks for the rest.
func (r *ThreadRunner) continueHeld(ctx context.Context, machine, id string, hold *UsageHold, tries int) (ThreadDetail, error) {
	td, err := r.ensureManagedThread(ctx, machine, id)
	if err != nil {
		return ThreadDetail{}, err
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	idx := limitedTurn(td)
	if idx < 0 || hold == nil {
		r.mu.Unlock()
		return ThreadDetail{}, errNotHeld
	}
	// By itself it goes on only while nothing about the wait changed. A person
	// can have picked another agent on the way here.
	if cur := td.Hold; r.active[k] != nil || cur == nil || cur.Since != hold.Since || (tries > 0 && *cur != *hold) {
		r.mu.Unlock()
		return ThreadDetail{}, errHoldGone
	}
	hold = td.Hold
	r.holdTries[k] = tries
	turn := cloneTurn(td.Turns[idx])
	typed, taken := typedWhileHeld(td)
	last := idx == len(td.Turns)-1
	sameAgent := threadAgent(td) == hold.Agent
	if !sameAgent && isManualCompactionTurn(turn) {
		// The other agent has its own context, and nothing of it to compact.
		td.Hold = nil
		td.Status, td.StatusLine = "idle", ""
		next := r.promoteQueuedLocked(k, td, "")
		r.markPersistDirtyLocked(machine, id)
		detail := cloneThreadDetail(td)
		r.mu.Unlock()
		r.publishThread(detail)
		if next != nil {
			r.runPromotedTurn(machine, id, next)
		}
		return detail, nil
	}
	r.mu.Unlock()

	again := turn.SystemNote == continueTurnNote // it asked for the rest, and got nowhere
	if last && (!turnDidWork(&turn) || isManualCompactionTurn(turn)) {
		req := RerunTurnRequest{Text: turn.Prompt, Attachments: turn.Attachments, hold: hold}
		if len(typed) > 0 && turn.PeerOrigin == nil && !isManualCompactionTurn(turn) {
			req.Text = strings.TrimSpace(turn.Prompt + "\n\n" + strings.Join(typed, "\n\n"))
			req.Attachments, req.taken = append(req.Attachments, taken.attachments...), taken.ids
			req.Mentions, req.effort = taken.mentions, taken.effort
		}
		detail, err := r.RerunTurn(ctx, machine, id, idx, req)
		if err != nil {
			return ThreadDetail{}, err
		}
		return *detail, nil
	}
	req := SendMessageRequest{Mode: "send", note: continueTurnNote, hold: hold}
	if !turnDidWork(&turn) && !again {
		req.Text, req.Attachments, req.PeerOrigin = turn.Prompt, turn.Attachments, turn.PeerOrigin
	}
	if len(typed) > 0 && req.PeerOrigin == nil {
		req.Text = strings.TrimSpace(req.Text + "\n\n" + strings.Join(typed, "\n\n"))
		req.Attachments, req.taken = append(req.Attachments, taken.attachments...), taken.ids
		req.Mentions, req.Effort = taken.mentions, taken.effort
	}
	return r.SendMessage(ctx, machine, id, req)
}

// continueModelPrompt is what the agent reads for a turn with
// continueTurnNote. before is the turn the limit stopped.
func continueModelPrompt(agent AgentKind, typed string, before *Turn) string {
	if before == nil || !turnDidWork(before) {
		if typed != "" {
			return typed
		}
		return continuePrompt
	}
	ask := continuePrompt
	if before.Agent != "" && before.Agent != agent {
		ask = continueHandedOver
	}
	if typed == "" {
		return ask
	}
	return ask + " " + continueTyped + "\n\n" + typed
}

type takenMessages struct {
	ids         []string
	attachments []AttachmentRef
	mentions    []string
	effort      EffortLevel // the newest one picked
}

// typedWhileHeld returns what the person wrote since the limit stopped the
// thread. It can change the plan, so the agent reads it before it goes on and
// not after. Messages queued before the limit are follow-ups, and stay.
func typedWhileHeld(td *ThreadDetail) (texts []string, taken takenMessages) {
	since := parseRFC3339(td.Hold.Since).Truncate(time.Second) // as created_at counts
	for _, q := range td.Queue {
		if q.PeerOrigin != nil || parseRFC3339(q.CreatedAt).Before(since) || slashCommandRe.MatchString(q.Text) ||
			len(taken.attachments)+len(q.Attachments) > maxAttachmentsPerMessage {
			continue
		}
		if q.Text != "" {
			texts = append(texts, q.Text)
		}
		taken.ids = append(taken.ids, q.ID)
		taken.attachments = append(taken.attachments, q.Attachments...)
		taken.mentions = append(taken.mentions, q.Mentions...)
		if q.Effort != "" {
			taken.effort = q.Effort
		}
	}
	if len(texts) == 0 { // attachments alone stay a message of their own
		return nil, takenMessages{}
	}
	return texts, taken
}

func dropQueued(queue []QueuedMessage, ids []string) []QueuedMessage {
	if len(ids) == 0 {
		return queue
	}
	return slices.DeleteFunc(slices.Clone(queue), func(q QueuedMessage) bool { return slices.Contains(ids, q.ID) })
}

// scheduledRunWaits reports whether the schedule's last run is still stopped at
// a limit. One more thread for every time the schedule comes round would meet
// the same limit, or do the same work twice. A limit with no end in sight lets
// one run a day through, so the schedule finds out when the account works.
func (r *ThreadRunner) scheduledRunWaits(machine string, trig TriggerDef) bool {
	if trig.LastRun == nil || trig.LastRun.ThreadID == "" {
		return false
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.heldLocked(machine), func(sum ThreadSummary) bool {
		if sum.ID != trig.LastRun.ThreadID || sum.Settled {
			return false
		}
		if holdWaits(&sum) || sum.Hold.Lifted {
			return !sum.Hold.Lifted || sum.Hold.ContinuesAt != ""
		}
		// 23 hours, so that a daily run is not a few seconds early for its own.
		return parseRFC3339(sum.Hold.ResetsAt).After(now) || now.Sub(parseRFC3339(sum.Hold.Since)) < 23*time.Hour
	})
}

// notifyLimited tells the person once for each time an account runs out,
// however many threads it stops.
func (r *ThreadRunner) notifyLimited(machine string, hold UsageHold) {
	account := limitAccount(hold.Agent, hold.OnModel) + " " + hold.Window
	r.mu.Lock()
	fn := r.onTurnLimited
	told, seen := r.limitTold[account]
	again := seen && time.Since(told) < limitTellAgain
	if !again {
		r.limitTold[account] = time.Now()
	}
	r.mu.Unlock()
	if fn != nil && !again {
		fn(machine, hold)
	}
}

// limitName is the limit as a person says it.
func limitName(l UsageLimit) string {
	label := string(l.Agent)
	if l.Agent == AgentClaude {
		label = "Claude" // the plan is Claude's, not only Claude Code's
	}
	for _, sp := range canonicalAgentSpecs {
		if sp.kind == l.Agent && l.Agent != AgentClaude {
			label = sp.label
		}
	}
	switch l.Window {
	case "five_hour":
		return label + "'s 5-hour limit"
	case "weekly":
		return label + "'s weekly limit"
	case "model":
		if l.Model != "" {
			return label + "'s " + l.Model + " limit"
		}
		return label + "'s limit for this model"
	case "credits":
		return "the end of " + label + "'s credits"
	}
	return label + "'s usage limit"
}

// holdRelayText is what an agent that waits for this thread reads.
func holdRelayText(h *UsageHold) string {
	text := "stopped at " + limitName(h.UsageLimit) + " before it finished."
	switch {
	case h.ContinuesAt != "":
		return text + " It goes on by itself at " + h.ContinuesAt + ". Messages you send it wait until then."
	case h.ResetsAt != "":
		return text + " The limit lifts at " + h.ResetsAt + ", and it waits for a person to continue it."
	}
	return text + " It waits for a person to continue it."
}
