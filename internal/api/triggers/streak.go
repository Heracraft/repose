package triggers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/heracraft/repose/internal/triggerrun"
)

// FailStreak is how many failed runs in a row end a trigger's notices
// (DECISIONS I-1958). A broken `every 15m` trigger sent 96 notices a day
// (ENG-377): at this many a schedule pauses, and a webhook trigger goes
// on running and stops notifying until a run ends well.
const FailStreak = 5

// streakNeutral are the endings that say the machine never ran the work:
// the platform lost the fire, guestd restarted under it, or the machine
// stopped. They neither count toward a streak nor end one, so a host
// outage never pauses a user's trigger.
var streakNeutral = []string{triggerrun.ReasonUnreachable, triggerrun.ReasonGuestRestart, triggerrun.ReasonMachineStopped}

// failStreak counts the trigger's failed or timed-out runs in a row,
// newest first, at most FailStreak+1. A schedule counts from its anchor,
// which a resume moves to now, so a trigger the owner resumed starts a
// new streak; a webhook trigger has no anchor and counts back to its last
// run that ended well.
func (s *Store) failStreak(ctx context.Context, t Trigger) (int, error) {
	rows, err := s.pool.Query(ctx, `select state from trigger_runs
		where trigger_id = $1 and state = any($2)
		  and coalesce(reason, '') <> all($3)
		  and ($4::timestamptz is null or created_at >= $4)
		order by created_at desc, id desc limit $5`,
		t.ID, []string{StateDone, StateFailed, StateTimeout}, streakNeutral, t.AnchorAt, FailStreak+1)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			return 0, err
		}
		if state == StateDone {
			break
		}
		n++
	}
	return n, rows.Err()
}

// afterFailure is what a failed or timed-out run that would notify does
// to its trigger (I-1958). It returns the words to add to the run's
// notice and whether the notice still goes out:
//
//   - fewer than FailStreak failures in a row: the notice goes out as
//     before;
//   - a schedule at FailStreak: the trigger pauses, and this notice says
//     so; a missed schedule fire carries no event, so pausing loses
//     nothing a resume would have run;
//   - a webhook trigger at FailStreak: this notice says the next ones
//     stop; past it, the run is recorded and notifies nobody. Its
//     deliveries still run, because a paused webhook trigger skips each
//     delivery and keeps no payload to replay.
//
// A trigger set to `--notify never` is left alone: its owner chose to
// hear nothing, so nothing floods.
func (s *Store) afterFailure(ctx context.Context, r Run) (string, bool, error) {
	t, err := s.Get(ctx, r.ProjectID, r.TriggerName)
	if errors.Is(err, ErrNotFound) {
		return "", true, nil
	}
	if err != nil {
		return "", true, err
	}
	if r.TriggerID == nil || t.ID != *r.TriggerID || t.Notify != "failed" {
		return "", true, nil
	}
	if r.Reason != "" && isNeutral(r.Reason) {
		return "", true, nil
	}
	n, err := s.failStreak(ctx, t)
	if err != nil {
		return "", true, err
	}
	if n < FailStreak {
		return "", true, nil
	}
	if t.Kind == KindSchedule {
		// A trigger already paused (by its owner, or by a run that ended
		// a moment before) notifies as before: a run fired by hand or one
		// still working at the pause is news to its owner.
		if !t.Enabled {
			return "", true, nil
		}
		tag, err := s.pool.Exec(ctx, `update triggers set enabled = false, updated_at = $2
			where id = $1 and enabled`, t.ID, s.now().UTC())
		if err != nil {
			return "", true, err
		}
		if tag.RowsAffected() == 0 {
			return "", true, nil
		}
		s.notifySet(ctx, r.ProjectID)
		return fmt.Sprintf("repose paused %s after %d failed runs in a row. Resume it with repose triggers resume %s.", t.Name, FailStreak, t.Name), true, nil
	}
	if n == FailStreak {
		return fmt.Sprintf("%s failed %d runs in a row. You get no more notices for it until a run works.", t.Name, FailStreak), true, nil
	}
	return "", false, nil
}

func isNeutral(reason string) bool {
	for _, n := range streakNeutral {
		if reason == n {
			return true
		}
	}
	return false
}

// failedNotice is afterFailure for one ending, with the sentence the
// notice carries: an error reading the streak keeps the notice as it
// was, since a notice too many is better than a failure heard by nobody.
func (s *Store) failedNotice(ctx context.Context, r Run, sentence string) (string, bool) {
	more, notify, err := s.afterFailure(ctx, r)
	if err != nil || more == "" {
		return sentence, err != nil || notify
	}
	return strings.TrimRight(sentence, ". ") + ". " + more, notify
}
