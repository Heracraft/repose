//go:build !desktopd

package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// gitCmd runs git in dir and returns trimmed stdout. A non-zero exit with
// no meaningful stderr is folded into the error.
func gitCmd(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// gitRepoRoot returns the repo root containing dir, or "" if dir is not
// inside a git repository.
func gitRepoRoot(dir string) string {
	root, err := gitCmd(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return root
}

// gitRemoteOrigin returns the normalised "origin" remote for the repo
// containing dir, or "" if there is no repo or no such remote.
func gitRemoteOrigin(dir string) string {
	root := gitRepoRoot(dir)
	if root == "" {
		return ""
	}
	url, err := gitCmd(root, "remote", "get-url", "origin")
	if err != nil || url == "" {
		return ""
	}
	return normalizeRemote(url)
}

func gitHeadCommit(dir string) (string, error) { return gitCmd(dir, "rev-parse", "HEAD") }

func gitCurrentBranch(dir string) (string, error) {
	name, err := gitCmd(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	if name == "HEAD" {
		return "", nil // detached
	}
	return name, nil
}

// gitTrackedDirty is the local "dirty list" of 07-cli.md §5.5a: modified
// tracked files only, since untracked ones are counted separately by
// gitUntrackedFiles and the two must not double up in the sync summary.
// Submodules are left out: the files changed inside each are counted on
// their own (I-263).
func gitTrackedDirty(dir string) ([]string, error) {
	out, err := gitCmd(dir, "status", "--porcelain", "--untracked-files=no", "--ignore-submodules=all")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

// gitUntrackedFiles lists files git would add, respecting .gitignore.
func gitUntrackedFiles(dir string) ([]string, error) {
	out, err := gitCmd(dir, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

func nonEmptyLines(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// gitDiffsBinary returns the laptop's tracked changes as two patches, so
// the guest ends up with the same split between staged and unstaged work
// (I-258): "git diff --cached --binary" (HEAD to index) and "git diff
// --binary" (index to working tree). Submodules are left out: their
// commits and changes travel on their own (sync_submodule.go, I-263).
func gitDiffsBinary(dir string) (staged, unstaged string, err error) {
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		return string(out), err
	}
	if staged, err = run("diff", "--cached", "--binary", "--ignore-submodules=all"); err != nil {
		return "", "", err
	}
	if unstaged, err = run("diff", "--binary", "--ignore-submodules=all"); err != nil {
		return "", "", err
	}
	return staged, unstaged, nil
}

// gitDiffNames lists every path the laptop's staged and unstaged diffs
// touch, both sides of a rename, as git stores them (no quoting). The
// sync's overlap check compares them with the guest's own changes
// (DECISIONS I-573). Submodules are left out, as in gitDiffsBinary.
func gitDiffNames(dir string) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for _, args := range [][]string{
		{"diff", "--cached", "--name-only", "-z", "--no-renames", "--ignore-submodules=all"},
		{"diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=all"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		for _, n := range strings.Split(string(out), "\x00") {
			if n != "" && !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	return names, nil
}

// gitStagedNames lists, NUL-separated, every path the laptop's staged
// diff touches, both sides of a rename.
func gitStagedNames(dir string) ([]byte, error) {
	cmd := exec.Command("git", "diff", "--cached", "--name-only", "-z", "--no-renames", "--ignore-submodules=all")
	cmd.Dir = dir
	return cmd.Output()
}

// laptopHashes names what the laptop has at each path, as
// "<hash>\0<path>\0", the way the guest's repose_hash names a file:
// the blob id git would commit for it (`git hash-object`, with the
// path's filters, eol conversion and git-lfs included, so it compares
// with a committed copy), "l:<target>" for a symlink, "-" for nothing there and "?" for anything
// else (a directory, a submodule), which never matches.
func laptopHashes(dir string, paths []string) ([]byte, error) {
	hashes := make([]string, len(paths))
	var files []int
	for i, p := range paths {
		fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			hashes[i] = "-"
		case err != nil:
			hashes[i] = "?"
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(filepath.Join(dir, filepath.FromSlash(p)))
			if err != nil {
				hashes[i] = "?"
			} else {
				hashes[i] = "l:" + target
			}
		case fi.Mode().IsRegular() && !strings.ContainsAny(p, "\n\r"):
			files = append(files, i)
		default:
			hashes[i] = "?"
		}
	}
	if len(files) > 0 {
		var in strings.Builder
		for _, i := range files {
			in.WriteString(paths[i] + "\n")
		}
		cmd := exec.Command("git", "-c", "filter.lfs.required=false", "hash-object", "--stdin-paths")
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(in.String())
		out, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		got := strings.Fields(string(out))
		if len(got) != len(files) {
			return nil, fmt.Errorf("git hash-object named %d of %d files", len(got), len(files))
		}
		for k, i := range files {
			hashes[i] = got[k]
		}
	}
	var b bytes.Buffer
	for i, p := range paths {
		b.WriteString(hashes[i] + "\x00" + p + "\x00")
	}
	return b.Bytes(), nil
}

// gitIdentity is the user.name and user.email git uses in dir, empty
// when unset. A newline cannot be part of either.
func gitIdentity(dir string) (name, email string) {
	name, _ = gitCmd(dir, "config", "user.name")
	email, _ = gitCmd(dir, "config", "user.email")
	return strings.TrimSpace(name), strings.TrimSpace(email)
}

// laptopID names this checkout to the machines it syncs to: 16 random
// bytes in hex, kept in its git dir as repose-laptop-id and made on first
// use. The guest's record of the last sync carries it, so a sync from
// another checkout does not take that record for its own (I-1976).
func laptopID(dir string) (string, error) {
	gd, err := gitCmd(dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	p := filepath.Join(strings.TrimSpace(gd), "repose-laptop-id")
	read := func() string {
		b, err := os.ReadFile(p)
		if err != nil {
			return ""
		}
		id := strings.TrimSpace(string(b))
		if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
			return ""
		}
		return id
	}
	if id := read(); id != "" {
		return id, nil
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		// Another sync made it first, or a damaged file: use what is
		// there when it reads, otherwise replace it.
		if got := read(); got != "" {
			return got, nil
		}
		return id, os.WriteFile(p, []byte(id+"\n"), 0o644)
	}
	if _, err := f.WriteString(id + "\n"); err != nil {
		_ = f.Close()
		return "", err
	}
	return id, f.Close()
}
