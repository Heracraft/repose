# Slack apps

Two Slack apps carry repose's Slack channel (DECISIONS I-1800), both in the
workspace **Repose** (`repose-world.slack.com`, `T0CMQ98E0BX`), owned by
accounts@repose.run:

| App | Id | Manifest | Points at |
|---|---|---|---|
| Repose | `app-id.prod` | `manifest.prod.json` | `https://api.repose.run` |
| Repose Dev | `app-id.dev` | `manifest.dev.json` | a cloudflared quick tunnel to a local api |

The manifests are the source of truth. Change one here, then apply it:

```
ops/slack/apply.sh prod                   # update Repose
ops/slack/apply.sh dev https://X.trycloudflare.com   # point Repose Dev at a new tunnel
```

`apply.sh` reads an App Configuration token from
`$SLACK_CONFIG_TOKEN_FILE` (default `~/.repose-slack/cfg_access`). Get one
at api.slack.com/apps, "Your App Configuration Tokens", signed in as
accounts@repose.run; it lasts 12 hours, and `tooling.tokens.rotate` with its
refresh token gives the next one. Slack checks the events URL when a
manifest is saved: `--no-events` leaves the event subscription out, for an
api that does not answer `/v1/slack/events` yet. The prod app was created
that way; after the release that ships the Slack routes, run
`ops/slack/apply.sh prod` once to add `app_uninstalled` and
`tokens_revoked`.

The icon is not in a manifest: upload `icon.png` (1024 px, the logo of I-779 on the light paper) on the app's Basic
Information page.

Credentials (client id, client secret, signing secret) go to the api and
api-grpc Coolify apps as `SLACK_CLIENT_ID`, `SLACK_CLIENT_SECRET` and
`SLACK_SIGNING_SECRET` (`ops/coolify/*.env.example`), never into a file in
the repository. On create, `SLACK_CREDENTIALS_OUT=FILE apply.sh ...` writes
them to FILE (mode 600) for a local api.

## Local proof

The branch's api on kanali, against Postgres in Docker, with the Repose Dev
app's credentials in its environment and `API_PUBLIC_URL` set to the
tunnel; `cmd/fake-logto` signs the dashboard in. `ops/slack/apply.sh dev
URL` after each new tunnel.

## Marketplace

`marketplace.md` holds the listing: copy, scopes and why, privacy and
support. Slack reviews an app for the Marketplace only once it has active
installs in other workspaces.
