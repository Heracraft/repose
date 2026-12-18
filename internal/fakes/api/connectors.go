package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
)

// The connectors of docs/interfaces/api.md (DECISIONS I-1834..I-1862): a
// provider account connected once for the account and granted to a
// project's machine. The fake keeps the shapes the CLI and the dashboard
// read and refuses what the api refuses, in the api's words:
// connector_name_reserved, connector_exists (with the suggestion),
// connector_check_failed (a token starting "bad", or an AWS connector's
// roles before CheckPasses), connectors_not_enabled (SetConnectorsEnabled),
// connector_not_allowed (a project off the connector's list), and the
// address rules. It never keeps a token: it records only that one was
// given, as the api keeps only the sealed parent.

// FakeConnector is a connector as the api returns it.
type FakeConnector struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	Title        string            `json:"title"`
	Method       string            `json:"method"`
	Inputs       map[string]string `json:"inputs"`
	HasToken     bool              `json:"has_token"`
	Status       string            `json:"status"`
	StatusReason string            `json:"status_reason,omitempty"`
	StatusAt     time.Time         `json:"status_at"`
	CheckedAt    *time.Time        `json:"checked_at,omitempty"`
	EnvDefault   bool              `json:"env_default"`
	Projects     []string          `json:"projects"`
	Standing     []FakeStanding    `json:"standing"`
	Scopes       []FakeScope       `json:"scopes"`
	UpstreamMCP  string            `json:"upstream_mcp,omitempty"`
	Tools        []string          `json:"tools"`
	LiveGrants   int               `json:"live_grants"`
	HasEnv       bool              `json:"has_env"`
	Repositories []FakeRepo        `json:"repositories,omitempty"`
	Next         string            `json:"next,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	MCPOff       bool              `json:"mcp_off,omitempty"`
	AutoExtend   bool              `json:"auto_extend"`
	AutoRead     bool              `json:"auto_read"`
	HasNarrow    bool              `json:"has_narrow,omitempty"`
	owner        string
}

// FakeStanding is one standing grant.
type FakeStanding struct {
	ProjectID    string `json:"project_id"`
	Scope        string `json:"scope"`
	MaxDurationS int    `json:"max_duration_s"`
	Paused       bool   `json:"paused,omitempty"`
}

// FakeScope is one scope of a connector.
type FakeScope struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Ready       bool   `json:"ready"`
	Sub         string `json:"sub,omitempty"`
}

// FakeGrant is a grant as the api returns it.
type FakeGrant struct {
	ID          string `json:"id"`
	Connector   string `json:"connector"`
	ConnectorID string `json:"connector_id"`
	Kind        string `json:"kind"`
	ProjectID   string `json:"project_id"`
	// Project is the project's name, kept after it is destroyed, as the
	// api's (I-1884).
	Project    string     `json:"project"`
	GuestID    string     `json:"guest_id"`
	Scope      string     `json:"scope"`
	State      string     `json:"state"`
	StartsAt   time.Time  `json:"starts_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	EndReason  string     `json:"end_reason,omitempty"`
	GrantedVia string     `json:"granted_via"`
}

type connectorState struct {
	byUser   map[string][]*FakeConnector
	grants   []*FakeGrant
	disabled map[string]bool
	checkOK  map[string]bool // connector id -> the AWS trust is in place
	notHere  map[string]bool // project id -> its host has no connector forward (an owned Mac)
	// tokensLive are the minted token names a connector's provider would
	// not revoke (its parent deleted there), by connector id.
	tokensLive  map[string][]string
	setupTokens map[string]*fakeSetupToken
	// githubInstallBase is where install-url points when set
	// (SetGitHubInstallBase); githubInstalls are the installs started and
	// not finished, the dashboard's origin by state.
	githubInstallBase string
	githubInstalls    map[string]string
}

type fakeSetupToken struct {
	connectorID string
	purpose     string
	used        bool
}

// SetConnectorTokensLive makes the account's connector name hold minted
// tokens its provider will not revoke, as after the owner deleted its
// parent token there: a disconnect is refused connector_tokens_live
// naming them, unless sent with anyway=1 (critic cr-cn-api N2).
func (f *Fake) SetConnectorTokensLive(userID, name string, tokens []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.connectorByName(userID, name); c != nil {
		if f.cstate().tokensLive == nil {
			f.cstate().tokensLive = map[string][]string{}
		}
		f.cstate().tokensLive[c.ID] = tokens
	}
}

// SetNotOnThisHost puts the project on a host without the connector
// forward, as an owned Mac is today (DECISIONS I-1844): its relayed
// connectors read not_on_this_host.
func (f *Fake) SetNotOnThisHost(projectID string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cstate().notHere == nil {
		f.cstate().notHere = map[string]bool{}
	}
	f.cstate().notHere[projectID] = on
}

