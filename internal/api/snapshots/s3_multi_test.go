package snapshots

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// fakeS3Server implements the S3 REST API subset used by S3BlobStore and
// presigned upload/download HTTP requests.
type fakeS3Server struct {
	mu      sync.Mutex
	objects map[string]fakeS3Object
	uploads map[string]*fakeS3Upload
	seq     int
	aborted map[string]bool
	srv     *httptest.Server
}

type fakeS3Object struct {
	data []byte
	etag string
	meta map[string]string
	sse  string
}

type fakeS3Upload struct {
	key   string
	meta  map[string]string
	sse   string
	parts map[int32]fakeS3Part
}

type fakeS3Part struct {
	data []byte
	etag string
}

func newFakeS3Server(t *testing.T) *fakeS3Server {
	t.Helper()
	f := &fakeS3Server{
		objects: map[string]fakeS3Object{},
		uploads: map[string]*fakeS3Upload{},
		aborted: map[string]bool{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeS3Server) newStore(t *testing.T, bucket string, partSize int64) *S3BlobStore {
	t.Helper()
	awsCfg := aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", ""),
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(f.srv.URL)
		o.UsePathStyle = true
	})
	st, err := NewS3BlobStoreWithClients(client, s3.NewPresignClient(client), S3Config{
		Bucket:   bucket,
		PartSize: partSize,
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *fakeS3Server) handle(w http.ResponseWriter, r *http.Request) {
	// Path-style URL: /<bucket>/<key...>
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	slash := strings.IndexByte(trimmed, '/')
	if slash < 0 {
		http.Error(w, "missing key", http.StatusBadRequest)
		return
	}
	key := trimmed[slash+1:]
	q := r.URL.Query()

	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.mu.Lock()
		f.seq++
		uid := fmt.Sprintf("upload-%d", f.seq)
		meta := map[string]string{}
		for hk, hv := range r.Header {
			lk := strings.ToLower(hk)
			if strings.HasPrefix(lk, "x-amz-meta-") && len(hv) > 0 {
				meta[strings.TrimPrefix(lk, "x-amz-meta-")] = hv[0]
			}
		}
		f.uploads[uid] = &fakeS3Upload{
			key:   key,
			meta:  meta,
			sse:   r.Header.Get("x-amz-server-side-encryption"),
			parts: map[int32]fakeS3Part{},
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, key, uid)

	case r.Method == http.MethodPut && q.Get("uploadId") != "" && q.Get("partNumber") != "":
		uid := q.Get("uploadId")
		pn, err := strconv.Atoi(q.Get("partNumber"))
		if err != nil || pn < 1 {
			http.Error(w, "bad partNumber", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		sum := md5.Sum(body)
		etag := `"` + hex.EncodeToString(sum[:]) + `"`
		f.mu.Lock()
		up, ok := f.uploads[uid]
		if !ok || up.key != key {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchUpload</Code><Message>not found</Message></Error>`))
			return
		}
		up.parts[int32(pn)] = fakeS3Part{data: body, etag: etag}
		f.mu.Unlock()
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)

	case r.Method == http.MethodPost && q.Get("uploadId") != "":
		uid := q.Get("uploadId")
		var req struct {
			Parts []struct {
				PartNumber int32  `xml:"PartNumber"`
				ETag       string `xml:"ETag"`
			} `xml:"Part"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		up, ok := f.uploads[uid]
		if !ok || up.key != key {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchUpload</Code><Message>not found</Message></Error>`))
			return
		}
		var assembled bytes.Buffer
		for _, p := range req.Parts {
			stored, ok := up.parts[p.PartNumber]
			if !ok || stored.etag != p.ETag {
				f.mu.Unlock()
				http.Error(w, "part mismatch", http.StatusBadRequest)
				return
			}
			assembled.Write(stored.data)
		}
		data := assembled.Bytes()
		sum := md5.Sum(data)
		etag := fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(sum[:]), len(req.Parts))
		f.objects[key] = fakeS3Object{data: data, etag: etag, meta: up.meta, sse: up.sse}
		delete(f.uploads, uid)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprintf(w, `<CompleteMultipartUploadResult><Bucket>b</Bucket><Key>%s</Key><ETag>%s</ETag></CompleteMultipartUploadResult>`, key, etag)

	case r.Method == http.MethodDelete && q.Get("uploadId") != "":
		uid := q.Get("uploadId")
		f.mu.Lock()
		_, ok := f.uploads[uid]
		delete(f.uploads, uid)
		f.aborted[uid] = true
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchUpload</Code><Message>not found</Message></Error>`))
			return
		}
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodHead:
		f.mu.Lock()
		obj, ok := f.objects[key]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
		w.Header().Set("ETag", obj.etag)
		w.WriteHeader(http.StatusOK)

	case r.Method == http.MethodGet:
		f.mu.Lock()
		obj, ok := f.objects[key]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>not found</Message></Error>`))
			return
		}
		if im := r.Header.Get("If-Match"); im != "" && im != obj.etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set("ETag", obj.etag)
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			if end >= len(obj.data) {
				end = len(obj.data) - 1
			}
			slice := obj.data[start : end+1]
			w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(slice)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(obj.data)

	case r.Method == http.MethodDelete:
		f.mu.Lock()
		_, existed := f.objects[key]
		delete(f.objects, key)
		f.mu.Unlock()
		if !existed {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>not found</Message></Error>`))
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "unhandled", http.StatusMethodNotAllowed)
	}
}

