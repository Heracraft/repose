# Security

The threat model for repose, the boundaries that hold it up, the rules that
are not negotiable, and the things the first release deliberately does not
mitigate. `workstreams/14-security.md` is the work that verifies this doc.

## Assets

- A tenant's project files, Docker images and shell history on their volume.
- A tenant's tool logins inside the guest (gh, Codex, opencode) and their
  Claude session.
- A tenant's named secrets (API keys they chose to store).
- The platform CAs (user and host), hostd client certificates, the Key
  Vault wrapping key, Polar and Logto credentials.
- The host itself: root on a host is every guest on it.
- Billing integrity: usage rows, the subscriptions table and the Polar customer mapping.

## Actors

- **Another tenant**: has a guest on the same host, a valid certificate for
  their own project, and arbitrary code execution inside their guest. This
  is the primary adversary; agents run untrusted code by design.
- **An anonymous internet user**: can reach the gateway on 22, the api and
  dashboard on 443, and Logto.
- **A malicious or compromised agent** inside a tenant's own guest: can do
  anything the tenant can inside the guest, including using their tool
  logins. This is the tenant's risk, bounded by what the guest can reach.
- **The operator**: root on hosts. Trusted, audited, and (until LUKS) able
  to read volumes.
- **A stolen laptop**: holds a refresh token and an SSH certificate.
- **A host you do not own** (DECISIONS I-647, I-1366, I-1368): a
  machine on a user's own desk that joined the hub with a join token,
  running the host system repose published, with its owner root on it.
  It holds a host certificate, a WireGuard peer, and that account's own
  guests. The section after the boundaries says what it reaches.

The dashboard's browser view (DECISIONS I-1216) adds no actor to this
list: a project has exactly one owner, so the person watching a desktop
and the person whose agents can root that guest are the same person. The
guest it streams from is still "a malicious or compromised agent inside
a tenant's own guest", and what that guest can now reach is one more
parser in that person's own browser tab, which is row 15 below.

## Boundaries

