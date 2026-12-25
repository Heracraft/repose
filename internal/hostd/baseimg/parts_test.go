package baseimg

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/hostd/basedisk"
)

type fakeParts struct {
	mu     sync.Mutex
	st     basedisk.Status
	starts int
	last   basedisk.Config
	forgot int
	hung   bool
	killed int
}

func (f *fakeParts) Kill(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed++
	f.hung = false
	return nil
}

func (f *fakeParts) Start(_ context.Context, dir string, cfg basedisk.Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.last = cfg
	return os.MkdirAll(dir, 0o755)
}
func (f *fakeParts) Resume(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts > 0 && f.st.Phase == basedisk.Arriving, nil
}
func (f *fakeParts) Status(context.Context, string) (basedisk.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hung {
		return basedisk.Status{}, context.DeadlineExceeded
	}
	return f.st, nil
}
func (f *fakeParts) HasDisks(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st.Disks > 0
}
func (f *fakeParts) Forget(_ context.Context, dir string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot++
	_ = os.WriteFile(filepath.Join(dir, "a machine's"), nil, 0o600)
}
func (f *fakeParts) set(st basedisk.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.st = st
}

func partsSpec(t *testing.T, srv *server, version string) Spec {
	b := srv.publish(version, bytes.Repeat([]byte("erofs"), 4096))
	b.BlocksUrl, b.BlocksSha256 = srv.srv.URL+"/"+version+"/"+basedisk.IndexFile, sum([]byte("x"))
	return spec(t, b)
}

// A run on a host without a base goes on when a machine can start, and the
// fetch goes on behind it until the image is whole and recorded.
func TestARunGoesOnWhenAMachineCanStart(t *testing.T) {
	c, _, _ := newCache(t)
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Arriving, BootDone: 10, BootAll: 100, BootIn: 2 * time.Minute}}
	c.Parts = f
	s := partsSpec(t, newServer(t), "2026.12.24.1")
	got := make(chan Bundle, 1)
	go func() {
		b, err := c.Ensure(t.Context(), s)
		if err != nil {
			t.Error(err)
		}
		got <- b
	}()
	select {
	case <-got:
		t.Fatal("a run went on a minute before its machine could boot")
	case <-time.After(500 * time.Millisecond):
	}
	if done, total, ok := c.Progress(s.Version); !ok || done != 10 || total != 100 {
		t.Errorf("progress %d of %d, %v", done, total, ok)
	}
	f.set(basedisk.Status{Phase: basedisk.Arriving, BootDone: 90, BootAll: 100, BootIn: time.Second})
	if b := <-got; !b.Arriving || b.Kernel == "" {
		t.Errorf("%+v", b)
	}
	if !c.Arriving(s.Version) || c.Has(s.Version) {
		t.Error("the image does not read as arriving")
	}
	f.set(basedisk.Status{Phase: basedisk.Arriving, BootDone: 100, BootAll: 100, Done: 300, All: 1000})
	time.Sleep(3 * partsPoll)
	if done, total, ok := c.Progress(s.Version); !ok || done != 300 || total != 1000 {
		t.Errorf("progress of the rest %d of %d, %v", done, total, ok)
	}
	for _, n := range []string{KernelFile, InitrdFile, RootfsFile} {
		if err := os.WriteFile(filepath.Join(c.BundleDir(s.Version), n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Whole(t.Context(), s.Version); err != nil {
		t.Fatal(err)
	}
	if b, err := c.Ensure(t.Context(), s); err != nil || b.Arriving || c.Newest() != s.Version {
		t.Errorf("%+v %v newest %q", b, err, c.Newest())
	}
}

// An image that cannot come in parts comes whole.
func TestPartsThatFailFallBack(t *testing.T) {
	c, _, _ := newCache(t)
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Failed, Reason: "status"}}
	c.Parts = f
	b, err := c.Ensure(t.Context(), partsSpec(t, newServer(t), "2026.12.24.1"))
	if err != nil || b.Arriving || !c.Has("2026.12.24.1") || f.forgot != 1 {
		t.Fatalf("%+v %v, forgot %d", b, err, f.forgot)
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "a machine's")); err != nil {
		t.Error("what a running server keeps beside the image is gone")
	}
	// The next base is no first one, so a run waits for it as before.
	if _, err := c.Ensure(t.Context(), partsSpec(t, newServer(t), "2026.12.25.1")); err != nil || f.starts != 1 {
		t.Fatalf("%v, %d starts", err, f.starts)
	}
}

// A line that brings nothing ends the run's wait and not the fetch.
func TestARunGivesUpOnAQuietLine(t *testing.T) {
	c, _, _ := newCache(t)
	c.Parts = &fakeParts{st: basedisk.Status{Phase: basedisk.Starting, Quiet: 2 * time.Minute}}
	_, err := c.Ensure(t.Context(), partsSpec(t, newServer(t), "2026.12.24.1"))
	var stall *basefetch.StallError
	if !errors.As(err, &stall) {
		t.Fatalf("%v", err)
	}
	if !c.Fetching("2026.12.24.1") {
		t.Error("the fetch ended with the run")
	}
}

