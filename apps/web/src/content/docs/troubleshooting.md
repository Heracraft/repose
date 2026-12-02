---
title: Troubleshooting
description: The problems you're most likely to hit and what fixes each one.
section: Reference
order: 41
---

Add `-v` to any command for more detail. Its request IDs are what support looks up.

## Logging in and connecting

**`Host key verification failed`, or `Certificate invalid: name is not a listed principal`.** Delete `~/.ssh/repose/known_hosts`. The next repose command writes it again.

**`ssh todo-app.repose` says `Could not resolve hostname`.** ssh isn't reading the file repose writes ([when it doesn't connect](/docs/ssh-and-editors#when-it-doesnt-connect)).

**`ssh todo-app.repose` says `Permission denied`.** Run `repose login`, then connect again.

**`repose gateway: certificate not valid for this project`.** Run `repose ssh todo-app` once. Plain `ssh` and your editor then connect.

**Your editor can't connect to `todo-app.repose`.** Run `ssh todo-app.repose true` in a terminal. It fails the same way, with the reason.

**`kex_exchange_identification: Connection closed by remote host`.** Your address opened too many connections at once, or failed to log in many times. Wait a minute, or 10 minutes after failed logins.

**`todo-app did not answer in 15 s.`** Stop it, then start it (**Stop** and **Start** on its page, or `repose stop todo-app` and `repose start todo-app`).

## Machine state

**A machine stopped and you didn't stop it.** Its server restarted, or its host ran out of memory. `repose events todo-app` says which. Start it (**Start** on its page, or `repose start todo-app`).

**`repose ls` shows `running not answering`.** The machine is hung: its memory is full, or a program took every core. Restart it (**Restart** on its page, or `repose start todo-app`). What was in its memory is lost; its disk is kept.

**`todo-app is in an error state: ...`.** Start it (**Start** on its page, or `repose start todo-app`) to try again. `repose logs todo-app --kind console` shows what the machine printed while it booted.

**`error while loading shared libraries`** from a program you built on the machine. A [base update](/docs/machine) brought newer libraries. Build the program again.

**`Could not create todo-app: no host with capacity`.** repose's servers are full. Once there is room, start it (**Start** on its page, or `repose start todo-app`).

**`repose is full right now`.** Every seat is taken, and you are on the [waitlist](/docs/limits#when-repose-is-full).

## Your own hardware

**A Mac install stopped** (`Repose for this Mac did not install`, or `sudo did not install`). Fix the cause, then run the command the failure printed, `repose host add --join-file ~/.config/repose/join-NAME`. To start over, run `repose host rm NAME`.

**A host stays `waiting`.** It needs outbound UDP 51820 and TCP 443. Read its log: `journalctl -u hostd` on a Linux box, `/Library/Logs/repose/hostd.log` on a Mac. After 24 hours, run `repose host rm box`, then `repose host add`.

**A host is `offline`.** It is off, asleep or off the network, or hostd stopped. If it is gone for good, run `repose host rm box`, then `repose rm` each machine that was on it ([taking it off](/docs/own-hardware#taking-it-off)).

**`is out of disk space`.** Stopping a machine frees no disk. `repose rm` a machine you don't need.

**Machines on your Mac started cold after a restart.** Only a [restart through repose](/docs/own-hardware#restart-a-mac) keeps their memory.

**Your own hardware trial or plan ended.** Your machines were snapshotted and stopped, and nothing was deleted. Choose a plan on **Billing**, then start each machine.

## Sync

**`Not synced: the machine changed 2 files that your laptop changed too`.** Commit or move those files on the machine, or run `repose sync --stash-machine`.

**`The machine's main has commits that could not be merged with yours`.** Run `git fetch repose`, merge `repose/main` on your laptop, then `repose sync` again.

**`git fetch repose` fails because there is no `repose` remote.** Run `repose run` or `repose attach` in the checkout.

**`git push repose` fails with `this remote is fetch-only`.** `repose sync` sends your work to the machine.

**`Not sent: web/node_modules`.** Dependencies and build caches never travel. Run your install command on the machine.

**`Skipped video.mp4: over 100 MB`.** Large untracked files don't travel. Commit what matters, or add it to `.gitignore`.

## On the machine

**A tool from the project's `.envrc` is missing.** Run `direnv allow` once in your own shell. Agents and `repose exec` have it allowed already.

**A package is missing after a base update.** What you installed with `apt-get` comes back a minute after the first start. Anything else outside `/home/dev` starts clean: install it again.

**Your plan counts more disk than `df` shows.** Deleted files count until the daily trim. `sudo fstrim /home/dev` does it now.

**A tool from your laptop didn't arrive.** The next `repose run` names it. `repose scan` shows whether the CLI saw it.

**Processes get killed, or the machine is slow.** It ran out of memory. Stop what you don't need, or [give the machine more memory](/docs/machine).

**A secret isn't in a program's environment.** Programs read their environment when they start. Restart the program or the agent.

## Agents

**An agent seems stuck.** Attach and look. It is usually waiting on a [permission prompt](/docs/agents#permissions).

**A pasted image didn't attach.**

- On Linux, install `wl-clipboard` or `xclip`.
- Over SSH there is no clipboard to read. Run `repose` on the computer you copied the image on.
- Under WSL, `Ctrl+V` reads the Linux clipboard, not the Windows one.

**`Ctrl+V` pasted instead of starting a block select in vim.** While you are attached, `Ctrl+V` pastes. Use `Ctrl+Q` for block select.

## Ports

**Your dev server isn't on your laptop's `localhost`.** Ports forward only while you are attached. `repose open 3000` forwards one without attaching.

**`localhost:5173` answers, but it's your laptop's server.** That port was taken, so repose used the next free one and printed it. Use that port.

## Notifications

**Nothing arrives.** Send a test. It shows which channel failed, and why.

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Send test**
=== CLI
```
$ repose notify test
```
:::

## Something else

Post a bug or an idea on the [feedback board](https://repose.fider.io). Sign in with your repose account. Posts are public, so leave out secrets, tokens and private code.
