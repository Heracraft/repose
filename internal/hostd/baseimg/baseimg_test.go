package baseimg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/protobuf/proto"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/metrics"
	"github.com/heracraft/repose/internal/hostd/state"
)

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// server serves three files per version and counts, per path, the requests
// for more than its size. stallAt, when set for a path, makes the first of
// them send that many bytes and then hang.
type server struct {
	t       *testing.T
	mu      sync.Mutex
	files   map[string][]byte
	gets    sync.Map // path -> *atomic.Int64
	ranges  sync.Map // the Range asked for after a stall -> *atomic.Int64
	stallAt map[string]int
	stalled sync.Map // path -> bool
	hold    chan struct{}
	srv     *httptest.Server
}

func newServer(t *testing.T) *server {
	s := &server{t: t, files: map[string][]byte{}, stallAt: map[string]int{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *server) count(m *sync.Map, path string) *atomic.Int64 {
	v, _ := m.LoadOrStore(path, &atomic.Int64{})
	return v.(*atomic.Int64)
}

func (s *server) serve(w http.ResponseWriter, r *http.Request) {
	b, ok := s.file(r.URL.Path)
	rg := r.Header.Get("Range")
	if ok && rg == "bytes=0-0" { // how large the file is
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		return
	}
	s.count(&s.gets, r.URL.Path).Add(1)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if s.hold != nil {
		<-s.hold
	}
	if at, ok := s.stallAt[r.URL.Path]; ok {
		if _, done := s.stalled.LoadOrStore(r.URL.Path, true); !done {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(b)-1, len(b)))
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(b[:at])
			w.(http.Flusher).Flush()
			<-r.Context().Done() // the stall: nothing more until the client gives up
			return
		}
		s.count(&s.ranges, rg).Add(1)
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
}

func (s *server) file(path string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.files[path]
	return b, ok
}

// put serves b at path; nil takes the path away.
func (s *server) put(path string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b == nil {
		delete(s.files, path)
		return
	}
	s.files[path] = b
}

// publish puts version's three files on the server and returns its BaseImage.
func (s *server) publish(version string, rootfs []byte) *hostdv1.BaseImage {
	k := []byte("kernel " + version)
	i := []byte("initramfs " + version)
	s.put("/"+version+"/vmlinuz", k)
	s.put("/"+version+"/initramfs.img", i)
	s.put("/"+version+"/rootfs.erofs", rootfs)
	u := s.srv.URL + "/" + version
	return &hostdv1.BaseImage{Version: version, Url: u + "/rootfs.erofs", Sha256: sum(rootfs),
		KernelUrl: u + "/vmlinuz", KernelSha256: sum(k), InitramfsUrl: u + "/initramfs.img", InitramfsSha256: sum(i), KernelVersion: "6.8.0-generic"}
}

func newCache(t *testing.T) (*Cache, *state.DB, *metrics.M) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m := metrics.New()
	return &Cache{Dir: filepath.Join(t.TempDir(), "images"), Arch: "x86_64", Store: st, Metrics: m, StallWindow: 100 * time.Millisecond, RetryWait: 10 * time.Millisecond}, st, m
}

