package connectors

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
)

// Azure (proposal §11.6, DECISIONS I-1854, I-2338): per scope, a federated
// credential on that scope's identity names repose's issuer, the scope's
// `sub` and api://AzureADTokenExchange. Entra matches the subject exactly
// (case-sensitive since September 2024), so a viewer token is refused by
// the editor identity (AADSTS700213).
//
// The api exchanges the federation token at Entra server-side for a
// short-lived ARM access token and asks the connector proxy to seal it (plus
// any narrow scope) into a child bound to the guest. The machine never holds
// an Entra token or federation token, and revoking the grant cuts off access
// immediately.

// azureRefreshBefore is how long before an Azure sealed child's exp the tick
// exchanges a fresh Entra token and seals a replacement child.
const azureRefreshBefore = 25 * time.Minute

// EntraToken is the short-lived ARM access token returned by Entra.
type EntraToken struct {
	AccessToken string
	ExpiresAt   time.Time
}

// Entra exchanges a federation token for an ARM access token: the client
// credentials grant with the token as client_assertion. It needs no Azure
// secret.
type Entra interface {
	Exchange(ctx context.Context, tenantID, clientID, assertion string) (EntraToken, error)
}

// EntraScoped exchanges a federation token for an access token targeting a
// specific Azure resource scope (e.g. https://storage.azure.com/.default,
// DECISIONS I-2344). Implemented by HTTPEntra.
type EntraScoped interface {
	ExchangeScope(ctx context.Context, tenantID, clientID, assertion, scope string) (EntraToken, error)
}

// EntraError is Entra's refusal: its error and the AADSTS code.
type EntraError struct {
	Status int
	Code   string // invalid_client, ...
	AADSTS string // AADSTS700213, ...
}

func (e *EntraError) Error() string { return fmt.Sprintf("entra %d %s %s", e.Status, e.Code, e.AADSTS) }

// HTTPEntra calls https://login.microsoftonline.com/{tenant}/oauth2/v2.0/token.
type HTTPEntra struct {
	Authority string // https://login.microsoftonline.com
	Client    *http.Client
	Now       func() time.Time
}

// Exchange implements Entra for Azure Resource Manager.
func (h *HTTPEntra) Exchange(ctx context.Context, tenantID, clientID, assertion string) (EntraToken, error) {
	return h.ExchangeScope(ctx, tenantID, clientID, assertion, "https://management.azure.com/.default")
}

