package main

import (
	"strings"
	"testing"
)

func TestResolveKeyBackend(t *testing.T) {
	cases := []struct {
		name    string
		cfg     config
		want    string
		wantErr string
	}{
		{
			name:    "empty fails closed",
			cfg:     config{},
			wantErr: "CONNECTOR_PROXY_KEY_BACKEND is required",
		},
		{
			name: "legacy keyvault infers azure-kv",
			cfg:  config{VaultURL: "https://kv.vault.azure.net/"},
			want: "azure-kv",
		},
		{
			name: "legacy wrap key file infers file",
			cfg:  config{WrapKeyFile: "/tmp/wrap.pem"},
			want: "file",
		},
		{
			name:    "aws-kms missing key id",
			cfg:     config{KeyBackend: "aws-kms"},
			wantErr: "CONNECTOR_PROXY_KMS_KEY_ID is required",
		},
		{
			name: "aws-kms valid",
			cfg:  config{KeyBackend: "aws-kms", KMSKeyID: "alias/repose-connector-wrap"},
			want: "aws-kms",
		},
		{
			name:    "file missing dir and legacy file",
			cfg:     config{KeyBackend: "file"},
			wantErr: "CONNECTOR_PROXY_KEY_FILE_DIR",
		},
		{
			name: "file valid with dir",
			cfg:  config{KeyBackend: "file", KeyFileDir: "/var/lib/repose/keys/connector"},
			want: "file",
		},
		{
			name:    "unknown backend fails closed",
			cfg:     config{KeyBackend: "unknown"},
			wantErr: "CONNECTOR_PROXY_KEY_BACKEND must be",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveKeyBackend(tc.cfg)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got (%q, %v), want err containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
