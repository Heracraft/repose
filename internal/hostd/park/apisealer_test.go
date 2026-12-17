package park

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/keys"
)

type stubHostServiceClient struct {
	hostdv1.HostServiceClient
	getPub func(ctx context.Context, in *hostdv1.GetParkPublicKeyRequest) (*hostdv1.GetParkPublicKeyResponse, error)
	unwrap func(ctx context.Context, in *hostdv1.UnwrapParkKeyRequest) (*hostdv1.UnwrapParkKeyResponse, error)
}

func (c *stubHostServiceClient) GetParkPublicKey(ctx context.Context, in *hostdv1.GetParkPublicKeyRequest, _ ...grpc.CallOption) (*hostdv1.GetParkPublicKeyResponse, error) {
	return c.getPub(ctx, in)
}

func (c *stubHostServiceClient) UnwrapParkKey(ctx context.Context, in *hostdv1.UnwrapParkKeyRequest, _ ...grpc.CallOption) (*hostdv1.UnwrapParkKeyResponse, error) {
	return c.unwrap(ctx, in)
}

func TestAPISealerOfflineWrapFromCacheAndOnlineUnwrap(t *testing.T) {
	ctx := context.Background()
	hostID := uuid.New()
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

	var gotAuditReq *hostdv1.UnwrapParkKeyRequest
	client := &stubHostServiceClient{
		getPub: func(ctx context.Context, _ *hostdv1.GetParkPublicKeyRequest) (*hostdv1.GetParkPublicKeyResponse, error) {
			pub, ver, err := fileWrapper.PublicKey(ctx)
			if err != nil {
				return nil, err
			}
			der, err := x509.MarshalPKIXPublicKey(pub)
			if err != nil {
				return nil, err
			}
			return &hostdv1.GetParkPublicKeyResponse{PublicKeyDer: der, KeyId: ver}, nil
		},
		unwrap: func(ctx context.Context, req *hostdv1.UnwrapParkKeyRequest) (*hostdv1.UnwrapParkKeyResponse, error) {
			gotAuditReq = req
			plain, err := fileWrapper.Unwrap(ctx, req.WrappedKey, req.KeyId)
			if err != nil {
				return nil, status.Error(codes.Unavailable, err.Error())
			}
			defer keys.Wipe(plain)
			if len(plain) != APIEnvelopeBytes || !bytes.Equal(plain[:HostBindingBytes], hostID[:]) {
				return nil, status.Error(codes.PermissionDenied, "host mismatch")
			}
			out := make([]byte, KeyBytes)
			copy(out, plain[HostBindingBytes:])
			return &hostdv1.UnwrapParkKeyResponse{Key: out}, nil
		},
	}
	onlineDial := func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		return client, func() {}, nil
	}

	cachePath := filepath.Join(t.TempDir(), APISealerCacheFile)
	s1, err := NewAPISealer(hostID, cachePath, onlineDial)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Ready(); err == nil {
		t.Fatal("Ready() before Refresh succeeded, want error")
	}
	if err := s1.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if err := s1.Ready(); err != nil {
		t.Fatalf("Ready() after Refresh: %v", err)
	}

	// Verify park-pub.json exists with mode 0600 and no leftover temp files.
	info, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat %s: %v", cachePath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("cache file mode = %o, want 0600", perm)
	}
	entries, err := os.ReadDir(filepath.Dir(cachePath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != APISealerCacheFile {
		t.Fatalf("unexpected cache dir entries: %v", entries)
	}

	// Simulate reboot before network/API is reachable: new APISealer loads
	// park-pub.json at construction and Wraps completely offline!
	dialCalls := 0
	offlineDial := func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		dialCalls++
		return nil, nil, errors.New("network unreachable")
	}
	sOffline, err := NewAPISealer(hostID, cachePath, offlineDial)
	if err != nil {
		t.Fatal(err)
	}
	if err := sOffline.Ready(); err != nil {
		t.Fatalf("offline Ready() from cache failed: %v", err)
	}
	imgKey, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, keyID, err := sOffline.Wrap(imgKey)
	if err != nil {
		t.Fatalf("offline Wrap: %v", err)
	}
	if dialCalls != 0 {
		t.Fatalf("Wrap dialed API %d times, want 0", dialCalls)
	}

	// Online Unwrap recovers exact 64-byte image key and propagates audit context.
	gid := uuid.New().String()
	uctx := WithUnwrapAudit(ctx, gid, UnwrapReasonThaw)
	gotKey, err := s1.Unwrap(uctx, wrapped, keyID)
	if err != nil {
		t.Fatalf("Unwrap: %v", err)
	}
	if !bytes.Equal(gotKey, imgKey) {
		t.Fatal("unwrapped key mismatch")
	}
	if gotAuditReq == nil || gotAuditReq.GuestId != gid || gotAuditReq.Reason != UnwrapReasonThaw {
		t.Fatalf("audit req = %+v, want guest_id=%s reason=%s", gotAuditReq, gid, UnwrapReasonThaw)
	}
}

