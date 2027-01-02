package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/shell"
	"github.com/heracraft/repose/internal/hostd/snapshot"
)

// fileBackedFakeLVM wraps lvm.Fake so every volume also exists as a real sparse
// file on disk, allowing ChunkedPipeline (which opens DevPath) to run end-to-end
// through Manager's Snapshot, StopGuest, Restore, and DestroyGuest handlers.
type fileBackedFakeLVM struct {
	*lvm.Fake
	dir string
}

func (f *fileBackedFakeLVM) DevPath(name string) string {
	return filepath.Join(f.dir, name)
}

func (f *fileBackedFakeLVM) CreateVolume(ctx context.Context, name string, sizeBytes uint64) error {
	if err := f.Fake.CreateVolume(ctx, name, sizeBytes); err != nil {
		return err
	}
	fp, err := os.Create(f.DevPath(name))
	if err != nil {
		return err
	}
	// Cap test files at 2 MiB when Manager passes 40 GiB class default if we want small test images,
	// or preserve exact small test sizes.
	actual := int64(sizeBytes)
	if actual > 2<<20 {
		actual = 2 << 20
	}
	if err := fp.Truncate(actual); err != nil {
		_ = fp.Close()
		return err
	}
	return fp.Close()
}

func (f *fileBackedFakeLVM) Snapshot(ctx context.Context, src, snap string) error {
	if err := f.Fake.Snapshot(ctx, src, snap); err != nil {
		return err
	}
	data, err := os.ReadFile(f.DevPath(src))
	if err != nil {
		return err
	}
	return os.WriteFile(f.DevPath(snap), data, 0o644)
}

func (f *fileBackedFakeLVM) Clone(ctx context.Context, origin, name string) error {
	if err := f.Fake.Clone(ctx, origin, name); err != nil {
		return err
	}
	data, err := os.ReadFile(f.DevPath(origin))
	if err != nil {
		return err
	}
	return os.WriteFile(f.DevPath(name), data, 0o644)
}

func (f *fileBackedFakeLVM) RemoveVolume(ctx context.Context, name string) error {
	_ = os.Remove(f.DevPath(name))
	return f.Fake.RemoveVolume(ctx, name)
}

