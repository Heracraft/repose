package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// HostServiceDialer opens a HostServiceClient over hostd's current rotated
// mTLS identity. Callers invoke the returned close func when done.
type HostServiceDialer func(ctx context.Context) (hostdv1.HostServiceClient, func(), error)

const (
	defaultPresignPartSize    int64 = 16 << 20
	defaultUploadConcurrency        = 4
	defaultUploadBatchSize    int32 = 64
	defaultPresignMaxRetries        = 3
	defaultPresignRenewBefore       = 2 * time.Minute
	defaultPresignRPCTimeout        = 30 * time.Second
	defaultPresignPartTimeout       = 5 * time.Minute
)

// PresignedBlob implements Blob over HostService.PresignSnapshot unary RPCs
// and direct HTTP PUT/GET against short-lived presigned URLs (DECISIONS
// I-2592, I-2597). Hosts using PresignedBlob hold zero cloud storage
// credentials.
type PresignedBlob struct {
	dial             HostServiceDialer
	httpClient       *http.Client
	concurrency      int
	maxRetries       int
	renewBefore      time.Duration
	rpcTimeout       time.Duration
	partTimeout      time.Duration
	retryBaseDelay   time.Duration
	downloadBlock    int64
	downloadParallel int
	now              func() time.Time
}

// NewPresignedBlob builds a PresignedBlob backed by dial.
func NewPresignedBlob(dial HostServiceDialer) *PresignedBlob {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
	}
	return &PresignedBlob{
		dial:             dial,
		httpClient:       &http.Client{Transport: tr},
		concurrency:      defaultUploadConcurrency,
		maxRetries:       defaultPresignMaxRetries,
		renewBefore:      defaultPresignRenewBefore,
		rpcTimeout:       defaultPresignRPCTimeout,
		partTimeout:      defaultPresignPartTimeout,
		retryBaseDelay:   250 * time.Millisecond,
		downloadBlock:    downloadBlock,
		downloadParallel: downloadParallel,
		now:              time.Now,
	}
}

func (p *PresignedBlob) presignRPC(ctx context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	if p.dial == nil {
		return nil, errors.New("presigned blob: dialer not configured")
	}
	rctx, cancel := context.WithTimeout(ctx, p.rpcTimeout)
	defer cancel()
	client, closeFn, err := p.dial(rctx)
	if err != nil {
		return nil, fmt.Errorf("dial host service: %w", err)
	}
	defer closeFn()
	return client.PresignSnapshot(rctx, req)
}

// Stat implements Blob.
func (p *PresignedBlob) Stat(ctx context.Context, path string) (Info, bool, error) {
	resp, err := p.presignRPC(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path,
	})
	if err != nil {
		return Info{}, false, fmt.Errorf("presigned stat: %w", err)
	}
	if !resp.Exists {
		return Info{}, false, nil
	}
	return Info{Size: resp.SizeBytes, Version: resp.Version}, true, nil
}

// Upload implements Blob by streaming r into bounded 16 MiB part buffers (at
// most concurrency buffers in flight, 64 MiB max), uploading parts via
// presigned PUT URLs with safe in-memory retries, renewing URL batches before
// expiry, and calling OP_UPLOAD_ABORT on any failure or cancellation (BF-5).
func (p *PresignedBlob) Upload(ctx context.Context, path string, r io.Reader, meta map[string]string) (uint64, error) {
	initResp, err := p.presignRPC(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: path,
		Metadata: meta,
	})
	if err != nil {
		return 0, fmt.Errorf("presigned upload init: %w", err)
	}
	uploadID := initResp.UploadId
	if uploadID == "" {
		return 0, errors.New("presigned upload init: empty upload_id")
	}
	partSize := initResp.PartSizeBytes
	if partSize <= 0 {
		partSize = defaultPresignPartSize
	}

	abortUpload := func() {
		actx, cancel := context.WithTimeout(context.Background(), p.rpcTimeout)
		defer cancel()
		_, _ = p.presignRPC(actx, &hostdv1.PresignSnapshotRequest{
			Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT,
			BlobPath: path,
			UploadId: uploadID,
		})
	}

	urlSrc := newPartURLSource(p, path, uploadID, initResp)

	conc := p.concurrency
	if conc <= 0 {
		conc = defaultUploadConcurrency
	}
	slots := make(chan struct{}, conc)
	bufPool := make(chan []byte, conc)

	uctx, ucancel := context.WithCancel(ctx)
	defer ucancel()

	var (
		errMu     sync.Mutex
		firstErr  error
		partsMu   sync.Mutex
		completed []*hostdv1.CompletedPart
		wg        sync.WaitGroup
	)
	recordErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
			ucancel()
		}
		errMu.Unlock()
	}

	var totalBytes uint64
	var partNum int32

	for {
		if uctx.Err() != nil {
			recordErr(uctx.Err())
			goto waitWorkers
		}
		select {
		case slots <- struct{}{}:
		case <-uctx.Done():
			recordErr(uctx.Err())
			goto waitWorkers
		}

		var buf []byte
		select {
		case buf = <-bufPool:
		default:
			buf = make([]byte, partSize)
		}

		n, eof, rerr := readPart(r, buf)
		if rerr != nil {
			bufPool <- buf
			<-slots
			recordErr(fmt.Errorf("read snapshot stream: %w", rerr))
			break
		}
		if uctx.Err() != nil {
			bufPool <- buf
			<-slots
			recordErr(uctx.Err())
			break
		}
		if n == 0 && eof {
			if partNum > 0 {
				bufPool <- buf
				<-slots
				break
			}
			// 0-byte stream: S3 multipart requires at least one part.
		}

		totalBytes += uint64(n)
		partNum++
		pn := partNum
		data := buf[:n]

		wg.Add(1)
		go func(partNumber int32, fullBuf, payload []byte) {
			defer func() {
				bufPool <- fullBuf
				<-slots
				wg.Done()
			}()
			etag, err := p.uploadBufferedPart(uctx, urlSrc, partNumber, payload)
			if err != nil {
				recordErr(err)
				return
			}
			partsMu.Lock()
			completed = append(completed, &hostdv1.CompletedPart{
				PartNumber: partNumber,
				Etag:       etag,
			})
			partsMu.Unlock()
		}(pn, buf, data)

		if eof {
			break
		}
	}

