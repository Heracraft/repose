package workspace

import (
	"errors"
	"net/http"
	"time"
)

// ContinueThreadRequest says which agent goes on. Left empty, the thread's own.
type ContinueThreadRequest struct {
	Agent  *AgentKind   `json:"agent,omitempty"`
	Model  *string      `json:"model,omitempty"`
	Effort *EffortLevel `json:"effort,omitempty"`
}

func (s *Server) handleContinueThread(w http.ResponseWriter, r *http.Request) {
	m, id := r.PathValue("m"), r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req ContinueThreadRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req, 4096); err != nil {
			writeDecodeJSONError(w, err)
			return
		}
	}
	if req.Agent != nil && !isValidAgentKind(*req.Agent) {
		writeJSONError(w, http.StatusBadRequest, "unknown agent")
		return
	}
	detail, err := s.runner.ContinueThread(r.Context(), m, id, req)
	switch {
	case errors.Is(err, errThreadNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errNotHeld), errors.Is(err, errHoldGone):
		writeJSONErrorWithCode(w, http.StatusConflict, "not_held", err.Error())
	case err != nil:
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(detail)})
	}
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if r.Method == http.MethodPost {
		s.runner.RefreshUsage(r.Context(), m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": s.runner.Usage(m), "now": time.Now().UTC().Format(time.RFC3339Nano)})
}
