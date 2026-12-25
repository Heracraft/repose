// Package baseimg is hostd's cache of erofs base bundles (DECISIONS
// I-1458, I-1478): the kernel, initramfs and rootfs.erofs an erofs guest
// boots, one directory per base version and architecture under the
// images directory (docs/interfaces/host-conventions.md, "Base images on
// the host").
//
// A bundle is fetched file by file into a temporary directory beside the
// cache by internal/basefetch, each file checked against its own SHA-256,
// and renamed into place whole, so a directory under its final name is
// always a complete, verified bundle. A version is fetched once however
// many ask for it: a warm-up (Prefetch) and the runs that wait for the same
// base (Ensure) share it, and while a run waits, the warm-up of any other
// base gives it the line (DECISIONS I-2675).
// The cache's records live in hostd's bbolt (state.BaseImage), with the
// digests each bundle was checked against;
// GC removes a bundle no guest names, that is not the newest fetched,
// once it has been unreferenced for GCAfter.
package baseimg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/basefetch"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/basedisk"
	"github.com/heracraft/repose/internal/hostd/metrics"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/obs"
)

// The bundle's files, by the names PR 2's build gives them
// (images/guest/build.sh) and the names they keep in the cache.
const (
	KernelFile = "vmlinuz"
	InitrdFile = "initramfs.img"
	RootfsFile = "rootfs.erofs"
)

// DefaultDir is the images directory on a host (hostd --images-dir).
const DefaultDir = "/var/lib/repose/images"

// GCAfter is how long a bundle stays after the last guest naming it
// went: a project that is restored or started again within a day finds
// its base still here.
const GCAfter = 24 * time.Hour

var digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

var versionRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// ValidVersion reports whether v is a base_versions label, which is also
// a safe directory name (it cannot hold a slash or be "..").
func ValidVersion(v string) bool { return versionRE.MatchString(v) && v != "." && v != ".." }

// Source is one file of a bundle: where it is and its lower-case hex
// SHA-256.
type Source struct {
	URL    string
	SHA256 string
}

// The free space a fetch leaves on the disk: a run's download only has to
// fit, and a warm-up nobody waits for leaves the machines room to write.
// The first base is always needed, so it leaves less than a later one. Where
// the images have a filesystem of their own, as on an x86 host (16 GB), no
// machine writes there and every fetch only has to fit.
const (
	roomRun   = 1 << 30
	roomFirst = 2 << 30
	roomLater = 10 << 30
)

// Spec is a BaseImage as the api sent it, checked.
type Spec struct {
	Version       string
	KernelVersion string
	Kernel        Source
	Initrd        Source
	Rootfs        Source
	// Blocks is the image's block list, empty when none is published: with
	// it a machine can start on the part of the image that is here.
	Blocks Source
}

// Parts fetches an image so that a machine can start on part of it
// (internal/hostd/basedisk, DECISIONS I-2678).
type Parts interface {
	Start(ctx context.Context, dir string, cfg basedisk.Config) error
	Resume(ctx context.Context, dir string) (bool, error)
	Status(ctx context.Context, dir string) (basedisk.Status, error)
	HasDisks(dir string) bool
	Forget(ctx context.Context, dir string)
	Kill(ctx context.Context, dir string) error
}

// digests is what a bundle of s must be, in the form the record keeps.
func (s Spec) digests() string {
	return s.Kernel.SHA256 + " " + s.Initrd.SHA256 + " " + s.Rootfs.SHA256
}

// same is whether o names the same files, the block list included.
func (s Spec) same(o Spec) bool {
	return s.digests() == o.digests() && s.Blocks.SHA256 == o.Blocks.SHA256
}

// ErrInvalid wraps every refusal of a BaseImage's fields.
var ErrInvalid = errors.New("invalid base image")

