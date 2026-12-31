---
title: Claude Code on a Mac mini
search_title: Run Claude Code on a Mac mini in isolated Linux VMs
description: Turn a Mac mini into a server for Claude Code and Codex. Each project gets its own Linux virtual machine, and you reach it from anywhere.
section: Tutorials
order: 18
---

A Mac mini at home can run your agents around the clock. Run Claude Code with full permissions in your own macOS account, though, and it reaches your files, your browser and every project on the Mac.

With repose, each project on the Mac gets its own Linux virtual machine. An agent has `sudo` inside its machine and no way into macOS or the project next door.

## What you need

- A Mac mini or Mac Studio with Apple silicon and macOS 14 or later.
- 16 GB of memory and 10 GB of free disk.
- A laptop to work from. macOS and Linux work, and Windows through WSL.

## 1. Add the Mac

On the Mac mini:

```
curl -fsSL https://repose.run/install.sh | sh
repose login
repose host add
```

Enter the Mac's password when it asks. The Mac connects out to repose, so you open no port on your router and need no VPN.

## 2. Start an agent from your laptop

On your laptop, in a project:

```
curl -fsSL https://repose.run/install.sh | sh
repose login
repose run -p "upgrade to React 19 and fix the tests"
```

New projects go to your Mac. `repose run` copies the folder there, uncommitted work included, and attaches you. Log in to Claude Code once, and your other machines on that Mac are logged in too.

Close the laptop and the agent keeps working. `repose attach` brings you back from any network.

## How many projects fit

Each machine takes up to half the Mac's cores and memory, 8 GB at most, and macOS keeps 4 GB. When a project goes quiet, repose pauses its machine. While you're logged in to the Mac, repose then saves the machine's memory to disk and gives the space back.

If the Mac is full, repose refuses a new machine and names the ones you can stop. [How many machines fit](/docs/own-hardware#how-many-machines-fit) has the details.

## Leave it running

- repose keeps the Mac awake while a machine on it runs.
- Restart the Mac with `repose host restart`. It saves your running machines' memory and brings them back when you log in.
- With FileVault on, a Mac waits at its unlock screen after a power cut, and nothing starts until you unlock it.
- With no screen attached, set up [login without a display](/docs/own-hardware#nobody-logged-in).

## Undo

repose snapshots each machine at every stop and once a night. When an agent wrecks one, [restore the last snapshot](/docs/lifecycle#restore-a-snapshot).

Snapshots stay on the Mac's disk. Push what you'd miss to your git remote.

## What stays on macOS

The machines run Linux, so Xcode builds and the iOS Simulator don't work in them. Web, backend, Python, Go, Rust and Docker projects do.

## Price

[Your own hardware](/docs/billing#your-own-hardware) is $10 a month for any number of Macs and Linux servers, with 14 days free and no card. You keep using your own Claude or OpenAI plan.
