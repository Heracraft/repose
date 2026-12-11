package connectors

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Direct connectors (slice D; proposal §4.1, §11.4, §11.5): GitHub and
// Cloudflare. The guest holds the provider's short-lived token in clear,
// for git and wrangler, and guestd adds it to the shim's requests itself,
// so no sealed copy is made (F17). Each mint is named uniquely, counted
// before it is made, stored as ciphertext under the account's data key
// with its handle, re-pushed as it is, and revoked at the grant's end
// (DECISIONS I-1856). GitHub mints in the api with repose's App key;
// Cloudflare mints on the proxy from the sealed parent, which returns the
// child in clear over mutual TLS for this.

// targetToken is one scoped GitHub child token minted for one GitHub
// account/organisation target.
type targetToken struct {
	Target       string   `json:"target"`
	Token        string   `json:"token"`
	Repositories []string `json:"repositories,omitempty"`
}

// childValue is what a direct child's ciphertext opens to.
type childValue struct {
	Token string `json:"token"`
	// Repositories (GitHub): owner/repo the grant reaches, for the git
	// helper's file.
	Repositories []string `json:"repositories,omitempty"`
	// Targets (GitHub): per-account/org scoped tokens when a unified GitHub
	// grant spans multiple targets (e.g. personal + org). Token holds the
	// primary target's token for gh/MCP compatibility.
	Targets []targetToken `json:"targets,omitempty"`
}