// FromProto checks a BaseImage: a valid version, and three files each
// with a URL and a 64-hex-digit SHA-256.
func FromProto(b *hostdv1.BaseImage) (Spec, error) {
	if b == nil {
		return Spec{}, fmt.Errorf("%w: none given", ErrInvalid)
	}
	s := Spec{
		Version: b.GetVersion(), KernelVersion: b.GetKernelVersion(),
		Kernel: Source{URL: b.GetKernelUrl(), SHA256: strings.ToLower(b.GetKernelSha256())},
		Initrd: Source{URL: b.GetInitramfsUrl(), SHA256: strings.ToLower(b.GetInitramfsSha256())},
		Rootfs: Source{URL: b.GetUrl(), SHA256: strings.ToLower(b.GetSha256())},
	}
	if !ValidVersion(s.Version) {
		return Spec{}, fmt.Errorf("%w: version %q must match [A-Za-z0-9._-]{1,64}", ErrInvalid, s.Version)
	}
	for _, f := range []struct {
		name string
		src  Source
	}{{"url", s.Rootfs}, {"kernel_url", s.Kernel}, {"initramfs_url", s.Initrd}} {
		if f.src.URL == "" {
			return Spec{}, fmt.Errorf("%w: %s required", ErrInvalid, f.name)
		}
		if !strings.HasPrefix(f.src.URL, "https://") && !strings.HasPrefix(f.src.URL, "http://") && !strings.HasPrefix(f.src.URL, "file://") {
			return Spec{}, fmt.Errorf("%w: %s must be an https, http or file URL", ErrInvalid, f.name)
		}
		if b, err := hex.DecodeString(f.src.SHA256); err != nil || len(b) != sha256.Size {
			return Spec{}, fmt.Errorf("%w: the sha256 of %s must be 64 hex digits", ErrInvalid, f.name)
		}
	}
	// The list only makes a first machine faster, so one that is not in
	// order is left out and refuses nothing.
	if u, d := b.GetBlocksUrl(), strings.ToLower(b.GetBlocksSha256()); strings.HasSuffix(u, basedisk.IndexFile) && digestRE.MatchString(d) {
		s.Blocks = Source{URL: u, SHA256: d}
	}
	return s, nil
}

// Bundle is a cached bundle's paths.
type Bundle struct {
	Version string
	// Arriving is set while only part of the image is here: Kernel and
	// Initrd are files, Rootfs is not yet, and the machine's root comes
	// from basedisk.
	Arriving bool
	Dir      string
	Kernel   string
	Initrd   string
	Rootfs   string
}

// Store is where the cache's records live: hostd's bbolt.
type Store interface {
	GetBaseImage(key string) (*state.BaseImage, error)
	PutBaseImage(r *state.BaseImage) error
	DeleteBaseImage(key string) error
	ListBaseImages() ([]*state.BaseImage, error)
}

// Cache is the images directory.
type Cache struct {
	// Dir is the images directory; Arch the host's ("x86_64",
	// "aarch64"), which names each bundle's directory beside its
	// version.
	Dir  string
	Arch string
	// Store keeps the records; Refs returns the base versions guests on
	// this host name (running or not), which GC never removes.
	Store Store
	Refs  func() (map[string]bool, error)
	// Seed gives a start of the file with a digest, once, or nil: what
	// `repose host add` had downloaded before there was a hostd (I-2676).
	Seed func(sha256 string) *os.File
	// Parts fetches a host's first base so that a machine can start before
	// all of it is here; nil waits for the whole. StateDir is where a seed
	// is named for it.
	Parts    Parts
	StateDir string
	// PartsOff is asked before each fetch and says no to Parts.
	PartsOff func() bool
	// PartsTend is how often a server of Parts is looked after; zero is 2 s.
	PartsTend time.Duration
	// HTTP, StallWindow, Tries and RetryWait tune the fetch; zero takes
	// internal/basefetch's.
	HTTP        *http.Client
	StallWindow time.Duration
	Tries       int
	RetryWait   time.Duration
	// WarmWait is the first pause before a failed warm-up is tried again,
	// which doubles to ten minutes; zero is 5 s.
	WarmWait time.Duration
	// Life ends with hostd. A fetch runs under it and not under the
	// command that began it: the run may go away, and what it fetched is
	// still wanted. nil is Background.
	Life context.Context
	// Free is the bytes free where the images are; nil asks the disk.
	Free func() (uint64, error)
	// Alone is whether the images have a filesystem of their own; nil looks.
	Alone   func() bool
	Metrics *metrics.M
	Log     *slog.Logger
	Now     func() time.Time

	mu       sync.Mutex
	inflight map[string]*call
	changed  chan struct{} // closed and replaced when a run comes or goes
	warm     *warmUp
	tended   map[string]bool // versions whose server somebody looks after
	refused  map[string]bool // digests that were wrong twice
	heard    atomic.Int64    // when a fetch began or last got bytes, unix seconds
}

