# Agents

Six coding agents ship in every guest: Claude Code, opencode, Codex CLI,
Gemini CLI, Antigravity CLI (on the Ubuntu base, I-1762), and pi. The platform wraps each so it reports to the notification
system and lands in the right tmux window; otherwise they are the upstream
binaries, unmodified.

## What the user sees

```
$ repose run -p "write tests for the payment module"
...
Starting claude...          (then attaches to the tmux window todo-app:claude)
```

First use of Claude in a guest with no credentials:

```
$ repose run -p "write tests for the payment module"
Claude Code is not logged in on todo-app. Log in in the window that opens; your prompt is typed after the login.
```

Setting the headless fallback:

```
$ claude setup-token                       # on the laptop
$ repose secrets set CLAUDE_CODE_OAUTH_TOKEN
Value for CLAUDE_CODE_OAUTH_TOKEN: ****************************************
Set CLAUDE_CODE_OAUTH_TOKEN (pushed to running guest)
```

Picking a default for projects created from now on, in
`~/.config/repose/config.toml` on the laptop:

```toml
default_agent = "codex"
```

A trigger's run starts one of the same five, with the prompt on the
agent's own command line (I-780, I-1256); `features/triggers.md` has
that path. An unattended run is proven for Claude Code, whose guest
settings carry `bypassPermissions` (I-250); another agent may stop at
its first permission prompt, and `repose triggers add --agent` says so
once.

A project keeps the default it was created with; `repose run --agent NAME`
picks another for one prompt.

An agent something else started on the machine, with no terminal repose
can see, is still an agent (DECISIONS I-1676, ENG-255). Claude Desktop's
"Open in Claude" session is the first: its hooks reach guestd from a
process outside tmux, guestd's agent registry keys it by `pid:starttime`,
and the dashboard's Agents card, `repose status` and `repose ps` list it
with `no terminal` where the window goes:

```
$ repose status todo-app
...
agents     claude (no terminal) working
```

It counts for the stop question and the rest rule as a window's agent
does, and its process is OOM-protected. `attach -w` refuses it with a
sentence that says where it runs. `repose say` posts to it through Claude
Code's own per-session inbox when it is a Claude Code whose hooks gave the
socket, named by its `agent_id` or by `claude`, and refuses any other with
that sentence (DECISIONS I-1766); the machines set `crossSessionInbound:
"accept"` where the user's settings say nothing, so the message is not
held. On the dashboard two such agents of one name read with when each
process started, `claude (started 09:12)`, and one whose machine holds no
inbox for it is not offered in **To** (DECISIONS I-1784). The model and its
later stages are in `docs/proposals/2026-11-26-agent-model.md`.

## The five agents

| Agent | Binary | Window | How it reports | Login in guest |
|---|---|---|---|---|
| Claude Code | `claude` | `claude` | `Notification`, `Stop`, `UserPromptSubmit`, `SessionStart` and `SessionEnd` hooks in `~/.claude/settings.json` run `repose-hook`: prompt, finished, needs input, and an agent outside tmux entering and leaving the registry (I-1676) | `claude` prints a paste code over SSH; or `CLAUDE_CODE_OAUTH_TOKEN` named secret |
| opencode | `opencode` | `opencode` | plugin `~/.config/opencode/plugins/repose.js` (version 2, the machine's, and version 1 for a reader who kept one: I-481, I-1050) sends prompt (V2 `session.execution.started`; V1 `chat.message`, I-690), finished (V2 `session.execution.succeeded`; V1 `session.idle`), needs input (`permission.asked`), error (V2 `session.execution.failed`; V1 `session.error`) | `~/.local/share/opencode/auth.json` synced from the laptop; version 2 keeps its own logins in `~/.local/share/opencode/opencode.db`, so whether a copied `auth.json` still reaches it is the live check on I-1050 |
| Codex CLI | `codex` | `codex` | `notify = ["repose-hook"]` in `~/.codex/config.toml`: finished; a `UserPromptSubmit` hook in `/etc/codex/config.toml` (I-690): prompt | `~/.codex/auth.json` synced from the laptop |
| Gemini CLI | `gemini` | `gemini` | `BeforeAgent` and `AfterAgent` hooks in the platform extension's `hooks/hooks.json` (I-690): prompt, finished; the tmux pane-idle heuristic until the first hook, or herdr's own detection on a herdr project (I-504) | `GEMINI_API_KEY` named secret, or log in on the machine |
| Antigravity CLI | `agy` | `agy` | `PreInvocation` (the first of a turn) and `Stop` (with `fullyIdle`) hooks in the platform plugin's `hooks.json` (I-1762): prompt, finished; the tmux pane-idle heuristic until the first hook | sign in by running `agy` on the machine |
| pi | `pi` | `pi` | the platform pi extension's `input` and `agent_end` handlers (I-690): prompt, finished; the tmux pane-idle heuristic until the first hook, or herdr's own detection on a herdr project (I-504) | provider API key as a named secret |

`repose-agent-setup` (`nix/overlay/agents/agent-setup.nix`) writes these
entries each time the agent starts. It adds its entry only when none running
`repose-hook` is there and never removes the user's. Claude Code also starts
in `bypassPermissions` mode (below, DECISIONS I-250). The
payload each agent sends is recorded as a fixture under
`internal/guestd/hooks/testdata/<agent>/`, one file per shape, so a change in
an agent's payload shows up as a failing test rather than as a notification
that stops arriving. gemini and pi have a README there naming how their
hooks were checked. For an agent that has sent no hook yet (a gemini or
pi whose extension the user replaced), guestd watches the pane: an agent window whose
pane has produced no output for 90 seconds and whose foreground process is
the agent itself is reported `idle`, which becomes a `completed` event once,
until the pane produces output again. That heuristic is named as such in the
notification (`claude finished` versus `gemini went idle`), so the user
knows what they are being told.

## Wrappers

Each binary is wrapped by `nix/overlay/agents/wrap.nix` to:

1. Run `repose-agent-setup`, which writes its hook configuration so completion and needs-input
   events go to `repose-hook`, which POSTs to `/run/repose/hooks.sock`.
   The patch is idempotent and preserves the user's other hooks.
   Inside a herdr pane (`HERDR_ENV=1`) it also installs herdr's own
   integration for claude, codex, opencode and pi with the base's herdr
   when `herdr integration status` does not list it as current, so herdr
   sees the agent's state and resumes it after a restart (DECISIONS
   I-501). herdr has no integration for gemini.
   On the Ubuntu base it runs once per boot (at login for claude, opencode,
   gemini and antigravity; at the first start for the others) and again
   at the first start after a file it reads changed: the carry's
   settings and MCP list, a secret, the checkout, the remote-control
   switch (DECISIONS I-1892). A start with nothing changed runs no
   setup.
