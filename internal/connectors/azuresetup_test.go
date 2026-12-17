package connectors

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAzureARMTemplateValidAndCoversRoles(t *testing.T) {
	const (
		issuer = "https://id.repose.run"
		cid    = "01a27c54-5a17-7424-b3e8-27e239a54310"
	)
	for _, scope := range []string{"subscription", "rg"} {
		t.Run(scope, func(t *testing.T) {
			raw := AzureARMTemplate(issuer, AzureAudience, cid, "azure-prod", scope, true)
			var doc map[string]any
			if err := json.Unmarshal([]byte(raw), &doc); err != nil {
				t.Fatalf("invalid ARM JSON (%s): %v", scope, err)
			}
			wantSchema := "https://schema.management.azure.com/schemas/2018-05-01/subscriptionDeploymentTemplate.json#"
			if scope == "rg" {
				wantSchema = "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#"
			}
			if doc["$schema"] != wantSchema {
				t.Fatalf("schema = %v, want %s", doc["$schema"], wantSchema)
			}
			if scope == "subscription" {
				if !strings.Contains(raw, `"scope": "inner"`) {
					t.Errorf("subscription nested deployment must use inner expressionEvaluationOptions scope")
				}
				if !strings.Contains(raw, `[resourceGroup().location]`) {
					t.Errorf("subscription nested deployment must evaluate identity location inside target resource group")
				}
				if strings.Contains(raw, "subscriptionResourceId('Microsoft.Resources/deployments'") {
					t.Errorf("RG-targeted nested deployment must not be referenced via subscriptionResourceId")
				}
				if strings.Contains(raw, "reference('repose-identities-") {
					t.Errorf("RG-targeted nested deployment must not be referenced by bare name from subscription scope")
				}
				if !strings.Contains(raw, "extensionResourceId(format('/subscriptions/{0}/resourceGroups/{1}'") {
					t.Errorf("RG-targeted nested deployment must be referenced via extensionResourceId")
				}
			}
			for _, want := range []string{
				FederationSub(cid, "viewer"),
				FederationSub(cid, "editor"),
				AzureAudience,
				`"principalType": "ServicePrincipal"`,
				AzureRoleReader,
				AzureRoleContributor,
				AzureRoleStorageBlobDataReader,
				AzureRoleStorageBlobDataContributor,
				"974c5e8b-45b9-4653-ba55-5f855dd0fb88",
				AzureRoleAcrPull,
				AzureRoleAcrPush,
				AzureRoleKeyVaultReader,
				AzureRoleKeyVaultSecretsOfficer,
				AzureRoleOpenAIUser,
				AzureRoleLogAnalyticsDataReader,
				AzureRoleLogAnalyticsContributor,
				`"reposeConfig"`,
			} {
				if !strings.Contains(raw, want) {
					t.Errorf("template (%s) missing %s", scope, want)
				}
			}
			// Viewer must never receive Key Vault Secrets Officer or OpenAI User.
			for _, r := range AzureSetupRoles {
				if r.Scope == "viewer" && (r.RoleID == AzureRoleKeyVaultSecretsOfficer || r.RoleID == AzureRoleOpenAIUser) {
					t.Fatalf("viewer role list contains privileged role %s", r.RoleName)
				}
			}
		})
	}
}

func TestAzureCreateUIDefinitionMatchesTemplateParams(t *testing.T) {
	for _, scope := range []string{"subscription", "rg"} {
		t.Run(scope, func(t *testing.T) {
			uiRaw := AzureCreateUIDefinition(scope, "azure", true)
			tmplRaw := AzureARMTemplate("https://id.repose.run", AzureAudience, "01a27c54-5a17-7424-b3e8-27e239a54310", "azure", scope, true)

			var uiDoc, tmplDoc map[string]any
			if err := json.Unmarshal([]byte(uiRaw), &uiDoc); err != nil {
				t.Fatalf("invalid UI JSON: %v", err)
			}
			if err := json.Unmarshal([]byte(tmplRaw), &tmplDoc); err != nil {
				t.Fatalf("invalid template JSON: %v", err)
			}
			uiParams := uiDoc["parameters"].(map[string]any)
			uiOutputs := uiParams["outputs"].(map[string]any)
			tmplParams := tmplDoc["parameters"].(map[string]any)
			for paramName := range tmplParams {
				if _, ok := uiOutputs[paramName]; !ok {
					t.Errorf("createUiDefinition (%s) missing output for ARM parameter %q", scope, paramName)
				}
			}
		})
	}
}

