---
title: Cloudflare connector
description: Let a project's agents use Cloudflare's MCP server and wrangler with a token repose makes for each grant and deletes when the grant ends.
section: Using repose
parent: connectors
order: 14.22
---

You give repose one Cloudflare token that may create tokens. Such a token can make tokens with any permission in the account, so treat it as an account owner's key: repose keeps it sealed and never sends it to a machine. For each grant, repose makes a new account token with the grant's scope that expires when the grant does, and deletes it when the grant ends.

## Connect

1. In the Cloudflare dashboard, under **Manage Account**, **Account API Tokens**, create a token with the **Account API Tokens Edit** permission. Don't add a client IP filter: Cloudflare's MCP server refuses filtered tokens.
2. On the dashboard, open **Settings**, **Connectors**, **Cloudflare**, and paste your account id and that token.

From your laptop:

```
$ repose connectors add cloudflare --input account_id=0123abcd
Cloudflare token: ****************************************
```

## Scopes

Every scope also gets **Account Resources : Read** when your account lists it, so Cloudflare's MCP server finds the account by itself; without it, agents pass the account id, which `CLOUDFLARE_ACCOUNT_ID` holds.

| Scope | The token may |
|---|---|
| `viewer` | Read Workers, Pages, KV, D1, R2 and the DNS of every zone in the account |
| `editor` | Deploy Workers and Pages, and change KV, D1, R2 and the DNS of every zone in the account |

## What the agents see

- An MCP server named `cloudflare`, which is Cloudflare's own [MCP server](https://github.com/cloudflare/mcp), reached from the machine with the grant's token.
- `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` in every shell, so `wrangler` uses the grant. The token changes only when a new grant starts.

When the account has two Cloudflare connectors, only the one marked **Default for command-line tools** on its dashboard page sets those variables; the other works through its MCP server.

If Cloudflare refuses the token you gave, the connector shows as broken; replace the token on its page.
