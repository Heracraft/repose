package updater

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/layer"
)

// Updater works on one machine. Its paths are fields so a test can give it
// a directory of its own.
type Updater struct {
	Root  string // the machine's /
	RW    string // the store, through the volume's own mount
	Store string // the same store as programs see it, mounted read-only; our links name it
	Lower string // the base image
	Run   string // this start's state, on a tmpfs
	Proc  string

	Keys []string
	Arch string
	Sys  System
	Now  func() time.Time
	// WorkspaceSocket overrides /run/repose/workspace/workspace.sock in tests.
	WorkspaceSocket string
	// Tick is how long one step of a wait takes. Waits count steps and
	// never the clock: a machine that sleeps in the middle loses one step.
	Tick time.Duration
	Free func() int64

	// Stopping is set when systemd asks the judge to end.
	Stopping atomic.Bool

	lock          *os.File
	startedDaemon bool // by us, to look at it; nobody uses it
	// started is true from a start of the machine until a step was in place and
	// did not hold: all that runs began with the files in place, and the host is
	// setting the machine up through guestd, which must not end under it.
	started bool
	// kept is the guestd that found that the next one does not run, and serves
	// on.
	kept int
}

const (
	// margin stays free on the volume after a release is unpacked.
	margin = 64 << 20
	// ballast is given up when a step of the way back finds no space.
	ballastBytes = 2 << 20
	maxLogBytes  = 512 << 10
)

// New is the updater of the machine this process runs in.
func New(arch string) *Updater {
	u := &Updater{
		Root:  "/",
		RW:    "/run/repose/rw/services/.layer",
		Store: "/var/lib/repose/services/.layer",
		Lower: "/run/repose/ro",
		Run:   "/run/repose/layer",
		Proc:  "/proc",
		Keys:  layer.TrustedKeys(),
		Arch:  arch,
		Now:   time.Now,
		Tick:  250 * time.Millisecond,
	}
	u.Sys = systemd{u}
	u.Free = u.freeBytes
	return u
}

func (u *Updater) at(p string) string        { return filepath.Join(u.Root, p) }
func (u *Updater) vdir(v string) string      { return filepath.Join(u.RW, "versions", v) }
func (u *Updater) blob(sha string) string    { return filepath.Join(u.RW, "blobs", sha) }
func (u *Updater) linkTo(path string) string { return u.Store + "/current" + path }
func (u *Updater) lowerPath(p string) string { return filepath.Join(u.Lower, p) }
func (u *Updater) baseVersion() (string, bool) {
	b, err := os.ReadFile(u.lowerPath("/etc/repose/base-version"))
	v := strings.TrimSpace(string(b))
	return layer.BasePrefix + v, err == nil && v != ""
}

// say writes one line to the journal and to the store's own log, which is
// cut in half when it is full. It stays in the machine.
func (u *Updater) say(ev string, kv ...any) {
	m := map[string]any{"at": u.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "event": ev}
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		if e, ok := v.(error); ok {
			v = e.Error()
		}
		m[fmt.Sprint(kv[i])] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = os.Stderr.Write(b)
	p := filepath.Join(u.RW, "log.jsonl")
	if st, err := os.Stat(p); err == nil && st.Size() > maxLogBytes {
		if old, err := os.ReadFile(p); err == nil {
			half := old[len(old)/2:]
			_ = writeAtomic(p, half[slices.Index(half, '\n')+1:], 0o644)
		}
	}
	if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.Write(b)
		_ = f.Close()
	}
}

func writeAtomic(p string, b []byte, mode os.FileMode) error {
	return writeFrom(p, bytes.NewReader(b), mode)
}

// openFile is os.OpenFile; a test makes the disk full with it.
var openFile = os.OpenFile

