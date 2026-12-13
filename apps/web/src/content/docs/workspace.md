---
title: Workspace
description: Run agent threads across your machines, answer approvals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) in the dashboard to work across every project in your account from a browser.

## Threads and machines

The left rail lists every machine in your account with its state (`running`, `paused`, `frozen`, `stopped`, or a live transition such as `preparing`, `starting`, `stopping` or `restoring`). Pick a machine to view its threads, open a shell terminal, inspect git changes or start a new thread with any installed agent.

Opening `/workspace` leaves [paused and frozen](/docs/lifecycle#paused-and-frozen-machines) machines asleep so they use zero plan memory. Machine states refresh while the tab is open and catch up when you return to the tab or come back online, without waking resting or stopped machines.

Your browser caches thread titles and recent text previews for visited machines, so resting threads stay visible in the left rail, mobile inbox and command palette without waking the machine.

Select a cached thread or open a `/workspace/<machine>?thread=<id>` link to wake or thaw that machine and open the thread once it responds. Selecting a paused or frozen machine shows **Wake**, and stopped machines show **Start**.

The guest daemon (`repose-workspace`) starts on demand over a Unix socket and exits after 30 minutes with no open streams or running turns, so idle machines use zero RAM for it and open no TCP ports.

repose updates `repose-workspace` on running machines without a restart. Active agent turns, terminal sessions and browser views finish first, and resting machines update when they wake.

Pin a thread from its row menu to keep it above running threads. New threads, approved plans and triggers default to **YOLO**, skipping local tool and command approvals across all six agents while keeping connector grants and secret prompts gated.

Workspace generates a short title after your first message without overwriting a manual rename. Use **Regenerate title** in the thread menu to update it from the full conversation.

Switch between **YOLO**, **Ask first** and **Plan only** in the composer at any time, including mid-turn, and the running agent updates live. Shared stdio servers for `agy`, `gemini`, `opencode` and `codex` stop after 5 minutes idle.

## Slash commands, skills and inline shell

Type `/` in the composer (or tap `/` on mobile) to run Workspace commands, custom commands and manual skills for the active agent. Skills marked `user-invocable: false` and harness built-in skills stay hidden:

- `/btw <question>` (aliases `/aside` and `/side`) answers a read-only side question in a dismissible card above the composer using the current thread context. It runs while the thread is working, leaves thread history and the sidebar unchanged, and offers an optional **Branch into thread** action. Run `/btw` with no question to reopen the last side answer.
- `/model [filter]` opens the agent and model picker.
- `/clear` arms a fresh provider session for the next message while keeping earlier turns visible.
- `/compact [focus]` compacts conversation context on the active thread.
- `/skills` opens the `$` skill picker when skills exist for the active agent.
- `/yolo`, `/ask` and `/plan` switch thread access and send an optional prompt (`/full` and `/auto` alias `/yolo`).
- `/effort <level>` changes reasoning effort on models that support it.
- `/thinking` toggles expanding thinking blocks by default.
- `/zoom [in|out|reset]` resizes conversation text.

Type `$` at the start of a prompt or mid-sentence (or tap `$` on mobile) to insert one or more skills for the active agent. Currency amounts such as `$20/mo`, inline code, fenced code blocks and `!` shell commands do not open the picker.

Active `$skill` chips appear above the composer with a remove button. Workspace dispatches skill references to each agent's format across `claude`, `codex`, `agy`, `gemini`, `opencode` and `pi`.

Prefix a prompt with `!` (for example `!git status`) to run a command in the thread's active worktree and append its output as a tool turn.

## File and folder viewer

Click any `file://` link, tool-step file path, edited-file pill, or repository path in Workspace to open that file or folder in a split pane beside the thread (or press `⌘K` and choose **Browse files** or type `@` to search files). Hold `Alt` while clicking a `file://` link to copy the path instead.

- **Tabs and breadcrumbs:** Single clicks open an italic preview tab that subsequent clicks replace. Double-click a tab or open a file from the right-hand tree drawer to pin it. Click any breadcrumb segment to browse that folder or copy the path.
- **Line anchors and quoting:** Links ending in `#L10`, `#L10-L25`, or `:10-25` scroll to and highlight those lines. Click any line number (or `Shift+click` a range) to copy `path#L...` or quote `@path:L...` into the composer.
- **Folder gallery and explorer:** Folders render a sortable file list with hidden-file and filter controls. Folders holding images or SVGs show a thumbnail grid above the list.
- **Supported formats:** Markdown renders with a frontmatter property table, syntax-highlighted code blocks, relative links, and a **Preview | Code** switch. Code and text files support syntax highlighting, soft wrap, and an inline **File | Diff** switch when modified in git. Raster images support zoom, a transparency grid, a sibling filmstrip, and lightbox view. SVGs render as images (`Preview | Code`). HTML opens as **Code** with an opaque-origin sandboxed **Preview** option. CSV and TSV files render as sortable tables (`Table | Raw`), and JSON and JSONL render as collapsible trees (`Tree | Raw`). PDFs, audio, and video play inline up to 50 MB; larger files offer a `repose cp` command.
- **Protected files:** Workspace reads paths inside `$HOME`, `/tmp`, and active git worktrees. Secret directories (`.ssh`, `.gnupg`, `.aws`, `.kube`, `.repose`, `.config/gh`), agent auth files, `.env` files (other than `.env.example`, `.env.sample`, `.env.template`, and `.env.dist`), private key extensions, and files starting with a private key header return `403` and stay unread.

## Approvals

Pending questions, secret prompts and [connector](/docs/connectors) grants from `repose-ask` appear in the inbox across your machines. Answer, hold or dismiss them without switching to the CLI.

## Isolated port previews

Open the **Preview** tab on a running machine to load any dev server listening on ports `1024` through `65535` (except platform ports `5353`, `5355`, `5900`, `6080`, `6081` and `9224` through `9228`).

Each preview mints a 15-minute signed link under `https://preview.repose.run/p/TOKEN/` served by the edge gateway. Running previews on a separate origin keeps guest JavaScript away from your dashboard session while passing HTTP and WebSocket hot reload traffic to the guest.

## Shared browser and schedules

The **Browser** tab opens the machine's [shared Chromium](/docs/machine#browser) over the dashboard's browser stream so you can watch an agent navigate or sign in to a site yourself.

The **Schedules** tab lists and fires [schedule triggers](/docs/triggers#on-a-schedule) and webhooks configured on the active machine.

## Older machines

Machines created before Workspace shipped boot a base image without `repose-workspace`. When you open one in `/workspace`, the screen prompts you to restart it so it picks up the newest [base update](/docs/machine#base-updates).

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
