// Package sysdep holds what guestd's request handlers need from the world
// outside their own logic: where files live, how a command is run, how the
// root filesystem is frozen, and how Docker is asked whether it is alive.
// Every one of them is an interface with a fake, so the handlers are tested
// without a guest.
package sysdep

import (
	"path/filepath"
	"strconv"
)

// Paths resolves every path in docs/interfaces/guest-conventions.md under an
// optional root. Tests pass a temp directory as the root; a real guest passes
// the empty string.
type Paths struct {
	Root string
	// Erofs is set on an erofs guest (DetectRuntime, DECISIONS I-1474).
	// The zero value is a Nix guest, so every Paths a test or handler
	// builds without it behaves as before.
	Erofs bool
}

// Runtime names the runtime this Paths was built for.
func (p Paths) Runtime() Runtime {
	if p.Erofs {
		return RuntimeErofs
	}
	return RuntimeNix
}

// join is Root/elem..., and /elem... on a real guest (empty Root): every
// path is absolute. With an empty Root, filepath.Join gave
// "run/repose/switch.log", which systemd-run refuses as StandardOutput
// ("Path ... is not absolute"), so every Switch failed (DECISIONS I-209).
func (p Paths) join(elem ...string) string {
	root := p.Root
	if root == "" {
		root = "/"
	}
	return filepath.Join(append([]string{root}, elem...)...)
}

// RunDir is /run/repose: tmpfs, created by the guest base module (02).
func (p Paths) RunDir() string { return p.join("run", "repose") }

// PathsRegistered is /run/repose/paths-registered: written after the first
// successful RegisterPaths; repose-paths.service in the guest waits for it
// before home-manager activates (DECISIONS I-67).
func (p Paths) PathsRegistered() string { return p.join("run", "repose", "paths-registered") }

// ProjectSetUp is the stamp a SetupProject that started the session unit
// leaves; repose-pin-profile waits for it so its copy-up runs after the
// boot (DECISIONS I-706).
func (p Paths) ProjectSetUp() string { return p.join("run", "repose", "project-set-up") }

// PathsLoaded is /var/lib/repose/paths-loaded, on the guest's volume:
// the sha256 of the last registration `nix-store --load-db` took. A start
// that is sent the same registration (the same closure) skips the load,
// which is on every start's path to the first login (DECISIONS I-225).
func (p Paths) PathsLoaded() string { return p.join("var", "lib", "repose", "paths-loaded") }

// TriggerSet is /var/lib/repose/trigger-set.json, root 0600, on the
// guest's volume: the project's trigger set as the api last sent it.
//
// The set is the api's state and the receiver answers 404 without it, so
// a guestd that restarts and has no set turns every delivery into "the
// route was removed" and every scheduled fire into a 404. It is on the
// volume and not a tmpfs so that it also survives a reboot and a move to
// another host, as a trigger's dedupe window does (DECISIONS I-1248,
// I-1254).
func (p Paths) TriggerSet() string { return p.join("var", "lib", "repose", "trigger-set.json") }

// NixDB is the guest's nix database, whose absence means nothing was
// ever loaded into it.
func (p Paths) NixDB() string { return p.join("nix", "var", "nix", "db", "db.sqlite") }

// SecretsDir is /run/repose/secrets: named secret values, 0400 dev.
func (p Paths) SecretsDir() string { return p.join("run", "repose", "secrets") }

// SecretsEnv is /run/repose/secrets.env, 0400 dev: the current secrets as
// export lines (DECISIONS I-475).
func (p Paths) SecretsEnv() string { return p.join("run", "repose", "secrets.env") }

// SecretsRefresh is /run/repose/secrets.refresh, 0400 dev: the guarded
// lines the BASH_ENV loader and the profile source to bring a process's
// secrets up to date without replacing a value it set itself (DECISIONS
// I-475).
func (p Paths) SecretsRefresh() string { return p.join("run", "repose", "secrets.refresh") }

// SecretsState is /run/repose/secrets.state, root 0600: the last generations
// of exported secrets, from which guestd writes secrets.refresh (I-475).
func (p Paths) SecretsState() string { return p.join("run", "repose", "secrets.state") }

// HooksSock is /run/repose/hooks.sock, the agent hook ingest.
func (p Paths) HooksSock() string { return p.join("run", "repose", "hooks.sock") }

// QuestionsDir holds the open `repose-ask` questions (DECISIONS I-244).
func (p Paths) QuestionsDir() string { return p.join("run", "repose", "questions") }

// DevSock is /run/repose/guestd.sock, the dev-mode stand-in for vsock.
func (p Paths) DevSock() string { return p.join("run", "repose", "guestd.sock") }

// Principals is /etc/ssh/principals/dev, read by sshd's
// AuthorizedPrincipalsFile.
func (p Paths) Principals() string { return p.join("etc", "ssh", "principals", "dev") }

// PrincipalsDir is the directory holding the principals files.
func (p Paths) PrincipalsDir() string { return p.join("etc", "ssh", "principals") }

