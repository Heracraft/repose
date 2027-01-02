package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heracraft/repose/internal/keepjson"
	"github.com/heracraft/repose/internal/relaymcp"
)

// A goal is what one person wants done, in their words, and the thread that
// leads the work on it (docs/interfaces/workspace-goals.md, DECISIONS I-2650).
// The words, the steps, the decisions and the proofs are the person's and the
// agent's text: none of it goes in a log line.

const (
	goalStoreVersion  = 1
	goalsDirName      = "goals" // a directory, so no file in it reads as a thread
	maxGoalFileBytes  = 1 << 20
	maxGoals          = maxPersistedThreads // one per lead at most
	maxGoalText       = 4000
	maxGoalName       = 80
	maxGoalNow        = 320
	maxGoalSteps      = 20
	maxGoalStepTitle  = 160
	maxGoalProof      = 300
	maxGoalNote       = 320
	maxGoalLinks      = 6
	maxGoalLinkLabel  = 40
	maxGoalLinkURL    = 300
	maxGoalAccount    = 600 // what was tested, and what was left out
	maxGoalDecisions  = 200
	maxGoalWhat       = 200
	maxGoalWhy        = 300
	maxGoalThreads    = maxPersistedThreads
	maxGoalHeldQueued = 32 // agent messages one thread keeps while its goal's gate is shut

	goalHoldPaused  = "paused"
	goalHoldReserve = "reserve"

	// goalStartedNote and goalChangedNote mark the turn that carried the
	// daemon's words to the lead. The turn's prompt holds only the person's.
	goalStartedNote = "Goal started"
	goalChangedNote = "Goal changed"

	goalTellBrief = "brief"
	goalTellText  = "text"
)

type GoalStep struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	State     string `json:"state"`
	ThreadID  string `json:"thread_id,omitempty"`
	Proof     string `json:"proof,omitempty"`
	Note      string `json:"note,omitempty"`
	ChangedAt string `json:"changed_at"`
}

// GoalLink is something the person can open and look at, as the lead names it:
// the running page, a report.
type GoalLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

type GoalDecision struct {
	ID   string `json:"id"`
	At   string `json:"at"`
	What string `json:"what"`
	Why  string `json:"why"`
	// By is "you" on an answer the person gave to a question one of the
	// goal's threads asked. Empty on what the lead chose.
	By string `json:"by,omitempty"`
}

// GoalWorkers controls who does the work of a goal (DECISIONS I-2653, I-2742):
// - mode "auto" (or nil): lead dynamically chooses across healthy installed harnesses & models.
// - mode "pool": lead dynamically mixes models/tiers/effort from Pool entries.
// - legacy single agent/model/effort ("pinned"): acts as default when strict is false,
//   or enforces that exact pick on every spawn when strict is true.
type GoalWorkers struct {
	Mode          GoalWorkerMode        `json:"mode,omitempty"`
	Pool          []GoalWorkerPoolEntry `json:"pool,omitempty"`
	AllowFallback *bool                 `json:"allow_fallback,omitempty"`
	Agent         AgentKind             `json:"agent,omitempty"`
	Model         string                `json:"model,omitempty"`
	Effort        EffortLevel           `json:"effort,omitempty"`
	Strict        bool                  `json:"strict,omitempty"`
}

type Goal struct {
	LeadThreadID string         `json:"lead_thread_id"`
	Machine      string         `json:"machine"`
	Text         string         `json:"text"`
	Name         string         `json:"name"`
	Now          string         `json:"now"`
	NowAt        string         `json:"now_at,omitempty"`
	Steps        []GoalStep     `json:"steps"`
	Decisions    []GoalDecision `json:"decisions"`
	ThreadIDs    []string       `json:"thread_ids"`
	// Workers is absent while workers dynamically choose across healthy models.
	Workers *GoalWorkers `json:"workers,omitempty"`
	// Context holds shared instructions, skills, files, attachments, and reference
	// threads inherited by the lead and every spawned worker (DECISIONS I-2742).
	Context    *GoalContext `json:"context,omitempty"`
	// Policy holds daemon-enforced guardrails for the goal (DECISIONS I-2768).
	Policy     *GoalPolicy  `json:"policy,omitempty"`
	// Checks holds daemon-executed verification checks attached to the goal.
	Checks     []GoalCheck  `json:"checks,omitempty"`
	// Runtime is the live daemon-authoritative lease state, never persisted to disk.
	Runtime    *GoalRuntime `json:"runtime,omitempty"`
	Links      []GoalLink   `json:"links,omitempty"`
	PausedAt   string       `json:"paused_at,omitempty"`
	FinishedAt string       `json:"finished_at,omitempty"`
	// The lead's own account as it finishes. Both go when the work goes on.
	Tested    string `json:"tested,omitempty"`
	LeftOut   string `json:"left_out,omitempty"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Revision  int    `json:"revision"`
}

// goalRecord is a goal as the file holds it.
type goalRecord struct {
	extra *keepjson.Extra // what a newer daemon wrote and this one does not know

	Version int  `json:"version"`
	Goal    Goal `json:"goal"`
	// Tell is what the lead's next turn carries from the daemon: the brief, or
	// the goal's new words.
	Tell string `json:"tell,omitempty"`
	// toldIn is the running turn that carries Tell.
	toldIn string
	// Stopped is set when the person paused the goal by stopping its lead, so
	// that Resume also tells the lead to go on.
	Stopped bool `json:"stopped,omitempty"`
	// Cut names the threads the last restart cut in the middle of a turn, and
	// Restarts counts restarts since a turn of the lead last ended well.
	Cut      []string `json:"cut,omitempty"`
	Restarts int      `json:"restarts,omitempty"`
	// Branch is the branch the lead's checkout was on when the goal began.
	Branch string `json:"branch,omitempty"`
	// Base is the commit that checkout was at: what the goal changed is read from there.
	Base string `json:"base,omitempty"`
	// branchSaid is set once the lead has heard that it moved that checkout.
	branchSaid bool
	// Wave holds an active wave barrier collecting parallel worker results.
	Wave *goalWaveRecord `json:"wave,omitempty"`
	// WaveRotations counts conductor context resets on this goal.
	WaveRotations int `json:"wave_rotations,omitempty"`
	// HandoffNote is the optional note included in the next Blackboard hydration.
	HandoffNote string `json:"handoff_note,omitempty"`

	// In-memory runtime tracking (never persisted).
	activeChecks    map[string]*activeGoalCheck
	lastRuntimeSig  string
	lastRuntimeFull string
	lastRuntimePub  time.Time
	runtimeRev      int64
}

type StartGoalRequest struct {
	Text       string      `json:"text"`
	Name       string      `json:"name,omitempty"`
	Agent      AgentKind   `json:"agent,omitempty"`
	Model      string      `json:"model,omitempty"`
	Effort     EffortLevel `json:"effort,omitempty"`
	AccessMode AccessMode  `json:"access_mode,omitempty"`
	Worktree   string      `json:"worktree,omitempty"`
	ThreadID   string      `json:"thread_id,omitempty"`
	// Workers says how the lead picks worker models. Left out, any healthy model dynamically.
	Workers *GoalWorkers `json:"workers,omitempty"`
	// Context carries optional standing instructions, skills, files, attachments, and reference threads.
	Context *GoalContext `json:"context,omitempty"`
	// Policy carries optional daemon-enforced guardrails for the goal.
	Policy *GoalPolicy `json:"policy,omitempty"`
}

type GoalStepInput struct {
	ID       string `json:"id,omitempty"`
	Title    string `json:"title"`
	State    string `json:"state"`
	ThreadID string `json:"thread_id,omitempty"`
	Proof    string `json:"proof,omitempty"`
	Note     string `json:"note,omitempty"`
}

type PutGoalStepsRequest struct {
	Name  *string         `json:"name,omitempty"`
	Now   string          `json:"now"`
	Steps []GoalStepInput `json:"steps"`
	// Left out keeps the links; an empty list clears them.
	Links *[]GoalLink `json:"links,omitempty"`
}

// PatchGoalStepRequest updates one step matching by ID or exact Title, or
// appends a new step without wiping other steps.
type PatchGoalStepRequest struct {
	ID       string  `json:"id,omitempty"`
	Title    string  `json:"title,omitempty"`
	State    string  `json:"state,omitempty"`
	ThreadID *string `json:"thread_id,omitempty"`
	Proof    *string `json:"proof,omitempty"`
	Note     *string `json:"note,omitempty"`
	Now      *string `json:"now,omitempty"`
}

// GoalWorkerLive carries live thread state for `GET /goals/{lead}?live=1` and
// `repose-workspace goal show --pretty`.
type GoalWorkerLive struct {
	ThreadID         string `json:"thread_id"`
	PeerID           string `json:"peer_id"`
	Title            string `json:"title,omitempty"`
	Agent            string `json:"agent,omitempty"`
	Model            string `json:"model,omitempty"`
	Effort           string `json:"effort,omitempty"`
	Status           string `json:"status,omitempty"`
	Worktree         string `json:"worktree,omitempty"`
	Branch           string `json:"branch,omitempty"`
	GoalHold         string `json:"goal_hold,omitempty"`
	Settled          bool   `json:"settled,omitempty"`
	IsLead           bool   `json:"is_lead,omitempty"`
	IsSubagent       bool   `json:"is_subagent,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	PendingApprovals int    `json:"pending_approvals,omitempty"`
	QueuedCount      int    `json:"queued_count,omitempty"`
}

// GoalLiveInfo enriches a goal snapshot with live thread statuses and base git coordinates.
type GoalLiveInfo struct {
	WorkersLive []GoalWorkerLive `json:"workers_live"`
	BaseBranch  string           `json:"base_branch,omitempty"`
	BaseCommit  string           `json:"base_commit,omitempty"`
}

var (
	errGoalNotFound = errors.New("this thread leads no goal")
	errGoalExists   = errors.New("this thread already has a goal, or belongs to one")
)

// goalRefusal is a write the daemon refuses, in one sentence the agent can
// act on. It quotes the agent's own words back: never log it.
type goalRefusal struct{ msg string }

