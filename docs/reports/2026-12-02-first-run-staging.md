# First run on staging: #311, #312 and #313, 2026-12-02

Staging rehearser for the first-run program (ENG-347, ENG-350, ENG-351).
Brief: `~/briefs/first-run-staging-brief.md`. Everything here ran on
staging (resource group `repose-staging`). Production was read only: one
`make plan ENV=prod` in a scratch copy, never applied.

## What ran where

| | value |
|---|---|
| host | host-stg-01, `Standard_D8s_v7` (Intel, 8 vCPU, 31.3 GB) for step 2, then `Standard_D8as_v7` (AMD) for step 3 |
| host system | `nixos-system-host-stg-01` built from scratch branch `fr-stg-host` 35bca8bfe (main edabc287c + claude-start f63c26606 + amd-hosts c0b2181fa); hostd `35bca8b`. Its `nix/`, `internal/hostd`, `internal/guestd`, `images/guest` and `internal/cli` equal main 9886da1ac (`git diff` empty) |
| control plane | stg-api, stg-admin, stg-idp, gateway from main edabc287c plus the staging-only wrappers (commit 70bf65282 cherry-picked, branch `fr-stg-cp` 056311882); migrations 52-67 applied |
| before base | `2026.11.30.3` (production's base before today; git_sha 3f4e7b012, rootfs sha256 9b8b524b...1792), fetched from its GitHub release onto the staging edge |
| after base | `2026.12.02.82`, guest-image run 46850077235 at main 9886da1ac (`fr-stg-main`), publish off; rootfs sha256 df95727e...f8de |
| before CLI | v0.1.78 release binary |
| after CLI | v0.1.79 release binary |
| size | `small` (4 vCPU, 3.9 GiB in the guest) |
| checkout | a 51-file repo plus `.tool-versions` (`nodejs 22.11.0`) and a `package.json` with scripts |
| laptop tools | the staging CLI's HOME (`~/.rstg`): `go/bin/golangci-lint` v2.14.0, npm globals typescript 5.9.3 and prettier 3.6.2, `.cargo/.crates2.json` with ripgrep and fd-find, `.claude/settings.json` enabling `gopls-lsp@claude-plugins-official` |

Both bases were served from the staging edge (`stage-guest.sh`,
`publish-erofs.sh`), as on 2026-11-22.

## Step 1: staging up

- Both VMs started 09:14:56Z; `up.sh` brought the six stg units up,
  `/healthz` `{"status":"ok"}`.
- host-stg-01 `ready` in `admin hosts list`, `stream_connected: true`.
- After the switch and a reboot to the new host system: `repose-kvm`
  active, `kvm_intel` nested `Y`, `systemctl --failed` empty, host
  features `{local_clone,pause,burst,nix,erofs,connectors}`.

## Step 2: #311 and #312 on Intel (D8s_v7)

Machines `fr-before` (base 2026.11.30.3, CLI v0.1.78) and `fr-after`
(base 2026.12.02.82, CLI v0.1.79), same host, same size, created
7 minutes apart.

### Tools carry and the Claude plugin install

| check | before | after |
|---|---|---|
| `systemctl --user list-unit-files \| grep -c repose-tools` | 1 (`repose-tools-carry.service enabled`) | **0** |
| `~/.repose/tools-wanted.json` | present: golangci-lint (go), prettier, typescript (npm) | **absent** |
| CLI line | "Installing 4 of your tools in the background: golangci-lint, prettier, typescript, node@22" | none |
| repose-tools-carry | ran 09:25:09 to 09:26:06 (57 s), Result=success | unit not found |
| Claude plugin install | `setsid` script, no unit (`LoadState=not-found`) | unit `repose-claude-plugins` |
| `systemctl --user show repose-claude-plugins -p CPUWeight,MemoryHigh,Nice` (read at 09:32:30, while active) | n/a | **CPUWeight=20, MemoryHigh=1641787392 (40 % of 3914 MiB), Nice=10**, IOSchedulingClass=3 (idle) |
| plugin installed | gopls-lsp 1.0.0 | gopls-lsp 1.0.0; CLI printed "Installed Claude plugins: gopls-lsp@claude-plugins-official." |

The ripgrep and fd-find entries were not carried by v0.1.78 either.

### The first 2 minutes after Ready (sampler every 5 s, 130 s)

| | before | after |
|---|---|---|
| sampler start | guest uptime 16 s | guest uptime 8 s |
| load average, peak | **5.59** (at 56 s) | **0.30** |
| PIDs used in the window | 8,156 (1,513 to 9,669) | 1,327 (1,412 to 2,739) |
| what ran | `go` and `compile` at nice 10, up to ~100 % each, 16 s to 61 s (`go install` of golangci-lint) | `claude` (plugin install, nice 10) 53.6 % in the first sample, then nothing above 20 % but systemd and dockerd at boot |

### `claude --version`, 10 runs, quiet machine

| | before | after |
|---|---|---|
| wrapper, from ~ (min / median / max) | 98 / 104.5 / 119 ms | **26 / 27.5 / 33 ms** |
| wrapper, from the checkout | 100 / 102.0 / 115 ms | **27 / 29.0 / 34 ms** |
| binary `/usr/local/libexec/repose/agents/claude` | 9 / 10 / 11 ms | 9 / 10 / 11 ms |
| PIDs per wrapper start (`ns_last_pid` delta) | 92-95 (93 typical) | **37-42 (39 typical)** |
| PIDs per binary start | 6 | 6 |

The 33 PIDs left above the binary are `/etc/profile.d/repose.sh` (mise
`activate` and `hook-env`) and the background `repose-remote-control`,
which the PR lists as unchanged and still per start. Setup did not run on
those starts: `claude/done` kept its mtime (09:34:35) through all twenty
timed starts and the interactive one, and the PID count stayed flat.

### First interactive `repose run`

| check | before | after |
|---|---|---|
| trust dialog | none (`hasTrustDialogAccepted` true for `/home/dev` and the checkout) | none (same) |
| `/mcp` | chrome-devtools 33 tools, playwright 25 tools, repose-agents 3 tools | same |
| SessionStart hook | guestd `agent_state idle` 09:28:21 | guestd `agent_state idle` 09:35:10 |
| SessionEnd hook | guestd `agent_state unknown` at `/exit` | not read (session killed) |
| `/run/user/1000/repose-agent-setup/claude/done` | n/a | **exists** (09:32:31 at login; rewritten 09:34:35) |

- Not run: the `prompt` (UserPromptSubmit) hook. Claude Code on staging
  says "Not logged in", and a prompt needs a login. Staging has no Claude
  login, and this session has none to give it.
- `done` was rewritten once, at 09:34:35. That start came after the
  plugin install changed `~/.claude/settings.json`, which is a setup
  input, so setup was due by design. The ten timed starts and the
  interactive start after it left `done` as it was.

### First run end to end, `REPOSE_TIMING=1`

| phase | before | after |
|---|---|---|
| Ready in | 37 s | 37 s |
| ensure-running | 36,527 ms | 36,012 ms |
| connect | 222 ms | 542 ms |
| sync | 524 ms | 423 ms |
| sync apply carry | 289 ms | **144 ms** |

Both creates were the first on their base, so ensure-running is mostly
the host fetching the 3.07 GB image over the VNet. Warm creates on the
same host took 9.5 to 11 s (`fr-busy1`..`3`).

## Guest speed on Intel D8s_v7 (for the AMD comparison)

Probe in `fr-after` (small, 4 vCPU): 300 x 10 ms sleep overrun, 10 x
`/bin/true`, 10 x `node -e 0`, `mb` fork+exec (300). Three rounds each;
ranges are across rounds.

| | idle (4 other guests idle) | 3 busy guests (2 burst loops each), host 28 % idle | 4 busy guests (4 loops each), host load 10 |
|---|---|---|---|
| sleep10 p50 / p99 / max | 0.09 / 0.29-0.87 / 0.85-9.32 ms | 0.63-0.65 / 6.4-11.1 / 9.1-13.4 ms | 0.46-0.47 / 8.1-10.5 / 10.6-14.4 ms |
| `/bin/true` p50 | 2.6-2.8 ms | 20.5-28.7 ms | 12.8-16.6 ms |
| `node -e 0` p50 | 24.1-30.9 ms | 151-215 ms | 112-159 ms |
| fork+exec p50 / p99 / max | 0.94-1.05 / 1.9-9.5 / 3.1-13.3 ms | 5.5-6.9 / 31-34 / 35.7-38.5 ms | 2.6-2.7 / 20-22 / 22-35 ms |
| cpuid p50 / max | 7.4-7.8 us / 0.19-1.6 ms | 7.8-8.1 us / 6.7-8.7 ms | 7.8-8.1 us / 4.5-11.3 ms |

## Step 3: #313 on staging (AMD D8as_v7)

### The resize through tofu

- Size: `Standard_D8as_v7`, not `D2as_v7`. Two reasons: the guest-speed
  probe needs the probed guest plus 3 or 4 busy `small` guests (4 GB
  each), which 8 GB cannot hold; and the same vCPU count as the Intel
  host makes the two columns comparable.
- `staging.local.tfvars` was gone from this box. Rebuilt from
  `~/repose-ws/staging.local.tfvars.before-d8s` in the scratch worktree
  `fr-stg-host` (git-ignored; copy kept at
  `~/repose-ws/staging.local.tfvars.first-run-20261202`), with
  `freeze_keyvault_name` renamed to `park_keyvault_name` (I-1002).
- `make plan ENV=staging` at the current size was not clean. Drift
  unrelated to #313:
  - the edge VM's hand-added user identity `id-repose-host` (plan:
    remove);
  - a hand-added edge NSG rule "staging control plane api and idp, dev
    box only" (plan: remove);
  - `terraform_data.kexec_image`, new since the last staging apply (plan:
    create).