// Home is /home/dev.
func (p Paths) Home() string { return p.join("home", "dev") }

// ProjectDir is /home/dev/<slug>, the project checkout.
func (p Paths) ProjectDir(slug string) string { return p.join("home", "dev", slug) }

// CheckoutFile is /home/dev/.repose/checkout: the name, under the home,
// of the checkout's directory, written by the CLI's first sync (DECISIONS
// I-368).
func (p Paths) CheckoutFile() string { return p.join("home", "dev", ".repose", "checkout") }

// CheckoutsFile is /home/dev/.repose/checkouts: the machine's other
// checkouts, one directory name per line, written by the CLI (DECISIONS
// I-480). guestd reads it to prefix a herdr agent's key (I-504).
func (p Paths) CheckoutsFile() string { return p.join("home", "dev", ".repose", "checkouts") }

// CloneState is /home/dev/.repose/clone.json: what became of the clone
// of the machine's GitHub repository (DECISIONS I-1968), written by
// guestd and read by the CLI.
func (p Paths) CloneState() string { return p.join("home", "dev", ".repose", "clone.json") }

// CloneTmp is /home/dev/.repose/clone-tmp, where a clone lands before it
// is moved to the checkout, so a clone cut short is never a checkout.
func (p Paths) CloneTmp() string { return p.join("home", "dev", ".repose", "clone-tmp") }

// StopMarker is /home/dev/.repose/stopped: the boot id of the last boot
// whose stop began, written before the stop's window save (DECISIONS
// I-646). repose-tmux-session reads it to tell a stop whose save failed
// from a machine that ended without a stop.
func (p Paths) StopMarker() string { return p.join("home", "dev", ".repose", "stopped") }

// ProjectJSON is /home/dev/.repose/project.json.
func (p Paths) ProjectJSON() string { return p.join("home", "dev", ".repose", "project.json") }

// TmuxSocket is dev's default tmux socket, /tmp/tmux-<uid>/default (the
// base turns tmux's secure socket off, nix/guest/base/tmux.nix). guestd
// stats it before it forks tmux, so a herdr machine pays no fork.
func (p Paths) TmuxSocket(uid int) string {
	return p.join("tmp", "tmux-"+strconv.Itoa(uid), "default")
}

// HerdrSock is herdr's api socket in dev's config directory
// (internal/multiplexer.HerdrSocket, DECISIONS I-504).
func (p Paths) HerdrSock() string { return p.join("home", "dev", ".config", "herdr", "herdr.sock") }

// EtcDir is /etc/repose.
func (p Paths) EtcDir() string { return p.join("etc", "repose") }

// EtcEnv is /etc/repose/env, sourced by /etc/profile.d/repose.sh (02).
func (p Paths) EtcEnv() string { return p.join("etc", "repose", "env") }

// BaseVersion is /etc/repose/base-version, written by the guest base (02).
func (p Paths) BaseVersion() string { return p.join("etc", "repose", "base-version") }

// CurrentSystem is /run/current-system, the running NixOS closure.
func (p Paths) CurrentSystem() string { return p.join("run", "current-system") }

// SystemProfile is the profile link a reboot lands on.
func (p Paths) SystemProfile() string {
	return p.join("nix", "var", "nix", "profiles", "system")
}

// ViewRoots is /nix/var/nix/gcroots/repose-view: one GC root per store
// path the host shares into this guest's store (the overlay's lower
// layer), so no nix garbage collection inside the guest deletes one and
// leaves a whiteout that hides it (DECISIONS I-588).
func (p Paths) ViewRoots() string { return p.join("nix", "var", "nix", "gcroots", "repose-view") }

// NixStore is the read-only virtio-fs share.
func (p Paths) NixStore() string { return p.join("nix", "store") }

// Proc is /proc. Tests point it at a fixture tree.
func (p Paths) Proc() string { return p.join("proc") }

// ProcPID is /proc/<pid>.
func (p Paths) ProcPID(pid string) string { return p.join("proc", pid) }

// CPUPressure is /proc/pressure/cpu, the guest's CPU pressure stall
// information (DECISIONS I-493).
func (p Paths) CPUPressure() string { return p.join("proc", "pressure", "cpu") }

// MemInfo is /proc/meminfo.
func (p Paths) MemInfo() string { return p.join("proc", "meminfo") }

// Mountinfo is /proc/self/mountinfo, read to decide the runtime and to
// find the block device under /run/repose/rw (DECISIONS I-1474).
func (p Paths) Mountinfo() string { return p.join("proc", "self", "mountinfo") }

// RWMount is /run/repose/rw, the erofs guest's volume (vdb, ext4).
func (p Paths) RWMount() string { return p.join("run", "repose", "rw") }

// BaseUpgraded is /run/repose/rw/.base-upgraded: the initramfs writes it
// when it rotated the overlay's upper directory for a new base, and
// guestd removes it after the menu's replay succeeded (DECISIONS I-1460).
func (p Paths) BaseUpgraded() string { return p.join("run", "repose", "rw", ".base-upgraded") }

