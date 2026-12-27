// Package hostfiles brings an appliance or an installer-made x86 host the
// host files it was set up without (DECISIONS I-1638). hostd's own update
// replaces only its binary (images/hostd-bundle/host/bin/
// repose-hostd-update), and design 1's Mac image was never replaced in
// place (it is gone, DECISIONS I-1776; ENG-298 removes its branch), so the
// zram swap (I-1626), the snapshot store volume (I-1636) and the
// --owned-host flag reach a host set up before them only through hostd.
//
// Ensure runs once at hostd's start, before anything uses the snapshot
// directory, and only where /etc/repose/appliance-version (written by the
// image's build.sh) or the installer's header in /etc/repose/hostd.env
// says the host is one of these; a fleet host has neither and nothing is
// written. Every write is a temporary file renamed into place, so a hostd
// killed at any point leaves each file old or new, never half, and the
// next start finishes the rest: files, then units, then hostd.env last.
package hostfiles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	hostdbundle "github.com/heracraft/repose/images/hostd-bundle"
	"github.com/heracraft/repose/internal/hostd/shell"
)

// ApplianceVersion marks the Mac appliance (build.sh writes it).
const ApplianceVersion = "/etc/repose/appliance-version"

// HostdEnv is hostd's flags on both kinds of host.
const HostdEnv = "/etc/repose/hostd.env"

// InstallerHeader is the first line ops/install-host-x86.sh writes into
// hostd.env on an owned host.
const InstallerHeader = "# hostd's flags on an x86 host (ops/install-host-x86.sh"

// FleetInstallerHeader is the first line ops/install-host-x86.sh --fleet writes
// into hostd.env. A fleet host is never eligible for owned-host files, units,
// or --owned-host (DECISIONS I-2595).
const FleetInstallerHeader = "# hostd's flags on a fleet host (ops/install-host-x86.sh, fleet)"

// OwnedFlag is the flag a host its user owns runs with (I-1626).
const OwnedFlag = "--owned-host"

// file is one host file: where the image keeps it, where it goes, its mode.
type file struct {
	src, dst string
	mode     os.FileMode
}

var files = []file{
	{"host/bin/repose-zram", "/usr/local/lib/repose/repose-zram", 0o755},
	{"host/bin/repose-snapshots-volume", "/usr/local/lib/repose/repose-snapshots-volume", 0o755},
	{"host/systemd/repose-zram.service", "/etc/systemd/system/repose-zram.service", 0o644},
	{"host/systemd/repose-snapshots-volume.service", "/etc/systemd/system/repose-snapshots-volume.service", 0o644},
	// The updater, its unit and the channel key (DECISIONS I-2063,
	// I-2064): a host installed before them gets the rollback and the
	// channel at its first start on a hostd that carries them.
	{"host/bin/repose-hostd-update", "/usr/local/lib/repose/repose-hostd-update", 0o755},
	{"host/systemd/repose-hostd-update.service", "/etc/systemd/system/repose-hostd-update.service", 0o644},
	{"host/etc/repose/channel.pub", "/etc/repose/channel.pub", 0o644},
	// WireGuard watchdog with DNS re-resolution (DECISIONS I-2595): delivered
	// to existing x86 owned hosts on their next hostd update so edge IP flips
	// reconnect without manual SSH.
	{"host/bin/repose-wg-watchdog", "/usr/local/lib/repose/repose-wg-watchdog", 0o755},
	{"host/systemd/repose-wg-watchdog.service", "/etc/systemd/system/repose-wg-watchdog.service", 0o644},
	{"host/systemd/repose-wg-watchdog.timer", "/etc/systemd/system/repose-wg-watchdog.timer", 0o644},
	// The park at a restart (DECISIONS I-2722), and what has it run before
	// the machines stop.
	{"host/systemd/repose-guest-park.service", "/etc/systemd/system/repose-guest-park.service", 0o644},
	{"host/systemd/guest@.service.d/10-repose.conf", "/etc/systemd/system/guest@.service.d/10-repose.conf", 0o644},
	{"host/systemd/virtiofsd@.service.d/10-repose.conf", "/etc/systemd/system/virtiofsd@.service.d/10-repose.conf", 0o644},
	{"host/systemd/virtiofsd-auth@.service.d/10-repose.conf", "/etc/systemd/system/virtiofsd-auth@.service.d/10-repose.conf", 0o644},
}

