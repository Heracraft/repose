package hooks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

// The agent relay's routes (DECISIONS I-1786): `repose-mcp relay`, which
// an agent starts as an MCP server, calls them for the agent's tools.
// The caller is named from the socket's peer credentials, never from the
// body. Bodies carry tenant text and are never logged here; the relay
// logs ids and codes.

// Relay is what the routes call; *relay.Relay is one.
type Relay interface {
	List(pid int) ([]relay.Agent, error)
	Send(ctx context.Context, pid int, req relay.SendRequest) (relay.SendResult, error)
	Wait(ctx context.Context, pid int, req relay.WaitRequest) (relay.Event, error)
}

// SetRelay serves GET /relay/agents, POST /relay/send and POST
// /relay/wait from rl. Without it the catch-all refuses them, which
// `repose-mcp relay` reports as a base without the relay.
func (s *Server) SetRelay(rl Relay) {
	s.mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, r *http.Request) {
		out, err := rl.List(peerOf(r))
		relayAnswer(w, map[string]any{"agents": out}, err)
	})
	s.mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, r *http.Request) {
		var req relay.SendRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
			s.reject(w, r, http.StatusBadRequest, "malformed_json")
			return
		}
		out, err := rl.Send(r.Context(), peerOf(r), req)
		relayAnswer(w, out, err)
	})
	s.mux.HandleFunc("POST /relay/wait", func(w http.ResponseWriter, r *http.Request) {
		var req relay.WaitRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req) != nil {
			s.reject(w, r, http.StatusBadRequest, "malformed_json")
			return
		}
		// Read to the end, so the server notices a caller that goes away
		// (a cancelled agent_wait) and the relay keeps its event.
		_, _ = io.Copy(io.Discard, r.Body)
		// The server's write timeout is shorter than a wait.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(relay.MaxWait + 10*time.Second))
		out, err := rl.Wait(r.Context(), peerOf(r), req)
		relayAnswer(w, out, err)
	})
}

func peerOf(r *http.Request) int {
	pid, _ := r.Context().Value(peerKey{}).(int)
	return pid
}

// relayAnswer writes 200 with v, or 409 with the refusal's code and
// sentence.
func relayAnswer(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(relay.AsRefusal(err))
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}
