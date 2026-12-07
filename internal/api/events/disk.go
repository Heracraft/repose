package events

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// DiskFullReason is the GuestStateChanged reason hostd sends with
// `stopped` for a guest its disk guard stopped on a host the user owns:
// the guest was filling the host's disk pool (grpc-hostd.md, DECISIONS
// I-1992).
const DiskFullReason = "disk_full"

// DiskStoppedKind is the event, and the last_error code, of such a stop.
const DiskStoppedKind = "disk_stopped"

// DiskErrorsKind is the event, and the last_error code, of a machine that
// ran while its host's disk pool was out of space: its writes failed, and
// its disk has likely gone read-only (I-1992). A restart clears it, since
// hostd checks the disk before the boot.
const DiskErrorsKind = "disk_errors"

// HostDiskHighKind is the owner's notice that a host of theirs has used
// most of its disk pool (I-1992): a user notice, naming the host and no
// project, at most once a HostDiskNoticeEvery per host.
const HostDiskHighKind = "host_disk_high"

// HostDiskNoticeEvery is the least time between two host_disk_high
// notices of one host. hostd says pool_high every 10 minutes while the
// pool stays past its mark.
const HostDiskNoticeEvery = 24 * time.Hour

// DiskStoppedNoticeEvery is the least time between two disk_stopped
// events of one project: a machine started again while its host's pool
// is still full is stopped again, and its owner hears it once an hour.
// last_error says it every time.
const DiskStoppedNoticeEvery = time.Hour

// DiskCheckTimedOut is the detail of hostd's disk_errors for a machine
// whose disk check ran out of time at its boot (grpc-hostd.md).
const DiskCheckTimedOut = "disk check timed out"

// DiskStoppedMessage is the sentence after the code. A file deleted in a
// machine frees the pool only once the machine's filesystem trims it
// (daily, or `sudo fstrim -a` now), so the sentence names the trim.
func DiskStoppedMessage(host, slug string) string {
	return "stopped: your host " + host + "'s disk is nearly full and " + slug + " was filling it, so repose stopped " + slug +
		" to keep the others running. `repose start " + slug + "` starts it again; to free the space, delete files in it and run `sudo fstrim -a`"
}

// DiskErrorsMessage is the sentence after the code.
func DiskErrorsMessage(host, slug string) string {
	return "your host " + host + "'s disk filled up while " + slug + " ran, so " + slug +
		"'s disk may be read-only. `repose restart " + slug + "` checks and repairs it"
}

// DiskUncheckedMessage is the sentence after the code for a machine whose
// disk check ran out of time at its start: it runs on a disk that may
// still have errors.
func DiskUncheckedMessage(host, slug string) string {
	return "your host " + host + "'s disk filled up while " + slug + " ran, and repose's check of " + slug +
		"'s disk ran out of time, so " + slug + " started with a disk that may be read-only. `repose restart " + slug + "` checks it again"
}

// hostDiskPrefix starts a host_disk_high summary, and is what finds the
// last one for the same host.
func hostDiskPrefix(host string) string { return "Your host " + host + "'s disk is " }

// HostDiskHighMessage is the host_disk_high text: the host, its pool's
// use, and what repose does next.
// guarded is a host whose hostd runs the disk guard: its disks are thin
// volumes, not a Mac's files.
func HostDiskHighMessage(host string, used, size int64, guarded bool) string {
	pct := 0
	if size > 0 {
		pct = int(used * 100 / size)
	}
	msg := fmt.Sprintf("%s%d%% full: %s of %s used.", hostDiskPrefix(host), pct, gbText(used), gbText(size))
	if guarded {
		msg += " At 90%, repose stops the machine that is filling it."
	}
	return msg
}

// gbText is bytes in GiB with one decimal, called GB as everywhere the
// api names a host's room (ops.gbText).
func gbText(b int64) string {
	return strings.TrimSuffix(strconv.FormatFloat(float64(max(b, 0))/(1<<30), 'f', 1, 64), ".0") + " GB"
}

