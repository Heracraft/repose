package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/keys"
)

func init() {
	validateKeyBackend = validateKeyBackendWS
}

func (c Config) dekConfig() keys.DEKConfig {
	return keys.DEKConfig{
		Backend:               c.KeyBackend,
		KMSKeyID:              c.KeyKMSKeyID,
		AWSRegion:             c.AWSRegion,
		FileDir:               c.KeyFileDir,
		FilePrimary:           c.KeyFilePrimary,
		FileAutoInit:          c.KeyFileAutoInit,
		AzureVaultURL:         c.KeyVaultURL,
		AzureKeyName:          c.KeyVaultKeyName,
		FallbackAzureVaultURL: c.KeyFallbackAzureVaultURL,
		FallbackAzureKeyName:  c.KeyFallbackAzureKeyName,
		Dev:                   c.Dev,
	}
}

func resolveOIDCBackend(c Config) (string, error) {
	b := strings.TrimSpace(c.OIDCKeyBackend)
	if b == "" {
		if strings.TrimSpace(c.OIDCKeyVaultURL) != "" {
			return keys.BackendAzureKV, nil
		}
		if c.Dev {
			return "dev", nil
		}
		return "", nil
	}
	switch b {
	case keys.BackendAWSKMS:
		if strings.TrimSpace(c.OIDCKMSKeyID) == "" {
			return "", errors.New("OIDC_KMS_KEY_ID is required when OIDC_KEY_BACKEND=aws-kms")
		}
	case keys.BackendAzureKV:
		if strings.TrimSpace(c.OIDCKeyVaultURL) == "" {
			return "", errors.New("OIDC_KEYVAULT_URL is required when OIDC_KEY_BACKEND=azure-kv")
		}
	case keys.BackendFile:
		if strings.TrimSpace(c.KeyFileDir) == "" {
			return "", errors.New("KEY_FILE_DIR is required when OIDC_KEY_BACKEND=file")
		}
	default:
		return "", fmt.Errorf("OIDC_KEY_BACKEND must be aws-kms, azure-kv, or file (got %q)", b)
	}
	return b, nil
}

func validateKeyBackendWS(c Config) error {
	if c.KeyVault == nil {
		if _, err := keys.ResolveDEKBackend(c.dekConfig()); err != nil {
			return err
		}
	}
	if _, err := resolveOIDCBackend(c); err != nil {
		return err
	}
	if strings.TrimSpace(c.OIDCExtraJWKSJSON) != "" {
		if _, err := oidc.ParseExtraJWKS(c.OIDCExtraJWKSJSON); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) setupOIDCSigner(ctx context.Context) (oidc.Signer, error) {
	backend, err := resolveOIDCBackend(a.cfg)
	if err != nil {
		return nil, err
	}
	if backend == "" {
		return nil, nil
	}
	var primary oidc.Signer
	switch backend {
	case keys.BackendAWSKMS:
		primary, err = oidc.NewAWSSigner(ctx, a.cfg.AWSRegion, a.cfg.OIDCKMSKeyID)
		if err != nil {
			return nil, err
		}
	case keys.BackendAzureKV:
		primary, err = oidc.NewAzureSigner(a.cfg.OIDCKeyVaultURL, a.cfg.OIDCKeyName, nil)
		if err != nil {
			return nil, err
		}
	case keys.BackendFile:
		oidcDir, err := keys.PurposeDir(a.cfg.KeyFileDir, keys.PurposeOIDC)
		if err != nil {
			return nil, err
		}
		primary, err = oidc.NewFileSigner(oidcDir, keys.FileOptions{
			Primary:  a.cfg.KeyFilePrimary,
			AutoInit: a.cfg.KeyFileAutoInit,
		})
		if err != nil {
			return nil, err
		}
	case "dev":
		primary, err = oidc.NewLocalSigner("dev")
		if err != nil {
			return nil, err
		}
		a.log.Warn("REPOSE_DEV=1: the OIDC issuer signs with an in-memory key", "event", "dev_oidc")
	}

	var extraSigners []oidc.Signer
	if extraID := strings.TrimSpace(a.cfg.OIDCExtraKMSKeyID); extraID != "" {
		es, err := oidc.NewAWSSigner(ctx, a.cfg.AWSRegion, extraID)
		if err != nil {
			return nil, fmt.Errorf("oidc extra kms signer: %w", err)
		}
		extraSigners = append(extraSigners, es)
	}
	extraJWKs, err := oidc.ParseExtraJWKS(a.cfg.OIDCExtraJWKSJSON)
	if err != nil {
		return nil, err
	}
	if len(extraSigners) > 0 || len(extraJWKs) > 0 {
		return oidc.NewCompositeSigner(primary, extraSigners, extraJWKs)
	}
	return primary, nil
}
