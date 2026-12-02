# Why every process is slow in host-02 guests

2026-12-02, guest-speed investigator (ENG-351, decision I-1894). Brief:
the first-run mini-conductor's, from the owner's charge "We must not
accept this is how it is."

## The answer

- The stalls are real wall-clock time, and they happen below host-02's
  own kernel: host-02 (Linux/KVM, L1) has entered the guest and waits
  for it while the guest makes no progress for 10 to 220 ms. The time
  is spent in Azure's Hyper-V (L0) running nested guests.
- **They come from the other guests on the same host, not from the
  guest that stalls, and only on Intel.** Reproduced on a fresh
  `Standard_D32s_v7` (host-02's size and CPU): one guest alone, or ten
  idle or CPU-spinning neighbours, show none (10 ms sleep p99
  0.12-0.29 ms). Ten neighbours that start processes in bursts or wake
  many sleeping threads, with the host 46 % idle, bring host-02's
  numbers back exactly: sleep p99 69-96 ms, max 100-146 ms,
  `fork`+`exec` p99 126-137 ms, `node -e 0` p50 227-230 ms, in a guest
  booted from the published base with production's Cloud Hypervisor
  argv and full systemd.
- The same scenario on a fresh **AMD** `Standard_D32as_v7` does not
  stall: sleep p99 0.23-0.74 ms, `fork`+`exec` p99 2.2-2.9 ms, at
  58-64 % idle. The same sleeping-thread load costs the Intel host 84 %
  of its CPU and the AMD host 18 %.
- Nothing we can set removes it on Intel. Measured and ruled out on the
  reproducer: host `halt_poll_ns` 0 and 2 ms, host `idle=poll`,
  `cpuidle-haltpoll` in every guest, `free_page_reporting` off, the
  host-02 6.18.57 kernel itself, host size, guest count. Giving the
  probed guest its own physical cores halves the tail and leaves
  62-80 ms freezes. Fewer vCPUs per guest shortens the `fork`+`exec`
  tail about tenfold and leaves 110-184 ms freezes.
- Recommendation: hosts on Azure AMD v7
  (`docs/proposals/2026-12-02-amd-hosts.md`), 31 % cheaper per hour.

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

### 4. Clean Azure VMs (measured, 06:19-07:23 UTC)

Four VMs in a throwaway group `repose-gs-20261202`, East US, Ubuntu
24.04, kernel 7.0.0-1020-azure, `--security-type Standard`, ssh open
to the dev box only, deleted the same day (`az group exists` false).
Every guest is the published base `guest-2026.12.01.10` (sha256
checked), Cloud Hypervisor v53.0 static, 6 vCPU, 8 GiB `shared=on`,
`free_page_reporting=on`. Rows marked *prod* boot full systemd with
guestd and production's exact argv (tap, vsock, virtiofsd `claude-auth`,
the volume's rate limiter); the probe runs as a systemd unit. Other
rows boot with the probe as PID 1. Each row is 3 runs; ranges are
min-max over the runs.

Neighbours are 2 GiB guests. *Bursty*: each loops 20 x `/bin/true`, a
short python, a random 10-90 ms sleep. *Sleepy*: 6 python threads each
sleeping 0.5 ms in a loop. *Spin*: busy loops. *cpuid* and *mem*:
a `cpuid` loop, and a 64 MB map-touch-unmap loop.

| VM | scenario | host idle | sleep10 p99 / max (ms) | spin lost / 3 s, max gap | fork+exec p50 / p99 (ms) |
|---|---|---|---|---|---|
| A D8s_v7 Intel | alone | 98 % | 0.13-0.22 / 0.32-0.34 | 0-2 ms, 0.6 | 1.09-1.14 / 1.3-1.6 |
| A | 7 idle neighbours | 83 % | 0.13-0.15 / 0.17-0.26 | 0-3 ms | 1.07-1.12 / 1.6-1.7 |
| A | 3 spin neighbours | 45 % | 0.15-0.49 / 0.47-0.55 | 3-300 ms, 4.0 | 1.13-1.24 / 4.7-8.4 |
| A | alone, host-02's 6.18.57 kernel | 98 % | 0.17-0.22 / 0.29-0.45 | 0-1 ms | 0.97-1.12 / 1.2-1.6 |
| B D8as_v7 AMD | alone | 98 % | 0.12-0.13 / 0.13-0.22 | 0 | 0.69-0.70 / 0.76-0.91 |
| B | 7 idle neighbours | 99 % | 0.12-0.13 / 0.13-0.14 | 0 | 0.68-0.71 / 0.79-0.89 |
| B | 3 spin neighbours | 45 % | 0.11 / 0.11-0.12 | 1-13 ms, 2.0 | 0.72-0.74 / 4.4-4.7 |
| B | alone, *prod* | 98 % | 0.12-0.15 / 0.13-0.15 | 0-2 ms | 0.50-0.71 / 0.59-0.82 |
| D D32s_v7 Intel | alone | 99 % | 0.12-0.22 / 0.28-0.65 | 0-1 ms | 1.04-1.07 / 1.1-1.4 |
| D | alone, *prod* | 99 % | 0.19-0.21 / 0.21-0.38 | 0 | 0.91-0.92 / 1.2-1.3 |
| D | 10 spin neighbours | 49 % | 0.16-0.29 / 0.26-3.1 | 0-7 ms | 1.13-1.16 / 1.4-1.7 |
| D | 10 spin neighbours x2 | 24 % | 0.53-4.0 / 3.6-10.5 | 20-1275 ms, 6.2 | 1.24-1.26 / 3.9-7.1 |
| D | 10 cpuid neighbours | 62 % | 0.12-0.35 / 0.27-0.84 | 0-3 ms | 1.17-1.22 / 2.4-4.0 |
| D | 10 mem neighbours | 61 % | 0.63-0.69 / 0.69-3.2 | 7-14 ms, 9.7 | 1.17-1.25 / 2.6-5.3 |
| **D** | **10 bursty neighbours** | **46 %** | **73-95 / 104-114** | **979-1123 ms, 82-104** | **2.27-2.56 / 133-157** |
| **D** | **10 bursty, *prod*** | **46 %** | **69-96 / 100-146** | **1014-1217 ms, 96-140** | **1.41-4.28 / 126-137** |
| D | 10 bursty x2 | 18 % | 71-87 / 77-122 | 1744-1865 ms | 4.86-6.56 / 139-159 |
| D | 10 sleepy neighbours | 16 % | 74-81 / 86-120 | 1887-1978 ms | 7.36-7.99 / 126-142 |
| C D32as_v7 AMD | 10 bursty | 78 % | 0.17-0.68 / 0.62-2.2 | 6-206 ms, 3.9 | 0.69-0.73 / 1.4-2.3 |
| **C** | **10 bursty x2, *prod*** | **58-64 %** | **0.23-0.74 / 0.72-1.37** | **138-230 ms, 3.9** | **0.56-0.67 / 2.2-2.9** |
| C | 10 bursty x2 | 64 % | 0.26-0.88 / 0.78-1.72 | 209-302 ms, 3.6 | 0.68-0.80 / 2.2-2.9 |
| C | 10 bursty x4 | 35 % | 1.34-2.16 / 2.9-5.3 | 763-856 ms, 8.1 | 0.83-1.06 / 3.0-5.1 |
| C | 10 sleepy neighbours | 82 % | 0.16-0.26 / 0.17-1.24 | 0 | 0.73-0.80 / 1.1-1.8 |

`node -e 0` p50: D alone *prod* 22-31 ms, D bursty *prod* 227-230 ms;
B alone *prod* 17-25 ms, C bursty x2 *prod* 22-28 ms.

Knobs tried on the Intel reproducer (D, 10 bursty or sleepy
neighbours), 3 runs each, against the 73-95 / 104-114 ms baseline:

| knob | sleep10 p99 / max (ms) | fork+exec p99 (ms) | verdict |
|---|---|---|---|
| host `halt_poll_ns=0` (bursty, 44 % idle) | 70-116 / 109-123 | 85-131 | no effect |
| host `halt_poll_ns=2000000` (bursty, 26 % idle) | 40-60 / 89-128 | 11-68 | partial, costs CPU |
| `free_page_reporting` off everywhere (bursty, 45 % idle) | 73-81 / 84-112 | 96-125 | no effect |
| probe guest on 3 exclusive physical cores (bursty, 43 % idle) | 38-46 / 62-80 | 22-42 | halves it, does not remove it |
| `cpuidle-haltpoll` in every guest (sleepy, 17 % idle) | 65-98 / 91-120 | 128-141 | no effect |
| host `idle=poll` (sleepy, 17 % idle) | 68-85 / 88-102 | 94-158 | no effect |

What the bursty load does at the host, traced on D for 5 s (private
tracefs instance): per second 79,000 `CPUID` exits, 30,000
`MSR_WRITE`, 21,000 external-interrupt exits, 17,000 `HLT` exits and
17,700 Hyper-V IPI hypercalls from host-02's kernel (`hyperv_send_ipi_one`),
194 EPT violations, 108 Hyper-V TLB-flush hypercalls. A neighbour that
only exits on `CPUID` (no halts) caused nothing; one that only halts
and wakes caused the whole effect. So the trigger is the halt-and-wake
traffic of other guests' vCPUs, which on Intel nested costs Hyper-V
time that other guests' vCPUs lose, including guests on other cores.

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
| H8 | Intel nested is slow by itself | one guest on a fresh D8s_v7 and D32s_v7 | killed: sleep10 p99 0.12-0.22 ms |
| H9 | host-02's own state: its 6.18.57 kernel, its size, guest count | that kernel on a D8s_v7 (kexec); a D32s_v7; 7-10 idle neighbours | killed: no stall in any |
| H10 | Other guests' halt-and-wake traffic on Intel nested | 10 bursty or sleepy neighbours on a D32s_v7 | **confirmed**: reproduces host-02 at 46 % host idle, with production's argv and full systemd; spin, `cpuid`-only and memory-churn neighbours do not |
| H11 | The same on AMD | same neighbours on a D32as_v7 | **does not happen**: p99 0.23-0.74 ms at 58-64 % idle, 1.3-2.2 ms at 35 % |
| H12 | Host knobs fix H10 on Intel | `halt_poll_ns` 0 / 2 ms, `idle=poll`, guest haltpoll, fpr off, exclusive cores | killed: none removes it; exclusive cores and 2 ms halt-poll halve it at a CPU cost |

## Ranked options

1. **Hosts on Azure AMD v7** (`docs/proposals/2026-12-02-amd-hosts.md`).
   Measured to remove the stall at host-02's size, CPU and load shape,
   with production's guest and argv: sleep p99 0.23-0.74 ms against
   69-96 ms, `fork`+`exec` p99 2.2-2.9 ms against 126-137 ms, and
   31 percent cheaper per hour (`D32as_v7` $1.453 against `D32s_v7`
   $2.117, East US retail). It reverses `DESIGN.md` §4's AMD
   exclusion, which rests on a 2022 measurement. Next: a host install
   on staging, then the owner (a production host change).
2. **Halve it on Intel while option 1 is built**: give each guest its
   own physical cores (a cpuset per guest, no sharing), or host
   `halt_poll_ns` 2 ms. Measured on the reproducer: p99 38-46 ms and
   40-60 ms instead of 73-95 ms, freezes of 62-128 ms left. Exclusive
   cores end CPU oversubscription, which is a capacity and pricing
   change (I-734); halt-poll burns host CPU. Neither is worth a PR
   ahead of option 1, so none is opened.
3. **Fewer vCPUs per guest on Intel.** Measured in frtemp with 5 of 6
   vCPUs offline: `fork`+`exec` p99 about ten times shorter, sleep p99
   about 1.5 times, freezes of 110-184 ms left. Changes the size
   classes and so pricing.
4. **Leave the nesting** (containers with gVisor or Kata, one Azure VM
   per tenant, metal elsewhere). Not measured. Not needed if option 1
   holds on a real host.

No small win is proven, so no PR ships from this report.

## What changes in DESIGN and DECISIONS

Nothing until the owner rules. If option 1 is taken: `DESIGN.md` §4
"Hardware" (Intel only, the AMD penalty sentence) and `RESEARCH.md`
§1's AMD paragraph, with a decision entry citing this report;
`nix/hosts/kernel.nix` loads `kvm-amd` beside `kvm-intel`. The
`HostCPUSaturated` alert's premise (I-738: tail latency follows busy
vCPUs per core) holds only for CPU-bound neighbours; on Intel nested,
halt-and-wake traffic stalls guests well below that threshold.

