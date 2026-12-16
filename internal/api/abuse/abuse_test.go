package abuse_test

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/abuse"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type recStopper struct {
	mu   sync.Mutex
	ops  []ops.NewOp
	kick int
}

func (r *recStopper) Enqueue(_ context.Context, _ store.Querier, n ops.NewOp, _ bool) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, n)
	return uuid.New(), nil
}
func (r *recStopper) Kick() {
	r.mu.Lock()
	r.kick++
	r.mu.Unlock()
}

type recPause struct {
	mu   sync.Mutex
	cmds []*hostdv1.Command
}

func (r *recPause) Send(_ context.Context, _ uuid.UUID, cmd *hostdv1.Command) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, cmd)
	return nil
}

type recEvents struct {
	mu     sync.Mutex
	events []string
}

func (r *recEvents) Platform(_ context.Context, _ uuid.UUID, kind, summary string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, kind+": "+summary)
	return nil
}

func TestCheckTrialCPUGuard(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	ctx := h.Ctx
	now := time.Now().UTC().Truncate(time.Second)

	// Trial user with active cloud_trial pass.
	uTrial := h.NewUser("trial-cpu")
	pTrial := h.CreateRunning(uTrial, "miner-box")
	if _, err := h.Pool.Exec(ctx, `
		insert into user_passes (user_id, plan, kind, seats, disk_gb, egress_gb, starts_at, ends_at)
		values ($1, 'solo', 'cloud_trial', 1, 50, 25, $2, $3)`,
		uTrial.ID, now.Add(-time.Hour), now.Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Paid user running 100% CPU must not be touched by CheckTrialCPU.
	uPaid := h.NewUser("paid-cpu")
	pPaid := h.CreateRunning(uPaid, "compile-box")

	// Insert 30 minutes of 95% CPU on large (4 vCPU -> 4 * 60e9 * 0.95 = 228e9 ns/min), 0 SSH/tmux.
	insertSamples := func(projID uuid.UUID, cpuNS int64, ssh int) {
		for m := 0; m < 30; m++ {
			ts := now.Add(-time.Duration(m) * time.Minute)
			if _, err := h.Pool.Exec(ctx, `
				insert into meter_samples (project_id, host_id, ts, class, state, cpu_ns, ssh_sessions, tmux_clients, guestd_ok, resting)
				values ($1, $2, $3, 'large', 'running', $4, $5, 0, true, false)`,
				projID, *pTrial.HostID, ts, cpuNS, ssh); err != nil {
				t.Fatal(err)
			}
		}
	}
	insertSamples(pTrial.ID, 228_000_000_000, 0)
	insertSamples(pPaid.ID, 240_000_000_000, 0)

	stopper := &recStopper{}
	pauser := &recPause{}
	evts := &recEvents{}
	g := abuse.New(h.Pool, stopper, evts, nil, h.Log)
	g.Now = func() time.Time { return now }
	g.Pause = pauser

	// 1. Attended via Workspace (workspace_active_at within 30m) protects the guest.
	if _, err := h.Pool.Exec(ctx, `update projects set workspace_active_at = $1 where id = $2`, now.Add(-5*time.Minute), pTrial.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CheckTrialCPU(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pauser.cmds) != 0 || len(stopper.ops) != 0 {
		t.Fatalf("attended workspace machine was penalized: pauses=%d stops=%d", len(pauser.cmds), len(stopper.ops))
	}

	// 2. Unattended (workspace_active_at older than 30m): strike 1 sends PauseGuest{Reason: "abuse_cpu", FreezeAfterS: 1}.
	if _, err := h.Pool.Exec(ctx, `update projects set workspace_active_at = $1 where id = $2`, now.Add(-45*time.Minute), pTrial.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CheckTrialCPU(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pauser.cmds) != 1 {
		t.Fatalf("strike 1 pauses=%d, want 1", len(pauser.cmds))
	}
	pg := pauser.cmds[0].GetPauseGuest()
	if pg == nil || pg.Reason != "abuse_cpu" || pg.FreezeAfterS != 1 {
		t.Fatalf("strike 1 pause cmd = %+v", pg)
	}
	if len(stopper.ops) != 0 {
		t.Fatalf("strike 1 should freeze not stop: stops=%d", len(stopper.ops))
	}
	if len(evts.events) != 1 {
		t.Fatalf("strike 1 events=%v, want 1", evts.events)
	}
	// Paid user untouched.
	var paidAbuse int
	if err := h.Pool.QueryRow(ctx, `select count(*) from abuse_events where project_id = $1`, pPaid.ID).Scan(&paidAbuse); err != nil {
		t.Fatal(err)
	}
	if paidAbuse != 0 {
		t.Fatalf("paid project got %d abuse events", paidAbuse)
	}

	// 3. Strike 2 (after window cooldown) -> another freeze; strike 3 -> stop + hold.
	if _, err := h.Pool.Exec(ctx, `update abuse_events set ts = $1 where project_id = $2`, now.Add(-40*time.Minute), pTrial.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CheckTrialCPU(ctx); err != nil {
		t.Fatal(err)
	} // strike 2
	if len(pauser.cmds) != 2 || len(stopper.ops) != 0 {
		t.Fatalf("strike 2: pauses=%d stops=%d", len(pauser.cmds), len(stopper.ops))
	}
	if _, err := h.Pool.Exec(ctx, `update abuse_events set ts = $1 where project_id = $2`, now.Add(-40*time.Minute), pTrial.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CheckTrialCPU(ctx); err != nil {
		t.Fatal(err)
	} // strike 3 -> stop + hold
	if len(stopper.ops) != 1 {
		t.Fatalf("strike 3 stops=%d, want 1", len(stopper.ops))
	}
	held, err := abuse.StartHold(ctx, h.Pool, pTrial.ID)
	if err != nil || held == nil {
		t.Fatalf("strike 3 StartHold=%v err=%v, want non-nil", held, err)
	}

	// 4. Synchronous PauseSync refusal triggers automatic snapshot-stop fallback!
	uRefuse := h.NewUser("trial-cpu-refuse")
	pRefuse := h.CreateRunning(uRefuse, "refuse-box")
	if _, err := h.Pool.Exec(ctx, `
		insert into user_passes (user_id, plan, kind, seats, disk_gb, egress_gb, starts_at, ends_at)
		values ($1, 'solo', 'cloud_trial', 1, 50, 25, $2, $3)`,
		uRefuse.ID, now.Add(-time.Hour), now.Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	insertSamples(pRefuse.ID, 228_000_000_000, 0)
	stopper2 := &recStopper{}
	evts2 := &recEvents{}
	g2 := abuse.New(h.Pool, stopper2, evts2, nil, h.Log)
	g2.Now = func() time.Time { return now }
	g2.PauseSync = refusePauseWaiter{}
	if acted, err := g2.CheckTrialCPU(ctx); err != nil || acted != 1 {
		t.Fatalf("refuse fallback acted=%d err=%v, want 1 nil", acted, err)
	}
	if len(stopper2.ops) != 1 {
		t.Fatalf("refused PauseSync did not fall back to snapshot-stop: stops=%d", len(stopper2.ops))
	}
}

type refusePauseWaiter struct{}

func (refusePauseWaiter) PauseNow(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string, uint32) (bool, string, error) {
	return false, "command_in_flight", nil
}
