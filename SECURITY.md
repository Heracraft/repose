# Security

## Reporting a vulnerability

Do not open a public GitHub issue for a security vulnerability.

Report vulnerabilities through [GitHub Private Vulnerability Reporting](https://github.com/Heracraft/repose/security/advisories/new) on this repository, or email `security@repose.run`. Include steps to reproduce and the affected component. We will acknowledge reports within 48 hours.

## Architecture boundaries

repose isolates each project in its own microVM:

- **VM boundary:** Cloud Hypervisor on KVM (Linux) or Virtualization.framework (macOS), with per-guest virtual disk, network interface, and vsock.
- **Network isolation:** per-guest tap isolation and nftables rules drop guest-to-guest, guest-to-host, IMDS, and private-range traffic.
- **Short-lived SSH certificates:** 24-hour Ed25519 user certificates scoped to project principals and checked at both the gateway and guest `sshd`.
- **Sealed connector tokens:** relayed connectors (AWS, Cloudflare, Grafana, Coolify) keep credentials outside the VM in `connector-proxy`, bound to the guest via host-attested vsock. Revoking a grant cuts off access immediately.
- **No tenant input in logs:** platform logs carry ids, states, durations, and error codes, never prompts, terminal contents, secret values, or file paths inside a guest.
