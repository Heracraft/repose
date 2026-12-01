---
title: Agents
description: The agents on every machine, how each logs in, and how to let them run without asking.
section: Using repose
order: 15
---

Every machine has six coding agents installed, unmodified:

| Agent           | `--agent`  | Login                                      | States                     |
| --------------- | ---------- | ------------------------------------------ | -------------------------- |
| Claude Code     | `claude`   | Log in once, or a setup token              | working, needs input, idle |
| Codex CLI       | `codex`    | Copied from your laptop                    | working, idle              |
| opencode        | `opencode` | Copied from your laptop                    | working, needs input, idle |
| Gemini CLI      | `gemini`   | `GEMINI_API_KEY` secret, or on the machine | working, idle              |
| Antigravity CLI | `agy`      | On the machine                             | working, idle              |
| pi              | `pi`       | A provider's API key as a secret           | working, idle              |

`repose run -p "prompt"` uses Claude Code. To use another agent for one prompt:

```
repose run --agent codex -p "port the build scripts to bun"
```

All six get new versions with platform updates. Antigravity CLI is on machines that run the Ubuntu base; an [older machine](/docs/machine#older-machines) has the other five.

To change the default for projects you create from now on, set `default_agent = "codex"` in `~/.config/repose/config.toml`. Where new machines run the older NixOS base, `default_agent = "agy"` is not used, and `run` says so. `repose run --agent codex`, without `-p`, changes it for this project. An agent gets the checkout's [dev environment](/docs/machine#the-projects-dev-environment) however it was started.

## Start one from the dashboard

A running machine's page has **Start agent** under **Agents**: pick the agent and press it. The agent opens in a window of its own in the machine's tmux session, in the checkout, or in `/home/dev` on a machine with none, as `repose run` starts one from your laptop, and shows under **Agents** once it reports. A window of that agent already open is left as it is, and the page says the agent is already running. For Claude Code, **Remote Control** turns on [Remote Control](#drive-it-from-the-claude-app) for the machine first, and it stays on for that machine; Claude Code's own `disableRemoteControl` setting turns it off, as below. A machine whose terminals are herdr's starts agents with `repose run` only. The [API](/docs/api) route is `POST /projects/:id/agents`, with `agent` and `remote_control`.

Claude Code needs a login on the machine the first time ([Log in](#log-in)); until then its window waits on the login, and **Open in Claude** or `repose attach` gets you to it. Antigravity CLI's first start in a window shows a colour scheme, Google's terms and a sign-in, which wait for you there the same way.

## Permissions

Claude Code starts in `bypassPermissions` mode on every machine: it runs commands and edits files without asking. Your deny rules still apply, and removing a critical path such as a home directory still asks.

To start in another mode, set `defaultMode` in `~/.claude/settings.json`, on your laptop (copied to every machine at `run`) or on one machine. Your value is kept.

```json
{
	"permissions": {
		"defaultMode": "default"
	}
}
```

`Shift-Tab` switches modes inside a session. A machine in bypass mode doesn't show Claude Code's one-time offer to make auto mode your default; `Shift-Tab` or `defaultMode` set to `auto` still gets you there.

Claude Code also starts with its fullscreen renderer, which fills the tmux window and scrolls inside itself. Set `"tui": "default"` in `~/.claude/settings.json`, on your laptop or the machine, to draw it inline, or run `/tui default` in Claude Code.

Codex CLI also starts without asking: `approval_policy = "never"` and `sandbox_mode = "danger-full-access"`, from the machine's system config. To start it otherwise, set those keys in `~/.codex/config.toml` on the machine. That file wins over the system config one key at a time, so setting only `approval_policy` leaves the sandbox as the machine set it. The file belongs to that one machine; your other machines keep what they had, and a machine restored from its snapshot gets a copy.

Antigravity CLI also starts without asking: the machine sets `"toolPermission": "always-proceed"` in `~/.gemini/antigravity-cli/settings.json` when that file has no `toolPermission`. Your own `ask` and `deny` rules there still apply, and a business or enterprise account keeps its own permission system. Set your own `toolPermission` to change it; yours is kept. A machine on the older NixOS base has no Antigravity CLI.

opencode, Gemini CLI and pi keep their own permission prompts unless you configure them. An agent waiting on one shows as `needs input` (Claude Code and opencode) and sends no notification; answer it in its terminal or in **Messages**.

## Web search

| Agent           | Web search                                           |
| --------------- | ---------------------------------------------------- |
| Claude Code     | Built in.                                            |
| Codex CLI       | Built in, live (below).                              |
| Gemini CLI      | Built in (Google Search).                            |
| Antigravity CLI | Built in.                                            |
| opencode        | With a search provider's API key, below.             |
| pi              | None built in. It can still fetch pages with `curl`. |

**Codex** searches live, since it runs in `danger-full-access` on the machine. Set `web_search = "cached"` in `~/.codex/config.toml` to search a cache of pages instead, or `"disabled"` to turn it off.

**opencode** searches through one of five providers, each with its own key: Exa (`EXA_API_KEY`), Firecrawl (`FIRECRAWL_API_KEY`), Parallel (`PARALLEL_API_KEY`), Tavily (`TAVILY_API_KEY`) or TinyFish (`TINYFISH_API_KEY`). Store the one you have as a secret and every opencode on the machine can search:

```
repose secrets set TAVILY_API_KEY
```

The first search asks which provider to use; set `"websearch": {"provider": "tavily"}` in `~/.config/opencode/opencode.jsonc` on the machine to skip the question, or `"websearch": false` to take the tool away. An opencode that's already running needs a restart to see a new secret.

## opencode version

The machine's `opencode` is version 2. The platform pins it, as it pins every agent, so `opencode upgrade` is off and a new version reaches you with the next machine update.

If you installed version 2 yourself while the machine's `opencode` was version 1, the machine removes that copy from `~/.opencode` the next time you log in, along with the `opencode2` link, and says so. Your config, sessions and logins are elsewhere and stay. Version 1 is gone from the machine; a version 1 plugin of your own won't load, and `~/.config/opencode/plugins/repose.js`, which sends your notifications, serves both.

## Agent states

`repose ls`, `repose ps` and the dashboard show each agent's state as its hooks report it, within about 10 seconds:

- `working`: from your prompt to the end of the turn, including a pause while a background task it started runs. After 2 minutes with no output in its window it shows `idle`, which is also how a turn you interrupted ends.
- `needs input`: waiting for your permission (Claude Code and opencode).
- `idle`: at its prompt.
- `running`: the agent's process is alive and no hook says more. Gemini CLI, Antigravity CLI, pi and opencode show it until their first prompt, and Gemini CLI, Antigravity CLI and pi throughout if you replaced or turned off the machine's extension or plugin for them.

Gemini CLI and pi report through the machine's extension for them, `repose-machine-guide`; Antigravity CLI through the machine's plugin `repose`.

A hookless agent's turn ends in `repose events` as `finished` with the summary `gemini went idle`, once its window has printed nothing for about 90 seconds. On a [herdr project](/docs/run-and-attach#herdr-instead-of-tmux) herdr reports the turn end and the state instead, and a permission prompt it reports sets `needs input`.

A window with another name counts as an agent's while the agent is its foreground program, `claude` typed in the `shell` window for example; Gemini CLI counts only in a window named `gemini`, because it runs as `node`.

An agent outside any terminal repose can see, such as Claude Code in a [Claude Desktop](/docs/ssh-and-editors#claude-desktop) session, shows with `no terminal` where the window goes: on the dashboard, in `repose status`, and after the windows in `repose ps`. It's listed from its session's start to its end, or until its process ends. Its state comes from its hooks as above; with no window to read, a turn that sends no hook and uses no CPU for 10 minutes shows `idle`. A working one counts as busy, as an agent in a window does: `repose stop` asks first. A machine lists such agents from its next [base update](/docs/machine#base-updates).

## Drive it from the Claude app

Claude Code has its own [Remote Control](https://code.claude.com/docs/en/remote-control): a session on one machine shows up in the Claude app on your phone, on the desktop app and at claude.ai/code, where you can read it, prompt it and answer its permission prompts. repose can switch it on for a machine. It's off until you ask for it:

```toml
remote_control = true

[projects.todo-app]
remote_control = false
```

With it on, and once you've [logged in](#log-in) with a claude.ai subscription, the next `run` or `attach` sets it up. Each agent window registers itself, and a `remote-control` window on the machine runs `claude remote-control`, which is what lets you start a new session on the machine from the app. Turning it on is your yes to Claude Code's own `Enable Remote Control?` question on that machine, so the window starts serving without asking; turning it off takes that yes back. Sessions you start from the app each get their own git worktree, so they don't write in the checkout an agent is already working in; `git fetch repose` brings their branches to your laptop.

The `remote-control` window shows in `repose ps` as a `claude` agent, because that's what runs in it. While you drive a session from the app it reads `working`, like a prompt you typed. From the machine's next [base update](/docs/machine#base-updates), a session that Claude Code runs as its own process shows as its own `claude` with `no terminal`; otherwise it reports under the `remote-control` window.

A session from the app runs with the machine's [permission mode](#permissions), which is `bypassPermissions` unless you set another one. Your claude.ai login is then a second way to run commands on the machine as `dev`, alongside your repose login and its SSH certificate. Turn on **Require trusted devices** in your Claude settings if you want phone access bound to an enrolled device.

Claude Code's own settings win over repose's: `disableRemoteControl` or `remoteControlAtStartup: false` in your laptop's `~/.claude/settings.json`, which `run` [copies to the machine](#your-agent-setup-comes-along), stops all of this whatever `remote_control` says. Remote Control needs a claude.ai subscription: a `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` secret can't use it, and repose starts nothing when either is set. On a Team or Enterprise plan an Owner has to turn Remote Control on first.

A [paused or frozen machine](/docs/lifecycle#paused-and-frozen-machines) is offline in the app, and nothing you do there wakes it.

Decisions you want to make while you're away still go through `repose-ask`: a question asked inside Claude lets the machine pause 15 minutes later, and your answer waits until something wakes it.

## Let it ask you

Any agent can message you or ask you a question from the machine with `repose-notify`, `repose-notify --done` and `repose-ask` ([Agents can message you and ask questions](/docs/notifications#agents-can-message-you-and-ask-questions)). The machine's guide for agents says when to use each, and a rule in `CLAUDE.md` or `AGENTS.md` overrides it.

`repose-presence` prints `attached` while you're at the machine and `away` while you aren't, by the same reading as the notification hold: a tmux client or an SSH connection, your editor and a herdr bridge included. The guide tells an agent to run it before it hands you a URL for a port on the machine, so it offers `http://localhost:PORT` while that port is on your laptop, and while it isn't, opens a [quick tunnel](/docs/machine#ports) to the port and sends you the public link, which it closes when you're done. It exits 0 either way, and 1 when the machine's agent service doesn't answer.

## Send it a message

`repose say "run the tests before you commit"` sends a message to the agent on a project. The machine types it into the agent's own terminal, so the agent reads it as your next prompt and answers in the session you attach to.

On the dashboard, **Messages** on a project's Overview is the same conversation, on a laptop or a phone. It lists what you sent, with what became of each message, and what the agents said back: the end of each turn with the first 200 characters of the agent's last message, its [`repose-notify`](#let-it-ask-you) messages, its questions and its permission prompts. It shows the latest 3, two lines of each; **Show all** opens a longer one, and **Earlier messages** adds ten more at a time. The terminal has the full text. Write the next message in the box under it and press Enter; Shift+Enter starts a new line. The box goes to the machine's agent; with more than one, pick it in **To**, which starts on the agent that spoke last.

An agent at its prompt gets the message at once, and so does one that has not had a prompt yet, such as a Gemini CLI you just started. An agent in the middle of a turn gets it when the turn ends: the six agents don't all take input typed mid-turn, and a message half-swallowed is worse than one that lands five seconds later. One message waits per agent, so a second while one waits replaces it.

A Claude Code with [no terminal](#agent-states), such as Claude Desktop's, gets the message through its own inbox, the one Claude Code sessions message each other on. It goes in at once and Claude Code queues it: an idle session starts a turn on it, a working one reads it between steps. Claude Code shows it as a message from another session, not as your own prompt, so it can't approve a permission prompt for you. The machines set Claude Code's `crossSessionInbound` setting to `accept` in `~/.claude/settings.json`, unless you set it yourself. With your own `hold`, each message waits in that session for you to approve it, and with `refuse` it is turned away; `repose say` still says it was sent, because Claude Code doesn't tell the sender. In the dashboard's **To** it reads `claude · no terminal`. Two of them read with when each started, `claude (started 09:12)`, in **To**, on the Agents card and in **Messages**. A session whose hooks gave the machine no inbox isn't offered in **To**. Any other agent with no terminal can't take a message: `repose say` refuses with `codex runs outside a terminal repose can type into`, and the dashboard's box says the same. Write to it where it runs.

An agent showing a dialog in its terminal isn't typed into, because the Enter that sends the message would answer the dialog: Claude Code's "Is this a project you trust?" answers "No, exit" and quits, and a question it asks you, a plan to approve or a permission prompt would take its first option. An agent that hasn't finished starting is refused the same way: Claude Code's first-run, login and API key screens, Codex's sign-in, Gemini CLI's sign-in choice and agy's colour and data-use screens. `repose say` exits 1 with a line that names the dialog and how to reach it, ``claude is asking you a question in its terminal, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again.``, and the dashboard's box says the same, with the command under it to copy. The `repose attach` under **Connect** opens on the window of the agent the box writes to. The machine trusts your home folder, `/home/dev`, and the project's checkout for Claude Code. Claude Code keys trust on a git repository's root, so the trust dialog still shows once in another repository you clone or create under the home, and in a folder outside the home, such as `/tmp`; an answer you gave yourself is kept. Claude Code's dialog for a server in the checkout's `.mcp.json`, and Codex's, Gemini CLI's and Antigravity CLI's folder trust, are refused the same way. A message that was waiting for the end of a turn and met a dialog is not sent, and **Messages** shows it as not delivered, with why.

`--agent WINDOW` picks the agent when the machine runs more than one; without it, a machine with several names their windows and sends nothing. A [trigger's run](/docs/triggers) takes a message only when you name its window or it is the machine's only agent. The dashboard sends to the agent named under the box. Full options are under [`repose say`](/docs/cli#repose-say-project-message).

A delivered message is an event, so `repose events` and the project page show that the agent got one and who sent it. The message itself is never in an event, a log line or a notification.

## Agents that talk to each other

Every agent on the machine has three tools from repose's `repose-agents` server: `agents_list` lists the other agents on the machine with their ids, `agent_send` sends one a message, and `agent_wait` waits for its answer, the end of its turn, or a question it asks you. Ask one agent to hand work to the others, whatever their brand: "give the tests to codex in w2, the docs to opencode in w3, and tell me when both are done." Messages stay on the machine.

A message goes the way a [`repose say`](#send-it-a-message) does, named for the agent that sent it: `[from claude w1 (a1b2c3d4e)] run the tests`, then a line saying how to answer. An agent at its prompt gets it at once, one in the middle of a turn when the turn ends, and one showing a dialog doesn't get it. When the sender is idle, the answer and the end of the other agent's turn are typed into its terminal as one message from `the agent relay`; a sender waiting in `agent_wait` gets them there instead.

- A message is at most 3,840 bytes. One waits per agent: while another agent's message waits on one, a second is refused until the first goes in, unless it answers that agent, which then gets it with the next message from the agent relay. Your own `repose say` still replaces any waiting message.
- A message that never goes in (the agent showed a dialog, its window closed, your own `repose say` took its place) comes back to the sender as `not_delivered`, with why.
- A chain of messages, each sent from a turn the one before started, ends at 6. A prompt you type starts a new chain. The end of an agent's turn reaching the sender is not part of a chain.
- Two agents can send each other 30 messages an hour, and one agent 30 a minute.
- A [trigger's run](/docs/triggers) gets messages and can't send them, because it reads text from outside.
- Codex runs its sessions in one shared background process, and so does an opencode you start without a prompt. While two of either kind run, repose can't tell which one is sending, so their sends are refused; whoever sent to them still hears when their turns end.
- A Claude Code with [no terminal](#agent-states), Claude Desktop's for one, gets messages through its inbox, as a `repose say` does; any other agent with no terminal can't take one.

Each delivery is an event naming who sent it, as a `repose say` is. The message itself is never in an event, a log line or a notification.

It's on for every machine on the Ubuntu base; a machine on the NixOS base has no relay. [`repose relay off`](/docs/cli#repose-relay-project), or unticking **Let the agents on this machine message each other** on the project's **Config** tab, turns it off at once on a running machine once its host has had the next host update, and before that at the machine's next start; both show how many messages the agents sent each other in the last 24 hours. Off, the tools stay and answer that the relay is off.

## Log in

Logins are kept on the machine's disk, except Claude Code's. They survive stops and are in snapshots.

**Claude Code.** Its login is never copied from your laptop, so log in once on any of your machines: type `claude`, approve in the page that opens in your laptop's browser, and paste the code back. Your other machines on the same host are then logged in too, including ones you create later; machines on another host need their own login. The file Claude Code writes lives on the host, shared into each of your machines, and repose never opens it. It isn't in snapshots, it outlasts destroying a project, and it's deleted 30 days after your last machine is gone.

Instead of logging in, you can store a long-lived token from your laptop as a secret. Remote Control, connectors and Claude in Chrome then don't work.

```
claude setup-token
repose secrets set CLAUDE_CODE_OAUTH_TOKEN
```

An API key works the same way: `repose secrets set ANTHROPIC_API_KEY`.

**Codex and opencode.** Your laptop's login is [copied at each `run`](/docs/secrets#logins-copied-from-your-laptop).

**Gemini CLI.** Store `GEMINI_API_KEY` as a secret, or run `gemini` on the machine and log in there.

**Antigravity CLI.** Run `agy` on the machine and sign in there. Its first start also asks you to pick a colour scheme and to accept Google's terms, once, in its window.

**pi.** Store your model provider's key, such as `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`.

## Your agent setup comes along

`run` and `attach` copy from your laptop's `~/.claude/`: `CLAUDE.md`, `settings.json`, `skills/`, `agents/`, `commands/`, `output-styles/`, `keybindings.json`, and scripts your hooks or status line run. Plugins you enabled are installed on the machine in the background. Codex, opencode, Gemini CLI, Antigravity CLI and pi get your MCP servers, and Codex and opencode your login; nothing from their own config directories.

Your `settings.json` is merged into the machine's: your keys win, and permission lists are combined, so answers you gave on the machine are kept. Keys that hold a credential or run one (`env`, `apiKeyHelper` and the cloud auth helpers) are removed first. Hooks are combined per event, so a hook set up on the machine, such as herdr's `SessionStart` hook, stays next to yours, and a hook you delete on your laptop stays on the machine; one that calls a command the machine doesn't have, such as macOS's `afplay`, is left out with a note.

Never copied: your login, conversation history, anything in `~/.claude.json` besides your MCP servers, and anything named like a key or credential.

## Continue a conversation on the machine

`repose run --session=ID` brings one of this laptop's Claude Code conversations to the machine and opens a window on it with `claude --resume`:

```
$ repose sessions
ID        LAST USED     FOLDER  TITLE
907f3a2c  2 hours ago   .       Payments refactor
4d1be880  3 days ago    web     Make the table sortable

$ repose run --session=907f3a2c
```

It works the same on `repose attach`, and on `repose sync`, which brings the conversation and starts nothing. Add `-p` and the prompt is the conversation's next turn. The machine's Claude Code resumes a conversation only when you ask for one this way; otherwise every window starts fresh.

Conversation history is [not part of the copy](#your-agent-setup-comes-along), so nothing comes until you name it, and then only that one conversation: its own transcript, its subagents' transcripts, the tool results it points at and its todos. Your other conversations, your shell history and your login stay on your laptop.

Your laptop's paths inside the conversation become the machine's, so the files it talks about are the files it finds: your checkout becomes the machine's checkout, and your home becomes `/home/dev`. A conversation that ran in a folder of the checkout lands in the same folder on the machine, and the window opens there.

A transcript over 64 MB doesn't travel, and `--session` says so by its size. The files beside it stop at 32 MB in all; a tool result left behind reads to the agent as one that was cleaned up.

Work on the conversation in both places and the machine's copy is the one that can be ahead. If it has more of the conversation than your laptop, or a window on the machine is open on it, `--session` leaves it as it is, says so, and takes you to it. Otherwise the machine's copy is replaced and the one it had is kept beside it as `<id>.jsonl.repose-prev`.

## MCP servers

Every agent on the machine has the [browser tools](/docs/machine#browser) `playwright` and `chrome-devtools`, and the tools of [agents that talk to each other](#agents-that-talk-to-each-other), `repose-agents`. In place of Claude in Chrome, `repose browser bridge` lends those tools [your laptop's Chrome](/docs/your-chrome), logins included.

`run` and `attach` copy the MCP servers in your laptop's Claude Code config, `~/.claude.json`: the ones at user scope and the ones you added for this checkout. They reach every agent on the machine, except that Antigravity CLI gets no remote server with a token in its address or headers: it sends `${NAME}` as written. A server you added to another agent on your laptop stays there. `repose secrets choose --off mcp` stops the copy.

Tokens stay on your laptop. Each becomes `${NAME}`, and `run` names the secrets the machine lacks. `repose secrets import --mcp` sets them from your laptop's values, or `repose secrets set NAME` sets one. A secret set with `--global` reaches [every project](/docs/secrets#secrets-for-every-project), so `repose secrets import --global --mcp` sets the tokens of your user-scope servers once for all of them. [`repose mcp list`](/docs/cli#repose-mcp-list-project) shows `needs NAME` for a server still waiting on one. A server that starts with a command reads its secrets each time an agent starts it; one that reaches a URL is left out of every agent until its secrets are set. An agent that's already running sees a new server, or a secret you just set, after you restart it. An opencode that `repose run -p` or a trigger started runs its own server and is restarted the same way; any other opencode uses the machine's background service, which holds the servers and is restarted for you.

A server that signs in with OAuth needs a sign-in from `/mcp` in Claude Code on the machine while you're attached, since the sign-in page returns to a port on the machine that the attach carries to your laptop. The sign-in is kept with your Claude Code login, so agents on your machines on the same host can use it.

A provider you [connect](/docs/connectors) once for your account (Coolify, Grafana, AWS, GitHub, Cloudflare, Azure, Google Cloud) is an MCP server in every agent of every project that may use it, and works while the machine has a grant. A server copied from your laptop with a connector's address runs through the connector.

Servers that need your laptop stay there, and `run` names them once: Apple apps, a program or files on your laptop, a server on `localhost` or your own network. While your laptop is open, [`repose mcp forward NAME`](/docs/cli#repose-mcp-forward-name) lends the agents on the machine one of them, running on your laptop until `Ctrl-C`. To forward a server whenever you're attached, add it to `[mcp] forward` in [config.toml](/docs/cli#config-toml).

Add a server on the machine with the agent's own command and it reaches only that agent. An entry repose wrote comes back at the next agent start if you delete it, so turn it off with whatever switch that agent has for disabling a server. If `~/.codex/config.toml` is a symlink, as home-manager makes it, repose writes no servers there, so Codex gets none of the machine's, the browser tools included; `~/.repose/mcp/agents/codex.json` on the machine lists what it would have written.

Gemini CLI on the machine doesn't ask whether you trust a folder. Turning `security.folderTrust` on in `~/.gemini/settings.json` turns off MCP servers in every folder you haven't trusted.

## What agents are told about the machine

repose gives every agent on the machine a short guide to it: that the machine is its own Ubuntu machine and can't reach your laptop, how to install a missing tool with `apt-get` or `mise` and what a base update keeps, where your secrets are and never to print them, and how to reach you. It also points the agent at [/llms.txt](https://repose.run/llms.txt), these docs as plain markdown, so a `repose` command it suggests to you is checked against them. Your own `CLAUDE.md`, `AGENTS.md` and `GEMINI.md` are never changed, and what they say comes on top of the guide, which changes only with a platform update. On the Ubuntu base every agent reads a project's `AGENTS.md`, except Claude Code where the project also has a `CLAUDE.md`; a project with only a `CLAUDE.md` is read by all but Gemini CLI and Antigravity CLI. To read the guide, on the machine:

```
cat /etc/claude-code/CLAUDE.md
```

On the Ubuntu base, Antigravity CLI (`agy`) gets the guide, the browser tools and its turn reports from the machine's plugin named `repose`, which `agy plugin list` shows.
