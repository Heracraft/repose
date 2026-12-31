---
title: Troubleshooting
search_title: Fix repose login, sync and SSH problems
description: The problems you're most likely to hit and what fixes each one.
section: Reference
order: 41
---

Add `-v` to any command for more detail. Its request IDs are what support looks up.

## Logging in and connecting

**`repose version update` says `the signature on checksums.txt of v0.1.N does not verify`.** You have v0.1.82 or older, and repose changed the key it signs releases with after v0.1.82. Run the installer once: `curl -fsSL https://repose.run/install.sh | sh`. `repose version update` works again after that.

**`Host key verification failed`, or `Certificate invalid: name is not a listed principal`.** Delete `~/.ssh/repose/known_hosts`. The next repose command writes it again.

**`ssh todo-app.repose` says `Could not resolve hostname`.** ssh isn't reading the file repose writes ([when it doesn't connect](/docs/ssh-and-editors#when-it-doesnt-connect)).

**`ssh todo-app.repose` or `git fetch repose` says `Permission denied`.** After `todo-app is stopped`, run `repose start todo-app`; otherwise `repose login`.

**`repose gateway: certificate not valid for this project`.** Run `repose ssh todo-app` once. Plain `ssh` and your editor then connect.

**Your editor can't connect to `todo-app.repose`.** Run `ssh todo-app.repose true` in a terminal. It fails the same way, with the reason.

**`kex_exchange_identification: Connection closed by remote host`.** Your address opened too many connections at once, or failed to log in many times. Wait a minute, or 10 minutes after failed logins.

**`todo-app did not answer in 15 s.`** Stop it, then start it (**Stop** and **Start** on its page, or `repose stop todo-app` and `repose start todo-app`).

## Machine state

**A machine stopped and you didn't stop it.** Its server restarted, or its host ran out of memory. `repose events todo-app` says which. Start it (**Start**, or `repose start todo-app`).

**`repose ls` shows `running not answering`.** The machine is hung: its memory is full, or a program took every core. Restart it (**Restart** on its page, or `repose start todo-app`). What was in its memory is lost; its disk is kept.

**`todo-app is in an error state: ...`.** Start it (**Start**, or `repose start todo-app`) to try again. `repose logs todo-app --kind console` shows what the machine printed while it booted.

**`error while loading shared libraries`** from a program you built on the machine. A [base update](/docs/machine) brought newer libraries. Build the program again.

**`Could not create todo-app: no host with capacity`.** repose's servers are full. Once room opens, start it (**Start**, or `repose start todo-app`).

**`repose is full right now`.** Every seat is taken, and you are on the [waitlist](/docs/limits#when-repose-is-full).

## Your own hardware

**A Mac install stopped** (`Repose did not install`, or `Repose for this Mac did not install`). Fix the cause, then run the command the failure printed, `repose host add --join-file ~/.config/repose/join-NAME`. To start over, run `repose host rm NAME`.

**A host stays `waiting`.** It needs outbound UDP 51820 and TCP 443. Read its log: `journalctl -u hostd` on a Linux machine, `/Library/Logs/repose/hostd.log` on a Mac. After 24 hours, run `repose host rm home-server`, then `repose host add`.

**A host is `offline`.** It is off, asleep or off the network, or hostd stopped. If it is gone, run `repose host rm home-server` ([taking it off](/docs/own-hardware#taking-it-off)). If it returns, run that on a Mac, or the printed uninstall line on Linux.

**A machine `can't open websites`.** Open one on its host. If that fails, fix its DNS or connection.

**`is out of disk space`.** Stopping a machine frees no disk. Delete files inside a machine and run `sudo fstrim -a` there, `repose rm` a machine you don't need, or run the installer again with a larger `--size` ([where the disks go](/docs/own-hardware#where-your-machines-disks-go)).

**A notification says your machine hangs.** Run `repose restart todo-app`; programs in it end.

**A machine's disk is read-only, or the kernel asks for e2fsck.** Your host's disk filled while it ran. `repose restart todo-app` checks and repairs the disk before the machine boots.

**Machines on your Mac started cold after a restart.** Only a [restart through repose](/docs/own-hardware#restart-a-mac) keeps their memory.

**Your own hardware trial or plan ended.** repose snapshotted and stopped your machines, and deleted nothing. Choose a plan on **Billing**, then start each machine.

## Sync

**`Not synced: the machine changed 2 files that your laptop changed too`.** Commit or move those files on the machine, or run `repose sync --stash-machine`.

**`Not synced: you and the machine's main both changed 1 file since the last sync`.** The agent committed a change to a file you changed too. Commit or stash your changes, run `git fetch repose && git merge repose/main` on your laptop, then run `repose sync` again.

**`Commits on the machine that were on no branch are on its branch kept-...`.** An older repose left the machine on no branch, and the agent committed there. `git fetch repose` brings that branch here as `repose/kept-...`; merge it like any other.

Once your branch holds a `kept-` branch's commits, the next sync deletes that branch on the machine. It leaves branches you or the agent made.

**`You had not changed README.md since the last sync, so the machine keeps the agent's commit of it`.** The agent committed a change to a file your last sync wrote. Your laptop still has the older copy. Run `git fetch repose && git merge repose/main` to take the agent's version, after you commit or stash your own changes.

**`git fetch repose` fails because there is no `repose` remote.** Run `repose run` or `repose attach` in the checkout.

**`git push repose` fails with `this remote is fetch-only`.** `repose sync` sends your work to the machine.

**`Not sent: web/node_modules`.** Dependencies and build caches never travel. Run your install command on the machine.

**`Skipped video.mp4: over 100 MB`.** Large untracked files don't travel. Commit what matters, or add it to `.gitignore`.

## On the machine

**A tool from the project's `.envrc` is missing.** Run `direnv allow` once in your own shell. Agents and `repose exec` have it allowed already.

**A package is missing after a base update.** What you installed with `apt-get` comes back a minute after the first start. Anything else outside `/home/dev` starts clean: install it again.

**Your plan counts more disk than `df` shows.** Deleted files count until the daily trim. `sudo fstrim /home/dev` does it now.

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

Post a bug or an idea on the [feedback board](https://repose.fider.io). Sign in with your repose account. Posts are public: leave out secrets, tokens and private code.
