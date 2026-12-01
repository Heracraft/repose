# host-02: the second production host, a Standard_D64s_v7 with a 2048 GB
# data disk, installed beside host-01 rather than resizing host-01 in
# place: a resize stops every guest on that host, and host-01 carries live
# tenant machines including the conductor's own. host-01 is retired
# afterwards by moving its projects here (docs/ops/LAUNCH.md section 3).
# It registers with the api the way host-01 did (DECISIONS I-92).
#
# Everything it shares with the fleet is `prod.nix`; what is left here is
# the one value that is this host's own, and it is not measured yet.
{ ... }:
{
  imports = [ ./prod.nix ];

  # INHERITED AND UNMEASURED: 400 is host-01's figure (DECISIONS I-796),
  # and host-02's data disk is four times the size at a different
  # provisioned throughput, so nothing about host-01's disk predicts this
  # one. Measure it on host-02's own pool device (the PV of vg-guests, the
  # data disk) by the method host-01.nix records -- a scratch thin volume
  # written with `dd oflag=direct`, 2 GiB and 8 GiB single-stream to rule
  # out a burst, four at once, and a read back -- and put the single-stream
  # figure, rounded down, here (RUNBOOK "Guest park" step 3).
  #
  # Too high is a loss, not a slow park: the deadline is a hard cap,
  # snapshots are admitted against the memory this rate says fits inside
  # it, so a rate the disk cannot hold has the park start more than it
  # can finish, and the guest memory still unwritten when the deadline
  # passes is gone on the restart.
  repose.host.park.writeRateMBs = 400;

  # Burst cores ON (DECISIONS I-1326, the owner's word of 2026-11-18 after
  # the staging measurement of docs/research/burst-staging-2026-11-11.md).
  # A guest here boots at its class ceiling and runs uncapped; a busy host
  # is shared by the guests' class weights (I-1798). Placement, seats and
  # weights still count the base, so this sells nothing new.
  repose.host.burst.enable = true;

  # The connector forward ON (DECISIONS I-1844, connectors proposal §17
  # item 5): hostd forwards each guest's relayed connector requests
  # (Coolify, Grafana) to the connector proxy on the control VM's VNet
  # address, whose certificate names it.
  repose.host.connectorProxy = "10.200.3.4:8446";
}
