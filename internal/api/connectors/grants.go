package connectors

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
)

// grant is a connector_grants row with what making its credential needs.
type grant struct {
	ID          uuid.UUID
	ConnectorID uuid.UUID
	ProjectID   uuid.UUID
	GuestID     uuid.UUID
	UserID      uuid.UUID
	Kind        cn.Kind
	Scope       string
	StartsAt    time.Time
	ExpiresAt   time.Time
	EndedAt     *time.Time
	EndReason   *string
	Via         string
	SealedChild []byte
	ChildExp    *time.Time
	MintCount   int
	Pending     *string
	Parent      []byte
	Inputs      map[string]string
	Name        string
	// GitHubRepo narrows a GitHub grant to one repository (owner/repo):
	// App mode's automatic grant (DECISIONS I-1874, I-1908). "" is every one.
	GitHubRepo string
	// Project is the project's name, kept after it is destroyed.
	Project string
}

const grantCols = `g.id, g.connector_id, g.project_id, g.guest_id, c.user_id, c.kind, g.scope, g.starts_at, g.expires_at, g.ended_at, g.end_reason,
	g.granted_via, g.sealed_child, g.sealed_child_exp, g.mint_count, g.pending_reason, c.sealed, c.inputs, c.name, coalesce(g.github_repo, ''), p.name`

