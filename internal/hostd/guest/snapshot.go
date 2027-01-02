package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/snapshot"
	"github.com/heracraft/repose/internal/hostd/state"
)

// FreezeWarnAfter is the freeze window that produces a warning.
const FreezeWarnAfter = 2 * time.Second

func (m *Manager) snapshotTargets(useRemote bool) (snapshot.Blob, *snapshot.ChunkedPipeline, *Error) {
	if !useRemote {
		return m.d.Blob, m.d.Chunked, nil
	}
	if m.d.RemoteBlob != nil {
		return m.d.RemoteBlob, m.d.RemoteChunked, nil
	}
	if m.d.Blob != nil && !m.cfg.Owned {
		return m.d.Blob, m.d.Chunked, nil
	}
	return nil, nil, errf(CodeInvalidArgument, "remote snapshot storage not configured on this host")
}

func (m *Manager) snapshotCmd(ctx context.Context, c *hostdv1.Snapshot) (*hostdv1.SnapshotResult, *Error) {
	g, gerr := m.getGuest(c.GuestId)
	if gerr != nil {
		return nil, gerr
	}
	switch c.Reason {
	case "scheduled", "stop", "manual":
	case "":
		c.Reason = "manual"
	default:
		return nil, errf(CodeInvalidArgument, "reason %q must be scheduled, stop or manual", c.Reason)
	}
	return m.snapshotGuest(ctx, g, c.Reason, c.PrevBlobPath, c.UseRemoteStore)
}

// BlobPath is <user_id>/<project_id>/<ts>.img.zst; a guest created without
// a user_id (an old CreateGuest shape) falls under its project only.
//
// The timestamp carries microseconds because it is the whole of the
// path's uniqueness: at milliseconds, two snapshots of one project in
// the same millisecond wrote the same blob, and the second overwrote
// the first silently. A stop that snapshots followed at once by a
// manual snapshot does exactly that, and the api is then holding two
// snapshot rows pointing at one blob, so retiring either takes the
// other's bytes with it and the survivor cannot be restored (I-910).
// Old paths are stored per snapshot and keep working.
func BlobPath(g *state.Guest, ts time.Time) string {
	name := ts.UTC().Format("2006-01-02T15-04-05.000000Z") + ".img.zst"
	if g.UserID == "" {
		return path.Join(g.ProjectID, name)
	}
	return path.Join(g.UserID, g.ProjectID, name)
}

// snapshotGuest freezes (when running), takes the LVM snapshot, thaws,
// streams it to the store and removes the LVM snapshot whatever happened.
func (m *Manager) snapshotGuest(ctx context.Context, g *state.Guest, reason, prevBlobPath string, useRemote bool) (*hostdv1.SnapshotResult, *Error) {
	if _, _, err := m.snapshotTargets(useRemote); err != nil {
		return nil, err
	}
	t, err := m.takeSnapshot(ctx, g, reason)
	if err != nil {
		return nil, err
	}
	return m.uploadSnapshot(ctx, g, t, prevBlobPath, useRemote)
}

// takenSnapshot is an LVM snapshot taken and not yet uploaded.
type takenSnapshot struct {
	lv     string // the LVM snapshot volume
	reason string
	start  time.Time
	freeze time.Duration // freeze, lvcreate -s and thaw; 0 for a stopped guest
	fail   func(*Error) (*hostdv1.SnapshotResult, *Error)
	log    *slog.Logger
}

// takeSnapshot freezes (when running), takes the LVM snapshot and thaws.
// From its return the snapshot is a fixed point in time, whatever the
// guest does next; uploadSnapshot streams and removes it.
func (m *Manager) takeSnapshot(ctx context.Context, g *state.Guest, reason string) (*takenSnapshot, *Error) {
	return m.takeSnapshotAs(ctx, g, reason, "")
}

