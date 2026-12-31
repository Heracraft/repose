---
title: Grafana connector
search_title: Connect Claude Code to Grafana with expiring tokens
description: Let agents query and change Grafana with a service account token repose makes for each grant and deletes when it ends.
section: Using repose
parent: connectors
order: 14.26
---

## Connect

1. In Grafana, under **Administration** → **Service accounts**, make a service account with the Admin role and add a token to it.

::: tabs
=== Dashboard
**Connectors** → **Add a connector** → **Grafana**

- Paste your Grafana address and that token.
=== CLI
```
$ repose connectors add grafana --url https://grafana.example
```
:::

The token must be able to make service accounts and their tokens. Your Grafana must be on a public `https://` address with a certificate from a public authority.

## Scopes

`viewer` and `editor`. On the first grant of each, repose makes a service account for it: `repose-viewer` or `repose-editor`. To use service accounts you already have, put their ids under **More options**.

## What the agents see

[`mcp-grafana`](https://github.com/grafana/mcp-grafana), with a token that lasts as long as the grant.
