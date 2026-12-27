---
title: Your own hardware
description: Run your machines on a Mac mini, a Mac Studio or a Linux machine you own.
section: Start here
order: 3
---

Run your machines on a Mac mini, Mac Studio or Linux machine you own. Only your projects run there; the host dials out, so you open no port.

Every plan includes any number of your own hosts. The [Your own hardware plan](/docs/billing#your-own-hardware) is $10 a month, 14 days free, no card.

## What you need

<a id="on-a-mac"></a>

### Mac

<a id="what-a-mac-needs"></a>

- Apple silicon and macOS 14 or later.
- 16 GB memory, 10 GB free disk. Under 16 GB, `repose host add` warns that machines run slow; under 8 GB it stops.
- A Mac that stays awake. A MacBook sleeps when you close the lid.

### Linux machine

<a id="what-a-linux-box-needs"></a><a id="linux-box"></a>

- x86_64 with `/dev/kvm` (bare metal, Intel or AMD). A VM works only with nested virtualization, which most VPSes omit.
- Ubuntu 24.04, Debian 13 or Debian 12.
- 16 GB memory, and 40 GB free on `/` or a whole empty disk.
- Outbound UDP 51820 and TCP 443.
- Kernel with the CVE-2026-99999 fix: Ubuntu 24.04 6.8.0-149 or HWE 7.0.0-43, Debian 13 6.12.113-1, 6.18.57, or later. The installer warns if this or memory falls short.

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

- **No screen:** set a password if your user has none (`sudo dscl . -passwd /Users/$USER`), turn on Screen Sharing with `sudo launchctl enable system/com.apple.screensharing` and `sudo launchctl load -w /System/Library/LaunchDaemons/com.apple.screensharing.plist`, then open `vnc://` and the Mac's address from another Mac.
- **Automatic login:** System Settings → Users & Groups → Automatically log in as. FileVault must be off.
- **Automatic lock:** run `sysadminctl -screenLock off -password -`. If the Mac still locks at automatic login, run `sudo defaults write /Library/Preferences/com.apple.loginwindow autoLoginUserScreenLocked -bool false`.

## Disk on a Linux machine

<a id="where-your-machines-disks-go"></a><a id="disk-on-a-linux-box"></a>

The installer puts all disks in one pool and prints its place and size.

- With an empty disk (no partitions, 40 GB or more), the installer asks to use it and skips cloud instance stores.
- Otherwise the pool is `/var/lib/repose/guests.img`, sized to free space on `/` less 20 GB or a tenth, the larger.
- `--device /dev/nvme1n1` erases that disk and puts the pool there. `--loop-file /var/lib/repose/guests.img` keeps the file. `--size 500` sets the file's size in GB.
- To grow the pool while your machines run, run the installer again with a larger `--size`. A pool never shrinks.

Pass the flags after `bash -s --` in the install line. `repose host ls` shows each pool's free space.

One machine's disk can grow to 90% of the pool, and `repose resize` refuses more. As the pool fills:

- 70%: you get a daily notification.
- 80%: `repose rm` may keep no final snapshot, and says so before it asks.
- 85%: the host refuses a new machine, a restore and a resize.
- 90%: repose stops the machine that keeps filling the pool and notifies you.
- 95%: a stopped machine doesn't start.
- Full: disks of running machines may go read-only. `repose ls` names them, and `repose restart` repairs a disk before it boots.

To free space, delete files in a machine and run `sudo fstrim -a`, remove a machine, or grow the pool.

## When a host is offline

<a id="when-your-hardware-is-offline"></a>

A host that is off, asleep or off the network shows `offline` after 90 seconds, in `repose host ls`, `repose ls` and the dashboard.

- Off the network: your machines keep running.
- Shut down or restarted: repose starts the machines that ran, from disk. A Linux machine that [freezes machines](/docs/secrets#frozen-machines-on-your-own-linux-server) keeps memory for 6 hours, not through power cuts.
- A Mac with FileVault on waits at its unlock screen, and nothing starts until you unlock it.

After 5 minutes offline you get a [notification](/docs/notifications), and one when it's back.

- You get none for `repose host restart`, a host you're removing or an outage under 5 minutes.
- Hosts that go offline together share one notification.
- One per host an hour, at most.

## Names on your network

Your machines ask the host's own resolver: they can look up names in your private network but can't connect to its addresses. Each starts with a lookup of `github.com` and `ubuntu.com`.

## Updates

<a id="updates"></a>

repose updates the host and its own programs while machines run.

- Host checks run every 30 minutes; if a new release can't reconnect within 5 minutes, the host rolls back and skips it.
- To hold host and Workspace updates up to a week, use **Hosts** → **Hold updates…** or `repose host hold NAME --hours 48` (`--clear` or **Resume updates** ends it). Security releases still install.
- **Hosts** and `repose host ls` show active holds and refused updates; `repose host ls --json` adds last update details.

## Snapshots stay on the host

<a id="snapshots-stay-on-its-disk"></a>

**Snapshots of machines on your host stay on its disk, and repose keeps no copy.** If the disk dies, you lose the snapshots and the machines. Keep what you'd miss in your git remote.

## Remove a host

<a id="taking-it-off"></a>

::: tabs
=== Dashboard
**Hosts** → the host's **Remove…**
=== CLI
```
$ repose host rm home-server
```
:::

- Removing a host deletes its snapshots.
- repose refuses while the host answers with machines on it; `repose rm` them first.
- Removing an offline host loses its machines; wake a sleeping host instead.
- On a Mac, `repose host rm` uninstalls repose; run it again if a removed Mac returns.
- On Linux, run the uninstall line `repose host rm` prints so a returning host stops its machines first.
- To uninstall on a host without touching your account, run `repose host rm --local`, `repose logout --purge` if signed in, then delete `~/.local/bin/repose`.
