package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/heracraft/repose/internal/keys"
)

func init() {
	configValidators = append(configValidators, validateParkKeyBackend)
}

func (c Config) parkKeyConfig() keys.ParkConfig {
	return keys.ParkConfig{
		Backend:       c.ParkKeyBackend,
		KMSKeyID:      c.ParkKMSKeyID,
		AWSRegion:     c.AWSRegion,
		FileDir:       c.ParkKeyFileDir,
		KeyFileDir:    c.KeyFileDir,
		FilePrimary:   c.KeyFilePrimary,
		FileAutoInit:  c.KeyFileAutoInit,
		AzureVaultURL: c.KeyVaultURL,
		AzureKeyName:  "repose-park-wrap",
	}
}

func validateParkKeyBackend(c Config) error {
	b := strings.TrimSpace(c.ParkKeyBackend)
	if b == "" {
		return nil
	}
	switch b {
	case keys.BackendAWSKMS:
		if strings.TrimSpace(c.ParkKMSKeyID) == "" {
			return errors.New("PARK_KMS_KEY_ID is required when PARK_KEY_BACKEND=aws-kms")
		}
	case keys.BackendFile:
		if strings.TrimSpace(c.ParkKeyFileDir) == "" && strings.TrimSpace(c.KeyFileDir) == "" {
			return errors.New("PARK_KEY_FILE_DIR (or KEY_FILE_DIR) is required when PARK_KEY_BACKEND=file")
		}
	case keys.BackendAzureKV:
		if strings.TrimSpace(c.KeyVaultURL) == "" {
			return errors.New("KEYVAULT_URL is required when PARK_KEY_BACKEND=azure-kv")
		}
	default:
		return fmt.Errorf("PARK_KEY_BACKEND must be aws-kms, file, or azure-kv (got %q)", b)
	}
	return nil
}

// setupParkKey wires HostService.GetParkPublicKey and HostService.UnwrapParkKey
// before the gRPC listener begins serving (DECISIONS I-2592, I-2598).
func (a *App) setupParkKey(ctx context.Context) error {
	if a.cfg.Mode == "http" {
		return nil
	}
	if strings.TrimSpace(a.cfg.ParkKeyBackend) == "" {
		return nil
	}
	w, err := keys.NewParkWrapper(ctx, a.cfg.parkKeyConfig())
	if err != nil {
		return fmt.Errorf("park key wrapper: %w", err)
	}
	if w == nil {
		return nil
	}
	a.hostMgr.SetParkKeyWrapper(w)
	a.log.Info("park key wrapper configured", "event", "park_key", "backend", strings.TrimSpace(a.cfg.ParkKeyBackend))
	return nil
}
