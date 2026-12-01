---
title: Connectors
description: Connect a service once for your account, and let agents use it when you allow, without your long-lived keys on the machine.
section: Using repose
order: 14.2
---

A connector is one provider account, connected once for your whole repose account. Agents on a project's machine use it through an MCP server of the same name, command-line tools, or both. It works while that machine has a **grant**: permission for one project's machine to use one connector, at one scope, until a time. An agent asks for a grant with `repose-ask --grant`; you can also give one yourself.

Your long-lived keys never reach the machine. A Coolify or Grafana token stays sealed: the machine holds a copy only repose's connector proxy can open, and the proxy adds it to each request. GitHub and Cloudflare give each machine its own short-lived token. AWS, Azure and Google Cloud store nothing: your cloud trusts repose as an identity provider, and the machine gets credentials that last an hour.

## Connect a provider

On the dashboard, open **Settings**, **Connectors**, and pick the provider. The page lists the steps and checks the connection before it saves it. From your laptop:

```
$ repose connectors add coolify --url https://coolify.example
Coolify token: ****************************************
Connected coolify (Coolify).
```

The token is asked for, or read from a pipe; it is never an argument. The name is the provider's unless you give one (`repose connectors add coolify coolify-read`). It is also the MCP server's name on every machine, so two accounts at one provider need two names. A name is 2 to 32 lower-case letters, digits and dashes, starting with a letter, and can't be one repose uses (`playwright`, `chrome-devtools`, `repose-agents`, `sync`, `run`, `status`, `hold`, `help`, `relay`).

A connector belongs to the account. Every project can ask for a grant of it unless you narrow it to a list of projects on its dashboard page; a project left off the list doesn't see it at all.

### Coolify

1. In Coolify, under **Settings**, **Advanced**, turn on API access and **API and MCP**.
2. Check that MCP is on for your team.
3. Under **Keys & Tokens**, **API Tokens**, make a token with the permissions agents should have.
4. Paste the address and the token.

Agents get Coolify's own MCP server, at `https://<your Coolify>/mcp`. Its one scope is `full`, everything the token allows: for a read-only grant and a deploy grant, connect two tokens as two connectors, such as `coolify-read` and `coolify`. A token that can write lets agents reach files on your Coolify servers, through host bind mounts.

A Coolify without MCP on still works: the connector's page says "Turn on MCP in Coolify for tools", agents get no `coolify` MCP server, and a machine with a grant reaches Coolify's API at `$COOLIFY_URL/api/v1/...`, which adds the token on the way. The next check after you turn MCP on adds the server.

### Grafana

1. In Grafana, under **Administration**, **Service accounts**, make a service account with the Admin role and add a token to it.
2. Paste the address and that token. The check refuses a token that cannot make service accounts and their tokens, and names the permission it lacks.

On the first grant of each scope, repose makes a service account for it in your Grafana: `repose-viewer` with the Viewer role, `repose-editor` with the Editor role; if one by that name exists with that role, repose uses it. To use service accounts you already have, put their ids under **More options**.

Your Grafana must be on a public `https://` address with a certificate from a public authority. For each grant, repose makes a token on the scope's service account that lasts as long as the grant, and deletes it when the grant ends. Agents get [`mcp-grafana`](https://github.com/grafana/mcp-grafana): its tools are listed before any grant, and it starts on the machine when a grant arrives (a 17 MB download the first time), sending every Grafana request through the connector proxy.

The scopes are `viewer` and `editor`.

### AWS

1. Connect AWS first, with no roles: the roles trust the connector's id, which it gets now. Until step 3 it shows **Not set up yet**.
2. On the connector's page, download the CloudFormation template and create a stack from it in your AWS account (**Upload a template file**). The stack makes an identity provider for `https://id.repose.run` and one IAM role per scope, each trusting only its own scope.
3. When the stack is complete, open its **Outputs** tab, copy the two role ARNs, and paste them in step 4 on the connector's page (or `--input viewer_role_arn=...`). A new role is sometimes refused for a few seconds: the ARNs are kept, and **Check again** tries them.

Nothing secret is stored. While a grant lives, the machine gets a token from repose's identity provider every 30 minutes, and AWS exchanges it for the scope's role, whose own maximum session sets how long its credentials last. A `viewer` token can't assume the `editor` role.

On the machine, `AWS_ROLE_ARN`, `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_SESSION_NAME` and `AWS_REGION` are set, so the AWS SDKs and the `aws` CLI use the grant. The `aws` CLI isn't installed: run it with `uvx --from awscli aws`, or install it with `uv tool install awscli`. Agents get the [AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md) through AWS's signing proxy, which starts on the machine when a grant arrives and signs as the grant's role, never with AWS keys of your own. In a shell, a secret named `AWS_ACCESS_KEY_ID` comes before the grant, as it does for any AWS tool.

The scopes are `viewer` and `editor`. When the account has two AWS connectors, only the one marked **Default for command-line tools** on its dashboard page sets the environment; the other works through its MCP server.

### Other providers

- [GitHub](/docs/connectors-github)
- [Cloudflare](/docs/connectors-cloudflare)
- [Azure](/docs/connectors-azure)
- [Google Cloud](/docs/connectors-gcp)

## Grants

An agent asks:

```
$ repose-ask --grant coolify "deploy the fix for issue 812"
repose-ask: this machine has the coolify connector until 18:00
```