waitWorkers:
	wg.Wait()

	if firstErr != nil {
		abortUpload()
		return totalBytes, fmt.Errorf("presigned upload: %w", firstErr)
	}
	if ctx.Err() != nil {
		abortUpload()
		return totalBytes, fmt.Errorf("presigned upload: %w", ctx.Err())
	}

	slices.SortFunc(completed, func(a, b *hostdv1.CompletedPart) int {
		return int(a.PartNumber - b.PartNumber)
	})

	if _, err := p.presignRPC(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE,
		BlobPath: path,
		UploadId: uploadID,
		Parts:    completed,
	}); err != nil {
		abortUpload()
		return totalBytes, fmt.Errorf("presigned upload complete: %w", err)
	}
	return totalBytes, nil
}

// readPart reads up to len(buf) bytes sequentially from r. Returns n bytes
// read, whether EOF was reached, and any non-EOF error.
func readPart(r io.Reader, buf []byte) (int, bool, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err == io.EOF {
			return total, true, nil
		}
		if err != nil {
			return total, false, err
		}
	}
	return total, false, nil
}

func (p *PresignedBlob) uploadBufferedPart(ctx context.Context, urlSrc *partURLSource, partNum int32, data []byte) (string, error) {
	var minGen uint64
	var lastErr error
	for attempt := 0; attempt <= p.maxRetries; attempt++ {
		if attempt > 0 {
			if err := p.sleepBackoff(ctx, attempt-1); err != nil {
				return "", err
			}
		}
		partURL, gen, err := urlSrc.get(ctx, partNum, minGen)
		if err != nil {
			return "", fmt.Errorf("part %d url: %w", partNum, err)
		}

		pctx, cancel := context.WithTimeout(ctx, p.partTimeout)
		req, err := http.NewRequestWithContext(pctx, http.MethodPut, partURL, bytes.NewReader(data))
		if err != nil {
			cancel()
			return "", fmt.Errorf("part %d request: %w", partNum, err)
		}
		req.ContentLength = int64(len(data))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}

		resp, err := p.httpClient.Do(req)
		if err != nil {
			cancel()
			lastErr = fmt.Errorf("part %d put: %w", partNum, err)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		cancel()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			etag := resp.Header.Get("ETag")
			if etag == "" {
				return "", fmt.Errorf("part %d: missing ETag in storage response", partNum)
			}
			return etag, nil
		}
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			// Presigned URL likely expired mid-upload; refresh batch and retry.
			minGen = gen
			lastErr = fmt.Errorf("part %d: storage returned HTTP %d", partNum, resp.StatusCode)
			continue
		}
		if isRetryableHTTPStatus(resp.StatusCode) {
			lastErr = fmt.Errorf("part %d: storage returned HTTP %d", partNum, resp.StatusCode)
			continue
		}
		return "", fmt.Errorf("part %d: storage returned HTTP %d", partNum, resp.StatusCode)
	}
	return "", lastErr
}

