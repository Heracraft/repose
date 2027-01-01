package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/db/testdb"
)

func TestPickHostGPURequiresOwnedGPUHost(t *testing.T) {
	pool := testdb.Open(t)
	now := time.Now().UTC()
	ctx := context.Background()

	uid := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, 'macuser')", uid); err != nil {
		t.Fatal(err)
	}

	// Fleet host with 'gpu' feature must never be picked for GPU (single-tenant guard).
	fleetID := addHost(t, pool, host{
		name: "fleet-gpu", state: "ready", mem: 64 << 30, free: 48 << 30, pool: 500 << 30, heartbeat: now,
	})
	if _, err := pool.Exec(ctx, "update hosts set features = array['erofs', 'gpu'], arch = 'aarch64' where id = $1", fleetID); err != nil {
		t.Fatal(err)
	}

	// Owned non-GPU Mac host (e.g. macOS < 27).
	oldMacID := addHost(t, pool, host{
		name: "mac-old", state: "ready", mem: 24 << 30, free: 16 << 30, pool: 500 << 30, heartbeat: now,
	})
	if _, err := pool.Exec(ctx, "update hosts set owner_account_id = $1, features = array['erofs', 'shared', 'restart'], arch = 'aarch64' where id = $2", uid, oldMacID); err != nil {
		t.Fatal(err)
	}

	target := scheduler.Target{
		Account: uid,
		Fleet:   true,
		Runtime: "erofs",
		Arches:  []string{"aarch64"},
		GPU:     true,
	}
	if _, err := pickFor(t, pool, target, "large", 1<<30, 40<<30); !errors.Is(err, scheduler.ErrNoGPUHost) {
		t.Fatalf("got %v, want ErrNoGPUHost when only non-GPU owned host and fleet host exist", err)
	}

	// Add owned GPU Mac host (macOS 27+).
	gpuMacID := addHost(t, pool, host{
		name: "mac-m4", state: "ready", mem: 24 << 30, free: 12 << 30, pool: 500 << 30, heartbeat: now,
	})
	if _, err := pool.Exec(ctx, "update hosts set owner_account_id = $1, features = array['erofs', 'shared', 'restart', 'gpu'], arch = 'aarch64' where id = $2", uid, gpuMacID); err != nil {
		t.Fatal(err)
	}

	pk, err := pickFor(t, pool, target, "large", 1<<30, 40<<30)
	if err != nil {
		t.Fatalf("pickFor GPU host failed: %v", err)
	}
	if pk.HostID != gpuMacID {
		t.Fatalf("picked %s, want %s", pk.HostID, gpuMacID)
	}
}
