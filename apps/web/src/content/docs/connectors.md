---
title: Connectors
description: Connect a provider once. Agents use it only with a short-lived grant you approve, and your long-lived keys never enter the machine.
section: Using repose
order: 14.2
---

A connector connects a provider to your agents, once per account. Agents use it through its API, MCP server or CLI. It works only while the machine has a **grant**: short-lived permission, narrowed to one scope. An agent asks for a grant, you approve.

For a value your agents read as an environment variable, such as an API key, use a [secret](/docs/secrets).

Your long-lived keys never enter the machine.

- **API providers** (Coolify, Grafana, Cloudflare): the token stays sealed outside the machine and is swapped into each call on the way out.
- **Providers that make tokens** (GitHub): each grant gets its own token, narrowed to the scope you approve, deleted when the grant ends.
- **Clouds** (AWS, Azure, Google Cloud): nothing is stored. Your cloud trusts repose. AWS calls are signed outside the machine; Azure and Google Cloud machines get credentials that last an hour.

## Connect a provider

::: tabs
=== Dashboard
**Connectors** → **Add a connector** → pick the provider.

- Follow the steps on the page.
- The page checks the connection before it saves it.
=== CLI
```
$ repose connectors add coolify --url https://coolify.example
```
:::

Set up each provider:

- [GitHub](/docs/connectors-github)
- [Cloudflare](/docs/connectors-cloudflare)
- [AWS](/docs/connectors-aws)
- [Azure](/docs/connectors-azure)
- [Google Cloud](/docs/connectors-gcp)
- [Coolify](/docs/connectors-coolify)
- [Grafana](/docs/connectors-grafana)

<a id="aws"></a>Every project can ask for a grant, unless you narrow the connector to a list of projects on its page. To connect two accounts at one provider, give each its own name.

## Grants

An agent asks:

```
$ repose-ask --grant coolify "deploy the fix for issue 812"
```

- You get the question on your channels: connector, scope, project, how long, and the agent's reason. **Grant** or **Deny** with one tap.
- A grant lasts 1 hour by default, 24 hours at most.
- Cloud `editor` scopes can spend money and delete across the account, so they are approved on the dashboard only.
- The agent can use the connector from its next call. No restart.

Grant without being asked:

::: tabs
=== Dashboard
**Projects** → your project → **Connectors** → **Grant…**
=== CLI
```
$ repose connectors grant grafana --scope viewer --for 8h
```
:::

A grant ends when its time runs out, when you revoke it (**Revoke** on the connector's page, or `repose connectors revoke NAME`), when the machine stops or is restored, or when the connector is removed.

A **standing grant** is given at every start and renewed while the machine runs, without asking. An agent that a trigger starts at 3 a.m. has it. Set one under **Connectors** → the connector → **Standing grants**.

## How agents use it

Your own MCP server of the same name wins.

<a id="from-a-script"></a>A script on the machine reaches an API provider at `http://127.0.0.1:9228/NAME/`. repose adds the token.

## When a call fails

The agent reads what to do next, in place of the provider's error. For example, with no grant:

```text
This machine has no grant for the coolify connector.
Ask for one: repose-ask --grant coolify "<why>"
```

When a provider refuses a token, the connector shows as broken and you get one notification. Replace the token on the connector's page.

## Limits

- Coolify, Grafana, Cloudflare and AWS connectors don't work yet on machines on a Mac you own.
- Coolify and Grafana must be on a public `https://` address.
