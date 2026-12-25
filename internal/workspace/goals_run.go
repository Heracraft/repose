package workspace

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/relaymcp"
)

// What a goal needs to keep going without anyone at the screen: a chain of
// reports that does not run out, no turn for news the lead already has, a
// Stop that stops the goal, a start again after a restart or a stall, and one
// alert for a goal in place of one for each turn (DECISIONS I-2652).

const (
	goalResumedNote   = "Goal resumed"
	goalRestartedNote = "Goal goes on after a restart"
	goalNudgeNote     = "Repose asked it to go on"

	goalTellResumed   = "resumed"
	goalTellRestarted = "restarted"
	goalTellNudge     = "nudge"
	goalTellRecap     = "recap"

	// goalHopReset is how long after a report the lead's chain starts anew:
	// guestd counts the report's hop once its delivery has returned.
	goalHopReset = time.Second
	// goalNudgeAfter and goalAlertAfter are how long a goal with open steps has
	// nothing running before the lead is asked to go on, and before the person
	// hears of it.
	goalNudgeAfter = 30 * time.Second
	goalAlertAfter = 90 * time.Second
	// goalRestartDelay is how long after a start the cut goals go on.
	goalRestartDelay = 5 * time.Second
	// maxGoalRestarts bounds how often a goal goes on by itself after restarts
	// that no ended turn of the lead came between.
	maxGoalRestarts = 3
)

// isDaemonNote reports whether a turn's words are the daemon's alone, so its
// prompt is empty and the note stands in its place.
func isDaemonNote(note string) bool {
	return note == continueTurnNote || note == goalResumedNote || note == goalRestartedNote || note == goalNudgeNote
}

// goalStall is what the watch knows about a goal in which nothing runs.
type goalStall struct {
	since   time.Time
	nudged  int  // done steps at the last nudge, plus one; 0 is none yet
	alerted bool // the person has heard of this stall
}

// ---------- the chain of reports ----------

// restartGoalChain tells guestd that the lead's turn starts a new chain of
// messages. guestd counts each delivery as a hop and refuses the seventh, so
// that two agents cannot talk for ever; a lead that hears from its own workers
// would run into that after three reports. What bounds a goal is the relay's
// messages and spawns an hour, the pause and the reserve.
func (r *ThreadRunner) restartGoalChain(machine, threadID, turnID string, origin *PeerOrigin) {
	if origin == nil {
		return
	}
	time.AfterFunc(goalHopReset, func() {
		k := threadKey(machine, threadID)
		r.mu.Lock()
		act := r.active[k]
		lead, ok := r.summaryLocked(k)
		from, known := r.summaryLocked(threadKey(machine, origin.FromThreadID))
		own := ok && known && lead.GoalLead == threadID && from.GoalLead == threadID &&
			act != nil && act.turnID == turnID && !r.closed
		r.mu.Unlock()
		if own && r.tellOnce(machine, threadID, "hops-"+turnID) {
			r.notifyRelayTurn(machine, threadID, "prompt", "working", "")
		}
	})
}

// emptyGoalWakeLocked reports whether the news of an ended turn tells a
// goal's thread nothing: the lead's own turn ended, or the thread that ended
// has just sent its report. An error, a question and a turn that ended with no
// report still wake.
func (r *ThreadRunner) emptyGoalWakeLocked(td *ThreadDetail, origin *PeerOrigin) bool {
	if origin == nil || !origin.IsWake || origin.WakeKind != relay.KindTurnEnded || td.GoalLead == "" {
		return false
	}
	if r.goalFinishedLocked(&td.ThreadSummary) {
		return true
	}
	if origin.FromThreadID == "" {
		return false
	}
	if td.GoalLead == origin.FromThreadID && td.ID != td.GoalLead {
		return true
	}
	from := r.managed[threadKey(td.Machine, origin.FromThreadID)]
	if from == nil || from.GoalLead == "" || len(from.Turns) == 0 {
		return false
	}
	last := from.Turns[len(from.Turns)-1]
	if !endsWithReport(last) {
		return false // it went on working after it wrote, or never wrote
	}
	sent := func(p *PeerOrigin, at string) bool {
		return p != nil && !p.IsWake && p.FromThreadID == origin.FromThreadID && at >= last.CreatedAt
	}
	for i := len(td.Turns) - 1; i >= 0 && td.Turns[i].CreatedAt >= last.CreatedAt; i-- {
		if sent(td.Turns[i].PeerOrigin, td.Turns[i].CreatedAt) {
			return true
		}
	}
	return slices.ContainsFunc(td.Queue, func(q QueuedMessage) bool { return sent(q.PeerOrigin, q.CreatedAt) })
}