// takeSnapshotAs is takeSnapshot into the volume lv ("" for a snap-*
// name of its own).
func (m *Manager) takeSnapshotAs(ctx context.Context, g *state.Guest, reason, lv string) (*takenSnapshot, *Error) {
	switch g.State {
	case StateRunning, StateStopped, StateError:
	default:
		return nil, errf(CodeInvalidArgument, "guest is %s; snapshot needs running or stopped", g.State)
	}
	start := m.d.Now()
	if lv == "" {
		lv = fmt.Sprintf("snap-%s-%d", g.GuestID, start.UnixMilli())
	}
	t := &takenSnapshot{lv: lv, reason: reason, start: start}
	// From here the volume is this snapshot's, so the reconcile sweep
	// must not take it (I-906). Every path out of takeSnapshotAs and
	// uploadSnapshot releases it: the failure paths below through
	// t.fail, and the success path through uploadSnapshot's defer.
	m.snapStarted(t.lv)
	vol := VolumeName(g.GuestID)
	t.log = m.log(g).With("reason", reason)
	t.log.Info("snapshot start", "event", "snapshot_start")
	t.fail = func(e *Error) (*hostdv1.SnapshotResult, *Error) {
		m.snapDone(t.lv)
		t.log.Error("snapshot failed", "event", "snapshot_fail", "code", e.Code, "reason", e.Message)
		if m.d.Metrics != nil {
			m.d.Metrics.SnapshotDuration.WithLabelValues(reason, e.Code).Observe(m.d.Now().Sub(start).Seconds())
		}
		return nil, e
	}
	failed := func(e *Error) (*takenSnapshot, *Error) {
		_, e = t.fail(e)
		return nil, e
	}
	if m.d.FileVolumes {
		// A machine whose disk is gone (a restore that did not finish)
		// has nothing to snapshot. Said as guest_unresponsive, which the
		// api's destroy answers by stopping it, asking once more and then
		// skipping the final snapshot with a notice, so such a machine can
		// still be removed (DECISIONS I-1666; e2e-pocketmail, 2026-11-26).
		if ok, err := m.d.LVM.VolumeExists(ctx, vol); err == nil && !ok {
			return failed(errf(CodeGuestUnresponsive, "the machine's disk is gone; there is nothing to snapshot"))
		}
	}
	if e := m.snapshotRoom(g); e != nil {
		return failed(e)
	}
	if frozen, snapErr := m.snapshotFrozen(ctx, g, vol, t.lv); frozen {
		// A frozen guest's volume is snapshotted as it is, with no thaw
		// (DECISIONS I-1818): its disk was synced at the pause and no VM
		// writes to it, so the snapshot is consistent without guestd's
		// fsfreeze, and the nightly snapshot does not wake every frozen
		// machine on the host at once.
		if snapErr != nil {
			return failed(snapshotLVErr(snapErr))
		}
		return t, nil
	}
	if g.State == StateRunning {
		// The fsfreeze needs guestd, so a resting guest is woken first:
		// without this every resting guest produced one failed snapshot
		// and one freeze_timeout warning a night (I-818).
		sess, serr := m.sessionAwake(ctx, g)
		if serr != nil {
			return failed(serr)
		}
		fstart := m.d.Now()
		if err := sess.Freeze(ctx); err != nil {
			return failed(errf(CodeGuestUnresponsive, "guestd Freeze: %v", err))
		}
		lvErr := m.d.LVM.Snapshot(ctx, vol, t.lv)
		thawErr := sess.Thaw(ctx)
		window := m.d.Now().Sub(fstart)
		t.freeze = window
		if m.d.Metrics != nil {
			m.d.Metrics.SnapshotFreezeSeconds.Observe(window.Seconds())
		}
		if thawErr != nil {
			// guestd's watchdog thaws after 10 s; say so.
			m.Warn("freeze_timeout", "guest "+g.GuestID+": thaw request failed; guestd watchdog will thaw")
			if lvErr == nil {
				_ = m.d.LVM.RemoveVolume(ctx, t.lv) // the snapshot is unusable without a clean thaw record
			}
			return failed(errf(CodeInternal, "snapshot: thaw failed: %v", thawErr))
		}
		if window > FreezeWarnAfter {
			t.log.Warn("freeze window long", "event", "snapshot_start", "freeze_ms", window.Milliseconds())
		}
		if lvErr != nil {
			return failed(snapshotLVErr(lvErr))
		}
	} else {
		if err := m.d.LVM.Snapshot(ctx, vol, t.lv); err != nil {
			return failed(snapshotLVErr(err))
		}
	}
	return t, nil
}

// snapshotRoom refuses a running guest's snapshot on a host whose
// snapshots are kept in the guests' own pool (an owned host, I-1636) once
// the pool is PoolStartRefusePct full: every write the guest makes to a
// block the snapshot shares allocates in the pool the machines are about
// to run out of (I-1992). A stopped guest's snapshot costs the pool
// nothing until the volume is written, which needs a start, and a start
// is refused at the same mark; a destroy's final snapshot is one of
// those, and its volume goes next. That snapshot is skipped only when
// LVM itself refuses it (snapshotLVErr).
func (m *Manager) snapshotRoom(g *state.Guest) *Error {
	if !m.diskGuarded() || g.State != StateRunning {
		return nil
	}
	pct, err := m.poolUsedPct()
	if err != nil || pct < m.cfg.PoolStartRefusePct {
		return nil
	}
	return errf(CodeInsufficientCapacity, "thin pool %.0f%% full; no room for a running machine's snapshot", pct)
}

// snapshotLVErr is a failed lvcreate -s as the command's error. LVM
// refuses a new thin volume once the pool is past its autoextend
// threshold and cannot grow ("free space in thin pool ... reached
// threshold"): that is a full pool, insufficient_capacity, and not an
// internal fault whose raw text reached the customer (ENG-395).
func snapshotLVErr(err error) *Error {
	if !errors.Is(err, lvm.ErrPoolUnavailable) && strings.Contains(err.Error(), "thin pool") {
		return errf(CodeInsufficientCapacity, "thin pool full: lvcreate -s: %v", err)
	}
	return lvmErr("lvcreate -s", err)
}

