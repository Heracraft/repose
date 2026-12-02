# infra

Every cloud resource repose needs, declared here and created by `tofu apply`,
so that a new host, a replacement edge or a rebuilt control plane is a
reviewed diff rather than a remembered sequence of portal clicks.

Azure holds compute and storage only. Everything else in the system is
provider-agnostic on purpose (`docs/DESIGN.md` §16), so a Hetzner host module
is an addition here rather than a rewrite of anything else. The workstream
document is `docs/workstreams/11-infra-opentofu.md`.

```
infra/
  Makefile            make plan ENV=prod, make apply ENV=prod, make check
  bootstrap/          resource group and state account. Local state. Applied once.
  azure/
    modules/
      environment/    composes everything below; prod/ and staging/ are thin
      network/        VNet, three subnets, NAT gateway, one NSG per subnet
      host/           one repose host: VM, data disk, NixOS, join token
      edge/           SSH gateway and WireGuard hub VM
      coolify/        control-plane VM (stays Ubuntu)
      storage/        snapshot container, lifecycle rule, host identity
      keyvault/       the key that wraps every user's DEK
      nixos_anywhere/ shared provisioner for the two NixOS machines
    prod/             state key azure.tfstate
    staging/          state key staging.tfstate
  dns/                Cloudflare records, called by the environment module
  policy/tfsec/       the two rules a reviewer should not have to remember
```

Never commit `*.tfstate` or `*.local.tfvars`. Commit `.terraform.lock.hcl`:
it makes a plan in CI resolve the same provider versions as a plan on a
laptop.

## Before anything

`docs/ops/AZURE-SETUP.md` lists the one-time human steps: subscription and
quota, resource providers, the `repose-prod` resource group, the state storage
account, `az login`, a budget alert, an SSH key, the Cloudflare and Logto
setup. Steps 1 to 9 must be done before the first apply here.

Tools come from the dev shell. `nix develop ./nix` has `tofu`, `az` and
`nixos-anywhere`; `nix develop ./nix#infra` adds `tfsec` for `make policy`.

Two environment values are read from the environment rather than a file:

```bash
az login                                # OpenTofu's Azure credentials
export CLOUDFLARE_API_TOKEN=...         # only when manage_dns is true
```

## Values: what is committed and what is not

`prod.tfvars` holds the values that belong in review: the fleet's sizes and
disk sizes, the per-host overrides of them (`host_shapes`), account names,
the host list and each host's flake attribute. `prod.local.tfvars` (git-ignored; copy
`prod.local.tfvars.example`) holds the values that are per-operator or
secret: which addresses may reach operator SSH, the operator public keys, the
path to the private key, the Cloudflare zone id and the join tokens. The
Makefile passes both when the second exists.

`kexec_image` is normally in neither, because unset is the right value: the
apply builds the installer image from `flake_path` itself ("Adding a host",
step 1). Set by hand it falls on either side depending on what it holds. A
store path built on the operator's own machine is per-operator and goes in
the local file; a published URL is the fleet's and goes in the committed one.

## Bootstrap

Production's resource group and state storage account were created by hand on
2026-09-19 (`docs/ops/AZURE-SETUP.md` steps 4 and 5) and are **not** managed
by OpenTofu: an apply that could destroy the state container could destroy the
state describing it (`docs/DECISIONS.md` I-20). `infra/bootstrap` describes
that shape anyway, so a second environment is one command:

```bash
make bootstrap ENV=staging
```

which creates `repose-staging` and keeps its state in production's account
under the key `staging.tfstate`. The `tofu import` commands for adopting
production's existing resources are at the top of `bootstrap/main.tf`; running
them is a decision of its own and no step in this list.

State locking is a blob lease. Versioning is on, so a corrupted state file is
restored from the previous blob version.

## Staging

`repose-staging` is a throwaway copy of this environment in the same
subscription: its own VNet, NAT gateway, snapshot account, Key Vault, edge
and host, no DNS, no tenant data, nothing shared with `repose-prod` but the
state storage account. It is where a change to a host is proven, because the
alternative is host-01, which carries paying users and the conductor's own
machine. Its resting state is `hosts = []` in `staging.tfvars`, which costs
nothing to plan, so CI plans the root on every change to `infra/`.

**It has no api and it does not borrow production's** (DECISIONS I-642).
Production's api listens on `10.200.3.4:8443` inside production's VNet,
`nsg-control` opens no 8443, and both environments take the module default
`10.200.0.0/16`, so the two VNets cannot be peered. The api side of
`docs/interfaces/grpc-hostd.md` is played by `hostdev` (I-17) on the staging
edge. That is the whole shape of what staging is good for:

| Proven here | Not proven here |
|---|---|
| Anything on a host: LVM pool activation and unit ordering, leftover device maps, a real `thin_check` failure, guest units, kernel parameters, a clean reboot or a hard power-cycle | Anything in the api: what a user is told, placement, resume after a reboot, notifications, migrations, the dashboard |
| A host install from a branch, end to end, timed | The gateway, DNS, certificates, or any `repose` CLI flow — there is no api to hold the records |
| Guests created, started, stopped and snapshotted through `hostdev` | A tenant's own path through any of it |

### Bringing it up

1. `make bootstrap ENV=staging` creates the resource group. **It needs a
   tty**: `tofu apply` takes its approval from one, and `-input=false` turns
   a missing one into `error asking for approval: EOF`, so it fails in a pipe
   or from an agent's shell. Where there is no terminal,
   `printf 'yes\n' | script -qec 'make -C infra bootstrap ENV=staging' /dev/null`
   gives it one; the same goes for every `make apply`. 22 s.
2. `infra/azure/staging/staging.local.tfvars` (git-ignored; five values have
   no default). Copy `operator_cidrs`, `control_web_cidrs`,
   `operator_authorized_keys` and `ssh_private_key_path` from
   `prod.local.tfvars` — the same dev box and laptop reach both — and set
   `flake_path` to the checkout's `nix/`. Leave `manage_dns = false`: staging
   needs no DNS record, and false is what keeps `CLOUDFLARE_API_TOKEN` out of
   the loop. The plan then warns `dns_is_managed_or_manual`, which is the
   expected state, not a problem to fix.
