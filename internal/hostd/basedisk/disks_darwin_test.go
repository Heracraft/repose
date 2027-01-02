package basedisk

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/obs"
)

func nbdClientRead(t *testing.T, sock string, off uint64, n uint32) ([]byte, uint32) {
	t.Helper()
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", sock, err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	be := binary.BigEndian

	var hello [18]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil {
		t.Fatalf("hello: %v", err)
	}
	if be.Uint64(hello[:8]) != nbdMagic || be.Uint64(hello[8:16]) != nbdOptMagic {
		t.Fatalf("bad magic: %x", hello)
	}
	// Send client flags (fixed newstyle + no zeroes).
	if _, err := c.Write(be.AppendUint32(nil, 1|nbdNoZeroes)); err != nil {
		t.Fatalf("flags: %v", err)
	}
	// Send NBD_OPT_GO with empty export name and 0 info requests.
	opt := be.AppendUint64(nil, nbdOptMagic)
	opt = be.AppendUint32(opt, nbdOptGo)
	opt = be.AppendUint32(opt, 6) // 4-byte name len (0) + 2-byte info count (0)
	opt = append(opt, 0, 0, 0, 0, 0, 0)
	if _, err := c.Write(opt); err != nil {
		t.Fatalf("opt go: %v", err)
	}
	for {
		var rh [20]byte
		if _, err := io.ReadFull(c, rh[:]); err != nil {
			t.Fatalf("opt reply: %v", err)
		}
		if be.Uint64(rh[:8]) != nbdOptReply {
			t.Fatalf("bad opt reply magic: %x", rh[:8])
		}
		kind, rlen := be.Uint32(rh[12:16]), be.Uint32(rh[16:20])
		if _, err := io.CopyN(io.Discard, c, int64(rlen)); err != nil {
			t.Fatalf("opt reply body: %v", err)
		}
		if kind == nbdRepAck {
			break
		}
	}

	req := be.AppendUint32(nil, nbdRequest)
	req = be.AppendUint16(req, 0)
	req = be.AppendUint16(req, nbdCmdRead)
	req = be.AppendUint64(req, 42)
	req = be.AppendUint64(req, off)
	req = be.AppendUint32(req, n)
	if _, err := c.Write(req); err != nil {
		t.Fatalf("read req: %v", err)
	}
	var rep [16]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if be.Uint32(rep[:4]) != nbdReply || be.Uint64(rep[8:16]) != 42 {
		t.Fatalf("bad reply: %x", rep)
	}
	code := be.Uint32(rep[4:8])
	if code != 0 {
		return nil, code
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read payload: %v", err)
	}
	return buf, 0
}

func TestDarwinDisksAttachTakeOverFinish(t *testing.T) {
	dir := t.TempDir()
	// Keep guestDir short so Unix socket path stays under macOS's 104-byte sun_path limit.
	guestDir, err := os.MkdirTemp("/tmp", "bd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(guestDir) })
	imgPath := filepath.Join(dir, "rootfs.erofs")
	data := bytes.Repeat([]byte("repose-mac-nbd!"), 2*Block/15+1)[:2*Block]
	if err := os.WriteFile(imgPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	img := newImage(&Index{Size: int64(len(data))}, f, obs.Nop(obs.ComponentHostd))
	img.settle()

	ds := newDisks(dir, obs.Nop(obs.ComponentHostd))
	d, err := ds.attach(t.Context(), img, attachRequest{Guest: "g1", Dir: guestDir, UID: os.Getuid(), GID: os.Getgid()})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if d.Whole || d.Path != filepath.Join(guestDir, RootNode) {
		t.Fatalf("unexpected disk: %+v", d)
	}
	if !(&Host{}).OnImage(guestDir) {
		t.Fatal("OnImage should be true while root.img points to root.nbd")
	}
	got, code := nbdClientRead(t, d.Path, 0, 4096)
	if code != 0 || !bytes.Equal(got, data[:4096]) {
		t.Fatalf("nbd read: code=%d match=%v", code, bytes.Equal(got, data[:4096]))
	}

	// Simulate crash and takeover by a fresh disks instance: socket is atomically
	// replaced and serves reads again.
	ds2 := newDisks(dir, obs.Nop(obs.ComponentHostd))
	ds2.takeOver(img)
	if ds2.count() != 1 {
		t.Fatalf("takeOver count = %d, want 1", ds2.count())
	}
	got, code = nbdClientRead(t, d.Path, Block, 4096)
	if code != 0 || !bytes.Equal(got, data[Block:Block+4096]) {
		t.Fatalf("nbd read after takeOver: code=%d match=%v", code, bytes.Equal(got, data[Block:Block+4096]))
	}

	// Finish flips root.img to the finished file; OnImage becomes false, and
	// detaching ends wait().
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ds2.finish(ctx, imgPath) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		target, err := os.Readlink(filepath.Join(guestDir, RootNode))
		if err == nil && target == imgPath {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if (&Host{}).OnImage(guestDir) {
		t.Fatal("OnImage should be false after finish relinks root.img to the file")
	}
	ds2.mu.Lock()
	ds2.detach(ds2.by["g1"])
	ds2.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("finish: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("finish did not return after last disk detached")
	}
	if _, err := os.Stat(filepath.Join(guestDir, rootSocket)); !os.IsNotExist(err) {
		t.Fatalf("root.nbd still exists after detach: %v", err)
	}
}

func TestDarwinReadDisksFiltersOldBoot(t *testing.T) {
	dir := t.TempDir()
	nowBoot := bootID()
	if nowBoot == "" {
		t.Skip("no kern.boottime")
	}
	raw, err := json.Marshal([]*disk{
		{Guest: "old", Dir: "/tmp/old", Boot: "0.0"},
		{Guest: "cur", Dir: "/tmp/cur", Boot: nowBoot},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, disksFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got := readDisks(dir)
	if len(got) != 1 || got[0].Guest != "cur" {
		t.Fatalf("readDisks = %+v, want only cur", got)
	}
}

func TestDarwinReserveAndDataFrom(t *testing.T) {
	p := filepath.Join(t.TempDir(), "partial")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	const size = 4 * Block
	if err := reserve(f, size); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	st, err := f.Stat()
	if err != nil || st.Size() != size {
		t.Fatalf("stat after reserve: size=%d err=%v", st.Size(), err)
	}
	off, ok := dataFrom(f, 0)
	t.Logf("after reserve(4 blocks) before write: dataFrom(0) = (%d, %v)", off, ok)
	if ok {
		t.Fatalf("expected sparse hole after reserve before write, got dataFrom(0)=(%d, true)", off)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{0x5a}, Block), 2*Block); err != nil {
		t.Fatal(err)
	}
	off2, ok2 := dataFrom(f, Block)
	t.Logf("after write at block 2: dataFrom(Block) = (%d, %v)", off2, ok2)
	if !ok2 || off2 != 2*Block {
		t.Fatalf("dataFrom(Block) = (%d, %v), want (%d, true)", off2, ok2, 2*Block)
	}
}
