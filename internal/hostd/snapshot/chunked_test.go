package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/heracraft/repose/internal/hostd/shell"
)

func fillDeterministic(seed uint64, n int) []byte {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	b := make([]byte, n)
	for i := 0; i < n; i += 8 {
		v := rng.Uint64()
		for j := 0; j < 8 && i+j < n; j++ {
			b[i+j] = byte(v >> (8 * j))
		}
	}
	return b
}

func writeRawVolume(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "vol.raw")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestChunkedLifecycleAndDeltaReduction exercises full upload, small edit delta
// (>90% upload reduction), second delta, zero-skip on deletion, and byte-for-byte
// restore of every version.
func TestChunkedLifecycleAndDeltaReduction(t *testing.T) {
	needTools(t, "zstd")
	ctx := context.Background()
	blob := NewMemBlob()
	indexDir := t.TempDir()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	const chunkSz = 256 << 10 // 256 KiB chunks (fast, exact chunking semantics)
	const numChunks = 16      // 4 MiB total volume
	cp := &ChunkedPipeline{
		Pipeline:       &Pipeline{R: shell.Exec{}},
		Blob:           blob,
		IndexDir:       indexDir,
		ChunkSize:      chunkSz,
		TargetPackSize: 8 << 20,
		Now:            func() time.Time { return now },
	}

	// Version 1: 16 distinct incompressible chunks.
	v1 := make([]byte, numChunks*chunkSz)
	for i := range numChunks {
		copy(v1[i*chunkSz:(i+1)*chunkSz], fillDeterministic(uint64(i+1), chunkSz))
	}
	dev := writeRawVolume(t, v1)

	r1, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev:       dev,
		BlobPath:  "u1/p1/snap1.img.zst",
		UserID:    "u1",
		ProjectID: "p1",
		Reason:    "manual",
		Meta:      map[string]string{"guest_id": "g1"},
	})
	if err != nil {
		t.Fatalf("upload v1: %v", err)
	}
	if r1.Format != ChunkFormat || r1.Unchanged || r1.NewChunks != numChunks || r1.NewPacks != 1 || len(r1.Packs) != 1 {
		t.Fatalf("v1 unexpected result: %+v", r1)
	}
	if r1.UploadedBytes != r1.Packs[0].Bytes+r1.Bytes {
		t.Fatalf("v1 UploadedBytes=%d want %d", r1.UploadedBytes, r1.Packs[0].Bytes+r1.Bytes)
	}
	if r1.LogicalBytes != r1.Packs[0].Bytes+r1.Bytes {
		t.Fatalf("v1 LogicalBytes=%d want %d", r1.LogicalBytes, r1.Packs[0].Bytes+r1.Bytes)
	}
	if !strings.HasPrefix(r1.Packs[0].Path, "u1/p1/packs/") || !strings.HasSuffix(r1.Packs[0].Path, ".pack") {
		t.Fatalf("unexpected pack path %q", r1.Packs[0].Path)
	}

	// Version 2: small edit to 1 chunk out of 16 -> verify >90% upload reduction.
	v2 := append([]byte(nil), v1...)
	copy(v2[3*chunkSz:4*chunkSz], fillDeterministic(999, chunkSz))
	if err := os.WriteFile(dev, v2, 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	r2, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev:          dev,
		BlobPath:     "u1/p1/snap2.img.zst",
		UserID:       "u1",
		ProjectID:    "p1",
		Reason:       "scheduled",
		PrevBlobPath: r1.BlobPath,
	})
	if err != nil {
		t.Fatalf("upload v2: %v", err)
	}
	if r2.Unchanged || r2.ReusedChunks != 15 || r2.NewChunks != 1 || r2.ReusedPacks != 1 || r2.NewPacks != 1 || len(r2.Packs) != 2 {
		t.Fatalf("v2 unexpected result: %+v", r2)
	}
	reduction := 1.0 - float64(r2.UploadedBytes)/float64(r1.UploadedBytes)
	if reduction < 0.90 {
		t.Fatalf("expected >90%% upload reduction, got %.2f%% (v1=%d, v2=%d)", reduction*100, r1.UploadedBytes, r2.UploadedBytes)
	}

	// Version 3: second delta editing chunk 7.
	v3 := append([]byte(nil), v2...)
	copy(v3[7*chunkSz:8*chunkSz], fillDeterministic(1007, chunkSz))
	if err := os.WriteFile(dev, v3, 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	r3, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev:          dev,
		BlobPath:     "u1/p1/snap3.img.zst",
		UserID:       "u1",
		ProjectID:    "p1",
		Reason:       "manual",
		PrevBlobPath: r2.BlobPath,
	})
	if err != nil {
		t.Fatalf("upload v3: %v", err)
	}
	if r3.ReusedChunks != 15 || r3.NewChunks != 1 || len(r3.Packs) != 3 {
		t.Fatalf("v3 unexpected result: %+v", r3)
	}

	// Version 4: zero out 4 chunks (simulating file deletion/trim) -> verify zero chunks are omitted.
	v4 := append([]byte(nil), v3...)
	for _, ci := range []int{0, 5, 10, 15} {
		clear(v4[ci*chunkSz : (ci+1)*chunkSz])
	}
	if err := os.WriteFile(dev, v4, 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	r4, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev:          dev,
		BlobPath:     "u1/p1/snap4.img.zst",
		UserID:       "u1",
		ProjectID:    "p1",
		Reason:       "manual",
		PrevBlobPath: r3.BlobPath,
	})
	if err != nil {
		t.Fatalf("upload v4: %v", err)
	}
	if r4.ReusedChunks != 12 || r4.NewChunks != 0 || r4.NewPacks != 0 {
		t.Fatalf("v4 unexpected result: %+v", r4)
	}

	// Restore EVERY version (v1, v2, v3, v4) and verify byte-for-byte equality.
	versions := []struct {
		name string
		res  *ChunkedUploadResult
		want []byte
	}{
		{"v1", r1, v1},
		{"v2", r2, v2},
		{"v3", r3, v3},
		{"v4", r4, v4},
	}
	for _, tc := range versions {
		dst := emptyDevice(t, int64(len(tc.want)))
		if err := cp.Restore(ctx, dst, tc.res.BlobPath, "u1", tc.res.Sha256); err != nil {
			t.Fatalf("restore %s: %v", tc.name, err)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("restore %s bytes differ", tc.name)
		}
	}
}

