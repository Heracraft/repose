---
title: GitHub connector
search_title: Per-repo GitHub access for Claude Code and Codex
description: Machines use GitHub as you, through repose's GitHub App. Each machine reaches its own repository, and more when you approve.
section: Using repose
parent: connectors
order: 14.21
---

With repose's GitHub App, your machines use GitHub as you. Each machine reaches its own repository, with a short-lived token that stays on repose's servers. Nothing is copied from your laptop.

Connecting the app switches your account from your laptop's `gh` login to the app ([what the machines use for GitHub](/docs/secrets#what-the-machines-use-for-github)).

## Connect

**Connectors** → **Add a connector** → **GitHub** → **Install on GitHub**

- On GitHub, pick your account or organisation and the repositories, and approve.
- One `github` connector covers your personal account and every organisation where you install the repose app. After installing the app on another organisation or creating a new repository, select **Refresh** on the connector page (or run `repose connectors check github`) to sync it.
- For an organisation, an owner installs the app once. Then each member connects it on their own repose account.

## What each machine reaches

- Start a machine with `repose run` in a checkout of a GitHub repository, or with `repose run --repo owner/repo` from anywhere, and it can read and push to that repository without asking you: for its first hour, then whenever an agent asks. To turn this off: **Connectors** → **GitHub access**.
- By default, grants on that machine reach only its checkout repository. To reach another repository, an agent asks for it by name (`repose-ask --grant github --scope repo:edit:owner/repo`), which widens the grant only after you approve. If you have not given the app that repository, or the agent has the name wrong, repose refuses the ask without asking you, and the agent reads why.
- On a machine with no GitHub repository, an agent asks for a grant (`repose-ask --grant github`). Once you approve, it reaches every repository the app reaches.
- A machine pushes only where you can push. To add or remove repositories, use **Change repositories** on the connector's page.

## Scopes

| Scope | The token may |
|---|---|
| `viewer` | Read code, issues, pull requests and Actions runs |
| `editor` | Push code and workflow files, and open and change issues and pull requests |
| `repo:read:owner/repo` | Read a specific repository (comma-separated to widen across repositories) |
| `repo:edit:owner/repo` | Push and manage issues/PRs on a specific repository (comma-separated to widen) |
| `actions:read:owner/repo` | Read Actions workflow runs and logs on a specific repository |
| `actions:edit:owner/repo` | Trigger, rerun, and cancel Actions workflow runs on a specific repository |

## What the agents see

- Agents use `git`, `gh` and GitHub's MCP server as usual. repose's connector proxy adds the token to each request on its way to GitHub, so the token never reaches the machine. `gh auth status` shows a placeholder.
- SSH remotes (`git@github.com:owner/repo`) go over HTTPS the same way. The checkout's `origin` is HTTPS.
- One grant can reach your account and several organisations. A request about one of them uses that organisation's token.
- An agent can clone a public repository outside the grant. For a private one, `git` stops and prints the `repose-ask` line that asks you for it.
- The token is short-lived and revoked when the grant ends.
- A machine on an older base keeps the token in memory, out of snapshots, until it moves to the current base.
- A `GH_TOKEN` secret you stored stays off the machine.
- `gh auth token` prints the placeholder `repose-connector`, so a tool that reads the token itself gets nothing it can use. For the GitHub API, call `gh api` instead. For GitHub's package registries (`ghcr.io`, `npm.pkg.github.com`), store a token with the package scopes as a secret under its own name, such as `GHCR_TOKEN`, and log in with it.

Don't run `gh auth login` on the machine: repose writes over it.

GitHub ends the app's sign-in after 6 months, or when you revoke the app. The connector then shows as broken: select **Sign in to GitHub** on its page.