// call is one fetch, shared by everyone who wants the version.
type call struct {
	spec        Spec
	runs        int // who waits for it, under Cache.mu
	cancel      context.CancelFunc
	sized       atomic.Bool
	total, done atomic.Int64
	usable      chan struct{} // closed when a machine can start on it
	quiet       atomic.Int64  // how long nothing has come, in seconds (Parts)
	over        chan struct{}
	b           Bundle
	err         error
}

// warmUp is the base the host is to have ready next; a newer one takes its
// place.
type warmUp struct {
	spec   Spec
	cancel context.CancelFunc
}

// SetRefs is Refs for a cache already in use: the first base may start before
// there is anyone to ask about guests.
func (c *Cache) SetRefs(f func() (map[string]bool, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Refs = f
}

func (c *Cache) refs() func() (map[string]bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Refs
}

func (c *Cache) life() context.Context {
	if c.Life != nil {
		return c.Life
	}
	return context.Background()
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Cache) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return obs.Nop(obs.ComponentHostd)
}

// Key is a bundle's record key and directory name.
func (c *Cache) Key(version string) string { return version + "-" + c.Arch }

// BundleDir is a version's directory in the cache.
func (c *Cache) BundleDir(version string) string { return filepath.Join(c.Dir, c.Key(version)) }

// tmpDir is where a version's fetch lands. A hostd before I-2675 names its
// own ".tmp-<key>" and moves the whole directory into place, so ours has
// another name: after a step back that hostd leaves it alone, and its sweep
// of ".tmp-*" removes it a day later (sweepTmp).
func (c *Cache) tmpDir(version string) string {
	return filepath.Join(c.Dir, tmpPrefix+c.Key(version))
}

const (
	oldTmpPrefix = ".tmp-"
	tmpPrefix    = oldTmpPrefix + "2-"
)

// Paths is a version's bundle, whether or not it is cached.
func (c *Cache) Paths(version string) Bundle {
	d := c.BundleDir(version)
	return Bundle{Version: version, Dir: d, Kernel: filepath.Join(d, KernelFile), Initrd: filepath.Join(d, InitrdFile), Rootfs: filepath.Join(d, RootfsFile)}
}

