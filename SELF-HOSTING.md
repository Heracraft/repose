# Self-hosting the control plane

> **Untested.** This repository holds the full production stack, and we run repose.run from this tree. We have not packaged a one-command Docker Compose setup or run a standalone self-hosted install test, so expect rough edges.

To run sandboxes on your own Linux servers or Mac minis without operating a control plane, use the Own hardware plan at [repose.run](https://repose.run) ($10/month for any number of hosts, 14 days free with no card).

## Components

Build all three Docker images from the repository root (`.`).

1. **PostgreSQL 16+**: database for `cmd/api`. Migrations live in `internal/db/migrations/`. `api` runs pending migrations at startup by default; set `API_MIGRATE=0` to skip them and run `repose-admin db migrate`.
2. **`cmd/api`** (`cmd/api/Dockerfile`): builds `api` and `repose-admin` (`docker build -f cmd/api/Dockerfile -t repose-api .`). `API_MODE` picks `all` (default), `http`, or `grpc`. In `all` mode, `api` serves HTTP on `:8080` (`API_LISTEN`), host gRPC mTLS on `:8443` (`API_GRPC_LISTEN`), gateway `/internal` mTLS on `:8444` (`API_INTERNAL_LISTEN`), an optional connector-proxy mTLS listener (`API_CONNECTOR_PROXY_LISTEN`), and metrics on `:9103` (`API_METRICS_LISTEN`, or `off`).
3. **`cmd/connector-proxy`** (`cmd/connector-proxy/Dockerfile`): build with `docker build -f cmd/connector-proxy/Dockerfile -t repose-connector-proxy .`. Relays connector traffic over mTLS on `:8446` (`CONNECTOR_PROXY_LISTEN`, serving both hosts and `api` management calls) so provider credentials stay off guest machines, and serves a loopback HTTP healthcheck on `127.0.0.1:8447` (`CONNECTOR_PROXY_HEALTH_LISTEN`).
4. **`cmd/gateway`**: SSH certificate gateway (`:22`), WireGuard hub, and optional `:443` webhook and preview edge proxy. Build the Go binary with `go build ./cmd/gateway` and run `gateway serve` alongside `gateway wgsync` (a separate process holding `CAP_NET_ADMIN`), or deploy on NixOS using `nix/edge/default.nix`.
5. **`apps/web`** (`apps/web/Dockerfile`): SvelteKit dashboard and docs (`docker build -f apps/web/Dockerfile -t repose-web .`), listening on `:3000`. Reads `PUBLIC_API_URL`, `PUBLIC_API_RESOURCE` (defaults to `PUBLIC_API_URL` without `/v1`), `PUBLIC_LOGTO_ENDPOINT`, and `PUBLIC_LOGTO_APP_ID` at runtime (see `apps/web/.env.example`).
6. **Hosts (`cmd/hostd`)**: bare-metal Linux x86_64 (`ops/install-host-x86.sh`) or Apple Silicon macOS (`repose host add`).

## Key environment variables

### `cmd/api`

Read `internal/api/app/config.go` and `internal/billing/config.go` for the full list.

- `DATABASE_URL`: Postgres connection string (required).
- `API_MIGRATE`: runs SQL migrations at startup by default. Set `API_MIGRATE=0` to turn off startup migrations.
- `BILLING_ENFORCE=false`: turns off Polar plan and seat enforcement, letting you start machines without `POLAR_ACCESS_TOKEN` or a Polar subscription.
- `KEY_BACKEND`: wrapping key backend for tenant secrets and the platform CA. Pick `aws-kms` (`KEY_KMS_KEY_ID` and `AWS_REGION`), `azure-kv` (`KEYVAULT_URL` and optional `KEYVAULT_KEY_NAME`), or `file` (`KEY_FILE_DIR`, storing DEK keys in `<KEY_FILE_DIR>/dek`; initialize with `repose-admin keys init --dir <KEY_FILE_DIR>` or set `KEY_FILE_AUTO_INIT=1`). Setting `KEYVAULT_URL` without `KEY_BACKEND` selects `azure-kv`.
- `REPOSE_DEV=1`: local development mode with an in-memory key vault and an in-memory OIDC signer. Secrets and the platform CA live in RAM and vanish on restart; use `KEY_BACKEND=file` for persistent local keys without cloud KMS.
- `PARK_KEY_BACKEND`: optional wrapping key backend for fleet host park and freeze images (`aws-kms` with `PARK_KMS_KEY_ID`, `azure-kv` with `KEYVAULT_URL`, or `file` with `PARK_KEY_FILE_DIR` or `<KEY_FILE_DIR>/park`).
- `OIDC_KEY_BACKEND`: optional signing key backend for the connector OIDC issuer (`aws-kms` with `OIDC_KMS_KEY_ID`, `azure-kv` with `OIDC_KEYVAULT_URL` and optional `OIDC_KEY_NAME`, or `file` using `<KEY_FILE_DIR>/oidc`).
- `SNAPSHOT_BACKEND`: optional snapshot object store (`s3` with `SNAPSHOT_S3_BUCKET`, `SNAPSHOT_S3_REGION`, and optional `SNAPSHOT_S3_ENDPOINT`; or `azure` with `BLOB_ACCOUNT_URL` and `BLOB_CONTAINER`).
- `LOGTO_ISSUER`, `LOGTO_M2M_CLIENT_ID`, `LOGTO_M2M_CLIENT_SECRET`, `API_RESOURCE`: Logto base URL (without `/oidc`), Logto Management API M2M credentials (required in `http` and `all` modes outside `REPOSE_DEV=1`, since `api` queries Logto's Management API on first sign-in), and the JWT audience (`API_RESOURCE`, matching `PUBLIC_API_RESOURCE` on `apps/web`).
- `API_PUBLIC_URL`, `DASHBOARD_URL`, `GATEWAY_HOST`, `GATEWAY_PORT`: public origins for the API, dashboard, and SSH gateway (`GATEWAY_PORT` defaults to `22`).
- `GRPC_SERVER_NAMES`: comma-separated hostnames and IPs for the self-issued gRPC and `/internal` server certificate (required in `grpc` and `all` modes unless you pass `GRPC_SERVER_CERT` and `GRPC_SERVER_KEY` or set `REPOSE_DEV=1`).
- `CONNECTOR_PROXY_URL`, `API_CONNECTOR_PROXY_LISTEN`: management URL for `cmd/connector-proxy` (for example `https://<proxy-addr>:8446`) and the mTLS listener on `api` (for example `:8448`, in `grpc` or `all` mode) that `cmd/connector-proxy` pulls state and keys from.

### `cmd/connector-proxy`

Read `cmd/connector-proxy/main.go` for the full list.

- `CONNECTOR_PROXY_API_URL`: URL of `api`'s `API_CONNECTOR_PROXY_LISTEN` listener (the gateway `/internal` listener on `:8444` rejects the proxy certificate).
- `CONNECTOR_PROXY_CA`, `CONNECTOR_PROXY_CERT`, `CONNECTOR_PROXY_KEY`, `CONNECTOR_PROXY_CLIENT_CERT`, `CONNECTOR_PROXY_CLIENT_KEY`: PEM certificates signed by the platform CA (each accepts a `*_FILE` path). Issue them with `repose-admin ca show`, `repose-admin ca sign-server`, and `repose-admin ca sign-client --name connector-proxy`.
- `CONNECTOR_PROXY_KEY_BACKEND`: seed wrapping key backend. Pick `aws-kms` (`CONNECTOR_PROXY_KMS_KEY_ID` and `AWS_REGION`), `azure-kv` (`CONNECTOR_PROXY_KEYVAULT_URL` and optional `CONNECTOR_PROXY_WRAP_KEY`), or `file` (`CONNECTOR_PROXY_KEY_FILE_DIR`, pointed at an isolated `connector/` directory such as `<KEY_FILE_DIR>/connector`).
- `CONNECTOR_PROXY_ROOT_KEY`: leave unset on first boot, then pin the `sha256:...` fingerprint `connector-proxy` prints to stdout and restart.

### `cmd/gateway`

Read `cmd/gateway/config.go`, `cmd/gateway/serve.go`, and `cmd/gateway/wgsync.go` for the full list.

- `API_URL`, `API_CA`, `GATEWAY_CLIENT_CERT`, `GATEWAY_CLIENT_KEY`: `api`'s `/internal` URL (`https://<api-addr>:8444`), platform CA file, and gateway client certificate.
- `HOST_KEY`, `HOST_CERT`: SSH host private key (required) and optional Host-CA certificate for `gateway serve`.
- `WG_INTERFACE`, `WG_STATIC_PEERS`: WireGuard interface name (default `wg0`) and comma-separated static peer public keys for `gateway wgsync`.

## Adding a host

Start `api` to run migrations and initialize the platform CA, then register the edge WireGuard hub and generate `gateway.crt` and `gateway.key` for `cmd/gateway`:

```sh
repose-admin edge init --endpoint <edge-host>:51820 --pubkey <edge-wg-pubkey> --out /path/to/gateway-certs
```

Start `gateway`, then mint a join bundle for a fleet host (or run `repose host add` for an account-owned host):

```sh
repose-admin hosts add --name host-01 --provider metal
```

Save the printed bundle to a `0600` file on the host and save the X.509 CA block from `repose-admin ca show` as `api-ca.pem`. On bare-metal Linux (Ubuntu 24.04+ or Debian 12+, x86_64, systemd, `/dev/kvm`), run `ops/install-host-x86.sh`:

```sh
sudo bash ops/install-host-x86.sh --fleet --provider metal \
  --api <api-wg-ip>:8443 --api-server-name <grpc-server-name> \
  --api-ca /path/to/api-ca.pem --join-file /path/to/join-bundle
```

Omit `--fleet` and `--provider` for an account-owned host.
