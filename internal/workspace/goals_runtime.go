package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heracraft/repose/internal/guestd/relay"
)

// Authoritative daemon goal lease runtime, wave barriers, live policy envelope,
// blackboard-hydrated conductor rotation, and daemon-verified checks (DECISIONS I-2768).

type GoalPhase string

const (
	GoalPhaseRunning        GoalPhase = "running"
	GoalPhaseWaitingYou     GoalPhase = "waiting_you"
	GoalPhaseDraining       GoalPhase = "draining"
	GoalPhaseHeld           GoalPhase = "held"
	GoalPhaseNeedsAttention GoalPhase = "needs_attention"
	GoalPhaseDone           GoalPhase = "done"
	GoalPhaseClosed         GoalPhase = "closed"

	goalTellBlackboard = "blackboard"
	goalHandoffNote    = "Lead context reset"

	maxGoalChecks          = 12
	maxGoalCheckName       = 80
	maxGoalCheckCommand    = 500
	maxGoalCheckSummary    = 300
	maxGoalCheckOutputTail = 4096
	goalCheckTimeout       = 120 * time.Second

	maxGoalWaveLabel   = 120
	maxGoalWaveReport  = 1600
	maxGoalHandoffNote = 1000
	maxGoalBaseBranch  = 120

	goalRuntimeThrottle = 1500 * time.Millisecond
)

// GoalLease represents one active, waiting, held, failed, queued, or verification
// holder inside a goal, computed live under ThreadRunner.mu.
type GoalLease struct {
	ThreadID   string `json:"thread_id"`
	Title      string `json:"title,omitempty"`
	Kind       string `json:"kind"` // execution | human | failed | cooldown | queued | verification
	Agent      string `json:"agent,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	StatusLine string `json:"status_line,omitempty"`
	Branch     string `json:"branch,omitempty"`
	StepID     string `json:"step_id,omitempty"`
	IsLead     bool   `json:"is_lead,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// GoalWaveState describes an active wave barrier collecting parallel worker results
// before waking the lead once.
type GoalWaveState struct {
	ID        string   `json:"id"`
	Label     string   `json:"label,omitempty"`
	WaitFor   []string `json:"wait_for"`
	DoneIDs   []string `json:"done_ids"`
	WakeOn    string   `json:"wake_on,omitempty"` // all_done | any_done
	CreatedAt string   `json:"created_at"`
}

// GoalRuntime is the daemon-authoritative live state of a goal. It is recomputed
// on every read and goal.updated SSE event and never persisted to disk.
type GoalRuntime struct {
	Phase             GoalPhase      `json:"phase"`
	AttentionReason   string         `json:"attention_reason,omitempty"` // waiting | failed | blocked | stalled
	WorkingCount      int            `json:"working_count"`
	WaitingCount      int            `json:"waiting_count"`
	FailedCount       int            `json:"failed_count"`
	HeldCount         int            `json:"held_count"`
	QueuedCount       int            `json:"queued_count"`
	BlockedCount      int            `json:"blocked_count"`
	DrainingCount     int            `json:"draining_count"`
	HeldBy            string         `json:"held_by,omitempty"` // paused | reserve | limit
	HeldAgent         string         `json:"held_agent,omitempty"`
	HeldOpensAt       string         `json:"held_opens_at,omitempty"`
	LeadOpen          bool           `json:"lead_open"`
	LeadContextTokens int64          `json:"lead_context_tokens,omitempty"`
	LeadContextWindow int64          `json:"lead_context_window,omitempty"`
	Leases            []GoalLease    `json:"leases"`
	Wave              *GoalWaveState `json:"wave,omitempty"`
	WaveRotations     int            `json:"wave_rotations,omitempty"`
	StalledSince      string         `json:"stalled_since,omitempty"`
	StateRev          int64          `json:"state_rev"`
}

// GoalPolicy defines enforceable guardrails applied by the daemon to the goal's
// lead and every spawned worker.
type GoalPolicy struct {
	BlockBrowserBridge bool   `json:"block_browser_bridge,omitempty"`
	BlockGitPush       bool   `json:"block_git_push,omitempty"`
	WorktreesOnly      bool   `json:"worktrees_only,omitempty"`
	BaseBranch         string `json:"base_branch,omitempty"`
}

func (p *GoalPolicy) IsEmpty() bool {
	return p == nil || (!p.BlockBrowserBridge && !p.BlockGitPush && !p.WorktreesOnly && strings.TrimSpace(p.BaseBranch) == "")
}

// GoalCheck records a daemon-executed verification check attached to a goal.
type GoalCheck struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Command    string `json:"command"`
	Worktree   string `json:"worktree,omitempty"`
	Status     string `json:"status"` // running | pass | fail
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Summary    string `json:"summary,omitempty"`
	RanAt      string `json:"ran_at"`
}

// goalWaveRecord stores an active wave barrier and buffered worker reports.
type goalWaveRecord struct {
	ID        string            `json:"id"`
	Label     string            `json:"label,omitempty"`
	WaitFor   []string          `json:"wait_for"`
	DoneIDs   []string          `json:"done_ids,omitempty"`
	Reports   map[string]string `json:"reports,omitempty"`
	WakeOn    string            `json:"wake_on,omitempty"` // all_done | any_done
	CreatedAt string            `json:"created_at"`
}

// activeGoalCheck tracks an in-flight verification command holding a lease.
type activeGoalCheck struct {
	id     string
	name   string
	cancel context.CancelFunc
	ranAt  string
}

type WakeGoalResult struct {
	Goal    Goal   `json:"goal"`
	Status  string `json:"status"` // already_running | waiting_you | paused | held | finished | woken
	Message string `json:"message,omitempty"`
}

type SetGoalWaveRequest struct {
	WaitFor []string `json:"wait_for"`
	Label   string   `json:"label,omitempty"`
	WakeOn  string   `json:"wake_on,omitempty"`
}

type RotateGoalConductorRequest struct {
	Note string `json:"note,omitempty"`
	Wake bool   `json:"wake,omitempty"`
}

type RunGoalCheckRequest struct {
	Name     string `json:"name"`
	Command  string `json:"command"`
	Worktree string `json:"worktree,omitempty"`
}

func cloneGoalPolicy(p *GoalPolicy) *GoalPolicy {
	if p == nil || p.IsEmpty() {
		return nil
	}
	cp := *p
	return &cp
}

