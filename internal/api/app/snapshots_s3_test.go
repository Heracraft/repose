package app_test

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/api/app"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestConfigValidateSnapshotBackend(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*app.Config)
		wantErr string
	}{
		{
			name: "s3 without bucket fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.SnapshotBackend = "s3"
			},
			wantErr: "SNAPSHOT_S3_BUCKET is required",
		},
		{
			name: "s3 valid with bucket and fallback",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.SnapshotBackend = "s3"
				c.SnapshotS3Bucket = "repose-snapshots"
				c.SnapshotS3Region = "us-east-1"
				c.BlobFallbackAzureURL = "https://snap.blob.core.windows.net/"
			},
		},
		{
			name: "invalid snapshot backend fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.SnapshotBackend = "gcs"
			},
			wantErr: "SNAPSHOT_BACKEND must be s3 or azure",
		},
		{
			name: "non-https azure fallback url fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.SnapshotBackend = "s3"
				c.SnapshotS3Bucket = "repose-snapshots"
				c.BlobFallbackAzureURL = "http://insecure.blob.core.windows.net/"
			},
			wantErr: "BLOB_FALLBACK_AZURE_URL must be an https:// URL",
		},
		{
			name: "legacy azure config remains valid",
			mutate: func(c *app.Config) {
				c.KeyVaultURL = "https://kv.vault.azure.net/"
				c.BlobAccountURL = "https://snap.blob.core.windows.net/"
				c.BlobContainer = "repose-snapshots"
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseProdConfig()
			tc.mutate(&cfg)
			err := cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestAppWiresS3SnapshotPresignerAndBlobMetric(t *testing.T) {
	t.Setenv("POLAR_ACCESS_TOKEN", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAIOSFODNN7EXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")

	// Minimal S3 mock handling HeadObject (404).
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer s3Srv.Close()

	dbURL := testdb.URL(t)
	cfg := app.Config{
		Mode:               "all",
		Listen:             freePort(t),
		GRPCListen:         freePort(t),
		InternalListen:     freePort(t),
		MetricsListen:      freePort(t),
		DatabaseURL:        dbURL,
		Dev:                true,
		SnapshotBackend:    "s3",
		SnapshotS3Bucket:   "repose-snapshots-test",
		SnapshotS3Region:   "us-east-1",
		SnapshotS3Endpoint: s3Srv.URL,
		APIResource:        "https://api.test",
		GatewayHost:        "ssh.test",
		GatewayPort:        22,
		ReplicaID:          "test-s3",
		GRPCServerNames:    []string{"127.0.0.1"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a, err := app.New(ctx, cfg, "test")
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if res, err := http.Get("http://" + cfg.Listen + "/healthz"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == 200 {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Confirm repose_api_blob_configured reports 1 for S3 backend.
	res, err := http.Get("http://" + cfg.MetricsListen + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	metricsBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if !strings.Contains(string(metricsBody), "repose_api_blob_configured 1") {
		t.Fatalf("expected repose_api_blob_configured 1 in metrics")
	}

	// Register a fleet host and verify PresignSnapshot is wired (not Unimplemented).
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	tok, err := hostmgr.MintJoinToken(ctx, pool, "aws-host-01", "aws", "m8i.8xlarge", "us-east-1", false)
	if err != nil {
		t.Fatal(err)
	}
	regConn, err := grpc.NewClient(cfg.GRPCListen, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs: a.HostCA().Pool(), ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13,
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = regConn.Close() }()
	regResp, err := hostdv1.NewHostServiceClient(regConn).Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: tok,
		Info:      &hostdv1.HostInfo{Hostname: "aws-host-01", MemBytes: 64 << 30, Vcpus: 16, Cores: 8},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	hostCert, err := tls.X509KeyPair(regResp.ClientCert, regResp.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	hostID := uuid.MustParse(regResp.HostId)
	if _, err := pool.Exec(ctx, "update hosts set state = 'ready' where id = $1", hostID); err != nil {
		t.Fatal(err)
	}
	uid := uuid.Must(uuid.NewV7())
	pid := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, 'alice')", uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'p', 'p', 'large', 'running', $3, 1024)", pid, uid, hostID); err != nil {
		t.Fatal(err)
	}

	hostConn, err := grpc.NewClient(cfg.GRPCListen, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs: a.HostCA().Pool(), ServerName: "127.0.0.1", Certificates: []tls.Certificate{hostCert}, MinVersion: tls.VersionTLS13,
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hostConn.Close() }()
	client := hostdv1.NewHostServiceClient(hostConn)

	statResp, err := client.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_STAT,
		BlobPath: uid.String() + "/" + pid.String() + "/2026-12-17T12-00-00.000000Z.img.zst",
	})
	if err != nil {
		t.Fatalf("PresignSnapshot OP_STAT via app gRPC: %v (code %s)", err, status.Code(err))
	}
	if statResp.Exists {
		t.Fatal("expected exists=false on empty mock S3")
	}

	// Verify unauthorized download is still refused through full App stack.
	_, err = client.PresignSnapshot(ctx, &hostdv1.PresignSnapshotRequest{
		Op:       hostdv1.PresignSnapshotRequest_OP_DOWNLOAD,
		BlobPath: uid.String() + "/" + pid.String() + "/2026-12-17T12-00-00.000000Z.img.zst",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("OP_DOWNLOAD without snapshot row = %v, want PermissionDenied", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("shutdown timed out")
	}
}