// Has reports whether version's bundle is in the cache: its directory
// holds all three files. A directory under its final name only ever
// comes from a fetch that verified every file.
func (c *Cache) Has(version string) bool {
	if !ValidVersion(version) {
		return false
	}
	b := c.Paths(version)
	for _, p := range []string{b.Kernel, b.Initrd, b.Rootfs} {
		if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// Ensure returns spec's bundle for a run that waits for it, fetching it when
// the cache does not hold it.
func (c *Cache) Ensure(ctx context.Context, spec Spec) (Bundle, error) {
	return c.get(ctx, spec, true)
}

// Prefetch is Ensure for nobody in particular: it gives the line to any run
// that waits for another base, and tries again until it has the bundle, a
// newer base takes its place or the file at the source is wrong twice.
func (c *Cache) Prefetch(ctx context.Context, spec Spec) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	me := &warmUp{spec: spec, cancel: cancel}
	c.mu.Lock()
	if c.warm != nil {
		if c.warm.spec.same(spec) {
			c.mu.Unlock()
			return nil // under way
		}
		c.warm.cancel()
	}
	c.warm = me
	for key, cl := range c.inflight {
		if cl.runs == 0 && key != c.Key(spec.Version) {
			cl.cancel() // an older base's: what it has stays for a day
		}
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.warm == me {
			c.warm = nil
		}
		c.mu.Unlock()
	}()
	wait := c.WarmWait
	if wait <= 0 {
		wait = 5 * time.Second
	}
	for ; ; wait = min(2*wait, 10*time.Minute) {
		_, err := c.get(ctx, spec, false)
		if err == nil || ctx.Err() != nil || errors.Is(err, ErrInvalid) || IsChecksum(err) && !c.serving(spec.Version) {
			return err
		}
		c.log().Warn("base image warm-up stopped; it goes on later", "event", "base_image_fetch",
			"base_version", spec.Version, "reason", basefetch.Reason(err), "retry_ms", wait.Milliseconds())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Cache) get(ctx context.Context, spec Spec, run bool) (Bundle, error) {
	if !ValidVersion(spec.Version) {
		return Bundle{}, fmt.Errorf("%w: version %q", ErrInvalid, spec.Version)
	}
	key := c.Key(spec.Version)
	for {
		if c.holds(ctx, spec, !run) {
			return c.Paths(spec.Version), nil
		}
		serving := !run && c.serving(spec.Version)
		c.mu.Lock()
		if !run && c.refused[spec.digests()] && !serving {
			c.mu.Unlock()
			return Bundle{}, &basefetch.ChecksumError{Name: spec.Version, Want: "the api's"}
		}
		cl, joined := c.inflight[key]
		if !joined {
			cctx, cancel := context.WithCancel(c.life())
			cl = &call{spec: spec, over: make(chan struct{}), usable: make(chan struct{}), cancel: cancel}
			if c.inflight == nil {
				c.inflight = map[string]*call{}
			}
			c.inflight[key] = cl
			go func() {
				cl.b, cl.err = c.fetch(cctx, spec, cl)
				cancel()
				c.mu.Lock()
				delete(c.inflight, key)
				c.mu.Unlock()
				close(cl.over)
			}()
		}
		if joined && !cl.spec.same(spec) {
			// The public api named this version with other files before the
			// host had joined (I-2676). The api's word over the host's own
			// connection is the one a machine may start on.
			c.mu.Unlock()
			c.log().Warn("base image being fetched is not the one named; it is fetched again", "event", "base_image", "base_version", spec.Version)
			cl.cancel()
			select {
			case <-cl.over:
				continue
			case <-ctx.Done():
				return Bundle{}, ctx.Err()
			}
		}
		if run {
			cl.runs++
			c.wake()
		}
		c.mu.Unlock()
		var err error
		early := false
		if run {
			early, err = cl.waitRun(ctx)
		} else {
			select {
			case <-cl.over:
				err = cl.err
			case <-ctx.Done():
			}
		}
		if run {
			c.mu.Lock()
			cl.runs--
			c.wake()
			c.mu.Unlock()
		}
		if early {
			b := c.Paths(spec.Version)
			b.Arriving = true
			return b, err
		}
		if ctx.Err() != nil && err == nil {
			select {
			case <-cl.over:
			default:
				return Bundle{}, ctx.Err()
			}
		}
		if joined {
			// It was another's: its failure is not this caller's, who
			// tries once itself, and it may have been of other digests.
			continue
		}
		return cl.b, err
	}
}

// runQuiet is how long a run waits for a line that brings nothing.
const runQuiet = time.Minute

// waitRun waits for a run: until the fetch is over, or early, when a machine
// can start on what is here or the line has brought nothing for a minute.
func (cl *call) waitRun(ctx context.Context) (early bool, err error) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-cl.over:
			return false, cl.err
		case <-cl.usable:
			return true, nil
		case <-ctx.Done():
			return false, nil
		case <-t.C:
			if q := time.Duration(cl.quiet.Load()) * time.Second; q >= runQuiet {
				return true, &basefetch.StallError{Window: q}
			}
		}
	}
}

// wake tells the fetches that a run came or went. c.mu is held.
func (c *Cache) wake() {
	if c.changed != nil {
		close(c.changed)
	}
	c.changed = make(chan struct{})
}

// mayFetch is whether cl may use the line, which a fetch that no run waits
// for may not while a run waits for another, and the channel that says when
// that may have changed.
func (c *Cache) mayFetch(cl *call) (bool, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	if cl.runs > 0 {
		return true, c.changed
	}
	for _, o := range c.inflight {
		if o.runs > 0 {
			return false, c.changed
		}
	}
	return true, c.changed
}

// Fetching reports whether a fetch of version is running now.
func (c *Cache) Fetching(version string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.inflight[c.Key(version)]
	return ok
}

// awakeFor is how long a first base that gets no byte still holds a Mac
// awake: longer than any pause between two tries, and not for ever.
const awakeFor = 30 * time.Minute

// FetchingFirst is whether a base is on its way to a host that has none: a
// Mac is held awake for it, between two tries too, until half an hour has
// brought nothing.
func (c *Cache) FetchingFirst() bool {
	c.mu.Lock()
	busy := len(c.inflight) > 0 || c.warm != nil
	c.mu.Unlock()
	return busy && time.Since(time.Unix(c.heard.Load(), 0)) < awakeFor && c.Newest() == ""
}

