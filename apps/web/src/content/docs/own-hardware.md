---
title: Your own hardware
description: Run your machines on a Mac mini, a Mac Studio or a Linux box you own.
section: Start here
order: 3
---

Run your machines on a Mac mini, a Mac Studio or a Linux box you own. Only your projects run there, and everything works as on repose's servers. The host dials out, so you open no port.

Every plan includes any number of your own hosts. The [Your own hardware plan](/docs/billing#your-own-hardware) costs $10 a month, with 14 days free and no card.

## What you need

<a id="on-a-mac"></a>

### Mac

<a id="what-a-mac-needs"></a>

- Apple silicon and macOS 14 or later.
- 16 GB of memory and 10 GB of free disk. With 8 to 15 GB, `repose host add` warns you that your machines will be slow. Below 8 GB it stops.
- A Mac that stays awake. A MacBook sleeps when you close the lid.

### Linux box

<a id="what-a-linux-box-needs"></a>

- x86_64 with `/dev/kvm`: bare metal, Intel or AMD. A virtual machine works only if its host passes virtualization through, and most cheap VPSes don't.
- Ubuntu 24.04, Debian 13 or Debian 12.
- 16 GB of memory, and 40 GB free on the system disk or a whole empty disk. With less memory, the installer warns you that your machines will be slow.
- Outbound UDP 51820 and TCP 443.
- A kernel with the fix for CVE-2026-99999, a guest-to-host escape: Ubuntu 24.04's 6.8.0-149, its HWE 7.0.0-43, Debian 13's 6.12.113-1, 6.18.57, or later. The installer warns you if yours lacks it.

## Add a host

<a id="adding-it"></a>

::: tabs
=== CLI
```
$ repose host add
```
=== Dashboard
**Hosts** → **Add a host**
- Run the step it shows, once, in the host's terminal. It holds a key, so never paste it into an agent.
:::

- Run `repose host add` on the Mac or the Linux box. On a Mac it installs repose and asks for your password once. On a Linux box it prints an installer line to run there as root.
- `repose host ls` shows the host `online` once it joins.
- repose updates itself on the host while your machines run.

New projects go to your host. To put one on repose's servers, pick **Runs on** under **Options** in **New project**, or run `repose run --host repose`. A machine stays on its host for life.

## How many machines fit

<a id="what-fits-on-a-mac"></a><a id="when-a-host-is-full"></a>

Your machines have no fixed size and share the host. A full host refuses a new machine and names the ones you can stop.

On a Mac:

- Each machine can use up to half the Mac's cores and half its memory, 8 GB at most. macOS keeps 4 GB.
- A machine holds its share of memory from its start, used or not. When less than a share is left, your next machine starts with what is left, at least 2 GB and 2 cores, and gets its full share at its next start.
- Idle machines give memory back only while you're logged in at the Mac's screen and it's unlocked. See [Nobody logged in](#when-nobody-is-logged-in).

On a Linux box:

- A new machine starts while 1 GB is free.
- When memory runs out, repose stops the machine whose memory grew most, keeps its disk and notifies you.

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

- repose saves every running machine's memory, then restarts the Mac. When you log in, each machine is back where it was, agents mid-task.
- If repose can't save a machine, it names it and doesn't restart. `--force` restarts anyway.
- You must be logged in at the Mac's screen, unlocked. If you aren't, the machines start fresh.
- Any other restart loses the machines' memory: the Apple menu, a macOS update, a power cut.
- You have 6 hours to log in, and `repose ls` shows the deadline. After that, the machines start fresh.
- With FileVault on, the Mac waits at its unlock screen after any restart. `sudo fdesetup authrestart` unlocks it once.

## Nobody logged in

<a id="when-nobody-is-logged-in"></a>

Your machines start and run with nobody logged in, after a restart too. Without a login, macOS saves no machine's memory: idle machines keep their memory, and `repose host restart` can't save it.

To keep memory, have the Mac log you in after a restart and stay unlocked:

- **No screen:** set a password if your user has none (`sudo dscl . -passwd /Users/$USER`), turn on Screen Sharing with `sudo launchctl enable system/com.apple.screensharing` and `sudo launchctl load -w /System/Library/LaunchDaemons/com.apple.screensharing.plist`, then open `vnc://` and the Mac's address from another Mac.
- **Automatic login:** System Settings → Users & Groups → Automatically log in as. FileVault must be off.
- **Automatic lock:** run `sysadminctl -screenLock off -password -`. If the Mac still locks at automatic login, run `sudo defaults write /Library/Preferences/com.apple.loginwindow autoLoginUserScreenLocked -bool false`.

## Disk on a Linux box

<a id="where-your-machines-disks-go"></a>

The installer puts every machine's disk in one pool and prints where it is and how large.

- With a whole empty disk (no partitions, 40 GB or more), the installer asks to use it. It never offers a cloud's instance store, which the cloud wipes.
- Otherwise the pool is the file `/var/lib/repose/guests.img`, sized to the free space on `/` less 20 GB or a tenth, whichever is larger.
- `--device /dev/nvme1n1` erases that disk and puts the pool there. `--loop-file /var/lib/repose/guests.img` keeps the file. `--size 500` sets the file's size in GB.
- To grow the pool while your machines run, run the installer again with a larger `--size`. A pool never shrinks.

Pass the flags after `bash -s --` in the install line. `repose host ls` shows each pool's free space.

One machine's disk can grow to 90% of the pool, and `repose resize` refuses more. As the pool fills:

- 70%: you get a notification once a day.
- 80%: `repose rm` may keep no final snapshot, and says so before it asks.
- 85%: the host refuses a new machine, a restore and a resize.
- 90%: repose stops the machine that keeps filling the pool and notifies you. Your other machines keep running.
- 95%: a stopped machine doesn't start.
- Full: disks of running machines may go read-only. `repose ls` names them, and `repose restart` repairs a disk before it boots.

To free space, delete files in a machine and run `sudo fstrim -a`, remove a machine, or grow the pool.

## When a host is offline

<a id="when-your-hardware-is-offline"></a>

A host that is off, asleep or off the network shows `offline` after 90 seconds, in `repose host ls`, `repose ls` and the dashboard.

- Off the network: your machines keep running.
- Shut down or restarted: repose starts the machines that were running once the host is back. They lose their memory and keep their disks.
- A Mac with FileVault on waits at its unlock screen, and nothing starts until you unlock it.

After 5 minutes offline, you get a [notification](/docs/notifications), and another when the host is back.

- You get none for `repose host restart`, for a host you're removing, or for an outage under 5 minutes.
- Hosts that go offline together share one notification.
- You get at most one per host an hour.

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
$ repose host rm box
```
:::

- Removing a host deletes every snapshot on it.
- repose refuses to remove a host that answers and holds machines. `repose rm` each machine first.
- Removing a host that stopped answering loses its machines. If it's only asleep, wake it instead.
- On a Mac, `repose host rm` also removes repose. If a removed Mac comes back, run `repose host rm box` on it.
- On a Linux box, `repose host rm` prints the line that removes repose there. Until you run it, a removed box that comes back keeps running its machines. Run it before you add the box again.
