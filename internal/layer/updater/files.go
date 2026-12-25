package updater

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/layer"
)

// entry is what one path is in one version. The zero content (no SHA and
// no Link) means that the path is not there.
type entry struct {
	layer.File
	via string // the version directory that holds the content
}

func (e entry) absent() bool { return e.SHA == "" && e.Link == "" }

// view is a whole version: the release's files, and for each path another
// release once took, the machine's own file from before the first layer.
// So no version has to say what it leaves out.
type view struct {
	version string
	files   map[string]entry
	units   map[string]layer.Unit
	holder  bool
}

func (u *Updater) view(v string) (*view, error) {
	bv, ok := u.baseVersion()
	if !ok {
		return nil, errors.New("no base version")
	}
	base, err := u.manifest(bv)
	if err != nil {
		return nil, fmt.Errorf("the machine's own files: %w", err)
	}
	w := &view{version: v, files: map[string]entry{}, units: map[string]layer.Unit{}}
	for _, f := range base.Files {
		w.files[f.Path] = entry{f, bv}
	}
	for _, n := range base.Units {
		w.units[n.Name] = n
	}
	if v == bv {
		return w, nil
	}
	m, err := u.manifest(v)
	if err != nil {
		return nil, err
	}
	for _, f := range m.Files {
		w.files[f.Path] = entry{f, v}
	}
	for _, n := range m.Units {
		w.units[n.Name] = n
	}
	w.holder = m.Holder
	return w, nil
}

// capture adds to version "base" what stands on the machine now at each
// path m takes for the first time: the last step of every way back is the
// machine as it was, user edits and a daemon today's swap brought included.
func (u *Updater) capture(m *layer.Manifest) error {
	bv, ok := u.baseVersion()
	if !ok {
		return errors.New("no base version")
	}
	base, err := u.manifest(bv)
	if err != nil {
		base = &layer.Manifest{Format: layer.Format, Version: bv, Arch: u.Arch}
	}
	have, units := base.ByPath(), map[string]bool{}
	for _, n := range base.Units {
		units[n.Name] = true
	}
	dir, n := u.vdir(bv), len(base.Files)+len(base.Units)
	for _, f := range m.Files {
		if _, ok := have[f.Path]; ok {
			continue
		}
		g, err := u.captureFile(dir, f.Path)
		if err != nil {
			return fmt.Errorf("capture %s: %w", f.Path, err)
		}
		g.Keep = f.Keep
		base.Files = append(base.Files, g)
	}
	for _, x := range m.Units {
		if units[x.Name] {
			continue
		}
		x.Enable = u.enabled(x.Name)
		base.Units = append(base.Units, x)
	}
	if n == len(base.Files)+len(base.Units) {
		return nil
	}
	return writeJSON(filepath.Join(dir, "manifest.json"), base)
}

func (u *Updater) captureFile(dir, path string) (layer.File, error) {
	at, low, to := u.at(path), u.lowerPath(path), filepath.Join(dir, path)
	g := layer.File{Path: path}
	if l, err := os.Readlink(at); err == nil && strings.HasPrefix(l, u.Store+"/") {
		at = low // our own link, left by a record that is gone: the machine's file is the base's
	}
	st, err := os.Lstat(at)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return g, err
	}
	if err := os.Remove(to); err != nil && !errors.Is(err, os.ErrNotExist) {
		return g, err
	}
	g.Mode = uint32(st.Mode().Perm())
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		if g.Link, err = os.Readlink(at); err != nil {
			return g, err
		}
		target := g.Link
		if l, err := os.Readlink(low); err == nil && l == g.Link {
			target = low // a relative link must resolve beside the base's own files
		} else if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		return g, os.Symlink(target, to)
	case st.Mode().IsRegular():
		if g.SHA = shaFile(at); g.SHA == "" {
			return g, errors.New("cannot read it")
		}
		g.Size = st.Size()
		if shaFile(low) == g.SHA {
			return g, os.Symlink(low, to)
		}
		return g, copyFile(at, to, st.Mode().Perm())
	}
	return g, errors.New("neither a file nor a link")
}

