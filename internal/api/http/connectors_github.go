package httpapi

import (
	"net/http"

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
	u, err := c.GitHubInstallURL(r.Context(), userFrom(r.Context()).ID, r.URL.Query().Get("state"))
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