// units are enabled and started once their files are in place: the
// snapshot volume moves what the root holds onto it before hostd writes
// another snapshot (hostd has started nothing yet when Ensure runs).
var units = []string{"repose-zram.service", "repose-snapshots-volume.service", "repose-wg-watchdog.timer", "repose-guest-park.service"}

// Ensurer is Ensure's surroundings; Root prefixes every path (tests).
type Ensurer struct {
	Root string
	R    shell.Runner
	Log  *slog.Logger
	// Files is the embedded tree; nil is hostdbundle.HostFiles.
	Files fs.FS
}

// Result says what Ensure did. Restart is set when hostd.env changed:
// the running hostd was started without the new flag, so it exits and
// systemd starts it again (Restart=always; KillMode=process keeps the
// guests).
type Result struct {
	Eligible bool
	Written  []string
	Restart  bool
}

func (e *Ensurer) path(p string) string { return filepath.Join(e.Root, p) }

// isFleetEnv reports whether hostd.env belongs to a fleet host rather than an
// owned host: either it carries FleetInstallerHeader, or its HOSTD_ARGS omits
// --owned-host while passing fleet-only flags (--blob-api, --park-key-api,
// --blob-url, --park-key-vault).
func isFleetEnv(b []byte) bool {
	if bytes.HasPrefix(b, []byte(FleetInstallerHeader)) {
		return true
	}
	var hasOwned, hasFleetFlag bool
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "HOSTD_ARGS=")
		if !ok {
			continue
		}
		for _, tok := range strings.Fields(rest) {
			name, _, _ := strings.Cut(tok, "=")
			switch name {
			case OwnedFlag:
				hasOwned = true
			case "--blob-api", "--park-key-api", "--blob-url", "--park-key-vault":
				hasFleetFlag = true
			}
		}
	}
	return hasFleetFlag && !hasOwned
}

// Eligible reports whether this host is an owned appliance or an owned x86
// installer host, and so one Ensure may write to. Fleet hosts (NixOS or
// ops/install-host-x86.sh --fleet) are never eligible (DECISIONS I-2595).
func (e *Ensurer) Eligible() bool {
	b, err := os.ReadFile(e.path(HostdEnv))
	if err == nil && isFleetEnv(b) {
		return false
	}
	if _, statErr := os.Stat(e.path(ApplianceVersion)); statErr == nil {
		return true
	}
	return err == nil && bytes.HasPrefix(b, []byte(InstallerHeader))
}

