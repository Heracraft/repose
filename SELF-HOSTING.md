# Self-hosting the control plane

> **Untested.** Every component is in this repository, and the full stack runs in production from this tree, but we have not packaged a one-command self-hosting setup yet. Expect rough edges. If you want to stand this up today, point a coding agent at this file and the repository.

If you only want sandboxes on your own Linux servers or Mac minis without operating a control plane, use the Own hardware plan at [repose.run](https://repose.run) ($10/month for any number of hosts, 14 days free with no card).

## Components

1. **PostgreSQL 16+**: database for `api`. Migrations live in `internal/api/store/migrations/` and run on startup when `API_MIGRATE=1`.
2. **`cmd/api`** (`Dockerfile.api`): HTTP API (`:8080`) and host gRPC server (`:8443`, mTLS with the host CA).
3. **`cmd/connector-proxy`** (`Dockerfile.connector-proxy`): relays connector traffic (`:8446` mTLS for hosts, `:8447` mTLS for `api`) so provider credentials stay off guest machines.
4. **`cmd/gateway`** (`nix/edge/`): SSH certificate gateway, WireGuard hub connecting hosts to the control plane, and preview/webhook edge proxy.
5. **`apps/web`** (`Dockerfile.web`): SvelteKit dashboard and docs.
6. **Hosts (`cmd/hostd`)**: bare-metal Linux x86_64 (`ops/install-host-x86.sh`) or Apple Silicon macOS (`repose host add`).

## Key environment variables

Check `cmd/api/main.go`, `cmd/connector-proxy/main.go`, and `cmd/gateway/main.go` for the full flag and environment list. The main ones for `cmd/api`:

- `DATABASE_URL`: Postgres connection string.
- `API_MIGRATE=1`: run SQL migrations at startup.
- `BILLING_ENFORCE=false`: disable Stripe plan and seat enforcement.
- `REPOSE_DEV=1` or `KEYVAULT_URL`: `api` wraps tenant secrets and connector tokens with Azure Key Vault when `KEYVAULT_URL` is set, or a local key in dev mode.
- `LOGTO_ISSUER`, `LOGTO_CLIENT_ID`, `LOGTO_AUDIENCE`: OIDC provider for user login (Logto or any standard OIDC issuer).
- `PUBLIC_BASE_URL`, `GATEWAY_HOST`: public URLs for the dashboard and SSH gateway.
- `CONNECTOR_PROXY_ADDR`, `CONNECTOR_PROXY_CA`: mTLS address and CA for `cmd/connector-proxy`.

## Adding a host

Build `cmd/repose-admin` or use `repose host add` once `api` and `gateway` are up:

```sh
repose-admin hosts add --name host-01 --api-addr <gateway-wg-ip>:8443
```

On a bare-metal Linux host (Ubuntu 24.04+ or Debian 12+, x86_64, `/dev/kvm`), run `ops/install-host-x86.sh` with `--api`, `--api-server-name`, `--api-ca`, and `--join-file`.
