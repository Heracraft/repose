package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/db"
)

// GitHubApp is what the api needs of repose's GitHub App (*github.App;
// tests use a fake GitHub behind the same client). Every token it makes
// acts as the user who connected (DECISIONS I-1874).
type GitHubApp interface {
	InstallURL(state string) string
	Installation(ctx context.Context, id string) (*github.Installation, error)
	Connect(ctx context.Context, code string, ins *github.Installation) (*github.Auth, error)
	Refresh(ctx context.Context, refresh string) (*github.UserToken, error)
	UserRepos(ctx context.Context, access, installationID string) ([]github.Repo, error)
	Scoped(ctx context.Context, access, target string, perms map[string]string, repoIDs []int64) (*github.Token, error)
	Revoke(ctx context.Context, token string) error
}

// githubMultiApp is optionally implemented by *github.App (and multi-org test
// fakes) to enumerate every personal and organisation installation reachable
// by a single user OAuth token (GET /user/installations).
type githubMultiApp interface {
	AllUserRepos(ctx context.Context, access string) ([]github.Repo, []github.Installation, error)
}

// githubProfiler is optionally implemented by *github.App: the account a
// user token acts as, for the cardless cloud trial's eligibility.
type githubProfiler interface {
	Profile(ctx context.Context, access string) (*github.Profile, error)
}

// githubAuthorizer is optionally implemented by *github.App: the OAuth
// authorize URL used when the App is already installed on GitHub and
// Configure redirects back without a code (setup_action=update).
type githubAuthorizer interface {
	AuthorizeURL(state string) string
}

// githubIdentityTimeout bounds the profile read after a connect, so a slow
// GitHub never holds the connect's answer.
const githubIdentityTimeout = 10 * time.Second

// syncGitHubIdentity binds or refreshes the person who connected GitHub so an
// email or Google sign-up can pass the cardless cloud trial's GitHub checks
// without making a second account (DECISIONS I-2361, I-2603). The identity
// comes from the connecting user's own token (GET /user), never from an
// installation's account, so an organisation is never credited as a person.
// An existing github_user_id is never replaced: swapping GitHub accounts must
// not get past cloud_trial_claims. When forceRefresh is false and the account
// already has a verified bound identity with public activity (or a plan), no
// GitHub profile request is made. A failure is logged and the connect stands.
func (s *Service) syncGitHubIdentity(ctx context.Context, userID uuid.UUID, access string, forceRefresh bool) bool {
	p, ok := s.GitHub.(githubProfiler)
	if !ok || access == "" {
		return false
	}
	var existingID *int64
	var existingCreatedAt *time.Time
	var existingActivity *int
	var billingStatus string
	if err := s.Pool.QueryRow(ctx, `select github_user_id, github_created_at, github_public_activity, billing_status
		from users where id = $1`, userID).Scan(&existingID, &existingCreatedAt, &existingActivity, &billingStatus); err != nil {
		s.log().Warn("github identity not read", "event", "github_identity_bind", "user_id", userID.String(), "err", err.Error())
		return false
	}
	if existingID != nil && !forceRefresh {
		hasActivity := existingCreatedAt != nil && existingActivity != nil && *existingActivity >= 1
		if billingStatus != "none" || hasActivity {
			return false
		}
	}
	pctx, cancel := context.WithTimeout(ctx, githubIdentityTimeout)
	defer cancel()
	prof, err := p.Profile(pctx, access)
	if err != nil {
		s.log().Warn("github profile not read", "event", "github_identity_bind", "user_id", userID.String(), "err", err.Error())
		return false
	}
	if !prof.Personal() || prof.CreatedAt.IsZero() {
		s.log().Warn("github profile is not a person's account", "event", "github_identity_bind", "user_id", userID.String())
		return false
	}
	now := s.now().UTC()
	activity := prof.PublicRepos + prof.PublicGists
	var updated bool
	if existingID == nil {
		err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
			tag, err := tx.Exec(ctx, `update users
				set github_user_id = $2, github_login = $3, github_created_at = $4, github_public_repos = $5,
				    github_public_activity = $6, github_checked_at = $7
				where id = $1 and github_user_id is null`,
				userID, prof.ID, prof.Login, prof.CreatedAt, prof.PublicRepos, activity, now)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			updated = true
			_, err = store.Audit(ctx, tx, "user:"+userID.String(), "github_identity_bind", userID.String(), map[string]any{"via": "connector", "github_user_id": prof.ID})
			return err
		})
	} else if *existingID == prof.ID {
		tag, execErr := s.Pool.Exec(ctx, `update users
			set github_login = $3, github_created_at = $4, github_public_repos = $5,
			    github_public_activity = $6, github_checked_at = $7
			where id = $1 and github_user_id = $2`,
			userID, *existingID, prof.Login, prof.CreatedAt, prof.PublicRepos, activity, now)
		err = execErr
		if err == nil && tag.RowsAffected() > 0 {
			updated = true
		}
	}
	if err != nil {
		s.log().Warn("github identity not kept", "event", "github_identity_bind", "user_id", userID.String(), "err", err.Error())
		return false
	}
	return updated
}

// RefreshUserGitHubProfile re-reads GET /user using the account's working
// GitHub connector token so an email or Google account that linked GitHub via
// the connector (and later added a public repo, or already had a connector
// before identity binding shipped) refreshes its trial eligibility without
// depending on Logto. Never replaces an existing github_user_id.
func (s *Service) RefreshUserGitHubProfile(ctx context.Context, userID uuid.UUID) bool {
	if s == nil || s.GitHub == nil {
		return false
	}
	if _, ok := s.GitHub.(githubProfiler); !ok {
		return false
	}
	var connID uuid.UUID
	if err := s.Pool.QueryRow(ctx, `select id from connectors
		where user_id = $1 and kind = 'github' and status = 'ok'
		order by env_default desc, created_at asc limit 1`, userID).Scan(&connID); err != nil {
		return false
	}
	access, err := s.githubParent(ctx, connID, false)
	if err != nil || access == "" {
		return false
	}
	return s.syncGitHubIdentity(ctx, userID, access, true)
}