func TestS3BlobStoreMultipartLifecycleAndDelete(t *testing.T) {
	ctx := context.Background()
	fs3 := newFakeS3Server(t)
	store := fs3.newStore(t, "repose-snapshots-test", DefaultPartSizeBytes)

	blobPath := "01900000-0000-7000-8000-000000000001/01900000-0000-7000-8000-000000000002/2026-12-17T12-00-00.000000Z.img.zst"
	initResp, err := store.Presign(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: blobPath,
		Metadata: map[string]string{"guest_id": "g1", "reason": "manual"},
	})
	if err != nil {
		t.Fatalf("OP_UPLOAD_INIT: %v", err)
	}
	if initResp.UploadId == "" || initResp.PartSizeBytes != DefaultPartSizeBytes {
		t.Fatalf("unexpected init resp: %+v", initResp)
	}
	if len(initResp.PartUrls) != int(DefaultInitPartCount) {
		t.Fatalf("part_urls len = %d, want %d", len(initResp.PartUrls), DefaultInitPartCount)
	}
	if !strings.Contains(initResp.PartUrls[0].Url, "X-Amz-Signature=") {
		t.Fatalf("part url not SigV4 presigned: %s", initResp.PartUrls[0].Url)
	}

	// OP_UPLOAD_PARTS caps at 64.
	partsResp, err := store.Presign(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  blobPath,
		UploadId:  initResp.UploadId,
		StartPart: 33,
		PartCount: 200,
	})
	if err != nil {
		t.Fatalf("OP_UPLOAD_PARTS: %v", err)
	}
	if len(partsResp.PartUrls) != int(MaxPartsPerRPC) || partsResp.PartUrls[0].PartNumber != 33 {
		t.Fatalf("unexpected parts batch: len=%d first=%d", len(partsResp.PartUrls), partsResp.PartUrls[0].PartNumber)
	}

	// Upload two parts directly to the SigV4 presigned URLs.
	p1Data := bytes.Repeat([]byte("A"), 64*1024)
	p2Data := bytes.Repeat([]byte("B"), 32*1024)
	var completed []*hostdv1.CompletedPart
	for i, data := range [][]byte{p1Data, p2Data} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, initResp.PartUrls[i].Url, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT part %d: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT part %d status = %d", i+1, resp.StatusCode)
		}
		completed = append(completed, &hostdv1.CompletedPart{
			PartNumber: int32(i + 1),
			Etag:       resp.Header.Get("ETag"),
		})
	}

	// Pass parts out of order to confirm server-side ascending sort before CompleteMultipartUpload.
	compResp, err := store.Presign(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE,
		BlobPath: blobPath,
		UploadId: initResp.UploadId,
		Parts:    []*hostdv1.CompletedPart{completed[1], completed[0]},
	})
	if err != nil {
		t.Fatalf("OP_UPLOAD_COMPLETE: %v", err)
	}
	if compResp.Version == "" || compResp.Backend != BackendS3 {
		t.Fatalf("unexpected complete resp: %+v", compResp)
	}

	// Confirm AES256 SSE and metadata landed on S3.
	fs3.mu.Lock()
	obj := fs3.objects[blobPath]
	fs3.mu.Unlock()
	if obj.sse != "AES256" {
		t.Fatalf("SSE = %q, want AES256", obj.sse)
	}
	if obj.meta["guest_id"] != "g1" || obj.meta["reason"] != "manual" {
		t.Fatalf("metadata = %+v", obj.meta)
	}

	// OP_STAT returns exact size and ETag.
	statResp, err := store.Presign(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: blobPath,
	})
	if err != nil {
		t.Fatalf("OP_STAT: %v", err)
	}
	if !statResp.Exists || statResp.SizeBytes != int64(len(p1Data)+len(p2Data)) || statResp.Version != compResp.Version || statResp.Backend != BackendS3 {
		t.Fatalf("unexpected stat resp: %+v", statResp)
	}

	// OP_DOWNLOAD mints working SigV4 GET URL.
	dlResp, err := store.Presign(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: blobPath,
	})
	if err != nil {
		t.Fatalf("OP_DOWNLOAD: %v", err)
	}
	getResp, err := http.Get(dlResp.DownloadUrl)
	if err != nil {
		t.Fatalf("GET presigned url: %v", err)
	}
	gotBytes, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if !bytes.Equal(gotBytes, append(p1Data, p2Data...)) {
		t.Fatalf("downloaded bytes mismatch: got %d bytes", len(gotBytes))
	}

	// Delete removes object; deleting again (missing key) returns nil.
	if err := store.Delete(ctx, blobPath); err != nil {
		t.Fatalf("Delete existing: %v", err)
	}
	if err := store.Delete(ctx, blobPath); err != nil {
		t.Fatalf("Delete missing should be nil, got: %v", err)
	}
	statAfter, err := store.Stat(ctx, blobPath)
	if err != nil || statAfter.Exists {
		t.Fatalf("stat after delete: %+v %v", statAfter, err)
	}

	// OP_UPLOAD_ABORT cleans up an open upload and is idempotent.
	abInit, err := store.UploadInit(ctx, blobPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UploadAbort(ctx, blobPath, abInit.UploadId); err != nil {
		t.Fatalf("UploadAbort: %v", err)
	}
	if _, err := store.UploadAbort(ctx, blobPath, abInit.UploadId); err != nil {
		t.Fatalf("UploadAbort repeat should be idempotent: %v", err)
	}
}