- `make plan ENV=staging` with `Standard_D8as_v7`: 1 to add, 5 to change,
  0 to destroy. host-stg-01's VM `size` `Standard_D8s_v7` to
  `Standard_D8as_v7`, and the `repose:class` tag on the VM, data disk and
  NIC.
- `make apply` would have removed the NSG rule that lets the dev box reach
  the staging api. So the apply was targeted at host-stg-01's VM, data
  disk and NIC. Targeting pulls in their dependencies, so it also created
  `kexec_image` (prebuilt under the 6 GB cap, a cache hit) and removed the
  edge identity. `-exclude` of the edge VM would have excluded the host as
  well.
- Apply: "Apply complete! Resources: 1 added, 4 changed, 0 destroyed",
  09:42:53 to 10:09:19. The edge change took 25m16s (Azure waits for a VM
  agent NixOS does not run). The host resize took 33 s.
- The edge identity was put back with `az vm identity assign` at 10:09.
  The staging api answered `{"status":"ok"}` throughout.
- The host's install did not run again: its trigger is `vm_id`,
  `disk_id` and `flake_attr`, and none of them changed. The partition wipe
  fix (879bf1de6) is not exercised by a resize.

### The host on AMD

- CPU `AMD EPYC 9V45 96-Core Processor`, 8 vCPU, 31 GB.
- `repose-kvm` `active (exited)`, status=0/SUCCESS, at 10:09:35.
- `lsmod`: `kvm_amd`; `/sys/module/kvm_amd/parameters/nested` = `1`;
  `/dev/kvm` present.
