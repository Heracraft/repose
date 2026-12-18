package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/api/connectors"
)

// GitHub's connect flow (slice D, DECISIONS I-1856): the dashboard asks
// for the App's install URL, the owner installs on GitHub, GitHub sends
// them back to the dashboard with the installation id and a code, and the
// dashboard posts both here. The api checks with the code that the
// signed-in GitHub user can see the installation before it connects it.

func (s *Server) getGitHubInstallURL(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	state := r.URL.Query().Get("state")
	var u string
	if r.URL.Query().Get("mode") == "authorize" {
		u, err = c.GitHubAuthorizeURL(r.Context(), userFrom(r.Context()).ID, state)
	} else {
		u, err = c.GitHubInstallURL(r.Context(), userFrom(r.Context()).ID, state)
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": u})
	return nil
}

func (s *Server) postGitHubSetup(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	var in connectors.GitHubSetupInput
	if err := decode(r, &in); err != nil {
		return err
	}
	v, err := c.GitHubSetup(r.Context(), userFrom(r.Context()).ID, in)
	if err != nil {
		return err
	}
	// Connecting sets App mode, which keeps a GH_TOKEN off the machines.
	if err := s.pushGitHubToken(r.Context(), userFrom(r.Context()).ID); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

// getGitHubRepos lists repositories reachable by the account's GitHub
// connector(s), with optional search (`q`), pagination (`page`, `per_page`),
// and live GitHub refresh (`refresh=1`) (DECISIONS I-2334).
func (s *Server) getGitHubRepos(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	perPage, _ := strconv.Atoi(q.Get("per_page"))
	refreshVal := strings.ToLower(strings.TrimSpace(q.Get("refresh")))
	query := connectors.GitHubReposQuery{
		Query:   strings.TrimSpace(q.Get("q")),
		Page:    page,
		PerPage: perPage,
		Refresh: refreshVal == "1" || refreshVal == "true",
	}
	if s.d.Connectors == nil {
		if page < 1 {
			page = 1
		}
		if perPage <= 0 {
			perPage = 50
		}
		if perPage > 100 {
			perPage = 100
		}
		writeJSON(w, http.StatusOK, connectors.GitHubReposPage{
			Accounts:     []string{},
			Repositories: []connectors.GitHubRepoItem{},
			Page:         page,
			PerPage:      perPage,
		})
		return nil
	}
	res, err := s.d.Connectors.ListGitHubRepos(r.Context(), userFrom(r.Context()).ID, query)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}
