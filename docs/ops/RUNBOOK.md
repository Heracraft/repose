# Runbook

Two ways in. **By symptom**, from the table below — that is what a person
or an agent actually holds when something is wrong. **By alert name**, each
of which is a section with the same name. Commands assume an operator
certificate (`repose-admin operator-cert`) and, on the operator machine,
either the edge WireGuard up or the per-host ssh blocks below.

## Start here: symptom to section

An alert name is not a symptom, and most of this file is named after
alerts. 58 of its sections are, and the rest are reachable only by
someone who already knows the title — which is how, on 2026-11-10, a host
whose tunnel had gone one way was diagnosed for 42 minutes without
anyone reaching "HostWgDown", the section written for it (I-1072,
`../incidents/2026-11-10-host-02-tunnel-one-way.md`).

Find the row for what you have, go to that section, do its first step.
Where a row names two sections, the first is the common cause.

| What you have | Go to |
|---|---|
| **Access** | |
| `repose ssh`, `run`, `attach` or `open` fails for everyone, every project | "GatewayDown", then "GatewayCachesStale", then "Control plane cannot reach the edge network" |
| …fails for every project on **one** host, other hosts fine | "HostWgDown" |
| …fails for one project only | "Gateway relay failures" — its table maps the exact refusal the CLI printed to a cause |
| The CLI printed a refusal and you want to know what it means | "Gateway relay failures" |
| `kex_exchange_identification` or `read: Connection reset by peer` | "Gateway relay failures", the ban row |
| `Certificate invalid: name is not a listed principal`, or `Host key verification failed`, for everyone | "Move the gateway to another name" — the host certificate does not name the host they dialled |
| `<slug> did not answer ssh in N s` after a `run` | "GuestWakeFailed" if the machine was resting, else "CLI: SSH timeout after running" |
| `ssh host-0X` times out while the api still shows the host `ready` | "HostWgDown" — the tunnel, not the host |
| A host answers on no path at all | "HostUnreachable" |
| The machine is reachable and `sudo` or a command inside it hangs | "Guest unresponsive", then "GuestdLost" |
| **A machine** | |
| Never became ready after a start | "Guest not ready" |
| No tmux session, or the agent windows are gone | "No session on a machine (tmux or herdr)" |
| Browser tools refuse every connection | "Browser tools on a machine refuse every connection" |
| A browser stopped that somebody wanted | "A browser on a machine keeps stopping, or one a tenant started is gone" |
| The dashboard's Browser tab will not connect | "A browser view will not connect", then "Desktop not starting" |
| A tool that is on the laptop is missing in the machine | "CLI: a laptop tool is missing in the guest" |
| Claude asks to log in again in every project | "Claude asks for a login in every project" |
| Slow to start | "BootSlow", or "GuestWakeSlow" if it was resting |
| Guests on a host did not come back after it rebooted | "Host rebooted", then "ResumeStalled" and "ResumeNotStarted" |
| **Nothing to look at** | |
| No logs from a host in Loki | "FluentBitLogShipperDown", then "FluentBitStuck" |
| One host's dashboard panels are blank | "HostScrapeDown" |
| Every Prometheus target is down at once | "MonitoringPathDown", then "Every Prometheus target is down and WireGuard looks fine" |
| Grafana holds no alert rules, or they are not the repository's | "Observability" under "First-time setup" (`ops/grafana/verify.py` answers it) |
| **Capacity and builds** | |
| A project will not start, the refusal naming capacity | "api: no capacity right now", then "ScheduleRefused" |
| A stop, snapshot or destroy is taking minutes | "Snapshot, stop or destroy slow" |
| A build never finishes | "BuildQueueStuck", then "Build stuck (no BuildLog line for 10 minutes)" |
| **A host** | |
| Kernel `Oops`, `BUG:` or a taint | "KernelOops" — read its first two steps before searching anything |
| Memory or CPU pressure | "HostMemory80", "HostCPUSaturated" |
| Commands in machines stall at random while the host is mostly idle | "Guests throttled on a quiet host" |
| The thin pool is full, inactive or unmonitored | "PoolUnavailable", then "PoolFull" |
| The Nix store is filling | "StoreFull" |
| It will not boot | "Host does not boot" (needs the console password: "Console access (host and edge)") |
| A VM reaches nothing while Azure says it is running and healthy | "Host or control VM dead on the network" |
| **People and money** | |
| A user cannot log in | "CLI: user cannot log in", then "api: login service unavailable" |
| A user says their account is suspended | the section titled `api: user reports "account suspended"` |
| A customer disputes a charge | "Customer disputes a charge" |
| **A release** | |
| `install.sh` downloads `repose_appliance-…` or any name without a `v`, or `repose version update` refuses the latest release | "Only a CLI release is latest" in `RELEASE.md` — `gh release edit <newest v0.1.N> --latest` |
| **Infrastructure** | |
| An apply hangs on the state lock | "OpenTofu state lock stuck" |
| An apply wants to replace a disk or an IP | "An apply wants to replace a host data disk or a static IP" |

Two sections are worth reading before you need them, because both are
about a check that looks conclusive and is not: "Every Prometheus target
is down and WireGuard looks fine", and "GuestdLost" step 1.

## First-time setup

### Operator machine

woker-1 is the operator box (DECISIONS I-651): it runs on its own VM, not
on a repose host, so it still works when host-01 is down ("Operating while
host-01 is down"). A laptop with the dev shell can do the same.

```bash
nix develop                                  # go, tofu, az, wg, promtool, grafana-cli
az login
ops/dev/operator-cert.sh <control>           # 8h Host-CA cert next to ~/.ssh/id_ed25519
```

woker-1 has no WireGuard interface and no route to 10.255.0.0/16, so it
reaches a host through the edge's sshd. This block in `~/.ssh/config` is
what makes `ssh host-01` and `ssh-ng://host-01` ("Switch a host to main")
work there:

```
Host host-01
  HostName 10.255.0.2
  User root
  ProxyJump root@<edge ip>:2222

Host host-02
  HostName 10.255.0.4
  User root
  ProxyJump root@<edge ip>:2222
```

**No `HostKeyAlias`** (DECISIONS I-916). This block used to pin one to
the host's VNet address, on the reasoning that the key is first recorded
there during the install. A VNet address is the wrong thing to pin an
identity to: the record under it is written once at bootstrap and nothing
rewrites it, so a host whose `/etc/ssh` keys are regenerated after that
keeps answering with keys the alias does not know, for ever. host-01 did,
and the alias named a key pair that was not its. The WireGuard address in
`HostName` is the stable one -- it is the address the host is reached at
for the rest of its life, and the record under it is written by the
connection that uses it.

If you meet `REMOTE HOST IDENTIFICATION HAS CHANGED` on a host, **do not
clear the entry**. That warning is what a man-in-the-middle looks like,
and clearing it on a hunch is how an operator trains themselves past the
one alarm that matters. Check which record is wrong first:

```
ssh -o HostKeyAlias=10.255.0.2 host-01 'for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf $f; done'
ssh-keygen -F 10.255.0.2 -f ~/.ssh/known_hosts     # what is recorded there
```

Overriding the alias to the `HostName` verifies against a record already
in `known_hosts` and grants no new trust. If the two fingerprints agree,
the stale record is the alias's and this block is what to fix. If they do
not, stop and treat it as an incident.

host-02 is 10.255.0.4, not .3: `hostmgr.allocate` steps over the address
the monitoring server holds (I-782). Its VNet address, which is what its
host key is known under, is in `make -C infra output ENV=prod` (`hosts`)
and in `repose-admin hosts list`.

Check it before any host window: `ssh host-01 true` and `nix store info
--store ssh-ng://host-01` (it prints `Trusted: 1`). For a WireGuard
address from woker-1, ask the edge: `ssh -p 2222 root@<edge ip> ping -c3
10.255.0.<host>`.

Postgres publishes no port: it is on the control VM's `coolify` Docker
network only (`ops/coolify/postgres/docker-compose.yml`). `repose-admin`
therefore runs inside the api container, which has `DATABASE_URL`:
`ssh root@<control> docker exec <api container> repose-admin ...`, and
`psql` is `docker exec -it <postgres container> psql -U repose`. The
operator reaches the control VM and the edge's sshd on 2222 either from an
address in `operator_cidrs`, or as a WireGuard peer of the edge, which the
edge's input chain admits on 2222; hosts are then `ssh -J
root@<edge>:2222 root@10.255.0.x` with the certificate. kanali, the
owner's coordinator guest, is the second kind (DECISIONS I-359): `sudo
wg-quick up ~/.kanali/wg-repose.conf`, then `ssh repose-edge`,
`repose-control`, `host-01`. A guest's tunnel must carry only packets from
its own peer address (I-360): the gateway reaches every guest from the
edge's 10.255.0.1, and a main-table route to that address sends the
guest's replies into the tunnel, where the edge drops them.

### Control plane (control VM, a server of the owner's Coolify)

The full click path, with the reasons, is `coolify.md`. The short form:

1. `make -C infra apply ENV=prod` with `coolify_count = 1` in `prod.tfvars`
   and the owner's Coolify address in `coolify_manager_cidrs`
   (`prod.local.tfvars`). The apply does not return until the VM is what
   Coolify's validation expects: root login by the instance's key, and
   Docker with the compose plugin.
2. `ssh root@<control ip> tailscale up` once (I-86), then in the owner's
   Coolify: Servers, Add. Address the VM's tailnet IP, user `root`, port
   22, the private key whose public half is `coolify_public_key`. Validate
   & configure; Coolify starts its proxy on 80 and 443. Nothing of Coolify
   runs on the VM itself (I-83), so there is no admin account, no port 8000
   and no `.env` to copy off it.
3. Logto is the owner's `accounts.herakraft.co` (I-84). There: API resource
   `https://api.repose.herakraft.co` (an audience, which did not move with
   the api, I-1156), applications `repose-cli` (Native,
   device flow on) and `repose-web` (SPA), and the M2M application
   `repose-api` (Management API role) for `LOGTO_M2M_CLIENT_ID/SECRET`.
4. Add Postgres as a Service (Docker Compose Empty, paste
   `ops/coolify/postgres/docker-compose.yml`, I-87), then `api`,
   `api-grpc` and `web` as Dockerfile applications, each with its
   `ops/coolify/*.env.example` pasted in ("Connect to predefined
   network" stays **off** for the Service: the compose file joins the
   `coolify` network itself, I-89; the apps are on it already). Domains,
   port mappings and the health-check settings: `ops/coolify/README.md`.
   Secrets go in each resource's Environment tab, nowhere else. **No
   pre-deploy command on any of them**: the api applies its own
   migrations and creates the CA at start, and a pre-deploy command
   would not run on the first deploy anyway (I-90). Backups are set up
   on the Postgres service's Backups tab and are the owner's own
   (I-112).
5. The applications deploy themselves: Coolify redeploys on every push
   to `main` (`coolify.md` fact 16). `repose-admin ca init` is not a
   step either: the api does it at first start (I-90), and the command
   remains for an operator.
6. Add the control VM as a WireGuard peer of the edge (`ops/wg/coolify.conf`).

### Edge

`make -C infra apply ENV=prod`; nixos-anywhere installs `.#edge` (its
production values are `nix/edge/edge-01.nix`). Every unit is conditioned on
its files under `/var/lib/repose/edge/` (0640 `root:repose-edge`), placed
once, in this order (DECISIONS I-92):

1. `wg.key`: `wg genkey | tee wg.key | wg pubkey > wg.pub` on the edge;
   the private key never leaves it. `systemctl start wireguard-wg0`.
2. `repose-admin edge init --endpoint <edge ip>:51820 --pubkey "$(cat
   wg.pub)"` in the api container (`docker exec` on the control VM):
   records the hub, so hosts registering from now on receive it.
3. `api-ca.pem`: `repose-admin ca show` (the x509 host CA certificate; the
   two SSH CA lines it prints as comments are informational).
4. `gateway.key` and `gateway.crt`, the mTLS client for `/internal`. The
   key is made on the edge and never leaves it: `openssl ecparam -name
   prime256v1 -genkey -noout -out gateway.key && openssl req -new -key
   gateway.key -subj /CN=gateway -out gateway.csr`, then `repose-admin ca
   sign-client --name gateway --csr /dev/stdin < gateway.csr >
   gateway.crt` (the CSR is public; pipe it through `docker exec -i`).
   The name must be `gateway`: `/internal` admits no other CN (I-431).
5. `ssh_host_ed25519_key` (`ssh-keygen -t ed25519 -N ''`) and its
   certificate `ssh_host_ed25519_key-cert.pub` from `repose-admin ca
   sign-host --principal ssh.repose.run,<edge ip> --pubkey
   ssh_host_ed25519_key.pub`, so clients verify the gateway through the
   `@cert-authority` line the CLI writes.
6. `tls/edge-internal.key`, `.crt`: the same CSR dance with
   `repose-admin ca sign-server --name 10.255.0.1 --csr /dev/stdin` for
   the hook-ingest listener. `tls/wildcard.*` (the preview
   stub) waits on a DNS-validated wildcard certificate; without it the
   gateway logs `listener disabled` for `preview` and serves everything
   else.

Then `systemctl restart gateway wgsync` (the gateway's `Requires=`
starts `gateway-ssh.socket`, whose condition is now met) and verify `ssh -p 22
probe.nobody@ssh.repose.run` returns `certificate required`, and
`wg show` on the edge lists the control plane's peer with a recent
handshake (`infra/README.md`, "Wiring the control plane to the edge").

### First host

See `../workstreams/11-infra-opentofu.md` §5 "Adding a host". Then
`repose-admin hosts list` shows `ready`, and `repose-admin hosts smoke
<host>` creates, starts, snapshots and destroys a throwaway guest.

### The Mac install line (DECISIONS I-1380, I-1684)

The Mac's bundle is published by an `appliance-<version>` tag
(`docs/ops/RELEASE.md`). Design 1's appliance image is no longer built
or published (I-1776); its releases stay up for the CLIs that pin them.
Record the install line once, if it is not recorded:
`repose-admin hosts install-command 'repose host add --join %s'`. The hub
settings `repose-admin edge init` recorded are what let `POST /hosts`
mint the machine's place on the hub; without them the bundle is the token
alone and a Mac cannot register.

### Observability

On the personal server, from this repository's `ops/` (its README has the
copy-paste version):

- `ops/prometheus/prometheus.yml` is the scrape config; hosts are listed in
  `ops/prometheus/targets/hosts.yml`, which Prometheus re-reads every minute,
  so adding a host needs no restart. Run Prometheus with
  `--storage.tsdb.retention.time=90d`.
- `ops/alerts.yaml` is not loaded by Prometheus, which has no `rule_files:`
  and no `alerting:` block and needs neither. Grafana evaluates the rules, by
  querying Prometheus, and notifies through its own contact point.
  `ops/grafana/alerts-gen.py` generates them from `ops/alerts.yaml` into
  `ops/grafana/provisioning/alerting/`, and `ops/grafana/push.py` puts them
  into Grafana over its HTTP API; nothing is mounted. There is no
  Alertmanager, no SMTP password of repose's and no heartbeat (DECISIONS
  I-648, I-848, I-942, I-944; `ops/README.md` step 3).
- `ops/dashboards/*.json` go in the same way, by the same command. The eight
  dashboards appear in a `repose` folder and the alert rules under
  Alerting, in a `repose alerts` folder of their own. No datasource is
  created: the push finds that Grafana's own by type and rewrites the uids in
  the rules and panels to it, so they query the address Grafana already
  knows.
- `ops/grafana/verify.py` says whether that Grafana still holds what the
  repository says it should. Nothing reconciles at boot, so a Grafana whose
  database was replaced has no alert rules and says nothing about it.
- `ops/loki/retention.yaml` sets 90 days for component logs and 30 for guest
  console logs, and needs the compactor enabled to do anything.
- The server joins the edge's WireGuard as one more peer:
  `ops/prometheus/wireguard-peer.conf`. Nothing is scraped over the internet.
- Locally, `docker compose -f ops/dev/docker-compose.yml up -d` is the same
  Grafana with the same dashboards and no data.

## Common operations

| Task | Command |
|---|---|
| List hosts with capacity | `repose-admin hosts list` |
| Add a host | `repose-admin hosts add --name host-NN` (prints a join token), then `make -C infra apply ENV=prod` (`infra/README.md` "Adding a host") |
| Add a host for a user who owns it | `repose-admin hosts add --name <name> --owner <handle>` (I-1366); the user's own way is the dashboard's Hosts page or `repose host add` |
| Record the install line a user pastes | `repose-admin hosts install-command '<line with %s where the token goes>'`; no line recorded means `POST /hosts` answers an empty `install.command` and the user is shown the token and the docs page |
| Update Cloud Hypervisor on a host with frozen machines | A switch that changes the `cloud-hypervisor` version drops every frozen machine's memory on that host: its next wake refuses the save (`hypervisor version changed since the park`) and stops it with `its saved memory could not be read back; it starts fresh` (I-1818). Before such a switch, list them (`lvs vg-guests \| grep frz-rst-`) and wake each (`hostd wake <guest-id>`), or accept the loss and say so to their owners |
| Key Vault answers 403 to a thaw | `the save's key was not unwrapped; the save is kept` in hostd's log, and the user reads `its saved memory waits for its server's key`: the host's identity lost its `unwrapKey` permission on the park's key. Put the access policy or role back; the next wake thaws. Only a 404 or a disabled key version loses saves (I-1818) |
| Drain a host (no new placements) | `repose-admin hosts drain host-NN` |
| Retire a host (after all projects moved) | `repose-admin hosts retire host-NN`; refused while it holds any project, stopped ones included ("Retiring a host once its projects are moved") |
| Move a project to another host | `repose-admin projects move <id> --to host-NN` (stop, snapshot, restore, start) |
| Suspend a user | `repose-admin users suspend <handle> --reason "..."` (stops guests, freezes billing, audit row) |
| Unsuspend | `repose-admin users unsuspend <handle>` |
| Raise one account's project cap | `repose-admin users limits <handle> --projects N` (N above 100, the cap every account has, running or stopped; DECISIONS I-569) |
| See the api's automatic abuse stops | `repose-admin abuse list [--all]` (project, owner, process name, hold) |
| Lift a project's abuse hold | `repose-admin abuse clear <id or slug.handle>` (clears its stops and strikes, audited as `abuse_clear`) |
| Run a command in a guest (audited) | `repose-admin exec <project-id> -- <argv>` |
| Force a snapshot | `repose-admin projects snapshot <id>` |
| Restore a snapshot | `repose-admin projects restore <id> --snapshot <sid> [--to host-NN]` |
| Revoke all certs for a user | `repose-admin certs revoke --user <handle>` |
| Rotate a host's mTLS cert | `repose-admin hosts rotate-cert host-NN` (the old certificate works until the new one connects; refused for a `lost` or `retired` host, I-432) |
| Rotate the Key Vault wrapping key | `az keyvault key rotate` then `repose-admin secrets rewrap`. Never disable or delete an old version of the park's key (`repose-frz-*`) while any host has a `frz-rst-` volume (`lvs vg-guests \| grep frz-rst-`): each frozen machine's save is wrapped by the version current when it froze, and a version Key Vault refuses stops that machine at its next wake with `its saved memory could not be read back` (I-1818) |
| Know when the name-only secret read path can go (I-433 step 3) | `secrets_name_only_none` in the api log of a release with I-474 (both apps, after a deploy); until it appears, `secrets_reseal` and `secrets_reseal_fail` show each pass; `secrets_reseal_incomplete` names how many rows Key Vault would not unwrap, which have to be repaired or deleted first (I-474) |
| Query audit log | `repose-admin audit --user <handle> --since 24h` |
| See the seats and the waitlist | `repose-admin seats` (total, held, free, waiting, source, and for a derived total the memory and core ceilings), `repose-admin waitlist list` (position, handle, joined, invited, hold, converted, expired, by) |
| Invite someone ahead of the queue | `repose-admin waitlist admit <handle>`, or `repose-admin waitlist admit --next N` for the next N; a 72-hour seat hold and one email each, audited `waitlist_admit` (I-269, I-290) |
| Clear the rows a page view made | `repose-admin waitlist stale` lists the rows still waiting that joined before v0.1.44, when `GET /billing` stopped joining the list, with each account's billing status and whether it ever subscribed; `repose-admin waitlist stale --lapse` lapses exactly those rows, with no email, audited `waitlist_lapse`. A row lapsed by mistake comes back with one click on `/billing`, at the back of the list. `--before <RFC3339>` moves the cut (I-1092) |
| Publish a base version | `repose-admin base publish --rev <full 40-hex sha on main> --changelog "..." [--security]`; a short, unknown or off-main sha is refused (I-173); `--unverified-rev` skips only the GitHub check, for when GitHub is down |
| Smoke-test a host | `repose-admin hosts smoke host-NN` (create, snapshot, stop, start, destroy a throwaway guest) |
| Initialise the CAs (once) | `repose-admin ca init`; then `repose-admin ca sign-client --name gateway --out <dir>` for the edge |
| Record the edge WireGuard hub | `repose-admin edge init --endpoint <ip>:51820 --pubkey <wg pub> [--out <dir>]` |
| Re-run the hourly rollup | `repose-admin billing rollup --hour 2026-09-17T14` |
| Database migration | `repose-admin db migrate` / `repose-admin db rollback --to NNNN` |

## HostMemory80

Reserved memory on a host is above 80 percent.

1. `repose-admin hosts list` for the host and its free memory, then
   `repose-admin projects list --host <name>` for the guests — the
   `GUESTS` column counts only what `host_reservations` holds, which
   excludes stopped projects, so it cannot answer how many are
   `stopped` (stopped guests hold no memory reservation; if the number is
   wrong, the api's reservation accounting drifted, see "Reservation
   drift").
2. Add a host (workstream 11 §5). Until it is `ready`, the scheduler still
   places on the full host; drain it if placements must stop now.
3. Checkouts are already being held once every seat of the fleet is taken
   ("Waitlist growing"); memory at 80 percent on one host says nothing
   about seats, which count the whole fleet and on an `ls`-line host are
   as likely to be bound by its cores as by its memory.

## Guests throttled on a quiet host

Every command in a machine, `cat` included, now and then waits tens of
milliseconds, on a host whose CPU is mostly idle. On a burst host
(`--burst` in hostd's ExecStart) this was I-1126's cap: a guest held at
its base froze for the rest of each 100 ms period once its vCPUs spent
the quota together. Since I-1798 a guest allowed to burst has no cap and
a busy host is shared by class weight (`docs/research/cpu-share-2026-11-30.md`).

1. On the host, for the guest's unit: `cat
   /sys/fs/cgroup/guests.slice/guest@<id>.service/cpu.max` and
   `grep nr_throttled .../cpu.stat` twice, 10 s apart. `max 100000` with
   `nr_throttled` not moving is not the limiter: look at the nested
   virtualisation and virtiofs costs in the research note instead.
2. A number instead of `max` is right for a guest whose account is past
   its period's burst allowance (the api's hourly job sent SetBurst
   allowed=false; hostd keeps it in bbolt and reports `burst_denied` in
   Hello) and for a resting guest; `cpu.max.burst` then equals the quota, so the
   guest does not freeze on a spike. On any other guest, hostd's loop is
   not running: `journalctl -u hostd | grep 'burst caps set'` shows its
   start, and `systemctl restart hostd` restarts it with the guests left
   running. The loop also undoes a daemon reload within a second.
3. To go back to I-1126's controller, switch the host to its previous
   generation ("Switch a host to main", with the earlier closure); that
   hostd puts every guest at its base at its start.

## HostCPUSaturated

A host is running more than one busy guest vCPU per physical core for 15
minutes. Nothing is down and no throughput figure moves; what has
collapsed is scheduling latency, so typing is laggy in every guest on the
host, including guests doing nothing, and sessions take seconds to open
(DECISIONS I-738, docs/proposals/2026-10-14-host-cpu-capacity.md). The
api already refuses to place a new project on a host committed past 1.5
guest vCPUs per core (I-734), so the host stops taking new projects by
itself; it does not shed the load already there.

Why one per core: measured on host-01, a `D16s_v7` whose 16 Azure vCPUs
are 8 physical cores, on 2026-10-14, into a `small` guest with nothing
running inside it. At 0.5 busy guest vCPUs per core a keystroke echoed in
2.7 ms p50 and 4.3 ms p90 and an ssh session opened in 0.2 s; at 1.8 per
core the same keystroke took 17.0 ms p50 and 44.5 ms p90, the session took
2.0 s, and a new guest's first boot failed twice. Steal inside the guests
was 1.2-3.7 percent throughout, so this is queueing, not shortage.

That measurement was taken when a class was 2 GB of memory per guest
vCPU, so its 20 committed vCPUs were three guests. Since I-784 the same
three guests commit 10, and **nobody has run the latency probe against a
host filled with 2-vCPU guests**: if the boundary tracks guest count
rather than guest vCPUs, this rule fires later than it should on such a
host. The probe is §1 and §9 of
`docs/proposals/2026-10-14-host-cpu-capacity.md`; running it is owed
(I-784). Until it is run, treat a warn on a host full of post-I-784
guests as the real thing and read the keystroke latency yourself before
deciding otherwise.

1. How far over, and whose: Grafana "Host capacity" with `host_id` set to
   the host, "Guest CPU seconds by class" against
   `repose_host_cpu_cores`. `repose-admin projects list --host host-NN`
   names the projects and classes placed there.
2. Two things that look like fixes are not, both measured. Do not renice
   inside a guest: an interleaved A/B of four CPU hogs at nice 0 against
   nice 19 produced no reproducible difference over two rounds. And cgroup
   throttling is not the constraint, so raising `CPUQuota` changes
   nothing: `nr_throttled` was 298 of 3,082,823 periods (0.01 percent) on
   the busiest guest.
3. Add a host, or move to a larger SKU (workstream 11 §5; the shapes are
   in the proposal's §3). The `tofu apply` is the owner's. **A resize
   leaves the api holding the old shape**: `sku` and `mem_bytes` are
   written at registration and never refreshed, and `mem_bytes` is the
   numerator of the seat ceiling and of placement, so the fleet keeps
   selling the old host's seats and `hosts list` keeps reporting the old
   memory. `hosts add --name <name> --reissue` and a re-register are what
   update them (I-1076). On a host that is already registered,
   `repose-register` is skipped while `host.json` exists, so the
   re-register is: write the token to `/run/repose/join-token` (0600),
   copy `host.json`, `cert.pem` and `key.pem` out of
   `/var/lib/repose/hostd`, then in one detached unit (the session can
   drop when `repose-host-net` restarts) `systemctl stop hostd`, move
   `host.json` aside, `systemctl start repose-register`, `systemctl start
   hostd`. A `systemd-run` unit needs
   `-p Environment=PATH=/run/current-system/sw/bin`, or `mv` is not
   found and hostd comes back on the old certificate. The host keeps its
   id, guest range and WireGuard address. A drain survives it: after
   `hosts undrain` also run `hostd undrain` on the host (2026-11-27,
   ENG-262). New projects go
   to the new host, but a project is pinned to its host for life, so this
   one only cools as its own guests stop. `repose-admin hosts drain
   host-NN` stops placements on it immediately if the apply has to wait.
4. If one project is the whole load and it is sustained for hours with
   nobody attached, `BusyUnattended` is the entry to act on, not this one.

## Waitlist growing

`repose_api_waitlist_waiting` above zero, or `repose-admin waitlist list`
shows people waiting (DECISIONS I-269, I-290). A checkout needs the plan's
seats free; a seat is 8 GB running at once, the fleet has as many as its
`ready`, undrained hosts deliver -- per host the smaller of its usable
8 GB blocks and what its physical cores can serve (I-739) -- or
`SEATS_TOTAL`, and live subscriptions and unexpired invitations hold them.
`repose-admin seats` prints total, held, free, waiting, where the total
came from and, when it came from the hosts, both ceilings: which of the
two is the smaller is whether the next host should bring memory or cores.

1. Add a host (workstream 11 §5), or raise `SEATS_TOTAL` on both api apps
   and redeploy if the number was the limit rather than the hosts. Nothing
   else: once a seat is free, the api's minute tick invites the oldest
   waiting user, holds the seat 72 hours for them and emails them to
   choose a plan; `waitlist_invite` in the api log (grpc app) carries the
   count. A hold that runs out lapses the user off the list and the seat
   goes to the next one; a lapsed user is not invited again until they
   ask (I-1033).
2. To see the queue: `repose-admin waitlist list` (position, handle,
   joined, invited, hold, converted, expired invites, by). A lapsed
   user's position reads `lapsed`; `admit <handle>` invites them anyway. `GET
   /public/seats` is the same count the landing page shows.
3. To let one person in now (a tester, someone who wrote in):
   `repose-admin waitlist admit <handle>` (or `admit --next N`). They get
   the invitation email and a 72-hour hold like an automatic invitation,
   which holds a seat even when none is free; the next automatic
   invitation waits for it.
4. There is no off switch. A launch with hosts to spare sets `SEATS_TOTAL`
   high enough that nobody is refused; `0` derives the count from the
   hosts, and a value above the derivation sells seats the hosts cannot
   serve. With no ready host at all the count is zero and every checkout
   waitlists: that is an outage, fix the hosts.

## Temporary machine not destroyed

A project made with `repose run --temp` is past its `expires_at` and
still there (DECISIONS I-347, I-350). The api's minute tick (grpc app,
under advisory lock 1007) destroys it; `temp_reap` in the api log carries
the counts, `temp_expire` names each project it enqueued, and
`temp_reap_fail` is a failed run.

1. `select id, slug, state, expires_at from projects where expires_at <
   now() and destroyed_at is null;` lists the overdue ones.
2. Waiting is normal for up to 24 hours past `expires_at` while the
   newest meter sample (under 10 minutes old) shows an ssh session, a tmux
   client or an agent working. From then it goes regardless.
3. A destroy that failed leaves the project in `error` with
   `destroy_failed`; the reaper tries again 10 minutes after each failure.
   Fix the host cause as in "Snapshot, stop or destroy slow" below.
4. Nothing enqueued at all and no `temp_reap_fail`: no replica holds lock
   1007 (`select * from pg_locks where locktype = 'advisory' and objid =
   1007;`), which means the grpc app is not running its loops.
5. The owner can always `repose rm NAME` or `repose keep NAME` it.

## HostUnreachable

No heartbeat for 90 seconds.

Two paths lead to a host, and each alert watches one. HostUnreachable is
the api's view: hostd's gRPC stream to the control VM over the VNet
(10.200.x), so it fires when the host cannot reach the api. HostdDown is
Prometheus's view: a scrape of `:9101` through the edge over WireGuard
(10.255.x), so it fires when nothing can reach the host. A host whose
network died after a live migration can fail both, or only one; on
2026-10-10 HostUnreachable never fired and no `host_unreachable` was
logged. The gauge is computed by api-grpc, so a dead api silences it
(ApiHostsAbsent). The alert names the host
(`repose_api_host_state{state="unreachable"}`, one series per host), and
while HostdDown fires *for that host* this one is held back; another
host's scrape failure does not hold it back (I-786).

1. From woker-1: `ssh -p 2222 root@<edge ip> ping -c3 10.255.0.<host>`
   (woker-1 has no WireGuard of its own), and
   `az vm get-instance-view -g repose-prod -n <host> --query
   "instanceView.statuses[].displayStatus"`. A platform repair shows there,
   in the Azure alert email, and under Resource health in the portal. If
   the VM is not running: "Operating while host-01 is down".
2. If the VM runs but neither path answers: step 1's ping goes over the
   host's WireGuard, so a dead tunnel fails it exactly as a dead network
   does. Separate the two before concluding, because hostd's heartbeat
   travels the VNet and not the tunnel. `repose-admin hosts list` showing
   this host with a current heartbeat means the host is alive and only
   the 10.255 path is dead: "HostWgDown". The VNet address answers too,
   from the edge: `ping -c3 <host private ip>` (`az vm list -d`). A dead
   network function kills both paths; a dead tunnel kills one. Both
   really dead: "Host network dead after a live migration" below.
3. If the VM is up and reachable: `ssh host-01` (the block in "Operator
   machine"), `systemctl status hostd`,
   `journalctl -u hostd -n 200`. A `stream_disconnect` loop with TLS errors
   means the host cert expired: `repose-admin hosts rotate-cert` from the
   api side writes a new one via the edge jump. `PermissionDenied` with
   "not the host's current one" in hostd's log means the host holds a
   certificate the api has superseded (I-432); the same command fixes it.
4. If the VM is gone: "Host loss" below.
5. Guests keep running through an api outage; the only thing lost is
   metering samples for the window, which the rollup marks as `gap` rather
   than zero.

## Host network dead after a live migration

The VM runs, Azure says it is healthy, and nothing reaches it: HostdDown
and usually HostUnreachable fire, ssh through the edge times out. On Azure
the fast path is the MANA virtual function (on host-01, `eth1`, the
`lower_eth1` of `eth0`); after a live migration it can stop passing
traffic while staying up (2026-10-10). Taking it down sends traffic over
the slower synthetic `eth0`. This needs a login on the serial console,
which needs the console password (I-654).

1. Serial console (portal: the VM, Help, Serial console; or `az
   serial-console connect -g repose-prod -n host-01` from Cloud Shell, which
   has the extension). Log in as root. **Check first that this host has a
   console password at all**: root is locked without
   `/var/lib/repose/root-console.hash`, the file is placed by hand, and a
   host provisioned without one cannot be logged into here
   ("Console access (host and edge)", I-654). host-02 had none on
   2026-11-10 and that was found only after everything else had been
   ruled out.
2. Is the VF stuck? Read its counters twice, 10 s apart:
   `cat /sys/class/net/eth1/statistics/{tx,rx}_packets`. TX rising with RX
   flat is the dead VF. With ethtool on the host (I-649), `ethtool -S eth0 |
   grep vf_` shows the same per path.
3. `ip link set dev eth1 down`. Within 30 s `ping -c3` of the control
   VM's private address (`make -C infra output ENV=prod`,
   `control_private_ip`) and the edge's `wg show` handshake for the host
   should come back.
   Leave eth1 down; Azure re-adds a VF or the next boot brings it back.
4. If nothing answers after a minute, the synthetic path is broken too:
   `az vm restart -g repose-prod -n host-01` from woker-1 ("Host
   rebooted" afterwards).
5. Record the times and the counters in the incident file.

If the VM is the edge or the control VM, or Azure's health reads
"Available" while nothing answers, read the next section instead: it is
the general case, and it says why those readings are not evidence.

## Host or control VM dead on the network

Any repose VM — a host, the edge, the control VM — reaches nothing and
nothing reaches it, while Azure says it is running. This is the general
case of "Host network dead after a live migration" above; that section is
the host-specific fast path, and this one is for the other two VMs and for
the part that is hardest to believe under pressure: **Azure's health
signals are not evidence here.** Measured on 2026-11-19, when all three
production VMs saw host-side maintenance within three hours
(`../proposals/2026-11-19-azure-host-events.md`):

- host-02's Resource Health event said `Live Migration Failed` with
  `currentHealthStatus: Available`, and `VmAvailabilityMetric` read 1.0 for
  every minute of the three hours it was dark.
- coolify-01 produced no Resource Health event at all.
- edge-01's event did fire the `repose-prod-vm-health` email, 59 minutes
  late and 54 minutes after the VM had recovered by itself.

So "Resource health: Available, no known platform problems" and "VM
running" are both consistent with a VM that has been unreachable for
hours. The two readings that *were* true all evening were the VM agent's
status (`Not Ready`, with a stale timestamp) and `az vm restart` fixing it
in seconds.

### Diagnosis, in the order that separates the cases fastest

Run these from woker-1, which has no WireGuard of its own and reaches
Azure's control plane directly (`nix develop ./nix#infra` for `az`).

