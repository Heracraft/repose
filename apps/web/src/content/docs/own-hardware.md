---
title: Your own hardware
description: Run your projects on a Linux box or a Mac mini you own.
section: Start here
order: 3
---

Run your machines on a Linux box or a Mac mini you own. Only your projects run there, and everything else works the same: `repose run`, SSH, notifications, triggers and snapshots. The box dials out to repose, so you open no port.

Every plan includes any number of hosts of your own. The [Your own hardware plan](/docs/billing#your-own-hardware) is $10 a month for your hardware alone, with 14 days free and no card.

## What a Linux box needs

- x86_64 with `/dev/kvm`: bare metal, Intel or AMD. A virtual machine works only if its host passes virtualization through, and most cheap VPSes don't.
- Ubuntu 24.04, or Debian 12 or later.
- 16 GB of memory or more, and 40 GB free on the system disk or a whole empty disk. Your machines have no size: they share the whole box.
- Outbound UDP 51820 and TCP 443.
- A kernel with the fix for CVE-2026-99999. The installer checks.

## What a Mac needs

- Apple silicon and macOS 14 or later.
- 8 GB of memory or more, and 10 GB of free disk.
- A Mac that doesn't sleep. repose keeps it awake while machines run, but closing a MacBook's lid still sleeps it.

## Adding it

::: tabs
=== CLI
```
$ repose host add
```
=== Dashboard
**Hosts** → **Add a host**
- Run the step it shows for a Linux box or a Mac, in that box's terminal. It holds a key, so never paste it into an agent.
- The line is shown once.
:::

- On a Linux box, run `repose host add` on the box. It prints an installer line to run there as root.
- On a Mac, run it on the Mac. It installs repose and asks for your password once.
- `repose host ls` shows the host `online` once it has joined.
- repose updates itself on the host. Your machines keep running through it.

Once you have a host, new projects go to it. To put one on repose's servers instead, use **Projects** → **New project** → **Options** → **Runs on**, or `repose run --host repose`. A machine stays on its host for life.

## What fits on a Mac

- Run as many machines as fit. Each one can use up to half the Mac's cores and half its memory, 8 GB at most. macOS keeps 4 GB for itself.
- If the Mac is nearly full when a machine starts, that machine gets what memory is left. It gets its full share at its next start.
- Idle machines give memory back only while the screen is unlocked. `repose host add` offers to turn off the auto-lock.

## When a host is full

On a Linux box a new machine starts while 1 GB is free.

- A full host refuses a new machine and names the machines you can stop.
- If memory runs out, repose stops the machine whose memory grew most. Its disk is kept, and you get a notification.

## When your hardware is offline

A host that is off, asleep or off the network shows `offline` after 90 seconds, in `repose host ls`, `repose ls` and on the dashboard.

- Off the network only: your machines keep running, and you reach them again soon after it is back.
- Shut down or restarted: repose starts the machines that were running once it is back. What they held in memory is lost, their disks are kept.

## Restart a Mac

<a id="restart-your-mac-through-repose-and-your-machines-keep-their-memory"></a>

::: tabs
=== Dashboard
**Hosts** → your Mac → **Restart…**
=== CLI
```
$ repose host restart
```
:::

- Every running machine's memory is saved, then the Mac restarts. When you log in, each machine is back where it was, agents mid-task.
- The Mac's screen must be unlocked.
- Any other restart loses the machines' memory: the Apple menu, a macOS update, a power cut.
- Saved memory nobody logs in to read is deleted after 6 hours.
- With FileVault on, the Mac waits at its unlock screen after a restart. `sudo fdesetup authrestart` unlocks it once.

## Snapshots stay on its disk

**Snapshots of machines on your hardware stay on that host's disk, and repose keeps no copy.** If the disk dies, the snapshots and the machines go with it. Keep what you would miss in your git remote.

## Taking it off

::: tabs
=== Dashboard
**Hosts** → the host's **Remove…**
=== CLI
```
$ repose host rm box
```
:::

- Removing a host deletes every snapshot on it.
- A host that still answers and holds machines is refused. `repose rm` each machine first.
- A host that has stopped answering is removed with its machines. If it is only asleep, wake it instead: removing it loses those machines.
- Run on the Mac, `repose host rm` also removes repose from it. For a Linux box, it prints the line that removes repose there.
