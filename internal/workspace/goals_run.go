package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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

	goalTellResumed    = "resumed"
	goalTellRestarted  = "restarted"
	goalTellNudge      = "nudge"
	goalTellRecap      = "recap"
	goalTellPostFinish = "post_finish"

	// goalNudgeAfter and goalAlertAfter are how long a goal with open steps has
	// nothing running before the lead is asked to go on, and before the person
	// hears of it.
	goalNudgeAfter = 60 * time.Second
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
	return note == continueTurnNote || note == goalResumedNote || note == goalRestartedNote || note == goalNudgeNote || note == goalChangedNote || note == goalHandoffNote
}

// goalStall is what the watch knows about a goal in which nothing runs.
type goalStall struct {
	since   time.Time
	nudged  int  // done steps at the last nudge, plus one; 0 is none yet
	alerted bool // the person has heard of this stall
}

// ---------- the chain of reports ----------

// isGoalInternalToLead reports whether origin came from another thread of the
// same goal and targets that goal's lead thread.
func (r *ThreadRunner) isGoalInternalToLead(machine, threadID string, origin *PeerOrigin) bool {
	if origin == nil || strings.TrimSpace(origin.FromThreadID) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	lead, ok := r.summaryLocked(threadKey(machine, threadID))
	from, known := r.summaryLocked(threadKey(machine, origin.FromThreadID))
	return ok && known && lead.GoalLead == threadID && from.GoalLead == threadID
}