// uploadSnapshot streams a taken snapshot to the store and removes the
// LVM snapshot whatever happened. It reads only what takeSnapshot fixed,
// so it may run while the guest stops (stopCmd) or keeps running.
func (m *Manager) uploadSnapshot(ctx context.Context, g *state.Guest, t *takenSnapshot, prevBlobPath string, useRemote bool) (*hostdv1.SnapshotResult, *Error) {
	blob, chunked, terr := m.snapshotTargets(useRemote)
	kept := ""
	defer func() {
		if kept != "" {
			// Kept as the snapshot's clone (SnapshotClones), under a name
			// the stale-snapshot sweep does not take.
			if err := m.d.LVM.Clone(context.Background(), t.lv, kept); err != nil {
				t.log.Warn("snapshot clone not kept", "event", "snapshot_done", "err", err.Error())
			}
		}
		_ = m.d.LVM.RemoveVolume(context.Background(), t.lv) // always, even on upload failure; a leftover snapshot is found by reconcile
		m.snapDone(t.lv)                                     // after the remove, so the sweep never races it
	}()
	if terr != nil {
		return t.fail(terr)
	}
	if err := m.d.LVM.Activate(ctx, t.lv); err != nil {
		return t.fail(lvmErr("lvchange -ay -K", err))
	}
	blobPath := BlobPath(g, t.start)
	meta := map[string]string{"guest_id": g.GuestID, "class": g.Class, "volume_bytes": fmt.Sprint(g.VolumeBytes), "reason": t.reason}
	// An erofs guest's snapshot names the base its volume was last booted
	// on, which is what the initramfs compares at the restored guest's
	// first boot; the api keeps the same label as snapshots.base_version
	// from the guest's base_version (DECISIONS I-1480).
	if g.BaseVersion != "" {
		meta["base_version"] = g.BaseVersion
	}
	if chunked != nil {
		res, uerr := chunked.Upload(ctx, snapshot.ChunkedUploadParams{
			Dev:          m.d.LVM.DevPath(t.lv),
			BlobPath:     blobPath,
			UserID:       g.UserID,
			ProjectID:    g.ProjectID,
			Reason:       t.reason,
			PrevBlobPath: prevBlobPath,
			Meta:         meta,
		})
		if uerr != nil {
			return t.fail(errf(CodeInternal, "snapshot upload failed: %v", uerr))
		}
		if res.Unchanged {
			if m.d.Metrics != nil {
				m.d.Metrics.SnapshotDuration.WithLabelValues(t.reason, "ok").Observe(m.d.Now().Sub(t.start).Seconds())
			}
			t.log.Info("snapshot unchanged", "event", "snapshot_done", "unchanged", true,
				"duration_ms", m.d.Now().Sub(t.start).Milliseconds(), "freeze_ms", t.freeze.Milliseconds(),
				"format", res.Format, "used_bytes", res.UsedBytes, "volume_bytes", g.VolumeBytes)
			m.emitEvent(&hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{
				GuestId:     g.GuestID,
				BaseVersion: g.BaseVersion,
				Format:      res.Format,
				Unchanged:   true,
			}})
			return &hostdv1.SnapshotResult{
				BaseVersion: g.BaseVersion,
				Format:      res.Format,
				Unchanged:   true,
			}, nil
		}
		packs := make([]*hostdv1.SnapshotPackInfo, len(res.Packs))
		for i, p := range res.Packs {
			packs[i] = &hostdv1.SnapshotPackInfo{
				BlobPath: p.Path,
				Bytes:    p.Bytes,
				Sha256:   p.Sha256,
			}
		}
		if m.d.Metrics != nil {
			m.d.Metrics.SnapshotBytesTotal.Add(float64(res.UploadedBytes))
			m.d.Metrics.SnapshotBytes.Set(float64(res.LogicalBytes))
			m.d.Metrics.SnapshotDuration.WithLabelValues(t.reason, "ok").Observe(m.d.Now().Sub(t.start).Seconds())
		}
		t.log.Info("snapshot done", "event", "snapshot_done", "bytes", res.Bytes,
			"uploaded_bytes", res.UploadedBytes, "logical_bytes", res.LogicalBytes,
			"duration_ms", m.d.Now().Sub(t.start).Milliseconds(), "base_version", g.BaseVersion,
			"freeze_ms", t.freeze.Milliseconds(), "format", res.Format, "raw_reason", res.RawReason,
			"journal_replayed", res.JournalReplayed, "used_bytes", res.UsedBytes, "volume_bytes", g.VolumeBytes,
			"new_chunks", res.NewChunks, "reused_chunks", res.ReusedChunks, "compacted_chunks", res.CompactedChunks,
			"new_packs", res.NewPacks, "reused_packs", res.ReusedPacks)
		if m.d.SnapshotClones && !useRemote {
			kept = KeptCloneName(blobPath)
		}
		reportedBytes := res.LogicalBytes
		if reportedBytes == 0 {
			reportedBytes = res.Bytes
		}
		m.emitEvent(&hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{
			GuestId:       g.GuestID,
			BlobPath:      res.BlobPath,
			Bytes:         reportedBytes,
			Sha256:        res.Sha256,
			BaseVersion:   g.BaseVersion,
			Format:        res.Format,
			UploadedBytes: res.UploadedBytes,
			LogicalBytes:  res.LogicalBytes,
			Packs:         packs,
		}})
		return &hostdv1.SnapshotResult{
			BlobPath:      res.BlobPath,
			Bytes:         reportedBytes,
			Sha256:        res.Sha256,
			BaseVersion:   g.BaseVersion,
			Format:        res.Format,
			UploadedBytes: res.UploadedBytes,
			LogicalBytes:  res.LogicalBytes,
			Packs:         packs,
		}, nil
	}
	r, err := m.d.Stream.Read(ctx, m.d.LVM.DevPath(t.lv))
	if err != nil {
		return t.fail(errf(CodeInternal, "snapshot stream: %v", err))
	}
	// The digest of exactly the bytes handed to the store goes back to the
	// api, which keeps it in Postgres; a restore checks the blob against
	// it, so bytes changed in the store are never restored (I-462).
	h := sha256.New()
	n, uerr := blob.Upload(ctx, blobPath, io.TeeReader(r, h), meta)
	cerr := r.Close()
	if uerr == nil && cerr != nil {
		uerr = cerr
	}
	if uerr != nil {
		return t.fail(errf(CodeInternal, "snapshot upload failed: %v", uerr))
	}
	// The store must hold what was sent before the api records it.
	info, ok, serr := blob.Stat(ctx, blobPath)
	if serr != nil {
		return t.fail(errf(CodeInternal, "snapshot upload check: %v", serr))
	}
	if !ok || info.Size != int64(n) {
		return t.fail(errf(CodeInternal, "snapshot upload check: the store holds %d bytes of %d", info.Size, n))
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if m.d.Metrics != nil {
		m.d.Metrics.SnapshotBytesTotal.Add(float64(n))
		m.d.Metrics.SnapshotBytes.Set(float64(n))
		m.d.Metrics.SnapshotDuration.WithLabelValues(t.reason, "ok").Observe(m.d.Now().Sub(t.start).Seconds())
	}
	// The format and the used bytes say what the duration was spent on:
	// an extent snapshot reads what the filesystem uses, a raw one reads
	// the whole volume (I-164).
	format, why, used, replayed := "raw", "", uint64(0), false
	if md, ok := r.(snapshot.Moder); ok {
		mo := md.Mode()
		format, why, used, replayed = mo.Format, mo.Why, mo.UsedBytes, mo.JournalReplayed
	}
	// read_wait_ms is how long the stream waited for the device (0 when
	// unknown): close to duration_ms means the disk set the pace; well
	// under it, zstd or the upload did (DECISIONS I-571).
	var readWaitMs int64
	if rt, ok := r.(snapshot.ReadTimer); ok {
		readWaitMs = rt.ReadDuration().Milliseconds()
	}
	t.log.Info("snapshot done", "event", "snapshot_done", "bytes", n, "duration_ms", m.d.Now().Sub(t.start).Milliseconds(), "base_version", g.BaseVersion,
		"freeze_ms", t.freeze.Milliseconds(), "read_wait_ms", readWaitMs,
		"format", format, "raw_reason", why, "journal_replayed", replayed, "used_bytes", used, "volume_bytes", g.VolumeBytes)
	if m.d.SnapshotClones && !useRemote {
		kept = KeptCloneName(blobPath)
	}
	m.emitEvent(&hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{GuestId: g.GuestID, BlobPath: blobPath, Bytes: n, Sha256: sum, BaseVersion: g.BaseVersion}})
	return &hostdv1.SnapshotResult{BlobPath: blobPath, Bytes: n, Sha256: sum, BaseVersion: g.BaseVersion}, nil
}

