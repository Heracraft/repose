package basedisk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// On a Mac a machine's root is a network block device of the Virtualization
// framework, which speaks to a socket in the machine's own directory
// (cmd/repose-vm). The framework connects again by itself after the server
// came back. It cannot be given another disk while it runs, so a machine
// keeps this server until it stops, and the server answers from the finished
// file by then.

// rootSocket aliases RootSocket for this file's NBD listener.
const rootSocket = RootSocket

// disconnected is how long a machine may be without a connection before its
// disk is taken for gone: the framework is back within seconds.
const disconnected = time.Minute

type disks struct {
	dir string
	log *slog.Logger

	mu    sync.Mutex
	by    map[string]*disk
	whole bool
}

type disk struct {
	Guest string `json:"guest"`
	Dir   string `json:"dir"`
	UID   int    `json:"uid"`
	GID   int    `json:"gid,omitempty"`
	// Boot is the Mac's boot time (kern.boottime): after a restart no VM
	// from an earlier boot exists.
	Boot string `json:"boot,omitempty"`

	exp    *export
	l      net.Listener
	active map[net.Conn]struct{}
	conns  int
	quiet  time.Time // since when there is no connection
	seen   bool
}

func newDisks(dir string, log *slog.Logger) *disks {
	return &disks{dir: dir, log: log, by: map[string]*disk{}}
}

func bootID() string {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", tv.Sec, tv.Usec)
}

func (ds *disks) save() {
	var l []*disk
	for _, d := range ds.by {
		l = append(l, d)
	}
	b, _ := json.Marshal(l)
	tmp := filepath.Join(ds.dir, disksFile+".new")
	if err := errors.Join(os.WriteFile(tmp, b, 0o600), os.Rename(tmp, filepath.Join(ds.dir, disksFile))); err != nil {
		ds.log.Error("the list of disks was not written", "event", "base_disk", "err", err.Error())
	}
}

func readDisks(dir string) []*disk {
	var l []*disk
	b, err := os.ReadFile(filepath.Join(dir, disksFile))
	if err != nil || json.Unmarshal(b, &l) != nil {
		return nil
	}
	boot := bootID()
	if boot == "" {
		return l
	}
	return slices.DeleteFunc(l, func(d *disk) bool { return d.Boot != "" && d.Boot != boot })
}

func (ds *disks) count() int {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return len(ds.by)
}

// open listens for d's machine on a socket atomically renamed into place so a
// reconnecting VM never sees a missing socket or root-only permissions.
// ds.mu is held.
func (ds *disks) open(d *disk, img *image) error {
	sock := filepath.Join(d.Dir, rootSocket)
	tmp := filepath.Join(d.Dir, "."+rootSocket)
	_ = os.Remove(tmp)
	l, err := net.Listen("unix", tmp)
	if err != nil {
		return err
	}
	if ul, ok := l.(*net.UnixListener); ok {
		// Detach removes root.nbd explicitly; closing a replaced or exiting
		// listener must never unlink the next server's socket.
		ul.SetUnlinkOnClose(false)
	}
	chownErr := error(nil)
	if d.UID != os.Getuid() || os.Getuid() == 0 {
		gid := -1
		if d.GID > 0 {
			gid = d.GID
		}
		chownErr = os.Lchown(tmp, d.UID, gid)
	}
	if err := errors.Join(os.Chmod(tmp, 0o600), chownErr, os.Rename(tmp, sock)); err != nil {
		_ = l.Close()
		_ = os.Remove(tmp)
		return err
	}
	d.exp, d.l, d.active, d.quiet = &export{img: img}, l, map[net.Conn]struct{}{}, time.Now()
	ds.by[d.Guest] = d
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				ds.mu.Lock()
				d.active[c] = struct{}{}
				d.conns, d.seen = d.conns+1, true
				ds.mu.Unlock()
				if d.exp.handshake(c) == nil {
					_ = d.exp.serve(c) // it left
				}
				_ = c.Close() // the machine's side is gone
				ds.mu.Lock()
				delete(d.active, c)
				d.conns, d.quiet = d.conns-1, time.Now()
				ds.mu.Unlock()
			}()
		}
	}()
	return nil
}