func TestManagerChunkedSnapshotStopRestoreAndDestroy(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd not installed")
	}
	volDir := t.TempDir()
	indexDir := t.TempDir()
	flvm := &fileBackedFakeLVM{Fake: lvm.NewFake(), dir: volDir}

	h := newHarnessWith(t, nil, func(d *Deps) {
		pipe := &snapshot.Pipeline{R: shell.Exec{}}
		d.LVM = flvm
		d.Stream = pipe
		d.Chunked = &snapshot.ChunkedPipeline{
			Pipeline:  pipe,
			Blob:      d.Blob,
			IndexDir:  indexDir,
			ChunkSize: 128 << 10,
		}
	})
	h.lvm = flvm.Fake
	h.create(gid1)

	// Populate the guest volume with deterministic non-zero data.
	volPath := flvm.DevPath(VolumeName(gid1))
	v1 := bytes.Repeat([]byte("chunked-guest-v1"), (2<<20)/16)
	if err := os.WriteFile(volPath, v1, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. First manual snapshot -> chunked-v1 with packs and SnapshotDone event.
	res1 := h.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual"})).GetSnapshot()
	if res1.Format != snapshot.ChunkFormat || res1.Unchanged || res1.BlobPath == "" || len(res1.Packs) == 0 {
		t.Fatalf("snap1 result: %+v", res1)
	}
	if res1.UploadedBytes == 0 || res1.LogicalBytes == 0 || res1.Bytes != res1.LogicalBytes || res1.Sha256 == "" {
		t.Fatalf("snap1 missing byte/sha fields (want Bytes==LogicalBytes): %+v", res1)
	}
	var done1 *hostdv1.SnapshotDone
	h.rec.mu.Lock()
	for _, ev := range h.rec.events {
		if sd := ev.GetSnapshotDone(); sd != nil && sd.BlobPath == res1.BlobPath {
			done1 = sd
		}
	}
	h.rec.mu.Unlock()
	if done1 == nil || done1.Format != snapshot.ChunkFormat || len(done1.Packs) != len(res1.Packs) || done1.UploadedBytes != res1.UploadedBytes {
		t.Fatalf("snap1 SnapshotDone mismatch: %+v", done1)
	}

	// 2. Scheduled snapshot with no disk changes -> Unchanged: true, empty BlobPath, SnapshotDone emitted.
	res2 := h.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "scheduled", PrevBlobPath: res1.BlobPath})).GetSnapshot()
	if !res2.Unchanged || res2.BlobPath != "" || res2.Format != snapshot.ChunkFormat {
		t.Fatalf("expected unchanged scheduled snapshot, got %+v", res2)
	}
	var doneUnchanged *hostdv1.SnapshotDone
	h.rec.mu.Lock()
	for _, ev := range h.rec.events {
		if sd := ev.GetSnapshotDone(); sd != nil && sd.Unchanged {
			doneUnchanged = sd
		}
	}
	h.rec.mu.Unlock()
	if doneUnchanged == nil || doneUnchanged.BlobPath != "" || doneUnchanged.Format != snapshot.ChunkFormat {
		t.Fatalf("expected SnapshotDone{Unchanged: true}, got %+v", doneUnchanged)
	}

	// 3. Modify 1 chunk and StopGuest with SnapshotFirst + PrevBlobPath -> StopResult carries chunked fields.
	v2 := append([]byte(nil), v1...)
	copy(v2[0:128<<10], bytes.Repeat([]byte("MODIFIED"), (128<<10)/8))
	if err := os.WriteFile(volPath, v2, 0o644); err != nil {
		t.Fatal(err)
	}
	stopRes := h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1, SnapshotFirst: true, PrevBlobPath: res1.BlobPath})).GetStop()
	if stopRes.Format != snapshot.ChunkFormat || stopRes.BlobPath == "" || len(stopRes.Packs) == 0 || stopRes.UploadedBytes == 0 || stopRes.LogicalBytes == 0 {
		t.Fatalf("stop result missing chunked fields: %+v", stopRes)
	}

	// 4. Restore chunked snapshot into gid2 -> byte-for-byte identical.
	h.mustOK(cmd(&hostdv1.Restore{
		ProjectId: "proj-0192f0a1", GuestId: gid2, BlobPath: stopRes.BlobPath,
		Class: "large", VolumeBytes: 40 << 30, SystemClosure: h.closure,
		UserId: "user-1", Sha256: stopRes.Sha256,
	}))
	gotV2, err := os.ReadFile(flvm.DevPath(VolumeName(gid2)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotV2, v2) {
		t.Fatal("restored guest volume bytes differ from v2")
	}

	// 5. Corrupt a pack -> restore fails with checksum mismatch and removes volume.
	packPath := stopRes.Packs[0].BlobPath
	origPack := append([]byte(nil), h.blob.Blobs[packPath]...)
	h.blob.Blobs[packPath][0] ^= 0xff
	gidBad := "0192f0a3-9999-7000-8000-000000000009"
	failRes := h.mustFail(cmd(&hostdv1.Restore{
		ProjectId: "proj-0192f0a1", GuestId: gidBad, BlobPath: stopRes.BlobPath,
		Class: "large", VolumeBytes: 40 << 30, SystemClosure: h.closure,
		UserId: "user-1", Sha256: stopRes.Sha256,
	}), CodeInternal)
	if !strings.Contains(failRes.Error.Message, "snapshot checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %q", failRes.Error.Message)
	}
	if _, err := os.Stat(flvm.DevPath(VolumeName(gidBad))); !os.IsNotExist(err) {
		t.Fatalf("failed restore left volume file behind: %v", err)
	}
	h.blob.Blobs[packPath] = origPack

	// 6. Legacy raw/extent snapshot still restores through chunked-enabled Manager.
	legacyDev := filepath.Join(t.TempDir(), "legacy.raw")
	legacyData := bytes.Repeat([]byte("legacy-raw-bytes"), (256<<10)/16)
	if err := os.WriteFile(legacyDev, legacyData, 0o644); err != nil {
		t.Fatal(err)
	}
	lr, err := (&snapshot.Pipeline{R: shell.Exec{}}).Read(context.Background(), legacyDev)
	if err != nil {
		t.Fatal(err)
	}
	var legacyCompressed bytes.Buffer
	if _, err := legacyCompressed.ReadFrom(lr); err != nil {
		t.Fatal(err)
	}
	if err := lr.Close(); err != nil {
		t.Fatal(err)
	}
	legacySha := sha256.Sum256(legacyCompressed.Bytes())
	_, _ = h.blob.Upload(context.Background(), "user-1/proj-0192f0a1/legacy.img.zst", bytes.NewReader(legacyCompressed.Bytes()), nil)
	gidLegacy := "0192f0a3-8888-7000-8000-000000000008"
	h.mustOK(cmd(&hostdv1.Restore{
		ProjectId: "proj-0192f0a1", GuestId: gidLegacy, BlobPath: "user-1/proj-0192f0a1/legacy.img.zst",
		Class: "large", VolumeBytes: 40 << 30, SystemClosure: h.closure,
		UserId: "user-1", Sha256: hex.EncodeToString(legacySha[:]),
	}))
	gotLegacy, err := os.ReadFile(flvm.DevPath(VolumeName(gidLegacy)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotLegacy[:len(legacyData)], legacyData) {
		t.Fatal("legacy restore bytes differ through chunked-enabled manager")
	}

	// 7. DestroyGuest removes the local chunk index file.
	indexFile := filepath.Join(indexDir, "proj-0192f0a1.json")
	if _, err := os.Stat(indexFile); err != nil {
		t.Fatalf("expected index file %s to exist before destroy: %v", indexFile, err)
	}
	h.mustOK(cmd(&hostdv1.DestroyGuest{GuestId: gid1}))
	if _, err := os.Stat(indexFile); !os.IsNotExist(err) {
		t.Fatalf("index file %s not removed on DestroyGuest: %v", indexFile, err)
	}
}