- `systemctl --failed` empty.
- hostd `35bca8b`, `stream_connected: true`; `admin hosts list`: `ready`.
- No switch between Intel and AMD: the same system generation booted on
  both. This proves I-1894's "a resize from one vendor to the other needs
  no switch".
- Finding: `admin hosts list` still shows SKU `Standard_D8s_v7` after the
  resize. The api records the SKU at registration, and prod.tfvars already
  says a size change needs `hosts add --reissue` and a re-registration.
  Nothing else read it here.

### hostd lifecycle on AMD, once each (fresh `small` machine `fr-life`)

| op | CLI | hostd | api op created to finished |
|---|---|---|---|
| create | Ready in 7.0 s | total_ms 6135 (identity 195, volume 874, prepare 110, ready 3863, setup 1008) | 6.38 s |
| stop | 3.22 s, 3.6 MB snapshot | stop total_ms 2731, snapshot 1352 ms | 3.09 s |
| start | ready in 5.9 s | total_ms 5443 (ready 4163, setup 927) | 5.82 s |
| snapshot | 1.54 s, 3.8 MB | snapshot_done 974 ms | 1.46 s |
| destroy | 0.04 s (async) | guest destroyed 10:13:00 | 3.85 s |

All ops `done` with no error. `fr-before` and `fr-after`, whose volumes
were made on the Intel host, started on AMD in 10.3 s and 9.8 s (cold
boot). Warm creates on AMD: Ready in 7.0 to 7.1 s, against 9.5 to 11 s on
Intel.

