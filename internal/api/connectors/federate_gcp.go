package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/oidc"
	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// GCP (proposal §11.7, DECISIONS I-1854): a workload identity pool's OIDC
// provider trusts repose's issuer and maps google.subject to the token's
// `sub`; each scope's roles go to that scope's principal://, so a viewer
// token reaches only what the viewer principal was granted.

// GoogleSTS exchanges a federation token at Google's STS for an access
// token, which proves the pool's provider trusts repose's issuer. It needs
// no Google secret.
type GoogleSTS interface {
	Exchange(ctx context.Context, audience, subjectToken string) error
}

// GoogleSTSError is Google STS's refusal.
type GoogleSTSError struct {
	Status int
	Code   string // invalid_grant, invalid_target, ...
}

func (e *GoogleSTSError) Error() string { return fmt.Sprintf("google sts %d %s", e.Status, e.Code) }

// HTTPGoogleSTS calls https://sts.googleapis.com/v1/token.
type HTTPGoogleSTS struct {
	Endpoint string
	Client   *http.Client
}

// Exchange implements GoogleSTS; audience is the provider's
// //iam.googleapis.com/... name.
func (h *HTTPGoogleSTS) Exchange(ctx context.Context, audience, subjectToken string) error {
	ep := h.Endpoint
	if ep == "" {
		ep = "https://sts.googleapis.com/v1/token"
	}
	hc := h.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "audience": {audience},
		"scope": {"https://www.googleapis.com/auth/cloud-platform"}, "requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token_type": {"urn:ietf:params:oauth:token-type:jwt"}, "subject_token": {subjectToken}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("google sts unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(b, &e)
	return &GoogleSTSError{Status: resp.StatusCode, Code: e.Error}
}

// checkGCP exchanges a viewer token at Google's STS: the pool's provider
// must trust repose's issuer. Roles per scope are the owner's to grant,
// and an access token proves none of them.
func (s *Service) checkGCP(ctx context.Context, id uuid.UUID, inputs map[string]string) error {
	if s.GoogleSTS == nil {
		return nil
	}
	if s.Issuer == nil {
		return refuse(http.StatusServiceUnavailable, "unavailable", "Repose's identity provider is not set up yet. Try again later.")
	}
	tok, _, err := s.Issuer.Token(ctx, oidc.Claims{Sub: cn.FederationSub(id.String(), "viewer"), Aud: inputs["audience"]})
	if err != nil {
		return refuse(http.StatusServiceUnavailable, "unavailable", "Repose could not sign a token. Try again in a minute.")
	}
	if err := s.GoogleSTS.Exchange(ctx, strings.TrimPrefix(inputs["audience"], "https:"), tok); err != nil {
		e := &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "Google Cloud refused repose's token. Check that the provider's issuer is https://id.repose.run and that it maps google.subject to assertion.sub.", Detail: map[string]any{}}
		var ge *GoogleSTSError
		if errors.As(err, &ge) {
			e.Detail["google_code"] = ge.Code
		} else {
			e.Message = "Google Cloud did not answer. Try again in a minute."
		}
		return e
	}
	return nil
}

// federatedFiles are the files a live federated grant carries beside its
// token: GCP's external_account credential file, pointing at the token.
func federatedFiles(r *row, g *grant) []*hostdv1.ConnectorFile {
	if r.Kind != cn.KindGCP {
		return nil
	}
	sa := r.Inputs[g.Scope+"_service_account"]
	b, err := cn.GCPCredentials(r.Inputs["audience"], path.Join(cn.GuestDir, r.Name, cn.TokenFile), sa)
	if err != nil {
		return nil
	}
	return []*hostdv1.ConnectorFile{{Name: cn.GCPCredentialsFile, Value: b}}
}

// gcpSetup is each scope's principal and the gcloud commands that make the
// pool's provider and grant each scope its roles.
func gcpSetup(r *row, out *Setup) {
	project, pool, provider, ok := cn.GCPProvider(r.Inputs["audience"])
	if !ok {
		return
	}
	var b strings.Builder
	b.WriteString("# The pool and its provider, once per Google Cloud project (skip what exists).\n")
	fmt.Fprintf(&b, "gcloud iam workload-identity-pools create %s --location=global --project=<project id>\n", pool)
	fmt.Fprintf(&b, "gcloud iam workload-identity-pools providers create-oidc %s --location=global --workload-identity-pool=%s \\\n", provider, pool)
	fmt.Fprintf(&b, "  --issuer-uri=%s --attribute-mapping=google.subject=assertion.sub --project=<project id>\n", out.Issuer)
	roles := map[string]string{"viewer": "roles/viewer", "editor": "roles/editor"}
	for i := range out.Scopes {
		sc := &out.Scopes[i]
		sc.Principal = cn.GCPPrincipal(r.Inputs["audience"], sc.Sub)
		fmt.Fprintf(&b, "\n# %s: grant the roles this scope means to its principal (%s is an example).\n", sc.Name, roles[sc.Name])
		if sa := r.Inputs[sc.Name+"_service_account"]; sa != "" {
			fmt.Fprintf(&b, "gcloud iam service-accounts add-iam-policy-binding %s \\\n  --member=%s --role=roles/iam.workloadIdentityUser\n", sa, sc.Principal)
			continue
		}
		fmt.Fprintf(&b, "gcloud projects add-iam-policy-binding <project id> \\\n  --member=%s --role=%s\n", sc.Principal, roles[sc.Name])
	}
	out.Commands = b.String()
	out.CommandsTitle = "gcloud"
	out.ConsoleURL = "https://console.cloud.google.com/iam-admin/workload-identity-pools?project=" + project
}
