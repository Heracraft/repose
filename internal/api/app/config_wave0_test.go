package app

import "testing"

func TestFromEnvReadsWave0BackendVars(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost/db")
	t.Setenv("REPOSE_DEV", "1")
	t.Setenv("KEY_BACKEND", "aws-kms")
	t.Setenv("KEY_KMS_KEY_ID", "alias/repose-dek-kek")
	t.Setenv("KEY_FILE_DIR", "/var/lib/repose/keys")
	t.Setenv("KEY_FILE_PRIMARY", "20261217-abcd1234.pem")
	t.Setenv("KEY_FILE_AUTO_INIT", "1")
	t.Setenv("KEY_FALLBACK_AZURE_VAULT_URL", "https://kv.vault.azure.net/")
	t.Setenv("KEY_FALLBACK_AZURE_KEY_NAME", "custom-kek")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("OIDC_KEY_BACKEND", "aws-kms")
	t.Setenv("OIDC_KMS_KEY_ID", "alias/repose-oidc-signing")
	t.Setenv("OIDC_EXTRA_KMS_KEY_ID", "alias/repose-oidc-next")
	t.Setenv("OIDC_EXTRA_JWKS_JSON", `{"keys":[]}`)
	t.Setenv("SNAPSHOT_BACKEND", "s3")
	t.Setenv("SNAPSHOT_S3_BUCKET", "repose-snapshots-test")
	t.Setenv("SNAPSHOT_S3_REGION", "us-east-1")
	t.Setenv("SNAPSHOT_S3_ENDPOINT", "http://127.0.0.1:9000")
	t.Setenv("BLOB_FALLBACK_AZURE_URL", "https://snap.blob.core.windows.net/")
	t.Setenv("BLOB_FALLBACK_AZURE_CONTAINER", "legacy-snaps")
	t.Setenv("PARK_KEY_BACKEND", "aws-kms")
	t.Setenv("PARK_KMS_KEY_ID", "alias/repose-park-wrap")
	t.Setenv("PARK_KEY_FILE_DIR", "/var/lib/repose/keys/park")

	cfg, err := FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	checks := []struct {
		name string
		got  string
		want string
	}{
		{"KeyBackend", cfg.KeyBackend, "aws-kms"},
		{"KeyKMSKeyID", cfg.KeyKMSKeyID, "alias/repose-dek-kek"},
		{"KeyFileDir", cfg.KeyFileDir, "/var/lib/repose/keys"},
		{"KeyFilePrimary", cfg.KeyFilePrimary, "20261217-abcd1234.pem"},
		{"KeyFallbackAzureVaultURL", cfg.KeyFallbackAzureVaultURL, "https://kv.vault.azure.net/"},
		{"KeyFallbackAzureKeyName", cfg.KeyFallbackAzureKeyName, "custom-kek"},
		{"AWSRegion", cfg.AWSRegion, "us-east-1"},
		{"OIDCKeyBackend", cfg.OIDCKeyBackend, "aws-kms"},
		{"OIDCKMSKeyID", cfg.OIDCKMSKeyID, "alias/repose-oidc-signing"},
		{"OIDCExtraKMSKeyID", cfg.OIDCExtraKMSKeyID, "alias/repose-oidc-next"},
		{"OIDCExtraJWKSJSON", cfg.OIDCExtraJWKSJSON, `{"keys":[]}`},
		{"SnapshotBackend", cfg.SnapshotBackend, "s3"},
		{"SnapshotS3Bucket", cfg.SnapshotS3Bucket, "repose-snapshots-test"},
		{"SnapshotS3Region", cfg.SnapshotS3Region, "us-east-1"},
		{"SnapshotS3Endpoint", cfg.SnapshotS3Endpoint, "http://127.0.0.1:9000"},
		{"BlobFallbackAzureURL", cfg.BlobFallbackAzureURL, "https://snap.blob.core.windows.net/"},
		{"BlobFallbackAzureContainer", cfg.BlobFallbackAzureContainer, "legacy-snaps"},
		{"ParkKeyBackend", cfg.ParkKeyBackend, "aws-kms"},
		{"ParkKMSKeyID", cfg.ParkKMSKeyID, "alias/repose-park-wrap"},
		{"ParkKeyFileDir", cfg.ParkKeyFileDir, "/var/lib/repose/keys/park"},
	}
	for _, tc := range checks {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	if !cfg.KeyFileAutoInit {
		t.Error("KeyFileAutoInit = false, want true")
	}
}