// endsWithReport reports whether the last thing the turn did with a tool was
// to send a message to another agent.
func endsWithReport(t Turn) bool {
	for i := len(t.Steps) - 1; i >= 0; i-- {
		st := t.Steps[i]
		if st.Kind == "think" {
			continue
		}
		label := strings.ToLower(st.Label)
		return st.Status != "error" && (strings.Contains(label, "agent_send") || strings.Contains(label, "agent send"))
	}
	return false
}

// ---------- stop, resume, restart, stall ----------

// StopGoalLead pauses the goal a stopped thread leads. A person who stops the
// lead means the goal: before this, the next report woke a lead that had been
// told to wait, and the goal stood still with no word of why.
func (r *ThreadRunner) StopGoalLead(machine, threadID string) {
	_, err := r.changeGoal(machine, threadID, func(rec *goalRecord, now string) error {
		if rec.Goal.PausedAt != "" || rec.Goal.FinishedAt != "" {
			return errGoalUnchanged
		}
		rec.Goal.PausedAt = now
		rec.Stopped = true
		return nil
	})
	if err == nil {
		r.settleGoalHolds(context.Background(), machine)
	}
}

// leadRunning reports whether the thread leads a goal and a turn of it runs.
func (r *ThreadRunner) leadRunning(machine, threadID string) bool {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.goals[k] != nil && r.active[k] != nil
}

// tellLead owes the lead a note from the daemon and starts a turn to carry
// it, unless a turn that will carry it runs already.
func (r *ThreadRunner) tellLead(ctx context.Context, machine, lead, tell, note string) {
	k := threadKey(machine, lead)
	r.mu.Lock()
	rec := r.goals[k]
	if rec == nil {
		r.mu.Unlock()
		return
	}
	if rec.Tell == "" || rec.Tell == goalTellRecap {
		rec.Tell, rec.toldIn = tell, ""
	}
	busy := r.active[k] != nil
	r.mu.Unlock()
	r.saveGoal(machine, lead)
	if !busy {
		_, _ = r.SendMessage(ctx, machine, lead, SendMessageRequest{Mode: "send", note: note})
	}
}

// goalTellWordsLocked is what the lead reads for a note that is not the brief
// and not the goal's new words.
func (r *ThreadRunner) goalTellWordsLocked(rec *goalRecord, cmd, lead string) (text, note string) {
	show := "Run `" + cmd + " show --thread " + lead + "` to read the goal, your steps and what was decided."
	switch rec.Tell {
	case goalTellResumed:
		return "[Repose] The person stopped you and has now resumed the goal. " + show + " Then go on with it.", goalResumedNote
	case goalTellRestarted:
		words := "[Repose] Workspace restarted on this machine and cut the turns that ran."
		if len(rec.Cut) > 0 {
			words += " Cut in the middle: " + strings.Join(rec.Cut, ", ") + ". A question one of them had asked is gone too."
		}
		return words + " " + show + " Check what is committed, send each cut worker on with " + relaymcp.ToolSend + " or start it again, and go on. Do not redo work that is done.", goalRestartedNote
	case goalTellNudge:
		return "[Repose] Nothing runs in this goal and steps are open. " + show +
			" Go on with the next one. If you need the person, ask with your question tool. If a step cannot be done, mark it blocked and say in note what it needs.", goalNudgeNote
	case goalTellRecap:
		return "[Repose] Your context was compacted. You lead a goal in this thread. " + show +
			" Report with steps, decide and finish, mark a step done only with proof you checked, and leave the work of a big step to a worker.", ""
	}
	return "", ""
}

// recapGoalLocked owes the lead a short reminder once its context has been
// compacted: the brief went with the context, the goal did not.
func (r *ThreadRunner) recapGoalLocked(machine, threadID string) {
	if rec := r.goals[threadKey(machine, threadID)]; rec != nil && rec.Tell == "" && rec.Goal.FinishedAt == "" {
		rec.Tell, rec.toldIn = goalTellRecap, ""
	}
}

// saveRecap keeps an owed reminder where the next daemon finds it.
func (r *ThreadRunner) saveRecap(machine, threadID string) {
	r.mu.Lock()
	rec := r.goals[threadKey(machine, threadID)]
	owed := r.held != nil && rec != nil && rec.Tell == goalTellRecap
	r.mu.Unlock()
	if owed {
		r.saveGoal(machine, threadID)
	}
}

