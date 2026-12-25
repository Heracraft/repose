package basedisk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/basefetch"
)

// What a server keeps beside the image. All of it goes when the image is
// whole.
const (
	// ConfigFile is the server's config beside the image.
	ConfigFile = "server.json"
	configFile = ConfigFile
	exeFile    = "server"
	sockFile   = "server.sock"
	lockFile   = "server.lock"
	disksFile  = "disks.json"
	failedFile = "server.failed"
	// PartialFile is the image while it arrives. It has another name than
	// the whole one, so no hostd takes the directory for a whole bundle.
	PartialFile = "rootfs.erofs.partial"
)

// Config says which base a server fetches.
type Config struct {
	Version string           `json:"version"`
	Kernel  basefetch.Source `json:"kernel"`
	Initrd  basefetch.Source `json:"initrd"`
	Rootfs  basefetch.Source `json:"rootfs"`
	Blocks  basefetch.Source `json:"blocks"`
	// Files are the names the kernel, the initramfs and the image get.
	Files [3]string `json:"files"`
	// StateDir is hostd's, where a seed is named (basefetch.OpenSeed).
	StateDir string `json:"state_dir,omitempty"`
}

// The phases of a server.
const (
	Starting = "starting" // the kernel and the list are not here yet
	Arriving = "arriving" // a machine may have its disk
	Whole    = "whole"
	Failed   = "failed" // the image has to come another way
)

// Status is how far a server is, in bytes.
type Status struct {
	Phase    string `json:"phase"`
	Reason   string `json:"reason,omitempty"`
	BootDone int64  `json:"boot_done"`
	BootAll  int64  `json:"boot_all"`
	Done     int64  `json:"done"`
	All      int64  `json:"all"`
	// PerSecond is what came in over the last seconds, and Quiet how long
	// ago the last byte did.
	PerSecond int64 `json:"per_second"`
	// BootIn is about how long until everything a boot reads is here;
	// negative while there is no telling.
	BootIn time.Duration `json:"boot_in"`

	Quiet    time.Duration `json:"quiet"`
	Disks    int           `json:"disks"`
	Waits    int           `json:"waits"`
	WaitedMS int64         `json:"waited_ms"`
}

// Disk is a machine's root: the path its hypervisor opens and the device a
// device policy names. Whole says the image is all here and needs neither.
type Disk struct {
	Path  string `json:"path"`
	Dev   string `json:"dev"`
	Whole bool   `json:"whole"`
}

type attachRequest struct {
	Guest string `json:"guest"`
	Dir   string `json:"dir"`
	UID   int    `json:"uid"`
	GID   int    `json:"gid"`
}

type server struct {
	dir   string
	cfg   Config
	log   *slog.Logger
	disks *disks

	mu       sync.Mutex
	phase    string
	reason   string
	img      *image
	files    []*os.File    // image handles kept open until no machine reads them
	opened   chan struct{} // closed when a machine may have its disk, or fetching ends
	openOnce sync.Once
	ours     atomic.Bool // this process gives the image its name

	meter meter
}

// meter is the line's speed over the last few seconds.
type meter struct {
	mu    sync.Mutex
	last  time.Time
	total int64
	marks []mark
}

type mark struct {
	at    time.Time
	total int64
}

const meterWindow = 5 * time.Second

func (m *meter) add(n int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.last = now
	m.total += n
	if k := len(m.marks); k == 0 || now.Sub(m.marks[k-1].at) > 200*time.Millisecond {
		m.marks = append(m.marks, mark{now, m.total})
	}
	for len(m.marks) > 2 && now.Sub(m.marks[1].at) > meterWindow {
		m.marks = m.marks[1:]
	}
}

func (m *meter) read() (perSecond int64, quiet time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last.IsZero() || len(m.marks) == 0 {
		return 0, 0
	}
	if d := time.Since(m.marks[0].at); d > 500*time.Millisecond {
		perSecond = int64(float64(m.total-m.marks[0].total) / d.Seconds())
	}
	return perSecond, time.Since(m.last)
}

// errSource is a list, kernel or image that is not what the api named, or is
// not there: no waiting mends it.
type errSource struct{ err error }

func (e *errSource) Error() string { return e.err.Error() }
func (e *errSource) Unwrap() error { return e.err }

