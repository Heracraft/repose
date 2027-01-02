// Package guest is hostd's state machine: it turns Commands from the api
// into guests, serialising commands per guest, bounding concurrency per
// host, writing every transition to bbolt before acting on it, and
// answering a repeated command_id with the stored result.
package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/connectors"
	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/gcroot"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/localedge"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/metrics"
	"github.com/heracraft/repose/internal/hostd/mount"
	hnet "github.com/heracraft/repose/internal/hostd/net"
	"github.com/heracraft/repose/internal/hostd/nixbuild"
	"github.com/heracraft/repose/internal/hostd/snapshot"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/storeview"
	"github.com/heracraft/repose/internal/hostd/systemd"
	"github.com/heracraft/repose/internal/hostd/voice"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/hostd/workspaceimg"
	"github.com/heracraft/repose/internal/obs"
)

// Guest states, the enum in docs/interfaces/README.md.
const (
	StateCreating   = "creating"
	StateBuilding   = "building"
	StateStarting   = "starting"
	StateRunning    = "running"
	StateStopping   = "stopping"
	StateStopped    = "stopped"
	StateRestoring  = "restoring"
	StateDestroying = "destroying"
	StateDestroyed  = "destroyed"
	StateError      = "error"
)

// Error codes from docs/interfaces/grpc-hostd.md.
const (
	CodeInvalidArgument      = "invalid_argument"
	CodeNotFound             = "not_found"
	CodeAlreadyExists        = "already_exists"
	CodeInsufficientCapacity = "insufficient_capacity"
	CodeBuildFailed          = "build_failed"
	CodeBuildTimeout         = "build_timeout"
	CodeEvalFailed           = "eval_failed"
	CodeClosureTooLarge      = "closure_too_large"
	CodeGuestUnresponsive    = "guest_unresponsive"
	CodeInternal             = "internal"
	// CodeStorePathHidden is guestd's Switch refusal of a closure an
	// overlayfs whiteout in the guest's store hides (DECISIONS I-589).
	CodeStorePathHidden = "store_path_hidden"
	// CodeBootFailed (bootfail.go) is the eleventh, since I-592, and
	// CodeVolumeUnavailable (pool.go) the twelfth, since I-644.
)

// Reserved secret names (DECISIONS I-10).
const (
	SecretHostKey  = "ssh_host_ed25519_key"
	SecretHostCert = "ssh_host_ed25519_key-cert.pub"
	SecretUserCA   = "user_ca.pub"
)

// Class is a size class. DiskIOPS and DiskMBps cap the guest's disk, read
// and write together, so one guest cannot take the shared data disk from
// the others (DECISIONS I-450).
type Class struct {
	// VCPUs is the vCPU count the hypervisor boots the guest with, and
	// the base of the cgroup's CPU budget on a host that does not burst.
	// It is a whole number because Cloud Hypervisor takes one; what the
	// class *sells* is MilliVCPUs, which is a half on `tiny`.
	VCPUs uint32
	// MilliVCPUs is the guest CPU the class sells, in thousandths of a
	// vCPU (DECISIONS I-1168): tiny 500, small 1000, large 2000, xl 4000,
	// which is 4 GB of the class's memory per vCPU for all four. This is
	// the number placement (I-736), the seat count (I-739), the 1.5 ratio
	// (I-734), the cgroup quota and the cgroup weight (I-737) read.
	// Thousandths, because I-784's ratio has no whole answer below 4 GB.
	MilliVCPUs uint32
	// CeilingVCPUs is the most cores a guest of this class may use when
	// the host has them idle, and the vCPU count it boots with on a host
	// that names the `burst` feature (DECISIONS I-1126). VCPUs stays what
	// the class sells and what placement, the seat count and the cgroup
	// weight count; nothing above it is sold, promised or kept.
	CeilingVCPUs uint32
	MemMiB       uint64
	DiskIOPS     uint64
	DiskMBps     uint64
	// Shared marks the shape a guest on a host its user owns boots with
	// (DECISIONS I-1626): no class, every vCPU the host has, the host's
	// placeable memory, no disk caps, and a unit that shares the host
	// with the other guests instead of holding a slice of it
	// (GuestUnitProps). Only ownedClass sets it.
	Shared bool
}

// Classes are the four size classes from DESIGN.md §5: 4 GB of memory
// per guest vCPU, uniformly across the four (DECISIONS I-784 amending
// R3-2, I-1168 adding `tiny`). `tiny` sells half a core for its 2 GB,
// so it boots one vCPU and its cgroup holds it to 50 percent of it. The disk caps are each at most a quarter of a host data disk's
// 16,000 IOPS and 600 MB/s. A running guest keeps the vCPUs it was
// started with: VCPUs reaches the hypervisor only through create.go's
// ch.Spec (--cpus boot=), and a park/restore does not carry it --
// ch.RestoreArgs has no --cpus and the count comes from the saved VM
// state -- so after a host restart a guest kept from before I-784 runs
// its old vCPU threads inside the new, halved CPUQuota until its first
// cold start. MemMiB and the disk caps are unchanged by I-784.
//
// CeilingVCPUs is the burst ceiling of each class (owner, 2026-11-04;
// DECISIONS I-1126): tiny 2, small 4, large 6, xl 8. A guest boots with that many
// vCPUs only on a host that has the `burst` feature; its cgroup still
// starts at the base quota, and the controller is the only thing that
// raises it. Memory does not burst, so the ceiling is also the worst case
// for memory per `nproc`: 1.0 GB on a tiny, 1.0 on a small, 1.33 on a
// large, 2.0 on an xl, against 4.0 today.
var Classes = map[string]Class{
	"tiny":  {VCPUs: 1, MilliVCPUs: 500, CeilingVCPUs: 2, MemMiB: 2048, DiskIOPS: 1000, DiskMBps: 40},
	"small": {VCPUs: 1, MilliVCPUs: 1000, CeilingVCPUs: 4, MemMiB: 4096, DiskIOPS: 2000, DiskMBps: 80},
	"large": {VCPUs: 2, MilliVCPUs: 2000, CeilingVCPUs: 6, MemMiB: 8192, DiskIOPS: 3000, DiskMBps: 120},
	"xl":    {VCPUs: 4, MilliVCPUs: 4000, CeilingVCPUs: 8, MemMiB: 16384, DiskIOPS: 4000, DiskMBps: 150},
}

// OverheadMiB is what guest@<id> may hold beyond the guest's RAM. The RAM
// is a shared memfd (virtio-fs needs shared=on), charged to the unit as
// shmem and never reclaimable, so everything else Cloud Hypervisor holds
// has to fit here: its own heap, page tables and KVM's second-level ones
// (about 4 MiB per GiB of RAM), io_uring and slab, and the page cache of
// the kernel and initrd it read. With the disk opened O_DIRECT that is
// under 150 MiB for xl (DECISIONS I-230); the rest is margin. virtiofsd is
// its own unit (virtiofsd@<id>, MemoryMax=1G), as is the login share
// (virtiofsd-auth@<id>, MemoryMax=64M, I-278); neither is in this number.
// Placement (FreeMemBytes) and the api count class RAM plus this.
const OverheadMiB = 512

// HighMarginMiB puts MemoryHigh this far below MemoryMax: past it the
// kernel reclaims the unit's page cache on every allocation and throttles
// the allocating thread instead of invoking the OOM killer, which at
// MemoryMax has only the hypervisor to kill (DECISIONS I-230).
const HighMarginMiB = 128

// CPUWeightPerVCPU sets each guest's cgroup v2 cpu.weight from its class,
// so that under contention the host's cycles divide in proportion to the
// vCPUs the tenant paid for instead of equally (DECISIONS I-737): tiny
// 25, small 50, large 100, xl 200. It multiplies MilliVCPUs and is then
// divided by a thousand, so the three old weights are unchanged and a
// `tiny` sits at half a `small` (I-1168). The anchor is the default class: large keeps the
// 100 every guest had, which is also what virtiofsd@<id> and
// virtiofsd-auth@<id> have — they are this guest's siblings in
// guests.slice and sit on its store-read path, so no guest is given more
// than twice their weight. It divides contention; it does not add
// capacity.
//
// The multiplier doubled with I-784, from 25 to 50, because the classes'
// vCPUs halved and the three weights are the thing I-737 chose, not the
// multiplier: the classes are still 1:2:4 to each other, and large still
// sits at virtiofsd's own 100. Letting the multiplier stand would have
// moved every guest to half the weight of the virtiofsd serving it,
// which is a change to who wins contention that no entry asked for.
const CPUWeightPerVCPU = 50

