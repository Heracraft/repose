//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

var opConflictRetryWindow = 10 * time.Second

const opConflictRetryInterval = 250 * time.Millisecond

// retryOnOpConflict retries fn while it fails with a 409 conflict:
// DECISIONS I-70 says a secret or principal push to a running guest
// queues an update_secrets op the caller gets no id for, and
// stop/start/resize/destroy answer 409 conflict "an operation is in
// progress" while it runs, usually well under a second — the only
// conflict these four routes ever produce without a reason. A conflict
// that names one (start's `restore_unfinished`, DECISIONS I-461) will not
// pass by waiting. Any other error returns immediately.
func retryOnOpConflict(ctx context.Context, fn func() error) error {
	deadline := time.Now().Add(opConflictRetryWindow)
	for {
		err := fn()
		var apiErr *APIError
		if err == nil || !errors.As(err, &apiErr) || apiErr.Code != "conflict" || apiErr.Detail["reason"] != nil {
			return err
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(opConflictRetryInterval):
		}
	}
}

// StartCmd implements `repose start [PROJECT]` (07-cli.md §5.6): start,
// wait, say it is running. Does not sync. A project in `error`, or
// running with a guestd that stopped answering, is restarted by the api
// (I-157) and the progress line says so. A running machine on a
// restarting server is frozen: start waits for the server and then says
// it is running (I-709).
func StartCmd(ctx context.Context, e *Env, projectArg string) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	if l := parkedLine(project); l != "" {
		// Parked on a Mac (I-1672): nothing to start, and a restart would
		// lose the memory it waits with.
		_, _ = fmt.Fprintf(e.Out, "%s is %s\n", project.Slug, l)
		return nil
	}
	if project.State == "running" && !guestdDead(project) && !project.HostUnreachable && !frozenTier(project) && !project.Freezing {
		_, _ = fmt.Fprintf(e.Out, "%s is already running.\n", project.Slug)
		return nil
	}
	if err := refuseSelfTarget(e, []*Project{project}, "restart"); err != nil {
		return err
	}
	// The time is the command's own: with --json there is no progress
	// line, so its clock read 0.0s (review-cli, 2026-11-27).
	started := time.Now()
	pr := e.newProgress()
	defer pr.Fail()
	// requireProject read the project a moment ago: acted on without a
	// second read (as run does, I-223).
	if err := ensureRunningFrom(ctx, e, project, pr, true); err != nil {
		if interrupted(ctx, err) {
			pr.Fail()
			return startInterrupted(e, project.ID, project.Slug)
		}
		return err
	}
	pr.Fail()
	if l := namesFailedLines(project); l != "" {
		_, _ = fmt.Fprintln(e.Out, l)
	} else {
		_, _ = fmt.Fprintf(e.Out, "%s is running%s, ready in %s.\n", project.Slug, classNote(project), fmtElapsed(time.Since(started)))
	}
	if l := sizedDownLine(project); l != "" {
		// Started smaller than it would be on its own (I-1680).
		_, _ = fmt.Fprintf(e.Out, "It %s\n", l)
	}
	return nil
}

// FreezeOptions is `repose freeze [PROJECT...] [--wait]`.
type FreezeOptions struct {
	Projects []string // as typed; none is this checkout's
	// Wait waits for the encrypted disk save to finish (--wait); without it
	// the command returns once the freeze op is under way (DECISIONS I-2587).
	Wait bool
	// Acted, when set, gets the projects the command resolved.
	Acted *[]*Project
}

// FreezeCmd implements `repose freeze [PROJECT]` without waiting.
func FreezeCmd(ctx context.Context, e *Env, projectArg string) error {
	return FreezeProjectsCmd(ctx, e, FreezeOptions{Projects: []string{projectArg}})
}

type freezeResult struct {
	line     string
	accepted bool
	err      error
}

// FreezeProjectsCmd implements `repose freeze [PROJECT...] [--wait]`
// (DECISIONS I-2581, I-2587): saves running machines' memory to encrypted disk
// so plan and host RAM are freed without killing tmux, dev servers, or open
// files. Returns once the freeze op is under way unless Wait is set.
func FreezeProjectsCmd(ctx context.Context, e *Env, o FreezeOptions) error {
	started := time.Now()
	projects, err := resolveProjects(ctx, e, o.Projects)
	if err != nil {
		return err
	}
	if err := refuseSelfTarget(e, projects, "freeze"); err != nil {
		return err
	}
	if o.Acted != nil {
		*o.Acted = projects
	}
	var targets []*Project
	for _, p := range projects {
		switch {
		case frozenTier(p):
			_, _ = fmt.Fprintf(e.Out, "%s is already frozen.\n", p.Slug)
			continue
		case p.Freezing && !o.Wait:
			_, _ = fmt.Fprintf(e.Out, "%s is already freezing.\n", p.Slug)
			continue
		}
		targets = append(targets, p)
	}
	if len(targets) == 0 {
		return nil
	}
	if len(targets) == 1 {
		p := targets[0]
		pr := e.newProgress()
		defer pr.Fail()
		var r freezeResult
		if o.Wait {
			r = freezeOne(ctx, e, p, pr, started)
		} else {
			r = freezeBegin(ctx, e, p)
		}
		pr.Fail()
		if r.err != nil {
			if r.accepted && interrupted(ctx, r.err) {
				return exitf(ExitInterrupted, "Interrupted. The freeze of %s goes on.", p.Slug)
			}
			return r.err
		}
		_, _ = fmt.Fprintln(e.Out, r.line)
		return nil
	}
	pr := e.newProgress()
	defer pr.Fail()
	if o.Wait {
		pr.Phase("Freezing "+joinNames(slugsOf(targets)), "")
	}
	results := make([]freezeResult, len(targets))
	var wg sync.WaitGroup
	for i, p := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if o.Wait {
				results[i] = freezeOne(ctx, e, p, nil, time.Now())
			} else {
				results[i] = freezeBegin(ctx, e, p)
			}
		}()
	}
	wg.Wait()
	pr.Fail()
	var goesOn []string
	failed, code := 0, ExitOK
	for i, r := range results {
		p := targets[i]
		switch {
		case r.err == nil:
			_, _ = fmt.Fprintln(e.Out, r.line)
		case interrupted(ctx, r.err):
			if r.accepted {
				goesOn = append(goesOn, p.Slug)
			}
		default:
			failed++
			code = exitCodeFor(r.err, e.ErrOut)
		}
	}
	if ctx.Err() != nil {
		switch len(goesOn) {
		case 0:
			return ctx.Err()
		case 1:
			return exitf(ExitInterrupted, "Interrupted. The freeze of %s goes on.", goesOn[0])
		}
		return exitf(ExitInterrupted, "Interrupted. The freezes of %s go on.", joinNames(goesOn))
	}
	switch {
	case failed == 1:
		return silent(code)
	case failed > 1:
		return silent(ExitGeneric)
	}
	return nil
}