func TestS3BlobStoreSSEPoliciesAndStaticCreds(t *testing.T) {
	ctx := context.Background()
	fs3 := newFakeS3Server(t)

	newWithCfg := func(cfg S3Config) *S3BlobStore {
		t.Helper()
		awsCfg := aws.Config{
			Region:      "us-east-1",
			Credentials: credentials.NewStaticCredentialsProvider("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", ""),
		}
		client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(fs3.srv.URL)
			o.UsePathStyle = true
		})
		st, err := NewS3BlobStoreWithClients(client, s3.NewPresignClient(client), cfg)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	cases := []struct {
		name    string
		store   *S3BlobStore
		wantSSE string
	}{
		{
			name:    "native_aws_s3_sends_aes256",
			store:   newWithCfg(S3Config{Bucket: "b"}),
			wantSSE: "AES256",
		},
		{
			name:    "custom_endpoint_omits_sse_by_default",
			store:   newWithCfg(S3Config{Bucket: "b", Endpoint: fs3.srv.URL}),
			wantSSE: "",
		},
		{
			name:    "custom_endpoint_force_sse_sends_aes256",
			store:   newWithCfg(S3Config{Bucket: "b", Endpoint: fs3.srv.URL, ForceSSE: true}),
			wantSSE: "AES256",
		},
		{
			name:    "native_aws_s3_disable_sse_omits_sse",
			store:   newWithCfg(S3Config{Bucket: "b", DisableSSE: true}),
			wantSSE: "",
		},
		{
			name:    "disable_sse_wins_over_force_sse",
			store:   newWithCfg(S3Config{Bucket: "b", Endpoint: fs3.srv.URL, DisableSSE: true, ForceSSE: true}),
			wantSSE: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := "p/" + tc.name + ".img.zst"
			initResp, err := tc.store.UploadInit(ctx, path, nil)
			if err != nil {
				t.Fatalf("UploadInit: %v", err)
			}
			fs3.mu.Lock()
			up := fs3.uploads[initResp.UploadId]
			fs3.mu.Unlock()
			if up == nil {
				t.Fatalf("upload %s not recorded", initResp.UploadId)
			}
			if up.sse != tc.wantSSE {
				t.Fatalf("x-amz-server-side-encryption = %q, want %q", up.sse, tc.wantSSE)
			}
			if _, err := tc.store.UploadAbort(ctx, path, initResp.UploadId); err != nil {
				t.Fatalf("UploadAbort: %v", err)
			}
		})
	}

	// Verify NewS3BlobStoreWithStaticCreds uses static credentials + custom httpClient
	// and omits SSE on custom endpoints by default.
	var customClientUsed bool
	customClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			customClientUsed = true
			return http.DefaultTransport.RoundTrip(r)
		}),
	}
	staticStore, err := NewS3BlobStoreWithStaticCreds(ctx, S3Config{
		Bucket:   "byo-bucket",
		Region:   "auto",
		Endpoint: fs3.srv.URL,
	}, "TESTACCESSKEY", "TESTSECRETKEY", customClient)
	if err != nil {
		t.Fatalf("NewS3BlobStoreWithStaticCreds: %v", err)
	}
	initResp, err := staticStore.UploadInit(ctx, "p/static.img.zst", nil)
	if err != nil {
		t.Fatalf("static UploadInit: %v", err)
	}
	if !customClientUsed {
		t.Fatal("expected custom httpClient to be used")
	}
	fs3.mu.Lock()
	up := fs3.uploads[initResp.UploadId]
	fs3.mu.Unlock()
	if up == nil || up.sse != "" {
		t.Fatalf("static custom endpoint SSE = %q, want empty", up.sse)
	}
	if _, err := staticStore.UploadAbort(ctx, "p/static.img.zst", initResp.UploadId); err != nil {
		t.Fatalf("static UploadAbort: %v", err)
	}

	// Empty creds rejected.
	if _, err := NewS3BlobStoreWithStaticCreds(ctx, S3Config{Bucket: "b"}, "", "sec", nil); err == nil {
		t.Fatal("expected error for empty access key")
	}
	if _, err := NewS3BlobStoreWithStaticCreds(ctx, S3Config{Bucket: "b"}, "ak", "", nil); err == nil {
		t.Fatal("expected error for empty secret key")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3BlobStorePrefixAppliedToAllOperations(t *testing.T) {
	ctx := context.Background()
	fs3 := newFakeS3Server(t)

	st, err := NewS3BlobStoreWithStaticCreds(ctx, S3Config{
		Bucket:   "byo-bucket",
		Region:   "us-east-1",
		Endpoint: fs3.srv.URL,
		Prefix:   "/tenant-a/snapshots/",
	}, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", nil)
	if err != nil {
		t.Fatalf("NewS3BlobStoreWithStaticCreds: %v", err)
	}

	relPath := "01900000-0000-7000-8000-000000000001/packs/01900000000070008000000000000099.pack"
	wantKey := "tenant-a/snapshots/" + relPath

	// UploadInit + UploadParts
	initResp, err := st.UploadInit(ctx, relPath, map[string]string{"kind": "pack"})
	if err != nil {
		t.Fatalf("UploadInit: %v", err)
	}
	if !strings.Contains(initResp.PartUrls[0].Url, "/byo-bucket/"+wantKey) {
		t.Fatalf("init part url missing prefix: %s", initResp.PartUrls[0].Url)
	}
	partsResp, err := st.UploadParts(ctx, relPath, initResp.UploadId, 2, 1)
	if err != nil {
		t.Fatalf("UploadParts: %v", err)
	}
	if !strings.Contains(partsResp.PartUrls[0].Url, "/byo-bucket/"+wantKey) {
		t.Fatalf("parts url missing prefix: %s", partsResp.PartUrls[0].Url)
	}

	// Upload part 1 & complete
	payload := []byte("prefixed-pack-data")
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, initResp.PartUrls[0].Url, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT part 1: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT part 1 status = %d", resp.StatusCode)
	}
	if _, err := st.UploadComplete(ctx, relPath, initResp.UploadId, []*hostdv1.CompletedPart{{PartNumber: 1, Etag: resp.Header.Get("ETag")}}); err != nil {
		t.Fatalf("UploadComplete: %v", err)
	}

	// Confirm object stored under prefixed key only (never unprefixed).
	fs3.mu.Lock()
	_, hasPrefixed := fs3.objects[wantKey]
	_, hasRaw := fs3.objects[relPath]
	fs3.mu.Unlock()
	if !hasPrefixed || hasRaw {
		t.Fatalf("objects prefixed=%v raw=%v, want true/false", hasPrefixed, hasRaw)
	}

	// Stat
	stat, err := st.Stat(ctx, relPath)
	if err != nil || !stat.Exists || stat.SizeBytes != int64(len(payload)) {
		t.Fatalf("Stat = %+v %v", stat, err)
	}

	// PresignDownload
	dlURL, _, _, err := st.PresignDownload(ctx, relPath, "")
	if err != nil {
		t.Fatalf("PresignDownload: %v", err)
	}
	if !strings.Contains(dlURL, "/byo-bucket/"+wantKey) {
		t.Fatalf("download url missing prefix: %s", dlURL)
	}
	getResp, err := http.Get(dlURL)
	if err != nil {
		t.Fatalf("GET download url: %v", err)
	}
	got, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded %q, want %q", got, payload)
	}

	// Delete
	if err := st.Delete(ctx, relPath); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	statAfter, err := st.Stat(ctx, relPath)
	if err != nil || statAfter.Exists {
		t.Fatalf("Stat after delete = %+v %v, want missing", statAfter, err)
	}

	// UploadAbort with prefix
	abInit, err := st.UploadInit(ctx, relPath, nil)
	if err != nil {
		t.Fatalf("UploadInit for abort: %v", err)
	}
	if _, err := st.UploadAbort(ctx, relPath, abInit.UploadId); err != nil {
		t.Fatalf("UploadAbort: %v", err)
	}
	fs3.mu.Lock()
	aborted := fs3.aborted[abInit.UploadId]
	fs3.mu.Unlock()
	if !aborted {
		t.Fatal("expected prefixed upload to be aborted")
	}
}

