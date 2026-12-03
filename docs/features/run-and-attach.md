# Run and attach

With no arguments, `repose run` puts you inside your project's session:
tmux, or herdr on a project that chose it (DECISIONS I-501, I-502; "herdr projects" below). `repose run NAME`
does that for the machine called NAME, created if there is none (I-603).
With `-p PROMPT` it starts an agent in a new window (a tab on herdr) on that prompt, and
leaves it running whether or not you stay attached. Everything above
"herdr projects" describes tmux.

## What the user sees

First run on a new project (stderr shows a spinner with the elapsed time
on a terminal; this is what stays on screen, DECISIONS I-154). A create
that needs a build shows the build's steps, as `repose config` does
(I-320), and then the boot (I-708); a create whose build is reused shows
`Created` and `Booted` alone:

```
$ repose run
✓ Created todo-app (large)  0.3s
✓ Evaluated your config  4.1s
✓ Fetched 212 paths (310 MiB)  19s
✓ Built 2 derivations  12s
✓ Booted todo-app  38s
Connected to todo-app (large)
Synced: 3 modified, 1 untracked (12 new commits)  2.1s
Logins copied: gh, git
Ready in 1m15s.
dev@todo-app:~/todo-app$
```

Without a terminal on stderr (CI, a pipe, `TERM=dumb`,
`REPOSE_NO_SPINNER=1`) the phases are plain lines, `Creating
todo-app...`, the build's steps (`Evaluating your config...` and the
rest), `Booting todo-app...`, `Connecting to todo-app...`, `Syncing...`.
Nix's own `nix ›` lines follow a step only with `-v`, there and on a
terminal alike: the steps are printed either way, so the raw copy buried
the 42 lines a customer reads under 3,664 it does not (I-1428). One `repose run`
makes one SSH connection and asks for nothing: the CLI's own key has no
passphrase (I-149).

Run with a prompt:

```
$ repose run -p "finish the auth flow, run the tests, commit when green"
Connected to todo-app (large)
```

Run with another agent and an explicit size for a new project:

```
$ repose run --agent codex --size xl -p "port the build to bun"
```

Attach to an existing session later, from the checkout or from anywhere
by name (the project is the argument, DECISIONS I-155; `--project` works
too):

```
$ repose attach
$ repose attach izma
```

Attach to a project that is not running says which state it is in and
what to do, exit 5:

```
$ repose attach age-calculator
age-calculator is in an error state: the environment's agent (guestd) stopped answering; `repose start` restarts it.
```

`run`'s argument is the project, as on every command whose object is a
project (I-155, I-603): `repose run izma` works on `izma`, and creates it
when there is none. The prompt is `-p`/`--prompt`. Anything else exits 2
with ``run takes one PROJECT; put the prompt after -p, quoted``: several
words, one with a space in it, or a word beside a `--project` or `--name`
that names another. I-603 kept the old prompt form for one release and
it lasted eight; what it did instead of refusing was build a machine
nobody asked for, so `repose run traffic --temp 3hr` left a 24-hour
`tmp-jaxr` running the prompt "traffic 3hr" (I-888).

Run a prompt while an agent is already running:

```
$ repose run -p "also update the README"
Another claude window is open in the same working tree.
```

The window is `claude-2`, then `claude-3`, and so on: the lowest free
number, with no limit (DECISIONS I-253).

Run a prompt in its own git worktree (I-253):

```
$ repose run --worktree -p "try the other approach"
Worktree: ~/todo-app-claude-2 on branch repose/claude-2
The worktree starts at the last commit; the uncommitted changes in ~/todo-app are not in it.
```

The second line appears only when the guest's checkout is dirty.
`--worktree` needs a prompt (exit 2 without one) and works for the first
window too (`~/todo-app-claude`, `repose/claude`). A guest checkout with
no `.git` or no commit is refused with exit 2. Each `--worktree` run makes
a new worktree; a later run never reuses one, and nothing removes them
but the user (`git worktree remove ~/todo-app-claude-2 && git branch -D
repose/claude-2`, documented in /docs/run-and-attach).

Running against a stopped project starts it first (the `Starting
todo-app` phase on stderr) before the usual `Connected to todo-app
(large)` line; `run` prints no separate "stopped" message.
`attach`, `ssh` and `code` bring the machine up the same way, without a
sync (I-631, review G7, I-641, I-709): a stopped one starts, one in
`error` restarts, one starting is waited for, and one stopping or being
restored is waited for and then started. While the api marks its server
unreachable (`host_unreachable`, after 90 s of silence) they wait up to
10 minutes (`hostWaitTimeout`) with `Waiting for NAME's server to come
back`, sending no op, then go on from the state the machine is in; a
frozen machine is attached as it was (I-652). Past that they exit 5. A
machine `destroying` or `destroyed`, or stopped for abuse, still exits 5.
`open`, `ps`, `exec` and `cp` refuse a machine that is not running, exit
5: a read or a command does not start a machine and take the plan's
memory unasked. With one operand that names no project,
`attach` and `ps` resolve this folder's project and take the operand as
WINDOW (I-631), as `exec` reads its first word. A project in `error` is restarted by the
api on the same start (`Restarting todo-app (its agent stopped
answering)`, I-157).

