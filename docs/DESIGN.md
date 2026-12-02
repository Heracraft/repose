# repose: full design

Status: agreed 2026-09-17 after a structured design interview. This is the
whole system. Every other doc under `docs/` is a slice of this one; when a slice
needs more detail than this doc carries, the slice wins on detail and this doc
wins on intent. Changes go through `DECISIONS.md`.

## 1. The one idea

A developer's laptop is the wrong place for a coding agent to run for six
hours. It sleeps, it loses Wi-Fi, it gets closed and carried to the gym. repose
gives each project a persistent Linux microVM on a shared host, provisioned from
a Nix configuration, reachable over SSH through a gateway, where an agent runs
inside tmux and keeps going. The developer checks back from the laptop, a phone,
or an IDE's remote mode. The environment is the same one every time because it
is a NixOS closure.

The commercial idea is the same sentence: devs will pay a flat monthly amount to
not think about this, and power users will pay by the hour past that.

## 2. What a user experiences

```
$ cd ~/code/todo-app
$ repose login                     # browser opens, Logto, GitHub sign-in, done
$ repose run                       # creates project "todo-app" on first use,
                                    # boots a guest, syncs the working tree,
                                    # attaches to tmux inside it
dev@todo-app:~/todo-app$            # tmux session "todo-app", window "shell"
^b d                                # detach; the guest keeps running
$ repose run -p "finish the auth flow, run the tests, commit"
                                    # opens tmux window "claude", starts Claude
                                    # Code's TUI, types the prompt
$ repose status
todo-app  running 2h14m  large
  agents     claude working
  checkout   main: 2 commits not on this laptop
  ...
$ repose open 3000                 # http://localhost:3000 -> guest's :3000
$ repose attach                    # back into tmux, see what the agent did
$ repose stop                      # snapshot, then deallocate; a stopped project costs nothing
```

Everything else (`secrets`, `config`, `snapshots`, `logs`, `destroy`, `start`)
is a variation on that loop. The dashboard at `repose.run` shows the same
projects, their cost, secrets, and a config menu for people who do not write
Nix.

## 3. Tenancy model

- A **user** is a Logto identity, signed in with GitHub. One user, one card,
  many projects. No teams in the first release.
- A **project** is one microVM (the **guest**) plus its thin volume, its
  snapshots, its Nix fragment, and its metering rows. Projects are identified by
  the git remote URL plus the user, overridable with `repose run NAME`. Nothing is
  written into the user's repository.
- A **host** is an Azure VM running NixOS that holds many guests from many
  users. Isolation between users is the hypervisor boundary (Cloud Hypervisor on
  KVM), never a container boundary.
- A project is pinned to one host for its lifetime. It moves only by restore
  from snapshot onto another host.

Each user's limits are enforced in the API, not the host: the plan's memory
caps what runs at once, its disk caps what is kept, counted by the bytes
each project's volume holds rather than its size (DECISIONS I-585), and
one cap of 100 projects per account, running or stopped, bounds abuse
(DECISIONS I-569).

## 4. Hosts

