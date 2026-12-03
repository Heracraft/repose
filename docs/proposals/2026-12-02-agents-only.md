# Connectors for agents only

Status: deferred until after launch (the owner, 2026-12-03). The owner:
"anything inside the machine can request access and get it; we should think
of how we can make it agents only", then "great direction". The gate's
mechanism is measured (section 5); section 7 says why it waits.

## 1. What a user gets

- Connectors answer the processes an agent session started (Claude Code,
  Codex, opencode, Gemini CLI, pi, Antigravity) and everything those start.
- An SSH shell, a cron job, a service, or a process left from an earlier
  session gets one line: no connector access outside an agent.
- One switch per account, on by default once measured. Off is today.

## 2. What it stops, and what it does not

All processes on a machine run as `dev`, and an agent runs code it did not
write: a package's install script, a test, a build. That code is inside
the agent's session and gets what the agent gets; narrow and short grants
are the answer there (I-1910, I-1912, I-1914).

What it stops is everything the agent did not start: shells, timers,
services and leftovers, which today can ask for a grant (`repose-ask`) and
use any live one (the relay on 9228, a token file, AWS's credentials).

A process that may ptrace an agent can act through it. The base runs with
`kernel.yama.ptrace_scope=0` (measured on base 2026.12.02.2), where any
`dev` process may; the gate sets it to 1, where only an agent's ancestors
may, and `sudo` still reaches any process for a debugger.

## 3. How

1. **Agent sessions.** The agent wrapper (`/usr/local/bin/<agent>`, root's)
   asks guestd, over the hooks socket, to put its own pid into a transient
   system scope, `repose-agent-<id>.scope` in `repose-agents.slice`
   (systemd's `StartTransientUnit` with `PIDs`), then execs the agent. The
   dash nests the slice under the base's `repose.slice`:
   `/sys/fs/cgroup/repose.slice/repose-agents.slice`.
   guestd checks the caller with `SO_PEERCRED`: uid `dev`, the pid asked
   for, `/proc/<pid>/exe` a shell and its script a wrapper under
   `/usr/local/bin`. Root owns the slice, so a process can neither join it
   nor leave it; a child inherits it, `setsid` and `nohup` included.
2. **The connector port.** guestd loads one nftables table at start: TCP to
   127.0.0.1:9228 and [::1]:9228 passes for a socket whose cgroup is under
   `repose-agents.slice` and is reset for any
   other (`socket cgroupv2 level 2 "repose.slice/repose-agents.slice"`).
   The relay, direct connectors and every connector MCP server go through
   that port.
3. **Asks.** guestd's hooks socket answers `repose-ask --grant` only for a
   peer whose cgroup is under the slice.
4. **No credentials on disk.** The files under `/run/repose/connectors/`
   become root's; an agent fetches a credential through the port when it
   uses one: git's credential helper, a `gh` wrapper that sets `GH_TOKEN`
   for one call, AWS's `credential_process`, GCP's executable-sourced
   credential. Azure's SDKs read a token file and nothing else, so Azure
   keeps its file: the one gap.
5. **ptrace.** The gate sets `kernel.yama.ptrace_scope=1`.
6. **Old machines.** guestd reports `agents_only` in `Hello`; the switch
   applies only to machines that report it.

## 4. Costs

- Your own shell on a machine can't use a connector. That is the point.
- If enrolment fails, the agent starts without connector access and the
  wrapper says why; the switch turns the gate off.
- A new base, a guestd change and a small api and dashboard change (the
  switch). Two PRs: the gate (1, 2, 3, 5, 6), then credentials off disk
  (4).
- The slice must stay up: nftables resolves its path to a cgroup id when
  the table loads, so a slice made again has a new id and the rule stops
  matching. `repose-agents.slice` is a unit started at boot, before guestd
  loads the table.

## 5. Measured

`ops/dev/agents-only-probe.sh` on a throwaway machine, base 2026.12.02.2 on
host-03, as `dev` (2026-12-02): kernel 6.8.0-151-generic, nft 1.0.9. A
transient service held `repose-agentsprobe.slice`
(`/repose.slice/repose-agentsprobe.slice`, root 755), and one table
matched `socket cgroupv2 level 2 "repose.slice/repose-agentsprobe.slice"`.

| From | 127.0.0.1:9228 | [::1]:9228 |
|---|---|---|
| a plain `dev` shell, before the rule | answered | |
| a plain `dev` shell | refused | refused |
| a process in the slice | answered | answered |
| its grandchild | answered | |
| its `setsid nohup` child | answered | |
| a plain shell, after the table is removed | answered | |

In the slice the processes run as `dev`. A slice process cannot move
itself to `dev`'s own `app.slice`, and a plain process cannot join the
slice or a service in it: both are denied. `kernel.yama.ptrace_scope` is 0.

Two runs before this one failed to find the slice: a dash in a slice name
nests it, so the probe's first name sat under `repose.slice`.

## 6. Alternatives

- **Process ancestry at each connection** (guestd walks the peer's parents
  to an agent binary): no kernel help; a double-forked child loses it; the
  agent binaries live where `dev` can write.
- **A token in the agent's environment:** any `dev` process reads
  `/proc/<pid>/environ` of another `dev` process.
- **A second uid for agents:** every file an agent writes would need its
  ownership changed back; the machine stops being one user's.
- **cgroup BPF on connect:** the same gate as nftables with more code in
  guestd; nftables is in the base already.

## 7. Why it waits

Every machine gives `dev` passwordless sudo
(`images/guest/rootfs/etc/sudoers.d/repose`). A process that runs `sudo`
can delete the nftables table, move itself into the slice, or read the
files only root may read. So the gate stops the processes that don't run
`sudo`, and nothing that does: a seatbelt, not a boundary. Narrow scopes and
one-hour grants (I-1910, I-1912, I-1914) carry the protection meanwhile. A
boundary needs sudo narrowed first, which changes how agents install
packages and needs its own design.