// mintDirect makes a direct grant's child and stores it. A failure leaves
// the grant pending for the tick; a provider refusal of the installation
// or the parent marks the connector broken.
func (s *Service) mintDirect(ctx context.Context, g *grant, def *cn.Definition) {
	if s.Secrets == nil {
		s.setPending(ctx, g, "store")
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
	var val childValue
	var handle string
	var expires time.Time
	var sealed *cpc.DeriveResponse
	switch g.Kind {
	case cn.KindGitHub:
		if s.GitHub == nil {
			s.setPending(ctx, g, "github_unavailable")
			return
		}
		primaryTarget := ""
		if owner, _, ok := strings.Cut(g.GitHubRepo, "/"); ok && owner != "" {
			primaryTarget = owner
		} else {
			var remote *string
			if err := s.Pool.QueryRow(ctx, "select coalesce(remote_url, checkout_remote) from projects where id = $1", g.ProjectID).Scan(&remote); err == nil && remote != nil {
				if rname := cn.GitHubRemoteRepo(*remote); rname != "" {
					if owner, _, ok := strings.Cut(rname, "/"); ok {
						primaryTarget = owner
					}
				}
			}
		}
		repos := s.githubRepos(ctx, g.ConnectorID)
		groups := reposByTarget(repos, g.Scope, g.GitHubRepo, primaryTarget, g.Inputs["account"])
		refreshed := false
		if len(groups) == 0 {
			if fresh, err := s.githubRefreshRepos(ctx, g.ConnectorID); err == nil {
				repos = fresh
				refreshed = true
				groups = reposByTarget(repos, g.Scope, g.GitHubRepo, primaryTarget, g.Inputs["account"])
			}
		}
		if len(groups) == 0 {
			// The user who connected it may push to none of its
			// repositories: an editor grant has nothing to reach.
			s.setPending(ctx, g, "no_repositories")
			return
		}
		perms := cn.GitHubPermissionsFor(g.Scope)
		// A whole-account grant (viewer or editor with no repository of
		// its own) names no repositories: the child then reaches what the
		// user reaches in that account, and GitHub takes at most 50 ids
		// (ENG-387, I-1946). Narrow and one-repository grants name theirs.
		_, _, narrow := def.Narrow(g.Scope)
		wholeAccount := g.GitHubRepo == "" && !narrow
		mintGroups := func(gs []targetGroup) ([]targetToken, []string, time.Time, error) {
			var minted []targetToken
			var allNames []string
			var exp time.Time
			for _, grp := range gs {
				ids := grp.IDs
				if wholeAccount {
					ids = nil
				}
				tok, err := s.githubScoped(ctx, g.ConnectorID, grp.Target, perms, ids)
				if err != nil {
					for _, prev := range minted {
						_ = s.GitHub.Revoke(context.WithoutCancel(ctx), prev.Token)
					}
					return nil, nil, time.Time{}, err
				}
				minted = append(minted, targetToken{Target: grp.Target, Token: tok.Token, Repositories: grp.Names})
				allNames = append(allNames, grp.Names...)
				if exp.IsZero() || tok.ExpiresAt.Before(exp) {
					exp = tok.ExpiresAt
				}
			}
			return minted, allNames, exp, nil
		}
		minted, allNames, exp, merr := mintGroups(groups)
		if merr != nil && !refreshed && githubRepoStaleErr(merr) {
			// A deleted-and-recreated or removed repository leaves a stale
			// repository_id in github_repos that passes name lookup but
			// fails /token/scoped with 403/404/422; refresh once and retry
			// when the resolved ids or targets changed (DECISIONS I-2088).
			if fresh, rerr := s.githubRefreshRepos(ctx, g.ConnectorID); rerr == nil {
				nextGroups := reposByTarget(fresh, g.Scope, g.GitHubRepo, primaryTarget, g.Inputs["account"])
				if len(nextGroups) > 0 && !sameTargetGroups(groups, nextGroups) {
					minted, allNames, exp, merr = mintGroups(nextGroups)
				}
			}
		}
		if merr != nil {
			s.directFailed(ctx, g, merr)
			return
		}
		expires = exp
		val = childValue{Token: minted[0].Token, Repositories: allNames, Targets: minted}
		handle = githubHandle(minted[0].Token, expires)
		// The tokens go into a child sealed to the proxy, which is all a
		// machine on a base that relays GitHub ever holds (DECISIONS
		// I-1982). The api keeps them to revoke them, to seal them again
		// when this seal fails, and, for one release, for a machine on an
		// older base. A failed seal keeps the tokens: the tick retries
		// the seal alone (resealGitHub), so a proxy outage costs GitHub
		// no mint.
		if s.Proxy != nil {
			res, err := s.sealGitHub(ctx, g, val, expires)
			if err == nil {
				sealed = &res
			} else {
				s.log().Warn("github child not sealed", "event", "connector_mint", "grant_id", g.ID.String(), "err", err.Error())
			}
		}
	default:
		s.setPending(ctx, g, "proxy_error")
		return
	}
	plain, _ := json.Marshal(val)
	err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		ct, wrapped, version, err := s.Secrets.SealValue(ctx, tx, g.UserID.String(), g.ProjectID.String(), name, plain)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into connector_children (id, grant_id, connector_id, name, handle, ciphertext, dek_wrapped, kv_key_version, expires_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, store.NewID(), g.ID, g.ConnectorID, name, handle, ct, wrapped, version, expires); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "update connector_grants set pending_reason = null, next_try_at = null where id = $1", g.ID); err != nil {
			return err
		}
		_, err = store.Audit(ctx, tx, "system", "connector_mint", g.ID.String(), map[string]any{"connector_id": g.ConnectorID.String(), "handle": handle, "n": n})
		return err
	})
	if err != nil {
		// Never leave a live provider token without a row: revoke it now.
		s.log().Error("connector mint not recorded", "event", "connector_mint", "grant_id", g.ID.String(), "err", err.Error())
		s.revokeUnstored(ctx, g, handle, val)
		s.setPending(ctx, g, "store")
		return
	}
	g.Pending = nil
	if sealed != nil {
		// The earlier hour's sealed child stops working with this one.
		s.storeChild(ctx, g, sealed.Child, sealed.SID, sealed.Exp)
	}
	s.log().Info("connector child minted", "event", "connector_mint", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String(), "kind", string(g.Kind), "n", n)
}

// sealGitHub asks the proxy to seal val's tokens, one per owner, into a
// child for g that ends with the tokens or the grant, whichever is first.
func (s *Service) sealGitHub(ctx context.Context, g *grant, val childValue, expires time.Time) (cpc.DeriveResponse, error) {
	spec := &cn.GitHubSpec{}
	if len(val.Targets) == 0 {
		// A child minted before per-target tokens: one token, whose
		// owner is the primary repository's.
		owner := strings.ToLower(g.Inputs["account"])
		for _, r := range val.Repositories {
			if o, _, ok := strings.Cut(strings.ToLower(r), "/"); ok {
				owner = o
				break
			}
		}
		spec.Targets = []cn.GitHubTarget{{Owner: owner, Token: val.Token}}
	}
	for _, m := range val.Targets {
		spec.Targets = append(spec.Targets, cn.GitHubTarget{Owner: strings.ToLower(m.Target), Token: m.Token})
	}
	exp := expires.Unix()
	if ge := g.ExpiresAt.Unix(); ge < exp {
		exp = ge
	}
	return s.Proxy.Derive(ctx, cpc.DeriveRequest{GitHub: spec, Binding: s.binding(g), Exp: exp})
}