// freezeBegin starts an asynchronous freeze without --wait (DECISIONS I-2587):
// enqueues the op, waits briefly for engine pickup so immediate refusals
// surface right away, and returns while the encrypted disk save finishes in
// the background. Falls back cleanly against older synchronous APIs.
func freezeBegin(ctx context.Context, e *Env, project *Project) freezeResult {
	var r freezeResult
	started := time.Now()
	var res *FreezeResult
	r.err = retryOnOpConflict(ctx, func() error {
		var err error
		res, err = e.Client.FreezeProject(ctx, project.ID)
		return err
	})
	if r.err != nil {
		return r
	}
	r.accepted = true
	closeMaster(ctx, e, project.Slug)
	if res.AlreadyFrozen {
		r.line = fmt.Sprintf("%s is already frozen.", project.Slug)
		return r
	}
	if res.AlreadyFreezing {
		r.line = fmt.Sprintf("%s is already freezing.", project.Slug)
		return r
	}
	if res.OpID == "" {
		// Older synchronous API completed the freeze inline.
		r.line = fmt.Sprintf("Frozen %s in %s.", project.Slug, fmtElapsed(time.Since(started)))
		return r
	}
	op, err := waitFreezeTaken(ctx, e, project.ID, res.OpID)
	if err != nil {
		r.err = err
		return r
	}
	switch {
	case op != nil && op.State == "error":
		r.err = e.opFailed("freeze", project.Slug, op.Error, fmt.Sprintf("`repose status %s` shows its state; `repose freeze %s` tries again.", project.Slug, project.Slug))
	case op != nil && op.State == "done":
		r.line = fmt.Sprintf("Frozen %s in %s.", project.Slug, fmtElapsed(time.Since(started)))
	default:
		r.line = fmt.Sprintf("Freezing %s.", project.Slug)
	}
	return r
}

// freezeOne freezes project and waits for the op to complete (--wait).
func freezeOne(ctx context.Context, e *Env, project *Project, pr *progress, started time.Time) freezeResult {
	var r freezeResult
	opID := ""
	if project.Freezing && project.OpID != "" {
		opID = project.OpID
		r.accepted = true
	} else {
		var res *FreezeResult
		r.err = retryOnOpConflict(ctx, func() error {
			var err error
			res, err = e.Client.FreezeProject(ctx, project.ID)
			return err
		})
		if r.err != nil {
			return r
		}
		r.accepted = true
		closeMaster(ctx, e, project.Slug)
		if res.AlreadyFrozen {
			r.line = fmt.Sprintf("%s is already frozen.", project.Slug)
			return r
		}
		if res.OpID == "" {
			r.line = fmt.Sprintf("Frozen %s in %s.", project.Slug, fmtElapsed(time.Since(started)))
			return r
		}
		opID = res.OpID
	}
	if pr != nil {
		pr.Phase("Freezing "+project.Slug, "Frozen "+project.Slug)
	}
	op, err := waitOpPhased(ctx, e, project, opID, pr, false)
	if err != nil {
		r.err = err
		return r
	}
	if pr != nil {
		pr.Fail()
	}
	if op.State == "error" {
		r.err = e.opFailed("freeze", project.Slug, op.Error, fmt.Sprintf("`repose status %s` shows its state; `repose freeze %s` tries again.", project.Slug, project.Slug))
		return r
	}
	r.line = fmt.Sprintf("Frozen %s in %s.", project.Slug, fmtElapsed(time.Since(started)))
	return r
}

// waitFreezeTaken waits until the freeze op has been picked up by the engine
// (state == "running") or finished/failed, bounded by stopPickupWait.
func waitFreezeTaken(ctx context.Context, e *Env, projectID, opID string) (*Op, error) {
	deadline := time.Now().Add(stopPickupWait)
	var last *Op
	seen, wait := "", time.Millisecond
	for {
		op, held, err := e.Client.GetOpWait(ctx, projectID, opID, wait, seen)
		if err != nil {
			return last, ctx.Err()
		}
		last = op
		if op.State == "done" || op.State == "error" || op.State == "running" {
			return op, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return op, nil
		}
		seen, wait = op.Version, left
		if !held {
			if err := sleepOrDone(ctx, 200*time.Millisecond); err != nil {
				return op, err
			}
		}
	}
}

// startInterrupted is Ctrl-C during `repose start`. A start the api took
// goes on without the CLI, as a stop does; a bare "Interrupted." left
// the reader guessing, and the machine was running 4 s later (review
// 2026-12-06, I-2040). One read, on a context of its own, tells which.
func startInterrupted(e *Env, id, slug string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p, err := e.Client.GetProject(ctx, id)
	if err == nil {
		switch p.State {
		case "starting", "running", "restoring", "creating", "building":
			return exitf(ExitInterrupted, "Interrupted. The start of %s goes on.", slug)
		}
	}
	return exitf(ExitInterrupted, "Interrupted.")
}

// guestdDead reports what the newest sample says about the project's
// guestd; false when the api did not say.
func guestdDead(p *Project) bool {
	if p.Signals == nil || p.Signals.GuestdOK == nil || *p.Signals.GuestdOK {
		return false
	}
	// A frozen machine is never one to restart: the api keeps guestd_ok
	// true while it rests, and reading a false one as dead would have
	// `repose start` reboot a machine whose memory is intact and lose
	// every process (I-824).
	if resting(p) || parked(p) {
		return false
	}
	// A sample from before the guest's current run (taken while it was
	// being stopped) says nothing about the guestd running now; an api
	// before I-225 still sends it for up to a minute after every start.
	return p.StartedAt == nil || p.Signals.SampledAt == nil || !p.Signals.SampledAt.Before(*p.StartedAt)
}

// StopCmd stops one project without a question and waits for the stop,
// as `repose stop PROJECT --yes --wait` does.
func StopCmd(ctx context.Context, e *Env, projectArg string, snapshot bool) error {
	return StopProjectsCmd(ctx, e, StopOptions{Projects: []string{projectArg}, Snapshot: snapshot, Yes: true, Wait: true})
}

// RestartOptions is `repose restart [PROJECT] [--snapshot] [--yes]`.
type RestartOptions struct {
	Project  string
	Snapshot bool
	Yes      bool
	Confirm  func(prompt string) (bool, error)
}

// RestartCmd implements `repose restart [PROJECT]`: stop a running machine
// (without a snapshot by default, asking first if an agent is mid-turn or
// waiting for an answer) and start it again, picking up any pending base.
// A stopped, frozen or errored machine starts without stopping first.
func RestartCmd(ctx context.Context, e *Env, o RestartOptions) error {
	project, err := requireProject(ctx, e, o.Project)
	if err != nil {
		return err
	}
	if err := refuseSelfTarget(e, []*Project{project}, "restart"); err != nil {
		return err
	}
	if l := parkedLine(project); l != "" {
		_, _ = fmt.Fprintf(e.Out, "%s is %s\n", project.Slug, l)
		return nil
	}
	if project.State == "running" {
		stopOpts := StopOptions{
			Projects: []string{project.ID},
			Snapshot: o.Snapshot,
			Yes:      o.Yes,
			Wait:     true,
			Confirm:  o.Confirm,
		}
		if err := StopProjectsCmd(ctx, e, stopOpts); err != nil {
			return err
		}
	}
	return StartCmd(ctx, e, project.ID)
}

