// Package ch renders the Cloud Hypervisor invocation for a guest and talks
// to its API socket for shutdown, pause, resume and info.
package ch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Spec is everything the argv needs; the guest package fills it from the
// guest record and the system closure.
type Spec struct {
	GuestDir string // /var/lib/repose/guests/<id>
	// Kernel and Initrd are the closure's on a Nix guest and the bundle's
	// vmlinuz and initramfs.img on an erofs guest (DECISIONS I-1480).
	Kernel string // <closure>/kernel
	Initrd string // <closure>/initrd
	// Init is the closure's init, on the kernel line as init=. Empty on
	// an erofs guest: its initramfs switches root to /sbin/init.
	Init string // <closure>/init
	// RootImage is an erofs guest's read-only root, the bundle's
	// rootfs.erofs (DECISIONS I-1458, I-1480): set, it is vda and the
	// guest's volume is vdb, both with explicit ids, there is no store
	// share, and the kernel line carries no init=. Empty is a Nix guest.
	RootImage string
	// Arriving says that part of RootImage is still on its way to the host
	// (DECISIONS I-2678); the machine's agent wrappers read it.
	Arriving     bool
	KernelParams string // contents of <closure>/kernel-params
	IP           string
	Gateway      string
	Netmask      string
	// MTU, when set and not 1500, goes on the kernel's ip= line, so the
	// guest's eth0 matches a NIC whose MTU the host raised (the Mac's
	// file-handle NIC, DECISIONS I-1668). Zero on Linux hosts.
	MTU       int
	Tap       string
	MAC       string
	CID       uint32
	VolumeDev string
	VCPUs     uint32
	MemMiB    uint64
	// NoTHP boots guest RAM as 4 KiB shmem (Cloud Hypervisor's thp=off,
	// no MADV_HUGEPAGE on the memfd), which reclaim can swap; an owned
	// host's default (DECISIONS I-1650). False keeps the hypervisor's
	// 2 MiB pages.
	NoTHP bool
	// DiskIOPS and DiskBytesPerSec are the disk's rate limiter, read and
	// write together, each a token bucket holding one second's worth
	// (DECISIONS I-450); zero leaves that one unlimited.
	DiskIOPS        uint64
	DiskBytesPerSec uint64
	StoreTag        string // ro-store
	// StoreDisk is the closure's read-only store image (nixbuild.Info);
	// set, it is a second virtio-blk disk, read-only, and the guest mounts
	// it as its lower store layer instead of the share. Empty on every
	// production closure today.
	StoreDisk string
	// Hostname is the guest's name on the kernel line (the project slug,
	// DECISIONS I-550); empty, or not a DNS label, leaves the closure's
	// default (repose-guest).
	Hostname string
	// AuthTag is the user's Claude login share (DECISIONS I-278); empty
	// when the guest has none (no user id recorded), and then no second
	// --fs is rendered.
	AuthTag string // claude-auth
	// FreePageReporting adds the balloon that hands freed guest pages
	// back to the host (Balloon, DECISIONS I-652).
	FreePageReporting bool
	// GPU attaches repose-vm's VirtIO-GPU Vulkan 1.4 device on owned
	// Apple Silicon Macs running macOS 27+ (DECISIONS I-2808). Never set
	// on Linux Cloud Hypervisor hosts.
	GPU       bool
	GPUShmMiB uint64
	GPULibDir string
}

// Paths under the guest directory.
func APISocket(dir string) string     { return filepath.Join(dir, "ch.sock") }
func VsockSocket(dir string) string   { return filepath.Join(dir, "vsock.sock") }
func ConsoleSocket(dir string) string { return filepath.Join(dir, "console.sock") }

// VirtiofsSocket lives in a subdirectory virtiofsd owns, since the guest
// directory itself is writable only by hostd and the hypervisor's user.
func VirtiofsSocket(dir string) string { return filepath.Join(dir, "virtiofsd", "virtiofsd.sock") }

// AuthSocket is the login share's virtiofsd socket, in its own directory
// for the same reason (DECISIONS I-278).
func AuthSocket(dir string) string { return filepath.Join(dir, "virtiofsd-auth", "virtiofsd.sock") }

// Hostname returns name when it is a DNS label (a-z, 0-9 and '-', 1 to 63
// characters, no leading or trailing '-'), and "" otherwise.
func Hostname(name string) string {
	if len(name) < 1 || len(name) > 63 || name[0] == '-' || name[len(name)-1] == '-' {
		return ""
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return ""
		}
	}
	return name
}

