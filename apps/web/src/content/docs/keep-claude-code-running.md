---
title: Keep Claude Code running with the laptop closed
description: Claude Code stops when your laptop sleeps. Compare four ways to keep it working, then move your project to a machine that stays up.
section: Tutorials
order: 17
---

Closing the lid puts the laptop to sleep, and Claude Code sleeps with it. To keep it working, keep the laptop awake or run Claude Code somewhere else.

## Four ways

| Way | What you do | What you live with |
| --- | --- | --- |
| Keep the laptop awake | `caffeinate -i claude` on macOS, or `systemd-inhibit --what=sleep:idle:handle-lid-switch claude` on Linux | A Mac still sleeps when you close the lid. The agent can reach your whole laptop. |
| tmux on a server | Rent a server, install Claude Code, run `tmux new -A -s claude` | You copy the code over, install the tools and keep the server patched. |
| [Claude Code in the cloud](https://code.claude.com/docs/en/claude-code-on-the-web) | Start a session at claude.ai/code | It runs Claude Code only, on Anthropic's servers. |
| A repose machine | `repose run` in your project | You pay for a [plan](/docs/billing), or use [your own server or Mac](/docs/own-hardware). |

repose gives each project its own Linux virtual machine with Claude Code installed. The first week is free.

## 1. Start Claude Code on a machine

```
curl -fsSL https://repose.run/install.sh | sh
repose login
cd ~/code/your-project
repose run -p "fix the flaky checkout test and commit"
```

`repose run` copies the folder as it is: uncommitted changes, untracked files and `.env` files included. Your Claude Code settings, skills and MCP servers [come along](/docs/agents#your-agent-setup-comes-along).

Claude Code asks you to log in the first time. Your next machines on the same host are logged in already.

## 2. Close the laptop

Press `Ctrl-b`, then `d`, or close the terminal. Claude Code keeps working.

Come back from any computer:

```
repose attach your-project
```

To hear when it's done or has a question, turn on [notifications](/docs/notifications) in your browser, by email or on your phone.

## 3. Bring the commits back

```
git fetch repose
```

You review the agent's branch on your laptop as you would a colleague's. [Git with repose](/docs/tutorial-git) has the rest.

## Move a conversation you already started

You're halfway through a session on the laptop and have to leave. In the project's folder:

```
repose run --session
```

You get this folder's newest Claude Code conversation on the machine, and continue it there. `repose sessions` lists the others.

## Permission prompts

A prompt nobody answers stops a long run. On a repose machine Claude Code [doesn't ask](/docs/agents#permissions), because the machine is all it can reach. Your laptop and your other projects are out of reach.

Take a snapshot before a risky job, and restore it if the job goes wrong:

```
repose snapshots create
```

## Leave it for days

The machine stays up while an agent works. After 15 minutes with nobody attached and no agent working, it [pauses](/docs/lifecycle#paused-and-frozen-machines), and it resumes with its processes when you come back.

To start Claude Code while you're away, use a [schedule or a webhook](/docs/triggers).
