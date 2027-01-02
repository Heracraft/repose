package snapshots

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/kv"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
)

// byoFakeS3Server implements the minimal path-style S3 HTTP surface used by
// S3BlobStore and BYOManager.Probe (CreateMultipartUpload, UploadPart,
// CompleteMultipartUpload, AbortMultipartUpload, HeadObject, GetObject,
// DeleteObject).
type byoFakeS3Server struct {
	srv *httptest.Server

	mu            sync.Mutex
	objects       map[string][]byte
	uploads       map[string]*byoFakeS3Upload
	seq           int
	failAllStatus int
	failDelete    bool
	lastSSEHeader string
}

type byoFakeS3Upload struct {
	key   string
	parts map[int][]byte
}

func newBYOFakeS3Server(t *testing.T) *byoFakeS3Server {
	t.Helper()
	f := &byoFakeS3Server{
		objects: make(map[string][]byte),
		uploads: make(map[string]*byoFakeS3Upload),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *byoFakeS3Server) URL() string { return f.srv.URL }

func (f *byoFakeS3Server) setFailStatus(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failAllStatus = code
}

func (f *byoFakeS3Server) objectCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.objects)
}

func (f *byoFakeS3Server) putObjectDirect(bucket, key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[bucket+"/"+strings.TrimLeft(key, "/")] = append([]byte(nil), data...)
}

func (f *byoFakeS3Server) hasObject(bucket, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[bucket+"/"+strings.TrimLeft(key, "/")]
	return ok
}

