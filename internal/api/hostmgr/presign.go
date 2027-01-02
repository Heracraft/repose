package hostmgr

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// snapshotBlobPathRE accepts both legacy 2-segment (<project_id>/<ts>.img.zst)
// and 3-segment (<user_id>/<project_id>/<ts>.img.zst) snapshot paths (BF-5,
// DECISIONS I-2592, I-2597).
var snapshotBlobPathRE = regexp.MustCompile(`^([0-9a-f-]+/)?[0-9a-f-]+/[0-9TZ.-]+\.img\.zst$`)

// snapshotPackPathRE accepts content-addressed incremental snapshot pack paths:
// 3-segment (<project_id>/packs/<pack_id>.pack) and 4-segment
// (<user_id>/<project_id>/packs/<pack_id>.pack) (DECISIONS I-3046).
var snapshotPackPathRE = regexp.MustCompile(`^([0-9a-f-]+/)?[0-9a-f-]+/packs/[0-9a-f-]+\.pack$`)

var (
	// presignUploadTTL bounds how long an uncompleted multipart upload_id
	// binding stays in memory (matching the 1-day S3 abort-multipart rule).
	presignUploadTTL = 24 * time.Hour
	// presignUploadMaxEntries caps concurrent in-flight upload bindings so an
	// abusive or faulty host cannot grow memory unboundedly.
	presignUploadMaxEntries = 4096
	// presignNow is overridable in tests for deterministic TTL eviction tests.
	presignNow = time.Now
)

type presignUploadBinding struct {
	hostID    uuid.UUID
	blobPath  string
	storeID   *uuid.UUID // non-nil for owned-host BYO S3 uploads; nil for fleet uploads
	createdAt time.Time
}

// ParseSnapshotBlobPath validates a snapshot blob or pack path per BF-5 and
// extracts its project UUID and optional user UUID. Callers that need to
// distinguish snapshot manifests from pack blobs should call
// ParseSnapshotObjectPath.
func ParseSnapshotBlobPath(blobPath string) (projectID uuid.UUID, userID *uuid.UUID, err error) {
	pid, uid, _, err := ParseSnapshotObjectPath(blobPath)
	return pid, uid, err
}

// ParseSnapshotObjectPath validates a snapshot manifest/image path or
// content-addressed pack path per BF-5 / I-3046 and extracts its project UUID,
// optional user UUID, and whether the object is a pack blob.
func ParseSnapshotObjectPath(blobPath string) (projectID uuid.UUID, userID *uuid.UUID, isPack bool, err error) {
	if blobPath == "" || strings.HasPrefix(blobPath, "/") || strings.Contains(blobPath, "..") {
		return uuid.Nil, nil, false, errors.New("malformed snapshot blob path")
	}
	parts := strings.Split(blobPath, "/")
	switch {
	case snapshotBlobPathRE.MatchString(blobPath):
		if len(parts) != 2 && len(parts) != 3 {
			return uuid.Nil, nil, false, errors.New("invalid snapshot blob path segments")
		}
		pid, err := uuid.Parse(parts[len(parts)-2])
		if err != nil {
			return uuid.Nil, nil, false, errors.New("invalid project_id in snapshot blob path")
		}
		if len(parts) == 3 {
			uid, err := uuid.Parse(parts[0])
			if err != nil {
				return uuid.Nil, nil, false, errors.New("invalid user_id in snapshot blob path")
			}
			userID = &uid
		}
		return pid, userID, false, nil

	case snapshotPackPathRE.MatchString(blobPath):
		if len(parts) != 3 && len(parts) != 4 {
			return uuid.Nil, nil, false, errors.New("invalid snapshot pack path segments")
		}
		pid, err := uuid.Parse(parts[len(parts)-3])
		if err != nil {
			return uuid.Nil, nil, false, errors.New("invalid project_id in snapshot pack path")
		}
		if len(parts) == 4 {
			uid, err := uuid.Parse(parts[0])
			if err != nil {
				return uuid.Nil, nil, false, errors.New("invalid user_id in snapshot pack path")
			}
			userID = &uid
		}
		return pid, userID, true, nil

	default:
		return uuid.Nil, nil, false, errors.New("invalid snapshot blob path format")
	}
}

