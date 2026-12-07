package ops_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
)

// A host restart (DECISIONS I-1690) is one RestartHost: done with the
// parked count when hostd restarts, an error naming the machines by slug
// when one could not be parked and the restart was not forced, and the
// hostd refusal as it is on a host that does not restart.
func TestHostRestartOp(t *testing.T) {
	h := apitest.New(t, apitest.Options{FakeOpts: fakehostd.Options{Restart: true}})
	u := h.NewUser("rita")
	h.CreateRunning(u, "rs")
	hid := h.HostID
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Phases: ops.PlanHostRestart()}))
	if op.State != "done" {
		t.Fatalf("restart: %s %+v", op.State, op.Error)
	}
	if op.Result["parked"] != float64(1) || op.Result["restarting"] != true {
		t.Fatalf("result %v", op.Result)
	}
}

func TestHostRestartOpRefusedNamesTheMachine(t *testing.T) {
	h := apitest.New(t, apitest.Options{FakeOpts: fakehostd.Options{Restart: true}})
	u := h.NewUser("rex")
	p := h.CreateRunning(u, "kept")
	h.Fake.SetNotParked([]string{p.GuestID.String()}, "")
	hid := h.HostID
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Phases: ops.PlanHostRestart()}))
	if op.State != "error" || op.Error["code"] != ops.CodeNotParked {
		t.Fatalf("restart with a machine it cannot park: %s %+v", op.State, op.Error)
	}
	if msg, _ := op.Error["message"].(string); !strings.Contains(msg, "kept") {
		t.Fatalf("the refusal does not name the machine: %q", msg)
	}
	names, _ := op.Result["not_parked"].([]any)
	if !slices.Equal(names, []any{"kept"}) || op.Result["restarting"] != false || op.Result["lost"] != nil {
		t.Fatalf("result %v", op.Result)
	}
	// A locked Mac parks nothing: the sentence says to unlock it.
	h.Fake.SetNotParked([]string{p.GuestID.String()}, ops.ReasonLocked)
	op = h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Phases: ops.PlanHostRestart()}))
	if op.State != "error" || op.Error["message"] != "This Mac's screen is locked, and a locked Mac cannot save a machine's memory. Nothing restarted; unlock it and restart again." {
		t.Fatalf("locked: %s %+v", op.State, op.Error)
	}
	// A Mac nobody is logged in to parks nothing either, and has nothing
	// to unlock (I-2000): its own refusal, the reasons in the result for
	// the CLI to read.
	h.Fake.SetNotParked([]string{p.GuestID.String()}, ops.ReasonNoLogin)
	op = h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Phases: ops.PlanHostRestart()}))
	if op.State != "error" || op.Error["code"] != ops.CodeNotParked || op.Error["message"] != ops.NoLoginRefusal {
		t.Fatalf("nobody logged in: %s %+v", op.State, op.Error)
	}
	if rs, _ := op.Result["not_parked_reasons"].([]any); !slices.Equal(rs, []any{ops.ReasonNoLogin}) {
		t.Fatalf("reasons %v", op.Result)
	}
	h.Fake.SetNotParked([]string{p.GuestID.String()}, "")
	// Forced: done, the machine named in the result.
	op = h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Params: map[string]any{"force": true}, Phases: ops.PlanHostRestart()}))
	if op.State != "done" || op.Result["restarting"] != true {
		t.Fatalf("forced: %s %+v %v", op.State, op.Error, op.Result)
	}
}

// A machine whose VM stopped during the save has lost its memory already
// (review-mac 2026-12-06, ENG-396): the result names it apart, as lost,
// from the machines a restart would start fresh, so no client calls it
// paused or kept. Before, the refusal read "could not be parked and would
// start fresh (e2e-m-b: snapshot failed; guest still paused)".
func TestHostRestartOpNamesAMachineWhoseMemoryIsLost(t *testing.T) {
	h := apitest.New(t, apitest.Options{FakeOpts: fakehostd.Options{Restart: true}})
	u := h.NewUser("ruth")
	p := h.CreateRunning(u, "crashed")
	h.Fake.SetNotParked([]string{p.GuestID.String()}, "snapshot failed; the VM ended")
	hid := h.HostID
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Phases: ops.PlanHostRestart()}))
	t.Logf("%s: %v; result %v", op.State, op.Error["message"], op.Result)
	if op.State != "error" || op.Error["code"] != ops.CodeNotParked {
		t.Fatalf("%s %+v", op.State, op.Error)
	}
	lost, _ := op.Result["lost"].([]any)
	if !slices.Equal(lost, []any{"crashed"}) {
		t.Fatalf("lost %v in %v", op.Result["lost"], op.Result)
	}
	if msg, _ := op.Error["message"].(string); !strings.Contains(msg, "crashed") || strings.Contains(msg, "paused") {
		t.Fatalf("message %q", msg)
	}
}

// Every Linux host: hostd refuses, and so does the op.
func TestHostRestartOpOnAHostThatDoesNotRestart(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	hid := h.HostID
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindHostRestart, HostID: &hid, Phases: ops.PlanHostRestart()}))
	if op.State != "error" || op.Error["code"] != "invalid_argument" {
		t.Fatalf("%s %+v", op.State, op.Error)
	}
}