func equalGoalPolicy(a, b *GoalPolicy) bool {
	if a.IsEmpty() && b.IsEmpty() {
		return true
	}
	if a.IsEmpty() || b.IsEmpty() {
		return false
	}
	return *a == *b
}

func checkGoalPolicy(p *GoalPolicy) (*GoalPolicy, error) {
	if p == nil || p.IsEmpty() {
		return nil, nil
	}
	cp := *p
	cp.BaseBranch = strings.TrimSpace(cp.BaseBranch)
	if cp.BaseBranch != "" {
		if utf8.RuneCountInString(cp.BaseBranch) > maxGoalBaseBranch {
			return nil, &goalBadRequest{fmt.Sprintf("base_branch holds at most %d characters", maxGoalBaseBranch)}
		}
		if strings.HasPrefix(cp.BaseBranch, "-") || strings.ContainsAny(cp.BaseBranch, " \t\r\n~^:?*[\\") || strings.Contains(cp.BaseBranch, "..") {
			return nil, &goalBadRequest{"base_branch is not a valid git branch name"}
		}
	}
	if cp.IsEmpty() {
		return nil, nil
	}
	return &cp, nil
}

func cloneGoalChecks(in []GoalCheck) []GoalCheck {
	if len(in) == 0 {
		return nil
	}
	out := make([]GoalCheck, len(in))
	copy(out, in)
	return out
}

func cloneGoalRuntime(rt *GoalRuntime) *GoalRuntime {
	if rt == nil {
		return nil
	}
	cp := *rt
	if rt.Leases != nil {
		cp.Leases = make([]GoalLease, len(rt.Leases))
		copy(cp.Leases, rt.Leases)
	} else {
		cp.Leases = []GoalLease{}
	}
	if rt.Wave != nil {
		w := *rt.Wave
		w.WaitFor = append([]string{}, rt.Wave.WaitFor...)
		w.DoneIDs = append([]string{}, rt.Wave.DoneIDs...)
		cp.Wave = &w
	}
	return &cp
}

// snapshotGoalLocked clones the goal and attaches a freshly computed GoalRuntime.
// rec.Goal.Runtime itself stays nil so disk persistence never writes runtime state.
func (r *ThreadRunner) snapshotGoalLocked(rec *goalRecord) Goal {
	g := cloneGoal(&rec.Goal)
	g.Runtime = r.computeGoalRuntimeLocked(rec)
	return g
}

func leaseKindRank(kind string) int {
	switch kind {
	case "human":
		return 0
	case "execution":
		return 1
	case "verification":
		return 2
	case "failed":
		return 3
	case "cooldown":
		return 4
	case "queued":
		return 5
	default:
		return 6
	}
}

