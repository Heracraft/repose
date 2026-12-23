package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// The routes of docs/interfaces/workspace-goals.md. The person's client and
// `repose-workspace goal` both come in here.

func (s *Server) registerGoalRoutes() {
	s.mux.HandleFunc("GET /api/v1/machines/{m}/git/commits/{sha}", s.handleGitCommitShow)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals", s.handleListGoals)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals", s.handleStartGoal)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals/{lead}", s.goalRoute(func(m, lead string, _ *http.Request, _ http.ResponseWriter) (Goal, error) {
		return s.runner.GetGoal(m, lead)
	}))
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/goals/{lead}", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req struct {
			Text *string `json:"text"`
			// Workers left out changes nothing; null lets workers take after the lead.
			Workers json.RawMessage `json:"workers"`
		}
		if err := decodeJSON(w, r, &req, 64<<10); err != nil || (req.Text == nil && req.Workers == nil) {
			return Goal{}, &goalBadRequest{"malformed request"}
		}
		if req.Workers != nil {
			var workers *GoalWorkers
			if json.Unmarshal(req.Workers, &workers) != nil {
				return Goal{}, &goalBadRequest{"malformed request"}
			}
			if err := checkGoalWorkers(workers); err != nil {
				return Goal{}, err
			}
			g, err := s.runner.SetGoalWorkers(m, lead, workers)
			if err != nil || req.Text == nil {
				return g, err
			}
		}
		return s.runner.EditGoal(m, lead, *req.Text)
	}))
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals/{lead}/changes", s.handleGoalChanges)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/pause", s.goalRoute(func(m, lead string, _ *http.Request, _ http.ResponseWriter) (Goal, error) {
		return s.runner.PauseGoal(m, lead)
	}))
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/resume", s.goalRoute(func(m, lead string, _ *http.Request, _ http.ResponseWriter) (Goal, error) {
		return s.runner.ResumeGoal(m, lead)
	}))
	s.mux.HandleFunc("PUT /api/v1/machines/{m}/goals/{lead}/steps", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req PutGoalStepsRequest
		if err := decodeJSON(w, r, &req, 256<<10); err != nil {
			return Goal{}, refuseGoal("The steps are not the JSON this command reads: send {\"name\", \"now\", \"steps\": [{\"title\", \"state\", \"thread_id\", \"proof\", \"note\"}], \"links\": [{\"label\", \"url\"}]}.")
		}
		return s.runner.PutGoalSteps(m, lead, req)
	}))
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/decisions", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req struct {
			What string `json:"what"`
			Why  string `json:"why"`
		}
		if err := decodeJSON(w, r, &req, 16<<10); err != nil {
			return Goal{}, &goalBadRequest{"malformed request"}
		}
		return s.runner.AddGoalDecision(m, lead, req.What, req.Why)
	}))
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/finish", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req FinishGoalRequest
		if err := decodeJSON(w, r, &req, 16<<10); err != nil {
			return Goal{}, &goalBadRequest{"malformed request"}
		}
		return s.runner.FinishGoal(m, lead, req)
	}))
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/goals/{lead}", func(w http.ResponseWriter, r *http.Request) {
		m, lead := r.PathValue("m"), r.PathValue("lead")
		if !isSafeSlug(m) || !isSafeThreadID(lead) {
			writeJSONError(w, http.StatusBadRequest, "invalid goal target")
			return
		}
		if err := s.runner.RemoveGoal(m, lead); err != nil {
			writeGoalError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Server) goalRoute(do func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m, lead := r.PathValue("m"), r.PathValue("lead")
		if !isSafeSlug(m) || !isSafeThreadID(lead) {
			writeJSONError(w, http.StatusBadRequest, "invalid goal target")
			return
		}
		g, err := do(m, lead, r, w)
		if err != nil {
			writeGoalError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"goal": g})
	}
}

func writeGoalError(w http.ResponseWriter, err error) {
	var refusal *goalRefusal
	var bad *goalBadRequest
	switch {
	case errors.As(err, &refusal):
		writeJSONErrorWithCode(w, http.StatusUnprocessableEntity, "goal_refused", refusal.msg)
	case errors.As(err, &bad):
		writeJSONError(w, http.StatusBadRequest, bad.msg)
	case errors.Is(err, errGoalExists):
		writeJSONErrorWithCode(w, http.StatusConflict, "goal_exists", err.Error())
	case errors.Is(err, errGoalNotFound):
		writeJSONErrorWithCode(w, http.StatusNotFound, "no_goal", err.Error())
	case errors.Is(err, errThreadNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	default:
		writeJSONError(w, http.StatusBadRequest, err.Error())
	}
}

func (s *Server) handleListGoals(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"goals": s.runner.ListGoals(m)})
}

func (s *Server) handleStartGoal(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req StartGoalRequest
	if err := decodeJSON(w, r, &req, 64<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if req.ThreadID != "" && !isSafeThreadID(req.ThreadID) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if req.Agent != "" && !isValidAgentKind(req.Agent) {
		writeJSONError(w, http.StatusBadRequest, "unknown agent")
		return
	}
	if err := checkGoalWorkers(req.Workers); err != nil {
		writeGoalError(w, err)
		return
	}
	if req.ThreadID == "" {
		if s.fleet.IsLocal(m) {
			s.adoptCheckout(r.Context(), false)
		}
		// A new lead takes the machine's defaults the way a new thread does.
		if s.notifier != nil {
			prefs := s.notifier.GetPreferences(m)
			if req.Agent == "" && prefs.DefaultAgent != "" {
				req.Agent = prefs.DefaultAgent
			}
			if req.Model == "" && prefs.DefaultModel != "" && (req.Agent == "" || prefs.DefaultAgent == "" || req.Agent == prefs.DefaultAgent) {
				req.Model = prefs.DefaultModel
			}
			if req.Effort == "" && prefs.DefaultEffort != "" &&
				(req.Agent == "" || prefs.DefaultAgent == "" || req.Agent == prefs.DefaultAgent) &&
				(req.Model == "" || prefs.DefaultModel == "" || req.Model == prefs.DefaultModel) {
				req.Effort = prefs.DefaultEffort
			}
		}
	}
	g, thread, err := s.runner.StartGoal(r.Context(), m, req)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"goal": g, "thread": normalizeThreadDetail(thread)})
}

// handleGoalChanges answers everything committed in the lead's checkout since
// the goal began, as one diff.
func (s *Server) handleGoalChanges(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	dir, base, err := s.runner.goalRange(m, lead)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	resp := GitCommitView{Files: []GitCommitFile{}}
	if base != "" && dir != "" && s.fleet.IsLocal(m) {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if head := checkoutHead(ctx, dir); head != "" && head != base {
			resp.SHA = head
			resp.readDiff(ctx, dir, "diff", "-M", base, head)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