func (m *Manager) restore(ctx context.Context, c *hostdv1.Restore) (*hostdv1.CreateResult, *Error) {
	clone := c.Clone
	if c.GuestId == "" || c.ProjectId == "" || (c.BlobPath == "" && clone == nil) {
		return nil, errf(CodeInvalidArgument, "guest_id, project_id and blob_path (or clone) required")
	}
	if c.BlobPath != "" && clone != nil {
		return nil, errf(CodeInvalidArgument, "a restore names blob_path or clone, not both")
	}
	want := strings.ToLower(c.Sha256)
	if want != "" {
		if b, err := hex.DecodeString(want); err != nil || len(b) != sha256.Size {
			return nil, errf(CodeInvalidArgument, "sha256 must be 64 hex digits")
		}
	}
	if _, err := hexPrefix(c.GuestId); err != nil {
		return nil, err.(*Error)
	}
	existing, gerr := m.getGuest(c.GuestId)
	if gerr != nil && gerr.Code != CodeNotFound {
		return nil, gerr
	}
	if existing != nil && existing.State != StateRestoring && existing.State != StateError {
		if existing.State == StateStopped {
			return &hostdv1.CreateResult{GuestIp: existing.IP, VsockCid: existing.CID}, nil
		}
		return nil, errf(CodeAlreadyExists, "guest %s exists in state %s", c.GuestId, existing.State)
	}
	var (
		blob    snapshot.Blob
		chunked *snapshot.ChunkedPipeline
		src     *state.Guest
	)
	if clone != nil {
		var e *Error
		if src, e = m.cloneSource(c); e != nil {
			return nil, e
		}
	} else {
		var terr *Error
		if blob, chunked, terr = m.snapshotTargets(c.UseRemoteStore); terr != nil {
			return nil, terr
		}
	}
	if err := m.capacityCheck(ctx, c.GuestId, c.Class, c.VolumeBytes, false); err != nil {
		return nil, err
	}
	var info snapshot.Info
	if clone == nil {
		var ok bool
		var err error
		info, ok, err = blob.Stat(ctx, c.BlobPath)
		if err != nil {
			return nil, errf(CodeInternal, "blob: %v", err)
		} else if !ok {
			return nil, errf(CodeNotFound, "snapshot %s not in the store", c.BlobPath)
		}
	}
	// Which guest the restore makes (DECISIONS I-1458, I-1480): an erofs
	// guest with base_image, or a fork of an erofs guest, whose base is
	// the source's (or, if the cache no longer holds it, the newest
	// cached one); a Nix guest otherwise, its closure named or rebuilt
	// before the start as always.
	var base baseimg.Spec
	var baseVersion string
	switch {
	case c.BaseImage != nil && c.SystemClosure != "":
		return nil, errf(CodeInvalidArgument, "base_image and system_closure are exclusive")
	case c.BaseImage != nil:
		var perr *Error
		if base, perr = parseBase(c.BaseImage); perr != nil {
			return nil, perr
		}
		if m.d.Images == nil {
			return nil, errf(CodeInvalidArgument, "this host boots no erofs guests (no --images-dir)")
		}
		baseVersion = base.Version
	case src != nil && isErofs(src) && c.SystemClosure == "":
		baseVersion = src.BaseVersion
		if m.d.Images != nil && !m.d.Images.Has(baseVersion) {
			if n := m.d.Images.Newest(); n != "" {
				baseVersion = n
			}
		}
	case !m.NixOn():
		return nil, m.nixUnsupported("restore")
	}
	if c.SystemClosure != "" {
		if ok, err := m.d.Nix.PathExists(ctx, c.SystemClosure); err != nil {
			return nil, errf(CodeInternal, "nix path-info: %v", err)
		} else if !ok {
			return nil, errf(CodeNotFound, "system closure %s is not in the host store", c.SystemClosure)
		}
	}
	if c.Gpu && !m.gpuReady() {
		return nil, errf(CodeInvalidArgument, "GPU is supported only on owned Apple Silicon Macs running macOS 27 or later")
	}
	idx, err := m.d.State.AllocIndex(c.GuestId, m.maxIndex)
	if err != nil {
		return nil, errf(CodeInsufficientCapacity, "%v", err)
	}
	tap, _ := TapName(c.GuestId)
	mac, _ := MACAddr(c.GuestId)
	g := &state.Guest{
		GuestID: c.GuestId, ProjectID: c.ProjectId, UserID: c.UserId, ProjectSlug: c.ProjectSlug, RemoteURL: c.RemoteUrl,
		Class: c.Class, VolumeBytes: c.VolumeBytes, SystemClosure: c.SystemClosure, GPU: c.Gpu,
		IP: m.ipForIndex(idx), MAC: mac, Tap: tap, CID: cidForIndex(idx), IPIndex: idx,
		Env: c.Env, Principals: c.Principals, SSHCAPub: c.SshCaPub, HooksConfig: c.HooksConfig, ProjectJSON: c.ProjectJson,
		BaseVersion: baseVersion,
	}
	if src != nil && isErofs(src) {
		g.Menu = src.Menu
	}
	if err := m.setState(g, StateRestoring, ""); err != nil {
		return nil, errf(CodeInternal, "%v", err)
	}
	m.flushNeigh(ctx, g) // the address may be a destroyed guest's (I-1530)
	log := m.log(g)
	log.Info("restoring guest", "event", "guest_create", "class", g.Class)
	start := m.d.Now()
	vol := VolumeName(g.GuestID)
	fail := func(e *Error) (*hostdv1.CreateResult, *Error) {
		log.Error("restore failed", "event", "restore_fail", "code", e.Code, "reason", e.Message, "duration_ms", m.d.Now().Sub(start).Milliseconds())
		// A half-written volume is never left for a start to boot (I-461).
		if err := m.d.LVM.RemoveVolume(context.Background(), vol); err != nil {
			log.Warn("removing the volume of a failed restore", "event", "restore_fail", "err", err.Error())
		}
		_ = m.setState(g, StateError, "restore: "+e.Message) // e is what the api sees; the state write is logged inside
		if clone != nil {
			m.releaseForkPoint(clone)
		}
		return nil, e
	}
	// A volume left by an earlier attempt at this guest holds a partial
	// write (or a clone of a point that may be gone); an extent stream
	// writes only used blocks, so it starts over on a fresh one.
	if existing != nil {
		if err := m.d.LVM.RemoveVolume(ctx, vol); err != nil {
			return fail(lvmErr("lvremove", err))
		}
	}
	var kc string
	if clone == nil && !c.UseRemoteStore {
		kc = m.keptClone(ctx, c.BlobPath)
	}
	if clone != nil {
		pointMs, cloneMs, e := m.cloneVolume(ctx, src, clone, vol, c.VolumeBytes)
		if e != nil {
			return fail(e)
		}
		// No check follows: the volume is the source's own blocks at a
		// moment its filesystem was frozen, never bytes that came through
		// a store, and the guest's mount replays its journal as the
		// source's would (I-701).
		log.Info("restore done", "event", "restore_done", "source", "clone", "duration_ms", m.d.Now().Sub(start).Milliseconds(),
			"point_ms", pointMs, "clone_ms", cloneMs, "volume_bytes", g.VolumeBytes)
	} else if kc != "" {
		// The snapshot's own frozen volume, kept beside its stream on a
		// host whose volumes are APFS files (SnapshotClones): a clone of
		// it takes no time and no space, where the stream wrote every
		// used byte again (4.4 GB a restore, d2-lab 2026-11-26).
		if err := m.d.LVM.Clone(ctx, kc, vol); err != nil {
			return fail(lvmErr("clone", err))
		}
		if size, _, err := m.d.LVM.VolumeStats(ctx, vol); err == nil {
			if c.VolumeBytes > size {
				if err := m.d.LVM.ExtendVolume(ctx, vol, c.VolumeBytes); err != nil {
					return fail(lvmErr("extend", err))
				}
			} else if size > g.VolumeBytes {
				g.VolumeBytes = size
			}
		}
		log.Info("restore done", "event", "restore_done", "source", "kept_clone", "duration_ms", m.d.Now().Sub(start).Milliseconds(), "volume_bytes", g.VolumeBytes)
	} else {
		if err := m.d.LVM.CreateVolume(ctx, vol, g.VolumeBytes); err != nil {
			return fail(lvmErr("lvcreate", err))
		}
		// One download: the blob is hashed as it is written into the new
		// volume, and a digest that differs fails the restore and removes
		// the volume before anything can start it (I-700, which amends
		// I-462's check before the write). A snapshot from before I-462
		// has no digest and is restored unchecked.
		pr, pw := io.Pipe()
		dlErr := make(chan error, 1)
		var downloaded countingWriter
		wh := sha256.New()
		// With a digest to check, a write that fails lets the download
		// run on into the hash alone, so a blob changed in the store is
		// reported as that and not as whatever its bytes made the write
		// fail with.
		feed := &pipeFeed{w: pw, keepOn: want != ""}
		go func() {
			err := blob.Download(ctx, c.BlobPath, info.Version, io.MultiWriter(&downloaded, wh, feed))
			_ = pw.CloseWithError(err) // the reader sees err; CloseWithError itself cannot fail
			dlErr <- err
		}()
		var (
			dlOnce   sync.Once
			dlResult error
		)
		finishDownload := func() (error, bool) {
			dlOnce.Do(func() {
				_ = pr.Close() // stops the feed if it is still going; the error is the download's
				dlResult = <-dlErr
			})
			if dlResult != nil {
				return dlResult, false
			}
			if want != "" && hex.EncodeToString(wh.Sum(nil)) != want {
				return nil, true
			}
			return nil, false
		}
		var werr error
		if chunked != nil {
			verifyManifest := func() error {
				err, mismatch := finishDownload()
				if err != nil {
					return fmt.Errorf("snapshot download failed: %w", err)
				}
				if mismatch {
					return snapshot.ErrChecksumMismatch
				}
				return nil
			}
			werr = chunked.RestoreStream(ctx, m.d.LVM.DevPath(vol), c.BlobPath, c.UserId, pr, verifyManifest)
		} else {
			werr = m.d.Stream.Write(ctx, m.d.LVM.DevPath(vol), pr)
		}
		dlErrVal, mismatch := finishDownload()
		if dlErrVal != nil {
			return fail(errf(CodeInternal, "snapshot download failed: %v", dlErrVal))
		}
		if mismatch || errors.Is(werr, snapshot.ErrChecksumMismatch) {
			return fail(checksumMismatch(log))
		}
		if werr != nil {
			return fail(errf(CodeInternal, "restore stream: %v", werr))
		}
		written := m.d.Now()
		code, err := m.d.LVM.Fsck(ctx, vol)
		if err != nil {
			return fail(errf(CodeInternal, "e2fsck: %v", err))
		}
		if code > 1 {
			return fail(errf(CodeInternal, "filesystem check failed after restore (e2fsck exit %d)", code))
		}
		if m.d.FileVolumes {
			// The restore grew the file to its snapshot's size when that
			// was bigger (snapshot.Pipeline.GrowToSnapshot): the record
			// says what the machine has.
			if size, _, err := m.d.LVM.VolumeStats(ctx, vol); err == nil && size > g.VolumeBytes {
				g.VolumeBytes = size
			}
		}
		// The stages a slow restore spent its time on: the download and
		// the write overlap, the check follows (I-403). verify_ms stays,
		// 0, for the dashboards that read it (I-700).
		log.Info("restore done", "event", "restore_done", "source", "blob", "bytes", uint64(downloaded), "duration_ms", m.d.Now().Sub(start).Milliseconds(),
			"verify_ms", 0, "verified", want != "", "write_ms", written.Sub(start).Milliseconds(), "fsck_ms", m.d.Now().Sub(written).Milliseconds(), "volume_bytes", g.VolumeBytes)
	}
	if g.SystemClosure != "" {
		if err := m.d.Roots.Set(g.GuestID, g.SystemClosure); err != nil {
			return fail(errf(CodeInternal, "gcroot: %v", err))
		}
	}
	// The base is fetched ahead, so the start finds it; a fetch that fails
	// here fails nothing: the guest is marked and its start, which carries
	// base_image again, fetches it (I-1480, I-1484).
	if c.BaseImage != nil {
		if err := m.ensureBase(ctx, "", base); err != nil {
			log.Warn("base image not fetched ahead of the start", "event", "base_image", "base_version", base.Version, "code", err.Code)
			g.BaseNeedsFetch = true
		}
	}
	m.cacheTriggers(g.GuestID, c.Triggers)
	m.cacheConnectors(g.GuestID, c.Connectors)
	if err := m.cacheSecrets(g.GuestID, c.Secrets, c.SshCaPub, c.HostKey, c.HostCert); err != nil {
		return fail(err)
	}
	if err := m.setState(g, StateStopped, ""); err != nil {
		return nil, errf(CodeInternal, "%v", err)
	}
	if clone != nil {
		m.releaseForkPoint(clone)
	}
	return &hostdv1.CreateResult{GuestIp: g.IP, VsockCid: g.CID}, nil
}

