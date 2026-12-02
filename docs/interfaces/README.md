# Interfaces

Contracts between workstreams. A consumer codes against the doc, not against
the producer's current code. A producer that changes a contract updates the
doc in the same commit and keeps the old shape accepted for one release.

| Doc | Between | Fake for consumers |
|---|---|---|
| [grpc-hostd.md](grpc-hostd.md) | api ⇄ hostd | `internal/fakes/hostd` (in-memory host that "runs" guests) |
| [vsock-guestd.md](vsock-guestd.md) | hostd ⇄ guestd | `internal/fakes/guestd` (unix-socket stand-in for vsock) |
| [api.md](api.md) | cli, dashboard, gateway ⇄ api | `internal/fakes/api` (httptest server with canned projects) |
| [db-schema.md](db-schema.md) | api, billing ⇄ Postgres | none; use a real Postgres in tests |
| [ssh-gateway.md](ssh-gateway.md) | cli ⇄ gateway ⇄ guest sshd; api CA | a test CA in `internal/ca/testca` |
| [cli-config.md](cli-config.md) | cli ⇄ user's filesystem | |
| [guest-conventions.md](guest-conventions.md) | guest image ⇄ cli, guestd, hooks | |
| [host-conventions.md](host-conventions.md) | host image ⇄ hostd, infra | |
| [nix-build-contract.md](nix-build-contract.md) | hostd ⇄ the platform flake in `nix/` | |
| [connector-proxy.md](connector-proxy.md) | api, hostd ⇄ connector proxy | `internal/fakes/connproxy` (httptest proxy with a real key and a fake provider) |

Naming rules across all of them: ids are UUIDv7 strings; timestamps are RFC
3339 UTC; sizes are bytes as integers; durations are seconds as integers;
enums are lower_snake strings; the size class enum is `tiny|small|large|xl`; the
guest state enum is `creating|building|starting|running|stopping|stopped|
restoring|destroying|destroyed|error`. `resting` is **not** an eleventh
state (DECISIONS I-818): it is a marker on a guest that is still
`running`, carried beside the state on the wire
(`GuestStatus.resting_at`, `GuestSample.resting`), on the row
(`projects.resting_since`) and in hostd's bbolt record, because the
guest's vCPUs are stopped but its memory, its processes and the minute it
bills are all still there. Its tier, `paused|frozen` (DECISIONS I-1818),
is carried beside it the same way (`GuestSample.resting_tier`,
`meter_samples.resting_tier`, the api's `resting.tier`): frozen is a rest
whose memory is saved to disk, encrypted, and is still not a state. The guest runtime enum is `nix|erofs`
(DECISIONS I-1462): what a project's machine boots, a Nix closure or the
Ubuntu erofs base image, on the row (`projects.guest_runtime`), in the
api's `Project` and as the host feature names in `Hello.features`. The
api's error codes are listed in [api.md](api.md) (the error envelope at
the top; `nix_config_retired` joined it with I-1462); hostd's are in
[grpc-hostd.md](grpc-hostd.md) (`menu_failed` and `nix_unsupported` joined them with I-1458),
and guestd answers `unimplemented` for a request its runtime does not
have (I-1460).

Connectors (DECISIONS I-1834..I-1862) add these enums, named the same in
every contract: connector kind `coolify|grafana|aws|github|cloudflare|azure|gcp`;
connector status `ok|expiring|broken`; method `relay|mint|federate`;
transport `relay|direct|local`; grant state `none|pending|live` on the
wire to a guest and `live|pending|ended` in the api; grant end reason
`expired|revoked|stopped|destroyed|restored|disconnected|replaced`;
`granted_via` `dashboard|link|cli|standing|automatic`; delivery state
`ok|broken|not_on_this_host`. A connector's id is a UUIDv7, its name
`^[a-z][a-z0-9-]{1,31}$`, a seal id (`sid`) a UUIDv7. The question states
`no_connector` and `duplicate` joined the question states with I-1852; the
connector status reason `setup` marks a federated connector that has never
passed its check. The agent-facing
error codes (`no_grant`, `grant_pending`, `connector_broken`,
`grant_ended`, `proxy_unreachable`, `upstream_unreachable`,
`not_on_this_host`) and their texts are in `internal/connectors` and
[connector-proxy.md](connector-proxy.md).
