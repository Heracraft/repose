---
title: Projects and lifecycle
search_title: Stop, freeze, snapshot and restore an agent's machine
description: Stop and start a machine, undo with snapshots, destroy and bring back, and make temporary machines.
section: Using repose
order: 17
---

A project is one machine plus its disk, snapshots and secrets. Nothing an agent does is final: snapshots undo it, and a destroyed project comes back within 30 days.

The first `repose run` in a checkout creates the project. After that, any checkout of the same repository, on any laptop you're logged in on, finds it. From anywhere else, name it: `repose attach todo-app`.

## Make a project

::: tabs
=== CLI
```
$ repose run
```
=== Dashboard
**Projects** → **New project** → **Create**

- **Options** sets the size, the agent, how long to keep it and the repository.
- The machine starts empty. `repose sync` sends your checkout, matching by repository or asking when the folder shares the machine's name.
:::

## See what's running

::: tabs
=== CLI
```
$ repose ls
$ repose status todo-app
```
=== Dashboard
**Projects**
:::

<a id="states"></a>A project is `creating`, `building`, `starting`, `running`, `stopping`, `stopped`, `restoring`, `destroying`, `destroyed` or `error`. `repose status` says what went wrong in `error`.

## Stop and start

::: tabs
=== CLI
```
$ repose stop todo-app
$ repose start todo-app
```
=== Dashboard
**Projects** → your project → **Stop** or **Start**
:::

- A stop ends every process on the machine. It asks first when an agent is working or waiting on you.
- If the machine doesn't shut down when asked, repose cuts its power and notifies you. You may lose files it wrote in the last seconds.
- A stop takes a snapshot. Untick **Snapshot on stop**, or pass `--no-snapshot`, to stop faster without one.
- The disk stays, and your plan's memory is free at once. A stopped project still counts toward your plan's disk.
- At the next start, each agent's window opens again with its conversation. `repose run`, `attach` and `ssh` start a stopped machine too.
- A machine in `error` comes back with **Restart** or `repose start`.

## Snapshots

On repose's servers, repose snapshots active machines every 4 hours, 10 minutes into rest after work (at least 1 hour apart), and on stop.

::: tabs
=== Dashboard
**Projects** → your project → **Snapshots** → **Create snapshot**
=== CLI
```
$ repose snapshots create
```
:::

