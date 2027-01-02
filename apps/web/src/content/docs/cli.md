---
title: CLI reference
search_title: repose CLI reference: commands, flags and config
description: Every repose command and flag, config.toml, environment variables and exit codes.
section: Reference
order: 40
---

`repose --help` and `repose COMMAND --help` print the same in your terminal.

## Which project

A command that acts on a project takes it from `PROJECT`, then `--project NAME`, then `REPOSE_PROJECT`. Otherwise it is the project of the folder you're in, found by the checkout's git remote. [A home folder belongs to no project](/docs/lifecycle#from-your-home-folder), so a command there has to name one.

`PROJECT:CHECKOUT` names [another checkout](/docs/run-and-attach#several-repositories-on-one-machine) that `run --on` added to the machine.

Global flags: `--project NAME`, `-v`/`--verbose` and `--version`. `-v` prints each request and each `ssh` to stderr, never a token.

## Working on a project

### `repose run [PROJECT]`

Create or start this checkout's machine and [attach](/docs/run-and-attach). Alias `new`. A new machine gets your checkout, uncommitted work included. After that, `run` leaves it as it is; `repose sync` sends new work. PROJECT names the machine, made if there is none, such as [a second machine for this checkout](/docs/lifecycle#a-second-machine-for-the-same-repository).

On an account with no [plan](/docs/billing) and no [host of your own](/docs/own-hardware), it asks where the machine runs.

| Flag                      | What it does |
| ------------------------- | ------------ |
| `-p`, `--prompt PROMPT`   | Start an agent on PROMPT. |
| `--agent NAME`            | `claude`, `codex`, `opencode`, `gemini`, `agy` or `pi`. Default: the project's agent, from [`default_agent`](#config-toml). Without `-p`, sets the project's agent. |
| `-d`, `--no-attach`       | Don't attach. With `-p`, print the agent's window. |
| `-w`, `--window WINDOW`   | Type PROMPT into that agent's window instead of starting an agent. |
| `--worktree`              | Start the agent in its own git worktree. Needs `-p`. |
| `--no-sync`               | Don't copy the checkout. Logins and git identity are still copied. |
| `--size tiny\|small\|large\|xl` | Size of a new or stopped project. Default: [`default_size`](#config-toml). |
| `--gpu`                   | Attach Apple Silicon GPU passthrough to a new machine ([GPU on a Mac](/docs/machine#gpu-on-a-mac)). Owned macOS 27+ Macs only. |
| `--host NAME`             | Where a new machine runs: one of [your hosts](#your-own-hardware), or `repose`. Default: your host, if you have one. A machine stays on its host for life; on a machine that exists, `--host` must name its host. |
| `--on PROJECT`            | Add this folder to PROJECT's machine as another checkout. |
| `--repo OWNER/REPO`       | Use or make the machine for this GitHub repository. repose [clones it onto the machine](/docs/run-and-attach#start-from-a-github-repository) and copies nothing from this folder. |
| `--temp [DURATION]`       | A new [temporary machine](/docs/lifecycle#temporary-machines), destroyed with no snapshot after DURATION (`10m` to `24h`, default `24h`). |
| `--bridge`                | Also [bridge your Chrome](#repose-browser-bridge-project) while attached. |
| `--bridge-allow HOST`     | Bridge, and let agents use only this site. Repeatable. |
| `--multiplexer NAME`      | `tmux` or `herdr`, from the next start. Default: [`default_multiplexer`](#config-toml). |
| `--session [ID]`          | Bring one of this laptop's [Claude Code conversations](/docs/agents#continue-a-conversation-on-the-machine) and open it. Default: this checkout's newest. |

### `repose attach [PROJECT[:CHECKOUT]] [WINDOW]`

Attach to the project's session without syncing. A stopped machine starts first. A dropped connection reconnects on its own.

| Flag                    | What it does |
| ----------------------- | ------------ |
| `-w`, `--window NAME`   | Open on this window, as `repose ps` names it. Same as WINDOW. |
| `--bridge`              | Bridge your Chrome while attached, as on `run`. |
| `--bridge-allow HOST`   | Bridge with an allowlist, as on `run`. |
| `--session [ID]`        | Bring a Claude Code conversation, as on `run`. |

### `repose sync [PROJECT]`

Copy this checkout's [current work](/docs/sync) to the machine, without attaching. It starts the machine if needed. A machine made in the dashboard is found by its repository; when the folder has the name of a machine with no checkout, `sync` asks to use it. `git fetch repose` brings [the machine's commits back](/docs/sync#getting-work-back).

The agent's commits on the machine stay on their branch. When the machine changed a file you changed too since the last sync, `sync` writes nothing, names the files and exits 6. From a terminal it asks which copy to keep, unless the machine's change is committed: then you merge `repose/<branch>` on your laptop first.

| Flag                      | What it does |
| ------------------------- | ------------ |
| `--stash-machine`         | Move the machine's uncommitted changes to its git stash first. |
| `--discard-machine`       | The same, and end a merge or rebase in progress there. |
| `--size tiny\|small\|large\|xl` | Size of a new or stopped project, as on `run`. |
| `--temp [DURATION]`       | A new temporary machine, as on `run`. |
| `--multiplexer NAME`      | `tmux` or `herdr`, as on `run`. |
| `--session [ID]`          | Bring a Claude Code conversation. Resume it with `claude --resume`. |
| `--json`                  | Print the project as JSON. |

### `repose ps [PROJECT] [WINDOW]`

The project's windows and each agent's [state](/docs/agents#agent-states). Needs the machine running.

```
$ repose ps
WINDOW      COMMAND  STATE        TREE        ACTIVE
0:shell     bash     -            checkout    3h ago
1:claude*   claude   working      checkout    now
2:claude-2  claude   needs input  worktree-1  12m ago
```

| Flag                  | What it does |
| --------------------- | ------------ |
| `-w`, `--window NAME` | Print that window's last 20 lines. Same as WINDOW. |
| `-n`, `--tail N`      | Print N lines, 1 to 10000. Without a window, every window's. |
| `-q`, `--quiet`       | Window names only. |
| `--json`              | JSON. |

### `repose exec [PROJECT[:CHECKOUT]] [--] COMMAND [ARG...]`

Run one command in the checkout on the machine, with your secrets and the project's [dev environment](/docs/machine#the-projects-dev-environment). Output streams back, and the exit code is the command's. Needs the machine running. If the machine stops while the command runs, `exec` says why and exits `255`.

No shell expands the command. One quoted word with spaces runs in the machine's shell. Quote `~`, or your laptop's shell expands it first. Put `--` before a command that has a project's name.

Input you pipe or redirect into `exec` reaches the command. In a `while read` loop, end the line with `< /dev/null` so `exec` leaves the loop's input alone.

```
$ repose exec npm test
$ repose exec todo-app 'cat ~/out/report.txt | head'
$ tar c out | repose exec todo-app -- tar x -C '~'
```

| Flag                  | What it does |
| --------------------- | ------------ |
| `-i`, `--interactive` | Pass your terminal's input to the command. |
| `-t`, `--tty`         | Give it a terminal. Use both for anything interactive. |
| `--workdir DIR`       | Run in DIR: `checkout`, `worktree-N`, `~/PATH`, `/PATH`, or a path in the checkout. |

### `repose ssh [PROJECT[:CHECKOUT]]`

Open a login shell in the checkout on the machine, outside the session `attach` opens. A stopped machine starts first.

### `repose code [PROJECT[:CHECKOUT]]`

Open the checkout in an editor on your laptop, over [SSH](/docs/ssh-and-editors). It uses VS Code, else Cursor, else Zed. A stopped machine starts first.

| Flag              | What it does |
| ----------------- | ------------ |
| `--editor EDITOR` | `code`, `cursor`, `zed` or `claude` (a Claude Desktop session). Default: `REPOSE_EDITOR`, else `editor` in config.toml. |

### `repose open [LOCAL:]PORT`

Forward a port on the machine to your laptop and open it in the browser, until `Ctrl-C`. `repose open 8080:3000` puts port 3000 on laptop port 8080. Needs the machine running.

| Flag           | What it does        |
| -------------- | ------------------- |
| `--no-browser` | Print the URL only. |

### `repose browser [PROJECT]`

Watch the agents' [browser](/docs/machine#browser) on the machine in a tab on your laptop, and take it over. Needs the machine running.

The command forwards a laptop port to the machine. When you close the tab, repose closes the forward 10 minutes later; run `repose browser` again to reopen it.

| Flag           | What it does         |
| -------------- | -------------------- |
| `--no-browser` | Print the link only. |

### `repose browser stop [PROJECT]`

Stop the view and its forward. The agents' browser keeps running.

### `repose browser bridge [PROJECT]`

Let the agents on the machine browse in [your laptop's Chrome](/docs/your-chrome), with your logins, until `Ctrl-C`. Needs the machine running, and Chrome 144 or newer with [its remote debugging switch](/docs/your-chrome#once-turn-chromes-switch-on) on.

| Flag                  | What it does |
| --------------------- | ------------ |
| `--allow HOST`        | Let agents use only this site; other tabs are hidden. Repeatable. `*.example.com` covers subdomains. |
| `--cdp URL`           | Bridge a browser started with a remote debugging port, such as `http://127.0.0.1:9222`. |
| `--user-data-dir DIR` | The profile folder of Chromium, Brave, Edge or a second Chrome profile. |
| `--no-inspect`        | Don't open `chrome://inspect` when remote debugging is off. |

### `repose mcp forward NAME...`

Let the agents on the machine use [MCP servers](/docs/agents#mcp-servers) that run on your laptop, until `Ctrl-C`. NAME is a server in your laptop's Claude Code, Claude Desktop, Codex or Gemini CLI config, or the command after `--`. Only servers started by a command can be forwarded, not HTTP servers. Needs the machine running.

```
$ repose mcp forward apple-notes
$ repose mcp forward notes -- node ~/mcp/notes.js
```

`[mcp] forward` in [config.toml](#config-toml) forwards servers whenever you're attached.

### `repose mcp rm NAME...`

Take forwarded servers off the machine's agents, from their next start. Alias `remove`.

### `repose mcp list [PROJECT]`

Every MCP server the agents on the machine have, where it comes from, and what it still needs. Alias `ls`, and `repose mcp` alone. Needs the machine running.

| Flag     | What it does |
| -------- | ------------ |
| `--json` | JSON. |

### `repose cp SRC... DST`

Copy files with `scp`. One side is the machine: `PROJECT:PATH`, or `:PATH` for this checkout's project. A relative path starts in the checkout. Needs the machine running.

### `repose paste [PROJECT]`

Copy the image on your clipboard, up to 50 MB, to the machine and paste its path into the active pane. On Linux it needs `wl-clipboard` or `xclip`. Needs the machine running.

| Flag            | What it does |
| --------------- | ------------ |
| `--window NAME` | Paste into this window or herdr agent instead. |
| `--print`       | Copy the image and print its path; paste nothing. |

### `repose sessions`

This laptop's [Claude Code conversations](/docs/agents#continue-a-conversation-on-the-machine) in this checkout, newest first, for `--session`. `-q`/`--quiet` prints whole ids; `--json` for JSON.

## Projects

### `repose ls`

Every project in a table. `*` marks the project a command run here acts on.

| Flag            | What it does |
| --------------- | ------------ |
| `--json`        | Full records. |
| `-q`, `--quiet` | Names only. |
| `--destroyed`   | Destroyed projects `repose restore` can still bring back, and for a week those that went with a [removed host](/docs/own-hardware#snapshots-stay-on-its-disk). |
| `--all`         | With `--destroyed`, every row, each with the id that restores it. |

### `repose status [PROJECT]`

One project in detail:

```
$ repose status
todo-app  running 2h14m  large
  agents     claude-2 needs input 4h, claude working
  checkout   main: 3 commits not on this laptop, 2 files not committed
  listening  node :5173 up 3d 410.0 MB, on your laptop
  disk       6.2 GB of 39.0 GB (40G disk), snapshot 11h08m ago
  last event 14m ago, claude finished "Added auth flow"
```

| Flag                 | What it does |
| -------------------- | ------------ |
| `--json`             | The project's record, with the checkout under `git`. |
| `-f`, `--follow`     | Redraw every 5 seconds until Ctrl-C. |
| `--wait STATE`       | Wait until the machine is in STATE, a [project state](/docs/lifecycle#states). Exits 1 on `error`. |
| `--timeout DURATION` | How long `--wait` waits. Default `10m`. |

### `repose start [PROJECT]`

Start a stopped machine, thaw a frozen machine, or restart one in `error`. Doesn't sync. When your plan's memory is full, asks to freeze a running machine and open the target. `--json` prints the project.

### `repose freeze [PROJECT...]`

Save each running machine's memory to encrypted disk and release its plan memory without stopping tmux, dev servers, or running processes. Returns once the freeze starts so you can open another machine right away; a freeze that fails notifies you. Run inside a machine, `freeze` refuses to target that machine.

| Flag | What it does |
| ---- | ------------ |
| `--wait` | Wait for the encrypted memory save to finish. |
| `--json` | The project as JSON. |

### `repose stop [PROJECT...]`

Stop the machine and snapshot its disk ([Stop and start](/docs/lifecycle#stop-and-start)). Run inside a machine, `stop` refuses to target that machine and `--unused` skips it.

| Flag                    | What it does |
| ----------------------- | ------------ |
| `--no-snapshot`         | Stop without a snapshot. |
| `--unused`              | Stop every [unused](/docs/lifecycle#unused-machines) machine. |
| `-y`, `--yes`           | Don't ask when an agent is working or needs input. Needed without a terminal. |
| `--wait`                | Wait for the snapshot and shutdown. |
| `-w`, `--window WINDOW` | Close one agent's window, and its worktree if nothing would be lost. The machine keeps running. |
| `--json`                | The project as JSON. |

### `repose restart [PROJECT]`

Stop a running machine and start it again, booting any pending [base update](/docs/machine#base-updates). Doesn't take a snapshot unless `--snapshot` is set. Refuses to target the machine it runs inside.

| Flag          | What it does |
| ------------- | ------------ |
| `--snapshot`  | Take a snapshot before stopping. |
| `-y`, `--yes` | Don't ask when an agent is working or waiting for an answer. Needed without a terminal. |
| `--json`      | The project as JSON. |

### `repose rm [PROJECT...]`

Delete the machine and its disk. A final snapshot is kept 30 days, except for a temporary machine. On a [host of your own](/docs/own-hardware#snapshots-stay-on-its-disk) the snapshot is on that host, and removing the host deletes it. Refuses to target the machine it runs inside.

Nothing is fetched first: run `git fetch repose` before `rm` if the machine has commits your laptop lacks. `-y`/`--yes` skips the question; `--wait` waits for the delete and shows each step. On a host of your own whose disk is nearly full, `rm` may keep no final snapshot, and says so before it asks.

`repose rm PROJECT:CHECKOUT` removes only [a checkout `run --on` added](/docs/run-and-attach#several-repositories-on-one-machine), with its worktrees and uncommitted work.

### `repose keep [PROJECT] [DURATION]`

Make a [temporary machine](/docs/lifecycle#temporary-machines) a normal one. With DURATION (`10m` to `24h`) it stays temporary and is destroyed that long from now.

### `repose restore [NAME]`

Bring back a project destroyed in the last 30 days ([Destroy and restore](/docs/lifecycle#destroy-and-restore)). With no NAME, this checkout's.

| Flag                | What it does |
| ------------------- | ------------ |
| `--as NEW-NAME`     | Restore under another name. |
| `--snapshot ID`     | Restore this snapshot. |

### `repose resize [PROJECT] [DISK]`

Grow the project's disk: `repose resize 80G`, up to 2 TB. Disks can't shrink. On a Linux [host of your own](/docs/own-hardware#when-a-host-is-full), one disk can grow to 90% of the host's disk pool.

| Flag                         | What it does |
| ---------------------------- | ------------ |
| `--size tiny\|small\|large\|xl` | [Change the size](/docs/machine#changing-the-size). A running machine restarts, which ends every process on it. Refuses to target the machine it runs inside. |
| `--gpu`                      | Turn Apple Silicon GPU passthrough on ([GPU on a Mac](/docs/machine#gpu-on-a-mac)). A running machine restarts, which ends every process on it. Owned macOS 27+ Macs only. |
| `--no-gpu`                   | Turn Apple Silicon GPU passthrough off. A running machine restarts, which ends every process on it. |
| `-y`, `--yes`                | Don't ask first. Needed without a terminal. |
| `--json`                     | Print the project as JSON. |

### `repose logs [PROJECT]`

One of the machine's logs, oldest first. A stopped machine still has its logs.

| Flag                          | What it does |
| ----------------------------- | ------------ |
| `--kind console\|build\|ops`  | `console` (default): output of boots that failed. `build`: the last configuration change. `ops`: one line per operation. |
| `-n`, `--tail N`              | The last N lines. |
| `-f`, `--follow`              | Print new lines as they come. |
| `--since`                     | From a duration ago (`90m`, `2d`), a date or an RFC 3339 time. |
| `--json`                      | One JSON object per line. |

### `repose events [PROJECT]`

Every event in the window, oldest first: agents finishing and asking, snapshots, messages. With no PROJECT outside a checkout, every project.

```text
2026-10-08T20:59:04-04:00  claude (1)  finished  Added tests
2026-10-08T21:12:40-04:00  claude (2)  asks      Drop old table?
```

| Flag             | What it does |
| ---------------- | ------------ |
| `--since`        | The window, as on `logs`. Default `24h`. |
| `-f`, `--follow` | Print new events as they come. |
| `--json`         | One JSON object per line. |

### `repose questions [PROJECT]`

The [questions](/docs/notifications#agents-can-message-you-and-ask-questions) agents are waiting on you to answer, across every project unless you name one. Agents waiting at a terminal prompt are listed after.

| Flag            | What it does |
| --------------- | ------------ |
| `-q`, `--quiet` | Question ids only. |
| `--json`        | JSON. |

### `repose reply [PROJECT] [--] [ANSWER...]`

Answer a waiting question: `repose reply todo-app yes`. Put `--` before an answer that starts with a project's name. A question that asks for a secret takes the value at a hidden prompt or from a pipe, never as words.

A cloud `editor` grant is approved on the dashboard only; `reply` can deny it but not grant it.

| Flag            | What it does |
| --------------- | ------------ |
| `--question ID` | Answer this question, when several are waiting. |
| `--dismiss`     | Cancel the question without an answer. |
| `--json`        | Print the answered question. |

### `repose say [PROJECT] MESSAGE`

Send a message to an interactive agent on a project, typed into its terminal (headless trigger runs take no messages). An agent mid-turn gets it when the turn ends. The message is never kept in an event, a log or a notification.

```
$ repose say todo-app "run the tests before you commit"
```

| Flag             | What it does |
| ---------------- | ------------ |
| `--agent WINDOW` | Which agent, when the machine runs several. |
| `--json`         | Print the message and where it went. |

### `repose relay [PROJECT]`

| Command | What it does |
| ------- | ------------ |
| `repose relay [PROJECT]` | Whether the agents on the machine can [message each other](/docs/agents#agents-that-talk-to-each-other). `--json` for JSON. |
| `repose relay on [PROJECT]` | Turn it on. |
| `repose relay off [PROJECT]` | Turn it off. |

## Snapshots

| Command                                          | What it does |
| ------------------------------------------------ | ------------ |
| `repose snapshots list [PROJECT]`                | The project's snapshots, or every snapshot outside a project. Alias `ls`. `--json` for JSON, `-q`/`--quiet` for whole ids. |
| `repose snapshots create [PROJECT]`              | Take one now. `--json` for JSON. |
| `repose snapshots restore [PROJECT] SNAPSHOT_ID` | Replace a stopped project's disk and start it. Asks first; `-y`/`--yes` doesn't. `--as NAME` restores into a new project instead. Without `--as`, refuses to target the machine it runs inside. |

SNAPSHOT_ID is the 8 characters `repose snapshots list` shows, 4 or more of their start, or the whole id from `repose snapshots list -q`. When what you type matches several snapshots, repose lists them and restores none.

## Secrets

| Command                         | What it does |
| ------------------------------- | ------------ |
| `repose secrets set NAME`       | Asks for the value, or reads it from a pipe. `--from-file PATH` reads a file, `--from-env` reads `$NAME`. `--global` sets it for [every project](/docs/secrets#secrets-for-every-project). |
| `repose secrets import [FILE]`  | Set every `NAME=VALUE` in a `.env` file (default `./.env`). `--mcp` takes your MCP servers' tokens from your laptop's Claude Code config; `-y`/`--yes` replaces without asking. `--global` for your account. `--dry-run` lists the names and sends nothing. |
| `repose secrets list [PROJECT]` | Names and dates, never values. Alias `ls`. `--json` for JSON. `--global` lists your account's. |
| `repose secrets rm NAME...`     | Delete each. Alias `remove`. `--global` for your account's. |
| `repose secrets choose`         | Choose which of your laptop's logins and files `repose run` copies: `gh`, `codex`, `opencode`, `env`, `mcp`. `--off NAME...` and `--on NAME...` set them; `--project` for one project only; `--reset` goes back to the default. |
| `repose github status`          | What the machines reach GitHub with: your `gh` login, repose's GitHub app, or nothing. `--json` for JSON. |

## Webhooks

| Command                            | What it does |
| ---------------------------------- | ------------ |
| `repose webhooks add NAME TARGET`  | Add a [webhook route](/docs/webhooks) to `PORT` or `PORT/PATH` on the machine, and print its URL. `--start` lets a delivery start a stopped machine; `--no-start` is the default. `--json` for JSON. |
| `repose webhooks list [PROJECT]`   | The routes, their targets and last delivery. Alias `ls`. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose webhooks url NAME`         | Print a route's URL. `--json` adds the last 20 deliveries. |
| `repose webhooks rotate NAME`      | Print a new URL. The old one stops working at once. `--json` for JSON. |
| `repose webhooks rm NAME...`       | Remove routes. Alias `remove`. It never asks; `-y`/`--yes` is accepted. |

## API tokens

| Command                          | What it does |
| -------------------------------- | ------------ |
| `repose tokens create NAME`      | Make an [API token](/docs/api) and print it, once. `--scope` is one or more of `read`, `projects`, `config`, `secrets`, `triggers`, `agents`. `--project NAME` limits it to one project. `--expires DAYS`: default 30, at most 365. `--json` for JSON. |
| `repose tokens list`             | Your tokens, their scopes and last use. Alias `ls`. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose tokens rm NAME...`       | Revoke tokens, at once. Alias `remove`. |

An account holds 20 live tokens. These commands need a login, not `REPOSE_TOKEN`.

## Connectors

| Command                                  | What it does |
| ---------------------------------------- | ------------ |
| `repose connectors`                      | `repose connectors list`, with `--json` and `-q`/`--quiet`. |
| `repose connectors list`                 | Your [connectors](/docs/connectors), their status and live grants. Alias `ls`, and `repose connectors` alone. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose connectors add KIND [NAME]`      | Connect a provider, such as `coolify`, `grafana`, `aws`, `azure` or `cloudflare`. Asks for a token; never pass it as an argument. `--url URL` is the provider's address; `--input KEY=VALUE` sets other values; `--auto-read` turns on auto-approval of safe read-only narrow scopes. For `azure`, `--setup` runs local `az` provisioning in one command (with optional `--subscription SUB`, `--resource-group RG`, `--location LOC`, `--no-data-planes`). `--json` for JSON. |
| `repose connectors setup NAME`           | Set up an Azure connector using your local `az` login: creates viewer and editor User-Assigned Managed Identities, attaches OIDC federated credentials, assigns ARM and optional data-plane RBAC roles, and verifies the connector. `--subscription SUB` targets a subscription; `--resource-group RG` scopes RBAC to one existing resource group; `--location LOC` sets the region (default `eastus`); `--no-data-planes` skips data-plane roles; `--dry-run` prints the `az` commands without running them; `--json` for JSON. |
| `repose connectors check NAME`           | Check it again. `--json` for JSON. |
| `repose connectors replace NAME`         | Replace its token. |
| `repose connectors default NAME`         | Make it the one whose environment variables machines get, when you have two of a kind. |
| `repose connectors rm NAME`              | Disconnect it and end its grants. Alias `remove`. Asks first; `-y`/`--yes` doesn't. `--anyway` removes it even when a token it made can't be revoked. |
| `repose connectors rename NAME NEW`      | Rename it. |
| `repose connectors set NAME`             | Change a setting. `--auto-extend on\|off` extends a live grant on a covered scope without asking you (up to 24 hours, with a notice). `--auto-read on\|off` approves safe read-only narrow scopes without asking you (logging a quiet event). Both default to `off`. `--json` for JSON. |
| `repose connectors grant NAME [PROJECT]` | Grant the project's machine NAME without being asked. `--scope SCOPE` (default: the first); `--for DURATION` (default 1h, at most 24h). `--json` for JSON. |
| `repose connectors revoke NAME [PROJECT]`| End the project's live grant of NAME. |
| `repose connectors grants [NAME]`        | The project's grants, or every grant of NAME. `--all` adds ended ones; `--json` for JSON. |

## Your own hardware

A Linux x86 machine or Mac mini of yours joins your account as a host, and your machines run on it: [Your own hardware](/docs/own-hardware).

| Command                  | What it does |
| ------------------------ | ------------ |
| `repose host list`       | Your hosts: state, memory, disk pool, machines and when each last answered. Alias `ls`. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose host rm [NAME]`  | Take it off your account. Its snapshots are deleted, and repose keeps no copy. Asks first; `-y`/`--yes` doesn't. `--force` destroys machines still on an answering host with it (an interactive `repose host rm` asks before doing so, and a host that has stopped answering goes with its machines). Run on that Mac, it also removes repose and every machine on it, and it still does after you removed the host from another computer. For a Linux machine it prints the uninstall line. `--local` leaves your account alone: on a Mac it removes repose and every machine's disk; on Linux it prints the uninstall line. |
| `repose host restart`    | On a Mac that is your host: save every machine's memory, restart the Mac, and bring them back. Asks first; `-y`/`--yes` doesn't. `--force` restarts even if a machine can't be saved; it starts fresh. A machine that stopped during the save is named as lost. If you aren't logged in at the Mac's screen, nothing can be saved: it asks whether to restart anyway. `--json` prints each machine's outcome. |
| `repose host set NAME`   | Change a host's settings. `--freeze on\|off` sets whether a Linux host [freezes idle machines](/docs/secrets#frozen-machines-on-your-own-linux-server); on a host without a TPM chip it asks first. `--voice on\|off` turns [voice dictation](/docs/own-hardware#voice-dictation-on-a-mac) on or off on an Apple silicon Mac (about 830 MB; turning it off deletes the files). `-y`/`--yes` skips prompts; `--json` for JSON. |
| `repose host hold NAME`  | Hold updates on NAME for `--hours` (default 24, at most 168), except security releases. `--clear` ends the hold. `--json` for JSON. |
| `repose host storage show` | Show your S3-compatible bucket for owned-host snapshots. Bare `repose host storage` runs this. `--json` for JSON. |
| `repose host storage set`  | Configure an S3-compatible bucket for owned-host snapshots: `--bucket NAME`, `--region REGION`, optional `--endpoint URL`, `--prefix PREFIX`, and `--no-sse` (for R2 or MinIO). Reads `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, or prompts with hidden secret input. `--json` for JSON. |
| `repose host storage test` | Check that repose can reach your configured snapshot bucket. `--json` for JSON. |
| `repose host storage rm`   | Remove your off-host snapshot bucket config. Existing snapshots stay in your bucket. Asks first; `-y`/`--yes` skips the prompt; `--json` for JSON. |

These commands need a login, not `REPOSE_TOKEN`; `repose host ls` also takes a token with `read`.

### `repose host add [NAME]`

Add a machine of yours as a host.

- **On a Linux x86_64 machine:** prints the installer line to run there as root. Its join token works once, within 24 hours.
- **On a Mac with Apple silicon** (macOS 14 or later, 8 GB): installs repose on this Mac and waits until it joins. You enter your Mac password once.
- **Anywhere else:** prints the `repose host add --join` line to run on the machine you're adding.

| Flag                  | What it does |
| --------------------- | ------------ |
| `--join ARGUMENT`     | Install on this Mac with the argument another machine printed. `--join -` reads it from standard input. |
| `--join-file PATH`    | Read the argument from a file. Prefer this or standard input: the argument carries a key. |
| `--json`              | Print the host, never the token. |

## Triggers

A [trigger](/docs/triggers) starts an agent when a webhook arrives or at a time you choose.

| Command                            | What it does |
| ---------------------------------- | ------------ |
| `repose triggers add NAME`         | Add a trigger, or change one. Flags below. |
| `repose triggers list [PROJECT]`   | Triggers, whether each is active or paused, last run and next fire. Alias `ls`. `--json` for JSON, `-q`/`--quiet` for names. |
| `repose triggers runs [NAME]`      | What they did, newest first, with the run each duplicate repeats. `--all` covers every project. `-n`/`--tail N` (default 20, at most 200). `--json` for JSON, with `run_folder`, the run's folder in the machine; `-q`/`--quiet` for run ids. |
| `repose triggers fire NAME`        | Start a run, paused or not. `--payload FILE` hands it an event (`-` for stdin); `--run RUN` replays an earlier run's event, and dedupe lets it through. `--wait` prints the outcome; `--wait-for DURATION` sets how long (default 5m). `--dry-run` runs the gate and starts no agent. `--json` for JSON. |
| `repose triggers url NAME`         | Print a webhook trigger's URL. |
| `repose triggers pause NAME`       | Stop it firing until you resume it. You get a skipped run for each delivery, and the provider does not retry. `--json` for JSON. |
| `repose triggers resume NAME`      | Let it fire. You get a schedule's next run, and none for the times it missed. `--json` for JSON. |
| `repose triggers rm NAME...`       | Remove them, and a route the trigger made. Alias `remove`. It never asks; `-y`/`--yes` is accepted. |

A machine that runs [herdr](/docs/run-and-attach#herdr-instead-of-tmux) takes no triggers.

### `repose triggers add NAME`

| Flag                   | What it does |
| ---------------------- | ------------ |
| `--route NAME`         | Fire on a delivery to this [webhook route](/docs/webhooks), made if needed. Prints the URL. |
| `-y`, `--yes`          | Take over a route that something else answers, without asking. |
| `--every SPEC`         | Fire on a schedule (below). |
| `-p`, `--prompt TEXT`  | The prompt. |
| `--prompt-file PATH`   | A prompt file already on the machine. |
| `--workdir DIR`        | The session's folder: `checkout`, `worktree-N`, `~/PATH` or `/PATH`. |
| `--agent NAME`         | `claude`, `codex`, `opencode`, `gemini`, `agy` or `pi`. |
| `--timeout DURATION`   | End a run that has worked this long. Default `1h`, at most `24h`. |
| `--concurrency N`      | How many runs at once, 1 to 3. |
| `--gate CMD`           | Run CMD with the payload on stdin; skip the run if it fails. For signature checks. |
| `--dedupe header:NAME` | Skip an event whose key was seen in the last 24 hours. Also `json:FIELD`. |
| `--no-notify`          | Don't notify you when a run fails. |
| `--start`              | Let a fire start a stopped machine. `--no-start` is the default. |
| `--stop-after`         | Stop the machine after the run, if this trigger started it. |
| `--catch-up`           | Run one missed fire when the machine comes back. |
| `--headless`           | Run the agent's one-shot form in the background (default). The run ends when the agent exits. Not for `agy`. |
| `--interactive`        | Open an interactive Workspace thread for each run. |
| `--json`               | Print the trigger. |

SPEC is `every 15m` or `15m` (15m to 24h), `daily 03:00`, `weekdays 07:00`, `weekends 10:00`, `mon,thu 18:30` or `monthly 1 09:00`, with an optional zone (`daily 03:00 UTC`). Without a zone, your laptop's.

## Account

| Command | What it does |
| ------- | ------------ |
| `repose login`                                  | Log in with a code, in a browser. `--no-browser` only prints the link. `--status` prints your account, server and plan, and exits 3 when you aren't logged in. `--browser` is for [other servers](#other-servers). |
| `repose logout`                                 | Log out on this laptop, close active SSH connections here, and revoke its SSH certificate; any remaining sessions close within 30 seconds. `--purge` removes [the CLI's files](#files-on-your-laptop) on this laptop. `--all-devices` revokes your SSH certificates on every device; asks first, `-y`/`--yes` skips the prompt. |
| `repose account`                                | Show your account, plan or free trial status, limits, and current usage. `--json` for JSON. |
| `repose notify`                                 | Where [notifications](/docs/notifications) go, and whether each channel is on, off or broken, with the browsers you turned on in the dashboard. `--json` for JSON. |
| `repose notify set`                             | `--email on\|off`, `--ntfy URL\|off`, `--gchat URL\|off` (a Google Chat webhook), `--slack on\|off\|dm\|CHANNEL`. |
| `repose notify test`                            | Send a test on every channel that's on, and print the result for each. |
| `repose version`                                | Print the version. |
| `repose version update [VERSION]`               | Update to the latest release, or to VERSION. A binary a package manager owns is left to that manager. [Update](/docs/install#update). |
| `repose completion bash\|zsh\|fish\|powershell` | Print a shell completion script. For bash, you need the `bash-completion` package. |
| `repose help [COMMAND]`                         | Help for a command. `repose help environment`, `repose help exit-codes` and `repose help config-file` print the tables below. |

## config.toml

`~/.config/repose/config.toml` is optional.

```toml
default_size = "small"
default_agent = "codex"
editor = "cursor"

[sync]
exclude = ["dist", "*.mp4"]

[logins]
skip = ["gh"]

[mcp]
forward = ["apple-notes"]

[forward]
reverse = [5037, 11434]

[projects.todo-app.forward]
reverse = ["15432:5432"]
```

| Key                   | Default  | What it does                                                                                                                                                                                                |
| --------------------- | -------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `default_size`        | `large`  | Size of new projects: `tiny`, `small`, `large` or `xl`; anything else makes every command exit 2 naming the file. `default_class` is its old name and still works; `default_size` wins when a file has both.                                                                                            |
| `default_gpu`         | `false`  | Attach Apple Silicon GPU passthrough on new machines (`true` or `false`; owned macOS 27+ Mac hosts only). |
| `default_agent`       | `claude` | Agent for new projects: `claude`, `opencode`, `codex`, `gemini`, `agy` or `pi`. |
| `editor`              | none     | What `repose code` opens: `code`, `cursor`, `zed` or `claude`. `--editor` and `REPOSE_EDITOR` win over it.                                                                                                  |
| `default_multiplexer` | none     | `tmux` or `herdr` for new projects. Without it, a project you create from a herdr pane gets herdr and any other gets tmux. Any other value stops every command with an error naming the key.                |
| `sync.exclude`        | none     | More gitignore-style patterns the sync leaves out.                                                                                                                                                          |
| `logins.skip`         | none     | Logins `repose run` leaves on your laptop: `gh`, `codex`, `opencode`, `env`, `mcp`. `repose secrets choose` sets it.                                                                                        |
| `mcp.forward`         | none     | MCP servers [`repose mcp forward`](#repose-mcp-forward-name) runs whenever you're attached to any project, until the last attach to that project ends.                                                      |
| `forward.reverse`     | none     | Ports of your laptop that the machine's `localhost` reaches while you're attached: `5037` for the same port on both sides, `"15432:5432"` to listen on another one, at most 16, 1024 and above, not 9222, 9229, 2375 or 2376. Everything on the machine, agents included, reaches a lent port as a program on your laptop would: see [Your laptop's ports on the machine](/docs/machine#your-laptops-ports-on-the-machine). |
| `projects`            | none     | Per-project tables. `[projects.NAME]` `gpu` overrides `default_gpu` for that project. `[projects.NAME.logins]` with `skip` replaces `logins.skip` for that project; `skip = []` copies everything for it. `[projects.NAME.mcp]` with `forward` adds servers for that project, and `[projects.NAME.forward]` with `reverse` adds ports. |
| `api_url`             | hosted   | See [Other servers](#other-servers).                                                                                                                                                                        |
| `logto_issuer`        | hosted   | The login server. See [Other servers](#other-servers).                                                                                                                                                      |
| `logto_client_id`     | hosted   | The CLI's application id there. See [Other servers](#other-servers).                                                                                                                                        |

For a key repose doesn't read, or a `default_agent` it doesn't know, you get a warning on stderr, and the rest of the file still applies. A repository can also hold a `repose.toml` file with `gpu = true` to opt new machines for that checkout into GPU passthrough.

## Environment variables

| Variable                     | What it sets                                                                                                                                                                                |
| ---------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `REPOSE_PROJECT`             | The project to act on, like `--project`.                                                                                                                                                    |
| `REPOSE_NO_FORWARD=1`        | Don't forward ports automatically while attached, in either direction.                                                                                                                      |
| `REPOSE_TIMING=1`            | Print how long each step of `run` and `attach` took.                                                                                                                                        |
| `REPOSE_NO_SPINNER=1`        | One line per step instead of a progress line. `TERM=dumb` does the same. Questions are still asked.                                                                                         |
| `REPOSE_NO_FASTPATH=1`       | Check with the server before every connection instead of reusing the last one. Slower; for when a connection keeps failing.                                                                 |
| `REPOSE_SSH_DIRECT=off`      | Skip direct LAN and VPN probing for your own hosts and connect through `ssh.repose.run`.                                                                                                    |
| `REPOSE_NO_BROWSER=1`        | Never open a browser, even with `repose login --browser` or for a link the machine opens while you're attached.                                                                             |
| `REPOSE_NO_INPUT_PROXY=1`    | Don't copy dropped files or pasted images to the machine; `run` and `attach` hand the terminal straight to `ssh`. `REPOSE_INPUT_PROXY=0` is its old name.                                   |
| `REPOSE_NO_CLIPBOARD_PATH=1` | On macOS, leave the clipboard alone while you are attached, so `Cmd+V` with only an image on it pastes nothing; `Ctrl+V` still pastes the image. `REPOSE_CLIPBOARD_PATH=0` is its old name. |
| `REPOSE_API_URL`             | Like `--api-url`.                                                                                                                                                                           |
| `REPOSE_TOKEN`               | An [API token](/docs/api) to use in place of your login. Commands that open SSH (`run`, `attach`, `exec`, `ssh`, `cp`) need a login and are refused with it; `repose login --status` says which token the api sees.                                     |
| `REPOSE=1`                   | Set on every repose machine, so scripts can tell where they run.                                                                                                                            |
| `XDG_CONFIG_HOME`            | If set, the CLI's files are in `$XDG_CONFIG_HOME/repose/`.                                                                                                                                  |
| `CLAUDE_CONFIG_DIR`          | Where your laptop's Claude Code setup is copied from, instead of `~/.claude`.                                                                                                               |
| `CODEX_HOME`                 | Where `repose mcp forward` reads your Codex config, instead of `~/.codex`.                                                                                                                  |
| `WAYLAND_DISPLAY`            | On Linux, `repose paste` reads the Wayland clipboard with `wl-paste` when this is set.                                                                                                      |
| `DISPLAY`                    | Otherwise it reads the X11 clipboard with `xclip`.                                                                                                                                          |
| `REPOSE_EDITOR`              | The editor `repose code` opens: `code`, `cursor`, `zed` or `claude`, over `editor` in config.toml.                                                                                          |

## Other servers

Running all of repose yourself is free and experimental, with no guide yet. Point the CLI at another server with `--api-url URL`, `REPOSE_API_URL` or `api_url` in config.toml; the URL ends in `/v1`. `logto_issuer` and `logto_client_id` pick the login server, which must be Logto.

`repose login --browser` logs in through a browser on this computer. It needs a login application with a loopback redirect, which the hosted one doesn't have.

## Files on your laptop

| Path                | What it holds |
| ------------------- | ------------- |
| `~/.config/repose/` | `config.toml` and your login. On macOS the refresh token is in the keychain. |
| `~/.ssh/repose/`    | The CLI's SSH key, its 24-hour certificate, and the SSH config for your projects. |
| `~/.ssh/config`     | One `Include ~/.ssh/repose/config` line at the top. |
| `.git/config`       | The `repose` remote, in each project's checkout. |

`repose logout --purge` removes these on this laptop, except the `repose` remotes and your account's configuration file, without logging out your other devices.

## Output

Tables print local time; `--json` prints UTC. Progress goes to stderr. Scripts should read `--json` or `-q`, since table and message text can change between releases.

## Exit codes

With `--json`, repose prints a failure as one JSON object, on one line, on stderr, with the same exit code:

```json
{"error": {
  "code": "unauthenticated",
  "message": "Not logged in. Run `repose login`.",
  "exit": 3
}}
```

`code` is the api's error code when the api refused, and otherwise names the exit code: `failed`, `usage`, `unauthenticated`, `not_found`, `not_running`, `dirty_tree`, `payment_required`, `capacity`, `build_failed` or `interrupted`; `unreachable` when the network failed. Scripts read `code` and `exit`. `message`'s words can change.

| Code | Meaning |
| ---- | ------- |
| 0 | Worked. |
| 1 | Failed, or you answered no to a question; the message says why. A network failure, the login server's included, exits 1 too. |
| 2 | Wrong usage. |
| 3 | Not logged in, the login expired, or `REPOSE_TOKEN` was refused. |
| 4 | No such project. |
| 5 | The machine isn't running. |
| 6 | The machine changed files the sync would write, in its commits or outside them, or is in the middle of a merge or rebase; the sync stopped. From a terminal it [asks which copy to keep](/docs/sync#when-the-machine-has-changes-of-its-own) first. |
| 7 | A plan or account limit refused it (memory, disk, egress, the project count), or a payment problem; the message names it. |
| 8 | No capacity, before or during a start. The message says which kind and what works for it: free memory, the host's disk pool, its build queue, its store, or a host being emptied. Stopping a machine frees memory, and nothing else. Choosing a plan while every seat is taken answers with your place on the [waitlist](/docs/limits#when-repose-is-full) and this code too, and so does `repose host add` when repose has no room for another host. |
| 10 | A configuration change failed: a build, or an install on the machine. |
| 130 | Interrupted with `Ctrl-C`, at a question too. |

Once `run`, `attach` or `ssh` has connected you, the exit code is `ssh`'s; `255` means the connection dropped for good. `repose cp` returns `scp`'s, and `repose exec` the command's.
