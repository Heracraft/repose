package ops_test

import (
	"testing"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestIncrementalSnapshotPrevBlobPathPacksAndUnchanged(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("nina")
	p := h.CreateRunning(u, "inc-app")
	pid := p.ID

	pack1 := u.ID.String() + "/" + pid.String() + "/packs/019000000000700080000000000000a1.pack"
	pack2 := u.ID.String() + "/" + pid.String() + "/packs/019000000000700080000000000000a2.pack"

	// 1. First snapshot: PrevBlobPath is empty; persists format, uploaded_bytes, and pack1.
	h.Fake.SetSnapshotIncremental("chunked-v1", 128<<10, []*hostdv1.SnapshotPackInfo{
		{BlobPath: pack1, Bytes: 128 << 10, Sha256: "sha-pack-1"},
	})
	op1 := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindSnapshot, ProjectID: &pid, Params: map[string]any{"reason": "manual"}, Phases: ops.PlanSnapshot()}))
	if op1.State != "done" {
		t.Fatalf("snap 1 failed: %+v", op1.Error)
	}
	snaps, err := store.ListSnapshots(h.Ctx, h.Pool, pid)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snaps after #1: %v %v", snaps, err)
	}
	firstSnap := snaps[0]
	if firstSnap.Format != "chunked-v1" || firstSnap.UploadedBytes == nil || *firstSnap.UploadedBytes != 128<<10 {
		t.Fatalf("firstSnap format=%q uploaded=%v", firstSnap.Format, firstSnap.UploadedBytes)
	}
	var packRefs int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from snapshot_pack_refs where snapshot_id = $1", firstSnap.ID).Scan(&packRefs); err != nil || packRefs != 1 {
		t.Fatalf("packRefs for firstSnap = %d (%v), want 1", packRefs, err)
	}

	// 2. Unchanged snapshot: sends PrevBlobPath == firstSnap.BlobPath, inserts no new row, sets result["unchanged"]=true.
	h.Fake.SetSnapshotUnchanged(true)
	op2 := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindSnapshot, ProjectID: &pid, Params: map[string]any{"reason": "scheduled"}, Phases: ops.PlanSnapshot()}))
	if op2.State != "done" {
		t.Fatalf("unchanged snap failed: %+v", op2.Error)
	}
	if unchanged, _ := op2.Result["unchanged"].(bool); !unchanged {
		t.Fatalf("expected op2.Result[unchanged]=true, got %+v", op2.Result)
	}
	snapsAfterUnchanged, _ := store.ListSnapshots(h.Ctx, h.Pool, pid)
	if len(snapsAfterUnchanged) != 1 {
		t.Fatalf("unchanged snapshot inserted duplicate row: got %d", len(snapsAfterUnchanged))
	}
	if h.Project(pid).LastSnapshotCheckAt == nil {
		t.Fatal("expected projects.last_snapshot_check_at to be set after unchanged snapshot")
	}

	// Verify Command_Snapshot carried PrevBlobPath == firstSnap.BlobPath.
	var sawSnapPrev string
	for _, cmd := range h.Fake.Commands() {
		if sc := cmd.GetSnapshot(); sc != nil && sc.GetPrevBlobPath() != "" {
			sawSnapPrev = sc.GetPrevBlobPath()
		}
	}
	if sawSnapPrev != firstSnap.BlobPath {
		t.Fatalf("Command_Snapshot PrevBlobPath = %q, want %q", sawSnapPrev, firstSnap.BlobPath)
	}

	// 3. StopGuest(snapshot_first=true): sends PrevBlobPath == firstSnap.BlobPath and persists both pack1 (reused) + pack2 (new).
	h.Fake.SetSnapshotUnchanged(false)
	h.Fake.SetSnapshotIncremental("chunked-v1", 64<<10, []*hostdv1.SnapshotPackInfo{
		{BlobPath: pack1, Bytes: 128 << 10, Sha256: "sha-pack-1"},
		{BlobPath: pack2, Bytes: 64 << 10, Sha256: "sha-pack-2"},
	})
	op3 := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindStop, ProjectID: &pid, Phases: ops.PlanStop()}))
	if op3.State != "done" {
		t.Fatalf("stop failed: %+v", op3.Error)
	}
	var sawStopPrev string
	for _, cmd := range h.Fake.Commands() {
		if sc := cmd.GetStopGuest(); sc != nil && sc.GetSnapshotFirst() {
			sawStopPrev = sc.GetPrevBlobPath()
		}
	}
	if sawStopPrev != firstSnap.BlobPath {
		t.Fatalf("Command_StopGuest PrevBlobPath = %q, want %q", sawStopPrev, firstSnap.BlobPath)
	}
	snapsAfterStop, _ := store.ListSnapshots(h.Ctx, h.Pool, pid)
	if len(snapsAfterStop) != 2 {
		t.Fatalf("expected 2 snapshots after stop, got %d", len(snapsAfterStop))
	}
	stopSnap := snapsAfterStop[0]
	if stopSnap.Format != "chunked-v1" || stopSnap.UploadedBytes == nil || *stopSnap.UploadedBytes != 64<<10 {
		t.Fatalf("stopSnap format=%q uploaded=%v", stopSnap.Format, stopSnap.UploadedBytes)
	}
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from snapshot_pack_refs where snapshot_id = $1", stopSnap.ID).Scan(&packRefs); err != nil || packRefs != 2 {
		t.Fatalf("packRefs for stopSnap = %d (%v), want 2", packRefs, err)
	}
	var totalPacks int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from snapshot_packs where project_id = $1", pid).Scan(&totalPacks); err != nil || totalPacks != 2 {
		t.Fatalf("total snapshot_packs = %d (%v), want 2 (deduplicated pack1 + pack2)", totalPacks, err)
	}
}
