package snapshots

import (
	"context"
	"errors"
	"fmt"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

const (
	// BackendS3 names the AWS S3 (or S3-compatible) snapshot backend.
	BackendS3 = "s3"
	// BackendAzure names the Azure Blob Storage snapshot backend.
	BackendAzure = "azure"

	// DefaultPartSizeBytes is the default multipart upload part size (16 MiB).
	DefaultPartSizeBytes int64 = 16 << 20
	// DefaultInitPartCount is the number of upload part URLs minted by OP_UPLOAD_INIT.
	DefaultInitPartCount int32 = 32
	// MaxPartsPerRPC caps part_count in OP_UPLOAD_PARTS (docs/interfaces/grpc-hostd.md).
	MaxPartsPerRPC int32 = 64
	// MaxS3PartNumber is the S3 multipart upload maximum part number.
	MaxS3PartNumber int32 = 10000
)

var (
	// ErrBlobNotFound reports that a snapshot blob does not exist in storage.
	ErrBlobNotFound = errors.New("snapshot blob not found")
	// ErrInvalidRequest reports invalid presign parameters (mapped to InvalidArgument).
	ErrInvalidRequest = errors.New("invalid presign snapshot request")
	// ErrBackendUnavailable reports a requested backend is not configured.
	ErrBackendUnavailable = errors.New("snapshot backend unavailable")
)

// BlobStat is the result of checking a snapshot object in a storage backend.
type BlobStat struct {
	Exists    bool
	SizeBytes int64
	Version   string // ETag
	Backend   string // "s3" | "azure"
}

// presignBackend is the internal storage contract shared by S3BlobStore and MultiBlobStore.
type presignBackend interface {
	UploadInit(ctx context.Context, path string, meta map[string]string) (*hostdv1.PresignSnapshotResponse, error)
	UploadParts(ctx context.Context, path, uploadID string, startPart, partCount int32) (*hostdv1.PresignSnapshotResponse, error)
	UploadComplete(ctx context.Context, path, uploadID string, parts []*hostdv1.CompletedPart) (*hostdv1.PresignSnapshotResponse, error)
	UploadAbort(ctx context.Context, path, uploadID string) (*hostdv1.PresignSnapshotResponse, error)
	Stat(ctx context.Context, path string) (BlobStat, error)
	PresignDownload(ctx context.Context, path, backend string) (url string, expiresUnix int64, resolvedBackend string, err error)
}

func presignDispatch(ctx context.Context, b presignBackend, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: request is nil", ErrInvalidRequest)
	}
	switch req.Op {
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT:
		return b.UploadInit(ctx, req.BlobPath, req.Metadata)
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS:
		return b.UploadParts(ctx, req.BlobPath, req.UploadId, req.StartPart, req.PartCount)
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE:
		return b.UploadComplete(ctx, req.BlobPath, req.UploadId, req.Parts)
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT:
		return b.UploadAbort(ctx, req.BlobPath, req.UploadId)
	case hostdv1.PresignSnapshotRequest_OP_STAT:
		st, err := b.Stat(ctx, req.BlobPath)
		if err != nil {
			return nil, err
		}
		return &hostdv1.PresignSnapshotResponse{
			Exists:    st.Exists,
			SizeBytes: st.SizeBytes,
			Version:   st.Version,
			Backend:   st.Backend,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_DOWNLOAD:
		dlURL, exp, backend, err := b.PresignDownload(ctx, req.BlobPath, req.Backend)
		if err != nil {
			return nil, err
		}
		return &hostdv1.PresignSnapshotResponse{
			DownloadUrl: dlURL,
			ExpiresUnix: exp,
			Backend:     backend,
		}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported op %v", ErrInvalidRequest, req.Op)
	}
}
