package connectors

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// AzureCloudShellURL opens Microsoft's browser-based Bash Cloud Shell.
const AzureCloudShellURL = "https://shell.azure.com/bash"

// Azure built-in RBAC role definition GUIDs (Microsoft Learn Built-in Roles,
// verified 2026-12-15; DECISIONS I-2357).
const (
	AzureRoleReader                      = "acdd72a7-3385-48ef-bd42-f606fba81ae7"
	AzureRoleContributor                 = "b24988ac-6180-42a0-ab88-20f7382dd24c"
	AzureRoleStorageBlobDataReader       = "2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"
	AzureRoleStorageQueueDataReader      = "19e7f393-937e-4f77-808e-94535e297925"
	AzureRoleStorageTableDataReader      = "76199698-9eea-4c19-bc75-cec21354c6b6"
	AzureRoleStorageBlobDataContributor  = "ba92f5b4-2d11-453d-a403-e96b0029c9fe"
	AzureRoleStorageQueueDataContributor = "974c5e8b-45b9-4653-ba55-5f855dd0fb88"
	AzureRoleStorageTableDataContributor = "0a9a7e1f-b9d0-4cc4-a60d-0319b160aaa3"
	AzureRoleAcrPull                     = "7f951dda-4ed3-4680-a7ca-43fe172d538d"
	AzureRoleAcrPush                     = "8311e382-0749-4cb8-b61a-304f252e45ec"
	AzureRoleKeyVaultReader              = "21090545-7ca7-4776-b22c-e363652d74d2"
	AzureRoleKeyVaultSecretsOfficer      = "b86a8fe4-44ce-4948-aee5-eccb2c155cd7"
	AzureRoleOpenAIUser                  = "5e0bd9bd-7b93-4f28-af87-19fc36ad61bd"
	AzureRoleLogAnalyticsDataReader      = "3b03c2da-16b3-4a49-8834-0f8130efdd3b"
	AzureRoleLogAnalyticsContributor     = "92aaf0da-9dab-42b6-94a3-d43ce8d16293"
)

// AzureRoleSpec is one Azure built-in role assigned during connector setup.
type AzureRoleSpec struct {
	Key      string // stable key for deterministic ARM guid() seeding
	Scope    string // "viewer" or "editor"
	Plane    string // "" (always on ARM) or "storage"|"acr"|"keyvault"|"openai"|"logs"
	Param    string // ARM boolean parameter gating this role, or "" if always on
	RoleName string // human-readable built-in role name
	RoleID   string // canonical Azure built-in role GUID
}

// AzureSetupRoles is the exact two-tier RBAC ceiling for Azure connector UAMIs
// (DECISIONS I-2357). Viewer keeps Key Vault metadata-only (Key Vault Reader)
// and OpenAI read-only (via ARM Reader, avoiding paid model inference); editor
// holds write and data-plane execution roles behind connproxy's narrow scope
// checks.
var AzureSetupRoles = []AzureRoleSpec{
	{Key: "viewer-arm-reader", Scope: "viewer", RoleName: "Reader", RoleID: AzureRoleReader},
	{Key: "editor-arm-contributor", Scope: "editor", RoleName: "Contributor", RoleID: AzureRoleContributor},

	{Key: "viewer-storage-blob", Scope: "viewer", Plane: "storage", Param: "includeStorage", RoleName: "Storage Blob Data Reader", RoleID: AzureRoleStorageBlobDataReader},
	{Key: "viewer-storage-queue", Scope: "viewer", Plane: "storage", Param: "includeStorage", RoleName: "Storage Queue Data Reader", RoleID: AzureRoleStorageQueueDataReader},
	{Key: "viewer-storage-table", Scope: "viewer", Plane: "storage", Param: "includeStorage", RoleName: "Storage Table Data Reader", RoleID: AzureRoleStorageTableDataReader},
	{Key: "editor-storage-blob", Scope: "editor", Plane: "storage", Param: "includeStorage", RoleName: "Storage Blob Data Contributor", RoleID: AzureRoleStorageBlobDataContributor},
	{Key: "editor-storage-queue", Scope: "editor", Plane: "storage", Param: "includeStorage", RoleName: "Storage Queue Data Contributor", RoleID: AzureRoleStorageQueueDataContributor},
	{Key: "editor-storage-table", Scope: "editor", Plane: "storage", Param: "includeStorage", RoleName: "Storage Table Data Contributor", RoleID: AzureRoleStorageTableDataContributor},

	{Key: "viewer-acr-pull", Scope: "viewer", Plane: "acr", Param: "includeAcr", RoleName: "AcrPull", RoleID: AzureRoleAcrPull},
	{Key: "editor-acr-push", Scope: "editor", Plane: "acr", Param: "includeAcr", RoleName: "AcrPush", RoleID: AzureRoleAcrPush},

	{Key: "viewer-keyvault-reader", Scope: "viewer", Plane: "keyvault", Param: "includeKeyVault", RoleName: "Key Vault Reader", RoleID: AzureRoleKeyVaultReader},
	{Key: "editor-keyvault-secrets", Scope: "editor", Plane: "keyvault", Param: "includeKeyVault", RoleName: "Key Vault Secrets Officer", RoleID: AzureRoleKeyVaultSecretsOfficer},

	{Key: "editor-openai-user", Scope: "editor", Plane: "openai", Param: "includeOpenAI", RoleName: "Cognitive Services OpenAI User", RoleID: AzureRoleOpenAIUser},

	{Key: "viewer-logs-reader", Scope: "viewer", Plane: "logs", Param: "includeLogs", RoleName: "Log Analytics Data Reader", RoleID: AzureRoleLogAnalyticsDataReader},
	{Key: "editor-logs-contributor", Scope: "editor", Plane: "logs", Param: "includeLogs", RoleName: "Log Analytics Contributor", RoleID: AzureRoleLogAnalyticsContributor},
}

