package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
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
// tests use a fake GitHub behind the same client).
type GitHubApp interface {
	InstallURL(state string) string
	Owner(ctx context.Context, code string, ins *github.Installation) (string, []github.Repo, error)
	Installation(ctx context.Context, id string) (*github.Installation, error)
	Mint(ctx context.Context, installationID string, perms map[string]string, repoIDs []int64, max int) (*github.Token, error)
	Revoke(ctx context.Context, token string) error
	OrgAdmin(ctx context.Context, installationID, org, login string) (bool, error)
}

// Status reasons of a GitHub connector the api breaks itself.
const (
	// ReasonOwnerLeft: the GitHub account that connected an organisation's
	// installation is no longer an active owner of it (critic cr-cn-more
	// P1-B). Another owner may connect it again.
	ReasonOwnerLeft = "owner_left"
	// ReasonNeedsMembers: GitHub refused the organisation membership read
	// (the App's Organization "Members: read" not approved).
	ReasonNeedsMembers = "needs_members"
)

// githubOwnerStill checks, for an organisation's installation, that the
// GitHub account that connected it is still an active owner. It breaks
// the connector (owner_left or needs_members) and returns an error when
// not; a transient failure returns an error and breaks nothing.
func (s *Service) githubOwnerStill(ctx context.Context, connectorID uuid.UUID, inputs map[string]string) error {
	if inputs["org"] != "true" {
		return nil
	}
	ok, err := s.GitHub.OrgAdmin(ctx, inputs["installation_id"], inputs["account"], inputs["owner"])
	switch {
	case errors.Is(err, github.ErrNeedsMembers):
		_ = s.markBroken(ctx, connectorID, ReasonNeedsMembers)
		return err
	case err != nil:
		return err
	case !ok || inputs["owner"] == "":
		_ = s.markBroken(ctx, connectorID, ReasonOwnerLeft)
		return github.ErrNotYours
	}
	return nil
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

// repoIDsFor is the repositories a scope's token is minted for: every one
// the connecting owner reaches for viewer, those they can push to for
// editor (critic cr-cn-more P0-1).
func repoIDsFor(repos []github.Repo, scope string) []int64 {
	var out []int64
	for _, r := range repos {
		if scope == "editor" && !r.Push {
			continue
		}
		out = append(out, r.ID)
	}
	return out
}

type setupReposKey struct{}

// GitHubSetup connects, or refreshes, the account's GitHub connector for
// an installation (DECISIONS I-1856). GitHub's setup URL warns that
// installation_id can be spoofed, and seeing an installation proves
// nothing (an organisation's member sees it), so the code GitHub sent is
// exchanged for the installing user's token, and that user must own the
// installation: be the user it is installed on, or an owner of its
// organisation. The repositories they reach, with push or not, are kept;
// every token is minted for those only. One installation belongs to one
// repose account. The user token is used for nothing else.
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
	var holder uuid.UUID
	var existing string
	err := s.Pool.QueryRow(ctx, "select user_id, name from connectors where kind = 'github' and inputs->>'installation_id' = $1", inst).Scan(&holder, &existing)
	if err != nil && !db.IsNoRows(err) {
		return nil, err
	}
	mine := err == nil && holder == userID
	takeover := false
	if err == nil && !mine {
		// An installation whose connecting owner left the organisation may
		// be taken over by another owner (critic cr-cn-more P1-B).
		var reason *string
		if s.Pool.QueryRow(ctx, "select status_reason from connectors where user_id = $1 and name = $2", holder, existing).Scan(&reason) != nil ||
			reason == nil || *reason != ReasonOwnerLeft || in.Code == "" {
			return nil, refuse(http.StatusConflict, "installation_taken", "Another repose account has connected that installation. Disconnect it there first.")
		}
		takeover = true
	}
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
	if mine {
		// A refresh without a code keeps the owner who connected it.
		if r, err := s.byName(ctx, s.Pool, userID, existing); err == nil {
			inputs["owner"] = r.Inputs["owner"]
		}
	}
	ij, _ := json.Marshal(inputs)
	if in.Code == "" {
		// A change of repositories made on GitHub, back without a code:
		// only an installation this account owns already is refreshed,
		// and its repositories stay as the owner's last sign-in read them.
		if !mine {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not send the sign-in back. Install the app again from this page.")
		}
		r, err := s.byName(ctx, s.Pool, userID, existing)
		if err != nil {
			return nil, err
		}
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
	login, repos, err := s.GitHub.Owner(ctx, in.Code, ins)
	switch {
	case errors.Is(err, github.ErrNotYours):
		return nil, refuse(http.StatusForbidden, "forbidden", "Only the GitHub account the app is installed on, or an owner of that organisation, can connect it.")
	case errors.Is(err, github.ErrNeedsMembers):
		return nil, refuse(http.StatusBadRequest, "invalid", "Repose's GitHub app may not read "+ins.Account+"'s members yet. An owner approves its new permissions in the organisation's settings on GitHub, under GitHub Apps; then connect again.")
	case err != nil:
		var ge *github.Error
		if errors.As(err, &ge) && ge.Status == http.StatusUnauthorized {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not accept the sign-in. Install the app again from this page.")
		}
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
	case len(repos) == 0:
		return nil, refuse(http.StatusBadRequest, "invalid", "That installation has no repository. Pick at least one on GitHub.")
	}
	inputs["owner"] = login
	ij, _ = json.Marshal(inputs)
	rj, _ := json.Marshal(repos)
	ctx = context.WithValue(ctx, setupReposKey{}, repos)
	if takeover {
		if err := s.Disconnect(ctx, holder, existing, false); err != nil {
			return nil, err
		}
		s.log().Info("github installation taken over by another owner", "event", "connector_disconnect", "kind", "github")
	}
	if mine {
		r, err := s.byName(ctx, s.Pool, userID, existing)
		if err != nil {
			return nil, err
		}
		cache, cerr := s.check(withCheckUser(ctx, userID), r.ID, cn.KindGitHub, inputs, nil)
		if cerr != nil {
			return nil, cerr
		}
		if _, err := s.Pool.Exec(ctx, `update connectors set inputs = $2, github_repos = $4, mcp_cache = coalesce($3, mcp_cache), status = 'ok', status_reason = null,
			notified_at = null, status_at = case when status <> 'ok' then now() else status_at end, checked_at = now() where id = $1`, r.ID, ij, nullJSON(cache), rj); err != nil {
			return nil, err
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
		// One installation, one repose account, even when two connect it
		// at once.
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('repose-github-installation:' || $1))", inst); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, "select exists (select 1 from connectors where kind = 'github' and inputs->>'installation_id' = $1)", inst).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return refuse(http.StatusConflict, "installation_taken", "Another repose account has connected that installation. Disconnect it there first.")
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
		_, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_connect", id.String(), map[string]any{"kind": "github"})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.log().Info("connector connected", "event", "connector_connect", "connector_id", id.String(), "kind", "github")
	s.pushUser(ctx, userID)
	return s.Get(ctx, userID, name)
}
