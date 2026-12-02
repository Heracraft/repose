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

  # No park.writeRateMBs: it is measured on this host's own data disk once
  # it exists (RUNBOOK "Guest park" step 3), and until then park.nix's floor
  # applies. host-02's 400 is itself unmeasured and says nothing about this
  # disk (DECISIONS I-796).

  # Burst cores ON, as on host-02 (DECISIONS I-1326, I-1798).
  repose.host.burst.enable = true;

  # The connector forward ON, as on host-02 (DECISIONS I-1844).
  repose.host.connectorProxy = "10.200.3.4:8446";
}
