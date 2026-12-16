package guest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/protobuf/proto"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// waitEvents polls the recorder until want events pass or the deadline.
func (h *harness) waitEvents(want func([]*hostdv1.Event) bool) []*hostdv1.Event {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.rec.mu.Lock()
		evs := append([]*hostdv1.Event(nil), h.rec.events...)
		h.rec.mu.Unlock()
		if want(evs) || time.Now().After(deadline) {
			return evs
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestGuestWarningKindAndDetailAreHostWritten: a guest's Warning reaches the
// api with a kind from the fixed set and a detail hostd wrote, so neither a
// label value nor a log line carries a sentence the guest chose.
func TestGuestWarningKindAndDetailAreHostWritten(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	gd := h.guestd(gid1)
	send := func(kind, detail string) {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_Warning{Warning: &guestdv1.Warning{Kind: kind, Detail: detail}}}); err != nil {
			t.Fatal(err)
		}
	}
	send(strings.Repeat("k", 100000), "secret tenant text")
	send("disk_high", "root filesystem is 93 percent full")
	send("oom", "xmrig\x00\x1b[31m-very-long-process-name")
	send("store_path_missing", "/nix/store/abc-tenant-thing")
	// herdr_down (I-507) keeps its kind; its detail is hostd's own.
	send("herdr_down", "/home/dev/.config/herdr/herdr.sock: connection refused")
	warnings := func(evs []*hostdv1.Event) []*hostdv1.HostWarning {
		var out []*hostdv1.HostWarning
		for _, e := range evs {
			if w := e.GetHostWarning(); w != nil {
				out = append(out, w)
			}
		}
		return out
	}
	got := warnings(h.waitEvents(func(e []*hostdv1.Event) bool { return len(warnings(e)) >= 5 }))
	if len(got) != 5 {
		t.Fatalf("warnings %v", got)
	}
	want := []struct{ Kind, Detail string }{
		{Kind: "guest_other", Detail: "guest " + gid1},
		{Kind: "disk_high", Detail: "guest " + gid1 + ": root filesystem is 93 percent full"},
		{Kind: "oom", Detail: "guest " + gid1 + ": killed xmrig31m-very-l"},
		{Kind: "store_path_missing", Detail: "guest " + gid1},
		{Kind: "herdr_down", Detail: "guest " + gid1},
	}
	for i, w := range want {
		if got[i].Kind != w.Kind || got[i].Detail != w.Detail {
			t.Errorf("warning %d: got %q %q, want %q %q", i, got[i].Kind, got[i].Detail, w.Kind, w.Detail)
		}
	}
}

