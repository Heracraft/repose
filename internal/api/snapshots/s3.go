package snapshots

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// DefaultPresignTTL is the lifetime of every presigned S3 upload/download URL
// and Azure User Delegation SAS URL (15 minutes).
const DefaultPresignTTL = 15 * time.Minute

// S3API is the subset of *s3.Client used by S3BlobStore.
type S3API interface {
	CreateMultipartUpload(ctx context.Context, params *s3.CreateMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	CompleteMultipartUpload(ctx context.Context, params *s3.CompleteMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(ctx context.Context, params *s3.AbortMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
	HeadObject(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	DeleteObject(ctx context.Context, params *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

// S3PresignAPI is the subset of *s3.PresignClient used by S3BlobStore.
type S3PresignAPI interface {
	PresignUploadPart(ctx context.Context, params *s3.UploadPartInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
	PresignGetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

// S3Config configures an S3BlobStore.
type S3Config struct {
	Bucket     string
	Region     string
	Endpoint   string // optional: R2, MinIO, localstack, or test server
	Prefix     string // optional key prefix inside bucket (trimmed, joined with '/')
	DisableSSE bool   // omit ServerSideEncryption header on CreateMultipartUpload
	ForceSSE   bool   // send AES256 even when Endpoint is set (unless DisableSSE is true)
	PartSize   int64
	PresignTTL time.Duration
}

// S3BlobStore stores and presigns guest snapshots in AWS S3 (or an
// S3-compatible bucket) and implements both BlobStore and
// hostmgr.SnapshotPresigner.
type S3BlobStore struct {
	client     S3API
	presigner  S3PresignAPI
	bucket     string
	prefix     string
	disableSSE bool
	partSize   int64
	presignTTL time.Duration
	now        func() time.Time
}

// NewS3BlobStore builds an S3BlobStore using the default AWS SDK v2 credential
// chain. When cfg.Endpoint is set, path-style addressing is enabled so R2,
// MinIO, localstack, and local HTTP test servers work cleanly.
func NewS3BlobStore(ctx context.Context, cfg S3Config) (*S3BlobStore, error) {
	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, errors.New("snapshots: SNAPSHOT_S3_BUCKET is required")
	}
	var loadOpts []func(*awsconfig.LoadOptions) error
	if r := strings.TrimSpace(cfg.Region); r != "" {
		loadOpts = append(loadOpts, awsconfig.WithRegion(r))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("snapshots: load aws config: %w", err)
	}
	var s3Opts []func(*s3.Options)
	if ep := strings.TrimSpace(cfg.Endpoint); ep != "" {
		s3Opts = append(s3Opts, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(ep)
			o.UsePathStyle = true
		})
	}
	client := s3.NewFromConfig(awsCfg, s3Opts...)
	presigner := s3.NewPresignClient(client)
	return NewS3BlobStoreWithClients(client, presigner, cfg)
}

// NewS3BlobStoreWithStaticCreds builds an S3BlobStore backed by explicit static
// credentials and an optional custom HTTP client (for SSRF-safe BYO S3 stores,
// DECISIONS I-3046). It never consults the host environment's AWS config or IMDS.
func NewS3BlobStoreWithStaticCreds(_ context.Context, cfg S3Config, accessKey, secretKey string, httpClient *http.Client) (*S3BlobStore, error) {
	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, errors.New("snapshots: bucket is required")
	}
	accessKey = strings.TrimSpace(accessKey)
	secretKey = strings.TrimSpace(secretKey)
	if accessKey == "" || secretKey == "" {
		return nil, errors.New("snapshots: access key and secret key are required")
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}
	awsCfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
	}
	if httpClient != nil {
		awsCfg.HTTPClient = httpClient
	}
	var s3Opts []func(*s3.Options)
	if ep := strings.TrimSpace(cfg.Endpoint); ep != "" {
		s3Opts = append(s3Opts, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(ep)
			o.UsePathStyle = true
		})
	}
	client := s3.NewFromConfig(awsCfg, s3Opts...)
	presigner := s3.NewPresignClient(client)
	return NewS3BlobStoreWithClients(client, presigner, cfg)
}

// NewS3BlobStoreWithClients builds an S3BlobStore with injected S3 and presign
// clients (for tests and custom endpoints).
func NewS3BlobStoreWithClients(client S3API, presigner S3PresignAPI, cfg S3Config) (*S3BlobStore, error) {
	if client == nil || presigner == nil {
		return nil, errors.New("snapshots: s3 client and presigner are required")
	}
	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, errors.New("snapshots: bucket is required")
	}
	partSize := cfg.PartSize
	if partSize <= 0 {
		partSize = DefaultPartSizeBytes
	}
	ttl := cfg.PresignTTL
	if ttl <= 0 {
		ttl = DefaultPresignTTL
	}
	disableSSE := cfg.DisableSSE || (strings.TrimSpace(cfg.Endpoint) != "" && !cfg.ForceSSE)
	prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	return &S3BlobStore{
		client:     client,
		presigner:  presigner,
		bucket:     bucket,
		prefix:     prefix,
		disableSSE: disableSSE,
		partSize:   partSize,
		presignTTL: ttl,
		now:        time.Now,
	}, nil
}

func (s *S3BlobStore) key(path string) string {
	clean := strings.TrimLeft(path, "/")
	if s.prefix == "" {
		return clean
	}
	if clean == "" {
		return s.prefix
	}
	return s.prefix + "/" + clean
}

// SetClock overrides the clock used for expires_unix calculations (tests only).
func (s *S3BlobStore) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Delete implements BlobStore. Deleting a missing object is not an error.
func (s *S3BlobStore) Delete(ctx context.Context, path string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.key(path)),
	})
	if err != nil && isS3NotFound(err) {
		return nil
	}
	return err
}