// resealGitHub seals a live grant's current tokens again, with no mint:
// the seal at its mint failed (a proxy outage or a rollback), or the
// grant was minted before GitHub was relayed (DECISIONS I-1982).
func (s *Service) resealGitHub(ctx context.Context, g *grant) bool {
	val, ok := s.currentChild(ctx, g)
	if !ok {
		return false
	}
	var expires time.Time
	if err := s.Pool.QueryRow(ctx, `select expires_at from connector_children where grant_id = $1 and revoked_at is null and ciphertext is not null
		order by created_at desc limit 1`, g.ID).Scan(&expires); err != nil {
		return false
	}
	res, err := s.sealGitHub(ctx, g, val, expires)
	if err != nil {
		s.log().Warn("github child not sealed", "event", "connector_reseal", "grant_id", g.ID.String(), "err", err.Error())
		return false
	}
	s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
	return g.Pending == nil
}

// directFailed handles a GitHub mint failure. A sign-in GitHub no longer
// takes has broken the connector (githubParent). A refusal of this
// grant's token (401, 403, 404, 422) proves something about its
// repositories and permissions, not about the installation, so it waits
// 15 minutes and the connector's own check, at most once a minute, says
// whether the installation is gone: one grant's refusal never takes every
// machine's grant away (owner, 2026-12-02, I-1882). Anything else waits
// for the tick.
func (s *Service) directFailed(ctx context.Context, g *grant, err error) {
	if errors.Is(err, github.ErrSignInNeeded) {
		s.setPending(ctx, g, cn.ErrConnectorBroken)
		return
	}
	if github.Gone(err) {
		s.setPendingFor(ctx, g, "provider_refused", 15*time.Minute)
		s.log().Warn("connector credential refused", "event", "connector_grant_pending", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String(), "kind", string(g.Kind), "err", err.Error())
		_ = s.authFailed(ctx, g.ConnectorID, nil)
		return
	}
	s.setPending(ctx, g, "provider_error")
	s.log().Warn("connector credential not made", "event", "connector_grant_pending", "grant_id", g.ID.String(), "kind", string(g.Kind), "err", err.Error())
}

// githubRepoStaleErr reports whether a /token/scoped refusal may come from
// stale cached repository IDs (403, 404 or 422, not rate-limited).
func githubRepoStaleErr(err error) bool {
	var e *github.Error
	return errors.As(err, &e) && !e.RateLimited &&
		(e.Status == http.StatusForbidden || e.Status == http.StatusNotFound || e.Status == http.StatusUnprocessableEntity)
}

func sameTargetGroups(a, b []targetGroup) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Target != b[i].Target || !slices.Equal(a[i].IDs, b[i].IDs) {
			return false
		}
	}
	return true
}

func (s *Service) revokeUnstored(ctx context.Context, g *grant, handle string, val childValue) {
	switch g.Kind {
	case cn.KindGitHub:
		if s.GitHub != nil {
			_ = s.revokeGitHubChildTokens(ctx, val)
		}
	}
}

// currentChild is a live direct grant's newest unrevoked child that has
// not expired, opened. ok is false when there is none.
func (s *Service) currentChild(ctx context.Context, g *grant) (val childValue, ok bool) {
	if s.Secrets == nil {
		return val, false
	}
	var name string
	var ct, wrapped []byte
	var version string
	err := s.Pool.QueryRow(ctx, `select name, ciphertext, dek_wrapped, kv_key_version from connector_children
		where grant_id = $1 and revoked_at is null and ciphertext is not null and expires_at > $2
		order by created_at desc limit 1`, g.ID, s.now()).Scan(&name, &ct, &wrapped, &version)
	if err != nil {
		return val, false
	}
	plain, err := s.Secrets.OpenValue(ctx, wrapped, version, g.ProjectID.String(), name, ct)
	if err != nil || json.Unmarshal(plain, &val) != nil || val.Token == "" {
		s.log().Warn("connector child not opened", "event", "connector_push_failed", "grant_id", g.ID.String())
		return childValue{}, false
	}
	return val, true
}

// hasChild reports whether a direct grant has a current child, without
// opening it (the project page's view).
func (s *Service) hasChild(ctx context.Context, g *grant) bool {
	var ok bool
	_ = s.Pool.QueryRow(ctx, `select exists (select 1 from connector_children where grant_id = $1 and revoked_at is null
		and ciphertext is not null and expires_at > $2)`, g.ID, s.now()).Scan(&ok)
	return ok
}

