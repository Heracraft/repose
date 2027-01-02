package basedisk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// RootNode is the machine's root in its own directory: a device, or a link to
// a socket on a Mac, while the image arrives, and then a link to the finished
// file, so whatever starts the machine's hypervisor again opens the file.
const RootNode = "root.img"

// RootSocket is the per-guest NBD socket beside RootNode on a Mac: present
// until the VM disconnects and base-disk detaches it (or a fresh start removes
// it). Virtualization.framework refuses to restore an NBD-saved state onto a
// regular file (VZErrorCode 12), so hostd refuses saves while RootSocket is
// present (DECISIONS I-2694).
const RootSocket = "root.nbd"

// Units starts a server as a service of its own.
type Units interface {
	Run(ctx context.Context, unit string, props, argv []string) error
	IsActive(ctx context.Context, unit string) (bool, error)
	Stop(ctx context.Context, unit string) error
	Kill(ctx context.Context, unit string) error
}

// Host is hostd's side: it starts servers and asks them for disks.
type Host struct {
	Units Units
	// Exe is the program a server runs, hostd itself when empty. A server
	// runs a copy of its own, so that it comes back as itself after a crash
	// whatever hostd the host has by then.
	Exe string
}

// Unit is the unit of the server of the image in dir.
func Unit(dir string) string { return "repose-base-" + filepath.Base(dir) + ".service" }

// ErrFailed is an image that cannot come in parts.
var ErrFailed = errors.New("the image cannot come in parts")

// Start makes sure a server fetches the image cfg names into dir.
func (h *Host) Start(ctx context.Context, dir string, cfg Config) error {
	if _, err := os.Stat(filepath.Join(dir, failedFile)); err == nil {
		return ErrFailed
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if was, err := os.ReadFile(filepath.Join(dir, configFile)); err == nil && !bytes.Equal(was, b) {
		// What is there is of other files. Machines that read it keep it, and
		// this image comes another way.
		h.Forget(ctx, dir)
		if _, err := os.Stat(filepath.Join(dir, configFile)); err == nil {
			return ErrFailed
		}
	}
	if on, err := h.Units.IsActive(ctx, Unit(dir)); err == nil && on {
		return nil
	}
	if !Supported() {
		return ErrFailed
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	exe := h.Exe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return err
		}
	}
	bin := filepath.Join(dir, exeFile)
	if _, err := os.Stat(bin); err != nil {
		if err := copyFile(exe, bin); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, configFile), b, 0o600); err != nil {
		return err
	}
	return h.run(ctx, dir)
}

func (h *Host) run(ctx context.Context, dir string) error {
	return h.Units.Run(ctx, Unit(dir), []string{
		"Restart=on-failure", "RestartSec=1", "StartLimitIntervalSec=0",
		// A machine's root hangs on it.
		"OOMScoreAdjust=-800",
		// A shutdown ends the machines, then this, then the volume its files
		// are on. The slice stands for the machines: a machine's unit that
		// named this one would keep it loaded after it stopped, and systemd
		// makes no unit anew that it has loaded.
		"Before=guests.slice",
		"After=repose-images-volume.service blk-availability.service", "RequiresMountsFor=" + dir,
	}, []string{filepath.Join(dir, exeFile), "base-disk", dir})
}

// Resume starts the server of dir again when an earlier one left it
// unfinished and none runs; false when there is nothing to finish.
func (h *Host) Resume(ctx context.Context, dir string) (bool, error) {
	if _, err := os.Stat(filepath.Join(dir, failedFile)); err == nil && len(readDisks(dir)) == 0 {
		return false, nil
	}
	if _, err := os.Stat(filepath.Join(dir, configFile)); err != nil {
		return false, nil
	}
	if on, err := h.Units.IsActive(ctx, Unit(dir)); err == nil && on {
		return true, nil
	}
	return true, h.run(ctx, dir)
}

// Forget ends dir's server and takes its files, for an image that comes
// another way. One that machines still read from stays: only its directory
// goes, when the whole image takes its place.
func (h *Host) Forget(ctx context.Context, dir string) {
	if len(readDisks(dir)) > 0 {
		return
	}
	_ = h.Units.Stop(ctx, Unit(dir)) // one that is not there is stopped
	for _, n := range []string{PartialFile, IndexFile, IndexFile + ".pieces", disksFile, failedFile, sockFile, exeFile, lockFile, configFile} {
		_ = os.Remove(filepath.Join(dir, n)) // the plain fetch replaces the directory
	}
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // read only
	tmp := to + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, to)
}

func (h *Host) ask(ctx context.Context, dir, method, path string, body, out any) error {
	c := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, sockFile))
		},
	}}
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://base"+path, in)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // read below
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("base disk server: %s", bytes.TrimSpace(msg))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out)
}

// Status asks dir's server how far it is.
func (h *Host) Status(ctx context.Context, dir string) (st Status, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err = h.ask(ctx, dir, http.MethodGet, "/status", nil, &st); err == nil {
		return st, nil
	}
	if len(readDisks(dir)) == 0 {
		if why, rerr := os.ReadFile(filepath.Join(dir, failedFile)); rerr == nil {
			return Status{Phase: Failed, Reason: string(why)}, nil
		}
	}
	return Status{}, err
}

// HasDisks reports whether dir's on-disk record still lists any machine of
// this boot reading from its server.
func (*Host) HasDisks(dir string) bool { return len(readDisks(dir)) > 0 }

// Kill ends a server that gives no answer. It starts again by itself and takes
// over the disks and what is here of the image; a machine's reads wait for it.
func (h *Host) Kill(ctx context.Context, dir string) error { return h.Units.Kill(ctx, Unit(dir)) }

// Attach gives guest, whose directory is guestDir, a disk for its
// hypervisor's user and group to read. It waits until the disk can answer,
// and not longer than a server in order takes.
func (h *Host) Attach(ctx context.Context, dir, guest, guestDir string, uid, gid int) (d Disk, err error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return d, h.ask(ctx, dir, http.MethodPost, "/attach", attachRequest{Guest: guest, Dir: guestDir, UID: uid, GID: gid}, &d)
}

// Drop fails the reads guest's hypervisor still waits for, so that it can
// end. With no server to ask it detaches the device itself.
func (h *Host) Drop(ctx context.Context, dir, guest string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var none struct{}
	if h.ask(ctx, dir, http.MethodPost, "/drop?guest="+guest, nil, &none) != nil {
		detachDead(dir, guest)
	}
}

// OnImage is whether the machine whose directory is guestDir reads an image
// that is still arriving: its root there is a device or a socket.
func (*Host) OnImage(guestDir string) bool {
	// A link to nothing is none: that machine is long gone.
	st, err := os.Stat(filepath.Join(guestDir, RootNode))
	return err == nil && st.Mode()&(os.ModeDevice|os.ModeSocket) != 0
}

// OnNBD reports whether guestDir still holds an NBD root socket (Mac). True
// from an arriving boot until the machine stops and detaches or starts fresh.
func OnNBD(guestDir string) bool {
	st, err := os.Lstat(filepath.Join(guestDir, RootSocket))
	return err == nil && st.Mode()&os.ModeSocket != 0
}
