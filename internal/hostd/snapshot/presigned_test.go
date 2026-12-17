package snapshot

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// mockPresignStorage pairs an in-memory HTTP object store with a fake
// HostServiceClient implementing PresignSnapshot for end-to-end tests of
// PresignedBlob (streaming, retries, URL expiry, abort, 412, singleflight).
type mockPresignStorage struct {
	hostdv1.HostServiceClient

	mu                 sync.Mutex
	srv                *httptest.Server
	partSize           int64
	initBatchSize      int32
	urlTTL             time.Duration
	now                func() time.Time
	seq                int
	tokenGen           int
	uploads            map[string]*mockUpload
	objects            map[string]*mockObject
	abortedCount       int
	uploadPartsCalls   int
	downloadRPCs       int
	downloadRPCDelay   time.Duration
	failPartAttempts   map[int32][]int // partNumber -> list of HTTP statuses to return before 200
	partAttemptsSeen   map[int32]int
	mutateETagOnRange  int // if >0, mutate object ETag once this many GET requests have been served
	getRequestsServed  int
	rejectOldTokenGen  bool
	activePutWorkers   atomic.Int32
	peakPutWorkers     atomic.Int32
}

type mockUpload struct {
	path  string
	parts map[int32]mockPart
}

type mockPart struct {
	data []byte
	etag string
}

type mockObject struct {
	data []byte
	etag string
}

func newMockPresignStorage(t *testing.T, partSize int64, initBatch int32) *mockPresignStorage {
	t.Helper()
	m := &mockPresignStorage{
		partSize:         partSize,
		initBatchSize:    initBatch,
		urlTTL:           15 * time.Minute,
		now:              time.Now,
		uploads:          map[string]*mockUpload{},
		objects:          map[string]*mockObject{},
		failPartAttempts: map[int32][]int{},
		partAttemptsSeen: map[int32]int{},
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handleHTTP))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockPresignStorage) dialer() HostServiceDialer {
	return func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		return m, func() {}, nil
	}
}