// ReasonSignInNeeded is a GitHub connector whose user token can no longer
// be refreshed (the refresh token's six months passed, or the user
// revoked the App on GitHub), or one connected before user tokens were
// kept. Connecting again through GitHub fixes it.
const ReasonSignInNeeded = "signin_needed"

// githubParentRefreshBefore is how long before the user token's eight
// hours end it is refreshed: longer than the tick's re-mint window, so a
// child is never made from a parent about to go.
const githubParentRefreshBefore = 30 * time.Minute

// githubSealName and githubSealScope bind a connector's sealed user token
// to it, as a secret is bound to its project and name (I-433).
const githubSealName = "github-user"

func githubSealScope(connectorID uuid.UUID) string { return "connector:" + connectorID.String() }

// sealGitHubUser stores a connector's user token pair.
func (s *Service) sealGitHubUser(ctx context.Context, tx db.Tx, userID, connectorID uuid.UUID, t *github.UserToken, refreshed bool) error {
	if s.Secrets == nil {
		return refuse(http.StatusServiceUnavailable, "unavailable", "Repose cannot store the GitHub sign-in right now. Try again later.")
	}
	plain, _ := json.Marshal(t)
	ct, wrapped, ver, err := s.Secrets.SealValue(ctx, tx, userID.String(), githubSealScope(connectorID), githubSealName, plain)
	if err != nil {
		return err
	}
	q := "update connectors set github_ciphertext = $2, github_dek_wrapped = $3, github_kv_key_version = $4 where id = $1"
	if refreshed {
		q = "update connectors set github_ciphertext = $2, github_dek_wrapped = $3, github_kv_key_version = $4, github_refreshed_at = now() where id = $1"
	}
	_, err = tx.Exec(ctx, q, connectorID, ct, wrapped, ver)
	return err
}

// openGitHubUser reads a connector's user token pair; q may hold the row
// locked.
func (s *Service) openGitHubUser(ctx context.Context, q store.Querier, connectorID uuid.UUID, lock bool) (*github.UserToken, error) {
	if s.Secrets == nil {
		return nil, errors.New("no secrets store")
	}
	sql := "select github_ciphertext, github_dek_wrapped, coalesce(github_kv_key_version, '') from connectors where id = $1"
	if lock {
		sql += " for update"
	}
	var ct, wrapped []byte
	var ver string
	if err := q.QueryRow(ctx, sql, connectorID).Scan(&ct, &wrapped, &ver); err != nil {
		return nil, err
	}
	if len(ct) == 0 {
		return nil, github.ErrSignInNeeded
	}
	plain, err := s.Secrets.OpenValue(ctx, wrapped, ver, githubSealScope(connectorID), githubSealName, ct)
	if err != nil {
		return nil, err
	}
	var t github.UserToken
	if err := json.Unmarshal(plain, &t); err != nil || t.Access == "" {
		return nil, errors.New("github user token unreadable")
	}
	return &t, nil
}

// githubParent is a connector's user token with at least
// githubParentRefreshBefore left, refreshed (and the rotated pair stored)
// when it has less, or always when force: GitHub refused it. Two callers
// never refresh at once: the second waits on the row and reads the pair
// the first stored. A refusal of the refresh token breaks the connector
// with ReasonSignInNeeded.
func (s *Service) githubParent(ctx context.Context, connectorID uuid.UUID, force bool) (string, error) {
	t, err := s.openGitHubUser(ctx, s.Pool, connectorID, false)
	if errors.Is(err, github.ErrSignInNeeded) {
		_ = s.markBroken(ctx, connectorID, ReasonSignInNeeded)
		return "", err
	}
	if err != nil {
		return "", err
	}
	if !force && t.AccessExp.Sub(s.now()) > githubParentRefreshBefore {
		return t.Access, nil
	}
	stale := t.Access
	var access string
	var signIn bool
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		var userID uuid.UUID
		if err := tx.QueryRow(ctx, "select user_id from connectors where id = $1", connectorID).Scan(&userID); err != nil {
			return err
		}
		cur, err := s.openGitHubUser(ctx, tx, connectorID, true)
		if err != nil {
			return err
		}
		if cur.Access != stale && cur.AccessExp.Sub(s.now()) > githubParentRefreshBefore {
			access = cur.Access // another caller refreshed it meanwhile
			return nil
		}
		nt, err := s.GitHub.Refresh(ctx, cur.Refresh)
		if errors.Is(err, github.ErrSignInNeeded) {
			signIn = true
			return err
		}
		if err != nil {
			return err
		}
		if err := s.sealGitHubUser(ctx, tx, userID, connectorID, nt, true); err != nil {
			return err
		}
		access = nt.Access
		return nil
	})
	if signIn {
		_ = s.markBroken(ctx, connectorID, ReasonSignInNeeded)
		return "", github.ErrSignInNeeded
	}
	if err != nil {
		return "", err
	}
	s.log().Info("github user token refreshed", "event", "connector_github_refresh", "connector_id", connectorID.String())
	return access, nil
}