func (e *goalRefusal) Error() string { return e.msg }

func refuseGoal(format string, args ...any) error {
	return &goalRefusal{msg: fmt.Sprintf(format, args...)}
}

// goalBadRequest is a request the person's client got wrong.
type goalBadRequest struct{ msg string }

func (e *goalBadRequest) Error() string { return e.msg }

var errGoalsFull = &goalBadRequest{fmt.Sprintf("This machine has %d goals, which is all it keeps. Remove one, then start this one.", maxGoals)}

func cloneGoal(g *Goal) Goal {
	out := *g
	out.Steps = append([]GoalStep{}, g.Steps...)
	out.Decisions = append([]GoalDecision{}, g.Decisions...)
	out.ThreadIDs = append([]string{}, g.ThreadIDs...)
	out.Links = append([]GoalLink(nil), g.Links...)
	out.Workers = cloneGoalWorkers(g.Workers)
	out.Context = cloneGoalContext(g.Context)
	out.Policy = cloneGoalPolicy(g.Policy)
	out.Checks = cloneGoalChecks(g.Checks)
	out.Runtime = cloneGoalRuntime(g.Runtime)
	return out
}

// goOn takes back "finished" and what the lead said with it: the work goes on.
func (g *Goal) goOn() { g.FinishedAt, g.Tested, g.LeftOut = "", "", "" }

// oneLine is text as one line holds it, with its length counted in characters.
func oneLine(s string) (string, int) {
	s = strings.Join(strings.Fields(s), " ")
	return s, utf8.RuneCountInString(s)
}

// ---------- the store ----------

func goalFilePath(dir, lead string) string { return filepath.Join(dir, lead+".json") }

// configureGoals reads the goals kept beside the threads. A file that cannot
// be read is left where it is and named in the log by its thread id alone.
func (r *ThreadRunner) configureGoals(threadsDir string) {
	dir := filepath.Join(threadsDir, goalsDirName)
	machine := r.fleet.LocalSlug()
	loaded := make(map[string]*goalRecord)
	entries, _ := os.ReadDir(dir)
	for _, ent := range entries {
		name := ent.Name()
		lead := strings.TrimSuffix(name, ".json")
		if !ent.Type().IsRegular() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") || !isSafeThreadID(lead) {
			continue
		}
		rec, why := readGoalFile(filepath.Join(dir, name), lead)
		if rec == nil {
			r.logger().Warn("skipped a goal file", "event", "goal_file_skipped", "thread_id", lead, "reason", why)
			continue
		}
		if len(loaded) >= maxGoals {
			r.logger().Warn("skipped a goal file", "event", "goal_file_skipped", "thread_id", lead, "reason", "too_many")
			continue
		}
		rec.Goal.Machine = machine
		loaded[threadKey(machine, lead)] = rec
	}
	r.mu.Lock()
	r.goalsDir = dir
	for k, rec := range loaded {
		r.goals[k] = rec
	}
	r.mu.Unlock()
}

// readGoalFile returns the goal in the file, or a word on why it has none.
func readGoalFile(path, lead string) (*goalRecord, string) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, "unreadable"
	}
	if st.Size() > maxGoalFileBytes {
		return nil, "too_large"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "unreadable"
	}
	var rec goalRecord
	extra, err := keepjson.Decode(raw, &rec)
	if err != nil {
		return nil, "corrupt"
	}
	rec.extra = extra
	g := &rec.Goal
	if rec.Version != goalStoreVersion || g.LeadThreadID != lead || strings.TrimSpace(g.Text) == "" ||
		utf8.RuneCountInString(g.Text) > maxGoalText || len(g.Steps) > maxGoalSteps {
		return nil, "invalid"
	}
	if g.Steps == nil {
		g.Steps = []GoalStep{}
	}
	if g.Decisions == nil {
		g.Decisions = []GoalDecision{}
	}
	if len(g.Decisions) > maxGoalDecisions {
		g.Decisions = g.Decisions[:maxGoalDecisions]
	}
	g.ThreadIDs = slices.DeleteFunc(g.ThreadIDs, func(id string) bool { return !isSafeThreadID(id) || id == lead })
	g.ThreadIDs = append([]string{lead}, g.ThreadIDs...)
	if len(g.ThreadIDs) > maxGoalThreads {
		g.ThreadIDs = g.ThreadIDs[:maxGoalThreads]
	}
	rec.Goal.Runtime = nil // runtime is live-computed, never loaded from disk
	return &rec, ""
}

func (r *ThreadRunner) logger() *slog.Logger {
	if r.log != nil {
		return r.log
	}
	return slog.New(slog.DiscardHandler)
}

// saveGoal writes the goal's file as it stands now, or removes it when the
// goal is gone. Writes of one runner follow each other, so the file never
// goes back to an older revision.
func (r *ThreadRunner) saveGoal(machine, lead string) {
	r.goalIO.Lock()
	defer r.goalIO.Unlock()
	r.mu.Lock()
	dir := r.goalsDir
	var data []byte
	if rec := r.goals[threadKey(machine, lead)]; rec != nil {
		data, _ = keepjson.Encode(rec, rec.extra)
	}
	local := machine == r.fleet.LocalSlug()
	r.mu.Unlock()
	if dir == "" || !local || !isSafeThreadID(lead) {
		return
	}
	var err error
	if data == nil {
		if err = os.Remove(goalFilePath(dir, lead)); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		err = writeAtomicFile0600(dir, goalFilePath(dir, lead), data)
	}
	if err != nil {
		r.logger().Warn("could not save a goal", "event", "goal_save_failed", "thread_id", lead)
	}
}

func (r *ThreadRunner) publishGoal(g Goal) {
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{Type: "goal.updated", Machine: g.Machine, ThreadID: g.LeadThreadID, Payload: g})
	}
}

func (r *ThreadRunner) publishGoalRemoved(machine, lead string) {
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{Type: "goal.removed", Machine: machine, ThreadID: lead,
			Payload: map[string]string{"machine": machine, "lead_thread_id": lead}})
	}
}

// goalChangedLocked counts a change made under r.mu, and writes the file and
// the event once the caller has let go of it.
func (r *ThreadRunner) goalChangedLocked(rec *goalRecord) {
	rec.Goal.Revision++
	rec.Goal.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	rec.runtimeRev++
	g := r.snapshotGoalLocked(rec)
	sig, full := goalRuntimeSignatures(g.Runtime)
	rec.lastRuntimeSig = sig
	rec.lastRuntimeFull = full
	rec.lastRuntimePub = time.Now()
	go func() {
		r.saveGoal(g.Machine, g.LeadThreadID)
		// A newer change has its own event; an older one must not follow it.
		r.mu.Lock()
		cur := r.goals[threadKey(g.Machine, g.LeadThreadID)]
		latest := cur != nil && cur.Goal.Revision == g.Revision
		var toPub Goal
		if latest {
			toPub = r.snapshotGoalLocked(cur)
		}
		r.mu.Unlock()
		if latest {
			r.publishGoal(toPub)
		}
	}()
}

// leaveGoalLocked takes a thread that is gone out of its goal's list.
func (r *ThreadRunner) leaveGoalLocked(sum ThreadSummary) {
	if sum.GoalLead == "" || sum.GoalLead == sum.ID {
		return
	}
	rec := r.goals[threadKey(sum.Machine, sum.GoalLead)]
	if rec == nil {
		return
	}
	if i := slices.Index(rec.Goal.ThreadIDs, sum.ID); i >= 0 {
		rec.Goal.ThreadIDs = slices.Delete(rec.Goal.ThreadIDs, i, i+1)
		r.goalChangedLocked(rec)
	}
}

// summaryLocked returns the thread's summary, loaded or not.
func (r *ThreadRunner) summaryLocked(k string) (ThreadSummary, bool) {
	if r.deleted[k] {
		return ThreadSummary{}, false
	}
	if td := r.managed[k]; td != nil {
		return td.ThreadSummary, true
	}
	sum, ok := r.persistedIndex[k]
	return sum, ok
}

// changeSummaryLocked changes a thread's summary, loaded or not, and returns
// the new one for its event.
func (r *ThreadRunner) changeSummaryLocked(k string, change func(*ThreadSummary)) (ThreadSummary, bool) {
	if r.deleted[k] {
		return ThreadSummary{}, false
	}
	if td := r.managed[k]; td != nil {
		change(&td.ThreadSummary)
		r.markPersistDirtyLocked(td.Machine, td.ID)
		return td.ThreadSummary, true
	}
	sum, ok := r.persistedIndex[k]
	if !ok {
		return ThreadSummary{}, false
	}
	change(&sum)
	r.persistedIndex[k] = sum
	r.markIndexDirtyLocked()
	return sum, true
}

// ---------- reading and writing a goal ----------

// ListGoals returns the machine's goals, oldest first.
func (r *ThreadRunner) ListGoals(machine string) []Goal {
	r.mu.Lock()
	out := make([]Goal, 0, len(r.goals))
	for _, rec := range r.goals {
		if rec.Goal.Machine == machine {
			out = append(out, r.snapshotGoalLocked(rec))
		}
	}
	r.mu.Unlock()
	sort.Slice(out, func(a, b int) bool {
		if out[a].CreatedAt != out[b].CreatedAt {
			return out[a].CreatedAt < out[b].CreatedAt
		}
		return out[a].LeadThreadID < out[b].LeadThreadID
	})
	return out
}

func (r *ThreadRunner) GetGoal(machine, lead string) (Goal, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.goals[threadKey(machine, lead)]
	if rec == nil {
		return Goal{}, errGoalNotFound
	}
	return r.snapshotGoalLocked(rec), nil
}