// StopOptions is `repose stop [PROJECT...] [--unused] [--no-snapshot] [--yes]`.
type StopOptions struct {
	Projects []string // as typed; none is this checkout's
	Idle     bool     // every running project the api reports idle (I-262)
	Snapshot bool
	Yes      bool
	// Wait waits for the snapshot and the shutdown (--wait); without it
	// the command returns once the stop is under way (DECISIONS I-710).
	Wait bool
	// Confirm asks the question; nil when there is no terminal to ask on.
	Confirm func(prompt string) (bool, error)
	// Acted, when set, gets the projects the command resolved.
	Acted *[]*Project
	// asked: the caller's question named the busy agents already
	// (run's plan question, I-637), so no Ended line repeats them.
	asked bool
}

// stopResult is how one project's stop ended.
type stopResult struct {
	line     string // the stop line, on success
	note     string // what went wrong with a stop that stopped it (I-158)
	accepted bool   // the api took the stop, so it goes on without the CLI
	done     bool   // the stop has finished, so the busy agents have ended
	err      error
}

// endedWord is the verb of the line naming the busy agents a stop ends:
// Ended once the stop is done, Ending while it goes on (I-710).
func (r stopResult) endedWord() string {
	if r.done {
		return "Ended"
	}
	return "Ending"
}

// StopProjectsCmd implements `repose stop`. A stop ends every process on
// the machine, so when the newest sample shows an agent in the middle of
// a turn or waiting for an answer it asks first, and without a terminal
// it refuses unless --yes (DECISIONS I-614, revising I-500). Several
// projects, or --unused, stop in parallel after one question (I-615).
// Nothing is fetched first: the stop's snapshot holds the commits, and
// the stop line says what the laptop lacks (I-1240, reversing I-615's
// fetch clause).
func StopProjectsCmd(ctx context.Context, e *Env, o StopOptions) error {
	started := time.Now()
	if !o.Idle && len(o.Projects) > 0 {
		// The machines named are read beside the api's read of them
		// (I-740); the reads end with the command.
		pctx, cancel := context.WithCancel(ctx)
		defer cancel()
		e.stopEarly = startStopProbes(pctx, e, o.Projects)
		defer func() { e.stopEarly = nil }()
	}
	var projects []*Project
	var err error
	resolved := timeSpan("stop: resolve")
	if o.Idle {
		var skippedSelf string
		projects, skippedSelf, err = idleProjects(ctx, e)
		if err == nil && len(projects) == 0 {
			if skippedSelf != "" {
				_, _ = fmt.Fprintf(e.ErrOut, "Skipped %s because this command runs inside it.\n", skippedSelf)
			}
			_, _ = fmt.Fprintln(e.Out, "No machine is unused.")
			return nil
		}
	} else {
		projects, err = resolveProjects(ctx, e, o.Projects)
	}
	resolved()
	if err != nil {
		return err
	}
	if err := refuseSelfTarget(e, projects, "stop"); err != nil {
		return err
	}
	if o.Acted != nil {
		*o.Acted = projects
	}
	var running []*Project
	for _, p := range projects {
		switch {
		case p.State == "stopped":
			_, _ = fmt.Fprintf(e.Out, "%s is already stopped.\n", p.Slug)
			continue
		case p.State == "stopping" && !o.Snapshot:
			// The api refuses a second stop, so the one under way keeps
			// whatever snapshot it was asked for.
			_, _ = fmt.Fprintf(e.Out, "%s is already stopping; --no-snapshot does not change the stop under way.\n", p.Slug)
			if !o.Wait {
				continue
			}
		case p.State == "stopping" && !o.Wait:
			// The api refuses a second stop; --wait waits for this one.
			_, _ = fmt.Fprintf(e.Out, "%s is already stopping.\n", p.Slug)
			continue
		}
		running = append(running, p)
	}
	if len(running) == 0 {
		return nil
	}
	busy := make([]string, len(running))
	var clauses []string
	agents := 0
	for i, p := range running {
		names := busyAgentList(p)
		agents += len(names)
		busy[i] = joinNames(names)
		if busy[i] != "" {
			clauses = append(clauses, p.Slug+" has "+busy[i])
		}
	}
	asked := o.asked
	if agents > 0 && !o.Yes {
		clause := strings.Join(clauses, "; ") + "."
		if o.Confirm == nil {
			return exitf(ExitUsage, "%s No terminal to confirm stopping on; pass --yes.", clause)
		}
		ends := "it"
		if agents > 1 {
			ends = "them"
		}
		prompt := fmt.Sprintf("%s Stopping ends %s. Stop %s? [y/N] ", clause, ends, joinNames(slugsOf(running)))
		if err := confirmOr(o.Confirm, prompt, "Nothing stopped."); err != nil {
			return err
		}
		asked = true
	}
	// A parked machine's memory is saved on its Mac for a login (I-1672);
	// a stop deletes it, so the question says so, and with --yes the
	// line after the stop does (ENG-420: it went without a word).
	var kept []string
	for _, p := range running {
		if parked(p) {
			kept = append(kept, p.Slug)
		}
	}
	keptAsked := false
	if len(kept) > 0 && !o.Yes {
		clause := fmt.Sprintf("Stopping %s deletes the memory saved on its Mac.", joinNames(kept))
		if o.Confirm == nil {
			return exitf(ExitUsage, "%s No terminal to confirm stopping on; pass --yes.", clause)
		}
		if err := confirmOr(o.Confirm, fmt.Sprintf("%s Stop %s? [y/N] ", clause, joinNames(slugsOf(running))), "Nothing stopped."); err != nil {
			return err
		}
		keptAsked = true
	}
	keptLine := func(slug string) {
		if !keptAsked && slices.Contains(kept, slug) {
			_, _ = fmt.Fprintf(e.Out, "Deleted the memory %s had saved on its Mac.\n", slug)
		}
	}
	if len(running) == 1 {
		p := running[0]
		pr := e.newProgress()
		defer pr.Fail()
		var r stopResult
		if o.Wait {
			r = stopOne(ctx, e, p, o.Snapshot, pr, started)
		} else {
			r = stopBegin(ctx, e, p, o.Snapshot)
		}
		pr.Fail()
		if r.err != nil {
			if r.accepted && interrupted(ctx, r.err) {
				return exitf(ExitInterrupted, "Interrupted. The stop of %s goes on.", p.Slug)
			}
			return r.err
		}
		_, _ = fmt.Fprintln(e.Out, r.line)
		if busy[0] != "" && !asked {
			_, _ = fmt.Fprintf(e.Out, "%s %s.\n", r.endedWord(), busy[0])
		}
		keptLine(p.Slug)
		if r.note != "" {
			_, _ = fmt.Fprintln(e.ErrOut, r.note)
		}
		return nil
	}
	pr := e.newProgress()
	defer pr.Fail()
	if o.Wait {
		pr.Phase("Stopping "+joinNames(slugsOf(running)), "")
	}
	results := make([]stopResult, len(running))
	var wg sync.WaitGroup
	for i, p := range running {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if o.Wait {
				results[i] = stopOne(ctx, e, p, o.Snapshot, nil, time.Now())
			} else {
				results[i] = stopBegin(ctx, e, p, o.Snapshot)
			}
		}()
	}
	wg.Wait()
	pr.Fail()
	var goesOn []string
	failed, code := 0, ExitOK
	for i, r := range results {
		p := running[i]
		switch {
		case r.err == nil:
			_, _ = fmt.Fprintln(e.Out, r.line)
			if busy[i] != "" && !asked {
				_, _ = fmt.Fprintf(e.Out, "%s %s on %s.\n", r.endedWord(), busy[i], p.Slug)
			}
			keptLine(p.Slug)
			if r.note != "" {
				_, _ = fmt.Fprintln(e.ErrOut, r.note)
			}
		case interrupted(ctx, r.err):
			if r.accepted {
				goesOn = append(goesOn, p.Slug)
			}
		default:
			failed++
			code = exitCodeFor(r.err, e.ErrOut)
		}
	}
	if ctx.Err() != nil {
		switch len(goesOn) {
		case 0:
			return ctx.Err()
		case 1:
			return exitf(ExitInterrupted, "Interrupted. The stop of %s goes on.", goesOn[0])
		}
		return exitf(ExitInterrupted, "Interrupted. The stops of %s go on.", joinNames(goesOn))
	}
	switch {
	case failed == 1:
		return silent(code)
	case failed > 1:
		return silent(ExitGeneric)
	}
	return nil
}

