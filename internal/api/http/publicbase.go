package httpapi

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/db"
)

// publicBaseTTL is how long the answer is kept, here and by whoever asks.
const publicBaseTTL = time.Minute

type publicBases struct {
	mu   sync.Mutex
	kept map[string]publicBase // by image arch
}

type publicBase struct {
	at   time.Time
	base *basefetch.Base // nil: none is published
}

// publicBase is GET /v1/public/base?arch=arm64 (DECISIONS I-2676): the base
// image a new host downloads before it has joined. No token: the files are
// public and so are their names. Nothing boots on this answer; the api names
// the image again over the host's own connection.
func (s *Server) publicBase(w http.ResponseWriter, r *http.Request) error {
	arch := store.ImageArch(r.URL.Query().Get("arch"))
	if arch == "" {
		return errf("invalid", "arch must be arm64 or amd64")
	}
	s.bases.mu.Lock()
	defer s.bases.mu.Unlock()
	k, ok := s.bases.kept[arch]
	if !ok || time.Since(k.at) >= publicBaseTTL {
		k = publicBase{at: time.Now()}
		v, err := store.LatestErofsBase(r.Context(), s.d.Pool, arch)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return err
		}
		if err == nil {
			parts, err := store.BaseInParts(r.Context(), s.d.Pool)
			if err != nil {
				return err
			}
			if f, ok := v.Files(arch); ok {
				if !parts {
					f.BlocksURL, f.BlocksSHA256 = "", ""
				}
				k.base = &basefetch.Base{Version: v.Version, URL: f.RootfsURL, SHA256: f.RootfsSHA256, KernelURL: f.KernelURL, KernelSHA256: f.KernelSHA256,
					InitramfsURL: f.InitramfsURL, InitramfsSHA256: f.InitramfsSHA256,
					BlocksURL: f.BlocksURL, BlocksSHA256: f.BlocksSHA256}
				if v.KernelVersion != nil {
					k.base.KernelVersion = *v.KernelVersion
				}
			}
		}
		if s.bases.kept == nil {
			s.bases.kept = map[string]publicBase{}
		}
		s.bases.kept[arch] = k
	}
	if k.base == nil {
		return errf("not_found", "no base image is published for %s", arch)
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	writeJSON(w, http.StatusOK, k.base)
	return nil
}