// directFields fills a direct connector's origin, header and format,
// which guestd dials and adds the token file's value with; set with or
// without a grant, so a grant arriving needs no other change.
func directFields(d *hostdv1.ConnectorDelivery, def *cn.Definition, r *row) {
	if def.Transport != cn.TransportDirect {
		return
	}
	d.DirectOrigin = cn.UpstreamOrigin(def.UpstreamMCP(r.Inputs))
	d.DirectHeader, d.DirectFormat = def.Inject.Header, def.Inject.Format
}

// deliverDirect adds a live direct grant's child: the token file and, for
// GitHub, the repositories the git helper answers for. sign false (the
// project page) opens nothing.
func (s *Service) deliverDirect(ctx context.Context, d *hostdv1.ConnectorDelivery, r *row, g *grant, sign bool) {
	if !sign {
		if s.hasChild(ctx, g) {
			d.Grant = cn.GrantLive
		}
		return
	}
	val, ok := s.currentChild(ctx, g)
	if !ok {
		return
	}
	d.Grant = cn.GrantLive
	d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.TokenFile, Value: []byte(val.Token)})
	// Write repositories for every live GitHub grant (both viewer/read and
	// editor/edit) so git clone/fetch/push works on private repos in App mode.
	// When the grant spans multiple GitHub targets (personal + org), also
	// write repo-tokens.json so git-credential picks the right target's token.
	if r.Kind == cn.KindGitHub && len(val.Repositories) > 0 {
		var b strings.Builder
		for _, repo := range val.Repositories {
			b.WriteString(repo)
			b.WriteByte('\n')
		}
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubRepositoriesFile, Value: []byte(b.String())})
		if len(val.Targets) > 1 {
			byRepo := make(map[string]string, len(val.Repositories))
			for _, tt := range val.Targets {
				for _, repo := range tt.Repositories {
					byRepo[strings.ToLower(repo)] = tt.Token
				}
			}
			if raw, err := json.Marshal(byRepo); err == nil {
				d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubRepoTokensFile, Value: raw})
			}
		}
	}
}

// fileValue is the value of the delivery's file name, or "".
func fileValue(d *hostdv1.ConnectorDelivery, name string) string {
	for _, f := range d.Files {
		if f.GetName() == name {
			return string(f.GetValue())
		}
	}
	return ""
}

// dropChildren deletes the stored values of an ended grant's children
// (proposal §5.4 "deletes the stored children"). A GitHub child still
// unrevoked and unexpired keeps its value: revoking it needs the token
// itself, and the tick tries again.
func (s *Service) dropChildren(ctx context.Context, grantID uuid.UUID) {
	if _, err := s.Pool.Exec(ctx, `update connector_children cc set ciphertext = null, dek_wrapped = null
		from connectors c where c.id = cc.connector_id and cc.grant_id = $1 and cc.ciphertext is not null
		and not (c.kind = 'github' and cc.revoked_at is null and cc.expires_at > $2)`, grantID, s.now()); err != nil {
		s.log().Warn("connector children not dropped", "event", "connector_child_revoke", "grant_id", grantID.String(), "err", err.Error())
	}
}