func (f *Fake) cstate() *connectorState {
	if f.conns == nil {
		f.conns = &connectorState{byUser: map[string][]*FakeConnector{}, disabled: map[string]bool{}, checkOK: map[string]bool{}, setupTokens: map[string]*fakeSetupToken{}}
	}
	if f.conns.setupTokens == nil {
		f.conns.setupTokens = map[string]*fakeSetupToken{}
	}
	return f.conns
}

// SetConnectorsEnabled turns the per-account gate for userID (DECISIONS
// I-1862): off refuses every connector route connectors_not_enabled.
func (f *Fake) SetConnectorsEnabled(userID string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cstate().disabled[userID] = !on
}

// SetConnectorBroken marks the account's connector broken, as the api
// does when the provider refuses its token: auth_failed, or for GitHub
// signin_needed, a user token GitHub would not refresh (I-1874).
func (f *Fake) SetConnectorBroken(userID, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.connectorByName(userID, name); c != nil {
		reason := "auth_failed"
		if c.Kind == string(cn.KindGitHub) {
			reason = reasonSigninNeeded
		}
		c.Status, c.StatusReason, c.StatusAt = cn.StatusBroken, reason, time.Now().UTC()
	}
}

// CheckPasses makes the next check of an AWS connector pass, as it does
// once the owner made the roles that trust repose.
func (f *Fake) CheckPasses(userID, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.connectorByName(userID, name); c != nil {
		f.cstate().checkOK[c.ID] = true
	}
}

