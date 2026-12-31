---
title: Azure connector
search_title: Scoped Azure access for Claude Code without stored keys
description: Let agents use Azure as identities in your own tenant. No Azure secret is stored anywhere, and no Entra token enters the machine.
section: Using repose
parent: connectors
order: 14.23
---

*The connector shows **Not set up yet** until Azure setup finishes and Entra accepts the identities.*

Nothing secret is stored. Each scope uses a User-Assigned Managed Identity (or app registration) in your tenant trusting `https://id.repose.run`. Repose exchanges the federation token with Entra outside the machine and injects short-lived tokens in the connector proxy. No Entra token enters the machine, and revoking a grant stops access at once.

## Connect

1. Create the Azure connector first (no tenant id is needed up front).

   ::: tabs
   === Dashboard
   **Connectors** → **Add a connector** → **Azure** → **Connect**
   === CLI
   ```
   $ repose connectors add azure --setup
   ```
   :::

2. On the connector's page, pick a setup method (and tick **Limit roles to one resource group** if you do not want subscription-level roles):
   - **Azure Portal:** Open the 1-click **Deploy to Azure** link, pick your subscription and region, choose which data-plane roles to include (all five are on by default), deploy, copy `reposeConfig` from the **Outputs** tab, and paste it back into the page.
   - **Cloud Shell:** Open [Azure Cloud Shell](https://shell.azure.com/bash) (Bash, no storage account required), paste the script shown, and wait for the page to flip to ready.
   - **CLI:** Run `repose connectors setup azure` on your laptop after `az login` (or pass `--setup` to `repose connectors add azure`). Pass `--resource-group RG` to scope RBAC to one existing resource group, or `--no-data-planes` for ARM `Reader` and `Contributor` only.

3. Existing Entra app registrations still work: expand **Manual setup and OIDC details** on the connector page to view the federated credential claims or enter `tenant_id`, `viewer_client_id`, and `editor_client_id` directly.

### Roles created during setup

Setup creates two User-Assigned Managed Identities (`repose-<name>-viewer` and `repose-<name>-editor`) in one resource group (`repose-<name>`, or the existing resource group you named). Deleting that resource group removes both identities and revokes access.

| Plane | `viewer` identity | `editor` identity |
| --- | --- | --- |
| ARM control plane | `Reader` | `Contributor` |
| Storage (optional, on by default) | `Storage Blob/Queue/Table Data Reader` | `Storage Blob/Queue/Table Data Contributor` |
| Container Registry (optional, on by default) | `AcrPull` | `AcrPush` |
| Key Vault RBAC (optional, on by default) | `Key Vault Reader` (metadata only) | `Key Vault Secrets Officer` |
| Azure OpenAI (optional, on by default) | Covered by ARM `Reader` (no inference spend) | `Cognitive Services OpenAI User` |
| Log Analytics (optional, on by default) | `Log Analytics Data Reader` | `Log Analytics Contributor` |

Azure RBAC sets the identity ceiling; repose's sealed proxy enforces every narrow grant scope on top. Legacy Key Vaults configured with Vault Access Policies instead of Azure RBAC do not inherit these roles.

## Scopes

`viewer` and `editor`, each acting as its own identity with its own roles. A `viewer` grant cannot act as the `editor` identity.

An agent can ask for a narrow scope instead of a preset: comma-joined `service:read[:resource-group]` or `service:edit[:resource-group]` parts, like `compute:read:prod-rg`, `dns:edit:prod-rg`, or `cost:read,quotas:read`.

Repose seals the narrow scope in the connector proxy and enforces it on every ARM and data-plane request before injecting the Entra bearer token. Read-only narrow grants ride on the `viewer` identity; any grant with an `edit` part rides on the `editor` identity.

| Category | Services (`read` and `edit`) | Read-only services (`read` only) |
| --- | --- | --- |
| Compute and containers | `compute`, `aks`, `acr`, `containerapps`, `aci`, `webapp`, `batch` | |
| Storage | `storage` | |
| Databases and analytics | `postgres`, `mysql`, `sql`, `cosmosdb`, `redis`, `datafactory`, `databricks`, `kusto` | |
| Networking and edge | `network`, `dns`, `cdn`, `apim` | |
| Messaging and events | `servicebus`, `eventhubs`, `eventgrid`, `logicapps` | |
| Observability | `monitor`, `logs` | |
| Security and governance | `keyvault` | `managedidentity`, `rbac`, `policy`, `security`, `advisor` |
| Resource management | `resources` | `resourcegraph` |
| Billing, pricing and quotas | `budgets`, `quotas` | `cost`, `consumption`, `billing`, `pricing` |
| AI and ML | `openai`, `ml` | |

Run `repose-mcp status --json` on a machine to see which services accept an optional `resource-group` suffix.

- `read` grants allow `GET` and `HEAD` plus read-only query `POST` endpoints for `cost` (`query`, `forecast`), `resourcegraph` (`resources`, `resourceChanges`, `resourceChangeDetails`), `logs` (`workspaces/.../query`), `monitor` (`components/.../query`, plus `metrics:getBatch` on unscoped `monitor:read`), and `policy` (`policyStates/.../queryResults`, `summarize`). Secret-listing `POST` actions (`/listKeys`, `/listCredentials`, `/listClusterAdminCredential`, `/listAccountSas`, `/listSecrets`, `/sharedKeys`) are denied on `read`.
- KQL queries sent through `logs:read:<rg>` (`workspaces/.../query`) or `monitor:read:<rg>` (`components/.../query`) run inside Azure's query engine, which can reference other workspaces or Application Insights components that the `Reader` app registration can read.
- Narrow `edit` grants deny `Microsoft.Authorization` writes (RBAC role assignments and `elevateAccess`), subscription writes, ARM template deployments (`Microsoft.Resources/deployments`, `deploymentStacks`, `deploymentScripts`, `templateSpecs`), `POST /batch`, Key Vault `accessPolicies` subresource writes, and permanent purge of soft-deleted Key Vaults.
- `dns` covers `Microsoft.Network/dnsZones` and `privateDnsZones` only and cannot touch virtual networks, security groups, or firewalls.
- `managedidentity` is read-only so a narrow grant cannot add federated credentials to an existing managed identity.
- `pricing:read` covers `Microsoft.Commerce` and `Microsoft.Compute/skus`.
- Some `@azure/mcp` listing tools query Azure Resource Graph (`POST /providers/Microsoft.ResourceGraph/resources`). Include `resourcegraph:read` when using those tools on a narrow grant.

## Data-plane relay

Repose seals short-lived Entra data-plane tokens in the connector proxy alongside the ARM token and relays five Azure data-plane services with zero tokens on the machine:

| Service | Allowlisted hosts | Narrow scope | Rules |
| --- | --- | --- | --- |
| Storage | `*.blob.core.windows.net`, `*.queue.core.windows.net`, `*.table.core.windows.net` | `storage:read[:rg]`, `storage:edit[:rg]` | `read` allows `GET` and `HEAD`; `edit` allows reads and writes; on RG-scoped grants, `x-ms-copy-source` must point to a Storage account in the granted RG |
| Container Registry | `*.azurecr.io` | `acr:read[:rg]`, `acr:edit[:rg]` | Proxy completes `/oauth2/exchange` and `/oauth2/token` off the machine; no ACR refresh or access token reaches the guest |
| OpenAI and Cognitive Services | `*.openai.azure.com`, `*.cognitiveservices.azure.com` | `openai:read[:rg]`, `openai:edit[:rg]` | `read` allows `GET` and `HEAD` metadata; `POST` inference requires `openai:edit` |
| Key Vault | `*.vault.azure.net` | `keyvault:read[:rg]`, `keyvault:edit[:rg]` | `read` allows `/secrets`, `/keys`, `/certificates`, and `/versions` listings only and denies secret values; `edit` reads and writes items and denies permanent purge of deleted items |
| Log Analytics | `api.loganalytics.io` | `logs:read[:rg]`, `logs:edit[:rg]` | `read` allows `GET`, `HEAD`, and `POST /v1/workspaces/{id}/query`; on RG-scoped grants, `workspaces` parameters/arrays and cross-workspace KQL functions (`workspace()`, `app()`, `adx()`, `cluster()`) are denied |

For resource-group-scoped narrow grants (such as `storage:edit:rag-prod` or `keyvault:edit:rag-prod`), the connector proxy checks through ARM that the target account, registry, vault, or workspace belongs to the granted resource group before forwarding. Unowned resources fail closed with HTTP `403 ScopeDenied`.

## What the agents see

- Microsoft's [Azure MCP Server](https://github.com/microsoft/mcp) (`@azure/mcp@3.0.0`), routed through repose's loopback MSI endpoint and proxy with no Entra token on the machine.
- Zero-setup `az` CLI: `/usr/local/bin/az` detects a live Azure grant, sets `HTTPS_PROXY`, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `IDENTITY_ENDPOINT`, `IDENTITY_HEADER`, and an isolated `AZURE_CONFIG_DIR` for that `az` invocation only (leaving the global shell environment and `~/.azure` untouched), runs `az login --identity` once per grant, and prints `repose-ask --grant` guidance when no grant is live.
- Scripts and `curl` reach Azure Resource Manager at `http://127.0.0.1:9228/<name>/...`. Azure SDKs use `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `IDENTITY_ENDPOINT`, and `IDENTITY_HEADER` from the environment with `HTTPS_PROXY=http://127.0.0.1:9228` and `SSL_CERT_FILE=/run/repose/connectors/azure-proxy-ca.pem`.

With two Azure connectors, the one marked **Default for command-line tools** sets the environment and `az` wrapper target.

## Limits

- Grants relay Azure Resource Manager (`https://management.azure.com`) and the five allowlisted data-plane services above, up to 10 MiB per request. Non-allowlisted hosts such as `graph.microsoft.com` are not relayed.
- Narrow scopes combine up to 10 parts per grant.
