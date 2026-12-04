# Connectors

A user connects a provider account (Coolify, Grafana, AWS; later GitHub,
Cloudflare, Azure, GCP) once for their repose account. Every agent on a
project's machine sees it as an MCP server of the same name, and a call
through it works while that machine has a grant. The machine never holds a
relayed connector's token; an AWS connector stores no secret anywhere. The
design is `docs/proposals/2026-11-30-connectors.md`; the decisions are
I-1834 to I-1864 (even). User-facing documentation is
`apps/web/src/content/docs/connectors.md`, the `Connectors` sections of
`cli.md` and `secrets.md`, and the MCP section of `agents.md`.

This doc holds the guest and laptop half (slice C). The api, dashboard and
proxy halves are slices A and B of the proposal, §16.

## 1. What the user sees

- **On the laptop:** `repose connectors` (`list`, `add`, `rm`, `rename`,
  `grant`, `revoke`, `grants`). `add` asks for a token or reads it from a
  pipe; never from argv. `repose mcp list` shows each connector as from
  `repose` with its grant state (§3).
- **On the machine:** one MCP server per connector the project may use, in
  all six agents, always present. `repose-ask --grant NAME "why"` asks the
  owner; `http://127.0.0.1:9228/NAME/` reaches a relayed or direct
  connector from a script; AWS sets `AWS_ENDPOINT_URL`, placeholder
  `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, `AWS_REGION`,
  `AWS_CONFIG_FILE` (region and path-style S3 addressing, no credentials)
  and `AWS_SDK_LOAD_CONFIG` (I-1936).
- **In the machine guide:** the "Connectors" section, every line marked
  `needs: repose-mcp` or `needs: repose-ask`.

## 2. Behaviour that must hold

1. `WriteConnectors` is the whole set. A connector absent from it loses
   its directory. One bad entry (name, transport, grant, state, sealed
   over 8 KiB, file over 16 KiB, env name, a direct connector without an
   https origin and a one-`%s` format) rejects the batch and writes nothing. The fake guestd refuses
   the same batches.
2. Modes: `mcp.json` 0644 root; `<name>/sealed` 0400 root; `<name>/token`
   and other files 0400 dev; `<name>/env.json` 0400 dev; `<name>/direct.json` 0644 root.
3. Env: a connector's env joins the file `BASH_ENV` loads; a named secret
   of the same name wins; a push that changes only a file (a token
   refresh) leaves `REPOSE_ENV_GEN` as it was, so no shell re-reads.
4. 9228: discovery paths 404 first, grant or not; no live grant answers
   locally with no network call; a relayed request reaches hostd with
   `Repose-Sealed` and without the caller's `Authorization`; a direct one
   carries the token file's value and never passes a 401 or
   `WWW-Authenticate`.
5. The shim answers `initialize` and `tools/list` from its cache with no
   grant, and a call answers `no_grant` with the command to ask. A grant
   that arrives lets the next call through with no restart. A local
   server starts when its grant is usable and announces its tools with
   `notifications/tools/list_changed` when they differ. A credential
   error from the server reads as the §8.3 text.
6. Collisions: the user's entry of the same name wins and status says
   `yours wins: ...`; a laptop http server of a connector's upstream URL is
   adopted under its own name.
7. `repose-ask --grant`: exit 8 for a connector not in the pushed set;
   `409 grant_not_relayed` until a hostd with `connectors` pings; one open
   grant question per connector.

## 3. States on a row

`no grant`, `grant pending`, `grant ends HH:MM UTC`, `broken: replace it
at https://repose.run/connectors`, `not on this host`,
`yours wins: laptop` (or the checkout's `.mcp.json`, or an agent's own
config), and on an adopted laptop row `through connector NAME`.

## 4. Deferred

- The git helper's configuration in the system git config and the
  repository list are slice D (GitHub); `repose-mcp git-credential` is
  here and answers nothing until a connector carries `repositories`.
- A listener on the Mac substrate for guest-initiated vsock (proposal
  §4.5): relayed connectors show `not on this host` there.
- Agents that keep a running session see a new connector after a restart
  (owner ruling 2026-11-30).
