---
title: SSH and editors
search_title: Connect VS Code, Cursor or Claude Desktop over SSH
description: Every project is an SSH host. Open it in VS Code, Cursor, Zed, Claude Desktop or JetBrains, while your SSH keys stay on your laptop.
section: Using repose
order: 10.5
---

## Every project is an SSH host

After `repose login`, each of your projects is an SSH host called `<project>.repose`. Anything that uses your `ssh` reaches it: `scp`, `rsync`, git and editors.

```
ssh todo-app.repose
scp todo-app.repose:todo-app/report.html .
rsync -a todo-app.repose:todo-app/dist/ ./dist/
```

- Plain `ssh` lands outside tmux, so what you start there ends with the connection. `repose attach` puts you with the agents.
- Plain `ssh` doesn't start a stopped machine. `repose ssh` does.
- Your SSH keys stay on your laptop. repose connects with a key of its own, and your ssh-agent is never forwarded.

## VS Code, Cursor and Zed

```
repose code todo-app
repose code --editor zed todo-app
```

By hand: point **Remote - SSH** at `todo-app.repose`.

## JetBrains Gateway

Run `ssh todo-app.repose true` before you connect, and again when Gateway drops the connection. Then connect to host `todo-app.repose`, authenticating from your OpenSSH config.

## Claude Desktop

```
$ repose code --editor claude todo-app
```

The session runs on the machine, in its checkout, in Desktop's Code tab.

- The computer Desktop runs on needs the repose CLI and `repose login`, once ([Install](/docs/install)).
- Desktop v2.110.0 or later, on macOS or Linux.
- A Desktop session can stop soon after Desktop disconnects. For work that must run overnight, use `repose run -p`.

## Other apps

T3 Code and the Codex app connect to `todo-app.repose` over SSH. Like Claude Desktop, they need the repose CLI and `repose login` on their computer. We haven't tested the Codex app with repose yet.

- **T3 Code:** **Settings** → **Environments** → **Add environment** → **SSH**. [T3 Code on a remote machine](/docs/tutorial-t3-code).
- **Codex app:** **Settings** → **Connections**. If the machine isn't listed, add the line `Host todo-app.repose` to `~/.ssh/config`.

## Direct LAN and VPN connections

When your laptop shares a local network or VPN (such as Tailscale or WireGuard) with a [host you own](/docs/own-hardware), SSH, `repose attach`, `repose open`, `repose cp`, `repose code`, and Repose Desktop connect to the host on private port `22220`. Away from that network, they fall back to `ssh.repose.run`.

- The host binds private and VPN addresses, never public IP addresses.
- Set `REPOSE_SSH_DIRECT=off` to route through `ssh.repose.run`.
- If the host loses its connection to the repose API for more than an hour, direct SSH refuses new connections until the host reconnects.

## When it doesn't connect

`Could not resolve hostname todo-app.repose` means ssh isn't reading repose's config. Move the line `Include ~/.ssh/repose/config` above the first `Host` or `Match` line in `~/.ssh/config`.

## Windows

Inside WSL, with the CLI [installed in WSL](/docs/install), `ssh`, `scp`, `rsync`, git and `repose code` with an editor inside WSL work. An editor or app installed on Windows itself, Claude Desktop included, can't reach a project yet.
