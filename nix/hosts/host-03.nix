# host-03: the first AMD production host, a Standard_D32as_v7 (DECISIONS
# I-1894). It replaces host-02, an Intel D32s_v7, whose guests stall for
# 70-140 ms when other guests on it are busy; the same load on this size
# does not stall them (docs/reports/2026-12-02-guest-speed.md). host-02's
# projects move here and host-02 is retired (docs/ops/RUNBOOK.md, "Adding
# an AMD host and moving host-02's guests"). Nothing in this file is about
# the CPU: repose-kvm.service loads the right KVM module on either vendor.
#
# Everything it shares with the fleet is `prod.nix`; what is left is what
# host-02 sets for itself, so its tenants see the same machine after the
# move.
{ ... }:
{
  imports = [ ./prod.nix ];

  # Measured on this host's pool disk on 2026-12-02 by RUNBOOK "Guest park"
  # step 3, with six tenant guests running: a scratch thin volume written
  # with dd oflag=direct in one stream, 373 MB/s for 2 GiB and 370 MB/s for
  # 8 GiB, so it is sustained and not a burst; 409 MB/s reading back. The
  # single-stream figure rounded down (DECISIONS I-796).
  repose.host.park.writeRateMBs = 350;

  # Burst cores ON, as on host-02 (DECISIONS I-1326, I-1798).
  repose.host.burst.enable = true;

  # The connector forward ON, as on host-02 (DECISIONS I-1844).
  repose.host.connectorProxy = "10.200.3.4:8446";
}
