# Why every process is slow in host-02 guests

2026-12-02, guest-speed investigator (ENG-351, decision I-1894). Brief:
the first-run mini-conductor's, from the owner's charge "We must not
accept this is how it is."

## The answer in four lines

- The stalls are real wall-clock time and they are below host-02's own
  kernel: host-02 (Linux/KVM, L1) believes the guest vCPU is running in
  guest mode while the guest makes no progress for 10 to 220 ms. That
  time is spent in Azure's Hyper-V (L0) running a nested guest.
- They are not load and not our cgroups: they are there at 0.67 busy
  vCPU per core with the guest's cgroup unthrottled, on an idle guest,
  and on a guest with one online vCPU.
- The same guest image, kernel and Cloud Hypervisor on an Azure **AMD**
  v7 VM (the dev box, nested the same way) has none of them: 10 ms
  sleep p99 0.13 ms against 72-142 ms, `fork`+`exec` p99 0.6-2.7 ms
  against 20-155 ms.
- Nothing we can set inside host-02 or inside the guest removes the
  stall. Fewer vCPUs shortens the tail of `fork`+`exec` about tenfold
  but leaves 110-184 ms freezes. See "Status" for what is still open.

## Method

The brief's probe, in every place below unless a row says otherwise:
300 x `time.sleep(0.01)` overruns (python3), 10 x `/bin/true`,
`node -e 0` and `jq`, plus two additions:

- **spin gap**: one thread reads the monotonic clock in a loop for 3 s;
  every gap over 0.2 ms is time the thread did not run. Its own
  scheduler delay (`/proc/self/schedstat`) is subtracted, so what is
  left is time the CPU under it was taken away.
- **`mb`**, a 40-line C microbenchmark (`cpuid`, which always exits to
  the hypervisor; `rdtsc`; `clock_gettime`; a syscall; 2,000 `fork`;
  300 `fork`+`exec` of `/bin/true`), percentiles min/p50/p99/max.

host-02 work was read-only: `/proc`, `/sys`, KVM debugfs counters, and
two tracefs captures in a private instance (`instances/gs`, removed
after each, global tracing untouched). In-guest work ran only on the
owner's `frtemp` (temporary, made by the conductor as the owner) via
`repose-admin projects exec`. Dev-box guests are the published base
`guest-2026.12.01.10` (sha256 checked against its manifest) booted by
the static Cloud Hypervisor v53.0 with production's flags, PID 1
replaced by the probe through the initramfs's `repose.init=`.

## Measurements

### 1. The stall is below host-02 (measured)

frtemp, large (6 vCPU, 8 GiB), idle (load 0.4-1.3), host-02 63-67 %
idle by `/proc/stat`, 05:44-06:01 UTC.

| | runs | sleep10 overrun p50 / p99 / max | spin: lost per 3 s, max gap |
|---|---|---|---|
| frtemp guest | 4 | 0.13-0.84 / 72-142 / 128-182 ms | 541-1370 ms, 87-164 ms |
| host-02 itself | 3 | 0.08 / 5.1-9.6 / 15-41 ms | 110-254 ms, 8-25 ms |

On host-02 itself the spin's lost time equals its own run-queue delay
to within 7 ms, so Hyper-V gives host-02 its CPUs whenever host-02 runs
its own code. In the guest, the spinning thread's own delay was 1-9 ms
of 541-1370 ms lost.

Two traces of the vCPU thread under a 3 s spin pinned to guest vcpu2
(kvm_entry, kvm_exit, sched_switch, sched_migrate_task):

| | trace 1 | trace 2 |
|---|---|---|
| guest lost (its own count) | 451 ms | 605 ms |
| host-02: in guest mode | 2856 ms | 2820 ms |
| host-02: KVM exit handling | 31 ms | 34 ms |
| host-02: vCPU thread off-CPU | 114 ms | 147 ms |

So about three quarters of the lost time passes while host-02 has
entered the guest and is waiting for it to exit. In one 60 ms stretch
the guest's kernel made no timer write (a running guest writes its TSC
deadline about once a millisecond), host-02 saw only host interrupts
every ~5 ms and re-entered each time, and the guest RIP was the same
instruction (`pvclock_clocksource_read_nowd+0x10`) at all 10 exits.
Exit handling in KVM is 1 %: exits are cheap where host-02 can see them.

