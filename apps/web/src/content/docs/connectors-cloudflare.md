---
title: Cloudflare connector
search_title: Cloudflare access for Claude Code with expiring tokens
description: Let agents use Cloudflare with a token repose makes for each grant, narrowed to its scope, kept outside the machine and deleted when the grant ends.
section: Using repose
parent: connectors
order: 14.22
---

You give repose one Cloudflare token that can create tokens. It is as strong as an account owner's key. For each grant, repose makes a new token narrowed to the grant's scope and deletes it when the grant ends. Neither token enters the machine: repose adds the grant's token to each call on the way out.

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

An agent can ask for less: `read` or `edit` of one product, `workers`, `pages`, `kv`, `d1`, `r2` or `dns`, and DNS of one zone, like `dns:edit:example.com`. Several join with commas.

## What the agents see

- Cloudflare's API, its own [MCP server](https://github.com/cloudflare/mcp) and `wrangler`, all with the grant's token. A script calls the API at `$CLOUDFLARE_API_BASE_URL`.
- `wrangler tail`, `wrangler dev --remote` and R2's S3 endpoint don't work yet.

With two Cloudflare connectors, the one marked **Default for command-line tools** sets the environment.
