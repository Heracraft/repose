# Notifications

The user hears in their browser, on their phone, in their inbox, in a
Google Chat space or in Slack when an agent says it is done, asks something or gets stuck, whichever agent it was. Agents' own notification features
keep working on top.

## What the user sees

```
$ repose notify set --ntfy https://ntfy.sh/heracraft-repose-8f3a
email: on
ntfy: https://ntfy.sh/heracraft-repose-8f3a

$ repose notify test
email: ok
ntfy: ok
```

`notify set` takes `--email on|off`, `--ntfy URL|off` (I-8; `none`, the first spelling, still works, I-619), `--gchat URL|off` (I-692), `--slack on|off|dm|CHANNEL` (I-1802) and `--hold off|DURATION` (I-1282) and sends
no test; `notify test` does, and exits 1 when a channel failed.

```
$ repose notify set --gchat 'https://chat.googleapis.com/v1/spaces/AAAAx1yZ/messages?key=...&token=...'
email: on
ntfy: off
gchat: on, space AAAAx1yZ

$ repose notify
email: on
ntfy: off
gchat: broken since 2026-10-12 (Google refused the webhook)
slack: on, workspace Acme, DM
hold: 2m
```

`notify set --hold off|DURATION` (I-1282) is how long a report waits
while somebody is typing in the machine: `off` sends at once, an hour is
the most. A question is never held.

On the phone (ntfy):

```
repose · todo-app
claude is done: "Added auth flow, 14 tests green, committed 3f9e2a1"
```

```
repose · todo-app
codex needs input: "Should I drop the legacy sessions table?"
```

In `repose status`:

```
todo-app  running 3h12m  large
  agents     codex needs input
  ...
  last event 2m ago, codex needs input "Should I drop the legacy sessions table?"
```

## Behaviour that must hold

Events (see agents.md for how each agent produces them):

