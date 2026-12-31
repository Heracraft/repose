---
title: Quickstart
search_title: repose docs: dev environments for Claude Code and Codex
description: Install the CLI, hand an agent a task on your project's own machine, and close the laptop.
section: Start here
order: 1
---
repose gives each project a fresh Linux machine with your code, tools and logins already on it. An agent there runs for hours with full permissions, on a task you handed it and walked away from. If it fucks up, restore from a [snapshot](/docs/lifecycle#snapshots).

You need Linux or macOS (on Windows, use WSL). macOS has had less testing; [feedback](https://repose.fider.io) is welcome.

## 1. Install and log in

```
curl -fsSL https://repose.run/install.sh | sh
repose login
```

Or paste [one block](/docs/install#set-up-by-an-agent) into the coding agent on your computer, and it sets repose up for you.

## 2. Choose a plan

A plan is a flat monthly price, however long your machines run. The first week is free. Plans are at [repose.run/billing](https://repose.run/billing), or run machines on [your own hardware](/docs/own-hardware).

## 3. Hand it a task

```
cd ~/code/your-project
repose run -p "write tests for src/billing.ts and commit them"
```

```text
✓ Created your-project (large)  6.0s
Connected to your-project (large)
Synced: 3 modified, 1 untracked (2 new commits)  0.5s
Logins copied: gh, git
Ready in 7.5s.
```

- The first run makes the machine and copies your folder to it, uncommitted work included.
- Claude Code skips permission prompts. The machine is isolated, so that is safe ([permissions](/docs/agents#permissions)).
- Log Claude Code in once, on the machine. Your laptop's Codex, opencode and GitHub CLI logins come along.

To paste a screenshot, press `Cmd+V` or `Ctrl+V` in the agent's window, or drag a file onto the terminal.

## 4. Close the laptop

Detach with `Ctrl-b` then `d`, and close the laptop. [The agent keeps working](/docs/keep-claude-code-running).

Come back from any computer:

```
repose attach your-project
```

## 5. Get the work back

`git fetch repose` on your laptop brings the agent's commits over ([getting work back](/docs/sync#getting-work-back)). If you keep working on the laptop, `repose sync` sends your new work to the machine and leaves the agent's commits on their branch.

When you're done, leave the machine. After about 15 minutes with nothing running it [pauses](/docs/lifecycle#paused-and-frozen-machines), and after an hour paused it freezes. It resumes or thaws when you come back. Or stop it:

```
repose stop
```

Stopping fetches nothing. Its line counts the commits and files the machine has that your laptop lacks, and the snapshot keeps them. Fetch before you stop: `git fetch repose` needs the machine running. The next `repose run` or `repose attach` starts it again in about 5 seconds with your files where you left them.
