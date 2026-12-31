package workspace

import (
	"net/http"
	"strings"
	"time"
)

// Routes of docs/interfaces/workspace-agent-logins.md. They serve the
// daemon's own machine; any other machine answers 404. The request log holds
// the route pattern only (logMiddleware), so nothing a person pasted and
// nothing a CLI printed reaches it.

func (s *Server) registerAgentLoginRoutes() {
	s.mux.HandleFunc("GET /api/v1/machines/{m}/agent-logins", s.handleListAgentLogins)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/agent-logins/{agent}", s.handleGetAgentLogin)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/agent-logins/{agent}/attempt", s.handleStartAgentLogin)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/agent-logins/{agent}/attempt/code", s.handleAgentLoginCode)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/agent-logins/{agent}/attempt", s.handleCancelAgentLogin)
}

func writeAgentLoginError(w http.ResponseWriter, e *agentLoginError) {
	writeJSONErrorWithCode(w, e.status, e.code, e.msg)
}

// agentLoginMachine answers 404 unless {m} is this daemon's machine.
func (s *Server) agentLoginMachine(w http.ResponseWriter, r *http.Request) bool {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return false
	}
	return true
}

func (s *Server) agentLoginRecipe(w http.ResponseWriter, r *http.Request) *loginRecipe {
	rec := loginRecipeFor(AgentKind(r.PathValue("agent")))
	if rec == nil {
		writeAgentLoginError(w, loginErr(http.StatusNotFound, "unknown_agent", "You asked for an agent Workspace does not know."))
	}
	return rec
}

func (s *Server) handleListAgentLogins(w http.ResponseWriter, r *http.Request) {
	if !s.agentLoginMachine(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": s.agentLogins.List(r.Context())})
}

func (s *Server) handleGetAgentLogin(w http.ResponseWriter, r *http.Request) {
	if !s.agentLoginMachine(w, r) {
		return
	}
	rec := s.agentLoginRecipe(w, r)
	if rec == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": s.agentLogins.entry(r.Context(), rec, true)})
}

func (s *Server) handleStartAgentLogin(w http.ResponseWriter, r *http.Request) {
	if !s.agentLoginMachine(w, r) {
		return
	}
	rec := s.agentLoginRecipe(w, r)
	if rec == nil {
		return
	}
	var req struct {
		Method string `json:"method"`
	}
	if err := decodeJSON(w, r, &req, maxAgentLoginBodyBytes); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	entry, joined, lerr := s.agentLogins.Start(r.Context(), rec.kind, req.Method)
	if lerr != nil {
		writeAgentLoginError(w, lerr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": entry, "joined": joined})
}

func (s *Server) handleAgentLoginCode(w http.ResponseWriter, r *http.Request) {
	if !s.agentLoginMachine(w, r) {
		return
	}
	rec := s.agentLoginRecipe(w, r)
	if rec == nil {
		return
	}
	var req struct {
		AttemptID string `json:"attempt_id"`
		Code      string `json:"code"`
	}
	if err := decodeJSON(w, r, &req, maxAgentLoginBodyBytes); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	code := hideText(strings.TrimSpace(req.Code))
	req.Code = ""
	entry, lerr := s.agentLogins.DeliverCode(r.Context(), rec.kind, strings.TrimSpace(req.AttemptID), code)
	if lerr != nil {
		writeAgentLoginError(w, lerr)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"agent": entry})
}

func (s *Server) handleCancelAgentLogin(w http.ResponseWriter, r *http.Request) {
	if !s.agentLoginMachine(w, r) {
		return
	}
	rec := s.agentLoginRecipe(w, r)
	if rec == nil {
		return
	}
	entry, lerr := s.agentLogins.Cancel(r.Context(), rec.kind)
	if lerr != nil {
		writeAgentLoginError(w, lerr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": entry})
}

// handleInternalAgentReloaded is called by repose-layer over the local Unix
// socket after a per-agent pack activates or reverts (DECISIONS I-2777). It
// drops idle warm agent processes, clears that agent's model cache and
// lastGood entry, and notifies connected UIs via SSE without disrupting
// active turns.
func (s *Server) handleInternalAgentReloaded(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent   string `json:"agent"`
		Version string `json:"version"`
	}
	if err := decodeJSON(w, r, &req, 4<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	agent := AgentKind(strings.TrimSpace(req.Agent))
	if !isValidAgentKind(agent) {
		writeJSONError(w, http.StatusBadRequest, "unknown agent")
		return
	}
	s.models.InvalidateAgent(agent)
	s.runner.DropIdleAgentProcesses(agent)
	if s.broker != nil {
		s.broker.Publish(WorkspaceEvent{Type: "agents.updated", Machine: s.fleet.LocalSlug()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "agent": agent})
}

// afterAgentLogin runs once an attempt ends done: the picker gets the real
// model list on its next read, and the agent's idle long-lived process (the
// Antigravity CLI's ACP server, Codex's app-server) goes, so the next turn
// starts one with the new login.
func (s *Server) afterAgentLogin(agent AgentKind) {
	s.models.InvalidateAgent(agent)
	s.runner.DropIdleAgentProcesses(agent)
	// The login can be another account's, and that one is not at its limit.
	s.runner.forgetUsage(s.fleet.LocalSlug(), agent)
	s.runner.liftHolds(s.fleet.LocalSlug(), agent, nil, time.Now())
	if s.broker != nil {
		s.broker.Publish(WorkspaceEvent{Type: "agents.updated", Machine: s.fleet.LocalSlug()})
	}
}

// noteAgentTurnLogin feeds the end of each local turn to the login state: a
// turn that ended on the CLI's login error marks the agent not logged in,
// and a turn that answered clears that mark.
func (s *Server) noteAgentTurnLogin(agent AgentKind, notLoggedIn bool) {
	if notLoggedIn {
		s.agentLogins.NoteTurnNotLoggedIn(agent)
		return
	}
	s.agentLogins.NoteTurnOK(agent)
	if agent == AgentClaude {
		s.models.RefreshIfClaudeCatalogChanged()
	}
}

// ReconcileAgentLogins ends every login pane a previous daemon left on the
// private tmux server. cmd/repose-workspace calls it once at start.
func (s *Server) ReconcileAgentLogins() {
	if s == nil {
		return
	}
	s.agentLogins.Reconcile()
}

// AgentLoginTmuxSocket returns the name of the server's private tmux server
// for agent logins.
func (s *Server) AgentLoginTmuxSocket() string {
	if s == nil || s.agentLogins == nil {
		return ""
	}
	return s.agentLogins.tmux.socket
}
