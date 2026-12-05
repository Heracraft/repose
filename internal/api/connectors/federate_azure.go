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
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/oidc"
	cn "github.com/heracraft/repose/internal/connectors"
)

// Azure (proposal §11.6, DECISIONS I-1854): per scope, a federated
// credential on that scope's identity names repose's issuer, the scope's
// `sub` and api://AzureADTokenExchange. Entra matches the subject exactly
// (case-sensitive since September 2024), so a viewer token is refused by
// the editor identity (AADSTS700213).

// Entra exchanges a federation token for an access token: the client
// credentials grant with the token as client_assertion. It needs no Azure
// secret.
type Entra interface {
	Exchange(ctx context.Context, tenantID, clientID, assertion string) error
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
}

// Exchange implements Entra.
func (h *HTTPEntra) Exchange(ctx context.Context, tenantID, clientID, assertion string) error {
	auth := h.Authority
	if auth == "" {
		auth = "https://login.microsoftonline.com"
	}
	hc := h.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"client_id": {clientID}, "scope": {"https://management.azure.com/.default"}, "grant_type": {"client_credentials"},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(auth, "/")+"/"+url.PathEscape(tenantID)+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("entra unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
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
	return &EntraError{Status: resp.StatusCode, Code: e.Error, AADSTS: code}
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
		if err := s.Entra.Exchange(ctx, inputs["tenant_id"], inputs[in.Name], tok); err != nil {
			e := &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "Azure refused the " + sc.Name + " identity. Check that it has the federated credential this connector's page shows for the " + sc.Name + " scope. A new one takes a few minutes to work.", Detail: map[string]any{"scope": sc.Name}}
			var ee *EntraError
			if errors.As(err, &ee) {
				e.Detail["azure_code"] = ee.AADSTS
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