## Status: what is not proven

- No hostd on the test hosts: they ran Ubuntu with Cloud Hypervisor
  started by hand with production's argv. hostd adds the cgroup
  weights (I-1798) and its own processes; neither touches what H10
  measures, but a real AMD host install on staging is still the proof
  the proposal asks for. Staging's edge (172.206.225.242) did not
  answer on 22 or 2222 all day.
- The neighbour loads are synthetic. They reproduce host-02's numbers;
  that host-02's tenants' agents produce the same halt-and-wake traffic
  is inferred from the match, not traced on host-02.
- Hyper-V's internals are closed, so the mechanism below host-02's
  kernel (why another guest's halt-and-wake costs this guest time on a
  different core) is measured as an effect, not explained.

### Azure spend

Group `repose-gs-20261202`, East US, created 06:18:57, deleted 07:23:01
UTC (`az group exists -n repose-gs-20261202` = false). Retail on-demand;
times from create to group delete.

| VM | size | hours | $/h | ~$ |
|---|---|---|---|---|
| gs-a-intel | Standard_D8s_v7 | 1.07 | 0.529 | 0.57 |
| gs-b-amd | Standard_D8as_v7 | 1.07 | 0.363 | 0.39 |
| gs-d-intel32 | Standard_D32s_v7 | 0.98 | 2.117 | 2.07 |
| gs-c-amd32 | Standard_D32as_v7 | 0.71 | 1.453 | 1.03 |
| 4 x 64 GB StandardSSD OS disk, 4 public IPs | | ~1 | | ~0.06 |
| **total** | | | | **~4.12** |

## Files

`2026-12-02-guest-speed-data/`: `probe-init.sh` (the probe as the
guest's PID 1, with the neighbour loads `gs.load`, `gs.burst`,
`gs.cpuid`, `gs.sleepy`, `gs.mem`, `gs.hp`), `nbload`, `cpuidloop.c`,
`run.sh` (a guest under CH 53), `run-prod.sh` and `gs-probe.service`
(production's argv, full systemd, the probe as a unit), `r4.sh`,
`r5.sh`, `rprod.sh` (neighbours plus probe), `mb.c`, `spin2.py` /
`spin3.py`, `tr.sh` / `tr2.sh` / `tr3.sh` (private tracefs captures),
`rd2.sh`, `ana.py`, and `out/` (the dev-box guests' serial logs).