// tickDirect: a live GitHub grant's token is minted again 10 minutes
// before its hour ends (DECISIONS I-1856); an ended grant's GitHub tokens
// the api could not revoke are tried again, and their values dropped once
// they have expired anyway.
func (s *Service) tickDirect(ctx context.Context, push map[uuid.UUID]bool) {
	now := s.now()
	// A child made before its parent user token last rotated is due too:
	// GitHub may end children with their parent (DECISIONS I-1874).
	remint := `not exists (select 1 from connector_children cc where cc.grant_id = g.id and cc.revoked_at is null and cc.expires_at > $2
			and cc.created_at >= coalesce(c.github_refreshed_at, '-infinity'::timestamptz))`
	due, err := s.liveGrants(ctx, `c.kind = 'github' and g.pending_reason is null and g.expires_at > $1 and `+remint,
		now, now.Add(cn.RemintBeforeSeconds*time.Second))
	if err != nil {
		s.log().Warn("connector tick", "event", "connector_tick_fail", "err", err.Error())
		return
	}
	for _, g := range due {
		s.mintDirect(ctx, g, cn.Lookup(g.Kind))
		if g.Pending == nil {
			push[g.ProjectID] = true
		}
	}
	if s.Proxy != nil && githubRelayOn() {
		// A grant whose current tokens have no seal, or an older one
		// than they are (a seal failed, or the grant predates the
		// relay): seal them again, with no mint (DECISIONS I-1982).
		lag, err := s.liveGrants(ctx, `c.kind = 'github' and g.pending_reason is null and g.expires_at > $1 and not (`+remint+`)
			and (g.sealed_child is null or (g.sealed_child_exp < g.expires_at and exists (select 1 from connector_children cc
				where cc.grant_id = g.id and cc.revoked_at is null and cc.ciphertext is not null and cc.expires_at > g.sealed_child_exp + interval '1 minute')))`,
			now, now.Add(cn.RemintBeforeSeconds*time.Second))
		if err != nil {
			s.log().Warn("connector tick", "event", "connector_tick_fail", "err", err.Error())
			return
		}
		for _, g := range lag {
			if s.resealGitHub(ctx, g) {
				push[g.ProjectID] = true
			}
		}
	}
	rows, err := s.Pool.Query(ctx, `select distinct cc.connector_id from connector_children cc join connector_grants g on g.id = cc.grant_id
		join connectors c on c.id = cc.connector_id
		where c.kind = 'github' and g.ended_at is not null and cc.revoked_at is null and cc.ciphertext is not null`)
	if err != nil {
		return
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
		s.revokeGitHub(ctx, id, "connector_id = $1 and grant_id in (select id from connector_grants where ended_at is not null)", id)
	}
	_, _ = s.Pool.Exec(ctx, `update connector_children set ciphertext = null, dek_wrapped = null
		where ciphertext is not null and expires_at <= $1 and grant_id in (select id from connector_grants where ended_at is not null)`, now)
}

// checkDirect finishes a direct connector's connect check: it mints a
// short child, fetches the provider MCP server's initialize and tools/list
// with it for the cache, and revokes it. A cache that cannot be fetched
// does not fail the check: the shim then lists the tools once a grant
// lets it connect.
func (s *Service) checkDirect(ctx context.Context, id uuid.UUID, kind cn.Kind, inputs map[string]string, sealed []byte) ([]byte, error) {
	def := cn.Lookup(kind)
	switch kind {
	case cn.KindGitHub:
		if s.GitHub == nil {
			return nil, refuse(http.StatusServiceUnavailable, "unavailable", "Repose's GitHub app is not set up yet. Try again later.")
		}
		// A connect checks the sign-in it was just given; a stored
		// connector its own, refreshed when due, and reads its
		// repositories again. The MCP cache is fetched with the user
		// token itself, which never leaves the api.
		var access string
		if auth, ok := ctx.Value(setupAuthKey{}).(*github.Auth); ok {
			access = auth.Token.Access
		} else {
			parent, err := s.githubParent(ctx, id, false)
			if errors.Is(err, github.ErrSignInNeeded) {
				return nil, &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "Sign in to GitHub again: connect GitHub from its page.", Detail: map[string]any{"reason": ReasonSignInNeeded}}
			}
			if err != nil {
				return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
			}
			repos, accounts, err := s.fetchAllGitHubRepos(ctx, parent, inputs["installation_id"], inputs["account"])
			switch {
			case errors.Is(err, github.ErrNotYours) || github.Gone(err):
				return nil, &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "GitHub refused repose's app for that installation. Install it again, with every permission it asks for.", Detail: map[string]any{"reason": cpc.CodeUpstreamAuth}}
			case err != nil:
				return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
			case len(repos) == 0:
				return nil, &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "This connector reaches no repository. Change repositories on its page.", Detail: map[string]any{"reason": "no_repositories"}}
			}
			rj, _ := json.Marshal(repos)
			if len(accounts) > 0 {
				inputs["accounts"] = strings.Join(accounts, ", ")
				ij, _ := json.Marshal(inputs)
				_, _ = s.Pool.Exec(ctx, "update connectors set github_repos = $2, inputs = $3 where id = $1", id, rj, ij)
			} else {
				_, _ = s.Pool.Exec(ctx, "update connectors set github_repos = $2 where id = $1", id, rj)
			}
			access = parent
		}
		return s.mcpCache(ctx, def, access), nil
	case cn.KindCloudflare:
		if s.Proxy == nil || len(sealed) == 0 {
			return nil, nil
		}
		name := cn.MintPrefixFor(id.String()) + "check-" + fmt.Sprint(s.now().Unix())
		res, err := s.Proxy.Mint(ctx, cpc.MintRequest{Parent: sealed, Kind: string(kind), Scope: "viewer", Name: name, SecondsToLive: 300,
			Binding: cpc.Binding{ConnectorID: id.String(), AccountID: checkUser(ctx)}, Exp: s.now().Unix() + 300, Plaintext: true})
		if err != nil || res.PlaintextToken == "" {
			// The parent passed the check; a token it cannot make yet
			// shows at the first grant. The cache waits for it.
			s.log().Warn("connector cache not fetched", "event", "connector_check", "connector_id", id.String(), "kind", string(kind))
			return nil, nil
		}
		defer func() {
			_, _ = s.Proxy.Revoke(context.WithoutCancel(ctx), cpc.RevokeRequest{Parent: sealed, Kind: string(kind), Handles: []string{res.Handle}})
		}()
		return s.mcpCache(ctx, def, res.PlaintextToken), nil
	}
	return nil, nil
}

