//go:build !windows

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// strictPrivateDir verifies path is a real directory (not a symlink) owned by
// the current UID with mode 0700 (no group/other access).
func strictPrivateDir(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// maxSockNameReserve is the byte headroom reserved inside a PrivateSockDir for
// socket filenames like "/w-deadbeef-1234.sock" or "/v-deadbeef-1234.sock".
const maxSockNameReserve = 28

func sanitizeSockPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return "rp"
	}
	for _, r := range prefix {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return "rp"
		}
	}
	return prefix
}

// privateSockDir creates and verifies a short 0700 directory owned by the
// current user with enough headroom for Unix socket filenames within
// sunPathMax() (103 on macOS/BSD, 107 on Linux).
func privateSockDir(prefix string) (string, error) {
	prefix = sanitizeSockPrefix(prefix)
	pid := os.Getpid()
	uid := os.Getuid()
	maxDirLen := sunPathMax() - maxSockNameReserve

	var candidates []string
	addParent := func(parent string) {
		parent = strings.TrimRight(parent, "/")
		if parent == "" || !filepath.IsAbs(parent) || strings.ContainsAny(parent, ": \t\r\n\"") {
			return
		}
		if !privateDir(parent) {
			return
		}
		candidates = append(candidates, filepath.Join(parent, fmt.Sprintf("%s-%d", prefix, pid)))
	}

	if goos() == "darwin" {
		addParent(os.Getenv("TMPDIR"))
		addParent(os.Getenv("XDG_RUNTIME_DIR"))
	} else {
		addParent(os.Getenv("XDG_RUNTIME_DIR"))
		addParent(os.Getenv("TMPDIR"))
	}
	candidates = append(candidates, fmt.Sprintf("/tmp/%s-%d-%d", prefix, uid, pid))

	var lastErr error
	for _, dir := range candidates {
		if len(dir) > maxDirLen || strings.ContainsAny(dir, ": \t\r\n\"") {
			lastErr = fmt.Errorf("socket directory %q exceeds sun_path budget", dir)
			continue
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			if !errors.Is(err, os.ErrExist) {
				lastErr = err
				continue
			}
			// Never follow a pre-existing symlink before calling Chmod.
			fi, lerr := os.Lstat(dir)
			if lerr != nil || !fi.IsDir() {
				lastErr = fmt.Errorf("socket directory %q exists and is not a real directory", dir)
				continue
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || int(st.Uid) != uid {
				lastErr = fmt.Errorf("socket directory %q is not owned by current user", dir)
				continue
			}
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			lastErr = err
			continue
		}
		if !strictPrivateDir(dir) {
			lastErr = fmt.Errorf("socket directory %q failed ownership/permission check", dir)
			continue
		}
		return dir, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no usable private socket directory")
	}
	return "", lastErr
}

// sweepStaleSockDirs removes leftover <prefix>-<oldpid> (and /tmp/<prefix>-<uid>-<oldpid>)
// directories owned by the current user whose creator process no longer exists (ESRCH).
func sweepStaleSockDirs(prefix string) {
	prefix = sanitizeSockPrefix(prefix)
	selfPID := os.Getpid()
	uid := os.Getuid()

	seen := map[string]bool{}
	var parents []struct {
		dir      string
		withUID  bool
	}
	add := func(dir string, withUID bool) {
		dir = strings.TrimRight(dir, "/")
		if dir == "" || !filepath.IsAbs(dir) || seen[dir] {
			return
		}
		seen[dir] = true
		parents = append(parents, struct {
			dir     string
			withUID bool
		}{dir: dir, withUID: withUID})
	}
	add(os.Getenv("XDG_RUNTIME_DIR"), false)
	add(os.Getenv("TMPDIR"), false)
	add("/tmp", true)

	uidPrefix := fmt.Sprintf("%s-%d-", prefix, uid)
	plainPrefix := prefix + "-"

	for _, p := range parents {
		entries, err := os.ReadDir(p.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			var pidStr string
			var ok bool
			if p.withUID {
				pidStr, ok = strings.CutPrefix(name, uidPrefix)
			} else {
				pidStr, ok = strings.CutPrefix(name, plainPrefix)
			}
			if !ok || pidStr == "" {
				continue
			}
			pid, err := strconv.Atoi(pidStr)
			if err != nil || pid <= 0 || pid == selfPID {
				continue
			}
			full := filepath.Join(p.dir, name)
			fi, err := os.Lstat(full)
			if err != nil || !fi.IsDir() {
				continue
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || int(st.Uid) != uid {
				continue
			}
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				_ = os.RemoveAll(full)
			}
		}
	}
}
