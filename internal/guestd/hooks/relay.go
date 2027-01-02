package hooks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

// The agent relay's routes (DECISIONS I-1786, I-2340): `repose-mcp relay`, which
// an agent starts as an MCP server, calls them for the agent's tools.
// The caller is named from the socket's peer credentials (and optional
// per-thread Workspace capability token in X-Repose-Relay-Token), never from
// the body. Bodies carry tenant text and are never logged here; the relay
// logs ids and codes.

// RelayTokenHeader carries a per-thread ephemeral Workspace capability token
// issued by repose-workspace (DECISIONS I-2340). Never logged.
const RelayTokenHeader = "X-Repose-Relay-Token"

// Relay is what the routes call; *relay.Relay is one.
type Relay interface {
	List(pid int) ([]relay.Agent, error)
	Send(ctx context.Context, pid int, req relay.SendRequest) (relay.SendResult, error)
	Wait(ctx context.Context, pid int, req relay.WaitRequest) (relay.Event, error)
}

// CallerRelay is an optional extension of Relay that accepts both SO_PEERCRED
// PID and the optional Workspace capability token (DECISIONS I-2340).
type CallerRelay interface {
	ListAs(caller relay.Caller) ([]relay.Agent, error)
	SendAs(ctx context.Context, caller relay.Caller, req relay.SendRequest) (relay.SendResult, error)
	WaitAs(ctx context.Context, caller relay.Caller, req relay.WaitRequest) (relay.Event, error)
}

// WorkspaceRelay is an optional extension of Relay for repose-workspace's
// local thread registration and turn lifecycle bridge (DECISIONS I-2340).
type WorkspaceRelay interface {
	SyncWorkspace(pid int, req relay.WorkspaceSyncRequest) error
	ObserveWorkspaceTurn(pid int, ev relay.WorkspaceTurnEvent) error
}

// WorkspaceTriggerDoneRelay is an optional extension of Relay for
// repose-workspace reporting completion of a guestd-dispatched interactive
// trigger run (DECISIONS I-2771).
type WorkspaceTriggerDoneRelay interface {
	ReportWorkspaceTriggerDone(pid int, req relay.WorkspaceTriggerDoneRequest) error
}

// SpawnRelay is an optional extension of Relay for delegate_task (DECISIONS I-2604, I-2645).
type SpawnRelay interface {
	SpawnAs(ctx context.Context, caller relay.Caller, req relay.SpawnRequest) (relay.SpawnResult, error)
}

// ManageSubagentRelay is an optional extension of Relay for manage_subagent (DECISIONS I-3050).
type ManageSubagentRelay interface {
	ManageSubagentAs(ctx context.Context, caller relay.Caller, req relay.ManageSubagentRequest) (relay.ManageSubagentResult, error)
}

// FilteredListRelay is an optional extension of Relay for scoped/queried
// agents_list responses (DECISIONS I-2632).
type FilteredListRelay interface {
	ListFiltered(caller relay.Caller, req relay.ListRequest) (relay.ListResult, error)
}

