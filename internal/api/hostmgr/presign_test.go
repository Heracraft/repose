package hostmgr

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

type stubPresigner struct {
	mu      sync.Mutex
	seq     int
	calls   []hostdv1.PresignSnapshotRequest_Op
	aborted []string
}

func (p *stubPresigner) Presign(_ context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req.Op)
	switch req.Op {
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT:
		p.seq++
		return &hostdv1.PresignSnapshotResponse{
			UploadId:      fmt.Sprintf("up-%d", p.seq),
			PartSizeBytes: snapshots.DefaultPartSizeBytes,
			PartUrls:      []*hostdv1.PresignPartURL{{PartNumber: 1, Url: "https://s3.test/p1"}},
			ExpiresUnix:   time.Now().Add(15 * time.Minute).Unix(),
			Backend:       snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS:
		return &hostdv1.PresignSnapshotResponse{
			UploadId:      req.UploadId,
			PartSizeBytes: snapshots.DefaultPartSizeBytes,
			PartUrls:      []*hostdv1.PresignPartURL{{PartNumber: req.StartPart, Url: "https://s3.test/pN"}},
			ExpiresUnix:   time.Now().Add(15 * time.Minute).Unix(),
			Backend:       snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE:
		return &hostdv1.PresignSnapshotResponse{
			UploadId: req.UploadId,
			Version:  `"etag-final"`,
			Backend:  snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT:
		p.aborted = append(p.aborted, req.UploadId)
		return &hostdv1.PresignSnapshotResponse{
			UploadId: req.UploadId,
			Backend:  snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_STAT:
		return &hostdv1.PresignSnapshotResponse{
			Exists:    true,
			SizeBytes: 12345,
			Version:   `"etag-stat"`,
			Backend:   snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_DOWNLOAD:
		return &hostdv1.PresignSnapshotResponse{
			DownloadUrl: "https://s3.test/download",
			ExpiresUnix: time.Now().Add(15 * time.Minute).Unix(),
			Backend:     snapshots.BackendS3,
		}, nil
	default:
		return nil, snapshots.ErrInvalidRequest
	}
}

func TestParseSnapshotBlobPath(t *testing.T) {
	uid := store.NewID()
	pid := store.NewID()

	// Valid 2-segment legacy path.
	gotPID, gotUID, err := ParseSnapshotBlobPath(pid.String() + "/2026-12-17T12-34-56.123456Z.img.zst")
	if err != nil || gotPID != pid || gotUID != nil {
		t.Fatalf("2-segment parse = (%s, %v, %v), want (%s, nil, nil)", gotPID, gotUID, err, pid)
	}

	// Valid 3-segment path.
	gotPID, gotUID, err = ParseSnapshotBlobPath(uid.String() + "/" + pid.String() + "/2026-12-17T12-34-56.123456Z.img.zst")
	if err != nil || gotPID != pid || gotUID == nil || *gotUID != uid {
		t.Fatalf("3-segment parse = (%s, %v, %v), want (%s, %s, nil)", gotPID, gotUID, err, pid, uid)
	}

	invalid := []string{
		"",
		"/" + pid.String() + "/2026-12-17T12-34-56Z.img.zst",
		"../" + pid.String() + "/2026-12-17T12-34-56Z.img.zst",
		uid.String() + "/../" + pid.String() + "/2026-12-17T12-34-56Z.img.zst",
		pid.String() + "/2026..img.zst",
		pid.String() + "/not-a-timestamp.img.zst",
		pid.String() + "/2026-12-17T12-34-56Z.tar.gz",
		"not-a-uuid/2026-12-17T12-34-56Z.img.zst",
		"not-a-uuid/" + pid.String() + "/2026-12-17T12-34-56Z.img.zst",
		uid.String() + "/" + pid.String() + "/extra/2026-12-17T12-34-56Z.img.zst",
		"2026-12-17T12-34-56Z.img.zst",
	}
	for _, p := range invalid {
		if _, _, err := ParseSnapshotBlobPath(p); err == nil {
			t.Errorf("ParseSnapshotBlobPath(%q) succeeded, want error", p)
		}
	}

	// Pack paths (3-segment and 4-segment) return isPack = true.
	pack3 := pid.String() + "/packs/019000000000700080000000000000aa.pack"
	gotPID, gotUID, isPack, err := ParseSnapshotObjectPath(pack3)
	if err != nil || gotPID != pid || gotUID != nil || !isPack {
		t.Fatalf("3-seg pack parse = (%s, %v, %v, %v), want (%s, nil, true, nil)", gotPID, gotUID, isPack, err, pid)
	}
	pack4 := uid.String() + "/" + pid.String() + "/packs/" + store.NewID().String() + ".pack"
	gotPID, gotUID, isPack, err = ParseSnapshotObjectPath(pack4)
	if err != nil || gotPID != pid || gotUID == nil || *gotUID != uid || !isPack {
		t.Fatalf("4-seg pack parse = (%s, %v, %v, %v), want (%s, %s, true, nil)", gotPID, gotUID, isPack, err, pid, uid)
	}
	// Manifest paths return isPack = false.
	gotPID, gotUID, isPack, err = ParseSnapshotObjectPath(uid.String() + "/" + pid.String() + "/2026-12-17T12-34-56.123456Z.img.zst")
	if err != nil || gotPID != pid || gotUID == nil || *gotUID != uid || isPack {
		t.Fatalf("manifest parse = (%s, %v, %v, %v), want isPack=false", gotPID, gotUID, isPack, err)
	}

	invalidPacks := []string{
		pid.String() + "/packs/.pack",
		pid.String() + "/packs/UPPER.pack",
		pid.String() + "/packs/../evil.pack",
		pid.String() + "/packs/sub/abc.pack",
		pid.String() + "/notpacks/abc.pack",
		uid.String() + "/" + pid.String() + "/packs/abc.img.zst",
		"not-a-uuid/packs/abc.pack",
		"not-a-uuid/" + pid.String() + "/packs/abc.pack",
	}
	for _, p := range invalidPacks {
		if _, _, _, err := ParseSnapshotObjectPath(p); err == nil {
			t.Errorf("ParseSnapshotObjectPath(%q) succeeded, want error", p)
		}
	}
}

type presignTestEnv struct {
	pool *db.Pool
	ca   *pki.CA
	srv  *Server
	addr string
}

func newPresignTestEnv(t *testing.T) *presignTestEnv {
	t.Helper()
	pool := testdb.Open(t)
	ca, err := pki.Generate("test host ca")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(pool, ca, "replica-1", metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	tlsCfg, err := srv.TLSConfig(nil, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	gs := srv.GRPCServer(tlsCfg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)
	return &presignTestEnv{pool: pool, ca: ca, srv: srv, addr: ln.Addr().String()}
}

func (e *presignTestEnv) dial(t *testing.T, cert *tls.Certificate) hostdv1.HostServiceClient {
	t.Helper()
	cfg := &tls.Config{RootCAs: e.ca.Pool(), ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	conn, err := grpc.NewClient(e.addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return hostdv1.NewHostServiceClient(conn)
}

func (e *presignTestEnv) registerHost(t *testing.T, name string, owner *uuid.UUID) (uuid.UUID, hostdv1.HostServiceClient) {
	t.Helper()
	ctx := context.Background()
	var token string
	if err := db.InTx(ctx, e.pool, func(tx db.Tx) error {
		var err error
		token, _, err = MintJoinTokenIn(ctx, tx, JoinTokenRequest{Name: name, Provider: "aws", SKU: "m8i.8xlarge", Region: "us-east-1", Owner: owner})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	regClient := e.dial(t, nil)
	resp, err := regClient.Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: token,
		Info:      &hostdv1.HostInfo{Hostname: name, MemBytes: 64 << 30, Vcpus: 16, Cores: 8},
	})
	if err != nil {
		t.Fatalf("Register %s: %v", name, err)
	}
	cert, err := tls.X509KeyPair(resp.ClientCert, resp.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	hid := uuid.MustParse(resp.HostId)
	if _, err := e.pool.Exec(ctx, "update hosts set state = 'ready' where id = $1", hid); err != nil {
		t.Fatal(err)
	}
	return hid, e.dial(t, &cert)
}

func assertGRPCCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("gRPC error = %v (code %s), want code %s", err, status.Code(err), want)
	}
}

func TestPresignSnapshotAuthAndBF5Security(t *testing.T) {
	ctx := context.Background()
	env := newPresignTestEnv(t)

	// Create two users, two fleet hosts, and one owned host.
	u1, u2 := store.NewID(), store.NewID()
	for _, u := range []uuid.UUID{u1, u2} {
		if _, err := env.pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", u, "u"+u.String()[24:]); err != nil {
			t.Fatal(err)
		}
	}
	hostA, clientA := env.registerHost(t, "aws-host-a", nil)
	hostB, clientB := env.registerHost(t, "aws-host-b", nil)
	hostC, clientC := env.registerHost(t, "aws-host-c", nil)
	_, ownedClient := env.registerHost(t, "owned-mac", &u1)

	projA := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'pa', 'pa', 'large', 'running', $3, 1024)", projA, u1, hostA); err != nil {
		t.Fatal(err)
	}
	projDestroyed := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes, destroyed_at) values ($1, $2, 'pd', 'pd', 'large', 'destroyed', $3, 1024, now())", projDestroyed, u1, hostA); err != nil {
		t.Fatal(err)
	}

	path3Seg := u1.String() + "/" + projA.String() + "/2026-12-17T12-00-00.000000Z.img.zst"
	path2Seg := projA.String() + "/2026-12-17T12-00-01.000000Z.img.zst"
	pathWrongUser := u2.String() + "/" + projA.String() + "/2026-12-17T12-00-02.000000Z.img.zst"
	pathDestroyed := u1.String() + "/" + projDestroyed.String() + "/2026-12-17T12-00-03.000000Z.img.zst"

	// 1. Unwired presigner returns Unimplemented.
	_, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.Unimplemented)

	// Wire stub presigner.
	stub := &stubPresigner{}
	env.srv.SetSnapshotPresigner(stub)

	// 2. Unauthenticated client refused; owned host refused.
	noCertClient := env.dial(t, nil)
	_, err = noCertClient.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.Unauthenticated)

	_, err = ownedClient.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 3. Traversal / malformed paths refused with InvalidArgument.
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: "../" + projA.String() + "/2026-12-17T12-00-00Z.img.zst",
	})
	assertGRPCCode(t, err, codes.InvalidArgument)

	// 4. OP_UPLOAD_INIT accepts both 3-segment and 2-segment paths on owning host,
	// rejects wrong user prefix, destroyed project, and foreign host.
	initResp, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: path3Seg,
	})
	if err != nil || initResp.UploadId == "" {
		t.Fatalf("OP_UPLOAD_INIT 3-seg: %+v %v", initResp, err)
	}
	init2Resp, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: path2Seg,
	})
	if err != nil || init2Resp.UploadId == "" {
		t.Fatalf("OP_UPLOAD_INIT 2-seg: %+v %v", init2Resp, err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: pathWrongUser,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: pathDestroyed,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 5. BF-5 upload_id hijacking defense: hostB cannot sign parts, complete, or abort hostA's upload;
	// hostA cannot reuse upload_id for a different blob_path.
	for _, op := range []hostdv1.PresignSnapshotRequest_Op{
		hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE,
		hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT,
	} {
		req := &hostdv1.PresignSnapshotRequest{
			Op:        op,
			BlobPath:  path3Seg,
			UploadId:  initResp.UploadId,
			StartPart: 1,
			PartCount: 4,
			Parts:     []*hostdv1.CompletedPart{{PartNumber: 1, Etag: `"e1"`}},
		}
		_, err = clientB.PresignSnapshot(ctx, req)
		assertGRPCCode(t, err, codes.PermissionDenied)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  path2Seg, // bound to path3Seg!
		UploadId:  initResp.UploadId,
		StartPart: 1,
		PartCount: 4,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// Legitimate hostA signs parts, completes, and binding is removed afterwards.
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  path3Seg,
		UploadId:  initResp.UploadId,
		StartPart: 33,
		PartCount: 16,
	}); err != nil {
		t.Fatalf("OP_UPLOAD_PARTS hostA: %v", err)
	}
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE,
		BlobPath: path3Seg,
		UploadId: initResp.UploadId,
		Parts:    []*hostdv1.CompletedPart{{PartNumber: 1, Etag: `"e1"`}},
	}); err != nil {
		t.Fatalf("OP_UPLOAD_COMPLETE hostA: %v", err)
	}
	// Replaying completed upload_id is refused.
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE,
		BlobPath: path3Seg,
		UploadId: initResp.UploadId,
		Parts:    []*hostdv1.CompletedPart{{PartNumber: 1, Etag: `"e1"`}},
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// Abort also removes binding.
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT,
		BlobPath: path2Seg,
		UploadId: init2Resp.UploadId,
	}); err != nil {
		t.Fatalf("OP_UPLOAD_ABORT hostA: %v", err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  path2Seg,
		UploadId:  init2Resp.UploadId,
		StartPart: 1,
		PartCount: 1,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 6. Post-upload OP_STAT works BEFORE Postgres snapshots row exists, while OP_DOWNLOAD refuses!
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path3Seg,
	}); err != nil {
		t.Fatalf("post-upload OP_STAT before snapshots row: %v", err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// Insert snapshot row for projA (on hostA).
	snapID := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into snapshots (id, project_id, host_id, blob_path, bytes, reason) values ($1, $2, $3, $4, 12345, 'manual')", snapID, projA, hostA, path3Seg); err != nil {
		t.Fatal(err)
	}

	// Now hostA can OP_DOWNLOAD, while foreign hostB and hostC are refused!
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	}); err != nil {
		t.Fatalf("OP_DOWNLOAD owning hostA: %v", err)
	}
	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)
	_, err = clientC.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 7. Cross-host restore / move: active op targeting hostB grants hostB OP_STAT and OP_DOWNLOAD
	// while still refusing hostC; once op finishes, hostB is refused again!
	opID := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into ops (id, project_id, kind, state, host_id, params) values ($1, $2, 'move', 'running', $3, '{}')", opID, projA, hostB); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "update snapshots set restoring_op_id = $2 where id = $1", snapID, opID); err != nil {
		t.Fatal(err)
	}
	if _, err := clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: path3Seg,
	}); err != nil {
		t.Fatalf("OP_STAT restoring target hostB: %v", err)
	}
	if _, err := clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	}); err != nil {
		t.Fatalf("OP_DOWNLOAD restoring target hostB: %v", err)
	}
	_, err = clientC.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// Mark op done -> hostB loses download authorization.
	if _, err := env.pool.Exec(ctx, "update ops set state = 'done' where id = $1", opID); err != nil {
		t.Fatal(err)
	}
	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// Deleted snapshot refused even on owning hostA.
	if _, err := env.pool.Exec(ctx, "update snapshots set deleted_at = now() where id = $1", snapID); err != nil {
		t.Fatal(err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: path3Seg,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 8. Day-2 accumulation check: stale upload_id bindings are evicted after presignUploadTTL.
	origNow := presignNow
	defer func() { presignNow = origNow }()
	baseTime := time.Now()
	presignNow = func() time.Time { return baseTime }
	staleResp, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: path3Seg,
	})
	if err != nil {
		t.Fatal(err)
	}
	presignNow = func() time.Time { return baseTime.Add(presignUploadTTL + time.Minute) }
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  path3Seg,
		UploadId:  staleResp.UploadId,
		StartPart: 1,
		PartCount: 1,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)
	if _, stillPresent := env.srv.PresignUploads().Load(staleResp.UploadId); stillPresent {
		t.Fatal("expired upload_id binding was not evicted")
	}

	// Silence unused variable warning for hostC.
	_ = hostC
}

