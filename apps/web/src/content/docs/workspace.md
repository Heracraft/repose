---
title: Workspace
search_title: Manage Claude Code and Codex threads in Workspace
description: Run agent threads across your machines, answer approvals, open terminals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) in a browser or [Repose Desktop](/docs/desktop).

## Threads and machines

The left rail lists machines and states; pick one for its threads or start one with any installed agent.

Each open thread gets a header tab with its files and side thread. Close one with `Alt+W` while the agent runs; switch with `Alt+1` to `9`. Click a tab's count for what the agent left.

On a project page, **Open in Workspace** opens its machine; **Threads** lists five, and **Messages** shows terminal agents.

`/workspace` reopens your last thread and leaves [paused and frozen](/docs/lifecycle#paused-and-frozen-machines) machines resting; opening a thread or typing wakes it. Actions show **Resume**, **Thaw** and **Start**. Right-click to [resize](/docs/machine#changing-the-size) a machine.

Switch the rail between **By machine**, **Groups** and **Most recent**. Phones show one group or machine.

Drag rows onto a group. Pin, rename with `F2`, or use `⌘+click`, `Shift+click` or **Select** to mark done, group or delete several. **Pick** → **Suggest done** selects threads that look finished.

Press `?` or `⌘/` for shortcuts, or `⌘,` for **Workspace settings** to search, rebind, or import `keybindings.json` (T3 Code, Orca, Claude Code). Right-click for actions; `Shift` + right-click opens the browser menu.

Pick **Subscribe** in a thread menu for a chime on stop or wait, without a [notification](/docs/notifications).

Groups, sidebar view, read status, font size, default model and shortcuts sync across devices; drafts, tabs and panel sizes stay local.

New threads, approved plans and triggers default to **YOLO**, keeping connector grants and secret prompts gated and saving agent, model and effort per machine. Switch **YOLO**, **Ask first** (edits, commands, fetches, MCP calls) and **Plan only**, mid-turn too.

In Claude Code, Codex, Gemini CLI and OpenCode, the mode wins over what you allowed there. What you denied stays denied.

In **Ask first**, an agent's `repose-workspace here`, `desk` and `handoff` need no approval.

You attach up to 50 MB per file and 512 MB per machine; unused files go after 30 days.

Workspace replaces private keys, OAuth callback tokens and stored [secrets](/docs/secrets) with `[REDACTED]` in threads, `/btw` answers, `!` output and search; agent session files on the machine keep raw output.

## Context and compaction

Click the context meter, or send `/compact`, to compact.

Keep typing and queueing meanwhile; **Stop** ends it with the context unchanged.

## Usage limits

At an agent's plan limit, your thread resumes when the limit lifts within 12 hours or a stopped machine starts (toggle in machine preferences). **Continue with** switches agents now.

## Search

Press `⌘F` in a thread, `⌘⇧F` for full transcripts and tool output, or `⌘K` and the rail filter for open and Done titles plus prose matches.

Press `Enter` on **Find by description** to rank threads with Haiku or Helium. Resting machines stay resting, search 200 titles and saved threads (200, 30 days, cleared on sign-out) and open read-only until **Start**. Recent threads pre-cache.

## Agent logins

When a turn fails logged out, press **Log in to** its agent; the turn then reruns ([more](/docs/agents#log-in)).

- **Continue** a closed login within 15 minutes of its start, or **Cancel** it.

## Slash commands, skills and inline shell

Type `/` in the composer for commands and manual skills (`user-invocable: false` and built-ins stay hidden):

- `/btw <question>` answers a side question mid-turn, offers **Branch into thread**, and reopens the last answer when run alone.
- `/model [filter]` opens the agent and model picker; `/skills` opens the `$` skill picker.
- `/clear` starts a fresh provider session while keeping earlier turns visible.
- `/yolo`, `/ask` and `/plan` switch access and send an optional prompt.
- `/effort <level>` sets reasoning effort; `/thinking` toggles default thinking expansion; `/zoom [in|out|reset]` resizes text.

Type `$` for skills, or `!` to run a shell command in the thread's worktree (50 s limit; **Run in terminal** has none).

With a [Mac host](/docs/own-hardware#voice-dictation-on-a-mac), tap the mic or press `⌥⇧D` (`Alt+Shift+D`, tap/hold, `Esc` cancels) to dictate in English. You send the text.

## Terminal and scripts

Press `Ctrl+J` (`⌘J`) or **Terminal** on the rail to start in the thread's worktree. Programs keep running when hidden or closed and [pause](/docs/lifecycle#paused-and-frozen-machines) with the machine. With `tmux`, `repose attach` shares the same windows.

**Scripts** lists the commands you save, with a folder and a `Ctrl+Shift+1` to `9` shortcut, and those in `package.json`, `Makefile` and `justfile`. Write secrets as `$NAME`; you save plain text.

Click `:PORT` above a terminal to preview the app.

## Checkpoints, branches and PRs

Workspace saves a hidden Git checkpoint around each turn, outside your index and branches. **Rewind** a prompt to edit it again, with or without restoring files. `.gitignore`d files stay.

Click the branch icon in a thread's head (or **...** on phones) for branch, checkout and PR. Click `+N -M` for uncommitted or per-turn diffs, or **Ship / PR** to commit, push, pull or open a PR.

## File and folder viewer

Click a `file://` link, tool path, edited-file pill or repo path (or press `⌘K` → **Browse files** or type `@`) to open the viewer. `Alt+click` copies a `file://` path.

- **Tabs and lines:** single clicks preview; double-click pins. `#L10`, `#L10-L25` or `:10-25` highlight lines; click or `Shift+click` line numbers to copy or quote `@path:L...`.
- **Formats:** folders, Markdown (`carousel`, Mermaid, Pele), diffs, images, SVG, sandboxed HTML, CSV/TSV, JSON/JSONL, and PDF/audio/video up to 50 MB.
- **Protected files:** reads `$HOME`, `/tmp` and worktrees. `.ssh`, `.gnupg`, `.aws`, `.kube`, `.repose`, `.config/gh`, agent auth, `.env` (except `.env.example`, `.env.sample`, `.env.template`, `.env.dist`) and private keys return `403`.

## Approvals and MCP servers

Answer, hold or dismiss `repose-ask` questions, secret prompts and [connector](/docs/connectors) grants in the inbox. Mid-turn questions from `agy`, `claude`, `codex`, `gemini` or `opencode` open in the thread, mobile inbox and Machine Access tab, in **YOLO** too.

Under **Machine → Access → MCP servers**, manage HTTP/SSE or stdio servers in `~/.repose/mcp/user.json`, synced across all six agents with `${SECRET_NAME}` references.

## Isolated port previews

**Preview** serves ports `1024`–`65535` (except `5353`, `5355`, `5900`, `6080`, `6081`, `9224`–`9228`) at a 60-minute `https://preview.repose.run/p/TOKEN/` link (HTTP/2, SSE, WebSocket, self-signed HTTPS), refreshing its cookie in place.

Click `http://localhost:<port>` in chat to preview it. The **Preview** menu picks a port or stops a server. Agent servers stay up while their thread is open and stop on done or delete.

## Shared browser and schedules

**Browser** opens [shared Chromium](/docs/machine#browser). **Schedules** edits the same [triggers](/docs/triggers#on-a-schedule) as the dashboard and CLI; triggers run headless unless set to **Workspace thread**.

## Peer agents and subagents

- **Incoming messages:** peer turns and `agent_wait` replies show sender and branch context. Click the peer name to jump there.
- **Outgoing sends and broadcasts:** `agent_send` shows recipients and delivery status.
- **Subagents:** click one to open beside its parent; `Alt+click` or **Open in split** pins any thread. Finished ones fold under their parent (`repose-workspace subagent clear --all` or `manage_subagent` clears them). Under a **YOLO** parent, tool prompts route to the parent; questions, grants and secrets still reach you. Lowering a parent's mode clamps its running subagents. **Stop** keeps the session.
- **Mid-turn messages:** `Enter` steers at the next step and `⌘↵` (`Ctrl+Enter`) sends next; flip defaults under **Workspace settings → Composer**. Gemini CLI waits, or pick **Interrupt**.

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

`--demo=false` hides sample machines; `--idle-timeout=30m` exits idle; `--isolate-dir DIR` runs a second daemon on a repose machine, with its own terminals.
