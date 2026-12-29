package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The routes of docs/interfaces/workspace-goals.md. The person's client and
// `repose-workspace goal` both come in here.

func (s *Server) registerGoalRoutes() {
	s.mux.HandleFunc("GET /api/v1/machines/{m}/git/commits/{sha}", s.handleGitCommitShow)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/skills", s.handleListSkills)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals", s.handleListGoals)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals", s.handleStartGoal)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals/{lead}", s.handleGetGoal)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals/{lead}/roster", s.handleGetGoalRoster)
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/goals/{lead}", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req struct {
			Text *string `json:"text"`
			Name *string `json:"name"`
			// Workers left out changes nothing; null lets workers choose dynamically.
			Workers json.RawMessage `json:"workers"`
			// Context left out changes nothing; null clears goal context.
			Context json.RawMessage `json:"context"`
			// Policy left out changes nothing; null clears goal policy guardrails.
			Policy      json.RawMessage `json:"policy"`
			SteerActive bool            `json:"steer_active"`
		}
		if err := decodeJSON(w, r, &req, 128<<10); err != nil || (req.Text == nil && req.Name == nil && req.Workers == nil && req.Context == nil && req.Policy == nil) {
			return Goal{}, &goalBadRequest{"malformed request"}
		}
		// Validate all supplied fields upfront so a bad field never partially applies another.
		var workers *GoalWorkers
		hasWorkers := req.Workers != nil
		if hasWorkers {
			if json.Unmarshal(req.Workers, &workers) != nil {
				return Goal{}, &goalBadRequest{"malformed request"}
			}
			if err := checkGoalWorkers(workers); err != nil {
				return Goal{}, err
			}
		}
		var goalCtx *GoalContext
		hasContext := req.Context != nil
		if hasContext {
			if json.Unmarshal(req.Context, &goalCtx) != nil {
				return Goal{}, &goalBadRequest{"malformed request"}
			}
			var err error
			goalCtx, err = checkGoalContext(goalCtx)
			if err != nil {
				return Goal{}, err
			}
		}
		var goalPol *GoalPolicy
		hasPolicy := req.Policy != nil
		if hasPolicy {
			if json.Unmarshal(req.Policy, &goalPol) != nil {
				return Goal{}, &goalBadRequest{"malformed request"}
			}
			var err error
			goalPol, err = checkGoalPolicy(goalPol)
			if err != nil {
				return Goal{}, err
			}
		}
		if req.Name != nil {
			if _, n := oneLine(*req.Name); n > maxGoalName {
				return Goal{}, &goalBadRequest{"a goal name has at most 80 characters"}
			}
		}
		if req.Text != nil {
			if n := utf8.RuneCountInString(strings.TrimSpace(*req.Text)); n == 0 || n > maxGoalText {
				return Goal{}, &goalBadRequest{"a goal has 1 to 4000 characters"}
			}
		}
		var (
			g   Goal
			err error
		)
		if hasWorkers {
			g, err = s.runner.SetGoalWorkers(m, lead, workers)
			if err != nil {
				return Goal{}, err
			}
		}
		if hasContext {
			g, err = s.runner.SetGoalContext(m, lead, goalCtx)
			if err != nil {
				return Goal{}, err
			}
		}
		if hasPolicy {
			g, err = s.runner.SetGoalPolicy(r.Context(), m, lead, goalPol, req.SteerActive)
			if err != nil {
				return Goal{}, err
			}
		}
		if req.Name != nil {
			g, err = s.runner.RenameGoal(m, lead, *req.Name)
			if err != nil {
				return Goal{}, err
			}
		}
		if req.Text != nil {
			g, err = s.runner.EditGoal(m, lead, *req.Text)
			if err != nil {
				return Goal{}, err
			}
		}
		return g, nil
	}))
	s.mux.HandleFunc("GET /api/v1/machines/{m}/goals/{lead}/changes", s.handleGoalChanges)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/pause", s.handlePauseGoal)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/stop", s.handleStopGoalAll)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/wake", s.handleWakeGoal)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/wave", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req SetGoalWaveRequest
		if err := decodeJSON(w, r, &req, 32<<10); err != nil {
			return Goal{}, refuseGoal("Malformed wave request: send {\"wait_for\": [\"thr-...\"], \"label\": \"...\", \"wake_on\": \"all_done|any_done\"}.")
		}
		return s.runner.SetGoalWave(m, lead, req)
	}))
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/rotate", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req RotateGoalConductorRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSON(w, r, &req, 16<<10); err != nil {
				return Goal{}, &goalBadRequest{"malformed request"}
			}
		}
		return s.runner.RotateGoalConductor(r.Context(), m, lead, req)
	}))
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/checks/run", s.handleRunGoalCheck)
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
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/goals/{lead}/now", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req struct {
			Now string `json:"now"`
		}
		if err := decodeJSON(w, r, &req, 16<<10); err != nil {
			return Goal{}, &goalBadRequest{"malformed request"}
		}
		return s.runner.SetGoalNow(m, lead, req.Now)
	}))
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/goals/{lead}/step", s.goalRoute(func(m, lead string, r *http.Request, w http.ResponseWriter) (Goal, error) {
		var req PatchGoalStepRequest
		if err := decodeJSON(w, r, &req, 32<<10); err != nil {
			return Goal{}, refuseGoal("The step is not valid JSON: send {\"id\", \"title\", \"state\", \"thread_id\", \"proof\", \"note\", \"now\"}.")
		}
		return s.runner.PatchGoalStep(m, lead, req)
	}))
	s.mux.HandleFunc("POST /api/v1/machines/{m}/goals/{lead}/settle-worker", s.handleSettleGoalWorker)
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

