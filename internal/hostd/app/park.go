package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/mount"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/schedev"
	"github.com/heracraft/repose/internal/hostd/shell"
	"github.com/heracraft/repose/internal/parkkey"
)

// ParkOptions are hostd's guest park flags (DECISIONS I-652, I-653).
type ParkOptions struct {
	// Enabled parks running guests when the host shuts down and on
	// `hostd park`, and restores them at the next start.
	Enabled bool
	// KeyVaultURL and KeyName name the RSA key that wraps image keys; the
	// host's managed identity (BlobIdentity) needs Get and UnwrapKey on it.
	KeyVaultURL string
	KeyName     string
	// KeyFile is an RSA private key (PEM) used instead of Key Vault, for
	// staging and tests; it must not live on the host's disks.
	KeyFile string
	// KeyVsockPort, when set, is the vsock port on the hypervisor's host
	// (CID 2) where the launcher holding this VM wraps and unwraps image
	// keys with a key it keeps in the Mac's Keychain (DECISIONS I-1386,
	// internal/parkkey). Instead of Key Vault, on a host the customer owns.
	KeyVsockPort uint
	// KeyAPI wraps and unwraps guest park/freeze image keys via api-grpc
	// GetParkPublicKey/UnwrapParkKey over the host's mTLS connection (DECISIONS
	// I-2592); implemented by WS-C in park.go.
	KeyAPI bool
	// Deadline bounds one ParkAll.
	Deadline time.Duration
	// WriteRateMBs is the write rate in MB/s a park estimates a
	// snapshot at before one of its own has finished (I-796). 0 keeps
	// the park's own default, 100 MB/s.
	WriteRateMBs uint64
	// RestoreTimeout bounds one restore's surroundings; the image's own
	// read is added from WriteRateMBs. 0 keeps the default, 180 s.
	RestoreTimeout time.Duration
	// FreePageReporting gives guests started from now on a balloon with
	// free page reporting.
	FreePageReporting bool
	// ScheduledEvents runs the Azure Scheduled Events listener.
	ScheduledEvents bool
	// VMName is this VM's name in Scheduled Events' Resources.
	VMName string
}

// parkSetup builds the guest park's config and deps. With the park
// off it still returns the image volume, so images a host left behind
// when the park was turned off are removed at the next start.
func (d *Daemon) parkSetup(o Options, r shell.Runner, l lvm.LVM, log *slog.Logger) (guest.ParkConfig, guest.ParkDeps) {
	cfg := guest.ParkConfig{
		// The record directory keeps its pre-I-1002 name on purpose. A
		// switch replaces hostd and then the host reboots, so guests are
		// parked by the old binary and unparked by the new one: a renamed
		// directory would read as "no records" on exactly the restart that
		// ships the rename, and every guest would start cold. Do not
		// rename it to park.
		Enabled: o.Park.Enabled, RecordDir: filepath.Join(o.StateDir, "freeze"),
		Deadline: o.Park.Deadline, WriteRate: o.Park.WriteRateMBs * 1_000_000,
		RestoreTimeout: o.Park.RestoreTimeout,
	}
	deps := guest.ParkDeps{
		Image:       &park.Image{R: r, LVM: l, Mount: &mount.Real{R: r}},
		Fingerprint: park.Fingerprint,
		DiskMark:    park.DiskMark,
	}
	if !o.Park.Enabled && o.OwnedHost {
		// A server of the account's own keeps the key itself (DECISIONS
		// I-2721), and saves when its key is in a TPM or its owner said so
		// (I-2722).
		key := hostKey(o.StateDir)
		deps.Sealer = key
		deps.Own = &guest.OwnFreeze{Key: key, Path: filepath.Join(o.StateDir, "freeze-choice")}
		cfg.Enabled = true
	}
	if !cfg.Enabled {
		return cfg, deps
	}
	switch {
	case deps.Own != nil:
	case o.Park.KeyVsockPort != 0:
		deps.Sealer = parkkey.NewClient(parkkey.VsockDialer(parkkey.HostCID, uint32(o.Park.KeyVsockPort)))
	case o.Park.KeyFile != "":
		deps.Sealer = &park.FileKey{Path: o.Park.KeyFile}
	case o.Park.KeyAPI:
		if d == nil || d.id == nil {
			log.Error("guest park off: host identity unavailable for api park sealer", "event", "guest_park")
			cfg.Enabled = false
			return cfg, deps
		}
		hostID, err := uuid.Parse(d.id.Host.HostID)
		if err != nil {
			log.Error("guest park off: invalid host id for api park sealer", "event", "guest_park", "err", err.Error())
			cfg.Enabled = false
			return cfg, deps
		}
		sealer, err := park.NewAPISealer(hostID, filepath.Join(o.StateDir, park.APISealerCacheFile), d.DialHostService)
		if err != nil {
			log.Error("guest park off: api park sealer", "event", "guest_park", "err", err.Error())
			cfg.Enabled = false
			return cfg, deps
		}
		deps.Sealer = sealer
	case o.Park.KeyVaultURL != "" && o.Park.KeyName != "":
		kv, err := park.NewKeyVault(o.Park.KeyVaultURL, o.Park.KeyName, o.BlobIdentity)
		if err != nil {
			log.Error("guest park off: key vault", "event", "guest_park", "err", err.Error())
			cfg.Enabled = false
			return cfg, deps
		}
		deps.Sealer = kv
	default:
		log.Error("guest park off: no image key (--park-key-api, --park-key-vault and --park-key-name, --park-key-file, or --park-key-vsock)", "event", "guest_park")
		cfg.Enabled = false
	}
	return cfg, deps
}

