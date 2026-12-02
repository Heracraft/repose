# Guest conventions

The guarantees every guest makes, so the CLI, hooks and guestd can rely on them.
Produced by `nix/guest/base/` (workstream 02); every path, name and variable
here exists in that module under exactly this name.

## The checkout

Every reader of the checkout's location applies one rule (DECISIONS
I-368): the CLI's `checkoutVar`, guestd's `findCheckout`, and the guest
command `repose-checkout` (prints the absolute path), which the tmux
session unit and `repose-guest-profile` use.

1. `/home/dev/.repose/checkout` names a directory of `/home/dev` that
   exists (and, for guestd, resolves inside the home): that directory.
2. Else `/home/dev/<slug>` exists: that directory (a machine set up
   before I-368).
3. Else there is no checkout, and the session, agents, `repose exec`,
   `repose ssh` and relative `repose cp` paths work in `/home/dev`.

Only the CLI's sync makes a checkout, in its probe: when the rule finds
none, it makes `/home/dev/<name>`, where `<name>` is the laptop
checkout's folder made safe as a project name is (`job search` is
`job-search`), or the slug when that is empty or `/home/dev/<name>` is a
non-empty directory or not a directory; it writes the name to
`/home/dev/.repose/checkout` and `git init`s it. guestd never makes one:
`SetupProject` git-inits and points `origin` at the remote only in a
checkout the rule finds. The sync that made the checkout replaces the
session's `shell` window (`tmux respawn-pane -k -c <checkout>`) when it
is an idle shell in `/home/dev`, and every attach passes `-c <checkout>`
to the session it makes, so new windows open there. On a herdr machine the sync runs
`repose-herdr-workspace` instead (see "herdr"), only when the command
exists and `repose-herdr-server` is active, activating or reloading, and
herdr's tabs open in the workspace's directory. The same step, and every
`repose run -p PROMPT` in the checkout, then closes each workspace labelled
`home` (or with the checkout's directory name, the label before I-597)
that is one tab with one pane whose shell runs nothing in the
foreground (`herdr pane process-info`: the foreground process group is
the shell's pid), once the `checkout` workspace exists: the server made
`home` at the first boot, before the sync made the checkout, and it
would stay in the sidebar beside the checkout's (I-596). A workspace
that runs anything is left as it is.

### Other checkouts

A machine can hold other checkouts beside the checkout (DECISIONS
I-480): folders `repose run --on` added, each a directory of
`/home/dev` listed by name, one per line, in
`/home/dev/.repose/checkouts`. The checkout itself is never listed, and
"the checkout" everywhere else in this document (guestd, the tmux
session's default directory, `repose-checkout`, the login profile) still
means the one the rule above finds. Only the CLI makes another checkout:
it picks the laptop folder's safe name, else `<name>-2`, `<name>-3`, ...,
skipping the checkout, its `-worktree-N` directories, names already
listed and non-empty directories, makes the directory and appends the
name. The CLI's scripts for such a folder use `/home/dev/<name>` instead
of the rule, and exit 2 when `<name>` is neither listed nor a directory
(I-618). `repose rm PROJECT:<name>` deletes the directory and its
`<name>-worktree-N` worktrees and drops the name from the list, unless a
process has its working directory in one of them. Agent windows there are `<name>/<agent>` and
`<name>/<agent>-N` (a `.` in the name becomes `-`), and a shell window
the attach opens is `<name>`. guestd reads only the list of names, to
prefix a herdr agent's key with its checkout (see "herdr", I-504).

## Filesystem

| Path | What |
|---|---|
| `/home/dev/<checkout>` | the project checkout, found by the rule in "The checkout" below; the tmux session's default directory. Made by the CLI's first sync, named after the laptop folder (DECISIONS I-368). On a machine set up before I-368 it is `/home/dev/<slug>`, which guestd's `SetupProject` made at every start; on such a volume restored under another slug (a restore `--as-new`) with no `/home/dev/.repose/checkout`, `SetupProject` makes `/home/dev/<slug>` a relative symlink to the checkout of the slug `project.json` named before (DECISIONS I-255) |
| `/home/dev/.repose/checkout` | one line, the checkout's directory name under `/home/dev` (`[A-Za-z0-9._-]`, no leading dot, no `/`), written by the CLI's first sync (I-368); absent on a machine with no checkout and on one set up before I-368 |
| `/home/dev/<checkout>-worktree-<N>` | a git worktree of the checkout on branch `worktree-<N>`, made by `repose run --worktree` (DECISIONS I-253, I-342); see "tmux". Worktrees made before I-342 are `/home/dev/<slug>-<window>` on `repose/<window>` and stay as they are |
| `/home/dev/.repose/remote-control` | one line, `on` or `off`: `config.toml`'s `remote_control` for this project, written by the carry (DECISIONS I-1136). Absent is off (I-1134). `repose-remote-control` and `repose-agent-setup claude` read it |
| `/home/dev/.local/state/repose/remote-control-startup` | present while `remoteControlAtStartup: true` in `~/.claude/settings.json` is one `repose-agent-setup claude` wrote, so that turning the switch off removes that one and never a value the user set (I-1132) |
| `/home/dev/.local/state/repose/remote-dialog-seen` | present while `remoteDialogSeen: true` in `~/.claude.json` is one `repose-remote-control` wrote, so that turning Remote Control off removes that one and never the one Claude Code wrote when the user typed `y` (I-1868) |
| `/home/dev/.repose/mcp/` | the MCP registry, `laptop.json`, `forward/NAME.json`, `agents/<agent>.json`, `rendered.json` (DECISIONS I-555); see "MCP registry" |
| `/home/dev/.repose/project.json` | `{project_id, slug, name, remote_url, user_handle, class, tz, multiplexer}` written by guestd at SetupProject. `multiplexer` (`tmux` or `herdr`, DECISIONS I-502) is added by the api from migration 0017 on; an absent key, or any value other than `herdr`, means tmux to guestd, both session units and the CLI, which is how a file from an older api is read. `agent_relay` (DECISIONS I-1786): `false` turns the agent relay off, read at each tool call; absent is on; guestd also rewrites this one key when a `SetTriggers` carries `agent_relay`, keeping the rest of the file |
| `/home/dev/.config/herdr/config.toml` | herdr's config, seeded by the base when absent (see "herdr"); the user's from then on |
| `/home/dev/.config/herdr/herdr.sock` | herdr's API socket, dev's, made by `herdr server`; guestd connects to it (see "herdr") |
| `/etc/repose/env` | `TZ=` and `REPOSE_PROJECT=` lines written by guestd at SetupProject, sourced by every shell; the CLI replaces the `TZ=` line (through `sudo`, root 0644, by rename) on `run` and `attach` when the laptop's zone differs (I-198) |
| `/etc/repose/base-version` | the platform base version string (same as `nixos-version`'s label) |
| `/etc/repose/claude-settings.json` | the platform hooks (`Notification`, `Stop`, `UserPromptSubmit`, `SessionStart`, `SessionEnd` → `repose-hook`; the last two since I-1676) the Claude wrapper merges into `~/.claude/settings.json`, and the default `permissions.defaultMode: "bypassPermissions"` with `skipDangerousModePermissionPrompt: true` it adds where the user's file has no `defaultMode` (I-250), and `tui: "fullscreen"` it adds where the user's file has no `tui` (I-425), and, on the Ubuntu base, `crossSessionInbound: "accept"` it adds where the user's file has no `crossSessionInbound` (I-1766), so a message `repose say` posts to a Claude Code session's inbox is delivered rather than held. `remoteControlAtStartup: true` is not in this file: `repose-agent-setup claude` adds it to `~/.claude/settings.json` by the same rule, and only while `~/.repose/remote-control` holds `on` (I-1132) |
| `/etc/repose/agent-setup-due.sh` | on the Ubuntu base, each agent's setup inputs and `_repose_setup_due`, sourced by the agent wrappers and `repose-agent-setup`; the record is `$XDG_RUNTIME_DIR/repose-agent-setup/<agent>/` (DECISIONS I-1892, "Agent wrappers") |
| `/etc/repose/mcp.json` | the platform MCP servers (`playwright --cdp-endpoint http://127.0.0.1:9224`, `chrome-devtools --browserUrl http://127.0.0.1:9224`, DECISIONS I-246; on the Ubuntu base also `repose-agents`, `repose-mcp relay`, the agent relay's tools, I-1786) the Claude wrapper merges into `~/.claude.json` `mcpServers`, and `repose_retired`: the entries earlier bases registered (both `--headless`), which the merge replaces when a user's entry is exactly one of them; the source for Claude Code and Codex (through `repose-mcp sync`, or `repose-agent-setup` on a base without it) and for the VM tests. The other agents get the same servers in their own system layer, rows below (DECISIONS I-553) |
| `/etc/opencode/opencode.json` | `instructions` naming the guide, and no MCP servers: opencode 2 reads this file above the user's, so the platform servers go in `~/.config/opencode/opencode.json` through `repose-mcp sync`, where the user's `disabled: true` on an entry turns it off (I-553, I-1050; a base before I-1050 wrote `mcp.NAME` here, which opencode 2 ignores) |
| `/etc/gemini-cli/system-defaults.json` | Gemini CLI's system defaults: `mcpServers` with the platform servers (`command` and `args` only), `context.fileName: ["AGENTS.md", "GEMINI.md"]` on the Ubuntu base (I-1758; a user's own `context.fileName` wins) and `security.folderTrust.enabled: false`, since Gemini disables every MCP server in a folder it was not told to trust (I-553). A copied file, root 0644, in a root 0755 directory: Gemini skips a system file whose resolved directory is not root-owned or is group-writable, which a store symlink is |
| `/etc/repose/antigravity-plugin/` | on the Ubuntu base, Antigravity CLI's plugin `repose` (DECISIONS I-1760): `plugin.json`, `rules/AGENTS.md` a link to `/etc/repose/AGENTS.md` (an always-on rule), `mcp_config.json` with the platform servers (`command` and `args`; agy names them `repose_<server>`), and `hooks.json` with `PreInvocation` and `Stop` running `repose-hook --agent agy` (I-1762). `repose-agent-setup antigravity`, run by `repose-agent-hooks` at login, links `~/.gemini/config/plugins/repose` to it whether or not agy is installed; a link there is repointed only when it is dangling or points into `/etc/repose` or `/nix/store`, and anything else at the path is left alone (I-1762). `~/.gemini/config/AGENTS.md` is the user's and never written |
| `/etc/repose/pi-extension.js` | pi's machine guide extension (I-243), which also calls `pi.registerMcpServer` for each server in `/etc/repose/mcp.json` and, once present, `~/.repose/mcp/agents/pi.json`, each call guarded on its own (I-554) |
| `/etc/repose/AGENTS.md` | the Ubuntu base's machine guide, every agent's instructions naming it or a link to it (DECISIONS I-1758; "What differs from the NixOS guest" below) |
| `/etc/repose/agent-guide.md` | on a NixOS guest, the machine guide agents read, rendered from `nix/guest/base/agent-guide.md` (DECISIONS I-243); on the Ubuntu base a link to `AGENTS.md`, kept for one release (I-1758). On a NixOS guest the same text is `/etc/claude-code/CLAUDE.md` (Claude Code's managed memory), `developer_instructions` in `/etc/codex/config.toml` (whose top-level keys before it are `approval_policy = "never"`, `sandbox_mode = "danger-full-access"` and `check_for_update_on_startup = false`, I-546; a key in `~/.codex/config.toml` wins), the file named by `instructions` in `/etc/opencode/opencode.json`, and `GEMINI.md` in `/etc/repose/gemini-extension/`; `/etc/repose/pi-extension.js` reads it at each pi run |
| `/etc/repose/agents.json` | `{<agent>: {binary, version, hook}}` for every shipped agent, for `repose status --verbose` |
| `/etc/profile.d/repose.sh` | sources `/etc/repose/env`, then the named secrets through `/etc/repose/bash-env.sh` (or `/run/repose/secrets.env` when no `secrets.refresh` exists yet), exports `DISPLAY=:99` while the X display `:99` is up (the agents' browser or the desktop viewer runs), prepends the user bin dirs to `PATH` |
| `/etc/ssh/principals/dev` | the accepted certificate principals (the project id), written by guestd `SetPrincipals` |
| `/etc/ssh/ssh_host_ed25519_key`, `ssh_host_ed25519_key-cert.pub`, `user_ca.pub` | symlinks to the reserved secrets below (DECISIONS I-35) |
| `/run/repose/` | tmpfs (part of `/run`), 0755 root |
| `/run/repose/ssh_host_ed25519_key`, `/run/repose/ssh_host_ed25519_key-cert.pub`, `/run/repose/user_ca.pub` | the reserved secrets, root 0600 / 0644, written by guestd `WriteSecrets`; a throwaway key is generated at first sshd start when none was delivered yet |
| `/run/repose/secrets/<NAME>` | named secret values, tmpfs, 0400 dev, directory 0700 dev |
| `/run/repose/connectors/` | the connectors' set guestd's `WriteConnectors` writes (DECISIONS I-1860), tmpfs, directory 0755 root: `mcp.json` (0644 root, `internal/connectors.GuestFile`: `version`, `mcpServers` of the shim per connector, and `connectors` NAME → `{id, kind, transport, upstream_mcp, grant, grant_expires, scope, state, cache}`); per connector `<name>/sealed` (the sealed child, 0400 root; only guestd reads it), `<name>/<file>` (a minted child or a federation token, `token`, 0400 dev), `<name>/env.json` (the delivery's env, 0400 dev, which the shim gives a local server; a direct kind's may hold a token minted for the grant) and, for a direct connector, `<name>/direct.json` (origin, header and format, 0644 root, read back after a guestd restart). A connector of a kind with no MCP server, or one the api marks `mcp_off`, has no `mcpServers` entry and reaches no agent. `gitconfig` (0644 root) holds a credential helper per GitHub connector, `repose-mcp git-credential NAME` then `gh auth git-credential`, for the host its `git-host` file names (else github.com); the base's system git config includes it and git skips it when absent, and while it exists guestd takes the empty `helper =` and gh's own line that `gh auth setup-git` writes out of dev's `~/.gitconfig` at each push (NixOS does the same at login, I-526), since that reset would drop the connector's helper. In App mode (DECISIONS I-1872) the GitHub delivery that carries a `gh-user` file (the GitHub login; of several, the lowest name) also gets `<name>/hosts.yml` (0400 dev, gh's multi-account shape for `github.com` with that login and the `token` file's value, rewritten at each push), and dev's `~/.config/gh/hosts.yml` becomes a symlink to it, replacing a regular file there; guestd adds `version: "1"` to `~/.config/gh/config.yml` (writing it when missing) so gh does not try to migrate the read-only file. A login that is not a GitHub username gives gh nothing. With no `gh-user` in the set, or at a guestd start when the link dangles, guestd removes the link only while it points into this directory. A delivery's own file may not be named `hosts.yml`. A connector of a kind with no MCP server still gets a `repose-mcp status` row, `no MCP server; <grant state>`. A connector absent from the set loses its directory; the set is lost at every stop |
| `/run/repose/connectors-env.json` | the connectors' env rows, root 0600: JSON `[{name, value}]`, which the secrets refresh merges into `secrets.env` and `secrets.refresh`, a named secret of the same name winning (I-1860) |
| `/run/repose/secrets.env` | first line `export REPOSE_ENV_GEN=<16 hex>` (changes when the set of exported secrets does, and only then), then one `export NAME='...'` line per current secret; 0400 dev (DECISIONS I-475) |
| `/run/repose/secrets.refresh` | first line `# repose-env-gen <16 hex>`, then one POSIX sh line per name guestd exports or exported before: `case ${NAME+s$NAME} in ''\|s'earlier1'\|...) export NAME='current' ;; esac` for a current secret, `case ${NAME+s$NAME} in s'earlier1'\|...) unset NAME ;; esac` for a removed one, and last `export REPOSE_ENV_GEN=<gen>`; 0400 dev; holds up to 16 earlier values per name, a removed name's included, until the guest restarts (I-475, I-476) |
| `/run/repose/secrets.state` | JSON `{"gen", "current": {NAME: base64}, "earlier": {NAME: [base64, ...]}}`: the current generation and values, and per name the values exported before, distinct, oldest first, at most 16; root 0600; guestd reads it back after a restart (I-475) |
| `/etc/repose/bash-env.sh` | `BASH_ENV` of every bash, and sourced by `/etc/profile.d/repose.sh`: sources `/run/repose/secrets.refresh` when its first line names another generation than the process's `REPOSE_ENV_GEN`; POSIX sh, silent, runs no other program, keeps `$?`, `$_`, the positional parameters and the shell options, leaves the unexported `__repose_bash_env_u`, a no-op when the file is missing or unreadable (I-475); in a `bash -c` string (`BASH_EXECUTION_STRING` set) it also defines `command_not_found_handle` (`repose-command-not-found`, exit 127) unless one is defined, which runs a program only when a command is missing (I-219, I-516) |
| `/run/repose/hooks.sock` | hook ingest, HTTP over unix, 0660 root:dev, created by guestd |
| `/run/repose/relay-ids.json` | the agent relay's last 1000 msg_ids and their answers, by sender, `{version: 2, ids: [{key, id, to, state?, code?, message?}]}` (`key` the sender's session and the id), root 0600, never a message's text (DECISIONS I-1786) |
| `/run/repose/agent-id.key` | 32 random bytes, root 0600: the key of the opaque `agent_id` guestd sends for an agent process (DECISIONS I-1676); never leaves the guest |
| `/run/repose/agents.json` | the agent registry (DECISIONS I-1676): `[{id, agent, session_id?, inbox?, kind, at, in_window?}]`, the agents outside any terminal, keyed `pid:starttime`, and the sessions under a window's own claude (`in_window`, I-1772); root 0600, written by guestd on every change and read back at its start (`vsock-guestd.md`, "The agent registry") |
| `/run/repose/agent-sessions` | each tmux agent window's conversation id (DECISIONS I-1772): `name\037id` lines; root 0644, written by guestd when it changes, read by `repose-tmux-save` ("tmux") |
| `/run/repose/guestd.sock` | dev-only stand-in for vsock (absent in real guests) |
| `/run/repose/project-set-up` | written by guestd once `SetupProject` has started the session unit; the mark, in a boot record, that the project was set up (DECISIONS I-706) |
| `/run/repose/paths-registered` | written by guestd after the first `RegisterPaths`; `repose-paths.service` waits for it (up to 180 s) and `home-manager-dev.service` runs after that (DECISIONS I-67) |
| `/var/lib/repose/paths-loaded` | sha256 of the last registration `nix-store --load-db` took, on the volume; a `RegisterPaths` with the same bytes and `/nix/var/nix/db/db.sqlite` present only writes the stamp above (DECISIONS I-225) |
| `/var/lib/repose/trigger-set.json` | the project's trigger set as the api last sent it, root 0600, on the volume. guestd reads it at start: the set is the api's state and the receiver answers 404 without it, so a guestd that restarted turned every delivery into "the route was removed" about a route that is still there (DECISIONS I-1248) |
| `/run/repose/desktop/vnc-password` | the viewer's VNC password, generated once per boot the first time the display starts, 0600 dev (DECISIONS I-33, I-292); `vnc-passwd` beside it is TigerVNC's obfuscated form Xvnc reads |
| `/run/repose/desktop/web` | the viewer's web root, rebuilt at every viewer start: links to the shipped page (`index.html`, `viewer.js`, `viewer.css`, `healthz`, noVNC's `core/` and `vendor/`) and `project.json` (`{name, idle_minutes}`) for the page's bar (I-292) |
| `/run/repose/desktop/last-client` | mtime of the last observed desktop client; the idle stop reads it. Owned by dev whoever writes it: every writer runs `repose-desktop-stamp` as root (DECISIONS I-727) |
| `/run/repose/desktop/last-cdp` | mtime of the last DevTools **command** to the agents' browser (I-246): stamped when `bytes_received` on the browser's CDP sockets moves, and by `repose-browser-proxy.service` when it starts, which is how a request that opens and closes between two checks is seen (I-930, I-948, I-1122). The idle stop reads it. Owned by dev, written as `last-client` is (I-727) |
| `/run/repose/desktop/last-agent-working` | mtime of the last guestd refresh that saw an agent (in a window or, since I-1676, outside one) in any state but `idle` or `needs_input`; the idle stop reads its age to pick the browser's threshold, 10 minutes or 30 (I-1122). Written by guestd as root and left dev's, as `repose-desktop-stamp` does for the others (I-727). Absent means no agent has worked since the boot, which is the short threshold; nothing else creates it |
| `/run/repose/mcp/` | tmpfiles `d 0700 dev dev`: one socket per forwarded MCP server, `NAME.sock` (0600 dev), bound by `repose-mcp hold` while a laptop forwards NAME and removed when the hold ends, and `NAME.alive` (0600 dev), touched at each keepalive from the laptop; a missing socket, or a keepalive file more than 30 s old, is how `status` says `laptop not connected` (DECISIONS I-557). A CLI that sends no keepalive leaves no `NAME.alive`, and the socket alone decides |
| `/home/dev/.local/share/repose/browser` | the agents' browser's Chromium profile (I-246). Before each start, `repose-browser-unlock` removes its `SingletonLock`, `SingletonSocket` and `SingletonCookie` unless the process the lock names runs with this profile (I-727) |
| `/nix/.ro-store` | read-only virtio-fs mount of the host store (tag `ro-store`) |
| `/nix/.rw-store` | the guest's writable store overlay (upper dir `store/`, work dir `work/`), on the thin volume |
| `/nix/store` | overlay of the two: what `nix profile install` in the guest writes lands in `/nix/.rw-store` |
| `/home/dev/.local/state/nix/profiles/profile` | dev's nix profile; `repose-pin-profile` copies its closure into the overlay whenever it changes |
| `/nix/var/nix/gcroots/repose-link-targets/` | one symlink per store path a binary built in the guest links against (the gcc wrapper's glibc and gcc-lib, and the libraries on `PKG_CONFIG_PATH`: eleven), written by `repose-pin-profile` at every boot and switch, for every base the guest has run. Nothing is copied into the overlay for them since base 2026.10.14 (DECISIONS I-718, amends I-533); the roots keep the guest's own collection off the libraries and are the record of which paths an older binary may name, which `repose-store-repair --link-targets` reads. Copies an earlier base made stay in the upper dir |
| `repose-store-repair` | `repose-store-repair PROGRAM \| /nix/store/PATH ... \| --link-targets`, in the system path: fetches again, as root, the store paths a program's ELF interpreter and RUNPATH name and the machine no longer really has (an existing but empty path asks for a `repose stop` and `repose start` instead). `repose-store-repair.timer` runs `--link-targets` once a boot, `OnBootSec=4min`, and the unit tolerates its own failure (DECISIONS I-719) |
| `/nix/var/nix/gcroots/repose-view/` | guestd: one root per store path the lower layer (`/nix/.ro-store`) serves and the guest's database lists, named by its basename; updated at every `RegisterPaths` and at guestd's start (DECISIONS I-588) |
| stage 1 | removes every whiteout (0:0 character device) at the top of the overlay's upper store dir before stage 2 and prints `repose: store overlay: N whiteouts removed, M of them over shared store paths` on the console and in the kernel log (DECISIONS I-587) |
| `repose-store-gc.timer` | weekly: deletes dev's profile generations older than 14 days, then the dead store paths that exist in the overlay's upper dir alone (DECISIONS I-529) |
| `fstrim.timer` | daily (NixOS's default is weekly): discards the root filesystem's free blocks, so a deleted file's blocks leave the host's thin volume, whose allocated blocks are what the plan's disk counts (DECISIONS I-585) |
| `repose-tmux-save.timer` | every minute from 60 s after boot: `repose-tmux-save --periodic` as dev writes `~/.repose/agent-windows.live` on a tmux project (DECISIONS I-646; see "tmux") |
| `/home/dev/.repose/agent-windows`, `agent-windows.live`, `stopped`, `agent-windows.lock` | the stop's record of the agent windows, the minute record, the boot id of the last stop begun, and the lock the scripts share (I-636, I-646; see "tmux") |
| `repose-remote-control` | in the system path, run as dev by the claude wrapper, by `repose-tmux-session` at the end of its start and by the carry: reconciles the project's `remote-control` tmux window, in which `claude remote-control --spawn worktree --name <slug> --no-chrome` runs in a restart loop (5 s after a run that lasted a minute, 60 s after a shorter one). It opens the window when `~/.repose/remote-control` holds `on`, `~/.claude/settings.json` has neither `disableRemoteControl: true` nor `remoteControlAtStartup: false`, `~/.claude/.credentials.json` is not empty (its size only, never its contents), none of `CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` is a named secret, the project is a tmux one and no window of that name exists; before it opens one it sets `remoteDialogSeen: true` (the answer to Claude Code's `Enable Remote Control?`, which the user's choice gives) and the checkout's `hasTrustDialogAccepted` in `~/.claude.json` under Claude Code's lock, and when the switch or Claude Code's own keys say off it removes a `remoteDialogSeen` it set (I-1868); otherwise it closes the window again, and only one it opened itself (the window option `@repose-remote-control` is `1`). `--spawn same-dir` where the checkout is no git repository, which Claude Code's worktree mode refuses. Silent and 0 on every path (DECISIONS I-1132, I-1134, I-1136, I-1868) |
| `repose-trim-on-stop.service` | active from boot; its stop runs `fstrim /` at shutdown (at most 20 s), so a stopped project is counted at what it holds (DECISIONS I-585) |
| `/var/log/repose/console.log` | not used; console goes to the serial device and hostd captures it |

## tmux

- Server socket is the default for user `dev`.
- Session name = project slug, created by the user unit
  `repose-tmux-session.service` with window `shell` in the checkout
  (`repose-checkout`; `/home/dev` when there is none, I-368). Running it
  again is a no-op. guestd starts it at SetupProject when `project.json`
  names tmux (DECISIONS I-503; see "Session units"). Until I-503 a path
  unit also started it once `project.json` existed; a base with I-503 has
  no path unit, and a guestd from before I-503 still starts this unit by
  name, which is right for every project on such a base.
- When the tmux server exits on a running machine (`exit` in the last
  window, `tmux kill-server`), the unit starts it again after 5 s
  (`RestartSec=5s`, DECISIONS I-551), which the path unit used to do at
  once. The wait lets the CLI's check after an attach on a temporary
  machine (I-352) find the session gone. `Restart=on-success` with
  `RestartForceExitStatus=SIGKILL SIGSEGV SIGABRT SIGBUS` also brings
  back a server that crashed or was OOM-killed (I-560). A start the
  `ExecCondition` skipped, a `systemctl stop` and a failed start are not
  restarted. `repose-tmux-session`, run by the unit, exits 3 (a failed
  start) when the slug's session belongs to a tmux server outside the
  unit's cgroup (one started over ssh during the 5 s), so the unit does
  not start again every 5 s with nothing to supervise; run by hand it
  skips that check.
- guestd sets the window option `@repose-state` on an agent window to
  the state it last announced (`working`, `idle`, `needs_input`,
  `running`, `unknown`) each time that changes (DECISIONS I-606, I-694). `repose ps` reads
  it as STATE, and `/etc/tmux.conf`'s window formats put `?` after the
  name of a window at `needs_input`. When the agent exits and its shell
  keeps the window, guestd unsets the option (I-631). A window with no
  value is a base before I-606 or a window with no agent; the CLI then
  takes the api's sample when it is under two minutes old. A window whose
  `pane_current_command` is a shell has no state, whatever the option
  says.
- A stop records the agent windows and the next start opens them again
  (DECISIONS I-636); a timer records them every minute, which a start
  after the machine ended without a stop opens (I-646). When hostd asks
  for the shutdown, guestd writes `~/.repose/stopped` (this boot's id,
  synced with its folder), then runs `repose-tmux-save` as dev (5 s at
  most) before `systemctl poweroff`. It writes `~/.repose/agent-windows`,
  one line per window whose name is an agent's (`claude`, `claude-2`,
  `<checkout>/codex`): name, agent, the pane's folder and the agent's
  conversation id, separated by `\037`, after a first line `#project
  <project id>` (from project.json; a restore from before I-646 skips it,
  having no folder), and removes `agent-windows.live`. No such window, or
  a tmux that does not answer (its agents ended with it), removes both
  files; only a save cut short leaves `agent-windows.live`. A window
  whose pane holds a shell and has no `@repose-state` is one whose agent
  has exited: its row carries a fifth field, `exited`, and the next start
  opens the window as the shell it held (DECISIONS I-757, which amends
  I-636: until then such a row was left out and the window was lost). A
  restore from before I-757 reads the first four fields of that row and
  resumes the agent in the window instead. The conversation id is
  guestd's record (I-1772): `/run/repose/agent-sessions` (root, 0644),
  one `name\037id` line per tmux agent window, from the `session_id` its
  hooks carry, kept with the agent process that sent it and listed only
  while the window runs that process, so a new agent in a window of the
  same name resumes nothing (Codex: kept with the window alone, since its
  hooks run in its app-server). A window with no line there falls back to
  the pane option `@repose-session` for one release. `repose-hook` still
  sets `@repose-session` on its `$TMUX_PANE` to the agent's conversation
  id from every hook payload (Claude Code's `session_id`, Codex's
  `thread-id`), which `repose sync --session` reads.
- `repose-tmux-save.timer` (system, `OnBootSec=60`, `OnUnitActiveSec=60`)
  runs `repose-tmux-save --periodic` as dev at nice 10 and idle I/O,
  skipped by `repose-multiplexer-is tmux`. It writes
  `~/.repose/agent-windows.live`: a first line `#boot <boot id> <project
  id>`, then the same rows with a fifth field, the window's
  `@repose-state` (or `exited`). It writes only when the content changed,
  by temp file, sync, rename and a sync of `~/.repose`, and first removes
  the temp files of a run that was killed; a tmux that does not answer
  changes nothing; no agent window writes the header alone. It never
  replaces a record of another boot while the session is under two
  minutes old (the restore consumes that record); after that it does,
  since a session that old was not created by the unit. The save, the
  minute save and the restore hold `flock ~/.repose/agent-windows.lock`.
- When `repose-tmux-session` creates the session, it reopens the windows
  of one record, unless the record names another project id than
  project.json (a `snapshots restore --as` copy), which it
  removes and reopens nothing: `agent-windows` if present (and removes
  `agent-windows.live`); otherwise `agent-windows.live` when its boot is
  not this one, whether or not `stopped` names that boot (a stop whose
  save failed, or a machine that ended without a stop). A minute record
  of this boot reopens nothing: tmux exited and the unit started it
  again (I-551). The record is renamed before it is read, and the unit's
  journal says which record it used. Each window opens under its name in
  its folder with the agent's resume form (`claude --resume ID` or
  `claude --continue`, `codex resume ID` or `codex resume --last`,
  `opencode --continue`, `pi --continue`, `gemini --resume latest`,
  `agy --conversation ID` or `agy --continue`, I-1762), as
  its own process group so tmux names the agent as the pane's command.
  The window closes when the agent exits, except after an agent that
  exits non-zero within 15 s (it could not resume): the window then keeps
  a login shell under the line `<agent> could not continue its
  conversation (exit N).` (exit 130 and 143, a Ctrl-C or a TERM, are not
  a refusal). A Ctrl-Z in such a window stops the agent's job and the
  wrapper puts it back in the foreground at once, so the window and the
  agent stay. A folder that is gone is skipped, and of two windows with
  no id in one folder for one agent only the first opens. A row marked
  `exited` starts no agent: that window opens under its name in its
  folder with a login shell under the line `<agent> was no longer running
  when this window was last saved.` (I-757), and is outside that dedupe, so a
  live window for the agent in the folder still opens. The windows
  reopened are written at once as this boot's `agent-windows.live` (fifth
  field empty, or `exited`, so a crash reopens it as a shell), with the
  same temp file, sync and rename, before the record read is removed: a
  second crash before the timer's first run reopens them again. A tmux
  server that exits later in the boot starts with `shell` alone.
- Agent windows are named after the agent: `claude`, `opencode`, `codex`,
  `gemini`, `agy` (Ubuntu base, I-1762), `pi`. Further instances get the lowest free `claude-N`, N >= 2,
  with no upper limit (DECISIONS I-253); anything reading window names
  accepts any number of digits (guestd's `sample.AgentOf` always did).
  A window with any other name counts as an agent window while an agent's
  program is its foreground process (`sample.AgentByCommand`, I-421:
  `claude` typed in the `shell` window), except gemini, whose process is
  `node`; hooks from it carry that window's name. The `remote-control`
  window (`repose-remote-control`, I-1132) is one of those: its
  foreground process is `claude`, so it counts as a claude window, and
  every session Remote Control spawns reports under it, since they
  inherit the server's `TMUX_PANE`.
- `repose run --worktree -p "prompt"` (I-253, I-342) first runs `git -C
  /home/dev/<checkout> worktree add -b worktree-<N>
  /home/dev/<checkout>-worktree-<N> <HEAD>`, copies the checkout's
  gitignored `.env` and `.env.*` files into it (I-343), and opens the
  agent's window there (`-c /home/dev/<checkout>-worktree-<N>`). N is the
  lowest number, from 1, whose `/home/dev/<checkout>-worktree-<N>` path
  and `worktree-<N>` branch are both
  free, so a worktree is never reused. The window is named as any other
  (`<agent>` or `<agent>-N`), apart from the worktree's number. The branch
  has no `repose/` prefix: the laptop's `git fetch repose` files it as
  `repose/worktree-<N>`. Worktrees live beside the checkout, never in
  it, so the sync's status, stash, fingerprint and tar never see them;
  nothing removes them but the user (`git worktree remove`).
- `repose attach` = `tmux new-session -t =<slug> -s <slug>~<pid> -c
  <checkout>`, a session grouped with the project's that ends when its
  terminal detaches (`destroy-unattached on`), with a
  `session-window-changed` hook that selects the same window in `<slug>`,
  so the next attach opens the window last used (DECISIONS I-1067).
  Before I-1067 it was `tmux attach -t <slug> -c <checkout>`, and two
  attached terminals shared one current window. Whatever counts or
  messages the attached terminals reads every client whose session is
  `<slug>` or whose `session_group` is. `repose run
  "prompt"` = `tmux new-window -t <slug> -n <agent> -c <checkout> -d
  '<agent> <the prompt's argument form>'`, the agent's own initial-prompt
  argument, which its startup takes (DECISIONS I-780), so nothing is typed
  into the pane. An agent with no such form keeps the old shape: the bare
  `'<agent>'`, then `tmux send-keys -t <slug>:<agent> '<prompt>' Enter`
  once the pane has been idle 1 s.
- Claude Code's folder trust (DECISIONS I-486): in the same SSH command,
  before `tmux new-window` starts `claude` in a folder (the checkout, a
  worktree, another checkout), the CLI sets
  `projects["<folder, symlinks resolved>"].hasTrustDialogAccepted` to
  `true` in `~/.claude.json` when it is not already `true`, keeping every
  other key, writing atomically with mode 0600 while it holds Claude
  Code's lock `~/.claude.json.lock` (taken over after 10 s, given up after
  5 s of waiting, as `repose-mcp sync` does, I-555), and leaving a file
  that is not valid JSON alone. It needs `jq` on the guest's PATH and is best
  effort; the window starts either way. A pane that settles on Claude
  Code's trust dialog anyway gets no prompt: `run` says so and attaches
  (with `--no-attach`, exits 1). Nothing else writes that key. The same
  write fills `enabledMcpjsonServers` and `disabledMcpjsonServers` for
  that folder from the laptop's answers for the repository, where the
  guest's entry has none (DECISIONS I-556), and Claude Code's "New MCP
  server found in this project" dialog stops the prompt the way the trust
  dialog does. Of the laptop's `~/.claude.json` only its MCP servers
  travel, through `~/.repose/mcp/laptop.json` (carry table below).
- Codex's folder trust (I-544), the same way before `codex` starts in a
  tmux window or a herdr tab:
  `${CODEX_HOME:-~/.codex}/config.toml` gets `[projects."<folder, symlinks
  resolved>"]` with `trust_level = "trusted"` appended when it has no
  table for that folder in either quoting (a folder path with characters
  outside `[A-Za-z0-9._/-]` is skipped, and a config.toml that is a
  symlink is left alone). A pane that settles on Codex's trust dialog
  gets no prompt, and the message names the agent. For `gemini`, `run`
  waits for a pane whose `pane_current_command` is `node`.
- Both guests run tmux 3.7c: nixpkgs' on the nix guest, a pinned build on
  the erofs guest (DECISIONS I-1792). An attach to a guest whose tmux is
  before 3.5 attaches to the project's session itself (I-1794).
- `/etc/tmux.conf`: `set -g set-clipboard on`, `set -g mouse off` (DECISIONS I-364;
  `~/.tmux.conf` may turn it on), `set -g
  history-limit 50000`, `set -g default-terminal tmux-256color`, `set -as
  terminal-features
  ",xterm-ghostty:RGB,xterm-kitty:RGB,alacritty:RGB,wezterm:RGB,foot*:RGB,*-direct:RGB"`
  (no `*:Tc`: 24-bit colour goes to those TERMs and to a client whose
  `COLORTERM` is `truecolor` or `24bit`; the CLI's attach unsets the
  guest's `COLORTERM` when the laptop's says neither, I-515), `set -g
  set-titles on`, `set -g set-titles-string "#h:
  #{?session_grouped,#{session_group},#S}"` and `set -g status-left
  "[#{?session_grouped,#{session_group},#S}] "` (the project's session,
  not the attach's grouped one), `setw -g aggressive-resize on` (each
  attach is a session grouped with the project's, and a window is sized
  for the terminals showing it, I-1067), `set -s escape-time 10`, `set -g
  focus-events on`, `set -g update-environment "DISPLAY SSH_AUTH_SOCK
  SSH_CONNECTION LANG COLORTERM"` (no `TZ`: an attach from a terminal
  without one would clear the session's zone), and since DECISIONS I-264
  `set -g extended-keys on`, `set -g extended-keys-format csi-u`, `set -as
  terminal-features ",*:extkeys"`, `set -as terminal-features
  ",*:hyperlinks"`, `set -g allow-passthrough on` (tmux 3.7: tmux asks
  every client terminal for modifyOtherKeys, `\E[>4;2m`, and a program
  in a pane that asks for extended keys gets Shift+Enter as `\E[13;2u`;
  OSC 8 links reach the client; `DCS tmux;` passthrough from a visible
  pane). Input typed into a pane (`send-keys`, guestd's prompt delivery)
  is unaffected: text and an unmodified Enter (`\r`) are the same bytes
  in every mode.
- Terminfo: the base has entries for every `TERM` I-264 names
  (`xterm-256color`, `xterm-ghostty`, `xterm-kitty`, `alacritty`,
  `wezterm`, `foot`) under `/run/current-system/sw/share/terminfo`
  (I-512).
- Shell: a login bash sources `~/.bashrc` last in `/etc/bashrc` when
  there is no `~/.bash_profile` or `~/.bash_login` and `~/.profile` does
  not mention bashrc (I-513). Not the base's doing, and not suppressed by
  a login file: nixpkgs' bash has `-DSSH_SOURCE_BASHRC`, so the
  non-interactive `bash -c` sshd runs a command in reads `~/.bashrc`
  itself and exports what it sets to the shells it starts (I-725). `ls`
  is GNU ls; `ll`, `la`, `lt` run eza;
  `histappend`, `HISTSIZE=100000`, `HISTFILESIZE=200000`,
  `HISTCONTROL=ignoredups` when unset; fzf key bindings and completion;
  `vi` and `vim` are neovim (I-514). A fragment's `home.shellAliases` are
  bash, zsh and fish aliases at priority 90 (I-519).
- `TZ` in tmux: the global environment's `TZ` is the project's zone, set
  by `repose-tmux-session` from `/etc/repose/env` when it creates the
  session, and set again (global and every session) by the CLI on each
  `run` and `attach` from a laptop in another zone (I-198), so every new
  window and agent starts in the laptop's zone. Shells already running
  keep theirs. The CLI's attach also sends `TZ` on the SSH session
  (`SendEnv`), for bases older than this rule whose `update-environment`
  still lists it.

## Session units (DECISIONS I-503)

| Unit (dev's user manager) | Multiplexer | Started by |
|---|---|---|
| `repose-tmux-session.service` | `tmux` | guestd's `SetupProject`, after it writes `project.json` |
| `repose-herdr-server.service` | `herdr` | the same |

- guestd starts exactly one: the unit for `project.json`'s `multiplexer`,
  normalized (absent or unknown is tmux; `internal/multiplexer.Unit`).
  `start` of an active unit is a no-op, so a repeated `SetupProject` is
  too.
- Both units carry `ExecCondition=repose-multiplexer-is <tmux|herdr>`.
  The script exits 0 when `jq -r '.multiplexer // "tmux"'` on
  `~/.repose/project.json` (any value other than `herdr` read as `tmux`)
  equals its argument and the other unit is not active, and exits 1
  otherwise (2 for an argument other than `tmux` or `herdr`); systemd
  treats an exit from 1 to 254 as a skipped start, which `systemctl
  start` reports as success. With no `project.json` it exits 1 for
  both.
- Neither unit is wanted by `default.target` and no path unit exists:
  nothing starts a session before `SetupProject` writes this boot's file.
  Once started, each unit brings its server back 5 s after it exits
  (I-551, I-560; see "tmux" and the herdr Server bullet).
- Neither starts its server through a login shell (I-563). Each reads
  the login PATH from `repose-login-path`, which runs `bash -lc` as dev
  with an empty environment (`HOME`, `USER`, `LOGNAME` only), stdin from
  `/dev/null` and a 10 s limit, and prints the PATH it printed after a
  `__repose_login_path=` marker line; it prints nothing when no marker
  came back (a profile that runs `exec zsh`), and the unit keeps its own
  PATH. tmux sets that PATH with `set-environment -g`; herdr's server
  starts with it. `nix flake check`'s `guest-session-environment` covers
  both.
- A fragment or machine.nix may not define a `systemd.user.services`
  unit whose name starts with `repose-`; one in
  `~/.config/systemd/user` would replace the base's (I-563).
- Both have `restartIfChanged = false` (I-496); `nix flake check`'s
  `guest-session-survives-switch` asserts `X-RestartIfChanged=false` on
  each.
- A change of `multiplexer` reaches the guest at its next start (I-502).
  Until then the running unit stays, and the condition keeps the other
  from starting.

## herdr (DECISIONS I-501, I-504..I-509, I-551)

Every guest has herdr from the base, whatever its multiplexer; only a
project whose `project.json` names herdr runs its server.

- **Package.** `herdr` from `nix/overlay/agents/herdr.nix`, upstream's
  static-pie release pinned in `nix/overlay/agents/versions.json`
  (`herdr.version`, `herdr.x86_64-linux.url` and `.hash`, and the same
  under `aarch64-linux`; the agents' shape, DECISIONS I-1374) and moved by
  `scripts/bump-agents.sh`.
  The derivation's install check runs `herdr status client --json` and
  fails unless `endpoint_protocol_generation == 1` and `protocol >= 22`.
  It is in `environment.systemPackages`, so
  `/run/current-system/sw/bin/herdr` resolves (a laptop herdr's remote
  discovery looks there). `/etc/repose/agents.json` gains no entry:
  herdr is not an agent.
- **Server.** `repose-herdr-server.service`: `Type=simple`, `ExecStart`
  is `repose-herdr-start` (I-563), which sets PATH to
  `repose-login-path`'s answer (see "Session units"), unsets
  `__NIXOS_SET_ENVIRONMENT_DONE`, `__ETC_PROFILE_DONE`,
  `__HM_SESS_VARS_SOURCED` and every name in
  `/etc/repose/session-vars.names`, and execs `herdr server` from that
  PATH (the base's when none is found), `EnvironmentFile=-/etc/repose/env`,
  `KillMode=control-group`, `TasksMax=infinity`, no `CPUWeight` (I-505).
  On start herdr restores `~/.config/herdr/session.json` and resumes
  agents whose integration recorded a session, with no client attached.
  herdr's panes run in this unit's cgroup, so (I-560):
  `OOMPolicy=continue` (an OOM kill in a pane leaves the server and the
  other panes); `ExitType=cgroup` (a live handoff, `herdr update
  --handoff`, starts the new server as a child of the old one and the
  old one exits 0; the unit stays up and every pane keeps running);
  `ExecStartPost=repose-herdr-watch &`, which kills what is left of the
  cgroup once no process named herdr whose parent is dev's systemd runs
  in it (a crash, `herdr server stop`), checking every 5 s; and
  `Restart=always`, `RestartSec=5s`, `StartLimitBurst=5` in
  `StartLimitIntervalSec=60`, so a stopped or crashed server is back 5 s
  later with its workspaces, and one that cannot start stays failed
  after five tries until the next start.
- **Workspace.** `ExecStartPost=-repose-herdr-workspace` (a failure
  never stops the server). The command, as dev: when `herdr workspace
  list` (herdr prints its JSON answer) has no workspace labelled
  `checkout` (`home` when the machine has no checkout; I-597), it renames
  the workspace labelled with the checkout's directory name (`basename
  "$(repose-checkout)"`, the label before I-597) to `checkout` with
  `herdr workspace rename`, or when there is none runs `herdr workspace
  create --cwd "$(repose-checkout)" --label <that label> --no-focus`. It exits 0 at
  once when `repose-herdr-server.service` is neither active nor
  activating, waits at most 10 s of wall time for herdr to answer (each
  `workspace list` capped at 2 s; exit 0 when it never does), gives the
  create at most 5 s, exits 1 only when the create fails, and is safe to
  run again (I-551). The CLI runs it after the first sync in place of the tmux
  `respawn-pane` (see "The checkout"); on a base without it the CLI skips
  the step. Another checkout's workspace (I-480) is labelled with that
  checkout's name and is made by the CLI when it first opens a tab there.
  Old shape, one release: a base before I-597 labels the checkout's
  workspace with the directory's name; the CLI renames it to `checkout`
  when it finds one and no `checkout` (the sync step and every prompt),
  and counts it as the checkout's until then.
- **Seeded config.** When `~/.config/herdr/config.toml` is absent (no
  file and no link), the server unit's `ExecStartPre` writes `[terminal]`
  `shell_mode = "login"` and `[update]` `version_check = false`, owned by
  dev with mode 0644 (herdr edits the file itself after onboarding). A
  file that exists is never changed; one a machine.nix or fragment
  manages is a read-only link that replaces the seed, and carries
  `shell_mode = "login"` itself or gets non-login panes. After every
  home-manager activation `repose-herdr-reload` (`home-manager-dev`'s
  `ExecStartPost`, I-563) runs as dev: when `~/.config/herdr/herdr.sock`
  exists it runs the seed, and when the file's SHA-256 differs from the
  one in `~/.local/state/repose/herdr-conf.sha256` it runs `herdr server
  reload-config`; it always records the digest and never fails.
  `herdr update` in a guest installs to `~/.local/bin`, and a herdr in
  `home.packages` lands in `/etc/profiles/per-user/dev/bin`; both come
  before the base's on PATH and the server runs that one. The docs say
  the base's release is the supported one. The running server keeps the old binary
  until it restarts; `herdr update --handoff` moves it to the new one and
  keeps every pane (see Server).
- **Socket use by guestd** (I-504). guestd, as root, connects to
  `/home/dev/.config/herdr/herdr.sock` once per 5 s refresh, and only
  after `stat` finds a socket there. herdr answers one request per
  connection: guestd writes one line and reads one line, capped at
  1 MiB, then closes. It reads the peer's `SO_PEERCRED` before writing
  and closes without writing when the uid is not 1000. Requests, each a
  JSON object on one line:
  `{"id":"g<n>","method":"ping","params":{}}` after a failed or first
  dial (answer `result.type == "pong"` with `version` and `protocol`;
  below 22 the source counts as down), and
  `{"id":"g<n>","method":"agent.list","params":{}}` (answer
  `result.type == "agent_list"`, `result.agents[]`). guestd's decoder
  holds only `pane_id`, `workspace_id`, `name`, `agent`, `agent_status`
  (`idle|working|blocked|done|unknown`), `state_change_seq` and
  `completion_seq` (absent unless the current idle state finished a
  turn; I-561); every other field is dropped unread. A herdr before 0.9.2,
  which has no `completion_seq`, reports no finished turns, and states still come
  through. guestd never sends `session.snapshot`,
  `pane.process_info`, `pane.read` or anything that changes herdr's
  state. Workspace labels come from `workspace.list`, decoded to `id`
  and `label` only, at most once a minute and on a `workspace_id` the
  last `workspace.list` was not asked about; a failed one, or one that
  lacks an agent's workspace, waits the minute. A `completion_seq` above
  the previous read's for that pane is a finished turn. Both sequences
  count from 0 in each herdr server process, so the first read after a
  failed one records them and marks no turn finished, and a lower
  `state_change_seq` is a restart (I-561).
- **Agent keys.** The key guestd reports as an agent's window (`AgentProc`,
  `AgentEvent` and `Question` `tmux_window`, the api's `window`) is the
  herdr agent `name` when set (the CLI names agents `claude`,
  `claude-2`, as tmux windows), else `<agent> <pane_id>`; prefixed
  `<checkout>/` when the agent's workspace label is a name listed in
  `~/.repose/checkouts` (I-480). When a tmux window and a herdr agent
  give the same key in one refresh, the herdr one is `<key> (herdr)`; a
  refresh that cannot read tmux keeps the window names of the last one
  that could. Two herdr agents with one key: the first is reported, and
  a hook from the other's pane is unresolved. A key that passes between
  a tmux window and a herdr agent drops its recorded hook; a herdr
  agent whose key changes keeps its hook (I-561).
  At most 64 bytes, cut on a rune boundary. Only agents whose `agent` is
  one of the six are reported.
- **Agent wrappers** export `HERDR_AGENT=<binary>` beside
  `REPOSE_HOOK_AGENT` (see "Agent wrappers"), so herdr detects the agent
  whatever its argv0. `repose-agent-setup <agent>` runs `herdr
  integration install <agent>` with the base's herdr for claude, codex,
  opencode and pi when `HERDR_ENV=1` and `herdr integration status` has
  no `<agent>: current` line (not installed, outdated or needing
  repair); best effort, silent, at most 10 s a step, never blocking the
  agent. A hook the laptop carried is replaced when it is older than the
  base's herdr expects or needs repair; a newer one is kept, since herdr
  reports any version at or above its own as `current` (I-560).
- **Hooks** (I-506). Inside a herdr pane `repose-hook`, `repose-notify`
  and `repose-ask` send `window: "herdr:<$HERDR_PANE_ID>"` when
  `REPOSE_AGENT_WINDOW` is empty, `$TMUX_PANE` is unset and
  `HERDR_ENV=1`. guestd resolves it to the agent key above; an
  unresolved one is relayed under the agent's name and changes no state.
- **Environment** (I-508, I-563). herdr has no `set-environment`.
  `WriteSecrets` pushes into tmux only when `/tmp/tmux-1000/default`
  exists. The server's environment has no NixOS or home-manager profile
  guard and no session variable, so each pane's shell, login or not,
  runs `/etc/set-environment` and `/etc/profile.d/repose.sh` and gets the
  current session variables, secrets, TZ and PATH, and each bash command
  gets secrets from `BASH_ENV`. A variable a switch dropped is in no new
  pane. The CLI's TZ push writes `/etc/repose/env` only.
- **Messages.** The CLI's and the session helper's one-line messages use
  `herdr notification show repose --body "<text>"` where tmux uses
  `display-message`; with no client attached nobody sees them (I-313).
  herdr shows one only when the server's config sets `[ui.toast]
  delivery = "herdr"`; with its default, `off`, the answer is `{"shown":
  false, "reason": "disabled"}` and nothing appears (I-542). The seeded
  `config.toml` sets it (I-564); a file that was there before the seed
  keeps its own setting.
- **Memory and CPU** (I-505): see "Memory pressure" and "CPU weights".

Old shape, one release: a guest on a base before I-501 has no herdr and
no `repose-herdr-server.service`; the api refuses herdr for it
(`base_update_needed`, api.md), and the CLI treats a missing unit as
tmux.

## Agent wrappers

Each agent binary is wrapped (`nix/overlay/agents/wrap.nix`) to:

1. Run `repose-agent-setup <agent>` when it is due (see "When setup
   runs" below), which makes the agent's hook config
   point at `repose-hook` without touching anything the user configured:
   - `claude`: `~/.claude/settings.json` gains the entries from
     `/etc/repose/claude-settings.json` under `hooks.Notification`,
     `hooks.Stop`, `hooks.UserPromptSubmit` (I-690), `hooks.SessionStart`
     and `hooks.SessionEnd` (I-1676) unless an entry
     whose command contains `repose-hook` already exists under that event, and its `permissions.defaultMode`
     and `skipDangerousModePermissionPrompt` only when the user's file has
     no `permissions.defaultMode` (I-250), and its `tui` only when the
     user's file has no `tui` (I-425); `~/.claude.json` `mcpServers` gains
     the servers from `/etc/repose/mcp.json`, user entries winning on a
     name clash, through `repose-mcp sync claude` (see "MCP registry");
     on a base without `repose-mcp` agent-setup merges the platform
     servers itself, with the same rule. Every write agent-setup makes to
     `~/.claude.json` holds Claude Code's lock `~/.claude.json.lock`.
   - `codex`: `~/.codex/config.toml` gains `notify = ["repose-hook"]`
     unless a `notify` key exists or the file does not parse as TOML,
     under `flock ~/.repose/mcp/.lock`.
     The prompt hook is not in the user's file: the base's
     `/etc/codex/config.toml` sets `[features] hooks = true` and a
     `[[hooks.UserPromptSubmit]]` running `repose-hook --agent codex`
     (I-690). Codex runs hooks of that system file without the trust
     review it asks for hooks in `~/.codex` (checked with 0.157.1).
     Its MCP servers, the platform's included, are `repose-mcp sync
     codex`'s; on a base without `repose-mcp`, agent-setup appends an
     `[mcp_servers.NAME]` table (`command`, `args`) for each server in
     `/etc/repose/mcp.json` whose NAME the parsed file lacks (I-553),
     under the same lock. A table under that name, the user's own or one
     they changed, stays; a file that does not parse is left alone, and so
     is a file that is a symlink (sync too).
   - `opencode`: `~/.config/opencode/plugins/repose.js` is installed if
     absent, and replaced only while its sha256 is one an earlier base
     installed (I-481); the `repose-agent-hooks` user unit also runs this
     at login, since version 2 loads the plugin in a background service
     the wrapper does not start. An opencode the reader installed under
     `~/.opencode/bin` while the machine's was version 1 is removed once
     per home, with the dangling `~/.local/bin/opencode2` link (I-1050).
   - `gemini`, `pi`: the machine guide (I-243) and the turn hooks
     (I-690) are linked in as an extension: Gemini CLI runs the
     extension's `hooks/hooks.json` (`BeforeAgent`, `AfterAgent`, each
     `repose-hook --agent gemini`), also in a folder the user has not
     trusted; the pi extension runs `repose-hook --agent pi` with the
     socket's own shape on pi's `input` (not from an extension) and
     `agent_end` events. guestd's pane-idle heuristic reports for either
     until its first hook arrives:
     `~/.gemini/extensions/repose-machine-guide` →
     `/etc/repose/gemini-extension`, and
     `${PI_CODING_AGENT_DIR:-~/.pi/agent}/extensions/repose-machine-guide.js`
     → `/etc/repose/pi-extension.js`. A stale link of that name is
     repointed; anything else at the path is left alone. For `gemini`,
     once per home (marker `~/.local/state/repose/gemini-npm-removed`), a
     `@google/gemini-cli` package in `${NPM_CONFIG_PREFIX:-~/.npm-global}`
     and its `bin/gemini` link are removed: an earlier base's Gemini CLI
     updated itself there, ahead of this wrapper on PATH (I-543). The
     `repose-agent-hooks` user unit runs `gemini` setup at login too, and
     `antigravity` setup, which only links the Antigravity plugin (Ubuntu
     base, I-1760).
   - `agy` (Ubuntu base, I-1762): `antigravity` setup, then, when
     `~/.gemini/antigravity-cli/settings.json` is missing or a JSON object
     with no `toolPermission`, `"toolPermission": "always-proceed"` is
     written into it (mode 0600); any other file is left alone. The
     wrapper runs `/opt/repose/agy/agy` with
     `AGY_CLI_DISABLE_AUTO_UPDATE=true` (`1` still updates). A link setup owns by name is
     repointed only when it is dangling or points into `/etc/repose` or
     `/nix/store`; a link of the user's to anywhere else is left alone
     (for every agent), and said once per path
     (`~/.local/state/repose/left-alone` lists the paths said).
   - every agent: last, `repose-mcp sync <agent>` where `repose-mcp`
     exists (DECISIONS I-555, "MCP registry").
   - When setup runs (Ubuntu base, DECISIONS I-1892). The wrapper sources
     `/etc/repose/agent-setup-due.sh` and runs setup only when
     `_repose_setup_due <agent>` is true, which it decides with bash
     builtins alone: no run of setup for the agent has finished this boot,
     an input changed since the last run, `~/.claude.json` is missing or
     empty (claude), or the agent starts in a herdr pane (`HERDR_ENV=1`)
     before herdr's integration was checked this boot. The record is
     `$XDG_RUNTIME_DIR/repose-agent-setup/<agent>/` (else
     `/run/user/$UID/...`), a tmpfs: `done` when a run finished, `herdr`
     after the herdr check, and one file per input, named by its path with
     `/` as `%`, carrying the input's mtime (absent while the input is
     absent), for `~/.repose/remote-control` its first line, and for the
     secrets directory the names in it. An input changed when its mtime
     differs from the record either way, or it appeared or went; the
     remote-control switch when its first line differs (each carry renames
     the same word in), the secrets when a name was added or removed
     (guestd renames every secret in again at each push). Inputs, for
     every agent: `~/.repose/mcp/laptop.json`, the names in
     `/run/repose/secrets` (`REPOSE_SECRETS_DIR` moves it, for tests),
     `~/.repose/checkout`, `~/.repose/checkouts`, and `<checkout>/.mcp.json`,
     or `~/.repose/project.json` when no checkout is named; claude adds `~/.claude/settings.json` and
     `~/.repose/remote-control`; codex `~/.codex/config.toml`; opencode
     `~/.config/opencode/plugins/repose.js`; gemini, antigravity and pi
     their links; agy its plugin link and
     `~/.gemini/antigravity-cli/settings.json`. Setup records each input
     before it reads it and again after each of its own writes. An input
     that changed between the two (the carry renamed a settings.json in)
     is not replaced: the write is dropped, the run leaves no `done`, and
     the next start merges again. The `repose-agent-hooks` user unit runs
     claude's setup at login (a failure there does not stop the others),
     so the first start after a boot finds it done. Nothing that writes an
     input calls setup: a carry, a hand edit or `repose secrets set` reaches
     the agent at its next start. Where the record cannot be written (no
     runtime directory) setup runs at every start, as on a base before
     I-1892, which also runs it at every start; no CLI needs a change.
2. Set `TERM=tmux-256color` (when inside tmux), `COLORTERM=truecolor`,
   `REPOSE_HOOK_AGENT=<binary>` so `repose-hook` knows who called it, and
   `HERDR_AGENT=<binary>` (I-501), which herdr reads to detect the agent
   and tmux ignores.
3. Load the checkout's dev environment into its own process
   (`nix/overlay/agents/devshell.sh`, DECISIONS I-259), from the working
   directory up: the `.envrc` direnv finds (running `direnv allow` on it
   when it was never allowed on this guest, leaving it out when denied),
   else a `flake.nix` that mentions `devShell` below `$HOME`, loaded
   through a generated `~/.cache/repose/devshell/<hash>/.envrc` holding
   `use flake <dir>` (plus `--reference-lock-file` and `--output-lock-file`
   naming `flake.lock` in that directory when `<dir>` has no `flake.lock`,
   so Nix never writes one into the checkout, I-483), else nothing. On
   the Ubuntu base, with no `.envrc` or `.env` in the working directory or
   above and no `nix` on PATH, the loader runs no program (I-1892). A failed load prints a `repose:` line
   and the agent starts without it. While it loads inside tmux, the pane
   option `@repose-devshell` is `loading`; `repose run` waits (up to 30
   minutes) while it is set before typing a prompt it has to type. A prompt
   on the agent's command line (I-780) waits for nothing: the wrapper loads
   the dev shell and then execs the agent with it. The option is new;
   a CLI that does not read it waits 30 s as before. The same loader is
   installed as `/etc/repose/devshell.sh` (I-275): sourcing it defines
   `_repose_devshell NAME`, which `repose exec` calls in the checkout
   before it execs the user's command, NAME being the command's name in
   the `repose:` messages. A base without the file gets `direnv export
   bash` from the CLI instead. Every interactive bash also sources it and
   redefines direnv's `_direnv_hook` to call `_repose_devshell_prompt`
   (I-488): where direnv finds an `.envrc`, or no such `flake.nix` is
   found, that is direnv's own export (nothing is allowed for the user,
   a denied file stays out); otherwise it exports from the same generated
   directory, printing `repose: loading the dev shell from <dir>/flake.nix`
   when it enters one, so the user's shell gets the agent's dev shell and
   leaving the folder unloads it. A cold load blocks the prompt; Ctrl-C
   ends it and the shell stays without it until it leaves the folder or
   `flake.nix` changes.
4. Exec the real binary with `"$@"`. For `codex` started interactively
   (no arguments, a first argument that is an option or a prompt,
   `resume`, `fork`),
   `--no-daemon` is added when a managed app-server daemon runs whose
   environment stamp, `${CODEX_HOME:-~/.codex}/app-server-daemon/repose-env`
   (sha256 of `DIRENV_DIR` and `PATH` after step 3), differs from this
   start's; with no daemon running the stamp is written and Codex starts
   one as usual (I-547). pi runs with `PI_SKIP_VERSION_CHECK=1` (I-543).

`repose-hook` takes the agent from `REPOSE_HOOK_AGENT` or `--agent`
(`REPOSE_AGENT` is accepted for one release, DECISIONS I-58) and the socket
from `REPOSE_HOOK_SOCKET`, `REPOSE_HOOKS_SOCKET` or `--socket`, defaulting to
`/run/repose/hooks.sock`. It reads the hook JSON from stdin (or from
`argv[1]`, which is how Codex's `notify` passes it), maps it to `{agent, kind,
summary, window?}`, POSTs it to the socket, and exits 0 always so a hook
failure
never blocks an agent. A post that fails prints nothing, since agents show
a hook's stderr to their user (Gemini as "Hook system message"): a socket
that is missing or refuses (a guestd restart) is tried every 200 ms for 2 s,
then the event is dropped (customer review 2026-11-30). guestd runs its own
tmux calls with `LC_ALL=C.UTF-8` (`sysdep.TmuxEnv`), so its reads do not
depend on the guest's `LANG`. Mapping:

| Agent | Payload | kind | summary |
|---|---|---|---|
| claude | `hook_event_name=UserPromptSubmit` (I-690) | `prompt` | none; the prompt is never decoded. One whose prompt starts with Claude Code's own `<task-notification>` (the turn a finished background task starts) is `resume` instead |
| claude | `hook_event_name=Stop` with no `background_tasks` entry `running` or `pending` (I-688) | `completed` | `last_assistant_message` (200 chars), else the last assistant text from the transcript tail, else `claude finished`. A `Stop` that fails the condition is a pause: no event, the agent stays `working` until its pane is quiet for 2 minutes. `stop_hook_active` is not read: it marks the end of a turn a Stop hook forced on |
| claude | `Notification` with `notification_type` in `permission_prompt`, `agent_needs_input` (`idle_prompt` is no event since DECISIONS I-418) | `needs_input` | `message` |
| claude | `StopFailure` | `error` | `error` or `message` |
| claude | `SessionStart`, `SessionEnd` (I-1676) | `session_start`, `session_end` | none. Every Claude payload also sends `session_id` from the payload and `inbox` from `CLAUDE_CODE_MESSAGING_SOCKET` in `repose-hook`'s own environment (`vsock-guestd.md`, "The agent registry") |
| codex | `type=agent-turn-complete` | `completed` | `last-assistant-message` |
| codex | `hook_event_name=UserPromptSubmit` (stdin, from `/etc/codex/config.toml`, I-690) | `prompt` | none |
| gemini | `hook_event_name=BeforeAgent` (I-690) | `prompt` | none |
| gemini | `hook_event_name=AfterAgent` | `completed` | `prompt_response`, else `gemini finished` |
| agy | `hookEventName=PreInvocation` with `invocationNum` 0, from the plugin's `hooks.json` (I-1762; a later call of the same execution is no event) | `prompt`, or `resume` when the transcript's step `initialNumSteps - 1` is not `USER_INPUT` (the execution a finished background task starts) | none; `lastUserInput` and step contents are never decoded |
| agy | `hookEventName=Stop` with `fullyIdle` true | `completed` | the last `PLANNER_RESPONSE` text in the tail of `transcriptPath`, else `agy finished`. `fullyIdle` false (a background task still runs) is no event. Every agy payload also sends `conversationId` as `session_id` |
| pi | the extension's `{agent, kind, summary}`: `input` → `prompt`, `agent_end` → `completed` (summary: the last assistant text, else `pi finished`) | | |
| opencode | plugin runs `repose-hook --agent opencode` with `{agent, kind, summary}` already mapped. Version 2, the machine's (I-1050): `session.execution.started` → `prompt`, `session.execution.succeeded` → `completed` (summary: the turn's last text), `session.execution.failed` → `error`, `permission.asked` → `needs_input`. Version 1, for a reader who kept one (I-481): `chat.message` → `prompt` (I-690; checked with 1.18.34), `session.idle` → `completed`, `session.error` → `error`, `permission.updated` or `permission.asked` → `needs_input` | | |
| any | a payload that already has `agent` and `kind` | passed through | |

Anything else is dropped silently. The kinds `prompt` and `resume` never
leave the guest. On `prompt` guestd closes the caller's open questions (see
"Messages and questions") and marks the window `working`; `resume` only
marks it `working`. A window marked `working` whose pane has printed
nothing for 2 minutes becomes `idle` (an interrupted turn sends no turn
end, DECISIONS I-694). `window` is the tmux window name of the
caller's `$TMUX_PANE` when set; else, with `HERDR_ENV=1`,
`herdr:<$HERDR_PANE_ID>` (I-506); else absent.

## MCP registry (DECISIONS I-555)

One list of MCP servers per machine, kept in `/home/dev/.repose/mcp/`
(directory 0700, files 0600, owned by dev) and written into each agent's
own config by `repose-mcp sync AGENT`. The carry and the forward write
only the registry; agent configs have one repose writer, `sync`, which
`repose-agent-setup` runs at the end of each agent's setup (on a base
whose `repose-hook` is the shell implementation there is no `repose-mcp`,
and agent-setup skips it).

| File | Written by | Shape |
|---|---|---|
| `laptop.json` | the CLI's carry (unit C of the MCP design) | `{"version":1, "user": {NAME: SERVER}, "projects": {"<checkout real path>": {NAME: SERVER}}, "skipped": [{"name","reason"}], "secrets": {SECRET: [NAME,...]}}`; SERVER is a Claude Code `mcpServers` value, `{type?, command, args, env}` or `{type: http\|sse\|ws, url, headers, oauth}`, with `${NAME}` in place of every credential. Every key but `version` may be absent |
| `forward/NAME.json` | `repose-mcp hold` (the forward, I-557); removed by `repose-mcp hold --remove` | `{"version":1, "name", "protocolVersion", "initialize", "tools", "updated"}`: the laptop server's initialize result and every tool from `tools/list`, as the hold's cache fill got them, `updated` RFC 3339 UTC; the shim answers from it while the laptop is away. Its presence registers NAME, whatever the rest holds |
| `agents/<agent>.json` | `sync` | what repose renders for that agent: `{"mcpServers": {NAME: entry}, "projects"?: {path: {NAME: entry}}, "skipped"?: [{"name","reason"}]}`; pi's machine guide extension reads `agents/pi.json` |
| `rendered.json` | `sync` | `{"version":1, "agents": {AGENT: {"user": {NAME: entry}, "projects"?: {path: {NAME: entry}}, "held"?: {NAME: entry}}}}`: the entries sync last left in each agent's config as repose's; `held` is what sync could not write under a name Codex holds in a form repose does not edit, so the warning comes once per value |
| `.lock` | `sync` | `flock` held around every sync, for every agent (agents start in parallel, and `hold` syncs too) |
| `codex-link-warned` | `repose-agent-setup codex` | the target of a symlinked `~/.codex/config.toml` it could not add `notify` to, so the warning prints once per target |

Each file's `version` is the shape it has; a reader that finds a higher
one than it knows (`laptop.json` and `forward/NAME.json` 1,
`rendered.json` 1) reads that file as absent and says so once per sync,
and so does a file that does not parse: such a file costs only its own
servers, never another source's.

Sources claim a name in this order, and a later source's server of a
claimed name is skipped: `/etc/repose/mcp.json` (the platform), each
`forward/NAME.json`, `laptop.json` `user`, `laptop.json` `projects`. For
Claude Code a project server is kept per checkout under
`projects[<path>].mcpServers` and gives way only to the platform and the
forwards, as its local scope does on the laptop; the other agents have no
per-folder scope and get project servers at user level, the user scope
and then the first checkout in path order keeping a name. Names outside
`^[A-Za-z0-9_-]{1,64}$`, and `sync`, `run`, `status`, `hold`, `help`,
`relay`, are skipped.

Per agent, `sync` writes:

| Agent | File | Platform | Carried stdio | Carried http/sse | Forwarded NAME |
|---|---|---|---|---|---|
| claude | `~/.claude.json` `mcpServers`, and `projects[<path>].mcpServers` for project servers | as in `mcp.json` | as carried; with a secret reference `{"type":"stdio","command":"repose-mcp","args":["run",NAME]}`, and `["run",NAME,PATH]` under `projects[PATH]` | as carried | `{"type":"stdio","command":"repose-mcp","args":[NAME]}` |
| codex | `~/.codex/config.toml` `[mcp_servers.NAME]` tables | `command`, `args` | `command = "repose-mcp"`, `args = ["run", NAME]`, `startup_timeout_sec = 60` | `url`; `Authorization: Bearer ${X}` as `bearer_token_env_var = "X"`, a header that is all `${X}` in `env_http_headers`, a literal one in `http_headers`; sse, ws, a `${X}` in the URL or inside a longer header are skipped | `command = "repose-mcp"`, `args = [NAME]` |
| gemini | `~/.gemini/extensions/repose-mcp/gemini-extension.json` | none (its system defaults) | `command`, `args`, `env` as carried; with a secret reference `command = "repose-mcp"`, `args = ["run", NAME]` | `type`, `url`, `headers` as carried; ws skipped | `command = "repose-mcp"`, `args = [NAME]` |
| opencode | `~/.config/opencode/opencode.json` `mcp.servers` (a name the reader defines there or in `opencode.jsonc` is theirs, I-1050); when the file changed and the background service is running, `opencode service restart`, since the service holds the config it started with | `{type:"local", command:[command, args...]}` | `{type:"local", command:[command, args...], environment}` with `${X}` as `{env:X}`; with a secret reference `{type:"local", command:["repose-mcp", "run", NAME]}` | `{type:"remote", url, headers}` with `{env:X}`; ws skipped | `{type:"local", command:["repose-mcp", NAME]}` |
| pi | `~/.repose/mcp/agents/pi.json` | none (its extension) | `command`, `args`, `env` as carried; with a secret reference `command = "repose-mcp"`, `args = ["run", NAME]` | `url`, `headers`; ws skipped | `command = "repose-mcp"`, `args = [NAME]` |

A secret reference, in a carried stdio server, is a `${X:-default}`, or a
`${X}` whose X is none of `HOME`, `USER`, `PWD`, `TMPDIR`, `PATH`,
`SHELL`, `LANG` and `XDG_*`, in its command, an argument or an env value.
Such a server starts through `repose-mcp run` for every agent: an agent
that fills `${X}` itself starts it with the literal text when the secret
is missing, and reads its environment only when it starts. For gemini,
opencode and pi any `${X}` in the command or arguments also takes the
launcher, since they expand neither. A carried http, sse or ws server
with a `${X}` that has no default and that neither `/run/repose/secrets`
nor sync's environment holds is skipped for every agent, with the reason
`needs the secret X` (`needs the secrets X, Y`); it is rendered at the
first sync after the secret is set, which is the next agent start. A
remote server with a `${X:-default}` is skipped for gemini, opencode and
pi.

Ownership (I-246's rule): `sync` writes a name only where the file has no
entry of that name, or has exactly the value in `rendered.json`, the value
`sync` would write now, or one of `mcp.json`'s `repose_retired` values for
it, or, for a carried server, the native shape a base before the
launcher rule above wrote for it (`agentCannotExpand` in
`internal/mcpreg`); it removes an entry only when its value is one of
those and the registry no longer has it. Anything else under a name is the user's and
stays; for Gemini CLI, a server of the same name in the user's own
`settings.json` also wins in the agent itself. opencode merges a
`config.json` server into a same-name one in `opencode.json` field by
field, so `sync` renders no name the user's `opencode.json` or
`opencode.jsonc` defines, and removes its own entry of that name. `~/.claude.json` is written under Claude Code's own lock, the
directory `~/.claude.json.lock` (proper-lockfile): `sync` waits up to 5 s,
takes over a lock older than 10 s, re-reads the file once it holds it,
and removes the lock on every path; `repose-agent-setup`'s other writes to
the file take the same lock. Codex's TOML is judged from its parse and
edited by whole tables, from a `[mcp_servers.NAME]` header to the line
before the next header outside `mcp_servers.NAME.*`; a name held in
another form (dotted keys, an inline table) is left alone with a warning,
printed again only when the value `sync` would write changes, and an edit that does not parse back to exactly the intended servers is
not written. A `~/.codex/config.toml` that is a symlink gets no MCP
servers (home-manager or a dotfiles repo made it; the rename would replace
the link); `agents/codex.json` still records what Codex would get, and
`repose-agent-setup` adds only `notify` to the link's target, by temp file
and rename in the target's directory, keeping the target's mode. A file
that is not valid JSON or TOML is left alone. The
Gemini CLI extension directory is repose's by name and is removed when
nothing is rendered for it.

`repose-mcp` is `repose-hook` under another name (or `repose-hook mcp`):

| Command | What it does | Exit |
|---|---|---|
| `repose-mcp sync [AGENT...]` | the rendering above, for each AGENT (all six when none; `agy` writes the plugin `~/.gemini/config/plugins/repose-mcp`, `plugin.json` and `mcp_config.json`: a stdio server as `repose-mcp run NAME`, a Streamable HTTP one as `serverUrl` and `headers` only when neither holds a `${NAME}`, I-1762); warnings on stderr, `repose-mcp: ` first | 0 always |
| `repose-mcp run NAME [CHECKOUT]` | starts the carried stdio server NAME (CHECKOUT's own, when given and it has one; else the user scope's, else the first checkout's in path order): each `${X}` and `${X:-default}` in its command, arguments and env filled from `/run/repose/secrets/X` (`REPOSE_SECRETS_DIR` moves it, for tests), else the environment; a `${X}` without a default that neither holds (or holds empty) stops it before the start; then execs it with the caller's environment plus the server's env | 127 with `repose-mcp: NAME is not in ~/.repose/mcp/laptop.json`, or when the command is missing; 1 for a remote server, or with ``repose-mcp: NAME needs the secret X; set it with `repose secrets set X` on your laptop, then restart the agent.`` (several: ``the secrets X, Y; set each with `repose secrets set NAME` ``); else the server's |
| `repose-mcp status --json` | what each agent has, read from the files; starts no server | 0 (a registry file that does not parse is a `problems` line) |
| `repose-mcp NAME` | the forward's shim for NAME, the stdio server every agent's config starts (`internal/mcpshim`): answers `initialize` and `tools/list` from `forward/NAME.json`; after the agent's `notifications/initialized` connects to `/run/repose/mcp/NAME.sock`, replays the agent's initialize, and passes lines both ways, lines the server sent before the link was up first; while a connect is in progress it holds every request but the list methods and `ping` (answered from the cache) and sends them once the link is up; pings with `$/repose/ping` every 5 s, during a connect's replay as well, and after 20 s with no answer, or a connect that fails, answers each `tools/call` with `isError` and `NAME runs on the user's laptop, which isn't connected. Ask them to run repose mcp forward NAME there.`; reconnects at once after a closed socket and every 5 s after missed pings or a failed connect, and sends `notifications/tools/list_changed` when the tools differ | 0 when the agent closes stdin |
| `repose-mcp hold NAME...` | the forward's endpoint, the remote command of the laptop's ssh: stdin and stdout carry frames (a type byte, a big-endian uint32 stream id and length, the payload; `H` hello `1`, `O` open NAME, `D` data, `C` close, `R` ready JSON `{"name","tools","new"?,"changed"?,"error"?,"where"?}`, `where` `machine` for an error on the machine's side (the socket, the cache file; absent from an older hold, read as the laptop's server), `G` gone NAME; laptop to hold, `A` keepalive every 10 s, no payload, which an older hold ignores). Each stream is queued without blocking the frame loop, up to 16 MB, and a stream past that is closed. Per NAME: fills `forward/NAME.json` through a stream of its own, syncs the agents `rendered.json` names on a first registration, binds `/run/repose/mcp/NAME.sock` (replacing the file), carries each connection as a stream, at most 8 at once (the ninth gets one `$/repose/busy` line and is closed). Touches `/run/repose/mcp/NAME.alive` at each `A`. Hands NAME over when the socket's inode changes (a newer hold), sending `G`. A connection's first line `{"jsonrpc":"2.0","method":"$/repose/holder"}` is answered with the same line and closed, with no stream: the probe a waiting hold sends. The laptop's end reads output that does not start with `H` as no hold at all | 0 when stdin ends or every NAME has gone; 2 for a name outside the pattern above or a reserved one |
| `repose-mcp hold --wait NAME...` | `hold` for an attach's `[mcp] forward`: before taking NAME, and again after another hold takes it over, waits (probing once a second) until no live hold answers on the socket; sends no `G` | as `hold` |
| `repose-mcp hold --remove NAME...` | deletes each `forward/NAME.json` and syncs as above; prints each NAME that had none, one per line | 0; 1 when a file cannot be removed |

A base before the forward has a `repose-mcp` whose `NAME` and `hold` exit 1
with `forwarding is not built in this base`; the CLI reads that, or exit 127
from a base with no `repose-mcp`, as a machine to update. No CLI before
I-557 calls either, so the frame protocol has no older shape to keep.

`status --json` prints:

```json
{"version": 1,
 "agents": ["claude", "codex", "gemini", "opencode", "pi"],
 "servers": [
   {"name": "linear", "from": "laptop", "agents": ["claude", "codex", "opencode"],
    "state": "needs LINEAR_TOKEN; gemini: ...", "needs": ["LINEAR_TOKEN"],
    "missing": ["fooctl"], "skipped": {"gemini": "..."}, "checkout": "/home/dev/app"}],
 "problems": ["~/.repose/mcp/laptop.json does not parse (...); servers from your laptop are left out until the next repose run or attach rewrites it"]}
```

One row per server name and source. `from` is `repose` (the platform),
`laptop` (carried; also a server the carry left on the laptop, with
`agents` empty and its reason as `state`, unless a forward has the name),
`project` (a checkout's `.mcp.json`, Claude Code only, with `checkout`),
`forward` (also one no agent was synced for yet, with `agents` empty), or
`machine` (an entry in an agent's own config that repose did not write,
including one under a repose name the user changed). `repose mcp list`
prints these rows (I-558); before I-558 the platform was `machine` and the
user's `yours`, a shape no released CLI read. `agents` lists the agents whose
config, with each agent's own precedence and off switches (`enabled =
false`, Gemini CLI's `mcp.excluded`), has the server, in the order of
`agents`. `needs` are secrets the server references without a default
that neither `/run/repose/secrets` nor the environment holds (`HOME`,
`USER`, `PWD`, `TMPDIR`, `PATH`, `SHELL`, `LANG`, `XDG_*` never count);
`missing` is a stdio command not on `PATH`; `skipped` maps an agent that
lacks the server to the reason: the renderer's (`needs the secret X` for
a remote server whose secret is missing, which `state` leaves to its
`needs X`), or a file sync leaves
alone (`~/.codex/config.toml is a link, which repose does not write`, `...
holds it in a form repose does not edit`, `~/.config/opencode/opencode.json
has comments, which a rewrite would lose`). `problems` (absent when none)
are the registry files sync left out, one line each. `state` joins, with `; `, the carry's
reason, `laptop not connected` for a forward whose
`/run/repose/mcp/NAME.sock` is absent or whose `NAME.alive` is more than
30 s old, `needs A, B`, `CMD missing` and
`AGENT: reason`; it is empty when there is nothing to do. Optional keys
are absent when empty. Rows are ordered by `from` in the order above,
then by name.

### Connectors (DECISIONS I-1846, I-1848, I-1850)

The connectors source is `/run/repose/connectors/mcp.json`
(`REPOSE_CONNECTORS_DIR` moves its directory, for tests), which guestd
writes from each push. It claims a name after every other source: each
connector the project may use renders under its own name, for all six
agents, as the stdio shim `repose-mcp connector NAME` (opencode:
`{"type": "local", "command": ["repose-mcp", "connector", NAME]}`), never a
URL, so no agent can start OAuth against a connector. Its row has `from:
repose` and `connector: NAME`, and `state` is one of `no grant`, `grant
pending`, `grant ends HH:MM UTC`, `broken: replace it at
https://repose.run/connectors` and `not on this host` (a relayed
connector on a host without `connector_forward`).

- **The user's entry of the same name wins** (I-1848): a laptop server, a
  forward, or, in Claude Code, a checkout's `.mcp.json` takes the name,
  and the connector's row reads `yours wins: laptop` (or `yours wins: the
  checkout's .mcp.json`) with no agents. An entry in an agent's own config
  is kept by sync's ownership rule, and that agent's `skipped` reads
  `yours wins: AGENT's own config`.
- **Adoption by URL.** A laptop http server whose URL equals a connector's
  `upstream_mcp` (scheme and host in lower case, the path without a
  trailing slash, query ignored) renders under the laptop's name as that
  connector's shim, without its headers or their `needs`. Its row keeps
  `from: laptop`, gains `connector`, and its `state` reads `through
  connector NAME`; the connector's own name is then not rendered.
- `~/.repose/mcp/connector/NAME.json` (the forward's `Forward` shape) is
  what a local connector server (Grafana, AWS) last answered to
  `initialize` and `tools/list`, which the shim answers from before the
  server runs again.

**The shim.** `repose-mcp connector NAME` answers `initialize`,
`tools/list`, `ping` and the empty list methods itself: from the
delivery's `cache` for a remote server; for a local one from `NAME.json`,
else the list shipped for its pin (`internal/mcpshim/localcache`, made by
`ops/dev/connector-tool-cache.py`, which a test holds to the pin), else a
minimal `initialize` and no tools. A `tools/call` without a live
grant answers an `isError` result with the plain text of the code
(`no_grant`, `grant_pending`, `grant_ended`, `connector_broken`,
`not_on_this_host`; `internal/connectors.Message`) and sends nothing. With
a live grant it opens a session at the first call: for a relayed or direct
connector an MCP session over Streamable HTTP to
`http://127.0.0.1:9228/NAME/mcp`, replaying the agent's `initialize`; for
a local one the kind's pinned server (`internal/connectors` `Local`:
`uvx mcp-grafana==2.2.0 -t stdio`, `uvx mcp-proxy-for-aws==1.8.0
https://aws-mcp.<region>.api.aws/mcp`) with the agent's environment, the
delivery's env and the definition's, started as soon as the grant is live
(for AWS, once `token` is there) and announced with
`notifications/tools/list_changed` when its tools differ from what the
agent has. It reads `mcp.json` every second: a grant that arrives lets the
next call through with no restart, one that ends closes the session and
answers the calls in flight. A connector this project no longer has (disconnected, narrowed away)
answers `This project can no longer use the NAME connector.`, never the
command to ask. The shim reads `mcp.json` again when a call finds no
usable grant, so a grant pushed a moment ago is used at once, and when an
entry appears or its `cache` changes it answers from the new list and
sends `notifications/tools/list_changed`. A local server's tool error that
follows a failure guestd recorded for the connector since the call left
(`<name>/last-failure`, `{code, at}`, written by 9228 on a refusal, a
proxy code, a 403 or a 5xx and removed by the next request that works)
reads as that code's text: mcp-grafana prints a Go struct in place of
guestd's answer. A local server's own error about its credential
(a quoted guestd answer, `Unable to locate credentials`,
`InvalidIdentityToken`, a 401, and mcp-proxy-for-aws 1.8.0's measured texts for an STS refusal, a 5xx and a lost connection) is replaced by the code's text; a remote
server's tool error passes as it came. A federated kind's server starts
without the agent's `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`,
`AWS_SESSION_TOKEN`, `AWS_PROFILE` and the container credential
variables, so botocore signs as the grant's role. A remote session the
server forgot (404 to its `Mcp-Session-Id`) is opened again and the call
sent once more. guestd's
or the proxy's `{"error", "message"}` reads as the code's text, the
proxy's `forbidden` as `The NAME connector refused this request: it is
not allowed, or the connector's token was just replaced or removed.` (the
proxy may answer it for two minutes after a revocation), a 5xx as `HOST
answered with an error. Try again later.`, and an unknown code as its
message when that is one plain line, else `The NAME connector could not do
this. Try again in a minute.`, never a raw body. The server's stderr is discarded.

`repose-mcp git-credential CONNECTOR get` is git's credential helper for
a connector's repositories: for `https` on the connector's host
(`<name>/git-host`, else `github.com`) and a path `owner/repo` listed in
`<name>/repositories`, it prints `username=x-access-token` and the
`token` file's value, read at each call; for anything else it prints
nothing, so git asks its next helper. It always exits 0.

## Messages and questions (DECISIONS I-244)

`repose-notify` and `repose-ask` are `repose-hook` under two more names
(symlinks in the same package; `repose-hook notify` and `repose-hook ask`
are the same commands). Any process in the guest may run them: an agent's
shell tool, a script, the user.

```
repose-notify [--done] [--link URL [--label TEXT]] [--agent NAME] MESSAGE...   # or the message on stdin
repose-ask [--options A,B,C] [--timeout 30m] [--link URL [--label TEXT]] [--agent NAME] QUESTION...
repose-ask --secret NAME [--timeout 2h] [--link URL [--label TEXT]] [--agent NAME] REASON...
repose-ask --grant CONNECTOR [--scope S] [--for 4h] [--timeout 2h] [--agent NAME] REASON...
repose-ask --cancel [ID | --all]
```

- The agent is `--agent`, else `REPOSE_HOOK_AGENT` (the wrappers export it,
  so every shell an agent starts inherits it), else the first of the six
  agents found by process name (`/proc/<pid>/comm`, never arguments) among
  the caller's ancestors, else `shell`. The window is
  `REPOSE_AGENT_WINDOW`, else guestd's `$TMUX_PANE` lookup, else
  `herdr:<$HERDR_PANE_ID>` in a herdr pane (I-506).
- `repose-notify` POSTs `/notify` and returns at once. The message (1 KB)
  goes to the owner's channels as kind `agent_message`, or with `--done`
  as `agent_done` (I-688), and counts against the project's notification
  cap (30 an hour, `features/notifications.md`). Exit 0 sent, 1 guestd
  unreachable or refused, 2 usage.
- `--link URL [--label TEXT]` (I-931) attaches one link, which every
  channel draws as a button named "LABEL · HOST" ("Open HOST" without a
  label): http or https, a host, no user or password, at most 2048 bytes;
  the label at most 40 characters, without control, bidi or zero-width
  characters. A link that fails internal/msglink is exit 2; `--label`
  without `--link` too. A guestd older than it ignores the link. The host
  is kept lowercase and, for an international name, in its ASCII
  (punycode) form, which is what every channel and the dashboard show; a
  label cannot hold `·` or a character that passes for it.
- `repose-ask` POSTs `/ask`, then long-polls `GET /ask/<id>` and prints the
  answer on stdout. `--options` (at most 3, comma-separated, 64 bytes each)
  makes the answer one of them and gives ntfy, email and Google Chat buttons;
  `--timeout` is a duration or seconds, default 30 minutes, at most 24
  hours. Flags may come before or after the question.
- `--timeout` is the only deadline that ends an ask (I-1404). Getting the
  question open is part of it: while guestd is unreachable or does not
  answer -- a restart, or a guest loaded enough that opening a question
  takes seconds -- the asker keeps trying for 2 minutes, and never for
  longer than `--timeout`, since a question that is not open yet cannot be
  answered. The hook POST's 3 seconds bound hooks and `repose-notify`
  alone. The failure this prevents: a 3-minute ask that gave up in
  seconds, while guestd went on to open the question, so the owner
  answered one nothing was waiting for and the agent carried on as if
  they had said nothing (ENG-105).
- Opening a question is idempotent. Each open carries a `request_id` the
  asker makes once, and guestd answers a repeat of that id with the
  question it already opened, so a retry never puts the same question to
  the owner twice; an asker that sends none gets one question per POST,
  and a guestd that does not read it is no worse than before. guestd also
  lifts the socket's write deadline for the open (`OpenWait`, 30 s), as it
  does for a long poll: a cut-off answer leaves it holding a question
  whose asker was never told the id. Before the asker reports a question
  unasked it asks guestd for its own open questions (`GET /ask`), because
  an open whose answer was lost is not an open that failed. When guestd
  holds the question, the asker takes it up and waits, so the outcome is
  the wait's: the answer, the question's own timeout, or 7.
- SIGINT, SIGTERM or SIGHUP cancel the question (`DELETE /ask/<id>`, reason
  `interrupted`) and exit 130, during the open as well as during the wait,
  since the open may now take minutes: a signal ends the attempt in
  flight, and takes back a question an abandoned attempt had opened. The
  asker says the question is cancelled only when guestd confirmed it;
  otherwise it names the question and says it closes 90 seconds later,
  which is the orphan sweep, or says no question was asked when guestd
  holds none.
- `repose-ask --secret NAME` (I-929) asks the owner for the value of the
  named secret NAME (`[A-Z][A-Z0-9_]{0,63}`, not `BASH_ENV`, `ENV` or
  `REPOSE_ENV_GEN`; exit 2 otherwise, or with `--options`). The owner
  pastes it on the dashboard or into `repose reply`, and the api stores it
  as the project's secret NAME. Nothing is printed on stdout. It waits 2
  hours without `--timeout`. The close arrives once the secrets push has
  finished, so on exit 0 `/run/repose/secrets/NAME` exists and the next
  bash command has `$NAME`; stderr says `NAME is set`. A close whose
  answer is `push_failed`, or a missing file: exit 1. A timeout with the
  file written since the ask (the owner answered while the push was on its
  way): exit 0. guestd refuses it (`409 secret_not_relayed`, exit 1) until
  a hostd that relays the name has pinged; a guestd that does not echo
  `secret` from `POST /ask` predates it, and the question is withdrawn at
  once with exit 1.
- `repose-ask --grant CONNECTOR` (I-1852) asks the owner to let this
  machine use the connector CONNECTOR (`^[a-z][a-z0-9-]{1,31}$`), with
  REASON; `--scope` (`[a-z][a-z0-9_-]{0,31}`, the kind's first unless
  given) and `--for` (a duration, at most 24h, the api's default unless
  given) ride as `grant_scope` and `grant_duration_s`. Exit 2 with
  `--options` or `--secret`, a bad name or a `--for` over 24h. guestd
  refuses it with `404 no_such_connector` (exit 8) for a connector the
  pushed set lacks, `404 invalid_scope` (exit 2) for a scope its kind
  lacks, and `409 grant_not_relayed` (exit 1) until a hostd whose `Ping`
  names `connectors` has pinged. A second ask for a connector with an open
  grant question gets that question (one per connector). It waits 2 hours
  without `--timeout`. The close that grants it carries no value; the
  asker then waits up to 60 s for `mcp.json` to show the grant `live`,
  prints `this machine has the CONNECTOR connector until HH:MM` on stderr
  and exits 0, or exits 1 when it does not arrive. A denial is a dismiss:
  exit 5. The api's `no_connector` close is exit 8, its `duplicate` close (another grant question for that connector is open there) exit 7. A guestd that does not echo `grant` predates it, and the
  question is withdrawn at once with exit 1.
- guestd keys each question to the asker's agent process, `pid:starttime`
  of the nearest of the six agents among the asker's ancestors (by
  `/proc/<pid>/stat` comm, or the exe link's name for Gemini CLI's
  `node`), read through SO_PEERCRED; the key never leaves the guest. A
  `prompt` hook closes every open question with the hook's own key, or,
  where either side has none, asked from the hook's window, with reason
  `terminal` (I-690); the asker exits 6.
- `repose-ask --cancel` withdraws the caller's own open questions (the
  same match, `DELETE /ask?agent=&window=&reason=withdrawn`), `--cancel
  ID` one (`DELETE /ask/<id>?reason=withdrawn`, exit 1 when it is not
  open), `--cancel --all` every open one (`DELETE /ask?scope=all`), and
  prints `withdrew N questions`. The askers exit 5.
- guestd closes an open question no asker has polled for 90 seconds
  (reason `asker_gone`); after a guestd restart the 90 seconds count from
  the restart.
- A close made on the guest side (an asker's cancel, a withdrawal, a
  prompt, the orphan sweep, the timeout) goes to hostd as a `Question`
  notify with its state and `reason`, and is announced again on each new
  hostd connection for 10 minutes, beside the open questions; the api
  applies a close only to a pending question.

A caller must be able to tell "I could not ask" from "I asked and have no
answer yet" (I-1406): 1 is the first, 7 the second, and an agent that
reads 7 as 3 proceeds as though the owner declined to answer.

| Exit | Meaning |
|---|---|
| 0 | answered; the answer is on stdout (with `--secret`, the secret is on the machine and nothing is printed) |
| 1 | no question of the caller's is waiting for an answer: guestd did not answer within `--timeout` (at most 2 minutes) and holds none of theirs, or it refused the question, or the asker withdrew it |
| 2 | usage: no question, more than 3 options, a bad `--timeout`, a bad `--secret` name or `--secret` with `--options`, a bad `--grant` name or scope, `--for` over 24h |
| 3 | no answer before the timeout |
| 4 | no notification channel is on for the owner (email off, no ntfy, no working Google Chat webhook) |
| 5 | cancelled: the owner dismissed it, the agent withdrew it, the guest stopped, or the question is gone (the guest rebooted) |
| 6 | the user sent the asking agent a prompt, which closed the question (I-690) |
| 7 | asked, open, and nothing is waiting for it: the asker stopped waiting, because guestd was lost for 2 minutes while it waited or answered the wait with something it could not read. The id is on stderr. The owner may still answer, and guestd closes it 90 seconds after the last poll (`asker_gone`), so a caller that needs the answer asks again and one that no longer wants it withdraws it with `--cancel ID` (I-1406) |
| 8 | `--grant` names a connector this project does not have or may not use (I-1852) |
| 130 | interrupted |

## Triggers (DECISIONS I-1248..I-1262)

A trigger's definitions come from the api: hostd sends the project's
whole set as `SetTriggers` at create, start, restore and on every change,
and guestd keeps them in memory alone, as it keeps secrets' values. A
`RunTrigger` command, or a delivery to the receiver on 9227, starts one
run.

Everything a run keeps is under `/home/dev/.repose/triggers/<name>/`,
dev's, on the volume and not a tmpfs, so a dedupe window and a payload
survive a stop, a reboot and a move to another host:

| Path | What |
|---|---|
| `seen` | one line per dedupe key admitted, `<unix> <key>`, keys older than 24 h dropped on write (I-1254) |
| `fire-payload` | the file `repose triggers fire --payload` writes over SSH, which the runner copies into the run's directory. The one path the api will accept as a `payload_path` |
| `runs/<run_id>/payload` | the event's bytes, at most the 1 MiB body cap |
| `runs/<run_id>/headers.json` | the delivery's headers, a JSON object; never `Repose-Webhook-URL`, which carries the route's token |
| `runs/<run_id>/gate.err` | the gate's last 200 bytes of stderr, when it wrote any. The run's row carries the last line only, so this is where a gate is debugged with `repose triggers fire --dry-run` |

One payload is kept per run the api keeps, so 20 a trigger and 20 MiB at
the body cap, oldest dropped first (I-1262). A snapshot holds them, so a
restore brings a provider's old bodies and their signature headers back
with the volume.

The prompt is **not** here: it is the user's own file,
`.repose/triggers/<name>.md` in the working directory by default, and
`repose triggers add -p TEXT` writes it over SSH like any other file of
theirs.

**A run is keyed by its id.** guestd writes
`/run/repose/triggers/<run_id>` for each run it started — the trigger,
the window, the pid and the started time — the way it keeps its
questions, and rebuilds that set from `tmux list-windows` at start
(I-1256). The window's name is for the user to attach to; the id is what
the machine and the api agree on.

A run's window is `t-<trigger>` in the project's session, and
`t-<trigger>.2` for a second concurrent run: a dot, because a trigger may
be named `apply-2` and `t-apply-2` would otherwise be both that
trigger's window and the second run of `apply`. **`t-` is a reserved
window prefix**, as 9227 is a reserved port: `repose ls` counts a `t-*`
window as a trigger's run, since it draws its AGENTS cell on the laptop
from the api's sample, which carries window names and no run flag. So a
window a user names `t-notes` is counted there as a run, which is what
reserving the prefix means. Inside the machine the registry is the fact,
and `repose say` reads it rather than the name (I-1356).

Its agent is started with the prompt as the agent's own argument (I-780),
and these variables are in its environment beside the project's named
secrets:

| Variable | Value |
|---|---|
| `REPOSE_TRIGGER` | the trigger's name |
| `REPOSE_RUN` | the run's id (UUIDv7) |
| `REPOSE_SOURCE` | `route`, `clock` or `hand` |
| `REPOSE_PAYLOAD` | `runs/<run_id>/payload`, absent when the run has none |
| `REPOSE_PAYLOAD_HEADERS` | `runs/<run_id>/headers.json`, absent for a run with no delivery |

The runner sets these with `tmux new-window -e`, so they are the
window's own: a tmux window inherits the server's environment, not the
environment of the command that ran `tmux`. Every directory under
`~/.repose/triggers` is `dev`-owned, including the folder itself, which
guestd makes at start; guestd is root, so a directory it creates without
chowning it is one `dev` cannot write in or read through.

A gate (`--gate CMD`) runs through `bash -c` as `dev`, in the working
directory, with the same variables, the payload's bytes on stdin, the
project's secrets in its environment, a 10-second timeout and no agent. A
shell is what makes `jq -e '.action == "opened"'` a gate rather than a
quoting exercise.

`t-*` windows are agent windows and are reported as such, with one
exception each way. `repose say` without `--agent` leaves a run out of
the pick while the user has an agent of their own, so a 03:00 run cannot
turn an owner's `say` into `several_agents`; when every agent on the
machine is a run, the one run is the machine's one agent and takes the
message (I-1356). It reads the registry, so a window the user named
`t-notes` is the user's agent. `repose ls`'s AGENTS cell counts `t-*`
windows on their own (`claude: working, 1 trigger run`), so a machine
nobody is attached to does not read as the user's own agent working; it
reads the prefix, which is why the prefix is reserved. Naming a run with
`--agent t-apply` reaches it either way, which is how the owner talks to
one.

## Credentials the CLI syncs into the guest

| Laptop path | Guest path | Owner/mode |
|---|---|---|
| `~/.config/gh/hosts.yml` | `/home/dev/.config/gh/hosts.yml` | dev 0600 |
| `~/.codex/auth.json` | `/home/dev/.codex/auth.json` | dev 0600 |
| `~/.local/share/opencode/auth.json` | `/home/dev/.local/share/opencode/auth.json` | dev 0600 |
| `git config user.name/email` | inside the carried git config below (DECISIONS I-195). The old shape, the two keys written straight into `/home/dev/.gitconfig` with `git config --global`, is what a CLI before I-195 still does, and stays accepted: the first carry removes them from `~/.gitconfig` when they equal the carried values, so they cannot shadow later changes | dev 0644 |
| (when gh travelled or its row is off, whatever the project's remote) | `/home/dev/.gitconfig`: `url.https://github.com/.insteadOf` with the values `git@github.com:` and `ssh://git@github.com/` (each set by value with `--replace-all`, so other values under the key stay), and `credential.https://github.com.helper` and `credential.https://gist.github.com.helper` = `!gh auth git-credential`, so the SSH `origin` guestd sets, and any other github SSH URL, is pushed and fetched over HTTPS with gh's login: the laptop's agent is not forwarded (DECISIONS I-150, I-247). The old shape, only `git@github.com:` and only for a github.com remote, is what a CLI before I-247 writes and stays valid; so is the github.com helper alone, before I-526. Since I-1064 these four keys also go when the gh row is off (`[logins] skip`), whether or not the laptop has a gh login at all, so a machine whose GitHub credential is the `GH_TOKEN` secret reaches an SSH remote too; a CLI before I-1064 writes them only when gh travelled, which leaves such a machine failing on an SSH key it has not got. The base's `/etc/gitconfig` sets both helpers too, by command name, whether or not gh travelled, with `init.defaultBranch=main`, `push.autoSetupRemote=true`, `pull.rebase=false` and git-lfs's `filter.lfs` (DECISIONS I-525..I-527); system scope, so the carried config and `~/.gitconfig` override any of it. At login and at each base switch, dev's user activation runs `repose-gh-helper-cleanup`, which removes from `~/.gitconfig` the helpers for those two hosts whose value is a `/nix/store` path to gh (what `gh auth setup-git` writes), with the empty `helper =` before them | dev 0644 |

When the laptop's gh keeps its token in the system keyring (gh 2.40+),
the `hosts.yml` that travels carries that token as `oauth_token` under
`github.com:`; the laptop's own file is not changed. All of this is one
ssh, before the git steps of the sync.

The Vercel CLI's login is not copied (DECISIONS I-298; a CLI before it
copied `~/Library/Application Support/com.vercel.cli/auth.json` on macOS,
`~/.local/share/com.vercel.cli/auth.json` on Linux, to
`/home/dev/.local/share/com.vercel.cli/auth.json`). When the laptop has
that file, the same ssh sends its SHA-256, never its bytes, and the guest
removes `/home/dev/.local/share/com.vercel.cli/auth.json` only if its
SHA-256 is the same, printing `#warn` once; any other file there (a
`vercel login` made in the guest) is left alone. The creds marker's
version moved to `creds-2` so every guest takes this part once.

A row the laptop's config.toml skips (DECISIONS I-422; `gh`, `codex`,
`opencode` by their labels) is not sent, and for `gh` the `.gitconfig`
lines above are not written. When the laptop has the file, the same ssh
sends the SHA-256 of what would have travelled (for `gh`, `hosts.yml` with
the keyring token written in), never its bytes, and the guest removes its
copy only while its SHA-256 is the same, printing `#warn` once; a login
made in the guest stays. The skip lines are in the creds marker's hash as
`skip <label> <sha>`. With `env` skipped, the sync's apply writes no `.env`
file; when the guest has an earlier `.env` carry (the `env` marker, or a
probe that said `#envmissing`), the apply tar holds `env/rm` (one
`<sha256> <path>` line per laptop file), the guest removes each file whose
SHA-256 matches and prints `#envremoved <n>` and `#envleft <path>` for the
ones that differ, then deletes `~/.repose/env-paths` and the `env` marker.

Never `~/.claude/.credentials.json` (it is the login share's, below),
never `~/.gemini/oauth_creds.json`
(OAuth over SSH is unreliable; Gemini uses `GEMINI_API_KEY` as a named
secret), never SSH private keys.

## Laptop config the CLI carries (DECISIONS I-195..I-198, I-206)

In the same ssh as the credentials on `run`, and from the session helper
beside the attach on `attach`. Each item is applied by its own `sh -e`
and ends by writing its marker; a failed item leaves the guest's previous
state and is named once.

| What | Guest path | Notes |
|---|---|---|
| the laptop's `git config --global --list --includes`, run in the checkout, minus the I-195 denylist and the keys that hold a secret (I-211), plus the checkout's own `user.name`/`user.email` | `/home/dev/.config/git/repose-carried` (dev 0644, replaced whole by rename) | `/home/dev/.gitconfig` starts with `[include] path = ~/.config/git/repose-carried`, added once, so the guest's own keys after it win. Path values missing in the guest and a command not on PATH are removed from the file and named once. The commands checked: `core.pager`, `core.editor`, `sequence.editor`, `interactive.diffFilter`, `diff.external`, `diff.<driver>.textconv`/`.command`, `merge.<driver>.driver`, and `pager.<cmd>` when it is not a boolean (I-195 as amended 2026-10-05). `filter.<x>.*` is not checked: a missing filter fails closed. When `~/.gitconfig` is a symlink (home-manager) nothing is added and the CLI says what to add |
| `core.excludesFile`'s contents | `/home/dev/.config/git/ignore` | git's default excludes file |
| the laptop's zone | `TZ=` in `/etc/repose/env`, tmux global and per-session `TZ` | see "tmux"; on a herdr machine `/etc/repose/env` only (I-508) |
| `config.toml`'s `remote_control` for this project (DECISIONS I-1136) | `/home/dev/.repose/remote-control`, one line, `on` or `off`; then `repose-remote-control`, which opens or closes the `remote-control` window | marker `remote-control`; not sent to a machine with no marker when the switch is off, since that is what such a machine already holds |
| the laptop CLI's version (DECISIONS I-412) | `/home/dev/.repose/cli-version`, one line, as `repose --version` names it | marker `cli-version`; the machine guide tells agents to read it; absent until a CLI with I-412 has run or attached |
| `~/.claude/CLAUDE.md`, `keybindings.json`, `skills/`, `agents/`, `commands/`, `output-styles/`, and the scripts under `~/.claude` that `settings.json` runs (DECISIONS I-196) | the same paths under `/home/dev/.claude/`, copied onto what is there (`cp -R`, modes kept) | one marker per file or directory (`claude-claude-md`, `claude-skills`, `claude-scripts`, ...) |
| `~/.claude/settings.json` | `/home/dev/.claude/settings.json`, merged by `internal/cli/claude_merge.jq` with the base's `jq`: guest file as the base, laptop's on top (without `env`, `apiKeyHelper`, `aws*`/`gcp*`, `otelHeadersHelper`, `forceLoginMethod`, removed on the laptop, I-211) with its home rewritten to `/home/dev`, `permissions.allow/deny/ask` unioned, `repose-hook` entries stripped from both and `/etc/repose/claude-settings.json`'s appended, hooks and `statusLine` whose command does not resolve dropped. Written as `settings.json.tmp`, checked with `jq empty`, the old file kept as `settings.json.repose-prev`, renamed into place. An invalid guest file is left alone | marker `claude-settings` |
| `enabledPlugins` from a marketplace | installed by `~/.repose/claude-plugins.sh` (started with `setsid -f`, reads `~/.repose/claude-plugins.json`) with `claude plugin marketplace add` / `claude plugin install`, reporting through `tmux display-message` | marker `claude-plugins`, written only when every install worked |
| gitignored `.env` / `.env.*` files in the checkout, outside dependency directories, up to 1 MB (DECISIONS I-197; `run` only) | the same relative path under `/home/dev/<slug>/`, dev 0600, mtime kept; a guest file with a newer mtime is kept (`#kept <path>`) | written at the end of the sync's apply script, after the checkout; marker `env` |
| the laptop's global tools and the project's commands (DECISIONS I-221, I-222; `run` only) | `/home/dev/.repose/tools-wanted.json`, then `repose-tools-install plan` (base, `nix/guest/base/tools-carry.nix`) | see "Tools carry"; marker `tools`, written by the installer when a pass over the list ends |
| the laptop's Claude Code MCP servers: `mcpServers` of `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/.claude.json`) and `projects["<main worktree root>"].mcpServers` (DECISIONS I-556) | `/home/dev/.repose/mcp/laptop.json` (dir 0700, file 0600, temp file and rename): `{"version":1,"user":{NAME:server},"projects":{"<checkout, symlinks resolved>":{NAME:server}},"skipped":[{"name","reason"}],"secrets":{SECRET:[NAME,...]}}`. Servers are Claude-shaped with every literal credential replaced by `${SECRET}` on the laptop and `@@REPOSE_CHECKOUT@@` replaced by the checkout's path in the guest; user scope is replaced whole, this checkout's project entry replaced and other checkouts' kept, `secrets` recomputed from every `${NAME}` without a default. No agent file is written: `repose-mcp sync` renders it at each agent start. The reply carries `#mcpleft NAME (reason)`, `#mcpsecret SECRET SERVER,... [laptop]` for a secret without `/run/repose/secrets/SECRET`, `#mcpcmd SERVER BIN`, and `#mcpold` when `repose-mcp` is missing and the laptop carries at least one server | markers `claude-mcp` and `claude-mcp-project`, suffixed `:old` on a base without `repose-mcp` (the CLI treats both as current); `logins.skip = ["mcp"]` sends empty scopes |
| one Claude Code conversation the user named (DECISIONS I-1328; `run --session`, `attach --session`, `sync --session`) | `/home/dev/.claude/projects/<encoded machine cwd>/`: `<id>.jsonl`, and under `<id>/` the laptop's `subagents/`, `tool-results/` and `custom-title.json`; the conversation's `todos/<id>*` under `/home/dev/.claude/todos/`. All 0600. `<encoded machine cwd>` is Claude Code's own name for a directory, every character that is neither a letter nor a digit replaced by `-`. The laptop's checkout, home and encoded directory names are rewritten to the machine's inside every JSON string and in the text files beside it | marker `session-<id>`, the hash of what was written. The probe is its own ssh before the upload: it makes the conversation's folder under the checkout (where the window opens; the sync brings no folder holding nothing it tracks) and prints `#have <bytes>` for the transcript the machine holds, `#mark <hash>`, and `#window <name>` for a tmux window whose `@repose-session` option is this conversation (a resumed window records it, so no second claude starts on one transcript); an unchanged conversation is not sent, and a machine whose copy is longer keeps it. A replaced copy is kept as `<id>.jsonl.repose-prev` |
| markers | `/home/dev/.repose/carry/<item>` | the hash of the laptop input last applied; the probe prints them as `#marker <item> <hash>`, and `#marker tools-notices waiting` while `~/.repose/tools-notices` is non-empty |
| the tool logins' files (DECISIONS I-224) | `/home/dev/.repose/creds-paths`, one expanded path per line | written with marker `creds` after the logins; the probe prints `#credsmissing` when one of them is gone, and the logins are sent again |
| the last completed sync's key (DECISIONS I-224) | `.git/repose-synced-key` in the checkout | hex sha256 of what the laptop sent; emptied before the apply touches the checkout, written at its end; the probe prints `#synckey`, `#head` and `#headref` |
| what the last apply left, per path (DECISIONS I-573) | `.git/repose-synced-paths` in the checkout | NUL-separated: the `HEAD` the apply left, then `<hash>` and `<path>` for each path the laptop's work wrote (a blob hash, `l:<target>` for a symlink, a submodule's `<HEAD> <tree>`, `-` for none, `?` for anything else); rewritten at the end of every apply. A path whose content still matches, under the same `HEAD`, is the last sync's own: the next apply stashes it rather than treating it as the guest's work. A path whose copy the sync kept for the machine (the overlap menu's `m`, DECISIONS I-1100) is left out, so the next sync asks about it again rather than stashing the agent's work as the last sync's own. Read and written only by the sync's own scripts; a missing file means none of the guest's changes is the last sync's |

### Tools carry (DECISIONS I-221, I-222)

`~/.repose/tools-wanted.json`, written by the CLI:
`{"v":1, "hash":"<32 hex>", "items":[{"name", "bins":[...], "manager",
"pkg", "version", "from":"laptop"|"project"}], "node":"<major>",
"ruby":"<x.y>", "java":"<major>"}`.
`manager` is `npm`, `pnpm`, `bun`, `go`, `cargo`, `uv`, `pipx` or absent
(nixpkgs only); `pkg` is the manager's name (the Go package path for
`go`); names, versions and commands are restricted to
`[A-Za-z0-9@/._+-]` by the CLI. `node` is absent when the project pins no
single major. `ruby` and `java` (DECISIONS I-265) are absent when the
project pins none; when present they are already resolved by the CLI to
a version in `nix/guest/base/runtime-versions.json` (the same pinned
series or major, else the oldest newer one, else the newest), so the
guest never picks. A base older than I-265 ignores both keys; the
installer ignores a value that is not digits and dots.

The runtimes and their attributes: `node` → `nodejs_<major>`, `ruby` →
`ruby_<x>_<y>`, `java` → `jdk<major>_headless`. The version found on the
login PATH is `node --version`'s major, `ruby --version`'s `x.y`, and
the major of `java -version`'s quoted version (`1.8.0_x` is 8).

`repose-tools-install plan` (dev, in the carry's ssh, milliseconds):
prints `#installing <name> ...` for the items none of whose `bins` is on
the login PATH and that did not fail before, plus each runtime's
attribute when the guest's version is another and dev's nix profile
comes first on PATH; prints `#warn ...` naming `repose config add
<attribute>` when it does not; writes the missing commands, one per line, to
`$XDG_RUNTIME_DIR/repose-installing`; starts the user unit
`repose-tools-carry` (`--no-block`). A base without the command leaves
the file in place and writes no marker, so the list is sent again after
the base is upgraded.

`repose-tools-carry.service` (user unit of dev, `Nice=10`, idle I/O, also
wanted by `default.target` so a cut-short pass finishes at the next
boot): runs `repose-tools-install run` in a login shell. For each missing
item: the nixpkgs attribute with `bin/<first bin>` (`nix-locate
--minimal --no-group --type x --type s --whole-name --at-root
/bin/<command>`, each line `<attr>.<output>`; the attribute named like the
command first, then one outside a package set, then the shortest; without
nix-locate, the attribute named like the command)
via `nix profile add nixpkgs#<attr>`; else the manager, into the login
PATH (`npm install -g` into `~/.npm-global`, `go install` with
`GOBIN=~/.local/bin`, `cargo install --root ~/.local`, `uv tool install`
for uv and pipx). Each command leaves `repose-installing` when its tool
is done; the file is removed when the pass ends. Output goes to
`~/.repose/tools-install.log` (trimmed at 1 MB); a failure appends
`Could not install <name>: <last output line>` to `~/.repose/tools-notices`,
which the next carry prints as `#warn` lines and deletes, and records the
item in `~/.repose/tools/failed`, so it is not tried again until its
entry changes. Before the items, each runtime step (node, ruby, java)
records the attribute it added in `~/.repose/tools/<runtime>` and
replaces it when the project asks for another version; it removes what it
added, and writes `Could not make <runtime> <version> the guest's
<runtime>: ...` to the notices, when a new login shell does not then
report the version.

## Caches (DECISIONS I-202, I-208)

- Docker: `/etc/docker/daemon.json` `registry-mirrors: ["http://10.63.255.254:5000"]`
  and that address in `insecure-registries`. dockerd falls back to
  Docker Hub when the mirror fails; a login or another registry goes
  direct.
- npm, pnpm, yarn (classic): `repose-npm-registry.service`, a user unit of
  `dev` at boot, appends once to `/home/dev/.npmrc`
  `registry=http://10.63.255.254:4873/` (with a comment line naming
  I-202) when the front answers, and records it in
  `/home/dev/.repose/npm-registry` (`added`). A `~/.npmrc` that already
  sets `registry=` or holds a `registry.npmjs.org` token is never
  changed (`own`). With no answer it changes nothing and tries at the next
  boot. A deleted line stays deleted. A project's own `.npmrc` still
  wins, as `~/.npmrc` is below it for npm and pnpm alike.
  `npm_config_registry` is **not** set: npm lets it beat a project's
  `.npmrc`.

## Memory pressure (DECISIONS I-200, I-576)

guestd owns `oom_score_adj` for `dev`'s processes and re-applies it every
5 s: -800 for the tmux server (`tmux: server`) and for each agent
window's agent process (the shallowest process in the window's tree whose
name or executable is the agent's binary), -800 for the herdr server (the
process named `herdr` in `repose-herdr-server.service` whose parent is
dev's `systemd --user`) and for each process in its tree whose name or
executable is one of the six agents' binaries, the shallowest per
branch (I-505; `node` is left out there, and Gemini CLI runs as `node`
(I-46), so under herdr it gets no -800 until herdr reports a pane's
root pid, I-535), -800 for the keystroke path (I-576: `dev`'s
`sshd-session`, every `tmux: client`, every `herdr` process), -900 for
`dev`'s user manager (`systemd` whose parent is pid 1), and 0 for any
other `dev` process holding a negative value (it inherited the agent's,
the tmux server's or the SSH session's on fork: a dev server an agent
started, a pane's shell, a `repose exec` command). A positive value the
user set is left alone. `dev` cannot lower its own value, which is why
root owns this. When the kernel kills something, guestd's `oom` warning
names it.

One thing guestd does stop, and nothing else (I-1124, which amends
I-200): a **stray browser**. Each minute, a process of dev's named
`chrome-headless`, `chromium`, `chrome` or `headless_shell` whose parent
is none of those, whose cgroup is a `.scope` under dev's
`user-<uid>.slice` or is `repose-herdr-server.service`, whose parent is
pid 1 or dev's user manager, and to whose listening ports no TCP
connection is established, counts as a stray. A process listening on
9225 never does, whatever its cgroup says: that is the agents' browser,
whose own rule is I-1122's. Ten such minutes in a row,
each of them with no SSH session of dev's, no tmux client and every agent
`idle` or `needs_input`, and guestd opens a pidfd, checks the start time
again, sends SIGTERM and SIGKILL ten seconds later. It logs
`stopped a stray browser, whose launcher had exited` with `comm`, `pid`,
`ran_s` and `cpu_s`, and sends no warning: a stray is by definition a
process nobody is using. It reads the fd links only to collect socket
inodes, and keeps no path from them (R5-3).

The units set the rest (I-576, `nix/guest/base/keystroke-path.nix`):
`user@.service` `OOMScoreAdjust=-900`, the user manager's
`DefaultOOMScoreAdjust=0` (upstream gives its units the manager's value
plus 100), `sshd.service` `OOMScoreAdjust=-800` (sshd hands it to each
session it forks), guestd -900 and journald upstream's -250.

The ranking only holds if the cgroup the kill happened in is left alone,
so `dev`'s user manager runs with `DefaultOOMPolicy=continue` (I-697):
systemd's default is to stop that unit, which takes the agent beside the
kill with it. Every cgroup of `dev`'s holds one: a tmux pane is a
`tmux-spawn-*.scope` with the agent and everything it started, herdr's
panes share `repose-herdr-server.service`, a `chromium` runs in a
transient scope of `repose-browser.slice` with its renderers. Both
session units set `OOMPolicy=continue` on themselves as well, and each
logind `session-N.scope` has it by prefix drop-in (`repose exec` and
`repose code` run what they start in the session's own scope; the system
manager's default stays `stop`). MGLRU's
`/sys/kernel/mm/lru_gen/min_ttl_ms` is 1000: the kernel runs its OOM
killer when it cannot keep the pages touched in the last second.

`MemoryLow` (reclaimed last; soft, and only what the cgroup uses):

| cgroup | MemoryLow |
|---|---|
| `system.slice` | 176M |
| `sshd.service` | 16M |
| `guestd.service` | 64M |
| `systemd-journald.service` | 64M |
| `systemd-logind.service` | 16M |
| `dbus-broker.service` | 16M |
| `user.slice`, `user-1000.slice` | 128M |
| each `session-N.scope` | 32M |
| `user@1000.service` | 64M |
| `app.slice` (dev's) | 48M |
| `repose-tmux-session.service` | 48M |

The same values on every size. A slice carries the sum of its protected
children: the kernel caps a child's protection at its parent's.
`repose-herdr-server.service` has none, since its panes share its
cgroup.

## CPU weights (DECISIONS I-494)

Each SSH connection (its sshd and the `tmux attach` client, a logind
`session-N.scope`) and the tmux server (`repose-tmux-session.service` in
`dev`'s user manager) run at `CPUWeight=1000`. Each pane is a
`tmux-spawn-*.scope` of its own at the default 100, so with a build in
every pane holding every vCPU, keystrokes and screen updates still get
the CPU first. Nothing is capped: a weight only matters while the
machine is full. A process that wants to stay out of the way can still
use `nice`.

herdr's panes run in the server's own cgroup, so its unit has no
`CPUWeight`. guestd sets nice -5 on every thread in
`/proc/<herdr server>/task` beside the OOM write, every 5 s, leaving a
thread already at -5 or lower alone (I-505). Panes the server forks
after that inherit the server thread's nice; guestd sets panes' and
agents' nice back to 0 when it finds them below 0, as it does for
`oom_score_adj`.

## Users and privileges

`dev` uid 1000, gid 1000 (group `dev`), groups `wheel docker kvm`, `sudo`
without password, linger enabled (its user manager runs from boot). `root`
has no password and no SSH (`PermitRootLogin no`, `AllowUsers dev`).
`guestd` runs as root. The `virtiofs` mount is owned by root, read-only.
`users.mutableUsers = false`: there is no other account.

## Environment

`TZ` and `REPOSE_PROJECT=<slug>` from `/etc/repose/env`, `LANG=C.UTF-8`,
`EDITOR=nvim` (present), `REPOSE=1` (so scripts can detect they are in a
guest), `COLORTERM=truecolor`, `NPM_CONFIG_PREFIX=/home/dev/.npm-global`
(the nodejs store path is read-only, so `npm i -g` needs a writable
prefix), `PNPM_HOME=/home/dev/.local/share/pnpm`,
`PLAYWRIGHT_BROWSERS_PATH=/home/dev/.cache/ms-playwright` (writable;
`repose-playwright-seed.service` links the base's packaged browser
revisions into it at boot, never over a real directory; until I-228 it
was the read-only store path), `PRISMA_ENGINES_MIRROR=http://127.0.0.1:850`
(I-228), `PKG_CONFIG_PATH` naming openssl, zlib, sqlite and libffi (I-228) and libyaml, libpq, libxml2, libxslt and libmysqlclient, with `pg_config` and `mysql_config` on PATH (I-265),
`PIPX_DEFAULT_PYTHON=/run/current-system/sw/bin/python3` (I-523),
`COREPACK_ENABLE_DOWNLOAD_PROMPT=0` (I-520),
`PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS=1`, `PUPPETEER_SKIP_DOWNLOAD=1`,
`PUPPETEER_EXECUTABLE_PATH` and `CHROME_BIN` (the guest's chromium),
`BROWSER` (a store-path script that prints `Open in your browser: URL`
to stderr and exits 0; I-541; since I-634 it also appends `SECONDS URL`
for each `https://` argument to `~/.cache/repose/open-urls`, which an
attached CLI's session helper renames away, reads and deletes on each
poll, opening the links under two minutes old on the laptop; a base
before I-634 writes no file and a CLI before it reads none).
`GOPATH=/home/dev/go`, `CARGO_HOME=/home/dev/.cargo`,
`RUSTUP_HOME=/home/dev/.rustup`, `BUN_INSTALL=/home/dev/.bun`,
`DENO_INSTALL_ROOT=/home/dev/.deno`,
`COMPOSER_HOME=/home/dev/.config/composer`,
`GEM_HOME=/home/dev/.local/share/gem` (I-227). `PATH` starts with every
package manager's user bin dir, listed in `nix/guest/base/user-bin-dirs.nix`
(`/home/dev/.local/bin`, `/home/dev/.local/share/pnpm/bin` (I-520),
`/home/dev/.local/share/pnpm`,
`/home/dev/.npm-global/bin`, `/home/dev/go/bin`, `/home/dev/.cargo/bin`,
`/home/dev/.bun/bin`, `/home/dev/.deno/bin` and the rest), in login and
non-login shells, tmux windows, and dev's systemd user units (I-227). `python`, `python3` and `python3.12` in
`/run/current-system/sw/bin` are a wrapper that adds nix-ld's library
directory to `LD_LIBRARY_PATH` for manylinux wheels and keeps its own
path as `sys.executable` (I-228). `/bin/bash`, `/usr/bin/bash`,
`/usr/bin/python3`, `/usr/bin/python` and `/usr/bin/perl` link into
`/run/current-system/sw/bin`, and `/etc/ssl/cert.pem` is the CA bundle
(I-521). `DISPLAY=:99` only while the X server
socket `/tmp/.X11-unix/X99` exists (checked at every shell start); it
exists while the agents' browser or the desktop viewer runs (I-246).
The project fragment's `home.sessionVariables` and `home.sessionPath`
(and those a home-manager module it enables sets) reach the same places
as the static values: NixOS `environment.sessionVariables` (a fragment
value over the base's, sessionPath entries first on `PATH`), plus
`/etc/repose/session-vars.sh`, sourced by `/etc/profile.d/repose.sh`, so
every agent wrapper and `repose exec` sets them with shell expansion,
and dev's tmux server and user manager after a switch, with the names
the new configuration dropped unset (`/etc/repose/session-vars.names`,
last pushed set in `/run/repose-session-vars.names`). PAM expands only
`$HOME` and `$USER` in them, so a user unit started at boot sees other
`$NAME` references unexpanded. `PATH`, `BASH_ENV`, `ENV`,
`REPOSE_ENV_GEN` and `REPOSE` as session variables, and a double quote
in a value, fail evaluation with the reason (I-488).
`BASH_ENV=/etc/repose/bash-env.sh` everywhere the static values reach,
and in dev's tmux server and user manager after a base switch, so a
non-interactive bash (each command an agent runs) loads the secrets guestd
wrote after its parent started, and drops a removed one. It sets a
secret the process lacks and replaces or unsets a variable only when the
process holds one of the last 16 values guestd delivered for that name, so
a different value the process or the project's `.envrc` set stays. guestd also sets each secret, the removals and
`REPOSE_ENV_GEN` in dev's tmux global environment on every `WriteSecrets`,
through `tmux source-file -` on stdin (I-475, I-476). A secret named
`BASH_ENV`, `ENV`, `REPOSE_ENV_GEN` or starting `__repose_` is written as
a file and never exported.

## Ports

Anything the user binds on `0.0.0.0` or `127.0.0.1` (or `::`, `::1`)
inside the guest is reachable through `repose open <port>` (SSH `-L`), and
is forwarded automatically while a CLI is attached (DECISIONS I-199), read
with `ss -Hltn` (iproute2, in the base). Platform-owned ports, never
auto-forwarded: 6080, 6081, 5900, 9224, 9225 (I-246), 9226 (I-296), 9227
(I-1250), 9228 (I-1844), and 5353, 5355 (I-215). Nor is the guest end of a reverse forward any laptop
holds (I-1104). Each attached CLI records its forwarded
ports in `/home/dev/.repose/forwards/<id>`; the project session's
`status-right` is set from their union and unset when none is left.

That file's format (I-199, extended by I-1106): line 1 is the guest
ports that CLI forwards to its laptop, space-separated bare numbers,
which is all any reader before I-1106 takes (`tr ' ' '\n' | grep -E
'^[0-9]+$'`). Lines after it name one forward each, fields joined by
colons so that reader steps over them:

```
3000 5173
out:3000:3001
out:5173:5173
in:5037:5037:adb
```

`out:MACHINE:LAPTOP` is a guest port on that laptop. `in:MACHINE:LAPTOP`
is a laptop port lent to the guest (I-1104), with the laptop's process
name after it when its own tools said, cut to `[A-Za-z0-9._-]`. An entry
is re-stamped every 20 s and ignored after 60 s. Both shapes are read
for one release. `repose status` reads the same file for its `on your
laptop` marks and its `laptop` row.

A reverse forward's listener is the guest's sshd, on `127.0.0.1` and
`::1` only: `GatewayPorts no` (`nix/guest/base/ssh.nix`) keeps it off
every other address whatever the client asks for, and the client asks
for one address per request, so both loopbacks take two requests.

Nothing is exposed otherwise. The desktop listens only on `127.0.0.1`: the viewer on 6080 (the
socket-activated entry point), websockify on 6081, Xvnc's VNC on 5900 (up
whenever the display is); the agents' browser's DevTools on 9224
(`repose-browser.socket`, the entry point) and 9225 (Chromium behind it);
9226 is where the guest's sshd listens for the reverse forward of `repose
browser bridge` (I-296), and while that bridge is on, 9224 is
`repose-browser-bridge.socket`, whose proxy goes to 9226 instead of 9225.
9227 is guestd's trigger receiver (I-1250), on `127.0.0.1` and `::1`
only. The edge's delivery for a trigger's route opens a `direct-tcpip`
channel to it exactly as it does for a user's own port, and asks for
`POST /t/<trigger>`; anything else on that port is 404. A payload's bytes
are written to the run's directory below and never logged.

9228 is guestd's connector listener (I-1844), bound on `127.0.0.1` and
`::1`, each retried every 5 s until it binds: `/<name>/<path>` for each
connector in the pushed set. A request from a web page is 403 first: a
Host that is not `127.0.0.1`, `localhost` or `::1` (DNS rebinding), an
`Origin` that is not loopback, or a `Sec-Fetch-Site` other than
`same-origin` or `none`; the agents drive a browser on this loopback. A path with
`/.well-known/oauth-protected-resource`,
`/.well-known/oauth-authorization-server` or
`/.well-known/openid-configuration` in it, or `/register`, `/authorize` or
`/token` at the connector's root, answers 404 before anything else
(I-1850). Without a live, unexpired grant it answers
`{"error", "message"}` (403 `no_grant`, `grant_pending`, `grant_ended`,
`not_on_this_host`; 502 `connector_broken`) and sends nothing. A relayed
connector (a `relay` transport, or a local server of a relayed kind:
Grafana) goes to hostd over vsock CID 2 port 5300 as `/r/<connector
id>/<path>` with `Repose-Sealed` from `<name>/sealed` and
`Repose-Connector: <name>`, one request per
connection, retried once a second for 10 s, then 502 `proxy_unreachable`.
A direct connector goes from the guest's own egress to `direct_origin`
with `direct_header: direct_format % token`, following no redirect. The
caller's `Authorization`, `Cookie`, `Proxy-*` and `Repose-*` headers are
dropped first. No answer passes a 401 or a `WWW-Authenticate`: an upstream
401 is 502 `connector_broken`, and on a direct connector guestd also sends
`ConnectorAuthFailed` once per token. A local server that talks to its
provider itself (AWS) has no path there (404). Log lines carry the
connector id, kind, outcome, status and duration, never the path.

`repose-prisma-engines.socket` listens on `127.0.0.1:850` (under 1024, so
never forwarded) and answers every GET with a redirect to
binaries.prisma.sh, a `linux-nixos` engine path rewritten to
`debian-openssl-3.0.x` (I-228).

## Desktop (DECISIONS I-33, I-246, I-292)

The display: `repose-xvnc.service`, TigerVNC's Xvnc as X display `:99`
and the VNC server on 127.0.0.1:5900 in one process (`-geometry 1440x900`
until a viewer asks for another size, `-AcceptSetDesktopSize`,
`-SecurityTypes VncAuth -PasswordFile /run/repose/desktop/vnc-passwd`,
`-AlwaysShared`, `-FrameRate 60`, `-ac -nolisten tcp -noreset`), and
`repose-openbox.service` (every window maximised, undecorated, so the
browser follows the screen's size), both `StopWhenUnneeded`, so they run
exactly while one of their two users does. Xvnc's `ExecStartPre` writes
the password once per boot (`vnc-password`, `vnc-passwd`) when the files
are missing; a later start keeps them.

The agents' browser: `repose-browser.service`, headed Chromium on `:99` as
dev, profile `/home/dev/.local/share/repose/browser`, DevTools on
127.0.0.1:9225, in the system slice `repose-browser.slice`, `OOMPolicy=continue`.
`repose-browser.socket` on 127.0.0.1:9224 starts `repose-browser-proxy.service`
(systemd-socket-proxyd to 9225, `--exit-idle-time=10s`), which pulls in the
browser and the display on the first connection and stamps `last-cdp` from
its `ExecStartPre`. It exits ten seconds after its last connection closes,
so the next request starts it and stamps again (I-1122). Both platform MCP
servers attach there. A browser that exits or is killed takes the proxy with
it (`BindsTo`); the socket starts both again on the next connection, with
the tabs the profile's `session.restore_on_startup` names.

The viewer: `repose-novnc.service` (websockify on 127.0.0.1:6081 to 5900,
`--web /run/repose/desktop/web --file-only`, serving the page repose ships
from `nix/guest/base/desktop/viewer/`; it wants the browser, so the
desktop always shows it, and `repose-vncconfig.service`, `vncconfig
-nowin`, the clipboard helper), and `repose-novnc.socket` on
127.0.0.1:6080 whose proxy service pulls the chain in on the first
connection. `GET /healthz` on 6080 answers `repose desktop viewer ok`;
the CLI probes it to tell a live forward from a dead one. `GET /` is the
viewer page; stock noVNC's `vnc.html` is not served.

`repose-desktop-idle-check.timer` runs every minute. After 30 minutes
without a client on 6081 or 5900 it starts `repose-desktop-idle.service`,
which stops the viewer (`systemctl start repose-desktop-idle` stops it
now). It stops the browser once `last-client` and `last-cdp` are both older
than the browser's threshold: 600 seconds when `last-agent-working` is 600
seconds old or older or absent, 1800 otherwise (I-1122).
The MCP servers and any Chromium the user starts run in the user slice
`repose-browser.slice`: `repose-browser-scope`, the wrapper on `PATH`,
re-execs them in a transient scope there. Chromium does not stay in it:
as soon as it can reach dev's user bus it moves its own process group
into `app-org.chromium.Chromium-<pid>.scope` under
`user@<uid>.service/app.slice`, whatever unit or scope it was started in
(measured, I-1124). Both slices have `MemoryMax` 1.5 GB small, 3 GB
large, 6 GB xl.

## `repose-guest-profile`

The script the CLI's `open`, `sync` and the hooks rely on:

- `repose-guest-profile` prints `{project_id, slug, name, dir, tz, class,
  base_version, desktop: {running, display, novnc_port, password_file}}`;
  `desktop.running` is the viewer (`repose-novnc.service`), not the
  display, which may be up for the agents' browser alone (I-246).
- `repose-guest-profile desktop start` starts the viewer and the agents'
  browser and prints the boot's password (the same at every start until
  a reboot, I-292); `desktop stop` stops the viewer; `desktop status`
  prints `running` or `stopped`.

## Runner contract (hostd ⇄ `mkGuestRunner`, DECISIONS I-34)

`nix/flake.nix` exposes `lib.mkGuestRunner { fragmentModule, class,
baseVersion, ... }`, which evaluates the base plus home-manager plus the
fragment for Cloud Hypervisor and returns a package with:

| Path | What |
|---|---|
| `bin/run` | starts cloud-hypervisor for one guest; every per-guest value is an argument |
| `bin/virtiofsd` | starts virtiofsd for the store share with the flags the guest expects |
| `bin/shutdown <api socket>` | presses the virtual power button through the CH API |
| `share/repose/system` | the NixOS toplevel (`system_closure`); `kernel` and `initrd` inside it are what `kernel_changed` compares |
| `share/repose/kernel`, `initrd`, `cmdline`, `base-version`, `class` | what `bin/run` boots, for inspection |

`bin/run --guest-id ID --ip A --gateway A --cid N --volume DEV --tap NAME
--mac MAC [--netmask M] [--vcpu N] [--mem MiB] [--hostname NAME]
[--state-dir DIR] [--api-socket P] [--serial tty|socket|PATH]
[--virtiofs-socket P] [--vsock-socket P] [--extra-cmdline "..."] [-- CH
args...]`. Defaults under `--state-dir` (`/var/lib/repose/guests/<id>`):
`ch.sock` (API), `console.sock` (serial), `virtiofsd.sock` (store share,
must be listening before start), `vsock.sock`. The vsock socket is a unix
socket speaking Cloud Hypervisor's handshake: connect, write `CONNECT
5000\n`, read `OK <port>\n`, then the stream is guestd's. The tap must
exist with `vnet_hdr` (`ip tuntap add NAME mode tap user hostd vnet_hdr`);
the runner uses one queue pair. Memory is `shared=on` (virtio-fs needs it);
the volume is opened `direct=on` (O_DIRECT, DECISIONS I-230).
The kernel line gets `ip=<ip>::<gateway>:<netmask>:<hostname>:eth0:off`,
which the guest turns into its static network configuration, and
`systemd.hostname=<hostname>`, which systemd applies over the closure's
`/etc/hostname` (`repose-guest`). hostd renders the same line with the
project slug as `<hostname>` when the slug is a DNS label, and leaves the
name field empty and `systemd.hostname=` out otherwise, so the guest keeps
`repose-guest` (DECISIONS I-550).

## The Claude login share (DECISIONS I-278)

`repose-claude-auth.service` (oneshot, before `systemd-user-sessions` and
`user@1000`) mounts the virtio-fs tag `claude-auth` at
`/run/repose/claude-auth` (`nosuid,nodev,noexec`), creates
`/run/repose/claude-auth/.credentials.json` and
`/home/dev/.claude/.credentials.json` empty, as `dev`, mode 0600, when
missing, and bind-mounts the first over the second. The share appears
owned by `dev`: the host maps uid and gid 1000 to its own account. Nothing
else under `~/.claude` is shared. With no tag (a guest with no user id, an
older hostd, a share that failed to start) the unit logs "no Claude login
share on this host" and exits 0, and the file stays the guest's own. A
symlink at `~/.claude/.credentials.json` is left alone and not shared.
Re-running the unit changes nothing.

A bind pins the file it was made from. guestd (Ubuntu base, where the
unit's script is `/usr/local/libexec/repose/repose-claude-auth`) compares
the two every 15 s with `stat`, never opening either (DECISIONS I-1780):
when `~/.claude/.credentials.json` is on the share's filesystem but is
another inode than the share's file, or a deleted one (the share's file
was replaced by rename), it mounts the share's file beneath the stale
bind (`open_tree` and `move_mount` beneath, Linux 6.5) and then detaches
the stale one, under `/run/repose/claude-auth-rebind.lock`, so the login
path is never unmounted; logged `auth_share` "login file bound again" with
`reason` `replaced` (another inode) or `deleted` (the same inode, no
links). A failed or still-stale swap waits 10 minutes before the next
try; a kernel older than 6.5 (by its release) is logged once and left
for the next restart. `/usr/local/libexec/repose/
repose-auth-rebind` (`guestd auth-rebind`) makes the same swap for
hostd's rebind after a restore on a Mac (I-1666); it exits 3 when the
login path does not resolve or does not exist, and hostd then binds the
old way.

`repose-agent-setup claude` sets `hasCompletedOnboarding: true` in
`~/.claude.json` when `~/.claude/.credentials.json` is a mount point and
the key is absent, since Claude Code's first-run onboarding asks for a
login method even when the shared file holds one. On the Ubuntu base it
also sets `projects["<dir>"].hasTrustDialogAccepted: true` there when
that key is absent (I-1782), under Claude Code's lock, for the home and
for the checkout (`repose-checkout`); `repose-agent-setup claude-trust
DIR`, which `repose-tmux-session` runs once the checkout exists, does the
same for DIR. `<dir>` is the root of the git repository the folder is
in, else the folder: Claude Code walks up for trust only as far as a git
root, so the home's trust covers its plain subfolders and not a
repository under it (measured on 2.1.330). The user's own value, false
included, is kept.


## The erofs guest (DECISIONS I-1466, I-1468, I-1470)

A guest with no Nix: Ubuntu 24.04 built from `images/guest/Dockerfile`,
for `amd64` and `arm64`. Every section above holds for it unless this one
says otherwise; the paths, units and scripts are the same names, ported
from `nix/guest/base/` into `images/guest/rootfs/`. Until the NixOS guest
is retired both exist, and a project is one or the other.

### The bundle

One per architecture, built together from one kernel package so
`/lib/modules/<uname -r>` in the erofs is that kernel's own
(`images/guest/build.sh`):

| File | What |
|---|---|
| `vmlinuz` | Ubuntu's kernel: the bzImage on amd64; on arm64 the plain, uncompressed `Image`, the only arm64 form Cloud Hypervisor boots (Ubuntu's 6.8 `vmlinuz` is that Image gzipped; a later kernel's EFI zboot wrapper is unwrapped the same way) |
| `initramfs.img` | gzip cpio: static BusyBox, `/init` (`images/guest/initramfs/init`), and the modules among `virtio_pci`, `virtio_blk`, `erofs`, `ext4`, `overlay` the kernel does not build in, decompressed, with their load order in `/modules` |
| `rootfs.erofs` | the root, `mkfs.erofs -zlz4hc,9`, attached read-only as `/dev/vda` |
| `manifest.json` | `{version, arch, kernel_version, git_sha, files: {NAME: {sha256, size, parts?}}}` for the three files above; `sha256` and `size` are the whole file's, and `parts` (`[{name, sha256, size}]`, in order) is there when the file is published in parts |
| `SHA256SUMS` | `sha256sum` lines for what is published: each file, or its parts in its place, then `manifest.json` |

A file larger than 1900 MiB (the amd64 `rootfs.erofs`) is published as
`<name>.part0`, `<name>.part1`, ..., each at most 1900 MiB, which
concatenated in order are the file byte for byte (DECISIONS I-1504,
I-1506). `build.sh` keeps the whole file beside its parts on disk.

The GitHub release `guest-<version>` (never marked latest) carries both
architectures as `amd64-vmlinuz`, `amd64-initramfs.img`,
`amd64-rootfs.erofs` (or its parts, `amd64-rootfs.erofs.part0`, ...),
`amd64-manifest.json` and the same with `arm64-`, plus one `SHA256SUMS`
listing every asset under those names. On disk
(`out/<version>/<arch>/`) the files keep the plain names above, with a
per-architecture `SHA256SUMS`; the workflow renames them at upload. `<version>` is `YYYY.MM.DD.N`, the
string `/etc/repose/base-version` holds.

The runner boots it as Cloud Hypervisor's `--kernel vmlinuz --initramfs
initramfs.img --disk path=rootfs.erofs,readonly=on --disk
path=<thin volume>,id=vdb`: the erofs is the first disk (`/dev/vda`), the
volume the second (`/dev/vdb`, ext4, formatted by hostd), so a resize
names `vdb`. The command line has no `init=`; the initramfs hands over to
`/sbin/init` (systemd). `repose.init=PATH` replaces it, and
`repose.shell` gives a shell where the init would fail, for debugging.

### The volume's layout

hostd formats the volume as an empty ext4; the initramfs creates what is
missing at each boot, so the first boot of a new volume and every later
one run the same code:

| Path on `/dev/vdb` | What |
|---|---|
| `/.base-version` | the base version the volume last booted, written by the initramfs before it hands over |
| `/.base-rotating` | the base a rotation of the upper is for, present from before the upper moves until the new upper exists; a boot that finds it finishes that rotation instead of starting one |
| `/.base-upgraded` | `<old> <new>`: written when the initramfs rotated the upper for a new base; guestd removes it once it has replayed the project's configuration |
| `/apt-manual.list` | written in the guest, see "What differs from the NixOS guest" |
| `/home-dev/` | `/home/dev`, a bind mount; seeded from the base's `/etc/skel` (uid 1000) the first time |
| `/docker/` | `/var/lib/docker`, a bind mount, so Docker's `overlay2` runs on ext4 |
| `/services/` | `/var/lib/repose/services`, a bind mount: the data of the project's services |
| `/etc-persist/machine-id` | `/etc/machine-id`, a file bind mount; 32 hex digits made once from `/proc/sys/kernel/random/uuid` |
| `/overlay/upper/`, `/overlay/work/` | the overlayfs over the erofs that is `/`: what `apt-get` installs and every other change outside the four paths above |
| `/overlay/upper.prev/` | the upper before the last base change, kept until the next one replaces it |
| `/tmp-old/` | what a boot set aside, one `<uuid>/` directory a boot: the last boot's `/tmp` (`upper-tmp`), and on a base change the old `upper.prev`; `repose-tmp-purge.timer` empties it a minute after the boot, and `repose-tmp-purge.path` at once when it holds an `upper.prev` |

When `/.base-version` exists and differs from the erofs's
`/etc/repose/base-version`, the initramfs writes `/.base-rotating`,
renames `overlay/upper.prev` into `tmp-old`, renames `overlay/upper` to
`overlay/upper.prev`, writes `/.base-upgraded` and `/.base-version`,
makes `overlay/upper` and `overlay/work` empty and removes
`/.base-rotating`, before the overlay is mounted. A boot that ends
anywhere in that sequence is finished by the next one: with
`/.base-rotating` naming this base, a missing `overlay/upper` means it
already moved. The four bind-mounted paths are never touched by it. At
every boot it then renames `overlay/upper/tmp` and `overlay/upper.prev/tmp`
(and the `var/lib/repose/tmp-old` of bases before I-1866) into `tmp-old`
(mode 0700), so `/tmp` starts empty without a boot waiting on its size:
each is one rename on the volume, where the same rename inside the booted
root crosses the overlay and becomes a copy. `/.base-version` is written
only when it changes, so a boot of the same base on a full volume writes
nothing and still starts (DECISIONS I-417, I-1866).

### Mounts in the guest

| Mount point | What |
|---|---|
| `/` | overlay: `lowerdir` the erofs, `upperdir` and `workdir` on the volume (its options name `/mnt/ro` and `/mnt/rw`, the paths the initramfs mounted them at before it moved them) |
| `/run/repose/rw` | the volume, ext4 `rw,noatime,discard`. Its block device is `/dev/vdb`: `resize2fs` and `statfs` for disk use name it or this path, and a snapshot's `fsfreeze -f` freezes this path (`/` is overlayfs, which cannot be frozen) |
| `/run/repose/ro` | the erofs, read-only |
| `/home/dev`, `/var/lib/docker`, `/var/lib/repose/services`, `/etc/machine-id` | bind mounts from the volume, as above |

`/run` is a tmpfs the initramfs mounts before `switch_root`; systemd keeps
it. `fstrim.timer` (daily) and `repose-trim-on-stop.service` trim
`/run/repose/rw`.

### What differs from the NixOS guest

- Platform commands are in `/usr/local/bin`, their helpers in
  `/usr/local/libexec/repose`. `/run/current-system/sw/bin` holds a link
  to every command in `/usr/local/bin`, `/usr/bin` and `/usr/sbin`, so a
  path or a PATH written for a NixOS guest resolves (for one release;
  DECISIONS I-1466).
- `/run/repose/rw/apt-manual.list` lists, one a line and sorted, the
  packages apt marks manual that the base did not install; an apt hook
  rewrites it whole after every dpkg run, and guestd reads it to replay
  them after a base change.
- `sshd` is Ubuntu's `ssh.service` (`sshd.service` is its alias), started
  as a service; `ssh.socket` is masked.
- The agents live in `/opt/repose/<agent>`, wrapped by
  `/usr/local/bin/<agent>` as "Agent wrappers" says. Chromium is
  Playwright's, under `/opt/ms-playwright`, seeded into
  `~/.cache/ms-playwright` at boot; `chromium` on PATH runs it in the
  user's browser slice.
- The static environment is `/etc/repose/session.env`, read by PAM
  (`/etc/environment`), dev's user manager (`/etc/environment.d`) and
  `/etc/profile.d/repose.sh`.
- There is no Nix: no `/nix`, no `RegisterPaths`, no
  `repose-paths.service`, no home-manager, no `repose-store-gc`; a
  flake's dev shell is not loaded (`.envrc` is). A missing command names
  its apt package (Ubuntu's command-not-found).
- The machine guide is `/etc/repose/AGENTS.md`, rendered from
  `images/guest/agent-guide.md` (DECISIONS I-1758). Every other name is a
  link to it: `/etc/claude-code/CLAUDE.md` (Claude Code's managed memory,
  which has no AGENTS.md form), `/etc/repose/gemini-extension/AGENTS.md`
  (the extension's `contextFileName` is `AGENTS.md`; there is no
  `GEMINI.md`), and `/etc/repose/agent-guide.md` (for one release, for what
  still names it). `/etc/opencode/opencode.json` `instructions` and
  `/etc/repose/pi-extension.js` read `/etc/repose/AGENTS.md`, as does
  the Antigravity plugin's `rules/AGENTS.md` link (I-1760); Codex's
  `developer_instructions` is rendered from it, since that layer takes a
  string.