// GetGoalLive returns the goal together with live status, branch, pending
// approval count, and last error for every thread in thread_ids.
func (r *ThreadRunner) GetGoalLive(machine, lead string) (Goal, GoalLiveInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.goals[threadKey(machine, lead)]
	if rec == nil {
		return Goal{}, GoalLiveInfo{}, errGoalNotFound
	}
	g := r.snapshotGoalLocked(rec)
	workers := make([]GoalWorkerLive, 0, len(g.ThreadIDs))
	for _, id := range g.ThreadIDs {
		k := threadKey(machine, id)
		sum, ok := r.summaryLocked(k)
		if !ok {
			workers = append(workers, GoalWorkerLive{
				ThreadID: id,
				PeerID:   wsPeerID(id),
				Status:   "missing",
				IsLead:   id == lead,
			})
			continue
		}
		item := GoalWorkerLive{
			ThreadID:   id,
			PeerID:     wsPeerID(id),
			Title:      sum.Title,
			Agent:      string(sum.Agent),
			Model:      sum.Model,
			Effort:     string(sum.Effort),
			Status:     sum.Status,
			Worktree:   sum.Worktree,
			Branch:     sum.Branch,
			GoalHold:   sum.GoalHold,
			Settled:    sum.Settled,
			IsLead:     id == lead,
			IsSubagent: sum.IsSubagent,
		}
		if td := r.managed[k]; td != nil {
			item.QueuedCount = len(td.Queue)
			for _, ap := range td.PendingApprovals {
				if ap.Status == "pending" && !ap.ParentManaged {
					item.PendingApprovals++
				}
			}
			if td.Status == "error" && len(td.Turns) > 0 {
				lastTurn := td.Turns[len(td.Turns)-1]
				rawErr := strings.TrimSpace(lastTurn.AssistantMD)
				if rawErr == "" {
					rawErr = strings.TrimSpace(lastTurn.ErrorCode)
				}
				if rawErr == "" {
					rawErr = strings.TrimSpace(td.StatusLine)
				}
				if msg, _ := oneLine(rawErr); msg != "" {
					item.LastError = cutRunes(msg, 160)
				}
			}
		}
		workers = append(workers, item)
	}
	return g, GoalLiveInfo{
		WorkersLive: workers,
		BaseBranch:  rec.Branch,
		BaseCommit:  rec.Base,
	}, nil
}

// changeGoal runs change on the goal under the lock. A change that returns
// nil counts as one: the revision goes up, the file is written and the event
// goes out. errGoalUnchanged leaves all of that alone.
func (r *ThreadRunner) changeGoal(machine, lead string, change func(rec *goalRecord, now string) error) (Goal, error) {
	k := threadKey(machine, lead)
	now := time.Now().UTC().Format(time.RFC3339)
	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, errGoalNotFound
	}
	if err := change(rec, now); err != nil {
		g := r.snapshotGoalLocked(rec)
		r.mu.Unlock()
		if errors.Is(err, errGoalUnchanged) {
			return g, nil
		}
		return Goal{}, err
	}
	rec.Goal.Revision++
	rec.Goal.UpdatedAt = now
	rec.runtimeRev++
	g := r.snapshotGoalLocked(rec)
	sig, full := goalRuntimeSignatures(g.Runtime)
	rec.lastRuntimeSig = sig
	rec.lastRuntimeFull = full
	rec.lastRuntimePub = time.Now()
	r.mu.Unlock()
	r.saveGoal(machine, lead)
	r.publishGoal(g)
	return g, nil
}

var errGoalUnchanged = errors.New("unchanged")

// StartGoal gives a thread a goal to lead. With no thread named it starts one.
// The person asked for this turn, so no gate holds it.
func (r *ThreadRunner) StartGoal(ctx context.Context, machine string, req StartGoalRequest) (Goal, ThreadDetail, error) {
	text := strings.TrimSpace(req.Text)
	if n := utf8.RuneCountInString(text); n == 0 || n > maxGoalText {
		return Goal{}, ThreadDetail{}, &goalBadRequest{fmt.Sprintf("a goal has 1 to %d characters", maxGoalText)}
	}
	nameLine, nameLen := oneLine(req.Name)
	if nameLen > maxGoalName {
		return Goal{}, ThreadDetail{}, &goalBadRequest{fmt.Sprintf("a goal name has at most %d characters", maxGoalName)}
	}
	if err := checkGoalWorkers(req.Workers); err != nil {
		return Goal{}, ThreadDetail{}, err
	}
	goalCtx, err := checkGoalContext(req.Context)
	if err != nil {
		return Goal{}, ThreadDetail{}, err
	}
	goalPol, err := checkGoalPolicy(req.Policy)
	if err != nil {
		return Goal{}, ThreadDetail{}, err
	}
	lead := strings.TrimSpace(req.ThreadID)
	created := false
	if lead == "" {
		r.mu.Lock()
		full := len(r.goals) >= maxGoals
		r.mu.Unlock()
		if full {
			return Goal{}, ThreadDetail{}, errGoalsFull
		}
		td, err := r.CreateThread(ctx, machine, CreateThreadRequest{
			Title: nameLine, Agent: req.Agent, Model: req.Model, Effort: req.Effort, AccessMode: req.AccessMode, Worktree: req.Worktree,
		})
		if err != nil {
			return Goal{}, ThreadDetail{}, err
		}
		lead, created = td.ID, true
	} else if _, err := r.ensureManagedThread(ctx, machine, lead); err != nil {
		return Goal{}, ThreadDetail{}, err
	}

	k := threadKey(machine, lead)
	now := time.Now().UTC().Format(time.RFC3339)
	r.mu.Lock()
	sum, _ := r.summaryLocked(k)
	r.mu.Unlock()
	branch, base := checkoutBranch(ctx, sum.Worktree), checkoutHead(ctx, sum.Worktree)
	r.mu.Lock()
	td := r.managed[k]
	switch {
	case td == nil || r.deleted[k]:
		r.mu.Unlock()
		return Goal{}, ThreadDetail{}, errThreadNotFound
	case r.goals[k] != nil || td.GoalLead != "":
		r.mu.Unlock()
		return Goal{}, ThreadDetail{}, errGoalExists
	case len(r.goals) >= maxGoals:
		r.mu.Unlock()
		if created {
			_ = r.DeleteThread(ctx, machine, lead)
		}
		return Goal{}, ThreadDetail{}, errGoalsFull
	}
	rec := &goalRecord{Version: goalStoreVersion, Tell: goalTellBrief, Goal: Goal{
		LeadThreadID: lead, Machine: machine, Text: text, Name: nameLine,
		Steps: []GoalStep{}, Decisions: []GoalDecision{}, ThreadIDs: []string{lead},
		Workers:   cloneGoalWorkers(req.Workers),
		Context:   cloneGoalContext(goalCtx),
		Policy:    cloneGoalPolicy(goalPol),
		CreatedAt: now, UpdatedAt: now, Revision: 1,
	}, Branch: branch, Base: base}
	r.goals[k] = rec
	td.GoalLead = lead
	r.markPersistDirtyLocked(machine, lead)
	g := r.snapshotGoalLocked(rec)
	r.mu.Unlock()

	var initialAtts []AttachmentRef
	if goalCtx != nil && len(goalCtx.Attachments) > 0 {
		initialAtts = append([]AttachmentRef(nil), goalCtx.Attachments...)
	}
	detail, err := r.SendMessage(ctx, machine, lead, SendMessageRequest{
		Text:        text,
		Mode:        "send",
		Attachments: initialAtts,
		note:        goalStartedNote,
	})
	if err != nil {
		r.mu.Lock()
		delete(r.goals, k)
		if td := r.managed[k]; td != nil {
			td.GoalLead = ""
			r.markPersistDirtyLocked(machine, lead)
		}
		r.mu.Unlock()
		if created {
			_ = r.DeleteThread(ctx, machine, lead)
		}
		return Goal{}, ThreadDetail{}, err
	}
	r.saveGoal(machine, lead)
	r.mu.Lock()
	if cur := r.goals[k]; cur != nil {
		cur.runtimeRev++
		g = r.snapshotGoalLocked(cur)
		sig, full := goalRuntimeSignatures(g.Runtime)
		cur.lastRuntimeSig = sig
		cur.lastRuntimeFull = full
		cur.lastRuntimePub = time.Now()
	}
	r.mu.Unlock()
	r.publishGoal(g)
	return g, detail, nil
}

// RenameGoal updates the goal's display name authoritatively (UX-22).
func (r *ThreadRunner) RenameGoal(machine, lead, name string) (Goal, error) {
	nameLine, n := oneLine(name)
	if n > maxGoalName {
		return Goal{}, &goalBadRequest{fmt.Sprintf("a goal name has at most %d characters", maxGoalName)}
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if rec.Goal.Name == nameLine {
			return errGoalUnchanged
		}
		rec.Goal.Name = nameLine
		return nil
	})
}

// EditGoal changes the person's words. If the goal is active, unpaused, and
// the lead is idle, it wakes the lead to read the updated goal (AX-12);
// otherwise the lead reads them with its next turn.
func (r *ThreadRunner) EditGoal(machine, lead, text string) (Goal, error) {
	text = strings.TrimSpace(text)
	if n := utf8.RuneCountInString(text); n == 0 || n > maxGoalText {
		return Goal{}, &goalBadRequest{fmt.Sprintf("a goal has 1 to %d characters", maxGoalText)}
	}
	shouldWake := false
	g, err := r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if rec.Goal.Text == text {
			return errGoalUnchanged
		}
		rec.Goal.Text = text
		if rec.Tell == "" || rec.Tell == goalTellRecap || rec.Tell == goalTellPostFinish {
			rec.Tell = goalTellText
		}
		rec.toldIn = "" // a turn that runs now read the old words
		if rec.Goal.PausedAt == "" && rec.Goal.FinishedAt == "" {
			k := threadKey(machine, lead)
			sum, ok := r.summaryLocked(k)
			td := r.managed[k]
			pendingApproval := td != nil && hasHumanPendingApprovalLocked(td)
			if ok && !sum.Settled && r.active[k] == nil && sum.Status != "working" && sum.Status != "needs_you" &&
				!sum.WaitingBackground && sum.Hold == nil && sum.GoalHold == "" && !pendingApproval &&
				r.goalGateLocked(&sum) == "" {
				shouldWake = true
			}
		}
		return nil
	})
	if err == nil && shouldWake {
		_, _ = r.SendMessage(context.Background(), machine, lead, SendMessageRequest{Mode: "send", note: goalChangedNote})
	}
	return g, err
}