// Error is a command failure with its documented code.
type Error struct {
	Code         string
	Message      string
	FragmentLine int32
	PersonalLine int32 // the line in personal.nix (machine.nix), DECISIONS I-490
	// ConsoleTail is the end of the console of a boot that never reached
	// Ready (I-592): tenant output, sent to the api, never logged.
	ConsoleTail string
	// NoReady marks a boot whose guestd never sent Ready, the failure a
	// boot falls back from (I-590); Reason is then the fixed sentence the
	// console was classified as.
	NoReady bool
	Reason  string
	// exited marks a boot whose hypervisor process exited before Ready:
	// bootPart does not wait for the whole image and retry it.
	exited bool
	// interrupted marks a failure caused by the host shutting down
	// (I-650): run neither stores nor sends it.
	interrupted bool
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Config is the host-level tuning.
type Config struct {
	HostID string
	// Version is this hostd's, reported in Hello (DECISIONS I-2065).
	Version string
	// UpdateStateDir is repose-hostd-update's state directory on an owned
	// host: its last install and the owner's hold (DECISIONS I-2063,
	// I-2066). Empty on a host repose runs.
	UpdateStateDir   string
	GuestsDir        string
	GuestCIDR        string
	TotalMemBytes    uint64
	HostReserveBytes uint64
	// OwnedGuestMemMiB caps an owned host's guest memory below the host's
	// placeable memory (a Mac on design 2: VZ's park and wake time follow
	// the configured memory, DECISIONS I-1666). Zero is no cap, every
	// host before design 2.
	OwnedGuestMemMiB uint64
	// CommitMemMiB, when set, is the memory the host's machines may be
	// started with together: each start gets the class's memory or what
	// the others leave, and is refused below MinCommitMiB. A Mac, whose
	// VZ VMs never give memory back (DECISIONS I-1666). Zero is off.
	CommitMemMiB uint64
	// CommitVCPUs, when set, is the vCPUs the host's machines may be
	// started with together: each start gets the class's vCPUs or what
	// the others leave, never fewer than MinCommitVCPUs. A Mac, where
	// thirty guest vCPUs on ten cores made three builds take 775-811 s
	// against 55-58 s with twelve (DECISIONS I-1666). Zero is off.
	CommitVCPUs   uint32
	MaxOps        int
	MaxBuilds     int
	MaxBuildQueue int
	ReadyTimeout  time.Duration
	// PathsTimeout and SetupTimeout bound the two phases that run after
	// guestd answers: the registration of the closure's paths, and the
	// project's set-up. They are the host's to choose, since how long
	// either takes is a property of its hardware -- on the Mac appliance
	// the pair took 3 min 48 s where an Azure host takes 27 s (ENG-80,
	// DECISIONS I-1408) -- and guestd only backstops them. Zero means
	// the vsockclient defaults, which are the 3 minutes guestd used to
	// enforce, so a host that sets neither keeps the deadline it had.
	PathsTimeout time.Duration
	SetupTimeout time.Duration
	// VirtiofsSocketWait bounds how long step 8 waits for virtiofsd to create
	// its socket before Cloud Hypervisor is started; zero skips the wait
	// (unit tests with a fake systemd). A virtiofsd that exits first fails
	// the create at step 8 with its unit named, instead of step 10 a minute
	// later (DECISIONS I-62).
	VirtiofsSocketWait time.Duration
	StopTimeoutS       uint32
	// StopGuestdWait and ButtonWait are stop.go's; 0 is their default.
	StopGuestdWait, ButtonWait time.Duration
	EgressMbit                 int
	// DownloadMbit limits what a guest receives from outside the host
	// (DECISIONS I-451); EgressMbit what it sends (I-217).
	DownloadMbit int
	// GuestMTU is the guest NIC's MTU when the host's network runs one
	// above 1500 (the Mac, DECISIONS I-1668); zero leaves the kernel line
	// as it is on Linux.
	GuestMTU int
	StoreTag string
	// StoreExport is what each guest's virtiofsd shares: storeview.Dir
	// (the default) gives every guest a view of its own closure only
	// (I-463); any other directory is shared whole, as before I-463.
	StoreExport    string
	VirtiofsUser   string
	VirtiofsBinary string
	// The Claude login share (DECISIONS I-278): UsersDir/<user_id>/claude-auth
	// holds one user's .credentials.json, served into each of that user's
	// guests as AuthTag by a virtiofsd running as AuthUser.
	UsersDir string
	AuthTag  string
	AuthUser string
	// NoAuthShare starts no login share: guests boot as before I-278.
	NoAuthShare bool
	// AuthKeep is how long a user's login share outlives their last guest
	// on this host; zero means 30 days, the snapshot retention.
	AuthKeep time.Duration
	// AuthVolumeBytes is the size of each user's login-share volume,
	// auth-<user_id> in the guest pool (I-464); zero means 16 MiB.
	AuthVolumeBytes uint64
	// GuestUser is the unprivileged user guest@<id> (Cloud Hypervisor) runs
	// as (I-51). It owns the taps and is in group kvm; the guest volumes
	// are group-owned by it through the host's udev rule.
	GuestUser string
	// Lookup resolves a user name to uid and primary gid; nil means the
	// system user database. Tests point it at their own ids.
	Lookup         func(name string) (uid, gid int, err error)
	MinVolumeBytes uint64
	MaxVolumeBytes uint64
	// The thin pool's thresholds, in percent of the pool used, data or
	// metadata whichever is fuller (DECISIONS I-586): PoolWarnPct sends
	// pool_high (the api stops placing new projects at the same 70),
	// PoolRefusePct refuses a create, a restore and a grow, and
	// PoolStartRefusePct refuses a start. A running guest is never
	// stopped for the pool.
	PoolRefusePct      float64
	PoolWarnPct        float64
	PoolStartRefusePct float64
	// FsckTimeout bounds the e2fsck a start runs on a disk that took
	// write errors on a full pool (I-1992); 0 is OwnedFsckTimeout.
	FsckTimeout  time.Duration
	StoreHighPct float64
	GuestdRetry  time.Duration
	// GuestdBootRetry is the dial interval until a monitor's first guestd
	// session: a booting guest's guestd starts listening at an unknown
	// moment on every start's critical path, and a 2 s retry cost a
	// second of each start on average (DECISIONS I-225; 50 ms since I-232).
	GuestdBootRetry time.Duration
	GuestdLostAfter time.Duration
	// ConnectorRetry is the wait before the first write again of a
	// connector set guestd did not take; each later one doubles it, up
	// to 30 minutes (DECISIONS I-1950).
	ConnectorRetry time.Duration
	UnitPoll       time.Duration
	// FailAtStep injects a failure into CreateGuest at that step (tests).
	FailAtStep int
	// Park turns on parking guests across host restarts (I-652).
	Park ParkConfig
	// FreePageReporting starts guests with a balloon that hands the pages
	// they free back to the host (I-652): smaller parked images, and the
	// unit holds what the guest uses. Guests started before keep their
	// devices until their next start.
	FreePageReporting bool
	// WipeFreed has guests write zeros over the memory they freed
	// (wipe.go, DECISIONS I-2697): a host whose hypervisor keeps what a
	// guest frees, a Mac.
	WipeFreed bool
	// PauseIdle lets this host rest an idle guest: it is what puts
	// `pause` in Hello.features, so an api places no pause and no wake
	// here without it (DECISIONS I-818). Off by default, because a plain
	// vm.pause and vm.resume of a guest with two vhost-user devices is
	// measured on no repose host yet -- I-652 records that a
	// *snapshotted* VM must not be resumed at all, its virtio-fs stops
	// answering -- so a host opts in the way it opts into the park.
	PauseIdle bool
	// Burst boots each guest at its class ceiling, lets it use those
	// cores whenever the host has them, meters the time above its base,
	// and is what puts `burst` in Hello.features (DECISIONS I-1126,
	// I-1798). Off by default; a host opts in the way it opts into the
	// pause and the park.
	Burst bool
	// BurstGate is accepted and unused since I-1798, which replaced the
	// gate with the guests' cgroup weights; hostd logs it once when set.
	BurstGate float64
	// Cores is the host's physical cores (hostinfo.PhysicalCores, I-735).
	Cores uint32
	// Owned is a host the user owns, a Mac appliance or an x86 machine
	// set up by ops/install-host-x86.sh, which says so with --owned-host
	// in hostd.env (DECISIONS I-1626). Its guests have no size: each
	// boots with HostVCPUs vCPUs and the host's placeable memory whatever
	// class the api sent, they share the host, and a start needs real
	// free memory (OwnedStartFreeBytes), not a class's reservation.
	// HostReserveBytes is then the owned reserve (I-1628), not the
	// fleet's eighth.
	Owned bool
	// HostVCPUs is the CPUs this host's kernel runs on, what an owned
	// host's guests boot with: never more than the host has.
	HostVCPUs uint32
	// OwnedMaxVCPUs bounds the vCPUs an owned host's guests boot with
	// together; 0 is no bound.
	OwnedMaxVCPUs uint32
	// OwnedGuestNoTHP boots an owned host's guest RAM as 4 KiB shmem
	// (Cloud Hypervisor's thp=off), which reclaim can swap; false, the
	// default, keeps the hypervisor's 2 MiB pages, without which a build
	// on the M4 appliance did not finish its first step in 12.7 minutes
	// (DECISIONS I-1650, I-1574).
	OwnedGuestNoTHP bool
	// OwnedGuardEvery is how often the memory guard looks on an owned
	// host (I-1650); 0 is a second.
	OwnedGuardEvery time.Duration
	// WorkspaceArch overrides hostinfo.Arch() when resolving workspace
	// manifest assets (tests); empty uses hostinfo.Arch().
	WorkspaceArch string
	// WorkspaceRetryBase and WorkspaceDebounce tune workspace hot-swap
	// retry backoff and idle-event debounce (I-2096); zero takes defaults.
	// LayerSecond is how long a second of the layer's rules takes; 0 is a
	// second (tests).
	LayerSecond        time.Duration
	WorkspaceRetryBase time.Duration
	WorkspaceDebounce  time.Duration
	// GPUCapable is true on owned Apple Silicon Macs running macOS 27+
	// with libgfxstream_backend.dylib and libvulkan_kosmickrisp.dylib
	// installed (DECISIONS I-2808).
	GPUCapable bool
	GPULibDir  string
	// HostSharePorts is the opt-in Mac host-localhost port allowlist
	// pushed to guestd via SetHostPorts (DECISIONS I-2810).
	HostSharePorts []*guestdv1.HostPort
	// LocalUserCAPub is hostd's local Guest CA public key line on owned hosts,
	// appended as a second line to /run/repose/user_ca.pub (DECISIONS I-3041).
	LocalUserCAPub string
}

// Defaults fills documented values into zero fields.
func (c Config) Defaults() Config {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&c.MaxOps, 8)
	def(&c.MaxBuilds, 2)
	def(&c.MaxBuildQueue, 20)
	def(&c.EgressMbit, 200)
	def(&c.DownloadMbit, 1000)
	if c.ReadyTimeout == 0 {
		c.ReadyTimeout = 60 * time.Second
	}
	if c.PathsTimeout == 0 {
		c.PathsTimeout = vsockclient.PathsTimeout
	}
	if c.SetupTimeout == 0 {
		c.SetupTimeout = vsockclient.SetupTimeout
	}
	if c.StopGuestdWait == 0 {
		c.StopGuestdWait = StopGuestdWait
	}
	if c.ButtonWait == 0 {
		c.ButtonWait = ButtonWait
	}
	if c.StopTimeoutS == 0 {
		c.StopTimeoutS = 60
	}
	if c.StoreTag == "" {
		c.StoreTag = "ro-store"
	}
	if c.StoreExport == "" {
		c.StoreExport = storeview.Dir
	}
	if c.VirtiofsUser == "" {
		c.VirtiofsUser = "virtiofsd"
	}
	if c.UsersDir == "" {
		c.UsersDir = "/var/lib/repose/users"
	}
	if c.AuthTag == "" {
		c.AuthTag = "claude-auth"
	}
	if c.AuthUser == "" {
		c.AuthUser = "repose-auth"
	}
	if c.AuthVolumeBytes == 0 {
		c.AuthVolumeBytes = 16 << 20
	}
	if c.AuthKeep == 0 {
		c.AuthKeep = 30 * 24 * time.Hour
	}
	if c.GuestUser == "" {
		c.GuestUser = "hostd"
	}
	if c.MinVolumeBytes == 0 {
		c.MinVolumeBytes = 10 << 30
	}
	if c.MaxVolumeBytes == 0 {
		c.MaxVolumeBytes = 2 << 40
	}
	if c.PoolRefusePct == 0 {
		c.PoolRefusePct = 85
	}
	if c.PoolWarnPct == 0 {
		c.PoolWarnPct = 70
	}
	if c.PoolStartRefusePct == 0 {
		c.PoolStartRefusePct = 95
	}
	if c.FsckTimeout == 0 {
		c.FsckTimeout = OwnedFsckTimeout
	}
	if c.StoreHighPct == 0 {
		c.StoreHighPct = 80
	}
	if c.GuestdRetry == 0 {
		c.GuestdRetry = 2 * time.Second
	}
	if c.GuestdBootRetry == 0 {
		// A failed dial is a connect to Cloud Hypervisor's socket and one
		// line; at 200 ms the wait after guestd listened averaged 100 ms of
		// every start (DECISIONS I-232).
		c.GuestdBootRetry = 50 * time.Millisecond
	}
	if c.GuestdBootRetry > c.GuestdRetry {
		c.GuestdBootRetry = c.GuestdRetry
	}
	if c.GuestdLostAfter == 0 {
		c.GuestdLostAfter = 60 * time.Second
	}
	if c.ConnectorRetry == 0 {
		c.ConnectorRetry = 30 * time.Second
	}
	if c.UnitPoll == 0 {
		c.UnitPoll = 5 * time.Second
	}
	if c.Owned {
		// An owned guest boots with every vCPU the host has (I-1626):
		// there is no base above which to burst, and the controller's
		// caps would hold it to a class it does not have.
		c.Burst = false
		if c.HostReserveBytes == 0 {
			c.HostReserveBytes = OwnedReserveBytes
		}
	}
	if c.HostReserveBytes == 0 {
		// An eighth of the host's memory, never below 2 GiB and never
		// above 16 GiB, the same rule the api's scheduler and
		// guests.slice use (DESIGN.md §4, DECISIONS I-724). The flat
		// 8 GiB this replaces was the whole of an 8 GB host, which
		// could then start no guest at all.
		c.HostReserveBytes = c.TotalMemBytes / 8
		if c.HostReserveBytes < 2<<30 {
			c.HostReserveBytes = 2 << 30
		}
		if c.HostReserveBytes > 16<<30 {
			c.HostReserveBytes = 16 << 30
		}
	}
	return c
}

