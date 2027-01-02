package guest

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/basedisk"
	"github.com/heracraft/repose/internal/hostd/baseimg"
)

// partImage is basedisk without a kernel: an image of which a boot's blocks
// are here, until whole says that all of it is.
type partImage struct {
	mu      sync.Mutex
	dir     string
	rootfs  string
	fail    bool // no machine gets a disk
	moves   bool // more of the image is here each time somebody asks
	done    int64
	on      map[string]bool
	dropped []string
}

func (p *partImage) Start(_ context.Context, dir string, cfg basedisk.Config) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dir, p.rootfs = dir, cfg.Files[2]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, f := range cfg.Files[:2] {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			return err
		}
	}
	return nil
}
func (p *partImage) Resume(context.Context, string) (bool, error) { return false, nil }
func (p *partImage) Forget(context.Context, string)     {}
func (p *partImage) Kill(context.Context, string) error { return nil }
func (p *partImage) HasDisks(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.on) > 0
}
func (p *partImage) Status(_ context.Context, dir string) (basedisk.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dir != dir {
		return basedisk.Status{}, os.ErrNotExist
	}
	if p.moves {
		p.done++
	}
	return basedisk.Status{Phase: basedisk.Arriving, Disks: len(p.on), BootDone: 1, BootAll: 1, Done: p.done, All: 1 << 20}, nil
}
func (p *partImage) Attach(_ context.Context, _, guest, guestDir string, _, _ int) (basedisk.Disk, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return basedisk.Disk{}, os.ErrPermission
	}
	p.on[guestDir] = true
	if err := os.WriteFile(filepath.Join(guestDir, basedisk.RootNode), nil, 0o600); err != nil {
		return basedisk.Disk{}, err
	}
	return basedisk.Disk{Path: filepath.Join(guestDir, basedisk.RootNode), Dev: "/dev/dm-7"}, nil
}
func (p *partImage) Drop(_ context.Context, _, guest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropped = append(p.dropped, guest)
}
func (p *partImage) OnImage(guestDir string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.on[guestDir]
}
func (p *partImage) whole(t *testing.T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.WriteFile(filepath.Join(p.dir, p.rootfs), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.on = map[string]bool{}
}

func arrivingHarness(t *testing.T, mut func(*Config)) (*harness, *partImage, *hostdv1.CreateGuest) {
	p := &partImage{on: map[string]bool{}}
	h := newHarnessWith(t, mut, func(d *Deps) { d.Arriving = p })
	h.m.d.Images.Parts = p
	c := h.erofsCreate(gid1, "2026.12.24.1", nil)
	c.BaseImage.BlocksUrl, c.BaseImage.BlocksSha256 = "https://x.test/amd64-rootfs.blocks", strings.Repeat("a", 64)
	return h, p, c
}

// A host's first machine starts on the part of its image that is here, is
// never paused or parked before the image is whole, and can be after.
func TestMachineOnAnArrivingImage(t *testing.T) {
	h, p, c := arrivingHarness(t, nil)
	h.mustOK(cmd(c))
	argv, props := h.unitOf(gid1)
	if !slices.ContainsFunc(argv, func(a string) bool {
		return strings.Contains(a, "path="+filepath.Join(h.m.guestDir(gid1), basedisk.RootNode)+",")
	}) {
		t.Errorf("the root is not the device: %v", argv)
	}
	if !slices.Contains(props, "DeviceAllow=/dev/dm-7 r") {
		t.Errorf("the unit may not read its root: %v", props)
	}
	if r := h.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1})).GetPause(); r.Paused || r.WhyNot != whyImageArriving {
		t.Errorf("pause: %+v", r)
	}
	if r := h.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1})).GetFreeze(); r.Frozen || r.WhyNot != whyImageArriving {
		t.Errorf("freeze: %+v", r)
	}
	if r := h.m.parkGuest(t.Context(), gid1, ParkOperator, time.Time{}); r.Outcome != "skipped" || r.Reason != SkipArriving {
		t.Errorf("park: %+v", r)
	}
	p.whole(t)
	h.pauseOK(gid1)
	h.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1}))
	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	h.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	argv, _ = h.unitOf(gid1)
	if !slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "path="+filepath.Join(p.dir, baseimg.RootfsFile)+",") }) {
		t.Errorf("the next start does not read the file: %v", argv)
	}
}

// On a Mac, once the image is whole, a VM started on NBD still keeps root.nbd
// until it stops. Idle pause works, while freeze and park are refused until
// its next cold start removes root.nbd (DECISIONS I-2694).
func TestMacNBDRootSaveGuard(t *testing.T) {
	shortGuests, err := os.MkdirTemp("/tmp", "g-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortGuests) })
	h, p, c := arrivingHarness(t, func(cfg *Config) { cfg.GuestsDir = shortGuests })
	h.mustOK(cmd(c))
	// Simulate Mac root.nbd socket beside root.img.
	sock := filepath.Join(h.m.guestDir(gid1), basedisk.RootSocket)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p.whole(t)

	// Image is whole: pause succeeds, freeze and park stay refused while root.nbd exists.
	if r := h.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1})).GetFreeze(); r.Frozen || r.WhyNot != whyImageArriving {
		t.Errorf("freeze while root.nbd exists: %+v", r)
	}
	if r := h.m.parkGuest(t.Context(), gid1, ParkOperator, time.Time{}); r.Outcome != "skipped" || r.Reason != SkipArriving {
		t.Errorf("park while root.nbd exists: %+v", r)
	}
	h.pauseOK(gid1)
	h.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1}))

	// Cold restart clears root.nbd so freeze/park are no longer blocked by NBD.
	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	_ = ln.Close()
	h.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if basedisk.OnNBD(h.m.guestDir(gid1)) {
		t.Fatal("root.nbd still present after cold restart on whole image")
	}
}