// PresignSnapshot implements HostService.PresignSnapshot (DECISIONS I-2592,
// I-2597, I-3048): fleet hosts upload, stat, and download guest snapshots via
// repose's fleet store, while owned hosts with a configured BYO S3 store
// presign strictly against their account's own bucket and never touch the
// fleet store.
func (s *Server) PresignSnapshot(ctx context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	h, _, err := s.authHost(ctx, "presign_snapshot")
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request required")
	}
	if h.OwnerAccountID != nil {
		return s.presignOwnedSnapshot(ctx, h, req)
	}
	if s.snapshotPresigner == nil {
		return nil, status.Error(codes.Unimplemented, "presigned snapshots not configured")
	}
	projectID, userID, isPack, err := ParseSnapshotObjectPath(req.BlobPath)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	switch req.Op {
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT:
		ok, err := s.hostAuthorizedForUpload(ctx, h.ID, projectID, userID)
		if err != nil {
			s.log.Error("presign upload auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !ok {
			s.log.Warn("presign upload denied", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_init")
			return nil, status.Error(codes.PermissionDenied, "host not authorized to upload snapshot for project")
		}
		now := presignNow()
		if active := s.sweepPresignUploads(now); active >= presignUploadMaxEntries {
			s.log.Warn("presign upload map at capacity", "event", "presign_snapshot", "host_id", h.ID.String(), "active", active)
			return nil, status.Error(codes.ResourceExhausted, "too many active snapshot uploads")
		}
		if isPack {
			// Record an orphan-tracking row before minting upload URLs so
			// aborted or failed pack uploads are guaranteed to be swept by
			// SweepPacks after PackGCGrace (DECISIONS I-3046).
			if _, err := s.pool.Exec(ctx, `insert into snapshot_packs (project_id, blob_path, bytes, sha256)
				values ($1, $2, 0, '')
				on conflict (blob_path) do nothing`, projectID, req.BlobPath); err != nil {
				s.log.Error("presign pack tracking insert failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
				return nil, status.Error(codes.Internal, "pack tracking failed")
			}
		}
		resp, err := s.snapshotPresigner.Presign(ctx, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_init", err)
		}
		if resp.GetUploadId() != "" {
			s.PresignUploads().Store(resp.UploadId, presignUploadBinding{
				hostID:    h.ID,
				blobPath:  req.BlobPath,
				createdAt: now,
			})
		}
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS:
		if req.UploadId == "" {
			return nil, status.Error(codes.InvalidArgument, "upload_id required")
		}
		if req.StartPart < 1 || req.StartPart > snapshots.MaxS3PartNumber || req.PartCount < 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid part range")
		}
		b, ok := s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath)
		if !ok || b.storeID != nil {
			s.log.Warn("presign upload_id binding mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_parts")
			return nil, status.Error(codes.PermissionDenied, "upload_id is not bound to this host and blob path")
		}
		resp, err := s.snapshotPresigner.Presign(ctx, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_parts", err)
		}
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE:
		if req.UploadId == "" {
			return nil, status.Error(codes.InvalidArgument, "upload_id required")
		}
		if len(req.Parts) == 0 {
			return nil, status.Error(codes.InvalidArgument, "completed parts required")
		}
		b, ok := s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath)
		if !ok || b.storeID != nil {
			s.log.Warn("presign upload_id binding mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_complete")
			return nil, status.Error(codes.PermissionDenied, "upload_id is not bound to this host and blob path")
		}
		resp, err := s.snapshotPresigner.Presign(ctx, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_complete", err)
		}
		s.PresignUploads().Delete(req.UploadId)
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT:
		if req.UploadId == "" {
			return nil, status.Error(codes.InvalidArgument, "upload_id required")
		}
		b, ok := s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath)
		if !ok || b.storeID != nil {
			s.log.Warn("presign upload_id binding mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_abort")
			return nil, status.Error(codes.PermissionDenied, "upload_id is not bound to this host and blob path")
		}
		resp, err := s.snapshotPresigner.Presign(ctx, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_abort", err)
		}
		s.PresignUploads().Delete(req.UploadId)
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_STAT:
		ok, err := s.hostAuthorizedForUpload(ctx, h.ID, projectID, userID)
		if err != nil {
			s.log.Error("presign stat upload auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !ok {
			if isPack {
				ok, err = s.hostAuthorizedForPackDownload(ctx, h.ID, req.BlobPath)
			} else {
				ok, err = s.hostAuthorizedForDownload(ctx, h.ID, req.BlobPath)
			}
			if err != nil {
				s.log.Error("presign stat download auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
				return nil, status.Error(codes.Internal, "authorization check failed")
			}
		}
		if !ok {
			s.log.Warn("presign stat denied", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "stat")
			return nil, status.Error(codes.PermissionDenied, "host not authorized to stat snapshot")
		}
		resp, err := s.snapshotPresigner.Presign(ctx, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "stat", err)
		}
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_DOWNLOAD:
		if req.Backend != "" && req.Backend != snapshots.BackendS3 && req.Backend != snapshots.BackendAzure {
			return nil, status.Error(codes.InvalidArgument, "backend must be empty, s3, or azure")
		}
		var ok bool
		if isPack {
			ok, err = s.hostAuthorizedForPackDownload(ctx, h.ID, req.BlobPath)
		} else {
			ok, err = s.hostAuthorizedForDownload(ctx, h.ID, req.BlobPath)
		}
		if err != nil {
			s.log.Error("presign download auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !ok {
			s.log.Warn("presign download denied", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "download")
			return nil, status.Error(codes.PermissionDenied, "host not authorized to download snapshot")
		}
		resp, err := s.snapshotPresigner.Presign(ctx, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "download", err)
		}
		return resp, nil

	default:
		return nil, status.Error(codes.InvalidArgument, "unsupported presign snapshot op")
	}
}

