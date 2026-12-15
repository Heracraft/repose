package connectors

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Azure: federated and relayed sealed (DECISIONS I-1854, I-2338). Per scope,
// an app registration or a user-assigned managed identity in the owner's
// tenant holds a federated credential for repose's issuer,
// https://id.repose.run, with that scope's `sub` and the audience
// api://AzureADTokenExchange. Nothing secret is stored. The api exchanges the
// federation token with Microsoft Entra for a short-lived ARM access token
// and asks the connector proxy to seal it (plus any narrow scope) into a
// child bound to the guest. The machine never holds an Entra token or a
// federation token: scripts call http://127.0.0.1:9228/<name>, while
// @azure/mcp, az CLI, and Azure SDKs use guestd's loopback MSI endpoint and
// HTTPS proxy to reach https://management.azure.com through the connector
// proxy, which enforces narrow scopes and injects the real bearer token.
func init() {
	register(&Definition{
		Kind:      KindAzure,
		Title:     "Azure",
		Method:    MethodFederate,
		Transport: TransportLocal,
		Relayed:   true,
		Inputs: []Input{
			{Name: "tenant_id", Label: "Tenant id", Required: true, Kind: "id", Clean: azureGUID("The tenant id")},
			{Name: "viewer_client_id", Label: "Viewer client id", Kind: "id", Scope: "viewer", Clean: azureGUID("The viewer client id")},
			{Name: "editor_client_id", Label: "Editor client id", Kind: "id", Scope: "editor", Clean: azureGUID("The editor client id")},
			{Name: "audience", Label: "Audience", Kind: "text", Default: AzureAudience},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "What the viewer identity's roles allow"},
			// Typically Contributor on a subscription: creates, deletes and spends.
			{Name: "editor", Description: "What the editor identity's roles allow", Confirm: true},
		},
		// Narrower than an Entra identity: products, read or edit, optionally
		// scoped to one resource group, enforced server-side in connproxy
		// (DECISIONS I-2338).
		Products:     azureNarrowProducts(),
		NarrowBase:   azureBase,
		PresetCovers: azurePresetCovers,
		Env: []EnvVar{
			{Name: "AZURE_CLIENT_ID", Value: "{scope_id}"},
			{Name: "AZURE_TENANT_ID", Value: "{input:tenant_id}"},
			{Name: "IDENTITY_ENDPOINT", Value: fmt.Sprintf("http://127.0.0.1:%d/{name}/msi/token", GuestPort)},
			{Name: "IDENTITY_HEADER", Value: Placeholder},
		},
		Local: &Local{
			// Measured 2026-11-30 and 2026-12-15 (I-2338): @azure/mcp 3.0.0
			// (2026-10-12) lists 69 tools with no credential and works natively
			// with ManagedIdentityCredential against guestd's loopback MSI
			// endpoint plus HTTPS_PROXY + SSL_CERT_FILE pointing at guestd's
			// ephemeral CA. npm_config_https_proxy/npm_config_proxy are cleared
			// so npx bypasses HTTPS_PROXY when resolving the package from the
			// host npm cache or registry.npmjs.org.
			Command: "npx",
			Args:    []string{"-y", "@azure/mcp@3.0.0", "server", "start"},
			Env: []EnvVar{
				{Name: "AZURE_TOKEN_CREDENTIALS", Value: "ManagedIdentityCredential"},
				{Name: "AZURE_MCP_COLLECT_TELEMETRY", Value: "false"},
				{Name: "HTTPS_PROXY", Value: fmt.Sprintf("http://127.0.0.1:%d", GuestPort)},
				{Name: "NO_PROXY", Value: "127.0.0.1,localhost,10.63.255.254,registry.npmjs.org"},
				{Name: "npm_config_https_proxy", Value: ""},
				{Name: "npm_config_proxy", Value: ""},
				{Name: "SSL_CERT_FILE", Value: path.Join(GuestDir, AzureProxyCAFile)},
			},
		},
		Steps: []string{
			"Connect with your tenant id.",
			"On the next page, add the credentials shown to an app registration or managed identity, and give it roles.",
			"Paste its client id.",
		},
	})
}

// AzureAudience is the audience every Azure federated credential names.
const AzureAudience = "api://AzureADTokenExchange"

var guidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func azureGUID(label string) func(string) (string, error) {
	return func(v string) (string, error) {
		v = strings.ToLower(strings.TrimSpace(v))
		if !guidRe.MatchString(v) {
			return "", &ErrInput{Message: label + " is a GUID, like 00000000-0000-0000-0000-000000000000."}
		}
		return v, nil
	}
}

// digits accepts a decimal id, such as a GitHub installation id.
func digits(label string) func(string) (string, error) {
	return func(v string) (string, error) {
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 20 || strings.Trim(v, "0123456789") != "" {
			return "", &ErrInput{Message: label + " is a number."}
		}
		return v, nil
	}
}

// ScopeFacts are one federated scope's setup facts beyond its `sub`: for
// Azure the identity whose federated credential names it and that
// credential as az takes it, for GCP the principal its roles go to.
type ScopeFacts struct {
	ClientID   string
	Credential string
	Principal  string
}

// AzureConsoleURL is where app registrations are listed.
const AzureConsoleURL = "https://portal.azure.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade"

// AzureSetup is each scope's federated credential (one per scope, on that
// scope's identity, naming that scope's `sub`; DECISIONS I-1854) and the
// az commands that add them. The api and the fake api both serve it.
func AzureSetup(issuer, connectorID, name string, inputs map[string]string) (map[string]ScopeFacts, string) {
	def := Lookup(KindAzure)
	aud := inputs["audience"]
	if aud == "" {
		aud = AzureAudience
	}
	short := strings.ReplaceAll(connectorID, "-", "")
	if len(short) > 8 {
		short = short[len(short)-8:]
	}
	out := map[string]ScopeFacts{}
	var b strings.Builder
	b.WriteString("# One federated credential per scope, on that scope's app registration.\n")
	b.WriteString("# For a user-assigned managed identity instead, use\n")
	b.WriteString("# az identity federated-credential create --identity-name <name> --resource-group <group>\n")
	b.WriteString("# with --name, --issuer, --subject and --audiences from the same values.\n")
	for _, sc := range def.Scopes {
		in := def.ScopeInput(sc.Name, "id")
		cred := map[string]any{"name": "repose-" + name + "-" + sc.Name + "-" + short, "issuer": issuer, "subject": FederationSub(connectorID, sc.Name),
			"audiences": []string{aud}, "description": "repose connector " + name + ", scope " + sc.Name}
		cj, _ := json.Marshal(cred)
		f := ScopeFacts{Credential: string(cj)}
		if in != nil {
			f.ClientID = inputs[in.Name]
		}
		out[sc.Name] = f
		id := f.ClientID
		if id == "" {
			id = "<" + sc.Name + " app's client id>"
		}
		b.WriteString("\naz ad app federated-credential create --id " + id + " --parameters '" + string(cj) + "'\n")
	}
	return out, b.String()
}