2. Export `TERM=tmux-256color` (inside tmux) and `COLORTERM=truecolor` so
   the TUIs render, `REPOSE_HOOK_AGENT` for `repose-hook`, and
   `HERDR_AGENT` with the agent's name, which herdr reads to detect the
   agent whatever its `argv0` and tmux ignores.
3. Exec the real binary with all arguments.

`repose-hook` always exits 0. A hook that fails must never block an agent,
since a blocked agent sits idle all night and nobody is told.

## Claude Code starts without permission prompts (DECISIONS I-250)

The guest's baseline `~/.claude/settings.json` (from
`/etc/repose/claude-settings.json`) carries
`permissions.defaultMode: "bypassPermissions"` and
`skipDangerousModePermissionPrompt: true`, so Claude Code in a guest runs
commands and edits without asking and shows no warning dialog, including
in `repose run`. The guest is the blast radius and a
snapshot restores it; `dev` is not root, which bypass mode requires.

- The Claude wrapper's setup adds both keys to an existing file only when
  it has no `permissions.defaultMode`; a value the user set, in the guest
  or carried from the laptop by the I-196 merge (laptop on top), is never
  changed. Opting out is setting another `defaultMode`; deleting the key
  brings the default back at the next start.
- These are user settings, never managed settings
  (`/etc/claude-code/managed-settings.json`), which would outrank the user.
- The same file carries `tui: "fullscreen"`, added where the user's file
  has no `tui` (I-425), so Claude Code draws in the alternate screen of
  its tmux pane from a machine's first start. Without it, the renderer
  follows a server-side flag a new machine has not cached yet. A user's
  `"default"`, from the guest or the laptop, is kept.
