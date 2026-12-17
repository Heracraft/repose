# Azure Hyper-V / v7 NVMe boot and hardening settings for the Azure edge
# (factored out of nix/edge/default.nix, DECISIONS I-2593). Imported only by
# nixosConfigurations.edge so Azure edge-01 evaluates identically.
{ ... }:
{
  imports = [ ../hosts/vm-hardening.nix ];

  boot.initrd.kernelModules = [ "hv_vmbus" "hv_netvsc" "hv_utils" "hv_storvsc" "pci-hyperv" "nvme" ];
  boot.initrd.availableKernelModules = [ "nvme" "pci-hyperv" ];
  boot.kernelParams = [ "console=ttyS0" "earlyprintk=ttyS0" "rootdelay=300" ];
}
