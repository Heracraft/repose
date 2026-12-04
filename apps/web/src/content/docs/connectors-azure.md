---
title: Azure connector
description: Let agents use Azure as identities in your own tenant. No Azure secret is stored anywhere; the machine gets short-lived tokens.
section: Using repose
parent: connectors
order: 14.23
---

*The connector shows **Not set up yet** until you finish step 4.*

Nothing secret is stored. Each scope is an identity in your tenant that trusts repose, and while a grant lives, the machine gets short-lived tokens that act as that identity.

## Connect

1. For each scope, make an app registration or a user-assigned managed identity, and give it the roles that scope should have.
2. Connect Azure with your tenant id.

   ::: tabs
   === Dashboard
   **Connectors** → **Add a connector** → **Azure**
   === CLI
   ```
   $ repose connectors add azure --input tenant_id=TENANT_ID
   ```
   :::

3. The connector's page shows the `az` commands that add a federated credential to each identity. Run them, or add the same in the Azure portal.
4. Under **Manage** → **Change details**, paste each identity's client id, then select **Check now**. A new federated credential takes a few minutes to work.

## Scopes

`viewer` and `editor`, each acting as its own identity with its own roles. A `viewer` grant can't act as the `editor` identity.

## What the agents see

- The Azure SDKs use the grant: the Azure environment variables are set on the machine.
- Microsoft's [Azure MCP Server](https://github.com/microsoft/mcp).

With two Azure connectors, the one marked **Default for command-line tools** sets the environment.