- Deny rules, explicit ask rules and removals of critical paths still
  prompt or block in this mode (Claude Code's own rules).
- Codex starts the same way from `/etc/codex/config.toml`, its lowest
  config layer: `approval_policy = "never"`, `sandbox_mode =
  "danger-full-access"`, `check_for_update_on_startup = false` (I-546). A
  key in `~/.codex/config.toml` wins; the user docs say to set both of the
  first two to opt out.
- Antigravity CLI starts at `"toolPermission": "always-proceed"`, written
  into `~/.gemini/antigravity-cli/settings.json` only when the file has no
  `toolPermission` (I-1762). Without it agy asks before every command, and
  `agy -p` denies one it cannot ask about.
- opencode, Gemini CLI and pi keep their own defaults.

## The machine guide (DECISIONS I-243)

Every agent is told what the machine offers: that the laptop is out of
reach, that its servers' ports reach the laptop's `localhost` while the user
is attached, how to install a tool now and how the user keeps it, Docker and
databases, secrets (and never to print them), the browser, how to reach the
user, git over HTTPS, and the limits. The one source is
`nix/guest/base/agent-guide.md`; `nix/guest/base/agent-guide.nix` renders it
(comments dropped, a `needs: CMD` line kept only when the guest has `CMD`)
and installs it where each agent reads global instructions without touching
a file the user owns:

| Agent | Where | Mechanism |
|---|---|---|
| Claude Code | `/etc/claude-code/CLAUDE.md` | managed memory, loaded before the user's `~/.claude/CLAUDE.md` |
| Codex | `/etc/codex/config.toml` `developer_instructions` | system config layer; a user-level `developer_instructions` replaces it |
| opencode | `/etc/opencode/opencode.json` `instructions` | managed config dir; `instructions` arrays are unioned with the user's |
| Gemini CLI | `~/.gemini/extensions/repose-machine-guide` → `/etc/repose/gemini-extension` | extension context file, linked by the wrapper; no system-level context exists and `@` imports outside the workspace are refused |
| pi | `~/.pi/agent/extensions/repose-machine-guide.js` → `/etc/repose/pi-extension.js` | extension adding a system prompt section, linked by the wrapper |

On the Ubuntu base the source is `images/guest/agent-guide.md`, rendered
by `images/guest/scripts/configure.sh` to `/etc/repose/AGENTS.md`, and each
place above is a link to that file or reads it; Codex's string is rendered
from it (I-1758). Antigravity CLI (`agy`) reads neither a Gemini CLI
extension nor a system file; it gets the guide as
an always-on rule of the plugin `/etc/repose/antigravity-plugin`, linked at
`~/.gemini/config/plugins/repose` (I-1760).

The user's `CLAUDE.md`, `AGENTS.md` and `GEMINI.md` are never edited, and
the carried `~/.claude/CLAUDE.md` (I-196) stays the user's. A new guest
capability updates the guide in the same commit; `internal/cli/agent_guide_test.go`
fails when a section of the machine, agents or limits page has no guide
line, and the `guest-agent-guide` VM test checks every agent sends it.

## Versions

Agents come from the platform overlay (`nix/overlay/agents/`), which
repackages upstream binary releases and is bumped by a scheduled job that
opens a pull request with the version diff. Users see the version in `repose
status --verbose` and in the base changelog. nixpkgs is the fallback only;
it lags Claude Code by weeks and Gemini CLI by months (DECISIONS R3-19).

## Claude login and the policy behind it

Anthropic's terms for hosted use of Claude Code require the binary to be
unmodified and every user to authenticate with their own credentials; third
party reuse of subscription OAuth is forbidden. So:

- The platform never reads, proxies, or copies Claude credentials.
  `~/.claude/.credentials.json` is not in the synced-files list and a test
  asserts it never appears in a tar stream. Copied refresh tokens also do
  not refresh, so copying would break within hours anyway.
- The default path is logging in inside a guest, once per user. The first
  `run` with agent `claude` and no credentials (an empty or missing
  `~/.claude/.credentials.json`) starts `claude` in the agent window; it
  prints a URL and expects a code pasted back. That keeps every feature,
  including Remote Control, which is the "check on it from my phone"
  feature this product wants.
- The file Claude Code writes is the user's login share: one file per user
  on the host, bind-mounted into every guest of that user, so one `/login`
  signs in every project of that user on that host, and a refresh in one
  guest is seen by the others (DECISIONS I-278; how Claude Code writes it,
  and why a bind mount of the one file rather than a symlink or the whole
  `~/.claude`, is in the decision). repose creates and mounts the file and
  never opens it. The share is per host, so a user with machines on two
  hosts logs in once on each, and a moved machine lands on a host where the
  share has no file of theirs (`docs/features/secrets.md` "Kind 2").
- The fallback is `claude setup-token` on the laptop, stored as the named
  secret `CLAUDE_CODE_OAUTH_TOKEN`. It works headless and survives guest
  restarts, but loses Remote Control, connectors and Claude in Chrome. The
  public agents page says so; the CLI does not.
- The wrapper does not modify the binary. Hooks are configuration.

## Your Claude Code config comes with you (DECISIONS I-196)

`run` and `attach` carry the laptop's own Claude configuration into the
guest, and never its login or its history:

- Carried: `~/.claude/CLAUDE.md`, `settings.json` (merged, below),
  `skills/`, `agents/`, `commands/`, `output-styles/`, `keybindings.json`,
  and the scripts under `~/.claude/` that `settings.json` runs (hooks,
  `statusLine`). Files are copied onto what the guest has, so a skill made
  in the guest stays; a directory over 32 MB is skipped with one line.
- Never carried: `.credentials.json` (anywhere under `~/.claude`),
  `projects/` (transcripts), `history.jsonl`, `todos/`,
  `shell-snapshots/`, `file-history/`, `paste-cache/`, `sessions/`,
  `plugins/`, `statsig/`, and `~/.claude.json`. The list above is an
  allowlist, so nothing else is read. `repose run --session` is the one
  way a transcript reaches a machine, per run and for one named
  conversation ("Bringing one conversation over" below, I-1328); the
  carry itself still never sends one.
- `settings.json` is merged in the guest with `jq`, never overwritten:
  the guest's file is the base and the laptop's goes on top (the laptop
  wins on any key it sets, `model` included); `permissions.allow`, `deny`
  and `ask` are unioned, so "Yes, and don't ask again" in the guest
  survives the next run; the platform's `repose-hook` entries are removed
  from both sides and added back once, last; the laptop's home directory
  is rewritten to `/home/dev`; and a hook or `statusLine` whose command
  the guest cannot run (`afplay`, a Homebrew path) is dropped and named
  once. The result is checked with `jq empty` before it replaces the old
  file, which is kept as `settings.json.repose-prev`. A laptop file that
  is not JSON is not sent (one warning); a guest file that is not JSON is
  left alone (one warning).
- Plugins: `settings.json` names them but Claude Code does not reinstall
  them on a new machine, so the guest installs the marketplace plugins
  in `enabledPlugins` that it lacks, in the background, with `claude
  plugin marketplace add` and `claude plugin install`, and says in tmux
  what it installed or could not. Not on a temporary or tiny machine
  (I-1346). A failed install is tried again on the
  next run. A plugin whose marketplace is a directory on the laptop is
  named once and skipped.
- Only what changed on the laptop is sent (one marker per item in the
  guest, DECISIONS I-206).

## Bringing one conversation over (DECISIONS I-1328)

The lid-closing moment the carry did not cover: an hour of Claude Code on
the laptop, and then the machine takes it from there.

```
$ repose sessions
ID        LAST USED     FOLDER  TITLE
907f3a2c  2 hours ago   .       Payments refactor
4d1be880  3 days ago    web     Make the table sortable

$ repose run --session=907f3a2c
...
Bringing the conversation...
Starting claude...          (the window runs `claude --resume 907f3a2c...`)
```

- `repose sessions` lists the laptop's conversations whose own working
  directory is this checkout or a folder under it, newest first, with the
  id's end (I-619), how long ago it was written, the folder and a title:
  the one the user set in Claude Code (`<id>/custom-title.json`), else the
  one Claude Code wrote (`ai-title`), else the first prompt. It reads
  `~/.claude/projects` and asks no machine and no server, so it answers
  with the machine stopped. `-q` prints whole ids, `--json` the rows.
- `--session [ID]` is on `run`, `attach` and `sync`. ID is a whole id, its
  start or its end (I-619's rule, `matchID`); bare it is the newest.
  Bare and followed by an argument, the argument is the id when it names
  one of this folder's conversations, and the project otherwise, so a
  project whose name looks like an id stays the project.
- What travels: the conversation's `<id>.jsonl`, and under `<id>/` its
  `subagents/`, `tool-results/` and `custom-title.json`, and
  `todos/<id>*`. An allowlist, and the only transcript that ever leaves
  the laptop. Never: another conversation, `history.jsonl`, the login.
- The laptop's paths inside it are rewritten the way `settings.json`'s
  home is: the checkout becomes the machine's checkout, the home becomes
  `/home/dev`, and the names Claude Code gives its `projects/`
  directories are rewritten too, so the `tool-results` and scratchpad
  paths the transcript holds resolve on the machine. A swap applies only
  where the name ends, so `/Users/jane` never matches `/Users/janet`.
  Rewriting is per JSON string, so an escaped Windows path stays escaped.
- Where it lands: `~/.claude/projects/<encoded machine cwd>/`, where the
  machine's cwd is the conversation's own folder mapped onto the
  machine's checkout. A conversation that ran in `<checkout>/web` lands
  in the machine's `web`, and the window opens there. The probe makes
  that folder: the sync does not bring a folder holding nothing it
  tracks, and tmux hands a window whose `-c` does not exist the home
  directory instead, which is how the window came up in `/home/dev`
  before the folder was made (2026-11-18). It is in the probe and not in
  the part because a conversation the machine already has sends no part
  and still needs the folder.
- `claude --resume` only when asked. The machine's claude starts fresh
  otherwise: a window that silently resumed the last conversation would
  make `repose run -p` continue a conversation the user had forgotten,
  with its context and its permissions, and there would be no way to ask
  for a clean one. `--session` is the ask; `--agent` naming another
  agent, `-w` and `--worktree` are refused with it.
- One window per conversation: a resumed window carries the id as the
  tmux window option `@repose-session`, and the probe looks for it. A
  `--session` for a conversation a window already holds sends nothing
  and uses that window, the prompt included (`run -p` types into it, the
  attach lands on it, `run -d` prints its name). Two claudes appending
  one transcript would interleave two conversations into one file. herdr
  has no window options, so it opens a second tab and its own line names
  it.
- The line: a bare `--session` prints `Conversation 907f3a2c: Payments
  refactor`, because the user did not choose and the newest by mtime is
  whichever agent last wrote a tool result. A named id prints nothing on
  `run` and `attach`, where the window shows the conversation, and
  `Conversation 907f3a2c is on the machine.` on `sync`, which opens no
  window.
- Twice over: the machine records the import's hash as the carry marker
  `session-<id>`, and the probe reads it with the size of the transcript
  the machine holds. An unchanged conversation is not uploaded at all. A
  machine whose copy is longer than the laptop's has gone further with
  the conversation, so it keeps its own and the run says so; otherwise
  the machine's copy is replaced and kept beside it as
  `<id>.jsonl.repose-prev`.
- Caps: a transcript over 64 MB is refused by its size, since without it
  there is no conversation; the files beside it over 32 MB stay behind
  with one line, since a missing tool result reads as one cleaned up.
- The dashboard shows nothing new (I-1266's parity rule). The files are
  on the laptop and the api never sees one: there is nothing for a
  browser to list and nothing for it to send. The parity the rule asks
  for is that no dashboard action is missing, and none is.

## Remote Control: the machine in the Claude app (DECISIONS I-1132)

Claude Code's own Remote Control shows a session in the Claude app, on
the desktop app and at claude.ai/code, where the user can read it, prompt
it and answer its permission prompts. repose starts it on a machine, and
builds no phone interface of its own: the machine talks to Anthropic
directly, repose proxies nothing, reads no transcript and opens no port
(DESIGN §13).

Two parts, both off unless the user asked for them:

- **The agent windows.** `repose-agent-setup claude` adds
  `remoteControlAtStartup: true` to `~/.claude/settings.json` where the
  user's file has no such key, the same rule as `defaultMode` (I-250).
  Every `claude` the machine starts then registers one remote session.
- **The server window.** `repose-remote-control` opens the tmux window
  `remote-control`, in which `claude remote-control --spawn worktree
  --name <slug> --no-chrome` runs in a restart loop, so the app can also
  start a *new* session on the machine. `--spawn worktree` keeps such a
  session out of the checkout an agent is already working in; its
  branches reach the laptop with `git fetch repose` (I-272). A checkout
  that is no git repository gets `--spawn same-dir`, which is all Claude
  Code 2.1.283 serves there. It runs at the claude wrapper's start, at
  the end of `repose-tmux-session` (so a boot brings it back) and at the
  carry. The user turning Remote Control on (the switch, the dashboard's
  **Remote Control**, the api's `remote_control` on an agent start) is the
  answer to Claude Code's one-time `Enable Remote Control?`: before the
  window opens, `~/.claude.json` gets `remoteDialogSeen: true` and the
  checkout's folder trust, so the window serves at once on a machine
  nobody is attached to; turning it off removes the `remoteDialogSeen`
  repose wrote, never one Claude Code wrote (I-1868, amending I-1132).

**The switch.** `remote_control` in `config.toml`, global or under
`[projects.NAME]`, carried to `~/.repose/remote-control` as `on` or `off`
(I-1136). Off by default (I-1134). Claude Code's own `disableRemoteControl`
and `remoteControlAtStartup: false`, from the laptop (I-196) or the
machine, always win: nothing opens and no key is added. Nothing opens
either without a login in the share (`test -s`, never a read, I-278) or
with a `CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_API_KEY` or
`ANTHROPIC_AUTH_TOKEN` secret, which Remote Control refuses. There is no
new command: `repose config on|off` already means the project's
`machine.nix`, and "remote" in repose means the git remote (I-272).

**The freeze.** Nothing changes in the rule (I-930: presence is not
activity). A frozen machine is offline in the app and nothing from the app
wakes it; the wake list stays I-822's. A session the phone drives runs the
hooks, so its turns report `working` and hold the machine awake as a
laptop prompt does. The `remote-control` window counts as a `claude` agent
by its foreground program (I-421). Every session the server spawns
inherits the server's `TMUX_PANE`; a hook whose nearest `claude` is not
the window's own agent process is that session's, so guestd keeps it in
the agent registry under its own process, with its own state, and the
window keeps the server's (I-1772). Before I-1772 they all reported under
that one window.

**Security.** With it on, a signed-in claude.ai session is a second way to
run commands on the machine as `dev`, in the machine's permission mode,
which is `bypassPermissions` unless the user set another `defaultMode`
(I-250). The agents page recommends Claude's **Require trusted devices**.
The server starts `--no-chrome`, so a session from the phone does not get
Claude in Chrome on the machine unless the user asks for it. No log line,
event or sample carries a session URL, a session name, a QR code or the
window's contents: nothing here reads the window.

## Behaviour that must hold

- Every agent starts in its own tmux window named after it, in the
  checkout (guest-conventions "The checkout"), with the prompt as the
  agent's own first argument where the agent takes one and typed into the
  TUI where it does not (run-and-attach.md, DECISIONS I-780).
- Every agent's completion and needs-input reach the API as events within
  10 seconds of the hook firing, or within 90 seconds for heuristic agents.
  A finished turn notifies nobody (I-688); the agent says it is done with
  `repose-notify --done`.
- `repose-presence` (DECISIONS I-1098) prints `attached` while the owner
  is at the machine and `away` while they are not, by the definition the
  presence hold uses (I-689: a tmux client or an SSH session, a laptop
  herdr bridge counting as one), read live from the guest rather than
  from the api's latest sample. It exits 0 in both states and 1 only
  when guestd does not answer, so an agent can branch on the word and
  tell `away` from "I could not ask". It is `repose-hook` under a third
  name, like `repose-notify` and `repose-ask`, so the guest base gains
  no binary. The guide's rule: before handing the user a URL for a port
  on the machine, run it; `attached` means say `http://localhost:PORT`,
  which the forward carries to the laptop, and `away` means open a
  cloudflared quick tunnel to the port (cloudflared is in the base,
  I-1246) and send the `trycloudflare.com` URL with `repose-notify
  --link`, saying it is public while it runs, and close it when the
  owner is done. Before I-1246 `away` meant naming `repose open PORT`,
  which needs the laptop the owner is away from.
- `repose say [PROJECT] "<text>"` (DECISIONS I-1144) puts a message from
  the owner into the agent's own tmux window, through the same submit
  script `repose run -w -p` uses, the moment the agent's hook state is
  `idle` or `needs_input`, and at the end of the turn otherwise. One
  message waits per window and a second replaces it. A delivery is an
  `agent_prompted` event that notifies nobody and carries the sender and
  the window, never the text. `notifications.md` has the whole rule.
  The screen is read first, and a window that shows a dialog the Enter
  would answer (Claude Code's folder trust, whose default quits it) is
  refused in one sentence and typed nothing (I-1764). A Claude Code with
  no terminal gets it at once through its inbox (I-1766).
- On the dashboard (DECISIONS I-1604, amending I-1220) the same message
  is written under **Messages** on a project's Overview: one thread of
  the owner's messages (`GET /projects/:id/says`, newest 30) and the
  agents' own events (`completed` with its 200-character summary of the
  last message, `agent_message`, `agent_done`, `agent_question`,
  `needs_input`, `error`), oldest first, each message with what became
  of it. It draws the latest 3 (I-1718), each text clamped to two lines
  with "Show all" under one that runs longer (ENG-280, I-1744). The box sends to the only agent, else the one picked in **To**,
  else the one that spoke last. A phone gets the same page. The thread
  shows on a machine that runs an agent or ever had a message or a reply.
- A missing login produces the agent's own login prompt in the window plus
  the CLI message above; it never produces a crash loop.
- `repose status` shows per agent window: `working`, `idle`,
  `needs_input`, `running` or `unknown`, from guestd's `AgentState`
  notifications. Since I-694 a hooked agent's state comes from its hooks
  only: `working` from a prompt (or Claude's own turn after a background
  task, hook kind `resume`) to the end of a turn with no background task
  running, `needs_input` at a permission prompt, `idle` after and before
  any hook. A `working` window whose tmux pane printed nothing for 2
  minutes is `idle` until the next hook: Claude and codex send no turn end
  for a turn interrupted with Esc, and a pause on a background dev server
  lasts as long as the server. CPU in the pane says nothing (a dev server
  the agent started uses it too). Claude and codex are hooked from the
  start; gemini, pi and opencode once their window sent a prompt hook.
  An agent with no hooks shows `running` while its process is alive.
  A shell window with no agent in front is no agent,
  and `repose stop` asks only about agents `working` or `needs_input`.
  An agent started by hand in another window (the `shell` window) is one
  of them while it is that window's foreground program (I-421).
- Removing an agent from the overlay is a base bump with a changelog line;
  a project holding base updates keeps the old one.
- Remote Control opens nothing on a machine whose `remote_control` is
  unset, and `repose-agent-setup claude` adds `remoteControlAtStartup` to
  no settings file there (I-1134). Turning it off again closes the
  `remote-control` window repose opened, and removes only the
  `remoteControlAtStartup: true` repose wrote.

## MCP

### Platform servers

Every agent has `playwright` and `chrome-devtools` (browser.md), written
where the agent has a layer beneath the user's own file, with `command`
and `args` only, so a user's field-level override stays clean (DECISIONS
I-553, I-554):

| Agent | Where repose writes them | User turns one off | User's server of the same name |
|---|---|---|---|
| Claude Code | `~/.claude.json` `mcpServers`, from `/etc/repose/mcp.json`, by `repose-mcp sync claude` (I-555) | `/mcp`, per project | wins (I-246) |
| Codex | `~/.codex/config.toml` `[mcp_servers.NAME]`, by `repose-mcp sync codex` (I-555); on a base without `repose-mcp`, appended by `repose-agent-setup` when the parsed file lacks NAME; a file that is a symlink (home-manager) is left alone | `enabled = false` in that table | wins; repose never touches a table it did not write |
| opencode | `~/.config/opencode/opencode.json` `mcp.servers.NAME`, `{type: "local", command: [...]}`, by `repose-mcp sync opencode` (I-1050: opencode 2 puts `/etc/opencode` above the user's file, so a platform layer there would take the switch away; version 1 read `mcp.NAME` beneath it) | `"disabled": true` on that entry; the entry is then the user's and stays as written | wins; repose never touches an entry it did not write |
| Gemini CLI | `/etc/gemini-cli/system-defaults.json` `mcpServers`, a copied root 0644 file | `{"mcp":{"excluded":["playwright"]}}` in `~/.gemini/settings.json` | replaces ours whole |
| Antigravity CLI | `mcp_config.json` of the plugin `/etc/repose/antigravity-plugin` (I-1760); the registry's servers in the plugin `~/.gemini/config/plugins/repose-mcp`, by `repose-mcp sync agy` (I-1762) | `agy plugin disable repose`, which also stops its guide and hooks | both run: ours is named `repose_<server>` |
| pi | `pi.registerMcpServer` in `/etc/repose/pi-extension.js` (pi 0.99 and later) | `{"mcpServers":{"playwright":{"command":"playwright-mcp","enabled":false}}}` in `~/.pi/agent/mcp.json` | wins |

Gemini CLI declares an MCP tool to the model only where it could ask
about it. `gemini -p` is not interactive, so its policy's default
decision is DENY and it leaves out of the request every tool no rule
allows -- the two browser servers and its own `write_file`, `replace`
and `run_shell_command` alike. An agent window is a terminal, where the
default is ASK_USER and all of them are declared. `guest-agent-guide`'s
capture run therefore passes `--approval-mode=yolo` (DECISIONS I-1148).

Rejected layers: Claude Code's `managed-mcp.json` takes exclusive control
(`claude mcp add` fails and user servers disappear from `claude mcp
list`). Codex's `/etc/codex/config.toml` would put the servers beneath the
user's file, but a user table of the same name holding `url` then stops
every `codex` command (`url is not supported for stdio`), and `codex mcp
add` copies every system-layer server into the user file anyway. Gemini's
folder trust is off in the system defaults, since in a folder it was not
told to trust it disables every MCP server, headless runs included. `pi mcp
list` does not load extensions and does not show the two.

The machine runs HTTP and SSE MCP servers (Notion, Linear,
Sentry, GitHub, Stripe and the like), and stdio servers that are thin
wrappers over an API and need only `npx` and a token. Tokens go in as named
secrets. A user who wants an MCP server only in the guest adds it there with
the agent's own command, or in the repo's `.mcp.json`, which syncs with the
repo. Servers bound to the laptop (Apple Notes, Xcode, iMessage, desktop
automation, filesystem servers pointed at laptop paths) stay there; the
carry names them once, and `repose mcp forward` (below) runs one on the
laptop for the machine's agents while the laptop is open.

On the Ubuntu base the same layers carry a third platform server,
`repose-agents` (`repose-mcp relay`), the agent relay (DECISIONS I-1786,
`docs/proposals/2026-11-30-agent-relay.md`): `agents_list`, `agent_send`
and `agent_wait`, served by guestd behind the hook socket. A send is a
`repose say` whose sender is the calling agent, named by guestd from the
caller's process tree, never from what it says; the answer and the
target's turn end come back to the sender's `agent_wait`, or are typed
into the idle sender as one message from `the agent relay`. Limits: a
chain of 6 `agent_send`s (a woken turn end is not one), 30 messages an
hour between two agents, 30 a minute from one; trigger runs receive
only; a Codex daemon or opencode service shared by two windows cannot
send.

### One list per machine, rendered per agent (DECISIONS I-555)

The guest keeps one MCP list in `~/.repose/mcp/`: the platform servers
from `/etc/repose/mcp.json`, the laptop's Claude Code servers the carry
writes to `laptop.json`, and each forwarded server in `forward/NAME.json`.
`repose-mcp sync AGENT`, run by `repose-agent-setup` (on the Ubuntu base,
at the first agent start after the list or a secret changed, I-1892),
writes that list into the agent's own config: `~/.claude.json` (user scope,
and `projects[<path>]` for a checkout's servers), `~/.codex/config.toml`,
the Gemini CLI extension `repose-mcp`, `~/.config/opencode/opencode.json`
(which opencode loads beneath the user's `opencode.json`), and
`~/.repose/mcp/agents/pi.json` for pi's extension. The carry and the
forward never touch an agent file. repose writes `~/.claude.json` from
three places, sync, agent-setup's onboarding keys and the CLI's folder
trust write (I-486), and each holds Claude Code's own lock.

A registry file that does not parse, or whose `version` is newer than the
base reads (a newer CLI wrote it), costs only its own servers: sync leaves
them out with one stderr line, the platform servers and every other
source still render, and `repose-mcp status --json` lists the line under
`problems`. A `rendered.json` of a newer version reads as missing, so only
an entry equal to what sync writes now counts as repose's.

An entry is repose's only while it holds what repose wrote; a user who
edits one owns it from then on, and a user's server of the same name wins
(I-246's rule, now for every agent). opencode merges same-name servers
field by field, so a name in the user's `opencode.json` or
`opencode.jsonc` keeps repose's entry out of `config.json` entirely. Deleting a server repose renders
brings it back at the next start; each agent's own off switch (`enabled =
false` in Codex and opencode, `mcp.excluded` in Gemini CLI, `/mcp` in
Claude Code) turns it off.

Secrets: a carried stdio server that references a secret runs as
`repose-mcp run NAME` in every agent, which fills each `${NAME}` from
`/run/repose/secrets` at each start and execs the real command; a secret
set later reaches the next server start, though the agent's own
environment was fixed when it started. A secret it lacks stops the start
with one line naming it and `repose secrets set NAME`. An agent that
filled `${NAME}` itself started the server with the literal text when the
secret was missing, and the server sent it to its service as the token
(seen with Claude Code 2.1.283), so no agent fills a carried stdio
server's secret references itself any more (I-555, amended).
Codex needs the launcher for every carried stdio server, since it hands
them a fixed environment allowlist. A stdio server with no reference, or
only references to `HOME`, `USER`, `PWD`, `TMPDIR`, `PATH`, `SHELL`,
`LANG` and `XDG_*`, keeps its own shape (for Gemini CLI, opencode and pi
a reference in the command or arguments still goes through the
launcher). Claude Code's project entries run `repose-mcp run NAME
CHECKOUT`, since two checkouts may each have a server of that name.
A carried HTTP, SSE or WebSocket server cannot go through the launcher:
while a secret it references is missing, sync leaves it out of every
agent (skip reason `needs the secret X`), since the agent would send
`Bearer ${X}` to the service. A secret set makes sync due, so the
server appears at the first start after the secret is set. Codex takes
`Bearer ${NAME}` and whole-value `${NAME}` headers as its
`bearer_token_env_var` and `env_http_headers`; an SSE server, or a header
it cannot fill, is skipped for Codex alone. A machine an earlier base
synced holds the native shapes that base wrote; sync knows them as its
own, whether or not `rendered.json` records them, and replaces them,
while an entry the user edited stays theirs.

`repose-mcp status --json` reports, per server, where it came from, which
agents have it and what it lacks; `repose mcp list` shows it (I-558). The
layout and the commands are in `docs/interfaces/guest-conventions.md` "MCP
registry". `repose-mcp NAME` and `repose-mcp hold` are the forward's two
ends (below); in a base before the forward they exit 1 with "forwarding is
not built in this base", which the CLI reads as an old base.

### Carry of the laptop's Claude Code servers (DECISIONS I-556)

`run` and `attach` carry the `mcpServers` of the laptop's `~/.claude.json`
(or `$CLAUDE_CONFIG_DIR/.claude.json`): user scope, and local scope for
the repository (`projects[<main worktree root>]`, which a linked worktree
and a subdirectory share). Nothing else in that file is read into the
payload. `internal/cli/carry_mcp.go` classifies each server, in order:

- dropped without a word: the platform's own names and packages
  (`playwright`, `chrome-devtools`, `@playwright/mcp`, `playwright-mcp`,
  `chrome-devtools-mcp`), since the machine's are wired to the shared
  browser (I-246);
- left on the laptop with a short reason, named once: a name outside
  `^[A-Za-z0-9_-]{1,64}$`, a `type` other than stdio/http/sse/ws, an Apple
  app (`applescript`, `apple-`, `imessage`, `xcode`, `iterm`, `macos`,
  `osascript`, `shortcuts` in the command or arguments), a URL on
  `localhost`, `*.local`, `*.ts.net`, a loopback, private, link-local or
  `100.64/10` address, `headersHelper` or `oauth.clientSecretHelper`, an
  absolute command or argument under the laptop's home or a macOS or
  Homebrew location (`docker -v /Users/...` and `${HOME}/x` included), an
  env value that is such a path;
- carried, templated: a launcher's absolute path (`~/.nvm/.../npx`) becomes
  its base name; a path under the repository becomes
  `@@REPOSE_CHECKOUT@@`; every literal credential becomes `${NAME}`: URL
  user info, credential-named query parameters, and a URL path segment or
  query value shaped like a token; `Authorization: Bearer|Basic|Token
  <literal>`; every header value but `Accept*`, `Content-Type`,
  `User-Agent`, `MCP-Protocol-Version` and `Cache-Control`, in `headers`
  and in a `--header "Name: value"` argument; the value of a flag whose
  name holds token, secret, password or apikey or ends in key, auth or
  pass (`--auth-type` does not); an env value under a credential-named
  key; anywhere, a value `secretIn` matches, a provider key prefix
  (`sk-`, `AIza`, `ntn_`, ...), or 20 token characters with a letter and
  a digit (env values: any 20-character run); `oauth.clientSecret`. An env key keeps its own
  name when it is a valid secret name and not one an agent or the shell
  reads for itself (`ANTHROPIC_*`, `CLAUDE_CODE_*`, `OPENAI_API_KEY`,
  `CODEX_*`, `GEMINI_API_KEY`, `GOOGLE_API_KEY`,
  `GOOGLE_APPLICATION_CREDENTIALS`, `GITHUB_TOKEN`, `GH_TOKEN`,
  `VERCEL_TOKEN`, `OPENCODE_*`, `REPOSE*`, `BASH_ENV`, `ENV`); everything
  else is `<SERVER>_<SUFFIX>`, upper case, `MCP_` in front of a digit. Two
  servers with different values under one name: the second takes its
  server prefix. The comparison is in memory.

The hash covers the templated list only, so a rotated laptop token sends
nothing. The guest script writes `~/.repose/mcp/laptop.json`
(guest-conventions.md) and no agent file; `repose-mcp sync` renders it at
each agent start, so a running agent sees a change after a restart, as on
the laptop. The run prints, once per change: the servers left on the
laptop, the secrets the machine lacks (with `repose secrets import --mcp`
when the laptop had the value), the commands it lacks, and, on a base
without `repose-mcp`, that the servers arrive with the next base. A
same-name server the user added on the machine is theirs; the renderer
keeps it.

`logins.skip = ["mcp"]` (`repose secrets choose --off mcp`) sends empty
scopes, on `run` and on `attach`, and the next render removes only what
repose rendered. `repose secrets import --mcp` reads the laptop config
again, resolves each name the carry templated to its laptop value in
memory, and sets them through the secrets PUT for the folder's project.
The carry chose the names, so when the project already
has some it asks once before replacing them (`--yes` skips the question,
a no sets only the others); it refuses a FILE argument.

The agent window's trust write (I-486) also copies the laptop's
`enabledMcpjsonServers` and `disabledMcpjsonServers` for the repository,
adding each server the guest's entry answers in neither list (Claude Code
writes both lists empty into every project it opens, so an empty list is
no answer), so Claude Code's "New MCP server found
in this project" dialog does not stand in front of the agent's first turn
(outside `bypassPermissions`; before I-780 that dialog would have taken
the Enter `run` typed).

### Forward: `repose mcp forward NAME...` (DECISIONS I-557)

For a server the carry leaves on the laptop (an Apple app, a laptop file,
a program only the laptop has), `repose mcp forward NAME...` runs it on the
laptop for the agents on the machine, until Ctrl-C. `[mcp] forward` and
`[projects.NAME.mcp] forward` in config.toml do the same beside every
attach, through the session helper, the way `--bridge` does; that path
prints nothing on success and names a failure through tmux. The command
takes names only; the project comes from the folder or `--project`, since
names and a PROJECT cannot share positions without a guess (an exception
to I-155).

Definitions are the laptop's, in order: Claude Code's local scope for the
repository, its user scope, Claude Desktop (macOS), `$CODEX_HOME` or
`~/.codex/config.toml`, `~/.gemini/settings.json`, or `-- COMMAND ARGS`
for one NAME. `${VAR}` expands from the laptop's environment, so tokens
stay there, and an entry with a `${VAR}` the laptop's environment lacks
is refused before anything starts (the server would send the literal text
as a token). The server runs in the laptop's repository, or home, or the
entry's `cwd`. An HTTP entry is refused (forwarding loopback HTTP servers
is deferred); an unknown NAME lists every name each config has.

Transport, per the design's critic correction 1: the laptop runs `ssh
MACHINE repose-mcp hold NAME...` on a connection of its own
(`ControlPath=none`) with no `-R`, since the gateway relays only
`forwarded-tcpip` channels back to a client (I-296). The session's stdin
and stdout carry frames (`internal/mcpshim/frame.go`): hello, open NAME,
data, close, ready, gone. Hold listens on `/run/repose/mcp/NAME.sock`
(tmpfiles `0700 dev`, socket `0600`) and carries each connection as a
stream; the laptop starts one server process per stream, so each agent
session gets its own, as stdio servers run locally. At most 8 per NAME:
hold turns the ninth away with a busy line the shim reports, and the
laptop refuses past that too. A stream's end closes the server's stdin and
sends TERM to its process group, KILL after 2 s. The laptop's end answers
the shim's `$/repose/ping` itself, and starts only the command its own
config names: the machine sends a name, never a command.

Registration: before it listens, hold acts as an MCP client through the
laptop (initialize, then `tools/list` page by page), writes
`~/.repose/mcp/forward/NAME.json`, and on a first registration runs
`repose-mcp sync` for every agent sync has rendered for, so each lists
NAME at its next start. The ready frame carries the tool count and whether
the registration is new or the tools changed, for the CLI's one line. A
new hold of the same NAME unlinks and rebinds the socket; the old one sees
the socket's inode change within a second, ends its streams and sends
gone. An attach's forward (`[mcp] forward`) runs `repose-mcp hold --wait
NAME...` instead: it takes NAME only while no other live hold answers on
the socket (a `$/repose/holder` probe line the hold answers itself, so no
server starts on the laptop), and after a takeover it ends its streams,
sends nothing and waits to take NAME back. So two attaches to one project
keep NAME forwarded until the last ends, and a `repose mcp forward` run
meanwhile takes it and hands it back when it ends. Failures on the
machine's side (the socket, the cache file) carry `"where": "machine"` in
the ready frame, and the CLI names the machine for them. `repose-mcp hold
--remove NAME...` deletes the registration and syncs; the CLI's
`--remove` runs it.

Every agent's config starts the shim, `repose-mcp NAME`. It
answers `initialize` (protocol version the older of the agent's and the
cached one, `capabilities.tools.listChanged` set, since opencode listens
for list_changed only then) and `tools/list` from the registration, so an
agent's start never waits on the laptop. After `notifications/initialized`
it connects, replays the agent's initialize to the laptop's server, fetches
the tools and passes lines both ways; tools that differ from what the
agent has send `notifications/tools/list_changed` (Codex ignores it, which
the CLI's line says). A server choosing another protocol revision than the
agent was told is a stderr line, and the session goes on. The shim pings
every 5 s, during the connect's replay as well; 20 s with no answer, or
the socket closing, mark the laptop away (so a hold whose laptop sleeps
before sshd reaps it ends a connect in 20 s, where the replay alone waits
60 s), and so does a connect that fails:
pending requests are answered (a tools/call with `isError`), every later
tools/call answers `NAME runs on the user's laptop, which isn't connected.
Ask them to run repose mcp forward NAME there.`, list methods answer from
the cache, and the shim retries every 5 s. A sleeping laptop shows within
about 20 s, where sshd alone takes 2 minutes. A cached initialize that is
not an object is answered as an empty one, and hold refuses a server whose
initialize result is null, so no such cache is written.

The laptop prints one line per name when it is registered, one per call
(`claude called apple-notes.search_notes`, agent from the initialize's
`clientInfo`, tool name only), and a line when a connection that ran
drops; it reconnects with a backoff up to 30 s, says nothing for a
reconnect that fails, and after each one asks the api whether the machine
still runs, ending with exit 5 when it stopped. A base without the forward
is named once and not retried. Output from the hold that does not start
with its hello (a shell startup file on the machine that prints) ends the
forward with a line that says so; once the frames stop making sense the
laptop closes the hold's stdin and kills its ssh after 3 s, so nothing
hangs. SIGHUP and SIGTERM end the forward like Ctrl-C, since the servers'
own process groups never get them. Windows has no session helper, so
`[mcp] forward` does nothing there, and attach prints one line saying so;
the foreground command needs only ssh's stdio.

### List: `repose mcp list [PROJECT]` (DECISIONS I-558)

`repose mcp list` (alias `ls`) runs `repose-mcp status --json` over the
project's SSH connection and prints one row per server: NAME, FROM,
AGENTS (`none` when no agent has it) and STATE. FROM is `repose` (the
platform), `laptop` (carried, or left on the laptop with the carry's
reason), `project` (a checkout's `.mcp.json`), `forward` or `machine`
(added on the machine in an agent's own config). STATE is the status
document's `state`, after the checkout path (`~/app`) for a row that
belongs to one checkout. On a terminal it is a table with a header; piped,
one tab-separated line per server and no header, as `secrets list`.
`--json` prints the machine's document as it came. It reads files and
starts no server, so it answers in the time of one SSH command. A base
without `repose-mcp` (exit 127) gets one line: the base predates the list
and it works after the machine's next update. Each of the document's
`problems` (a registry file sync left out) is a line on stderr after the
rows. An agent that lacks a server sync meant to give it says why in
STATE: `codex: ~/.codex/config.toml is a link, which repose does not
write`, or the Codex or opencode file holds the name in a form repose
leaves alone. Needs the machine running.

## Depends on

Workstreams 02 (overlay, wrappers, `repose-hook`), 04 (hook socket,
pane-idle heuristic, AgentState), 05 (events ingest), 07 (`--agent`,
`default_agent`, secrets), 13 (delivery).

## Deferred

Carrying the laptop's Codex, Gemini CLI and opencode MCP configs (only
Claude Code's travels, I-556). Forwarding loopback HTTP servers on the
laptop (Figma Dev Mode at `127.0.0.1:3845/mcp`): the laptop end would be an
HTTP client of that URL, and the guest side stays as it is. `repose mcp
login NAME`, an OAuth sign-in for a carried server from the laptop, for
when no attach is open to carry the callback (today the sign-in is `/mcp`
in Claude Code on the machine while attached). Agents
beyond the five (DECISIONS R2-11: anything nixpkgs does not package is a
package the platform maintains).
