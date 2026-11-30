# The control plane on Coolify, as files

Five Coolify resources on the control VM, one per thing, so each deploys on
its own and the three applications get rolling deploys (DECISIONS I-87):

| resource | type | from | env |
| --- | --- | --- | --- |
| `repose-postgres` | Service (Docker Compose, pasted) | `postgres/docker-compose.yml` | `POSTGRES_PASSWORD`; backups are the owner's, on its Backups tab |
| `api` | Dockerfile application, `cmd/api/Dockerfile`, context `/` | this repo, `main` | `api.env.example` |
| `api-grpc` | Dockerfile application, same Dockerfile | this repo, `main` | `api-grpc.env.example` |
| `web` | Dockerfile application, `apps/web/Dockerfile`, context `/` | this repo, `main` | `web.env.example` |
| `connector-proxy` | Dockerfile application, `cmd/connector-proxy/Dockerfile`, context `/` | this repo, `main` | `connector-proxy.env.example` |

`docs/ops/coolify.md` is the order of operations around them.

## Postgres

The compose file is Postgres alone. Add it as a Coolify **Service** (Add
resource -> Docker Compose Empty, paste the file): Coolify recognises the
postgres image inside a Service and gives it a Backups tab, which is
where the owner sets the schedule and destination (I-112). Turn **Connect to
predefined network** **off** for it (Configuration -> Advanced): the file
joins the shared `coolify` network itself, so the service name
`repose-postgres` is registered there and is the `DATABASE_URL` host. The
toggle instead connects the container after `compose up`, which registers
only the container name (`docs/ops/coolify.md`, fact 11). Do not rename the
service. Its one value is `POSTGRES_PASSWORD`,
a project-level shared variable, so the api apps reference the same one as
`PGPASSWORD={{project.POSTGRES_PASSWORD}}`, on its own line: Coolify only
resolves a reference that is a variable's whole value, so the password is
not embedded in `DATABASE_URL`; pgx takes it from `PGPASSWORD`.

Coolify's DNS validation must be off (Settings -> Advanced): it compares each
domain with the server's tailnet address, not the public IP the proxy serves
on (`docs/ops/coolify.md`, fact 10).

## The three applications

Each is Coolify "Dockerfile" build pack from this repository with base
directory `/` and the Dockerfile path above. Paste the matching env file
into the app's Environment (developer view) and fill the blanks.
Applications sit on the server's `coolify` network by default, where
`repose-postgres` answers because the compose file joins that network; if
the `DATABASE_URL` host lookup fails, `docker inspect` the Postgres
container's aliases on `coolify` (`RUNBOOK.md` "api cannot resolve
repose-postgres").

- `api`: domains `https://api.repose.run:8080` and, while the old name
  keeps answering, `https://api.repose.herakraft.co:8080`; **no port
  mappings at all**, and see "The api's metrics" below for why its 9103
  is not published; **no pre-deploy command**
  (the api migrates itself at start and creates the CA on first start,
  I-90); Coolify's own health check **off** so the
  image's `HEALTHCHECK` (`api -healthcheck`) drives the rolling deploy (the
  image is distroless, so Coolify's curl-based check cannot run in it).
- `api-grpc`: no domain; port mappings `8443:8443`, `8444:8444`,
  `10.255.255.1:8448:8448` (the connector proxy's pulls,
  `API_CONNECTOR_PROXY_LISTEN`, WireGuard address only),
  `10.255.255.1:9104:9103` (Configuration -> Network, "Ports Mappings"; a
  Dockerfile application publishes nothing until they are set); Coolify's
  health check **off** (same reason). The control NSG never opens
  these ports on the public IP. Docker publishes 8443 and 8444 on every
  address, so they are reached on two private ones (DECISIONS I-92): hosts
  dial the VNet address (`control_private_ip`, `10.200.3.4`) because a host
  registers before it has a tunnel, and the edge dials the WireGuard address
  `10.255.255.1`. Both are mTLS. The metrics port is plain HTTP, so it is
  published on the WireGuard address alone, where only the monitoring peer
  scrapes it (DECISIONS I-174; the 2026-09-21 review's M5-4 found
  `0.0.0.0:9104` open to the edge and hosts). **The WireGuard address is
  the only interface 9103 is ever published on**: a mapping without the
  `10.255.255.1:` prefix is a regression, whatever else changes. Docker cannot publish on an
  address that does not exist yet, so the VM starts Docker after
  `wg-quick@wg0` (`/etc/systemd/system/docker.service.d/10-repose-wg.conf`,
  written by cloud-init; on a VM older than that, write it by hand, below). `GRPC_SERVER_NAMES` therefore lists all three names,
  `api.repose.herakraft.co,10.255.255.1,10.200.3.4` (the IPs become IP
  SANs), so the gateway and hostd verify the certificate the app issues
  from the api's CA at start without a server-name override; hosts also
  pass `apiServerName = api.repose.herakraft.co`. That first name keeps the
  old domain after the move to repose.run, because changing it reissues the
  internal certificate and needs a switch of every host and the edge in the
  same window (DECISIONS I-1156).
