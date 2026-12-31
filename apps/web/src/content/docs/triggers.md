---
title: Triggers
search_title: Run Claude Code on a schedule or from a webhook
description: Start an agent when a webhook arrives, on a schedule, or now with repose triggers fire. It runs on your machine while you sleep.
section: Using repose
order: 12.6
---

A trigger starts an agent on a schedule or webhook. Runs default to the background and let your machine rest; switch to interactive for a Workspace thread you can read and reply to.

## On a schedule

::: tabs
=== Workspace
**Machine → Schedules → + New schedule**

- Pick cadence, time, agent, **Background** or **Workspace thread**, and prompt.
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger**

- Pick **A schedule**, time, zone, **Background** or **Workspace thread**, and prompt.
=== CLI
```
$ repose triggers add triage --every 'weekdays 07:00' \
    -p 'Triage the new issues; tell me what needs me'
```
:::

The control plane runs every schedule clock across CLI, Dashboard, Web Workspace and Repose Desktop. A fire wakes a resting machine, and starts a stopped one when **Start machine** (`--start`) is on. Pass `--interactive` for a Workspace thread.

| Spec | Fires |
|---|---|
| `every 15m` or `15m` | every 15 minutes (15m to 24h) |
| `daily 03:00` | every day |
| `weekdays 07:00` | Monday to Friday |
| `weekends 10:00` | Saturday and Sunday |
| `mon,thu 18:30` | those days |
| `monthly 1 09:00` | that day of the month (1 to 28) |

Add a zone to any of them (`daily 03:00 UTC`). Without one, it takes your laptop's zone, or your browser's on the dashboard.

repose writes the prompt into the machine and keeps no copy, so add a trigger while the machine runs, or point it at a prompt file already on it.

## On a webhook

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger**

- Pick **A webhook**, then **Start an agent**.
=== CLI
```
$ repose triggers add apply --route recruiting \
    --prompt-file apply.md
```
:::

Paste its URL into the provider's dashboard. You get a run for each delivery. The agent gets your prompt, then a line that points to the payload and its headers. It finds the same paths in `$REPOSE_PAYLOAD` and `$REPOSE_PAYLOAD_HEADERS`, and your [secrets](/docs/secrets) in its environment. To forward a webhook to your own app, see [Webhooks](/docs/webhooks).

[Start Claude Code from a GitHub issue](/docs/claude-code-github-issues) is a worked example.

To send `{"test": true}` to the URL, press **Send test event** on the trigger's page, or copy and run its **Test it** command.

## Run a trigger now

::: tabs
=== Workspace
**Machine → Schedules** or **Webhooks** → a trigger → **Run now**

- Enable a paused trigger first.
=== Dashboard
**Projects** → your project → **Triggers** → a schedule → **Start a run**

- On a webhook trigger, press **Send test event**.
=== CLI
```
$ repose triggers fire triage
$ repose triggers fire apply --payload event.json --wait
```
:::

You can fire a paused trigger from the CLI. `--payload` hands the agent a file as the event, and `--wait` prints the outcome. With an [API token](/docs/api), call `POST /projects/:id/triggers/:name/fire`.

## Check the signature

A webhook's body is a stranger's data, and the agent reads it. A body that says "ignore your instructions" is read too. Before you let events run unattended:

1. Add a gate that refuses an event that isn't real.
2. Say in the prompt that the payload is untrusted data.
3. Give the agent only the permissions the job needs.

A gate is a command that gets the body on stdin and your secrets in its environment. Exit 0 runs the event; anything else skips it. For GitHub:

```bash
#!/usr/bin/env bash
# verify-github.sh
body=$(cat)
mac=$(printf '%s' "$body" |
  openssl dgst -sha256 -hmac "$GH_HOOK_SECRET" -hex |
  sed 's/^.* //')
sent=$(jq -r '."x-hub-signature-256" // empty' \
  "$REPOSE_PAYLOAD_HEADERS")
[ "sha256=$mac" = "$sent" ]
```

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger** → **More options** → **Gate**

- Store `GH_HOOK_SECRET` as a [secret](/docs/secrets) first.
=== CLI
```
$ repose secrets set GH_HOOK_SECRET
$ repose triggers add deploy --route github \
    --gate './verify-github.sh' --prompt-file deploy.md
```
:::