// A machine that gets no such disk waits for the whole image and starts.
func TestNoDiskWaitsForTheWholeImage(t *testing.T) {
	h, p, c := arrivingHarness(t, nil)
	p.fail = true
	go func() {
		time.Sleep(300 * time.Millisecond)
		p.whole(t)
	}()
	h.mustOK(cmd(c))
	argv, _ := h.unitOf(gid1)
	if !slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "path="+filepath.Join(p.dir, baseimg.RootfsFile)+",") }) {
		t.Errorf("the root is not the file: %v", argv)
	}
}

// A machine whose boot takes longer than a start may, because its reads wait
// for a slow line, is not given up while the image goes on arriving.
func TestASlowBootHasTimeWhileTheImageArrives(t *testing.T) {
	h, p, c := arrivingHarness(t, func(c *Config) { c.ReadyTimeout = 500 * time.Millisecond })
	p.moves = true
	h.noBoot[gid1] = true
	started := time.Now()
	go func() {
		time.Sleep(1700 * time.Millisecond)
		h.mu.Lock()
		delete(h.noBoot, gid1)
		h.mu.Unlock()
		if err := h.sd.OnRun(GuestUnit(gid1), []string{"--disk", "path=" + filepath.Join(h.m.guestDir(gid1), basedisk.RootNode) + ",readonly=on,id=vda"}); err != nil {
			t.Error(err)
		}
	}()
	h.mustOK(cmd(c))
	if h.runs(gid1) != 1 || h.guest(gid1).State != StateRunning || time.Since(started) < 1700*time.Millisecond {
		t.Errorf("%d starts, %s", h.runs(gid1), h.guest(gid1).State)
	}
}

// A destroy does not wait for the image its machine's create waits for.
func TestDestroyEndsTheWaitForTheImage(t *testing.T) {
	h, p, c := arrivingHarness(t, func(c *Config) { c.ReadyTimeout = 500 * time.Millisecond })
	p.moves = true
	h.noBoot[gid1] = true
	h.m.Dispatch(cmd(c))
	for {
		if g, err := h.m.d.State.GetGuest(gid1); err == nil && g.State == StateStarting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.m.Dispatch(cmd(&hostdv1.DestroyGuest{GuestId: gid1}))
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, err := h.m.d.State.GetGuest(gid1); err != nil {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("the destroy still waits")
		}
	}
}

// A machine that does not come up on part of its image, because the line went
// away under it, is booted again from the whole one.
func TestABootThatStarvesWaitsForTheWholeImage(t *testing.T) {
	h, p, c := arrivingHarness(t, func(c *Config) { c.ReadyTimeout = 300 * time.Millisecond })
	h.noBoot[gid1] = true
	go func() {
		time.Sleep(time.Second) // the first boot has given up by then
		h.mu.Lock()
		delete(h.noBoot, gid1)
		h.mu.Unlock()
		p.whole(t)
	}()
	h.mustOK(cmd(c))
	argv, _ := h.unitOf(gid1)
	if h.runs(gid1) != 2 || h.guest(gid1).State != StateRunning || !slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "path="+filepath.Join(p.dir, baseimg.RootfsFile)+",") }) {
		t.Errorf("%s, %v", h.guest(gid1).State, argv)
	}
}

// A hypervisor that exits during an arriving boot ends waitBoot at once via
// watchBootExit instead of waiting through the rest of the download.
func TestWatchBootExitDuringArrivingBoot(t *testing.T) {
	h, p, c := arrivingHarness(t, func(cfg *Config) { cfg.ReadyTimeout = 400 * time.Millisecond })
	h.m.d.RestartOnExit = true
	p.moves = true
	h.noBoot[gid1] = true

	go func() {
		for {
			if a, err := h.sd.IsActive(t.Context(), GuestUnit(gid1)); err == nil && a {
				_ = h.sd.Stop(t.Context(), GuestUnit(gid1))
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	start := time.Now()
	createCmd := cmd(c)
	h.m.Dispatch(createCmd)

	done := make(chan *hostdv1.Result, 1)
	go func() {
		for {
			h.rec.mu.Lock()
			for _, r := range h.rec.results {
				if r.CommandId == createCmd.CommandId {
					h.rec.mu.Unlock()
					done <- r
					return
				}
			}
			h.rec.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
		}
	}()

	select {
	case res := <-done:
		if res.GetOk() {
			t.Fatalf("expected CreateGuest error after hypervisor exit, got ok")
		}
		if d := time.Since(start); d > 2500*time.Millisecond {
			t.Fatalf("watchBootExit cancellation was slow: %s", d)
		}
		if h.runs(gid1) != 1 {
			t.Fatalf("expected 1 boot attempt after hypervisor exit, got %d", h.runs(gid1))
		}
		p.mu.Lock()
		dropped := len(p.dropped)
		p.mu.Unlock()
		if dropped == 0 {
			t.Fatal("expected dropArriving to be called when hypervisor exited during arriving boot")
		}
	case <-time.After(3500 * time.Millisecond):
		p.mu.Lock()
		p.moves = false
		p.mu.Unlock()
		h.m.Dispatch(cmd(&hostdv1.DestroyGuest{GuestId: gid1}))
		t.Fatal("waitBoot ignored watchBootExit cancellation on arriving boot")
	}
}
