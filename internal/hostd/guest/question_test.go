package guest

import (
	"strings"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestQuestionNotifyBecomesAnAgentQuestion: a guest's repose-ask reaches
// the api as an AgentQuestion carrying every field (DECISIONS I-244).
func TestQuestionNotifyBecomesAnAgentQuestion(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	q := &guestdv1.Question{QuestionId: "0199aaaa-0000-7000-8000-00000000000a", Agent: "claude", TmuxWindow: "claude",
		Text: "Drop the legacy table?", Options: []string{"yes", "no"}, TimeoutS: 1800}
	if err := h.guestd(gid1).Notify(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: q}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.rec.mu.Lock()
		for _, e := range h.rec.events {
			if a := e.GetAgentQuestion(); a != nil {
				h.rec.mu.Unlock()
				if a.GuestId != gid1 || a.QuestionId != q.QuestionId || a.Text != q.Text || len(a.Options) != 2 || a.TimeoutS != 1800 || a.TmuxWindow != "claude" || a.State != "" {
					t.Fatalf("agent question lost fields: %+v", a)
				}
				return
			}
		}
		h.rec.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the question was not forwarded")
}

// TestAnswerQuestionReachesGuestd: the command is relayed as the guestd
// request of the same name, and a stopped guest is not_found, which the
// api treats as final.
func TestAnswerQuestionReachesGuestd(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	a := &hostdv1.AnswerQuestion{GuestId: gid1, QuestionId: "0199aaaa-0000-7000-8000-00000000000b", Status: "answered", Answer: "yes"}
	h.mustOK(cmd(a))
	var got *guestdv1.AnswerQuestion
	for _, c := range h.guestd(gid1).Calls() {
		if r := c.Req.GetAnswerQuestion(); r != nil {
			got = r
		}
	}
	if got == nil || got.QuestionId != a.QuestionId || got.Status != "answered" || got.Answer != "yes" {
		t.Fatalf("guestd got %+v", got)
	}

	h.mustFail(cmd(&hostdv1.AnswerQuestion{GuestId: gid1, QuestionId: a.QuestionId}), CodeInvalidArgument)

	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	h.mustFail(cmd(a), CodeNotFound)
}

// TestAnswerQuestionUnknownToGuestdIsNotFound: guestd's not_found (the
// guest rebooted and its tmpfs forgot the question) passes through as
// not_found rather than becoming internal.
func TestAnswerQuestionUnknownToGuestdIsNotFound(t *testing.T) {
	h := newHarness(t, nil)
	h.gopts.Fail = map[string]*guestdv1.Error{"AnswerQuestion": {Code: "not_found", Message: "no question"}}
	h.create(gid1)
	h.mustFail(cmd(&hostdv1.AnswerQuestion{GuestId: gid1, QuestionId: "q", Status: "answered"}), CodeNotFound)
}

// TestSayToAgentReachesGuestd (DECISIONS I-1144): the command is relayed
// as the guestd request of the same name with every field, its
// SayResult comes back on the result, and a stopped guest, which runs no
// agent, is not_found.
func TestSayToAgentReachesGuestd(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	m := &hostdv1.SayToAgent{GuestId: gid1, SayId: "0199aaaa-0000-7000-8000-00000000001c",
		Window: "claude", Text: "run the tests before you commit", Sender: "heracraft", FromOwner: true}
	res := h.mustOK(cmd(m))
	if sr := res.GetSay(); sr == nil || sr.GetState() != "delivered" || sr.GetWindow() != "claude" {
		t.Fatalf("result payload = %+v, want the guest's SayResult", res.GetSay())
	}
	var got *guestdv1.SayToAgent
	for _, c := range h.guestd(gid1).Calls() {
		if r := c.Req.GetSayToAgent(); r != nil {
			got = r
		}
	}
	if got == nil || got.SayId != m.SayId || got.Window != "claude" || got.Text != m.Text || got.Sender != "heracraft" || !got.FromOwner {
		t.Fatalf("guestd got %+v", got)
	}

	h.mustFail(cmd(&hostdv1.SayToAgent{GuestId: gid1, SayId: m.SayId}), CodeInvalidArgument)
	h.mustFail(cmd(&hostdv1.SayToAgent{GuestId: gid1, Text: "hello"}), CodeInvalidArgument)

	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	h.mustFail(cmd(m), CodeNotFound)
}

// TestSayToAgentRefusalKeepsItsCode (DECISIONS I-1144): guestd's
// invalid_argument, which is how it names the windows when several
// agents run, reaches the api as invalid_argument and not internal.
func TestSayToAgentRefusalKeepsItsCode(t *testing.T) {
	h := newHarness(t, nil)
	h.gopts.Fail = map[string]*guestdv1.Error{"SayToAgent": {Code: "invalid_argument", Message: "2 agents are running: claude, codex. Name one with --agent"}}
	h.create(gid1)
	res := h.mustFail(cmd(&hostdv1.SayToAgent{GuestId: gid1, SayId: "s", Text: "hi"}), CodeInvalidArgument)
	if !strings.Contains(res.GetError().GetMessage(), "claude, codex") {
		t.Fatalf("the refusal lost the windows: %q", res.GetError().GetMessage())
	}
}

// TestSayToAgentRefusalIsTheGuestsSentence (DECISIONS I-1764): the
// sentence a refusal carries is shown to the sender as it is, so hostd
// passes guestd's words through without a prefix of its own, and
// at_dialog (the agent's terminal shows a dialog, ENG-232) keeps its
// code too.
func TestSayToAgentRefusalIsTheGuestsSentence(t *testing.T) {
	for _, code := range []string{"not_found", "invalid_argument", "at_dialog"} {
		h := newHarness(t, nil)
		msg := "claude is asking whether you trust the folder it started in, so your message was not typed. Answer it in its terminal, then send the message again"
		h.gopts.Fail = map[string]*guestdv1.Error{"SayToAgent": {Code: code, Message: msg}}
		h.create(gid1)
		res := h.mustFail(cmd(&hostdv1.SayToAgent{GuestId: gid1, SayId: "s", Text: "hi"}), code)
		if got := res.GetError().GetMessage(); got != msg {
			t.Fatalf("%s: message %q, want guestd's %q", code, got, msg)
		}
	}
}

// TestAnswerQuestionExtendedRelaysTheDeadline (DECISIONS I-1242): a hold
// reaches guestd as the same request with status extended and its
// expires_unix, and a guestd from before it, which answers
// invalid_argument, keeps that code so the api logs it and closes nothing.
func TestAnswerQuestionExtendedRelaysTheDeadline(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	a := &hostdv1.AnswerQuestion{GuestId: gid1, QuestionId: "0199aaaa-0000-7000-8000-00000000000c", Status: "extended", ExpiresUnix: 1794800000}
	h.mustOK(cmd(a))
	var got *guestdv1.AnswerQuestion
	for _, c := range h.guestd(gid1).Calls() {
		if r := c.Req.GetAnswerQuestion(); r != nil {
			got = r
		}
	}
	if got == nil || got.QuestionId != a.QuestionId || got.Status != "extended" || got.ExpiresUnix != 1794800000 || got.Answer != "" {
		t.Fatalf("guestd got %+v", got)
	}

	h2 := newHarness(t, nil)
	h2.gopts.Fail = map[string]*guestdv1.Error{"AnswerQuestion": {Code: "invalid_argument", Message: "unknown status \"extended\""}}
	h2.create(gid1)
	h2.mustFail(cmd(a), CodeInvalidArgument)
}

// TestQuestionKeepsItsAgentID (I-1768): a question's agent_id is passed
// on in the opaque form or as a terminal, and a process number is dropped.
func TestQuestionKeepsItsAgentID(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	ids := map[string]string{
		"0199aaaa-0000-7000-8000-0000000000a1": "a0123456789abcdef",
		"0199aaaa-0000-7000-8000-0000000000a2": "501:4100",
		"0199aaaa-0000-7000-8000-0000000000a3": "",
	}
	for qid, aid := range ids {
		q := &guestdv1.Question{QuestionId: qid, Agent: "claude", Text: "q?", AgentId: aid}
		if err := h.guestd(gid1).Notify(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: q}}); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		"0199aaaa-0000-7000-8000-0000000000a1": "a0123456789abcdef",
		"0199aaaa-0000-7000-8000-0000000000a2": "",
		"0199aaaa-0000-7000-8000-0000000000a3": "",
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := map[string]string{}
		h.rec.mu.Lock()
		for _, e := range h.rec.events {
			if a := e.GetAgentQuestion(); a != nil {
				got[a.QuestionId] = a.AgentId
			}
		}
		h.rec.mu.Unlock()
		if len(got) == len(want) {
			for k, v := range want {
				if got[k] != v {
					t.Fatalf("question %s agent_id = %q, want %q", k, got[k], v)
				}
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the questions were not forwarded")
}

// I-1786: the agent relay's switch rides with the trigger set to guestd,
// and a set without it carries none.
func TestSetTriggersCarriesTheRelaySwitch(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	off := false
	h.mustOK(cmd(&hostdv1.SetTriggers{GuestId: gid1, AgentRelay: &off}))
	h.mustOK(cmd(&hostdv1.SetTriggers{GuestId: gid1}))
	var got []*guestdv1.SetTriggers
	for _, c := range h.guestd(gid1).Calls() {
		if r := c.Req.GetSetTriggers(); r != nil {
			got = append(got, r)
		}
	}
	if len(got) != 2 || got[0].AgentRelay == nil || *got[0].AgentRelay || got[1].AgentRelay != nil {
		t.Fatalf("guestd got %+v", got)
	}
}

// A machine's root can answer any word where guestd answers one of a few.
// The words reach no log line (I-2685).
func TestAMachinesWordsReachNoLog(t *testing.T) {
	const word = "acme-merger-friday"
	h := newHarness(t, nil)
	h.gopts.SayState = word
	h.create(gid1)
	h.mustOK(cmd(&hostdv1.SayToAgent{GuestId: gid1, SayId: "0199aaaa-0000-7000-8000-00000000001c", Text: "hello"}))
	for _, n := range []*guestdv1.Notify{
		{N: &guestdv1.Notify_AgentEvent{AgentEvent: &guestdv1.AgentEvent{Agent: word, Kind: "completed"}}},
		{N: &guestdv1.Notify_AgentState{AgentState: &guestdv1.AgentState{Agent: word, State: word}}},
		{N: &guestdv1.Notify_Question{Question: &guestdv1.Question{QuestionId: "0199aaaa-0000-7000-8000-00000000000a", Agent: word, Text: "go?"}}},
	} {
		if err := h.guestd(gid1).Notify(n); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.logs.String(), `"agent_question"`) {
		if time.Now().After(deadline) {
			t.Fatal("the question was not logged")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Contains(h.logs.String(), word) {
		t.Fatalf("a machine's word is in the log:\n%s", h.logs.String())
	}
}