func (s *Service) grants(ctx context.Context, q store.Querier, where string, args ...any) ([]*grant, error) {
	rows, err := q.Query(ctx, "select "+grantCols+" from connector_grants g join connectors c on c.id = g.connector_id join projects p on p.id = g.project_id where "+where+" order by g.created_at", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*grant
	for rows.Next() {
		var g grant
		var kind string
		var inputs map[string]string
		if err := rows.Scan(&g.ID, &g.ConnectorID, &g.ProjectID, &g.GuestID, &g.UserID, &kind, &g.Scope, &g.StartsAt, &g.ExpiresAt, &g.EndedAt, &g.EndReason,
			&g.Via, &g.SealedChild, &g.ChildExp, &g.MintCount, &g.Pending, &g.Parent, &inputs, &g.Name, &g.GitHubRepo, &g.Project); err != nil {
			return nil, err
		}
		g.Kind, g.Inputs = cn.Kind(kind), inputs
		out = append(out, &g)
	}
	return out, rows.Err()
}

func (s *Service) liveGrants(ctx context.Context, where string, args ...any) ([]*grant, error) {
	return s.grants(ctx, s.Pool, "g.ended_at is null and ("+where+")", args...)
}

// IssueInput is a grant to make.
type IssueInput struct {
	UserID      uuid.UUID
	ConnectorID uuid.UUID // or Name
	Name        string
	ProjectID   uuid.UUID
	Scope       string // "" is the kind's default
	DurationS   int    // 0 is cn.DefaultGrantSeconds
	Via         string // cn.Via*
	QuestionID  *uuid.UUID
	Actor       string // audit actor
	// Replaces: the grant it ends is replaced (a standing grant renewed),
	// not revoked.
	Replaces bool
	// GitHubRepo narrows a GitHub grant to one repository (I-1874).
	GitHubRepo string
}

// GrantView is a grant as the api answers it.
type GrantView struct {
	ID          string `json:"id"`
	Connector   string `json:"connector"`
	ConnectorID string `json:"connector_id"`
	Kind        string `json:"kind"`
	ProjectID   string `json:"project_id"`
	// Project is the project's name, a destroyed project's included, so
	// the history names it (DECISIONS I-1884).
	Project    string     `json:"project"`
	GuestID       string     `json:"guest_id"`
	Scope         string     `json:"scope"`
	State         string     `json:"state"` // live|pending|ended
	PendingReason string     `json:"pending_reason,omitempty"`
	StartsAt      time.Time  `json:"starts_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	EndReason  string     `json:"end_reason,omitempty"`
	GrantedVia string     `json:"granted_via"`
	// pushOp is the UpdateConnectors op the grant queued, which a grant
	// question's close waits for (critic cr-cn-api finding 4).
	pushOp uuid.UUID
}

// PendingCreating is a new grant's pending_reason until its credential is
// made: a grant whose maker died is retried by the tick.
const PendingCreating = "creating"

func (s *Service) grantView(g *grant) GrantView {
	v := GrantView{ID: g.ID.String(), Connector: g.Name, ConnectorID: g.ConnectorID.String(), Kind: string(g.Kind), ProjectID: g.ProjectID.String(), Project: g.Project,
		GuestID: g.GuestID.String(), Scope: g.Scope, StartsAt: g.StartsAt, ExpiresAt: g.ExpiresAt, EndedAt: g.EndedAt, GrantedVia: g.Via}
	switch {
	case g.EndedAt != nil:
		v.State = "ended"
		if g.EndReason != nil {
			v.EndReason = *g.EndReason
		}
	case s.ready(g):
		v.State = cn.GrantLive
	default:
		v.State = cn.GrantPending
		if g.Pending != nil {
			v.PendingReason = *g.Pending
		}
	}
	return v
}

// azureRelayRequiredMsg is returned when an agent or user asks for a narrow
// Azure scope on a machine whose base image or host does not yet relay Azure
// through the connector proxy (DECISIONS I-2338).
const azureRelayRequiredMsg = "Narrow Azure scopes need a newer machine base image and connector proxy relay. Update the machine base or use viewer or editor."

// ready reports whether a live grant's credential is made.
func (s *Service) ready(g *grant) bool {
	def := cn.Lookup(g.Kind)
	if def == nil {
		return false
	}
	if g.Kind == cn.KindAzure {
		return len(g.SealedChild) > 0 || g.Pending == nil
	}
	if def.Relayed {
		return len(g.SealedChild) > 0
	}
	return g.Pending == nil
}

// Issue makes a grant for the project's running machine and its
// credential. A live grant of the same connector on that machine ends
// first, revoked. When the proxy does not answer, the grant is kept
// pending and the tick retries (DECISIONS I-1844).
func (s *Service) Issue(ctx context.Context, in IssueInput) (*GrantView, error) {
	if err := s.gate(ctx, in.UserID); err != nil {
		return nil, err
	}
	var r *row
	var err error
	if in.ConnectorID != uuid.Nil {
		r, err = s.byID(ctx, s.Pool, in.ConnectorID)
		if err == nil && r.UserID != in.UserID {
			err = ErrNotFound
		}
	} else {
		r, err = s.byName(ctx, s.Pool, in.UserID, in.Name)
	}
	if err != nil {
		return nil, err
	}
	def := cn.Lookup(r.Kind)
	if def == nil {
		return nil, refuse(http.StatusBadRequest, "invalid", "Repose cannot grant this connector yet.")
	}
	if r.Kind == cn.KindGitHub {
		if err := s.githubModeOn(ctx, in.UserID); err != nil {
			return nil, err
		}
	}
	if r.Kind == cn.KindGitHub && in.GitHubRepo == "" && !def.IsNarrow(in.Scope) {
		scope := in.Scope
		if scope == "" {
			scope = firstReadyScope(def, r.Inputs)
		}
		repo, err := s.projectGitHubRepo(ctx, r, in.ProjectID, scope)
		if err != nil {
			return nil, err
		}
		in.GitHubRepo = repo
	}
	if err := s.scopeReachable(ctx, r.ID, r.Kind, in.Scope, in.GitHubRepo); err != nil {
		return nil, err
	}
	if r.Status == cn.StatusBroken {
		return nil, refuse(http.StatusConflict, "connector_broken", brokenRefusal(def, r))
	}
	if in.Scope == "" {
		in.Scope = firstReadyScope(def, r.Inputs)
	}
	if !def.ScopeUsable(in.Scope, r.Inputs) {
		if why := def.NarrowProblem(in.Scope); why != "" {
			return nil, refuse(http.StatusBadRequest, "invalid", why)
		}
		return nil, refuse(http.StatusBadRequest, "invalid", "The "+r.Name+" connector has no "+in.Scope+" scope set up.")
	}
	in.Scope = def.CanonicalScope(in.Scope)
	if in.DurationS == 0 {
		in.DurationS = cn.DefaultGrantSeconds
	}
	if in.DurationS < 60 || in.DurationS > cn.MaxGrantSeconds {
		return nil, refuse(http.StatusBadRequest, "invalid", "A grant lasts between a minute and 24 hours.")
	}

	var guestID uuid.UUID
	var gid *uuid.UUID
	var state string
	if err := s.Pool.QueryRow(ctx, "select guest_id, state from projects where id = $1 and user_id = $2 and destroyed_at is null", in.ProjectID, in.UserID).Scan(&gid, &state); err != nil {
		if db.IsNoRows(err) {
			return nil, refuse(http.StatusNotFound, "not_found", "No project by that id.")
		}
		return nil, err
	}
	if gid == nil || state != "running" {
		return nil, refuse(http.StatusConflict, "not_running", "The machine is not running. Start it, then grant.")
	}
	if r.Kind == cn.KindAzure && def.IsNarrow(in.Scope) && !s.projectAzureRelays(ctx, in.ProjectID) {
		return nil, refuse(http.StatusConflict, "base_too_old", azureRelayRequiredMsg)
	}
	guestID = *gid
	ok, err := s.allowed(ctx, s.Pool, r.ID, in.ProjectID, in.UserID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refuse(http.StatusForbidden, cn.APIErrNotAllowed, "This project may not use the "+r.Name+" connector.")
	}
	id := store.NewID()
	now := s.now()
	exp := now.Add(time.Duration(in.DurationS) * time.Second)
	if in.Actor == "" {
		in.Actor = "user:" + in.UserID.String()
	}
	// The live grant of this connector on this machine ends and the new
	// one is inserted in one transaction, with the connector row locked,
	// so two answers at once make one grant and no 500 from the one-live
	// index (critic cr-cn-api finding 10). The new grant starts pending
	// ("creating") so that, if this process dies before the credential is
	// made, the tick makes it (finding 2).
	var ended []uuid.UUID
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, "select 1 from connectors where id = $1 for update", r.ID); err != nil {
			return err
		}
		endReason := cn.EndRevoked
		if in.Replaces {
			endReason = cn.EndReplaced
		}
		rows, err := tx.Query(ctx, `update connector_grants set ended_at = now(), end_reason = $3, sealed_child = null, sealed_child_exp = null, pending_reason = null, next_try_at = null
			where connector_id = $1 and guest_id = $2 and ended_at is null returning id`, r.ID, guestID, endReason)
		if err != nil {
			return err
		}
		for rows.Next() {
			var gid uuid.UUID
			if err := rows.Scan(&gid); err != nil {
				rows.Close()
				return err
			}
			ended = append(ended, gid)
		}
		rows.Close()
		for _, gid := range ended {
			if _, err := tx.Exec(ctx, "update connector_seals set revoked_at = now() where grant_id = $1 and revoked_at is null", gid); err != nil {
				return err
			}
			if _, err := store.Audit(ctx, tx, "system", "connector_grant_end", gid.String(), map[string]any{"connector_id": r.ID.String(), "project_id": in.ProjectID.String(), "reason": endReason}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into connector_grants (id, connector_id, project_id, guest_id, scope, starts_at, expires_at, question_id, granted_via, pending_reason, next_try_at, github_repo)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, nullif($12, ''))`, id, r.ID, in.ProjectID, guestID, in.Scope, now, exp, in.QuestionID, in.Via, PendingCreating, now.Add(creatingLease), in.GitHubRepo); err != nil {
			return err
		}
		_, err = store.Audit(ctx, tx, in.Actor, "connector_grant_issue", id.String(), map[string]any{"connector_id": r.ID.String(), "project_id": in.ProjectID.String(), "scope": in.Scope, "duration_s": in.DurationS, "via": in.Via})
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, gid := range ended {
		s.revokeHandles(ctx, r.ID, r.Kind, r.Sealed, "grant_id = $1", gid)
	}
	s.log().Info("connector grant issued", "event", "connector_grant_issue", "grant_id", id.String(), "connector_id", r.ID.String(), "project_id", in.ProjectID.String(), "kind", string(r.Kind), "scope", in.Scope, "via", in.Via)
	gs, err := s.grants(ctx, s.Pool, "g.id = $1", id)
	if err != nil || len(gs) == 0 {
		return nil, fmt.Errorf("grant vanished: %v", err)
	}
	s.makeCredential(ctx, gs[0])
	op := s.push(ctx, in.ProjectID)
	gs, err = s.grants(ctx, s.Pool, "g.id = $1", id)
	if err != nil || len(gs) == 0 {
		return nil, fmt.Errorf("grant vanished: %v", err)
	}
	v := s.grantView(gs[0])
	v.pushOp = op
	return &v, nil
}

