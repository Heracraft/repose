---
title: Cloudflare connector
description: Let agents use Cloudflare with a token repose makes for each grant, narrowed to its scope and deleted when the grant ends.
section: Using repose
parent: connectors
order: 14.22
---

You give repose one Cloudflare token that can create tokens. That token is as strong as an account owner's key. It stays sealed outside the machine. For each grant, repose makes a new token narrowed to the grant's scope, puts it on the machine, and deletes it when the grant ends.

## Connect

1. In Cloudflare, under **Manage Account** → **Account API Tokens**, create a token with the **Account API Tokens Edit** permission. Don't add a client IP filter.
2. Give repose your account id and that token.

   ::: tabs
   === Dashboard
   **Connectors** → **Add a connector** → **Cloudflare**
   === CLI
   ```
   $ repose connectors add cloudflare --input account_id=0123abcd
   ```
   :::

## Scopes

| Scope | The token may |
|---|---|
| `viewer` | Read Workers, Pages, KV, D1, R2 and the DNS of every zone in the account |
| `editor` | Deploy Workers and Pages, and change KV, D1, R2 and the DNS of every zone in the account |

## What the agents see

- `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` are set on the machine, so `wrangler` uses the grant.
- Cloudflare's own [MCP server](https://github.com/cloudflare/mcp), with the grant's token.

With two Cloudflare connectors, the one marked **Default for command-line tools** sets the environment.
