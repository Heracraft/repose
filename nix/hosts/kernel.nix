# The host kernel: which one, and the modules, parameters and sysctls a host
# needs before hostd starts.
# The module list is fixed here instead of locking modules (hardening.nix)
# because hostd creates taps and Cloud Hypervisor opens /dev/kvm after boot.
{ config, lib, pkgs, ... }:
let
  textfileDir = "/var/lib/node_exporter/textfile";

  # Fault-around is the half of the shmem hole-punch race that ignores the
  # punch: on one fault the kernel maps this many bytes of nearby pages at
  # once through `filemap_map_pages`, which does not take the invalidate
  # lock, so it re-installs PTEs for pages a `fallocate(PUNCH_HOLE)` is
  # removing. Free page reporting punches exactly those holes in the memfd
  # behind a guest's RAM, so every host running a ballooning guest is
  # exposed (DECISIONS I-1040). host-02 faulted twice, 2026-11-03 10:52:24Z
  # (one page) and 2026-11-04 04:20:26Z (three), both in the same guest's
  # `__balloon` thread.
  #
  # 4096 is one page per fault, which closes the window. It costs minor
  # faults and nothing else: no restart, no drain, no effect on park images.
  # It is a mitigation and not a fix -- upstream's `invalidate_lock` patch
  # is posted and unmerged, and nobody has shown 4096 closes this instance
  # rather than narrowing it. A third fault on a host already at 4096 means
  # it did not.
  #
  # The default is the mitigation because every repose host runs guests that
  # balloon. Set it back to the kernel's 65536 per host if upstream lands a
  # fix and this becomes a cost for nothing.
  faultAround = config.repose.host.faultAroundBytes;

  # repose-kernel-check reads back the boot-time facts about a host that
  # nothing else in this repository reads back at all (DECISIONS I-1010).
  #
  # Two paging checks:
  #
  #   large_hash_linear   the `Dentry cache hash table ... linear` line this
  #                       boot printed. A *positive* read of the allocation
  #                       path that has never faulted, which is what
  #                       docs/CHECKLIST.md already asks for -- not the
  #                       absence of a symbol from /proc/vmallocinfo.
  #   cmdline_recognised  no `Unknown kernel command line parameters` line.
  #                       The general guard for every parameter this file
  #                       ever grows, and the exact line that caught I-988
  #                       after a host had been switched AND rebooted for a
  #                       parameter the kernel never took.
  #
  # and one read that no rule looks at, large_hash_vmalloc_absent, because
  # its positive state cannot be produced anywhere we can test: this is the
  # only fleet and no machine here has more than one NUMA node. Letting an
  # unconfirmed read veto a confirmed one would be I-968's shape inside the
  # guard written against I-968.
  #
  # Not here: panic_on_oops, which hostd exports and HostPanicOnOopsOff
  # reads, and a NUMA node count, which nothing alerts on, no dashboard
  # shows and no code reads.
  kernelCheck = pkgs.writeShellApplication {
    name = "repose-kernel-check";
    runtimeInputs = [ pkgs.coreutils pkgs.gnugrep pkgs.systemd ];
    text = ''
      out=${textfileDir}/repose_kernel.prom
      tmp="$out.tmp"
      state=/var/lib/repose/kernel-check.state

      # Every check starts red. A check that is never computed -- because
      # this script died, or journalctl hung, or a grep was added without
      # its assignment -- publishes 0 and pages, rather than publishing
      # nothing: `noDataState: OK` makes an absent series green, so silence
      # is the one failure a textfile writer must not have.
      large_hash_linear=0
      cmdline_recognised=0
      large_hash_vmalloc_absent=0
      fault_around_off=0

      publish() {
        {
          echo "# HELP repose_kernel_check 1 when this boot satisfies the named kernel assertion (DECISIONS I-1010)."
          echo "# TYPE repose_kernel_check gauge"
          echo "repose_kernel_check{check=\"large_hash_linear\"} $large_hash_linear"
          echo "repose_kernel_check{check=\"cmdline_recognised\"} $cmdline_recognised"
          echo "repose_kernel_check{check=\"large_hash_vmalloc_absent\"} $large_hash_vmalloc_absent"
          echo "repose_kernel_check{check=\"fault_around_off\"} $fault_around_off"
        } > "$tmp"
        mv -f "$tmp" "$out"
      }

      # Reds on disk before anything can fail, and again on the way out
      # whatever happens -- a SIGKILL excepted, which is why the first call
      # is here and not only in the trap.
      publish
      trap publish EXIT

      # The two journal reads latch for the life of the boot. nix/hosts/
      # hardening.nix caps the journal at 4G and these lines are printed in
      # the first second of a boot, so a long chatty boot can lose its own
      # head: without the latch a rotated journal turns a red into a green
      # (the Unknown line scrolled away) and a green into a red (the Dentry
      # line did), and both are wrong. First reading of this boot wins.
      boot=$(cat /proc/sys/kernel/random/boot_id)
      sboot=""
      sa=0
      sb=0
      if [ -r "$state" ]; then
        read -r sboot sa sb < "$state" || true
      fi
      if [ "$sboot" = "$boot" ]; then
        large_hash_linear=$sa
        cmdline_recognised=$sb
      else
        # `|| true` on every count: 0 matches is the healthy answer for
        # cmdline_recognised and `grep -c` exits 1 on it, which under
        # writeShellApplication's `set -e` would kill the script before it
        # ever reached the second check.
        klog=$(journalctl -k -b --no-pager 2>/dev/null || true)

        if [ "$(echo "$klog" | grep -c "Dentry cache hash table.*linear" || true)" != 0 ]; then
          large_hash_linear=1
        fi

        # `grep -v "Command line"` first, because the kernel echoes the
        # whole command line into the same log: on host-02 three of the four
        # oops-pattern matches were the command line quoting the parameter
        # and only the fourth was the kernel refusing it (I-988). A phrase
        # that can appear inside the thing being tested is not a test of it.
        if [ "$(echo "$klog" | grep -v "Command line" | grep -c "Unknown kernel command line parameters" || true)" = 0 ]; then
          cmdline_recognised=1
        fi

        printf '%s %s %s\n' "$boot" "$large_hash_linear" "$cmdline_recognised" > "$state.tmp"
        mv -f "$state.tmp" "$state"
      fi

      # Live state, read every run and never latched: /proc/vmallocinfo is
      # now, not a line from boot.
      if [ "$(grep -c alloc_large_system_hash /proc/vmallocinfo || true)" = 0 ]; then
        large_hash_vmalloc_absent=1
      fi

      # Also live, and the reason this check exists at all: the mitigation
      # for I-1040 lives in debugfs and is gone at every reboot unless
      # repose-fault-around.service put it back. A unit that failed, a
      # debugfs that did not mount, or a hand-written 65536 all read the
      # same here -- 0, and HostKernelAssertFailed pages. Compared against
      # the configured value rather than a literal 4096, so the knob and
      # its assertion cannot drift apart (I-1024's rule).
      if [ "$(cat /sys/kernel/debug/fault_around_bytes 2>/dev/null || echo unreadable)" = ${toString faultAround} ]; then
        fault_around_off=1
      fi
    '';
  };

  # CVE-2026-99999: the first stable kernel carrying the backport of
  # 6785011f8b16, "ipv4: validate checksum_start before completing checksum".
  #
  # On design 1's Mac appliance, now gone (I-1776), this floor met a
  # ceiling (DECISIONS I-1376,
  # docs/research/mac-mini-nested-kvm.md §7): under Apple's nested
  # virtualization a Cloud Hypervisor guest boots on 6.8.0-147 and on
  # 6.18.57 and hangs two seconds into boot on 7.0.0-43 (rcu_preempt timer
  # wakeup). 6.8 is below this assertion, so the one kernel known to do
  # both is the 6.18.57 the flake pins, and the bisect window for whoever
  # bumps next is 6.18.57 to 7.0.0-43, proven on Apple silicon with
  # ops/dev/macmini-l2-try.sh before it ships.
  patchedKernel = "6.18.57";
