package httpapi

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/obs"
)

// The agent relay's machine switch (DECISIONS I-1786): whether a
// machine's agents may message each other, and how many messages they
// sent in the last 24 hours. The switch is the project's agent_relay
// column (0059), which reaches the machine in project.json at its next
// start, and to a running one at once with its trigger set. The count is of the machine's agent_prompted events whose
// sender is an agent: the relay names one as "AGENT [NAME ](aHEX)", a
// shape no account handle has.

// noRelay is the answer for a machine on the NixOS base, which has no
// relay (CLI review P2-1): no switch to show or move.
func noRelay(slug string) error {
	return withDetail(errf("conflict", "there is no agent relay on %s, which runs the NixOS base", slug), map[string]any{"reason": "no_relay"})
}

// relaySenderSQL matches an agent_prompted summary the relay wrote.
const relaySenderSQL = `^(claude|codex|opencode|gemini|agy|pi) (.+ )?\(a[0-9a-f]{6,16}\)$`

func (s *Server) relayState(ctx context.Context, id uuid.UUID, on bool) (map[string]any, error) {
	var n int
	if err := s.d.Pool.QueryRow(ctx,
		`select count(*) from events where project_id = $1 and kind = 'agent_prompted' and ts > now() - interval '24 hours' and summary ~ $2`,
		id, relaySenderSQL).Scan(&n); err != nil {
		return nil, err
	}
	return map[string]any{"on": on, "messages_24h": n}, nil
}

// getRelay is GET /v1/projects/{id}/relay.
func (s *Server) getRelay(w http.ResponseWriter, r *http.Request) error {
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	if store.NormalizeRuntime(p.GuestRuntime) != store.RuntimeErofs {
		return noRelay(p.Slug)
	}
	out, err := s.relayState(r.Context(), p.ID, p.AgentRelay)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// putRelay is PUT /v1/projects/{id}/relay {on}.
func (s *Server) putRelay(w http.ResponseWriter, r *http.Request) error {
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	if store.NormalizeRuntime(p.GuestRuntime) != store.RuntimeErofs {
		return noRelay(p.Slug)
	}
	var body struct {
		On *bool `json:"on"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.On == nil {
		return errf("invalid", "on is required: true or false")
	}
	ctx := r.Context()
	if _, err := s.d.Pool.Exec(ctx, "update projects set agent_relay = $2 where id = $1", p.ID, *body.On); err != nil {
		return err
	}
	obs.Logger(ctx, s.d.Log).Info("agent relay switched", "event", "agent_relay_set", "project_id", p.ID.String(), "on", *body.On)
	// A running machine gets the switch at once, with its trigger set
	// (I-1786): from this process when it holds the host's stream, and
	// through the grpc process's NOTIFY otherwise (I-1162).
	s.pushTriggers(r, p)
	if _, err := s.d.Pool.Exec(ctx, "select pg_notify($1, $2)", triggers.SetChannel, p.ID.String()); err != nil {
		obs.Logger(ctx, s.d.Log).Warn("agent relay switch not pushed", "event", "agent_relay_set", "project_id", p.ID.String())
	}
	out, err := s.relayState(ctx, p.ID, *body.On)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
