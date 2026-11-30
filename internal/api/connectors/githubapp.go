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
	Confirm(ctx context.Context, code, installationID string) error
	Installation(ctx context.Context, id string) (*github.Installation, error)
	Mint(ctx context.Context, installationID string, perms map[string]string, max int) (*github.Token, error)
	Revoke(ctx context.Context, token string) error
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
type GitHubSetupInput struct {
	InstallationID string `json:"installation_id"`
	Code           string `json:"code"`
	Name           string `json:"name,omitempty"`
}

// GitHubSetup connects, or refreshes, the account's GitHub connector for
// an installation. GitHub's setup URL warns that installation_id can be
// spoofed, so the code GitHub sent with it is exchanged for the installing
// user's token and the installation must be one that user can see
// (DECISIONS I-1856). That user token is used for nothing else.
func (s *Service) GitHubSetup(ctx context.Context, userID uuid.UUID, in GitHubSetupInput) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	if s.GitHub == nil {
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "Repose's GitHub app is not set up yet. Try again later.")
	}
	inst := strings.TrimSpace(in.InstallationID)
	if inst == "" || strings.Trim(inst, "0123456789") != "" || len(inst) > 20 || in.Code == "" || len(in.Code) > 256 {
		return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not send the installation back. Install the app again from this page.")
	}
	if err := s.GitHub.Confirm(ctx, in.Code, inst); err != nil {
		if errors.Is(err, github.ErrNotYours) {
			return nil, refuse(http.StatusForbidden, "forbidden", "The GitHub account you signed in with cannot see that installation.")
		}
		var ge *github.Error
		if errors.As(err, &ge) {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub did not accept the sign-in. Install the app again from this page.")
		}
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
	}
	ins, err := s.GitHub.Installation(ctx, inst)
	if err != nil {
		if github.Gone(err) {
			return nil, refuse(http.StatusBadRequest, "invalid", "GitHub has no installation of repose's app by that id.")
		}
		return nil, refuse(http.StatusServiceUnavailable, "unavailable", "GitHub did not answer. Try again in a minute.")
	}
	inputs := map[string]string{"installation_id": inst, "account": ins.Account}
	ij, _ := json.Marshal(inputs)
	// The installation is connected already: refresh it (a change of
	// repositories sends the owner back here).
	var existing string
	err = s.Pool.QueryRow(ctx, "select name from connectors where user_id = $1 and kind = 'github' and inputs->>'installation_id' = $2", userID, inst).Scan(&existing)
	if err == nil {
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
	if !db.IsNoRows(err) {
		return nil, err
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
		if err := s.checkName(ctx, tx, userID, cn.KindGitHub, name); err != nil {
			return err
		}
		var others int
		if err := tx.QueryRow(ctx, "select count(*) from connectors where user_id = $1 and kind = 'github' and env_default", userID).Scan(&others); err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `insert into connectors (id, user_id, name, kind, inputs, mcp_cache, env_default, status, status_at, checked_at)
			values ($1, $2, $3, 'github', $4, $5, $6, 'ok', $7, $7)`, id, userID, name, ij, nullJSON(cache), others == 0, now); err != nil {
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