type checkUserKey struct{}

// withCheckUser carries the account a connect check runs for: a check
// child's binding names it, as the parent sealed for that account does.
func withCheckUser(ctx context.Context, userID uuid.UUID) context.Context {
	return context.WithValue(ctx, checkUserKey{}, userID)
}

func checkUser(ctx context.Context) string {
	if u, ok := ctx.Value(checkUserKey{}).(uuid.UUID); ok {
		return u.String()
	}
	return ""
}

func (s *Service) provider() *http.Client {
	if s.Provider != nil {
		return s.Provider
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// mcpCache fetches def's MCP server's initialize and tools/list with
// token, as cn.MCPCache JSON; nil on any failure.
func (s *Service) mcpCache(ctx context.Context, def *cn.Definition, token string) []byte {
	c, err := FetchMCP(ctx, s.provider(), def.MCPURL, def.Inject.Header, fmt.Sprintf(def.Inject.Format, token))
	if err != nil {
		s.log().Warn("connector cache not fetched", "event", "connector_check", "kind", string(def.Kind), "err", err.Error())
		return nil
	}
	c.Fetched = s.now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(c)
	return b
}

// FetchMCP opens an MCP session over Streamable HTTP at u with one header
// (the credential), and returns its initialize result and every tool of
// tools/list (at most 10 pages).
func FetchMCP(ctx context.Context, hc *http.Client, u, header, value string) (*cn.MCPCache, error) {
	if _, err := url.Parse(u); err != nil || u == "" {
		return nil, errors.New("no mcp url")
	}
	sess := ""
	call := func(id int, method string, params any) (json.RawMessage, error) {
		m := map[string]any{"jsonrpc": "2.0", "method": method}
		if id > 0 {
			m["id"] = id
		}
		if params != nil {
			m["params"] = params
		}
		b, _ := json.Marshal(m)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set(header, value)
		if sess != "" {
			req.Header.Set("Mcp-Session-Id", sess)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, errors.New("mcp server unreachable")
		}
		defer func() { _ = resp.Body.Close() }()
		if h := resp.Header.Get("Mcp-Session-Id"); h != "" {
			sess = h
		}
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("mcp %s: HTTP %d", method, resp.StatusCode)
		}
		if id == 0 {
			return nil, nil
		}
		return rpcResult(resp.Body, resp.Header.Get("Content-Type"), id)
	}
	init, err := call(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "repose", "version": "1"}})
	if err != nil {
		return nil, err
	}
	var iv struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(init, &iv)
	if _, err := call(0, "notifications/initialized", nil); err != nil {
		return nil, err
	}
	out := &cn.MCPCache{ProtocolVersion: iv.ProtocolVersion, Initialize: init}
	cursor := ""
	for page := 0; page < 10; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		res, err := call(2+page, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var tl struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &tl); err != nil {
			return nil, errors.New("mcp tools/list: unreadable")
		}
		out.Tools = append(out.Tools, tl.Tools...)
		if tl.NextCursor == "" {
			break
		}
		cursor = tl.NextCursor
	}
	return out, nil
}

// rpcResult reads the JSON-RPC result of id from a JSON body or an event
// stream.
func rpcResult(body io.Reader, ctype string, id int) (json.RawMessage, error) {
	var msgs [][]byte
	if strings.HasPrefix(ctype, "text/event-stream") {
		sc := bufio.NewScanner(io.LimitReader(body, 8<<20))
		sc.Buffer(make([]byte, 64<<10), 8<<20)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
				msgs = append(msgs, []byte(strings.TrimSpace(d)))
			}
		}
	} else {
		b, err := io.ReadAll(io.LimitReader(body, 8<<20))
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, b)
	}
	for _, m := range msgs {
		var r struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(m, &r) != nil || string(r.ID) != fmt.Sprint(id) {
			continue
		}
		if r.Error != nil {
			return nil, errors.New("mcp error answer")
		}
		return r.Result, nil
	}
	return nil, errors.New("mcp: no answer")
}

