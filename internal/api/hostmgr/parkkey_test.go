package hostmgr

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/keys"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type parkKeyTestEnv struct {
	pool *db.Pool
	ca   *pki.CA
	srv  *Server
	addr string
	logs *syncBuffer
}

func newParkKeyTestEnv(t *testing.T) *parkKeyTestEnv {
	t.Helper()
	pool := testdb.Open(t)
	ca, err := pki.Generate("test host ca")
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := New(pool, ca, "replica-1", metrics.NewNop(), logger)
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
	return &parkKeyTestEnv{pool: pool, ca: ca, srv: srv, addr: ln.Addr().String(), logs: logs}
}

func (e *parkKeyTestEnv) dial(t *testing.T, cert *tls.Certificate) hostdv1.HostServiceClient {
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

func (e *parkKeyTestEnv) registerHost(t *testing.T, name string, owner *uuid.UUID) (uuid.UUID, hostdv1.HostServiceClient) {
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

type spyParkWrapper struct {
	inner     keys.PublicWrapper
	unwrapErr error
	mu        sync.Mutex
	lastPlain []byte
}

func (w *spyParkWrapper) PublicKey(ctx context.Context) (*rsa.PublicKey, string, error) {
	return w.inner.PublicKey(ctx)
}

func (w *spyParkWrapper) Unwrap(ctx context.Context, wrapped []byte, version string) ([]byte, error) {
	w.mu.Lock()
	uerr := w.unwrapErr
	w.mu.Unlock()
	if uerr != nil {
		return nil, uerr
	}
	plain, err := w.inner.Unwrap(ctx, wrapped, version)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.lastPlain = plain
	w.mu.Unlock()
	return plain, nil
}

func assertAllZero(t *testing.T, label string, b []byte) {
	t.Helper()
	for i, v := range b {
		if v != 0 {
			t.Fatalf("%s: byte %d is 0x%02x, want 0x00 (buffer was not wiped)", label, i, v)
		}
	}
}

func TestParkKeyRoundTripCrossHostReplayAndAudit(t *testing.T) {
	ctx := context.Background()
	env := newParkKeyTestEnv(t)

	ownerID := store.NewID()
	if _, err := env.pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", ownerID, "owner"+ownerID.String()[24:]); err != nil {
		t.Fatal(err)
	}

	hostA, clientA := env.registerHost(t, "aws-host-a", nil)
	hostB, clientB := env.registerHost(t, "aws-host-b", nil)
	hostRetired, clientRetired := env.registerHost(t, "aws-host-retired", nil)
	hostLost, clientLost := env.registerHost(t, "aws-host-lost", nil)
	_, ownedClient := env.registerHost(t, "owned-mac", &ownerID)
	unauthClient := env.dial(t, nil)

	if _, err := env.pool.Exec(ctx, "update hosts set state = 'retired', cert_serial = null, prev_cert_serial = null where id = $1", hostRetired); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "update hosts set state = 'lost', cert_serial = null, prev_cert_serial = null where id = $1", hostLost); err != nil {
		t.Fatal(err)
	}

	// 1. Unconfigured park key wrapper returns Unimplemented.
	_, err := clientA.GetParkPublicKey(ctx, &hostdv1.GetParkPublicKeyRequest{})
	assertGRPCCode(t, err, codes.Unimplemented)
	_, err = clientA.UnwrapParkKey(ctx, &hostdv1.UnwrapParkKeyRequest{WrappedKey: []byte("x"), KeyId: "k"})
	assertGRPCCode(t, err, codes.Unimplemented)

	// Wire real file-backed ParkKeyWrapper (self-hoster KEY_BACKEND=file path).
	keyDir := t.TempDir()
	if _, err := keys.InitDir(keyDir); err != nil {
		t.Fatal(err)
	}
	fileWrapper, err := keys.NewParkWrapper(ctx, keys.ParkConfig{
		Backend:    keys.BackendFile,
		KeyFileDir: keyDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	spy := &spyParkWrapper{inner: fileWrapper}
	env.srv.SetParkKeyWrapper(spy)

	// 2. Auth gates: unauthenticated, owned, retired, lost all rejected.
	_, err = unauthClient.GetParkPublicKey(ctx, &hostdv1.GetParkPublicKeyRequest{})
	assertGRPCCode(t, err, codes.Unauthenticated)
	_, err = unauthClient.UnwrapParkKey(ctx, &hostdv1.UnwrapParkKeyRequest{WrappedKey: []byte("x"), KeyId: "k"})
	assertGRPCCode(t, err, codes.Unauthenticated)

	_, err = ownedClient.GetParkPublicKey(ctx, &hostdv1.GetParkPublicKeyRequest{})
	assertGRPCCode(t, err, codes.PermissionDenied)
	_, err = ownedClient.UnwrapParkKey(ctx, &hostdv1.UnwrapParkKeyRequest{WrappedKey: []byte("x"), KeyId: "k"})
	assertGRPCCode(t, err, codes.PermissionDenied)

	_, err = clientRetired.GetParkPublicKey(ctx, &hostdv1.GetParkPublicKeyRequest{})
	assertGRPCCode(t, err, codes.PermissionDenied)
	_, err = clientLost.GetParkPublicKey(ctx, &hostdv1.GetParkPublicKeyRequest{})
	assertGRPCCode(t, err, codes.PermissionDenied)

	// 3. Full APISealer offline wrap + online UnwrapParkKey roundtrip.
	cachePath := filepath.Join(t.TempDir(), park.APISealerCacheFile)
	sealerA, err := park.NewAPISealer(hostA, cachePath, func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		return clientA, func() {}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sealerA.Refresh(ctx); err != nil {
		t.Fatalf("sealerA.Refresh: %v", err)
	}

	// Offline Wrap from park-pub.json with zero network access.
	offlineA, err := park.NewAPISealer(hostA, cachePath, func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		return nil, nil, errors.New("offline")
	})
	if err != nil {
		t.Fatal(err)
	}
	imgKey, err := park.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, keyID, err := offlineA.Wrap(imgKey)
	if err != nil {
		t.Fatalf("offlineA.Wrap: %v", err)
	}

	guestID := store.NewID().String()
	gotKey, err := sealerA.Unwrap(park.WithUnwrapAudit(ctx, guestID, park.UnwrapReasonThaw), wrapped, keyID)
	if err != nil {
		t.Fatalf("sealerA.Unwrap: %v", err)
	}
	if !bytes.Equal(gotKey, imgKey) {
		t.Fatal("unwrapped key does not match original 64-byte image key")
	}

	// Decrypted 80-byte plaintext buffer must be wiped before returning.
	spy.mu.Lock()
	plainAfterSuccess := spy.lastPlain
	spy.mu.Unlock()
	assertAllZero(t, "plain after success", plainAfterSuccess)

	// Verify audit_log row for success.
	var actor, target, reason, result, loggedKeyID, detailText string
	if err := env.pool.QueryRow(ctx, `
		select actor, target, detail->>'reason', detail->>'result', detail->>'key_id', detail::text
		from audit_log
		where action = 'park_key_unwrap' and target = $1
	`, guestID).Scan(&actor, &target, &reason, &result, &loggedKeyID, &detailText); err != nil {
		t.Fatalf("query park_key_unwrap audit_log: %v", err)
	}
	if actor != "host:"+hostA.String() || target != guestID || reason != "thaw" || result != "ok" || loggedKeyID != keyID {
		t.Fatalf("audit row = (%s, %s, %s, %s, %s), want host:%s %s thaw ok %s", actor, target, reason, result, loggedKeyID, hostA, guestID, keyID)
	}

	// 4. Cross-host replay attack: Host B submits Host A's wrapped key -> PermissionDenied + audit row!
	sealerB, err := park.NewAPISealer(hostB, "", func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		return clientB, func() {}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = sealerB.Unwrap(park.WithUnwrapAudit(ctx, guestID, park.UnwrapReasonUnpark), wrapped, keyID)
	assertGRPCCode(t, err, codes.PermissionDenied)
	if park.KeyGone(err) {
		t.Fatal("PermissionDenied must NOT classify as KeyGone")
	}
	spy.mu.Lock()
	plainAfterReplay := spy.lastPlain
	spy.mu.Unlock()
	assertAllZero(t, "plain after cross-host replay", plainAfterReplay)

	var deniedCause string
	if err := env.pool.QueryRow(ctx, `
		select detail->>'cause'
		from audit_log
		where action = 'park_key_unwrap_denied' and actor = $1 and target = $2
	`, "host:"+hostB.String(), guestID).Scan(&deniedCause); err != nil {
		t.Fatalf("query park_key_unwrap_denied audit_log: %v", err)
	}
	if deniedCause != "host_id_mismatch" {
		t.Fatalf("denied cause = %q, want host_id_mismatch", deniedCause)
	}

	// 5. Invalid envelope length (64 bytes instead of 80) -> PermissionDenied + audit row + buffer wiped.
	pub, _, err := fileWrapper.PublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	shortWrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, imgKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = clientA.UnwrapParkKey(ctx, &hostdv1.UnwrapParkKeyRequest{
		WrappedKey: shortWrapped,
		KeyId:      keyID,
		GuestId:    guestID,
		Reason:     "unpark",
	})
	assertGRPCCode(t, err, codes.PermissionDenied)
	spy.mu.Lock()
	plainAfterShort := spy.lastPlain
	spy.mu.Unlock()
	assertAllZero(t, "plain after invalid length", plainAfterShort)

	var shortCause string
	if err := env.pool.QueryRow(ctx, `
		select detail->>'cause'
		from audit_log
		where action = 'park_key_unwrap_denied' and actor = $1 and detail->>'cause' = 'invalid_envelope_length'
	`, "host:"+hostA.String()).Scan(&shortCause); err != nil {
		t.Fatalf("query invalid_envelope_length audit_log: %v", err)
	}

	// 6. keys.ErrKeyGone -> gRPC NotFound -> park.KeyGone(err) == true.
	spy.mu.Lock()
	spy.unwrapErr = fmt.Errorf("kms: %w", keys.ErrKeyGone)
	spy.mu.Unlock()
	_, err = sealerA.Unwrap(park.WithUnwrapAudit(ctx, guestID, park.UnwrapReasonThaw), wrapped, keyID)
	assertGRPCCode(t, err, codes.NotFound)
	if !park.KeyGone(err) {
		t.Fatalf("KeyGone(%v) = false, want true", err)
	}

	// 7. Transient KMS/network error -> gRPC Unavailable -> park.KeyGone(err) == false.
	spy.mu.Lock()
	spy.unwrapErr = errors.New("kms throttled: connection reset by peer")
	spy.mu.Unlock()
	_, err = sealerA.Unwrap(park.WithUnwrapAudit(ctx, guestID, park.UnwrapReasonThaw), wrapped, keyID)
	assertGRPCCode(t, err, codes.Unavailable)
	if park.KeyGone(err) {
		t.Fatalf("KeyGone(%v) = true, want false (frozen save must be preserved on transient outage)", err)
	}

	// 8. Input validation errors return InvalidArgument.
	spy.mu.Lock()
	spy.unwrapErr = nil
	spy.mu.Unlock()
	invalidReqs := []*hostdv1.UnwrapParkKeyRequest{
		{WrappedKey: nil, KeyId: keyID},
		{WrappedKey: make([]byte, maxWrappedParkKeyBytes+1), KeyId: keyID},
		{WrappedKey: wrapped, KeyId: ""},
		{WrappedKey: wrapped, KeyId: keyID, Reason: "steal"},
		{WrappedKey: wrapped, KeyId: keyID, GuestId: "../etc/passwd"},
	}
	for i, r := range invalidReqs {
		_, err := clientA.UnwrapParkKey(ctx, r)
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("invalid req %d: code = %s, want InvalidArgument", i, status.Code(err))
		}
	}

	// 9. Strict privacy invariant: neither logs nor audit_log ever contain key bytes!
	logText := env.logs.String()
	keyHex := hex.EncodeToString(imgKey)
	keyB64 := base64.StdEncoding.EncodeToString(imgKey)
	wrappedB64 := base64.StdEncoding.EncodeToString(wrapped)
	for _, needle := range []string{keyHex, keyHex[:16], keyB64, keyB64[:16], wrappedB64[:16]} {
		if strings.Contains(logText, needle) {
			t.Fatalf("server logs leaked key material fragment %q", needle)
		}
		if strings.Contains(detailText, needle) {
			t.Fatalf("audit_log detail leaked key material fragment %q", needle)
		}
	}
}
