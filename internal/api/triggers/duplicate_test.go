package triggers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/triggerrun"
)

// I-1898: a duplicate skip names the run that first let its event in, and
// the hour's coalesced row names the latest one. A guest from before
// I-1898 names none, and the row keeps the one it had.
func TestADuplicateSkipNamesTheRunThatLetItIn(t *testing.T) {
	pool := testdb.Open(t)
	s := newStore(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
		Name: "apply", Kind: triggers.KindRoute, Route: "r", PromptPath: strp("a.md"),
		Dedupe: strp("header:X-Delivery"),
	}); err != nil {
		t.Fatal(err)
	}
	ran := func() uuid.UUID {
		id := uuid.Must(uuid.NewV7())
		if _, _, err := s.Apply(ctx, triggers.Report{RunID: id, ProjectID: pid, Trigger: "apply",
			State: triggerrun.StateDone, Source: triggerrun.SourceRoute, DedupeKey: "d", PayloadBytes: 10}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// The guest's notify, as hostd relays it: the link is a string.
	dup := func(of, key string) {
		if _, _, _, err := s.OnRun(ctx, pid, &hostdv1.TriggerRunEvent{
			RunId: uuid.Must(uuid.NewV7()).String(), Trigger: "apply", State: triggerrun.StateSkipped,
			Reason: triggerrun.ReasonDuplicate, DedupeKey: key, Source: triggerrun.SourceRoute, DuplicateOf: of,
		}); err != nil {
			t.Fatal(err)
		}
	}
	skipped := func() triggers.Run {
		t.Helper()
		runs, err := s.Runs(ctx, pid, "apply", 100)
		if err != nil {
			t.Fatal(err)
		}
		var out []triggers.Run
		for _, r := range runs {
			if r.State == triggerrun.StateSkipped {
				out = append(out, r)
			}
		}
		if len(out) != 1 {
			t.Fatalf("%d skipped rows, want the hour's one", len(out))
		}
		return out[0]
	}

	first := ran()
	dup(first.String(), "d1")
	if got := skipped(); got.DuplicateOf == nil || *got.DuplicateOf != first || got.DedupeKey != "d1" {
		t.Fatalf("the duplicate row names %v with key %q, want %s and d1", got.DuplicateOf, got.DedupeKey, first)
	}
	second := ran()
	dup(second.String(), "d2")
	if got := skipped(); got.DuplicateOf == nil || *got.DuplicateOf != second || got.DedupeKey != "d2" || got.Skips != 2 {
		t.Fatalf("after a second duplicate the row is %v/%q/%d, want the latest (%s, d2) and 2", got.DuplicateOf, got.DedupeKey, got.Skips, second)
	}
	// An older guest's duplicate names nothing; the row keeps the latest
	// it had. A link that is not a run id is not one.
	dup("", "d2")
	dup("not-a-run", "d2")
	if got := skipped(); got.DuplicateOf == nil || *got.DuplicateOf != second || got.Skips != 4 {
		t.Fatalf("after two duplicates with no link the row is %v/%d, want %s and 4", got.DuplicateOf, got.Skips, second)
	}
	// The runs that ran are not duplicates of anything.
	runs, err := s.Runs(ctx, pid, "apply", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.State == triggerrun.StateDone && r.DuplicateOf != nil {
			t.Errorf("run %s that ran names a duplicate_of", r.ID)
		}
	}
}
