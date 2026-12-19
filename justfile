# Common tasks. Run inside `nix develop ./nix`.

default:
    @just --list

build:
    go build ./...

test:
    go test ./...

lint:
    go vet ./... && golangci-lint run ./... && buf lint

proto:
    buf generate

check-nix:
    nix flake check ./nix

# The edge ruleset's snapshot (nix/edge/tests/ruleset.golden, DECISIONS
# I-1368): rules only, comments and blank lines out. Run it after a
# deliberate change to nix/edge; `nix build ./nix#checks.x86_64-linux.edge-ruleset-snapshot`
# shows the diff a forgotten run leaves.
edge-ruleset-golden:
    nix eval --raw ./nix#nixosConfigurations.edge.config.networking.nftables.ruleset | grep -v '^[[:space:]]*#' | sed '/^[[:space:]]*$/d' > nix/edge/tests/ruleset.golden

# --- observability (docs/workstreams/10-observability.md) ------------------

# Alert rules, their promtool tests, the dashboards and their queries.
obs-check *ARGS:
    ops/check.sh {{ARGS}}

# The §5 event list against the source: every event, with its call sites, and
# a failure for any event a built component does not emit.
obs-events:
    go test ./internal/obs -run TestEventsEmitted -v

# Rewrite ops/dashboards/*.json from ops/dashboards/gen.py.
dashboards:
    python3 ops/dashboards/gen.py

# Loki, Prometheus, Grafana and Postgres locally, with plausible metrics and
# a database full of synthetic samples. Grafana answers on this machine's
# Tailscale address, port 3000 (folder "repose").
obs-dev:
    docker compose -f ops/dev/docker-compose.yml up -d
    @echo "grafana:    http://$(tailscale ip -4 | head -1):3000"
    @echo "prometheus: http://$(tailscale ip -4 | head -1):9090"
    @echo "metrics:    go run ./ops/dev/seedmetrics"
    @echo "logs:       ops/dev/seedlogs.sh"
    @echo "postgres:   ops/dev/pgcheck.sh"

obs-dev-down:
    docker compose -f ops/dev/docker-compose.yml down -v

# Fast pre-push check (~10s, no Nix or Postgres required, DECISIONS I-1456).
fast-check:
    python3 ops/dev/decisions-index.py --check
    python3 ops/dev/docs-ahead-of-cli --selftest
    go vet ./...
    GOOS=darwin GOARCH=arm64 go build ./cmd/repose
    go test ./internal/cli -run 'TestDocs|TestEvery|TestSuccessOutputNamesNoCommand|TestCLIReassures|AgentGuide' ./test/domain

# The test half of CI, run by the conductor on a batch (DECISIONS I-2052).
full-suite *ARGS:
    ops/dev/full-suite {{ARGS}}

# The greps docs/CHECKLIST.md asks for before calling anything done.
done-check paths="cmd internal":
    @echo "-- unhandled errors / panics --"; rg -n '_ = err|panic\(' {{paths}} || true
    @echo "-- leftovers --"; rg -n 'TODO|FIXME|XXX|not implemented' {{paths}} || true
    @echo "-- help nobody asked for (DECISIONS I-484, I-485) --"
    # TestDocs*, TestEvery* and AgentGuide are here because they were not,
    # and a docs page shipped `repose host add --join -` past its author's
    # done-check on 2026-11-20. The filter named only the two copy tests,
    # so the agreement between the CLI, its pages and the agent guide was
    # run by nothing anyone runs before saying done.
    go test ./internal/cli -run 'TestDocs|TestEvery|TestSuccessOutputNamesNoCommand|TestCLIReassures|AgentGuide' -count=1
    cd apps/web && pnpm exec vitest run src/lib/docs.test.ts src/lib/copy.test.ts src/lib/workspace/ui-guardrails.test.ts

# --- dashboard -------------------------------------------------------------

# The dashboard's Vite dev server against the live api and Logto, behind
# `tailscale serve` so it has HTTPS on this machine's ts.net name: Logto's
# PKCE needs a secure context, which a plain http://100.x address is not
# (DECISIONS I-216). Sign in with GitHub as on the site; every button acts
# on that real account.
web:
    #!/usr/bin/env bash
    set -euo pipefail
    cd apps/web
    [ -e .env ] || cp .env.example .env
    [ -d node_modules ] || pnpm install
    tailscale serve --bg --https=443 http://127.0.0.1:5173 >/dev/null
    host=$(tailscale status --json | python3 -c 'import json,sys; print(json.load(sys.stdin)["Self"]["DNSName"].rstrip("."))')
    echo "Dashboard: https://$host/"
    pnpm exec vite dev --host 0.0.0.0 --port 5173 --strictPort

# --- desktop ---------------------------------------------------------------

# Real Electron + repose-desktopd + Workspace E2E suite under Xvfb.
desktop-e2e:
    npm --prefix apps/desktop run test:e2e

# Exploratory UX feel probe over CDP (auto-uses isolated cloud profile if present, else stub).
desktop-ux-dogfood *args:
    #!/usr/bin/env bash
    set -euo pipefail
    set -- {{args}}
    profile="${REPOSE_DOGFOOD_PROFILE:-$HOME/.local/state/repose-dogfood-profile}"
    has_mode=0
    has_profile=0
    prev=""
    for arg in "$@"; do
        case "$prev" in
            --profile) profile="$arg" ;;
        esac
        case "$arg" in
            --mode|--mode=*) has_mode=1 ;;
            --profile) has_profile=1 ;;
            --profile=*) has_profile=1; profile="${arg#--profile=}" ;;
        esac
        prev="$arg"
    done
    if [ "$has_mode" -eq 1 ]; then
        exec node apps/desktop/tests/e2e/uxSession.mjs "$@"
    elif [ -f "$profile/.config/repose/credentials.json" ]; then
        if [ "$has_profile" -eq 1 ]; then
            exec node apps/desktop/tests/e2e/uxSession.mjs --mode cloud "$@"
        else
            exec node apps/desktop/tests/e2e/uxSession.mjs --mode cloud --profile "$profile" "$@"
        fi
    else
        exec node apps/desktop/tests/e2e/uxSession.mjs --mode stub "$@"
    fi
