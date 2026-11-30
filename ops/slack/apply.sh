#!/usr/bin/env bash
# apply.sh prod|dev [BASE_URL] [--no-events]
#
# Creates or updates a Repose Slack app from its manifest (DECISIONS I-1800).
# The app id lives in ops/slack/app-id.<which> once created. dev takes the
# tunnel's base URL in place of https://TUNNEL. --no-events leaves out the
# event subscription: Slack checks the events URL when the manifest is
# saved, so the first prod apply runs with it before the api that answers
# that URL is deployed, and again without it after the release.
#
# The app configuration token is read from $SLACK_CONFIG_TOKEN_FILE
# (default ~/.repose-slack/cfg_access) and never printed. On create, Slack
# answers the app's credentials once: with $SLACK_CREDENTIALS_OUT set they
# are written there as SLACK_CLIENT_ID, SLACK_CLIENT_SECRET and
# SLACK_SIGNING_SECRET lines (mode 600), and never printed.
set -euo pipefail
cd "$(dirname "$0")"
which=${1:?prod or dev}; base=${2:-}; noevents=${3:-}
[ "$base" = --no-events ] && { noevents=$base; base=; }
tokfile=${SLACK_CONFIG_TOKEN_FILE:-$HOME/.repose-slack/cfg_access}
m=$(cat "manifest.$which.json")
if [ "$which" = dev ]; then
  [ -n "$base" ] || { echo "dev needs the tunnel's https URL" >&2; exit 2; }
  m=${m//https:\/\/TUNNEL/${base%/}}
fi
[ "$noevents" = --no-events ] && m=$(jq 'del(.settings.event_subscriptions)' <<<"$m")
call() { curl -s "https://slack.com/api/$1" -H "Authorization: Bearer $(cat "$tokfile")" --data-urlencode "manifest=$m" "${@:2}"; }
if [ -f "app-id.$which" ]; then
  r=$(call apps.manifest.update --data-urlencode "app_id=$(cat "app-id.$which")")
else
  r=$(call apps.manifest.create)
  if [ "$(jq -r .ok <<<"$r")" = true ]; then
    jq -jr .app_id <<<"$r" > "app-id.$which"
    if [ -n "${SLACK_CREDENTIALS_OUT:-}" ]; then
      (umask 077; jq -r '"SLACK_CLIENT_ID=\(.credentials.client_id)\nSLACK_CLIENT_SECRET=\(.credentials.client_secret)\nSLACK_SIGNING_SECRET=\(.credentials.signing_secret)"' <<<"$r" > "$SLACK_CREDENTIALS_OUT")
    fi
  fi
fi
jq -c '{ok, error, app_id, errors}' <<<"$r"
[ "$(jq -r .ok <<<"$r")" = true ]