- `web`: domains `https://repose.run:3000`, `https://www.repose.run:3000`
  (redirected to the first) and, while the old name keeps answering,
  `https://repose.herakraft.co:3000`; health check path
  `/healthz`, port 3000.

Required before anything serves: `LOGTO_M2M_CLIENT_ID/SECRET` (the
`repose-api` M2M application in Logto, Management API role),
`PUBLIC_LOGTO_APP_ID` (the `repose-web` SPA), `AZURE_TENANT_ID`,
`AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET` (the api's Entra app registration,
`docs/ops/AZURE-SETUP.md`). Empty until turned on: `RESEND_API_KEY`,
`POLAR_*` (the block `ops/polar/bootstrap.sh` prints, DECISIONS I-604),
`OTEL_EXPORTER_OTLP_ENDPOINT`. The web application needs no Polar value:
the api answers the checkout's URL (I-182, I-604).

## connector-proxy

The connector proxy (DECISIONS I-1836) adds a connector's credential to
a guest's request and holds the one key seed that opens every sealed
credential. It is its own application so that seed is in one process's
memory, never the api's.

- **Ports**: `10.200.3.4:8446:8446` (fleet hosts dial the VNet address),
  `10.255.255.1:8446:8446` (a host the customer owns comes through the
  edge's hub), `10.255.255.1:9105:9105` (metrics, plain HTTP, the
  WireGuard address alone as for api-grpc's 9103). A mapping of 8446
  without an address is a regression: the public IP never carries it.
  The control NSG opens no 8446.
- **No swap, no core dumps**: Resource limits, maximum swap equal to
  maximum memory (256m each), and custom Docker options
  `--ulimit core=0`. The binary also sets the core limit to 0 and makes
  itself undumpable at start, so a resource that drifts still dumps
  nothing.
- **Coolify's health check off**; the image's `HEALTHCHECK` probes the
  loopback health listener, which answers once the key is unwrapped.
- **The api side**: `api-grpc` sets `API_CONNECTOR_PROXY_LISTEN=:8448`
  and maps `10.255.255.1:8448:8448`; the proxy's
  `CONNECTOR_PROXY_API_URL` is `https://10.255.255.1:8448`. That listener
  takes the proxy's certificate (CN `connector-proxy`) and nothing else;
  the gateway's `/internal` on 8444 refuses it, and a proxy pointed there
  stops at start naming the URL. Both `api` and `api-grpc` set
  `CONNECTOR_PROXY_URL=https://10.200.3.4:8446` and the `OIDC_*`,
  `CONNECTORS_GATE` and `AWS_STS_ENDPOINT` lines of their env files.
- **Deploy order**: after `api-grpc`, whose `/internal/connector-proxy/*`
  routes the proxy reads its key rows and lists from. Until they answer,
  the proxy retries every 5 s and serves nothing.
- **First start** (the key ceremony, proposal §17 item 3): with
  `CONNECTOR_PROXY_ROOT_KEY` empty and no key row, the proxy makes a seed,
  wraps it with `connector-wrap`, posts the row and prints
  `pin CONNECTOR_PROXY_ROOT_KEY=sha256:...`. Set that value and redeploy.
  A start with key rows and no pin refuses and prints the fingerprint to
  pin, so the api can never hand the proxy a key of its own.
- **Rotation**: `POST /v1/rotate` from the api makes a chained key; the
  api reseals every parent and derives new children within 12 h. Then
  append the new fingerprint to `CONNECTOR_PROXY_ROOT_KEY`
  (comma-separated, oldest first) and redeploy, and only then retire the
  old row. The newest pin is the anchor: from then on the old key opens
  nothing, and hiding or retiring the new row cannot roll the proxy back
  to the old one (DECISIONS I-1840). Until the new pin is set, a rollback
  to the old key is possible, so set it as soon as the reseal is done.

## The api's metrics

`API_METRICS_LISTEN=:9103` serves 57 `repose_*` series inside the `api`
container. The application publishes no host port and cannot: a
published port stops the old and the new container coexisting, so
Coolify could not roll the app, which is the constraint that made
`api-grpc` a separate application in the first place (DECISIONS I-2).
`api-grpc` carries `9104:9103` because it is the app that accepts
stop-then-start.

The proxy already in front of the api serves `/metrics` from the same
container port. **Paste this into the `api` app's Configuration ->
Advanced -> Custom labels** (DECISIONS I-133):

```
traefik.enable=true
traefik.http.routers.api-metrics.rule=Host(`api.repose.herakraft.co`) && Path(`/metrics`)
traefik.http.routers.api-metrics.entryPoints=https
traefik.http.routers.api-metrics.tls=true
traefik.http.routers.api-metrics.tls.certresolver=letsencrypt
traefik.http.routers.api-metrics.service=api-metrics
traefik.http.routers.api-metrics.middlewares=api-metrics-allow
traefik.http.services.api-metrics.loadbalancer.server.port=9103
traefik.http.middlewares.api-metrics-allow.ipallowlist.sourcerange=10.255.0.0/16,10.200.0.0/16
```

Three things about it that are easy to get wrong:

1. **The router matches on the `Host` header**, so a scrape aimed at
   `10.255.255.1:443` does not match it; the header would be the
   address. The monitoring server resolves `api.repose.herakraft.co` to
   the control VM's WireGuard address with one `/etc/hosts` line and
   scrapes the name, which keeps the header, the SNI and the
   certificate all correct
   (`ops/prometheus/wireguard-peer.conf`, step 4). The name here stays
   `api.repose.herakraft.co` after the move to repose.run: it is resolved
   by that one `/etc/hosts` line, never by DNS, and it is the name on the
   internal certificate (DECISIONS I-1156).
2. **The allow-list is the only thing keeping `/metrics` off the
   internet**, since the router is on the public entry point, and it
   matches the source address *Traefik sees*. Over WireGuard that should
   be the monitoring peer's `10.255.0.x`; check it once with a real
   request, because a wrong allow-list fails silent and open. `curl https://api.repose.herakraft.co/metrics`
   from anywhere else must answer 403.
3. **It is a label edited in a UI**, which is the class of thing I-87
   otherwise keeps in files. It lives here so the file is still the
   source of truth even though the paste is manual; a label that drifts
   from this block is a bug in the deployment.

## Two owner steps on the control VM (I-174)

Both are Coolify- or VM-side and cannot be applied from this repository.

1. **api-grpc's metrics port on the tunnel only.** On a VM that predates
   the cloud-init drop-in, first make Docker wait for the tunnel, or a
   reboot that starts Docker before `wg0` leaves api-grpc (and with it
   8443) unable to start:

   ```
   mkdir -p /etc/systemd/system/docker.service.d
   printf '[Unit]\nAfter=wg-quick@wg0.service\nWants=wg-quick@wg0.service\n' \
     > /etc/systemd/system/docker.service.d/10-repose-wg.conf
   systemctl daemon-reload
   ```

   Then change api-grpc's mapping `9104:9103` to `10.255.255.1:9104:9103`
   and redeploy it. Check: `ss -tlnp | grep 9104` shows
   `10.255.255.1:9104` only; `curl -m3 http://10.200.3.4:9104/metrics`
   from the edge fails; the monitoring server's `repose-api-grpc` target
   stays `up`.

2. **Traefik's `8080` mapping.** `coolify-proxy` publishes `0.0.0.0:8080`
   with nothing listening behind it (`--api.insecure=false`; review M5-5).
   In Coolify: Servers -> the server -> Proxy -> Configuration, delete the
   line `- '8080:8080'` under `ports`, save, and restart the proxy. The
   dashboard, if it is ever wanted, goes behind a router on 443 with an
   allow-list, never a published port. Check: `ss -tlnp | grep ':8080 '`
   prints nothing.

## Backups

Coolify's, on the Postgres service's Backups tab, against a destination
the owner configures in their own Coolify. Nothing on this side is
involved: no bucket, no token, no check, no rehearsal script and no alert
(`docs/DECISIONS.md` I-112). A backup or restore question is answered in
Coolify.

Read this before a restore rather than during one:
`docs/ops/coolify.md`, "The instance's .env is half any backup".