// githubScoped makes a grant's child from the connector's user token,
// refreshing the parent once when GitHub no longer takes it.
func (s *Service) githubScoped(ctx context.Context, connectorID uuid.UUID, target string, perms map[string]string, ids []int64) (*github.Token, error) {
	parent, err := s.githubParent(ctx, connectorID, false)
	if err != nil {
		return nil, err
	}
	tok, err := s.GitHub.Scoped(ctx, parent, target, perms, ids)
	var e *github.Error
	if errors.As(err, &e) && !e.RateLimited && (e.Status == http.StatusNotFound || e.Status == http.StatusUnauthorized) {
		if parent, err = s.githubParent(ctx, connectorID, true); err != nil {
			return nil, err
		}
		tok, err = s.GitHub.Scoped(ctx, parent, target, perms, ids)
	}
	return tok, err
}

// githubHandle is an installation token's handle: tokens cannot be named,
// so the handle is its expiry and its SHA-256 (proposal §11.4), never the
// value.
func githubHandle(token string, exp time.Time) string {
	h := sha256.Sum256([]byte(token))
	return strconv.FormatInt(exp.Unix(), 10) + ":" + hex.EncodeToString(h[:16])
}

// revokeGitHub revokes the unrevoked GitHub children matching where, each
// with its own token, and drops each value once it is revoked.
func (s *Service) revokeGitHub(ctx context.Context, connectorID uuid.UUID, where string, args ...any) {
	if s.GitHub == nil || s.Secrets == nil {
		return
	}
	rows, err := s.Pool.Query(ctx, `select cc.id, cc.name, cc.handle, cc.ciphertext, cc.dek_wrapped, cc.kv_key_version, g.project_id, cc.expires_at
		from connector_children cc join connector_grants g on g.id = cc.grant_id
		where cc.revoked_at is null and cc.ciphertext is not null and cc.connector_id = $`+strconv.Itoa(len(args)+1)+` and (`+qualify(where)+`)`, append(args, connectorID)...)
	if err != nil {
		s.log().Warn("connector children not revoked", "event", "connector_child_revoke", "connector_id", connectorID.String(), "err", err.Error())
		return
	}
	type child struct {
		id                uuid.UUID
		name, handle, ver string
		ct, wrapped       []byte
		project           uuid.UUID
		exp               time.Time
	}
	var cs []child
	for rows.Next() {
		var c child
		if rows.Scan(&c.id, &c.name, &c.handle, &c.ct, &c.wrapped, &c.ver, &c.project, &c.exp) == nil {
			cs = append(cs, c)
		}
	}
	rows.Close()
	revoked, failed := 0, 0
	for _, c := range cs {
		if c.exp.After(s.now()) {
			plain, err := s.Secrets.OpenValue(ctx, c.wrapped, c.ver, c.project.String(), c.name, c.ct)
			var v childValue
			if err != nil || json.Unmarshal(plain, &v) != nil {
				failed++
				continue
			}
			if err := s.revokeGitHubChildTokens(ctx, v); err != nil {
				failed++
				continue
			}
		}
		// An expired token is dead already: recorded revoked.
		if _, err := s.Pool.Exec(ctx, "update connector_children set revoked_at = now(), ciphertext = null, dek_wrapped = null where id = $1", c.id); err != nil {
			failed++
			continue
		}
		_, _ = store.Audit(ctx, s.Pool, "system", "connector_child_revoke", connectorID.String(), map[string]any{"handle": c.handle})
		revoked++
	}
	if len(cs) > 0 {
		s.log().Info("connector children revoked", "event", "connector_child_revoke", "connector_id", connectorID.String(), "count", revoked, "failed", failed)
	}
}

// qualify prefixes revokeHandles' bare column names with cc. for a query
// that joins connector_grants.
func qualify(where string) string {
	r := strings.NewReplacer("grant_id", "cc.grant_id", "connector_id", "cc.connector_id")
	return r.Replace(where)
}

// GitHubInstallURL is where the dashboard sends the owner to install
// repose's GitHub App; state comes back with the code.
func (s *Service) GitHubInstallURL(ctx context.Context, userID uuid.UUID, state string) (string, error) {
	if err := s.gate(ctx, userID); err != nil {
		return "", err
	}
	if s.GitHub == nil {
		return "", refuse(http.StatusServiceUnavailable, "unavailable", "Repose's GitHub app is not set up yet. Try again later.")
	}
	if len(state) > 128 || strings.ContainsAny(state, " \r\n&#") {
		return "", refuse(http.StatusBadRequest, "invalid", "The state is not valid.")
	}
	return s.GitHub.InstallURL(state), nil
}

// GitHubAuthorizeURL starts the App's OAuth authorization flow when GitHub
// redirected back from Configure without an OAuth code (setup_action=update).
// Falls back to InstallURL when the GitHub client has no OAuth ClientID.
func (s *Service) GitHubAuthorizeURL(ctx context.Context, userID uuid.UUID, state string) (string, error) {
	if err := s.gate(ctx, userID); err != nil {
		return "", err
	}
	if s.GitHub == nil {
		return "", refuse(http.StatusServiceUnavailable, "unavailable", "Repose's GitHub app is not set up yet. Try again later.")
	}
	if len(state) > 128 || strings.ContainsAny(state, " \r\n&#") {
		return "", refuse(http.StatusBadRequest, "invalid", "The state is not valid.")
	}
	if a, ok := s.GitHub.(githubAuthorizer); ok {
		if u := a.AuthorizeURL(state); u != "" {
			return u, nil
		}
	}
	return s.GitHub.InstallURL(state), nil
}

// GitHubSetupInput is POST /v1/connectors/github/setup: what GitHub sent
// back to the dashboard after an install or a change of repositories.
// Code is empty when GitHub sent none (a change made on GitHub): that
// refreshes an installation this account has connected already, and
// connects nothing new.
type GitHubSetupInput struct {
	InstallationID string `json:"installation_id"`
	Code           string `json:"code,omitempty"`
	Name           string `json:"name,omitempty"`
}