// Progress is how much of version's fetch is on disk or in memory and its
// whole size; ok is false when none runs, and total 0 while the size is not
// known.
func (c *Cache) Progress(version string) (done, total int64, ok bool) {
	c.mu.Lock()
	cl, ok := c.inflight[c.Key(version)]
	c.mu.Unlock()
	if !ok || !cl.sized.Load() {
		return 0, 0, ok
	}
	return cl.done.Load(), cl.total.Load(), true
}

// holds is whether the cache has spec's bundle, with the digests spec names.
// A bundle under spec's version with others is dropped, unless a guest names
// it: that one was checked against the api's word when the guest was made,
// and its disk is not pulled from under it. A bundle recorded before the
// record kept digests is taken as it is by a run, and read through by a
// warm-up, which has the time.
func (c *Cache) holds(ctx context.Context, spec Spec, thorough bool) bool {
	if !c.Has(spec.Version) {
		return false
	}
	c.noteCached(spec.Version)
	if c.Store == nil {
		return true
	}
	r, err := c.Store.GetBaseImage(c.Key(spec.Version))
	if err != nil {
		return true
	}
	if r.Digests == "" {
		if !thorough {
			return true
		}
		b := c.Paths(spec.Version)
		var ds []string
		for _, p := range []string{b.Kernel, b.Initrd, b.Rootfs} {
			d, err := digest(ctx, p)
			if err != nil {
				return true // unreadable now says nothing about what it is
			}
			ds = append(ds, d)
		}
		r.Digests = strings.Join(ds, " ")
		_ = c.Store.PutBaseImage(r) // read again at the next warm-up otherwise
	}
	if r.Digests == spec.digests() {
		return true
	}
	if named := c.refs(); named != nil {
		if refs, err := named(); err != nil || refs[spec.Version] {
			c.log().Error("cached base image is not the one named, and a machine uses it", "event", "base_image", "base_version", spec.Version)
			return true
		}
	}
	c.log().Warn("cached base image is not the one named; it is fetched again", "event", "base_image", "base_version", spec.Version)
	if err := os.RemoveAll(c.BundleDir(spec.Version)); err != nil {
		return true
	}
	_ = c.Store.DeleteBaseImage(r.Key) // the fetch writes a new one
	return false
}

// digest is path's SHA-256, given up when ctx ends.
func digest(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read only
	h := sha256.New()
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if _, err := io.CopyN(h, f, 64<<20); errors.Is(err, io.EOF) {
			return hex.EncodeToString(h.Sum(nil)), nil
		} else if err != nil {
			return "", err
		}
	}
}

// noteCached makes sure a bundle found on disk has a record, as one
// fetched by a hostd whose record write failed, or a cache carried over
// from a rebuilt state.db, would not.
func (c *Cache) noteCached(version string) {
	if c.Store == nil {
		return
	}
	key := c.Key(version)
	if _, err := c.Store.GetBaseImage(key); err == nil {
		return
	}
	r := &state.BaseImage{Key: key, Version: version, Arch: c.Arch, Bytes: dirBytes(c.BundleDir(version)), FetchedAt: c.now().UTC()}
	if err := c.Store.PutBaseImage(r); err != nil {
		c.log().Warn("base image record not written", "event", "base_image", "base_version", version, "err", err.Error())
	}
	c.publish()
}

// IsChecksum reports whether err is a file whose digest differed, the
// failure docs/interfaces/grpc-hostd.md names "base image checksum
// mismatch".
func IsChecksum(err error) bool {
	var ce *basefetch.ChecksumError
	return errors.As(err, &ce)
}

// RoomError is a disk without space for a base.
type RoomError struct{ Need, Free uint64 }

func (e *RoomError) Error() string {
	return fmt.Sprintf("the base needs %d GB and the disk has %d GB free", (e.Need+999_999_999)/1_000_000_000, e.Free/1_000_000_000)
}