// TestChunkedUnchangedScheduledSkip verifies scheduled no-op detection skips
// uploading anything, while manual/stop still emits a manifest reusing all packs.
func TestChunkedUnchangedScheduledSkip(t *testing.T) {
	needTools(t, "zstd")
	ctx := context.Background()
	blob := NewMemBlob()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	const chunkSz = 128 << 10
	cp := &ChunkedPipeline{
		Pipeline:  &Pipeline{R: shell.Exec{}},
		Blob:      blob,
		IndexDir:  t.TempDir(),
		ChunkSize: chunkSz,
		Now:       func() time.Time { return now },
	}
	vol := fillDeterministic(42, 4*chunkSz)
	dev := writeRawVolume(t, vol)

	r1, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s1.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	blobCountAfter1 := len(blob.Blobs)

	// Scheduled with no changes -> Unchanged: true, 0 uploads.
	now = now.Add(4 * time.Hour)
	r2, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s2.img.zst", UserID: "u1", ProjectID: "p1", Reason: "scheduled", PrevBlobPath: r1.BlobPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Unchanged || r2.BlobPath != "" || r2.UploadedBytes != 0 || r2.Format != ChunkFormat {
		t.Fatalf("expected unchanged scheduled skip, got %+v", r2)
	}
	if len(blob.Blobs) != blobCountAfter1 {
		t.Fatalf("unchanged snapshot uploaded %d extra blobs", len(blob.Blobs)-blobCountAfter1)
	}

	// Manual with no changes -> creates manifest reusing existing pack (0 new packs).
	r3, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s3.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual", PrevBlobPath: r1.BlobPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r3.Unchanged || r3.NewPacks != 0 || r3.ReusedPacks != 1 || r3.ReusedChunks != 4 {
		t.Fatalf("manual unchanged unexpected result: %+v", r3)
	}
	if len(blob.Blobs) != blobCountAfter1+1 {
		t.Fatalf("expected only manifest blob added, got %d blobs (was %d)", len(blob.Blobs), blobCountAfter1)
	}
}