// stopPickupWait bounds how long a stop without --wait waits for the
// project to read stopping after the api took it (I-710).
const stopPickupWait = 10 * time.Second

// stopBegin is a stop without --wait (DECISIONS I-710): it reads what the
// stop leaves on the machine (I-634), has the api take the stop, and
// returns once the engine has it and the project reads stopping, so the
// next command (start, attach, ls) sees the stop. The snapshot and the
// shutdown go on without the CLI; a stop that fails leaves the project in
// error with the reason, and the api notifies (stop_failed).
func stopBegin(ctx context.Context, e *Env, project *Project, snapshot bool) stopResult {
	var r stopResult
	started := time.Now()
	probed := timeSpan("stop: probe")
	left := probeBeforeStop(ctx, e, project)
	probed()
	var opID string
	enqueued := timeSpan("stop: enqueue")
	r.err = retryOnOpConflict(ctx, func() error {
		var err error
		opID, err = e.Client.StopProject(ctx, project.ID, snapshot)
		return err
	})
	enqueued()
	if r.err != nil {
		return r
	}
	r.accepted = true
	closeMaster(ctx, e, project.Slug)
	saveStopLeft(e.Dir, project.ID, left, time.Now())
	pickedUp := timeSpan("stop: pickup")
	op, err := waitStopTaken(ctx, e, project.ID, opID)
	pickedUp()
	if err != nil {
		r.err = err
		return r
	}
	switch {
	case op != nil && op.State == "error":
		r.err = e.opFailed("stop", project.Slug, op.Error, fmt.Sprintf("`repose status %s` shows its state; `repose stop %s` tries again.", project.Slug, project.Slug))
	case op != nil && op.State == "done":
		r.done = true
		r.line = withStopLeft(fmt.Sprintf("Stopped %s in %s.", project.Slug, fmtElapsed(time.Since(started))), project.Slug, left)
		// I-158, as stopOne says it: a stop whose snapshot failed is not
		// a clean stop.
		if p, err := e.Client.GetProject(ctx, project.ID); err == nil {
			r.note = stopNote(project, p)
		}
	default:
		r.line = stoppingLine(project.Slug, left)
	}
	return r
}

// waitOutStop waits for a stop under way to end before a command acts on
// the project: `repose stop` returns while the project reads stopping
// (DECISIONS I-710), and until the stop ends the api refuses any other op
// on it (409 conflict) and a restore over it (it must be stopped). The
// project is re-read in place, so the caller's checks see what the stop
// left; any state but stopping returns at once.
func waitOutStop(ctx context.Context, e *Env, project *Project, pr *progress) error {
	if project.State != "stopping" {
		return nil
	}
	if err := waitState(ctx, e, project, pr); err != nil {
		return err
	}
	if project.State == "stopped" {
		pr.End()
	} else {
		pr.Fail()
	}
	return nil
}

// stoppingLine is stopBegin's line: `Stopping job; 1 file not committed.`
func stoppingLine(slug string, left guestStatus) string {
	if left.probeErr == "ssh_failed" && hostOfflineDetail(left.probeDetail) {
		// The api holds the stop and its host runs it on reconnecting
		// (I-2040): the gateway's "try again shortly" is for an ssh.
		return "Stopping " + slug + " when its host is back online; checkout unknown (its host is offline)."
	}
	return withStopLeft("Stopping "+slug+".", slug, left)
}

// waitStopTaken waits until the stop op has ended or the engine has it
// and the project reads stopping: the api answers the stop before its
// engine picks the op up, and a start or an attach sent in between would
// find the machine still running. It holds on the op's long-poll (I-236)
// and gives up quietly after stopPickupWait or on a failed read, with the
// op as last read (nil when none was): the stop is the api's either way.
func waitStopTaken(ctx context.Context, e *Env, projectID, opID string) (*Op, error) {
	deadline := time.Now().Add(stopPickupWait)
	var last *Op
	seen, wait := "", time.Millisecond // the first read answers at once
	for {
		op, held, err := e.Client.GetOpWait(ctx, projectID, opID, wait, seen)
		if err != nil {
			return last, ctx.Err()
		}
		last = op
		if op.State == "done" || op.State == "error" {
			return op, nil
		}
		state := op.ProjectState
		if state == "" { // an api before I-236
			if p, err := e.Client.GetProject(ctx, projectID); err == nil {
				state = p.State
			}
		}
		if op.State == "running" && state == "stopping" {
			return op, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return op, nil
		}
		seen, wait = op.Version, left
		if !held {
			if err := sleepOrDone(ctx, 200*time.Millisecond); err != nil {
				return op, err
			}
		}
	}
}

