---
title: Your own hardware
search_title: Run coding agents on your own server or Mac mini
description: Run your machines on a Mac mini, a Mac Studio or a Linux machine you own.
section: Start here
order: 3
---

Run your machines on a [Mac mini](/docs/claude-code-mac-mini), Mac Studio or Linux machine you own. Only your projects run there; the host dials out, so you open no port.

Every plan includes any number of your own hosts. The [Your own hardware plan](/docs/billing#your-own-hardware) is $10 a month, 14 days free, no card.

## What you need

<a id="on-a-mac"></a>

### Mac

<a id="what-a-mac-needs"></a>

- Apple silicon, macOS 14+ (macOS 27+ for [`--gpu`](/docs/machine#gpu-on-a-mac)).
- 16 GB memory, 10 GB free disk. Under 16 GB, `repose host add` warns that machines run slow; under 8 GB it stops.
- A Mac that stays awake. A MacBook sleeps when you close the lid.

### Linux machine

<a id="what-a-linux-box-needs"></a><a id="linux-box"></a>

- x86_64 with `/dev/kvm` (bare metal, Intel or AMD). A VM works only with nested virtualization, which most VPSes omit.
- Ubuntu 24.04, Debian 13 or Debian 12.
- 2 physical cores, often 4 virtual CPUs.
- 16 GB memory, and 40 GB free on `/` or a whole empty disk.
- Outbound UDP 51820 and TCP 443.
- Kernel with the CVE-2026-99999 fix: Ubuntu 24.04 6.8.0-149 or HWE 7.0.0-43, Debian 13 6.12.113-1, 6.18.57, or later. The installer warns if this, cores or memory fall short.

## Add a host

<a id="adding-it"></a>

::: tabs
=== CLI
```
$ repose host add
```
=== Dashboard
**Hosts** → **Add a host**
- Pick **Linux machine** or **Mac mini** and run its line. The Linux line holds a key: never paste it into an agent.
:::

- Run `repose host add` on the Mac or Linux machine. On a Mac you enter its password; on Linux run the printed line as root.
- `repose host ls` shows it `online` once it joins.
- `repose host add` downloads Ubuntu, 3 GB. Linux hosts can start your first machine before it ends. To have yours wait, create `/etc/repose/whole-image` there.

New projects go to your host. To use repose's servers, pick **Runs on** under **Options** in **New project**, or run `repose run --host repose`. A machine stays on its host for life.

## How many machines fit

<a id="what-fits-on-a-mac"></a><a id="when-a-host-is-full"></a>

Your machines share the host. A full host refuses a new one and names those you can stop.

On a Mac:

- Each machine gets up to half the Mac's cores and memory, 8 GB max. macOS keeps 4 GB.
- repose sets that memory aside until it stops. With less free, the next starts with what remains (at least 2 GB, 2 cores) until its next start.
- macOS gets back what a machine stops using. `repose ls` shows what each holds.
- If memory runs short, `repose host ls` says what holds the most.

A Linux machine starts a machine while 1 GB is free.

On a cloud server, each machine gets one virtual CPU per physical core, from 2 to 4.

When memory runs out, repose stops the machine that grew most, keeps its disk and notifies you.

## Restart a Mac

<a id="restart-a-mac"></a><a id="restart-your-mac-through-repose-and-your-machines-keep-their-memory"></a>

::: tabs
=== Dashboard
**Hosts** → your Mac → **Restart…**
=== CLI
```
$ repose host restart
```
:::

- repose saves every running machine's memory, restarts the Mac, and restores them when you log in.
- If a machine can't be saved, repose names it and skips the restart. `--force` restarts anyway.
- You must be logged in at the unlocked screen; otherwise machines start fresh.
- Any other restart (Apple menu, macOS update, power cut) loses memory.
- You have 6 hours to log in (`repose ls` shows the deadline); after that, machines start fresh.
- With FileVault on, the Mac waits at unlock after any restart. `sudo fdesetup authrestart` unlocks it once.

## Nobody logged in

<a id="when-nobody-is-logged-in"></a>

Your machines start and run with nobody logged in, after a restart too. Without a login, macOS saves no machine's memory, so none freezes and `repose host restart` can't keep it.

To keep memory, have the Mac log you in after a restart and stay unlocked:

- **No screen:** set a password (`sudo dscl . -passwd /Users/$USER`), enable Screen Sharing (`sudo launchctl enable system/com.apple.screensharing && sudo launchctl load -w /System/Library/LaunchDaemons/com.apple.screensharing.plist`), then open `vnc://` from another Mac.
- **Automatic login:** System Settings → Users & Groups → Automatically log in as (FileVault must be off).
- **Automatic lock:** run `sysadminctl -screenLock off -password -` and `sudo defaults write /Library/Preferences/com.apple.loginwindow autoLoginUserScreenLocked -bool false`.

## Disk on a Linux machine

<a id="where-your-machines-disks-go"></a><a id="disk-on-a-linux-box"></a>

The installer puts all disks in one pool and prints its place and size.

- With an empty disk (40 GB+), the installer offers to use it and skips cloud instance stores.
- Otherwise the pool is `/var/lib/repose/guests.img`, sized to free `/` space minus 20 GB or 10% (the larger).
- `--device /dev/nvme1n1` erases that disk for the pool; `--loop-file /var/lib/repose/guests.img` keeps the file; `--size 500` sets GB.
- To grow the pool while machines run, rerun the installer with a larger `--size`. Pools never shrink.

Pass flags after `bash -s --` in the install line. `repose host ls` shows each pool's free space.

One machine's disk can grow to 90% of the pool, and `repose resize` refuses more. As the pool fills:

- 70%: daily notification.
- 80%: `repose rm` warns it may skip its final snapshot.
- 85%: refuses create, restore and resize.
- 90%: stops the fastest-growing machine and notifies you.
- 95%: stopped machines don't start.
- Full: disks may go read-only; `repose restart` repairs before boot.

Free space by deleting files and running `sudo fstrim -a`, removing a machine, or growing the pool.

## When a host is offline

<a id="when-your-hardware-is-offline"></a>

A host that is off, asleep or off the network shows `offline` after 90 seconds, in `repose host ls`, `repose ls` and the dashboard.

- Off the network: your machines keep running.
- Shut down or restarted: repose starts the machines that ran, from disk. A Linux machine that [freezes machines](/docs/secrets#frozen-machines-on-your-own-linux-server) keeps memory for 6 hours, not through power cuts.
- A Mac with FileVault on waits at its unlock screen, and nothing starts until you unlock it.

After 5 minutes offline you get a [notification](/docs/notifications), and one when it's back.

- None for `repose host restart`, a host you're removing or outages under 5 minutes.
- Hosts offline together share one notification.
- One per host an hour.

## Names on your network

Your machines ask the host's own resolver: they can look up names in your private network but can't connect to its addresses. Each starts with a lookup of `github.com` and `ubuntu.com`.

## Updates

<a id="updates"></a>

repose updates the host and its own programs while machines run.

- Host checks run every 30 minutes; if a new release can't reconnect within 5 minutes, the host rolls back and skips it.
- To hold host and Workspace updates up to a week, use **Hosts** → **Hold updates…** or `repose host hold NAME --hours 48` (`--clear` or **Resume updates** ends it). Security releases still install.
- **Hosts** and `repose host ls` show active holds and refused updates; `repose host ls --json` adds last update details.

## Voice dictation on a Mac

Opening Workspace downloads an English speech model (~830 MB) to your Apple silicon Mac when 20 GB is free, adding a composer mic on all machines.

Your Mac loads it on dictation, drops it after 5 minutes, and keeps no audio. Unused files delete after 30 days.

Delete files or toggle on a MacBook (5+ GB free) via **Hosts** → **Turn on/off voice dictation** or `repose host set mac-mini --voice on|off`.

## Snapshots stay on the host

<a id="snapshots-stay-on-its-disk"></a>

**Snapshots on your host stay on its disk; repose keeps no copy.** If the disk dies, you lose snapshots and machines. Push work to your git remote.

## Remove a host

<a id="taking-it-off"></a>

::: tabs
=== Dashboard
**Hosts** → the host's menu → **Remove…**
=== CLI
```
$ repose host rm home-server
```
:::

- Removing a host deletes its snapshots and destroys its machines once you confirm.
- With `--yes`, pass `--force` to destroy machines on an answering host.
- Run on the Mac itself, this also uninstalls repose. Otherwise run the line it prints on that machine.
- To uninstall locally without touching your account, run `repose host rm --local`, `repose logout --purge`, and delete `~/.local/bin/repose`.
