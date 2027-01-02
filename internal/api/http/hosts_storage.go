package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

func hostStorageJSON(cfg *snapshots.BYOStoreConfig) map[string]any {
	return map[string]any{
		"configured":      true,
		"bucket":          cfg.Bucket,
		"region":          cfg.Region,
		"endpoint":        cfg.Endpoint,
		"prefix":          cfg.Prefix,
		"disable_sse":     cfg.DisableSSE,
		"access_key_hint": cfg.AccessKeyHint,
		"updated_at":      cfg.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func (s *Server) byoStores() (*snapshots.BYOManager, error) {
	if s.d.BYOStores != nil {
		return s.d.BYOStores, nil
	}
	if s.d.Pool == nil || s.d.Secrets == nil {
		return nil, errf("unavailable", "remote snapshot storage is not configured on this server")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d.BYOStores == nil {
		s.d.BYOStores = snapshots.NewBYOManager(s.d.Pool, s.d.Secrets, s.d.Log)
	}
	return s.d.BYOStores, nil
}

func mapBYOStorageErr(err error) error {
	switch {
	case errors.Is(err, snapshots.ErrBYOInvalid):
		msg := strings.TrimPrefix(err.Error(), snapshots.ErrBYOInvalid.Error()+": ")
		return errf("invalid", "%s", msg)
	case errors.Is(err, snapshots.ErrBYOProbeFailed):
		msg := strings.TrimPrefix(err.Error(), snapshots.ErrBYOProbeFailed.Error()+": ")
		return errf("storage_probe_failed", "bucket probe failed: %s", msg)
	default:
		return err
	}
}

// getHostStorage is GET /v1/hosts/storage (DECISIONS I-3048): returns the
// account's BYO S3 snapshot storage metadata (never plaintext keys).
func (s *Server) getHostStorage(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	mgr, err := s.byoStores()
	if err != nil {
		return err
	}
	cfg, err := mgr.Get(r.Context(), u.ID)
	if errors.Is(err, db.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return nil
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, hostStorageJSON(cfg))
	return nil
}

// putHostStorage is PUT /v1/hosts/storage (DECISIONS I-3048): validates the
// bucket config and SSRF-safe endpoint, runs a live read/write/delete probe,
// seals credentials with secrets.Store, saves the store, and attaches all
// non-removed owned hosts of the account.
func (s *Server) putHostStorage(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	var body struct {
		Bucket          string `json:"bucket"`
		Region          string `json:"region"`
		Endpoint        string `json:"endpoint"`
		Prefix          string `json:"prefix"`
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		DisableSSE      bool   `json:"disable_sse"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	mgr, err := s.byoStores()
	if err != nil {
		return err
	}
	cfg, err := mgr.Upsert(r.Context(), u.ID, snapshots.BYOStoreInput{
		Bucket:          body.Bucket,
		Region:          body.Region,
		Endpoint:        body.Endpoint,
		Prefix:          body.Prefix,
		AccessKeyID:     body.AccessKeyID,
		SecretAccessKey: body.SecretAccessKey,
		DisableSSE:      body.DisableSSE,
	})
	if err != nil {
		return mapBYOStorageErr(err)
	}
	if _, err := store.Audit(r.Context(), s.d.Pool, "user:"+u.ID.String(), "host_storage_set", cfg.ID.String(), map[string]any{
		"store_id":    cfg.ID.String(),
		"region":      cfg.Region,
		"disable_sse": cfg.DisableSSE,
	}); err != nil {
		return err
	}
	obs.Logger(r.Context(), s.d.Log).Info("host remote snapshot storage saved", "event", "host_storage_set", "store_id", cfg.ID.String())
	writeJSON(w, http.StatusOK, hostStorageJSON(cfg))
	return nil
}

// testHostStorage is POST /v1/hosts/storage/test (DECISIONS I-3048): runs a
// live multipart put/stat/download/delete probe against the account's store.
func (s *Server) testHostStorage(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	mgr, err := s.byoStores()
	if err != nil {
		return err
	}
	if err := mgr.Test(r.Context(), u.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return errf("not_found", "no remote snapshot storage configured")
		}
		return mapBYOStorageErr(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// deleteHostStorage is DELETE /v1/hosts/storage (DECISIONS I-3048): detaches
// owned hosts and removes the stored bucket configuration without deleting any
// objects from the user's bucket.
func (s *Server) deleteHostStorage(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	mgr, err := s.byoStores()
	if err != nil {
		return err
	}
	if err := mgr.Delete(r.Context(), u.ID); err != nil {
		return err
	}
	if _, err := store.Audit(r.Context(), s.d.Pool, "user:"+u.ID.String(), "host_storage_rm", "user:"+u.ID.String(), nil); err != nil {
		return err
	}
	obs.Logger(r.Context(), s.d.Log).Info("host remote snapshot storage removed", "event", "host_storage_rm")
	writeJSON(w, http.StatusOK, map[string]any{"configured": false})
	return nil
}
