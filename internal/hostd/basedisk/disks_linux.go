package basedisk

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// disks are the devices of the machines that started on an image that is
// still arriving.
type disks struct {
	dir string
	log *slog.Logger
	dm  mapper

	// work is held by whoever makes, moves or removes a device, which can
	// take a while; mu only for a moment, so a question never waits for a
	// device. by changes with both held, and either is enough to read it.
	work  sync.Mutex
	mu    sync.Mutex
	by    map[string]*disk // by guest
	whole bool
}

// oneLimit bounds each thing done to a device after it is made.
const oneLimit = 15 * time.Second

func (ds *disks) set(guest string, d *disk) {
	ds.mu.Lock()
	if d == nil {
		delete(ds.by, guest)
	} else {
		ds.by[guest] = d
	}
	ds.mu.Unlock()
	ds.save()
}

// limited is ctx for one thing that has to be done although ctx may be over.
func limited(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), oneLimit)
}

type disk struct {
	Guest string `json:"guest"`
	Dir   string `json:"dir"`
	NBD   int    `json:"nbd"`
	// Boot is the host's boot the device is of: after another one its number
	// may be somebody else's device.
	Boot string `json:"boot"`

	exp     *export
	conn    *os.File
	idle    time.Time // since when nobody holds it
	held    bool      // at the last look
	wasOpen bool
}

func newDisks(dir string, log *slog.Logger) *disks {
	return &disks{dir: dir, log: log, dm: mapper{shell.Exec{}}, by: map[string]*disk{}}
}

func (ds *disks) save() {
	var l []*disk
	for _, d := range ds.by {
		l = append(l, d)
	}
	b, _ := json.Marshal(l)
	tmp := filepath.Join(ds.dir, disksFile+".new")
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, filepath.Join(ds.dir, disksFile))
		if err != nil {
			ds.log.Error("the list of disks was not written", "event", "base_disk", "err", err.Error())
		}
	}
}

func readDisks(dir string) []*disk {
	var l []*disk
	b, err := os.ReadFile(filepath.Join(dir, disksFile))
	if err != nil || json.Unmarshal(b, &l) != nil {
		return nil
	}
	boot := bootID()
	return slices.DeleteFunc(l, func(d *disk) bool { return d.Boot != boot })
}

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

func (ds *disks) count() int {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return len(ds.by)
}

func (ds *disks) serve(d *disk, img *image) {
	d.exp = &export{img: img}
	exp, conn := d.exp, d.conn
	go func() { _ = exp.serve(conn); _ = conn.Close() }()
}

// takeOver answers the devices an earlier process left.
func (ds *disks) takeOver(img *image) {
	ds.work.Lock()
	defer ds.work.Unlock()
	for _, d := range readDisks(ds.dir) {
		if ds.by[d.Guest] != nil {
			continue
		}
		conn, _, err := nbdAttach(d.NBD, img.ix.Size)
		if err != nil {
			ds.log.Error("a machine's disk was not taken over", "event", "base_disk", "guest_id", d.Guest, "err", err.Error())
			continue
		}
		d.conn, d.idle = conn, time.Now()
		ds.serve(d, img)
		ds.set(d.Guest, d)
		ds.log.Info("a machine's disk taken over", "event", "base_disk", "guest_id", d.Guest)
	}
}

func (ds *disks) attach(ctx context.Context, img *image, q attachRequest) (Disk, error) {
	ds.work.Lock()
	defer ds.work.Unlock()
	ctx, cancel := context.WithTimeout(ctx, attachLimit)
	defer cancel()
	if ds.whole {
		return Disk{Whole: true}, nil
	}
	node := filepath.Join(q.Dir, RootNode)
	if d := ds.by[q.Guest]; d != nil {
		if d.exp.gone.Load() {
			ds.detach(ctx, d)
		} else if major, minor, err := ds.dm.number(ctx, q.Guest); err == nil && makeNode(node, major, minor, q.GID) == nil {
			d.idle, d.held, d.wasOpen = time.Now(), false, false
			return Disk{Path: node, Dev: dmDev(minor)}, nil
		} else {
			ds.detach(ctx, d)
		}
		if ds.by[q.Guest] != nil {
			return Disk{}, errors.New("the machine's last hypervisor still holds its disk")
		}
	}
	_ = ds.dm.remove(ctx, q.Guest) // one that a killed process left half made
	conn, idx, err := nbdAttach(-1, img.ix.Size)
	if err != nil {
		return Disk{}, err
	}
	d := &disk{Guest: q.Guest, Dir: q.Dir, NBD: idx, Boot: bootID(), conn: conn, idle: time.Now()}
	ds.serve(d, img)
	ds.set(q.Guest, d)
	noReadAhead(idx)
	major, minor, err := ds.dm.create(ctx, q.Guest, nbdDev(idx), img.ix.Size)
	if err == nil {
		err = makeNode(node, major, minor, q.GID)
	}
	if err != nil {
		ds.detach(ctx, d)
		return Disk{}, err
	}
	ds.log.Info("a machine has its disk", "event", "base_disk", "guest_id", q.Guest)
	return Disk{Path: node, Dev: dmDev(minor)}, nil
}

