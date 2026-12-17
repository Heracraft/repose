package app_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"path/filepath"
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
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/keys"
)

func TestConfigValidateParkKeyBackend(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*app.Config)
		wantErr string
	}{
		{
			name: "unset park key backend keeps legacy azure deploys valid",
			mutate: func(c *app.Config) {
				c.KeyVaultURL = "https://kv.vault.azure.net/"
			},
		},
		{
			name: "aws-kms without PARK_KMS_KEY_ID fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.ParkKeyBackend = "aws-kms"
			},
			wantErr: "PARK_KMS_KEY_ID is required",
		},
		{
			name: "aws-kms with PARK_KMS_KEY_ID succeeds",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.ParkKeyBackend = "aws-kms"
				c.ParkKMSKeyID = "alias/repose-park-wrap"
			},
		},
		{
			name: "file without PARK_KEY_FILE_DIR or KEY_FILE_DIR fails closed",
			mutate: func(c *app.Config) {
				c.KeyVaultURL = "https://kv.vault.azure.net/"
				c.ParkKeyBackend = "file"
			},
			wantErr: "PARK_KEY_FILE_DIR (or KEY_FILE_DIR) is required",
		},
		{
			name: "file falls back to KEY_FILE_DIR cleanly",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.ParkKeyBackend = "file"
			},
		},
		{
			name: "file accepts explicit PARK_KEY_FILE_DIR",
			mutate: func(c *app.Config) {
				c.KeyVaultURL = "https://kv.vault.azure.net/"
				c.ParkKeyBackend = "file"
				c.ParkKeyFileDir = "/tmp/park-keys"
			},
		},
		{
			name: "azure-kv without KEYVAULT_URL fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.ParkKeyBackend = "azure-kv"
			},
			wantErr: "KEYVAULT_URL is required",
		},
		{
			name: "azure-kv with KEYVAULT_URL succeeds",
			mutate: func(c *app.Config) {
				c.KeyVaultURL = "https://kv.vault.azure.net/"
				c.ParkKeyBackend = "azure-kv"
			},
		},
		{
			name: "unknown park key backend fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/tmp/keys"
				c.ParkKeyBackend = "openbao"
			},
			wantErr: "PARK_KEY_BACKEND must be aws-kms, file, or azure-kv",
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

func TestAppWiresFileParkKeyWrapperEndToEnd(t *testing.T) {
	t.Setenv("POLAR_ACCESS_TOKEN", "")
	keyDir := t.TempDir()
	if _, err := keys.InitDir(keyDir); err != nil {
		t.Fatal(err)
	}

	dbURL := testdb.URL(t)
	cfg := app.Config{
		Mode:            "all",
		Listen:          freePort(t),
		GRPCListen:      freePort(t),
		InternalListen:  freePort(t),
		MetricsListen:   freePort(t),
		DatabaseURL:     dbURL,
		Dev:             true,
		KeyBackend:      keys.BackendFile,
		KeyFileDir:      keyDir,
		ParkKeyBackend:  keys.BackendFile,
		APIResource:     "https://api.test",
		GatewayHost:     "ssh.test",
		GatewayPort:     22,
		ReplicaID:       "test-parkkey",
		GRPCServerNames: []string{"127.0.0.1"},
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
	t.Cleanup(func() {
		cancel()
		<-done
	})

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if res, err := http.Get("http://" + cfg.Listen + "/healthz"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}

	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	tok, err := hostmgr.MintJoinToken(ctx, pool, "self-host-1", "metal", "epyc", "dc1", false)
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
		Info:      &hostdv1.HostInfo{Hostname: "self-host-1", MemBytes: 32 << 30, Vcpus: 8, Cores: 4},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := pool.Exec(ctx, "update hosts set state = 'ready' where id = $1", regResp.HostId); err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(regResp.ClientCert, regResp.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	hostID := uuid.MustParse(regResp.HostId)
	hostDial := func(context.Context) (hostdv1.HostServiceClient, func(), error) {
		conn, err := grpc.NewClient(cfg.GRPCListen, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			RootCAs: a.HostCA().Pool(), ServerName: "127.0.0.1", Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13,
		})))
		if err != nil {
			return nil, nil, err
		}
		return hostdv1.NewHostServiceClient(conn), func() { _ = conn.Close() }, nil
	}

	// Self-hoster KEY_BACKEND=file + PARK_KEY_BACKEND=file roundtrip through APISealer.
	sealer, err := park.NewAPISealer(hostID, filepath.Join(t.TempDir(), park.APISealerCacheFile), hostDial)
	if err != nil {
		t.Fatal(err)
	}
	if err := sealer.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	imgKey, err := park.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, keyID, err := sealer.Wrap(imgKey)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	if !strings.HasPrefix(keyID, keys.PrefixFile) {
		t.Fatalf("keyID = %q, want file: prefix", keyID)
	}
	got, err := sealer.Unwrap(park.WithUnwrapAudit(ctx, uuid.New().String(), park.UnwrapReasonUnpark), wrapped, keyID)
	if err != nil {
		t.Fatalf("Unwrap: %v", err)
	}
	if !bytes.Equal(got, imgKey) {
		t.Fatal("unwrapped key mismatch")
	}

	// Empty request fails with InvalidArgument (proving RPC is wired, not Unimplemented).
	client, closeFn, err := hostDial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	_, err = client.UnwrapParkKey(ctx, &hostdv1.UnwrapParkKeyRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("UnwrapParkKey empty code = %s, want InvalidArgument", status.Code(err))
	}
}