3. `make plan ENV=staging`, read it, `make apply ENV=staging` with no host:
   28 resources. The edge comes up `degraded`, and that is expected too — it
   is installed from `nixosConfigurations.edge`, which carries production's
   `edge/edge-01.nix`, so three `wireguard-wg0-peer-*` units fail for peers
   that are not in this environment and the gateway stays inactive. Nothing
   here needs either.
4. `hostdev` on the edge, by hand and staying by hand, because it holds a CA
   key and `docs/SECURITY.md` M-4 took it out of the edge's configuration for
   that reason:

   ```bash
   nix develop ./nix --command env CGO_ENABLED=0 go build -o /tmp/hostdev ./cmd/hostdev
   ssh -p 2222 root@<edge ip> mkdir -p /var/lib/hostdev
   scp -P 2222 /tmp/hostdev root@<edge ip>:/var/lib/hostdev/hostdev
   ssh -p 2222 root@<edge ip>
     hostdev --state-dir /var/lib/hostdev init --listen 10.200.2.4:8444 --names 10.200.2.4
     nft insert rule inet repose-edge input ip saddr 10.200.1.0/24 tcp dport 8444 accept
     systemd-run --unit=hostdev-serve --collect --property=Restart=always \
       /var/lib/hostdev/hostdev --state-dir /var/lib/hostdev serve
   ```

   `CGO_ENABLED=0` because the edge is NixOS and a dynamically linked build
   from the dev box finds no loader there. 8444 rather than 8443 because the
   edge's gateway holds 8443 for hook ingest. The nft rule is needed because
   the edge's input chain drops by default and accepts 8443 on `wg0` alone;
   it and the unit are lost on an edge reboot, which this exercise never does.
   The CA lives in `~/repose-ws/staging-hostdev` on the dev box so a
   re-created environment reuses it and the `apiCA` in
   `nix/hosts/host-stg-01.nix` stays true; lose it and the repair is
   `hostdev init` again and a new PEM in that file.
5. The host. `hosts`, `host_flake_attrs` and `join_tokens` go in
   `staging.local.tfvars`, **not** in `staging.tfvars` as they do for
   production, so that CI keeps planning this root with no host and no plan
   ever asks for a token it cannot have:

   ```hcl
   hosts            = ["host-stg-01"]
   host_flake_attrs = { host-stg-01 = "host-stg-01" }
   join_tokens      = { host-stg-01 = "<the token hostdev init printed>" }
   ```

   Then `make apply ENV=staging` again. `nix/hosts/host-stg-01.nix` is the
   host-01 configuration pointed at hostdev, with staging's own snapshot
   account and identity.

### Using it

`hostdev --state-dir /var/lib/hostdev status`, `create`, `start`, `stop`,
`snapshot`, `events` on the edge drive the host; `hostd status`, `hostd
guests` and `hostd reconcile` on the host read the daemon over its control
socket.

The host has no public IP, so every connection jumps through the edge.
`~/repose-ws/staging-ssh-config` on the dev box holds both hops as
`stg-edge` and `stg-host`:

```bash
ssh -F ~/repose-ws/staging-ssh-config stg-host 'hostd status'
```

It keeps its own `known_hosts`, and so should anything else that connects:
the staging host is **10.200.1.4**, the address production's host-01 has in
production's identical `10.200.0.0/16`, so a shared `known_hosts` makes each
host look like an attack on the other.

`ops/dev/staging-pool-repro.sh` is the pool evidence, for before and after a
fix: `state` makes a guest-shaped thin volume with a file in it, `show`
prints the pool, the device maps, the dependent units and the boot's LVM
journal, and `leftover` leaves the pool inactive with its components active,
which is the shape the 2026-10-10 incident left behind. It refuses to run
anywhere but a `host-stg-*` machine, because `leftover` deactivates the
volume group every guest volume lives on.

### Resizing the host

The pool and reboot work runs on the small host; Cloud Hypervisor memory
snapshots of large guests under load do not. Both sizes are overrides in
`staging.local.tfvars`, so `staging.tfvars` stays small and sizing down is
deleting three lines:

```hcl
host_size         = "Standard_D16s_v7"
host_class        = "azure-d16s-v7"
host_data_disk_gb = 512
```

`make plan ENV=staging` shows three in-place changes and no replacement
(the VM's size, the disk's size, the class on its NIC tags); `make apply`
does them. Then two steps by hand, because disko runs only at install and a
bigger disk grows neither the partition nor the pool:

```bash
ssh -F ~/repose-ws/staging-ssh-config stg-host
  /root/staging-pool-repro.sh grow      # partition 1 to the end of the disk, then pvresize
  /root/staging-pool-repro.sh rebuild   # an empty pool, metadata sized as disko would
```

`rebuild` destroys what the pool holds, so do it before there are guests
worth keeping. The larger shape is about **$33 a day** against $9.50, and it
is the exception: it went on for the park tests (owner's call,
2026-10-11) and comes back off after them.

### Taking it down

There is no `make destroy`, and shrinking `hosts` will not remove the host:
its data disk and the attachment carry `prevent_destroy`, which is friction
for production's tenant volumes and cannot be made conditional. For a
throwaway environment the answer is not to edit that module but to delete the
group:

```bash
az group delete --name repose-staging --yes --no-wait     # everything
az storage blob delete --account-name reposetfstate3912 \
  --container-name tfstate --name staging.tfstate --auth-mode login
rm -f infra/bootstrap/terraform.tfstate*                  # bootstrap's local state
```

To pause instead of destroy, `az vm deallocate -g repose-staging -n
host-stg-01` (and the edge) stops the compute charge and keeps the disks.

### The first run, 2026-10-11

Workstream 11 §7 asks this exercise for times and manual steps. Measured on
`woker-1`, with the OpenTofu state empty and nothing in `repose-staging`:

| Step | Time |
|---|---|
| `make bootstrap ENV=staging` (the resource group) | 22 s |
| `make apply ENV=staging`, `hosts = []` — 28 resources | 3 m 22 s |
| of which Key Vault | 2 m 24 s |
| of which the edge's nixos-anywhere install | 1 m 37 s |
| of which the storage account | 1 m 17 s |
| of which the edge VM | 49 s |
| `hostdev init` and `serve` on the edge, by hand | under a minute |
| the host: disk, NIC, VM, attachment | 1 m 11 s |
| its nixos-anywhere install, closure built on the dev box | 1 m 17 s |
| the post-install checks and the join token | 23 s |
| hostd registering with hostdev after the token landed | same second |
| a clean `systemctl reboot` to ssh answering again | 21 s |
| the pool active, measured inside that boot | 2.9 s |
| the resize to `D16s_v7` and 512 GB — 3 in-place changes | 1 m 53 s |
| of which the VM, which Azure restarts | 52 s |
| the host answering ssh after that apply returned | 1 s |
| `staging-pool-repro.sh grow` then `rebuild` | under a minute |