// Emitter is where results, events, samples and build logs go (the
// stream in production, a recorder in tests).
type Emitter interface {
	Result(res *hostdv1.Result)
	Event(ev *hostdv1.Event)
	// GuestEvent is Event for one a guest's notification raised: it never
	// blocks, and reports false when an older guest event was dropped for
	// it (I-445).
	GuestEvent(ev *hostdv1.Event) bool
	Samples(s *hostdv1.Samples)
	BuildLog(commandID string, seq uint64, line string)
}

// Deps are the host facilities, all behind interfaces with fakes.
type Deps struct {
	// PoolFile reports, for a thin pool that is a file, what is free on the
	// disk it lies on and how much of the file has no blocks there yet
	// (DECISIONS I-2722); nil on a pool with a device of its own.
	PoolFile func() (free, unwritten uint64, ok bool)
	// HeartbeatKick asks the stream to send a Heartbeat right away when host
	// state (such as freeze_state or voice_state) changes outside the periodic tick.
	HeartbeatKick func()
	// Voice supervises the opt-in pinned headless Hex speech-to-text sidecar
	// on an owned GPU host (DECISIONS I-2819); nil elsewhere.
	Voice *voice.Manager
	// SyncLocalEdge applies SyncLocalEdge commands from api to hostd's local
	// SSH edge listener (DECISIONS I-3041). Nil when local edge is disabled.
	SyncLocalEdge func(*hostdv1.SyncLocalEdge) error
	State    *state.DB
	LVM      lvm.LVM
	Mount    mount.Mounter
	View     storeview.View
	Net      hnet.Net
	Systemd  systemd.Systemd
	CH       ch.Client
	Guestd   vsockclient.Dialer
	// Nix, Roots and View are the Nix machinery: nil Nix (and View, and
	// a Roots with no Dir) on a host with --nix-mode=off or no nix on
	// PATH, which then answers nix_unsupported for a Nix guest
	// (DECISIONS I-1484).
	Nix   nixbuild.Builder
	Roots gcroot.Roots
	// Images is the erofs base image cache (DECISIONS I-1478); nil on a
	// host without --images-dir, which boots no erofs guest.
	Images *baseimg.Cache
	// Arriving gives a machine its root while its base image arrives
	// (DECISIONS I-2678); nil makes every start wait for the whole image.
	Arriving ArrivingDisks
	// WorkspaceCache is the verified Linux repose-workspace binary cache
	// (DECISIONS I-2096); nil falls back to <Images.Dir>/workspace when
	// Images is set.
	WorkspaceCache *workspaceimg.Cache
	// WorkspacePubKeyPEM overrides workspaceupdate.ReleasePubKeyPEM for
	// verifying SetWorkspaceBinary manifests (tests).
	WorkspacePubKeyPEM string
	// LayerKeys overrides layer.TrustedKeys (tests).
	LayerKeys []string
	Blob      snapshot.Blob
	Stream    snapshot.Streamer
	// Chunked enables block-level incremental chunked snapshots when non-nil
	// (DECISIONS I-3046). Wired on --blob-api / PresignedBlob hosts; nil keeps
	// legacy Stream/FileBlob behavior unchanged.
	Chunked *snapshot.ChunkedPipeline
	// RemoteBlob and RemoteChunked are the PresignSnapshot-backed remote store
	// and incremental chunked pipeline used on owned hosts when Snapshot,
	// StopGuest, or Restore sets UseRemoteStore (DECISIONS I-3048), leaving
	// Blob/Chunked for local snapshots on the host's own disk.
	RemoteBlob    snapshot.Blob
	RemoteChunked *snapshot.ChunkedPipeline
	Emit          Emitter
	Metrics   *metrics.M
	Log       *slog.Logger
	// MemPressure is macOS's memory pressure level, the bytes it has
	// written to swap since it booted, and what all programs on the Mac
	// hold, machines included; set on a Mac alone, where the guard goes by
	// it and not by free memory (pressureguard.go).
	MemPressure func() (level int, swappedOut, held uint64, err error)
	// MemInfo returns total and available host memory.
	MemInfo func() (total, avail uint64, err error)
	// Load1 returns the one-minute load average.
	Load1 func() float64
	// CgroupCPUPressure returns the cpu.pressure "some" total, in
	// microseconds, of a cgroup named as systemd's ControlGroup property
	// names it. Nil leaves the host CPU wait at zero (tests).
	CgroupCPUPressure func(cgroup string) (uint64, error)
	// CgroupCPUUsage returns a cgroup's cpu.stat usage_usec, and
	// SetCgroupCPUMax writes its cap in thousandths of a core, 0 for no
	// cap. The burst controller is the only caller; nil in either leaves
	// it doing nothing, which is the state of a host without the feature
	// (DECISIONS I-1126). CgroupCPUMax reads the cap back, 0 for none, so
	// a cap a daemon reload restored is noticed (I-1798); nil trusts the
	// controller's memory.
	// CgroupIOWritten returns the bytes a cgroup has written to block
	// devices (io.stat wbytes, summed): the disk guard's measure of a
	// guest whose writes land under a shared snapshot and so do not grow
	// its own volume (I-1992). Nil leaves the guard to volume growth.
	CgroupIOWritten func(cgroup string) (uint64, error)
	CgroupCPUUsage  func(cgroup string) (uint64, error)
	SetCgroupCPUMax func(cgroup string, millicores uint64) error
	CgroupCPUMax    func(cgroup string) (uint64, error)
	// StoreStat returns the host store filesystem's size and used bytes.
	StoreStat func() (total, used uint64, err error)
	// ConsoleStart begins console capture for a guest dir; the returned
	// func stops it. Nil disables capture (tests).
	ConsoleStart func(guestID, dir string) (stop func())
	Now          func() time.Time
	// SystemStopping reports a host shutdown in progress (systemd says
	// "stopping"). Nil means never (tests set it). DECISIONS I-650.
	SystemStopping func(ctx context.Context) bool
	// BootID returns the host's current boot id and BootTime when that
	// boot began (DECISIONS I-645). A nil BootID marks no guest as
	// interrupted (tests that do not exercise it).
	BootID   func() (string, error)
	BootTime func() (time.Time, error)
	// Park is the guest park's key, image volume and fingerprint
	// (I-652, I-653); empty when the park is off.
	Park ParkDeps
	// GuestsSliceMemory returns guests.slice's memory.current, and
	// SetOOMScoreAdj writes a process's oom_score_adj: an owned host's
	// free memory and the kernel's choice (owned.go, DECISIONS I-1626). Nil in
	// either leaves that part out (tests that do not exercise it).
	GuestsSliceMemory func() (uint64, error)
	SetOOMScoreAdj    func(pid, adj int) error
	// GuestMemory returns a guest unit's cgroup memory.current and
	// SliceOOMKills guests.slice's memory.events oom_kill: what the guard
	// reads to find the guest that grew, and how a kernel OOM kill is told
	// from another death (DECISIONS I-1650). Nil leaves that part out.
	GuestMemory   func(id string) (uint64, error)
	SliceOOMKills func() (uint64, error)
	// DirectAuthShare makes the login share a plain directory the
	// hypervisor attaches itself (claudeauth.go, a Mac): no volume, no
	// virtiofsd. False on every Linux host.
	DirectAuthShare bool
	// FileVolumes says volumes are files whose attached size the
	// hypervisor cannot change while it runs (a Mac, VZ): a grow of a
	// running machine is refused, a snapshot of a volume that is gone
	// says so as unresponsive, and a restore grows the volume to its
	// snapshot's size (DECISIONS I-1666). False on Linux.
	FileVolumes bool
	// RestartOnExit boots a running machine again when its hypervisor
	// process ends unexpectedly (crash.go). hostd sets it on every host;
	// false (a test) leaves the machine in error.
	RestartOnExit bool
	// HostDNS answers the machines' lookups with the host's own resolver
	// (names.go, DECISIONS I-2680). Nil leaves every machine with what its
	// base image names: repose's servers.
	HostDNS HostDNS
	// NetInHostd says the guests' TCP connections to the outside end in
	// hostd's own process (unet, a Mac), so each hostd start finds running
	// guests whose connections are all gone. False on Linux, where the
	// kernel forwards them.
	NetInHostd bool
	// RestartHost restarts the machine hostd runs on, for RestartHost
	// after every guest is parked (DECISIONS I-1690). Nil on Linux, where
	// RestartHost is refused.
	RestartHost func(ctx context.Context) error
	// SnapshotClones keeps each snapshot's frozen volume as a clone
	// (KeptCloneName) and restores from it when it is there: volumes are
	// APFS files, where a clone costs nothing until either side is
	// written (a Mac, DECISIONS I-1666). False on Linux.
	SnapshotClones bool
	// BoundAuthShare, with DirectAuthShare, mounts a filesystem of bytes
	// at share (a sparse disk image on a Mac) unless one is mounted there
	// already, so the share is bounded as Linux's volume bounds it
	// (I-464). Nil leaves the share a plain directory.
	BoundAuthShare func(ctx context.Context, userDir, share string, bytes uint64) error
	// RestBySave, when set, says whether an idle pause of this guest may
	// also save the VM and end its hypervisor, giving back its memory
	// (restsave.go, DECISIONS I-1666). Nil only pauses: every host but a
	// Mac.
	RestBySave func(ctx context.Context, id string) bool
	// RestSaveAfter is how long a guest rests by pause before it is
	// saved (SaveRests), so a short idle wakes in a resume and only a
	// long one pays a restore (DECISIONS I-1682, the conductor's two-step
	// rest); 0 saves at the pause. MemoryTight, when it says true, saves
	// at once whatever the time.
	RestSaveAfter time.Duration
	// FreezeLine is hostd's --freeze-after, set on a Linux host whether
	// or not the freeze runs, so a sample can say why a guest resting
	// paused past it is not frozen (freeze_held, ENG-402, DECISIONS
	// I-2022): on a host with no key to encrypt a save with, the freeze
	// is off and RestSaveAfter is 0.
	FreezeLine time.Duration
	// RestEncrypted writes a rest save to an encrypted image volume of
	// its own (park.Image, under a key Park.Sealer wraps) rather than a
	// plain directory: a Linux host, where Cloud Hypervisor's snapshot is
	// the guest's memory in the clear (restfreeze.go, DECISIONS I-1818).
	// False on a Mac, whose save VZ encrypts.
	RestEncrypted bool
	// OnDestroyed runs after a guest is destroyed, in the background: a
	// Mac sweeps the destroyed machine's kept snapshot clones then
	// (DECISIONS I-1712). Nil does nothing.
	OnDestroyed func()
	// HeldBytes is what the host gives up for a guest's VM, where the
	// hypervisor unit's own memory is not it (a Mac: the VZ process's
	// footprint, DECISIONS I-1712); samples report it as mem_rss_bytes,
	// 0 for a guest resting as a save. Nil keeps the unit's memory.
	HeldBytes   func(ctx context.Context, id string) (uint64, bool)
	MemoryTight func() bool
	// SessionState is the Mac user's session: SessionUnlocked,
	// SessionLocked or SessionNone, for what a guest resting as a save or
	// a held park waits for (waitsFor, DECISIONS I-1682). Nil on every
	// host but a Mac.
	SessionState func(ctx context.Context) string
	// ConnFwd binds each running guest's vsock port 5300 and forwards
	// its connector requests to the connector proxy (connfwd, DECISIONS
	// I-1844); set, Hello names connector_forward. Nil on a host without
	// --connector-proxy, and on a Mac, whose substrate has no listener
	// for a guest's connect (proposal §4.5).
	ConnFwd ConnForwarder
	// HostPortFwd binds each running guest's vsock port 5301 for opt-in
	// Mac host-localhost port sharing (DECISIONS I-2810). Nil when off.
	HostPortFwd ConnForwarder
	// AfterHypervisorExit is called once a guest's hypervisor is gone
	// (teardown). On the Mac appliance it resets the host's CPUs, which a
	// powered-off guest leaves busy in macOS (package cpureset, DECISIONS
	// I-1578). It must not block. Nil does nothing.
	AfterHypervisorExit func()
}

