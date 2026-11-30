# Connectors: connect a provider once, every agent can use it (proposal, 2026-11-30)

**Status: proposal, for the owner's rulings and the builders. Docs only;
no product code.** Research and design session `cn-design` for board card
ENG-287, 2026-11-30. Revised the same day after critic cn-critic-design
(findings F1 to F24, `/mnt/nixstore/sharing/cn-critic-design/findings.md`)
and the mini-conductor's rulings on each. It supersedes
`docs/proposals/2026-11-26-integrations.md` where the two differ, and
reuses that file's sections where they still hold (cited as "old §N").
The owner's rulings of 2026-11-30 (ENG-287 comments, 12:49 to 13:09)
override the old proposal. Each item that changes behaviour needs its
`DECISIONS.md` entry (§18; ids I-1834 to I-1864, even, are reserved and
assigned below; slice A writes all sixteen as stubs). Code references
are to branch `connectors` at `4f81b3e1`. The Fly.io Tokenizer was read
from its source, `github.com/superfly/tokenizer` at `b6d819bc`
(2026-11-18). Provider facts were read in the providers' docs on
2026-11-30; each carries a link, and facts nobody confirmed are marked
*unverified*.

## Headline

- **A connector is one provider account, connected once on the
  dashboard for the whole repose account.** Each project's machine can
  then use it under a grant. The name is fixed: connector, `repose
  connectors`. It replaces "integration" for this feature everywhere.
- **The edge holds no credential.** A credential the guest must not hold
  is added by a **connector proxy** on the control plane (the control VM,
  private, behind WireGuard). The path is: agent, `127.0.0.1:9228` in the
  guest (guestd), vsock to hostd, mutual TLS to the proxy, TLS to the
  provider. hostd vouches for which guest sent the request. The edge only
  routes that TLS for a host the customer owns and cannot read it.
- **Sealed tokens, the Tokenizer pattern, from v1.** The guest holds a
  credential sealed to the proxy's public key and cannot open it. The
  proxy holds one private key, unwrapped from Key Vault into memory, and
  no credential table. Postgres holds the long-lived credential only
  sealed to the proxy. §5 names what we take from the Tokenizer's source
  and what we change.
- **No gateway.** Each connector is its own MCP server entry in every
  agent's config, `FROM repose` in `repose mcp ls`. The entry is a small
  stdio shim, `repose-mcp connector NAME`, built on the forward's shim
  (I-557): it answers `initialize` and `tools/list` from a cache, so the
  server is healthy in every agent with or without a grant, and only a
  `tools/call` without a grant gets the plain `no_grant` error. An agent
  that is already running sees a newly connected connector after a
  restart.
- **MCP first.** Coolify (`https://<your Coolify>/mcp`), Cloudflare
  (`https://mcp.cloudflare.com/mcp`) and GitHub
  (`https://api.githubcopilot.com/mcp/`) are reached as the provider's
  own MCP server. Grafana's `mcp-grafana` runs in the guest pointed at the
  proxy. AWS's and Azure's MCP servers run in the guest on federated
  credentials.
- **Three ways to make the credential.** Federate (AWS, Azure, GCP
  trust repose as an OIDC issuer; nothing is stored; the scope is in the
  token's `sub`, so a `viewer` token cannot assume an `editor` role), mint
  (GitHub App installation tokens, Grafana service account tokens,
  Cloudflare API tokens; minted once per grant and before expiry, every
  handle recorded and revoked), and a static token relayed sealed
  (Coolify).
- **No agent ever starts its own OAuth.** Agents see only the stdio
  shim. On the HTTP path behind it, guestd and the proxy answer 404 on
  every OAuth discovery path and never pass a provider 401 or
  `WWW-Authenticate` through.
- **No fourth home.** Sealed parents, sealed children and minted
  children are ciphertext in Postgres; children and federation tokens
  are files on the guest's tmpfs. The proxy keeps a credential only for
  one request (§7). A compromised api still reaches every connector, as
  it reaches every named secret today (§6.2).
- **All seven connectors are this program.** Slices A, B and C build the
  proxy, the sealed tokens, the guest path and the owner's three
  (Coolify, Grafana, AWS) end to end on the owner's account. Slice D
  adds GitHub, Cloudflare, Azure and GCP and starts when any of A, B or C
  has merged (§16).

## Summary

| Question | Answer |
|---|---|
| What the owner does | Connects a provider once, under Settings, Connectors: installs repose's GitHub App, pastes a token and a URL, or trusts `https://id.repose.run` in a cloud account |
| What the agent sees | An MCP server per connector (`github`, `coolify`, `grafana`, `aws`, ...), always present, through the shim; for CLIs, stable env names that point at files (`AWS_WEB_IDENTITY_TOKEN_FILE`), a git credential helper for the GitHub App's repositories, and `CLOUDFLARE_API_TOKEN` for wrangler |
| How a machine gets one | A grant: `repose-ask --grant coolify "deploy the fix"`, one tap for a repeat, a dashboard confirm for a first or wider grant, or a standing grant the owner sets for a project |
| Where a relayed request goes | Shim → `http://127.0.0.1:9228/<connector>/...` (guestd) → vsock → hostd → mTLS → connector proxy → provider |
| What the guest holds | Sealed children (unopenable), minted children for the grant's life or an hour, federation tokens of an hour, all on tmpfs |
| What Postgres holds | Connector rows, non-secret inputs, sealed parents and sealed children (opened only by the proxy), minted children as ciphertext under the account's data key, every minted handle, grant rows, seal ids |
| What the proxy holds | One key seed in memory; a revocation list and a placement list pulled from the api; no credential |
| What the edge holds | Nothing; it routes an owned host's mTLS to the proxy |
| Slices A, B, C | Proxy, sealing, guest path, grants, issuer; Coolify (static, sealed), Grafana (mint, sealed), AWS (federate) |
| Slice D | GitHub (mint, App), Cloudflare (mint), Azure and GCP (federate) |
| Out of scope | SaaS MCP servers (Linear, Gmail, Drive), which arrive through the user's own Claude account connectors; Anthropic hosts (never relayed, old §8.4); owned Macs in this program ("not on this host", §4.5) |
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
| No gateway; one MCP entry per connector | MCP entries appeared and vanished with grants (old §6.5) | Entries exist for every connector the project may use, grant or not, through a shim that answers the list methods from a cache (§3) |
| MCP first | Templates relayed REST first, MCP in stage 2 (old §14) | MCP servers are the main surface |
| Collisions: the user's entry wins; laptop servers of the same URL are adopted | A laptop server of the same name won (old §6.5) | The same, plus adoption by URL (§3.4) |
| OAuth through the proxy, never visible to an agent | Not addressed | §8 |
| Stage 1 is GitHub, AWS, Azure, GCP, Cloudflare, Grafana, Coolify | Coolify and Kaneo first | All seven in this program, the owner's three first (§15, §16) |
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
- Mint (old §6.2), changed by F4: each mint is recorded by its handle,
  named uniquely, stored as ciphertext and re-pushed rather than minted
  again (§5.4).
- Federate (old §6.3): repose as an OIDC issuer at `id.repose.run`
  with a Key Vault key, now with the scope in the `sub` (§10).
- Self-hosted URL rules (old §8.3): https, a public address, not a repose
  domain, a check request before save.
- Anthropic is never relayed (old §8.4).
- The template format (old §7) is deferred. Connectors are Go
  definitions shaped like data (§11), so a template format can come later
  without a rewrite.
- The transparent mode (old §6.4) stays out.

## 2. The model

### 2.1 Words

- **Connector**: one provider account connected to one repose account.
  It has a kind (`github`, `aws`, `azure`, `gcp`, `cloudflare`,
  `grafana`, `coolify`), a name chosen at connect, non-secret inputs (a
  URL, role ARNs, an installation id), maybe a sealed parent credential,
  and a status (`ok`, `expiring`, `broken`). Its name is also its MCP
  server name. A name matches `^[a-z][a-z0-9-]{1,31}$` and is none of
  `mcpreg.Reserved` (`sync`, `run`, `status`, `hold`, `help`, `relay`)
  nor a platform server name (`playwright`, `chrome-devtools`,
  `repose-agents`, or any other name in `/etc/repose/mcp.json`).
- **Grant**: permission for one project's machine to use one connector
  at one scope until a time. Old §4.1.
- **Scope**: a named preset per kind, mapped to the provider's own
  permissions: which IAM role, which Grafana service account, which
  installation-token permissions. There is no proxy-side rule engine;
  the provider enforces the scope (§11).
- **Sealed parent**: the connector's long-lived credential (a Coolify
  token, a Grafana admin service account token, a Cloudflare token that
  can create tokens), sealed to the proxy. It lives in Postgres and never
  leaves the api and the proxy.
- **Sealed child**: what a guest holds for a relayed grant. Sealed and
  authenticated by the proxy, bound to the guest, the project and the
  account, with an expiry and a seal id (`sid`). Stored in Postgres with
  its grant and re-pushed from there.
- **Delivery**: what a granted machine gets: `relay` (a sealed child,
  used through the proxy), `mint` (a short-lived provider token on
  tmpfs, used directly from the guest), `federate` (an OIDC token file
  on tmpfs).

### 2.2 Account-wide, with a project list

A connector belongs to the account, as an account secret does (I-697).
Every project may ask for a grant unless the owner narrows the connector
to a project list. Open question 3 (§19); built as the default.

## 3. What the agent sees

### 3.1 One MCP entry per connector, always a shim

guestd writes `/run/repose/connectors/mcp.json` from the set the api
pushes (§13). It has the shape of `/etc/repose/mcp.json`, plus a
`connectors` map that sync, the shim and `repose-mcp status` read:

```json
{"version": 1,
 "mcpServers": {
   "coolify": {"type": "stdio", "command": "repose-mcp", "args": ["connector", "coolify"]},
   "grafana": {"type": "stdio", "command": "repose-mcp", "args": ["connector", "grafana"]},
   "aws":     {"type": "stdio", "command": "repose-mcp", "args": ["connector", "aws"]}},
 "connectors": {
   "coolify": {"id": "0193...", "kind": "coolify", "transport": "relay",
               "upstream_mcp": "https://dash.example.com/mcp",
               "grant": "live", "grant_expires": "2026-11-30T18:00:00Z",
               "cache": {"initialize": {...}, "tools": [...], "fetched": "..."}},
   "grafana": {"id": "0193...", "kind": "grafana", "transport": "local", "grant": "none"},
   "aws":     {"id": "0193...", "kind": "aws", "transport": "local", "grant": "live"}}}
```

Every entry is the stdio shim `repose-mcp connector NAME`, the shape the
platform rule allows in a system layer (command and args only, I-553)
and the shape `repose-mcp run NAME` already has. It holds no secret and
no URL, so no agent ever talks HTTP to a connector and none can start
OAuth against one (§8).

**The shim** reuses the forward's shim (`internal/mcpshim`, I-557; its
cache file is `forward/NAME.json`, `internal/mcpreg/registry.go:74`
`Forward{Initialize, Tools}`):

1. It answers `initialize`, `tools/list` and `ping` from the cache: the
   delivery's `cache` for a remote server, which the api fills at connect
   and at the daily check (through the proxy for a relayed connector,
   with the minted token for a minted one), or, for a server that runs in
   the guest, the last answers the shim saw, kept in
   `~/.repose/mcp/connector/NAME.json`. Before a local server has ever
   run, it answers a minimal `initialize` and an empty tool list, and
   sends `notifications/tools/list_changed` once the server is up.
2. A `tools/call` while the connector has no live grant gets a result
   with `isError` and the `no_grant` text of §8.3. Nothing leaves the
   guest.
3. With a live grant it connects: for a **relay** or **direct**
   connector, an MCP session over Streamable HTTP to
   `http://127.0.0.1:9228/<name>/mcp`; for a **local** connector, it
   starts the pinned server (§11) with the env from the grant's files. It
   replays the agent's `initialize`, then passes messages both ways, as
   the forward's shim does after its link comes up. The local server
   starts when the grant's files appear, watched with inotify, so a grant
   given mid-session needs no restart.
4. When the grant ends it closes the session or stops the server, and
   goes back to step 2.
5. Any failure on the way is the plain text of §8.3 in an `isError`
   result, never the server's own message (F12: `mcp-grafana`'s status
   errors, botocore's "Unable to locate credentials").

`mcpreg` (I-555) gains a source, **connectors**, read from that file and
reported as `from: repose`, as the owner ruled. The browser servers'
`/etc/repose/mcp.json` is built into the image and cannot hold
per-account servers, so connectors render through `sync` into each
agent's own user-level file (`~/.claude.json`, `~/.codex/config.toml`,
opencode's `opencode.json`, the Gemini CLI and agy extensions,
`agents/pi.json`). I-1846 records this choice (F24). The ownership rule
is unchanged: sync writes a name only where the file has no entry or has
the value repose wrote.