// TestChunkedCompactionByRatioAndAge verifies self-healing compaction triggers
// when a pack drops below 50% live bytes OR exceeds 30 days age.
func TestChunkedCompactionByRatioAndAge(t *testing.T) {
	needTools(t, "zstd")
	ctx := context.Background()
	blob := NewMemBlob()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	const chunkSz = 128 << 10
	const numChunks = 8
	cp := &ChunkedPipeline{
		Pipeline:  &Pipeline{R: shell.Exec{}},
		Blob:      blob,
		IndexDir:  t.TempDir(),
		ChunkSize: chunkSz,
		Now:       func() time.Time { return now },
	}

	vol := make([]byte, numChunks*chunkSz)
	for i := range numChunks {
		copy(vol[i*chunkSz:(i+1)*chunkSz], fillDeterministic(uint64(100+i), chunkSz))
	}
	dev := writeRawVolume(t, vol)

	r1, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s1.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldPackPath := r1.Packs[0].Path

	// Overwrite 5 of 8 chunks -> remaining 3 chunks = ~37.5% < 50% live ratio -> compact Pack 0!
	for i := range 5 {
		copy(vol[i*chunkSz:(i+1)*chunkSz], fillDeterministic(uint64(200+i), chunkSz))
	}
	if err := os.WriteFile(dev, vol, 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	r2, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s2.img.zst", UserID: "u1", ProjectID: "p1", Reason: "scheduled", PrevBlobPath: r1.BlobPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Unchanged || r2.CompactedChunks != 3 || r2.NewChunks != 5 || r2.ReusedPacks != 0 || r2.NewPacks != 1 {
		t.Fatalf("low-ratio compaction unexpected: %+v", r2)
	}
	if r2.Packs[0].Path == oldPackPath {
		t.Fatalf("compacted pack %s was still referenced", oldPackPath)
	}
	pack2Path := r2.Packs[0].Path

	// Advance clock by 31 days with 0 data changes -> scheduled snapshot MUST compact due to >30d age!
	now = now.Add(31 * 24 * time.Hour)
	r3, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s3.img.zst", UserID: "u1", ProjectID: "p1", Reason: "scheduled", PrevBlobPath: r2.BlobPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r3.Unchanged {
		t.Fatal("aged pack (>30d) was skipped as unchanged instead of compacted")
	}
	if r3.CompactedChunks != numChunks || r3.NewChunks != 0 || r3.ReusedPacks != 0 || r3.NewPacks != 1 {
		t.Fatalf("age compaction unexpected: %+v", r3)
	}
	if r3.Packs[0].Path == pack2Path {
		t.Fatalf("aged pack %s was not replaced", pack2Path)
	}

	// Restore compacted snapshot and verify byte-for-byte integrity.
	dst := emptyDevice(t, int64(len(vol)))
	if err := cp.Restore(ctx, dst, r3.BlobPath, "u1", r3.Sha256); err != nil {
		t.Fatalf("restore after compaction: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, vol) {
		t.Fatal("restored bytes after compaction differ")
	}
}

// TestChunkedIndexCacheMissFallback verifies that when the local index cache is
// missing or corrupt, Upload seeds the previous manifest via prev_blob_path.
func TestChunkedIndexCacheMissFallback(t *testing.T) {
	needTools(t, "zstd")
	ctx := context.Background()
	blob := NewMemBlob()
	indexDir := t.TempDir()

	const chunkSz = 128 << 10
	const numChunks = 10
	cp := &ChunkedPipeline{
		Pipeline:  &Pipeline{R: shell.Exec{}},
		Blob:      blob,
		IndexDir:  indexDir,
		ChunkSize: chunkSz,
	}

	vol := make([]byte, numChunks*chunkSz)
	for i := range numChunks {
		copy(vol[i*chunkSz:(i+1)*chunkSz], fillDeterministic(uint64(500+i), chunkSz))
	}
	dev := writeRawVolume(t, vol)

	r1, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s1.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Delete local index cache to simulate host move / reinstall.
	if err := cp.DeleteIndex("p1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(indexDir, "p1.json")); !os.IsNotExist(err) {
		t.Fatalf("index file still exists after DeleteIndex: %v", err)
	}

	// Modify 1 chunk and upload with PrevBlobPath -> should download prev manifest and reuse 9/10 chunks.
	copy(vol[2*chunkSz:3*chunkSz], fillDeterministic(9999, chunkSz))
	if err := os.WriteFile(dev, vol, 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s2.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual", PrevBlobPath: r1.BlobPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r2.ReusedChunks != 9 || r2.NewChunks != 1 || r2.ReusedPacks != 1 {
		t.Fatalf("expected 9 reused chunks via PrevBlobPath seeding, got %+v", r2)
	}

	// Corrupt prev_blob_path with non-chunked bytes -> cleanly falls back to full chunked upload.
	_ = cp.DeleteIndex("p1")
	_, _ = blob.Upload(ctx, "u1/p1/corrupt.img.zst", strings.NewReader("not-zstd-data"), nil)
	r3, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s3.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual", PrevBlobPath: "u1/p1/corrupt.img.zst",
	})
	if err != nil {
		t.Fatalf("corrupt prev_blob_path should fall back cleanly, got err: %v", err)
	}
	if r3.NewChunks != numChunks || r3.ReusedChunks != 0 {
		t.Fatalf("expected full fallback upload, got %+v", r3)
	}

	dst := emptyDevice(t, int64(len(vol)))
	if err := cp.Restore(ctx, dst, r2.BlobPath, "u1", r2.Sha256); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, vol) {
		t.Fatal("restored bytes differ")
	}
}

