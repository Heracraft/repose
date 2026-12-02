---
title: GitHub connector
description: Machines use GitHub as you, through repose's GitHub App. Each machine reaches its own repository, and more when you allow it.
section: Using repose
parent: connectors
order: 14.21
---

With repose's GitHub App, your machines use GitHub as you. Commits, pull requests and comments are yours, marked with the app's badge. Nothing is copied from your laptop.

Your account uses one way to reach GitHub at a time: your laptop's `gh` login, this app, or neither ([what the machines use for GitHub](/docs/secrets#what-the-machines-use-for-github)). Connecting the app switches your account to it. Pick another under **GitHub access** on **Connectors**.

## Connect

1. On the dashboard, open **Connectors**, **GitHub**, and select **Install on GitHub**.
2. On GitHub, pick the account or organisation and the repositories, and approve.

GitHub sends you back to the dashboard, signed in. Your GitHub account must see the installation. For an organisation, an owner installs the app once; then every member can connect it on their own repose account. Each member's machines reach only what that member can reach.

An organisation on Copilot Business or Enterprise must allow **MCP servers in Copilot** for the MCP server to answer.

The connector can't be added with `repose connectors add`: only GitHub's install signs you in.

## What each machine reaches

| Machine | Reaches, without asking |
|---|---|
| From `repose run` in a checkout of a GitHub repository | That repository: read and push |
| With no GitHub repository (made on the dashboard) | Nothing |
| From a checkout the app doesn't reach | Nothing |

An agent asks with `repose-ask --grant github`. A grant reaches the machine's own repository; on a machine with no GitHub repository it reaches every repository the app reaches, and the question says how many. When the grant ends, the machine has what it had before.

A machine pushes only where you can push. To add or remove repositories, open the connector's page and select **Change repositories**.

## Scopes

| Scope | The token may |
|---|---|
| `viewer` | Read code, issues, pull requests and Actions runs |
| `editor` | Push code and workflow files, and open and change issues and pull requests |

## What the agents see

- `git` and `gh` use the app's token. `git@github.com:` remotes go over HTTPS.
- An MCP server named `github`: GitHub's own [remote MCP server](https://github.com/github/github-mcp-server).
- A `GH_TOKEN` secret you stored earlier stays off the machine.

The token is at `/run/repose/connectors/github/token`, in memory only, never in snapshots. `~/.config/gh/hosts.yml` links to a file beside it, and repose adds `version: "1"` to `~/.config/gh/config.yml` so `gh` reads it. Each token lasts up to 8 hours; repose makes the next one before it ends and revokes it when the grant ends.

Don't run `gh auth login` on the machine: repose writes over it with the next token.

## When it stops working

The connector shows as broken, and machines lose GitHub, when:

- GitHub's sign-in ends: after 6 months, or when you revoke the app in your GitHub settings. Select **Sign in to GitHub** on the connector's page.
- You uninstall the app, or remove a permission it needs. Install it again from the connector's page.

Disconnecting your last GitHub connector leaves your account on neither. Pick **Your gh login** under **GitHub access** on **Connectors** to copy it again.