// ExchangeScope implements EntraScoped for any Entra v2.0 resource scope.
func (h *HTTPEntra) ExchangeScope(ctx context.Context, tenantID, clientID, assertion, scope string) (EntraToken, error) {
	if scope == "" {
		scope = "https://management.azure.com/.default"
	}
	auth := h.Authority
	if auth == "" {
		auth = "https://login.microsoftonline.com"
	}
	hc := h.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	nowFn := h.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	form := url.Values{"client_id": {clientID}, "scope": {scope}, "grant_type": {"client_credentials"},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(auth, "/")+"/"+url.PathEscape(tenantID)+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	if err != nil {
		return EntraToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return EntraToken{}, fmt.Errorf("entra unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		var okResp struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
		}
		if err := json.Unmarshal(b, &okResp); err != nil || okResp.AccessToken == "" {
			return EntraToken{}, fmt.Errorf("entra returned malformed token response")
		}
		secs := okResp.ExpiresIn
		if secs <= 0 {
			secs = 3600
		}
		if secs > cn.ChildLifeSeconds {
			secs = cn.ChildLifeSeconds
		}
		return EntraToken{
			AccessToken: okResp.AccessToken,
			ExpiresAt:   nowFn().Add(time.Duration(secs) * time.Second),
		}, nil
	}
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(b, &e)
	code := e.Description
	if i := strings.Index(code, ":"); i > 0 && strings.HasPrefix(code, "AADSTS") {
		code = code[:i]
	} else {
		code = ""
	}
	return EntraToken{}, &EntraError{Status: resp.StatusCode, Code: e.Error, AADSTS: code}
}

// makeAzureCredential exchanges g's federation token at Microsoft Entra for a
// short-lived ARM access token and seals it (plus any narrow scope) into a
// child on the connector proxy (DECISIONS I-2338). On permanent Entra refusal,
// the connector is marked broken; transient errors leave the grant pending
// for the tick.
func (s *Service) makeAzureCredential(ctx context.Context, g *grant) {
	if s.Proxy == nil {
		s.setPending(ctx, g, cn.ErrProxyUnreachable)
		return
	}
	if s.Entra == nil || s.Issuer == nil {
		s.setPending(ctx, g, "issuer_unavailable")
		return
	}
	def := cn.Lookup(cn.KindAzure)
	base, narrowScope := g.Scope, ""
	needs, canon, narrow := def.Narrow(g.Scope)
	if narrow {
		base = def.NarrowBase(needs)
		narrowScope = canon
	}
	tenantID := g.Inputs["tenant_id"]
	clientID := g.Inputs[base+"_client_id"]
	if tenantID == "" || clientID == "" {
		s.setPending(ctx, g, "identity_missing")
		return
	}
	r := &row{ID: g.ConnectorID, Kind: cn.KindAzure, Inputs: g.Inputs}
	assertion := s.federationTokenFor(ctx, r, g, base)
	if assertion == "" {
		s.setPending(ctx, g, "issuer_unavailable")
		return
	}
	tok, err := s.Entra.Exchange(ctx, tenantID, clientID, assertion)
	if err != nil {
		code := "unreachable"
		var ee *EntraError
		if errors.As(err, &ee) {
			code = ee.AADSTS
			if code == "" {
				code = ee.Code
			}
		}
		s.log().Warn("azure token not exchanged", "event", "connector_azure_exchange", "grant_id", g.ID.String(), "code", code)
		if entraRefused(err) {
			s.setPending(ctx, g, cn.ErrConnectorBroken)
			if err := s.markBroken(ctx, g.ConnectorID, "auth_failed"); err != nil {
				s.log().Warn("connector not marked broken", "event", "connector_broken", "connector_id", g.ConnectorID.String(), "err", err.Error())
			}
			return
		}
		s.setPending(ctx, g, "entra_unreachable")
		return
	}
	exp := min(g.ExpiresAt.Unix(), tok.ExpiresAt.Unix())

	// Exchange any required data-plane audiences in parallel (DECISIONS I-2344).
	// If Entra refuses a specific data-plane audience (for instance because the
	// service is not provisioned in the tenant), omit that audience without
	// failing the ARM grant and log only audience key + error code.
	var dpTokens map[string]string
	audiences := cn.AzureDataPlaneAudiencesForScope(narrowScope)
	if len(audiences) > 0 {
		if scoped, ok := s.Entra.(EntraScoped); ok {
			type dpResult struct {
				key string
				tok EntraToken
				err error
			}
			results := make([]dpResult, len(audiences))
			var wg sync.WaitGroup
			for i, aud := range audiences {
				wg.Add(1)
				go func(i int, aud cn.AzureAudienceSpec) {
					defer wg.Done()
					t, err := scoped.ExchangeScope(ctx, tenantID, clientID, assertion, aud.Scope)
					results[i] = dpResult{key: aud.Key, tok: t, err: err}
				}(i, aud)
			}
			wg.Wait()
			for _, res := range results {
				if res.err != nil {
					code := "unreachable"
					var ee *EntraError
					if errors.As(res.err, &ee) {
						code = ee.AADSTS
						if code == "" {
							code = ee.Code
						}
					}
					s.log().Warn("azure data-plane token omitted", "event", "connector_azure_dp_exchange", "grant_id", g.ID.String(), "audience", res.key, "code", code)
					continue
				}
				if dpTokens == nil {
					dpTokens = make(map[string]string, len(results))
				}
				dpTokens[res.key] = res.tok.AccessToken
				exp = min(exp, res.tok.ExpiresAt.Unix())
			}
		}
	}

	res, err := s.Proxy.Derive(ctx, cpc.DeriveRequest{
		Azure: &cn.AzureSpec{
			Token:    tok.AccessToken,
			Scope:    narrowScope,
			Tokens:   dpTokens,
			TenantID: tenantID,
		},
		Binding: s.binding(g),
		Exp:     exp,
	})
	if err != nil {
		s.credFailed(ctx, g, err)
		return
	}
	s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
}

// refreshAzureGrant exchanges a fresh Entra token for a live Azure grant
// after the connector's own check passed, recovering from a prematurely
// revoked or expired Entra access token.
func (s *Service) refreshAzureGrant(ctx context.Context, grantID uuid.UUID) {
	gs, err := s.liveGrants(ctx, "g.id = $1", grantID)
	if err != nil || len(gs) == 0 || gs[0].Kind != cn.KindAzure {
		return
	}
	s.makeAzureCredential(ctx, gs[0])
	if gs[0].Pending == nil {
		s.push(ctx, gs[0].ProjectID)
	}
}

// entraRefused reports whether err is Entra permanently refusing the identity
// or federated credential setup (missing app, mismatched subject/audience,
// invalid tenant, bad assertion), as opposed to transient 5xx/429/network
// failures.
func entraRefused(err error) bool {
	var ee *EntraError
	if !errors.As(err, &ee) {
		return false
	}
	if ee.Status == http.StatusTooManyRequests || ee.Status >= 500 {
		return false
	}
	switch ee.AADSTS {
	case "AADSTS700213", "AADSTS700212", "AADSTS700016", "AADSTS7000112",
		"AADSTS50027", "AADSTS90002", "AADSTS700027":
		return true
	}
	return ee.Code == "invalid_client" || ee.Code == "unauthorized_client"
}

// checkFederated runs the connect check of a federated kind other than
// AWS: a token exchange per usable scope at Entra, or one at Google's STS.
func (s *Service) checkFederated(ctx context.Context, id uuid.UUID, kind cn.Kind, inputs map[string]string) error {
	switch kind {
	case cn.KindAzure:
		return s.checkAzure(ctx, id, inputs)
	case cn.KindGCP:
		return s.checkGCP(ctx, id, inputs)
	}
	return nil
}

const (
	// azureTemplateTokenTTL bounds how long a public Deploy-to-Azure template
	// URL stays readable by portal.azure.com before the user needs to refresh
	// the connector setup page (DECISIONS I-2357).
	azureTemplateTokenTTL = 2 * time.Hour
	// azureCallbackTokenTTL bounds how long a single-use Cloud Shell callback
	// URL accepts identity IDs for an unconfigured Azure connector.
	azureCallbackTokenTTL = 15 * time.Minute
	// azureMaxActiveSetupTokens caps live tokens per (connector_id, purpose)
	// so repeated page loads never accumulate rows in connector_setup_tokens.
	azureMaxActiveSetupTokens = 3
	azurePurposeTemplate      = "azure_template"
	azurePurposeCallback      = "azure_callback"
)

// defaultAzurePropagationDelays bounds Entra FIC propagation retries during
// Cloud Shell callback verification (total 20s wait across 4 retries).
var defaultAzurePropagationDelays = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	6 * time.Second,
	8 * time.Second,
}

