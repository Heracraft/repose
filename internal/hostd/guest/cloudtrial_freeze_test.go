package guest

import (
	"context"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestCloudTrialShortFreezeAfterAndAbuseCPUBypassesUserTimer verifies DECISIONS
// I-2362 in hostd:
//  1. PauseGuest.freeze_after_s shortens the freeze line per guest without
//     changing the host-wide RestSaveAfter default.
//  2. PauseGuest{Reason: "abuse_cpu", FreezeAfterS: 1} bypasses nextUserTimer so
//     a hostile user systemd timer cannot defeat the sustained-CPU guard.
func TestCloudTrialShortFreezeAfterAndAbuseCPUBypassesUserTimer(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)

	// 1. Short freeze_after_s (600s = 10m) freezes after 11m even though host RestSaveAfter is 60m.
	res := fh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1, Reason: "idle", FreezeAfterS: 600}))
	if !res.GetPause().GetPaused() {
		t.Fatalf("pause with FreezeAfterS: %+v", res.GetPause())
	}
	g := fh.guest(gid1)
	if g.Resting == nil || g.Resting.FreezeAfterS != 600 {
		t.Fatalf("Resting = %+v, want FreezeAfterS=600", g.Resting)
	}
	// At 5 minutes paused, not frozen yet.
	g.Resting.Since = fh.m.d.Now().Add(-5 * time.Minute)
	if err := fh.st.PutGuest(g); err != nil {
		t.Fatal(err)
	}
	if n := fh.m.SaveRests(context.Background()); n != 0 {
		t.Fatalf("froze %d at 5m, want 0", n)
	}
	// At 11 minutes paused (past 10m FreezeAfterS, still well under 60m host default), it freezes!
	g = fh.guest(gid1)
	g.Resting.Since = fh.m.d.Now().Add(-11 * time.Minute)
	if err := fh.st.PutGuest(g); err != nil {
		t.Fatal(err)
	}
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d at 11m with FreezeAfterS=600, want 1", n)
	}
	if fh.unitActive(gid1) {
		t.Fatal("hypervisor still running after short freeze")
	}

	// Second guest has a 1-minute user systemd timer that would normally refuse idle pause.
	fh.gopts.OnExec = timerExec(fh.m.d.Now().Add(time.Minute))
	fh.create(gid2)

	// Normal paid idle pause (FreezeAfterS == 0) is refused because of the user timer.
	idleRes := fh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid2, Reason: "idle"}))
	if idleRes.GetPause().GetPaused() || idleRes.GetPause().GetWhyNot() != whyTimerDue {
		t.Fatalf("paid idle pause with user timer: %+v, want refused with %q", idleRes.GetPause(), whyTimerDue)
	}

	// Unpaid trial idle pause (FreezeAfterS > 0) bypasses user timers so a
	// 1-minute user systemd timer cannot defeat the 10m/20m trial idle cadence (I-2362).
	trialIdleRes := fh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid2, Reason: "idle", FreezeAfterS: 600}))
	if !trialIdleRes.GetPause().GetPaused() {
		t.Fatalf("trial idle pause with user timer: %+v, want paused", trialIdleRes.GetPause())
	}
	fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid2, Reason: "connect"}))

	// abuse_cpu also bypasses the user timer and freezes promptly (FreezeAfterS=1).
	abuseRes := fh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid2, Reason: PauseReasonAbuseCPU, FreezeAfterS: 1}))
	if !abuseRes.GetPause().GetPaused() {
		t.Fatalf("abuse_cpu pause with user timer: %+v, want paused", abuseRes.GetPause())
	}
	g = fh.guest(gid2)
	g.Resting.Since = fh.m.d.Now().Add(-2 * time.Second)
	if err := fh.st.PutGuest(g); err != nil {
		t.Fatal(err)
	}
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("abuse_cpu freeze count = %d, want 1", n)
	}
}