// remintGrant replaces a live minting grant's child that the provider
// refused while the parent still works: every handle of the grant is
// revoked, the stored child dropped, a new one minted under the next
// name, and the machine pushed (critic cr-cn-proxy P3-B).
func (s *Service) remintGrant(ctx context.Context, grantID uuid.UUID) {
	// At most once per grant in remintWindow: each re-mint makes a new
	// token (and a new CLOUDFLARE_API_TOKEN value), so a machine that keeps
	// reporting cannot burn tokens (critic cr-cn-more P2-A).
	gs, err := s.liveGrants(ctx, "g.id = $1 and (g.minted_at is null or g.minted_at <= $2)", grantID, s.now().Add(-remintWindow))
	if err != nil || len(gs) == 0 {
		return
	}
	g := gs[0]
	def := cn.Lookup(g.Kind)
	if def == nil || def.Method != cn.MethodMint {
		return
	}
	s.revokeHandles(ctx, g.ConnectorID, g.Kind, g.Parent, "grant_id = $1", g.ID)
	s.dropChildren(ctx, g.ID)
	if def.Relayed {
		if _, err := s.Pool.Exec(ctx, "update connector_grants set sealed_child = null, sealed_child_exp = null where id = $1", g.ID); err != nil {
			return
		}
		_, _ = s.Pool.Exec(ctx, "update connector_seals set revoked_at = now() where grant_id = $1 and revoked_at is null", g.ID)
		g.SealedChild, g.ChildExp = nil, nil
	}
	s.log().Info("connector child minted again after a refusal", "event", "connector_remint", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String(), "kind", string(g.Kind))
	s.makeCredential(ctx, g)
	s.push(ctx, g.ProjectID)
}

// githubChildAlive reports whether GitHub takes every token of the
// grant's current child: GET /user answers for a live token whatever it
// may reach.
func (s *Service) githubChildAlive(ctx context.Context, grantID uuid.UUID) bool {
	gs, err := s.liveGrants(ctx, "g.id = $1", grantID)
	if err != nil || len(gs) == 0 || s.GitHub == nil {
		return false
	}
	app, ok := s.GitHub.(interface {
		User(ctx context.Context, access string) (string, error)
	})
	if !ok {
		return false
	}
	val, ok := s.currentChild(ctx, gs[0])
	if !ok {
		return false
	}
	toks := []string{val.Token}
	for _, t := range val.Targets {
		if t.Token != val.Token {
			toks = append(toks, t.Token)
		}
	}
	for _, tok := range toks {
		if _, err := app.User(ctx, tok); err != nil {
			return false
		}
	}
	return true
}

// authCheckEvery is how often a provider refusal reported by a machine or
// the proxy runs the connector's check.
const authCheckEvery = time.Minute

// remintWindow is how long after a mint a grant is not minted again on a
// refusal.
const remintWindow = 10 * time.Minute

type checkResultKey struct{}

// checkResult is what a connect check found beyond pass or fail: whether
// the provider's MCP server answered (owner ruling 2026-11-30).
type checkResult struct{ mcpOff bool }

// withCheckResult starts from prev, the connector's mcp_off, which a check
// whose MCP answer is neither a plain yes nor a plain no keeps.
func withCheckResult(ctx context.Context, prev bool) (context.Context, *checkResult) {
	r := &checkResult{mcpOff: prev}
	return context.WithValue(ctx, checkResultKey{}, r), r
}

