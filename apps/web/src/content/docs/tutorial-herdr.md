---
title: herdr on your machine
search_title: Run herdr agents on a remote machine over SSH
description: Run a machine's terminals in herdr and watch its agents in your laptop herdr's sidebar.
section: Tutorials
order: 26
status: experimental
---

[herdr](https://herdr.dev) is a terminal multiplexer for coding agents. Its sidebar shows which agent is working, which waits for you and which is done, across your laptop and your machines.

You need herdr 0.9.0 or newer on your laptop.

## Make herdr the default

In `~/.config/repose/config.toml`:

```toml
default_multiplexer = "herdr"
```

For one project, pass the flag instead. An existing project switches at its next start.

```
repose run --multiplexer herdr
```

## Start an agent

In the checkout, from a terminal in your laptop's herdr:

```
repose run -p "add a dark mode toggle"
```

Select `checkout` under `todo-app` in the sidebar to watch the agent. The command holds its pane until `Ctrl-C`, so give the next prompt in another pane.

For an agent with its own [worktree](/docs/run-and-attach#several-agents-separate-trees):

```
repose run --worktree -p "write the tests for the toggle"
```

`repose ps` lists the agents and their state.

## The sidebar

`run` and `attach` add each running herdr project to your laptop herdr's sidebar, and `repose rm` takes it out.

A machine in the sidebar keeps an SSH session open, so it never [rests](/docs/lifecycle#paused-and-frozen-machines). To let it rest, disable its entry. Its agents keep running.

```
id=$(herdr machine list --json |
  jq -r '.[] | select(.label=="todo-app") | .id')
herdr machine disable "$id"
```

After a stop and start, the machine [puts herdr's workspaces and agents back](/docs/run-and-attach#when-the-machine-stops).

## When it doesn't work

**`machine add` fails with "Bad owner or permissions on /etc/ssh/ssh_config".** Turn off herdr's own SSH config, in `~/.config/herdr/config.toml`:

```toml
[remote]
manage_ssh_config = false
```