func (s *Server) handleListSkills(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSON(w, http.StatusOK, map[string]any{"skills": []SkillOption{}})
		return
	}
	skills := DiscoverAllSkills(s.repoRootPath(), s.homeDir)
	writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
}

func (s *Server) handleGetGoalRoster(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	roster, err := s.runner.GetGoalRoster(r.Context(), m, lead)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, roster)
}

func (s *Server) handleGetGoal(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	live := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("live")))
	if live == "1" || live == "true" {
		g, info, err := s.runner.GetGoalLive(m, lead)
		if err != nil {
			writeGoalError(w, err)
			return
		}
		resp := map[string]any{
			"goal":         g,
			"workers_live": info.WorkersLive,
		}
		if info.BaseBranch != "" {
			resp["base_branch"] = info.BaseBranch
		}
		if info.BaseCommit != "" {
			resp["base_commit"] = info.BaseCommit
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	g, err := s.runner.GetGoal(m, lead)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"goal": g})
}

func (s *Server) handlePauseGoal(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req, 8<<10); err != nil {
			writeJSONError(w, http.StatusBadRequest, "malformed request")
			return
		}
	}
	g, stopped, err := s.runner.PauseGoalMode(r.Context(), m, lead, req.Mode)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	resp := map[string]any{"goal": g}
	if len(stopped) > 0 {
		resp["stopped_threads"] = stopped
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleStopGoalAll(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	g, stopped, err := s.runner.StopGoalAll(r.Context(), m, lead)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"goal":            g,
		"stopped_threads": stopped,
	})
}

func (s *Server) handleWakeGoal(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	res, err := s.runner.WakeGoal(r.Context(), m, lead)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRunGoalCheck(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	var req RunGoalCheckRequest
	if err := decodeJSON(w, r, &req, 16<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed request")
		return
	}
	g, chk, err := s.runner.RunGoalCheck(r.Context(), m, lead, req)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"goal":  g,
		"check": chk,
	})
}