// computeGoalRuntimeLocked computes the authoritative GoalRuntime from live
// ThreadRunner state under r.mu.
func (r *ThreadRunner) computeGoalRuntimeLocked(rec *goalRecord) *GoalRuntime {
	g := &rec.Goal
	now := time.Now()
	rt := &GoalRuntime{
		Leases:        []GoalLease{},
		WaveRotations: rec.WaveRotations,
		StateRev:      rec.runtimeRev,
	}

	// Map thread_id -> preferred step_id (open step wins over done step).
	stepByThread := make(map[string]string, len(g.Steps))
	doneCount, blockedCount := 0, 0
	for _, s := range g.Steps {
		switch s.State {
		case "done":
			doneCount++
		case "blocked":
			blockedCount++
		}
		if s.ThreadID != "" {
			if _, exists := stepByThread[s.ThreadID]; !exists || s.State != "done" {
				stepByThread[s.ThreadID] = s.ID
			}
		}
	}
	rt.BlockedCount = blockedCount
	openCount := len(g.Steps) - doneCount

	leadKey := threadKey(g.Machine, g.LeadThreadID)
	if leadSum, ok := r.summaryLocked(leadKey); ok {
		rt.LeadOpen = !leadSum.Settled
		rt.LeadContextTokens = leadSum.ContextTokens
		rt.LeadContextWindow = leadSum.ContextWindow
	}

	var earliestLimitReset time.Time
	var limitAgent string
	var reserveAgent string

	for _, id := range g.ThreadIDs {
		k := threadKey(g.Machine, id)
		sum, ok := r.summaryLocked(k)
		if !ok || sum.Settled {
			continue
		}
		td := r.managed[k]
		isLead := id == g.LeadThreadID
		working := r.active[k] != nil || sum.Status == "working" || sum.WaitingBackground
		waiting := sum.Status == "needs_you" || (td != nil && hasHumanPendingApprovalLocked(td))
		failed := sum.Status == "error" && sum.Hold == nil && !working
		cooldown := sum.Hold != nil && !working
		queuedCount := 0
		if td != nil {
			queuedCount = len(td.Queue)
		}
		goalHeld := sum.GoalHold != ""
		hasQueued := queuedCount > 0 && !working && !waiting && !goalHeld && !cooldown

		if waiting {
			rt.WaitingCount++
		}
		if working {
			rt.WorkingCount++
		}
		if failed {
			rt.FailedCount++
		}
		if cooldown || goalHeld {
			rt.HeldCount++
			if sum.GoalHold == goalHoldReserve && reserveAgent == "" {
				reserveAgent = string(sum.Agent)
			}
			if cooldown && sum.Hold != nil {
				if sum.Hold.ContinuesAt != "" {
					if t := parseRFC3339(sum.Hold.ContinuesAt); !t.IsZero() && (earliestLimitReset.IsZero() || t.Before(earliestLimitReset)) {
						earliestLimitReset = t
						limitAgent = string(sum.Hold.Agent)
					}
				} else if sum.Hold.ResetsAt != "" {
					if t := parseRFC3339(sum.Hold.ResetsAt); !t.IsZero() && (earliestLimitReset.IsZero() || t.Before(earliestLimitReset)) {
						earliestLimitReset = t
						limitAgent = string(sum.Hold.Agent)
					}
				}
				if limitAgent == "" {
					limitAgent = string(sum.Hold.Agent)
				}
			}
		}
		if hasQueued {
			rt.QueuedCount++
		}

		// Determine lease kind for this thread if it currently holds one.
		leaseKind := ""
		switch {
		case waiting:
			leaseKind = "human"
		case working:
			leaseKind = "execution"
		case failed:
			leaseKind = "failed"
		case cooldown || goalHeld:
			leaseKind = "cooldown"
		case hasQueued:
			leaseKind = "queued"
		}
		if leaseKind == "" {
			continue
		}

		lastErr := ""
		if failed && td != nil && len(td.Turns) > 0 {
			lastTurn := td.Turns[len(td.Turns)-1]
			rawErr := strings.TrimSpace(lastTurn.AssistantMD)
			if rawErr == "" {
				rawErr = strings.TrimSpace(lastTurn.ErrorCode)
			}
			if rawErr == "" {
				rawErr = strings.TrimSpace(td.StatusLine)
			}
			if msg, _ := oneLine(rawErr); msg != "" {
				lastErr = cutRunes(msg, 160)
			}
		}

		rt.Leases = append(rt.Leases, GoalLease{
			ThreadID:   id,
			Title:      sum.Title,
			Kind:       leaseKind,
			Agent:      string(sum.Agent),
			Model:      sum.Model,
			Effort:     string(sum.Effort),
			StatusLine: sum.StatusLine,
			Branch:     sum.Branch,
			StepID:     stepByThread[id],
			IsLead:     isLead,
			LastError:  lastErr,
			UpdatedAt:  sum.UpdatedAt,
		})
	}

	// Active daemon verification checks hold a live verification lease.
	for _, chk := range rec.activeChecks {
		rt.WorkingCount++
		rt.Leases = append(rt.Leases, GoalLease{
			ThreadID:   chk.id,
			Title:      chk.name,
			Kind:       "verification",
			StatusLine: "Running check",
			UpdatedAt:  chk.ranAt,
		})
	}

	sort.Slice(rt.Leases, func(a, b int) bool {
		ra, rb := leaseKindRank(rt.Leases[a].Kind), leaseKindRank(rt.Leases[b].Kind)
		if ra != rb {
			return ra < rb
		}
		if rt.Leases[a].IsLead != rt.Leases[b].IsLead {
			return rt.Leases[a].IsLead
		}
		return rt.Leases[a].ThreadID < rt.Leases[b].ThreadID
	})

	if rec.Wave != nil && len(rec.Wave.WaitFor) > 0 {
		rt.Wave = &GoalWaveState{
			ID:        rec.Wave.ID,
			Label:     rec.Wave.Label,
			WaitFor:   append([]string{}, rec.Wave.WaitFor...),
			DoneIDs:   append([]string{}, rec.Wave.DoneIDs...),
			WakeOn:    rec.Wave.WakeOn,
			CreatedAt: rec.Wave.CreatedAt,
		}
	}

	// Resolve mutually-exclusive authoritative phase.
	switch {
	case g.FinishedAt != "":
		switch {
		case rt.WaitingCount > 0:
			rt.Phase = GoalPhaseWaitingYou
			rt.AttentionReason = "waiting"
		case rt.WorkingCount > 0 || rt.QueuedCount > 0:
			rt.Phase = GoalPhaseRunning
		case !rt.LeadOpen:
			rt.Phase = GoalPhaseClosed
		default:
			rt.Phase = GoalPhaseDone
		}
	case !rt.LeadOpen:
		rt.Phase = GoalPhaseClosed
	case g.PausedAt != "":
		rt.HeldBy = goalHoldPaused
		if rt.WorkingCount > 0 {
			rt.Phase = GoalPhaseDraining
			rt.DrainingCount = rt.WorkingCount
		} else {
			rt.Phase = GoalPhaseHeld
		}
	case rt.WaitingCount > 0:
		rt.Phase = GoalPhaseWaitingYou
		rt.AttentionReason = "waiting"
	case rt.WorkingCount > 0 || rt.QueuedCount > 0:
		rt.Phase = GoalPhaseRunning
	case rt.HeldCount > 0:
		rt.Phase = GoalPhaseHeld
		if reserveAgent != "" {
			rt.HeldBy = goalHoldReserve
			rt.HeldAgent = reserveAgent
		} else {
			rt.HeldBy = "limit"
			rt.HeldAgent = limitAgent
			if !earliestLimitReset.IsZero() && earliestLimitReset.After(now) {
				rt.HeldOpensAt = earliestLimitReset.UTC().Format(time.RFC3339)
			}
		}
	case rt.FailedCount > 0:
		rt.Phase = GoalPhaseNeedsAttention
		rt.AttentionReason = "failed"
	case rt.BlockedCount > 0:
		rt.Phase = GoalPhaseNeedsAttention
		rt.AttentionReason = "blocked"
	case len(g.Steps) > 0 && openCount == 0:
		rt.Phase = GoalPhaseDone
	default:
		rt.Phase = GoalPhaseNeedsAttention
		rt.AttentionReason = "stalled"
		if st := r.goalStalls[leadKey]; st != nil && !st.since.IsZero() {
			rt.StalledSince = st.since.UTC().Format(time.RFC3339)
		}
	}
	return rt
}

// goalRuntimeSignatures computes a structural signature (changes publish immediately)
// and a detail signature (changes throttle to goalRuntimeThrottle).
func goalRuntimeSignatures(rt *GoalRuntime) (structural, full string) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s|%s|%d|%d|%d|%d|%d|%d|%d|%s|%s|%s|%v|%d",
		rt.Phase, rt.AttentionReason,
		rt.WorkingCount, rt.WaitingCount, rt.FailedCount, rt.HeldCount, rt.QueuedCount, rt.BlockedCount, rt.DrainingCount,
		rt.HeldBy, rt.HeldAgent, rt.HeldOpensAt, rt.LeadOpen, rt.WaveRotations,
	)
	if rt.Wave != nil {
		fmt.Fprintf(&sb, "|w:%s:%d/%d", rt.Wave.ID, len(rt.Wave.DoneIDs), len(rt.Wave.WaitFor))
	}
	for _, l := range rt.Leases {
		fmt.Fprintf(&sb, "|l:%s:%s:%s:%s:%s", l.ThreadID, l.Kind, l.Branch, l.StepID, l.LastError)
	}
	structural = sb.String()
	fmt.Fprintf(&sb, "|tok:%d/%d", rt.LeadContextTokens, rt.LeadContextWindow)
	for _, l := range rt.Leases {
		fmt.Fprintf(&sb, "|sl:%s:%s", l.ThreadID, l.StatusLine)
	}
	return structural, sb.String()
}