func spec(t *testing.T, b *hostdv1.BaseImage) Spec {
	t.Helper()
	s, err := FromProto(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFetchGood(t *testing.T) {
	srv := newServer(t)
	c, st, m := newCache(t)
	rootfs := bytes.Repeat([]byte("erofs"), 4096)
	b, err := c.Ensure(context.Background(), spec(t, srv.publish("2026.11.22.1", rootfs)))
	if err != nil {
		t.Fatal(err)
	}
	if b.Dir != filepath.Join(c.Dir, "2026.11.22.1-x86_64") {
		t.Fatalf("dir %s", b.Dir)
	}
	got, err := os.ReadFile(b.Rootfs)
	if err != nil || !bytes.Equal(got, rootfs) {
		t.Fatalf("rootfs %d bytes, err %v", len(got), err)
	}
	for _, p := range []string{b.Kernel, b.Initrd} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	// No temporary directory or part file is left beside the bundle.
	des, _ := os.ReadDir(c.Dir)
	if len(des) != 1 {
		t.Fatalf("images dir holds %d entries, want 1", len(des))
	}
	if !c.Has("2026.11.22.1") || c.Newest() != "2026.11.22.1" {
		t.Fatalf("has %v newest %q", c.Has("2026.11.22.1"), c.Newest())
	}
	r, err := st.GetBaseImage("2026.11.22.1-x86_64")
	if err != nil || r.Bytes == 0 {
		t.Fatalf("record %+v %v", r, err)
	}
	if v := testutil.ToFloat64(m.BaseImageVersions); v != 1 {
		t.Fatalf("versions gauge %v", v)
	}
	if v := testutil.ToFloat64(m.BaseImageBytes); v != float64(r.Bytes) {
		t.Fatalf("bytes gauge %v, record %d", v, r.Bytes)
	}
	// A second Ensure is served from the cache: no request.
	before := srv.count(&srv.gets, "/2026.11.22.1/rootfs.erofs").Load()
	if _, err := c.Ensure(context.Background(), spec(t, srv.publish("2026.11.22.1", rootfs))); err != nil {
		t.Fatal(err)
	}
	if after := srv.count(&srv.gets, "/2026.11.22.1/rootfs.erofs").Load(); after != before {
		t.Fatalf("cached bundle fetched again: %d -> %d", before, after)
	}
}

func TestChecksumMismatchRefusedAndRemoved(t *testing.T) {
	srv := newServer(t)
	c, st, m := newCache(t)
	bi := srv.publish("v-bad", []byte("the real rootfs"))
	bi.Sha256 = sum([]byte("another rootfs"))
	_, err := c.Ensure(context.Background(), spec(t, bi))
	if err == nil || !IsChecksum(err) {
		t.Fatalf("err %v, want a checksum mismatch", err)
	}
	if c.Has("v-bad") {
		t.Fatal("a bundle with a wrong file is in the cache")
	}
	des, _ := os.ReadDir(c.Dir)
	for _, d := range des {
		t.Errorf("left behind: %s", d.Name())
	}
	if _, err := st.GetBaseImage("v-bad-x86_64"); err == nil {
		t.Fatal("a record was written for a refused bundle")
	}
	if v := testutil.ToFloat64(m.BaseImageFetchErrors.WithLabelValues("checksum")); v != 1 {
		t.Fatalf("checksum errors %v", v)
	}
	// Once more and no further.
	if n := srv.n("/v-bad/rootfs.erofs"); n != 2 {
		t.Fatalf("rootfs fetched %d times", n)
	}
	// A warm-up leaves a file that was wrong twice alone.
	if err := c.Prefetch(context.Background(), spec(t, bi)); !IsChecksum(err) || srv.n("/v-bad/rootfs.erofs") != 2 {
		t.Fatalf("warm-up: %v after %d downloads", err, srv.n("/v-bad/rootfs.erofs"))
	}
}

func TestStallResumesWithRange(t *testing.T) {
	srv := newServer(t)
	c, _, m := newCache(t)
	rootfs := bytes.Repeat([]byte("0123456789"), 10000)
	bi := srv.publish("v-stall", rootfs)
	srv.stallAt["/v-stall/rootfs.erofs"] = 30000
	b, err := c.Ensure(context.Background(), spec(t, bi))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(b.Rootfs)
	if !bytes.Equal(got, rootfs) {
		t.Fatalf("rootfs is %d bytes, want %d", len(got), len(rootfs))
	}
	if n := srv.count(&srv.ranges, "bytes=30000-99999").Load(); n != 1 {
		t.Fatalf("%d requests for what the stall left, want 1", n)
	}
	if v := testutil.ToFloat64(m.BaseImageFetchErrors.WithLabelValues("stall")); v != 0 {
		// A stall that the retry recovers from is not a failed fetch.
		t.Fatalf("stall errors %v", v)
	}
}

func TestConcurrentRequestsFetchOnce(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	srv.hold = make(chan struct{})
	bi := srv.publish("v-once", []byte("rootfs"))
	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = c.Ensure(context.Background(), spec(t, bi))
		}(i)
	}
	// Every caller is in Ensure before the server answers anything.
	deadline := time.Now().Add(2 * time.Second)
	for srv.count(&srv.gets, "/v-once/vmlinuz").Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !c.Fetching("v-once") {
		t.Fatal("no fetch in flight")
	}
	time.Sleep(50 * time.Millisecond)
	close(srv.hold)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	for _, f := range []string{"vmlinuz", "initramfs.img", "rootfs.erofs"} {
		if n := srv.count(&srv.gets, "/v-once/"+f).Load(); n != 1 {
			t.Fatalf("%s fetched %d times", f, n)
		}
	}
}