// ConnForwarder is connfwd.Forwarder as the Manager uses it.
type ConnForwarder interface {
	Start(guestID, dir string) error
	Stop(guestID string)
}

type job struct {
	cmd      *hostdv1.Command
	internal func(ctx context.Context)
	// noSlot runs a job without taking one of the MaxOps slots: one a
	// running command waits for (a fork's restore waiting on its
	// source's fork point, I-701), which would otherwise deadlock once
	// every slot is held by a command doing that wait, and a WakeGuest,
	// which a user is waiting for (I-818). Only for a job of
	// milliseconds.
	noSlot bool
}

type worker struct {
	ch chan job
}

// Manager owns the guests.
type Manager struct {
	cfg Config
	d   Deps
	// ownRate is how fast a server of the account's own saves (I-2722).
	ownRate saveRate
	// cutPark, in tests, ends a park as a hostd killed at that point
	// would: at "snapshot" (the snapshot written, the VM still paused) or
	// "stopped" (the hypervisor gone, the image not closed). Nil outside
	// tests.
	cutPark func(guestID, at string) bool
	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup

	// curMu guards the sample cursors and the last sample timestamp; a
	// tap's counters are read under it (advanceNet).
	curMu sync.Mutex
	last  map[string]sampleCursor
	// lastGuest is each guest's last guest-written figures, repeated on a
	// resting guest's sample (I-818).
	lastGuest map[string]guestFigures
	lastTs    int64

	mu       sync.Mutex
	workers  map[string]*worker
	inflight map[string]bool
	// inflightTarget is each in-flight command's guest, so a pause can
	// refuse a guest the api has work for (I-818).
	inflightTarget map[string]string
	secrets        map[string][]*guestdv1.Secret
	localSessions  map[string]int
	localCAPushed  map[string]bool
	// triggers is each guest's set, as the last create, start or restore
	// delivered it (DECISIONS I-1248). In memory only, as the secrets
	// are: hostd keeps none of it on disk.
	triggers map[string][]*guestdv1.Trigger
	// connectors is each guest's connector set, as the last create,
	// start, restore or UpdateConnectors delivered it (DECISIONS I-1860).
	// In memory only, as the secrets are: it carries sealed children and
	// minted tokens, and hostd keeps none of it on disk.
	connectors map[string][]*hostdv1.ConnectorDelivery
	// connKnown is each guest whose set this hostd has had from the api
	// since it started, an empty set included; connPending each running
	// guest whose set has not reached guestd (connsync.go, DECISIONS
	// I-1950). Both under mu, in memory only.
	connKnown   map[string]bool
	connPending map[string]*connRetry
	monitors    map[string]*monitor
	// held are parked guests whose restore waits for Park.CanRestore
	// (park.go); guarded by mu.
	held map[string]bool
	// crashBoots holds the boots of crashed machines, crashQueued the
	// machines whose next try is queued (crash.go).
	crashBoots  chan struct{}
	crashQueued sync.Map
	// names is each machine's state of names.go; under mu.
	names map[string]*guestNames
	// restarts are RestartOnExit's recent restarts per guest; under mu.
	restarts map[string][]time.Time
	// boots is each guest's last boot that reached running, step by step
	// (DECISIONS I-707), for the create or start result that made it.
	boots map[string]*hostdv1.BootTimings
	// menuErrs is each erofs guest's menu replay failure at its last
	// boot, for the create or start result (I-1482).
	menuErrs map[string]*hostdv1.Error
	// replaying counts active post-boot base-upgrade menu replays per
	// erofs guest, so PauseGuest refuses with command_in_flight rather
	// than freezing apt mid-install (DECISIONS I-2085).
	replaying map[string]int
	blocked   *blockedTracker
	ops       chan struct{}
	buildCh   chan job
	buildRun  int
	// buildBusy is the build workers holding a job (running it or waiting
	// for an op slot); buildSeq is the last BuildLog seq sent per build
	// command, so the queue's line and the build's own share one sequence.
	buildBusy int
	buildSeq  map[string]uint64
	// leave ends the wait of a guest's create or start for its base image, and
	// leaving counts the stops and destroys that wait for it (arriving.go).
	leave   map[string]context.CancelFunc
	leaving map[string]int

	cidr        *net.IPNet
	base        net.IP
	maxIndex    uint32
	poolWarned  time.Time
	storeWarned time.Time
	// poolDownLogged paces the pool_unavailable log line (I-644).
	poolDownLogged time.Time

	// snapMu guards snapInFlight. It is deliberately not mu: a snapshot
	// upload holds its entry for as long as the stream takes (minutes on
	// a large volume), and mu is taken on every command.
	snapMu sync.Mutex
	// snapInFlight is the snapshot volumes being taken or uploaded right
	// now, so the reconcile sweep leaves them alone (I-906). Without it
	// the sweep's "at start no snapshot is in flight" assumption was
	// read as true on every reconcile, and Reconcile is reachable while
	// one is: the operator's `POST /reconcile`, and the one after a
	// unpark, which hostd runs with its own upload goroutines still
	// streaming.
	snapInFlight map[string]bool

	// authLocks serialises one user's login-share volume work: two of
	// their guests booting together, and the sweep (I-464).
	authLocks sync.Map // user id -> *sync.Mutex

	// wakeLocks serialises one guest's wakes (I-818): the command, the
	// wake hostd does itself before a session caller, and the armed timer
	// wake may arrive at once, and only one may drive vm.resume.
	wakeLocks sync.Map // guest id -> *sync.Mutex
	// wakeAtUnlock holds the guests whose wake a locked Mac refused, woken
	// at the unlock (WakeRefusedAtLock); rebindDue the guests restored
	// from a rest save whose login file is bound again at their next wake
	// (I-1682).
	wakeAtUnlock sync.Map // guest id -> true
	rebindDue    sync.Map // guest id -> true
	// nudgeDue are the guests found running at hostd's start on a host
	// whose network ended with the last hostd (Deps.NetInHostd): their
	// monitor nudges them at its first session (nudge.go).
	nudgeDue sync.Map // guest id -> true
	// commitMu makes one boot's sizing at a time; reserved holds each
	// boot's share until its record counts it (commit.go, I-1712).
	commitMu sync.Mutex
	resMu    sync.Mutex
	reserved map[string]reservation
	// gone is when each project's guest was last destroyed (GoneGrace).
	goneMu sync.Mutex
	gone   map[string]time.Time
	// onDestroyed is SetOnDestroyed's hook (Deps.OnDestroyed wins).
	onDestroyed atomic.Pointer[func()]

	// restMu guards the two maps below. It is deliberately not mu: the
	// monitor goroutine reads the resting mark on every dial retry, and
	// Close holds mu while it waits for that goroutine to end, so a
	// monitor blocked on mu would deadlock the shutdown.
	restMu sync.Mutex
	// restingNow mirrors each guest's bbolt resting mark (I-818) for the
	// readers that cannot afford a bbolt read: the sampler, the monitor
	// and every session caller. setResting and setState write it;
	// Reconcile loads it.
	restingNow map[string]*state.Resting
	// freezeHolds is, per guest resting paused, why its last freeze
	// did not happen and when the next may try (freezeHeld, I-2022).
	// Under restMu; noteResting drops a guest's at every change of its
	// rest, so it holds at most one entry per resting guest.
	freezeHolds map[string]freezeHold
	// timerWakes is each resting guest's armed wake for the next user
	// timer inside it (I-818).
	timerWakes map[string]*time.Timer
	// restDiscard tracks in-flight async rest-save cleanups per guest so a
	// subsequent freeze, thaw, destroy or Close never races an old removal
	// (DECISIONS I-2353). Under restMu.
	restDiscard map[string]chan struct{}
	// retryDiscard remembers guest IDs whose async post-thaw Image.Remove
	// failed after retries so SaveRests reaps them on a later tick without
	// waiting for a hostd restart (DECISIONS I-2353). Under restMu.
	retryDiscard map[string]bool
	// awaited are the guests woken from a save that have not answered yet
	// (savekeep.go); under restMu.
	awaited map[string]bool
	// bgWG tracks detached background post-thaw goroutines (async discardRest
	// and async rebindAuthShare) so Manager.Close waits for them cleanly.
	bgWG sync.WaitGroup

	// admitMu serialises fleet thaw memory admission and guards thawing
	// and freezing maps (DECISIONS I-2582). evictMu serialises neighbor
	// auto-freeze eviction loops during tight thaws so concurrent thaws
	// never double-evict; lock order is wakeLock(target) -> evictMu ->
	// TryLock(wakeLock(other)) -> admitMu (non-blocking TryLock on other
	// prevents any AB-BA cycle).
	admitMu    sync.Mutex
	evictMu    sync.Mutex
	thawing    map[string]uint64
	freezing   map[string]bool
	freezeDone chan struct{}

	// forkLocks serialises the work on one fork point: taking it, each
	// sibling's clone of it, and its removal (clone.go, I-701).
	forkLocks sync.Map // point id -> *sync.Mutex

	// shuttingDown is set once hostd or the host is going down (I-650):
	// from then on a guest that exits, or a boot that fails, leaves its
	// record as it is.
	shuttingDown atomic.Bool
	// hostDown is set once systemd says the host is stopping (HostStopping).
	hostDown atomic.Bool
	// parkMu (a one-slot semaphore, so a wait can end with its context)
	// lets one ParkAll, UnparkAll or SyncClocks run at a time (park.go,
	// I-652).
	parkMu chan struct{}
	// burst is the burst controller's state between ticks (burst.go,
	// DECISIONS I-1126): nil on a host without the `burst` feature, which
	// is every host until the conductor turns it on, and then nothing
	// this file's caps touch runs at all.
	burst *burstState

	// owned is the reclaim's state between samples and the OOM order's
	// lock on a host its user owns (owned.go, DECISIONS I-1626).
	owned ownedState
	wiped wipeState
	// memoryShort is what the guard on a Mac last found (MemoryShort).
	memoryShort atomic.Bool
	// vmsHeld is what the Mac held for all VMs at the last sample, and
	// othersHeld what its other programs held at the guard's last look.
	vmsHeld, othersHeld atomic.Uint64

	// tallyOnce publishes the host's park and unpark totals at the first
	// unpark of this process, which is hostd's start: adding them again at
	// a later `hostd unpark` would count what this process has already
	// counted (park.go, I-796).
	tallyOnce sync.Once

	// ws holds zero-restart repose-workspace binary hot-swap state (I-2096).
	ws         *wsState
	lay        *layerState
	agentPacks *agentPackState
}