in
{
  # Not `pkgs.linuxPackages`: the flake pins the host kernel separately until
  # `nixpkgs` reaches patchedKernel (DECISIONS I-778).
  #
  # On aarch64 the pin carried a second constraint while design 1's Mac
  # appliance existed (it is gone, I-1776; DECISIONS I-1374,
  # docs/research/mac-mini-nested-kvm.md §7): the Mac mini appliance ran
  # its guests under nested KVM, and on the AWS M4 on 2026-11-19 every
  # guest hung two seconds into boot on 7.0.0-43 ("rcu_preempt kthread
  # timer wakeup didn't happen", Cloud Hypervisor and QEMU alike, one and
  # two vCPUs, idle=poll, nohz=off) while 6.18.57, this pin, and 6.8 ran
  # them. So the appliance ships 6.18.57 or a later 6.18 point release,
  # never 6.8 (below patchedKernel), and nobody moves the pin past 6.18
  # for aarch64 without `ops/dev/macmini-l2-try.sh` passing on Apple
  # silicon first. The bisect window for that person is 6.18.57 to
  # 7.0.0-43.
  boot.kernelPackages = config.repose.host.kernelPackages;

  # A host's kernel is the guest-to-host boundary, not a dependency like any
  # other. A guest hands the host kernel its own checksum metadata through
  # its tap's `vnet_hdr` (net.go's AddTap) and the host runs the IPv4 output
  # path on the packet (ip_forward below, the forward and masquerade rules in
  # nftables.nix), so before CVE-2026-99999 was fixed any tenant could write
  # past a validated IPv4 header in the host kernel. None of the containment
  # around the hypervisor applies to that path: it is kernel mode on the
  # host, above the unprivileged `hostd` the guest@ unit runs as. This is an
  # assertion rather than a comment because the fix is a version pin, and a
  # pin is removed by whoever is tidying up months later.
  assertions = [
    {
      assertion = lib.versionAtLeast config.boot.kernelPackages.kernel.version patchedKernel;
      message = ''
        Host kernel ${config.boot.kernelPackages.kernel.version} is older than
        ${patchedKernel} and so has no fix for CVE-2026-99999, a guest-to-host
        escape through the tap's checksum metadata (docs/security/cve-2026-99999.md).
        Repoint `repose.host.kernelPackages` at a patched kernel; do not relax
        this assertion to ship a host.
      '';
    }
  ];

  # KVM itself is not in this list. An x86_64 host is Intel or AMD
  # (DECISIONS I-1894), and the one configuration runs on both, so
  # repose-kvm.service below loads the module for the CPU it finds. Both
  # modules here would fail systemd-modules-load on every boot: the wrong
  # vendor's module answers "Operation not supported" and the unit exits 1
  # (measured on the AMD dev box, 2026-12-02). On aarch64 KVM is built into
  # the kernel (arm64's CONFIG_KVM is a bool), so /dev/kvm is there from
  # boot (DECISIONS I-1374).
  boot.kernelModules = [
    "vhost_vsock"
    "vhost_net"
    "tun"
    "nf_tables"
    # The conntrack sysctls below need the module before systemd-sysctl
    # runs; nft_connlimit is the per-guest `ct count` cap (DECISIONS I-453).
    "nf_conntrack"
    "nft_connlimit"
    "dm_thin_pool"
    "dm_snapshot"
    "overlay"
    "bridge"
    # hostd's per-guest egress policer on the tap's ingress (DECISIONS
    # I-217) and the HTB with fq_codel on its root shaping what the guest
    # receives (I-451).
    "sch_htb"
    "sch_fq_codel"
    "sch_ingress"
    "cls_flower"
    "act_police"
    "act_gact"
  ];

  boot.kernelParams = [
    "transparent_hugepage=madvise"
    # hashdist=0 keeps the kernel's large system hash tables -- the dentry
    # and inode caches above all -- in the linear map instead of vmalloc.
    #
    # alloc_large_system_hash() defaults hashdist to 1 on any NUMA machine,
    # which allocates those tables with vmalloc_huge() so they spread over
    # the nodes. On 2026-11-02 that killed host-02 (DECISIONS I-982). It is
    # a D64s_v7 with two NUMA nodes and 251 GB, so its dentry table was
    # "16777216 entries (order: 15, 134217728 bytes, vmalloc hugepage)";
    # host-01, a D16s_v7 with one node, got "8388608 entries (order: 14,
    # 67108864 bytes, linear)" and ran the same 6.18.52 and 6.18.57 for two
    # weeks with no kernel fault at all.
    #
    # A vmalloc mapping is per-page-table; the linear map is in every
    # process's page tables by construction. host-02 took three
    # `__d_lookup`/`__d_lookup_rcu` page faults in three unrelated
    # processes -- a virtiofsd vring worker, systemd-udevd, then systemd
    # itself, which panicked the box -- each one a *read of a not-present
    # page*, each reporting `P4D 0`, each from a different PGD and CR3,
    # all at the same intact table base. Nothing was corrupt: the table
    # was simply not mapped in the faulting process. The third fault read
    # four bytes below a 4 MB-aligned address, i.e. backwards across a
    # hugepage boundary.
    #
    # So this is not a tuning choice. It returns the fleet to the
    # allocation path that has never faulted, and it costs only NUMA
    # locality on a table we read far more than we place.
    "hashdist=0"
    # An oops is not survivable, so stop pretending it is (DECISIONS
    # I-984). The knob is the sysctl below, NOT a kernel parameter:
    # `panic_on_oops=1` on the command line is not a kernel parameter at
    # all, and the kernel says so and hands it to userspace as an
    # environment variable -- "Unknown kernel command line parameters
    # "panic_on_oops=1", will be passed to user space" in host-02's dmesg
    # on 2026-11-02, with `kernel.panic_on_oops` still 0 after the reboot
    # that was supposed to set it (DECISIONS I-988). `panic=30` below IS a
    # kernel parameter and did take.
    #
    # On 2026-11-02 host-02 took its first `__d_lookup_rcu` fault
    # at 13:51:07 and kept running for 3 h 48 m, serving tenant filesystem
    # traffic through virtiofsd with a dentry cache it could not read,
    # before a third fault hit systemd and the box hard-hung with no way
    # back but the Azure portal. Rebooting at the first oops would have
    # cost minutes: hostd marks every interrupted guest on its next start
    # and the api brings them back three per host per minute (I-645).
    # Staying up preserves nothing, because we capture no vmcore -- there
    # is no kdump here and `boot.crashDump` is unset -- so the serial log
    # is all a long tainted run buys, and it is written by the first oops
    # anyway.
    # 30 s, not 0: the oops reaches the serial console and fluent-bit
    # ships it to Loki before the box goes. The panic line itself never
    # ships -- fluent-bit dies with everything else -- which is why the
    # alert matches on oops and not on panic.
    "panic=30"
  ];

  boot.kernel.sysctl = {
    # Panic on an oops rather than running tainted (DECISIONS I-984, and
    # I-988 for why it is here and not in kernelParams). A sysctl also
    # takes effect on a switch, so this needs no reboot of its own, and
    # `sysctl kernel.panic_on_oops` says whether it is really on -- which
    # the command line could not.
    "kernel.panic_on_oops" = 1;
    "net.ipv4.ip_forward" = 1;
    "fs.inotify.max_user_instances" = 8192;
    # Cloud Hypervisor mmaps guest RAM; the host must not refuse it.
    "vm.overcommit_memory" = 1;
    # sshd and node_exporter bind the wg0 address before wg-quick brings
    # the interface up (network.nix renders both from host.json).
    "net.ipv4.ip_nonlocal_bind" = 1;
    # One conntrack table serves every guest (DECISIONS I-453): sized so
    # the most guests a host holds, each at its cap in nftables.nix
    # (guestEgress.maxConnections), still leave room for the host's own.
    # An idle established TCP entry lasts a day instead of five, as
    # kube-proxy sets it; SSH and agents' connections keep alive well
    # inside that.
    "net.netfilter.nf_conntrack_max" = 1048576;
    "net.netfilter.nf_conntrack_tcp_timeout_established" = 86400;
    # Bridged guest frames are filtered by the nftables `bridge` family
    # table, not by iptables hooks; keep the bridge from calling into them.
    "net.bridge.bridge-nf-call-iptables" = 0;
    "net.bridge.bridge-nf-call-ip6tables" = 0;
    "net.bridge.bridge-nf-call-arptables" = 0;
  };

  systemd.tmpfiles.rules = [
    # Both also created elsewhere (storage.nix for the textfile directory,
    # hostd.nix for /var/lib/repose), and repeated here on purpose: this
    # writer must not fail because a host was built without the thin pool
    # or without hostd.
    "d /var/lib/node_exporter 0755 root root -"
    "d ${textfileDir} 0755 root root -"
    "d /var/lib/repose 0755 root root -"
  ];

  # A debugfs file, so `boot.kernel.sysctl` cannot carry it and neither can
  # a kernel parameter: it has to be written after `sys-kernel-debug.mount`,
  # on every boot. It was applied by hand on host-02 at 2026-11-04 04:4xZ
  # and would have vanished at the next reboot with nothing to say so --
  # which is why `fault_around_off` below reads it back rather than this
  # unit being trusted to have run (DECISIONS I-1042).
  systemd.services.repose-fault-around = {
    description = "Switch fault-around off for the shmem hole-punch race (I-1040)";
    wantedBy = [ "multi-user.target" ];
    after = [ "sys-kernel-debug.mount" ];
    requires = [ "sys-kernel-debug.mount" ];
    # Before any guest can run, so no guest ever balloons on a host whose
    # window is still open.
    before = [ "hostd.service" ];
    # No `ConditionPathIsReadWrite` on the file, deliberately. A condition
    # would make a kernel without this knob *skip* the unit, and a skipped
    # unit reads exactly like one that ran -- which is the fault this whole
    # release has been about (I-1032). If a future kernel carries upstream's
    # fix and drops the file, every host failing this unit at boot is the
    # right way to find out that the mitigation no longer applies. `Before=`
    # is ordering only, so a failure here delays hostd by one failed exec
    # and does not stop it.
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
      # No `|| true` either: the unit says so itself rather than leaving
      # the metric to be the only witness.
      ExecStart = "${pkgs.runtimeShell} -c 'echo ${toString faultAround} > /sys/kernel/debug/fault_around_bytes'";
    };
  };

  # Nested virtualization in KVM on AMD, as kvm_intel has it on Intel by
  # default. kvm_amd also defaults to 1; it is written out so a host does
  # not depend on that default (DECISIONS I-1894). An option for a module
  # that is not loaded is never read, so the line is inert on Intel.
  boot.extraModprobeConfig = lib.mkIf pkgs.stdenv.hostPlatform.isx86_64 ''
    options kvm_amd nested=1
  '';

  # The KVM module for this CPU: kvm_intel when the CPU has `vmx`, kvm_amd
  # when it has `svm` (DECISIONS I-1894). Read from the CPU and not from a
  # per-host setting, so a host's configuration cannot disagree with its
  # Azure size, and a resize from one vendor to the other needs no switch.
  # A CPU with neither is a VM without nested virtualization (Trusted
  # Launch, or a size that does not nest): the unit fails and says so,
  # instead of hostd failing on every guest with no /dev/kvm.
  systemd.services.repose-kvm = lib.mkIf pkgs.stdenv.hostPlatform.isx86_64 {
    description = "Load the KVM module for this CPU (I-1894)";
    wantedBy = [ "multi-user.target" ];
    after = [ "systemd-modules-load.service" ];
    before = [ "hostd.service" ];
    path = [ pkgs.kmod pkgs.gnugrep ];
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
    };
    script = ''
      if grep -qw vmx /proc/cpuinfo; then
        modprobe kvm_intel
      elif grep -qw svm /proc/cpuinfo; then
        modprobe kvm_amd
      else
        echo "repose-kvm: the CPU has neither vmx nor svm, so there is no KVM here: check the VM size and its security type (docs/DESIGN.md §4)" >&2
        exit 1
      fi
      test -c /dev/kvm || { echo "repose-kvm: module loaded and /dev/kvm is missing" >&2; exit 1; }
    '';
  };

  systemd.services.repose-kernel-check = {
    description = "Read back this boot's kernel assertions for node_exporter";
    serviceConfig = {
      Type = "oneshot";
      ExecStart = "${kernelCheck}/bin/repose-kernel-check";
    };
  };

  systemd.timers.repose-kernel-check = {
    description = "Read back this boot's kernel assertions every minute";
    wantedBy = [ "timers.target" ];
    timerConfig = {
      # 1 min after boot, then every minute: HostKernelAssertFailed treats a
      # file older than an hour as a failure, so the write has to be far
      # more frequent than that for a stale file to mean the writer stopped
      # rather than that the timer is slow.
      OnBootSec = "1min";
      OnUnitActiveSec = "1min";
      Unit = "repose-kernel-check.service";
    };
  };

  # virtiofsd runs unprivileged in a user namespace (`--sandbox namespace`).
  # The workstream doc names the Debian-only `kernel.unprivileged_userns_clone`
  # sysctl; on the NixOS kernel the equivalent is this option.
  security.allowUserNamespaces = true;
}
