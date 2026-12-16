package resting_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Without this the throwaway Postgres cluster this package starts is never
// stopped: testdb.Run is what stops it when the package's tests end, and
// every other package that touches testdb or apitest has had this line all
// along -- this was the one that did not (DECISIONS I-998).
func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

// sender stands in for hostmgr: it counts the commands the service sends
// and, when answer is set, hands each one back as a result the way the
// host's stream does.
type sender struct {
	mu   sync.Mutex
	sent []*hostdv1.Command
	fail error
	// answer is called inline from Send, as the host's stream would call
	// OnResult from the api's own goroutine.
	answer func(cmd *hostdv1.Command)
}

func (s *sender) Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error {
	s.mu.Lock()
	if s.fail != nil {
		err := s.fail
		s.mu.Unlock()
		return err
	}
	s.sent = append(s.sent, cmd)
	answer := s.answer
	s.mu.Unlock()
	if answer != nil {
		answer(cmd)
	}
	return nil
}

func (s *sender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

// TestWakeOfAMachineWithNothingToWake: a wake is cheap to ask for and
// safe to ask for twice, which is what makes the gateway's five-second
// route cache harmless. Where there is nothing to wake it answers
// was_resting false and sends no command at all.
func TestWakeOfAMachineWithNothingToWake(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("nowake")
	p := h.CreateRunning(u, "box")
	snd := &sender{}
	svc := resting.New(h.Pool, snd, h.Log)

	if _, err := h.Pool.Exec(h.Ctx, "update projects set state = 'stopped' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Wake(h.Ctx, p.ID, resting.ReasonConnect)
	if err != nil || res.GetWasResting() || snd.count() != 0 {
		t.Fatalf("a stopped machine: %+v %v, %d commands sent", res, err, snd.count())
	}
	// Running again, but on a host whose Hello never named the feature:
	// a hostd older than I-818 answers a command it does not know
	// invalid_argument, so none is sent.
	if _, err := h.Pool.Exec(h.Ctx, "update projects set state = 'running' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set features = '{}' where id = $1", *p.HostID); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Wake(h.Ctx, p.ID, resting.ReasonConnect)
	if err != nil || res.GetWasResting() || snd.count() != 0 {
		t.Fatalf("a host without the feature: %+v %v, %d commands sent", res, err, snd.count())
	}
}

// TestWakeWithNoHostConnected: the caller is told, rather than waiting
// out the deadline, because everything waiting on a wake is a user
// waiting.
func TestWakeWithNoHostConnected(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("nohost")
	p := h.CreateRunning(u, "box")
	snd := &sender{fail: errors.New("host not connected")}
	svc := resting.New(h.Pool, snd, h.Log)
	if _, err := svc.Wake(h.Ctx, p.ID, resting.ReasonOp); !errors.Is(err, resting.ErrNoHost) {
		t.Fatalf("err %v, want ErrNoHost", err)
	}
}

// TestConcurrentWakesSendOneCommand: several connections to one frozen
// machine at once -- an editor opening three of them -- are one wake
// (DECISIONS I-818).
func TestConcurrentWakesSendOneCommand(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("onewake")
	p := h.CreateRunning(u, "box")
	if _, err := h.Pool.Exec(h.Ctx, "update projects set resting_since = now() where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	svc := resting.New(h.Pool, snd, h.Log)
	snd.answer = func(cmd *hostdv1.Command) {
		// Held, so the other callers arrive while this one is in flight.
		time.Sleep(50 * time.Millisecond)
		svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: cmd.CommandId, Ok: true,
			Payload: &hostdv1.Result_Wake{Wake: &hostdv1.WakeResult{WasResting: true, WakeMs: 12}}})
	}
	var wg sync.WaitGroup
	results := make([]*hostdv1.WakeResult, 3)
	errs := make([]error, 3)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = svc.Wake(h.Ctx, p.ID, resting.ReasonConnect)
		}(i)
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || !results[i].GetWasResting() || results[i].GetWakeMs() != 12 {
			t.Fatalf("caller %d: %+v %v", i, results[i], errs[i])
		}
	}
	if n := snd.count(); n != 1 {
		t.Fatalf("%d commands for three callers, want 1", n)
	}
	if h.Project(p.ID).RestingSince != nil {
		t.Fatal("the marker survived the wake")
	}
}

