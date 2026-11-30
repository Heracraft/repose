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
			{Name: "viewer_service_account", Label: "Viewer service account", Kind: "text", Clean: gcpServiceAccount},
			{Name: "editor_service_account", Label: "Editor service account", Kind: "text", Clean: gcpServiceAccount},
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
			"In your Google Cloud project, make a workload identity pool.",
			"Paste the name its repose provider will have here, like projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose.",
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

// GCPCondition is the provider's attribute condition: only this
// connector's tokens pass.
func GCPCondition(connectorID string) string {
	return "assertion.sub.startsWith('repose:connector:" + connectorID + ":')"
}

// GCPConsoleURL is a project's workload identity pools page.
func GCPConsoleURL(projectNumber string) string {
	return "https://console.cloud.google.com/iam-admin/workload-identity-pools?project=" + projectNumber
}

// GCPSetup is each scope's principal and the gcloud commands that make
// the pool's provider and grant each scope its roles (DECISIONS I-1854).
// The api and the fake api both serve it. ok is false when the audience is
// not a provider's name.
func GCPSetup(issuer, connectorID string, inputs map[string]string) (facts map[string]ScopeFacts, commands, consoleURL string, ok bool) {
	project, pool, provider, ok := GCPProvider(inputs["audience"])
	if !ok {
		return nil, "", "", false
	}
	var b strings.Builder
	b.WriteString("# The pool, if it does not exist, and this connector's provider. For a provider\n")
	b.WriteString("# that exists, run providers update-oidc with the same --attribute-condition.\n")
	b.WriteString("gcloud iam workload-identity-pools create " + pool + " --location=global --project=<project id>\n")
	b.WriteString("gcloud iam workload-identity-pools providers create-oidc " + provider + " --location=global --workload-identity-pool=" + pool + " \\\n")
	// Every repose account's tokens come from one issuer: the condition
	// lets only this connector's into the pool (critic cr-cn-more P2-3).
	b.WriteString("  --issuer-uri=" + issuer + " --attribute-mapping=google.subject=assertion.sub \\\n")
	b.WriteString("  --attribute-condition=\"" + GCPCondition(connectorID) + "\" --project=<project id>\n")
	b.WriteString("# Grant roles to each scope's principal below, never to the pool's principalSet.\n")
	roles := map[string]string{"viewer": "roles/viewer", "editor": "roles/editor"}
	facts = map[string]ScopeFacts{}
	for _, sc := range Lookup(KindGCP).Scopes {
		p := GCPPrincipal(inputs["audience"], FederationSub(connectorID, sc.Name))
		facts[sc.Name] = ScopeFacts{Principal: p}
		b.WriteString("\n# " + sc.Name + ": grant the roles this scope means to its principal (" + roles[sc.Name] + " is an example).\n")
		if sa := inputs[sc.Name+"_service_account"]; sa != "" {
			b.WriteString("gcloud iam service-accounts add-iam-policy-binding " + sa + " \\\n  --member=" + p + " --role=roles/iam.workloadIdentityUser\n")
			continue
		}
		b.WriteString("gcloud projects add-iam-policy-binding <project id> \\\n  --member=" + p + " --role=" + roles[sc.Name] + "\n")
	}
	return facts, b.String(), GCPConsoleURL(project), true
}