From `ARCHITECTURE.md`, with the mechanism and the actor it stops. Its
five trust boundaries are rows 1, 2, 4 and 3 here in that order; its
fifth, **operator to tenant data**, has no mechanism to describe and is
under "Not mitigated in the first release" instead, which is what
`ARCHITECTURE.md` itself says of it ("Recorded, not mitigated, until
per-project LUKS"). Rows 5 to 13 are boundaries this document adds because
they stop an actor the component map does not draw.

1. **KVM between guest and host.** Cloud Hypervisor on KVM, launched by
   hostd from the guest's system closure (DECISIONS I-27) as the
   unprivileged `hostd` user in a systemd sandbox that allows it
   `/dev/kvm`, `/dev/net/tun`, its own volume, its own guest directory
   and no network address family (I-51); the guest sees
   one block device (its thin volume), one tap, one vsock, one virtio-fs
   mount and a serial console. The virtio-fs share is that guest's own
   store view: an empty tmpfs in its `virtiofsd@<id>` unit's private mount
   namespace into which hostd binds the guest's closure, each path
   read-only, `nosuid,nodev` and with private propagation, served by an
   unprivileged `virtiofsd` in a user and mount namespace sandbox (I-48,
   I-463). Stops: a tenant or their agent reaching the host or the store's
   write path, or reading another project's closure or fragment source or
   the host's own system closure, none of which is in the view. The view
   also holds the closures that guest ran before, while the host has them
   (its own nix database lists them as valid). Guests running when a host
   switches to I-463 are restarted at the switch (RUNBOOK, "Switch a host
   to main").
   The host kernel is part of this boundary and not a dependency like any
   other: a guest hands it checksum metadata through its tap's `vnet_hdr`
   and the host runs the IPv4 output path on the packet, which is a write
   past a validated header in kernel mode before CVE-2026-99999 was fixed,
   above the unprivileged `hostd` everything else here is measured against.
   So the kernel is pinned to a patched version and the host refuses to
   build below it (I-778, `docs/security/cve-2026-99999.md`).
2. **The bridge and nftables between guests.** Per-guest tap attached
   `isolated on learning off flood off` with a static FDB entry; the
   `bridge repose` table drops every switched frame and admits ARP and
   IPv4 to the host only from the `(mac, ip, tap)` tuple hostd registered
   (I-18: frames between two taps never reach the inet forward hook, so
   the drop has to live in the bridge family, and `learning off` is what
   stops a guest claiming another guest's MAC). The `inet repose` table
   drops guest traffic to the host except rate-limited ICMP echo and the
   reply direction of flows the host itself opened (I-74, which is how an
   operator reaches a guest's sshd until the gateway exists; a packet a
   guest sends first is the original direction and is dropped), to IMDS
   and the Azure wire server, to every other guest range, and to every
   private range, and NATs the rest out of the provider NIC. Stops: a
   tenant reaching another tenant's sshd, guestd or dev servers, the
   host, the VNet, or the mesh.
3. **SSH certificates with project principals**, checked twice: at the
   gateway (route lookup plus principal match) and at the guest's sshd.
   24-hour validity (I-267), revocation list held for the whole lifetime
   (I-434). An open connection ends when its certificate is revoked or
   expires (I-436). A login under another user's handle is refused before
   any lookup, so it does not reveal whether the project exists (I-437).
   Stops: a tenant or a stolen certificate opening another project; a
   stolen laptop, open connections included, after 24 hours or within
   30 s of `repose logout` from another device.
4. **mTLS per host** with the host id as CN; every command checked against
   the stream's identity. The api admits only the serial it last issued to
   that host (and the one a rotate replaced, until the new certificate
   connects), and refuses a host marked `lost` or `retired` on Rotate, on
   Session and at the next heartbeat of an open stream (I-432). The
   `/internal` listener admits only the gateway's certificate (CN
   `gateway`); a host certificate from the same CA fails its handshake
   (I-431). Stops: a compromised host acting on another host's guests or
   as the gateway; a lost or retired host's certificate outliving it.
5. **JWT scoping**: every api query is scoped by the `sub` in the token;
   cross-user lookups return 404. Stops: enumeration.
6. **Envelope encryption for named secrets**: Postgres holds ciphertext and
   a wrapped DEK; Key Vault holds the wrapping key; the api can wrap and
   unwrap but not export. Each ciphertext is bound to its project id and
   its name (AES-GCM additional data, I-433), so a row copied into another
   project or renamed does not decrypt. Every write uses that form, and
   each api process rewrites the rows an older release wrote bound to the
   name alone in the background at start (I-474). Until step 3 of I-433
   removes it next release, the api still reads the name-only form, so a
   name-only row copied before that rewrite reached it still decrypts in
   its new project; the platform's CA material in that form is refused
   outside the platform pseudo-project. Stops: a Postgres dump (including
   the R2 backups) revealing secrets; a database write moving a secret,
   the platform's CA keys included, into another project's guest.
7. **Resource limits per guest**: `MemoryMax`, `CPUQuota`, shaping both
   ways on the tap (200 Mbit/s out, 1 Gbit/s in from outside the host),
   a disk rate limit per class, a cap on tracked connections, a console log
   rate, build time and closure caps, and the shared thin pool guarded by
   what it holds: no new project past 70 percent, no create, restore or
   grow past 85, no start past 95, a page at 90 (DECISIONS I-217,
   I-450..I-453, I-586, which replaced I-449's bound on the sum of the
   volumes' sizes). Stops: a tenant degrading neighbours, or filling a
   table or buffer the host's other guests depend on. Not stopped: running
   guests writing their own volumes, each up to its size, can still fill
   the pool; plans count bytes held, so the sizes on a host sum past the
   pool by design, and the PoolHigh and PoolFull alerts call a human to
   grow the data disk well before that (I-586).
8. **Restricted Nix evaluation** of user fragments: pure, `restrict-eval`,
   no import-from-derivation, sandboxed builds, capped. A fixed-output
   build shares the host's network namespace (Nix gives only those
   network), so the `inet repose` output chain sends every socket of the
   `nixbld` group and of the build user to `build_out`, which admits the
   public internet on the provider NIC and DNS to the resolved stub and
   drops IMDS, the wire server, loopback, the guest bridge, the mesh and
   every private and link-local range (DECISIONS I-439). Stops: a fragment
   reading host files, running unsandboxed code during a build, or
   reaching from a build anything a guest may not reach.
9. **Guest-reported events are guest events.** A guest reports agent
   events over vsock (guestd, through hostd) or, when guestd is down, to
   the edge's hook ingest. Both the edge and the api accept only the
   kinds a guest produces (`completed`, `needs_input`, `error`,
   `agent_message`) and the agent names guestd sends; every platform
   kind, `notifications_paused` included, is written by the api alone,
   and guest events go through the dedupe and the hourly cap (I-441).
   Stops: a tenant's code sending its owner mail worded as a platform
   notice, or flooding the shared outbox past the cap.
10. **The api reaches user-chosen URLs only on the public internet.** The
    ntfy sender dials through a check on the resolved address that refuses
    loopback, private (the mesh and the VNet included), link-local
    (IMDS), CGNAT and other reserved ranges and the Azure wire server,
    ignores proxy settings, and follows no redirect; a literal such
    address or `localhost` is refused when the URL is saved (I-444).
    The Google Chat sender posts only to `chat.googleapis.com` through the
    same client; its webhook URL is a credential, stored in one canonical
    form and never logged, returned by the api or written into
    `events.delivered` (I-692).
    Stops: a user using the api as a probe into the platform's network.
11. **Guest-sent data is bounded at hostd and again at the api** (I-445..
    I-447). Root in a guest can replace guestd, so every notification and
    sample reply is treated as written by the tenant. hostd forwards agent
    events, questions and warnings only with kinds, ids and states from
    fixed sets, names and text cut to their caps as clean UTF-8, a warning
    detail it writes itself, and at most a burst of 30 then one every 2
    seconds per guest; guest-raised events wait for their ack in a list of
    their own, so they never evict or delay the host's own events. The api
    cleans the same fields again, counts warnings under a fixed set of
    label values, keeps at most 600 guest-raised events per project an
    hour, stores each guest's sample rows apart from its neighbours', acts
    on a question id only inside the sending guest's project, and takes a
    host's events, Hello entries and samples only for guests of projects
    placed on that host. Stops: a tenant growing the api's memory or
    metrics, writing its own text into platform logs, flooding the host's
    stream, zeroing a neighbour's metering, or closing another tenant's
    question; and a compromised host changing the state of, or notifying
    for, another host's projects.
12. **Snapshot digests in Postgres** (DECISIONS I-462). hostd hashes every
    snapshot as it uploads it and the api keeps the SHA-256 in
    `snapshots.sha256`; a restore hashes the whole blob, pinned to one
    version, before it creates a volume or guest state, and again while it
    writes. Stops: anyone who can write to the snapshot store, but not to
    Postgres (the shared Blob identity below, a leaked storage
    credential), putting altered bytes into a tenant's machine. Snapshots
    taken before I-462 have no recorded digest and are not covered.
13. **The CLI between a guest and the laptop.** What a guest can reach on
    the laptop goes through the CLI, which decides it there. The browser
    bridge (I-311, I-467) passes the agents' CDP to the user's Chrome
    message by message: no cookies, credential headers, request or
    response bodies, WebSocket or server-sent event payloads, or other
    sites' stored data reach the guest through the protocol (a page's own
    JavaScript, which the agents can run, still reads what the page can),
    and no laptop file, Chrome page or extension is opened. The input
    proxy (I-280, I-468) copies a pasted path only when the file it
    resolves to, after every symlink, is a regular file outside hidden and
    system directories, not named like a key and not starting with a
    private key, and names every copy on the status line. Stops: an agent
    in the user's own guest copying out a login it could only use while
    the user lends it, or a laptop file the user did not mean to send.

    A reverse forward the user lists in `config.toml` (`[forward]
    reverse`, DECISIONS I-1104) is the one path the CLI does not
    inspect: a TCP pipe to that port on the laptop. It listens on the
    guest's loopback only (`GatewayPorts no`, plus an explicit
    `127.0.0.1` and `::1` bind), only while that laptop is attached, and
    refuses ports below 1024, the guest's own ports and 9222, 9229,
    2375 and 2376, whose raw form goes round a repose control or runs
    code by design. Everything in the guest, every agent included,
    reaches a lent port as a local program on the laptop would, which
    is what the docs say where the user sets it. Stops: a port the user
    did not list, a port reachable from off the guest's loopback, and a
    lent port outliving the attach.

