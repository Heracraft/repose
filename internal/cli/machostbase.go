//go:build !desktopd

package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/basefetch"
)

// macBase is the first machine's Ubuntu, on its way while `repose host add`
// logs in, asks for the password and installs (DECISIONS I-2676). It goes
// into the user's cache, where nothing trusts it: hostd copies it into files
// of its own, checks what it wrote, and downloads the rest. Nothing is said
// about it, and no failure of it is one of the command's; hostd does the
// whole download then.
type macBase struct {
	dir  string
	gate basefetch.Gate
	halt sync.Once
	stop chan struct{}
	end  context.CancelFunc
	done chan struct{}
}

// macBaseDir is where the early download goes; "" without a cache directory.
func macBaseDir() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cache, "repose", "base")
}

// startMacBase begins the download, once a command.
func (e *Env) startMacBase(ctx context.Context) {
	dir := macBaseDir()
	if e.macBase != nil || dir == "" {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	b := &macBase{dir: dir, stop: make(chan struct{}), end: cancel, done: make(chan struct{})}
	e.macBase = b
	hc, api := e.httpClient, e.Cfg.APIURL
	if api == "" {
		api = defaultAPIURL
	}
	if runtime.GOOS == "darwin" {
		// A Mac at its defaults sleeps in the middle of a long download.
		awake := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
		if awake.Start() == nil {
			go func() { _ = awake.Wait() }()
		}
	}
	go func() {
		defer close(b.done)
		base, err := basefetch.Public(ctx, hc, api, "arm64")
		if err != nil {
			return
		}
		f := &basefetch.Fetcher{Hold: b.gate.Hold, Stop: b.stop}
		_ = f.Seed(ctx, base, dir, func(missing int64) bool {
			// Here and once more in hostd's files, and the first machine's.
			free := macFreeBytes(filepath.Dir(dir))
			return free > 2*missing+4_000_000_000
		})
	}()
}

var macFreeBytes = func(dir string) int64 {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// pause gives the line to something the user waits for, until the function
// it returns runs.
func (b *macBase) pause() func() {
	if b == nil {
		return func() {}
	}
	b.gate.Set(false)
	return func() { b.gate.Set(true) }
}

// handOver ends the download, with up to two seconds for the pieces that are
// on their way, so that hostd does not ask for them again.
func (b *macBase) handOver() {
	if b == nil {
		return
	}
	b.halt.Do(func() { close(b.stop) })
	select {
	case <-b.done:
	case <-time.After(2 * time.Second):
	}
	b.end()
	<-b.done
}

// info is what hostd reads to find the download.
func (b *macBase) info() []byte {
	if b == nil {
		return nil
	}
	j, _ := json.Marshal(basefetch.SeedInfo{Dir: b.dir, UID: os.Getuid()})
	return append(j, '\n')
}

// sweepMacBase removes a download whose `repose host add` was given up a day
// ago: 3 GB nobody would find.
func sweepMacBase() {
	dir := macBaseDir()
	if st, err := os.Stat(dir); err == nil && time.Since(st.ModTime()) > 24*time.Hour {
		_ = os.RemoveAll(dir)
	}
}