`repose-agent-setup` already runs `sync` before every agent start, so a
newly connected connector reaches each agent at its next start. guestd
also runs `sync` when the pushed set changes, so an agent started later
has it.

### 3.2 The cost of always present

Every connector the project may use loads its tool list into every
agent, granted or not (F20). A Cloudflare or GitHub server lists dozens
of tools, which costs context in every session. The owner's ruling keeps
present-without-grant as the rule, because a grant must not need a
restart. The project list (§2.2) is the lever: a connector narrowed away
from a project is not rendered there.

### 3.3 Env and files, for CLIs

A CLI that talks to its provider directly needs a real credential in
the guest. guestd writes it as a file under `/run/repose/connectors/<name>/`
(0400, owner `dev`, tmpfs).

**No rotating value goes into env.** The file `BASH_ENV` loads keeps up
to 16 earlier values per name so that a long-lived process holding one
still matches (I-475, `guest-conventions.md` "secrets.refresh"); a value
rotated hourly would pass 16 in about 13 hours and leave long-lived
agents with an expired one (F14). So env carries only stable values: a
file's path, a role ARN, an account id. A credential that rotates lives
in a file the tool reads at each use (`AWS_WEB_IDENTITY_TOKEN_FILE`, the
git credential helper of §11.4). A value in env changes at most once per
grant (Cloudflare's token, minted for the grant's whole life).

A named secret of the same env name wins, as a project secret wins over
an account secret (I-697). When the account has two connectors of one
kind, only the one marked **env default** sets env names; the other is
reachable through its MCP entry and its files. The default is the first
connected; the dashboard changes it.

Sealed children are written as `/run/repose/connectors/<name>/sealed`,
0400 root: only guestd reads them. `dev` has passwordless sudo, so this
is tidiness, not a boundary; the seal is the boundary.

### 3.4 Collisions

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
  ignored) is rendered under the laptop's name as that connector's shim,
  without the laptop's headers and their `${X}` needs. The name stays the
  user's, so permission rules that name it keep working. The connector's
  own name is then not rendered, so the same tools never appear twice.
  `repose mcp ls` shows `gh-remote  laptop  claude, codex, ...  through
  connector github`. Adoption happens only while the project may use the
  connector.

### 3.5 `repose mcp ls`

