# Connectors: connect a provider once, every agent can use it (proposal, 2026-11-30)

**Status: proposal, for the owner's rulings and the builders. Docs only;
no product code.** Research and design session `cn-design` for board card
ENG-287, 2026-11-30. It supersedes
`docs/proposals/2026-11-26-integrations.md` where the two differ, and
reuses that file's sections where they still hold (cited as "old §N").
The owner's rulings of 2026-11-30 (ENG-287 comments, 12:49 to 13:09)
override the old proposal. Each item that changes behaviour needs its
`DECISIONS.md` entry (§18; ids I-1834 to I-1864, even, are reserved and
assigned below, and no entry is written yet). Code references are to
branch `connectors` at `4f81b3e1`. The Fly.io Tokenizer was read from its
source, `github.com/superfly/tokenizer` at `b6d819bc` (2026-11-18).
Provider facts were read in the providers' docs on 2026-11-30; each
carries a link, and facts nobody confirmed are marked *unverified*.

## Headline

- **A connector is one provider account, connected once on the
  dashboard for the whole repose account.** Each project's machine can
  then use it under a grant. The name is fixed: connector, `repose
  connectors`. It replaces "integration" for this feature everywhere.
- **The edge holds no credential.** Requests that need a credential go
  to a **connector proxy** on the control plane (the control VM, private,
  behind WireGuard). The path is: agent, `127.0.0.1:9228` in the guest
  (guestd), vsock to hostd, mutual TLS to the proxy, TLS to the provider.
  hostd vouches for which guest sent the request. The edge only routes
  that TLS for a host the customer owns and cannot read it.
- **Sealed tokens, the Tokenizer pattern, from v1.** The guest holds a
  credential sealed to the proxy's public key and cannot open it. The
  proxy holds one private key, unwrapped from Key Vault into memory, and
  no credential table. Postgres holds the connector's long-lived
  credential only as a blob sealed to the proxy, which the api cannot
  open either. §5 names what we take from the Tokenizer's source and what
  we change.
- **No gateway.** Each connector is its own MCP server entry in every
  agent's config, written by the same machinery as the browser servers
  and shown `FROM repose` in `repose mcp ls`. An agent that is already
  running sees a newly connected connector after a restart.
- **MCP first.** Where the provider runs an MCP server that takes a
  token, the connector is that server, reached through the proxy:
  Coolify (`https://<your Coolify>/mcp`), Cloudflare
  (`https://mcp.cloudflare.com/mcp`), GitHub
  (`https://api.githubcopilot.com/mcp/`). Where the server runs in the
  guest, repose starts it pointed at the proxy (Grafana's `mcp-grafana`)
  or gives it federated credentials (AWS's `mcp-proxy-for-aws`, Azure's
  MCP server).
- **Three ways to make the credential, picked per provider.** Federate
  (AWS, Azure, GCP trust repose as an OIDC issuer; nothing is stored),
  mint (GitHub App installation tokens, Grafana service account tokens,
  Cloudflare API tokens; short-lived children of a parent), and a static
  token relayed sealed (Coolify).
- **No agent ever starts its own OAuth.** Through the proxy, a connector
  looks like a server that needs no auth. The proxy and guestd answer 404
  on every OAuth discovery path and never pass a provider 401 or
  `WWW-Authenticate` through.
- **No fourth home.** Sealed parents are ciphertext in Postgres; sealed
  children, minted children and federation tokens are files on the
  guest's tmpfs. The proxy keeps a credential only for the length of one
  request, in memory (§7).
- **Order: the owner's three first.** Stage 1 builds the proxy, the
  sealed tokens and the guest path with Coolify, Grafana and AWS, end to
  end on the owner's account. Stage 2 adds GitHub, Cloudflare, Azure and
  GCP and opens connectors to every account. §16 splits stage 1 into three
  parallel builder slices.

## Summary

| Question | Answer |
|---|---|
| What the owner does | Connects a provider once, under Settings, Connectors: installs repose's GitHub App, pastes a token and a URL, or trusts `https://id.repose.run` in a cloud account |
| What the agent sees | An MCP server per connector (`github`, `coolify`, `grafana`, `aws`, ...), plus the provider's usual env for its CLI where one is needed (`GH_TOKEN`, `AWS_ROLE_ARN` and `AWS_WEB_IDENTITY_TOKEN_FILE`, `CLOUDFLARE_API_TOKEN`) |
| How a machine gets one | A grant: `repose-ask --grant coolify "deploy the fix"`, one tap for a repeat, a dashboard confirm for a first or wider grant, or a standing grant the owner sets for a project |
| Where a request goes | Agent → `http://127.0.0.1:9228/<connector>/...` (guestd) → vsock → hostd → mTLS → connector proxy → provider |
| What the guest holds | Sealed children (unopenable), minted children of an hour or less, federation tokens of an hour, all on tmpfs |
| What Postgres holds | Connector rows, non-secret inputs, sealed parents (opened only by the proxy), grant rows, seal ids |
| What the proxy holds | One key seed in memory; a revocation list and a placement list pulled from the api; no credential |
| What the edge holds | Nothing; it routes an owned host's mTLS to the proxy |
| Stage 1 connectors | Coolify (static, sealed), Grafana (mint, sealed), AWS (federate) |
| Stage 2 connectors | GitHub (mint, App), Cloudflare (mint), Azure and GCP (federate) |
| Out of scope | SaaS MCP servers (Linear, Gmail, Drive), which arrive through the user's own Claude account connectors; Anthropic hosts (never relayed, old §8.4) |
| New decisions | 16, I-1834 to I-1864 (§18) |

---

## 1. What changed since 2026-11-26, and what still holds

The owner ruled on ENG-287 on 2026-11-30. Each ruling and its effect on
the old design:

| Ruling | Old proposal | This proposal |
|---|---|---|
| Name is connectors, `repose connectors` | "Integration", old §9.1 | "Connector" everywhere. Old §9.1 turned "connector" down because Claude calls MCP servers that; that is now the point, since each connector is an MCP server |
| The edge holds no credential; the relay is a proxy on the control plane | The relay on the edge, a fourth home signed off as an exception (old §6.1, §8.1, §16.1) | A connector proxy on the control VM, reached through hostd. No exception is needed (§7) |
| Sealed tokens in v1 | The edge held the decrypted parent while a grant lived | The guest holds a sealed child; the proxy opens it per request (§5) |
| No gateway; one MCP entry per connector | MCP entries appeared and vanished with grants (old §6.5) | Entries exist for every connector the project may use, grant or not, so a grant never needs a restart; the proxy answers "no grant" as a tool error (§3) |
| MCP first | Templates relayed REST first, MCP in stage 2 (old §14) | MCP servers are the main surface in stage 1 |
| Collisions: the user's entry wins; laptop servers of the same URL are adopted | A laptop server of the same name won (old §6.5) | The same, plus adoption by URL (§3.3) |
| OAuth through the proxy, never visible to an agent | Not addressed | §8 |
| Stage 1 is GitHub, AWS, Azure, GCP, Cloudflare, Grafana, Coolify | Coolify and Kaneo first | The seven, ordered by the owner's own use (§15) |
| SaaS MCP is out of stage 1 | Linear was in the starter set | Out |

What still holds, and is reused with a citation where it is used:

- The repo survey (old §1): named secrets, `repose-ask --secret`
  (I-929), the MCP carry (I-556), guest networking, short-lived things
  repose already mints.
- The answers to the 2026-09-27 objections (old §2). The proxy is
  explicit, not transparent: tools are pointed at a loopback address, and
  no CA is installed in any guest.
- The three derivations (old §4.2): federate, mint, relay. Relay now
  always carries a sealed token.
- Grants and approval (old §5), with the owner's open items built as the
  recommended default (§9).
- Mint (old §6.2): children named `repose-<grant id>`, revoked at the
  grant's end, swept daily. The parent now lives sealed, so minting runs
  on the proxy (§11.5, §11.6).
- Federate (old §6.3): repose as an OIDC issuer at `id.repose.run`
  with a Key Vault key.
- Self-hosted URL rules (old §8.3): https, a public address, not a repose
  domain, a check request before save.
- Anthropic is never relayed (old §8.4).
- The template format (old §7) is deferred. Stage 1 connectors are Go
  definitions shaped like data (§11), so a template format can come later
  without a rewrite.
- The transparent mode (old §6.4) stays out.

## 2. The model

### 2.1 Words

- **Connector**: one provider account connected to one repose account.
  It has a kind (`github`, `aws`, `azure`, `gcp`, `cloudflare`,
  `grafana`, `coolify`), a name chosen at connect (`coolify`,
  `github-work`), non-secret inputs (a URL, role ARNs, an installation
  id), maybe a sealed parent credential, and a status (`ok`, `expiring`,
  `broken`). Its name is also its MCP server name.
- **Grant**: permission for one project's machine to use one connector
  at one scope until a time. Old §4.1.
- **Scope**: a named preset per kind, mapped to the provider's own
  permissions: which IAM role, which Grafana service account, which
  installation-token permissions. Stage 1 has no proxy-side rule engine;
  the provider enforces the scope (§11).
- **Sealed parent**: the connector's long-lived credential (a Coolify
  token, a Grafana admin service account token, a Cloudflare token that
  can create tokens), sealed to the proxy. It lives in Postgres and never
  leaves the api and the proxy.
- **Sealed child**: what a guest holds for one grant. Sealed and signed
  by the proxy, bound to the guest, the project and the account, with an
  expiry and a seal id (`sid`).
- **Delivery**: what a granted machine gets: `relay` (a sealed child,
  used through the proxy), `mint` (a short-lived provider token on
  tmpfs, often beside a sealed child of it), `federate` (an OIDC token
  file on tmpfs).

### 2.2 Account-wide, with a project list

A connector belongs to the account, as an account secret does (I-697).
Every project may ask for a grant unless the owner narrows the connector
to a project list. Open question 3 (§19); built as the default.

