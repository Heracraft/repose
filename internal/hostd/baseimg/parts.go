package baseimg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/hostd/basedisk"
	"github.com/heracraft/repose/internal/hostd/state"
)

const (
	partsPoll = 200 * time.Millisecond
	// bootLead is how much of a boot's blocks may still be on their way when
	// a machine starts: it reads them about in the order they come. A guest
	// has a minute to answer, so a slow line waits here and not there.
	bootLead = 30 * time.Second
	// partsDead is how long a server may give no answer before the image
	// comes the plain way. By then it was killed and started again.
	partsDead = time.Minute
	// partsTend is how often a server is looked after, and partsHung after
	// how many looks without an answer it is killed: 14 s.
	partsTend = 2 * time.Second
	partsHung = 7
)

// partsOn is whether spec's image may come in parts to this host now.
func (c *Cache) partsOn(spec Spec) bool {
	return c.Parts != nil && spec.Blocks.URL != "" && (c.PartsOff == nil || !c.PartsOff()) && (c.Newest() == "" || c.Arriving(spec.Version))
}

// Arriving reports whether version's image is here in part, with a server
// that fetches the rest.
func (c *Cache) Arriving(version string) bool {
	if c.Parts == nil || !ValidVersion(version) || c.Has(version) {
		return false
	}
	st, err := c.Parts.Status(c.life(), c.BundleDir(version))
	return err == nil && st.Phase != basedisk.Failed
}

// serving reports whether a machine still reads version's partial image from
// a server: while one does, a warm-up never gives up permanently on a proxy or
// captive portal's wrong answer. When Status fails (a brief restart or hang),
// the on-disk disks record answers instead.
func (c *Cache) serving(version string) bool {
	if c.Parts == nil || !ValidVersion(version) || c.Has(version) {
		return false
	}
	dir := c.BundleDir(version)
	st, err := c.Parts.Status(c.life(), dir)
	if err == nil {
		return st.Disks > 0
	}
	return c.Parts.HasDisks(dir)
}

// Whole waits until all of version is here, or its line has brought nothing
// for a minute.
func (c *Cache) Whole(ctx context.Context, version string) error {
	for !c.Has(version) {
		c.mu.Lock()
		cl := c.inflight[c.Key(version)]
		c.mu.Unlock()
		if cl == nil {
			if c.Has(version) {
				return nil
			}
			return errors.New("the base image does not arrive")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-cl.over:
			if cl.err != nil {
				return cl.err
			}
		case <-time.After(time.Second):
			if q := time.Duration(cl.quiet.Load()) * time.Second; q >= runQuiet {
				return &basefetch.StallError{Window: q}
			}
		}
	}
	return nil
}

// Adopt goes on with the images a server was fetching when hostd stopped.
func (c *Cache) Adopt() {
	if c.Parts == nil {
		return
	}
	ents, err := os.ReadDir(c.Dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		version, ok := strings.CutSuffix(e.Name(), "-"+c.Arch)
		if !ok {
			continue
		}
		on, err := c.Parts.Resume(c.life(), c.BundleDir(version))
		if !on && err == nil {
			continue
		}
		if err != nil {
			c.log().Error("the server of an arriving base image did not start; tried again", "event", "base_image_fetch", "base_version", version, "err", err.Error())
		} else {
			c.log().Info("base image goes on arriving", "event", "base_image_fetch", "base_version", version)
		}
		c.tend(version)
	}
}

// tend looks after the server of version's image for as long as there is one,
// whatever becomes of the fetch: a machine may read from it. One that ended is
// started and one that hangs is killed, which starts it too.
func (c *Cache) tend(version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tended[version] {
		return
	}
	if c.tended == nil {
		c.tended = map[string]bool{}
	}
	c.tended[version] = true
	dir := c.BundleDir(version)
	log := c.log().With("base_version", version)
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.tended, version)
			c.mu.Unlock()
			if c.Has(version) {
				// The api may name a newer base by now, and nobody would
				// record this one.
				c.noteCached(version)
			}
			if on, err := c.Parts.Resume(c.life(), dir); on && err == nil && c.life().Err() == nil {
				c.tend(version) // a fetch of it began again just now
			}
		}()
		wait := c.PartsTend
		if wait <= 0 {
			wait = partsTend
		}
		heard := time.Now()
		for {
			select {
			case <-c.life().Done():
				return
			case <-time.After(wait):
			}
			on, err := c.Parts.Resume(c.life(), dir)
			if err == nil && !on {
				return
			}
			if _, serr := c.Parts.Status(c.life(), dir); serr == nil {
				heard = time.Now()
			} else if err == nil && time.Since(heard) > partsHung*wait {
				log.Error("the server of a base image gives no answer; it is killed and starts again", "event", "base_image_fetch")
				if err := c.Parts.Kill(c.life(), dir); err != nil {
					log.Error("the server of a base image was not killed", "event", "base_image_fetch", "err", err.Error())
				}
				heard = time.Now()
			}
		}
	}()
}