- Kinds: `error`, `agent_done`, plus the platform-originated
  `trigger_failed` (I-1256: a trigger's run that failed or timed out),
  `billing_stopped`, `base_update_failed`, `snapshot_failed`,
  `destroy_failed` (DECISIONS I-165: the CLI no longer waits for a
  destroy, so its failure is announced), `stop_failed` (I-710, for the
  same reason: `repose stop` returns once the stop is under way; title
  `<project>: stop failed`), `personal_failed` (I-490: the
  account's machine.nix did not build or switch on that project, which
  keeps its revision), `boot_failed` (I-590: a start or forced reboot
  gave the machine a new system that never reached Ready, and it runs its
  previous one; title `<project>: new system did not boot`),
  `host_moved` (I-964: the machine was restored onto another host from its
  latest snapshot, and only when it was running, because a move gives a
  stopped machine back stopped and there is nothing to have missed) and
  `abuse_stopped` (I-239: the guest was stopped because a cryptocurrency
  miner was running; the summary says which process and, on the third
  stop in 24 hours, that the project cannot start until reviewed),
  `idle_running` (DECISIONS I-262: a running guest with no SSH session,
  no tmux client and no working agent for 24 hours (a laptop herdr's
  bridge is an SSH session, I-511); once per idle
  stretch, title `<project>: unused for 24h, holding plan memory` since
  I-617, never a stop),
  `temp_expiring` and `temp_destroyed` (DECISIONS I-347: a temporary
  machine an hour before its end, titled `<project>: destroyed in an
  hour`, and its end, `<project>: temporary machine destroyed`),
  `machines_restarted` (DECISIONS I-645: one per user per host restart,
  naming no project, titled `The server running your machines
  restarted`, with a line per machine started again or not and why; it
  follows `notify_email`, the ntfy URL and the Google Chat webhook like
  any machine notification,
  and is never sent twice for one restart; the per-machine
  `host_restarted` project event notifies nobody), and
  the agent-sent `agent_message`, `agent_question` and `agent_done`
  (DECISIONS I-244, I-688, below). A finished turn (`completed`: Claude's
  `Stop`, codex `agent-turn-complete`, opencode's idle, herdr's completion
  and the tmux-idle heuristic) is recorded as an event and sets the
  agent's state, and queues no delivery (I-688). `base_updated` is an
  event on the same terms (I-1094): a base that reached the machine
  asks nothing of the owner, so it shows in `repose events` and on the
  dashboard and queues no delivery on any channel; `base_update_failed`,
  which leaves the machine on the base it had, still notifies. Each carries the agent name (agent kinds only), the
  tmux window or herdr agent key (I-504), a summary of at most 1 KB, and
  a timestamp. On a herdr project, herdr's `blocked` sets gemini's and
  pi's state to needs input without a notification; their finished turns
  are recorded as `completed`.
- The summary is what the agent's hook provided, truncated. It may include
  the agent's own last message. It never includes the prompt the user typed
  or terminal contents beyond what the hook payload carries.
- Heuristic events (pane idle for a gemini or pi that has sent no hook
  yet, I-690) are labelled as such in the message: `gemini went idle`
  rather than `gemini finished`.
  As shipped, the heuristic never reads pane *text*. It reads only whether
  the pane's process tree has used CPU recently, a stronger guarantee than
  "never sent" (DECISIONS I-49).
- An event reaches the API within 10 seconds of the hook (90 seconds for
  heuristics), and the outbox worker picks up undelivered rows every 2
  seconds. Delivery results are stored per channel on the event row.
- Duplicate suppression: the same `(project, agent, kind)` within 60
  seconds is one event, with a later summary appended to the first rather
  than dropped. A Claude `Stop` hook that fires twice for one turn is the
  reason.
- Rate cap: at most 30 notifications per project in any hour. The count
  is the project's events of notifying kinds in the last hour that queued
  a delivery (a row still in the outbox, or a result in `delivered`);
  before I-691 it counted outbox rows, which are deleted once sent, so it
  never fired. Past it, one `notifications_paused` per hour says when the
  cap lifts, as a time in the user's zone (UTC when none is set): `30
  notifications in the last hour. Paused until 14:32 UTC.` Events are
  still recorded; only delivery stops.
- A way into the dashboard only where the dashboard has an act
  (DECISIONS I-1096). A question carries its answers (its options'
  reply links, else one link to the Questions page, `/questions`, which
  answers it in place; a secret question keeps the project page and its
  `?answer=` query, the only page that takes a value), `billing_stopped`
  carries the plan, and the account kinds carry what each is about
  (the billing page, the notification settings, the plan page for a
  waitlist seat). Every other kind carries no way in at all: no "Open
  project" on a Google Chat card, no project button on an email. The
  agent's own `--link` (I-931) is unaffected and is the message's main
  button. Before this the cards and most emails ended with "Open
  project", which put the reader on a page with nothing on it to do.
  ntfy's `Click`, which is the tap target of the notification rather
  than a button, stays the project's page, or the Questions page for a
  question.
- Presence hold (DECISIONS I-689, I-1272, I-1274, I-1276, I-1282): while
  the owner is at the machine, a report an agent makes waits before it
  reaches their phone. Only the three reports wait: `agent_done`,
  `agent_message` and `error`. A question (`agent_question`, a secret
  ask included, I-1242) goes out at once, present or not: the owner at the machine may be in
  another window or on another desktop, and an agent waiting on an
  answer is not news that keeps. Platform and account kinds are never
  held.
- Present means the project's latest guest sample, at most 2 minutes
  old, says somebody typed in the machine's tmux within the last 5
  minutes (`meter_samples.last_input_at`, from the newest
  `client_activity` of a tmux client, I-1272, or the last prompt typed in
  Claude Desktop on the machine, I-1774: not one `say`, a trigger or the
  relay delivered). An open session is not
  presence: a laptop left attached answers "a session exists" all day
  and said nothing about whether anyone was there, which held the
  owner's pings for the whole window while they were away. A sample
  with no `last_input_at` comes from a guest or a host from before
  I-1272 and is read by the old rule, `tmux_clients + ssh_sessions >
  0`, for one release. `repose-presence` in the guest (I-1098,
  agents.md) still answers the other question, "is a session open", and
  is unchanged: it decides whether `localhost:PORT` reaches the user's
  laptop, which an idle session does.
- The hold is the user's: `users.notify_hold_seconds`, 2 minutes by
  default, 0 for off, an hour at most (I-1282, `repose notify set
  --hold`, Settings → Notifications). While present the worker moves the
  row's `next_at` on by 30 seconds without counting an attempt and
  writes `held` to `delivered[channel]`, for at most that long from the
  event, then sends.
- Before sending a row of an agent kind, the worker drops it and writes
  `dropped: resolved` when what it reports is over (a question too,
  though never held): the question is no longer pending (answered
  anywhere, answered in the terminal, withdrawn, expired). A
  `needs_input` row, which only an api from before I-1744 queues, is
  always dropped.
- A permission prompt (`needs_input`) notifies nobody (DECISIONS I-1744,
  superseding I-1276 and I-1278 for it). It is an event, deduped like a
  notifying kind, sets the agent's state, and is listed in Messages, in
  `repose questions` and on the dashboard's Questions page under
  "Waiting at a prompt in their terminal". Each row's "Answer in
  Messages" opens the project's Messages box on that agent (`?to=` its
  window, or a windowless agent's id), and an agent outside any terminal
  reads "claude (no terminal)"; one that
  a message cannot reach (no inbox: not a Claude Code, or one whose hooks
  gave no inbox, I-1766, I-1784) has no link and reads "Answer it where
  it runs." (agent-int review F4, after I-1772 made Remote Control
  sessions such agents).
- Delivery runs on up to 8 workers. Each user's rows on one channel go in
  order on one lane, so a hanging ntfy server delays its owner's rows
  only (I-691). Resend gets `Idempotency-Key: <event id>/email`, so a
  retried send cannot mail twice.
- `repose events` and the dashboard's event rows say why a notification
  went nowhere, and only then (I-1280): `not sent yet: you are at the
  machine` for a held row, `not sent: it was over by then` for a
  dropped one. A row that reached a channel, or that queues no delivery,
  says nothing.
- `delivered[channel]` holds a send time, `held` while the presence hold
  waits, `dropped: resolved`, `error: <why>` while retrying or `failed:
  <why>` after the last try. The why is a few words
  (`the server answered 403`, `no answer within 15 seconds`, `could not
  connect`, `not configured on this server`), never the error text, which
  for a network error names the URL (I-691).

Agents can message you and ask questions (DECISIONS I-244, I-245):

- `repose-notify TEXT` in any guest shell sends TEXT (1 KB) as an
  `agent_message`: title `<project>: <agent> says`, ntfy priority 3. It
  returns at once. Messages are never collapsed into each other and count
  against the 30-an-hour cap like any event.
- `repose-notify --done TEXT` sends TEXT (1 KB) as an `agent_done`: title
  `<project>: <agent> is done`, email subject `<project>: <agent> is
  done`, ntfy priority 4. The agent says the work the owner asked for
  is finished, since a finished turn notifies nobody. Like a message it is
  never collapsed and counts against the cap (I-688).
- A trigger's run that ends `failed` or `timeout` sends a
  `trigger_failed` (DECISIONS I-1256): title `<project>: trigger
  failed`, which is every other event's shape, and a body whose first
  words are the trigger's name and what happened
  (`sweep failed: the agent is not logged in`), as
  `features/triggers.md` §4.1 words it. ntfy priority 4 (`claude is not logged in`, `killed at the timeout`,
  `the prompt file is missing`), with the run id. It is a **platform**
  kind, not an agent kind: it is never held while the owner is at the
  machine (I-689 holds agent kinds), because a trigger that fails in
  silence is the failure triggers exist to make visible. It counts
  against the 30-an-hour cap like every event, and it is collapsed by
  the 60-second dedupe on `(project, kind)` like every platform kind, so
  a trigger failing in a loop costs one notification a minute and not
  thirty. `repose triggers add --no-notify` turns it off for one trigger
  without turning the trigger off. A run that ends `done` notifies
  nothing of itself: what the owner hears is whatever the agent sent with
  `repose-notify --done`, which is I-688's rule.
- `repose-ask [--options A,B,C] [--timeout 30m] QUESTION` sends an
  `agent_question` (title `<project>: <agent> asks`, ntfy priority 5) and
  blocks until the owner answers, then prints the answer. Exit codes: 0
  answered, 1 guestd unreachable, 2 usage, 3 timeout, 4 no channel on, 5
  cancelled (dismissed, withdrawn by the agent, guest stopped, or the
  question is gone after a reboot), 6 answered in the terminal, 130
  interrupted. At most 3 options; timeout 30 minutes by default, 24 hours
  at most.
- `repose-ask --secret NAME REASON` (I-929) asks for the named secret
  instead: title `<project>: <agent> asks for NAME`, no options and no
  reply links. Email, ntfy and Google Chat carry one link, "Enter NAME",
  to the project page with `?answer=<question id>`, which opens the
  dashboard's secret dialog; the email adds that a reply does not set it.
  The value is stored as the project's secret and never in the question;
  the agent's repose-ask prints nothing and returns once the machine has
  the secret. It waits 2 hours by default, and a link opened signed out
  comes back to the dialog after sign-in.
- `--link URL [--label TEXT]` on `repose-notify` and `repose-ask` (I-931)
  attaches one link: the Google Chat card's only button on a message
  (after a question's own, before an act where the kind has one), an
  ntfy `view` action within its three, the email's
  main button (a question keeps its way to answer as the main one and the
  link goes under it), and a link under the message on the dashboard and
  after it in `repose events`. Its text is "LABEL · HOST". Without
  `--link` there is no link button; an address in the text is text.
- Answering in the terminal (I-690): any prompt the owner sends the agent
  that asked closes its open questions; all five agents report the prompt
  through a hook (gemini and pi through the platform's extensions). The
  guest matches the agent process, not the window, and never reads the
  prompt. An agent outside any terminal (Claude Desktop) is matched by the
  process its own hooks name, found through the agent registry (I-1768).
  `repose-ask --cancel` withdraws the agent's own open questions
  (`--cancel ID` one, `--cancel --all` every one on the machine), and a
  question whose asker was killed closes after 90 seconds without a poll.
  Each close reaches the api with its reason and is re-sent on hostd
  reconnects for 10 minutes, so a lost close no longer leaves a question
  pending until it expires.
- The owner answers from ntfy (one `http` button per option, calling a
  signed reply link; no login), Google Chat (one `openLink` button per
  option to the same link with `via=gchat`, whose GET shows the confirm
  page), Slack (one button per option, or an Answer button that opens a
  dialog, answering in Slack itself, `answered_via='slack'`, I-1800), email (one link per option, which opens a
  page whose button answers; replying to the email does nothing), the
  dashboard's Questions page, which lists every waiting question and the
  last week's answers, the first one on /projects and the project's own on
  its Overview (buttons or a text box, and Dismiss; I-693, I-841), or the
  laptop: `repose
  questions` lists the waiting ones, `repose reply [PROJECT] [ANSWER]`
  answers and `repose reply --dismiss [PROJECT]` dismisses (I-690), both
  listing instead of guessing when several are waiting. A question the
  owner answered in the agent's terminal, or the agent withdrew, closes
  from the guest with a reason: the api stores `answered` with no answer
  and `answered_via='terminal'`, or `cancelled` with
  `answered_via='agent'`, and says "answered in the terminal" or
  "withdrawn by the agent" wherever it describes a closed question
  (I-690). The first answer wins everywhere; a later one is refused
  with the answer that won.
- The answer reaches the waiting command within seconds over the
  hostd↔guestd channel, and survives a hostd, api or guestd restart; a
  guest that stops or reboots ends its questions.
- A question being answered on the dashboard is held open (DECISIONS
  I-1242): while the row's field has focus or a draft, or the secret
  dialog is open for the question, the page calls `POST
  /projects/:id/questions/:qid/hold` at once and every minute, and each
  hold moves the expiry to five minutes from then (never past created_at
  + 24 h + 5 min) and carries the new deadline to the guest as
  `AnswerQuestion` status `extended`. The agent's `--timeout` is a floor,
  not a wall, while the owner is typing; a tab that is closed stops
  holding, and the question runs out within five minutes. Failure that
  must not happen: an answer typed into the field lost because the
  question expired under it (2026-11-16).
- Question and answer text are tenant content: shown to the owner, never
  logged, and stored like an event summary.

The owner can speak first (DECISIONS I-1144):

- `repose say [PROJECT] "<text>"` and `POST /projects/:id/say` send one
  message to the project's agent. The api stores it as a `says` row,
  sends a `SayToAgent` down the host's channel and answers with what the
  machine did; it never queues on its own, so a machine whose host is
  not connected, or that does not answer in 20 seconds, is a refusal the
  sender reads.
- guestd types it into the agent's own tmux window, with the submit
  script `repose run -w -p` uses (I-752's screen check), **only while
  the agent's hook state is `idle` or `needs_input`**. Otherwise the
  message waits and goes in at the end of the turn, which the agent
  watcher's 5-second refresh delivers at. Claude Code queues input typed
  mid-turn; opencode, codex, gemini and pi do not all behave the same,
  and a message half-swallowed is worse than one five seconds late.
- One message waits per window, in order. A second replaces the first
  and the answer says `replaced`, which the CLI prints. This is not a
  backlog: nothing drains a queue of messages.
- `--agent <window>` picks a window. Without it a machine with one agent
  window uses it, whatever the window is named; with several the refusal
  names them, and with none it says so. A trigger's run is out of that
  pick while the user has an agent of their own, and is the machine's one
  agent when it is the only one (I-1256, I-1356).
- The text reaches the agent as it was typed when the sender is the
  project's owner, and prefixed `[from <name>]` when it is not. Today it
  is always the owner, so there is no prefix; the field is kept.
- A delivery records an `agent_prompted` event, which notifies nobody
  (it is not in the api's notifying kinds) and carries the sender and
  the window, never the text. Its word in `repose events` and the
  dashboard is "got a message".
- The text is tenant content: stored like an event summary, never in a
  log line, a metric or a notification.
- A message for an agent under herdr is refused: guestd reads herdr's
  panes over herdr's socket and does not write to them.
- A message the agent's terminal took but did not submit (I-752's exit
  5) is dropped with a log line and no event, since typing it again
  would stack a second copy on the first. On the waiting path there is
  nobody to tell.

Channels (`workstreams/13-notifications.md` §5.6):

- Email through Resend, to the account's email, one message per event,
  subject `<project>: <agent> <verb>` for agent events (e.g. `todo-app:
  claude is done`) or a dedicated line for platform
  and account events (`internal/api/notify.Subject`). Every email is
  rendered twice from one content, as HTML and as plain text, and both go
  in the one Resend call (DECISIONS I-291): one HTML layout
  (`internal/api/notify/templates/layout.html`, a 560 px table, inline
  styles, system fonts, the landing's paper and ink in light mode only,
  the word `repose` as the header, no images, no tracking) and one text
  layout, filled from a per-kind partial under `templates/kinds/`. Golden
  files under `internal/api/notify/testdata/<kind>.html|.txt` pin every
  kind (`TestGoldenEmails`, `-update` rewrites them). Everything a tenant
  wrote (a summary, a project name, a question) is escaped where it is
  placed. An agent email carries the summary, a `repose attach` row and,
  once the platform's signing key exists (from
  the api's first start), an unsubscribe line and a matching
  `List-Unsubscribe` header (RFC 8058 one-click). The link opens a page
  whose button turns email off with no login; a GET alone changes
  nothing, and the link expires 90 days after the event the email
  reports, so a retry sends the same bytes under its Idempotency-Key
  (I-442, I-691). An
  `agent_question` email puts a grey line under the title (agent,
  window, `asked 28 Sep 18:00 UTC`, `open until 18:30 UTC`, in the
  user's zone, UTC when none is set), the question
  on a sunken block and one bordered button per option on its own line
  to the signed reply link; a question without
  options gets a `Write an answer` button to the Questions page instead,
  and one for a secret an `Enter NAME` button to the project page's
  dialog (I-929, I-1096). An
  `agent_done` email has the same grey line and the report on a sunken
  block, then the `repose attach` row
  (I-688). Off at signup (I-1924; on before it); an existing
  account that never turned it off kept it on only where email was its
  one working channel.
- ntfy: the user sets any ntfy-compatible URL, including a self-hosted
  server; the platform POSTs the message with a title, a priority (5 for
  `agent_question`, 4 for `agent_done`, failures and
  `machines_restarted` (I-645), 3 for the rest), no tags (ntfy shows a tag as an
  emoji), and a `Click` URL to the project's page (`/projects` for a
  notice that names no project) (I-691). Setting the URL sends nothing; a
  test is sent only on request (`repose notify test` / the dashboard's
  test button, `POST /me/notify-test`), at most 6 a minute, titled
  `repose: test`.
  Topic URLs are stored as configuration, not secrets, but never logged.
- Google Chat (DECISIONS I-692): the user saves a space's incoming
  webhook, which needs a Google Workspace account and is created in a
  desktop browser. The URL must be
  `https://chat.googleapis.com/v1/spaces/<id>/messages?key=..&token=..`,
  is stored with only its key and token, and is a credential: never
  logged (`gchat_url` and `webhook` are on the logger's deny list), never
  returned by the api, the CLI or the dashboard, which show the space id,
  and never in `events.delivered` or an error. A message is one `cardsV2`
  card plus a plain `fallbackText`: a header with the project and
  `<agent> <verb>`, the tenant text HTML-escaped in a `textParagraph`,
  and `openLink` buttons: one per option to its signed reply link;
  Answer (to the Questions page) for a question without reply links;
  Your plan (to `/billing`) for `billing_stopped`; and none at all on
  every other kind, since nothing else has an act on the dashboard
  (I-1096). A close reply has none. A notice whose text opens with
  its subject (`machines_restarted`) takes the email heading as its card
  title, and `fallbackText` (the phone notification) leaves the subject
  out; a platform subtitle and its text are joined by a line break, not
  a third colon.
  Each message has its own `threadKey` (`e-<event id>`, or
  `q-<question id>` for a question) with
  `messageReplyOption=REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD`, and a
  `requestId` of the event id so a retry posts once. When a question
  that reached Chat closes, a `question_closed` user event (no project,
  gchat only) posts a reply in its thread saying how: `Answered yes from
  the dashboard`, `Answered in the terminal`, `Withdrawn by the agent`,
  `Expired without an answer`. A queued question card whose question
  has closed is dropped, not posted, like a held row (`dropped:
  resolved`, I-689). One that posts while its question
  closes calls `questions.ReplyIfClosed` after `delivered.gchat` is
  written, so it still gets its reply; `InsertQuestionClosed` writes at
  most one `question_closed` per question. Posts to one space are at least 1.1 s
  apart; 429 and 5xx retry; 400 fails the row. 401, 403 and 404 set
  `users.gchat_broken_at` once and write one `notify_channel_broken`
  account email in the same transaction; no gchat row is queued or sent
  while it is set, and the channel does not count for `repose-ask`.
  Saving a URL, or a `notify test` that gets through, clears it.
- Slack (DECISIONS I-1800, I-1802): a bot app the user adds with "Add
  to Slack" from Settings → Notifications or `repose notify set --slack
  on` (OAuth v2; bot scopes `chat:write`, `chat:write.public`,
  `im:write`, `channels:read`, `groups:read`). Messages go as a DM to
  the Slack user who added it, or to a channel they choose (a public one,
  or a private one the app was invited to). The bot token is a
  credential, stored as ciphertext under the account's data key and
  never returned or logged; the api, the CLI and the dashboard show the
  workspace and the channel. A message is a header (`<project> ·
  <agent> <verb>`), the tenant's text as `plain_text` (no markup or link
  a tenant could add), a context line with when a question stays open,
  and buttons: one per option, answering in Slack; **Answer** for a
  free question, which opens a dialog whose submission answers and is
  never posted to the channel; **Enter NAME** for a secret, a link to the
  project page's dialog and never a field for the value; the agent's
  `--link`; **Your plan** for `billing_stopped`; nothing on every other
  kind (I-1096). Only the Slack user who added the app, in that
  workspace, can answer: anyone else's press gets an ephemeral refusal.
  When the question closes by any route the message is updated in
  place (`chat.update`) to say how, in the words of the Google Chat
  reply but without a written answer's text, and its buttons go. Slack's own requests (interactivity, events)
  are refused unless signed with the app's signing secret within 5
  minutes. Posts to one channel are at least 1.1 s apart; 429 and 5xx
  retry. `invalid_auth`, `account_inactive`, `token_revoked`,
  `channel_not_found`, `is_archived` and the like, and the
  `app_uninstalled` and `tokens_revoked` events, set
  `slack_installs.broken_at` once with one `notify_channel_broken` email
  (`Slack notifications stopped`); nothing goes to Slack while it is set,
  and the channel does not count for `repose-ask`. Adding it again,
  choosing a channel, or a `notify test` that gets through clears it.
  Removing it uninstalls the app from the workspace.
- Browser notifications (DECISIONS I-1926): standard Web Push. The
  dashboard's Settings → Notifications registers `static/push-sw.js`
  (scope `/`, no fetch handler), asks for permission and subscribes with
  the api's VAPID public key (`notify.push.public_key` on `GET /me`); the
  browser's `PushSubscription` goes to `POST /me/push-subscriptions` and
  is stored per browser in `push_subscriptions` (migration 0072), at most
  20 an account. The endpoint is a capability URL: never returned or
  logged, only its `endpoint_hash`. One outbox row (`webpush`) per event
  goes to every browser of the user: `{title, body, url, tag}`, with
  `title` as ntfy's, the summary (2 KB at most) as `body`, `url` as
  ntfy's `Click` (the Questions page for a question) and `tag`
  `q-<question id>` or `e-<event id>`. The payload is encrypted to the
  browser (RFC 8291, aes128gcm) and the request signed with the VAPID key
  (RFC 8292, `sub` the dashboard URL), so the push service sees only
  ciphertext; `Urgency: high` for a question, `normal` otherwise; `TTL`
  until a question expires, else a day. The endpoint is posted to through
  `notify.PublicClient`, as ntfy's URL is. A 404 or 410 deletes that
  browser's row; the row is sent when one browser took it, retried on 429
  and 5xx when none did, and failed on another 4xx. Without
  `WEBPUSH_VAPID_PRIVATE_KEY` the api starts, `notify.push` is null and
  subscribing answers `503 unavailable`. Safari on iPhone and iPad offers
  push only to a site added to the Home Screen (`static/manifest.webmanifest`).
  The CLI shows the browsers (`repose notify`, `browser:` line) and cannot
  add one.
- All can be on. None is required. Turning one off (`PATCH /me` or the
  unsubscribe link) deletes its already-queued deliveries, the user
  notices such as `machines_restarted` included, rather than sending one
  more batch to a channel the user just disabled; queued account mail
  stays (I-691). The channels a user has on come from one function,
  `events.Channels`.

## Account emails

Account events name a user and no project (`events.user_id`, migration
0007) and are transactional: sent whatever `notify_email` says, by email
only (ntfy is a project channel), and without an unsubscribe line, since
each answers something the user did or is about to be charged for
(DECISIONS I-269, I-291). The list is `events.AccountKinds`; the outbox
reads it, so a producer and the sender cannot disagree. A producer writes
one with `events.InsertAccount(ctx, tx, userID, now, kind, payload)` in
its own transaction (the row and the email are one commit) or
`Ingest.Account`; `payload` is marshalled into `events.summary` as a small
JSON object of the fields the template renders, and a template renders
gracefully when a field is missing. Polar sends, as
merchant of record, the order confirmation (the receipt), the subscription
confirmation, the renewal receipts (`subscription_cycled`,
`subscription_cycled_after_trial`), the card-expiring reminder and the
uncanceled, paused and resumed notices; its 7-day renewal reminder is for
plans of six months or more, so never repose's. `polar-bootstrap` turns
off Polar's emails that repeat these kinds (I-604):
`subscription_trial_conversion_reminder` (ours is `trial_ending`),
`subscription_past_due` (`payment_failed`), `subscription_cancellation`
(`subscription_cancelled`), `subscription_revoked` (`subscription_ended`)
and `subscription_updated` (`plan_changed`). A failed payment produces
one email, ours.

| Kind | Subject | When, and who writes it | `summary` fields |
|---|---|---|---|
| `welcome` | Welcome to repose | first sign-in, `internal/api/auth/users.go` in the user's insert transaction: install, `repose run`, choose a plan; the seven free days | none |
| `waitlist_joined` | You're on the waitlist | `waitlist.Service.Reserve` or `Join` created the row: the place, that a seat is 8 GB running at once, that an email comes at their turn and the hold is 72 hours | `{position}` |
| `waitlist_invited` | A seat is yours for 72 hours | the invite tick or `repose-admin waitlist admit` (replaces `waitlist_admitted`): choose a plan at `/billing` before `hold_until`, what an expired hold means | `{hold_until}` |
| `waitlist_expired` | Your seat hold ran out | the tick, when `hold_until` passed unconverted: off the waitlist until they choose a plan or join again (I-1033) | `{}` |
| `trial_ending` | Your free week ends soon | billing, two days before `trial_end`: the plan, the amount, the charge date, the cancel link | `{plan, amount_cents, charge_at}` |
| `own_trial_ending` | Your Own hardware trial ends soon | billing's hourly tick, three days and one day before `own_trial_ends_at`, two at most (I-1814): the end's date, that running machines are snapshotted and stopped then and nothing deleted, that choosing Own hardware before then keeps them running with the first charge on the end's day | `{plan, amount_cents, ends_at}` |
| `own_trial_ended` | Your Own hardware trial has ended | billing's hourly tick, once, when an ended trial with no plan has had its running machines stopped (I-1816): the date, nothing deleted, the price, choose it and start the machines again | `{plan, amount_cents, ends_at, stopped?}` |
| `payment_failed` | Your payment failed | billing, day 0 and day 2 of `past_due`: update the card in Polar's customer portal, machines run three days, then stop | `{plan, amount_cents, portal_url?}` |
| `subscription_cancelled` | Your plan is ending | billing, on a cancellation: the end date, machines stop then, snapshots kept 30 days, resume link | `{plan, ends_at}` |
| `subscription_ended` | Your plan has ended | billing, at the end: machines stopped, the retention date, how to come back | `{plan, ended_at, retention_until}` |
| `plan_changed` | Your plan changed | billing, on an upgrade or a scheduled downgrade | `{from_plan, to_plan, effective_at}` |
| `egress_stopped` | Your machines were stopped: egress limit | billing, at four times the egress allowance: the period's egress, the limit, until when, the upgrade link | `{plan, egress_gb, limit_gb, until}` |
| `notify_channel_broken` | Google Chat notifications stopped, or Slack notifications stopped when `channel` is `slack` | the outbox, the first time Google refuses the user's Chat webhook with 401, 403 or 404 (I-692), in the transaction that sets `gchat_broken_at`: the space, the date, that nothing goes to Google Chat until a new URL is saved or a test gets through; for Slack (I-1800) the first refusal or uninstall, in the transaction that sets `slack_installs.broken_at`, naming the workspace | `{channel, space, since}` |
| `trigger_failed` | `<project>: the <trigger> trigger failed` | a run that ended `failed` or `timeout`, from the machine's own report (I-1256), unless the trigger says `--no-notify`: the reason in the words of `features/triggers.md` §4.1, and the run id | `{trigger, run_id, state, reason}` |
| `disk_over_plan` | Your projects hold more than your plan's disk | billing's hourly tick, once a period, when the projects hold more than the plan's disk (I-585): what they hold, the plan's disk, that machines keep running and starting, what is refused until they hold less, and that a deleted file stops counting within a day or at the machine's stop | `{plan, held_gb, limit_gb}` |

`billing_stopped` (`Your machines were stopped: a payment failed`) and
`abuse_stopped` (`Your machine was stopped: a cryptocurrency miner was
running`) stay project events with their own subjects, rendered through
the same layout. Dates in payloads are RFC 3339 and render as `4 October
2026 at 14:00 UTC`; amounts are cents and render as `$29.00`; plans are
`solo|plus|pro` and render as their names.

Agents' own features are untouched: Claude Code Remote Control works from a
guest when the user logged in with a subscription inside it; Claude channels
(Telegram, Discord) work if the user configures them. The platform does not
proxy or intercept these. Where `remote_control = true` asks for it, repose
starts Remote Control on the machine (DECISIONS I-1132,
`docs/features/agents.md`); a turn that ends then pushes twice, once from
repose's `--done` and once from Claude's own **Push when Claude decides**, if
the user turned that on. repose changes neither.

Dashboard and CLI:

- `repose status` shows the last event per agent window.
- `repose events`, its own command, lists
  the last 50 events with timestamps.
- `repose questions` and `repose reply` (above); the dashboard shows
  pending questions in one "Waiting on you" card, first on /projects
  (grouped by project, 3 rows before "Show all N") and across the project
  page under its status line. Both answer in place. A question that closes
  while on screen, wherever it was answered, stays 8 seconds as one line
  naming the answer and where it came from (`answered_via`), then leaves
  (I-693). A cancel reads "Dismissed" only with `answered_via` dashboard,
  "Withdrawn by the agent" with `agent`, and "The agent stopped waiting"
  with none (`asker_gone`, `interrupted`, a machine stop).
- The dashboard project page's Events card shows the event stream, newest
  first, with the agent and the summary. It answers the first half of "I
  got nothing": whether the event happened. `GET /projects/:id/events`
  also returns each event's `delivered` (a send time, `held`, `dropped:
  resolved`, `error: <why>` or `failed: <why>` per channel), which
  answers the second half; `ops/RUNBOOK.md` "No notifications arriving"
  reads it.

## Depends on

Workstreams 13 (delivery, dedupe, rate cap, Resend, ntfy, Google Chat, Slack, unsubscribe), 04
(hook socket, AgentEvent, the tmux-idle watcher), 03 (Event forwarding), 05
(ingest, events routes, `PATCH /me` notify settings, the ops engine's
platform-event hook), 07 (`notify` and `events` commands), 08 (settings and
event stream pages), 02 (`repose-hook` and wrappers), 09 (`billing_stopped`'s
producer, `internal/billing/dunning.go`, and the plan emails of I-291).

## Deferred

Telegram and Discord webhooks. A platform mobile app. Answer buttons on a
browser notification. Per-project channel overrides. Digest mode. Per-channel
delivery status on the event stream, which needs `events_outbox`'s state
on the events route before the dashboard can render it.