// checksumMismatch is the failure of a restore whose blob is not the one
// the snapshot recorded (I-462): the store's copy was changed.
func checksumMismatch(log *slog.Logger) *Error {
	log.Error("snapshot checksum mismatch", "event", "restore_fail", "code", CodeInternal)
	return errf(CodeInternal, "snapshot checksum mismatch: the stored snapshot is not the one that was taken; nothing was restored")
}

// pipeFeed hands the download to the stream's pipe. Once the stream has
// stopped reading (the pipe is closed), keepOn swallows the error so the
// download goes on to its end for the hash; without it the error stops
// the download.
type pipeFeed struct {
	w      *io.PipeWriter
	keepOn bool
	closed bool
}

func (f *pipeFeed) Write(p []byte) (int, error) {
	if f.closed {
		return len(p), nil
	}
	if _, err := f.w.Write(p); err != nil {
		if !f.keepOn {
			return 0, err
		}
		f.closed = true
	}
	return len(p), nil
}

// countingWriter counts the bytes written through it.
type countingWriter uint64

func (c *countingWriter) Write(p []byte) (int, error) {
	*c += countingWriter(len(p))
	return len(p), nil
}

// snapStarted marks a snapshot volume as this host's work in progress,
// and snapDone releases it. The reconcile sweep skips what is marked
// (I-906); a mark left by a hostd that died is gone with the process,
// which is what makes the sweep at start right to take everything.
func (m *Manager) snapStarted(lv string) {
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	m.snapInFlight[lv] = true
}