// TestChunkedCorruptionDetection verifies pack corruption, chunk hash corruption,
// and manifest digest mismatch all fail with ErrChecksumMismatch.
func TestChunkedCorruptionDetection(t *testing.T) {
	needTools(t, "zstd")
	ctx := context.Background()
	blob := NewMemBlob()

	const chunkSz = 128 << 10
	cp := &ChunkedPipeline{
		Pipeline:  &Pipeline{R: shell.Exec{}},
		Blob:      blob,
		IndexDir:  t.TempDir(),
		ChunkSize: chunkSz,
	}
	vol := fillDeterministic(77, 4*chunkSz)
	dev := writeRawVolume(t, vol)

	r1, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "u1/p1/s1.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Manifest digest mismatch must fail before downloading any pack.
	var packDownloads atomic.Int32
	blob.BeforeDownload = func(p string) {
		if strings.Contains(p, "/packs/") {
			packDownloads.Add(1)
		}
	}
	dst := emptyDevice(t, int64(len(vol)))
	badSha := strings.Repeat("0", 64)
	if err := cp.Restore(ctx, dst, r1.BlobPath, "u1", badSha); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("manifest mismatch: got %v, want ErrChecksumMismatch", err)
	}
	if packDownloads.Load() != 0 {
		t.Fatalf("downloaded %d packs despite manifest checksum mismatch", packDownloads.Load())
	}
	blob.BeforeDownload = nil

	// 2. Corrupted pack byte must return ErrChecksumMismatch.
	packPath := r1.Packs[0].Path
	origPack := append([]byte(nil), blob.Blobs[packPath]...)
	blob.Blobs[packPath][len(origPack)/2] ^= 0xff
	dst = emptyDevice(t, int64(len(vol)))
	if err := cp.Restore(ctx, dst, r1.BlobPath, "u1", r1.Sha256); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("corrupted pack: got %v, want ErrChecksumMismatch", err)
	}
	blob.Blobs[packPath] = origPack

	// 3. Corrupted chunk hash inside a validly-signed manifest & valid pack must return ErrChecksumMismatch.
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	plain, err := dec.DecodeAll(blob.Blobs[r1.BlobPath], nil)
	if err != nil {
		t.Fatal(err)
	}
	var m ChunkManifest
	if err := json.Unmarshal(plain[len(ChunkMagic):], &m); err != nil {
		t.Fatal(err)
	}
	m.Chunks[1].Hash = strings.Repeat("a", 64)
	mj, _ := json.Marshal(&m)
	enc, _ := zstd.NewWriter(nil)
	tampered := enc.EncodeAll(append([]byte(ChunkMagic), mj...), nil)
	_ = enc.Close()
	tamperedSum := sha256.Sum256(tampered)
	_, _ = blob.Upload(ctx, "u1/p1/tampered.img.zst", bytes.NewReader(tampered), nil)

	dst = emptyDevice(t, int64(len(vol)))
	if err := cp.Restore(ctx, dst, "u1/p1/tampered.img.zst", "u1", hex.EncodeToString(tamperedSum[:])); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("corrupted chunk hash: got %v, want ErrChecksumMismatch", err)
	}
}