// partURLSource caches presigned UploadPart URLs and refreshes them cleanly
// when exhausted, nearing expiry, or rejected with 403.
type partURLSource struct {
	p        *PresignedBlob
	path     string
	uploadID string

	mu             sync.Mutex
	urls           map[int32]string
	partGen        map[int32]uint64
	maxFetchedPart int32
	expires        time.Time
	gen            uint64
}

func newPartURLSource(p *PresignedBlob, path, uploadID string, initResp *hostdv1.PresignSnapshotResponse) *partURLSource {
	src := &partURLSource{
		p:        p,
		path:     path,
		uploadID: uploadID,
		urls:     make(map[int32]string, len(initResp.PartUrls)),
		partGen:  make(map[int32]uint64, len(initResp.PartUrls)),
		gen:      1,
	}
	if initResp.ExpiresUnix > 0 {
		src.expires = time.Unix(initResp.ExpiresUnix, 0)
	}
	for _, u := range initResp.PartUrls {
		src.urls[u.PartNumber] = u.Url
		src.partGen[u.PartNumber] = src.gen
		if u.PartNumber > src.maxFetchedPart {
			src.maxFetchedPart = u.PartNumber
		}
	}
	return src
}

func (s *partURLSource) get(ctx context.Context, partNum int32, minGen uint64) (string, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	fresh := s.expires.IsZero() || s.p.now().Before(s.expires.Add(-s.p.renewBefore))
	if u, ok := s.urls[partNum]; ok && fresh && s.partGen[partNum] > minGen {
		return u, s.partGen[partNum], nil
	}

	startPart := partNum
	if fresh && partNum > s.maxFetchedPart && partNum-(s.maxFetchedPart+1) < defaultUploadBatchSize {
		// Align forward batch fetch to the contiguous frontier so out-of-order
		// workers crossing a batch boundary trigger only one OP_UPLOAD_PARTS RPC.
		startPart = s.maxFetchedPart + 1
	}

	resp, err := s.p.presignRPC(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  s.path,
		UploadId:  s.uploadID,
		StartPart: startPart,
		PartCount: defaultUploadBatchSize,
	})
	if err != nil {
		return "", 0, err
	}
	s.gen++
	if resp.ExpiresUnix > 0 {
		s.expires = time.Unix(resp.ExpiresUnix, 0)
	} else {
		s.expires = time.Time{}
	}
	for _, u := range resp.PartUrls {
		s.urls[u.PartNumber] = u.Url
		s.partGen[u.PartNumber] = s.gen
		if u.PartNumber > s.maxFetchedPart {
			s.maxFetchedPart = u.PartNumber
		}
	}
	u, ok := s.urls[partNum]
	if !ok {
		return "", 0, fmt.Errorf("presign response omitted part %d", partNum)
	}
	return u, s.partGen[partNum], nil
}

// Download implements Blob with parallel ranged GETs pinned to ETag (If-Match),
// mapping HTTP 412 Precondition Failed to ErrVersionChanged and guarding URL
// renewal across concurrent range workers via singleflight (BF-5).
func (p *PresignedBlob) Download(ctx context.Context, path, version string, w io.Writer) error {
	statResp, err := p.presignRPC(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path,
	})
	if err != nil {
		return fmt.Errorf("presigned download stat: %w", err)
	}
	if !statResp.Exists {
		return fmt.Errorf("presigned download: blob %s not found", path)
	}
	if version != "" && statResp.Version != "" && statResp.Version != version {
		return fmt.Errorf("presigned download: %w", ErrVersionChanged)
	}
	matchETag := version
	if matchETag == "" {
		matchETag = statResp.Version
	}
	if statResp.SizeBytes == 0 {
		return nil
	}

	urlMgr := &downloadURLManager{
		p:       p,
		path:    path,
		backend: statResp.Backend,
	}
	// Acquire the initial download URL before spawning parallel range workers
	// so authorization errors fail fast without allocating range buffers.
	if _, _, err := urlMgr.get(ctx, 0); err != nil {
		return fmt.Errorf("presigned download url: %w", err)
	}

	block := p.downloadBlock
	if block <= 0 {
		block = downloadBlock
	}
	parallel := p.downloadParallel
	if parallel <= 0 {
		parallel = downloadParallel
	}

	fetch := func(fctx context.Context, off int64, dst []byte) error {
		return p.fetchRange(fctx, urlMgr, statResp.SizeBytes, matchETag, off, dst)
	}
	if err := parallelRanges(ctx, statResp.SizeBytes, block, parallel, fetch, w); err != nil {
		return fmt.Errorf("presigned download: %w", err)
	}
	return nil
}

