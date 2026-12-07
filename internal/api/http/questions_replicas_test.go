package httpapi_test

import (
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/questions"
)

// TestHoldFromTheHTTPProcessReachesTheMachine (ENG-243, I-1770): the
// dashboard's hold lands on the api's http process, whose hostmgr holds
// no host's stream (I-1162). The hold is handed to the process that
// does, through the question's row, and its next worker pass tells the
// machine the new deadline. Before, the http process sent the
// AnswerQuestion on its own empty stream set and the machine's
// repose-ask expired at its own deadline.
func TestHoldFromTheHTTPProcessReachesTheMachine(t *testing.T) {
	a := newAskEnv(t, "holdreplica")
	mgr := hostmgr.New(a.h.Pool, a.h.CA.X509(), "replica-http", a.h.Metrics, a.h.Log)
	if mgr.Connected(a.h.HostID) {
		t.Fatal("the http replica holds the host's stream; that is not the shape this tests")
	}
	replica := questions.New(a.h.Pool, a.h.Events, mgr, a.h.Log)
	replica.Waker = a.h.Resting

	qid := a.ask(t, "What should the table be called?", nil, 60)
	q, err := replica.Hold(a.h.Ctx, a.u.ID, qid)
	if err != nil {
		t.Fatalf("hold on the http replica: %v", err)
	}
	// The grpc process's worker pass, as app.go runs it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := a.h.Questions.Once(a.h.Ctx); err != nil {
			t.Fatal(err)
		}
		if h := a.h.Fake.Held(qid.String()); h != nil {
			if h.Status != "extended" || h.ExpiresUnix != q.ExpiresAt.Unix() {
				t.Fatalf("the machine got %+v, want extended to %d", h, q.ExpiresAt.Unix())
			}
			if a.h.Fake.Answer(qid.String()) != nil {
				t.Fatal("a hold closed the question on the machine")
			}
			// Once only: the next pass sends nothing more.
			n := len(a.h.Fake.Commands())
			if err := a.h.Questions.Once(a.h.Ctx); err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
			if m := len(a.h.Fake.Commands()); m != n {
				t.Fatalf("a second pass sent %d more command(s)", m-n)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the hold never reached the machine: the extended deadline was not sent")
}