- Fleet projects keep up to 6 snapshots from the last 24 hours, 1 per UTC day for 7 days, and the newest past 7 days.
- A snapshot holds your home directory, checkout and Docker data, excluding secrets and your Claude Code login.
- On [your own host](/docs/own-hardware#snapshots-stay-on-its-disk), snapshots run each night and on stop, keeping 2 for 7 days on disk. Set an S3 or R2 bucket (`repose host storage set`) for off-site checkpoints, 7-day retention, and dead-host recovery.

### Restore a snapshot

::: tabs
=== Dashboard
**Projects** → your project → **Snapshots** → **Restore…** on a snapshot

- **Restore** writes it over the project. Stop the project first, then type its name.
- **Restore as new** makes a new project and leaves this one alone.
=== CLI
```
$ repose stop todo-app
$ repose snapshots restore todo-app SNAPSHOT_ID
$ repose snapshots restore SNAPSHOT_ID --as todo-app-old
```
:::

A restore into a new project brings neither the project's own secrets nor its triggers. In the CLI, `repose snapshots restore --as` names each one when it ends.

Restoring over the project loses changes since the snapshot. Stopping with a snapshot lets you undo it; `repose stop --no-snapshot` does not.

## Paused and frozen machines

A machine never rests while an agent is working. Once nobody is using it for about 15 minutes (no SSH session, no attached terminal, every agent finished or waiting on you), it rests:

- **Paused**: its cores stop and its memory stays.
- **Frozen**: after an hour paused, its memory is saved to disk, encrypted.

On a Linux host of your own without a TPM chip, machines stay paused until you [turn freezing on](/docs/secrets#frozen-machines-on-your-own-linux-server).

repose keeps a machine paused when its host lacks disk space or a save would take over a minute, retrying after 10 minutes.

`repose status` tells you why a paused machine has not frozen. `repose events` lists it too.

Nothing ends. A paused machine resumes and a frozen one thaws with every process still there. A paused machine counts against your plan's memory; a frozen one does not. Freeze a running machine on demand with `repose freeze` or from Workspace.

To thaw a frozen machine or start a stopped one, you need room in your plan. When other machines fill your plan, `repose run`, `repose start`, the dashboard, and Workspace offer to freeze one and open the target. If freezing fails, that machine stays intact and you can stop it instead.

Anything that reaches the machine brings it back: an attach, SSH, a forwarded port, a webhook, a scheduled job. A far server can give up on a connection while the machine is frozen. Your agents and tools then get an error at the thaw and retry.

If a host is short on free memory during a thaw, repose freezes eligible paused neighbors first or asks you to retry (`host_busy`).

When a frozen machine doesn't wake, repose keeps its saved memory and notifies you. Each wake tries again. `repose restart` starts it without that memory.

<a id="unused-machines"></a>repose never stops an active or paused machine for you. After 24 hours with no SSH session, no attached terminal and no agent working, `repose ls`, the dashboard and one notification say it is unused. Until you freeze or stop it, it counts against your plan's memory.

On repose's servers, repose snapshots and stops a machine frozen for 14 days.

## When a machine crashes

repose restarts it at once; what it held in memory is lost. After three crashes in 10 minutes you get a notification, and repose then tries every 10 minutes. It keeps its place in your plan until you stop it. On a Linux host, a machine you shut down from inside stays down.

## When a machine's server restarts

After a server restart your machine comes back as it was; open connections drop.

## Destroy and restore

::: tabs
=== Dashboard
**Projects** → your project → **Destroy todo-app…**, then type the name
=== CLI
```
$ repose rm todo-app
```
:::

- A final snapshot is kept for 30 days.
- The project's [webhook routes](/docs/webhooks) go with it, and a restore doesn't bring them back.
- A restore drops the project's own [secrets](/docs/secrets) and [triggers](/docs/triggers); `repose restore` names each. Account [secrets](/docs/secrets#secrets-for-every-project) reach every restored machine.

Bring it back within 30 days, running, with its size and git remote:

::: tabs
=== Dashboard
**Projects** → **Recently destroyed** → **Restore…**
=== CLI
```
$ repose ls --destroyed
$ repose restore todo-app
```
:::

### Start over with a fresh machine

```
$ repose rm -y
$ repose run
```

`repose run` waits for the destroy to finish, then makes a new machine with the same name.

## A second machine for the same repository

```
$ repose run todo-app-experiment
```

It gets your checkout, uncommitted work included. Commands in the checkout still mean the original. Its work comes back with `git fetch todo-app-experiment`.

In a folder with no git remote, `repose run` makes a machine named after the folder, and later runs there use it. When a machine with that name already exists and has no checkout, `run` and `sync` ask to use it instead.

### From your home folder

Your home folder belongs to no machine. There, `repose run NAME` creates NAME or uses it, and syncs nothing.

## Temporary machines

A temporary machine is destroyed after 24 hours, or the time you give, from 10 minutes. Its snapshots go with it, and it can't be restored.

::: tabs
=== CLI
```
$ repose run --temp
$ repose run --temp 3h
```
=== Dashboard
**Projects** → **New project** → **Options** → **Keep it**
:::

- From a checkout it syncs as usual.
- It waits while you're attached or an agent is working.
- You get a notification an hour before the end.
- It gets no `repose` git remote. Fetch its work with `git fetch tmp-k3f9.repose:~/todo-app BRANCH`, where `todo-app` is your checkout's folder.

To keep it after all:

::: tabs
=== Dashboard
**Projects** → your project → **Details** → **Keep**
=== CLI
```
$ repose keep tmp-k3f9
```
:::

`repose keep tmp-k3f9 3h` keeps it temporary and moves its end to 3 hours from now.

## Logs and events

::: tabs
=== CLI
```
$ repose events
$ repose logs
```
=== Dashboard
**Projects** → your project → **Events**
:::