func (s *Service) apiBase() string {
	b := strings.TrimRight(strings.TrimSpace(s.APIBase), "/")
	if b == "" {
		return "https://api.repose.run"
	}
	return b
}

func (s *Service) checkAzure(ctx context.Context, id uuid.UUID, inputs map[string]string) error {
	if s.Entra == nil {
		return nil
	}
	if s.Issuer == nil {
		return refuse(http.StatusServiceUnavailable, "unavailable", "Repose's identity provider is not set up yet. Try again later.")
	}
	if strings.TrimSpace(inputs["tenant_id"]) == "" {
		return &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "Deploy the Azure template or run the setup command, then save your tenant and identity ids.", Detail: map[string]any{"reason": "no_tenant"}}
	}
	def := cn.Lookup(cn.KindAzure)
	for _, sc := range def.Scopes {
		in := def.ScopeInput(sc.Name, "id")
		if in == nil || inputs[in.Name] == "" {
			continue
		}
		tok, _, err := s.Issuer.Token(ctx, oidc.Claims{Sub: cn.FederationSub(id.String(), sc.Name), Aud: azureAudience(inputs)})
		if err != nil {
			return refuse(http.StatusServiceUnavailable, "unavailable", "Repose could not sign a token. Try again in a minute.")
		}
		if _, err := s.Entra.Exchange(ctx, inputs["tenant_id"], inputs[in.Name], tok); err != nil {
			e := &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "Azure refused the " + sc.Name + " identity. Check that it has the federated credential this connector's page shows for the " + sc.Name + " scope. A new one takes a few minutes to work.", Detail: map[string]any{"scope": sc.Name}}
			var ee *EntraError
			if errors.As(err, &ee) {
				e.Detail["azure_code"] = ee.AADSTS
				if entraRefused(err) {
					e.Detail["reason"] = cpc.CodeUpstreamAuth
				}
			} else {
				e.Message = "Azure did not answer. Try again in a minute."
			}
			return e
		}
	}
	return nil
}

