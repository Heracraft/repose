---
title: Connectors
search_title: Scoped, temporary cloud access for coding agents
description: Connect a provider once. Agents use it only with a short-lived grant you approve, and your long-lived keys never enter the machine.
section: Using repose
order: 14.2
---

A connector connects a provider to your agents, once per account. Agents use it through its API, MCP server or CLI. It works only while the machine has a **grant**: short-lived permission, narrowed to one scope. An agent asks for a grant, you approve.

For a value your agents read as an environment variable, such as an API key, use a [secret](/docs/secrets).

Your long-lived keys never enter the machine.

- **API providers** (Coolify, Grafana, Cloudflare): the token stays sealed outside the machine and is swapped into each call on the way out.
- **Providers that make tokens** (GitHub): each grant gets its own token, narrowed to the scope you approve, deleted when the grant ends. The token stays outside the machine and is swapped into each call on the way out.
- **Clouds** (AWS, Azure, Google Cloud): nothing is stored. Your cloud trusts repose. AWS and Azure calls are authenticated outside the machine; Google Cloud machines get credentials that last an hour.

## Connect a provider

::: tabs
=== Dashboard
**Connectors** → **Add a connector** → **Connect** beside the provider.

- For a second account at a provider you already use, such as a work Coolify beside a personal one, choose **Connect another** beside it, or on a connector's own page.
- Follow the steps on the page.
- You save the connection only once repose has checked it.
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
- **Deny** answers that one question. Tell the agent to try again, and its next ask reaches you at once.
- You answer a grant ask with **Grant** or **Deny** only. A "go ahead" you type to the agent leaves the ask open.
- Agents on one machine can ask you for 5 grants a minute. You never see a sixth: `repose-ask` prints how many seconds to wait and exits 9.
- A grant lasts 1 hour by default, 24 hours at most.
- Agents ask for the narrowest scope a step needs, like `repo:edit:owner/repo` or `pages:edit,dns:edit:example.com`, and ask again to widen. Each connector's page lists its scopes.
- Cloud `editor` scopes can spend money and delete across the account, so they are approved on the dashboard only.
- The agent can use the connector from its next call. No restart.

### More time

An agent that needs the grant for longer asks again with a longer `--for`:

```
$ repose-ask --grant aws --for 24h "finish the migration"
```

- If the machine's grant already lasts that long, to within a tenth of the time asked, the agent hears so at once and nobody asks you.
- Otherwise you get the question, with the grant the machine has and when it ends. Tap **Grant** to replace it with the new one, or **Deny** to keep it until its end.
- An ask without `--scope` keeps the scope the machine has.

To give an agent more time without a question, turn on auto-extend for the connector:

```
$ repose connectors set aws --auto-extend on
```

- An agent that asks for more time at the scope its machine has gets it, up to 24 hours. You get a notice.
- An ask for a wider scope still waits for your answer.
- Auto-extend is off until you turn it on.

### Auto-approve safe reads

Approve safe read-only narrow scopes on AWS, Azure, Cloudflare, or GitHub without waking you:

::: tabs
=== Dashboard
Turn on **Auto-approve safe reads** when adding a connector, or later under **Connectors** → the connector → **Approvals**.
=== CLI
```
$ repose connectors add aws --auto-read
$ repose connectors set aws --auto-read on
```
:::

- Auto-read approves narrow `:read` scopes for infrastructure metadata, observability, billing, DNS, container registries, and GitHub repositories. It logs a quiet `grant_auto_read` event without sending a channel notification.
- Auto-read never approves presets (`viewer`, `editor`), any `:edit` scope, secret-value readers, or services whose reads expose stored data or runtime secrets: AWS `s3`, `s3config`, `dynamodb`, `sqs`, `ssm`, `kinesis`, `opensearch`, `athena`, `lambda`, `apigateway`, `ecs`, `codebuild`, `stepfunctions`, `amplify`; Azure `storage`; Cloudflare `kv`, `d1`, `r2`.
- Adding a safe `:read` scope onto a live narrow `:edit` or sensitive-read grant while auto-extend is off caps the combined grant at the live grant's expiry. On GitHub, mixed `:edit` plus `:read` unions and live presets always ask so write permissions never expand to another repository.
- Auto-read is off until you turn it on.

Grant without being asked:

::: tabs
=== Dashboard
**Connectors** → the connector → **Grant…** → pick the project, one of the connector's scopes, and how long.
=== CLI
```
$ repose connectors grant grafana --scope viewer --for 8h
```
:::

You can grant a running project only. A new grant replaces the one the project's machine holds for that connector.

A grant ends when its time runs out, when you revoke it (**Revoke…** on the connector's page or the project's page, or `repose connectors revoke NAME`), when the machine stops or is restored, or when the connector is removed.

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

When a provider refuses a call, repose checks the connector's token. If the token fails that check, the connector shows as broken and you get one notification. Replace the token on the connector's page.

## Limits

- Coolify and Grafana must be on a public `https://` address.