func firstReadyScope(def *cn.Definition, inputs map[string]string) string {
	for _, sc := range def.Scopes {
		if def.ScopeUsable(sc.Name, inputs) {
			return sc.Name
		}
	}
	return def.DefaultScope()
}

func (s *Service) binding(g *grant) cpc.Binding {
	return cpc.Binding{AccountID: g.UserID.String(), ProjectID: g.ProjectID.String(), GuestID: g.GuestID.String(), ConnectorID: g.ConnectorID.String(), GrantID: g.ID.String()}
}

func (s *Service) childExp(g *grant) int64 {
	exp := g.ExpiresAt.Unix()
	if max := s.now().Unix() + cn.ChildLifeSeconds; exp > max {
		exp = max
	}
	return exp
}

func (s *Service) setPending(ctx context.Context, g *grant, reason string) {
	s.setPendingFor(ctx, g, reason, 30*time.Second)
}

// setPendingFor is setPending with the wait before the tick tries again.
func (s *Service) setPendingFor(ctx context.Context, g *grant, reason string, wait time.Duration) {
	next := s.now().Add(wait)
	if _, err := s.Pool.Exec(ctx, "update connector_grants set pending_reason = $2, next_try_at = $3 where id = $1", g.ID, reason, next); err != nil {
		s.log().Warn("connector grant not updated", "event", "connector_grant_pending", "grant_id", g.ID.String(), "err", err.Error())
	}
	reasonCopy := reason
	g.Pending = &reasonCopy
	s.log().Info("connector grant pending", "event", "connector_grant_pending", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String(), "reason", reason)
}