func writeFrom(p string, r io.Reader, mode os.FileMode) error {
	tmp := p + ".repose-new"
	f, err := openFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

func writeJSON(p string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeAtomic(p, b, 0o644)
}

func readJSON(p string, v any) bool {
	b, err := os.ReadFile(p)
	return err == nil && json.Unmarshal(b, v) == nil
}

func shaFile(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (u *Updater) freeBytes() int64 {
	var s syscall.Statfs_t
	if err := syscall.Statfs(u.RW, &s); err != nil {
		return 0
	}
	return int64(s.Bfree) * s.Bsize
}

func (u *Updater) current() string {
	l, err := os.Readlink(filepath.Join(u.RW, "current"))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(l, "versions/")
}

// manifest reads an unpacked version's file list. It was verified when it
// was unpacked, and only root can write there.
func (u *Updater) manifest(v string) (*layer.Manifest, error) {
	if v == "" {
		return nil, errors.New("no version")
	}
	m := &layer.Manifest{}
	b, err := os.ReadFile(filepath.Join(u.vdir(v), "manifest.json"))
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(b, m)
}

func (u *Updater) versions() []string {
	d, err := os.ReadDir(filepath.Join(u.RW, "versions"))
	if err != nil {
		return nil
	}
	var o []string
	for _, e := range d {
		o = append(o, e.Name())
	}
	return o
}

func (u *Updater) blobs() []string {
	d, err := os.ReadDir(filepath.Join(u.RW, "blobs"))
	if err != nil {
		return nil
	}
	o := []string{}
	for _, e := range d {
		if layer.ValidSHA(e.Name()) {
			o = append(o, e.Name())
		}
	}
	return o
}

// refusal is an error the host is told by its word.
type refusal struct {
	word string
	err  error
}

func (r refusal) Error() string { return r.word + ": " + r.err.Error() }
func (r refusal) Unwrap() error { return r.err }

func refuse(word, format string, a ...any) error {
	return refusal{word, fmt.Errorf(format, a...)}
}

// word is the host's word for an error.
func word(err error, otherwise string) string {
	var r refusal
	switch {
	case errors.As(err, &r):
		return r.word
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return layer.ReasonNoSpace
	case errors.Is(err, errInTheWay):
		return layer.ReasonInternal // says nothing about the release
	}
	return otherwise
}

// unpack puts a pack beside the versions that are there. What runs is not
// touched, and a version directory is whole or not there.
func (u *Updater) unpack(r io.Reader) (*layer.Manifest, error) {
	p, err := layer.OpenPack(r, u.Keys)
	switch {
	case errors.Is(err, layer.ErrSignature):
		return nil, refuse(layer.ReasonSignature, "%w", err)
	case errors.Is(err, layer.ErrFormat):
		return nil, refuse(layer.ReasonTooOld, "%w", err)
	case err != nil:
		return nil, refuse(layer.ReasonPack, "%w", err)
	}
	defer p.Close()
	m := p.Manifest
	if m.Arch != u.Arch {
		return m, refuse(layer.ReasonArch, "pack for %s", m.Arch)
	}
	if old, err := os.ReadFile(filepath.Join(u.vdir(m.Version), "manifest.json")); err == nil {
		if string(old) == string(p.Raw) {
			return m, nil
		}
		return m, refuse(layer.ReasonPack, "%s is here with other content", m.Version)
	}
	need := int64(margin)
	modes := map[string]uint32{}
	for _, f := range m.Files {
		if f.SHA == "" {
			continue
		}
		if _, seen := modes[f.SHA]; !seen {
			if _, err := os.Stat(u.blob(f.SHA)); err != nil {
				need += f.Size
			}
		}
		modes[f.SHA] |= f.Mode
	}
	if free := u.Free(); free < need {
		return m, refuse(layer.ReasonNoSpace, "need %d MB, have %d MB", need>>20, free>>20)
	}
	tmp := filepath.Join(u.RW, "tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return m, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tree := filepath.Join(tmp, "tree")
	for _, d := range []string{tree, filepath.Join(u.RW, "blobs"), filepath.Join(u.RW, "versions")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return m, err
		}
	}
	part := filepath.Join(tmp, "blob")
	for {
		var f *os.File
		sha, err := p.Next(func(sha string) (io.Writer, error) {
			if _, err := os.Stat(u.blob(sha)); err == nil {
				return nil, nil // versions hold hard links to it: a new inode would cut them off
			}
			var err error
			f, err = os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			return f, err
		})
		if errors.Is(err, io.EOF) {
			break
		}
		if f != nil {
			// The blob's modes are the union of its users': an old
			// version's mode never loses its execute bit to a new one.
			err = errors.Join(err, f.Chmod(os.FileMode(modes[sha]&0o755|0o444)), f.Sync(), f.Close())
		}
		if err != nil {
			if errors.Is(err, layer.ErrPack) {
				return m, refuse(layer.ReasonPack, "%w", err)
			}
			return m, err
		}
		if f != nil {
			if err := os.Rename(part, u.blob(sha)); err != nil {
				return m, err
			}
		}
	}
	for _, f := range m.Files {
		at := filepath.Join(tree, f.Path)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			return m, err
		}
		if f.Link != "" {
			err = os.Symlink(f.Link, at)
		} else {
			err = os.Link(u.blob(f.SHA), at)
		}
		if errors.Is(err, os.ErrNotExist) {
			return m, refuse(layer.ReasonMissingBlobs, "%s", f.SHA)
		}
		if err == nil && f.Mode&0o111 != 0 { // the blob may be here from a version that did not run it
			if st, serr := os.Stat(at); f.Link == "" && serr == nil && st.Mode()&0o111 == 0 {
				err = os.Chmod(at, st.Mode().Perm()|0o111)
			}
		}
		if err != nil {
			return m, err
		}
	}
	err = errors.Join(
		writeAtomic(filepath.Join(tree, "manifest.sig"), []byte(p.Sig), 0o444),
		writeAtomic(filepath.Join(tree, "manifest.json"), p.Raw, 0o444))
	if err != nil {
		return m, err
	}
	syscall.Sync() // every directory of the tree, before its name is there
	if err := os.Rename(tree, u.vdir(m.Version)); err != nil {
		return m, err
	}
	return m, syncDir(filepath.Join(u.RW, "versions"))
}