// Presign implements hostmgr.SnapshotPresigner.
func (s *S3BlobStore) Presign(ctx context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	return presignDispatch(ctx, s, req)
}

// UploadInit starts an S3 multipart upload (with AES256 server-side encryption
// unless disabled) and returns presigned UploadPart URLs for parts
// 1..DefaultInitPartCount.
func (s *S3BlobStore) UploadInit(ctx context.Context, path string, meta map[string]string) (*hostdv1.PresignSnapshotResponse, error) {
	objKey := s.key(path)
	in := &s3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(objKey),
		Metadata: sanitizeS3Metadata(meta),
	}
	if !s.disableSSE {
		in.ServerSideEncryption = s3types.ServerSideEncryptionAes256
	}
	out, err := s.client.CreateMultipartUpload(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("s3 create multipart upload: %w", err)
	}
	uploadID := aws.ToString(out.UploadId)
	if uploadID == "" {
		return nil, errors.New("s3 create multipart upload: empty upload_id")
	}
	urls, expiresUnix, err := s.presignPartRange(ctx, path, uploadID, 1, DefaultInitPartCount)
	if err != nil {
		// Best-effort abort so a presign failure does not leave an orphan upload.
		_, _ = s.client.AbortMultipartUpload(context.Background(), &s3.AbortMultipartUploadInput{
			Bucket:   aws.String(s.bucket),
			Key:      aws.String(objKey),
			UploadId: aws.String(uploadID),
		})
		return nil, err
	}
	return &hostdv1.PresignSnapshotResponse{
		UploadId:      uploadID,
		PartSizeBytes: s.partSize,
		PartUrls:      urls,
		ExpiresUnix:   expiresUnix,
		Backend:       BackendS3,
	}, nil
}

// UploadParts mints the next batch of presigned UploadPart URLs (up to
// MaxPartsPerRPC).
func (s *S3BlobStore) UploadParts(ctx context.Context, path, uploadID string, startPart, partCount int32) (*hostdv1.PresignSnapshotResponse, error) {
	if uploadID == "" {
		return nil, fmt.Errorf("%w: upload_id is required", ErrInvalidRequest)
	}
	if startPart < 1 || startPart > MaxS3PartNumber {
		return nil, fmt.Errorf("%w: start_part %d out of range [1..%d]", ErrInvalidRequest, startPart, MaxS3PartNumber)
	}
	if partCount < 0 {
		return nil, fmt.Errorf("%w: part_count must be non-negative", ErrInvalidRequest)
	}
	if partCount == 0 {
		partCount = DefaultInitPartCount
	}
	if partCount > MaxPartsPerRPC {
		partCount = MaxPartsPerRPC
	}
	if startPart+partCount-1 > MaxS3PartNumber {
		partCount = MaxS3PartNumber - startPart + 1
	}
	urls, expiresUnix, err := s.presignPartRange(ctx, path, uploadID, startPart, partCount)
	if err != nil {
		return nil, err
	}
	return &hostdv1.PresignSnapshotResponse{
		UploadId:      uploadID,
		PartSizeBytes: s.partSize,
		PartUrls:      urls,
		ExpiresUnix:   expiresUnix,
		Backend:       BackendS3,
	}, nil
}

func (s *S3BlobStore) presignPartRange(ctx context.Context, path, uploadID string, startPart, count int32) ([]*hostdv1.PresignPartURL, int64, error) {
	objKey := s.key(path)
	expires := s.now().Add(s.presignTTL).Unix()
	urls := make([]*hostdv1.PresignPartURL, 0, count)
	for i := int32(0); i < count; i++ {
		pn := startPart + i
		pr, err := s.presigner.PresignUploadPart(ctx, &s3.UploadPartInput{
			Bucket:     aws.String(s.bucket),
			Key:        aws.String(objKey),
			UploadId:   aws.String(uploadID),
			PartNumber: aws.Int32(pn),
		}, s3.WithPresignExpires(s.presignTTL))
		if err != nil {
			return nil, 0, fmt.Errorf("s3 presign upload part %d: %w", pn, err)
		}
		urls = append(urls, &hostdv1.PresignPartURL{
			PartNumber: pn,
			Url:        pr.URL,
		})
	}
	return urls, expires, nil
}

