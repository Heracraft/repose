package api

import (
	"net/http"
	"strings"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
)

// Slice D's connectors on the fake api: GitHub's install flow, and the
// Azure and GCP setups, served by the same internal/connectors code the
// api serves them with.

// federatedRefusal is the api's check refusal for a federated kind.
func federatedRefusal(kind cn.Kind) string {
	switch kind {
	case cn.KindAzure:
		return "Azure refused the viewer identity. Check that it has the federated credential this connector's page shows for the viewer scope. A new one takes a few minutes to work."
	case cn.KindGCP:
		return "Google Cloud refused repose's token. Check that the provider's issuer is https://id.repose.run and that it maps google.subject to assertion.sub."
	}
	return "AWS refused the viewer role. Check that its trust policy names https://id.repose.run and this connector's viewer scope."
}

// federatedSetup is GET /v1/me/connectors/{name}/setup for Azure and GCP.
func federatedSetup(c *FakeConnector, d *cn.Definition) map[string]any {
	const iss = "https://id.repose.run"
	var facts map[string]cn.ScopeFacts
	out := map[string]any{"issuer": iss, "audience": c.Inputs["audience"]}
	switch d.Kind {
	case cn.KindAzure:
		var cmds string
		facts, cmds = cn.AzureSetup(iss, c.ID, c.Name, c.Inputs)
		out["commands"], out["commands_title"], out["console_url"] = cmds, "Azure CLI", cn.AzureConsoleURL
	case cn.KindGCP:
		var cmds, console string
		facts, cmds, console, _ = cn.GCPSetup(iss, c.ID, c.Inputs)
		out["commands"], out["commands_title"], out["console_url"] = cmds, "gcloud", console
	}
	var scopes []map[string]any
	for _, sc := range d.Scopes {
		m := map[string]any{"name": sc.Name, "sub": cn.FederationSub(c.ID, sc.Name)}
		f := facts[sc.Name]
		if f.ClientID != "" {
			m["client_id"] = f.ClientID
		}
		if f.Credential != "" {
			m["credential"] = f.Credential
		}
		if f.Principal != "" {
			m["principal"] = f.Principal
		}
		scopes = append(scopes, m)
	}
	out["scopes"] = scopes
	return out
}

// githubInstallURL answers the App's install URL with the dashboard's
// state, as the api does; the fake's App is "repose-test".
func (f *Fake) githubInstallURL(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	st := r.URL.Query().Get("state")
	if len(st) > 128 || strings.ContainsAny(st, " \r\n&#") {
		return invalid("The state is not valid.")
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": "https://github.com/apps/repose-test/installations/new?state=" + st})
	return nil
}

// githubSetup connects the installation GitHub sent back, acting as the
// user who connects it (I-1874). As the api refuses: a malformed id is
// invalid; a code starting "other" is a GitHub user who cannot reach the
// installation (forbidden); without a code only an installation this
// account holds is refreshed, and one broken signin_needed stays broken.
// Another repose account may hold the same installation. A second setup
// of the same installation refreshes the connector. A setup with a code
// sets the account's GitHub mode to app (I-1872).
func (f *Fake) githubSetup(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	var body struct {
		InstallationID string `json:"installation_id"`
		Code           string `json:"code"`
		Name           string `json:"name"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.InstallationID == "" || strings.Trim(body.InstallationID, "0123456789") != "" {
		return invalid("GitHub did not send the installation back. Install the app again from this page.")
	}
	mine := false
	for _, c := range f.cstate().byUser[u.ID] {
		if c.Kind == string(cn.KindGitHub) && c.Inputs["installation_id"] == body.InstallationID {
			mine = true
		}
	}
	if body.Code == "" && !mine {
		return invalid("GitHub did not send the sign-in back. Install the app again from this page.")
	}
	if strings.HasPrefix(body.Code, "other") {
		return errf("forbidden", "Your GitHub account can't reach that installation.")
	}
	// Connecting with GitHub's code makes the app what the machines use.
	connected := func(c *FakeConnector) *apiError {
		if body.Code != "" {
			f.setGhMode(u, ghModeApp)
		}
		writeJSON(w, http.StatusOK, f.connectorView(c))
		return nil
	}
	d := cn.Lookup(cn.KindGitHub)
	now := time.Now().UTC()
	for _, c := range f.cstate().byUser[u.ID] {
		if c.Kind == string(cn.KindGitHub) && c.Inputs["installation_id"] == body.InstallationID {
			if body.Code != "" || c.StatusReason != reasonSigninNeeded {
				c.Status, c.StatusReason, c.StatusAt, c.CheckedAt = cn.StatusOK, "", now, &now
			}
			return connected(c)
		}
	}
	var taken []string
	for _, c := range f.cstate().byUser[u.ID] {
		taken = append(taken, c.Name)
	}
	name := body.Name
	if name == "" {
		name = cn.SuggestName(cn.KindGitHub, taken)
	}
	if e := f.checkName(u, cn.KindGitHub, name); e != nil {
		return e
	}
	inputs := map[string]string{"installation_id": body.InstallationID, "account": "acme"}
	c := &FakeConnector{ID: f.nextUUID(), Name: name, Kind: string(cn.KindGitHub), Title: d.Title, Method: string(d.Method), Inputs: inputs,
		Status: cn.StatusOK, StatusAt: now, CheckedAt: &now, UpstreamMCP: d.UpstreamMCP(inputs), CreatedAt: now, owner: u.ID,
		Tools:        []string{"get_file_contents", "create_pull_request", "list_issues"},
		Repositories: []FakeRepo{{Name: "acme/app", Push: true}, {Name: "acme/docs", Push: false}}}
	c.Scopes = scopesFor(d, c.ID, inputs)
	c.EnvDefault = true
	for _, o := range f.cstate().byUser[u.ID] {
		if o.Kind == c.Kind && o.EnvDefault {
			c.EnvDefault = false
		}
	}
	f.cstate().byUser[u.ID] = append(f.cstate().byUser[u.ID], c)
	return connected(c)
}
