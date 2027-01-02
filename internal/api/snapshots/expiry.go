// Package snapshots owns snapshot scheduling and retention (05-control-plane-api.md
// §5.8, docs/features/snapshots.md, DECISIONS I-2590, I-3047): live off-site
// projects keep up to MaxRecentOffSite (6) snapshots within RecentWindow (24h),
// one newest snapshot per UTC calendar day across days 2..7 (Retention), and
// always their single newest snapshot past 7 days. Local-only owned host
// projects stay at MaxPerProject (2) within Retention; destroyed projects keep
// the last snapshot until expires_at; a snapshot a restore is reading is never
// touched. Blobs are deleted through the BlobStore, then the row gets deleted_at.
package snapshots

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/db"
)

// BlobStore deletes snapshot blobs. Deleting a missing blob is not an
// error.
type BlobStore interface {
	Delete(ctx context.Context, path string) error
}

// HostDeleter deletes a snapshot a host keeps on its own disk: an owned
// host's (DECISIONS I-1372), which no Blob holds (I-1636). The app sends
// hostd's DeleteSnapshot through the host's stream.
type HostDeleter interface {
	DeleteOnHost(ctx context.Context, hostID uuid.UUID, path string) error
}

// BYOStoreDeleter deletes a snapshot or pack blob stored in an account's BYO
// S3-compatible bucket (DECISIONS I-3048). Deleting a missing blob is not an
// error.
type BYOStoreDeleter interface {
	DeleteInStore(ctx context.Context, storeID uuid.UUID, blobPath string) error
}

// ErrHostAway is a HostDeleter's answer for a host with no stream now: the
// row stays for the next run, and this run is not failed for it.
var ErrHostAway = errors.New("host not connected")

// Retention is the live-project age window and the gone_with_host row
// retention window (ENG-439).
const Retention = 7 * 24 * time.Hour

// MaxPerProject is how many non-fork snapshots a live local-only owned host
// project keeps within Retention (DECISIONS I-2590, I-3047). Off-site projects
// use tiered retention (MaxRecentOffSite within RecentWindow, plus one newest
// snapshot per UTC calendar day across days 2..7).
//
// Fork snapshots are not counted: they expire on their own expires_at
// (I-703) and are not a project's regular snapshots.
const MaxPerProject = 2

// RecentWindow is the high-resolution retention window for off-site snapshots
// (DECISIONS I-3047).
const RecentWindow = 24 * time.Hour

// MaxRecentOffSite is how many non-fork snapshots an off-site project keeps
// within RecentWindow (DECISIONS I-3047, amending I-2590).
const MaxRecentOffSite = 6

// localOwnedSnapshotSQL matches snapshots stored on an owned host's local disk
// rather than off-site object storage (DECISIONS I-2590, I-3047, I-3048).
const localOwnedSnapshotSQL = `(h.owner_account_id is not null and s.snapshot_store_id is null)`

// PackGCGrace is the minimum age before an unreferenced content-addressed pack
// (including an orphan row from an aborted upload) is eligible for garbage
// collection (DECISIONS I-3046).
const PackGCGrace = 6 * time.Hour

// Expiry is the job.
type Expiry struct {
	pool *db.Pool
	blob BlobStore
	// Hosts deletes an owned host's snapshots on that host. Nil keeps
	// every such row, failing it, since no Blob holds the file.
	Hosts HostDeleter
	// BYOStores deletes snapshots and packs stored in an account's BYO S3
	// bucket (DECISIONS I-3048), even when the original owned host is offline
	// or lost.
	BYOStores BYOStoreDeleter
	// PackGCGrace overrides the default 6-hour pack GC grace window when > 0.
	PackGCGrace time.Duration
	m           *metrics.M
	log         *slog.Logger
	Now         func() time.Time
}

// New builds the job.
func New(pool *db.Pool, blob BlobStore, m *metrics.M, log *slog.Logger) *Expiry {
	return &Expiry{pool: pool, blob: blob, PackGCGrace: PackGCGrace, m: m, log: log.With("component", "api"), Now: time.Now}
}