// detach ends d for good. ds.work is held.
func (ds *disks) detach(ctx context.Context, d *disk) {
	ctx, cancel := limited(ctx)
	defer cancel()
	d.exp.drop()
	if err := ds.dm.remove(ctx, d.Guest); err != nil {
		if n, oerr := ds.dm.opens(ctx, d.Guest); oerr == nil && n > 0 {
			return // tried again by reap
		}
	}
	if err := nbdDetach(d.NBD); err != nil {
		ds.log.Warn("a device was not detached", "event", "base_disk", "guest_id", d.Guest, "err", err.Error())
	}
	_ = d.conn.Close() // the kernel's side is gone
	ds.set(d.Guest, nil)
	ds.log.Info("a machine's disk is gone", "event", "base_disk", "guest_id", d.Guest)
}

// drop fails the reads of a machine that is to end.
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

const (
	reapEvery = 5 * time.Second
	// unopened is how long a disk waits for its hypervisor, and left how long
	// it stays after one. The host's own scans (LVM's, udev's) open each
	// device for a moment, so one look that finds it held or free says
	// nothing about a machine.
	unopened = 3 * time.Minute
	left     = 20 * time.Second
)

// reap detaches the disks no hypervisor holds any more.
func (ds *disks) reap(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(reapEvery):
		}
		ds.work.Lock()
		for _, d := range ds.by {
			one, cancel := context.WithTimeout(ctx, oneLimit)
			n, err := ds.dm.opens(one, d.Guest)
			slow := one.Err() != nil
			cancel()
			switch {
			case slow: // looked at again
			case err == nil && n > 0:
				d.wasOpen = d.wasOpen || d.held // twice in a row: no scan
				d.held, d.idle = true, time.Now()
			case err != nil || d.wasOpen && time.Since(d.idle) > left || time.Since(d.idle) > unopened:
				ds.detach(ctx, d)
			default:
				d.held = false
			}
		}
		ds.work.Unlock()
	}
}

// leave ends the disks nobody holds, when this process is told to stop: the
// host shuts down, or repose leaves it. A machine that still runs keeps its
// disk and waits for the next process.
func (ds *disks) leave() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ds.work.Lock()
	defer ds.work.Unlock()
	for _, d := range ds.by {
		if n, err := ds.dm.opens(ctx, d.Guest); err == nil && n == 0 {
			ds.detach(ctx, d)
		}
	}
}

// finish moves every machine onto the finished file. It returns when none
// needs this process.
func (ds *disks) finish(ctx context.Context, file string) error {
	st, err := os.Stat(file)
	if err != nil {
		return err
	}
	wait := retryWait{}
	for {
		ds.work.Lock()
		ds.whole = true
		for _, d := range ds.by {
			// From here on whoever opens the machine's root again gets the
			// file, a hostd from before this package too.
			if err := linkRoot(filepath.Join(d.Dir, RootNode), file); err != nil && !os.IsNotExist(err) {
				ds.log.Warn("a machine's root was not linked", "event", "base_disk", "guest_id", d.Guest, "err", err.Error())
			}
			one, cancel := limited(ctx)
			err := ds.dm.swap(one, d.Guest, file, st.Size())
			_, _, gone := ds.dm.number(one, d.Guest)
			slow := one.Err() != nil
			cancel()
			if err != nil {
				if gone == nil || slow {
					ds.log.Error("a machine stays on this process's disk; tried again", "event", "base_disk", "guest_id", d.Guest, "err", err.Error())
					continue
				}
				// The mapping is gone, and the machine with it.
			}
			_ = nbdDetach(d.NBD) // nothing reads it now
			_ = d.conn.Close()   // the kernel's side is gone
			ds.set(d.Guest, nil)
			ds.log.Info("a machine is on the finished image", "event", "base_disk", "guest_id", d.Guest)
		}
		left := len(ds.by)
		ds.work.Unlock()
		if left == 0 || ctx.Err() != nil {
			return ctx.Err()
		}
		wait.after(ctx, false)
	}
}

func linkRoot(path, file string) error {
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	tmp := path + ".new"
	_ = os.Remove(tmp)
	if err := os.Symlink(file, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// detachDead ends guest's device when no process answers it.
func detachDead(dir, guest string) {
	for _, d := range readDisks(dir) {
		if d.Guest == guest {
			_ = nbdDetach(d.NBD) // gone already otherwise
		}
	}
}

// Supported is whether this host can start a machine on part of an image:
// its kernel has nbd, and device-mapper's and the loop device's tools are
// here.
func Supported() bool {
	for _, t := range []string{"dmsetup", "losetup"} {
		if _, err := exec.LookPath(t); err != nil {
			return false
		}
	}
	if _, err := nbdFamily(); err == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := (shell.Exec{}).Run(ctx, "modprobe", "nbd"); err != nil {
		return false
	}
	_, err := nbdFamily()
	return err == nil
}