// restartGoalChain keeps goal-internal reports resetting older guestd builds
// that still enforce the pre-I-2758 6-hop chain limit. Retained for one
// release during rolling base upgrades (DECISIONS I-2758).
func (r *ThreadRunner) restartGoalChain(machine, threadID, turnID string, origin *PeerOrigin) {
	if origin == nil {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	act := r.active[k]
	lead, ok := r.summaryLocked(k)
	from, known := r.summaryLocked(threadKey(machine, origin.FromThreadID))
	own := ok && known && lead.GoalLead == threadID && from.GoalLead == threadID &&
		act != nil && act.turnID == turnID && !r.closed
	r.mu.Unlock()
	if own && r.tellOnce(machine, threadID, "hops-"+turnID) {
		r.notifyGoalChainReset(machine, threadID)
	}
}

// recordGoalReportToLeadLocked structurally records that a goal thread sent a
// direct (non-wake) message to its goal's lead during its current/latest turn
// (AX-11), so emptyGoalWakeLocked does not rely solely on scraping tool labels.
func (r *ThreadRunner) recordGoalReportToLeadLocked(td *ThreadDetail, origin *PeerOrigin) {
	if td == nil || origin == nil || origin.IsWake || strings.TrimSpace(origin.FromThreadID) == "" {
		return
	}
	if td.GoalLead == "" || td.GoalLead != td.ID || origin.FromThreadID == td.ID {
		return
	}
	fromKey := threadKey(td.Machine, origin.FromThreadID)
	from := r.managed[fromKey]
	if from == nil || from.GoalLead != td.ID || len(from.Turns) == 0 {
		return
	}
	r.reportedToLead[fromKey] = from.Turns[len(from.Turns)-1].ID
}

// emptyGoalWakeLocked reports whether the news of an ended turn tells a
// goal's thread nothing: the lead's own turn ended, or the thread that ended
// already sent its report to the lead during that turn. An error, a question
// and a turn that ended with no report still wake.
func (r *ThreadRunner) emptyGoalWakeLocked(td *ThreadDetail, origin *PeerOrigin, text string) bool {
	if origin == nil || !origin.IsWake || origin.WakeKind != relay.KindTurnEnded || td.GoalLead == "" {
		return false
	}
	if r.goalFinishedLocked(&td.ThreadSummary) {
		return true
	}
	fromThreadID := r.resolveWakeSourceThreadLocked(td, origin, text)
	if fromThreadID == "" {
		return false
	}
	if td.GoalLead == fromThreadID && td.ID != td.GoalLead {
		return true
	}
	fromKey := threadKey(td.Machine, fromThreadID)
	from := r.managed[fromKey]
	if from == nil || from.GoalLead == "" || len(from.Turns) == 0 {
		return false
	}
	last := from.Turns[len(from.Turns)-1]
	// Structural check (AX-11): if this worker already delivered an agent_send
	// message to the goal lead during its latest turn, suppress the redundant
	// turn_ended wake regardless of trailing cleanup commands or tool label format.
	if td.ID == td.GoalLead && r.reportedToLead[fromKey] == last.ID {
		return true
	}
	if !endsWithReport(last) {
		return false // it went on working after it wrote, or never wrote
	}
	sent := func(p *PeerOrigin, at string) bool {
		return p != nil && !p.IsWake && p.FromThreadID == fromThreadID && at >= last.CreatedAt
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
	if rec.Tell == "" || rec.Tell == goalTellRecap || rec.Tell == goalTellPostFinish {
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
	show := "Run `" + cmd + " show --pretty --thread " + lead + "` to read the goal, your steps and what was decided."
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
		return "[Repose] Your context was compacted or reset. You lead a goal in this thread. " + show +
			" Report with steps, step, now, decide and finish, mark a step done only with proof you checked, and leave the work of a big step to a worker. To expand a goal, append step(s) with `" + cmd + ` step --title "..." --state doing` + "` and finish again.", ""
	case goalTellBlackboard:
		return r.formatGoalBlackboardLocked(rec, cmd, lead), goalHandoffNote
	case goalTellPostFinish:
		if rec.Goal.FinishedAt == "" {
			return "", ""
		}
		return "[Repose] This goal is finished. If the person asks to expand or add more work, append new step(s) with `" + cmd + ` step --title "..." --state doing` + "` (which reopens the goal automatically), complete them with proof, and run finish again. If they ask a follow-up question without asking for new work, answer concisely without touching steps so the finished state stays intact.", ""
	}
	return "", ""
}

// recapGoalLocked owes the lead a short reminder once its context has been
// compacted or reset (FreshSession / agent switch): the brief went with the
// context, the goal did not. Persists asynchronously so a restart keeps it (AX-13).
func (r *ThreadRunner) recapGoalLocked(machine, threadID string) {
	if rec := r.goals[threadKey(machine, threadID)]; rec != nil && rec.Tell == "" && rec.Goal.FinishedAt == "" {
		rec.Tell, rec.toldIn = goalTellRecap, ""
		go r.saveGoal(machine, threadID)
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
		// Never nudge or alert when every published step is already done (AX-7).
		if len(rec.Goal.Steps) > 0 && open == 0 {
			st.since, st.alerted = time.Time{}, false
			continue
		}
		leadSum, _ := r.summaryLocked(k)
		// Never auto-nudge an errored lead into crashing again (AX-8); still alert after goalAlertAfter.
		if leadSum.Status != "error" && quiet >= r.goalNudgeAfter && st.nudged != done+1 && !st.alerted && (open == 0 || open > blocked) {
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
	proofCommitRe    = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	proofURLRe       = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)
	proofPRRe        = regexp.MustCompile(`(?i)(?:^|\s|\(|pr\s?|pull request\s?)#(\d{1,7})\b`)
	proofHashLineRe  = regexp.MustCompile(`^(.*?)(#L\d+(?:-L?\d+)?)$`)
	proofColonLineRe = regexp.MustCompile(`^(.*?)(:\d+(?:-\d+)?(?::\d+)?)$`)
)

// checkGoalProofs reads the proof of each done step and leaves what the person
// can open: a commit from this goal, a pull request (resolved to its canonical
// GitHub/GitLab URL when origin matches), a URL, a file changed or deleted since
// the goal began (preserving :line / #L anchors), or a non-code verification
// proof prefixed with verified:, report:, or decision:. What else the lead wrote
// there becomes the step's note.
func (r *ThreadRunner) checkGoalProofs(ctx context.Context, machine, lead string, steps []GoalStepInput) error {
	r.mu.Lock()
	rec := r.goals[threadKey(machine, lead)]
	if rec == nil || !r.fleet.IsLocal(machine) {
		r.mu.Unlock()
		return nil
	}
	began := parseRFC3339(rec.Goal.CreatedAt)
	base := rec.Base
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
	homeDir := ""
	if r.scanner != nil {
		homeDir = r.scanner.homeDir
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
		found := findProof(ctx, proof, dirs, began, base, homeDir)
		if found == "" {
			title, _ := oneLine(s.Title)
			return refuseGoal("The proof of step %q names nothing verifiable. Give a commit from this goal, a pull request, a URL, a file changed or deleted since the goal began, or start a non-code proof with verified:, report:, or decision:. Put anything else in note.", title)
		}
		if found != proof && strings.TrimSpace(s.Note) == "" && len(strings.Fields(proof)) > 2 {
			s.Note = cutRunes(proof, maxGoalNote)
		}
		s.Proof = found
	}
	return nil
}

func findProof(ctx context.Context, proof string, dirs []string, began time.Time, base, homeDir string) string {
	if nonCode := parseNonCodeProof(proof); nonCode != "" {
		return nonCode
	}
	if u := proofURLRe.FindString(proof); u != "" {
		return strings.TrimRight(u, ".,;)")
	}
	for _, sha := range proofCommitRe.FindAllString(strings.ToLower(proof), 8) {
		for _, dir := range dirs {
			if out, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "--short", sha+"^{commit}"); err == nil {
				if isAncientPreGoalCommit(ctx, dir, sha, base, began) {
					continue
				}
				return strings.TrimSpace(out)
			}
		}
	}
	if m := proofPRRe.FindStringSubmatch(proof); m != nil {
		for _, dir := range dirs {
			if remote, err := runGit(ctx, dir, "remote", "get-url", "origin"); err == nil {
				if canonical := prURLForRemote(strings.TrimSpace(remote), m[1]); canonical != "" {
					return canonical
				}
			}
		}
		return "#" + m[1]
	}
	for _, tok := range proofTokens(proof) {
		pathPart, anchor := splitProofAnchor(tok)
		if pathPart == "" || !strings.ContainsAny(pathPart, "./") {
			continue
		}
		candidates := []string{pathPart}
		if trimmed := strings.TrimRight(pathPart, "."); trimmed != "" && trimmed != pathPart && strings.ContainsAny(trimmed, "./") {
			candidates = append(candidates, trimmed)
		}
		for _, cand := range candidates {
			for _, dir := range dirs {
				full := cand
				if !filepath.IsAbs(full) {
					full = filepath.Join(dir, cand)
				}
				rel, err := filepath.Rel(dir, full)
				if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
					continue
				}
				st, err := os.Stat(full)
				// A second of slack: the file system's clock and the goal's are read apart.
				if err == nil && st.Mode().IsRegular() && !st.ModTime().Before(began.Add(-time.Second)) {
					return rel + anchor
				}
				if errors.Is(err, os.ErrNotExist) && isDeletedGitFile(ctx, dir, rel, base) {
					return rel + anchor
				}
			}
			if filepath.IsAbs(cand) {
				clean := filepath.Clean(cand)
				if isAllowedExternalProofPath(clean, homeDir) {
					if st, err := os.Lstat(clean); err == nil && st.Mode().IsRegular() && !st.ModTime().Before(began.Add(-time.Second)) {
						return clean + anchor
					}
				}
			}
		}
	}
	return ""
}

func parseNonCodeProof(proof string) string {
	low := strings.ToLower(proof)
	for _, prefix := range []string{"verified:", "report:", "decision:"} {
		if strings.HasPrefix(low, prefix) {
			rest := strings.TrimSpace(proof[len(prefix):])
			if rest == "" {
				return ""
			}
			if u := proofURLRe.FindString(rest); u != "" && strings.TrimRight(u, ".,;)") == strings.TrimRight(rest, ".,;)") {
				return strings.TrimRight(u, ".,;)")
			}
			return cutRunes(prefix+" "+rest, maxGoalProof)
		}
	}
	return ""
}

func isAncientPreGoalCommit(ctx context.Context, dir, sha, base string, began time.Time) bool {
	if base == "" || began.IsZero() {
		return false
	}
	if _, err := runGit(ctx, dir, "merge-base", "--is-ancestor", sha+"^{commit}", base); err != nil {
		return false
	}
	tsOut, err := runGit(ctx, dir, "show", "-s", "--format=%ct", sha+"^{commit}")
	if err != nil {
		return false
	}
	unixSec, err := strconv.ParseInt(strings.TrimSpace(tsOut), 10, 64)
	if err != nil {
		return false
	}
	return time.Unix(unixSec, 0).Before(began.Add(-5 * time.Second))
}

// prURLForRemote converts a GitHub or GitLab origin remote URL and PR/MR number
// into a canonical HTTPS pull/merge request URL, stripping any embedded credentials.
func prURLForRemote(remoteURL, prNum string) string {
	raw := strings.TrimSpace(remoteURL)
	if raw == "" || prNum == "" {
		return ""
	}
	var host, repoPath string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return ""
		}
		host = strings.ToLower(u.Hostname())
		repoPath = u.Path
	} else if at := strings.IndexByte(raw, '@'); at >= 0 {
		rest := raw[at+1:]
		h, p, ok := strings.Cut(rest, ":")
		if !ok || h == "" || p == "" {
			return ""
		}
		host = strings.ToLower(strings.TrimSpace(h))
		repoPath = p
	} else {
		return ""
	}
	repoPath = strings.Trim(strings.TrimSuffix(strings.TrimSpace(repoPath), ".git"), "/")
	if repoPath == "" || !strings.Contains(repoPath, "/") || strings.Contains(repoPath, "..") || strings.ContainsAny(repoPath, " \t\r\n") {
		return ""
	}
	switch {
	case host == "github.com":
		return fmt.Sprintf("https://%s/%s/pull/%s", host, repoPath, prNum)
	case host == "gitlab.com" || strings.HasPrefix(host, "gitlab."):
		return fmt.Sprintf("https://%s/%s/-/merge_requests/%s", host, repoPath, prNum)
	default:
		return ""
	}
}