14. **The webhook edge between the internet and a guest** (DECISIONS
    I-1110). A webhook route is the one public path into a machine and
    the only place an unauthenticated sender reaches tenant code. What
    bounds it: the URL holds a 128-bit token the api mints, checked
    against an in-memory table of `sha256(token)` on the edge, so a
    wrong token is a 404 with no api call, no wake and no dial, and the
    edge never holds a token in plain text; 20 unknown tokens a second
    per source /24, which is the scan case; 1 MiB of request, refused
    before any wake; 10 deliveries a second per route and 30 per
    project, with 8 at a time, which are per route and per project and
    never per source, because providers send from a few shared
    addresses; and the connection into the guest is the gateway's own
    SSH with a per-project certificate and a single `direct-tcpip`
    channel, so the guest opens no inbound port and the host's nftables
    do not change. What bounds the reply: no 3xx (it becomes 502 with no
    `Location`, so the hostname is no open redirect), no `Set-Cookie`,
    64 KiB, and a body only for JSON, XML, plain text or form data, with
    `Content-Security-Policy: sandbox; default-src 'none'` and
    `nosniff` on every answer. Stops: a scan finding a route; a sender
    waking or starting a machine it cannot name; a tenant serving a
    page, setting a cookie on a `herakraft.co` name, or redirecting a
    visitor from a repose URL. The edge stores no request, so a takedown
    has no content to remove and the operator removes the route.

