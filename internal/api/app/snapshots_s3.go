package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/heracraft/repose/internal/api/snapshots"
)

func init() {
	configValidators = append(configValidators, validateSnapshotBackend)
}

func resolveSnapshotBackend(c Config) (string, error) {
	b := strings.TrimSpace(c.SnapshotBackend)
	switch b {
	case "":
		if strings.TrimSpace(c.SnapshotS3Bucket) != "" {
			return snapshots.BackendS3, nil
		}
		if strings.TrimSpace(c.BlobAccountURL) != "" {
			return snapshots.BackendAzure, nil
		}
		return "", nil
	case snapshots.BackendS3:
		if strings.TrimSpace(c.SnapshotS3Bucket) == "" {
			return "", errors.New("SNAPSHOT_S3_BUCKET is required when SNAPSHOT_BACKEND=s3")
		}
		return snapshots.BackendS3, nil
	case snapshots.BackendAzure:
		return snapshots.BackendAzure, nil
	default:
		return "", fmt.Errorf("SNAPSHOT_BACKEND must be s3 or azure (got %q)", b)
	}
}

func validateSnapshotBackend(c Config) error {
	backend, err := resolveSnapshotBackend(c)
	if err != nil {
		return err
	}
	if fb := strings.TrimSpace(c.BlobFallbackAzureURL); fb != "" {
		if _, perr := url.Parse(fb); perr != nil || !strings.HasPrefix(fb, "https://") {
			return fmt.Errorf("BLOB_FALLBACK_AZURE_URL must be an https:// URL (got %q)", fb)
		}
	}
	if backend == snapshots.BackendS3 {
		if ep := strings.TrimSpace(c.SnapshotS3Endpoint); ep != "" {
			u, perr := url.Parse(ep)
			if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("SNAPSHOT_S3_ENDPOINT must be an http(s):// URL (got %q)", ep)
			}
		}
	}
	return nil
}

// setupSnapshots configures the snapshot retention BlobStore and wires
// HostService.PresignSnapshot before the gRPC listener begins serving
// (DECISIONS I-2592, I-2597).
func (a *App) setupSnapshots(ctx context.Context) error {
	if a.cfg.Mode == "http" {
		return nil
	}
	backend, err := resolveSnapshotBackend(a.cfg)
	if err != nil {
		return err
	}
	switch backend {
	case snapshots.BackendS3:
		region := strings.TrimSpace(a.cfg.SnapshotS3Region)
		if region == "" {
			region = strings.TrimSpace(a.cfg.AWSRegion)
		}
		s3Store, err := snapshots.NewS3BlobStore(ctx, snapshots.S3Config{
			Bucket:   strings.TrimSpace(a.cfg.SnapshotS3Bucket),
			Region:   region,
			Endpoint: strings.TrimSpace(a.cfg.SnapshotS3Endpoint),
		})
		if err != nil {
			return fmt.Errorf("snapshot s3 store: %w", err)
		}
		if fbURL := strings.TrimSpace(a.cfg.BlobFallbackAzureURL); fbURL != "" {
			azFallback, err := snapshots.NewAzureBlob(fbURL, strings.TrimSpace(a.cfg.BlobFallbackAzureContainer), nil)
			if err != nil {
				return fmt.Errorf("snapshot azure fallback: %w", err)
			}
			multi := snapshots.NewMultiBlobStore(s3Store, azFallback)
			a.blob = multi
			a.hostMgr.SetSnapshotPresigner(multi)
			a.log.Info("snapshot store configured", "event", "snapshot_store", "backend", snapshots.BackendS3, "fallback", snapshots.BackendAzure)
			return nil
		}
		a.blob = s3Store
		a.hostMgr.SetSnapshotPresigner(s3Store)
		a.log.Info("snapshot store configured", "event", "snapshot_store", "backend", snapshots.BackendS3)
		return nil

	case snapshots.BackendAzure:
		if strings.TrimSpace(a.cfg.BlobAccountURL) == "" {
			return nil
		}
		b, err := snapshots.NewAzureBlob(a.cfg.BlobAccountURL, a.cfg.BlobContainer, nil)
		if err != nil {
			a.log.Error("blob store", "event", "blob_fail", "err", err.Error())
			return nil
		}
		a.blob = b
		return nil
	}
	return nil
}
