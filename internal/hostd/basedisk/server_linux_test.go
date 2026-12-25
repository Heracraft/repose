//go:build linux

package basedisk

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/heracraft/repose/internal/obs"
)

// Status asks the socket first so a hung server that already wrote
// server.failed while serving a machine still looks unresponsive to tend.
func TestStatusAsksSocketBeforeFailedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, failedFile), []byte("status"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &Host{}
	st, err := h.Status(t.Context(), dir)
	if err != nil || st.Phase != Failed || st.Reason != "status" {
		t.Fatalf("no disks: %+v %v", st, err)
	}
	d := newDisks(dir, obs.Nop(obs.ComponentHostd))
	d.set("g1", &disk{Guest: "g1", Dir: dir, NBD: 0, Boot: bootID()})
	if _, err := h.Status(t.Context(), dir); err == nil {
		t.Fatal("status hid a dead socket behind server.failed while a machine still has a disk")
	}
}

// HasDisks reads the on-disk record filtered to this boot so baseimg.serving
// still knows a machine uses the server during a brief Status error.
func TestHostHasDisksReadsOnDiskRecord(t *testing.T) {
	dir := t.TempDir()
	h := &Host{}
	if h.HasDisks(dir) {
		t.Fatal("empty dir reported disks")
	}
	d := newDisks(dir, obs.Nop(obs.ComponentHostd))
	d.set("g1", &disk{Guest: "g1", Dir: dir, NBD: 0, Boot: "old-boot"})
	if h.HasDisks(dir) {
		t.Fatal("stale boot record reported disks")
	}
	d.set("g1", &disk{Guest: "g1", Dir: dir, NBD: 0, Boot: bootID()})
	if !h.HasDisks(dir) {
		t.Fatal("current boot record reported no disks")
	}
}