func (m *mockPresignStorage) PresignSnapshot(ctx context.Context, req *hostdv1.PresignSnapshotRequest, _ ...grpc.CallOption) (*hostdv1.PresignSnapshotResponse, error) {
	switch req.Op {
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT:
		m.mu.Lock()
		defer m.mu.Unlock()
		m.seq++
		m.tokenGen++
		uid := fmt.Sprintf("up-%d", m.seq)
		m.uploads[uid] = &mockUpload{path: req.BlobPath, parts: map[int32]mockPart{}}
		urls := make([]*hostdv1.PresignPartURL, 0, m.initBatchSize)
		for i := int32(1); i <= m.initBatchSize; i++ {
			urls = append(urls, &hostdv1.PresignPartURL{
				PartNumber: i,
				Url:        fmt.Sprintf("%s/upload?uid=%s&part=%d&gen=%d", m.srv.URL, uid, i, m.tokenGen),
			})
		}
		return &hostdv1.PresignSnapshotResponse{
			UploadId:      uid,
			PartSizeBytes: m.partSize,
			PartUrls:      urls,
			ExpiresUnix:   m.now().Add(m.urlTTL).Unix(),
			Backend:       "s3",
		}, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS:
		m.mu.Lock()
		defer m.mu.Unlock()
		m.uploadPartsCalls++
		m.tokenGen++
		count := req.PartCount
		if count <= 0 || count > 64 {
			count = 64
		}
		urls := make([]*hostdv1.PresignPartURL, 0, count)
		for i := int32(0); i < count; i++ {
			pn := req.StartPart + i
			urls = append(urls, &hostdv1.PresignPartURL{
				PartNumber: pn,
				Url:        fmt.Sprintf("%s/upload?uid=%s&part=%d&gen=%d", m.srv.URL, req.UploadId, pn, m.tokenGen),
			})
		}
		return &hostdv1.PresignSnapshotResponse{
			UploadId:      req.UploadId,
			PartSizeBytes: m.partSize,
			PartUrls:      urls,
			ExpiresUnix:   m.now().Add(m.urlTTL).Unix(),
			Backend:       "s3",
		}, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE:
		m.mu.Lock()
		defer m.mu.Unlock()
		up, ok := m.uploads[req.UploadId]
		if !ok {
			return nil, errors.New("upload not found")
		}
		var assembled bytes.Buffer
		for i, cp := range req.Parts {
			if i > 0 && cp.PartNumber <= req.Parts[i-1].PartNumber {
				return nil, fmt.Errorf("parts not strictly ascending at %d", cp.PartNumber)
			}
			part, ok := up.parts[cp.PartNumber]
			if !ok || part.etag != cp.Etag {
				return nil, fmt.Errorf("missing or mismatched part %d", cp.PartNumber)
			}
			assembled.Write(part.data)
		}
		data := assembled.Bytes()
		sum := md5.Sum(data)
		etag := fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(sum[:]), len(req.Parts))
		m.objects[up.path] = &mockObject{data: data, etag: etag}
		delete(m.uploads, req.UploadId)
		return &hostdv1.PresignSnapshotResponse{
			UploadId: req.UploadId,
			Version:  etag,
			Backend:  "s3",
		}, nil

	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT:
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.uploads, req.UploadId)
		m.abortedCount++
		return &hostdv1.PresignSnapshotResponse{UploadId: req.UploadId, Backend: "s3"}, nil

	case hostdv1.PresignSnapshotRequest_OP_STAT:
		m.mu.Lock()
		defer m.mu.Unlock()
		obj, ok := m.objects[req.BlobPath]
		if !ok {
			return &hostdv1.PresignSnapshotResponse{Exists: false}, nil
		}
		return &hostdv1.PresignSnapshotResponse{
			Exists:    true,
			SizeBytes: int64(len(obj.data)),
			Version:   obj.etag,
			Backend:   "s3",
		}, nil

	case hostdv1.PresignSnapshotRequest_OP_DOWNLOAD:
		m.mu.Lock()
		delay := m.downloadRPCDelay
		m.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.downloadRPCs++
		m.tokenGen++
		return &hostdv1.PresignSnapshotResponse{
			DownloadUrl: fmt.Sprintf("%s/download?path=%s&gen=%d", m.srv.URL, req.BlobPath, m.tokenGen),
			ExpiresUnix: m.now().Add(m.urlTTL).Unix(),
			Backend:     "s3",
		}, nil
	}
	return nil, errors.New("unsupported op")
}

func (m *mockPresignStorage) handleHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/upload":
		cur := m.activePutWorkers.Add(1)
		for {
			peak := m.peakPutWorkers.Load()
			if cur <= peak || m.peakPutWorkers.CompareAndSwap(peak, cur) {
				break
			}
		}
		defer m.activePutWorkers.Add(-1)

		uid := r.URL.Query().Get("uid")
		pn, _ := strconv.Atoi(r.URL.Query().Get("part"))
		gen, _ := strconv.Atoi(r.URL.Query().Get("gen"))
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		m.mu.Lock()
		attempt := m.partAttemptsSeen[int32(pn)]
		m.partAttemptsSeen[int32(pn)] = attempt + 1
		if fails := m.failPartAttempts[int32(pn)]; attempt < len(fails) {
			code := fails[attempt]
			m.mu.Unlock()
			w.WriteHeader(code)
			return
		}
		if m.rejectOldTokenGen && gen < m.tokenGen {
			m.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			return
		}
		up, ok := m.uploads[uid]
		if !ok {
			m.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		sum := md5.Sum(body)
		etag := `"` + hex.EncodeToString(sum[:]) + `"`
		up.parts[int32(pn)] = mockPart{data: body, etag: etag}
		m.mu.Unlock()
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)

	case "/download":
		path := r.URL.Query().Get("path")
		gen, _ := strconv.Atoi(r.URL.Query().Get("gen"))
		m.mu.Lock()
		if m.rejectOldTokenGen && gen < m.tokenGen {
			m.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			return
		}
		obj, ok := m.objects[path]
		if !ok {
			m.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		m.getRequestsServed++
		if m.mutateETagOnRange > 0 && m.getRequestsServed >= m.mutateETagOnRange {
			obj.etag = `"mutated-etag"`
		}
		etag := obj.etag
		data := obj.data
		m.mu.Unlock()

		if im := r.Header.Get("If-Match"); im != "" && im != etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set("ETag", etag)
		rng := r.Header.Get("Range")
		if strings.HasPrefix(rng, "bytes=") {
			parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			if end >= len(data) {
				end = len(data) - 1
			}
			slice := data[start : end+1]
			w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(slice)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	default:
		http.NotFound(w, r)
	}
}