func isAzurePropagationError(err error) bool {
	var ce *Error
	if !errors.As(err, &ce) {
		return false
	}
	code, _ := ce.Detail["azure_code"].(string)
	// Brand-new UAMIs and federated credentials can briefly return AADSTS700016
	// (directory replication lag) or AADSTS70021 / AADSTS700213 (FIC lag).
	return code == "AADSTS70021" || code == "AADSTS700213" || code == "AADSTS700016"
}

func (s *Service) checkAzureWithRetry(ctx context.Context, id uuid.UUID, inputs map[string]string) error {
	err := s.checkAzure(ctx, id, inputs)
	if err == nil || !isAzurePropagationError(err) {
		return err
	}
	delays := s.EntraRetryDelays
	if delays == nil {
		delays = defaultAzurePropagationDelays
	}
	for _, d := range delays {
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		err = s.checkAzure(ctx, id, inputs)
		if err == nil || !isAzurePropagationError(err) {
			return err
		}
	}
	return err
}

func azureAudience(inputs map[string]string) string {
	if a := inputs["audience"]; a != "" {
		return a
	}
	return cn.AzureAudience
}

func hashSetupToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

func (s *Service) mintSetupToken(ctx context.Context, connectorID uuid.UUID, purpose string, ttl time.Duration) (string, error) {
	if s.Pool == nil {
		return "", nil
	}
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		return "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(rawBytes[:])
	hash := hashSetupToken(raw)
	now := s.now()
	exp := now.Add(ttl)

	err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		// Prune expired/used tokens and keep at most azureMaxActiveSetupTokens-1
		// prior active rows per (connector_id, purpose) so repeated page refreshes
		// never accumulate unbounded rows while preserving an in-flight setup tab.
		if _, err := tx.Exec(ctx, `delete from connector_setup_tokens where connector_id = $1 and purpose = $2 and (expires_at <= $3 or used_at is not null)`, connectorID, purpose, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from connector_setup_tokens where token_hash in (
			select token_hash from connector_setup_tokens
			where connector_id = $1 and purpose = $2
			order by created_at desc
			offset $3
		)`, connectorID, purpose, azureMaxActiveSetupTokens-1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into connector_setup_tokens (token_hash, connector_id, purpose, expires_at, created_at) values ($1, $2, $3, $4, $5)`, hash, connectorID, purpose, exp, now)
		return err
	})
	if err != nil {
		return "", err
	}
	return raw, nil
}