func (c *Cache) free() (uint64, error) {
	if c.Free != nil {
		return c.Free()
	}
	var st unix.Statfs_t
	if err := unix.Statfs(c.Dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func (c *Cache) alone() bool {
	if c.Alone != nil {
		return c.Alone()
	}
	var dir, up unix.Stat_t
	return unix.Stat(c.Dir, &dir) == nil && unix.Stat(filepath.Dir(c.Dir), &up) == nil && dir.Dev != up.Dev
}

// room refuses a fetch that would fill the disk: missing bytes are still to
// come.
func (c *Cache) room(cl *call, missing int64) error {
	c.mu.Lock()
	run := cl.runs > 0
	c.mu.Unlock()
	keep := uint64(roomLater)
	switch {
	case run || c.alone():
		keep = roomRun
	case c.Newest() == "":
		keep = roomFirst
	}
	free, err := c.free()
	if err != nil || missing <= 0 {
		return nil // an unreadable disk says so when it is written
	}
	if need := uint64(missing) + keep; free < need {
		return &basefetch.DiskError{Err: &RoomError{Need: need, Free: free}}
	}
	return nil
}

func (c *Cache) fetch(ctx context.Context, spec Spec, cl *call) (Bundle, error) {
	if c.partsOn(spec) {
		b, err := c.fetchParts(ctx, spec, cl)
		if err == nil || ctx.Err() != nil {
			return b, err
		}
		// The plain way needs nothing of this one.
		c.log().Warn("base image comes whole", "event", "base_image_fetch", "base_version", spec.Version, "reason", basefetch.Reason(err), "err", err.Error())
		c.Parts.Forget(ctx, c.BundleDir(spec.Version))
		cl.done.Store(0)
		cl.sized.Store(false)
		cl.quiet.Store(0)
	}
	start := c.now()
	log := c.log().With("base_version", spec.Version, "arch", c.Arch)
	fail := func(part string, err error) (Bundle, error) {
		if ctx.Err() != nil {
			return Bundle{}, err // hostd stops, or a newer base took its place
		}
		if m := c.Metrics; m != nil {
			m.BaseImageFetchErrors.WithLabelValues(basefetch.Reason(err)).Inc()
		}
		// The part's name and the reason only: the error's text can carry
		// the URL, which is not a field the log may hold.
		log.Error("base image fetch failed", "event", "base_image_fetch", "part", part, "reason", basefetch.Reason(err))
		return Bundle{}, fmt.Errorf("base image %s, %s: %w", spec.Version, part, err)
	}
	tmp := c.tmpDir(spec.Version)
	if _, err := os.Lstat(tmp); errors.Is(err, os.ErrNotExist) {
		// What an older hostd had of this version is a start of ours.
		_ = os.Rename(filepath.Join(c.Dir, oldTmpPrefix+c.Key(spec.Version)), tmp)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return fail("directory", &basefetch.DiskError{Err: err})
	}
	log.Info("fetching base image", "event", "base_image_fetch")
	c.heard.CompareAndSwap(0, time.Now().Unix())
	var said atomic.Int64 // when, for one line in ten seconds however many pieces fail
	f := &basefetch.Fetcher{
		HTTP: c.HTTP, Stall: c.StallWindow, Tries: c.Tries, Wait: c.RetryWait,
		Hold: func(ctx context.Context, do func(context.Context) error) error {
			return basefetch.Hold(ctx, func() (bool, <-chan struct{}) { return c.mayFetch(cl) }, do)
		},
		OnBytes: func(n int64) {
			cl.done.Add(n)
			c.heard.Store(time.Now().Unix())
		},
		Start: c.Seed,
		OnRetry: func(err error) {
			if at, now := said.Load(), time.Now().Unix(); now-at < 10 || !said.CompareAndSwap(at, now) {
				return
			}
			log.Warn("base image fetch retrying", "event", "base_image_fetch", "reason", basefetch.Reason(err))
		},
	}
	files := []struct {
		name string
		src  Source
		lay  basefetch.Layout
	}{{name: KernelFile, src: spec.Kernel}, {name: InitrdFile, src: spec.Initrd}, {name: RootfsFile, src: spec.Rootfs}}
	lays, err := f.Layouts(ctx, spec.Kernel.URL, spec.Initrd.URL, spec.Rootfs.URL)
	if err != nil {
		return fail("sizes", err)
	}
	var total, missing int64
	for i := range files {
		files[i].lay = lays[i]
		dest := filepath.Join(tmp, files[i].name)
		total += max(files[i].lay.Size, 0)
		missing += max(files[i].lay.Size, 0) - fileSize(dest) - fileSize(dest+basefetch.Suffix)
	}
	cl.total.Store(total)
	cl.sized.Store(true)
	if err := c.room(cl, missing); err != nil {
		return fail("disk", err)
	}
	for _, file := range files {
		dest := filepath.Join(tmp, file.name)
		if n := fileSize(dest); n > 0 {
			// An earlier fetch of this version finished this file. It is
			// read again: that fetch may have been for other digests.
			if d, err := digest(ctx, dest); err == nil && d == file.src.SHA256 {
				cl.done.Add(n)
				continue
			}
			_ = os.Remove(dest) // or File replaces it
		}
		err := f.File(ctx, file.lay, dest, file.src.SHA256)
		if IsChecksum(err) {
			// Once more from nothing: a start left by an earlier fetch may
			// have been of another file. Twice is the source.
			log.Warn("base image file is not the one named; fetching it again", "event", "base_image_fetch", "part", file.name)
			if err = f.File(ctx, file.lay, dest, file.src.SHA256); IsChecksum(err) {
				// Nothing of a bundle with a file that is not the one named
				// is kept: the others may be of the same wrong release.
				_ = os.RemoveAll(tmp) // the mismatch is the error; a leftover is swept by GC
				if !c.serving(spec.Version) {
					c.mu.Lock()
					if c.refused == nil {
						c.refused = map[string]bool{}
					}
					c.refused[spec.digests()] = true
					c.mu.Unlock()
				}
			}
		}
		if err != nil {
			return fail(file.name, err)
		}
	}
	bytes := dirBytes(tmp)
	first := c.Newest() == ""
	final := c.BundleDir(spec.Version)
	if err := place(tmp, final); err != nil {
		return fail("directory", &basefetch.DiskError{Err: err})
	}
	syncDir(c.Dir)
	if c.Store != nil {
		r := &state.BaseImage{Key: c.Key(spec.Version), Version: spec.Version, Arch: c.Arch, Bytes: bytes, FetchedAt: c.now().UTC(), Digests: spec.digests()}
		if err := c.Store.PutBaseImage(r); err != nil {
			log.Warn("base image record not written", "event", "base_image_fetch", "err", err.Error())
		}
	}
	if first {
		// In memory for the first machine's boot: 0.13 s of set-up against
		// 1.9 s on the lab Mac.
		go func() { _, _ = digest(c.life(), filepath.Join(final, RootfsFile)) }()
	}
	dur := c.now().Sub(start)
	if m := c.Metrics; m != nil {
		m.BaseImageFetchDuration.Observe(dur.Seconds())
	}
	c.publish()
	log.Info("base image fetched", "event", "base_image_fetch", "bytes", bytes, "duration_ms", dur.Milliseconds())
	return c.Paths(spec.Version), nil
}

// place gives the finished files in tmp their directory. One that is there
// already is a server's whose image came this way in the end (fetchParts): a
// machine may still read from it, so the files go beside what is its own, the
// image last, which is what makes a bundle whole.
func place(tmp, final string) error {
	if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
		return os.Rename(tmp, final)
	}
	for _, f := range []string{KernelFile, InitrdFile, RootfsFile} {
		if err := os.Rename(filepath.Join(tmp, f), filepath.Join(final, f)); err != nil {
			return err
		}
	}
	return os.RemoveAll(tmp)
}

func fileSize(p string) int64 {
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	return st.Size()
}

// MaxPartBytes is the largest part a split bundle file is published in:
// under GitHub's 2 GiB cap on a release asset, with room (DECISIONS
// I-1504). hostd does not enforce it; it is the publisher's bound.
const MaxPartBytes = 1900 << 20

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()  // best effort: the rename is what matters, and it is atomic either way
		_ = d.Close() // read only
	}
}