// stopOne stops project and waits for the stop (--wait), and says how it
// went; pr nil draws nothing. A project already stopping is waited for.
func stopOne(ctx context.Context, e *Env, project *Project, snapshot bool, pr *progress, started time.Time) stopResult {
	var r stopResult
	if project.State == "stopping" {
		return stopWaitUnderWay(ctx, e, project, pr, started)
	}
	var opID string
	// What the stop leaves on the machine, read while it still answers
	// (I-634).
	left := probeBeforeStop(ctx, e, project)
	r.err = retryOnOpConflict(ctx, func() error {
		var err error
		opID, err = e.Client.StopProject(ctx, project.ID, snapshot)
		return err
	})
	if r.err != nil {
		return r
	}
	r.accepted = true
	closeMaster(ctx, e, project.Slug)
	if snapshot {
		pr.Phase("Snapshotting and stopping "+project.Slug, "")
	} else {
		pr.Phase("Stopping "+project.Slug, "")
	}
	op, err := waitOpPhased(ctx, e, project, opID, pr, false)
	if err != nil {
		r.err = err
		return r
	}
	pr.Fail()
	if op.State == "error" {
		r.err = e.opFailed("stop", project.Slug, op.Error, fmt.Sprintf("`repose status %s` shows its state; `repose stop %s` tries again.", project.Slug, project.Slug))
		return r
	}
	p, err := e.Client.GetProject(ctx, project.ID)
	if err != nil {
		r.err = err
		return r
	}
	// A stopped project costs nothing; what its disk holds counts toward
	// the plan's disk total (I-585), which the Billing page shows. The line
	// says what the stop did: how long it took and the snapshot's size,
	// which is what that time went on (DECISIONS I-570). The snapshot's id
	// is for `repose snapshots`, where it is used.
	// The stop op's result names the snapshot it recorded; an api that
	// does not say leaves the newest snapshot, when it is a stop's and the
	// project carries no error (a failed snapshot sets one, I-158).
	snapBytes := int64(-1)
	if snapshot {
		snapID, _ := op.Result["snapshot_id"].(string)
		if snapID != "" || projectReason(p) == "" {
			if snaps, err := e.Client.ListSnapshots(ctx, project.ID); err == nil {
				if s := stopSnapshot(snaps, snapID); s != nil {
					snapBytes = s.Bytes
				}
			}
		}
	}
	took := fmtElapsed(time.Since(started))
	if snapBytes >= 0 {
		r.line = fmt.Sprintf("Stopped %s in %s with a %s snapshot.", p.Slug, took, humanBytes(snapBytes))
	} else {
		r.line = fmt.Sprintf("Stopped %s in %s.", p.Slug, took)
	}
	r.line = withStopLeft(r.line, p.Slug, left)
	r.done = true
	saveStopLeft(e.Dir, p.ID, left, time.Now())
	// I-158: a stop whose snapshot failed leaves the project stopped
	// with last_error set; say so rather than implying a snapshot.
	r.note = stopNote(project, p)
	return r
}

// stopNote is the line after a stop for what the stop itself left in
// last_error (I-158): one it wrote, or a snapshot that failed again. A
// last_error from an earlier op (a refused resize, d2-lab 2026-11-27)
// is not this stop's, and the stop says nothing of it.
func stopNote(before, after *Project) string {
	if after == nil || after.LastError == nil {
		return ""
	}
	code, _ := splitLastError(*after.LastError)
	if before != nil && before.LastError != nil && *before.LastError == *after.LastError && code != "snapshot_failed" {
		return ""
	}
	if reason := projectReason(after); reason != "" {
		return fmt.Sprintf("Note: %s.", reason)
	}
	return ""
}

// stopWaitUnderWay is --wait on a project another command is stopping:
// the api names no op on a project read, so it waits on the state.
func stopWaitUnderWay(ctx context.Context, e *Env, project *Project, pr *progress, started time.Time) stopResult {
	r := stopResult{accepted: true}
	p := *project
	if r.err = waitState(ctx, e, &p, pr); r.err != nil {
		return r
	}
	pr.Fail()
	if p.State != "stopped" {
		reason := projectReason(&p)
		if reason == "" {
			reason = "it is " + p.State
		}
		r.err = exitf(ExitGeneric, "Could not stop %s: %s", p.Slug, withNext(reason, fmt.Sprintf("`repose stop %s` tries again.", p.Slug)))
		return r
	}
	r.line = fmt.Sprintf("Stopped %s in %s.", p.Slug, fmtElapsed(time.Since(started)))
	r.done = true
	return r
}

// interrupted reports an error that is the command's Ctrl-C.
func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, context.Canceled)
}

