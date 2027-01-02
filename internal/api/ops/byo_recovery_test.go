package ops_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/fakes/hostd"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestBYOSnapshotAndDeadHostRecovery(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	ctx := h.Ctx
	u := h.NewUser("byo-owner")

	// Mark default harness host as owned by u and attach a BYO store.
	storeID := store.NewID()
	if _, err := h.Pool.Exec(ctx, `insert into snapshot_stores (id, account_id, bucket, region, access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint)
		values ($1, $2, 'owner-bkt', 'us-east-1', '\x01', '\x02', '\x03', 'v1', '...ABCD')`, storeID, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx, "update hosts set owner_account_id = $1, snapshot_store_id = $2, free_mem_bytes = $3, mem_bytes = $4 where id = $5",
		u.ID, storeID, int64(16<<30), int64(32<<30), h.HostID); err != nil {
		t.Fatal(err)
	}

	p := h.CreateRunning(u, "byo-proj")
	pid := p.ID

	pack1 := u.ID.String() + "/" + pid.String() + "/packs/019000000000700080000000000000c1.pack"
	h.Fake.SetSnapshotIncremental("chunked-v1", 64<<10, []*hostdv1.SnapshotPackInfo{
		{BlobPath: pack1, Bytes: 64 << 10, Sha256: "sha-byo-pack-1"},
	})

	// 1. Command_Snapshot sets UseRemoteStore=true and persists snapshot_store_id + storage_backend='byo_s3'.
	opSnap := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindSnapshot, ProjectID: &pid, Params: map[string]any{"reason": "manual"}, Phases: ops.PlanSnapshot()}))
	if opSnap.State != "done" {
		t.Fatalf("BYO snapshot failed: %+v", opSnap.Error)
	}
	var sawSnapRemote bool
	for _, cmd := range h.Fake.Commands() {
		if sc := cmd.GetSnapshot(); sc != nil && sc.GetUseRemoteStore() {
			sawSnapRemote = true
		}
	}
	if !sawSnapRemote {
		t.Fatal("expected Command_Snapshot to set UseRemoteStore=true on owned host with BYO store")
	}

	snaps, err := store.ListSnapshots(ctx, h.Pool, pid)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ListSnapshots: %v %v", snaps, err)
	}
	byoSnap := snaps[0]
	if byoSnap.SnapshotStoreID == nil || *byoSnap.SnapshotStoreID != storeID {
		t.Fatalf("snapshot snapshot_store_id = %v, want %s", byoSnap.SnapshotStoreID, storeID)
	}
	if byoSnap.StorageBackend == nil || *byoSnap.StorageBackend != "byo_s3" {
		t.Fatalf("snapshot storage_backend = %v, want byo_s3", byoSnap.StorageBackend)
	}
	var packStoreID *uuid.UUID
	var packBackend *string
	if err := h.Pool.QueryRow(ctx, "select snapshot_store_id, storage_backend from snapshot_packs where blob_path = $1", pack1).Scan(&packStoreID, &packBackend); err != nil {
		t.Fatal(err)
	}
	if packStoreID == nil || *packStoreID != storeID || packBackend == nil || *packBackend != "byo_s3" {
		t.Fatalf("pack row = (store=%v backend=%v), want (%s, byo_s3)", packStoreID, packBackend, storeID)
	}

	// 2. Command_StopGuest(snapshot_first=true) also sets UseRemoteStore=true.
	opStop := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindStop, ProjectID: &pid, Phases: ops.PlanStop()}))
	if opStop.State != "done" {
		t.Fatalf("BYO stop failed: %+v", opStop.Error)
	}
	var sawStopRemote bool
	for _, cmd := range h.Fake.Commands() {
		if sc := cmd.GetStopGuest(); sc != nil && sc.GetSnapshotFirst() && sc.GetUseRemoteStore() {
			sawStopRemote = true
		}
	}
	if !sawStopRemote {
		t.Fatal("expected Command_StopGuest(snapshot_first=true) to set UseRemoteStore=true")
	}

	// Insert a local-only snapshot on the same host (snapshot_store_id IS NULL) to contrast survival.
	localSnapID := store.NewID()
	if _, err := h.Pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at)
		values ($1, $2, $3, $4, 1024, 'manual', now() - interval '1 hour')`,
		localSnapID, pid, h.HostID, u.ID.String()+"/"+pid.String()+"/2027-01-01T10-00-00Z.img.zst"); err != nil {
		t.Fatal(err)
	}

	// 3. Simulate dead host (mark lost) + destroy project: local snapshot marked gone_with_host, BYO snapshots survive!
	if _, err := h.Pool.Exec(ctx, "update hosts set state = 'lost', draining = true where id = $1", h.HostID); err != nil {
		t.Fatal(err)
	}
	opDestroy := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(h.Project(pid))}))
	if opDestroy.State != "done" {
		t.Fatalf("destroy on lost host failed: %+v", opDestroy.Error)
	}
	var localGone, byoGone *string
	if err := h.Pool.QueryRow(ctx, "select gone_with_host from snapshots where id = $1", localSnapID).Scan(&localGone); err != nil || localGone == nil {
		t.Fatalf("expected local snapshot gone_with_host set, got %v %v", localGone, err)
	}
	if err := h.Pool.QueryRow(ctx, "select gone_with_host from snapshots where id = $1", byoSnap.ID).Scan(&byoGone); err != nil || byoGone != nil {
		t.Fatalf("expected BYO snapshot gone_with_host NULL (survived dead host), got %v %v", byoGone, err)
	}

	// 4. Register two replacement owned hosts for u: hostSmall (8 GiB free) and hostBig (24 GiB free).
	hostSmall, fakeSmall := h.AddHost(t, "mac-small", hostd.Options{})
	hostBig, fakeBig := h.AddHost(t, "mac-big", hostd.Options{})
	if _, err := h.Pool.Exec(ctx, `update hosts set owner_account_id = $1, snapshot_store_id = $2, last_heartbeat_at = $3, mem_bytes = $4, free_mem_bytes = $5 where id = $6`,
		u.ID, storeID, time.Now(), int64(16<<30), int64(8<<30), hostSmall); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx, `update hosts set owner_account_id = $1, snapshot_store_id = $2, last_heartbeat_at = $3, mem_bytes = $4, free_mem_bytes = $5 where id = $6`,
		u.ID, storeID, time.Now(), int64(32<<30), int64(24<<30), hostBig); err != nil {
		t.Fatal(err)
	}

	// 5. Restore BYO snapshot onto a new project with NO target host specified -> automatically picks hostBig (most free memory) with UseRemoteStore=true!
	restoredID := store.NewID()
	revID := store.NewID()
	if _, err := h.Pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, config_revision_id)
		values ($1, $2, 'recovered-auto', 'recovered-auto', 'small', 'stopped', 10737418240, $3)`, restoredID, u.ID, revID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx, `insert into config_revisions (id, project_id, fragment, status, system_closure)
		values ($1, $2, '{}', 'built', '/nix/store/fake-closure')`, revID, restoredID); err != nil {
		t.Fatal(err)
	}
	sid := byoSnap.ID
	opRestoreAuto := h.WaitOp(h.Enqueue(ops.NewOp{
		Kind:       ops.KindRestore,
		ProjectID:  &restoredID,
		SnapshotID: &sid,
		Params:     map[string]any{"start": true},
		Phases:     ops.PlanRestore(h.Project(restoredID), true, true),
	}))
	if opRestoreAuto.State != "done" {
		t.Fatalf("auto dead-host BYO restore failed: %+v", opRestoreAuto.Error)
	}
	gotProj := h.Project(restoredID)
	if gotProj.HostID == nil || *gotProj.HostID != hostBig {
		t.Fatalf("auto dead-host BYO restore picked host %v, want hostBig (%s)", gotProj.HostID, hostBig)
	}
	var sawBigRestoreRemote bool
	for _, cmd := range fakeBig.Commands() {
		if rc := cmd.GetRestore(); rc != nil && rc.GetUseRemoteStore() && rc.GetBlobPath() == byoSnap.BlobPath {
			sawBigRestoreRemote = true
		}
	}
	if !sawBigRestoreRemote {
		t.Fatal("expected hostBig to receive Command_Restore with UseRemoteStore=true")
	}

	// 6. Restore BYO snapshot explicitly targeting hostSmall via to_host_id -> lands on hostSmall with UseRemoteStore=true!
	restoredPinID := store.NewID()
	revPinID := store.NewID()
	if _, err := h.Pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, config_revision_id)
		values ($1, $2, 'recovered-pin', 'recovered-pin', 'small', 'stopped', 10737418240, $3)`, restoredPinID, u.ID, revPinID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(ctx, `insert into config_revisions (id, project_id, fragment, status, system_closure)
		values ($1, $2, '{}', 'built', '/nix/store/fake-closure')`, revPinID, restoredPinID); err != nil {
		t.Fatal(err)
	}
	opRestorePin := h.WaitOp(h.Enqueue(ops.NewOp{
		Kind:       ops.KindRestore,
		ProjectID:  &restoredPinID,
		SnapshotID: &sid,
		Params:     map[string]any{"start": false, "to_host_id": hostSmall.String()},
		Phases:     ops.PlanRestore(h.Project(restoredPinID), true, false),
	}))
	if opRestorePin.State != "done" {
		t.Fatalf("pinned BYO restore failed: %+v", opRestorePin.Error)
	}
	gotPinProj := h.Project(restoredPinID)
	if gotPinProj.HostID == nil || *gotPinProj.HostID != hostSmall {
		t.Fatalf("pinned BYO restore picked host %v, want hostSmall (%s)", gotPinProj.HostID, hostSmall)
	}
	var sawSmallRestoreRemote bool
	for _, cmd := range fakeSmall.Commands() {
		if rc := cmd.GetRestore(); rc != nil && rc.GetUseRemoteStore() {
			sawSmallRestoreRemote = true
		}
	}
	if !sawSmallRestoreRemote {
		t.Fatal("expected hostSmall to receive Command_Restore with UseRemoteStore=true")
	}
}
