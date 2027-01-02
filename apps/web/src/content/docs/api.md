---
title: API
search_title: Start coding agents from an API
description: Call repose from an agent or a script with an API token. Make a token, pick its scopes, call the routes.
section: Reference
order: 40.5
---

Everything the CLI and the dashboard do goes through one HTTP API. An API token lets an agent or a script call it as you: make a project, add a trigger, read what last night's runs did.

## Make a token

::: tabs
=== Dashboard
**Settings** → **API tokens** → **Create token**
=== CLI
```
$ repose tokens create ci --scope read,triggers
```
:::

- A token has one or more scopes, covers one project or all of them, and ends after 30 days unless you choose otherwise (a year at most).
- It is shown once. It starts with `rpt_`.
- Revoke it on the same page, or with `repose tokens rm`. It stops working at once.

## Scopes

| Scope      | Opens                                                                      |
| ---------- | -------------------------------------------------------------------------- |
| `read`     | every project's status, events, messages, questions, triggers and settings |
| `projects` | create, start, stop, resize, snapshot, restore and remove projects         |
| `config`   | change a project's config                                                  |
| `secrets`  | set and remove secrets (never read a value)                                |
| `triggers` | make, change, fire and remove triggers and webhook routes                  |
| `agents`   | message an agent and answer its questions                                  |

No token reaches your account, billing, SSH, the browser view, other tokens or your hosts, and no token connects, changes or grants a connector. Those take a login.

## Call the API

```
curl https://api.repose.run/v1/projects \
  -H "Authorization: Bearer $REPOSE_TOKEN"
```

- JSON in and out. A refusal is `{"error": {"code", "message", "detail"}}`, such as `403 forbidden` for a route the token's scopes don't open.
- 600 reads and 60 writes a minute per account.
- The CLI uses `REPOSE_TOKEN` in place of your login, except for commands that open SSH.
- A route that takes time answers `{op_id}`. Poll `GET /projects/:id/ops/:op_id` until `state` is `done` or `error`.
- `--json` on a CLI command prints the answer it got, and `-v` prints each request.

To let an agent on a repose machine call the API, store a token bound to that project as its `REPOSE_TOKEN` [secret](/docs/secrets).

## Routes

`:id` is a project's id, from `GET /projects`.

| Scope      | Routes |
| ---------- | ------ |
| any        | `GET /me` |
| `read`: projects | `GET /projects`, `GET /projects/:id`, `GET /projects/destroyed`, `GET /projects/:id/events`, `GET /projects/:id/logs`, `GET /projects/:id/says`, `GET /projects/:id/samples`, `GET /projects/:id/ops/:op_id`, `GET /projects/:id/ops/:op_id/log`, `GET /projects/:id/route`, `GET /projects/:id/relay`, `GET /catalog` |
| `read`: config and secrets | `GET /projects/:id/config`, `GET /projects/:id/config/revisions`, `GET /me/config`, `GET /me/config/revisions`, `GET /projects/:id/secrets`, `GET /me/secrets` (names only) |
| `read`: triggers and webhooks | `GET /projects/:id/webhooks`, `GET /projects/:id/webhooks/:name`, `GET /projects/:id/triggers`, `GET /projects/:id/triggers/:name`, `GET /projects/:id/trigger-runs`, `GET /projects/:id/trigger-runs/:run_id`, `GET /trigger-runs` |
| `read`: snapshots and questions | `GET /projects/:id/snapshots`, `GET /snapshots`, `GET /projects/:id/questions`, `GET /questions` |
| `read`: hosts and connectors | `GET /hosts`, `GET /hosts/storage`, `GET /hosts/:id/ops/:op_id`, `GET /connectors/kinds`, `GET /me/connectors`, `GET /me/connectors/:name`, `GET /me/connectors/:name/grants`, `GET /me/connectors/:name/setup`, `GET /projects/:id/connectors`, `GET /projects/:id/connector-grants` |
| `projects` | `POST /projects`, `PATCH /projects/:id`, `PUT /projects/:id/relay`, `DELETE /projects/:id`, `POST /projects/:id/start`, `POST /projects/:id/stop`, `POST /projects/:id/wake`, `POST /projects/:id/freeze`, `POST /projects/:id/agents`, `POST /projects/:id/resize`, `POST /projects/restore`, `POST /projects/:id/snapshots`, `POST /projects/:id/snapshots/:sid/restore` |
| `config`   | `PUT /projects/:id/config`, `POST /projects/:id/config/revisions/:rev/apply`, `PUT /me/config` |
| `secrets`  | `PUT /projects/:id/secrets/:name`, `DELETE /projects/:id/secrets/:name`, `PUT /me/secrets/:name`, `DELETE /me/secrets/:name` |
| `triggers` | `POST /projects/:id/triggers`, `DELETE /projects/:id/triggers/:name`, `POST /projects/:id/triggers/:name/fire`, `POST /projects/:id/webhooks`, `DELETE /projects/:id/webhooks/:name`, `POST /projects/:id/webhooks/:name/rotate` |
| `agents`   | `POST /projects/:id/say`, `POST /projects/:id/questions/:qid/answer`, `POST /projects/:id/questions/:qid/cancel`, `POST /projects/:id/questions/:qid/hold` |
| no token (log in) | `PUT /hosts/storage`, `POST /hosts/storage/test`, `DELETE /hosts/storage`, `POST /me/connectors`, `PATCH /me/connectors/:name`, `DELETE /me/connectors/:name`, `POST /me/connectors/:name/check`, `PUT /me/connectors/:name/projects`, `PUT /me/connectors/:name/standing`, `GET /connectors/github/install-url`, `POST /connectors/github/setup`, `GET /connectors/github/repos`, `POST /projects/:id/connector-grants`, `DELETE /projects/:id/connector-grants/:grant_id` |