1. **Power state and the agent, together.** The agent line is the one that
   tells you anything.
   ```
   az vm get-instance-view -g repose-prod -n <vm> \
     --query "{power:instanceView.statuses[].displayStatus,
               agent:instanceView.vmAgent.statuses[].[displayStatus,time]}"
   ```
   `VM running` with the agent `Ready` and a timestamp from the last few
   minutes: the VM and its NIC are fine, and this is a repose problem —
   "HostUnreachable" for a host, "GatewayDown" for the edge, "ApiDown" for
   the control plane. `VM running` with the agent **`Not Ready`**, or a
   timestamp from before the symptom started: the VM is alive inside and
   its path to the platform is gone. Continue. Not running at all:
   "Operating while host-01 is down".
2. **Is it alive inside?** The console screenshot answers it without a
   login, and the serial log says what the kernel did.
   ```
   az vm boot-diagnostics get-boot-log-uris -g repose-prod -n <vm> --expire 60
   ```
   Fetch both URLs it prints. A login prompt in the screenshot means the
   VM booted and is running; a panic or a stuck boot line means it is not,
   and that is "Host does not boot" or "Host rebooted".
3. **What Azure will admit to.** Current status, then the history. Read
   both; the current one lies more often.
   ```
   az rest --method get --url "https://management.azure.com/subscriptions/$(az account show --query id -o tsv)/resourceGroups/repose-prod/providers/Microsoft.Compute/virtualMachines/<vm>/providers/Microsoft.ResourceHealth/availabilityStatuses/current?api-version=2023-07-01-preview" \
     --query "properties.{avail:availabilityState,summary:summary,reason:reasonType,occured:occuredTime}"

   az monitor activity-log list -g repose-prod --offset 18h --max-events 400 \
     --query "[?category.value=='ResourceHealth'].{t:eventTimestamp,res:resourceId,prev:properties.previousHealthStatus,cur:properties.currentHealthStatus,cause:properties.cause,title:properties.title}"
   ```
   A `PlatformInitiated` row with a title such as `Live Migration Failed`
   or `Redeploying due to host failure` is Azure's own account of the
   fault, whatever `currentHealthStatus` says beside it. The same list
   with the `Administrative` category shows whether a human did this
   (`--query "[?category.value=='Administrative']"`); nothing there means
   nobody did.
4. **Which paths are really dead.** Two independent paths lead to a host
   and each proves a different thing ("HostUnreachable" explains why).
   - The api's view, which travels the VNet and not the tunnel:
     `repose-admin hosts list`, and a current heartbeat means the host is
     alive and only the mesh is broken ("HostWgDown").
   - The mesh, from the edge: `ssh -p 2222 root@<edge ip>`, then
     `wg show wg0` for the peer's handshake age and
     `nc -vz 10.255.0.<host> 9101` for hostd's metrics port. An old
     handshake with no traffic is the tunnel; a recent handshake with a
     refused port is hostd.
   - If the VM under investigation **is** the edge, neither of those
     works. Probe it from outside instead: `nc -vz <edge ip> 22` and
     `nc -vz <edge ip> 2222`. A banner on 22 and nothing on 2222 is the
     gateway serving users while operator ssh is down, which is a
     different fault.
5. **What the VM itself saw, once it is back.** The previous boot's kernel
   log names a platform pause by its fingerprint:
   ```
   journalctl -b -1 -k | grep -iE 'hv_utils|TimeSync|Clock change|hv_netvsc|nvme'
   ```
   `hv_utils: TimeSync IC version 4.0` followed by systemd-resolved's
   "Clock change detected" is the host-side pause; on 2026-11-19
   coolify-01 logged exactly that at 19:10, then waagent's
   `Error fetching the goal state: Wireserver` at 19:11:30, which is the
   wire server (`168.63.129.16`) going unreachable. On an Azure serial log
   read the **last** Linux version banner, not the first.

### Remedy, in this order

1. **The virtual function, if this is a host.** `ip link set dev eth1
   down` over the serial console, which needs the console password
   ("Console access (host and edge)"). Free, reversible, and it fixed
   host-01 on 2026-10-10: "Host network dead after a live migration" steps
   1 to 3 have the counters that prove it is the VF before you touch it.
2. **`az vm restart`.** It keeps the VM on its Azure host and power-cycles
   it. On 2026-11-19 it brought coolify-01 back within seconds.
   ```
   az vm restart -g repose-prod -n <vm>
   ```
   Before restarting a **host with the park on**, silence `HostUnreachable`
   and `HostdDown` for it in Grafana and read "Host rebooted" on what the
   park does and does not save; the restart waits out the park's deadline.
   A host that was network-dead can still park — the wrap key is cached —
   but the unpark on the way up needs Key Vault, so if the restart does
   not fix the network every image is discarded and every guest comes back
   cold ("Guest park").
3. **`az vm redeploy`** if the fault returns after a restart. It moves the
   VM to a different Azure host, so it is the answer to a bad host rather
   than a bad VM. It is slower, it can fail for capacity, and it discards
   the local temp disk — which costs repose nothing, because guest volumes
   live on the managed data disk (DESIGN §4).
   ```
   az vm redeploy -g repose-prod -n <vm>
   ```
4. **Afterwards.** A host: "Host rebooted" for the unit-by-unit check and
   the resumes. The edge: its WireGuard comes back with only the static
   peers, and wgsync re-adds the hosts from `GET /internal/hosts` within 30
   seconds — but only if the api is up, so check `wg show wg0` has a peer
   per host before believing the mesh. The control VM: "Coolify deploy
   failed" and "api cannot resolve repose-postgres" are the two ways it
   comes back half-started.
5. **Record it.** Times, the agent timestamps, the Resource Health rows
   and the counters go in an incident file in `../incidents/`. Three of
   these in one evening is a pattern about the zone, and only the files say
   so.

## HostdDown

Prometheus has not scraped hostd on a host for 3 minutes. This is the
page for a host: the host, its network, the edge's WireGuard or hostd is
down. While it fires, HostUnreachable and the warnings for *this* host are
held back; alerts about another host are not. "HostUnreachable" explains
the two paths.

1. Is it only this host? If every target is down too, MonitoringPathDown
   fires instead of this page; if GatewayDown fires beside it, it is the
   edge: "GatewayDown", then "Every Prometheus target is down and
   WireGuard looks fine".
2. Is the VM running? From woker-1, `az vm get-instance-view -g
   repose-prod -n <host> --query "instanceView.statuses[].displayStatus"`.
   Not running: "Operating while host-01 is down".
3. Running: `ssh -o ConnectTimeout=15 host-01` ("Operator machine"), which
   is `ssh -J root@<edge>:2222 root@10.255.0.<host>` — over the host's
   WireGuard, so a dead tunnel refuses it exactly as a dead host does. No
   answer: read the api's view first, it being the one path that does not
   use the tunnel. A current heartbeat in `repose-admin hosts list` means
   the host is alive and its tunnel is not: "HostWgDown". No heartbeat
   either: "Host network dead after a live migration".
4. Reachable: `systemctl status hostd`, `journalctl -u hostd -n 200`,
   `ss -tlnp | grep 9101`, then "HostScrapeDown" step 3.

## HostServiceDown

A unit a host needs (`hostd`, `repose-guest-pool`, `repose-cache-volume`,
`repose-npm-cache` or `docker-registry`) has not been active for 15
minutes.

1. On the host: `systemctl status <unit>` and `journalctl -u <unit> -b`.
2. `Condition... was not met` means it was skipped at boot, which is how
   `docker-registry` stayed down after the 2026-10-10 reboot: its mount
   was not there yet. If the mount is there now, `systemctl start <unit>`.
3. `repose-cache-volume` down takes both caches with it; guests fall back
   to the public registries, slower but working.
4. `hostd` or `repose-guest-pool` down means no guest starts: "Host
   rebooted".

## AlloyDown

The control VM's Alloy is not answering its scrape. The api's ~57 series
stop arriving. The api itself is unaffected and no tenant notices.

1. Coolify, project `repose`, the `alloy` service: is it running? `docker
   logs` on the control VM names a config error on the first line.
2. `ss -tlnp | grep 12345` on the control VM must show
   `10.255.255.1:12345`. If it shows `*:12345` the port is published on
   every interface, which is a regression to fix rather than leave.
3. Docker cannot publish on an address that does not exist yet, so after a
   VM reboot check that Docker started after `wg-quick@wg0`
   (`/etc/systemd/system/docker.service.d/10-repose-wg.conf`,
   `ops/coolify/README.md`).
4. What is blind while this holds: `ApiErrors`, the gate-refusal panel and
   `BillingWebhookErrors`. Those three are the only things that read the
   HTTP api's series. `ApiDown` still covers `api-grpc`.

## ApiMetricsAbsent

Alloy is up and no api series are arriving for 15 minutes.

1. Alloy's own view first: it is scraped as `job=alloy`, and its UI at
   `http://10.255.255.1:12345` over the tunnel lists its components and
   their targets. Zero targets on `prometheus.scrape "api"` is the common
   case and means the next step.
2. **The uuid.** `ops/alloy/config.alloy` keeps the api container by the
   application uuid inside its name. If the application was deleted and
   recreated, its uuid changed and the match now keeps nothing. Read the
   current one from Coolify (the application's URL, or the API's
   `/api/v1/applications`) and correct the regex. This is the expected
   cause and the reason this alert exists.
3. **The write path.** Prometheus answers remote-write only with
   `--web.enable-remote-write-receiver`; the edge allows 9090 to peers
   only since I-952. From the control VM:
   `curl -sS -o /dev/null -w '%{http_code}' -X POST --data-binary @/dev/null https://prometheus-bl4mosgk1kmakk8o.herakraft.co/api/v1/write`
   — 400 or 405 means the receiver is reachable (an empty body is not a
   valid write, which is the point: it proves the path without injecting
   anything), a 404 or a TLS failure means the hostname has changed. The
   WireGuard address 10.255.0.3:9090 is NOT the path and never answered:
   Prometheus is in a container that publishes no host port (I-1018). The
   reading that settles whether anything is actually arriving is Alloy's own
   queue, from the control VM:
   `curl -sS http://10.255.255.1:12345/metrics | grep -E 'queue_highest_sent_timestamp_seconds|samples_(failed|pending)'`
   — a sent timestamp of **0** means nothing has ever been delivered, and
   `samples_failed_total` stays 0 while that is true, because a connection
   timeout is retryable and only a non-retryable answer moves it. Zero
   failures and zero delivered are the same reading.
4. `ApiDown` is not this: a scrape that fails gives `up == 0`, and this is
   the series not arriving at all.

## ApiDown

Prometheus has not scraped `api` or `api-grpc` for 3 minutes.

1. On the control VM: `docker ps --format '{{.Names}} {{.Status}}' | grep
   -E 'api|grpc'`. A restart loop is in the app's log in Coolify.
2. `api-grpc` down: "api-grpc stopped and did not come back". Hosts lose
   their stream; guests keep running.
3. `api` down: users cannot log in or create. If both are up and only the
   scrape fails, it is the path: for `api`, the Traefik router's allow-list
   (`ops/coolify/README.md` "The api's metrics"); for `api-grpc`, the
   control VM's WireGuard peer.
4. Postgres down takes both: "api: Postgres down".

## GatewayDown

Prometheus has not scraped the gateway on the edge for 3 minutes. Users'
`ssh`, `run`, `attach` and `open` fail while the gateway is down.

