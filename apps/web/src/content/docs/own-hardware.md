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
- Ubuntu 24.04 or Debian 13. The installer also takes Debian 12.
- 16 GB of memory or more, and 40 GB free on the system disk or a whole empty disk. Your machines have no size: they share the whole box.
- Outbound UDP 51820 and TCP 443.
- A kernel with the fix for a guest-to-host escape through network checksums: Ubuntu 24.04's 6.8.0-149 or later, its HWE 7.0.0-43 or later, Debian 13's 6.12.113-1 or later, or 6.18.57 or later. The fix is upstream commit `6785011f8b16`; Red Hat and the Linux kernel CVE team list the flaw as CVE-2026-99999. The installer warns you if your kernel lacks it.

## On a Mac

<a id="what-a-mac-needs"></a><a id="what-fits-on-a-mac"></a><a id="restart-a-mac"></a><a id="restart-your-mac-through-repose-and-your-machines-keep-their-memory"></a><a id="when-nobody-is-logged-in"></a>

A Mac has its own page, [Your own Mac](/docs/own-hardware-mac): what it needs, what fits on it, how you restart it and keep its machines' memory, and what to do when nobody is logged in.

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

- Run `repose host add` on the box or the Mac. On a Linux box it prints an installer line to run there as root. On a Mac it installs repose and asks for your password once.
- `repose host ls` shows the host `online` once it has joined.
- A project you start while the host installs waits and starts once the host is online. If the install never finishes, repose does not create the project and sends you a notification.
- repose updates itself on the host. Your machines keep running through it.

Once you have a host, new projects go to it. To put one on repose's servers instead, use **Projects** → **New project** → **Options** → **Runs on**, or `repose run --host repose`. A machine stays on its host for life.

## Where your machines' disks go

The installer puts every machine's disk in one disk pool, and prints where and how large.

- With a whole empty disk in the box (no partitions, no filesystem, 40 GB or more), the installer asks whether to put the pool on it, and takes it only if you answer yes. Run without a terminal, it keeps the file. It never offers a cloud's instance store or local SSD, which the cloud wipes when the machine stops.
- Otherwise the pool is a file at `/var/lib/repose/guests.img`, sized to the free space on `/` less 20 GB or a tenth, whichever is larger.
- `--device /dev/nvme1n1` names the disk yourself. The installer erases it.
- `--loop-file /var/lib/repose/guests.img` keeps the file even when an empty disk is there.
- `--size 500` sets the file's size in GB. Run the installer again with a larger `--size` to grow the pool while your machines run. A pool never shrinks.

Pass the flags after `bash -s --` in the line `repose host add` prints. `repose host ls` shows each host's pool and what is free under DISK.

## When a host is full

On a Linux box a new machine starts while 1 GB is free.

- A full host refuses a new machine and names the machines you can stop.
- If memory runs out, repose stops the machine whose memory grew most. Its disk is kept, and you get a notification.

Your machines' disks can add up to more than the pool, since each uses only what it holds. One machine's disk can grow to 90% of the pool, and `repose resize` refuses more.

- At 70% of the pool, you get a notification once a day.
- From 80%, a destroy may keep no final snapshot. `repose rm` says so before it asks. The machine's earlier snapshots are kept for 30 days.
- At 85%, the host refuses a new machine, a restore and a resize.
- At 90%, while the pool keeps growing, repose stops the machine that is filling it. Its disk is kept, and you get a notification. Machines that were not writing keep running.
- At 95%, a stopped machine does not start.
- If the pool fills anyway, the disks of the machines that ran may go read-only. `repose ls` names them, and `repose restart` checks and repairs the disk before it boots. A check that takes over 10 minutes stops, and `repose ls` says the disk is still unchecked.

To free space, delete files inside a machine and run `sudo fstrim -a` there, remove a machine with `repose rm`, or grow the pool with `--size`. A deleted file frees the pool only after the trim, which the machine also runs once a day.

## When your hardware is offline

A host that is off, asleep or off the network shows `offline` after 90 seconds, in `repose host ls`, `repose ls` and on the dashboard.

- Off the network only: your machines keep running, and you reach them again soon after it is back.
- Shut down or restarted: repose starts the machines that were running once it is back, on a Mac too with nobody logged in. What they held in memory is lost, their disks are kept.
- A Mac with FileVault on waits at its unlock screen after a restart, and nothing starts until you unlock it.

## Snapshots stay on its disk

**Snapshots of machines on your hardware stay on that host's disk, and repose keeps no copy.** If the disk dies, the snapshots and the machines go with it. Keep what you would miss in your git remote.

After you remove a host, `repose ls --destroyed` and `repose snapshots list` mark its machines and snapshots `gone with removed host`. You see them for a week after each machine's destroy, and then they leave both lists.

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
- You can remove a host that has stopped answering, and its machines go with it. If it is only asleep, wake it instead: removing it loses those machines.
- Run on a Mac, `repose host rm` also removes repose from it. If a removed Mac comes back, run `repose host rm box` on it to get its memory back and take repose off.
- For a Linux box, `repose host rm` prints the line that removes repose there. A removed box that comes back keeps running its machines until you run that line. To add the box again, run that line first: the install line refuses a box still set up as the removed host.