// presignOwnedSnapshot serves PresignSnapshot exclusively against the owning
// account's BYO S3 store (DECISIONS I-3048). Owned hosts NEVER touch
// s.snapshotPresigner (repose's fleet bucket).
func (s *Server) presignOwnedSnapshot(ctx context.Context, h *store.Host, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	if s.byoPresigner == nil {
		s.log.Warn("presign refused for owned host without byo presigner", "event", "presign_snapshot", "host_id", h.ID.String())
		return nil, status.Error(codes.PermissionDenied, "owned hosts do not use fleet snapshot storage")
	}
	projectID, userID, isPack, err := ParseSnapshotObjectPath(req.BlobPath)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	ownerID := *h.OwnerAccountID

	switch req.Op {
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT:
		if h.SnapshotStoreID == nil {
			s.log.Warn("presign upload refused: owned host has no remote store", "event", "presign_snapshot", "host_id", h.ID.String())
			return nil, status.Error(codes.PermissionDenied, "owned host has no remote snapshot store configured")
		}
		storeID := *h.SnapshotStoreID
		storeOK, err := s.verifyOwnedStore(ctx, storeID, ownerID)
		if err != nil {
			s.log.Error("presign byo store check failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !storeOK {
			s.log.Warn("presign byo store tenant mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_init")
			return nil, status.Error(codes.PermissionDenied, "remote snapshot store does not belong to host owner")
		}
		ok, err := s.ownedHostAuthorizedForUpload(ctx, h.ID, ownerID, projectID, userID)
		if err != nil {
			s.log.Error("presign owned upload auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !ok {
			s.log.Warn("presign owned upload denied", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_init")
			return nil, status.Error(codes.PermissionDenied, "host not authorized to upload snapshot for project")
		}
		now := presignNow()
		if active := s.sweepPresignUploads(now); active >= presignUploadMaxEntries {
			s.log.Warn("presign upload map at capacity", "event", "presign_snapshot", "host_id", h.ID.String(), "active", active)
			return nil, status.Error(codes.ResourceExhausted, "too many active snapshot uploads")
		}
		if isPack {
			if _, err := s.pool.Exec(ctx, `insert into snapshot_packs (project_id, blob_path, bytes, sha256, snapshot_store_id, storage_backend)
				values ($1, $2, 0, '', $3, $4)
				on conflict (blob_path) do nothing`, projectID, req.BlobPath, storeID, snapshots.BackendBYOS3); err != nil {
				s.log.Error("presign byo pack tracking insert failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
				return nil, status.Error(codes.Internal, "pack tracking failed")
			}
		}
		resp, err := s.byoPresigner.PresignForStore(ctx, storeID, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_init", err)
		}
		if resp.GetUploadId() != "" {
			boundStore := storeID
			s.PresignUploads().Store(resp.UploadId, presignUploadBinding{
				hostID:    h.ID,
				blobPath:  req.BlobPath,
				storeID:   &boundStore,
				createdAt: now,
			})
		}
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS:
		if req.UploadId == "" {
			return nil, status.Error(codes.InvalidArgument, "upload_id required")
		}
		if req.StartPart < 1 || req.StartPart > snapshots.MaxS3PartNumber || req.PartCount < 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid part range")
		}
		b, ok := s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath)
		if !ok || b.storeID == nil {
			s.log.Warn("presign upload_id binding mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_parts")
			return nil, status.Error(codes.PermissionDenied, "upload_id is not bound to this host and blob path")
		}
		storeOK, err := s.verifyOwnedStore(ctx, *b.storeID, ownerID)
		if err != nil {
			s.log.Error("presign byo store check failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !storeOK {
			return nil, status.Error(codes.PermissionDenied, "remote snapshot store no longer available for host owner")
		}
		resp, err := s.byoPresigner.PresignForStore(ctx, *b.storeID, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_parts", err)
		}
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE:
		if req.UploadId == "" {
			return nil, status.Error(codes.InvalidArgument, "upload_id required")
		}
		if len(req.Parts) == 0 {
			return nil, status.Error(codes.InvalidArgument, "completed parts required")
		}
		b, ok := s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath)
		if !ok || b.storeID == nil {
			s.log.Warn("presign upload_id binding mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_complete")
			return nil, status.Error(codes.PermissionDenied, "upload_id is not bound to this host and blob path")
		}
		storeOK, err := s.verifyOwnedStore(ctx, *b.storeID, ownerID)
		if err != nil {
			s.log.Error("presign byo store check failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !storeOK {
			return nil, status.Error(codes.PermissionDenied, "remote snapshot store no longer available for host owner")
		}
		resp, err := s.byoPresigner.PresignForStore(ctx, *b.storeID, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_complete", err)
		}
		s.PresignUploads().Delete(req.UploadId)
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT:
		if req.UploadId == "" {
			return nil, status.Error(codes.InvalidArgument, "upload_id required")
		}
		b, ok := s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath)
		if !ok || b.storeID == nil {
			s.log.Warn("presign upload_id binding mismatch", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "upload_abort")
			return nil, status.Error(codes.PermissionDenied, "upload_id is not bound to this host and blob path")
		}
		storeOK, err := s.verifyOwnedStore(ctx, *b.storeID, ownerID)
		if err != nil {
			s.log.Error("presign byo store check failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !storeOK {
			return nil, status.Error(codes.PermissionDenied, "remote snapshot store no longer available for host owner")
		}
		resp, err := s.byoPresigner.PresignForStore(ctx, *b.storeID, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "upload_abort", err)
		}
		s.PresignUploads().Delete(req.UploadId)
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_STAT:
		var storeID uuid.UUID
		if h.SnapshotStoreID != nil {
			ok, err := s.ownedHostAuthorizedForUpload(ctx, h.ID, ownerID, projectID, userID)
			if err != nil {
				s.log.Error("presign owned stat upload auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
				return nil, status.Error(codes.Internal, "authorization check failed")
			}
			if ok {
				storeOK, err := s.verifyOwnedStore(ctx, *h.SnapshotStoreID, ownerID)
				if err != nil {
					s.log.Error("presign byo store check failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
					return nil, status.Error(codes.Internal, "authorization check failed")
				}
				if storeOK {
					storeID = *h.SnapshotStoreID
				}
			}
		}
		if storeID == uuid.Nil {
			var ok bool
			storeID, ok, err = s.ownedHostDownloadStore(ctx, h.ID, ownerID, req.BlobPath, isPack)
			if err != nil {
				s.log.Error("presign owned stat download auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
				return nil, status.Error(codes.Internal, "authorization check failed")
			}
			if !ok {
				s.log.Warn("presign owned stat denied", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "stat")
				return nil, status.Error(codes.PermissionDenied, "host not authorized to stat snapshot")
			}
		}
		resp, err := s.byoPresigner.PresignForStore(ctx, storeID, req)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "stat", err)
		}
		return resp, nil

	case hostdv1.PresignSnapshotRequest_OP_DOWNLOAD:
		if req.Backend != "" && req.Backend != snapshots.BackendS3 && req.Backend != snapshots.BackendBYOS3 {
			return nil, status.Error(codes.InvalidArgument, "backend must be empty or s3")
		}
		storeID, ok, err := s.ownedHostDownloadStore(ctx, h.ID, ownerID, req.BlobPath, isPack)
		if err != nil {
			s.log.Error("presign owned download auth query failed", "event", "presign_snapshot", "host_id", h.ID.String(), "err", err.Error())
			return nil, status.Error(codes.Internal, "authorization check failed")
		}
		if !ok {
			s.log.Warn("presign owned download denied", "event", "presign_snapshot", "host_id", h.ID.String(), "op", "download")
			return nil, status.Error(codes.PermissionDenied, "host not authorized to download snapshot")
		}
		callReq := req
		if req.Backend == snapshots.BackendBYOS3 {
			callReq = &hostdv1.PresignSnapshotRequest{
				Op:       req.Op,
				BlobPath: req.BlobPath,
			}
		}
		resp, err := s.byoPresigner.PresignForStore(ctx, storeID, callReq)
		if err != nil {
			return nil, s.mapPresignErr(h.ID, "download", err)
		}
		return resp, nil

	default:
		return nil, status.Error(codes.InvalidArgument, "unsupported presign snapshot op")
	}
}

func (s *Server) verifyOwnedStore(ctx context.Context, storeID, ownerID uuid.UUID) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists (
		select 1 from snapshot_stores where id = $1 and account_id = $2
	)`, storeID, ownerID).Scan(&ok)
	return ok, err
}

func (s *Server) ownedHostAuthorizedForUpload(ctx context.Context, hostID, ownerID, projectID uuid.UUID, userID *uuid.UUID) (bool, error) {
	if userID != nil && *userID != ownerID {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists (
		select 1 from projects p
		where p.id = $1
		  and p.user_id = $3
		  and p.destroyed_at is null
		  and (
		    p.host_id = $2
		    or exists (
		      select 1 from ops o
		      where o.project_id = p.id
		        and o.host_id = $2
		        and o.state in ('pending', 'running')
		    )
		  )
	)`, projectID, hostID, ownerID).Scan(&ok)
	return ok, err
}

func (s *Server) ownedHostDownloadStore(ctx context.Context, hostID, ownerID uuid.UUID, blobPath string, isPack bool) (uuid.UUID, bool, error) {
	var storeID uuid.UUID
	var err error
	if isPack {
		err = s.pool.QueryRow(ctx, `select coalesce(pk.snapshot_store_id, s.snapshot_store_id)
			from snapshot_packs pk
			join snapshot_pack_refs r on r.pack_id = pk.id
			join snapshots s on s.id = r.snapshot_id
			join projects p on p.id = s.project_id
			join snapshot_stores st on st.id = coalesce(pk.snapshot_store_id, s.snapshot_store_id)
			left join ops o on o.id = s.restoring_op_id
			where pk.blob_path = $1
			  and pk.deleted_at is null
			  and (s.deleted_at is null or s.restoring_op_id is not null)
			  and st.account_id = $3
			  and p.user_id = $3
			  and (
			    (s.deleted_at is null and p.host_id = $2)
			    or (o.id is not null and o.state in ('pending', 'running') and o.host_id = $2)
			  )
			limit 1`, blobPath, hostID, ownerID).Scan(&storeID)
	} else {
		err = s.pool.QueryRow(ctx, `select s.snapshot_store_id
			from snapshots s
			join projects p on p.id = s.project_id
			join snapshot_stores st on st.id = s.snapshot_store_id
			left join ops o on o.id = s.restoring_op_id
			where s.blob_path = $1
			  and s.deleted_at is null
			  and s.snapshot_store_id is not null
			  and st.account_id = $3
			  and p.user_id = $3
			  and (
			    p.host_id = $2
			    or (o.id is not null and o.state in ('pending', 'running') and o.host_id = $2)
			  )
			limit 1`, blobPath, hostID, ownerID).Scan(&storeID)
	}
	if err != nil {
		if db.IsNoRows(err) {
			return uuid.Nil, false, nil
		}
		return uuid.Nil, false, err
	}
	return storeID, true, nil
}

func (s *Server) hostAuthorizedForUpload(ctx context.Context, hostID, projectID uuid.UUID, userID *uuid.UUID) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists (
		select 1 from projects p
		where p.id = $1
		  and p.destroyed_at is null
		  and ($3::uuid is null or p.user_id = $3)
		  and (
		    p.host_id = $2
		    or exists (
		      select 1 from ops o
		      where o.project_id = p.id
		        and o.host_id = $2
		        and o.state in ('pending', 'running')
		    )
		  )
	)`, projectID, hostID, userID).Scan(&ok)
	return ok, err
}

func (s *Server) hostAuthorizedForDownload(ctx context.Context, hostID uuid.UUID, blobPath string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists (
		select 1 from snapshots s
		join projects p on p.id = s.project_id
		left join ops o on o.id = s.restoring_op_id
		where s.blob_path = $1
		  and s.deleted_at is null
		  and (
		    p.host_id = $2
		    or (o.id is not null and o.state in ('pending', 'running') and o.host_id = $2)
		  )
	)`, blobPath, hostID).Scan(&ok)
	return ok, err
}

