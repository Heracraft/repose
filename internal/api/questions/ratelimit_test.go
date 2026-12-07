package questions_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/questions"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestGrantAsksAfterADenyAndTheAskLimit (DECISIONS I-2051): a Deny closes
// its own question and the next ask reaches the owner; the sixth counted
// grant ask in a minute is closed rate_limited with the seconds until the
// oldest counted ask leaves the window, makes no event and is not listed;
// a duplicate does not count; once the window moves on, an ask reaches the
// owner again. The close carries the wait to the guest, and a guestd that
// refuses the status gets cancelled. Probe: with the limit removed the
// sixth ask is pending; with the cool-off back the second ask is
// cancelled.
func TestGrantAsksAfterADenyAndTheAskLimit(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("ratelimit")
	p := h.CreateRunning(u, "box")
	if _, err := h.Pool.Exec(h.Ctx, "update users set ntfy_url = 'https://ntfy.example/t' where id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	svc := questions.New(h.Pool, h.Events, snd, h.Log)
	svc.Grants = &autoGrants{}
	t0 := time.Now().Truncate(time.Second)
	clock := t0
	svc.Now = func() time.Time { return clock }

	ask := func() uuid.UUID {
		t.Helper()
		qid := uuid.Must(uuid.NewV7())
		if err := svc.OnQuestion(h.Ctx, clock, &hostdv1.AgentQuestion{GuestId: p.GuestID.String(), QuestionId: qid.String(), Agent: "claude", Text: "push it", TimeoutS: 600, GrantConnector: "github"}); err != nil {
			t.Fatal(err)
		}
		return qid
	}
	row := func(qid uuid.UUID) (state, answer string, events int) {
		t.Helper()
		var a *string
		if err := h.Pool.QueryRow(h.Ctx, "select q.state, q.answer, (select count(*) from events e where e.id = q.event_id) from questions q where q.id = $1", qid).Scan(&state, &a, &events); err != nil {
			t.Fatal(err)
		}
		if a != nil {
			answer = *a
		}
		return state, answer, events
	}
	deny := func(qid uuid.UUID) {
		t.Helper()
		if _, err := svc.Answer(h.Ctx, &u.ID, qid, questions.GrantNo, "dashboard"); err != nil {
			t.Fatal(err)
		}
	}

	// Five asks ten seconds apart, each denied; the second comes right
	// after a Deny and reaches the owner. A duplicate in between counts
	// for nothing.
	for i := 0; i < 5; i++ {
		clock = t0.Add(time.Duration(i) * 10 * time.Second)
		qid := ask()
		if st, _, n := row(qid); st != questions.StatePending || n != 1 {
			t.Fatalf("ask %d: state %s events %d", i+1, st, n)
		}
		if i == 2 {
			if st, _, _ := row(ask()); st != questions.StateDuplicate {
				t.Fatalf("an ask while one is open: %s", st)
			}
		}
		deny(qid)
	}

	clock = t0.Add(50 * time.Second)
	limited := ask()
	st, answer, n := row(limited)
	if st != questions.StateRateLimited || n != 0 {
		t.Fatalf("sixth ask: state %s events %d", st, n)
	}
	if wait, _ := strconv.Atoi(answer); wait != 10 {
		t.Fatalf("wait %q, want 10: the first ask leaves the window at t0+60s", answer)
	}
	list, err := svc.List(h.Ctx, u.ID, nil, false, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range list {
		if q.ID == limited {
			t.Fatal("a rate_limited ask is listed")
		}
	}
	if len(list) == 0 {
		t.Fatal("the owner's list is empty")
	}

	// The close reaches the guest with the wait.
	if err := svc.Once(h.Ctx); err != nil {
		t.Fatal(err)
	}
	sent := func() *hostdv1.AnswerQuestion {
		t.Helper()
		snd.mu.Lock()
		defer snd.mu.Unlock()
		for i := len(snd.sent) - 1; i >= 0; i-- {
			if a := snd.sent[i].GetAnswerQuestion(); a.GetQuestionId() == limited.String() {
				return a
			}
		}
		t.Fatal("the rate_limited close was not sent")
		return nil
	}
	if a := sent(); a.GetStatus() != questions.StateRateLimited || a.GetAnswer() != "10" {
		t.Fatalf("sent %s %q", a.GetStatus(), a.GetAnswer())
	}
	// A guestd from before the state refuses it; the next pass sends
	// cancelled, which that guestd knows.
	sentID := func() string {
		snd.mu.Lock()
		defer snd.mu.Unlock()
		id := ""
		for _, c := range snd.sent {
			if c.GetAnswerQuestion().GetQuestionId() == limited.String() {
				id = c.CommandId
			}
		}
		return id
	}
	svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: sentID(), Error: &hostdv1.Error{Code: "invalid_argument"}})
	if err := svc.Once(h.Ctx); err != nil {
		t.Fatal(err)
	}
	if a := sent(); a.GetStatus() != questions.StateCancelled || !strings.Contains(a.GetAnswer(), "10") {
		t.Fatalf("to an older guestd: %s %q", a.GetStatus(), a.GetAnswer())
	}

	// The first ask leaves the window: the next reaches the owner.
	clock = t0.Add(61 * time.Second)
	if st, _, n := row(ask()); st != questions.StatePending || n != 1 {
		t.Fatalf("after the window: state %s events %d", st, n)
	}

	// Once delivered, the refused ask's row is deleted after
	// RateLimitedKeep; the owner's questions stay.
	svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: sentID(), Ok: true})
	clock = t0.Add(50*time.Second + questions.RateLimitedKeep + time.Second)
	if err := svc.Once(h.Ctx); err != nil {
		t.Fatal(err)
	}
	var left, kept int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) filter (where id = $1), count(*) filter (where state <> 'rate_limited') from questions where project_id = $2", limited, p.ID).Scan(&left, &kept); err != nil {
		t.Fatal(err)
	}
	if left != 0 || kept < 6 {
		t.Fatalf("after the keep: rate_limited row %d, others %d", left, kept)
	}
}