func copyFile(src, dst string, mode os.FileMode) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return writeFrom(dst, f, mode)
}

// change is one path that does not stand as the target wants it.
type change struct {
	want entry
	link string // what a link must say; "" for a plain file or an absent one
}

// changes compares the machine with a version.
func (u *Updater) changes(w *view) []change {
	var o []change
	for p, e := range w.files {
		c := change{want: e}
		at := u.at(p)
		st, err := os.Lstat(at)
		switch {
		case e.absent():
			if err == nil && u.ours(p, st) {
				o = append(o, c)
			}
			continue
		case !e.Plain():
			c.link = u.linkTo(p)
			if e.via != w.version {
				c.link = u.Store + "/versions/" + e.via + p
			}
		case e.Link != "":
			c.link = e.Link
		}
		if err == nil {
			if c.link != "" {
				if l, _ := os.Readlink(at); l == c.link {
					continue
				}
			} else if st.Mode().IsRegular() && uint32(st.Mode().Perm()) == e.Mode && shaFile(at) == e.SHA {
				continue
			}
		}
		if err == nil && e.Keep && !u.ours(p, st) {
			continue // the user's own version of a file whose edits win
		}
		o = append(o, c)
	}
	slices.SortFunc(o, func(a, b change) int { return strings.Compare(a.want.Path, b.want.Path) })
	return o
}

// ours reports whether what stands at p is from a release, or the base's.
func (u *Updater) ours(p string, st os.FileInfo) bool {
	at := u.at(p)
	if st.Mode()&os.ModeSymlink != 0 {
		l, err := os.Readlink(at)
		if err != nil {
			return false
		}
		if strings.HasPrefix(l, u.Store+"/") {
			return true
		}
		if b, err := os.Readlink(u.lowerPath(p)); err == nil && b == l {
			return true
		}
		for _, v := range u.releases() {
			if m, err := u.manifest(v); err == nil && m.ByPath()[p].Link == l {
				return true
			}
		}
		return false
	}
	if !st.Mode().IsRegular() {
		return false
	}
	sum := shaFile(at)
	if sum == "" {
		return false
	}
	if sum == shaFile(u.lowerPath(p)) {
		return true
	}
	for _, v := range u.releases() {
		if m, err := u.manifest(v); err == nil && m.ByPath()[p].SHA == sum {
			return true
		}
	}
	return false
}

func (u *Updater) releases() []string {
	return slices.DeleteFunc(u.versions(), func(v string) bool { return strings.HasPrefix(v, layer.BasePrefix) })
}

// errInTheWay is something the user put at a path of ours that we may not or
// do not replace: a directory, or a file they made immutable.
var errInTheWay = errors.New("the user holds this path")

// put makes one path what the target wants. A file a user wrote is saved
// first, and wins where the release says so. Without room for that copy a
// release does not go in, and the way back leaves the user's file as it is.
func (u *Updater) put(c change, back bool) (err error) {
	defer func() {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EBUSY) {
			err = fmt.Errorf("%w: %w", errInTheWay, err)
		}
	}()
	e, at := c.want, u.at(c.want.Path)
	if st, err := os.Lstat(at); err == nil {
		if t := st.Mode().Type(); t != 0 && t != os.ModeSymlink {
			return errInTheWay
		}
		if !u.ours(e.Path, st) {
			if err := u.saveEdit(e.Path, st); err != nil {
				if back {
					return fmt.Errorf("%w: %w", errInTheWay, err)
				}
				return err
			}
		}
	}
	if e.absent() {
		return u.remove(e.Path)
	}
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		return err
	}
	if c.link == "" {
		return copyFile(filepath.Join(u.vdir(e.via), e.Path), at, os.FileMode(e.Mode))
	}
	tmp := at + ".repose-new"
	_ = os.Remove(tmp)
	if err := os.Symlink(c.link, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, at)
}

