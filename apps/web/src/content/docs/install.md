---
title: Install
search_title: Install the repose CLI on macOS, Linux or WSL
description: Install the CLI, log in, update and uninstall.
section: Start here
order: 2
---

The CLI runs on Linux and macOS, x86-64 or ARM64. On Windows, install it inside WSL. It needs `git` and the OpenSSH client. For the native desktop app, see [Desktop app](/docs/desktop) or [repose.run/download](/download).

## Install

```
curl -fsSL https://repose.run/install.sh | sh
```

- It installs `~/.local/bin/repose` and adds that folder to your `PATH` in bash, zsh or fish if needed. Then open a new terminal, or run the line it prints.
- The script checks each release's signature and installs nothing if it doesn't match.

To install it for every user, in `/usr/local/bin`:

```
curl -fsSL https://repose.run/install.sh | sh -s -- --system
```

## Log in

```
repose login
```

You approve the sign-in in your browser, on `accounts.herakraft.co`, repose's login service. You stay logged in until `repose logout`. `repose login --status` shows the account.

## Set up by an agent

Paste this into the coding agent on your computer, in your project's folder:

```text
Set up repose for me.
Instructions: https://repose.run/docs/install#set-up-by-an-agent
Stop at any step that fails and tell me what it printed.

1. If `repose --version` fails, install it with
   `curl -fsSL https://repose.run/install.sh | sh`.
   It lands in ~/.local/bin.
2. Run `repose login --status`. If I am not logged in, run
   `repose login` in the background, show me the address and the
   code, and wait for me. If I have no plan, give me
   https://repose.run/billing and wait.
3. Only if I asked to run machines on this computer: run
   `repose host add` and do what it prints. Never use --join, never
   read the join-* files under ~/.config/repose, and never ask me to
   paste the dashboard's install line. Each of those holds a key.
   If sudo asks for my password, give me the command to run in my
   own terminal.
4. In this project's folder, never my home folder, run
   `repose run -d`. Without -d it attaches to a terminal and waits.
5. Tell me to run `repose attach NAME` in my own terminal, to log
   Claude Code in on the machine once.
```

The agent never sees a key.

The line that the dashboard's **Add a host** shows for a Linux machine carries a key. Paste it into a terminal, never into an agent.

## Shell completion

::: tabs
=== bash
```
echo 'source <(repose completion bash)' >> ~/.bashrc
```
You need the `bash-completion` package: `brew install bash-completion` on a Mac, `sudo apt install bash-completion` on Debian or Ubuntu.
=== zsh
```
repose completion zsh > "${fpath[1]}/_repose"
```
=== fish
```
repose completion fish \
  > ~/.config/fish/completions/repose.fish
```
:::

## Update

```
repose version update
```

- Your login and settings stay.
- If Homebrew, Nix or another package manager installed repose, update it there.
- If repose is in `/usr/local/bin`, run `sudo repose version update`.

## Uninstall

Stop or remove your projects first. They keep running on the server after the CLI is gone.

On a laptop:

```
repose logout --purge
rm ~/.local/bin/repose
```

`repose logout --purge` removes this laptop's login, SSH key and files, and revokes this laptop's SSH certificate. Your other devices stay logged in.

On a host you own (a Mac mini or Linux machine):

```
repose host rm NAME
repose logout --purge
rm ~/.local/bin/repose
```

`repose host rm NAME` takes the host off your account, removes repose on a Mac, and prints the root uninstall line on Linux ([remove a host](/docs/own-hardware#taking-it-off)). Use `repose host rm --local` to leave your account alone. Run `repose logout --purge` if signed in on the host, then delete the binary.
