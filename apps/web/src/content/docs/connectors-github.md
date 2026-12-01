---
title: GitHub connector
description: Let a project's agents reach the repositories you pick through repose's GitHub App, with tokens that last an hour and leave your own gh login alone.
section: Using repose
parent: connectors
order: 14.21
---

The GitHub connector uses repose's GitHub App. You install it on your GitHub account, or on an organisation you own, and pick the repositories. While a machine has a grant, it gets an installation token that lasts an hour; repose makes a new one ten minutes before each hour ends and revokes every one when the grant ends.

## Connect

1. On the dashboard, open **Settings**, **Connectors**, **GitHub**, and select **Install on GitHub**.
2. On GitHub, pick the account or organisation and the repositories, and approve.

GitHub sends you back to the dashboard. Repose connects the installation only when the GitHub account you signed in with owns it: it is that account's own installation, or that account is an owner of the organisation. Seeing an organisation's repositories as a member is not enough. One installation belongs to one repose account.

For an organisation, repose checks before each new token that the account that connected it is still an owner there. If it isn't, the connector shows as broken and no token is made; another owner of the organisation can then connect the installation on their own repose account, which replaces it. Reading the organisation's owners needs the app's **Members: read** permission: when GitHub asks an owner to approve the app's new permissions, approve them.

Tokens reach the installation's repositories that your GitHub account reaches, at most 500. To add or remove repositories, open the connector's page, select **Change repositories**, and sign in again when GitHub asks, so repose reads your access again.

An organisation on Copilot Business or Enterprise must allow **MCP servers in Copilot** for the MCP server to answer.

The connector can't be added with `repose connectors add`: only GitHub's install shows the installation is yours.

## Scopes

| Scope | The token may | git |
|---|---|---|
| `viewer` | Read code, issues, pull requests and Actions runs | Your own `gh` login, as before |
| `editor` | Push code and workflow files, and open and change issues and pull requests, in the repositories you can push to | The App's token for those repositories, your `gh` login for the rest |

## What the agents see

- An MCP server named `github`, which is GitHub's own [remote MCP server](https://github.com/github/github-mcp-server), reached from the machine with the installation token.
- With an `editor` grant, git over `https://github.com` uses the installation token for the repositories it may push to, read fresh at each call; for every other repository git uses your own `gh` login.
- No `GH_TOKEN`. `gh` keeps using the login `repose` copied from your laptop.

The token is at `/run/repose/connectors/github/token`; with an `editor` grant, `/run/repose/connectors/github/repositories` lists the repositories git uses it for. Both go when the grant ends.

Running `gh auth login` or `gh auth setup-git` on the machine rewrites your git config so that only `gh` answers for GitHub; the connector's token is then not used by git until you remove those lines from `~/.gitconfig`. With `credential.helper store` set, git saves the token to `~/.git-credentials`, where it stops working within the hour.

If you uninstall the App, or remove a permission it needs, the connector shows as broken; install it again from its page. An `editor` grant is refused when you can push to none of the installation's repositories.