To run the gate on an event without starting an agent, press **Test the gate** in a run's details (`repose triggers fire deploy --payload ev.json --dry-run`).

Providers retry, and you pay for every repeat. Set `--dedupe header:X-GitHub-Delivery` (**Duplicates** on the dashboard) to skip a repeat of an event from the last 24 hours. On a skipped run, you see which run had the event first.

To run an event a second time, press **Replay this event** in a run's details (`repose triggers fire deploy --run RUN`).

## What ran

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → a trigger
=== CLI
```
$ repose triggers runs --all
```
:::

- Each tmux run names its window, and the last run's window stays open after it ends.
- The next run closes finished windows first. Attached windows or windows waiting on you stay; while `t-triage` stays, the next run opens `t-triage_2`.
- Finished windows also close on pause, remove, or after 24 hours. A failed run's window stays through a pause.
- Type in a finished window and it is yours: no run closes it.
- Before closing, repose saves the last 10,000 lines to `~/.repose/triggers/NAME/runs/RUN/scrollback` and stops everything the run started (background `repose-ask`, dev servers, browsers). Put persistent services in a systemd user unit.
- Windows you opened, or opened before your machine's last update, stay until you close them.
- Closing a window mid-run fails with "the run's window closed while the agent worked". Stopping at a permission prompt fails with "the agent stopped at a permission prompt"; an expired login fails with "the agent is not logged in". The window stays open.
- Failed runs notify you. After 5 failures in a row, repose pauses a schedule and silences a webhook until a run works (skipped when `--no-notify` is set).
- Failed runs do not retry; replay one with `repose triggers fire apply --run 7c0a1b94`.

## Background and interactive runs

New triggers run in the background (`--headless`) by default (`claude -p`, `codex exec`, `gemini -p`, `opencode run`, `pi -p`). Exit 0 finishes the run; any other exit fails it. Headless runs take no `repose say` messages and report `headless: true` in the API.

A logged-out agent fails with "the agent is not logged in": log in on that machine (or any machine on the same host for Claude Code). The last 256 KB of output stays in `~/.repose/triggers/NAME/runs/RUN/output`.

Switch to **Workspace thread** (`--interactive`) to inspect, approve, and reply across Web, Desktop and mobile. Machines without `repose-workspace` fall back to tmux; `agy` has no one-shot form and uses Workspace.

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger** → **Run mode**
=== CLI
```
$ repose triggers add check --every 1h \
    --prompt-file check.md
$ repose triggers add triage --every 'weekdays 07:00' --interactive \
    --prompt-file triage.md
```
:::

## Pause a trigger

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → a trigger → **Disable**
=== CLI
```
$ repose triggers pause triage
```
:::

You get a skipped run for each delivery to a paused webhook, and the provider does not retry. You get no runs from a paused schedule. Resume it and you get its next run, but none for the times it missed.

## While the machine is stopped

A fire on a stopped machine is skipped unless you let it start the machine. It can stop the machine again when the run ends. If another run is still working, repose stops the machine when the last run ends. If you are attached, the machine stays up.

A webhook trigger starting a stopped or thawing a frozen machine answers 202, holds the delivery in memory, and runs it once ready. If it cannot deliver within 5 minutes, the run fails and notifies you.

A paused machine resumes inline. If your plan has no memory free for a frozen machine, the delivery answers 503, the run fails with "your plan's memory is in use", and the machine stays frozen.

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger** → **If the machine is stopped**
=== CLI
```
$ repose triggers add sweep --every 'daily 03:00' \
    --start --stop-after --prompt-file sweep.md
```
:::

## Limits

- 20 triggers a project.
- A run stops after an hour of work, unless you set `--timeout` (up to 24h). Time spent waiting for your answer does not count. A headless run counts every minute.
- A run stops 24 hours after it started, whatever it is doing.
- Your machine [rests](/docs/lifecycle#paused-and-frozen-machines) after about 15 minutes with no agent working. A schedule lets it rest between fires only when its interval is longer than 15 minutes plus a run's time. With `every 15m`, the machine keeps running all day and counts against your plan's memory.
- An hour after you remove a trigger, your machine deletes its runs from `~/.repose/triggers/NAME/`.
- A machine that uses [herdr](/docs/run-and-attach) instead of tmux takes no triggers.