// isGoalLead reports whether threadID leads a goal on machine.
func (r *ThreadRunner) isGoalLead(machine, threadID string) bool {
	if strings.TrimSpace(threadID) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.goals[threadKey(machine, threadID)] != nil
}

// SetGoalWorkers changes who does the work from the next worker on. nil lets
// workers dynamically choose across healthy models again.
func (r *ThreadRunner) SetGoalWorkers(machine, lead string, w *GoalWorkers) (Goal, error) {
	if err := checkGoalWorkers(w); err != nil {
		return Goal{}, err
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if equalGoalWorkers(rec.Goal.Workers, w) {
			return errGoalUnchanged
		}
		rec.Goal.Workers = cloneGoalWorkers(w)
		if rec.Tell == "" || rec.Tell == goalTellRecap || rec.Tell == goalTellPostFinish {
			rec.Tell = goalTellText
		}
		rec.toldIn = ""
		return nil
	})
}

// SetGoalContext updates the goal's shared context (standing instructions,
// skills, focus files, attachments, and reference threads) so the lead and
// every future spawned worker inherit it.
func (r *ThreadRunner) SetGoalContext(machine, lead string, c *GoalContext) (Goal, error) {
	norm, err := checkGoalContext(c)
	if err != nil {
		return Goal{}, err
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if equalGoalContext(rec.Goal.Context, norm) {
			return errGoalUnchanged
		}
		rec.Goal.Context = cloneGoalContext(norm)
		if rec.Tell == "" || rec.Tell == goalTellRecap || rec.Tell == goalTellPostFinish {
			rec.Tell = goalTellText
		}
		rec.toldIn = ""
		return nil
	})
}

// GetGoalRoster returns the live capability & quota roster scoped to the goal's worker policy.
func (r *ThreadRunner) GetGoalRoster(ctx context.Context, machine, lead string) (GoalRoster, error) {
	g, err := r.GetGoal(machine, lead)
	if err != nil {
		return GoalRoster{}, err
	}
	var agents []AgentOption
	if r.models != nil {
		agents = r.models.DiscoverSWR(ctx)
	}
	accounts := r.Usage(machine)
	return buildGoalRoster(agents, accounts, g.Workers, time.Now()), nil
}

// goalWorkerContextPrefix returns the inherited [Goal context] prefix and any
// attachments for a spawned worker thread belonging to a goal.
func (r *ThreadRunner) goalWorkerContextPrefix(machine, threadID string) (string, []AttachmentRef) {
	r.mu.Lock()
	sum, ok := r.summaryLocked(threadKey(machine, threadID))
	if !ok || sum.GoalLead == "" || sum.GoalLead == threadID {
		r.mu.Unlock()
		return "", nil
	}
	rec := r.goals[threadKey(machine, sum.GoalLead)]
	if rec == nil || rec.Goal.Context == nil || rec.Goal.Context.IsEmpty() {
		r.mu.Unlock()
		return "", nil
	}
	gCtx := cloneGoalContext(rec.Goal.Context)
	workDir := sum.Worktree
	if workDir == "" && r.fleet != nil {
		workDir = r.fleet.LocalRepo()
	}
	homeDir := ""
	if r.models != nil {
		homeDir = r.models.homeDir
	}
	refThreads := make(map[string]ThreadSummary, len(gCtx.ThreadIDs))
	for _, tid := range gCtx.ThreadIDs {
		if refSum, ok := r.summaryLocked(threadKey(machine, tid)); ok {
			refThreads[tid] = refSum
		}
	}
	r.mu.Unlock()
	prefix := formatGoalContextBlock(gCtx, workDir, homeDir, refThreads, true)
	return prefix, gCtx.Attachments
}

// goalWorkers is the person's choice for a thread that starts another one, or
// nil when there is none.
func (r *ThreadRunner) goalWorkers(machine, from string) *GoalWorkers {
	r.mu.Lock()
	defer r.mu.Unlock()
	sum, ok := r.summaryLocked(threadKey(machine, from))
	if !ok || sum.GoalLead == "" {
		return nil
	}
	rec := r.goals[threadKey(machine, sum.GoalLead)]
	if rec == nil || rec.Goal.Workers == nil {
		return nil
	}
	return cloneGoalWorkers(rec.Goal.Workers)
}

// checkGoalWorkers reads a choice of workers from the person's client.
func checkGoalWorkers(w *GoalWorkers) error {
	if w == nil {
		return nil
	}
	w.Model = strings.TrimSpace(w.Model)
	if w.Mode != "" && w.Mode != GoalWorkerModeAuto && w.Mode != GoalWorkerModePool && w.Mode != GoalWorkerModePinned {
		return &goalBadRequest{"unknown worker mode"}
	}
	if len(w.Pool) > maxGoalWorkerPool {
		return &goalBadRequest{fmt.Sprintf("worker pool holds at most %d entries", maxGoalWorkerPool)}
	}
	for i := range w.Pool {
		e := &w.Pool[i]
		e.Family = strings.TrimSpace(e.Family)
		e.Model = strings.TrimSpace(e.Model)
		e.Label, _ = oneLine(e.Label)
		switch {
		case !isValidAgentKind(e.Agent):
			return &goalBadRequest{"unknown agent in worker pool"}
		case len(e.Family) > 80:
			return &goalBadRequest{"unknown model family in worker pool"}
		case len(e.Model) > 200:
			return &goalBadRequest{"unknown model in worker pool"}
		case e.Effort != "" && normalizeEffort(e.Effort) == "":
			return &goalBadRequest{"unknown effort in worker pool"}
		case utf8.RuneCountInString(e.Label) > maxGoalPoolLabel:
			return &goalBadRequest{"worker pool label is too long"}
		}
		e.Effort = normalizeEffort(e.Effort)
	}
	mode := w.effectiveMode()
	if mode == GoalWorkerModeAuto {
		w.Mode = GoalWorkerModeAuto
		w.Agent = ""
		w.Model = ""
		w.Effort = ""
		w.Pool = nil
		w.Strict = false
		return nil
	}
	if mode == GoalWorkerModePool {
		if len(w.Pool) == 0 {
			return &goalBadRequest{"worker pool needs at least one model or family"}
		}
		w.Mode = GoalWorkerModePool
		if w.Agent != "" && !isValidAgentKind(w.Agent) {
			return &goalBadRequest{"unknown agent for the workers"}
		}
		if w.Effort != "" {
			if normalizeEffort(w.Effort) == "" {
				return &goalBadRequest{"unknown effort for the workers"}
			}
			w.Effort = normalizeEffort(w.Effort)
		}
		return nil
	}
	// Legacy single-worker default or strict pin.
	switch {
	case !isValidAgentKind(w.Agent):
		return &goalBadRequest{"unknown agent for the workers"}
	case len(w.Model) > 200:
		return &goalBadRequest{"unknown model for the workers"}
	case w.Effort != "" && normalizeEffort(w.Effort) == "":
		return &goalBadRequest{"unknown effort for the workers"}
	}
	w.Effort = normalizeEffort(w.Effort)
	return nil
}

// PauseGoal shuts the goal's gate, and ResumeGoal opens it. Both leave a goal
// that is already there as it is.
func (r *ThreadRunner) PauseGoal(machine, lead string) (Goal, error) {
	g, err := r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		if rec.Goal.PausedAt != "" {
			return errGoalUnchanged
		}
		rec.Goal.PausedAt = now
		return nil
	})
	if err == nil {
		r.settleGoalHolds(context.Background(), machine)
	}
	return g, err
}

func (r *ThreadRunner) ResumeGoal(machine, lead string) (Goal, error) {
	stopped := false
	g, err := r.changeGoal(machine, lead, func(rec *goalRecord, _ string) error {
		if rec.Goal.PausedAt == "" {
			return errGoalUnchanged
		}
		rec.Goal.PausedAt = ""
		if stopped = rec.Stopped; stopped {
			rec.Stopped = false
			if rec.Tell == "" || rec.Tell == goalTellRecap || rec.Tell == goalTellPostFinish {
				rec.Tell, rec.toldIn = goalTellResumed, ""
			}
		}
		return nil
	})
	if err == nil {
		r.settleGoalHolds(context.Background(), machine)
		if stopped {
			// A lead that was told to wait goes on only when it is told to.
			r.tellLead(context.Background(), machine, lead, goalTellResumed, goalResumedNote)
		}
	}
	return g, err
}

// RemoveGoal forgets the goal. Its threads stay, and belong to no goal.
func (r *ThreadRunner) RemoveGoal(machine, lead string) error {
	k := threadKey(machine, lead)
	r.mu.Lock()
	if r.goals[k] == nil {
		r.mu.Unlock()
		return errGoalNotFound
	}
	changed := r.dropGoalLocked(machine, lead)
	r.mu.Unlock()
	r.saveGoal(machine, lead)
	r.publishGoalRemoved(machine, lead)
	for _, sum := range changed {
		r.publishSummary(sum)
	}
	r.settleGoalHolds(context.Background(), machine)
	return nil
}

// dropGoalLocked removes the goal and its marks on every thread that carried
// it. What waited at its gate starts nothing: the messages stay in each
// thread's queue, for the person to run or remove. A person removes a goal
// whose agents are out of hand, and must not set them all off by doing it.
func (r *ThreadRunner) dropGoalLocked(machine, lead string) []ThreadSummary {
	delete(r.goals, threadKey(machine, lead))
	var changed []ThreadSummary
	clear := func(sum *ThreadSummary) { sum.GoalLead, sum.GoalHold = "", "" }
	for k, td := range r.managed {
		if td.Machine == machine && td.GoalLead == lead {
			if sum, ok := r.changeSummaryLocked(k, clear); ok {
				changed = append(changed, sum)
			}
		}
	}
	for k, sum := range r.persistedIndex {
		if r.managed[k] == nil && sum.Machine == machine && sum.GoalLead == lead {
			if sum, ok := r.changeSummaryLocked(k, clear); ok {
				changed = append(changed, sum)
			}
		}
	}
	return changed
}

