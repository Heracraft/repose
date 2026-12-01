---
title: Your own hardware
description: Run your projects on a Linux x86 box or a Mac mini you own, on the Own hardware plan.
section: Account
order: 29
---

Repose normally runs your machines on its own servers. On any plan it can also run them on hardware you own: Solo, Plus and Pro include any number of hosts of your own at no extra price ([billing](/docs/billing)), and the [Own hardware plan](/docs/billing#own-hardware) ($10 a month, with [14 days free and no card](/docs/billing#the-14-days-free)) is for hardware you own alone: a Linux x86 box in a cupboard, or a Mac mini on your desk. Everything else is unchanged. You still `repose run`, still reach your machines over SSH through repose's gateway, still get the notifications and the [triggers](/docs/triggers). The difference is whose hardware your agents burn.

Your hardware takes only your projects. Nobody else's machine is ever placed on it, and once you have added one, your new projects go there rather than on repose's servers, automations included. `repose host add` ends by saying so, `New projects run on box.` (with another host already on your account, `New projects run on whichever of your hosts has the most room.`), and Settings → Hosts on the dashboard says the same when the host comes online. `repose run --host repose` makes one on repose's servers instead, `repose run --host box` names your hardware, and a project made through the [API](/docs/api#where-a-project-runs) says the same with `placement` and `host`. With more than one host, a new machine goes to the one with the most room, and `--host box-b` puts it on box-b or refuses with box-b's state and exit 8; it never puts it on another host. The create line names the host a machine went to: `✓ Created todo-app on box-a`. Repose's servers need a plan that buys memory there. A machine stays on its host for life. It does not move to repose's servers or to another host, and a machine on repose's servers does not move to your hardware: a snapshot is only readable where it was taken.

## What a Linux box needs

- x86_64 with hardware virtualization and `/dev/kvm`. Bare metal, Intel or AMD. A virtual machine works only if its own host passes virtualization through, which on Proxmox or libvirt is one setting; most cheap VPSes do not.
- Ubuntu 24.04, or Debian 12 or later, and room for your machines' disks: 40 GB free on the system disk, or a whole empty disk.
- A kernel with the fix for CVE-2026-99999, through which code in one of your machines could take over the box. Ubuntu 24.04's kernels carry it from 6.8.0-149 (`sudo apt-get update && sudo apt-get install linux-image-generic`, then reboot and check that `uname -r` shows 6.8.0-149 or later) and its HWE 7.0 kernels from 7.0.0-43; Debian 13's from 6.12.113-1; Debian 12's did not on 2026-11-23. The installer knows these versions, and for any other kernel it reads the package changelog for the CVE or `ipv4: validate checksum_start before completing checksum`. When the kernel lacks the fix, or the installer could not check, it says which at the end and installs anyway, since the only machines on the box are yours; run it again after the reboot to check.
- 16 GB of memory or more. Repose takes the whole box. Your machines share its memory: a machine has no size and may use all of it, and a new one starts while the box has at least 1 GB free. Otherwise the start or the create is refused with exit code 8, naming the host: `Your host box is full.` and, on the next line, `Stop a machine there.` With no machine of yours on the box, stopping one frees nothing, and the refusal says what it has: `Your host box has 0.5 GB free and a machine needs 1 GB.` and `Free memory on it.` Each machine has every core of the box, and the number of cores does not limit how many run. A box that is itself a virtual machine (a cloud VM) gives each machine two cores, and runs machines at once while they hold at least two fewer cores than it has; a start past that is refused with exit code 8, naming the machines that hold the cores. Compressing memory needs the kernel's zram module, which Ubuntu's and Debian's own kernels have; without it the installer warns `no compressed swap (zram)`, and running out of memory stops a machine at once instead of slowing them first.
- Outbound UDP 51820 and TCP 443. No inbound port.

## What a Mac needs

- Apple silicon: any M-series chip. Each machine is a virtual machine of its own under macOS's Virtualization framework, so no nested virtualization is needed.
- macOS 14 or later.
- 8 GB of memory or more. macOS keeps 4 GB, and your machines share the rest ([What fits](#what-fits-on-a-mac)).
- At least 10 GB of free disk: repose itself is about 50 MB, the first machine fetches its base image, about 3 GB, and from there a machine costs what it actually writes, up to the size of its disk (40 GB to begin with), and its snapshots are kept here too.
- A network connection and no sleep. While a machine runs or rests, repose keeps the Mac from sleeping on its own; the display still sleeps. Closing a MacBook's lid puts it to sleep all the same. A Mac that sleeps or loses Wi-Fi goes [offline](#when-your-hardware-is-offline) and your machines are out of reach until it is back.
- No inbound ports, no public address, nothing to forward on your router. The Mac dials out to repose.

Nothing of yours is touched: no disk is wiped, no system setting is changed, and your Mac stays a Mac. Repose lives in `/Library/Application Support/repose`, owned by root, and runs from two launchd daemons, which is why `repose host add` asks for your password once. Remove the host and all of it goes.

## What fits on a Mac

Each machine on a Mac is a virtual machine of its own. When it starts it gets half the Mac's cores, at least two, and half its memory, at most 8 GB: 5 cores and 8 GB on a ten-core Mac mini with 24 GB. macOS keeps 4 GB for itself, and a machine starts only while macOS reports at least 1 GB free, as on any host of your own. The running machines together hold at most two cores more than the Mac has, and their memory and macOS's 4 GB never more than the Mac has, so three machines at once on that Mac mini never touched swap.

A machine that starts while the others hold most of that gets what is left, down to two cores and 2 GB, and says so: `repose start`, `repose ls`, `repose status` and the machine's page on the dashboard print `runs with 2 vCPUs and 3.9 GB of its 5 and 8.0 GB: the machines running beside it held the rest when it started. A start after one of them stops gives it all.` A virtual machine's size cannot change while it runs, so that is the way to give it more. With less than 2 GB left, the start or the create is refused with exit code 8 and nothing changes: `Your Mac mac-mini is full.` and, on the next line, which machines to stop there. For a new machine, when your plan runs machines on repose's servers, `repose run` then asks `Run it on repose's servers instead? [y/N]` (the dashboard: **Make it on repose's servers**); without a terminal it names `repose run --host repose`. A refused start leaves the machine stopped, as it was.

A running machine keeps the memory it has used until it stops or rests: macOS does not take it back from a virtual machine while it runs, and a machine woken from a rest holds its whole size until its next rest. A stopped machine gives all of it back at once. A machine nobody uses rests ([paused, then frozen](/docs/lifecycle#paused-and-frozen-machines)), first paused, with its memory held, so the next connection wakes it in about a second (0.9 to 1.2 seconds on an M4 Mac mini). After 30 minutes of rest, or at once when macOS has less than a quarter of its memory free, and while the Mac's screen is unlocked, repose saves its memory to a file that macOS encrypts with a key only your own unlocked session on that Mac can use, and ends its virtual machine, so macOS has all of that memory back: the machine is frozen. The first connection after that reads the file back: on an M4 Mac mini, machines that had run two Go builds answered their first ssh in 2.3 to 2.8 seconds and their first `repose exec` in 3.0 to 3.2 seconds; the time grows with the memory the machine has used, and the connection waits for it. When the screen locks, repose reads frozen machines back while they fit with room left for one more machine, because a locked Mac cannot read the file; a machine read back holds its whole size, and rests paused, its memory held, until a minute after you unlock the Mac. The ones that do not fit stay saved, holding nothing: `repose ls` says `frozen; it wakes once you unlock mac-mini`, and a connection to one says the same at once. macOS locks the screen by itself 20 to 25 minutes after the last use of a Mac left at its settings. A Mac whose screen is locked gives no resting machine's memory back until you unlock it, because macOS cannot save a machine's memory then, and `repose host ls` says `locked` while it is. So `repose host add` asks once, after the install: `Turn off the automatic lock? You can still lock it yourself. [y/N]`. Yes sets System Settings > Lock Screen > "Require password after screen saver begins or display is turned off" to Never, with macOS's `sysadminctl`, which asks for the Mac's password; if that fails, it opens that setting for you. The display still sleeps, the password at startup stays, and you can still lock the Mac yourself (Control-Command-Q); while you have, resting machines keep their memory until you unlock it. No, or a run with no terminal, changes nothing, and you can change the setting there at any time. A Mac whose lock a profile sets is not asked. A start that needs memory a paused machine holds saves that machine first, while the screen is unlocked. A frozen machine's file is never kept longer than six hours: past that the machine is read back and rests paused, or, on a locked Mac, it stops, `repose ls` says why, and `repose start` starts it fresh.

On an M4 Mac mini, Go builds in three machines at once took 39 to 69 seconds each (the slowest in a machine that started with two cores), and node builds 50 to 63 seconds, with nothing stopped and no swap. Measured on 2026-11-26.

If memory runs out even so, repose stops one machine, the one whose memory grew most in the last half minute, or the one started most recently when none grew, and never its own services: when the host has had under 0.5 GB free for five seconds, so the machines never hang waiting for memory. On an x86 box that is not itself a virtual machine, the least used memory is compressed first, and the machines slow down before one is stopped. Its disk is kept. `repose ls`, `repose status` and the project's page say which machine stopped and why (`stopped: your host box ran out of memory, so repose stopped todo-app to keep the others running`), you get a notification, and `repose start` starts it again. A machine that stops answering for any other reason says so too ([Not answering](/docs/troubleshooting#machine-state)).

A new machine's disk is 40 GB. On a Mac it grows only while the machine is stopped: `repose resize 80G` on a running machine is refused with `a machine on this host gets a bigger disk while it is stopped: stop it, resize, and start it again`, and the next start fills the bigger disk out.

`repose ls` and `repose status` show what each machine uses, under MEMORY (on a Mac, what macOS gives up for it: `0 B held` while it rests as a save), and the dashboard shows the same. Repose updates itself within about half an hour, a Mac and an x86 machine alike: nothing to reinstall or run again, and the machines keep running through the update. `--size` on `repose run`, `repose sync` and `repose resize` is accepted and changes nothing on your hardware: the command says so in one line, and no line about the machine names a size.

## Adding it

On a Linux x86 box, with the [CLI installed](/docs/cli), run `repose host add` on the box itself; it logs you in first if the box never has. It puts the argument in `~/.config/repose/join-NAME`, readable by you alone, and prints the installer, to run there as root:

```shell
curl -fsSL https://repose.run/install-host.sh \
  | sudo bash -s -- --join-file '/home/you/.config/repose/join-box'
```

It sets repose up and joins your account. The argument stays in the file so that it is on no screen, no command line and not in the copy of the command sudo logs, and an agent you ask to run the line never holds the key; the installer deletes the file once it has read it. To add another x86 box from this one, copy the file there and give its path. It keeps your machines' disks in `/var/lib/repose/guests.img`, 100 GB or the free space less 20 GB, whichever is smaller; with `--device /dev/sdb` it takes over that whole disk instead, and it refuses a disk that holds anything. The dashboard's **Add a host** shows the line with the argument in it, `printf '%s\n' <argument> > repose-join && curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --join-file repose-join`, for you to paste into the box's terminal; don't paste it into an agent's conversation.

hostd runs as the systemd service `hostd`, and `journalctl -u hostd` is its log; it holds nothing of yours beyond the ids repose logs. Repose updates it every 30 minutes: hostd restarts and your machines keep running through it.

On a Mac mini, with the [CLI installed](/docs/cli) (`repose host add` logs you in first if this Mac never has):

```shell
repose host add
```

It says what it is about to do, then does it: fetches repose for macOS (hostd, which runs each of your machines as a virtual machine of its own, the program that holds each one, and the tools for their disks), checks it against repose's release key, puts it in `/Library/Application Support/repose`, owned by root, and starts hostd from a launchd daemon that starts it again whenever the Mac boots, before anyone logs in. sudo asks for your password once, for that copy and the daemons; your machines run as you, never as root. Then it waits until the Mac has joined your account, says how long that took, asks about [the automatic lock](#what-fits-on-a-mac), and ends with `New projects run on mac-mini.` macOS lists the daemons under System Settings → General → Login Items, as allowed in the background; turning them off there keeps your machines off.

A download that fails is tried twice more, continuing from the bytes already on disk, and one that goes quiet for a minute is given up rather than held open. If the install stops, a download or sudo, `repose host add` says what failed. The host is in your account by then, so the command that finishes the install is the one the failure prints, `repose host add --join-file <path>`. The install keeps the argument in that file so you do not have to paste it again, and so it stays off the command line: anything on the Mac can read a command line while it runs. To start over instead, `repose host rm` takes the host off your account and whatever the install left on the Mac with it, and `repose host rm --local` clears the Mac without touching your account.

From any other machine, `repose host add` prints one step and nothing else, so you can pipe it: `repose host add --join <argument>`, to run on the Mac. It carries a token that works once, within 24 hours, and the machine's place on repose's network. Treat it as a password until the machine has joined: anyone who runs it adds a machine to your account, and anything running on the Mac can read it from the command line while the install does. To keep it off there, put it in a file and use `repose host add --join-file <path>`, or pipe it to `repose host add` and give `--join` a lone dash, which means standard input. If you lose it, or let it go stale, `repose host rm` and `repose host add` again; the old step then opens nothing. `repose host add --json` never prints the argument, so a script or an agent that reads the output never holds the key: on the Mac it installs, and elsewhere it puts the argument in `~/.config/repose/join-NAME`, readable by you alone, and names that file instead.

On a Mac, each machine's disk is a file of its own in `/Library/Application Support/repose/volumes`, and takes space only as the machine fills it. hostd's log is `/Library/Logs/repose/hostd.log`, and the updater's is beside it; they hold nothing of yours beyond the ids repose logs. Repose updates itself every 30 minutes: hostd restarts and your machines keep running through it.

Once it has joined:

```shell
repose host ls
```

```
HOST  STATE   MEMORY  MACHINES  RUNNING  LAST SEEN
box   online  64 GB   0         0        just now
```

`waiting` means it has not joined yet. A project you make meanwhile waits for it, from `repose run` or the dashboard, which say `Waiting for your host box to finish installing. This project starts there when it's ready.` (for a Mac, `your Mac (mac-mini)`) The machine starts on the host once it joins, and `repose run` goes on to it; Ctrl-C stops only the CLI, and the project still starts there. `repose ls` and the project's page say it waits until then. A host that never joins ends the wait: when you remove it, or 24 hours after `repose host add` when its join token expires, the project is not created and nothing is left behind; a `repose run` still waiting ends with `todo-app was not created: your host box was removed before it finished installing` (or `did not finish installing within 24 hours of repose host add`), exit 8. `repose rm` takes a waiting project back at any time. A host whose join token expired before it joined refuses new machines instead: `Your host box never finished installing.` (`Your Mac mac-mini` for a Mac), exit 8; [remove the host](#taking-it-off) and add it again ([troubleshooting](/docs/troubleshooting#your-own-hardware)). On a plan that runs machines on repose's servers, `repose run` asks after the wait line, `Run it on repose's servers instead? [y/N]`; yes takes the waiting project back and makes it there, and the dashboard's New project offers the same with **Make it on repose's servers** beside **Wait for it**. `repose run --host repose` makes it there without asking. From `online`, `repose run` in any project puts it on your hardware.

`repose ls` then says where each machine runs:

```
$ repose ls
PROJECT     MEMORY       STATE    UP     AGENTS           HOST
todo-app *  1.4 GB used  running  2h14m  claude: working  box
api         small        running  3d     -                repose
```

`repose status` says it in a `host` row, and a project's `--json` carries `host_name` beside `host_id`.

To name it yourself, `repose host add box`. A name is 1 to 32 characters of `a-z`, `0-9` and `-`. It is yours alone: another account may use the same one.

On the dashboard, **New project** has **Runs on** under **Options** once you have a host: your host, or repose's servers, the same choice as `--host`; repose's servers are there only when your plan runs machines on them. On the Own hardware plan with no host yet, the form says `You have no host of your own yet.`, with **Add a Linux box or Mac mini**, and **Create** waits for a host. The line under the name says where the machine will run before you open it. With more than one host it lists each with its state, after **Any of your hosts**, the default, which takes the one with the most room. For one host, the line also says what it has free and how many machines run there (`3.2 GB free · 2 running`), and on a Mac the room its running machines leave (`12 GB room · 1 running`); when it is full the form says so, with a **Stop** for each machine running there and **Make it on repose's servers**, and **Create** waits until there is room or **Runs on** is repose's servers. With no machine running there it says what the host has free and what a machine needs instead, `box has 512 MB free and a machine needs 1 GB. Free memory on it.` While your host is waiting, **Create** makes the machine and it waits for the host, with **Make it on repose's servers** and **Wait for it**; while it is offline, **Create** is refused in the same words, with **Make it on repose's servers**. **Make it on repose's servers** is there only when your plan runs machines on repose's servers; on the Own hardware plan an offline host's refusal ends `Switch it on, or wake it from sleep.` Settings → Hosts adds, lists and removes hosts, and restarts a Mac ([through repose](#restart-your-mac-through-repose-and-your-machines-keep-their-memory)). **Add a host** takes a name, or none, and shows the step to run on the machine once, the Linux installer first and the Mac's step second, each with a copy button; it is not shown again, and a host that is still waiting can be removed and added again for a fresh one. The list shows each host's state (`expired` for one whose install never finished and whose join token has run out: remove it and add it again), its memory and cores and what it has free for machines, how many of your machines are on it and how many are running (on a Mac, with what they hold together), and when it last answered.

## Starting a machine takes a few seconds

On a bare-metal x86 box (6 cores, 64 GB, Ubuntu 24.04), `repose stop` and then `repose start` of a machine took 3.7 and 3.6 seconds, and a new machine was ready in 5.3 to 6.6 seconds; the first one, which also downloads the base image, took 24 to 48 seconds. Measured on 2026-11-23.

On an M4 Mac mini, `repose start` of a stopped machine returned in 3.6 to 3.7 seconds and answered ssh 0.8 seconds later, and `repose run` from an empty folder was ready in 9 to 10 seconds, once the base image was on the Mac; from a repository, with its files to copy, it took 12 to 34 seconds, 16 at the median. The first machine after a new base image also downloads that image, about 3 GB, which took 100 seconds. Measured on 2026-11-26 and 2026-11-27.

Once it is running it is a machine like any other: Claude Code showed its first screen in 0.4 seconds and opencode in 1.4 to 1.5, and `repose run -d --agent opencode -p` returned in about a second. Measured on 2026-11-26.

## When your hardware is offline

A host that is rebooting, off, asleep, or off the network stops answering repose. After 90 seconds `repose host ls` says `offline` and names how long it has been quiet:

```
HOST  STATE    MEMORY  MACHINES  RUNNING  LAST SEEN
box   offline  64 GB   2         1        14m ago
```

`repose ls` says the same under each machine on it, and so does the dashboard:

```
PROJECT     MEMORY  STATE    UP     AGENTS           HOST
todo-app *  -       running  2h14m  claude: working  box
todo-app: your host box has not answered for 14m.
```

`repose run` and `repose attach` wait up to 10 minutes for the host and then give up; `repose start` is refused while it is quiet, because a stopped machine's disk is on that host and nowhere else. A new machine is not made there: `repose run` says the same sentence and asks `Run it on repose's servers instead? [y/N]` when your plan runs machines there. Without a terminal it exits 8 with the sentence and `repose run --host repose`, which makes it on repose's servers. On the Own hardware plan it exits 8 with the sentence and `Switch it on, or wake it from sleep.`

A host that is only off the network keeps running your machines, and they are reachable again, with whatever the agents did meanwhile, soon after it answers: on an x86 box whose outbound UDP 51820 was dropped, `offline` came at 89 seconds and the machines kept running; once the network was back, `online` came 12 to 28 seconds later, and `repose exec` reached a machine about 20 seconds after that. A host you restart, shut down or lose power on stops them, and repose starts the ones that were running again once it is back: on an x86 box, two machines were running again 87 seconds after `sudo systemctl reboot`, which is under the 90 seconds that make a host `offline`. What they held in memory is gone, and what they wrote to disk is not; on a Mac, [restart it through repose](#restart-your-mac-through-repose-and-your-machines-keep-their-memory) and they keep their memory too. If the hardware is gone for good, [retire the offline host](#taking-it-off) with `repose host rm <name>` to free your host slot and clear its stranded machines with `repose rm`.

## Restart your Mac through repose and your machines keep their memory

`repose host restart` on the Mac, or **Restart…** for that host on the dashboard's Settings → Hosts from any computer, saves every running machine's memory to a file on the Mac (it parks them), then restarts the Mac. When you log in again, each machine comes back where it was: its programs, its tmux windows, an agent mid-task. On an M4 Mac mini with automatic login, three machines were parked in 9.0 to 9.2 seconds and were running again, memory and all, 52 to 55 seconds after the command, four times in a row, 12 machines of 12 with their memory. Measured on 2026-11-27.

A machine that cannot be parked stops the restart: the answer names it and why, nothing restarts, and the machines already parked run again. `repose host restart --force`, or **Restart anyway** on the dashboard, restarts all the same, and those machines start fresh. macOS saves a machine's memory only while the Mac's screen is unlocked, so on a locked Mac the restart is refused and nothing changes: `This Mac's screen is locked, and a locked Mac cannot save a machine's memory. Nothing restarted; unlock it and restart again.` Save your work in the Mac's own apps first: repose may restart the Mac without waiting for them. If the Mac has not restarted three minutes later (an app cancelled it), repose runs the parked machines again.

While the Mac restarts, `repose ls`, `repose status` and the dashboard show its machines `parked; mac-mini is restarting, and its memory is kept`. Until you log in, a parked machine waits, with its memory kept. `repose ls` shows it `running parked`, `repose status` and the dashboard say `parked; it waits for you to log in to mac-mini, and its memory is kept`, and `repose start` starts nothing. With automatic login on (System Settings → Users & Groups), the Mac logs you in itself and the machines come back without you, unless its screen was locked when it went down: macOS then logs in with the screen locked, and the machines wait for you to unlock it (`parked; it waits for you to unlock mac-mini`). A memory file nobody logs in to read is deleted six hours after the park, and its machine stops, to start fresh at the next `repose start`: a machine's memory is never kept on the disk longer than that.

**Any other restart loses the machines' memory**: Restart or Shut Down from the Apple menu, a macOS update that restarts on its own, a power cut or a crash. macOS ends every virtual machine the moment a restart begins, before anything can save it, measured on both restart paths. When the Mac is back, repose starts the machines that were running again, cold: their disks are as they were, and what they held in memory is gone. Stop or park anything you would miss before you restart the Mac yourself.

**FileVault.** With FileVault on, macOS waits at its unlock screen after a restart or a power cut, before it starts anything, so your machines wait too. A restart you begin with `sudo fdesetup authrestart` unlocks itself once.

Machines on repose's servers keep their memory across a server restart too ([when a machine's server restarts](/docs/lifecycle#when-a-machines-server-restarts)).

## Snapshots stay on its disk

Snapshots of machines on repose's servers go to cloud storage. **Snapshots of machines on your hardware are written to that machine's own disk, and repose keeps no copy.** If the disk dies, every snapshot of every machine on it dies with it, and so do the machines. Back the disk up yourself, or keep in your git remote anything you would miss. They share the space the machines' disks use: a volume of half of it, which costs what the snapshots hold. They are deleted on the host by the same rule as anywhere: after seven days, keeping a project's newest, at most seven a project, and a destroyed machine's last one for 30 days.

This is on purpose. The alternative is the keys to a storage bucket sitting on a machine in your house, which is a kind of credential repose does not keep anywhere ([secrets](/docs/secrets)).

So a destroyed machine's final snapshot is kept on the host too, for 30 days while the host is there: `repose rm` says `Its final snapshot is kept on your host box; removing the host deletes it.` [Taking the host off](#taking-it-off) deletes every snapshot on it. After that `repose ls --destroyed` and the dashboard show `gone with removed host box` in place of a date, and a restore is refused with `That snapshot was kept on your host box, which was removed, so it is gone; repose had no copy` and creates nothing.

## What runs on it, and what it reaches

Only your own projects run on your hardware; nobody else's is ever placed there. On repose's network it reaches the control plane and nothing else: not another host, not the gateway's own services. Repose reaches it over the tunnel the install sets up, the same way it reaches its own servers, with no port open on your side.

## Taking it off

```shell
repose host rm box
```

Repose asks once, naming how many snapshots the host keeps (`This deletes the 2 snapshots kept on it; repose has no copy.`), then stops placing projects there and retires the host.

On a Linux x86 box, removing the host leaves repose running there, holding its disk. `repose host rm` prints the line that takes it off, to run on the box as root:

```shell
curl -fsSL https://repose.run/install-host.sh \
  | sudo bash -s -- --uninstall
```

It stops hostd and the machines, and removes the machines' disks with `/var/lib/repose/guests.img`, or releases the `--device` disk with no signature left on it (its bytes are not overwritten). It also removes the tunnel, repose's firewall tables, its services, programs, accounts and files. The packages it installed from apt stay, and the kernel settings it changed, IP forwarding among them, last until the next boot. It refuses while the box is still a host on your account, so `repose host rm` comes first; `--force` skips that, and the host then stays on your account, offline, until you remove it. A second run finds nothing to do. `repose host rm --local` on the box prints the same line rather than running it.

Run on a Mac that is the host, the command also removes repose from it: hostd and its updater, every machine with its disk and snapshots, and repose's files and logs, so the memory and the disk are the Mac's again; sudo asks for your password for it. `repose host add` installs it again afterwards. Run anywhere else, the Mac is untouched and keeps running until you turn it off, and `repose host rm --local` on the Mac removes it.

Removing it from the Mac first is the other order, and it takes one more step. `repose host rm --local` works with no session and with repose unreachable, because it is your Mac and removing repose from it needs nobody's permission. The question it asks says how many machines go with it when your account can be read, and says that it could not be read when it cannot. The host stays on your account either way, holding machines that no longer have anywhere to run: wait until `repose host ls` shows it `offline` (about 90 seconds), run `repose host rm <name>` to retire it, and then `repose rm` each stranded machine.

A host that is answering and still holds machines is not removed. A machine does not move to other hardware, so `repose rm` each of them first (keep in your git remote anything you would miss), and `repose host rm` then tells you which are in the way.

A host that has **stopped** answering is removed, machines and all, because the alternative is a dead end: the machines on it cannot be destroyed while repose still believes the host may come back, so refusing to remove the host would leave you unable to do either, or to add a replacement. The question says how many machines go with it and that their disks were on that host; `--yes` skips it, as everywhere. Afterwards the machines are still listed and `repose rm` finishes each of them without the host. If the host was only asleep or rebooting, turn it on and wait for `online` instead: once a host is removed it cannot rejoin, and whatever was on its disk is gone.

Settings → Hosts has the same Remove, with the same question and the same machines named.

Once a host is off, your new projects go to repose's servers again if your plan buys memory there.

## What it costs

The [Own hardware plan](/docs/billing#own-hardware) is **$10 a month** for any number of hosts, with [14 days free and no card](/docs/billing#the-14-days-free) first, from when your first host joins, with up to three hosts (prices exclude tax). It buys no memory, disk or egress on repose's servers, so you cannot place machines there on this plan: your hardware's memory is the only cap on what runs at once, your disk the only cap on what you keep, and egress is not counted. Repose runs the gateway your SSH goes through, the control plane, the dashboard, notifications and triggers, which is what the plan pays for. There is no seat to wait for while repose is full.
