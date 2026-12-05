package guest

import (
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/triggerrun"
)

// A RunTrigger answered ok with no result is a guestd from before
// 2026-12-02, which dropped its answer: the run's state travels in the
// TriggerRun notify it sent first, so the reply must not end the run.
// Reading the missing state as failed gave every clock fire a false
// failure in the log, and in the api whenever the reply beat the notify
// (DECISIONS I-1900).
func TestRunTriggerWithNoAnswerIsNotFailed(t *testing.T) {
	h := newHarness(t, nil)
	h.gopts.NoTriggerResult = true
	h.create(gid1)
	h.mustOK(cmd(&hostdv1.SetTriggers{GuestId: gid1, Triggers: []*hostdv1.Trigger{{Name: "nightly", Kind: "schedule", PromptPath: "p.md", Enabled: true}}}))
	res := h.mustOK(cmd(&hostdv1.RunTrigger{GuestId: gid1, Trigger: "nightly",
		RunId: "0199aaaa-0000-7000-8000-0000000000c1", Source: triggerrun.SourceClock}))
	got := res.GetTriggerRun()
	if got == nil {
		t.Fatal("no TriggerRun result")
	}
	if got.GetState() != triggerrun.StateWorking {
		t.Fatalf("state = %q, want %q: the guest's notify carries the run's state", got.GetState(), triggerrun.StateWorking)
	}
}

// A guest that answers is taken at its word.
func TestRunTriggerAnswerIsRelayed(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	h.mustOK(cmd(&hostdv1.SetTriggers{GuestId: gid1, Triggers: []*hostdv1.Trigger{{Name: "nightly", Kind: "schedule", PromptPath: "p.md", Enabled: true}}}))
	res := h.mustOK(cmd(&hostdv1.RunTrigger{GuestId: gid1, Trigger: "nightly",
		RunId: "0199aaaa-0000-7000-8000-0000000000c2", Source: triggerrun.SourceClock}))
	if got := res.GetTriggerRun(); got.GetState() != triggerrun.StateWorking || got.GetWindow() != "t-nightly" {
		t.Fatalf("result = %+v, want working in t-nightly", got)
	}
}
