package triggers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/triggerrun"
)

// A run the machine reports for the delivery that started it is the run
// `--stop-after` stops the machine after (ENG-401, DECISIONS I-2014). The
// edge holds that delivery and runs it once the machine is up, so the
// api hears of it as any delivery's run; before I-2014 such a run never
// carried started_machine, and the machine ran on after it.
func TestTheRunOfTheDeliveryThatStartedTheMachineStopsIt(t *testing.T) {
	pool := testdb.Open(t)
	s, hooks := newStores(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
		Name: "sweep", Kind: triggers.KindRoute, Route: "sweep", PromptPath: strp("s.md"),
		AllowStart: boolp(true), StopAfter: boolp(true),
	}); err != nil {
		t.Fatal(err)
	}
	routes, err := hooks.List(ctx, pid)
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes %d %v", len(routes), err)
	}
	// The edge's start, as internalWebhookStart writes it.
	if _, err := store.Audit(ctx, pool, "edge:webhook", "webhook_start", pid.String(),
		map[string]any{"route_id": routes[0].ID.String(), "op_id": uuid.NewString()}); err != nil {
		t.Fatal(err)
	}

	first := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: first, ProjectID: pid, Trigger: "sweep",
		State: triggerrun.StateWorking, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: first, ProjectID: pid, Trigger: "sweep",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.StopAfter(ctx, first); err != nil || !ok || got != pid {
		t.Fatalf("the run of the delivery that started the machine does not stop it: %v %v", ok, err)
	}

	// The start is spent: the next delivery's run leaves the machine up.
	second := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: second, ProjectID: pid, Trigger: "sweep",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.StopAfter(ctx, second); err != nil || ok {
		t.Fatalf("a second run stops the machine too: %v %v", ok, err)
	}
}

// A run whose machine nobody's delivery started leaves it up, and so does
// a run that ends while another run of the project still works: a stop
// would take that run's work with it.
func TestStopAfterLeavesAMachineOthersUse(t *testing.T) {
	pool := testdb.Open(t)
	s, hooks := newStores(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	for _, n := range []string{"sweep", "other"} {
		if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
			Name: n, Kind: triggers.KindRoute, Route: n, PromptPath: strp("s.md"),
			AllowStart: boolp(true), StopAfter: boolp(true),
		}); err != nil {
			t.Fatal(err)
		}
	}
	plain := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: plain, ProjectID: pid, Trigger: "sweep",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.StopAfter(ctx, plain); ok {
		t.Fatal("a run on a machine no delivery started stops it")
	}

	routes, _ := hooks.List(ctx, pid)
	var sweepRoute string
	for _, r := range routes {
		if r.Name == "sweep" {
			sweepRoute = r.ID.String()
		}
	}
	if _, err := store.Audit(ctx, pool, "edge:webhook", "webhook_start", pid.String(),
		map[string]any{"route_id": sweepRoute, "op_id": uuid.NewString()}); err != nil {
		t.Fatal(err)
	}
	busy := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: busy, ProjectID: pid, Trigger: "other",
		State: triggerrun.StateWorking, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	held := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: held, ProjectID: pid, Trigger: "sweep",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.StopAfter(ctx, held); ok {
		t.Fatal("stop-after stops a machine under another trigger's working run")
	}
}

// heldStart sets up a project whose machine the delivery of `sweep`
// started, a run of `other` still working, and sweep's run ended under
// it, so the stop is held. It returns the store, project and the
// working run.
func heldStart(t *testing.T) (*triggers.Store, *db.Pool, uuid.UUID, uuid.UUID) {
	t.Helper()
	pool := testdb.Open(t)
	s, hooks := newStores(t, pool)
	ctx := context.Background()
	uid, pid := newProject(t, pool)
	for _, n := range []string{"sweep", "other"} {
		if _, _, err := s.Put(ctx, uid, pid, "large", triggers.Input{
			Name: n, Kind: triggers.KindRoute, Route: n, PromptPath: strp("s.md"),
			AllowStart: boolp(true), StopAfter: boolp(true),
		}); err != nil {
			t.Fatal(err)
		}
	}
	routes, _ := hooks.List(ctx, pid)
	for _, r := range routes {
		if r.Name == "sweep" {
			if _, err := store.Audit(ctx, pool, "edge:webhook", "webhook_start", pid.String(),
				map[string]any{"route_id": r.ID.String(), "op_id": uuid.NewString()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	busy := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: busy, ProjectID: pid, Trigger: "other",
		State: triggerrun.StateWorking, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	held := uuid.Must(uuid.NewV7())
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: held, ProjectID: pid, Trigger: "sweep",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.StopAfter(ctx, held); ok {
		t.Fatal("stop-after stops a machine under another trigger's working run")
	}
	return s, pool, pid, busy
}

// A stop held by another run is not lost when that run ends: a burst of
// deliveries leaves the machine up only while one of them works
// (day-2 review of I-2014).
func TestAHeldStopRunsWhenTheLastRunEnds(t *testing.T) {
	s, _, pid, busy := heldStart(t)
	ctx := context.Background()
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: busy, ProjectID: pid, Trigger: "other",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.StopAfter(ctx, busy); err != nil || !ok || got != pid {
		t.Fatalf("the last run to end leaves the machine up: %v %v", ok, err)
	}
	if _, ok, _ := s.StopAfter(ctx, busy); ok {
		t.Fatal("a held stop is claimed twice")
	}
}

// A held stop belongs to the boot that started it: once the machine has
// stopped, a run on a later boot that somebody else started leaves it up.
func TestAHeldStopEndsWithTheBoot(t *testing.T) {
	s, pool, pid, busy := heldStart(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary)
		values ($1, $2, now(), extract(epoch from now())::bigint, 'guest_state_changed', 'stopped')`,
		uuid.Must(uuid.NewV7()), pid); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Apply(ctx, triggers.Report{RunID: busy, ProjectID: pid, Trigger: "other",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.StopAfter(ctx, busy); ok {
		t.Fatal("a stop held on an earlier boot stops this one")
	}
}
