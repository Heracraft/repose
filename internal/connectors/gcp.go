package connectors

import (
	"encoding/json"
	"regexp"
	"strings"
)

// GCP: federated (proposal §11.7). A workload identity pool in the
// owner's project has an OIDC provider for repose's issuer,
// https://id.repose.run, mapping google.subject to assertion.sub; each
// scope's roles are granted to that scope's principal:// (or to a service
// account that only that principal may impersonate). Nothing secret is
// stored. The guest gets a federation token file, an external_account
// credential file pointing at it, and the env names Google's libraries
// and gcloud read. No MCP entry: Google's MCP servers are one per service,
// and whether they take a federated token is a live measurement (proposal
// §17 item 12); entries are added only once it is shown.
func init() {
	register(&Definition{
		Kind:      KindGCP,
		Title:     "Google Cloud",
		Method:    MethodFederate,
		Transport: TransportLocal,
		Inputs: []Input{
			// The token's audience: the provider's full resource URL,
			// which a provider made without --allowed-audiences accepts.
			{Name: "audience", Label: "Workload identity provider", Required: true, Kind: "text", Clean: gcpProvider},
			{Name: "viewer_service_account", Label: "Viewer service account (optional)", Kind: "text", Clean: gcpServiceAccount},
			{Name: "editor_service_account", Label: "Editor service account (optional)", Kind: "text", Clean: gcpServiceAccount},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "The roles granted to the viewer principal"},
			{Name: "editor", Description: "The roles granted to the editor principal"},
		},
		Env: []EnvVar{
			{Name: "GOOGLE_APPLICATION_CREDENTIALS", Value: "{dir}/" + GCPCredentialsFile},
			{Name: "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE", Value: "{dir}/" + GCPCredentialsFile},
		},
		Steps: []string{
			"In your Google Cloud project, make a workload identity pool and an OIDC provider for https://id.repose.run that maps google.subject to assertion.sub.",
			"Paste the provider's name here. This connector's page then shows the principal of each scope to grant roles to.",
		},
	})
}

// GCPCredentialsFile is the external_account file a GCP delivery carries.
const GCPCredentialsFile = "credentials.json"

var gcpProviderRe = regexp.MustCompile(`^projects/([0-9]{1,20})/locations/global/workloadIdentityPools/([a-z0-9-]{4,32})/providers/([a-z0-9-]{4,32})$`)

// gcpProvider takes a provider's name in any of the spellings Google
// shows it (projects/..., //iam.googleapis.com/projects/...,
// https://iam.googleapis.com/projects/...) and returns the https form,
// the audience a federation token names.
func gcpProvider(v string) (string, error) {
	v = strings.TrimSpace(v)
	for _, p := range []string{"https://iam.googleapis.com/", "//iam.googleapis.com/"} {
		v = strings.TrimPrefix(v, p)
	}
	if !gcpProviderRe.MatchString(v) {
		return "", &ErrInput{Message: "Paste the provider's full name, like projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose."}
	}
	return "https://iam.googleapis.com/" + v, nil
}

var gcpSARe = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z0-9.-]+\.iam\.gserviceaccount\.com$`)

func gcpServiceAccount(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if !gcpSARe.MatchString(v) {
		return "", &ErrInput{Message: "A service account is an email address ending in .iam.gserviceaccount.com."}
	}
	return v, nil
}

// GCPProvider splits an audience made by gcpProvider into the project
// number, the pool and the provider; ok is false for anything else.
func GCPProvider(audience string) (project, pool, provider string, ok bool) {
	m := gcpProviderRe.FindStringSubmatch(strings.TrimPrefix(audience, "https://iam.googleapis.com/"))
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// GCPPrincipal is the principal:// a scope's roles are granted to: the
// pool's subject equal to that scope's `sub` (DECISIONS I-1854).
func GCPPrincipal(audience, sub string) string {
	project, pool, _, ok := GCPProvider(audience)
	if !ok {
		return ""
	}
	return "principal://iam.googleapis.com/projects/" + project + "/locations/global/workloadIdentityPools/" + pool + "/subject/" + sub
}

// GCPCredentials is the external_account file for a token at tokenPath:
// Google's STS exchanges the file's token for an access token, and with a
// service account the libraries then impersonate it.
func GCPCredentials(audience, tokenPath, serviceAccount string) ([]byte, error) {
	m := map[string]any{
		"type":               "external_account",
		"audience":           strings.TrimPrefix(audience, "https:"),
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          "https://sts.googleapis.com/v1/token",
		"credential_source":  map[string]any{"file": tokenPath, "format": map[string]string{"type": "text"}},
	}
	if serviceAccount != "" {
		m["service_account_impersonation_url"] = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + serviceAccount + ":generateAccessToken"
	}
	return json.MarshalIndent(m, "", "  ")
}