// UploadComplete finalizes an S3 multipart upload server-side.
func (s *S3BlobStore) UploadComplete(ctx context.Context, path, uploadID string, parts []*hostdv1.CompletedPart) (*hostdv1.PresignSnapshotResponse, error) {
	if uploadID == "" {
		return nil, fmt.Errorf("%w: upload_id is required", ErrInvalidRequest)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: at least one completed part is required", ErrInvalidRequest)
	}
	sorted := make([]s3types.CompletedPart, 0, len(parts))
	for _, p := range parts {
		if p == nil || p.PartNumber < 1 || p.PartNumber > MaxS3PartNumber || strings.TrimSpace(p.Etag) == "" {
			return nil, fmt.Errorf("%w: invalid completed part", ErrInvalidRequest)
		}
		pn := p.PartNumber
		etag := p.Etag
		sorted = append(sorted, s3types.CompletedPart{
			PartNumber: aws.Int32(pn),
			ETag:       aws.String(etag),
		})
	}
	slices.SortFunc(sorted, func(a, b s3types.CompletedPart) int {
		return int(aws.ToInt32(a.PartNumber) - aws.ToInt32(b.PartNumber))
	})
	for i := 1; i < len(sorted); i++ {
		if aws.ToInt32(sorted[i].PartNumber) == aws.ToInt32(sorted[i-1].PartNumber) {
			return nil, fmt.Errorf("%w: duplicate part number %d", ErrInvalidRequest, aws.ToInt32(sorted[i].PartNumber))
		}
	}
	out, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(s.key(path)),
		UploadId: aws.String(uploadID),
		MultipartUpload: &s3types.CompletedMultipartUpload{
			Parts: sorted,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("s3 complete multipart upload: %w", err)
	}
	return &hostdv1.PresignSnapshotResponse{
		UploadId: uploadID,
		Version:  aws.ToString(out.ETag),
		Backend:  BackendS3,
	}, nil
}

// UploadAbort aborts an S3 multipart upload server-side. Aborting an already
// completed or missing upload is treated as nil so retries stay idempotent.
func (s *S3BlobStore) UploadAbort(ctx context.Context, path, uploadID string) (*hostdv1.PresignSnapshotResponse, error) {
	if uploadID == "" {
		return nil, fmt.Errorf("%w: upload_id is required", ErrInvalidRequest)
	}
	_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(s.key(path)),
		UploadId: aws.String(uploadID),
	})
	if err != nil && !isS3NoSuchUpload(err) && !isS3NotFound(err) {
		return nil, fmt.Errorf("s3 abort multipart upload: %w", err)
	}
	return &hostdv1.PresignSnapshotResponse{
		UploadId: uploadID,
		Backend:  BackendS3,
	}, nil
}

// Stat checks whether path exists in S3 and returns its size and ETag.
func (s *S3BlobStore) Stat(ctx context.Context, path string) (BlobStat, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.key(path)),
	})
	if err != nil {
		if isS3NotFound(err) {
			return BlobStat{}, nil
		}
		return BlobStat{}, fmt.Errorf("s3 head object: %w", err)
	}
	return BlobStat{
		Exists:    true,
		SizeBytes: aws.ToInt64(out.ContentLength),
		Version:   aws.ToString(out.ETag),
		Backend:   BackendS3,
	}, nil
}

// PresignDownload mints a 15-minute presigned GetObject URL for path.
func (s *S3BlobStore) PresignDownload(ctx context.Context, path, backend string) (string, int64, string, error) {
	switch backend {
	case "", BackendS3:
	case BackendAzure:
		return "", 0, "", fmt.Errorf("%w: azure fallback not configured", ErrBackendUnavailable)
	default:
		return "", 0, "", fmt.Errorf("%w: unknown backend %q", ErrInvalidRequest, backend)
	}
	expires := s.now().Add(s.presignTTL).Unix()
	pr, err := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.key(path)),
	}, s3.WithPresignExpires(s.presignTTL))
	if err != nil {
		return "", 0, "", fmt.Errorf("s3 presign get object: %w", err)
	}
	return pr.URL, expires, BackendS3, nil
}

func sanitizeS3Metadata(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		out[k] = v
	}
	return out
}

func isS3NotFound(err error) bool {
	if err == nil {
		return false
	}
	var noSuchKey *s3types.NoSuchKey
	var notFound *s3types.NotFound
	if errors.As(err, &noSuchKey) || errors.As(err, &notFound) {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		if code == "NotFound" || code == "NoSuchKey" || code == "404" {
			return true
		}
	}
	var respErr *awshttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return true
	}
	return false
}

func isS3NoSuchUpload(err error) bool {
	if err == nil {
		return false
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "NoSuchUpload" {
		return true
	}
	return false
}
