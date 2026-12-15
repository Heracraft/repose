package connectors

import (
	"context"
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

	"github.com/heracraft/repose/internal/api/oidc"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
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

func (s *Service) checkAzure(ctx context.Context, id uuid.UUID, inputs map[string]string) error {
	if s.Entra == nil {
		return nil
	}
	if s.Issuer == nil {
		return refuse(http.StatusServiceUnavailable, "unavailable", "Repose's identity provider is not set up yet. Try again later.")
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

func azureAudience(inputs map[string]string) string {
	if a := inputs["audience"]; a != "" {
		return a
	}
	return cn.AzureAudience
}

// azureSetup adds each scope's identity and federated credential and the
// az commands (cn.AzureSetup, which the fake api serves too).
func azureSetup(r *row, out *Setup) {
	facts, cmds := cn.AzureSetup(out.Issuer, r.ID.String(), r.Name, r.Inputs)
	for i := range out.Scopes {
		f := facts[out.Scopes[i].Name]
		out.Scopes[i].ClientID, out.Scopes[i].Credential = f.ClientID, f.Credential
	}
	out.Commands, out.CommandsTitle, out.ConsoleURL = cmds, "Azure CLI", cn.AzureConsoleURL
}