## 3. What the agent sees

### 3.1 One MCP entry per connector

guestd writes `/run/repose/connectors/mcp.json` from the set the api
pushes (§13). It has the shape of `/etc/repose/mcp.json`, plus a
`connectors` map that sync and `repose-mcp status` read:

```json
{"version": 1,
 "mcpServers": {
   "coolify": {"type": "http", "url": "http://127.0.0.1:9228/coolify/mcp"},
   "grafana": {"type": "stdio", "command": "repose-mcp", "args": ["connector", "grafana"]},
   "aws":     {"type": "stdio", "command": "repose-mcp", "args": ["connector", "aws"]}},
 "connectors": {
   "coolify": {"id": "0193...", "kind": "coolify", "upstream_mcp": "https://dash.example.com/mcp",
               "grant": "live", "grant_expires": "2026-11-30T18:00:00Z"},
   "grafana": {"id": "0193...", "kind": "grafana", "grant": "none"},
   "aws":     {"id": "0193...", "kind": "aws", "grant": "live", "grant_expires": "..."}}}
```

There are two entry shapes, and neither holds a secret, so neither needs
`${X}` expansion:

- **http** to guestd's loopback listener, for a provider MCP server over
  Streamable HTTP. All six agents already render a carried http server
  (`docs/interfaces/guest-conventions.md` "MCP registry", the per-agent
  table; agy since I-1762).
- **stdio** through `repose-mcp connector NAME`, for a server that runs in
  the guest. The launcher reads the connector's files on tmpfs, sets the
  server's env (for Grafana, `GRAFANA_URL=http://127.0.0.1:9228/grafana`
  and a placeholder token; for AWS, the federation env of §10), and execs
  the pinned server. This is the shape `repose-mcp run NAME` already has,
  so the platform rule that a system-layer entry carries only `command`
  and `args` (I-553) holds.

`mcpreg` (I-555) gains a source, **connectors**, read from that file and
reported as `from: repose`, as the owner ruled. The browser servers'
`/etc/repose/mcp.json` is built into the image and cannot hold per-account
servers, so connectors render the way carried servers do: through `sync`
into each agent's own user-level file (`~/.claude.json`,
`~/.codex/config.toml`, opencode's `opencode.json`, the Gemini CLI and agy
extensions, `agents/pi.json`). The ownership rule is unchanged: sync
writes a name only where the file has no entry or has the value repose
wrote.

An entry exists for every connector the project may use, whether or not
a grant is live. A grant then turns access on and off with no restart,
and only connecting a new connector needs one, which the owner accepted.
Without a live grant guestd answers the call itself (§4.4) with the
command that asks for one.

`repose-agent-setup` already runs `sync` before every agent start, so a
newly connected connector reaches each agent at its next start. guestd
also runs `sync` when the pushed set changes, so an agent started later
has it.

### 3.2 Env and files, for CLIs

A CLI that talks to its provider directly (`gh`, `git`, `aws`, `az`,
`gcloud`, `wrangler`) needs a real credential in the guest. guestd writes
those as files under `/run/repose/connectors/<name>/` (0400, owner
`dev`, tmpfs) and adds the env names to the file every bash command loads
(`BASH_ENV`, I-475), so each command an agent runs sees the current
value after a refresh. A named secret of the same env name wins, as a
project secret wins over an account secret (I-697). When the account has
two connectors of one kind, only the one marked **env default** sets the
env names; the other is reachable through its MCP entry and its files.
The default is the first connected; the dashboard changes it.

Sealed children are written as `/run/repose/connectors/<name>/sealed`,
0400 root: only guestd reads them. `dev` has passwordless sudo, so this
is tidiness, not a boundary; the seal is the boundary.

### 3.3 Collisions

- **Tool names** are already prefixed by the server name in every agent
  (`mcp__coolify__deploy` in Claude Code), so two connectors never
  collide on a tool.
- **The user's own entry of the same name wins.** A server named
  `coolify` in a checkout's `.mcp.json`, in an agent's own config
  (`machine`), or carried from the laptop keeps its name. `sync` skips the
  connector for that agent and `repose mcp ls` says so on the connector's
  row: `coolify  repose  -  yours wins: laptop` (or `the checkout's
  .mcp.json`, `claude's own config`).
- **Two accounts at one provider** get distinct connector names, chosen
  at connect (`github`, `github-work`). The connect form refuses a name
  the account already uses and proposes `<kind>-2`.
- **Adoption by URL.** A laptop-carried http server whose URL matches a
  connector's upstream MCP URL (scheme, host, path, trailing slash
  ignored) is pointed at the proxy: `sync` renders the laptop's name with
  the connector's loopback entry and drops the laptop's headers, and with
  them its `${X}` needs. The name stays the user's, so permission rules
  that name it keep working. The connector's own name is then not
  rendered, so the same tools never appear twice. `repose mcp ls` shows
  `gh-remote  laptop  claude, codex, ...  through connector github`.
  Adoption happens only while the project may use the connector.

### 3.4 `repose mcp ls`

`repose-mcp status --json` gains `connector` (the connector's name) on a
row that comes from a connector or was adopted by one, and these
`state` parts: `no grant`, `grant ends 18:00`, `broken: replace it at
https://repose.run/settings/connectors`, `yours wins: <where>`, `through
connector <name>`. `FROM` keeps its five values (I-558).

## 4. The connector proxy and the network path

### 4.1 One request

```
agent ── http://127.0.0.1:9228/coolify/mcp ──▶ guestd (in the guest, root)
   guestd: no live child? answer no_grant here. Else add Repose-Sealed: <child>,
           strip Authorization, Cookie, Proxy-*, Repose-*; path /r/<connector id>/mcp
guestd ── vsock CID 2 port 5300, HTTP/1.1 ──▶ hostd (on the host)
   hostd: the socket says which guest (Cloud Hypervisor's <guest dir>/vsock.sock_5300);
          strip any Repose-Source, add Repose-Source: guest=<guest_id>
hostd ── HTTP/2 over mutual TLS, host client certificate ──▶ connector proxy
   fleet host: control VM VNet address 10.200.3.4:8446
   owned host: 10.255.255.1:8446 through the WireGuard hub on the edge (routed, not read)
proxy: check host cert, placement, seal, signature, binding, expiry, sid; inject;
       rewrite 401s; 404 on OAuth discovery
proxy ── TLS, verified against the public CAs ──▶ https://dash.example.com/mcp
```

### 4.2 Why vsock and hostd, and not a guest network route

- **hostd knows the sender for certain.** A guest-initiated vsock
  connection arrives on that guest's own Unix socket on the host. No
  address can be spoofed, and nothing depends on NAT. This is the
  Tokenizer's `fly_src_auth`, where Fly's proxy vouches for the source
  machine (`authorizer.go`, `FlySrcAuthConfig`), with hostd in Fly's
  proxy's place.
- **Guests get no route to the control plane.** `guest_fwd` keeps
  dropping private ranges (`nix/hosts/nftables.nix`), and I-1382
  excluded the guest range from the hub on purpose. Nothing changes in
  nftables on a host.
- **hostd never sees a credential.** It sees the sealed child, which it
  cannot open, and the request body, which it could read anyway as the
  guest's hypervisor. The injected credential exists only past hostd, on
  the proxy.
- **One path for every runtime.** The erofs guest runs the same guestd,
  and design 2's macOS hostd answers Cloud Hypervisor's hybrid vsock
  (I-1664).

hostd keeps an HTTP/2 connection pool to the proxy, at most 32 open
streams per guest, request bodies up to 10 MiB, responses streamed
unbuffered (MCP replies are server-sent events). The vsock listener uses
the existing per-guest socket directory (`internal/hostd/ch/ch.go:81`),
reachable by the hypervisor's user (`internal/hostd/guest/unit.go:131`).

### 4.3 Where the proxy runs

A fifth Coolify resource on the control VM, `connector-proxy`: its own
binary (`cmd/connector-proxy`) and image, port `8446` mapped on the VNet
address and the WireGuard address like `api-grpc`'s 8443 (ops/coolify
README), never on the public IP. It is a separate process from the api so
that the key seed is in one process's memory only, and the api cannot
open a sealed parent.

For a host the customer owns, the edge forward chain gets one more rule
of the I-1382 shape: `iifname "wg0" oifname "wg0" ip saddr <hostCIDR> ip
daddr 10.255.255.1 tcp dport 8446 accept`. The edge routes that mutual
TLS and cannot read it. On a fleet host hostd dials the VNet address, as
it does for gRPC.

Later (stage 3), an owned host may run the proxy inside its own hostd
(§6.3), so that its guests' requests leave from the customer's own
network.

### 4.4 What the proxy checks, in order

1. The client certificate is a host certificate from repose's CA, so the
   proxy knows the host id. An api certificate may call only the
   management routes (§13.3).
2. `Repose-Source` names a guest that the api's placement list puts on
   that host. The list is pulled from the api every 5 s, like the edge's
   webhook table.
3. `Repose-Sealed` opens with the current key or the previous one (§6).
4. The payload carries the proxy's own signature. A blob sealed by anyone
   else (anyone can seal, since the key is public) is refused, so a
   guest cannot turn the control VM into an egress for its own traffic.
5. The binding matches: payload `guest_id` equals the source guest,
   `connector_id` equals the path's, `exp` is in the future, and `sid` is
   not on the revocation list.
6. The upstream origin is the one sealed in the payload. The guest never
   picks the host.
7. The dial refuses private, loopback, link-local and unspecified
   addresses and always uses TLS (the Tokenizer's `dialFunc`,
   `tokenizer.go:500-582`).