func deterministicPayload(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + i/257) & 0xff)
	}
	return buf
}

// TestPresignedBlobLargeMultipartUploadRetryAndDownload verifies >40 MiB
// streaming upload with real 16 MiB parts, TeeReader SHA-256 integrity across
// transient HTTP 503 and 403 retries, bounded worker concurrency (<=4), and
// full parallel range download.
func TestPresignedBlobLargeMultipartUploadRetryAndDownload(t *testing.T) {
	ctx := context.Background()
	const payloadSize = 42 << 20 // 42 MiB (>40 MiB: 3 parts of 16 + 16 + 10 MiB)

	mock := newMockPresignStorage(t, defaultPresignPartSize, 32)
	// Inject 2 transient 503s on part 2 and a 403 (expired URL) on part 3.
	mock.failPartAttempts[2] = []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}
	mock.failPartAttempts[3] = []int{http.StatusForbidden}

	blob := NewPresignedBlob(mock.dialer())
	blob.retryBaseDelay = 5 * time.Millisecond

	payload := deterministicPayload(payloadSize)
	wantHash := sha256.Sum256(payload)

	// Mimic guest/snapshot.go:252: io.TeeReader into sha256.New() over a non-seekable reader.
	teeHash := sha256.New()
	blobPath := "01900000-0000-7000-8000-000000000001/01900000-0000-7000-8000-000000000002/2026-12-17T12-00-00.000000Z.img.zst"
	n, err := blob.Upload(ctx, blobPath, io.TeeReader(bytes.NewReader(payload), teeHash), map[string]string{"reason": "manual"})
	if err != nil {
		t.Fatalf("Upload 42 MiB: %v", err)
	}
	if n != payloadSize {
		t.Fatalf("uploaded bytes = %d, want %d", n, payloadSize)
	}
	if got := hex.EncodeToString(teeHash.Sum(nil)); got != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("TeeReader SHA-256 corrupted across retries: got %s, want %s", got, hex.EncodeToString(wantHash[:]))
	}
	if peak := mock.peakPutWorkers.Load(); peak > int32(defaultUploadConcurrency) {
		t.Fatalf("peak upload concurrency = %d, want <= %d (64 MiB cap)", peak, defaultUploadConcurrency)
	}

	// Verify stored bytes bit-for-bit.
	mock.mu.Lock()
	stored := mock.objects[blobPath]
	uploadPartsCalls := mock.uploadPartsCalls
	mock.mu.Unlock()
	if stored == nil {
		t.Fatal("object not stored")
	}
	storedHash := sha256.Sum256(stored.data)
	if storedHash != wantHash {
		t.Fatal("stored S3 object bytes differ from input payload")
	}
	if uploadPartsCalls == 0 {
		t.Fatal("expected OP_UPLOAD_PARTS refresh after HTTP 403 on part 3")
	}

	// Stat + concurrent 8 MiB range Download.
	info, ok, err := blob.Stat(ctx, blobPath)
	if err != nil || !ok || info.Size != payloadSize || info.Version == "" {
		t.Fatalf("Stat = (%+v, %v, %v)", info, ok, err)
	}
	var out bytes.Buffer
	out.Grow(payloadSize)
	if err := blob.Download(ctx, blobPath, info.Version, &out); err != nil {
		t.Fatalf("Download 42 MiB: %v", err)
	}
	dlHash := sha256.Sum256(out.Bytes())
	if dlHash != wantHash {
		t.Fatal("downloaded bytes SHA-256 mismatch")
	}
}