// New builds a Manager; Run must be called before commands are dispatched.
func New(cfg Config, d Deps) (*Manager, error) {
	cfg = cfg.Defaults()
	_, ipn, err := net.ParseCIDR(cfg.GuestCIDR)
	if err != nil {
		return nil, fmt.Errorf("guest cidr %q: %w", cfg.GuestCIDR, err)
	}
	ones, bits := ipn.Mask.Size()
	size := uint32(1) << uint(bits-ones)
	if size < 8 {
		return nil, fmt.Errorf("guest cidr %q too small", cfg.GuestCIDR)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = obs.Nop(obs.ComponentHostd)
	}
	m := &Manager{
		cfg: cfg, d: d, ownRate: saveRate{path: filepath.Join(cfg.Park.RestRecordDir, ".rate")},
		workers: map[string]*worker{}, inflight: map[string]bool{}, inflightTarget: map[string]string{}, parkMu: make(chan struct{}, 1),
		restingNow: map[string]*state.Resting{}, timerWakes: map[string]*time.Timer{}, freezeHolds: map[string]freezeHold{},
		restDiscard: map[string]chan struct{}{}, retryDiscard: map[string]bool{},
		thawing: map[string]uint64{}, freezing: map[string]bool{},
		snapInFlight: map[string]bool{},
		secrets:      map[string][]*guestdv1.Secret{}, monitors: map[string]*monitor{}, boots: map[string]*hostdv1.BootTimings{},
		replaying: map[string]int{},
		last:      map[string]sampleCursor{},
		lastGuest: map[string]guestFigures{},
		buildSeq:  map[string]uint64{},
		leave:     map[string]context.CancelFunc{}, leaving: map[string]int{},
		ops: make(chan struct{}, cfg.MaxOps), crashBoots: make(chan struct{}, cfg.MaxOps),
		buildCh: make(chan job, cfg.MaxBuildQueue),
		cidr:    ipn, base: ipn.IP.To4(), maxIndex: size - 4,
		owned: ownedState{idle: map[string]int{}, dropped: map[string]bool{}},
		wiped: wipeState{busy: map[string]chan struct{}{}, zero: map[string]uint64{}, restored: map[string]uint64{}},
		ws:    newWSState(),
	}
	if cfg.Burst {
		m.burst = newBurstState()
	}
	m.ctx, m.stop = context.WithCancel(context.Background())
	m.loadWorkspaceTarget()
	m.loadLayers()
	m.loadAgentPacks()
	return m, nil
}

// Run starts the build workers. It returns immediately.
func (m *Manager) Run() {
	for i := 0; i < m.cfg.MaxBuilds; i++ {
		m.wg.Add(1)
		go m.buildWorker()
	}
	// On every host: a kill from before this start is not the next crash's
	// cause (I-2683).
	m.initOOMSeen()
	if m.layerOn() {
		m.wg.Add(1)
		go m.layerLoop()
	}
	if m.agentPacksOn() {
		m.wg.Add(1)
		go m.agentPackLoop()
	}
	if m.cfg.Owned {
		// The memory guard (DECISIONS I-1650).
		m.wg.Add(1)
		go m.guardLoop()
	}
}

// Close stops workers and monitors; guests keep running.
func (m *Manager) Close() {
	m.stop()
	m.closeWorkspace()
	if m.d.Voice != nil {
		m.d.Voice.Close()
	}
	// Snapshot monitors under m.mu, then stop them unlocked so a monitor
	// goroutine calling m.enqueue() cannot deadlock on m.mu while Close waits
	// for it to exit.
	m.mu.Lock()
	mons := make([]*monitor, 0, len(m.monitors))
	for _, mon := range m.monitors {
		mons = append(mons, mon)
	}
	m.mu.Unlock()
	for _, mon := range mons {
		mon.stop()
	}
	m.wg.Wait()
	m.bgWG.Wait()
}

// Draining reports the host drain flag.
func (m *Manager) Draining() bool {
	d, _ := m.d.State.Draining() // a read error reads as not draining; SetDraining reports write errors
	return d
}

// --- addressing -------------------------------------------------------

func hexPrefix(guestID string) (string, error) {
	h := strings.ReplaceAll(guestID, "-", "")
	if len(h) < 8 {
		return "", errf(CodeInvalidArgument, "guest_id %q is not an id", guestID)
	}
	if _, err := hex.DecodeString(h[:8]); err != nil {
		return "", errf(CodeInvalidArgument, "guest_id %q is not an id", guestID)
	}
	return h[:8], nil
}

// netID is the first eight hex characters of sha256(guest id): the part
// of the id that names the tap and the MAC. The id's own first eight hex
// are the top of its UUIDv7 timestamp and are shared by every guest
// created within the same ~65 s, which put two tenants on one tap on
// host-01 (DECISIONS I-120). Records made before then keep the tap and
// MAC stored in them; only new guests are named this way.
func netID(guestID string) (string, error) {
	if _, err := hexPrefix(guestID); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(guestID))
	return hex.EncodeToString(sum[:4]), nil
}

// TapName is tap-<8 hex of sha256(guest id)>.
func TapName(guestID string) (string, error) {
	h, err := netID(guestID)
	if err != nil {
		return "", err
	}
	return "tap-" + h, nil
}

// MACAddr is 52:54: plus the first four bytes of sha256(guest id); 0x52
// has the locally-administered bit set and the multicast bit clear.
func MACAddr(guestID string) (string, error) {
	h, err := netID(guestID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("52:54:%s:%s:%s:%s", h[0:2], h[2:4], h[4:6], h[6:8]), nil
}

func (m *Manager) ipForIndex(i uint32) string {
	ip := make(net.IP, 4)
	copy(ip, m.base)
	n := uint32(ip[0])<<24 | uint32(ip[1])<<16 | uint32(ip[2])<<8 | uint32(ip[3])
	n += 2 + i
	return fmt.Sprintf("%d.%d.%d.%d", n>>24, n>>16&255, n>>8&255, n&255)
}

// Gateway is the guests' gateway address on this host.
func (m *Manager) Gateway() string { return m.gateway() }

func (m *Manager) gateway() string {
	ip := make(net.IP, 4)
	copy(ip, m.base)
	ip[3]++
	return ip.String()
}

func (m *Manager) netmask() string {
	mk := m.cidr.Mask
	return fmt.Sprintf("%d.%d.%d.%d", mk[0], mk[1], mk[2], mk[3])
}

func cidForIndex(i uint32) uint32 { return 1000 + i }

func (m *Manager) guestDir(id string) string { return filepath.Join(m.cfg.GuestsDir, id) }

// VolumeName is g-<guest_id>.
func VolumeName(guestID string) string { return "g-" + guestID }

// GuestUnit is guest@<guest_id>.
func GuestUnit(guestID string) string { return "guest@" + guestID }

// --- state helpers ----------------------------------------------------

func (m *Manager) log(g *state.Guest) *slog.Logger {
	l := m.d.Log
	if g != nil {
		l = l.With("guest_id", g.GuestID, "project_id", g.ProjectID)
	}
	return l
}

func (m *Manager) setState(g *state.Guest, st, reason string) error {
	prev := g.State
	g.State, g.Reason = st, reason
	// A guest that runs again, or that its owner stops, destroys or
	// restores, is no longer one a host restart interrupted (I-645).
	switch st {
	case StateRunning, StateStopping, StateDestroying, StateRestoring:
		g.Interrupted = nil
	}
	// A machine its owner stops, restores or destroys is not tried again.
	switch st {
	case StateStopping, StateStopped, StateDestroying, StateRestoring:
		g.Crashed = nil
	}
	// A guest whose state changes is not resting (I-818): whatever moved
	// it -- a stop, a restore, a reconcile, an unpark's resume -- left its
	// vCPUs running or gone. The mark goes, and the api is told it went,
	// because a mark nothing cleared would silence that guest's samples.
	wasResting := g.Resting != nil
	g.Resting = nil
	if err := m.d.State.PutGuest(g); err != nil {
		return fmt.Errorf("state write: %w", err)
	}
	m.writeGuestJSON(g)
	if wasResting {
		m.noteResting(g.GuestID, nil)
	}
	m.log(g).Info("guest state changed", "event", "guest_state", "state", st, "prev", prev, "reason", reason)
	m.emitEvent(&hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: g.GuestID, State: st, Reason: reason}})
	if wasResting {
		m.emitEvent(&hostdv1.Event_GuestResting{GuestResting: &hostdv1.GuestResting{
			GuestId: g.GuestID, Resting: false, At: m.d.Now().Unix(), Reason: "state_changed",
		}})
	}
	m.refreshGuestGauge()
	return nil
}

// writeGuestJSON keeps a non-secret copy of the record in the guest dir
// so `hostd reconcile` can rebuild a lost bbolt from disk.
func (m *Manager) writeGuestJSON(g *state.Guest) {
	dir := m.guestDir(g.GuestID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return
	}
	b, err := marshalGuest(g)
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, "guest.json"), b, 0o600) // bbolt is authoritative; this copy is a recovery aid
}

func (m *Manager) refreshGuestGauge() {
	if m.d.Metrics == nil {
		return
	}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	m.d.Metrics.Guests.Reset()
	// Every state and class is published, at zero when empty: a GaugeVec
	// with no children exposes no series at all, so a host with no guests
	// showed "no data" rather than 0 (m3 integration, DECISIONS I-116).
	for _, st := range GuestStates {
		for class := range Classes {
			m.d.Metrics.Guests.WithLabelValues(st, class).Set(0)
		}
	}
	interrupted, resting := 0, 0
	for _, g := range gs {
		m.d.Metrics.Guests.WithLabelValues(g.State, g.Class).Inc()
		if g.Interrupted != nil && g.State != StateRunning && m.d.Now().Sub(g.Interrupted.At) < InterruptedRecent {
			interrupted++
		}
		// A resting guest is counted under state `running`, which is
		// what it is; this gauge is the marker (I-818).
		if g.Resting != nil {
			resting++
		}
	}
	m.d.Metrics.GuestsInterrupted.Set(float64(interrupted))
	m.d.Metrics.GuestsResting.Set(float64(resting))
}

// GuestStates is the guest state enum of docs/interfaces/README.md, the
// label set repose_host_guests always carries.
var GuestStates = []string{
	StateCreating, StateBuilding, StateStarting, StateRunning, StateStopping,
	StateStopped, StateRestoring, StateDestroying, StateDestroyed, StateError,
}

func (m *Manager) emitEvent(ev any) {
	m.d.Emit.Event(m.newEvent(ev))
}

// emitGuestEvent emits an event a guest's notification raised.
func (m *Manager) emitGuestEvent(ev any) {
	if !m.d.Emit.GuestEvent(m.newEvent(ev)) {
		m.notifyDropped("queue_full")
	}
}

func (m *Manager) newEvent(ev any) *hostdv1.Event {
	e := &hostdv1.Event{EventId: uuid.Must(uuid.NewV7()).String(), Ts: m.d.Now().Unix()}
	switch v := ev.(type) {
	case *hostdv1.Event_GuestStateChanged:
		e.Ev = v
	case *hostdv1.Event_AgentEvent:
		e.Ev = v
	case *hostdv1.Event_SnapshotDone:
		e.Ev = v
	case *hostdv1.Event_HostWarning:
		e.Ev = v
	case *hostdv1.Event_AgentQuestion:
		e.Ev = v
	case *hostdv1.Event_GuestResting:
		e.Ev = v
	case *hostdv1.Event_TriggerRun:
		e.Ev = v
	case *hostdv1.Event_ConnectorAuthFailed:
		e.Ev = v
	case *hostdv1.Event_GuestLayer:
		e.Ev = v
	case *hostdv1.Event_GuestAgentPacks:
		e.Ev = v
	default:
		// An event kind nobody added here is an event with no payload,
		// which the api reads as nothing and nobody sees. That is how
		// Event_TriggerRun was dropped for a day: it compiled, it
		// vetted, and both ends' tests passed.
		m.d.Log.Error("event kind with no case in newEvent", "event", "notify_dropped", "reason", "invalid")
		m.notifyDropped("invalid")
	}
	return e
}

// notifyDropped counts a guest notification hostd did not forward.
func (m *Manager) notifyDropped(reason string) {
	if m.d.Metrics != nil {
		m.d.Metrics.GuestNotifyDropped.WithLabelValues(reason).Inc()
	}
}

// Warn emits a host_warning event.
func (m *Manager) Warn(kind, detail string) {
	m.d.Log.Warn("host warning", "event", "host_warning", "kind", kind)
	m.emitEvent(&hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: kind, Detail: detail}})
}

