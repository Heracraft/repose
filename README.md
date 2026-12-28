# repose

**A sandbox per repo, with undo.**

Run coding agents with full permissions inside isolated Linux microVMs, on managed hosts at [repose.run](https://repose.run) or on your own Linux servers and Mac minis.

## Why repose

- **Run agents with full permissions.** Each project gets its own microVM (Cloud Hypervisor on Linux, Virtualization.framework on macOS). Give agents full access inside the machine and rewind the whole disk from a snapshot if an agent breaks it.
- **Short-lived, narrow grants to sensitive providers.** Agents ask for scoped access to AWS, Azure, Cloudflare, GitHub, Grafana, Coolify, and Google Cloud (for example, `s3:read:my-bucket/logs` or `dns:edit:example.com` for 1 hour), and you approve in one tap from Slack, Google Chat, ntfy, or the dashboard. For AWS, Azure, Cloudflare, GitHub, Grafana, and Coolify, repose proxies calls outside the VM so credentials stay off the machine; revoking a grant rejects new requests and deletes minted upstream tokens. For Google Cloud, repose places short-lived 1-hour tokens inside the VM.
- **Idle RAM freeze.** Unused machines pause after 15 minutes and freeze encrypted RAM to disk after an hour paused, freeing host memory until you reconnect or a trigger wakes them.
- **Bring your existing setup.** `repose run` syncs your repo, skills, MCP servers, agent settings, and tool logins into the sandbox. Every machine includes Claude Code, Codex CLI, opencode, Gemini CLI, Antigravity CLI, and pi.
- **Webhooks, scheduled runs, browser control, and notifications.** Wake an agent from a Grafana alert or GitHub webhook, run agents on a schedule, drive a browser from the dashboard or bridge your laptop's Chrome, and receive notifications when an agent needs input or finishes.
- **Run on your own hardware.** Connect bare-metal Linux servers or Apple silicon Macs and run as many sandboxes as your memory and disk hold. Owned hosts check for updates every 30 minutes while machines run, roll back if a release fails to reconnect within 5 minutes, and support update holds up to a week with `repose host hold` (security releases bypass holds).

## Quick start

Install the CLI:

```sh
curl -fsSL https://repose.run/install.sh | sh
```

Or download a signed release binary from [GitHub Releases](https://github.com/Heracraft/repose/releases) or build from source with `go build ./cmd/repose`.

Start a sandbox from any project checkout:

```sh
repose run
```

Full documentation lives at [repose.run/docs](https://repose.run/docs) and in [`apps/web/src/content/docs/`](apps/web/src/content/docs/).

## What is in this repository

- `cmd/repose`: CLI for creating, attaching to, syncing, and managing machines.
- `cmd/hostd`: host daemon managing Cloud Hypervisor (Linux) and Virtualization.framework (macOS) microVMs.
- `cmd/guestd`: guest daemon handling agent state, snapshots, secrets, and local connector relaying.
- `cmd/gateway`: SSH certificate gateway, WireGuard hub, and webhook/preview edge proxy.
- `cmd/api`, `cmd/connector-proxy`, `cmd/repose-admin`: control plane API, sealed-token connector proxy, and admin CLI.
- `apps/web`: SvelteKit dashboard and public documentation.
- `images/guest`, `nix/`: Ubuntu and NixOS guest and host image definitions.
- `ops/install-host-x86.sh`: bare-metal Linux host installer.

## Self-hosting

The full stack is open source under Apache 2.0. See [SELF-HOSTING.md](SELF-HOSTING.md) for the control-plane components and environment variables (untested, with no one-command packaging). To use managed hosts or connect your own Linux servers and Mac minis without operating a control plane, use [repose.run](https://repose.run) (the Own hardware plan is $10/month for any number of hosts, 14 days free with no card; hosted plans include your own hosts at no extra cost).

## Contributing and security

- See [CONTRIBUTING.md](CONTRIBUTING.md) for how to build, test, and open pull requests.
- See [SECURITY.md](SECURITY.md) for the trust model and private vulnerability reporting.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
