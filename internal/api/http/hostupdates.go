package httpapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostupdate"
)

// publicHostdChannel is GET /v1/public/hostd-channel (DECISIONS I-2064):
// the signed rollout channel every owned host's repose-hostd-update reads,
// served as `repose-admin rollout` stored it, with no token. 404 while
// none is published, which the updaters read as "take the newest
// release".
func (s *Server) publicHostdChannel(w http.ResponseWriter, r *http.Request) error {
	var b []byte
	if s.d.HostUpdates != nil {
		var err error
		if b, err = s.d.HostUpdates.Channel(r.Context()); err != nil {
			return err
		}
	}
	if b == nil {
		return errf("not_found", "no hostd rollout channel is published")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write(b)
	return nil
}

// setUpdateHold is PUT /v1/hosts/{id}/update-hold with {"hours": N}
// (DECISIONS I-2066): no new hostd reaches the account's host for N hours,
// at most a week, except a security release. The hold is stored and the
// grpc replica sends it to the host.
func (s *Server) setUpdateHold(w http.ResponseWriter, r *http.Request) error {
	if s.d.HostUpdates == nil {
		return errf("internal", "host updates are not configured")
	}
	u := userFrom(r.Context())
	h, err := s.accountHost(r, u)
	if err != nil {
		return err
	}
	if h.State == "retired" || h.State == "lost" {
		return errf("not_found", "host not found")
	}
	if h.State == "registering" {
		return withDetail(errf("conflict", "%s has not joined yet.", h.Name),
			map[string]any{"reason": "host_not_registered"})
	}
	var body struct {
		Hours int `json:"hours"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	max := int(hostupdate.MaxHold / time.Hour)
	if body.Hours < 1 || body.Hours > max {
		return withDetail(errf("invalid", "a hold is 1 to %d hours", max), map[string]any{"reason": "hours"})
	}
	ok, err := s.hostHolds(r, h.ID)
	if err != nil {
		return err
	}
	if !ok {
		return withDetail(errf("conflict", "%s runs a hostd that cannot hold updates; it takes this hold after its next update.", h.Name),
			map[string]any{"reason": "update_hold_unsupported"})
	}
	until := time.Now().Add(time.Duration(body.Hours) * time.Hour).UTC().Truncate(time.Second)
	if err := s.d.HostUpdates.SetHold(r.Context(), h.ID, &until); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"update_hold_until": until})
	return nil
}

// clearUpdateHold is DELETE /v1/hosts/{id}/update-hold.
func (s *Server) clearUpdateHold(w http.ResponseWriter, r *http.Request) error {
	if s.d.HostUpdates == nil {
		return errf("internal", "host updates are not configured")
	}
	u := userFrom(r.Context())
	h, err := s.accountHost(r, u)
	if err != nil {
		return err
	}
	if h.State == "retired" || h.State == "lost" {
		return errf("not_found", "host not found")
	}
	if err := s.d.HostUpdates.SetHold(r.Context(), h.ID, nil); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// hostHolds reports whether the host's hostd named update_hold.
func (s *Server) hostHolds(r *http.Request, id uuid.UUID) (bool, error) {
	if s.d.HostUpdates == nil {
		return false, errf("internal", "host updates are not configured")
	}
	var ok bool
	err := s.d.Pool.QueryRow(r.Context(), "select $2 = any(features) from hosts where id = $1", id, hostupdate.FeatureUpdateHold).Scan(&ok)
	return ok, err
}

// hostUpdateFields adds a host's hostd version, its last update and the
// owner's hold to its JSON (DECISIONS I-2065, I-2066).
func (s *Server) hostUpdateFields(r *http.Request, id uuid.UUID, row map[string]any) error {
	var version, outcome, tried, from *string
	var at, hold *time.Time
	err := s.d.Pool.QueryRow(r.Context(), "select hostd_version, update_outcome, update_version, update_from, update_at, update_hold_until from hosts where id = $1", id).
		Scan(&version, &outcome, &tried, &from, &at, &hold)
	if err != nil {
		return err
	}
	if version != nil {
		row["hostd_version"] = *version
	}
	if outcome != nil && at != nil {
		lu := map[string]any{"outcome": *outcome, "at": at.UTC()}
		if tried != nil {
			lu["version"] = *tried
		}
		if from != nil {
			lu["from"] = *from
		}
		row["last_update"] = lu
	}
	if hold != nil && hold.After(time.Now()) {
		row["update_hold_until"] = hold.UTC()
	}
	return nil
}
