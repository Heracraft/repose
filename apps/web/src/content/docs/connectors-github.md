---
title: GitHub connector
description: Let a project's agents reach the repositories you pick through repose's GitHub App, with tokens that last an hour and leave your own gh login alone.
section: Using repose
order: 14.21
---

The GitHub connector uses repose's GitHub App. You install it on your GitHub account or organisation and pick the repositories. While a machine has a grant, it gets an installation token for those repositories that lasts an hour; repose makes a new one ten minutes before each hour ends and revokes every one when the grant ends.

## Connect

1. On the dashboard, open **Settings**, **Connectors**, **GitHub**, and select **Install on GitHub**.
2. On GitHub, pick the account or organisation and the repositories, and approve.

GitHub sends you back to the dashboard, and repose checks that the GitHub account you signed in with can see that installation before it connects it. To add or remove repositories later, open the connector's page and select **Change repositories**.

An organisation on Copilot Business or Enterprise must allow **MCP servers in Copilot** for the MCP server to answer.

The connector can't be added with `repose connectors add`, because only GitHub's install flow proves the installation is yours.

## Scopes

| Scope | The token may |
|---|---|
| `viewer` | Read code, issues, pull requests and Actions runs |
| `editor` | Push code, and open and change issues and pull requests; read Actions runs |

## What the agents see

- An MCP server named `github`, which is GitHub's own [remote MCP server](https://github.com/github/github-mcp-server), reached from the machine with the installation token.
- git: for a repository in the installation, `git push`, `git pull` and `git clone` over `https://github.com` use the installation token, read fresh at each call. For every other repository, git uses your own `gh` login as before.
- No `GH_TOKEN`. `gh` keeps using the login `repose` copied from your laptop, so it still reaches every repository that login reaches.

The token is at `/run/repose/connectors/github/token`, and the repositories it reaches are listed in `/run/repose/connectors/github/repositories`. Both go when the grant ends.

## Limits

- A grant carries at most 1,000 repositories for git; the MCP server reaches everything the installation does.
- If you uninstall the App or remove a permission it needs, the connector shows as broken; install it again from its page.