// scopeReachable refuses a GitHub grant whose scope reaches no repository:
// an editor grant for an owner who can push to none of the installation's
// repositories would wait for nothing (critic cr-cn-more P3-a).
// projectGitHubRepo is the repository a GitHub grant for a project reaches
// (DECISIONS I-1882): the project's own when its remote is on GitHub, and
// "" (every repository the scope can use) when it has none. A GitHub
// remote the connector does not reach for the scope is refused.
func (s *Service) projectGitHubRepo(ctx context.Context, r *row, projectID uuid.UUID, scope string) (string, error) {
	var remote *string
	if err := s.Pool.QueryRow(ctx, "select coalesce(remote_url, checkout_remote) from projects where id = $1", projectID).Scan(&remote); err != nil {
		if db.IsNoRows(err) {
			return "", nil // the project check after it refuses
		}
		return "", err
	}
	if remote == nil {
		return "", nil
	}
	toRefs := func(repos []github.Repo) []cn.RepoRef {
		out := make([]cn.RepoRef, 0, len(repos))
		for _, x := range repos {
			out = append(out, cn.RepoRef{Name: x.Name, Push: x.Push})
		}
		return out
	}
	refs := toRefs(s.githubRepos(ctx, r.ID))
	repo, reached, _ := cn.GitHubReach(*remote, scope, refs)
	if repo != "" && !reached && s.GitHub != nil {
		// Newly created repositories on an "All repositories" installation
		// do not trigger a GitHub callback, so refresh the cached list once
		// on a miss before refusing the grant.
		if fresh, err := s.githubRefreshRepos(ctx, r.ID); err == nil {
			refs = toRefs(fresh)
			repo, reached, _ = cn.GitHubReach(*remote, scope, refs)
		}
	}
	switch {
	case repo == "" || reached:
		return repo, nil
	case scope == "editor":
		if _, any, _ := cn.GitHubReach(*remote, "viewer", refs); any {
			return "", refuse(http.StatusConflict, "invalid", "You cannot push to "+repo+", so an editor grant would reach nothing. Grant viewer.")
		}
	}
	return "", refuse(http.StatusConflict, "invalid", "The "+r.Name+" connector does not reach "+repo+". Add it to the app's repositories on GitHub.")
}

func (s *Service) scopeReachable(ctx context.Context, connectorID uuid.UUID, kind cn.Kind, scope, repo string) error {
	if kind != cn.KindGitHub {
		return nil
	}
	if def := cn.Lookup(kind); def != nil && def.IsNarrow(scope) {
		if why := s.githubScopeProblem(ctx, connectorID, scope); why != "" {
			return refuse(http.StatusConflict, "invalid", why)
		}
		return nil
	}
	if len(repoIDsFor(s.githubRepos(ctx, connectorID), scope, repo)) == 0 {
		if s.GitHub != nil {
			if fresh, err := s.githubRefreshRepos(ctx, connectorID); err == nil && len(repoIDsFor(fresh, scope, repo)) > 0 {
				return nil
			}
		}
		if scope == "editor" {
			return refuse(http.StatusConflict, "invalid", "You can push to none of this installation's repositories, so an editor grant would reach nothing. Grant viewer, or change repositories on GitHub.")
		}
		return refuse(http.StatusConflict, "invalid", "This connector reaches no repository. Change repositories on its page.")
	}
	return nil
}

// githubScopeProblem says why a narrow GitHub scope cannot be granted,
// naming the first repository the connector does not reach (ENG-388,
// DECISIONS I-1948), or "" when it reaches them all. A miss refreshes
// the cached list once, as a new repository on an "All repositories"
// installation sends no callback.
func (s *Service) githubScopeProblem(ctx context.Context, connectorID uuid.UUID, scope string) string {
	def := cn.Lookup(cn.KindGitHub)
	if def == nil {
		return ""
	}
	needs, _, ok := def.Narrow(scope)
	if !ok {
		return ""
	}
	why := githubNarrowProblem(s.githubRepos(ctx, connectorID), needs)
	if why != "" && s.GitHub != nil {
		if fresh, err := s.githubRefreshRepos(ctx, connectorID); err == nil {
			why = githubNarrowProblem(fresh, needs)
		}
	}
	return why
}

// githubNarrowProblem is githubScopeProblem's test on a list in hand.
// GitHub does not tell the app whether a repository it cannot see
// exists, so a miss names both causes: a wrong name, or a repository
// the app was not given.
func githubNarrowProblem(repos []github.Repo, needs []cn.Need) string {
	byName := make(map[string]github.Repo, len(repos))
	owners := map[string]bool{}
	for _, r := range repos {
		n := strings.ToLower(r.Name)
		byName[n] = r
		if o, _, ok := strings.Cut(n, "/"); ok {
			owners[o] = true
		}
	}
	for _, n := range needs {
		name := strings.ToLower(n.Resource)
		r, ok := byName[name]
		switch {
		case !ok:
			if o, _, _ := strings.Cut(name, "/"); !owners[o] {
				return "You have not installed the repose app on " + o + ", or the name is wrong. Check it, or install the app there."
			}
			return "You have not given the repose app " + n.Resource + ", or the name is wrong. Check it, or add it under Change repositories on the GitHub connector's page."
		case n.Access == "edit" && !r.Push:
			return "You cannot push to " + r.Name + ", so a grant can only read it (" + n.Product + ":read:" + r.Name + ")."
		}
	}
	return ""
}