// TestOOMWarningCarriesTheProcess: an `oom` warning reads `killed claude`
// whether guestd sent the bare name (I-1943) or an older guestd's
// sentence, and carries guest_id, process, kills and whole_machine for
// the api's notice.
func TestOOMWarningCarriesTheProcess(t *testing.T) {
	cases := []struct {
		in   *guestdv1.Warning
		want *hostdv1.HostWarning
	}{
		{&guestdv1.Warning{Kind: "oom", Detail: "claude", Process: "claude", Kills: 4, WholeMachine: true},
			&hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid1 + ": killed claude", GuestId: gid1, Process: "claude", Kills: 4, WholeMachine: true}},
		// An older guestd's sentence, which read "killed the kernel kille".
		{&guestdv1.Warning{Kind: "oom", Detail: "the kernel killed claude"},
			&hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid1 + ": killed claude", GuestId: gid1, Process: "claude"}},
		{&guestdv1.Warning{Kind: "oom", Detail: "the kernel reported an out-of-memory condition"},
			&hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid1 + ": out of memory", GuestId: gid1}},
		{&guestdv1.Warning{Kind: "oom", Process: "rm -rf /;$(x)\nlong-long-long", Kills: 1 << 30, WholeMachine: true},
			&hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid1 + ": killed rm-rfxlong-long", GuestId: gid1, Process: "rm-rfxlong-long", Kills: maxKills, WholeMachine: true}},
	}
	for i, c := range cases {
		if got := cleanWarning(gid1, c.in); !proto.Equal(got, c.want) {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

// TestGuestAgentEventsAreBounded: kinds outside the guest set are dropped
// and counted; agent, window and summary are cut to their caps as valid
// UTF-8.
func TestGuestAgentEventsAreBounded(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	gd := h.guestd(gid1)
	send := func(ae *guestdv1.AgentEvent) {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_AgentEvent{AgentEvent: ae}}); err != nil {
			t.Fatal(err)
		}
	}
	send(&guestdv1.AgentEvent{Agent: "claude", Kind: "billing_stopped", Summary: "spoof"})
	send(&guestdv1.AgentEvent{Agent: strings.Repeat("a", 400000), Kind: "agent_message", TmuxWindow: strings.Repeat("é", 400000), Summary: strings.Repeat("é", 4000) + "\x00"})
	h.waitEvents(func(e []*hostdv1.Event) bool {
		for _, ev := range e {
			if ev.GetAgentEvent() != nil {
				return true
			}
		}
		return false
	})
	time.Sleep(50 * time.Millisecond) // anything dropped would have arrived by now
	evs := h.waitEvents(func(e []*hostdv1.Event) bool { return true })
	var got []*hostdv1.AgentEvent
	for _, e := range evs {
		if a := e.GetAgentEvent(); a != nil {
			got = append(got, a)
		}
	}
	if len(got) != 1 {
		t.Fatalf("agent events %v", got)
	}
	a := got[0]
	if a.Kind != "agent_message" || a.Agent != "unknown" || len(a.TmuxWindow) > capWindow || len(a.Summary) > capSummary ||
		!utf8.ValidString(a.TmuxWindow) || !utf8.ValidString(a.Summary) || strings.ContainsRune(a.Summary, 0) {
		t.Fatalf("not bounded: kind %q agent %q window %d bytes summary %d bytes", a.Kind, a.Agent, len(a.TmuxWindow), len(a.Summary))
	}
	if n := testutil.ToFloat64(h.metrics.GuestNotifyDropped.WithLabelValues("invalid")); n != 1 {
		t.Fatalf("invalid drops %v, want 1", n)
	}
}

// TestGuestQuestionIsBounded: a question id that is not a uuid, or a state a
// guest may not send, is dropped; options are capped.
func TestGuestQuestionIsBounded(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	gd := h.guestd(gid1)
	send := func(q *guestdv1.Question) {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: q}}); err != nil {
			t.Fatal(err)
		}
	}
	send(&guestdv1.Question{QuestionId: "not-a-uuid", Text: "x"})
	send(&guestdv1.Question{QuestionId: "0199aaaa-0000-7000-8000-00000000000c", Text: "x", State: "answered"})
	send(&guestdv1.Question{QuestionId: "0199aaaa-0000-7000-8000-00000000000d", Text: "x", Options: []string{"a", strings.Repeat("b", 1000), "c", "d", "e"}})
	h.waitEvents(func(e []*hostdv1.Event) bool {
		for _, ev := range e {
			if ev.GetAgentQuestion() != nil {
				return true
			}
		}
		return false
	})
	time.Sleep(50 * time.Millisecond) // anything dropped would have arrived by now
	evs := h.waitEvents(func(e []*hostdv1.Event) bool { return true })
	var got []*hostdv1.AgentQuestion
	for _, e := range evs {
		if q := e.GetAgentQuestion(); q != nil {
			got = append(got, q)
		}
	}
	if len(got) != 1 || got[0].QuestionId != "0199aaaa-0000-7000-8000-00000000000d" || len(got[0].Options) != capOptions || len(got[0].Options[1]) != capOption {
		t.Fatalf("questions %v", got)
	}
}