// resolveProjects resolves each PROJECT argument as requireProject does,
// all before anything is done, so a typo in the third name acts on none.
// No arguments is this checkout's project. A project named twice is
// acted on once.
func resolveProjects(ctx context.Context, e *Env, args []string) ([]*Project, error) {
	if len(args) == 0 {
		args = []string{""}
	}
	var out []*Project
	seen := map[string]bool{}
	for _, a := range args {
		p, err := requireProject(ctx, e, a)
		if err != nil {
			return nil, err
		}
		if !seen[p.ID] {
			seen[p.ID] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// idleProjects is every running project the api reports idle: running a
// day with no SSH session and no agent working (DECISIONS I-262), the
// projects `repose ls` prints the idle line for. When run inside a guest,
// that guest is skipped and its slug returned as skippedSelf (DECISIONS I-2583).
func idleProjects(ctx context.Context, e *Env) (out []*Project, skippedSelf string, err error) {
	all, err := e.Client.ListProjects(ctx)
	if err != nil {
		return nil, "", err
	}
	selfID, selfSlug := e.selfGuestIdentity()
	for i := range all {
		if all[i].State == "running" && all[i].Idle != nil {
			if isSelfGuest(selfID, selfSlug, &all[i]) {
				skippedSelf = all[i].Slug
				continue
			}
			out = append(out, &all[i])
		}
	}
	return out, skippedSelf, nil
}

func slugsOf(projects []*Project) []string {
	s := make([]string, len(projects))
	for i, p := range projects {
		s[i] = p.Slug
	}
	return s
}

// busyAgents names the agents the project's newest sample shows in the
// middle of a turn or waiting for an answer, as "claude (working) and
// codex-2 (needs input)", or "" when none is. A stop ends them
// (features/stop-start-destroy.md), so stop asks first (I-614); an idle
// agent loses nothing, so it is not named, and neither is one that only
// shows running: no hook says it is in a turn (I-694). The sample can be
// up to a minute old.
func busyAgents(p *Project) string { return joinNames(busyAgentList(p)) }

func busyAgentList(p *Project) []string {
	if p == nil || p.State != "running" || p.Signals == nil {
		return nil
	}
	var names []string
	for _, a := range p.Signals.Agents {
		var state string
		switch a.State {
		case "working":
			state = "working"
		case "needs_input":
			state = "needs input"
		default:
			continue
		}
		name := a.Window
		if name == "" {
			name = a.Agent
		}
		names = append(names, fmt.Sprintf("%s (%s)", name, state))
	}
	return names
}

// destroyPrompt is the confirmation the owner asked for (2026-09-23): a
// y/N question, since the final snapshot makes a destroy recoverable for
// 30 days and typing the name added nothing. It names the busy agents a
// destroy ends (I-614), and a temporary project's lost snapshot comes
// before the question, since that one cannot be undone (DECISIONS I-347,
// I-614). Several projects are one question (I-615).
func destroyPrompt(projects []*Project) string {
	return destroyPromptWith(projects, nil)
}

// destroyPromptWith is destroyPrompt where full names the hosts whose
// disk pool is nearly full, so a final snapshot there may be skipped
// (I-1994): the question says so instead of promising one.
func destroyPromptWith(projects []*Project, full map[string]bool) string {
	var b strings.Builder
	for _, p := range projects {
		if a := busyAgents(p); a != "" {
			fmt.Fprintf(&b, "%s has %s. ", p.Slug, a)
		}
	}
	var keep, temp []string
	for _, p := range projects {
		if p.ExpiresAt != nil {
			temp = append(temp, p.Slug)
		} else {
			keep = append(keep, p.Slug)
		}
	}
	all := joinNames(slugsOf(projects))
	if len(projects) == 1 {
		if len(temp) == 1 {
			fmt.Fprintf(&b, "%s is temporary: destroying it keeps no snapshot and it cannot be restored. Destroy %s? [y/N] ", all, all)
		} else if h := projects[0].HostName; h != "" && full[h] {
			fmt.Fprintf(&b, "Destroy %s? %s [y/N] ", all, fullDiskRiskLine(h, all))
		} else if projects[0].HostName != "" {
			fmt.Fprintf(&b, "Destroy %s? %s [y/N] ", all, ownHostSnapshotLine(projects[0].HostName))
		} else {
			fmt.Fprintf(&b, "Destroy %s? A final snapshot is kept for 30 days. [y/N] ", all)
		}
		return b.String()
	}
	switch len(temp) {
	case 0:
	case 1:
		fmt.Fprintf(&b, "%s is temporary: it keeps no snapshot and cannot be restored. ", temp[0])
	default:
		fmt.Fprintf(&b, "%s are temporary: they keep no snapshot and cannot be restored. ", joinNames(temp))
	}
	fmt.Fprintf(&b, "Destroy %s? ", all)
	switch {
	case len(temp) == 0:
		b.WriteString("Final snapshots are kept for 30 days. ")
	case len(keep) == 1:
		fmt.Fprintf(&b, "%s's final snapshot is kept for 30 days. ", keep[0])
	case len(keep) > 1:
		fmt.Fprintf(&b, "The final snapshots of %s are kept for 30 days. ", joinNames(keep))
	}
	var hosts []string
	for _, p := range projects {
		if p.ExpiresAt == nil && full[p.HostName] && !slices.Contains(hosts, p.HostName) {
			hosts = append(hosts, p.HostName)
		}
	}
	for _, h := range hosts {
		fmt.Fprintf(&b, "Your host %s's disk is nearly full, so machines there may keep no final snapshot. ", h)
	}
	b.WriteString("[y/N] ")
	return b.String()
}

// DestroyCmd is `repose rm [PROJECT] [--yes] [--wait]` for one project.
func DestroyCmd(ctx context.Context, e *Env, projectArg string, yes, wait bool, confirm func(prompt string) (bool, error)) error {
	return DestroyProjectsCmd(ctx, e, []string{projectArg}, yes, wait, confirm)
}

// laptopFiles serializes destroyOne's edits of projects.json, the laptop
// herdr's config and the checkout's git config.
var laptopFiles sync.Mutex

// forgetDestroyedOnLaptop drops what the laptop keeps for a machine being
// destroyed, and returns the checkout's git remotes that went with it:
// its `repose` remote, and the one added for a second machine of that
// name (I-622). Several destroys run at once and git refuses a second writer
// of .git/config, so the files are edited one at a time (I-631).
func forgetDestroyedOnLaptop(ctx context.Context, e *Env, project *Project) []string {
	laptopFiles.Lock()
	defer laptopFiles.Unlock()
	// Folders linked to the machine forget it, so a plain run there makes
	// a new one instead of landing on this while it is destroyed.
	e.forgetProjectOnDisk(project.ID)
	// The laptop herdr's entry for the machine goes with it (I-510).
	forgetHerdrMachine(ctx, project.Slug)
	root := gitRepoRoot(e.Cwd)
	var removed []string
	if forgetReposeRemote(root, project.Slug) {
		removed = append(removed, "repose")
	}
	if forgetMachineRemote(root, project.Slug) {
		removed = append(removed, project.Slug)
	}
	return removed
}

// destroyResult is how one project's destroy ended.
type destroyResult struct {
	out, errOut []string
	accepted    bool
	err         error
}

// DestroyProjectsCmd implements `repose rm [PROJECT...] [--yes] [--wait]`.
// By default it returns as soon as the api has accepted the destroy
// (DECISIONS I-166): the project reads `destroying` in `repose ls`
// from then on, and a failure shows there, in `repose status`, and as a
// destroy_failed notification (I-165). With wait it prints "Destroyed"
// only when the destroy op is done and the project is gone (api.md:
// DELETE answers 202 {op_id}, I-156); a failed op is reported with the
// project's actual state and the command to try again. Several projects
// are resolved first and asked about once (I-615); a no ends the command
// with exit 1 (I-614). One PROJECT:CHECKOUT removes that checkout, never
// the machine (I-618).
func DestroyProjectsCmd(ctx context.Context, e *Env, args []string, yes, wait bool, confirm func(prompt string) (bool, error)) error {
	for _, a := range args {
		if !strings.Contains(e.resolveArg(a), ":") {
			continue
		}
		if len(args) > 1 {
			return exitf(ExitUsage, "`repose rm %s` removes one checkout; pass it alone.", a)
		}
		return RemoveCheckoutCmd(ctx, e, a, yes, confirm)
	}
	projects, err := resolveProjects(ctx, e, args)
	if err != nil {
		return err
	}
	if err := refuseSelfTarget(e, projects, "remove"); err != nil {
		return err
	}
	if !yes {
		if confirm == nil {
			return exitf(ExitUsage, "Destroying %s needs a confirmation; pass --yes to skip it.", joinNames(slugsOf(projects)))
		}
		if err := confirmOr(confirm, destroyPromptWith(projects, fullDiskHosts(ctx, e, projects)), "Nothing destroyed."); err != nil {
			return err
		}
	}
	// After a yes the question has said what is kept; with --yes the
	// line says it, with the date (A8).
	asked := !yes
	started := time.Now()
	if len(projects) == 1 {
		pr := e.newProgress()
		defer pr.Fail()
		r := destroyOne(ctx, e, projects[0], wait, asked, pr, started)
		pr.Fail()
		printLines(e, r)
		if r.err != nil && r.accepted && interrupted(ctx, r.err) {
			return exitf(ExitInterrupted, "Interrupted. The destroy of %s goes on.", projects[0].Slug)
		}
		return r.err
	}
	pr := e.newProgress()
	defer pr.Fail()
	if wait {
		pr.Phase("Destroying "+joinNames(slugsOf(projects)), "")
	}
	results := make([]destroyResult, len(projects))
	var wg sync.WaitGroup
	for i, p := range projects {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = destroyOne(ctx, e, p, wait, asked, nil, started)
		}()
	}
	wg.Wait()
	pr.Fail()
	var goesOn []string
	failed, code := 0, ExitOK
	for i, r := range results {
		printLines(e, r)
		switch {
		case r.err == nil:
		case interrupted(ctx, r.err):
			if r.accepted {
				goesOn = append(goesOn, projects[i].Slug)
			}
		default:
			failed++
			code = exitCodeFor(r.err, e.ErrOut)
		}
	}
	if ctx.Err() != nil {
		switch len(goesOn) {
		case 0:
			return ctx.Err()
		case 1:
			return exitf(ExitInterrupted, "Interrupted. The destroy of %s goes on.", goesOn[0])
		}
		return exitf(ExitInterrupted, "Interrupted. The destroys of %s go on.", joinNames(goesOn))
	}
	switch {
	case failed == 1:
		return silent(code)
	case failed > 1:
		return silent(ExitGeneric)
	}
	return nil
}

func printLines(e *Env, r destroyResult) {
	for _, l := range r.errOut {
		_, _ = fmt.Fprintln(e.ErrOut, l)
	}
	for _, l := range r.out {
		_, _ = fmt.Fprintln(e.Out, l)
	}
}

// destroyOne destroys project; pr nil draws nothing. asked is whether the
// user just answered a question that said what is kept.
func destroyOne(ctx context.Context, e *Env, project *Project, wait, asked bool, pr *progress, started time.Time) destroyResult {
	var r destroyResult
	var opID string
	var dr DestroyResult
	if r.err = waitOutStop(ctx, e, project, pr); r.err != nil {
		return r
	}
	if r.err = retryOnOpConflict(ctx, func() error {
		var err error
		dr, err = e.Client.DestroyProject(ctx, project.ID)
		opID = dr.OpID
		return err
	}); r.err != nil {
		return r
	}
	r.accepted = true
	closeMaster(ctx, e, project.Slug)
	// What was fetched from a removed remote stays (I-272).
	for _, remote := range forgetDestroyedOnLaptop(ctx, e, project) {
		r.errOut = append(r.errOut, "Removed the git remote "+remote+".")
	}
	temporary := project.ExpiresAt != nil
	if !wait {
		pr.Fail()
		switch {
		case temporary || asked || !dr.HasFinalSnapshot():
			// No snapshot, nothing to restore (I-347); or the question
			// just said what is kept (A8); or the api says this destroy
			// takes none, its host being gone (I-924, I-1418) -- in which
			// case promising one is a sentence the user can check and
			// find false.
			r.out = append(r.out, fmt.Sprintf("Destroying %s.", project.Slug))
		case project.HostName != "" && dr.FinalSnapshotAtRisk:
			r.out = append(r.out, fmt.Sprintf("Destroying %s. %s", project.Slug, fullDiskRiskLine(project.HostName, project.Slug)))
		case project.HostName != "":
			// On a host of the account's own the snapshot is on that
			// host's disk, so the 30 days hold only while the host is
			// there (DECISIONS I-1544).
			r.out = append(r.out, fmt.Sprintf("Destroying %s. %s", project.Slug, ownHostSnapshotLine(project.HostName)))
		default:
			// The snapshot is taken in the next minute or so; its 30 days
			// run from then.
			until := time.Now().AddDate(0, 0, 30).Local().Format("2006-01-02")
			r.out = append(r.out, fmt.Sprintf("Destroying %s. Its final snapshot is kept until %s.", project.Slug, until))
		}
		return r
	}
	pr.Phase("Destroying "+project.Slug, "")
	retry := fmt.Sprintf("`repose rm %s` tries again.", project.Slug)
	skipped := false
	if opID != "" {
		op, err := waitOpWith(ctx, e.Client, project.ID, opID, progressOut(e, pr), destroyWatch(project.Slug, pr))
		if err != nil {
			r.err = err
			return r
		}
		skipped = op.Result["snapshot_skipped"] == snapshotSkippedDiskFull
		if op.State == "error" {
			pr.Fail()
			next := retry
			if p, err := e.Client.GetProject(ctx, project.ID); err == nil {
				next = fmt.Sprintf("%s is still there, %s. %s", p.Slug, stateWords(p.State), retry)
			}
			r.err = e.opFailed("destroy", project.Slug, op.Error, next)
			return r
		}
	}
	// Gone means GET answers 404. An older api that sent no op_id is
	// waited on this way alone.
	polled := time.Now()
	deadline := polled.Add(opPollTimeout)
	if opID != "" {
		deadline = time.Now().Add(5 * time.Second) // the op is done; the row follows at once
	}
	for {
		p, err := e.Client.GetProject(ctx, project.ID)
		if isNotFound(err) || err == nil && p.State == "destroyed" {
			break
		}
		if err != nil {
			r.err = err
			return r
		}
		if opID == "" && p.State == "error" {
			pr.Fail()
			r.err = e.opFailed("destroy", project.Slug, OpError{Message: reasonOrDefault(p)}, fmt.Sprintf("%s is still there, in state error. %s", p.Slug, retry))
			return r
		}
		if time.Now().After(deadline) {
			pr.Fail()
			r.err = exitf(ExitGeneric, "The destroy of %s finished, but the project is still listed (%s). %s", p.Slug, stateWords(p.State), retry)
			return r
		}
		if err := sleepOrDone(ctx, pollDelay(polled)); err != nil {
			r.err = err
			return r
		}
	}
	pr.Fail()
	took := fmtElapsed(time.Since(started))
	if temporary {
		r.out = append(r.out, fmt.Sprintf("Destroyed %s in %s. It was temporary, so no snapshot was kept.", project.Slug, took))
		return r
	}
	snapLine := "Its final snapshot is kept for 30 days."
	if skipped {
		// The host's disk pool was full, and the destroy went on without
		// its snapshot (DECISIONS I-1994).
		r.out = append(r.out, fmt.Sprintf("Destroyed %s in %s. %s", project.Slug, took, fullDiskSkipLine(project.HostName)))
		return r
	}
	if project.HostName != "" {
		r.out = append(r.out, fmt.Sprintf("Destroyed %s in %s. %s", project.Slug, took, ownHostSnapshotLine(project.HostName)))
		return r
	}
	if snaps, err := e.Client.ListSnapshots(ctx, project.ID); err == nil {
		if latest := newestSnapshot(snaps); latest != nil {
			until := latest.CreatedAt.AddDate(0, 0, 30)
			if latest.ExpiresAt != nil {
				until = *latest.ExpiresAt
			}
			snapLine = fmt.Sprintf("Its final snapshot is kept until %s.", until.Local().Format("2006-01-02"))
		}
	}
	r.out = append(r.out, fmt.Sprintf("Destroyed %s in %s. %s", project.Slug, took, snapLine))
	return r
}

// snapshotSkippedDiskFull is the op result's snapshot_skipped value of a
// destroy that went on without its final snapshot because its host's
// disk pool was full (api.md, DECISIONS I-1994).
const snapshotSkippedDiskFull = "disk_full"

// fullDiskSkipLine says a destroy took no final snapshot because the
// disk of host, the account's own, was full.
func fullDiskSkipLine(host string) string {
	where := "its host's"
	if host != "" {
		where = "your host " + host + "'s"
	}
	return "It has no final snapshot: " + where + " disk was full. Earlier snapshots are kept for 30 days."
}

// destroyWatch labels a single destroy's progress with the phase it is
// in, so a final snapshot of a large disk reads as one and not as a
// silent wait (ENG-418). nil without a progress line.
func destroyWatch(slug string, pr *progress) *opWatch {
	if pr == nil {
		return nil
	}
	last := ""
	return &opWatch{phase: func(phase string) {
		if phase == last {
			return
		}
		last = phase
		switch phase {
		case "stop_guest":
			pr.Phase("Stopping "+slug, "")
		case "snapshot":
			pr.Phase("Taking "+slug+"'s final snapshot", "")
		case "destroy_guest":
			pr.Phase("Removing "+slug+"'s disk", "")
		}
	}}
}

// progressOut is where an op wait writes its build lines: the progress
// line when there is one, stderr otherwise.
func progressOut(e *Env, pr *progress) io.Writer {
	if pr == nil {
		return e.ErrOut
	}
	return pr
}

// ownHostSnapshotLine is where a machine's final snapshot is when the
// machine is on a host of the account's own (I-1544): that host's disk,
// which removing the host deletes.
// fullDiskRiskLine says a final snapshot on host may be skipped: its disk
// pool is past the mark where LVM refuses a new snapshot (I-1994).
func fullDiskRiskLine(host, slug string) string {
	return fmt.Sprintf("Your host %s's disk is nearly full, so %s may keep no final snapshot. Earlier snapshots are kept for 30 days.", host, slug)
}

// fullDiskHosts names the account's hosts, among those projects run on,
// whose disk pool is nearly full (GET /hosts' snapshot_at_risk). Only
// projects on hosts of the account's own ask; a failed list names none,
// and the question keeps its usual words.
func fullDiskHosts(ctx context.Context, e *Env, projects []*Project) map[string]bool {
	own := false
	for _, p := range projects {
		own = own || p.HostName != ""
	}
	if !own {
		return nil
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return nil
	}
	full := map[string]bool{}
	for _, h := range hosts {
		if h.SnapshotAtRisk {
			full[h.Name] = true
		}
	}
	return full
}

func ownHostSnapshotLine(host string) string {
	return fmt.Sprintf("Its final snapshot is kept on your host %s; removing the host deletes it.", host)
}

// newestSnapshot is the most recent of snaps, or nil. The api lists them
// newest first and the fake api oldest first; v0.1.5 took the last one,
// which on the real api was the oldest (DECISIONS I-166).
// stopSnapshot is the snapshot a stop took: the one with id, or, with
// no id, the newest when a stop took it.
func stopSnapshot(snaps []Snapshot, id string) *Snapshot {
	if id != "" {
		for i := range snaps {
			if snaps[i].ID == id {
				return &snaps[i]
			}
		}
		return nil
	}
	if s := newestSnapshot(snaps); s != nil && s.Reason == "stop" {
		return s
	}
	return nil
}

func newestSnapshot(snaps []Snapshot) *Snapshot {
	var best *Snapshot
	for i := range snaps {
		if best == nil || snaps[i].CreatedAt.After(best.CreatedAt) {
			best = &snaps[i]
		}
	}
	return best
}

func reasonOrDefault(p *Project) string {
	if r := projectReason(p); r != "" {
		return r
	}
	return "the destroy failed"
}

// stateWords is "in state error", "stopped", "running": how a sentence
// names a state.
func stateWords(state string) string {
	switch state {
	case "running", "stopped", "stopping", "starting", "building", "creating", "restoring", "destroying":
		return state
	default:
		return "in state " + state
	}
}

// ResizeCmd implements the hidden `repose resize` alias for POST /resize
// (07-cli.md §5.6, documented only in features/config.md).
func ResizeCmd(ctx context.Context, e *Env, projectArg string, bytes int64) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	if bytes > maxDiskGB<<30 {
		return exitf(ExitUsage, "You can grow a disk to %d TB at most.", maxDiskGB/1024)
	}
	// The api refuses a shrink with its field name; the CLI knows the
	// size already (I-613).
	if cur := project.VolumeBytes; cur > 0 {
		switch {
		case bytes == cur:
			_, _ = fmt.Fprintf(e.Out, "%s's disk is already %s.\n", project.Slug, diskSize(cur))
			return nil
		case bytes < cur:
			return exitf(ExitUsage, "%s's disk is %s and can only grow.", project.Slug, diskSize(cur))
		}
	}
	pr := e.newProgress()
	defer pr.Fail()
	if err := waitOutStop(ctx, e, project, pr); err != nil {
		return err
	}
	var opID string
	err = retryOnOpConflict(ctx, func() error {
		var err error
		opID, err = e.Client.ResizeProject(ctx, project.ID, bytes)
		return err
	})
	if err != nil {
		return err
	}
	pr.Phase("Resizing "+project.Slug, "")
	op, err := waitOpPhased(ctx, e, project, opID, pr, false)
	if err != nil {
		return err
	}
	pr.Fail()
	if op.State == "error" {
		return e.opFailed("resize", project.Slug, op.Error, "")
	}
	_, _ = fmt.Fprintf(e.Out, "Resized %s's disk to %s.\n", project.Slug, diskSize(bytes))
	return nil
}

// requireProject resolves the current project and reports the exact
// not-found/no-remote errors of §5.3 for every command that is not `run`.
func requireProject(ctx context.Context, e *Env, projectArg string) (*Project, error) {
	if err := wholeMachineOnly(e, projectArg); err != nil {
		return nil, err
	}
	res, err := requireProjectRes(ctx, e, projectArg)
	if err != nil {
		return nil, err
	}
	return res.Project, nil
}

// requireProjectRes is requireProject with the rest of the resolution:
// the machine's other checkout this directory is, or PROJECT:CHECKOUT
// names (DECISIONS I-480).
func requireProjectRes(ctx context.Context, e *Env, projectArg string) (*ResolveResult, error) {
	res, err := resolveProject(ctx, e.Client, e.Dir, e.Cwd, e.resolveArg(projectArg), &e.Cache, defaultResolveDeps())
	if err != nil {
		return nil, err
	}
	e.noteUnlinked(res)
	if res.Project == nil {
		return nil, errNoProject(res, e.Command)
	}
	return res, nil
}

// requireRunningProject is requireProject plus the "guest not running"
// check that attach-like commands need (07-cli.md §6: exit 5), with the
// true state and the command that fixes it (I-153).
func requireRunningProject(ctx context.Context, e *Env, projectArg string) (*Project, error) {
	p, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return nil, err
	}
	if p.State != "running" {
		return nil, notRunningError(p)
	}
	return p, nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for n2 := n / unit; n2 >= unit; n2 /= unit {
		div *= unit
		exp++
	}
	units := "KMGTPE"
	v := float64(n) / float64(div)
	if v >= 999.95 && exp < len(units)-1 {
		// 1005.6 MB is said 1.0 GB, beside 1.6 GB in the same column
		// (review-cli N4, I-1654).
		v, exp = v/unit, exp+1
	}
	return fmt.Sprintf("%.1f %cB", v, units[exp])
}
