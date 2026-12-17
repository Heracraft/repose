package app

import (
	"testing"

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