// TestGuestNotifyFloodIsRateLimited: a guest sending as fast as it can gets
// its burst through and no more, and the drops are counted.
func TestGuestNotifyFloodIsRateLimited(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	gd := h.guestd(gid1)
	const sent = 200
	for i := 0; i < sent; i++ {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_AgentEvent{AgentEvent: &guestdv1.AgentEvent{Agent: "shell", Kind: "agent_message", Summary: "m"}}}); err != nil {
			t.Fatal(err)
		}
	}
	dropped := func() float64 {
		return testutil.ToFloat64(h.metrics.GuestNotifyDropped.WithLabelValues("rate_limited"))
	}
	forwarded := func(evs []*hostdv1.Event) int {
		n := 0
		for _, e := range evs {
			if e.GetAgentEvent() != nil {
				n++
			}
		}
		return n
	}
	n := forwarded(h.waitEvents(func(e []*hostdv1.Event) bool { return float64(forwarded(e))+dropped() >= sent }))
	// The flood takes well under one refill interval here; allow a couple
	// of refills on a slow runner.
	if n < notifyBurst || n > notifyBurst+3 {
		t.Fatalf("forwarded %d of %d, want about the burst of %d", n, sent, notifyBurst)
	}
	if float64(n)+dropped() != sent {
		t.Fatalf("forwarded %d + dropped %v != sent %d", n, dropped(), sent)
	}
}

// TestBucketRefills: the bucket refills at one per notifyEvery up to the
// burst.
func TestBucketRefills(t *testing.T) {
	var b bucket
	t0 := time.Unix(1000, 0)
	for i := 0; i < notifyBurst; i++ {
		if !b.take(t0) {
			t.Fatalf("burst refused at %d", i)
		}
	}
	if b.take(t0) {
		t.Fatal("past the burst")
	}
	if !b.take(t0.Add(notifyEvery)) || b.take(t0.Add(notifyEvery)) {
		t.Fatal("one refill should give exactly one")
	}
	t1 := t0.Add(time.Hour)
	for i := 0; i < notifyBurst; i++ {
		if !b.take(t1) {
			t.Fatalf("refill capped below the burst at %d", i)
		}
	}
	if b.take(t1) {
		t.Fatal("refill past the burst")
	}
}

