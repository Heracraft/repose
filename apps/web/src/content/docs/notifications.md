---
title: Notifications
search_title: Get notified when Claude Code is done or needs you
description: Get told in your browser, by email, on your phone, in Google Chat or in Slack when an agent is done or needs you, and answer from there.
section: Using repose
order: 16
---

Close the laptop. Your agents tell you when they're done and ask you when they need you, in your browser, by email, on your phone, in Google Chat or in Slack, and you answer from there. Settings cover every project, and a notification goes to every channel you have on.

## In your browser

Your computer or phone shows each notification the way it shows any site's. A click opens the dashboard where you act on it.

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Browser** → **Turn on**, then allow them when the browser asks.
=== CLI
You turn them on in each browser, not from the CLI. `repose notify` lists the browsers that have them on.
:::

On an iPhone or iPad, add repose to your Home Screen first (Share → **Add to Home Screen**), open it from there, then turn them on.

## Email

A new account starts with email off. Turn it on and notifications go to your account's address; each email has a **Stop these emails** link.

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Email notifications**
=== CLI
```
$ repose notify set --email on
```
:::

## Your phone, with ntfy

[ntfy](https://ntfy.sh) is a free push app.

1. Install ntfy from the [App Store](https://apps.apple.com/app/ntfy/id1625396347) or [Google Play](https://play.google.com/store/apps/details?id=io.heckel.ntfy) and subscribe to a topic with a long, random name. Anyone who knows a topic's name can read it, so repose refuses an ntfy.sh topic shorter than 10 characters.
2. Give repose the topic's URL. It must start with `https://`:

::: tabs
=== Dashboard
**Settings** → **Notifications** → **ntfy URL** → **Save**
=== CLI
```
$ repose notify set --ntfy https://ntfy.sh/repose-4f9c2a7e1b
```
:::

If you saved an `http://` URL or a short ntfy.sh topic before repose refused them, `repose notify` names the fault beside it, and repose sends to ntfy.sh over https.

A question's answers are buttons on the notification. A self-hosted ntfy works if it is public; put its login in the URL (`https://user:password@ntfy.example.com/topic`).

## Google Chat

Needs a Google Workspace account: a personal Gmail account can't add webhooks.

1. In a desktop browser, open the space, then **Apps & integrations** → **Webhooks** → **Add webhooks**. Name it `repose` and copy its URL.
2. Give it to repose:

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Google Chat webhook** → **Save**
=== CLI
```
$ repose notify set --gchat 'WEBHOOK_URL'
```
:::

## Slack

Notifications come as a direct message from the Repose app, or in a channel you pick, and you answer with the buttons on them. Only you can answer.

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Add to Slack**

- Pick a channel under **Messages go to**.
=== CLI
```
$ repose notify set --slack on
$ repose notify set --slack '#agents'
```
:::

For a private channel, run `/invite @Repose` in it first.

## Send a test

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Send test**
=== CLI
```
$ repose notify test
```
:::

If Google or Slack stops taking messages (the webhook was deleted, the app removed), repose stops sending there and emails you once.

## Agents can message you and ask questions

Agents on the machine reach you with two commands. You can run them yourself too, at the end of a long script.

```
repose-notify --done "The webhook retries are up for review"
repose-ask --options yes,no "Drop the legacy sessions table?"
```

`repose-ask` waits for your answer. Answer it wherever you are:

- A button in ntfy, Google Chat or Slack, or a link in the email.
- The dashboard's **Questions** page, which a browser notification opens.
- `repose questions` and `repose reply` on your laptop.
- Anything you type to that agent in its terminal. You still tap **Grant** or **Deny** to answer a [grant](/docs/connectors#grants) ask.

The first answer wins.

### When an agent asks for a secret

`repose-ask --secret NAME` asks you for a secret's value. The notification links to the dashboard, where you paste it; a value never goes by email, ntfy, Google Chat or Slack. From your laptop, `repose reply PROJECT` asks for it. The value is stored as the project's [secret](/docs/secrets).

## What you'll get

- An agent is done, says something, asks you something, or hits an error.
- Something went wrong with a machine: a snapshot, stop, destroy or update failed, or its server restarted.
- A machine ran out of memory and the kernel ended a process in it, at most once an hour.
- repose stopped a machine: abuse, or a host of your own ran out of memory or nearly out of disk.
- A host of your own has used 70% of its disk pool, at most once a day, or filled it while a machine ran.
- A host of your own has been offline for 5 minutes, at most once an hour per host, and is back online.
- A [temporary machine](/docs/lifecycle) has an hour left, or was destroyed.
- A machine has sat unused for 24 hours and holds plan memory.
- An agent got more time on a [connector grant](/docs/connectors) without asking you, because you turned on auto-extend.

An agent waiting at a permission prompt sends nothing; it is under **Waiting on you** on **Questions**.

The message is what the agent wrote, never your prompt or your terminal. It passes through ntfy.sh, Google, Slack or your email provider. A browser notification reaches your browser through its push service, encrypted so that only your browser can read it.

## While you're at the machine

A question goes out at once. A report waits 2 minutes while you are typing in the machine, then goes anyway.

::: tabs
=== Dashboard
**Settings** → **Notifications** → **Timing** → **Hold finished-turn notices while you type in a session**
=== CLI
```
$ repose notify set --hold off
```
:::

## Emails about your account

Emails about payments, your plan, your trial and the waitlist are always sent, even with notification emails off.

## Limits

- A project sends at most 30 notifications an hour. Past that, one message says when they resume. The out-of-memory notice still goes.
- A message or a question is at most 1 KB.