func dirBytes(dir string) uint64 {
	var n uint64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			n += uint64(fi.Size())
		}
		return nil
	})
	return n
}

// Newest is the version of the newest fetched bundle in the cache for
// this host's arch, "" when there is none.
func (c *Cache) Newest() string {
	if c.Store == nil {
		return ""
	}
	rs, err := c.Store.ListBaseImages()
	if err != nil {
		return ""
	}
	var best *state.BaseImage
	for _, r := range rs {
		if r.Arch != c.Arch || !c.Has(r.Version) {
			continue
		}
		if best == nil || r.FetchedAt.After(best.FetchedAt) {
			best = r
		}
	}
	if best == nil {
		return ""
	}
	return best.Version
}

// Versions lists the cached versions for this arch, oldest fetched first.
func (c *Cache) Versions() []string {
	if c.Store == nil {
		return nil
	}
	rs, err := c.Store.ListBaseImages()
	if err != nil {
		return nil
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].FetchedAt.Before(rs[j].FetchedAt) })
	var out []string
	for _, r := range rs {
		if r.Arch == c.Arch && c.Has(r.Version) {
			out = append(out, r.Version)
		}
	}
	return out
}

// publish sets the two cache gauges from the records.
func (c *Cache) publish() {
	if c.Metrics == nil || c.Store == nil {
		return
	}
	rs, err := c.Store.ListBaseImages()
	if err != nil {
		return
	}
	var bytes uint64
	for _, r := range rs {
		bytes += r.Bytes
	}
	c.Metrics.BaseImageBytes.Set(float64(bytes))
	c.Metrics.BaseImageVersions.Set(float64(len(rs)))
}

