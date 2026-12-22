---
title: Workspace
description: Run agent threads across your machines, answer approvals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) to run agents across every project in your account from a browser. Click the **Workspace** logo in the left rail to return to **Projects**.

## Threads and machines

The left rail lists every machine and its state. Pick a machine to view threads, open a terminal, inspect git diffs or start a thread with any installed agent.

On a project's page you open its machine here with **Open in Workspace**, and a thread from **Threads**, which lists up to five, the ones that need you first. With messages from terminal agents too, you switch between **Threads** and **Messages**.

Opening `/workspace` leaves [paused and frozen](/docs/lifecycle#paused-and-frozen-machines) machines as they are.

You see a paused or frozen machine's threads in the rail, mobile inbox and command palette on every device. Selecting one or `/workspace/<machine>?thread=<id>` brings that machine back. You see **Resume** on a paused machine, **Thaw** on a frozen one and **Start** on a stopped one.

Click **New machine** to get the Projects page's form: you pick a name and size, and a [GitHub](/docs/connectors-github) repository to clone.

You get Workspace updates without a restart once turns, terminals and browser views finish, or when a paused or frozen machine comes back.

Switch the rail between **By machine**, **Groups** and **Most recent**, and filter inline. On a phone, the title lists one group or machine.

A row keeps its place while its agent works; drag to move it. Pin threads, rename with `F2`, or use `⌘+click`, `Shift+click`, or **Select** to mark done, group, or delete several at once. Drag a selection onto a group to move all of it there.

Pick **Subscribe** in a thread's menu for a chime when it stops or waits for you; it sends no [notification](/docs/notifications).

Your groups, sidebar view, read status, chat font size and default model sync across your devices; prompt drafts and panel widths stay on each device.

New threads, approved plans and triggers default to **YOLO**, keeping connector grants and secret prompts gated while saving agent, model and effort per machine. Switch **YOLO**, **Ask first** and **Plan only** anytime, including mid-turn.

**Regenerate title** refreshes a generated title; your renames stay.

You attach up to 50 MB per file and 512 MB per machine in chat; unreferenced files prune after 30 days.

## Context and compaction

You see how full the agent's context is in the composer, as the agent reports it. Click it to compact, when the agent can; `/compact` does the same.

While an agent compacts, the thread says so. You keep typing and queueing; **Stop** ends it with the context unchanged.

After it, you find a line in the thread where it happened, with the sizes and the summary when the agent gives them. A failed or stopped compaction says so there.

## Usage limits

At an agent's plan limit, your thread continues when the limit lifts within 12 hours, or when you start a stopped machine; the machine's preferences turn that off. **Continue with** another agent goes on now. The composer says when an account is at or near its limit.

## Search

Press `⌘F` to find in a thread and narrow by case, word, regex, prompts, replies or tools. Press `⌘⇧F` to search every machine, a resting or stopped one from threads this browser saved (200, 30 days, until sign-out).

## Agent logins

When a turn fails logged out, press **Log in to** its agent in the thread: the turn reruns once you are logged in ([more](/docs/agents#log-in)).

- **Continue** a closed login within 15 minutes of its start, or **Cancel** it.

## Slash commands, skills and inline shell

Type or tap `/` in the composer for commands and manual skills (`user-invocable: false` and built-ins stay hidden):

- `/btw <question>` answers a side question above the composer while the thread works, offers **Branch into thread**, and reopens the last answer when run alone.
- `/model [filter]` opens the agent and model picker; `/skills` opens the `$` skill picker.
- `/clear` starts a fresh provider session while keeping earlier turns visible.
- `/yolo`, `/ask` and `/plan` switch access and send an optional prompt.
- `/effort <level>` sets reasoning effort; `/thinking` toggles default thinking expansion; `/zoom [in|out|reset]` resizes text.

Type or tap `$` to insert skills; currency amounts, code and `!` commands ignore it. Prefix a prompt with `!` to run a shell command in the thread's worktree.

## Checkpoints, branches and PRs

Hidden Git checkpoints save before Turn 1 and after each turn without touching your index or branches. Use **Rewind** on any prompt to edit it again, with an option to restore files while keeping `.gitignore`d files.

Pick or create a worktree before Turn 1, switch or create branches when idle, and open linked PRs. Click `+N -M` for uncommitted or per-turn diffs, or **Ship / PR** to commit, push, pull or open a PR with a default-branch guardrail.

## File and folder viewer

Click any `file://` link, tool path, edited-file pill or repo path (or press `⌘K` → **Browse files** or type `@`) to open the split viewer. Hold `Alt` on a `file://` link to copy its path.

- **Tabs and lines:** single clicks preview; double-click pins. `#L10`, `#L10-L25` or `:10-25` highlight lines; click or `Shift+click` line numbers to copy or quote `@path:L...`.
- **Formats:** folders with filters and image grids; Markdown with `carousel` slides and Mermaid and Pele diagrams; text with diffs; images; SVG; sandboxed HTML; CSV/TSV tables; JSON/JSONL trees; and PDF/audio/video up to 50 MB.
- **Protected files:** reads `$HOME`, `/tmp` and worktrees. `.ssh`, `.gnupg`, `.aws`, `.kube`, `.repose`, `.config/gh`, agent auth, `.env` (except `.env.example`, `.env.sample`, `.env.template`, `.env.dist`) and private keys return `403`.

## Approvals and MCP servers

You answer, hold or dismiss `repose-ask` questions, secret prompts and [connector](/docs/connectors) grants in the inbox.

Structured mid-turn questions from `agy`, `claude`, `codex`, `gemini` or `opencode` open an interactive card in the thread, mobile inbox and Machine Access tab.

Questions pause even in **YOLO** mode.

Under **Machine → Access → MCP servers**, add, edit, toggle or remove HTTP/SSE or stdio servers in `~/.repose/mcp/user.json`, synced across all six agents with `${SECRET_NAME}` references.

## Isolated port previews

Open **Preview** on a running machine for ports `1024`–`65535` (excluding `5353`, `5355`, `5900`, `6080`, `6081`, `9224`–`9228`). Each preview mints a 15-minute signed `https://preview.repose.run/p/TOKEN/` link on an isolated origin with HTTP and WebSocket forwarding.

In the app menu at the top of **Preview**, type a name or a port to find an app or open a port.

## Shared browser and schedules

**Browser** opens the machine's [shared Chromium](/docs/machine#browser). **Schedules** lists and runs [schedule triggers](/docs/triggers#on-a-schedule) and webhooks.

## Peer agents and subagents

- **Incoming messages:** peer turns and `agent_wait` replies show sender and branch context. Click a row to read it, or the peer name to jump there.
- **Outgoing sends, delegations and broadcasts:** `agent_send` shows recipients and delivery status; `delegate_task` links to the delegated subagent or thread.
- **Subagents and steering:** active subagents appear in a **Subagents** strip with role, status and quick controls. Delegated subagents stay under their parent and bubble approvals up. Send **Steer** mid-turn on Claude Code, Codex, Antigravity, opencode or pi to guide a running turn; **Stop** interrupts cleanly without killing the session.

## Older machines

Machines created before Workspace shipped prompt you to restart for the latest [base update](/docs/machine#base-updates). You restart an older base to get **Agent logins**.

::: tabs
=== Dashboard
Click **Restart machine**, or **Projects** → your project → **Config** → **Restart**.
=== CLI
```
$ repose restart todo-app
```
:::

## Local daemon mode

Run `repose-workspace` locally without control-plane auth:

```
$ repose-workspace --mode=local --addr=127.0.0.1:4173
```

`--demo=false` hides sample machines; `--idle-timeout=30m` exits when idle.
