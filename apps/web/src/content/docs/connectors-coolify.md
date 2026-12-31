---
title: Coolify connector
search_title: Deploy to Coolify from Claude Code and other agents
description: Let agents deploy and read your Coolify through its own MCP server. The token stays sealed outside the machine.
section: Using repose
parent: connectors
order: 14.25
---

## Connect

1. In Coolify, under **Settings** → **Advanced**, turn on API access and **API and MCP**. Check that MCP is on for your team.
2. Under **Keys & Tokens** → **API Tokens**, make a token with the permissions agents should have.

::: tabs
=== Dashboard
**Connectors** → **Add a connector** → **Coolify**

- Paste your Coolify address and the token.
=== CLI
```
$ repose connectors add coolify --url https://coolify.example
```
:::

## Scope

One scope, `full`: everything the token allows. For a read-only grant and a deploy grant, connect two tokens as two connectors, such as `coolify-read` and `coolify`.

## What the agents see

Coolify's own MCP server, at `https://<your Coolify>/mcp`. Without MCP on in Coolify, agents use the API instead.