func (f *byoFakeS3Server) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	failCode := f.failAllStatus
	failDel := f.failDelete
	f.mu.Unlock()

	if failCode != 0 {
		w.WriteHeader(failCode)
		_, _ = fmt.Fprintf(w, `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
		return
	}

	fullKey := strings.TrimLeft(r.URL.Path, "/")
	q := r.URL.Query()

	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.mu.Lock()
		f.seq++
		uid := fmt.Sprintf("up-%d", f.seq)
		f.uploads[uid] = &byoFakeS3Upload{key: fullKey, parts: make(map[int][]byte)}
		f.lastSSEHeader = r.Header.Get("x-amz-server-side-encryption")
		f.mu.Unlock()
		bucket, key, _ := strings.Cut(fullKey, "/")
		type initResp struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			Bucket   string   `xml:"Bucket"`
			Key      string   `xml:"Key"`
			UploadId string   `xml:"UploadId"`
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(initResp{Bucket: bucket, Key: key, UploadId: uid})

	case r.Method == http.MethodPut && q.Get("uploadId") != "" && q.Get("partNumber") != "":
		uid := q.Get("uploadId")
		pn, err := strconv.Atoi(q.Get("partNumber"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		sum := md5.Sum(body)
		etag := `"` + hex.EncodeToString(sum[:]) + `"`
		f.mu.Lock()
		up, ok := f.uploads[uid]
		if ok {
			up.parts[pn] = body
		}
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)

	case r.Method == http.MethodPost && q.Get("uploadId") != "":
		uid := q.Get("uploadId")
		f.mu.Lock()
		up, ok := f.uploads[uid]
		if !ok {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var nums []int
		for n := range up.parts {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		var buf bytes.Buffer
		for _, n := range nums {
			buf.Write(up.parts[n])
		}
		f.objects[up.key] = buf.Bytes()
		delete(f.uploads, uid)
		f.mu.Unlock()
		sum := md5.Sum(buf.Bytes())
		etag := `"` + hex.EncodeToString(sum[:]) + `"`
		bucket, key, _ := strings.Cut(fullKey, "/")
		type compResp struct {
			XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
			Bucket  string   `xml:"Bucket"`
			Key     string   `xml:"Key"`
			ETag    string   `xml:"ETag"`
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(compResp{Bucket: bucket, Key: key, ETag: etag})

	case r.Method == http.MethodDelete && q.Get("uploadId") != "":
		uid := q.Get("uploadId")
		f.mu.Lock()
		delete(f.uploads, uid)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodHead:
		f.mu.Lock()
		data, ok := f.objects[fullKey]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		sum := md5.Sum(data)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
		w.WriteHeader(http.StatusOK)

	case r.Method == http.MethodGet:
		f.mu.Lock()
		data, ok := f.objects[fullKey]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)

	case r.Method == http.MethodDelete:
		if failDel {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.mu.Lock()
		delete(f.objects, fullKey)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

type countingKV struct {
	inner   secrets.KeyVault
	wraps   atomic.Int64
	unwraps atomic.Int64
}

func (c *countingKV) Wrap(ctx context.Context, dek []byte) ([]byte, string, error) {
	c.wraps.Add(1)
	return c.inner.Wrap(ctx, dek)
}

func (c *countingKV) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	c.unwraps.Add(1)
	return c.inner.Unwrap(ctx, wrapped, version)
}

func (c *countingKV) CurrentVersion(ctx context.Context) (string, error) {
	return c.inner.CurrentVersion(ctx)
}

func TestValidateBYOEndpointSSRF(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"https://123456.r2.cloudflarestorage.com", "https://123456.r2.cloudflarestorage.com"},
		{"https://s3.us-west-004.backblazeb2.com/", "https://s3.us-west-004.backblazeb2.com"},
		{"https://s3.example.com:9000", "https://s3.example.com:9000"},
	}
	for _, tc := range valid {
		got, err := ValidateBYOEndpoint(tc.in, false)
		if err != nil || got != tc.want {
			t.Errorf("ValidateBYOEndpoint(%q, false) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	invalid := []string{
		"http://s3.example.com",
		"ftp://s3.example.com",
		"https://user:pass@s3.example.com",
		"https://s3.example.com?foo=bar",
		"https://s3.example.com#frag",
		"https://localhost",
		"https://sub.localhost:9000",
		"https://127.0.0.1",
		"https://127.0.0.1:9000",
		"https://127.255.255.1",
		"https://[::1]",
		"https://169.254.169.254",
		"https://[fe80::1]",
		"https://10.0.0.1",
		"https://172.16.0.1",
		"https://192.168.1.10",
		"https://100.64.0.1",
		"https://168.63.129.16",
		"https://0.0.0.0",
		"https://[fc00::1]",
		"https://[::ffff:169.254.169.254]",
		"https://[ff02::1]",
	}
	for _, ep := range invalid {
		if got, err := ValidateBYOEndpoint(ep, false); err == nil {
			t.Errorf("ValidateBYOEndpoint(%q, false) succeeded with %q, want error", ep, got)
		}
	}

	// Test-only override allows loopback http for Go unit tests.
	if got, err := ValidateBYOEndpoint("http://127.0.0.1:9000/", true); err != nil || got != "http://127.0.0.1:9000" {
		t.Fatalf("ValidateBYOEndpoint loopback with test flag = (%q, %v)", got, err)
	}
}

func TestBYOHTTPClientBlocksLoopbackAndRedirect(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	client := newBYOHTTPClient(false)
	_, err := client.Get(ts.URL)
	if !errors.Is(err, ErrBYONonPublicAddress) {
		t.Fatalf("expected ErrBYONonPublicAddress dialing loopback, got %v", err)
	}

	if rerr := client.CheckRedirect(nil, nil); !errors.Is(rerr, ErrBYORedirect) {
		t.Fatalf("expected ErrBYORedirect from CheckRedirect, got %v", rerr)
	}
}

func TestAccessKeyHint(t *testing.T) {
	if got := AccessKeyHint("AKIAIOSFODNN7EXAMPLE"); got != "...MPLE" {
		t.Fatalf("AccessKeyHint long = %q, want ...MPLE", got)
	}
	if got := AccessKeyHint("1234"); got != "..." {
		t.Fatalf("AccessKeyHint short = %q, want ...", got)
	}
	if got := AccessKeyHint(""); got != "..." {
		t.Fatalf("AccessKeyHint empty = %q, want ...", got)
	}
}

func TestBYOManagerLifecycleProbeCacheAndSeal(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	ckv := &countingKV{inner: kv.New()}
	sec := secrets.New(pool, ckv)
	mgr := NewBYOManager(pool, sec, slog.Default())
	mgr.AllowPrivateEndpointsForTest = true

	fakeS3 := newBYOFakeS3Server(t)

	uid := store.NewID()
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, 'byouser')", uid); err != nil {
		t.Fatal(err)
	}
	hostReady := store.NewID()
	hostRetired := store.NewID()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, state, owner_account_id) values
		($1, 'mac-1', 'mac', 'ready', $3),
		($2, 'mac-old', 'mac', 'retired', $3)`, hostReady, hostRetired, uid); err != nil {
		t.Fatal(err)
	}

	// 1. Unconfigured returns db.ErrNotFound.
	if _, err := mgr.Get(ctx, uid); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("Get before upsert = %v, want db.ErrNotFound", err)
	}

	// 2. Upsert probes the bucket, seals creds, attaches active owned hosts only.
	cfg, err := mgr.Upsert(ctx, uid, BYOStoreInput{
		Bucket:          "my-snaps",
		Region:          "auto",
		Endpoint:        fakeS3.URL(),
		Prefix:          "/repose/prod/",
		AccessKeyID:     "AKIA000000000000ABCD",
		SecretAccessKey: "super-secret-key-value",
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if cfg.Bucket != "my-snaps" || cfg.Prefix != "repose/prod" || cfg.AccessKeyHint != "...ABCD" || !cfg.DisableSSE {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if fakeS3.objectCount() != 0 {
		t.Fatalf("probe left %d objects behind, want 0", fakeS3.objectCount())
	}

	// Verify DB ciphertexts are encrypted and do not contain plaintext keys.
	var akCT, skCT []byte
	if err := pool.QueryRow(ctx, "select access_key_ciphertext, secret_key_ciphertext from snapshot_stores where id = $1", cfg.ID).Scan(&akCT, &skCT); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(akCT, []byte("AKIA")) || bytes.Contains(skCT, []byte("super-secret")) {
		t.Fatal("plaintext key found in ciphertext columns")
	}

	// Verify active host attached and retired host NOT attached.
	var readyStore, retiredStore *uuid.UUID
	if err := pool.QueryRow(ctx, "select snapshot_store_id from hosts where id = $1", hostReady).Scan(&readyStore); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select snapshot_store_id from hosts where id = $1", hostRetired).Scan(&retiredStore); err != nil {
		t.Fatal(err)
	}
	if readyStore == nil || *readyStore != cfg.ID {
		t.Fatalf("ready host store = %v, want %s", readyStore, cfg.ID)
	}
	if retiredStore != nil {
		t.Fatalf("retired host store = %v, want nil", retiredStore)
	}

	// 3. OpenBlobStore hits cache without additional KMS unwraps.
	unwrapsBefore := ckv.unwraps.Load()
	st1, err := mgr.OpenBlobStore(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("OpenBlobStore #1: %v", err)
	}
	st2, err := mgr.OpenBlobStore(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("OpenBlobStore #2: %v", err)
	}
	if st1 != st2 {
		t.Fatal("expected cached *S3BlobStore pointer reuse")
	}
	if ckv.unwraps.Load() != unwrapsBefore {
		t.Fatalf("expected 0 KMS unwraps on cached OpenBlobStore, got %d", ckv.unwraps.Load()-unwrapsBefore)
	}

	// 4. PresignForStore + DeleteInStore work against fake S3 with prefix.
	fakeS3.putObjectDirect("my-snaps", "repose/prod/test/blob.img.zst", []byte("hello-snap"))
	statResp, err := mgr.PresignForStore(ctx, cfg.ID, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: "test/blob.img.zst",
	})
	if err != nil || !statResp.Exists || statResp.SizeBytes != 10 {
		t.Fatalf("PresignForStore STAT = (%+v, %v)", statResp, err)
	}
	if err := mgr.DeleteInStore(ctx, cfg.ID, "test/blob.img.zst"); err != nil {
		t.Fatalf("DeleteInStore: %v", err)
	}
	if fakeS3.hasObject("my-snaps", "repose/prod/test/blob.img.zst") {
		t.Fatal("expected DeleteInStore to delete prefixed object")
	}

	// 5. Updating metadata without re-sending credentials preserves existing creds.
	cfg2, err := mgr.Upsert(ctx, uid, BYOStoreInput{
		Bucket:   "my-snaps",
		Region:   "auto",
		Endpoint: fakeS3.URL(),
		Prefix:   "repose/v2",
	})
	if err != nil {
		t.Fatalf("Upsert update preserving creds: %v", err)
	}
	if cfg2.ID != cfg.ID || cfg2.Prefix != "repose/v2" || cfg2.AccessKeyHint != "...ABCD" {
		t.Fatalf("unexpected updated cfg: %+v", cfg2)
	}

	// 6. Test fails with ErrBYOProbeFailed when bucket returns 403.
	if err := mgr.Test(ctx, uid); err != nil {
		t.Fatalf("Test healthy: %v", err)
	}
	fakeS3.setFailStatus(http.StatusForbidden)
	if err := mgr.Test(ctx, uid); !errors.Is(err, ErrBYOProbeFailed) {
		t.Fatalf("Test 403 = %v, want ErrBYOProbeFailed", err)
	}
	fakeS3.setFailStatus(0)

	// 7. Delete detaches hosts and deletes snapshot_stores row without touching bucket objects.
	fakeS3.putObjectDirect("my-snaps", "repose/v2/keep-me.img.zst", []byte("keep"))
	if err := mgr.Delete(ctx, uid); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := mgr.Get(ctx, uid); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want db.ErrNotFound", err)
	}
	if err := pool.QueryRow(ctx, "select snapshot_store_id from hosts where id = $1", hostReady).Scan(&readyStore); err != nil {
		t.Fatal(err)
	}
	if readyStore != nil {
		t.Fatalf("expected host detached after Delete, got %v", readyStore)
	}
	if !fakeS3.hasObject("my-snaps", "repose/v2/keep-me.img.zst") {
		t.Fatal("Delete must NOT delete objects in the user's bucket")
	}
}

