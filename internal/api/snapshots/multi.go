package snapshots

import (
	"context"
	"errors"
	"fmt"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// FallbackBlob is the read-fallback and retention-delete backend used by
// MultiBlobStore during cutover from Azure Blob to AWS S3. *AzureBlob
// implements this interface using Azure User Delegation SAS (BF-3).
type FallbackBlob interface {
	BlobStore
	Stat(ctx context.Context, path string) (BlobStat, error)
	PresignDownload(ctx context.Context, path string) (url string, expiresUnix int64, backend string, err error)
}

// MultiBlobStore routes all snapshot writes to primary S3 while transparently
// falling back to a secondary store (Azure Blob via User Delegation SAS) on
// Stat and Download, and deleting from both stores on retention Delete.
type MultiBlobStore struct {
	primary  *S3BlobStore
	fallback FallbackBlob
}

// NewMultiBlobStore wraps primary S3 with an optional fallback store.
func NewMultiBlobStore(primary *S3BlobStore, fallback FallbackBlob) *MultiBlobStore {
	return &MultiBlobStore{primary: primary, fallback: fallback}
}

// Delete removes path from both primary S3 and fallback storage (ignoring
// missing blobs on either) so retention cleans up across both stores cleanly.
func (m *MultiBlobStore) Delete(ctx context.Context, path string) error {
	pErr := m.primary.Delete(ctx, path)
	var fErr error
	if m.fallback != nil {
		fErr = m.fallback.Delete(ctx, path)
	}
	return errors.Join(pErr, fErr)
}

// Presign implements hostmgr.SnapshotPresigner.
func (m *MultiBlobStore) Presign(ctx context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	return presignDispatch(ctx, m, req)
}

// UploadInit always writes to primary S3.
func (m *MultiBlobStore) UploadInit(ctx context.Context, path string, meta map[string]string) (*hostdv1.PresignSnapshotResponse, error) {
	return m.primary.UploadInit(ctx, path, meta)
}

// UploadParts always signs parts against primary S3.
func (m *MultiBlobStore) UploadParts(ctx context.Context, path, uploadID string, startPart, partCount int32) (*hostdv1.PresignSnapshotResponse, error) {
	return m.primary.UploadParts(ctx, path, uploadID, startPart, partCount)
}

// UploadComplete always completes against primary S3.
func (m *MultiBlobStore) UploadComplete(ctx context.Context, path, uploadID string, parts []*hostdv1.CompletedPart) (*hostdv1.PresignSnapshotResponse, error) {
	return m.primary.UploadComplete(ctx, path, uploadID, parts)
}

// UploadAbort always aborts against primary S3.
func (m *MultiBlobStore) UploadAbort(ctx context.Context, path, uploadID string) (*hostdv1.PresignSnapshotResponse, error) {
	return m.primary.UploadAbort(ctx, path, uploadID)
}

// Stat checks primary S3 first and falls back to the secondary store when not
// found in S3.
func (m *MultiBlobStore) Stat(ctx context.Context, path string) (BlobStat, error) {
	st, err := m.primary.Stat(ctx, path)
	if err != nil || st.Exists || m.fallback == nil {
		return st, err
	}
	return m.fallback.Stat(ctx, path)
}

// PresignDownload mints a download URL from S3 when present (or when
// backend=="s3") and falls back transparently to Azure User Delegation SAS
// when absent in S3 (or when backend=="azure").
func (m *MultiBlobStore) PresignDownload(ctx context.Context, path, backend string) (string, int64, string, error) {
	switch backend {
	case BackendS3:
		return m.primary.PresignDownload(ctx, path, BackendS3)
	case BackendAzure:
		if m.fallback == nil {
			return "", 0, "", fmt.Errorf("%w: azure fallback not configured", ErrBackendUnavailable)
		}
		return m.fallback.PresignDownload(ctx, path)
	case "":
		if m.fallback == nil {
			return m.primary.PresignDownload(ctx, path, BackendS3)
		}
		st, err := m.primary.Stat(ctx, path)
		if err != nil {
			return "", 0, "", err
		}
		if st.Exists {
			return m.primary.PresignDownload(ctx, path, BackendS3)
		}
		fbSt, err := m.fallback.Stat(ctx, path)
		if err != nil {
			return "", 0, "", err
		}
		if !fbSt.Exists {
			return "", 0, "", fmt.Errorf("%w: %s", ErrBlobNotFound, path)
		}
		return m.fallback.PresignDownload(ctx, path)
	default:
		return "", 0, "", fmt.Errorf("%w: unknown backend %q", ErrInvalidRequest, backend)
	}
}
