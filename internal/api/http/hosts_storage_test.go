package httpapi_test

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/tokens"
)

type httpFakeS3 struct {
	srv        *httptest.Server
	mu         sync.Mutex
	objects    map[string][]byte
	uploads    map[string]*httpFakeS3Upload
	seq        int
	failStatus int
}

type httpFakeS3Upload struct {
	key   string
	parts map[int][]byte
}

func newHTTPFakeS3(t *testing.T) *httpFakeS3 {
	t.Helper()
	f := &httpFakeS3{
		objects: make(map[string][]byte),
		uploads: make(map[string]*httpFakeS3Upload),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *httpFakeS3) setFail(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failStatus = code
}

func (f *httpFakeS3) putDirect(bucket, key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[bucket+"/"+strings.TrimLeft(key, "/")] = append([]byte(nil), data...)
}

func (f *httpFakeS3) hasObject(bucket, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[bucket+"/"+strings.TrimLeft(key, "/")]
	return ok
}

func (f *httpFakeS3) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	fail := f.failStatus
	f.mu.Unlock()
	if fail != 0 {
		w.WriteHeader(fail)
		_, _ = fmt.Fprintf(w, `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
		return
	}
	fullKey := strings.TrimLeft(r.URL.Path, "/")
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.mu.Lock()
		f.seq++
		uid := fmt.Sprintf("u-%d", f.seq)
		f.uploads[uid] = &httpFakeS3Upload{key: fullKey, parts: make(map[int][]byte)}
		f.mu.Unlock()
		bucket, key, _ := strings.Cut(fullKey, "/")
		type resp struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			Bucket   string   `xml:"Bucket"`
			Key      string   `xml:"Key"`
			UploadId string   `xml:"UploadId"`
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(resp{Bucket: bucket, Key: key, UploadId: uid})
	case r.Method == http.MethodPut && q.Get("uploadId") != "" && q.Get("partNumber") != "":
		uid := q.Get("uploadId")
		pn, _ := strconv.Atoi(q.Get("partNumber"))
		body, _ := io.ReadAll(r.Body)
		sum := md5.Sum(body)
		f.mu.Lock()
		if up, ok := f.uploads[uid]; ok {
			up.parts[pn] = body
		}
		f.mu.Unlock()
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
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
		bucket, key, _ := strings.Cut(fullKey, "/")
		type resp struct {
			XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
			Bucket  string   `xml:"Bucket"`
			Key     string   `xml:"Key"`
			ETag    string   `xml:"ETag"`
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(resp{Bucket: bucket, Key: key, ETag: `"` + hex.EncodeToString(sum[:]) + `"`})
	case r.Method == http.MethodDelete && q.Get("uploadId") != "":
		f.mu.Lock()
		delete(f.uploads, q.Get("uploadId"))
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
		f.mu.Lock()
		delete(f.objects, fullKey)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func TestHostStorageHTTPRoutesAndDeadHostSurvival(t *testing.T) {
	fakeS3 := newHTTPFakeS3(t)
	var byoMgr *snapshots.BYOManager
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		byoMgr = snapshots.NewBYOManager(d.Pool, d.Secrets, d.Log)
		byoMgr.AllowPrivateEndpointsForTest = true
		d.BYOStores = byoMgr
	})
	tok := e.signIn(t, "sub-byo-http", "byohttp")
	uidStr := e.exempt(t, "sub-byo-http")
	uid := uuid.MustParse(uidStr)

	// 1. Unconfigured GET returns 200 {"configured": false}; POST /test returns 404.
	if r := e.do(t, tok, "GET", "/hosts/storage", nil); r.status != 200 || r.body["configured"] != false {
		t.Fatalf("GET unconfigured = %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/hosts/storage/test", nil); r.status != 404 {
		t.Fatalf("POST test unconfigured = %d %s, want 404", r.status, r.raw)
	}

	// 2. SSRF rejection when AllowPrivateEndpointsForTest is false.
	byoMgr.AllowPrivateEndpointsForTest = false
	for _, badEP := range []string{"http://169.254.169.254", "https://127.0.0.1:9000", "https://10.0.0.1"} {
		r := e.do(t, tok, "PUT", "/hosts/storage", map[string]any{
			"bucket":            "my-bucket",
			"region":            "us-east-1",
			"endpoint":          badEP,
			"access_key_id":     "AKIA000000000000ABCD",
			"secret_access_key": "secret-val-1",
		})
		if r.status != 400 {
			t.Fatalf("PUT SSRF endpoint %q = %d %s, want 400", badEP, r.status, r.raw)
		}
	}
	byoMgr.AllowPrivateEndpointsForTest = true

	// Add an owned host BEFORE configuring storage.
	rAdd1 := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-one"})
	if rAdd1.status != 201 || rAdd1.body["has_remote_storage"] != false {
		t.Fatalf("POST /hosts before storage = %d %s", rAdd1.status, rAdd1.raw)
	}
	host1ID := uuid.MustParse(rAdd1.body["id"].(string))

	// 3. Bucket probe failure returns 502.
	fakeS3.setFail(http.StatusForbidden)
	rFail := e.do(t, tok, "PUT", "/hosts/storage", map[string]any{
		"bucket":            "my-bucket",
		"region":            "auto",
		"endpoint":          fakeS3.srv.URL,
		"access_key_id":     "AKIA000000000000ABCD",
		"secret_access_key": "secret-val-never-leak",
	})
	if rFail.status != 502 {
		t.Fatalf("PUT failing bucket = %d %s, want 502", rFail.status, rFail.raw)
	}
	fakeS3.setFail(0)

	// 4. PUT /hosts/storage succeeds, masks credentials, attaches existing owned host, never logs secret.
	secretVal := "super-secret-do-not-expose-xyz"
	rPut := e.do(t, tok, "PUT", "/hosts/storage", map[string]any{
		"bucket":            "my-bucket",
		"region":            "auto",
		"endpoint":          fakeS3.srv.URL,
		"prefix":            "team/snaps",
		"access_key_id":     "AKIA000000000000ABCD",
		"secret_access_key": secretVal,
		"disable_sse":       true,
	})
	if rPut.status != 200 {
		t.Fatalf("PUT /hosts/storage = %d %s", rPut.status, rPut.raw)
	}
	if rPut.body["configured"] != true || rPut.body["bucket"] != "my-bucket" || rPut.body["region"] != "auto" ||
		rPut.body["endpoint"] != fakeS3.srv.URL || rPut.body["prefix"] != "team/snaps" ||
		rPut.body["disable_sse"] != true || rPut.body["access_key_hint"] != "...ABCD" || rPut.body["updated_at"] == "" {
		t.Fatalf("unexpected PUT response: %s", rPut.raw)
	}
	if strings.Contains(string(rPut.raw), secretVal) || strings.Contains(string(rPut.raw), "AKIA0000") {
		t.Fatalf("plaintext credentials leaked in PUT response: %s", rPut.raw)
	}
	if strings.Contains(e.logText(), secretVal) {
		t.Fatal("plaintext secret leaked in API logs")
	}

	// GET /hosts/storage returns masked config; GET /hosts shows has_remote_storage=true on mac-one.
	rGet := e.do(t, tok, "GET", "/hosts/storage", nil)
	if rGet.status != 200 || rGet.body["configured"] != true || rGet.body["access_key_hint"] != "...ABCD" {
		t.Fatalf("GET configured = %d %s", rGet.status, rGet.raw)
	}
	rList := e.do(t, tok, "GET", "/hosts", nil)
	if rList.status != 200 || len(rList.list) != 1 || rList.list[0].(map[string]any)["has_remote_storage"] != true {
		t.Fatalf("GET /hosts after storage attach = %d %s", rList.status, rList.raw)
	}

	// 5. PUT /hosts/storage update omitting creds keeps existing creds.
	rUpd := e.do(t, tok, "PUT", "/hosts/storage", map[string]any{
		"bucket":      "my-bucket",
		"region":      "auto",
		"endpoint":    fakeS3.srv.URL,
		"prefix":      "team/snaps-v2",
		"disable_sse": false,
	})
	if rUpd.status != 200 || rUpd.body["prefix"] != "team/snaps-v2" || rUpd.body["access_key_hint"] != "...ABCD" {
		t.Fatalf("PUT update without creds = %d %s", rUpd.status, rUpd.raw)
	}

	// 6. POST /hosts/storage/test succeeds (200 {"ok": true}) and fails cleanly (502) on bucket error.
	if r := e.do(t, tok, "POST", "/hosts/storage/test", nil); r.status != 200 || r.body["ok"] != true {
		t.Fatalf("POST test = %d %s", r.status, r.raw)
	}
	fakeS3.setFail(http.StatusForbidden)
	if r := e.do(t, tok, "POST", "/hosts/storage/test", nil); r.status != 502 {
		t.Fatalf("POST test 403 = %d %s, want 502", r.status, r.raw)
	}
	fakeS3.setFail(0)

	// 7. Adding a NEW host automatically inherits snapshot_store_id (has_remote_storage=true).
	rAdd2 := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-two"})
	if rAdd2.status != 201 || rAdd2.body["has_remote_storage"] != true {
		t.Fatalf("POST /hosts replacement auto-attach = %d %s", rAdd2.status, rAdd2.raw)
	}

	// 8. API token policy: read token can GET /hosts/storage, cannot PUT/POST/DELETE.
	_, readTok, err := e.tokens.Create(e.h.Ctx, uid, "ro-tok", []string{tokens.ScopeRead}, nil, tokens.DefaultTTL)
	if err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, readTok, "GET", "/hosts/storage", nil); r.status != 200 {
		t.Fatalf("read token GET /hosts/storage = %d %s", r.status, r.raw)
	}
	for _, tc := range []struct{ method, path string }{
		{"PUT", "/hosts/storage"},
		{"POST", "/hosts/storage/test"},
		{"DELETE", "/hosts/storage"},
	} {
		if r := e.do(t, readTok, tc.method, tc.path, map[string]any{}); r.status != 403 {
			t.Fatalf("read token %s %s = %d %s, want 403", tc.method, tc.path, r.status, r.raw)
		}
	}

	// 9. Dead-host survival on DELETE /hosts/{id}: local snapshot gets gone_with_host, BYO snapshot survives!
	var storeID uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from snapshot_stores where account_id = $1", uid).Scan(&storeID); err != nil {
		t.Fatal(err)
	}
	pid := store.NewID()
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id)
		values ($1, $2, 'surv', 'surv', 'small', 'stopped', 10737418240, $3)`, pid, uid, host1ID); err != nil {
		t.Fatal(err)
	}
	localSnapID := store.NewID()
	byoSnapID := store.NewID()
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, snapshot_store_id, storage_backend) values
		($1, $3, $4, 'u/p/local.img.zst', 100, 'manual', now(), null, null),
		($2, $3, $4, 'u/p/byo.img.zst', 100, 'manual', now(), $5, 'byo_s3')`, localSnapID, byoSnapID, pid, host1ID, storeID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "DELETE", "/hosts/"+host1ID.String()+"?force=true", nil); r.status != 204 {
		t.Fatalf("DELETE /hosts/{id}?force=true = %d %s", r.status, r.raw)
	}
	var localGone, byoGone *string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select gone_with_host from snapshots where id = $1", localSnapID).Scan(&localGone); err != nil || localGone == nil || *localGone != "mac-one" {
		t.Fatalf("local snapshot gone_with_host = %v %v, want mac-one", localGone, err)
	}
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select gone_with_host from snapshots where id = $1", byoSnapID).Scan(&byoGone); err != nil || byoGone != nil {
		t.Fatalf("BYO snapshot gone_with_host = %v %v, want nil", byoGone, err)
	}

	// 10. DELETE /hosts/storage detaches remaining host and preserves bucket objects.
	fakeS3.putDirect("my-bucket", "team/snaps-v2/u/p/byo.img.zst", []byte("precious-backup"))
	if r := e.do(t, tok, "DELETE", "/hosts/storage", nil); r.status != 200 || r.body["configured"] != false {
		t.Fatalf("DELETE /hosts/storage = %d %s", r.status, r.raw)
	}
	if !fakeS3.hasObject("my-bucket", "team/snaps-v2/u/p/byo.img.zst") {
		t.Fatal("DELETE /hosts/storage must NOT delete objects in user's bucket")
	}
	rListAfter := e.do(t, tok, "GET", "/hosts", nil)
	for _, rawItem := range rListAfter.list {
		item := rawItem.(map[string]any)
		if item["has_remote_storage"] != false {
			t.Fatalf("expected has_remote_storage=false after DELETE /hosts/storage, got %v", item)
		}
	}
}