15. **The browser view between a tenant's desktop and their dashboard
    tab** (DECISIONS I-1216). Three legs, each with its own credential:
    the browser to the api is an ordinary authenticated route plus a
    256-bit ticket in an `HttpOnly; Secure; SameSite=Strict` cookie
    scoped to the stream path, minted for one connect and good for 15
    minutes, held as `sha256` alone and re-checked against the project,
    the owner and suspension on every use; the api to the edge's relay
    on `:6081` is mTLS with the client name `api` pinned against
    `API_CA`, on a listener that refuses an address binding every
    interface, with the WireGuard source address a filter and never the
    credential; the edge to the guest is the gateway's own SSH with a
    per-project certificate and one `direct-tcpip` channel, dialled by
    the login and not by the address, so a certificate that names only a
    recycled guest IP is refused. The guest's per-boot VNC password is
    read by the relay for one handshake and goes nowhere else: not to
    the api, not into a response body, not to the browser. What bounds
    it: one view per project and 64 at a time at the relay, 10 mints per
    user an hour, a slot and a 20-failure ban per source /24 before any
    ticket is read, 1 MiB per message, 120 s idle, 4 hours, and 2 GiB
    per ticket spent on the row so a reconnect cannot start it again.
    Stops: a ticket pointed at another tenant's machine (the stream
    route has no project id to point), anything on the control VM that
    is not the api reaching the relay, a scan costing a dial, a rooted
    guest using the view as free bandwidth, and the guest's password
    reaching a browser. Does not stop: an operator with root on the edge
    reading a live stream out of the relay's memory, as with volumes
    above; or a bug in the page's noVNC, which is a parser in the
    dashboard's own origin and is bounded by one project having one
    owner, not by isolation (I-1216 says what reopens it).

## A host you do not own

A host repose runs is the operator's; a host a user added is theirs,
and root on it is the user, so the hub, the gateway and the api treat
every host as hostile (DECISIONS I-1368). What holds, and the test that
proves each:

- **Placement.** An owned host is eligible only for its owner's
  projects, never for anyone else's; a host repose runs is ineligible
  for an account whose plan sells no fleet memory, unless the owner asks
  for the fleet on a project (I-1366). Owned hosts are outside seats,
  the waitlist and the pool gauges. Proven by
  `internal/api/scheduler`'s `TestOwnershipPlacesBothWays` and
  `TestOwnHardwarePlanNeverReachesTheFleet`, each shown red with the
  ownership filter removed.
- **The hub.** On the edge's wg0 a packet from the host range
  (10.255.0.0/22) or the guest range (10.64.0.0/12) is forwarded to one
  place, the api's gRPC at 10.255.255.1:8443 (I-1382), and to the
  monitoring peer's Loki push; it reaches the edge itself for ICMP echo
  and, from a guest address, the hook ingest on 8443. Everything else a
  host sends is dropped and counted in `host_forward_dropped` or
  `host_input_dropped`: another host's wg address or guests, the control
  plane on any other port, Prometheus's remote-write, the operator sshd,
  the scrapes, the view relay. Proven by the ruleset snapshot
  `edge-ruleset-snapshot` and the two-peer VM test `edge-hub-isolation`
  (`nix/edge/tests`), which sends each packet and reads the counter on
  both sides of it.
- **The gateway.** A connection to a project whose host is owned by an
  account other than the certificate's is refused with `foreign_host`;
  a webhook delivery to it answers 503 without a dial. Proven by
  `internal/gateway`'s `TestAProjectOnAnotherAccountsHostIsRefused` and
  `internal/gateway/webhook`'s
  `TestADeliveryToAProjectOnAnotherAccountsHostIsRefused`.
- **The api.** Every message a host sends is bound to the host whose
  stream carried it: a guest it names must be placed on it
  (`foreign_guest`, I-447), a `Result` or a `BuildLog` must answer a
  command the api sent to it (`foreign_command`, I-1368). I-1368 lists
  every message and its check. Proven by the `foreign_test.go` in
  `internal/api/resting`, `say`, `questions`, `triggers` and `buildlog`.