func (s *Server) handleSettleGoalWorker(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	var req struct {
		ThreadID string `json:"thread_id"`
	}
	if err := decodeJSON(w, r, &req, 8<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed request")
		return
	}
	g, err := s.runner.SettleGoalWorker(r.Context(), m, lead, req.ThreadID)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"goal": g, "settled": true})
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
	if err := decodeJSON(w, r, &req, 128<<10); err != nil {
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
	if _, err := checkGoalContext(req.Context); err != nil {
		writeGoalError(w, err)
		return
	}
	if _, err := checkGoalPolicy(req.Policy); err != nil {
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
// the goal began, falling back to step commit proofs and active worker branches
// when the lead checkout HEAD equals base (e.g. PR-branch or in-flight worktrees, AX-3).
func (s *Server) handleGoalChanges(w http.ResponseWriter, r *http.Request) {
	m, lead := r.PathValue("m"), r.PathValue("lead")
	if !isSafeSlug(m) || !isSafeThreadID(lead) {
		writeJSONError(w, http.StatusBadRequest, "invalid goal target")
		return
	}
	leadDir, base, stepSHAs, workerDirs, err := s.runner.goalChangeTargets(m, lead)
	if err != nil {
		writeGoalError(w, err)
		return
	}
	resp := GitCommitView{Files: []GitCommitFile{}}
	if s.fleet.IsLocal(m) {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if base != "" && leadDir != "" {
			if head := checkoutHead(ctx, leadDir); head != "" && head != base {
				resp.SHA = head
				resp.readDiff(ctx, leadDir, "diff", "-M", base, head)
				writeJSON(w, http.StatusOK, resp)
				return
			}
		}
		repoDir := leadDir
		if repoDir == "" {
			repoDir = s.repoRootPath()
		}
		if repoDir != "" {
			var candidates []string
			addCand := func(sha string) {
				if sha != "" && sha != base && !slices.Contains(candidates, sha) {
					candidates = append(candidates, sha)
				}
			}
			for _, wdir := range workerDirs {
				if whead := checkoutHead(ctx, wdir); whead != "" && whead != base {
					addCand(whead)
				}
			}
			for _, sha := range stepSHAs {
				if full, err := runGit(ctx, repoDir, "rev-parse", "--verify", "--quiet", sha+"^{commit}"); err == nil {
					addCand(strings.TrimSpace(full))
				}
			}
			// Prune commits that are ancestors of another candidate so a linear
			// PR branch yields one clean base..tip diff without duplicate hunks.
			var tips []string
			for i, a := range candidates {
				shadowed := false
				for j, b := range candidates {
					if i == j {
						continue
					}
					if _, err := runGit(ctx, repoDir, "merge-base", "--is-ancestor", a, b); err == nil {
						shadowed = true
						break
					}
				}
				if !shadowed {
					tips = append(tips, a)
				}
			}
			if len(tips) == 1 {
				tip := tips[0]
				resp.SHA = tip
				if base != "" {
					if mb, err := runGit(ctx, repoDir, "merge-base", base, tip); err == nil && strings.TrimSpace(mb) != "" {
						resp.readDiff(ctx, repoDir, "diff", "-M", strings.TrimSpace(mb), tip)
					} else {
						resp.readDiff(ctx, repoDir, "show", "--format=", "-M", "-m", "--first-parent", tip)
					}
				} else {
					resp.readDiff(ctx, repoDir, "show", "--format=", "-M", "-m", "--first-parent", tip)
				}
			} else if len(tips) > 1 {
				resp.SHA = tips[0]
				fileIdx := make(map[string]int)
				var patchBuf strings.Builder
				for _, tip := range tips {
					part := GitCommitView{Files: []GitCommitFile{}}
					if base != "" {
						if mb, err := runGit(ctx, repoDir, "merge-base", base, tip); err == nil && strings.TrimSpace(mb) != "" {
							part.readDiff(ctx, repoDir, "diff", "-M", strings.TrimSpace(mb), tip)
						} else {
							part.readDiff(ctx, repoDir, "show", "--format=", "-M", "-m", "--first-parent", tip)
						}
					} else {
						part.readDiff(ctx, repoDir, "show", "--format=", "-M", "-m", "--first-parent", tip)
					}
					if part.Truncated {
						resp.Truncated = true
					}
					for _, f := range part.Files {
						if idx, ok := fileIdx[f.Path]; ok {
							resp.Files[idx].Additions += f.Additions
							resp.Files[idx].Deletions += f.Deletions
							resp.Files[idx].Binary = resp.Files[idx].Binary || f.Binary
						} else if len(resp.Files) >= maxCommitFiles {
							resp.Truncated = true
						} else {
							fileIdx[f.Path] = len(resp.Files)
							resp.Files = append(resp.Files, f)
						}
						resp.Additions += f.Additions
						resp.Deletions += f.Deletions
					}
					if part.Patch != "" {
						rem := maxCommitPatchBytes - patchBuf.Len()
						if rem <= 0 {
							resp.Truncated = true
						} else if len(part.Patch) > rem {
							patchBuf.WriteString(part.Patch[:rem])
							resp.Truncated = true
						} else {
							patchBuf.WriteString(part.Patch)
						}
					}
				}
				resp.Patch = patchBuf.String()
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