func (m *Manager) getGuest(id string) (*state.Guest, *Error) {
	if id == "" {
		return nil, errf(CodeInvalidArgument, "guest_id required")
	}
	g, err := m.d.State.GetGuest(id)
	if errors.Is(err, state.ErrNotFound) {
		return nil, errf(CodeNotFound, "guest %s not on this host", id)
	}
	if err != nil {
		return nil, errf(CodeInternal, "state read: %v", err)
	}
	return g, nil
}

// FreeMemBytes is total minus reserve minus what running guests hold;
// on an owned host, the host's real free memory (ownedFreeBytes).
func (m *Manager) FreeMemBytes() uint64 {
	if m.cfg.Owned {
		return m.ownedFreeBytes()
	}
	total := m.cfg.TotalMemBytes
	if m.d.MemInfo != nil {
		if t, _, err := m.d.MemInfo(); err == nil && t > 0 {
			total = t
		}
	}
	reserved := m.reservedBytes()
	if total < m.cfg.HostReserveBytes+reserved {
		return 0
	}
	return total - m.cfg.HostReserveBytes - reserved
}

func (m *Manager) reservedBytes() uint64 {
	m.admitMu.Lock()
	thawing := make(map[string]uint64, len(m.thawing))
	for k, v := range m.thawing {
		thawing[k] = v
	}
	freezing := make(map[string]bool, len(m.freezing))
	for k, v := range m.freezing {
		freezing[k] = v
	}
	m.admitMu.Unlock()
	return m.reservedBytesWithThawing(thawing, freezing)
}

func (m *Manager) reservedBytesWithThawing(thawing map[string]uint64, freezing map[string]bool) uint64 {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return 0
	}
	var reserved uint64
	for _, g := range gs {
		switch g.State {
		case StateRunning, StateStarting, StateCreating, StateStopping:
			// Frozen guests have exited their hypervisor and returned RAM to
			// the host (DECISIONS I-2582). Keep counting them while a freeze
			// is still shutting down Cloud Hypervisor (freezing[id]), once a
			// thaw has admitted them (thawing[id] > 0), or once their save is gone.
			if g.State == StateRunning && m.restSaved(g) && !freezing[g.GuestID] {
				if need := thawing[g.GuestID]; need > 0 {
					reserved += need
				}
				continue
			}
			if c, ok := Classes[g.Class]; ok {
				reserved += (c.MemMiB + OverheadMiB) << 20
			}
		}
	}
	return reserved
}

// PoolFreeBytes reads the thin pool.
func (m *Manager) PoolFreeBytes() uint64 {
	_, free, err := m.d.LVM.PoolStats(m.ctx)
	if err != nil {
		return 0
	}
	return free
}

// PoolBytes is the thin pool's data size, 0 when lvs fails.
func (m *Manager) PoolBytes() uint64 {
	size, _, err := m.d.LVM.PoolStats(m.ctx)
	if err != nil {
		return 0
	}
	return size
}

// poolUsedPct is how full the thin pool is: its data or its metadata,
// whichever is fuller, since either running out fails every guest's
// writes (DECISIONS I-586).
func (m *Manager) poolUsedPct() (float64, error) {
	size, free, err := m.d.LVM.PoolStats(m.ctx)
	if err != nil || size == 0 {
		return 0, err
	}
	pct := float64(size-free) / float64(size) * 100
	meta, err := m.d.LVM.PoolMetadataPercent(m.ctx)
	if err != nil {
		return 0, err
	}
	return max(pct, meta), nil
}

// Hello builds the reconciliation message for the stream. It carries the
// host's boot and each guest a host restart interrupted (I-645); both come
// from bbolt and the kernel, so a hostd or api restart loses neither.
func (m *Manager) Hello() *hostdv1.Hello {
	// PoolFreeBytes and PoolBytes read 0 while the pool is unavailable
	// (an lvs error), so an api older than pool_unavailable keeps new
	// machines off the host too (DECISIONS I-644).
	h := &hostdv1.Hello{HostId: m.cfg.HostID, FreeMemBytes: m.ReportedFreeBytes(), PoolFreeBytes: m.PoolFreeBytes(), PoolBytes: m.PoolBytes(), PoolUnavailable: m.PoolUnavailable(), Features: m.Features(), Arch: hostinfo.Arch()}
	// What the host has now, read at this hostd's start, which the api
	// lists in place of what it had at Register (I-1746, ENG-244).
	h.Os, h.MemBytes, h.Vcpus, h.Cores = hostinfo.OS(), m.cfg.TotalMemBytes, hostinfo.VCPUs(), m.cfg.Cores
	h.HostBootId, h.HostBootAt = m.hostBootInfo()
	// "connectors": this hostd relays UpdateConnectors and the connector
	// fields; "connector_products_128": accepts up to 128 narrow products per
	// connector (I-2337); "connector_forward": it also binds vsock 5300 and
	// reaches the proxy (DECISIONS I-1844, I-1860).
	h.Features = append(h.Features, connectors.FeatureGuest, connectors.FeatureWideProducts)
	if m.d.ConnFwd != nil {
		h.Features = append(h.Features, connectors.FeatureForward, connectors.FeatureGitHubRelay)
	}
	m.updateHello(h)
	if h.FreezeState, h.FreezeChoice, h.FreezeTpm = m.hostFreeze(); h.FreezeState != "" {
		h.Features = append(h.Features, FeatureHostFreeze)
	}
	if h.VoiceState, h.VoiceChoice, h.VoiceModel, h.VoiceReady = m.hostVoice(); h.VoiceState != "" {
		h.Features = append(h.Features, FeatureHostVoice)
	}
	gs, _ := m.d.State.ListGuests() // an unreadable table yields an empty Hello; the api reconciles from later samples
	for _, g := range gs {
		gst := &hostdv1.GuestStatus{GuestId: g.GuestID, State: g.State, Ip: g.IP, VsockCid: g.CID, SystemClosure: g.SystemClosure, BaseVersion: g.BaseVersion, Gpu: g.GPU}
		if g.Interrupted != nil {
			gst.InterruptedBootId, gst.InterruptedAt = g.Interrupted.BootID, g.Interrupted.At.Unix()
		}
		// A guest paused by the idle pause is reported `running` with
		// this marker, never as a state of its own (I-818). Its tier
		// ("paused" or "frozen") travels beside it so Hello reconciles
		// frozen machines without waiting for a sample (I-2098).
		if g.Resting != nil {
			gst.RestingAt = g.Resting.Since.Unix()
			gst.RestingTier = m.restTier(g)
		}
		// The api's burst permission, back from bbolt, so a hostd restart
		// does not hand an account past its allowance its cores again
		// (DECISIONS I-1128).
		gst.BurstDenied = g.BurstDenied
		gst.Layer = m.layerReport(g)
		gst.AgentPacks = m.agentPackReport(g)
		h.Guests = append(h.Guests, gst)
	}
	return h
}

// hostBootInfo is the host's boot id and its start in unix seconds; "" and 0 when
// either is unknown.
func (m *Manager) hostBootInfo() (string, int64) {
	if m.d.BootID == nil {
		return "", 0
	}
	id, err := m.d.BootID()
	if err != nil {
		return "", 0
	}
	var at int64
	if m.d.BootTime != nil {
		if t, err := m.d.BootTime(); err == nil {
			at = t.Unix()
		}
	}
	return id, at
}

// Heartbeat builds the periodic heartbeat.
func (m *Manager) Heartbeat() *hostdv1.Heartbeat {
	hb := &hostdv1.Heartbeat{FreeMemBytes: m.ReportedFreeBytes(), PoolFreeBytes: m.PoolFreeBytes(), PoolBytes: m.PoolBytes(), Draining: m.Draining(), PoolUnavailable: m.PoolUnavailable()}
	if ss := m.d.SessionState; ss != nil {
		hb.SessionLocked = ss(context.Background()) == SessionLocked
	}
	if m.d.Load1 != nil {
		hb.Load1 = m.d.Load1()
	}
	hb.LastUpdate = m.readLastUpdate()
	hb.FreezeState, hb.FreezeChoice, hb.FreezeTpm = m.hostFreeze()
	hb.VoiceState, hb.VoiceChoice, hb.VoiceModel, hb.VoiceReady = m.hostVoice()
	if hb.MemoryShort = m.MemoryShort(); hb.MemoryShort {
		hb.OtherProgramsBytes = m.othersHeld.Load()
	}
	gs, _ := m.d.State.ListGuests() // see Hello
	for _, g := range gs {
		if g.State == StateRunning {
			hb.RunningGuests++
		}
	}
	return hb
}

// --- secrets cache ----------------------------------------------------

func validateSecretNames(secrets []*hostdv1.Secret) *Error {
	for _, s := range secrets {
		switch s.Name {
		case SecretHostKey, SecretHostCert, SecretUserCA:
			return errf(CodeInvalidArgument, "secret name %s is reserved", s.Name)
		case "":
			return errf(CodeInvalidArgument, "secret name required")
		}
	}
	return nil
}

// cacheSecrets records a create's, start's or restore's delivery: the
// named secrets and the sshd material together. A delivery with nothing in
// it leaves the cache as it was, because a command that carries nothing
// (a start the api sent without fields, I-26) has nothing in hand, not an
// empty set. UpdateSecrets, which is always the whole named set, goes
// through replaceNamedSecrets instead (I-732).
func (m *Manager) cacheSecrets(guestID string, secrets []*hostdv1.Secret, sshCAPub string, hostKey, hostCert []byte) *Error {
	if err := validateSecretNames(secrets); err != nil {
		return err
	}
	var out []*guestdv1.Secret
	for _, s := range secrets {
		out = append(out, &guestdv1.Secret{Name: s.Name, Value: s.Value})
	}
	if len(hostKey) > 0 {
		out = append(out, &guestdv1.Secret{Name: SecretHostKey, Value: hostKey})
	}
	if len(hostCert) > 0 {
		out = append(out, &guestdv1.Secret{Name: SecretHostCert, Value: hostCert})
	}
	if sshCAPub != "" {
		caVal := sshCAPub
		if m.cfg.LocalUserCAPub != "" {
			caVal = localedge.AppendUserCA(sshCAPub, m.cfg.LocalUserCAPub)
		}
		out = append(out, &guestdv1.Secret{Name: SecretUserCA, Value: []byte(caVal)})
	}
	m.mu.Lock()
	if len(out) > 0 {
		m.secrets[guestID] = out
		if sshCAPub != "" && m.cfg.LocalUserCAPub != "" {
			if m.localCAPushed == nil {
				m.localCAPushed = make(map[string]bool)
			}
			m.localCAPushed[guestID] = true
		}
	}
	m.mu.Unlock()
	return nil
}

// replaceNamedSecrets makes secrets the guest's whole named set, an empty
// one included, and keeps the sshd material the cache holds, so a later
// boot that brings no delivery of its own still writes the host key
// (I-732). It returns the named set for guestd: the sshd material is not
// resent, so a secret change does not reload sshd.
func (m *Manager) replaceNamedSecrets(guestID string, secrets []*hostdv1.Secret) ([]*guestdv1.Secret, *Error) {
	if err := validateSecretNames(secrets); err != nil {
		return nil, err
	}
	named := make([]*guestdv1.Secret, 0, len(secrets))
	for _, s := range secrets {
		named = append(named, &guestdv1.Secret{Name: s.Name, Value: s.Value})
	}
	m.mu.Lock()
	out := make([]*guestdv1.Secret, 0, len(named)+3)
	out = append(out, named...)
	for _, s := range m.secrets[guestID] {
		switch s.Name {
		case SecretHostKey, SecretHostCert, SecretUserCA:
			out = append(out, s)
		}
	}
	m.secrets[guestID] = out
	m.mu.Unlock()
	return named, nil
}

func (m *Manager) cachedSecrets(guestID string) []*guestdv1.Secret {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.secrets[guestID]
}

