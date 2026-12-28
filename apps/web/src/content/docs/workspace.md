---
title: Workspace
description: Run agent threads across your machines, answer approvals, open terminals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) in a browser or [Repose Desktop](/docs/desktop).

## Threads and machines

The left rail lists every machine and its state. Pick one to see its threads or start one with any installed agent.

The right-edge rail opens **Preview**, **Browser**, **Files**, **Machine** and **Terminal**.

On a project's page, **Open in Workspace** opens its machine and **Threads** lists five, those needing you first. Switch to **Messages** for agents in a terminal.

Opening `/workspace` reopens your last thread and leaves [paused and frozen](/docs/lifecycle#paused-and-frozen-machines) machines resting. Selecting one of their threads wakes it. Actions show **Resume** (paused), **Thaw** (frozen) and **Start** (stopped).

**New machine** takes a name, a size and a [GitHub](/docs/connectors-github) repository to clone.

Workspace updates without stopping turns, queued messages or servers.

Switch the rail between **By machine**, **Groups** and **Most recent**. A phone's title lists one group or machine.

Drag a row to move it. Pin threads, rename with `F2`, or use `⌘+click`, `Shift+click`, or **Select** to mark done, group, or delete several at once. Drag a selection onto a group.

Press `?` or `Ctrl+/` for the shortcuts.

Pick **Subscribe** in a thread's menu for a chime when it stops or waits for you, without a [notification](/docs/notifications).

Your groups, sidebar view, read status, font size and default model sync across devices; drafts and panel sizes stay local.

New threads, approved plans and triggers default to **YOLO**, keeping connector grants and secret prompts gated while saving agent, model and effort per machine. Switch **YOLO**, **Ask first** (edits, commands, fetches, MCP calls) and **Plan only**, also while the agent works.

In Claude Code, Codex, Gemini CLI and OpenCode, the mode wins over what you allowed there. What you denied stays denied, in **YOLO** too.

**Regenerate title** refreshes a generated title; your renames stay.

You attach up to 50 MB per file and 512 MB per machine; unused files go after 30 days.

## Context and compaction

The composer shows how full the context is; click it, or send `/compact`, to compact.

Keep typing and queueing meanwhile; **Stop** ends it with the context unchanged.

## Usage limits

At an agent's plan limit, your thread continues when the limit lifts within 12 hours, or when you start a stopped machine; the machine's preferences turn that off. **Continue with** another agent goes on now.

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

Type or tap `$` to insert skills; currency amounts, code and `!` commands ignore it. Prefix a prompt with `!` to run a shell command in the thread's worktree, even mid-turn. It ends after 50 seconds; **Run in terminal** does not.

## Terminal and scripts

Press `Ctrl+J` (`⌘J`) or pick **Terminal** on the rail. It starts in the thread's worktree. Hide the panel or close the page and your programs stay, [paused](/docs/lifecycle#paused-and-frozen-machines) with the machine. With `tmux`, `repose attach` shows the same windows.

**Scripts** lists the commands you save, with a folder and a `Ctrl+Shift+1` to `9` shortcut, and those in `package.json`, `Makefile` and `justfile`. You save them as plain text, so write a secret as `$NAME`.

Click `:PORT` above a terminal to preview the app.

## Checkpoints, branches and PRs

Workspace saves a hidden Git checkpoint around each turn, outside your index and branches. **Rewind** a prompt to edit it again, with or without restoring files. `.gitignore`d files stay.

Pick or create a worktree before Turn 1, switch or create branches when idle, and open linked PRs. Click `+N -M` for uncommitted or per-turn diffs, or **Ship / PR** to commit, push, pull or open a PR with a default-branch guardrail.

## File and folder viewer

Click any `file://` link, tool path, edited-file pill or repo path (or press `⌘K` → **Browse files** or type `@`) to open the split viewer. Hold `Alt` on a `file://` link to copy its path.

- **Tabs and lines:** single clicks preview; double-click pins. `#L10`, `#L10-L25` or `:10-25` highlight lines; click or `Shift+click` line numbers to copy or quote `@path:L...`.
- **Formats:** folders with filters and image grids; Markdown with `carousel` slides and Mermaid and Pele diagrams; text with diffs; images; SVG; sandboxed HTML; CSV/TSV tables; JSON/JSONL trees; and PDF/audio/video up to 50 MB.
- **Protected files:** reads `$HOME`, `/tmp` and worktrees. `.ssh`, `.gnupg`, `.aws`, `.kube`, `.repose`, `.config/gh`, agent auth, `.env` (except `.env.example`, `.env.sample`, `.env.template`, `.env.dist`) and private keys return `403`.

## Approvals and MCP servers

Answer, hold or dismiss `repose-ask` questions, secret prompts and [connector](/docs/connectors) grants in the inbox.

Questions in mid-turn from `agy`, `claude`, `codex`, `gemini` or `opencode` open a card in the thread, mobile inbox and Machine Access tab, even in **YOLO**.

Under **Machine → Access → MCP servers**, add, edit, toggle or remove HTTP/SSE or stdio servers in `~/.repose/mcp/user.json`, synced across all six agents with `${SECRET_NAME}` references.

## Isolated port previews

Open **Preview** for ports `1024`–`65535` (excluding `5353`, `5355`, `5900`, `6080`, `6081`, `9224`–`9228`). Each preview mints a 60-minute `https://preview.repose.run/p/TOKEN/` link with HTTP/2, SSE, WebSocket and self-signed HTTPS support, refreshing its cookie without reloading.

Click `http://localhost:<port>` in chat to open it in **Preview**. Its menu picks a port or stops a server. Agent servers stay up while their thread is open and stop on done or delete.

## Shared browser and schedules

**Browser** opens the machine's [shared Chromium](/docs/machine#browser). **Schedules** lists and runs [schedule triggers](/docs/triggers#on-a-schedule) and webhooks.

## Peer agents and subagents

- **Incoming messages:** peer turns and `agent_wait` replies show sender and branch context. Click the peer name to jump there.
- **Outgoing sends and broadcasts:** `agent_send` shows recipients and delivery status.
- **Subagents:** a turn lists its subagents; click one to read it beside its parent, until you open an unrelated thread. `Alt+click` any thread, or pick **Open in split**, to keep it there. Completed subagents fold under their parent until you open it or clear them (`repose-workspace subagent clear --all`), and route approvals there. **Stop** keeps the session.
- **Mid-turn messages:** what you send steers the running turn at the next step. Pick **Send next** (**Queue** on a phone) to hold it until the turn ends. On Gemini CLI it waits, or pick **Interrupt**.

## Older machines

Older machines ask for a [base update](/docs/machine#base-updates) to get **Agent logins**.

::: tabs
=== Dashboard
Click **Restart machine**, or **Projects** → your project → **Config** → **Restart**.
=== CLI
```
$ repose restart todo-app
```
:::

## Local daemon mode

Run `repose-workspace` without control-plane auth:

```
$ repose-workspace --mode=local --addr=127.0.0.1:4173
```

`--demo=false` hides sample machines; `--idle-timeout=30m` exits idle; `--isolate-dir DIR` runs a second daemon on a repose machine, with terminals of its own.