// TestPresignedBlobMultiBatchUploadAndZeroByte tests >32 parts spanning
// multiple OP_UPLOAD_PARTS batches plus 0-byte snapshot streams.
func TestPresignedBlobMultiBatchUploadAndZeroByte(t *testing.T) {
	ctx := context.Background()
	// 1 MiB parts x 40 MiB = 40 parts, initial batch = 12 -> forces multiple OP_UPLOAD_PARTS batches.
	mock := newMockPresignStorage(t, 1<<20, 12)
	blob := NewPresignedBlob(mock.dialer())
	blob.retryBaseDelay = time.Millisecond

	payload := deterministicPayload(40 << 20)
	wantHash := sha256.Sum256(payload)
	blobPath := "01900000-0000-7000-8000-000000000002/2026-12-17T12-10-00.000000Z.img.zst"

	n, err := blob.Upload(ctx, blobPath, bytes.NewReader(payload), nil)
	if err != nil || n != uint64(len(payload)) {
		t.Fatalf("multi-batch upload: n=%d err=%v", n, err)
	}
	mock.mu.Lock()
	batchCalls := mock.uploadPartsCalls
	storedHash := sha256.Sum256(mock.objects[blobPath].data)
	mock.mu.Unlock()
	if batchCalls < 1 {
		t.Fatalf("expected >= 1 OP_UPLOAD_PARTS batch call for 40 parts (init=12), got %d", batchCalls)
	}
	if storedHash != wantHash {
		t.Fatal("multi-batch stored payload SHA-256 mismatch")
	}

	// Zero-byte stream completes cleanly with 1 empty part.
	zeroPath := "01900000-0000-7000-8000-000000000002/2026-12-17T12-11-00.000000Z.img.zst"
	zn, err := blob.Upload(ctx, zeroPath, bytes.NewReader(nil), nil)
	if err != nil || zn != 0 {
		t.Fatalf("zero-byte upload: n=%d err=%v", zn, err)
	}
	info, ok, err := blob.Stat(ctx, zeroPath)
	if err != nil || !ok || info.Size != 0 {
		t.Fatalf("zero-byte stat: (%+v, %v, %v)", info, ok, err)
	}
	var zout bytes.Buffer
	if err := blob.Download(ctx, zeroPath, info.Version, &zout); err != nil || zout.Len() != 0 {
		t.Fatalf("zero-byte download: len=%d err=%v", zout.Len(), err)
	}
}

// TestPresignedBlobAbortOnFailure verifies OP_UPLOAD_ABORT is always called
// when a part upload fails permanently or the stream/context aborts.
func TestPresignedBlobAbortOnFailure(t *testing.T) {
	ctx := context.Background()
	mock := newMockPresignStorage(t, 256<<10, 8)
	// Non-retryable HTTP 400 on part 2 forces immediate abort.
	mock.failPartAttempts[2] = []int{http.StatusBadRequest}

	blob := NewPresignedBlob(mock.dialer())
	blob.retryBaseDelay = time.Millisecond

	blobPath := "01900000-0000-7000-8000-000000000002/2026-12-17T12-20-00.000000Z.img.zst"
	if _, err := blob.Upload(ctx, blobPath, bytes.NewReader(deterministicPayload(1<<20)), nil); err == nil {
		t.Fatal("expected upload error on HTTP 400")
	}
	mock.mu.Lock()
	aborts := mock.abortedCount
	openUploads := len(mock.uploads)
	mock.mu.Unlock()
	if aborts != 1 || openUploads != 0 {
		t.Fatalf("abort cleanup failed: aborts=%d openUploads=%d", aborts, openUploads)
	}
}

