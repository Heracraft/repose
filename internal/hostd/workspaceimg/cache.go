// Package workspaceimg is hostd's verified cache of Linux repose-workspace
// binaries for zero-restart guest hot-swaps (DECISIONS I-2096).
//
// Binaries are cached under <images-dir>/workspace/<version>-<arch>/repose-workspace
// with mode 0644 and are never executed on the host. On Apple Silicon Mac mini
// hosts (darwin/arm64), hostinfo.Arch() is "aarch64", which always resolves to
// the linux/arm64 guest asset.
package workspaceimg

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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

const (
	// BinaryName is the cached file name inside each <version>-<arch> directory.
	BinaryName = "repose-workspace"

	// DefaultStallWindow bounds how long a download may go with zero bytes read.
	DefaultStallWindow = 60 * time.Second

	// DefaultTries is the number of download attempts before giving up.
	DefaultTries = 3

	// DefaultRetryWait is the pause between retryable attempts.
	DefaultRetryWait = 2 * time.Second

	// MaxKeepVersions bounds steady-state version directories retained on disk.
	MaxKeepVersions = 2
)

// Cache stores verified Linux repose-workspace binaries on the host.
type Cache struct {
	// Dir is the workspace cache directory (e.g. filepath.Join(imagesDir, "workspace")).
	Dir string
	// HTTP is the client used to fetch binaries; nil uses a client with no
	// whole-request timeout (bounded by StallWindow and ctx).
	HTTP *http.Client
	// StallWindow, Tries, RetryWait tune download retries; zero takes defaults.
	StallWindow time.Duration
	Tries       int
	RetryWait   time.Duration
	Log         *slog.Logger

	mu       sync.Mutex
	inflight map[string]*inflightCall
	lastKey  string
	prevKey  string
	verified map[string]verifiedMeta
}

type inflightCall struct {
	done   chan struct{}
	path   string
	sha256 string
	err    error
}

type verifiedMeta struct {
	size   int64
	modNS  int64
	sha256 string
}

// ChecksumError reports a SHA-256 mismatch on a fetched workspace binary.
type ChecksumError struct {
	Got  string
	Want string
}

func (e *ChecksumError) Error() string {
	return fmt.Sprintf("workspace binary checksum mismatch: got %s, want %s", e.Got, e.Want)
}

// IsChecksum reports whether err is a SHA-256 mismatch.
func IsChecksum(err error) bool {
	var ce *ChecksumError
	return errors.As(err, &ce)
}

type statusError struct{ status int }

func (e *statusError) Error() string {
	return fmt.Sprintf("workspace binary download returned HTTP %d", e.status)
}

type stallError struct {
	after  int64
	window time.Duration
}

func (e *stallError) Error() string {
	return fmt.Sprintf("workspace binary download stalled for %s after %d bytes", e.window, e.after)
}

func (c *Cache) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return obs.Nop(obs.ComponentHostd)
}

func (c *Cache) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{}
}

func (c *Cache) stallWindow() time.Duration {
	if c.StallWindow > 0 {
		return c.StallWindow
	}
	return DefaultStallWindow
}

func (c *Cache) tries() int {
	if c.Tries > 0 {
		return c.Tries
	}
	return DefaultTries
}

func (c *Cache) retryWait() time.Duration {
	if c.RetryWait > 0 {
		return c.RetryWait
	}
	return DefaultRetryWait
}

// Key returns the directory name for a (version, arch) pair.
func Key(version, arch string) string {
	return version + "-" + arch
}

// BinaryPath returns the expected on-disk path for a (version, arch) pair.
func (c *Cache) BinaryPath(version, arch string) string {
	return filepath.Join(c.Dir, Key(version, arch), BinaryName)
}

