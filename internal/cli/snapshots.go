//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"
)

// projectForSnapshots resolves the project for the snapshot commands. A
// destroyed project no longer resolves by name, but its snapshots are
// kept 30 days and the api serves them by id (userProjectAny), which is
// exactly what `repose rm` prints: `--project <id>` (I-153).
func projectForSnapshots(ctx context.Context, e *Env, projectArg string) (*Project, error) {
	arg := e.resolveArg(projectArg)
	if looksLikeUUID(arg) {
		p, err := e.Client.GetProject(ctx, arg)
		if err == nil {
			return p, nil
		}
		if isNotFound(err) {
			return &Project{ID: arg, Slug: arg, State: "destroyed"}, nil
		}
		return nil, err
	}
	return requireProject(ctx, e, projectArg)
}

// SnapshotsListCmd implements `repose snapshots list`. With no PROJECT
// and none to resolve from the folder, it lists every snapshot of the
// account instead of refusing (I-904): the owner ran `repose snapshots`,
// `snapshots ls` and `snapshots list` from their home folder and got the
// same "name one" three times, for a question the api can now answer.
func SnapshotsListCmd(ctx context.Context, e *Env, projectArg string) error {
	if e.resolveArg(projectArg) == "" && noProjectHere(ctx, e) {
		return snapshotsListAll(ctx, e)
	}
	project, err := projectForSnapshots(ctx, e, projectArg)
	if err != nil {
		return err
	}
	snaps, err := e.Client.ListSnapshots(ctx, project.ID)
	if err != nil {
		return err
	}
	if e.JSON {
		if snaps == nil {
			snaps = []Snapshot{}
		}
		return writeJSONOut(e.Out, snaps)
	}
	if e.Quiet {
		for _, s := range snaps {
			_, _ = fmt.Fprintln(e.Out, s.ID)
		}
		return nil
	}
	if len(snaps) == 0 {
		_, _ = fmt.Fprintf(e.Out, "%s has no snapshots yet.\n", project.Slug)
		return nil
	}
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	// The id's random end (I-619); -q and --json give the whole id.
	_, _ = fmt.Fprintln(tw, "ID\tTAKEN\tSTORED\tREASON")
	for _, s := range snaps {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", shortID(s.ID), s.CreatedAt.Local().Format("2006-01-02 15:04:05"), humanBytes(s.Bytes), snapshotReasonCell(s))
	}
	return tw.Flush()
}

// snapshotReasonCell is the REASON cell, with "gone with removed host NAME" for
// a snapshot its host's removal deleted (DECISIONS I-1544).
func snapshotReasonCell(s Snapshot) string {
	if s.GoneWithHost != nil {
		return s.Reason + ", gone with removed host " + *s.GoneWithHost
	}
	return s.Reason
}

// noProjectHere is whether this folder belongs to no project, so a
// command that would otherwise refuse can act on the account. It asks
// the same resolver the refusal would and reads its answer rather than
// its error, so the two can never disagree.
func noProjectHere(ctx context.Context, e *Env) bool {
	_, err := requireProject(ctx, e, "")
	var ee *exitError
	return errors.As(err, &ee) && ee.code == ExitProjectNotFound
}