type fakeAzureCred struct{}

func (fakeAzureCred) GetToken(_ context.Context, _ policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "fake-entra-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestAzureBlobUserDelegationSAS(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		udkCalls int
		blobs    = map[string][]byte{"p/s.img.zst": []byte("legacy-azure-bytes")}
	)
	udkKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method == http.MethodPost && q.Get("restype") == "service" && q.Get("comp") == "userdelegationkey" {
			mu.Lock()
			udkCalls++
			mu.Unlock()
			start := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
			exp := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<UserDelegationKey>
  <SignedOid>11111111-1111-1111-1111-111111111111</SignedOid>
  <SignedTid>22222222-2222-2222-2222-222222222222</SignedTid>
  <SignedStart>%s</SignedStart>
  <SignedExpiry>%s</SignedExpiry>
  <SignedService>b</SignedService>
  <SignedVersion>2023-11-03</SignedVersion>
  <Value>%s</Value>
</UserDelegationKey>`, start, exp, udkKey)
			return
		}
		// /<container>/<blob...>
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		slash := strings.IndexByte(trimmed, '/')
		if slash < 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		key := trimmed[slash+1:]
		mu.Lock()
		data, ok := blobs[key]
		mu.Unlock()
		switch r.Method {
		case http.MethodHead:
			if !ok {
				w.Header().Set("x-ms-error-code", "BlobNotFound")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Header().Set("ETag", `"0x8DTEST"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			if !ok {
				w.Header().Set("x-ms-error-code", "BlobNotFound")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			mu.Lock()
			delete(blobs, key)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	client, err := azblob.NewClient(srv.URL, fakeAzureCred{}, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: srv.Client()},
	})
	if err != nil {
		t.Fatal(err)
	}
	az := newAzureBlobWithClient(client, "repose-snapshots")

	st, err := az.Stat(ctx, "p/s.img.zst")
	if err != nil || !st.Exists || st.SizeBytes != 18 || st.Version != `"0x8DTEST"` || st.Backend != BackendAzure {
		t.Fatalf("Stat existing: %+v %v", st, err)
	}
	stMiss, err := az.Stat(ctx, "p/missing.img.zst")
	if err != nil || stMiss.Exists {
		t.Fatalf("Stat missing: %+v %v", stMiss, err)
	}

	sasURL1, exp1, backend1, err := az.PresignDownload(ctx, "p/s.img.zst")
	if err != nil {
		t.Fatalf("PresignDownload 1: %v", err)
	}
	if backend1 != BackendAzure || exp1 <= time.Now().Unix() {
		t.Fatalf("unexpected metadata: backend=%q exp=%d", backend1, exp1)
	}
	parsed, err := url.Parse(sasURL1)
	if err != nil {
		t.Fatalf("parse sas url: %v", err)
	}
	qp := parsed.Query()
	if qp.Get("sp") != "r" {
		t.Fatalf("SAS permissions = %q, want read-only 'r'", qp.Get("sp"))
	}
	if qp.Get("spr") != "https" {
		t.Fatalf("SAS protocol = %q, want https", qp.Get("spr"))
	}
	if qp.Get("sr") != "b" {
		t.Fatalf("SAS resource = %q, want single blob 'b'", qp.Get("sr"))
	}
	if qp.Get("skoid") == "" || qp.Get("sig") == "" {
		t.Fatalf("SAS missing user delegation fields: %s", sasURL1)
	}

	// Second mint reuses cached User Delegation Key without another HTTP call.
	if _, _, _, err := az.PresignDownload(ctx, "p/s.img.zst"); err != nil {
		t.Fatalf("PresignDownload 2: %v", err)
	}
	mu.Lock()
	gotUDKCalls := udkCalls
	mu.Unlock()
	if gotUDKCalls != 1 {
		t.Fatalf("expected 1 UDK fetch (cached), got %d", gotUDKCalls)
	}

	// Delete removes blob and ignores missing blob.
	if err := az.Delete(ctx, "p/s.img.zst"); err != nil {
		t.Fatalf("Delete existing: %v", err)
	}
	if err := az.Delete(ctx, "p/s.img.zst"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}
}