type fakeBYODeleter struct {
	mu      sync.Mutex
	deleted []string
}

func (f *fakeBYODeleter) DeleteInStore(_ context.Context, storeID uuid.UUID, blobPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, storeID.String()+":"+blobPath)
	return nil
}

type fakeHostDeleter struct {
	mu      sync.Mutex
	deleted []string
}

func (f *fakeHostDeleter) DeleteOnHost(_ context.Context, hostID uuid.UUID, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, hostID.String()+":"+path)
	return nil
}

type byoFakeBlob struct {
	mu      sync.Mutex
	deleted []string
}

func (f *byoFakeBlob) Delete(_ context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, path)
	return nil
}

func TestBYOExpiryAndScheduler(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	now := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)

	uid := store.NewID()
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, 'byosched')", uid); err != nil {
		t.Fatal(err)
	}
	storeID := store.NewID()
	if _, err := pool.Exec(ctx, `insert into snapshot_stores (id, account_id, bucket, region, access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint)
		values ($1, $2, 'bkt', 'us-east-1', '\x01', '\x02', '\x03', 'v1', '...ABCD')`, storeID, uid); err != nil {
		t.Fatal(err)
	}

	// Host 1: owned host WITH BYO store (online) -> eligible for off-site scheduler.
	// Host 2: owned host WITHOUT BYO store (online) -> skipped by scheduler.
	// Host 3: owned host WITH BYO store (lost!) -> expired BYO snapshots & packs still delete via BYOStores!
	hBYO := store.NewID()
	hLocal := store.NewID()
	hLost := store.NewID()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, state, owner_account_id, snapshot_store_id) values
		($1, 'mac-byo', 'mac', 'ready', $4, $5),
		($2, 'mac-local', 'mac', 'ready', $4, null),
		($3, 'mac-lost', 'mac', 'lost', $4, $5)`, hBYO, hLocal, hLost, uid, storeID); err != nil {
		t.Fatal(err)
	}

	pBYO := store.NewID()
	pLocal := store.NewID()
	pLost := store.NewID()
	g1, g2, g3 := store.NewID(), store.NewID(), store.NewID()
	started := now.Add(-6 * time.Hour)
	for _, row := range []struct {
		id, host, guest uuid.UUID
		slug            string
	}{
		{pBYO, hBYO, g1, "p-byo"},
		{pLocal, hLocal, g2, "p-local"},
		{pLost, hLost, g3, "p-lost"},
	} {
		if _, err := pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, guest_id, started_at)
			values ($1, $2, $3, $3, 'small', 'running', 10737418240, $4, $5, $6)`,
			row.id, uid, row.slug, row.host, row.guest, started); err != nil {
			t.Fatal(err)
		}
		// Active meter sample 2h ago so scheduler sees real work.
		if _, err := pool.Exec(ctx, `insert into meter_samples (ts, project_id, state, class, cpu_ns, disk_used, ssh_sessions, tmux_clients, agents, guestd_ok, resting)
			values ($1, $2, 'running', 'small', 50000000000, 1000, 1, 0, '[]'::jsonb, true, false)`, now.Add(-2*time.Hour), row.id); err != nil {
			t.Fatal(err)
		}
	}

	// Scheduler: enqueues pBYO (owned + BYO store) and skips pLocal (local-only owned host).
	m := metrics.New(obsmetrics.New("api"))
	eng := ops.New(pool, nil, nil, nil, nil, nil, m, slog.Default(), ops.Config{})
	sched := NewScheduler(pool, eng, slog.Default())
	sched.Now = func() time.Time { return now }
	enqueued, err := sched.Once(ctx)
	if err != nil {
		t.Fatalf("Scheduler.Once: %v", err)
	}
	if len(enqueued) != 1 || enqueued[0] != pBYO {
		t.Fatalf("Scheduler.Once enqueued %v, want [%s]", enqueued, pBYO)
	}

	// Tiered retention + dead-host BYO expiry + BYO pack GC:
	// Insert 7 recent BYO snapshots on pBYO (within 24h) -> oldest 1 expires (keeps 6, NOT 2!).
	for i := 0; i < 7; i++ {
		sid := store.NewID()
		taken := now.Add(-time.Duration(i+1) * time.Hour)
		if _, err := pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, snapshot_store_id, storage_backend)
			values ($1, $2, $3, $4, 100, 'scheduled', $5, $6, 'byo_s3')`,
			sid, pBYO, hBYO, fmt.Sprintf("%s/%s/snap-%d.img.zst", uid, pBYO, i), taken, storeID); err != nil {
			t.Fatal(err)
		}
	}
	// Insert 2 BYO snapshots on dead host pLost: one 10 days old (expires) + one recent (kept).
	oldLostSnap := store.NewID()
	newLostSnap := store.NewID()
	oldLostPath := fmt.Sprintf("%s/%s/old-lost.img.zst", uid, pLost)
	if _, err := pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, snapshot_store_id, storage_backend) values
		($1, $3, $4, $5, 100, 'scheduled', $6, $7, 'byo_s3'),
		($2, $3, $4, $8, 100, 'scheduled', $9, $7, 'byo_s3')`,
		oldLostSnap, newLostSnap, pLost, hLost, oldLostPath, now.Add(-10*24*time.Hour), storeID,
		fmt.Sprintf("%s/%s/new-lost.img.zst", uid, pLost), now.Add(-1*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Insert an unreferenced BYO pack older than PackGCGrace on dead host pLost.
	oldPackID := store.NewID()
	oldPackPath := fmt.Sprintf("%s/%s/packs/01900000000000000000000000000001.pack", uid, pLost)
	if _, err := pool.Exec(ctx, `insert into snapshot_packs (id, project_id, blob_path, bytes, sha256, snapshot_store_id, storage_backend, created_at)
		values ($1, $2, $3, 4096, 'deadbeef', $4, 'byo_s3', $5)`,
		oldPackID, pLost, oldPackPath, storeID, now.Add(-12*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Insert a detached BYO snapshot (snapshot_store_id NULL, storage_backend='byo_s3') older than 7d.
	detachedSnap := store.NewID()
	if _, err := pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, snapshot_store_id, storage_backend)
		values ($1, $2, $3, $4, 100, 'scheduled', $5, null, 'byo_s3')`,
		detachedSnap, pLost, hLost, fmt.Sprintf("%s/%s/detached.img.zst", uid, pLost), now.Add(-11*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	fleetBlob := &byoFakeBlob{}
	hostDel := &fakeHostDeleter{}
	byoDel := &fakeBYODeleter{}
	exp := New(pool, fleetBlob, m, slog.Default())
	exp.Hosts = hostDel
	exp.BYOStores = byoDel
	exp.Now = func() time.Time { return now }

	deletedSnaps, err := exp.Once(ctx)
	if err != nil {
		t.Fatalf("Expiry.Once: %v", err)
	}
	// Expect 3 snapshots deleted: oldest 1 of 7 on pBYO, oldLostSnap on dead host, and detachedSnap.
	if len(deletedSnaps) != 3 {
		t.Fatalf("deleted %d snapshots, want 3", len(deletedSnaps))
	}
	var liveBYO int
	if err := pool.QueryRow(ctx, "select count(*) from snapshots where project_id = $1 and deleted_at is null", pBYO).Scan(&liveBYO); err != nil || liveBYO != 6 {
		t.Fatalf("pBYO live snapshots = %d (%v), want 6 (tiered off-site retention)", liveBYO, err)
	}
	if len(fleetBlob.deleted) != 0 {
		t.Fatalf("fleet BlobStore must never be called for BYO snapshots/packs, got %v", fleetBlob.deleted)
	}
	if len(hostDel.deleted) != 0 {
		t.Fatalf("HostDeleter must never be called for BYO snapshots/packs, got %v", hostDel.deleted)
	}
	// BYO deleter must have deleted: 1 expired pBYO snap + oldLostPath + oldPackPath (3 total; detachedSnap skipped bucket delete).
	if len(byoDel.deleted) != 3 {
		t.Fatalf("BYOStoreDeleter deleted %v (len %d), want 3", byoDel.deleted, len(byoDel.deleted))
	}
	var packDeleted *time.Time
	if err := pool.QueryRow(ctx, "select deleted_at from snapshot_packs where id = $1", oldPackID).Scan(&packDeleted); err != nil || packDeleted == nil {
		t.Fatalf("expected old BYO pack to be marked deleted_at, got %v %v", packDeleted, err)
	}
}