// forgetGoalThread is a thread's deletion as its goal sees it. A deleted lead
// takes the goal with it; any other thread leaves the goal's list.
func (r *ThreadRunner) forgetGoalThread(machine, id, goalLead string) {
	if goalLead == "" {
		return
	}
	if goalLead == id {
		if r.RemoveGoal(machine, id) != nil {
			r.saveGoal(machine, id) // no goal in memory: leave no file either
		}
		return
	}
	_, _ = r.changeGoal(machine, goalLead, func(rec *goalRecord, _ string) error {
		i := slices.Index(rec.Goal.ThreadIDs, id)
		if i < 0 {
			return errGoalUnchanged
		}
		rec.Goal.ThreadIDs = slices.Delete(rec.Goal.ThreadIDs, i, i+1)
		return nil
	})
}

// joinGoalLocked puts a new thread in the goal of the thread that started it.
// A worker's worker lands in the same goal: the mark it copies is its
// parent's, whoever the parent is.
func (r *ThreadRunner) joinGoalLocked(td *ThreadDetail) *Goal {
	// A subagent names its parent; a top-level thread names who spawned it.
	// Both kinds of child belong to the goal.
	spawnedBy := td.ParentThreadID
	if spawnedBy == "" {
		spawnedBy = td.SpawnedBy
	}
	if spawnedBy == "" || spawnedBy == td.ID {
		return nil
	}
	parent, ok := r.summaryLocked(threadKey(td.Machine, spawnedBy))
	if !ok || parent.GoalLead == "" {
		return nil
	}
	rec := r.goals[threadKey(td.Machine, parent.GoalLead)]
	if rec == nil || len(rec.Goal.ThreadIDs) >= maxGoalThreads {
		return nil
	}
	td.GoalLead = parent.GoalLead
	rec.Goal.goOn() // a new thread means the work goes on
	rec.Goal.ThreadIDs = append(rec.Goal.ThreadIDs, td.ID)
	rec.Goal.Revision++
	rec.Goal.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	rec.runtimeRev++
	g := r.snapshotGoalLocked(rec)
	sig, full := goalRuntimeSignatures(g.Runtime)
	rec.lastRuntimeSig = sig
	rec.lastRuntimeFull = full
	rec.lastRuntimePub = time.Now()
	return &g
}

// ---------- what the lead writes ----------

var goalStepStates = []string{"todo", "doing", "done", "blocked"}

// PutGoalSteps replaces the list of steps. A step keeps its id by the id sent
// or, without one, by its exact title.
func (r *ThreadRunner) PutGoalSteps(machine, lead string, req PutGoalStepsRequest) (Goal, error) {
	nowLine, n := oneLine(req.Now)
	if n > maxGoalNow {
		return Goal{}, refuseGoal("now has %d characters and holds at most %d: say where the goal stands in one sentence.", n, maxGoalNow)
	}
	var name *string
	if req.Name != nil {
		v, n := oneLine(*req.Name)
		if n > maxGoalName {
			return Goal{}, refuseGoal("name has %d characters and holds at most %d: use a few words.", n, maxGoalName)
		}
		name = &v
	}
	if len(req.Steps) > maxGoalSteps {
		return Goal{}, refuseGoal("You sent %d steps and a goal holds at most %d: join the small ones.", len(req.Steps), maxGoalSteps)
	}
	links, err := checkGoalLinks(req.Links)
	if err != nil {
		return Goal{}, err
	}
	if err := r.checkGoalProofs(context.Background(), machine, lead, req.Steps); err != nil {
		return Goal{}, err
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		g := &rec.Goal
		steps, err := r.checkGoalStepsLocked(g, req.Steps, now)
		if err != nil {
			return err
		}
		g.Steps = steps
		if name != nil {
			g.Name = *name
		}
		if nowLine != g.Now || g.NowAt == "" {
			g.Now, g.NowAt = nowLine, now
		}
		if links != nil {
			g.Links = *links
		}
		if hasOpenGoalSteps(steps) {
			g.goOn()
		}
		return nil
	})
}

func hasOpenGoalSteps(steps []GoalStep) bool {
	if len(steps) == 0 {
		return true
	}
	for _, s := range steps {
		if s.State != "done" {
			return true
		}
	}
	return false
}

// SetGoalNow updates goal.Now and goal.NowAt without touching steps or
// clearing finished_at (AX-5).
func (r *ThreadRunner) SetGoalNow(machine, lead, nowText string) (Goal, error) {
	nowLine, n := oneLine(nowText)
	if n == 0 || n > maxGoalNow {
		return Goal{}, refuseGoal("now has %d characters and needs 1 to %d: say where the goal stands in one sentence.", n, maxGoalNow)
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		g := &rec.Goal
		if g.Now == nowLine && g.NowAt != "" {
			return errGoalUnchanged
		}
		g.Now, g.NowAt = nowLine, now
		return nil
	})
}

// PatchGoalStep updates a single step matching by id or exact title, or appends
// a new step without wiping other steps. Optional now updates goal.Now too (AX-5).
func (r *ThreadRunner) PatchGoalStep(machine, lead string, req PatchGoalStepRequest) (Goal, error) {
	var nowLine *string
	if req.Now != nil {
		v, n := oneLine(*req.Now)
		if n > maxGoalNow {
			return Goal{}, refuseGoal("now has %d characters and holds at most %d: say where the goal stands in one sentence.", n, maxGoalNow)
		}
		nowLine = &v
	}
	reqID := strings.TrimSpace(req.ID)
	reqTitle, titleLen := oneLine(req.Title)
	if titleLen > maxGoalStepTitle {
		return Goal{}, refuseGoal("The title has %d characters and holds at most %d: shorten it and put the rest in note.", titleLen, maxGoalStepTitle)
	}
	if reqID == "" && reqTitle == "" {
		return Goal{}, refuseGoal("Name the step with id or title.")
	}

	k := threadKey(machine, lead)
	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, errGoalNotFound
	}
	idx := -1
	if reqID != "" {
		for i := range rec.Goal.Steps {
			if rec.Goal.Steps[i].ID == reqID {
				idx = i
				break
			}
		}
	}
	if idx < 0 && reqTitle != "" {
		for i := range rec.Goal.Steps {
			if rec.Goal.Steps[i].Title == reqTitle {
				idx = i
				break
			}
		}
	}
	if idx < 0 && reqID != "" && reqTitle == "" {
		r.mu.Unlock()
		return Goal{}, refuseGoal("No step has id %q: run show to list step ids, or pass title to add a new step.", reqID)
	}
	var cand GoalStepInput
	if idx >= 0 {
		ex := rec.Goal.Steps[idx]
		cand = GoalStepInput{
			ID:       ex.ID,
			Title:    ex.Title,
			State:    ex.State,
			ThreadID: ex.ThreadID,
			Proof:    ex.Proof,
			Note:     ex.Note,
		}
		if reqTitle != "" {
			cand.Title = reqTitle
		}
		if s := strings.TrimSpace(req.State); s != "" {
			cand.State = s
		}
		if req.ThreadID != nil {
			cand.ThreadID = *req.ThreadID
		}
		if req.Proof != nil {
			cand.Proof = *req.Proof
		}
		if req.Note != nil {
			cand.Note = *req.Note
		}
	} else {
		state := strings.TrimSpace(req.State)
		if state == "" {
			state = "todo"
		}
		cand = GoalStepInput{
			Title: reqTitle,
			State: state,
		}
		if req.ThreadID != nil {
			cand.ThreadID = *req.ThreadID
		}
		if req.Proof != nil {
			cand.Proof = *req.Proof
		}
		if req.Note != nil {
			cand.Note = *req.Note
		}
	}
	r.mu.Unlock()

	checkSlice := []GoalStepInput{cand}
	if err := r.checkGoalProofs(context.Background(), machine, lead, checkSlice); err != nil {
		return Goal{}, err
	}
	cand = checkSlice[0]

	return r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		g := &rec.Goal
		match := -1
		if cand.ID != "" {
			for i := range g.Steps {
				if g.Steps[i].ID == cand.ID {
					match = i
					break
				}
			}
		}
		if match < 0 && reqTitle != "" {
			for i := range g.Steps {
				if g.Steps[i].Title == reqTitle {
					match = i
					break
				}
			}
		}
		all := make([]GoalStepInput, 0, len(g.Steps)+1)
		for i, s := range g.Steps {
			if i == match {
				all = append(all, cand)
			} else {
				all = append(all, GoalStepInput{
					ID: s.ID, Title: s.Title, State: s.State,
					ThreadID: s.ThreadID, Proof: s.Proof, Note: s.Note,
				})
			}
		}
		if match < 0 {
			if len(all) >= maxGoalSteps {
				return refuseGoal("You already have %d steps and a goal holds at most %d: join the small ones.", len(all), maxGoalSteps)
			}
			all = append(all, cand)
		}
		steps, err := r.checkGoalStepsLocked(g, all, now)
		if err != nil {
			return err
		}
		g.Steps = steps
		if nowLine != nil && (*nowLine != g.Now || g.NowAt == "") {
			g.Now, g.NowAt = *nowLine, now
		}
		if hasOpenGoalSteps(steps) {
			g.goOn()
		}
		return nil
	})
}