**It took 20 minutes of wall clock, not 10**, because the first host install
had never been run on a size whose NVMe controllers enumerate the other way
round. That is now DECISIONS I-647, and with it the install is the 1 m 17 s
above. Two other things the run found, both fixed in the same branch:

- The post-install check tested `/dev/vg-guests/thin`, which LVM never
  creates — the volume-group symlink exists only for volumes something can
  open, and a thin pool is not one. The gate that is supposed to catch "the
  disko layout never ran" failed every install instead. It now tests
  `/dev/mapper/vg--guests-thin`.
- A test volume must not be named `auth-*`: hostd's login-share sweep
  removes an `auth-` volume that has no user directory as an orphan, by
  design and without a line on success
  (`internal/hostd/guest/claudeauth.go`, DECISIONS I-278). One vanished
  mid-exercise.

The device names are not stable across boots of one machine either: at
install the data disk was `nvme0n1` and the OS disk `nvme1n1`; after the
first reboot the pool's PV was `nvme1n1p1`. Nothing depends on the names
once the system is installed — mounts are by UUID and LVM scans — but it is
why I-647 keys on the namespace id.

### The pool evidence this host was built for, 2026-10-11

With today's main — no pool unit yet — run from
`ops/dev/staging-pool-repro.sh`, full output in `~/repose-ws/logs/stg-case*`
on the dev box:

| Case | What happened |
|---|---|
| Clean `systemctl reboot`, pool and volumes in place | Comes back. ssh answers 21 s after the reboot; `vgchange -aay` activates 4 volumes 2.9 s into the boot; the file written before the reboot reads back. |
| Azure hard restart (`az vm restart --force`) from a left-behind state | Comes back. The reset clears the device maps, so the leftovers are gone and everything activates. The call itself took 126 s. |
| Pool inactive with a component active (`vgchange -an`, then `lvchange -ay --yes vg-guests/thin_tmeta`) | `Activation of logical volume vg-guests/thin is prohibited while logical volume vg-guests/thin_tmeta is active`, every volume stays inactive, the caches and the registry stay down, and **nothing on the host retries**. A reboot clears it, because the leftover is device-mapper state. |
| Damaged pool metadata, then a clean reboot | **The host comes up without its pool and stays that way.** `Check of pool vg-guests/thin failed (status:64). Manual repair required!` at 2.3 s, `0 logical volume(s) ... now active`, `lvm-activate-vg-guests.service: Failed with result 'exit-code'`, and at 6.3 s `The caches' thin volume ... skipped, unmet condition check ConditionPathExists=/dev/vg-guests`. hostd stays up with no pool, the failed unit sits there unread, and `repose_lvm_pool_present` still reports **1**. |

The last row is the 2026-10-10 chain, verbatim error included, on a machine
nobody paid for. It is the row a fix has to change.

Those four cases ran on the 64 GB pool of the small host, where thin_check
finishes in milliseconds, so none of them is the incident's **trigger** —
thin_check still running when the initrd hands over. Since the resize the
pool is 476.15 GiB with 5.12 GiB of metadata, host-01's geometry to the
decimal, so the timing is comparable at last; but thin_check's cost tracks
the metadata actually in use, and an empty pool's is 0.35 percent. A
reproduction of the trigger needs guests and snapshots in the pool first.
Until then the damaged-metadata case reaches the same end state by another
route, and the initrd change itself is proven by the `host-reboot` VM test
and by the planned host-01 window.

### What it costs

Per day, at the rates in "Cost" below: edge `D2s_v7` $3.17, its OS disk
$0.35, NAT gateway $1.08 plus egress, two static IPs $0.24 — **about $4.90
with no host** — and a `D2s_v7` host $3.17, its 256 GB OS disk $1.31, its
64 GB Premium SSD v2 data disk at the free performance tier $0.17, so
**about $9.50 with one**. On the `D16s_v7` shape of "Resizing the host" it
is **about $33** ($25.39 for the VM, $1.35 for the 512 GB disk), which is
why that shape goes off again when the tests that need it are done.

## Order of the first apply

The pieces depend on each other in one direction only:

1. **Edge first.** Hosts have no public IP, so every provisioner reaches them
   through the edge, and the module graph enforces that.
2. **Control plane.** Independent of hosts; its WireGuard peer needs the
   edge's public key, which does not exist until the edge is installed, so
   the first apply leaves its tunnel down (below).
3. **Hosts**, one at a time, each with a join token.

```bash
make plan  ENV=prod        # read it
make apply ENV=prod
```

The plan for an environment with `hosts = []` creates the network, the NAT
gateway, the snapshot account, the Key Vault, the edge and the control plane,
and nothing else.

## How the installer reaches a host

`nixos-anywhere`, the post-install `/dev/kvm` and
nested-virtualization checks, and the join-token delivery all connect to the
host's **private** address with the edge as an SSH jump host, and the module
graph makes every host depend on the edge having been installed first.

Hosts never get a public IP, not even a temporary one for the install
(`docs/DECISIONS.md` I-25). A public IP would need an inbound rule on the
hosts subnet, which is the one thing `policy/tfsec` forbids; the install
window is about fifteen minutes, the installer image upload included; and
during it the host is a stock Ubuntu image accepting root SSH.

```
you (operator_cidrs) ──ssh──▶ edge :<edge_operator_ssh_port> ──ssh──▶ host :22
```

Check two things before the first apply:

- **Your address is in `operator_cidrs`.** The edge NSG opens the operator
  SSH port to that list and to the VNet, nothing else.
- **The edge's sshd is on `edge_operator_ssh_port`.** It defaults to 2222,
  because 22 belongs to the user-facing SSH gateway. The wave-one edge served
  sshd on 22 and the first apply set `edge_operator_ssh_port = 22`; the M2
  edge deploy (2026-09-20, DECISIONS I-92) moved it to 2222, and a local
  tfvars that still says 22 makes every host provisioner fail on the
  gateway's `certificate required` banner.