// azureSetup adds each scope's identity and federated credential, the legacy
// App Registration az commands (for backwards compatibility), and the UAMI
// onboarding assets: Deploy-to-Azure ARM templates + Portal URLs, inspectable
// Cloud Shell script with single-use callback URL, and local CLI command
// (DECISIONS I-2357).
func (s *Service) azureSetup(ctx context.Context, r *row, out *Setup) {
	facts, cmds := cn.AzureSetup(out.Issuer, r.ID.String(), r.Name, r.Inputs)
	for i := range out.Scopes {
		f := facts[out.Scopes[i].Name]
		out.Scopes[i].ClientID, out.Scopes[i].Credential = f.ClientID, f.Credential
	}
	out.Commands, out.CommandsTitle, out.ConsoleURL = cmds, "Azure CLI", cn.AzureConsoleURL

	aud := azureAudience(r.Inputs)
	out.Template = cn.AzureARMTemplate(out.Issuer, aud, r.ID.String(), r.Name, "subscription", true)
	out.TemplateRG = cn.AzureARMTemplate(out.Issuer, aud, r.ID.String(), r.Name, "rg", true)
	out.CloudShellURL = cn.AzureCloudShellURL
	out.CLICommand = "repose connectors setup " + r.Name

	base := s.apiBase()
	if tmplTok, err := s.mintSetupToken(ctx, r.ID, azurePurposeTemplate, azureTemplateTokenTTL); err == nil && tmplTok != "" {
		subTmplURL := base + "/v1/public/azure-template/" + tmplTok
		subUIURL := subTmplURL + "/ui"
		out.DeployURL = cn.AzurePortalDeployURL(subTmplURL, subUIURL)
		out.DeployRGURL = cn.AzurePortalDeployURL(subTmplURL+"?scope=rg", subUIURL+"?scope=rg")
	} else if err != nil {
		s.log().Warn("azure template token not minted", "event", "connector_azure_setup_token", "connector_id", r.ID.String(), "err", err.Error())
	}

	callbackURL := ""
	if r.StatusReason != nil && *r.StatusReason == ReasonSetup {
		if cbTok, err := s.mintSetupToken(ctx, r.ID, azurePurposeCallback, azureCallbackTokenTTL); err == nil && cbTok != "" {
			callbackURL = base + "/v1/public/azure-setup/" + cbTok
			out.CallbackURL = callbackURL
		} else if err != nil {
			s.log().Warn("azure callback token not minted", "event", "connector_azure_setup_token", "connector_id", r.ID.String(), "err", err.Error())
		}
	}
	out.CloudShellScript = cn.AzureCloudShellScript(out.Issuer, aud, r.ID.String(), r.Name, callbackURL, true, "")
}

// AzureTemplateByToken resolves a public Deploy-to-Azure template token and
// returns either the compiled ARM JSON template or its createUiDefinition.json
// for scope ("subscription" or "rg"). Contains zero secrets (DECISIONS I-2357).
func (s *Service) AzureTemplateByToken(ctx context.Context, rawToken, scope string, ui bool) ([]byte, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || len(rawToken) > 128 {
		return nil, refuse(http.StatusNotFound, "not_found", "Setup link not found or expired.")
	}
	if scope != "rg" {
		scope = "subscription"
	}
	var id uuid.UUID
	var name string
	var ij []byte
	err := s.Pool.QueryRow(ctx, `select c.id, c.name, c.inputs
		from connector_setup_tokens t
		join connectors c on c.id = t.connector_id
		where t.token_hash = $1 and t.purpose = $2 and t.expires_at > $3 and c.kind = 'azure'`,
		hashSetupToken(rawToken), azurePurposeTemplate, s.now()).Scan(&id, &name, &ij)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, refuse(http.StatusNotFound, "not_found", "Setup link not found or expired.")
	}
	if err != nil {
		return nil, err
	}
	inputs := map[string]string{}
	_ = json.Unmarshal(ij, &inputs)
	if ui {
		return []byte(cn.AzureCreateUIDefinition(scope, name, true)), nil
	}
	iss := "https://id.repose.run"
	if s.Issuer != nil {
		iss = s.Issuer.URL
	}
	return []byte(cn.AzureARMTemplate(iss, azureAudience(inputs), id.String(), name, scope, true)), nil
}

// AzureCallbackInput is the JSON body POST /v1/public/azure-setup/{token}
// accepts from the Cloud Shell setup script (DECISIONS I-2357).
type AzureCallbackInput struct {
	TenantID       string `json:"tenant_id"`
	ViewerClientID string `json:"viewer_client_id"`
	EditorClientID string `json:"editor_client_id"`
}

// AzureCallbackResult is returned by POST /v1/public/azure-setup/{token}.
type AzureCallbackResult struct {
	Status  string `json:"status"` // "ok" | "propagating"
	Name    string `json:"name"`
	Message string `json:"message,omitempty"`
}