// makeCredential makes what a live grant needs, once (DECISIONS I-1856):
// a relayed static connector's child derived from the parent; a minted
// one's provider token, named uniquely and recorded by handle before
// anything else; nothing for a federated one (its token is signed at
// each push). A failure leaves the grant pending for the tick.
func (s *Service) makeCredential(ctx context.Context, g *grant) {
	def := cn.Lookup(g.Kind)
	if def == nil {
		return
	}
	switch def.Method {
	case cn.MethodFederate:
		if g.Kind == cn.KindAWS {
			s.makeAWSCredential(ctx, g)
			return
		}
		if g.Kind == cn.KindAzure {
			if s.projectAzureRelays(ctx, g.ProjectID) {
				s.makeAzureCredential(ctx, g)
				return
			}
			if def.IsNarrow(g.Scope) {
				s.setPending(ctx, g, "base_too_old")
				return
			}
		}
		if s.Issuer == nil {
			s.setPending(ctx, g, "issuer_unavailable")
			return
		}
		if _, err := s.Pool.Exec(ctx, "update connector_grants set pending_reason = null, next_try_at = null where id = $1", g.ID); err != nil {
			s.log().Warn("connector grant not updated", "event", "connector_grant_ready", "grant_id", g.ID.String(), "err", err.Error())
		}
		g.Pending = nil
	case cn.MethodRelay:
		if s.Proxy == nil {
			s.setPending(ctx, g, cn.ErrProxyUnreachable)
			return
		}
		res, err := s.Proxy.Derive(ctx, cpc.DeriveRequest{Parent: g.Parent, Binding: s.binding(g), Exp: s.childExp(g)})
		if err != nil {
			s.credFailed(ctx, g, err)
			return
		}
		s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
	case cn.MethodMint:
		if !def.Relayed {
			// GitHub: a plaintext child for the guest, stored as
			// ciphertext (direct.go).
			s.mintDirect(ctx, g, def)
			return
		}
		if s.Proxy == nil {
			s.setPending(ctx, g, cn.ErrProxyUnreachable)
			return
		}
		if len(g.SealedChild) > 0 {
			// Minted already: the token is kept, the child re-derived
			// around it (proposal §11.2).
			res, err := s.Proxy.Derive(ctx, cpc.DeriveRequest{Child: g.SealedChild, Binding: s.binding(g), Exp: s.childExp(g)})
			if err != nil {
				s.credFailed(ctx, g, err)
				return
			}
			s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
			return
		}
		n := g.MintCount + 1
		name := cn.MintName(g.ConnectorID.String(), g.ID.String(), n)
		// Count the mint before it is made, so a crash after the provider
		// made it never reuses the name.
		if _, err := s.Pool.Exec(ctx, "update connector_grants set mint_count = $2, minted_at = $3 where id = $1", g.ID, n, s.now()); err != nil {
			s.setPending(ctx, g, "store")
			return
		}
		g.MintCount = n
		ttl := int64(time.Until(g.ExpiresAt).Seconds())
		if s.Now != nil {
			ttl = int64(g.ExpiresAt.Sub(s.now()).Seconds())
		}
		if ttl < 60 {
			ttl = 60
		}
		res, err := s.Proxy.Mint(ctx, cpc.MintRequest{Parent: g.Parent, Kind: string(g.Kind), Scope: g.Scope, Name: name, SecondsToLive: ttl, Binding: s.binding(g), Exp: s.childExp(g)})
		if err != nil {
			s.credFailed(ctx, g, err)
			return
		}
		err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `insert into connector_children (id, grant_id, connector_id, name, handle, expires_at) values ($1, $2, $3, $4, $5, $6)`,
				store.NewID(), g.ID, g.ConnectorID, name, res.Handle, time.Unix(res.TokenExpires, 0)); err != nil {
				return err
			}
			_, err := store.Audit(ctx, tx, "system", "connector_mint", g.ID.String(), map[string]any{"connector_id": g.ConnectorID.String(), "handle": res.Handle, "n": n})
			return err
		})
		if err != nil {
			s.log().Error("connector mint not recorded", "event", "connector_mint", "grant_id", g.ID.String(), "err", err.Error())
			s.setPending(ctx, g, "store")
			return
		}
		s.log().Info("connector child minted", "event", "connector_mint", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String(), "kind", string(g.Kind), "n", n)
		if len(res.Child) > 0 {
			s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
		}
	}
}

