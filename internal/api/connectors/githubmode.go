package connectors

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/db"
)

// GitHub on the machines is one mode per account (DECISIONS I-1872): the
// laptop's gh login copied, repose's GitHub App acting as the user, or
// neither. Never two at once.
const (
	GitHubModeLogin = "login"
	GitHubModeApp   = "app"
	GitHubModeNone  = "none"
)

// setGitHubApp is a connect's switch to the App, audited as a switch in
// Settings is (DECISIONS I-1908).
func setGitHubApp(ctx context.Context, tx db.Tx, userID uuid.UUID) error {
	var old string
	if err := tx.QueryRow(ctx, "select github_mode from users where id = $1 for update", userID).Scan(&old); err != nil || old == GitHubModeApp {
		return err
	}
	if _, err := tx.Exec(ctx, "update users set github_mode = 'app' where id = $1", userID); err != nil {
		return err
	}
	_, err := store.Audit(ctx, tx, "user:"+userID.String(), "github_mode", userID.String(), map[string]any{"from": old, "to": GitHubModeApp, "by": "connect"})
	return err
}

// githubMode is the account's mode.
func githubMode(ctx context.Context, q store.Querier, userID uuid.UUID) (string, error) {
	var m string
	err := q.QueryRow(ctx, "select github_mode from users where id = $1", userID).Scan(&m)
	return m, err
}

// githubModeOn refuses a GitHub grant outside App mode: the machines use
// the gh login, or nothing, for GitHub.
func (s *Service) githubModeOn(ctx context.Context, userID uuid.UUID) error {
	m, err := githubMode(ctx, s.Pool, userID)
	if err != nil {
		return err
	}
	if m != GitHubModeApp {
		return refuse(http.StatusConflict, "github_mode_off", "Your machines don't use the GitHub app. Switch to it in Settings, GitHub.")
	}
	return nil
}

// SetGitHubMode is PATCH /me's github.mode. The App needs a working
// GitHub connector. Leaving it ends every live GitHub grant; entering it
// issues each running machine's automatic grant now rather than at the
// next tick.
func (s *Service) SetGitHubMode(ctx context.Context, userID uuid.UUID, mode string) error {
	switch mode {
	case GitHubModeLogin, GitHubModeApp, GitHubModeNone:
	default:
		return refuse(http.StatusBadRequest, "invalid", "mode is login, app or none")
	}
	var old string
	err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, "select github_mode from users where id = $1 for update", userID).Scan(&old); err != nil {
			return err
		}
		if mode == GitHubModeApp {
			var ok bool
			if err := tx.QueryRow(ctx, "select exists (select 1 from connectors where user_id = $1 and kind = 'github' and status <> 'broken')", userID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return refuse(http.StatusConflict, "github_not_connected", "Connect GitHub first, on the Connectors page.")
			}
		}
		if _, err := tx.Exec(ctx, "update users set github_mode = $2 where id = $1", userID, mode); err != nil {
			return err
		}
		if old != mode {
			_, err := store.Audit(ctx, tx, "user:"+userID.String(), "github_mode", userID.String(), map[string]any{"from": old, "to": mode})
			return err
		}
		return nil
	})
	if err != nil || old == mode {
		return err
	}
	s.log().Info("github mode changed", "event", "github_mode", "from", old, "to", mode)
	if old == GitHubModeApp {
		return s.endGrants(ctx, cn.EndRevoked, "c.user_id = $1 and c.kind = 'github'", userID)
	}
	if mode == GitHubModeApp {
		return s.issueGitHubAutomaticAll(ctx, userID)
	}
	return nil
}

// SetGitHubAutomatic is PATCH /me's github.automatic (DECISIONS I-1908):
// whether App mode gives each machine its own repository without asking.
// Turning it off ends every live automatic grant; turning it on issues
// them now rather than at the next tick.
func (s *Service) SetGitHubAutomatic(ctx context.Context, userID uuid.UUID, on bool) error {
	var old bool
	err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, "select github_automatic from users where id = $1 for update", userID).Scan(&old); err != nil {
			return err
		}
		if old == on {
			return nil
		}
		if _, err := tx.Exec(ctx, "update users set github_automatic = $2 where id = $1", userID, on); err != nil {
			return err
		}
		_, err := store.Audit(ctx, tx, "user:"+userID.String(), "github_automatic", userID.String(), map[string]any{"from": old, "to": on})
		return err
	})
	if err != nil || old == on {
		return err
	}
	s.log().Info("github automatic changed", "event", "github_automatic", "to", on)
	if !on {
		return s.endGrants(ctx, cn.EndRevoked, "c.user_id = $1 and c.kind = 'github' and g.granted_via = '"+cn.ViaAutomatic+"'", userID)
	}
	return s.issueGitHubAutomaticAll(ctx, userID)
}