// TestPauseResultWritesTheMarker: hostd's event is what normally writes
// the row, and the pause's own result writes it too, idempotently, so a
// lost event does not leave a frozen machine reading awake. A refusal
// (paused=false with a lower_snake why_not) writes nothing.
func TestPauseResultWritesTheMarker(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("pauseres")
	p := h.CreateRunning(u, "box")
	snd := &sender{}
	svc := resting.New(h.Pool, snd, h.Log)
	// A refusal first.
	snd.answer = func(cmd *hostdv1.Command) {
		svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: cmd.CommandId, Ok: true,
			Payload: &hostdv1.Result_Pause{Pause: &hostdv1.PauseResult{Paused: false, WhyNot: "command_in_flight"}}})
	}
	pause(t, h, svc, snd, p.ID, *p.HostID, *p.GuestID)
	if h.Project(p.ID).RestingSince != nil {
		t.Fatal("a refused pause marked the machine resting")
	}
	// Then one the host took.
	at := time.Now().Add(-time.Minute).Unix()
	snd.answer = func(cmd *hostdv1.Command) {
		svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: cmd.CommandId, Ok: true,
			Payload: &hostdv1.Result_Pause{Pause: &hostdv1.PauseResult{Paused: true, At: at}}})
	}
	pause(t, h, svc, snd, p.ID, *p.HostID, *p.GuestID)
	got := h.Project(p.ID).RestingSince
	if got == nil || got.Unix() != at {
		t.Fatalf("resting_since %v, want %v", got, time.Unix(at, 0))
	}
	// A second result does not move it: a rest never looks younger than
	// it is.
	later := time.Now().Unix()
	snd.answer = func(cmd *hostdv1.Command) {
		svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: cmd.CommandId, Ok: true,
			Payload: &hostdv1.Result_Pause{Pause: &hostdv1.PauseResult{Paused: true, At: later}}})
	}
	pause(t, h, svc, snd, p.ID, *p.HostID, *p.GuestID)
	if got := h.Project(p.ID).RestingSince; got == nil || got.Unix() != at {
		t.Fatalf("resting_since moved to %v", got)
	}
}

// pause sends one pause by hand, the way the tick does. The rule's own
// terms are tested in internal/api/http; here the result path is what is
// under test, and the sender answers it inline.
func pause(t *testing.T, h *apitest.Harness, svc *resting.Service, snd *sender, projectID, hostID, guestID uuid.UUID) {
	t.Helper()
	before := snd.count()
	if err := svc.SendPauseForTest(h.Ctx, resting.Candidate{ProjectID: projectID, HostID: hostID, GuestID: guestID}); err != nil {
		t.Fatal(err)
	}
	if snd.count() != before+1 {
		t.Fatalf("%d pauses sent, want one more than %d", snd.count(), before)
	}
}