func (s *Service) credFailed(ctx context.Context, g *grant, err error) {
	switch {
	case errors.Is(err, cpc.ErrUnreachable):
		s.setPending(ctx, g, cn.ErrProxyUnreachable)
	case cpc.IsCode(err, cpc.CodeUpstreamAuth):
		s.setPending(ctx, g, cn.ErrConnectorBroken)
		_ = s.markBroken(ctx, g.ConnectorID, "auth_failed")
	default:
		s.setPending(ctx, g, "proxy_error")
		s.log().Warn("connector credential not made", "event", "connector_grant_pending", "grant_id", g.ID.String(), "err", err.Error())
	}
}

func (s *Service) storeChild(ctx context.Context, g *grant, child []byte, sid string, exp int64) {
	sidU, err := uuid.Parse(sid)
	if err != nil {
		s.setPending(ctx, g, "proxy_error")
		return
	}
	expT := time.Unix(exp, 0)
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		// The earlier child of this grant stops working at once.
		if _, err := tx.Exec(ctx, "update connector_seals set revoked_at = now() where grant_id = $1 and revoked_at is null", g.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "insert into connector_seals (sid, grant_id, guest_id, expires_at) values ($1, $2, $3, $4)", sidU, g.ID, g.GuestID, expT); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "update connector_grants set sealed_child = $2, sealed_child_exp = $3, pending_reason = null, next_try_at = null where id = $1", g.ID, child, expT)
		return err
	})
	if err != nil {
		s.setPending(ctx, g, "store")
		return
	}
	g.SealedChild, g.ChildExp, g.Pending = child, &expT, nil
}

// endGrants ends every live grant matching where: the end recorded, every
// seal id revoked (the proxy refuses it within 5 s), every minted handle
// revoked at the provider, the stored child deleted. A handle the
// provider did not revoke stays for the daily sweep.
func (s *Service) endGrants(ctx context.Context, reason, where string, args ...any) error {
	gs, err := s.liveGrants(ctx, where, args...)
	if err != nil {
		return err
	}
	projects := map[uuid.UUID]bool{}
	for _, g := range gs {
		err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
			tag, err := tx.Exec(ctx, "update connector_grants set ended_at = now(), end_reason = $2, sealed_child = null, sealed_child_exp = null, pending_reason = null, next_try_at = null where id = $1 and ended_at is null", g.ID, reason)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if _, err := tx.Exec(ctx, "update connector_seals set revoked_at = now() where grant_id = $1 and revoked_at is null", g.ID); err != nil {
				return err
			}
			_, err = store.Audit(ctx, tx, "system", "connector_grant_end", g.ID.String(), map[string]any{"connector_id": g.ConnectorID.String(), "project_id": g.ProjectID.String(), "reason": reason})
			return err
		})
		if err != nil {
			return err
		}
		s.log().Info("connector grant ended", "event", "connector_grant_end", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String(), "project_id", g.ProjectID.String(), "reason", reason)
		s.revokeHandles(ctx, g.ConnectorID, g.Kind, g.Parent, "grant_id = $1", g.ID)
		s.dropChildren(ctx, g.ID)
		projects[g.ProjectID] = true
	}
	if reason == cn.EndStopped || reason == cn.EndDestroyed || reason == cn.EndRestored {
		return nil
	}
	for p := range projects {
		s.push(ctx, p)
	}
	return nil
}