## Behaviour that must hold

Session and windows (see `interfaces/guest-conventions.md`):

- The tmux session is named after the project slug and exists from guest
  boot, with a window `shell` whose working directory is the checkout
  (`/home/dev/<laptop folder>` since I-368, `/home/dev` while the machine
  has none; guest-conventions "The checkout"). `repose run` with no
  prompt attaches to the session's
  current window.
- A trigger's run opens a window named `t-<trigger>`, and `t-<trigger>_2`
  while that window is open (I-1256, I-1932). `t-` is reserved for them:
  `repose attach PROJECT t-apply` reaches one, `repose say --agent
  t-apply` talks to the agent in it, and `repose say` without `--agent`
  leaves a run out of the pick while the user has an agent of their own,
  so a 03:00 run cannot turn an owner's message into `several_agents`. A
  machine whose only agent is a run takes the message in it (I-1356).
- A prompt opens a window named after the agent (`claude`, `opencode`,
  `codex`, `gemini`, `pi`). If that window already exists, the new one is
  the lowest free `<agent>-N` (`-2`, `-3`, ... with no limit, I-253). With
  `--worktree` the window opens in `~/<checkout>-worktree-<N>`, a git
  worktree on branch `worktree-<N>` (guest-conventions "tmux"); otherwise in the
  checkout. The agent's interactive TUI runs in that window,
  never a headless or print mode, so the user can attach and see the live
  session with its history.
- The prompt is the agent's own first argument: the window is created as
  `tmux new-window ... -d '<agent> <the prompt's argument form>'`, and the
  agent's own startup is what takes it (DECISIONS I-780). Nothing waits for
  the TUI and nothing is sent to it.
  The form per agent is `agentPromptArgs` (internal/cli/mux_tmux.go), one
  comment each saying what was verified and how.
  The prompt itself is not in that command: the CLI sends it on the ssh's
  stdin, the same ssh writes it to `~/.cache/repose/prompt-<random>`
  (`0600`), and the window reads the file into the agent's argument and
  deletes it (`repose_p=$(cat -- FILE) && rm -f -- FILE && exec claude --
  "$repose_p"`). tmux takes a command of at most 16 KiB, so a prompt in
  the command failed past about 16 KB (I-1932, as triggers did before
  I-1904).
- A prompt that cannot ride a command line is typed in instead, as it was
  before I-780: an agent with no verified form, a prompt for a window that
  is already open (`-w`, I-639), and the prompt the Claude Code login
  waiter types after a login (I-607). The CLI then polls
  `tmux display -p '#{pane_current_command}'` and `tmux capture-pane`
  until the pane's process matches the agent and its content has been
  unchanged for 1 second, then `tmux send-keys -l '<prompt>'` followed by
  a separate `Enter` (a single `-l` send, not a bracketed paste) and the
  check that it was taken (I-752).
- After starting the agent the CLI attaches to that window unless
  `--no-attach` was given. Detaching (`C-b d`) never stops anything.
- `repose attach` attaches to the project's current window; there is no
  `--window` flag (07-cli.md's command tree has none). If the session does
  not exist, `repose attach` fails the way any other tmux target failure
  does; guestd recreates a lost session at boot
  (`guest-conventions.md`), and the CLI does not.
- Two `repose run` invocations on the same project from two terminals both
  attach, each to a session grouped with the project's (DECISIONS
  I-1067): each terminal picks its own window, and with
  `aggressive-resize` a window takes the size of the terminals showing it.
  On one window both show, the terminal typed in last sets the size (tmux
  3.7's `window-size latest`). The user docs say so.

The laptop's clock (I-198):

- Every `run` and `attach` moves the guest to the laptop's IANA zone when
  it differs: `/etc/repose/env` (read by every login shell) and tmux's
  global and per-session `TZ`, so a window or agent opened afterwards
  runs in the laptop's time, and the project's stored `tz` (`PATCH
  /projects/:id`), so the next boot starts in it too. Shells already
  running keep the zone they started with. When the zone changed, `run`
  prints `Time zone set to Asia/Tokyo.` on stderr; `attach` shows the same
  line inside tmux.
- Nothing here waits: on `run` it rides the SSH that copies the tool
  logins, on `attach` it runs beside tmux (the session helper, see
  below), and the api update runs beside the connect.
- A laptop whose zone cannot be named (no `TZ`, no zoneinfo link) leaves
  the guest's zone alone.

The session helper: `run` and `attach` start a small background process
(`repose __session`, detached, its options in the environment rather than
on its command line) just before the CLI becomes `ssh`. It does what must
not delay the attach and reports only through `tmux display-message`,
never over the pane, and it ends when the SSH session it was started
beside ends. Windows has no helper. While it runs it also keeps the
guest's listening ports forwarded to the laptop (ports-and-previews.md,
I-199), shown in the session's status bar; lends the guest the laptop
ports `[forward] reverse` names, on a second connection of its own that
ends with it (I-1104); and opens the links the guest hands to `$BROWSER`
in the laptop's browser, a `localhost` one on the laptop end of the
forward that reaches it (I-634, I-1108). On Windows a set `[forward]
reverse`, like `[mcp] forward`, prints a line saying it does nothing
there.