func TestGCKeepsReferencedAndNewest(t *testing.T) {
	srv := newServer(t)
	c, st, m := newCache(t)
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }
	refs := map[string]bool{}
	c.Refs = func() (map[string]bool, error) { return refs, nil }
	for i, v := range []string{"v1", "v2", "v3", "v4"} {
		now = now.Add(time.Duration(i+1) * time.Minute)
		if _, err := c.Ensure(context.Background(), spec(t, srv.publish(v, []byte("rootfs "+v)))); err != nil {
			t.Fatal(err)
		}
	}
	refs["v2"] = true // a stopped guest names v2
	// The first GC only marks v1 and v3 unreferenced.
	if gone, err := c.GC(context.Background()); err != nil || len(gone) != 0 {
		t.Fatalf("first gc removed %v, %v", gone, err)
	}
	now = now.Add(GCAfter - time.Minute)
	if gone, _ := c.GC(context.Background()); len(gone) != 0 {
		t.Fatalf("gc before the window removed %v", gone)
	}
	// v3 is named again before its day is up, and its mark is cleared.
	refs["v3"] = true
	if gone, _ := c.GC(context.Background()); len(gone) != 0 {
		t.Fatalf("gc removed %v", gone)
	}
	delete(refs, "v3")
	now = now.Add(2 * time.Minute)
	gone, err := c.GC(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(gone, ",") != "v1" {
		t.Fatalf("removed %v, want only v1 (v2 referenced, v4 newest, v3 re-marked)", gone)
	}
	if c.Has("v1") || !c.Has("v2") || !c.Has("v3") || !c.Has("v4") {
		t.Fatalf("has v1 %v v2 %v v3 %v v4 %v", c.Has("v1"), c.Has("v2"), c.Has("v3"), c.Has("v4"))
	}
	if _, err := st.GetBaseImage("v1-x86_64"); err == nil {
		t.Fatal("v1's record outlived its directory")
	}
	now = now.Add(GCAfter)
	gone, _ = c.GC(context.Background())
	if strings.Join(gone, ",") != "v3" {
		t.Fatalf("removed %v, want v3", gone)
	}
	// The newest is never removed, even with no guest naming it.
	if !c.Has("v4") || c.Newest() != "v4" {
		t.Fatal("the newest bundle went")
	}
	if v := testutil.ToFloat64(m.BaseImageVersions); v != 2 {
		t.Fatalf("versions gauge %v, want 2", v)
	}
}

func TestGCRefusesWithoutReferences(t *testing.T) {
	c, _, _ := newCache(t)
	c.Refs = func() (map[string]bool, error) { return nil, fmt.Errorf("bbolt closed") }
	if _, err := c.GC(context.Background()); err == nil {
		t.Fatal("gc ran without knowing which bundles guests name")
	}
}