type fakeFallbackBlob struct {
	mu      sync.Mutex
	objects map[string]BlobStat
	deleted []string
	failDel error
}

func (f *fakeFallbackBlob) Stat(_ context.Context, path string) (BlobStat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.objects[path]
	if !ok {
		return BlobStat{}, nil
	}
	return st, nil
}

func (f *fakeFallbackBlob) PresignDownload(_ context.Context, path string) (string, int64, string, error) {
	return "https://azure-fallback.example/repose-snapshots/" + path + "?sp=r&sig=fake", time.Now().Add(15 * time.Minute).Unix(), BackendAzure, nil
}

func (f *fakeFallbackBlob) Delete(_ context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDel != nil {
		return f.failDel
	}
	f.deleted = append(f.deleted, path)
	delete(f.objects, path)
	return nil
}

func TestMultiBlobStoreFallbackReadAndDualDelete(t *testing.T) {
	ctx := context.Background()
	fs3 := newFakeS3Server(t)
	s3Store := fs3.newStore(t, "repose-snapshots-test", DefaultPartSizeBytes)

	s3Key := "01900000-0000-7000-8000-000000000001/2026-12-17T10-00-00.000000Z.img.zst"
	azKey := "01900000-0000-7000-8000-000000000001/2026-12-16T10-00-00.000000Z.img.zst"
	bothKey := "01900000-0000-7000-8000-000000000001/2026-12-15T10-00-00.000000Z.img.zst"

	fs3.mu.Lock()
	fs3.objects[s3Key] = fakeS3Object{data: []byte("s3-only"), etag: `"etag-s3"`}
	fs3.objects[bothKey] = fakeS3Object{data: []byte("in-both-s3"), etag: `"etag-both-s3"`}
	fs3.mu.Unlock()

	fb := &fakeFallbackBlob{
		objects: map[string]BlobStat{
			azKey:   {Exists: true, SizeBytes: 12, Version: `"etag-az"`, Backend: BackendAzure},
			bothKey: {Exists: true, SizeBytes: 10, Version: `"etag-both-az"`, Backend: BackendAzure},
		},
	}
	multi := NewMultiBlobStore(s3Store, fb)

	// Stat prefers S3 when present in both, falls back to Azure when absent in S3.
	stBoth, err := multi.Stat(ctx, bothKey)
	if err != nil || !stBoth.Exists || stBoth.Backend != BackendS3 {
		t.Fatalf("Stat both = %+v %v, want S3", stBoth, err)
	}
	stAz, err := multi.Stat(ctx, azKey)
	if err != nil || !stAz.Exists || stAz.Backend != BackendAzure || stAz.Version != `"etag-az"` {
		t.Fatalf("Stat azure-only = %+v %v", stAz, err)
	}

	// Download auto routes S3 -> S3, Azure-only -> Azure SAS, missing -> ErrBlobNotFound.
	dlS3, _, bS3, err := multi.PresignDownload(ctx, s3Key, "")
	if err != nil || bS3 != BackendS3 || !strings.Contains(dlS3, fs3.srv.URL) {
		t.Fatalf("download s3Key: url=%q backend=%q err=%v", dlS3, bS3, err)
	}
	dlAz, _, bAz, err := multi.PresignDownload(ctx, azKey, "")
	if err != nil || bAz != BackendAzure || !strings.Contains(dlAz, "azure-fallback.example") {
		t.Fatalf("download azKey: url=%q backend=%q err=%v", dlAz, bAz, err)
	}
	if _, _, _, err := multi.PresignDownload(ctx, "01900000-0000-7000-8000-000000000001/2026-01-01T00-00-00.000000Z.img.zst", ""); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("download missing: err = %v, want ErrBlobNotFound", err)
	}

	// Dual delete cleans up across both stores cleanly.
	if err := multi.Delete(ctx, bothKey); err != nil {
		t.Fatalf("Delete bothKey: %v", err)
	}
	if err := multi.Delete(ctx, azKey); err != nil {
		t.Fatalf("Delete azKey: %v", err)
	}
	if st, err := multi.Stat(ctx, bothKey); err != nil || st.Exists {
		t.Fatalf("bothKey still exists after dual delete: %+v %v", st, err)
	}
	if st, err := multi.Stat(ctx, azKey); err != nil || st.Exists {
		t.Fatalf("azKey still exists after dual delete: %+v %v", st, err)
	}

	// If fallback delete fails, MultiBlobStore returns error so retention retries.
	fb.failDel = errors.New("azure 500")
	if err := multi.Delete(ctx, s3Key); err == nil {
		t.Fatal("expected error when fallback delete fails")
	}
}

