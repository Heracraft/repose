# Security

## Reporting a vulnerability

Do not open a public GitHub issue for a security vulnerability.

Report vulnerabilities through [GitHub Private Vulnerability Reporting](https://github.com/Heracraft/repose/security/advisories/new) on this repository, or email `security@repose.run`. Include steps to reproduce and the affected component. We acknowledge reports within 48 hours.

## Architecture boundaries

repose isolates each project in its own microVM:

- **VM boundary:** Cloud Hypervisor on KVM (Linux) or Virtualization.framework (macOS), with per-guest virtual disk, network interface, and vsock.
- **Network isolation:** Linux hosts isolate each guest on its own tap device with `nftables` rules; macOS hosts run a per-guest gVisor userspace netstack (`internal/hostd/unet`) with IP forwarding off. Both drop guest-to-guest, guest-to-host, IMDS, and private-range traffic.
- **Short-lived SSH certificates:** Both the gateway and guest `sshd` verify 24-hour Ed25519 user certificates scoped to project principals. Generated client config sets `ForwardAgent no`, and the gateway refuses SSH agent forwarding.
- **No tenant input in logs:** Platform logs carry ids, states, durations, and error codes, without prompts, terminal contents, secret values, or file paths inside a guest.

## Connector proxy and credential boundaries

- **Proxied connectors (credentials off-VM):** AWS, Azure, Cloudflare, GitHub, Grafana, and Coolify relay calls through `connector-proxy`, bound to the calling guest via host-attested vsock. Tokens stay outside the VM, and `connector-proxy` injects or signs requests on the way out.
- **Federated vs sealed parent credentials:** AWS (IAM roles with SigV4 signing and inline session policies) and Azure (User-Assigned Managed Identities with Entra token exchange and narrow ARM/data-plane policy enforcement) store no long-lived provider keys. GitHub uses repose's GitHub App to mint short-lived tokens narrowed to approved repositories and scopes. Cloudflare stores a sealed parent token with `Account API Tokens Edit` permission (account-owner strength), and Grafana stores a sealed Admin service-account parent token; `connector-proxy` uses each parent token to mint scoped per-grant child tokens. Coolify supports a single `full` scope covering everything its supplied API token allows (connect separate tokens as separate connectors to split read and deploy access).
- **Google Cloud (in-VM tokens):** Google Cloud uses workload identity federation with no stored Google secret and delivers short-lived 1-hour tokens inside the VM.
- **Revocation:** Revoking a grant rejects new requests at `connector-proxy` (within 5 seconds via seal revocation) and deletes minted upstream tokens for providers that mint per-grant tokens (Cloudflare, GitHub, and Grafana). Existing Google Cloud 1-hour tokens inside the VM remain valid until they expire.

## Memory-at-rest encryption (frozen machines and host restarts)

On idle freeze or clean host restart, `hostd` writes the VM's memory image (including `/run/repose/secrets` tmpfs contents) to local host disk, encrypted. Memory images stay on that host; `hostd` removes restart images after restore or after 6 hours, while idle freeze images stay until the machine thaws, stops, or is destroyed.

- **Managed cloud hosts (`APISealer`):** `dm-crypt` encrypts each image with a fresh 64-byte key. `hostd` caches the control plane's KMS RSA public key in `park-pub.json` and wraps an 80-byte host-bound envelope (`host_uuid || image_key`) with RSA-OAEP-SHA256 without a network call. On thaw or unpark, `hostd` sends the wrapped envelope to `api-grpc` (`UnwrapParkKey`) over mTLS; `api-grpc` verifies the host certificate and embedded `host_uuid` in constant time, writes an audit entry, returns the 64-byte key without storing it, and wipes the buffer.
- **Owned Macs (`Virtualization.framework`):** macOS `Virtualization.framework` encrypts save files (`vz.state`) with a macOS-managed key tied to the logged-in user; repose holds no wrapping key. A logged-in user session is required to preserve memory. On macOS releases that allow locked-screen saves and restores, `hostd` verifies support with a short bare-kernel trial VM and freezes behind a locked screen; on macOS releases that refuse locked access (such as macOS 15), resting saved machines restore to paused state on lock. A stolen disk yields ciphertext, while root on the logged-in Mac can read the save file.
- **Owned Linux hosts (`HostKey` via `systemd-creds`):** `dm-crypt` encrypts each image with a fresh 64-byte key wrapped under a local 256-bit AES-GCM key that stays on the host, so machines thaw without reaching the control plane. With a TPM 2.0 chip, `systemd-creds` seals that key with `--with-key=host+tpm2` (unbound to firmware PCRs so firmware updates do not break thaws; a stolen disk yields ciphertext, while root on the running host can unseal it). Without a TPM 2.0 chip, the key sits on the same disk via `--with-key=host`, so freezing stays off by default (idle machines pause in RAM) until you opt in with `repose host set <name> --freeze on`.

## Laptop logins and secrets

- **Copied from laptop to VM disk (included in snapshots):** On `repose run`, the CLI copies Codex CLI (`auth.json`), opencode (`auth.json`), and `gh` (`~/.config/gh/hosts.yml`, when the account uses laptop `gh` mode instead of the GitHub App connector or `none` mode) over SSH into the VM. repose does not receive or store these logins; toggle what travels on your laptop with `repose secrets choose`.
- **Not copied from laptop:** Claude Code credentials (`~/.claude/.credentials.json`, written inside the VM on a per-user host login share bind-mounted across your machines on that host, excluded from snapshots and unread by repose), Vercel CLI login (`auth.json`; run `vercel login` in the VM or set a team-scoped `VERCEL_TOKEN` secret), Gemini CLI OAuth credentials (`~/.gemini/oauth_creds.json`), and SSH private keys.
- **Named secrets (`repose secrets set`):** The API stores named secrets as AES-GCM ciphertext in Postgres under a per-account data key wrapped by cloud KMS, and `guestd` writes them to `/run/repose/secrets/` on tmpfs (mode `0400`, excluded from snapshots, present in encrypted memory images while frozen or during a clean host restart).
