package guest

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/vzfake"
)

// The review Mac's first `repose host restart` (2026-12-06 13:25Z,
// ENG-396): VZ's save of e2e-m-b failed with "The virtual machine stopped
// unexpectedly" and left the VM stopped under a launcher that kept
// answering. hostd retried the resume for minutes, then answered "snapshot
// failed; guest still paused", and the CLI told the user the machine was
// paused when its memory was gone. The answer must name the machine as
// lost, and the machine must run again (cold) rather than sit as a stopped
// VM under a live job.
func TestVZRestartSaveThatEndsTheVMSaysTheMemoryIsLost(t *testing.T) {
	quickRestart(t)
	vh := newVZHarness(t)
	vh.m.cfg.Park.ResumeWait = 10 * time.Second
	vh.create(gid1)
	vh.create(gid2)
	var restarts atomic.Int32
	vh.m.d.RestartHost = func(context.Context) error { restarts.Add(1); return nil }
	vh.vz.FailNextSave(vh.sock(gid2))
	start := time.Now()
	res := vh.m.Execute(context.Background(), restartCmd("c-lost", false))
	took := time.Since(start)
	r := res.GetRestart()
	t.Logf("answer after %s: parked %d not parked %v reasons %q restarting %v", took.Round(time.Millisecond), r.GetParked(), r.GetNotParked(), r.GetNotParkedReasons(), r.GetRestarting())
	if !res.Ok || r.GetRestarting() || r.GetParked() != 1 || !slices.Equal(r.GetNotParked(), []string{gid2}) {
		t.Fatalf("%+v", res)
	}
	if got := r.GetNotParkedReasons(); len(got) != 1 || got[0] != ReasonParkVMEnded {
		t.Fatalf("reason %q, want %q: a machine whose VM ended under the save lost its memory", got, ReasonParkVMEnded)
	}
	if took > 5*time.Second {
		t.Fatalf("the answer waited %s for a VM that had stopped", took)
	}
	if vh.record(gid2) != nil {
		t.Fatal("the failed park left a record behind")
	}
	// The saved machine runs again with its memory; the lost one is booted
	// again, cold, as any VM that ends under a running machine is.
	waitFor(t, func() bool { return vh.unitActive(gid1) && vh.record(gid1) == nil })
	deadline := time.Now().Add(10 * time.Second)
	for vh.vz.State(vh.sock(gid2)) != vzfake.Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s := vh.vz.State(vh.sock(gid2)); s != vzfake.Running {
		t.Fatalf("the lost machine is %q, not running again:\n%s", s, strings.Join(vh.vz.Calls(), "\n"))
	}
	time.Sleep(100 * time.Millisecond)
	if restarts.Load() != 0 {
		t.Fatal("restarted although a machine was not saved")
	}
}

// The review Mac's second restart (13:29Z): the first had left e2e-m-b's
// `writing` record behind, and `repose start e2e-m-b` booted it cold
// without removing it. The next park took the record as "guest already
// parked", counted it as saved ("parked":2 for one image), the Mac
// restarted, and the image was thrown away as incomplete: the machine
// started cold while `repose ls` had said its memory was kept.
func TestRestartNeverCountsAnUnfinishedParkAsSaved(t *testing.T) {
	quickRestart(t)
	fh := newParkHarness(t, nil)
	fh.create(gid1)
	fh.create(gid2)
	// What the failed park left: a `writing` record beside a VM that runs.
	if err := fh.m.records().Put(&park.Record{GuestID: gid2, State: park.StateWriting, CreatedAt: time.Now().UTC(), HostBootID: "boot-a"}); err != nil {
		t.Fatal(err)
	}
	var restarts atomic.Int32
	fh.m.d.RestartHost = func(context.Context) error { restarts.Add(1); return nil }
	res := fh.m.Execute(context.Background(), restartCmd("c-stale", false))
	r := res.GetRestart()
	t.Logf("parked %d not parked %v reasons %q restarting %v", r.GetParked(), r.GetNotParked(), r.GetNotParkedReasons(), r.GetRestarting())
	if !res.Ok || r.GetParked() != 1 || !slices.Equal(r.GetNotParked(), []string{gid2}) || r.GetRestarting() {
		t.Fatalf("an unfinished park counted as saved: %+v", res)
	}
	time.Sleep(100 * time.Millisecond)
	if restarts.Load() != 0 {
		t.Fatal("the host restarted with a machine whose memory was not saved")
	}
}

// A cold boot makes any park record of the machine stale: its memory is
// not in that image any more. The boot removes it, so the next park saves
// the machine again instead of finding a record and skipping it.
func TestColdBootRemovesAStaleParkRecord(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.create(gid1)
	if err := fh.m.records().Put(&park.Record{GuestID: gid1, State: park.StateWriting, CreatedAt: time.Now().UTC(), HostBootID: "boot-a"}); err != nil {
		t.Fatal(err)
	}
	fh.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	fh.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if fh.record(gid1) != nil {
		t.Fatal("the record of a park from before the boot outlived it")
	}
	if r := fh.parkOne(gid1); !r.OK {
		t.Fatalf("the machine could not be parked after its boot: %+v", r)
	}
}