func (s *Server) hostAuthorizedForPackDownload(ctx context.Context, hostID uuid.UUID, blobPath string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists (
		select 1
		from snapshot_packs pk
		join snapshot_pack_refs r on r.pack_id = pk.id
		join snapshots s on s.id = r.snapshot_id
		join projects p on p.id = s.project_id
		left join ops o on o.id = s.restoring_op_id
		where pk.blob_path = $1
		  and pk.deleted_at is null
		  and (s.deleted_at is null or s.restoring_op_id is not null)
		  and (
		    (s.deleted_at is null and p.host_id = $2)
		    or (o.id is not null and o.state in ('pending', 'running') and o.host_id = $2)
		  )
	)`, blobPath, hostID).Scan(&ok)
	return ok, err
}

func (s *Server) verifyUploadBinding(uploadID string, hostID uuid.UUID, blobPath string) (presignUploadBinding, bool) {
	v, ok := s.PresignUploads().Load(uploadID)
	if !ok {
		return presignUploadBinding{}, false
	}
	b, ok := v.(presignUploadBinding)
	if !ok {
		return presignUploadBinding{}, false
	}
	if presignNow().Sub(b.createdAt) > presignUploadTTL {
		s.PresignUploads().Delete(uploadID)
		return presignUploadBinding{}, false
	}
	if b.hostID != hostID || b.blobPath != blobPath {
		return presignUploadBinding{}, false
	}
	return b, true
}

func (s *Server) sweepPresignUploads(now time.Time) int {
	active := 0
	s.PresignUploads().Range(func(k, v any) bool {
		b, ok := v.(presignUploadBinding)
		if !ok || now.Sub(b.createdAt) > presignUploadTTL {
			s.PresignUploads().Delete(k)
			return true
		}
		active++
		return true
	})
	return active
}

func (s *Server) mapPresignErr(hostID uuid.UUID, op string, err error) error {
	switch {
	case errors.Is(err, snapshots.ErrInvalidRequest):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, snapshots.ErrBlobNotFound):
		return status.Error(codes.NotFound, "snapshot blob not found")
	case errors.Is(err, snapshots.ErrBackendUnavailable):
		return status.Error(codes.FailedPrecondition, err.Error())
	default:
		s.log.Error("presign backend failed", "event", "presign_snapshot", "host_id", hostID.String(), "op", op, "err", err.Error())
		return status.Error(codes.Internal, "snapshot storage operation failed")
	}
}
