package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// isUnderDir reports whether path resolves to root or a descendant of root,
// using cleaned absolute paths with a directory-separator boundary so /tmp2
// does not match /tmp.
func isUnderDir(path, root string) bool {
	cleanPath, err := filepath.Abs(path)
	if err != nil {
		cleanPath = filepath.Clean(path)
	}
	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		cleanRoot = filepath.Clean(root)
	}
	if cleanPath == cleanRoot {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(cleanRoot, sep) {
		cleanRoot += sep
	}
	return strings.HasPrefix(cleanPath, cleanRoot)
}

// resolveExistingAncestor resolves symlinks on the longest existing ancestor
// of path and re-joins any non-existent trailing path segments. This lets
// paths like /var/folders/.../.config/repose match /private/var/folders/...
// on macOS even before the leaf directories are created.
func resolveExistingAncestor(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	cur := abs
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// initialTempDir records os.TempDir() at package init so tests that narrow
// TMPDIR after creating a temp HOME (e.g. TestControlPathBindsUnderALongHome)
// still pass the test-isolation check while real home directories always fail.
var initialTempDir = os.TempDir()

// isUnderTempDir reports whether dir lies inside os.TempDir(), the temp root
// at process start, or /tmp on non-Windows systems (matching symlink-resolved
// ancestors such as /var -> /private/var and /tmp -> /private/tmp on macOS).
func isUnderTempDir(dir string) bool {
	roots := []string{os.TempDir(), initialTempDir}
	if runtime.GOOS != "windows" {
		roots = append(roots, "/tmp")
	}
	resolvedDir := resolveExistingAncestor(dir)
	for _, root := range roots {
		if root == "" {
			continue
		}
		if isUnderDir(dir, root) || isUnderDir(resolvedDir, root) {
			return true
		}
		if resolvedRoot := resolveExistingAncestor(root); resolvedRoot != root {
			if isUnderDir(dir, resolvedRoot) || isUnderDir(resolvedDir, resolvedRoot) {
				return true
			}
		}
	}
	return false
}

// guardTestPath panics during `go test` if a CLI state path resolves outside
// os.TempDir(), preventing any test in any package from clobbering real
// ~/.config/repose, ~/.ssh/repose, or cache files (DECISIONS I-2583).
func guardTestPath(dir, kind string) {
	if !testing.Testing() {
		return
	}
	if !isUnderTempDir(dir) {
		panic(fmt.Sprintf("internal/cli: %s resolved to %q outside os.TempDir() (%q) during a test; point HOME, XDG_CONFIG_HOME, and XDG_CACHE_HOME to t.TempDir()", kind, dir, os.TempDir()))
	}
}

// configDir is ~/.config/repose (or $XDG_CONFIG_HOME/repose), created 0700
// if missing. docs/interfaces/cli-config.md.
func configDir() (string, error) {
	base := os.Getenv(envXDGConfigHome)
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	dir := filepath.Join(base, "repose")
	guardTestPath(dir, "configDir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func sshDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".ssh", "repose")
	guardTestPath(dir, "sshDir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func userSSHConfig() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".ssh", "config")
	guardTestPath(path, "userSSHConfig")
	return path, nil
}

// writeFileAtomic writes to a temp file in the same directory and renames
// it into place, so a crash never leaves a partial file (07-cli.md §6:
// "~/.ssh/config unwritable ... nothing partial written").
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once the rename below succeeds
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
