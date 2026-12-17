# AWS Nitro (ENA + NVMe) boot and hardening settings for edge-aws
# (DECISIONS I-2593, H3). Keeps UEFI systemd-boot and eth0 naming from
# nix/edge/default.nix while dropping Azure Hyper-V drivers and mana_ib.
{ pkgs, ... }:
let
  ioTimeoutS = 240;
  consoleHash = "/var/lib/repose/root-console.hash";
in
{
  boot.initrd.availableKernelModules = [ "ena" "nvme" ];
  boot.initrd.kernelModules = [ "ena" "nvme" ];
  boot.kernelParams = [
    "console=ttyS0,115200n8"
    "nvme_core.io_timeout=${toString ioTimeoutS}"
  ];
  networking.usePredictableInterfaceNames = false;

  # Match NVMe io_timeout on live disks without triggering LVM udev rules.
  services.udev.extraRules = ''
    ACTION=="add|change", SUBSYSTEM=="block", KERNEL=="nvme*n*", ENV{DEVTYPE}=="disk", ATTR{queue/io_timeout}="${toString (ioTimeoutS * 1000)}"
  '';
  systemd.services.repose-nvme-timeout = {
    description = "NVMe io_timeout ${toString ioTimeoutS} s on the running disks";
    wantedBy = [ "multi-user.target" ];
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
    };
    script = ''
      for f in /sys/block/nvme*n*/queue/io_timeout; do
        [ -e "$f" ] || continue
        echo ${toString (ioTimeoutS * 1000)} > "$f"
        echo "$f $(cat "$f")"
      done
    '';
  };

  environment.systemPackages = [ pkgs.ethtool ];
  boot.loader.timeout = 10;

  # Serial console rescue login (locked when file is absent, DECISIONS I-654).
  users.users.root.hashedPasswordFile = consoleHash;
}
