---
title: Workspace
description: Run agent threads across your machines, answer approvals, preview listening ports and watch the shared browser from one screen.
section: Using repose
order: 12.2
---

Open **Workspace** (`/workspace`) in the dashboard to work across every project in your account from a browser.

## Threads and machines

The left rail lists every machine in your account with its state (`running`, `paused`, `frozen` or `stopped`). Pick a machine to view its threads, open a shell terminal, inspect git changes or start a new thread with any installed agent.

When you select a [paused or frozen](/docs/lifecycle#paused-and-frozen-machines) machine, Workspace shows a **Wake** button. Stopped machines show **Start**.

The guest daemon (`repose-workspace`) starts on demand over a Unix socket and exits after 30 minutes with no open streams or running turns, so idle machines use zero RAM for it and open no TCP ports.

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