// syncGoalRuntimeAfterThreadEvent checks whether a thread event changed its goal's
// authoritative GoalRuntime and publishes goal.updated reactively.
// MUST be called outside r.mu.
func (r *ThreadRunner) syncGoalRuntimeAfterThreadEvent(machine, goalLead string) {
	if machine == "" || goalLead == "" || r.broker == nil {
		return
	}
	k := threadKey(machine, goalLead)
	now := time.Now()
	var toPublish *Goal
	r.mu.Lock()
	rec := r.goals[k]
	if rec != nil && !r.closed {
		rt := r.computeGoalRuntimeLocked(rec)
		sig, full := goalRuntimeSignatures(rt)
		changedStruct := sig != rec.lastRuntimeSig
		changedDetail := full != rec.lastRuntimeFull && now.Sub(rec.lastRuntimePub) >= goalRuntimeThrottle
		if changedStruct || changedDetail {
			rec.runtimeRev++
			rt.StateRev = rec.runtimeRev
			rec.lastRuntimeSig = sig
			rec.lastRuntimeFull = full
			rec.lastRuntimePub = now
			g := cloneGoal(&rec.Goal)
			g.Runtime = rt
			toPublish = &g
		}
	}
	r.mu.Unlock()
	if toPublish != nil {
		r.publishGoal(*toPublish)
	}
}

// ---------- Pause (drain) / Hard Stop / Lease-aware Wake ----------

// PauseGoalMode pauses a goal in "drain" mode (default: lets active turns finish)
// or "stop" mode (cancels every active turn immediately).
func (r *ThreadRunner) PauseGoalMode(ctx context.Context, machine, lead, mode string) (Goal, []string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "drain":
		g, err := r.PauseGoal(machine, lead)
		return g, nil, err
	case "stop":
		return r.StopGoalAll(ctx, machine, lead)
	default:
		return Goal{}, nil, &goalBadRequest{"mode must be drain or stop"}
	}
}

// StopGoalAll pauses the goal and cancels every running turn and active verification
// check belonging to it.
func (r *ThreadRunner) StopGoalAll(ctx context.Context, machine, lead string) (Goal, []string, error) {
	k := threadKey(machine, lead)
	now := time.Now().UTC().Format(time.RFC3339)
	var toCancel []string
	var checkCancels []context.CancelFunc

	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, nil, errGoalNotFound
	}
	changed := false
	if rec.Goal.PausedAt == "" {
		rec.Goal.PausedAt = now
		changed = true
	}
	if !rec.Stopped {
		rec.Stopped = true
		changed = true
	}
	for _, id := range rec.Goal.ThreadIDs {
		tk := threadKey(machine, id)
		if r.active[tk] != nil {
			toCancel = append(toCancel, id)
		}
	}
	for _, chk := range rec.activeChecks {
		if chk.cancel != nil {
			checkCancels = append(checkCancels, chk.cancel)
		}
	}
	if changed {
		rec.Goal.Revision++
		rec.Goal.UpdatedAt = now
	}
	r.mu.Unlock()

	for _, cancelFn := range checkCancels {
		cancelFn()
	}
	stopped := make([]string, 0, len(toCancel))
	for _, id := range toCancel {
		if _, err := r.CancelTurnCompact(ctx, machine, id); err == nil {
			stopped = append(stopped, id)
		}
	}
	r.settleGoalHolds(ctx, machine)
	r.saveGoal(machine, lead)

	r.mu.Lock()
	rec = r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, stopped, errGoalNotFound
	}
	rec.runtimeRev++
	g := r.snapshotGoalLocked(rec)
	sig, full := goalRuntimeSignatures(g.Runtime)
	rec.lastRuntimeSig = sig
	rec.lastRuntimeFull = full
	rec.lastRuntimePub = time.Now()
	r.mu.Unlock()

	r.publishGoal(g)
	return g, stopped, nil
}

// WakeGoal inspects live leases under r.mu and wakes the lead only when nothing
// is actively running, waiting on a human, paused, held, or finished.
func (r *ThreadRunner) WakeGoal(ctx context.Context, machine, lead string) (WakeGoalResult, error) {
	k := threadKey(machine, lead)
	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return WakeGoalResult{}, errGoalNotFound
	}
	g := r.snapshotGoalLocked(rec)
	rt := g.Runtime
	r.mu.Unlock()

	switch {
	case g.FinishedAt != "" && rt.WorkingCount == 0 && rt.WaitingCount == 0:
		return WakeGoalResult{Goal: g, Status: "finished", Message: "Goal is already finished."}, nil
	case g.PausedAt != "":
		return WakeGoalResult{Goal: g, Status: "paused", Message: "Goal is paused. Resume it to continue."}, nil
	case rt.WaitingCount > 0:
		return WakeGoalResult{Goal: g, Status: "waiting_you", Message: "A thread in this goal is waiting for your answer."}, nil
	case rt.WorkingCount > 0 || rt.QueuedCount > 0:
		active := rt.WorkingCount + rt.QueuedCount
		noun := "worker is"
		if active != 1 {
			noun = "workers are"
		}
		return WakeGoalResult{
			Goal:    g,
			Status:  "already_running",
			Message: fmt.Sprintf("%d %s already active in this goal.", active, noun),
		}, nil
	case rt.HeldCount > 0:
		return WakeGoalResult{Goal: g, Status: "held", Message: "Goal is waiting on a usage limit or reserve."}, nil
	}

	r.tellLead(ctx, machine, lead, goalTellNudge, goalNudgeNote)
	updated, err := r.GetGoal(machine, lead)
	if err != nil {
		return WakeGoalResult{Goal: g, Status: "woken", Message: "Woke the lead to continue."}, nil
	}
	return WakeGoalResult{Goal: updated, Status: "woken", Message: "Woke the lead to continue."}, nil
}

// ---------- Live Policy Envelope ----------