// githubRepos reads a GitHub connector's repositories.
func (s *Service) githubRepos(ctx context.Context, connectorID uuid.UUID) []github.Repo {
	var b []byte
	if err := s.Pool.QueryRow(ctx, "select github_repos from connectors where id = $1", connectorID).Scan(&b); err != nil || len(b) == 0 {
		return nil
	}
	var out []github.Repo
	_ = json.Unmarshal(b, &out)
	return out
}

// repoIDsFor is the repositories a scope's child is made for: every one
// the connecting user reaches for viewer, those they can push to for
// editor (critic cr-cn-more P0-1); only repo when it is set (App mode's
// automatic grant, DECISIONS I-1874, I-1908).
func repoIDsFor(repos []github.Repo, scope, repo string) []int64 {
	if def := cn.Lookup(cn.KindGitHub); def != nil {
		if needs, _, ok := def.Narrow(scope); ok {
			return narrowRepoIDsFor(repos, needs)
		}
	}
	var out []int64
	for _, r := range repos {
		if scope == "editor" && !r.Push {
			continue
		}
		if repo != "" && !strings.EqualFold(r.Name, repo) {
			continue
		}
		out = append(out, r.ID)
	}
	return out
}

// narrowRepoIDsFor resolves every repo named in a narrow GitHub scope
// (e.g. repo:edit:owner/name). If any requested repo is missing from the
// installation or lacks push when edit is asked, it returns nil so the
// grant fails closed rather than silently dropping a requested repo.
func narrowRepoIDsFor(repos []github.Repo, needs []cn.Need) []int64 {
	byName := make(map[string]github.Repo, len(repos))
	for _, r := range repos {
		byName[strings.ToLower(r.Name)] = r
	}
	seen := make(map[int64]bool, len(needs))
	var out []int64
	for _, n := range needs {
		r, ok := byName[strings.ToLower(n.Resource)]
		if !ok || (n.Access == "edit" && !r.Push) {
			return nil
		}
		if !seen[r.ID] {
			seen[r.ID] = true
			out = append(out, r.ID)
		}
	}
	return out
}