// SettleGoalWorker settles an idle finished worker belonging to this goal so
// long multi-step goals stay within the open-spawned worker cap (AX-6).
func (r *ThreadRunner) SettleGoalWorker(ctx context.Context, machine, lead, workerRef string) (Goal, error) {
	ref := strings.TrimSpace(workerRef)
	if ref == "" {
		return Goal{}, refuseGoal("Name the worker thread with thread_id.")
	}
	k := threadKey(machine, lead)
	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return Goal{}, errGoalNotFound
	}
	workerID := r.goalThreadLocked(&rec.Goal, ref)
	if workerID == "" {
		ids := append([]string(nil), rec.Goal.ThreadIDs...)
		r.mu.Unlock()
		return Goal{}, refuseGoal("Thread %q does not belong to this goal: use one of %s.", ref, strings.Join(ids, ", "))
	}
	if workerID == lead {
		r.mu.Unlock()
		return Goal{}, refuseGoal("You cannot settle the goal's own lead thread; run finish when all steps are done.")
	}
	wk := threadKey(machine, workerID)
	sum, ok := r.summaryLocked(wk)
	if !ok {
		r.mu.Unlock()
		return Goal{}, errThreadNotFound
	}
	td := r.managed[wk]
	working := r.active[wk] != nil || sum.Status == "working" || sum.WaitingBackground
	needsYou := sum.Status == "needs_you" || (td != nil && hasHumanPendingApprovalLocked(td))
	hasQueue := td != nil && len(td.Queue) > 0
	alreadySettled := sum.Settled
	g := cloneGoal(&rec.Goal)
	r.mu.Unlock()

	switch {
	case working:
		return Goal{}, refuseGoal("Worker %s is still working; wait for it to finish before settling it.", workerID)
	case needsYou:
		return Goal{}, refuseGoal("Worker %s has a pending approval or question; wait for the person to answer before settling it.", workerID)
	case hasQueue:
		return Goal{}, refuseGoal("Worker %s still has queued messages waiting to run.", workerID)
	}
	if !alreadySettled {
		settled := true
		if _, err := r.UpdateThread(ctx, machine, workerID, UpdateThreadRequest{Settled: &settled}); err != nil {
			return Goal{}, err
		}
		if b := r.getRelayBridge(); b != nil {
			b.SyncIfStarted(ctx)
		}
	}
	if fresh, err := r.GetGoal(machine, lead); err == nil {
		return fresh, nil
	}
	return g, nil
}

// checkGoalLinks returns the links as the goal keeps them. The daemon does not
// open them: a page the machine serves may start and stop.
func checkGoalLinks(in *[]GoalLink) (*[]GoalLink, error) {
	if in == nil {
		return nil, nil
	}
	if len(*in) > maxGoalLinks {
		return nil, refuseGoal("You sent %d links and a goal holds at most %d: keep what the person should look at first.", len(*in), maxGoalLinks)
	}
	out := make([]GoalLink, 0, len(*in))
	for i, l := range *in {
		label, n := oneLine(l.Label)
		if n == 0 || n > maxGoalLinkLabel {
			return nil, refuseGoal("The label of link %d has %d characters and needs 1 to %d: name what the person sees there, such as \"Invoice page\".", i+1, n, maxGoalLinkLabel)
		}
		raw := strings.TrimSpace(l.URL)
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || len(raw) > maxGoalLinkURL {
			return nil, refuseGoal("The url of link %q is not an http or https address of at most %d characters: send the whole address.", label, maxGoalLinkURL)
		}
		out = append(out, GoalLink{Label: label, URL: raw})
	}
	return &out, nil
}

func (r *ThreadRunner) checkGoalStepsLocked(g *Goal, in []GoalStepInput, now string) ([]GoalStep, error) {
	byID := make(map[string]*GoalStep, len(g.Steps))
	byTitle := make(map[string]*GoalStep, len(g.Steps))
	for i := range g.Steps {
		byID[g.Steps[i].ID] = &g.Steps[i]
		byTitle[g.Steps[i].Title] = &g.Steps[i]
	}
	out := make([]GoalStep, 0, len(in))
	titles := make(map[string]bool, len(in))
	ids := make(map[string]bool, len(in))
	for i, s := range in {
		title, n := oneLine(s.Title)
		switch {
		case n == 0:
			return nil, refuseGoal("Step %d has no title: give each step a title.", i+1)
		case n > maxGoalStepTitle:
			return nil, refuseGoal("The title of step %d has %d characters and holds at most %d: shorten it and put the rest in note.", i+1, n, maxGoalStepTitle)
		case titles[title]:
			return nil, refuseGoal("Two steps have the title %q: give each step its own title.", title)
		}
		titles[title] = true
		state := strings.ToLower(strings.TrimSpace(s.State))
		if !slices.Contains(goalStepStates, state) {
			return nil, refuseGoal("Step %q has the state %q: use todo, doing, done or blocked.", title, s.State)
		}
		proof, n := oneLine(s.Proof)
		if n > maxGoalProof {
			return nil, refuseGoal("The proof of step %q has %d characters and holds at most %d: give one commit, pull request, URL or path.", title, n, maxGoalProof)
		}
		if state == "done" && proof == "" {
			return nil, refuseGoal("Step %q is done without proof: add proof (a commit, a pull request, a URL or a file path you checked yourself), or leave the step at doing.", title)
		}
		note, n := oneLine(s.Note)
		if n > maxGoalNote {
			return nil, refuseGoal("The note of step %q has %d characters and holds at most %d: shorten it.", title, n, maxGoalNote)
		}
		prev := byID[strings.TrimSpace(s.ID)]
		if prev == nil && strings.TrimSpace(s.ID) == "" {
			prev = byTitle[title]
		}
		if prev != nil && ids[prev.ID] {
			prev = nil
		}
		threadID := strings.TrimSpace(s.ThreadID)
		if threadID != "" && (prev == nil || prev.ThreadID != threadID) {
			member := r.goalThreadLocked(g, threadID)
			if member == "" {
				return nil, refuseGoal("Step %q names the thread %q, which this goal did not start: use one of %s, or leave thread_id out for work in your own thread.",
					title, threadID, strings.Join(g.ThreadIDs, ", "))
			}
			threadID = member
		}
		step := GoalStep{Title: title, State: state, ThreadID: threadID, Proof: proof, Note: note, ChangedAt: now}
		if prev != nil {
			step.ID = prev.ID
			if same := step; prev.ChangedAt != "" {
				same.ChangedAt = prev.ChangedAt
				// A done step stays done since then, whatever the lead rewords.
				if same == *prev || (state == "done" && prev.State == "done") {
					step = same
				}
			}
		} else {
			step.ID = "st-" + shortRandHex(4)
		}
		ids[step.ID] = true
		out = append(out, step)
	}
	return out, nil
}

// goalThreadLocked returns the goal's thread that the agent's word names: a
// thread id, or the id the relay's tools show for it.
func (r *ThreadRunner) goalThreadLocked(g *Goal, name string) string {
	for _, id := range g.ThreadIDs {
		if id == name || wsPeerID(id) == name {
			return id
		}
	}
	return ""
}

// AddGoalDecision writes down what the lead chose without asking, and why.
func (r *ThreadRunner) AddGoalDecision(machine, lead, what, why string) (Goal, error) {
	what, n := oneLine(what)
	if n == 0 || n > maxGoalWhat {
		return Goal{}, refuseGoal("what has %d characters and needs 1 to %d: say what you chose in one sentence.", n, maxGoalWhat)
	}
	why, n = oneLine(why)
	if n == 0 || n > maxGoalWhy {
		return Goal{}, refuseGoal("why has %d characters and needs 1 to %d: give the reason in a sentence or two.", n, maxGoalWhy)
	}
	return r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		g := &rec.Goal
		g.Decisions = slices.Insert(g.Decisions, 0, GoalDecision{ID: "dec-" + shortRandHex(4), At: now, What: what, Why: why})
		if len(g.Decisions) > maxGoalDecisions {
			g.Decisions = g.Decisions[:maxGoalDecisions]
		}
		return nil
	})
}

// leftToAgent is the decision a dismissed question leaves: a question that got
// no answer is not a yes, and the page must not lose that it was asked.
const leftToAgent = "You left this to the agent"

// addPersonDecision keeps the person's answer to a question as a decision of
// theirs: what they answered, and the question as the reason.
func (r *ThreadRunner) addPersonDecision(machine, lead string, ap PendingApproval) {
	type answer struct{ what, why string }
	var answers []answer
	add := func(what, why string) {
		what, _ = oneLine(what)
		why, _ = oneLine(why)
		if what != "" && why != "" {
			answers = append(answers, answer{cutRunes(what, maxGoalWhat), cutRunes(why, maxGoalWhy)})
		}
	}
	// Each question of a card is its own decision: one line for several would
	// lose which answer went with which question.
	for _, q := range ap.Questions {
		if ap.Status == "denied" {
			add(leftToAgent, q.Question)
		} else if a, ok := ap.Answers[q.ID]; ok {
			add(formatSingleQuestionAnswer(q, a, true), q.Question)
		}
	}
	if len(ap.Questions) == 0 && ap.Status != "denied" {
		add(ap.Answer, ap.Reason)
	}
	if len(answers) == 0 {
		return
	}
	_, _ = r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		g := &rec.Goal
		for _, a := range answers {
			g.Decisions = slices.Insert(g.Decisions, 0, GoalDecision{ID: "dec-" + shortRandHex(4), At: now, What: a.what, Why: a.why, By: "you"})
		}
		if len(g.Decisions) > maxGoalDecisions {
			g.Decisions = g.Decisions[:maxGoalDecisions]
		}
		return nil
	})
}

// cutRunes shortens s to n characters, the last of them an ellipsis.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// FinishGoalRequest is what the lead says as it finishes.
type FinishGoalRequest struct {
	Now     string `json:"now"`
	Tested  string `json:"tested,omitempty"`
	LeftOut string `json:"left_out,omitempty"`
}