func (m *Manager) snapDone(lv string) {
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	delete(m.snapInFlight, lv)
}

// snapBusy reports whether lv is being taken or uploaded right now.
func (m *Manager) snapBusy(lv string) bool {
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	return m.snapInFlight[lv]
}

// deleteSnapshot removes one snapshot this host keeps on its own disk,
// for the api's retention (DECISIONS I-1636). A store hostd cannot delete
// from (Azure Blob, whose snapshots the api deletes itself) refuses.
func (m *Manager) deleteSnapshot(ctx context.Context, c *hostdv1.DeleteSnapshot) *Error {
	d, ok := m.d.Blob.(snapshot.Deleter)
	if !ok {
		return errf(CodeInvalidArgument, "this host keeps no snapshots to delete")
	}
	if c.BlobPath == "" || strings.Contains(c.BlobPath, "..") || strings.HasPrefix(c.BlobPath, "/") {
		return errf(CodeInvalidArgument, "blob_path %q is not a snapshot path", c.BlobPath)
	}
	if err := d.Delete(ctx, c.BlobPath); err != nil {
		return errf(CodeInternal, "snapshot delete: %v", err)
	}
	m.d.Log.Info("snapshot deleted", "event", "snapshot_delete")
	return nil
}

// KeptCloneName is the volume a snapshot's frozen clone is kept under
// (SnapshotClones): derived from its store path, so a restore of that
// snapshot finds it, and not a name the stale-snapshot sweep takes.
func KeptCloneName(blobPath string) string {
	h := sha256.Sum256([]byte(blobPath))
	return "kept-" + hex.EncodeToString(h[:12])
}