// continueCutGoals starts the leads of goals whose turns the last exit of the
// daemon cut. It runs once, when the runner has read its files.
func (r *ThreadRunner) continueCutGoals(ctx context.Context) {
	machine := r.fleet.LocalSlug()
	r.mu.Lock()
	cut := r.cutAtExit
	r.cutAtExit = nil
	byLead := make(map[string][]string)
	for _, id := range cut {
		sum, ok := r.summaryLocked(threadKey(machine, id))
		if !ok || sum.GoalLead == "" || sum.Settled {
			continue
		}
		rec := r.goals[threadKey(machine, sum.GoalLead)]
		lead, ok := r.summaryLocked(threadKey(machine, sum.GoalLead))
		if rec == nil || !ok || lead.Settled || rec.Goal.PausedAt != "" || rec.Goal.FinishedAt != "" || rec.Restarts >= maxGoalRestarts {
			continue
		}
		byLead[sum.GoalLead] = append(byLead[sum.GoalLead], id)
	}
	for lead, ids := range byLead {
		rec := r.goals[threadKey(machine, lead)]
		rec.Restarts++
		rec.Cut = ids
	}
	r.mu.Unlock()
	for lead := range byLead {
		r.tellLead(ctx, machine, lead, goalTellRestarted, goalRestartedNote)
	}
}

// goalQuietLocked reports whether a goal has work left and nothing in it runs,
// waits for its turn, or waits for the person.
func (r *ThreadRunner) goalQuietLocked(rec *goalRecord) bool {
	g := &rec.Goal
	if g.PausedAt != "" || g.FinishedAt != "" {
		return false
	}
	lead, ok := r.summaryLocked(threadKey(g.Machine, g.LeadThreadID))
	if !ok || lead.Settled {
		return false
	}
	for _, id := range g.ThreadIDs {
		k := threadKey(g.Machine, id)
		sum, ok := r.summaryLocked(k)
		if !ok || sum.Settled {
			continue
		}
		if r.active[k] != nil || sum.Status == "working" || sum.Status == "needs_you" || sum.WaitingBackground ||
			sum.GoalHold != "" || sum.Hold != nil {
			return false
		}
		if td := r.managed[k]; td != nil && (len(td.Queue) > 0 || hasPendingApprovalLocked(td)) {
			return false
		}
	}
	return true
}

// watchGoalStalls looks for goals in which nothing runs while steps are open.
// The lead is asked once to go on; it is asked again only after another step
// is done, so a lead that has nothing to say cannot be kept talking. A goal
// that still stands is one alert to the person.
func (r *ThreadRunner) watchGoalStalls(ctx context.Context, now time.Time) {
	machine := r.fleet.LocalSlug()
	var nudge, stopped []string
	r.mu.Lock()
	for k, rec := range r.goals {
		if rec.Goal.Machine != machine {
			continue
		}
		st := r.goalStalls[k]
		if !r.goalQuietLocked(rec) {
			if st != nil {
				st.since, st.alerted = time.Time{}, false
			}
			continue
		}
		if st == nil {
			// First seen, so it may have stood still since before this start:
			// the clock starts now, and the person has heard already.
			st = &goalStall{alerted: !r.goalsWatched}
			r.goalStalls[k] = st
		}
		if st.since.IsZero() {
			st.since = now
			continue
		}
		done, blocked := 0, 0
		for _, s := range rec.Goal.Steps {
			switch s.State {
			case "done":
				done++
			case "blocked":
				blocked++
			}
		}
		quiet := now.Sub(st.since)
		open := len(rec.Goal.Steps) - done
		if quiet >= r.goalNudgeAfter && st.nudged != done+1 && !st.alerted && (open == 0 || open > blocked) {
			st.nudged = done + 1
			st.since = now
			nudge = append(nudge, rec.Goal.LeadThreadID)
			continue
		}
		if quiet >= r.goalAlertAfter && !st.alerted {
			st.alerted = true
			stopped = append(stopped, rec.Goal.LeadThreadID)
		}
	}
	r.goalsWatched = true
	for k := range r.goalStalls {
		if r.goals[k] == nil {
			delete(r.goalStalls, k)
		}
	}
	tell := r.onGoalNews
	r.mu.Unlock()
	for _, lead := range nudge {
		r.tellLead(ctx, machine, lead, goalTellNudge, goalNudgeNote)
	}
	if tell != nil {
		for _, lead := range stopped {
			tell(machine, lead, "stopped")
		}
	}
}