8. The credential is injected as the payload says (header and format;
   the Tokenizer's `inject_processor`, `processor.go:184-214`), and every
   `Repose-*`, `Proxy-*`, `Authorization` and `Cookie` header from the
   guest is dropped first.
9. The response is rewritten as §8 says.

A failed check answers a plain error (§8.3) and logs the check's name,
never the request.

## 5. Sealed tokens

### 5.1 What the Tokenizer does, read from its source

| Part | What the source does | File |
|---|---|---|
| Sealing | JSON of the secret, sealed with NaCl `box.SealAnonymous` (X25519, XSalsa20-Poly1305) to the proxy's 32-byte public key, base64 (standard) | `secret.go:37-49` (`Seal`, `sealRaw`) |
| Key format | `OPEN_KEY`: the 32-byte private key in hex; the public "seal key" is `curve25519.ScalarBaseMult` of it, printed in hex at start | `tokenizer.go:119-131` (`ParseOpenKey`), `:205` (`SealKey`) |
| Carrying it | `Proxy-Tokenizer: <base64>[; <json params>]`, one header per secret; stripped before the request leaves, with `Proxy-Authorization` | `tokenizer.go:30,43,454-472`, `:309-311` |
| Auth to the proxy | One auth config sealed inside each secret: `bearer_auth` (SHA-256 digest of a token the client sends in `Proxy-Authorization`, constant-time compare), `macaroon_auth`, `flyio_macaroon_auth`, `fly_src_auth` (Fly's proxy attests org, app and instance), `no_auth` | `authorizer.go:47-125`, `:234-314` |
| Processors | `inject` (header, `fmt`, `dst`, query), `inject_hmac`, `inject_body`, `oauth2` (access or refresh subtoken), `oauth2_body`, `sigv4`, `jwt` (Google service accounts), `client_credentials`, `github_app`, `multi` | `processor.go:93-104`, `:184-214`, `:320-370`, `:430`, `:569`, `:804`, `:879` |
| Response sealing | `jwt`, `client_credentials` and `github_app` exchange the sealed key for an access token and replace the response body with a new sealed `inject` secret, so the caller never sees plaintext; the GitHub one pins the new secret to `api.github.com` | `processor.go:716-790` (`sealTokenResponse`), `:962-1035` |
| Host restriction | `allowed_hosts` or `allowed_host_pattern`, checked against the request's `Host` header | `request_validator.go:13-57` |
| Transport | The client speaks plain HTTP to the proxy over a VPN; CONNECT is refused (a tunnel would dodge the host check); the dial denies private addresses, refuses port 443 and upgrades port 80 to TLS on 443; no upstream keep-alives | `tokenizer.go:221-229`, `:500-582`, `:191-195` |
| Logs | A secret is logged only after `StripHazmat` replaces each value with `REDACTED` | `secret.go:52-63`, `processor.go:207-214` |
| Licence | Apache-2.0 | `LICENSE` |

### 5.2 What we take, and what we change

**Taken as is:** the NaCl sealed box and the 32-byte X25519 key; JSON
inside the box; the `inject` processor's header and format; the response
sealing idea (a token the proxy fetches is sealed before it leaves); the
dial rules (no private upstreams, TLS always); stripping the carrying
headers; redacted logging; refusing CONNECT.

**Changed, and why:**

1. **The upstream is sealed, not chosen.** The payload carries one
   origin (`https://dash.example.com`), and the guest addresses
   `/r/<connector id>/<path>`. The Tokenizer lets the client name the
   host and checks it against an allowlist. A fixed origin is simpler and
   leaves nothing to match.
2. **Auth is hostd's attestation plus a sealed binding**, the
   `fly_src_auth` shape: `guest_id`, `project_id`, `account_id` in the
   payload, checked against the guest hostd names. No `bearer_auth`: the
   guest would keep the bearer next to the blob, which adds nothing.
3. **Only proxy-signed children work on the request path.** The payload
   carries an Ed25519 signature by the proxy over its other fields. The
   Tokenizer accepts any blob sealed to its key (`OPEN_PROXY` off only
   means a request must carry one). Ours refuses a blob it did not make,
   so a guest cannot seal its own and use the control plane's address.
4. **Parents and children.** A parent never reaches a guest; the proxy
   derives children from it on the api's request. This generalises the
   Tokenizer's response sealing into a management call (§5.4).
5. **Expiry and revocation.** Each child has `exp` and `sid`; the proxy
   pulls a revocation list from the api. The Tokenizer's secrets do not
   expire.
6. **The key is wrapped by Key Vault and rotates** (§6). The Tokenizer
   reads one hex key from the environment.
7. **The client hop is not plain HTTP over a VPN.** It is plain HTTP only
   on the guest's loopback; vsock to hostd; mutual TLS to the proxy.
8. **Responses are rewritten** so no OAuth reaches an agent (§8). The
   Tokenizer passes responses through.
9. **Upstream connections are reused per origin.** The Tokenizer
   disables keep-alives against request smuggling. Our proxy rebuilds
   every request through Go's `net/http` client rather than passing
   bytes, and an MCP session makes many small calls, so reuse is worth
   it. A builder who finds a reason otherwise records it.
10. **Processors left out:** `sigv4` (AWS is federated, so the guest
    signs with its own short-lived credentials), `jwt` and
    `client_credentials` (no stage-1 provider needs them), `github_app`
    (the App's private key is repose's own and serves every account, so
    it is never sealed into a tenant's blob; the api mints, §11.4),
    `inject_hmac`, `inject_body`. `oauth2` with its refresh subtoken
    comes back in stage 3 for providers that need OAuth (§8.4).

**Not imported.** The Tokenizer is a goproxy forward proxy, and its
module pulls Fly's macaroon and flysrc packages. Ours is a reverse proxy
keyed by connector. We write `internal/connproxy` on
`golang.org/x/crypto/nacl/box` and `crypto/ed25519`, and credit the
Tokenizer in the package doc. Code copied from it keeps its Apache-2.0
notice.

### 5.3 The payload

Sealed with `box.SealAnonymous` to the proxy's X25519 public key, base64
standard, as the Tokenizer does. Inside, JSON:

```json
{"v": 1, "class": "child",
 "sid": "0193...", "connector_id": "0193...", "account_id": "...",
 "project_id": "...", "guest_id": "...", "exp": 1764525600,
 "upstream": "https://dash.example.com",
 "inject": {"header": "Authorization", "fmt": "Bearer %s", "token": "..."},
 "kid": "proxy key id", "sig": "base64 Ed25519 over the canonical JSON without sig"}
```

A parent has `"class": "parent"`, no guest, project, `exp` or `sig`, and
carries the provider credential and what minting needs (for Grafana, the
service account ids; for Cloudflare, the account id and the policy
templates). The proxy accepts a parent only on the management routes and
a child only on the request path. Each payload is at most 8 KiB.

### 5.4 Lifecycle

- **Connect.** The dashboard sends the token to the api once, over TLS.
  The api calls the proxy's `POST /v1/seal` with `class: parent` and
  stores the blob in `connectors.sealed`. It keeps no plaintext.
- **Grant goes live.** The api calls `POST /v1/derive` with the parent
  and the binding; the proxy opens the parent, builds the child with
  `exp = min(grant end, now + 12 h)` and a new `sid`, signs, seals and
  returns it. For a minted connector the api calls `POST /v1/mint`
  instead (§11). The child goes to the guest in `UpdateConnectors` (§13).
- **Refresh.** The api derives again at 6 h, and pushes the whole set.
  The old `sid` is left to expire.
- **Grant ends** (expiry, revoke, `repose stop`, destroy, restore,
  disconnect). The api records the end, adds the live `sid`s to the
  revocation list, revokes minted children at the provider, and pushes the
  set without them. The proxy refuses a revoked `sid` within 5 s.
- **A parent changes** (the owner replaces the token, or a refresh
  rotates it). The api stores the new parent, derives new children for
  every live grant, and pushes them, as `UpdateSecrets` pushes a changed
  secret.

The api stores each `sid` with its grant and expiry so it can revoke it.
Children themselves are never stored: the api derives them again at every
start and every Hello reconcile.

## 6. Key management

### 6.1 The control-plane proxy's key

- **One seed.** A 32-byte random seed. HKDF-SHA256 derives the X25519
  sealing key and the Ed25519 signing key from it, with fixed labels.
  "The proxy holds one private key" is literally one secret.
- **Wrapped by Key Vault, as I-653 wraps the image key.** RSA-OAEP-256
  by a `connector-wrap` key in a vault of its own (`connectors_keyvault_name`
  in tofu): access policies are vault-wide, so neither the api nor any
  host gets anything on it. The proxy's identity has Get and UnwrapKey,
  nothing else. Key Vault's audit log records each unwrap.
- **Stored wrapped in Postgres**, in `connector_proxy_keys` with both
  public keys. The proxy has no database access: it reads the wrapped
  seeds from the api over mTLS (`GET /internal/connector-proxy/keys`),
  unwraps at Key Vault, and keeps the seed in memory only. Its unit sets
  no swap and no core dumps. The api never holds the seed.
- **First start.** If no key exists, the proxy generates a seed, wraps it
  with the public half of `connector-wrap` (wrapping needs no Key Vault
  permission beyond Get, as hostd's freeze wrap does), and posts the
  wrapped seed and the public keys to the api.
- **Rotation.** `repose-admin connectors rotate-key` makes a new seed the
  same way. The proxy then opens with either key and signs and seals with
  the new one. The api re-seals every parent through `POST /v1/reseal`
  (the proxy opens with the old key, seals with the new) and children
  turn over within 12 h. The old key is retired after that, and its row
  keeps only the public halves. Rotation is yearly, or at once after a
  suspected exposure.
- **The api's public copy.** The api reads the active public keys from
  the same table, for a later client-side seal (§19, question 7). Today
  it seals nothing itself.

### 6.2 What a compromise exposes

| Compromised | Exposes |
|---|---|
| Postgres dump | Sealed parents, useless without the seed |
| The api process | Plaintext a connect form is sending at that moment; minted children it is pushing; no parent |
| A guest | Its own sealed children (useless off that guest), its own minted children and federation tokens until they expire |
| A fleet host | Sealed children of its guests, the minted children it relays in pushes; no parent; it can ask the proxy only for guests placed on it |
| The edge | Nothing; it routes ciphertext |
| The proxy, running | Every credential it sees while compromised, as the api does for named secrets today |
| Key Vault and Postgres together | Every parent: the same blast radius as named secrets under Key Vault-wrapped DEKs |

### 6.3 An owned host's proxy (stage 3)

When an owned host runs the proxy in its own hostd (the owner's ruling
allows it), hostd makes a **new X25519 key at every start, in memory
only**, and reports its public half in `Hello`. The api asks the
control-plane proxy to derive that host's children sealed to the host's
key (`POST /v1/derive` with `target_key`), signed by the control-plane
proxy, whose Ed25519 public key reaches the host in the Register answer.
After a hostd restart the api derives again for every guest on the host
within one reconcile. Nothing is written to the host's disk, so I-1386's
Keychain question does not arise. The host dials providers from the
customer's network.

## 7. Where credentials live: still three homes

CLAUDE.md allows named secrets two homes (ciphertext in Postgres, files
on a tmpfs in the guest), tool logins one (copied over SSH), and no
fourth place, with I-653's parked image as the one signed-off exception.
Connectors stay inside that:

- **Sealed parents are ciphertext in Postgres.** They are under the
  proxy's key instead of the account's data key, and the api cannot open
  them, which is stricter than named secrets, whose ciphertext the api
  decrypts for every push (`internal/api/secrets/secrets.go` `DecryptForGuest`).
- **Sealed children, minted children and federation tokens are files on
  the guest's tmpfs**, under `/run/repose/connectors/`, removed when the
  grant ends and lost at every stop.
- **The proxy is not a home.** A home keeps a credential between uses.
  The proxy keeps a plaintext credential only while it forwards one
  request, in memory, never on disk or in a log, and holds no table. That
  is what the api does today when it decrypts a named secret to push it.
  The seed is a platform key like the api's Key Vault-wrapped data keys,
  not a tenant credential.
- **hostd and the edge hold nothing.** hostd relays `UpdateConnectors` in
  memory and keeps none of it on disk, as it does for `UpdateSecrets`
  (I-26).
- **Federation stores nothing.** Postgres keeps role ARNs and ids, which
  are not secrets.
- **The GitHub App's private key is repose's own**, a platform credential
  in the api's environment like the Polar and Resend keys, not a
  tenant's.

I-1842 records this reading so a later reviewer does not count the proxy
as a fourth home, and `docs/features/secrets.md` gains a "Connectors"
section that says it to users.

## 8. No OAuth reaches an agent

### 8.1 Why it matters

An agent that sees a 401 with `WWW-Authenticate` from an MCP server
starts its own OAuth: it opens a browser URL nobody on a remote machine
can follow, and stores tokens in its own files. For Claude Code those
files are on the user's login share, which repose mounts but never opens
(I-278), so repose could neither see nor clean them. Every provider we
probed advertises OAuth this way: GitHub, Cloudflare and Grafana Cloud
answer an anonymous `initialize` with 401 and `resource_metadata`; AWS and
Google list authorization servers in their protected-resource metadata.

### 8.2 The rules

1. guestd and the proxy both answer **404** to any path that ends in or
   contains `/.well-known/oauth-protected-resource`,
   `/.well-known/oauth-authorization-server`,
   `/.well-known/openid-configuration`, and to `/register`, `/authorize`
   and `/token` at the connector's root. guestd answers first, so the
   request never leaves the guest.
2. The proxy **never passes a provider 401 or a `WWW-Authenticate` header
   through.** A 401 from upstream becomes the error in 8.3, the proxy
   tells the api (`POST /internal/connector-proxy/events`,
   `auth_failed`), and the api marks the connector `broken` and notifies
   the owner once.
3. The agent's entry has **no auth at all**. For a server in the guest
   that insists on a token (mcp-grafana), the launcher sets the
   placeholder `repose-connector`, which the proxy strips.

### 8.3 The errors an agent reads

Plain, short, one action (memory "plain short errors"). On an MCP path a
JSON-RPC error with code `-32001` and HTTP 200, so the agent shows the
text instead of retrying with auth; elsewhere HTTP 502 or 403 with
`{"error": code, "message": text}`.

| Code | Text |
|---|---|
| `no_grant` | `This machine has no grant for the coolify connector. Ask for one: repose-ask --grant coolify "<why>"` |
| `connector_broken` | `The coolify connector's token stopped working. The account owner can replace it at https://repose.run/settings/connectors.` |
| `grant_ended` | `The grant for the coolify connector ended. Ask again: repose-ask --grant coolify "<why>"` |
| `proxy_unreachable` | `The connector proxy did not answer. Try again in a minute.` |
| `upstream_unreachable` | `dash.example.com did not answer.` |

### 8.4 OAuth where a provider needs it (stage 3)

No stage-1 or stage-2 connector needs OAuth: each provider's MCP server
or API takes a token (§11). For a later provider whose MCP server takes
only OAuth (Grafana Cloud's hosted server, `https://mcp.grafana.com/mcp`,
documents OAuth 2.1 with PKCE only), repose does the OAuth once on the
dashboard, and the code exchange goes through the proxy so the api never
sees the tokens: the Tokenizer's `oauth2` processor with its refresh
subtoken (`processor.go:320-370`) and response sealing (`:716-790`). The
api asks the proxy to refresh before expiry; the proxy returns the new
parent sealed, the api stores it in the same transaction that drops the
old one (refresh tokens that rotate die at first use), derives children
and pushes them. A failed refresh marks the connector `broken` and is the
`connector_broken` error above.

### 8.5 How we verify it, per agent

The guest ships six agents (`internal/mcpreg/registry.go` `Agents`):
claude, codex, gemini, agy, opencode, pi. One VM test and one run on a
real guest, each against a **hostile upstream**: a test double behind the
proxy that answers 401 with `WWW-Authenticate: Bearer
resource_metadata=...` to a bad token and serves all the discovery paths.
For each agent, closing evidence:

1. With a good token, the agent lists the server's tools and one call
   succeeds (agent output pasted).
2. With a bad token, the agent prints the `connector_broken` text and no
   URL to open; the proxy's counter of discovery-path hits shows only
   404s and no request reached the double's `/authorize` or `/token`
   (counter output pasted).
3. No OAuth state appears in the agent's own files, checked in a **test
   guest with a test login** only. Where each agent keeps MCP OAuth
   tokens is *unverified* and is the first thing the test pins down
   (Claude Code in its credentials file on the login share, Gemini CLI in
   `~/.gemini/mcp-oauth-tokens.json`, opencode in its data dir; Codex,
   agy, pi to find). A tenant's login share is never opened for this.
4. The same with no grant: the agent prints `no_grant` and its command.

The test runs again at every agent version bump (`bump-agents.sh`),
since an agent can change its discovery at any release.

## 9. Grants and approval

Old §5 holds, with these settings. The three items the owner left open
are built as the recommended default and listed in §19.

- **Asking.** `repose-ask --grant CONNECTOR [--scope S] [--for D]
  REASON...` (old §5.1), exit codes 3, 5, 6, 7 as `repose-ask`, and 8 for
  a connector that does not exist or that this project may not use. A
  `grant` question in `questions`, carrying the asking agent's `agent_id`
  (I-1768).
- **One tap for a repeat; a dashboard confirm for a first or wider
  grant** (old §5.2). One tap uses the signed reply links plain
  questions use. A grant carries no value, so I-929's "no notification
  answers a secret question" does not apply to it.
- **Grants end at `repose stop`** (old §5.4), and at expiry, revoke,
  destroy, restore and disconnect.
- **Standing grants.** The owner can set, per connector and project, "grant
  `viewer` for up to 8 h at every start, without asking". The api issues
  the grant at each start and records it (`granted_via = standing`).
  This is what lets a triggered agent work at 3 a.m. with nobody to tap:
  the owner's Grafana first responder. It is old §5.2's auto-approve,
  narrowed to one project and one scope, and set only on the dashboard,
  where no agent can set it.
- **Limits** (old §5.3): one open grant question per machine per
  connector; ten minutes of cooldown after a deny; I-445's budgets.
- **What a grant does not stop** (old §5.5): any process on the machine
  can use a live grant, within its scope, until it ends. It cannot read a
  sealed token, take it elsewhere, widen it or make a standing grant.

## 10. Federation: repose as an OIDC issuer

- **Issuer** `https://id.repose.run`, served by the api: `GET
  /.well-known/openid-configuration` and `GET /jwks.json`. AWS needs an
  https issuer with no port or query and verifies the JWKS host's
  certificate against public CAs ([AWS](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_create_oidc.html));
  GCP refuses self-signed certificates ([GCP](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-other-providers)).
- **Signing**: RS256, by an RSA key in Key Vault that never leaves it;
  the api signs through Key Vault's sign operation. RS256 because it is
  the only algorithm Entra has tested for federation ([Entra](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations));
  AWS and GCP take it too. Rotation publishes the new key in the JWKS a
  day before it signs.
- **Claims**: `iss`, `aud` per cloud (AWS: the value the owner registers,
  default `sts.amazonaws.com`; Azure: `api://AzureADTokenExchange`; GCP:
  the provider's resource name), `sub = repose:connector:<connector id>`,
  `iat`, `exp = iat + 1 h`, plus `repose_account`, `repose_project` and
  `repose_guest` for logs and for conditions where a cloud supports
  them. The `sub` holds ids only: CloudTrail logs it, and AWS asks for no
  personal data there ([STS](https://docs.aws.amazon.com/STS/latest/APIReference/API_AssumeRoleWithWebIdentity.html)).
  One `sub` per connector keeps Azure within 20 federated credentials per
  identity, which must match `sub` exactly, without wildcards ([Entra](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations)).
- **Delivery**: while a grant lives, the api signs a fresh token every
  30 minutes and pushes it as `/run/repose/connectors/<name>/token`. The
  SDKs read the file again when they refresh (botocore reads it on every
  assume call, [botocore](https://github.com/boto/botocore/blob/develop/botocore/utils.py)).
  At the grant's end the file goes; credentials an SDK already holds die
  by their own duration, which the role caps (AWS: 1 h by default,
  [STS](https://docs.aws.amazon.com/STS/latest/APIReference/API_AssumeRoleWithWebIdentity.html)).
- **What this gives**: no AWS, Azure or GCP secret anywhere in repose.
  The scope is the role the owner wrote, in the owner's own account.
- **Per-project narrowing** inside a cloud, beyond repose's own project
  list, uses AWS session tags (`https://aws.amazon.com/tags` claim) or a
  GCP attribute condition on `repose_project`. Session tags in a web
  identity token from a generic issuer are *unverified*; stage 1 does not
  depend on them.

## 11. The stage-1 connectors

Each connector is a Go definition in `internal/connectors/<kind>.go`
with the same fields old §7.3's template had (inputs, delivery, scopes,
check request, MCP entry), so the template format can come later.

### 11.1 Coolify (static token, sealed; stage 1)

- **What the agent sees.** MCP server `coolify`, http, through the
  proxy to Coolify's own MCP server at `https://<your Coolify>/mcp`,
  Streamable HTTP, Bearer API token ([Coolify MCP](https://coolify.io/docs/mcp/setup)).
  REST through the same path for scripts:
  `http://127.0.0.1:9228/coolify/api/v1/...`. No env, no plaintext.
- **What repose stores.** The URL in `inputs`; the API token as a sealed
  parent.
- **What the owner sets up.** On a self-hosted Coolify an admin turns on
  API access and, separately, "API and MCP" under Settings, Advanced, and
  MCP for the team (on by default); then makes a token under Keys &
  Tokens, API Tokens ([Coolify MCP](https://coolify.io/docs/mcp/setup),
  [Coolify auth](https://coolify.io/docs/api-reference/authorization)).
- **Scope.** The token's own permissions (`read`, `deploy`, `write` and
  others) and its resource limits ([permissions](https://coolify.io/docs/api-reference/permissions)).
  An owner who wants both a read-only and a deploy grant connects two
  tokens as two connectors (`coolify-read`, `coolify`). A proxy rule
  engine (old §7.4) is not in stage 1. Coolify warns that a `write` token
  can deploy host bind mounts; the connect screen says so.
- **Connect check.** `GET /api/v1/teams/current` through the proxy with
  the new parent; old §8.3's URL rules (https, public address, not a
  repose domain).
- *Unverified:* the first Coolify version with built-in MCP.

### 11.2 Grafana (mint, sealed; stage 1)

- **What the agent sees.** MCP server `grafana`, stdio, `repose-mcp
  connector grafana`, which execs the pinned `mcp-grafana -t stdio` with
  `GRAFANA_URL=http://127.0.0.1:9228/grafana` and the placeholder token
  ([mcp-grafana](https://raw.githubusercontent.com/grafana/mcp-grafana/main/README.md)).
  Every Grafana API call it makes goes through the proxy, which injects
  the minted child. No plaintext in the guest.
- **What repose stores.** The URL, the ids of the service accounts each
  scope mints on (`viewer`, `editor`), and the parent sealed: a service
  account token allowed to create tokens for those accounts
  (`serviceaccounts:write`; org Admin by default in OSS,
  `fixed:serviceaccounts:creator` with RBAC, [Grafana service accounts](https://grafana.com/docs/grafana/latest/administration/service-accounts/)).
- **Minting.** At grant start the api calls the proxy's `POST /v1/mint`;
  the proxy opens the parent and calls `POST /api/serviceaccounts/<id>/tokens`
  with `{"name": "repose-<grant id>", "secondsToLive": <grant length>}`
  ([Grafana API](https://grafana.com/docs/grafana/latest/developers/http_api/serviceaccount/)),
  seals the child token into a child blob, and returns it with the
  token's id as the handle. The plaintext child never leaves the proxy.
  At the grant's end `POST /v1/revoke` deletes it by id; a daily sweep
  deletes `repose-*` tokens with no live grant.
- **What the owner sets up.** Two service accounts with the roles the
  scopes mean, and one parent token. The connect page lists the steps.
- **Why not Grafana Cloud's hosted MCP.** It takes OAuth only, counts
  each user as an active Assistant user, and is in public preview
  ([Grafana Cloud MCP](https://grafana.com/docs/grafana-cloud/ai-tools/mcp-servers/cloud-mcp/)).
  Stage 3, through §8.4, if anyone asks.
- *To measure in stage 1:* that `mcp-grafana` takes an `http://` URL, and
  its size against the base closure's room (about 1 GiB, memory
  "guest closure limit"); if it does not fit, the launcher fetches the
  pinned release with its SHA-256 on first use.

### 11.3 AWS (federate; stage 1)

- **What the agent sees.** Env `AWS_ROLE_ARN`,
  `AWS_WEB_IDENTITY_TOKEN_FILE=/run/repose/connectors/aws/token`,
  `AWS_ROLE_SESSION_NAME=repose-<guest id prefix>` and `AWS_REGION` when
  given; the CLI v2 and the main SDKs read them ([AWS SDKs](https://docs.aws.amazon.com/sdkref/latest/guide/feature-assume-role-credentials.html)).
  MCP server `aws`, stdio, `repose-mcp connector aws`, which execs the
  pinned `mcp-proxy-for-aws` (through `uvx`, which the base ships) against
  the managed AWS MCP Server, `https://aws-mcp.<region>.api.aws/mcp`, GA
  2026-05-06, signing with SigV4 from the federated credentials
  ([AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md)).
  No proxy: the guest already holds short-lived AWS credentials.
- **What repose stores.** Role ARNs per scope, the audience, the region.
  Nothing secret.
- **What the owner sets up.** An IAM OIDC identity provider for
  `https://id.repose.run` with the audience, and a role per scope whose
  trust policy pins both `<provider>:aud` and `<provider>:sub` with
  `StringEquals` ([AWS condition keys](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_iam-condition-keys.html)).
  The dashboard gives a CloudFormation quick-create link that makes both
  with the connector's `sub` filled in. The owner's first use, releasing
  the Mac mini host, needs a role with the EC2 host permissions that
  release takes.
- **The aws CLI** is not in the Nix base; the erofs menu has `awscli`
  (`internal/menu/catalog.yaml`). The machine guide names how to get it on
  each base. Whether to add it to the base is §19 question 6.
- *Unverified:* the IAM permissions the AWS MCP Server's tools need
  beyond the services they call.

### 11.4 GitHub (mint, App; stage 2)

- **What the agent sees.** Env `GH_TOKEN` (an installation token, 1 h);
  the base already makes `gh` git's credential helper for github.com
  (`nix/guest/base/git.nix:38`), so `git push` works, and `gh` takes
  `GH_TOKEN` over stored credentials ([gh env](https://cli.github.com/manual/gh_help_environment)).
  MCP server `github`, http, through the proxy to
  `https://api.githubcopilot.com/mcp/` with the same token sealed
  ([GitHub MCP](https://raw.githubusercontent.com/github/github-mcp-server/main/README.md)).
- **What repose stores.** The installation id and the account login. The
  App's private key is repose's own (§7). Children are never stored.
- **Minting.** The api signs an App JWT (RS256, at most 10 minutes,
  [GitHub JWT](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app))
  and calls `POST /app/installations/<id>/access_tokens` with
  `repositories` and `permissions` from the scope ([GitHub tokens](https://docs.github.com/en/rest/apps/apps#create-an-installation-access-token-for-an-app));
  it asks the proxy to seal a copy (`POST /v1/seal`, `class: child`) for
  the MCP route, and pushes both. It mints again at 50 minutes.
- **What the owner sets up.** Installs repose's GitHub App on their user
  or organisation and picks repositories. An organisation on Copilot
  Business or Enterprise must allow "MCP servers in Copilot" ([GitHub MCP setup](https://docs.github.com/en/copilot/how-tos/provide-context/use-mcp-in-your-ide/set-up-the-github-mcp-server)).
- **To verify first.** GitHub's governance doc says App installation
  tokens are supported ([policies](https://raw.githubusercontent.com/github/github-mcp-server/main/docs/policies-and-governance.md)),
  but no doc shows one working against `api.githubcopilot.com`. The first
  item of stage 2 measures it. If it fails: the App's user-to-server
  token through §8.4's OAuth, else the local `github-mcp-server` started
  by `repose-mcp connector github`. §19 question 5.

### 11.5 Cloudflare (mint; stage 2)

- **What the agent sees.** MCP server `cloudflare`, http, through the
  proxy to `https://mcp.cloudflare.com/mcp` (the Code Mode API server)
  with a sealed child token as Bearer, which Cloudflare documents for
  automation ([Cloudflare MCP](https://raw.githubusercontent.com/cloudflare/mcp/main/README.md)).
  Env `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` for wrangler
  ([wrangler env](https://developers.cloudflare.com/workers/wrangler/system-environment-variables/)),
  the same child in plaintext, because wrangler talks to Cloudflare
  directly.
- **What repose stores.** The account id and the parent sealed: an
  account token with "Account API Tokens Edit".
- **Minting.** The proxy calls `POST /accounts/<id>/tokens` with the
  scope's `policies` and `expires_on` at the grant's end, named
  `repose-<grant id>` ([Cloudflare create token](https://developers.cloudflare.com/fundamentals/api/how-to/create-via-api/)),
  and returns the child sealed and, for the env, in plaintext. Never an
  IP condition: the MCP server refuses IP-filtered tokens. An account
  token needs "Account Resources: Read" for the MCP server, so every
  scope's policies include it. Revoke at the end; daily sweep.
- **What the owner sets up.** The parent token in the dashboard.

### 11.6 Azure (federate; stage 2)

- **What the agent sees.** Env `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`,
  `AZURE_FEDERATED_TOKEN_FILE`, read by `WorkloadIdentityCredential`
  ([azure-identity](https://learn.microsoft.com/en-us/python/api/azure-identity/azure.identity.workloadidentitycredential?view=azure-python)).
  `az login --service-principal --federated-token` from the guide ([az login](https://learn.microsoft.com/en-us/cli/azure/reference-index?view=azure-cli-latest#az-login)).
  MCP server `azure`, stdio, `repose-mcp connector azure`, starting the
  pinned Azure MCP Server locally; Microsoft hosts none ([Azure MCP 2.0](https://devblogs.microsoft.com/azure-sdk/announcing-azure-mcp-server-2-0-stable-release)).
- **What repose stores.** Tenant id and client id per scope.
- **What the owner sets up.** An app registration or a user-assigned
  managed identity, a federated credential with issuer
  `https://id.repose.run`, the connector's `sub` and audience
  `api://AzureADTokenExchange`, and role assignments. It takes minutes to
  propagate, with `AADSTS70021` meanwhile ([Entra](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations)).
- *Unverified:* whether `WorkloadIdentityCredential` reads the file again
  after the first exchange.

### 11.7 GCP (federate; stage 2)

- **What the agent sees.** `GOOGLE_APPLICATION_CREDENTIALS` pointing at an
  `external_account` file whose `credential_source.file` is the token
  file ([GCP WIF](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-other-providers)),
  and `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE` at the same file for
  `gcloud` ([gcloud auth login](https://docs.cloud.google.com/sdk/gcloud/reference/auth/login)).
  No MCP entry in stage 2: Google's managed MCP servers are one per
  service ([supported products](https://docs.cloud.google.com/mcp/supported-products)),
  and whether a federated access token works against them is
  *unverified*.
- **What repose stores.** The provider's resource name (the audience) and
  an optional service account email.
- **What the owner sets up.** A workload identity pool and an OIDC
  provider for `https://id.repose.run` mapping `google.subject` to
  `assertion.sub`, and either roles on `principal://` or a service
  account to impersonate with `roles/iam.workloadIdentityUser`.

## 12. Data model

Migration numbers are assigned at build time. All tables key to the
account.

```
connectors(
  id uuid pk, user_id, name text,              -- unique (user_id, name); ^[a-z][a-z0-9-]{1,31}$
  kind text,                                   -- github|aws|azure|gcp|cloudflare|grafana|coolify
  inputs jsonb,                                -- non-secret: url, role ARNs, ids, audience, region
  sealed bytea null,                           -- the sealed parent; null for federate and github
  sealed_key_id uuid null,                     -- connector_proxy_keys.id it is sealed to
  env_default bool,
  status text, status_reason text null, status_at timestamptz,   -- ok|expiring|broken
  created_at, updated_at)

connector_projects(connector_id, project_id)   -- no rows: every project may ask

connector_standing(connector_id, project_id, scope text, max_duration_s int)

connector_grants(
  id uuid pk, connector_id, project_id, guest_id, scope text,
  starts_at, expires_at, ended_at null, end_reason text null,
  question_id uuid null, granted_via text,     -- dashboard|link|cli|standing
  minted_handle text null)                     -- the provider's id for a minted child, never the value

connector_seals(sid uuid pk, grant_id, guest_id, expires_at, revoked_at null)

connector_proxy_keys(
  id uuid pk, box_public bytea, sign_public bytea,
  wrapped_seed bytea null,                     -- null once retired
  kv_key_version text, created_at, active_at null, retired_at null)
```

`questions` gains `grant_connector_id`, `grant_scope`,
`grant_duration_s`, and `kind` gains `grant`. `audit_log` gains
`connector_connect`, `connector_disconnect`, `connector_replace`,
`connector_grant_issue`, `connector_grant_end`, `connector_mint`,
`connector_child_revoke`, `connector_proxy_key_rotate`, ids only in
`detail`. There is no credential table at the proxy and no plaintext
column anywhere; `connector_seals` holds ids and times only.

## 13. Interfaces that change

Each change ships in the same commit as its code, and the old shape stays
accepted for one release (CLAUDE.md).

### 13.1 grpc-hostd.md (api ⇄ hostd)

- `UpdateConnectors {guest_id, connectors}`: the guest's whole set, as
  `UpdateSecrets` is. Each `ConnectorDelivery` is `{name, connector_id,
  kind, grant (none|live), grant_expires_unix, sealed (bytes, optional),
  files [{name, bytes}], env [{name, value}], mcp (bytes: the entry's
  JSON)}`. hostd keeps none of it on disk.
- `CreateGuest`, `StartGuest`, `Restore` carry `connectors` too.
- `Hello.features` gains `connector_forward` (hostd listens on vsock
  5300 and can reach the proxy); the api sends `UpdateConnectors` only to
  such a host. Stage 3 adds `Hello.connector_proxy_key`.
- `AgentQuestion` gains the `grant_*` fields.

### 13.2 vsock-guestd.md (hostd ⇄ guestd)

- `WriteConnectors`: the whole set, as `WriteSecrets`; writes
  `/run/repose/connectors/`, regenerates the env file, runs `repose-mcp
  sync`. Validation per request; one bad entry rejects the batch.
- `Ping.features` gains `connectors`; guestd refuses `--grant` and keeps
  9228 answering `proxy_unreachable` without it, as `question_secret`
  gates `--secret` (I-929).
- `Question` gains `grant` (connector, scope, duration_s).
- **The first guest-initiated vsock port**: guestd dials CID 2 port 5300,
  one HTTP/1.1 request per connection, for the connector path.

### 13.3 connector-proxy.md (new)

The payload of §5.3, its canonical JSON and signature; the request path
`/r/<connector id>/<path>` with `Repose-Sealed` and `Repose-Source`; the
management routes, api certificate only: `POST /v1/seal`, `/v1/derive`,
`/v1/mint`, `/v1/revoke`, `/v1/sweep`, `/v1/reseal`, `GET /v1/health`;
the error codes of §8.3; the response rewriting of §8.2.

### 13.4 api.md

- `GET, POST /v1/me/connectors`; `GET, PATCH, DELETE
  /v1/me/connectors/{name}`; `POST /v1/me/connectors/{name}/check`; `PUT
  /v1/me/connectors/{name}/projects`; `PUT
  /v1/me/connectors/{name}/standing`.
- `GET /v1/projects/{id}/connector-grants`; `POST` (the owner grants
  unasked); `DELETE .../{grant_id}`. Grant answers go through the
  existing question answer route and signed links.
- Stage 2: `GET /v1/connectors/github/setup` (the App's setup URL
  callback with `installation_id`).
- Public: `GET https://id.repose.run/.well-known/openid-configuration`,
  `GET https://id.repose.run/jwks.json`.
- Internal, proxy only: `GET /internal/connector-proxy/state` (revoked
  `sid`s, placements, every 5 s), `GET, POST /internal/connector-proxy/keys`,
  `POST /internal/connector-proxy/events`.
- Error codes: `connector_exists`, `connector_check_failed`,
  `connectors_not_enabled` (stage 1's account gate).

### 13.5 guest-conventions.md

`/run/repose/connectors/` and its files; `mcp.json` there; the connectors
source in "MCP registry" with adoption by URL; port 9228 in "Ports";
`repose-mcp connector NAME`; `repose-ask --grant` and exit 8; the env
precedence (a named secret wins).

### 13.6 host-conventions.md, db-schema.md, README.md

The vsock 5300 listener and the proxy address flag; the edge rule for
8446; the tables of §12; enums for connector kind, connector status,
grant end reasons (`expired|revoked|stopped|destroyed|restored|disconnected|replaced`)
and `granted_via`.

## 14. Logs, metrics, privacy

- Proxy and hostd log fields: connector id, kind, grant id, `sid`,
  project id, guest id, check outcome (`allowed`, `no_grant`,
  `bad_seal`, `not_signed`, `revoked`, `expired`, `wrong_guest`,
  `upstream_401`, `upstream_error`), status, duration, bytes. Never the
  path, query, headers, body, connector name (the user chose it) or URL
  (`docs/ops/OBSERVABILITY.md`).
- Metrics: requests and bytes by kind and outcome; discovery-path hits
  (§8.5 reads it); mints, revokes and sweeps; key unwraps; federation
  tokens signed.
- Relayed bytes leaving the control VM count toward the project's egress,
  as webhook replies do (old §12).
- The privacy policy gains one line: the connector proxy sees the
  requests an agent makes through a connector, in memory, and keeps none
  of them.

## 15. Stages

| Stage | What ships | Closes when |
|---|---|---|
| 1 | Proxy, sealed tokens, key wrap, hostd forward, guestd 9228 and `WriteConnectors`, MCP rendering and adoption, the no-OAuth rules and the per-agent test, grants with one-tap repeats and standing grants, the OIDC issuer, Coolify, Grafana, AWS; dashboard Settings, Connectors; `repose connectors`; docs. Open to accounts the admin enables | The owner deploys from a guest through Coolify's MCP, a triggered agent reads Grafana under a standing grant, and the owner releases the Mac mini host with the AWS connector, each on the owner's account |
| 2 | GitHub (App, mint, MCP; the measurement of §11.4 first), Cloudflare, Azure, GCP; the gate removed | Each connector's checklist, on a second account |
| 3 | An owned host's proxy in hostd (§6.3); OAuth through the proxy (§8.4); MCP tool allowlists for scopes (old §7.4 rule 3); the template format (old §7) | On request |

## 16. Build split for stage 1

Three slices, run in parallel, with no file in two slices. Slice A's
first commit is the contracts (both protos and their interface tables);
B and C start from it. Each item closes with the evidence it names,
pasted in the PR (CLAUDE.md, `docs/CHECKLIST.md`).

### Slice A: the api and the dashboard

Files: `proto/repose/hostd/v1/hostd.proto`, `proto/repose/guestd/v1/guestd.proto`
and their generated code; `internal/api/connectors/` (new),
`internal/api/oidc/` (new), `internal/api/questions/` (grant kind),
`internal/api/http/` (routes), `internal/db/migrations/` (new files),
`internal/fakes/api/`, `internal/fakes/hostd/`; `apps/web/src/routes/settings/connectors/`
(new), the question card for grants in `apps/web/src/routes/questions/`;
`docs/interfaces/grpc-hostd.md`, `vsock-guestd.md` (message tables
only), `api.md`, `db-schema.md`, `README.md`.

- [ ] Contracts commit: `UpdateConnectors`, `WriteConnectors`, the
      `grant` fields, `connector_forward`; `buf lint` and `go build ./...`
      output pasted; B and C name its sha.
- [ ] Migrations registered and applied: `\d connectors` (and each table
      of §12) from a test database, pasted.
- [ ] Connect, check, replace, disconnect for Coolify and Grafana, with
      the parent sealed through the proxy fake: an api test that
      greps the row and the api log for the token and finds nothing.
- [ ] `select` over every connector table after connecting shows no
      plaintext (output pasted).
- [ ] Grants: `repose-ask --grant` question, one tap for a repeat, the
      dashboard confirm for a first (an ntfy payload with buttons for the
      repeat and none for the first, pasted); standing grant issued at
      start; ended at stop with `sid`s on the revocation list (api test
      output).
- [ ] `UpdateConnectors` sent at create, start, restore, change, every
      6 h re-derive and every 30 min federation token; a resent
      `command_id` returns the stored result (test names and output).
- [ ] OIDC issuer: `curl https://id.repose.run/.well-known/openid-configuration`
      and `/jwks.json` on staging; a token verified with the JWKS by an
      independent tool (output pasted).
- [ ] Grafana mint and revoke through `/v1/mint` and `/v1/revoke`, and
      the sweep removing an orphan made by killing the api between mint
      and push (test output).
- [ ] The fakes refuse what the api refuses (`connector_exists`,
      `connectors_not_enabled`), per memory "fakes must mirror refusals":
      test names.
- [ ] Dashboard: Settings, Connectors list, connect pages for the three
      kinds, project list, standing grants, the grant question card;
      screenshots at 1440 and 390, both colour schemes, at 1x (CLAUDE.md
      "Judge visuals at real size").

### Slice B: the proxy and the host path

Files: `cmd/connector-proxy/` (new), `internal/connproxy/` (new: seal,
keys, server, mint processors for Grafana, rewrite, client used by the
api), `internal/hostd/connfwd/` (new) and its wiring in hostd's main and
command dispatch, `UpdateConnectors` relay in `internal/hostd/`;
`nix/hosts/` (hostd flags), `nix/edge/` (the 8446 rule); `ops/coolify/`
(`connector-proxy.env.example`, README section); `infra/azure/` (vault,
key, identity); `docs/interfaces/connector-proxy.md` (new),
`host-conventions.md`.

- [ ] Seal and open round trip; a blob sealed by a non-proxy key and a
      parent on the request path are refused; a tampered signature is
      refused (test names and output).
- [ ] Every §4.4 check has a test that fails it and reads the plain error
      and the log outcome (test output).
- [ ] Discovery paths 404 and upstream 401 rewritten, with no
      `WWW-Authenticate` in any response (test against a hostile
      upstream double, output pasted).
- [ ] A dial to a private, loopback or link-local address is refused
      (test output).
- [ ] Key: first-start generate, wrap, register; restart unwraps from the
      api's copy; rotation opens old and new, seals new; `reseal` moves a
      parent (test output, and a staging proxy log of one unwrap).
- [ ] hostd: a guest-initiated vsock connection on 5300 is tagged with
      that guest's id and a guest-sent `Repose-Source` is replaced (a
      hostd test with two fake guests, output).
- [ ] hostd relays `UpdateConnectors` to guestd and writes nothing to
      bbolt or disk (`grep` of the state dir after the test, pasted).
- [ ] SSE streams pass through unbuffered: an MCP `tools/call` with a
      streamed reply through hostd and proxy (timing output).
- [ ] Logs carry no path, header or body: `docs/CHECKLIST.md` greps over
      `internal/connproxy` and `internal/hostd/connfwd`, output pasted.
- [ ] Coolify resource file and the edge rule land; the VM test that
      sends a guest-range packet to 8446 reads the drop (I-1382's test
      extended).

### Slice C: the guest and the laptop CLI

Files: `internal/guestd/connectors/` (new: `WriteConnectors`, the 9228
listener, the vsock dial), `internal/guestd/secrets/` (the env file
merge), `internal/mcpreg/` (connectors source, adoption, status),
`cmd/repose-hook/` (`--grant`, `repose-mcp connector`), `nix/guest/base/`
(agent guide text, `mcp-grafana`, the tmpfs dir), the Ubuntu base's
equivalent files, `internal/cli/connectors.go` (new), `internal/cli/mcplist.go`;
`docs/interfaces/guest-conventions.md`, `docs/features/connectors.md`
(new), `apps/web/src/content/docs/connectors.md` (new), `cli.md`,
`agents.md`, `secrets.md`.

- [ ] `WriteConnectors` writes the files with the modes of §3.2, removes
      a connector absent from the set, and rejects a bad batch whole
      (guestd test output).
- [ ] The env file: a connector's `AWS_ROLE_ARN` reaches a new bash
      command; a named secret of the same name wins (guest test output).
- [ ] 9228: no blob answers `no_grant` without a network call; discovery
      paths 404 locally; with a blob the request reaches hostd with
      `Repose-Sealed` and without the agent's `Authorization` (test).
- [ ] mcpreg: connectors rendered for all six agents (the golden files of
      `internal/mcpreg/testdata`, updated); a user entry of the same name
      wins and status says `yours wins`; a laptop server of the same URL
      is adopted under its own name (test names).
- [ ] `repose-mcp connector grafana` and `aws` start their servers with
      the env of §11 (VM test transcript).
- [ ] The per-agent no-OAuth test of §8.5 for all six agents, transcript
      per agent pasted.
- [ ] `repose connectors` (list, add, rm, grant, revoke) against the fake
      api; `internal/cli/docs_test.go` passes with `cli.md` (output).
- [ ] The machine guide tells agents about `repose-ask --grant` and the
      connectors on the machine, rendered only where the command exists
      (`needs:` marker; rendered guide pasted).
- [ ] Public docs: `connectors.md` with each stage-1 connector's owner
      setup, the errors of §8.3 and the limits; `secrets.md`'s connectors
      section (diff pasted).

## 17. Live work for the release conductor

None of this can be done by a builder.

1. **Infra (tofu):** the `connectors` Key Vault, the `connector-wrap` RSA
   key, the proxy's identity with Get and UnwrapKey on it only, and the
   issuer's RSA signing key with the api's identity allowed to sign.
2. **Control VM:** the `connector-proxy` Coolify resource from
   `ops/coolify`, port 8446 mapped on `10.200.3.4` and `10.255.255.1`
   only, its env (vault URL, identity, api address); the first start
   registers the key; check the unwrap in Key Vault's log.
3. **DNS and routing:** `id.repose.run` to the api's public route, with
   a certificate from a public CA; confirm AWS can fetch the JWKS.
4. **Host switch:** hostd with `connector_forward` on host-02.
5. **Edge switch:** the 8446 forward rule (owned hosts only).
6. **Base publish:** guestd, `repose-hook`, `mcpreg`, the guide,
   `mcp-grafana`, on both bases.
7. **Account gate:** enable connectors on the owner's account for
   stage 1.
8. **Owner's provider settings, with the owner:** Coolify API and MCP on
   and a token; Grafana service accounts and the parent token; the AWS
   OIDC provider and role from the dashboard's CloudFormation link.
9. **Stage 2:** register repose's GitHub App (permissions per scope, no
   webhook, setup URL to the api), its private key into the api's env;
   a Cloudflare parent token; an Azure app registration and a GCP pool on
   the owner's accounts to test.

## 18. Decisions

Reserved with `ops/dev/release-queue id`; entries are written by the
builder of each stage, not here.

| Id | Decision | Amends |
|---|---|---|
| I-1834 | Connectors: an account-level provider connection, used by a project's machine under a grant; the name "connector" and the noun `repose connectors`, with no synonym; "integration" retired for this feature | R2-8 and I-697 (a second kind of account-level credential); the 2026-11-26 integrations proposal |
| I-1836 | The connector proxy runs on the control plane as its own process; the edge holds no credential and only routes an owned host's mTLS on 8446 | I-1382's forward list |
| I-1838 | Sealed tokens: NaCl sealed box to the proxy's X25519 key, JSON payload, proxy Ed25519 signature on children, parent and child classes, binding to account, project and guest, `exp` and `sid`, revocation list; what is taken from and changed against the Tokenizer (§5.2) | |
| I-1840 | Proxy key management: one seed, HKDF to the two keys, wrapped by `connector-wrap` in its own Key Vault, stored wrapped in Postgres, read through the api, rotation with a previous key; an owned host's proxy key is new at every hostd start, in memory only | I-653's custodian pattern, by analogy |
| I-1842 | Where connector credentials live: sealed parents in Postgres, children and federation tokens on guest tmpfs, the proxy keeps a credential only for one request; no fourth home | CLAUDE.md and features/secrets.md, by reading, not by exception |
| I-1844 | The guest path: guestd on `127.0.0.1:9228`, the first guest-initiated vsock port (5300), hostd's attestation in `Repose-Source`, mTLS to the proxy; guests get no route to the control plane | vsock-guestd.md "no network listener"; Ports |
| I-1846 | Each connector is its own MCP entry from `/run/repose/connectors/mcp.json`, `from: repose`, rendered by `sync` into every agent's user file; present with or without a grant; a running agent restarts to see a new connector | I-553, I-555 |
| I-1848 | Collisions: the user's entry of the same name wins and `repose mcp ls` says so; two accounts at one provider take distinct names at connect; a laptop server of the connector's upstream URL is adopted under its own name | I-556, I-558 |
| I-1850 | No OAuth reaches an agent: 404 on discovery paths in guestd and the proxy, no 401 or `WWW-Authenticate` passed through, the errors of §8.3, and the per-agent test at every agent bump | |
| I-1852 | Grants: `repose-ask --grant`, the `grant` question kind and exit 8; one tap for a repeat and a dashboard confirm for a first or wider grant; grants end at stop; standing grants per project and scope; account-wide by default with a project list | I-929's "no notification answers", for grants only |
| I-1854 | repose is an OIDC issuer at `https://id.repose.run`, RS256 with a Key Vault key, `sub = repose:connector:<id>`, tokens of 1 h refreshed every 30 min; AWS, Azure and GCP federate | |
| I-1856 | Minting: children named `repose-<grant id>`, recorded by handle, never stored, revoked at the grant's end, swept daily; Grafana and Cloudflare mint on the proxy from a sealed parent; GitHub mints in the api with repose's App key | |
| I-1858 | Static tokens are relayed sealed (Coolify); self-hosted URLs follow old §8.3 (https, public address, not a repose domain, a check before save); private upstreams refused | |
| I-1860 | `UpdateConnectors` and `WriteConnectors` deliver the whole set; connector env joins the file `BASH_ENV` loads, a named secret of the same name winning; one env default per kind | I-475, I-697 |
| I-1862 | Stage 1's connectors (Coolify, Grafana, AWS) and stage 2's (GitHub, Cloudflare, Azure, GCP), the per-account gate in stage 1 and `connectors_not_enabled` | |
| I-1864 | Connector logs and metrics (ids only), egress metering for relayed bytes, and the privacy policy line | OBSERVABILITY.md |

## 19. Questions for the owner

None blocks the build; each is built as the first answer and can change.

1. **One tap for repeats, dashboard confirm for firsts and wider
   scopes.** Built. The alternative is one tap for everything, which is
   faster and weaker.
2. **Grants end at `repose stop`.** Built, with standing grants for
   unattended work. The alternative keeps a grant across a stop until
   its time ends.
3. **Account-wide by default, with a project list.** Built.
4. **Stage 1 behind a per-account gate** until stage 2 opens it. Built,
   so the owner's account proves the three connectors first.
5. **GitHub's fallback** if installation tokens do not work against
   GitHub's MCP server: the App's user token through OAuth (acts as the
   user, refreshes) or the local `github-mcp-server` (no proxy for MCP).
   Proposed: the user token.
6. **Cloud CLIs in the base.** `aws`, `az` and `gcloud` are not in the
   Nix base, and the closure has about 1 GiB of room. Proposed: not in
   the base; the guide says how to get each, and the erofs menu already
   has `awscli`.
7. **Sealing in the browser.** The dashboard could seal a pasted token
   with the proxy's public key, so the api never sees it. Proposed: later;
   the api sees it once today, as it sees a named secret.
8. **Child lifetime.** 12 h, re-derived at 6 h. Shorter costs more pushes
   and narrows what a stolen child is worth.

## 20. What could not be verified, and what to check

| Claim | Check |
|---|---|
| GitHub App installation tokens work against `api.githubcopilot.com/mcp/` | Mint one for a test installation and call `initialize` and `tools/list` with it (stage 2, first item) |
| Cloud Hypervisor on Linux delivers a guest's connect to CID 2 port 5300 on `<guest dir>/vsock.sock_5300` | A hostd test on staging; the Mac substrate answers the same convention (I-1664) |
| Where each agent stores MCP OAuth tokens, and that none starts OAuth behind a 404 and a rewritten 401 | §8.5's test, in a test guest |
| `WorkloadIdentityCredential` reads the token file again | Run a 2 h Azure SDK loop on a guest with the 30-minute push |
| A federated access token works against Google's MCP servers | Exchange through STS and call `https://run.googleapis.com/mcp` |
| AWS session tags from a generic issuer's token | `aws sts assume-role-with-web-identity` with the tags claim, then read the session's tags |
| IAM permissions the AWS MCP Server needs | Its docs' permission page, then a least-privilege role on the owner's account |
| The first Coolify version with built-in MCP | Coolify's release notes; the owner's instance answers `/mcp` |
| `mcp-grafana` takes an `http://` URL and fits the closure | Run it against the proxy; `nix path-info -S` |
| Cloudflare's `bindings.` and `observability.` servers take API tokens | Call each with a token |
| Claude Code's project scope beats a user-scope entry of the same name | Two entries, one `claude mcp list` |
| Key Vault sign throughput for issuer tokens | A load test at the fleet's grant count times two per hour |

## 21. Risks

- **The proxy is one process on one VM.** If it is down, relayed
  connectors fail with `proxy_unreachable`; federated and minted env
  credentials keep working. A Coolify redeploy is a short outage.
- **Approval fatigue** (old §18): one-tap repeats are what a tired owner
  taps. The cooldown and the first-grant confirm limit it.
- **Agents change their OAuth behaviour.** A release that probes OAuth
  before the first request or on any error would slip past rule 2; the
  per-agent test at each bump catches it.
- **Provider drift.** A provider can change its MCP auth (Cloudflare
  moved from `/sse` to `/mcp` and stopped listing two servers). The daily
  check request per connector and the `upstream_401` count show it.
- **Egress through the control VM.** Every relayed byte leaves the
  control VM. The meter shows it per project; an owned host's proxy
  (stage 3) moves its share off.

## Sources

Read on 2026-11-30.

- Fly.io Tokenizer source, `github.com/superfly/tokenizer` at `b6d819bc`:
  `README.md`, `secret.go`, `tokenizer.go`, `authorizer.go`,
  `processor.go`, `request_validator.go`, `docs/FlyTokenizer.md`,
  `LICENSE`; [Tokenized tokens](https://fly.io/blog/tokenized-tokens/)
- GitHub: [MCP server README](https://raw.githubusercontent.com/github/github-mcp-server/main/README.md),
  [policies](https://raw.githubusercontent.com/github/github-mcp-server/main/docs/policies-and-governance.md),
  [MCP setup](https://docs.github.com/en/copilot/how-tos/provide-context/use-mcp-in-your-ide/set-up-the-github-mcp-server),
  [installation tokens](https://docs.github.com/en/rest/apps/apps#create-an-installation-access-token-for-an-app),
  [App JWT](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app),
  [as an installation](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app-installation),
  [gh env](https://cli.github.com/manual/gh_help_environment)
- AWS: [OIDC providers](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_create_oidc.html),
  [AssumeRoleWithWebIdentity](https://docs.aws.amazon.com/STS/latest/APIReference/API_AssumeRoleWithWebIdentity.html),
  [condition keys](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_iam-condition-keys.html),
  [SDK assume role](https://docs.aws.amazon.com/sdkref/latest/guide/feature-assume-role-credentials.html),
  [AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md),
  [its OAuth](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/oauth-authentication.md),
  [botocore utils](https://github.com/boto/botocore/blob/develop/botocore/utils.py)
- Azure: [federation considerations](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations),
  [workload identity federation](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation),
  [client credentials](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow),
  [az login](https://learn.microsoft.com/en-us/cli/azure/reference-index?view=azure-cli-latest#az-login),
  [WorkloadIdentityCredential](https://learn.microsoft.com/en-us/python/api/azure-identity/azure.identity.workloadidentitycredential?view=azure-python),
  [Azure MCP Server 2.0](https://devblogs.microsoft.com/azure-sdk/announcing-azure-mcp-server-2-0-stable-release)
- GCP: [WIF with other providers](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-other-providers),
  [gcloud auth login](https://docs.cloud.google.com/sdk/gcloud/reference/auth/login),
  [MCP supported products](https://docs.cloud.google.com/mcp/supported-products),
  [MCP auth](https://docs.cloud.google.com/mcp/authenticate-mcp)
- Cloudflare: [MCP servers](https://developers.cloudflare.com/agents/model-context-protocol/mcp-servers-for-cloudflare/),
  [cloudflare/mcp README](https://raw.githubusercontent.com/cloudflare/mcp/main/README.md),
  [create token via API](https://developers.cloudflare.com/fundamentals/api/how-to/create-via-api/),
  [wrangler env](https://developers.cloudflare.com/workers/wrangler/system-environment-variables/)
- Grafana: [service account API](https://grafana.com/docs/grafana/latest/developers/http_api/serviceaccount/),
  [service accounts](https://grafana.com/docs/grafana/latest/administration/service-accounts/),
  [mcp-grafana](https://raw.githubusercontent.com/grafana/mcp-grafana/main/README.md),
  [Grafana Cloud MCP](https://grafana.com/docs/grafana-cloud/ai-tools/mcp-servers/cloud-mcp/)
- Coolify: [MCP setup](https://coolify.io/docs/mcp/setup),
  [API authorization](https://coolify.io/docs/api-reference/authorization),
  [permissions](https://coolify.io/docs/api-reference/permissions)
- In this repository: `docs/proposals/2026-11-26-integrations.md`,
  `docs/features/secrets.md`, `docs/interfaces/README.md`,
  `docs/interfaces/guest-conventions.md` ("MCP registry", "Ports"),
  `docs/interfaces/vsock-guestd.md`, `docs/interfaces/grpc-hostd.md`,
  `docs/interfaces/host-conventions.md`, `nix/guest/base/agent-guide.nix`,
  `nix/guest/base/browser.nix`, `internal/mcpreg/`, `internal/cli/mcplist.go`,
  `ops/coolify/README.md`, DECISIONS I-653, I-686, I-1382, I-1386, I-553,
  I-555, I-929