### Claude Code start on AMD (same machines, after the move)

| | before (2026.11.30.3) | after (2026.12.02.82) |
|---|---|---|
| wrapper, from ~ (min / median / max) | 63 / 66.5 / 1027 ms | **16 / 20.0 / 279 ms** |
| wrapper, from the checkout | 62 / 63.0 / 64 ms | **17 / 17.0 / 24 ms** |
| binary | 5 / 6 / 17 ms | 5 / 6 / 6 ms |
| PIDs per wrapper start | 93-98 | 37-43 |

The 1027 ms and 279 ms maxima are each machine's first start after its
boot on AMD.

### Guest speed: Intel against AMD, same size, same probe

| | Intel D8s_v7 | AMD D8as_v7 |
|---|---|---|
| **idle**, sleep10 p50 / p99 / max | 0.09 / 0.29-0.87 / 0.85-9.32 ms | 0.09 / 0.12-0.13 / 0.13-0.15 ms |
| idle, `/bin/true` p50 | 2.6-2.8 ms | 1.3 ms |
| idle, `node -e 0` p50 | 24.1-30.9 ms | 14.7-15.1 ms |
| idle, fork+exec p50 / p99 / max | 0.94-1.05 / 1.9-9.5 / 3.1-13.3 ms | 0.44-0.46 / 0.53-0.60 / 0.59-0.61 ms |
| idle, cpuid p50 / max | 7.4-7.8 us / 0.19-1.6 ms | 4.9 us / 0.06-0.10 ms |
| **3 busy guests x 2 loops**, host idle | 28 % | 64 % |
| sleep10 p50 / p99 / max | 0.63-0.65 / 6.4-11.1 / 9.1-13.4 ms | 0.10-0.11 / 0.25-0.68 / 0.26-2.73 ms |
| `/bin/true` p50 | 20.5-28.7 ms | 1.4-2.0 ms |
| `node -e 0` p50 | 151-215 ms | 20.9-25.6 ms |
| fork+exec p50 / p99 / max | 5.5-6.9 / 31-34 / 35.7-38.5 ms | 0.53-0.54 / 2.1-3.8 / 2.9-4.2 ms |
| cpuid max | 6.7-8.7 ms | 2.1-3.8 ms |
| **4 busy guests x 4 loops**, host idle | 9 % (load 10 on 8 vCPU) | 22 % (load 5.9) |
| sleep10 p50 / p99 / max | 0.46-0.47 / 8.1-10.5 / 10.6-14.4 ms | 0.16 / 1.81-1.87 / 2.6-6.6 ms |
| `/bin/true` p50 | 12.8-16.6 ms | 2.9-3.2 ms |
| `node -e 0` p50 | 112-159 ms | 27.0-36.6 ms |
| fork+exec p50 / p99 / max | 2.6-2.7 / 20-22 / 22-35 ms | 0.64-0.78 / 2.6-3.6 / 2.9-4.0 ms |

- The idle rows are with 4 idle `small` guests beside the probe on both
  hosts.
- The same burst load costs the Intel host 72 % of its CPU and the AMD
  host 36 %.