func TestFromProtoRefuses(t *testing.T) {
	good := &hostdv1.BaseImage{Version: "2026.11.22.1", Url: "https://x/r", Sha256: strings.Repeat("a", 64),
		KernelUrl: "https://x/k", KernelSha256: strings.Repeat("b", 64), InitramfsUrl: "https://x/i", InitramfsSha256: strings.Repeat("c", 64)}
	if _, err := FromProto(good); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(b *hostdv1.BaseImage){
		"nil-ish version": func(b *hostdv1.BaseImage) { b.Version = "" },
		"traversal":       func(b *hostdv1.BaseImage) { b.Version = "../etc" },
		"dotdot":          func(b *hostdv1.BaseImage) { b.Version = ".." },
		"no kernel url":   func(b *hostdv1.BaseImage) { b.KernelUrl = "" },
		"short sha":       func(b *hostdv1.BaseImage) { b.InitramfsSha256 = "abc" },
		"ftp":             func(b *hostdv1.BaseImage) { b.Url = "ftp://x/r" },
	} {
		b := proto.Clone(good).(*hostdv1.BaseImage)
		mut(b)
		if _, err := FromProto(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := FromProto(nil); err == nil {
		t.Error("nil accepted")
	}
}

// publishSplit is publish with rootfs.erofs served only as parts of at
// most size bytes, <url>.part0, .part1, ... (DECISIONS I-1504); skip
// leaves that part out.
func (s *server) publishSplit(version string, rootfs []byte, size int, skip int) *hostdv1.BaseImage {
	bi := s.publish(version, rootfs)
	s.put("/"+version+"/rootfs.erofs", nil)
	for i := 0; i*size < len(rootfs); i++ {
		if i == skip {
			continue
		}
		end := min((i+1)*size, len(rootfs))
		s.put(fmt.Sprintf("/%s/rootfs.erofs.part%d", version, i), rootfs[i*size:end])
	}
	return bi
}

func (s *server) n(path string) int64 { return s.count(&s.gets, path).Load() }

// A file published whole is fetched whole: no part is asked for.
func TestWholeFileNeedsNoParts(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	if _, err := c.Ensure(context.Background(), spec(t, srv.publish("v-whole", []byte("whole rootfs")))); err != nil {
		t.Fatal(err)
	}
	if srv.n("/v-whole/rootfs.erofs") != 1 || srv.n("/v-whole/rootfs.erofs.part0") != 0 {
		t.Fatalf("whole %d, part0 %d", srv.n("/v-whole/rootfs.erofs"), srv.n("/v-whole/rootfs.erofs.part0"))
	}
}

// A file published as parts: the whole-file URL's 404 is one request,
// each part is fetched once, the first missing part ends the file, and
// the whole file's digest is the one checked.
func TestFetchParts(t *testing.T) {
	srv := newServer(t)
	c, _, m := newCache(t)
	rootfs := bytes.Repeat([]byte("abcdefghij"), 2500) // 25000 bytes, three parts
	bi := srv.publishSplit("v-parts", rootfs, 10000, -1)
	b, err := c.Ensure(context.Background(), spec(t, bi))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(b.Rootfs)
	if !bytes.Equal(got, rootfs) {
		t.Fatalf("rootfs %d bytes, want %d", len(got), len(rootfs))
	}
	for path, want := range map[string]int64{
		"/v-parts/rootfs.erofs": 1, "/v-parts/rootfs.erofs.part0": 1, "/v-parts/rootfs.erofs.part1": 1,
		"/v-parts/rootfs.erofs.part2": 1, "/v-parts/vmlinuz.part0": 0,
	} {
		if n := srv.n(path); n != want {
			t.Errorf("%s asked %d times, want %d", path, n, want)
		}
	}
	des, _ := os.ReadDir(b.Dir)
	if len(des) != 3 {
		t.Fatalf("bundle dir holds %d entries (a part or sidecar left?)", len(des))
	}
	if v := testutil.ToFloat64(m.BaseImageFetchErrors.WithLabelValues("status")); v != 0 {
		t.Fatalf("the 404 probe counted as a fetch error: %v", v)
	}
}

// A part missing in the middle ends the file early: its digest differs,
// the bundle is refused and nothing of it is kept.
func TestFetchPartsMissingMiddle(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	rootfs := bytes.Repeat([]byte("0123456789"), 2500)
	bi := srv.publishSplit("v-gap", rootfs, 10000, 1)
	_, err := c.Ensure(context.Background(), spec(t, bi))
	if !IsChecksum(err) {
		t.Fatalf("err %v, want a checksum mismatch", err)
	}
	if c.Has("v-gap") {
		t.Fatal("cached")
	}
	des, _ := os.ReadDir(c.Dir)
	for _, d := range des {
		t.Errorf("left behind: %s", d.Name())
	}
	if srv.n("/v-gap/rootfs.erofs.part2") != 0 {
		t.Fatal("fetched past the missing part")
	}
}

// A stall in the middle of a part continues that part with Range.
func TestFetchPartsStallResumes(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	rootfs := bytes.Repeat([]byte("klmnopqrst"), 2500)
	bi := srv.publishSplit("v-pstall", rootfs, 10000, -1)
	srv.stallAt["/v-pstall/rootfs.erofs.part1"] = 4000
	b, err := c.Ensure(context.Background(), spec(t, bi))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(b.Rootfs)
	if !bytes.Equal(got, rootfs) {
		t.Fatalf("rootfs %d bytes, want %d", len(got), len(rootfs))
	}
	if n := srv.count(&srv.ranges, "bytes=4000-9999").Load(); n != 1 {
		t.Fatalf("%d requests for what part1's stall left, want 1", n)
	}
	if srv.n("/v-pstall/rootfs.erofs.part0") != 1 {
		t.Fatal("part0 fetched again after part1's stall")
	}
}

// A fetch an older hostd was cut off in goes on from its file.
func TestFetchPartsContinueAfterRestart(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	rootfs := bytes.Repeat([]byte("uvwxyz0123"), 2500)
	bi := srv.publishSplit("v-again", rootfs, 10000, -1)
	tmp := filepath.Join(c.Dir, ".tmp-v-again-x86_64") // the older hostd's
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmp, RootfsFile)
	if err := os.WriteFile(dest+".part", rootfs[:10000], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest+".parts", []byte("1 10000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := c.Ensure(context.Background(), spec(t, bi))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(b.Rootfs)
	if !bytes.Equal(got, rootfs) {
		t.Fatal("rootfs differs")
	}
	if srv.n("/v-again/rootfs.erofs.part0") != 0 || srv.n("/v-again/rootfs.erofs.part1") != 1 {
		t.Fatalf("part0 %d part1 %d", srv.n("/v-again/rootfs.erofs.part0"), srv.n("/v-again/rootfs.erofs.part1"))
	}
	if des, _ := os.ReadDir(b.Dir); len(des) != 3 {
		t.Fatalf("bundle dir holds %d entries (the older hostd's files left?)", len(des))
	}
}

// A split bundle on the host's own disk: a missing file:// path is the
// 404 that sends the fetch to the parts.
func TestFetchPartsFromDisk(t *testing.T) {
	c, _, _ := newCache(t)
	dir := t.TempDir()
	rootfs := bytes.Repeat([]byte("disk-parts"), 3000)
	for i := 0; i*12000 < len(rootfs); i++ {
		end := min((i+1)*12000, len(rootfs))
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("rootfs.erofs.part%d", i)), rootfs[i*12000:end], 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k, i := []byte("k"), []byte("i")
	_ = os.WriteFile(filepath.Join(dir, "vmlinuz"), k, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "initramfs.img"), i, 0o644)
	bi := &hostdv1.BaseImage{Version: "v-disk", Url: "file://" + dir + "/rootfs.erofs", Sha256: sum(rootfs),
		KernelUrl: "file://" + dir + "/vmlinuz", KernelSha256: sum(k), InitramfsUrl: "file://" + dir + "/initramfs.img", InitramfsSha256: sum(i)}
	b, err := c.Ensure(context.Background(), spec(t, bi))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(b.Rootfs); !bytes.Equal(got, rootfs) {
		t.Fatal("rootfs differs")
	}
}

// A run's base comes before the warm-up of another, which goes on after it.
func TestARunComesBeforeAnotherWarmUp(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	c.StallWindow = 0
	next := spec(t, srv.publish("next", bytes.Repeat([]byte("n"), 200000)))
	now := spec(t, srv.publish("now", bytes.Repeat([]byte("w"), 100000)))
	srv.stallAt["/next/rootfs.erofs"] = 50000 // hangs until its request ends
	srv.stallAt["/now/rootfs.erofs"] = 10
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	c.Life = life
	warm := make(chan error, 1)
	go func() { warm <- c.Prefetch(context.Background(), next) }()
	for srv.n("/next/rootfs.erofs") == 0 {
		time.Sleep(time.Millisecond)
	}
	// While a run waits for something slow, the warm-up asks for nothing.
	run := make(chan error, 1)
	rctx, stop := context.WithCancel(context.Background())
	go func() { _, err := c.Ensure(rctx, now); run <- err }()
	for srv.n("/now/rootfs.erofs") == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := srv.n("/next/rootfs.erofs"); n != 1 {
		t.Fatalf("the warm-up made %d requests while a run waited", n)
	}
	// The run goes away: the warm-up has the line again, from where it was.
	stop()
	if err := <-run; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-warm; err != nil {
		t.Fatal(err)
	}
	if n := srv.count(&srv.ranges, "bytes=50000-199999").Load(); n != 1 {
		t.Fatal("the warm-up did not go on from what it had")
	}
}

// A run that waits for a warm-up is not failed by the warm-up's failure.
func TestARunTriesItselfWhenTheWarmUpFails(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	bi := srv.publish("v", []byte("the rootfs"))
	good, _ := srv.file("/v/rootfs.erofs")
	srv.put("/v/rootfs.erofs", []byte("the rootfs?"))
	srv.hold = make(chan struct{})
	warm := make(chan error, 1)
	go func() { warm <- c.Prefetch(context.Background(), spec(t, bi)) }()
	for !c.Fetching("v") {
		time.Sleep(time.Millisecond)
	}
	run := make(chan error, 1)
	go func() { _, err := c.Ensure(context.Background(), spec(t, bi)); run <- err }()
	time.Sleep(20 * time.Millisecond)
	close(srv.hold)
	if err := <-warm; !IsChecksum(err) {
		t.Fatalf("warm-up: %v", err)
	}
	if err := <-run; !IsChecksum(err) || srv.n("/v/rootfs.erofs") != 4 {
		t.Fatalf("run: %v after %d downloads, want its own two", err, srv.n("/v/rootfs.erofs"))
	}
	srv.put("/v/rootfs.erofs", good)
	if _, err := c.Ensure(context.Background(), spec(t, bi)); err != nil {
		t.Fatalf("after the source was put right: %v", err)
	}
}

func TestAWarmUpIsTriedAgainAndGivesWayToANewerBase(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	c.WarmWait = 10 * time.Millisecond
	old := spec(t, srv.publish("old", []byte("old rootfs")))
	late, _ := srv.file("/old/vmlinuz")
	srv.put("/old/vmlinuz", nil)
	first := make(chan error, 1)
	go func() { first <- c.Prefetch(context.Background(), old) }()
	for srv.n("/old/vmlinuz") < 3 {
		time.Sleep(time.Millisecond)
	}
	if err := c.Prefetch(context.Background(), spec(t, srv.publish("new", []byte("new rootfs")))); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err == nil {
		t.Fatal("the older base's warm-up did not end")
	}
	srv.put("/old/vmlinuz", late)
	if err := c.Prefetch(context.Background(), old); err != nil || !c.Has("old") {
		t.Fatal(err)
	}
}

// What the api names decides, whatever put the bundle there.
func TestABundleWithOtherDigestsIsFetchedAgain(t *testing.T) {
	srv := newServer(t)
	c, st, _ := newCache(t)
	refs := map[string]bool{}
	c.Refs = func() (map[string]bool, error) { return refs, nil }
	if _, err := c.Ensure(context.Background(), spec(t, srv.publish("v", []byte("one")))); err != nil {
		t.Fatal(err)
	}
	b, err := c.Ensure(context.Background(), spec(t, srv.publish("v", []byte("two"))))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(b.Rootfs); string(got) != "two" {
		t.Fatalf("the cache kept %q", got)
	}
	// A machine's disk is not pulled from under it.
	refs["v"] = true
	if _, err := c.Ensure(context.Background(), spec(t, srv.publish("v", []byte("six")))); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(b.Rootfs); string(got) != "two" {
		t.Fatalf("a machine's base became %q", got)
	}
	// A record from before digests: a warm-up reads the bundle through.
	delete(refs, "v")
	r, _ := st.GetBaseImage("v-x86_64")
	r.Digests = ""
	_ = st.PutBaseImage(r)
	if err := c.Prefetch(context.Background(), spec(t, srv.publish("v", []byte("six")))); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(b.Rootfs); string(got) != "six" {
		t.Fatalf("an unchecked bundle was kept: %q", got)
	}
}

func TestNoWarmUpFillsTheDisk(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	c.WarmWait = time.Hour
	free := uint64(5 << 30)
	c.Free = func() (uint64, error) { return free, nil }
	if err := c.Prefetch(context.Background(), spec(t, srv.publish("first", []byte("r")))); err != nil {
		t.Fatalf("the first base, 5 GB free: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	later := spec(t, srv.publish("later", []byte("r")))
	if err := c.Prefetch(ctx, later); err == nil || c.Has("later") {
		t.Fatal("a later base was fetched with 5 GB free")
	}
	if _, err := c.Ensure(context.Background(), later); err != nil {
		t.Fatalf("a run that needs it: %v", err)
	}
	// An x86 host keeps its images on a 16 GB volume of their own.
	c.Alone = func() bool { return true }
	if err := c.Prefetch(context.Background(), spec(t, srv.publish("own", []byte("r")))); err != nil {
		t.Fatalf("a later base on a volume of its own, 5 GB free: %v", err)
	}
	c.Alone = nil
	free = 1 << 20
	var re *RoomError
	if _, err := c.Ensure(context.Background(), spec(t, srv.publish("full", []byte("r")))); !errors.As(err, &re) {
		t.Fatalf("a full disk: %v", err)
	}
}

// A Mac that slept between two tries would go on only when it wakes; one
// whose line stays dead is let go after half an hour.
func TestTheFirstBaseHoldsAMacAwakeBetweenTries(t *testing.T) {
	srv := newServer(t)
	c, _, _ := newCache(t)
	c.WarmWait = time.Hour
	bi := srv.publish("v", []byte("the rootfs"))
	k, _ := srv.file("/v/vmlinuz")
	srv.put("/v/vmlinuz", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan struct{})
	go func() { _ = c.Prefetch(ctx, spec(t, bi)); close(ended) }()
	for srv.n("/v/vmlinuz") == 0 || c.Fetching("v") {
		time.Sleep(time.Millisecond)
	}
	if !c.FetchingFirst() {
		t.Fatal("between two tries the Mac may sleep")
	}
	c.heard.Store(time.Now().Add(-awakeFor - time.Minute).Unix())
	if c.FetchingFirst() {
		t.Fatal("a dead line holds the Mac awake for ever")
	}
	cancel()
	<-ended
	srv.put("/v/vmlinuz", k)
	if _, err := c.Ensure(context.Background(), spec(t, bi)); err != nil {
		t.Fatal(err)
	}
	if c.FetchingFirst() {
		t.Fatal("a host with a base is held awake")
	}
}
