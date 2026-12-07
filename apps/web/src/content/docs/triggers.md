---
title: Triggers
description: Start an agent when a webhook arrives or on a schedule. It runs on your machine while you sleep.
section: Using repose
order: 12.6
---

A trigger starts an agent on your machine on a schedule or when a webhook arrives. The agent runs in its own window with a prompt you wrote, while you sleep, and you read what it did in the morning.

## On a schedule

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger**

- Pick **A schedule**, a time and a zone, and write the prompt.
=== CLI
```
$ repose triggers add triage --every 'weekdays 07:00' \
    -p 'Triage the new issues; tell me what needs me'
```
:::

At 07:00 the agent starts in a window named `t-triage`. Attach to it with `repose attach todo-app t-triage`, and it can [ask you](/docs/notifications#agents-can-message-you-and-ask-questions) things while it works.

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

To send `{"test": true}` to the URL, press **Send test event** on the trigger's page, or copy and run its **Test it** command.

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

- Each run names its window. You find the window of the last run open after it ends.
- The next run closes the trigger's finished windows first. The window on your screen, or one with a question waiting for you, stays open; while `t-triage` stays, the next run opens `t-triage_2`.
- A finished window also closes when you pause or remove its trigger, and 24 hours after its run ended. A failed run's window stays open through a pause, so you can read what went wrong.
- Type in a finished window and it is yours: no run closes it.
- Before it closes a window, the machine saves the window's last 10,000 lines in the run's folder, `~/.repose/triggers/NAME/runs/RUN/scrollback`. The run's details name the folder. When a run ends and its window is gone, everything the agent started stops with it: a background `repose-ask`, a dev server, a browser. A service that must outlive the run goes in a systemd user unit.
- A window you opened yourself, or one opened before your machine's last update, stays until you close it.
- A run whose window closes while its agent works fails with "the run's window closed while the agent worked".
- A run whose agent stops at a permission prompt fails with "the agent stopped at a permission prompt". A run whose agent's login expired fails with "the agent is not logged in". The window stays open: attach to answer the prompt, and the window is yours.
- A failed run notifies you. After 5 failed runs in a row, repose pauses a schedule, and a webhook trigger keeps running but stops notifying you until a run works. The fifth notice says so. A trigger set to `--no-notify` never pauses.
- A failed run is not retried. Once you fix the cause, `repose triggers fire apply --run 7c0a1b94` replays it.

## Headless runs

A headless run starts the agent's one-shot form (`claude -p`, `codex exec`, `gemini -p`, `opencode run`, `pi -p`). The window closes when the agent exits. Antigravity CLI has no one-shot form, so it takes no headless trigger.

Exit 0 ends the run as done; any other exit fails it. A run whose agent says it is not logged in fails with "the agent is not logged in": log in on that machine, or on another machine on the same host for Claude Code. The output's last 256 KB is in `~/.repose/triggers/NAME/runs/RUN/output`.

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger** → **More settings** → **Headless**
=== CLI
```
$ repose triggers add check --every 1h --headless \
    --prompt-file check.md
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

A webhook trigger that starts the machine answers the provider with 202, holds the delivery, and runs it once the machine is up. A delivery that arrives during the start waits too. If repose cannot deliver it within 5 minutes, the run fails and you get a notice, since the provider will not send the event again.

repose holds the delivery in memory only, and loses it if its webhook server restarts in those minutes. A paused or frozen machine wakes by itself. If your plan has no memory free for a frozen machine, the run fails with "your plan's memory is in use" and the machine stays frozen.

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
- Your machine [rests](/docs/lifecycle#paused-and-frozen-machines) after about 15 minutes with no agent working. A schedule lets it rest between fires only when its interval is longer than 15 minutes plus a run's time. With `every 15m`, the machine stays awake all day and counts against your plan's memory.
- An hour after you remove a trigger, your machine deletes its runs from `~/.repose/triggers/NAME/`.
- A machine that uses [herdr](/docs/run-and-attach) instead of tmux takes no triggers.
