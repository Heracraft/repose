package api

import (
	"fmt"
	"net/http"
	"net/url"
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
func (f *Fake) federatedSetup(r *http.Request, c *FakeConnector, d *cn.Definition) map[string]any {
	const iss = "https://id.repose.run"
	var facts map[string]cn.ScopeFacts
	out := map[string]any{"issuer": iss, "audience": c.Inputs["audience"]}
	switch d.Kind {
	case cn.KindAzure:
		var cmds string
		facts, cmds = cn.AzureSetup(iss, c.ID, c.Name, c.Inputs)
		aud := c.Inputs["audience"]
		if aud == "" {
			aud = cn.AzureAudience
		}
		base := fakePublicBase(r)
		tmplTok := "azt-" + f.nextUUID()
		f.cstate().setupTokens[tmplTok] = &fakeSetupToken{connectorID: c.ID, purpose: "azure_template"}
		subTmplURL := base + "/v1/public/azure-template/" + tmplTok
		subUIURL := subTmplURL + "/ui"
		cbURL := ""
		if c.StatusReason == "setup" {
			cbTok := "azc-" + f.nextUUID()
			f.cstate().setupTokens[cbTok] = &fakeSetupToken{connectorID: c.ID, purpose: "azure_callback"}
			cbURL = base + "/v1/public/azure-setup/" + cbTok
			out["callback_url"] = cbURL
		}
		out["commands"], out["commands_title"], out["console_url"] = cmds, "Azure CLI", cn.AzureConsoleURL
		out["template"] = cn.AzureARMTemplate(iss, aud, c.ID, c.Name, "subscription", true)
		out["template_rg"] = cn.AzureARMTemplate(iss, aud, c.ID, c.Name, "rg", true)
		out["deploy_url"] = cn.AzurePortalDeployURL(subTmplURL, subUIURL)
		out["deploy_rg_url"] = cn.AzurePortalDeployURL(subTmplURL+"?scope=rg", subUIURL+"?scope=rg")
		out["cloud_shell_url"] = cn.AzureCloudShellURL
		out["cloud_shell_script"] = cn.AzureCloudShellScript(iss, aud, c.ID, c.Name, cbURL, true, "")
		out["cli_command"] = "repose connectors setup " + c.Name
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

func fakePublicBase(r *http.Request) string {
	if r == nil || r.Host == "" {
		return "https://api.repose.run"
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (f *Fake) connectorByID(id string) *FakeConnector {
	for _, list := range f.cstate().byUser {
		for _, c := range list {
			if c.ID == id {
				return c
			}
		}
	}
	return nil
}

func (f *Fake) publicAzureTemplate(w http.ResponseWriter, r *http.Request) *apiError {
	return f.serveFakeAzureTemplate(w, r, false)
}

func (f *Fake) publicAzureTemplateUI(w http.ResponseWriter, r *http.Request) *apiError {
	return f.serveFakeAzureTemplate(w, r, true)
}

func (f *Fake) serveFakeAzureTemplate(w http.ResponseWriter, r *http.Request, ui bool) *apiError {
	tok := f.cstate().setupTokens[r.PathValue("token")]
	if tok == nil || tok.purpose != "azure_template" {
		return errf("not_found", "Setup link not found or expired.")
	}
	c := f.connectorByID(tok.connectorID)
	if c == nil || c.Kind != string(cn.KindAzure) {
		return errf("not_found", "Setup link not found or expired.")
	}
	scope := r.URL.Query().Get("scope")
	if scope != "rg" {
		scope = "subscription"
	}
	var body string
	if ui {
		body = cn.AzureCreateUIDefinition(scope, c.Name, true)
	} else {
		aud := c.Inputs["audience"]
		if aud == "" {
			aud = cn.AzureAudience
		}
		body = cn.AzureARMTemplate("https://id.repose.run", aud, c.ID, c.Name, scope, true)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
	return nil
}

func (f *Fake) publicAzureCallback(w http.ResponseWriter, r *http.Request) *apiError {
	tok := f.cstate().setupTokens[r.PathValue("token")]
	if tok == nil || tok.purpose != "azure_callback" || tok.used {
		return errf("not_found", "Setup token not found, expired, or already used.")
	}
	c := f.connectorByID(tok.connectorID)
	if c == nil || c.Kind != string(cn.KindAzure) {
		return errf("not_found", "Setup token not found, expired, or already used.")
	}
	if c.StatusReason != "setup" {
		return errf("already_configured", "This Azure connector is already configured.")
	}
	var body struct {
		TenantID       string `json:"tenant_id"`
		ViewerClientID string `json:"viewer_client_id"`
		EditorClientID string `json:"editor_client_id"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	if strings.TrimSpace(body.TenantID) == "" {
		return invalid("Tenant id (tenant_id) is required.")
	}
	if strings.TrimSpace(body.ViewerClientID) == "" && strings.TrimSpace(body.EditorClientID) == "" {
		return invalid("Provide at least one of viewer_client_id or editor_client_id.")
	}
	d := cn.Lookup(cn.KindAzure)
	cur := map[string]string{}
	for k, v := range c.Inputs {
		cur[k] = v
	}
	cur["tenant_id"] = body.TenantID
	if strings.TrimSpace(body.ViewerClientID) != "" {
		cur["viewer_client_id"] = body.ViewerClientID
	}
	if strings.TrimSpace(body.EditorClientID) != "" {
		cur["editor_client_id"] = body.EditorClientID
	}
	norm, err := d.Normalize(cur)
	if err != nil {
		return invalid("%s", err.Error())
	}
	for _, t := range f.cstate().setupTokens {
		if t.connectorID == c.ID && t.purpose == "azure_callback" {
			t.used = true
		}
	}
	now := time.Now().UTC()
	c.Inputs, c.Scopes, c.UpstreamMCP = norm, scopesFor(d, c.ID, norm), d.UpstreamMCP(norm)
	c.Status, c.StatusReason, c.StatusAt, c.CheckedAt = cn.StatusOK, "", now, &now
	f.cstate().checkOK[c.ID] = true
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": c.Name})
	return nil
}

// FakeGitHubInstallation is the installation a local install
// (SetGitHubInstallBase, CompleteGitHubInstall) sends back.
const FakeGitHubInstallation = "4242"

// maxGitHubInstalls bounds the installs started and never finished.
const maxGitHubInstalls = 256

// SetGitHubInstallBase moves the URL install-url answers with from
// github.com to base; cmd/fakeapi points it at its own page, which
// finishes the install and sends the browser back to the dashboard, so a
// local dashboard never leaves localhost.
func (f *Fake) SetGitHubInstallBase(base string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cstate().githubInstallBase = base
}

// CompleteGitHubInstall stands for GitHub after the user installed the
// App: it returns the dashboard's setup URL GitHub sends the browser to,
// <origin>/connectors/connect/github with the installation, a code and
// the state, or "" when the install was started without an Origin. The
// dashboard then posts them to POST /connectors/github/setup. An unknown
// state is an error.
func (f *Fake) CompleteGitHubInstall(state string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cs := f.cstate()
	origin, ok := cs.githubInstalls[state]
	if !ok {
		return "", fmt.Errorf("no install was started with state %q", state)
	}
	delete(cs.githubInstalls, state)
	if origin == "" {
		return "", nil
	}
	q := url.Values{"installation_id": {FakeGitHubInstallation}, "setup_action": {"install"}, "code": {"fake-code"}, "state": {state}}
	return strings.TrimRight(origin, "/") + "/connectors/connect/github?" + q.Encode(), nil
}

// requestOrigin is the dashboard's origin a browser's request names: its
// Origin, or its Referer's.
func requestOrigin(r *http.Request) string {
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		return o
	}
	if u, err := url.Parse(r.Header.Get("Referer")); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return ""
}

// githubInstallURL answers the App's install URL with the dashboard's
// state, as the api does; the fake's App is "repose-test". With
// SetGitHubInstallBase the URL is that local page instead.
func (f *Fake) githubInstallURL(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	st := r.URL.Query().Get("state")
	if len(st) > 128 || strings.ContainsAny(st, " \r\n&#") {
		return invalid("The state is not valid.")
	}
	mode := r.URL.Query().Get("mode")
	cs := f.cstate()
	if mode == "authorize" {
		if origin := requestOrigin(r); origin != "" && cs.githubInstallBase != "" {
			q := url.Values{"code": {"fake-code"}, "state": {st}}
			writeJSON(w, http.StatusOK, map[string]string{"url": strings.TrimRight(origin, "/") + "/connectors/connect/github?" + q.Encode()})
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]string{"url": "https://github.com/login/oauth/authorize?client_id=repose-test&state=" + url.QueryEscape(st)})
		return nil
	}
	if cs.githubInstallBase != "" {
		if cs.githubInstalls == nil || len(cs.githubInstalls) >= maxGitHubInstalls {
			cs.githubInstalls = map[string]string{}
		}
		cs.githubInstalls[st] = requestOrigin(r)
		writeJSON(w, http.StatusOK, map[string]string{"url": cs.githubInstallBase + "?state=" + url.QueryEscape(st)})
		return nil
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
// sets the account's GitHub mode to app (I-1872), and opens a cardless
// cloud trial that waited on a GitHub account (verifyCloudTrialByGitHub).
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
		if body.Code != "" || c.StatusReason != reasonSigninNeeded {
			// GitHub's code (or a working stored user token on setup_action=update)
			// names the person, whose account the api keeps for the cardless cloud
			// trial (I-2361, I-2603).
			f.verifyCloudTrialByGitHub()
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