// Serve is `hostd base-disk DIR`: it fetches the image DIR's config names,
// gives machines their disks meanwhile and returns when the image is whole
// and no machine depends on it.
func Serve(ctx context.Context, dir string, log *slog.Logger) error {
	raw, err := os.ReadFile(filepath.Join(dir, configFile))
	if err != nil {
		return err
	}
	s := &server{dir: dir, log: log, phase: Starting, opened: make(chan struct{})}
	if err := json.Unmarshal(raw, &s.cfg); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }() // the lock goes with it
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("another server has this image: %w", err)
	}
	s.meter.add(0)
	s.disks = newDisks(dir, log)
	sock := filepath.Join(dir, sockFile)
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		return err
	}
	hs := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = hs.Serve(l) }()
	defer func() {
		_ = hs.Close() // whoever asks now looks at the directory
		s.closeFiles()
	}()
	go s.disks.reap(ctx)
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go s.watch(rctx, cancel)
	err = s.run(rctx)
	var bad *errSource
	switch {
	case ctx.Err() != nil:
		s.disks.leave()
		return err
	case errors.Is(err, errWhole) || errors.Is(context.Cause(rctx), errWhole):
		return s.whole(ctx)
	case errors.As(err, &bad):
		// hostd fetches the image the plain way.
		s.set(Failed, basefetch.Reason(err))
		s.open()
		s.mu.Lock()
		img := s.img
		s.mu.Unlock()
		if img != nil {
			img.abort(ErrFailed)
		}
		log.Error("the image cannot come in parts", "event", "base_disk", "reason", basefetch.Reason(err))
		_ = os.WriteFile(filepath.Join(dir, failedFile), []byte(basefetch.Reason(err)), 0o600)
		// A machine that has a disk of ours reads what is here until hostd has
		// the whole image, and then that.
		for s.disks.count() > 0 && ctx.Err() == nil {
			if s.there() {
				return s.whole(ctx)
			}
			select {
			case <-ctx.Done():
			case <-time.After(watchEvery):
			}
		}
		return nil
	}
	return err
}

func (s *server) keep(f *os.File) {
	s.mu.Lock()
	s.files = append(s.files, f)
	s.mu.Unlock()
}

func (s *server) closeFiles() {
	s.mu.Lock()
	fs := s.files
	s.files = nil
	s.mu.Unlock()
	for _, f := range fs {
		_ = f.Close() // no machine reads it once Serve returns
	}
}

func (s *server) open() { s.openOnce.Do(func() { close(s.opened) }) }

// errWhole ends run when the whole image is there and this process did not
// put it there.
var errWhole = errors.New("the whole image is here")

const watchEvery = time.Second

// attachLimit bounds the wait for the blocks the host reads of a new device,
// and then the making of it: the line may have died. The start asks again.
const attachLimit = 20 * time.Second

// there is whether the whole image is. It gets its name only when its digest
// is the one the api names, whoever fetched it.
func (s *server) there() bool {
	_, err := os.Stat(filepath.Join(s.dir, s.cfg.Files[2]))
	return err == nil
}

func (s *server) watch(ctx context.Context, cancel context.CancelCauseFunc) {
	for {
		if s.there() && !s.ours.Load() {
			cancel(errWhole)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(watchEvery):
		}
	}
}

// whole gives the machines the finished image, of an earlier process or of
// hostd's plain fetch. The reads that wait are answered from it first: a
// device is not moved with reads under way.
func (s *server) whole(ctx context.Context) error {
	f, err := os.Open(filepath.Join(s.dir, s.cfg.Files[2]))
	if err != nil {
		return err
	}
	s.keep(f)
	st, err := f.Stat()
	if err != nil {
		return err
	}
	s.mu.Lock()
	img := s.img
	s.mu.Unlock()
	if img == nil {
		img = newImage(&Index{Size: st.Size()}, f, s.log)
		img.settle()
	} else if n := img.becomes(f); n > 0 {
		// The list and its packs were another image's. A machine that read
		// them can not go on with this one, and its next start is right.
		s.log.Error("the machines on this image read blocks that are not its own; they have to start again", "event", "base_disk", "blocks", n)
		s.disks.dropAll()
	}
	s.disks.takeOver(img) // those that no process has answered yet
	return s.finish(ctx, nil)
}

func (s *server) set(phase, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.phase, s.reason = phase, reason
}

// seeds opens the files `repose host add` had fetched, each handed out once.
func (s *server) seeds() func(string) *os.File {
	if s.cfg.StateDir == "" {
		return func(string) *os.File { return nil }
	}
	var mu sync.Mutex
	got := basefetch.OpenSeed(s.cfg.StateDir)
	return func(sha string) *os.File {
		mu.Lock()
		defer mu.Unlock()
		f := got[sha]
		delete(got, sha)
		return f
	}
}

