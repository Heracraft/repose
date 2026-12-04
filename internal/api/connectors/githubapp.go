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
			if err := s.GitHub.Revoke(ctx, v.Token); err != nil {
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

// repoNames is the names of ids, in repos' order, for the git helper's
// file.
func repoNames(repos []github.Repo, ids []int64) []string {
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []string
	for _, r := range repos {
		if want[r.ID] {
			out = append(out, r.Name)
		}
	}
	sort.Strings(out)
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
	err := s.Pool.QueryRow(ctx, "select name from connectors where kind = 'github' and user_id = $1 and inputs->>'installation_id' = $2", userID, inst).Scan(&existing)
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
		name = cn.SuggestName(cn.KindGitHub, taken)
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
	s.pushUser(ctx, userID)
	return s.Get(ctx, userID, name)
}

// githubRefreshRepos reads the installation's repositories the connecting
// user reaches again, with their stored sign-in, and keeps them.
func (s *Service) githubRefreshRepos(ctx context.Context, connectorID uuid.UUID) ([]github.Repo, error) {
	var inst string
	if err := s.Pool.QueryRow(ctx, "select inputs->>'installation_id' from connectors where id = $1", connectorID).Scan(&inst); err != nil {
		return nil, err
	}
	parent, err := s.githubParent(ctx, connectorID, false)
	if err != nil {
		return nil, err
	}
	repos, err := s.GitHub.UserRepos(ctx, parent, inst)
	if err != nil {
		return nil, err
	}
	rj, _ := json.Marshal(repos)
	if _, err := s.Pool.Exec(ctx, "update connectors set github_repos = $2 where id = $1", connectorID, rj); err != nil {
		return nil, err
	}
	return repos, nil
}