// A wake that failed stands for WakeFailCooldown, so a client that
// retries does not send another command straight away (I-914). The
// incident this comes from: a guest's Cloud Hypervisor had accepted its
// cap of API connections and reaped none, every wake got `503 Too many
// open connections`, and each retry took another slot at a cap that
// never drains. One `repose attach` sent about thirty.
func TestAFailedWakeIsNotSentAgainStraightAway(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("storm")
	p := h.CreateRunning(u, "stuck")
	if _, err := h.Pool.Exec(h.Ctx, "update projects set resting_since = now() where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	svc := resting.New(h.Pool, snd, h.Log)
	now := time.Now()
	svc.Now = func() time.Time { return now }
	// Every wake is refused, as the stuck guest's were.
	snd.answer = func(cmd *hostdv1.Command) {
		svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: cmd.CommandId, Ok: false,
			Error: &hostdv1.Error{Code: "guest_unresponsive", Message: "ch api vm.info: status 503"}})
	}
	// Ten attempts two seconds apart, which is what an ssh client that
	// keeps retrying produces inside one attach.
	for i := 0; i < 10; i++ {
		if _, err := svc.Wake(h.Ctx, p.ID, resting.ReasonConnect); err == nil {
			t.Fatalf("attempt %d: wake reported success against a guest that refuses", i)
		}
		now = now.Add(2 * time.Second)
	}
	// 20s of retries at a 10s cooldown is two commands, not ten.
	if n := snd.count(); n != 2 {
		t.Fatalf("%d commands for ten attempts over 20s, want 2", n)
	}
	// Past the cooldown another is sent, so a guest that comes back is
	// not locked out.
	now = now.Add(resting.WakeFailCooldown)
	snd.answer = func(cmd *hostdv1.Command) {
		svc.OnResult(h.Ctx, *p.HostID, &hostdv1.Result{CommandId: cmd.CommandId, Ok: true,
			Payload: &hostdv1.Result_Wake{Wake: &hostdv1.WakeResult{WasResting: true, WakeMs: 9}}})
	}
	res, err := svc.Wake(h.Ctx, p.ID, resting.ReasonConnect)
	if err != nil || !res.GetWasResting() {
		t.Fatalf("after the cooldown: %+v %v", res, err)
	}
	if n := snd.count(); n != 3 {
		t.Fatalf("%d commands in all, want 3", n)
	}
	// A success clears the mark, so the next wake goes straight through.
	if _, err := svc.Wake(h.Ctx, p.ID, resting.ReasonConnect); err != nil {
		t.Fatalf("after a success: %v", err)
	}
}

func TestCloudTrialRestingCadenceAndNoKeepAwake(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	ctx := h.Ctx
	now := time.Now().UTC().Truncate(time.Second)

	// Trial project with keep_awake=true AND active webhook (neither may exempt a cloud_trial).
	uTrial := h.NewUser("trial-rest")
	pTrial := h.CreateRunning(uTrial, "trial-box")
	if _, err := h.Pool.Exec(ctx, `
		insert into user_passes (user_id, plan, kind, seats, disk_gb, egress_gb, starts_at, ends_at)
		values ($1, 'solo', 'cloud_trial', 1, 50, 25, $2, $3)`,
		uTrial.ID, now.Add(-time.Hour), now.Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx, `update projects set keep_awake = true, started_at = $1, updated_at = $1 where id = $2`, now.Add(-20*time.Minute), pTrial.ID); err != nil {
		t.Fatal(err)
	}

	// Paid project with 12m quiet samples must NOT pause yet (normal cadence is 30m).
	uPaid := h.NewUser("paid-rest")
	pPaid := h.CreateRunning(uPaid, "paid-box")
	if _, err := h.Pool.Exec(ctx, `update projects set started_at = $1, updated_at = $1 where id = $2`, now.Add(-20*time.Minute), pPaid.ID); err != nil {
		t.Fatal(err)
	}

	// Insert 12 minutes of quiet samples (low CPU, 0 SSH/tmux) for both projects.
	for _, pid := range []uuid.UUID{pTrial.ID, pPaid.ID} {
		for m := 0; m < 12; m++ {
			ts := now.Add(-time.Duration(m) * time.Minute)
			if _, err := h.Pool.Exec(ctx, `
				insert into meter_samples (project_id, host_id, ts, class, state, cpu_ns, ssh_sessions, tmux_clients, guestd_ok, resting)
				values ($1, $2, $3, 'large', 'running', 100000000, 0, 0, true, false)`,
				pid, *pTrial.HostID, ts); err != nil {
				t.Fatal(err)
			}
		}
	}

	snd := &sender{}
	svc := resting.New(h.Pool, snd, h.Log)
	svc.Now = func() time.Time { return now }
	svc.TrialPauseAfter = 10 * time.Minute
	svc.TrialFreezeAfter = 20 * time.Minute

	if _, err := svc.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if snd.count() != 1 {
		t.Fatalf("sent %d pause commands, want 1 (trial only)", snd.count())
	}
	pg := snd.sent[0].GetPauseGuest()
	if pg == nil || pg.GuestId != pTrial.GuestID.String() {
		t.Fatalf("wrong guest paused: %+v", pg)
	}
	if pg.StayPaused {
		t.Fatalf("cloud trial must not set StayPaused=true")
	}
	if pg.FreezeAfterS != 600 {
		t.Fatalf("FreezeAfterS = %d, want 600", pg.FreezeAfterS)
	}
}
