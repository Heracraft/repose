---
title: Workspace
description: Run agent threads across your machines, answer approvals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) to run agents across every project in your account from a browser.

## Threads and machines

The left rail lists every machine and its state (`running`, `paused`, `frozen`, `stopped`, or live transitions). Pick a machine to view threads, open a terminal, inspect git diffs or start a thread with any installed agent.

Opening `/workspace` leaves [paused and frozen](/docs/lifecycle#paused-and-frozen-machines) machines asleep at zero plan memory. Machine states refresh while open and on reconnect without waking resting machines.

Cached thread titles and previews keep resting threads browsable in the rail, mobile inbox and command palette. Selecting a cached thread or `/workspace/<machine>?thread=<id>` wakes that machine; resting machines show **Wake** and stopped ones show **Start**.

Click **New machine** to clone from connected [GitHub](/docs/connectors-github) repositories or paste a public `owner/repo` URL while drafting your prompt.

`repose-workspace` starts on demand over a Unix socket and exits after 30 minutes idle, using zero RAM and no TCP ports. Running machines update without a restart once turns, terminals and browser views finish; resting machines update on wake.

Switch the rail or mobile inbox between **By machine**, **Groups** and **Most recent**, filter inline, or sort by activity or creation date. Create custom groups, pin threads, hover rows for summaries, or rename with `F2`.

New threads, approved plans and triggers default to **YOLO**, keeping connector grants and secret prompts gated while saving agent, model and effort per machine. Switch **YOLO**, **Ask first** and **Plan only** anytime, including mid-turn.

Titles auto-generate after Turn 1 without overwriting manual renames (**Regenerate title** refreshes them). Shared `agy`, `gemini`, `opencode` and `codex` servers stop after 5 minutes idle.

## Slash commands, skills and inline shell

Type `/` in the composer (or tap `/` on mobile) for commands and manual skills (`user-invocable: false` and built-ins stay hidden):

- `/btw <question>` (aliases `/aside`, `/side`) answers a side question above the composer while the thread works, offers **Branch into thread**, and reopens the last answer when run alone.
- `/model [filter]` opens the agent and model picker; `/skills` opens the `$` skill picker.
- `/clear` starts a fresh provider session while keeping earlier turns visible; `/compact [focus]` compacts context.
- `/yolo`, `/ask` and `/plan` switch access and send an optional prompt (`/full`, `/auto` alias `/yolo`).
- `/effort <level>` sets reasoning effort; `/thinking` toggles default thinking expansion; `/zoom [in|out|reset]` resizes text.

Type `$` (or tap `$` on mobile) to insert skills; currency amounts (`$20/mo`), code and `!` commands ignore it. Active `$skill` chips work across `claude`, `codex`, `agy`, `gemini`, `opencode` and `pi`. Prefix a prompt with `!` (such as `!git status`) to run a shell command in the thread's worktree.

## Checkpoints, branches and PRs

Hidden Git checkpoints save under `refs/workspace/checkpoints/` before Turn 1 and after each turn without touching your index or branches. Use **Rewind** on any prompt to edit it again, with an option to restore files while keeping `.gitignore`d files.

Pick or create a worktree before Turn 1, switch or create branches when idle, and open linked PRs. Click `+N -M` for uncommitted or per-turn diffs, or **Ship / PR** to commit, push, pull or open a PR with a default-branch guardrail.

## File and folder viewer

Click any `file://` link, tool path, edited-file pill or repo path (or press `⌘K` → **Browse files** or type `@`) to open the split viewer. Hold `Alt` on a `file://` link to copy its path.

- **Tabs and lines:** single clicks preview; double-click pins. `#L10`, `#L10-L25` or `:10-25` highlight lines; click or `Shift+click` line numbers to copy or quote `@path:L...`.
- **Formats:** folders with filters and image grids; Markdown (**Preview | Code**) with `carousel` slides, Mermaid diagrams, alerts, task lists, `<details>` blocks and lightbox images; text (**File | Diff**); images; SVG; sandboxed HTML; CSV/TSV (**Table | Raw**); JSON/JSONL (**Tree | Raw**); and PDF/audio/video up to 50 MB.
- **Protected files:** reads `$HOME`, `/tmp` and worktrees. `.ssh`, `.gnupg`, `.aws`, `.kube`, `.repose`, `.config/gh`, agent auth, `.env` (except `.env.example`, `.env.sample`, `.env.template`, `.env.dist`) and private keys return `403`.

## Approvals and MCP servers

Pending `repose-ask` questions, secret prompts and [connector](/docs/connectors) grants appear in the inbox to answer, hold or dismiss.

Structured mid-turn questions from `agy`, `claude`, `codex`, `gemini` or `opencode` (`ask_question`, `AskUserQuestion`, `request_user_input`) open an interactive card in the thread, mobile inbox and Machine Access tab.

Pick numbered single- or multi-select options, type into **Other**, or use `1`–`9`, arrows, `Enter` and `Esc`. Questions pause even in **YOLO** mode and collapse to a summary after submit.

Under **Machine → Access → MCP servers**, add, edit, toggle or remove HTTP/SSE or stdio servers in `~/.repose/mcp/user.json`, synced across all six agents with `${SECRET_NAME}` references.

## Isolated port previews

Open **Preview** on a running machine for ports `1024`–`65535` (excluding `5353`, `5355`, `5900`, `6080`, `6081`, `9224`–`9228`). Each preview mints a 15-minute signed `https://preview.repose.run/p/TOKEN/` link on an isolated origin with HTTP and WebSocket forwarding.

## Shared browser and schedules

**Browser** opens the machine's [shared Chromium](/docs/machine#browser). **Schedules** lists and runs [schedule triggers](/docs/triggers#on-a-schedule) and webhooks.

## Peer agents and subagents

Open **Agent Comms** from the rail, header or command palette to follow cross-agent traffic live:

- **Channels and pair chats:** switch between **All activity**, **Broadcasts** and 1-to-1 peer threads (`peerA ↔ peerB`), or jump to a peer's thread.
- **In-thread cards:** incoming peer messages render with sender, branch and thread jump; outgoing `agent_send` steps show live status (`Queued`, `Delivered`, `Woke`, `Replied`).
- **Message or broadcast:** pick a reachable Workspace or tmux peer, or `@all` (up to 3,840 bytes, kept in guest memory).
- **Inspector summary:** Machine **Agents** shows live peers (`Workspace`, `tmux`, `Inbox`), recent exchanges, **Steer peer** and **Open Comms**. Subagent turns show a **Subagents** strip with role, status, steps and duration.

## Older machines

Machines created before Workspace shipped prompt you to restart for the latest [base update](/docs/machine#base-updates).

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

Pass `--demo=false` to hide sample machines and `--idle-timeout=30m` to exit when idle.
