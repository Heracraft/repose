# HTTP API

Base: `https://api.repose.run/v1`. JSON. Auth: `Authorization:
Bearer <Logto access token>` for user routes, or `Bearer rpt_...`, an API
token the user minted (DECISIONS I-1314): the api looks it up by its
sha256, loads its user, and refuses the call with `403 forbidden` when
the route needs a scope the token lacks (`detail.reason = token_scope`,
`detail.needs`, `detail.scopes`), when the token is bound to another
project (`token_project`), or when the route is one no token opens
(`token_never`: the account, billing, SSH certificates, the browser view,
tokens). An expired or revoked token is `401 unauthenticated` with
`detail.reason = token_expired` or `token_revoked`. `GET /me` made with a
token adds `token`, the row `GET /me/tokens` lists for it. The
routes a scope opens are listed in docs/features/tokens.md. The Logto
resource is (resource
`https://api.repose.herakraft.co`, an opaque audience that kept its name
when the api moved to `api.repose.run`, DECISIONS I-1156; verified against
Logto JWKS, `sub` is the user id). Internal routes under `/internal/` are for the gateway and use the
gateway's mTLS client certificate: CN `gateway`, from the host CA; any other
client certificate, a host's included, fails the TLS handshake (I-431). Errors: `{ "error": { "code": "...",
"message": "...", "detail": {...} } }` with codes `unauthenticated`,
`forbidden`, `not_found`, `invalid`, `conflict`, `payment_required`,
`capacity`, `waitlisted`, `rate_limited`, `billing_disabled`,
`nix_config_retired` (409, I-1462: a Nix file sent to a machine that runs
the Ubuntu base; see Config), `menu_stale` (409, I-1528: a config change
from a client that read an older revision; see Config), the connector
codes of "Connectors" (`connector_exists`, `connector_name_reserved`,
`connector_check_failed`, `connectors_not_enabled`,
`connector_not_allowed`, `connector_broken`, `not_running`,
`connector_tokens_live`, `github_mode_off`), `github_not_connected` (409, I-1872: `PATCH /me` asks for the GitHub App mode with no working GitHub connector), `payments_down` (502, I-1928: Polar failed a checkout; the message is the buyer's sentence and the dashboard shows no outage bar for it), `internal`.
Three codes come with a 503 and are answers: `capacity` (no
host can take the machine), `waitlisted` and `billing_disabled`; any other
5xx is the api failing. This is the one list; the dashboard's outage bar
(`ANSWER_503` in `apps/web/src/lib/api/errors.ts`) and its docs point here
(I-393).
`waitlisted` (503) refuses a plan's checkout while the fleet has no free
seat and puts the user on the waitlist; `detail` is `{position, joined_at,
email}` and `message` is the whole sentence (DECISIONS I-269, I-290).
`payment_required` (402) carries `detail.reason`, listed under "Usage and
billing".
A create or an as-new restore past the account's project cap is `400
invalid` with `detail: {reason: "project_limit", limit, projects,
requested?}`; the cap is 100 live projects,
running or stopped, on every plan (DECISIONS I-569; `reason` added
then, `limit` and `projects` were there before).
Every response
carries `X-Request-Id`, and `X-Repose-CLI-Latest` (the newest CLI release,
`vX.Y.Z`) once the api has read it from the releases/latest redirect; a
client must accept an answer without it (DECISIONS I-626).
`X-Repose-CLI-Oldest` (`vX.Y.Z`) is the oldest CLI release this api still
answers as this document describes. It is absent while every release is,
which is the state `clirelease.Oldest = ""` ships in; the commit that
removes a request or answer shape raises it to the first release that no
longer carries that shape. A client must accept an answer without it, and
the header never refuses anything: a CLI below it says so on stderr and
goes on (DECISIONS I-1088).

## Users

| Method | Path | Body / result |
|---|---|---|
| GET | `/me` | `{new_machine_runtime (nix|erofs: what a create without guest_runtime makes, so a client offers only that base's agents, I-1762), id, handle, email, github_login, tz, created_at, billing: {status: none\|trial\|active\|past_due\|suspended\|exempt, plan: solo\|plus\|pro\|own\|null, seats, period_end, trial_end, cancel_at, has_card, trial_credit_cents, own_trial: {days, ends_at}}, limits: {projects, xl, memory_gb, disk_gb, egress_gb, hosts}, notify: {email, ntfy_url, gchat: {space, broken_at}\|null, slack: {workspace, team_id, channel: {id, name}\|null, broken_at}\|null, push: {public_key, devices: [{id, label, created_at, endpoint_hash}]}\|null, hold_seconds}, github: {mode, automatic, login_copy, token_expires_at}, waitlist: {position, joined_at, invited_at, hold_until}\|null}` (`own_trial`, added by I-1814, additive: the Own hardware trial, `days` 14 (`billing.OwnTrialDays`) and `ends_at` null until it starts, when a host of an account with no plan has joined (the first own-host gate check or the hourly tick), never cleared, so once per account; an older api sends none; `status` is a projection of the subscription, I-289: `none` is an account with no plan yet, `trial` a `trialing` subscription; `trial_credit_cents` is always 0 and `xl` is 1 on Pro, 0 otherwise, both kept one release; `waitlist` is set while the user holds a place, I-290; `limits.projects` is the account's project cap, running or stopped, the same on every plan: 100, or `users.project_limit` when an operator set it higher, I-569; `notify.gchat` is the Google Chat channel, I-692: `space` is the id from the webhook URL and `broken_at` is when Google refused it, else null; the URL itself is never returned; `notify.slack` is the Slack app, I-1800: the workspace it was added to, the channel it posts in (`null` for a DM to the Slack user who added it) and `broken_at`, when Slack refused it or the app was removed; the bot token is never returned; `notify.push` is browser notifications, I-1926, added additively: `public_key` is the VAPID key a browser subscribes with, `devices` the browsers that have them on, newest first, each with a `label` from its User-Agent ("Chrome on macOS") and `endpoint_hash`, the first 8 bytes of the endpoint's SHA-256 in hex, which a page compares with its own; the endpoint itself is never returned; null when the server has no VAPID key; `notify.hold_seconds` is the presence hold, I-1282: how long a report waits while the owner is at the machine, 0 for off; `limits.hosts` is how many hosts of their own the account may register, I-1364: the plan's figure, 0 when the plan sells none, and `POST /hosts` refuses past it; since I-1594 the Own hardware plan and a billing-exempt account have no limit, and since I-1704 the hosted plans neither (0 without a plan until I-1814; since I-1814 an account with no plan has 3, `billing.OwnTrialHosts`, while its Own hardware trial may start or runs, and 0 once it has ended), which is the finite figure 2147483647 (`billing.UnlimitedHosts`, 1 and 8 before it) so a client that compares needs no special case, and a client that prints it says "any number"; `github` is the account's GitHub answer, I-1340, I-1342 and I-1872: `mode` is what the machines use for GitHub, `login` (the laptop's GitHub CLI login, copied), `app` (repose's GitHub App acting as the user) or `none`, added by I-1872; `login_copy`, kept one release for an older CLI, is `mode = login`, whether a laptop may copy this account's GitHub CLI login into its machines; and `token_expires_at` is what GitHub said about the `GH_TOKEN` the account stored, null when it said nothing or when that secret is gone; the token itself is a secret and is never returned) |
| PATCH | `/me` | `{tz?, notify: {email?: bool, ntfy_url?: string\|null, gchat_url?: string\|null, slack?: null, slack_channel?: string\|null, hold_seconds?: int}, github?: {mode?: login\|app\|none, automatic?: bool, login_copy?: bool, token_expires_at?: time\|null}}`. `github.mode` sets what the machines use for GitHub (I-1872): `app` without a connected, unbroken GitHub connector is `409 github_not_connected`; leaving `app` ends every live GitHub grant; entering it issues each running machine's automatic GitHub grant. `github.automatic` (I-1908, default true) is whether `app` gives each machine its own repository without asking: false ends every live automatic grant, true issues them now; it is applied before `mode`; a change queues UpdateSecrets for each running project with a `GH_TOKEN`, which `app` keeps off the machine. The older `github.login_copy`: true sets `login`, false sets `none` (an account in `app` stays there). A laptop that has turned the copy off in its own `config.toml` stays off whatever the mode says. `github.token_expires_at` is what GitHub answered for the `GH_TOKEN` just stored, or null to clear; a time more than a day in the past or more than ten years ahead is `400 invalid`, and nothing is ever refused by it (I-1342). `DELETE /me/secrets/GH_TOKEN` clears it. `hold_seconds` is 0 (off) to 3600, else `400 invalid`; it holds `agent_done`, `agent_message` and `error` only (I-1276: a question and a stopped agent are never held). An `ntfy_url` must be http(s); one whose host is `localhost` or a literal non-public address is `400 invalid` (DECISIONS I-444). A `gchat_url` must be `https://chat.googleapis.com/v1/spaces/<id>/messages?key=..&token=..`, else `400 invalid` without quoting it; it is stored with only its key and token as query (a pasted `threadKey` is dropped), and saving one clears `broken_at`. `null` or `""` clears either URL and drops that channel's queued notifications (I-692). `slack: null` removes the Slack app: it is uninstalled from the workspace, best effort, and Slack's queued notifications are dropped; any other value is `400 invalid`, since Slack is added with `POST /me/slack/install` (I-1800). `slack_channel` is a channel's id or name (with or without `#`), or `""`, `"dm"` or null for a DM to the Slack user who added the app: `409 conflict` without Slack, `400 invalid` for a channel Slack does not list or a private channel the app is not in, and setting one clears `notify.slack.broken_at` |
| POST | `/me/slack/install` | `{url}`: Slack's "Add to Slack" page for this user (OAuth v2, the bot scopes `chat:write`, `chat:write.public`, `im:write`, `channels:read`, `groups:read`), whose signed state works for 15 minutes. `503 unavailable` when the server has no Slack app (I-1800). No API token opens it |
| POST | `/me/push-subscriptions` | `{endpoint, keys: {p256dh, auth}}` (a browser's `PushSubscription`) → `201 {id, label, created_at, endpoint_hash}`: turns browser notifications on for that browser (I-1926). The endpoint must be https and at most 1024 characters, `p256dh` a P-256 public key and `auth` 16 bytes, both base64url, else `400 invalid`. The same endpoint again replaces the keys and moves the row to this account. At most 20 per account (`400 invalid` past it). `503 unavailable` when the server has no VAPID key. No API token opens it |
| DELETE | `/me/push-subscriptions/{id}` | `204`: that browser's notifications off; with the last one gone the queued web push notifications are dropped. `404 not_found` for an id that is not the account's. No API token opens it |
| GET | `/me/slack/channels` | `{channels: [{id, name, private}]}`: the workspace's public channels and the private ones the app is in, where `slack_channel` may point. `409 conflict` without Slack; no API token opens it (I-1800) |
| GET | `/slack/oauth?code=&state=` | no auth; where Slack sends the browser after "Add to Slack". Exchanges the code (`oauth.v2.access`), stores the bot token as ciphertext under the account's data key, and redirects (302) to the dashboard's `/settings/notifications?slack=connected`, or `slack=cancelled\|expired\|failed\|unavailable`. Installing again keeps the channel when the workspace is the same, and clears `broken_at` (I-1800) |
| POST | `/slack/interactivity` | no auth; Slack's own call, refused `401` unless `X-Slack-Signature` checks out with the signing secret over `v0:<timestamp>:<body>` and the timestamp is within 5 minutes (I-1800). A question's option button answers it with `answered_via: slack`; a free question's Answer button opens a dialog (`views.open`) whose submission answers it; a press or a submission by anyone but the Slack user who added the app, in that workspace, answers nothing and gets an ephemeral refusal (in the dialog, an error under the field). A secret question has only a link to the dashboard |
| POST | `/slack/events` | no auth; signed as above. Answers Slack's `url_verification` with its challenge; `app_uninstalled` and `tokens_revoked` mark the workspace's installs broken, once each, with one `notify_channel_broken` email (I-1800) |
| DELETE | `/me` | begins cancellation (stops guests, 30-day retention) |
| POST | `/me/notify-test` | sends a test event to every configured channel → `{email?: ok\|error, ntfy?: ok\|error, ntfy_error?, gchat?: ok\|error, gchat_error?, slack?: ok\|error, slack_error?, webpush?: ok\|error, webpush_error?}`; a channel that is off is left out (a broken Google Chat webhook is tried, and an `ok` clears `broken_at`, I-692), and `ntfy_error` (added with I-622) says in a few words why the user's ntfy URL failed: `the server answered 403`, `the address is not on the public internet`, `the server redirects, and repose follows no redirect`, `no answer within 15 seconds`, `the host name does not resolve`, `could not connect`; `gchat_error` uses the same words, plus `the server answered <status>: the webhook was deleted, or its space removed it` for 401, 403 and 404 (the status is the one Google answered). It never repeats the URL. Slack is tried when the app is added, broken or not (an `ok` clears `broken_at`), and `slack_error` is `Slack answered <error code>` or `Slack is not connected` (I-1800). `webpush` (I-1926) is tried when a browser has notifications on and the server has a VAPID key: `ok` when one browser took it; `webpush_error` is `the server answered <status>`, `no browser has notifications on` (each was forgotten by its push service and removed) or the network words above. The message is its own kind, titled `repose: test` (body `This is a test from repose.`), and is never stored as an event (I-691). At most 6 a minute per user; the seventh is `429 rate_limited` with `Retry-After` (I-691) |
| GET | `/me/config` | the account's personal layer, `machine.nix` (DECISIONS I-490): `{revision_id, fragment, created_at, source: cli\|dashboard, opted_out: [slug]}`; `revision_id`, `created_at` and `source` are null and `fragment` is `""` when the account has none. `opted_out` lists the live projects that keep it off |
| PUT | `/me/config` | `{fragment, base_revision_id?, source?: cli\|dashboard}` → `{revision_id, fragment, created_at, source, projects: [{project_id, slug, revision_id, op_id?, merged?, running}], unchanged?}`. `fragment: ""` removes the layer. Validated like a project fragment: 256 KB, then Nix's parser, whose `400 invalid` names `machine.nix:L:C` with `detail.personal_line`; a secret's value in it fails the build that would carry it (`machine.nix contains the value of secret NAME`). `base_revision_id`, when present, must be the account's current revision (`""` or null when it has none), else `409 conflict` "machine.nix on your account changed since this copy was pushed" with `detail: {current_revision_id, source, created_at}`; the CLI sends the revision it last pushed. The same text as the current one answers `unchanged: true` and rebuilds nothing. A new text gives every live `nix` project that has not opted out (an `erofs` project never carries it, I-1462), running ones first and at most 50, a revision with its current fragment and the new layer, and a build op queued behind whatever the project is doing: a running machine switches in place, a stopped one at its next start (`projects[].running`). A build of an earlier personal change that has not started takes the new text instead (`merged: true`, no `op_id`). A personal build that fails leaves the machine on its current revision and records a `personal_failed` event naming `machine.nix` |
| GET | `/me/config/revisions` | `[{revision_id, created_at, source, bytes}]`, newest first, at most 50 |
| GET | `/me/tokens` | the account's API tokens (DECISIONS I-1314): `[{id, name, prefix, scopes: [read\|projects\|config\|secrets\|triggers\|agents], project: {id, slug}\|null, expires_at, created_at, last_used_at\|null, revoked_at\|null}]`, live ones first, then those revoked within 30 days. Never the token |
| POST | `/me/tokens` | `{name, scopes: [...], project_id?, expires_in_days?}` → 201, the row above plus `token`, the one answer that carries it (`rpt_` and 43 characters). `name` matches `[a-z0-9][a-z0-9-]{0,31}` and is free among the account's live tokens, else `409 conflict`, `detail.reason = name_taken`; `scopes` is one or more of the six, else `400 invalid`, `detail.reason = scopes`; `expires_in_days` is 1 to 365, 30 unless given (I-1320); `project_id` binds the token to that project (I-1318), `404 not_found` for one the account does not have. A 21st live token is `400 invalid`, `detail.reason = token_limit` |
| DELETE | `/me/tokens/:name` | 204; the token stops working at once and the row stays 30 days as `revoked_at`. `404 not_found` for a name the account has no live token by |
| GET | `/notify/unsubscribe?token=` | no auth; the link in an email's unsubscribe line and its `List-Unsubscribe` header (13-notifications.md §5.6, DECISIONS I-442). The token is signed and names the user and an expiry 90 days after the email was sent; a token of the earlier shape (the user id alone, no expiry) is still accepted until the release after next. Answers an HTML page with a button that POSTs; a GET changes nothing, because mail scanners open links. Expired → `410`, invalid → `400`, both HTML |
| POST | `/notify/unsubscribe?token=` | no auth; sets `notify_email = false` and drops queued email rows, answering an HTML confirmation. `token` may also be a form field; a mail client's RFC 8058 one-click POST (`List-Unsubscribe=One-Click` body, token in the query) is the same call. Expired → `410`, invalid → `400` |

`handle` is derived from the GitHub login at first sign-in, lowercased, `[a-z0-9-]`,
unique; it is the second half of the SSH login name.

## Hosts you own (DECISIONS I-1366)

A host the user owns is a machine of their own that joined their account:
their projects run on it and nobody else's ever does, and it is outside
the seat count, the waitlist and the host gauges, because repose did not
buy it. These routes are the whole of it; the hosts repose runs are
the operator's (`repose-admin hosts`) and appear on none of them.

| Method | Path | Body / result |
|---|---|---|
| GET | `/hosts` | `[Host]`, oldest first: the hosts this account owns. A host that has not registered carries `join_token_expires_at`, until when it can join (ENG-60): past it the install never finished, and the CLI and dashboard call it `expired`; absent from an older api and on every other host. `locked: true` is set on a Mac logged in with its screen locked, whose resting machines keep their memory until the unlock (I-1726). A host repose runs is never listed, and neither is another account's, so an empty list is the answer for almost every account |
| POST | `/hosts` | `{name?, provider?}`, or no body at all, which is the same as no name; `provider` is `mac` or `metal` (the default), what the caller knows the machine is before it registers (`repose host add` on a Mac sends `mac`, I-1700; anything else is `400 invalid` `reason: provider`), kept as the host's `provider` → `201`, the `Host` plus `join_token`, `join_token_expires_at` and `install`: the one answer that carries the token, as a minted API token is. `name` matches `[a-z0-9][a-z0-9-]{0,31}` and is free among this account's hosts; without it the api names the host `host-1`, `host-2`, … in the account, and the caller never invents a name. The token is single-use and valid 24 hours, the same token `repose-admin hosts add` mints, and the host trades it for its identity with `Register` (`grpc-hostd.md`) |
| DELETE | `/hosts/{id}` | `204`: the host is drained and retired, its certificate serials and its unused join token cleared so it cannot come back on them, and a machine that is still dialling is refused. A host that still holds live machines is `409 conflict` `host_has_projects` with their slugs, **unless its state is `unreachable` or `lost`**, where it is retired with them still on it (I-1420): a destroy's phases are skipped only for `lost` and `retired` (I-924), so refusing left an account unable to remove the host, unable to destroy the machines and unable to add a replacement against the plan's one slot. The machines are not destroyed, and every `repose rm` on them then drains to no phases; what is lost is said at the client's confirmation, not here. Already retired answers `204` too, so a repeated remove is not an error. The row stays, so `GET /hosts` still lists it as `retired`; `repose host ls` and the dashboard leave a removed host out, because it is not hardware the user has. It also clears `last_error` on the account's machines that are in `error`, hold no host and failed on `capacity`: a placement that found no host of the account's own frees the machine and leaves its sentence on the row, so without this "your host mac-mini has not registered yet" outlives the host and the dashboard names hardware the user no longer has. The ops keep the history, and the next start says what is true then |
| POST | `/hosts/{id}/restart` | `{force?}`, or no body → `202 {op_id}` (added with I-1690): a `host_restart` op whose one phase is hostd's `RestartHost` (`grpc-hostd.md`): every machine on the host is parked with its memory, then the host restarts, and the machines run again at its user's next login. Only for a host whose `can_restart` is true. A `host_restart` op already pending or running for the host is answered with its `op_id`, so a second press is the same restart. Refusals: `404 not_found` for a host that is not the account's; `409 conflict` `detail.reason = "host_not_ready"` (with `detail.state`) for a host that is not `ready` or is being removed; `409 conflict` `detail.reason = "restart_unsupported"` for a host whose hostd does not name `restart`. The op ends `done` with `result {parked, not_parked: [slug], restarting: true, park_ms}` when the host restarts (with `force`, `not_parked` names the machines that start fresh), and `error` with `code` `not_parked` when a machine could not be parked and `force` was false (when nothing was parked because the Mac's screen is locked, the `message` is "This Mac's screen is locked, and a locked Mac cannot save a machine's memory. Nothing restarted; unlock it and restart again."; otherwise its `message` names them by slug, each with hostd's reason (`kept: started with nobody logged in`), its `result` has them in `not_parked` and the reasons in `not_parked_reasons`, nothing restarted and the parked machines run again |
| GET | `/hosts/:id/ops/:op_id` | an op of one of the account's hosts, in the shape of `GET /projects/:id/ops/:op_id` without the long-poll fields (`{op_id, kind, state, created_at, finished_at, error?: {code, message, detail?}, result?}`); `404 not_found` for a host or op that is not the account's (added with I-1690) |

```
Host { id, name, state, provider?, arch?, mem_bytes, vcpus, cores,
       projects, running_projects, snapshots?, last_heartbeat_at?, registered_at?,
       free_mem_bytes?, running_limit?,          -- GET, a ready host that shares (I-1654)
       can_restart?,                             -- GET, true on a host whose hostd parks before a restart (I-1690)
       restarting_since?,                        -- GET, while a restart through repose is under way (I-1690 amendment)
       room_bytes?,                              -- GET, a ready Mac without the appliance: memory less 4 GiB less its running machines' VM sizes (I-1690 amendment)
       created_at,
       join_token?, join_token_expires_at?,     -- the POST answer only
       install?: {command, argument, url} }     -- the POST answer only
```

`provider` is `mac` or `metal` on a host you own: what `POST /hosts` was
told, then what the host says it runs from its registration on (`mac` for
macOS, I-1746). `mem_bytes`, `vcpus` and `cores` are what the host had at
its hostd's last start, not at registration (I-1746). A host added under
the name of one you removed starts with none of the removed host's
figures: no `last_heartbeat_at`, `mem_bytes` 0, and `created_at` the time
of the add (I-1746).

`snapshots` (I-1542, GET only) counts the live snapshots kept on the
host's disk: a snapshot of a machine on a host of the account's own is
written there and repose keeps no copy, so removing the host deletes
them. `DELETE /hosts/{id}` marks each of them `gone_with_host` (the
host's name) in the same transaction as the retire; a host added again
under that name does not bring them back.

`state` is `hosts.state`: `registering` (the token is minted and nothing
has used it yet), `ready`, `draining`, `unreachable` (no heartbeat for 90
seconds, which for a machine at home is "switched off"), `retired`,
`lost`. `mem_bytes`, `vcpus` and `cores` are 0 and `arch`,
`last_heartbeat_at` and `registered_at` are absent until the host
registers; `arch` is the CPU architecture it reported (`x86_64`,
`aarch64`, DECISIONS I-1448), omitted when unknown and never a
`/nix/store/...` closure path. `projects` counts the account's live projects
placed on it and `running_projects` those of them in a state that holds
memory, which is what the dashboard's list shows.

`can_restart` (I-1690, GET only) is `true` on a host whose hostd names
`restart` in its features (a Mac without the appliance) and absent
otherwise: `POST /hosts/{id}/restart` takes it. `restarting_since`
(I-1690 amendment, GET only) is when a `host_restart` op of that host
ended `done` with `restarting` true, within the last 15 minutes, while
none of the host's machines has sent a sample since (10 s after it); on
each running machine there whose newest sample is older, `Project.parked`
is `{since, waits_for: "restart"}` meanwhile. A client that does not
know `"restart"` reads it as `"login"`, the older words.

`free_mem_bytes` and `running_limit` (I-1654, GET only) are present on a
`ready` host whose hostd shares it (I-1630): `free_mem_bytes` is the
memory its hostd last reported free, against which a machine starts at
1 GiB; `running_limit` is, on an `aarch64` host (the Mac appliance,
which runs its guests nested), the machines its cores run at once,
`max((vcpus - 2) / 2, 1)` (I-1640), and absent on any other host, where
the api cannot tell, and on a Mac without the appliance (its hostd names
`restart`), which sizes each start to what the running machines leave and
refuses none for cores (I-1692). The New project form shows both before Create.

`install` is the one line to run on the machine, with its argument
already in it, the argument on its own, and the address of the page that
explains it. `argument` is the join bundle (DECISIONS I-1380): one
base64url string, no padding, of `{"v": 1, "token": <join_token>, "wg":
{"private_key", "address", "edge_pubkey", "edge_endpoint"}}`, where `wg`
is the machine's place on the hub, minted by this request and absent
when the deployment has no edge recorded (`repose-admin edge init`).
`command` is the `host_install_command` setting (`repose-admin hosts
install-command`) with `%s` replaced by `argument`, and `url` is the
dashboard's `/docs/own-hardware`. `command` is `""` while no setting has
been recorded, and a client then shows `argument` and the page instead of
a line it made up itself. The setting is a setting and not an
environment variable for the reason `loki_url` is (DECISIONS I-95): it
names something outside this deployment, and moving the installer must
not be a redeploy of the api.

What the request does on the hub (I-1380): it allocates the host's guest
`/22` and WireGuard address (kept on a reissue), mints a bootstrap key
pair and stores the public half on the row, so `GET /internal/hosts`
lists the host from this moment and the edge peers it before the machine
boots. `Register` (`grpc-hostd.md`) keeps the addresses and mints a fresh
key pair as it always has, so the private key in the bundle is dead after
registration. The private key is in this answer and nowhere else: not in
a log line, not in the database.

Refusals of `POST /hosts`, beside the envelope's own:

| Code | Status | When |
|---|---|---|
| `invalid` | 400 | `detail.reason = "name"`: a `name` outside `[a-z0-9][a-z0-9-]{0,31}` |
| `conflict` | 409 | `detail.reason = "name_taken"`: this account already has a host by that name. Names are unique per account, so another account's `mac-mini` is no bar and is never named. A **removed** host's name is not taken: the row it kept for the history takes the name back, with a new token, the same id and nothing of the machine it was |
| `payment_required` | 402 | `detail.reason = "host_limit"`, `detail.limit` (3), `detail.hosts` (the account's live hosts, oldest first): since I-1814, an account with no plan has up to `billing.OwnTrialHosts` hosts before and during its Own hardware trial. The message names them and the plan: `Your trial includes 3 hosts of your own, and you have box, mac-mini and spare. Own hardware is $10 a month for any number: choose it at https://repose.run/billing.` A client tells it from the 409 below by its code; the CLI exits 7 |
| `conflict` | 409 | `detail.reason = "host_limit"`, `detail.limit`: the account already owns as many hosts as its plan allows (I-1364, I-1366). No plan sold since I-1594 has a limit the count reaches, and a client keeps the case for an api from before it. The figure is the plan's, read from `billing.Plan.Hosts`, and lives nowhere else |
| `conflict` | 409 | `detail.reason = "waiting_limit"`, `detail.limit`, `detail.hosts`: the account already has `limit` hosts that have not joined: not registered, with a token still good. `limit` is 10 (`hostmgr.MaxWaitingHosts`) for a billing-exempt account and a live plan with a price, and 1 (`hostmgr.MaxWaitingHostsUnpaid`) for an account that pays nothing: no live plan, or a plan with no price (ENG-215, I-1754). The cap guards the addresses every account shares, not money, so it holds with billing enforcement off too. `hosts`, added with I-1754, names the waiting hosts, oldest first. The message counts them and says how many must go: `mac-mini has not joined yet. Remove it before you add another`, `host-1, host-2 and host-3 have not joined yet. Remove them before you add another` (a limit of one, after a plan ended), `10 hosts have not joined yet. Finish installing one, or remove one, before you add another`. Each such host holds one of the deployment's thousand host addresses until its token expires (ENG-211, I-1598). An api from before I-1598 never answers it; one from before I-1754 sends no `hosts` and always 10 |
| `unavailable` | 503 | `detail.reason = "host_address_exhausted"`: every host address in the deployment is held (`hostmgr.ErrNoSlot`, I-1598's "Risk left open"), so no host can be added for any account until one is freed. Nothing is added. The message is `Repose has no room for another host right now. Try again later`; the api logs it at error level for the operator (`event` `host_add`, `error_code` `host_address_exhausted`). An api from before I-1754 answers `500 internal` (ENG-215). A CLI from before it prints its generic 5xx line for this 503 too, as it did for the 500 |
| `payment_required` | 402 | `detail.reason = "own_hardware_plan_required"`: the account's plan sells no host (`limit` 0); since I-1704 every plan includes hosts, so this is an account with no live plan, and since I-1814 one whose Own hardware trial has ended. The `message` names the plan, its price and its host count from the plan table (I-1364), so a caller who reads only the refusal knows what a host costs. A billing-exempt account is allowed one, as it is allowed everything else |

`DELETE /hosts/{id}` answers `404 not_found` for an id that is not one of
the account's hosts, and `409 conflict` with `detail: {reason:
"host_has_projects", projects: [slug]}` while live projects are still
placed there. A project moves host only by restore (DESIGN.md §6), so
the machines go first: destroy them, or restore them onto another host.

## Projects

| Method | Path | Body / result |
|---|---|---|
| GET | `/projects` | `[Project]` |
| POST | `/projects` | `{name, remote_url?, class, tz?, agent_default?, multiplexer?, expires_in_s?, checkout_remote?, personal_opt_out?, placement?, host?, guest_runtime?}` → `Project` (`guest_runtime`, added with I-1462, is `nix` or `erofs`: what the machine boots, for life. A request without it gets the environment's default (`settings.default_guest_runtime`, `nix` while unset). Only an account with `billing_status` `exempt` may name the other one; from any other account a value that is not the default is `403 forbidden`, `detail.reason = "guest_runtime"`, and any value but the two is `400 invalid`, `detail.reason = "guest_runtime"`. An `erofs` project is placed only on a host that runs erofs guests and has an image for its architecture, so a fleet without one answers `503 capacity` as above. `placement`, added with I-1366, is `own` or `hosted`, default `own`: `own` puts the machine on a host this account owns when it owns any and on the hosted fleet when it owns none, `hosted` asks for the fleet whatever it owns. Any other value is `400 invalid`, `detail.reason = "placement"`; `hosted` from an account whose plan sells no memory on repose's own hosts is `402 payment_required`, `detail.reason = "hosted_plan_required"`. `host`, added with I-1584, names one host this account owns, by its id or by its name, that is not `retired` or `lost`: the machine is placed there or refused as that host, never on another. A value the account has no such host under, or `host` beside `placement: "hosted"`, is `400 invalid`, `detail.reason = "host"`; absent or empty is placement as before, the account's host with the most room. Since I-1390 placement is answered inside this request, before the row is written: a project no host can take is `503 capacity` with the sentence the create op used to fail with, `detail.reason` `no_own_host` (with `detail.host`, `detail.host_state` and `detail.hosted_allowed`, whether the plan lets it ask for `hosted`, and, since I-1742, `detail.host_count`, how many hosts the account has that the sentence is about: with 1, `host_state` is the whole story; an older api sends none) when the account's own hardware is what refused, `no_capacity` or `no_cpu` for the fleet, `no_runtime_host` (with `detail.hosted_allowed`) when no host runs the machine's guest runtime or has its image for its architecture, which no stopped machine frees (I-1464), and nothing is written; the 201 carries `host_id`. An api older than I-1390 answers 201 and fails the op instead, and a client that handled that still works, since the words are the same. `multiplexer`, added with I-502, is `tmux` or `herdr`, default `tmux`; the CLI sends the value it picked, see `features/run-and-attach.md` "Choosing the multiplexer"; any other value is `400 invalid`, and `herdr` while the newest published base predates herdr is `409 conflict` `base_update_needed`, below; `personal_opt_out: true`, added with I-490, keeps the account's `machine.nix` off this machine, as `repose run --no-personal` does; otherwise the first revision carries it, and when the host has no closure of that combination the machine is created on the project layer alone and the combined revision is built and applied right after, as a `build` op queued behind the create; `agent_default` defaults to `claude`; the CLI sends `config.toml`'s `default_agent`, I-241; `start_agent: true`, added with I-1702, ends the create op with a `start_agent` phase that starts `agent_default`, which must then be one of the six agents. `agent_default: agy` for a machine that will not run `erofs` is `400 invalid`, reason `agent_not_on_base`, with `start_agent` or without (I-1762, review pass 1), and `remote_control: true` beside it turns Claude Code's Remote Control on first, as `POST /projects/:id/agents` does; `remote_control` without `start_agent`, or `start_agent` with `multiplexer: herdr`, is `400 invalid`; an agent that does not start leaves the machine made and the create `done`, with `result.agent_error` the code and sentence, and a create whose agent started has `result` `{agent, window, existed}`) (409 if `(user, remote_url)` or `(user, name)` exists). `expires_in_s` (600..86400, added with I-347) makes the project temporary: `expires_at = now() + expires_in_s`, and the api destroys it with no snapshot once that has passed (`features/stop-start-destroy.md` "Temporary machines"); outside that range, or with a `remote_url`, it is `400 invalid`. A temporary project counts toward the project cap and the plan like any other. No waitlist gate here since I-290: the billing gate runs as on start, so a user without a plan gets `402 payment_required` `detail.reason = subscription_required`, and one whose projects hold more than the plan's disk with a new volume's first gigabyte added gets `disk_limit` (I-585) `checkout_remote` (I-1918), only with `expires_in_s`, is a temporary project's checkout remote: kept for GitHub reach alone, `remote_url` stays null. |
| GET | `/projects/destroyed?before=&limit=` | `[DestroyedProject]`: the user's destroyed projects that still have a restorable snapshot, newest destroy first (I-167), `limit` (1..200, default 100) of them. `before=<project id>` (DECISIONS I-420) gives the ones destroyed before that one, ordered by `(destroyed_at, id)`; an id that is not one of the user's destroyed projects gives `[]`; a bad `limit` or `before` is `400 invalid`. Added with I-167 |
| POST | `/projects/restore` | `{slug \| project_id \| snapshot_id, name?, start?: bool=true}` → `202 {op_id, project_id, name, slug, snapshot_id, snapshot_created_at, snapshot_bytes, from_project_id}` (`snapshot_bytes`, the stored size, added with I-595). Restores as a new project called `name` (default: the source's name). `slug` means the live project with that slug if there is one, else the user's destroyed projects with it; the newest restorable snapshot among them is used unless `snapshot_id` names one. `404 not_found` when nothing can be restored (`detail.reason: "no_snapshot"` when the project exists); `409 conflict` with `detail: {reason: "name_taken", name}` when a live project holds the name, and with `detail.reason: "destroying"` when `slug` names a live project whose destroy has not taken its final snapshot yet (retry in a few seconds; I-190). The new project gets the source's class, volume size, configuration, `guest_runtime` (I-1462: the volume's layout is the runtime's) and, when no live project has it, its `remote_url` (I-167). Added with I-167 |
| GET | `/projects/:id` | `Project`, plus `op_id` when the project has an op pending or running (added with I-722; ops are serialised per project, so it is the one in flight). `repose run` follows that op instead of polling states: a `waitState` that returned on `error` used to be followed by a start, so one user action produced two ops and the create's error was never read (teksafari-org, 2026-10-13). The list route does not carry it (a query per project is an N+1), and a client that ignores it behaves as before. A project whose create the host refused for room (the create op's `error.code` `insufficient_capacity` in its `create_guest` phase) is removed when the op fails: it leaves the list, its name is free, and this route answers `404 not_found` with `detail.reason: "create_refused"` and the message `<slug> was not created: <the op's sentence>` (added with I-1648; before, the project stayed in `error`, and any other `404` is unchanged). Its ops still answer as a destroyed project's do |
| PATCH | `/projects/:id` | `{class?, hold_base_updates?, agent_default?, multiplexer?, tz?, expires_at?: null, expires_in_s?, personal_opt_out?, keep_awake?, checkout?}` (`agent_default: agy` on a project that is not `erofs` is `400 invalid`, reason `agent_not_on_base`, before any field is written, I-1762) (`checkout`, added with I-1610, is the checkout's name under `/home/dev` that the CLI found on the machine, sent by `run`, `sync`, `attach` and `code` when it differs from the project's: `""` or one folder name of letters, digits, `.`, `_` and `-`, at most 100 characters, never `.` or `..`; anything else is `400 invalid`, and nothing is written. Any state. An api older than I-1610 answers `400 invalid` to the unknown field, which the CLI ignores; `keep_awake`, added with I-820, keeps this machine out of the rest rule and takes effect at once, in both directions: the rule reads the column on its next pass, and a machine already frozen when it is turned on is woken by the request itself. Nothing is pushed to the machine, because the api, not hostd, decides what rests; the answer's `Project.keep_awake` is the new value. `multiplexer`, added with I-502, `tmux` or `herdr`, any state but `destroying`: the stored value changes at once and reaches the guest in `project_json` at its next start, never sooner (I-502); the answer's `Project.multiplexer` is the new value; `herdr` on a project whose `base_version` predates herdr is `409 conflict` `base_update_needed`, below; any other value is `400 invalid`; `personal_opt_out`, added with I-490, turns the account's `machine.nix` off or back on for this machine and queues a revision without or with it, applied as a personal change is; `expires_at: null` keeps a temporary project, `repose keep`: it is a normal one from then on; any other value is `400 invalid`, and a project already `destroying` answers `409 conflict`; added with I-347. `expires_in_s` (600..86400, added with I-612) keeps a temporary project temporary and sets `expires_at = now() + expires_in_s`, `repose keep NAME 3h`; outside that range, on a project that is not temporary, or beside `expires_at: null`, it is `400 invalid`, and a project already `destroying` answers `409 conflict`. Class change requires stopped; `tz` is an IANA zone name, `400 invalid` otherwise, and is what the guest's next start writes to `/etc/repose/env`: the CLI sends it when the laptop's zone differs from the project's, I-198. `tz` was added with I-198) |
| DELETE | `/projects/:id` | destroy (volume deleted, last snapshot kept 30 days) → `202 {op_id, state, final_snapshot}`; the destroy is finished only when that op is `done` (`GET /projects/:id` then answers `404`). The project's state is `destroying` from the moment the DELETE answers; the op stops the guest, snapshots the stopped volume (reason `stop`) and deletes it (I-165). A failed destroy leaves the project in `error` with `last_error` and records a `destroy_failed` event, which notifies. A DELETE while a destroy op is open answers with that op. A dead guestd does not fail it (I-156). A temporary project's destroy is `destroy_guest` alone: no snapshot is taken and the ones it has expire at once, so it cannot be restored (I-347). `final_snapshot` is whether this destroy will take one, which a client needs before any phase has run because it says what is kept the moment this route answers: false for a temporary project and false when the project's host is `lost` or `retired`, where every phase including the snapshot is skipped (I-924). Such a destroy sends nothing and finishes at once: the row is `destroyed`, and a snapshot that host kept on its own disk (the account's own host) is marked `gone_with_host`, while one in repose's store stays restorable (I-1548). A client that does not see the field must read it as true, which is what it was for every host that was still there; `repose rm` promised a snapshot for a machine on a Mac the user had deleted, whose snapshot count was 0 (ENG-119, I-1418). `state` was added with I-165; `final_snapshot` with I-1418; `op_id` was always there |
| POST | `/projects/:id/start` | → `{op_id, restart, create}`; `restart: true` when the project was in `error` or running with its guestd not answering, and the op stops and reboots it on its newest built revision (I-157). `restart` was added with I-157. `create: true` (added with I-406, absent before) when the project has no guest because its create failed before one was made (no host with capacity, a failed build): the op is a `create` (`build`, `create_guest`, with a build log), the project reads `creating` from the answer on, and its placement is redone if its host cannot take it; `restart` is then false. `403 forbidden` with `detail.reason: "abuse_hold"` when the api stopped the project three times within 24 hours because a cryptocurrency miner was running, until an operator runs `repose-admin abuse clear` (added with I-239); the message names the process and the terms. A restore with `start` from a held project's snapshots (`POST /projects/restore`, `.../snapshots/:sid/restore`) is refused the same way, and so is every copy of a held project whether it starts or not (`POST /projects/restore`, `.../snapshots/:sid/restore` with `as_new_project`; I-460); an in-place restore without `start` is not. A stopped project whose only open ops are personal builds (a `machine.nix` change queued them, I-490) is not refused: the builds not started yet are queued again behind the start, so the machine boots on what it has and switches in place once built; one already building is waited for. `409 conflict` with `detail.reason: "restore_unfinished"` (added with I-461) when the project's newest create or restore is a restore that failed in its build or restore phase (after the old guest was destroyed): the project has no usable volume, and another restore is the way back. A `start` op that ends `done` with the machine running but not as asked carries `result.warning: {code, message}` (I-590): its new system did not boot and it runs its previous one (`boot_failed`), or its switch to a newer revision failed (the apply's code); `message` is the sentence to show. An older api never sets it |
| POST | `/projects/:id/stop` | `{snapshot: bool=true}` → `{op_id}`; the op, once `done`, carries `result: {snapshot_id}` when the stop recorded a snapshot (the api has always set it; documented with I-570, which reads it). The project reads `stopping` once the engine picks the op up, which can be after the `202`. A stop op that fails leaves the project in `error` with `last_error` (`stopping <slug> failed: ...`) and, since I-710, records a `stop_failed` event, which notifies; the CLI waits only until the engine has claimed the op, not for it to finish. A stop's snapshot that fails after the guest is down keeps `snapshot_failed` (I-158) |
| POST | `/projects/:id/wake` | → `{was_resting, wake_ms}`: a resting machine (`resting` set) is woken now, as the gateway's first connection would wake it; any other machine answers `was_resting: false` at once and nothing reaches its host. A wake that fails is `503 unavailable` with `detail.reason: wake_failed`, as on the other user routes (I-1642). The wake of a frozen machine passes the start's memory gate: with the plan full it is `402 payment_required`, `detail.reason: plan_limit`, with the start's sentence and detail, and the machine stays frozen (I-1934; the same on the browser-view mint). The CLI sends it the moment it reads a resting machine, beside its ssh (I-1682); an api older than I-1682 answers `404` and the gateway wakes the machine as before |
| POST | `/projects/:id/agents` | `{agent?, remote_control?}` → `202 {op_id, agent}` (DECISIONS I-1702): start an agent on a running machine, in a window of its own named after it in the machine's tmux session, in its checkout (its home without one), as `repose run` starts one over SSH. `agent` is `claude`, `codex`, `opencode`, `gemini`, `agy` (I-1762) or `pi`, default the project's `agent_default`; `remote_control: true`, Claude Code's only, writes the machine's Remote Control switch on first (the one `remote_control = true` carries, I-1136). An op of kind `agent` (a wake, then `start_agent`) does it; its `result` is `{agent, window, existed}`, `existed` true when a window of that agent was already open and nothing was opened. `400 invalid` `detail.reason` `agent` or `remote_control`; `409 conflict` `detail.reason` `not_running` (with `state`) or `herdr` (a herdr machine, which this does not reach). The op fails with hostd's sentence: `no_terminal` when the machine's tmux session did not come up in 60 s, and, from a hostd before I-1702, `invalid_argument` with "the host this machine runs on has a repose from before starting agents from the dashboard; it can once that host updates" |
| GET | `/projects/:id/ops/:op_id` | `{state: pending\|running\|done\|error, error?: {code, message, detail?, fragment_line?, personal_line?}, log_url?, version, project_state, phase?}`; `message` is the sentence to show the user, `detail` the host's own wording for operators (I-159). Answers for a destroyed project's ops too. `?wait=<duration>` (`20s`, `1500ms`, or whole seconds; capped at 20 s) makes it a long-poll (I-236): the answer comes when the op's `version` differs from `?seen=<version>` (from the op as the request found it, without `seen`), when the op is `done` or `error`, when the wait runs out, or when the api begins a drain; a held (or already changed) answer carries the header `Repose-Long-Poll: 1`. Past 4 held reads per user the request is answered at once without the header, and the client pauses before its next read. `version` is opaque and changes with the op's state or phase or the project's state; `project_state` is the project's `state`; `phase` names the phase a `running` op is in (`build`, `start_guest`, `wake`, ...; `wake`, added with I-818, resumes a frozen machine before the first phase of the plan that reaches its guest, and is skipped when there is nothing to wake). `version`, `project_state`, `phase` and `wait` were added with I-236; a client that ignores them polls as before |
| GET | `/projects/:id/ops/:op_id/log` | SSE stream of `BuildLog` lines (`id:` = seq, `data:` = `{seq, line, ts}`; `ts`, when the line reached the api, since I-322, and a client must accept a line without it), then a `done` event whose data is `{state}`; `?since=<seq>` or `Last-Event-ID` resumes after a line. Browsers cannot set headers on EventSource, so this route also accepts `?access_token=<jwt>`; the token is never logged and the route is the only one that accepts it. |
| POST | `/projects/:id/resize` | `{volume_bytes}` (grow only) |
| GET | `/projects/:id/route` | `{host_id, host_name?, host_state?, guest_ip, state, host_unreachable}` (used by CLI for `status` detail; `host_name` is what it shows, I-192) |
| GET | `/projects/:id/relay` | `{on, messages_24h}`: the agent relay's machine switch (DECISIONS I-1786, column `agent_relay`, 0059, on by default) and how many messages the machine's agents sent each other in the last 24 hours, counted from its `agent_prompted` events whose summary is an agent's name (`AGENT [NAME ](aHEX)`), never the owner's says |
| PUT | `/projects/:id/relay` | `{on}` → the same shape. A running machine gets it at once, with its trigger set (`SetTriggers.agent_relay`, pushed by the process that holds the host's stream, through `repose_trigger_sets` from the http one); every start carries it in `project_json` (`agent_relay`). `400 invalid` without `on`. Both routes answer `409 conflict`, `detail.reason = no_relay`, "there is no agent relay on NAME, which runs the NixOS base", for a project whose `guest_runtime` is not `erofs`. An api before I-1786 answers 404 |
| GET | `/projects/:id/samples?window=1h\|24h\|7d` | `{window, step_s, vcpus, memory_bytes, points: [{ts, cpu, mem_used_bytes, cpu_pressure, host_cpu_wait, disk_used_bytes}], procs: [{comm, cpu_s, rss_max_bytes}]}`: the machine over the window from its minute samples while running (I-492, I-493). `window` defaults to `1h`; `step_s` is 60, 300 or 3600. `vcpus` is the cores the class sells and is fractional on `tiny` (0.5, I-1168), and on a host the account owns whose hostd names `shared` the host's vCPUs, with `memory_bytes` the host's memory (I-1632: a machine there has no size), except on a Mac without the appliance, where they are what the machine's VM got (`Project.vm`, I-1680, I-1692); `cpu` is the share of those vCPUs used, `cpu_pressure` the share of the time a task in the guest waited for a vCPU, `host_cpu_wait` the share of the time the machine waited for a host CPU (all 0 to 1). `mem_used_bytes` is memory in use as the guest sees it. `mem_used_bytes` and `cpu_pressure` are null in a bucket whose samples came from a guest older than I-493. `procs` is the eight process names with the most CPU in the window, their CPU seconds and largest RSS. Any other `window` is `invalid` |

```
Project { id, name, slug, remote_url, class, state, host_id?, host_name?, guest_ip?,
          agent_default, hold_base_updates, base_version, config_revision_id,
          volume_bytes, disk_used_bytes?, created_at, started_at?,
          root_used_bytes?, root_size_bytes?,          -- the guest's root filesystem (I-567)
          signals?: {ssh_sessions, tmux_clients, agents: [{agent, window, state, agent_id, terminal,
                     started_at?, inbox?}],        -- agent_id, terminal: I-1676; started_at, inbox: I-1784 (below)
                     guestd_ok},
          cost_today_cents, cost_month_cents,          -- 0 since I-289, kept one release
          running_seconds_today, running_seconds_month, -- what `repose status` shows (I-289)
          last_snapshot_at?, last_error?, host_unreachable, tz,
          idle?: {since, hourly_cents, memory_gb},     -- hourly_cents 0 since I-289, kept one release
          resting?: {since, tier, waits_for?},         -- resting while idle, state still running (I-818); tier paused|frozen: I-1818; waits_for: I-1682
          keep_awake,                                  -- kept out of the rest rule (I-820)
          expires_at?,                                 -- set while temporary (I-347)
          personal_opt_out,                            -- machine.nix kept off (I-490)
          multiplexer,                                 -- tmux|herdr, from the next start (I-502)
          placement,                                   -- own|hosted, where it is placed (I-1366)
          guest_runtime,                               -- nix|erofs, what the machine boots (I-1462)
          pending_base_version,                        -- erofs: the base the next start boots, else null (I-1462)
          checkout,                                    -- the checkout's name under /home/dev, "" none, null unknown (I-1610)
          sized,                                       -- false on a host the account owns: class is no size there (I-1632)
          mem_used_bytes?,                             -- running only: memory in use, newest sample (I-1632)
          not_answering?: {since},                     -- running, guestd silent ~3 minutes (I-1652)
          parked?: {since, waits_for},                 -- running, parked on a Mac until its user logs in (I-1672)
          vm?: {vcpus, mem_bytes, full_vcpus, full_mem_bytes, sized_down} }  -- running, the size its VM got (I-1680)
                                                       -- host_name: the owned host's name beside host_id,
                                                       -- absent on a host repose runs (I-1392)

DestroyedProject { id, name, slug, class, remote_url?, volume_bytes,
          destroyed_at, name_free, restorable_until?, gone_with_host?,
          sized,                                       -- false: it ran on a host the account owns that shares (I-1654)
          snapshot: {id, created_at, bytes, reason, expires_at?, gone_with_host?} }
```

`disk_used_bytes` is the thin volume's allocated blocks from the newest
sample (`lvs data_percent`), which keep a deleted file's blocks until the
guest's `fstrim` (daily, and at every stop since I-585); it is unchanged
and the CLI and dashboard no longer show it. Since I-585 the same figure,
kept on the projects row as `disk_held_bytes` and sampled for a stopped
project as for a running one, is what the plan's disk counts. `root_used_bytes` and `root_size_bytes` are the guest's
root filesystem from the same sample, statfs's blocks less those
available to `dev` and its blocks, in bytes: what the guest's writes run
out of, and what `repose status`, `repose ls` and the dashboard's Disk
card show (I-567). Both are absent when the newest sample has none (a
stopped project, a guest or hostd older than I-567, a guest that did not
answer); a client treats that as unknown.

`last_error` is the sentence the last failed op left (I-159), `null`
once an op succeeds; on a `running` project it may be the warning of the
start that left it running but not as asked (I-590): `boot_failed: its
new system did not boot, so it runs its previous one: ...`, which the
CLI and the dashboard show, or the code and sentence of a start's apply
that failed; on a `stopped` project it may instead be
`abuse_stopped: stopped: a cryptocurrency miner (<name>) was running;
mining is not allowed on repose, see the terms at <url>`, left by a stop
the api made itself (added with I-239), which the CLI and the
dashboard show; or `oom_stopped: stopped: your host <name> ran out of
memory, so repose stopped <slug> to keep the others running. ...` (worded
so since I-1650's amendment of 2026-11-26; from I-1654 to it, `..., the
machine started last, to keep the others running`; before I-1654, `and the
kernel stopped <slug> to keep the others running`),
the sentence ending with the `repose start` that brings it back, left when hostd reports a
guest on a host the account owns `stopped` with reason `oom_killed`
(added with I-1632; an `oom_stopped` event, which notifies, goes with
it); `host_unreachable` is true while the project's host
has missed heartbeats for 90 seconds; `signals.guestd_ok` is false when
the newest sample found the environment's agent not answering (I-157).
The api has returned all three since I-157/I-159; they are documented
here since I-167. `signals` is absent until the first sample.
`idle` (DECISIONS I-262) is present only on a `running` project that has
gone 24 hours with no sample showing an SSH session, a tmux client, a
working agent (an agent in `idle` or `needs_input` is not working) or
guestd not answering, counted from `started_at`, and whose newest sample
is at most 10 minutes old; `since` is when that stretch began (looking
back at most 14 days, so on a longer stretch it is 14 days ago);
`hourly_cents` is 0 since I-289 (a plan buys memory, not hours) and
`memory_gb` the class's share of it. `running_seconds_today` (the user's
local day) and `running_seconds_month` (the subscription's current period,
else the calendar month) replace the cost fields, which answer 0 for one
release. Older clients ignore them; an api without them means "not idle"
and no hours.

`sized` (DECISIONS I-1632) is false for a machine on a host its account
owns whose hostd shares it (its Hello `features` name `shared`,
grpc-hostd.md), and for one not placed yet that will go there
(`placement` `own` and the account owns such a host that is not
`retired` or `lost`). An owned host whose hostd does not name `shared`
(one from before I-1626) keeps the class arithmetic, and its machines
are `sized: true`, until its hostd is updated. Such a
machine has no size (I-1630): it may use every vCPU and all the memory of
that host, shared with the account's other machines there, and is placed
and started by the host's reported free memory alone. `class` is still
stored, returned and accepted on create and PATCH, and means nothing
there; a client shows `mem_used_bytes` instead. `mem_used_bytes` is
memory in use as the guest sees it (MemTotal less MemAvailable) from the
newest sample, present on a `running` project whose newest sample is
from this run and carries it, on any host. On a Mac without the appliance
(a project with `vm`, I-1712) it is the VM's footprint instead, never above
the VM's size, `0` only for a machine resting as a save, and absent while
hostd has sent no footprint for a running machine (I-1690 amendment). An api older than I-1632
sends neither; a client reads a missing `sized` as true. On such a host
a create's `class` changes nothing, the disk included: the project is
made `class: "large"` with a 40 GiB volume whatever was asked (I-1654;
before it, the class's volume, so `xl` got 80 GiB). A `DestroyedProject`
says `sized: false` when its snapshot is on a host the account owns that
shares (I-1654; absent from an older api, read as true).

`not_answering` (I-1652) is set on a `running` project that is not
frozen and whose host is answering, when its guestd has not answered for
three samples in a row (hostd samples each guest every minute), the
first and newest at least two minutes apart and the newest under five
minutes old; `since` is the newest sample before them that answered (the
first silent one when none since the start did; until I-1658, always the
first silent one). One `not_answering` event
(source `api`, notifying nobody) is written per such stretch, and
`POST /projects/:id/start` restarts the machine, as it does for any
running project whose guestd is not answering. An api older than I-1652
sends nothing.

`waiting_for_host` (I-1700) is set on a `creating` project with no host
whose create waits for a host of the account's own to finish installing:
`{name, provider, hosted_allowed}`, the host's name, its `provider` (`mac`
when it was added from that Mac), and, since I-1742, `hosted_allowed`,
whether the account's plan runs machines on repose's servers, so a client
can offer them instead of the wait (I-1740); an api older than I-1742
sends no `hosted_allowed`, which reads as false. The clients say `Waiting
for your Mac (NAME) to finish installing. This project starts there when
it's ready.`, or `your host NAME` for any other provider. Absent
everywhere else and from an api older than I-1700.

`parked` (I-1672) is set on a `running` project on a host an account
owns whose newest sample says the machine is parked and waits for the
Mac's user to log in (hostd's `parked_waiting_since`, sent only by hostd
on a Mac without the appliance, where Virtualization.framework restores a
save file only in the user's unlocked session, I-1662): `since` is when it
was parked, `waits_for` is `login`, or `unlock` when the Mac's user is
logged in with the screen locked (I-1682), or `restart` while a restart
through repose is under way (I-1690 amendment, see `restarting_since`). Its memory is kept and it runs again
at the login, so it is never `not_answering` though its guestd is silent,
the `not_answering` event is not raised, and `POST /projects/:id/start`
answers `409 conflict` as for any running machine, never the restart a
silent guestd gets. A sample from a fleet host never sets it. An api older
than I-1672 sends nothing, and says `not_answering` instead.

`resting.waits_for` (I-1682) is set on a machine resting as a save file
on a Mac that cannot read it now: `unlock` while the Mac's user is
logged in with the screen locked, `login` while nobody is. A wake meanwhile
is refused, and the machine wakes once the user unlocks or logs in; its
memory is kept. Absent everywhere else and from an api older than I-1682.

`vm` (I-1680) is set on a `running` project whose host sizes each start
to what its running machines leave (a Mac without the appliance, I-1666):
`vcpus` and `mem_bytes` are what its VM was booted with, `full_vcpus` and
`full_mem_bytes` what it gets with the host to itself, and `sized_down`
is true when it got less. A VM keeps its size until it stops, so a
machine sized down gets all of it at a start after the machines beside it
have stopped. Absent on every other host, on a project that is not
running, and from an api older than I-1680.

`guest_runtime` (DECISIONS I-1462) is `nix` (a NixOS machine built from
its configuration, every project before I-1462) or `erofs` (a machine
that boots the Ubuntu base image, configured with `{menu}` only). It is
fixed at create. `pending_base_version` is set only on an `erofs`
project: a newer base is published and the machine boots it at its next
start, keeping `/home/dev`, Docker's data and its services' data; it is
`null` otherwise, and once the start has booted it `base_version` names
it. A project on `hold_base_updates` never gets one. A client older than
I-1462 ignores both.

`checkout` (DECISIONS I-1610) is the name of the project's checkout under
`/home/dev`, as the CLI last found it on the machine
(`guest-conventions.md` "The checkout"): `""` when the machine has none
and work happens in the home, `null` until a CLI has said (a project made
on the dashboard, one from before I-1610, a restore as a new project).
The api never reads the machine for it. It is a laptop folder's name made
safe, and is never logged. The dashboard's Open in Claude link opens
`/home/dev/<checkout>`, and the home when it is `null` (I-1606). A client
older than I-1610 ignores it.

`resting` (DECISIONS I-818) is present only on a `running` project whose
machine rests: its vCPUs are stopped, so every process, socket and open
file survives, and the first thing that reaches it -- an SSH connection,
a port forward, a secret, an answer to a question -- wakes it. `since` is
when the current rest began. `tier` (DECISIONS I-1818) is `paused` while
its memory is resident on its host, and `frozen` once the newest sample
of this rest says its memory is saved to disk, encrypted, and its RAM
given back to the host (`meter_samples.resting_tier`): a frozen machine's
wake is a thaw, which takes longer, and the clients say `thawing` while
they wait for one. An api older than I-1818 sends no `tier`, which a
client reads as `paused`. The state stays `running`: resting is a marker,
never an eleventh state, and a resting machine bills and holds its plan
memory exactly as a running one does. There is no 24-hour gate like
`idle`'s, because a machine rests about fifteen minutes after it goes
quiet. `idle` and `resting` say different things and both may be set: a
machine nobody has used for a day is holding plan memory whether or not
it rests. Absent means "not resting", which is what an api older than
I-818 says to every client. The words for it in the CLI, the dashboard and
the docs are the tier's, `paused` or `frozen` (I-1818; every rest read
"frozen" before it, I-683); `resting` is the name on the wire, the row and
the sample.

`keep_awake` (DECISIONS I-820) is false by default and keeps a machine out
of the rest rule, for the jobs the rule gets wrong: a bot waiting on an
outbound connection it must not drop. It is set through `PATCH
/projects/:id` above.

A `DestroyedProject`'s `snapshot` is its newest restorable snapshot and
`restorable_until` that snapshot's `expires_at` (30 days after the
destroy); `name_free` says whether a restore can take the old name.
`gone_with_host` (I-1542) names the account's own host the snapshot was
kept on when that host was removed: the snapshot is deleted, the row
stays listed so the reader learns it, and `restorable_until` is null.
A restore of such a snapshot (`POST /projects/restore`, or
`/projects/:id/snapshots/:sid/restore`) is refused before anything is
written: `409 conflict`, `detail: {reason: "snapshot_gone", host}`, the
message "That snapshot was kept on your host NAME, which was removed, so
it is gone; repose had no copy". A client older than I-1542 ignores the
field.

`slug` is `name` lowercased, `[a-z0-9-]`, unique per user; it is the first
half of the SSH login name and the tmux session name.

`multiplexer` (DECISIONS I-502) is what runs the machine's terminals
from its next start: `tmux` or `herdr`. It is the stored setting; what a
running machine runs can differ until it stops, and the CLI asks the
guest for that. `signals.agents` lists both multiplexers' agents, keyed
by `window` (a tmux window name or a herdr agent key); `signals.tmux_clients`
counts tmux clients only and is 0 on herdr, whose clients are in
`ssh_sessions`. Old shape, one release: a client that sends no
`multiplexer` gets `tmux` on POST and no change on PATCH, and a client
that ignores the field in `Project` sees what it saw before. The api
writes `multiplexer` into `project_json` on every create, start and
restore (`grpc-hostd.md`, I-26).

`signals.agents[].agent_id` and `terminal` (DECISIONS I-1676): an agent
outside any terminal repose can see (Claude Desktop's session) has
`window` and `terminal` empty and `agent_id` an opaque id (`a` and 16
hex digits) that stays the same while the agent runs and is never a
process number; a tmux agent has `terminal` `tmux:<window>`, a herdr one
`herdr:<key>`. A machine on a base older than I-1676 sends neither, and
the api fills both with `tmux:<window>` for one release, so a client can
key every agent by `agent_id`.

`signals.agents[].started_at` and `inbox` (DECISIONS I-1784), on an agent
with no terminal only: `started_at` is when its process started (RFC
3339, from the machine's clock, never later than its host's), absent from
a machine older than I-1784; `inbox` is whether the machine holds that
session's Claude Code inbox socket, so `POST /projects/:id/say` can post
to it (I-1766), and false for any other agent with no terminal and from a
machine older than I-1784. A client names two agents with no terminal and
one `agent` apart by `started_at`, and does not offer a message to one
whose `inbox` is false. A client that ignores both sees what it saw before.

`placement` (DECISIONS I-1366) is where the machine goes when it is
placed: `own`, the default, is a host this account owns when it owns any
and the hosted fleet when it owns none; `hosted` is the fleet whatever it
owns. A project is pinned to its host for life (DESIGN.md §3), so the
field is read at the create and at a re-placement (`POST
/projects/:id/start` with `create: true`, I-406) and never after, which is
why `PATCH /projects/:id` does not take it: nothing would honour it. An
account whose plan sells no memory on repose's own hosts never lands
there, whatever the field says (I-1366): a re-placement of such a project
goes to its owner's hardware. A create for `own` while the account's own
host cannot take the machine is refused at the request with `503
capacity` and a message that names the host and its state, rather than
quietly using the fleet, and nothing is written (I-1390; before it the
create op failed and left the row in `error`). An api older than I-1366
has no field and places as it always did.

Since I-1700 a create for `own` that no host of the account's can take
now, while one of them (the pinned one, with `host`) is still
installing (`registering`, never registered, its join token still
good), is not refused: it answers `201` with the project `creating`,
`host_id` null and `waiting_for_host` set, and the create op waits for
that host and is placed on it alone once it registers. The wait ends
when the host is removed (`DELETE /hosts/{id}`) or its join token
expires before it joined: the op fails with `capacity` and `your host
NAME was removed before it finished installing` or `your host NAME did
not finish installing within 24 hours of `repose host add``, the
project is destroyed as a create the host refused is (I-1648), and
`GET /projects/:id` answers `404 not_found` `NAME was not created: WHY`
with `detail.reason = "create_refused"`. `DELETE /projects/:id` while it
waits ends the create (its op `error`, code `cancelled`) and is accepted
instead of `409 conflict`. A host that has not registered and can no
longer join is refused as before, since I-1722 with `your host NAME never finished installing, and its join token has expired; ...` (`never finished installing` in the several-host list) in place of `has not registered yet`, which promised a join that cannot come. An api older than I-1700 refuses every
such create with `503 capacity` `your host NAME has not registered yet`.

`host` (DECISIONS I-1584) pins the create to one host the account owns,
by id or by name: the scheduler considers that host alone, and when it
cannot take the machine (`registering`, `unreachable`, `draining`, or
`ready` without the memory or disk; since I-1630 the memory of a host the
account owns whose hostd names `shared` is the free memory it reports, at
least `scheduler.OwnedStartFreeBytes`, 1 GiB, whatever the class) the answer is `503 capacity`
with `detail.reason = "no_own_host"`, `detail.host` and
`detail.host_state` naming that host and a message about it alone. It is
read at the create only: a re-placement (`create: true` on start) picks
among the account's hosts as `own` does. `placement: "own"` without
`host` is unchanged and stays accepted, so a client older than I-1584
gets the scheduler's pick. An api older than I-1584 refuses the field as
an unknown one (`400 invalid`, malformed body), so a client sends it only
when the user named a host.

**The base gate.** `409 conflict` with `detail: {reason:
"base_update_needed", base_version, needs}` answers a POST or PATCH
asking for `herdr` when the base the machine would run is older than the
first base with herdr: for a PATCH the project's `base_version` (null
counts as older), for a POST the newest published base, and for a
restore as a new project the base the copy keeps, which is the source's
`base_version` (the newest published base when that is null; I-549).
"Older" compares `base_versions.released_at`; a version with no row
counts as older. The first
base with herdr is `herdrMinBase` in `internal/api/http/multiplexer.go`;
while it is empty, or names no row of `base_versions`, every request for
`herdr` is refused this way with `needs: ""`. `message` is `<slug> runs
base <base_version>; herdr needs <needs> or newer.`, `<slug> has no base
yet; herdr needs <needs> or newer.` when `base_version` is null, or
`herdr is not available yet.` when `needs` is empty. A request for `tmux` is never
gated. A restore as a new project copies the source's `multiplexer`,
and falls back to `tmux` when the gate would refuse; an in-place restore
keeps the project's.

## Config

| Method | Path | Body / result |
|---|---|---|
| GET | `/projects/:id/config` | `{revision_id, fragment, menu?: MenuSelection, base_version, applied_at?, personal, personal_revision_id, personal_opt_out}`; `personal` is the `machine.nix` text the active revision carries (`""` for none) and `personal_revision_id` the account revision it came from (added with I-490) |
| PUT | `/projects/:id/config` | `{fragment}` or `{menu: MenuSelection}` (the api renders menu → fragment) → `{revision_id, op_id}`; build starts immediately; apply happens when the build succeeds. On an `erofs` project (I-1462) only `{menu}` is taken: nothing is built, a running machine applies the menu in place (the op's log carries the install lines, its error code `menu_failed` when an item did not install), a stopped one at its next start, and the revision carries no `machine.nix`. `{fragment}` there is `409 nix_config_retired` with the message "This machine runs the Ubuntu base; custom Nix files are not used. Install packages on the machine with apt-get." (until I-1698 it ended "and `repose config add <item>` installs packages and services.") and `detail.reason = "nix_config_retired"`. Since I-1698 no client of this release sends `{menu}` to an erofs project (the CLI refuses `config add` there, the dashboard has no menu); it is still taken for one release, from an older CLI or dashboard and for `repose config remove` of an earlier entry, and goes in the next. The revision carries the account's current `machine.nix` unless the project opted out (I-490). Open personal builds (queued by a `machine.nix` save) do not refuse it with `conflict`: one not started yet is superseded (its revision becomes `failed` with `superseded by revision <id>`), one already building is queued behind. A project that is `creating`, `building`, `stopping` (since I-710), `destroying` or `destroyed` answers `409 conflict` "<slug> is <state>". While the project has another op pending or running (a second tab's change, a start), the PUT is `409 conflict` "a build is in progress", except that open `machine.nix` builds are superseded or queued as above. `base_revision_id` (optional, I-1528) is the `revision_id` the client's last `GET /config` returned: when it is present and is not the project's current revision, the PUT is `409 menu_stale` with the message "The configuration changed since you loaded it; reload it and make your change again." and `detail: {reason: "menu_stale", current_revision_id}`, and nothing is written, so a stale tab cannot drop what another tab installed. Absent, the PUT is taken as before; the old shape is accepted for one release |
| GET | `/projects/:id/config/revisions` | list, newest first, with `{revision_id, created_at, status: building\|applied\|failed, error?, fragment_line?, personal, personal_opt_out, personal_revision_id?, personal_line?}`; `personal` (bool) says the revision carries `machine.nix`, `personal_line` is an error's line in it (added with I-490) |
| POST | `/projects/:id/config/revisions/:rev/apply` | re-apply an older successful revision |
| GET | `/catalog` | menu catalog: `[{id, label, group, kind, description, options?: [{id, type, values, default}]}]` (packages and services the dashboard menu offered; `kind` is `service|package|agent|runtime`, `options` are enums the menu showed as selects; from `internal/menu`, DECISIONS I-44). Deprecated by I-1698: the dashboard no longer reads it and the CLI reads it only for `config add` on a Nix project; it answers for one release, for older clients, and goes in the next |

A `MenuSelection` is an array whose items are either a catalog entry
`{id, options?: {name: value}}` or any nixpkgs package by attribute path
`{package: "python312Packages.black"}` (DECISIONS I-220); an item carries
one of `id` and `package`, never both, and a `package` item has no
`options`. A `package` matches
`^[A-Za-z_][A-Za-z0-9_+-]*(\.[A-Za-z_][A-Za-z0-9_+-]*)*$`, at most 200
characters, is not a catalog id (the catalog id means the catalog entry),
and appears once; anything else is `invalid` naming it. The array may be
empty (every item removed; the project stays menu-managed). GET returns the
selection as it was PUT. The api renders catalog entries in catalog order,
then the packages by name, into the generated fragment; a package nixpkgs
does not have fails the build with `eval_failed`
`nixpkgs has no package "<name>"; search https://search.nixos.org/packages`
(nix-build-contract.md "What the user reads"). On an `erofs` project
(DECISIONS I-1462, I-1486) a `package` is an apt package name instead,
`[a-z0-9][a-z0-9+.-]{0,127}`, which guestd's `ApplyMenu` installs; any
other is `400 invalid` with `"<name>" is not an apt package name (lower
case letters, digits, + - and dots, at most 128 characters)`, and a
package the archive does not have fails the apply with `menu_failed`. The older shape, `[{id,
options?}]` only, is the same array without `package` items and stays valid.

## Certificates

| Method | Path | Body / result |
|---|---|---|
| POST | `/certs` | `{public_key (OpenSSH format), project_ids: [..]}` → `{certificate (OpenSSH cert), expires_at, gateway: {host, port, host_ca_pub}}`; one cert may carry several principals. `gateway.host` and `port` are the gateway the CLI writes into `~/.ssh/repose/hosts` and `known_hosts` (ssh-gateway.md "CLI side") |
| POST | `/certs/revoke` | `{serial}` or `{all: true}` → `{revoked}`, how many certificates were revoked. The connections they opened close within 30 seconds |

## Secrets

| Method | Path | Body / result |
|---|---|---|
| GET | `/projects/:id/secrets` | `[{name, created_at, updated_at}]` (never values) |
| PUT | `/projects/:id/secrets/:name` | `{value}` (base64, max 64 KB) → pushed to a running guest via `UpdateSecrets` |
| DELETE | `/projects/:id/secrets/:name` | |
| GET | `/me/secrets` | `[{name, created_at, updated_at}]` (never values): the account's secrets (I-697) |
| PUT | `/me/secrets/:name` | `{value}` (base64, max 64 KB) → `{name, pushed, overridden_by: [slug]}`. Sets an account secret, which every project of the account gets with its own set; a project secret of the same name wins, and `overridden_by` names the live projects that have one. `pushed` is how many running machines were sent `UpdateSecrets` (each running project without a secret of its own by that name). Added with I-697 |
| DELETE | `/me/secrets/:name` | `204`; `404 not_found` when the account has none by that name. The running machines it reached are sent `UpdateSecrets`. Added with I-697 |

Names: `[A-Z][A-Z0-9_]{0,63}`. The names `ssh_host_ed25519_key`,
`ssh_host_ed25519_key-cert.pub` and `user_ca.pub` are reserved for the guest's
sshd material (delivered by hostd into the same tmpfs from the explicit
`CreateGuest` fields, see I-3 and I-10) and are rejected with `invalid`.
PUT also rejects `BASH_ENV`, `ENV` and `REPOSE_ENV_GEN` with `invalid`: the
guest uses them to keep each command's secrets current (I-475). A secret by
one of those names stored before is still listed and deletable.
Account secrets take the same names under the same rules. A machine's set
is its project's secrets plus the account's secrets the project has none
of its own for; `GET /projects/:id/secrets` lists the project's alone.

## Connectors (DECISIONS I-1834..I-1862)

A connector is one provider account connected once for the account and
used by a project's machine under a grant. Each one is an MCP server in
every agent of every project that may use it. The api never returns a
token: a pasted token is sealed to the connector proxy at once and only
the sealed form is stored (I-1842).

`Connector = {id, name, kind: coolify|grafana|aws|github|cloudflare|azure|gcp,
title, method: relay|mint|federate, inputs: {name: value} (non-secret),
has_token, status: ok|expiring|broken, status_reason?: auth_failed|check_failed|setup|signin_needed (GitHub: sign in again, I-1874; `owner_left` and `needs_members` retired),
status_at, checked_at?, env_default, projects: [project id] (empty: every
project), standing: [{project_id, scope, max_duration_s, paused?}], scopes: [{name,
description, ready, sub?}], upstream_mcp?, tools: [name], live_grants,
created_at, mcp_off?, has_env, next?, repositories?: [{name, push}]}`.
`has_env` says the kind sets environment variables, so `env_default`
means something. `next` is, for a connector that is not working, the
one thing to do next in a sentence naming where. `repositories` are a
GitHub connector's repositories (`push` false: read only). A standing
grant is `paused` while its project is off the connector's list; a
destroyed project's is left out, and the next save drops it (I-1884).
Input problems name the input's key (`(region)`), and a key the kind
does not take is `400 invalid` naming the keys it does take. Coolify's
one scope is `full`. `mcp_off` is a connector whose provider answered
its REST check but not its MCP server (a Coolify with MCP off): it works
through the relay, with no MCP entry on machines, until a check finds the
MCP server. `sub` is a federated scope's subject, which the provider's
trust names (I-1854).

`Grant = {id, connector, connector_id, kind, project_id, project, guest_id, scope,
state: live|pending|ended, starts_at, expires_at, ended_at?, end_reason?:
expired|revoked|stopped|destroyed|restored|disconnected|replaced,
granted_via: dashboard|link|cli|standing|automatic}` (`automatic`, I-1908: App mode's grant of the machine's own repository). `pending` is a grant whose
credential the connector proxy has not made yet; the api retries every
minute. `project` is the project's name, kept after the project is
destroyed (I-1884).

| Method | Path | Body / result |
|---|---|---|
| GET | `/connectors/kinds` | `{kinds: [{kind, title, method, has_token, inputs: [{name, label, required, kind: url\|arn\|id\|text, scope?, default?}], scopes: [{name, description}], warning?, steps: [string]}]}`: the connect forms |
| GET | `/me/connectors` | `[Connector]`, oldest first |
| POST | `/me/connectors` | `{kind, name?, inputs, token?}` → `201 Connector`. `name` defaults to the kind and matches `^[a-z][a-z0-9-]{1,31}$`; a repose-mcp word or a platform server name (`playwright`, `chrome-devtools`, `repose-agents`) is `400 connector_name_reserved`; a name the account uses is `409 connector_exists` with `detail.suggest` (`<kind>-2`). A `url` input is https, a public address and not a repose domain (`400 invalid`, `detail.input`). The token is sealed and checked through the connector proxy before anything is stored; a refusal is `422 connector_check_failed` with `detail.reason` (`upstream_auth_failed`, `upstream_unreachable`, `upstream_error`) and `detail.status`, and nothing is kept. A federated connector (AWS) may be connected with no role ARN and is kept when its check fails, with `status: broken`, `status_reason: setup`: its roles trust its id, which exists only once it is saved. A connector in `setup` stays there through failed checks and the owner gets no broken notice for it; once a check passes, a later failure is `check_failed` (or `auth_failed`) and notifies once. `503 unavailable` when the connector proxy does not answer |
| GET | `/me/connectors/:name` | `Connector` |
| PATCH | `/me/connectors/:name` | `{name?, env_default?, inputs?, token?}` → `Connector`. A new token or new inputs are checked before they are stored (`422 connector_check_failed`, the old ones kept), except a federated connector's new inputs, which are kept, not working yet (`status_reason` `setup` or `check_failed`), since a new role is often refused for a few seconds; a new token re-derives every live grant's credential and pushes it. A new `url` needs the token again. `env_default: true` takes it from the kind's other connector; `false` hands it to the kind's oldest other connector, if there is one |
| DELETE | `/me/connectors/:name` | `204`. Every grant ends (`disconnected`), every open grant question for it closes (`no_connector`), and each minted token is revoked at the provider. When a minted token could not be revoked (the provider refused, as after its parent token was deleted there, or did not answer), the grants stay ended, the connector stays, and the answer is `409 connector_tokens_live` with `detail.tokens` naming them: replace the token and send it again, or send `?anyway=1`, which disconnects and leaves those tokens for the owner to delete at the provider |
| POST | `/me/connectors/:name/check` | `Connector`, the check run again: `ok` clears `broken`; a failure is `422 connector_check_failed` and the connector is `broken` |
| PUT | `/me/connectors/:name/projects` | `{projects: [project id]}` → `Connector`. Empty: every project may use it. A live grant of a project left off ends, its open grant questions close (`no_connector`), and its standing grant is kept, `paused`, until it is listed again |
| PUT | `/me/connectors/:name/standing` | `{standing: [{project_id, scope, max_duration_s}]}` → `Connector`. A GitHub connector's non-empty list outside the account's `app` mode is `409 github_mode_off` (I-1872). Live while the project's machine runs, without asking: issued at every start, and issued again by the minute tick 15 minutes before it ends (the old one ends `replaced`); `max_duration_s` 60 to 86400 (default 28800) is each one's length. A login's route only |
| GET | `/me/connectors/:name/grants` | `[Grant]`: live ones first, then the last 50 ended |
| GET | `/me/connectors/:name/setup` | federated only: `{issuer, audience, scopes: [{name, sub, role_name?, policy?, client_id?, credential?, principal?}], template?, console_url?, commands?, commands_title?}`; for AWS, a CloudFormation template that makes the identity provider and one role per scope, each trusting only its own scope's `sub`; for Azure, each scope's identity (`client_id`) and its federated credential as `az` takes it (`credential`, JSON: name, issuer, subject = the scope's `sub`, audiences `api://AzureADTokenExchange`), with the `az` commands in `commands`; for GCP, each scope's `principal://` and the `gcloud` commands. Slice D's fields are new and optional |
| GET | `/connectors/github/install-url?state=` | `{url}`: repose's GitHub App's install URL carrying `state` (at most 128 characters, no spaces, `&` or `#`). `503 unavailable` when the App is not set up. A login's route only |
| POST | `/connectors/github/setup` | `{installation_id, code?, name?}` → `Connector`: what GitHub sent back after an install or a change of repositories (I-1856, I-1874). With `code`, the api exchanges it for the installing GitHub user's token and refresh token (the App's expiring user tokens; no refresh token is `503 unavailable`); that user must see the installation, else `403 forbidden`. Owning it is not needed: every token acts as that user. The api reads the installation's repositories that user reaches, with push or not, keeps them and the sealed token pair, connects the installation for this account or refreshes this account's connector of it, and sets the account's GitHub mode to `app` (I-1872). Many accounts may connect one installation, once each. Without `code`, only an installation this account has connected is refreshed, its repositories read again with the stored sign-in (`400 invalid` otherwise); a connector broken `signin_needed` is returned as it is. `POST /me/connectors` refuses `github` (`400 invalid`), and a PATCH of a GitHub connector's `inputs` is refused: only GitHub's install sets them. A login's route only |
| GET | `/projects/:id/connectors` | `[{name, kind, title, state: ok\|broken\|not_on_this_host, grant: none\|pending\|live, scope?, expires_at?, scopes: [ready scope], status_reason?, method}]`: every connector the project may use and what its machine has of it now. `not_on_this_host` is a relayed connector on a host without the connector forward (an owned Mac today, I-1844) |
| GET | `/projects/:id/connector-grants` | `[Grant]` |
| POST | `/projects/:id/connector-grants` | `{connector, scope?, duration_s?, via?: cli\|dashboard}` (`scope` a preset, or for a kind with products a narrow scope, I-1912: comma-joined `product:access[:resource]` parts, stored in canonical order) → `201 Grant`: the owner grants unasked. `scope` defaults to the first ready one, `duration_s` to 14400 (60 to 86400). A live grant of the same connector on the machine ends first. `409 not_running` (the machine is not running), `409 connector_broken`, `409 github_mode_off` (a GitHub connector outside the account's `app` mode, I-1872), `403 connector_not_allowed` (the project is off the connector's list) |
| DELETE | `/projects/:id/connector-grants/:grant_id` | `204`; the grant ends (`revoked`), its sealed token stops working within 5 s and minted tokens are revoked at the provider |

Every connector route answers `403 connectors_not_enabled` for an account
the per-account gate keeps them off for (I-1862). Reads take an API token
with `read`; no token opens a write, since a token that could connect or
grant would let an agent approve itself (I-1852). Grants end at `repose
stop`, a destroy and a restore (I-1852).

**The issuer** (I-1854), on the api's public listener at the issuer's root,
`https://id.repose.run`: `GET /.well-known/openid-configuration` and `GET
/jwks.json` (RS256 keys; a new key is published a day before it signs).
Tokens carry `iss`, `sub = repose:connector:<id>:scope:<scope>`, `aud`,
`iat`, `nbf`, `exp` (the earlier of `iat + 1 h` and the grant's end),
`repose_project`, `repose_guest`. A revoke removes the token file at
once, but a token already read stays valid at the provider until its
`exp`, at most an hour.

**The connector proxy's routes** are on their own listener
(`API_CONNECTOR_PROXY_LISTEN`), behind the proxy's client certificate
(CN `connector-proxy`): `GET /internal/connector-proxy/state`, `GET` and
`POST /internal/connector-proxy/keys`, `POST /internal/connector-proxy/events`.
The shapes are in `connector-proxy.md`.

## Webhook routes (DECISIONS I-1110)

A public URL into the project's machine, set by the CLI and the
dashboard. `docs/features/webhooks.md` is the behaviour.

| Method | Path | Body / result |
|---|---|---|
| GET | `/projects/:id/webhooks` | `[{route_id, name, port, path, allow_start, url, created_at, updated_at, last_delivery?}]`. `url` carries the token: the caller owns the project, and a list without it would make `webhooks url` a round trip per row |
| POST | `/projects/:id/webhooks` | `{name, target}` or `{name, port, path}`, with `allow_start?`. Creates (201) or, on a name that exists, changes the target and `allow_start` and keeps the token (200). `target` is `PORT` or `PORT/PATH`. `name` matches `[a-z0-9][a-z0-9-]{0,31}`; a bad name or target, or a 21st route, is `400 invalid` |
| GET | `/projects/:id/webhooks/:name` | The route, with `deliveries`: the newest 20 |
| POST | `/projects/:id/webhooks/:name/rotate` | A new token at once; the old hash becomes a tombstone for 30 days. Returns the route with the new `url` |
| DELETE | `/projects/:id/webhooks/:name` | 204; the token becomes a tombstone for 30 days. `404 not_found` for a name the project does not have |

A destroy removes the project's routes and tombstones each token, in the
destroy's own transaction, so `repose restore` does not bring a URL back
(I-1114).

The token is minted by the api and stored twice: `sha256(token)` for the
edge's lookup, and the token as ciphertext under the account's data key
with the same envelope as a named secret, so it can be printed again.

## The machine's browser view (DECISIONS I-1216)

The dashboard's view of the machine browser the agents drive. Two routes,
and both are new with I-1216, so there is no older shape to keep
accepting. `docs/features/browser.md` is the behaviour.

| Method | Path | Body / result |
|---|---|---|
| POST | `/projects/:id/browser/view` | `{}` (no body) → `{expires_at, stream_path, resting}`. Mints a ticket for one connect and sets it as a cookie: `repose_view=<43 characters of base64url>; HttpOnly; Secure; SameSite=Strict; Path=/v1/browser/stream; Max-Age=900`. **The body carries no ticket and no password**: the ticket is in the cookie so no script, extension or devtools export can read it, and the guest's VNC password never leaves the edge. `resting: true` means the machine's vCPUs are stopped and this mint did not wake it, because one was woken for it inside the last 10 minutes; the page shows the desktop-off state instead of billing a resume. 10 mints per user per hour |
| GET | `/browser/stream` | A WebSocket (RFC 6455, version 13, no extensions, no subprotocol) carrying the already-authenticated RFB stream, binary frames in both directions, 1 MiB per message. The ticket comes from the cookie; **the route carries no project id** -- the ticket names the project, and the handler resolves nothing a caller chose |

The stream closes when the machine's desktop does, after 120 s with no
frame in either direction, after 4 h, or when the ticket has carried
2 GiB. The close frame says which: status 1000 and a reason from the
closed set `closed`, `idle`, `cap`, `budget`, `too_large`, `error`. A page
that reconnects does so on `closed` or on a transport error and never
after `idle`, `cap` or `budget`, because a reconnect mints again and a
mint is where a wake can happen. The page mints again on every connect and reconnect, so expiry is
this credential's revocation: nothing has to be revoked by hand when a
machine stops, and a ticket cannot outlive its 15 minutes. The view's
bytes do not count against the project's egress allowance (they never
cross a guest's uplink, so nothing could meter them), and an open view
holds the machine awake at the running rate.

Refusals, beside the usual envelope codes:

| Code | Status | When |
|---|---|---|
| `view_expired` | 401 | No cookie, or a ticket that has expired, was never minted, or whose project or account has changed under it. The page mints another |
| `view_busy` | 409 | That project already has a view open. Xvnc is `-AlwaysShared`, so a second viewer would work and double the frame cost for nothing |
| `view_budget` | 409 | The ticket has carried its 2 GiB. The page mints another |
| `view_capacity` | 503 | This api or the edge's relay is at its concurrent-view cap |
| `unavailable` | 503 | No view relay is configured on this api, or the edge did not answer |
| `unavailable` | 503 | `detail.reason = wake_failed`: the machine is paused or frozen and this mint's wake did not reach it (`SLUG did not wake: its host is not connected`; `SLUG is frozen and cannot be woken now` before I-1820). The message says why in words: its host is not connected, the host refused (with the host's reason), or no answer within 30 s. The machine is left as it was; before I-1642 this was `500 internal` |
| `conflict` | 409 | The machine is not running (`detail.state`), has no address, or its desktop did not answer (`detail.reason` is the relay's code) |
| `rate_limited` | 429 | The 11th mint in an hour, or too many connects from one source prefix at once |
| `forbidden` | 403 | An `Origin` that is not the dashboard's, or a source prefix refused for 10 minutes after 20 refused tickets |

The mint's answer is the one place the api sets a cookie, and that is why
`Access-Control-Allow-Origin` can name an origin instead of answering `*`
(I-79): a browser drops a `Set-Cookie` from a cross-origin fetch that was
not credentialed, and refuses a credentialed answer that says `*`. The
rule is read off the request's `Origin` and not off the route, so every
route answers the dashboard's own origin by name with
`Access-Control-Allow-Credentials: true`, and every other origin gets the
wildcard as before. The origins echoed are `DASHBOARD_URL`'s own and that
name's `www.` twin (`https://repose.run` and `https://www.repose.run`),
because both serve the dashboard and a credentialed mint answered `*` is
blocked by the browser, which the page can only read as the api being
unreachable (I-1812). The same two are the stream's allowed `Origin`s.
An origin on another site, such as the old domain I-1156 moved from, is not
echoed: the view cookie is `SameSite=Strict` and never reaches the stream
from there, so that name redirects to `DASHBOARD_URL` instead (I-1156).

## Triggers (DECISIONS I-1248..I-1262)

A trigger binds a webhook route or a schedule to an agent session on the
project's machine. `docs/features/triggers.md` is the behaviour.

`Trigger = {trigger_id, name, kind: route|schedule, route?: {name, url},
spec?, zone?, next_at?, prompt_path, workdir, agent?, timeout_s,
concurrency, gate?, dedupe?, notify: failed|never, enabled, allow_start,
stop_after, catch_up, created_at, updated_at, last_run?: TriggerRun}`.
`url` carries the token, as a route's does: the caller owns the project.
`prompt_path` is a path in the machine; **no answer ever carries the
prompt's text and no row ever stores it** (I-1248), and nor is a payload.
A prompt typed in a browser is sent on `prompt` and passes through: the
api holds it for one request and the hand-off that follows it, writes it
into the machine, and forgets it (I-1266).

`TriggerRun = {run_id, trigger_id?, trigger, source: route|clock|hand,
state: queued|working|done|failed|timeout|skipped, reason?, summary?,
link?: {url, label?}, window?, dedupe_key?, duplicate_of?: run_id,
replay_of?: run_id, payload_bytes, payload_kept, skips?, started_machine,
started_at?, finished_at?, created_at}`. `duplicate_of` is on a
`skipped`/`duplicate` row: the run that first let the event's dedupe key
in, so a surface can say "same event as run X" and offer to run X's event
again; on the hour's coalesced row of duplicates it is the latest one,
and it is absent on a duplicate a guest from before I-1898 reported.
`replay_of` is on a run a fire started with `payload_run`: the run whose
event it replays. Running an event again is a fire with
`payload_run = duplicate_of`, and a hand fire is never a duplicate. Both
are optional: a reader written before them reads the row as before
(I-1898).
`reason` is the bounded enum of `features/triggers.md` §4.1, except
`gated`, which carries a gate's own last line of stderr; that and
`summary` (1 KB) are tenant content, shown to the owner and never
logged. `payload_kept` is `payload_bytes > 0`, which is what
`fire --run` can replay: a payload lives as long as its run row.
`skips` is present and above 1 on a row that stands for several
refusals: an edge-side refusal coalesces into one row per trigger,
reason and hour (I-1254), so a machine stopped for a week cannot evict
the runs that ran. `trigger_id` is absent once the trigger is removed,
and `trigger` is the name it had. The hand-off states `pending` and
`sending` are answered as `queued`, as a `say`'s are.

| Method | Path | Body / result |
|---|---|---|
| GET | `/projects/:id/triggers` | `[Trigger]`, by name |
| POST | `/projects/:id/triggers` | `{name, kind?, route?, spec?, zone?, prompt?, prompt_path?, workdir?, agent?, timeout_s?, concurrency?, gate?, dedupe?, notify?, enabled?, allow_start?, stop_after?, catch_up?}`. Creates (201) or, on a name that exists, changes the fields sent and keeps the rest and the route's token (200). `kind` absent with no `route` or `spec` leaves the door as it is, which is how `repose triggers resume`, `pause` and a flag-only `add` reach it; on a name the project does not have that is `404 not_found`. Setting `enabled` true, or changing `spec` or `zone`, re-arms the clock from now and re-anchors (I-1252): a trigger that was paused for a week must not fire the moment it comes back. A bad name, spec, zone, dedupe key, workdir or agent, a `dedupe` on a schedule, or a 21st trigger, is `400 invalid` with `detail.reason`; `prompt_at` for the `@`-prompt that `pi` refuses (I-780); a trigger on a temporary machine is `409 conflict`, `detail.reason = temporary_machine` (I-347). A new trigger on a project whose multiplexer is `herdr` is `400 invalid`: a run is an agent in its own tmux window, and such a machine has no tmux session (I-501). A trigger that predates the switch can still be changed, paused and removed. `prompt` is the prompt's TEXT, which the dashboard has no SSH to write with (I-1266): the api writes it into the machine at `prompt_path` under `workdir` and stores none of it, so the row still holds a path. It needs a machine to write into, so a project that is not `running` answers `409 conflict`, `detail.reason = machine_not_running`, in the words `repose triggers add -p` refuses the same thing with, while `prompt_path` alone is still accepted there; over 64 KB is `400 invalid`, `detail.reason = prompt_too_large`. A client that sends neither is the shape before I-1266 and is unchanged |
| GET | `/projects/:id/triggers/:name` | The trigger, with `runs`: the newest 20 |
| DELETE | `/projects/:id/triggers/:name` | 204. A route the trigger made goes with it unless another trigger uses it or the user made it first; the token is tombstoned as I-1114 tombstones every route. `404 not_found` for a name the project does not have |
| POST | `/projects/:id/triggers/:name/fire` | `{payload_run?: run_id, dry_run?: bool, payload_path?}` → `TriggerRun` in `queued`, `source: hand`. The row is the hand-off and carries all three, because only the grpc process can send the `RunTrigger` and anything held in the asking process's memory would be lost between them (I-1162). `payload_path` is the file `repose triggers fire --payload FILE` wrote over SSH and must be `~/.repose/triggers/<name>/fire-payload`, else `400 invalid`; the bytes never come through the api. `payload_run` naming a run whose payload is gone is `400 invalid`, `detail.reason = payload_gone`. A fire runs a paused trigger (`enabled` false): a pause shuts the doors, and a fire is the owner asking |
| GET | `/trigger-runs?limit=` | `[TriggerRun]` across the user's projects, newest first, `limit` 1..200 (default 20), each row with `project` (the slug). "What did my agents do last night" is the question the layer exists for, and a per-project listing cannot answer it; `repose triggers runs --all` and the dashboard read this, as they read the cross-project listings of questions and snapshots |
| GET | `/projects/:id/trigger-runs?trigger=&limit=` | `[TriggerRun]`, newest first, `limit` 1..200 (default 20). 20 runs are kept per trigger (I-1262) |
| GET | `/projects/:id/trigger-runs/:run_id?wait=20s` | The run. With `wait`, the long poll of the "Projects" section: it answers when the run reaches a terminal state or the wait runs out, and `Repose-Long-Poll: 1` marks a held read |

The clock runs in the `API_MODE=grpc` process alone, once a minute,
under `db.LockTriggers`, and claims a due trigger by writing its next
fire in the claiming statement, so a fire happens once across replicas
and once across a restart (I-1252).

## Snapshots

| Method | Path | Body / result |
|---|---|---|
| GET | `/snapshots?limit=&before=` | `[{id, project_id, project, project_destroyed, created_at, bytes, reason, expires_at, gone_with_host}]` (`gone_with_host`, I-1542, null unless the snapshot went with a removed host of the account's own) across the user's projects, newest `taken_at` first, at most 200 (default 100); `before` is a snapshot id and pages by keyset on `(taken_at, id)`. Destroyed projects' snapshots are included, with `project_destroyed: true`: they are kept 30 days and are the set a home folder could not otherwise reach. Added with I-904; an older api answers `404` and the CLI falls back to naming a project |
| GET | `/projects/:id/snapshots` | `[{id, created_at, bytes, reason, expires_at, gone_with_host}]` (`gone_with_host` as on `/snapshots`, I-1542); `reason` is `scheduled`, `stop` or `manual`. `fork` (I-703) is no longer written: `repose fork` is gone (I-1082), and a migration narrows the column once no `fork` row is live |
| POST | `/projects/:id/snapshots` | `{reason?: "fork"}` (body optional) → `{op_id}`; the op, once `done`, carries `result: {snapshot_id}` (the api has always set it; documented with I-254). No body is a manual snapshot. `reason: "fork"` (I-703) is accepted for one release after I-1082 and is then refused as `invalid`: only an old CLI's fork fallback ever sent it, and nothing reaches that fallback now |
| POST | `/projects/:id/snapshots/:sid/restore` | `{as_new_project?: name, start?: bool=true}` → `{op_id, project_id}`; without `as_new_project`, replaces the stopped project's volume. `:id` may be a destroyed project. `POST /projects/restore` is the same restore resolved by name |
| POST | `/projects/:id/fork` | **Removed** (I-1082, superseding I-254 and I-701). Every body answers `400 invalid` with `detail: {reason: "fork_removed"}` and the message `repose fork was removed; ``repose run --worktree -p PROMPT`` runs another agent on its own branch on the same machine`, which an old CLI prints after its own `Could not fork X:`. The route itself goes one release after v0.1.45 |

## Events and logs

| Method | Path | Body / result |
|---|---|---|
| GET | `/projects/:id/events?since=&before=&after=&kind=&limit=` | `[{id, ts, kind, agent?, window?, agent_id?, summary, link?: {url, label?}, source, delivered}]` (`link` is an agent's `--link`, I-931; `agent_id` is the agent with no terminal the event came from, I-1784, absent otherwise and before it), newest first, where `delivered` is `{<channel>: <RFC 3339 send time> \| "held" \| "dropped: resolved" \| "error: <why>" \| "failed: <why>"}`, empty when nothing was queued (`held` and `dropped: resolved` since I-689; `<why>` is a few words such as `the server answered 403`, never a URL, since I-691), `limit` (1..200, default 50) of them. `before=<event id>` (DECISIONS I-414) gives the events older than that one, ordered by `(ts, id)`, and ignores `since`; an id that is not one of the project's events gives `[]`. `after=<event id>` (I-662) gives the `limit` events newer than that one and nearest to it, still newest first, ordered by `(ts, id)`, and ignores `since`; an id that is not one of the project's events gives `[]`. `kind=<k>[,<k>...]` (I-662) keeps only those kinds; each must match `^[a-z_.]{1,64}$` (dotted kinds such as `snapshot.created` since I-682). Every answer carries the header `Repose-Event-Count: <n>`, the number of the project's events that match `kind`, whatever `since`, `before`, `after` and `limit` say; the api lists it in `Access-Control-Expose-Headers`. A bad `limit`, `before`, `after` or `kind`, or `before` and `after` together, is `400 invalid`, and so is a `since` that is not RFC 3339 (I-609; before, the api read it as no limit). A client pages back by passing the last id of each page until a page is shorter than `limit`, and forward by passing the first id as `after`; an api older than I-414 ignores `before` and `limit` and answers with its newest 50, and one older than I-662 sends no count header and ignores `after` and `kind` |
| GET | `/projects/:id/logs?since=&kind=console\|build\|ops` | last 10k lines, JSON lines. Every line has `ts` and `kind`; a `build` line also has `op_id`, `seq` and `line` (`ts` and `kind` on build lines since I-322; a client must accept a build line without them, which an older api sends). `since` (RFC 3339, fractional seconds allowed; any other value is `400 invalid` since I-609) keeps the lines after it: for `build`, lines that reached the api after it (since I-322; before, `since` was ignored for `build`), for `ops`, ops created at or after it, for `console`, lines of ops finished after it. A `console` line (I-592) is one line of what a boot that never reached Ready printed, from the project's last 20 ops, oldest first, each with its op's finish time, `op_id` and `kind: "console"`; an op from before I-592 gives its error's sentence as one line with the op's kind, as every console line was before. A machine that booted cleanly has none. An `ops` line is one op, oldest first: `{ts (its creation), op_id, kind (the op's kind), state, finished_at, duration_ms?, error?: {code, message}}`, with no `line` |

Event kinds are those of `features/notifications.md`; `agent_message`
(from `repose-notify`) and `agent_question` (from `repose-ask`, whose
`summary` is the question text) were added by DECISIONS I-244, and
`agent_done` (from `repose-notify --done`, the agent's report in
`summary`) by I-688, which also stopped `completed` from notifying; it is
still listed here. A client that does not know a kind shows it by name. `idle_running` (source
`api`, once per idle stretch; the summary names the class, the hourly
rate and `repose stop <slug>`) was added by DECISIONS I-262.
`temp_expiring` (source `api`, once per temporary project an hour before
its `expires_at`, only when it was made with more than an hour; the
summary names the time left and `repose keep <slug>`) and
`temp_destroyed` (source `api`, when a destroy the api started at the
expiry finishes) were added by DECISIONS I-347. `host_restarted` (source
`api`, notifying nobody; the summary says when the server was back) is
written on each machine a host restart stopped, and
`machines_restarted` is the user's one notice per host restart, an event
with no project that `GET /projects/:id/events` never lists: its summary
is the notice's text, a line per machine (DECISIONS I-645). `not_answering` (source `api`, notifying nobody; the summary says how
long and that `repose start <slug>` restarts it, losing what was in its
memory) is written once per stretch in which a running machine's guestd
did not answer (DECISIONS I-1652).

`POST /projects/:id/start` on a project whose host is `unreachable`
answers `409 conflict` with `detail: {host_state: "unreachable"}` and the
message ``<slug>'s server is not answering; machines that were running on
it start again by themselves when it is back, and `repose start <slug>`
works then`` (I-645; before, it told the user to restore a snapshot onto
another host, which `retired` and `lost` still say).

### Build log lines (DECISIONS I-320)

A build op's log is Nix's stderr as hostd streams it, plus a few lines of
hostd's and the api's own that name a step. Clients may read these to show
progress; a client must treat any other line as plain output and must not
fail on a line it does not know. Each is the whole line:

| Line | From | Means |
|---|---|---|
| `waiting for a build slot` | hostd | the host is running as many builds as it allows; this one is queued |
| `fetching the base` | hostd | the host is cloning the platform base this build needs, once per base per host |
| `evaluating configuration` | hostd | `nix eval` of the fragment has started |
| `building <name>` | hostd | `nix build` of the evaluated system has started |
| `built <store path>` | hostd | the build finished and passed the closure check |
| `switching the machine` | api | the build's apply phase was sent to the running guest |

Nix's own `these N derivations will be built:` and `these N paths will be
fetched (X MiB download, Y MiB unpacked):` lines (and their singular
forms) are Nix's, not part of this contract, and may change with Nix.

## Messages for an agent (DECISIONS I-1144)

A message is what the owner typed with `repose say`: `Say = {id,
project_id, window, text, sender, state:
delivered|waiting|replaced|failed, replaced?: bool, agent_id?, reason?,
detail?, created_at}`. `agent_id` (DECISIONS I-1784) is the `agent_id` a
message to a Claude Code with no terminal was sent to, whose `window` is
the agent's name, so two such sessions stay apart. `reason` and `detail`
(I-1784, amending I-1604) are set on a `failed` message only: `reason` is
`no_agent`, `several_agents`, `at_dialog` or `machine_unreachable`, as
`POST /say` answers in `detail.reason`, or `not_prompted` for a message
dropped at the end of a turn; `detail` is the machine's sentence where it
was kept (it names the windows, the dialog or what took the message's
place, never the message), absent otherwise. An api older than I-1784
sends none of the three. `text`
is tenant content (at most 4 KB): shown to the owner, typed into the
agent's terminal, never logged. `window` is the agent window the machine
resolved the message to, as `repose ps` names it. `sender` is the
account's handle, which the machine puts in front of the message only
when the sender is not the project's owner; today it always is.

The api does not queue: it sends a `SayToAgent` down the host's channel
and answers with what the machine said. `delivered` means the text is in
the agent's terminal now; `waiting` means the agent was mid-turn and the
machine types it in at the end of the turn. One message waits per
window, so a second while one waits answers `replaced: true` and the
earlier row moves to `replaced`. A `waiting` row becomes `delivered` on
the machine's `agent_prompted` event, which is the only thing that knows
a mid-turn message went in at the end of the turn, and `failed` (reason `not_prompted`) on its
`agent_not_prompted` event, when the machine dropped it at the end of the
turn because a dialog was on the screen, the window closed or tmux kept
refusing (DECISIONS I-1764); that event is not stored as an event. A
message the machine refused at the send is kept `failed` too, and listed.

| Method | Path | Body / result |
|---|---|---|
| POST | `/projects/:id/say` | `{text, agent?}` → `Say`. `agent` names the window (`claude`, `codex-2`, `t-apply`), or the `agent_id` of a Claude Code with no terminal, which the machine posts to through that session's inbox and answers `delivered` with `window` the agent's name (DECISIONS I-1766); without it the machine uses its one agent window, whatever it is named, and leaves a trigger's run out of that pick while the user has an agent of their own (I-1356). `400 invalid` for an empty message, for one over 4 KB (`detail.reason = text_too_long`) and when several agents run and none was named (`detail.reason = several_agents`; the message names the windows). `409 conflict` when the machine is not running (`detail.reason = not_running`), when no agent is running there (`detail.reason = no_agent`), when the agent's terminal shows a dialog the message's Enter would answer, such as Claude Code's folder trust, so nothing was typed (`detail.reason = at_dialog`, DECISIONS I-1764; the message is the machine's sentence, naming the window and the dialog), and when the machine did not take the message within 20 seconds or its host is not connected (`detail.reason = machine_unreachable`). A delivery the machine made records an `agent_prompted` event, which notifies nobody and carries the sender and the window, never the message |
| GET | `/projects/:id/says?limit=` | `{says: [Say]}`, the project's messages newest first, `limit` 1..100 (default 100; anything else is `400 invalid`), DECISIONS I-1604. A message still being handed to the machine (the `pending` and `sending` hand-off of I-1162) is not listed; a `failed` one is, with its `reason` and `detail` (I-1784; before it, without them). The dashboard draws these with the agents' own events as one conversation. A client older than I-1604 never calls it |

## Questions (DECISIONS I-244, I-245)

A question is what an agent asked with `repose-ask` in the guest:
`Question = {id, project_id, project (slug), agent, window, text, options:
[string] (0 to 3), state: pending|answered|cancelled|expired|no_channel|no_connector|duplicate,
answer: string|null, answered_via: dashboard|cli|ntfy|email|gchat|slack|terminal|agent|token|automatic|null,
created_at, expires_at, answered_at: time|null}`. `text` and `answer` are
tenant content (at most 1 KB each): shown to the owner, never logged.
Since I-690 a guest's close carries a reason: `terminal` (the owner
answered the agent in its terminal) is stored as `state: answered`,
`answer: null`, `answered_via: terminal`; `withdrawn` (the agent took it
back with `repose-ask --cancel`) as `state: cancelled`, `answered_via:
agent`; any other reason, or none from a hostd older than I-690, as a
plain `cancelled` (or `expired`) with `answered_via: null`. A client
shows them as "answered in the terminal" and "withdrawn by the agent",
the words a `conflict` message and the reply page use. `gchat` is an
answer from a Google Chat card's reply link (I-692), and `slack` one
from a Slack button or answer dialog (I-1800).
Since I-931 a question may carry `link: {url, label?}`, the ask's
`--link`, absent otherwise. Since I-929 a question can ask for a named secret: `secret: NAME` is then
set (absent otherwise), `options` is empty, and the answer is the
secret's value, sent as `value` and stored as the project's secret NAME
exactly as `PUT /projects/:id/secrets/:name` stores it. Such a question
is answered with `state: answered`, `answer: null`, never with the value.
Since I-1852 a question can ask for a connector grant (`repose-ask
--grant`): `grant: {connector_id, connector, kind, scope,
scope_description?, duration_s, confirm, repeat, recent_grants, repo?,
repos?}` is then set. Since I-1882 a GitHub grant names what it reaches:
`repo`, the project's own repository (owner/repo), or, for a project with
no GitHub remote, `repos`, how many repositories it reaches. Its answer is `Grant` or `Deny`. Since I-1876 every grant question has
`options: ["Grant", "Deny"]`, so a notification's one-tap links answer it,
except a scope its connector marks confirm (AWS, Azure and Google Cloud
`editor`): `confirm: true`, `options: ["Deny"]`, and Grant only from a
login with `via: dashboard` (`403 forbidden` otherwise, its message naming
the dashboard's row `/questions#q-ID`). `repeat` is `!confirm`, kept one
release. Every channel's notification opens with the facts (connector,
scope, project, duration) before the agent's text. **No API token answers a grant question**, either
way (`403 forbidden`, `detail.reason: token_never`): a grant is the owner's
approval. Grant issues the grant and closes the question `answered` with
`answer: "granted"`; the close reaches the machine once the push carrying
the grant has finished. Deny closes it `cancelled` with `answer:
"denied"`, and a new grant question for that connector from the machine
is closed `cancelled` at once for ten minutes; a Dismiss starts no
cool-off. A grant question while the machine's question for that
connector is still open is stored closed as `duplicate` (repose-ask exits
7). A question for a connector that does not exist or the project may not
use is stored closed as `no_connector` (repose-ask exits 8).

| Method | Path | Body / result |
|---|---|---|
| GET | `/questions?state=pending\|all` | `{questions: [Question]}` across the user's projects, newest first, at most 50; `pending` (the default) lists only questions still waiting; never one `answered_via: automatic` (I-1910: an agent's ask for its machine's own GitHub repository, granted at once with nobody asked) |
| GET | `/projects/:id/questions?state=pending` | `{questions: [Question]}`, pending first, then the latest, at most 20 |
| POST | `/projects/:id/questions/:qid/answer` | `{answer, via?: cli\|dashboard}` → `Question`. With options, `answer` must equal one of them (case does not matter; the stored answer uses the option's spelling), else `invalid` with `detail.options`. A question no longer pending (answered, expired, cancelled) is `conflict` with `detail.question`: the first answer wins. A question with `secret` takes `{value, via?}` instead (I-929): `value` is base64, 1 byte to 64 KB, stored as the project's secret, audited as `secret_put` with the question's id, and pushed to a running machine; the question closes when that push has finished. `answer` for such a question, or `value` for one without `secret`, is `invalid` (`detail.secret` names the secret). Two answers at once store one value: the second is `conflict` at once and stores nothing. Other pending questions of the project that ask for the same name close with it |
| POST | `/projects/:id/questions/:qid/cancel` | `{via?: cli\|dashboard}` or no body → `Question` in state `cancelled`, `answered_via` the `via` sent (`dashboard` when there is no body: the dashboard's Dismiss sends none, `repose reply --dismiss` sends `cli`, I-692); the waiting `repose-ask` exits 5. `conflict` when it is no longer pending, with the `Describe` message (`answered in the terminal`, `withdrawn by the agent`, `already answered: yes`, ...) |
| POST | `/projects/:id/questions/:qid/hold` | no body → `Question` (DECISIONS I-1242). The owner is answering on the dashboard: `expires_at` becomes now + 5 minutes when that is later than it is, never past `created_at` + 24 h + 5 min. A hold that would move it by less than 30 s is a no-op that still answers `200` with the question, so a page holding every 60 s keeps it alive and an abandoned tab stops holding within 5 minutes. A hold that took is carried to the guest as `AnswerQuestion` status `extended` with `expires_unix` within a few seconds, by the questions worker in the process that holds the host streams (`questions.hold_pending`, I-1770), best effort: a failed delivery is logged by reason and the next hold carries the newer deadline. A question no longer pending is `conflict` with `detail.question`, as `answer` is |
| GET | `/questions/reply?token=&via=` | no auth; the one-click link an email, ntfy or Google Chat notification carries for one option; `via` is `email`, `ntfy` or `gchat` (anything else is recorded as `ntfy`). The token is signed (the unsubscribe key, a separate domain) and names the question, the option and the question's expiry. Answers an HTML page showing the question and a button that POSTs; a GET never answers, because mail scanners open links. Expired → `410`, invalid → `400`, both HTML |
| POST | `/questions/reply?token=&via=` | no auth; answers with the token's option (`token` and `via` may also be form fields). ntfy's `http` button calls it. `200` HTML on success; a question already answered or closed → `409` naming the answer it has; 20 tries per question per minute, then `429` |

## Usage and billing

Plans, seats and the waitlist are DECISIONS I-289 and I-290; the numbers are
`docs/PRICING.md`. `billing_disabled` (503) is every route below when the
api has no `POLAR_ACCESS_TOKEN`. Billing runs on Polar since I-604.

| Method | Path | Body / result |
|---|---|---|
| GET | `/usage?from=&to=` | per project per day: `{guest_hours: {tiny,small,large,xl}, gb_months, egress_gb, cost_cents, credit_cents}` (`tiny` is new with I-1168; a client from before it reads the key it does not know as absent, and the other three keys keep their names and meaning) (`cost_cents` is the egress overage share and `credit_cents` is 0 from `price_version = plan-v1`; both stay for one release) |
| GET | `/billing` | `{subscription: {plan: solo\|plus\|pro\|own, status: trialing\|active\|past_due\|paused\|canceled, seats, period_start, period_end, next_billed_at, trial_end, cancel_at, scheduled_plan, next_charge_cents\|null, intro_until\|null}\|null, usage: {running_gb (the classes of running machines on repose's servers; a machine on a host the account owns counts none since I-1658, a frozen machine none since I-1934), frozen: [slug] (the frozen machines on repose's servers, which running_gb leaves out; added by I-1934, additive, never null), memory_gb, disk_held_gb, disk_allocated_gb, disk_gb, egress_gb, egress_included_gb, overage_cents, projects, project_limit}, plans: [{id: solo\|plus\|pro\|own, name, price_cents, currency: "USD", trial_days, seats, memory_gb, disk_gb, egress_gb, hosts, project_limit, available: bool, intro_price_cents, intro_months, intro_egress_gb}], intro_eligible: bool, seats: {total, held, free, waiting}, waitlist: {position, joined_at, invited_at, hold_until}\|null, own_trial: {days, ends_at}}`. `own_trial`, added by I-1814 (additive), is `/me`'s; the Own hardware trial is repose's, not a Polar trial, so it is not a field of `plans` (the own row's `trial_days` is 0 since I-1814). The `paddle` object (`{environment, client_token}`) is gone since I-604 with no release of overlap: it named Paddle objects that no longer exist, the dashboard that read it ships in the same deploy, and the CLI never read it. Since I-604 `status` uses Polar's words: Polar's `unpaid` is reported as `canceled`, and `paused` stays in the enum though repose offers no pause. `usage` is for the current period (or the last 30 days without a subscription); `plans[].available` is whether that plan's seats are free for this user now. The route writes nothing: reading it never joins the waitlist and never ends a lapse (I-1033). `waitlist` is null for a billing-exempt account, which holds no place in the queue (I-1090). Added by I-497, all additive: `intro_price_cents`, `intro_months` and `intro_egress_gb` are a plan's introductory price and egress allowance (0 for none); while a subscription's offer runs, `usage.egress_included_gb`, the overage and `/me`'s `limits.egress_gb` use the introductory allowance; `intro_eligible` is whether this user's checkout of such a plan gets it (a first subscription, with the discount configured); `next_charge_cents` is what Polar charges at `next_billed_at`; `intro_until` is when the introductory price ends (since I-604 the trial's end, or the start, plus `intro_months`), null when there is none. Since I-672 the introductory price is Solo's founding $39 for 12 months: `intro_egress_gb` is 0, and `intro_eligible` also needs a founding place left. Since I-569 a plan sells no project count: `usage.project_limit` and `plans[].project_limit` are 100 on every plan, kept one release, and `/me`'s `limits.projects` is the account's cap. Added by I-1364, additive: `plans[].hosts` is how many hosts of their own the plan allows (2147483647, no limit, on Own hardware since I-1594, 1 before it; on the hosted plans 2147483647 since I-1704, 0 before it, so a client tells Own hardware from a hosted plan by `memory_gb` 0, not by `hosts`), and `plans` lists only the plans this deployment sells — a plan with no Polar product id configured (`POLAR_PRODUCT_OWN`) is absent, while a subscription that already exists on it is still reported in `subscription`. An own-hardware subscription's `usage.memory_gb`, `usage.disk_gb` and `usage.egress_included_gb` are 0, which means the plan caps none of them (the host's own memory and disk do) rather than that it allows nothing, and `usage.overage_cents` is 0 because the plan meters no egress. Since I-1704 a hosted plan's `usage.disk_held_gb` and `usage.egress_gb` count only the machines on repose's servers, as `running_gb` does; on Own hardware `disk_held_gb` is still what the account's hosts hold. Since I-585 the plan's disk counts what the projects' volumes hold, not their sizes: `usage.disk_held_gb` is that, in GB rounded up to a tenth (each live project's `disk_held_bytes`, or its `volume_bytes` while it has none), and `usage.disk_allocated_gb`, kept one release, carries the same figure rounded up to a whole GB. Since I-1396, with no subscription (an account with no plan, or a billing-exempt one) `usage.memory_gb`, `usage.disk_gb` and `usage.egress_included_gb` are 0 and `usage.overage_cents` is 0, as on an own-hardware subscription: no plan caps the account, and a client measures it against nothing. Until then they were Solo's figures, and the dashboard measured a billing-exempt account against them |
| POST | `/billing/checkout` | `{plan}` → `{url}`; the dashboard sends the browser to that Polar hosted checkout. The api creates a Polar checkout session for the plan's product (fixed price, metered overage price, seven-day trial; since I-1814 Own hardware's checkout carries what is left of the account's Own hardware trial as `trial_interval: day` and `trial_interval_count` (whole days, rounded up), so paying during it keeps those days, and otherwise sends `allow_trial: false`, so it charges at once) with `external_customer_id` = the user id, the account's email, the introductory discount when `intro_eligible`, `metadata.user_id` and the browser's address for the tax country; Polar returns the browser to `/billing?checkout=done`. Until I-604 the answer was `{transaction_id, client_token, environment}` for Paddle.js; that shape is not kept a release (the reasons are under `GET /billing`). `503 waitlisted` with `{position, joined_at, email}` when the plan's seats are not free (the user is on the waitlist from then on; an invited user's hold counts toward their own checkout); `409 conflict` `detail.reason = subscribed` when a subscription exists (change it with `/billing/plan`); `409 conflict` `detail.reason = exempt` for a billing-exempt account, which has no plan to choose (I-1090); `400 invalid` for an unknown plan, and for a plan this deployment does not sell, which to a client is the same thing: the message lists the plans that are for sale (`plan must be solo, plus and pro`, I-1364); `502 payments_down` `Payments are down. Try again in a few minutes.` when Polar refuses or fails the checkout, which the `CheckoutFailing` alert reports to the operator (I-1928; before it, a 500 `internal`) |
| POST | `/billing/waitlist` | no body → `{position, joined_at}`; joins the waitlist without trying a checkout, idempotent (a second call answers the same place). `409 conflict` `detail.reason = exempt` for a billing-exempt account, which has no place to wait for (I-1090) |
| POST | `/billing/plan` | `{plan}` → `{plan, scheduled_plan, effective_at}`. A move to a plan with more seats (Solo to Plus or Pro, Plus to Pro) takes effect at once (Polar charges the prorated difference now, `proration_behavior = invoice`; I-604) and needs the extra seats free, else `409 conflict` `detail.reason = no_seat` (a subscriber is never put on the waitlist). A move to fewer seats is scheduled for `period_end` (Polar `next_period`, held as `pending_update`; choosing the current plan again clears it) and refused with `409 conflict` `detail.reason = plan_kind` when the move crosses between the hosted plans and the Own hardware plan, which cannot be changed between at all (I-1364: cancel and choose the other one when it ends), and with `409 conflict` `detail.reason = over_plan` and `detail: {running_gb, disk_held_gb, disk_allocated_gb}` while the running memory or the disk the projects hold would not fit (`disk_held_gb` added and `disk_allocated_gb` set to the same figure, rounded up, by I-585; the latter is kept one release) |
| POST | `/billing/cancel` | no body → `{cancel_at}`: the subscription ends at `period_end` (during the trial, at `trial_end`); machines run until then. `409 conflict` `detail.reason = already_cancelled` |
| POST | `/billing/resume` | no body → `{plan, period_end}`: undoes a scheduled cancellation before it takes effect. `409 conflict` `detail.reason = not_cancelled` |
| POST | `/billing/portal` | no body → `{url}` of a Polar customer session in Polar's customer portal (card, orders, billing address, cancellation at period end); `{"for": "payment_method"}` is accepted and answers the same portal, since Polar has no deep link (I-604). `409 conflict` `detail.reason = no_subscription` for a user who never subscribed |
| GET | `/billing/invoices` | from Polar's orders for the customer (I-604), newest first, up to 24: `[{id, number, status, currency, amount_cents, subtotal_cents, tax_cents, created_at, period_start, period_end, hosted_url, pdf_url}]`. `status` is `paid`, `pending`, `refunded` or `partially_refunded` (draft and void orders are left out); `subtotal_cents` is the net after the discount and before tax; `pdf_url` is Polar's invoice PDF and `hosted_url` the same link, both null until Polar has generated the invoice, which the listing asks Polar to do |
| POST | `/billing/webhook` | Polar's webhook endpoint (I-604). No bearer token: the Standard Webhooks headers `webhook-id`, `webhook-timestamp` and `webhook-signature` (`v1,<base64>`, several space-separated allowed) are the authentication, an HMAC-SHA256 of `id.timestamp.body` keyed by `POLAR_WEBHOOK_SECRET` (the base64 after `whsec_`, or the whole string for Polar's older secrets and `polar listen`'s; both are tried), refused when the timestamp is more than five minutes off. Handles `subscription.created|updated|active|canceled|uncanceled|revoked|past_due` and `order.paid`; idempotent on `webhook-id` (the `billing_events` primary key); a duplicate answers `200 {received, duplicate}`; an event about a customer or product repose does not know answers `200 {received, ignored}` and keeps its reason in `billing_events.error`, so Polar neither retries it nor counts it toward disabling the endpoint (I-678); a bad signature `400 invalid` with the event type logged and nothing else. Until I-604 it took Paddle's `Paddle-Signature` header; that shape is not accepted any more, since no Paddle destination points here |
| GET | `/public/seats` | no auth → `{total, free, waiting, founding_left}`; the landing page's count. Cached for a minute. `founding_left` (added by I-672) is how many places Solo's founding price has left, `null` when there is no offer |

`payment_required` (402) is every compute gate (`POST /projects` with a
start, `/projects/:id/start`, restore, resize while running, growing
a volume) and carries `detail.reason`:

| `detail.reason` | When | `detail` also carries |
|---|---|---|
| `subscription_required` | no subscription in `trialing\|active\|past_due` (a new account, an ended one). Since I-1814 a machine on a host the account owns passes while its Own hardware trial runs; after it, or after a plan ended, such a machine is refused with `Your Own hardware trial ended on 14 December.` (the UTC date; `Your own hosts need a plan.` when no trial ran) and ` Own hardware is $10 a month: choose it at URL.`, with no waitlist. Before the trial starts, a machine on a host the account owns passes too, and a joined host starts the trial at that check | `waitlist: {position, joined_at}\|null` |
| `plan_limit` | the running memory plus this machine's class would pass the plan's memory; also the wake of a frozen machine, which holds none of it until it wakes (I-1934). A queued start counts from the moment it is queued | `plan, limit_gb, used_gb, projects: [slug]` (the machines using it) |
| `disk_limit` | since I-585: what the projects hold plus about what this adds (a new project's first 1 GB; a restore's source figure; nothing for growing a disk) would pass the plan's disk, or the disk asked for is larger than the plan's whole disk. A start is never refused for disk | `plan, limit_gb`, and either `used_gb` (held, rounded up to a GB), `held_gb`, `need_gb` (to a tenth), or `volume_gb` for a disk past the plan |
| `egress_limit` | this period's egress passed four times the allowance; machines are stopped until `period_end` | `plan, limit_gb, used_gb, until` |
| `hosted_plan_required` | since I-1366: `POST /projects` asked for `placement: "hosted"` and the plan sells no memory on repose's own hosts (the Own hardware plan) | `plan` |
| `past_due` | the last payment failed (day 0 to 3) | |
| `suspended` | three days past due, or an operator suspension | |

`message` is the whole sentence in every case, so an older CLI that prints
it is right. A `suspended` account may only call `GET /me`, `GET /billing`
and `POST /billing/portal`; every other route answers `402
payment_required` with `detail.reason: suspended` and the same sentence
(I-600; an older api answers `403 forbidden` "account suspended").

## Internal (gateway)

| Method | Path | Body / result |
|---|---|---|
| GET | `/internal/route?login=<slug>.<handle>` | `{project_id, login, guest_ip, state, principals, host_unreachable, resting, host_owner_id, user_id}`. `host_owner_id` (DECISIONS I-1368) is the account that owns the project's host, `null` for a host repose runs, and `user_id` is the project's owner; the gateway routes a connection to an owned host only for that account, checked against the certificate's `key_id` on a login and against these two fields on a webhook delivery, and refuses the rest with `foreign_host`. Both are absent from an api older than I-1368, which a gateway reads as a host repose runs. `?project_id=<uuid>` in place of `login=` is the same answer for a project named by id, which is what a webhook delivery reads (I-1110): it knows the project the URL names and no login. `login` is `<slug>.<handle>`, the principal the guest's host certificate carries, which the dial still has to check; it is new with I-1110 and absent from an older api. `host_unreachable` has always been sent and is documented here since I-818; `resting` (I-818) says the machine is frozen, so the gateway asks for a wake below before it dials. The state is still `running` and nothing in the gateway refuses on `resting`: the gateway caches this answer for five seconds, which makes the flag stale in both directions, which is why the wake is idempotent |
| POST | `/internal/wake` | `{project_id, reason?}` → `{was_resting, wake_ms}` (DECISIONS I-818): resume a frozen machine, answering once it is awake. Held: the gateway waits on it inside its dial, and the api answers within 8 seconds either way. Idempotent, and `was_resting: false` means the machine was already awake, which is what makes the cached flag above harmless. `reason` is a lower_snake word of at most 32 letters for the host's log line (`connect`); anything else is ignored. A machine that is not running, has no guest, or sits on a host whose Hello did not name the `pause` feature is answered `was_resting: false` with nothing sent. A machine that did not wake answers `internal` with `<slug> did not wake`: a failed wake is a failure, and the one thing about a pause a user is told. A frozen machine the plan's memory has no room for is not woken: `402 payment_required`, `detail.reason: plan_limit`, with the start's sentence, which the gateway shows as its banner (I-1934) |
| GET | `/internal/revoked?since=` | `[serial]` |
| GET | `/internal/ca` | `{user_ca_pub, host_ca_pub}` |
| POST | `/internal/sessions` | `{project_id, event: opened\|closed, cert_serial, session_id}` (gateway reports, feeds signals; `session_id` names the relay, up to 64 of `[A-Za-z0-9-]`, so two connections under one certificate are two sessions; absent from a gateway older than I-176, accepted for one release as one session per certificate) → `{open}` |
| GET | `/internal/hosts` | `[{host_id, name, wg_pubkey, wg_ip, guest_cidr, state}]` for the edge's WireGuard peer sync: every host with a key, including one that has not registered while its join token is live (DECISIONS I-1380), and never an unregistered one whose token expired or that was removed |
| POST | `/internal/gateway-certs` | `{public_key, project_id}` → `{certificate}`: 5-minute user certificate for the gateway's own key, principal = project id, key_id suffixed `:via-gateway` |
| GET | `/internal/webhook-routes?since=<version>` | `{version, routes: [{route_id, project_id, name, port, path, allow_start, token_sha256, trigger?, trigger_id?}], tombstones: [sha256], unchanged}` (DECISIONS I-1110; `trigger` and `trigger_id` since I-1250, set when the route is a trigger's, so the edge knows a refused delivery has a run row to write): the table the edge holds in memory, with the hex sha256 of each token and never a token. `since` the caller's version answers `{version, unchanged: true}` and no rows, which is what makes the edge's 5 s poll cheap. `tombstones` are the hashes of tokens rotated or removed inside the 30-day window, which the edge answers 410 for |
| POST | `/internal/webhook-start` | `{project_id, route_id}` → `{started, reason}` (I-1114): start a stopped machine for a delivery on a route with `--start`, at most once per project per 10 minutes. The owner's own start path, so plan memory and an abuse hold refuse it as they would `repose start`; `started: false` with `reason` `too_soon`, `not_stopped` or `start_refused` is not an error. The edge answers 503 either way |
| POST | `/internal/webhook-deliveries` | `{deliveries: [{route_id, at, status, outcome, duration_ms, bytes_in, bytes_out}]}` → 204 (I-1110): the edge's batch, every 10 s. `outcome` must be one of `delivered`, `woke`, `stopped`, `started`, `start_refused`, `wake_failed`, `no_listener`, `timeout`, `too_large`, `rate_limited`, `body_dropped`, `unavailable`, `not_found`, `gone`, `plan_limit` (I-1934: a frozen machine whose plan's memory is in use; it writes a `failed` run, one per trigger and hour, the hour's first notifying); any other word is `400 invalid`, so nothing a sender chose reaches a row. For a route a trigger owns (I-1250), every outcome but `delivered`, `woke`, `started` and `body_dropped` also writes a `skipped` trigger run, with the reason `features/triggers.md` §4.1 maps that outcome to (`stopped`, `busy`, `error`, `route_gone`, `payload_too_large`, `too_many_fires`) and coalesced into one row per trigger, reason and hour. That is the only way a user sees a trigger whose machine has been stopped for a week, and the coalescing is why six hundred refusals do not evict the twenty runs that ran. A route removed while its batch was in flight is skipped, not an error. The api keeps the newest 20 per route, and banks `bytes_out` in `webhook_egress` by the hour, where the prune cannot reach it (I-1120) |
| POST | `/internal/events` | `{source_ip, agent, kind, summary}`: hook events that reached the edge over HTTP because guestd was unavailable; the api maps `source_ip` to a project and dedupes on `(project_id, agent, kind, ts to the second)`. `kind` is one a guest may report (`completed`, `needs_input`, `error`, `agent_message`, `agent_done` since I-688); any other is `400 invalid` (DECISIONS I-441). An `agent` that is not one guestd sends (`claude`, `opencode`, `codex`, `gemini`, `agy`, `pi`, `shell`) is stored as no agent |

## Rate limits

Per user: 600 GET requests/min, 60/min for every other method, 10/min on
`POST /certs`, 5/min on `PUT /config`, 10 an **hour** on
`POST /projects/:id/browser/view` (I-187: a waiting CLI polls twice a
second and shares the budget with the user's dashboard; the view's mint is
where a wake can be asked for, so it is counted by the hour, I-1216). A refusal is
`429 rate_limited` with `Retry-After` in seconds; nothing ran, so the
client may send the same request again after it. A held op read (`?wait`) is
one GET however long it is held. Per gateway: unlimited on
internal.

Hook events on `POST /internal/events` count toward the project's 600
guest-raised events an hour together with the ones hostd relays over vsock
(DECISIONS I-445). Past the cap the answer is still 202, with a nil
`event_id` and nothing stored.

## Fake

`internal/fakes/api`: an `httptest.Server` implementing every route above
with an in-memory store, deterministic ids, and a switch to make any route
return any error code. The CLI and dashboard tests run against it.
`guest_runtime` and `pending_base_version` (I-1462) are served on every
`Project`; `SetDefaultGuestRuntime` stands for the setting and
`SetPendingBase` for the base bump. A create's `guest_runtime` and a
`{fragment}` on an erofs project are refused as the api refuses them. An
erofs `{menu}` is checked with apt names, and its op's log is ApplyMenu's
lines (`installing X`, `X ready` or `X installed`, `removing X`, `X
removed`, `X failed: <reason>`) instead of a Nix build's; the package
`repose-fake-missing` fails it with `menu_failed`. The fake refuses a
config PUT while an op it holds open runs (`409 conflict`) and a stale
`base_revision_id` (`409 menu_stale`), copies the source's
`guest_runtime` on a restore, fans `machine.nix` out to `nix` projects
only, and a start boots `pending_base_version` into `base_version`. Its
`POST /certs` names the gateway `127.0.0.1` at `FakeGatewayPort` (1),
where nothing listens, unless `Options.GatewayHost`/`GatewayPort` say
otherwise. `cmd/fakeapi` takes `-default-runtime`, `-gateway-host` and
`-gateway-port`, and its admin listener `POST /runtime {default}` and
`POST /pending-base {project_id, version}`. `Options.ConfigDelay`
(`cmd/fakeapi --config-delay`) keeps a config op `running` for that long,
in phase `build` (Nix) or `apply_config` (erofs), with its log streamed a
line at a time, and the log's `done` event carries the state the op ended
in, as the api's does.
