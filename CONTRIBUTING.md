# Contributing to repose

Thanks for helping improve repose. All contributions fall under the Apache License 2.0 (see [LICENSE](LICENSE)).

## Good places to contribute

- **Connectors (`internal/connectors/`, `internal/connproxy/`):** new provider definitions, narrow scopes, and proxy signing/minting support.
- **Notification channels (`internal/api/notify/`):** new outbound alert and approval channels using the public-address dialer.
- **Agent wrappers and hooks (`cmd/repose-hook/`, `internal/guestd/`, `images/guest/`):** agent state detection, hooks, and guest image updates.
- **CLI and host substrate (`cmd/repose/`, `cmd/hostd/`, `ops/install-host-x86.sh`):** editor integrations, Linux distro support, and macOS `Virtualization.framework` improvements.

## Building and testing

Requirements: Go 1.26+, Node 22+, `pnpm`, and Postgres (for `internal/api` tests).

```sh
# Build all Go binaries
go build ./...

# Run Go unit tests
go test ./internal/connectors/... ./internal/connproxy/... ./internal/guestd/... ./internal/mcpshim/... ./internal/mcpreg/...

# Build the dashboard and docs
pnpm install --frozen-lockfile
pnpm --filter web build
```

## Pull requests

Keep pull requests focused on one change, include tests for behaviour you add or fix, and update user-facing docs in `apps/web/src/content/docs/` when a command, flag, or feature changes.