// Ensure guarantees that the Linux guest binary for (manifest, hostArch) is
// cached and verified on disk, returning its path and lower-case hex SHA-256.
// Concurrent calls for the same (version, arch) deduplicate via single-flight.
// After storing a newly downloaded version, older directories are pruned so
// at most 2 version directories remain on disk.
func (c *Cache) Ensure(ctx context.Context, manifest workspaceupdate.Manifest, hostArch string) (string, string, error) {
	if c.Dir == "" {
		return "", "", errors.New("workspaceimg: cache Dir is empty")
	}
	if !workspaceupdate.ValidVersion(manifest.Version) {
		return "", "", fmt.Errorf("workspaceimg: invalid version %q", manifest.Version)
	}
	arch, asset, err := manifest.AssetForHostArch(hostArch)
	if err != nil {
		return "", "", err
	}
	wantSHA := strings.ToLower(strings.TrimSpace(asset.SHA256))
	if !workspaceupdate.ValidSHA256(wantSHA) {
		return "", "", fmt.Errorf("workspaceimg: invalid sha256 for %s", arch)
	}
	if asset.URL == "" {
		return "", "", fmt.Errorf("workspaceimg: empty url for %s", arch)
	}

	key := Key(manifest.Version, arch)
	finalPath := c.BinaryPath(manifest.Version, arch)

	if c.isVerifiedOnDisk(finalPath, wantSHA) {
		c.recordCurrent(key)
		return finalPath, wantSHA, nil
	}

	c.mu.Lock()
	if c.inflight == nil {
		c.inflight = map[string]*inflightCall{}
	}
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
			return cl.path, cl.sha256, cl.err
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	cl := &inflightCall{done: make(chan struct{})}
	c.inflight[key] = cl
	c.mu.Unlock()

	cl.path, cl.sha256, cl.err = c.fetchAndInstall(ctx, manifest.Version, arch, asset.URL, wantSHA)

	c.mu.Lock()
	delete(c.inflight, key)
	var keepCurrent, keepPrev string
	if cl.err == nil {
		keepCurrent, keepPrev = c.recordCurrentLocked(key)
	}
	c.mu.Unlock()
	close(cl.done)

	if cl.err == nil {
		if perr := c.Prune(keepCurrent, keepPrev); perr != nil {
			c.log().Warn("workspace binary cache prune failed", "event", "workspace_cache", "err", perr.Error())
		}
	}
	return cl.path, cl.sha256, cl.err
}

func (c *Cache) recordCurrent(key string) {
	c.mu.Lock()
	c.recordCurrentLocked(key)
	c.mu.Unlock()
}

func (c *Cache) recordCurrentLocked(key string) (current, prev string) {
	if c.lastKey != "" && c.lastKey != key {
		c.prevKey = c.lastKey
	}
	c.lastKey = key
	return c.lastKey, c.prevKey
}

func (c *Cache) isVerifiedOnDisk(path, wantSHA string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
		return false
	}
	c.mu.Lock()
	if c.verified != nil {
		if m, ok := c.verified[path]; ok && m.size == st.Size() && m.modNS == st.ModTime().UnixNano() && m.sha256 == wantSHA {
			c.mu.Unlock()
			return true
		}
	}
	c.mu.Unlock()

	got, err := hashFile(path)
	if err != nil || got != wantSHA {
		return false
	}
	c.mu.Lock()
	if c.verified == nil {
		c.verified = map[string]verifiedMeta{}
	}
	c.verified[path] = verifiedMeta{size: st.Size(), modNS: st.ModTime().UnixNano(), sha256: got}
	c.mu.Unlock()
	return true
}