func TestExpiryWorksWithMultiBlobStore(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	fs3 := newFakeS3Server(t)
	s3Store := fs3.newStore(t, "repose-snapshots-test", DefaultPartSizeBytes)
	fb := &fakeFallbackBlob{objects: map[string]BlobStat{}}
	multi := NewMultiBlobStore(s3Store, fb)

	uid := store.NewID()
	pid := store.NewID()
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", uid, "u"+uid.String()[24:]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes) values ($1, $2, $3, $3, 'large', 'running', 1)", pid, uid, "p"+pid.String()[24:]); err != nil {
		t.Fatal(err)
	}

	oldID := store.NewID()
	oldPath := uid.String() + "/" + pid.String() + "/2026-12-01T00-00-00.000000Z.img.zst"
	newID := store.NewID()
	newPath := uid.String() + "/" + pid.String() + "/2026-12-17T00-00-00.000000Z.img.zst"

	fs3.mu.Lock()
	fs3.objects[oldPath] = fakeS3Object{data: []byte("old-s3"), etag: `"e1"`}
	fs3.objects[newPath] = fakeS3Object{data: []byte("new-s3"), etag: `"e2"`}
	fs3.mu.Unlock()
	fb.objects[oldPath] = BlobStat{Exists: true, SizeBytes: 6, Version: `"e1-az"`, Backend: BackendAzure}

	for _, s := range []struct {
		id   uuid.UUID
		path string
		age  time.Duration
	}{
		{oldID, oldPath, 10 * 24 * time.Hour},
		{newID, newPath, time.Hour},
	} {
		if _, err := pool.Exec(ctx, "insert into snapshots (id, project_id, blob_path, bytes, reason, taken_at) values ($1, $2, $3, 6, 'scheduled', $4)", s.id, pid, s.path, time.Now().Add(-s.age)); err != nil {
			t.Fatal(err)
		}
	}

	exp := New(pool, multi, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	deleted, err := exp.Once(ctx)
	if err != nil {
		t.Fatalf("Expiry.Once: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != oldID {
		t.Fatalf("deleted = %v, want [%s]", deleted, oldID)
	}
	if st, _ := multi.Stat(ctx, oldPath); st.Exists {
		t.Fatal("expired snapshot still present in S3 or Azure fallback")
	}
	if st, _ := multi.Stat(ctx, newPath); !st.Exists {
		t.Fatal("fresh snapshot was unexpectedly deleted")
	}
}
