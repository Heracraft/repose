package basedisk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/obs"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// serve runs a server on p's image as its list ix has it, in dir.
func (p *published) serve(t *testing.T, dir string, ix *Index) error {
	t.Helper()
	list, err := ix.Encode()
	if err != nil {
		t.Fatal(err)
	}
	p.before(func(w http.ResponseWriter, r *http.Request) bool {
		body, ok := map[string][]byte{"/listed/" + IndexFile: list, "/k": []byte("kernel"), "/i": []byte("initrd")}[r.URL.Path]
		if ok {
			http.ServeContent(w, r, "x", time.Time{}, bytes.NewReader(body))
		}
		return ok
	})
	c, err := json.Marshal(Config{Version: "1", Kernel: basefetch.Source{URL: p.url + "/k", SHA256: sum([]byte("kernel"))},
		Initrd: basefetch.Source{URL: p.url + "/i", SHA256: sum([]byte("initrd"))}, Rootfs: basefetch.Source{URL: p.url + "/rootfs.erofs", SHA256: sum(p.data)},
		Blocks: basefetch.Source{URL: p.url + "/listed/" + IndexFile, SHA256: sum(list)}, Files: [3]string{"k", "i", "rootfs.erofs"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, configFile), c, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	if err := Serve(ctx, dir, obs.Nop(obs.ComponentHostd)); err != nil {
		return err
	}
	return ctx.Err()
}

// A list with wrong hashes costs time and not the image: the digest of the
// whole has the last word.
func TestAWrongListEndsInTheRightImage(t *testing.T) {
	p, dir := publish(t, 400), t.TempDir()
	ix := *p.ix
	ix.sums = bytes.Clone(ix.sums)
	for _, i := range []int{35, 120, 150} { // of a boot, of an agent, of the rest
		ix.sums[i*sha256.Size] ^= 1
	}
	if err := p.serve(t, dir, &ix); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "rootfs.erofs")); err != nil || !bytes.Equal(b, p.data) {
		t.Fatal("not the image", err)
	}
}

// A list of another image is found out before a machine starts on it, and an
// image that is not the one named is never given its name.
func TestAnotherImagesListIsRefused(t *testing.T) {
	p := publish(t, 400)
	for name, change := range map[string]func(*Index){
		"another image": func(ix *Index) { _, _ = rand.NewChaCha8([32]byte{2}).Read(ix.sums) },
		"another middle": func(ix *Index) {
			_, _ = rand.NewChaCha8([32]byte{2}).Read(ix.sums[20*sha256.Size : 380*sha256.Size])
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, ix := t.TempDir(), *p.ix
			ix.sums = bytes.Clone(ix.sums)
			change(&ix)
			if err := p.serve(t, dir, &ix); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, failedFile)); err != nil {
				t.Error("hostd does not hear of it")
			}
			if _, err := os.Stat(filepath.Join(dir, "rootfs.erofs")); !errors.Is(err, os.ErrNotExist) {
				t.Error("the image has its name")
			}
		})
	}
}

// Reads that wait are answered from the whole image as soon as somebody else
// has put it there, and the server that could not finish is done.
func TestTheWholeImageAnswersWhoWaits(t *testing.T) {
	p, dir := publish(t, 400), t.TempDir()
	d := p.open(t, filepath.Join(dir, PartialFile)) // nothing fetches
	if ok, err := d.put(3, p.data[3*Block:4*Block]); !ok || err != nil {
		t.Fatal(ok, err)
	}
	read := make(chan struct{})
	go func() { d.want(t, p, 150*Block, 4096); close(read) }()
	time.Sleep(50 * time.Millisecond)
	path := filepath.Join(dir, "rootfs.erofs")
	if err := os.WriteFile(path, p.data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if n := d.becomes(f); n != 0 {
		t.Errorf("%d blocks are said to be others", n)
	}
	<-read
	d.want(t, p, 0, p.ix.Size)
}

// A server that starts after the whole image is already there removes the
// partial file and exits cleanly.
func TestServeAlreadyWholeRemovesPartial(t *testing.T) {
	p, dir := publish(t, 64), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rootfs.erofs"), p.data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, PartialFile), p.data[:Block], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.serve(t, dir, p.ix); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, PartialFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial file left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, configFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config left behind: %v", err)
	}
}

// A server whose run failed while a machine still has a disk keeps the partial
// file readable until the whole image replaces it.
func TestFailedServerKeepsFilesOpenUntilServeReturns(t *testing.T) {
	p, dir := publish(t, 64), t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, PartialFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(p.data[:Block]); err != nil {
		t.Fatal(err)
	}
	s := &server{dir: dir, log: obs.Nop(obs.ComponentHostd), opened: make(chan struct{}), disks: newDisks(dir, obs.Nop(obs.ComponentHostd))}
	s.keep(f)
	img := newImage(p.ix, f, s.log)
	img.mark(0)
	s.img = img
	s.set(Failed, "status")
	s.open()
	img.abort(ErrFailed)
	// Existing reads of already-present blocks still work; new attaches fail at once.
	img.want(t, p, 0, Block)
	if _, err := s.image(t.Context()); !errors.Is(err, ErrFailed) {
		t.Fatalf("s.image = %v, want ErrFailed", err)
	}
	if err := img.ready(t.Context(), 1); !errors.Is(err, ErrFailed) {
		t.Fatalf("img.ready = %v, want ErrFailed", err)
	}
	s.closeFiles()
}