// revokeHandles revokes the unrevoked children matching where at the
// provider and records each one revoked.
func (s *Service) revokeHandles(ctx context.Context, connectorID uuid.UUID, kind cn.Kind, parent []byte, where string, args ...any) {
	if kind == cn.KindGitHub {
		// Revoked in the api with each token itself (githubapp.go).
		s.revokeGitHub(ctx, connectorID, where, args...)
		return
	}
	rows, err := s.Pool.Query(ctx, "select handle from connector_children where revoked_at is null and ("+where+")", args...)
	if err != nil {
		return
	}
	var handles []string
	for rows.Next() {
		var h string
		if rows.Scan(&h) == nil {
			handles = append(handles, h)
		}
	}
	rows.Close()
	if len(handles) == 0 || s.Proxy == nil || len(parent) == 0 {
		return
	}
	res, err := s.Proxy.Revoke(ctx, cpc.RevokeRequest{Parent: parent, Kind: string(kind), Handles: handles})
	if err != nil {
		s.log().Warn("connector children not revoked", "event", "connector_child_revoke", "connector_id", connectorID.String(), "count", len(handles), "err", err.Error())
		return
	}
	for _, h := range res.Revoked {
		if _, err := s.Pool.Exec(ctx, "update connector_children set revoked_at = now() where connector_id = $1 and handle = $2 and revoked_at is null", connectorID, h); err != nil {
			continue
		}
		_, _ = store.Audit(ctx, s.Pool, "system", "connector_child_revoke", connectorID.String(), map[string]any{"handle": h})
	}
	s.log().Info("connector children revoked", "event", "connector_child_revoke", "connector_id", connectorID.String(), "count", len(res.Revoked), "failed", len(res.Failed))
}

// Revoke ends one grant of the account's project.
func (s *Service) Revoke(ctx context.Context, userID, projectID, grantID uuid.UUID) error {
	if err := s.gate(ctx, userID); err != nil {
		return err
	}
	gs, err := s.liveGrants(ctx, "g.id = $1 and g.project_id = $2 and c.user_id = $3", grantID, projectID, userID)
	if err != nil {
		return err
	}
	if len(gs) == 0 {
		return refuse(http.StatusNotFound, "not_found", "No live grant by that id.")
	}
	return s.endGrants(ctx, cn.EndRevoked, "g.id = $1", grantID)
}

// EndForProject ends every live grant of the project's machine: at a stop
// (grants end at `repose stop`, DECISIONS I-1852), a destroy or a
// restore.
func (s *Service) EndForProject(ctx context.Context, projectID uuid.UUID, reason string) error {
	return s.endGrants(ctx, reason, "g.project_id = $1", projectID)
}

// OnStart is a machine's start: grants of any other guest of the project
// end (a restore made a new one), and each standing grant is issued for
// the running guest when it has none live (proposal §9).
func (s *Service) OnStart(ctx context.Context, projectID uuid.UUID) error {
	var userID uuid.UUID
	var gid *uuid.UUID
	if err := s.Pool.QueryRow(ctx, "select user_id, guest_id from projects where id = $1", projectID).Scan(&userID, &gid); err != nil || gid == nil {
		return err
	}
	if err := s.endGrants(ctx, cn.EndRestored, "g.project_id = $1 and g.guest_id <> $2", projectID, *gid); err != nil {
		return err
	}
	if on, err := s.Enabled(ctx, userID); err != nil || !on {
		return err
	}
	return s.issueStanding(ctx, userID, projectID, *gid, 0)
}

// standingRenewBefore is how long before a standing grant ends the tick
// issues the next one, so a machine that runs for days keeps it (customer
// review rv-cli P1-1).
const standingRenewBefore = 15 * time.Minute

