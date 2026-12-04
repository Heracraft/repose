# Connector proxy: api ⇄ proxy, hostd ⇄ proxy

The connector proxy adds a credential the guest must not hold to a
request a guest's agent makes through a connector (DECISIONS I-1836,
I-1838, I-1840). It runs on the control VM as its own container
(`cmd/connector-proxy`), port 8446 on the VNet and WireGuard addresses
only. It holds one key seed in memory and no credential table. The design
is `docs/proposals/2026-11-30-connectors.md` §4 to §6; the Go types of
this contract are `internal/connproxyclient` (wire) and
`internal/connectors` (payloads); the fake is `internal/fakes/connproxy`.

## Transport and callers

HTTP/2 over mutual TLS. The proxy's server certificate and both clients'
certificates come from the api's CA. The proxy tells callers apart by the
leaf's common name, as `pki.RequireClientName` does:

| Caller | Common name | May call |
|---|---|---|
| the api | `connector-api` | the management routes (`/v1/...`) |
| a host | the host's id, a UUID, as hostmgr issues it | the request path (`/r/...`) |
| anyone else | | nothing: `403 forbidden` |

The proxy calls the api with its own certificate, common name
`connector-proxy`, on the three internal routes below.

Every body is JSON. A sealed value is the standard base64 of a NaCl
sealed box, carried as a JSON string. Every error is
`{"error": code, "message": text}`.

## Payload

Sealed with `box.SealAnonymous` (X25519, XSalsa20-Poly1305) to the
proxy's 32-byte X25519 public key, base64 standard, as the Fly.io
Tokenizer does (`secret.go` `Seal`). Inside, JSON, at most 8 KiB.

**Parent** (`class: parent`): a connector's long-lived credential. The
api seals it at connect (`connectors.SealParent`) and stores it in
`connectors.sealed`. It never reaches a host or a guest. The proxy
accepts a parent only on the management routes.

```json
{"v": 1, "class": "parent", "connector_id": "0193...", "account_id": "...",
 "kind": "coolify", "upstream": "https://dash.example.com",
 "inject": {"header": "Authorization", "fmt": "Bearer %s", "token": "..."},
 "mint": {"viewer": "7", "editor": "8"}}
```

`mint` carries what minting needs (Grafana: the service account id per
scope) and is absent for a static token.

**Child** (`class: child`): what a guest holds for a relayed grant. Only
the proxy makes one, on `/v1/derive` or `/v1/mint`. The proxy accepts a
child only on the request path, and on `/v1/derive` as `child` (a
re-derive around the same credential).

```json
{"v": 1, "class": "child", "sid": "0193...", "connector_id": "0193...",
 "account_id": "...", "project_id": "...", "guest_id": "...",
 "grant_id": "...", "exp": 1764525600,
 "upstream": "https://dash.example.com",
 "inject": {"header": "Authorization", "fmt": "Bearer %s", "token": "..."},
 "sigv4": {"access_key_id": "...", "secret_access_key": "...", "session_token": "...", "region": "us-east-1", "partition": "aws"},
 "kid": "proxy key id", "mac": "base64 HMAC-SHA256"}
```

A child carries either `inject` (header injection) or `sigv4` (short-lived AWS STS credentials for SigV4 signing, I-1936), never both.

- `mac` is HMAC-SHA256 under the proxy's MAC key over the **canonical
  JSON**: the child encoded by `encoding/json` from
  `connectors.Child` with `mac` empty (so omitted), fields in the
  struct's order, no added whitespace (`Child.Canonical`). Only the proxy
  checks it.
- `exp` is at most `now + 12 h` and at most the grant's end.
- `sid` is a new UUIDv7 per child; the api lists revoked `sid`s.
- `grant_id` is the grant the child serves; it is not checked, only
  logged.

## Keys

- **One seed**, 32 random bytes. HKDF-SHA256 (no salt) derives the X25519
  private key with info `repose connector-proxy box v1` and the MAC key
  with info `repose connector-proxy mac v1`, 32 bytes each.
- **Wrapped** by Key Vault key `connector-wrap` (RSA-OAEP-256) in the
  connectors vault. The proxy's app registration has Get and UnwrapKey.
- **Stored wrapped** in `connector_proxy_keys` (db-schema.md). The proxy
  has no database: it reads and posts rows through the api
  (`/internal/connector-proxy/keys`).
- **Chained**: each row but the first carries `chain_mac`, HMAC-SHA256
  under the previous active seed's MAC key over
  `box_public || id || created_at` (id as its 36-character string,
  created_at as 8 bytes big-endian unix seconds). The first row's
  fingerprint (`connectors.Fingerprint`: `sha256:` and the hex of SHA-256
  over the 32 public-key bytes) is pinned in the proxy's env as
  `CONNECTOR_PROXY_ROOT_KEY`. The proxy refuses a row that does not chain
  back to it.
- **First start**: no row, so the proxy makes a seed, wraps it, posts the
  row and prints the fingerprint to pin.