// SetGoalPolicy updates the enforceable GoalPolicy on a goal. When steerActive is
// true, running threads in the goal receive a concise steer notice with the new rules.
func (r *ThreadRunner) SetGoalPolicy(ctx context.Context, machine, lead string, p *GoalPolicy, steerActive bool) (Goal, error) {
	norm, err := checkGoalPolicy(p)
	if err != nil {
		return Goal{}, err
	}
	var activeThreads []string
	g, err := r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if equalGoalPolicy(rec.Goal.Policy, norm) {
			return errGoalUnchanged
		}
		rec.Goal.Policy = cloneGoalPolicy(norm)
		if rec.Tell == "" || rec.Tell == goalTellRecap || rec.Tell == goalTellPostFinish {
			rec.Tell = goalTellText
		}
		rec.toldIn = ""
		if steerActive {
			for _, id := range rec.Goal.ThreadIDs {
				if r.active[threadKey(machine, id)] != nil {
					activeThreads = append(activeThreads, id)
				}
			}
		}
		return nil
	})
	if err == nil && steerActive && len(activeThreads) > 0 {
		notice := formatGoalPolicyBlock(norm)
		if notice == "" {
			notice = "[Goal policy updated] All goal guardrails were cleared."
		} else {
			notice = "[Goal policy updated]\n" + notice
		}
		for _, id := range activeThreads {
			_, _ = r.SendMessage(ctx, machine, id, SendMessageRequest{
				Text:         notice,
				Mode:         "steer",
				SteerOrQueue: true,
			})
		}
	}
	return g, err
}

// goalPolicy returns a clone of the policy for the goal that threadID belongs to, or nil.
func (r *ThreadRunner) goalPolicy(machine, threadID string) *GoalPolicy {
	if strings.TrimSpace(threadID) == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sum, ok := r.summaryLocked(threadKey(machine, threadID))
	if !ok || sum.GoalLead == "" {
		return nil
	}
	rec := r.goals[threadKey(machine, sum.GoalLead)]
	if rec == nil || rec.Goal.Policy == nil || rec.Goal.Policy.IsEmpty() {
		return nil
	}
	return cloneGoalPolicy(rec.Goal.Policy)
}

func formatGoalPolicyBlock(p *GoalPolicy) string {
	if p == nil || p.IsEmpty() {
		return ""
	}
	var lines []string
	if p.BlockBrowserBridge {
		lines = append(lines, "- Personal Chrome browser bridge is disabled (REPOSE_DISABLE_BROWSER_BRIDGE=1). Use headless Playwright only.")
	}
	if p.BlockGitPush {
		lines = append(lines, "- git push is blocked by policy (REPOSE_BLOCK_GIT_PUSH=1). Commit locally; do not push remotes.")
	}
	if p.WorktreesOnly {
		lines = append(lines, "- Write-capable workers must run in isolated git worktrees (new_worktree=true enforced on spawn).")
	}
	if p.BaseBranch != "" {
		lines = append(lines, "- Default base branch for new worker worktrees: "+p.BaseBranch)
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n[Goal policy — enforced by daemon]\n" + strings.Join(lines, "\n") + "\n"
}

// ---------- Wave Barriers + Relay Wake Fix ----------

var wakeThreadIDRe = regexp.MustCompile(`\b(?:thr-[0-9a-zA-Z_-]+|ws-[0-9a-f]+)\b`)

// resolveWakeSourceThreadLocked resolves which goal worker triggered a wake even
// when origin.FromThreadID is empty (e.g. from_id: "relay" turn_ended notices).
func (r *ThreadRunner) resolveWakeSourceThreadLocked(td *ThreadDetail, origin *PeerOrigin, text string) string {
	if origin != nil && strings.TrimSpace(origin.FromThreadID) != "" {
		return strings.TrimSpace(origin.FromThreadID)
	}
	if td == nil || td.GoalLead == "" {
		return ""
	}
	rec := r.goals[threadKey(td.Machine, td.GoalLead)]
	if rec == nil {
		return ""
	}
	if origin != nil && strings.TrimSpace(origin.FromID) != "" && origin.FromID != "relay" {
		if id := r.goalThreadLocked(&rec.Goal, strings.TrimSpace(origin.FromID)); id != "" {
			return id
		}
	}
	for _, tok := range wakeThreadIDRe.FindAllString(text, 8) {
		if id := r.goalThreadLocked(&rec.Goal, tok); id != "" && id != td.GoalLead {
			return id
		}
	}
	return ""
}

// SetGoalWave registers a wave barrier so intermediate worker reports are buffered
// until all wait_for workers finish (or one fails/asks a question), waking the lead once.
func (r *ThreadRunner) SetGoalWave(machine, lead string, req SetGoalWaveRequest) (Goal, error) {
	label, n := oneLine(req.Label)
	if n > maxGoalWaveLabel {
		return Goal{}, refuseGoal("wave label holds at most %d characters", maxGoalWaveLabel)
	}
	wakeOn := strings.ToLower(strings.TrimSpace(req.WakeOn))
	if wakeOn == "" {
		wakeOn = "all_done"
	}
	if wakeOn != "all_done" && wakeOn != "any_done" {
		return Goal{}, refuseGoal("wake_on must be all_done or any_done")
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		if len(req.WaitFor) == 0 {
			if rec.Wave == nil {
				return errGoalUnchanged
			}
			rec.Wave = nil
			return nil
		}
		resolved := make([]string, 0, len(req.WaitFor))
		for _, raw := range req.WaitFor {
			id := r.goalThreadLocked(&rec.Goal, strings.TrimSpace(raw))
			if id == "" {
				return refuseGoal("Thread %q does not belong to this goal.", raw)
			}
			if id == lead || slices.Contains(resolved, id) {
				continue
			}
			resolved = append(resolved, id)
		}
		if len(resolved) == 0 {
			return refuseGoal("Name at least one worker thread in wait_for.")
		}
		rec.Wave = &goalWaveRecord{
			ID:        "wv-" + shortRandHex(4),
			Label:     label,
			WaitFor:   resolved,
			DoneIDs:   []string{},
			Reports:   map[string]string{},
			WakeOn:    wakeOn,
			CreatedAt: now,
		}
		return nil
	})
}

