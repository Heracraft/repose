package relay

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// cr-relay pass 3 (build review): the critic's probes, kept as tests.

func waitFor(t *testing.T, r *Relay, k string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		w := r.waiters[k]
		r.mu.Unlock()
		if w != nil {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("no waiter for %s", k)
}

func TestAnArmOutlivesALongBusyTurn(t *testing.T) {
	r, src, c := machine(t)
	src.setState("w2", sample.StateWorking)
	src.state = sample.SayWaiting
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "next task"})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("send = %+v, %v", res, err)
	}
	c.add(11 * time.Minute) // w2's current turn runs 11 minutes
	r.Observe("w2", "", sample.KindCompleted, "earlier work")
	src.typeWaiting("w2")                      // say's drain types the waiting message
	r.Observe("w2", "", sample.KindPrompt, "") // its prompt hook
	r.Observe("w2", "", sample.KindCompleted, "next task done")
	ev, err := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 1})
	if err != nil || ev.Kind != KindTurnEnded || ev.Summary != "next task done" {
		t.Fatalf("sender heard %+v, %v; want the turn_ended of its message", ev, err)
	}
}

func TestAWaitToWaitExchangeIsBoundedByPairBurst(t *testing.T) {
	r, _, _ := machine(t)
	pids := [2]int{101, 111}
	keys := [2]string{"w:w1", "w:w2"}
	tos := [2]string{"w2", "w1"}
	for i := 0; i < PairBurst+2; i++ {
		me, other := i%2, 1-i%2
		done := make(chan struct{})
		go func() { _, _ = r.Wait(context.Background(), pids[other], WaitRequest{TimeoutS: 2}); close(done) }()
		waitFor(t, r, keys[other])
		_, err := r.Send(context.Background(), pids[me], SendRequest{To: tos[me], Text: "pass it on"})
		if err != nil {
			// Cancel the waiter cleanly before asserting.
			r.mu.Lock()
			if w := r.waiters[keys[other]]; w != nil {
				close(w.done)
			}
			r.mu.Unlock()
			<-done
			if AsRefusal(err).Code == CodePairLoop {
				return // the pair burst loop guard held
			}
			t.Fatalf("send %d: %v", i, err)
		}
		<-done
	}
	t.Fatalf("%d rapid messages between two waiting agents, no pair_loop refusal (PairBurst %d)", PairBurst+2, PairBurst)
}

func TestMsgIDsAreTheSendersOwn(t *testing.T) {
	r, src, _ := machine(t)
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "run the tests", MsgID: "task-1"}); err != nil {
		t.Fatal(err)
	}
	res, err := r.Send(context.Background(), 121, SendRequest{To: "w1", Text: "docs done", MsgID: "task-1"})
	if n := len(src.saidTo("w1")); n != 1 {
		t.Fatalf("opencode w3 sent msg_id task-1 to w1: answer %+v, %v, typed into w1 %d times", res, err, n)
	}
}

// P1-2: a message handed straight to a waiting agent is a delivery like
// any other: it emits agent_prompted with the sender's name, which the
// day's count reads.
func TestAMessageIntoAWaitIsADelivery(t *testing.T) {
	r, _, _ := machine(t)
	var emitted []string
	r.cfg.Emit = func(agent, window, agentID, summary string) {
		emitted = append(emitted, window+"="+summary)
	}
	done := make(chan Event, 1)
	go func() { ev, _ := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 2}); done <- ev }()
	waitFor(t, r, "w:w1")
	if _, err := r.Send(context.Background(), 111, SendRequest{To: "w1", Text: "done"}); err != nil {
		t.Fatal(err)
	}
	if ev := <-done; ev.Kind != KindMessage {
		t.Fatalf("wait = %+v", ev)
	}
	if len(emitted) != 1 || emitted[0] != "w1=codex w2 (a11000000)" {
		t.Fatalf("emitted = %v", emitted)
	}
}

// P2-2: a waiting message say drops (a dialog, its window gone, a newer
// message in its place) reaches its sender as not_delivered, and its
// msg_id answers that from then on.
func TestADroppedMessageTellsItsSender(t *testing.T) {
	r, src, _ := machine(t)
	src.setState("w2", sample.StateWorking)
	src.state = sample.SayWaiting
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-drop"})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("send = %+v, %v", res, err)
	}
	src.dropWaiting("w2", "w2 closed before your message went in")
	ev, err := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 1})
	if err != nil || ev.Kind != KindNotDelivered || ev.ReplyTo != "m-drop" || ev.Message != "w2 closed before your message went in" {
		t.Fatalf("wait = %+v, %v", ev, err)
	}
	_, err = r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-drop"})
	if AsRefusal(err).Code != KindNotDelivered {
		t.Fatalf("resend = %v", err)
	}
}