// inOpenGoal reports whether the thread works in a goal, where a turn that
// ends is not news to the person.
func (r *ThreadRunner) inOpenGoal(machine, threadID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	sum, ok := r.summaryLocked(threadKey(machine, threadID))
	return ok && sum.GoalLead != "" && r.goals[threadKey(machine, sum.GoalLead)] != nil
}

// ---------- proof ----------

var (
	proofCommitRe = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	proofURLRe    = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)
	proofPRRe     = regexp.MustCompile(`(?i)(?:^|\s|\(|pr\s?|pull request\s?)#(\d{1,7})\b`)
)

// checkGoalProofs reads the proof of each done step and leaves what the person
// can open: a commit this project has, a pull request, a URL, or a file that
// changed since the goal began. What else the lead wrote there becomes the
// step's note. Proof that names none of them is refused: "tests pass" is a
// claim, and the page would show it as evidence.
func (r *ThreadRunner) checkGoalProofs(ctx context.Context, machine, lead string, steps []GoalStepInput) error {
	r.mu.Lock()
	rec := r.goals[threadKey(machine, lead)]
	if rec == nil || !r.fleet.IsLocal(machine) {
		r.mu.Unlock()
		return nil
	}
	began := parseRFC3339(rec.Goal.CreatedAt)
	known := make(map[string]bool, len(rec.Goal.Steps))
	for _, s := range rec.Goal.Steps {
		if s.State == "done" {
			known[s.Proof] = true
		}
	}
	var dirs []string
	for _, id := range rec.Goal.ThreadIDs {
		sum, ok := r.summaryLocked(threadKey(machine, id))
		if ok && sum.Worktree != "" && !slices.Contains(dirs, sum.Worktree) {
			dirs = append(dirs, sum.Worktree)
		}
	}
	r.mu.Unlock()
	if root := r.fleet.LocalRepo(); root != "" && !slices.Contains(dirs, root) {
		dirs = append(dirs, root)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for i := range steps {
		s := &steps[i]
		proof, _ := oneLine(s.Proof)
		if !strings.EqualFold(strings.TrimSpace(s.State), "done") || proof == "" || known[proof] {
			continue
		}
		found := findProof(ctx, proof, dirs, began)
		if found == "" {
			title, _ := oneLine(s.Title)
			return refuseGoal("The proof of step %q names nothing the person can open. Give one commit id this project has, one pull request, one URL, or the path of a file that changed since the goal began. Put anything else in note.", title)
		}
		if found != proof && strings.TrimSpace(s.Note) == "" && len(strings.Fields(proof)) > 2 {
			s.Note = cutRunes(proof, maxGoalNote)
		}
		s.Proof = found
	}
	return nil
}

func findProof(ctx context.Context, proof string, dirs []string, began time.Time) string {
	if u := proofURLRe.FindString(proof); u != "" {
		return strings.TrimRight(u, ".,;)")
	}
	for _, sha := range proofCommitRe.FindAllString(strings.ToLower(proof), 8) {
		for _, dir := range dirs {
			if out, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "--short", sha+"^{commit}"); err == nil {
				return strings.TrimSpace(out)
			}
		}
	}
	if m := proofPRRe.FindStringSubmatch(proof); m != nil {
		return "#" + m[1]
	}
	for _, word := range strings.Fields(proof) {
		word = strings.Trim(word, "`'\"(),;")
		if i := strings.IndexByte(word, ':'); i > 0 {
			word = word[:i] // path:line
		}
		if word == "" || !strings.ContainsAny(word, "./") {
			continue
		}
		for _, dir := range dirs {
			full := word
			if !filepath.IsAbs(full) {
				full = filepath.Join(dir, word)
			}
			rel, err := filepath.Rel(dir, full)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				continue
			}
			st, err := os.Stat(full)
			// A second of slack: the file system's clock and the goal's are read apart.
			if err == nil && st.Mode().IsRegular() && !st.ModTime().Before(began.Add(-time.Second)) {
				return rel
			}
		}
	}
	return ""
}

// checkoutHead is the commit a checkout is at, or "" when it has none.
func checkoutHead(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	out, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// goalRange is the checkout of a goal's lead and the commit it began at.
func (r *ThreadRunner) goalRange(machine, lead string) (dir, base string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.goals[threadKey(machine, lead)]
	if rec == nil {
		return "", "", errGoalNotFound
	}
	sum, _ := r.summaryLocked(threadKey(machine, lead))
	return sum.Worktree, rec.Base, nil
}

// checkoutBranch is the branch a checkout is on, or "" on none.
func checkoutBranch(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	out, err := runGit(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