// The public api named this version before the host had joined, and the api
// names other files for it: no machine starts on the public ones, however far
// they are.
func TestNoMachineOnWhatOnlyThePublicAnswerNamed(t *testing.T) {
	c, _, _ := newCache(t)
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Arriving}}
	c.Parts = f
	srv := newServer(t)
	public := partsSpec(t, srv, "2026.12.24.1")
	go func() { _ = c.Prefetch(t.Context(), public) }()
	for !c.Fetching(public.Version) {
		time.Sleep(time.Millisecond)
	}
	named := public
	named.Blocks.SHA256 = sum([]byte("the api's list"))
	b, err := c.Ensure(t.Context(), named)
	if err != nil || !b.Arriving {
		t.Fatalf("%+v %v", b, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last.Blocks.SHA256 != named.Blocks.SHA256 || f.starts != 2 {
		t.Fatalf("%d starts, the last of list %s", f.starts, f.last.Blocks.SHA256)
	}
}

// A server that gives no answer is killed, which starts it again.
func TestAServerThatHangsIsKilled(t *testing.T) {
	c, _, _ := newCache(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	c.Life, c.PartsTend = ctx, 10*time.Millisecond
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Arriving, BootDone: 1, BootAll: 1}}
	c.Parts = f
	if _, err := c.Ensure(ctx, partsSpec(t, newServer(t), "2026.12.24.1")); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.hung = true
	f.mu.Unlock()
	for range 100 {
		time.Sleep(20 * time.Millisecond)
		f.mu.Lock()
		n, hung := f.killed, f.hung
		f.mu.Unlock()
		if n > 0 && !hung {
			return
		}
	}
	t.Fatal("it was not")
}

// A host may want no machine on part of an image, and gets all of it first.
func TestPartsOff(t *testing.T) {
	c, _, _ := newCache(t)
	f := &fakeParts{}
	c.Parts, c.PartsOff = f, func() bool { return true }
	if b, err := c.Ensure(t.Context(), partsSpec(t, newServer(t), "2026.12.24.1")); err != nil || b.Arriving || f.starts != 0 {
		t.Fatalf("%+v %v, %d servers", b, err, f.starts)
	}
}

// Turning base_in_parts off while a warm-up fetches in parts replaces that
// warm-up with the plain download at once.
func TestPrefetchWithoutBlockListReplacesParts(t *testing.T) {
	c, _, _ := newCache(t)
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Arriving, BootDone: 1, BootAll: 100, BootIn: time.Minute}}
	c.Parts = f
	withParts := partsSpec(t, newServer(t), "2026.12.24.1")
	firstDone := make(chan error, 1)
	go func() { firstDone <- c.Prefetch(t.Context(), withParts) }()
	for !c.Fetching(withParts.Version) {
		time.Sleep(time.Millisecond)
	}
	whole := withParts
	whole.Blocks = Source{}
	if err := c.Prefetch(t.Context(), whole); err != nil {
		t.Fatal(err)
	}
	if !c.Has(whole.Version) || f.forgot != 1 {
		t.Fatalf("has=%v forgot=%d", c.Has(whole.Version), f.forgot)
	}
	if err := <-firstDone; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// A hotel or proxy page answering HTML while a machine still reads from a
// failed server does not blacklist the base for good: Prefetch retries until
// the right image lands.
func TestWarmUpRetriesAfterWrongPageWhileServingMachine(t *testing.T) {
	c, _, _ := newCache(t)
	c.WarmWait = 20 * time.Millisecond
	srv := newServer(t)
	s := partsSpec(t, srv, "2026.12.24.1")
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Failed, Reason: "status", Disks: 1}}
	c.Parts = f
	var bad atomic.Bool
	bad.Store(true)
	orig := srv.srv.Config.Handler
	srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bad.Load() && strings.HasSuffix(r.URL.Path, "/rootfs.erofs") {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>portal</html>"))
			return
		}
		orig.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() { done <- c.Prefetch(t.Context(), s) }()
	time.Sleep(150 * time.Millisecond)
	bad.Store(false)
	if err := <-done; err != nil || !c.Has(s.Version) {
		t.Fatalf("prefetch=%v has=%v", err, c.Has(s.Version))
	}
}

// A brief Status error (server restart or hang) at the exact moment plain
// fallback hits a 2nd HTML mismatch does not poison c.refused while a machine
// still reads from the failed server.
func TestServingFlapDuringHTMLFallbackDoesNotPoisonRefused(t *testing.T) {
	c, _, _ := newCache(t)
	c.WarmWait = 20 * time.Millisecond
	srv := newServer(t)
	s := partsSpec(t, srv, "2026.12.24.1")
	f := &fakeParts{st: basedisk.Status{Phase: basedisk.Failed, Reason: "status", Disks: 1}}
	c.Parts = f

	var bad atomic.Bool
	var htmlHits atomic.Int32
	bad.Store(true)
	orig := srv.srv.Config.Handler
	srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bad.Load() && strings.HasSuffix(r.URL.Path, "/rootfs.erofs") {
			if htmlHits.Add(1) >= 3 {
				f.mu.Lock()
				f.hung = true
				f.mu.Unlock()
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>portal</html>"))
			return
		}
		orig.ServeHTTP(w, r)
	})

	done := make(chan error, 1)
	go func() { done <- c.Prefetch(t.Context(), s) }()

	for start := time.Now(); htmlHits.Load() < 3 && time.Since(start) < 5*time.Second; {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	f.hung = false
	f.mu.Unlock()
	bad.Store(false)

	select {
	case err := <-done:
		c.mu.Lock()
		refused := c.refused[s.digests()]
		c.mu.Unlock()
		if err != nil || !c.Has(s.Version) || refused {
			t.Fatalf("prefetch=%v has=%v refused=%v", err, c.Has(s.Version), refused)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("prefetch timed out")
	}
}