// snapshotsListAll prints every snapshot of the account, newest first,
// with the project each belongs to. A destroyed project's snapshots are
// here too, which is the set a home folder could not reach at all.
func snapshotsListAll(ctx context.Context, e *Env) error {
	snaps, err := e.Client.ListAllSnapshots(ctx)
	if err != nil {
		return err
	}
	if e.JSON {
		if snaps == nil {
			snaps = []Snapshot{}
		}
		return writeJSONOut(e.Out, snaps)
	}
	if e.Quiet {
		for _, s := range snaps {
			_, _ = fmt.Fprintln(e.Out, s.ID)
		}
		return nil
	}
	if len(snaps) == 0 {
		_, _ = fmt.Fprintln(e.Out, "You have no snapshots yet.")
		return nil
	}
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PROJECT\tID\tTAKEN\tSTORED\tREASON")
	for _, s := range snaps {
		name := s.Project
		if s.ProjectDestroyed {
			name += " (destroyed)"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", name, shortID(s.ID), s.CreatedAt.Local().Format("2006-01-02 15:04:05"), humanBytes(s.Bytes), snapshotReasonCell(s))
	}
	return tw.Flush()
}

// SnapshotsCreateCmd implements `repose snapshots create`. The line names
// the snapshot, so `repose snapshots restore` can take it from there
// (DECISIONS I-615).
func SnapshotsCreateCmd(ctx context.Context, e *Env, projectArg string) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	pr := e.newProgress()
	defer pr.Fail()
	if err := waitOutStop(ctx, e, project, pr); err != nil {
		return err
	}
	opID, err := e.Client.CreateSnapshot(ctx, project.ID)
	if err != nil {
		return err
	}
	pr.Phase("Snapshotting "+project.Slug, "")
	op, err := waitOpPhased(ctx, e, project, opID, pr, false)
	if interrupted(ctx, err) {
		return exitf(ExitInterrupted, "Interrupted. The snapshot of %s goes on.", project.Slug)
	}
	if err != nil {
		return err
	}
	pr.Fail()
	if op.State == "error" {
		return e.opFailed("snapshot", project.Slug, op.Error, "")
	}
	if e.JSON {
		// The snapshot the op recorded (its result names it), else the
		// newest, for an api that does not say (I-609).
		snaps, err := e.Client.ListSnapshots(ctx, project.ID)
		if err != nil {
			return err
		}
		id, _ := op.Result["snapshot_id"].(string)
		var got *Snapshot
		for i := range snaps {
			s := &snaps[i]
			if (id != "" && s.ID == id) || (id == "" && (got == nil || s.CreatedAt.After(got.CreatedAt))) {
				got = s
			}
		}
		if got == nil {
			return fmt.Errorf("the snapshot of %s was taken, and the api does not list it", project.Slug)
		}
		return writeJSONOut(e.Out, got)
	}
	took := fmtElapsed(pr.Total())
	if id, _ := op.Result["snapshot_id"].(string); id != "" {
		if snaps, err := e.Client.ListSnapshots(ctx, project.ID); err == nil {
			if s := stopSnapshot(snaps, id); s != nil {
				_, _ = fmt.Fprintf(e.Out, "Snapshot %s of %s taken in %s (%s).\n", id, project.Slug, took, humanBytes(s.Bytes))
				return nil
			}
		}
		_, _ = fmt.Fprintf(e.Out, "Snapshot %s of %s taken in %s.\n", id, project.Slug, took)
		return nil
	}
	_, _ = fmt.Fprintf(e.Out, "Snapshot of %s taken in %s.\n", project.Slug, took)
	return nil
}

// snapshotTime is how a question or a line names a snapshot: when it
// was taken, in the laptop's zone, as `repose snapshots list` shows it.
func snapshotTime(s *Snapshot) string { return tableTime(s.CreatedAt) }

// restoreInPlacePrompt is the question before a snapshot replaces a
// stopped project's disk (DECISIONS I-614). It names the project and the
// snapshot, and says whether a snapshot keeps the disk as it is now: the
// newest one, when a stop took it after the last start. Otherwise what
// changed since the newest snapshot is lost for good, as after `resize
// --size`, whose stop takes none.
func restoreInPlacePrompt(p *Project, snaps []Snapshot, id string) string {
	var target *Snapshot
	for i := range snaps {
		if snaps[i].ID == id {
			target = &snaps[i]
		}
	}
	if target == nil {
		return fmt.Sprintf("Replace %s's disk with snapshot %s? [y/N] ", p.Slug, id)
	}
	q := fmt.Sprintf("Replace %s's disk with its snapshot of %s? ", p.Slug, snapshotTime(target))
	newest := newestSnapshot(snaps)
	switch {
	case newest.ID == target.ID, p.StartedAt == nil:
		// The same snapshot, or a project that has not said when it last
		// started (never started, or an api that clears it on stop): no
		// claim either way.
	case newest.Reason == "stop" && newest.CreatedAt.After(*p.StartedAt):
		q += fmt.Sprintf("The stop snapshot of %s keeps the disk as it is now. ", snapshotTime(newest))
	default:
		q += fmt.Sprintf("No snapshot keeps the disk as it is now; what changed after %s is lost for good. ", snapshotTime(newest))
	}
	return q + "[y/N] "
}