// GC removes the bundles no guest names that are not the newest fetched
// and have been unreferenced for GCAfter, and the temporary directories
// of fetches that are not running and are older than GCAfter. It marks
// a bundle unreferenced the first time it finds one, and clears the mark
// of one a guest names again. It returns the versions it removed.
func (c *Cache) GC(ctx context.Context) ([]string, error) {
	if c.Store == nil {
		return nil, nil
	}
	refs := map[string]bool{}
	if named := c.refs(); named != nil {
		r, err := named()
		if err != nil {
			// Without the references nothing can be called unreferenced.
			return nil, fmt.Errorf("base image gc: guests unreadable: %w", err)
		}
		refs = r
	}
	rs, err := c.Store.ListBaseImages()
	if err != nil {
		return nil, err
	}
	newest := map[string]*state.BaseImage{} // per arch
	for _, r := range rs {
		if n := newest[r.Arch]; n == nil || r.FetchedAt.After(n.FetchedAt) {
			newest[r.Arch] = r
		}
	}
	now := c.now().UTC()
	var removed []string
	for _, r := range rs {
		if ctx.Err() != nil {
			break
		}
		keep := refs[r.Version] || newest[r.Arch] == r || c.Fetching(r.Version)
		if keep {
			if !r.UnreferencedSince.IsZero() {
				r.UnreferencedSince = time.Time{}
				_ = c.Store.PutBaseImage(r) // the mark is re-derived at the next GC
			}
			continue
		}
		if r.UnreferencedSince.IsZero() {
			r.UnreferencedSince = now
			_ = c.Store.PutBaseImage(r) // a failed write only delays the removal by a GC
			continue
		}
		if now.Sub(r.UnreferencedSince) < GCAfter {
			continue
		}
		dir := filepath.Join(c.Dir, r.Key)
		if err := os.RemoveAll(dir); err != nil {
			c.log().Warn("base image not removed", "event", "base_image_gc", "base_version", r.Version, "err", err.Error())
			continue
		}
		if err := c.Store.DeleteBaseImage(r.Key); err != nil {
			c.log().Warn("base image record not removed", "event", "base_image_gc", "base_version", r.Version, "err", err.Error())
		}
		removed = append(removed, r.Version)
		c.log().Info("base image removed", "event", "base_image_gc", "base_version", r.Version, "arch", r.Arch)
	}
	c.sweepTmp(now)
	c.publish()
	return removed, nil
}

// sweepTmp removes temporary fetch directories nothing is using.
func (c *Cache) sweepTmp(now time.Time) {
	des, err := os.ReadDir(c.Dir)
	if err != nil {
		return
	}
	for _, d := range des {
		name := d.Name()
		if !d.IsDir() || !strings.HasPrefix(name, oldTmpPrefix) {
			continue
		}
		key := strings.TrimPrefix(strings.TrimPrefix(name, tmpPrefix), oldTmpPrefix)
		ver := strings.TrimSuffix(key, "-"+c.Arch)
		if c.Fetching(ver) {
			continue
		}
		fi, err := d.Info()
		if err != nil || now.Sub(fi.ModTime()) < GCAfter {
			continue
		}
		_ = os.RemoveAll(filepath.Join(c.Dir, name)) // a leftover; the next fetch of it starts over
	}
}