1. `ssh -p 22 probe.nobody@ssh.repose.run` from woker-1:
   `certificate required` means the gateway serves and only the scrape
   path is broken ("Every Prometheus target is down and WireGuard looks
   fine").
2. No answer: `ssh -p 2222 root@<edge ip>`, `systemctl status gateway
   gateway-ssh.socket wireguard-wg0`.
3. Neither port answers: `az vm get-instance-view -g repose-prod -n
   edge-01`. A running edge with no network is the same dead-VF case as a
   host ("Host network dead after a live migration", device names from
   `ip -br link` on the edge); otherwise `az vm restart -g repose-prod -n
   edge-01`.

## MonitoringPathDown

Every scrape that goes through the edge (the gateway, every hostd, `api`
and `api-grpc`) has failed for 2 minutes. That is the edge VM, its network
function or the WireGuard tunnel between the edge and the monitoring
server, not four separate failures. Under Alertmanager this one page held
back GatewayDown, HostdDown, ApiDown and ApiHostsAbsent; Grafana has no
inhibitions, so those arrive alongside it (DECISIONS I-942).

**Or Grafana cannot query Prometheus at all.** This is the one rule with
`execErrState: Error` (DECISIONS I-944), so it is also what notifies when the
query itself fails -- a Prometheus that is down, or a datasource pointing
somewhere that answers nothing. It then arrives as a DatasourceError whose
message names the address. Every other rule is `execErrState: OK` and would
stay green and silent through exactly that failure, which is measured
Grafana behaviour, not a guess. Grafana itself has to be alive for this to
reach anyone; nothing covers that case since the heartbeat was dropped
("Watchdog"). `python3 ops/grafana/verify.py` asks Grafana to test the
datasource and says so directly.

1. Do users notice? `ssh -p 22 probe.nobody@ssh.repose.run` from
   woker-1. `certificate required`: the edge serves users and only the
   monitoring tunnel is broken ("Every Prometheus target is down and
   WireGuard looks fine"). No answer: users cannot reach their machines;
   continue.
2. `ssh -p 2222 root@<edge ip>` from woker-1. It answers: `wg show wg0`
   (is the monitoring peer's handshake recent?) and `systemctl status
   wireguard-wg0 gateway`.
3. Neither port answers: "GatewayDown" step 3 (the edge VM and its
   network function).
4. Hosts and the api are probably fine: HostUnreachable, which travels the
   VNet and not the edge, still pages if a host is lost.

## ApiHostsAbsent

`repose_api_hosts` or `repose_api_host_state` has had no series for 5
minutes, so the three alerts that read the api's own view of the hosts
table -- HostUnreachable, HostUnregistered and HostNotInTargets -- cannot
fire. ApiDown holds this back when api-grpc is down; on its own it means
api-grpc answers but no longer exports the gauges, or the scrape target
changed.

1. `curl -s http://10.255.255.1:9104/metrics | grep -c
   'repose_api_host'` from the monitoring server. Zero, or only the
   `repose_api_hosts` lines with no `repose_api_host_state`: the api-grpc
   build lost a family; look at the last deploy. Both are set by the host
   sweep, which runs every 15 seconds in api-grpc only, so an api process
   in `http` mode exports neither by design.
2. Until they are back, watch hosts with HostdDown and `repose-admin
   hosts list`.

## HostNotInTargets

The api has a host `ready` whose `host_id` no entry in the targets file
carries, so that host has no series and every alert scoped to the file is
silent on it, tenants on it included. The alert names the host. The usual
cause is a host added by an apply whose entry has not been copied to this
server: the apply writes nothing here (`infra/README.md` "Adding a host",
the monitoring step).

The rule compares ids, not counts (I-786): a file that still lists a
retired host used to balance the numbers and hide a new host that had no
entry at all. A host that *is* listed and whose scrape is failing is
HostdDown, not this.

1. `repose-admin hosts list` for the ready hosts, against the `host_id`
   labels in `/etc/prometheus/repose/targets/hosts.yml`. The alert's
   `host_id` is the one to look for.
2. Add or correct its entry in `ops/prometheus/targets/hosts.yml` in the
   repository, and copy the file to `/etc/prometheus/repose/targets/`.
   `hosts list` does not print WireGuard addresses; read the host's own
   `/run/repose/host.env` (`WG_ADDR`), or `wg show wg0 allowed-ips` on
   the edge. Prometheus re-reads the file within a minute; no restart and
   no reload.
3. `up{host_id="<name>"}` is then 1 for the `hosts`, `hostd` and
   `fluent-bit` jobs. If it is 0 for one of them, that host's exporter or
   the WireGuard path to it is the problem: HostScrapeDown, HostdDown and
   FluentBitLogShipperDown are those entries.
4. A listed host that is genuinely gone instead: the entry stays until
   `hosts retire` has run ("Retiring a host once its projects are moved"),
   then it is removed with the same copy.

## Watchdog

**Not deployed.** This alert exists in `ops/alerts.yaml` as the record of a
heartbeat that is deliberately not deployed, and Grafana is not given it:
`ops/grafana/alerts-gen.py` excludes it (DECISIONS I-944, I-956). Nothing
pings Uptime Kuma, and no Kuma monitor should be waiting for a push.

Why: a dead-man's switch is only worth having where the watcher sits
somewhere the failure it watches for cannot reach. The owner's Uptime Kuma
runs on the same server as Prometheus and Grafana, so the one outage this
alert exists to catch -- that server stopping -- would have stopped Kuma
with it and the monitor would have reported down for the wrong reason, or
not at all. A heartbeat that proves nothing is worse than none, because it
reads as cover.

What is left when the whole personal server goes quiet:

1. Azure Monitor emails about the VM itself (RUNBOOK "Azure alert"). That is
   the only automatic notice.
2. Nothing else. No repose alert can reach anyone, and nothing says so.
3. If this matters enough to fix, the fix is an Uptime Kuma (or any other
   checker) running somewhere else, watching Grafana's `/api/health`. Then
   `Watchdog` can be taken out of EXCLUDED in the generator and pointed at
   it. Until then this heading is here because every alert name in
   `ops/alerts.yaml` has one, and `ops/check.sh` enforces that.

## Azure alert

An email from Azure Monitor (action group `repose-prod`, DECISIONS I-648).
It reaches the owner even when the personal server, the edge or the api is
down.

- **`repose-prod-vm-health`** (Resource Health): Azure itself stopped,
  rebooted or degraded a VM, a live migration or a heal. Read the event in
  the portal under the VM's Resource health; then "Host rebooted" for a
  host, "Switch the edge" checks for the edge.
- **`repose-prod-service-health`**: an Azure incident, planned maintenance
  or advisory for East US. A maintenance notice names the VMs and the
  window; plan a drain around it.
- **`repose-prod-<vm>-availability`**: `VmAvailabilityMetric` was 0 for
  every minute of the last 5 (its Maximum is below 1); the VM is not
  running as far as Azure can tell. A shorter outage, such as a planned
  reboot, does not send it.
  "Operating while host-01 is down".

The alerts are in `infra/azure/modules/environment/alerts.tf`, created
only where `alerts_enabled` is true. `az monitor action-group
test-notifications create -g repose-prod --action-group repose-prod
--alert-type servicehealth -a email owner <address> usecommonalertschema`
sends a test.

## SnapshotStale

A running project has run 36 hours past the later of its newest snapshot
and its last start. The gauge refreshes hourly (I-1244); before that it
counted from the snapshot alone and refreshed daily, so two machines
stopped for days and started the same morning kept it firing for a day
(2026-11-07) with nothing to fix.

1. `repose-admin projects show <id>`: last snapshot, last error.
2. `journalctl -u hostd | grep snapshot_fail` on the host. Common causes:
   `freeze_timeout` (guestd hung; see "Guest unresponsive"), Blob auth
   (managed identity lost its role: `az role assignment list`), pool out of
   metadata space (`lvs -a`; extend the pool metadata).
3. `repose-admin projects snapshot <id>` after fixing; confirm the age
   gauge drops.

## Snapshot, stop or destroy slow

A stop, destroy or nightly snapshot takes tens of seconds for a volume
that holds little. On the host, `journalctl -t hostd | grep '"snapshot
done"'`: the line carries `format`, `raw_reason`, `journal_replayed`,
`used_bytes`, `volume_bytes` and `duration_ms` (DECISIONS I-164).

- `format: extents`: time should follow `used_bytes` (reading) and
  `bytes` (the upload). Slow with little data means the disk or Blob is
  slow; `iostat -x 1` during the next one. `read_wait_ms` is how long the
  stream waited for the device, or for one of the 32 chunk slots every
  snapshot on the host shares (the nightly run starts them all at once), and `freeze_ms` the freeze, LVM snapshot
  and thaw (I-571): with `read_wait_ms` close to `duration_ms` the disk set the pace (another
  guest's writes share it); well under it, zstd or the upload did.
  I-571's probe read and compressed 900 MB/s on host-01; before it,
  stops ran at 370 to 530 MB/s of `used_bytes`.
- A stop also logs `"guest stopped"` (`power_off_ms`, `escalated`:
  `none`, `hypervisor` when the guest ignored the shutdown for the
  timeout, `kill`) and, with a snapshot, `"stop timings"` (`down_ms` from
  the freeze to the guest being down, `total_ms`). A `power_off_ms` past
  10 s is the guest's user manager waiting on a pane process (I-572);
  the guest's `console.log` shows `A stop job is running for User
  Manager for UID 1000`.
- `"no shutdown request reached guestd; asking the hypervisor now"`:
  guestd had no session to take the request, so the stop skipped the
  grace period and went to the power button (I-950). The stop is fine;
  the line is a signal about the GUEST, which had no working guestd.
  Look for a `wake failed` with `phase: "guestd"` beside it. Before
  I-950 this case read as `power_off_ms` just over the timeout with
  `escalated: hypervisor`, which looked like a slow stop and was
  really 60 s of waiting on nothing.
- `journal_replayed: true`: the guest was killed, not shut down (a
  start that never reached guestd, a stop escalated to `kill`), and hostd
  replayed its journal on the LVM snapshot before reading it, so it still
  went out as extents (I-594). The guest's own volume is not touched; its
  next boot replays the same journal.
- `format: raw` reads the whole volume (about 16 s per 20 GB on host-01;
  kanali's 100 GB took 157 s, and its restore wrote it back for 115 s),
  and a restore of it decompresses the whole volume again.
  `raw_reason` says why: `journal replay failed` (hostd's `e2fsck -E
  journal_only` on the snapshot failed: run `e2fsck -fn` on a fresh LVM
  snapshot of the volume to see why), `journal needs recovery` (a hostd
  older than I-594, or, for a running guest, its freeze did not hold until
  the LVM snapshot: guestd's 10 s watchdog thawed first; the next
  snapshot goes back to extents; I-171), `filesystem state not clean`
  (the kernel found an error; the guest's next boot runs e2fsck), `dumpe2fs
  failed (not ext4?)` (someone reformatted the volume), `N of M groups
  listed` (dumpe2fs output cut short: check the host's e2fsprogs). A
  hostd older than I-164 has no `format` field and always reads raw.

A destroy the user no longer waits for (I-166) that fails leaves the
project in `error` with a `destroy_failed` event; `repose-admin projects
show <id>` has the op error, and `repose rm` (or the admin's
destroy) resumes it.


## BootSlow

More than half of a host's creates and starts in 30 minutes, two at
least, took over 2 minutes to reach running. A busy host boots in 30 to
70 s (creates on host-01 had a p50 of 42 s and starts 58 s on
2026-10-13), and past 2 minutes a boot is close to the 3-minute setup
bound (I-705). On the host, `journalctl -t hostd | grep '"boot
timings"'`: one line per boot that reached running, with `op` (`create`
or `start`), `volume_ms` (the create's thin volume and mkfs), `prepare_ms` (the argv, the tap and
virtiofsd), `ready_ms` (the hypervisor started to guestd's Ready),
`paths_ms` (RegisterPaths, its wait for `nix-store --dump-db`
included), `setup_ms` (secrets, principals and SetupProject) and
`total_ms`. The api keeps the same numbers in the op's `result.boot`
(`select result->'boot' from ops where id = '<op id>'`); the op a user
reads leaves them out (DECISIONS I-707).

- `ready_ms` and `setup_ms` both high, with the guest's own steps slower
  across the board: the host is busy. 2026-10-13's A/B on host-01 booted
  the same closure at 34 to 42 s with host load 8 to 10 and at 45 to
  59 s with load 12 to 17, with or without free page reporting (I-704).
  `uptime` and the guests' `cloud-hypervisor` CPU in `ps` on the host
  say how busy.
- `setup_ms` alone: home-manager's first activation and the user
  manager, which SetupProject waits for. A boot that fails with
  `SetupProject: context deadline exceeded` ran past the 3 minutes
  guestd and hostd give it (I-705); before I-705 that was 30 s.
- `/var/lib/repose/guests/<id>/console.log` shows which unit the guest
  waited on.
- To measure a boot without a tenant, `ops/dev/park-bench.sh hup`
  boots a host closure on a `bench-*` volume the way hostd's create does
  and prints the same steps (memory note benchmarking-on-host-01). Each
  bench boot is one more busy guest on the host: on 2026-10-13, three
  tenant boots on host-01 ran past the old 30 s SetupProject bound while
  the bench ran.

## BuildQueueStuck

Two builds running on a host with no completion for 45 minutes.

1. `repose-admin ops list --host host-NN --state running`.
2. On the host: `ps aux | grep nix-build`; `journalctl -u hostd | grep
   build_`. A build past its 30-minute cap should have been killed by
   hostd; if it is still running, hostd's limiter failed: `kill` it,
   restart hostd, open an issue.
3. If both builds are legitimately slow (big closures, cold cache), wait;
   the alert clears on completion. Consider the central builder (deferred).

## BaseImageFetchFailed

A host failed to fetch a file of an erofs base bundle in the last 30
minutes (I-1478, I-1500). A create or start on a base the host does not
hold waits for the fetch and fails with it; guests already on a cached
base are not affected.

1. The `reason` label says where to look. `checksum`: the published file
   is not the one the base row names; the bundle was re-uploaded or the
   row is wrong, so compare the release's `SHA256SUMS` with the row.
   `status`: the release or a file in it is missing; run
   `ops/dev/release-assets --guest <version>`. `stall` or `network`: the
   host's path to GitHub. `disk`: the images directory cannot be written;
   see BaseImageDiskHigh and `df -h /var/lib/repose/images`.
2. On the host: `journalctl -u hostd | grep base_image_fetch` names the
   file, the reason and each retry.
3. A fetch that failed is retried on the next command that needs the
   base. The alert clears 30 minutes after the last failure.

## BaseImageDiskHigh

The erofs base image cache on a host has held over 8 GiB for an hour
(I-1500). Two or three bundles of about 1.5 GB each are normal during a
base change; more means GC is not removing bundles.

1. `ls -la /var/lib/repose/images/` on the host. Each `<version>-<arch>/`
   directory is one bundle; a `.tmp-*` directory older than a day is a
   fetch GC should have removed.
2. GC keeps every base a guest names, in any state, and the newest per
   arch. Old bases held by stopped guests stay until those guests start
   on the new base. That is correct, not a fault.
3. `journalctl -u hostd | grep base_image_gc`: a `base image not removed`
   line names the version and the error. GC refuses to run when the
   guest table cannot be read, so look for that first.

## GatewayAuthSpike

More than one auth failure per second at the gateway.

1. Grafana gateway dashboard: failures by `reason`. `no_cert` or `bad_ca`
   in volume from one source is a scan; the gateway rate-limits per source
   IP after 20 failures (fail2ban-style, built in) and refuses further auth
   for 10 minutes. Each counted failure is an `auth_fail` line with
   `"counted":true` and the source's `failures`, and the ban an `auth_ban`
   line with its `source_prefix` (I-599). A user's own certificate refused
   for its project (stopped, gone, a principal from before a restore, the
   api away) is `"counted":false` and never bans; a user who reports the
   one-line `too many authentication attempts` refusal from a known
   address is behind a source that failed 20 times without a certificate
   of theirs. Nothing to do unless it persists for hours; then add the
   source to the edge NSG deny list. `route_error` in volume means the
   gateway cannot reach the api, or hosts are unreachable (see "Gateway
   relay failures"); `no_address` means the api holds no address for a
   running machine (I-721), which since I-720 should be zero.
2. `expired` in volume means the CLI's silent refresh is broken for many
   users: check whether `repose_api_certs_issued_total` dropped sharply, and the
   Logto token endpoint.
3. `wrong_principal` from one user repeatedly is someone probing other
   projects; `repose-admin audit --user`.
4. `foreign_host` (DECISIONS I-1368) is a project placed on a host owned
   by an account that is not the one connecting, which placement never
   produces: the gateway refused the route and logged `event=foreign_host`
   with the project id. Read the project's `host_id` and that host's
   `owner_account_id`; the row is wrong, not the user.

## Gateway relay failures

The failure modes of the SSH gateway (docs/workstreams/06-gateway-edge.md
§6), and the message the user sees for each. The gateway is on the edge;
reach it with `ssh -p <edge_operator_ssh_port> root@<edge ip>` and read
`journalctl -u gateway` (events are structured JSON: `auth_fail`,
`route_fail`, `dial_fail`, `session_open`, `session_close`).

| Symptom / user message | Cause | What to do |
|---|---|---|
| `gateway cannot reach control plane; try again shortly` | the api is down or the CA/revocation caches aged past 1 h | `journalctl -u gateway \| grep route_fail`; check the api and `api-grpc` app; existing sessions keep working, new ones resume when a refresh succeeds |
| `environment is not accepting connections yet` | the guest's sshd is not up yet, or dialed a throwaway host key | the CLI retries 60 s after a `start`; if it persists, `repose-admin projects show` for the guest state, then "Guest not ready" |
| `cannot reach environment: no route to host` | no WireGuard peer or route for the guest's host | on the edge `wg show wg0` and `ip route \| grep <guest cidr>`; `wgsync` adds them from `/internal/hosts` within 30 s; see "HostWgDown" |
| `permission denied (certificate expired)` / `... not yet valid` | the user's certificate is outside its 24 h validity | the CLI refreshes and retries once; a spike of `expired` is "GatewayAuthSpike" step 2 |
| `permission denied (certificate revoked)` | logout or a revoked serial | expected; takes effect within 30 s of `repose logout` |
| `certificate not valid for this project` | the certificate's principals do not contain the resolved project id, or the login names another user's handle (no lookup is made, so this says nothing about whether that project exists; I-437) | the CLI re-requests a cert for the project; repeated from one user is probing ("GatewayAuthSpike" step 3) |
| `<slug> is stopped; run \`repose start\`` | the project is stopped | expected; the user starts it |
| `<slug> is on a host the control plane cannot reach right now; try again shortly` | the api has not heard from the project's host within the heartbeat deadline | "HostUnreachable" (and "HostWgDown" if the host is still heartbeating); the machine itself may be fine, and the banner clears with the next heartbeat |
| `<slug> is running but repose has no address for it; run \`repose stop <slug>\` then \`repose start <slug>\`` | `projects.guest_ip` is NULL under a running guest (reason `no_address`, I-721) | should not happen since I-720: a start and every Hello record the address. `repose-admin projects show <slug>` for the row, then the host's `hostd status` for what it holds; one `repose stop` + `repose start` writes it. A run of these means the api is not taking the host's word — check the `guest_address` log lines. A line with `change=held` is not a fault: the write was refused because an op was open on that project, and that op's result settles the address (I-1444). If `held` repeats for one project, look for an op stuck in `pending` or `running` rather than at the address |
| `gateway busy` | the 200-relay cap is reached (on stderr, exit 255), or 512 connections are already in the handshake (one plain line before the handshake; `ssh -v` shows it) | alert on `repose_gateway_sessions`; if legitimate, the edge is undersized |
| `too many open connections for your account; close some and try again` | one user holds 32 relays | usually a script that leaks connections; the user closes them |
| `too many authentication attempts from your address; try again later` | 4 connections in the handshake or 20 failures from one source (an IPv6 /64 counts as one; neither a refusal of the user's own certificate for its project, I-599, nor a refusal because the gateway's own caches are stale, I-868, is a failure); sent as one plain line before the handshake, so the user sees `kex_exchange_identification: Connection closed by remote host`, or `read: Connection reset by peer` | a scan; the ban clears in 10 min. The edge's nftables also caps a source at 64 open and 20 new connections a second on 22 (I-435) |
| `login name must be <project>.<user>` | a malformed SSH login name | the user's SSH config is wrong; `repose run` rewrites it |

A relay ends when its certificate is revoked or expires (I-436):
`session_close` with `reason` `revoked` or `cert_expired` is expected
after a `repose logout` or a day-old certificate.

A switch hands over without dropping relays; a gateway restart or an
edge reboot drops every relay, the guest's tmux session survives, and
`run`, `attach` and `open` reconnect on their own ("Switch the edge").
`nixos-rebuild switch --rollback` on the edge restores the previous
gateway in seconds, and `wgsync` rebuilds the peer set within 30 s.

## EgressHigh

A project moved more than 1 TB in 24 hours.

1. Abuse dashboard: the project's `proc_samples` top `comm`. A torrent
   client, a scraper, or a miner's pool traffic looks different from
   `docker pull`.
2. If legitimate, nothing (it is metered and billed). If not:
   `repose-admin users suspend`.

## EgressBlocked

A guest keeps sending into one of the host's egress blocks (DECISIONS
I-238..I-240); the `reason` label says which: `smtp` (over 100 packets to
tcp 25 in ten minutes), `stratum` (over 30 to a mining-pool port) or
`flows` (over 1000 new flows past the per-guest rate). The traffic is
already dropped; nothing is stopped.

1. Which guest: `{component="hostd", host_id="<host>"} | json |
   event="egress_blocked"` in Loki names `guest_id` and `reason`;
   `repose-admin projects show <guest id's project>` (or `projects list
   --host`) gives the project and owner. On the host, `nft list counters
   table inet repose | grep -A1 <reason>-<guest id>` is the running count.
2. What it runs: the Abuse dashboard's top process names, then
   `repose-admin exec <id> -- ps -o comm,pcpu --sort -pcpu` (audited).
   An app retrying a mail send to port 25 is a user to tell about 587;
   `stratum` with a CPU-bound process is a miner under another name;
   `flows` with a scanner (masscan, zmap, nmap) is a scan.
3. Decide on the account: `repose-admin users suspend <handle> --reason
   "..."` stops every guest with a snapshot. Nothing here is automatic.

## SamplesFailing

The api could not store a guest's sample row as hostd sent it (DECISIONS
I-446). `guest_fields`: the guest-reported part (agents, process names)
was refused and the row was stored with the host-measured fields only, so
metering is intact. `insert`: nothing was stored for that guest's minute,
which the rollup records as a gap.

1. Loki `{component="api"} | json | event="samples_fail"` gives the host,
   the project and the Postgres error (an SQLSTATE such as 22021 is a
   value Postgres refused).
2. `guest_fields` from one project only: hostd and the api both clean these
   fields, so a value that still fails is a cleaning gap to fix in
   `internal/hostd/guest/guestinput.go` and `internal/api/meter`.
3. `insert` across many projects: Postgres itself (partitions, disk,
   connections); see the api's other errors at the same time.

## NotifyFailing

Notifications are not reaching users (DECISIONS I-691): email sends kept
failing for good (`repose_api_notify_total{result="failed",channel="email"}`)
for 10 minutes, or a due outbox row has waited more than 5 minutes for the
worker (`repose_api_outbox_lag_seconds`, which leaves out held rows and
retries waiting out their backoff). ntfy and Google Chat failures do not
page: the topic and the webhook are the user's own, and a refused Chat
webhook marks the channel broken and mails the user (I-692).

1. Failed sends: Loki `{component="api"} | json | event="notify_fail"`
   gives the kind. Email across many users is Resend: a 401 or 403 in
   `delivered` (`failed: the server answered 401`) is a revoked key or an
   unverified domain; rotate `RESEND_API_KEY` or fix the domain in Resend.
2. Lag: the worker is stuck, failing every pass, or not running. Every
   replica sets the gauge from the table every 15 s, with or without
   `db.LockOutbox`, which one replica's worker holds; see "No
   notifications arriving" step 2.

## HostReportsRefused

The api dropped a host's report (DECISIONS I-447). `foreign_guest`: an
event, a `Hello` entry or a sample named a guest whose project is placed on
another host or on none. `bad_snapshot`: a `snapshot_done` path outside the
project's prefix. `foreign_command` (I-1368): a `Result` or a `BuildLog`
line for a command the api sent to another host (a pause, a wake, a
message, an answer, a trigger run, a build). hostd sends none of them;
a host that does is lying, and on a host repose does not run that is
the owner's root, not a bug.

1. Loki `{component="api"} | json | event=~"foreign_guest|foreign_command"` gives `host_id`
   and `guest_id` or `command_id`; `repose-admin projects list --host <host>` and the
   project's `host_id` show where the api thinks it is.
2. One line right after a failed placement or a move is a late report from
   the old host for a guest it has just let go; nothing to do.
3. A steady stream from one host is a host to take out of placement
   (`repose-admin hosts drain`) and look at, starting with its hostd
   version and `journalctl -u hostd`.

## ResumeStalled

Machines a host restart stopped have waited 20 minutes without the api
starting them or closing their row (DECISIONS I-645). Their owners'
machines are down.

1. `psql`: `select p.slug, g.outcome, g.reason, g.attempts, g.created_at
   from guest_resumes g join projects p on p.id = g.project_id where
   g.decided_at is null order by g.created_at;`. `pending` rows are
   waiting for something; `starting` rows have a start op (`op_id`) that
   has not finished.
2. Loki `{component="api"} | json | event="guest_resume"` shows each tick.
   No lines at all: the tick is not running. It runs in the `api-grpc`
   app; check that app is up, and that its `REPOSE_RESUME` is not `off`
   (the app logs `REPOSE_RESUME=off` at start).
3. What a pending row can wait on: an open op on the project (`repose-admin
   ops list --project <id>`), the host `unreachable` or its pool down
   (`hosts.pool_unavailable`, the PoolUnavailable alert), a start that
   failed on capacity (the host's free memory), or the 3-starts-per-tick
   pace on a host with many guests (it clears in a few minutes).
4. After 6 hours from the restart the rows close as `window_passed`,
   their owners are told, and the alert clears; nothing starts them then.
   `repose-admin projects start <id>` starts one now.

## ResumeNotStarted

hostd has guests a host restart interrupted, under 6 hours old and not
running, for 30 minutes (DECISIONS I-645). It catches the api never
having written their rows: an api down since the reboot, or one older
than I-645. It is a warning because a machine its owner stopped
meanwhile, or one the rules refused, keeps its mark until the 6 hours
pass.

1. On the host: `hostd guests --json | jq '.[] |
   select(.interrupted_boot_id) | {guest_id, state, interrupted_boot_id}'`.
2. `psql`: `select g.guest_id, g.outcome from guest_resumes g where
   g.boot_id = '<interrupted_boot_id>';`. A guest with a closed row
   (`user_stopped`, `refused`, `failed`) is accounted for; the user was
   told. A guest with no row means the api has not seen this boot's
   Hello: check the api-grpc app and the host's stream (`hostd status`
   shows `connected`).

## GuestNotParked

A park left a running guest's memory unsaved (DECISIONS I-652, I-796).
A host restart then boots that machine cold: its agents, tmux windows and
open files are gone, and its owner sees the machine come back empty. The
loss has already happened by the time this fires; what is left is to stop
it happening again.

1. `reason` on the alert says which path left the guest:
   - `estimate`: the snapshots already running, plus this one, would
     have outlasted `repose.host.park.deadline`. The usual cause is a
     host holding more resident guest memory than the deadline can write
     at `repose.host.park.writeRateMBs`; the other is a rate measured
     on the wrong disk, which is what cost host-01 its xl guest on
     2026-10-18. Check the rate against the pool's disk (the recipe in
     "Guest park" step 3) before the deadline: an understated rate is
     what skips a guest whose snapshot would have fitted.
   - `deadline`: the park ran out of time before this guest's snapshot
     started. Same arithmetic; the `guests parked` line's `duration_ms`
     says how long the park took.
   - `no_room`: the thin pool had no room for the image. See PoolHigh.
   - `failed`: the snapshot or the image failed. The `park failed` line
     has the error; the guest kept running.
   - `no_key`: hostd had no image key (Key Vault; on a Mac appliance the launcher's keychain, locked or without a login, I-1386: the Mac's `~/Library/Logs/repose/launcher.log` says which on its `park-key:` lines). See "Guest park".
   - `busy`: another park or unpark held the lock past the deadline.
2. The journal of the boot that did it: `journalctl -b -1 -u
   repose-guest-park -u hostd | grep '"event":"guest_park"'`. The
   `guest skipped` and `guest not parked` lines name each guest;
   `guests parked` carries `parked`, `skipped`, `guests` and
   `duration_ms`.
3. Raising the deadline is a host config change
   (`repose.host.park.deadline`, at most 300 s) and a switch. It costs
   shutdown time: the park unit holds the shutdown for as long as the
   park takes, and systemd cuts its ExecStop at the deadline plus
   150 s, which has to leave the rest of the shutdown its share of the
   about 600 s Azure waits for a graceful shutdown.
4. A host holding more guest memory than the deadline can write will keep
   skipping its largest guests, whatever the deadline: at 300 s and
   400 MB/s that is about 111 GiB. Past it the answer is fewer or smaller
   guests on the host, not a longer deadline.

## GuestImageDiscarded

A guest the park *did* save lost its memory on the way back (DECISIONS
I-652, I-796): the image was there and the unpark could not use it, so the
api started that machine cold and its agents, tmux windows and open files
are gone. The loss is the same as GuestNotParked's; what differs is
where to look.

1. `reason` says what the image ran into:
   - `window`: the unpark ran out of time before this image was read. The
     `parked guests restored` line's `duration_ms` against
     `repose.host.park.restoreTimeout` plus the images' own read time
     at `writeRateMBs` is the arithmetic; raise `restoreTimeout` if the
     surroundings (the shares, guestd's first answer) are what took the
     time, and re-measure the rate if the reads were.
   - `incomplete`: the image was never finished, so hostd was killed
     mid-snapshot at the previous shutdown. Check GuestNotParked and
     the park unit's `TimeoutStopSec` for that boot
     (`journalctl -b -1 -u repose-guest-park`): a park systemd cuts
     is the one failure that leaves a guest with neither its memory nor a
     count.
   - `changed`: the guest's closure, class, volume or the hypervisor
     version moved while the host was down, so the image could not be
     trusted. A host switch that changes the guest closure and then
     reboots costs every guest on the host its session; sequence them
     apart.
   - `too_old`: the host was down longer than the 6 h window (I-645).
     Nothing to do: the image is deliberately not kept longer.
   - `no_key`: Key Vault did not answer within
     hostd's own unwrap timeout, 90 s, which is a constant in
     `internal/hostd/guest/park.go` and not a setting: there is no
     `repose.host.park` option and no flag for it. See "Guest park".
   - `failed`: the restore itself. The `restore failed` line has the
     error.
2. `journalctl -b -u hostd | grep '"event":"guest_unpark"'` has a line per
   image: `parked guest not restored` names each one and its cause, and
   `parked guests restored` carries `restored`, `images` and
   `duration_ms`.
3. Every image of a boot discarded at once is the host, not the guests:
   look at `incomplete` (the last shutdown) and `window` (this start)
   first.

## GuestWakeFailed

A machine nobody was using had its vCPUs paused (DECISIONS I-818) and
would not resume. Nothing is lost yet: the guest's memory, its processes
and its open files are where they were, and the project still reads
`running`. What the owner sees is the gateway's own refusal --
``environment did not wake; try again shortly`` (``environment is frozen and did not wake`` before I-1818) -- usually
under the CLI's ``todo-app is running but did not answer ssh in 15 s``,
which is what wraps it. Treat it as a tenant blocked, not as an idle
machine.

1. Which guests are resting on the host, and which are not coming back:
   `hostd guests --json` on the host, and
   `journalctl -u hostd | grep '"event":"guest_resting"'` for the
   failures, whose `phase` is the step. `repose_host_guests_resting` is
   the count per host.
2. A wake happens again by itself on the next thing the user does, and
   `hostd wake GUEST_ID` on the host asks for one now; it is idempotent,
   so a guest already awake answers and nothing changes. A wake that
   works from the host and not from the api is the api's send path, not
   the guest: check `command_send`/`command_result` for that guest and
   HostReportsRefused.
3. `reason` is the step that failed:
   - `resume`: `vm.resume` did not leave the VM `Running` within
     `WakeResumeWait`. **If the error says `Too many open connections`,
     restart hostd first** (`systemctl restart hostd`): the
     hypervisor's API accepts ten connections and hostd used to leak one
     per call (I-920), so the slots are hostd's to free and the restart
     costs no guest anything. Fixed in hostd, but a host running an
     older build still does it, and a guest already wedged stays wedged
     until those connections close. Otherwise check the guest's
     hypervisor process is alive
     (`systemctl status guest@GUEST_ID`) and the `vm.info` state beside
     it; a guest whose hypervisor is gone is not a wake problem, see
     "hostd: hypervisor exited unexpectedly". A host with no CPU left is
     the other cause: see GuestWakeSlow.
   - `guestd`: the guest resumed and guestd did not answer within
     `WakeGuestdWait`. See "Guest unresponsive"; the guest's own services
     are what to look at, and its memory is intact until something stops
     the machine. `vsockrpc: EOF` within a second of the resume, on a
     guest that rested across a hostd restart (`guest is still resting`
     with `reason` `reconciled` at hostd's start), is DECISIONS I-1228:
     the restarted hostd's dials waited out the rest in the hypervisor's
     socket backlog and all landed on guestd at the resume, each one
     replacing the live connection; the guest's own journal shows a
     burst of `replacing the previous hostd connection`. The guest is
     fine and the next wake answers. hostd no longer dials a resting
     guest; a host on an older build does this on every release while a
     guest rests.
   - `state`: the guest is no longer one that can be woken (it stopped,
     or a park holds it). Read the state in `hostd guests --json`
     before anything else; `Guest park` covers the parked-image case,
     which shares the word and is a different mechanism.
   - A clock that was not stepped is logged (`guest clock not set after
     the wake`) and is not a failed wake: the machine works, with its
     clock behind by the length of its rest, and the next wake steps it.
4. To stop the host pausing anything while you work on it, the lever is
   the `pause` feature in its Hello: the api pauses only on a host that
   names it, so a host rolled back to a hostd without it stops resting
   its guests, and its already-frozen guests wake on their next use.
5. A guest that cannot be woken at all is a stop and a start, which ends
   every process on it. That loss is the owner's to accept: tell them
   what happened before stopping anything, and `repose start` is theirs
   to run.

## GuestWakeSlow

Waking a frozen guest takes over 5 seconds at p90 on this host
(DECISIONS I-818). The gateway waits for a wake inside its 10 s dial
budget, so the next slow one is an ssh that fails on a machine that is
running, and every first keystroke on that host is late.

1. The host, not the guests, is almost always the cause: compare
   `repose_host_load1` against `repose_host_cpu_cores`, and see
   HostCPUSaturated. A resume is cheap; what is slow is a host with no
   CPU left to run the resumed guest's first scheduling.
2. `repose_host_guests_resting` and `repose_host_guests` together say how
   much of the host is frozen. A host that rests most of its guests and
   then wakes several at once (a morning, a batch of pushes) pays for all
   of them in the same minutes.
3. `repose_host_guest_wake_seconds` is hostd's own measurement, the
   `wake_ms` of the result. The user's figure is larger by the gateway's
   dial and the ssh handshake; measure that end to end from a laptop
   before changing anything on the host.
4. The remedy is fewer or smaller guests on the host (the same arithmetic
   as HostCPUSaturated), not a change to the pause rule.

## ApiWakeFailed

The api asked a host to wake a frozen machine and could not get one
(DECISIONS I-822). Nothing is lost -- the machine still holds its
processes and all of its memory -- but somebody's `ssh`, answer or
command is waiting on a machine the dashboard calls running, and the
host's own GuestWakeFailed stays quiet for exactly this case, because
hostd never answered.

1. Is the host connected? `repose_api_grpc_streams` and `repose-admin
   hosts list`. A host whose stream is down takes no commands at all, so
   HostUnreachable and the host's own alerts are the ones to work.
2. If the host is connected, the wake ran out of time
   (`resting.WakeTimeout`, 8 s). Loki `{component="api"} | json |
   event="guest_wake_fail"` names the project and the error; the host's
   `{component="hostd"} | json | event="guest_resting"` says whether the
   resume was even started.
3. Do not restart the machine to clear the alert. A stop or a restart
   ends every process the pause kept, which is the loss the feature
   exists to prevent; `hostd wake <guest_id>` on the host is the move,
   and GuestWakeFailed above is its procedure.
4. The user's own next attach asks for the wake again, so an alert that
   clears itself needs nothing.

## MinerStopped

The api stopped a guest because its process sample named a cryptocurrency
miner (I-239): the stop op took a snapshot, the user got an
`abuse_stopped` notification and `repose status` says why.

1. `repose-admin abuse list`: project, owner, process name, and `hold`
   when this was the third stop in 24 hours (starts are refused).
2. A false positive (a tool that happens to share a miner's name) is
   `repose-admin abuse clear <project>` and a note to the user; add the
   name out of `internal/abuse` or `ABUSE_LIST` (or make it exact-only) if
   it is a real tool.
3. A real miner: `repose-admin users suspend <handle> --reason "mining"`.
   The api never suspends by itself.

## AbuseListBadLines

api-grpc left out lines of `ABUSE_LIST` that are not entries (I-1826).
The rest of the list holds; nothing stopped.

1. The start log line `event=abuse_list` lists `bad_lines` by number.
2. Fix those lines in Coolify. One entry a line: `name`, `name*` (a
   prefix of 4 bytes or more) or `watch:name`; at most 15 bytes.
3. Check the new value before saving it: `printf '%s' "$VALUE" |
   docker run --rm -i <api image> -check-abuse-list` prints the counts
   and the bad line numbers, and exits 1 when there are any.
4. Redeploy api-grpc; the alert clears when the gauge reads 0.

## BusyUnattended

A project ran every vCPU at 90 percent or more for six hours with no SSH
session, no tmux client and no agent in any sample (I-239). Nothing is
stopped: a runaway build or test loop looks the same, and a miner under
another name does too.

1. The Abuse dashboard's "Guests at full CPU" panel names it.
2. `repose-admin exec <id> -- ps -o comm,pcpu --sort -pcpu | head`
   (audited). A compiler or test runner that never ends is the user's to
   hear about; an unknown name using every core is a miner.
3. A miner: `repose-admin projects stop <id>`, then decide on
   `repose-admin users suspend`.

## PoolFull

Thin pool under 10 percent free. By now the api has placed nothing new on
the host since 70 percent (`PoolHigh`), and hostd refuses creates,
restores and grows since 85; at 95 it refuses starts too (DECISIONS
I-586). Running guests keep writing. A pool that reaches 100 percent
queues every guest's writes for 60 seconds (dm-thin's `no_space_timeout`)
and then fails them, which is every tenant on the host at once: act now.

1. `lvs -a vg-guests`: data percent and metadata percent. Metadata full
   is as bad (writes fail across every volume): `lvextend
   --poolmetadatasize +1G vg-guests/thin` if `vgs vg-guests` has room.
2. Leftover `snap-*` volumes from an interrupted snapshot hold their
   origin's old blocks: `lvs vg-guests | grep snap-`; one that is not
   uploading (`journalctl -u hostd | grep snapshot`) can go with
   `lvremove -y vg-guests/snap-…` (hostd's reconcile does the same at its
   next start, I-68).
3. Extend the data disk in Azure: raise `data_disk_gb` in that host's
   `host_shapes` entry in `prod.tfvars` and apply (online for Premium
   SSD v2). Disk size is per host now; the fleet-wide
   `host_data_disk_gb` grows every host's disk, and a host with no
   `host_shapes` entry needs one added. Then on the host, **the
   partition first**: the PV is GPT partition 1 sized at 100 percent of
   the disk at install (`nix/hosts/disko-layout.nix`), so `pvresize`
   alone finds nothing to take.

   ```bash
   pv=$(pvs --noheadings -o pv_name --select vg_name=vg-guests | tr -d ' ')
   disk=/dev/$(lsblk -ndo pkname "$pv")
   echo ',+' | sfdisk -N 1 --force "$disk"   # partition 1 to the end of the disk
   partx -u "$disk" && udevadm settle
   pvresize "$pv" && vgs vg-guests
   lvextend -l +100%FREE vg-guests/thin
   ```

   This is the fix; the rest buys time.
4. Find who is writing: `repose-admin projects list --host host-NN --sort
   disk` (the newest sample's allocated bytes). Volume sizes summing past
   the pool is by design (plans count what volumes hold, I-585); used
   space is what matters. Past 97 percent with the disk grow still
   minutes away, stopping the fastest-growing guest (`repose-admin
   projects stop <id>`) is the operator's call: it ends that tenant's
   processes and saves every other tenant's writes. Tell the tenant.

## PoolUnavailable

`repose_host_pool_available` is 0: hostd cannot use `vg-guests/thin`. It
is inactive (the pool unit failed after a boot), the VG is missing (the
data disk is not attached), or the pool's health is `failed` or
`metadata_read_only` (DECISIONS I-643, I-644). Meanwhile every start on
the host answers `volume_unavailable` and leaves its project stopped,
nothing new is placed on the host (`hosts.pool_unavailable`), and running
guests keep running if their volumes are still active. The disks are
intact.

1. `journalctl -u repose-guest-pool -b` says which case. A failed run
   leaves `/run/repose/pool-hold`, and the unit is skipped
   (`event=pool_held`) until it is gone, so hostd restarts and switches
   never run it again. Each `systemctl start repose-guest-pool` below is
   `rm /run/repose/pool-hold && systemctl start repose-guest-pool`.
   - `event=pool_vg_missing`: no `vg-guests` after 5 minutes. `lsblk`,
     `pvs`; in Azure, `az vm show -d` for the data disk's attachment.
   - `event=pool_leftover_held device=...`: a device-mapper leftover held
     open by something outside the pool. `dmsetup ls --tree` and
     `dmsetup info -c` show it and its open count; `fuser -vm
     /dev/mapper/<device>` names the holder. Stop the holder, then
     `systemctl start repose-guest-pool`.
   - `event=pool_check_failed ... status=N`: thin_check says the pool's
     metadata is damaged. The unit never retries and never repairs. Go to
     step 3, and leave the hold file in place until the owner decides.
   - `event=pool_activate_failed`, three times: the activation itself
     failed. `lvchange -ay vg-guests/thin` by hand shows lvm's message.
2. Leftovers at open count 0 the unit removes itself, top down
   (`event=pool_leftover_removed`); `systemctl start repose-guest-pool`
   runs it again. Starting it brings back the cache volume, the npm cache
   and the Docker mirror (they are wanted by it), and the next heartbeat
   clears `pool_unavailable`.
3. A real thin_check failure: do not run `thin_repair` or `lvconvert
   --repair` before the owner decides. First keep what is there:
   `thin_dump /dev/mapper/vg--guests-thin_tmeta > /var/lib/repose/thin-meta-$(date +%F).xml`
   on the OS disk (activate the metadata alone with `lvchange -ay --yes
   vg-guests/thin_tmeta` if it is not), and an `az snapshot create` of
   the data disk. When thin_dump fails too (`bad checksum in superblock`:
   the damage reached the superblock, and the XML is empty), keep the
   metadata device itself instead: `dd
   if=/dev/mapper/vg--guests-thin_tmeta
   of=/var/lib/repose/thin-meta-$(date +%F).img bs=4M conv=sparse` (up
   to 16 GiB, mostly sparse; host-stg-01's 5.1 GiB took 234 MB), then
   `lvchange -an vg-guests/thin_tmeta`. The fallback is restoring each project from its nightly
   snapshot onto a host with a working pool.

## PoolUnmonitored

dmeventd is not watching `vg-guests/thin`, so autoextend at 80 percent
never happens and the pool fills to `PoolFull` without growing. The pool
unit turns monitoring on after each activation (DECISIONS I-643); this
fires when that did not take.

1. `lvs -o+seg_monitor vg-guests/thin` says `monitored` or not.
2. `systemctl start dm-event.service`, then `lvchange --monitor y
   vg-guests/thin`. The `lvm` on PATH must be the one built with dmeventd
   (`readlink -f $(command -v lvm)` names `lvm2-with-dmeventd`); the
   plain one does nothing here and says nothing.
3. `journalctl -u dm-event -b` if it still does not take.

## StoreFull

Host root filesystem over 85 percent, almost always `/nix/store`.

1. `nix path-info -S --all | sort -k2 -n | tail`: biggest closures.
   hostd keeps a GC root per live guest closure; everything else is
   collectable.
2. `nix-collect-garbage` (hostd runs it weekly; run it now). If still
   full, a tenant's fragment pulled something huge: `repose-admin
   projects list --host host-NN --sort closure` and talk to them, or
   lower the closure cap.

## KernelOops

**Two checks before anything else.** Both known causes are identified by
one grep each, and one of them calls for no action at all, so running
these first can end the page here. The reasoning for both is below.

- `journalctl -k -b | grep -i "Dentry cache hash table"`. `vmalloc
  hugepage` on a kernel without `hashdist=0` is I-982: nothing is
  corrupt, do not look for a writer.
- A `BUG: Bad page map in process __balloon` and a `BUG: Bad page cache`
  pair milliseconds apart on `memfd:ch_ram` is I-1040, the known upstream
  shmem hole-punch race. **It needs no action, which is not the same as
  harmless** — read its paragraph below before deciding anything, and do
  not drain, reboot or disable the balloon on it. Read
  `cat /sys/kernel/debug/fault_around_bytes` and `/proc/uptime`
  *together*: only the pair separates "nobody re-applied the mitigation
  after a reboot" from "the mitigation does not hold", and those call for
  opposite next steps.

The host's kernel faulted: an `Oops:`, a `BUG:`, a general protection
fault or an RCU read-side violation reached Loki from `component="kernel"`
(DECISIONS I-980). The host is still running, which is the only reason this
alert can exist, and a kernel that has faulted once faults again: whatever
produced the first one is still there, and the next process to reach it
gets the same fault in a place that may matter more.

**The clock.** On host-02 on 2026-11-02 the first fault was at 13:51:07 and
the panic at 17:40:07: 3h49m, and that is one sample, not a budget. Treat
it as "this host is leaving the fleet today, in whichever order you
choose".

**The cause this fleet has met.** I-982: the dentry hash table allocated in
a `vmalloc` hugepage mapping, which `alloc_large_system_hash()` chooses on
any host with more than one NUMA node, read from processes that did not
have it mapped. Check the host's own boot line before assuming anything
else: `journalctl -k -b | grep -i "Dentry cache hash table"` says `vmalloc
hugepage` or `linear`, and `vmalloc hugepage` on a kernel without I-982's
`hashdist=0` is this. Faults in that case are `error_code(0x0000) -
not-present page` with `P4D 0`, from different processes, at the same table
base -- nothing is corrupt, so do not go looking for a writer.

**The second cause this fleet has met, and it needs no action.** A fault in
`process __balloon` on `file:memfd:ch_ram`, through `shmem_fallocate` ->
`unmap_mapping_range` -> `vm_normal_page`, reported as a *pair* 10 ms apart
-- `BUG: Bad page map` and `BUG: Bad page cache ... still mapped when
deleted` -- is the known upstream shmem hole-punch race, not a new problem
and not ours (DECISIONS I-1040). Free page reporting returns guest pages by
punching holes in the memfd behind guest RAM; shmem makes an ordinary fault
wait out a punch, but fault-around (`filemap_map_pages`) does not, and
re-installs PTEs for pages the punch is removing. A fix is posted upstream
and not merged.

So on *this* signature: **do not drain, do not reboot, and do not turn the
balloon off.** Turning it off makes a park image the guest's allocated
memory instead of its working set, and the park budget (240 s x 400 MB/s =
96 GB) is smaller than host-02's 251 GB of RAM, so it starts dropping
guests at about a third full -- each losing everything it was running.
Record the event, check it is a pair from one moment rather than a repeat
(`dmesg -T | grep "Bad page"`; two lines at the same timestamp are one
event), and let the alert tell you if it happens again. On the second
occurrence, `fault_around_bytes` is the first lever:
`echo 4096 > /sys/kernel/debug/fault_around_bytes` switches fault-around
off, reversibly and without a restart, and leaves park images alone. Leave
`/sys/kernel/mm/transparent_hugepage/shmem_enabled` at `never`; the
upstream window needs a large folio splitting under a partial punch, which
`never` prevents.

**It recurred, and the lever is pulled.** 2026-11-04 04:20:26Z, same guest,
same VMM, same balloon thread, and **three pages rather than one** -- six
kernel lines against the first event's two. `fault_around_bytes` on host-02
is now **4096**, applied under the owner's authorisation with every tenant
guest left running. So the paragraphs below describe a race that is
mitigated and not closed, and the next occurrence on a host at 4096 means
the mitigation did not hold and the upstream fix is the only remaining
answer.

**Three traps around that, in the order they will catch you.**

*This alert resolves on NoData, so resolved never means fixed.* The
04:20:26Z event paged at 04:21:10Z and closed at 04:31 because the lines
stopped arriving, which is what a one-off fault always does. An operator
who sees it go green an hour later will read the problem as having passed.
It has not; nothing about a kernel fault un-happens.

*The mitigation does not survive a reboot.* `fault_around_bytes` is a
debugfs file, not a sysctl, so `boot.kernel.sysctl` cannot carry it; a
tmpfiles rule or a unit does, and until one is on the host **a restart
reverts it to 65536 and nothing will tell you**. host-02 carried 4096 by
hand from 2026-11-04 and that is all a by-hand change can mean.

Once a unit does set it, this check still earns its place: a unit can
fail, and the failure looks the same from here.

That makes this the first thing to read on any fault here, before the
stack and before the alert:

```
cat /sys/kernel/debug/fault_around_bytes    # 4096 mitigated, 65536 not
cat /proc/uptime                            # has it restarted since?
```

65536 does **not** mean the lever failed. It means either nobody applied
it since the last restart, or it was never applied on this host. Only the
uptime separates those, and the difference decides whether the next step
is "re-apply and watch" or "the mitigation does not hold and the upstream
fix is the only answer left". Getting that backwards turns a host nobody
has mitigated into a host where mitigation is believed not to work.

Re-applying is one line and needs no restart:
`echo 4096 > /sys/kernel/debug/fault_around_bytes`.

*Count pages, not lines.* Each page produces two lines, a `Bad page map`
and a `Bad page cache`, within milliseconds. Six lines is three pages, not
six events. `dmesg -T | grep "Bad page"` and group by timestamp.

**"Needs no action" is not "harmless", and do not let the two collapse.**
This race can hand a guest a page that was punched out from under it, which
is the mechanism behind the one thing I-1040 leaves unproven: that
`01a1938f`'s guest died of it on 2026-11-02. What made watching the
proportionate response, while it was one event in 29 hours, was the
arithmetic: no merged upstream fix to move to, and a stopgap that starts
dropping guests at a third of the host. It was never a finding that
nothing happened -- and the frequency did change, which is what the second
occurrence was for. The answer changed with it.

Everything below is for the *other* kind -- a fault that is not this one.

1. Which host. The `host` label on these lines is the **host_id**, not the
   name (`host_id` in Prometheus means the name; nothing joins the two).
   `repose-admin hosts list` is the mapping.
2. Read every fault, not the one that paged, from the monitoring server or
   anywhere that reaches Loki:

   ```
   curl -sG http://10.255.0.3:3100/loki/api/v1/query_range \
     --data-urlencode 'query={host="<host_id>",component="kernel"} |~ `Oops|BUG: unable to handle|Voluntary context`' \
     --data-urlencode 'start='$(date -u -d '-24 hours' +%s)000000000
   ```

   The faulting function and the task are in the lines around each `Oops:`.
   Repeats in the same function are one damaged structure; faults in
   unrelated functions are worse.
3. Is it still serving? `ssh host-0X true`, `hostd guests --json`,
   `systemctl is-system-running`. A tainted host answers normally until it
   does not.
4. **Drain it, do not wait.** `repose-admin hosts drain <name>` stops new
   placements, then `repose-admin projects move <id> --to <other host>` per
   project (the operator's step before a move is the base bullet in
   "Retiring a host once its projects are moved"; I-974 is
   operator's step before a move). A planned stop writes each guest's disk
   and can keep its memory (I-653); a panic keeps nothing, which is the
   whole difference between acting on this alert and reading about it in
   `GuestdLost` four hours later.
5. If the host has already panicked, what happens next depends on the
   kernel command line it booted. With `panic=` unset it halts and stays
   halted: Azure Resource Health says "undergoing a reboot due to a guest
   OS crash" with the VM still "running", and only `az vm restart -g
   repose-prod -n <name>` reaches it. With I-984's `panic=30` it reboots
   itself after 30 seconds. `ssh host-0X cat /proc/cmdline` on the host
   that comes back says which it was; either way, "Host rebooted" below is
   the entry for what to check afterwards.
6. The serial console is the only record of a panic, and it is volatile.
   `az vm boot-diagnostics get-boot-log -g repose-prod -n <name>` returns a
   buffer holding **several boots**, oldest first, JSON-encoded with ANSI
   escapes: decode it to a file first, then read the **last** `Linux
   version` and `Command line:` in it, or the version tag on the `Oops:`
   lines. The first banner is the install boot, and reading it as the
   running kernel sends you looking for upstream bugs in a kernel the host
   does not run.
7. What this alert cannot see, so do not read its silence as health: the
   `Kernel panic` line itself never ships (Fluent Bit dies with the box),
   and a *guest's* own kernel oops is `component="console"` and is the
   tenant's machine, not this.
8. An unplanned host fault with tenants on it is an incident line in
   `docs/incidents/`. Record the fault times, the faulting function, the
   uptime at the first fault and what was moved.

## HostKernelTainted

The kernel on this host has latched a hard fault, or hostd could not read
`/proc/sys/kernel/tainted` at all (DECISIONS I-1010). Either way the host is
not one you can trust, and the bit does not clear until it reboots.

**Read this alert differently from `KernelOops`.** KernelOops counts log
lines in a 10-minute window, so on 2026-11-02 it would have paged at ~13:53
and gone green at ~14:01 while host-02 went on serving tenant filesystem
traffic until 17:40 -- 8 minutes of alert for 3 h 48 m of untrustworthy
host. This one is the kernel's own verdict, latched, and it is still firing
at hour four. **A green `HostKernelTainted` is the only one of the two that
means anything.**

1. Which reason:

   ```
   curl -s 10.255.0.N:9101/metrics | grep kernel_tainted
   ```

   `die` is an oops or a BUG. With `kernel.panic_on_oops` on (I-984) that
   should have rebooted the box instead, so `die` on a *running* host means
   either the sysctl is off -- see "HostPanicOnOopsOff" -- or the oops
   happened before the host was switched for it.
   `machine_check` and `bad_page` are the two this alert buys that nothing
   else does: the kernel taints and keeps running, with no panic, no reboot
   and nothing in `KernelOops`'s patterns.
   `soft_lockup` and `warn` are exported and alert on nothing; a soft
   lockup is load, which `HostCPUSaturated` covers.

2. **All five reasons at 1 is the unreadable case, not five faults.** hostd
   publishes every reason as 1 when the taint word cannot be read, because a
   host whose verdict nobody can read is not a host known to be clean.
   `ssh host-0X cat /proc/sys/kernel/tainted`: if that works, hostd is the
   problem, not the kernel, and `journalctl -u hostd -b` says why.

3. `journalctl -k -b` for what set it. "KernelOops" above has the full
   procedure for a fault this fleet has already met, including the
   `Dentry cache hash table` line to check first.

4. **Drain it.** Same as KernelOops step 4, and for the same reason: a
   planned move keeps each guest's disk and can keep its memory (I-653); a
   panic keeps nothing.

5. The bit clears on reboot and only on reboot. Do not wait for this alert
   to go green on its own, and do not silence it to make it quiet -- that
   is the signal.

## HostPanicOnOopsOff

`kernel.panic_on_oops` is off, or unreadable, on this host for 15 minutes
(DECISIONS I-984, I-988). An oops will leave the host running with a kernel
it cannot trust instead of rebooting, which is what cost 3 h 48 m on
2026-11-02.

Nothing is down and no tenant data is at risk right now, which is why this
warns. What it costs is the next fault.

1. `ssh host-0X sysctl kernel.panic_on_oops`. 0 confirms it.
2. It is set in `nix/hosts/kernel.nix` as a **sysctl**, applied by a switch
   with no reboot needed. A host that has not been switched since I-988
   reads 0 -- that is the likeliest answer, and the fix is the owner's
   switch, not a change on the host.
3. `sysctl -w kernel.panic_on_oops=1` holds until the next boot and is
   worth doing on a host you cannot switch today. Do not leave it as the
   only thing setting it: the next boot drops it.
4. Read it back, do not read the command line. I-988 is exactly this: the
   knob shipped first as a kernel parameter, `/proc/cmdline` carried it, the
   kernel refused it as a parameter and said so in `dmesg`, and the sysctl
   stayed 0 through a reboot that was supposed to set it.

## HostKernelAssertFailed

A boot-time fact about this host is not what the configuration asks for, or
nothing is checking it (DECISIONS I-1010). `repose-kernel-check` writes the
checks to node_exporter's textfile directory every minute.

1. Which check:

   ```
   ssh host-0X cat /var/lib/node_exporter/textfile/repose_kernel.prom
   ```

   `large_hash_linear 0` -- this boot did **not** print `Dentry cache hash
   table ... linear`, so the dentry table is in a `vmalloc` mapping and this
   host has I-982's exposure. It is a `hashdist=0` that did not take, and
   `hashdist` is a kernel parameter, so only a boot can fix it.
   `cmdline_recognised 0` -- the kernel printed `Unknown kernel command line
   parameters`. Some parameter in `nix/hosts/kernel.nix` is being handed to
   userspace instead of honoured. `journalctl -k -b | grep Unknown` names
   it. I-988 was this, for `panic_on_oops=1`.
   `fault_around_off 0` -- the mitigation for the shmem hole-punch race is
   **not in effect on this host** (DECISIONS I-1040, I-1042). It lives in
   debugfs, so it does not survive a reboot on its own;
   `repose-fault-around.service` writes it at every boot and this reads it
   back. A 0 means that unit failed, debugfs is not mounted, or somebody
   wrote the kernel's 65536 back by hand -- `systemctl status
   repose-fault-around` and `cat /sys/kernel/debug/fault_around_bytes` tell
   you which, and `echo 4096 >` that file restores it now, without a
   restart. Do not read a 0 as "the mitigation failed to work": it means
   the mitigation is **absent**, which is a different thing and the far
   likelier one.
   `large_hash_vmalloc_absent` alerts on nothing and is informational until
   it has been confirmed once on a host with more than one NUMA node.

2. No file at all, or a file whose mtime has stopped: the writer is not
   running. `systemctl status repose-kernel-check.timer` and
   `journalctl -u repose-kernel-check -b`. The rule fires on this case on
   purpose -- an absent series is green under `noDataState: OK`, and
   `/var/lib` survives a reboot, so a dead writer leaves yesterday's green
   file sitting there.

3. **Drain it, and the fix is a reboot the owner runs.** Both checks are
   boot-time facts; nothing you can set on a running host changes either.

4. **Silence it in Grafana until that reboot. Do not change the rule.**

5. The one false red to know about: the verdicts latch per `boot_id`, and
   they are computed a minute into the boot from `journalctl -k -b`. If a
   state file was somehow first written after the journal had already lost
   its head, the latch holds a red that the kernel never earned.
   `journalctl -k -b | head` showing nothing from boot is how you tell.
   Then, and only then, `rm /var/lib/repose/kernel-check.state` and
   `systemctl start repose-kernel-check` recomputes.

## GuestdLost

hostd cannot talk to a guest's guestd for 5 minutes.

**First: is the machine merely frozen?** `hostd guests --json` on the
host says which guests are resting (DECISIONS I-818). This alert cannot
fire for one -- a resting guest's sample keeps `guestd_ok` true, which is
what `repose_host_guestd_lost` counts (I-824) -- but step 2 below is a
stop without a snapshot, and run against a frozen machine it destroys
every process and all the memory the pause exists to keep. If the guest
is resting, `hostd wake <guest_id>` is the move, and "GuestWakeFailed"
is the procedure.

1. `repose-admin projects show <id>`: is the guest `running`? If the
   guest crashed, the transient unit is gone: `repose-admin projects
   start <id>`.
2. If running: the guest's console log at
   `/var/lib/repose/guests/<id>/console.log`. An OOM in the guest (the
   tenant filled memory) usually killed guestd; the kernel line names it.
   `repose-admin projects restart <id>` (stop without snapshot, since
   freeze needs guestd, then start).
3. Sampling for that guest is missing for the window; usage uses the
   last known state, so a running guest keeps counting running hours and
   memory toward its plan.

## HostScrapeDown

Prometheus cannot scrape a host: `up{job=~"hosts|hostd"} == 0` for 5 minutes,
and that host's panels on Host capacity go blank. Metering is *not* affected:
hostd sends samples to the api over its own gRPC stream, so billing data
keeps arriving (docs/workstreams/10-observability.md §6).

1. From the monitoring server: `curl -s http://<host wg addr>:9101/metrics |
   head -1`. A timeout is the tunnel, a connection refused is hostd.
2. Tunnel: "HostWgDown". The scrape and the logs use the same path, so
   a FluentBitStuck alert for the same host confirms it.
3. hostd itself: on the host, `systemctl status hostd` and
   `ss -tlnp | grep 9101`. hostd binds the WireGuard address, so a hostd that
   started before wg0 existed still listens (`ip_nonlocal_bind`); if it does
   not, `systemctl restart hostd`.
4. nftables: `nft list chain inet repose input` must admit 9100, 9101 and the
   Fluent Bit metrics port from `wg0`.
5. Nothing to do about the gap: Prometheus has no backfill. Record it in
   the incident note, so the hole in the graph has an explanation later.

If *every* target is down at once, including the edge's and the api's, it
is not the hosts: see "Every Prometheus target is down and WireGuard looks
fine" below.

## Every Prometheus target is down and WireGuard looks fine

`up == 0` for every job the moment monitoring is first wired up, or right
after the edge is rebuilt. `wg show` on the monitoring server shows a
recent handshake with the edge, `ping 10.255.0.1` answers, and every
scrape still times out.

The edge is a hub, not a bridge. Its `forward` chain is policy drop with
`ct state established,related accept` and nothing else, on purpose: hosts
must not reach one another or the api's gRPC listener through it. A scrape
from the monitoring peer to a host, or to the control plane, is that
forwarded traffic, and so is Fluent Bit's push to Loki in the other
direction (DECISIONS I-94).

1. The ping answering proves nothing: the edge's own address is `input`,
   not `forward`. To tell them apart, scrape the edge itself and then
   something behind it: `curl http://10.255.0.1:9102/metrics` working while
   `curl http://<host wg addr>:9101/metrics` hangs is this entry.
2. On the edge, `nft list chain inet repose-edge forward`. Two rules
   naming the monitoring peer's address should be there; if the chain holds
   only the `ct state` accept and a drop, the edge was built without
   `repose.edge.monitoring.peerCIDRs` set.
3. Fix it in `nix/edge/edge-01.nix`, not with `nft add rule`: a live rule
   is gone at the next `nixos-rebuild`, and the peer itself must be in
   `staticPeers` too or `wgsync` removes it within 30 seconds.
   `ops/prometheus/wireguard-peer.conf` has all three parts.
4. Until the rebuild, an operator with the edge's SSH key can see the same
   numbers through SSH forwards: `ops/dev/tunnel-prod.sh <edge> <control>`
   plus the local stack with `ops/dev/prometheus-prod.yml`.

## FluentBitLogShipperDown

`up{job="fluent-bit"} == 0` for a host, for 15 minutes: Prometheus cannot
reach that host's Fluent Bit at all. Its journald and every guest's
console log are going nowhere, and unlike "FluentBitStuck" nothing is
buffering them for later: a shipper that is not running does not collect
either.

`FluentBitStuck` cannot see this case. It reads
`fluentbit_output_retries_failed_total`, which a process that is not
running does not publish, so the worst failure raised no alert.

1. **Has a Loki been recorded at all?** `docker exec <api container>
   /usr/local/bin/repose-admin edge loki`. "no Loki recorded" is the
   answer on a fresh platform, and it is the cause: the unit has an
   `ExecCondition` that refuses to start it with an empty `LOKI_HOST`
   rather than retrying a connection to nothing for ever (DECISIONS
   I-95). Fix it centrally with `repose-admin edge loki http://<loki>:3100`,
   and the host picks it up at its next `Rotate`, or immediately with
   an edit of `host.json` and `systemctl restart repose-host-net`.
2. If a Loki *is* recorded, the host has not received it: `grep LOKI
   /run/repose/host.env` on the host. Empty means the value post-dates
   its registration; same fix as above, the immediate half.
3. With `LOKI_HOST` set and the unit still down, it is the unit:
   `systemctl status fluent-bit` and `journalctl -u fluent-bit -n 50`.
   `ConditionPathExists=/run/repose/host.env` unmet means the host never
   registered ("HostUnregistered").
4. If the unit is running and only the *scrape* fails, the tunnel is at
   fault: "HostScrapeDown", and check the
   edge's forward chain ("Every Prometheus target is down and WireGuard
   looks fine").

Nothing in a guest waits on log shipping, so tenants are unaffected
throughout; the operator loses the view, and the logs for the window
never arrive.

**The reference case**, host-01, 2026-09-21, which is what step 1 looks
like when it is the answer:

```
systemctl status fluent-bit
  inactive (dead) (Result: exec-condition)
  ExecCondition=/nix/store/…-repose-fluent-bit-has-loki (code=exited, status=1)
  "Started with unmet condition" / "Skipped due to 'exec-condition'"
grep LOKI /run/repose/host.env
  LOKI_HOST=          # present and empty
```

The journal is the useful half. Fluent Bit **ran for 6h 1min before the
host switch at 00:16:43Z** and was refused on the restart at 00:16:44Z.
For those six hours it retried an empty target, shipped nothing, and
looked in the journal like a Loki that was down. I-95 converts that
failure into a refusal with a reason, and `FluentBitLogShipperDown` makes
sure the refusal is not itself silent. A host in this state is correct;
it is waiting for `repose-admin edge loki <url>`, which is the owner's
step because the Loki is theirs.

## FluentBitStuck

A host's Fluent Bit has been failing to ship to Loki for 30 minutes
(`increase(fluentbit_output_retries_failed_total[30m]) > 0`). It buffers to
disk and retries forever, so nothing is lost yet; at 1 GB the oldest chunks
are dropped.

1. Is Loki up? `curl -s http://<loki>:3100/ready` from the monitoring server.
   If Loki is the problem, every host alerts at once. Every host alerting at
   once *and* every Prometheus target down is the edge's forward chain
   instead: "Every Prometheus target is down and WireGuard looks fine".
2. On the host: `systemctl status fluent-bit`, `journalctl -u fluent-bit -n
   50`. `ConditionPathExists=/run/repose/host.env` unmet means the host never
   registered ("HostUnregistered"); the unit is `partOf`
   `repose-host-net.service`, so `systemctl restart repose-host-net` restarts
   it with freshly rendered addresses.
3. Buffer size: `du -sh /var/lib/fluent-bit/storage`. Approaching 1 GB is the
   deadline for fixing Loki before lines are dropped.
4. Wrong or missing Loki address: `grep LOKI /run/repose/host.env`. It
   comes from `loki_url` in `host.json`, which the api sends at
   registration from the `loki_url` setting. An **empty** `LOKI_HOST` breaks
   this alert's precondition: the unit refuses
   to start and says so (`systemctl status fluent-bit`), because no Loki
   has been recorded. Fix it centrally with `repose-admin edge loki
   http://<loki>:3100`; a host picks it up at its next `Rotate`, or
   immediately by editing `host.json` and `systemctl restart
   repose-host-net` (DECISIONS I-97).
5. Guests are unaffected throughout: nothing in a guest waits on log
   shipping.

## Guestd not ready

A guest is `starting` and never reaches `running`, or the api shows
`guestd_ok=false` from the first sample. guestd sends `Ready` only once sshd
is listening, so "not ready" means guestd did not start, or sshd did not.

**This is one of three sections for a guest that never became ready, and
the narrowest.** Start at "Guest not ready", which branches to this one
when the boot got as far as guestd, and to "hostd: guest never sends
Ready" when the hypervisor or its argv is the suspect.

1. Console log at `/var/lib/repose/guests/<id>/console.log`. The line to look
   for is guestd's own: `{"event":"ready","msg":"listening",...}` with
   `"transport":"vsock"`. If it is absent, guestd did not start; the lines
   above it say why (a missing `/run/repose`, a vsock device the runner did
   not attach).
2. If guestd is listening but no `Ready` followed, sshd is the one that did
   not come up: the same console log has sshd's error. The usual cause is
   sshd material that never arrived, so `/run/repose/ssh_host_ed25519_key` is
   missing; `repose-admin projects restart <id>` re-sends `CreateGuest`'s
   secrets.
3. From the host, talk to the guest directly, **on the host and not
   through `exec`**: `guestd call ping --cid <vsock cid>`. `repose-admin
   exec` cannot do this job at all -- it reaches the guest through guestd,
   the thing presumed down, and it is refused unless the project is
   `running`, which in this section it is not. A response
   means guestd is fine and the problem is on hostd's side of the vsock; no
   response with guestd listening means the CID is wrong in hostd's state.
4. The guest keeps running through all of this. A tenant with a certificate
   can still SSH in; sampling, secrets delivery and config
   apply stop.

## Freeze timeout

A snapshot failed with `freeze_timeout`, or the alert fired from a
`host_warning` of that kind.

1. guestd's watchdog did its job: it froze the root filesystem for a
   snapshot, no `Thaw` arrived within 10 seconds, and it thawed itself. The
   guest is *not* wedged; nothing needs to be unfrozen by hand.
2. The cause is on the host side: hostd died mid-snapshot, or the LVM
   snapshot took longer than the window. `journalctl -u hostd | grep
   snapshot` on the host gives which.
3. If the thin pool is near full, the LVM snapshot was the slow step: see
   "PoolFull" above, then `repose-admin projects snapshot <id>` again.
4. If it repeats for one project only, the guest's root filesystem has a
   writer that will not quiesce (a database in a container). Stop the guest
   and snapshot from stopped: `repose-admin projects stop <id>` (which
   does snapshot) and then `start`. **`projects restart` does not
   snapshot** -- it passes `snapshot: false` -- so it is the wrong command
   here, and the point of this step is to come away with a snapshot.
5. To confirm the guest is healthy afterwards:
   `repose-admin exec <id> -- true` and `df` inside. **Not
   `guestd call ping` through `exec`**: inside a guest that call defaults
   to the dev socket, which production guests do not have (guestd serves
   vsock only), so it fails on a perfectly healthy guest -- and the next
   move after a failed health check here is a stop. From the *host*,
   `guestd call ping --cid <vsock cid>` is the real probe.

## herdr_down

A `host_warning{kind="herdr_down"}` (DECISIONS I-507) names a guest whose
`project.json` says herdr, and whose herdr socket
(`/home/dev/.config/herdr/herdr.sock`) refused guestd, or answered a
protocol below 22, on two 5 s refreshes in a row. The machine runs; its
agents drop out of `signals.agents` until herdr answers again.

1. `repose-admin exec <id> -- systemctl --machine=dev@ --user is-active
   repose-herdr-server` says whether the server unit runs. Failed: the
   unit's journal (`journalctl --machine=dev@ --user -u
   repose-herdr-server`) has the reason.
2. Active, yet the warning repeats: the server answering is not the
   base's pinned herdr (a tenant's `herdr update` in the guest is the known
   way). The tenant fixes it inside the guest; nothing on the host needs
   changing.
3. A host on a hostd from before I-507 reports this kind as `guest_other`.

## Switch a host to main

Done from woker-1, in a clean checkout of the main commit being shipped
(the pushed `main`, or `integrated` for a host fix ahead of a release,
`docs/ops/RELEASE.md`), with the owner's word for this switch. Never from
kanali: it is a guest on the host being switched, and an ssh session that
dies mid-switch leaves the activation half done. `host-01` below is the
ssh block in "Operator machine"; check it first with `ssh host-01 true`.
The host only trusts signed paths, so the derivation is copied and built
there:

1. `drv=$(nix eval --raw ./nix#nixosConfigurations.host-01.config.system.build.toplevel.drvPath)`
2. `nix copy --derivation --to ssh-ng://host-01 "$drv"`
3. `out=$(ssh host-01 "nix build --no-link --print-out-paths '$drv^*'")`
4. Read `ssh host-01 nix store diff-closures /run/current-system $out` and
   `ssh host-01 $out/bin/switch-to-configuration dry-activate`: what
   restarts. A change to hostd alone restarts hostd; guests keep running.
5. `ssh host-01 "nix-env -p /nix/var/nix/profiles/system --set $out && systemd-run --unit=repose-switch --wait --collect $out/bin/switch-to-configuration switch"`,
   then `ssh host-01 journalctl -u repose-switch -o cat`. The switch runs
   as its own unit on the host, so it completes even if this ssh session
   drops; `systemctl status repose-switch` shows it while it runs. If the
   unit name is taken by a switch still running, wait for it.
6. Guests whose virtiofsd shares the whole host store (started before
   DECISIONS I-463) are restarted at the switch, after telling their users:
   `ssh host-01 hostd guests` lists them with `whole-store` in the STORE
   column, and each one gets `repose-admin projects restart <project id>`.
   Run `hostd guests` again until no line says `whole-store`; a reconcile
   logs `store_view_restart_needed` for any that was missed. The same
   restart moves a user's login share onto its own volume (I-464).

7. After a switch that changes the boot (DECISIONS I-643, I-649):
   - `systemctl is-active repose-guest-pool`, and its journal says
     `event=pool_already_active`: on a live host it does no dm work.
   - `vgs -o autoactivation vg-guests` prints nothing (disabled), and
     `grep auto_activation_volume_list /etc/lvm/lvm.conf` finds the line.
   - The next boot's initrd has no LVM:
     `i=$(readlink -f /nix/var/nix/profiles/system/initrd); (zstdcat "$i" || cat "$i") | cpio -t 2>/dev/null | grep -cE '69-dm-lvm.rules|bin/lvm$|bin/pvscan|bin/thin_check'`
     prints 0.
   - `cat /sys/block/nvme*n1/queue/io_timeout` shows 240000 (written at the
     switch by `repose-nvme-timeout`); the default boot entry in
     `/boot/loader/entries/` has `nvme_core.io_timeout=240`;
     `/etc/modprobe.d/nixos.conf` has `blacklist mana_ib`;
     `/boot/loader/loader.conf` has `timeout 10`.
   - `systemctl show 'guest@*' -p ExecStop` names
     `repose-guest-clean-stop` for every running guest: the switch's
     daemon-reload gave the clean stop to guests already running
     (DECISIONS I-650).

A push to main redeploys the api, which drops hostd's stream for a few
seconds; a stop or restore timed across a push looks slow.

## Console access (host and edge)

Root logs in on the Azure serial console only, with a password whose hash
is a file placed by hand, never in the repo (DECISIONS I-654). SSH never
takes a password (`PasswordAuthentication no`). Without the file root is
locked. The host and the edge each have their own password, kept in the
owner's password manager.

To set or change it, on the machine as root:

1. Make the hash on the laptop: `nix run nixpkgs#mkpasswd -- -m yescrypt`
   (it asks for the password).
2. `install -m 0400 /dev/stdin /var/lib/repose/root-console.hash`, paste
   the hash, then Ctrl-D.
3. `/run/current-system/activate` applies it now; every switch and boot
   reads it again. `getent shadow root | cut -c1-8` starts with `root:$y$`.
4. Log in once on the serial console (`az serial-console connect -g
   <resource group> -n <vm>`, or the portal's Serial console) to prove it.

Removing the file and running `/run/current-system/activate` locks root
again. At boot the systemd-boot menu waits 10 seconds on the serial
console, which is where the previous generation is picked when a new one
does not boot.

## Switch the edge

With the owner's word for this switch (`docs/ops/RELEASE.md`), from a
clean checkout of the pushed main commit:

1. `nix build ./nix#nixosConfigurations.edge.config.system.build.toplevel`
   builds here; then `NIX_SSHOPTS="-p 2222" nixos-rebuild dry-activate
   --flake ./nix#edge --target-host root@<edge ip>` says what it would
   restart, reload and start.
2. The same with `switch`.

What a switch does to users (DECISIONS I-470..I-472): `gateway` and
`wireguard-wg0` are reloaded, not restarted. The reload of `gateway` is a
handover: the new build takes port 22 and every new connection, and the
old process serves its open relays until each ends (at most 24 hours).
Nobody's terminal, editor or forward drops. Check it:

- `journalctl -u gateway -n 30` shows `handover starting`, `handed over`
  (with the new `pid`) and `gateway draining` with the old process's
  `relays`; `systemctl show -p MainPID gateway` is the new pid.
  `systemctl status gateway` lists both processes while the old one
  drains. systemd's line `Supervising process N which is not our child`
  is expected; it does notice that process ending (I-471).
- `wg show wg0 peers | wc -l` is the same before and after.
- `ssh -p 22 probe.nobody@ssh.repose.run` answers `certificate
  required`.

A failed handover fails the switch with the gateway's reason (`the
running gateway refused the handover and serves on: ...`); the old
gateway still serves. Fix the build and switch again, or restart (below).

Some changes need sessions to end, which drops every one of them (users' `run`,
`attach`, `open` and editors reconnect, I-469):

- **The first switch onto I-471.** The running gateway has no control
  socket, so the reload fails (`no gateway answers on
  /run/repose-gateway/control.sock`), and the new `gateway-ssh.socket`
  cannot bind 22 while the old gateway holds it. Announce it, then
  `systemctl stop gateway && systemctl start gateway-ssh.socket gateway`.
  Every later switch is a handover.
- **A fix in relay code that open connections must get.** A handover
  leaves them on the old code. `systemctl restart gateway`; connections
  made during the restart wait in the socket and are served.
- **A change to `gateway-ssh.socket`** (its port, backlog). A switch never
  restarts a socket unit: `systemctl restart gateway-ssh.socket gateway`.
- **A change to the gateway's sandbox** (`DynamicUser`, capabilities,
  paths): a handover starts the new build inside the old process's
  sandbox. `systemctl restart gateway`.
- **A `StateDirectory` or `RuntimeDirectory` added to the unit.** systemd
  makes those directories when the unit starts, and a handover does not
  start the unit: the new build runs inside the old process's sandbox,
  which has no mount for the new path. Observed 2026-11-11 07:18:57Z on
  the first switch carrying `StateDirectory=repose-gateway` (the webhook
  listener's ACME cache, I-1110). The handover itself succeeded, and the
  handed-over process then logged `webhook certificate cache unusable
  ... mkdir /var/lib/repose-gateway: file exists` — under `DynamicUser`
  that path is a symlink into `/var/lib/private/`, which the old
  sandbox cannot enter — so `hooks.repose.run` served no certificate.
  `systemctl restart gateway` at 07:20, with 0 relays open, fixed it.
  Check after the switch: `journalctl -u gateway | grep acme_cache`
  prints nothing, and `ls /var/lib/private/repose-gateway/acme` lists the
  webhook name's certificate.
- **wg0's address or key file path removed or changed.** The reload adds
  a new address beside the old and never removes one:
  `systemctl restart wireguard-wg0 wgsync` (wgsync re-adds host peers at
  once on its start, otherwise within 30 s).
- **A kernel update** needs a reboot, which ends every connection until
  the edge is back (about a minute). Announce it and pick a quiet hour;
  the edge is one VM (I-473).

## Move the gateway to another name

The name users reach the gateway by is the api's `GATEWAY_HOST`: it is
what the CLI writes into `~/.ssh/repose/config` and what it dials. The
gateway's SSH host certificate must list every name in use, or ssh
refuses the connection it was just told to make. On 2026-11-11 at 07:22Z,
with `GATEWAY_HOST=ssh.repose.run` live and a certificate still naming
only `ssh.repose.herakraft.co`, every CLI connection failed with
`Certificate invalid: name is not a listed principal` and then `Host key
verification failed`.

1. Point the new name's DNS at the edge, and leave the old name
   answering until nobody's `~/.ssh/repose` still carries it.
2. Set `GATEWAY_HOST` in the api's environment and restart the api
   (`ops/coolify/api.env.example`).
3. Derive the gateway's public key, **on the edge**. The private key is
   `/var/lib/repose/edge/ssh_host_ed25519_key`, 0640 `root:repose-edge`,
   and `ssh-keygen -y` refuses a key a group can read, so work from a
   0600 copy and delete it:

   ```
   install -m 0600 /var/lib/repose/edge/ssh_host_ed25519_key /root/hk
   ssh-keygen -y -f /root/hk > /root/hk.pub && rm /root/hk
   ```
4. Sign a certificate carrying **every** name, old, new and the edge's
   address, in the api container on the control VM. That image has no
   shell, so there is nothing in it to read a file you copied in; feed
   the public key through stdin instead:

   ```
   docker exec -i <api container> repose-admin ca sign-host \
     --principal ssh.repose.run,ssh.repose.herakraft.co,<edge ip> \
     --pubkey /dev/stdin < hk.pub
   ```

   It prints one certificate line. Write it to
   `/var/lib/repose/edge/ssh_host_ed25519_key-cert.pub` on the edge,
   0640 `root:repose-edge`, beside the key.
5. `systemctl reload gateway` on the edge. That is a handover, so no
   session drops ("Switch the edge"). Check `ssh -p 22
   probe.nobody@<new name>` answers `certificate required`, and that
   `ssh-keygen -L -f /var/lib/repose/edge/ssh_host_ed25519_key-cert.pub`
   lists all the principals.
6. Tell users to delete `~/.ssh/repose/known_hosts` once. The CLI writes
   that file's `@cert-authority` line for the gateway name it knew, and
   rewrites it only when it fetches a new certificate, so a laptop with
   an unexpired one keeps the old name. The CLI says this itself when ssh
   fails, and the Troubleshooting page says it too
   (`apps/web/src/content/docs/troubleshooting.md`).

## Switch failed

`repose config apply` reported a failed revision, or a base bump left a
project on the old system.

1. The Nix output is stored with the revision: `repose-admin ops list
   --project <id>` then `ops log <op id>`. The tail of it is the reason; it
   is `switch-to-configuration`'s own output, verbatim.
2. The old system is still active and the guest is still running. This is
   switch-to-configuration's semantics and guestd relies on it: a failed
   switch changes nothing.
3. The common causes, in order: a systemd unit in the user's fragment that
   fails to start (the output names it), a store path missing from the share
   (guestd also sends `store_path_missing`; see "StoreFull" for why a path
   disappears, then `repose-admin projects restart <id>` to rebuild and
   re-register the GC root), and a closure that needs a reboot
   (`needs_reboot=true` is not a failure: the user is told to run `repose
   config apply --reboot` when their agent is idle).
4. To retry by hand once the fragment is fixed: `repose config apply` again.
   Nothing needs cleaning up first.

## RollupLag

The hourly usage rollup is more than 2 hours behind.

1. `journalctl` on the api container for `rollup_` events. A failing hour
   is retried; a poisoned row (a sample with a negative delta from a
   hostd restart) is skipped and logged with the project id.
2. `repose-admin billing rollup --hour <hour>` to re-run one hour.

## ApiErrors

One api route is answering 5xx for over 5 percent of its requests.

1. `{component="api"} | json | status >= 500` in Loki has the route and the
   `request_id`; the same `request_id` in the op's log line carries the
   phase.
2. `/healthz` at 503 is not the route: it is Postgres unreachable or a
   migration still pending, and every other route fails with it. Check the
   Coolify VM's Postgres first (`ApiDown` fires beside it when the process
   is gone).
3. One route alone, with the rest healthy, is that route's handler. Create,
   start and restore go through the ops engine, so `repose-admin ops list
   --state error` names the phase.
4. The threshold is a share, so at launch volume a single failed request can
   pass it. Raise it to 0.2 once the fleet does over ten requests a second,
   not before: a quiet system's errors are the ones worth reading.

## OpsFailing

An op finished in `error`: a machine a user asked for and did not get.

1. `repose-admin ops list --state error`, then `repose-admin ops log <op
   id>` for the full output (build output is in `build_logs`, not Loki).
2. The op's error names the phase. A create that failed after `CreateGuest`
   has a volume and a reservation behind it; the destroy path reclaims
   both, and `repose-admin ops list --state done` shows it ran (`ops list` has no `--kind`; it takes `--project`, `--host` and `--state`).
3. A build failure is the tenant's configuration, not the fleet: the op's
   log has the Nix error and the user sees the same sentence.
4. Every kind failing at once is the host: check `HostdDown` and
   `repose_host_stream_connected`.

## ScheduleRefused

The fleet refused to place a guest. The subscription holds its memory and
the user cannot start a machine.

1. `repose-admin seats` says which ceiling the fleet is against: the usable
   8 GB blocks its hosts' memory divides into, or the seats their physical
   cores can serve (DECISIONS I-739, I-784).
2. `no_capacity` is memory and `no_cpu` is cores, and they are bought
   differently (I-736): memory wants a larger host, cores want another one.
   The Host capacity dashboard says which host is full.
3. `error` is neither: placement itself failed. The api logged
   `schedule_fail` with `reason="error"` and the api's own error.
4. The apply that adds a host is the owner's (`docs/ops/RELEASE.md`). Until
   it runs, `repose-admin hosts list` may show a drained host that can be
   undrained instead.

## GatewayDialFailing

The gateway cannot reach guest sshd. A user's `repose attach` fails with a
healthy guest behind it.

0. If a user quoted the refusal they read, "Gateway relay failures" maps
   that exact message to its cause; this section is for the dial failing
   with nothing to quote.
1. `{component="gateway"} | json | event="dial_fail"` names the project.
2. Every project at once is the path, not the guests: check
   `repose_gateway_wgsync_peers` against the running guests and
   `repose_gateway_wgsync_errors_total`. A host whose tunnel dropped takes
   all of its guests with it, and that is "HostWgDown" — the host itself
   will still be heartbeating and still look `ready` to the api. The
   expression behind this alert is a fleet-wide `sum()` and carries no
   `host_id`, so it cannot tell you which host: group the `dial_fail`
   lines of step 1 by project and map them to hosts with
   `repose-admin projects list --host <name>`.
3. One project is its sshd: `repose-admin exec <id> -- systemctl status
   sshd` (audited), and the guest's console in Loki
   (`{component="console", guest_id="<id>"}`).
4. The counter carries no reason by design; the log line is the reason.

## SnapshotFailing

A snapshot failed on a host. A stop with no snapshot leaves the work only
on the volume, and a destroy after it loses the work.

1. `{component="hostd"} | json | event="snapshot"` has the guest and the
   code. `repose-admin ops list --project <id>` has the op the api asked
   for.
2. `SnapshotStale` is the slow half of the same signal and reads the api's
   backstop gauge, which is refreshed hourly; this rule reads
   the histogram the failing path observes, so it fires first. Both firing
   is one incident.
3. Blob upload failures leave the thin snapshot on the host: `lvs
   vg-guests` shows it and the next attempt reuses the name. A full pool is
   `PoolHigh`.
4. Repeated failures on one host with the rest healthy: check the host's
   Key Vault reachability (`repose_api_keyvault_errors_total` is the api's
   view, not hostd's) and its blob credentials.

## BillingWebhookErrors

A Polar delivery arrived, was trusted, and could not be applied. Polar
believes in a subscription the api does not.

1. `{component="api"} | json | event="webhook_received" | result="error"`
   has the event kind. The body is never logged.
2. Polar's dashboard holds the truth. Compare it with `repose-admin billing
   show <handle>` and fix the subscriptions row by hand if it is behind;
   Polar can also redeliver the event from its dashboard, which is the
   first thing to try because the handler is idempotent.
3. This rule is absolute and will not clear by itself: the first error of a
   kind arrives as a new series at 1, which `increase()` can read as no
   rise, so the expression counts the total. When the account is
   reconciled, silence it with a reason, in Grafana's Alerting -> Silences:
   matcher `alertname=BillingWebhookErrors`, 720 h, comment "reconciled
   <handle> 2026-10-19". A silence with no comment is deleted nightly.
4. `BillingWebhookRejected` is the other failure: the signing secret and
   the endpoint have drifted and nothing is applied at all.

## BillingGap

A running project went unsampled, so `usage_hours` has a hole in the hour
invoices are built from. The account is under-billed for it and an abuser
would be invisible in it.

1. `{component="api"} | json | event="billing_gap"` names the project and
   the hour.
2. One project: its guestd. `repose_host_guestd_lost` on its host and the
   guest's console say whether the guest lost the vsock connection.
3. Every project on one host: the host's sample stream.
   `repose_host_stream_connected` and `repose_host_samples_dropped_total`,
   then `journalctl -u hostd`.
4. The hour cannot be recovered: samples are what the rollup reads and a
   minute with no sample is gone. `repose-admin billing rollup --hour
   <hour>` re-runs the arithmetic over whatever samples exist, which is how
   a late-arriving sample is picked up.

## ControlDiskFull

The control VM's disk is over 85 percent full. Postgres is on it.

1. `ssh` to the control VM and `df -h`. Three things fill it: Docker
   images and build cache, Postgres, and Coolify's own logs.
2. `docker system prune -a --filter "until=168h"` is the usual answer and
   is safe: Coolify pulls what it needs on the next deploy.
3. Postgres growing is the sample tables. The api calls
   `repose_partitions_maintain()` hourly and drops partitions past the 90
   and 30 day retention; if the disk is filling with them,
   `PartitionDropFail` is firing too and that heading is the one to follow.
   `select * from repose_partitions_maintain();` runs it by hand.
4. Do not let this reach 100 percent. Postgres stops accepting writes, so
   every create, every sample and the hourly rollup fail at once, and the
   api answers 503 on `/healthz` with no host alert to explain it.

## PartitionDropFail

The hourly `repose_partitions_maintain()` is failing: `meter_samples` and
`proc_samples` keep partitions past their 90 and 30 day retention, so
Postgres grows. Nothing else breaks and no data is lost
(docs/workstreams/10-observability.md §6).

1. The api's log says why: `{component="api"} | json | event="partition_drop_fail"`.
2. By hand, as the api's role: `select * from repose_partitions_maintain();`
   It prints one row per create and drop. A permission error means the role
   cannot `drop table`; a lock timeout means something is reading a partition
   it wants to drop, and the next hour will get it.
3. Space now, if that is the pressure:
   `select relname, pg_size_pretty(pg_total_relation_size(oid)) from pg_class
   where relname like 'proc_samples_%' order by relname;` then
   `drop table proc_samples_YYYYMM` for a month wholly past retention.
4. If the *create* half failed, inserts for the new month will fail at 00:00
   on the first: `select repose_partition_create('meter_samples',
   date_trunc('month', now())::date);` is the fix, and hostd's sample buffer
   holds what did not land (workstream 03).

## HostUnregistered

The api has had a host row in `registering` for 30 minutes: the row
`repose-admin hosts add` created when it minted the join token, and no
hostd has presented that token. `repose-admin hosts list` shows it as
`registering` with no heartbeat.

This is the one host failure nothing else can see. Every other per-host
alert reads the host's own exporters, and a host that never arrived has
none, so before this rule a created host was indistinguishable from no
host at all: host-02 sat created and unregistered for 16 h 56 m on
2026-10-26 and the owner heard of it from an unrelated outage.

Start with the apply, because the most likely answer is that it never
finished: a `make apply` whose install step is still running, or hung, is
this alert with nothing wrong on the host at all. A token minted for an
install nobody has run yet is the same thing: silence it until the apply
(Grafana, Alerting -> Silences: `alertname=HostUnregistered`,
`host_id=<name>`, 24 h, comment "host-02 install scheduled for <date>").
Otherwise:

1. `ssh -J root@<edge ip>:2222 root@<private ip>`: `journalctl -u hostd`.
   `token_expired` or `token_used`: mint a new one (`repose-admin hosts
   add --name <name> --reissue`), put it in `infra/azure/prod/prod.local.tfvars` and
   `make -C infra apply ENV=prod` (only the token-delivery step re-runs), or
   by hand `install -d -m 0755 /run/repose && umask 077 && cat >
   /run/repose/join-token` and `systemctl restart hostd`. The token is never
   passed as a command-line argument, so it does not land in a shell history
   or an apply log.
2. `kvm_missing`: the VM was created without `security_type = Standard`.
   Destroy and recreate; there is no in-place fix. The apply should not have
   got this far: the host module's post-install check fails when `/dev/kvm`
   is missing, and the tfsec rule REPOSE-VM-001 fails the build when Secure
   Boot is set.
3. `pool_missing`: the data disk is not attached or `disko` did not run.
   `lsblk` and `ls -l /dev/disk/azure/scsi1/lun10`; re-run nixos-anywhere if
   the layout is missing.
4. A journal with hostd running, no registration attempt and no api
   address in its configuration: the host installed the generic `host`
   configuration because its name is missing from `host_flake_attrs` in
   `prod.tfvars`. That configuration knows no api address, CA, Blob
   account or park vault, so the host comes up healthy and never
   registers, and nothing says why. The tell is `hostname`: the generic
   configuration sets `repose-host`, not the host's own name. Add
   `<name> = "<name>"` to `host_flake_attrs`, check that
   `nix/hosts/<name>.nix` and
   `nixosConfigurations.<name>` exist in the checkout the apply runs
   from (nixos-anywhere installs from `flake_path` on that machine, not
   from git), then switch the host (RUNBOOK "Switch a host to main") or
   re-run the install as in step 5.
5. Nothing in the journal at all and SSH refused: the install may have
   stopped mid-kexec. `az vm boot-diagnostics get-boot-log --name <host> -g
   repose-prod` shows the serial console; `make -C infra apply ENV=prod`
   after `tofu -chdir=infra/azure/prod taint
   'module.environment.module.host["<host>"].module.install.terraform_data.install'`
   retries the install from the image. The data disk is a separate resource
   with `prevent_destroy`, so it is not touched.

## PoolHigh

The thin pool is over 70 percent used (data, or `host_warning{kind=
"pool_high"}` from hostd, which counts metadata too) for 15 minutes. The
api places no new project on the host from here: a create, or a restore
or fork as a new project, goes to another host or, on a one-host fleet,
fails with code `capacity` (`no host with capacity`; DECISIONS I-586). Projects already on the host keep starting, stopping and
restoring in place. The 30 percent left is room for those guests to grow
into: plans count what volumes hold (I-585), so the volumes' sizes sum
past the pool by design.

Why 70: the next thresholds are 80 (lvm autoextends the pool once, by 5
percent of its size into the VG's 5 percent headroom; I-643), 85 (hostd refuses
creates, restores and grows), 90 (`PoolFull` pages) and 95 (hostd
refuses starts). Growing the data disk takes a human an hour or two, and
the 15 percent between 70 and 85 is 300 GB of a 2 TB pool (71 GB of
host-01's 476 GiB). One `large` guest writes at most 120 MB/s (I-450),
about 40 minutes for 300 GB; several writing flat out take less, which
is why `PoolFull` pages at 90.

1. `lvs vg-guests` on the host: data and metadata percent, and whether
   `thin` still has room to grow (`vgs vg-guests` free space).
2. Grow the disk now: raise `data_disk_gb` in that host's `host_shapes`
   entry in `prod.tfvars` and apply (online for Premium SSD v2; the
   fleet-wide `host_data_disk_gb` would grow every host's disk). Then on
   the host, the partition before the PV — the PV is GPT partition 1
   sized at 100 percent of the disk at install, so `pvresize` on its own
   does nothing: the five commands in `PoolFull` step 3, ending
   `lvextend -l +95%FREE vg-guests/thin`. The next heartbeat carries the
   new size and placement opens again below 70.
3. `repose-admin projects list --host host-NN --sort disk` for who holds
   it. If a second host exists and the grow must wait, nothing else is
   needed: new projects already go elsewhere.

## PoolMetadataHigh

The thin pool's metadata is over 80 percent (`repose_lvm_pool_metadata_
percent` from the textfile collector). Metadata maps every allocated
block; running out fails every volume's writes as data running out does,
and it can fill before the data does. hostd's 85 and 95 percent refusals count
metadata as they count data (I-586).

1. `lvs -a -o lv_name,lv_size,metadata_percent vg-guests` and `vgs
   vg-guests` for free space.
2. `lvextend --poolmetadatasize +1G vg-guests/thin` (online). Without VG
   room, grow the data disk first ("PoolHigh" step 2).

## StoreHigh

`host_warning{kind="store_high"}` from hostd; the root filesystem is over
80 percent, almost always `/nix/store`. `nix.settings.min-free` (50 GB)
already triggers GC of unrooted paths during builds and hostd refuses
`Build` with `insufficient_capacity: host store full` at this point.

1. `nix-collect-garbage` on the host now (the weekly timer keeps 14 days).
   hostd's GC roots under `/nix/var/nix/gcroots/repose/` protect every
   guest's closure and the last three revisions per project; everything
   else goes.
2. Still high: `nix path-info -S --all | sort -k2 -n | tail` for the
   biggest closures and `repose-admin projects list --host host-NN --sort
   closure`; a tenant near the 20 GB closure cap on a small host is the
   usual cause. See "StoreFull" for the 85 percent alert.

## Host never configured its bridge (registration ran, br-guests has no address)

`hostd status` says registered and `stream_connected`, but `ip addr show
br-guests` has no `10.64.x.1` address, `/run/repose/host.env` is missing,
and node_exporter or Fluent Bit are inactive. `repose-host-net` renders
those from `host.json` and is restarted by `repose-register.service`'s
ExecStartPost; when the unit failed for any reason other than the token
(seen 2026-09-20: it exited 2 on an unknown flag, DECISIONS I-40) hostd
registered by itself and nothing restarted the renderer.

1. `journalctl -u repose-register -u repose-host-net` for the cause.
2. `systemctl restart repose-host-net.service`; then `ip -br addr show
   br-guests` shows the `.1/22` address and `cat /run/repose/host.env` has
   `HOST_ID` and `GUEST_CIDR`.
3. hostd restarts `repose-host-net` itself after a self-registration since
   I-40, so on a current host this entry means the renderer itself failed.

## Store writes fail with `Read-only file system` on `/nix/store/.links`

`nix copy` to the host, hostd's `Build`, or `nix-store --optimise` fail with
`creating hard link ... /nix/store/.links/...: Read-only file system`, while
`/nix/store` itself is the usual read-only bind. `findmnt /nix/store/.links`
shows the `repose-links-mask` tmpfs: the mask `repose-store-export.service`
puts over `/run/repose/store-export/.links` propagated back to the store
because the bind shared `/`'s peer group (DECISIONS I-61, fixed by making
the export mount private). On a host built before the fix:
`umount /nix/store/.links`, and confirm
`ls -A /run/repose/store-export/.links` is still empty.

## HostWgDown

The edge cannot reach a host's guests: `wg show` on the edge shows no
recent handshake for the host's peer, `dial_fail` in gateway logs for its
guests, alert `HostWgDown` (DECISIONS I-1070). hostd's gRPC stream goes
over the provider NIC, so the api still sees the host as `ready` — and it
is right. That is this page's whole shape: the host is healthy and only
the tunnel is not, so `HostdDown` and `HostScrapeDown` fire beside this
and both name hostd, which is fine throughout. Believe this one.

While it lasts the guests keep running and nothing reaches them: no
`repose ssh`, `run`, `attach` or `open`, no metrics, no logs, and no
operator ssh to the host either, because `repose-host-net` binds sshd to
the WireGuard address and nothing else.

0. **The host may already be repairing it.** `repose-wg-watchdog`
   rebinds the host's WireGuard socket once it has sent for 180 s and
   heard nothing (DECISIONS I-1068), which fixes the case where the
   five-tuple is what broke: a stale NAT mapping, a blackholed flow.
   `repose_host_wg_rebinds_total` on the host's node_exporter, or
   `journalctl -u repose-wg-watchdog`. **The counter climbing while the
   tunnel stays down is the useful reading** — it says the cause is not
   the five-tuple, so do not wait for another rebind, go to step 2.
1. **From the edge, is the host reachable at all?** Hosts and the edge
   share one VNet, so the edge reaches a host's private address even with
   the tunnel dead: `ping -c3 <host private ip>` (`az vm list -d`, or
   `make -C infra output ENV=prod`). It answers: the host is alive, this
   page. It does not: "HostUnreachable" step 1. Port 22 on that private
   address refuses by design, sshd being on the WireGuard address.
2. On the host: `systemctl status wg-quick-wg0`, `wg show wg0`.
   `ConditionPathExists=/run/repose/wg0.conf` unmet means the host never
   registered: "HostUnregistered". Getting a shell is the hard part, and
   the ways in, in the order that works: ssh is out, the tunnel being
   what is broken; Azure Run Command is disabled on hosts
   (`Extensions.Enabled=n`); the serial console needs root's console
   password, a file placed by hand that **may never have been placed on
   this host** (DECISIONS I-654 and "Console access" below — on
   2026-11-10 host-02 had none, which is what left a VM restart as the
   only option).
3. `journalctl -u repose-host-net`: the render from `host.json` failed
   (malformed `host.json` after a bad rotation) or the endpoint did not
   resolve at boot. `systemctl restart repose-host-net` re-renders and
   restarts wg0, sshd, node_exporter and Fluent Bit; it rebinds the
   socket on the way, so it is also the heavy version of step 0.
4. Keys do not match: `repose-admin hosts rotate-wg host-NN` stores a new
   public key and **prints the private key for you to install in
   `host.json` on the host by hand** — the api never holds it — followed
   by `systemctl restart repose-host-net`. **Do not run it while the
   tunnel is what is broken.** The edge's `wgsync` takes the new public
   key within 30 s, so from that moment the edge expects a key the host
   has not got, and a one-way tunnel becomes a completely dead one with
   no way in to finish the job.
5. Handshake fine but no route: on the edge `ip route | grep <guest cidr>`;
   `wgsync` adds it from `/internal/hosts`.
6. If no shell can be had, the last lever is `az vm restart -g
   repose-prod -n <host>`. Guests keep their memory across it when the
   park is on and fits, they restart themselves (DECISIONS I-645), and
   `host_id=<name>` wants silencing first. Read "Host rebooted" before
   using it, not after.

## Host rebooted

Every guest on the host stopped with it. hostd's first start in the new
boot marks each guest that was running or starting (`guest_interrupted`,
with the new `boot_id`), and the api starts those again from the
`Hello`, three per host per minute, within 6 hours of the restart, and
tells each user once (DECISIONS I-645). A kernel oops now reboots the
host: `panic_on_oops=1` and `panic=30` (DECISIONS I-984). Until
2026-11-02 `panic=` was unset on purpose and a stuck host was restarted
from the Azure portal, which is what host-02 needed after it ran 3 h 48 m
tainted and then killed init. A host that has oopsed is not stuck, it is
unreliable, and it is still serving tenants; 30 seconds is there so the
oops reaches Loki before the reboot. A host that is hung *without* having
oopsed still needs the portal, and that is the one case the old sentence
described correctly.

A graceful shutdown (Azure's heal, `systemctl reboot`) presses each
running guest's ACPI power button and gives it 20 seconds to power off,
so its last writes reach its disk (DECISIONS I-650);
`journalctl -b -1 -t repose-guest-clean-stop` lists each guest with
`guest_powered_off` or `guest_power_button_timeout`. A crash gets no
clean stop.

1. `journalctl -b -1 -p err` on the host for why. An OOM in the host
   itself means the `guests.slice` cap was wrong for the RAM: check
   `systemctl show guests.slice -p MemoryMax` against `free -b`.
2. Check that everything came back, unit by unit (a unit skipped on its
   condition is not "failed" and `systemctl --failed` does not list it):
   `systemctl is-active repose-guest-pool repose-cache-volume
   repose-npm-cache docker-registry hostd dm-event`, `nft list table inet
   repose`, `ip addr show br-guests`, `wg show wg0`,
   `systemctl list-units 'guest@*'`.
3. The pool (DECISIONS I-643): `journalctl -u repose-guest-pool -b` ends
   with `event=pool_monitored`; `lvs -o+seg_monitor vg-guests` shows the
   pool and every `g-*` volume active and the pool `monitored`;
   `curl -s 10.255.0.<host>:9101/metrics | grep repose_host_pool_available` is
   1. If not, `PoolUnavailable`: nothing is resumed while the pool is
   down.
4. hostd logged `host_boot` with the previous `prev_boot_id`, and a
   `guest_interrupted` line per guest it marked. `hostd guests --json`
   shows each mark until the guest runs again.
5. The api: Loki `{component="api"} | json | event="guest_resume"` shows
   each machine's row and outcome; `select outcome, count(*) from
   guest_resumes where boot_id = '<boot id>' group by 1` sums them. The
   ResumeStalled and ResumeNotStarted alerts cover what is left.
6. **To hold the resumes** (a guest that crashes its host on every boot,
   a reboot loop, a wave you want to stagger by hand), set
   `REPOSE_RESUME=off` on the `api-grpc` Coolify app, which runs the
   tick; setting it restarts that app. Rows then stay `pending` and are
   decided once it is unset again, inside the 6 hours.
7. If the reboot was for a kernel update it should have been a drain
   (`repose-admin hosts drain`, `nixos-rebuild boot`, reboot, undrain);
   an unplanned reboot with tenants on the host is an incident line in
   `docs/incidents/`.

**A planned restart of a host with the park on pages unless it is
silenced.** The host answers for the whole park (hostd and the pool
stop *after* the park unit), so the silence it needs covers the
power-off, the boot and the restore: about a minute plus the images'
read, under 6 minutes on host-01 and bounded by the unpark's window
(DECISIONS I-796). The api marks the host unreachable 90 s after hostd
stops, so `HostUnreachable` (2m) and `HostdDown` (3m) both page in that
window. Silence them in Grafana for the host before the restart
(Alerting -> Silences, matcher `host_id=<name>`), and
the park itself holds the shutdown for as long as it takes, up to
`repose.host.park.deadline`: `az vm restart` waits that out too.

**On a host bigger than host-01 the park does not save all of its
memory.** What it saves is `writeRateMBs` times `deadline`, and the
deadline is capped at 300 s (`nix/hosts/park.nix`); snapshots are
admitted while they fit in that, and the guests that do not fit are
stopped by the shutdown and lose what they were running
(`GuestNotParked` counts them). At host-01's measured 400 MB/s the
240 s default is 96 GB and the 300 s cap 120 GB; the data disk's
provisioned 600 MB/s would be 180 GB at the cap. host-01 holds at most
56 GB of guest memory (64 GB less its 8 GB reserve), so it has never met
this. **host-02 holds up to
192 GB** (24 seats of 8 GB), so a restart of a full host-02 saves some
guests' memory and loses the rest. Measure its own rate ("Guest park"
step 3) rather than trusting the 400 it inherited, and know that the
only lever that raises the ceiling is the disk's provisioned MB/s, which
is billed. Before a planned restart of a loaded host, either stop or
move the guests you are not prepared to lose, or accept the arithmetic.

## Guest park

With `repose.host.park.enable` a host parks its running guests to an
encrypted memory image when it shuts down and restores them at hostd's
next start (DECISIONS I-652, I-653). Off by default; turned on for
host-stg-01, and for host-01 since 2026-10-12 (I-686).

**The unpark is also the host's blind window, and it looks exactly like a
dead host.** `Reconcile` -- which runs `UnparkAll` -- sits ahead of every
listener in hostd's start, so until it returns there is no api stream, no
metrics to scrape and no control socket. Expect, after a host reboot with
parked guests: the api reporting the host `unreachable`, `HostUnreachable`
and `HostScrapeDown` arming, and `hostd guests` answering that there is no
control socket. host-02 on 2026-11-02 was `active` at 21:32:53 and
listening at 21:36:09 -- 3m16s for two guests and 15.6 GB, and the window
grows with the memory an unpark reads back, so a full host's is minutes
longer (DECISIONS I-990).

What tells you a starting hostd from a dead one, in order: `systemctl
is-active hostd` (an unparking hostd is `active`), then `journalctl -u hostd
-b` for `parked guests restored`, which is the line that precedes the
listeners. Do **not** read "no control socket" as hostd being down, and do
not restart hostd to fix it -- that discards the images it is in the
middle of reading, and every guest in them comes back cold.

This is not the idle pause, which shares the user's word for it. A guest
the idle pause left resting (I-824) is already paused, so the park
snapshots it as it is and the unpark resumes it and clears its marker: a
host restart brings every guest back awake, and
`repose_host_guests_resting` reads 0 until the rule rests them again.

Turning it on for a host:
1. tofu: set `park_keyvault_name` for the environment and apply (a Key
   Vault with the `freeze-wrap` key; the host identity gets Get and
   UnwrapKey). `tofu output park_keyvault` gives the URL.
2. The host's nix config: `repose.host.park.enable = true;`
   `repose.host.park.keyVaultUrl = "<vault_uri>";` (keyName defaults to
   `freeze-wrap`). Switch (RUNBOOK "Switch a host to main"). The journal
   shows `image key fetched; guests can be parked` (event `guest_park`); until
   it does, a shutdown parks nothing.
3. `repose.host.park.writeRateMBs`: it decides whether a guest's
   snapshot is started at all, and the default (100) is a floor for a
   host nobody has measured, not a safe guess -- understating the rate is
   what skips a guest and loses what it was running (I-796). An image is
   a thin volume in `vg-guests`, so measure the pool's disk, never the
   root filesystem, and only when the pool is not near its threshold
   (PoolHigh):
   `lvcreate -V 8G -T vg-guests/thin -n rate-test -y`,
   `dd if=/dev/zero of=/dev/vg-guests/rate-test bs=1M count=2048
   oflag=direct`, `lvremove -y vg-guests/rate-test`. Round the
   single-stream figure down. host-01 measured 450 and 460 MB/s this way
   on 2026-10-18, and 456 MB/s for 8 GiB in one go, so it is sustained
   and not a burst (197 MB/s each with four at once, so 786 MB/s
   together, and 484 MB/s reading back); it is set to 400. Its *root*
   disk does 126 MB/s, which is where an earlier figure came from and is
   not where any image goes.
4. Guests get free page reporting at their next start; running ones are
   parked without it (bigger images).
5. Add the user docs the I-652 entry lists in the same commit.

Checks:
- `hostd park` parks every running guest now and prints each one's
  outcome, time and image size; `hostd unpark` brings them back. Use it on a
  canary before trusting a reboot, or before a planned window.
- After a reboot: `journalctl -u hostd -b | grep -E '"event":"(guest_unpark|park_discard)"'`.
  `guest restored from its parked image` with `duration_ms` and
  `parked_s` per guest, and a `restore phases` line beside it
  (`net_ms`, `virtiofsd_ms`, `store_view_ms`, `image_ms`, `resume_ms`,
  `guestd_ms`) saying which part of a slow restore was slow; `parked image discarded` with a fixed `reason`
  for each one that started cold instead (closure changed, volume changed,
  key unavailable, restore failed, ...). Those go on as after any reboot
  ("Host rebooted").
- Shutdown side: `journalctl -b -1 -u repose-guest-park -u hostd | grep
  '"event":"guest_park"'`: `guests parked` with `parked`, `skipped`,
  `guests` and `duration_ms`. A guest left out (`skipped`: deadline
  passed, its snapshot would outlast the deadline, or the pool had no
  room) was stopped by the shutdown as before and lost everything it was
  running; each one is an Error line and a count in
  `repose_host_guest_park_skipped_total`, which GuestNotParked
  alerts on (DECISIONS I-796). The park unit holds the shutdown for at
  most `deadline` plus 150 s, which is 390 s at the default deadline of
  240 (`TimeoutStopSec = deadline + 150`, `nix/hosts/park.nix`). 400 is
  `writeRateMBs`, a different number; the deadline is capped at 300, so
  the ceiling is 450 s and no configuration reaches 550.
- A guest still paused after a park that did not finish (hostd killed
  mid-park, or `park failed and the guest did not resume` in the
  journal): the image and its `writing` record are kept; `hostd unpark`, or
  hostd's next start, resumes the guest and then removes them. hostd
  killed after a guest's snapshot, with its hypervisor already stopped,
  leaves a `written` record: the next start finishes the park and
  restores the guest (`park finished after hostd restarted`). A paused
  VM found at the start is snapshotted again and restored rather than
  resumed (`paused guest parked again after hostd restarted`): a VM
  resumed after a snapshot loses its virtio-fs. If a guest was resumed
  anyway (`guest resumed after a park that did not finish`) and its
  commands hang, `hostd park` then `hostd unpark` brings it back.
- Never run `nix-store --optimise` on a host with running guests: it
  replaces store files the guests have open, and their next restore
  fails (`Migration source has lost inode` in the virtiofsd journal);
  they start cold instead (DECISIONS I-652).
- Image size: an image holds the guest's memory compressed (btrfs with
  `compress-force=zstd:1` above the dm-crypt, I-685), about a fifth of it
  for real work and never more than it. `lvs vg-guests -o lv_name,data_percent
  | grep frz-` is the share of a volume (class RAM + 1536 MiB) actually on
  disk: single figures are normal, and a volume near 100 percent is a
  guest whose memory is incompressible. Four loaded guests on host-01's
  disk restore in about 6 s rather than 27 (docs/research/
  freeze-fast-restore.md).
- Leftovers: `lvs vg-guests | grep frz-` and `ls /var/lib/repose/hostd/freeze`
  are empty once hostd has started; it removes any image it cannot
  restore. `dmsetup ls | grep repose-frz` is empty except during a park
  or restore.

Key Vault unreachable at start: hostd unwraps every image's key at once
and waits up to 90 s in all (not per image), then those guests start
cold. Hello, and the cold starts after it, wait that long. Whatever has
not begun restoring 90 + 180 s after the start is discarded and starts
cold too. Nothing to do but find out why the host cannot
reach the vault (`curl -sS -H Metadata:true
'http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https://vault.azure.net'`
should return a token).

Scheduled Events (`repose.host.park.scheduledEvents`): while it is on,
Azure holds every reboot of the VM, an operator's `az vm restart`
included, until hostd approves it (it parks first, then approves) or 15
minutes pass. If hostd or the network is down, the wait is the full 15
minutes: use `az vm deallocate` then `az vm start`, which the listener
does not hold, or turn the option off and wait 24 h for Azure to stop
holding events.

## Browser tools on a machine refuse every connection

A tenant reports that `playwright` and `chrome-devtools` fail with a
connection error on every call, while `repose open --desktop` shows the
browser fine or an empty desktop.

1. The machine's DevTools endpoint may be left bridged to a laptop that is
   gone (`repose browser bridge`, I-296): on the guest,
   `repose-guest-profile browser bridge status` prints `on` and `ss -ltn
   sport = :9226` shows no listener. The desktop idle check switches it
   back within a minute on its own; `repose-browser-bridge off` does it
   now. Both are logged in `journalctl -u repose-desktop-idle-check`.
2. If it prints `off` and 9224 still refuses, `systemctl status
   repose-browser.socket repose-browser-proxy.service repose-browser.service`:
   the socket must be listening; the browser's own failures are in
   `journalctl -u repose-browser.service` (an OOM kill of the whole
   browser rather than a renderer means the slice limit, I-246).
   `repose-browser-proxy.service` is inactive whenever no DevTools
   connection is open, which is normal: it exits ten seconds after its
   last one and the socket starts it again (I-1122).

## A browser on a machine keeps stopping, or one a tenant started is gone

The agents' browser stops after 10 minutes with no DevTools command and
no viewer once every agent is `idle` or `needs_input`, 30 while one
works, and guestd stops a stray headless browser (I-1122, I-1124). Both
can read to a tenant as "my browser disappeared".

1. **The agents' browser.** `stat -c '%n %y' /run/repose/desktop/last-cdp
   /run/repose/desktop/last-client /run/repose/desktop/last-agent-working`
   on the guest gives the three times the rule reads, and
   `journalctl -u repose-desktop-idle-check` the passes. A browser that
   stops while a tool is using it means the tool's commands are not
   reaching 9225 as the check sees them: check `ss -tni state established
   '( sport = :9225 )'` for a `bytes_received` that moves between two
   calls. A tenant who wants a browser that never stops runs their own
   on 9222, which repose never touches.
2. **A stray.** `journalctl -u guestd --grep 'stray browser'` names each
   one by process name, pid, how long it ran and its CPU seconds. A
   browser is stopped only with its launcher gone, nothing connected,
   and the machine quiet for ten minutes; if the line names one the
   tenant wanted, tell them to keep the launching process alive, or
   something connected to it, and record the case: the five conditions
   are meant to make this impossible. A unit of the tenant's own is not
   an answer for Chromium, which moves itself into
   `app-org.chromium.Chromium-<pid>.scope` whatever unit it starts in
   (I-1124).
3. The rule runs in guestd, so a machine on a base older than this one
   has neither behaviour; `cat /etc/repose/base-version` says which.

## Guest unresponsive

A tenant reports `repose attach` hangs, or `Freeze` times out.

1. `repose-admin projects show`: state and last signals. `guestd_ok=false`
   means "GuestdLost" above.
2. `repose-admin exec <id> -- uptime` (goes through vsock; if it works,
   the guest is fine and the problem is the gateway or the tenant's
   certificate). From the host itself, `guestd call ping --cid <vsock cid>`
   asks guestd directly, without the api in the path.
3. Console log for kernel panics or OOM. A panic leaves CH running with a
   dead guest: `repose-admin projects restart`.

## Guest not ready

hostd reports `guest did not become ready` (no `Ready` from guestd within
120 s of start), or the api shows a project `starting` for minutes.

**Start here for any "never became ready", then branch.** Two narrower
sections continue it: "Guestd not ready" once the console shows the boot
reached guestd, and "hostd: guest never sends Ready" when it did not get
that far and the hypervisor, `ch.args` or KVM is the suspect. All three
begin at the same console log, so read it once here.

1. Console log: `/var/lib/repose/guests/<id>/console.log` on the host.
   The last lines say where boot stopped. A kernel panic or `init=` not
   found means the runner's closure is gone from the host store ("Store
   mount missing" below covers the guest side; on the host, `ls -l
   /nix/var/nix/gcroots/repose/<id>`).
2. `systemctl status guest@<id> virtiofsd@<id>` on the host. If virtiofsd
   is not running, the guest is stuck in the initrd waiting for the
   `ro-store` tag: start it and restart the guest. `guest@<id>` runs as
   the `hostd` user (I-51): `Permission denied` on `/dev/kvm`, the tap or
   `/dev/vg-guests/g-<id>` in `journalctl -u guest@<id>` means the host
   lost `hostd`'s `kvm` membership, the tap's owner, or the udev rule
   that makes `g-*` volumes group `hostd` (`ls -l /dev/mapper/vg--guests-g--*`
   should say `root hostd`); a create that fails at step 5 naming a user
   means the `hostd` or `virtiofsd` account is missing.
3. If boot completed (`multi-user.target` in the console) but no `Ready`:
   guestd crashed. The console carries guestd's own stderr (it logs to the
   console so a frozen root never blocks it); `repose-admin exec <id> --
   systemctl status guestd` works only once it is up, so read the console.
   A crash loop in guestd is a base bug: `hold_base_updates` the project,
   roll the base back (`repose-admin base rollback`), open an issue.
4. sshd refusing the certificate after `Ready` is a principals or CA
   problem, not readiness: `repose-admin exec <id> -- cat
   /etc/ssh/principals/dev /etc/ssh/user_ca.pub` must show the project id
   and the User CA; `SetPrincipals` and `UpdateSecrets` from the api
   rewrite them and reload sshd.

## Store mount missing

A guest logs `mount: /nix/.ro-store: wrong fs type` or `virtiofs: tag
ro-store not found` in its console, commands fail with `No such file or
directory` for store paths, or guestd sends `Warning{store_path_missing}`.

1. On the host: `systemctl status virtiofsd@<id>`; the unit must be running
   on `/var/lib/repose/guests/<id>/virtiofsd/virtiofsd.sock` with
   `--shared-dir /run/repose/store-view` (DECISIONS I-463). If it exited,
   `journalctl -u virtiofsd@<id>` says why (usually the socket directory or
   the `virtiofsd` user's permissions). A guest cannot re-mount the share
   on its own, and a restarted unit starts with an empty view: restart the
   guest with `repose-admin projects restart <id>`, which binds its closure
   again.
   - What the guest's virtiofsd serves:
     `ls /proc/$(systemctl show -P MainPID virtiofsd@<id>)/root | wc -l`
     on the host is the number of paths in its view; it must be at least
     `nix-store -qR $(readlink /nix/var/nix/gcroots/repose/<id>) | wc -l`.
     A create or start that fails at the virtiofsd step with `store view:`
     names why the closure could not be bound.
   - Rolling back to the whole-store export (I-463, for one release):
     run hostd with `--store-export /run/repose/store-export` and restart
     the guests that need it. Every new start then shares the whole store
     as before; write down why.
2. `store_path_missing` with virtiofsd healthy means the host garbage
   collected a path the guest's system uses: the GC root under
   `/nix/var/nix/gcroots/repose/` is gone. `nix build` the guest's
   revision again on the host (deterministic), re-root, restart the guest.
   That is a hostd bug; record it.
3. Paths a user installed in the guest are never affected: they live in
   the guest's overlay upper dir (`/nix/.rw-store`), and
   `repose-pin-profile` copies shared paths of the profile there whenever
   the profile changes (`journalctl -u repose-pin-profile` in the guest
   shows `pinned N store paths`).

## Docker driver wrong

`docker info` in a guest shows a storage driver other than `overlay2`, or
`docker run` fails with `overlay2 not supported`.

1. `mount | grep ' / '` in the guest must show ext4 on `/dev/vda`. Anything
   else means the thin volume was created without `mkfs.ext4` or the
   runner booted the wrong disk: check `lvs vg-guests` and the guest's
   `bin/run --volume` argument in `systemctl cat guest@<id>`.
2. `lsmod | grep overlay` must list the module; the base loads it in the
   initrd. A base whose kernel dropped it is caught by the `guest-docker`
   VM test before publish; if a published base has it, `repose-admin base
   rollback` and hold the affected projects.
3. `/var/lib/docker` full: the guest's volume is at capacity; `repose
   resize` (the user) or `repose-admin projects resize` (operator).

## Desktop not starting

`repose browser` fails at "start the desktop in the guest" or "reach the
desktop through the forward", or the viewer page says the machine's
desktop is off.

1. In the guest: `systemctl status repose-novnc.socket repose-xvnc
   repose-openbox repose-novnc`. The socket must be `listening`; a
   connection to 127.0.0.1:6080 starts the proxy, which requires the whole
   chain. `journalctl -u repose-xvnc` failing at `ExecStartPre` means the
   password step could not write `/run/repose/desktop` (must be 0700 dev;
   tmpfiles recreates it at boot). `journalctl -u repose-novnc` failing at
   `ExecStartPre` means the web root under `/run/repose/desktop/web`
   could not be built (same directory).
2. `Xvnc` failing with `Cannot establish any listening sockets` means a
   stale `/tmp/.X11-unix/X99` lock from a killed server: remove
   `/tmp/.X99-lock` and `/tmp/.X11-unix/X99`, then reconnect. `Xvnc`
   failing to read `vnc-passwd`: remove both password files in
   `/run/repose/desktop` and start again; the next start writes a new
   pair (the user's link then needs `repose browser` again).
3. The chain stopped by itself: that is the 30-minute idle stop
   (`journalctl -u repose-desktop-idle`); the page reconnects by itself
   and the link keeps working, since the password is the boot's.
4. The page connects but the screen stays 1440x900 or the browser window
   does not fill it: `xrandr -display :99` in the guest shows the screen
   Xvnc has; `xdotool getwindowgeometry` on the Chromium window shows
   whether openbox re-maximised it. A window that did not follow needs an
   openbox restart (`systemctl restart repose-openbox`).
5. The laptop side: `repose browser` reuses a recorded forward only while
   its port answers `/healthz`; `~/.config/repose/browser-forwards/` holds
   the record, and `repose browser --stop` clears it.
6. A headed browser shows nothing on the desktop: the shell that launched
   it had no `DISPLAY` because it started before Xvnc. New shells export
   `DISPLAY=:99` while the X socket exists; open a new tmux window.

## A browser view will not connect

The dashboard's **Browser** tab says "The view could not be reached", or
a refusal of its own. The view has three legs, and each fails with its
own word (DECISIONS I-1216; the codes are in `interfaces/api.md`).

1. **Browser to api.** Loki:
   `{component="api"} | json | event="browser_view_open"` for the mint
   and `event="browser_view_close"` for the stream's end, with
   `project_id`, `ticket_id`, `outcome`, `ms`, `bytes_in`, `bytes_out`
   and `source_prefix` (a /24; no address, no ticket, no frame).
   A mint that answers `unavailable` means the api has no
   `VIEW_RELAY_ADDR`: check the `api` app's environment in Coolify
   (`ops/coolify/api.env.example` has the line, `10.255.0.1:6081`).
   `conflict` with `detail.state` is a machine that is not running.
   `rate_limited` on the mint is the 11th in an hour for that user.
   A page stuck on "Connecting…" with no close line and no open line is
   the browser never reaching the api at all: the dashboard's own
   "Cannot reach the API" bar, or a `Set-Cookie` dropped because the
   answer did not name the dashboard's origin (the mint is the one route
   that echoes `Origin` with `Access-Control-Allow-Credentials`, which
   needs `DASHBOARD_URL` set on the api).
2. **api to the edge's relay, on 6081.** The api logs `event=route_fail`
   with `reason=view_relay` when the dial itself failed, and the relay's
   own word (`view_busy`, `view_capacity`, `view_desktop_failed`,
   `view_dial_failed`, `view_auth_failed`) when the relay refused. On
   the edge: `systemctl status gateway` and
   `journalctl -u gateway --grep view_`. The listener is
   `VIEW_LISTEN=10.255.0.1:6081` with `VIEW_TLS_CERT`/`VIEW_TLS_KEY`
   (edge-internal) and `API_CA`; it admits one client name, `api`, so a
   certificate from another CA or with another name is refused before
   anything is dialled. `nft list ruleset | grep 6081` on the edge must
   show the control-plane address alone, and on a host must show no
   guest rule for it at all: 6081 is reachable from the control plane
   and from nowhere else (I-1218).
3. **Edge to the guest.** `view_dial_failed` is the SSH leg: the guest's
   host certificate, the gateway's per-project certificate, or the
   machine being gone. `view_desktop_failed` is
   `repose-guest-profile desktop start` not answering inside the
   handshake deadline, which is "Desktop not starting" above, in the
   guest.

What the caps look like from the outside, so a working view is not read
as a fault: a close with `outcome=idle` after 120 s with no frame, with
`cap` after 4 hours, with `budget` after 2 GiB on one ticket, and
`view_busy` for a second view of one project. The page shows **Resume
view** for each of those, and one click is one mint. Metrics:
`repose_api_browser_views_total{result}` and
`repose_gateway_view_requests_total{result}`, both by result only.

## No session on a machine (tmux or herdr)

`repose attach` finds no tmux session, or a herdr project's machine has
no herdr server, after a start.

1. In the guest, as dev: `jq .multiplexer ~/.repose/project.json` names
   the multiplexer this boot chose (no key is tmux). `systemctl --user
   status repose-tmux-session repose-herdr-server` shows which unit ran.
   Nothing starts either unit but guestd's SetupProject (DECISIONS
   I-503).
2. `Skipped due to 'exec-condition'` on a unit means
   `repose-multiplexer-is` refused it: the file names the other
   multiplexer, or the other unit was already active. A change of
   multiplexer applies at the next start (I-502), so a machine that
   switched while running keeps the old unit until `repose stop` and
   `repose start`. `repose-multiplexer-is tmux; echo $?` (or `herdr`)
   gives the answer the unit got.
3. tmux, on a machine that had a session: the tmux server exited (`exit`
   in the last window, `tmux kill-server`, an OOM kill). The unit starts
   it again after 5 s (I-551); `systemctl --user show -p
   NRestarts,ActiveState repose-tmux-session` shows the count, and
   `activating` during the wait. A unit that stays inactive was stopped
   by hand. A failed unit whose journal says the session "is on a tmux
   server started outside this unit" found the slug's session on a
   server someone started over ssh (I-560): that session works, but
   nothing restarts it; `tmux kill-server` and then `systemctl --user
   start repose-tmux-session` put it back in the unit.
4. herdr: `journalctl --user -u repose-herdr-server` and
   `~/.config/herdr/herdr-server.log`. A server that started but has no
   workspace in the checkout: run `repose-herdr-workspace` by hand. It
   exits 0 without a word when the herdr unit is not active, and names
   any other reason on stderr. A user's `herdr update` puts a newer
   binary in `~/.local/bin`, which the unit runs from the server's next
   start (`herdr update --handoff` moves the running server to it and
   keeps the panes); removing it goes back to the base's release. `repose-herdr-watch: no herdr server left` in the journal
   means the server ended (a crash, `herdr server stop`) and the unit
   restarted it; `start-limit-hit` means it failed five times in a
   minute, and `systemctl --user start repose-herdr-server` tries again
   (I-560).

## Prisma, Playwright or a Python wheel fails in a guest

The base's compat layer (DECISIONS I-228, `nix/guest/base/compat.nix`).

1. Prisma: `Failed to fetch ... linux-nixos ... 404`, or `connect
   ECONNREFUSED 127.0.0.1:850`. In the guest: `echo
   $PRISMA_ENGINES_MIRROR` must be `http://127.0.0.1:850` (a project
   `.env` or shell that sets `PRISMA_ENGINES_MIRROR` or
   `PRISMA_BINARIES_MIRROR` wins over it); `systemctl status
   repose-prisma-engines.socket` must be `listening`; `curl -sI
   http://127.0.0.1:850/all_commits/x/linux-nixos/schema-engine.gz` must
   answer 302 to `.../debian-openssl-3.0.x/...`. The line "Precompiled
   engine files are not available for nixos" is printed on every command
   and is expected.
2. Playwright: `Executable doesn't exist` means the project's version
   wants a browser revision nobody installed: `npx playwright install
   chromium` (downloads into `~/.cache/ms-playwright`). If that directory
   lost the base's links, `sudo systemctl restart repose-playwright-seed`.
3. Python: `libstdc++.so.6: cannot open shared object file` from a venv
   whose `bin/python` links straight into `/nix/store` (made with a
   python from `nix shell` or an older base): recreate the venv with the
   system `python3` or `uv venv`.

## Reservation drift

`hosts list` free memory does not match the sum of running guests.

`repose-admin hosts reconcile host-NN` does **not** ask hostd anything
and recomputes nothing. It reads the newest `meter_samples` row per
project on the host, prints a table, and — only with `--fix`, and only
for a project whose sample is under 3 minutes old with no open op —
corrects that project's state. `reserved memory recomputed` in its
output is a `select` against `host_reservations`, a view derived live
from `projects`, so the number is always current and never drifts; what
drifts is a project's recorded state, which is what `--fix` repairs.
Without `--fix` it changes nothing at all. Safe to run any time.

## api cannot resolve repose-postgres

`api` or `api-grpc` logs a DNS failure for the `DATABASE_URL` host at
start. The Postgres compose file joins the shared `coolify` network itself,
and that registers `repose-postgres` there; "Connect to predefined
network" would register only the container name (`coolify.md`, fact 11).

1. On the VM: `docker inspect $(docker ps -qf name=repose-postgres)
   --format '{{json (index .NetworkSettings.Networks "coolify").Aliases}}'`
   must list `repose-postgres`. Only the container name there means the
   deployed compose lacks the `networks: coolify:` block: paste the current
   `ops/coolify/postgres/docker-compose.yml` again and redeploy the
   Service by hand. (The Service is pasted, not watched, so a push to
   `main` does not update it the way it updates the applications;
   `coolify.md` fact 16.) No `coolify` key at all means the file was pasted without its
   top-level `networks:` section.
2. From the api container's network: `docker run --rm --network coolify
   busybox:1.36 nc -z -w 3 repose-postgres 5432` exits 0 once 1 is right.

## api-grpc stopped and did not come back

Symptom: `repose-admin ops list --state running` grows, hostd's journal
repeats `stream_disconnect` with `retry_ms` climbing to 30000, `docker ps`
on the control VM shows the api-grpc container `Exited (137)` (or absent
from `docker ps`), and the api itself is healthy.

Cause: the container was stopped by an operator action, `docker kill`
or `docker stop`, and Docker's `restart: unless-stopped` treats that as a
stop, never restarting it (m3 integration, 2026-09-21: three minutes of
no ops). A crash of the process (SIGKILL to its pid, an OOM, a panic) is
restarted within seconds; a stopped container is not.

Fix: `docker start <api-grpc container>` on the control VM (same
container, same image), or a redeploy from Coolify. hostd reconnects
within its 30 s backoff, sends `Hello` with its guest list, and the api
re-sends every unfinished command with its `command_id`; guests are
untouched throughout.

## guestd_lost after a base switch

Symptom: hostd logs `guestd_lost` for a guest seconds after an
`ApplyConfig` that ended `guest_unresponsive` with `guestd Switch:
vsockrpc: EOF`; the guest's unit is `active`, SSH through the gateway
works, `systemctl is-active guestd` inside says `inactive`,
`/run/current-system` still names the previous system, and the revision
row is `built`. Hooks, `repose-admin exec`, snapshots and applies fail for
that guest until guestd runs again.

Cause: the new system carried another guestd binary and its activation
stopped guestd, whose child the activation was, so the switch died before
its start step (base 2026.09.21.3 on host-01, 2026-09-21 02:59Z: three
guests). Bases from I-143 on do not restart guestd from the activation;
guestd restarts itself 3 s after answering, and hostd then logs
nothing when guestd is back within a minute, or `guestd_lost`
followed by `guestd_regained` when it is not; both are the healthy shape
of a switch onto a new guestd (2026.09.21.5 on m3-held, 05:00Z: op
`done` at 05:00:22, "guestd restart scheduled", guestd active again at
05:00:27 on the new binary, no `guestd_lost`).

Recovery, in this order:

1. Inside the guest, as the owner over SSH (`ssh <slug>.repose 'sudo
   systemctl start guestd'`): guestd comes back on the old binary, hostd
   logs `guestd_regained` within a minute (m3-held, 03:02Z), and the
   project keeps working on its previous system. `repose-admin exec`
   cannot do this: it goes through guestd.
2. Do not stop/start the project while its pending revision is a base
   from before I-143: the start applies it and strands guestd again
   (m3-iso-c, 03:05Z). Wait for a base with I-143 to be published; the
   sweep builds a new revision on it, and the next start or the sweep's
   own switch applies that one cleanly.
3. A guest with no SSH path (a second tenant's) stays as in 2 until that
   base: `repose-admin projects restart` after it (m3-iso-c, 04:36Z:
   stop 60 s, start 17 s, the built revision applied at boot, running).
4. From I-147 on, `repose-admin projects restart` is the operator
   recovery for any stranded guest whose newest built revision is newer
   than its current system: the start applies that revision and nothing
   older. Before I-147 a start applied the newest `built` row even when
   an applied newer one existed (m3-held, 04:38Z: the 2026.09.21.3 row
   over the applied .4, that older base's activation stopped guestd
   again). A guest whose newest revision is already applied starts with
   no apply at all.
5. From I-157 on, the owner's own `repose start` does the same: on a
   project in `error`, or running with `guestd_ok = false` in its newest
   sample, the start op is stop (no snapshot), apply the pending revision
   to the stopped guest, boot. The op's params carry `restart: true`;
   a start whose ApplyConfig lost guestd carries `recovered:
   apply_config:guest_unresponsive` and did the same. A destroy of such a
   guest finishes (I-156): look for `op_recover` in the api log with the
   op id, then the stop, the snapshot of the stopped volume and
   DestroyGuest.

## Coolify deploy failed

The api, api-grpc or web app's rolling deploy did not go green.

1. Coolify's deployment log. A health check timeout with the container
   alive is usually a migration running long at `api` start (the api
   applies pending migrations itself, I-90): wait, the old container is
   still serving.
2. A migration failure leaves the new container crash-looping and the old
   one serving. Fix forward (a corrected commit on `main` redeploys
   itself, fact 16), or, if the fix will take a while,
   `repose-admin db rollback --to <previous>` from the operator machine
   (it connects to Postgres over the control VM's WireGuard address) and
   roll the app back to the previous image from Coolify's deployment
   history. Nothing rolls a deploy back automatically.
3. If the deploy fell back to stop-then-start (Coolify does this silently
   when it has no health signal), check that Coolify's own health check is
   off on `api` and `api-grpc` and the image's `HEALTHCHECK` is intact
   (I-87); on `web` that the path is `/healthz` on 3000.
4. `api-grpc` unhealthy with `api` healthy: its log. "GRPC_SERVER_NAMES is
   required" means the variable was cleared; the certificate is issued
   from the CA for those names at start, and `repose-admin ca init` must
   have run once (a fresh database has no CA yet).
5. A user reporting "it hung for five seconds while you deployed", or a
   single 502 at the same moment, is not a failed deploy. Every
   switchover loses one or two requests per client, at a delay that is
   the same every time for a given app (`web` +11 s, `api` +26 s, which
   is each image's health-check start period), measured seven times out
   of seven (`docs/ops/coolify.md` fact 13). `ops/deploy-probe.sh` against
   the domain during a deploy tells that apart from a real outage: a
   failure or two and then 200s is the known drain gap, a run of them is
   not.
6. Evidence after a rollout: Coolify removes the replaced container, and
   `docker logs` of the old api or api-grpc goes with it (the notify_send
   lines of a delivery made minutes before a deploy were gone on
   2026-09-21). Loki has them (Coolify's log drain ships the api and web
   containers' stdout, `docs/ops/OBSERVABILITY.md`); on the VM itself only
   the live container's log is readable, so read it before pushing to
   `main`, or query Loki by container name.

## Coolify cannot validate the control VM

"Validate & configure" on the server hangs or fails. Nothing of Coolify runs
on the VM (I-83); this is Coolify on the owner's server failing to SSH in.

1. A hang is the network. Over Tailscale (I-86): `tailscale status` on the
   VM, and the server's address in Coolify must be the tailnet IP. Over the
   public IP: the instance's address must be in `coolify_manager_cidrs`
   (`prod.local.tfvars`), applied. `ssh root@<control ip>` from an operator
   address still works while either is wrong.
2. "Permission denied" is the key: the private key picked in Coolify must be
   the one whose public half is `coolify_public_key` in `prod.tfvars`.
   `grep -c ssh-ed25519 /root/.ssh/authorized_keys` on the VM should count
   the operator keys plus one.
3. A Docker complaint means cloud-init did not finish:
   `/var/log/cloud-init-output.log` on the VM. A fresh apply would have
   failed at `terraform_data.ready` rather than returning, so this is a
   machine that was ready and stopped being one.

There is no `http://<control ip>:8000`; the control subnet NSG does not open
it and `infra/azure/modules/network/main.tf` has a postcondition that fails
the plan if somebody adds it. The dashboard is the owner's instance.

## ssh.repose.run resolves to Cloudflare

`dig +short ssh.repose.run` returns `104.21.x.x` or `172.67.x.x`
instead of the edge's address, and SSH hangs or is refused. The record is
missing and the zone answers anyway: a **proxied wildcard record** covers
every name under it, as `herakraft.co` does, so the name resolves to
Cloudflare's proxy instead of failing, and that proxy carries neither SSH
nor WireGuard. Every host configured with that hostname as its WireGuard
endpoint fails the same way. It applies to `ssh.repose.herakraft.co` too,
which keeps answering while installed CLIs move (I-1156).

1. `make -C infra plan ENV=prod` says so too, as the `dns_is_managed_or_manual`
   check warning, whenever `manage_dns` is false.
2. Fix: create `ssh.repose` as an **unproxied** A record pointing at the
   `edge_public_ip` output, or set `manage_dns = true` with a
   `CLOUDFLARE_API_TOKEN` and let OpenTofu own it. `infra/README.md`,
   "DNS while manage_dns is false", has the full record table.
3. Until then the edge is reachable at its literal address, the one
   every `ssh_jump` output prints.

## Operating while host-01 is down

kanali, the owner's coordinator, is a guest on host-01, so its az, its
tofu and its copy of integrated main stop with the host. Operate from
woker-1 instead (DECISIONS I-651): laptop, Tailscale, `ssh
azureuser@azurewoker-01`. There az is logged in as the owner (`nix run
nixpkgs#azure-cli -- account show`), tofu runs from `nix develop ./nix#infra`
with `prod.local.tfvars` in `~/projects/factory/infra/azure/prod/`, and the
edge and the control VM admit operator SSH from its address. From a phone,
the Azure portal app or Cloud Shell (`shell.azure.com`) reach the same
commands. Below, `az` is `nix run nixpkgs#azure-cli --`.

| What | Command |
|---|---|
| Is it running | `az vm get-instance-view -g repose-prod -n host-01 --query "instanceView.statuses[].displayStatus"` |
| What Azure did to it | `az monitor activity-log list -g repose-prod --offset 6h --query "[].{t:eventTimestamp, op:operationName.localizedValue, status:status.value}" -o table`; Resource health in the portal says why |
| Its console output | `az vm boot-diagnostics get-boot-log -g repose-prod -n host-01 \| tail -100` |
| A login on it with the network dead | the serial console: portal, the VM, Help, Serial console; or `az serial-console connect -g repose-prod -n host-01` in Cloud Shell (the extension does not install on woker-1's nix az). Root's console password is I-654. |
| Restart it | `az vm restart -g repose-prod -n host-01`; guests stop, then "Host rebooted" |
| Move it to other hardware | `az vm redeploy -g repose-prod -n host-01`, only when a restart did not help: it takes several minutes and loses the temporary disk, which repose does not use |
| The integrated main | `git fetch origin integrated` (I-651), not kanali |

A restart, a redeploy and any `tofu apply` are the owner's to run.

## Host does not boot

The VM runs but the host never answers: no WireGuard handshake on the
edge, no Hello in the api log, and the boot log stops early or loops.

1. `az vm boot-diagnostics get-boot-log -g repose-prod -n host-01 | tail
   -100` from woker-1 ("Operating while host-01 is down"). The last lines
   say where it stopped: initrd, a mount, a unit, a kernel panic.
2. **The previous generation.** Open the serial console and restart the VM
   from it (portal, Serial console, the power button, Restart VM), so the
   console sees the boot from the start. systemd-boot shows its menu for
   10 seconds (I-649). The newest generation is listed first; pick the
   entry below it. When the
   host is up on it, make it the default, so the next boot does not
   return to the broken one: `nix-env -p /nix/var/nix/profiles/system
   --rollback && /nix/var/nix/profiles/system/bin/switch-to-configuration
   boot`. Then find out why the new one failed before switching again.
3. **No menu, or every generation fails** (the boot disk itself): `az vm
   repair create -g repose-prod -n host-01 --verbose` in Cloud Shell.
   It makes a rescue VM with a copy of host-01's OS disk attached; mount
   it there, fix it (or roll the profile link back by hand), then `az vm
   repair restore -g repose-prod -n host-01 --verbose` swaps the fixed
   disk in. The guest data disk is never touched. The rescue VM costs
   money until `restore` deletes it; check `az vm list -g repose-prod`
   after.
4. If the OS disk cannot be saved: "Host loss". The data disk and the
   snapshots are what the tenants' work is on.

## A host installed but never registered

`repose-admin hosts list` shows the host `registering` with no heartbeat,
long after the apply said `Apply complete`. On the host, `hostd` and
`repose-register` are both failed and the journal says:

    register: join token already used

A join token is single use. The api spends it inside the same transaction
that records the registration, so a host that reaches the api and then loses
its local state -- a failed install replayed, a disk repartitioned under it --
comes back to a token the api will not accept a second time.
`repose-register` exits 3, `RestartPreventExitStatus=3` stops it retrying,
and `hostd` never starts because it is ordered after it. The machine looks
installed and is not in the fleet.

Recovery is about ten minutes once the cause is known and the better part of
an hour without it (host-02, 2026-10-27):

1. Mint a fresh token: `repose-admin hosts add --name <host> --reissue`.
   `--reissue` is required -- without it the api refuses, because the host
   row already carries a registration.
2. Write it to `/run/repose/join-token` on the host, mode 0600.
3. `systemctl start repose-register` then `systemctl start hostd`.
4. Confirm with `repose-admin hosts list`: the host moves to `ready` and a
   heartbeat appears within about two minutes.

**The operator path changes under you at step 3.** Once registration
succeeds, the host's sshd moves off its VNet address to WireGuard only, so
the session you are typing in dies at the moment the thing you wanted
succeeds. That is the fix working, not a new fault. Come back on the host's
WireGuard address. **`hosts list` does not print it** — its columns are
name, state, SKU, memory, free, reserved, guests, pool free, heartbeat and
guest CIDR. Read it from the host's own `/run/repose/host.env` (`WG_ADDR`)
or `wg show wg0 allowed-ips` on the edge, and note that I-782 means the
second host is 10.255.0.4 rather than the monitoring server's .3.

An install that fails this way now fails the apply instead: the host module's
post-install step checks whether `repose-register` is already in a failed
state and stops with this procedure named. It deliberately does not wait for
registration to succeed, because success is exactly when sshd moves. A host
that is merely slow is caught by `HostUnregistered` at 30 minutes.

## Install hit the deadline

`make apply ENV=prod` printed that an install was killed at `install_deadline`
(45 minutes by default) and exited. The install did not fail; it ran out of
time. The apply released the state lock when it died, so other applies are no
longer blocked, and the machine's `terraform_data.install` is tainted: a later
apply retries the install and creates nothing twice.

The deadline exists because nothing else bounds this. OpenTofu takes no
`timeout` on a `local-exec`, and nixos-anywhere waits for the post-kexec
machine with an unbounded `until runSsh ...; do sleep 5; done`. On 2026-10-26
that loop ran for **16 hours 56 minutes** against a machine that was alive and
unreachable, holding this environment's only state lock the whole time
(DECISIONS I-872, I-786).

Both checks below are Azure control-plane reads. They need neither the machine
nor the lock, which is the point: they work when the machine does not.

1. **What the installer did.** `az vm boot-diagnostics get-boot-log -g
   repose-prod -n <host>`. The image repose installs through runs at
   `loglevel=7`, so driver and network messages reach this log. A machine that
   kexec'd successfully prints the installer's banner and its login prompt; a
   machine that never kexec'd stops in the provider image.
2. **Whether it had a usable address.** `az monitor metrics list --resource
   <vm id> --metrics 'Network In Total' 'Network Out Total' --interval PT1M`.
   A **byte-exact flat count** minute after minute is a discovery loop that
   never converged: the installer is up and has no address. host-02 sat at
   3,256 B/min in and about 3,450 B/min out for 17 hours. A **successful**
   install looks nothing like it: host-stg-01 moved 397 MB, then 204 MB, then
   506 MB inbound in separate minutes.

   These are VM-level counters, so traffic over an accelerated-networking VF
   bypasses them. "No bulk inbound" is therefore not proof nothing arrived.
   The flat byte-exact count is the tell, not the absence of volume.

If the installer is up with no address, the image is the suspect. Confirm
which image the machine kexec'd into before anything else: ours names itself
`repose-kexec-installer` and the upstream asset names itself
`nixos-kexec-installer-noninteractive`. An install that reaches for the
upstream asset is running the defect I-872 exists to remove.

## Host loss

A host is gone (Azure repair, disk lost, or a deliberate retirement without
drain).

1. `repose-admin hosts mark-lost host-NN` (an account's own host: its
   id, `HANDLE/NAME`, or its name when no other account uses it; every
   hosts command takes these, ENG-121): every project on it goes to
   `error` with reason `host_lost`, and the `host_moved` event appears in
   each project's feed. **No notification is sent**: `mark-lost` writes
   that row with raw SQL rather than through `events.Insert`, so nothing
   reaches the outbox that email, ntfy and Chat are delivered from, and
   nothing scans `events` for rows that have none. Where no snapshot of a project survives the host (an
   account's own host kept them on its disk, and they are marked gone
   with it), the event and the printed line say its disk is gone
   instead of promising a restore (ENG-122). Tell the affected
   tenants yourself (I-1076). Its certificate
   stops working at once (I-432); if the machine comes back, it joins
   again with `hosts add --name host-NN --reissue`.
2. For each project: `repose-admin projects restore <id> --latest --to
   <other host>`. Data since the last snapshot (up to 24 hours, or since
   the last `stop`) is lost; say so when you tell them, since nothing
   emails it. Tenants' git remotes hold
   whatever their agents pushed.
3. A project nobody restores is destroyed without the host:
   `repose-admin projects destroy <id>`, or the owner's `repose rm`. The
   op sends nothing, finishes at once, and logs `guest_destroy` with
   `host_gone: true`; the row is `destroyed`, and a snapshot the host
   kept on its own disk (an owned host) is marked `gone_with_host`
   (DECISIONS I-1548). Snapshots in the blob store stay. A destroy that
   failed `host_unreachable` before the host was marked lost or retired
   is run again by the engine on its own; `repose-admin projects show`
   then reads `destroyed`.
4. `repose-admin hosts retire host-NN`; `tofu apply` with it removed.

## Retiring a host once its projects are moved

The planned counterpart to "Host loss": the host is healthy and you are
emptying it on purpose, as host-01 is emptied onto host-02
(`docs/ops/LAUNCH.md` §3 step 5). Nothing here is urgent, and three of
its steps bite if they are taken in the wrong order.

1. `repose-admin hosts drain host-NN`: nothing new is placed there.
   **The fleet's seat total falls by that host's seats the moment it
   starts draining**, all at once, because the count sums `ready`,
   undrained hosts only (I-739, I-784). Seats already held keep working;
   what stops is checkout and the waitlist's invitations. Check
   `repose-admin seats` before and after, and expect the landing page's
   "N seats left" to move.
2. `repose-admin projects list --host host-NN` is the list to empty.
   Then, per project, `repose-admin projects move <id> --to <target>`:
   - **A project that is not running is restored from whatever snapshot
     already exists**, which may be 24 hours old. `move` takes a fresh
     snapshot only when the project is `running`, by stopping it with
     `snapshot: true` first. So start it, or `repose-admin projects
     snapshot <id>`, before moving a stopped one. A stop snapshots by
     default, so a project stopped on purpose has a snapshot from the
     second it stopped; the one to check is a project that reached
     `stopped` *without* a stop op -- `guest_state_changed: stopped` in
     its events and no `stop` in `ops` -- because then the newest
     snapshot is the last nightly and anything after it is not in any
     snapshot. `izma` was one of the eight on 2026-11-02: stopped
     2026-10-10 05:46 with no stop op, restored from the 03:02 nightly,
     and nothing was lost only because its last recorded activity was
     six hours before that snapshot. Read the project's events before
     moving it, not after.
   - **`--to` is not capacity-checked.** A named target short-circuits
     the scheduler, so a move onto a host without the memory, the cores
     or the pool for it is accepted and fails later, on the host.
     `repose-admin hosts list` and the `host_reservations` view are what
     to read first; move in an order that fits.
   - **A moved project comes back in the state it was in**, and only a
     project that was running emails its owner that it "was restored onto
     a new host from its latest snapshot" (`host_moved`). On a planned
     migration even that reads as data loss, so tell those tenants
     before, or answer the replies after. Until I-964 the move started
     every project it touched and mailed every owner; a host-01 drain on
     2026-11-02 started all sixteen.
   - **The target needs the project's base closure, and a fresh host has
     only the current one** (I-974, which says why `move` does not do
     this for you). A stopped project still points at whatever base it
     last ran, so the restore fails on the host with `not_found` naming a
     `nixos-system-repose-guest-<version>` store path. Either
     wait for the 04:00 UTC `basebump` sweep to move it to the current
     base, or copy what the target lacks. The copy is far smaller than it
     looks: on 2026-11-02 the eight stopped projects spanned five bases
     from 2026.10.07 to 2026.10.25, 49.9 GB of guest systems, and host-02
     was missing 141 of their 1364 store paths -- 202 MB, because the
     closures share nearly everything. cache.nixos.org cannot help; we
     build these.
   - **The hosts cannot reach each other**, so that copy relays through
     the operator's machine. `nix-store -qR` on the source gives the
     paths in topological order, which `--export` requires (references
     before referrers) -- do not sort it. Filter to the ones the target
     has no `/nix/store` entry for, then `ssh <src> nix-store --export
     $(cat paths)` into `ssh <dst> nix-store --import`. Symlink them
     under `/nix/var/nix/gcroots/` on the target first, or a GC between
     the copy and the move deletes them.
   - **A moved project comes up logged out of Claude Code.** The login
     share is one file per user per host (I-278), so each owner types
     `claude` and logs in once on the target host.
3. `repose-admin hosts retire host-NN`. It refuses while the host holds
   **any** project, stopped ones included: `host-NN still holds N
   project(s); move them first`. Retiring also voids the host's
   certificate (I-432), so a host that must come back joins again with
   `hosts add --name host-NN --reissue`.
4. Remove the name from `hosts` and its `host_shapes` entry from
   `prod.tfvars`, and apply. If the host was the one the globals describe,
   promote them to the remaining fleet's shape in the same edit (I-976):
   leaving them is how the next host added without a `host_shapes` entry
   comes up the wrong size without the plan saying so. The data disk and its attachment carry
   `prevent_destroy`, so that plan fails on purpose; `infra/README.md`
   "Draining and destroying a host" has the step that gets past it and
   why it is friction.
5. Then prove the host is gone, four ways, because the apply's own
   "Destroy complete" line counts resources and not which ones:
   `tofu state list` has no entry for the name, the `hosts` output does
   not name it, `az resource list -g repose-prod` matches nothing
   containing it, and a re-plan with `prevent_destroy` back says "No
   changes".
6. **Re-plan after the destroy, and read the inventory check.** The
   destroying apply still lists what it is destroying, so its own output
   cannot tell you the group is clean -- only a plan run *afterwards* can,
   which is why step 5's last clause is a re-plan. On prod that plan also
   carries `check "resource_group_is_exclusive"` (DECISIONS I-1004), which
   names any virtual machine, disk, network interface or public IP in
   `repose-prod` that this configuration does not create, and prints the
   `az disk delete` for it. The case it exists for is the retired host's OS
   disk: inline on the VM, named by no plan either way, and about $38 a
   month if it is left. It is a warning, not an error, so read it -- and
   note that prod plans are **not** warning-free in the steady state:
   `dns_is_managed_or_manual` warns on every one because `manage_dns` is
   false (`infra/README.md`, "DNS while manage_dns is false"). Two expected
   warnings, and this is the other one.

## Adding an AMD host and moving host-02's guests

The owner's step, because it spends money and moves tenants (DECISIONS
I-1894). host-02 is an Intel `D32s_v7`; its guests stall for 70 to 140 ms
whenever other guests on it are busy, and an AMD `D32as_v7` does not
(`docs/reports/2026-12-02-guest-speed.md`). host-03 is the AMD host, the
same 32 vCPUs, 128 GB and 11 seats, at $1.453 an hour against $2.117. Both
bill while both exist, so move and retire on the same day.

Run every command from the main checkout with the branch that added
`nixosConfigurations.host-03` merged: nixos-anywhere installs from the
checkout the apply runs from, not from git.

0. Optional, and the cheaper proof: staging. `staging.tfvars` already
   names `Standard_D2as_v7`, so the monthly create-register-destroy
   exercise (`docs/workstreams/11-infra-opentofu.md` §7) installs the AMD
   shape. It needs the staging edge, which did not answer on 2026-12-02.
1. `repose-admin hosts add --name host-03 --provider azure` prints a join
   token. It expires in 24 hours.
2. In `infra/azure/prod/prod.tfvars`, change exactly this:

   ```
   hosts = ["host-02", "host-03"]
   host_flake_attrs = {
     host-02 = "host-02"
     host-03 = "host-03"
   }
   host_shapes = {
     host-03 = {
       size  = "Standard_D32as_v7"
       class = "azure-d32as-v7"
     }
   }
   ```

   host-03 takes everything else from the fleet values host-02 runs on:
   zone 1, a 2048 GB data disk at 16,000 IOPS and 600 MB/s, a 512 GB OS
   disk. The globals (`host_size = "Standard_D32s_v7"`) stay as they are
   until host-02 is gone: changing them now plans a resize of host-02.
3. In `infra/azure/prod/prod.local.tfvars`: `join_tokens = { host-03 =
   "<token>" }`.
4. `make -C infra plan ENV=prod`. Read it: host-03's VM, data disk and its
   attachment, NIC and the install steps, the two expected warnings
   (`dns_is_managed_or_manual`, and the inventory check), and **no change
   to host-02**. A plan that touches host-02 is proposing to reboot it.
   Then `make -C infra apply ENV=prod`. The install checks `/dev/kvm` and
   that `kvm_amd` nested is `1`.
5. Check the host: `repose-admin hosts list` shows host-03 `ready`; on it,
   `systemctl is-active repose-kvm` says `active`, `cat
   /sys/module/kvm_amd/parameters/nested` says `1`, and `systemctl
   --failed` lists nothing. Then `repose-admin hosts smoke host-03`.
6. Measure host-03's park write rate ("Guest park" step 3) and put it in
   `nix/hosts/host-03.nix`, then switch host-03 ("Switch a host to main").
   Until then a host restart parks only what the floor rate allows.
7. Move the projects: "Retiring a host once its projects are moved" with
   host-02 as the host and `--to host-03`. Every caution there holds. Three
   more because the CPU changes:
   - A move is a cold boot on the target. No memory crosses: a running or
     resting machine is stopped with a disk snapshot first, and its
     processes are gone, as on any move.
   - A program a tenant compiled for the exact CPU (`-march=native`,
     `target-cpu=native`) on host-02 may use instructions AMD Turin does not
     have (AMX, AVX512-FP16) and stop with `Illegal instruction`. Rebuilding
     it on the machine fixes it. Say so in the note to tenants.
   - Seats do not change: both sizes are 11. Add host-03 before draining
     host-02, or the fleet's seats drop to 0 between the two steps.
8. Retire host-02 (that section's steps 3 to 6). In the same `prod.tfvars`
   edit that removes host-02 from `hosts` and `host_flake_attrs`, promote
   the globals to host-03's shape, `host_size = "Standard_D32as_v7"` and
   `host_class = "azure-d32as-v7"`, and delete the `host-03` entry in
   `host_shapes`. The re-plan after the destroy must show no change to
   host-03.

If host-03 misbehaves before any project moves, drain it and destroy it
as in step 8: nothing on host-02 changed.

## Suspected cross-tenant access

1. Drain every host, one at a time: `repose-admin hosts drain <name>`
   for each in `repose-admin hosts list`. There is no `--all`; it is read
   as a host name and the command fails, which is worth knowing before
   step 1 of a breach response rather than during it.
2. Snapshot the guests involved (`projects snapshot`); do not stop them
   yet, memory state may matter.
3. Capture: `journalctl -u hostd --since <window>` on the host, gateway
   logs from Loki for the window, `audit_log` for the window, nftables
   counters (`nft list ruleset`), `tcpdump` on the involved taps for the
   next hour.
4. Confirm or refute with the `test/isolation` suite against that host.
5. If confirmed: stop the offending guest, suspend the user, notify the
   affected tenant within 72 hours with what was reachable, write
   `docs/incidents/<date>.md`, fix, re-run isolation tests fleet-wide
   before undraining.

The people told, the evidence captured and the tenant notice (workstream
14 §5):

- **Told, in this order:** the owner (email from Grafana's alerting, then
  the incident file); the
  affected tenants; a third party only if their credentials inside the
  guest could have been read (GitHub, OpenAI, Anthropic) so they can
  rotate on their side. Nobody else until the timeline is written.
- **Captured before anything is stopped**, into
  `/var/lib/repose/incident-<date>/` on the host (root, 0700), then copied
  off with `scp` through the edge:
  ```
  journalctl -u hostd --since '<window start>' -o json > hostd.json
  journalctl -u sshd --since '<window start>' -o json > sshd.json
  journalctl -t hostd-audit --since '<window start>' -o json > audit-login.json
  nft list ruleset > nft.txt; bridge fdb show br br-guests > fdb.txt
  bridge -d link show > taps.txt; ip -s link > ifstats.txt
  hostd guests > guests.txt; hostd state export > state.json
  timeout 3600 tcpdump -nn -e -i tap-<8hex> -w tap-<8hex>.pcap &
  ```
  On the edge: gateway journal for the window; Loki
  `{component="gateway"}` and `{component="hostd", host="<id>"}` exports;
  `audit_log` rows for the window (`repose-admin audit --since`). Never
  capture guest disks or terminal contents beyond what the boundary test
  needs: an incident does not suspend the privacy policy.
- **Confirm or refute** with the suite, from the operator machine:
  ```
  REPOSE_ISOLATION_HOST_ID=<id> REPOSE_ISOLATION_EXEC_A='ssh -J root@<edge>,root@<host> dev@<A ip>' \
  REPOSE_ISOLATION_EXEC_B='ssh -J root@<edge>,root@<host> dev@<B ip>' \
  REPOSE_ISOLATION_HOST_EXEC='ssh -J root@<edge> root@<host>' \
  REPOSE_ISOLATION_A_IP=<A ip> REPOSE_ISOLATION_B_IP=<B ip> REPOSE_ISOLATION_A_MAC=<A mac> \
  REPOSE_ISOLATION_B_TAP=tap-<8hex> REPOSE_ISOLATION_HOST_IP=<.1> REPOSE_ISOLATION_OTHER_GUEST_IP=<other /22> \
  REPOSE_ISOLATION_A_GUEST_ID=<A guest id> REPOSE_ISOLATION_A_SLUG=<A slug> \
    go test ./test/isolation/ -run . -v -count=1 2>&1 | tee isolation-<date>.txt
  ```
  The output (host id and date on every test) goes into the incident
  file verbatim.
- **Tenant notice**, within 72 hours of confirmation, by email from the
  owner's address (the notification pipeline is for agent events, not
  incidents), one message per affected user, plain text: what boundary
  failed, the window, what was reachable in their environment (network
  ports, files, secrets by name only), what we did, what they should
  rotate, and a contact. Keep a copy in the incident file. A user whose
  data was *not* reached is not written to; say so in the file.
- **Incident file** `docs/incidents/YYYY-MM-DD.md`: timeline (UTC),
  boundary and mechanism, hosts and guests involved by id, what was
  captured and where it is, tenants notified and when, the fix, the
  re-run's `isolation-<date>.txt`, and the decision entry if a contract
  changed.

## OpenTofu state lock stuck

`make plan` or `make apply` reports `Error acquiring the state lock` with an
ID. An apply was killed and its blob lease survives it.

1. Confirm nobody is running an apply: ask, and check the CI run list.
2. `make -C infra force-unlock ENV=prod LOCK_ID=<id from the message>`.
3. If the state itself is wrong rather than locked, the container has blob
   versioning: `az storage blob list --account-name reposetfstate3912
   --container-name tfstate --include v` lists the versions and
   `az storage blob copy start` from one restores it.

A lease expires on its own after fifteen minutes; force-unlock is for when
waiting is not acceptable.

## An apply wants to replace a host data disk or a static IP

The plan shows `# forces replacement` on `azurerm_managed_disk.data`,
`azurerm_virtual_machine_data_disk_attachment.data`, or any
`azurerm_public_ip`. It cannot: those carry `prevent_destroy` and the plan
fails instead.

That is the intended outcome. A replaced data disk loses every tenant volume
on that host; a replaced static IP breaks every host's WireGuard endpoint and
the DNS that users type. Find what changed (usually `zone`, `disk_size_gb`
shrinking, or `storage_account_type`) and change it back. If you want the
replacement, drain the host first
(`infra/README.md`, "Draining and destroying a host").

## Control plane cannot reach the edge network

The gateway logs `route_fail` against `https://10.255.255.1:8444`, `wgsync`
cannot fetch `/internal/hosts`, or Prometheus cannot scrape.

1. `ssh root@<control ip> wg show`. No `wg0`: the peer was never written
   (cloud-init only writes it when the VM is created with
   `edge_wireguard_public_key` set; `custom_data` is ignored afterwards).
   Write `/etc/wireguard/wg0.conf` by hand, `infra/README.md` "Wiring the
   control plane to the edge".
2. `wg0` up but no handshake: the edge side. `ssh -p 2222 root@<edge ip>
   wg show` must list the VM's public key (`cat /etc/wireguard/publickey`
   on the VM) as a peer; it comes from `repose.edge.staticPeers` in
   `nix/edge/edge-01.nix`, and `wgsync` never removes it. Missing: add it
   and rebuild the edge. Present but removed every 30 s: `wgsync` is
   running without `WG_STATIC_PEERS` (an edge older than I-92).
3. Handshake fine, `curl` from the edge to `https://10.255.255.1:8444`
   refused: the `api-grpc` app has no port mappings (`ops/coolify/README.md`).
4. `wg show` on the VM says bytes sent and **0 B received**, and the edge's
   peer line for it shows a `latest handshake` hours old with an endpoint
   port the VM is no longer using: the tunnel is dead one way and the two
   ends are talking past each other. Read the ports first, `wg show wg0
   listen-port` on the VM against the port in the edge's `wg show wg0`
   peer line. They differ after a restart on an ephemeral port
   (DECISIONS I-866). Rebind the socket, which costs nothing and repairs
   it in seconds:

   ```bash
   ssh root@<control ip> 'wg set wg0 listen-port 51820; sleep 12; wg show wg0'
   ```

   `latest handshake` within seconds and a reply to `ping -c3 10.255.0.1`
   is the fix. Then make it survive the next restart: `ListenPort = 51820`
   in `/etc/wireguard/wg0.conf` (`infra/README.md`, "Wiring the control
   plane to the edge"). The gateway picks the control plane up on its own
   within 30 s; no restart of it is needed.

   The packets do leave the VM, so nothing on it looks wrong. What proves
   where they stop is one capture on each side: `tcpdump -ni eth0 "udp
   port 51820"` on the VM shows them going out every 5 s, and
   `grep dport=51820 /proc/net/nf_conntrack` on the edge shows no flow
   from the VM's current port (the edge has no tcpdump). A plain
   `nc -u -p 40001 <edge ip> 51820` from the VM arriving in that same
   conntrack table is how you tell a blackholed flow from a blocked path:
   the path is fine, that one flow is not. This is
   `docs/incidents/2026-10-26-control-tunnel-one-way.md`.

The control plane's WireGuard private key is generated on the machine and
never leaves it, so the fix takes two moves instead of one apply.

## GatewayCachesStale

The gateway's revocation list has not refreshed for 15 minutes. It still
answers and still relays, so `GatewayDown` stays quiet; what it cannot do
is reach the api. At one hour (`StaleAfter`) it refuses **every** new
connection with `gateway cannot reach control plane; try again shortly`,
so this page is the warning before a total outage of `ssh`, `run`,
`attach` and `open`.

1. `journalctl -u gateway | grep -E 'ca_refresh|revoked_refresh'` on the
   edge names the cause in `err`. A `context deadline exceeded` against
   `https://10.255.255.1:8444` is the tunnel, not the api: "Control plane
   cannot reach the edge network" above.
2. The api answering `https://api.repose.run/healthz` while the
   edge cannot reach `10.255.255.1:8444` is that same split: the public
   path is Coolify's proxy, the gateway's path is the tunnel.
3. `curl -s http://10.255.0.1:9102/metrics | grep revocation_cache_age`
   on the edge is the age the alert reads. It falls to 0 within 30 s of
   the tunnel coming back, and the gateway needs nothing else.

## Retiring a host's bootstrap key

`repose.host.bootstrap.enable` puts the operator's plain key on the host
so the installer and the join-token delivery can reach it (I-92). With
`repose.host.bootstrap.keyUntilHostCA = true` (DECISIONS I-177) the key
is accepted only while `/run/repose/host_ca.pub` is empty, so a host
that knows the Host CA takes certificates only (14 §9) and a host that
lost its `host.json` takes the key again. Turning it on ends plain-key
logins the moment the CA is present, so, in order, per host:

1. The host has the Host CA: `wc -c /run/repose/host_ca.pub` is non-zero
   (else "Operator certificate refused by a host" below).
2. From the operator machine: `ops/dev/operator-cert.sh` (an 8 h
   certificate next to `~/.ssh/id_ed25519`, signed inside the api
   container; the api must be at I-177 or newer for `--pubkey -`), then
   `ssh -J root@20.102.98.254:2222 root@10.255.0.2 true` and, on the host, `journalctl -t sshd-session -g
   'ID operator:'` (or `-t sshd`) shows the certificate login.
3. Set `bootstrap.keyUntilHostCA = true` in `nix/hosts/host-NN.nix` and
   switch the host. `cat /run/repose/bootstrap_authorized_keys` is empty
   and the log line `Host CA present; bootstrap key not accepted` is in
   `journalctl -u repose-host-net`.
4. Every later session runs `ops/dev/operator-cert.sh` first (the
   certificate lasts 8 h). Break-glass if the CA is lost: the host takes
   the bootstrap key again as soon as `host_ca.pub` is empty, and a
   `host.json` without `host_ca_pub` empties it.

## Operator certificate refused by a host

Symptom: `ssh root@10.255.0.x` with a certificate from `repose-admin
operator-cert` is refused (`Permission denied (publickey)`) while the
bootstrap key still works; on the host `wc -c /run/repose/host_ca.pub`
is 0 and `sshd -T | grep trustedusercakeys` names that file.

Cause: the host registered before the api sent the Host CA
(`RegisterResponse.host_ca_pub`, DECISIONS I-139). It learns it at its
first `Rotate` (30 days after registration), when hostd rewrites
`host.json` and restarts `repose-host-net`.

Fix now, on the host, from the api's public line
(`repose-admin ca show`, the `# host ca:` line; also the `@cert-authority`
line the CLI writes to `~/.ssh/repose/known_hosts`):

```
jq --arg ca 'ssh-ed25519 AAAA... repose-host-ca' '. + {host_ca_pub: $ca}' \
  /var/lib/repose/hostd/host.json > /var/lib/repose/hostd/host.json.new
mv /var/lib/repose/hostd/host.json.new /var/lib/repose/hostd/host.json
chmod 0600 /var/lib/repose/hostd/host.json
systemctl restart repose-host-net
wc -c /run/repose/host_ca.pub          # non-zero
```

sshd reads `TrustedUserCAKeys` at each authentication, so no sshd
restart. Then log in with the certificate and read the journal line:
`Accepted publickey for root ... ID operator:<name> (serial N)`.

## hostd: join token already used

`systemctl status hostd` shows `status=3` and the unit is not retrying
(`RestartPreventExitStatus=3`); the journal says `register: join token
already used`.

1. The token was consumed by an earlier registration attempt that did not
   finish writing `/var/lib/repose/hostd/{cert,key}.pem`, or the host was
   re-imaged with the same cloud-init payload.
2. Mint a new token: `repose-admin hosts add --name <host> --reissue`, write it to
   `/run/repose/join-token`, `systemctl restart hostd`.

## hostd: api unreachable

`repose_host_stream_connected` is 0 and the journal loops on
`stream_disconnect`. Guests keep running; nightly snapshots still run
locally from `repose-snapshot.timer`.

1. `hostd status` (control socket) shows `stream_connected: false`.
2. From the host: `curl -sv https://api.repose.herakraft.co:443` (the
   internal name, I-1156). A TLS error naming the client certificate means the
   host certificate expired without rotation: `journalctl -u hostd | grep
   rotate`. hostd's *own* rotation needs the stream, so it cannot recover
   from this; the operator command does not need it. `repose-admin hosts
   rotate-cert <name>` issues from the CA, stores the new serial and
   prints the certificate and key for you to write to
   `/var/lib/repose/hostd/cert.pem` and `key.pem` on the host through the
   edge jump, then `systemctl restart hostd` ("HostUnreachable" step 3).
   Re-registering with a new token is **not** the move here and is a
   heavier path: keep it for the case `rotate-cert` itself refuses
   because the host is `lost` or `retired` (I-432, "A host installed but
   never registered").
3. Results, events and up to 60 minutes of samples are buffered and sent
   on reconnect; longer outages lose samples (`repose_host_samples_dropped_total`).

## hostd: thin pool over 85 percent

`host_warning{pool_high}` from 70 percent; CreateGuest, Restore and
ResizeVolume return `insufficient_capacity: thin pool 8x% full` from 85,
and StartGuest from 95, counting data or metadata, whichever is fuller
(DECISIONS I-586). Users read `the host has no room for this project
right now`. See "PoolHigh" and "PoolFull" above; running guests keep
running throughout.

## hostd: store over 80 percent

`host_warning{store_high}` and Build refuses with `insufficient_capacity:
host store full`. See "StoreFull" above.

## Caches: npm installs or docker pulls slow or failing in guests

The host's caches (`host-conventions.md` "Caches", I-202). Guests never
depend on them working: the npm front falls back to the registry,
dockerd falls back to Docker Hub.

1. On the host: `systemctl status nginx repose-npm-cache docker-registry
   repose-cache-volume`. `journalctl --no-pager | grep repose_npm_fallback
   | tail` shows whether the front is serving around the cache.
2. The cache down: `systemctl restart repose-npm-cache`. Its volume
   missing (`mountpoint /var/cache/repose` fails): `systemctl restart
   repose-cache-volume` and read its log; the caches do not start without
   it.
3. The volume full (`df -h /var/cache/repose`): the npm cache evicts at
   40 GB; the Docker mirror expires blobs after 168 h, so a full volume is
   the mirror's. `systemctl stop docker-registry && rm -rf
   /var/cache/repose/docker/* && systemctl start docker-registry` empties
   it; guests pull from Docker Hub meanwhile.
4. `docker-registry` restarting every 10 s: it cannot reach Docker Hub at
   start (`journalctl -u docker-registry` shows the panic). Guests pull
   directly until it can.

## hostd: guest never sends Ready

Create or Start fails with `guest_unresponsive: create: step 10 (ready)
failed: guest did not become ready` after 60 s; the guest is in `error`
and its tap, tc, nft membership and units are gone; the volume stays.

1. `/var/lib/repose/guests/<id>/console.log` holds the boot output. No
   output at all: the kernel or initrd path in `ch.args` is wrong (the
   closure is not a bootable system) or KVM is missing.
2. A boot that stops at mounting `/nix/.ro-store`: virtiofsd died; `journalctl
   -u virtiofsd@<id>`.
3. A boot that reaches login but never Ready: guestd is not running in the
   guest; the base image is at fault (workstream 02).
4. Fix, then `repose-admin projects start <id>`.

Since I-62 a virtiofsd that exits before creating its socket fails the
create at step 8 instead; on an older hostd, `systemctl status
virtiofsd@<guest id>` and `journalctl -u guest@<guest id>` (Cloud
Hypervisor "Failed connecting the backend ... virtiofsd.sock") are the
first things to read when this message appears at once after a create.

## hostd: virtiofsd exited under a running guest

The guest is in `error` with reason `virtiofsd exited`; hostd stopped the
hypervisor cleanly because the guest would see I/O errors on every store
path. `journalctl -u virtiofsd@<id>` for the cause (usually OOM against
its 1 GB MemoryMax, or a chroot problem after a store bind-mount change).
`projects start` brings it back; the api restarts once on its own.

## hostd: hypervisor exited unexpectedly

Reason `hypervisor exited <code>` on the guest; tap and tc are torn down.
`journalctl -u guest@<id>` and the tail of `console.log`. A unit that
ends `Failed with result 'oom-kill'` (hostd may still report the exit as
0 or 137) is the unit's `MemoryMax` (class RAM plus 512 MB) killing CH.
The guest's RAM is shmem and fills most of that; read `journalctl -k`
for the `Memory cgroup stats for /guests.slice/guest@<id>` block: `shmem`
near the class size and `file_writeback` or `file` far above `shmem` is
host page cache from the disk, which I-230 (`direct=on`) removed; check
`cat /var/lib/repose/guests/<id>/ch.args` has `direct=on` (a guest last
started by an older hostd does not until it is stopped and started). With
`direct=on` and still killed, `kernel`/`anon` in that block is the
hypervisor itself: a CH bug or leak, not the tenant. The api restarts once
automatically, then leaves it in error with an event.

## hostd: freeze without thaw

`Warning{freeze_timeout}` from the guest and a failed snapshot: hostd lost
the vsock connection or crashed between `Freeze` and `Thaw`; guestd thawed
itself after 10 s so the tenant saw at most a 10 s pause. The snapshot
is marked failed and retried by the api's timer; nothing else to do
unless it repeats, in which case check `repose_host_snapshot_freeze_seconds`
for a slow `lvcreate -s` (pool metadata nearly full).

## hostd: snapshot upload failed

Result `internal: snapshot upload failed: <err>`; the LVM snapshot was
removed regardless. A 403 means the managed identity lost its role on the
`repose-snapshots` container (`az role assignment list`); a timeout means
egress from the host is broken (NAT gateway). The api retries once from
its timer; `SnapshotStale` fires if a running project stays without one.

## hostd: snapshot checksum mismatch

Restore result `internal: snapshot checksum mismatch` (DECISIONS I-462,
I-700): the blob in the store is not the one hostd uploaded, by the
SHA-256 the api recorded in `snapshots.sha256`. hostd downloads the blob
once and hashes it while writing it into the new volume, so the bytes
were written by the time the digest was known: the new volume was then
removed, no guest booted from it, and the project is in `error`. Treat it
as a possible tampering incident, not a retry: do not restore that
snapshot, keep the blob, read the storage account's access logs for
writes to its path after `taken_at`, and record what you find in
`docs/security/`. The project restores from an older snapshot whose
digest matches. A restore that fails this way leaves the project in
`error` with `start` refused (`restore_unfinished`, I-461) until a
restore succeeds.

## hostd: fork point volume left over

`lvs` on a host shows an `fp-<32 hex>` volume more than 30 minutes old.
A fork point is the one snapshot of a source that a same-host fork's
copies clone (DECISIONS I-701); hostd removes it when every copy named in
the fork has restored, after `ForkPointTTL` (30 min) whatever happened,
and at its next start (`reconcile_snapshots` "removed stale snapshot
volume"). Grep `journalctl -u hostd` for `"event":"fork_point"`: "fork
point not removed" carries lvremove's error, usually the pool's metadata
being full or the volume still open. No guest boots from a fork point,
so `lvremove repose/fp-...` is safe once no restore with that point is in
flight (no `restore` op `running` on that host in the api).

## hostd: clone restore refused

Restore result `not_found: the guest a clone copies, <id>, is not on this
host`: the api sent a clone (I-701) for a source that this host no longer
holds, because the source moved, was destroyed, or the host's state lost
it between the api's `FitsOn` and the restore. The copy is in `error`;
`start` on it says to remove it and fork the source again, which the api
then sends as a clone to the source's current host or answers
`snapshot_needed`. `internal: fork point: context deadline exceeded`
means the restore's deadline ran out before the fork point was taken:
the point waits behind every command queued for the source (a stop and
its snapshot upload, a build), or the freeze hung (see "Freeze
timeout"). Each copy's `restore_done`
log line carries `"source":"clone"`, `point_ms` and `clone_ms`; a blob
restore carries `verify_ms` 0, `write_ms` and `fsck_ms`.

## api: every fork takes a snapshot

Forks print `✓ Snapshot of X taken` and restore from Blob although the
source's host has room: the api answered `409 snapshot_needed`. It sends
clones only to a host whose `Hello` named `local_clone` (DECISIONS
I-701). On `repose-control`, `select name, features from hosts`: an empty
array means that host's hostd predates I-701, so switch the host to the
current generation (docs/ops/RELEASE.md); hostd sends `Hello` again on
reconnect and the api stores the features then. A host that lists
`local_clone` and still refuses has no room for the copies by
`scheduler.FitsOn` (memory of every copy that starts, disk for every
copy's volume), which is correct.

## api: project in error after a failed restore

`start` answers `409 conflict` `restore_unfinished` (DECISIONS I-461):
the project's newest restore failed in its build or restore phase, after
the old guest was destroyed; the old volume is gone and the new one was
removed. A restore that failed in destroy_guest is not refused: the old
guest is intact. The user, or an operator with
`repose-admin projects restore`, runs the restore again; the op's `error` says why
the first one failed. hostd removing the failed restore's volume and the
api clearing the old guest's address are both automatic.

## hostd: build exceeds time

`build_timeout: build timed out after 30 minutes while building <name>`
and the CLI exits 10. The named derivation was compiling when
`timeout` fired (the scope's `RuntimeMaxSec` is the backstop 30 s later);
the tenant either pulls a cached variant or accepts the cap. "Build
stuck" and `BuildQueueStuck` above cover a build that ignored the cap.

## Build stuck (no BuildLog line for 10 minutes)

A `Build` op is `running`, its SSE log has not moved, and hostd's
`builds_running` gauge holds. Distinguish a slow build from a wedged one:

1. On the host: `systemctl list-units 'repose-build-*'` shows the scope
   (`repose-build-<revision>` for the build, `-eval` for the evaluation)
   with its `RuntimeMaxSec`; `systemctl status <scope>` shows the `nix`
   process tree under user `nixbuild`. A build is alive when `nix log
   --follow` on its derivation (`journalctl -u hostd | grep build_start`
   names the revision; `nix log <drv>`) still grows.
2. A build compiling something big (a browser, CUDA) is slow, not stuck;
   the 30-minute cap ends it as `build_timeout` naming the derivation and
   the tenant reads it in the CLI. Nothing to do.
3. If the scope is past `RuntimeMaxSec` and still present, systemd's kill
   failed: `systemctl kill --signal=KILL <scope>`; hostd reports
   `build_timeout`. If the `nix` client is gone but `nix-daemon` still runs
   the builder (`ps -o pid,user,etime,args -C nix-daemon`), the daemon lost
   the client's cancellation: `nix build --no-link <drv>` from a root shell
   attaches to the running build so you can watch it, or `systemctl restart
   nix-daemon` kills every build on the host (both hostd builds restart
   from their last substituted path; nothing tenant-visible is lost).
4. `BuildQueueStuck` above covers the metric-level alert.

## Build: cache unreachable

`host_warning{kind: cache_unreachable}` and BuildLog lines `warning:
unable to download 'https://<cache>/...'`. Builds go on from
cache.nixos.org or source; only speed is lost.

1. `curl -sI https://repose.cachix.org/nix-cache-info` from the host. A
   DNS or TLS failure from the host and not from your laptop is the host's
   egress (NAT gateway, `HostWgDown` is unrelated). A 5xx is Cachix; check
   status.cachix.org and wait.
2. If the cache is fine but every host warns, the public key changed:
   `repose.host.overlayCache.publicKey` must equal the key on the cache's
   page, else Nix refuses its narinfos with `signature ... invalid` and
   falls back to building the agents from their release tarballs
   (downloads, not compiles; minutes).
3. `nix store info --store https://repose.cachix.org` proves the host
   reaches it after the fix. The warning is per build and stops by itself.

## Build: base unavailable

`Build` fails `internal: base <rev> unavailable: ...` for every project;
no tenant config changes.

1. `ls /var/lib/repose/base/` on the host. Each directory is a git
   checkout of this repository at a `base_versions.nix_rev`.
2. `clone failed`: hostd's `--base-repo-url` is empty or the repository
   refused it. A private repository needs `repose.host.baseRepo.sshKeyFile`
   pointing at a deploy key delivered like the join token (never in the
   store); `journalctl -u hostd | grep base` has git's stderr. Place the
   checkout by hand from a machine that can: `git clone --no-checkout
   <url> /var/lib/repose/base/<rev> && git -C /var/lib/repose/base/<rev>
   checkout <rev>`, then resend the build with `repose config apply` as
   the user, or the api's `POST .../revisions/:rev/apply`.
3. `checkout failed`: the revision is not in the repository (a
   `base publish` of a rev that was never pushed). Publish a rev that
   exists.
4. `flake.lock` errors: the checkout is not a complete repository
   (interrupted clone). Remove the directory and let hostd clone again.
5. `repository path '/var/lib/repose/base/<rev>' is not owned by current
   user (libgit2 error code = 7)` in the build log: the checkout belongs
   to root and the evaluation runs as `nixbuild`. hostd hands every
   checkout to the build user before evaluating (`chown -R nixbuild:`,
   DECISIONS I-93); seeing this means a hostd older than that, and the
   fix by hand is the same chown.

## Base bump failures

`repose-admin base status <version>` lists projects `failed` with the
error's first line; each has a `base_update_failed` event the user saw.

1. One or two projects failing with `eval_failed` or `build_failed` is a
   fragment that stopped building on the new base (a renamed attribute, a
   removed package). The project keeps its old base and is skipped by
   later bumps until the user's next successful `repose config apply`;
   nothing to do on the platform side, but the error text tells you which
   nixpkgs change caused it.
2. Many projects failing the same way is the base's bug: `repose-admin
   base rollback <previous version>` re-applies the previous closure to
   every project the bump reached (still rooted, so no rebuild), then fix
   the base and publish again.
3. `needs_reboot` is not a failure: the kernel changed, the guest was
   built and the user decides when to reboot (`repose config apply
   --reboot`); `repose status` says `base X (Y ready; reboot when
   convenient)`.
4. A bump that never started: the daily job runs at 04:00 UTC (05); a
   `--security` publish runs at once. `repose-admin ops list --state running`
   shows the queued builds and their `not_before` times, spread over 24 h
   (2 h security), two per host at a time.

## Closure collected under a running guest

`Warning{kind: store_path_missing}` from a guest, or a tenant's shell
saying `No such file or directory` for a store path. The host garbage
collected a path the guest's running system references, which means its
GC root was missing (a hostd bug) or was removed by hand.

1. `ls -l /nix/var/nix/gcroots/repose/` on the host: the guest's root is
   `<guest_id>` and the newest three revisions are
   `rev-<project_id>-<revision_id>`; `nix-store --gc --print-dead | grep
   <closure>` is empty when the closure is protected.
2. Rebuild the revision (deterministic) by applying its config again:
   `repose config apply` on the project, or the api's
   `POST .../revisions/:rev/apply`, sends `Build` with the same fragment
   and base and hostd re-roots the result. `projects` has no `rebuild`
   subcommand. A guest that only lost a leaf package keeps running from page
   cache and picks the path up at its next `switch`; one that lost its
   `init`, kernel or a service binary is wedged: `repose-admin projects
   restart <id>` (stop **without** a snapshot, then start) boots it from the rebuilt
   closure.
3. Find why the root was gone: `journalctl -u hostd | grep gcroot`
   (hostd logs every root it sets and removes) and the weekly
   `nix-gc.service` run time. A root removed by hand is an audit finding.

## hostd: command for unknown guest

`not_found: guest <id> not on this host`. The api's placement and the host
disagree, usually after a restore onto another host that was not recorded.
`repose-admin hosts reconcile <host>` does not fix this: it never reads a
Hello, and nothing in the api rewrites `projects.host_id` from one. Correct
the placement with the restore that records it (`repose-admin projects
restore <id> --latest --to <host>`) or by moving the project
(`projects move <id> --to <host>`); until the row matches the host that
holds the guest, the guest stays unreachable.

## hostd: state.db corrupt or lost

hostd refuses to start and logs the path. Move the file aside and run
`hostd reconcile --rebuild` (alias `--from-api`): it rebuilds the guest
table from `/var/lib/repose/guests/*/guest.json`, `lvs` and
`systemctl list-units 'guest@*'`, then the next Hello lets the api
reconcile its own view. `hostd guests` must match `lvs vg-guests` and the
unit list afterwards. Command results are lost, so the api may re-send
commands; every command but Exec re-executes safely.

## hostd: two hostd processes

The second prints `hostd already running` and exits 1: bbolt holds a
file lock on `state.db`. Nothing to do; `systemctl status hostd` shows
the real one.

## api: login service unavailable

The CLI prints `login service unavailable, retry in a minute`; the api
logs `request` lines with status 401 and the message `identity provider
unavailable`. Logto's JWKS could not be fetched and the cached copy is
older than 24 hours (fresh copies are served for up to an hour without a
fetch).

1. `curl -s https://accounts.herakraft.co/oidc/jwks` from the control VM.
   Logto down: it is the owner's instance on their personal server (I-84).
   A 200 here means the api container cannot reach it (DNS or egress from
   the Coolify network).
2. The api recovers on the next request once the fetch succeeds; nothing
   to restart.

## api: could not create your account

A first sign-in failed with `internal: identity provider unavailable`
and no user row exists. The Management API call
(`GET <issuer>/api/users/<sub>` with the M2M client) failed.

1. Check `LOGTO_M2M_CLIENT_ID/SECRET` on the api app and that the M2M app
   in Logto holds the Management API `all` scope.
2. The user retries; the api creates the row on the first successful
   lookup. Nothing is half-created.

## api: no capacity right now

An op ended `capacity`; `repose_api_schedule_total{result}` rose on
`no_capacity`, or on `no_cpu` when the CPU term alone refused (I-736);
the CLI printed `no capacity right now; you have not been charged`.

1. Which term refused is in the api's `schedule_fail` line: `reason` is
   `no_cpu` when a host had the memory and the pool room but was already
   committed past 1.5 guest vCPUs per physical core, `no_own_host` when
   the account owns its host and that host could not take the machine
   (below), `no_runtime_host` when the project is an erofs one and no
   ready host names the `erofs` feature with an image for its arch
   (DECISIONS I-1464: publish one with `repose-admin base publish
   --format erofs`, or switch a host that runs erofs guests; waiting does
   not clear it), and `no_capacity` for every other full fleet.
2. `repose-admin hosts list`: no host is `ready` with free memory above
   the reserve for the class, pool room for the volume, and cores for the
   class's guest vCPUs. Draining, unreachable and stale-heartbeat hosts
   do not count. For the CPU term, `repose-admin seats` prints what the
   fleet's cores allow, and `select name, cores from hosts` against
   `host_reservations.vcpus` is the per-host figure.
3. Add a host (11 §5) or undrain one. The user runs `repose run` again;
   the project is in `error` with `last_error = capacity` until then. A
   `no_cpu` refusal does not clear by waiting: a project keeps its host
   for life, so only a guest on that host stopping, or another host,
   frees the cores (`HostCPUSaturated` is the same wall seen from the
   other side).

## api: a user's own host could not take their machine

An op ended `capacity` with the message `your host <name> is <state>` or
`you own no host yet`, and `repose_api_schedule_total{result}` rose on
`no_own_host` (DECISIONS I-1366). This is not a fleet problem and not
yours to fix: the account owns its hardware, and placement will not put
its projects on a host repose runs, so the machine waits for the user's
own host.

1. `repose-admin hosts list` shows the host under the account's handle in
   the OWNER column. Its state is the whole answer: `registering` means
   the join token was minted and the machine has never called `Register`
   (the install step was not run, or it failed); `unreachable` means it
   registered once and has missed heartbeats for 90 seconds, which for a
   machine at home is switched off, asleep or off the network;
   `draining` means a removal is in progress; `ready` means it answered
   and had no room for the class.
2. Nothing to do on our side in the first three cases. The user's own
   surfaces say it: the dashboard's Hosts page and `repose host ls` show
   the state and the last heartbeat, and the op's message names the host.
3. `ready` with no room is the user's machine being full. `select slug,
   class, state from projects where host_id = '<id>'` is what is on it;
   they stop one, or take a smaller class.
4. There is no alert on this and there should not be: a Mac mini asleep
   at 3 a.m. is not an incident. `repose_api_owned_hosts{state}` is the
   fleet-wide count of owned hosts by state if you want to see how many
   are quiet.

## dashboard: up but the "Cannot reach the API" bar is showing

The dashboard itself is fine (its `/healthz` is separate from the api's);
the bar (08-dashboard.md 5.5/6) means the browser's last request to
`PUBLIC_API_URL` either failed at the network level or came back 5xx.

1. Check the api from outside the browser: `curl -i
   https://api.repose.run/v1/healthz`. A non-200 or a hang points
   at the api's own runbook rows above (Postgres down, Key Vault
   unavailable) rather than the dashboard.
2. If that curl is fine, it's CORS or the wrong origin: open the browser
   console for a `blocked by CORS policy` message, and check
   `PUBLIC_API_URL` in the dashboard's Coolify environment matches the
   api's real origin exactly (scheme and host). The api sends
   `Access-Control-Allow-Origin: *` on every `/v1` route (I-79); a proxy
   or CDN in front of it that strips that header reproduces this
   symptom.
3. The bar clears on its own once a poll succeeds; polling backs off to
   60 s while it thinks the api is unreachable (5.3), so a fixed api can
   take up to a minute to clear the bar, or reload the page to force an
   immediate recheck.

## dashboard: sign-in loop

The browser bounces `/` → `/callback` → `/` without ever reaching
`/projects`, or keeps landing back on `/` after visiting a page while
signed in.

1. Open the browser console during the loop. `handleSignInCallback` failing
   (auth.svelte.ts) means either the code was already consumed (a page
   refresh on `/callback`, or a browser prefetch hitting it twice; see
   `data-sveltekit-preload-data="hover"` in app.html) or `PUBLIC_LOGTO_APP_ID`
   / `PUBLIC_LOGTO_ENDPOINT` don't match the Logto application the CLI and
   dashboard were both registered under.
2. If it loops without reaching `/callback`, `signIn()` itself threw,
   almost always because `PUBLIC_LOGTO_ENDPOINT` is unset or unreachable
   from the browser (check it the same way as the api origin above; Logto needs
   the same cross-origin discovery fetch the api does).
3. A signed-in user may stay on `/`: the landing page no longer redirects
   (DECISIONS I-330) and shows **Dashboard** instead of **Sign in**. If a
   signed-in user still sees **Sign in** there, or a private page never
   renders, confirm `authState.authenticated` resolves (it stays
   `undefined` forever if `initAuth()` threw); the cause is not Logto.

## api: op stuck waiting for host

`GET /ops/:id` stays `running` and the CLI shows `waiting for host`. The
host's stream dropped mid-command.

1. `repose-admin ops list --state running` and `hosts list`: the host's
   heartbeat age. Under 90 s: hostd reconnects with backoff and the api
   re-sends the command on `Hello` with the same command_id
   (`command_resend` in the log); nothing to do.
2. Unreachable for more than 10 minutes: the op fails
   `host_unreachable`, the project goes to `error`. See
   "HostUnreachable"; `repose-admin projects start` once the host is back.

## api: build failed

The revision is `failed` with the Nix error and `fragment_line`; the CLI
exits 10. The guest is untouched and the previous revision stays applied.
`repose-admin ops log <op>` has the full output (`build_logs`, secret
values already redacted). A fragment that contains a current secret value
is refused before the build with `invalid: fragment contains the value of
secret NAME`.

## No notifications arriving

A user reports nothing on their phone or in their inbox for an agent that
reported something. A finished turn notifies nobody since I-688; only
`repose-notify --done`, a question, a message, a permission prompt or an
error does.

1. `repose status` / `GET /projects/:id/events` first: if the event is not
   there, the problem is upstream of the outbox (the hook never
   fired, or the guest never reached the api). Check `guestd_ok` in the
   project's signals (`GuestdLost` if it is false) and, on the guest,
   whether `/run/repose/hooks.sock` exists and the agent's wrapper
   ran `repose-agent-setup` (`grep repose-hook` in the agent's own hook
   config file, `guest-conventions.md` "Agent wrappers").
2. If the event is there but `delivered` has no key for the channel: the
   outbox has not picked it up yet, or the channel is disabled
   (`notify_email` false, `ntfy_url` null, `gchat_url` null or
   `gchat_broken_at` set) or over the 30/hour rate cap
   (`kind = 'notifications_paused'` events on the project in the last
   hour). `repose_api_outbox_lag_seconds` rising (the age of the oldest
   due row; `NotifyFailing` pages past 5 minutes) means the worker itself
   is stuck: it holds
   `db.LockOutbox`, so look for `select pg_advisory_lock_...` on the wrong
   replica or a stuck transaction; only one replica runs it
   (`api: rollup or expiry not running on one replica` is the same shape
   for a different job).
3. `held` means the owner was at the machine when it was due (a tmux
   client or an SSH session in the project's latest sample, I-689): it
   goes out when they leave, or 10 minutes after the event. `dropped:
   resolved` means what it reported was over before it went out (the
   question closed, or the agent moved past the permission prompt);
   nothing to fix. `select ts, tmux_clients, ssh_sessions from
   meter_samples where project_id = '<id>' order by ts desc limit 3`
   shows the presence the worker saw.
4. If `delivered[channel]` says `"error: ..."` or `"failed: ..."`, the
   channel-specific entries below have the fix. The text after the colon
   is a few words (`the server answered 403`, `no answer within 15
   seconds`, `could not connect`), never the URL (I-691); Loki's
   `notify_fail` lines carry no more. Nothing to do if it says a
   timestamp: delivery succeeded and the miss is client-side (a stale
   ntfy subscription, a spam folder).

## repose-ask never gets its answer

A user answered an agent's question (ntfy button, email link, dashboard,
`repose reply`) and the agent is still waiting, or `repose-ask` exited 5
(DECISIONS I-244, I-245). Every step logs ids and states only, never the
question or the answer; grep by `question_id`.

1. `select state, answered_via, delivery, delivered_at, deliver_attempts,
   deliver_next_at from questions where id = '<id>'`. `pending` means the
   answer never landed: the reply link said why (expired, already
   answered), or the dashboard/CLI got a `409`.
2. `answered` with `delivered_at` null and `deliver_attempts` rising: the
   worker (api grpc process, advisory lock 1010) sends `AnswerQuestion`
   every 30 s. `command_send` lines with `kind=AnswerQuestion` and no
   `command_result` mean the host is not connected or hostd is older than
   I-244 (it answers `invalid_argument: unknown command`, which the api
   logs as the result and retries; switch the host). `result=guest_unresponsive`
   means guestd is not answering (`GuestdLost`).
3. `delivery = gone`: the guest no longer knew the question: it rebooted
   or stopped, and the ask ended with it. `given_up`: 25 hours without an
   acknowledgement. `guest`: the guest closed it itself (timeout or
   Ctrl-C) before the answer came.
4. On the guest, `ls /run/repose/questions` lists what guestd holds (root
   only), and `journalctl -u guestd | grep agent_question` shows it opened
   and closed. `guestd call answer-question '{"questionId":"<id>","status":"answered","answer":"..."}'`
   delivers by hand; the user's text is theirs, so ask before typing it.

## ntfy failing

`delivered.ntfy` carries `"error: ..."` (retrying) or `"failed: 404"` (not
retried, DECISIONS §5's 4xx rule) and the settings page shows a warning.

1. A 4xx (`400`, `404`) means the URL is wrong or the topic does not exist
   on that server any more: the user re-pastes it from
   `repose notify set ntfy <url>`, which sends a test push
   (`POST /me/notify-test`) so a wrong URL is caught immediately rather
   than on the next real event.
2. A 5xx or timeout retries on the schedule in `13-notifications.md` §5.5
   (7 attempts over roughly 24 h) before `failed`; a self-hosted ntfy
   server that is down for longer than that needs the user to re-set the
   URL once it is back, which requeues nothing retroactively: only new
   events are affected.
3. `repose_api_notify_total{channel="ntfy",result="failed"}` rising across
   many users means a widely-used relay (`ntfy.sh`) is down, not a
   per-user URL problem; check its status page before debugging further.

## Resend failing

Every email `delivered.email` value is `"error: ..."` or `"failed: ..."`
across many users at once (a per-user failure is `email: "user has no
address"`, permanent, and not a Resend outage).

1. Resend's status page and `RESEND_API_KEY`'s validity
   (`repose-admin` has no direct check; a `401` in the api's logs under
   `event=notify_fail` for the email channel is the tell; Resend's API key
   is a Coolify secret, `ops/coolify/api.env.example`).
2. A `429` retries like any 5xx (the sender treats both as retryable); a
   sustained `429` means the account's Resend rate limit needs raising.
3. `repose_api_notify_total{channel="email",result="failed"}` over 5
   percent in 10 minutes is `13-notifications.md` §6's alert threshold;
   page on it rather than waiting for a user to report silence.

## api: secret service unavailable

`PUT /secrets` returned `internal: key service unavailable`;
`repose_api_keyvault_errors_total` rose. Guest starts retry for 30
minutes (`op_retry` in the log) before failing with the same message.

1. `az keyvault key show --vault-name <kv> --name repose-dek-kek` with the
   api's identity; a 403 means the access policy lost the api's object id
   (11 §Key Vault); a timeout means egress from the Coolify VM.
2. Reads keep working from the 10-minute DEK cache; writes and cold starts
   do not. Nothing to restart once Key Vault answers.

## api: Postgres down

`/healthz` returns 503 (`db unreachable` or `migrations pending`) and
Coolify stops routing; host streams drop and hostd buffers samples for 60
minutes. Fix the database (Coolify's Postgres resource, disk, or run
`repose-admin db migrate` for the pending case); the api needs no restart.

## api: rollup or expiry not running on one replica

`rollup: not leader` (`rollup_skip`) means another replica holds the
advisory lock; only one runs the hourly rollup, the outbox, snapshot
expiry and the ops driver. Expected with two replicas. If no replica logs
`rollup_done` for two hours, `RollupLag` fires: `repose-admin billing
rollup` runs it by hand.

## api: snapshot deleted under a restore

Cannot happen by construction: the restore op marks
`snapshots.restoring_op_id` inside the same row lock the expiry job takes
with `for update skip locked`, and the job skips rows a restore holds. If
a restore fails with `not_found: snapshot was deleted`, the snapshot had
expired before the restore was enqueued; pick a newer one.

## api: duplicate results or events

Ignored by design: `ops.command_id` is unique and a result for a finished
command logs `duplicate or unknown result ignored`; `events.host_event_id`
is unique and hook events collapse on `(project, agent, kind, second)`.
Nothing to do.

## api: user reports "account suspended"

`forbidden: account suspended` on every route but `GET /me` and the
billing portal. `repose-admin users show <handle>` for the reason;
`users unsuspend` reverses it.

## Suspend a user

`repose-admin users suspend <handle> --reason "..."`: stops all their
guests (with snapshot), sets `billing_status = suspended`, revokes their
certificates, and writes an audit row. **`--retain` does nothing beyond
appearing in that audit row**: nothing reads it back, and nothing deletes a
suspended account's data on a schedule keyed to the suspension, so there is
no automatic 30-day clock to hold off and no hold to place. If a dispute
needs the data kept, it is kept by not deleting it (I-1076).

## CLI: user cannot log in

`repose login` never completes: the browser flow times out after 5
minutes, or device code polling reports `authorization_pending` forever
and then `device code expired`.

1. Ask which path they used. Loopback (PKCE): a corporate firewall or a
   browser extension can block `http://127.0.0.1:<port>/callback`;
   `--no-browser` (or `REPOSE_NO_BROWSER=1`) forces device code, which
   only needs outbound HTTPS.
2. `curl -s https://accounts.herakraft.co/oidc/.well-known/openid-configuration`
   from the user's machine: a failure here means the CLI cannot
   start (`Cannot reach <issuer>`, exit 1), independent of the flow.
3. Confirm the `repose-cli` Native application in Logto still has the
   loopback redirect (`http://127.0.0.1:*/callback`) and device flow
   enabled (`ops/AZURE-SETUP.md` step 12); a removed or misconfigured app
   answers `invalid_client` on the token exchange.
4. `repose logout --purge` clears any half-written `credentials.json` or
   `~/.ssh/repose/` state before retrying.

## CLI: certificate rejected

`repose run`/`attach`/`open` gets a gateway banner (`certificate not
valid for this project`, or a stopped-project banner) instead of a shell,
or `POST /certs` itself fails.

1. `repose certs`... there is no such command; the certificate lives at
   `~/.ssh/repose/id_ed25519-cert.pub`. `ssh-keygen -L -f
   ~/.ssh/repose/id_ed25519-cert.pub` shows its principals and expiry;
   confirm the failing project's id is in `Principals` and `Valid` has
   not passed (12h lifetime, R3-9).
2. A missing or expired principal means the cert predates the project
   (created on another machine, or before this project existed locally):
   delete the cert file and re-run; `ensureCert` reissues one covering
   every project the account has.
3. `POST /certs` answering `rate_limited` (10/min) is expected under
   rapid repeated runs; the CLI reuses the certificate on disk if it still
   has validity and only warns. If none is on disk yet, wait a minute.
4. A banner that is not one of the two above (gateway-side rejection, not
   yet built as of 07-cli.md's landing; see 06-gateway-edge) surfaces
   verbatim with exit 1; file it against the gateway, not the CLI. Since
   DECISIONS I-149 the CLI re-issues the certificate once on its own when
   the gateway answers `Permission denied` before giving up.
5. `Enter passphrase for key '~/.ssh/id_ed25519'` on every command is a
   CLI from v0.1.4 or earlier, which certified the user's own key; a
   current CLI uses `~/.ssh/repose/id_ed25519` (no passphrase) and moves
   over by itself on its next command. Upgrade with `install.sh`.
6. `ssh <slug>.repose` from a plain terminal does not resolve: the CLI
   prints why after every `run` (the `Include` line is after a `Host`
   line, or `~/.ssh/config` is a read-only link, I-151) with the exact
   line to add; `ssh -G <slug>.repose | grep -i hostname` must say
   `ssh.repose.run`.

## CLI: SSH timeout after running

`<name> is running but did not answer ssh in 60 s.` after the API already
reports the project `running`.

0. Was the machine resting? `hostd guests --json`, or
   `repose-admin projects show <id>` for `guest_resting`. If it was, this
   is "GuestWakeFailed" and the wake is the procedure; the steps below
   are for a machine that was never paused. The same message is printed
   for both cases (`internal/cli/run.go`), so the message does not tell
   you which. If a user quoted a different refusal, "Gateway relay
   failures" maps the exact text to its cause.
1. The guest reached Ready, so `repose logs --kind console` has nothing
   of this boot (it keeps only boots that never reached Ready, I-592).
   On the host, `tail -n 200 /var/lib/repose/guests/<guest_id>/console.log`
   shows whether sshd started.
2. `repose status` for `sessions`/`tmux clients`: if the API's state is
   stale (host lost contact), `repose-admin hosts list` (the `HEARTBEAT`
   column) and, on the host, `hostd status` tell you whether the host
   itself is reachable — `hosts` has no `show` subcommand, and the host
   has no `hosts` command at all; a `sessions` count that never reflects change means the
   API's view of the guest is the stale part, not SSH.
3. Retry `repose run`/`attach` once more before escalating: the 60s
   window is short on purpose so an agent's user is not left staring at
   a hang; the guest is likely still coming up.

## CLI: a laptop tool is missing in the guest

Expected since DECISIONS I-1890: `run` installs none of the laptop's
tools, script commands or runtime pins. The user or the agent installs
it on the machine (`sudo apt-get install`, `mise use -g`, `npm i -g`,
`go install`, `uv tool install`). A NixOS machine still has the old
installer and finishes a list it already holds:
`~/.repose/tools-install.log` and `systemctl --user status
repose-tools-carry` there say what it did.

## BillingWebhookRejected

Five or more deliveries in ten minutes failed the Standard Webhooks
signature check (`webhook-id`, `webhook-timestamp`, `webhook-signature`;
`webhook_received` lines with `result=bad_signature`; the body is never
logged). Two causes, in order of likelihood:

1. **`POLAR_WEBHOOK_SECRET` is not this endpoint's secret.** Polar's
   dashboard > Settings > Webhooks shows the endpoint and its secret; a
   sandbox secret on a production deployment, or a second endpoint, is
   the usual cause. Paste the right one into the Coolify environment of
   `api` and `api-grpc`. During a rotation the api accepts the old and the
   new secret side by side (`billing.NewWebhooks` takes extra secrets), so
   no delivery is lost.
2. **The clock.** A `webhook-timestamp` more than five minutes from the
   api's clock is refused. Check NTP on the control VM before anything
   else.

While it fires, no subscription or order event is applied: accounts do
not move to `past_due`, back to `active`, or to `trial` after a checkout.
Polar retries a failed delivery with backoff; past its retries, the
endpoint's delivery list in the dashboard redelivers the missed events,
and the `billing_events` primary key (the `webhook-id`) drops the ones
that did arrive.

Polar disables an endpoint after ten failed deliveries in a row and
emails the organization's members. `repose-admin billing polar-bootstrap`
enables it again; the events it skipped can be redelivered from its
delivery list, or Polar resends a subscription's state on any change to
it (a metadata update is enough). Events about customers or products
repose does not know, such as a sandbox test's in the shared
organization, are acknowledged and do not count (I-678).

If neither is true, someone is posting at the endpoint. It is
unauthenticated by design (the signature is the authentication) and a
forged body cannot pass, so this is noise rather than an incident; the
rate limit in front of the api is the answer if it becomes constant.

## OverageChargeFailed

`repose_api_billing_overage_charges_total{result="error"}` moved: the
hourly job computed a period's egress overage, recorded it in
`overage_charges`, and Polar refused the event ingest (`overage charge
failed` lines with `result=error` carry Polar's status and message). The
row stays without `sent_ref` and the period is not marked charged, so the
next hourly tick sends it again under the same external id
(`overage:<subscription>:<period start unix>`), which Polar dedupes; a
resend never doubles a line (DECISIONS I-604). Waiting for the tick is
enough; `overage-now` only sends sooner.

```
repose-admin billing show <handle>              # "overage lines": the period, the GB, the cents, "sent -" until Polar accepts it
repose-admin billing overage-now <handle>       # sends this period's line now instead of at the next tick
```

Read Polar's error first: a 401 or 403 is the token (expired, revoked or
missing a scope; fix `POLAR_ACCESS_TOKEN`), a 404 or 422 naming the
customer means the account has no Polar customer under its user id
(compare `show`'s "polar customer" with the dashboard), and a 5xx is
Polar's and passes. The tick sends within three hours of `period_end`,
which leaves three tries before Polar makes the renewal order. After the
renewal the tick keeps sending every earlier period's unsent line as
recorded, and Polar bills it on the following period's order, a month
late. The meter's
quantities (`GET /v1/meters/{id}/quantities` for the customer) show what
Polar has counted.

## CheckoutFailing

`repose_api_billing_checkout_failed_total` moved: Polar refused or failed
to create a checkout, and the buyer saw "Payments are down. Try again in a
few minutes." with a 502 `payments_down` (DECISIONS I-1928). The alert
fires on the first failure and stays firing for the hour. Nothing was
charged and nothing needs cleaning up; the buyer tries again.

Read the api's `billing_checkout_failed` lines in Loki; `polar_status`
is Polar's HTTP status, 0 when Polar never answered:

- 401 or 403: `POLAR_ACCESS_TOKEN` is dead or missing a scope (the
  2026-11-30 outage). Make a new organization token in Polar, set it in
  Coolify on the api, redeploy.
- 404 or 422: a product id (`POLAR_PRODUCT_*`) points at a product Polar
  archived or that belongs to another organization.
- 5xx or 0: Polar's side or the network; it passes. Check
  status.polar.sh.

After the fix, a checkout from `/billing` on any account opens Polar's
page; that is the check.

## BillingStopped

`repose_api_billing_stops_total` moved: the api stopped a tenant's running
machines by itself, with a snapshot, for one of three reasons (the label):

- `past_due`: three days after a failed payment (PRICING.md "Failed
  payments"); the account is `suspended` with `suspended_reason =
  billing`, `billing_stopped` went to the user, and a payment lifts it by
  itself (`order.paid`).
- `ended`: the subscription reached its end (cancelled at period end, or
  Polar revoked it after its retries); `subscription_ended` went to the user; the account
  is `none` and a new checkout is the way back.
- `egress`: the period's egress passed four times the plan's allowance;
  `egress_stopped` went to the user; starts are refused with
  `egress_limit` until `period_end`, or sooner on an upgrade.

Nothing is deleted for 30 days. `repose-admin billing show <handle>` shows
which; the `events` table has the email that went out. There is nothing to
fix unless the reason is wrong: an `egress` stop for a tenant with a
legitimate workload is a conversation about a bigger plan, not a bug.

## Customer disputes a charge

`repose-admin billing show <handle>` first: the subscription, its plan and
status, the period, what ran (hours per class), the disk allocated, the
period's egress and the overage arithmetic
(`ceil(egress GB - included) x 5 cents`), and the overage lines recorded
with the sent ref of each. Then Polar's dashboard for the order itself
(Sales > Orders): its lines are the plan's monthly price, less the
introductory discount while it runs, tax for the buyer's country
(Polar's, as merchant of record), and at most one metered `Egress
overage` line for the period's GB over the allowance.

The three that come up:

- **"I was charged after I cancelled."** Cancelling ends the plan at
  `period_end`; the charge on the day of cancelling is that period's
  renewal if it fell on the same day. `show` prints `cancels at`; Polar's
  order list shows the timing. A refund within 14 days of the first
  charge is policy (PRICING.md "Refunds"); a renewal is not refunded for a
  part period.
- **"What is this egress line?"** `repose-admin billing explain <project>
  <hour>` for any hour of the period prints the period egress over every
  project of the account and the arithmetic to the cent; the Abuse
  dashboard's per-project egress panel shows which project sent it. The
  line is one per period and matches `overage_charges` exactly.
- **"I did not use it."** A plan is not metered: the month costs the same
  with the machine stopped. `show` prints the hours anyway; a user who
  wants to stop paying cancels, and the plan runs to the period's end.

A refund is made in Polar's dashboard (Sales > Orders > the order >
Refund), where it lands on the same card; record the reason in the
refund's reason and comment in Polar, which is the trail. A refund
cancels the plan it was for. Polar may also refund an order within 60
days on its own to head off a chargeback; that cancels the subscription
too, and the webhook follows.
Nothing in `usage_hours` or `overage_charges` is edited: they are the
record of what was used and what was sent.

## `polar-bootstrap` answers 401 Unauthorized

*Symptom.* `repose-admin billing polar-bootstrap` fails on its first
call with Polar's `401`, whatever the token.

Polar's tokens do not say which environment they belong to (I-604), and
the two environments are separate installations with separate tokens: a
**production** organization access token is not a credential in the
sandbox and gets 401 there, and a sandbox token gets 401 in production.
Nothing in the token's text distinguishes them, so this is not
something to work out by looking at it.

1. `POLAR_ENVIRONMENT` says which API the token is used against
   (`sandbox` is `https://sandbox-api.polar.sh/v1`, `production` is
   `https://api.polar.sh/v1`). Check which one is set where the command
   runs.
2. A token is made in the dashboard of its own environment:
   `sandbox.polar.sh` for a sandbox token, `polar.sh` for a production
   one. The owner holds both; using the wrong one is the usual cause.
3. Production needs `--production` as well, which is a separate guard
   against bootstrapping the real catalog by accident, and answers
   "this is Polar's production environment" rather than 401.

(Hit on 2026-11-19: the first token handed over for the sandbox was a
production token.)

## The Own hardware plan is not offered, or a checkout for it is refused

*Symptom.* The Billing page shows the three plans and no Own hardware
row, or `POST /billing/checkout` with `{"plan": "own"}` answers `400
invalid` `plan must be solo, plus and pro`.

That is the plan's switch working (DECISIONS I-1364): the api sells a
plan only where it has a Polar product id for it, and
`POLAR_PRODUCT_OWN` is the only optional one. The deployment has not
pasted it.

1. `repose-admin billing polar-bootstrap` against that environment's
   Polar organization prints the whole `POLAR_*` block, including
   `POLAR_PRODUCT_OWN=prod_...`. It creates the product if it is
   missing and finds it on every rerun.
2. Paste that one line into both api apps' environment (`api` and
   `api-grpc`) in Coolify. Coolify restarts them itself.
3. `GET /billing` then lists the plan and the dashboard draws its row;
   nothing else changes, because the hosted plans' ids did not move.

A subscription that already exists on the plan keeps working where the
id is unset: the webhook needs the id to map the product, so a
deployment that has never had it set records such an event as foreign
(`billing_events.error` naming the product). Set the id and redeliver
the event from Polar's delivery list.

## Move a user between plans by hand

The dashboard's plan page (`POST /billing/plan`) is the only path a user
has: Polar's customer portal has plan changes turned off. An upgrade
takes effect at once with the prorated difference charged now; a
downgrade is scheduled for `period_end` and refused while the account
would not fit. By hand, when the user cannot reach the dashboard or Polar
refused the change:

1. In Polar's dashboard, Sales > Subscriptions > the subscription, change
   the product to the other plan's (`POLAR_PRODUCT_SOLO`,
   `POLAR_PRODUCT_PLUS` and `POLAR_PRODUCT_PRO` in the api's environment
   name them), with proration "invoice" for an upgrade and "next period"
   for a downgrade. The API call is `PATCH /v1/subscriptions/{id}` with
   `product_id` and `proration_behavior`.
2. Polar sends `subscription.updated`; the webhook writes the new plan
   and seats on the `subscriptions` row (a downgrade as `scheduled_plan`
   from Polar's `pending_update`) and emails `plan_changed`.
   `repose-admin billing show <handle>` confirms the plan within a minute.
3. If the webhook is down (BillingWebhookRejected), the row lags Polar.
   Do not edit `subscriptions.plan` by hand: fix the webhook and redeliver
   the event from the endpoint's delivery list; the row follows.

A change between the Own hardware plan and a hosted one is refused by
the api (`409 conflict`, `detail.reason = plan_kind`) and must not be
made by hand in Polar either: the two sell different things, and the
webhook would write a plan whose figures do not match what the account
is running (I-1364). The user cancels and checks out the other plan
when the period ends.

A downgrade that Polar accepts while the user runs more than the smaller
plan allows is not a problem for the api: the next start is refused with
`plan_limit` naming the machines, and running ones keep running until
stopped. `SEATS_TOTAL` bounds upgrades: with no free seat the api refuses
`no_seat`, and by hand you would be overselling the host.

## Polar API version

Every request to Polar and the webhook endpoint pin `Polar-Version:
2026-10` (`billing.APIVersion`, DECISIONS I-604). Polar removes a version
about nine months after it becomes current, so the pin has to move before
July 2027, and sooner if Polar announces an earlier removal:

1. Read Polar's changelog for the versions between, and change
   `billing.APIVersion` in `internal/billing/polar.go` (and the header in
   `ops/polar/subscription.sh`) with whatever the payloads changed.
2. Rerun `ops/polar/bootstrap.sh` against the sandbox and then production;
   it finds the webhook endpoint and PATCHes its `api_version` to the new
   pin, creating nothing else.
3. Run `TestPolarSandbox` (`internal/billing/polar_sandbox_test.go`)
   against the sandbox, end to end with `REPOSE_POLAR_E2E_LISTEN`, before
   the change ships.

## Claude asks for a login in every project

A tenant logged in to Claude Code in one machine and another still asks,
or all of them ask again at once.

1. In the machine that asks: `repose-admin exec <id> -- findmnt
   /home/dev/.claude/.credentials.json`. No output means the share is not
   mounted: `journalctl -u repose-claude-auth -b` in the guest says why
   ("no Claude login share on this host" = no `claude-auth` tag).
2. On the host: `systemctl status virtiofsd-auth@<guest id>` and
   `grep claude-auth /var/lib/repose/guests/<guest id>/ch.args`. The tag is
   only attached when that unit came up before the hypervisor; hostd logs
   `auth_share` with the reason when it did not (a guest with no user id
   has no share by design). A restart of the project (`repose stop`, then
   `start`) retries.
3. All machines asking at once after they worked: the file was emptied or
   corrupted (an agent, or a refresh cut off by a host crash mid-write).
   `ls -l /var/lib/repose/users/<user_id>/claude-auth/` shows its size; do
   not open it. The tenant runs `/login` once in any machine and every
   machine is signed in again.
4. Every refresh failing right after a base publish with a new Claude
   Code: the in-place fallback may be gone. `ops/dev/claude-auth-trace.sh`
   in an e2e machine shows it; roll the base back (DECISIONS I-278).
5. The share is the user's own 16 MiB volume (DECISIONS I-464):
   `findmnt /var/lib/repose/users/<user_id>/claude-auth` on the host must
   show `/dev/mapper/vg--guests-auth--<user_id>`. `df -h` and `df -i` on
   that path show a full volume (a guest wrote junk there); it fills only
   that user's share. `auth_share` with `no space` or a mount error means
   the guest booted without the share. After the release that brought the
   volume, each user signs in once more per host: the old share was
   renamed `claude-auth.legacy/` and is swept once none of their guests
   runs.

A user's directory is removed by hostd 30 days after their last guest on
that host (`auth_share_sweep`). To turn the share off host-wide, set
`repose.host.claudeLoginShare = false` and switch the host (hostd then
runs with `--claude-login-share=false`): guests started after that boot
without it and keep a login of their own.

## A Mac appliance that does not join

`repose host ls` says `waiting` long after the user ran the install
step. The machine is theirs, so the first reads are theirs too; what to
ask for, and what each answer means:

1. `launchctl print gui/$(id -u)/run.repose.appliance` on the Mac, or
   `pgrep -x vfkit`: the VM is not running when neither answers;
   `~/Library/Logs/repose/launcher.log` has vfkit's refusal (nested
   virtualization needs macOS 15 and an M3 or later, which `repose host
   add` checks; a `disk.raw` missing or truncated is a failed download,
   run `repose host add` again).
2. `~/Library/Logs/repose/console.log`: the appliance's console. `repose-launcher-join`
   logs `join_token_written` and `hub_bootstrap_written` at the first
   boot; `no_join_file` means the share did not mount or the step's
   argument was never written (run the step again); `join_invalid` means
   the argument was damaged in the paste (a new `repose host add` after
   `host rm`); `join_ignored reason=registered` means this appliance
   already registered, under this or an earlier name.
3. `repose-host-net` on that console: `hub.json applied: wg0 configured
   for registration` is the bootstrap tunnel up. Then `repose-register`
   every 30 s: a network error is the edge not peering the host yet, or
   not any more. On the edge, `wg show wg0 peers` has the bundle's public
   key within 30 s of `repose host add`; `GET /internal/hosts` lists the
   host while its token is live (24 hours). An expired token is the
   common cause after a day: `repose host rm`, `repose host add`, the
   step again. Exit 3 is a token the api refused (used or invalid): the
   same remedy.
4. On the api, `host registered` for the host id, then `host connected`
   within a minute; between them wgsync swaps the peer to the
   registration's key (`wgsync added peer` and `removed peer` on the
   edge). A host that registered and never connected is a tunnel that
   did not come back on the new key: the edge's `wireguard-wg0` restarted
   (every host peer is gone until wgsync's next pass, I-1382's comment)
   or the Mac went to sleep, which `repose host run`'s `caffeinate`
   prevents only while the VM runs.

Nothing here reads anything of the user's: the console log carries the
appliance's journal, ids and events only.