// FinishGoal is the lead saying the goal is done. Idle worker threads stay
// open under the goal until the person archives the goal or explicitly settles
// a worker via SettleGoalWorker.
func (r *ThreadRunner) FinishGoal(machine, lead string, req FinishGoalRequest) (Goal, error) {
	nowLine, n := oneLine(req.Now)
	if n == 0 || n > maxGoalNow {
		return Goal{}, refuseGoal("now has %d characters and needs 1 to %d: say in one sentence what the person now has.", n, maxGoalNow)
	}
	tested, n := oneLine(req.Tested)
	if n > maxGoalAccount {
		return Goal{}, refuseGoal("tested has %d characters and holds at most %d: say what you ran and how it went.", n, maxGoalAccount)
	}
	leftOut, n := oneLine(req.LeftOut)
	if n > maxGoalAccount {
		return Goal{}, refuseGoal("left_out has %d characters and holds at most %d: name what the goal does not cover.", n, maxGoalAccount)
	}
	r.mu.Lock()
	sum, _ := r.summaryLocked(threadKey(machine, lead))
	r.mu.Unlock()
	branch := checkoutBranch(context.Background(), sum.Worktree)
	first := false
	g, err := r.changeGoal(machine, lead, func(rec *goalRecord, now string) error {
		g := &rec.Goal
		if len(g.Steps) == 0 {
			return refuseGoal("This goal has no steps: publish the steps you did, each with its proof, and then finish.")
		}
		var open []string
		for _, s := range g.Steps {
			if s.State != "done" {
				open = append(open, fmt.Sprintf("%q (%s)", s.Title, s.State))
			}
		}
		if len(open) > 0 {
			return refuseGoal("%d of %d steps are not done: %s. Finish them with proof, or take out a step that is no longer needed and record why with decide.",
				len(open), len(g.Steps), strings.Join(open, ", "))
		}
		// Said once: a lead with a reason to leave it there runs finish again.
		if rec.Branch != "" && branch != rec.Branch && !rec.branchSaid {
			rec.branchSaid = true
			at := "no branch"
			if branch != "" {
				at = branch
			}
			return refuseGoal("This checkout was on %s when the goal began and is on %s now. Put it back on %s, say in now which branch holds the work, and run finish again.", rec.Branch, at, rec.Branch)
		}
		g.Now, g.NowAt = nowLine, now
		g.Tested, g.LeftOut = tested, leftOut
		if g.FinishedAt == "" {
			g.FinishedAt = now
			first = true
		}
		if rec.Tell == "" || rec.Tell == goalTellRecap {
			rec.Tell, rec.toldIn = goalTellPostFinish, ""
		}
		return nil
	})
	if err == nil && first {
		r.mu.Lock()
		tell := r.onGoalNews
		r.mu.Unlock()
		if tell != nil {
			tell(machine, lead, "finished")
		}
	}
	return g, err
}

// ---------- the gate ----------

// goalGateLocked says why a turn nobody asked for may not start in this
// thread now: "paused", "reserve", or "" when it may.
func (r *ThreadRunner) goalGateLocked(sum *ThreadSummary) string {
	if sum.GoalLead == "" {
		return ""
	}
	rec := r.goals[threadKey(sum.Machine, sum.GoalLead)]
	if rec == nil {
		return ""
	}
	if rec.Goal.PausedAt != "" {
		return goalHoldPaused
	}
	// A goal whose lead the person archived starts nothing.
	if lead, ok := r.summaryLocked(threadKey(sum.Machine, sum.GoalLead)); !ok || lead.Settled {
		return goalHoldPaused
	}
	if r.usageReserve == nil {
		return ""
	}
	reserve := r.usageReserve(sum.Machine)
	if reserve <= 0 {
		return ""
	}
	now := time.Now()
	for _, w := range r.accounts[limitAccount(threadSummaryAgent(sum), sum.Model)].windows {
		// A window for one model says nothing about the others.
		if w.Window == "model" && w.Model != "" && !strings.Contains(strings.ToLower(sum.Model), strings.ToLower(w.Model)) {
			continue
		}
		if reset := parseRFC3339(w.ResetsAt); !reset.IsZero() && !reset.After(now) {
			continue // that window is over
		}
		if w.UsedPercent >= float64(100-reserve) {
			return goalHoldReserve
		}
	}
	return ""
}

// goalFinishedLocked reports whether the thread belongs to a goal its lead
// has finished.
func (r *ThreadRunner) goalFinishedLocked(sum *ThreadSummary) bool {
	if sum.GoalLead == "" {
		return false
	}
	rec := r.goals[threadKey(sum.Machine, sum.GoalLead)]
	return rec != nil && rec.Goal.FinishedAt != ""
}

// goalHoldsPeerLocked reports whether a message from another agent waits at
// the goal's gate instead of starting a turn, and marks the thread if so.
func (r *ThreadRunner) goalHoldsPeerLocked(td *ThreadDetail) (hold, full bool) {
	gate := r.goalGateLocked(&td.ThreadSummary)
	if gate == "" {
		return false, false
	}
	waiting := 0
	for _, q := range td.Queue {
		if q.PeerOrigin != nil {
			waiting++
		}
	}
	if waiting >= maxGoalHeldQueued {
		return true, true
	}
	td.GoalHold = gate
	return true, false
}

// queuedPeer reports whether an agent's message already waits in the
// thread's queue. A new one goes behind it, whatever the gate says now.
func queuedPeer(td *ThreadDetail) bool {
	return slices.ContainsFunc(td.Queue, func(q QueuedMessage) bool { return q.PeerOrigin != nil })
}

// nextQueuedLocked picks the queued message that may run next. While the
// goal's gate is shut that is the first one a person wrote; what agents sent
// keeps its place and its order.
func (r *ThreadRunner) nextQueuedLocked(td *ThreadDetail) int {
	// News of an ended turn that says nothing new is dropped here too, as it
	// is when it arrives.
	if slices.ContainsFunc(td.Queue, func(q QueuedMessage) bool { return r.emptyGoalWakeLocked(td, q.PeerOrigin, q.Text) }) {
		td.Queue = slices.DeleteFunc(slices.Clone(td.Queue), func(q QueuedMessage) bool { return r.emptyGoalWakeLocked(td, q.PeerOrigin, q.Text) })
	}
	if len(td.Queue) == 0 {
		td.GoalHold = ""
		return -1
	}
	gate := r.goalGateLocked(&td.ThreadSummary)
	if gate == "" {
		td.GoalHold = ""
		return 0
	}
	next := -1
	held := false
	for i, q := range td.Queue {
		if q.PeerOrigin != nil {
			held = true
		} else if next < 0 {
			next = i
		}
	}
	td.GoalHold = ""
	if held {
		td.GoalHold = gate
	}
	return next
}

// goalHoldWantedLocked is the goal_hold the thread should carry now.
func (r *ThreadRunner) goalHoldWantedLocked(sum *ThreadSummary, queue []QueuedMessage, loaded bool, now time.Time) string {
	gate := r.goalGateLocked(sum)
	if gate == "" {
		return ""
	}
	if holdWaits(sum) && !parseRFC3339(sum.Hold.ContinuesAt).After(now) {
		return gate // its own continue after a usage limit is due
	}
	if !loaded {
		// The queue of a thread nobody loaded is on disk; its mark says whether
		// something in it waits.
		if sum.GoalHold != "" {
			return gate
		}
		return ""
	}
	if slices.ContainsFunc(queue, func(q QueuedMessage) bool { return q.PeerOrigin != nil }) {
		return gate
	}
	return ""
}

// settleGoalHolds brings every thread's goal_hold in line with its goal's
// gate, and starts what waited at a gate that has opened: on resume, on a
// lower reserve, when the account's window drops or resets. A goal that is
// removed starts nothing (dropGoalLocked). It also drops a goal whose lead
// is gone. It runs on those changes
// and on the hold watch's tick, so a change nobody announced is found too.
func (r *ThreadRunner) settleGoalHolds(ctx context.Context, machine string) {
	now := time.Now()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	var gone []string
	for _, rec := range r.goals {
		if rec.Goal.Machine != machine {
			continue
		}
		if _, ok := r.summaryLocked(threadKey(machine, rec.Goal.LeadThreadID)); !ok {
			gone = append(gone, rec.Goal.LeadThreadID)
		}
	}
	// A thread nobody loaded that waits at an open gate is loaded to start it.
	var load []string
	for k, sum := range r.persistedIndex {
		if r.managed[k] == nil && !r.deleted[k] && sum.Machine == machine && sum.GoalHold != "" &&
			r.goalHoldWantedLocked(&sum, nil, false, now) == "" {
			load = append(load, sum.ID)
		}
	}
	r.mu.Unlock()
	for _, lead := range gone {
		_ = r.RemoveGoal(machine, lead)
	}
	for _, id := range load {
		_, _ = r.ensureManagedThread(ctx, machine, id)
	}

	// A turn starts under the guards a sent message meets: not in a worktree
	// that is being rewound, and after the turn before it has unwound.
	r.mu.Lock()
	var waiting []*ThreadDetail
	for k, td := range r.managed {
		if td.Machine == machine && !r.deleted[k] && td.GoalHold != "" {
			waiting = append(waiting, td)
		}
	}
	r.mu.Unlock()
	tops := make(map[*ThreadDetail]string, len(waiting))
	for _, td := range waiting {
		tops[td] = r.threadWorktreeTop(ctx, machine, td)
	}

	type started struct {
		id   string
		next *promotedTurn
	}
	var changed []ThreadSummary
	var starts []started
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	// The longest wait first, so the stagger does not pick by chance.
	sort.Slice(waiting, func(a, b int) bool {
		qa, qb := waiting[a].Queue, waiting[b].Queue
		if len(qa) > 0 && len(qb) > 0 && qa[0].CreatedAt != qb[0].CreatedAt {
			return qa[0].CreatedAt < qb[0].CreatedAt
		}
		return waiting[a].ID < waiting[b].ID
	})
	order := waiting
	for k, td := range r.managed {
		if td.Machine == machine && !r.deleted[k] && td.GoalHold == "" && td.GoalLead != "" {
			order = append(order, td)
		}
	}
	for _, td := range order {
		k := threadKey(machine, td.ID)
		if r.managed[k] != td || r.deleted[k] {
			continue
		}
		was := td.GoalHold
		want := r.goalHoldWantedLocked(&td.ThreadSummary, td.Queue, true, now)
		if was == want {
			continue
		}
		// The gate opened. A thread a usage limit holds goes on through that
		// hold's own continue; any other starts the first message that waited.
		starts1 := want == "" && r.active[k] == nil && td.Hold == nil && !td.Settled && len(td.Queue) > 0
		if starts1 {
			top := tops[td]
			if top != "" && r.rewindingWorktrees[top] {
				continue // looked at again on the next tick
			}
			// Threads of one account start apart, as they do after a usage
			// limit: the first finds out whether the account has room.
			account := limitAccount(threadAgent(td), td.Model)
			if last, ok := r.holdStarted[account]; ok && now.Sub(last) < r.goalStagger && !now.Before(last) {
				continue
			}
			td.GoalHold = ""
			if next := r.promoteQueuedLocked(k, td, top); next != nil {
				next.prevDone = r.cancelling[k]
				delete(r.cancelling, k)
				r.holdStarted[account] = now
				r.markPersistDirtyLocked(machine, td.ID)
				starts = append(starts, started{td.ID, next})
				continue
			}
		}
		td.GoalHold = want
		r.markPersistDirtyLocked(machine, td.ID)
		changed = append(changed, td.ThreadSummary)
	}
	for k, sum := range r.persistedIndex {
		if r.managed[k] != nil || r.deleted[k] || sum.Machine != machine || (sum.GoalHold == "" && sum.GoalLead == "") {
			continue
		}
		if want := r.goalHoldWantedLocked(&sum, nil, false, now); want != sum.GoalHold {
			sum.GoalHold = want
			r.persistedIndex[k] = sum
			r.markIndexDirtyLocked()
			changed = append(changed, sum)
		}
	}
	r.mu.Unlock()
	for _, sum := range changed {
		r.publishSummary(sum)
	}
	for _, s := range starts {
		r.runPromotedTurn(machine, s.id, s.next)
	}
}

