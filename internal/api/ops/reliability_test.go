package ops_test

import (
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestDestroyClearsWhatDescribedTheMachine (ENG-132): a destroyed
// project keeps no error from an attempt that came before, no resting
// mark, no VM size and no host_unreachable. Its held disk stays: it is
// the last measure of the volume a restore of its final snapshot counts.
func TestDestroyClearsWhatDescribedTheMachine(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("rhea")
	p := h.CreateRunning(u, "gone")
	pid := p.ID
	if _, err := h.Pool.Exec(h.Ctx, `update projects set last_error = 'host_unreachable: destroying gone failed', host_unreachable = true,
		resting_since = now(), vm_size = '{"vcpus": 2, "mem_mib": 4096}', disk_held_bytes = 156766306, disk_held_at = now() where id = $1`, pid); err != nil {
		t.Fatal(err)
	}
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(h.Project(pid))}))
	if op.State != "done" {
		t.Fatalf("destroy: %+v", op.Error)
	}
	var lastError *string
	var unreachable, resting, vm bool
	var held *int64
	if err := h.Pool.QueryRow(h.Ctx, `select last_error, host_unreachable, resting_since is not null, vm_size is not null, disk_held_bytes
		from projects where id = $1 and state = 'destroyed'`, pid).Scan(&lastError, &unreachable, &resting, &vm, &held); err != nil {
		t.Fatal(err)
	}
	if lastError != nil || unreachable || resting || vm {
		t.Fatalf("destroyed row: last_error %v host_unreachable %v resting %v vm_size %v", lastError, unreachable, resting, vm)
	}
	if held == nil || *held != 156766306 {
		t.Fatalf("disk_held_bytes after destroy = %v, want the last measure", held)
	}
}

// TestHelloMissingGuestYieldsToAnOpeningOp (ENG-146): a Hello that no
// longer lists a running project's guest marks it error, unless an op is
// open. An op whose enqueue holds the project row when the reconcile
// runs is one the reconcile waits for and then sees: the project keeps
// its state for that op to settle. Before I-1954 the reconcile read the
// open ops, found none, and wrote "error" after the op committed.
func TestHelloMissingGuestYieldsToAnOpeningOp(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("iris")
	p := h.CreateRunning(u, "busy")
	h.StopEngine() // the inserted op stays open
	hello := &hostdv1.Hello{HostId: h.HostID.String()}

	// An enqueue in flight: the row lock Enqueue takes, and its op
	// inserted, not yet committed.
	tx, err := h.Pool.Begin(h.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(h.Ctx) }()
	if _, err := tx.Exec(h.Ctx, "select 1 from projects where id = $1 for update", p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(h.Ctx, `insert into ops (id, project_id, kind, state, params) values ($1, $2, 'start', 'pending', '{"phases": []}'::jsonb)`, store.NewID(), p.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		h.Engine.OnHello(h.Ctx, h.HostID, hello)
		close(done)
	}()
	select {
	case <-done:
		// The reconcile read before the lock and did not write: fine
		// as long as the state is untouched, checked below.
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(h.Ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if st := h.Project(p.ID).State; st != "running" {
		t.Fatalf("the reconcile wrote %q under an op that opened", st)
	}
	// The op ends without settling it; the next Hello marks the error.
	if _, err := h.Pool.Exec(h.Ctx, "update ops set state = 'done' where project_id = $1 and state = 'pending'", p.ID); err != nil {
		t.Fatal(err)
	}
	h.Engine.OnHello(h.Ctx, h.HostID, hello)
	if st := h.Project(p.ID).State; st != "error" {
		t.Fatalf("with no op open the reconcile left %q", st)
	}
}

// TestHostGoneDestroyRerunIsAudited (ENG-133): the platform's re-run of
// a destroy whose host is gone writes its own project_destroy row, actor
// system, reason host_gone.
func TestHostGoneDestroyRerunIsAudited(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("otto")
	p := h.CreateRunning(u, "orphan")
	if _, err := h.Pool.Exec(h.Ctx, "insert into ops (id, project_id, host_id, kind, state, params, error) values ($1, $2, $3, 'destroy', 'error', '{\"phases\": []}'::jsonb, '{\"code\": \"host_unreachable\"}'::jsonb)", store.NewID(), p.ID, h.HostID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set state = 'lost' where id = $1", h.HostID); err != nil {
		t.Fatal(err)
	}
	h.Engine.Kick()
	h.WaitFor("the re-run's audit row", func() bool {
		var n int
		_ = h.Pool.QueryRow(h.Ctx, `select count(*) from audit_log where action = 'project_destroy' and target = $1
			and actor = 'system' and detail->>'reason' = 'host_gone' and detail ? 'op_id'`, p.ID.String()).Scan(&n)
		return n == 1
	})
}
