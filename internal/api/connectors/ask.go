package connectors

import (
	"context"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/questions"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/db"
)

// ResolveAsk is a `repose-ask --grant NAME [--scope S] [--for D]` from the
// project's machine (DECISIONS I-1852): the connector by name in the
// project's account, the scope (the first ready one when none is named),
// the duration (the default when none, capped at 24 h), and whether one
// tap may answer it: a repeat of a grant this project had at this scope
// or a wider one (scopes are listed narrowest first).
func (s *Service) ResolveAsk(ctx context.Context, projectID uuid.UUID, name, scope string, durationS int) (questions.GrantAsk, error) {
	unknown := questions.GrantAsk{Unknown: true}
	var userID uuid.UUID
	if err := s.Pool.QueryRow(ctx, "select user_id from projects where id = $1", projectID).Scan(&userID); err != nil {
		return unknown, err
	}
	if on, err := s.Enabled(ctx, userID); err != nil || !on {
		return unknown, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err == ErrNotFound {
		return unknown, nil
	}
	if err != nil {
		return unknown, err
	}
	ok, err := s.allowed(ctx, s.Pool, r.ID, projectID, userID)
	if err != nil || !ok {
		return unknown, err
	}
	def := cn.Lookup(r.Kind)
	if def == nil {
		return unknown, nil
	}
	// Outside App mode the machines do not use the GitHub connector: an
	// agent's ask for it is one for a connector that is not there
	// (repose-ask exits 8; DECISIONS I-1872).
	// After a machine's first hour, an agent's ask for its own GitHub
	// repository is granted at once while the account's automatic grant
	// is on, at editor when the app may push there, as the first hour's
	// was (DECISIONS I-1910); every other ask waits for a tap.
	own := false
	if r.Kind == cn.KindGitHub {
		if m, err := githubMode(ctx, s.Pool, userID); err != nil || m != GitHubModeApp {
			return unknown, err
		}
		_, repos, repo, ok, err := s.githubOwnRepo(ctx, userID, projectID, r.ID)
		if err != nil {
			return unknown, err
		}
		own = ok
		if own && scope == "" {
			scope = "viewer"
			if len(repoIDsFor(repos, "editor", repo)) > 0 {
				scope = "editor"
			}
		}
	}
	if scope == "" {
		scope = firstReadyScope(def, r.Inputs)
	}
	if r.Kind == cn.KindGitHub && def.IsNarrow(scope) {
		// Asking for an explicit repository (including widening to another
		// repo) always asks the owner rather than auto-granting.
		own = false
	}
	if !def.ScopeUsable(scope, r.Inputs) {
		return unknown, nil
	}
	scope = def.CanonicalScope(scope)
	// Asks add up: a narrow ask on a machine that holds a narrow grant of
	// the connector asks for both (DECISIONS I-1912). For GitHub, a live
	// preset grant pinned to one checkout repo (github_repo) converts to
	// its equivalent narrow repo scope so asking for a second repo widens
	// the grant instead of dropping the checkout repo.
	var live, liveRepo string
	if err := s.Pool.QueryRow(ctx, `select g.scope, coalesce(g.github_repo, '') from connector_grants g join projects p on p.id = g.project_id and p.guest_id = g.guest_id
		where g.connector_id = $1 and g.project_id = $2 and g.ended_at is null and g.expires_at > $3`, r.ID, projectID, s.now()).Scan(&live, &liveRepo); err != nil && !db.IsNoRows(err) {
		return unknown, err
	}
	if r.Kind == cn.KindGitHub && live != "" && !def.IsNarrow(live) && liveRepo != "" {
		access := "read"
		if live == "editor" {
			access = "edit"
		}
		live = "repo:" + access + ":" + liveRepo
	}
	if u, ok := def.NarrowUnion(live, scope); ok {
		scope = u
	}
	if durationS <= 0 {
		durationS = cn.DefaultGrantSeconds
	}
	if durationS > cn.MaxGrantSeconds {
		durationS = cn.MaxGrantSeconds
	}
	if durationS < 60 {
		durationS = 60
	}
	idx := map[string]int{}
	for i, sc := range def.Scopes {
		idx[sc.Name] = i
	}
	var wider []string
	for _, sc := range def.Scopes {
		if idx[sc.Name] >= idx[scope] {
			wider = append(wider, sc.Name)
		}
	}
	var repeat bool
	if err := s.Pool.QueryRow(ctx, "select exists (select 1 from connector_grants where connector_id = $1 and project_id = $2 and scope = any($3))", r.ID, projectID, wider).Scan(&repeat); err != nil {
		return unknown, err
	}
	return questions.GrantAsk{ConnectorID: r.ID, Connector: r.Name, Kind: string(r.Kind), Scope: scope, DurationS: durationS, Repeat: repeat, Auto: own}, nil
}

// IssueFromQuestion issues the grant an answered grant question asked for.
func (s *Service) IssueFromQuestion(ctx context.Context, projectID, questionID, connectorID uuid.UUID, scope string, durationS int, via string) (uuid.UUID, error) {
	var userID uuid.UUID
	if err := s.Pool.QueryRow(ctx, "select user_id from projects where id = $1", projectID).Scan(&userID); err != nil {
		return uuid.Nil, err
	}
	qid := questionID
	g, err := s.Issue(ctx, IssueInput{UserID: userID, ConnectorID: connectorID, ProjectID: projectID, Scope: scope, DurationS: durationS, Via: via, QuestionID: &qid})
	if err != nil {
		return uuid.Nil, err
	}
	return g.pushOp, nil
}

var _ questions.Grants = (*Service)(nil)
