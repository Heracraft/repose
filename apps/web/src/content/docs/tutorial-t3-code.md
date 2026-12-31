---
title: T3 Code on a remote machine
search_title: Run T3 Code on a remote server over SSH
description: Run T3 Code's threads on a Linux machine that stays up. Connect the desktop app over SSH, a phone through T3 Connect, or a browser.
section: Tutorials
order: 25
---

[T3 Code](https://github.com/pingdotgg/t3code) runs Claude Code, Codex and other agents as threads. On your laptop, the threads stop when the laptop sleeps. On a repose machine they keep working, and each project has a virtual machine of its own.

We ran these steps with T3 Code 0.1.18 on 30 December 2026.

## Make the machine

```
curl -fsSL https://repose.run/install.sh | sh
repose login
cd ~/code/todo-app
repose run
```

`repose run` copies the folder to the machine, uncommitted work included, and attaches you. Claude Code and Codex are installed. Type `claude` and log in, once. The first week is [free](/docs/billing#the-free-week).

Your computer's SSH now knows the machine as `todo-app.repose`.

## Connect the desktop app over SSH

1. In T3 Code, open **Settings** → **Environments** → **Add environment** → **SSH**.
2. **SSH host or alias**: `todo-app.repose`. Leave **Username** and **Port** empty, then press **Add environment**.
3. Add the project `/home/dev/todo-app` and start a thread.

T3 Code installs its server on the machine the first time. The server and its threads keep running after you quit the app, and the app finds them when you open it again.

If the machine is stopped, start it with `repose start todo-app` before you connect.

## Use it from your phone

Install T3 Code on the machine as a service:

```
ssh -t todo-app.repose
curl -fsSL https://t3.codes/install.sh | sh
t3 up
```

When `t3 up` asks what to allow, tick **T3 Connect**. Open the sign-in link it prints. Sign in to the same account in T3 Code's phone app, and the machine is in its list.

## Use it in a browser

1. Install the service without T3 Connect:

   ```
   ssh todo-app.repose
   curl -fsSL https://t3.codes/install.sh | sh
   t3 service install
   ```

2. Open http://localhost:3773 on your laptop. While you're attached, the port is already there. If you aren't, keep this running:

   ```
   repose open 3773 --project todo-app
   ```

3. Run `t3 pair` on the machine and open the link it prints. It expires in 5 minutes.

## T3 Connect commands

Run these on the machine.

| Command | What it does |
| --- | --- |
| `t3 up` | Installs the service and asks how your other devices reach it. |
| `t3 connect` | Signs in and turns on T3 Connect. |
| `t3 connect --for you@example.com` | Asks a device already signed in to that account to add this machine. |
| `t3 connect link --publish-only` | Sends thread activity to your phone and opens no tunnel. You reach the machine another way, such as Tailscale. |
| `t3 pair` | Prints a one-time link and QR code for one device. |
| `t3 status` | Shows the service and what can reach it. |
| `t3 connect unlink` | Turns T3 Connect off and keeps the sign-in. |

## Threads in their own worktree

Two threads in one folder edit the same files. From a shell on the machine, start a thread in a new worktree, based on a branch you name:

```
t3 thread start --worktree main \
  --provider claudeAgent --model claude-opus-5-5 \
  ~/todo-app "fix the login test"
```

For projects that shouldn't share anything, give each its own machine: `repose run` in the other folder.

## What to know

- **Claude Code doesn't ask.** It runs in [`bypassPermissions` mode](/docs/agents#permissions), whatever T3 Code's approval settings say.
- **The machine stays up while a thread works.** `repose ps` lists the thread's agent as `working`. After 15 minutes with no agent working and nobody connected, the machine [pauses](/docs/lifecycle#paused-and-frozen-machines).
- **Wake a paused machine before you open T3 Connect.** The desktop app's SSH connection wakes it, and so does opening the project on the dashboard's Workspace.
- **The agents update with the machine.** Ignore T3 Code's "Updates available" notice for Claude and Codex.
- **Uninstall** with `t3 uninstall`. It keeps your projects and threads.

## When it doesn't work

**The desktop app can't connect.** Check that `ssh todo-app.repose true` works in a terminal. T3 Code uses the same `ssh`.

**The page doesn't load.** Run `t3 service status` on the machine, and check that `repose open 3773` is still running.