// ConsoleTTY is the guest's serial console on this architecture: Cloud
// Hypervisor's serial device is a 16550 at ttyS0 on x86_64 and a PL011 at
// ttyAMA0 on aarch64 (DECISIONS I-1374). hostd runs on the host whose
// guests it starts, so the host's own architecture is the guest's. The
// same split is in nix/guest/microvm.nix (the runner's bin/run and the
// base's console= line) and must stay in step with this one.
func ConsoleTTY() string {
	if runtime.GOARCH == "arm64" {
		return "ttyAMA0"
	}
	return "ttyS0"
}

// Cmdline renders the kernel command line: the closure's init and params,
// the serial console, the static address the guest's networkd reads and,
// when Hostname is a DNS label, the guest's name. systemd.hostname= wins
// over the closure's /etc/hostname, which the ip= name field alone does not
// (DECISIONS I-550).
//
// An erofs guest's line has no init= and no closure params: the initramfs
// mounts vda and vdb and hands over to /sbin/init, and panic=-1 reboot=t
// make a guest whose init fails end its VM, which hostd reports as a
// failed start, instead of hanging in the initramfs (DECISIONS I-1480).
func (s Spec) Cmdline() string {
	var parts []string
	if s.RootImage == "" {
		parts = append(parts, "init="+s.Init)
		if p := strings.TrimSpace(s.KernelParams); p != "" {
			parts = append(parts, p)
		}
	}
	host := Hostname(s.Hostname)
	ipArg := fmt.Sprintf("ip=%s::%s:%s:%s:eth0:off", s.IP, s.Gateway, s.Netmask, host)
	if s.MTU > 0 && s.MTU != 1500 {
		ipArg += fmt.Sprintf(":%d", s.MTU) // systemd-network-generator's [:mtu]
	}
	parts = append(parts, "console="+ConsoleTTY(), ipArg)
	if host != "" {
		parts = append(parts, "systemd.hostname="+host)
	}
	if s.RootImage != "" {
		parts = append(parts, "panic=-1", "reboot=t")
	}
	if s.Arriving {
		parts = append(parts, "repose.arriving=1")
	}
	return strings.Join(parts, " ")
}

// diskLimits renders the --disk rate limiter options: buckets refilled
// every second, so the size is the rate.
func (s Spec) diskLimits() string {
	var b strings.Builder
	if s.DiskBytesPerSec > 0 {
		fmt.Fprintf(&b, ",bw_size=%d,bw_refill_time=1000", s.DiskBytesPerSec)
	}
	if s.DiskIOPS > 0 {
		fmt.Fprintf(&b, ",ops_size=%d,ops_refill_time=1000", s.DiskIOPS)
	}
	return b.String()
}

// thp is the --memory option that turns the hypervisor's huge pages off.
func (s Spec) thp() string {
	if s.NoTHP {
		return ",thp=off"
	}
	return ""
}