// interceptGoalWaveLocked checks whether an incoming peer message or wake to a goal
// lead should be buffered inside an active wave barrier or trigger its consolidated
// single release. Returns (absorbed, consolidatedText).
// - absorbed=true, consolidatedText="" : buffered silently; caller must NOT wake lead.
// - absorbed=false, consolidatedText!="": wave barrier completed; caller delivers consolidatedText.
// - absorbed=false, consolidatedText=="": pass through unchanged.
func (r *ThreadRunner) interceptGoalWaveLocked(td *ThreadDetail, origin *PeerOrigin, text string) (absorbed bool, consolidated string) {
	if td == nil || origin == nil || td.GoalLead == "" || td.ID != td.GoalLead {
		return false, ""
	}
	rec := r.goals[threadKey(td.Machine, td.GoalLead)]
	if rec == nil || rec.Wave == nil || len(rec.Wave.WaitFor) == 0 {
		return false, ""
	}
	srcID := r.resolveWakeSourceThreadLocked(td, origin, text)
	if srcID == "" || !slices.Contains(rec.Wave.WaitFor, srcID) {
		return false, ""
	}

	// Errors and human questions break the wave barrier immediately so the lead reacts.
	if origin.IsWake && origin.WakeKind != "" && origin.WakeKind != relay.KindTurnEnded {
		rec.Wave = nil
		go r.saveGoal(td.Machine, td.GoalLead)
		return false, ""
	}
	// any_done mode wakes immediately and clears the wave.
	if rec.Wave.WakeOn == "any_done" {
		rec.Wave = nil
		go r.saveGoal(td.Machine, td.GoalLead)
		return false, ""
	}

	if !slices.Contains(rec.Wave.DoneIDs, srcID) {
		rec.Wave.DoneIDs = append(rec.Wave.DoneIDs, srcID)
	}
	if rec.Wave.Reports == nil {
		rec.Wave.Reports = map[string]string{}
	}
	// Prefer a direct agent_send report over a generic turn_ended notice.
	if !origin.IsWake || rec.Wave.Reports[srcID] == "" {
		rec.Wave.Reports[srcID] = cutRunes(strings.TrimSpace(text), maxGoalWaveReport)
	}

	if !r.goalWaveAllDoneLocked(td.Machine, rec.Wave) {
		rec.runtimeRev++
		g := r.snapshotGoalLocked(rec)
		go func() {
			r.saveGoal(g.Machine, g.LeadThreadID)
			r.publishGoal(g)
		}()
		return true, ""
	}

	// All wave workers finished! Consolidate and release one wake to the lead.
	summary := r.formatWaveSummaryLocked(td.Machine, rec.Wave)
	rec.Wave = nil
	rec.runtimeRev++
	g := r.snapshotGoalLocked(rec)
	go func() {
		r.saveGoal(g.Machine, g.LeadThreadID)
		r.publishGoal(g)
	}()
	return false, summary
}

func (r *ThreadRunner) goalWaveAllDoneLocked(machine string, w *goalWaveRecord) bool {
	for _, id := range w.WaitFor {
		if slices.Contains(w.DoneIDs, id) {
			continue
		}
		sum, ok := r.summaryLocked(threadKey(machine, id))
		if !ok || sum.Settled {
			continue
		}
		return false
	}
	return true
}

func (r *ThreadRunner) formatWaveSummaryLocked(machine string, w *goalWaveRecord) string {
	var b strings.Builder
	title := "Wave complete"
	if w.Label != "" {
		title += ": " + w.Label
	}
	fmt.Fprintf(&b, "[Repose] %s (%d/%d workers done)\n", title, len(w.DoneIDs), len(w.WaitFor))
	for _, id := range w.WaitFor {
		label := id
		if sum, ok := r.summaryLocked(threadKey(machine, id)); ok {
			if sum.Title != "" {
				label = fmt.Sprintf("%s (%s)", id, sum.Title)
			}
			if sum.Branch != "" {
				label += " [" + sum.Branch + "]"
			}
		}
		rep := strings.TrimSpace(w.Reports[id])
		if rep == "" {
			rep = "(finished without report)"
		}
		fmt.Fprintf(&b, "\n### %s\n%s\n", label, rep)
	}
	return b.String()
}

// onGoalWorkerTurnEnded advances or releases an active wave barrier when a worker
// finishes or errors directly (even if no relay wake arrived).
func (r *ThreadRunner) onGoalWorkerTurnEnded(machine, workerID, summary string, isError bool) {
	var (
		leadID      string
		releaseText string
	)
	r.mu.Lock()
	sum, ok := r.summaryLocked(threadKey(machine, workerID))
	if !ok || sum.GoalLead == "" || sum.GoalLead == workerID {
		r.mu.Unlock()
		return
	}
	rec := r.goals[threadKey(machine, sum.GoalLead)]
	if rec == nil || rec.Wave == nil || !slices.Contains(rec.Wave.WaitFor, workerID) {
		r.mu.Unlock()
		return
	}
	leadID = sum.GoalLead
	if isError {
		// Error breaks the wave barrier so the lead sees the failure immediately.
		label := rec.Wave.Label
		rec.Wave = nil
		rec.runtimeRev++
		g := r.snapshotGoalLocked(rec)
		r.mu.Unlock()
		r.saveGoal(g.Machine, g.LeadThreadID)
		r.publishGoal(g)
		if label != "" {
			_ = label
		}
		return
	}
	if !slices.Contains(rec.Wave.DoneIDs, workerID) {
		rec.Wave.DoneIDs = append(rec.Wave.DoneIDs, workerID)
	}
	if rec.Wave.Reports == nil {
		rec.Wave.Reports = map[string]string{}
	}
	if rec.Wave.Reports[workerID] == "" && strings.TrimSpace(summary) != "" {
		rec.Wave.Reports[workerID] = cutRunes(strings.TrimSpace(summary), maxGoalWaveReport)
	}
	allDone := r.goalWaveAllDoneLocked(machine, rec.Wave)
	if allDone {
		releaseText = r.formatWaveSummaryLocked(machine, rec.Wave)
		rec.Wave = nil
	}
	rec.runtimeRev++
	g := r.snapshotGoalLocked(rec)
	r.mu.Unlock()

	r.saveGoal(g.Machine, g.LeadThreadID)
	r.publishGoal(g)

	if allDone && releaseText != "" {
		_, _ = r.SendMessage(context.Background(), machine, leadID, SendMessageRequest{
			Text: releaseText,
			Mode: "send",
			PeerOrigin: &PeerOrigin{
				FromID:       "relay",
				FromThreadID: workerID,
				FromName:     "Wave barrier",
				IsWake:       true,
				WakeKind:     relay.KindTurnEnded,
			},
		})
	}
}

// ---------- Blackboard-Hydrated Conductor Rotation ----------

