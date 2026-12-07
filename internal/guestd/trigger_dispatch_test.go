package guestd

import (
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/triggerrun"
)

// A RunTrigger's answer reaches hostd. The first draft built the result
// and then dropped it: assign had no case for it, so every clock and hand
// fire answered ok with no result, and hostd read the missing state as
// failed (93 a day for one 15-minute trigger, 2026-12-02).
func TestRunTriggerAnswersOverTheWire(t *testing.T) {
	h := newHarness(t)
	set := h.do(t, &guestdv1.Request{Req: &guestdv1.Request_SetTriggers{SetTriggers: &guestdv1.SetTriggers{
		Triggers: []*guestdv1.Trigger{{Name: "nightly", Kind: "schedule", PromptPath: "p.md"}},
	}}})
	if !set.GetOk() {
		t.Fatalf("SetTriggers: %+v", set.GetError())
	}
	resp := h.do(t, &guestdv1.Request{Req: &guestdv1.Request_RunTrigger{RunTrigger: &guestdv1.RunTrigger{
		Trigger: "nightly", RunId: "0199aaaa-0000-7000-8000-0000000000b1", Source: triggerrun.SourceClock,
	}}})
	if !resp.GetOk() {
		t.Fatalf("RunTrigger: %+v", resp.GetError())
	}
	got := resp.GetTriggerRun()
	if got == nil {
		t.Fatal("RunTrigger answered ok with no result")
	}
	if got.GetState() != triggerrun.StateSkipped || got.GetReason() != triggerrun.ReasonOff {
		t.Fatalf("result = %+v, want skipped/off for a trigger that is off", got)
	}
}

// Every result a Response can carry survives ok(). A new oneof member
// with no case in assign is the same defect waiting for its next field.
func TestAssignCarriesEveryResult(t *testing.T) {
	oneof := (&guestdv1.Response{}).ProtoReflect().Descriptor().Oneofs().ByName("result")
	if oneof == nil {
		t.Fatal("Response has no oneof result")
	}
	fields := oneof.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		src := &guestdv1.Response{}
		m := src.ProtoReflect()
		m.Set(fd, protoreflect.ValueOfMessage(m.NewField(fd).Message()))
		if resp := ok(src.Result); resp.Result == nil {
			t.Errorf("ok() dropped the %s result", fd.Name())
		}
	}
}
