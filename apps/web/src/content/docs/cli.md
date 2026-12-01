---
title: CLI reference
description: Every repose command and flag, config.toml, environment variables and the files the CLI keeps.
section: Reference
order: 40
---

`repose --help`, `repose help COMMAND` and `repose COMMAND --help` print the same in your terminal. A mistyped command gets a suggestion and exit code 2:

```
$ repose lss
unknown command "lss" for "repose"
Did you mean `repose ls`?
`repose --help` shows its usage.
```

Words other CLIs use lead to the repose command: `up`, `create`, `new` and `init` to `run`, `connect` to `attach`, `shell` to `ssh`, `down` to `stop`, `port`, `forward` and `tunnel` to `open`, `env` to `secrets`, `undo` to `restore`, `copy` to `cp`. A mistyped subcommand gets the same answer with `--help` after it. So does a mistyped flag, or another tool's spelling of one: docker's detach flag on `run` names `-d`, and a force flag on `stop` names `-y`.

## Which project

Commands that act on a project take it from the `PROJECT` argument, `--project NAME`, then `REPOSE_PROJECT`; an argument and a `--project` that disagree exit 2. Otherwise it's the folder you're in: the project with this checkout's git remote, or the machine [last made there](/docs/lifecycle#a-second-machine-for-the-same-repository) in a folder with no remote. [A home folder belongs to no project](/docs/lifecycle#from-your-home-folder), so a command there has to name one.

A command whose usage names the project takes it there or as `--project`. A few take other words in that place, so the project is `--project` alone: `open`, `secrets set`, `secrets rm`, `secrets import`, `secrets choose`, `config apply`, `mcp forward` and `mcp rm`; `cp` names it in `PROJECT:PATH` or `--project`. `ls`, `login`, `logout`, `notify`, `version` and `completion` act on no project and exit 2 when given `--project`.