// RotateGoalConductor snapshots the goal Blackboard, resets the lead's provider
// session without clearing UI transcript history, and hydrates the next lead turn
// from the structured Blackboard.
func (r *ThreadRunner) RotateGoalConductor(ctx context.Context, machine, lead string, req RotateGoalConductorRequest) (Goal, error) {
	note, n := oneLine(req.Note)
	if n > maxGoalHandoffNote {
		return Goal{}, refuseGoal("handoff note holds at most %d characters", maxGoalHandoffNote)
	}
	k := threadKey(machine, lead)
	var updatedThread *ThreadDetail

	g, err := r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if r.active[k] != nil {
			return refuseGoal("Lead thread is currently running; wait for the turn to finish before rotating context.")
		}
		td := r.managed[k]
		if td == nil {
			if _, ok := r.summaryLocked(k); !ok {
				return errThreadNotFound
			}
		}
		r.sessionEpochs[k]++
		delete(r.providerSessions, k)
		delete(r.forkNext, k)
		delete(r.pendingPriorContext, k)
		delete(r.withdrawnMessage, k)
		r.skipPriorContext[k] = true
		if td != nil {
			td.ContextTokens = 0
			r.markPersistDirtyLocked(machine, lead)
			cp := cloneThreadDetail(td)
			updatedThread = &cp
		} else {
			if sum, ok := r.persistedIndex[k]; ok {
				sum.ContextTokens = 0
				r.persistedIndex[k] = sum
				r.markIndexDirtyLocked()
			}
		}
		rec.WaveRotations++
		rec.HandoffNote = note
		rec.Tell = goalTellBlackboard
		rec.toldIn = ""
		return nil
	})
	if err != nil {
		return Goal{}, err
	}
	if updatedThread != nil {
		r.publishThread(*updatedThread)
	}
	if req.Wake {
		r.tellLead(ctx, machine, lead, goalTellBlackboard, goalHandoffNote)
		if latest, err := r.GetGoal(machine, lead); err == nil {
			return latest, nil
		}
	}
	return g, nil
}

// formatGoalBlackboardLocked builds a compact, deterministic Blackboard handoff
// for a rotated conductor lead so it resumes with zero context rot.
func (r *ThreadRunner) formatGoalBlackboardLocked(rec *goalRecord, cmd, lead string) string {
	g := &rec.Goal
	rt := r.computeGoalRuntimeLocked(rec)
	var b strings.Builder
	fmt.Fprintf(&b, "[Repose] Conductor context reset (wave rotation #%d). You lead the goal %q in thread %s.\n",
		rec.WaveRotations, g.Name, lead)
	fmt.Fprintf(&b, "Commands: `%s show --pretty --thread %s`, `step`, `steps`, `now`, `wave`, `check`, `handoff`, `decide`, `finish`.\n",
		cmd, lead)
	b.WriteString("\n## Goal\n")
	b.WriteString(g.Text)
	b.WriteByte('\n')
	if pol := formatGoalPolicyBlock(g.Policy); pol != "" {
		b.WriteString(pol)
	}
	if rec.HandoffNote != "" {
		b.WriteString("\n## Handoff note\n")
		b.WriteString(rec.HandoffNote)
		b.WriteByte('\n')
	}
	if g.Now != "" {
		b.WriteString("\n## Current status\n")
		b.WriteString(g.Now)
		b.WriteByte('\n')
	}
	b.WriteString("\n## Steps\n")
	if len(g.Steps) == 0 {
		b.WriteString("- (none published yet)\n")
	} else {
		for _, s := range g.Steps {
			fmt.Fprintf(&b, "- [%s] %s %s", s.State, s.ID, s.Title)
			if s.ThreadID != "" {
				fmt.Fprintf(&b, " (worker=%s)", s.ThreadID)
			}
			if s.Proof != "" {
				fmt.Fprintf(&b, " [proof: %s]", s.Proof)
			}
			if s.Note != "" {
				fmt.Fprintf(&b, " — %s", s.Note)
			}
			b.WriteByte('\n')
		}
	}
	if len(rt.Leases) > 0 {
		b.WriteString("\n## Active leases\n")
		for _, l := range rt.Leases {
			fmt.Fprintf(&b, "- %s (%s) kind=%s", l.ThreadID, l.Title, l.Kind)
			if l.Branch != "" {
				fmt.Fprintf(&b, " branch=%s", l.Branch)
			}
			if l.LastError != "" {
				fmt.Fprintf(&b, " error=%s", l.LastError)
			}
			b.WriteByte('\n')
		}
	}
	if len(g.Checks) > 0 {
		b.WriteString("\n## Verified checks\n")
		for _, c := range g.Checks {
			fmt.Fprintf(&b, "- [%s] %s (`%s`, exit %d)", c.Status, c.Name, c.Command, c.ExitCode)
			if c.Summary != "" {
				fmt.Fprintf(&b, ": %s", c.Summary)
			}
			b.WriteByte('\n')
		}
	}
	if len(g.Decisions) > 0 {
		b.WriteString("\n## Recent decisions\n")
		limit := min(len(g.Decisions), 8)
		for _, d := range g.Decisions[:limit] {
			by := "lead"
			if d.By == "you" {
				by = "user"
			}
			fmt.Fprintf(&b, "- (%s) %s — %s\n", by, d.What, d.Why)
		}
	}
	b.WriteString("\nContinue leading from this Blackboard without redoing finished steps.")
	return b.String()
}

// ---------- Daemon-Verified Checks ----------

