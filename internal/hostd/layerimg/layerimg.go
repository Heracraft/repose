// Package layerimg is hostd's cache of signed core layers (DECISIONS
// I-2688). A pack is checked while it is read: its manifest against the
// trusted keys, each content against its hash. Nothing of it runs on the
// host.
package layerimg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/layer"
)

const (
	// stall is how long a download may bring nothing, whole how long it
	// may take in all.
	stall = 60 * time.Second
	whole = 30 * time.Minute
)

// Cache holds layers under Dir, one directory a version.
type Cache struct {
	Dir  string
	Arch string // amd64 or arm64: the guests'
	Keys []string
	HTTP *http.Client

	mu sync.Mutex

	fmu      sync.Mutex // apart from mu, which a download holds
	features map[string][]string
}

func (c *Cache) dir(v string) string { return filepath.Join(c.Dir, v+"-"+c.Arch) }

// Ensure returns version v, from the disk or from url.
func (c *Cache) Ensure(ctx context.Context, v, url string) (*layer.Release, error) {
	if !layer.ValidVersion(v) {
		return nil, fmt.Errorf("layer version %q", v)
	}
	have := func() *layer.Release {
		if r, err := layer.OpenRelease(c.dir(v), c.Keys); err == nil && r.Manifest.Version == v && r.Manifest.Arch == c.Arch {
			return r
		}
		return nil
	}
	if r := have(); r != nil { // the way back does not wait for a download
		return r, nil
	}
	c.mu.Lock() // one download at a time: a host needs one or two versions
	defer c.mu.Unlock()
	if r := have(); r != nil {
		return r, nil
	}
	if url == "" {
		return nil, fmt.Errorf("layer %s is not here and has no address", v)
	}
	if err := c.fetch(ctx, v, url); err != nil {
		return nil, fmt.Errorf("layer %s: %w", v, err)
	}
	return layer.OpenRelease(c.dir(v), c.Keys)
}

func (c *Cache) fetch(ctx context.Context, v, url string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, whole)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	cl := c.HTTP
	if cl == nil {
		cl = http.DefaultClient
	}
	quiet := time.AfterFunc(stall, cancel)
	defer quiet.Stop()
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download answers %d", res.StatusCode)
	}
	p, err := layer.OpenPack(&touched{res.Body, quiet}, c.Keys)
	if err != nil {
		return err
	}
	defer p.Close()
	if p.Manifest.Version != v || p.Manifest.Arch != c.Arch {
		return fmt.Errorf("the pack is %s for %s", p.Manifest.Version, p.Manifest.Arch)
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(c.Dir, ".new-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.Mkdir(filepath.Join(tmp, "blobs"), 0o755); err != nil {
		return err
	}
	got := map[string]bool{}
	for {
		var f *os.File
		sha, err := p.Next(func(sha string) (io.Writer, error) {
			var err error
			f, err = os.OpenFile(filepath.Join(tmp, "blobs", sha), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			return f, err
		})
		if errors.Is(err, io.EOF) {
			break
		}
		if f != nil {
			err = errors.Join(err, f.Sync(), f.Close())
		}
		if err != nil {
			return err
		}
		got[sha] = true
	}
	for _, f := range p.Manifest.Files {
		if f.SHA != "" && !got[f.SHA] {
			return fmt.Errorf("the pack lacks %s", f.Path)
		}
	}
	if err := errors.Join(
		os.WriteFile(filepath.Join(tmp, "manifest.sig"), []byte(p.Sig), 0o644),
		os.WriteFile(filepath.Join(tmp, "manifest.json"), p.Raw, 0o644),
		os.Chmod(tmp, 0o755)); err != nil {
		return err
	}
	_ = os.RemoveAll(c.dir(v))
	return os.Rename(tmp, c.dir(v))
}

type touched struct {
	r io.Reader
	t *time.Timer
}

func (t *touched) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if n > 0 {
		t.t.Reset(stall)
	}
	return n, err
}

// Features are the words of a version that is on the disk; none for one that
// is not.
func (c *Cache) Features(v string) []string {
	if !layer.ValidVersion(v) {
		return nil
	}
	c.fmu.Lock()
	defer c.fmu.Unlock()
	if f, ok := c.features[v]; ok {
		return f
	}
	r, err := layer.OpenRelease(c.dir(v), c.Keys)
	if err != nil {
		return nil
	}
	if c.features == nil || len(c.features) > 32 {
		c.features = map[string][]string{}
	}
	c.features[v] = r.Manifest.Features
	return r.Manifest.Features
}

// Drop removes a version whose content is damaged; the next Ensure brings it
// again.
func (c *Cache) Drop(v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if layer.ValidVersion(v) {
		_ = os.RemoveAll(c.dir(v))
	}
}

// Keep removes every version wanted does not name, and what a cut download
// left. It waits for a download, and asks wanted after that.
func (c *Cache) Keep(wanted func() []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	vs := wanted()
	d, err := os.ReadDir(c.Dir)
	if err != nil {
		return
	}
	for _, e := range d {
		if v, ok := strings.CutSuffix(e.Name(), "-"+c.Arch); ok && slices.Contains(vs, v) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(c.Dir, e.Name()))
	}
}