// revokeGitHubChildTokens revokes the primary token and every per-target
// token held by a GitHub child (multi-org unified grants hold one scoped
// token per target org).
func (s *Service) revokeGitHubChildTokens(ctx context.Context, v childValue) error {
	seen := map[string]bool{}
	var firstErr error
	revoke := func(tok string) {
		if tok == "" || seen[tok] {
			return
		}
		seen[tok] = true
		if err := s.GitHub.Revoke(ctx, tok); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	revoke(v.Token)
	for _, tt := range v.Targets {
		revoke(tt.Token)
	}
	return firstErr
}

// repoTarget returns the GitHub account/org login to pass as target to
// POST /applications/{client_id}/token/scoped for r.
func repoTarget(r github.Repo, fallback string) string {
	if r.Target != "" {
		return r.Target
	}
	if owner, _, ok := strings.Cut(r.Name, "/"); ok && owner != "" {
		return owner
	}
	return fallback
}

type targetGroup struct {
	Target string
	IDs    []int64
	Names  []string
}

// reposByTarget resolves the repositories a GitHub grant reaches, grouped by
// their GitHub target account/org (because /token/scoped accepts one target
// per minted token). primaryTarget (typically the project's checkout repo
// org) is placed first so the primary token matches the project's own org.
func reposByTarget(repos []github.Repo, scope, repo, primaryTarget, fallbackTarget string) []targetGroup {
	ids := repoIDsFor(repos, scope, repo)
	if len(ids) == 0 {
		return nil
	}
	want := make(map[int64]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	byKey := map[string]*targetGroup{}
	var keys []string
	for _, r := range repos {
		if !want[r.ID] {
			continue
		}
		t := repoTarget(r, fallbackTarget)
		key := strings.ToLower(t)
		g, ok := byKey[key]
		if !ok {
			g = &targetGroup{Target: t}
			byKey[key] = g
			keys = append(keys, key)
		}
		g.IDs = append(g.IDs, r.ID)
		g.Names = append(g.Names, r.Name)
	}
	primKey := strings.ToLower(primaryTarget)
	sort.Slice(keys, func(i, j int) bool {
		if keys[i] == primKey && keys[j] != primKey {
			return true
		}
		if keys[j] == primKey && keys[i] != primKey {
			return false
		}
		return keys[i] < keys[j]
	})
	out := make([]targetGroup, 0, len(keys))
	for _, k := range keys {
		g := byKey[k]
		sort.Strings(g.Names)
		sort.Slice(g.IDs, func(i, j int) bool { return g.IDs[i] < g.IDs[j] })
		out = append(out, *g)
	}
	return out
}

type setupAuthKey struct{}

// GitHubSetup connects, or refreshes, the account's GitHub connector for
// an installation (DECISIONS I-1856, I-1874). GitHub's setup URL warns
// that installation_id can be spoofed, so the code GitHub sent is
// exchanged for the installing user's token, and that user must see the
// installation. Owning it is not needed: every token acts as that user
// and reaches only what they do, so any member of an organisation may
// connect its installation, once per repose account. The user's token and
// refresh token are kept sealed; the repositories they reach, with push or
// not, are kept too, and read again at each check. Connecting sets the
// account's GitHub mode to the App (I-1872).
func (s *Service) GitHubSetup(ctx context.Context, userID uuid.UUID, in GitHubSetupInput) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	if s.GitHub == nil {
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "Repose's GitHub app is not set up yet. Try again later.")
	}
	inst := strings.TrimSpace(in.InstallationID)
	if inst == "" || strings.Trim(inst, "0123456789") != "" || len(inst) > 20 || len(in.Code) > 256 {
		return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not send the installation back. Install the app again from this page.")
	}
	var existing string
	var err error
	if in.Name == "" {
		// Unified GitHub connector: one connector per repose account covers
		// the user's personal account and every org installation they reach.
		// Connecting a second org updates the existing GitHub connector in
		// place instead of creating github-2.
		err = s.Pool.QueryRow(ctx, "select name from connectors where kind = 'github' and user_id = $1 order by created_at limit 1", userID).Scan(&existing)
	} else {
		err = s.Pool.QueryRow(ctx, "select name from connectors where kind = 'github' and user_id = $1 and inputs->>'installation_id' = $2", userID, inst).Scan(&existing)
	}
	if err != nil && !db.IsNoRows(err) {
		return nil, err
	}
	mine := err == nil
	ins, err := s.GitHub.Installation(ctx, inst)
	if err != nil {
		if github.Gone(err) {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub has no installation of repose's app by that id.")
		}
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
	}
	inputs := map[string]string{"installation_id": inst, "account": ins.Account}
	if ins.Org {
		inputs["org"] = "true"
	}
	if in.Code == "" {
		// A change of repositories made on GitHub, back without a code:
		// only an installation this account has connected is refreshed,
		// its repositories read again with the stored sign-in.
		if !mine {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not send the sign-in back. Install the app again from this page.")
		}
		r, err := s.byName(ctx, s.Pool, userID, existing)
		if err != nil {
			return nil, err
		}
		inputs["owner"] = r.Inputs["owner"]
		if _, err := s.githubRefreshRepos(ctx, r.ID); err != nil {
			if errors.Is(err, github.ErrSignInNeeded) {
				// Broken signin_needed already: the page shows how to
				// mend it, which needs a code.
				return s.Get(ctx, userID, existing)
			}
			return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
		}
		ij, _ := json.Marshal(inputs)
		cache, cerr := s.check(withCheckUser(ctx, userID), r.ID, cn.KindGitHub, inputs, nil)
		if cerr != nil {
			return nil, cerr
		}
		if _, err := s.Pool.Exec(ctx, `update connectors set inputs = $2, mcp_cache = coalesce($3, mcp_cache), status = 'ok', status_reason = null,
			notified_at = null, status_at = case when status <> 'ok' then now() else status_at end, checked_at = now() where id = $1`, r.ID, ij, nullJSON(cache)); err != nil {
			return nil, err
		}
		if access, perr := s.githubParent(ctx, r.ID, false); perr == nil && access != "" {
			s.syncGitHubIdentity(ctx, userID, access, false)
		}
		s.pushUser(ctx, userID)
		return s.Get(ctx, userID, existing)
	}
	auth, err := s.GitHub.Connect(ctx, in.Code, ins)
	switch {
	case errors.Is(err, github.ErrNotYours):
		return nil, refuse(http.StatusForbidden, "forbidden", "Your GitHub account cannot see that installation. Ask an owner of "+ins.Account+" to give you access to it on GitHub.")
	case err != nil:
		var ge *github.Error
		if errors.As(err, &ge) && ge.Status == http.StatusUnauthorized {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not accept the sign-in. Install the app again from this page.")
		}
		if ge == nil {
			s.log().Error("github connect failed", "event", "connector_connect", "kind", "github", "err", err.Error())
		}
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
	case len(auth.Repos) == 0:
		_ = s.GitHub.Revoke(context.WithoutCancel(ctx), auth.Token.Access)
		return nil, refuse(http.StatusBadRequest, "invalid", "You reach no repository in that installation. Pick at least one on GitHub.")
	}
	inputs["owner"] = auth.Login
	if len(auth.Accounts) > 0 {
		inputs["accounts"] = strings.Join(auth.Accounts, ", ")
	} else if ins.Account != "" {
		inputs["accounts"] = ins.Account
	}
	ij, _ := json.Marshal(inputs)
	rj, _ := json.Marshal(auth.Repos)
	ctx = context.WithValue(ctx, setupAuthKey{}, auth)
	if mine {
		r, err := s.byName(ctx, s.Pool, userID, existing)
		if err != nil {
			return nil, err
		}
		old, _ := s.openGitHubUser(ctx, s.Pool, r.ID, false)
		cache, cerr := s.check(withCheckUser(ctx, userID), r.ID, cn.KindGitHub, inputs, nil)
		if cerr != nil {
			return nil, cerr
		}
		err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `update connectors set inputs = $2, github_repos = $4, mcp_cache = coalesce($3, mcp_cache), status = 'ok', status_reason = null,
				notified_at = null, status_at = case when status <> 'ok' then now() else status_at end, checked_at = now() where id = $1`, r.ID, ij, nullJSON(cache), rj); err != nil {
				return err
			}
			if err := s.sealGitHubUser(ctx, tx, userID, r.ID, &auth.Token, true); err != nil {
				return err
			}
			return setGitHubApp(ctx, tx, userID)
		})
		if err != nil {
			return nil, err
		}
		if old != nil {
			_ = s.GitHub.Revoke(context.WithoutCancel(ctx), old.Access)
		}
		s.syncGitHubIdentity(ctx, userID, auth.Token.Access, false)
		s.pushUser(ctx, userID)
		return s.Get(ctx, userID, existing)
	}
	name := in.Name
	if name == "" {
		var taken []string
		rows, err := s.Pool.Query(ctx, "select name from connectors where user_id = $1", userID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				taken = append(taken, n)
			}
		}
		rows.Close()
		name = cn.SuggestGitHubName(ins.Account, taken)
	}
	if err := s.checkName(ctx, s.Pool, userID, cn.KindGitHub, name); err != nil {
		return nil, err
	}
	id := store.NewID()
	cache, err := s.check(withCheckUser(ctx, userID), id, cn.KindGitHub, inputs, nil)
	if err != nil {
		return nil, err
	}
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		// One installation once per repose account, even when two tabs
		// connect it at once.
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('repose-github-installation:' || $1 || ':' || $2))", userID.String(), inst); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, "select exists (select 1 from connectors where kind = 'github' and user_id = $1 and inputs->>'installation_id' = $2)", userID, inst).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return refuse(http.StatusConflict, "installation_taken", "You have connected that installation already.")
		}
		if err := s.checkName(ctx, tx, userID, cn.KindGitHub, name); err != nil {
			return err
		}
		var others int
		if err := tx.QueryRow(ctx, "select count(*) from connectors where user_id = $1 and kind = 'github' and env_default", userID).Scan(&others); err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `insert into connectors (id, user_id, name, kind, inputs, github_repos, mcp_cache, env_default, status, status_at, checked_at)
			values ($1, $2, $3, 'github', $4, $5, $6, $7, 'ok', $8, $8)`, id, userID, name, ij, rj, nullJSON(cache), others == 0, now); err != nil {
			return err
		}
		if err := s.sealGitHubUser(ctx, tx, userID, id, &auth.Token, false); err != nil {
			return err
		}
		if err := setGitHubApp(ctx, tx, userID); err != nil {
			return err
		}
		_, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_connect", id.String(), map[string]any{"kind": "github"})
		return err
	})
	if err != nil {
		_ = s.GitHub.Revoke(context.WithoutCancel(ctx), auth.Token.Access)
		return nil, err
	}
	s.log().Info("connector connected", "event", "connector_connect", "connector_id", id.String(), "kind", "github")
	s.syncGitHubIdentity(ctx, userID, auth.Token.Access, false)
	s.pushUser(ctx, userID)
	return s.Get(ctx, userID, name)
}

