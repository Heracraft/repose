---
title: Azure connector
description: Let a project's agents use Azure with your own identities, through workload identity federation, with no Azure secret stored anywhere.
section: Using repose
parent: connectors
order: 14.23
---

The Azure connector stores nothing secret. Each scope is an identity in your tenant, an app registration or a user-assigned managed identity, with a federated credential that trusts repose's identity provider, `https://id.repose.run`, for that scope only. While a grant lives, the machine gets a token from repose every 30 minutes, and Azure exchanges it for that identity's access.

## Connect

1. For each scope you want, make an app registration or a user-assigned managed identity, and give it the role assignments the scope means.
2. On the dashboard, open **Settings**, **Connectors**, **Azure**, and paste your tenant id.
3. The connector's page shows each scope's federated credential, and the `az` commands that add them. Run them, or add the same values in the Azure portal.
4. Under **Manage**, **Change details**, paste each identity's client id, and select **Check now**.

A new federated credential takes a few minutes to work. Until then the check fails.

Each federated credential names one scope's subject, `repose:connector:<id>:scope:<scope>`, and Azure matches it exactly, so a `viewer` grant can't act as the `editor` identity. An identity holds at most 20 federated credentials.

## Scopes

| Scope | Acts as |
|---|---|
| `viewer` | The viewer identity, with its role assignments |
| `editor` | The editor identity, with its role assignments |

## What the agents see

- `AZURE_CLIENT_ID`, `AZURE_TENANT_ID` and `AZURE_FEDERATED_TOKEN_FILE` in every shell, which the Azure SDKs read. For the `az` CLI, run `az login --service-principal -u "$AZURE_CLIENT_ID" -t "$AZURE_TENANT_ID" --federated-token "$(cat "$AZURE_FEDERATED_TOKEN_FILE")"`. The `az` CLI isn't installed: `uv tool install azure-cli` installs it.
- An MCP server named `azure`, which is Microsoft's [Azure MCP Server](https://github.com/microsoft/mcp), started on the machine at the agent's first call (about 200 MB the first time).

When the account has two Azure connectors, only the one marked **Default for command-line tools** on its dashboard page sets those variables; the other works through its MCP server.