`repose-mcp status --json` gains `connector` (the connector's name) on a
row that comes from a connector or was adopted by one, and these
`state` parts: `no grant`, `grant ends 18:00`, `broken: replace it at
https://repose.run/settings/connectors`, `yours wins: <where>`, `through
connector <name>`, `not on this host` (§4.5). `FROM` keeps its five
values (I-558).

## 4. The connector proxy and the network path

### 4.1 One relayed request

```
shim ── http://127.0.0.1:9228/coolify/mcp ──▶ guestd (in the guest, root)
   guestd: no live child? answer no_grant here. Else add Repose-Sealed: <child>,
           strip Authorization, Cookie, Proxy-*, Repose-*; path /r/<connector id>/mcp
guestd ── vsock CID 2 port 5300, HTTP/1.1 ──▶ hostd (on the host)
   hostd: the socket says which guest (Cloud Hypervisor's <guest dir>/vsock.sock_5300);
          strip any Repose-Source, add Repose-Source: guest=<guest_id>
hostd ── HTTP/2 over mutual TLS, host client certificate ──▶ connector proxy
   fleet host: control VM VNet address 10.200.3.4:8446
   owned host: 10.255.255.1:8446 through the WireGuard hub on the edge (routed, not read)
proxy: check cert, freshness, placement, seal, MAC, binding, expiry, sid; inject;
       rewrite 401s; 404 on OAuth discovery
proxy ── TLS, verified against the public CAs, public addresses only ──▶ https://dash.example.com/mcp
```

A **direct** connector (GitHub, Cloudflare; §11) stops at guestd: guestd
adds the minted token from the connector's file and dials the provider
itself, from the guest's own egress, with the same discovery 404s and 401
rewrite. A sealed copy would add nothing there, since the guest already
holds the plaintext for its CLI (F17).

### 4.2 Why vsock and hostd, and not a guest network route

- **hostd knows the sender for certain.** A guest-initiated vsock
  connection arrives on that guest's own Unix socket on the host. No
  address can be spoofed, and nothing depends on NAT. This is the
  Tokenizer's `fly_src_auth`, where Fly's proxy vouches for the source
  machine (`authorizer.go:234-314`), with hostd in Fly's proxy's place.
- **Guests get no route to the control plane.** `guest_fwd` keeps
  dropping private ranges (`nix/hosts/nftables.nix`), and I-1382
  excluded the guest range from the hub on purpose. Nothing changes in
  nftables on a host.
- **hostd never sees a credential.** It sees the sealed child, which it
  cannot open, and the request body, which it could read anyway as the
  guest's hypervisor. The injected credential exists only past hostd, on
  the proxy.
- **One path for both bases.** The erofs guest runs the same guestd.

hostd keeps an HTTP/2 connection pool to the proxy, at most 32 open
streams per guest, request bodies up to 10 MiB, responses streamed
unbuffered (MCP replies are server-sent events). The vsock listener uses
the existing per-guest socket directory (`internal/hostd/ch/ch.go:81`),
reachable by the hypervisor's user (`internal/hostd/guest/unit.go:131`).

### 4.3 Where the proxy runs

A fifth Coolify resource on the control VM, `connector-proxy`: its own
binary (`cmd/connector-proxy`) and Dockerfile, port `8446` mapped on the
VNet address and the WireGuard address like `api-grpc`'s 8443
(`ops/coolify/README.md`), never on the public IP. It is a separate
process from the api so that the key seed is in one process's memory.

It runs as a container, not a systemd unit (F22): the resource sets the
memory swap limit equal to the memory limit (no swap) and `ulimit core=0`
(no core dumps). The control VM has no managed identity, so the proxy
reaches Key Vault as an app registration of its own with a client secret
in its Coolify env, a platform secret like the api's own. Its server
certificate and the api's client certificate come from the api's CA; the
proxy tells an api certificate from a host certificate by the leaf's
common name, as `pki.RequireClientName` does
(`internal/api/pki/pki.go:235`): `connector-api` may call only the
management routes, and a host certificate only the request path.

For a host the customer owns, the edge forward chain gets one more rule
of the I-1382 shape: `iifname "wg0" oifname "wg0" ip saddr <hostCIDR> ip
daddr 10.255.255.1 tcp dport 8446 accept`. The edge routes that mutual
TLS and cannot read it. On a fleet host hostd dials the VNet address, as
it does for gRPC.

Later (stage 2), an owned host may run the proxy inside its own hostd
(§6.3).

### 4.4 What the proxy checks, in order

1. The client certificate's common name says api or host; a host
   certificate gives the host id.
2. **Freshness, failing closed** (F9): the proxy's copy of the api's
   revocation and placement lists is less than 30 s old. If the api has
   not answered for 30 s, the proxy refuses every relayed request with
   `proxy_unreachable` until it has, rather than honour a `sid` that may
   have been revoked.
3. `Repose-Source` names a guest that the placement list puts on that
   host. The lists are pulled from the api every 5 s, like the edge's
   webhook table.
4. `Repose-Sealed` opens with the current key or the previous one (§6).
5. The payload's MAC (§5.3) verifies under the proxy's own key. A blob
   sealed by anyone else (anyone can seal, since the key is public) is
   refused, so a guest cannot turn the control VM into an egress for its
   own traffic.
6. The binding matches: payload `guest_id` equals the source guest,
   `connector_id` equals the path's, `exp` is in the future, and `sid` is
   not on the revocation list.
7. The upstream origin is the one sealed in the payload. The guest never
   picks the host.
8. The dial goes through the api's own public-only dialer, imported from
   `internal/api/notify/egress.go` (`PublicClient`, `publicOnly`, I-444)
   and not modified, so it refuses every address that file refuses,
   `100.64.0.0/10` and `168.63.129.16` included (F6). The client follows
   no redirect: a 3xx goes back to the caller as it came. TLS always.
9. The credential is injected as the payload says (header and format;
   the Tokenizer's `inject_processor`, `processor.go:184-214`), and every
   `Repose-*`, `Proxy-*`, `Authorization` and `Cookie` header from the
   guest is dropped first.
10. The response is rewritten as §8 says.

A failed check answers a plain error (§8.3) and logs the check's name,
never the request.

### 4.5 Where it does not run in this program

- **Owned Macs.** The Mac substrate handles only host-initiated vsock
  connections today: `cmd/repose-vm/main.swift:583-616` answers
  CONNECT lines from hostd and has no `VZVirtioSocketListener` for a
  guest's connect (F7). On a guest of a Mac host, relayed connectors show
  `not on this host` in `repose mcp ls` and on the dashboard, and the
  shim answers that text. Federated and direct connectors still work
  there, since they need no proxy. The listener is a card, not part of
  this program.

### 4.6 Failure modes (F9)

| Failure | What happens |
|---|---|
| The api is down | The proxy keeps serving for 30 s on its last lists, then refuses relayed requests (fail closed). Direct and federated connectors keep working until their tokens expire |
| The proxy is down | Relayed requests answer `proxy_unreachable`. **A guest start never waits on the proxy**: the api pushes the sealed children it stored (§5.4), and a grant that needs a derive or a mint first starts with the connector showing `grant pending` until the call succeeds; the api retries with backoff |
| hostd restarts | At start, with the reconcile, hostd binds `vsock.sock_5300` again for every running guest, before it sends `Hello`. guestd retries its dial once a second for up to 10 s, then answers `proxy_unreachable` |
| guestd restarts | It reads `/run/repose/connectors/` back; the shim reconnects |
| A key rotation is half done | The proxy opens with either key; nothing is refused |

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

**Taken as is:** the NaCl sealed box to the proxy's X25519 public key
and the 32-byte key; JSON inside the box; the `inject` processor's header
and format; the response sealing idea (a token the proxy fetches is
sealed before it leaves); private upstreams refused and TLS always;
stripping the carrying headers; redacted logging; refusing CONNECT.

**Asymmetric sealing stays** (F16 rejected by the mini-conductor). A
symmetric key that only the proxy holds would be simpler, but then only
the proxy could seal. Sealing to a public key is the owner's ruling 3,
and it lets the api seal a parent, and later the dashboard seal a pasted
token in the browser (§19 question 7), without either being able to open
it.

**Changed, and why:**

1. **The upstream is sealed, not chosen.** The payload carries one
   origin, and the guest addresses `/r/<connector id>/<path>`. The
   Tokenizer lets the client name the host and checks it against an
   allowlist. A fixed origin leaves nothing to match.
2. **Auth is hostd's attestation plus a sealed binding**, the
   `fly_src_auth` shape: `guest_id`, `project_id`, `account_id` in the
   payload, checked against the guest hostd names. No `bearer_auth`: the
   guest would keep the bearer next to the blob, which adds nothing.
3. **Only children the proxy made work on the request path.** The
   payload carries an HMAC-SHA256 under a MAC key derived from the
   proxy's seed. The Tokenizer accepts any blob sealed to its key
   (`OPEN_PROXY` off only means a request must carry one). Ours refuses
   a blob it did not make, so a guest cannot seal its own and use the
   control plane's address. A MAC is enough: the proxy is the only party
   that ever checks it, so no public signing key is needed, and the first
   version's separate Ed25519 key is dropped. Stage 2's owned-host proxy,
   which must check children the control plane made, adds a signature
   then.
4. **Parents and children.** A parent never reaches a guest; the proxy
   derives children from it on the api's request. This generalises the
   Tokenizer's response sealing into a management call (§5.4).
5. **Expiry and revocation.** Each child has `exp` and `sid`; the proxy
   pulls a revocation list from the api. The Tokenizer's secrets do not
   expire.
6. **The key is wrapped by Key Vault, rotates, and its rows are chained
   by the proxy** (§6). The Tokenizer reads one hex key from the
   environment.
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
    `client_credentials` (no connector here needs them), `github_app`
    (the App's private key is repose's own and serves every account, so
    it is never sealed into a tenant's blob; the api mints, §11.4),
    `inject_hmac`, `inject_body`. `oauth2` with its refresh subtoken
    comes back in stage 2 for providers that need OAuth (§8.4).

**Not imported.** The Tokenizer is a goproxy forward proxy, and its
module pulls Fly's macaroon and flysrc packages. Ours is a reverse proxy
keyed by connector. We write `internal/connproxy` on
`golang.org/x/crypto/nacl/box` and `crypto/hmac`, and credit the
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
 "kid": "proxy key id", "mac": "base64 HMAC-SHA256 over the canonical JSON without mac"}
```

The seed gives two keys by HKDF-SHA256 with fixed labels: the X25519
private key and the MAC key. A parent has `"class": "parent"`, no guest,
project, `exp` or `mac`, and carries the provider credential and what
minting needs (for Grafana, the service account ids). The proxy accepts a
parent only on the management routes, from the api's certificate, and a
child only on the request path. Each payload is at most 8 KiB.

### 5.4 Lifecycle (F4)

- **Connect.** The dashboard sends the token to the api once, over TLS.
  The api seals it to the proxy's public key as a parent and stores it in
  `connectors.sealed`. It keeps no plaintext. The proxy's `POST
  /v1/check` runs the connect check with it and returns the MCP cache.
- **Grant goes live.** For a relayed connector the api calls `POST
  /v1/derive` with the parent and the binding; the proxy builds the child
  with `exp = min(grant end, now + 12 h)` and a new `sid`, MACs it, seals
  it and returns it. For a minted connector the api mints (§11) once. The
  api **stores** the sealed child in `connector_grants.sealed_child`, and
  a minted plaintext child as ciphertext under the account's data key,
  the box named secrets use, in `connector_children`, with its handle.
- **Re-push, not re-make.** Every start, restore, Hello reconcile and
  set change pushes the stored children as they are. No mint or derive
  happens on a push.
- **Before expiry, and only then.** The api derives a new child 2 h
  before a sealed child's `exp`, and mints a new provider child 10
  minutes before a minted one expires (GitHub's hour). Each mint gets a
  unique name, `repose-<grant id>-<n>`, and its own `connector_children`
  row, so no name repeats and no handle is lost.
- **Grant ends** (expiry, revoke, `repose stop`, destroy, restore,
  disconnect). The api records the end, adds the grant's live `sid`s to
  the revocation list, revokes **every** recorded handle of the grant at
  the provider, deletes the stored children, and pushes the set without
  them. The proxy refuses a revoked `sid` within 5 s. A daily sweep
  revokes any handle whose grant has ended and lists each provider's
  `repose-*` children to catch one with no row (a crash between mint and
  insert).
- **A parent changes** (the owner replaces the token, or a refresh
  rotates it). The api stores the new parent, derives new children for
  every live grant, and pushes them, as `UpdateSecrets` pushes a changed
  secret.

## 6. Key management

### 6.1 The control-plane proxy's key

- **One seed.** A 32-byte random seed. HKDF-SHA256 derives the X25519
  sealing key and the MAC key from it. "The proxy holds one private key"
  is literally one secret.
- **Wrapped by Key Vault, as I-653 wraps the image key.** RSA-OAEP-256
  by a `connector-wrap` key in a vault of its own (`connectors_keyvault_name`
  in tofu): access policies are vault-wide, so neither the api nor any
  host gets anything on it. The proxy's app registration has Get and
  UnwrapKey, nothing else. Key Vault's audit log records each unwrap.
- **Stored wrapped in Postgres**, in `connector_proxy_keys` with the
  public key. The proxy has no database access: it reads the rows from
  the api over mTLS (`GET /internal/connector-proxy/keys`), unwraps at Key
  Vault, and keeps the seed in memory only.
- **Chained by the proxy** (F5). Each row carries a MAC by the previous
  active seed's MAC key over the new row's public key, key id and
  creation time. The first row's public-key fingerprint is pinned in the
  proxy's own Coolify env (`CONNECTOR_PROXY_ROOT_KEY`), set once by the
  conductor. The proxy refuses any row that does not chain back to the
  pinned one, so the api, which serves the rows, cannot plant a seed of
  its own or start a rotation the proxy did not make.
- **First start.** If no key exists, the proxy generates a seed, wraps it
  with the public half of `connector-wrap` (wrapping needs only Get, as
  hostd's freeze wrap does), posts the row, and prints the fingerprint
  for the conductor to pin.
- **Rotation.** `repose-admin connectors rotate-key` asks the proxy to
  make a new seed, chained to the current one. The proxy then opens with
  either key and seals and MACs with the new one. The api re-seals every
  parent through `POST /v1/reseal` and derives new children within 12 h.
  The old key is retired after that, and its row keeps only the public
  half. Yearly, or at once after a suspected exposure.

### 6.2 What a compromise reaches, said plainly (F5)

The issuer's signing and the GitHub App's minting stay in the api for
this program, by the mini-conductor's ruling. So:

| Compromised | Reaches |
|---|---|
| Postgres dump or backup | Sealed parents and children, useless without the seed; minted children as ciphertext, useless without Key Vault; nothing usable |
| The api process | **Every connector.** It signs OIDC tokens for any connector's `sub`, so it can assume any role that trusts `id.repose.run`; it holds the GitHub App key and can mint for any installation; it holds the data keys for stored minted children; it is the proxy's management client, so it can derive children from any parent; it runs the CA, so it can issue a host certificate and name any placement. This is what a compromised api reaches for named secrets today. The key chain stops it from replacing the proxy's key, nothing more |
| A guest | Its own sealed children (useless off that guest), its own minted children and federation tokens until they expire |
| A fleet host | Sealed children of its guests and the minted children it relays in pushes; it can ask the proxy only for guests placed on it |
| The edge | Nothing; it routes ciphertext |
| The proxy, running | Every relayed credential it sees while compromised |
| Key Vault and Postgres together | Every parent and stored child: the same blast radius as named secrets |

What sealing buys is that a database dump, a backup, the edge and the
hosts reach nothing. Moving issuer signing and App minting into the
proxy would narrow the api's reach; it is a later card, not this program
(§21).

### 6.3 An owned host's proxy (stage 2)

When an owned host runs the proxy in its own hostd (the owner's ruling
allows it), hostd makes a **new X25519 key at every start, in memory
only**, and reports its public half in `Hello`. The control-plane proxy
derives that host's children sealed to the host's key and signs them
with an Ed25519 key added then, whose public half reaches the host in the
Register answer. After a hostd restart the api derives again for every
guest on the host within one reconcile. Nothing is written to the host's
disk, so I-1386's Keychain question does not arise.

## 7. Where credentials live: still three homes

CLAUDE.md allows named secrets two homes (ciphertext in Postgres, files
on a tmpfs in the guest), tool logins one (copied over SSH), and no
fourth place, with I-653's parked image as the one signed-off exception.
Connectors stay inside that:

- **Ciphertext in Postgres:** sealed parents and sealed children (under
  the proxy's key, which the api cannot open), and minted children (AES-GCM
  under the account's data key, as named secrets are, `internal/api/secrets/secrets.go`).
- **Files on the guest's tmpfs:** sealed children, minted children and
  federation tokens under `/run/repose/connectors/`, removed when the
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
- **Federation stores nothing.** Postgres keeps role ARNs and ids.
- **The GitHub App's private key is repose's own**, a platform credential
  in the api's environment like the Polar and Resend keys.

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

1. **Agents see only the stdio shim** (§3.1), never a URL, so an agent
   has nothing to run OAuth against.
2. On the HTTP path behind the shim, which scripts and `curl` may also
   use, guestd and the proxy both answer **404** to any path that
   contains `/.well-known/oauth-protected-resource`,
   `/.well-known/oauth-authorization-server`,
   `/.well-known/openid-configuration`, and to `/register`, `/authorize`
   and `/token` at the connector's root. guestd answers first, so the
   request never leaves the guest.
3. Neither guestd (direct connectors) nor the proxy (relayed) **passes a
   provider 401 or a `WWW-Authenticate` header through.** A 401 from
   upstream becomes `connector_broken`; the proxy tells the api (`POST
   /internal/connector-proxy/events`, `auth_failed`), guestd tells it
   through hostd as a guest event, and the api marks the connector
   `broken` and notifies the owner once.
4. A server in the guest that insists on a token (mcp-grafana) gets the
   placeholder `repose-connector`, which the proxy strips.

### 8.3 The errors an agent reads

Plain, short, one action. The shim returns them as an `isError` tool
result, so the agent shows the text. On the HTTP path, HTTP 403 or 502
with `{"error": code, "message": text}`.

| Code | Text |
|---|---|
| `no_grant` | `This machine has no grant for the coolify connector. Ask for one: repose-ask --grant coolify "<why>"` |
| `grant_pending` | `The grant for the coolify connector is being set up. Try again in a minute.` |
| `connector_broken` | `The coolify connector's token stopped working. The account owner can replace it at https://repose.run/settings/connectors.` |
| `grant_ended` | `The grant for the coolify connector ended. Ask again: repose-ask --grant coolify "<why>"` |
| `proxy_unreachable` | `The connector proxy did not answer. Try again in a minute.` |
| `upstream_unreachable` | `dash.example.com did not answer.` |
| `not_on_this_host` | `The coolify connector does not work on machines on this host yet.` |
| `forbidden` | `dash.example.com refused this request.` (HTTP 403: the provider answered 401 to one path moments after the same grant's credential worked, so the path refused it, not the token; nothing is marked broken. Added in slice B, critic cr-cn-proxy P2-4, P3-C) |

### 8.4 OAuth where a provider needs it (stage 2)

None of the seven needs OAuth: each provider's MCP server or API takes a
token (§11). For a later provider whose MCP server takes only OAuth
(Grafana Cloud's hosted server, `https://mcp.grafana.com/mcp`, documents
OAuth 2.1 with PKCE only), repose does the OAuth once on the dashboard,
and the code exchange goes through the proxy so the api never sees the
tokens: the Tokenizer's `oauth2` processor with its refresh subtoken
(`processor.go:320-370`) and response sealing (`:716-790`). The api asks
the proxy to refresh before expiry; the proxy returns the new parent
sealed, the api stores it in the same transaction that drops the old one
(refresh tokens that rotate die at first use), derives children and
pushes them. A failed refresh marks the connector `broken`.

### 8.5 How we verify it, per agent

The guest ships six agents (`internal/mcpreg/registry.go` `Agents`):
claude, codex, gemini, agy, opencode, pi. Against a **hostile
upstream**, a test double that answers 401 with `WWW-Authenticate: Bearer
resource_metadata=...` to a bad token and serves all the discovery paths:

1. With no grant, the agent lists the connector's tools from the cache
   and a call prints `no_grant` with its command.
2. With a good token, one call succeeds.
3. With a bad token, the agent prints `connector_broken` and no URL to
   open; the counter of discovery-path hits shows only guestd's 404s, and
   the double's `/authorize` and `/token` saw no request.
4. No OAuth state appears in the agent's own files, checked in a **test
   guest with a test login** only. Where each agent keeps MCP OAuth
   tokens is *unverified* and is the first thing the test pins down.
   A tenant's login share is never opened for this.

Slice C runs this as a VM test for all six (builder evidence); the
conductor runs it once on a real guest (§17). It runs again at every
agent version bump (`bump-agents.sh`).

## 9. Grants and approval

Old §5 holds, with these settings. The three items the owner left open
are built as the recommended default and listed in §19.

- **Asking.** `repose-ask --grant CONNECTOR [--scope S] [--for D]
  REASON...` (old §5.1). Exit codes are `repose-ask`'s: 3 no answer, 4
  no notification channel is on for the owner, 5 denied, 6 answered in
  the terminal, 7 still open; and a new 8 for a connector that does not
  exist or that this project may not use (F23). A `grant` question in
  `questions`, carrying the asking agent's `agent_id` (I-1768).
- **One tap for a repeat; a dashboard confirm for a first or wider
  grant** (old §5.2). One tap uses the signed reply links plain
  questions use. A grant carries no value, so I-929's "no notification
  answers a secret question" does not apply to it.
- **Grants end at `repose stop`** (old §5.4), and at expiry, revoke,
  destroy, restore and disconnect.
- **Standing grants.** The owner can set, per connector and project,
  "grant `viewer` for up to 8 h at every start, without asking". The api
  issues the grant at each start and records it (`granted_via =
  standing`). This is what lets a triggered agent work at 3 a.m. with
  nobody to tap: the owner's Grafana first responder. It is old §5.2's
  auto-approve, narrowed to one project and one scope, and set only on
  the dashboard.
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
  the only algorithm Entra has tested for federation ([Entra](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations)).
  Rotation publishes the new key in the JWKS a day before it signs.
- **The scope is in the `sub`** (F1): `sub =
  repose:connector:<connector id>:scope:<scope>`. A guest holds the raw
  token file and the role ARNs are not secret, and AWS cannot condition
  a trust policy on a custom claim, so a scope that lived anywhere but
  the `sub` would not be enforced: a `viewer` token could assume the
  `editor` role. With the scope in the `sub`, each role trusts only its
  own scope's `sub`:
  - **AWS**: each role's trust policy pins `<provider>:aud` and
    `<provider>:sub` with `StringEquals` ([AWS condition keys](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_iam-condition-keys.html)).
    The CloudFormation link makes one role per scope, each pinned to its
    own `sub`.
  - **Azure**: one federated credential per scope, on that scope's app
    registration or managed identity, with that scope's `sub`; exact
    match, no wildcards, at most 20 per identity ([Entra](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations)).
  - **GCP**: each scope's roles are granted to
    `principal://iam.googleapis.com/projects/<n>/locations/global/workloadIdentityPools/<pool>/subject/<that scope's sub>`,
    or that scope's service account allows impersonation only by that
    principal.
- **Other claims**: `iss`, `aud` per cloud (AWS: the value the owner
  registers, default `sts.amazonaws.com`; Azure:
  `api://AzureADTokenExchange`; GCP: the provider's resource name),
  `iat`, `exp = iat + 1 h`, and `repose_project`, `repose_guest` for
  logs. The `sub` holds ids only: CloudTrail logs it, and AWS asks for no
  personal data there ([STS](https://docs.aws.amazon.com/STS/latest/APIReference/API_AssumeRoleWithWebIdentity.html)).
- **Delivery**: while a grant lives, the api signs a fresh token every
  30 minutes and pushes it as `/run/repose/connectors/<name>/token`; the
  env names point at the file and never change. The SDKs read the file
  again when they refresh (botocore reads it on every assume call,
  [botocore](https://github.com/boto/botocore/blob/develop/botocore/utils.py)).
  At the grant's end the file goes; credentials an SDK already holds die
  by their own duration, which the role caps (AWS: 1 h by default).
- **What this gives**: no AWS, Azure or GCP secret anywhere in repose.
  The scope is the role the owner wrote, in the owner's own account.
- **Per-project narrowing** inside a cloud, beyond repose's own project
  list, would use AWS session tags or a GCP attribute condition on
  `repose_project`; session tags from a generic issuer are *unverified*,
  and nothing here depends on them.

## 11. The connectors

Each connector is a Go definition in `internal/connectors/<kind>.go`
with the fields old §7.3's template had (inputs, delivery, transport,
scopes, check request, MCP entry), so a template format can come later.

### 11.1 Coolify (static token, relayed sealed; slices A, B, C)

- **What the agent sees.** MCP server `coolify`, the shim, relaying to
  Coolify's own MCP server at `https://<your Coolify>/mcp`, Streamable
  HTTP, Bearer API token ([Coolify MCP](https://coolify.io/docs/mcp/setup)).
  REST through the same path for scripts:
  `http://127.0.0.1:9228/coolify/api/v1/...`. No env, no plaintext.
- **What repose stores.** The URL in `inputs`; the API token as a sealed
  parent; each grant's sealed child.
- **What the owner sets up.** On a self-hosted Coolify an admin turns on
  API access and, separately, "API and MCP" under Settings, Advanced, and
  MCP for the team (on by default); then makes a token under Keys &
  Tokens, API Tokens ([Coolify MCP](https://coolify.io/docs/mcp/setup),
  [Coolify auth](https://coolify.io/docs/api-reference/authorization)).
- **Scope.** The token's own permissions and resource limits
  ([permissions](https://coolify.io/docs/api-reference/permissions)). An
  owner who wants both a read-only and a deploy grant connects two tokens
  as two connectors (`coolify-read`, `coolify`). Coolify warns that a
  `write` token can deploy host bind mounts; the connect screen says so.
- **Connect check.** `GET /api/v1/teams/current` and the MCP list
  methods through the proxy's `/v1/check`; old §8.3's URL rules.
- *Unverified:* the first Coolify version with built-in MCP.

### 11.2 Grafana (mint, relayed sealed; slices A, B, C)

- **What the agent sees.** MCP server `grafana`, the shim, which starts
  the pinned `mcp-grafana` through `uvx mcp-grafana==<pin> -t stdio`
  (`uv` is in the base, `nix/guest/base/tool-list.nix:32`; F19) with
  `GRAFANA_URL=http://127.0.0.1:9228/grafana` and the placeholder token
  ([mcp-grafana](https://raw.githubusercontent.com/grafana/mcp-grafana/main/README.md)).
  Every Grafana API call goes through the proxy, which injects the minted
  child. No plaintext in the guest, and nothing added to the base
  closure.
- **What repose stores.** The URL; the ids of the service accounts each
  scope mints on (`viewer`, `editor`); the parent sealed (a service
  account token allowed to create tokens for those accounts:
  `serviceaccounts:write`, org Admin by default in OSS,
  `fixed:serviceaccounts:creator` with RBAC, [Grafana service accounts](https://grafana.com/docs/grafana/latest/administration/service-accounts/));
  each grant's sealed child and its handles.
- **Minting.** At grant start the api calls the proxy's `POST /v1/mint`;
  the proxy opens the parent and calls `POST /api/serviceaccounts/<id>/tokens`
  with `{"name": "repose-<grant id>-<n>", "secondsToLive": <grant length>}`
  ([Grafana API](https://grafana.com/docs/grafana/latest/developers/http_api/serviceaccount/)),
  seals the child token into a child blob, and returns it with the
  token's id as the handle. The plaintext never leaves the proxy. A grant
  longer than 12 h gets its child re-derived around the same token; the
  token is minted once. At the grant's end `POST /v1/revoke` deletes each
  handle.
- **What the owner sets up.** Two service accounts with the roles the
  scopes mean, and one parent token. The connect page lists the steps.
- **Why not Grafana Cloud's hosted MCP.** It takes OAuth only, counts
  each user as an active Assistant user, and is in public preview
  ([Grafana Cloud MCP](https://grafana.com/docs/grafana-cloud/ai-tools/mcp-servers/cloud-mcp/)).
- *To measure:* that `mcp-grafana` takes an `http://` URL.

### 11.3 AWS (federate; slices A, B, C)

- **What the agent sees.** Env `AWS_ROLE_ARN`,
  `AWS_WEB_IDENTITY_TOKEN_FILE=/run/repose/connectors/aws/token`,
  `AWS_ROLE_SESSION_NAME=repose-<guest id prefix>` and `AWS_REGION` when
  given ([AWS SDKs](https://docs.aws.amazon.com/sdkref/latest/guide/feature-assume-role-credentials.html)).
  MCP server `aws`, the shim, which starts AWS's SigV4 proxy for the
  managed AWS MCP Server, `https://aws-mcp.<region>.api.aws/mcp`, GA
  2026-05-06 ([AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md)),
  through `uvx` at a pinned version, signing with the federated
  credentials. No proxy: the guest already holds short-lived AWS
  credentials. The package's exact name (the docs say
  `mcp-proxy-for-aws`; the critic read `mcp-proxy-for-aws-cli`) and
  whether it takes web-identity credentials, which its docs only imply,
  are slice C's first measurement (F18).
- **What repose stores.** Role ARNs per scope, the audience, the region.
  Nothing secret.
- **What the owner sets up.** An IAM OIDC identity provider for
  `https://id.repose.run` with the audience, and a role per scope pinned
  to that scope's `sub` (§10). The dashboard gives a CloudFormation
  quick-create link that makes all of it. The link's roles include the
  IAM actions the AWS MCP Server needs, which §17 item 0 settles.
- **The aws CLI** is not in the Nix base; the erofs menu has `awscli`
  (`internal/menu/catalog.yaml`). The machine guide names how to get it on
  each base (§19 question 6).

### 11.4 GitHub (mint, App, direct; slice D)

- **What the agent sees.** MCP server `github`, the shim, direct to
  `https://api.githubcopilot.com/mcp/` with the installation token added
  by guestd ([GitHub MCP](https://raw.githubusercontent.com/github/github-mcp-server/main/README.md)).
  For git: a credential helper, `repose-mcp git-credential github`, that
  answers only for the installation's repositories. **No `GH_TOKEN`.**
- **Why no `GH_TOKEN`** (F14). `gh` takes `GH_TOKEN` over its stored
  login ([gh env](https://cli.github.com/manual/gh_help_environment)), and
  the CLI carries the laptop's `gh` login into the guest
  (`internal/cli/creds.go:24`). That login can reach repositories the App
  is not installed on; a `GH_TOKEN` from the App would hide it and fail
  every push outside the installation. A rotating hourly `GH_TOKEN` would
  also outrun I-475's 16 values (§3.3). So `gh` stays the user's.
- **How git falls through to the user's login.** guestd sets, in the
  system git config, `credential.https://github.com.useHttpPath = true`
  and puts the repose helper before the base's `!gh auth git-credential`
  (`nix/guest/base/git.nix:38`). For a `get` whose path is
  `<owner>/<repo>` in the installation, the helper prints the current
  installation token read from `/run/repose/connectors/github/token`;
  for anything else it prints nothing, and git asks the next helper,
  which is `gh` with the user's login. The token is read at each call, so
  rotation never touches env. With no installation and no `gh` login, git
  fails as it does today.
- **What repose stores.** The installation id and its repository list
  (refreshed hourly with the token); each minted token as ciphertext with
  its handle. The App's private key is repose's own (§7).
- **Minting.** The api signs an App JWT (RS256, at most 10 minutes,
  [GitHub JWT](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app))
  and calls `POST /app/installations/<id>/access_tokens` with
  `repositories` and `permissions` from the scope ([GitHub tokens](https://docs.github.com/en/rest/apps/apps#create-an-installation-access-token-for-an-app)),
  at grant start and 10 minutes before each token's hour ends.
  Installation tokens cannot be named; the handle is the token's expiry
  and its SHA-256, and revoke is `DELETE /installation/token` with the
  token itself.
- **What the owner sets up.** Installs repose's GitHub App on their user
  or organisation and picks repositories. An organisation on Copilot
  Business or Enterprise must allow "MCP servers in Copilot" ([GitHub MCP setup](https://docs.github.com/en/copilot/how-tos/provide-context/use-mcp-in-your-ide/set-up-the-github-mcp-server)).
- **First item: the `ghs_` measurement.** GitHub's governance doc says
  App installation tokens are supported ([policies](https://raw.githubusercontent.com/github/github-mcp-server/main/docs/policies-and-governance.md)),
  but no doc shows one working against `api.githubcopilot.com`. Slice D
  starts by asking the conductor to mint one for a test installation and
  call `initialize` and `tools/list` with it. If it fails: §19 question 5.

### 11.5 Cloudflare (mint, direct; slice D)

- **What the agent sees.** MCP server `cloudflare`, the shim, direct to
  `https://mcp.cloudflare.com/mcp` (the Code Mode API server) with the
  child token added by guestd as Bearer, which Cloudflare documents for
  automation ([Cloudflare MCP](https://raw.githubusercontent.com/cloudflare/mcp/main/README.md)).
  Env `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` for wrangler
  ([wrangler env](https://developers.cloudflare.com/workers/wrangler/system-environment-variables/)).
  The token is minted for the grant's whole life, so it changes once per
  grant. No sealed copy (F17).
- **What repose stores.** The account id; the parent sealed (an account
  token with "Account API Tokens Edit"); each child as ciphertext with
  its handle.
- **Minting.** On the proxy, from the sealed parent: `POST
  /accounts/<id>/tokens` with the scope's `policies` and `expires_on` at
  the grant's end, named `repose-<grant id>-<n>` ([Cloudflare create token](https://developers.cloudflare.com/fundamentals/api/how-to/create-via-api/)).
  The proxy returns the child in plaintext to the api over mTLS, since the
  guest needs it for wrangler; the api stores it as ciphertext and pushes
  it. Never an IP condition: the MCP server refuses IP-filtered tokens.
  Every scope's policies include "Account Resources: Read", which the MCP
  server needs for an account token. Revoke each handle at the end.
- **What the owner sets up.** The parent token in the dashboard.

### 11.6 Azure (federate; slice D)

- **What the agent sees.** Env `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`,
  `AZURE_FEDERATED_TOKEN_FILE`, read by `WorkloadIdentityCredential`
  ([azure-identity](https://learn.microsoft.com/en-us/python/api/azure-identity/azure.identity.workloadidentitycredential?view=azure-python)).
  `az login --service-principal --federated-token` from the guide ([az login](https://learn.microsoft.com/en-us/cli/azure/reference-index?view=azure-cli-latest#az-login)).
  MCP server `azure`, the shim, starting the pinned Azure MCP Server
  locally; Microsoft hosts none ([Azure MCP 2.0](https://devblogs.microsoft.com/azure-sdk/announcing-azure-mcp-server-2-0-stable-release)).
- **What repose stores.** Tenant id and client id per scope.
- **What the owner sets up.** Per scope, an app registration or a
  user-assigned managed identity with a federated credential for issuer
  `https://id.repose.run`, that scope's `sub` and audience
  `api://AzureADTokenExchange`, and its role assignments. It takes
  minutes to propagate, with `AADSTS70021` meanwhile ([Entra](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations)).
- *Unverified:* whether `WorkloadIdentityCredential` reads the file again
  after the first exchange.

### 11.7 GCP (federate; slice D)

- **What the agent sees.** `GOOGLE_APPLICATION_CREDENTIALS` pointing at an
  `external_account` file whose `credential_source.file` is the token
  file ([GCP WIF](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-other-providers)),
  and `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE` at the same file for
  `gcloud` ([gcloud auth login](https://docs.cloud.google.com/sdk/gcloud/reference/auth/login)).
  No MCP entry yet: Google's managed MCP servers are one per service
  ([supported products](https://docs.cloud.google.com/mcp/supported-products)),
  and whether a federated access token works against them is
  *unverified*; slice D measures it and adds entries if it does.
- **What repose stores.** The provider's resource name (the audience) and
  an optional service account email per scope.
- **What the owner sets up.** A workload identity pool and an OIDC
  provider for `https://id.repose.run` mapping `google.subject` to
  `assertion.sub`, and per scope the roles on that scope's `principal://`
  (§10) or a service account to impersonate.

## 12. Data model

Migration numbers are assigned at build time. All tables key to the
account.

```
connectors(
  id uuid pk, user_id, name text,              -- unique (user_id, name); §2.1's rule
  kind text,                                   -- github|aws|azure|gcp|cloudflare|grafana|coolify
  inputs jsonb,                                -- non-secret: url, role ARNs per scope, ids, audience, region
  sealed bytea null,                           -- the sealed parent; null for federate and github
  sealed_key_id uuid null,                     -- connector_proxy_keys.id it is sealed to
  mcp_cache jsonb null,                        -- initialize and tools/list, from connect and the daily check
  env_default bool,
  status text, status_reason text null, status_at timestamptz,   -- ok|expiring|broken
  created_at, updated_at)

connector_projects(connector_id, project_id)   -- no rows: every project may ask

connector_standing(connector_id, project_id, scope text, max_duration_s int)

connector_grants(
  id uuid pk, connector_id, project_id, guest_id, scope text,
  starts_at, expires_at, ended_at null, end_reason text null,
  question_id uuid null, granted_via text,     -- dashboard|link|cli|standing
  sealed_child bytea null, sealed_child_exp timestamptz null)

connector_children(                            -- every minted child, one row per mint
  id uuid pk, grant_id, handle text,           -- the provider's id, never the value
  ciphertext bytea null,                       -- under the account data key; null for a sealed-only child
  expires_at, revoked_at null, created_at)

connector_seals(sid uuid pk, grant_id, guest_id, expires_at, revoked_at null)

connector_proxy_keys(
  id uuid pk, box_public bytea,
  wrapped_seed bytea null,                     -- null once retired
  chain_mac bytea null,                        -- by the previous key; null for the pinned first
  kv_key_version text, created_at, active_at null, retired_at null)
```

`questions` gains `grant_connector_id`, `grant_scope`,
`grant_duration_s`, and `kind` gains `grant`. `audit_log` gains
`connector_connect`, `connector_disconnect`, `connector_replace`,
`connector_rename`, `connector_grant_issue`, `connector_grant_end`,
`connector_mint`, `connector_child_revoke`, `connector_proxy_key_rotate`,
ids only in `detail`. There is no credential table at the proxy and no
plaintext column anywhere.

## 13. Interfaces that change

Each change ships in the same commit as its code, and the old shape stays
accepted for one release (CLAUDE.md).

### 13.1 grpc-hostd.md (api ⇄ hostd)

- `UpdateConnectors {guest_id, connectors}`: the guest's whole set, as
  `UpdateSecrets` is. Each `ConnectorDelivery` is `{name, connector_id,
  kind, transport (relay|direct|local), grant (none|pending|live),
  grant_expires_unix, sealed (bytes, optional), files [{name, bytes}],
  env [{name, value}], mcp_cache (bytes), state (ok|broken|not_on_this_host)}`.
  hostd keeps none of it on disk.
- `CreateGuest`, `StartGuest`, `Restore` carry `connectors` too.
- `Hello.features` gains `connector_forward` (hostd listens on vsock
  5300 and can reach the proxy). A host without it (an owned Mac today)
  gets relayed connectors as `not_on_this_host`.
- `AgentQuestion` gains the `grant_*` fields; guest events gain
  `connector_auth_failed` (a direct connector's 401).

### 13.2 vsock-guestd.md (hostd ⇄ guestd)

- `WriteConnectors`: the whole set, as `WriteSecrets`; writes
  `/run/repose/connectors/`, regenerates the env file, sets the git
  helper (§11.4), runs `repose-mcp sync`. Validation per request; one bad
  entry rejects the batch.
- `Ping.features` gains `connectors`; guestd refuses `--grant` without
  it, as `question_secret` gates `--secret` (I-929).
- `Question` gains `grant` (connector, scope, duration_s).
- **The first guest-initiated vsock port**: guestd dials CID 2 port 5300,
  one HTTP/1.1 request per connection, for the relayed path.

### 13.3 connector-proxy.md (new)

The payload of §5.3, its canonical JSON and MAC; the key rows and their
chain; the request path `/r/<connector id>/<path>` with `Repose-Sealed`
and `Repose-Source`; the management routes, api certificate only: `POST
/v1/check`, `/v1/derive`, `/v1/mint`, `/v1/revoke`, `/v1/sweep`,
`/v1/reseal`, `/v1/rotate`, `GET /v1/health`; the error codes of §8.3;
the response rewriting of §8.2; the freshness rule of §4.4.

### 13.4 api.md

- `GET, POST /v1/me/connectors`; `GET, PATCH, DELETE
  /v1/me/connectors/{name}` (PATCH renames, sets the env default, replaces
  the token); `POST /v1/me/connectors/{name}/check`; `PUT
  /v1/me/connectors/{name}/projects`; `PUT /v1/me/connectors/{name}/standing`;
  `GET /v1/me/connectors/{name}/grants`.
- `GET /v1/projects/{id}/connector-grants`; `POST` (the owner grants
  unasked); `DELETE .../{grant_id}`. Grant answers go through the
  existing question answer route and signed links.
- Slice D: `GET /v1/connectors/github/setup` (the App's setup URL
  callback with `installation_id`); `GET /v1/me/connectors/aws/template`
  and its Azure and GCP equivalents (the setup a scope needs, with its
  `sub`).
- Public: `GET https://id.repose.run/.well-known/openid-configuration`,
  `GET https://id.repose.run/jwks.json`.
- Internal, proxy only: `GET /internal/connector-proxy/state` (revoked
  `sid`s, placements, every 5 s), `GET, POST /internal/connector-proxy/keys`,
  `POST /internal/connector-proxy/events`.
- Error codes: `connector_exists`, `connector_name_reserved`,
  `connector_check_failed`, `connectors_not_enabled` (the per-account gate
  while the program runs).

### 13.5 guest-conventions.md

`/run/repose/connectors/` and its files; `mcp.json` there; the
connectors source in "MCP registry" with the shim and adoption by URL;
`~/.repose/mcp/connector/NAME.json`; port 9228 in "Ports"; `repose-mcp
connector NAME` and `repose-mcp git-credential`; `repose-ask --grant`
and exit 8; the env rules (stable values only, a named secret wins).

### 13.6 host-conventions.md, db-schema.md, README.md

The vsock 5300 listener, its re-bind at start, and the proxy address
flag; the edge rule for 8446; the tables of §12; enums for connector
kind, connector status, transport, grant state, grant end reasons
(`expired|revoked|stopped|destroyed|restored|disconnected|replaced`) and
`granted_via`.

## 14. Logs, metrics, privacy

- Proxy, hostd and guestd log fields: connector id, kind, grant id,
  `sid`, project id, guest id, check outcome (`allowed`, `no_grant`,
  `stale`, `bad_seal`, `bad_mac`, `revoked`, `expired`, `wrong_guest`,
  `upstream_401`, `upstream_error`), status, duration, bytes. Never the
  path, query, headers, body, connector name (the user chose it) or URL
  (`docs/ops/OBSERVABILITY.md`, which gains these fields).
- Metrics: requests and bytes by kind and outcome; discovery-path hits
  (§8.5 reads it); mints, revokes and sweeps; key unwraps; federation
  tokens signed.
- Relayed bytes leaving the control VM count toward the project's egress,
  as webhook replies do (old §12).
- The privacy page gains one line: the connector proxy sees the requests
  an agent makes through a connector, in memory, and keeps none of them.

## 15. Stages

| Stage | What ships | Closes when |
|---|---|---|
| 1a (slices A, B, C) | Proxy, sealed tokens, key wrap and chain, hostd forward, guestd 9228 and `WriteConnectors`, the shim, MCP rendering and adoption, the no-OAuth rules and the per-agent test, grants with one-tap repeats and standing grants, the OIDC issuer with scoped `sub`s, Coolify, Grafana, AWS; the dashboard (§16, A's parity list); `repose connectors`; docs. Behind the per-account gate | §17 item 0 done, then: the owner deploys from a guest through Coolify's MCP, a triggered agent reads Grafana under a standing grant, and the owner releases the Mac mini host with the AWS connector, each on the owner's account |
| 1b (slice D) | GitHub (the `ghs_` measurement first), Cloudflare, Azure, GCP; the gate removed when D's checklist closes | Each connector's checklist, on a second account |
| 2 | An owned host's proxy in hostd (§6.3); the Mac guest listener (§4.5); OAuth through the proxy (§8.4); issuer signing and App minting moved into the proxy (§6.2); MCP tool allowlists for scopes (old §7.4 rule 3); the template format (old §7) | On request |

## 16. Build split

Four slices with no file in two of them, except `docs/DECISIONS.md`,
where each builder refines only the entries §18 gives its slice. A, B
and C run in parallel; D starts when any of A, B or C has merged. Slice
A's first commit is the contracts; B and C start from it. Each item
closes with the evidence it names, pasted in the PR (CLAUDE.md,
`docs/CHECKLIST.md`). An item that needs a live system has a builder
test here and a conductor item in §17 (F10).

Two neighbours work nearby: **lb-idle** in `internal/hostd/guest/`, and
**lb-sec** near `internal/api/notify/egress.go`. Slice B keeps its edits
in `internal/hostd/guest/` to the wiring named below, and nobody edits
`egress.go`; the proxy imports it.

### Slice A: contracts, the api and the dashboard

Files:
- **Contracts commit, first:** `proto/repose/hostd/v1/hostd.proto`,
  `proto/repose/guestd/v1/guestd.proto` and their generated code;
  `internal/connectors/` (new: shared types, kinds, scopes, the
  `<kind>.go` definitions for coolify, grafana and aws, and the
  transport and delivery structs); `internal/connproxyclient/` (new: the
  api's client for the proxy's management routes) and its fake
  `internal/fakes/connproxy/`; `docs/interfaces/connector-proxy.md`;
  the message tables in `docs/interfaces/grpc-hostd.md` and
  `vsock-guestd.md`; all sixteen `docs/DECISIONS.md` entries of §18 as
  stubs carrying the ruling text.
- `internal/api/connectors/` (new), `internal/api/oidc/` (new),
  `internal/api/questions/`, `internal/api/http/` (routes),
  `internal/api/ops/phases.go` and `internal/api/hostmgr/hostmgr.go` (the
  push sites), `internal/api/store/`, `internal/db/migrations/` (new
  files), `internal/fakes/api/`, `internal/fakes/hostd/`.
- `apps/web/src/routes/settings/connectors/` (new), the grant card in
  `apps/web/src/routes/questions/`, the connectors card in
  `apps/web/src/routes/projects/`, `apps/web/src/routes/privacy/+page.svelte`.
- `docs/interfaces/api.md`, `db-schema.md`, `README.md`.

Checklist:
- [ ] Contracts commit: protos, shared types, proxy client and fake,
      `connector-proxy.md`, the sixteen decision stubs; `buf lint`,
      `go build ./...` and `go vet ./...` output pasted; B and C name its
      sha.
- [ ] Migrations registered and applied: `\d` of each table of §12 from a
      test database, pasted.
- [ ] Connect, check, rename, replace, disconnect for Coolify and Grafana
      with the parent sealed by the api and checked through the proxy
      fake; a name in `mcpreg.Reserved` or a platform name is refused
      (`connector_name_reserved`); an api test greps the rows and the api
      log for the token and finds nothing.
- [ ] `select` over every connector table after connecting and granting
      shows no plaintext (output pasted).
- [ ] F4: a grant stores its sealed child and its minted handle; ten
      starts and Hello reconciles re-push the stored child and make no
      `/v1/mint` or `/v1/derive` call (fake's call count pasted); a child
      2 h before `exp` is derived again; each mint has a unique name and
      a row; a grant's end revokes every handle (fake's revoke list
      pasted); the sweep revokes an orphan made by killing the api
      between mint and insert.
- [ ] Grants: the `repose-ask --grant` question, one tap for a repeat,
      the dashboard confirm for a first (an ntfy payload with buttons for
      the repeat and none for the first, pasted); a standing grant issued
      at start; a stop ends grants and puts their `sid`s on the
      revocation list (api test output).
- [ ] F9: a guest start with the proxy fake down completes with the
      stored children pushed and new grants `pending`, and the grant goes
      live when the fake comes back (test output); an api restart serves
      `/internal/connector-proxy/state` from the database at once.
- [ ] `UpdateConnectors` sent at create, start, restore, change and every
      30 min federation token; a resent `command_id` returns the stored
      result (test names and output).
- [ ] OIDC issuer: discovery and JWKS served; a token verified with the
      JWKS by an independent library; `sub` is
      `repose:connector:<id>:scope:<scope>` (test output). The staging
      `curl` is §17 item 4.
- [ ] F1: with a fake STS that enforces a trust policy pinned to the
      `editor` scope's `sub`, a `viewer` token's `AssumeRoleWithWebIdentity`
      gets `AccessDenied` and an `editor` token succeeds (test output).
      The live check is §17 item 9.
- [ ] Grafana mint and revoke through the fake's `/v1/mint` and
      `/v1/revoke` (test output).
- [ ] The fakes refuse what the api refuses (`connector_exists`,
      `connector_name_reserved`, `connectors_not_enabled`), per memory
      "fakes must mirror refusals": test names.
- [ ] **Dashboard parity** (F13; memory "dashboard parity rule"), each
      shown in a screenshot at 1440 and 390, both colour schemes, at 1x:
      the connectors list with status; connect pages for Coolify, Grafana
      and AWS, with the check result and, for AWS, the CloudFormation
      link per scope; rename; replace token; disconnect with its confirm;
      the env-default switch; the project list; standing grants per
      project; live grants per connector and per project, with revoke;
      the owner granting unasked; the broken state with its fix (replace
      the token, or run the check again); the grant question card with
      the old §5.6 facts; the grant history from the audit log; the
      project page's connectors card with `not on this host` where it
      applies.
- [ ] The privacy page's line (diff pasted).

### Slice B: the proxy and the host path

Files: `cmd/connector-proxy/` (new, with its Dockerfile),
`internal/connproxy/` (new: seal, MAC, keys and chain, server, freshness,
Grafana and Cloudflare mint processors' shared code, rewrite),
`internal/hostd/connfwd/` (new); minimal wiring in
`internal/hostd/guest/manager.go` (start and stop the per-guest
listener), `internal/hostd/guest/create.go` (pass `connectors` to
guestd at create and start) and `internal/hostd/guest/misc.go`
(`UpdateConnectors` relay), and hostd's main for the flags;
`internal/hostdev/cli.go`; `nix/hosts/` (hostd flags), `nix/edge/` (the
8446 rule); `ops/coolify/` (`connector-proxy.env.example`, README
section); `infra/azure/` (the connectors vault, `connector-wrap`, the
proxy's app registration, and the issuer's signing key with the api's
sign permission); `docs/interfaces/host-conventions.md`,
`docs/ops/OBSERVABILITY.md`.

- [ ] Seal and open round trip; a blob sealed by anyone but the proxy, a
      parent on the request path and a tampered MAC are refused (test
      names and output).
- [ ] Every §4.4 check has a test that fails it and reads the plain error
      and the log outcome, including freshness: with the api fake silent
      for 31 s, a valid child is refused `proxy_unreachable` (test
      output).
- [ ] Discovery paths 404 and upstream 401 rewritten, with no
      `WWW-Authenticate` in any response (test against the hostile
      double, output pasted).
- [ ] F6: the dial goes through `notify.PublicClient`'s dialer: requests
      to `10.0.0.1`, `100.64.0.1`, `168.63.129.16`, `127.0.0.1` and
      `169.254.169.254` are refused, and a 302 upstream comes back as a
      302, not followed (test output); `git diff --stat internal/api/notify/`
      is empty.
- [ ] Keys: first-start generate, wrap, register, print the fingerprint;
      restart unwraps; a row not chained to the pinned root is refused;
      rotation opens old and new, seals new; `reseal` moves a parent (test
      output). The staging unwrap is §17 item 3.
- [ ] hostd: a guest-initiated vsock connection on 5300 is tagged with
      that guest's id and a guest-sent `Repose-Source` is replaced (a
      hostd test with two fake guests, output).
- [ ] F9: after a hostd restart with two running fake guests, both
      `vsock.sock_5300` listeners are bound before `Hello` is sent and a
      request from each succeeds (test output).
- [ ] hostd relays `UpdateConnectors` to guestd and writes nothing to
      bbolt or disk (`grep` of the state dir after the test, pasted).
- [ ] SSE streams pass through unbuffered: an MCP `tools/call` with a
      streamed reply through hostd and proxy (timing output).
- [ ] Logs carry no path, header or body: `docs/CHECKLIST.md` greps over
      `internal/connproxy` and `internal/hostd/connfwd`, output pasted.
- [ ] The Coolify resource file sets no swap and no core dumps; the edge
      rule lands; the VM test that sends a guest-range packet to 8446
      reads the drop (I-1382's test extended).
- [ ] The diff in `internal/hostd/guest/` is the wiring named above and
      nothing else (`git diff --stat`, pasted).

### Slice C: the guest and the laptop CLI

Files: `internal/guestd/connectors/` (new: `WriteConnectors`, the 9228
listener with relay and direct modes, the vsock dial, the git helper
config), `internal/guestd/dispatch.go`, `internal/guestd/questions/`
(the grant question), `internal/guestd/secrets/` (the env file merge),
`internal/hostd/fakeguestd/`; `internal/mcpreg/` (connectors source,
adoption, status), `internal/mcpshim/` (the connector mode of the
shim), `cmd/repose-hook/` (`--grant`, `repose-mcp connector`,
`repose-mcp git-credential`); `nix/guest/base/` (agent guide text, the
tmpfs dir) and the Ubuntu base's equivalent files;
`internal/cli/connectors.go` (new), `internal/cli/mcplist.go`;
`docs/interfaces/guest-conventions.md`, `docs/features/connectors.md`
(new), `apps/web/src/content/docs/connectors.md` (new, the index and the
three connectors), `cli.md`, `agents.md`, `secrets.md`.

- [ ] First measurement (F18): the AWS SigV4 proxy package's name and
      that it signs with web-identity credentials from env; transcript
      against a fake STS and the real endpoint's `initialize`.
- [ ] `WriteConnectors` writes the files with the modes of §3.3, removes
      a connector absent from the set, and rejects a bad batch whole
      (guestd test output).
- [ ] The env file: `AWS_ROLE_ARN` reaches a new bash command; a named
      secret of the same name wins; no connector env value changes on a
      token refresh (guest test output).
- [ ] 9228: no blob answers `no_grant` without a network call; discovery
      paths 404 locally; relay mode reaches hostd with `Repose-Sealed`
      and without the caller's `Authorization`; direct mode adds the
      token from the file and rewrites an upstream 401 (tests).
- [ ] The shim (F2, F12): with no grant, `initialize` and `tools/list`
      answer from the cache and `tools/call` returns `no_grant`; a grant
      arriving mid-session lets the next call through with no restart;
      for a local connector the server starts when the grant's files
      appear and `notifications/tools/list_changed` follows a first run;
      a server's own error is replaced by the §8.3 text (test names and
      transcripts).
- [ ] mcpreg: connectors rendered for all six agents (the golden files of
      `internal/mcpreg/testdata`, updated); a user entry of the same name
      wins and status says `yours wins`; a laptop server of the same URL
      is adopted under its own name; `not on this host` shows from the
      delivery's state (test names).
- [ ] `repose-mcp connector grafana` and `aws` start their servers through
      `uvx` with the env of §11 (VM test transcript).
- [ ] The per-agent no-OAuth test of §8.5 for all six agents as a VM test,
      transcript per agent pasted. The real-guest run is §17 item 8.
- [ ] `repose connectors` (list, add, rm, rename, grant, revoke, grants)
      against the fake api; `internal/cli/docs_test.go` passes with
      `cli.md` (output).
- [ ] The machine guide tells agents about `repose-ask --grant` and the
      connectors, rendered only where the command exists (`needs:`
      marker; rendered guide pasted).
- [ ] Public docs: `connectors.md` with each of the three connectors'
      owner setup, the errors of §8.3, the limits and `not on this host`;
      `secrets.md`'s connectors section (diff pasted).

### Slice D: GitHub, Cloudflare, Azure, GCP

Starts when any of A, B or C has merged; uses the contracts commit.

Files: `internal/connectors/{github,cloudflare,azure,gcp}.go` (new);
`internal/api/connectors/github/` (new: App JWT, minting, the setup
callback, the repository list), `internal/api/connectors/cloudflare.go`,
`internal/api/connectors/federate_azure.go`,
`internal/api/connectors/federate_gcp.go` (new files beside slice A's);
`internal/connproxy/mint_cloudflare.go` (new); `internal/guestd/connectors/gitcred.go`
(new: the GitHub helper's answers); `apps/web/src/routes/settings/connectors/github/`,
`.../cloudflare/`, `.../azure/`, `.../gcp/` (new); `apps/web/src/content/docs/connectors-github.md`,
`connectors-cloudflare.md`, `connectors-azure.md`, `connectors-gcp.md`
(new), and their four links in `connectors.md` in D's last commit,
after C has merged.

- [ ] First, through the conductor: the `ghs_` measurement of §11.4,
      `initialize` and `tools/list` transcript with an installation
      token. If it fails, stop and take §19 question 5 to the owner.
- [ ] GitHub: install, setup callback, mint at grant start and 10
      minutes before the hour, revoke at the end (fake GitHub transcript);
      `gh` keeps the carried login (`gh auth status` in a VM test with a
      carried `hosts.yml` and a live grant); `git push` to a repository
      in the installation uses the App token and to one outside it uses
      `gh`'s login (VM test transcript with a fake GitHub).
- [ ] Cloudflare: mint on the proxy with `expires_on` at the grant's end,
      no IP condition, "Account Resources: Read" in every scope, revoke at
      the end (fake transcript); wrangler sees `CLOUDFLARE_API_TOKEN`.
- [ ] Azure: one federated credential per scope in the setup output; a
      token for one scope's `sub` is refused by another scope's
      credential in a fake Entra (test output).
- [ ] GCP: the `external_account` file; one `principal://` per scope in
      the setup output; the measurement of a federated token against one
      Google MCP server, and entries added only if it works.
- [ ] Dashboard connect pages for the four, at 1440 and 390, both
      schemes, at 1x.
- [ ] Public docs for the four (diff pasted); the gate removed with
      `connectors_not_enabled` kept for one release.

## 17. Live work for the release conductor

None of this can be done by a builder. Item 0 comes first.

0. **The owner's dogfood preconditions** (F15), with the owner:
   - Coolify: "API and MCP" on at `dash.herakraft.co`, MCP on for the
     team, and `https://dash.herakraft.co/mcp` answering `initialize` with
     a token.
   - Grafana: the owner's Grafana on a public https URL with a
     certificate from a public CA; the two service accounts and the
     parent token.
   - AWS: the IAM actions the AWS MCP Server's tools need, read from
     AWS's docs and tried on the owner's account, so the CloudFormation
     link's roles carry them; and the EC2 host actions the Mac mini
     release needs.
1. **Infra (tofu):** the `connectors` Key Vault, `connector-wrap`, the
   proxy's app registration with Get and UnwrapKey only and its client
   secret, and the issuer's RSA signing key with the api's identity
   allowed to sign.
2. **Control VM:** the `connector-proxy` Coolify resource from
   `ops/coolify`, port 8446 mapped on `10.200.3.4` and `10.255.255.1`
   only, its env.
3. **Key ceremony:** first start; pin the printed fingerprint as
   `CONNECTOR_PROXY_ROOT_KEY`; restart; read the unwrap in Key Vault's
   log.
4. **DNS and routing:** `id.repose.run` to the api's public route, with a
   public certificate; `curl` the discovery document and JWKS.
5. **Host switch:** hostd with `connector_forward` on host-02.
6. **Edge switch:** the 8446 forward rule (owned hosts only).
7. **Base publish:** guestd, `repose-hook`, `mcpreg`, the shim, the
   guide, on both bases.
8. **The six-agent run on a real guest** (§8.5), transcript per agent.
9. **F1 live:** on the owner's AWS account, a `viewer` connector token
   tries the `editor` role and gets `AccessDenied`.
10. **F11, ruling 10:** on an e2e machine, log in to Claude Code in the
    guest and record whether the account's claude.ai connectors show in
    `/mcp` and `repose mcp ls`.
11. **Account gate:** enable connectors on the owner's account; then the
    three dogfood checks of §15.
12. **Slice D:** register repose's GitHub App (permissions per scope, no
    webhook, setup URL to the api) and put its private key in the api's
    env; mint the test `ghs_` token for D's first item; a Cloudflare
    parent token; an Azure app registration and a GCP pool on the owner's
    accounts to test.

## 18. Decisions

Reserved with `ops/dev/release-queue id`. Slice A writes all sixteen as
stubs carrying the ruling text in its contracts commit; the slice named
refines its own.

| Id | Decision | Slice | Amends |
|---|---|---|---|
| I-1834 | Connectors: an account-level provider connection, used by a project's machine under a grant; the name "connector" and the noun `repose connectors`, with no synonym; "integration" retired for this feature; the name rule of §2.1 | A | R2-8 and I-697 (a second kind of account-level credential); the 2026-11-26 integrations proposal |
| I-1836 | The connector proxy runs on the control plane as its own container, with its own app registration, told apart from hosts by certificate common name; the edge holds no credential and only routes an owned host's mTLS on 8446 | B | I-1382's forward list |
| I-1838 | Sealed tokens: NaCl sealed box to the proxy's X25519 key (asymmetric kept, F16), JSON payload, an HMAC under a seed-derived key on children, parent and child classes, binding to account, project and guest, `exp` and `sid`, a revocation list, failing closed after 30 s without the api; what is taken from and changed against the Tokenizer (§5.2) | B | |
| I-1840 | Proxy key management: one seed, HKDF to the two keys, wrapped by `connector-wrap` in its own Key Vault, stored wrapped in Postgres, read through the api, rows chained by the proxy to a pinned root, rotation with a previous key | B | I-653's custodian pattern, by analogy |
| I-1842 | Where connector credentials live: sealed parents and children and minted children as ciphertext in Postgres, children and federation tokens on guest tmpfs; the proxy keeps a credential only for one request; no fourth home; what a compromised api reaches (§6.2) | A | CLAUDE.md and features/secrets.md, by reading, not by exception |
| I-1844 | The guest path: guestd on `127.0.0.1:9228` (relay and direct), the first guest-initiated vsock port (5300), re-bound at hostd start, hostd's attestation in `Repose-Source`, mTLS to the proxy; guests get no route to the control plane; guest start never waits on the proxy; owned Macs show `not on this host` | B, C | vsock-guestd.md "no network listener"; Ports |
| I-1846 | Each connector is its own MCP entry, the stdio shim `repose-mcp connector NAME` built on I-557's, answering the list methods from a cache, present with or without a grant; `from: repose`; rendered by `sync` into every agent's user file rather than `/etc/repose/mcp.json`, which is built into the image (F24); a running agent restarts to see a new connector; the context cost of always present (§3.2) | C | I-553, I-555, I-557 |
| I-1848 | Collisions: the user's entry of the same name wins and `repose mcp ls` says so; two accounts at one provider take distinct names at connect; a laptop server of the connector's upstream URL is adopted under its own name | C | I-556, I-558 |
| I-1850 | No OAuth reaches an agent: agents see only the shim; 404 on discovery paths in guestd and the proxy; no 401 or `WWW-Authenticate` passed through; the errors of §8.3; the per-agent test at every agent bump | C | |
| I-1852 | Grants: `repose-ask --grant`, the `grant` question kind and exit 8; one tap for a repeat and a dashboard confirm for a first or wider grant; grants end at stop; standing grants per project and scope; account-wide by default with a project list | A | I-929's "no notification answers", for grants only |
| I-1854 | repose is an OIDC issuer at `https://id.repose.run`, RS256 with a Key Vault key, signing in the api; `sub = repose:connector:<id>:scope:<scope>`, one role, credential or principal per scope; tokens of 1 h refreshed every 30 min | A | |
| I-1856 | Minting: once per grant and before expiry only, each mint uniquely named and recorded by handle, stored as ciphertext and re-pushed, every handle revoked at the grant's end, swept daily; Grafana and Cloudflare mint on the proxy from a sealed parent; GitHub mints in the api with repose's App key | A, D | |
| I-1858 | Static tokens are relayed sealed (Coolify); self-hosted URLs follow old §8.3; the proxy dials through `notify/egress.go`'s public-only dialer and follows no redirect | B | I-444's dialer, reused |
| I-1860 | `UpdateConnectors` and `WriteConnectors` deliver the whole set; connector env carries stable values only and joins the file `BASH_ENV` loads, a named secret of the same name winning; one env default per kind; GitHub sets no `GH_TOKEN` and answers git through a helper scoped to its installation's repositories | C, D | I-475, I-697, I-195's gh carry |
| I-1862 | The seven connectors, the slices that build them, and the per-account gate (`connectors_not_enabled`) until slice D closes | A | |
| I-1864 | Connector logs and metrics (ids only), egress metering for relayed bytes, and the privacy page line | B | OBSERVABILITY.md |

## 19. Questions for the owner

None blocks the build; each is built as the first answer and can change.

1. **One tap for repeats, dashboard confirm for firsts and wider
   scopes.** Built. The alternative is one tap for everything.
2. **Grants end at `repose stop`.** Built, with standing grants for
   unattended work. The alternative keeps a grant across a stop until
   its time ends.
3. **Account-wide by default, with a project list.** Built.
4. **The per-account gate** until slice D closes. Built.
5. **GitHub's fallback** if installation tokens do not work against
   GitHub's MCP server: the App's user token through OAuth (§8.4; acts
   as the user, refreshes), or the local `github-mcp-server` started by
   the shim with the installation token. Proposed: the user token.
6. **Cloud CLIs in the base.** `aws`, `az` and `gcloud` are not in the
   Nix base, and the closure has about 1 GiB of room. Proposed: not in
   the base; the guide says how to get each, and the erofs menu already
   has `awscli`.
7. **Sealing in the browser.** The dashboard could seal a pasted token
   with the proxy's public key, so the api never sees it. Proposed: later.
8. **Child lifetime.** 12 h, derived again 2 h before.
9. **The api's reach** (§6.2). A compromised api reaches every connector,
   as it reaches every named secret. Moving issuer signing and App
   minting into the proxy narrows that. Proposed: a stage 2 card.
10. **Tool context cost** (§3.2). Every connector's tools load in every
    agent of every project it may use. Proposed: accept; the project list
    narrows it.

## 20. What could not be verified, and what to check

| Claim | Check |
|---|---|
| GitHub App installation tokens work against `api.githubcopilot.com/mcp/` | Slice D's first item, through the conductor |
| Cloud Hypervisor on Linux delivers a guest's connect to CID 2 port 5300 on `<guest dir>/vsock.sock_5300` | Slice B's hostd test on a host; then §17 item 5 |
| Agents keep a stdio server healthy when it answers the list methods and fails calls with `isError`, and show the text | Slice C's shim tests and §8.5 |
| Agents act on `notifications/tools/list_changed` from a local server that started mid-session | §8.5 per agent; where one does not, the guide says to restart it |
| Where each agent stores MCP OAuth tokens | §8.5 in a test guest |
| git's helper order and `useHttpPath` let the repose helper answer for some repositories and fall through for others | Slice D's VM test |
| The AWS SigV4 proxy package's name and web-identity support | Slice C's first item |
| IAM actions the AWS MCP Server needs | §17 item 0 |
| `WorkloadIdentityCredential` reads the token file again | A 2 h Azure SDK loop on a guest with the 30-minute push |
| A federated access token works against Google's MCP servers | Slice D's GCP item |
| The first Coolify version with built-in MCP; the owner's `/mcp` | §17 item 0 |
| `mcp-grafana` takes an `http://` URL | Slice C's VM test |
| Cloudflare's `bindings.` and `observability.` servers take API tokens | Call each with a token, if anyone wants them |
| Whether claude.ai account connectors appear in a guest's Claude Code | §17 item 10 |
| Key Vault sign throughput for issuer tokens | A load test at the fleet's grant count times two per hour |

## 21. Risks

- **A compromised api reaches every connector** (§6.2): it signs issuer
  tokens, mints GitHub tokens, holds the data keys and drives the proxy.
  This is today's reach for named secrets, made wider by federation,
  since an issuer token can assume any role that trusts repose. Stage 2
  can move signing and minting into the proxy.
- **The proxy is one container on one VM.** If it is down, relayed
  connectors fail with `proxy_unreachable`; direct and federated
  connectors keep working, and guests still start. A Coolify redeploy is
  a short outage. If the api is down, the proxy refuses after 30 s
  rather than serve a possibly revoked child.
- **Approval fatigue** (old §18): one-tap repeats are what a tired owner
  taps. The cooldown and the first-grant confirm limit it.
- **Agents change their MCP or OAuth behaviour.** The per-agent test at
  each bump catches it.
- **Provider drift.** A provider can change its MCP auth (Cloudflare
  moved from `/sse` to `/mcp` and stopped listing two servers). The daily
  check per connector, which also refreshes the cache, shows it.
- **Egress through the control VM.** Every relayed byte leaves the
  control VM. The meter shows it per project; stage 2's owned-host proxy
  moves its share off.
- **Context cost** of always-present tool lists (§3.2).

## 22. Assumptions and alternatives

Added at the owner's rule of 2026-11-30: name what the design rests on,
and compare each non-trivial choice with at least three others. This
section changes no slice and no contract; a builder is already on slice
A.

### 22.1 Measurements used below

Run on the dev box (Azure, AMD EPYC 9V45, Go from the dev profile) on
2026-11-30. The box is not a host and not the control VM, so these are
orders of magnitude, not host figures (CLAUDE.md).

| # | What | Result |
|---|---|---|
| M1 | Crypto per 600-byte payload, Go, 2000 runs each (`/mnt/nixstore/sharing/cn-design/bench/b_test.go`) | `box.SealAnonymous` 94 µs; `box.OpenAnonymous` 63 µs; `secretbox.Open` 1.1 µs; HMAC-SHA256 0.6 µs; Ed25519 verify 36 µs |
| M2 | An anonymous POST to each provider endpoint, 3 runs each, `curl -w` | `mcp.cloudflare.com`: TLS done at 10-26 ms, total 21-37 ms; `api.githubcopilot.com`: 26-47 ms, total 60-94 ms; `aws-mcp.us-east-1.api.aws`: 10-87 ms, total 31-125 ms; `api.github.com`: 20-28 ms, total 24-31 ms |
| M3 | First `uvx` run, own cache dir | `mcp-grafana`: a 17.6 MiB download, 60 MB of cache; `mcp-proxy-for-aws`: 151 MB of cache (botocore alone 16.4 MiB). For scale, `gh` is 84 MB in the store; the base closure has about 1 GiB of room |

What M1 and M2 say together: opening a sealed child costs under 0.1 ms,
against 20 to 125 ms for the provider's own round trip, so the seal is
not where a request spends its time; a new upstream TLS connection
costs 10 to 45 ms, which is why the proxy reuses connections per origin
(§5.2 item 9). An open could also be cached by the blob's hash for the
child's life, if a profile ever shows it.

Not measured, and estimated: the vsock hop from guestd to hostd (a local
Unix socket, expected well under 1 ms) and the hop from a fleet host to
the control VM inside one Azure region (expected 1 to 2 ms). Slice B's
timing test (§16) measures both.

### 22.2 Assumptions

| # | Assumption | Status | If it is wrong |
|---|---|---|---|
| A1 | A guest is one trust zone: `dev` has passwordless sudo, so whatever the guest holds, malware in it holds (old §5.5) | By design | Nothing changes; the design already assumes the worst inside a guest |
| A2 | hostd is trusted for the guests it runs, as the api already trusts the `guest_id` hostd stamps (I-445) | By design | A compromised host could use its own guests' grants, which it can already do by reading their memory |
| A3 | The api, Postgres and Key Vault together are the trust base; a compromised api reaches every connector, as it reaches every named secret (§6.2) | Accepted by the mini-conductor | Stage 2's card moves signing and minting into the proxy |
| A4 | The providers' MCP servers take a bearer token | Confirmed for Coolify, Cloudflare, GitHub (PAT); unverified for GitHub installation tokens | GitHub falls back per §19 question 5 |
| A5 | Agents keep a stdio server that answers the list methods healthy, and show an `isError` text | Unverified; slice C and §8.5 measure it | An agent that marks it failed gets a restart line in the guide |
| A6 | Relayed traffic is small: MCP JSON and API calls, not bulk data | Unmeasured; the egress meter shows it | A heavy user moves to an owned-host proxy, or a scope narrows it |
| A7 | Grants are rare (minutes to hours apart), so per-grant work (a mint, a derive, a Key Vault sign every 30 minutes) is cheap | Reasoning | Batch signing, or longer tokens |
| A8 | Fleet guests have outbound internet, which the direct and federated paths use | True today (masquerade NAT, `nix/hosts/nftables.nix`) | Those paths would go through the proxy too |
| A9 | Owned hosts are few in this program and Macs are out | Owner ruling of 2026-11-27 ("Mac path has no users") | Stage 2's listener and owned-host proxy |
| A10 | Cloud Hypervisor delivers a guest-initiated vsock connection to `vsock.sock_<port>` on Linux | Unverified; slice B's first host test | The path would need the tap network (§22.5, alternative c) |
| A11 | The owner accepts a restart to see a new connector, and the context cost of always-present tools | Owner ruling of 2026-11-30 (restart); noted (cost) | A gateway (§22.6, alternative b) |
| A12 | The cloud SDKs read the token file again when they refresh | Confirmed for botocore; unverified for Azure | The api pushes a token that lasts the session's whole life |
| A13 | The proxy's dial rules (`notify/egress.go`) are the right public-only set | Already used for webhooks and notifications (I-444) | One fix there covers both |

### 22.3 Where the proxy runs

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. Its own container on the control VM (chosen)** | One Coolify resource, one app registration | The seed lives in one process that serves no public traffic; a container restart is a short outage of relayed connectors only | One extra hop inside the region (estimated 1-2 ms) against a 20-125 ms upstream (M2) |
| b. On the edge (old proposal) | No new VM | The edge faces the internet; a credential in its memory is a fourth home; the owner ruled it out | Same hop count; the edge is already on the path for owned hosts only |
| c. In every hostd | No central service | Tenant credentials in the process a guest escape reaches first, on every fleet host; the key copied to every host | Lowest latency, no control-VM egress |
| d. Inside the api process | No new deploy | The seed in the api's memory: the api could open every parent, and an api crash takes relayed connectors with it | Same as a |
| e. A managed Azure service (Container Apps) | A new platform to run and pay for; a managed identity comes free | New ops surface; egress leaves from an Azure public address | Similar |

**Why a:** it is the only option that keeps the seed out of anything
internet-facing, multi-tenant-guest-facing, or able to read the database,
at the cost of one container. Option c's latency gain is a few ms against
upstream round trips of 20 ms or more (M2), and it spreads tenant keys to
every host. Option c survives, limited to a host the customer owns
(§6.3), where the only tenant is the customer.

### 22.4 Sealing scheme

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. NaCl sealed box to the proxy's public key, children MAC'd with a seed-derived key (chosen)** | Small: `nacl/box` and `crypto/hmac` | The api and later the browser can seal and never open (ruling 3); a guest-made blob fails the MAC | Open 63 µs, MAC 0.6 µs (M1) |
| b. Symmetric `secretbox`, only the proxy seals (F16) | Smallest | Only the proxy can seal, so every connect sends plaintext to the proxy through the api, and browser sealing is impossible | Open 1.1 µs (M1), 60 times faster, which saves 0.06 ms per request |
| c. No sealing: the credential in Postgres under the account's data key, the proxy asks the api for it per request or caches it | No crypto work | A credential table at the proxy or an api call on every request; breaks ruling 3 | A network call per request unless cached; a cache is a table |
| d. Key Vault decrypts each blob per request | No key in the proxy at all | Key Vault on the hot path; its throttling becomes a connector outage | A network call to Key Vault per request (not measured; at least one in-region round trip) |
| e. Macaroons (a Tokenizer option) | A new library and caveat language | Attenuation the design does not use yet | Similar to a |
| f. Sealed box plus an Ed25519 signature (the first version) | One more key | Same as a | Verify 36 µs (M1), 60 times the MAC, for a check only the proxy makes |

**Why a:** it meets ruling 3 (seal without the ability to open) at a cost
measured in microseconds. b is faster by an amount no request will notice
and loses the property the owner asked for. f buys a public verifier that
nobody needs until stage 2's owned-host proxy, which adds it then.

### 22.5 The guest-to-proxy path

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. guestd loopback, vsock to hostd, hostd's attestation, mTLS to the proxy (chosen)** | A vsock listener per guest in hostd; guestd's listener | No guest route to the control plane; the source cannot be spoofed; nothing new in nftables | A local hop (estimated under 1 ms) and the regional hop |
| b. A guest network route to the proxy, with a client certificate per guest | Certificates per guest; an nftables hole per host | A path from tenant VMs into the control plane, which I-1382 excluded on purpose; the guest holds a credential (its certificate) | One hop fewer |
| c. The guest's tap network to hostd, identified by its tap address | DNAT and anti-spoof rules per guest | Address-based identity depends on every anti-spoof rule holding | Same as a |
| d. The edge's public endpoint, with a token per guest | A public route and a token per guest | The edge faces the internet; a stolen guest token works from anywhere | An extra trip to the edge |
| e. The Tokenizer's model: plain HTTP to the proxy over a VPN, a bearer in the seal | A VPN into every guest | The bearer sits beside the blob, so it adds nothing (§5.2 item 2) | One hop fewer than a |

**Why a:** hostd already is the authority on which guest is which (I-445),
and vsock gives that identity for free with no address to spoof and no
new network path into the control plane. The cost is one listener per
guest. c is the fallback if A10 turns out false.

### 22.6 One MCP entry per connector, as a stdio shim

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. One stdio shim entry per connector, list methods from a cache (chosen)** | The shim, on I-557's code | Agents never see a URL, so none can start OAuth; healthy without a grant | One small process per connector per agent session (not measured); a cached `tools/list` costs nothing upstream |
| b. A gateway: one MCP server for all connectors | One server to keep up | The owner ruled it out for its upkeep; one bug takes every connector away | New connectors without a restart |
| c. One http entry per connector straight to guestd (the first version) | Less code | `initialize` fails without a grant, so agents mark the server failed (F2); agents see a URL and may probe OAuth | No extra process |
| d. Entries only while a grant lives (old §6.5) | Less code | A restart after every grant | Tools load only when usable |
| e. No MCP, CLIs and env only | Least code | Breaks "MCP first"; agents must know each CLI | No context cost |

**Why a:** it is the only option that is present without a grant, needs
no restart for a grant, and never shows an agent anything it could run
OAuth against; the cost is a shim that already exists for the forward.

### 22.7 Child storage and minting

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. Store the sealed child and minted ciphertext; mint once per grant and before expiry (chosen)** | Two columns and a table | Every handle is known and revoked; no provider token leaks across restarts | No provider call on a start or a Hello |
| b. Derive or mint at every push (the first version) | No storage | Duplicate names or leaked tokens at the provider (F4); a provider outage blocks starts | A provider call per start, per Hello, per refresh |
| c. The proxy caches children in memory | No database change | The proxy becomes stateful and loses the cache at every restart | Fast while warm |
| d. Children that never expire, a revocation list only | Simplest | A child copied off a guest stays good until someone revokes it | No refresh work |

**Why a:** it is the only option where a restart or a reconcile makes no
call to a provider and leaves no token behind, at the cost of storage that
is ciphertext in a home that already exists.

### 22.8 Where the federation issuer signs

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. The api signs through a Key Vault key (chosen for this program)** | A Key Vault key and a sign permission for the api | A compromised api can sign for any connector (§6.2) | One Key Vault call per token, every 30 minutes per grant |
| b. The proxy signs | The proxy needs grant data from the api and a sign permission | Narrows the api's reach only if the proxy checks grants itself, which needs a grant feed it can trust | Same |
| c. An external IdP (Logto, Entra) as the issuer | Custom claims per connector in a user IdP; coupling to its uptime | Logto is the users' login; mixing machine tokens in it widens its blast radius | Same order |
| d. Static cloud keys, sealed and relayed with the Tokenizer's `sigv4` processor | The processor, and a key per account | Long-lived AWS keys stored; Azure and GCP have no equivalent | A proxy hop on every cloud call |

**Why a:** it stores nothing and covers all three clouds with one issuer.
b is the right next step (§19 question 9) once the proxy can trust a grant
feed; doing it now would move code without moving trust, since the api
would still tell the proxy what to sign.

### 22.9 GitHub's credential path

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **a. MCP with the installation token added by guestd; a git helper scoped to the installation's repositories; no `GH_TOKEN` (chosen)** | The helper and its config | The user's `gh` login keeps working for everything else; rotation never touches env | Direct from the guest, no proxy hop (`api.github.com` 24-31 ms, M2) |
| b. `GH_TOKEN` from the App (the first version) | Least code | Hides the carried login and fails pushes outside the installation; hourly rotation outruns I-475's 16 values (F14) | Same |
| c. The user's PAT as a named secret (today's `repose github setup`) | None; it exists | Long-lived, made by hand, broad | Same |
| d. The App's user-to-server token through OAuth | OAuth through the proxy (§8.4) | Acts as the user, so it reaches what the user reaches; refresh tokens rotate | Same |
| e. Git through the proxy (`insteadOf` the loopback) | Large: every clone and push through the control VM | No token in the guest at all | Every byte of every clone through the control VM's egress; `gh` cannot follow |

**Why a:** it adds the App's narrow, short-lived token where it applies
and leaves the user's own login in charge everywhere else, with no env
rotation. d is the fallback if installation tokens fail at the MCP
server.

### 22.10 Grafana's and AWS's local servers

| Option | Cost | Risk | Efficiency |
|---|---|---|---|
| **Grafana a. `uvx mcp-grafana` in the guest, pointed at the proxy (chosen)** | Nothing in the base | The service account token never reaches the guest | 17.6 MiB download on first use (M3) |
| Grafana b. `mcp-grafana` in the base closure | Its size against the base's 1 GiB of room, on every guest | Same as a | No first-use download |
| Grafana c. Grafana Cloud's hosted MCP | None to run | OAuth only, Assistant billing per user, preview; the owner's Grafana is self-hosted | No local process |
| Grafana d. A plaintext minted token in a file (`GRAFANA_SERVICE_ACCOUNT_TOKEN_FILE`), no proxy | Least | The token is in the guest; minted short, but plaintext | No proxy hop |
| Grafana e. One shared `mcp-grafana` on the control plane, per-request headers | A multi-tenant service to run | Every tenant's token through one server's memory | One process for all |
| **AWS a. `uvx mcp-proxy-for-aws` in the guest, federated credentials (chosen)** | Nothing in the base | Short-lived credentials the guest already has | 151 MB of cache on first use (M3) |
| AWS b. The managed server relayed through the proxy with `sigv4` | The processor | Needs long-lived AWS keys stored | A proxy hop per call |
| AWS c. AWS's bearer token from `aws signin create-oauth2-token-with-iam`, relayed | A mint step and its IAM permissions | The token is made in the guest anyway | An extra call per hour |
| AWS d. No MCP; the `aws` CLI only | Least | Agents know the CLI well | No first-use download |

**Why the chosen ones:** both keep the base closure unchanged (M3 shows
`mcp-proxy-for-aws` alone would take about 15 percent of the remaining
room), and neither puts a long-lived credential in the guest. Grafana d
and AWS d are the fallbacks if the measurements of §16 fail.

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
- Critic: `/mnt/nixstore/sharing/cn-critic-design/findings.md` (F1 to F24)
- In this repository: `docs/proposals/2026-11-26-integrations.md`,
  `docs/features/secrets.md`, `docs/interfaces/README.md`,
  `docs/interfaces/guest-conventions.md` ("MCP registry", "Ports",
  "secrets.refresh"), `docs/interfaces/vsock-guestd.md`,
  `docs/interfaces/grpc-hostd.md`, `docs/interfaces/host-conventions.md`,
  `nix/guest/base/agent-guide.nix`, `nix/guest/base/browser.nix`,
  `nix/guest/base/git.nix`, `internal/mcpreg/`, `internal/mcpshim/`,
  `internal/cli/mcplist.go`, `internal/cli/creds.go`,
  `internal/api/notify/egress.go`, `internal/api/pki/pki.go`,
  `cmd/repose-vm/main.swift`, `ops/coolify/README.md`, DECISIONS I-444,
  I-475, I-553, I-555, I-557, I-653, I-686, I-929, I-1382, I-1386
