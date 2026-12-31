---
title: Run and attach
search_title: Run and attach to remote coding agent sessions
description: Start an agent with a prompt, detach and come back, run several at once, and drop files in.
section: Using repose
order: 10
---

Start an agent, close the laptop, come back to it. Everything on the machine keeps running.

## Start an agent with a prompt

```
$ repose run -p "move dates to Temporal, fix the tests"
```

`run` starts the machine if it's stopped, starts the agent in a tmux window and attaches you. A new machine gets [your checkout](/docs/sync) first.

- `-d` starts the agent and keeps your shell.
- `--agent` picks [another agent](/docs/agents).
- Without `-p`, `run` attaches you where you were.

## Start from a GitHub repository

```
$ repose run --repo heracraft/todo-app
```

- You don't need a checkout on your laptop. repose clones the repository onto the machine from GitHub, and you land in it.
- With the [GitHub app](/docs/connectors-github), you can start from a private repository you gave the app. Without it, you can start from public repositories only.
- You can also start from a GitHub repository in **Workspace** (`/workspace`) or **Projects** (`/projects`): pick a connected repository, click **Refresh** for repositories you just created, or paste a public `owner/repo` URL when GitHub is not connected.
- Run the same command again, or `repose run` in a checkout of the repository, and you get the same machine.
- If the clone fails, you see why in the terminal and in your [notifications](/docs/notifications). Fix the cause, then run `repose restart`.

## Detach and come back

Press `Ctrl-b`, then `d`. Closing the terminal does the same.

```
$ repose attach
```

From outside the checkout, name the project: `repose attach todo-app`. A stopped machine starts first.

On the dashboard, a new project's **Overview** opens a three-step walkthrough covering `repose run`, `repose attach` and [Workspace](/docs/workspace), and shows a corner card to open Workspace after the CLI connects. Reopen the walkthrough from **Connect** → **Guide**.

- You can also start quickly: open Workspace and [log in to an agent](/docs/workspace#agent-logins) there.

## tmux keys

Each machine has one tmux session, with a window per agent. Press `Ctrl-b`, then:

| Key | Action                                     |
| --- | ------------------------------------------ |
| `d` | Detach.                                    |
| `w` | Pick a window.                             |
| `[` | Scroll back. `q` leaves.                   |

Inside a tmux on your laptop, press `Ctrl-b` twice to reach the machine's.

## Several agents, separate trees

Two agents in one working tree edit the same files. `--worktree` gives an agent its own tree and branch:

```
$ repose run --worktree -p "try the other approach"
```

- The worktree starts at the checkout's last commit. Uncommitted changes aren't in it.
- The agents share the machine's memory. No more comes off your plan.
- Its commits come back with `git fetch repose`, as `repose/worktree-1` ([Getting work back](/docs/sync#getting-work-back)).
- `repose stop -w claude-2` closes the window, fetches its branch and removes the worktree.

## Several repositories on one machine

In a second repository's folder, add it to a machine you already have:

```
$ repose run --on todo-app
```

- It gets its own checkout on the machine, such as `~/api`. From then on, `repose run` in that folder works there.
- It isn't another project, so it costs no extra memory.
- The checkouts share the machine's secrets, ports, disk and snapshots. A restore rolls them all back.
- `repose rm todo-app:api` removes the checkout and keeps the machine.

## herdr instead of tmux

A machine can run its terminals in [herdr](https://herdr.dev), a multiplexer for coding agents, in place of tmux. The change takes effect at the machine's next start.

```
$ repose run --multiplexer herdr
```

A machine in herdr's sidebar holds an SSH session, so it never [rests](/docs/lifecycle#paused-and-frozen-machines). [herdr on your machine](/docs/tutorial-herdr) walks through it.

## See what's running

::: tabs
=== CLI
```
$ repose ps
```
=== Dashboard
**Projects** → your project → **Agents** and **Threads**

- You see the agents in a terminal under **Agents** and your Workspace threads under **Threads**.
:::

- Name a window to read its last lines: `repose ps todo-app claude-2`.
- `repose exec npm test` runs one command in the checkout and returns its output and exit code.

## Drop a file or paste an image

While you're attached, drag a file onto the terminal, or paste an image with `Cmd+V` or `Ctrl+V`. repose copies it to the machine and pastes its path there. Claude Code attaches an image.

- Up to 20 files at once, 50 MB each. [`repose cp`](/docs/sync#single-files) takes larger ones.
- Hidden files and private keys are never copied. You get your laptop's path as text.

From a script, or into a window you aren't in: [`repose paste`](/docs/cli#repose-paste-project).

## Links the machine opens

While you're attached, a link a program on the machine opens, such as Claude Code's `/login`, opens in your laptop's browser.

## When the machine stops

A stop ends every process. At the next start, each agent's window opens again and the agent continues its conversation. Other processes don't come back.

- On herdr, Gemini CLI and Antigravity CLI don't resume. Their tabs come back as a shell.
- If the machine's server crashes, the next start reopens the agents the same way. The turn in progress, and the last few seconds of disk writes, are lost.
