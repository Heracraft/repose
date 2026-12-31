package layerimg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// AgentCache holds verified signed per-agent packs under Dir
// (<dir>/<agent>-<version>-<arch>/), checked as they stream from HTTP.
// Nothing downloaded ever executes on the host (DECISIONS I-2777).
type AgentCache struct {
	Dir  string
	Arch string // amd64 or arm64
	Keys []string
	HTTP *http.Client

	mu sync.Mutex
}

func (c *AgentCache) dir(agent, v string) string {
	return filepath.Join(c.Dir, agent+"-"+v+"-"+c.Arch)
}

// Ensure returns the verified agent release for (agent, v), downloading from
// url if not already cached on disk.
func (c *AgentCache) Ensure(ctx context.Context, agent, v, url string) (*layer.AgentRelease, error) {
	if !layer.ValidAgentName(agent) || !layer.ValidAgentVersion(v) {
		return nil, fmt.Errorf("agent pack %q %q", agent, v)
	}
	have := func() *layer.AgentRelease {
		if r, err := layer.OpenAgentRelease(c.dir(agent, v), c.Keys); err == nil &&
			r.Manifest.Agent == agent && r.Manifest.Version == v && r.Manifest.Arch == c.Arch {
			return r
		}
		return nil
	}
	if r := have(); r != nil {
		return r, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := have(); r != nil {
		return r, nil
	}
	if url == "" {
		return nil, fmt.Errorf("agent pack %s %s is not cached and has no url", agent, v)
	}
	if err := c.fetch(ctx, agent, v, url); err != nil {
		return nil, fmt.Errorf("agent pack %s %s: %w", agent, v, err)
	}
	return layer.OpenAgentRelease(c.dir(agent, v), c.Keys)
}

func (c *AgentCache) fetch(ctx context.Context, agent, v, url string) error {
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
	p, err := layer.OpenAgentPack(&touched{res.Body, quiet}, c.Keys)
	if err != nil {
		return err
	}
	defer p.Close()
	if p.Manifest.Agent != agent || p.Manifest.Version != v || p.Manifest.Arch != c.Arch {
		return fmt.Errorf("pack is %s %s for %s", p.Manifest.Agent, p.Manifest.Version, p.Manifest.Arch)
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
			return fmt.Errorf("pack lacks %s", f.Path)
		}
	}
	if err := errors.Join(
		os.WriteFile(filepath.Join(tmp, "agent-manifest.sig"), []byte(p.Sig), 0o644),
		os.WriteFile(filepath.Join(tmp, "agent-manifest.json"), p.Raw, 0o644),
		os.Chmod(tmp, 0o755),
	); err != nil {
		return err
	}
	_ = os.RemoveAll(c.dir(agent, v))
	return os.Rename(tmp, c.dir(agent, v))
}

// FullPack returns a cached full (zero-delta) pack file path, size, and SHA-256
// for r so hostd can stream the exact same compressed pack from the OS page
// cache to many concurrent guests without re-compressing 250 MiB+ per guest.
func (c *AgentCache) FullPack(r *layer.AgentRelease) (path string, size int64, sha string, err error) {
	packPath := filepath.Join(r.Dir, "full.pack")
	shaPath := filepath.Join(r.Dir, "full.sha256")
	readCached := func() (bool, int64, string) {
		st, err := os.Stat(packPath)
		if err != nil || st.Size() <= 0 {
			return false, 0, ""
		}
		b, err := os.ReadFile(shaPath)
		s := strings.TrimSpace(string(b))
		if err != nil || !layer.ValidSHA(s) {
			return false, 0, ""
		}
		return true, st.Size(), s
	}
	if ok, sz, s := readCached(); ok {
		return packPath, sz, s, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok, sz, s := readCached(); ok {
		return packPath, sz, s, nil
	}
	tmp, err := os.CreateTemp(r.Dir, ".full-*")
	if err != nil {
		return "", 0, "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	h := sha256.New()
	if err := r.WritePack(io.MultiWriter(tmp, h), nil); err != nil {
		return "", 0, "", err
	}
	st, err := tmp.Stat()
	if err != nil {
		return "", 0, "", err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, "", err
	}
	s := hex.EncodeToString(h.Sum(nil))
	if err := os.Rename(tmpPath, packPath); err != nil {
		return "", 0, "", err
	}
	cleanup = false
	if err := os.WriteFile(shaPath, []byte(s+"\n"), 0o644); err != nil {
		return "", 0, "", err
	}
	return packPath, st.Size(), s, nil
}

// Drop removes a cached agent release whose content failed verification.
func (c *AgentCache) Drop(agent, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if layer.ValidAgentName(agent) && layer.ValidAgentVersion(v) {
		_ = os.RemoveAll(c.dir(agent, v))
	}
}

// Keep prunes cached agent releases not named in wanted ("<agent>-<version>").
func (c *AgentCache) Keep(wanted func() []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ws := wanted()
	d, err := os.ReadDir(c.Dir)
	if err != nil {
		return
	}
	suffix := "-" + c.Arch
	for _, e := range d {
		name := e.Name()
		if strings.HasPrefix(name, ".new-") || strings.HasPrefix(name, ".pack-") {
			_ = os.RemoveAll(filepath.Join(c.Dir, name))
			continue
		}
		key, ok := strings.CutSuffix(name, suffix)
		if !ok || !slices.Contains(ws, key) {
			_ = os.RemoveAll(filepath.Join(c.Dir, name))
		}
	}
}