// Run executes the job daily until ctx ends. The age gauge has its own
// ticker (RunAgeGauge): refreshed here alone it held a day-old number,
// so SnapshotStale kept firing a day after the snapshots it missed had
// been taken (DECISIONS I-1244).
func (e *Expiry) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		release, ok, err := db.TryLock(ctx, e.pool, db.LockSnapshots)
		if err == nil && ok {
			if _, err := e.Once(ctx); err != nil && ctx.Err() == nil {
				e.log.Error("snapshot expiry", "event", "snapshot_expiry_fail", "err", err.Error())
			}
			release()
		}
		e.UpdateAgeGauge(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunAgeGauge refreshes the age gauge at once and then every `every`
// until ctx ends (I-1244).
func (e *Expiry) RunAgeGauge(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		e.UpdateAgeGauge(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once deletes every expired snapshot and then sweeps unreferenced pack blobs,
// returning the snapshot ids deleted. A blob that cannot be deleted is logged
// and skipped so the rest of the sweep goes on (I-130); the error it returns
// then names the count, so the job still reports the run as failed.
func (e *Expiry) Once(ctx context.Context) ([]uuid.UUID, error) {
	deleted, failed, err := e.Sweep(ctx)
	if err != nil {
		return deleted, err
	}
	_, packFailed, packErr := e.SweepPacks(ctx)
	if packErr != nil {
		return deleted, packErr
	}
	switch {
	case failed > 0 && packFailed > 0:
		return deleted, fmt.Errorf("%d snapshot(s) and %d pack(s) kept: blob delete failed (snapshot_expiry_fail)", failed, packFailed)
	case failed > 0:
		return deleted, fmt.Errorf("%d snapshot(s) kept: blob delete failed (snapshot_expiry_fail)", failed)
	case packFailed > 0:
		return deleted, fmt.Errorf("%d snapshot pack(s) kept: blob delete failed (snapshot_expiry_fail)", packFailed)
	}
	return deleted, nil
}

// expiredWhere selects the rows the retention rule retires (DECISIONS I-2590,
// I-3047): a destroyed project's past expires_at ($1), a live project's older
// than Retention ($2) or past its storage tier cap except its single newest
// non-fork snapshot, and a fork's own snapshot past its expires_at, which is
// never a project's newest (DECISIONS I-703); never one a restore holds
// (restoring_op_id).
//
// Local-only owned host projects keep at most MaxPerProject ($3 = 2) live
// non-fork snapshots within Retention. Off-site projects keep up to
// MaxRecentOffSite ($5 = 6) live non-fork snapshots within RecentWindow
// (s.taken_at >= $4) and one newest non-fork snapshot per UTC calendar day
// for snapshots aged [RecentWindow, Retention].
//
// A snapshot that went with its removed host (gone_with_host, I-1542)
// is a row with nothing behind it: listed so the reader learns what
// happened, then gone a Retention after its project's destroy (or after
// it was taken, for a project still live), where before it stayed in
// `ls --destroyed` and `snapshots list` up to 30 days, and for good on a
// live project (ENG-439).
//
// Callers MUST join `projects p on p.id = s.project_id` and
// `left join hosts h on h.id = coalesce(s.host_id, p.host_id)`.
const expiredWhere = `s.deleted_at is null and s.restoring_op_id is null
	and (
	  (s.gone_with_host is not null and coalesce(p.destroyed_at, s.taken_at) < $2)
	  or (p.destroyed_at is not null and s.expires_at is not null and s.expires_at < $1)
	  or (s.reason = 'fork' and s.expires_at is not null and s.expires_at < $1)
	  or (p.destroyed_at is null
	      and (
	        s.taken_at < $2
	        or (s.reason <> 'fork' and ` + localOwnedSnapshotSQL + ` and (
	              select count(*) from snapshots n
	              where n.project_id = s.project_id and n.deleted_at is null and n.reason <> 'fork'
	                and (n.taken_at, n.created_at, n.id) > (s.taken_at, s.created_at, s.id)
	            ) >= $3)
	        or (s.reason <> 'fork' and not ` + localOwnedSnapshotSQL + ` and s.taken_at >= $4 and (
	              select count(*) from snapshots n
	              where n.project_id = s.project_id and n.deleted_at is null and n.reason <> 'fork'
	                and n.taken_at >= $4
	                and (n.taken_at, n.created_at, n.id) > (s.taken_at, s.created_at, s.id)
	            ) >= $5)
	        or (s.reason <> 'fork' and not ` + localOwnedSnapshotSQL + ` and s.taken_at < $4 and s.taken_at >= $2 and exists (
	              select 1 from snapshots n
	              where n.project_id = s.project_id and n.deleted_at is null and n.reason <> 'fork'
	                and n.taken_at >= $2 and n.taken_at < $4
	                and date_trunc('day', n.taken_at at time zone 'UTC') = date_trunc('day', s.taken_at at time zone 'UTC')
	                and (n.taken_at, n.created_at, n.id) > (s.taken_at, s.created_at, s.id)
	            ))
	      )
	      and s.id <> (select n.id from snapshots n where n.project_id = s.project_id and n.deleted_at is null and n.reason <> 'fork' order by n.taken_at desc, n.created_at desc, n.id desc limit 1))
	)`

// Sweep is one run: the candidates are read once, then each is locked,
// re-checked, deleted from Blob and marked in its own transaction. failed
// counts rows whose blob delete failed; they stay for the next run.
func (e *Expiry) Sweep(ctx context.Context) (deleted []uuid.UUID, failed int, err error) {
	now := e.Now()
	retentionCutoff := now.Add(-Retention)
	recentCutoff := now.Add(-RecentWindow)
	rows, err := e.pool.Query(ctx, `select s.id
		from snapshots s
		join projects p on p.id = s.project_id
		left join hosts h on h.id = coalesce(s.host_id, p.host_id)
		where `+expiredWhere+` order by s.taken_at`,
		now, retentionCutoff, MaxPerProject, recentCutoff, MaxRecentOffSite)
	if err != nil {
		return nil, 0, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		var path string
		var owned *uuid.UUID
		var storeID *uuid.UUID
		err := db.InTx(ctx, e.pool, func(tx db.Tx) error {
			// Still expired, not taken by a restore since the candidate list,
			// and not locked by another replica's sweep. owned is the host
			// that keeps the file when that is an owned host still there
			// (I-1636); storeID is set when the file lives in a BYO S3 bucket
			// (I-3048); gone covers snapshots whose host went away or whose
			// BYO store was already detached by the account owner.
			var gone bool
			err := tx.QueryRow(ctx, `select s.blob_path,
					case when h.owner_account_id is not null and s.snapshot_store_id is null and coalesce(s.storage_backend, '') <> '`+BackendBYOS3+`' and s.gone_with_host is null then h.id end,
					(s.gone_with_host is not null or (s.snapshot_store_id is null and coalesce(s.storage_backend, '') = '`+BackendBYOS3+`')),
					s.snapshot_store_id
				from snapshots s
				join projects p on p.id = s.project_id
				left join hosts h on h.id = coalesce(s.host_id, p.host_id)
				where s.id = $6 and `+expiredWhere+` for update of s skip locked`,
				now, retentionCutoff, MaxPerProject, recentCutoff, MaxRecentOffSite, id).Scan(&path, &owned, &gone, &storeID)
			if err != nil {
				if db.IsNoRows(err) {
					return errSkip
				}
				return err
			}
			switch {
			case storeID != nil && e.BYOStores == nil:
				return fmt.Errorf("delete byo blob: no byo store deleter")
			case storeID != nil:
				if err := e.BYOStores.DeleteInStore(ctx, *storeID, path); err != nil {
					return fmt.Errorf("delete byo blob: %w", err)
				}
			case gone:
				// Its file went with the host's disk or its BYO store was detached.
			case owned != nil && e.Hosts == nil:
				return fmt.Errorf("delete on host: no host sender")
			case owned != nil:
				if err := e.Hosts.DeleteOnHost(ctx, *owned, path); err != nil {
					if errors.Is(err, ErrHostAway) {
						return errAway
					}
					return fmt.Errorf("delete on host: %w", err)
				}
			default:
				if err := e.blob.Delete(ctx, path); err != nil {
					return fmt.Errorf("delete blob: %w", err)
				}
			}
			_, err = tx.Exec(ctx, "update snapshots set deleted_at = $2 where id = $1", id, now)
			return err
		})
		switch {
		case errors.Is(err, errSkip):
			continue
		case errors.Is(err, errAway):
			// The host is asleep or offline: next run.
			e.log.Info("snapshot expiry waits for its host", "event", "snapshot_expired", "snapshot_id", id.String(), "reason", "host_away")
			continue
		case err != nil:
			failed++
			// The reason is bounded on purpose: the error text carries a
			// path and a provider message, which is not a metric label
			// (I-800).
			reason := "db"
			if strings.Contains(err.Error(), "delete blob") || strings.Contains(err.Error(), "delete byo blob") || strings.Contains(err.Error(), "delete on host") {
				reason = "blob"
			}
			if e.m != nil {
				e.m.SnapshotExpiryFailTotal.WithLabelValues(reason).Inc()
			}
			e.log.Error("snapshot not expired", "event", "snapshot_expiry_fail", "snapshot_id", id.String(), "err", err.Error())
			continue
		}
		deleted = append(deleted, id)
		e.log.Info("snapshot expired", "event", "snapshot_expired", "snapshot_id", id.String())
	}
	return deleted, failed, nil
}

const unreferencedPackWhere = `p.deleted_at is null
	and p.created_at < $1
	and not exists (
		select 1
		from snapshot_pack_refs r
		join snapshots s on s.id = r.snapshot_id
		where r.pack_id = p.id
		  and (s.deleted_at is null or s.restoring_op_id is not null)
	)`

// SweepPacks deletes content-addressed pack blobs that are past PackGCGrace
// and have no live or restoring snapshot references (DECISIONS I-3046). Each
// candidate is locked with FOR UPDATE OF p SKIP LOCKED and re-verified before
// its blob is deleted and deleted_at is set.
func (e *Expiry) SweepPacks(ctx context.Context) (deleted []uuid.UUID, failed int, err error) {
	now := e.Now()
	grace := e.PackGCGrace
	if grace <= 0 {
		grace = PackGCGrace
	}
	cutoff := now.Add(-grace)
	rows, err := e.pool.Query(ctx, `select p.id from snapshot_packs p where `+unreferencedPackWhere+` order by p.created_at`, cutoff)
	if err != nil {
		return nil, 0, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, id := range ids {
		var path string
		var owned *uuid.UUID
		var storeID *uuid.UUID
		var gone bool
		err := db.InTx(ctx, e.pool, func(tx db.Tx) error {
			err := tx.QueryRow(ctx, `select p.blob_path,
					case
						when p.snapshot_store_id is null
							and coalesce(p.storage_backend, '') <> '`+BackendBYOS3+`'
							and h.owner_account_id is not null
							and h.state not in ('retired', 'lost')
							and not exists (
								select 1 from snapshot_pack_refs r
								join snapshots s on s.id = r.snapshot_id
								where r.pack_id = p.id and s.gone_with_host is not null
							)
						then h.id
					end,
					((p.snapshot_store_id is null and coalesce(p.storage_backend, '') = '`+BackendBYOS3+`')
						or (p.snapshot_store_id is null and h.owner_account_id is not null and (
							h.state in ('retired', 'lost')
							or exists (
								select 1 from snapshot_pack_refs r
								join snapshots s on s.id = r.snapshot_id
								where r.pack_id = p.id and s.gone_with_host is not null
							)
						))),
					p.snapshot_store_id
				from snapshot_packs p
				join projects pr on pr.id = p.project_id
				left join hosts h on h.id = coalesce(
					(select s.host_id from snapshot_pack_refs r join snapshots s on s.id = r.snapshot_id where r.pack_id = p.id and s.host_id is not null order by s.taken_at desc limit 1),
					pr.host_id
				)
				where p.id = $2 and `+unreferencedPackWhere+`
				for update of p skip locked`, cutoff, id).Scan(&path, &owned, &gone, &storeID)
			if err != nil {
				if db.IsNoRows(err) {
					return errSkip
				}
				return err
			}
			switch {
			case storeID != nil && e.BYOStores == nil:
				return fmt.Errorf("delete byo blob: no byo store deleter")
			case storeID != nil:
				if err := e.BYOStores.DeleteInStore(ctx, *storeID, path); err != nil {
					return fmt.Errorf("delete byo blob: %w", err)
				}
			case gone:
				// Its file went with the removed/lost owned host's disk or its BYO store was detached.
			case owned != nil && e.Hosts == nil:
				return fmt.Errorf("delete on host: no host sender")
			case owned != nil:
				if err := e.Hosts.DeleteOnHost(ctx, *owned, path); err != nil {
					if errors.Is(err, ErrHostAway) {
						return errAway
					}
					return fmt.Errorf("delete on host: %w", err)
				}
			default:
				if err := e.blob.Delete(ctx, path); err != nil {
					return fmt.Errorf("delete blob: %w", err)
				}
			}
			_, err = tx.Exec(ctx, "update snapshot_packs set deleted_at = $2 where id = $1", id, now)
			return err
		})
		switch {
		case errors.Is(err, errSkip):
			continue
		case errors.Is(err, errAway):
			e.log.Info("snapshot pack gc waits for its host", "event", "snapshot_pack_gc", "pack_id", id.String(), "reason", "host_away")
			continue
		case err != nil:
			failed++
			reason := "db"
			if strings.Contains(err.Error(), "delete blob") || strings.Contains(err.Error(), "delete byo blob") || strings.Contains(err.Error(), "delete on host") {
				reason = "blob"
			}
			if e.m != nil {
				e.m.SnapshotExpiryFailTotal.WithLabelValues(reason).Inc()
			}
			e.log.Error("snapshot pack not deleted", "event", "snapshot_pack_gc_fail", "pack_id", id.String(), "err", err.Error())
			continue
		}
		deleted = append(deleted, id)
		e.log.Info("snapshot pack deleted", "event", "snapshot_pack_gc", "pack_id", id.String())
	}
	return deleted, failed, nil
}

var (
	errSkip = errors.New("snapshot no longer expired")
	errAway = errors.New("snapshot's host away")
)

// UpdateAgeGauge sets repose_api_snapshot_age_seconds, the SnapshotStale
// input: over running projects, the longest time since the later of the
// project's newest snapshot and its last start. A stop takes a snapshot,
// so a project that sat stopped for four days and started an hour ago
// has an hour of unsnapshotted work, not four days; measured from the
// snapshot alone, two such projects kept SnapshotStale firing from
// 2026-11-07 with nothing wrong (DECISIONS I-1244). A running project
// with no snapshot at all counts from its start, where before it was
// not counted.
func (e *Expiry) UpdateAgeGauge(ctx context.Context) {
	var oldest *time.Time
	err := e.pool.QueryRow(ctx, `select min(greatest(newest, p.started_at, p.last_snapshot_check_at)) from (select p.started_at, p.last_snapshot_check_at,
		(select max(taken_at) from snapshots s where s.project_id = p.id and s.deleted_at is null) as newest
		from projects p where p.state = 'running' and p.destroyed_at is null) p`).Scan(&oldest)
	if err != nil || oldest == nil {
		e.m.SnapshotAgeSeconds.Set(0)
		return
	}
	e.m.SnapshotAgeSeconds.Set(e.Now().Sub(*oldest).Seconds())
}

// AzureBlob deletes from and mints short-lived User Delegation SAS read URLs
// for the repose-snapshots container.
type AzureBlob struct {
	client     *azblob.Client
	container  string
	presignTTL time.Duration
	now        func() time.Time

	udkMu     sync.Mutex
	udk       *service.UserDelegationCredential
	udkExpiry time.Time
}

// NewAzureBlob connects with the environment's identity; accountURL is
// https://<account>.blob.core.windows.net.
func NewAzureBlob(accountURL, container string, cred azcore.TokenCredential) (*AzureBlob, error) {
	if _, err := url.Parse(accountURL); err != nil || !strings.HasPrefix(accountURL, "https://") {
		return nil, fmt.Errorf("blob account url %q", accountURL)
	}
	if cred == nil {
		c, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("azure credential: %w", err)
		}
		cred = c
	}
	client, err := azblob.NewClient(accountURL, cred, nil)
	if err != nil {
		return nil, err
	}
	return newAzureBlobWithClient(client, container), nil
}

func newAzureBlobWithClient(client *azblob.Client, container string) *AzureBlob {
	if container == "" {
		container = "repose-snapshots"
	}
	return &AzureBlob{
		client:     client,
		container:  container,
		presignTTL: DefaultPresignTTL,
		now:        time.Now,
	}
}

// Delete implements BlobStore.
func (a *AzureBlob) Delete(ctx context.Context, path string) error {
	_, err := a.client.DeleteBlob(ctx, a.container, path, nil)
	if err != nil && bloberror.HasCode(err, bloberror.BlobNotFound) {
		return nil
	}
	return err
}

// Stat checks whether path exists in the Azure container and returns its size
// and ETag. Implements FallbackBlob.
func (a *AzureBlob) Stat(ctx context.Context, path string) (BlobStat, error) {
	bc := a.client.ServiceClient().NewContainerClient(a.container).NewBlobClient(path)
	props, err := bc.GetProperties(ctx, &blob.GetPropertiesOptions{})
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return BlobStat{}, nil
		}
		var re *azcore.ResponseError
		if errors.As(err, &re) && re.StatusCode == 404 {
			return BlobStat{}, nil
		}
		return BlobStat{}, fmt.Errorf("azure blob stat: %w", err)
	}
	if props.ContentLength == nil || props.ETag == nil {
		return BlobStat{}, errors.New("azure blob stat: missing length or ETag")
	}
	return BlobStat{
		Exists:    true,
		SizeBytes: *props.ContentLength,
		Version:   string(*props.ETag),
		Backend:   BackendAzure,
	}, nil
}

const (
	azureUDKLifetime = 2 * time.Hour
	azureUDKRenewAt  = 30 * time.Minute
)

func (a *AzureBlob) userDelegationCredential(ctx context.Context) (*service.UserDelegationCredential, error) {
	a.udkMu.Lock()
	defer a.udkMu.Unlock()

	now := a.now().UTC()
	if a.udk != nil && now.Add(azureUDKRenewAt).Before(a.udkExpiry) {
		return a.udk, nil
	}
	start := now.Add(-5 * time.Minute).Format(sas.TimeFormat)
	expiryTime := now.Add(azureUDKLifetime)
	expiry := expiryTime.Format(sas.TimeFormat)
	udk, err := a.client.ServiceClient().GetUserDelegationCredential(ctx, service.KeyInfo{
		Start:  &start,
		Expiry: &expiry,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("azure user delegation key (requires storage-account Storage Blob Delegator role): %w", err)
	}
	a.udk = udk
	a.udkExpiry = expiryTime
	return udk, nil
}

// PresignDownload mints a short-lived (15-minute), read-only, single-blob
// Azure User Delegation SAS URL (BF-3). Implements FallbackBlob.
func (a *AzureBlob) PresignDownload(ctx context.Context, path string) (string, int64, string, error) {
	udk, err := a.userDelegationCredential(ctx)
	if err != nil {
		return "", 0, "", err
	}
	now := a.now().UTC()
	ttl := a.presignTTL
	if ttl <= 0 {
		ttl = DefaultPresignTTL
	}
	expiry := now.Add(ttl)
	perms := sas.BlobPermissions{Read: true}
	qp, err := sas.BlobSignatureValues{
		Protocol:      sas.ProtocolHTTPS,
		StartTime:     now.Add(-time.Minute),
		ExpiryTime:    expiry,
		Permissions:   perms.String(),
		ContainerName: a.container,
		BlobName:      path,
	}.SignWithUserDelegation(udk)
	if err != nil {
		return "", 0, "", fmt.Errorf("azure sign user delegation sas: %w", err)
	}
	bc := a.client.ServiceClient().NewContainerClient(a.container).NewBlobClient(path)
	return bc.URL() + "?" + qp.Encode(), expiry.Unix(), BackendAzure, nil
}