- **The install step.** `repose host add` prints one line whose
  argument is the join bundle (DECISIONS I-1380): the single-use join
  token and the machine's place on the hub, a WireGuard private key
  with its address and the edge's peer, minted by the api, which keeps
  the public half only. It crosses the user's terminal, clipboard and
  shell history as the token always did, and it is worth exactly what
  the token was worth: before registration, whoever reads it can bring
  up a tunnel as that host and reach the api's gRPC port, which answers
  only a Register with that same token, so the bundle grants the power
  to register a machine as the user's host and nothing more; after
  registration the token is spent and Register has replaced the key, so
  the edge no longer peers it and the bundle opens nothing. An unused
  bundle dies with its token: an unregistered host leaves the edge's
  peer list when its token expires (24 hours) or the host is removed,
  and `repose host rm` then `host add` replaces a lost bundle with a new
  key and kills the old one. Nothing logs it, by test: the api's
  `TestHostAddPeersTheHubBeforeRegistration` reads its own log for the
  argument and the key; the join unit an x86 host runs logs events,
  never the token or the key (`TestLauncherJoinLogsNoSecret`,
  images/appliance-arm64). What this does not stop: a user who
  pastes the line somewhere public before running it, who has handed
  out the right to add a machine to their account, and takes it back
  with `repose host rm`.

What this does not stop: the owner reading their own guests' memory and
volumes, which are theirs; a host lying about itself in its samples,
events and logs, which the api bounds (row 11) and the operator reads
as that host's word; a host probing the hub, which costs it a counted
drop and the operator a number to read. A host you do not own is never
placed with a project that is not its owner's, so there is no tenant on
it to protect from it.

## Non-negotiables

Rules that hold regardless of convenience. Each names its failure.

- **No inbound to hosts.** A host with a public port is a host whose
  hypervisor is reachable from the internet.
- **IMDS is blocked from guests and from tenant builds.** The Azure
  metadata service issues managed-identity tokens; a guest that can reach
  it can act as the host. Tenant code runs in two places with a route to
  it: the guest NIC (dropped in `guest_fwd`) and a fixed-output build on
  the host, which runs in the host's network namespace as a `nixbld` user
  (dropped in `build_out`, I-439). A new way for tenant input to run code
  on a host needs the same drop before it ships.
- **Guests never share a bridge without the drop rules.** A shortcut that
  puts two taps on a plain bridge is a shared L2 between tenants.