// AzureRolesFor returns the roles assigned during setup, optionally including
// all five data planes.
func AzureRolesFor(includeDataPlanes bool) []AzureRoleSpec {
	out := make([]AzureRoleSpec, 0, len(AzureSetupRoles))
	for _, r := range AzureSetupRoles {
		if r.Plane != "" && !includeDataPlanes {
			continue
		}
		out = append(out, r)
	}
	return out
}

// AzureIdentityNames returns the deterministic Resource Group, UAMI names, and
// Federated Identity Credential names for an Azure connector.
func AzureIdentityNames(connectorID, connectorName string) (rg, viewerName, editorName, viewerFIC, editorFIC string) {
	safe := sanitizeAzureName(connectorName)
	short := shortConnectorID(connectorID)
	rg = "repose-" + safe
	viewerName = "repose-" + safe + "-viewer"
	editorName = "repose-" + safe + "-editor"
	viewerFIC = "repose-" + safe + "-viewer-" + short
	editorFIC = "repose-" + safe + "-editor-" + short
	return rg, viewerName, editorName, viewerFIC, editorFIC
}

func sanitizeAzureName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "azure"
	}
	if len(s) > 32 {
		s = strings.TrimRight(s[:32], "-")
	}
	return s
}

func shortConnectorID(connectorID string) string {
	short := strings.ReplaceAll(connectorID, "-", "")
	if len(short) > 8 {
		short = short[len(short)-8:]
	}
	if short == "" {
		return "repose"
	}
	return short
}