const (
	defaultGitHubRefreshCooldown = 15 * time.Second
	githubRefreshTimeout         = 30 * time.Second
	maxGitHubRefreshTracked      = 256
)

type ghRefreshCall struct {
	done      chan struct{}
	repos     []github.Repo
	refreshed bool
	err       error
}

// fetchAllGitHubRepos reads repositories across every installation the user
// reaches when the client supports GET /user/installations. It falls back to
// single-installation UserRepos only when /user/installations itself is
// unsupported (HTTP 404 on a minimal mock) or reports zero active installations
// (so an uninstalled app surfaces ErrNotYours/404 instead of looking like an
// empty repo list). Any other error (401, 5xx, rate limit, timeout) is returned
// so token rotation and cached-list preservation work without silently wiping
// other organisations' repositories.
func (s *Service) fetchAllGitHubRepos(ctx context.Context, access, fallbackInst, fallbackAccount string) ([]github.Repo, []string, error) {
	if multi, ok := s.GitHub.(githubMultiApp); ok {
		repos, installs, err := multi.AllUserRepos(ctx, access)
		if err == nil && len(installs) > 0 {
			var accounts []string
			seen := map[string]bool{}
			for _, ins := range installs {
				if ins.Account != "" && !seen[strings.ToLower(ins.Account)] {
					seen[strings.ToLower(ins.Account)] = true
					accounts = append(accounts, ins.Account)
				}
			}
			return repos, accounts, nil
		}
		if err != nil {
			var ge *github.Error
			if !errors.As(err, &ge) || ge.Status != http.StatusNotFound || ge.Op != "user installations" {
				return nil, nil, err
			}
		}
	}
	repos, err := s.GitHub.UserRepos(ctx, access, fallbackInst)
	if err != nil {
		return nil, nil, err
	}
	for i := range repos {
		if repos[i].Target == "" {
			repos[i].Target = fallbackAccount
		}
	}
	var accounts []string
	if fallbackAccount != "" {
		accounts = []string{fallbackAccount}
	}
	return repos, accounts, nil
}

func (s *Service) githubRefreshCooldown() time.Duration {
	if s.GitHubRefreshCooldown < 0 {
		return 0
	}
	if s.GitHubRefreshCooldown > 0 {
		return s.GitHubRefreshCooldown
	}
	return defaultGitHubRefreshCooldown
}

// githubRefreshRepos reads every installation's repositories the connecting
// user reaches again, with their stored sign-in, and keeps them. Concurrent
// refreshes of the same connector coalesce onto a single GitHub walk.
func (s *Service) githubRefreshRepos(ctx context.Context, connectorID uuid.UUID) ([]github.Repo, error) {
	repos, _, err := s.githubRefreshReposCoalesced(ctx, connectorID, false)
	return repos, err
}