// Args renders the cloud-hypervisor argv.
func (s Spec) Args() []string {
	args := []string{
		"cloud-hypervisor",
		"--api-socket", APISocket(s.GuestDir),
		"--kernel", s.Kernel,
		"--initramfs", s.Initrd,
		"--cmdline", s.Cmdline(),
		"--cpus", fmt.Sprintf("boot=%d", s.VCPUs),
		"--memory", fmt.Sprintf("size=%dM,shared=on%s", s.MemMiB, s.thp()),
		// image_type=raw: Cloud Hypervisor 53 refuses sector-0 writes on a
		// disk whose type it auto-detected, and ext4 keeps its superblock
		// there (DECISIONS I-63). direct=on: the volume is opened O_DIRECT,
		// so the guest's disk writes never sit in the host page cache. That
		// cache is charged to guest@<id>, whose MemoryMax is the guest's RAM
		// (all shmem, never reclaimable) plus a small overhead; buffered
		// writes filled the overhead with pages under writeback and the
		// kernel OOM-killed the hypervisor (DECISIONS I-230). The guest has
		// its own page cache; a second one on the host only doubled it.
		// The rate limiter is Cloud Hypervisor's own, applied before the
		// request reaches the volume, so it holds with direct=on and covers
		// nothing the host does to the volume itself (snapshots, restores).
	}
	// The store disk goes first: the guest's drive letters follow
	// microvm.nix's order, store disk then volumes, so with a store disk
	// the volume is /dev/vdb; the other way round stage 1 fscks the erofs
	// as its root (lab image 6, 2026-11-19).
	//
	// An erofs guest's root comes first for the same reason: the
	// initramfs mounts vda as the base and vdb as the volume. Both carry
	// an id, so vm.resize-disk names the volume and can never reach the
	// read-only root (DECISIONS I-1480). The root has no rate limiter:
	// it is the same read-only file for every guest on the host, so its
	// reads are mostly the host's page cache, and it is not the disk a
	// tenant's writes could take from another.
	switch {
	case s.RootImage != "":
		args = append(args,
			"--disk", "path="+s.RootImage+",image_type=raw,readonly=on,id="+RootID,
			"--disk", "path="+s.VolumeDev+",image_type=raw,direct=on,id="+VolumeID+s.diskLimits())
	default:
		if s.StoreDisk != "" {
			args = append(args, "--disk", "path="+s.StoreDisk+",image_type=raw,readonly=on")
		}
		args = append(args, "--disk", "path="+s.VolumeDev+",image_type=raw,direct=on"+s.diskLimits())
	}
	args = append(args, "--net", fmt.Sprintf("tap=%s,mac=%s", s.Tap, s.MAC))
	if s.RootImage == "" {
		args = append(args, "--fs", fmt.Sprintf("tag=%s,socket=%s", s.StoreTag, VirtiofsSocket(s.GuestDir)))
	}
	args = append(args,
		"--vsock", fmt.Sprintf("cid=%d,socket=%s", s.CID, VsockSocket(s.GuestDir)),
		"--serial", "socket="+ConsoleSocket(s.GuestDir),
		"--console", "off",
		// Cloud Hypervisor's default; written out so a build that flips the
		// default, or an operator reading ch.args, sees the filter is on.
		"--seccomp", "true",
	)
	if s.AuthTag != "" {
		args = append(args, "--fs", fmt.Sprintf("tag=%s,socket=%s", s.AuthTag, AuthSocket(s.GuestDir)))
	}
	if s.FreePageReporting {
		args = append(args, "--balloon", Balloon)
	}
	if s.GPU {
		args = append(args, "--gpu")
		if s.GPUShmMiB > 0 {
			args = append(args, "--gpu-shm-mib", strconv.FormatUint(s.GPUShmMiB, 10))
		}
		if s.GPULibDir != "" {
			args = append(args, "--gpu-lib-dir", s.GPULibDir)
		}
	}
	return args
}

// Client is the API-socket side.
type Client interface {
	// PowerButton presses the guest's ACPI power button: its systemd shuts
	// down in order, disks synced, with no guestd needed.
	PowerButton(ctx context.Context, sock string) error
	// Shutdown ends the VM at once, as a power cut does: what the guest had
	// not written to its disk is lost.
	Shutdown(ctx context.Context, sock string) error
	Pause(ctx context.Context, sock string) error
	Resume(ctx context.Context, sock string) error
	Info(ctx context.Context, sock string) (json.RawMessage, error)
	// ResizeDisk tells the hypervisor a disk's backing device grew, so the
	// guest's virtio-blk reports the new capacity (vm.resize-disk).
	ResizeDisk(ctx context.Context, sock, id string, newSize uint64) error
	// Version is the version of the hypervisor this host starts now,
	// "53.0", or "" where versions are not compared (a Mac).
	Version(ctx context.Context) (string, error)
	// RunningVersion is the version of the hypervisor behind sock: a guest
	// started before an update runs on the one it was started with.
	RunningVersion(ctx context.Context, sock string) (string, error)
}

// DiskID is the identifier Cloud Hypervisor gives a Nix guest's volume
// (the first --disk without an explicit id).
const DiskID = "_disk0"

// RootID and VolumeID are an erofs guest's two disks, named on the argv
// (DECISIONS I-1480): vda the read-only rootfs.erofs, vdb the volume.
const (
	RootID   = "vda"
	VolumeID = "vdb"
)

// VolumeDiskID is the id of the guest's volume, the only disk
// vm.resize-disk may target: vdb on an erofs guest, the second implicit
// id behind a store disk, the first otherwise. A guest keeps the disks
// it booted with until its next start, so this is read from the Spec its
// running hypervisor was started with.
func (s Spec) VolumeDiskID() string {
	switch {
	case s.RootImage != "":
		return VolumeID
	case s.StoreDisk != "":
		return "_disk1"
	}
	return DiskID
}

// HTTP talks to the API socket over HTTP/unix.
type HTTP struct {
	Timeout time.Duration
	// VersionArgv is what prints the version, usually cloud-hypervisor --version.
	VersionFn func(ctx context.Context) (string, error)
}