// AzurePortalDeployURL returns the Azure Portal 1-click custom deployment URL
// pointing at templateURL and uiURL (DECISIONS I-2357).
func AzurePortalDeployURL(templateURL, uiURL string) string {
	enc := func(s string) string {
		return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	u := "https://portal.azure.com/#create/Microsoft.Template/uri/" + enc(templateURL)
	if uiURL != "" {
		u += "/createUIDefinitionUri/" + enc(uiURL)
	}
	return u
}

// AzureARMTemplate returns a compiled ARM JSON template that creates viewer and
// editor User-Assigned Managed Identities, attaches repose's OIDC Federated
// Identity Credentials, assigns ARM and optional data-plane RBAC roles with
// principalType=ServicePrincipal, and outputs a single reposeConfig JSON string
// (DECISIONS I-2357). scope is "subscription" (default) or "rg".
func AzureARMTemplate(issuer, aud, connectorID, connectorName, scope string, defaultDataPlanes bool) string {
	if aud == "" {
		aud = AzureAudience
	}
	rgName, viewerName, editorName, viewerFIC, editorFIC := AzureIdentityNames(connectorID, connectorName)
	short := shortConnectorID(connectorID)
	viewerSub := FederationSub(connectorID, "viewer")
	editorSub := FederationSub(connectorID, "editor")

	dataPlaneParams := map[string]any{
		"includeStorage": map[string]any{
			"type":         "bool",
			"defaultValue": defaultDataPlanes,
			"metadata":     map[string]any{"description": "Assign Storage Blob, Queue, and Table data roles."},
		},
		"includeAcr": map[string]any{
			"type":         "bool",
			"defaultValue": defaultDataPlanes,
			"metadata":     map[string]any{"description": "Assign Container Registry AcrPull (viewer) and AcrPush (editor)."},
		},
		"includeKeyVault": map[string]any{
			"type":         "bool",
			"defaultValue": defaultDataPlanes,
			"metadata":     map[string]any{"description": "Assign Key Vault Reader (viewer, metadata only) and Key Vault Secrets Officer (editor)."},
		},
		"includeOpenAI": map[string]any{
			"type":         "bool",
			"defaultValue": defaultDataPlanes,
			"metadata":     map[string]any{"description": "Assign Cognitive Services OpenAI User to editor (viewer stays metadata-only via ARM Reader)."},
		},
		"includeLogs": map[string]any{
			"type":         "bool",
			"defaultValue": defaultDataPlanes,
			"metadata":     map[string]any{"description": "Assign Log Analytics Data Reader (viewer) and Log Analytics Contributor (editor)."},
		},
	}

	makeIdentityResources := func(locExpr string) []map[string]any {
		return []map[string]any{
			{
				"type":       "Microsoft.ManagedIdentity/userAssignedIdentities",
				"apiVersion": "2023-01-31",
				"name":       viewerName,
				"location":   locExpr,
			},
			{
				"type":       "Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials",
				"apiVersion": "2023-01-31",
				"name":       viewerName + "/" + viewerFIC,
				"dependsOn":  []string{fmt.Sprintf("[resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s')]", viewerName)},
				"properties": map[string]any{
					"issuer":    issuer,
					"subject":   viewerSub,
					"audiences": []string{aud},
				},
			},
			{
				"type":       "Microsoft.ManagedIdentity/userAssignedIdentities",
				"apiVersion": "2023-01-31",
				"name":       editorName,
				"location":   locExpr,
			},
			{
				"type":       "Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials",
				"apiVersion": "2023-01-31",
				"name":       editorName + "/" + editorFIC,
				"dependsOn":  []string{fmt.Sprintf("[resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s')]", editorName)},
				"properties": map[string]any{
					"issuer":    issuer,
					"subject":   editorSub,
					"audiences": []string{aud},
				},
			},
		}
	}

	if scope == "rg" {
		params := map[string]any{
			"location": map[string]any{
				"type":         "string",
				"defaultValue": "[resourceGroup().location]",
				"metadata":     map[string]any{"description": "Azure region for the managed identities."},
			},
		}
		for k, v := range dataPlaneParams {
			params[k] = v
		}
		resources := makeIdentityResources("[parameters('location')]")
		for _, r := range AzureSetupRoles {
			idName := viewerName
			if r.Scope == "editor" {
				idName = editorName
			}
			ra := map[string]any{
				"type":       "Microsoft.Authorization/roleAssignments",
				"apiVersion": "2022-04-01",
				"name":       fmt.Sprintf("[guid(resourceGroup().id, '%s', '%s')]", r.Key, connectorID),
				"dependsOn":  []string{fmt.Sprintf("[resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s')]", idName)},
				"properties": map[string]any{
					"roleDefinitionId": fmt.Sprintf("[subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '%s')]", r.RoleID),
					"principalId":      fmt.Sprintf("[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').principalId]", idName),
					"principalType":    "ServicePrincipal",
				},
			}
			if r.Param != "" {
				ra["condition"] = fmt.Sprintf("[parameters('%s')]", r.Param)
			}
			resources = append(resources, ra)
		}
		viewerClientExpr := fmt.Sprintf("reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').clientId", viewerName)
		editorClientExpr := fmt.Sprintf("reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').clientId", editorName)
		doc := map[string]any{
			"$schema":        "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#",
			"contentVersion": "1.0.0.0",
			"parameters":     params,
			"resources":      resources,
			"outputs": map[string]any{
				"reposeConfig": map[string]any{
					"type":  "string",
					"value": fmt.Sprintf("[concat('{\"tenant_id\":\"', subscription().tenantId, '\",\"viewer_client_id\":\"', %s, '\",\"editor_client_id\":\"', %s, '\"}')]", viewerClientExpr, editorClientExpr),
				},
				"tenantId":       map[string]any{"type": "string", "value": "[subscription().tenantId]"},
				"viewerClientId": map[string]any{"type": "string", "value": "[" + viewerClientExpr + "]"},
				"editorClientId": map[string]any{"type": "string", "value": "[" + editorClientExpr + "]"},
			},
		}
		b, _ := json.MarshalIndent(doc, "", "  ")
		return string(b) + "\n"
	}

	// Default: subscription-scope deployment creating one RG + nested identities +
	// subscription RBAC role assignments.
	nestedName := "repose-identities-" + short
	params := map[string]any{
		"resourceGroupName": map[string]any{
			"type":         "string",
			"defaultValue": rgName,
			"metadata":     map[string]any{"description": "Resource group that holds repose's viewer and editor managed identities."},
		},
		"location": map[string]any{
			"type":         "string",
			"defaultValue": "eastus",
			"metadata":     map[string]any{"description": "Azure region for the resource group and managed identities."},
		},
	}
	for k, v := range dataPlaneParams {
		params[k] = v
	}
	nestedTemplate := map[string]any{
		"$schema":        "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#",
		"contentVersion": "1.0.0.0",
		"resources":      makeIdentityResources("[resourceGroup().location]"),
		"outputs": map[string]any{
			"viewerPrincipalId": map[string]any{"type": "string", "value": fmt.Sprintf("[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').principalId]", viewerName)},
			"viewerClientId":    map[string]any{"type": "string", "value": fmt.Sprintf("[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').clientId]", viewerName)},
			"editorPrincipalId": map[string]any{"type": "string", "value": fmt.Sprintf("[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').principalId]", editorName)},
			"editorClientId":    map[string]any{"type": "string", "value": fmt.Sprintf("[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', '%s'), '2023-01-31').clientId]", editorName)},
		},
	}
	nestedDepID := fmt.Sprintf("extensionResourceId(format('/subscriptions/{0}/resourceGroups/{1}', subscription().subscriptionId, parameters('resourceGroupName')), 'Microsoft.Resources/deployments', '%s')", nestedName)
	resources := []map[string]any{
		{
			"type":       "Microsoft.Resources/resourceGroups",
			"apiVersion": "2024-03-01",
			"name":       "[parameters('resourceGroupName')]",
			"location":   "[parameters('location')]",
			"properties": map[string]any{},
		},
		{
			"type":          "Microsoft.Resources/deployments",
			"apiVersion":    "2024-03-01",
			"name":          nestedName,
			"resourceGroup": "[parameters('resourceGroupName')]",
			"dependsOn":     []string{"[subscriptionResourceId('Microsoft.Resources/resourceGroups', parameters('resourceGroupName'))]"},
			"properties": map[string]any{
				"mode": "Incremental",
				"expressionEvaluationOptions": map[string]any{
					"scope": "inner",
				},
				"template": nestedTemplate,
			},
		},
	}
	for _, r := range AzureSetupRoles {
		outField := "viewerPrincipalId"
		if r.Scope == "editor" {
			outField = "editorPrincipalId"
		}
		ra := map[string]any{
			"type":       "Microsoft.Authorization/roleAssignments",
			"apiVersion": "2022-04-01",
			"name":       fmt.Sprintf("[guid(subscription().id, '%s', '%s')]", r.Key, connectorID),
			"dependsOn":  []string{"[" + nestedDepID + "]"},
			"properties": map[string]any{
				"roleDefinitionId": fmt.Sprintf("[subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '%s')]", r.RoleID),
				"principalId":      fmt.Sprintf("[reference(%s, '2024-03-01').outputs.%s.value]", nestedDepID, outField),
				"principalType":    "ServicePrincipal",
			},
		}
		if r.Param != "" {
			ra["condition"] = fmt.Sprintf("[parameters('%s')]", r.Param)
		}
		resources = append(resources, ra)
	}
	viewerClientExpr := fmt.Sprintf("reference(%s, '2024-03-01').outputs.viewerClientId.value", nestedDepID)
	editorClientExpr := fmt.Sprintf("reference(%s, '2024-03-01').outputs.editorClientId.value", nestedDepID)
	doc := map[string]any{
		"$schema":        "https://schema.management.azure.com/schemas/2018-05-01/subscriptionDeploymentTemplate.json#",
		"contentVersion": "1.0.0.0",
		"parameters":     params,
		"resources":      resources,
		"outputs": map[string]any{
			"reposeConfig": map[string]any{
				"type":  "string",
				"value": fmt.Sprintf("[concat('{\"tenant_id\":\"', subscription().tenantId, '\",\"viewer_client_id\":\"', %s, '\",\"editor_client_id\":\"', %s, '\"}')]", viewerClientExpr, editorClientExpr),
			},
			"tenantId":       map[string]any{"type": "string", "value": "[subscription().tenantId]"},
			"viewerClientId": map[string]any{"type": "string", "value": "[" + viewerClientExpr + "]"},
			"editorClientId": map[string]any{"type": "string", "value": "[" + editorClientExpr + "]"},
		},
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return string(b) + "\n"
}

// AzureCreateUIDefinition returns the Azure Portal createUiDefinition.json
// paired with AzureARMTemplate so the user sees clean data-plane checkboxes
// instead of raw template parameters (DECISIONS I-2357).
func AzureCreateUIDefinition(scope, connectorName string, defaultDataPlanes bool) string {
	safe := sanitizeAzureName(connectorName)
	rgName := "repose-" + safe

	basics := []map[string]any{}
	outputs := map[string]any{
		"includeStorage":  "[steps('dataPlanes').includeStorage]",
		"includeAcr":      "[steps('dataPlanes').includeAcr]",
		"includeKeyVault": "[steps('dataPlanes').includeKeyVault]",
		"includeOpenAI":   "[steps('dataPlanes').includeOpenAI]",
		"includeLogs":     "[steps('dataPlanes').includeLogs]",
	}
	if scope == "rg" {
		outputs["location"] = "[resourceGroup().location]"
	} else {
		basics = append(basics, map[string]any{
			"name":         "resourceGroupName",
			"type":         "Microsoft.Common.TextBox",
			"label":        "Resource group for identities",
			"defaultValue": rgName,
			"toolTip":      "Holds repose's viewer and editor managed identities. Delete this group later to revoke access.",
			"constraints": map[string]any{
				"required":          true,
				"regex":             "^[a-zA-Z0-9._()-]{1,90}$",
				"validationMessage": "Use 1 to 90 letters, digits, dashes, underscores, dots, or parentheses.",
			},
		})
		outputs["resourceGroupName"] = "[basics('resourceGroupName')]"
		outputs["location"] = "[location()]"
	}

	doc := map[string]any{
		"$schema": "https://schema.management.azure.com/schemas/0.1.2-preview/CreateUIDefinition.MultiVm.json#",
		"handler": "Microsoft.Azure.CreateUIDef",
		"version": "0.1.2-preview",
		"parameters": map[string]any{
			"config": map[string]any{
				"isWizard": true,
				"basics": map[string]any{
					"description": "Create repose viewer and editor managed identities with OIDC trust to https://id.repose.run. Zero secrets are stored.",
				},
			},
			"basics": basics,
			"steps": []map[string]any{
				{
					"name":  "dataPlanes",
					"label": "Data-plane access",
					"elements": []map[string]any{
						{
							"name": "dpInfo",
							"type": "Microsoft.Common.TextBlock",
							"options": map[string]any{
								"text": "ARM Reader (viewer) and Contributor (editor) are always assigned. Select which data-plane roles to include; repose enforces narrow per-grant scopes in its proxy.",
							},
						},
						{
							"name":         "includeStorage",
							"type":         "Microsoft.Common.CheckBox",
							"label":        "Storage (Blob, Queue, Table data reader and contributor)",
							"defaultValue": defaultDataPlanes,
						},
						{
							"name":         "includeAcr",
							"type":         "Microsoft.Common.CheckBox",
							"label":        "Container Registry (AcrPull for viewer, AcrPush for editor)",
							"defaultValue": defaultDataPlanes,
						},
						{
							"name":         "includeKeyVault",
							"type":         "Microsoft.Common.CheckBox",
							"label":        "Key Vault RBAC (Reader metadata-only for viewer, Secrets Officer for editor)",
							"defaultValue": defaultDataPlanes,
						},
						{
							"name":         "includeOpenAI",
							"type":         "Microsoft.Common.CheckBox",
							"label":        "Azure OpenAI (OpenAI User for editor; viewer stays metadata-only)",
							"defaultValue": defaultDataPlanes,
						},
						{
							"name":         "includeLogs",
							"type":         "Microsoft.Common.CheckBox",
							"label":        "Log Analytics (Data Reader for viewer, Contributor for editor)",
							"defaultValue": defaultDataPlanes,
						},
					},
				},
			},
			"outputs": outputs,
		},
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return string(b) + "\n"
}

// AzureCloudShellScript builds an inspectable Bash script for Azure Cloud Shell
// (or any local shell logged in with `az`) that creates viewer and editor
// User-Assigned Managed Identities, attaches OIDC federated credentials,
// assigns ARM and optional data-plane roles, and posts the resulting non-secret
// IDs to callbackURL when provided (DECISIONS I-2357).
func AzureCloudShellScript(issuer, aud, connectorID, connectorName, callbackURL string, includeDataPlanes bool, resourceGroup string) string {
	return AzureCloudShellScriptWithLocation(issuer, aud, connectorID, connectorName, callbackURL, includeDataPlanes, resourceGroup, "")
}

// AzureCloudShellScriptWithLocation is AzureCloudShellScript with an explicit
// default Azure region when creating a new resource group.
func AzureCloudShellScriptWithLocation(issuer, aud, connectorID, connectorName, callbackURL string, includeDataPlanes bool, resourceGroup, location string) string {
	if aud == "" {
		aud = AzureAudience
	}
	defaultRG, viewerName, editorName, viewerFIC, editorFIC := AzureIdentityNames(connectorID, connectorName)
	viewerSub := FederationSub(connectorID, "viewer")
	editorSub := FederationSub(connectorID, "editor")
	rgScope := strings.TrimSpace(resourceGroup)
	loc := strings.TrimSpace(location)
	if loc == "" {
		loc = "eastus"
	}

	var b strings.Builder
	b.WriteString("set -euo pipefail\n")
	b.WriteString("SUB=$(az account show --query id -o tsv)\n")
	b.WriteString("TENANT=$(az account show --query tenantId -o tsv)\n")
	if rgScope != "" {
		fmt.Fprintf(&b, "RG=%s\n", shSingleQuote(rgScope))
		b.WriteString("LOC=$(az group show -n \"$RG\" --query location -o tsv)\n")
		b.WriteString("SCOPE=\"/subscriptions/$SUB/resourceGroups/$RG\"\n")
	} else {
		fmt.Fprintf(&b, "RG=\"${REPOSE_RG:-%s}\"\n", defaultRG)
		if location != "" {
			fmt.Fprintf(&b, "LOC=%s\n", shSingleQuote(loc))
		} else {
			b.WriteString("LOC=\"${REPOSE_LOCATION:-eastus}\"\n")
		}
		b.WriteString("SCOPE=\"/subscriptions/$SUB\"\n")
		b.WriteString("az group create -n \"$RG\" -l \"$LOC\" -o none\n")
	}
	b.WriteString("if [ \"$(az provider show -n Microsoft.ManagedIdentity --query registrationState -o tsv 2>/dev/null || true)\" != \"Registered\" ]; then\n")
	b.WriteString("  az provider register -n Microsoft.ManagedIdentity --wait -o none\n")
	b.WriteString("fi\n")
	fmt.Fprintf(&b, "V_CLIENT=$(az identity create -g \"$RG\" -n %s -l \"$LOC\" --query clientId -o tsv)\n", shSingleQuote(viewerName))
	fmt.Fprintf(&b, "V_OBJ=$(az identity show -g \"$RG\" -n %s --query principalId -o tsv)\n", shSingleQuote(viewerName))
	fmt.Fprintf(&b, "E_CLIENT=$(az identity create -g \"$RG\" -n %s -l \"$LOC\" --query clientId -o tsv)\n", shSingleQuote(editorName))
	fmt.Fprintf(&b, "E_OBJ=$(az identity show -g \"$RG\" -n %s --query principalId -o tsv)\n", shSingleQuote(editorName))
	fmt.Fprintf(&b, "az identity federated-credential create --name %s --identity-name %s -g \"$RG\" --issuer %s --subject %s --audiences %s -o none\n",
		shSingleQuote(viewerFIC), shSingleQuote(viewerName), shSingleQuote(issuer), shSingleQuote(viewerSub), shSingleQuote(aud))
	fmt.Fprintf(&b, "az identity federated-credential create --name %s --identity-name %s -g \"$RG\" --issuer %s --subject %s --audiences %s -o none\n",
		shSingleQuote(editorFIC), shSingleQuote(editorName), shSingleQuote(issuer), shSingleQuote(editorSub), shSingleQuote(aud))
	b.WriteString("assign() {\n")
	b.WriteString("  for i in 1 2 3 4 5; do\n")
	b.WriteString("    az role assignment create --assignee-object-id \"$1\" --assignee-principal-type ServicePrincipal --role \"$2\" --scope \"$SCOPE\" -o none 2>/dev/null && return 0\n")
	b.WriteString("    sleep $((i * 2))\n")
	b.WriteString("  done\n")
	b.WriteString("  az role assignment create --assignee-object-id \"$1\" --assignee-principal-type ServicePrincipal --role \"$2\" --scope \"$SCOPE\" -o none\n")
	b.WriteString("}\n")
	for _, r := range AzureRolesFor(includeDataPlanes) {
		obj := "\"$V_OBJ\""
		if r.Scope == "editor" {
			obj = "\"$E_OBJ\""
		}
		fmt.Fprintf(&b, "assign %s %s\n", obj, shSingleQuote(r.RoleID))
	}
	b.WriteString("PAYLOAD=$(printf '{\"tenant_id\":\"%s\",\"viewer_client_id\":\"%s\",\"editor_client_id\":\"%s\"}' \"$TENANT\" \"$V_CLIENT\" \"$E_CLIENT\")\n")
	if callbackURL != "" {
		fmt.Fprintf(&b, "if curl -fsS -X POST -H 'Content-Type: application/json' -d \"$PAYLOAD\" %s; then\n", shSingleQuote(callbackURL))
		b.WriteString("  echo ''\n")
		b.WriteString("  echo 'Repose received the identities.'\n")
		b.WriteString("else\n")
		b.WriteString("  echo ''\n")
		b.WriteString("  echo 'Could not reach repose. Paste this into the dashboard:'\n")
		b.WriteString("  echo \"$PAYLOAD\"\n")
		b.WriteString("fi\n")
	} else {
		b.WriteString("echo \"$PAYLOAD\"\n")
	}
	return b.String()
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// ParseAzureConfigBlob parses the single JSON output string produced by
// AzureARMTemplate or AzureCloudShellScript into lowercase GUIDs.
func ParseAzureConfigBlob(raw string) (tenantID, viewerID, editorID string, err error) {
	var body struct {
		TenantID       string `json:"tenant_id"`
		ViewerClientID string `json:"viewer_client_id"`
		EditorClientID string `json:"editor_client_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &body); err != nil {
		return "", "", "", fmt.Errorf("paste the JSON output from Azure (tenant_id, viewer_client_id, editor_client_id)")
	}
	clean := azureGUID("The tenant id")
	t, err := clean(body.TenantID)
	if err != nil {
		return "", "", "", err
	}
	if strings.TrimSpace(body.ViewerClientID) != "" {
		v, err := azureGUID("The viewer client id")(body.ViewerClientID)
		if err != nil {
			return "", "", "", err
		}
		viewerID = v
	}
	if strings.TrimSpace(body.EditorClientID) != "" {
		e, err := azureGUID("The editor client id")(body.EditorClientID)
		if err != nil {
			return "", "", "", err
		}
		editorID = e
	}
	if viewerID == "" && editorID == "" {
		return "", "", "", fmt.Errorf("include at least one of viewer_client_id or editor_client_id")
	}
	return t, viewerID, editorID, nil
}