// SnapshotsRestoreCmd implements `repose snapshots restore [PROJECT] SNAPSHOT_ID
// [--as NAME]`. Without --as it requires the project stopped and asks
// for confirmation (07-cli.md §5.10); a no exits 1 (I-614).
func SnapshotsRestoreCmd(ctx context.Context, e *Env, projectArg, snapshotID, asNew string, confirm func(prompt string) (bool, error)) error {
	var project *Project
	var err error
	if asNew != "" {
		project, err = projectForSnapshots(ctx, e, projectArg)
	} else {
		project, err = requireProject(ctx, e, projectArg)
	}
	if err != nil {
		return err
	}
	if asNew == "" {
		if err := refuseSelfTarget(e, []*Project{project}, "restore"); err != nil {
			return err
		}
		if project.State == "stopping" {
			pr := e.newProgress()
			err := waitOutStop(ctx, e, project, pr)
			pr.Fail()
			if err != nil {
				return err
			}
		}
		if project.State != "stopped" {
			return exitf(ExitGuestNotRunning, "%s must be stopped before restoring over it: `repose stop %s` first, or restore into a new project with --as NAME.", project.Slug, project.Slug)
		}
	}
	// The snapshot's time names it in the question and the progress line;
	// an api that does not list it leaves the id. Listed after a stop
	// under way has ended, so the question sees the stop's snapshot.
	snaps, _ := e.Client.ListSnapshots(ctx, project.ID)
	from := snapshotID
	for i := range snaps {
		if snaps[i].ID == snapshotID {
			from = project.Slug + "'s snapshot of " + snapshotTime(&snaps[i])
		}
	}
	if asNew == "" && confirm != nil {
		if err := confirmOr(confirm, restoreInPlacePrompt(project, snaps, snapshotID), "Not restored."); err != nil {
			return err
		}
	}
	pr := e.newProgress()
	defer pr.Fail()
	opID, owner, left, err := e.Client.RestoreSnapshot(ctx, project.ID, snapshotID, asNew)
	if err != nil {
		return err
	}
	into := project.Slug
	if asNew != "" {
		into = asNew
	}
	pr.Phase("Restoring "+into+" from "+from, "")
	// With --as-new the op belongs to the new project; asked under the
	// source it is not_found.
	waitOn := project
	if owner != project.ID {
		waitOn = &Project{ID: owner, Slug: asNew}
	}
	op, err := waitOpPhased(ctx, e, waitOn, opID, pr, false)
	if interrupted(ctx, err) {
		return exitf(ExitInterrupted, "Interrupted. The restore into %s goes on.", into)
	}
	if err != nil {
		return err
	}
	pr.Fail()
	if op.State == "error" {
		return e.opFailed("restore", snapshotID, op.Error, "")
	}
	if asNew != "" {
		refreshSSHAccess(ctx, e, asNew)
		// The line `repose restore` ends with (I-619).
		_, _ = fmt.Fprintln(e.Out, restoredAsLine(ctx, e, project, owner, asNew, snapshotID, pr.Total()))
		if l := notRestoredLine(left); l != "" {
			_, _ = fmt.Fprintln(e.Out, l)
		}
		return nil
	}
	// The api starts the machine after a restore in place unless asked
	// not to, so the line says the state the restore left.
	p := project
	if q, err := e.Client.GetProject(ctx, project.ID); err == nil {
		p = q
	}
	if p.State == "running" {
		_, _ = fmt.Fprintf(e.Out, "Restored %s; it is %s%s.\n", p.Slug, restoredState(ctx, e, p), classNote(p))
		return nil
	}
	_, _ = fmt.Fprintf(e.Out, "Restored %s; it is %s.\n", p.Slug, stateWords(p.State))
	return nil
}

// restoredAsLine is `snapshots restore --as`'s last line, in the shape
// of `repose restore`'s: the new project, the snapshot it came from, how
// long it took, and the state and size it is in. What the api does not
// answer is left out.
func restoredAsLine(ctx context.Context, e *Env, src *Project, newID, newSlug, snapshotID string, took time.Duration) string {
	from := "a snapshot of " + src.Slug
	if snaps, err := e.Client.ListSnapshots(ctx, src.ID); err == nil {
		for _, s := range snaps {
			if s.ID == snapshotID {
				from = fmt.Sprintf("%s's %s snapshot of %s", src.Slug, humanBytes(s.Bytes), s.CreatedAt.Local().Format("2006-01-02 15:04"))
			}
		}
	}
	line := fmt.Sprintf("Restored %s from %s in %s", newSlug, from, fmtElapsed(took))
	if p, err := e.Client.GetProject(ctx, newID); err == nil {
		return fmt.Sprintf("%s; it is %s%s.", line, restoredState(ctx, e, p), classNote(p))
	}
	return line + "."
}