func (c *Cache) fetchAndInstall(ctx context.Context, version, arch, rawURL, wantSHA string) (string, string, error) {
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return "", "", fmt.Errorf("workspaceimg: mkdir %s: %w", c.Dir, err)
	}
	key := Key(version, arch)
	finalDir := filepath.Join(c.Dir, key)
	finalPath := filepath.Join(finalDir, BinaryName)

	// Re-check disk after acquiring single-flight slot.
	if c.isVerifiedOnDisk(finalPath, wantSHA) {
		return finalPath, wantSHA, nil
	}

	tmpDir, err := os.MkdirTemp(c.Dir, ".tmp-"+key+"-*")
	if err != nil {
		return "", "", fmt.Errorf("workspaceimg: mkdirtemp: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	partPath := filepath.Join(tmpDir, BinaryName+".part")
	stagePath := filepath.Join(tmpDir, BinaryName)

	if err := c.downloadVerified(ctx, rawURL, partPath, wantSHA); err != nil {
		return "", "", err
	}
	if err := os.Chmod(partPath, 0o644); err != nil {
		return "", "", fmt.Errorf("workspaceimg: chmod: %w", err)
	}
	if err := os.Rename(partPath, stagePath); err != nil {
		return "", "", fmt.Errorf("workspaceimg: rename part: %w", err)
	}
	syncDir(tmpDir)

	_ = os.RemoveAll(finalDir)
	if err := os.Rename(tmpDir, finalDir); err != nil {
		return "", "", fmt.Errorf("workspaceimg: install dir: %w", err)
	}
	cleanupTmp = false
	syncDir(c.Dir)

	if st, err := os.Stat(finalPath); err == nil {
		c.mu.Lock()
		if c.verified == nil {
			c.verified = map[string]verifiedMeta{}
		}
		c.verified[finalPath] = verifiedMeta{size: st.Size(), modNS: st.ModTime().UnixNano(), sha256: wantSHA}
		c.mu.Unlock()
	}

	c.log().Info("workspace binary cached", "event", "workspace_cache", "version", version, "arch", arch)
	return finalPath, wantSHA, nil
}

func (c *Cache) downloadVerified(ctx context.Context, rawURL, partPath, wantSHA string) error {
	if strings.HasPrefix(rawURL, "file://") {
		return c.copyLocalVerified(strings.TrimPrefix(rawURL, "file://"), partPath, wantSHA)
	}
	tries := c.tries()
	var lastErr error
	for attempt := 0; attempt < tries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.retryWait()):
			}
		}
		err := c.fetchHTTPOnce(ctx, rawURL, partPath, wantSHA)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isRetryable(err) {
			return err
		}
	}
	return lastErr
}

func isRetryable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ce *ChecksumError
	if errors.As(err, &ce) {
		return false
	}
	var se *statusError
	if errors.As(err, &se) {
		return se.status == http.StatusTooManyRequests || se.status >= 500
	}
	return true
}

func (c *Cache) copyLocalVerified(srcPath, partPath, wantSHA string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("workspaceimg: open %s: %w", srcPath, err)
	}
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(partPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("workspaceimg: create part: %w", err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, workspaceupdate.MaxBinaryBytes+1))
	syncErr := dst.Sync()
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(partPath)
		return fmt.Errorf("workspaceimg: copy local: %w", copyErr)
	}
	if syncErr != nil {
		_ = os.Remove(partPath)
		return fmt.Errorf("workspaceimg: fsync: %w", syncErr)
	}
	if closeErr != nil {
		_ = os.Remove(partPath)
		return fmt.Errorf("workspaceimg: close: %w", closeErr)
	}
	if n == 0 || n > workspaceupdate.MaxBinaryBytes {
		_ = os.Remove(partPath)
		return fmt.Errorf("workspaceimg: invalid binary size %d", n)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != wantSHA {
		_ = os.Remove(partPath)
		return &ChecksumError{Got: got, Want: wantSHA}
	}
	return nil
}

