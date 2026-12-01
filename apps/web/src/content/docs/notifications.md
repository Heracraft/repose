---
title: Notifications
description: Get told by email, on your phone, in Google Chat or in Slack when an agent is done or asks you something, and answer from there.
section: Using repose
order: 16
---

## Email

Email is on from the start and goes to the address on your account. Every notification email ends with a **Stop these emails** link; it opens a page with an **Unsubscribe** button and works for 90 days. `repose notify set --email off` stops them, `--email on` brings them back.

Notification settings cover every project on your account. The dashboard has the same controls under **Settings** → **Notifications**, plus **Send test**, which names each channel the test reached and why any refused it.

## Your phone, with ntfy

[ntfy](https://ntfy.sh) turns an HTTP POST into a push notification.

1. Install ntfy from the [App Store](https://apps.apple.com/app/ntfy/id1625396347) or [Google Play](https://play.google.com/store/apps/details?id=io.heckel.ntfy), and subscribe to a topic name nobody could guess. Anyone who knows a topic's name on ntfy.sh can read it, so make it long and random; `openssl rand -hex 5` does that.
2. Give repose the URL and send a test:

```
repose notify set --ntfy https://ntfy.sh/repose-4f9c2a7e1b
repose notify test
```

```text
email: sent
ntfy: sent
gchat: off
slack: off
```

A self-hosted ntfy works the same, as long as it answers on the public internet. repose refuses a URL on `localhost` or a private address when you save it, never sends to a name that resolves to one, and follows no redirect. For a server behind a login, put the login in the URL (`https://user:password@ntfy.example.com/topic`). `repose notify set --ntfy off` stops it.

## Google Chat

Google Chat posts each notification to a space you choose, as a card. It needs a Google Workspace account: a personal Gmail account can't add webhooks.

1. In a desktop browser, open the space, then **Apps & integrations**, **Webhooks**, **Add webhooks**.
2. Name it `repose` and copy its URL.
3. Give it to repose in single quotes, since the URL carries an `&`, and send a test:

```
repose notify set --gchat 'WEBHOOK_URL'
repose notify test
```

The URL lets anyone who has it post to the space, so repose treats it like a password: it's never shown again, and the CLI and the dashboard show the space's id instead.

Each notification starts its own thread, so it alerts like a new message. When a question closes, a reply in its thread says how, such as `Answered yes from the dashboard`.

Google refuses a webhook that was deleted, or whose space removed it. repose then stops sending and emails you once; nothing goes to Chat until you save a new URL or a test gets through. `repose notify set --gchat off` stops it.

## Slack

Slack gets each notification as a direct message from the Repose app, or in a channel you choose, and you answer questions there.

```
repose notify set --slack on
```

Slack opens in your browser to add the app to a workspace; the CLI prints the link too and waits until you've added it. In the dashboard, **Settings** → **Notifications** → **Add to Slack** does the same.

Messages go to you as a direct message. To use a channel instead:

```
repose notify set --slack '#agents'
repose notify set --slack dm
```

A public channel works as it is. For a private one, invite the app first: `/invite @Repose` in that channel. `repose notify` shows where messages go: `slack: on, workspace Acme, #agents`.

A question's options are buttons, and pressing one answers it. A question without options has an **Answer** button that opens a box for your answer, which isn't posted in the channel. When a question closes, wherever it was answered, its message changes to say how, such as `Answered yes from the dashboard`, and its buttons go. A written answer's text isn't repeated there. Only you can answer: anyone else in the channel who presses a button is told so, and nothing is answered.

A question for a secret has one button, **Enter NAME**, which opens the dashboard. A secret's value never goes through Slack.

Slack stops accepting messages when someone removes the app from the workspace, revokes its access or deletes its channel. repose then stops sending and emails you once; add it again with `repose notify set --slack on`, or choose another channel. `repose notify set --slack off` removes the app from the workspace.

repose keeps the app's token encrypted, and never shows it.

## What you'll get

| Title                                           | When                                                                                                                                                                                                                 |
| ----------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `todo-app: claude is done`                      | The agent ran `repose-notify --done`. The body is its report.                                                                                                                                                        |
| `todo-app: claude says`                         | An agent, or you, ran `repose-notify`. The body is the message.                                                                                                                                                      |
| `todo-app: claude asks`                         | An agent ran `repose-ask` and is waiting for your answer.                                                                                                                                                            |
| `todo-app: claude hit an error`                 | The agent reported an error.                                                                                                                                                                                         |
| `todo-app: snapshot failed`                     | A snapshot couldn't be taken; the body says why.                                                                                                                                                                     |
| `todo-app: base update failed`                  | A [platform update](/docs/config#revisions-and-base-updates) didn't apply to the machine, which keeps what it had.                                                     |
| `todo-app: new system did not boot`             | A start or reboot gave the machine a new system that did not boot, so it runs its previous one; the body says why.                                                                                                   |
| `todo-app: destroy failed`                      | A destroy didn't finish; the body says why.                                                                                                                                                                          |
| `todo-app: stop failed`                         | A stop didn't finish; the body says why.                                                                                                                                                                             |
| `todo-app: host moved`                          | The project was restored onto another server from its latest snapshot.                                                                                                                                               |
| `The server running your machines restarted`    | The server under your machines restarted and some of them stopped with it. One per restart, with a line for each that stopped ([When a machine's server restarts](/docs/lifecycle#when-a-machines-server-restarts)). |
| `todo-app: abuse stopped`                       | The machine was stopped because a miner was running ([Limits](/docs/limits#what-isnt-allowed)). By email: `Your machine was stopped: a cryptocurrency miner was running`.                                            |
| `todo-app: stopped, host out of memory`          | A [host of your own](/docs/own-hardware#what-fits-on-a-mac) ran out of memory and repose stopped this machine, the one started last. By email: `Your machine was stopped: your host ran out of memory`. |
| `todo-app: unused for 24h, holding plan memory` | Nobody has used the machine for 24 hours and its memory counts against your plan. Once per [unused stretch](/docs/lifecycle#unused-machines).                                                                        |
| `tmp-k3f9: destroyed in an hour`                | A [temporary machine](/docs/lifecycle#temporary-machines) made with more than an hour has an hour left.                                                                                                              |
| `tmp-k3f9: temporary machine destroyed`         | Its time ran out and it was destroyed, with no snapshot.                                                                                                                                                             |
| `todo-app: notifications paused`                | The project hit its hourly cap ([Limits](#limits)).                                                                                                                                                                  |
| `repose: test`                                  | You ran `repose notify test`, or pressed **Send test**.                                                                                                                                                              |

A notification goes to every channel you have on.

## While you're at the machine

A question always goes out at once, wherever you are: the agent is stopped until you answer. An agent's report (**is done**, a message, an error) waits 2 minutes while you're at the machine, then goes anyway.

Being at the machine means somebody typed in the machine's tmux, or sent a prompt in a [Claude Desktop](/docs/ssh-and-editors#claude-desktop) session on it (from the machine's next [base update](/docs/machine#base-updates)), in the last 5 minutes. A message you send with `repose say` or from the project page's message box doesn't count. A session you left open doesn't count: a laptop that stays connected overnight isn't you.

```
repose notify set --hold off
```

`--hold off` sends reports the moment they happen. `--hold 5m` waits longer. An hour is the most, and **Settings → Notifications** has the same choice. Questions ignore it.

A report that's over by the time it would go isn't sent: a question you answered in the terminal or the agent withdrew. `repose events` says so on the line (`not sent: it was over by then`), and so does the event on the project page. Notices from repose itself, such as a failed snapshot, are never held.

On ntfy, questions come at urgent priority, done reports, failures and server restarts at high, and the rest at default. Tapping one opens the project's page, or the Questions page for a question.

Every email comes as HTML with a plain-text version. There are no images and no tracking in any of them. Times in emails, and in the paused notice, are in the timezone on the **Settings** page, or UTC when none is set.

The body is what the agent said at that moment, never your prompt and never your terminal. It does pass through ntfy.sh, Google, Slack or your email provider, so run your own ntfy server if that matters.

An agent finishing its turn sends you nothing. The turn lands in `repose events` as `finished`. An agent waiting at a permission prompt sends you nothing; it shows as `needs input` in `repose ls`, `repose questions` and the project's **Messages**, and on the dashboard it is listed under **Waiting on you** on the **Questions** page, with a link to answer it in **Messages** where a message can reach it, and counted with the questions beside **Questions** and in the tab's title. A [platform update](/docs/config#revisions-and-base-updates) that reached the machine sends you nothing either; it lands there as `base updated`, and says whether it's running or waits for a stop and start, which a kernel change needs. A machine that has [not answered](/docs/troubleshooting#machine-state) for about three minutes sends you nothing; it lands there as `not answering`, and `repose ls` and the dashboard say so.

A notification carries a way into the dashboard only where the dashboard has something for you to do: a question's answers, a failed payment, a seat that's yours. Everything else says what happened and stops. A `--link` an agent passed is its own button.

The Claude app's own pushes are separate: with [Remote Control on](/docs/agents#drive-it-from-the-claude-app) and **Push when Claude decides** turned on in Claude Code's `/config`, a finished turn can reach your phone twice, once from here and once from Claude.

## Emails about your account

Account emails are email only, they're sent even with notification emails off, and they carry no unsubscribe link, because each one answers something you did or are about to be charged for. Polar, which takes the payments, sends the receipt for each charge, the confirmation of a new plan and the reminder when your card is about to expire. The rest are ours.

| Subject                                         | When                                                                                                            |
| ----------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| `Welcome to repose`                             | You signed in for the first time.                                                                               |
| `You're on the waitlist`                        | Every seat was taken when you tried to choose a plan ([When repose is full](/docs/limits#when-repose-is-full)). |
| `A seat is yours for 72 hours`                  | It's your turn.                                                                                                 |
| `Your seat hold ran out`                        | You didn't choose a plan in time.                                                                               |
| `Your free week ends soon`                      | Two days before the first charge ([The free week](/docs/billing#the-free-week)).                                |
| `Your Own hardware trial ends soon`             | Three days and one day before your [14 days free](/docs/billing#the-14-days-free) end.                          |
| `Your Own hardware trial has ended`             | The trial ended with no plan and your running machines were stopped.                                            |
| `Your payment failed`                           | A charge didn't go through ([If a payment fails](/docs/billing#if-a-payment-fails)).                            |
| `Your plan is ending`                           | You cancelled ([Changing and cancelling](/docs/billing#changing-and-cancelling)).                               |
| `Your plan has ended`                           | The period ended after a cancellation.                                                                          |
| `Your plan changed`                             | The day you upgrade, or the renewal a scheduled downgrade takes effect on; scheduling one sends nothing.        |
| `Your machines were stopped: egress limit`      | The month's egress passed four times the plan's allowance ([Egress](/docs/limits#egress)).                      |
| `Your projects hold more than your plan's disk` | Once a month while your projects hold more than the plan's disk ([Projects](/docs/limits#projects)).            |
| `Google Chat notifications stopped`             | Google refused your Chat webhook.                                                                               |
| `Slack notifications stopped`                   | Slack stopped accepting messages from repose.                                                                   |

## Agents can message you and ask questions

Two commands on every machine let an agent reach you:

```
repose-notify "Deploy to staging is green"
repose-notify --done --label "PR 12" \
  --link https://github.com/acme/app/pull/12 \
  "Retries for the webhook sender are up for review"
repose-ask --options yes,no "Drop the legacy sessions table?"
repose-ask --secret STRIPE_KEY "Stripe, Developers > API keys"
```

`repose-notify` sends the message and returns at once; with `--done` it says the work you asked for is finished. `repose-ask` sends the question and waits for your answer, then prints it. Run them yourself too, for example at the end of a long script.

`--link URL` gives a message or a question a button that opens URL, an `http` or `https` address. `--label TEXT` names it, up to 40 characters, and the button always names the address's host as well: **PR 12 · github.com**, **Compare resumes · localhost:8742**. A message without `--link` has no link button, even with an address in its text. Google Chat, Slack and email show the button, ntfy shows it as an action (not on a question with three options, which fill ntfy's three), and the dashboard shows the link under the message or the question. An international host name shows in its ASCII form, such as `xn--bcher-kva.example`, so a name that only looks like another one doesn't hide. A `localhost` address opens on your laptop while you're attached, or after [`repose open PORT`](/docs/machine#ports). An address with a user name or password in it is refused.

A question can be answered in six places:

- **ntfy:** if the question has options, the notification has a button for each. Tapping one answers it. No login is needed.
- **Google Chat:** the card has a button for each option. It opens a page with the question and a button; pressing it answers.
- **Slack:** a button for each option answers in Slack; **Answer** opens a box for a written answer.
- **Email:** the email has a link for each option, which opens the same page. Replying to the email doesn't work.
- **The dashboard:** waiting questions are on the dashboard's **Questions** page, which also lists the agents waiting at a prompt in their terminal and the last week's answers, and on the project's page, with a button per option or a text box. The Projects page shows the first one. In the text box, Enter sends and Shift+Enter starts a new line.
- **Your laptop:** `repose questions` lists the waiting ones, `repose reply` answers and `repose reply --dismiss` dismisses.

### When an agent asks for a secret

`repose-ask --secret NAME` asks you for the value of a secret, with the agent's reason. The notification links to a page on the dashboard where you paste the value; a value can't be sent by email, ntfy, Google Chat or Slack. On the dashboard the question has an **Enter NAME** button, and on your laptop `repose reply PROJECT` asks for the value, showing a `*` for each character, or reads it from a pipe (a value of several lines has to be piped): `op read op://dev/stripe/webhook | repose reply todo-app`.

The value is stored as the project's secret NAME, as [`repose secrets set NAME`](/docs/secrets#store-an-api-key) stores it, and replaces a value the project already had. The agent never sees it in the answer. Its `repose-ask` waits 2 hours unless the agent asks for less, and returns once the machine has the secret; its next command reads `$NAME`.

You can also answer the agent in its own terminal: any prompt you send the agent that asked closes its open questions. The same holds for a session in Claude Desktop, from the machine's next [base update](/docs/machine#base-updates).

The first answer wins. A link or button used after that says the question was already answered, and what the answer was. The dashboard says where an answer came from, such as `Answered yes by email` or `Answered in the terminal`. **Dismiss** on the dashboard ends a question without answering.

A question whose `repose-ask` was killed closes 90 seconds after it last checked for an answer.

`repose-ask` options:

| Option            | Default    |                                                                                                                                                                                                    |
| ----------------- | ---------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--options A,B,C` | none       | Up to three fixed answers. Without options, any text is an answer.                                                                                                                                 |
| `--secret NAME`   | none       | Ask for the value of the secret NAME instead of an answer. Takes no `--options`. Prints nothing on standard output.                                                                                |
| `--link URL`      | none       | A button to what the question is about. `--label TEXT` names it. As on `repose-notify`.                                                                                                            |
| `--timeout 30m`   | 30 minutes | How long to wait, up to 24 hours; 2 hours by default with `--secret`. A duration like `90s` or `2h`, or seconds. It covers reaching the machine's agent service as well as waiting for you, so a busy machine does not end an ask early. While you are typing an answer on the dashboard, the question stays open past it. |
| `--agent NAME`    | detected   | Who is asking. Detected from the agent running the command, else `shell`.                                                                                                                          |
| `--cancel [ID]`   |            | Withdraw this agent's open questions, or the one with the ID `repose-ask` printed. With `--all`, every open question on the machine. Prints how many.                                              |

It exits with:

| Code | Meaning                                                                                                                                           |
| ---- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| 0    | You answered. The answer is on standard output; with `--secret`, the secret is on the machine.                                                    |
| 1    | No question of yours is waiting: the machine's agent service couldn't be reached within the timeout and holds none of yours, or it refused the question. With `--secret`, also: the secret was set but didn't reach the machine. |
| 2    | Wrong usage, such as no question, more than three options, or a `--secret` name that isn't valid.                                                 |
| 3    | No answer before the timeout.                                                                                                                     |
| 4    | No channel is on (email off, no ntfy topic, no working Google Chat webhook or Slack app), so nobody would see the question.                       |
| 5    | Cancelled: you dismissed it, the agent withdrew it, the machine stopped, or it restarted.                                                         |
| 6    | You answered the agent in its terminal. Nothing is on standard output.                                                                            |
| 7    | Asked, still open, and `repose-ask` stopped waiting for it, because the machine's agent service stopped answering while it waited. The question's id is on standard error. You may still answer it, so this is not "no answer": the agent should ask again or withdraw it, not act as though you had said nothing. |
| 130  | Interrupted, for example with `Ctrl-C`. The question is cancelled.                                                                                |

Messages and questions are capped at 1 KB and count toward the [hourly cap](#limits). Neither is written to any log.

### Speaking first

The other direction is [`repose say`](/docs/cli#repose-say-project-message): a message you send the agent from your laptop, typed into its own terminal. It is not a notification and goes to no channel; [Send it a message](/docs/agents#send-it-a-message) has it.

## Limits

Repeats of the same event from the same agent within 60 seconds become one event, with both summaries in it; what an agent sends with `repose-notify` or `repose-ask` never collapses. A project sends at most 30 notifications in any hour; past that, one message says when they resume, and its events still show in `repose events`. Google Chat takes one message a second per space, and Slack one a second per channel, so a burst arrives a second apart.

Each machine can raise 30 agent events, messages and questions at once, then one every 2 seconds. Anything over that rate is dropped before it becomes an event, so it never shows in `repose events`, and a question dropped this way ends with exit code 3 at its timeout. A question's first close is free of that rate, so a question never sits open because the machine was too noisy. A project's event history keeps at most 600 of these an hour. An agent's name is cut to 32 bytes and a window's to 64.