// MenuApplied is /run/repose/rw/menu-applied.json, root 0600: the menu
// ApplyMenu last applied and how each item went (DECISIONS I-1460).
func (p Paths) MenuApplied() string { return p.join("run", "repose", "rw", "menu-applied.json") }

// AptManual is /run/repose/rw/apt-manual.list: the packages marked
// manual that the base does not carry, one per line, which a replay after
// a base upgrade installs again. The base's DPkg::Post-Invoke hook owns
// it and rewrites it whole at every dpkg run; guestd only reads it. It is
// on the volume's own root and not under /var/lib/repose, which is in the
// overlay's upper directory and rotates away with it (DECISIONS I-1476).
func (p Paths) AptManual() string { return p.join("run", "repose", "rw", "apt-manual.list") }

// AptManualLegacy is /var/lib/repose/apt-manual.list, where the proposal
// first put the list; read on a replay, from the live overlay and from
// the rotated upper (AptManualRotated), never written. Both reads are
// accepted for one release, then removed (DECISIONS I-1476).
func (p Paths) AptManualLegacy() string { return p.join("var", "lib", "repose", "apt-manual.list") }

// AptManualRotated is that legacy list in the upper directory the last
// base upgrade rotated away.
func (p Paths) AptManualRotated() string {
	return p.join("run", "repose", "rw", "overlay", "upper.prev", "var", "lib", "repose", "apt-manual.list")
}

// ServicesDir is /var/lib/repose/services, the direct bind of the
// volume's /services: a menu service's data lives in <id>/ under it, so
// it survives a base upgrade (DECISIONS I-1460).
func (p Paths) ServicesDir() string { return p.join("var", "lib", "repose", "services") }

// SystemdUnitDir is /etc/systemd/system, where a menu service's unit is
// written.
func (p Paths) SystemdUnitDir() string { return p.join("etc", "systemd", "system") }

// Etc is /etc/<elem...>.
func (p Paths) Etc(elem ...string) string { return p.join(append([]string{"etc"}, elem...)...) }

// Mounts is /proc/mounts, read to find the root block device.
func (p Paths) Mounts() string { return p.join("proc", "mounts") }

// Uptime is /proc/uptime.
func (p Paths) Uptime() string { return p.join("proc", "uptime") }

// BootID is /proc/sys/kernel/random/boot_id.
func (p Paths) BootID() string { return p.join("proc", "sys", "kernel", "random", "boot_id") }

// InotifyMax is the directory holding max_user_instances and max_user_watches.
func (p Paths) InotifyMax(name string) string {
	return p.join("proc", "sys", "fs", "inotify", name)
}

// DockerSock is the Docker daemon's unix socket.
func (p Paths) DockerSock() string { return p.join("var", "run", "docker.sock") }

// RootMount is the filesystem FIFREEZE is applied to, GrowFs measures and
// Sample and the disk warning statfs. Under a test root it is the root
// directory itself, which the fake freezer accepts and the real one never
// sees. On an erofs guest it is /run/repose/rw, the volume's ext4: / there
// is an overlayfs, which FIFREEZE refuses with EOPNOTSUPP and whose statfs
// is not the volume's (DECISIONS I-1460, I-1474).
func (p Paths) RootMount() string {
	if p.Erofs {
		return p.RWMount()
	}
	if p.Root == "" {
		return "/"
	}
	return p.Root
}

// SwitchLog is where a system activation's output lands (the transient
// unit writes it, guestd reads it back after the wait, I-148).
func (p Paths) SwitchLog() string { return p.join("run", "repose", "switch.log") }

// WorkspaceBinary is the installed repose-workspace daemon binary on erofs guests.
func (p Paths) WorkspaceBinary() string { return p.join("usr", "local", "bin", "repose-workspace") }

// WorkspaceLowerBinary is the read-only erofs lower layer copy of repose-workspace,
// used for overlayfs-safe rollback without creating a whiteout (DECISIONS I-2096).
func (p Paths) WorkspaceLowerBinary() string {
	return p.join("run", "repose", "ro", "usr", "local", "bin", "repose-workspace")
}

// WorkspaceSocket is the systemd socket-activated Unix socket for repose-workspace.
func (p Paths) WorkspaceSocket() string {
	return p.join("run", "repose", "workspace", "workspace.sock")
}

// WorkspaceBinaryCache caches {ino, size, mtime, version, sha256} on tmpfs so
// Ping stays under 1 ms without re-hashing the binary (DECISIONS I-2096).
func (p Paths) WorkspaceBinaryCache() string {
	return p.join("run", "repose", "workspace-binary.json")
}

// WorkspaceCgroupProcs is the systemd cgroup process list for repose-workspace.service,
// used as an old-daemon busyness fallback before supports_drain_signal (DECISIONS I-2096).
func (p Paths) WorkspaceCgroupProcs() string {
	return p.join("sys", "fs", "cgroup", "system.slice", "repose-workspace.service", "cgroup.procs")
}