Most stalls (31 of 35 over 8 ms) had no move of the vCPU thread to
another host CPU, so pinning is not expected to help.

### 2. Not load and not our CPU limiter (measured)

- frtemp's cgroup `nr_throttled` stayed at 185 (all from the boot cap)
  across every run; `cpu.max` is `max`.
- Guests summed to ~10.7 busy vCPUs on 16 cores (0.67/core) at 05:46,
  under the `HostCPUSaturated` threshold of 1/core, and the stalls were
  as large as at 05:21 (18 busy vCPUs).
- Exit rates per idle guest: 800-2,000 per s (KVM debugfs, 10 s);
  the busiest guest 14,000 per s.
- Nested EPT flush hypercalls from host-02 to Hyper-V
  (`hyperv_nested_flush_guest_mapping*`): 1 in 10 s host-wide, so
  `free_page_reporting` is not causing flush storms.

### 3. Exit cost and process start (measured)

`mb`, three runs each:

| | cpuid p50 / max | fork+exec p50 / p99 / max | fork p50 / p99 |
|---|---|---|---|
| frtemp on host-02 (Intel, 11 guests) | 8.2-8.4 us / 69-80 ms | 1.2-1.5 / 129-155 / 150-213 ms | 0.14-0.17 / 4.7-17.6 ms |
| guest on dev box (AMD, 1 guest) | 5.2-5.3 us / 0.05-2.0 ms | 0.55-0.70 / 1.1-2.7 / 3.2-5.6 ms | 0.06-0.07 / 0.3-0.9 ms |
| guest on dev box (AMD, 1 + 7 idle guests, 56 guest vCPUs on 8) | 2 runs | 0.47-0.70 / 0.6-1.5 / 1.0-83 ms | 0.05-0.08 / 0.1-0.5 ms |
| dev box itself | | 1.06 / 4.1 / 5.0 ms | |

