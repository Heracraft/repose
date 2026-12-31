---
title: Secrets and security
search_title: API keys and logins on a coding agent's machine
description: Store API keys for your agents, bring your laptop's logins along, and see what can reach what.
section: Using repose
order: 14.3
---

Use a [connector](/docs/connectors) first. For anything without one yet, such as an SMTP password or a database URL, store a secret. Missing a connector? [Ask for it or add it on GitHub](https://github.com/Heracraft/repose/issues/new).

A secret is the simpler, less safe fallback. Every agent on the machine reads it as an environment variable, and it stays there as a file any process can read until you remove it. It lives in memory and never in snapshots. While the machine is [frozen](/docs/lifecycle#paused-and-frozen-machines) or its server restarts, that memory is on the server's disk, encrypted.

## Store an API key

::: tabs
=== Dashboard
**Projects** → your project → **Config** → **Add secret**

- Paste the value, or **Load from file**.
=== CLI
```
$ repose secrets set STRIPE_SECRET_KEY
```
:::

- A running machine has it within seconds. A program that is already running, such as a dev server, keeps the old value until you restart it.
- Nothing shows a value again after you set it.
- `repose secrets import .env.local` stores every `NAME=VALUE` in a `.env` file.
- A value you set on the machine yourself, in an `.envrc` or a shell, wins over the secret.
- A secret with the name of a connector's variable wins over the connector.
- An agent that needs a secret you haven't set can [ask you for it](/docs/notifications#when-an-agent-asks-for-a-secret).

Removing a secret doesn't revoke the key: if a key leaked, revoke it with its provider.

## Secrets for every project

::: tabs
=== Dashboard
**Settings** → **Secrets** → **Add secret**
=== CLI
```
$ repose secrets set --global COOLIFY_BASE_URL
```
:::

Every project gets it, including the ones you create later. A project's own secret of the same name wins.

## Logins copied from your laptop

At each `repose run`, your laptop's logins for the GitHub CLI, Codex and opencode are copied to the machine over SSH. repose never stores them. They land on the machine's disk, so they are in its snapshots.

Never copied: SSH private keys, the Claude Code and Gemini logins (you log in on the machine), and the Vercel CLI's login, which reaches your whole Vercel account. For Vercel, run `vercel login` on the machine, or store a token scoped to one team as the `VERCEL_TOKEN` secret.

### What the machines use for GitHub

Your account uses one of these, for every laptop and project:

- **Your gh login**: copied at each run. Every repository you can reach.
- **Repose GitHub app**: acts as you. The project's own repository, and more when you approve it. The token stays outside the machine ([GitHub connector](/docs/connectors-github)).
- **Neither**: nothing on the machine can push to GitHub.

**Connectors** → **GitHub access**

`repose github status` shows which.

The first `repose run` on a laptop with a `gh` login asks which one, once.

### Choose what is copied

The logins, your gitignored `.env` files and your Claude Code MCP servers are copied until you turn them off. The choice is saved on your laptop.

```
$ repose secrets choose
```

`repose run` warns you if a `.env` file holds cloud keys for a provider with a [connector](/docs/connectors). Use `repose connectors` to keep long-lived keys off the machine, or run `repose secrets choose --off env` to stop copying `.env` files.

### Other git hosts

GitLab, Bitbucket and your own server have no login that repose copies. Store a token with write access as a secret, then tell git on the machine to use it:

```
$ repose secrets set GITLAB_TOKEN
```

```
git config --global credential.https://gitlab.com.helper \
  '!f() { echo username=oauth2; echo "password=$GITLAB_TOKEN"; }; f'
git config --global url.https://gitlab.com/.insteadOf git@gitlab.com:
```

Or make a deploy key on the machine with `ssh-keygen` and add it to that one repository with write access.

## Git and Claude Code settings

Your global git settings and gitignore are copied, without credential helpers, signing keys or anything that looks like a token. Commits made on the machine are unsigned. Your [Claude Code setup](/docs/agents) comes along too, with its credentials taken out.

## What an agent on the machine can reach

- **Everything on the machine**: your checkout, your `.env` files, your secrets and the copied logins. It has `sudo`.
- **The internet**, outbound, within the [network limits](/docs/limits).
- **Your git host**, with whatever credentials the machine has.
- **Not your other projects.** Each is a separate machine on its own network. Your account's secrets are shared on purpose.
- **Not your laptop**, unless you open a tunnel: a [Chrome bridge](/docs/your-chrome), `repose mcp forward`, or a reverse-forwarded port while you're attached.

## What repose stores

- Your account (GitHub login, email), and each project's name, git remote, size, state, configuration and build logs.
- Secrets, encrypted with a per-account data key wrapped by our cloud KMS (Azure Key Vault during our migration to AWS KMS).
- Connectors: names, addresses and role ARNs, and tokens sealed so that only the connector proxy on repose's servers can open them. Every grant, with who gave it.
- Once a minute, whether the machine runs, its CPU, memory, network and disk use, and the names of running processes (never their arguments or environment). Agent events, and the messages and questions agents send you, with your answers.

Never stored ([full list](/privacy)): your code, prompts, terminal contents, or files on the machine.

While a machine is frozen or its server restarts, its memory, secrets included, stays encrypted on that server. The server wraps each memory image key offline with our KMS public key bound to that host, and our control plane unwraps the key over mTLS when the machine thaws or restarts without storing the key or the memory image.

## Frozen machines on your own Linux server

An idle machine pauses, and after an hour its memory is saved to the server's disk, encrypted, and freed. Only the server's own key opens it, and repose never has that key.

- **With a TPM 2.0 chip**, the key is sealed to that chip. The disk alone doesn't open it; the whole server does.
- **Without one**, the key is on the same disk, so anyone with that disk can read what a frozen machine had in memory, secrets included. Machines there only pause until you turn freezing on.

::: tabs
=== Dashboard
**Hosts** → **Turn on freezing…**
=== CLI
```
$ repose host set box --freeze on
```
:::

- `--freeze off` keeps idle machines paused. Machines already frozen still thaw.
- A server set up by an older installer may lack a package. `repose status` says so; run the installer again.
- If the chip is cleared or replaced, a frozen machine's memory is lost. `repose stop` and `repose start` boot it from its disk.
- A machine stays paused while the disk under the pool has less than 10 GB to spare.