// RunGoalCheck executes a bounded verification command on the machine, holds a
// live verification lease while running, and persists the pass/fail result on goal.Checks.
func (r *ThreadRunner) RunGoalCheck(ctx context.Context, machine, lead string, req RunGoalCheckRequest) (Goal, GoalCheck, error) {
	name, nLen := oneLine(req.Name)
	if nLen == 0 || nLen > maxGoalCheckName {
		return Goal{}, GoalCheck{}, refuseGoal("check name needs 1 to %d characters", maxGoalCheckName)
	}
	cmdStr := strings.TrimSpace(req.Command)
	if cLen := utf8.RuneCountInString(cmdStr); cLen == 0 || cLen > maxGoalCheckCommand {
		return Goal{}, GoalCheck{}, refuseGoal("check command needs 1 to %d characters", maxGoalCheckCommand)
	}

	k := threadKey(machine, lead)
	var (
		workDir   string
		extraEnv  []string
		checkID   string
		ranAt     = time.Now().UTC().Format(time.RFC3339)
		runCtx    context.Context
		runCancel context.CancelFunc
	)

	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, GoalCheck{}, errGoalNotFound
	}
	leadSum, _ := r.summaryLocked(k)
	workDir = strings.TrimSpace(req.Worktree)
	if workDir == "" {
		workDir = leadSum.Worktree
	}
	if workDir == "" && r.fleet != nil {
		workDir = r.fleet.LocalRepo()
	}
	td := r.managed[k]
	extraEnv = r.threadExtraEnvLocked(td, lead)

	// Reuse existing check ID for same name so re-runs update in place.
	existingIdx := -1
	for i := range rec.Goal.Checks {
		if strings.EqualFold(rec.Goal.Checks[i].Name, name) {
			existingIdx = i
			checkID = rec.Goal.Checks[i].ID
			break
		}
	}
	if checkID == "" {
		if len(rec.Goal.Checks) >= maxGoalChecks {
			r.mu.Unlock()
			return Goal{}, GoalCheck{}, refuseGoal("A goal holds at most %d checks; reuse an existing check name to re-run it.", maxGoalChecks)
		}
		checkID = "chk-" + shortRandHex(4)
	}
	if workDir != "" {
		if st, err := os.Stat(workDir); err != nil || !st.IsDir() {
			r.mu.Unlock()
			return Goal{}, GoalCheck{}, refuseGoal("check worktree %q is not an existing directory", workDir)
		}
	}

	runCtx, runCancel = context.WithTimeout(ctx, goalCheckTimeout)
	chk := GoalCheck{
		ID:       checkID,
		Name:     name,
		Command:  cmdStr,
		Worktree: workDir,
		Status:   "running",
		RanAt:    ranAt,
	}
	if existingIdx >= 0 {
		rec.Goal.Checks[existingIdx] = chk
	} else {
		rec.Goal.Checks = append(rec.Goal.Checks, chk)
	}
	if rec.activeChecks == nil {
		rec.activeChecks = map[string]*activeGoalCheck{}
	}
	rec.activeChecks[checkID] = &activeGoalCheck{
		id:     checkID,
		name:   name,
		cancel: runCancel,
		ranAt:  ranAt,
	}
	rec.Goal.Revision++
	rec.Goal.UpdatedAt = ranAt
	rec.runtimeRev++
	startSnap := r.snapshotGoalLocked(rec)
	r.mu.Unlock()

	defer runCancel()
	r.publishGoal(startSnap)

	start := time.Now()
	cmd := exec.CommandContext(runCtx, "bash", "-lc", cmdStr)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = append(os.Environ(), extraEnv...)
	var outBuf tailBuffer
	outBuf.max = maxGoalCheckOutputTail
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	runErr := cmd.Run()
	durMs := time.Since(start).Milliseconds()

	exitCode := 0
	status := "pass"
	if runErr != nil {
		status = "fail"
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			exitCode = 124
		} else if errors.Is(runCtx.Err(), context.Canceled) {
			exitCode = 130
		} else {
			exitCode = 1
		}
	}
	summary := summarizeCheckOutput(outBuf.String(), runErr, runCtx.Err())

	doneAt := time.Now().UTC().Format(time.RFC3339)
	finalChk := GoalCheck{
		ID:         checkID,
		Name:       name,
		Command:    cmdStr,
		Worktree:   workDir,
		Status:     status,
		ExitCode:   exitCode,
		DurationMs: durMs,
		Summary:    summary,
		RanAt:      doneAt,
	}

	r.mu.Lock()
	rec = r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, finalChk, errGoalNotFound
	}
	delete(rec.activeChecks, checkID)
	updated := false
	for i := range rec.Goal.Checks {
		if rec.Goal.Checks[i].ID == checkID {
			rec.Goal.Checks[i] = finalChk
			updated = true
			break
		}
	}
	if !updated {
		rec.Goal.Checks = append(rec.Goal.Checks, finalChk)
	}
	rec.Goal.Revision++
	rec.Goal.UpdatedAt = doneAt
	rec.runtimeRev++
	doneSnap := r.snapshotGoalLocked(rec)
	sig, full := goalRuntimeSignatures(doneSnap.Runtime)
	rec.lastRuntimeSig = sig
	rec.lastRuntimeFull = full
	rec.lastRuntimePub = time.Now()
	r.mu.Unlock()

	r.saveGoal(machine, lead)
	r.publishGoal(doneSnap)
	return doneSnap, finalChk, nil
}

// tailBuffer keeps only the last max bytes written to it.
type tailBuffer struct {
	buf bytes.Buffer
	max int
}

func (tb *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if tb.max <= 0 {
		return n, nil
	}
	if len(p) >= tb.max {
		tb.buf.Reset()
		_, _ = tb.buf.Write(p[len(p)-tb.max:])
		return n, nil
	}
	if tb.buf.Len()+len(p) > tb.max {
		excess := tb.buf.Len() + len(p) - tb.max
		data := append([]byte(nil), tb.buf.Bytes()[excess:]...)
		tb.buf.Reset()
		_, _ = tb.buf.Write(data)
	}
	_, _ = tb.buf.Write(p)
	return n, nil
}

func (tb *tailBuffer) String() string {
	return tb.buf.String()
}

func summarizeCheckOutput(raw string, runErr, ctxErr error) string {
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return "Timed out after 120s"
	}
	if errors.Is(ctxErr, context.Canceled) {
		return "Cancelled"
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var kept []string
	for i := len(lines) - 1; i >= 0 && len(kept) < 3; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			kept = append(kept, line)
		}
	}
	slices.Reverse(kept)
	if len(kept) > 0 {
		one, _ := oneLine(strings.Join(kept, " · "))
		return cutRunes(one, maxGoalCheckSummary)
	}
	if runErr != nil {
		one, _ := oneLine(runErr.Error())
		return cutRunes(one, maxGoalCheckSummary)
	}
	return "Passed"
}

// checkWorktreePolicyViolation reports whether a spawn targeting targetDir violates
// the goal's worktrees_only policy for a write-capable worker.
func (r *ThreadRunner) checkWorktreePolicyViolation(targetDir string) bool {
	if strings.TrimSpace(targetDir) == "" || r.fleet == nil {
		return false
	}
	repo := strings.TrimSpace(r.fleet.LocalRepo())
	if repo == "" {
		return false
	}
	a, errA := filepath.EvalSymlinks(targetDir)
	if errA != nil {
		a = filepath.Clean(targetDir)
	}
	b, errB := filepath.EvalSymlinks(repo)
	if errB != nil {
		b = filepath.Clean(repo)
	}
	return a == b
}