func (ds *disks) takeOver(img *image) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	for _, d := range readDisks(ds.dir) {
		if ds.by[d.Guest] != nil {
			continue
		}
		if err := ds.open(d, img); err != nil {
			ds.log.Error("a machine's disk was not taken over", "event", "base_disk", "guest_id", d.Guest, "err", err.Error())
			continue
		}
		d.seen = true
		ds.log.Info("a machine's disk taken over", "event", "base_disk", "guest_id", d.Guest)
	}
	ds.save()
}

func (ds *disks) attach(_ context.Context, img *image, q attachRequest) (Disk, error) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.whole {
		return Disk{Whole: true}, nil
	}
	if d := ds.by[q.Guest]; d != nil {
		ds.detach(d)
	}
	if err := ds.open(&disk{Guest: q.Guest, Dir: q.Dir, UID: q.UID, GID: q.GID, Boot: bootID()}, img); err != nil {
		return Disk{}, err
	}
	ds.save()
	node := filepath.Join(q.Dir, RootNode)
	if err := link(node, filepath.Join(q.Dir, rootSocket)); err != nil {
		ds.detach(ds.by[q.Guest])
		return Disk{}, err
	}
	ds.log.Info("a machine has its disk", "event", "base_disk", "guest_id", q.Guest)
	return Disk{Path: node}, nil
}

// detach ends d for good. ds.mu is held.
func (ds *disks) detach(d *disk) {
	d.exp.drop()
	for c := range d.active {
		_ = c.Close()
	}
	_ = d.l.Close()
	_ = os.Remove(filepath.Join(d.Dir, rootSocket))
	delete(ds.by, d.Guest)
	ds.save()
	ds.log.Info("a machine's disk is gone", "event", "base_disk", "guest_id", d.Guest)
}

func (ds *disks) drop(guest string) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if d := ds.by[guest]; d != nil {
		d.exp.drop()
	}
}

// dropAll fails the reads of every machine.
func (ds *disks) dropAll() {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	for _, d := range ds.by {
		d.exp.drop()
	}
}

const unopened = 3 * time.Minute

func (ds *disks) reap(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		ds.mu.Lock()
		for _, d := range ds.by {
			if off := time.Since(d.quiet); d.conns == 0 && (d.seen && off > disconnected || off > unopened) {
				ds.detach(d)
			}
		}
		ds.mu.Unlock()
	}
}

// leave closes the sockets of machines that are gone; one that runs connects
// again to the next process.
func (ds *disks) leave() {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	for _, d := range ds.by {
		if d.conns == 0 {
			ds.detach(d)
		}
	}
}

func (ds *disks) wait(ctx context.Context) {
	for ds.count() > 0 && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// finish gives each machine the finished file for its next start and answers
// those that run until they stop.
func (ds *disks) finish(ctx context.Context, file string) error {
	ds.mu.Lock()
	ds.whole = true
	for _, d := range ds.by {
		if err := linkRoot(filepath.Join(d.Dir, RootNode), file); err != nil && !os.IsNotExist(err) {
			ds.log.Warn("a machine's root was not linked", "event", "base_disk", "guest_id", d.Guest, "err", err.Error())
		}
	}
	ds.mu.Unlock()
	ds.wait(ctx)
	return ctx.Err()
}

func linkRoot(path, file string) error {
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	return link(path, file)
}

func link(path, to string) error {
	tmp := path + ".new"
	_ = os.Remove(tmp)
	return errors.Join(os.Symlink(to, tmp), os.Rename(tmp, path))
}

func reserve(f *os.File, size int64) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() >= size {
		return nil
	}
	// On APFS, F_PREALLOCATE marks the whole range as SEEK_DATA (non-sparse),
	// forcing img.scan() to read and hash 3 GB of zeros on every start/restart.
	// Check free space upfront via fstatfs and use sparse Truncate instead so
	// unwritten blocks stay holes and SEEK_DATA skips them in O(written).
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &fs); err == nil {
		need := uint64(size - st.Size())
		if avail := fs.Bavail * uint64(fs.Bsize); avail < need {
			return unix.ENOSPC
		}
	}
	return f.Truncate(size)
}

func dataFrom(f *os.File, off int64) (int64, bool) {
	n, err := unix.Seek(int(f.Fd()), off, unix.SEEK_DATA)
	if errors.Is(err, unix.ENXIO) {
		return 0, false
	}
	if err != nil {
		return off, true
	}
	return n, true
}

func detachDead(string, string) {}

// Supported is whether this host can start a machine on part of an image:
// the framework's network block device is in macOS 14, repose's minimum.
func Supported() bool { return true }