func (h *HTTP) client(sock string) *http.Client {
	t := h.Timeout
	if t == 0 {
		t = 10 * time.Second
	}
	return &http.Client{Timeout: t, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		// Every call builds a Transport here and drops it. Without this,
		// each one keeps its connection alive in an idle pool nothing
		// ever closes -- the discarded Transport is never collected,
		// because its persistConn's readLoop goroutine holds a
		// reference -- so one connection leaked per API call, for the
		// life of hostd. Cloud Hypervisor's API accepts ten
		// (micro_http MAX_CONNECTIONS), so about ten calls made a guest
		// permanently unreachable: no resume, no stop, no snapshot, and
		// the tenant's running session lost with the hypervisor that
		// had to be killed to recover it (I-920, the cause of I-912's
		// and I-914's incident).
		//
		// Closing per call rather than caching a client per socket,
		// because Snapshot copies this struct (`long := *h`), so a
		// mutex or sync.Map here would be copied with it. A connect to
		// a unix socket costs microseconds and these calls are rare.
		DisableKeepAlives: true,
	}}
}

func (h *HTTP) put(ctx context.Context, sock, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://localhost/api/v1/"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.client(sock).Do(req)
	if err != nil {
		return nil, fmt.Errorf("ch api %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()                // body drained below
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // error bodies are informational only
	if resp.StatusCode >= 300 {
		return body, fmt.Errorf("ch api %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (h *HTTP) get(ctx context.Context, sock, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/v1/"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.client(sock).Do(req)
	if err != nil {
		return nil, fmt.Errorf("ch api %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }() // body read below
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		// With the body, as put and putJSON have always done. Without
		// it, a wake that could not reach a live VM logged `ch api
		// vm.info: status 503` for three hours while the body said
		// `{"error": "Too many open connections"}`, which is the whole
		// diagnosis: CH had accepted its cap of API connections and
		// reaped none of them (I-912).
		return body, fmt.Errorf("ch api %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (h *HTTP) putJSON(ctx context.Context, sock, path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://localhost/api/v1/"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client(sock).Do(req)
	if err != nil {
		return fmt.Errorf("ch api %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()               // body drained below
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // error bodies are informational only
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ch api %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(out)))
	}
	return nil
}

// ResizeDisk implements Client. Without it an lvextend on the host is
// invisible to the guest: virtio-blk keeps the capacity it was created
// with and resize2fs has nothing to grow (DECISIONS I-66).
func (h *HTTP) ResizeDisk(ctx context.Context, sock, id string, newSize uint64) error {
	return h.putJSON(ctx, sock, "vm.resize-disk", map[string]any{"id": id, "desired_size": newSize})
}

// Shutdown ends the guest and then the hypervisor process. vm.shutdown
// alone tears the VM down but leaves the VMM waiting for a new one, so
// the unit stayed active and every fallback stop waited 15 s more before
// the kill (host-01, 2026-09-23 04:04:35-04:04:50; DECISIONS I-186).
func (h *HTTP) Shutdown(ctx context.Context, sock string) error {
	_, err := h.put(ctx, sock, "vm.shutdown")
	if _, verr := h.put(ctx, sock, "vmm.shutdown"); err == nil {
		err = verr
	}
	return err
}

// PowerButton implements Client.
func (h *HTTP) PowerButton(ctx context.Context, sock string) error {
	_, err := h.put(ctx, sock, "vm.power-button")
	return err
}

func (h *HTTP) Pause(ctx context.Context, sock string) error {
	_, err := h.put(ctx, sock, "vm.pause")
	return err
}

func (h *HTTP) Resume(ctx context.Context, sock string) error {
	_, err := h.put(ctx, sock, "vm.resume")
	return err
}

func (h *HTTP) Info(ctx context.Context, sock string) (json.RawMessage, error) {
	b, err := h.get(ctx, sock, "vm.info")
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// The VM states vm.info reports that hostd acts on.
const (
	StateRunning = "Running"
	StatePaused  = "Paused"
)

// VMState is the `state` field of a vm.info body: "Running", "Paused",
// "Created", "Shutdown" or "" when the body cannot be read. It is what
// tells an idle pause (DECISIONS I-818) from a guest whose vCPUs run, and
// the park reads it before pausing a guest that may be paused already:
// Cloud Hypervisor refuses a second vm.pause, and that refusal once
// discarded a park image and cost a guest its memory (I-796).
func VMState(info json.RawMessage) string {
	var v struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(info, &v); err != nil {
		return ""
	}
	return v.State
}

func (h *HTTP) Version(ctx context.Context) (string, error) {
	if h.VersionFn == nil {
		return "", nil
	}
	s, err := h.VersionFn(ctx)
	return ShortVersion(s), err
}

// RunningVersion implements Client.
func (h *HTTP) RunningVersion(ctx context.Context, sock string) (string, error) {
	if h.VersionFn == nil {
		return "", nil
	}
	b, err := h.get(ctx, sock, "vmm.ping")
	if err != nil {
		return "", err
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return "", err
	}
	return ShortVersion(v.Version), nil
}

var versionRe = regexp.MustCompile(`(\d+)\.(\d+)`)

// ShortVersion is the first MAJOR.MINOR in s ("cloud-hypervisor v53.0",
// "53.0.0"), "" when there is none.
func ShortVersion(s string) string { return versionRe.FindString(s) }

// UnnamedSaveVersion is what wrote a save that names no version: hostd did
// not fill it in before DECISIONS I-2695, and each host ran this one.
const UnnamedSaveVersion = "53.0"

// Opens reports whether hypervisor version v reads a save that version
// saved wrote: its own and an older one's (53 to 54 and 55, and 54 to 55,
// measured; 54 refuses what 55 wrote, and 53 what either did). A version
// that cannot be told opens it: the hypervisor itself then says.
func Opens(v, saved string) bool {
	if saved == "" {
		saved = UnnamedSaveVersion
	}
	a, b := versionRe.FindStringSubmatch(v), versionRe.FindStringSubmatch(saved)
	if a == nil || b == nil {
		return true
	}
	for i := 1; i <= 2; i++ {
		x, _ := strconv.Atoi(a[i]) // digits, by the pattern
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return true
}

// Fake records API calls.
type Fake struct {
	mu    sync.Mutex
	Calls []string
	// ResizeIDs is the disk id of every ResizeDisk, in order.
	ResizeIDs []string
	// OnPowerButton runs at each PowerButton that did not fail.
	OnPowerButton func(sock string)
	Fail          map[string]error
	Ver           string
	paused        map[string]bool // vm.info says Paused between a pause and a resume
}

func (f *Fake) record(op, sock string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, op+" "+sock)
	return f.Fail[op]
}

// PowerButton is recorded; OnPowerButton is the guest that hears it.
func (f *Fake) PowerButton(_ context.Context, sock string) error {
	err := f.record("power-button", sock)
	if err == nil && f.OnPowerButton != nil {
		f.OnPowerButton(sock)
	}
	return err
}

func (f *Fake) Shutdown(_ context.Context, sock string) error {
	f.setPaused(sock, false)
	return f.record("shutdown", sock)
}

// Pause refuses a VM that is paused already, as Cloud Hypervisor does
// (vm.pause answers 404 for a VM that is not running): without that a
// unit test of a park over an idle pause passes while the host loses
// the guest's memory (DECISIONS I-818, I-796).
func (f *Fake) Pause(_ context.Context, sock string) error {
	if err := f.record("pause", sock); err != nil {
		return err
	}
	f.mu.Lock()
	already := f.paused[sock]
	f.mu.Unlock()
	if already {
		return fmt.Errorf("ch: vm.pause: 404: the VM is not running")
	}
	f.setPaused(sock, true)
	return nil
}

func (f *Fake) Resume(_ context.Context, sock string) error {
	err := f.record("resume", sock)
	if err == nil {
		f.setPaused(sock, false)
	}
	return err
}

func (f *Fake) setPaused(sock string, p bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paused == nil {
		f.paused = map[string]bool{}
	}
	f.paused[sock] = p
}
func (f *Fake) ResizeDisk(_ context.Context, sock, id string, _ uint64) error {
	f.mu.Lock()
	f.ResizeIDs = append(f.ResizeIDs, id)
	f.mu.Unlock()
	return f.record("resize-disk", sock)
}

// Resizes returns the disk ids ResizeDisk was called with.
func (f *Fake) Resizes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ResizeIDs...)
}
func (f *Fake) Info(_ context.Context, sock string) (json.RawMessage, error) {
	if err := f.record("info", sock); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paused[sock] {
		return json.RawMessage(`{"state":"Paused"}`), nil
	}
	return json.RawMessage(`{"state":"Running"}`), nil
}
func (f *Fake) Version(context.Context) (string, error) { return ShortVersion(f.Ver), nil }
func (f *Fake) RunningVersion(context.Context, string) (string, error) {
	return ShortVersion(f.Ver), nil
}