- **Claude credentials are never copied, read or proxied by the platform.**
  Anthropic's terms require users to authenticate with their own
  credentials; the copied file also does not refresh. The one place a
  Claude login rests outside a guest is the login share (DECISIONS I-278):
  `/var/lib/repose/users/<user_id>/claude-auth/.credentials.json` on the
  host, written only by Claude Code inside that user's guests.
  - Who can read it: root on the host; the `repose-auth` account (every
    user's share; only its virtiofsd runs as it, each pivot_rooted into one
    user's directory); and every guest of that user. No other user's guest
    has the tag, and hostd never opens the file.
  - What an agent can do with it: read the token, which it already could in
    its own guest, or corrupt it, which signs the user out of every guest
    until the next `/login`. It cannot reach `settings.json` or hooks of
    another project: only the one file is shared.
  - Attack surface added: one writable virtio-fs share per guest, served by
    an unprivileged virtiofsd with `--cache never` and uid translation; a
    virtiofsd escape lands as `repose-auth` (group `hostd`, like the store's
    `virtiofsd`), which can read other users' shares, so it is the same
    class of bug as a store-virtiofsd escape, which already reads guest
    volumes through group `hostd`.
  - Size: the share is the user's own 16 MiB volume (256 inodes) mounted
    at that path (I-464), so the most a guest can write there is that
    volume; it cannot reach the host's root filesystem.
  - Lifetime: 30 days after the user's last guest on the host, then removed
    by hostd's sweep; not in snapshots.
- **Secret values never leave `secrets.ciphertext` and the guest tmpfs.**
  Not in logs, not in `audit_log`, not in api responses, not in build logs.
- **Process samples carry names, CPU, memory, bytes. Nothing else.** The
  privacy policy says, verbatim: "We sample the processes running in your
  environment once a minute and record their names, CPU time, memory use
  and network bytes. We never record command-line arguments, environment
  variables, file paths, file contents, terminal contents, or the prompts
  you give to any agent." `ProcSample` is `{comm, cpu_ns_delta,
  rss_bytes}` and `test/isolation/policy_test.go` fails if it, or
  `GuestSignals`, gains a field. `GuestSignals.last_input_unix` (I-1272)
  is the sixth and the newest: the newest `client_activity` tmux reports
  for a client of the project's session, which is a clock time. tmux
  keeps it per client and guestd asks for it in the same `list-clients`
  call that counts them; no pane is read, no key is read, and the number
  is a second-resolution timestamp whose only use is deciding whether
  the owner is at the machine. The privacy policy's metering paragraph
  names it and says it is a time and not what was typed.
  `AgentProc` gained `agent_id` and `terminal` (I-1676), and they add
  nothing about the tenant's processes, so the policy's metering
  paragraph is unchanged. `agent_id` is opaque: `a` and 16 hex digits of
  an HMAC-SHA256 of the agent's `pid:starttime` under a random key that
  guestd keeps in `/run/repose/agent-id.key` and never sends, so the api
  can tell two agents apart and follow one across samples but never
  learns a process number; for a herdr pane it is the terminal.
  `terminal` is `tmux:` or `herdr:` before the window name `tmux_window`
  already carries. hostd drops an `agent_id` or `terminal` in any other
  form. `AgentProc.started_unix` and `inbox` (I-1784), on an agent with
  no terminal only, are when its process started, as a wall-clock second
  (the guest's `btime` from `/proc/stat` plus the start ticks of the
  process's own stat), and whether guestd holds its inbox socket; the
  dashboard tells two Claude Desktop sessions apart by the first and
  offers a message only where the second is true. Neither names a
  process, a path or anything typed; the privacy policy's metering
  paragraph says the start time is recorded. hostd keeps them only on an
  agent with no window and holds the time to its own clock. The pid, the
  start ticks, an agent's conversation id, its working folder and its
  inbox path stay in the guest (`/run/repose/agents.json`, root 0600). guestd reads `/proc/<pid>/stat` and
  `/proc/<pid>/status` and nothing else of a process: it never opens
  `/proc/<pid>/cmdline` and never opens `/proc/<pid>/environ`, with the single
  exception below. `TestStraceNeverOpensCmdlineOrEnviron` in
  `internal/guestd` runs guestd under `strace -e openat` while it serves a
  Sample and asserts it, because a library added later that reads a command
  line would keep every other test green.
- **guestd reads herdr's agent list, and keeps six fields of it**
  (DECISIONS I-504). On a machine running herdr, guestd (root) connects to
  dev's `~/.config/herdr/herdr.sock` every 5 s, refuses a peer whose
  `SO_PEERCRED` uid is not dev's, and sends only `ping`, `agent.list` and
  `workspace.list`. It decodes `pane_id`, `workspace_id`, `name`, `agent`,
  `agent_status` and `state_change_seq` (and a workspace's `id` and
  `label`, used only to match checkout names) and drops the rest of each
  answer unread, titles and agent session ids included. It never calls
  `session.snapshot`, `pane.process_info` or `pane.read`, whose answers
  carry cwd, argv or screen contents. herdr's hook windows
  (`herdr:<pane_id>`) are sent by `repose-hook` from its own environment,
  so the exception below stays the only one.
- **The one environment guestd reads is `$TMUX_PANE` of a hook's caller.** An
  agent wrapper that POSTs to `/run/repose/hooks.sock` without naming its tmux
  window is resolved by taking the peer's pid from `SO_PEERCRED` and reading
  that one variable out of its environment. Nothing else from that environment
  is read, kept, logged or sent. The alternative, sending the window name in
  the payload, is what every wrapper does when it can; this is the fallback
  so that a hook still reaches the user rather than being dropped.
  `TestStraceReadsEnvironOnlyForTheHookPaneLookup` asserts that this is the
  only environ open, and only on that path.
- **Every `Exec` is audited.** Operator convenience that skips the audit is
  an unrecorded access to tenant data.
- **Certificates expire in 24 hours** and the gateway checks revocation.
  A longer lifetime makes a stolen laptop a longer problem.
- **Code from outside the repository never runs next to a write token.**
  A workflow job that downloads and runs upstream code (the daily agent
  bump) holds a read-only token, keeps no credentials in `.git` and runs the
  binaries with an empty environment; the job that commits runs nothing it
  downloaded, and its result is a pull request a person reviews (DECISIONS
  I-428). Every action is pinned to a commit and every tool to a version
  (I-429). A shortcut that gives the downloading job `contents: write` puts
  a path to `main`, and so to production, in an upstream release.
- **install.sh installs only a release it can verify.** A release's
  `checksums.txt` is signed by the release workflow's `sign` job with a key
  only that job's environment holds; install.sh embeds the public half and
  refuses a missing or failing signature, and pins the checksums of the
  releases cut before signing (I-430). A checksum fetched from the same
  place as the archive proves only that the download finished.
- **A new way to watch a guest adds no inbound to a host and no fourth
  home for a secret.** The browser view (I-1216) reaches the guest
  through the edge's existing SSH, so no host port opens and the host's
  nftables gain nothing; the guest's VNC password keeps its two homes
  and is borrowed by the relay for one handshake. A view that wanted a
  port on a host, or a copy of a credential somewhere a third process
  could read, would be a different feature and needs its own decision.
- **`security_type = Standard` and a size that nests (Intel Dsv7, AMD
  Dasv7, I-1894).** Not security in itself,
  but a Trusted Launch host silently has no `/dev/kvm`, and a fallback to
  containers "just for now" would collapse boundary 1.

## The abuse watch list

`internal/abuse` ships the best-known mining programs, each matched as a
prefix in any case (lolMiner, xmrig-notls). A guest whose sample names one
is stopped by the api (DECISIONS I-239), and guestd always reports these
names even when they fall below the top fifty by CPU, so a miner that
throttles itself to stay off the top of the list still appears in the
Grafana "Abuse" panel. It is a list of names worth seeing and accuses no
one. It leaves what is collected unchanged and decides only which of the
names already collected survive the trim.

```
xmrig*  xmr-stak*  cpuminer*  minerd*  ccminer*  cgminer*  bfgminer*
ethminer*  t-rex*  nbminer*  lolminer*  phoenixminer*
```

Every other name is the operator's, in the api's `ABUSE_LIST` environment
variable on the deployment (DECISIONS I-1826), never in this repository: a
list in the source is a list an abuser renames around. The lists this
repository shipped before I-1826 are in its public history, so the move
protects the names added from then on. The value holds one entry a line:
`name` stops a guest on an exact match, `name*` on a prefix of 4 bytes or
more, `watch:name` only keeps the name in stored samples. A name is any
bytes but NUL and a new line, at most 15 (`kworker/0:0`, `[kthreadd]`). A
line that is not an entry is left out: the api starts with the rest, logs
the line's number and never its text, and the `AbuseListBadLines` alert
fires; `api -check-abuse-list` checks a value before it is saved. The
operator's names never reach a guest, whose root could read them: guestd
sends its top fifty by CPU, the names above and the ones it kept before
I-1826, then the next names by CPU up to hostd's cap of 128, and the api
matches the operator's names across all of it. It stores the top fifty and
the matched names, and marks the rows kept only for the list, which the
user's own samples leave out so a tenant cannot read the list back.
`TestWatchListMatchesSecurityDoc` checks this block against the code.

The matching reads the name only, as the sample always has. The same
decisions block a guest's outbound tcp 25 and the mining-pool ports and
rate-limit its new outbound flows at the host (I-238, I-240), counting each
attempt per guest as a number, never an address.

## Verifying the boundaries

`test/isolation/` has one test per row of the boundary table in
`workstreams/14-security.md` §5, plus policy tests that run without a
host. The host tests take a real host with two guests of two users and run
scripts through command prefixes given in the environment
(`REPOSE_ISOLATION_EXEC_A`, `_EXEC_B`, `_HOST_EXEC`, the addresses; the
package doc lists them); a test whose inputs are missing skips by name,
so a green run with skips proves only the rows that ran. They run before
every release and against the staging host nightly; `ops/RUNBOOK.md`
"Suspected cross-tenant access" runs them during an incident. The policy
tests pin the sample message shape, the verbatim policy sentence, the
watch list and the credentials exclusion, and run in ordinary CI.

Dated reviews of the code against this document live in `security/`:
[security/review-2026-09-20.md](security/review-2026-09-20.md) (the tree
before deployment) and [security/review-2026-09-21.md](security/review-2026-09-21.md)
(`main` as deployed on host-01, the edge and the control VM, the M5
final review).

## Reviewing a workstream

Applied at each workstream's PR, recorded as a comment line in
`workstreams/STATUS.md`:

- Every new log call checked against `ops/OBSERVABILITY.md` "Never in a
  log field".
- Every new listener: which interface, which firewall rule admits it,
  which identity it checks.
- Every new secret or credential: which of the three homes it lives in,
  who can read the file, whether it ever crosses a process boundary as an
  argument or an environment variable.
- Every new command from a peer: which fields are validated (ids, paths,
  sizes) before they touch the filesystem or a shell.
- Every new privileged process: which user, which capabilities, which
  sandbox; "root because it was easier" is a finding.
- The workstream's boundary rows above: which test in `test/isolation/`
  covers them, or which one is added.

## Not mitigated in the first release

- **Every guest's hypervisor is the same `hostd` user** (review L-11,
  after H-2 was fixed by I-51). A KVM escape lands as `hostd`, whose unit
  can open only its own volume and sees only its own guest directory; but
  every tap is owned by that uid, so an escaped hypervisor could attach to
  another guest's tap (its frames are still admitted per tap by the bridge
  ruleset). One user per guest would close it.
- **One Blob identity for every host** (review M-3). Each host can read
  and delete every tenant's snapshots fleet-wide. Per-host containers or
  api-issued SAS tokens close it. Since I-462 a changed snapshot is not
  restored (boundary 12); snapshots taken before I-462 are not covered.
- **Hosts registered before I-139 trust no Host CA until their first
  rotate** (review M-1, closed in code 2026-09-21 by I-139:
  `RegisterResponse.host_ca_pub`). host-01 is one of them; the runbook's
  "Operator certificate refused by a host" is the by-hand step at the
  next switch. And the bootstrap key stays on every host while
  `repose.host.bootstrap.enable` is on (I-92), so operator access is
  "certificate or the bootstrap key", not certificate-only, until 01/11
  turn bootstrap off.
- **Operator access to tenant volumes.** Root on a host can read any thin
  volume. Mitigation is per-project LUKS with keys held by the api
  (DECISIONS R3-10). Until then the audit log records operator logins and
  the privacy policy does not claim otherwise.
- **Side channels between guests** (cache timing, Spectre-class). Cloud
  Hypervisor and the kernel mitigations are enabled; no further isolation
  (core pinning, no SMT sharing) is done. A tenant extracting another
  tenant's secrets by side channel is judged unlikely at this scale and
  price; a paying customer who needs that gets a dedicated host, which the
  scheduler does not yet support.
- **Nested-virtualization escape.** The guest-to-host boundary is KVM
  running inside Hyper-V. A KVM escape lands in the Azure VM, not in
  Azure. This is the same posture as AKS Pod Sandboxing.
- **Abuse detection is partly automatic.** A guest running a known
  cryptocurrency miner (by process name) is stopped with a snapshot, and
  three such stops in 24 hours hold the project until an operator runs
  `repose-admin abuse clear` (DECISIONS I-239). The hold covers copies:
  a held project cannot be restored as a new project, started
  or not (I-460). Outbound tcp 25 and the
  mining pools' default ports are blocked (I-238, I-239), and new outbound
  flows are rate-limited per guest (I-240). Anything else (a miner under
  another name, a scanner, spam over a submission port) is a sample or a
  counter on a dashboard, and a human decides.
- **Denial of service against the gateway or api.** Rate limits exist per
  user. The gateway bounds connections still in the handshake per source
  and in all, separately from authenticated relays, and the edge's
  nftables caps open and new connections per source on 22 (I-435), so one
  address cannot fill the gateway. Since I-1110 the public :443 has the
  same shape of cap at a size sized for providers, which send every
  tenant's deliveries from a few shared addresses: 256 open connections
  and 100 new a second per source in nftables, with the real rates per
  route and per project inside the gateway. A distributed flood can
  still fill the 512 handshake slots and delay logins; there is no
  upstream DDoS protection beyond what Azure gives a public IP, and one
  edge VM carries SSH and webhooks alike, so a flood on :443 also slows
  logins.
- **Supply chain of the agent overlay.** Agents are repackaged from
  upstream binary releases with pinned hashes; there is no independent
  verification of upstream builds. The hash is what upstream served when
  the bump ran; the bump PR's review is the check, and the bump job holds
  no write access (I-428).
- **A forged `main`.** install.sh and its signing public key are served by
  the site `main` deploys, so whoever can push to `main` can change both.
  The `main` ruleset (owner's setting, I-428) is what stops that.
- **Filesystem tools read what a guest wrote.** hostd runs `dumpe2fs` on
  every snapshot, `e2fsck -fp` on every restore and `blkid` before mkfs, over
  a volume whose every byte the guest may have chosen. Both run sandboxed (I-465): a dynamic user
  with no capabilities and no network, no view of hostd's state, and only
  that one device. A parser bug in e2fsprogs therefore needs a second,
  kernel or systemd, bug to reach the host; it can still corrupt or stall
  that one guest's snapshot or restore. `blkid`, which probes a volume
  before mkfs (a guest's, when a failed create is retried), runs in the
  same sandbox.
- **A tenant's agent misusing the tenant's own tool logins.** Inside the
  guest, gh and Codex tokens are readable by any process as `dev`. That is
  the same exposure as on the tenant's laptop.

## Fixed since the reviews

- **The api's `/metrics` was on the public entry point** (M5 review,
  High). Fixed by I-136: the user listener no longer serves it; I-133's
  allow-list router is defence in depth.
- **The edge's sshd ran with NixOS defaults** (review M-2). Closed on the
  live edge 2026-09-21: operator sshd on 2222 with password and
  keyboard-interactive off, `prohibit-password`, verbose logging, admitted
  only from the tunnel and the operator address
  ([security/review-2026-09-21.md](security/review-2026-09-21.md)).
- **hostdev held secrets in plaintext on the edge** (review M-4). Closed
  2026-09-21: `hostdev` is gone from the edge and its state directory and
  the M1 identity on host-01 were removed with no copies kept.

## Reporting

Security reports go to the owner's email listed on `repose.run`.
Incident handling is in `ops/RUNBOOK.md` under "Suspected cross-tenant
access": who is told, what is captured, how a tenant is notified within
72 hours, and the isolation-suite invocation that confirms or refutes.
