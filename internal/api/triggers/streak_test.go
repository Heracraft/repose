package triggers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/triggerrun"
)

// streakRig reports runs of one trigger as its machine would, each
// started a second after the last.
type streakRig struct {
	t   *testing.T
	s   *triggers.Store
	pid uuid.UUID
	at  time.Time
}

// end reports one run of name ending in state with reason, and returns
// whether its event notifies and the sentence it carries.
func (r *streakRig) end(name, state, reason string) (string, bool) {
	r.t.Helper()
	r.at = r.at.Add(time.Second)
	sentence, ended, notify, err := r.s.OnRun(context.Background(), r.pid, &hostdv1.TriggerRunEvent{
		RunId: uuid.Must(uuid.NewV7()).String(), Trigger: name, State: state, Reason: reason,
		Source: triggerrun.SourceClock, StartedUnix: r.at.Unix(), FinishedUnix: r.at.Unix(),
	})
	if err != nil || !ended {
		r.t.Fatalf("report %s %s: ended %v, %v", state, reason, ended, err)
	}
	return sentence, notify
}

func (r *streakRig) enabled(name string) bool {
	r.t.Helper()
	tr, err := r.s.Get(context.Background(), r.pid, name)
	if err != nil {
		r.t.Fatal(err)
	}
	return tr.Enabled
}

// A schedule that fails FailStreak runs in a row pauses, and the last
// notice says so; a resume starts a new streak (ENG-377, I-1958).
func TestASchedulePausesAfterFailuresInARow(t *testing.T) {
	pool := testdb.Open(t)
	s := newStore(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
		Name: "sweep", Kind: triggers.KindSchedule, Spec: "every 15m", Zone: "UTC", PromptPath: strp("s.md"),
	}); err != nil {
		t.Fatal(err)
	}
	r := &streakRig{t: t, s: s, pid: pid, at: time.Now().Add(time.Minute)}

	// A run that ended well, then failures; a lost fire in the middle
	// neither counts nor breaks the streak.
	r.end("sweep", triggerrun.StateDone, "")
	var plain string
	for i := 1; i < triggers.FailStreak; i++ {
		var notify bool
		plain, notify = r.end("sweep", triggerrun.StateFailed, triggerrun.ReasonNotLoggedIn)
		if !notify || !r.enabled("sweep") {
			t.Fatalf("failure %d: notify %v, enabled %v; want a notice and the trigger on", i, notify, r.enabled("sweep"))
		}
		if i == 2 {
			if _, notify := r.end("sweep", triggerrun.StateFailed, triggerrun.ReasonUnreachable); !notify {
				t.Fatal("a lost fire did not notify")
			}
		}
	}
	last, notify := r.end("sweep", triggerrun.StateTimeout, triggerrun.ReasonTimeout)
	if !notify {
		t.Fatal("the failure that paused the trigger did not notify")
	}
	if r.enabled("sweep") {
		t.Fatalf("the trigger is still on after %d failures in a row", triggers.FailStreak)
	}
	if last == plain || len(last) <= len(plain) {
		t.Errorf("the pausing notice %q says no more than a plain failure %q", last, plain)
	}
	// A run fired by hand on the paused trigger notifies as any failure
	// does, and leaves it paused.
	if _, notify := r.end("sweep", triggerrun.StateFailed, triggerrun.ReasonNotLoggedIn); !notify || r.enabled("sweep") {
		t.Errorf("a failure on the paused trigger: notify %v, enabled %v; want a notice and the trigger paused", notify, r.enabled("sweep"))
	}

	// The owner resumes it: the streak starts again.
	r.at = r.at.Add(time.Hour)
	s.SetNow(func() time.Time { return r.at })
	if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{Name: "sweep", Enabled: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	if _, notify := r.end("sweep", triggerrun.StateFailed, triggerrun.ReasonNotLoggedIn); !notify || !r.enabled("sweep") {
		t.Fatalf("the first failure after a resume: notify %v, enabled %v; want a notice and the trigger on", notify, r.enabled("sweep"))
	}
}

// A webhook trigger keeps running its deliveries: at FailStreak its
// notices stop, and a run that works starts them again.
func TestAWebhookTriggerGoesQuietAfterFailuresInARow(t *testing.T) {
	pool := testdb.Open(t)
	s := newStore(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
		Name: "apply", Kind: triggers.KindRoute, Route: "r", PromptPath: strp("a.md"),
	}); err != nil {
		t.Fatal(err)
	}
	r := &streakRig{t: t, s: s, pid: pid, at: time.Now().Add(time.Minute)}
	for i := 1; i <= triggers.FailStreak; i++ {
		if _, notify := r.end("apply", triggerrun.StateFailed, triggerrun.ReasonNoPermissionMode); !notify {
			t.Fatalf("failure %d did not notify", i)
		}
	}
	if !r.enabled("apply") {
		t.Fatal("a webhook trigger was paused: its next deliveries would be skipped and lost")
	}
	if _, notify := r.end("apply", triggerrun.StateFailed, triggerrun.ReasonNoPermissionMode); notify {
		t.Fatal("a failure past the streak notified")
	}
	r.end("apply", triggerrun.StateDone, "")
	if _, notify := r.end("apply", triggerrun.StateFailed, triggerrun.ReasonNoPermissionMode); !notify {
		t.Fatal("a failure after a run that worked did not notify")
	}
}

// `--notify never` is the owner choosing to hear nothing: its trigger is
// never paused for failing.
func TestANeverNotifyTriggerIsNotPaused(t *testing.T) {
	pool := testdb.Open(t)
	s := newStore(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
		Name: "poll", Kind: triggers.KindSchedule, Spec: "every 15m", Zone: "UTC", PromptPath: strp("p.md"),
		Notify: strp("never"),
	}); err != nil {
		t.Fatal(err)
	}
	r := &streakRig{t: t, s: s, pid: pid, at: time.Now().Add(time.Minute)}
	for range triggers.FailStreak + 2 {
		if _, notify := r.end("poll", triggerrun.StateFailed, triggerrun.ReasonTimeout); notify {
			t.Fatal("a --notify never trigger notified")
		}
	}
	if !r.enabled("poll") {
		t.Fatal("a --notify never trigger was paused")
	}
}
