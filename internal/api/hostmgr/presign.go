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
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// snapshotBlobPathRE accepts both legacy 2-segment (<project_id>/<ts>.img.zst)
// and 3-segment (<user_id>/<project_id>/<ts>.img.zst) snapshot paths (BF-5,
// DECISIONS I-2592, I-2597).
var snapshotBlobPathRE = regexp.MustCompile(`^([0-9a-f-]+/)?[0-9a-f-]+/[0-9TZ.-]+\.img\.zst$`)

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
	createdAt time.Time
}

// ParseSnapshotBlobPath validates a snapshot blob path per BF-5 and extracts
// its project UUID (second-to-last segment) and optional user UUID (first
// segment in 3-segment paths).
func ParseSnapshotBlobPath(blobPath string) (projectID uuid.UUID, userID *uuid.UUID, err error) {
	if blobPath == "" || strings.HasPrefix(blobPath, "/") || strings.Contains(blobPath, "..") {
		return uuid.Nil, nil, errors.New("malformed snapshot blob path")
	}
	if !snapshotBlobPathRE.MatchString(blobPath) {
		return uuid.Nil, nil, errors.New("invalid snapshot blob path format")
	}
	parts := strings.Split(blobPath, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return uuid.Nil, nil, errors.New("invalid snapshot blob path segments")
	}
	pid, err := uuid.Parse(parts[len(parts)-2])
	if err != nil {
		return uuid.Nil, nil, errors.New("invalid project_id in snapshot blob path")
	}
	if len(parts) == 3 {
		uid, err := uuid.Parse(parts[0])
		if err != nil {
			return uuid.Nil, nil, errors.New("invalid user_id in snapshot blob path")
		}
		userID = &uid
	}
	return pid, userID, nil
}

// PresignSnapshot implements HostService.PresignSnapshot (DECISIONS I-2592,
// I-2597): fleet hosts upload, stat, and download guest snapshots via
// short-lived presigned URLs without holding cloud storage credentials.
func (s *Server) PresignSnapshot(ctx context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	if s.snapshotPresigner == nil {
		return nil, status.Error(codes.Unimplemented, "presigned snapshots not configured")
	}
	h, _, err := s.authHost(ctx, "presign_snapshot")
	if err != nil {
		return nil, err
	}
	if h.OwnerAccountID != nil {
		s.log.Warn("presign refused for owned host", "event", "presign_snapshot", "host_id", h.ID.String())
		return nil, status.Error(codes.PermissionDenied, "owned hosts do not use fleet snapshot storage")
	}
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request required")
	}
	projectID, userID, err := ParseSnapshotBlobPath(req.BlobPath)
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
		if !s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath) {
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
		if !s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath) {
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
		if !s.verifyUploadBinding(req.UploadId, h.ID, req.BlobPath) {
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
			ok, err = s.hostAuthorizedForDownload(ctx, h.ID, req.BlobPath)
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
		ok, err := s.hostAuthorizedForDownload(ctx, h.ID, req.BlobPath)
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

func (s *Server) verifyUploadBinding(uploadID string, hostID uuid.UUID, blobPath string) bool {
	v, ok := s.PresignUploads().Load(uploadID)
	if !ok {
		return false
	}
	b, ok := v.(presignUploadBinding)
	if !ok {
		return false
	}
	if presignNow().Sub(b.createdAt) > presignUploadTTL {
		s.PresignUploads().Delete(uploadID)
		return false
	}
	return b.hostID == hostID && b.blobPath == blobPath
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
