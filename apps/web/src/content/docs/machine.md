---
title: The machine
description: What's installed, installing more, your laptop's tools, ports, the browser, base updates and changing the size.
section: Using repose
order: 12
---

Each project gets its own virtual machine running Ubuntu 24.04, with its own kernel, disk, memory and Docker, isolated from your laptop and every other project, so agents can run with full permissions safely. You log in as `dev`, with `sudo` and no password. Your home directory survives a stop and is in every snapshot.

| Size    | Cores | Up to | Memory | Disk  |
| ------- | ----- | ----- | ------ | ----- |
| `tiny`  | 0.5   | 2     | 2 GB   | 10 GB |
| `small` | 1     | 4     | 4 GB   | 20 GB |
| `large` | 2     | 6     | 8 GB   | 40 GB |
| `xl`    | 4     | 8     | 16 GB  | 80 GB |

- **Cores** are always yours. **Up to** is what a machine may use while the server has idle cores.
- `tiny` drives a browser, calls APIs and writes documents. `small` runs an agent on a codebase. `large` and `xl` are for builds, test suites and several agents at once.
- On [your own hardware](/docs/own-hardware), there are no sizes: machines share the host's memory.

## What's installed

- **Agents:** [Claude Code, Codex CLI, opencode, Gemini CLI, Antigravity CLI and pi](/docs/agents).
- **Languages:** Node.js 24 with npm, pnpm and yarn, Python 3.12 with uv, Go, and rustup (run `rustup default stable` once).
- **Build tools:** gcc, make, cmake, pkg-config and the common libraries, so native modules and gems build.
- **Containers:** Docker with `docker compose`, without `sudo`.
- **Browser:** Chromium, which [the agents drive](#browser).
- **Everyday tools:** git, gh, tmux, jq, ripgrep, fzf, neovim, direnv, [mise](https://mise.jdx.dev), sqlite3, `psql`, and more.

Python packages go in a virtual environment (`uv venv`). There is no system-wide pip.

## Installing more

Install with the tools any Ubuntu machine has, or ask the agent to:

```
sudo apt-get update && sudo apt-get install -y ffmpeg
mise use -g node@20
npm i -g tsx
uv tool install httpie
```

What you install with `apt-get` is installed again after a [base update](#base-updates). What goes in your home directory stays as it is.

## Your laptop's tools come along

`repose run` installs, in the background, the tools you have globally on your laptop (npm, pnpm, bun, go, cargo, uv and pipx) and the commands your project's scripts call, at your laptop's versions. A Node, Ruby or Java version your project pins becomes the default. Only names and versions travel, never files from your laptop.

A [temporary](/docs/lifecycle#temporary-machines) or `tiny` machine installs none of them. To see the list without installing anything:

```
$ repose scan
```

## The project's dev environment

Agents, `repose exec` and your own shells start in the checkout's environment: what its `.envrc` sets, and the versions pinned in `mise.toml`, `.tool-versions`, `.nvmrc` and the like. repose allows the `.envrc` the first time an agent starts there.

## Scheduled jobs

The machine has no cron. To start an agent on a schedule, use a [schedule trigger](/docs/triggers#on-a-schedule). For a script, ask the agent for a systemd user timer. The timer wakes a [resting](/docs/lifecycle#paused-and-frozen-machines) machine when it fires.

## Ports

While you're attached, every port a program on the machine listens on appears on your laptop's `localhost` within a second. Cookies and OAuth redirects work as they do locally. If the port is taken on your laptop, the next free one is used, and tmux says which.

To forward one port without attaching:

```
$ repose open 3000
```

To show a running app to someone, open a quick tunnel. Anyone with the URL reaches it:

```
cloudflared tunnel --url http://localhost:3000
```

A [rest](/docs/lifecycle#paused-and-frozen-machines) can end the tunnel.

<a id="keeping-a-machine-awake"></a>To keep a machine awake, so it never rests: **Projects** → your project → **Config** → **Never pause this machine**.

### Your laptop's ports on the machine

To let the machine reach a port on your laptop while you're attached, such as adb or Ollama, list it in `~/.config/repose/config.toml`:

```toml
[forward]
reverse = [5037, 11434]
```

**Everything on the machine, agents included, reaches a lent port as a program on your laptop would.** Lend a database only with a password, and adb only with no phone plugged in.

## Browser

Every agent has its own Chromium: it navigates, fills forms, takes screenshots and keeps its logins.

To watch it, or to use it yourself for a captcha or a passkey:

::: tabs
=== CLI
```
$ repose browser
```
=== Dashboard
**Projects** → your project → **Browser**
:::

The agents use whatever you log into there.

### Use your own Chrome

For a job that needs your logged-in browser, [lend the agents your laptop's Chrome](/docs/your-chrome).

## Network

The machine reaches the internet within [the network limits](/docs/limits#network). Nothing on the internet reaches the machine; the only ways in are SSH through repose and [webhook routes](/docs/webhooks).

## Memory and disk

When the machine runs out of memory, the kernel ends the largest process, usually a runaway test or dev server. Your agents and terminals go last. If it keeps happening, [give the machine more memory](#changing-the-size).

repose warns when the disk is 90 percent full. Grow it:

::: tabs
=== Dashboard
**Projects** → your project → **Machine** → **Resize…**
=== CLI
```
$ repose resize 80G
```
:::

A disk can't shrink.

## Seeing what the machine is doing

**Projects** → your project → **Usage**

- Charts of CPU, memory and time spent waiting for a core, over the last hour, day or week.
- The busiest processes of that time, by name.

## Base updates

<a id="revisions-and-base-updates"></a>A new base (Ubuntu updates, the agents, the tools, the kernel) comes most weeks. Your machine takes it when it restarts. The project's page shows when one is waiting. To restart now:

::: tabs
=== Dashboard
**Projects** → your project → **Config** → **Restart**
=== CLI
```
$ repose stop --no-snapshot todo-app && repose start todo-app
```
:::

To keep a project on its base: **Projects** → your project → **Config** → **Hold base updates**. A held project misses what new bases add.

A new base keeps your home directory and Docker's images, containers and volumes, and reinstalls what you installed with `apt-get`. Everything else starts clean.

<a id="databases"></a>A database installed with `apt-get` loses its data at a base update. Run it in Docker instead:

```
docker run -d --name postgres --restart unless-stopped \
  -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD=dev \
  -v pg:/var/lib/postgresql/data postgres:17
```

<a id="older-machines"></a>Projects made before the Ubuntu base run NixOS and keep working as before until they are migrated.

## Changing the size

::: tabs
=== Dashboard
**Projects** → your project → **Machine** → **Resize…** → **Size** → **Change size**
=== CLI
```
$ repose resize --size xl
```
:::

- A running machine is stopped, without a snapshot, and started again at the new size. Let running work finish first.
- The disk and everything on it stay.