// CompleteAzureSetupCallback consumes a single-use Cloud Shell setup token for
// an unconfigured Azure connector, stores the non-secret tenant and UAMI client
// IDs, and verifies the federated credentials against Entra (retrying briefly
// on AADSTS70021 propagation lag; DECISIONS I-2357).
func (s *Service) CompleteAzureSetupCallback(ctx context.Context, rawToken string, in AzureCallbackInput) (*AzureCallbackResult, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || len(rawToken) > 128 {
		return nil, refuse(http.StatusNotFound, "not_found", "Setup token not found or expired.")
	}
	def := cn.Lookup(cn.KindAzure)
	if strings.TrimSpace(in.TenantID) == "" {
		return nil, refuse(http.StatusBadRequest, "invalid", "Tenant id (tenant_id) is required.")
	}
	if strings.TrimSpace(in.ViewerClientID) == "" && strings.TrimSpace(in.EditorClientID) == "" {
		return nil, refuse(http.StatusBadRequest, "invalid", "Provide at least one of viewer_client_id or editor_client_id.")
	}

	now := s.now()
	var (
		connectorID uuid.UUID
		userID      uuid.UUID
		name        string
		merged      map[string]string
	)
	err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		var statusReason *string
		var kind string
		var ij []byte
		err := tx.QueryRow(ctx, `select c.id, c.user_id, c.name, c.kind, c.inputs, c.status_reason
			from connector_setup_tokens t
			join connectors c on c.id = t.connector_id
			where t.token_hash = $1 and t.purpose = $2 and t.used_at is null and t.expires_at > $3
			for update of c, t`,
			hashSetupToken(rawToken), azurePurposeCallback, now).Scan(&connectorID, &userID, &name, &kind, &ij, &statusReason)
		if errors.Is(err, pgx.ErrNoRows) {
			return refuse(http.StatusNotFound, "not_found", "Setup token not found, expired, or already used.")
		}
		if err != nil {
			return err
		}
		if cn.Kind(kind) != cn.KindAzure {
			return refuse(http.StatusBadRequest, "invalid", "Setup token is not for an Azure connector.")
		}
		if statusReason == nil || *statusReason != ReasonSetup {
			return refuse(http.StatusConflict, "already_configured", "This Azure connector is already configured.")
		}
		cur := map[string]string{}
		_ = json.Unmarshal(ij, &cur)
		cur["tenant_id"] = in.TenantID
		if strings.TrimSpace(in.ViewerClientID) != "" {
			cur["viewer_client_id"] = in.ViewerClientID
		}
		if strings.TrimSpace(in.EditorClientID) != "" {
			cur["editor_client_id"] = in.EditorClientID
		}
		norm, err := def.Normalize(cur)
		if err != nil {
			var ie *cn.ErrInput
			if errors.As(err, &ie) {
				return &Error{Status: http.StatusBadRequest, Code: "invalid", Message: ie.Message, Detail: map[string]any{"input": ie.Input}}
			}
			return err
		}
		merged = norm
		nj, _ := json.Marshal(merged)
		if _, err := tx.Exec(ctx, `update connectors set inputs = $2, checked_at = $3 where id = $1`, connectorID, nj, now); err != nil {
			return err
		}
		// Invalidate every active callback token for this connector on first valid use.
		if _, err := tx.Exec(ctx, `update connector_setup_tokens set used_at = $2 where connector_id = $1 and purpose = $3 and used_at is null`, connectorID, now, azurePurposeCallback); err != nil {
			return err
		}
		_, err = store.Audit(ctx, tx, "user:"+userID.String(), "connector_azure_callback", connectorID.String(), map[string]any{"kind": string(cn.KindAzure)})
		return err
	})
	if err != nil {
		return nil, err
	}

	if err := s.checkAzureWithRetry(ctx, connectorID, merged); err != nil {
		if isAzurePropagationError(err) {
			s.log().Info("azure callback saved while entra propagates", "event", "connector_azure_callback", "connector_id", connectorID.String(), "outcome", "propagating")
			return &AzureCallbackResult{
				Status:  "propagating",
				Name:    name,
				Message: "Identities saved. Entra is still propagating the new federated credentials; Repose will finish checking automatically.",
			}, nil
		}
		s.log().Warn("azure callback check failed", "event", "connector_azure_callback", "connector_id", connectorID.String(), "outcome", "check_failed")
		return nil, err
	}

	if _, err := s.Pool.Exec(ctx, `update connectors set status = 'ok', status_reason = null, status_at = now(), notified_at = null, checked_at = now() where id = $1`, connectorID); err != nil {
		return nil, err
	}
	s.log().Info("azure callback verified", "event", "connector_azure_callback", "connector_id", connectorID.String(), "outcome", "ok")
	s.pushUser(ctx, userID)
	return &AzureCallbackResult{Status: "ok", Name: name}, nil
}
