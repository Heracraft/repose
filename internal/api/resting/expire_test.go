package resting_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/resting"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestFrozenExpirerStopsOldFleetMachinesOnly verifies DECISIONS I-2582:
// machines frozen longer than the retention window on ready fleet hosts are
// stopped with snapshot=true and discard_rest_save=true (recording a
// frozen_expired event and audit row), while younger frozen machines and
// owned-host frozen machines are left alone.
func TestFrozenExpirerStopsOldFleetMachinesOnly(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	ctx := h.Ctx
	now := time.Now().UTC()
	u := h.NewUser("frz-exp")

	oldFleet := h.CreateRunning(u, "old-fleet")
	youngFleet := h.CreateRunning(u, "young-fleet")
	oldOwned := h.CreateRunning(u, "old-owned")

	// Mark oldFleet frozen 15 days ago, youngFleet frozen 5 days ago.
	if _, err := h.Pool.Exec(ctx,
		"update projects set resting_since = $2, resting_tier = 'frozen', resting_tier_at = $2 where id = $1",
		oldFleet.ID, now.Add(-15*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx,
		"update projects set resting_since = $2, resting_tier = 'frozen', resting_tier_at = $2 where id = $1",
		youngFleet.ID, now.Add(-5*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Put oldOwned on an owned host and mark frozen 20 days ago.
	ownHostID := uuid.Must(uuid.NewV7())
	if _, err := h.Pool.Exec(ctx,
		`insert into hosts (id, name, state, owner_account_id, mem_bytes, free_mem_bytes, last_heartbeat_at, features)
		 values ($1, 'own-exp', 'ready', $2, 64::bigint<<30, 56::bigint<<30, now(), '{rest,freeze}')`, ownHostID, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx,
		"update projects set host_id = $2, resting_since = $3, resting_tier = 'frozen', resting_tier_at = $3 where id = $1",
		oldOwned.ID, ownHostID, now.Add(-20*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	var stopCmds []*hostdv1.StopGuest
	exp := &resting.FrozenExpirer{
		Pool:      h.Pool,
		Engine:    h.Engine,
		Events:    h.Events,
		Log:       h.Log,
		Retention: 14 * 24 * time.Hour,
	}
	n, err := exp.Run(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("FrozenExpirer.Run expired %d err=%v, want 1", n, err)
	}

	// Wait for the stop op to settle on oldFleet.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var st string
		if err := h.Pool.QueryRow(ctx, "select state from projects where id = $1", oldFleet.ID).Scan(&st); err != nil {
			t.Fatal(err)
		}
		if st == "stopped" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify oldFleet stopped, youngFleet & oldOwned stayed running+frozen.
	var stOld, stYoung, stOwned string
	var tierYoung, tierOwned *string
	_ = h.Pool.QueryRow(ctx, "select state from projects where id = $1", oldFleet.ID).Scan(&stOld)
	_ = h.Pool.QueryRow(ctx, "select state, resting_tier from projects where id = $1", youngFleet.ID).Scan(&stYoung, &tierYoung)
	_ = h.Pool.QueryRow(ctx, "select state, resting_tier from projects where id = $1", oldOwned.ID).Scan(&stOwned, &tierOwned)
	if stOld != "stopped" {
		t.Fatalf("oldFleet state = %q, want stopped", stOld)
	}
	if stYoung != "running" || tierYoung == nil || *tierYoung != "frozen" {
		t.Fatalf("youngFleet changed: state=%q tier=%v", stYoung, tierYoung)
	}
	if stOwned != "running" || tierOwned == nil || *tierOwned != "frozen" {
		t.Fatalf("oldOwned changed: state=%q tier=%v", stOwned, tierOwned)
	}

	// Verify hostd received StopGuest with SnapshotFirst=true and DiscardRestSave=true.
	for _, c := range h.Fake.Commands() {
		if sg := c.GetStopGuest(); sg != nil && sg.GuestId == oldFleet.GuestID.String() {
			stopCmds = append(stopCmds, sg)
		}
	}
	if len(stopCmds) == 0 || !stopCmds[0].SnapshotFirst || !stopCmds[0].DiscardRestSave {
		t.Fatalf("StopGuest commands for oldFleet = %+v, want SnapshotFirst=true DiscardRestSave=true", stopCmds)
	}

	// Verify frozen_expired event and audit row were recorded.
	var evCount, auditCount int
	_ = h.Pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'frozen_expired'", oldFleet.ID).Scan(&evCount)
	_ = h.Pool.QueryRow(ctx, "select count(*) from audit_log where target = $1 and action = 'project_stop' and detail->>'reason' = 'frozen_expired'", oldFleet.ID.String()).Scan(&auditCount)
	if evCount != 1 || auditCount != 1 {
		t.Fatalf("evCount=%d auditCount=%d, want 1 and 1", evCount, auditCount)
	}

	// Disabled (Retention=0) expires nothing.
	expOff := &resting.FrozenExpirer{Pool: h.Pool, Engine: h.Engine, Events: h.Events, Log: h.Log, Retention: 0}
	if got, err := expOff.Run(context.Background(), now); err != nil || got != 0 {
		t.Fatalf("disabled expirer expired %d err=%v, want 0", got, err)
	}
}