// SetRelay serves GET /relay/agents, POST /relay/send, POST /relay/wait,
// POST /relay/delegate (plus /relay/spawn for 1-release skew), and (when
// supported) POST /relay/workspace/sync and POST /relay/workspace/turn from rl.
// Without it the catch-all refuses them, which `repose-mcp relay` reports as a
// base without the relay.
func (s *Server) SetRelay(rl Relay) {
	cr, hasCaller := rl.(CallerRelay)
	wr, hasWS := rl.(WorkspaceRelay)
	sr, hasSpawn := rl.(SpawnRelay)
	flr, hasFiltered := rl.(FilteredListRelay)

	s.mux.HandleFunc("GET /relay/agents", func(w http.ResponseWriter, r *http.Request) {
		if hasFiltered {
			q := r.URL.Query()
			limit := 0
			if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
				if n, err := strconv.Atoi(rawLim); err == nil {
					limit = n
				}
			}
			rawInc := strings.ToLower(strings.TrimSpace(q.Get("include_models")))
			includeModels := rawInc == "1" || rawInc == "true" || rawInc == "yes"
			res, err := flr.ListFiltered(callerOf(r), relay.ListRequest{
				Scope:         q.Get("scope"),
				Query:         q.Get("query"),
				Limit:         limit,
				IncludeModels: includeModels,
			})
			relayAnswer(w, res, err)
			return
		}
		var (
			out []relay.Agent
			err error
		)
		if hasCaller {
			out, err = cr.ListAs(callerOf(r))
		} else {
			out, err = rl.List(peerOf(r))
		}
		relayAnswer(w, map[string]any{"agents": out}, err)
	})
	s.mux.HandleFunc("POST /relay/send", func(w http.ResponseWriter, r *http.Request) {
		var req relay.SendRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
			s.reject(w, r, http.StatusBadRequest, "malformed_json")
			return
		}
		var (
			out relay.SendResult
			err error
		)
		if hasCaller {
			out, err = cr.SendAs(r.Context(), callerOf(r), req)
		} else {
			out, err = rl.Send(r.Context(), peerOf(r), req)
		}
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
		var (
			out relay.Event
			err error
		)
		ctx, end := s.waiting(r)
		defer end()
		if hasCaller {
			out, err = cr.WaitAs(ctx, callerOf(r), req)
		} else {
			out, err = rl.Wait(ctx, peerOf(r), req)
		}
		relayAnswer(w, out, err)
	})
	if hasSpawn {
		handleDelegate := func(w http.ResponseWriter, r *http.Request) {
			var req relay.SpawnRequest
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
				s.reject(w, r, http.StatusBadRequest, "malformed_json")
				return
			}
			// Creating a git worktree and waking repose-workspace can exceed the
			// default short hook write timeout.
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(45 * time.Second))
			out, err := sr.SpawnAs(r.Context(), callerOf(r), req)
			relayAnswer(w, out, err)
		}
		s.mux.HandleFunc("POST /relay/delegate", handleDelegate)
		// Accepted for one release during rolling base upgrades (DECISIONS I-2645).
		s.mux.HandleFunc("POST /relay/spawn", handleDelegate)
	}
	if msr, hasManage := rl.(ManageSubagentRelay); hasManage {
		s.mux.HandleFunc("POST /relay/subagent/manage", func(w http.ResponseWriter, r *http.Request) {
			var req relay.ManageSubagentRequest
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req) != nil {
				s.reject(w, r, http.StatusBadRequest, "malformed_json")
				return
			}
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(20 * time.Second))
			out, err := msr.ManageSubagentAs(r.Context(), callerOf(r), req)
			relayAnswer(w, out, err)
		})
	}
	if hasWS {
		s.mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, r *http.Request) {
			var req relay.WorkspaceSyncRequest
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req) != nil {
				s.reject(w, r, http.StatusBadRequest, "malformed_json")
				return
			}
			err := wr.SyncWorkspace(peerOf(r), req)
			relayAnswer(w, map[string]any{"ok": true}, err)
		})
		s.mux.HandleFunc("POST /relay/workspace/turn", func(w http.ResponseWriter, r *http.Request) {
			var ev relay.WorkspaceTurnEvent
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&ev) != nil {
				s.reject(w, r, http.StatusBadRequest, "malformed_json")
				return
			}
			err := wr.ObserveWorkspaceTurn(peerOf(r), ev)
			relayAnswer(w, map[string]any{"ok": true}, err)
		})
	}
	if wtd, hasWTD := rl.(WorkspaceTriggerDoneRelay); hasWTD {
		s.mux.HandleFunc("POST /relay/workspace/trigger-done", func(w http.ResponseWriter, r *http.Request) {
			var req relay.WorkspaceTriggerDoneRequest
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req) != nil {
				s.reject(w, r, http.StatusBadRequest, "malformed_json")
				return
			}
			err := wtd.ReportWorkspaceTriggerDone(peerOf(r), req)
			relayAnswer(w, map[string]any{"ok": true}, err)
		})
	}
}

func peerOf(r *http.Request) int {
	pid, _ := r.Context().Value(peerKey{}).(int)
	return pid
}

func callerOf(r *http.Request) relay.Caller {
	return relay.Caller{
		PID:   peerOf(r),
		Token: strings.TrimSpace(r.Header.Get(RelayTokenHeader)),
	}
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
