---
title: Your own Mac
description: What a Mac needs to host your machines, what fits on it, and how to restart it.
section: Start here
order: 3.5
---

You add a Mac like any other [host of your own](/docs/own-hardware#adding-it).

## What a Mac needs

- Apple silicon and macOS 14 or later.
- 8 GB of memory or more, and 10 GB of free disk.
- A Mac that doesn't sleep. repose keeps it awake while machines run, but closing a MacBook's lid still sleeps it.

## What fits on a Mac

- Run as many machines as fit. Each one can use up to half the Mac's cores and half its memory, 8 GB at most. macOS keeps 4 GB for itself.
- Each machine you start holds its full share of memory from then on, used or not. If the machines already running leave less than a share, your new machine starts with what is left of the memory and the cores, at least 2 GB and 2 cores. It gets its full share at its next start.
- The free memory you read in `repose host ls` is what your next machine gets.
- Idle machines give memory back only while you're logged in at the Mac's screen and it's unlocked. `repose host add` offers to turn off the auto-lock. See [When nobody is logged in](#when-nobody-is-logged-in).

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
- If repose can't save a machine, the Mac doesn't restart and you get the machine's name. A machine that stopped during the save has lost its memory already and starts fresh. `--force` restarts anyway.
- You need to be logged in at the Mac's screen, with the screen unlocked. If you aren't logged in, it asks whether to restart anyway, and the machines start fresh.
- Any other restart loses the machines' memory: the Apple menu, a macOS update, a power cut.
- You have 6 hours to log in, and `repose ls` shows until when. After that repose deletes the saved memory and stops the machine, and its next start is fresh.
- Stopping a machine that waits for your login deletes its saved memory.
- With FileVault on, the Mac waits at its unlock screen after a restart. `sudo fdesetup authrestart` unlocks it once.

## When nobody is logged in

A Mac mini you reach over ssh often has nobody logged in at its screen. Your machines start and run without a login, after a restart too. macOS saves a machine's memory only for a user logged in at the screen, so until you log in:

- Idle machines keep holding their memory.
- `repose host restart` can't keep the machines' memory.

To keep memory, log in at the Mac, have it log you in by itself after a restart, and leave it unlocked:

- **No screen:** set a password if your user has none (`sudo dscl . -passwd /Users/$USER`), turn on Screen Sharing with `sudo launchctl enable system/com.apple.screensharing` and `sudo launchctl load -w /System/Library/LaunchDaemons/com.apple.screensharing.plist`, then open `vnc://` and the Mac's address from another Mac.
- **Automatic login:** System Settings → Users & Groups → Automatically log in as. FileVault must be off.
- **Automatic lock:** run `sysadminctl -screenLock off -password -`. If the Mac still locks itself at the automatic login, run `sudo defaults write /Library/Preferences/com.apple.loginwindow autoLoginUserScreenLocked -bool false`.