// issueGitHubAutomaticAll issues the automatic grant of each running
// machine of the account now.
func (s *Service) issueGitHubAutomaticAll(ctx context.Context, userID uuid.UUID) error {
	if on, err := s.Enabled(ctx, userID); err != nil || !on {
		return err
	}
	rows, err := s.Pool.Query(ctx, "select id, guest_id from projects where user_id = $1 and state = 'running' and guest_id is not null and destroyed_at is null", userID)
	if err != nil {
		return err
	}
	type proj struct{ id, guest uuid.UUID }
	var ps []proj
	for rows.Next() {
		var p proj
		if rows.Scan(&p.id, &p.guest) == nil {
			ps = append(ps, p)
		}
	}
	rows.Close()
	for _, p := range ps {
		if err := s.issueGitHubAutomatic(ctx, userID, p.id, p.guest); err != nil {
			s.log().Warn("github automatic grant not issued", "event", "connector_grant_issue", "project_id", p.id.String(), "err", err.Error())
		}
	}
	return nil
}

// githubOwnRepo is the account's GitHub connector that reaches the
// project's own repository while App mode's automatic grant is on
// (DECISIONS I-1874, I-1908, I-1910): its id, its repositories and the
// repository's name. only, unless uuid.Nil, is the one connector
// considered. ok is false outside App mode, with the switch off, for a
// project with no GitHub remote (I-1882) or one no connector reaches, and
// for a connector with a standing grant on the project.
func (s *Service) githubOwnRepo(ctx context.Context, userID, projectID, only uuid.UUID) (id uuid.UUID, repos []github.Repo, repo string, ok bool, err error) {
	var mode string
	var automatic bool
	if err = s.Pool.QueryRow(ctx, "select github_mode, github_automatic from users where id = $1", userID).Scan(&mode, &automatic); err != nil || mode != GitHubModeApp || !automatic {
		return
	}
	var remote *string
	if err = s.Pool.QueryRow(ctx, "select coalesce(remote_url, checkout_remote) from projects where id = $1", projectID).Scan(&remote); err != nil {
		return
	}
	want := ""
	if remote != nil {
		want = cn.GitHubRemoteRepo(*remote)
	}
	if want == "" {
		return
	}
	var onlyArg any
	if only != uuid.Nil {
		onlyArg = only
	}
	rows, err := s.Pool.Query(ctx, `select c.id, coalesce(c.github_repos, '[]'::jsonb) from connectors c
		where c.user_id = $1 and c.kind = 'github' and c.status <> 'broken' and ($3::uuid is null or c.id = $3)
		and (not exists (select 1 from connector_projects cp where cp.connector_id = c.id)
		     or exists (select 1 from connector_projects cp where cp.connector_id = c.id and cp.project_id = $2))
		and not exists (select 1 from connector_standing st where st.connector_id = c.id and st.project_id = $2)
		order by c.env_default desc, c.name`, userID, projectID, onlyArg)
	if err != nil {
		return
	}
	type cand struct {
		id    uuid.UUID
		repos []github.Repo
	}
	var cs []cand
	for rows.Next() {
		var c cand
		var b []byte
		if rows.Scan(&c.id, &b) == nil {
			_ = json.Unmarshal(b, &c.repos)
			cs = append(cs, c)
		}
	}
	rows.Close()
	for _, c := range cs {
		for _, r := range c.repos {
			if strings.EqualFold(r.Name, want) {
				return c.id, c.repos, r.Name, true, nil
			}
		}
	}
	return
}

// issueGitHubAutomatic is App mode's automatic grant at a machine's start
// (DECISIONS I-1874, I-1908, I-1910; "default grant" before): its own
// project's repository without asking, for the first hour. Nothing renews
// it; after it an agent's ask for that repository is granted at once
// (ResolveAsk's Auto). A machine with no GitHub remote gets nothing
// without asking (I-1882): its agent asks, and the question says it
// reaches every repository. Nothing is issued while the machine has a
// live grant of that connector, so an agent's wider grant stands.
func (s *Service) issueGitHubAutomatic(ctx context.Context, userID, projectID, gid uuid.UUID) error {
	id, repos, repo, ok, err := s.githubOwnRepo(ctx, userID, projectID, uuid.Nil)
	if err != nil || !ok {
		return err
	}
	var live bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 from connector_grants g where g.connector_id = $1 and g.guest_id = $2 and g.ended_at is null and g.expires_at > $3)`,
		id, gid, s.now()).Scan(&live); err != nil || live {
		return err
	}
	scope := "editor"
	if len(repoIDsFor(repos, "editor", repo)) == 0 {
		scope = "viewer"
	}
	_, err = s.Issue(ctx, IssueInput{UserID: userID, ConnectorID: id, ProjectID: projectID, Scope: scope, DurationS: cn.AutomaticGrantSeconds,
		Via: cn.ViaAutomatic, Actor: "system", GitHubRepo: repo})
	return err
}
