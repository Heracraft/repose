package connectors

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors/github"
	cn "github.com/heracraft/repose/internal/connectors"
)

// A machine made from a GitHub repository clones it at its first start
// (DECISIONS I-1968). In App mode the clone's only credential is the
// automatic grant of the machine's own repository (I-1908, I-1910), so
// POST /projects asks CloneCheck first and refuses, in I-1948's words,
// a repository that grant would not reach. Outside App mode the machine
// clones with no credential, which reaches a public repository only; the
// api cannot tell a private repository from a missing one without one,
// so the machine says which it met.

// CloneCheck is POST /projects' check of a clone of repo (owner/repo) for
// a new machine whose disk is volumeBytes. It answers the name as GitHub
// spells it, which is repo itself outside App mode.
func (s *Service) CloneCheck(ctx context.Context, userID uuid.UUID, repo string, volumeBytes int64) (string, error) {
	on, err := s.Enabled(ctx, userID)
	if err != nil || !on {
		return repo, err
	}
	var mode string
	var automatic bool
	if err := s.Pool.QueryRow(ctx, "select github_mode, github_automatic from users where id = $1", userID).Scan(&mode, &automatic); err != nil {
		return "", err
	}
	if mode != GitHubModeApp {
		return repo, nil
	}
	if !automatic {
		return "", refuse(http.StatusConflict, "invalid", "Your machines don't get their own repository without asking, so the clone would have no access. Turn that on under Connectors, GitHub access.")
	}
	rows, err := s.Pool.Query(ctx, `select c.id, c.name, coalesce(c.github_repos, '[]'::jsonb),
		exists (select 1 from connector_projects cp where cp.connector_id = c.id)
		from connectors c where c.user_id = $1 and c.kind = 'github' and c.status <> 'broken'
		order by c.env_default desc, c.name`, userID)
	if err != nil {
		return "", err
	}
	type cand struct {
		id     uuid.UUID
		name   string
		repos  []github.Repo
		listed bool
	}
	var cs []cand
	for rows.Next() {
		var c cand
		var b []byte
		if err := rows.Scan(&c.id, &c.name, &b, &c.listed); err != nil {
			rows.Close()
			return "", err
		}
		_ = json.Unmarshal(b, &c.repos)
		cs = append(cs, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(cs) == 0 {
		return "", refuse(http.StatusConflict, "connector_broken", "Your GitHub connector stopped working, so the clone would have no access. Sign in to GitHub again on its page under Connectors.")
	}
	find := func(repos []github.Repo) (github.Repo, bool) {
		for _, r := range repos {
			if strings.EqualFold(r.Name, repo) {
				return r, true
			}
		}
		return github.Repo{}, false
	}
	var all []github.Repo
	for i := range cs {
		c := &cs[i]
		if _, ok := find(c.repos); !ok && s.GitHub != nil {
			// A repository made since the last read sends no callback
			// on an "All repositories" installation: read once more on
			// a miss, as the grant checks do (I-1948).
			if fresh, err := s.githubRefreshRepos(ctx, c.id); err == nil {
				c.repos = fresh
			}
		}
		r, ok := find(c.repos)
		all = append(all, c.repos...)
		if !ok {
			continue
		}
		if c.listed {
			// The automatic grant goes only where the connector's
			// project list lets it, and a new machine is on no list.
			return "", refuse(http.StatusConflict, "invalid", "The "+c.name+" connector reaches "+r.Name+" but only for the projects on its list, so a new machine gets no access. Clear the list on its page under Connectors.")
		}
		if why := cloneTooBig(r, volumeBytes); why != "" {
			return "", refuse(http.StatusConflict, "invalid", why)
		}
		return r.Name, nil
	}
	why := githubNarrowProblem(all, []cn.Need{{Product: "repo", Access: "read", Resource: repo}})
	if why == "" {
		why = "The GitHub connector does not reach " + repo + ". Add it under Change repositories on the connector's page."
	}
	return "", refuse(http.StatusConflict, "invalid", why)
}

// cloneTooBig says why r cannot be cloned onto a disk of volumeBytes: a
// repository past half the disk leaves no room for its working tree. ""
// when it fits or its size is unknown.
func cloneTooBig(r github.Repo, volumeBytes int64) string {
	if r.SizeKB <= 0 || volumeBytes <= 0 || r.SizeKB*1024 <= volumeBytes/2 {
		return ""
	}
	return fmt.Sprintf("%s is %s on GitHub, too big for this machine's %s disk. Choose a larger size.", r.Name, gb(r.SizeKB*1024), gb(volumeBytes))
}

func gb(b int64) string {
	g := float64(b) / (1 << 30)
	if g < 10 {
		return fmt.Sprintf("%.1f GB", g)
	}
	return fmt.Sprintf("%.0f GB", g)
}