// cacheTriggers records the trigger set a create, start or restore
// carried, and cachedTriggers hands it to the guest after Ready
// (DECISIONS I-1248). In memory only, as the secrets are: hostd keeps
// none of it, and the api sends it again on every start.
func (m *Manager) cacheTriggers(guestID string, set []*hostdv1.Trigger) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.triggers == nil {
		m.triggers = map[string][]*guestdv1.Trigger{}
	}
	if len(set) == 0 {
		delete(m.triggers, guestID)
		return
	}
	out := make([]*guestdv1.Trigger, 0, len(set))
	for _, t := range set {
		out = append(out, &guestdv1.Trigger{
			Name: t.GetName(), Kind: t.GetKind(), PromptPath: t.GetPromptPath(),
			Workdir: t.GetWorkdir(), Agent: t.GetAgent(), TimeoutS: t.GetTimeoutS(),
			Concurrency: t.GetConcurrency(), Gate: t.GetGate(), Dedupe: t.GetDedupe(),
			Enabled: t.GetEnabled(), Headless: t.GetHeadless(),
		})
	}
	m.triggers[guestID] = out
}

func (m *Manager) cachedTriggers(guestID string) []*guestdv1.Trigger {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.triggers[guestID]
}

// cachedHostKey reports whether the cache holds the guest's sshd host key.
func (m *Manager) cachedHostKey(guestID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.secrets[guestID] {
		if s.Name == SecretHostKey {
			return true
		}
	}
	return false
}

func (m *Manager) forgetSecrets(guestID string) {
	m.mu.Lock()
	delete(m.secrets, guestID)
	delete(m.connectors, guestID)
	delete(m.connKnown, guestID)
	delete(m.connPending, guestID)
	m.mu.Unlock()
	m.forgetWorkspace(guestID)
	m.forgetLayer(guestID)
	m.forgetAgentPacks(guestID)
}

// --- dispatch ---------------------------------------------------------

// Kind names a command for logs, metrics and the idempotency table.
func Kind(cmd *hostdv1.Command) string {
	switch cmd.Cmd.(type) {
	case *hostdv1.Command_CreateGuest:
		return "CreateGuest"
	case *hostdv1.Command_StartGuest:
		return "StartGuest"
	case *hostdv1.Command_StopGuest:
		return "StopGuest"
	case *hostdv1.Command_DestroyGuest:
		return "DestroyGuest"
	case *hostdv1.Command_ResizeVolume:
		return "ResizeVolume"
	case *hostdv1.Command_Build:
		return "Build"
	case *hostdv1.Command_ApplyConfig:
		return "ApplyConfig"
	case *hostdv1.Command_Snapshot:
		return "Snapshot"
	case *hostdv1.Command_Restore:
		return "Restore"
	case *hostdv1.Command_UpdateSecrets:
		return "UpdateSecrets"
	case *hostdv1.Command_SetPrincipals:
		return "SetPrincipals"
	case *hostdv1.Command_Exec:
		return "Exec"
	case *hostdv1.Command_Drain:
		return "Drain"
	case *hostdv1.Command_AnswerQuestion:
		return "AnswerQuestion"
	case *hostdv1.Command_SayToAgent:
		return "SayToAgent"
	case *hostdv1.Command_UpdateConnectors:
		return "UpdateConnectors"
	case *hostdv1.Command_SetTriggers:
		return "SetTriggers"
	case *hostdv1.Command_RunTrigger:
		return "RunTrigger"
	case *hostdv1.Command_WriteTriggerPrompt:
		return "WriteTriggerPrompt"
	case *hostdv1.Command_PauseGuest:
		return "PauseGuest"
	case *hostdv1.Command_WakeGuest:
		return "WakeGuest"
	case *hostdv1.Command_SetBurst:
		return "SetBurst"
	case *hostdv1.Command_DeleteSnapshot:
		return "DeleteSnapshot"
	case *hostdv1.Command_RestartHost:
		return "RestartHost"
	case *hostdv1.Command_StartAgent:
		return "StartAgent"
	case *hostdv1.Command_SetUpdateHold:
		return "SetUpdateHold"
	case *hostdv1.Command_SetHostFreeze:
		return "SetHostFreeze"
	case *hostdv1.Command_SetHostVoice:
		return "SetHostVoice"
	case *hostdv1.Command_VoiceWarm:
		return "VoiceWarm"
	case *hostdv1.Command_VoiceTranscribe:
		return "VoiceTranscribe"
	case *hostdv1.Command_SetWorkspaceBinary:
		return "SetWorkspaceBinary"
	case *hostdv1.Command_SetLayer:
		return "SetLayer"
	case *hostdv1.Command_SetAgentPacks:
		return "SetAgentPacks"
	case *hostdv1.Command_PrefetchBase:
		return "PrefetchBase"
	case *hostdv1.Command_FreezeGuest:
		return "FreezeGuest"
	case *hostdv1.Command_SyncLocalEdge:
		return "SyncLocalEdge"
	}
	return ""
}

// Target is the guest a command addresses ("" for host-level commands).
func Target(cmd *hostdv1.Command) string {
	switch c := cmd.Cmd.(type) {
	case *hostdv1.Command_CreateGuest:
		return c.CreateGuest.GuestId
	case *hostdv1.Command_StartGuest:
		return c.StartGuest.GuestId
	case *hostdv1.Command_StopGuest:
		return c.StopGuest.GuestId
	case *hostdv1.Command_DestroyGuest:
		return c.DestroyGuest.GuestId
	case *hostdv1.Command_ResizeVolume:
		return c.ResizeVolume.GuestId
	case *hostdv1.Command_ApplyConfig:
		return c.ApplyConfig.GuestId
	case *hostdv1.Command_Snapshot:
		return c.Snapshot.GuestId
	case *hostdv1.Command_Restore:
		return c.Restore.GuestId
	case *hostdv1.Command_UpdateSecrets:
		return c.UpdateSecrets.GuestId
	case *hostdv1.Command_SetPrincipals:
		return c.SetPrincipals.GuestId
	case *hostdv1.Command_Exec:
		return c.Exec.GuestId
	case *hostdv1.Command_AnswerQuestion:
		return c.AnswerQuestion.GuestId
	case *hostdv1.Command_SayToAgent:
		return c.SayToAgent.GuestId
	case *hostdv1.Command_StartAgent:
		return c.StartAgent.GuestId
	case *hostdv1.Command_UpdateConnectors:
		return c.UpdateConnectors.GuestId
	case *hostdv1.Command_SetTriggers:
		return c.SetTriggers.GuestId
	case *hostdv1.Command_RunTrigger:
		return c.RunTrigger.GuestId
	case *hostdv1.Command_WriteTriggerPrompt:
		return c.WriteTriggerPrompt.GuestId
	case *hostdv1.Command_PauseGuest:
		return c.PauseGuest.GuestId
	case *hostdv1.Command_WakeGuest:
		return c.WakeGuest.GuestId
	case *hostdv1.Command_FreezeGuest:
		return c.FreezeGuest.GuestId
	case *hostdv1.Command_SetBurst:
		return c.SetBurst.GuestId
	}
	return ""
}

// Dispatch handles idempotency and queues the command; the result reaches
// the Emitter. It is safe to call from the stream goroutine.
func (m *Manager) Dispatch(cmd *hostdv1.Command) {
	res, proceed := m.admit(cmd)
	if res != nil {
		m.d.Emit.Result(res)
		return
	}
	if !proceed {
		return // still executing; the result is sent when it finishes
	}
	kind := Kind(cmd)
	if kind == "Build" {
		m.mu.Lock()
		queued := m.buildBusy+len(m.buildCh) >= m.cfg.MaxBuilds
		m.mu.Unlock()
		if queued {
			// The client shows this as its own step rather than an
			// evaluation that seems to take minutes (DECISIONS I-320).
			m.buildLog(cmd.CommandId, "waiting for a build slot")
		}
		select {
		case m.buildCh <- job{cmd: cmd}:
			m.setQueueDepth()
		default:
			res := errResult(cmd.CommandId, errf(CodeInsufficientCapacity, "build queue full"))
			m.finish(cmd, res, time.Time{})
			m.clearInflight(cmd.CommandId)
			m.d.Emit.Result(res)
		}
		return
	}
	key := Target(cmd)
	voiceCmd := kind == "SetHostVoice" || kind == "VoiceWarm" || kind == "VoiceTranscribe"
	if key == "" {
		if voiceCmd {
			key = "voice"
		} else {
			key = "host"
		}
	}
	if ends(cmd) {
		m.leaves(key)
	}
	// A wake is milliseconds and is what a user is waiting for, so it
	// takes no op slot: with every slot held by builds it would otherwise
	// wait for one (I-818). A SetBurst is a state write and a cgroup
	// write, microseconds, and it is how the api holds an account to the
	// cores it paid for: behind a build's slot it would leave the host
	// handing out burst for the length of that build (I-1128). Voice
	// commands run in their own lane with no op slot so dictation never
	// waits behind builds or blocks host commands (I-2822).
	m.enqueue(key, job{cmd: cmd, noSlot: kind == "WakeGuest" || kind == "SetBurst" || kind == "SyncLocalEdge" || voiceCmd})
}

// admit records the command. It returns a stored result for a repeat, or
// proceed=false when the same command_id is executing now, else it claims
// the command (marks it in flight) and returns proceed=true. A
// started-but-unfinished record (hostd died mid-command) is re-executed
// except for Exec, which is not idempotent.
func (m *Manager) admit(cmd *hostdv1.Command) (*hostdv1.Result, bool) {
	if cmd.CommandId == "" {
		return errResult("", errf(CodeInvalidArgument, "command_id required")), false
	}
	kind := Kind(cmd)
	if kind == "" {
		return errResult(cmd.CommandId, errf(CodeInvalidArgument, "unknown command")), false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inflight[cmd.CommandId] {
		return nil, false
	}
	existing, err := m.d.State.StartCommand(&state.Command{CommandID: cmd.CommandId, Kind: kind, GuestID: Target(cmd)})
	if err != nil {
		return errResult(cmd.CommandId, errf(CodeInternal, "state write: %v", err)), false
	}
	if existing != nil {
		if existing.Status == "done" {
			res := &hostdv1.Result{}
			if err := proto.Unmarshal(existing.Result, res); err != nil {
				return errResult(cmd.CommandId, errf(CodeInternal, "stored result unreadable: %v", err)), false
			}
			return res, false
		}
		if kind == "Exec" {
			res := errResult(cmd.CommandId, errf(CodeInternal, "command interrupted"))
			m.finish(cmd, res, time.Time{})
			return res, false
		}
		_ = m.d.State.RestartCommand(cmd.CommandId) // the record exists (StartCommand found it); a failed touch changes nothing
	}
	m.inflight[cmd.CommandId] = true
	m.inflightTarget[cmd.CommandId] = Target(cmd)
	return nil, true
}

func (m *Manager) clearInflight(id string) {
	m.mu.Lock()
	delete(m.inflight, id)
	delete(m.inflightTarget, id)
	m.mu.Unlock()
}

func (m *Manager) enqueue(key string, j job) {
	m.mu.Lock()
	w, ok := m.workers[key]
	if !ok {
		w = &worker{ch: make(chan job, 64)}
		m.workers[key] = w
		m.wg.Add(1)
		go m.guestWorker(w)
	}
	m.mu.Unlock()
	select {
	case w.ch <- j:
	case <-m.ctx.Done():
	}
}

func (m *Manager) guestWorker(w *worker) {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case j := <-w.ch:
			m.runJob(j)
		}
	}
}

func (m *Manager) buildWorker() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case j := <-m.buildCh:
			m.setQueueDepth()
			m.mu.Lock()
			m.buildBusy++
			m.mu.Unlock()
			m.runJob(j)
			m.mu.Lock()
			m.buildBusy--
			m.mu.Unlock()
		}
	}
}