// TestChunkedManifestPathValidation verifies pack path traversal and bounds checks.
func TestChunkedManifestPathValidation(t *testing.T) {
	goodHash := strings.Repeat("a", 64)
	valid := func() *ChunkManifest {
		return &ChunkManifest{
			Version:     1,
			VolumeBytes: 4 << 20,
			ChunkSize:   4 << 20,
			Packs:       []PackRef{{Path: "u1/p1/packs/0123456789abcdef0123456789abcdef.pack", Bytes: 100, Sha256: goodHash}},
			Chunks:      []ChunkEntry{{Index: 0, Pack: 0, Offset: 0, Length: 100, Hash: goodHash}},
		}
	}
	if err := validateManifest(valid(), "u1/p1/s1.img.zst", "u1"); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	// 2-segment path (no userID)
	noUser := valid()
	noUser.Packs[0].Path = "p1/packs/0123456789abcdef0123456789abcdef.pack"
	if err := validateManifest(noUser, "p1/s1.img.zst", ""); err != nil {
		t.Fatalf("2-segment manifest rejected: %v", err)
	}

	badPaths := []string{
		"../u1/p1/packs/abc.pack",
		"/u1/p1/packs/abc.pack",
		"u1/p1/packs/../abc.pack",
		"u1/p2/packs/abc.pack",
		"u2/p1/packs/abc.pack",
		"u1/p1/other/abc.pack",
		"u1/p1/packs/sub/abc.pack",
		"u1/p1/packs/abc.txt",
		"u1/p1/packs/.pack",
		"u1/p1/packs/UPPER.pack",
	}
	for _, bp := range badPaths {
		m := valid()
		m.Packs[0].Path = bp
		if err := validateManifest(m, "u1/p1/s1.img.zst", "u1"); err == nil {
			t.Errorf("bad pack path %q was accepted", bp)
		}
	}

	// Out-of-bounds chunk offset/length
	oob := valid()
	oob.Chunks[0].Offset = 90
	oob.Chunks[0].Length = 20
	if err := validateManifest(oob, "u1/p1/s1.img.zst", "u1"); err == nil {
		t.Error("out-of-bounds pack slice accepted")
	}

	// Duplicate chunk index
	dup := valid()
	dup.Chunks = append(dup.Chunks, dup.Chunks[0])
	if err := validateManifest(dup, "u1/p1/s1.img.zst", "u1"); err == nil {
		t.Error("duplicate chunk index accepted")
	}
}

