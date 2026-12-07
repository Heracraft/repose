//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// privateDir is whether path is a real directory, not a link, that this
// user owns and nobody else can write.
func privateDir(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