// keptClone is the kept clone of the snapshot at blobPath, or "" when the
// host keeps none or it is gone.
func (m *Manager) keptClone(ctx context.Context, blobPath string) string {
	if !m.d.SnapshotClones || blobPath == "" {
		return ""
	}
	name := KeptCloneName(blobPath)
	if ok, err := m.d.LVM.VolumeExists(ctx, name); err != nil || !ok {
		return ""
	}
	return name
}

// SetOnDestroyed sets Deps.OnDestroyed once the manager exists (the
// platform's loop, which has the snapshot store's path).
func (m *Manager) SetOnDestroyed(f func()) { m.onDestroyed.Store(&f) }

// LiveProjects is the project ids that have a guest on this host.
func (m *Manager) LiveProjects() map[string]bool {
	out := map[string]bool{}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil
	}
	for _, g := range gs {
		out[g.ProjectID] = true
	}
	// A project whose guest went in the last GoneGrace is still live: an
	// in-place restore destroys the old guest before the new one is
	// made, and the sweep at that destroy took the clone the restore was
	// about to read, so every restore read the stream (10-27 s instead of
	// the clone's instant, lab Mac 2026-11-27; DECISIONS I-1726).
	now := m.d.Now()
	m.goneMu.Lock()
	for pid, at := range m.gone {
		if now.Sub(at) < GoneGrace {
			out[pid] = true
		} else {
			delete(m.gone, pid)
		}
	}
	m.goneMu.Unlock()
	return out
}