// HostKeyFile is an owned x86 host's own wrapping key, in hostd's state
// directory.
const HostKeyFile = "park-key.json"

// hostKey is an owned host's key. A key that wrapped a save on this host
// is in use until that save is gone; records that cannot be read count as
// saves.
func hostKey(stateDir string) *park.HostKey {
	return &park.HostKey{Path: filepath.Join(stateDir, HostKeyFile), InUse: func(id string) bool {
		for _, dir := range []string{"rest", "freeze"} {
			recs := park.Store{Dir: filepath.Join(stateDir, dir)}
			ids, err := recs.List()
			if err != nil {
				return true
			}
			for _, g := range ids {
				if r, err := recs.Get(g); err != nil || r == nil || r.KeyID == id {
					return true
				}
			}
		}
		return false
	}}
}

// hostKeyLoop makes or reads the host's own key at hostd's start, moves it
// into a TPM that can be reached later, and says each time where it is. A
// key that does not open is tried again hourly.
func hostKeyLoop(ctx context.Context, k *park.HostKey, onChange func(), log *slog.Logger) {
	kind := k.Kind()
	if kind != "" {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
	for {
		wait := time.Minute // after a run of the installer
		err := k.Refresh(ctx)
		switch now := k.Kind(); {
		case ctx.Err() != nil:
			return
		case err != nil:
			wait = time.Hour
			log.Warn("host key not ready; a frozen machine waits for it", "event", "guest_park", "err", err.Error())
		case now != kind:
			kind = now
			log.Info("host key ready", "event", "guest_park", "kept_in", kind)
			if onChange != nil {
				onChange()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// parkKeyLoop keeps the wrap key's public half fresh, so a park at
// shutdown needs no network: at start, then hourly, with retries a
// minute apart until the first success.
func parkKeyLoop(ctx context.Context, s park.Sealer, log *slog.Logger) {
	if s == nil {
		return
	}
	wait := time.Duration(0)
	ok := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.Refresh(rctx)
		cancel()
		switch {
		case err != nil && !ok:
			log.Warn("image key not fetched; guests cannot be parked yet", "event", "guest_park", "err", err.Error())
			wait = time.Minute
		case err != nil:
			log.Warn("image key not refreshed; using the one fetched before", "event", "guest_park", "err", err.Error())
			wait = time.Hour
		default:
			if !ok {
				log.Info("image key fetched; guests can be parked", "event", "guest_park")
			}
			ok = true
			wait = time.Hour
		}
	}
}

// Park implements control.ParkBackend.
func (d *Daemon) Park(ctx context.Context, reason string) ([]guest.ParkResult, error) {
	if !d.mgr.ParkEnabled() {
		if reason == guest.ParkShutdown {
			return nil, nil // the shutdown unit asks on every host; off is a quiet no
		}
		return nil, errors.New("the guest park is off on this host (repose.host.park.enable)")
	}
	return d.mgr.ParkAll(ctx, reason), nil
}

// Unpark implements control.ParkBackend.
func (d *Daemon) Unpark(ctx context.Context) ([]guest.ParkResult, error) {
	res := d.mgr.UnparkAll(ctx)
	// Guests restored here were parked with hostd running: reconcile so
	// their monitors and shapes are as at a start.
	return res, d.mgr.Reconcile(ctx)
}

// eventHost adapts the manager to the Scheduled Events listener.
type eventHost struct{ m *guest.Manager }

func (e eventHost) ParkForEvent(ctx context.Context) {
	e.m.ParkAll(ctx, guest.ParkScheduledEvent)
}
func (e eventHost) UnparkNow(ctx context.Context) {
	e.m.UnparkAll(ctx)
	_ = e.m.Reconcile(ctx) // logged inside; the guests restored are running either way
}
func (e eventHost) SyncClocks(ctx context.Context) { e.m.SyncClocks(ctx) }

func scheduledEvents(o Options, m *guest.Manager, log *slog.Logger) *schedev.Listener {
	if !o.Park.ScheduledEvents {
		return nil
	}
	name := o.Park.VMName
	if name == "" {
		name, _ = os.Hostname() // empty matches every event, which is right for a lone VM
	}
	return &schedev.Listener{Resource: name, Host: eventHost{m}, Log: log}
}

// refreshKeyAtStart fetches the image key's public half before the first
// reconcile, so a park works from hostd's first minute. The restore in
// that reconcile needs Unwrap only, so it does not wait for this: with
// the vault unreachable, Hello would otherwise wait this fetch's 30 s on
// top of the unwrap's 90 (host-stg-01, 2026-10-12: 122 s).
func refreshKeyAtStart(ctx context.Context, s park.Sealer, log *slog.Logger) {
	if s == nil {
		return
	}
	go func() {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.Refresh(rctx); err != nil {
			log.Warn("image key not fetched at start", "event", "guest_park", "err", err.Error())
		}
	}()
}

// PauseOne implements control.PauseBackend: `hostd pause <guest>`
// (DECISIONS I-818).
func (d *Daemon) PauseOne(ctx context.Context, guestID, reason string) (*hostdv1.PauseResult, error) {
	return d.mgr.PauseGuest(ctx, guestID, reason)
}

// WakeOne implements control.PauseBackend: `hostd wake <guest>`.
func (d *Daemon) WakeOne(ctx context.Context, guestID, reason string) (*hostdv1.WakeResult, error) {
	return d.mgr.WakeGuest(ctx, guestID, reason)
}

// freezeSetup sets up the frozen tier of a rest on a Linux host
// (DECISIONS I-1818). Reading saves and making them are set apart: every
// Linux hostd reads, thaws and settles the saves under
// <state>/rest (RestEncrypted, RestRecordDir), so a start with the
// freeze off (--freeze-after 0, the idle pause rolled back, Key Vault not
// reachable) keeps every frozen machine frozen; a thaw with no key on
// the host fails its wake with a plain message and keeps the save. New
// freezes need the idle pause, a freeze line and the park's key to wrap
// each save's key with, and a guest's memory is never written to disk in
// the clear. A server of the account's own asks its OwnFreeze at each save. A Mac's own rest by save (macPark) is
// untouched. It reports whether the freeze loop should run.
func freezeSetup(o Options, mac bool, cfg *guest.Config, d *guest.Deps, log *slog.Logger) bool {
	if mac || d.Park.Image == nil {
		return false
	}
	cfg.Park.RestRecordDir = filepath.Join(o.StateDir, "rest")
	d.RestEncrypted = true
	if !o.PauseIdle || o.FreezeAfter <= 0 {
		return false
	}
	// The line a sample measures a paused rest against, freeze or no
	// freeze: a host with no key says its machines stay paused (I-2022).
	d.FreezeLine = o.FreezeAfter
	if !cfg.Park.Enabled || d.Park.Sealer == nil {
		log.Info("freeze off: no key to encrypt a resting machine's memory with; resting machines stay paused", "event", "guest_resting")
		return false
	}
	d.RestBySave = func(context.Context, string) bool { return true }
	d.RestSaveAfter = o.FreezeAfter
	if own := d.Park.Own; own != nil {
		log.Info("resting machines freeze when this server may", "event", "guest_resting", "freeze_after_s", int64(o.FreezeAfter.Seconds()), "state", own.State())
		return true
	}
	log.Info("freeze on", "event", "guest_resting", "freeze_after_s", int64(o.FreezeAfter.Seconds()))
	return true
}

// freezer is what freezeLoop drives (guest.Manager).
type freezer interface {
	SaveRests(ctx context.Context) int
}

// orphanRestSweeper is implemented by guest.Manager to reap orphan
// frz-rst-* volumes on long-running hosts without waiting for a restart
// (DECISIONS I-2582).
type orphanRestSweeper interface {
	SweepOrphanRestSaves(ctx context.Context) int
}

// freezeLoop freezes, every 30 s, the guests that have rested by pause
// past the freeze line (DECISIONS I-1818), and sweeps orphan frz-rst-*
// volumes once an hour (DECISIONS I-2582).
func freezeLoop(ctx context.Context, m freezer, log *slog.Logger) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	lastSweep := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if n := m.SaveRests(ctx); n > 0 {
			log.Info("resting machines frozen", "event", "guest_resting", "guests", n)
		}
		if sw, ok := m.(orphanRestSweeper); ok && time.Since(lastSweep) >= time.Hour {
			lastSweep = time.Now()
			if n := sw.SweepOrphanRestSaves(ctx); n > 0 {
				log.Info("orphan rest save volumes swept", "event", "guest_resting", "volumes", n)
			}
		}
	}
}