func (s *server) run(ctx context.Context) error {
	if s.there() {
		return errWhole
	}
	seed := s.seeds()
	f := basefetch.Fetcher{OnBytes: func(n int64) { s.meter.add(n) }, Start: seed,
		// A machine's read may hang on one connection, so one that drips is
		// as bad as one that is silent.
		Stall: 15 * time.Second, Floor: 16 << 10}
	ix, err := s.index(ctx, f, seed)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(s.dir, PartialFile), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	s.keep(file)
	if err := reserve(file, ix.Size); err != nil {
		return &errSource{&basefetch.DiskError{Err: err}}
	}
	img := newImage(ix, file, s.log)
	img.sha, img.seed, img.fetch = s.cfg.Rootfs.SHA256, seed, f
	img.fetch.Start = nil
	// Packs are published beside the list, under the same prefix.
	base := strings.TrimSuffix(s.cfg.Blocks.URL, IndexFile)
	img.packURL = func(p Pack) string { return base + p.File }
	s.mu.Lock()
	s.img = img
	s.mu.Unlock()
	// Machines of an earlier process have waited since it went: first them.
	s.disks.takeOver(img)
	img.scan(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Nothing starts without the kernel, so it has the line to itself.
	if err := s.small(ctx, f); err != nil {
		return err
	}
	if err := s.retry(ctx, func() error {
		lay, err := f.Layout(ctx, s.cfg.Rootfs.URL)
		if err != nil {
			return err
		}
		if lay.Size != ix.Size {
			return &basefetch.ChecksumError{Name: s.cfg.Files[2], Got: fmt.Sprintf("%d bytes", lay.Size), Want: fmt.Sprintf("%d bytes", ix.Size)}
		}
		img.lay = lay
		return nil
	}); err != nil {
		return err
	}
	if err := s.sameImage(ctx, img); err != nil {
		return err
	}
	s.set(Arriving, "")
	s.open()
	s.log.Info("machines can start on the image", "event", "base_disk")
	if err := img.run(ctx); err != nil {
		return err
	}
	return s.finish(ctx, img)
}

// sameImage fetches the first and the last blocks from the image itself: a
// list of another image is found out here, before a machine starts on it.
func (s *server) sameImage(ctx context.Context, img *image) error {
	n, wrong := img.ix.Len(), 0
	for _, span := range [][2]int{{0, 2}, {n - 2, n}} {
		lo, hi := span[0], span[1]
		if err := s.retry(ctx, func() error {
			for lo < hi && img.has(lo) {
				lo++
			}
			if lo == hi {
				return nil
			}
			b := make([]byte, min(int64(hi)*Block, img.ix.Size)-int64(lo)*Block)
			if err := img.fetch.Range(ctx, img.lay, b, int64(lo)*Block); err != nil {
				return err
			}
			for i := lo; i < hi; i++ {
				k := img.ix.length(i)
				ok, err := img.put(i, b[:k])
				if err != nil {
					return err
				}
				if b = b[k:]; ok {
					continue
				}
				if wrong++; wrong < 2 {
					return errAgain
				}
				return &basefetch.ChecksumError{Name: IndexFile, Want: "this image's"}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

var errAgain = errors.New("another block than the list names")

// patience is how long a source that refuses is asked again while a machine
// reads from it. GitHub answers 404 for a moment, a hotel's page comes in
// place of a file, and to give up costs the whole image once more.
const patience = 2 * time.Minute

// retry repeats do until it works, ctx ends or waiting cannot mend it.
func (s *server) retry(ctx context.Context, do func() error) error {
	wait, start := retryWait{}, time.Now()
	for {
		err := do()
		var de *basefetch.DiskError
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case !basefetch.Retryable(err) && (errors.As(err, &de) || s.disks.count() == 0 || time.Since(start) > patience):
			return &errSource{err}
		}
		wait.after(ctx, false)
	}
}

// index is the block list, from this disk when an earlier process kept it.
func (s *server) index(ctx context.Context, f basefetch.Fetcher, seed func(string) *os.File) (*Index, error) {
	path := filepath.Join(s.dir, IndexFile)
	ok := func(b []byte) bool {
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:]) == s.cfg.Blocks.SHA256
	}
	b, err := os.ReadFile(path)
	if err != nil || !ok(b) {
		if err := s.file(ctx, f, s.cfg.Blocks, path); err != nil {
			return nil, err
		}
		if b, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	ix, err := Parse(b)
	if err != nil {
		return nil, &errSource{err}
	}
	return ix, nil
}

// small fetches the kernel and the initramfs, which a hypervisor reads whole.
func (s *server) small(ctx context.Context, f basefetch.Fetcher) error {
	for i, src := range []basefetch.Source{s.cfg.Kernel, s.cfg.Initrd} {
		path := filepath.Join(s.dir, s.cfg.Files[i])
		if d, err := fileDigest(path); err == nil && d == src.SHA256 {
			continue
		}
		if err := s.file(ctx, f, src, path); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) file(ctx context.Context, f basefetch.Fetcher, src basefetch.Source, path string) error {
	wrong := 0
	return s.retry(ctx, func() error {
		lay, err := f.Layout(ctx, src.URL)
		if err != nil {
			return err
		}
		err = f.File(ctx, lay, path, src.SHA256)
		var ce *basefetch.ChecksumError
		if errors.As(err, &ce) {
			if wrong++; wrong < 2 {
				err = f.File(ctx, lay, path, src.SHA256)
			}
		}
		return err
	})
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read only
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// finish gives the image its name, lets every machine go on without this
// process, and removes what only the process needed.
func (s *server) finish(ctx context.Context, img *image) error {
	partial, whole := filepath.Join(s.dir, PartialFile), filepath.Join(s.dir, s.cfg.Files[2])
	if img != nil {
		if err := s.check(ctx, img, partial); err != nil {
			return err
		}
		if err := img.f.Sync(); err != nil {
			return err
		}
		s.ours.Store(true)
		if err := os.Rename(partial, whole); err != nil {
			return err
		}
		if d, err := os.Open(s.dir); err == nil {
			_ = d.Sync()  // the rename is what matters
			_ = d.Close() // read only
		}
		img.settle()
	}
	s.set(Whole, "")
	s.open()
	s.log.Info("the image is whole", "event", "base_disk")
	if err := s.disks.finish(ctx, whole); err != nil {
		return err
	}
	for _, n := range []string{PartialFile, IndexFile, disksFile, failedFile, sockFile, exeFile, lockFile, configFile} {
		_ = os.Remove(filepath.Join(s.dir, n)) // hostd removes leftovers with the bundle
	}
	return nil
}

// check is whether the file is the image the api names. A block that is not
// the one listed is fetched twice more before the answer is no: a line can
// have changed it on its way.
func (s *server) check(ctx context.Context, img *image, path string) error {
	for try := 0; ; try++ {
		d, err := fileDigest(path)
		if err != nil {
			return err
		}
		if d == s.cfg.Rootfs.SHA256 {
			return nil
		}
		img.mu.Lock()
		again := len(img.aside)
		clear(img.aside)
		clear(img.wrong)
		img.mu.Unlock()
		if again == 0 || try == 2 {
			return &errSource{&basefetch.ChecksumError{Name: s.cfg.Files[2], Got: d, Want: s.cfg.Rootfs.SHA256}}
		}
		if err := img.run(ctx); err != nil {
			return err
		}
	}
}

func (s *server) image(ctx context.Context) (*image, error) {
	select {
	case <-s.opened:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.phase {
	case Whole:
		return nil, errWhole
	case Failed:
		return nil, ErrFailed
	}
	return s.img, nil
}

func (s *server) status() Status {
	s.mu.Lock()
	st, img := Status{Phase: s.phase, Reason: s.reason}, s.img
	s.mu.Unlock()
	st.PerSecond, st.Quiet = s.meter.read()
	st.Disks = s.disks.count()
	if img != nil {
		ph, pa, h, a := img.amount(Boot)
		st.BootDone, st.BootAll, st.Done, st.All = int64(ph)*Block, int64(pa)*Block, int64(h)*Block, int64(a)*Block
		if st.BootDone < st.BootAll {
			st.BootIn = -1
			if st.PerSecond > 0 {
				left := float64(st.BootAll-st.BootDone) / float64(st.BootAll) * float64(img.packed(Boot))
				st.BootIn = time.Duration(left / float64(st.PerSecond) * float64(time.Second))
			}
		}
		img.mu.Lock()
		st.Waits, st.WaitedMS = img.waits, img.waited.Milliseconds()
		img.mu.Unlock()
	}
	return st
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, v any, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(v) // the asker is gone otherwise
	}
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) { answer(w, s.status(), nil) })
	mux.HandleFunc("POST /attach", func(w http.ResponseWriter, r *http.Request) {
		var q attachRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&q); err != nil {
			answer(w, nil, err)
			return
		}
		img, err := s.image(r.Context())
		if errors.Is(err, errWhole) {
			answer(w, Disk{Whole: true}, nil)
			return
		}
		if err != nil {
			answer(w, nil, err)
			return
		}
		// The host itself reads these; with them here it never waits.
		ctx, cancel := context.WithTimeout(r.Context(), attachLimit)
		defer cancel()
		if err := img.ready(ctx, img.ix.edges()...); err != nil {
			answer(w, nil, err)
			return
		}
		d, err := s.disks.attach(context.WithoutCancel(r.Context()), img, q)
		answer(w, d, err)
	})
	mux.HandleFunc("POST /drop", func(w http.ResponseWriter, r *http.Request) {
		s.disks.drop(r.URL.Query().Get("guest"))
		answer(w, struct{}{}, nil)
	})
	return mux
}
