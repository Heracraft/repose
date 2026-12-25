//go:build unix

package machost

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxSymlinkHops = 40

// CanPass reports whether uid (group gid) may search a directory or
// execute a file described by st: the owner's, the group's or everyone's
// x bit, whichever applies. Root passes everywhere.
func CanPass(st os.FileInfo, uid, gid int) bool {
	if uid == 0 {
		return true
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	mode := st.Mode().Perm()
	switch {
	case int(sys.Uid) == uid:
		return mode&0o100 != 0
	case int(sys.Gid) == gid:
		return mode&0o010 != 0
	default:
		return mode&0o001 != 0
	}
}

// Unreachable returns the first existing directory on the way to path
// (path included, when it is a directory) that uid (group gid) cannot
// pass through, or "" when every existing directory lets it pass.
// A directory not created yet is not checked.
func Unreachable(path string, uid, gid int) string {
	if path == "" || uid == 0 {
		return ""
	}
	p := filepath.Clean(path)
	for {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			if !CanPass(st, uid, gid) {
				return p
			}
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		p = parent
	}
}

func splitPathComponents(p string) []string {
	var out []string
	for _, part := range strings.Split(p, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		out = append(out, part)
	}
	return out
}

// UnreachableExecutable returns the first path blocking uid (group gid)
// from reaching and running the executable at path, or "" when reachable.
// It walks every directory traversed along path and across any symlink hops
// (such as current -> versions/<v>, including multi-hop symlink chains) and
// checks the final executable itself (DECISIONS I-2735).
func UnreachableExecutable(path string, uid, gid int) string {
	if path == "" || uid == 0 {
		return ""
	}
	built := "."
	if filepath.IsAbs(path) {
		built = string(os.PathSeparator)
	}
	if st, err := os.Stat(built); err == nil && st.IsDir() && !CanPass(st, uid, gid) {
		return built
	}
	parts := splitPathComponents(path)
	hops := 0
	for len(parts) > 0 {
		comp := parts[0]
		parts = parts[1:]
		if comp == ".." {
			built = filepath.Dir(built)
			if st, err := os.Stat(built); err == nil && st.IsDir() && !CanPass(st, uid, gid) {
				return built
			}
			continue
		}
		next := filepath.Join(built, comp)
		lst, err := os.Lstat(next)
		if err != nil {
			return ""
		}
		if lst.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return ""
			}
			target, err := os.Readlink(next)
			if err != nil {
				return ""
			}
			tparts := splitPathComponents(target)
			if filepath.IsAbs(target) {
				built = string(os.PathSeparator)
			}
			parts = append(tparts, parts...)
			continue
		}
		built = next
		if len(parts) == 0 {
			if !CanPass(lst, uid, gid) {
				return built
			}
			return ""
		}
		if lst.IsDir() && !CanPass(lst, uid, gid) {
			return built
		}
	}
	if st, err := os.Stat(built); err == nil && !CanPass(st, uid, gid) {
		return built
	}
	return ""
}