func TestAPISealerEnvelopeFormatAndCorruptCacheRecovery(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	hostID := uuid.New()
	cachePath := filepath.Join(t.TempDir(), APISealerCacheFile)
	if err := os.WriteFile(cachePath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}

	dial := func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		return &stubHostServiceClient{
			getPub: func(context.Context, *hostdv1.GetParkPublicKeyRequest) (*hostdv1.GetParkPublicKeyResponse, error) {
				return &hostdv1.GetParkPublicKeyResponse{
					PublicKeyDer: der,
					KeyId:        "aws-kms:11111111-2222-3333-4444-555555555555",
				}, nil
			},
		}, func() {}, nil
	}

	// Corrupt cache must not fail construction; Refresh repairs it.
	s, err := NewAPISealer(hostID, cachePath, dial)
	if err != nil {
		t.Fatalf("NewAPISealer with corrupt cache: %v", err)
	}
	if err := s.Ready(); err == nil {
		t.Fatal("Ready() should fail on corrupt cache before Refresh")
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh over corrupt cache: %v", err)
	}

	// Wrong key length rejected.
	if _, _, err := s.Wrap(make([]byte, 32)); err == nil {
		t.Fatal("Wrap(32 bytes) succeeded, want error")
	}

	imgKey, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, keyID, err := s.Wrap(imgKey)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	if keyID != "aws-kms:11111111-2222-3333-4444-555555555555" {
		t.Fatalf("keyID = %q", keyID)
	}
	plain, err := rsa.DecryptOAEP(sha256.New(), nil, priv, wrapped, nil)
	if err != nil {
		t.Fatalf("raw DecryptOAEP: %v", err)
	}
	if len(plain) != APIEnvelopeBytes {
		t.Fatalf("envelope len = %d, want %d", len(plain), APIEnvelopeBytes)
	}
	if !bytes.Equal(plain[:HostBindingBytes], hostID[:]) {
		t.Fatal("envelope host_id prefix mismatch")
	}
	if !bytes.Equal(plain[HostBindingBytes:], imgKey) {
		t.Fatal("envelope image key suffix mismatch")
	}
}

func TestKeyGoneClassification(t *testing.T) {
	hostID := uuid.New()
	makeErrSealer := func(rpcErr error) *APISealer {
		s, err := NewAPISealer(hostID, "", func(context.Context) (hostdv1.HostServiceClient, func(), error) {
			return &stubHostServiceClient{
				unwrap: func(context.Context, *hostdv1.UnwrapParkKeyRequest) (*hostdv1.UnwrapParkKeyResponse, error) {
					return nil, rpcErr
				},
			}, func() {}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	_, wrappedNotFoundErr := makeErrSealer(status.Error(codes.NotFound, "key deleted")).Unwrap(context.Background(), []byte("ct"), "aws-kms:abc")
	_, wrappedUnavailErr := makeErrSealer(status.Error(codes.Unavailable, "kms timeout")).Unwrap(context.Background(), []byte("ct"), "aws-kms:abc")
	_, wrappedDeniedErr := makeErrSealer(status.Error(codes.PermissionDenied, "host mismatch")).Unwrap(context.Background(), []byte("ct"), "aws-kms:abc")
	_, wrappedInternalErr := makeErrSealer(status.Error(codes.Internal, "db blip")).Unwrap(context.Background(), []byte("ct"), "aws-kms:abc")

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"bare grpc NotFound", status.Error(codes.NotFound, "gone"), true},
		{"wrapped grpc NotFound from APISealer", wrappedNotFoundErr, true},
		{"wrapped grpc Unavailable from APISealer", wrappedUnavailErr, false},
		{"wrapped grpc PermissionDenied from APISealer", wrappedDeniedErr, false},
		{"wrapped grpc Internal from APISealer", wrappedInternalErr, false},
		{"bare grpc DeadlineExceeded", status.Error(codes.DeadlineExceeded, "timeout"), false},
		{"bare grpc Unauthenticated", status.Error(codes.Unauthenticated, "no cert"), false},
		{"bare grpc Unimplemented", status.Error(codes.Unimplemented, "off"), false},
		{"context deadline exceeded", context.DeadlineExceeded, false},
		{"network error", fmt.Errorf("dial: %w", errors.New("connection refused")), false},
		{"legacy azure 404", &azcore.ResponseError{StatusCode: http.StatusNotFound}, true},
		{"legacy azure 403 disabled", fmt.Errorf("key disabled: %w", &azcore.ResponseError{StatusCode: http.StatusForbidden}), true},
		{"legacy azure 403 policy missing", fmt.Errorf("forbidden: %w", &azcore.ResponseError{StatusCode: http.StatusForbidden}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := KeyGone(tc.err); got != tc.want {
				t.Fatalf("KeyGone(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