// fetchParts has a server fetch spec's image. It lets runs go on as soon as a
// machine can start, and returns when the image is whole. An error means the
// image has to come the plain way.
func (c *Cache) fetchParts(ctx context.Context, spec Spec, cl *call) (Bundle, error) {
	dir, start := c.BundleDir(spec.Version), c.now()
	log := c.log().With("base_version", spec.Version, "arch", c.Arch)
	if err := c.room(cl, partsRoom-fileSize(filepath.Join(dir, basedisk.PartialFile))); err != nil {
		return Bundle{}, err
	}
	src := func(s Source) basefetch.Source { return basefetch.Source{URL: s.URL, SHA256: s.SHA256} }
	err := c.Parts.Start(ctx, dir, basedisk.Config{Version: spec.Version, Kernel: src(spec.Kernel), Initrd: src(spec.Initrd), Rootfs: src(spec.Rootfs),
		Blocks: src(spec.Blocks), Files: [3]string{KernelFile, InitrdFile, RootfsFile}, StateDir: c.StateDir})
	if err != nil {
		return Bundle{}, err
	}
	c.tend(spec.Version)
	log.Info("fetching base image in parts", "event", "base_image_fetch")
	usable := false
	heard := time.Now()
	for !c.Has(spec.Version) {
		select {
		case <-ctx.Done():
			c.giveUpParts(dir)
			return Bundle{}, ctx.Err()
		case <-time.After(partsPoll):
		}
		st, err := c.Parts.Status(ctx, dir)
		if err != nil {
			if time.Since(heard) > partsDead {
				return Bundle{}, err
			}
			continue
		}
		heard = time.Now()
		if st.Phase == basedisk.Failed {
			if st.Reason == "disk" {
				return Bundle{}, &basefetch.DiskError{Err: basedisk.ErrFailed}
			}
			return Bundle{}, basedisk.ErrFailed
		}
		cl.quiet.Store(int64(st.Quiet / time.Second))
		if st.Quiet < 10*time.Second {
			c.heard.Store(time.Now().Unix())
		}
		if st.BootAll > 0 {
			// What a run waits for is what a boot reads. One that waits after
			// that waits for all of it.
			done, all := st.BootDone, st.BootAll
			if usable {
				done, all = st.Done, st.All
			}
			cl.done.Store(done)
			cl.total.Store(all)
			cl.sized.Store(true)
		}
		if !usable && st.Phase == basedisk.Arriving && st.BootIn >= 0 && st.BootIn <= bootLead {
			usable = true
			close(cl.usable)
			log.Info("a machine can start on the base image", "event", "base_image_fetch", "duration_ms", c.now().Sub(start).Milliseconds())
		}
	}
	bytes := dirBytes(dir)
	if c.Store != nil {
		r := &state.BaseImage{Key: c.Key(spec.Version), Version: spec.Version, Arch: c.Arch, Bytes: bytes, FetchedAt: c.now().UTC(), Digests: spec.digests()}
		if err := c.Store.PutBaseImage(r); err != nil {
			log.Warn("base image record not written", "event", "base_image_fetch", "err", err.Error())
		}
	}
	dur := c.now().Sub(start)
	if m := c.Metrics; m != nil {
		m.BaseImageFetchDuration.Observe(dur.Seconds())
	}
	c.publish()
	log.Info("base image fetched", "event", "base_image_fetch", "bytes", bytes, "duration_ms", dur.Milliseconds(), "parts", true)
	return c.Paths(spec.Version), nil
}

// partsRoom is about what an image takes, for the check before its size is
// known.
const partsRoom = 3_500_000_000

// giveUpParts removes an image a newer one replaced before a machine used
// it. When hostd itself stops, the server goes on.
func (c *Cache) giveUpParts(dir string) {
	if c.life().Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.life()), 20*time.Second)
	defer cancel()
	if st, err := c.Parts.Status(ctx, dir); err == nil && st.Disks > 0 || err != nil && c.Parts.HasDisks(dir) {
		return // a machine reads it: it is finished
	}
	c.Parts.Forget(ctx, dir)
	if _, err := os.Stat(filepath.Join(dir, basedisk.ConfigFile)); errors.Is(err, os.ErrNotExist) {
		_ = os.RemoveAll(dir) // GC does not know it
	}
}