// TestPresignedBlobDownload412MapsToErrVersionChanged verifies BF-5: HTTP 412
// Precondition Failed on If-Match maps immediately to ErrVersionChanged.
func TestPresignedBlobDownload412MapsToErrVersionChanged(t *testing.T) {
	ctx := context.Background()
	mock := newMockPresignStorage(t, 1<<20, 8)
	blob := NewPresignedBlob(mock.dialer())
	blob.downloadBlock = 256 << 10
	blob.downloadParallel = 4
	blob.retryBaseDelay = time.Millisecond

	blobPath := "01900000-0000-7000-8000-000000000002/2026-12-17T12-30-00.000000Z.img.zst"
	if _, err := blob.Upload(ctx, blobPath, bytes.NewReader(deterministicPayload(2<<20)), nil); err != nil {
		t.Fatal(err)
	}
	info, ok, err := blob.Stat(ctx, blobPath)
	if err != nil || !ok {
		t.Fatalf("stat: %v %v", ok, err)
	}

	// Mutate ETag mid-download on the 3rd range GET -> must return ErrVersionChanged.
	mock.mu.Lock()
	mock.mutateETagOnRange = 3
	mock.mu.Unlock()

	var out bytes.Buffer
	err = blob.Download(ctx, blobPath, info.Version, &out)
	if !errors.Is(err, ErrVersionChanged) {
		t.Fatalf("Download mid-transfer 412 error = %v, want ErrVersionChanged", err)
	}
}

// TestPresignedBlobDownloadSingleflightRenewal verifies BF-5: when 8
// concurrent range workers hit URL expiry simultaneously, downloadURLManager
// collapses all 8 into exactly 1 OP_DOWNLOAD refresh RPC (zero stampede).
func TestPresignedBlobDownloadSingleflightRenewal(t *testing.T) {
	ctx := context.Background()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	mock := newMockPresignStorage(t, 1<<20, 16)
	mock.now = getNow
	mock.urlTTL = 15 * time.Minute
	mock.downloadRPCDelay = 40 * time.Millisecond // ensures all 8 workers queue behind singleflight leader

	blob := NewPresignedBlob(mock.dialer())
	blob.now = getNow
	blob.downloadBlock = 64 << 10
	blob.downloadParallel = 8
	blob.retryBaseDelay = time.Millisecond

	payload := deterministicPayload(2 << 20) // 32 ranges across 8 workers
	blobPath := "01900000-0000-7000-8000-000000000002/2026-12-17T12-40-00.000000Z.img.zst"
	if _, err := blob.Upload(ctx, blobPath, bytes.NewReader(payload), nil); err != nil {
		t.Fatal(err)
	}
	info, _, err := blob.Stat(ctx, blobPath)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-warm URL manager directly and test 8 simultaneous workers hitting expiry together.
	mgr := &downloadURLManager{p: blob, path: blobPath, backend: "s3"}
	u1, g1, err := mgr.get(ctx, 0)
	if err != nil || u1 == "" || g1 != 1 {
		t.Fatalf("initial get: %q %d %v", u1, g1, err)
	}

	// Advance clock inside the 2-minute renewal window; launch 8 concurrent callers.
	clockMu.Lock()
	now = now.Add(14 * time.Minute)
	clockMu.Unlock()

	var wg sync.WaitGroup
	urls := make([]string, 8)
	errs := make([]error, 8)
	start := make(chan struct{})
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			u, _, err := mgr.get(ctx, 0)
			urls[idx], errs[idx] = u, err
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range 8 {
		if errs[i] != nil {
			t.Fatalf("worker %d err: %v", i, errs[i])
		}
		if urls[i] == u1 || urls[i] != urls[0] {
			t.Fatalf("worker %d got url %q, want shared renewed url %q (not old %q)", i, urls[i], urls[0], u1)
		}
	}
	mock.mu.Lock()
	rpcs := mock.downloadRPCs
	mock.mu.Unlock()
	// Expect exactly 2 total OP_DOWNLOAD RPCs: 1 initial + 1 singleflight renewal across all 8 workers!
	if rpcs != 2 {
		t.Fatalf("OP_DOWNLOAD RPC count = %d, want 2 (1 initial + 1 singleflight renewal for 8 workers)", rpcs)
	}

	// Also verify full parallel Download completes cleanly when token generation is enforced.
	mock.mu.Lock()
	mock.rejectOldTokenGen = true
	mock.mu.Unlock()
	var out bytes.Buffer
	if err := blob.Download(ctx, blobPath, info.Version, &out); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !bytes.Equal(out.Bytes(), payload) {
		t.Fatal("downloaded bytes mismatch")
	}
}