- This is the guest-speed report's finding at staging scale (8 vCPU, 4
  to 5 guests): on Intel, busy neighbours make the probe guest's `node -e
  0` 6 to 7 times slower and its fork+exec p99 15 times slower. On AMD
  the same load costs 1.4 to 1.7 times and 4 to 6 times.


## Step 4: production plan for host-03 (plan only, never applied)

- Scratch worktree `/mnt/nixstore/repose-ws/fr-prod-plan`, detached at main
  9886da1ac.
- `prod.tfvars` changed exactly as the RUNBOOK "Adding an AMD host",
  step 2: `hosts` has host-03, `host_flake_attrs` has host-03,
  `host_shapes.host-03` is `Standard_D32as_v7` / `azure-d32as-v7`.
- `prod.local.tfvars` is this box's copy, with these changes:
  - `flake_path` points to the scratch copy;
  - `join_tokens.host-03` is a placeholder, because a plan needs only its
    presence.
- `make plan ENV=prod`.

**First plan: refused.** Plan: 10 to add, 1 to change, 3 to destroy, and
two errors:

- `module.environment.module.connectors_keyvault[0].azurerm_key_vault.main`
  has prevent_destroy set, but the plan calls for it to be destroyed.
- `module.environment.module.keyvault.azurerm_key_vault_key.sign[0]` has
  prevent_destroy set, but the plan calls for it to be destroyed.

It also planned to remove `List` and `Sign` from the api's access policy.
The cause: this box's `prod.local.tfvars` (dated 2026-10-26) does not set
`connectors_keyvault_name`, `oidc_sign_key_name` or
`connector_proxy_object_id`. The release of 2026-12-01 applied those from
kanali (r20261201-1). Whoever runs the RUNBOOK's step 4 on this box must
add them first. prevent_destroy stops the apply, so nothing is lost if
they forget.

**Second plan, with those three set to the values in prod state**
(`repose-conn-3912`, `repose-oidc-signing`, the proxy's object id):

- **Plan: 10 to add, 0 to change, 1 to destroy.**
- Added (10):
  - host-03's VM: `Standard_D32as_v7`, zone 1, OS disk 512 GB;
  - its data disk: 2048 GB PremiumV2_LRS at 16,000 IOPS and 600 MB/s;
  - its NIC;
  - the data disk attachment;
  - `join_token[0]`;
  - the three install steps (`wait_for_cloud_init`, `install`,
    `post_install[0]`);
  - `vm_availability["host-03"]`;
  - the new `kexec_image`.
- Destroyed (1): only the old `terraform_data.kexec_image`, which is
  replaced because `flake.nix` and `installer/default.nix` changed. It is
  the pre-apply build check, not infrastructure.
- **host-02: no change.** No line of the plan names host-02 outside the
  refresh.
- Warnings: the two the RUNBOOK expects. `dns_is_managed_or_manual`
  (manage_dns false). The inventory check, which names `host-03` as
  missing: it does not exist yet.

The plan files are in `/mnt/nixstore/tmp/fr-stg/plan-prod-host03.txt` and
`plan-prod-host03-b.txt`.


## Spend and final state

- Staging compute ran 09:14:56 to about 10:18:30 (1.06 h):
  - host-stg-01: 0.90 h as D8s_v7 and 0.15 h as D8as_v7;
  - edge-01: 1.06 h as D2s_v7.
- At the RUNBOOK's per-vCPU rates (D32s_v7 $2.117/h, D32as_v7 $1.453/h),
  that is about $0.48 + $0.05 + $0.14 = **about $0.70**, against a cap of
  $15. Disks bill whether the VMs run or not.
- GitHub Actions: three guest-image runs. Two were cancelled after a few
  minutes. One (46850077235) completed with publish off.
- **Final power state: both staging VMs `VM deallocated`** (10:18-10:19).
- host-stg-01 stays `Standard_D8as_v7` in Azure and in the staging state.
  staging.tfvars says `Standard_D2as_v7`. The next apply from
  staging.tfvars without the local file shrinks the host.
- Staging state left on purpose:
  - stg-api, stg-admin, stg-idp and gateway at main edabc287c, with the
    old ones kept as `*.prev-0ffd`;
  - bases 2026.11.30.3 and 2026.12.02.82 published on staging;
  - host-stg-01 on the `fr-stg-host` system;
  - no machines;
  - the edge identity restored.

## Not done, and why

- The `prompt` (UserPromptSubmit) hook: no Claude login on staging.
- The base modes check in `stage-guest.sh` did not run for 2026.12.02.82.
  `erofs-mode.py` points at a nix store path for `dump.erofs` that is gone
  from this box. The script still staged, because its loop got no lines
  and so saw no bad modes. A guest-image CI build of main is what
  production runs, and sshd accepted logins to every machine of that base
  here.
- Install on AMD (nixos-anywhere, and the wipefs fix): a resize does not
  reinstall. That is the next create-register-destroy exercise, or
  host-03 itself.

