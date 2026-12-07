package connectors

import (
	"context"
	"time"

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
	if err != nil && err != ErrNotFound {
		return unknown, err
	}
	if err == ErrNotFound {
		if name != string(cn.KindGitHub) {
			return unknown, nil
		}
		// If the user renamed or removed "github" but still has org GitHub
		// connectors (e.g. github-teksafari), resolve the matching one.
		if altID, _, _, altOK, aerr := s.githubOwnRepo(ctx, userID, projectID, uuid.Nil); aerr == nil && altOK {
			r, err = s.byID(ctx, s.Pool, altID)
		} else if def := cn.Lookup(cn.KindGitHub); def != nil && def.IsNarrow(scope) {
			r = s.findGitHubForNarrow(ctx, userID, projectID, scope, uuid.Nil)
		}
		if r == nil || err != nil {
			return unknown, nil
		}
	}
	allowed, err := s.allowed(ctx, s.Pool, r.ID, projectID, userID)
	if err != nil {
		return unknown, err
	}
	if !allowed {
		// If generic "github" is restricted to other projects, still allow
		// routing to another GitHub connector that IS allowed for projectID.
		if name != string(cn.KindGitHub) || r.Kind != cn.KindGitHub {
			return unknown, nil
		}
		var alt *row
		if altID, _, _, altOK, aerr := s.githubOwnRepo(ctx, userID, projectID, uuid.Nil); aerr == nil && altOK && altID != r.ID {
			alt, _ = s.byID(ctx, s.Pool, altID)
		} else if def := cn.Lookup(cn.KindGitHub); def != nil && def.IsNarrow(scope) {
			alt = s.findGitHubForNarrow(ctx, userID, projectID, scope, r.ID)
		}
		if alt == nil {
			return unknown, nil
		}
		r = alt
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
		// When an agent asks for the generic "github" connector on an org
		// repo (e.g. teksafari/izma) and "github" is the personal account,
		// route to whichever allowed GitHub connector reaches that repo.
		if name == string(cn.KindGitHub) {
			if !ok && !def.IsNarrow(scope) {
				if altID, altRepos, altRepo, altOK, aerr := s.githubOwnRepo(ctx, userID, projectID, uuid.Nil); aerr == nil && altOK && altID != r.ID {
					if altRow, rerr := s.byID(ctx, s.Pool, altID); rerr == nil {
						r, repos, repo, ok = altRow, altRepos, altRepo, true
					}
				}
			} else if def.IsNarrow(scope) && len(repoIDsFor(s.githubRepos(ctx, r.ID), scope, "")) == 0 {
				if altRow := s.findGitHubForNarrow(ctx, userID, projectID, scope, r.ID); altRow != nil {
					r = altRow
				}
			}
		}
		own = ok
		if own && scope == "" {
			scope = "viewer"
			if len(repoIDsFor(repos, "editor", repo)) > 0 {
				scope = "editor"
			}
		}
	}
	// The machine's live grant of the connector, which an ask that reaches
	// further would replace: an extension (DECISIONS I-2048).
	var live, liveRepo string
	var liveUntil time.Time
	if err := s.Pool.QueryRow(ctx, `select g.scope, coalesce(g.github_repo, ''), g.expires_at from connector_grants g join projects p on p.id = g.project_id and p.guest_id = g.guest_id
		where g.connector_id = $1 and g.project_id = $2 and g.ended_at is null and g.expires_at > $3`, r.ID, projectID, s.now()).Scan(&live, &liveRepo, &liveUntil); err != nil && !db.IsNoRows(err) {
		return unknown, err
	}
	liveScope := live
	if scope == "" && live != "" {
		// More time on what the machine has: an ask that names no scope
		// keeps the live grant's, never the kind's first.
		scope = live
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
	// A repository the connector does not reach is refused here, with its
	// reason, so the owner is never asked for a grant that cannot be
	// issued (ENG-388, DECISIONS I-1948).
	if r.Kind == cn.KindGitHub && def.IsNarrow(scope) {
		if why := s.githubScopeProblem(ctx, r.ID, scope); why != "" {
			return questions.GrantAsk{Unknown: true, Refused: why}, nil
		}
	}
	// Asks add up: a narrow ask on a machine that holds a narrow grant of
	// the connector asks for both (DECISIONS I-1912). For GitHub, a live
	// preset grant pinned to one checkout repo (github_repo) converts to
	// its equivalent narrow repo scope so asking for a second repo widens
	// the grant instead of dropping the checkout repo.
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
	ask := questions.GrantAsk{ConnectorID: r.ID, Connector: r.Name, Kind: string(r.Kind), Scope: scope, DurationS: durationS, Repeat: repeat, Auto: own}
	if liveScope != "" {
		ask.LiveScope, ask.LiveUntil = liveScope, liveUntil
		// The connector's auto-extend gives more time at the scope the
		// machine has, never a wider one (DECISIONS I-2050).
		if !own && r.AutoExtend && scope == def.CanonicalScope(liveScope) {
			ask.Auto, ask.AutoExtend = true, true
		}
	}
	return ask, nil
}

// findGitHubForNarrow finds another allowed GitHub connector in userID's
// account that reaches every repository in a narrow scope, used when an
// agent asks for generic "github" with an org repo scope.
func (s *Service) findGitHubForNarrow(ctx context.Context, userID, projectID uuid.UUID, scope string, skip uuid.UUID) *row {
	rows, err := s.Pool.Query(ctx, `select id from connectors where user_id = $1 and kind = 'github' and status <> 'broken' and id <> $2 order by created_at`, userID, skip)
	if err != nil {
		return nil
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		ok, err := s.allowed(ctx, s.Pool, id, projectID, userID)
		if err != nil || !ok {
			continue
		}
		if len(repoIDsFor(s.githubRepos(ctx, id), scope, "")) > 0 {
			if r, err := s.byID(ctx, s.Pool, id); err == nil {
				return r
			}
		}
	}
	return nil
}

// IssueFromQuestion issues the grant an answered grant question asked for.
func (s *Service) IssueFromQuestion(ctx context.Context, projectID, questionID, connectorID uuid.UUID, scope string, durationS int, via string) (uuid.UUID, error) {
	var userID uuid.UUID
	if err := s.Pool.QueryRow(ctx, "select user_id from projects where id = $1", projectID).Scan(&userID); err != nil {
		return uuid.Nil, err
	}
	qid := questionID
	// The machine's live grant of the connector, if any, is replaced: an
	// extension or an ask that adds to it (DECISIONS I-2048).
	g, err := s.Issue(ctx, IssueInput{UserID: userID, ConnectorID: connectorID, ProjectID: projectID, Scope: scope, DurationS: durationS, Via: via, QuestionID: &qid, Replaces: true})
	if err != nil {
		return uuid.Nil, err
	}
	return g.pushOp, nil
}

var _ questions.Grants = (*Service)(nil)