func TestPresignSnapshotPackAuthAndOrphanTracking(t *testing.T) {
	ctx := context.Background()
	env := newPresignTestEnv(t)

	stub := &stubPresigner{}
	env.srv.SetSnapshotPresigner(stub)

	u1, u2 := store.NewID(), store.NewID()
	for _, u := range []uuid.UUID{u1, u2} {
		if _, err := env.pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", u, "u"+u.String()[24:]); err != nil {
			t.Fatal(err)
		}
	}
	hostA, clientA := env.registerHost(t, "pack-host-a", nil)
	hostB, clientB := env.registerHost(t, "pack-host-b", nil)
	_, clientC := env.registerHost(t, "pack-host-c", nil)

	projA := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'pa', 'pa', 'large', 'running', $3, 1024)", projA, u1, hostA); err != nil {
		t.Fatal(err)
	}

	packPath := u1.String() + "/" + projA.String() + "/packs/01900000000070008000000000000001.pack"
	wrongUserPack := u2.String() + "/" + projA.String() + "/packs/01900000000070008000000000000002.pack"

	// 1. Foreign host and wrong user cannot init pack upload.
	_, err := clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: wrongUserPack,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 2. Owning hostA OP_UPLOAD_INIT on pack succeeds AND creates orphan-tracking row in snapshot_packs.
	initResp, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: packPath,
	})
	if err != nil || initResp.UploadId == "" {
		t.Fatalf("pack OP_UPLOAD_INIT: %+v %v", initResp, err)
	}
	var packID uuid.UUID
	var packBytes int64
	var packSha string
	if err := env.pool.QueryRow(ctx, "select id, bytes, sha256 from snapshot_packs where blob_path = $1 and project_id = $2 and deleted_at is null", packPath, projA).Scan(&packID, &packBytes, &packSha); err != nil {
		t.Fatalf("expected orphan-tracking row in snapshot_packs: %v", err)
	}
	if packBytes != 0 || packSha != "" {
		t.Fatalf("initial orphan-tracking row = (bytes=%d, sha=%q), want (0, \"\")", packBytes, packSha)
	}

	// Re-init on the same pack path is idempotent (ON CONFLICT DO NOTHING).
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: packPath,
	}); err != nil {
		t.Fatalf("repeat pack OP_UPLOAD_INIT: %v", err)
	}

	// 3. Before any snapshot references the pack: hostA can OP_STAT (via upload auth),
	// but CANNOT OP_DOWNLOAD, and hostB cannot OP_STAT or OP_DOWNLOAD.
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: packPath,
	}); err != nil {
		t.Fatalf("hostA OP_STAT unreferenced pack: %v", err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)
	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 4. Link pack to a live snapshot on projA -> hostA can OP_DOWNLOAD, foreign hosts still refused.
	snapID := store.NewID()
	snapPath := u1.String() + "/" + projA.String() + "/2026-12-17T12-00-00.000000Z.img.zst"
	if _, err := env.pool.Exec(ctx, "insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, format) values ($1, $2, $3, $4, 4096, 'manual', 'chunked-v1')", snapID, projA, hostA, snapPath); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "insert into snapshot_pack_refs (snapshot_id, pack_id) values ($1, $2)", snapID, packID); err != nil {
		t.Fatal(err)
	}
	if _, err := clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	}); err != nil {
		t.Fatalf("hostA OP_DOWNLOAD referenced pack: %v", err)
	}
	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 5. Active restore op targeting hostB authorizes hostB for pack OP_STAT and OP_DOWNLOAD,
	// while hostC remains refused.
	opID := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into ops (id, project_id, kind, state, host_id, params) values ($1, $2, 'restore', 'running', $3, '{}')", opID, projA, hostB); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "update snapshots set restoring_op_id = $2 where id = $1", snapID, opID); err != nil {
		t.Fatal(err)
	}
	if _, err := clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: packPath,
	}); err != nil {
		t.Fatalf("hostB OP_STAT pack during restore: %v", err)
	}
	if _, err := clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	}); err != nil {
		t.Fatalf("hostB OP_DOWNLOAD pack during restore: %v", err)
	}
	_, err = clientC.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 6. Once restore op finishes, hostB loses pack download/stat access.
	if _, err := env.pool.Exec(ctx, "update ops set state = 'done' where id = $1", opID); err != nil {
		t.Fatal(err)
	}
	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)
	_, err = clientB.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 7. When snapshot is deleted (and no active restore), even hostA cannot download the pack.
	if _, err := env.pool.Exec(ctx, "update snapshots set deleted_at = now(), restoring_op_id = null where id = $1", snapID); err != nil {
		t.Fatal(err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 8. When pack itself is marked deleted, download is refused even if snapshot is restored to live.
	if _, err := env.pool.Exec(ctx, "update snapshots set deleted_at = null where id = $1", snapID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "update snapshot_packs set deleted_at = now() where id = $1", packID); err != nil {
		t.Fatal(err)
	}
	_, err = clientA.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)
}