// issueStanding issues each standing grant of the project whose machine
// (guest gid) has no live grant of that connector lasting past now +
// renewBefore. A standing grant of a project the connector's list leaves
// out is paused and issues nothing.
func (s *Service) issueStanding(ctx context.Context, userID, projectID, gid uuid.UUID, renewBefore time.Duration) error {
	rows, err := s.Pool.Query(ctx, `select st.connector_id, st.scope, st.max_duration_s from connector_standing st join connectors c on c.id = st.connector_id
		where st.project_id = $1 and c.status <> 'broken'
		and (not exists (select 1 from connector_projects cp where cp.connector_id = c.id)
		     or exists (select 1 from connector_projects cp where cp.connector_id = c.id and cp.project_id = $1))
		and not exists (select 1 from connector_grants g where g.connector_id = st.connector_id and g.guest_id = $2 and g.ended_at is null and g.expires_at > $3)`,
		projectID, gid, s.now().Add(renewBefore))
	if err != nil {
		return err
	}
	type st struct {
		id    uuid.UUID
		scope string
		dur   int
	}
	var sts []st
	for rows.Next() {
		var x st
		if rows.Scan(&x.id, &x.scope, &x.dur) == nil {
			sts = append(sts, x)
		}
	}
	rows.Close()
	for _, x := range sts {
		if _, err := s.Issue(ctx, IssueInput{UserID: userID, ConnectorID: x.id, ProjectID: projectID, Scope: x.scope, DurationS: x.dur, Via: cn.ViaStanding, Actor: "system", Replaces: renewBefore > 0}); err != nil {
			s.log().Warn("standing grant not issued", "event", "connector_grant_issue", "connector_id", x.id.String(), "project_id", projectID.String(), "err", err.Error())
		}
	}
	// App mode's automatic GitHub grant is the start's alone: the tick
	// never renews it (DECISIONS I-1910).
	if renewBefore == 0 {
		if err := s.issueGitHubAutomatic(ctx, userID, projectID, gid); err != nil {
			s.log().Warn("github automatic grant not issued", "event", "connector_grant_issue", "project_id", projectID.String(), "err", err.Error())
		}
	}
	return nil
}

// Grants lists a connector's grants (live first, then the last 50 ended).
func (s *Service) Grants(ctx context.Context, userID uuid.UUID, name string) ([]GrantView, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	return s.grantList(ctx, "g.connector_id = $1", r.ID)
}

// ProjectGrants lists a project's grants.
func (s *Service) ProjectGrants(ctx context.Context, userID, projectID uuid.UUID) ([]GrantView, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	return s.grantList(ctx, "g.project_id = $1 and c.user_id = $2", projectID, userID)
}

func (s *Service) grantList(ctx context.Context, where string, args ...any) ([]GrantView, error) {
	gs, err := s.grants(ctx, s.Pool, where, args...)
	if err != nil {
		return nil, err
	}
	out := []GrantView{}
	var ended []GrantView
	for _, g := range gs {
		v := s.grantView(g)
		if v.State == "ended" {
			ended = append(ended, v)
		} else {
			out = append(out, v)
		}
	}
	for i := len(ended) - 1; i >= 0 && len(ended)-i <= 50; i-- {
		out = append(out, ended[i])
	}
	return out, nil
}

// creatingLease is how long a new grant's maker has before the tick takes
// the grant over: three times the proxy client's 30 s timeout, so a slow
// mint is not made twice (critic cr-cn-api N4).
const creatingLease = 90 * time.Second

// brokenRefusal is why a broken connector cannot be granted, in the kind's
// words (critic cr-cn-api N3).
func brokenRefusal(def *cn.Definition, r *row) string {
	switch {
	case r.StatusReason != nil && *r.StatusReason == ReasonSetup:
		return "The " + r.Name + " connector is not set up yet. Finish its setup in " + def.Title + " first."
	case def.Method == cn.MethodFederate:
		return def.Title + " refused the " + r.Name + " connector's roles. Check them, then check again at " + cn.SettingsURL + "/" + r.Name + "."
	case !def.HasParent:
		return "The " + r.Name + " connector stopped working. Connect it again at " + cn.SettingsURL + "."
	}
	return "The " + r.Name + " connector's token stopped working. Replace it at " + cn.SettingsURL + "/" + r.Name + "."
}