// proofTokens splits proof into candidate file tokens while keeping quoted
// paths containing spaces intact (including any immediately attached :line or #L anchor).
func proofTokens(proof string) []string {
	var out []string
	i, n := 0, len(proof)
	for i < n {
		for i < n && (proof[i] == ' ' || proof[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if q := proof[i]; q == '"' || q == '\'' || q == '`' {
			i++
			start := i
			for i < n && proof[i] != q {
				i++
			}
			tok := proof[start:i]
			if i < n && proof[i] == q {
				i++
			}
			// Keep an anchor attached immediately after closing quote, e.g. "my file.md":10-20.
			if i < n && (proof[i] == ':' || proof[i] == '#') {
				aStart := i
				for i < n && proof[i] != ' ' && proof[i] != '\t' && proof[i] != ',' && proof[i] != ';' && proof[i] != ')' {
					i++
				}
				tok += proof[aStart:i]
			}
			if tok = strings.TrimSpace(tok); tok != "" {
				out = append(out, tok)
			}
			continue
		}
		start := i
		for i < n && proof[i] != ' ' && proof[i] != '\t' {
			i++
		}
		tok := strings.Trim(proof[start:i], "`'\"(),;")
		if tok != "" {
			out = append(out, tok)
		}
	}
	return out
}

func splitProofAnchor(tok string) (pathPart, anchor string) {
	if m := proofHashLineRe.FindStringSubmatch(tok); m != nil {
		return m[1], m[2]
	}
	if m := proofColonLineRe.FindStringSubmatch(tok); m != nil {
		return m[1], m[2]
	}
	return strings.TrimRight(tok, ":"), ""
}

func isDeletedGitFile(ctx context.Context, dir, rel, base string) bool {
	if out, err := runGit(ctx, dir, "status", "--porcelain", "--", rel); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if len(line) >= 2 && (line[0] == 'D' || line[1] == 'D') {
				return true
			}
		}
	}
	if base != "" {
		if out, err := runGit(ctx, dir, "diff", "--name-status", "--diff-filter=D", base, "HEAD", "--", rel); err == nil && strings.TrimSpace(out) != "" {
			return true
		}
	}
	if out, err := runGit(ctx, dir, "diff", "--name-status", "--diff-filter=D", "HEAD", "--", rel); err == nil && strings.TrimSpace(out) != "" {
		return true
	}
	return false
}

