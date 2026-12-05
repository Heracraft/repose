---
title: T3 Code on your machine
description: Add the machine to T3 Code over SSH and run Claude Code and Codex threads on it.
section: Tutorials
order: 25
status: experimental
---

[T3 Code](https://github.com/pingdotgg/t3code) is an open-source app that runs coding agents as threads, each with its diff and its own worktree. On a repose machine, the threads run the machine's Claude Code and Codex, with your logins.

## Add the machine to T3 Code

1. On the computer T3 Code runs on, [install](/docs/install) the repose CLI and run `repose login`, once.
2. In T3 Code, **Settings** → **Environments** → **Add environment** → **SSH**. Host: `todo-app.repose`.
3. Add the checkout as a project: `/home/dev/todo-app`.
4. Start a thread.

A stopped machine doesn't start when T3 Code connects. Start it: **Projects** → your project → **Start**, or `repose start todo-app`.

We haven't tested this route in the app yet, so we don't know whether threads keep going after you close the laptop.

## From a browser

Run T3 Code's server as a service on the machine. Its threads keep going after you close the laptop.

1. Install the service:

   ```
   ssh todo-app.repose 'npx -y t3@latest service install'
   ```

2. Open http://localhost:3773. While you're attached, the port is already on your laptop. If you aren't, keep this running:

   ```
   repose open 3773 --project todo-app
   ```

3. Get a pairing link, and open it on the laptop before it expires:

   ```
   ssh todo-app.repose 'npx -y t3@latest pair'
   ```

To reach it from your phone, use T3 Code's own T3 Connect.

## Things worth knowing

- **Claude Code doesn't ask.** It runs in [`bypassPermissions` mode](/docs/agents#permissions), whatever T3 Code's approval settings say.
- **The agents update with the machine.** Ignore T3 Code's "Updates available" notice for Claude and Codex.
- **`repose status` doesn't list T3 Code's threads.** A machine whose agents all run in T3 Code, with no SSH session open, can read as [unused](/docs/lifecycle).
- **Uninstall** with `ssh todo-app.repose 'npx -y t3@latest uninstall'`. It keeps your projects and threads.

## When it doesn't work

**The desktop app can't connect.** Check that `ssh todo-app.repose true` works in a terminal. T3 Code uses the same `ssh`.

**The page doesn't load.** Check the service: `ssh todo-app.repose 'systemctl --user status t3code'`, and that `repose open 3773` is still running.