func (c *Cache) fetchHTTPOnce(ctx context.Context, rawURL, partPath, wantSHA string) error {
	// Always start fresh on a checksum error or non-resumable attempt;
	// if partPath has bytes from a previous stall, attempt Range resume.
	var offset int64
	if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() && st.Size() > 0 && st.Size() <= workspaceupdate.MaxBinaryBytes {
		offset = st.Size()
	}

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("workspaceimg: request: %w", err)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("workspaceimg: http get: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	resumed := false
	switch resp.StatusCode {
	case http.StatusOK:
		offset = 0
	case http.StatusPartialContent:
		if offset > 0 {
			resumed = true
		} else {
			offset = 0
		}
	case http.StatusRequestedRangeNotSatisfiable:
		_ = os.Remove(partPath)
		return errors.New("workspaceimg: range not satisfiable")
	default:
		return &statusError{status: resp.StatusCode}
	}

	flags := os.O_CREATE | os.O_WRONLY
	if !resumed {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return fmt.Errorf("workspaceimg: open part: %w", err)
	}

	h := sha256.New()
	if resumed {
		if err := hashFilePrefix(h, partPath, offset); err != nil {
			_ = f.Close()
			_ = os.Remove(partPath)
			return fmt.Errorf("workspaceimg: hash prefix: %w", err)
		}
	}

	win := c.stallWindow()
	var stalled atomicBool
	timer := time.AfterFunc(win, func() {
		stalled.Set(true)
		cancel()
	})
	defer timer.Stop()

	buf := make([]byte, 32*1024)
	total := offset
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			timer.Reset(win)
			total += int64(n)
			if total > workspaceupdate.MaxBinaryBytes {
				_ = f.Close()
				_ = os.Remove(partPath)
				return fmt.Errorf("workspaceimg: binary exceeds %d bytes", workspaceupdate.MaxBinaryBytes)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return fmt.Errorf("workspaceimg: write part: %w", werr)
			}
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			if stalled.Get() {
				return &stallError{after: total, window: win}
			}
			return fmt.Errorf("workspaceimg: read body: %w", rerr)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("workspaceimg: fsync: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("workspaceimg: close part: %w", err)
	}
	if total == 0 {
		_ = os.Remove(partPath)
		return errors.New("workspaceimg: empty binary downloaded")
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != wantSHA {
		_ = os.Remove(partPath)
		return &ChecksumError{Got: got, Want: wantSHA}
	}
	return nil
}

// Prune removes cached version directories other than keepCurrent and keepPrev,
// and ensures at most MaxKeepVersions (2) version directories remain on disk.
// Stale temp directories older than 1 hour are also cleaned up.
func (c *Cache) Prune(keepCurrent, keepPrev string) error {
	if c.Dir == "" {
		return nil
	}
	entries, err := os.ReadDir(c.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	keep := map[string]bool{}
	if keepCurrent != "" {
		keep[keepCurrent] = true
	}
	if keepPrev != "" {
		keep[keepPrev] = true
	}

	type dirEntry struct {
		name  string
		mtime time.Time
	}
	var kept []dirEntry
	var others []dirEntry
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(name, ".tmp-") {
			if info, ierr := e.Info(); ierr == nil && time.Since(info.ModTime()) > time.Hour {
				_ = os.RemoveAll(filepath.Join(c.Dir, name))
			}
			continue
		}
		var mt time.Time
		if info, ierr := e.Info(); ierr == nil {
			mt = info.ModTime()
		}
		if keep[name] {
			kept = append(kept, dirEntry{name: name, mtime: mt})
		} else {
			others = append(others, dirEntry{name: name, mtime: mt})
		}
	}

	// If fewer than MaxKeepVersions are explicitly named (e.g. first fetch after
	// hostd restart where keepPrev is empty), preserve the newest remaining
	// directory up to MaxKeepVersions total.
	if len(kept) < MaxKeepVersions && len(others) > 0 {
		sort.Slice(others, func(i, j int) bool {
			return others[i].mtime.After(others[j].mtime)
		})
		need := MaxKeepVersions - len(kept)
		if need > len(others) {
			need = len(others)
		}
		others = others[need:]
	}

	var firstErr error
	for _, d := range others {
		p := filepath.Join(c.Dir, d.name)
		if err := os.RemoveAll(p); err != nil && firstErr == nil {
			firstErr = err
		}
		c.mu.Lock()
		delete(c.verified, filepath.Join(p, BinaryName))
		c.mu.Unlock()
	}
	return firstErr
}

type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (a *atomicBool) Set(v bool) {
	a.mu.Lock()
	a.v = v
	a.mu.Unlock()
}

func (a *atomicBool) Get() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashFilePrefix(dst io.Writer, path string, n int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	copied, err := io.CopyN(dst, f, n)
	if err != nil {
		return err
	}
	if copied != n {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