// TestSampleGuestFieldsAreCleaned: a guestd answering Sample with names
// Postgres refuses (a NUL; protobuf already refuses invalid UTF-8) or with
// endless lists has them
// cleaned and capped before they join the host's Samples.
func TestSampleGuestFieldsAreCleaned(t *testing.T) {
	h := newHarness(t, nil)
	var procs []*hostdv1.ProcSample
	for i := 0; i < 1000; i++ {
		procs = append(procs, &hostdv1.ProcSample{Comm: "bad\x00\x1b" + strings.Repeat("x", 100), CpuNsDelta: 1})
	}
	var agents []*hostdv1.AgentProc
	for i := 0; i < 1000; i++ {
		agents = append(agents, &hostdv1.AgentProc{Agent: "cl\x00aude", TmuxWindow: "w\x00\x07", State: "pwned"})
	}
	h.gopts.Sample = &guestdv1.SampleResult{Signals: &hostdv1.GuestSignals{SshSessions: 2, Agents: agents}, Procs: procs}
	h.create(gid1)
	s := h.m.CollectSamples(context.Background())
	gs := s.Guests[0]
	if !gs.Signals.GuestdOk || gs.Signals.SshSessions != 2 || len(gs.Procs) != capProcs || len(gs.Signals.Agents) != capAgentProcs {
		t.Fatalf("signals %d agents, %d procs, ok %v", len(gs.Signals.Agents), len(gs.Procs), gs.Signals.GuestdOk)
	}
	for _, p := range gs.Procs {
		if len(p.Comm) > capComm || !utf8.ValidString(p.Comm) || strings.ContainsRune(p.Comm, 0) {
			t.Fatalf("comm %q", p.Comm)
		}
	}
	for _, a := range gs.Signals.Agents {
		if a.Agent != "unknown" || a.State != "unknown" || !utf8.ValidString(a.TmuxWindow) || strings.ContainsRune(a.TmuxWindow, 0) {
			t.Fatalf("agent %+v", a)
		}
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"ok\nline\ttab": "ok\nline\ttab",
		"nul\x00bell\a": "nulbell",
		"bad\xffutf":    "bad?utf",
		"\x1b[2Jclear":  "[2Jclear",
	} {
		if got := cleanText(in, 100); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanText(strings.Repeat("é", 10), 5); got != "éé" {
		t.Errorf("cut mid-rune: %q", got)
	}
	if got := cleanToken("Claude", 32); got != "unknown" {
		t.Errorf("token %q", got)
	}
	if got := cleanToken("open-code_2", 32); got != "open-code_2" {
		t.Errorf("token %q", got)
	}
}

// TestGuestCloseCarriesItsReasonAndPassesAFullBucket (I-690): a close
// carries a reason from the fixed set (anything else becomes ""), and the
// close of a question hostd passed as open gets through an empty bucket,
// once. A close of an id hostd never saw open, or a second close of one,
// takes a token like any notification, so a guest cannot flood the host's
// stream with made-up closes.
func TestGuestCloseCarriesItsReasonAndPassesAFullBucket(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	gd := h.guestd(gid1)
	const a1, a2, a3 = "0199aaaa-0000-7000-8000-0000000000a1", "0199aaaa-0000-7000-8000-0000000000a2", "0199aaaa-0000-7000-8000-0000000000a3"
	for _, id := range []string{a1, a2} {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: &guestdv1.Question{QuestionId: id, Agent: "claude", Text: "q?"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 200; i++ {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_AgentEvent{AgentEvent: &guestdv1.AgentEvent{Agent: "shell", Kind: "agent_message", Summary: "m"}}}); err != nil {
			t.Fatal(err)
		}
	}
	closes := []*guestdv1.Question{
		{QuestionId: a1, State: "cancelled", Reason: "terminal"},
		{QuestionId: a2, State: "cancelled", Reason: "made-up"},
		{QuestionId: a3, State: "expired"},                        // never seen open
		{QuestionId: a1, State: "cancelled", Reason: "withdrawn"}, // closed already
	}
	for _, q := range closes {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: q}}); err != nil {
			t.Fatal(err)
		}
	}
	closed := func(e []*hostdv1.Event) map[string][]string {
		got := map[string][]string{}
		for _, ev := range e {
			if q := ev.GetAgentQuestion(); q != nil && q.State != "" {
				got[q.QuestionId] = append(got[q.QuestionId], q.State+"/"+q.Reason)
			}
		}
		return got
	}
	h.waitEvents(func(e []*hostdv1.Event) bool { return len(closed(e)) >= 2 })
	time.Sleep(50 * time.Millisecond) // anything else would have arrived by now
	got := closed(h.waitEvents(func([]*hostdv1.Event) bool { return true }))
	want := map[string][]string{a1: {"cancelled/terminal"}, a2: {"cancelled/"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("closes %v, want %v", got, want)
	}
}

// TestAgentDoneAndRunningAreAccepted: agent_done (I-688) is a guest kind
// and running (I-694) a guest agent state.
func TestAgentDoneAndRunningAreAccepted(t *testing.T) {
	if _, ok := cleanAgentEvent(gid1, "claude", "agent_done", "PR is up", "claude"); !ok {
		t.Fatal("agent_done refused")
	}
	out := cleanSignals(&hostdv1.GuestSignals{Agents: []*hostdv1.AgentProc{{Agent: "pi", TmuxWindow: "pi", State: "running"}}}, time.Now())
	if out.Agents[0].State != "running" {
		t.Fatalf("running became %q", out.Agents[0].State)
	}
}

