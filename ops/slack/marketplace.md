# Slack Marketplace listing: Repose

Prepared 2026-11-30 for app `A0CMQL00RMK` (DECISIONS I-1800). Not submitted
yet: Slack accepts a submission only from an app "installed on 10 or more
active workspaces" (a workspace used in the past 28 days), per
https://docs.slack.dev/slack-marketplace/slack-marketplace-review-guide,
"Prerequisites". Review then takes about 10 days (preliminary) and 10
weeks (functional) for a new app, per the app's Prepare & Submit page.

## Listing

- **Name:** Repose
- **Short description** (10 words at most): Your agents' notifications and questions, answered in Slack.
- **Long description:**

  Repose gives each project a persistent machine where coding agents such
  as Claude Code and Codex keep working after your laptop closes. This app
  brings what those agents send you into Slack.

  - A direct message, or a post in a channel you choose, when an agent is
    done, has a message for you, or asks a question.
  - Answer a question with its buttons, or type an answer in a dialog,
    without leaving Slack. The message then says how the question closed,
    wherever you answered it.
  - Only the person who added the app can answer. Anyone else who presses
    a button is told so, privately.
  - A question that asks for a secret, such as an API key, opens the
    Repose dashboard instead: a secret value never passes through Slack.

  Add it from Settings, Notifications on the Repose dashboard, or with
  `repose notify set --slack on`.

- **Pricing:** Included with service subscription.
- **Category:** Developer Tools.
- **Landing page:** https://repose.run/docs/notifications#slack (to be a
  page of its own before submitting: Slack asks for "an actual web page
  created specifically for your Slack app" with an Add to Slack path).
- **Privacy policy:** https://repose.run/privacy (it must name what the
  app collects; see Data below, and add a Slack paragraph if missing).
- **Support:** accounts@repose.run, answered within 2 business days.
- **Icon:** `ops/slack/icon.png`, 1024 px.
- **Screenshots:** 1600x1000 PNG, under 2 MB each, from the live proof in
  the Slack PR: a question DM with its buttons, the answer dialog, a
  question updated after a dashboard answer, the secret question's link,
  and Settings, Notifications with Slack connected.

## Scopes and why

| Scope | How Repose uses it |
|---|---|
| `chat:write` | Posts each notification and updates a question's message when the question closes. |
| `chat:write.public` | Posts in a public channel the user picked without asking them to invite the app first. |
| `im:write` | Opens the direct message with the user who added the app, where notifications go by default. |
| `channels:read` | Lists public channels so the user can pick one in Repose's settings. |
| `groups:read` | Lists the private channels the app was invited to, for the same picker. |

No user scopes. Events: `app_uninstalled` and `tokens_revoked`, so Repose
stops sending at once and tells the user by email.

## Data

Repose stores the workspace id and name, the app's bot user id, the Slack
user id of the person who added it, the chosen channel's id and name, and
the bot token (encrypted under the account's data key). For each question
it posted, the channel and message timestamp, to update it later. It reads
nothing from Slack beyond button presses and dialog submissions on its own
messages, and stores the answer only as the question's answer. It logs ids
and Slack's error codes, never a message, an answer or a token.

## Testing information for reviewers

Reviewers cannot use a test workspace's credentials; they install the app
themselves. Provide a Repose test account (email sign-in) with a running
project, and steps: sign in, Settings, Notifications, Add to Slack; then
`repose notify test`, and a question with options from the project
(`repose-ask --options yes,no "..."`). Slack also requires a short demo
video: install and OAuth, a notification, answering by button and by
dialog, a dashboard answer updating the message, and uninstalling.