// buildLog sends one BuildLog line for a build command, numbered after
// the last one sent for it.
func (m *Manager) buildLog(commandID, line string) {
	m.mu.Lock()
	m.buildSeq[commandID]++
	seq := m.buildSeq[commandID]
	m.mu.Unlock()
	m.d.Emit.BuildLog(commandID, seq, line)
}

func (m *Manager) setQueueDepth() {
	if m.d.Metrics != nil {
		m.d.Metrics.BuildQueueDepth.Set(float64(len(m.buildCh)))
		if len(m.buildCh) >= 10 {
			m.Warn("build_queue_deep", fmt.Sprintf("%d builds queued", len(m.buildCh)))
		}
	}
}

// slotHeld marks the context of a job that holds one of the MaxOps slots.
type slotHeld struct{}

// withoutSlot runs wait with the caller's op slot given back, and takes a
// slot again before returning. A fork's copy waits this way for its fork
// point: the point's job queues behind any command for the source, and
// that command needs a slot, which a waiting copy would otherwise hold
// (DECISIONS I-701). A caller outside a slotted job (Execute in tests)
// just waits.
func (m *Manager) withoutSlot(ctx context.Context, wait func()) {
	if held, _ := ctx.Value(slotHeld{}).(bool); !held {
		wait()
		return
	}
	<-m.ops
	// Taken again whatever the context says: runJob's deferred release
	// expects a slot held.
	defer func() { m.ops <- struct{}{} }()
	wait()
}

func (m *Manager) runJob(j job) {
	if j.noSlot {
		if j.internal != nil {
			j.internal(m.ctx)
			return
		}
		if res := m.run(m.ctx, j.cmd); res != nil {
			m.d.Emit.Result(res)
		}
		return
	}
	select {
	case m.ops <- struct{}{}:
	case <-m.ctx.Done():
		return
	}
	defer func() { <-m.ops }()
	ctx := context.WithValue(m.ctx, slotHeld{}, true)
	if j.internal != nil {
		j.internal(ctx)
		return
	}
	if res := m.run(ctx, j.cmd); res != nil {
		m.d.Emit.Result(res)
	}
}

// Execute admits and runs a command to completion, returning its result
// (nil when the same command_id is executing already). Dispatch is the
// asynchronous path; tests call Execute directly.
func (m *Manager) Execute(ctx context.Context, cmd *hostdv1.Command) *hostdv1.Result {
	res, proceed := m.admit(cmd)
	if res != nil {
		return res
	}
	if !proceed {
		return nil
	}
	return m.run(ctx, cmd)
}

// run executes an admitted command and releases its in-flight claim.
func (m *Manager) run(ctx context.Context, cmd *hostdv1.Command) *hostdv1.Result {
	defer m.clearInflight(cmd.CommandId)
	start := m.d.Now()
	kind := Kind(cmd)
	m.d.Log.Info("command start", "event", "command_start", "command_id", cmd.CommandId, "kind", kind, "guest_id", Target(cmd))
	res := m.execute(ctx, cmd)
	if wasInterrupted(res) && (m.hostDown.Load() || m.shuttingDown.Load() && (kind == "StopGuest" || kind == "DestroyGuest" || kind == "WakeGuest")) {
		// Not stored: a resend after the restart runs the command again.
		// A stop, destroy or wake cut off by a plain hostd restart is resent
		// too: run again, it finds the guest as the cut left it and
		// finishes, where a stored failure left the machine in error or
		// refused the next wake (review-cli R2, I-2733). A boot cut off
		// that way is still answered (I-650): nothing else would settle
		// its half-started units.
		m.d.Log.Warn("command interrupted by the shutdown", "event", "command_result", "command_id", cmd.CommandId, "kind", kind, "result", "interrupted", "guest_id", Target(cmd))
		return nil
	}
	m.finish(cmd, res, start)
	return res
}

func (m *Manager) finish(cmd *hostdv1.Command, res *hostdv1.Result, start time.Time) {
	kind := Kind(cmd)
	result := "ok"
	if !res.Ok {
		result = res.Error.GetCode()
	}
	if m.d.Metrics != nil {
		m.d.Metrics.CommandsTotal.WithLabelValues(kind, result).Inc()
		if !start.IsZero() {
			m.d.Metrics.CommandDuration.WithLabelValues(kind).Observe(m.d.Now().Sub(start).Seconds())
		}
	}
	stored := res
	if kind == "VoiceTranscribe" && res.GetVoiceTranscribe() != nil {
		// Privacy invariant (I-2819, I-2822): never store tenant speech
		// transcripts in hostd's 7-day bbolt command result cache.
		cp := proto.Clone(res).(*hostdv1.Result)
		cp.Payload = nil
		stored = cp
	}
	b, err := proto.Marshal(stored)
	if err == nil {
		err = m.d.State.FinishCommand(cmd.CommandId, b)
	}
	if err != nil {
		m.d.Log.Error("result not stored", "event", "command_result", "command_id", cmd.CommandId, "kind", kind, "err", err.Error())
	}
	m.d.Log.Info("command done", "event", "command_result", "command_id", cmd.CommandId, "kind", kind, "result", result, "guest_id", Target(cmd))
}

func (m *Manager) execute(ctx context.Context, cmd *hostdv1.Command) *hostdv1.Result {
	id := cmd.CommandId
	switch c := cmd.Cmd.(type) {
	case *hostdv1.Command_CreateGuest:
		ctx, done := m.leaveable(ctx, Target(cmd))
		defer done()
		r, err := m.create(ctx, id, c.CreateGuest)
		m.endLog(id)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Create{Create: r} })
	case *hostdv1.Command_StartGuest:
		ctx, done := m.leaveable(ctx, Target(cmd))
		defer done()
		r, err := m.start(ctx, id, c.StartGuest)
		m.endLog(id)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Start{Start: r} })
	case *hostdv1.Command_StopGuest:
		m.left(Target(cmd))
		r, err := m.stopCmd(ctx, c.StopGuest)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Stop{Stop: r} })
	case *hostdv1.Command_DestroyGuest:
		m.left(Target(cmd))
		err := m.destroy(ctx, c.DestroyGuest)
		return payloadOrErr(id, err, nil)
	case *hostdv1.Command_ResizeVolume:
		err := m.resize(ctx, c.ResizeVolume)
		return payloadOrErr(id, err, nil)
	case *hostdv1.Command_Build:
		r, err := m.build(ctx, id, c.Build)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Build{Build: r} })
	case *hostdv1.Command_ApplyConfig:
		r, err := m.apply(ctx, id, c.ApplyConfig)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Apply{Apply: r} })
	case *hostdv1.Command_Snapshot:
		r, err := m.snapshotCmd(ctx, c.Snapshot)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Snapshot{Snapshot: r} })
	case *hostdv1.Command_Restore:
		ctx, done := m.leaveable(ctx, Target(cmd))
		defer done()
		r, err := m.restore(ctx, c.Restore)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Create{Create: r} })
	case *hostdv1.Command_UpdateSecrets:
		err := m.updateSecrets(ctx, c.UpdateSecrets)
		return payloadOrErr(id, err, nil)
	case *hostdv1.Command_SetPrincipals:
		err := m.setPrincipals(ctx, c.SetPrincipals)
		return payloadOrErr(id, err, nil)
	case *hostdv1.Command_Exec:
		r, err := m.exec(ctx, c.Exec)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Exec{Exec: r} })
	case *hostdv1.Command_Drain:
		err := m.drain(ctx)
		return payloadOrErr(id, err, nil)
	case *hostdv1.Command_AnswerQuestion:
		err := m.answerQuestion(ctx, c.AnswerQuestion)
		return payloadOrErr(id, err, nil)
	case *hostdv1.Command_SayToAgent:
		r, err := m.sayToAgent(ctx, c.SayToAgent)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Say{Say: r} })
	case *hostdv1.Command_StartAgent:
		r, err := m.startAgent(ctx, c.StartAgent)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_StartAgent{StartAgent: r} })
	case *hostdv1.Command_PauseGuest:
		r, err := m.pause(ctx, id, c.PauseGuest)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Pause{Pause: r} })
	case *hostdv1.Command_WakeGuest:
		r, err := m.wake(ctx, c.WakeGuest)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Wake{Wake: r} })
	case *hostdv1.Command_FreezeGuest:
		r, err := m.freezeCmd(ctx, id, c.FreezeGuest)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Freeze{Freeze: r} })
	case *hostdv1.Command_SetBurst:
		return payloadOrErr(id, m.setBurst(c.SetBurst), nil)
	case *hostdv1.Command_DeleteSnapshot:
		return payloadOrErr(id, m.deleteSnapshot(ctx, c.DeleteSnapshot), nil)
	case *hostdv1.Command_RestartHost:
		r, err := m.restartHost(ctx, c.RestartHost)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Restart{Restart: r} })
	case *hostdv1.Command_UpdateConnectors:
		return payloadOrErr(id, m.updateConnectors(ctx, c.UpdateConnectors), nil)
	case *hostdv1.Command_SetUpdateHold:
		return payloadOrErr(id, m.setUpdateHold(ctx, c.SetUpdateHold), nil)
	case *hostdv1.Command_SetHostFreeze:
		return payloadOrErr(id, m.setHostFreeze(ctx, c.SetHostFreeze), nil)
	case *hostdv1.Command_SetHostVoice:
		return payloadOrErr(id, m.setHostVoice(ctx, c.SetHostVoice), nil)
	case *hostdv1.Command_VoiceWarm:
		r, err := m.voiceWarm(ctx, c.VoiceWarm)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_VoiceWarm{VoiceWarm: r} })
	case *hostdv1.Command_VoiceTranscribe:
		r, err := m.voiceTranscribe(ctx, c.VoiceTranscribe)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_VoiceTranscribe{VoiceTranscribe: r} })
	case *hostdv1.Command_SetLayer:
		return payloadOrErr(id, m.setLayer(c.SetLayer), nil)
	case *hostdv1.Command_SetAgentPacks:
		return payloadOrErr(id, m.setAgentPacks(c.SetAgentPacks), nil)
	case *hostdv1.Command_SetWorkspaceBinary:
		return payloadOrErr(id, m.setWorkspaceBinary(ctx, c.SetWorkspaceBinary), nil)
	case *hostdv1.Command_PrefetchBase:
		return payloadOrErr(id, m.prefetchBase(ctx, c.PrefetchBase), nil)
	case *hostdv1.Command_SetTriggers:
		return payloadOrErr(id, m.setTriggers(ctx, c.SetTriggers), nil)
	case *hostdv1.Command_RunTrigger:
		r, err := m.runTrigger(ctx, c.RunTrigger)
		return payloadOrErr(id, err, func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_TriggerRun{TriggerRun: r} })
	case *hostdv1.Command_WriteTriggerPrompt:
		return payloadOrErr(id, m.writeTriggerPrompt(ctx, c.WriteTriggerPrompt), nil)
	case *hostdv1.Command_SyncLocalEdge:
		return payloadOrErr(id, m.syncLocalEdge(c.SyncLocalEdge), nil)
	}
	return errResult(id, errf(CodeInvalidArgument, "unknown command"))
}

func payloadOrErr(id string, err *Error, set func(*hostdv1.Result)) *hostdv1.Result {
	if err != nil {
		return errResult(id, err)
	}
	res := &hostdv1.Result{CommandId: id, Ok: true}
	if set != nil {
		set(res)
	}
	return res
}

func errResult(id string, e *Error) *hostdv1.Result {
	return &hostdv1.Result{CommandId: id, Ok: false, Error: &hostdv1.Error{Code: e.Code, Message: e.Message, FragmentLine: e.FragmentLine, PersonalLine: e.PersonalLine, ConsoleTail: e.ConsoleTail}}
}
