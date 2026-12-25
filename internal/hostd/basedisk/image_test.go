package basedisk

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/obs"
)

// published is an image with a boot pack and an agent pack behind an HTTP
// server that a test can put a hook in front of.
type published struct {
	data []byte
	ix   *Index
	url  string
	hook atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
}

func publish(t *testing.T, blocks int) *published {
	t.Helper()
	p := &published{data: make([]byte, blocks*Block-4096)}
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(p.data)
	dir := t.TempDir()
	root := filepath.Join(dir, "rootfs.erofs")
	if err := os.WriteFile(root, p.data, 0o600); err != nil {
		t.Fatal(err)
	}
	span := func(a, b int) (l []int) {
		for i := a; i < b; i++ {
			l = append(l, i)
		}
		return l
	}
	if _, err := Publish(root, dir, []List{{Name: Boot, Blocks: append([]int{9, 2}, span(20, 40)...)}, {Name: "agent", Blocks: span(100, 140)}, {Name: "browser", Blocks: span(200, 380)}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	if p.ix, err = Parse(raw); err != nil {
		t.Fatal(err)
	}
	fs := http.FileServer(http.Dir(dir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := p.hook.Load(); h != nil && (*h)(w, r) {
			return
		}
		fs.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

func (p *published) before(h func(http.ResponseWriter, *http.Request) bool) { p.hook.Store(&h) }

func (p *published) open(t *testing.T, path string) *image {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := f.Truncate(p.ix.Size); err != nil {
		t.Fatal(err)
	}
	d := newImage(p.ix, f, obs.Nop(obs.ComponentHostd))
	d.fetch = basefetch.Fetcher{Wait: time.Millisecond, Stall: 2 * time.Second}
	d.packURL = func(k Pack) string { return p.url + "/" + k.File }
	if d.lay, err = d.fetch.Layout(t.Context(), p.url+"/rootfs.erofs"); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *image) want(t *testing.T, p *published, off, n int64) {
	t.Helper()
	b := make([]byte, n)
	if err := d.read(b, off, func() bool { return t.Context().Err() != nil }); err != nil {
		t.Fatalf("read %d+%d: %v", off, n, err)
	}
	if !bytes.Equal(b, p.data[off:off+n]) {
		t.Fatalf("read %d+%d gave other bytes", off, n)
	}
}

func TestWholeImageArrives(t *testing.T) {
	p := publish(t, 400)
	d := p.open(t, filepath.Join(t.TempDir(), "img"))
	if err := d.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.want(t, p, 0, p.ix.Size)
}

// A read of what no pack brings is answered while the packs are stuck, and
// enough reads of one pack bring that pack before the ones in front of it.
func TestWaitingReadGoesFirst(t *testing.T) {
	p := publish(t, 400)
	stuck := make(chan struct{})
	p.before(func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "hot-agent") {
			select {
			case <-stuck:
			case <-r.Context().Done():
			}
		}
		return false
	})
	d := p.open(t, filepath.Join(t.TempDir(), "img"))
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.run(ctx) }()
	d.want(t, p, 150*Block+100, 2*Block)
	for i := range int64(9) {
		d.want(t, p, (200+20*i)*Block, 4096)
	}
	d.mu.Lock()
	if d.have[120] || !d.packs[2].wanted {
		t.Errorf("the wanted pack did not come before the stuck one: %+v, block 120 here %v", d.packs, d.have[120])
	}
	d.mu.Unlock()
	close(stuck)
	d.want(t, p, 0, p.ix.Size)
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// A pack that gives way to waiting reads brings none of them: a read of its
// blocks is fetched by itself.
func TestReadDoesNotWaitForAPackThatGivesWay(t *testing.T) {
	p := publish(t, 400)
	p.before(func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "hot-browser") {
			<-r.Context().Done()
		}
		return false
	})
	d := p.open(t, filepath.Join(t.TempDir(), "img"))
	d.fetch.Stall = time.Minute
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.run(ctx) }()
	d.mu.Lock()
	for !d.packs[2].running {
		d.cond.Wait()
	}
	d.mu.Unlock()
	d.want(t, p, 300*Block, 4096)
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// No wrong byte reaches a machine, and one wrong block holds up no other. It
// waits in the file, unread, for the digest of the whole.
func TestWrongBlockIsNeverRead(t *testing.T) {
	p := publish(t, 400)
	var right atomic.Bool
	p.before(func(w http.ResponseWriter, r *http.Request) bool {
		if right.Load() || r.URL.Path != "/rootfs.erofs" {
			return false
		}
		bad := bytes.Clone(p.data)
		bad[150*Block+7] ^= 1
		http.ServeContent(w, r, "x", time.Time{}, bytes.NewReader(bad))
		return true
	})
	d := p.open(t, filepath.Join(t.TempDir(), "img"))
	var read atomic.Bool
	got := make(chan struct{})
	go func() { defer close(got); d.want(t, p, 150*Block, 4096); read.Store(true) }()
	if err := d.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if read.Load() || d.n != 399 || !d.aside[150] {
		t.Fatalf("read %v, %d of 400 here, aside %v", read.Load(), d.n, d.aside)
	}
	right.Store(true)
	d.mu.Lock()
	clear(d.aside)
	d.mu.Unlock()
	if err := d.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-got
	d.want(t, p, 0, p.ix.Size)
}

// A process that dies leaves blocks for the next, which reads them again and
// keeps none that changed.
func TestNextProcessGoesOn(t *testing.T) {
	p := publish(t, 400)
	path := filepath.Join(t.TempDir(), "img")
	if err := p.open(t, path).run(t.Context()); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("x"), 50*Block); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	d := p.open(t, path)
	d.scan(t.Context())
	if d.n != 399 || d.have[50] {
		t.Fatalf("took %d of 400 blocks, the changed one: %v", d.n, d.have[50])
	}
	if err := d.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.want(t, p, 0, p.ix.Size)
}

