package app

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// poolEnv is where the x86 installer says the thin pool is a file.
const poolEnv = "/etc/repose/pool.env"

// poolFile reads the state of the disk under the pool's file, nil when the
// pool has a device of its own (DECISIONS I-2722). The file starts empty
// and grows with what the machines write, so the pool can have room that
// its disk does not.
func poolFile(env string) func() (free, unwritten uint64, ok bool) {
	b, err := os.ReadFile(env)
	if err != nil {
		return nil
	}
	path := ""
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "REPOSE_POOL_FILE="); ok {
			path = strings.TrimSpace(v)
		}
	}
	if path == "" {
		return nil
	}
	return func() (uint64, uint64, bool) {
		fi, err := os.Stat(path)
		if err != nil {
			return 0, 0, false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		var fs unix.Statfs_t
		if !ok || unix.Statfs(filepath.Dir(path), &fs) != nil {
			return 0, 0, false
		}
		var unwritten uint64
		if have := uint64(st.Blocks) * 512; uint64(fi.Size()) > have {
			unwritten = uint64(fi.Size()) - have
		}
		return fs.Bavail * uint64(fs.Bsize), unwritten, true
	}
}
