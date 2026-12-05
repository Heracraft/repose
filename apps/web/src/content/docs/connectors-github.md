---
title: GitHub connector
description: Machines use GitHub as you, through repose's GitHub App. Each machine reaches its own repository, and more when you approve.
section: Using repose
parent: connectors
order: 14.21
---

With repose's GitHub App, your machines use GitHub as you. Each machine gets its own short-lived token for its own repository. Nothing is copied from your laptop.

Connecting the app switches your account from your laptop's `gh` login to the app ([what the machines use for GitHub](/docs/secrets#what-the-machines-use-for-github)).

## Connect

**Connectors** → **Add a connector** → **GitHub** → **Install on GitHub**

- On GitHub, pick your account or organisation and the repositories, and approve.
- One `github` connector covers your personal account and every organisation where you install the repose app. After installing the app on another organisation or creating a new repository, select **Refresh** on the connector page (or run `repose connectors check github`) to sync it.
- For an organisation, an owner installs the app once. Then each member connects it on their own repose account.

## What each machine reaches

- Start a machine with `repose run` in a checkout of a GitHub repository, and it can read and push to that repository without asking you: for its first hour, then whenever an agent asks. To turn this off: **Connectors** → **GitHub access**.
- By default, grants on that machine reach only its checkout repository. To reach another repository, an agent asks for it by name (`repose-ask --grant github --scope repo:edit:owner/repo`), which widens the grant only after you approve.
- On a machine with no GitHub repository, an agent asks for a grant (`repose-ask --grant github`). Once you approve, it reaches every repository the app reaches.
- A machine pushes only where you can push. To add or remove repositories, use **Change repositories** on the connector's page.

## Scopes

| Scope | The token may |
|---|---|
| `viewer` | Read code, issues, pull requests and Actions runs |
| `editor` | Push code and workflow files, and open and change issues and pull requests |
| `repo:read:owner/repo` | Read a specific repository (comma-separated to widen across repositories) |
| `repo:edit:owner/repo` | Push and manage issues/PRs on a specific repository (comma-separated to widen) |

## What the agents see

- `git` and `gh` use the app's token, and GitHub's MCP server is there too. SSH remotes work too.
- The token is short-lived, in memory only, never in snapshots, and revoked when the grant ends.
- A `GH_TOKEN` secret you stored stays off the machine.

Don't run `gh auth login` on the machine: repose writes over it.

GitHub ends the app's sign-in after 6 months, or when you revoke the app. The connector then shows as broken: select **Sign in to GitHub** on its page.