`PROJECT:CHECKOUT` names [another checkout](/docs/run-and-attach#several-repositories-on-one-machine) `run --on` added to the machine. `run`, `attach`, `sync`, `exec`, `ssh`, `code`, `rm`, `mcp list`, `mcp forward` and `browser bridge` take it; every other command refuses it with exit 2.

Global flags: `--project NAME`, `-v`/`--verbose` and `--version`. `-v` writes a line to stderr for each request, with its status, duration, request ID and the body of a refusal, and one for each `ssh` the command runs; never a token or a header.

## Working on a project

### `repose run [PROJECT]`

Create or start this checkout's machine and [attach](/docs/run-and-attach). PROJECT is the machine of that name, created if there is none: [a second machine for this checkout](/docs/lifecycle#a-second-machine-for-the-same-repository), or one for a folder with no git remote. A new machine gets a copy of your checkout; in a folder that isn't a git repository, `run` [offers to make one](/docs/sync#repositories-the-sync-cant-handle). One that already has it is left as it is, and `run` says when your laptop has work to send with `repose sync`. On an [older machine](/docs/machine#older-machines), a changed configuration file at the repository's root is applied in the background. `run` and `attach` write your CLI's version to `~/.repose/cli-version` on the machine, so an agent there can tell when your CLI is older than these docs.

On a computer that has never logged in, `run` logs you in first, at a terminal; that login makes your account.

Starting a machine needs a [plan](/docs/billing) or a [host of your own](/docs/own-hardware). On an account with neither, `run` asks where the machine runs:

```text
Where should todo-app run?
  1. Repose cloud: 7-day free trial; runs while your laptop is closed
  2. Your own hardware: 14 days free, then $10/month
     on a Linux box or Mac mini you leave on
Choose 1 or 2:
```

`1` opens the billing page, prints `Waiting for a plan at https://repose.run/billing...` and waits up to 30 minutes for you to choose a plan, then creates the machine; if the plan you choose there is Own hardware, it goes on as `2` does. `2` says to install repose on your Linux box or Mac mini and run `repose host add` there; your [14 days free](/docs/billing#the-14-days-free) start once it joins. It prints `Waiting for a host to join your account...` and waits until a host joins, or until Ctrl-C, then creates the machine there; if you choose a cloud plan meanwhile, it creates the machine on repose's servers at once. Once the 14 days have been used, `2` opens the billing page for the Own hardware plan first. Where this computer can be a host it says so in one more line, and on a laptop it says that closing the lid puts its machines to sleep. Any other answer asks again. When repose's servers have no free seat, `1` reads `full now; the billing page has the waitlist`. Off a terminal, or when input ends without an answer, it exits 7:

```text
Could not start todo-app: no cloud plan and no host of your own.
Cloud at https://repose.run/billing, or 14 days free: repose host add
```

An account that has a host already but no plan, or a `run --host`, is not asked: `run` opens the billing page and waits for a plan, and off a terminal exits 7 with the api's sentence.

| Flag                      | What it does                                                                                                                                                                                                                                                      |
| ------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `-p`, `--prompt PROMPT`   | Start an agent on PROMPT, which it takes as its first turn. On a machine where Claude Code has no login yet, the window opens on the login and PROMPT is typed in after it.                                                                                                               |
| `--agent NAME`            | `claude`, `codex`, `opencode`, `gemini`, `agy` or `pi`, for `-p`. Default: the project's agent, set at creation from [`default_agent`](#config-toml). Without `-p`, NAME becomes the project's agent.                                                                      |
| `-d`, `--no-attach`       | Don't attach afterwards. With `-p`, print the window the agent is in (`Window: claude-2`, or `Tab:` on herdr). If Claude Code has no login on the machine yet, exit 1 without typing the prompt.                                                                                       |
| `-w`, `--window WINDOW`   | Type PROMPT and Enter into that agent's window instead of starting an agent: an answer to a permission prompt (`-p 1`) or a follow-up. WINDOW is a name or number as `repose ps` shows it, or on herdr an agent's name; one the session doesn't have exits 2. The attach opens on it. Not with `--worktree` or `--agent`. |
| `--worktree`              | Start the agent in its own git worktree. Needs `-p`.                                                                                                                                                                                                              |
| `--no-sync`               | Don't copy the checkout, even into a new machine. Your tool logins and git identity are still copied.                                                                                                                                                              |
| `--size tiny\|small\|large\|xl` | Size of a new project, or of a stopped one this command starts. Default: [`default_size`](#config-toml). A `tiny` gets none of [your laptop's tools](/docs/machine#your-laptops-tools-come-along) or Claude plugins. A machine of another size exits 2 and names `repose resize`, unless it's stopped; a stopping one is waited out first. On [hardware of your own](#your-own-hardware) a machine has no size: the flag is accepted, changes nothing, and stderr says so in one line (`--size is ignored: todo-app runs on your host mac-mini, where a machine has no size and the host gives it its memory and cores.`).                                                              |
| `--host NAME`             | Where a new machine is made: one of [your hosts](#your-own-hardware) by name, or `repose` for repose's servers. Default: your host when you have one (with several, the one with the most room), else repose. A named host that is still installing is waited for ([Adding it](/docs/own-hardware#adding-it)); one that is offline or full refuses with exit 8 and its state, and the machine is not made on another. Without `--host`, when your host is offline, full, still installing or does not run your kind of machine and your plan runs machines on repose's servers, `repose run` says so in one line and asks `Run it on repose's servers instead? [y/N]`; no exits 1 with `Not created.`, and with no terminal it does not ask and the refusal ends `Run it on repose's servers: repose run --host repose`. A name you have no host under exits 2. A machine stays on its host for life, so on a project that exists this exits 2 whatever it names. `--host repose` needs a plan that buys memory on repose's servers; without one it exits 7.                                                               |
| `--on PROJECT`            | Add this folder to PROJECT's machine as [another checkout](/docs/run-and-attach#several-repositories-on-one-machine), beside its own.                                                                                                                               |
| `--temp [DURATION]`       | A new [temporary machine](/docs/lifecycle#temporary-machines), destroyed with no snapshot after DURATION (`10m` to `24h`, or `1d`; default `24h`). `--temp 3h` works anywhere among the arguments; a duration spelled with a word, such as `3hr`, exits 2. [Your laptop's tools](/docs/machine#your-laptops-tools-come-along) and Claude plugins are not installed on it.                                                                  |
| `--bridge`                | Also [bridge your Chrome](#repose-browser-bridge-project) to the machine while attached.                                                                                                                                                                           |
| `--bridge-allow HOST`     | Bridge, and let the agents use only this site in your Chrome: the `--allow` of `repose browser bridge`. Repeatable; `*.example.com` is `example.com` and its subdomains.                                                                                           |
| `--no-personal`           | On an [older machine](/docs/machine#older-machines), keep your account's configuration file off it from now on: a new one is created without it, and one that has it switches without it in the background.                                                                                   |
| `--multiplexer NAME`      | `tmux` or `herdr`: what runs the machine's terminals, from its next start, and it stays with the project. Default: [`default_multiplexer`](#config-toml).    |
| `--session [ID]`          | Bring one of this laptop's [Claude Code conversations](/docs/agents#continue-a-conversation-on-the-machine) to the machine and open a window on it with `claude --resume`. ID is a whole conversation id, its start or its end; bare, it's this checkout's newest, and the line names the one it chose. [`repose sessions`](#repose-sessions) lists them. A window already open on that conversation is used instead of a second one. Not with `-w`, `--worktree`, or `--agent` naming another agent. |

### `repose attach [PROJECT[:CHECKOUT]] [WINDOW]`

Attach to the project's session, on its current window, without syncing. WINDOW (or `-w`/`--window NAME`) opens on that window instead: a name or number as `repose ps` shows it, or on herdr an agent's name. If a project resolves, one word that names none of your projects is WINDOW. A window the session doesn't have exits 2, as does the name of an agent that runs outside any terminal: `claude runs outside tmux on todo-app; open it where it was started.`

A machine that isn't running comes up first, as [`repose start`](#repose-start-project) does. A machine being removed, or one stopped for running a miner, exits 5.

A herdr project attaches in [three ways](/docs/run-and-attach#herdr-instead-of-tmux). `--bridge` [bridges your Chrome](#repose-browser-bridge-project) to the machine for as long as you're attached; `--bridge-allow HOST` does that with an allowlist. `--session [ID]` brings a [Claude Code conversation](/docs/agents#continue-a-conversation-on-the-machine) from this laptop and attaches to the window it opens on it, as on `run`; not with `-w`.

If the connection drops while you're attached, `run` and `attach` print `repose: lost the connection to todo-app. Reconnecting; Ctrl-C stops.` and [come back on their own](/docs/run-and-attach#detach-and-come-back). Keys you type while it waits are dropped. With `REPOSE_NO_INPUT_PROXY=1`, the command ends with exit code 255 instead.

### `repose sync [PROJECT]`

Copy this checkout's [current work](/docs/sync) over the machine's checkout, without attaching. It starts the machine if needed, and never makes one on its own: with no machine for the checkout, or none named PROJECT, on a terminal it asks `No machine for this checkout. Create todo-app (large: 2 cores, 8 GB) and sync to it? [y/N]`, where no or Enter creates nothing and exits 1; without a terminal it exits 4 with ``No repose machine for this checkout; `repose run` creates one.`` `--temp` asks for a new temporary machine, so it makes one without the question. It only sends; `git fetch repose` brings [the machine's commits back](/docs/sync#getting-work-back).

It writes nothing and exits 6 when the machine changed files your laptop changed too, and names them, or when the machine's checkout is in the middle of a merge, rebase, am, cherry-pick, revert or bisect. From a terminal it asks which copy to keep before it stops. Changes the machine made to any other file stay where they are ([When the machine has changes of its own](/docs/sync#when-the-machine-has-changes-of-its-own)). In your home folder it exits 2. In a folder that isn't a git checkout it [offers to make one](/docs/sync#repositories-the-sync-cant-handle): a no exits 1, and without a terminal it exits 2.

| Flag                      | What it does                                                       |
| ------------------------- | ------------------------------------------------------------------ |
| `--stash-machine`         | Move the machine's uncommitted changes, untracked files included, to its git stash before syncing. The summary names the stash commit. |
| `--discard-machine`       | The same, and also end a merge, rebase, am, cherry-pick, revert or bisect in progress there. |
| `--size small\|large\|xl` | Size of a new or stopped project, as on `run`.                     |
| `--temp [DURATION]`       | A new temporary machine, destroyed after DURATION (default `24h`). |
| `--multiplexer NAME`      | `tmux` or `herdr`, from the machine's next start, as on `run`.     |
| `--session [ID]`          | Bring one of this laptop's [Claude Code conversations](/docs/agents#continue-a-conversation-on-the-machine) to the machine. `sync` starts no agent, so it prints `Conversation 907f3a2c is on the machine.` and leaves `claude --resume` to you. |
| `--json`                  | Print the project as JSON when done; the text goes to stderr.      |

`--stash-machine` and `--discard-machine` were `--stash-remote` and `--discard-remote`, which still work for one release. `repose run` given any of them exits 2 and names this command.

### `repose ps [PROJECT] [WINDOW]`

The project's windows, without attaching. Needs the machine running.

```
$ repose ps
WINDOW      COMMAND  STATE        TREE        ACTIVE
0:shell     bash     -            checkout    3h ago
1:claude*   claude   working      checkout    now
2:claude-2  claude   needs input  worktree-1  12m ago
```

WINDOW is the window's number and name, with `*` on the one `attach` opens on. COMMAND is the program in the window's active pane, its name and never its arguments. STATE is the [agent's state](/docs/agents#agent-states); `-` is a window with no agent, or one whose agent exited or never reported. TREE is the folder the window works in, `checkout`, `worktree-N`, `~/PATH`, or the path itself outside your home folder, as [`exec --workdir`](#repose-exec-project-checkout-command-arg) takes it. ACTIVE is how long since the window last printed. `-q`/`--quiet` prints the names alone, one per line. An agent outside any terminal ([Agent states](/docs/agents#agent-states)) is a row after the windows, `no terminal` under WINDOW and the agent under COMMAND; `-q` leaves it out.

A herdr project lists herdr's agents instead, under `WORKSPACE`, `AGENT`, `NAME` and `STATE`, with `*` on the focused one.

With WINDOW (or `-w`/`--window NAME`), it prints that window's last 20 lines instead, unwrapped; `-n`/`--tail N` for N lines, 1 to 10000. `-n` without a window prints every window's, each under a `==> 1:claude <==` line. On herdr, WINDOW is an agent's name. Where a project resolves, one word that names none of your projects is WINDOW: `repose ps claude-2` in the checkout.

`--json` gives one shape on tmux and herdr: `name`, `agent`, `command`, `agent_state`, `tree`, `focused` and `idle_seconds`, with `null` where the multiplexer can't say (`command` and `idle_seconds` on herdr; `agent` and `agent_state` for a window with no agent). `agent_state` spells `needs input` as `needs_input`, and reads `unknown` where an agent exited or never reported, which the table shows as `-`. `state` repeats `agent_state`, except on herdr, where it keeps herdr's own word (`blocked`, `done`) for this release. For this release it also keeps the old keys: `index`, `current` and `activity` on tmux, `workspace` on herdr. A tmux agent's row has `terminal`, `tmux:NAME`. An agent outside any terminal has `name` empty, `command` null and `agent_id`, an id that stays the same while it runs.

### `repose exec [PROJECT[:CHECKOUT]] [--] COMMAND [ARG...]`

Run one command in the checkout on the machine, with your secrets and the project's [dev environment](/docs/machine#the-projects-dev-environment), as an agent there has them. Output streams back and the exit code is the command's. Needs the machine running. The command is passed word for word, its own flags included, and no shell expands it, apart from a leading `~` (below). One quoted word with spaces in it, `'cat ~/out/report.txt | head'`, is a command line and runs in the machine's shell, with its `~`, pipes and globs. If the first word names one of your projects, it is PROJECT; that name with no command after it exits 2. To run a command that has a project's name, put `--` before it. Put `exec`'s flags before the command.

```
$ repose exec npm test
$ repose exec todo-app git log --oneline -3
$ repose exec -it psql
$ repose exec sh -c "npm run build && npm test"
$ repose exec todo-app ls '~/out'
$ repose exec todo-app 'cat ~/out/report.txt | head'
```

A word that is `~` or starts with `~/` is the machine's home, `/home/dev`, as in `--workdir` and [`repose cp`](#repose-cp-src-dst). Quote it: unquoted, your own shell expands it to your laptop's home first, and that path isn't on the machine. repose says so when it sees one, with the command to type. For a literal tilde, run a shell yourself.

`-i`/`--interactive` passes your input to the command; `-t`/`--tty` gives it a terminal. Without either, the command reads nothing. Pass both for anything interactive.

`--workdir DIR` runs the command in DIR instead of the checkout: `worktree-N` for a `--worktree` agent's worktree, `checkout`, `~/PATH`, `/PATH`, or a path inside the checkout, each of the first two with an optional `/SUBDIR`. A folder that isn't there exits 2 before the command runs.

```
$ repose exec --workdir worktree-1 npm test
```

### `repose ssh [PROJECT[:CHECKOUT]]`

Open a login shell in the checkout on the machine, outside the session `attach` opens; `exit` ends it. A machine that isn't running comes up first, without a sync, as with `attach`. A command after PROJECT exits 2 and names `repose exec`.

### `repose code [PROJECT[:CHECKOUT]]`

Open the project's checkout, `/home/dev/<folder>` ([Where the checkout is](/docs/sync#where-the-checkout-is)), in an editor on your laptop, over [SSH](/docs/ssh-and-editors) to `<project>.repose`. A machine that isn't running comes up first, as with `attach`. It uses VS Code (`code`) if it's installed, else Cursor (`cursor`), else Zed, whose command is `zed` or `zeditor`; on a Mac it also looks in `/Applications` and `~/Applications`. A named editor that isn't installed exits 1, as does having none of the three. Under WSL it refuses an editor whose command is the Windows app, which would connect with Windows' `ssh` ([Windows](/docs/ssh-and-editors#windows)).

`--editor claude` opens a new [Claude Desktop](/docs/ssh-and-editors#claude-desktop) session on the machine, in the checkout, through Desktop's `claude://code/new` link. It is used only when named, since nothing on the laptop shows whether Desktop is installed. With no display to open the link on, it prints the link: `Open this link on the computer with Claude Desktop: claude://code/new?ssh_host=todo-app.repose&ssh_folder=/home/dev/todo-app`. Under WSL it refuses, as for an editor installed on Windows.

```
$ repose code todo-app
Opening todo-app.repose:/home/dev/todo-app in VS Code
```

| Flag              | What it does                                                                                                                              |
| ----------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| `--editor EDITOR` | `code`, `cursor`, `zed` or `claude`. Default: `REPOSE_EDITOR`, else `editor` in config.toml, else the first found of `code`, `cursor` and `zed`. |

### `repose open [LOCAL:]PORT`

Forward one port to your laptop and open it in the browser, until `Ctrl-C`. Needs the machine running. Works for servers on `127.0.0.1`, `0.0.0.0` or `::1`. With nothing listening on the port yet, `open` says `Nothing on todo-app is listening on port 3000 yet; the forward reaches it once it listens on 127.0.0.1 or 0.0.0.0.` and forwards to `127.0.0.1` anyway. The laptop port is PORT, or LOCAL with `repose open 8080:3000`; when it's taken, a free one, and `open` says which. The database ports 5432, 3306, 6379 and 27017 open no browser. If the connection drops, `open` reconnects on the same laptop port, for up to 2 minutes.

| Flag           | What it does        |
| -------------- | ------------------- |
| `--no-browser` | Print the URL only. |

`--local-port N`, the old form of `LOCAL:`, still works.

### `repose browser [PROJECT]`

Watch the agents' [browser](/docs/machine#browser) on the machine and take it over. It starts the machine's desktop view, forwards it in the background to laptop port 6080, or a free one when that's taken (each machine you watch gets its own port), and opens the link in your browser. The view is the size of your tab and sleeps after 30 idle minutes; opening the page again wakes it. Needs the machine running.

| Flag           | What it does         |
| -------------- | -------------------- |
| `--no-browser` | Print the link only. |

`repose open --desktop`, and `--no-open` and `--stop` on `repose browser`, are old names and still work.

### `repose browser stop [PROJECT]`

Stop the view on the machine and the forward on your laptop. The [agents' browser](/docs/machine#browser) keeps running. On a stopped machine it clears the laptop's forward alone.

### `repose browser bridge [PROJECT]`

Let the agents on the machine browse in [your laptop's Chrome](/docs/your-chrome), with your logins and extensions, until `Ctrl-C`: their [browser tools](/docs/machine#browser) drive it instead of the machine's own.

```
$ repose browser bridge
Chrome 144 → todo-app: the agents there browse in your Chrome now,
with your logins. Ctrl-C hands them back the machine's browser.
Chrome asks you to allow each new connection.
Pages the agents open are listed below (host and path only).
An agent on todo-app is in your Chrome.
14:03:21  admin.internal.example/signups
```

Needs the machine running, and Chrome 144 or newer with [its remote debugging switch](/docs/your-chrome#once-turn-chromes-switch-on) on.

| Flag                  | What it does                                                                                                                                                                  |
| --------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--allow HOST`        | Let the agents use only this site: other tabs are hidden from them and other sites fail. Repeatable, or comma-separated; `*.example.com` is `example.com` and its subdomains. |
| `--cdp URL`           | Bridge a browser started with a remote debugging port instead (`http://127.0.0.1:9222`): any Chromium, no switch, no dialogs.                                                 |
| `--user-data-dir DIR` | The profile directory of a Chrome that isn't Google Chrome's default one (Chromium, Brave, Edge, a second profile).                                                           |
| `--no-inspect`        | Don't open `chrome://inspect` when remote debugging is off; print what to do and wait. `--no-browser` is its old name.                                                        |

[Stop it](/docs/your-chrome#stop-it) has what ends a bridge, and why only one reaches a machine at a time.

### `repose mcp forward NAME...`

Let the agents on the machine use [MCP servers](/docs/agents#mcp-servers) that run on your laptop, until `Ctrl-C`. NAME is a server in your laptop's Claude Code config (this project's servers, then your user scope), Claude Desktop config (macOS), Codex config or Gemini CLI settings, or the command after `--`, which goes with one NAME. It runs on your laptop, with your apps, files and tokens. `${VAR}` in its config comes from your laptop's environment, and a `${VAR}` that environment lacks stops the forward before it starts. Only servers that start with a command can be forwarded; an HTTP server on your laptop can't be yet. Each agent session on the machine gets its own copy, and each call is printed here by agent and tool.

```
$ repose mcp forward apple-notes
apple-notes: forwarded to todo-app (12 tools). Agents already
running list it after a restart. Ctrl-C ends it.
claude called apple-notes.search_notes
```

```
$ repose mcp forward notes -- node ~/mcp/notes.js
```

Needs the machine running; a machine that stops ends the forward with exit code 5. The agents keep listing NAME after `Ctrl-C`; until the next forward, its tools answer that your laptop isn't connected. A laptop that goes to sleep brings the same answer within about 20 seconds. A dropped connection is named once and retried. A second forward of the same NAME takes over from the first. `[mcp] forward` in [config.toml](#config-toml) forwards servers whenever you're attached.

`--remove` is the old form of `repose mcp rm NAME`.

### `repose mcp rm NAME...`

Alias `remove`. Take forwarded servers off the machine's agents; they drop them at their next start. Needs the machine running. A NAME the machine has no forward for exits 1: `todo-app has no forwarded MCP server named linear.`

### `repose mcp list [PROJECT]`

Every MCP server the agents on the machine have, and the ones your laptop kept. Alias `repose mcp ls`, and `repose mcp` alone. It starts no server. Needs the machine running.

```
$ repose mcp list
NAME         FROM     AGENTS                           STATE
playwright   repose   claude codex gemini opencode pi
linear       laptop   claude codex gemini opencode pi  needs LIN_TOKEN
xcode        laptop   none                             an Apple app
notes-db     project  claude                           ~/todo-app
apple-notes  forward  claude codex gemini opencode pi
my-db        machine  claude
```

FROM is `repose` for the [browser tools](/docs/machine#browser) and your [connectors](/docs/connectors#what-the-agents-see), `laptop` for a server copied from your laptop's Claude Code or kept there (AGENTS `none`, the reason in STATE), `project` for a checkout's `.mcp.json` (Claude Code only), `forward` for [`repose mcp forward`](#repose-mcp-forward-name), and `machine` for one you added on the machine. STATE is empty when the server needs nothing. It starts with the checkout for a server that belongs to one (`~/todo-app`), reads `laptop not connected` for a forwarded server whose laptop is away, gives a connector's grant (`no grant`, `grant ends 18:00 UTC`) or why your own server of its name wins (`yours wins: laptop`), and names each agent that lacks the server with why (`codex: ~/.codex/config.toml is a link, which repose does not write`). A file repose had to leave out, such as a `laptop.json` that doesn't parse, is named on stderr after the rows. Piped, each server is one tab-separated `NAME FROM AGENTS STATE` line with no header.

| Flag     | What it does                                                                                                                                                                                           |
| -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `--json` | The machine's answer as it sent it: a `servers` array with `name`, `from`, `agents` and `state`, the `checkout`, `needs`, `missing` and `skipped` behind STATE, `connector` on a connector's row or one it adopted, and `problems` for the files left out. |

### `repose cp SRC... DST`

Copy files with `scp`. One side names the machine: `PROJECT:PATH`, or `:PATH` for this checkout's project. A relative path on the machine starts in its checkout, or in `/home/dev` on a machine with no checkout. A directory copies with its contents. Several sources go into the directory `DST`, so a shell glob works: `repose cp ./Fwd_* todo-app:/tmp/`. Sources sit on one side and name one project; anything else exits 2. Needs the machine running.

### `repose paste [PROJECT]`

Copy the image on your clipboard, up to 50 MB, to `/tmp/repose-paste/` on the machine and paste its path into the active pane on tmux, or herdr's focused pane. The path is pasted; you press Enter. Needs the machine running. It exits 1 with no image on the clipboard, and on Linux with no clipboard tool, where the message names `wl-clipboard` on Wayland or `xclip` on X11.

| Flag            | What it does                                                                          |
| --------------- | ------------------------------------------------------------------------------------- |
| `--window NAME` | Paste into this tmux window (name or number), or this herdr agent's pane, instead.    |
| `--print`       | Copy the image and print its path on the machine; paste nothing. Not with `--window`. |

### `repose sessions`

List the [Claude Code conversations](/docs/agents#continue-a-conversation-on-the-machine) this laptop has in this checkout, newest first. It reads your `~/.claude/` and asks no machine and no server. In your home folder it exits 2, as `--session` does: a conversation belongs to a checkout.

```
$ repose sessions
ID        LAST USED     FOLDER  TITLE
907f3a2c  2 hours ago   .       Payments refactor
4d1be880  3 days ago    web     Make the table sortable
```

FOLDER is where in the checkout the conversation ran, and the machine gets it in the same place. TITLE is the title you set in Claude Code, else the one it wrote, else the conversation's first prompt. `-q`/`--quiet` prints the whole ids, one per line; `--json` gives `id`, `cwd`, `title`, `at` and `bytes` per conversation.

### `repose scan [DIR]`

List what the next `repose run` would install on the machine, and why. Installs nothing. DIR defaults to this checkout's root. The list comes in two halves: your laptop's global tools, and the commands the project's scripts call that neither the machine's base nor the project's own dependencies provide. The project half ends with the version pins it found: Node, Ruby and Java with the version the machine gets, through mise on an Ubuntu machine. It reads which machine the checkout belongs to; on an [older machine](/docs/machine#older-machines), its configuration files take over a half; a `skipped:` line says which half and why. Logged out, or when the server doesn't answer, it reads the laptop's copy of the account's file and says the account wasn't checked. `--json` prints `laptop`, `project`, `node`, `ruby`, `java` and `skipped`.

## Projects

### `repose ls`

Every project in a table. `*` after a name marks the project a command run here with no `PROJECT` acts on ([Which project](#which-project)). `repose projects`, the old name, still works.

STATE reads `running paused` or `running frozen` for a machine repose [rests while idle](/docs/lifecycle#paused-and-frozen-machines).

AGENTS names the agent and its [state](/docs/agents#agent-states), with how long one that needs input has waited: `claude: needs input 4h`. A `?` means the machine's last report is two minutes or older, and never appears on a paused or frozen machine, whose agents can't have moved on. Several agents are counted by state, needs input first, with the longest wait: `2 agents: 1 needs input (4h), 1 working`.

SIZE is the size. While a listed machine is on [hardware of your own](#your-own-hardware) the column is MEMORY: such a machine has no size, so its cell is what it uses while it runs (`1.4 GB used`) and `-` when it is stopped; on a Mac it is what macOS gives up for the machine (`3.9 GB held`, `0 B held` while it rests as a save), and a machine on repose's servers keeps its size there ([What fits](/docs/own-hardware#what-fits-on-a-mac)). HOST is a column only while a listed machine is on hardware of your own: the host's name for a machine on one of yours, `repose` for one on repose's servers. LEFT is a column only while a temporary machine is listed: its time left, or `up` once that has run out ([Temporary machines](/docs/lifecycle#temporary-machines)). DISK is a column only while a listed project's disk is 90 percent full or more, and reads `93% full`.

A line under the table names each running project nobody has used for a day ([Unused machines](/docs/lifecycle#unused-machines)). Another names each project whose newer base is ready for its next restart, and another each machine repose stopped because its host of your own ran out of memory ([What fits](/docs/own-hardware#what-fits-on-a-mac)). A running machine that has not answered for about three minutes has `running not answering` under STATE and a line under the table: ``todo-app: not answering for 4m. `repose start todo-app` restarts it; what was in its memory is lost.`` ([Not answering](/docs/troubleshooting#machine-state)). The last line is your plan and how much of it is in use: memory running, the disk your projects hold, egress this month. Under it, a line for each limit in the way: disk over the plan ([Projects](/docs/limits#projects)), egress past the allowance ([Egress](/docs/limits#egress)), a payment that failed ([If a payment fails](/docs/billing#if-a-payment-fails)).

`--json` prints the full records. `--destroyed` lists the destroyed projects `repose restore` can still bring back, and those whose snapshot went with a host you removed, which say `gone with removed host NAME` under RESTORABLE UNTIL, one row per name with the earlier destroys counted, and `-` under SIZE for one that ran on hardware of your own; `--all` goes with `--destroyed` and lists every row, each with the `ID` that restores it. `-q`/`--quiet` prints the names alone, one per line:

```
repose stop $(repose ls -q)
```

### `repose status [PROJECT]`

One project in detail:

```
$ repose status
todo-app  running 2h14m  large
  agents     claude-2 needs input 4h, claude working
  checkout   main: 3 commits not on this laptop, 2 files not committed
             worktree-1: nothing new
  attached   2 SSH sessions, 1 tmux client
  listening  node :5173 up 3d 410.0 MB, on your laptop
             node :3000 up 2h 120.4 MB, on your laptop at :3001
             postgres :5432 up 3d 40.1 MB
  laptop     :5037 adb, :11434 ollama
  base       2026.11.22, Ubuntu
  disk       6.2 GB of 39.0 GB (40G disk), snapshot 11h08m ago
  last event 14m ago, claude finished "Added auth flow"
  webhooks   stripe 200 2m ago, github 503 stopped 1h04m ago
```

A machine repose [rests while idle](/docs/lifecycle#paused-and-frozen-machines) has `paused` or `frozen` after the state in the header, before the size. A machine on hardware of your own has no size, and the header ends with what it uses while it runs (`todo-app  running 2h14m  1.4 GB used`). A machine repose stopped because that host ran out of memory says so under the header, as `repose ls` does under its table. A machine that has not answered for about three minutes has `not answering` after the state in the header, and the `repose ls` line under it. `status` reads the machine itself for the checkout and the listening ports, so it wakes a frozen one; `repose ls` reads none of that and leaves it frozen.

`checkout` has a line for the machine's checkout and one for each git worktree beside it: the branch, its commits your laptop doesn't have (`git fetch repose` gets them), and the files `git status` lists. Your laptop's commits are read from every checkout of the project on it, wherever you run the command; with none, the line gives the last commit's age instead. A running machine that doesn't answer in 4 seconds gets one row instead: `checkout   unknown (no ssh answer in 4 s)`. A stopped project shows the rows its last stop from this laptop read, with when it read them: `main: 3 commits not on this laptop (at the stop, 9h ago)`, or `unknown at the stop, 9h ago (no ssh answer in 15 s)` when that read failed.

`listening` gives each listening process, its port, how long it's been up and its memory. `on your laptop` marks a port an attached laptop [forwards](/docs/machine#ports), with `at :3001` when the laptop holds it on another port. `laptop` lists [the laptop's own ports on the machine](/docs/machine#your-laptops-ports-on-the-machine), with the program behind each. A `docker` row counts the containers running. `base` is the base the machine runs and what it is, `Ubuntu` or `NixOS` (an [older machine](/docs/machine#older-machines)). `disk` is the machine's filesystem, used over size, then the disk's size as `repose resize` names it; the filesystem keeps a few percent of the disk for itself. That figure comes from the machine, or from its [last sample](/docs/secrets#what-repose-stores) when it doesn't answer, and with neither the row is the disk's size alone. A machine on [hardware of your own](#your-own-hardware) has a `host` row naming it; `-v` adds that row for every machine, with the machine's address beside the host. `webhooks` lists each [route](/docs/webhooks) a provider has called, with the last delivery's status and when; a project with no route, or none yet called, has no such row.

Above the rows, one line each for what needs you: the machine [unused for a day](/docs/lifecycle#unused-machines) or [stopped for a miner](/docs/limits#what-isnt-allowed) or [because its host ran out of memory](/docs/own-hardware#what-fits-on-a-mac), a [temporary one's end](/docs/lifecycle#temporary-machines), a newer base that is ready for the next restart (`base 2026.11.30 is ready; todo-app uses it at its next restart`). Then settings a new project wouldn't get (`setup: agent codex, base updates held, never paused`), [an error](/docs/troubleshooting#machine-state) or a new system that didn't boot, repose's service not answering, which makes the rows under it old (after about three minutes, the `not answering` line instead), a [disk 90 percent full](/docs/machine#memory-and-disk) with the `repose resize` that doubles it up to 320 GB, and the plan warnings `repose ls` prints.

| Flag                 | What it does                                                                                                                                            |
| -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--json`             | The project's record, with the checkout's lines under `git`: `worktree`, `branch`, `commits_not_on_laptop`, `uncommitted_files`, `last_commit_at`. A running machine that didn't answer has `git_error` (`ssh_timeout` or `ssh_failed`) in place of `git`. A stopped one has the lines this laptop read before stopping it, or `git_error` when that read failed, and `git_at`, when it read them. `forwards` lists what the attached laptops forward: `port`, `laptop_port`, `direction` (`to_laptop` or `from_laptop`) and `process`. |
| `-f`, `--follow`     | Redraw every 5 seconds until Ctrl-C. Piped, it prints the status again only when it changed; with `--json`, as one line. A read that fails because the server is unreachable or busy prints `Could not read the status at 21:38:02:` and the reason, and the loop goes on; any other failure ends it. `--watch`, the old name, still works. |
| `--wait STATE`       | Wait until the machine is in STATE, any [project state](/docs/lifecycle#states), then print the status. Exits 1 if it lands in `error` or is destroyed instead, or if the wait runs out. Not with `-f`. |
| `--timeout DURATION` | How long `--wait` waits before exiting 1 (default `10m`). Only with `--wait`.                                                                            |

### `repose start [PROJECT]`

Start a stopped machine, or restart one in `error`. Doesn't sync. One starting is waited for; one stopping or being restored is waited out and then started; one whose [server is restarting](/docs/lifecycle#when-a-machines-server-restarts) waits for the server. A machine already running prints `todo-app is already running.`, unless repose's service on it stopped answering, which restarts it. `--json` prints the project as JSON when done.

### `repose stop [PROJECT...]`

Stop the machine and snapshot its disk, several projects at once with one line each ([Stop and start](/docs/lifecycle#stop-and-start)).

| Flag                    | What it does                                                                                                                                                                                   |
| ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--no-snapshot`         | Stop without a snapshot. It can't change a stop already under way, and the line says so.                                                                                                        |
| `--unused`              | Stop every machine `repose ls` shows as [unused](/docs/lifecycle#unused-machines); it takes no PROJECT. `No machine is unused.` when none is. [Paused and frozen](/docs/lifecycle#paused-and-frozen-machines) are a different thing, about 15 quiet minutes rather than a day nobody has used the machine; a paused or frozen machine that is also unused is stopped, and that stop ends its processes as any stop does. |
| `-y`, `--yes`           | Don't ask when an agent is `working` or `needs input` (required without a terminal). The stop line is then followed by the agent it ends: `Ending claude (working).`, or `Ended claude (working).` with `--wait`. |
| `--wait`                | Wait for the snapshot and the shutdown instead of returning once the machine reads `stopping`: `Stopped todo-app in 11s with a 2.1 GB snapshot.` Exits 1 when the stop failed.                   |
| `-w`, `--window WINDOW` | Close one agent's window and leave the machine running. One PROJECT, and not with `--no-snapshot`, `--wait` or `--unused`.                                                               |
| `--json`                | The project as JSON (`stopping`, or with `--wait` as the stop left it), an array for several projects or `--unused`; the text goes to stderr.                                                   |

Nothing is fetched first: the stop's snapshot holds the machine's commits, and `git fetch repose` in a checkout brings them to your laptop whenever you want them. The stop line ends with what stays on the machine: `Stopping todo-app; 3 commits on main not fetched, 4 files not committed.` Commits are counted only where this laptop has a checkout of the project. The read of the machine gets 15 seconds, and the clause says when it didn't answer: `Stopping todo-app; checkout unknown (no ssh answer in 15 s).`, or `(ssh failed: Connection refused)`. A machine already stopping prints `todo-app is already stopping.`, a stopped one `todo-app is already stopped.`

`-w WINDOW` closes that agent's window, a name or number as `repose ps` shows it, or on herdr an agent's name, where only its pane closes. It asks about a busy agent as a stop does. On tmux it also removes the window's [worktree](/docs/run-and-attach#several-agents-separate-trees) when nothing there would be lost, after the same fetch: `Closed claude-2 on todo-app and removed its worktree ~/todo-app-worktree-2.` The branch stays on the machine. Otherwise the worktree stays and the line names what kept it: `Closed claude-2 on todo-app; its worktree ~/todo-app-worktree-2 stays: worktree-2 is not fetched to this laptop.`

### `repose rm [PROJECT...]`

Delete the machine and disk; a final snapshot is kept 30 days (on a [host of your own](/docs/own-hardware#snapshots-stay-on-its-disk), on that host's disk, which removing the host deletes), and a [temporary machine](/docs/lifecycle#temporary-machines) keeps none, nor does a machine on a host you have removed, where there is nothing left to snapshot. Nothing is fetched first: run `git fetch repose` in your checkout before the `rm` if the machine has commits your laptop lacks (`repose status` counts them). Several projects get one question, which names any `working` or `needs input` agent. `-y`/`--yes` skips the question (required without a terminal), and the line then says until when the snapshot is kept. `--wait` waits for the destroy. Run in the project's checkout, it removes the `repose` git remote.

`repose rm PROJECT:CHECKOUT` removes only [a checkout `run --on` added](/docs/run-and-attach#several-repositories-on-one-machine): its folder and its worktrees on the machine, and the link from your laptop folder. Needs the machine running. Nothing is fetched first, and the question names what goes: `Remove ~/api from todo-app? It is deleted with its worktrees, uncommitted work and any commits you have not fetched or pushed. [y/N]` It exits 6 while a process works in one of those folders, and 2 for a `PROJECT:CHECKOUT` passed beside any other name.

`repose destroy`, the old name, still works.

### `repose keep [PROJECT] [DURATION]`

Make a [temporary machine](/docs/lifecycle#temporary-machines) a normal one, no longer destroyed when its time runs out. With DURATION it stays temporary and is destroyed that long from now instead: `tmp-k3f9 is temporary until Sep 29 17:02.` DURATION is `10m` to `24h`, such as `3h`; `1d` is `24h`. One argument that is a number and a unit (`s`, `m`, `h`, `d` or `w`) is DURATION, so a project called `2fa` is a project. It adds no git remote; reach it by name. On a project that isn't temporary it prints `todo-app is not temporary.` and does nothing.

### `repose restore [NAME]`

Bring back a project destroyed in the last 30 days ([Destroy and restore](/docs/lifecycle#destroy-and-restore)). `--as NEW-NAME` restores under another name, `--snapshot ID` names the snapshot. With no NAME it takes the destroyed project whose git remote is this checkout's, and asks which one when several share that remote. It asks for a name when a live project holds this one, and exits 2 naming `--as` without a terminal. A destroy still running is waited out for up to 3 minutes, then exits 1. It ends with `Restored todo-app from its 2.1 GB snapshot of 2026-10-08 21:37 in 1m12s; it is running (large).` once the machine answers (a machine on hardware of your own names no size); one that has not answered after 30 seconds ends `it is running and has not answered yet.`

### `repose resize [PROJECT] [DISK]`

Grow the project's disk: `repose resize 80G`, or `repose resize todo-app 80G` for a project other than this checkout's. DISK needs a unit, `M`, `G` or `T`, all binary (`80G`, `80GB` and `80GiB` are one size); a bare number exits 2. Disks can't shrink: a smaller size exits 2 and names the disk's size, and a size it already has changes nothing. A grow ends with `Resized todo-app's disk to 120G.`; on a stopped machine the new space reaches its filesystem when it next starts. One argument that reads as a size is DISK; anything else is PROJECT. A disk past your [plan's ceiling for one project](/docs/billing#what-a-plan-means) exits 7.

`--size tiny|small|large|xl` [changes the project's size](/docs/machine#changing-the-size), for example `repose resize --size xl` when the machine keeps running out of memory. A machine on hardware of your own has no size, so there it changes nothing: one line on stderr says so, nothing is stopped, and the exit code is 0. A running project has to be stopped for the change, so it asks first: `todo-app is running. Changing it from large to xl stops it, which ends every process on it, agents included, then starts it again. Go ahead? [y/N]`. `-y`/`--yes` skips the question and is required without a terminal. A size your plan can't run beside what runs now exits 7 before the question, and nothing is stopped. The change ends with `Changed todo-app from large to xl: 4 cores, 16 GB memory; needs the Plus plan. Running again in 43s.`; a stopped project's line ends `It starts at the new size.` instead of the time.

DISK and `--size` go in one command, the disk first: `repose resize todo-app 160G --size xl`. With neither, it exits 2. `--json` prints the project as JSON when done.

### `repose logs [PROJECT]`

One of the machine's logs: `--kind console|build|ops`, default `console`. Lines come oldest first. A stopped machine, or one in `error`, still has its logs.

`console` is what the machine printed during a boot that failed: the last 200 lines of each such boot, 16 KB at most, over its last 20 operations. A machine that booted cleanly has none. `build` is the last configuration change's log: a build's on a NixOS machine, the install lines on an Ubuntu one. `ops` is one line per operation: its kind, how it ended (`done` or `failed`) or that it hasn't (`pending`, `running`), how long it took, and a failed one's error code and message:

```text
2026-10-08T21:38:02-04:00 stop done 4.2s
```

`-n`/`--tail N` keeps the last N lines of the first read; `-f`/`--follow` then prints each new line, polling every 2 seconds. `--json` prints one JSON object per line.

`--since` on `logs` and `events` takes a duration back from now (`90m`, `2d`, `1w`, `1d12h`), a date (`2026-10-01`, from local midnight) or an RFC 3339 time (`2026-10-01T08:00:00Z`). Anything else exits 2. `logs` has no default; `console` and `build` hold only the last boots and build.

### `repose events [PROJECT]`

Every event in the window, oldest first, one per line: time, the agent and its window, what happened in the [word its notification uses](/docs/notifications), the summary. Outside a checkout, with no PROJECT, it covers every project and adds a project column. `--since 3d` sets the window (default `24h`); its forms are under `repose logs`. `-f`/`--follow` polls for new events every 10 seconds. `--json` prints one JSON object per line, with the event's `kind` and `project`. An empty window prints `No events on todo-app in the last 24h.` on stderr.

```text
2026-10-08T20:58:30-04:00  -           snapshot  taken (stop)
2026-10-08T20:59:04-04:00  claude (1)  finished  Added tests
2026-10-08T21:12:40-04:00  claude (2)  asks      Drop old table?
```

### `repose questions [PROJECT]`

The [questions](/docs/notifications#agents-can-message-you-and-ask-questions) agents are waiting on you to answer.

```text
todo-app  claude-2 asked 12m ago, expires in 18m  (id 7f3a1c2d)
  Drop the legacy sessions table?
  options: yes|no
```

The window is the one `repose attach` takes, or the agent's name where the window has none; the id is the question's last 8 characters. A [connector grant](/docs/connectors) question says what it asks for: `asks for the grafana connector, scope viewer, for 4h; a repeat: reply Grant or Deny`. A first or wider grant is confirmed on the dashboard, at https://repose.run/questions; `repose reply` refuses it. `--json` has the question's `grant`. With no PROJECT it covers every project on your account. Only PROJECT or `--project` narrows that, not the checkout and not `REPOSE_PROJECT`.

Agents waiting at a prompt in their own terminal, such as a permission prompt, come after the questions, by window and project. `repose reply` can't answer those; `repose run PROJECT -w WINDOW -p TEXT` types into the window instead.

`-q`/`--quiet` prints only the question ids, whole. `--json` prints the questions alone; `repose ls --json` carries the agents at a terminal prompt, in each project's `signals.agents` with `state` `needs_input`.

### `repose reply [PROJECT] [--] [ANSWER...]`

Answer a [waiting question](/docs/notifications#agents-can-message-you-and-ask-questions): `repose reply todo-app yes`. The first word is the project when it names one of your projects; otherwise every word is the answer. Put `--` before an answer that starts with a project's name: `repose reply -- todo-app is fine`. A project with no waiting question exits 1. With several waiting it lists them and exits 2; name the project, or pass `--question ID`, a whole id or its last characters as `repose questions` shows them. With no answer it asks for one in the terminal, and off a terminal exits 2. The answer to a question with options has to be one of them. A question that [asks for a secret](/docs/notifications#when-an-agent-asks-for-a-secret) takes its value at a prompt that shows a `*` for each character, or from standard input, which a value of several lines needs (`op read op://dev/stripe/key | repose reply todo-app`), and stores it as the project's secret; a value given as words exits 2, since it would stay in your shell history. A question answered or closed before your answer lands exits 1 and says how: `Not sent: answered in the terminal.` A grant question's answer says what was granted: `Granted todo-app the grafana connector (viewer) for 4h.` `--json` prints the answered question.

`repose reply --dismiss [PROJECT]` cancels the waiting question without an answer, chosen the same way. With no question waiting it exits 1, as `reply` does. One that closed before the dismiss landed exits 1 with `Not dismissed: answered in the terminal.`

### `repose say [PROJECT] MESSAGE`

Send a message to the agent working on a project, from your laptop. The machine types it into the agent's own terminal, so the agent reads it as if you had typed it there and answers in the session you attach to.

```text
$ repose say todo-app "run the tests before you commit"
Sent to claude.

$ repose say todo-app "and squash the fixup commits"
claude is working. Your message goes in at the end of the turn.
```

The message is one quoted argument; several words unquoted exit 2. An agent at its prompt gets it at once; one showing a dialog in its terminal, such as a question or a permission prompt, is refused and exits 1, because the Enter would answer the dialog ([why](/docs/agents#send-it-a-message)). An agent in the middle of a turn gets it when the turn ends, because the six agents do not all take input typed mid-turn. One message waits per agent: a second while one waits replaces it, and the line says so. A Claude Code with [no terminal](/docs/agents#agent-states), such as Claude Desktop's, gets it at once through its own inbox, which queues it ([how](/docs/agents#send-it-a-message)).

`--agent WINDOW` picks the agent when the machine runs more than one; without it, a machine with several agents exits 1 and names their windows, as `repose ps` does, and a Claude Code with no terminal by its `agent_id` (`repose ps --json`), which `--agent` takes too. A [trigger's run](/docs/triggers) is left out of that pick while an agent of your own is running, so a 03:00 run can't take a message meant for your session; on a machine whose only agent is a run, that run gets the message, and `--agent t-apply` reaches one either way. A machine that is not running exits 5; one that runs no agent exits 1. A message over 4 KB exits 2 and is not sent. `--json` prints the message with the window it went to and its state, `delivered` or `waiting`.

A delivered message is an event, so `repose events` and the project page show that the agent got one, with who sent it and which window. The message itself is never in an event, a log line or a notification.

### `repose relay [PROJECT]`

| Command | What it does |
| ------- | ------------ |
| `repose relay [PROJECT]` | Show whether the agents on the machine can [message each other](/docs/agents#agents-that-talk-to-each-other), and how many messages they sent in the last 24 hours. `--json` prints `on` and `messages_24h`. |
| `repose relay on [PROJECT]` | Turn it on. |
| `repose relay off [PROJECT]` | Turn it off. |

```text
$ repose relay
on: 12 messages between agents in the last 24 hours
```

A running machine takes the change as [Agents that talk to each other](/docs/agents#agents-that-talk-to-each-other) says. Off, the `repose-agents` tools stay in each agent's list and answer that the relay is off. A machine on the NixOS base has no relay: each form exits 1 and says so. Name a project called `on` or `off` with `--project`: `repose relay --project on`. The project's **Config** tab on the dashboard has the same switch.

## Snapshots

| Command                                          | What it does |
| ------------------------------------------------ | ------------ |
| `repose snapshots list [PROJECT]`                | Alias `ls`, and `repose snapshots` alone. From a folder that is no project, with no PROJECT, it lists every snapshot you have, each with its project and `(destroyed)` where that project is gone. The table shows the last 8 characters of each id and when it was taken, to the second; `--json` for JSON, `-q`/`--quiet` for whole ids. |
| `repose snapshots create [PROJECT]`              | Take one now; prints its id. `--json` prints the snapshot as JSON. |
| `repose snapshots restore [PROJECT] SNAPSHOT_ID` | Replace a stopped project's disk and start it, after [a question](/docs/lifecycle#snapshots) about whether the restore can be undone. `--as NAME` restores into a new project instead, which starts too and ends as [`repose restore`](#repose-restore-name) does; `-y`/`--yes` skips the question. |

SNAPSHOT_ID is the id as `repose snapshots list` shows it, or 4 or more of its first characters, or a whole id or its first or last characters, when only one snapshot has them. `--as-new` is the old name of `--as`.

## Secrets

| Command                         | What it does |
| ------------------------------- | ------------ |
| `repose secrets set NAME`       | Asks for the value, or reads it from a pipe (`op read op://dev/stripe/key \| repose secrets set STRIPE_KEY`, one trailing newline dropped). `--from-file PATH` reads a file, `--from-env` reads `$NAME`. `NAME=VALUE` exits 2, since the value would stay in your shell history. `--global` sets it on your account, for [every project](/docs/secrets#secrets-for-every-project). |
| `repose secrets import [FILE]`  | Set every `NAME=VALUE` in a `.env` file (default `./.env`, `-` for stdin). `--mcp` sets the secrets your carried MCP servers need from the tokens in your laptop's Claude Code config instead, and asks once before replacing secrets the project already has (`-y`/`--yes` replaces them without asking). `--global` sets them on your account, and with `--mcp` reads your user-scope servers alone. `--dry-run` lists the names and sends nothing. |
| `repose secrets list [PROJECT]` | Names and dates, never values. Alias `ls`, and `repose secrets` alone. On a terminal your account's secrets follow, marked where the project's own wins, then the logins your laptop copies at each run; piped, each line is `NAME`, a tab and the date. `--json` for JSON. `--global` lists your account's. |
| `repose secrets rm NAME`        | Delete it. Alias `remove`. `--global` deletes your account's. |
| `repose secrets choose`         | Choose which of your laptop's [logins and files](/docs/secrets#choose-what-is-copied) `repose run` copies: `gh`, `codex`, `opencode`, `env` (gitignored `.env` files) and `mcp` (your Claude Code MCP servers). In a terminal, a list to toggle; otherwise it prints what is on and off. `--off NAME...` leaves them on your laptop and the next run removes the copies already on the machine, `--on NAME...` copies them again. `--project` sets one project's list; without it the list for every project changes, whatever folder you're in. `--reset` drops the list it would set: a project goes back to the shared one, and the shared one back to copying every login. |
| `repose github setup`           | Prints GitHub's fine-grained token form prefilled with Contents and Pull requests write and a year's expiry, opens it unless `REPOSE_NO_BROWSER=1`, and stores what you paste as the `GH_TOKEN` secret of your account, or with `--project` of one project (which then keeps its own copied-logins list). Your `gh` login stays on your laptop from then on, and the next `repose run` removes the copy an earlier one left while it still matches your laptop's. `--owner NAME` sets the account or organisation that owns the repositories, for the link; without it, the checkout's, else yours. Piped input is taken as the token, and nothing is printed or opened. To widen or renew the token, run it again with a new one ([a token for only some repositories](/docs/secrets#a-token-for-only-some-repositories)). It records when GitHub says the token expires. The first `repose run` on a laptop that has a `gh` login [asks what the machines should use](/docs/secrets#what-the-machines-use-for-github), once. |
| `repose github status`          | [What the machines reach GitHub with](/docs/secrets#what-the-machines-use-for-github): `GH_TOKEN`, the `gh` login this laptop copies, or nothing. Alias `repose github` alone. One row for your account, then one for each project whose answer differs, with the account token's expiry when GitHub gave one and a warning in the week before it, which `repose run` also prints. A project's own token has no expiry here: only the account's is recorded. `--json` for JSON. |

An account secret is for every project, so `--global` beside a project exits 2.

## Webhooks

| Command                            | What it does |
| ---------------------------------- | ------------ |
| `repose webhooks add NAME TARGET`  | Add a [webhook route](/docs/webhooks) and print its URL, and nothing else, so it pipes. TARGET is `PORT` or `PORT/PATH` inside the machine (`3000/api/webhooks/stripe`). Adding a name that exists changes its target and keeps its token. `--start` lets a delivery start the machine while it is stopped, at most once every 10 minutes; `--no-start` is the default. `--json` prints the route. |
| `repose webhooks list [PROJECT]`   | The routes with their targets, whether `--start` is on, and the last delivery. Alias `ls`, and `repose webhooks` alone, which takes no flags of its own. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose webhooks url NAME`         | Print one route's URL, and the last 20 deliveries with `--json`. |
| `repose webhooks rotate NAME`      | Replace the token and print the new URL. The old one answers 410 for 30 days. `--json` prints the route. |
| `repose webhooks rm NAME...`       | Remove routes. Alias `remove`. Each URL answers 410 for 30 days. |

A name matches `[a-z0-9][a-z0-9-]{0,31}`; anything else exits 2, as does a target that is no port. A name the project does not have exits 1.

## API tokens

| Command                          | What it does |
| -------------------------------- | ------------ |
| `repose tokens create NAME`      | Make an [API token](/docs/api) and print it, and nothing else, so it pipes. It is not shown again. `--scope` is one or more of `read`, `projects`, `config`, `secrets`, `triggers`, `agents` (repeat it, or separate with commas); `--project NAME` binds the token to one project; `--expires DAYS` is its life, 30 unless given, 365 at most. `--json` prints every field, the token included. |
| `repose tokens list`             | Your tokens with their scopes, project, end and last use, live ones first; a revoked one stays listed for 30 days. Alias `ls`, and `repose tokens` alone. `--json` for JSON, `-q`/`--quiet` for the live names. |
| `repose tokens rm NAME...`       | Revoke tokens. Alias `remove`. A call with one is refused from that moment. |

A name matches `[a-z0-9][a-z0-9-]{0,31}`; anything else exits 2, as does a scope that is not one of the six. An account holds 20 live tokens. These three commands take a login, not `REPOSE_TOKEN`. A revoked token stays in the list for 30 days.

## Connectors

| Command                                  | What it does |
| ---------------------------------------- | ------------ |
| `repose connectors`                      | The same as `repose connectors list`, with its `--json` and `-q`/`--quiet`. |
| `repose connectors list`                 | Your [connectors](/docs/connectors) with their kind, status, whether it is its kind's env default (`-` for a kind that sets no environment variables), and live grants. A status of `ok, no MCP` is a Coolify with MCP off; `not set up` is an AWS, Azure or GCP connector waiting for its setup at the provider. Alias `ls`, and `repose connectors` alone. `--json` for JSON; `-q`/`--quiet` prints only the names. |
| `repose connectors add KIND [NAME]`      | Connect a provider: `coolify`, `grafana`, `aws`, `cloudflare`, `azure` or `gcp`, as NAME, the kind unless given; GitHub connects from the dashboard, through its install. A kind with a token asks for it, or reads it from a pipe; it is never an argument. `--url URL` is the provider's address; `--input KEY=VALUE` (repeatable) sets any other value the kind takes; `--help` lists each kind's keys, and an unknown key is refused. A connector that does not work yet (an AWS, Azure or GCP one before its setup at the provider) is saved, and the command prints its next step. `--json` prints the connector. |
| `repose connectors check NAME`           | Run its check again: after its setup at the provider, or to see whether a broken one works again. `--json` prints the connector. |
| `repose connectors replace NAME`         | Replace its token, asked for or read from a pipe, and checked before it is kept. |
| `repose connectors default NAME`         | Make it the connector whose environment variables machines get, when you have two of its kind. |
| `repose connectors rm NAME`              | Disconnect NAME: its grants end and its token is deleted from repose. Alias `remove`. Asks first; `-y`/`--yes` doesn't. When a token it minted at the provider could not be revoked it stays and says so; `--anyway` disconnects it all the same. |
| `repose connectors rename NAME NEW`      | Rename it, which renames its MCP server on every machine from the next push. |
| `repose connectors grant NAME [PROJECT]` | Let the project's machine use NAME, unasked. `--scope SCOPE` picks one of its scopes, the first unless given; `--for DURATION` is how long, 4h unless given, 24h at most. `--json` prints the grant. |
| `repose connectors revoke NAME [PROJECT]`| End the project's live grant of NAME. With none live it says so and exits 0. |
| `repose connectors grants [NAME]`        | The project's grants, live ones first, or with NAME every grant of that connector. `--all` adds ended ones; `--json` for JSON. |

A name is 2 to 32 lower-case letters, digits and dashes, starting with a letter; anything else exits 2. A name repose uses (`playwright`, `sync`, ...) is refused.

## Your own hardware

A Linux x86 box or Mac mini you own joins your account as a host, and your projects run on it instead of repose's servers: [Your own hardware](/docs/own-hardware).

| Command                | What it does |
| ---------------------- | ------------ |
| `repose host add [NAME]` | Add a machine of yours. On a Linux x86_64 machine it prints, on stdout alone so it pipes, the installer to run there as root, `curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --join-file '~/.config/repose/join-NAME'`, with the argument in that file (readable by you alone) and not printed; the argument carries a token that works once, within 24 hours, and the file can be copied to another Linux box to add that one instead. On a Mac with Apple silicon it installs repose on that Mac and waits until the Mac has joined your account: it fetches repose for macOS (hostd, the program that runs each machine as a virtual machine of its own, and the tools beside them), checks it against repose's release key, puts it under `/Library/Application Support/repose`, and installs two launchd daemons in `/Library/LaunchDaemons`: hostd, which starts whenever the Mac boots, before anyone logs in, and its updater, which runs every 30 minutes. sudo asks for your password once, for that copy and the two daemons, and the command says so before it asks. Progress goes to stderr: `mac-mini joined your account in 9s.`, then one question, `Turn off the automatic lock? You can still lock it yourself. [y/N]`, because while a Mac is locked resting machines can't give their memory back; yes turns Lock Screen's "Require password after screen saver begins or display is turned off" to Never with `sysadminctl`, which asks for the Mac's password, and opens that setting if it fails. It is not asked when the lock is off already or a profile sets it; with no terminal or `--json`, one line says where the setting is instead. A Mac that has not joined after 3 minutes exits 1 naming hostd's log, `/Library/Logs/repose/hostd.log`, while hostd keeps trying. On a MacBook it first says `Closing this MacBook's lid puts its machines to sleep.` It needs macOS 14 or later and 8 GB of memory, refuses to run as root, and refuses a Mac that is a host already, before anything is added to your account. On a computer that has never logged in, at a terminal, it logs you in first, as `repose run` does; on a Mac, the checks that say whether it can be a host come before that login. On an account with no plan it adds up to three hosts during the [14 days free](/docs/billing#the-14-days-free), and a fourth exits 7 naming Own hardware's price; after them, at a terminal, it opens the billing page, prints `Waiting for a plan at https://repose.run/billing...`, and adds the host once you choose Own hardware or a cloud plan; off a terminal it exits 7. Anywhere else it prints, on stdout alone, the one step to run on the machine being added, `repose host add --join <argument>`. `--join ARGUMENT` installs on this Mac with the argument another machine printed, with no login needed; `--join` with a lone dash for its value reads the argument from standard input, and `--join-file PATH` reads it from a file; since the argument carries a key, those two are the ones to prefer. An install that stops (a download, sudo refused) keeps the argument in `~/.config/repose/join-NAME` and prints `repose host add --join-file <that path>`, which continues it. `--json` prints the host and never the token or the argument: on a Mac it installs first; elsewhere the argument goes into `~/.config/repose/join-NAME`, readable by you alone, and `install.join_file` names it, with `install.command` the installer line that reads it on a Linux x86_64 machine. Without NAME, repose names it. It ends with `New projects run on NAME.` on stderr (with another host on your account, `New projects run on whichever of your hosts has the most room.`), except under `--json` off a Mac. |
| `repose host list`       | Your hardware: its state, memory as of repose's last start on it (and what an online host has free for machines: `62 GB, 0.7 GB free`), how many of your machines are on it, how many are running, and when it last answered. Alias `ls`, and `repose host` alone. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose host rm [NAME]`  | Take it off your account, after one question, which names how many snapshots it keeps: removing it deletes them, and repose has no copy. Alias `remove`. `-y`/`--yes` skips the question. For a Linux x86 box it prints the line that takes repose off the box (below). On the Mac that is NAME, repose goes with it: hostd and its updater, every machine's virtual machine, disk and snapshots, its files under `/Library/Application Support/repose` and its logs, so the memory and the disk are the Mac's again; sudo asks for your password for it, and a refusal removes nothing of it. Elsewhere the machine itself is untouched, and for an x86 box it prints the line to run there as root, `curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --uninstall`. `--local` touches nothing on your account: on a Linux box the installer made a host, it prints that line and exits 1, and on a Mac it removes repose from it. A host that is answering and still holds machines is refused, and the answer names them, except machines that are being destroyed (a `repose rm` just before): it waits for those, up to 3 minutes, saying `Waiting for NAME to be destroyed.` once; a host that has stopped answering is removed with its machines, and the question says how many go with it, because refusing it leaves no way to remove the host or destroy the machines. |
| `repose host restart`    | On a Mac that is your host, park every machine, each one's memory saved to a file, then restart the Mac; when you log in again they come back where they were. It asks first; `-y`/`--yes` skips the question. A machine that cannot be parked stops the restart and the parked ones run again, and the answer names the machines; `--force` restarts anyway, and those start fresh. Anywhere else it exits 2. From any other computer, Settings → Hosts on the dashboard has the same **Restart…** for that Mac, with the same refusal and **Restart anyway** in place of `--force`. `--json` prints each machine's park (`guest_id`, `project`, `outcome`, `reason`) before the restart, the line on stderr. Logged in, it restarts through repose, so `repose ls`, `repose status` and the dashboard show the machines `parked` while the Mac restarts; without a login or a network it parks through the Mac itself. |

The STATE column is `waiting` before it has joined, `expired` when it never joined and its join token has run out (24 hours after `repose host add`; a line under the table says to remove it and add it again), `online`, `offline` when it has not answered for 90 seconds, and `removing` while it is being taken off; a host you have removed is not listed. `--json` and `-q` answer the same hosts in the same words as the table: a removed one is in none of them, and `state` is one of those five. A name matches `[a-z0-9][a-z0-9-]{0,31}`; anything else exits 2. A name you do not have exits 1. These commands take a login, not `REPOSE_TOKEN`, except `repose host ls`, which a token with `read` may call. A project's `--json` record carries `host_name`, the name you gave the host it is on, beside `host_id`; a project on repose's servers has the id alone. [`repose ls`](#repose-ls) names your host in a HOST column, and [`repose status`](#repose-status-project) in a `host` row, while a machine of yours is on one.

While a host is not answering, `repose ls` and `repose status` name it under each machine on it (`todo-app: your host box has not answered for 14m`), and `repose run` waits up to 10 minutes for it. A new machine is not made while your host is `offline`: `repose run` says the same sentence and, on a plan that runs machines on repose's servers, asks `Run it on repose's servers instead? [y/N]`; otherwise it exits 8 and nothing is created, naming `repose run --host repose`, or on the Own hardware plan `Switch it on, or wake it from sleep.` While your host is `waiting`, a new machine waits for it: `repose run` prints `Waiting for your host box to finish installing. This project starts there when it's ready.` (for a Mac, `your Mac (mac-mini)`), asks the same question on such a plan (yes takes the waiting project back and makes it on repose's servers), and otherwise goes on once the host joins; `repose ls` names the wait under the table.

## Triggers

A [trigger](/docs/triggers) starts an agent when a webhook arrives or at a time you choose.

| Command                            | What it does |
| ---------------------------------- | ------------ |
| `repose triggers add NAME`         | Add a trigger, or change the flags you pass on one that exists. `--route NAME` fires it on a delivery to that [webhook route](/docs/webhooks), which is created and aimed at the machine if it isn't there, and the command prints the URL and nothing else so it pipes. A route that answers with something else, your app or another trigger, is not taken over quietly: the command says what answers that URL today and asks first. `-y`/`--yes` answers the question, and without a terminal it refuses and names `--yes`. Re-running `add` on the route this trigger already has never asks. `--every SPEC` fires it on a schedule (the six shapes are below) and prints the spec, the zone it stored and the next fire. `-p`/`--prompt TEXT` is the prompt, written into the machine as `.repose/triggers/NAME.md`; `--prompt-file PATH` names a file that is already there, and `add` checks it is. `--workdir DIR` is the session's directory (`checkout`, `worktree-N`, `~/PATH`, `/PATH`), `--agent NAME` one of `claude`, `codex`, `opencode`, `gemini`, `agy`, `pi`. `--timeout DURATION` kills the window when the run has worked that long (default `1h`, at most `24h`, and `0` means 24h; a run waiting for an answer to `repose-ask` is not working). `--concurrency N` is how many runs may work at once (1 to 3). `--gate CMD` runs CMD with the payload on stdin and skips the run on a non-zero exit, which is where a signature check goes. `--dedupe header:NAME` or `--dedupe json:FIELD` skips an event whose key was seen in 24 hours. `--no-notify` keeps a failed run from notifying you. `--start` lets a fire start a stopped machine, `--no-start` is the default, and `--stop-after` stops it again when the run ends if this trigger started it. `--catch-up` runs one missed fire when the machine comes back. `--json` prints the trigger. |
| `repose triggers list [PROJECT]`   | The triggers with their door, their prompt, whether they're on, the last run and the next fire. Alias `ls`, and `repose triggers` alone. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose triggers runs [NAME]`      | What they did, newest first, each with the last 8 characters of its id, which is what `fire --run` takes: `done` with the agent's own summary, `failed`, `timeout`, or `skipped` with the reason. NAME keeps one trigger's runs, and `--all` is every project's runs in one listing with the machine each ran on: what your agents did last night. `-n`/`--tail N` is how many (1 to 200, default 20), `--json` for JSON, `-q`/`--quiet` for run ids. A machine that was stopped shows one row an hour with the number of events it turned away. |
| `repose triggers fire NAME`        | Run it now, as a delivery or its schedule would; a trigger that is `off` still fires this way. `--payload FILE` hands the session that file as the event (`-` for stdin), `--run RUN` replays an earlier run's payload (a whole id, or the 8 characters `repose triggers runs` prints), `--wait` waits for the outcome and prints it, `--wait-for DURATION` is how long it follows the run (default 5m), `--dry-run` runs the gate alone and starts no agent. `--json` prints the run. |
| `repose triggers url NAME`         | Print a route trigger's URL, and nothing else, so it pipes. A schedule has no URL. |
| `repose triggers on NAME`          | Let it fire again, and arm its schedule from now, so a trigger that was off for a week fires at its next proper time. `--json` prints the trigger. |
| `repose triggers off NAME`         | Keep it from firing. Its row, its route and its prompt file stay as they are. `--json` prints the trigger. |
| `repose triggers rm NAME...`       | Remove them. Alias `remove`. A route the trigger made goes with it, unless you made that route yourself or another trigger uses it, and its URL then answers 410 for 30 days. The prompt file stays in the machine. |

`repose status` gains a `triggers` row for a project that has one, with each trigger's last run and the next fire, and `repose ls`'s AGENTS cell counts a trigger's runs on their own (`claude: working, 1 trigger run`) so a machine you aren't using doesn't read as if you were.

A schedule is one of `every 15m` (15m to 24h), `daily 03:00`, `weekdays 07:00`, `weekends 10:00`, `mon,thu 18:30` or `monthly 1 09:00`, with an optional zone at the end (`daily 03:00 UTC`, `weekdays 07:00 Europe/Berlin`). Without one it takes your laptop's zone and prints which, so `07:00` is your 07:00 all year.

A name matches `[a-z0-9][a-z0-9-]{0,31}`; anything else exits 2, as does a bad spec, duration or dedupe key. A name the project does not have exits 1, and `-p` or `--payload` on a machine that is not running exits 5, since both write a file into it.

A machine that runs [herdr](/docs/run-and-attach#herdr-instead-of-tmux) instead of tmux takes no triggers: a run is an agent in its own tmux window, so `triggers add` there exits 2 and says so.

## Configuration

| Command                             | What it does |
| ----------------------------------- | ------------ |
| `repose config show [PROJECT]`      | Print the project's [earlier menu entries](/docs/config#earlier-menu-entries), one a line, and nothing when it has none. `repose config` alone does the same. |
| `repose config revisions [PROJECT]` | Its revisions, newest first, with the last 8 characters of each id and whether each applied. `--json` for JSON, `-q`/`--quiet` for whole ids. |
| `repose config apply [PATH]`        | With no PATH, apply the newest revision again, on a running machine. `--revision ID` applies an earlier revision to the running machine instead; ID is a whole id or 4 or more characters of either end. |
| `repose config edit [PROJECT]`      | For an [older machine](/docs/machine#older-machines): edit its configuration file in `$VISUAL` or `$EDITOR`, apply on save. |
| `repose config on [PROJECT]`        | For an older machine: give it your account's file again. |
| `repose config off [PROJECT]`       | For an older machine: keep your account's file off it. [`repose run --no-personal`](#repose-run-project) does it at a run. |

`repose config apply PATH`, `edit`, `on` and `off` for any other machine exit 1 with the one sentence [Configuration files](/docs/config#configuration-files) shows. `--global` acts on the account's file for older machines instead: it takes no project, and `on` and `off` take one, with or without it; `edit` opens the laptop's copy and pushes it on save, `show` prints the account's copy, `revisions` lists its saves, and `apply [PATH]` pushes a file over the account's copy, by default the one in `~/.config/repose/`; an empty file removes it. `repose config show --revisions` is the old form of `revisions`.

The CLI's own settings are keys in [config.toml](#config-toml); `repose config set` exits 2 and names the file.

## Account

| Command | What it does |
| ------- | ------------ |
| `repose login`                                  | Log in with a code: the CLI prints a link with the code in it, and opens it in this computer's browser when it has one. `--no-browser` only prints it. `--status` prints the account you're logged in as, its server, its plan and what it costs next (`Solo plan, trial until 2026-12-04, then $39`, `next charge $39 on 2026-12-04`, or `ends 2026-12-04` once cancelled; `Own hardware trial until 14 December, then $10/month` (the UTC date) during the [14 days free](/docs/billing#the-14-days-free); `no plan` for an account that has none; `billing-exempt` for an account that has none and is refused nothing), and exits 3 when you aren't; with `REPOSE_TOKEN` set it prints your handle with the token's name, scopes, project and end, and no plan. `--browser` is for a self-hosted login server ([Other servers](#other-servers)). No login works without a browser somewhere, so CI can't log in. |
| `repose logout`                                 | Log out and revoke your SSH certificates; the connections they opened [close within 30 seconds, on any device](/docs/limits#ssh-connections). A failed revoke still logs out on this laptop, says so and exits 1; the certificates stop working within 24 hours. `--purge` also removes [the CLI's files](#files-on-your-laptop). |
| `repose notify`                                 | Where notifications go: `email: on, to you@example.com`, `ntfy: off` or its URL, `gchat: on, space AAAA...`, `off`, or `broken since 2026-01-02 (Google refused the webhook)`, `slack: on, workspace Acme, DM` (or `#channel`), `off` or `broken since ...`, and `hold: 2m` or `off`. `--json` for JSON. |
| `repose notify set`                             | `--email on\|off`, `--ntfy URL\|off` (`none` is the old `off`), `--gchat URL\|off` (a [Google Chat](/docs/notifications#google-chat) webhook), `--slack on\|off\|dm\|CHANNEL` ([Slack](/docs/notifications#slack): `on` adds the app in the browser and waits, `off` removes it, `dm` or a channel picks where messages go), `--hold off\|DURATION` ([how long a report waits while you're at the machine](/docs/notifications#while-youre-at-the-machine), an hour at most). |
| `repose notify test`                            | Send a test on every channel that's on, and print `sent`, `off` or `failed` for each, with the reason the server gave (`failed: the server answered 403`). Six tests a minute. Exits 1 when a channel failed or none is on. |
| `repose version`                                | Print the version, as `repose 0.1.36`. |
| `repose version update [VERSION]`               | Replace this binary with the latest release, or with VERSION (`v0.1.40`) to go back to it. It checks the release signature and the archive's checksum before it writes anything, and leaves your login and settings alone. A binary a package manager owns is never touched: the command names the manager and exits 1. Releases before v0.1.28 are unsigned and exit 2. [Update](/docs/install#update). |
| `repose completion bash\|zsh\|fish\|powershell` | Print a shell completion script. [Install](/docs/install#shell-completion) has the line that loads it for each shell. |
| `repose help [COMMAND]`                         | Print help for a command. `repose help environment`, `repose help exit-codes` and `repose help config-file` print the tables below. A name that is neither exits 2. |

## config.toml

`~/.config/repose/config.toml` is optional.

```toml
default_size = "small"
default_agent = "codex"
editor = "cursor"
default_multiplexer = "herdr"
remote_control = true

[sync]
exclude = ["dist", "*.mp4"]

[logins]
skip = ["gh"]

[projects.todo-app.logins]
skip = ["gh", "env"]

[mcp]
forward = ["apple-notes"]

[projects.todo-app.mcp]
forward = ["figma"]

[forward]
reverse = [5037, 11434]

[projects.todo-app.forward]
reverse = ["15432:5432"]
```

| Key                   | Default  | What it does                                                                                                                                                                                                |
| --------------------- | -------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `default_size`        | `large`  | Size of new projects: `tiny`, `small`, `large` or `xl`; anything else makes every command exit 2 naming the file. `default_class` is its old name and still works; `default_size` wins when a file has both.                                                                                            |
| `default_agent`       | `claude` | Agent for new projects.                                                                                                                                                                                     |
| `editor`              | none     | What `repose code` opens: `code`, `cursor`, `zed` or `claude`. `--editor` and `REPOSE_EDITOR` win over it.                                                                                                  |
| `default_multiplexer` | none     | `tmux` or `herdr` for new projects. Without it, a project you create from a herdr pane gets herdr and any other gets tmux. Any other value stops every command with an error naming the key.                |
| `remote_control`      | `false`  | Offer the machine's Claude Code to the Claude app, so you can read and drive its agents from your phone. See [Drive it from the Claude app](/docs/agents#drive-it-from-the-claude-app).                      |
| `sync.exclude`        | none     | More gitignore-style patterns the sync leaves out.                                                                                                                                                          |
| `logins.skip`         | none     | Logins `repose run` leaves on your laptop: `gh`, `codex`, `opencode`, `env`, `mcp`. `repose secrets choose` sets it.                                                                                        |
| `mcp.forward`         | none     | MCP servers [`repose mcp forward`](#repose-mcp-forward-name) runs whenever you're attached to any project, until the last attach to that project ends.                                                      |
| `forward.reverse`     | none     | Ports of your laptop that the machine's `localhost` reaches while you're attached: `5037` for the same port on both sides, `"15432:5432"` to listen on another one, at most 16, 1024 and above, not 9222, 9229, 2375 or 2376. Everything on the machine, agents included, reaches a lent port as a program on your laptop would: see [Your laptop's ports on the machine](/docs/machine#your-laptops-ports-on-the-machine). |
| `projects`            | none     | Per-project tables. `[projects.NAME.logins]` with `skip` replaces `logins.skip` for that project; `skip = []` copies everything for it. `[projects.NAME.mcp]` with `forward` adds servers for that project, and `[projects.NAME.forward]` with `reverse` adds ports. `[projects.NAME]` with `remote_control` replaces `remote_control` for that project. |
| `api_url`             | hosted   | See [Other servers](#other-servers).                                                                                                                                                                        |
| `logto_issuer`        | hosted   | The login server. See [Other servers](#other-servers).                                                                                                                                                      |
| `logto_client_id`     | hosted   | The CLI's application id there. See [Other servers](#other-servers).                                                                                                                                        |

## Environment variables

| Variable                     | What it sets                                                                                                                                                                                |
| ---------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `REPOSE_PROJECT`             | The project to act on, like `--project`.                                                                                                                                                    |
| `REPOSE_NO_FORWARD=1`        | Don't forward ports automatically while attached, in either direction.                                                                                                                      |
| `REPOSE_TIMING=1`            | Print how long each step of `run` and `attach` took.                                                                                                                                        |
| `REPOSE_NO_SPINNER=1`        | One line per step instead of a progress line. `TERM=dumb` does the same. Questions are still asked.                                                                                         |
| `REPOSE_NO_FASTPATH=1`       | Check with the server before every connection instead of reusing the last one. Slower; for when a connection keeps failing.                                                                 |
| `REPOSE_NO_BROWSER=1`        | Never open a browser, even with `repose login --browser` or for a link the machine opens while you're attached.                                                                             |
| `REPOSE_NO_INPUT_PROXY=1`    | Don't copy dropped files or pasted images to the machine; `run` and `attach` hand the terminal straight to `ssh`. `REPOSE_INPUT_PROXY=0` is its old name.                                   |
| `REPOSE_NO_CLIPBOARD_PATH=1` | On macOS, leave the clipboard alone while you are attached, so `Cmd+V` with only an image on it pastes nothing; `Ctrl+V` still pastes the image. `REPOSE_CLIPBOARD_PATH=0` is its old name. |
| `REPOSE_API_URL`             | Like `--api-url`.                                                                                                                                                                           |
| `REPOSE_TOKEN`               | An [API token](/docs/api) to use in place of your login. Commands that open SSH (`run`, `attach`, `exec`, `ssh`, `cp`) need a login and are refused with it; `repose login --status` says which token the api sees.                                     |
| `REPOSE=1`                   | Set on every repose machine, so scripts can tell where they run.                                                                                                                            |
| `XDG_CONFIG_HOME`            | If set, the CLI's files are in `$XDG_CONFIG_HOME/repose/`.                                                                                                                                  |
| `CLAUDE_CONFIG_DIR`          | Where your laptop's Claude Code setup is copied from, instead of `~/.claude`.                                                                                                               |
| `CODEX_HOME`                 | Where `repose mcp forward` reads your Codex config, instead of `~/.codex`.                                                                                                                  |
| `VISUAL`, `EDITOR`           | The editor for `repose config edit`. Default `vi`.                                                                                                                                          |
| `WAYLAND_DISPLAY`            | On Linux, `repose paste` reads the Wayland clipboard with `wl-paste` when this is set.                                                                                                      |
| `DISPLAY`                    | Otherwise it reads the X11 clipboard with `xclip`.                                                                                                                                          |
| `REPOSE_EDITOR`              | The editor `repose code` opens: `code`, `cursor`, `zed` or `claude`, over `editor` in config.toml.                                                                                          |

## Other servers

Running the whole of repose yourself costs nothing and is experimental: there is no guide to it yet. The CLI talks to the hosted repose until you point it somewhere else with `--api-url URL`, `REPOSE_API_URL` or `api_url` in config.toml, first of those wins. `--help` leaves `--api-url` out. The URL carries a version prefix, as the hosted `https://api.repose.run/v1` does; one without it says `has no /v1 at its end` and exits 1. `logto_issuer` picks the login server and `logto_client_id` the CLI's application there; it has to be a Logto, since the CLI reads OIDC discovery from `/oidc` under the issuer.

`repose login --browser` logs in through a browser on this computer instead of a code, and needs a login application that registers a loopback redirect URI. The hosted one registers none, so `--browser` there, where a browser can be opened, waits 5 minutes and exits 3 with `Login failed: timed out waiting for the browser login (5 minutes).`

## Files on your laptop

| Path                | What it holds                                                                                                                                                                                                                                       |
| ------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `~/.config/repose/` | `config.toml`, your login at mode 0600, the account's configuration file for [older machines](/docs/machine#older-machines) and its state file, and caches that are safe to delete. On macOS the refresh token is in the keychain.                     |
| `~/.ssh/repose/`    | The CLI's own SSH key, its 24-hour certificate, `hosts` with one `Host` block per project, and the `config` that `~/.ssh/config` includes ([SSH and editors](/docs/ssh-and-editors#how-it-works)).                                                   |
| `~/.ssh/config`     | The `Include ~/.ssh/repose/config` line at the top, under a `# added by repose` comment. No other line changes.                                                                                                                                      |
| `.git/config`       | In each project's checkout, the `repose` remote. Nothing is committed.                                                                                                                                                                              |

`repose logout --purge` removes all of these but the `repose` remotes and that configuration file, which is yours; `git remote remove repose` removes one remote.

## Output

Tables print local time to the minute (`2026-10-08 21:37`); `logs` and `events` print local RFC 3339; `--json` prints UTC. Progress lines go to stderr. Without a terminal each step prints a line when it starts, that line with its time every 30 seconds while it runs, and a `✓` line with its time when it ends, unless the command prints the step's result itself. Scripts should read `--json` or `-q`: the text of tables and messages can change between releases.

Two lines on stderr are about the CLI itself. One release behind the latest, it prints `repose 0.1.43 is older than 0.1.44, the latest release.` once for that release. Older than the oldest release the server still answers as these docs describe, it prints `repose 0.1.30 is too old for some of repose's answers.` at the end of every `run`, `attach` and `sync`. Both name [`repose version update`](#account), or the package manager that owns the binary. Neither changes an exit code, and neither prints on a machine.

## Exit codes

A refusal or a failure says what happened and what to do, in one or two lines, with no error code in it; `--json` carries the code, and the exit code is below.

| Code | Meaning |
| ---- | ------- |
| 0 | Worked. |
| 1 | Failed, or you answered no to a question; the message says why. A network failure, the login server's included, exits 1 too. |
| 2 | Wrong usage. |
| 3 | Not logged in, the login expired, or `REPOSE_TOKEN` was refused. |
| 4 | No such project. |
| 5 | The machine isn't running. |
| 6 | The machine changed files the sync would write, or is in the middle of a merge or rebase; the sync stopped. From a terminal it [asks which copy to keep](/docs/sync#when-the-machine-has-changes-of-its-own) first. |
| 7 | A plan or account limit refused it (memory, disk, egress, the project count), or a payment problem; the message names it. |
| 8 | No capacity, before or during a start. The message says which kind and what works for it: free memory, the host's disk pool, its build queue, its store, or a host being emptied. Stopping a machine frees memory, and nothing else. Choosing a plan while every seat is taken answers with your place on the [waitlist](/docs/limits#when-repose-is-full) and this code too, and so does `repose host add` when repose has no room for another host. |
| 10 | A configuration change failed: a build, or an install on the machine. |
| 130 | Interrupted with `Ctrl-C`, at a question too. |

Once `run`, `attach` or `ssh` has connected you, the exit code is `ssh`'s; `255` means the connection dropped and the command could not reconnect. `repose cp` returns `scp`'s. `repose exec` returns the command's code once the command has started, so a `4` from your test runner is the test runner's; the codes above come only from failures before it starts, and each prints a message first.