func deterministicHighEntropyBytes(size int, seed byte) []byte {
	out := make([]byte, size)
	var blk [32]byte
	blk[0] = seed
	for off := 0; off < size; off += len(blk) {
		blk = sha256.Sum256(blk[:])
		copy(out[off:], blk[:])
	}
	return out
}

func listRegularFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(dir, p)
			if rerr != nil {
				return rerr
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return files
}

func TestManagerOwnedHostLocalAndRemoteBYOS3(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd not installed")
	}
	volDir := t.TempDir()
	localDir := t.TempDir()
	remoteIndexDir := t.TempDir()
	flvm := &fileBackedFakeLVM{Fake: lvm.NewFake(), dir: volDir}
	remoteBlob := snapshot.NewMemBlob()

	h := newHarnessWith(t, func(c *Config) {
		c.Owned = true
		c.HostVCPUs = 2
	}, func(d *Deps) {
		pipe := &snapshot.Pipeline{R: shell.Exec{}}
		d.LVM = flvm
		d.Stream = pipe
		d.Blob = &snapshot.FileBlob{Dir: localDir}
		d.Chunked = nil
		d.RemoteBlob = remoteBlob
		d.RemoteChunked = &snapshot.ChunkedPipeline{
			Pipeline:  pipe,
			Blob:      remoteBlob,
			IndexDir:  remoteIndexDir,
			ChunkSize: 64 << 10,
		}
		d.SnapshotClones = true
	})
	h.lvm = flvm.Fake
	h.create(gid1)

	volPath := flvm.DevPath(VolumeName(gid1))
	v1 := deterministicHighEntropyBytes(2<<20, 0x11)
	if err := os.WriteFile(volPath, v1, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Local snapshot (UseRemoteStore=false): lands in FileBlob + keeps APFS clone, 0 writes to RemoteBlob.
	localRes := h.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual", UseRemoteStore: false})).GetSnapshot()
	if localRes.BlobPath == "" || localRes.Sha256 == "" || localRes.Format != "" {
		t.Fatalf("unexpected local snapshot result: %+v", localRes)
	}
	if _, err := os.Stat(filepath.Join(localDir, filepath.FromSlash(localRes.BlobPath))); err != nil {
		t.Fatalf("local snapshot missing from FileBlob: %v", err)
	}
	if len(remoteBlob.Blobs) != 0 {
		t.Fatalf("expected 0 writes to RemoteBlob on local snapshot, got %d", len(remoteBlob.Blobs))
	}
	if ok, _ := flvm.VolumeExists(context.Background(), KeptCloneName(localRes.BlobPath)); !ok {
		t.Fatalf("expected kept clone for local snapshot %s", localRes.BlobPath)
	}
	localFilesBeforeRemote := listRegularFiles(t, localDir)

	// 2. First remote snapshot (UseRemoteStore=true): lands in RemoteBlob as chunked-v1,
	// 0 writes to FileBlob, no kept APFS clone created.
	remoteRes1 := h.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual", UseRemoteStore: true})).GetSnapshot()
	if remoteRes1.Format != snapshot.ChunkFormat || remoteRes1.BlobPath == "" || len(remoteRes1.Packs) == 0 {
		t.Fatalf("remote snap1 result: %+v", remoteRes1)
	}
	if ok, _ := flvm.VolumeExists(context.Background(), KeptCloneName(remoteRes1.BlobPath)); ok {
		t.Fatalf("remote snapshot must not keep an APFS clone")
	}
	if got := listRegularFiles(t, localDir); strings.Join(got, ",") != strings.Join(localFilesBeforeRemote, ",") {
		t.Fatalf("remote snap1 wrote to local FileBlob: before=%v after=%v", localFilesBeforeRemote, got)
	}

	// 3. Modify 1 of 32 chunks (64 KiB of 2 MiB = 3.1%) and StopGuest with UseRemoteStore=true:
	// >90% delta reduction, 0 writes to FileBlob, no kept APFS clone.
	v2 := append([]byte(nil), v1...)
	copy(v2[0:64<<10], deterministicHighEntropyBytes(64<<10, 0x99))
	if err := os.WriteFile(volPath, v2, 0o644); err != nil {
		t.Fatal(err)
	}
	stopRes := h.mustOK(cmd(&hostdv1.StopGuest{
		GuestId: gid1, SnapshotFirst: true, PrevBlobPath: remoteRes1.BlobPath, UseRemoteStore: true,
	})).GetStop()
	if stopRes.Format != snapshot.ChunkFormat || stopRes.BlobPath == "" || len(stopRes.Packs) == 0 {
		t.Fatalf("remote stop snapshot result: %+v", stopRes)
	}
	if stopRes.UploadedBytes*10 >= remoteRes1.UploadedBytes {
		t.Fatalf("expected >90%% delta reduction on remote incremental snapshot: base=%d delta=%d",
			remoteRes1.UploadedBytes, stopRes.UploadedBytes)
	}
	if ok, _ := flvm.VolumeExists(context.Background(), KeptCloneName(stopRes.BlobPath)); ok {
		t.Fatalf("remote stop snapshot must not keep an APFS clone")
	}
	if got := listRegularFiles(t, localDir); strings.Join(got, ",") != strings.Join(localFilesBeforeRemote, ",") {
		t.Fatalf("remote stop snapshot wrote to local FileBlob: before=%v after=%v", localFilesBeforeRemote, got)
	}

	// 4. Restore OLD local snapshot (UseRemoteStore=false) from FileBlob after dropping its kept clone
	// so we verify the actual FileBlob read path byte-for-byte.
	if err := flvm.RemoveVolume(context.Background(), KeptCloneName(localRes.BlobPath)); err != nil {
		t.Fatal(err)
	}
	gidLocal := "0192f0a3-1111-7000-8000-000000000001"
	h.mustOK(cmd(&hostdv1.Restore{
		ProjectId: "proj-0192f0a1", GuestId: gidLocal, BlobPath: localRes.BlobPath,
		Class: "large", VolumeBytes: 40 << 30, SystemClosure: h.closure,
		UserId: "user-1", Sha256: localRes.Sha256, UseRemoteStore: false,
	}))
	gotLocal, err := os.ReadFile(flvm.DevPath(VolumeName(gidLocal)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotLocal, v1) {
		t.Fatal("restored local snapshot bytes differ from v1")
	}

	// 5. Plant a decoy kept clone matching stopRes.BlobPath to prove Restore(UseRemoteStore=true)
	// skips keptClone() and restores v2 byte-for-byte from RemoteBlob + RemoteChunked.
	decoyName := KeptCloneName(stopRes.BlobPath)
	if err := flvm.CreateVolume(context.Background(), decoyName, 2<<20); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flvm.DevPath(decoyName), bytes.Repeat([]byte("DECOY"), (2<<20)/5), 0o644); err != nil {
		t.Fatal(err)
	}
	gidRemote := "0192f0a3-2222-7000-8000-000000000002"
	h.mustOK(cmd(&hostdv1.Restore{
		ProjectId: "proj-0192f0a1", GuestId: gidRemote, BlobPath: stopRes.BlobPath,
		Class: "large", VolumeBytes: 40 << 30, SystemClosure: h.closure,
		UserId: "user-1", Sha256: stopRes.Sha256, UseRemoteStore: true,
	}))
	gotRemote, err := os.ReadFile(flvm.DevPath(VolumeName(gidRemote)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRemote, v2) {
		t.Fatal("restored remote chunked snapshot bytes differ from v2")
	}

	// 6. DestroyGuest cleans up the RemoteChunked local index file.
	remoteIdx := filepath.Join(remoteIndexDir, "proj-0192f0a1.json")
	if _, err := os.Stat(remoteIdx); err != nil {
		t.Fatalf("expected remote index file %s before destroy: %v", remoteIdx, err)
	}
	h.mustOK(cmd(&hostdv1.DestroyGuest{GuestId: gid1}))
	if _, err := os.Stat(remoteIdx); !os.IsNotExist(err) {
		t.Fatalf("remote index file %s not removed on DestroyGuest: %v", remoteIdx, err)
	}
}

func TestManagerUseRemoteStoreValidationAndFleetFallback(t *testing.T) {
	// Owned host without RemoteBlob configured refuses UseRemoteStore=true cleanly.
	owned := newHarnessWith(t, func(c *Config) {
		c.Owned = true
		c.HostVCPUs = 2
	}, func(d *Deps) {
		d.Blob = &snapshot.FileBlob{Dir: t.TempDir()}
		d.RemoteBlob = nil
		d.RemoteChunked = nil
	})
	owned.create(gid1)

	snapFail := owned.mustFail(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual", UseRemoteStore: true}), CodeInvalidArgument)
	if !strings.Contains(snapFail.Error.Message, "remote snapshot storage not configured") {
		t.Fatalf("unexpected Snapshot error: %q", snapFail.Error.Message)
	}
	stopFail := owned.mustFail(cmd(&hostdv1.StopGuest{GuestId: gid1, SnapshotFirst: true, UseRemoteStore: true}), CodeInvalidArgument)
	if !strings.Contains(stopFail.Error.Message, "remote snapshot storage not configured") {
		t.Fatalf("unexpected StopGuest error: %q", stopFail.Error.Message)
	}
	if g := owned.guest(gid1); g.State != StateRunning {
		t.Fatalf("guest should remain running after rejected StopGuest, got %s", g.State)
	}
	restoreFail := owned.mustFail(cmd(&hostdv1.Restore{
		ProjectId: "proj-0192f0a1", GuestId: gid2, BlobPath: "user-1/proj-0192f0a1/x.img.zst",
		Class: "large", VolumeBytes: 40 << 30, SystemClosure: owned.closure,
		UserId: "user-1", UseRemoteStore: true,
	}), CodeInvalidArgument)
	if !strings.Contains(restoreFail.Error.Message, "remote snapshot storage not configured") {
		t.Fatalf("unexpected Restore error: %q", restoreFail.Error.Message)
	}

	// Non-owned fleet host without RemoteBlob falls back to its existing Blob/Chunked.
	fleet := newHarness(t, nil)
	fleet.create(gid1)
	sr := fleet.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual", UseRemoteStore: true})).GetSnapshot()
	if sr.BlobPath == "" {
		t.Fatalf("fleet host UseRemoteStore=true failed to snapshot via default Blob: %+v", sr)
	}
}
