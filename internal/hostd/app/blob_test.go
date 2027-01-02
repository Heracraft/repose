package app

import (
	"path/filepath"
	"testing"

	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/snapshot"
)

func TestNewAPIBlobHookWired(t *testing.T) {
	if newAPIBlob == nil {
		t.Fatal("newAPIBlob hook is nil; --blob-api would fail")
	}
	d := &Daemon{}
	b, err := newAPIBlob(d)
	if err != nil {
		t.Fatalf("newAPIBlob: %v", err)
	}
	if _, ok := b.(*snapshot.PresignedBlob); !ok {
		t.Fatalf("newAPIBlob returned %T, want *snapshot.PresignedBlob", b)
	}
	// Fleet snapshot stores are deleted by api retention, never by hostd DeleteSnapshot.
	if _, ok := b.(snapshot.Deleter); ok {
		t.Fatal("PresignedBlob must not implement snapshot.Deleter")
	}
}

func TestNewChunkedPipelineWiring(t *testing.T) {
	stateDir := t.TempDir()
	pb := snapshot.NewPresignedBlob(nil)
	pipe := &snapshot.Pipeline{}

	cp := newChunkedPipeline(stateDir, pb, pipe)
	if cp == nil {
		t.Fatal("expected ChunkedPipeline for PresignedBlob + Pipeline")
	}
	wantIdx := filepath.Join(stateDir, "snap-index")
	if cp.IndexDir != wantIdx {
		t.Fatalf("IndexDir=%q, want %q", cp.IndexDir, wantIdx)
	}
	if cp.Blob != pb || cp.Pipeline != pipe {
		t.Fatal("ChunkedPipeline did not wire Blob and Pipeline")
	}

	// FileBlob and FakeStreamer must stay on legacy Stream path.
	if got := newChunkedPipeline(stateDir, &snapshot.FileBlob{Dir: stateDir}, pipe); got != nil {
		t.Fatalf("expected nil ChunkedPipeline for FileBlob, got %+v", got)
	}
	if got := newChunkedPipeline(stateDir, pb, &snapshot.FakeStreamer{}); got != nil {
		t.Fatalf("expected nil ChunkedPipeline for FakeStreamer, got %+v", got)
	}
}

func TestWireSnapshotDepsOwnedHost(t *testing.T) {
	stateDir := t.TempDir()
	snapDir := t.TempDir()
	pipe := &snapshot.Pipeline{}
	d := &Daemon{}

	// Owned host with local FileBlob wires RemoteBlob (PresignedBlob) + RemoteChunked alongside local Blob.
	ownedDeps := guest.Deps{
		Blob:   &snapshot.FileBlob{Dir: snapDir},
		Stream: pipe,
	}
	if err := wireSnapshotDeps(d, Options{OwnedHost: true, StateDir: stateDir, SnapshotDir: snapDir}, &ownedDeps); err != nil {
		t.Fatalf("wireSnapshotDeps owned: %v", err)
	}
	if ownedDeps.Chunked != nil {
		t.Fatalf("owned local FileBlob should keep Chunked=nil, got %+v", ownedDeps.Chunked)
	}
	if _, ok := ownedDeps.RemoteBlob.(*snapshot.PresignedBlob); !ok {
		t.Fatalf("owned RemoteBlob=%T, want *snapshot.PresignedBlob", ownedDeps.RemoteBlob)
	}
	if ownedDeps.RemoteChunked == nil {
		t.Fatal("owned RemoteChunked is nil; want *snapshot.ChunkedPipeline")
	}
	wantIdx := filepath.Join(stateDir, "snap-index")
	if ownedDeps.RemoteChunked.IndexDir != wantIdx || ownedDeps.RemoteChunked.Blob != ownedDeps.RemoteBlob || ownedDeps.RemoteChunked.Pipeline != pipe {
		t.Fatalf("owned RemoteChunked mismatch: %+v", ownedDeps.RemoteChunked)
	}

	// Fleet --blob-api host wires Chunked only and leaves RemoteBlob/RemoteChunked nil.
	pb := snapshot.NewPresignedBlob(d.DialHostService)
	fleetDeps := guest.Deps{
		Blob:   pb,
		Stream: pipe,
	}
	if err := wireSnapshotDeps(d, Options{BlobAPI: true, StateDir: stateDir}, &fleetDeps); err != nil {
		t.Fatalf("wireSnapshotDeps fleet: %v", err)
	}
	if fleetDeps.Chunked == nil || fleetDeps.Chunked.Blob != pb {
		t.Fatalf("fleet Chunked mismatch: %+v", fleetDeps.Chunked)
	}
	if fleetDeps.RemoteBlob != nil || fleetDeps.RemoteChunked != nil {
		t.Fatalf("fleet host should leave RemoteBlob/RemoteChunked nil, got %T / %+v", fleetDeps.RemoteBlob, fleetDeps.RemoteChunked)
	}

	// Owned host already using PresignedBlob shares it with RemoteBlob/RemoteChunked.
	ownedAPIDeps := guest.Deps{
		Blob:   pb,
		Stream: pipe,
	}
	if err := wireSnapshotDeps(d, Options{OwnedHost: true, BlobAPI: true, StateDir: stateDir}, &ownedAPIDeps); err != nil {
		t.Fatalf("wireSnapshotDeps owned blob-api: %v", err)
	}
	if ownedAPIDeps.RemoteBlob != pb || ownedAPIDeps.RemoteChunked != ownedAPIDeps.Chunked || ownedAPIDeps.RemoteChunked == nil {
		t.Fatalf("owned blob-api RemoteBlob/RemoteChunked mismatch: %T / %+v", ownedAPIDeps.RemoteBlob, ownedAPIDeps.RemoteChunked)
	}

	// Non-owned --snapshot-dir host also wires RemoteBlob + RemoteChunked when newAPIBlob is available.
	snapDirDeps := guest.Deps{
		Blob:   &snapshot.FileBlob{Dir: snapDir},
		Stream: pipe,
	}
	if err := wireSnapshotDeps(d, Options{StateDir: stateDir, SnapshotDir: snapDir}, &snapDirDeps); err != nil {
		t.Fatalf("wireSnapshotDeps snapshot-dir: %v", err)
	}
	if snapDirDeps.Chunked != nil || snapDirDeps.RemoteBlob == nil || snapDirDeps.RemoteChunked == nil {
		t.Fatalf("snapshot-dir wiring mismatch: chunked=%v remoteBlob=%T remoteChunked=%v", snapDirDeps.Chunked, snapDirDeps.RemoteBlob, snapDirDeps.RemoteChunked)
	}
}