The host side needs nothing configured: Azure's built-in `AllowVnetInBound`
rule lets the edge reach a host's sshd, so the hosts NSG can have no rules of
its own.

The provisioner shape this rests on (bastion connection, `install -d` then a
`file` provisioner then `remote-exec`) was exercised against a real sshd on
2026-09-19: the token arrived at mode 0600 and its contents appear nowhere in
the apply log, because it travels as file content and never as an argument.

## Adding a host

A new host does not have to be the size of the ones already running: every
size and disk value is per host, with the committed fleet value as the
fallback. host-02, a `D64s_v7` added beside host-01's `D16s_v7`, is what that
looks like (DECISIONS I-14). It does not have to be the same CPU vendor
either: an Intel `Dsv7` and an AMD `Dasv7` host run the same configuration,
and new hosts are AMD (DECISIONS I-1894; `docs/ops/RUNBOOK.md`, "Adding an
AMD host and moving host-02's guests").

Read "Watching an install" below before you start one. An install that goes
wrong goes wrong quietly: host-02's first attempt held this environment's
only state lock for 16 hours 56 minutes with nothing on the console and
nothing in the apply log, and the two read-only commands in that section
name the cause in about a minute.

```bash
repose-admin hosts add --name host-02 --provider azure  # prints a token
```

Then:

1. **The installer image: nothing to do, and one cost to know.** A host is
   installed through the kexec image this repository builds, not the one
   nixos-anywhere has the target download. The upstream image's
   `restore-network.service` writes one DHCP unit per interface and matches
   each by MAC address; on an Azure size with accelerated networking the
   synthetic NIC and the SR-IOV VF share a MAC, so every unit matches both
   links and the installer configures and DHCPs the VF as though it were a
   second NIC, against Microsoft's rule that addresses belong to the
   synthetic interface alone. Ours leaves the VF unmanaged, DHCPs the
   synthetic NIC by driver, and boots at `loglevel=7` so the console
   carries the network messages
   (`docs/workstreams/11-infra-opentofu.md`, "The installer image").

   You do not build it. The apply builds the image **before it creates
   anything**, with a precondition that `flake_path` really is a repose
   `nix/` directory, and each install then hands nixos-anywhere the
   `repose-kexec-installer-x86_64-linux.tar.gz` inside the result. A flake
   that does not evaluate, or an installer attribute that is not there,
   therefore fails with no VM created and no lock held longer than a cached
   `nix build`. That is the cheap version of host-02's 16 hours 56 minutes.

   The cost: the image is a local path, so nixos-anywhere uploads it,
   **526 MB through the edge's ProxyJump per install** (526,497,334 bytes).
   The old flow had the target fetch 366 MB from GitHub itself (365,921,544
   bytes) and the edge carry none of it, so the regression is 160 MB per
   install across the most fragile link on this path, and not a detail.
   `kexec_image` also takes a URL, which restores the direct fetch, so
   publishing the image to the snapshots account is a tfvars value rather
   than a code change; the container, its read access and the upload step
   are the follow-up that removes the 526 MB, and they are not built.

   Setting `kexec_image` by hand pins one image, which is a bisect rather
   than a configuration. Whatever it holds must end in `.tar.gz`,
   `.tar.xz`, `.tar.zst` or `.tar`, and a validation refuses anything else
   at plan time. Worth knowing before writing a blob URL: nixos-anywhere
   matches the end of the value to choose its decompression, so
   `...tar.gz?sv=...` matches nothing and extraction fails on the target
   after the whole image has crossed the wire. A store path pinned by hand
   needs a gc root as well, which `nix build` leaves and
   `nix build --no-link` does not.

   **An install log that names
   `nixos-kexec-installer-noninteractive-x86_64-linux.tar.gz` is installing
   the upstream image, not ours.** That filename is the release asset our
   image replaces, and ours is named differently on purpose.

2. `nix/hosts/host-02.nix` and `nixosConfigurations.host-02` in
   `nix/flake.nix`, **in the checkout the apply runs from**: nixos-anywhere
   installs `--flake <flake_path>#<attr>`, a path on the machine running
   `tofu`, not from git, so an attribute that exists only on a branch
   somebody pushed is not there. The file imports `nix/hosts/prod.nix`,
   which carries what every production host shares (the api's VNet address
   and server name, the platform CA, the bootstrap operator key, the base
   repository, the Blob account and snapshot identity, the idle pause and
   the park vault), and adds only what this host measured for itself: its
   park write rate. `nix/hosts/host-01.nix` is the model, and the rate is
   measured after the host exists (`docs/ops/RUNBOOK.md` "Guest park"
   step 3), not guessed from a neighbour.
3. `host-02 = "host-02"` in `host_flake_attrs` in `azure/prod/prod.tfvars`.
   **A host with no entry here installs the generic `host` configuration**,
   which knows no api address, so the machine comes up and never registers
   (`docs/ops/RUNBOOK.md` "HostUnregistered"). The plan and the apply both
   print the `every_host_has_a_flake_attr` check warning naming the host, and
   a warning stops neither: the apply succeeds and the host is wrong if
   nobody reads it.
4. `"host-02"` in `hosts` and its shape in `host_shapes`, both in
   `prod.tfvars`, in a commit somebody reads:

   ```
   host_shapes = {
     host-02 = {
       size         = "Standard_D64s_v7"
       class        = "azure-d64s-v7"
       data_disk_gb = 2048
     }
   }
   ```

   An attribute the entry leaves out takes the fleet value (`host_size`,
   `host_class`, `host_data_disk_gb`, `host_data_disk_iops`,
   `host_data_disk_mbps`, `host_os_disk_gb`, `zone`), and a host with no
   entry at all is what it was before the map existed.
5. Add `host-02 = "<token>"` to `join_tokens` in `prod.local.tfvars`.
6. `make plan ENV=prod` and read it: the new VM, its data disk, NIC and
   install, and **no change to any host already running**. A plan that
   touches one of those is proposing to reboot a machine with tenants on it.
   Then `make apply ENV=prod`.

The apply creates the VM and its data disk, installs NixOS with
nixos-anywhere through the edge, checks that `/dev/kvm` exists and that
nested is on in the KVM module the host loaded (`kvm_intel` `Y` on Intel,
`kvm_amd` `1` on AMD; DECISIONS I-1894), writes the token to `/run/repose/join-token` and
restarts `hostd`. `repose-admin hosts list` shows `ready` within about two
minutes of the reboot; if it does not, the runbook entry is
"Host never registered".

**The install is bounded.** `install_deadline`, default `45m`, wraps the
nixos-anywhere step in `timeout`. The step itself has no bound of its own:
inside, nixos-anywhere waits for the target with
`until runSsh -o ConnectTimeout=10 -- exit 0; do sleep 5; done`, an infinite
loop with no flag that stops it, and `connect_timeout` does not reach it
(it bounds the SSH handshakes on the steps either side, and OpenTofu rejects
a `timeout` argument on `local-exec` outright). So a target that never comes
back holds the apply, and with it this environment's single state lock,
until somebody kills it by hand. host-02's first install held both for
16 hours 56 minutes: 16 hours 56 minutes in which no emergency apply against
the edge, the control plane, DNS or the vaults could have run. On the
deadline the step exits 124, or 137 if it needed the follow-up KILL, and
says so, naming the deadline and the two commands below. Either reads
differently from the installer failing on its own, which is the point: a
deadline reached is a stuck install to go and look at, and only an install
that was genuinely still working wants a longer `install_deadline`. The VM
and its data disk survive, and re-running the apply retries the install.

Then the monitoring server, which no apply touches: read the host's
WireGuard address from `repose-admin hosts list` or from its
`/run/repose/host.env` (`WG_ADDR`), correct its entry in
`ops/prometheus/targets/hosts.yml`, and copy that file to
`/etc/prometheus/repose/targets/` (`ops/README.md` step 2). Prometheus
re-reads it within a minute, after which `up{host_id="host-02"}` is 1 for the
`hosts`, `hostd` and `fluent-bit` jobs. Every host alert is scoped to the
targets in that file, so until the copy nothing watches the new host; copied
before the host registers, `HostdDown` pages for a machine that is not up
yet. `HostNotInTargets` warns after 15 minutes if this is skipped.

Leave the spent token in `prod.local.tfvars`. It is single-use and expires in
24 hours, so a stale entry is inert, and leaving it keeps later plans from
proposing to remove the delivery step. Replacing its value is how a token is
rotated.

Adding a host takes about fifteen minutes, most of it the image upload, the
kexec and the closure copy.

## Watching an install

Two read-only commands. Both need only `az login` and the subscription,
both work while the apply is still running, and neither needs SSH, which is
the whole point: a host with no usable address answers nothing, and that is
exactly the case you cannot otherwise see.

**The console.**

```bash
az vm boot-diagnostics get-boot-log -g repose-prod -n host-02 | tail -100
```

Boot diagnostics are on for every host (`boot_diagnostics {}` in
`infra/azure/modules/host/main.tf`), so this is the installer's serial
console whether or not it ever had an address. Our image boots at
`loglevel=7`, so the kernel's netvsc and mana lines and the DHCP attempts
are in it. The upstream image boots at `loglevel=4` and prints none of them:
that is why host-02's failed install and a successful one emitted an
identical set of 134 systemd messages, and the console had nothing to say
about which was which.

**The byte counters.**

```bash
az monitor metrics list \
  --resource "$(az vm show -g repose-prod -n host-02 --query id -o tsv)" \
  --metrics 'Network In Total' 'Network Out Total' --interval PT1M -o table
```

Read the shape, not the totals:

| Per-minute counts | What it means |
|---|---|
| A bulk inbound burst, hundreds of MB in a minute | the closure is copying; the install is working |
| The **same byte count every minute**, minute after minute | the installer is alive and has no usable IP configuration. It is retrying discovery and will never finish |
| Nothing at all | the VM is not running, or the kexec never came back |

The worked example is this incident. host-02's failed install: one minute
after the kexec the counters became a byte-exact metronome, **3,256 B/min in
and about 3,450 B/min out**, and stayed there for 17 hours. Not roughly
flat, the same number every minute, which is a retry loop rather than
traffic. host-stg-01's successful install, for contrast: **397 MB inbound in
one minute, then 204 MB, then 506 MB**. host-02 showed no bulk inbound in
any minute of the 17 hours.

One caveat, because it is what made these counters confusing at the time:
they are the VM's counters, and traffic over the SR-IOV VF bypasses them.
host-02's installer did boot, so its image crossed over the VF without
appearing here. "No bulk inbound" is therefore not proof that nothing
arrived. The byte-exact flat count is the tell, and on its own it is enough.

## Rotating a join token

A host that never registered, or one whose token was seen by someone:

```bash
repose-admin hosts add --name host-02 --reissue       # new token
# replace the value in prod.local.tfvars
make apply ENV=prod
```

Only the token-delivery step re-runs; the VM is not touched. By hand, the same
thing is the runbook's "Host never registered": write the token to
`/run/repose/join-token` over the edge jump and `systemctl restart hostd`.

The token never travels as a command-line argument, so it is not in the apply
log, and it lands on a tmpfs, so it is not on the disk
(`docs/DECISIONS.md` I-19).

## The control plane

`coolify_count = 1` creates it: an Ubuntu `Standard_D4s_v7` with a 256 GB
Premium OS disk and a static public IP in the `control` subnet. It is a
**server** of the owner's existing Coolify instance, with no Coolify install
of its own (`docs/DECISIONS.md` I-83): that instance connects over SSH as root,
installs its proxy, and deploys the api, the dashboard, Logto and the platform
Postgres onto it. It stays Ubuntu because Coolify rejects NixOS as a managed
server (`docs/DECISIONS.md` R4-2), so `nix/` knows nothing about this one
machine.

cloud-init leaves the VM as Coolify's "Validate & configure" expects to find
it: root login by key, with the operator keys and the instance's own key
(`coolify_public_key`, a public key, in `prod.tfvars`) in
`/root/.ssh/authorized_keys`; Docker Engine and the compose plugin from
Docker's apt repository; Tailscale, installed but not joined, so that the
owner's Coolify reaches the VM by a tailnet address instead of a public-IP
rule that goes stale (`docs/DECISIONS.md` I-86); `rclone` and `pg_restore`,
because those are the first two commands of `docs/ops/RUNBOOK.md` "Postgres
restore" and a restore should not stop to install them; the
WireGuard peer script; and nothing listening but sshd. The apply does not
return until `terraform_data.ready` has checked each of those over SSH.

**Two address lists must be right.** The machine running `tofu apply` must be
in `operator_cidrs`: the readiness provisioner reaches the VM over its public
IP on 22, and from anywhere else the apply looks like a fifteen-minute hang
rather than a refusal. The owner's Coolify instance reaches the VM over
Tailscale and needs no rule; a Coolify that is not on the tailnet goes in
`coolify_manager_cidrs` (`prod.local.tfvars`), which the control NSG adds to
the same port-22 rule, and without it that validation times out and looks
like a dead machine.

**There is no port 8000.** Coolify's dashboard runs on the owner's instance;
`azure/modules/network/main.tf` carries a `postcondition` that fails
the plan if 8000, 6001, 6002 or `*` ever appears as an inbound rule on the
control subnet. 80 and 443 are open to `control_web_cidrs` for the proxy
Coolify installs on the server, which terminates TLS for the two names in
"DNS" below.

Everything past the VM is a click path Coolify keeps in its own database, not
in state: `docs/ops/coolify.md` is that path, including adding the server and
the one fact that ruins a restore if you learn it late: Coolify encrypts its
stored credentials with `APP_KEY` from the `.env` on the owner's Coolify host,
so a Postgres dump without that key restores a database of ciphertext.
Backups and restores are Coolify's own, against a destination the owner
configures there; nothing in this repository touches them (DECISIONS I-112).

Setting `coolify_count` back to 0 destroys the VM and its OS disk, the
platform Postgres included; Coolify's own definitions of the resources
survive on the owner's instance, pointing at a server that no longer exists.
Recovering it takes Coolify's own backup plus the owner's `.env`.

## DNS

`manage_dns` defaults to **false**, because the records need a
`CLOUDFLARE_API_TOKEN` in the environment and a `cloudflare_zone_id`, and a
plan without them fails inside the provider with an authentication error that
names neither. With a token:

```bash
export CLOUDFLARE_API_TOKEN=...
# cloudflare_zone_id = "..." and manage_dns = true in the local tfvars
make plan ENV=prod
```

The records are created in the same apply as the addresses they point at, so a
name never outlives the IP it names, and `infra/dns` refuses to proxy anything
under `ssh.`: Cloudflare's proxy carries neither SSH nor WireGuard.

### DNS while manage_dns is false

Production answers on `repose.run` (DECISIONS I-1156). The old
`*.repose.herakraft.co` names keep answering beside it for the overlap, so
nothing here assumes they are gone; they are deleted only when the owner
says the last installed CLI has moved.

**A name with no record can still answer.** `herakraft.co` serves every
name under it from a proxied wildcard, so with `manage_dns` off the old
repose names resolved to Cloudflare's proxy rather than failing:

```
$ dig +short ssh.repose.herakraft.co
172.67.175.123
104.21.31.82                       # Cloudflare, not the edge (2026-09-20)
```

A user following the documented `ssh ssh.repose.run` then reaches
Cloudflare's proxy, which does not carry SSH, and every host configured with
that hostname as its WireGuard endpoint fails the same way. Whether
`repose.run` has a wildcard is the owner's to say; a missing record there
fails outright instead, which is louder and no better. The environment
module raises this as a plan-time warning (`check "dns_is_managed_or_manual"`),
so you see it before a connection hangs.

Until a token exists, create these by hand in the Cloudflare dashboard, as
**A records with the proxy off**, and delete them in the same change that sets
`manage_dns = true` so OpenTofu can create them itself:

| Name | Points at | Proxy | Why |
|---|---|---|---|
| `ssh` (`ssh.repose.run`) | `edge_public_ip` output | **off** | SSH gateway and every host's WireGuard endpoint; the proxy carries neither |
| `@` (`repose.run`) | `control_public_ip` output | off | dashboard; the proxy Coolify installs on the server terminates TLS |
| `www` | `control_public_ip` output | off | `www.repose.run`; Coolify redirects it to the apex |
| `api` (`api.repose.run`) | `control_public_ip` output | off | proxying hides client addresses from the api's rate limits |
| `hooks` (`hooks.repose.run`) | `edge_public_ip` output | **off** | webhook deliveries (DECISIONS I-1110). The edge answers this name on its own :443 and gets the certificate over TLS-ALPN-01 on that port, which a proxy would terminate first; a proxy would also see every tenant's request body, which the privacy policy would then have to name. The edge serves the name as soon as the record exists: nothing else has to change |

The same four names under `repose.herakraft.co` stay as they are, with the
proxy off, while both domains answer.

## Wiring the control plane to the edge

The control-plane VM generates its own WireGuard key at first boot and never
hands the private half to anybody, so the peering is two moves, one on each
side:

1. **The edge side** is configuration: the VM's public key
   (`ssh root@<control ip> cat /etc/wireguard/publickey`) goes into
   `nix/edge/edge-01.nix` as a `repose.edge.staticPeers` entry with
   `allowedIPs = [ "10.255.255.1/32" ]`, and the edge is rebuilt. `wgsync`
   never removes a static peer (DECISIONS I-92).
2. **The VM side** is `/etc/wireguard/wg0.conf`. cloud-init writes it from
   `edge_wireguard_public_key` only when the VM is *created*: the VM's
   `custom_data` is in `ignore_changes`, so setting the variable later
   changes nothing on a live machine. On a live VM write the peer by hand,
   exactly what `repose-wg-setup` would have written:

   ```bash
   ssh -p 2222 root@<edge ip> cat /var/lib/repose/edge/wg.pub   # the edge's key
   ssh root@<control ip> 'umask 077; cat > /etc/wireguard/wg0.conf <<CONF
   [Interface]
   Address = 10.255.255.1/16
   ListenPort = 51820
   PostUp = wg set %i private-key /etc/wireguard/privatekey

   [Peer]
   PublicKey = <edge public key>
   Endpoint = <edge ip>:51820
   AllowedIPs = 10.255.0.0/16, 10.64.0.0/12
   PersistentKeepalive = 25
   CONF
   systemctl enable --now wg-quick@wg0 && wg show'
   ```

   Keep `edge_wireguard_public_key` in `prod.local.tfvars` anyway, so a
   replacement control VM comes up peered.

   `ListenPort` is not decoration (DECISIONS I-866). The edge's static peer
   carries no endpoint, so the edge learns this machine's address and port
   from the packets it sends. Without a fixed port a restart comes back on
   a new ephemeral one, the edge keeps answering the old one, and the
   tunnel can only be repaired from this side. That is the 2026-10-26
   outage (`docs/incidents/2026-10-26-control-tunnel-one-way.md`).

Over the tunnel, the edge reaches the api's `/internal` and
gRPC listeners at `10.255.255.1:8444` and `:8443` (the `api-grpc` app's port
mappings, `ops/coolify/README.md`), and the monitoring server, once it is a
peer too, scrapes the api's metrics there. Hosts reach the api without the
tunnel: they dial `control_private_ip:8443` on the VNet, because a host
registers before it has a tunnel (DECISIONS I-92).

## Draining and destroying a host

Shrinking the `hosts` list destroys a VM and everything on it. Do this, in
order:

1. `repose-admin hosts drain host-02`: the scheduler places nothing new. The
   fleet's seat total drops by that host's seats the moment it lands, because
   the count sums `ready`, undrained hosts only; held seats do not drop with
   it, so free can go to 0 and checkout answers `waitlisted` until the rest
   of the fleet covers what is held (`repose-admin seats`).
2. Move or stop every project on it: `repose-admin projects move <id> --to
   <host>` for each, or let tenants stop them. `repose-admin hosts list
   --json` shows the count, `repose-admin projects list --host host-02` the
   list. `--to` is not capacity-checked and a project that is not running is
   restored from whatever snapshot it already has: `docs/ops/LAUNCH.md` §3
   step 5 is the whole procedure.
3. `repose-admin hosts retire host-02`. It refuses while the host holds
   **any** project, stopped ones included (`host-02 still holds N
   project(s); move them first`).
4. Remove the name from `hosts` in `prod.tfvars`, and its `host_shapes`
   entry if it has one. If the host you are removing is the one the globals
   above `host_shapes` describe -- `host_size`, `host_class`,
   `host_data_disk_gb`, `host_os_disk_gb` -- promote them to the shape the
   remaining fleet actually runs, or the next host added without a
   `host_shapes` entry comes up the old size, silently (I-976). That edit is
   free only while every remaining host names its own values; check it with
   a resolved `local.host_shape` before and after, not by reading the
   `coalesce` chain.
5. The data disk and its attachment carry `prevent_destroy`, so the plan
   fails, as intended. Delete the `prevent_destroy = true` lines in
   `azure/modules/host/main.tf` in a commit somebody reads, apply, and put
   them back.

Step 5 is friction on purpose: a host's data disk holds every tenant volume on
that host, and the mistake it prevents is a one-character edit to a list.

## Recovering from a stuck state lease

An apply that was killed leaves a lease on the state blob and the next one
says `Error acquiring the state lock` with an ID. So does a **plan** that lost
its connection to Azure Resource Manager mid-refresh: this happened twice from
the dev box on 2026-09-20, with `context deadline exceeded` on a single
resource read followed by `Error releasing the state lock`.

You can confirm nobody is running an apply without guessing. The lock
blob's metadata records which operation took it, from where, and when:

```bash
az storage blob metadata show --account-name reposetfstate3912 \
  --container-name tfstate --name azure.tfstate --auth-mode login \
  --query terraformlockid -o tsv | base64 -d
# {"ID":"946e71cf-...","Operation":"OperationTypePlan","Who":"azureuser@woker-1",
#  "Created":"2026-09-20T04:16:35Z",...}
```

`OperationTypePlan` from a machine where no `tofu` process is alive is safe to
break; `OperationTypeApply` from somewhere you cannot see is not.

```bash
make force-unlock ENV=prod LOCK_ID=<the id from the message>
```

If the state file itself is wrong, the container has blob versioning:
`az storage blob list --account-name reposetfstate3912 --container-name
tfstate --include v` shows the versions, and
`az storage blob copy start` from a version restores it.

## Checks

```bash
make check                 # fmt-check + validate (all roots) + tfsec
make plan ENV=staging      # costs nothing; a plan creates nothing
```

`policy/tfsec/repose_tfchecks.yaml` holds two rules:

- **REPOSE-NET-001**: the NSG named `nsg-hosts` must have no security rules.
  Hosts have no inbound (`docs/DESIGN.md` §4, §7); Azure's built-in
  `AllowVnetInBound` already lets the edge's jump connection through, so an
  explicit rule here is always a mistake.
- **REPOSE-VM-001/002**: no VM may set `secure_boot_enabled` or
  `vtpm_enabled`. Trusted Launch disables nested virtualization, and a host
  with no `/dev/kvm` boots without an error and serves nothing.

tfsec is in maintenance upstream; trivy is its successor. Porting two checks
to trivy is a small job.

## Cost

Re-checked on **2026-09-20**, the date of the first apply, against the Azure
Retail Prices API (`https://prices.azure.com/api/retail/prices`,
`armRegionName eq 'eastus'`, `priceType eq 'Consumption'`), for host-01: a
`D16s_v7` with a 512 GB Premium SSD v2 data disk (DECISIONS I-14, I-39), the
edge, and **the control-plane VM** (`coolify_count = 1`, DECISIONS I-71). 730
hours to the month, Linux rates, no reservation. host-02's rows below use the
same unit prices.

| Resource | Unit price | Monthly |
|---|---|---|
| Host `Standard_D16s_v7` | $1.058/h | $772.34 |
| Host OS disk, Premium SSD P15 (256 GiB) + mount | $38.01 + $1.83 | $39.84 |
| Host data disk, Premium SSD v2, 512 GiB | $0.00011/GiB/h | $41.12 |
| Host data disk IOPS, 16,000 (3,000 free) | $0.000007/IOPS/h | $66.43 |
| Host data disk throughput, 600 MB/s (125 free) | $0.000055/MBps/h | $19.07 |
| NAT gateway | $0.045/h + $0.045/GB processed | $32.85 + egress |
| Edge `Standard_D2s_v7` | $0.132/h | $96.36 |
| Edge OS disk, Premium SSD P6 (64 GiB) + mount | $10.21 + $0.47 | $10.68 |
| Two Standard static IPv4 (NAT, edge) | $0.005/h each | $7.30 |
| Blob, 500 GB of snapshots, Cool LRS | $0.0152/GB/month | $7.60 |
| Key Vault standard, operations | $0.03 per 10K | under $1 |
| **Subtotal, one host and the edge, before egress** | | **about $1,095** |
| Control plane `Standard_D4s_v7` | $0.265/h | $193.45 |
| Control plane OS disk, Premium SSD P15 (256 GiB) + mount | $38.01 + $1.83 | $39.84 |
| Control plane static IPv4 | $0.005/h | $3.65 |
| **Total, one host and the control plane, before egress** | | **about $1,332** |
| host-02 `Standard_D64s_v7` | $4.232/h | $3,089.36 |
| host-02 OS disk, Premium SSD P20 (512 GiB) + mount | $76.03 + $3.67 | $79.70 |
| host-02 data disk, Premium SSD v2, 2,048 GiB | $0.00011/GiB/h | $164.42 |
| host-02 data disk IOPS, 16,000 (3,000 free) | $0.000007/IOPS/h | $66.43 |
| host-02 data disk throughput, 600 MB/s (125 free) | $0.000055/MBps/h | $19.07 |
| **Total, both hosts and the control plane, before egress** | | **about $4,751** |

**Since 2026-11-27 host-02 runs `Standard_D32s_v7`** ($2.116/h, $1,544.68 a month, half the `D64s_v7`), the owner's pre-launch runway (ENG-262): nobody is buying yet, so the halved VM saves about $51 a day. host-01 is retired, so host-02 at that size, its disks, the edge, the NAT gateway and the control plane come to about $2,267 a month before egress. It goes back to `D64s_v7` before launch, with the re-register in `docs/ops/RUNBOOK.md` "Add a host, or move to a larger SKU".

**The 2026-09-19 table had the control plane $53 a month too cheap.** It
listed the `D4s_v7` at $140.16 a month; the API returns $0.265 an hour, which
is $193.45. The re-query above caught it; that is why this item is on the
checklist with a date.

So the control plane is about **$237** a month, and one host plus the control
plane is about **$1,332**, already over the $1,000 monthly budget alert in
`docs/ops/AZURE-SETUP.md` step 7; the figure to raise it against is the
two-host total below. Dropping the control plane to a `D2s_v7` (2 vCPU,
8 GB) saves $97. Coolify, Logto, Postgres, the api and the dashboard fit in
8 GB for a month of testing alone, with little room; 16 GB leaves headroom.

The table also shows something the earlier estimate missed:
**Premium SSD v2 provisioned performance is most of the disk bill.** Capacity
is $41; the IOPS and throughput above the free tier are another $85.
`host_data_disk_iops` and `host_data_disk_mbps` are variables for that
reason, and both can be raised in place later without downtime, so the first
host can start at the free tier (3,000 IOPS, 125 MB/s) and save $85 a month
until there is a guest whose builds justify more.

The `D64s_v7` hourly rate is the `D16s_v7`'s $1.058 times four, the family
being linear in vCPUs; it agrees with the $100 a day in
`docs/ops/AZURE-SETUP.md` step 7. So the launch, which adds host-02 and keeps
host-01 running (`docs/ops/LAUNCH.md` §3), costs about **$4,751** a month
until host-01 is retired, and about **$3,812** after. So the budget alert in
`docs/ops/AZURE-SETUP.md` step 7 goes to $5,000 with the second host, and to
about $4,000 once host-01 is retired, or it fires every month. The $10k
credit funds roughly two months of two hosts. Reservations generally cannot
be bought with sponsorship credits; check before assuming a reserved rate
applies.

One figure is not from the API: Azure does not expose a NAT Gateway meter
under any `serviceName` in `eastus` that the retail endpoint will return, so
$0.045 per hour and $0.045 per GB processed are the published rates, not
queried ones.

## What is deliberately not here

- **The NixOS configurations.** `nix/hosts` and `nix/edge` are workstreams 01
  and 06; this only invokes them.
- **Coolify's application definitions.** Coolify keeps them in its own
  database, which no `tofu plan` can read or diff; the click path is
  `docs/ops/coolify.md`, with the short form in `docs/ops/RUNBOOK.md`
  "Control plane".
- **The api's Entra app registration and client certificate.** A credential:
  creating it is a human step next to the other identity setup in
  `docs/ops/AZURE-SETUP.md`, and it does not belong in a state file
  (`docs/DECISIONS.md` I-21). Pass the app's object id as
  `api_identity_object_id` and the Key Vault wrap/unwrap policy appears.
- **Postgres backups.** Coolify's, to a destination in the owner's own
  Coolify. No bucket, no token, no schedule here (DECISIONS I-112).
- **A Hetzner module.** Designed for in `docs/workstreams/11-infra-opentofu.md`
  §5, not built. The `host` module's variable surface (`name`, `join_token`,
  `class`, `data_disk_gb`) and its outputs (`private_ip`, `ssh_jump`) are the
  contract a second provider implements.
- **Automatic capacity.** Capacity is added by a human at an 80 percent memory
  alert (`docs/DECISIONS.md` R3-5).

## Notes for the workstreams this hands off to

- **01 host-nixos.** The v7 sizes are NVMe-only (DECISIONS I-39): the OS
  disk is `/dev/nvme0n1`; the data disk (attached at LUN 10) is found at
  install time by the disko layout's Azure hook as the one NVMe disk that is
  not the OS disk, `/dev/disk/repose/data` (I-41), and the post-install
  check asserts `/dev/vg-guests/thin` exists. `nixos-anywhere` destroys
  whatever is at the OS path.
- **01 host-nixos.** `hostd.service` is the unit name this configuration
  restarts after writing a join token, taken from
  `docs/interfaces/host-conventions.md`. If the unit is named differently,
  set `hostd_unit` rather than renaming anything.
- **06 gateway-edge.** The edge subnet NSG opens 22, 443 and 51820/udp to the
  internet and the operator SSH port to `operator_cidrs` and the VNet, which
  is exactly the port list in `docs/workstreams/06-gateway-edge.md` §5.1. The
  operator sshd must be on 2222, because every host provisioner jumps through
  it while 22 belongs to the user gateway.
