package main

import (
	"time"

	"flag"

	"github.com/heracraft/repose/internal/hostd/app"
)

// platformFlags are hostd's flags on macOS (design 2, DECISIONS I-1664).
func platformFlags(fs *flag.FlagSet, o *app.Options) {
	fs.StringVar(&o.Mac.User, "mac-user", "", "the user every VM runs as when hostd is root (a LaunchDaemon); a VM never runs as root (DECISIONS I-1664)")
	fs.StringVar(&o.Mac.VolumesDir, "mac-volumes-dir", "", "guest volumes, one sparse file each, on APFS (default <state>/volumes)")
	fs.StringVar(&o.Mac.LaunchdDir, "mac-launchd-dir", "", "the launchd jobs hostd writes for its VMs, and their logs (default <state>/launchd)")
	fs.StringVar(&o.Mac.Launcher, "mac-launcher", "", "repose-vm, the VM launcher (default: beside hostd)")
	fs.StringVar(&o.Mac.NetDir, "mac-net-dir", "", "the userspace switch's sockets, one <tap>.sock a VM; empty puts every VM on VZ's NAT with no rules (lab only)")
	fs.IntVar(&o.Mac.NetMTU, "mac-net-mtu", 65520, "the MTU of each VM's NIC and its eth0 (65520: the file-handle NIC carries 27-38 Gbit/s against 4.9 at 1500, I-1668)")
	fs.StringVar(&o.Mac.Mke2fs, "mac-mke2fs", "", "mke2fs, which makes a new volume's ext4 (e2fsprogs; macOS ships none)")
	fs.Uint64Var(&o.Mac.GuestMemMiB, "mac-guest-mem-mib", 0, "each machine's memory in MiB, below the Mac's placeable memory; VZ's park and wake time follow it (DECISIONS I-1666); 0 is half the Mac's memory, at most 8192")
	fs.StringVar(&o.Mac.DiskCache, "mac-disk-cache", "cached", "each machine disk's VZ caching mode: automatic, cached or uncached; cached built the lab's Go benchmark 4.8x faster than automatic (DECISIONS I-1666)")
	fs.StringVar(&o.Mac.DiskSync, "mac-disk-sync", "full", "each machine disk's VZ synchronization mode: full (F_FULLFSYNC on every guest flush, safe through a power cut), fsync (5x the small-sync rate, not safe through one), or none (DECISIONS I-1666)")
	fs.UintVar(&o.Mac.MemoryCommitPct, "mac-memory-commit-pct", 100, "how much of the Mac's memory, less what macOS keeps, the machines may be started with together, in percent: a start gets its size or what is left, and is refused below 2048 MiB; 0 is no bound (DECISIONS I-1666)")
	fs.UintVar(&o.Mac.VCPUCommit, "mac-vcpu-commit", 0, "the vCPUs the machines may be started with together: a start gets its vCPUs or what is left, at least 2; 0 is the Mac's cores plus two (DECISIONS I-1666)")
	fs.BoolVar(&o.Mac.RestBySave, "mac-rest-by-save", true, "an idle machine rests as a save file, giving all its memory back, while the Mac is unlocked; restored at the lock (DECISIONS I-1682, the owner's ruling ENG-273); false: it rests by pause, its memory held")
	fs.DurationVar(&o.Mac.RestSaveAfter, "mac-rest-save-after", 30*time.Minute, "how long an idle machine rests by pause (a wake under a second, its memory held) before it is saved and gives its memory back; at once when macOS has under a quarter of its memory free; 0 saves at the pause (DECISIONS I-1682)")
	fs.StringVar(&o.Mac.E2fsck, "mac-e2fsck", "", "e2fsck, which checks a restored snapshot's volume")
	fs.StringVar(&o.Mac.GPULibDir, "mac-gpu-lib-dir", "", "directory containing libgfxstream_backend.dylib and libvulkan_kosmickrisp.dylib (default: <bundle>/lib, DECISIONS I-2808)")
	fs.StringVar(&o.Mac.SharePorts, "mac-share-ports", "", "comma-separated Mac localhost ports to share with guests over vsock 5301 (PORT or GUEST:HOST, off by default, DECISIONS I-2810)")
}