// ---------- what the lead reads ----------

// goalTurnPrompt is what the agent reads for the lead's turn when the daemon
// has something to tell it: the brief once, or the goal's new words. note is
// the system note the turn takes. The note stays owed until a turn that
// carried it ends well (goalToldLocked): a first turn that fails, or runs
// again in its place, must not lose the brief.
func (r *ThreadRunner) goalTurnPromptLocked(machine, threadID, turnID, prompt string) (text, note string) {
	rec := r.goals[threadKey(machine, threadID)]
	// The CLI sees a slash command only at the very start of a message, so the
	// note waits for the turn after it.
	if rec == nil || rec.Tell == "" || slashCommandRe.MatchString(strings.TrimSpace(prompt)) {
		return prompt, ""
	}
	if rec.Tell == goalTellPostFinish && rec.Goal.FinishedAt == "" {
		rec.Tell, rec.toldIn = "", ""
		return prompt, ""
	}
	tell, goalText := rec.Tell, rec.Goal.Text
	rec.toldIn = turnID
	cmd := r.goalCommand
	if cmd == "" {
		cmd = "repose-workspace goal"
	}
	var b strings.Builder
	var agents []AgentOption
	if r.models != nil {
		agents = r.models.Snapshot()
	}
	accounts := r.usageLocked(machine, time.Now())
	roster := buildGoalRoster(agents, accounts, rec.Goal.Workers, time.Now())
	workDir := ""
	if td := r.managed[threadKey(machine, threadID)]; td != nil {
		workDir = td.Worktree
	}
	if workDir == "" && r.fleet != nil {
		workDir = r.fleet.LocalRepo()
	}
	homeDir := ""
	if r.models != nil {
		homeDir = r.models.homeDir
	}
	var refThreads map[string]ThreadSummary
	if rec.Goal.Context != nil && len(rec.Goal.Context.ThreadIDs) > 0 {
		refThreads = make(map[string]ThreadSummary, len(rec.Goal.Context.ThreadIDs))
		for _, tid := range rec.Goal.Context.ThreadIDs {
			if s, ok := r.summaryLocked(threadKey(machine, tid)); ok {
				refThreads[tid] = s
			}
		}
	}
	ctxBlock := formatGoalContextBlock(rec.Goal.Context, workDir, homeDir, refThreads, false)
	policyBlock := formatGoalPolicyBlock(rec.Goal.Policy)
	switch tell {
	case goalTellBrief:
		b.WriteString(goalBriefWithRoster(cmd, threadID, r.startTool.known(), roster.Text, ctxBlock+policyBlock))
		b.WriteString(goalText)
		note = goalStartedNote
	case goalTellText:
		b.WriteString(goalChangedBrief)
		b.WriteString(goalText)
		if roster.Text != "" {
			b.WriteByte('\n')
			b.WriteString(roster.Text)
		}
		if ctxBlock != "" {
			b.WriteString(ctxBlock)
		}
		if policyBlock != "" {
			b.WriteString(policyBlock)
		}
		note = goalChangedNote
	default:
		var words string
		if words, note = r.goalTellWordsLocked(rec, cmd, threadID); words == "" {
			return prompt, ""
		}
		b.WriteString(words)
		if strings.TrimSpace(prompt) != "" {
			note = "" // the turn has words of its own to show
		}
	}
	if strings.TrimSpace(prompt) != "" && strings.TrimSpace(prompt) != goalText {
		b.WriteString("\n\nThe message that came with this note:\n\n")
		b.WriteString(prompt)
	}
	return b.String(), note
}

// goalTellKey names what the lead is owed: another note, or other words of the
// goal, have another key.
func goalTellKey(rec *goalRecord) string {
	sum := sha256.Sum256([]byte(rec.Tell + "\x00" + rec.Goal.Text))
	return hex.EncodeToString(sum[:8])
}

// goalToldLocked is a turn of the lead ending well. It reports whether the
// daemon's note went with it, so that the caller saves the goal.
func (r *ThreadRunner) goalToldLocked(machine, threadID, turnID string, act *activeRun) bool {
	rec := r.goals[threadKey(machine, threadID)]
	if rec != nil {
		rec.Restarts = 0
	}
	// A message that went into the live session gave the run a new turn; the
	// note went with an earlier turn of the same run.
	if rec == nil || rec.Tell == "" || (rec.toldIn != turnID && (act == nil || !act.ownedTurns[rec.toldIn])) {
		return false
	}
	if rec.Tell == goalTellRestarted {
		rec.Cut = nil
	}
	if rec.Tell == goalTellBlackboard {
		rec.HandoffNote = ""
	}
	rec.Tell, rec.toldIn = "", ""
	return true
}

const goalChangedBrief = `[Repose] The person changed the words of the goal you lead. Read them again, change the steps where they no longer fit, and record what you dropped with decide. The goal now reads:

`

// goalBrief is kept for callers/tests without live model discovery.
func goalBrief(cmd, threadID, startTool string, workers *GoalWorkers) string {
	roster := buildGoalRoster(nil, nil, workers, time.Now())
	return goalBriefWithRoster(cmd, threadID, startTool, roster.Text, "")
}

// goalBriefWithRoster is the daemon's note to a new lead. It goes out once,
// ahead of the person's words, and the thread shows it as the daemon's.
func goalBriefWithRoster(cmd, threadID, startTool, rosterText, ctxBlock string) string {
	worker := "Do big and parallel work yourself too, one step after the other: nothing on this machine starts another thread. Leave finished workers open under the goal; only use settle-worker to free a slot."
	switch startTool {
	case relaymcp.ToolDelegate:
		worker = "Spawn workers for big or parallel work: " + startTool + " with top_level true (notify defaults true), new_worktree true for parallel writes, and agent/model/effort matched to step difficulty from the roster. Leave finished workers open under the goal; only use settle-worker to free a slot."
	case relaymcp.ToolSpawn:
		worker = "Spawn workers for big or parallel work: " + startTool + " with notify true, new_worktree true for parallel writes, and agent/model/effort matched to step difficulty from the roster. Leave finished workers open under the goal; only use settle-worker to free a slot."
	}
	c := cmd + " %s --thread " + threadID
	return `[Repose] You lead a goal in this thread. The goal is at the end in the person's words; never change them. Keep steps and decisions true.

Commands (REPOSE_THREAD_ID and REPOSE_GOAL_LEAD are set):

  ` + fmt.Sprintf(c, "steps") + ` <<'EOF'
  {"name": "short name", "now": "status", "steps": [{"title": "...", "state": "todo"}], "links": [{"label": "App", "url": "http://localhost:5173"}]}
  EOF
  ` + fmt.Sprintf(c, "step") + ` (--id ID | --title T) --state doing|done|blocked [--proof P] [--note N] [--thread-id T] [--now S]
  ` + fmt.Sprintf(c, "now") + ` "status"
  ` + fmt.Sprintf(c, "wave") + ` --wait-for ID1,ID2 [--label "Wave 1"] [--wake-on all_done|any_done]
  ` + fmt.Sprintf(c, "check") + ` --name "Tests" --cmd "go test ./..." [--worktree PATH]
  ` + fmt.Sprintf(c, "handoff") + ` [--note "next wave summary"]
  ` + fmt.Sprintf(c, "settle-worker") + ` WORKER_ID
  ` + fmt.Sprintf(c, "roster") + `
  ` + fmt.Sprintf(c, "decide") + ` --what "choice" --why "reason"
  ` + fmt.Sprintf(c, "finish") + ` --now "what changed" --tested "checks" --left-out "gaps"
  ` + fmt.Sprintf(c, "show") + ` --pretty

Use steps to publish/reorder, step or now for single updates, and roster for live models/quotas. links (<=6, optional) are openable URLs.
` + rosterText + ctxBlock + `
How to lead:

1. Read first in this project only. Decide missing done criteria, then publish steps as user outcomes.
2. ` + worker + `
3. Give each worker the job, done criteria, proof, commit rule, and report-to-you rule (<3000 chars). Set its thread_id on its step.
4. End your turn; reports wake you. Never poll.
5. Merge work (or open a PR), run tests, remove merged worktrees, and keep this checkout on its branch.
6. Write done notes in plain English. Proof must be a PR, URL, changed file, goal commit, or "verified: ..." / "report: ..." / "decision: ...".
7. Update steps and now on changes or answers.
8. Record defaults with decide. Ask before data loss, secrets, spend, public/irreversible actions, or goal changes. Run show --pretty first.
9. Run finish when all steps are done.
10. To expand an active or finished goal, append steps with ` + "`" + cmd + ` step --title "..." --state doing` + "`" + ` (reopens automatically) and finish again. For follow-up questions on a finished goal, answer concisely without touching steps so the finished state stays intact.

The goal, in the person's words:

`
}

// usageChangedForGoals looks at the gates again after an account said
// something new. Without a goal there is no gate.
func (r *ThreadRunner) usageChangedForGoals(machine string) {
	r.mu.Lock()
	n := len(r.goals)
	r.mu.Unlock()
	if n > 0 {
		go r.settleGoalHolds(context.Background(), machine)
	}
}