Agent picker:

- `--agent` accepts exactly `claude`, `opencode`, `codex`, `gemini`, `pi`.
  Without `-p` it sets the project's `agent_default` (PATCH, or the
  create's field), as `--multiplexer` sets its multiplexer (I-635).
  Anything else exits 2 listing the five. The default is the project's
  `agent_default`, set at creation from `default_agent` in the laptop's
  `~/.config/repose/config.toml` (`claude` unless set; I-241). An existing
  project keeps its own; the API accepts `agent_default` on `PATCH
  /projects/:id`, but no CLI command or dashboard control changes it.
- The wrapper for the chosen agent installs its hooks (see agents.md) before
  exec. A prompt for an agent whose login is missing is handled as
  agents.md describes: the TUI's own login prompt appears in the window and
  the CLI tells the user to complete it.

Sequence and idempotency (from DESIGN §10):

1. Resolve or create the project (projects.md).
2. Ensure the guest is running; stream a pending build; start a stopped
   guest. An op that ends in `error` prints it and exits 1 (a build's own
   `eval_failed`/`build_failed` exits 10 instead, per the failure table
   below).
3. Get or refresh the SSH certificate; write the SSH config block and
   check the alias resolves (I-151).
4. Sync credential files (secrets.md), then the checkout
   (sync-at-launch.md), the checkout only into a guest with no commit
   yet (DECISIONS I-367). `--no-sync` skips the checkout only; the
   credential files still go (DECISIONS I-366).
5. Start the agent window if a prompt was given, then attach.

A connection kept from an earlier command (the ControlPersist master) is
reused only after it runs `true` within 2 seconds; one that does not (its
TCP connection died while the laptop slept or changed networks) is stopped
and the command connects afresh (DECISIONS I-491). While attached, the CLI
refreshes its access token 10 minutes before it expires, so the next
command after a long attach does not wait on Logto (I-491).

Running `repose run` twice in a row attaches twice and changes nothing else.
A test asserts that the second run makes no `POST` to the API except the
certificate refresh, if due.

Timing that must hold on a healthy host:

- A stopped guest starts and is attachable in under 10 seconds.
- A new project with an empty fragment is attachable in under 60 seconds,
  because the base closure is already in the host store.

Failure output:

- Not logged in: exit 3, `Not logged in. Run \`repose login\`.`
- No plan, or the plan's memory or disk is used up: exit 7 and the api's
  sentence, e.g. `Choose a plan at https://repose.run/billing
  first.` (the reasons are api.md's `payment_required` table, I-289)
- Host capacity exhausted on a create: exit 8, `repose has no room for
  this machine. A machine holds its memory while it runs, so stopping one
  frees room for it.` The API also raises a capacity alert. (I-623 removed
  the "(We have been alerted.)" this bullet used to quote; the sentence
  here is what `run.go` and `env.go` actually print.)
- A start refused by the host: exit 8, `Could not start <slug>: <the api's
  sentence> (insufficient_capacity).` The api names which of the five
  causes refused it and what works for that one — free memory (stopping a
  machine frees room), the thin pool or the host's store (only the
  operator clears those), the build queue (it starts when a build
  finishes), a draining host (nothing starts on it) — and no client adds
  advice of its own (I-771, closing I-756 and amending I-724).
- A first project while the fleet is near full: exit 8, `repose is at
  capacity. You're number N on the waitlist; we'll email <address> when
  there's room.` (projects.md, "Limits"; DECISIONS I-269).
- Build failed: exit 10, the Nix error verbatim, the fragment line if known,
  and `edit with \`repose config edit\``.