func (u *Updater) remove(p string) error {
	if err := os.Remove(u.at(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

const maxEdits = 64

// saveEdit keeps a copy of what a user put where ours goes.
func (u *Updater) saveEdit(p string, st os.FileInfo) (err error) {
	defer func() { u.say("user_file_replaced", "path", p, "saved", err == nil, "err", err) }()
	if u.Free() < st.Size()+margin {
		return syscall.ENOSPC
	}
	dir := filepath.Join(u.RW, "edits")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	to := filepath.Join(dir, fmt.Sprintf("%d%s", u.Now().UnixMilli(), strings.ReplaceAll(p, "/", "_")))
	if st.Mode()&os.ModeSymlink != 0 {
		l, err := os.Readlink(u.at(p))
		if err != nil {
			return err
		}
		err = os.Symlink(l, to)
		if err != nil {
			return err
		}
	} else if err := copyFile(u.at(p), to, st.Mode().Perm()); err != nil {
		return err
	}
	if d, err := os.ReadDir(dir); err == nil && len(d) > maxEdits {
		for _, x := range d[:len(d)-maxEdits] { // names sort by time
			_ = os.Remove(filepath.Join(dir, x.Name()))
		}
	}
	return nil
}

func (u *Updater) flip(v string) error {
	cur, want := filepath.Join(u.RW, "current"), "versions/"+v
	if l, err := os.Readlink(cur); err == nil && l == want {
		return nil
	}
	_ = os.Remove(cur + ".new")
	if err := errors.Join(os.Symlink(want, cur+".new"), os.Rename(cur+".new", cur)); err != nil {
		return err
	}
	u.noteFlip(v)
	return syncDir(u.RW)
}

// place puts version w's files on the machine and returns the paths that
// changed. The way back (back) gives up the ballast when there is no room, and
// leaves a path that something of the user's holds: it must end on a machine
// that runs, whatever stands there.
func (u *Updater) place(w *view, back bool) ([]string, error) {
	if !back {
		return u.placeOnce(w, false)
	}
	var paths []string
	err := u.withRoom(func() error {
		p, err := u.placeOnce(w, true)
		paths = append(paths, p...)
		return err
	})
	return paths, err
}

// withRoom runs a part of the way back, and once more without the ballast when
// the disk is full.
func (u *Updater) withRoom(f func() error) error {
	err := f()
	if word(err, "") != layer.ReasonNoSpace {
		return err
	}
	u.dropBallast()
	u.say("ballast_used", "why", err)
	return f()
}

func (u *Updater) placeOnce(w *view, back bool) ([]string, error) {
	cs := u.changes(w)
	var paths []string
	var errs []error
	do := func(first bool) {
		for _, c := range cs {
			// Links go first, for the switch of `current` moves them all at
			// once. Plain files and removals follow it.
			if link := !c.want.absent() && !c.want.Plain(); link != first {
				continue
			}
			err := u.put(c, back)
			switch {
			case err == nil:
				paths = append(paths, c.want.Path)
			case back && errors.Is(err, errInTheWay):
				u.say("left", "path", c.want.Path, "why", err)
			default:
				errs = append(errs, fmt.Errorf("%s: %w", c.want.Path, err))
			}
		}
	}
	do(true)
	if err := u.flip(w.version); err != nil {
		errs = append(errs, err)
	}
	do(false)
	return paths, errors.Join(errs...)
}

func (u *Updater) ballast() string { return filepath.Join(u.RW, "ballast") }

func (u *Updater) fillBallast() {
	if st, err := os.Stat(u.ballast()); err == nil && st.Size() == ballastBytes {
		return
	}
	if err := writeAtomic(u.ballast(), make([]byte, ballastBytes), 0o600); err != nil {
		u.say("no_ballast", "err", err)
	}
}

func (u *Updater) dropBallast() {
	_ = os.Remove(u.ballast())
	_ = syncDir(u.RW)
	time.Sleep(u.Tick) // ext4 frees the blocks with the journal's commit
}