type stubBYOPresigner struct {
	mu    sync.Mutex
	seq   int
	calls []struct {
		storeID uuid.UUID
		op      hostdv1.PresignSnapshotRequest_Op
		path    string
	}
}

func (p *stubBYOPresigner) PresignForStore(_ context.Context, storeID uuid.UUID, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, struct {
		storeID uuid.UUID
		op      hostdv1.PresignSnapshotRequest_Op
		path    string
	}{storeID: storeID, op: req.Op, path: req.BlobPath})
	switch req.Op {
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT:
		p.seq++
		return &hostdv1.PresignSnapshotResponse{
			UploadId:      fmt.Sprintf("byo-up-%d", p.seq),
			PartSizeBytes: snapshots.DefaultPartSizeBytes,
			PartUrls:      []*hostdv1.PresignPartURL{{PartNumber: 1, Url: "https://byo.test/p1"}},
			ExpiresUnix:   time.Now().Add(15 * time.Minute).Unix(),
			Backend:       snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS:
		return &hostdv1.PresignSnapshotResponse{
			UploadId:      req.UploadId,
			PartSizeBytes: snapshots.DefaultPartSizeBytes,
			PartUrls:      []*hostdv1.PresignPartURL{{PartNumber: req.StartPart, Url: "https://byo.test/pN"}},
			ExpiresUnix:   time.Now().Add(15 * time.Minute).Unix(),
			Backend:       snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE:
		return &hostdv1.PresignSnapshotResponse{
			UploadId: req.UploadId,
			Version:  `"byo-etag"`,
			Backend:  snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_UPLOAD_ABORT:
		return &hostdv1.PresignSnapshotResponse{
			UploadId: req.UploadId,
			Backend:  snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_STAT:
		return &hostdv1.PresignSnapshotResponse{
			Exists:    true,
			SizeBytes: 2048,
			Version:   `"byo-stat"`,
			Backend:   snapshots.BackendS3,
		}, nil
	case hostdv1.PresignSnapshotRequest_OP_DOWNLOAD:
		return &hostdv1.PresignSnapshotResponse{
			DownloadUrl: "https://byo.test/download/" + storeID.String(),
			ExpiresUnix: time.Now().Add(15 * time.Minute).Unix(),
			Backend:     snapshots.BackendS3,
		}, nil
	default:
		return nil, snapshots.ErrInvalidRequest
	}
}

func TestPresignOwnedHostBYOAndTenantIsolation(t *testing.T) {
	ctx := context.Background()
	env := newPresignTestEnv(t)

	fleetStub := &stubPresigner{}
	byoStub := &stubBYOPresigner{}
	env.srv.SetSnapshotPresigner(fleetStub)
	env.srv.SetBYOPresigner(byoStub)

	u1, u2 := store.NewID(), store.NewID()
	for _, u := range []uuid.UUID{u1, u2} {
		if _, err := env.pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", u, "byo"+u.String()[24:]); err != nil {
			t.Fatal(err)
		}
	}
	store1, store2 := store.NewID(), store.NewID()
	if _, err := env.pool.Exec(ctx, `insert into snapshot_stores (id, account_id, bucket, region, access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint) values
		($1, $2, 'u1-bkt', 'us-east-1', '\x01', '\x02', '\x03', 'v1', '...1111'),
		($3, $4, 'u2-bkt', 'us-east-1', '\x01', '\x02', '\x03', 'v1', '...2222')`, store1, u1, store2, u2); err != nil {
		t.Fatal(err)
	}

	hostU1NoStore, clientNoStore := env.registerHost(t, "u1-local", &u1)
	hostU1A, clientU1A := env.registerHost(t, "u1-mac-a", &u1)
	hostU1B, clientU1B := env.registerHost(t, "u1-mac-b", &u1)
	hostU2, clientU2 := env.registerHost(t, "u2-mac", &u2)

	if _, err := env.pool.Exec(ctx, "update hosts set snapshot_store_id = $1 where id in ($2, $3)", store1, hostU1A, hostU1B); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "update hosts set snapshot_store_id = $1 where id = $2", store2, hostU2); err != nil {
		t.Fatal(err)
	}

	projU1 := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'pbyo', 'pbyo', 'large', 'running', $3, 1024)", projU1, u1, hostU1A); err != nil {
		t.Fatal(err)
	}
	projLocal := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'ploc', 'ploc', 'large', 'running', $3, 1024)", projLocal, u1, hostU1NoStore); err != nil {
		t.Fatal(err)
	}

	snapPath := u1.String() + "/" + projU1.String() + "/2027-01-01T12-00-00.000000Z.img.zst"
	packPath := u1.String() + "/" + projU1.String() + "/packs/019000000000700080000000000000bb.pack"
	localPath := u1.String() + "/" + projLocal.String() + "/2027-01-01T12-00-01.000000Z.img.zst"

	// 1. Owned host WITHOUT snapshot_store_id is refused and NEVER hits fleetStub.
	_, err := clientNoStore.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: localPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 2. Owned host WITH store1 can upload pack + manifest via byoStub.
	packInit, err := clientU1A.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: packPath,
	})
	if err != nil || packInit.UploadId == "" {
		t.Fatalf("owned pack OP_UPLOAD_INIT: resp=%+v err=%v", packInit, err)
	}
	var packStoreID *uuid.UUID
	var packBackend *string
	if err := env.pool.QueryRow(ctx, "select snapshot_store_id, storage_backend from snapshot_packs where blob_path = $1", packPath).Scan(&packStoreID, &packBackend); err != nil {
		t.Fatalf("pack row lookup: %v", err)
	}
	if packStoreID == nil || *packStoreID != store1 || packBackend == nil || *packBackend != snapshots.BackendBYOS3 {
		t.Fatalf("pack tracking = (store=%v backend=%v), want (%s, byo_s3)", packStoreID, packBackend, store1)
	}

	if _, err := clientU1A.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:        hostdv1.PresignSnapshotRequest_OP_UPLOAD_PARTS,
		BlobPath:  packPath,
		UploadId:  packInit.UploadId,
		StartPart: 1,
		PartCount: 2,
	}); err != nil {
		t.Fatalf("owned pack OP_UPLOAD_PARTS: %v", err)
	}
	if _, err := clientU1A.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_COMPLETE,
		BlobPath: packPath,
		UploadId: packInit.UploadId,
		Parts:    []*hostdv1.CompletedPart{{PartNumber: 1, Etag: `"e1"`}},
	}); err != nil {
		t.Fatalf("owned pack OP_UPLOAD_COMPLETE: %v", err)
	}

	// 3. Cross-tenant: u2's host cannot upload, stat, or download u1's project.
	_, err = clientU2.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_UPLOAD_INIT,
		BlobPath: snapPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// Record snapshot + pack ref in DB with store1.
	snapID := store.NewID()
	if _, err := env.pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, snapshot_store_id, storage_backend)
		values ($1, $2, $3, $4, 4096, 'manual', now(), $5, 'byo_s3')`, snapID, projU1, hostU1A, snapPath, store1); err != nil {
		t.Fatal(err)
	}
	var packID uuid.UUID
	if err := env.pool.QueryRow(ctx, "select id from snapshot_packs where blob_path = $1", packPath).Scan(&packID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "insert into snapshot_pack_refs (snapshot_id, pack_id) values ($1, $2)", snapID, packID); err != nil {
		t.Fatal(err)
	}

	// 4. Dead-host cross-host restore: mark hostU1A lost, start restore op on hostU1B.
	// hostU1B (same account) MUST be allowed to download BOTH manifest AND pack via store1!
	if _, err := env.pool.Exec(ctx, "update hosts set state = 'lost' where id = $1", hostU1A); err != nil {
		t.Fatal(err)
	}
	// Before restore op, hostU1B is refused.
	_, err = clientU1B.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: snapPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	restoreOp := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into ops (id, project_id, kind, state, host_id, params) values ($1, $2, 'restore', 'running', $3, '{}')", restoreOp, projU1, hostU1B); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "update snapshots set restoring_op_id = $2 where id = $1", snapID, restoreOp); err != nil {
		t.Fatal(err)
	}

	dlSnap, err := clientU1B.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: snapPath,
	})
	if err != nil || !strings.Contains(dlSnap.DownloadUrl, store1.String()) {
		t.Fatalf("cross-host BYO manifest download = (%+v, %v)", dlSnap, err)
	}
	dlPack, err := clientU1B.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: packPath,
	})
	if err != nil || !strings.Contains(dlPack.DownloadUrl, store1.String()) {
		t.Fatalf("cross-host BYO pack download = (%+v, %v)", dlPack, err)
	}

	// Cross-tenant hostU2 is STILL refused even during restore op!
	_, err = clientU2.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: snapPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 5. Local-only snapshot (snapshot_store_id IS NULL) cannot be downloaded via presign.
	localSnapID := store.NewID()
	if _, err := env.pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at)
		values ($1, $2, $3, $4, 4096, 'manual', now())`, localSnapID, projLocal, hostU1NoStore, localPath); err != nil {
		t.Fatal(err)
	}
	_, err = clientNoStore.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: localPath,
	})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 6. Fleet presigner was NEVER invoked by any owned-host call!
	fleetStub.mu.Lock()
	fleetCalls := len(fleetStub.calls)
	fleetStub.mu.Unlock()
	if fleetCalls != 0 {
		t.Fatalf("fleet presigner was called %d times by owned hosts, want 0", fleetCalls)
	}
}