// Ensure writes the missing or changed host files, enables and starts
// their units, and adds OwnedFlag to hostd.env, in that order. A failed
// step stops the ones after it, so hostd.env never names a flag whose
// host files are not in place and running, and the next start tries
// again, a unit that is enabled but not active included.
func (e *Ensurer) Ensure(ctx context.Context) (Result, error) {
	var res Result
	if !e.Eligible() {
		return res, nil
	}
	res.Eligible = true
	src := e.Files
	if src == nil {
		src = hostdbundle.HostFiles
	}
	changedUnits := false
	for _, f := range files {
		want, err := fs.ReadFile(src, f.src)
		if err != nil {
			return res, fmt.Errorf("host file %s: %w", f.src, err)
		}
		dst := e.path(f.dst)
		// Never overwrite an already-installed channel public key with
		// the comment-only placeholder (e.g., a lab key or a host rolled
		// back to an older hostd before a key existed).
		if f.dst == "/etc/repose/channel.pub" && !bytes.Contains(want, []byte("BEGIN PUBLIC KEY")) {
			if have, err := os.ReadFile(dst); err == nil && bytes.Contains(have, []byte("BEGIN PUBLIC KEY")) {
				continue
			}
		}
		if have, err := os.ReadFile(dst); err == nil && bytes.Equal(have, want) {
			if st, err := os.Stat(dst); err == nil && st.Mode().Perm() == f.mode {
				continue
			}
		}
		if err := writeAtomic(dst, want, f.mode); err != nil {
			return res, fmt.Errorf("host file %s: %w", f.dst, err)
		}
		res.Written = append(res.Written, f.dst)
		if strings.HasSuffix(f.dst, ".service") || strings.HasSuffix(f.dst, ".timer") || strings.HasSuffix(f.dst, ".conf") {
			changedUnits = true
		}
		e.Log.Info("host file written", "event", "host_file", "part", filepath.Base(f.dst), "bytes", len(want))
	}
	if changedUnits {
		if err := e.run(ctx, "systemctl", "daemon-reload"); err != nil {
			return res, err
		}
	}
	// A unit is done when it is enabled and active: `enable --now` leaves
	// a unit whose start failed enabled, and on the lab's appliance the
	// next start took that for done and wrote the flag (2026-11-26).
	// `start` runs a failed oneshot again.
	for _, u := range units {
		if !changedUnits && e.enabled(ctx, u) && e.active(ctx, u) {
			continue
		}
		if err := e.run(ctx, "systemctl", "enable", "--now", u); err != nil {
			return res, err
		}
		e.Log.Info("host unit started", "event", "host_file", "unit", u)
	}
	changed, err := e.ownedFlag()
	if err != nil {
		return res, err
	}
	if changed {
		res.Written = append(res.Written, HostdEnv)
		res.Restart = true
		e.Log.Info("host file written", "event", "host_file", "part", filepath.Base(HostdEnv), "flag", OwnedFlag)
	}
	return res, nil
}

func (e *Ensurer) run(ctx context.Context, argv ...string) error {
	if _, err := e.R.Run(ctx, argv...); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return nil
}

// enabled reports whether a unit is enabled; an error reads as no.
func (e *Ensurer) enabled(ctx context.Context, unit string) bool {
	r, err := e.R.Run(ctx, "systemctl", "is-enabled", unit)
	return err == nil && strings.TrimSpace(string(r.Stdout)) == "enabled"
}

// active reports whether a unit is active (a oneshot with
// RemainAfterExit that succeeded); failed, inactive or an error read as no.
func (e *Ensurer) active(ctx context.Context, unit string) bool {
	r, err := e.R.Run(ctx, "systemctl", "is-active", unit)
	return err == nil && strings.TrimSpace(string(r.Stdout)) == "active"
}

// ownedFlag puts OwnedFlag at the front of hostd.env's HOSTD_ARGS line,
// once; every other byte of the file stays as it was.
func (e *Ensurer) ownedFlag() (bool, error) {
	p := e.path(HostdEnv)
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	lines := strings.Split(string(b), "\n")
	found := false
	for i, l := range lines {
		rest, ok := strings.CutPrefix(l, "HOSTD_ARGS=")
		if !ok {
			continue
		}
		found = true
		for _, a := range strings.Fields(rest) {
			if a == OwnedFlag {
				return false, nil
			}
		}
		lines[i] = "HOSTD_ARGS=" + strings.TrimSpace(OwnedFlag+" "+rest)
		break
	}
	if !found {
		lines = append(lines[:len(lines)-1], "HOSTD_ARGS="+OwnedFlag, lines[len(lines)-1])
	}
	st, err := os.Stat(p)
	if err != nil {
		return false, err
	}
	if err := writeAtomic(p, []byte(strings.Join(lines, "\n")), st.Mode().Perm()); err != nil {
		return false, err
	}
	return true, nil
}

// writeAtomic writes data beside path and renames it over path, synced,
// so a reader or a crash sees the old file or the new one.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }() // gone after the rename; left only by a failure
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