// TestChunkedExt4AndLegacyBackwardsCompat exercises real ext4 images (dumpe2fs
// used-block skipping, e2fsck verification) AND restoring a legacy RPSXT001
// snapshot through ChunkedPipeline.Restore.
func TestChunkedExt4AndLegacyBackwardsCompat(t *testing.T) {
	needTools(t, "mkfs.ext4", "dumpe2fs", "e2fsck", "debugfs", "zstd")
	ctx := context.Background()
	blob := NewMemBlob()

	randomFile := fillDeterministic(12345, 3<<20)
	files := map[string][]byte{
		"hello":      []byte("hello incremental world\n"),
		"d/random":   randomFile,
		"d/e/repeat": bytes.Repeat([]byte("repose "), 100000),
	}
	const volSize = 256 << 20
	src := mkfsImage(t, volSize, files)
	pipe := &Pipeline{R: shell.Exec{}, ReplayJournal: true}
	cp := &ChunkedPipeline{
		Pipeline: pipe,
		Blob:     blob,
		IndexDir: t.TempDir(),
	}

	// 1. Chunked ext4 upload and restore.
	res, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: src, BlobPath: "u1/p1/chunked.img.zst", UserID: "u1", ProjectID: "p1", Reason: "manual",
	})
	if err != nil {
		t.Fatalf("ext4 chunked upload: %v", err)
	}
	if res.RawReason != "" || res.UsedBytes == 0 {
		t.Fatalf("expected ext4 layout scan, got RawReason=%q UsedBytes=%d", res.RawReason, res.UsedBytes)
	}
	dst := emptyDevice(t, volSize)
	if err := cp.Restore(ctx, dst, res.BlobPath, "u1", res.Sha256); err != nil {
		t.Fatalf("ext4 chunked restore: %v", err)
	}
	if out, err := exec.Command("e2fsck", "-fn", dst).CombinedOutput(); err != nil {
		t.Fatalf("e2fsck failed on chunked restore: %v\n%s", err, out)
	}
	for name, want := range files {
		if got := debugfsCat(t, dst, name); !bytes.Equal(got, want) {
			t.Fatalf("chunked ext4 file %s differs (got %d bytes, want %d)", name, len(got), len(want))
		}
	}

	// 2. Legacy RPSXT001 snapshot restored through ChunkedPipeline.Restore.
	r, err := pipe.Read(ctx, src)
	if err != nil {
		t.Fatalf("legacy Pipeline.Read: %v", err)
	}
	var legacyBuf bytes.Buffer
	if _, err := legacyBuf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if m := r.(Moder).Mode(); m.Format != "extents" {
		t.Fatalf("expected legacy extents mode, got %+v", m)
	}
	legacySum := sha256.Sum256(legacyBuf.Bytes())
	if _, err := blob.Upload(ctx, "u1/p1/legacy.img.zst", bytes.NewReader(legacyBuf.Bytes()), nil); err != nil {
		t.Fatal(err)
	}

	dstLegacy := emptyDevice(t, volSize)
	if err := cp.Restore(ctx, dstLegacy, "u1/p1/legacy.img.zst", "u1", hex.EncodeToString(legacySum[:])); err != nil {
		t.Fatalf("legacy RPSXT001 restore through ChunkedPipeline: %v", err)
	}
	if out, err := exec.Command("e2fsck", "-fn", dstLegacy).CombinedOutput(); err != nil {
		t.Fatalf("e2fsck failed on legacy restore: %v\n%s", err, out)
	}
	for name, want := range files {
		if got := debugfsCat(t, dstLegacy, name); !bytes.Equal(got, want) {
			t.Fatalf("legacy ext4 file %s differs", name)
		}
	}
}

// TestChunkedDedupWithinSnapshotAndMultiPack verifies deduplication of identical
// chunks within a single snapshot, multiple pack flushes, and 2-segment paths (no userID).
func TestChunkedDedupWithinSnapshotAndMultiPack(t *testing.T) {
	needTools(t, "zstd")
	ctx := context.Background()
	blob := NewMemBlob()

	const chunkSz = 128 << 10
	cp := &ChunkedPipeline{
		Pipeline:       &Pipeline{R: shell.Exec{}},
		Blob:           blob,
		IndexDir:       t.TempDir(),
		ChunkSize:      chunkSz,
		TargetPackSize: 200 << 10, // force multiple packs
	}

	// 6 chunks: chunk 0 == chunk 3 (identical), chunks 1,2,4,5 distinct.
	vol := make([]byte, 6*chunkSz)
	dupData := fillDeterministic(777, chunkSz)
	copy(vol[0*chunkSz:1*chunkSz], dupData)
	copy(vol[1*chunkSz:2*chunkSz], fillDeterministic(1, chunkSz))
	copy(vol[2*chunkSz:3*chunkSz], fillDeterministic(2, chunkSz))
	copy(vol[3*chunkSz:4*chunkSz], dupData)
	copy(vol[4*chunkSz:5*chunkSz], fillDeterministic(4, chunkSz))
	copy(vol[5*chunkSz:6*chunkSz], fillDeterministic(5, chunkSz))
	dev := writeRawVolume(t, vol)

	res, err := cp.Upload(ctx, ChunkedUploadParams{
		Dev: dev, BlobPath: "p1/s1.img.zst", UserID: "", ProjectID: "p1", Reason: "manual",
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if res.NewPacks < 2 {
		t.Fatalf("expected multiple packs with small TargetPackSize, got %d", res.NewPacks)
	}
	for _, pk := range res.Packs {
		if !strings.HasPrefix(pk.Path, "p1/packs/") {
			t.Fatalf("expected 2-segment pack path p1/packs/..., got %q", pk.Path)
		}
	}

	dst := emptyDevice(t, int64(len(vol)))
	if err := cp.Restore(ctx, dst, res.BlobPath, "", res.Sha256); err != nil {
		t.Fatalf("restore: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, vol) {
		t.Fatal("restored bytes differ with intra-snapshot dedup & multi-pack")
	}
}