func TestAzureCloudShellScriptQuotesInputsAndIncludesCallback(t *testing.T) {
	script := AzureCloudShellScript(
		"https://id.repose.run",
		AzureAudience,
		"01a27c54-5a17-7424-b3e8-27e239a54310",
		"azure",
		"https://api.repose.run/v1/public/azure-setup/tok123",
		true,
		"prod-rg; rm -rf /",
	)
	if !strings.Contains(script, "RG='prod-rg; rm -rf /'") {
		t.Fatalf("resource group not single-quoted safely:\n%s", script)
	}
	if !strings.Contains(script, "https://api.repose.run/v1/public/azure-setup/tok123") {
		t.Fatalf("callback URL missing:\n%s", script)
	}
	if !strings.Contains(script, "--assignee-principal-type ServicePrincipal") {
		t.Fatalf("ServicePrincipal principalType missing:\n%s", script)
	}
	if !strings.Contains(script, AzureRoleKeyVaultReader) || !strings.Contains(script, AzureRoleOpenAIUser) {
		t.Fatalf("data-plane roles missing:\n%s", script)
	}
	armOnly := AzureCloudShellScript("https://id.repose.run", AzureAudience, "01a27c54-5a17-7424-b3e8-27e239a54310", "azure", "", false, "")
	if strings.Contains(armOnly, AzureRoleStorageBlobDataReader) {
		t.Fatalf("ARM-only script unexpectedly includes storage role")
	}
}

func TestAzureTenantIDOptionalAtConnectButRequiredForScopeUsable(t *testing.T) {
	def := Lookup(KindAzure)
	norm, err := def.Normalize(map[string]string{})
	if err != nil {
		t.Fatalf("empty Azure inputs should normalize cleanly for setup-first flow: %v", err)
	}
	if def.ScopeUsable("viewer", norm) || def.ScopeUsable("editor", norm) {
		t.Fatalf("empty Azure inputs must not mark scopes usable")
	}
	onlyViewer, err := def.Normalize(map[string]string{"viewer_client_id": "11111111-1111-1111-1111-111111111111"})
	if err != nil {
		t.Fatalf("normalize viewer only: %v", err)
	}
	if def.ScopeUsable("viewer", onlyViewer) {
		t.Fatalf("viewer must not be usable without tenant_id")
	}
	withTenant, err := def.Normalize(map[string]string{
		"tenant_id":        "AAAAAAAA-0000-0000-0000-000000000000",
		"viewer_client_id": "11111111-1111-1111-1111-111111111111",
	})
	if err != nil {
		t.Fatalf("normalize with tenant: %v", err)
	}
	if !def.ScopeUsable("viewer", withTenant) || def.ScopeUsable("editor", withTenant) {
		t.Fatalf("expected viewer usable and editor unusable: %v", withTenant)
	}
}

func TestParseAzureConfigBlob(t *testing.T) {
	ten, v, e, err := ParseAzureConfigBlob(`{"tenant_id":"AAAAAAAA-0000-0000-0000-000000000000","viewer_client_id":"11111111-1111-1111-1111-111111111111","editor_client_id":"22222222-2222-2222-2222-222222222222"}`)
	if err != nil {
		t.Fatal(err)
	}
	if ten != "aaaaaaaa-0000-0000-0000-000000000000" || v != "11111111-1111-1111-1111-111111111111" || e != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("got %s %s %s", ten, v, e)
	}
	if _, _, _, err := ParseAzureConfigBlob(`{"tenant_id":"not-a-guid"}`); err == nil {
		t.Fatal("expected error for bad tenant_id")
	}
}