Probe on the dev-box AMD guest, 6 vCPU, 3 boots: sleep10 p99
0.13-0.15 ms, max 0.20-0.60 ms; spin lost 64-144 ms per 3 s, max gap
2.7-3.6 ms; `/bin/true` p50 1.6-1.7 ms; `node -e 0` p50 20-22 ms.
With 7 idle guests beside it: sleep10 p99 0.13/0.29 ms.
With three guests each running 1-2 busy loops on the 8-vCPU dev box
(more demand than CPUs, plus the dev box's own load 2.4-4.0):
sleep10 p99 2-18 ms, max 9-78 ms. That is contention, and it is still
smaller than the idle Intel guest.

## Hypotheses

| # | Hypothesis | Test | Verdict |
|---|---|---|---|
| H1 | Host load / busy vCPUs per core | stalls at 0.67/core; same size at 1.1/core | killed as the cause; contention adds on top |
| H2 | Our cgroup cap (I-1126) | nr_throttled flat, cpu.max max | killed (fixed by I-1798) |
| H3 | Host-02 scheduler or KVM exit handling | trace: 1 % exit handling, 4-5 % off-CPU, 75 % of loss in guest mode | killed as the main cause; the off-CPU share is real but small |
| H4 | Guest idle path (halt-poll) | `cpuidle-haltpoll` on vs off in frtemp, 3 runs each | no effect: p99 48-69 vs 55-89 ms, max 100-125 vs 67-169 ms |
| H5 | Too many vCPUs (IPIs, TLB shootdowns) | 5 of 6 vCPUs offlined in frtemp, 3 runs each | partial: fork+exec p99 1.3-10 ms vs 11-103 ms; sleep10 p99 25-43 vs 45-61 ms; max still 110-184 ms |
| H6 | `free_page_reporting` flush storms | nested flush hypercalls counted | killed: 1 per 10 s host-wide |
| H7 | vCPU migrations between host CPUs | stalls vs migrations in the trace | killed: 31 of 35 stalls had none |
| H8 | Intel nested on Hyper-V (L0) itself | AMD v7 vs Intel v7 | **strongest lead**; clean pair pending (Status) |

## Ranked options

1. **Hosts on Azure AMD v7** (`docs/proposals/2026-12-02-amd-hosts.md`).
   The only change measured to remove the stall: two orders of
   magnitude on the tail, 31 percent cheaper per hour
   (`D32as_v7` $1.453 against `D32s_v7` $2.117, East US retail). It
   reverses `DESIGN.md` §4's AMD exclusion, which rests on a 2022
   measurement. Needs the clean pair below first, then staging, then
   the owner (a production host change).
2. **Fewer vCPUs per guest on Intel.** Measured in frtemp with 5 of 6
   vCPUs offline: `fork`+`exec` p99 about ten times shorter, sleep p99
   about 1.5 times. It does not remove the 110-184 ms freezes and it
   changes the size classes and so pricing: owner's decision, and not
   worth taking ahead of option 1.
3. **Leave the nesting** (containers with gVisor or Kata, one Azure VM
   per tenant, Hetzner/Latitude metal). Not measured here. Larger
   change to isolation or to the provider; only worth a proposal if
   option 1 fails on the clean pair.

No small win is proven on Intel, so no PR ships from this report.
`cpuidle-haltpoll` in the guest (H4) was the one guest-side knob
measured, and it changed nothing.

## What changes in DESIGN and DECISIONS

Nothing yet. If option 1 is taken: `DESIGN.md` §4 "Hardware" (Intel
only, the AMD penalty sentence) and `RESEARCH.md` §1's AMD paragraph,
with a decision entry citing this report; `nix/hosts/kernel.nix` loads
`kvm-amd` beside `kvm-intel`.

## Status: what could not be tested, and why

Azure sign-in on the dev box expired; the tenant blocks device-code
login (AADSTS530035), and staging's edge (172.206.225.242) does not
answer on 22 or 2222, so staging cannot be started either. host-02 is
read-only. So the confound "Intel v7 nested in general" against
"host-02's state (11 guests, NixOS 6.18 host kernel, its load)" is
**open**. Every test below **needs owner sign-in** (`az login` on the
dev box) and fits the $25 cap with room to spare; each VM is
`--security-type Standard`, East US, Ubuntu 24.04, destroyed the same
day.

| # | VM size | $/h | hours | ~$ | Question it answers |
|---|---|---|---|---|---|
| A | Standard_D8s_v7 (Intel Granite Rapids, as host-02) | 0.529 | 2 | 1.06 | Does an idle Intel v7 host with one guest show the stall? Yes = Intel nested on Hyper-V; no = something about host-02. Then, on the same VM, one at a time with the probe 3x before/after: host `halt_poll_ns` 0; vCPU pinning; `free_page_reporting` off; THP `always`; CH `kvm_hyperv=on`; guest `no-kvmclock` / `tsc=reliable`; host kernel 6.18 (host-02's) against Ubuntu's; 1 vs 8 guests. |
| B | Standard_D8as_v7 (AMD Turin) | 0.363 | 2 | 0.73 | The same probe on a clean AMD v7 that is not the shared dev box: confirms option 1's numbers with no other tenants of the box. |
| C | Standard_D32as_v7 (AMD Turin) | 1.453 | 2 | 2.91 | host-02's shape (11 guests, 6 vCPU, 8 GB, burst/weights) on AMD at host-02's size: does the AMD result hold at scale and under load like 05:21's 18 busy vCPUs? |
| D | Standard_D32s_v7 (Intel, host-02's size), only if A shows no stall | 2.117 | 2 | 4.23 | Reproduce host-02 on a clean D32s_v7 with 11 guests, to find which of host-02's properties brings the stall. |

A + B + C is about $4.70; with D about $8.90.

## Files

`2026-12-02-guest-speed-data/`: `probe-init.sh` (the probe as the
guest's PID 1), `run.sh` (boots the published base under CH 53 with
production's flags), `mb.c`, `spin2.py`/`spin3.py` (spin gap, plain and
pinned), `tr.sh`/`tr2.sh` (private tracefs captures on a host),
`rd2.sh` (vCPU schedstat sampler), `ana.py` (trace breakdown), and
`out/` (the dev-box guests' serial logs).