- SSH does not answer within 60s of the API reporting `running` (15 s
  when the command found the machine already running: ps, exec, cp, ssh,
  status, a run or attach that started nothing; a `Connecting to SLUG`
  phase shows after the first failed attempt, I-634): exit 1,
  `Guest is running but SSH did not answer in 60s. \`repose logs --kind
  console\` may show why.`, followed by ssh's last error line. A gateway
  refusal (`Permission denied`, a revoked certificate) during that window
  re-issues the certificate once and keeps waiting (07-cli.md §6,
  DECISIONS I-149).
- Any failed step in the guest: exit 1, `Could not <step>: <why> (<ssh's
  last line>).`, never the raw remote command (I-153).

## Paste an image (I-252)

Claude Code reads a pasted image from the clipboard of the machine it
runs on, so `Ctrl-V` in the guest never sees the laptop's screenshot.
`repose paste [PROJECT] [--window NAME] [--print]` carries it across:

- The CLI reads a PNG from the laptop's clipboard: `pngpaste -`, else
  `osascript` writing `«class PNGf»` to a temp file, on macOS;
  `wl-paste --type image/png` when `WAYLAND_DISPLAY` is set, else
  `xclip -selection clipboard -t image/png -o` when `DISPLAY` is, on
  Linux (the offered types are listed first, so "no image" and "tool
  failed" differ). Windows is refused; WSL is Linux. No image, bytes that
  are not a PNG, over 50 MB (`pasteMaxBytes`, I-842), or no tool: exit 1 before any api call,
  naming the tool to install.
- One ssh command over the project's multiplexed connection (as `cp`)
  writes stdin to `/tmp/repose-paste/<UTC yyyymmdd-hhmmss-ms>.png` (umask
  077: directory 0700, file 0600, owned by `dev`), refusing a directory
  that is a symlink or not `dev`'s, and first deletes pastes over a day
  old and all but the newest 50.
- In the same command, the path goes into the target pane with `tmux
  set-buffer` and `paste-buffer -p`: a bracketed paste when the program
  asked for one, which is how a terminal delivers a dropped file and what
  Claude Code attaches. No Enter. The target is the session's current
  window's active pane, or `=<slug>:<NAME>` with `--window`. A window
  that does not exist leaves the file saved and exits 1 with its path.
- `--print` saves and prints the guest path only.
- Nothing is logged; the path and the image stay between the laptop and
  the guest.

`repose paste` stays for scripts, other windows and a disabled proxy;
the kitty and WezTerm key bindings that ran it left /docs/run-and-attach
when Ctrl+V did the same through the input proxy (I-280).

## A dropped connection attaches again (I-469)

On the input-proxy path (macOS and Linux with a terminal), an attach whose
ssh ends with 255 does not end the command:

```
Connection to ssh.repose.run closed by remote host.

repose: lost the connection to todo-app. Reconnecting; Ctrl-C stops.
```

- The CLI probes with `ssh <alias> true` every second, for up to 2
  minutes, and attaches again to the session (`tmux attach -t <slug>`,
  not the agent window the first attach named), so tmux redraws the
  screen the user left. Keys typed while it waits are dropped; Ctrl-C or
  Ctrl-D stops it.
- A certificate refusal gets a new certificate (a relay ends when its
  certificate expires, I-436); a refusal after a renewal that worked
  ends the wait. A stopped, destroyed, errored or unknown
  project ends the wait at once with the gateway's line.
- An attach that drops again within 5 seconds of a reattach ends the
  command: `the connection to todo-app dropped again at once; giving up.`
- Past 2 minutes: ``could not reach todo-app for 2 minutes. `repose
  attach todo-app` attaches again once it answers.``, exit 255.
- Where the CLI has become ssh (Windows, `REPOSE_INPUT_PROXY=0`, no
  terminal) the command ends with 255 as before.

## Drop a file or paste an image while attached (I-280)

On macOS and Linux, `run` and `attach` run `ssh -t ... tmux attach` on a
pty of the CLI's own (creack/pty; the laptop terminal in raw mode;
SIGWINCH copied to the pty; SIGHUP, SIGTERM, SIGINT, SIGQUIT handed to
ssh; the exit status is ssh's, 128+N for a signal). Input goes through
byte for byte, a lone ESC or a cut escape sequence held at most 30 ms,
with two exceptions:

- A bracketed paste (the guest's tmux 3.7 turns bracketed paste on in the
  laptop terminal whatever the pane runs) whose content is only absolute
  paths of existing regular files on the laptop: backslash-escaped,
  single- or double-quoted, `file://` URIs (empty host or `localhost`),
  separated by spaces or newlines, or one unquoted path with spaces.
  Paths under system directories (`/etc`, `/usr`, `/nix`, ...), paths
  with a hidden component (`~/.ssh/id_ed25519`, `.env`), files named
  like a private key or key store (`id_ed25519`, `*.pem`, `*.p12`, ...),
  files whose first 4 KiB hold a PEM, OpenSSH or PGP private key or start
  an OpenPGP secret-key packet (`.gpg`, `.pgp`), and pastes over 64 KiB
  are text. `.key` is judged by content only (Keynote uses it). The checks apply to the pasted path
  and again to the file it resolves to after every symlink, which is
  what is read (I-468). A read with no paste markers that is only such
  paths is a drop too (a terminal not asked for bracketed paste).
  Each file is copied over the project's multiplexed ssh with
  `repose paste`'s script (same directory, modes, symlink and owner
  refusal, pruning) to `/tmp/repose-paste/<ts>-<n>-<safe name>`, and the
  proxy types a bracketed paste of the guest paths, backslash-escaped and
  space-separated, which Claude Code attaches (checked with Claude Code
  2.1.280). A file inside the checkout the CLI was run from (its git
  toplevel, when that checkout is the project's) whose guest copy under
  `$HOME/<slug>` has the same size is not copied: its guest path is
  typed. Over 20 files or a file over `pasteMaxBytes` (50 MB, the same
  limit a pasted image has, I-842): nothing copied, the original
  paste goes through, and `tmux display-message` says why. A copy is
  named there too ("copied report.pdf to the machine"), so no file
  leaves the laptop unseen (I-468).
- Ctrl+V (0x16, CSI u `118;5u`, modifyOtherKeys `27;5;118~`): the
  clipboard is read as `repose paste` reads it, for up to 2 s, the image
  first. A PNG is copied to `/tmp/repose-paste/<ts>.png` and its path
  typed as above. No image but text on it: the text is typed as a
  bracketed paste, byte for byte what the laptop terminal's own paste key
  sends (I-940). The text comes from `pbpaste`, `wl-paste --no-newline
  --type <t>` or `xclip -selection clipboard -t <t> -o` for the first of
  `text/plain;charset=utf-8`, `UTF8_STRING`, `text/plain`, `STRING`,
  `TEXT` the clipboard offers. One trailing newline is dropped, and paste
  markers inside the text are removed. Text that is only paths of files
  on the laptop, within the 64 KiB the scanner reads, is the drop a paste
  of those paths is: same copy, limits, refusals and status line. Nothing
  on the clipboard, a clipboard that cannot be read, or no tool: the key
  goes on, so vim's block select and readline's quoted insert keep it,
  and answer to Ctrl+Q where they do not. A missing clipboard tool on a
  desktop is said once per session on the tmux status line.

Input typed during a copy waits and follows it in order. A copy that
takes over 0.5 s says so on the status line; nothing is ever written
over the pane. `REPOSE_INPUT_PROXY=0`, Windows, or a stdin or stdout that
is not a terminal: the CLI execs ssh as before. Nothing is logged.

## Choosing the multiplexer (I-502)

```
$ repose run --help
...
      --multiplexer NAME     the multiplexer NAME, tmux or herdr, that runs this machine's terminals from its next start (default: config.toml's default_multiplexer, else tmux)
```

```toml
# ~/.config/repose/config.toml
default_agent = "claude"
default_multiplexer = "herdr"
```

A new project, from a laptop terminal inside herdr:

```
$ cd ~/src/todo-app && repose run
✓ Created todo-app (large, herdr)  0.3s
...
Ready in 38s.
todo-app is in herdr's sidebar. Ctrl-C ends its forwards.
```

Switching a running machine:

```
$ repose run --multiplexer herdr
todo-app uses herdr from its next start; tmux runs until then.
```

- `--multiplexer` is a flag of `run` and `sync`. Values `tmux` and
  `herdr`; anything else exits 2 naming both.
- A new project gets, in order: `--multiplexer`; `default_multiplexer`
  in `config.toml`; `herdr` when `HERDR_ENV=1` is in the CLI's
  environment; `tmux`. A temporary project picks the same way (I-602;
  before, it took tmux from every source but the flag, I-542). The create line
  names herdr (`Created todo-app (large, herdr)`) and says nothing for
  tmux.
- On an existing project `--multiplexer` with another value than the
  project's sends `PATCH /projects/:id {multiplexer}` before anything
  else, and the value stays with the project. A stopped project then
  starts on it, and nothing more is printed. A running one prints the
  line above (with the values swapped for a switch to tmux) and attaches
  to what runs now. The same value as the project's prints nothing and
  sends nothing.
- The api refuses herdr on a base without it (`409`,
  `base_update_needed`, api.md "The base gate"). For an explicit flag or
  config key the CLI prints the api's message and exits 1. For the
  `HERDR_ENV` pick it creates the project with tmux and says nothing.
- `default_multiplexer` never changes an existing project.
- The dashboard shows `herdr` beside the size on a herdr project's page,
  read only.

## herdr projects (I-509, I-510)

The CLI picks a command's path by what runs: it asks the guest, in one
ssh over the connection it holds (a few milliseconds; the
fast path asks too), for `repose-herdr-server`'s `ActiveState`, this
boot's `multiplexer` in `~/.repose/project.json`, and whether a tmux
server answers. First match wins (I-542):

1. The ssh failed: the project's stored `multiplexer`.
2. The unit is `active`, `activating` (systemd's wait before a restart)
   or `reloading`: herdr.
3. tmux answers: tmux. A machine switched while running answers by what
   it runs until its next start.
4. This boot named herdr and neither runs: exit 1 with `herdr is not
   running on todo-app: repose-herdr-server is failed. \`repose stop
   todo-app\` and \`repose start todo-app\` start it again.` No tmux
   attach is tried.
5. Otherwise tmux (a base with no herdr unit included).

The CLI asks only when a prompt or an attach needs the answer; a `sync`
(or `run --no-attach` with no prompt) asks nothing and takes the
project's stored `multiplexer` for the sidebar, or the old value when
that same command switched a running machine (I-542).

| Command | herdr project |
|---|---|
| `repose run`, `repose attach` | the attach rule below |
| `repose run -p "prompt"` | a tab in the checkout's workspace, the agent, the prompt, then the attach rule |
| `repose run --worktree -p "prompt"` | the git worktree as on tmux, `herdr worktree open --path DIR` so herdr groups it under the repository, then the agent in it |
| `repose attach P:CHECKOUT` (I-480) | focuses that checkout's workspace, creating it in `/home/dev/<name>` when missing, then the attach rule |
| `repose ps` | herdr's agents (`herdr agent list` and `herdr workspace list`): `WORKSPACE  AGENT  NAME  STATE`, STATE in `ls`'s words (blocked is `needs_input`, done is `idle`); `--json` gives the tmux shape with `command` and `idle_seconds` null, `tree` the workspace, and `workspace` for one release (I-606); `-q` the names. No cwd, no title. `ps NAME -n N` is `herdr agent read NAME --lines N` |
| `repose attach -w NAME` | `herdr agent focus NAME` first; an agent herdr does not have exits 2 (I-606) |
| `repose paste` | `herdr pane send-text <pane> <path>` into the focused pane (from `herdr pane list`), or into agent NAME's pane with `--window NAME`; no Enter |
| `repose status` | `herdr` after the size in the header; the sessions line drops `tmux clients` |
| `repose ls` AGENTS, dashboard | herdr's agents and states, gone when the pane closes |
| `repose stop` | as on tmux, the `Interrupted ...` line included (I-500); herdr resumes agents with an integration at the next start |
| `repose rm` | also removes the laptop herdr's entry for the machine |
| temporary machine | herdr allowed (I-602): in the sidebar like any machine; closing panes never ends it, it goes at its expiry, and only a working agent holds it past that |

**The attach rule**, first match wins:

1. `HERDR_ENV=1` (a laptop herdr pane), the project is not temporary, and
   the machine is in the laptop herdr's sidebar (the reconcile below has
   just made sure): the CLI prints `<slug> is in herdr's sidebar. Ctrl-C
   ends its forwards.` and stays in the foreground as the session helper
   (port forwards, the browser bridge, MCP forwards) until Ctrl-C, which
   exits 0. With none of those on (`REPOSE_NO_FORWARD=1`, no bridge, no
   MCP forward) it prints `<slug> is in herdr's sidebar.`, runs the carry
   when it has one, and exits 0 (I-598). No client opens inside the
   pane. When the entry is still being added (the reconcile's add, or
   this command's), the CLI waits for that one add, showing `Adding
   <slug> to herdr's sidebar` after half a second; an add that already
   failed in this command is not run again, and the attach takes the
   next rule.
2. `herdr` 0.9.0 or newer on the laptop PATH: `herdr --remote
   <slug>.repose --session default` runs as a child of the CLI, never
   through exec, so the session helper lives as long as it does. herdr's
   bridge reconnects by itself, so the input proxy and the reattacher
   (I-280, I-469) stay off on this path. The exit status is herdr's.
3. Otherwise `ssh -t <slug>.repose herdr` under the input proxy and the
   reattacher, as a tmux attach runs.

Ctrl-C (I-598). Until a client or the helper has the terminal (the
focus step, the sidebar's add and its lock, the choice of rule), Ctrl-C
ends the command at once with `Interrupted.` and exit 130, and stops the
laptop herdr commands it started. In rule 1 the first Ctrl-C takes the
forwards down and exits 0; a second one ends the process at once. In
rule 2 the CLI puts the terminal back as herdr found it when herdr
exits: a herdr killed by a signal leaves no raw mode, alternate screen,
hidden cursor, mouse reporting or bracketed paste behind. Everywhere in
the CLI a second Ctrl-C ends a command whose cleanup is still running
after the first.

**A prompt on herdr** is one ssh script:

1. The folder trust of Claude Code and Codex, as on tmux (I-486, I-544).
2. The workspace for the folder, created when missing: `checkout` for
   the machine's own checkout (one labelled with its directory name, the
   label before I-597, is renamed to it), the worktree's from `herdr
   worktree open`, another checkout's name, or `home` on a machine with
   no checkout. In the checkout it then closes an idle `home` workspace
   (guest-conventions "The checkout", I-596).
3. `herdr agent list` (it prints herdr's JSON answer) picks the name, `claude` or the lowest free
   `claude-N`, and counts the same agent in that workspace (under either
   of its labels). With one
   there, `run` prints `Another claude tab is open; two agents share one
   working tree. \`repose run --worktree\` gives the next one its own.`
4. `herdr tab create --workspace W --cwd DIR --label NAME --no-focus`.
   The Claude Code login (no prompt, I-486) creates the tab with
   `--focus` instead and starts claude with `herdr pane run`, which
   gives the pane no agent name, so the attach lands in that tab.
5. `herdr agent start NAME --kind AGENT --pane P --timeout 300000`; on a
   timeout, `herdr agent wait NAME --until idle --until blocked` again
   until 30 minutes have passed (a first dev-shell build).
6. A pane that settles on `blocked` gets no prompt: `run` names the tab
   and attaches, or exits 1 with `--no-attach` (I-486).
7. `herdr agent prompt NAME "<prompt>" --wait --until working --until
   blocked --timeout 10000`.

**The laptop's sidebar** (I-510). With `herdr` 0.9.0 or newer on the
laptop PATH and repose's `Include` in `~/.ssh/config`, `run`, `attach`,
`sync`, `rm` and every certificate refresh reconcile herdr's machine list: a
running herdr project with no entry gets `herdr machine add
<slug>.repose --label <slug> --remote-session default` in the
background (it never delays `Ready in`; a certificate refresh, which
`ssh-prepare` may run in a process that ends at once, only removes,
I-542); an entry whose target is
`<slug>.repose` and whose slug is no live project goes (a destroy from
the dashboard, another laptop or an expiry); anything else, including an
entry you disabled, stays. A stopped machine keeps its entry, and herdr
shows the gateway's "stopped" line until you start it. Temporary
machines are added too (I-602). Each add reads herdr's list again under
`~/.config/repose/herdr-sidebar.lock`, so two commands at once make one
entry, and the reconcile removes all but one entry for a live slug (the
enabled one kept). An attach that execs ssh in place of the CLI (no
input proxy) waits up to 10 s for adds in flight first. A command that
read no project list from the api (the fast attach, I-223) adds its own
project and removes nothing, with no api call. Nothing is printed
unless an add fails, once:
`Could not add todo-app to herdr's sidebar: <herdr's last line>`. An
add that fails while an attach holds the terminal prints after the
attach returns, never over the pane (I-542). Other projects are added
by their stored `multiplexer`, since the api has no other answer; the
current one by the guest's (I-542).

**Messages.** The session helper and the CLI send what they show inside
the session (`Time zone set to ...`, forwards, carry notices) through
`herdr notification show repose --body "<text>"` on herdr, where tmux
uses `display-message`; a script that does not know the multiplexer
uses herdr when `repose-herdr-server` is active, else tmux, so a tmux
started inside a herdr pane does not take the message.
herdr shows them only when the guest's herdr config sets `[ui.toast]
delivery = "herdr"` (its default is off, I-542). The base seeds it in a
new `config.toml` (I-564). In the sidebar path
(rule 1) the helper runs in the CLI's own pane, and its messages print
there. With no herdr client attached nobody sees them, as with tmux.

**Old CLIs.** A CLI from before I-509 runs `tmux attach` on a herdr
machine and gets tmux's `no server running`. The release notes name the
CLI version herdr needs. The public docs (/docs/tutorial-herdr,
run-and-attach, troubleshooting) name the test instead, a `repose run
--help` that lists `--multiplexer`, which holds whichever release ships
it (I-542). The api cannot tell an old CLI apart.

## ps, exec and ssh (I-274, I-275)

- `repose ps [PROJECT]` is one ssh over the project's connection:
  `date +%s`, the home folder and the checkout, and `tmux list-windows`
  with index, name, `pane_current_command` (the process name, never its
  arguments), `window_activity`, `window_active`, `@repose-state` and
  `pane_current_path`. Idle time is the guest's clock minus the activity
  time, so a skewed laptop clock does not matter. STATE is
  `@repose-state`, else the api's sample for the window when under two
  minutes old (I-606); a window named after an agent with a shell in
  front has none, since its agent exited (I-631). TREE is the pane's folder as `checkout`,
  `worktree-N` or `~/PATH`, worked out on the laptop. `-q` prints names,
  `--json` the records, one shape on tmux and herdr (I-606). With a
  WINDOW (or `-w`), or `-n N`, it prints the window's last lines from
  `tmux capture-pane -p -J -S -N` (herdr: `herdr agent read --lines N`),
  trailing blank rows dropped. Nothing is logged.
- `repose run [PROJECT] -w WINDOW -p TEXT` (I-639) runs as `run` does up
  to the agent step, then types TEXT and Enter into the window (`tmux
  send-keys -l`, then `Enter`; herdr: `herdr pane send-text` and
  `send-keys enter` on the agent's pane, since `herdr agent prompt`
  refuses a blocked agent) instead of starting an agent, and attaches to
  it unless `-d`. A window the session does not have exits 2 with
  the line `attach -w` prints for it.
  `-w` needs `-p` and refuses `--worktree` and `--agent` (exit 2).
- `repose stop [PROJECT] -w WINDOW` (I-639) closes one window (`tmux
  kill-window`; herdr: `herdr pane close`) and leaves the machine
  running. It asks first, or needs `--yes` off a terminal, when the
  sample shows that window's agent working or waiting. On tmux, the same
  ssh first reads the window's folder: when it is a linked worktree named
  `<checkout>-worktree-N`, its branch, tip, `git status --porcelain`
  count and the other windows working in it. After the close, with no
  file listed and no other window there, the CLI runs stop's fetch in the
  project's laptop folders, and when a ref in one of them contains the
  tip it runs `git worktree remove` from the checkout. The branch is
  kept. The line says what happened: `Closed claude-2 on todo-app and
  removed its worktree ~/todo-app-worktree-2.`, or `...; its worktree
  ~/todo-app-worktree-2 stays: REASON.` with REASON `claude-3 is working
  in it`, `2 files not committed` or `worktree-2 is not fetched to this
  laptop`. `-w` takes one PROJECT and refuses `--unused` and
  `--no-snapshot` (exit 2).
- `repose exec [PROJECT] [--] CMD...` runs, over ssh, `cd` into the
  checkout (the home directory when the machine has none, I-368), `/etc/profile.d/repose.sh`, then
  `/etc/repose/devshell.sh` (the agent wrappers' loader, I-259) or, on an
  older base, `direnv export bash`, then `exec` of the arguments, each
  single-quoted; a single word with a space in it is `sh -c WORD`
  (I-1232), so a quoted command line runs in the machine's shell. A
  word that is this laptop's home or under it gets a stderr line with
  the whole command to type, the word quoted as `'~/...'` (I-1048,
  I-1232). No stdin without `-i`, a remote tty only with `-t`
  (`ssh -tt`). Once the command runs, repose exits with its status; repose's
  own codes only come before, with a message. The `--` is optional
  (I-411): flags stop at the first word, so the command's own flags pass
  through; with no `--` and no `--project`, a first word that is one of
  the account's slugs is PROJECT, and that word alone is refused (exit 2).
  A `--` after one word and `-i`/`-t`/`--workdir DIR` only is the old
  PROJECT separator; any other `--` is the command's. `--workdir DIR`
  (I-608) runs it in `checkout`, `worktree-N`, `~/PATH`, `/PATH` or a
  path inside the checkout; a missing folder exits 2 before the command.
- `repose ssh [PROJECT]` replaces the CLI with `ssh -t <slug>.repose` running
  a login shell in the checkout, outside tmux.
- All three need a running project (exit 5 otherwise) and ensure the
  certificate and config the way `attach` does.

## Depends on

Workstreams 07 (cli), 05 (projects, certs, ops), 04 (guestd SetupProject,
tmux control, send-keys idle wait), 02 (guest base, wrappers), 06 (gateway),
12 (build streaming).

## Deferred

Worktrees by default (DECISIONS R4-10 chose warn-and-proceed; I-253 made
`--worktree` opt-in). A command that lists or removes worktrees. Queueing prompts for
when the current agent finishes. Web terminal in the dashboard (R4-18).