// TestCleanSignalsCarriesTheInputTimeAndHoldsItToTheHostClock
// (DECISIONS I-1272): hostd passes the guest's last input time on, which
// is what the api's presence hold reads, and never past its own clock --
// a guest is the tenant's, and one that dated its input in the future
// would hold its own notifications back for as long as it liked.
func TestCleanSignalsCarriesTheInputTimeAndHoldsItToTheHostClock(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	typed := uint64(now.Add(-90 * time.Second).Unix())
	if got := cleanSignals(&hostdv1.GuestSignals{LastInputUnix: typed}, now).GetLastInputUnix(); got != typed {
		t.Fatalf("last_input_unix %d, want %d: the hold never sees it otherwise", got, typed)
	}
	if got := cleanSignals(&hostdv1.GuestSignals{LastInputUnix: uint64(now.Add(time.Hour).Unix())}, now).GetLastInputUnix(); got != uint64(now.Unix()) {
		t.Fatalf("a future input time became %d, want the host's clock %d", got, now.Unix())
	}
	// A guestd from before I-1272 sends nothing, and 0 is what the api
	// reads as "fall back to the session counts".
	if got := cleanSignals(&hostdv1.GuestSignals{TmuxClients: 1}, now).GetLastInputUnix(); got != 0 {
		t.Fatalf("last_input_unix %d from a guestd without one, want 0", got)
	}
}

// TestCleanLink (DECISIONS I-931): hostd keeps a link the rule passes and
// drops one it refuses, keeping the event.
func TestCleanLink(t *testing.T) {
	if u, l := cleanLink(" http://localhost:8742/a ", "Compare\u202e resumes"); u != "http://localhost:8742/a" || l != "Compare resumes" {
		t.Fatalf("%q %q", u, l)
	}
	for _, bad := range [][2]string{{"javascript:alert(1)", ""}, {"https://u:p@x.example/", "x"}, {"", "label only"}} {
		if u, l := cleanLink(bad[0], bad[1]); u != "" || l != "" {
			t.Errorf("%v kept as %q %q", bad, u, l)
		}
	}
}