// The device protocol: a read, one past the end, and a machine that is
// dropped while its read waits.
func TestDeviceAnswers(t *testing.T) {
	p := publish(t, 400)
	d := p.open(t, filepath.Join(t.TempDir(), "img")) // nothing fetches
	ok, err := d.put(3, p.data[3*Block:4*Block])
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	mine, theirs := net.Pipe()
	e := &export{img: d}
	go func() { _ = e.serve(theirs) }()
	ask := func(cookie, off uint64, n uint32) {
		h := make([]byte, 28)
		binary.BigEndian.PutUint32(h, nbdRequest)
		binary.BigEndian.PutUint64(h[8:], cookie)
		binary.BigEndian.PutUint64(h[16:], off)
		binary.BigEndian.PutUint32(h[24:], n)
		if _, err := mine.Write(h); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(cookie uint64, code uint32, n int) []byte {
		h := make([]byte, 16+n)
		if _, err := io.ReadFull(mine, h); err != nil {
			t.Fatal(err)
		}
		if c, k := binary.BigEndian.Uint64(h[8:]), binary.BigEndian.Uint32(h[4:]); c != cookie || k != code {
			t.Fatalf("answer %d code %d, not %d code %d", c, k, cookie, code)
		}
		return h[16:]
	}
	ask(1, 3*Block+512, 4096)
	if !bytes.Equal(answer(1, 0, 4096), p.data[3*Block+512:][:4096]) {
		t.Fatal("other bytes")
	}
	ask(2, uint64(p.ix.Size), 4096)
	answer(2, nbdEINVAL, 0)
	ask(3, 0, 4096) // not here, and nothing brings it
	time.Sleep(50 * time.Millisecond)
	e.drop()
	answer(3, nbdEIO, 0)
}

func TestParseRefuses(t *testing.T) {
	p := publish(t, 400)
	good, err := p.ix.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		"empty":         nil,
		"short":         good[:len(good)-1],
		"no such block": bytes.Replace(good, []byte(`"blocks":[0,`), []byte(`"blocks":[999,`), 1),
		"a path":        bytes.Replace(good, []byte(`"file":"hot-boot.zst"`), []byte(`"file":"../../boot"`), 1),
	} {
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// The handshake QEMU and macOS begin with, over a socket: an option we do not
// know, then "go", then a read.
func TestHandshake(t *testing.T) {
	p := publish(t, 400)
	d := p.open(t, filepath.Join(t.TempDir(), "img"))
	if _, err := d.put(0, p.data[:Block]); err != nil {
		t.Fatal(err)
	}
	mine, theirs := net.Pipe()
	go func() {
		e := &export{img: d}
		if err := e.handshake(theirs); err == nil {
			_ = e.serve(theirs)
		}
	}()
	be := binary.BigEndian
	read := func(n int) []byte {
		b := make([]byte, n)
		if _, err := io.ReadFull(mine, b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	send := func(b []byte) {
		if _, err := mine.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	option := func(n uint32, body string) {
		send(append(be.AppendUint32(be.AppendUint32([]byte("IHAVEOPT"), n), uint32(len(body))), body...))
	}
	if h := read(18); string(h[:16]) != "NBDMAGICIHAVEOPT" {
		t.Fatalf("%q", h)
	}
	send([]byte{0, 0, 0, 3})
	option(8, "") // structured replies, which it does not have
	if r := read(20); be.Uint32(r[12:]) != nbdRepUnknown {
		t.Fatalf("%x", r)
	}
	option(nbdOptGo, "\x00\x00\x00\x00\x00\x00")
	if r := read(20 + 12); be.Uint32(r[12:]) != nbdRepInfo || be.Uint64(r[22:]) != uint64(p.ix.Size) || be.Uint16(r[30:]) != nbdHasFlags|nbdReadOnly {
		t.Fatalf("%x", r)
	}
	read(20) // and its acknowledgement
	h := make([]byte, 28)
	be.PutUint32(h, nbdRequest)
	be.PutUint32(h[24:], 4096)
	send(h)
	if r := read(16 + 4096); be.Uint32(r[4:]) != 0 || !bytes.Equal(r[16:], p.data[:4096]) {
		t.Fatal("other bytes")
	}
}