func isAllowedExternalProofPath(clean, homeDir string) bool {
	if strings.HasPrefix(clean, "/tmp/") || strings.HasPrefix(clean, "/home/dev/.gemini/") {
		return true
	}
	if homeDir != "" {
		gem := filepath.Join(filepath.Clean(homeDir), ".gemini") + string(os.PathSeparator)
		if strings.HasPrefix(clean, gem) {
			return true
		}
	}
	return false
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

// goalChangeTargets returns the lead checkout, base commit, step commit proofs,
// and active worker worktree paths so handleGoalChanges can inspect PR branches
// and in-flight worker worktrees when the lead checkout HEAD equals base (AX-3).
func (r *ThreadRunner) goalChangeTargets(machine, lead string) (leadDir, base string, stepSHAs, workerDirs []string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.goals[threadKey(machine, lead)]
	if rec == nil {
		return "", "", nil, nil, errGoalNotFound
	}
	leadSum, _ := r.summaryLocked(threadKey(machine, lead))
	leadDir = leadSum.Worktree
	base = rec.Base
	for _, s := range rec.Goal.Steps {
		if isCommitSHA(strings.TrimSpace(s.Proof)) && !slices.Contains(stepSHAs, strings.TrimSpace(s.Proof)) {
			stepSHAs = append(stepSHAs, strings.TrimSpace(s.Proof))
		}
	}
	for _, id := range rec.Goal.ThreadIDs {
		if id == lead {
			continue
		}
		if sum, ok := r.summaryLocked(threadKey(machine, id)); ok && sum.Worktree != "" && sum.Worktree != leadDir && !slices.Contains(workerDirs, sum.Worktree) {
			workerDirs = append(workerDirs, sum.Worktree)
		}
	}
	return leadDir, base, stepSHAs, workerDirs, nil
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