func (f *Fake) connectorByName(userID, name string) *FakeConnector {
	for _, c := range f.cstate().byUser[userID] {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (f *Fake) connectorsGate(u *userRec) *apiError {
	if f.cstate().disabled[u.ID] {
		return errf("forbidden", "Connectors are not on for this account yet.").withCode("connectors_not_enabled")
	}
	return nil
}

func (e *apiError) withCode(code string) *apiError {
	e.Code = code
	return e
}

func init() {
	statusOf["connectors_not_enabled"] = http.StatusForbidden
	statusOf["connector_name_reserved"] = http.StatusBadRequest
	statusOf["connector_exists"] = http.StatusConflict
	statusOf["connector_check_failed"] = http.StatusUnprocessableEntity
	statusOf["connector_not_allowed"] = http.StatusForbidden
	statusOf["connector_broken"] = http.StatusConflict
	statusOf["not_running"] = http.StatusConflict
	statusOf["connector_tokens_live"] = http.StatusConflict
	statusOf["already_configured"] = http.StatusConflict
}

func (f *Fake) registerConnectors() {
	f.handle("GET /v1/connectors/kinds", f.listConnectorKinds)
	f.handle("GET /v1/me/connectors", f.listConnectors)
	f.handle("POST /v1/me/connectors", f.createConnector)
	f.handle("GET /v1/me/connectors/{name}", f.getConnector)
	f.handle("PATCH /v1/me/connectors/{name}", f.patchConnector)
	f.handle("DELETE /v1/me/connectors/{name}", f.deleteConnector)
	f.handle("POST /v1/me/connectors/{name}/check", f.checkConnector)
	f.handle("PUT /v1/me/connectors/{name}/projects", f.putConnectorProjects)
	f.handle("PUT /v1/me/connectors/{name}/standing", f.putConnectorStanding)
	f.handle("GET /v1/me/connectors/{name}/grants", f.listConnectorGrants)
	f.handle("GET /v1/me/connectors/{name}/setup", f.getConnectorSetup)
	f.handle("GET /v1/projects/{id}/connectors", f.listProjectConnectors)
	f.handle("GET /v1/projects/{id}/connector-grants", f.listProjectGrants)
	f.handle("POST /v1/projects/{id}/connector-grants", f.createProjectGrant)
	f.handle("DELETE /v1/projects/{id}/connector-grants/{grant_id}", f.deleteProjectGrant)
	f.handle("GET /v1/connectors/github/install-url", f.githubInstallURL)
	f.handle("POST /v1/connectors/github/setup", f.githubSetup)
	f.handle("GET /v1/connectors/github/repos", f.githubRepos)
	f.handle("GET /v1/public/azure-template/{token}", f.publicAzureTemplate)
	f.handle("GET /v1/public/azure-template/{token}/ui", f.publicAzureTemplateUI)
	f.handle("POST /v1/public/azure-setup/{token}", f.publicAzureCallback)
}

type fakeKind struct {
	Kind      string           `json:"kind"`
	Title     string           `json:"title"`
	Method    string           `json:"method"`
	HasToken  bool             `json:"has_token"`
	HasNarrow bool             `json:"has_narrow,omitempty"`
	Inputs    []map[string]any `json:"inputs"`
	Scopes    []FakeScope      `json:"scopes"`
	Warning   string           `json:"warning,omitempty"`
	Steps     []string         `json:"steps"`
}

func (f *Fake) listConnectorKinds(w http.ResponseWriter, r *http.Request) *apiError {
	var out []fakeKind
	for _, k := range cn.Built() {
		d := cn.Lookup(k)
		fk := fakeKind{Kind: string(k), Title: d.Title, Method: string(d.Method), HasToken: d.HasParent, HasNarrow: d.HasNarrow(), Warning: d.Warning, Steps: d.Steps}
		for _, in := range d.Inputs {
			m := map[string]any{"name": in.Name, "label": in.Label, "required": in.Required, "kind": in.Kind}
			if in.Scope != "" {
				m["scope"] = in.Scope
			}
			if in.Default != "" {
				m["default"] = in.Default
			}
			if in.Auto {
				m["auto"] = true
			}
			fk.Inputs = append(fk.Inputs, m)
		}
		for _, sc := range d.Scopes {
			fk.Scopes = append(fk.Scopes, FakeScope{Name: sc.Name, Description: sc.Description})
		}
		out = append(out, fk)
	}
	writeJSON(w, http.StatusOK, map[string]any{"kinds": out})
	return nil
}

func (f *Fake) connectorView(c *FakeConnector) FakeConnector {
	v := *c
	if d := cn.Lookup(cn.Kind(c.Kind)); d != nil {
		v.HasNarrow = d.HasNarrow()
	}
	v.LiveGrants = 0
	for _, g := range f.cstate().grants {
		if g.ConnectorID == c.ID && g.EndedAt == nil {
			v.LiveGrants++
		}
	}
	if v.Projects == nil {
		v.Projects = []string{}
	}
	v.Standing = []FakeStanding{}
	for _, st := range c.Standing {
		// A destroyed project's standing grant is left out, as the api
		// leaves it out (I-1884).
		if p := f.projects[st.ProjectID]; p != nil && p.destroyed {
			continue
		}
		st.Paused = !f.allowedFor(c, st.ProjectID)
		v.Standing = append(v.Standing, st)
	}
	if d := cn.Lookup(cn.Kind(c.Kind)); d != nil {
		v.HasEnv = len(d.Env) > 0
		if c.Status == cn.StatusBroken {
			switch {
			case c.StatusReason == reasonSigninNeeded:
				v.Next = d.Title + " needs you to sign in again. Open " + cn.SettingsURL + "/" + c.Name + " and select Sign in to GitHub."
			case c.StatusReason == "setup":
				v.Next = "Not set up yet. Make the setup in " + d.Title + " from " + cn.SettingsURL + "/" + c.Name + ", add what it gives you there (or with --input), and check again."
			case d.Method == cn.MethodFederate:
				v.Next = d.Title + " refused its roles. Check them at " + cn.SettingsURL + "/" + c.Name + ", then check again."
			case d.HasParent:
				v.Next = d.Title + " refused its token. Replace it at " + cn.SettingsURL + "/" + c.Name + ", or check again."
			}
		}
	}
	if v.Tools == nil {
		v.Tools = []string{}
	}
	return v
}

func (f *Fake) listConnectors(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	out := []FakeConnector{}
	for _, c := range f.cstate().byUser[u.ID] {
		out = append(out, f.connectorView(c))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) checkName(u *userRec, kind cn.Kind, name string) *apiError {
	if !cn.ValidName(name) {
		return invalid("A name is 2 to 32 lower-case letters, digits and dashes, starting with a letter.")
	}
	if cn.Reserved(name) {
		return errf("connector_name_reserved", "%s is a name repose uses. Choose another.", name)
	}
	var taken []string
	for _, c := range f.cstate().byUser[u.ID] {
		taken = append(taken, c.Name)
	}
	for _, t := range taken {
		if t == name {
			sug := cn.SuggestFrom(name, taken)
			return errf("connector_exists", "You already have a connector named %s. Choose another, like %s.", name, sug).withDetail(map[string]any{"suggest": sug})
		}
	}
	return nil
}

func scopesFor(d *cn.Definition, id string, inputs map[string]string) []FakeScope {
	var out []FakeScope
	for _, sc := range d.Scopes {
		s := FakeScope{Name: sc.Name, Description: sc.Description, Ready: d.ScopeUsable(sc.Name, inputs)}
		if d.Method == cn.MethodFederate {
			s.Sub = cn.FederationSub(id, sc.Name)
		}
		out = append(out, s)
	}
	return out
}

func (f *Fake) createConnector(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	var body struct {
		Kind     string            `json:"kind"`
		Name     string            `json:"name"`
		Inputs   map[string]string `json:"inputs"`
		Token    string            `json:"token"`
		AutoRead bool              `json:"auto_read"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	d := cn.Lookup(cn.Kind(body.Kind))
	if d == nil {
		return invalid("Repose cannot connect %s yet.", body.Kind)
	}
	if d.SetupOnly {
		return invalid("Connect %s from its page under Connectors.", d.Title)
	}
	if body.AutoRead && !d.HasNarrow() {
		return invalid("%s does not support narrow scopes.", d.Title)
	}
	if body.Name == "" {
		body.Name = body.Kind
	}
	if e := f.checkName(u, d.Kind, body.Name); e != nil {
		return e
	}
	inputs, err := d.Normalize(body.Inputs)
	if err != nil {
		return invalid("%s", err.Error())
	}
	if d.HasParent && strings.TrimSpace(body.Token) == "" {
		return invalid("Paste the token.")
	}
	if d.HasParent && strings.HasPrefix(body.Token, "bad") {
		return errf("connector_check_failed", "%s refused the token. Check that it is valid and has the permissions the steps name.", d.Title).withDetail(map[string]any{"reason": "upstream_auth_failed", "status": 401})
	}
	if e := lesserToken(d, inputs, body.Token); e != nil {
		return e
	}
	now := time.Now().UTC()
	c := &FakeConnector{ID: f.nextUUID(), Name: body.Name, Kind: body.Kind, Title: d.Title, Method: string(d.Method), Inputs: inputs, HasToken: d.HasParent,
		Status: cn.StatusOK, StatusAt: now, CheckedAt: &now, UpstreamMCP: d.UpstreamMCP(inputs), AutoRead: body.AutoRead, CreatedAt: now, owner: u.ID}
	if d.MCPPath != "" && strings.Contains(inputs["url"], "nomcp") {
		// As the api: the REST check passed, the MCP server did not answer.
		c.MCPOff = true
	} else if d.MCPPath != "" || d.MCPURL != "" {
		c.Tools = []string{"deploy", "list_applications"}
	}
	c.Scopes = scopesFor(d, c.ID, inputs)
	if d.Method == cn.MethodFederate {
		// In setup until the roles trust this connector's id.
		c.Status, c.StatusReason = cn.StatusBroken, "setup"
	}
	c.EnvDefault = true
	for _, o := range f.cstate().byUser[u.ID] {
		if o.Kind == c.Kind && o.EnvDefault {
			c.EnvDefault = false
		}
	}
	f.cstate().byUser[u.ID] = append(f.cstate().byUser[u.ID], c)
	writeJSON(w, http.StatusCreated, f.connectorView(c))
	return nil
}

func (f *Fake) ownConnector(r *http.Request) (*userRec, *FakeConnector, *apiError) {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return nil, nil, e
	}
	c := f.connectorByName(u.ID, r.PathValue("name"))
	if c == nil {
		return nil, nil, errf("not_found", "No connector by that name.")
	}
	return u, c, nil
}

func (f *Fake) getConnector(w http.ResponseWriter, r *http.Request) *apiError {
	_, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, f.connectorView(c))
	return nil
}

func (f *Fake) patchConnector(w http.ResponseWriter, r *http.Request) *apiError {
	u, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	var body struct {
		Name       *string           `json:"name"`
		EnvDefault *bool             `json:"env_default"`
		Inputs     map[string]string `json:"inputs"`
		Token      *string           `json:"token"`
		AutoExtend *bool             `json:"auto_extend"`
		AutoRead   *bool             `json:"auto_read"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	d := cn.Lookup(cn.Kind(c.Kind))
	if body.AutoRead != nil && *body.AutoRead && !d.HasNarrow() {
		return invalid("%s does not support narrow scopes.", d.Title)
	}
	if body.Token != nil {
		if !d.HasParent {
			return invalid("%s connectors have no token.", d.Title)
		}
		if strings.TrimSpace(*body.Token) == "" {
			return invalid("Paste the token.")
		}
		if strings.HasPrefix(*body.Token, "bad") {
			return errf("connector_check_failed", "%s refused the token. Check that it is valid and has the permissions the steps name.", d.Title).withDetail(map[string]any{"reason": "upstream_auth_failed", "status": 401})
		}
		if e := lesserToken(d, c.Inputs, *body.Token); e != nil {
			return e
		}
	}
	if body.Inputs != nil && d.SetupOnly {
		return invalid("%s sets this connector's details itself. Install the app again to change them.", d.Title)
	}
	if body.Inputs != nil {
		merged := map[string]string{}
		for k, v := range c.Inputs {
			merged[k] = v
		}
		for k, v := range body.Inputs {
			merged[k] = v
		}
		in, err := d.Normalize(merged)
		if err != nil {
			return invalid("%s", err.Error())
		}
		for _, k := range d.ParentInputs {
			if in[k] != c.Inputs[k] && body.Token == nil {
				return invalid("Paste the token again with the new details.")
			}
		}
		if d.Method == cn.MethodFederate && !f.cstate().checkOK[c.ID] {
			// As the api: the new values are kept, not working yet.
			c.Inputs, c.Scopes, c.UpstreamMCP = in, scopesFor(d, c.ID, in), d.UpstreamMCP(in)
			if c.StatusReason != "setup" {
				c.Status, c.StatusReason = cn.StatusBroken, "check_failed"
			}
			return errf("connector_check_failed", "%s", federatedRefusal(d.Kind)).withDetail(map[string]any{"scope": "viewer"})
		}
		c.Inputs, c.Scopes, c.UpstreamMCP = in, scopesFor(d, c.ID, in), d.UpstreamMCP(in)
	}
	if body.Name != nil && *body.Name != c.Name {
		if e := f.checkName(u, d.Kind, *body.Name); e != nil {
			return e
		}
		for _, g := range f.cstate().grants {
			if g.ConnectorID == c.ID {
				g.Connector = *body.Name
			}
		}
		c.Name = *body.Name
	}
	if body.EnvDefault != nil {
		if *body.EnvDefault {
			for _, o := range f.cstate().byUser[u.ID] {
				if o.Kind == c.Kind {
					o.EnvDefault = false
				}
			}
		}
		c.EnvDefault = *body.EnvDefault
		if !c.EnvDefault {
			for _, o := range f.cstate().byUser[u.ID] {
				if o != c && o.Kind == c.Kind {
					o.EnvDefault = true
					break
				}
			}
		}
	}
	if body.AutoExtend != nil {
		c.AutoExtend = *body.AutoExtend
	}
	if body.AutoRead != nil {
		c.AutoRead = *body.AutoRead
	}
	if body.Token != nil || body.Inputs != nil {
		now := time.Now().UTC()
		c.Status, c.StatusReason, c.StatusAt, c.CheckedAt = cn.StatusOK, "", now, &now
	}
	writeJSON(w, http.StatusOK, f.connectorView(c))
	return nil
}

func (f *Fake) endGrants(match func(*FakeGrant) bool, reason string) {
	now := time.Now().UTC()
	for _, g := range f.cstate().grants {
		if g.EndedAt == nil && match(g) {
			g.EndedAt, g.EndReason, g.State = &now, reason, "ended"
		}
	}
}

func (f *Fake) deleteConnector(w http.ResponseWriter, r *http.Request) *apiError {
	u, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	f.endGrants(func(g *FakeGrant) bool { return g.ConnectorID == c.ID }, cn.EndDisconnected)
	if left := f.cstate().tokensLive[c.ID]; len(left) > 0 && r.URL.Query().Get("anyway") != "1" {
		d := cn.Lookup(cn.Kind(c.Kind))
		word := "tokens"
		if len(left) == 1 {
			word = "token"
		}
		return errf("connector_tokens_live", "Its grants have ended, but %d %s it made at %s could not be revoked: %s. Replace its token and disconnect again, or disconnect anyway and delete those tokens in %s.", len(left), word, d.Title, strings.Join(left, ", "), d.Title).withDetail(map[string]any{"tokens": left})
	}
	f.closeGrantQuestions(c.ID, func(string) bool { return true })
	list := f.cstate().byUser[u.ID]
	for i, x := range list {
		if x == c {
			f.cstate().byUser[u.ID] = append(list[:i], list[i+1:]...)
			break
		}
	}
	// The last GitHub connector gone takes app mode to none, never to
	// login: a side effect never turns the broad login on (I-1872).
	if c.Kind == string(cn.KindGitHub) && u.GhMode == ghModeApp {
		last := true
		for _, o := range f.cstate().byUser[u.ID] {
			if o.Kind == string(cn.KindGitHub) {
				last = false
			}
		}
		if last {
			u.GhMode = ghModeNone
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (f *Fake) checkConnector(w http.ResponseWriter, r *http.Request) *apiError {
	_, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	d := cn.Lookup(cn.Kind(c.Kind))
	now := time.Now().UTC()
	c.CheckedAt = &now
	if d.Kind == cn.KindGCP {
		// As the api: a provider another connector uses never checks.
		for _, o := range f.cstate().byUser[c.owner] {
			if o != c && o.Kind == string(cn.KindGCP) && o.Inputs["audience"] == c.Inputs["audience"] {
				return errf("connector_check_failed", "Another connector uses that provider. Each Google Cloud connector needs a provider of its own in the pool.").withDetail(map[string]any{"reason": "provider_shared"})
			}
		}
	}
	if d.Method == cn.MethodFederate && !f.cstate().checkOK[c.ID] {
		if c.StatusReason != "setup" {
			c.Status, c.StatusReason = cn.StatusBroken, "check_failed"
		}
		return errf("connector_check_failed", "%s", federatedRefusal(d.Kind)).withDetail(map[string]any{"scope": "viewer"})
	}
	if c.Status == cn.StatusBroken && c.StatusReason == reasonSigninNeeded {
		return errf("connector_check_failed", "GitHub needs you to sign in again.").withDetail(map[string]any{"reason": reasonSigninNeeded})
	}
	if c.Status == cn.StatusBroken && c.StatusReason == "auth_failed" && d.HasParent {
		return errf("connector_check_failed", "%s refused the token. Check that it is valid and has the permissions the steps name.", d.Title).withDetail(map[string]any{"reason": "upstream_auth_failed", "status": 401})
	}
	c.Status, c.StatusReason, c.StatusAt = cn.StatusOK, "", now
	writeJSON(w, http.StatusOK, f.connectorView(c))
	return nil
}

func (f *Fake) putConnectorProjects(w http.ResponseWriter, r *http.Request) *apiError {
	u, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	var body struct {
		Projects []string `json:"projects"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	for _, p := range body.Projects {
		if _, e := f.project(u, p); e != nil {
			return invalid("One of those projects is not yours.")
		}
	}
	sort.Strings(body.Projects)
	c.Projects = body.Projects
	if len(body.Projects) > 0 {
		keep := map[string]bool{}
		for _, p := range body.Projects {
			keep[p] = true
		}
		f.closeGrantQuestions(c.ID, func(projectID string) bool { return !keep[projectID] })
		f.endGrants(func(g *FakeGrant) bool { return g.ConnectorID == c.ID && !keep[g.ProjectID] }, cn.EndRevoked)
	}
	writeJSON(w, http.StatusOK, f.connectorView(c))
	return nil
}

func (f *Fake) allowedFor(c *FakeConnector, projectID string) bool {
	if len(c.Projects) == 0 {
		return true
	}
	for _, p := range c.Projects {
		if p == projectID {
			return true
		}
	}
	return false
}

func (f *Fake) putConnectorStanding(w http.ResponseWriter, r *http.Request) *apiError {
	u, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	var body struct {
		Standing []FakeStanding `json:"standing"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if len(body.Standing) > 0 {
		if e := f.ghModeOff(c); e != nil {
			return e
		}
	}
	d := cn.Lookup(cn.Kind(c.Kind))
	for i := range body.Standing {
		s := &body.Standing[i]
		if !d.ScopeUsable(s.Scope, c.Inputs) {
			return invalid("This connector has no %s scope set up.", s.Scope)
		}
		if s.MaxDurationS == 0 {
			s.MaxDurationS = 8 * 3600
		}
		if s.MaxDurationS < 60 || s.MaxDurationS > cn.MaxGrantSeconds {
			return invalid("A standing grant lasts between a minute and 24 hours.")
		}
		if _, e := f.project(u, s.ProjectID); e != nil || !f.allowedFor(c, s.ProjectID) {
			return invalid("That project may not use this connector.")
		}
	}
	c.Standing = body.Standing
	writeJSON(w, http.StatusOK, f.connectorView(c))
	return nil
}

func (f *Fake) grantsWhere(match func(*FakeGrant) bool) []FakeGrant {
	out := []FakeGrant{}
	var ended []FakeGrant
	for _, g := range f.cstate().grants {
		if !match(g) {
			continue
		}
		if g.EndedAt == nil && !g.ExpiresAt.After(time.Now()) {
			now := time.Now().UTC()
			g.EndedAt, g.EndReason, g.State = &now, cn.EndExpired, "ended"
		}
		if g.EndedAt != nil {
			ended = append(ended, *g)
		} else {
			out = append(out, *g)
		}
	}
	for i := len(ended) - 1; i >= 0; i-- {
		out = append(out, ended[i])
	}
	return out
}

func (f *Fake) listConnectorGrants(w http.ResponseWriter, r *http.Request) *apiError {
	_, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, f.grantsWhere(func(g *FakeGrant) bool { return g.ConnectorID == c.ID }))
	return nil
}

func (f *Fake) getConnectorSetup(w http.ResponseWriter, r *http.Request) *apiError {
	_, c, e := f.ownConnector(r)
	if e != nil {
		return e
	}
	d := cn.Lookup(cn.Kind(c.Kind))
	if d.Method != cn.MethodFederate {
		return invalid("Only a federated connector has a setup to make at the provider.")
	}
	aud := c.Inputs["audience"]
	if d.Kind != cn.KindAWS {
		writeJSON(w, http.StatusOK, f.federatedSetup(r, c, d))
		return nil
	}
	scopes, tpl := cn.AWSSetup("https://id.repose.run", aud, c.ID, c.Name)
	region := c.Inputs["region"]
	if region == "" {
		region = "us-east-1"
	}
	// The api's own setup code, so the dashboard shows what it would.
	writeJSON(w, http.StatusOK, map[string]any{"issuer": "https://id.repose.run", "audience": aud, "scopes": scopes, "template": tpl, "console_url": cn.AWSConsoleURL(region)})
	return nil
}

func (f *Fake) listProjectGrants(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	p, e := f.project(u, r.PathValue("id"))
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, f.grantsWhere(func(g *FakeGrant) bool { return g.ProjectID == p.ID }))
	return nil
}

func (f *Fake) createProjectGrant(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	p, e := f.project(u, r.PathValue("id"))
	if e != nil {
		return e
	}
	var body struct {
		Connector string `json:"connector"`
		Scope     string `json:"scope"`
		DurationS int    `json:"duration_s"`
		Via       string `json:"via"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	c := f.connectorByName(u.ID, body.Connector)
	if c == nil {
		return errf("not_found", "No connector by that name.")
	}
	d := cn.Lookup(cn.Kind(c.Kind))
	if body.Scope == "" {
		for _, sc := range d.Scopes {
			if d.ScopeUsable(sc.Name, c.Inputs) {
				body.Scope = sc.Name
				break
			}
		}
	}
	if !d.ScopeUsable(body.Scope, c.Inputs) {
		return invalid("The %s connector has no %s scope set up.", c.Name, body.Scope)
	}
	if body.DurationS == 0 {
		body.DurationS = cn.DefaultGrantSeconds
	}
	if body.DurationS < 60 || body.DurationS > cn.MaxGrantSeconds {
		return invalid("A grant lasts between a minute and 24 hours.")
	}
	if e := f.ghModeOff(c); e != nil {
		return e
	}
	// As the api: a GitHub grant reaches the project's own repository, and
	// one the connector does not reach is refused (DECISIONS I-1882).
	if c.Kind == string(cn.KindGitHub) {
		var refs []cn.RepoRef
		for _, r := range c.Repositories {
			refs = append(refs, cn.RepoRef{Name: r.Name, Push: r.Push})
		}
		if repo, reached, _ := cn.GitHubReach(p.RemoteURL, body.Scope, refs); repo != "" && !reached {
			if _, any, _ := cn.GitHubReach(p.RemoteURL, "viewer", refs); any && body.Scope == "editor" {
				return errf("invalid", "You cannot push to %s, so an editor grant would reach nothing. Grant viewer.", repo)
			}
			return errf("invalid", "The %s connector does not reach %s. Add it to the app's repositories on GitHub.", c.Name, repo)
		}
	}
	if c.Status == cn.StatusBroken {
		return errf("connector_broken", "The %s connector's token stopped working. Replace it first.", c.Name)
	}
	if p.State != "running" {
		return errf("not_running", "The machine is not running. Start it, then grant.")
	}
	if !f.allowedFor(c, p.ID) {
		return errf("connector_not_allowed", "This project may not use the %s connector.", c.Name)
	}
	f.endGrants(func(g *FakeGrant) bool { return g.ConnectorID == c.ID && g.ProjectID == p.ID }, cn.EndRevoked)
	via := "dashboard"
	if body.Via == "cli" {
		via = "cli"
	}
	now := time.Now().UTC()
	g := &FakeGrant{ID: f.nextUUID(), Connector: c.Name, ConnectorID: c.ID, Kind: c.Kind, ProjectID: p.ID, Project: p.Name, GuestID: p.ID, Scope: body.Scope,
		State: cn.GrantLive, StartsAt: now, ExpiresAt: now.Add(time.Duration(body.DurationS) * time.Second), GrantedVia: via}
	f.cstate().grants = append(f.cstate().grants, g)
	writeJSON(w, http.StatusCreated, *g)
	return nil
}

func (f *Fake) deleteProjectGrant(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	p, e := f.project(u, r.PathValue("id"))
	if e != nil {
		return e
	}
	gid := r.PathValue("grant_id")
	for _, g := range f.cstate().grants {
		if g.ID == gid && g.ProjectID == p.ID && g.EndedAt == nil {
			f.endGrants(func(x *FakeGrant) bool { return x == g }, cn.EndRevoked)
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
	}
	return notFound("grant")
}

// GrantConnector gives a live grant as a standing grant would, for a test
// that wants one without the dashboard.
func (f *Fake) GrantConnector(userID, projectID, name, scope, via string, d time.Duration) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.connectorByName(userID, name)
	if c == nil {
		return ""
	}
	var pname string
	if p := f.projects[projectID]; p != nil {
		pname = p.Name
	}
	now := time.Now().UTC()
	g := &FakeGrant{ID: f.nextUUID(), Connector: c.Name, ConnectorID: c.ID, Kind: c.Kind, ProjectID: projectID, Project: pname, GuestID: projectID, Scope: scope,
		State: cn.GrantLive, StartsAt: now, ExpiresAt: now.Add(d), GrantedVia: via}
	f.cstate().grants = append(f.cstate().grants, g)
	return g.ID
}

func (f *Fake) listProjectConnectors(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if e := f.connectorsGate(u); e != nil {
		return e
	}
	p, e := f.project(u, r.PathValue("id"))
	if e != nil {
		return e
	}
	out := []map[string]any{}
	for _, c := range f.cstate().byUser[u.ID] {
		if !f.allowedFor(c, p.ID) {
			continue
		}
		d := cn.Lookup(cn.Kind(c.Kind))
		row := map[string]any{"name": c.Name, "kind": c.Kind, "title": d.Title, "state": cn.StateOK, "grant": cn.GrantNone}
		var scopes []string
		for _, sc := range d.Scopes {
			if d.ScopeUsable(sc.Name, c.Inputs) {
				scopes = append(scopes, sc.Name)
			}
		}
		row["scopes"] = scopes
		if c.Status == cn.StatusBroken {
			row["state"] = cn.StateBroken
		}
		if d.Relayed && f.cstate().notHere[p.ID] {
			row["state"] = cn.StateNotOnThisHost
		}
		for _, g := range f.cstate().grants {
			if g.ConnectorID == c.ID && g.ProjectID == p.ID && g.EndedAt == nil && g.ExpiresAt.After(time.Now()) && row["state"] == cn.StateOK && p.State == "running" {
				row["grant"], row["scope"], row["expires_at"] = cn.GrantLive, g.Scope, g.ExpiresAt
			}
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// closeGrantQuestions closes the open grant questions for connector id of
// the projects match picks as no_connector, as the api does at a
// disconnect or when a project is left off the connector's list.
func (f *Fake) closeGrantQuestions(connectorID string, match func(projectID string) bool) {
	now := f.now()
	for _, q := range f.questions {
		if q.Grant != nil && q.Grant.ConnectorID == connectorID && q.State == "pending" && match(q.ProjectID) {
			q.State, q.AnsweredAt = "no_connector", &now
		}
	}
}

// FakeRepo is one repository of a GitHub connector.
type FakeRepo struct {
	Name    string `json:"name"`
	Push    bool   `json:"push"`
	Private bool   `json:"private,omitempty"`
}

func (f *Fake) githubRepos(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(q.Get("per_page"))
	if perPage <= 0 {
		perPage = 50
	}
	if perPage > 100 {
		perPage = 100
	}
	needle := strings.ToLower(strings.TrimSpace(q.Get("q")))
	refreshVal := strings.ToLower(strings.TrimSpace(q.Get("refresh")))
	refresh := refreshVal == "1" || refreshVal == "true"

	type repoItem struct {
		Name      string `json:"name"`
		Owner     string `json:"owner"`
		Repo      string `json:"repo"`
		Private   bool   `json:"private"`
		Push      bool   `json:"push"`
		Connector string `json:"connector"`
	}

	if f.cstate().disabled[u.ID] {
		writeJSON(w, http.StatusOK, map[string]any{
			"connected":    false,
			"automatic":    !u.GhAutomaticOff,
			"mode":         u.GhMode,
			"accounts":     []string{},
			"repositories": []repoItem{},
			"total":        0,
			"page":         page,
			"per_page":     perPage,
			"has_more":     false,
		})
		return nil
	}

	var conns []*FakeConnector
	for _, c := range f.cstate().byUser[u.ID] {
		if c.Kind == string(cn.KindGitHub) {
			conns = append(conns, c)
		}
	}
	if len(conns) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"connected":    false,
			"automatic":    !u.GhAutomaticOff,
			"mode":         u.GhMode,
			"accounts":     []string{},
			"repositories": []repoItem{},
			"total":        0,
			"page":         page,
			"per_page":     perPage,
			"has_more":     false,
		})
		return nil
	}

	accounts := []string{}
	seenAcct := map[string]bool{}
	byKey := map[string]repoItem{}
	active := 0
	for _, c := range conns {
		if c.Status == cn.StatusBroken {
			continue
		}
		active++
		if acct := c.Inputs["account"]; acct != "" && !seenAcct[strings.ToLower(acct)] {
			seenAcct[strings.ToLower(acct)] = true
			accounts = append(accounts, acct)
		}
		for _, rp := range c.Repositories {
			owner, repo, _ := strings.Cut(rp.Name, "/")
			key := strings.ToLower(rp.Name)
			byKey[key] = repoItem{
				Name:      rp.Name,
				Owner:     owner,
				Repo:      repo,
				Private:   rp.Private,
				Push:      rp.Push,
				Connector: c.Name,
			}
		}
	}

	filtered := make([]repoItem, 0, len(byKey))
	for _, item := range byKey {
		if needle != "" && !strings.Contains(strings.ToLower(item.Name), needle) {
			continue
		}
		filtered = append(filtered, item)
	}
	sort.Slice(filtered, func(i, j int) bool {
		return strings.ToLower(filtered[i].Name) < strings.ToLower(filtered[j].Name)
	})
	total := len(filtered)
	start := total
	if page-1 <= total/perPage {
		start = (page - 1) * perPage
	}
	if start > total {
		start = total
	}
	end := min(start+perPage, total)
	slice := make([]repoItem, end-start)
	copy(slice, filtered[start:end])

	res := map[string]any{
		"connected":    true,
		"automatic":    !u.GhAutomaticOff,
		"mode":         u.GhMode,
		"accounts":     accounts,
		"repositories": slice,
		"total":        total,
		"page":         page,
		"per_page":     perPage,
		"has_more":     end < total,
	}
	if active == 0 {
		res["broken"] = true
	} else if refresh {
		res["refreshed"] = true
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// lesserToken mirrors the proxy's permission check: a token starting
// "lesser" holds none of the permissions a check needs (I-1878).
func lesserToken(d *cn.Definition, inputs map[string]string, token string) *apiError {
	if !strings.HasPrefix(token, "lesser") {
		return nil
	}
	for _, c := range d.Checks {
		if need := d.CheckNeed(c, inputs); len(need) > 0 {
			return errf("connector_check_failed", "%s accepted the token, but it lacks %s. Make the token on a service account with the Admin role.", d.Title, need[0]).withDetail(map[string]any{"reason": "missing_permission", "status": 200})
		}
	}
	return nil
}