## Request bodies

`?` marks an optional field. Routes not listed here take no body.

| Route | Body |
| ----- | ---- |
| `POST /projects` | `{name, class, tz?, agent_default?, multiplexer?, placement?, host?, remote_url?, clone?}`. `class` is `tiny`, `small`, `large` or `xl`. With `clone: true` and `remote_url` `github.com/OWNER/REPO`, the machine clones that repository when it starts; the project's `clone_repository` names it. |
| `PATCH /projects/:id` | Any of `{class, hold_base_updates, agent_default, multiplexer, tz}`. Change `class` only while the project is stopped. |
| `PUT /projects/:id/relay` | `{on}` |
| `POST /projects/:id/stop` | `{snapshot?}`, default `true` |
| `POST /projects/:id/agents` | `{agent?}`. `agent` is `claude`, `codex`, `opencode`, `gemini`, `agy` or `pi`; the default is the project's. |
| `POST /projects/:id/resize` | `{volume_bytes}`, larger than the disk is now |
| `POST /projects/restore` | One of `slug`, `project_id` or `snapshot_id`, with `name?` and `start?` |
| `POST /projects/:id/snapshots/:sid/restore` | `{as_new_project?, start?}`. Without `as_new_project`, it replaces the stopped project's disk. |
| `PUT /projects/:id/secrets/:name` | `{value}`, base64, at most 64 KB |
| `PUT /me/secrets/:name` | `{value}`, base64, at most 64 KB |
| `POST /projects/:id/triggers` | `{name, kind, route?, spec?, zone?, prompt?, prompt_path?, workdir?, agent?, timeout_s?, concurrency?, gate?, dedupe?, notify?, enabled?, allow_start?, stop_after?, catch_up?, headless?}`. `kind` is `route`, with `route` naming a webhook route, or `schedule`, with `spec` such as `daily 03:00`. Sending an existing name changes only the fields you send. |
| `POST /projects/:id/triggers/:name/fire` | `{payload_run?, dry_run?}`. `payload_run` is a run id whose payload to send again. |
| `POST /projects/:id/webhooks` | `{name, target, allow_start?}`. `target` is `PORT` or `PORT/PATH`. |
| `POST /projects/:id/say` | `{text, agent?}`. Reaches an interactive agent window or windowless Claude Code inbox. `agent` names the window; without it, the machine's one agent gets it. Headless trigger runs (`headless: true` on `GET /projects/:id/trigger-runs`) take no messages; fire a new run or start an interactive agent with `POST /projects/:id/agents`. |
| `POST /projects/:id/questions/:qid/answer` | `{answer}`, one of the question's options when it has them. A question for a secret takes `{value}`, base64. |
| `PUT /hosts/storage` | `{bucket, region, endpoint?, prefix?, access_key_id, secret_access_key, disable_sse?}`. Set `disable_sse: true` for R2 or MinIO. Leave keys blank on edit to keep them. |

```
curl -X POST https://api.repose.run/v1/projects/$ID/resize \
  -H "Authorization: Bearer $REPOSE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"volume_bytes": 107374182400}'
```

## Where a project runs

`POST /projects` takes `placement`: `own` (the default) puts it on a [host you own](/docs/own-hardware) when you have one, and `hosted` on repose's servers. `host` names one of your hosts. A project stays on its host for life. When there is no room, the answer is `503 capacity` and nothing is created.