// P2-3: a worker's answer to an orchestrator that is busy goes to the
// orchestrator's mailbox, not a busy refusal, and the next wake brings
// it with the turn's end.
func TestAnAnswerToABusyOrchestratorWaitsForTheWake(t *testing.T) {
	r, src, c := machine(t)
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "task"}); err != nil {
		t.Fatal(err)
	}
	r.Observe("w2", "", sample.KindPrompt, "")
	src.setState("w1", sample.StateWorking)
	src.pending["w1"] = "someone else"
	res, err := r.Send(context.Background(), 111, SendRequest{To: "w1", Text: "halfway there"})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("answer = %+v, %v", res, err)
	}
	r.Observe("w2", "", sample.KindCompleted, "all done")
	delete(src.pending, "w1")
	c.add(WakeAfter)
	r.Wake(context.Background())
	wakes := src.saidTo("w1")
	if len(wakes) != 1 || !strings.Contains(wakes[0].Text, "says: halfway there") || !strings.Contains(wakes[0].Text, "finished its turn: all done") {
		t.Fatalf("wakes = %+v", wakes)
	}
	// A wake's events are not handed over again by agent_wait.
	if ev, _ := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 1}); ev.Kind != KindTimeout {
		t.Fatalf("wait after the wake = %+v", ev)
	}
}

// P2-1: an event that reaches an agent_wait whose caller has gone is
// kept for the next one.
func TestAnEventForACancelledWaitIsKept(t *testing.T) {
	r, _, _ := machine(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Event, 1)
	go func() { ev, _ := r.Wait(ctx, 101, WaitRequest{TimeoutS: 5}); done <- ev }()
	waitFor(t, r, "w:w1")
	// The message reaches the wait as its caller goes away.
	r.mu.Lock()
	cancel()
	r.postLocked("w:w1", &Event{Kind: KindMessage, From: "a1100000000000001", Text: "kept", at: time.Now()})
	r.mu.Unlock()
	if ev := <-done; ev.Kind != KindTimeout {
		t.Fatalf("the cancelled wait returned %+v", ev)
	}
	ev, _ := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 1})
	if ev.Text != "kept" {
		t.Fatalf("next wait = %+v; the cancelled wait lost it", ev)
	}
}

// P3: a passing failure of say is not remembered under the msg_id, so a
// resend tries again.
func TestATransientSayErrorIsNotRemembered(t *testing.T) {
	r, src, _ := machine(t)
	src.sayErr = sysdep.Errf(sysdep.CodeInternal, "tmux did not answer")
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-t"}); err == nil {
		t.Fatal("no error")
	}
	src.sayErr = nil
	if res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-t"}); err != nil || res.State != sample.SayDelivered {
		t.Fatalf("resend = %+v, %v", res, err)
	}
}

// P1-3: a resend of a msg_id to another agent is refused.
func TestAMsgIDNamesOneTarget(t *testing.T) {
	r, _, _ := machine(t)
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-1"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.Send(context.Background(), 101, SendRequest{To: "w3", Text: "x", MsgID: "m-1"})
	if AsRefusal(err).Code != CodeUsedID {
		t.Fatalf("err = %v", err)
	}
}

// cr-relay pass 4: the target's prompt hook fires while say is still
// typing, before SayTyped; the turn it starts is still the message's.
func TestThePromptBeforeTypedIsTheMessagesTurn(t *testing.T) {
	r, src, _ := machine(t)
	src.onTyping = func() { r.Observe("w2", "", sample.KindPrompt, "") }
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	src.onTyping = nil
	r.Observe("w2", "", sample.KindCompleted, "went")
	ev, _ := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 1})
	if ev.Kind != KindTurnEnded || ev.ReplyTo != res.MsgID {
		t.Fatalf("wait = %+v", ev)
	}
}

// pass 4 P3-3: a msg_id whose message was still waiting when guestd
// stopped is unknown after the restart, so a resend goes.
func TestAWaitingMsgIDIsForgottenAtARestart(t *testing.T) {
	r, src, c := machine(t)
	src.setState("w2", sample.StateWorking)
	src.state = sample.SayWaiting
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-w"}); err != nil {
		t.Fatal(err)
	}
	again := New(Config{Source: src, ProcRoot: r.cfg.ProcRoot, IDsFile: r.cfg.IDsFile, Now: c.now})
	src.obs = again
	src.state = sample.SayDelivered
	if _, err := again.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "m-w"}); err != nil {
		t.Fatal(err)
	}
	if n := len(src.saidTo("w2")); n != 2 {
		t.Fatalf("said %d times, want the resend to go", n)
	}
}
