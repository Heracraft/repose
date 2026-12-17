package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/app"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/keys"
)

func baseProdConfig() app.Config {
	return app.Config{
		Mode:            "all",
		DatabaseURL:     "postgres://u:p@localhost/db",
		LogtoIssuer:     "https://auth.example.com",
		LogtoM2MID:      "m2m-id",
		LogtoM2MSecret:  "m2m-secret",
		GRPCServerNames: []string{"api.example.com"},
	}
}

func TestConfigValidateKeyAndOIDCBackendsFailClosed(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*app.Config)
		wantErr string
	}{
		{
			name:    "prod unset KEY_BACKEND fails closed without file fallback",
			mutate:  func(c *app.Config) { c.KeyFileDir = "/var/lib/repose/keys" },
			wantErr: "KEY_BACKEND is required",
		},
		{
			name:   "legacy KEYVAULT_URL infers azure-kv",
			mutate: func(c *app.Config) { c.KeyVaultURL = "https://kv.vault.azure.net/" },
		},
		{
			name:    "aws-kms without KEY_KMS_KEY_ID fails closed",
			mutate:  func(c *app.Config) { c.KeyBackend = "aws-kms" },
			wantErr: "KEY_KMS_KEY_ID is required",
		},
		{
			name: "aws-kms valid",
			mutate: func(c *app.Config) {
				c.KeyBackend = "aws-kms"
				c.KeyKMSKeyID = "alias/repose-dek-kek"
			},
		},
		{
			name:    "file without KEY_FILE_DIR fails closed",
			mutate:  func(c *app.Config) { c.KeyBackend = "file" },
			wantErr: "KEY_FILE_DIR is required",
		},
		{
			name: "file valid",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/var/lib/repose/keys"
			},
		},
		{
			name:    "unknown KEY_BACKEND fails closed",
			mutate:  func(c *app.Config) { c.KeyBackend = "bogus" },
			wantErr: "KEY_BACKEND must be",
		},
		{
			name: "OIDC aws-kms missing key id fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "aws-kms"
				c.KeyKMSKeyID = "alias/repose-dek-kek"
				c.OIDCKeyBackend = "aws-kms"
			},
			wantErr: "OIDC_KMS_KEY_ID is required",
		},
		{
			name: "OIDC file missing KEY_FILE_DIR fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "aws-kms"
				c.KeyKMSKeyID = "alias/repose-dek-kek"
				c.OIDCKeyBackend = "file"
			},
			wantErr: "KEY_FILE_DIR is required",
		},
		{
			name: "malformed OIDC_EXTRA_JWKS_JSON fails closed",
			mutate: func(c *app.Config) {
				c.KeyBackend = "file"
				c.KeyFileDir = "/var/lib/repose/keys"
				c.OIDCExtraJWKSJSON = "{not-json"
			},
			wantErr: "OIDC_EXTRA_JWKS_JSON",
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

func TestAppStartsWithFileKeyAndOIDCBackend(t *testing.T) {
	t.Setenv("POLAR_ACCESS_TOKEN", "")
	url := testdb.URL(t)
	keyDir := t.TempDir()
	if _, err := keys.InitDir(keyDir); err != nil {
		t.Fatal(err)
	}

	// Add a second static JWK via OIDC_EXTRA_JWKS_JSON to prove CompositeSigner wiring end-to-end.
	extraSigner, err := oidc.NewLocalSigner("legacy-azure-v1")
	if err != nil {
		t.Fatal(err)
	}
	extraPubs, err := extraSigner.Keys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	extraJSON, err := json.Marshal(map[string]any{"keys": extraPubs})
	if err != nil {
		t.Fatal(err)
	}

	cfg := app.Config{
		Mode:              "all",
		Listen:            freePort(t),
		GRPCListen:        freePort(t),
		InternalListen:    freePort(t),
		MetricsListen:     freePort(t),
		DatabaseURL:       url,
		Dev:               true,
		KeyBackend:        keys.BackendFile,
		KeyFileDir:        keyDir,
		OIDCIssuer:        "https://id.selfhosted.test",
		OIDCKeyBackend:    keys.BackendFile,
		OIDCExtraJWKSJSON: string(extraJSON),
		APIResource:       "https://api.test",
		GatewayHost:       "ssh.test",
		GatewayPort:       22,
		ReplicaID:         "test-file",
		GRPCServerNames:   []string{"127.0.0.1"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a, err := app.New(ctx, cfg, "test")
	if err != nil {
		t.Fatalf("app.New with file key backend: %v", err)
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

	// Verify /jwks.json publishes BOTH the file-backed primary key AND the static extra JWK.
	res, err := http.Get("http://" + cfg.Listen + "/jwks.json")
	if err != nil {
		t.Fatalf("GET /jwks.json: %v", err)
	}
	var set struct{ Keys []oidc.JWK }
	if err := json.NewDecoder(res.Body).Decode(&set); err != nil {
		t.Fatalf("decode jwks: %v", err)
	}
	_ = res.Body.Close()
	if len(set.Keys) != 2 {
		t.Fatalf("expected 2 JWKs (file primary + extra static), got %d: %+v", len(set.Keys), set.Keys)
	}
	if !strings.HasPrefix(set.Keys[0].Kid, "file:") || set.Keys[1].Kid != "legacy-azure-v1" {
		t.Fatalf("unexpected JWKs order/kids: %+v", set.Keys)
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