func (p *PresignedBlob) fetchRange(ctx context.Context, urlMgr *downloadURLManager, totalSize int64, matchETag string, off int64, dst []byte) error {
	var minGen uint64
	var lastErr error
	rangeHeader := fmt.Sprintf("bytes=%d-%d", off, off+int64(len(dst))-1)

	for attempt := 0; attempt <= p.maxRetries; attempt++ {
		if attempt > 0 {
			if err := p.sleepBackoff(ctx, attempt-1); err != nil {
				return err
			}
		}
		dlURL, gen, err := urlMgr.get(ctx, minGen)
		if err != nil {
			return fmt.Errorf("range at %d url: %w", off, err)
		}

		rctx, cancel := context.WithTimeout(ctx, p.partTimeout)
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, dlURL, nil)
		if err != nil {
			cancel()
			return fmt.Errorf("range at %d request: %w", off, err)
		}
		req.Header.Set("Range", rangeHeader)
		if matchETag != "" {
			req.Header.Set("If-Match", matchETag)
		}

		resp, err := p.httpClient.Do(req)
		if err != nil {
			cancel()
			lastErr = fmt.Errorf("range at %d: %w", off, err)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}

		if resp.StatusCode == http.StatusPreconditionFailed {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			return ErrVersionChanged
		}
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			minGen = gen
			lastErr = fmt.Errorf("range at %d: storage returned HTTP %d", off, resp.StatusCode)
			continue
		}
		if isRetryableHTTPStatus(resp.StatusCode) {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("range at %d: storage returned HTTP %d", off, resp.StatusCode)
			continue
		}
		fullBodyOK := resp.StatusCode == http.StatusOK && off == 0 && int64(len(dst)) == totalSize
		if resp.StatusCode != http.StatusPartialContent && !fullBodyOK {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			return fmt.Errorf("range at %d: unexpected HTTP %d", off, resp.StatusCode)
		}
		if respETag := resp.Header.Get("ETag"); matchETag != "" && respETag != "" && respETag != matchETag {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			return ErrVersionChanged
		}

		_, rerr := io.ReadFull(resp.Body, dst)
		_ = resp.Body.Close()
		cancel()
		if rerr != nil {
			lastErr = fmt.Errorf("range at %d: %w", off, rerr)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		return nil
	}
	return lastErr
}

// downloadURLManager coordinates OP_DOWNLOAD URL renewal across concurrent
// range workers using singleflight so workers never stampede api-grpc when a
// presigned URL nears expiry or returns 403 (BF-5).
type downloadURLManager struct {
	p       *PresignedBlob
	path    string
	backend string

	mu         sync.Mutex
	url        string
	expires    time.Time
	gen        uint64
	refreshing bool
	waitCh     chan struct{}
	lastErr    error
}

func (m *downloadURLManager) get(ctx context.Context, minGen uint64) (string, uint64, error) {
	for {
		m.mu.Lock()
		fresh := m.url != "" && m.gen > minGen && (m.expires.IsZero() || m.p.now().Before(m.expires.Add(-m.p.renewBefore)))
		if fresh {
			u, g := m.url, m.gen
			m.mu.Unlock()
			return u, g, nil
		}
		if m.refreshing {
			ch := m.waitCh
			m.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				return "", 0, ctx.Err()
			}
			m.mu.Lock()
			if m.lastErr != nil && (m.url == "" || m.gen <= minGen) {
				err := m.lastErr
				m.mu.Unlock()
				return "", 0, err
			}
			m.mu.Unlock()
			continue
		}

		// This worker becomes the singleflight leader for the refresh.
		ch := make(chan struct{})
		m.refreshing = true
		m.waitCh = ch
		m.mu.Unlock()

		resp, err := m.p.presignRPC(ctx, &hostdv1.PresignSnapshotRequest{
			Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
			BlobPath: m.path,
			Backend:  m.backend,
		})

		m.mu.Lock()
		if err == nil && resp.GetDownloadUrl() == "" {
			err = errors.New("presign download returned empty url")
		}
		if err == nil {
			m.url = resp.DownloadUrl
			if resp.ExpiresUnix > 0 {
				m.expires = time.Unix(resp.ExpiresUnix, 0)
			} else {
				m.expires = time.Time{}
			}
			m.gen++
			m.lastErr = nil
		} else {
			m.lastErr = err
		}
		u, g := m.url, m.gen
		m.refreshing = false
		close(ch)
		m.mu.Unlock()

		if err != nil {
			return "", 0, err
		}
		return u, g, nil
	}
}

func (p *PresignedBlob) sleepBackoff(ctx context.Context, retryIdx int) error {
	d := p.retryBaseDelay << retryIdx
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func isRetryableHTTPStatus(code int) bool {
	return code >= 500 || code == http.StatusTooManyRequests || code == http.StatusRequestTimeout
}