**Hardware.** Azure v7 sizes, Intel Dsv7 (Granite Rapids) or AMD Dasv7
(Turin), East US, created with `--security-type Standard` (the
subscription cannot create v5 or v6 sizes, DECISIONS I-39). New hosts are
AMD (DECISIONS I-1894). **A fleet has one size per host, not one size.**
host-01 is `Standard_D16s_v7` (16 vCPU, 64 GB, about $770 a month
on-demand), which holds 7 large or 14 small running guests with its roughly
8 GB host reserve; stopped projects cost only disk, so 20 projects fit as
long as about a dozen small ones run at once. The launch adds host-02, a
`Standard_D64s_v7` (64 vCPU, 256 GB) with a 2048 GB data disk, beside it and
with no downtime, and host-01 is retired later by moving its projects across.
Each host's size, class and disks come from its entry in the `host_shapes`
map, with the fleet-wide value as the fallback for anything the entry leaves
out, so a host that names no entry is byte-for-byte what it was. Growing a
host in place is still deallocate, resize, start, with its guests stopped for
the minutes it takes, because the guest volumes live on the managed data disk
and not the local temp disk; that is why capacity is added as another host.
See DECISIONS I-14. Trusted Launch and Confidential
VMs disable nested virtualization. AMD was excluded until 2026-12-02 on a
2022 measurement of older Azure AMD sizes (50 to 90 percent nested-KVM
penalty, Cloud Hypervisor issue #4827). Measured again on v7, with ten busy
neighbour guests, an Intel `D32s_v7` guest's 10 ms sleep overran by 69 to
96 ms at p99 and an AMD `D32as_v7` guest's by 0.23 to 0.74 ms, and the AMD
size costs 31 percent less (`docs/reports/2026-12-02-guest-speed.md`,
DECISIONS I-1894). Only Dasv7 and Dalsv7 are allowed: older AMD sizes are
unmeasured, and sizes with a local disk do not pass the installer's disk
check. Both vendors run one host configuration, which loads the KVM module
for the CPU it finds. ARM sizes do not support nested virtualization.

**OS.** NixOS, installed onto the stock Ubuntu image with `nixos-anywhere`
from `nix/hosts/`. The host configuration declares:

- `hostd` (Go, systemd service) and nothing else that touches tenants.
- A bridge `br-guests` with a per-host `/22` from `10.64.0.0/12`, allocated by
  the control plane at host registration.
- nftables: NAT for guest egress, default deny guest-to-guest and
  guest-to-host, a drop rule for `169.254.169.254` (Azure IMDS hands out
  managed-identity tokens), per-guest egress shaping at 200 Mbit/s.
- An LVM thin pool `vg-guests/thin` on one Premium SSD v2 managed data disk,
  sized per host (512 GB on host-01, 2 TB on host-02), one thin volume per
  guest. The volumes' sizes sum past the
  pool by design (plans count what volumes hold, I-585); the pool is
  guarded by what it holds (I-586, below).
- `virtiofsd` per guest, exporting `/nix/store` read-only.
- Kernel with KVM enabled, `vhost_vsock`, `nf_tables`, and the Cloud Hypervisor
  package from nixpkgs (v53 at time of writing).
- WireGuard client to the edge (outbound only), Fluent Bit, node_exporter.
- No public IP. Inbound NSG: nothing. Outbound: unrestricted (guests need it).

**Capacity.** Memory is never oversubscribed, and on the shapes Azure
sells it is no longer the only binding constraint: CPU binds first on a
host with 4 GB per core or less (DECISIONS I-734,
`proposals/2026-10-14-host-cpu-capacity.md`). The host reserve is an
eighth of the host's memory, never below 2 GiB and never above 16 GiB
(I-724): 8 GB on a 64 GB host and 16 GB on a 128 GB one, as the two flat
steps it replaced were, and small enough on a small host that one can
still run a guest. A `D64s_v7` has memory for 30 large
guests, 55 small, or 15 XL, in any mix, and a `D16s_v7` for 7 large or 14
small. v7 sizes expose disks over NVMe only, and both
disks are resolved at install time from their namespace ids, because which
controller enumerates first is not fixed (DECISIONS I-41, I-647). CPU is
oversubscribed at most 1.5 committed guest vCPUs per **physical core** --
half of a `D64s_v7`'s 64 Azure vCPUs are SMT threads of the other half --
which that `D64s_v7` reaches at 48 guest vCPUs, so its CPU allows 24 large
guests where its memory allows 30 (I-734, I-736, I-784). Capacity is added
by hand: an alert fires at 80 percent reserved memory, another past one busy
guest vCPU per core (I-738), and a human runs the OpenTofu apply for the
next host.

**Thin pool capacity** (DECISIONS I-586). A full pool fails or stalls the
writes of every guest on it, so it is watched by what it holds, data or
metadata whichever is fuller, and never by the volumes' sizes. hostd
reports the pool's size and free bytes in every heartbeat. At 70 percent
the scheduler places no new project there (a create, or a restore as
a new project) and hostd sends `pool_high`, which is the `PoolHigh`
warning: the remaining 30 percent is room for the guests already on the
host to grow into while a human grows the data disk (an online Premium SSD
v2 resize, `pvresize`, `lvextend`). lvm autoextends the pool into the VG's
5 percent headroom at 80. hostd refuses a create, restore or grow at 85,
`PoolFull` pages at 90, and hostd refuses a start at 95: a stopped
project lives on its host and a start adds a writer, so at 95 it waits
for the operator rather than risk the pool. Nothing stops a running guest
for the pool.

**A host that restarts** (DECISIONS I-643, I-644, I-649, I-650). One unit
after boot activates the pool; the initrd has no LVM, since an
activation the initrd's teardown killed is what kept host-01's guests down
for 9 hours on 2026-10-10. The unit clears an interrupted activation's
leftovers and retries, but never retries or repairs a pool whose metadata
check fails: that pages and the owner decides. While the pool is
unavailable the host reports it, nothing is placed there, and a start is
refused with `volume_unavailable`, the project left stopped with its disk
intact. A graceful shutdown presses every running guest's power button
and gives it 20 seconds, so its last writes reach its disk; a crash does
not. Hosts boot with a 240 s NVMe timeout (a live migration stalls the
disk) and a 10 s boot menu, and root has a console-only password from a
file placed by hand (I-654).

**Benchmark gate.** Deferred (DECISIONS I-12): the separate M0 benchmark
was not run; the first M1 host measured itself instead (`RESEARCH.md` §11
onwards). The rule stands: if nested virtualization costs more than roughly
20 percent on CPU, disk or network against a plain Azure VM of the guest's
size, hosts move to Hetzner metal and nothing else in this design changes.

## 5. Guests

**Runtime.** One Cloud Hypervisor microVM per project, launched by `hostd` as a
transient systemd unit from a runner package built by `microvm.nix`. The
host's `/nix/store` is mounted read-only over virtio-fs at `/nix/store`;
the guest's own writable overlay for `/nix/var` and everything else lives on
its thin volume. Guests never build; the host builds and the guest sees the
result.

**Size classes.**

| Class | vCPU | RAM | Default volume | Monthly cap (see PRICING) |
|---|---|---|---|---|
| tiny | 0.5 | 2 GB | 10 GB | $49 |
| small | 1 | 4 GB | 20 GB | $49 |
| large | 2 | 8 GB | 40 GB | $99 |
| xl | 4 | 16 GB | 80 GB | $199 |

Every class is 4 GB of memory per guest vCPU, uniformly (DECISIONS I-784,
amending R3-2's 2 GB; I-1168 adding `tiny`). The ratio is uniform so that
a host's placeable memory fixes its guest-vCPU count whatever mix of
classes is sold: two `small`, or four `tiny`, commit the vCPUs of one
`large`, as they already took its memory. `tiny` is why the sold CPU is
counted in thousandths of a vCPU wherever it is counted (500, 1000, 2000,
4000): the ratio has no whole answer below 4 GB, and a 2 GB class with a
whole vCPU would make the seat count overstate a host that sells them by
twice. A `tiny` boots one vCPU and its cgroup holds it to half of one.

The classes are described by what they are big enough for, and every one
of them runs always-on agents: `tiny` drives a browser, calls APIs and
makes documents; `small` runs an agent on a codebase; `large` and `xl`
are for the hardest work, builds, test suites and several agents at once.
No class is "the class for agents" (DECISIONS I-1168).

**Burst ceilings**, on a host with `repose.host.burst.enable` (DECISIONS
I-1126, I-1798; on for host-02): tiny 2, small 4, large 6, xl 8. A guest
cold-started there boots with that many vCPUs and runs with no CPU cap. A
busy host is divided by the guests' cgroup weights, in proportion to the
cores each class sells, so every guest keeps at least its base; a guest is
capped at its base only when its account is past the period's burst
allowance or it is resting. The vCPU column above is what the class sells,
and it is the only number placement, the seat count and the cgroup weight
read. Memory does not burst.

Volumes are thin-provisioned, resizable upward from the CLI. The plan's
disk counts the bytes a volume holds (the thin volume's allocated blocks),
and its size is only the ceiling it may grow to (DECISIONS I-585,
replacing "billed on allocated size" of R5-5). The guest trims its free
blocks daily and at every stop, so a deleted file stops counting within a
day. Resize is one `lvextend` on the host plus an online filesystem
grow issued by `guestd`.

**Base image (the platform NixOS module).** Everything a guest has regardless
of user config:

- NixOS unstable, kernel with overlayfs, cgroups v2, nf_tables, vsock.
- User `dev`, uid 1000, passwordless sudo, in `docker`. Nothing runs as root
  except `guestd` (for freeze and switch) and system services. Claude Code
  refuses `--dangerously-skip-permissions` as root, so `dev` is not optional.
- `guestd` (Go) on vsock, no network listener.
- Docker daemon (rootful), containerd, `docker compose`.
- tmux with `set -g set-clipboard on` (OSC52 copy-out over SSH), mouse off
  (DECISIONS I-364),
  256-colour, a session named after the project created at boot.
- OpenSSH trusting the platform CA, `AuthorizedPrincipalsFile` lists the
  project id; password auth off; only `dev` may log in.
- The agents from the platform overlay: `claude-code`, `opencode`, `codex`,
  `gemini-cli`, `pi-coding-agent`. Each has a `repose` wrapper that installs
  the notification hooks and names its tmux window.
- One headed Chromium for the agents on the X display `:99` (TigerVNC's
  Xvnc, openbox), shared by Playwright MCP and chrome-devtools-mcp over
  CDP, plus `playwright-driver.browsers` (DECISIONS I-246). The viewer
  (websockify and repose's page) stays off until `repose browser` asks,
  and only views that same browser, at the size of the user's tab
  (`features/browser.md`, I-292).
- Toolchain from `nix/guest/base/tool-list.nix`: node 24, pnpm, python
  3.12, uv, go, rustup, just, ripgrep, jq, gh, git, direnv with nix-direnv,
  starship, zoxide, eza, a C toolchain and everyday CLIs (I-218).
- `fs.inotify.max_user_watches=1048576`, `max_user_instances=1024`.
- Under load, the user's keystrokes get through first. The SSH session
  scopes and the tmux server run at ten times a pane's CPU weight. Once
  memory runs out, the kernel kills rather than thrashes, and the SSH
  session, the tmux server, dev's user manager, guestd and journald are
  the last killed and the last paged out; the largest build or dev
  server goes first, and agents are kept (DECISIONS I-200, I-494, I-576).
- `TZ` and `LANG=C.UTF-8` set from the user's profile; `TZ` defaults to the
  laptop's zone as reported by the CLI at project creation.
- Fluent Bit is not in the guest. Console output goes to hostd over the
  serial device; application logs stay in the guest.
- `repose-guest-profile`: a small script the CLI's `open`, `sync` and hooks
  rely on, documented in `interfaces/guest-conventions.md`.

**User config (the fragment).** A home-manager module supplied by the user,
either written by hand or generated from the dashboard's menu. It is merged on
top of the base. Evaluation is pure, restricted (`restrict-eval`, no
import-from-derivation, no `builtins.fetch*` outside the flake inputs the
platform provides), and capped at 60 seconds. Builds are sandboxed, capped at
30 minutes wall time and 8 cores, with substitutes from cache.nixos.org and the
platform's overlay cache. Errors are shown verbatim in the CLI with the file
and line in the fragment. See `workstreams/12-nix-config-pipeline.md`.

**Applying a change.** The host builds the new guest system closure into the
shared store. `hostd` tells `guestd` over vsock to run the new system's
`switch-to-configuration switch`. The guest does not reboot unless the kernel,
initrd, or the virtio-fs share layout changed, in which case the CLI says so
and asks. Base bumps from the platform are applied the same way, weekly, with
a per-project `hold` flag and a changelog line in `repose status`.

**Resting.** A running guest nobody is using has its vCPUs paused and its
memory left resident on the host, so it spends no CPU while it waits
(DECISIONS I-818). Every process, socket, open file and byte of guest
memory survives; the guest's state stays `running` and the user reads it
as frozen. Anything that reaches for the machine wakes it first -- a
session through the gateway, an answer to an agent, a secret, a
configuration apply, a snapshot, or a user timer inside the guest that
comes due -- and the wake is a `vm.resume`, a clock step and a ping, not a
boot. A resting guest holds its plan memory exactly as a running one
does, so nothing about placement or seats changes. An outbound connection
the guest left idle across a rest may have been dropped by the NAT
gateway or by the remote server, which is the one thing a rest costs.

**Boot.** A stopped guest starts in under 5 seconds because its closure is
already in the host store. A new project's first start is bounded by building
its fragment; the CLI streams the build.

## 6. Storage and snapshots

- Thin volume per guest on `vg-guests/thin`, ext4, mounted by the guest as its
  root overlay's upper dir and `/home`.
- Snapshot = `guestd` runs `fsfreeze -f /`, hostd takes an LVM thin snapshot,
  `guestd` runs `fsfreeze -u`, freeze window under one second. The snapshot's
  used blocks (DECISIONS I-164) are read eight chunks at a time around the
  page cache (I-571) and streamed `zstd`-compressed to Azure Blob (`repose-snapshots` container,
  path `<user>/<project>/<timestamp>.img.zst`), then the LVM snapshot is
  removed. On `stop` the upload runs while the guest shuts down (I-404).
- Schedule: nightly at 03:00 in the host's timezone, and on every `stop`.
  Retain 7 daily. After `destroy`, keep the last snapshot 30 days. After
  account cancellation, stop all guests, keep snapshots 30 days, then delete.
- Restore creates a fresh thin volume from the stream, on any host. This is
  the only way a project moves hosts.
- Blob uses Azure server-side encryption. Per-project LUKS is a documented
  upgrade (DECISIONS: R3-Q10), not built.
- Every snapshot writes a `snapshots` row; the CLI's `snapshots list` and
  `snapshots restore` read it.

## 7. Network

```
laptop ──ssh──▶ edge (public IP)  ──wireguard──▶ host br-guests ──▶ guest
                 gateway :22                        10.64.x.y
                 wg hub  :51820/udp
laptop ──https─▶ Coolify VM (public IP) : api, web, logto
host ──grpc/mtls (outbound)──▶ api.repose.herakraft.co (internal, I-1156)
host ──wireguard (outbound)──▶ edge
guest ──NAT──▶ internet (shaped)
guest ──vsock──▶ hostd
```

- Hosts have no inbound. They dial the edge's WireGuard endpoint with a key
  issued at registration, and the API's gRPC endpoint with a client
  certificate issued at registration.
- The edge advertises `10.64.0.0/12` into its routing table via the per-host
  WireGuard peers. The gateway dials `10.64.x.y:22` for a guest.
- Guests reach the edge's WireGuard address only on the hook-ingest port and
  the noVNC relay; everything else is egress to the internet.
- Preview URLs (`3000-todo-app-heracraft.repose.run`; the hostname carries
  the handle because slugs are unique per user, not globally) are not built
  in the first release. The design: the edge terminates TLS with a wildcard cert,
  authenticates with a cookie from Logto, and proxies to the guest port over
  WireGuard. It is documented in `features/ports-and-previews.md` so the
  gateway is written with that path in mind.

## 8. Identity and access

- **Login.** Logto (self-hosted, already running) with the GitHub connector.
  The CLI uses authorization code with PKCE and a loopback redirect; when no
  browser is available it falls back to device code (Logto supports RFC 8628
  since v1.38). The CLI stores the refresh token in the OS keychain where one
  exists, else `~/.config/repose/credentials.json` mode 0600.
- **API auth.** JWT access tokens for the `https://api.repose.herakraft.co`
  resource, verified by the API against Logto's JWKS. The resource is an
  opaque audience, not an address: it kept its name when the api moved to
  `api.repose.run` (DECISIONS I-1156).
- **SSH.** The API holds an SSH CA (ed25519, key in the secrets store). On
  `run` and `attach` the CLI sends the public half of its own key
  (`~/.ssh/repose/id_ed25519`, generated without a passphrase and used for
  nothing else; the user's keys are never touched, DECISIONS I-149) and
  gets back a certificate with principal `<project-id>`, valid 24 hours,
  extensions `permit-agent-forwarding,permit-port-forwarding,permit-pty`.
  The CLI writes `~/.ssh/repose/hosts` with one `Host` block per project
  (multiplexed, so a command makes one connection), and
  `~/.ssh/repose/config`, included from the user's main config by a line
  the CLI adds once and verifies with `ssh -G` (I-151). That config runs
  `repose ssh-prepare` before any ssh to `<project>.repose` reads the
  blocks, so plain ssh, scp, rsync, git and editors reach every project,
  one created elsewhere or with an expired certificate included (I-281).
  The CLI refreshes the certificate silently while the Logto refresh
  token is valid.
- **Gateway.** Go, `golang.org/x/crypto/ssh`. Login name is
  `<project-slug>.<user-handle>` (e.g. `todo-app.heracraft`). The gateway
  verifies the certificate against the CA, resolves the project through the
  API, and proxies the connection to the guest, presenting a host certificate
  signed by the same CA so the client verifies the gateway without
  known_hosts prompts. It never terminates the user's session into a shell
  itself; it is a TCP-level relay after auth.
- **Guest side.** sshd trusts the CA and requires principal `<project-id>`.
  A certificate for one project cannot open another.
- **Revocation.** Logout or a stolen laptop: the API adds the certificate's
  serial to a revocation list the gateway checks; 12-hour expiry bounds the
  rest.

## 9. Control plane

Go binaries in one module (`cmd/`), one Postgres.

- **`api`**: HTTP JSON for the CLI and dashboard, gRPC server for hosts,
  scheduler, SSH CA, secrets, metering aggregation, Polar webhooks, hook
  ingest, notification fan-out. Stateless; scale by replicas behind Coolify.
- **`hostd`**: on each host. Holds the gRPC stream, executes guest lifecycle
  (create, start, stop, destroy, resize, snapshot, restore, apply-config),
  runs builds, reports metrics and guest process samples.
- **`guestd`**: inside each guest, vsock only. Freeze, switch, resize-fs,
  tmux setup, process sampling, hook relay, notification of readiness.
- **`gateway`**: on the edge. SSH relay plus, later, the HTTPS preview proxy.
- **`repose`**: the CLI.
- **`repose-admin`**: the operator's CLI, run in the api container.
- **`repose-hook`**: in each guest; agent hooks run it to POST events to
  guestd's hook socket.

Postgres holds users, projects, hosts, guests, volumes, snapshots, secrets
(ciphertext), certificates issued, meter samples, invoices, notifications,
config revisions, build logs. Schema in `interfaces/db-schema.md`.

The scheduler is a function, not a service: on `create`, pick the host with
the most free reserved memory that is `ready`, whose thin pool stays at
most 70 percent used with the new volume's first bytes in it (I-586), and
whose committed guest vCPUs stay within 1.5 per physical core with the new
guest's in them (I-736), reserve the guest's memory in a transaction, and
send the create command. A host that has not heartbeated for
90 seconds is `unreachable` and receives no placements.

**Deployment.** `api` and the dashboard are single-container Coolify
applications (Dockerfile, health check, so they get rolling deploys) on an
Ubuntu LTS VM in Azure that the owner's existing Coolify instance manages as a
server (DECISIONS I-83); Logto runs there the same way, and Coolify itself
runs where it already did. Postgres is a Coolify-managed database on that VM
with nightly dumps to Cloudflare R2. The edge is a separate NixOS VM
(`nix/edge/`) deployed with `nixos-rebuild switch` because the gateway needs
a raw port and WireGuard needs the kernel module, and a Coolify port mapping
would cost it rolling deploys. Coolify cannot manage NixOS servers, hence the
Ubuntu VM. A switch of the edge keeps open SSH sessions: systemd holds
port 22, and the old gateway hands new connections to the new one and
serves its own until they end (DECISIONS I-470..I-472). The edge is still
one VM, so its reboot ends every session; the way to two edges behind a
load balancer is DECISIONS I-473.

## 10. The CLI

`repose`, one static Go binary, installed by `curl | sh` or `nix run`. The
command list and flags are `apps/web/src/content/docs/cli.md`, which
`internal/cli/docs_test.go` keeps equal to the binary. Global `--project`
overrides the cwd-derived project.

Project resolution: read `git remote get-url origin`, normalise
(`git@github.com:a/b.git` and `https://github.com/a/b` are the same), look up
`(user, remote)` in `~/.config/repose/projects.json`, then the API. No remote
and no name gives a project named after the folder (I-358).

`run` sequence:

1. Resolve project; create it if new (size from `--size`, default large;
   agent default claude).
2. Ensure the guest is running; stream build output if a config build is
   pending.
3. Get or refresh the SSH certificate, write SSH config.
4. Sync: the laptop's commits travel in a git bundle over SSH (the guest
   never fetches from origin, nothing is pushed), the laptop's `HEAD` is
   checked out, and staged and unstaged changes follow as two diffs, with
   untracked files as a tar. If the guest changed files the sync would
   write, refuse, name them and offer `--stash-machine`, which moves
   them to a git stash (I-618); its changes elsewhere stay (DECISIONS I-573,
   `features/sync-at-launch.md`). A guest branch with commits the laptop
   lacks takes a merge of the laptop's commit when git can make it
   cleanly (I-574). Since DECISIONS I-367 `run` does this
   only into a guest whose checkout has no commit yet; `repose sync` does
   it on demand.
5. Sync credential files listed in `features/secrets.md` (gh, Codex,
   opencode). Never `~/.claude/.credentials.json`.
6. If a prompt was given: open a tmux window named after the agent, start the
   agent's TUI, send the prompt. Otherwise attach to the session's current
   window.

All of it is idempotent; running `repose run` twice attaches twice.

## 11. Agents, browser, MCP

- Agents ship from `nix/overlay/agents/`, a platform-owned overlay that
  repackages upstream binary releases (as the community flakes do) and is
  bumped by a scheduled job that opens a PR with the version diff. nixpkgs is
  the fallback, never the primary, because it lags Claude Code by weeks and
  Gemini CLI by months.
- Each agent's wrapper installs hooks: on completion and on needs-input, POST
  to `guestd`'s hook endpoint (a Unix socket), which relays over vsock to
  hostd, which forwards to the API. Claude Code uses its `Notification` and
  `Stop` hooks; the others use their equivalents or a tmux pane-idle
  heuristic where no hook exists, and the doc for that agent says which.
- Claude login happens inside a guest, once per user: the first `run` with
  agent claude detects no credentials and runs `claude` so the user pastes
  the code from the browser. The file Claude Code writes is shared into
  every guest of that user on the host, so the other projects are signed in
  too (DECISIONS I-278). `repose secrets set CLAUDE_CODE_OAUTH_TOKEN` (from `claude
  setup-token` on the laptop) is the headless fallback and loses Remote
  Control, connectors and Claude in Chrome. Anthropic's terms require each
  user to authenticate with their own credentials on hosted platforms; the
  platform never reads, copies or proxies Claude auth; the login share is
  storage the user's own guests share, which hostd creates but never opens.
- Browser: one headed Chromium on a virtual display, shared by Playwright
  MCP and chrome-devtools-mcp, in every guest (I-246). `repose browser`
  starts the viewer and forwards its port in the background so the user
  can watch or take over the browser the agent is using, in one command
  (I-292). Claude in Chrome cannot work from a guest; `repose browser
  bridge` (I-296) reverse-tunnels the laptop's own Chrome (its DevTools
  switch, Chrome 144+) to the guest's endpoint so the same two MCP
  servers drive the laptop's browser, logins included, while the laptop
  is open.
- MCP: HTTP and API-backed servers work as on a laptop. Laptop-bound stdio
  servers are unsupported in the first release; `repose mcp forward` (wrap
  with mcp-proxy, reverse-tunnel, register in the guest) is the planned path
  and is written up in `features/agents.md`.

## 12. Secrets

Three kinds, three treatments:

1. **Tool logins the laptop already has**: `~/.config/gh/hosts.yml`,
   `~/.codex/auth.json`, `~/.local/share/opencode/auth.json`, and the
   laptop's whole effective git config minus a denylist (credentials, ssh,
   signing, proxies; DECISIONS I-195). Copied at `run` over SSH into the guest,
   mode 0600, owned by `dev`. The platform never sees them.
2. **Claude Code**: never copied. The user's own `/login` writes it to a
   per-user directory on the host that only that user's guests mount
   (DECISIONS I-278). See section 11.
3. **Named secrets** (`repose secrets set NAME`): encrypted by the API with a
   per-user data key, itself wrapped by an Azure Key Vault key. Ciphertext and wrapped DEK in Postgres. Delivered to
   the guest at start as `/run/repose/secrets/NAME` (tmpfs, 0400 dev) and
   exported into login shells as environment variables. Rotating the Key Vault
   key re-wraps DEKs without touching ciphertext.

Guest disks are protected by Azure's encryption of the host's managed disk.
An operator with root on a host can read a tenant's volume; per-project LUKS
closes that and is a recorded upgrade.

## 13. Notifications

`api` receives hook events `(project, agent, kind in {completed, needs_input,
error}, summary)` and delivers by the user's configured channels: email
(Resend) and ntfy (any ntfy-compatible endpoint the user sets, so phone apps
work). Telegram and Discord webhooks are next. Events also show in `repose
status` and the dashboard. Claude Code Remote Control and channels remain
available to users who log in with a subscription; the platform proxies
neither, reads no transcript and opens no port for them. It does start
Remote Control, where the user asked for it with `remote_control = true` in
`config.toml`: `remoteControlAtStartup` in the machine's Claude settings and
a `remote-control` tmux window running `claude remote-control`, so the
Claude app can read, prompt and start sessions on the machine (DECISIONS
I-1132, amends this paragraph). Off unless asked for (I-1134).

## 14. Billing and metering

A monthly plan through Polar (I-604), chosen before the first machine starts,
with a card at checkout and a week free (DECISIONS I-289, superseding the
hourly meter this section first described). Solo, $49 a month, buys 8 GB
of memory that may run at once (one `large`, or two `small`), 100 GB of
disk and 250 GB of egress; Plus, $89, buys 16 GB, 250 GB and 500 GB;
Pro, $169, buys 32 GB, 500 GB and 1000 GB (I-362, prices from I-672). The
first 30 Solo subscribers pay a founding $39 for their first twelve
months (I-672, superseding I-497's $20 for three).
A plan sells no project count: a stopped project costs only the disk it
holds, the plan's disk counting what each volume holds and not its size
(I-585), and
one cap of 100 projects per account, running or stopped and the same on
every plan, bounds abuse (I-569); egress past the
allowance is $0.05 a GB as one line on the next invoice, and at four times
the allowance the machines stop for the period. Polar is the merchant of
record, so Polar handles tax. `PRICING.md` has the rules, the cost floor
and the reasoning.

Meters, sampled by hostd every 60 seconds and aggregated hourly by the API
into `usage_hours`, are the record of what ran: guest-hours by size class
(what `repose status` shows), disk allocated, egress bytes (what the
overage line and the hard stop read). Nothing is priced per hour. Each
sample's thin volume figure, for a stopped guest as for a running one, is
also kept on the project as `disk_held_bytes`, which the disk gate reads
(I-585).

A failed payment refuses new starts from day 0, stops the running machines
on day 3, and destroys nothing for 30 days.

## 15. Observability and anti-abuse

- Host: node_exporter, hostd's own metrics (`repose_host_*`), Cloud
  Hypervisor per-guest stats, LVM pool usage, nftables byte counters per
  guest, Fluent Bit shipping journald and each guest's console log to the
  existing Loki. Prometheus is added to the personal Grafana server and
  scrapes hosts over WireGuard.
- Guest process samples: `guestd` reports every 60 seconds the list of
  process names with CPU seconds, RSS, and per-process network bytes where
  cgroups expose them. No arguments, no environment, no file paths, no
  terminal contents. This boundary is written in the privacy policy in the
  same words.
- Signals recorded from day one because later policies need them: SSH
  sessions open, tmux clients attached, agent process present and its window
  state, CPU busy fraction, network bytes, Docker containers running. These
  decide the idle policy and the tier shapes later, and they are what
  anti-abuse looks at (a process named `xmrig`, sustained 100 percent CPU
  with no session for days, egress in the terabytes).
- Control plane: structured JSON logs, OpenTelemetry traces exported to
  nothing yet (an OTLP endpoint env var, unset), Prometheus metrics.
- Abuse response on an account is manual in the first release:
  `repose-admin suspend <user>` stops guests and freezes billing. Rate
  limits: 200 Mbit/s egress shaping, 100 projects per account, running or
  stopped (I-569). Three things are automatic and never touch the account
  (DECISIONS I-238..I-240): a guest cannot connect out to tcp 25 or the
  mining pools' default ports, and its new outbound flows are limited to
  200 a second (dropped past it, counted, alerted); a guest whose process
  sample names a known miner is stopped with a snapshot, and the third
  such stop in 24 hours holds the project until `repose-admin abuse
  clear`; six hours at full CPU with no session, tmux client or agent
  is an alert.

## 16. Provider portability

Only these things are Azure-specific: the OpenTofu host module, the managed
disk, Blob as snapshot target, Key Vault as the key wrapper, and the Coolify
VM's cloud-init. Hosts dial out for everything, so a Hetzner AX162-2 (about
a third of the cost per guest since Hetzner's 15 June 2026 repricing,
I-642) becomes a second OpenTofu module plus a snapshot-target abstraction (Blob or S3-compatible). The control plane moves
by restoring one Postgres dump into a Coolify elsewhere and re-pointing DNS.

## 17. Repository layout

```
repose/
  go.mod                     module github.com/heracraft/repose
  cmd/api  cmd/hostd  cmd/guestd  cmd/gateway  cmd/repose  cmd/repose-admin
  cmd/repose-hook            (plus fakeapi, fake-logto, hostdev for tests)
  internal/                  shared Go: proto, db, ca, secrets, meter, ...
  proto/                     hostd.proto, guestd vsock messages
  nix/
    flake.nix                one flake: hosts, edge, guest base, overlay, dev shell
    hosts/                   NixOS host config, nixos-anywhere disko layout
    edge/                    NixOS edge config
    guest/base/              platform guest module (tools.nix, tool-list.nix)
    guest/microvm.nix        microvm.nix wiring, runner package function
    overlay/agents/          claude-code, opencode, codex, gemini-cli, pi
  infra/                     OpenTofu: azure/, dns/, bootstrap/, policy/
  apps/web/                  SvelteKit dashboard (existing)
  packages/                  TS packages: ui, eslint-config, typescript-config
  docs/
```

Turborepo keeps running only the TypeScript side. The old
`packages/core/flake.nix` is gone; its tools are
`nix/guest/base/tool-list.nix`, shared with the dev shell.

## 18. Out of scope for the first release

Teams and shared projects. Preview URLs. Idle auto-*stop* -- an idle
machine rests instead, keeping every process (DECISIONS I-818), and
nothing stops one for being idle. Per-project LUKS.
Central build farm. Automatic host provisioning. GPU guests. `repose mcp
forward` (`repose browser bridge` shipped, I-296). Telegram and Discord delivery. Any
provider other than Azure hosts. Each has a section in `DECISIONS.md` saying
when it becomes in scope.

## 19. Known risks

- Nested virtualization on Azure is officially unsupported by Microsoft even
  though Microsoft ships it in AKS. The benchmark gate (deferred, I-12)
  exists for this.
- Cloud Hypervisor's virtio-fs snapshot/restore matured only in v52. Stops,
  starts and backups do not use it: we stop and start guests and snapshot
  the volume. The one use is the guest park across a host restart
  (DECISIONS I-652, I-653, off until turned on per host): an encrypted
  memory image per guest, restored at hostd's next start and removed, with
  a cold start whenever the restore cannot happen.
- microvm.nix's shared-store model means a guest cannot outlive a host
  garbage-collecting its closure. hostd registers every running and stopped
  guest's system closure as a GC root and unregisters on destroy.
- A user fragment that pulls a huge closure (CUDA, a browser build) fills the
  host store. Store usage is metered per closure and a per-project closure cap
  (20 GB) errors at build time with the offending paths listed.
- Coolify's own upgrade path (v5, PHP refactor, no date) may change deploy
  semantics; the control plane containers depend on nothing Coolify-specific.
