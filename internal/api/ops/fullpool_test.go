package ops_test

import (
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
)

// fullPoolMsg is hostd's word for a snapshot LVM refused on a full pool
// (snapshotLVErr, DECISIONS I-1994).
const fullPoolMsg = "thin pool full: lvcreate -s: lvcreate: exit 5: Cannot create new thin volume, free space in thin pool vg-guests/thin reached threshold."

// ENG-395: on a host the customer owns, `repose rm` of the machine that
// filled the pool failed three times, because the destroy's final
// snapshot could not be taken, and the troubleshooting page's own remedy
// was that rm. On an owned host the destroy goes on without it, says so
// in the op's result and on the owner's channels, and ends done.
func TestDestroyOnAFullOwnedPoolSkipsTheSnapshot(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("ola")
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = $1, name = 'review-x86' where id = $2", u.ID, h.HostID); err != nil {
		t.Fatal(err)
	}
	p := h.CreateRunning(u, "e2e-x-b")
	pid := p.ID
	h.Fake.SetFail("Snapshot", "insufficient_capacity")
	h.Fake.SetFailMessage("Snapshot", fullPoolMsg)
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(h.Project(pid))}))
	if op.State != "done" {
		t.Fatalf("destroy: state %s error %+v", op.State, op.Error)
	}
	if h.Project(pid).State != "destroyed" || len(h.Fake.Guests()) != 0 {
		t.Fatal("the machine was not destroyed")
	}
	if op.Result["snapshot_skipped"] != ops.SnapshotSkippedDiskFull {
		t.Fatalf("result %v does not say the snapshot was skipped", op.Result)
	}
	evs, _ := store.ListEvents(h.Ctx, h.Pool, pid, time.Time{}, 50)
	found := false
	for _, e := range evs {
		found = found || e.Kind == "snapshot_failed"
	}
	if !found {
		t.Fatalf("no snapshot_failed event: %+v", evs)
	}
}

// A host repose runs keeps the refusal (its snapshots go to the blob
// store and its pool is the operator's, I-586), and the sentence the
// customer reads is repose's, not lvcreate's.
func TestDestroyOnAFullFleetPoolFailsInWords(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("ola")
	p := h.CreateRunning(u, "big")
	pid := p.ID
	h.Fake.SetFail("Snapshot", "insufficient_capacity")
	h.Fake.SetFailMessage("Snapshot", fullPoolMsg)
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(h.Project(pid))}))
	if op.State != "error" || op.Error == nil {
		t.Fatalf("destroy on a fleet host: state %s", op.State)
	}
	if msg, _ := op.Error["message"].(string); msg == "" || strings.Contains(msg, "lvcreate") {
		t.Fatalf("the customer reads %q", msg)
	}
}

// The review's second pass (P1-3): only LVM's own refusal skips the final
// snapshot. hostd's refusal of a running machine's snapshot at 95 percent
// is not a reason to lose the work since the last snapshot, so a destroy
// that meets it fails as any other and can be tried again.
func TestDestroySkipsOnlyWhenLVMRefuses(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("ola")
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = $1, name = 'review-x86' where id = $2", u.ID, h.HostID); err != nil {
		t.Fatal(err)
	}
	p := h.CreateRunning(u, "e2e-x-b")
	pid := p.ID
	h.Fake.SetFail("Snapshot", "insufficient_capacity")
	h.Fake.SetFailMessage("Snapshot", "thin pool 96% full; no room for a running machine's snapshot")
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(h.Project(pid))}))
	if op.State != "error" || op.Result["snapshot_skipped"] != nil {
		t.Fatalf("destroy after hostd's own refusal: state %s result %v", op.State, op.Result)
	}
}