// TestGuestTriggerRunIsBounded: a guest's TriggerRun reaches the api as
// an event, and everything a guest chose is bounded on the way
// (DECISIONS I-1256). A run id that is not a uuid, or a state a guest
// may not send, is dropped; a reason that is not one of the enum is
// read as a gate's own line and capped; the dedupe key is capped; a
// source nobody defined becomes empty.
func TestGuestTriggerRunIsBounded(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	gd := h.guestd(gid1)
	send := func(r *guestdv1.TriggerRun) {
		if err := gd.Notify(&guestdv1.Notify{N: &guestdv1.Notify_TriggerRun{TriggerRun: r}}); err != nil {
			t.Fatal(err)
		}
	}
	const good = "0199aaaa-0000-7000-8000-0000000000a1"
	send(&guestdv1.TriggerRun{RunId: "not-a-uuid", Trigger: "apply", State: "done"})
	send(&guestdv1.TriggerRun{RunId: "0199aaaa-0000-7000-8000-0000000000a2", Trigger: "apply", State: "pending"})
	send(&guestdv1.TriggerRun{RunId: "0199aaaa-0000-7000-8000-0000000000a3", State: "done"})
	send(&guestdv1.TriggerRun{
		RunId: good, Trigger: "apply", State: "failed",
		Reason:    "gated: " + strings.Repeat("x", 1000),
		Summary:   strings.Repeat("s", 4000),
		Window:    strings.Repeat("w", 500),
		DedupeKey: strings.Repeat("k", 500),
		Source:    "nonsense",
	})
	h.waitEvents(func(e []*hostdv1.Event) bool {
		for _, ev := range e {
			if ev.GetTriggerRun() != nil {
				return true
			}
		}
		return false
	})
	time.Sleep(50 * time.Millisecond) // anything dropped would have arrived by now
	var got []*hostdv1.TriggerRunEvent
	for _, e := range h.waitEvents(func(e []*hostdv1.Event) bool { return true }) {
		if r := e.GetTriggerRun(); r != nil {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("trigger run events %v, want the one that is well formed", got)
	}
	r := got[0]
	switch {
	case r.RunId != good:
		t.Errorf("run id %q", r.RunId)
	case len(r.Reason) > capTriggerReason:
		t.Errorf("a gate's line is %d bytes, over the %d cap", len(r.Reason), capTriggerReason)
	case len(r.Summary) > capSummary:
		t.Errorf("summary %d bytes, over the %d cap", len(r.Summary), capSummary)
	case len(r.Window) > capWindow:
		t.Errorf("window %d bytes, over the %d cap", len(r.Window), capWindow)
	case len(r.DedupeKey) > capDedupeKey:
		t.Errorf("dedupe key %d bytes, over the %d cap", len(r.DedupeKey), capDedupeKey)
	case r.Source != "":
		t.Errorf("source %q was taken from the guest unchecked", r.Source)
	case r.Trigger != "apply":
		t.Errorf("trigger %q", r.Trigger)
	}
}

// TestCleanSignalsKeepsTheAgentID (I-1676): a windowless agent's opaque
// id and a window agent's terminal reach the api, bounded to one line;
// an id in any other form, a process number above all, is dropped, so
// a guest cannot send the api a pid under this field.
func TestCleanSignalsKeepsTheAgentID(t *testing.T) {
	out := cleanSignals(&hostdv1.GuestSignals{Agents: []*hostdv1.AgentProc{
		{Agent: "claude", State: "working", AgentId: "a0123456789abcdef"},
		{Agent: "claude", TmuxWindow: "claude", State: "idle", AgentId: "afedcba9876543210", Terminal: "tmux:claude"},
		{Agent: "claude", State: "idle", AgentId: "501:4100"},
		{Agent: "claude", TmuxWindow: "x", State: "idle", AgentId: "herdr:claude (herdr)", Terminal: "herdr:claude (herdr)"},
		{Agent: "claude", TmuxWindow: "y", State: "idle", AgentId: "a1\n", Terminal: "/proc/501"},
	}}, time.Now())
	a := out.GetAgents()
	if a[0].GetAgentId() != "a0123456789abcdef" || a[0].GetTmuxWindow() != "" || a[0].GetTerminal() != "" {
		t.Fatalf("windowless = %+v", a[0])
	}
	if a[1].GetAgentId() != "afedcba9876543210" || a[1].GetTerminal() != "tmux:claude" {
		t.Fatalf("window = %+v", a[1])
	}
	if a[2].GetAgentId() != "" {
		t.Fatalf("a process number passed as agent_id: %+v", a[2])
	}
	if a[3].GetAgentId() != "herdr:claude (herdr)" || a[3].GetTerminal() != "herdr:claude (herdr)" {
		t.Fatalf("herdr = %+v", a[3])
	}
	if a[4].GetAgentId() != "" || a[4].GetTerminal() != "" {
		t.Fatalf("a malformed id or terminal passed: %+v", a[4])
	}
}

// TestCleanSignalsCarriesAWindowlessAgentsStartAndInbox (I-1784): the
// start time and the inbox flag of an agent with no terminal reach the
// api; a start in the future is the guest's to make up, so the host's
// clock is its ceiling, and a window's agent carries neither.
func TestCleanSignalsCarriesAWindowlessAgentsStartAndInbox(t *testing.T) {
	now := time.Unix(1764500000, 0)
	out := cleanSignals(&hostdv1.GuestSignals{Agents: []*hostdv1.AgentProc{
		{Agent: "claude", State: "idle", AgentId: "a0123456789abcdef", StartedUnix: 1764400000, Inbox: true},
		{Agent: "claude", State: "idle", AgentId: "a0123456789abcdee", StartedUnix: 1764600000},
		{Agent: "claude", TmuxWindow: "claude", State: "idle", AgentId: "afedcba9876543210", Terminal: "tmux:claude", StartedUnix: 1764400000, Inbox: true},
	}}, now)
	a := out.GetAgents()
	if a[0].GetStartedUnix() != 1764400000 || !a[0].GetInbox() {
		t.Errorf("windowless = %+v, want its start and inbox", a[0])
	}
	if a[1].GetStartedUnix() != 1764500000 || a[1].GetInbox() {
		t.Errorf("future start = %+v, want the host's now and no inbox", a[1])
	}
	if a[2].GetStartedUnix() != 0 || a[2].GetInbox() {
		t.Errorf("window = %+v, want neither", a[2])
	}
}

// TestATriggerRunsDuplicateLinkIsARunIDOrNothing (DECISIONS I-1898): a
// duplicate's link to the run that let its event in reaches the api when
// it is a run id, and is dropped, keeping the event, when it is anything
// else a guest chose to send.
func TestATriggerRunsDuplicateLinkIsARunIDOrNothing(t *testing.T) {
	const of = "0199aaaa-0000-7000-8000-0000000000b1"
	base := func(dup string) *guestdv1.TriggerRun {
		return &guestdv1.TriggerRun{RunId: "0199aaaa-0000-7000-8000-0000000000b2", Trigger: "apply",
			State: "skipped", Reason: "duplicate", DedupeKey: "d1", DuplicateOf: dup}
	}
	ev, ok := cleanTriggerRun(gid1, base(of))
	if !ok || ev.GetDuplicateOf() != of || ev.GetDedupeKey() != "d1" {
		t.Fatalf("a duplicate's link was not relayed: %+v %v", ev, ok)
	}
	for _, bad := range []string{"not-a-run", strings.Repeat("x", 500), of + "\nmore"} {
		ev, ok := cleanTriggerRun(gid1, base(bad))
		if !ok {
			t.Errorf("a bad link %q dropped the whole event", bad)
			continue
		}
		if ev.GetDuplicateOf() != "" {
			t.Errorf("a link %q reached the api", bad)
		}
	}
}

// TestCleanSignalsWorkspaceMultithreadAnd32Cap verifies DECISIONS I-2584
// directly against hostd's cleanSignals() / cleanAgentID / capAgentProcs=32:
//  1. 4 working Workspace agy threads + 2 subagent completed hooks on shared
//     agy daemon PID -> cleanSignals preserves all 4 working with valid
//     ^a[0-9a-f]{16}$ IDs and zero thread title/ID leaks.
//  2. 40 idle Workspace threads + 2 working Workspace threads -> working
//     threads sort first and survive capAgentProcs=32 truncation.
//  3. SIGKILL / dead wsPID -> cleanSignals immediately sees 0 Workspace peers.
func TestCleanSignalsWorkspaceMultithreadAnd32Cap(t *testing.T) {
	root := t.TempDir()
	paths := sysdep.Paths{Root: root}
	writeProc := func(pid, ppid int, comm, start string) {
		t.Helper()
		dir := paths.ProcPID(fmt.Sprint(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %s 0 0\n", pid, comm, ppid, start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeProc(400, 1, "repose-workspace", "1000")
	writeProc(500, 400, "agy", "1100")

	now := time.Unix(1764500000, 0)
	nop := slog.New(slog.NewJSONHandler(io.Discard, nil))
	w := sample.NewWatcher(paths, &sysdep.FakeRunner{}, &sysdep.FakeDocker{Up: true}, fixedSlug("demo"), nopEmitter{}, nop, func() time.Time { return now })
	rl := relay.New(relay.Config{
		Source:                w,
		ProcRoot:              paths.Proc(),
		Now:                   func() time.Time { return now },
		Log:                   nop,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 400 },
	})
	w.SetWorkspaceSource(rl.WorkspaceSignals)

	// 1. 4 working Workspace agy threads + 2 subagent completed hooks on shared agy daemon PID 500.
	if err := rl.SyncWorkspace(400, relay.WorkspaceSyncRequest{
		DaemonPIDs: []relay.WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
		Peers: []relay.WorkspacePeer{
			{ID: "ws-1", ThreadID: "secret-thr-1", Name: "secret-1", Title: "Secret Title 1", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-2", ThreadID: "secret-thr-2", Name: "secret-2", Title: "Secret Title 2", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-3", ThreadID: "secret-thr-3", Name: "secret-3", Title: "Secret Title 3", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-4", ThreadID: "secret-thr-4", Name: "secret-4", Title: "Secret Title 4", Agent: "agy", State: sample.StateWorking},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}
	// Even if raw daemon hooks had entered w.agents, Signals() deduplicates them
	// immediately and Refresh() prunes them from w.agents.
	w.RecordAgentHook(sample.AgentHook{Agent: "agy", Kind: sample.KindCompleted, Proc: "500:1100", SessionID: "sub-a"}, now)
	w.RecordAgentHook(sample.AgentHook{Agent: "agy", Kind: sample.KindCompleted, Proc: "500:1100", SessionID: "sub-b"}, now)

	sig, _ := w.Signals()
	cleaned := cleanSignals(sig, now)
	if len(cleaned.GetAgents()) != 4 {
		t.Fatalf("case 1: cleaned agents = %d (%+v), want 4 working", len(cleaned.GetAgents()), cleaned.GetAgents())
	}
	w.Refresh(context.Background())
	for _, a := range cleaned.GetAgents() {
		if a.GetAgent() != "agy" || a.GetState() != "working" || a.GetTmuxWindow() != "" || a.GetTerminal() != "" {
			t.Fatalf("case 1: unexpected agent = %+v", a)
		}
		if !opaqueAgentID.MatchString(a.GetAgentId()) {
			t.Fatalf("case 1: agent_id %q failed cleanAgentID regex", a.GetAgentId())
		}
		if strings.Contains(a.GetAgentId(), "secret") || strings.Contains(a.GetTmuxWindow(), "secret") {
			t.Fatalf("case 1: leaked secret thread metadata in %+v", a)
		}
	}

	// 2. 40 idle Workspace threads + 2 working Workspace threads -> both working survive capAgentProcs=32.
	peers := make([]relay.WorkspacePeer, 0, 42)
	for i := 0; i < 40; i++ {
		peers = append(peers, relay.WorkspacePeer{
			ID: fmt.Sprintf("ws-i-%02d", i), ThreadID: fmt.Sprintf("thr-i-%02d", i),
			Name: fmt.Sprintf("idle-%02d", i), Agent: "agy", State: sample.StateIdle,
		})
	}
	peers = append(peers,
		relay.WorkspacePeer{ID: "ws-w-1", ThreadID: "thr-w-1", Name: "work-1", Agent: "agy", State: sample.StateWorking},
		relay.WorkspacePeer{ID: "ws-w-2", ThreadID: "thr-w-2", Name: "work-2", Agent: "claude", State: sample.StateWorking},
	)
	if err := rl.SyncWorkspace(400, relay.WorkspaceSyncRequest{
		DaemonPIDs: []relay.WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
		Peers:      peers,
	}); err != nil {
		t.Fatalf("SyncWorkspace 42: %v", err)
	}
	sig, _ = w.Signals()
	cleaned = cleanSignals(sig, now)
	if len(cleaned.GetAgents()) != capAgentProcs {
		t.Fatalf("case 2: cleaned len = %d, want %d", len(cleaned.GetAgents()), capAgentProcs)
	}
	workingAfterCap := 0
	for i, a := range cleaned.GetAgents() {
		if !opaqueAgentID.MatchString(a.GetAgentId()) {
			t.Fatalf("case 2: agent[%d] invalid id %q", i, a.GetAgentId())
		}
		if a.GetState() == "working" {
			workingAfterCap++
		}
	}
	if workingAfterCap != 2 || cleaned.GetAgents()[0].GetState() != "working" || cleaned.GetAgents()[1].GetState() != "working" {
		t.Fatalf("case 2: workingAfterCap = %d, first two = %s,%s; want 2 working at front",
			workingAfterCap, cleaned.GetAgents()[0].GetState(), cleaned.GetAgents()[1].GetState())
	}

	// 3. SIGKILL repose-workspace (remove /proc/400) -> immediately reaps stale Workspace peers.
	if err := os.RemoveAll(paths.ProcPID("400")); err != nil {
		t.Fatal(err)
	}
	sig, _ = w.Signals()
	cleaned = cleanSignals(sig, now)
	if len(cleaned.GetAgents()) != 0 {
		t.Fatalf("case 3: stale Workspace peers survived SIGKILL: %+v", cleaned.GetAgents())
	}
}

type nopEmitter struct{}

func (nopEmitter) AgentState(string, string, string)         {}
func (nopEmitter) AgentEvent(string, string, string, string) {}
func (nopEmitter) Warn(string, string)                       {}

type fixedSlug string

func (s fixedSlug) Slug() string { return string(s) }