// githubRefreshReposCoalesced coalesces concurrent refreshes per connector and,
// when respectCooldown is true (user-triggered refresh=1), skips hitting GitHub
// if the connector was refreshed within the cooldown window.
func (s *Service) githubRefreshReposCoalesced(ctx context.Context, connectorID uuid.UUID, respectCooldown bool) ([]github.Repo, bool, error) {
	s.ghRefreshMu.Lock()
	if call, ok := s.ghRefreshFlight[connectorID]; ok {
		s.ghRefreshMu.Unlock()
		select {
		case <-call.done:
			return call.repos, call.refreshed, call.err
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	cooldown := s.githubRefreshCooldown()
	if respectCooldown && cooldown > 0 {
		if last, ok := s.ghRefreshLast[connectorID]; ok && s.now().Sub(last) < cooldown {
			s.ghRefreshMu.Unlock()
			return nil, false, nil
		}
	}
	if s.ghRefreshFlight == nil {
		s.ghRefreshFlight = map[uuid.UUID]*ghRefreshCall{}
	}
	call := &ghRefreshCall{done: make(chan struct{})}
	s.ghRefreshFlight[connectorID] = call
	s.ghRefreshMu.Unlock()

	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshTimeout)
	repos, err := s.githubRefreshReposOnce(rctx, connectorID)
	cancel()

	call.repos = repos
	call.err = err
	call.refreshed = err == nil

	s.ghRefreshMu.Lock()
	delete(s.ghRefreshFlight, connectorID)
	if err == nil {
		now := s.now()
		if s.ghRefreshLast == nil {
			s.ghRefreshLast = map[uuid.UUID]time.Time{}
		}
		if len(s.ghRefreshLast) >= maxGitHubRefreshTracked {
			for k, ts := range s.ghRefreshLast {
				if now.Sub(ts) >= cooldown {
					delete(s.ghRefreshLast, k)
				}
			}
			if len(s.ghRefreshLast) >= maxGitHubRefreshTracked {
				clear(s.ghRefreshLast)
			}
		}
		s.ghRefreshLast[connectorID] = now
	}
	s.ghRefreshMu.Unlock()
	close(call.done)

	return call.repos, call.refreshed, call.err
}

// githubRefreshReposOnce performs one bounded live GitHub fetch and atomically
// updates github_repos (and inputs.accounts when discovered) in Postgres. If
// GitHub rejects the cached access token with 401, it rotates the user token
// once before failing.
func (s *Service) githubRefreshReposOnce(ctx context.Context, connectorID uuid.UUID) ([]github.Repo, error) {
	var rawInputs []byte
	if err := s.Pool.QueryRow(ctx, "select inputs from connectors where id = $1", connectorID).Scan(&rawInputs); err != nil {
		return nil, err
	}
	inputs := map[string]string{}
	_ = json.Unmarshal(rawInputs, &inputs)
	parent, err := s.githubParent(ctx, connectorID, false)
	if err != nil {
		return nil, err
	}
	repos, accounts, err := s.fetchAllGitHubRepos(ctx, parent, inputs["installation_id"], inputs["account"])
	var ge *github.Error
	if errors.As(err, &ge) && !ge.RateLimited && ge.Status == http.StatusUnauthorized {
		if parent, err = s.githubParent(ctx, connectorID, true); err != nil {
			return nil, err
		}
		repos, accounts, err = s.fetchAllGitHubRepos(ctx, parent, inputs["installation_id"], inputs["account"])
	}
	if err != nil {
		return nil, err
	}
	if repos == nil {
		repos = []github.Repo{}
	}
	rj, _ := json.Marshal(repos)
	if len(accounts) > 0 {
		joined := strings.Join(accounts, ", ")
		if _, err := s.Pool.Exec(ctx, `update connectors
			set github_repos = $2,
			    inputs = coalesce(inputs, '{}'::jsonb) || jsonb_build_object('accounts', $3::text)
			where id = $1`, connectorID, rj, joined); err != nil {
			return nil, err
		}
		return repos, nil
	}
	if _, err := s.Pool.Exec(ctx, "update connectors set github_repos = $2 where id = $1", connectorID, rj); err != nil {
		return nil, err
	}
	return repos, nil
}

// GitHubReposQuery holds filter, pagination and refresh parameters for
// GET /v1/connectors/github/repos (DECISIONS I-2334).
type GitHubReposQuery struct {
	Query   string
	Page    int
	PerPage int
	Refresh bool
}

// GitHubRepoItem is one repository returned by GET /v1/connectors/github/repos.
type GitHubRepoItem struct {
	Name          string `json:"name"`
	Owner         string `json:"owner"`
	Repo          string `json:"repo"`
	Private       bool   `json:"private"`
	Push          bool   `json:"push"`
	DefaultBranch string `json:"default_branch,omitempty"`
	PushedAt      string `json:"pushed_at,omitempty"`
	SizeKB        int64  `json:"size_kb,omitempty"`
	Connector     string `json:"connector"`
}

// GitHubReposPage is the paginated repository list for GET /v1/connectors/github/repos.
type GitHubReposPage struct {
	Connected    bool             `json:"connected"`
	Broken       bool             `json:"broken,omitempty"`
	Automatic    bool             `json:"automatic"`
	Mode         string           `json:"mode"`
	Accounts     []string         `json:"accounts"`
	Repositories []GitHubRepoItem `json:"repositories"`
	Total        int              `json:"total"`
	Page         int              `json:"page"`
	PerPage      int              `json:"per_page"`
	HasMore      bool             `json:"has_more"`
	Refreshed    bool             `json:"refreshed,omitempty"`
	RefreshError string           `json:"refresh_error,omitempty"`
}

// ListGitHubRepos returns the account's connected GitHub repositories with
// search, pagination, and optional live refresh from GitHub (DECISIONS I-2334).
// Accounts without connectors enabled or without a GitHub connector receive
// connected: false and an empty list so callers can offer connect + public URL.
func (s *Service) ListGitHubRepos(ctx context.Context, userID uuid.UUID, q GitHubReposQuery) (*GitHubReposPage, error) {
	page := q.Page
	if page < 1 {
		page = 1
	}
	perPage := q.PerPage
	if perPage <= 0 {
		perPage = 50
	}
	if perPage > 100 {
		perPage = 100
	}
	out := &GitHubReposPage{
		Accounts:     []string{},
		Repositories: []GitHubRepoItem{},
		Page:         page,
		PerPage:      perPage,
	}
	on, err := s.Enabled(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !on {
		return out, nil
	}
	if err := s.Pool.QueryRow(ctx, "select coalesce(github_mode, ''), github_automatic from users where id = $1", userID).Scan(&out.Mode, &out.Automatic); err != nil {
		return nil, err
	}

	rows, err := s.Pool.Query(ctx, `select id, name, status, coalesce(inputs, '{}'::jsonb), coalesce(github_repos, '[]'::jsonb)
		from connectors
		where user_id = $1 and kind = 'github'
		order by env_default desc, created_at asc`, userID)
	if err != nil {
		return nil, err
	}
	type ghConn struct {
		id     uuid.UUID
		name   string
		broken bool
		inputs map[string]string
		repos  []github.Repo
	}
	var conns []ghConn
	for rows.Next() {
		var c ghConn
		var status string
		var rawInputs, rawRepos []byte
		if err := rows.Scan(&c.id, &c.name, &status, &rawInputs, &rawRepos); err != nil {
			rows.Close()
			return nil, err
		}
		c.broken = status == cn.StatusBroken
		c.inputs = map[string]string{}
		_ = json.Unmarshal(rawInputs, &c.inputs)
		_ = json.Unmarshal(rawRepos, &c.repos)
		conns = append(conns, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(conns) == 0 {
		return out, nil
	}
	out.Connected = true

	if q.Refresh && s.GitHub != nil {
		for i := range conns {
			c := &conns[i]
			if c.broken {
				continue
			}
			fresh, didRefresh, rerr := s.githubRefreshReposCoalesced(ctx, c.id, true)
			if rerr == nil {
				if didRefresh {
					c.repos = fresh
					out.Refreshed = true
					var rawInputs []byte
					if err := s.Pool.QueryRow(ctx, "select coalesce(inputs, '{}'::jsonb) from connectors where id = $1", c.id).Scan(&rawInputs); err == nil {
						updated := map[string]string{}
						if json.Unmarshal(rawInputs, &updated) == nil {
							c.inputs = updated
						}
					}
				}
				continue
			}
			if errors.Is(rerr, github.ErrSignInNeeded) {
				c.broken = true
				continue
			}
			var ge *github.Error
			rateLimited := errors.As(rerr, &ge) && ge.RateLimited
			s.log().Warn("github repos refresh failed",
				"event", "connector_github_repos_refresh",
				"connector_id", c.id.String(),
				"rate_limited", rateLimited)
			if out.RefreshError == "" {
				out.RefreshError = "GitHub did not answer. Showing the last saved list."
			}
		}
	}

	seenAcct := map[string]bool{}
	addAccount := func(a string) {
		a = strings.TrimSpace(a)
		if a == "" {
			return
		}
		k := strings.ToLower(a)
		if !seenAcct[k] {
			seenAcct[k] = true
			out.Accounts = append(out.Accounts, a)
		}
	}

	byKey := map[string]GitHubRepoItem{}
	activeConns := 0
	for _, c := range conns {
		if c.broken {
			continue
		}
		activeConns++
		if accts := c.inputs["accounts"]; accts != "" {
			for _, a := range strings.Split(accts, ",") {
				addAccount(a)
			}
		} else if acct := c.inputs["account"]; acct != "" {
			addAccount(acct)
		}
		for _, r := range c.repos {
			name := strings.TrimSpace(r.Name)
			if name == "" {
				continue
			}
			owner, repo, _ := strings.Cut(name, "/")
			addAccount(r.Target)
			item := GitHubRepoItem{
				Name:          name,
				Owner:         owner,
				Repo:          repo,
				Private:       r.Private,
				Push:          r.Push,
				DefaultBranch: r.DefaultBranch,
				PushedAt:      r.PushedAt,
				SizeKB:        r.SizeKB,
				Connector:     c.name,
			}
			key := strings.ToLower(name)
			if prev, exists := byKey[key]; !exists || (!prev.Push && item.Push) || (prev.PushedAt == "" && item.PushedAt != "") {
				byKey[key] = item
			}
		}
	}
	if activeConns == 0 {
		out.Broken = true
		return out, nil
	}

	needle := strings.ToLower(strings.TrimSpace(q.Query))
	filtered := make([]GitHubRepoItem, 0, len(byKey))
	for _, item := range byKey {
		if needle != "" && !strings.Contains(strings.ToLower(item.Name), needle) {
			continue
		}
		filtered = append(filtered, item)
	}

	matchRank := func(item GitHubRepoItem) int {
		if needle == "" {
			return 0
		}
		lowerName := strings.ToLower(item.Name)
		lowerRepo := strings.ToLower(item.Repo)
		if lowerRepo == needle || lowerName == needle {
			return 0
		}
		if strings.HasPrefix(lowerRepo, needle) || strings.HasPrefix(lowerName, needle) {
			return 1
		}
		return 2
	}

	sort.Slice(filtered, func(i, j int) bool {
		if needle != "" {
			ri, rj := matchRank(filtered[i]), matchRank(filtered[j])
			if ri != rj {
				return ri < rj
			}
		}
		pi, pj := filtered[i].PushedAt, filtered[j].PushedAt
		if pi != pj {
			if pi == "" {
				return false
			}
			if pj == "" {
				return true
			}
			return pi > pj
		}
		return strings.ToLower(filtered[i].Name) < strings.ToLower(filtered[j].Name)
	})

	out.Total = len(filtered)
	start := out.Total
	if page-1 <= out.Total/perPage {
		start = (page - 1) * perPage
	}
	if start > out.Total {
		start = out.Total
	}
	end := min(start+perPage, out.Total)
	out.Repositories = make([]GitHubRepoItem, end-start)
	copy(out.Repositories, filtered[start:end])
	out.HasMore = end < out.Total
	return out, nil
}