`--scope` picks one of the connector's scopes (the first unless given) and `--for` how long: 4 hours unless given, 24 hours at most. You get the question on your channels. It opens with what is asked: the connector, the scope, the project and for how long; the agent's reason follows. **Grant** and **Deny** answer it with one tap. AWS, Azure and Google Cloud's `editor` scopes can spend money and delete across the whole account, so they show **Deny** and **Approve on the dashboard**, which opens that question on the dashboard. `repose-ask` returns once the machine has the grant, and the connector's tools work from the agent's next call, with no restart. It exits 8 when the project has no connector of that name; its other exit codes are a [question's](/docs/notifications#agents-can-message-you-and-ask-questions).

You can grant unasked, on the project's page or from your laptop:

```
$ repose connectors grant grafana --scope viewer --for 8h
todo-app may use grafana (viewer) until 18:00.
```

A grant ends when its time ends, when you revoke it (`repose connectors revoke grafana`), at `repose stop`, and when the project is restored or removed or the connector is disconnected. A **standing grant**, set on the connector's dashboard page for one project and one scope, is given at every start and renewed before it ends while the machine runs, without asking, so an agent a trigger starts at 3 a.m. has it. Leaving the project off the connector's project list pauses its standing grant until you tick it back.

A live grant lets any process on the machine use the connector, within its scope, until it ends, and never widen the scope. A Coolify or Grafana grant never puts the token on the machine. A GitHub or Cloudflare grant does: a token made for that grant, which ends with it, and which a process could copy until then.

## What the agents see

Each connector the project may use is an MCP server in every agent, with or without a grant: Claude Code, Codex, Gemini CLI, Antigravity CLI, opencode and pi. Its tools are listed from a copy repose keeps, so an agent starts without waiting on your provider. Antigravity CLI names it `repose-mcp_NAME`, so its permission rules name that; every other agent names it `NAME`. Every connector's tools take room in every agent's context; narrowing a connector to the projects that need it is how to save it. An agent that's already running sees a connector you just connected after you restart it.

Your own MCP server of the same name wins: one in a checkout's `.mcp.json`, one you added to an agent on the machine, or one copied from your laptop. A server copied from your laptop whose address is the MCP address of exactly one of your connectors runs through that connector instead, under your laptop's name, without the laptop's headers or their secrets.

[`repose mcp list`](/docs/cli#repose-mcp-list-project) shows each connector as from `repose`, with one of these states:

| State | Meaning |
|---|---|
| `no grant` | Calls answer how to ask for one |
| `grant pending` | The grant is being set up |
| `grant ends 18:00 UTC` | Calls work until then |
| `broken: replace it at https://repose.run/settings/connectors` | The provider refused the token |
| `yours wins: laptop` | Your server of the same name is used instead; also `the checkout's .mcp.json` or `claude's own config` |
| `through connector github` | On your own server's row: it was adopted |
| `not on this host` | The machine's host can't reach the connector proxy |

## From a script

A script on the machine reaches a Coolify or Grafana connector's API at `http://127.0.0.1:9228/NAME/`, and the connector proxy adds the token:

```
$ curl -s http://127.0.0.1:9228/coolify/api/v1/applications
```

Never put a token in such a request: anything you send in `Authorization` or `Cookie` is dropped. OAuth sign-in addresses (`/.well-known/...`, `/authorize`, `/token`, `/register`) answer 404 there, so no agent or tool starts a sign-in of its own against a connector.

## When a call fails

An agent reads one of these in place of the provider's own error. On the HTTP path a script gets the same text as `{"error": CODE, "message": TEXT}`, with HTTP 403 or 502.

| Code | What the agent reads |
|---|---|
| `no_grant` | This machine has no grant for the coolify connector. Ask for one: repose-ask --grant coolify "<why>" |
| `grant_pending` | The grant for the coolify connector is being set up. Try again in a minute. |
| `connector_broken` | The coolify connector's token stopped working. The account owner can replace it at https://repose.run/settings/connectors. |
| `grant_ended` | The grant for the coolify connector ended. Ask again: repose-ask --grant coolify "<why>" |
| `proxy_unreachable` | The connector proxy did not answer. Try again in a minute. |
| `upstream_unreachable` | dash.example.com did not answer. |
| `not_on_this_host` | The coolify connector does not work on machines on this host yet. |
| `forbidden` | The coolify connector refused this request: it is not allowed, or the connector's token was just replaced or removed. |
| `upstream_error` | dash.example.com answered with an error. Try again later. |
| (no longer available) | This project can no longer use the coolify connector. |
| (AWS refused the role's trust) | AWS refused the viewer role. Check that its trust policy names https://id.repose.run and this connector's viewer scope. |
| (AWS refused the request) | AWS refused this request: the grant's role does not allow it, or its credentials just expired. Try once more; if it fails again, it is not allowed. |

An agent behind Grafana's or AWS's server on the machine reads the same lines in place of the server's own. Any other failure reads `The coolify connector could not do this. Try again in a minute.`

When a provider refuses a token, the connector shows as broken on the dashboard and you get one notification. Replace the token on the connector's page, or run its check again once the provider is back.

## Limits

- A grant lasts 4 hours unless asked otherwise, 24 hours at most. A machine has one open grant question per connector: a second ask waits on the first one's answer, and one asked while you already have an open question for that connector from this project exits 7.
- If your git config stores credentials (`credential.helper store`), git on the machine also saves a GitHub connector's token in `~/.git-credentials`. It stops working when its grant ends.
- Coolify and Grafana connectors don't work on machines on a Mac you own yet: they show `not on this host`. AWS works there.
- Your Coolify or Grafana address must be `https://`, reachable from the internet, and not a private address.
- Where each token is kept is in [Secrets and security](/docs/secrets#connectors).