- **Rotation** (`POST /v1/rotate`): a new seed chained to the current
  one. The proxy opens with either key, seals and MACs with the new one.
  The api reseals every parent (`/v1/reseal`) and derives new children
  within 12 h; then the old row keeps only its public half
  (`wrapped_seed` null, `retired_at` set).

## Management routes (api certificate only)

| Route | Request | Answer |
|---|---|---|
| `POST /v1/check` | `{connector_id, kind, parent, checks: [{method, path, need?}], mcp_path?}` | `{ok, code?, status?, failed?, missing?, mcp_cache?}`. Runs each check against the parent's upstream with the credential injected; each must answer 2xx. A check with `need` must answer a JSON object with each of those keys; the first absent one is `missing`, code `missing_permission` (Grafana's permissions map, I-1878). With `mcp_path`, calls `initialize` and `tools/list` there and returns them as `mcp_cache` (`connectors.MCPCache`). `code` on failure: `upstream_auth_failed` (401 or 403), `upstream_unreachable`, `upstream_error` |
| `POST /v1/derive` | `{parent? , child?, sigv4?, binding: {account_id, project_id, guest_id, connector_id, grant_id}, exp}` | `{child, sid, exp, kid}`. Exactly one of `parent`, `child` or `sigv4`. A new child with the parent's (or the earlier child's) upstream and credential, or short-lived AWS STS credentials in `sigv4` (I-1936), bound to `binding`, `exp` capped at now + 12 h |
| `POST /v1/mint` | `{parent, kind, scope, name, seconds_to_live, binding, exp, plaintext?}` | `{handle, child?, sid?, exp?, kid?, token_expires, plaintext_token?}`. Mints a provider child named `name` (`repose-<connector id>-<grant id>-<n>`, `connectors.MintName`) living `seconds_to_live`. Grafana: `POST /api/serviceaccounts/<id>/tokens` with the scope's service account id from the parent's `mint`, or, when `mint` names none for the scope, on `repose-<scope>` (Viewer or Editor role), which the proxy finds or creates with the parent token (I-1878); the handle is the token's id; the answer carries the child sealed around the minted token, never the token. Cloudflare: the answer carries the child sealed around the minted token, as Grafana's (I-1886); a narrow `scope` (I-1912) mints Account Resources Read and the read, or read and edit, permissions of each product it names on the account, and DNS on every zone or on each zone it names, whose id a token the proxy makes for it finds (Zone Read on every zone, five minutes, named `<name>-zones`, deleted after); a zone the account lacks is `bad_request`; `plaintext: true` (only the api's 5-minute connect-check child, which lists the MCP server's tools) returns the token instead. `unsupported` for a kind with no mint |
| `POST /v1/revoke` | `{parent, kind, handles}` | `{revoked, failed?: [{handle, code}]}`. A handle the provider no longer has counts as revoked |
| `POST /v1/sweep` | `{parent, kind, prefix}` | `{children: [{handle, name, expires?}]}`: every provider child whose name starts with `prefix`, which the api sends as `repose-<connector id>-` so one connector's sweep never lists another's tokens on shared service accounts. The api revokes each with no live row, except a live grant's latest mint in its first ten minutes |
| `POST /v1/reseal` | `{parent}` | `{parent, kid}`: the parent opened with any key and sealed to the active one |
| `POST /v1/rotate` | `{}` | `{kid, box_public}` |
| `GET /v1/health` | | `{kid, box_public, fresh, state_age_ms}` |

Management errors: `bad_request` (400), `bad_seal` (400: does not open, or
the wrong class), `unsupported` (400), `keys_unavailable` (503: no key
unwrapped yet), and the check codes above on `/v1/mint` and `/v1/revoke`
(502). The api's client (`connproxyclient.Client`) reads a refused
connection, a reset, a timeout and a 502/503/504 without a body it knows
as `ErrUnreachable`: a guest start never waits on it.

## The request path (host certificate only)

`<METHOD> /r/<connector id>/<path>`, with:

- `Repose-Sealed: <child>`, added by guestd from
  `/run/repose/connectors/<name>/sealed`.
- `Repose-AWS-Target: <region>/<service>`, added by guestd for an AWS
  connector from the caller's dummy SigV4 `Authorization` header before
  stripping `Authorization` (I-1936).
- `Repose-Source: guest=<guest_id>`, added by hostd from the vsock socket
  the request came in on, after it dropped any `Repose-Source` the guest
  sent.

The proxy checks, in order, and answers the first failure:

1. The client certificate is a host's; it names the host id.
2. **Freshness**: its copy of `/internal/connector-proxy/state` is less
   than 30 s old; otherwise `proxy_unreachable`, failing closed.
3. `Repose-Source`'s guest is placed on that host by the state's
   placements (`wrong_guest`).
4. `Repose-Sealed` opens with the active or the previous key
   (`bad_seal`), and is a child.
5. Its `mac` verifies under the key that made it (`bad_mac`).
6. `guest_id` equals the source guest (`wrong_guest`), `connector_id`
   equals the path's, `exp` is in the future (`expired`), `sid` is not
   revoked (`revoked`).