// ownedHostName is the name of host hostID when an account owns it, ""
// for a host repose runs.
func (i *Ingest) ownedHostName(ctx context.Context, hostID uuid.UUID) (string, error) {
	var host string
	err := i.pool.QueryRow(ctx, "select name from hosts where id = $1 and owner_account_id is not null", hostID).Scan(&host)
	if db.IsNoRows(err) {
		return "", nil
	}
	return host, err
}

// diskStopped records a stop the disk guard made: last_error on the
// stopped project, which the CLI shows as it shows oom_stopped, and a
// disk_stopped event, which notifies. A host of repose's never sends the
// reason; one that did is answered as any stop.
func (i *Ingest) diskStopped(ctx context.Context, hostID uuid.UUID, p *store.Project) error {
	host, err := i.ownedHostName(ctx, hostID)
	if err != nil || host == "" {
		return err
	}
	msg := DiskStoppedMessage(host, p.Slug)
	if _, err := i.pool.Exec(ctx, "update projects set last_error = $2 where id = $1", p.ID, DiskStoppedKind+": "+msg); err != nil {
		return err
	}
	i.log.Warn("guest stopped: host disk pool nearly full", "event", "guest_state", "project_id", p.ID.String(), "host_id", hostID.String(), "reason", DiskFullReason)
	var recent bool
	if err := i.pool.QueryRow(ctx, "select exists (select 1 from events where project_id = $1 and kind = $2 and ts > $3)",
		p.ID, DiskStoppedKind, i.now().Add(-DiskStoppedNoticeEvery)).Scan(&recent); err != nil {
		return err
	}
	if recent {
		return nil
	}
	return i.Platform(ctx, p.ID, DiskStoppedKind, msg)
}

// diskErrors records a machine that ran while its host's pool was out of
// space: last_error on the project while it runs, which `repose ls` and
// `repose status` show, and a disk_errors event, which notifies. hostd
// sends it once per guest per fault (bbolt's DiskFault), and a start
// clears last_error.
func (i *Ingest) diskErrors(ctx context.Context, hostID uuid.UUID, p *store.Project, unchecked bool) error {
	host, err := i.ownedHostName(ctx, hostID)
	if err != nil || host == "" {
		return err
	}
	msg := DiskErrorsMessage(host, p.Slug)
	if unchecked {
		msg = DiskUncheckedMessage(host, p.Slug)
	}
	if _, err := i.pool.Exec(ctx, "update projects set last_error = $2 where id = $1 and state = 'running'", p.ID, DiskErrorsKind+": "+msg); err != nil {
		return err
	}
	i.log.Warn("guest ran while the host's disk pool was full", "event", "guest_disk_fault", "project_id", p.ID.String(), "host_id", hostID.String())
	return i.Platform(ctx, p.ID, DiskErrorsKind, msg)
}

// hostDiskHigh tells the owner of an owned host that its pool is past
// hostd's pool_high mark (70 percent), at most once a
// HostDiskNoticeEvery. The figures are the host's last heartbeat's.
func (i *Ingest) hostDiskHigh(ctx context.Context, hostID uuid.UUID) error {
	return db.InTx(ctx, i.pool, func(tx db.Tx) error {
		var host string
		var owner uuid.UUID
		var size, free int64
		var guarded bool
		err := tx.QueryRow(ctx, `select name, owner_account_id, pool_bytes, pool_free_bytes, provider is distinct from 'mac'
			from hosts where id = $1 and owner_account_id is not null for update`, hostID).Scan(&host, &owner, &size, &free, &guarded)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if size <= 0 {
			return nil
		}
		prefix := hostDiskPrefix(host)
		var recent bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from events where user_id = $1 and project_id is null and kind = $2
			    and left(summary, length($3)) = $3 and ts > $4)`, owner, HostDiskHighKind, prefix, i.now().Add(-HostDiskNoticeEvery)).Scan(&recent); err != nil {
			return err
		}
		if recent {
			return nil
		}
		if _, err := InsertUserNotice(ctx, tx, owner, i.now(), HostDiskHighKind, HostDiskHighMessage(host, size-free, size, guarded)); err != nil {
			return err
		}
		i.m.EventsTotal.WithLabelValues(HostDiskHighKind).Inc()
		i.log.Warn("host disk pool high", "event", "host_disk_high", "host_id", hostID.String(), "pool_bytes", size, "pool_free_bytes", free)
		return nil
	})
}