// GoneGrace is how long a project whose guest was destroyed keeps its
// kept snapshot clones (I-1726).
const GoneGrace = 5 * time.Minute

// noteGone records that a project's guest was destroyed now.
func (m *Manager) noteGone(projectID string) {
	m.goneMu.Lock()
	defer m.goneMu.Unlock()
	if m.gone == nil {
		m.gone = map[string]time.Time{}
	}
	m.gone[projectID] = m.d.Now()
}

// SweepKeptClones removes every kept clone whose snapshot is not among
// present, the store paths the store holds (expired or removed snapshots
// are not), so a clone never outlives its snapshot. It is given the
// store's whole list; an empty list removes every kept clone.
func (m *Manager) SweepKeptClones(ctx context.Context, present []string) {
	want := map[string]bool{}
	for _, p := range present {
		want[KeptCloneName(p)] = true
	}
	vols, err := m.d.LVM.ListVolumes(ctx)
	if err != nil {
		return
	}
	for _, v := range vols {
		if strings.HasPrefix(v, "kept-") && !want[v] {
			if err := m.d.LVM.RemoveVolume(ctx, v); err != nil {
				m.d.Log.Warn("kept snapshot clone not removed", "event", "snapshot_prune", "err", err.Error())
			}
		}
	}
}

// snapshotFrozen takes the LVM snapshot of a frozen guest's volume under
// its wake lock, so no thaw starts the VM while it is taken. It reports
// whether the guest was frozen (and so whether it did anything).
func (m *Manager) snapshotFrozen(ctx context.Context, g *state.Guest, vol, lv string) (bool, error) {
	if g.State != StateRunning || !m.restSaved(g) {
		return false, nil
	}
	l := m.wakeLock(g.GuestID)
	l.Lock()
	defer l.Unlock()
	cur, err := m.getGuest(g.GuestID)
	if err != nil || !m.restSaved(cur) {
		return false, nil
	}
	return true, m.d.LVM.Snapshot(ctx, vol, lv)
}
