---
title: Workspace
description: Run agent threads across your machines, answer approvals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) in the dashboard to work across every project in your account from a browser.

## Threads and machines

The left rail lists every machine in your account with its state (`running`, `paused`, `frozen`, `stopped`, or live transitions). Pick a machine to view threads, open a shell terminal, inspect git changes or start a thread with any installed agent.

Opening `/workspace` leaves [paused and frozen](/docs/lifecycle#paused-and-frozen-machines) machines asleep using zero plan memory. Machine states refresh while the tab is open and when you return online, without waking resting or stopped machines.

Your browser caches thread titles and recent previews so resting threads stay visible in the rail, mobile inbox and command palette. Select a cached thread or `/workspace/<machine>?thread=<id>` link to wake that machine; resting machines show **Wake** and stopped ones show **Start**.

Click **New machine** to start from a connected [GitHub](/docs/connectors-github) repository (with search, pagination and **Refresh**). Without GitHub connected, paste a public `owner/repo` URL; repose clones it on start while you draft a prompt.

`repose-workspace` starts on demand over a Unix socket and exits after 30 minutes idle, using zero RAM and no TCP ports. Running machines update without a restart after active turns, terminals and browser views finish; resting machines update on wake.

Switch the rail or mobile inbox between **By machine**, **Groups** and **Most recent**, filter inline, or sort by activity or creation date. Create custom groups, collapse headers with urgent-status dots, hover rows for summary cards, or navigate and rename with arrow keys and `F2`.

Pin a thread to keep it on top. New threads, approved plans and triggers default to **YOLO**, keeping connector grants and secret prompts gated while saving agent, model and effort per machine.

Workspace generates a short title after Turn 1 without overwriting manual renames; use **Regenerate title** in the thread menu to refresh it. Switch **YOLO**, **Ask first** and **Plan only** anytime, including mid-turn. Shared stdio servers for `agy`, `gemini`, `opencode` and `codex` stop after 5 minutes idle.

## Slash commands, skills and inline shell

Type `/` in the composer (or tap `/` on mobile) for Workspace commands, custom commands and manual skills (`user-invocable: false` and built-in skills stay hidden):

- `/btw <question>` (aliases `/aside`, `/side`) answers a read-only side question above the composer while the thread works, leaves history and the sidebar unchanged, and offers **Branch into thread**. Run `/btw` alone to reopen the last answer.
- `/model [filter]` opens the agent and model picker.
- `/clear` arms a fresh provider session while keeping earlier turns visible.
- `/compact [focus]` compacts context on the active thread.
- `/skills` opens the `$` skill picker when skills exist.
- `/yolo`, `/ask` and `/plan` switch thread access and send an optional prompt (`/full`, `/auto` alias `/yolo`).
- `/effort <level>` sets reasoning effort on supported models.
- `/thinking` toggles expanding thinking blocks by default.
- `/zoom [in|out|reset]` resizes conversation text.

Type `$` anywhere in a prompt (or tap `$` on mobile) to insert skills; currency amounts (`$20/mo`), code spans, fenced blocks and `!` commands ignore it. Active `$skill` chips dispatch across `claude`, `codex`, `agy`, `gemini`, `opencode` and `pi`.

Prefix a prompt with `!` (such as `!git status`) to run a command in the thread's worktree as a tool turn.

## Checkpoints, branches and PRs

Workspace saves hidden Git checkpoints under `refs/workspace/checkpoints/` before Turn 1 and after each turn without touching your index or branch list. Use **Edit from here** on any user message to rewind (with or without restoring files while keeping `.gitignore`d files) and reload the prompt.

Below the composer, pick or create a worktree before Turn 1, switch or create branches when idle, and open linked PRs. Click `+N -M` in the header for uncommitted or per-turn diffs, or **Ship / PR** to commit, push, pull or open a PR with a default-branch guardrail.

## File and folder viewer

Click any `file://` link, tool path, edited-file pill or repo path to open it in a split pane (or press `⌘K` → **Browse files** or type `@`). Hold `Alt` on a `file://` link to copy the path.

- **Tabs and breadcrumbs:** Single clicks open a preview tab; double-click or open from the tree drawer to pin. Click breadcrumbs to browse or copy paths.
- **Line anchors and quoting:** `#L10`, `#L10-L25` or `:10-25` highlight lines. Click or `Shift+click` line numbers to copy `path#L...` or quote `@path:L...`.
- **Folders and formats:** Folders list files with filters, hidden-file toggles and image/SVG grids. Supports Markdown (**Preview | Code**), text (**File | Diff**), images (zoom/lightbox), SVG, sandboxed HTML, CSV/TSV (**Table | Raw**), JSON/JSONL (**Tree | Raw**), and PDF/audio/video up to 50 MB (larger files show `repose cp`).
- **Protected files:** Reads `$HOME`, `/tmp` and worktrees. Secret directories (`.ssh`, `.gnupg`, `.aws`, `.kube`, `.repose`, `.config/gh`), agent auth files, `.env` files (except `.env.example`, `.env.sample`, `.env.template`, `.env.dist`) and private keys return `403`.

## Approvals and MCP servers

Pending questions, secret prompts and [connector](/docs/connectors) grants from `repose-ask` appear in the inbox across your machines to answer, hold or dismiss.

Open **Machine → Access → MCP servers** on a running machine to add, edit, toggle or remove remote HTTP/SSE or stdio MCP servers. Changes save to `~/.repose/mcp/user.json` and sync across all six agents using `${SECRET_NAME}` references without modifying Repose connectors.

## Isolated port previews

Open **Preview** on a running machine to load dev servers on ports `1024`–`65535` (except platform ports `5353`, `5355`, `5900`, `6080`, `6081` and `9224`–`9228`).

Each preview mints a 15-minute signed `https://preview.repose.run/p/TOKEN/` link on a separate origin, isolating guest JavaScript from your dashboard session while forwarding HTTP and WebSocket hot reload.

## Shared browser and schedules

The **Browser** tab opens the machine's [shared Chromium](/docs/machine#browser). The **Schedules** tab lists and fires [schedule triggers](/docs/triggers#on-a-schedule) and webhooks.

## Peer agents and subagents

The Machine **Agents** tab lists live peers (`working`, `idle`, `needs input`), cross-agent messages and a **Steer peer** box (up to 3,840 bytes, in memory). Turns with spawned subagents show a **Subagents** strip with role, status, step count and elapsed time.

## Older machines

Machines created before Workspace shipped boot a base image without `repose-workspace`. Opening one in `/workspace` prompts you to restart it for the newest [base update](/docs/machine#base-updates).

::: tabs
=== Dashboard
Click **Restart machine** on the Workspace card, or **Projects** → your project → **Config** → **Restart**.
=== CLI
```
$ repose restart todo-app
```
:::

## Local daemon mode

Run `repose-workspace` on a machine or laptop to serve the same UI against local checkouts without control-plane auth:

```
$ repose-workspace --mode=local --addr=127.0.0.1:4173
```

Pass `--demo=false` to hide sample machines and `--idle-timeout=30m` to exit when idle.
