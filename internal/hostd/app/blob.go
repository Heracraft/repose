package app

import (
	"path/filepath"

	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/snapshot"
)

func init() {
	// Wire Wave 0's --blob-api hook to PresignedBlob backed by hostd's rotated
	// mTLS gRPC dialer (DECISIONS I-2592, I-2597).
	newAPIBlob = func(d *Daemon) (snapshot.Blob, error) {
		return snapshot.NewPresignedBlob(d.DialHostService), nil
	}
}

// newChunkedPipeline enables block-level incremental chunked snapshots
// (DECISIONS I-3046) on hosts using PresignedBlob (--blob-api). FileBlob and
// legacy hosts return nil and keep the existing Stream path unchanged.
func newChunkedPipeline(stateDir string, blob snapshot.Blob, st snapshot.Streamer) *snapshot.ChunkedPipeline {
	if _, ok := blob.(*snapshot.PresignedBlob); !ok {
		return nil
	}
	pipe, ok := st.(*snapshot.Pipeline)
	if !ok {
		return nil
	}
	var indexDir string
	if stateDir != "" {
		indexDir = filepath.Join(stateDir, "snap-index")
	}
	return &snapshot.ChunkedPipeline{
		Pipeline: pipe,
		Blob:     blob,
		IndexDir: indexDir,
	}
}

// wireSnapshotDeps wires Chunked (for PresignedBlob hosts) and, on owned or
// --snapshot-dir hosts, RemoteBlob + RemoteChunked alongside local FileBlob so
// commands with UseRemoteStore stream incremental chunks to an account's BYO
// S3 bucket via PresignSnapshot while UseRemoteStore=false keeps reading and
// writing local snapshots (DECISIONS I-3046, I-3048).
func wireSnapshotDeps(d *Daemon, o Options, deps *guest.Deps) error {
	deps.Chunked = newChunkedPipeline(o.StateDir, deps.Blob, deps.Stream)
	if !o.OwnedHost && o.SnapshotDir == "" {
		return nil
	}
	if _, ok := deps.Blob.(*snapshot.PresignedBlob); ok {
		deps.RemoteBlob = deps.Blob
		deps.RemoteChunked = deps.Chunked
		return nil
	}
	if newAPIBlob == nil || d == nil {
		return nil
	}
	rb, err := newAPIBlob(d)
	if err != nil {
		return err
	}
	deps.RemoteBlob = rb
	deps.RemoteChunked = newChunkedPipeline(o.StateDir, rb, deps.Stream)
	return nil
}
