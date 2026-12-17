package keys

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// DEKConfig describes the control-plane DEK wrapping backend configuration
// shared by cmd/api and repose-admin.
type DEKConfig struct {
	Backend               string // KEY_BACKEND: aws-kms | azure-kv | file
	KMSKeyID              string // KEY_KMS_KEY_ID
	AWSRegion             string // AWS_REGION
	FileDir               string // KEY_FILE_DIR (base dir; uses <FileDir>/dek)
	FilePrimary           string // KEY_FILE_PRIMARY
	FileAutoInit          bool   // KEY_FILE_AUTO_INIT=1
	AzureVaultURL         string // KEYVAULT_URL
	AzureKeyName          string // KEYVAULT_KEY_NAME
	FallbackAzureVaultURL string // KEY_FALLBACK_AZURE_VAULT_URL
	FallbackAzureKeyName  string // KEY_FALLBACK_AZURE_KEY_NAME
	Dev                   bool   // REPOSE_DEV=1
}

// ResolveDEKBackend returns the effective DEK backend name ("aws-kms",
// "azure-kv", "file", or "dev") and validates required fields fail-closed.
// Production never silently falls back to "file".
func ResolveDEKBackend(c DEKConfig) (string, error) {
	b := strings.TrimSpace(c.Backend)
	if b == "" {
		switch {
		case strings.TrimSpace(c.AzureVaultURL) != "":
			b = BackendAzureKV
		case c.Dev:
			return "dev", nil
		default:
			return "", errors.New("KEY_BACKEND is required (aws-kms, azure-kv, or file), or set KEYVAULT_URL (legacy) or REPOSE_DEV=1")
		}
	}
	switch b {
	case BackendAWSKMS:
		if strings.TrimSpace(c.KMSKeyID) == "" {
			return "", errors.New("KEY_KMS_KEY_ID is required when KEY_BACKEND=aws-kms")
		}
	case BackendAzureKV:
		if strings.TrimSpace(c.AzureVaultURL) == "" {
			return "", errors.New("KEYVAULT_URL is required when KEY_BACKEND=azure-kv")
		}
	case BackendFile:
		if strings.TrimSpace(c.FileDir) == "" {
			return "", errors.New("KEY_FILE_DIR is required when KEY_BACKEND=file")
		}
	default:
		return "", fmt.Errorf("KEY_BACKEND must be aws-kms, azure-kv, or file (got %q)", b)
	}
	return b, nil
}

// NewDEKWrapper constructs the configured DEK Wrapper (including MultiWrapper
// cutover fallback when FallbackAzureVaultURL is set). Returns (nil, nil) when
// ResolveDEKBackend returns "dev" so the caller can supply its in-memory dev KV.
func NewDEKWrapper(ctx context.Context, c DEKConfig) (Wrapper, error) {
	backend, err := ResolveDEKBackend(c)
	if err != nil {
		return nil, err
	}
	if backend == "dev" {
		return nil, nil
	}
	var primary Wrapper
	switch backend {
	case BackendAWSKMS:
		client, err := NewAWSKMSClient(ctx, c.AWSRegion)
		if err != nil {
			return nil, err
		}
		primary, err = NewAWSKMSSymmetric(client, c.KMSKeyID)
		if err != nil {
			return nil, err
		}
	case BackendAzureKV:
		keyName := strings.TrimSpace(c.AzureKeyName)
		if keyName == "" {
			keyName = "repose-dek-kek"
		}
		primary, err = NewAzureKVWrapper(c.AzureVaultURL, keyName, nil)
		if err != nil {
			return nil, err
		}
	case BackendFile:
		dekDir, err := PurposeDir(c.FileDir, PurposeDEK)
		if err != nil {
			return nil, err
		}
		primary, err = NewFileWrapper(dekDir, FileOptions{
			Primary:  c.FilePrimary,
			AutoInit: c.FileAutoInit,
		})
		if err != nil {
			return nil, err
		}
	}

	if fbURL := strings.TrimSpace(c.FallbackAzureVaultURL); fbURL != "" && backend != BackendAzureKV {
		fbName := strings.TrimSpace(c.FallbackAzureKeyName)
		if fbName == "" {
			fbName = strings.TrimSpace(c.AzureKeyName)
		}
		if fbName == "" {
			fbName = "repose-dek-kek"
		}
		fb, err := NewAzureKVWrapper(fbURL, fbName, nil)
		if err != nil {
			return nil, fmt.Errorf("keys: fallback azure kv: %w", err)
		}
		return NewMultiWrapper(primary, map[string]Wrapper{
			BackendAzureKV: fb,
			"":             fb, // legacy unprefixed 32-hex Azure KV versions
		})
	}
	return primary, nil
}

// ParkConfig describes the control-plane asymmetric park/freeze wrapping key
// configuration for fleet hosts (consumed by WS-C's api-grpc ParkKeyWrapper).
type ParkConfig struct {
	Backend       string // PARK_KEY_BACKEND: aws-kms | file | azure-kv
	KMSKeyID      string // PARK_KMS_KEY_ID
	AWSRegion     string // AWS_REGION
	FileDir       string // PARK_KEY_FILE_DIR (or <KEY_FILE_DIR>/park)
	KeyFileDir    string // KEY_FILE_DIR fallback when FileDir is empty
	FilePrimary   string // KEY_FILE_PRIMARY
	FileAutoInit  bool   // KEY_FILE_AUTO_INIT=1
	AzureVaultURL string // optional Azure KV URL
	AzureKeyName  string // optional Azure KV key name
}

// NewParkWrapper constructs a PublicWrapper for fleet host park/freeze image
// keys (WS-C). Returns (nil, nil) when Backend is empty (park key RPC disabled).
func NewParkWrapper(ctx context.Context, c ParkConfig) (PublicWrapper, error) {
	b := strings.TrimSpace(c.Backend)
	if b == "" {
		return nil, nil
	}
	switch b {
	case BackendAWSKMS:
		if strings.TrimSpace(c.KMSKeyID) == "" {
			return nil, errors.New("PARK_KMS_KEY_ID is required when PARK_KEY_BACKEND=aws-kms")
		}
		client, err := NewAWSKMSClient(ctx, c.AWSRegion)
		if err != nil {
			return nil, err
		}
		return NewAWSKMSAsymmetric(client, c.KMSKeyID)
	case BackendFile:
		dir := strings.TrimSpace(c.FileDir)
		if dir == "" {
			if strings.TrimSpace(c.KeyFileDir) == "" {
				return nil, errors.New("PARK_KEY_FILE_DIR (or KEY_FILE_DIR) is required when PARK_KEY_BACKEND=file")
			}
			var err error
			dir, err = PurposeDir(c.KeyFileDir, PurposePark)
			if err != nil {
				return nil, err
			}
		}
		return NewFileWrapper(dir, FileOptions{
			Primary:  c.FilePrimary,
			AutoInit: c.FileAutoInit,
		})
	case BackendAzureKV:
		if strings.TrimSpace(c.AzureVaultURL) == "" {
			return nil, errors.New("azure vault url is required when PARK_KEY_BACKEND=azure-kv")
		}
		keyName := strings.TrimSpace(c.AzureKeyName)
		if keyName == "" {
			keyName = "repose-park-wrap"
		}
		return NewAzureKVWrapper(c.AzureVaultURL, keyName, nil)
	default:
		return nil, fmt.Errorf("PARK_KEY_BACKEND must be aws-kms, file, or azure-kv (got %q)", b)
	}
}