7. The upstream is the child's `upstream`, a base URL (`https://host[:port][/path]`,
   the connector's address as the owner entered it); the request's path is
   appended to it. The guest never names a host. Two exceptions, fixed in
   code: a child sealed with `https://api.cloudflare.com` sends `/mcp`
   (and below it) to `https://mcp.cloudflare.com` (`connectors.RelayOrigin`,
   I-1886); a `sigv4` child sends `/mcp` (and below it) to
   `https://aws-mcp.<region>.api.aws` and any other path to the validated
   AWS service host named by `Repose-AWS-Target` (`connectors.AWSUpstreamHost`,
   I-1936).
8. The dial goes through `internal/api/notify/egress.go`'s public-only
   dialer (I-444, I-1858), unchanged; no redirect is followed (a 3xx goes
   back as it came); TLS against the public CAs.
9. Every `Authorization`, `Cookie`, `Proxy-*` and `Repose-*` header from
   the guest is dropped (the placeholder `repose-connector` with it). For
   an `inject` child, the child's `inject` header is set to `fmt` with
   `token`; for a `sigv4` child, guest `X-Amz-Date`, `X-Amz-Security-Token`,
   `X-Amz-Content-Sha256`, `X-Amz-Credential`, `X-Amz-Signature` and
   `X-Amz-Signedheaders` headers are also dropped and the proxy signs the
   request with AWS Signature Version 4 using the sealed STS credentials.
10. The answer is rewritten (below) and streamed unbuffered.

A failed check answers the agent-facing error of
`internal/connectors` (`connectors.Message`): `403` with `no_grant`,
`grant_ended` (for `expired` and `revoked`), and `502` with
`proxy_unreachable`, `connector_broken`, `upstream_unreachable`. The log
line carries the check's outcome name (`allowed`, `stale`, `bad_seal`,
`bad_mac`, `revoked`, `expired`, `wrong_guest`, `upstream_401`,
`upstream_error`) and ids, never the path, query, headers or body.

**No OAuth reaches an agent** (DECISIONS I-1850):

- `404` to any path containing `/.well-known/oauth-protected-resource`,
  `/.well-known/oauth-authorization-server` or
  `/.well-known/openid-configuration`, and to `/register`, `/authorize`
  and `/token` at the connector's root (`connectors.OAuthPath`).
- An upstream `401` becomes `502 connector_broken`, and the proxy posts
  `auth_failed` to the api (with the child's `sid`, which names the grant
  through `connector_seals`), at most once a minute per grant. A `401`
  within 2 minutes of a `2xx` with the same grant's credential is that
  path's own refusal (a Grafana data source's): `403 forbidden`,
  `{"error": "forbidden", "message": "<host> refused this request."}`,
  and no event. No `WWW-Authenticate` header ever goes back.

Responses carry the provider's status, headers (less `WWW-Authenticate`,
`Set-Cookie`) and body. Server-sent events stream unbuffered. Request
bodies are capped at 10 MiB.

## The api's internal routes (proxy certificate only)

| Route | Answer |
|---|---|
| `GET /internal/connector-proxy/state` | `{at, revoked_sids: [...], placements: [{guest_id, host_id}], hosts: [{host_id, cert_serials: [current, previous?]}]}` (`connproxyclient.State`). Revoked `sid`s whose child has expired are left out. `hosts` are the hosts neither lost nor retired, each with the decimal serial of its current client certificate and, until the host first uses the new one, the one it replaced; the proxy refuses a host certificate whose serial is not listed. A placement is listed only on such a host. Read from Postgres at every call, so an api restart serves it at once. The proxy pulls it every 5 s |
| `GET /internal/connector-proxy/keys` | `{keys: [KeyRow]}`, newest first (`connproxyclient.KeyRow`: id, box_public, wrapped_seed, chain_mac, kv_key_version, created_at, active_at, retired_at) |
| `POST /internal/connector-proxy/keys` | a `KeyRow`: a new id is stored as given (the api cannot open it). For an id that exists, only `active_at` and `retired_at` change, and a retired row loses `wrapped_seed`; another `box_public` under the same id is `409`. The newest row with `active_at` set and no `retired_at` is the key the api seals new parents to |
| `POST /internal/connector-proxy/events` | one event, or `{events: [...]}`, at most 10,000. `{kind: auth_failed, connector_id, guest_id?, sid?, at}`: the api runs the connector's check with its parent (`/v1/check`) and marks it `broken`, telling the owner once, only when the provider refuses that too; a passing check marks nothing, and so does a check that gets no answer. `{kind: egress, project_id, bytes_in, bytes_out, at}` (I-1864): one project's relayed bytes for the minute `at` falls in, `bytes_out` sent to the provider and `bytes_in` answered; the proxy posts one per project per minute that had traffic, batched; the api adds them into `connector_egress`, which counts toward the project's egress. `204` |

## Fake

`internal/fakes/connproxy`: an httptest server with the management
routes, a real key, a fake provider (a parent token starting `bad` fails
the check with `upstream_auth_failed`; an upstream containing
`unreachable` answers `upstream_unreachable`), counts per route, every
mint and revoke kept, `SetDown`, `FailMintAfter` (the child is made and
the answer lost). It refuses what the proxy refuses on these routes.
