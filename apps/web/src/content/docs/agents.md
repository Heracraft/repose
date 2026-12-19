---
title: Agents
description: Six coding agents on every machine, running with full permissions. Log in once, bring your setup, and let them ask you.
section: Using repose
order: 15
---

Every machine has six coding agents, unmodified, running with full permissions where they can. That is safe here: each project is its own isolated machine, and a [snapshot](/docs/lifecycle#snapshots) undoes what an agent does to it.

| Agent           | `--agent`  | Login                                       |
| --------------- | ---------- | ------------------------------------------- |
| Claude Code     | `claude`   | Log in once on any machine                  |
| Codex CLI       | `codex`    | Copied from your laptop                     |
| opencode        | `opencode` | Copied from your laptop                     |
| Gemini CLI      | `gemini`   | `GEMINI_API_KEY` secret, or on the machine  |
| Antigravity CLI | `agy`      | On the machine                              |
| pi              | `pi`       | A provider's API key as a secret            |

Every agent updates with the machine, not with its own upgrade command.

## Start one

::: tabs
=== CLI
```
$ repose run -p "fix the flaky login test"
$ repose run --agent codex -p "port the build scripts to bun"
```
=== Dashboard
**Projects** → your project → **Agents** → **Start agent** → pick the agent → **Start agent**

- Then write the prompt in **Messages**.
- On a herdr machine, start agents from the CLI.
:::

Claude Code's first start waits for you to [log in](#log-in). To change the default agent for new projects, set `default_agent` in `~/.config/repose/config.toml`.

## Permissions

Claude Code, Codex CLI and Antigravity CLI run without asking. To make one ask, change its own permission setting; for Claude Code, `permissions.defaultMode` on your laptop reaches every machine.

opencode, Gemini CLI and pi still ask. Answer in the agent's terminal.

## Let it ask you

Any agent can message you, tell you it's done, or ask you a question, on your phone or by email. Answer from there. [Agents can message you and ask questions](/docs/notifications#agents-can-message-you-and-ask-questions) has the setup.

## Log in

Logins survive stops. All but Claude Code's are in snapshots.

- **Claude Code.** Never copied from your laptop. Type `claude` on any machine and log in once. Your other machines on the same host are then logged in too. repose never opens the file Claude Code writes.
- **Codex and opencode.** Your laptop's login is [copied at each `run`](/docs/secrets#logins-copied-from-your-laptop). With no Codex login on the machine, `repose run -d --agent codex -p` stops at Codex's sign-in and says so.
- **Gemini CLI.** Store `GEMINI_API_KEY` as a secret, or run `gemini` on the machine and log in.
- **Antigravity CLI.** Run `agy` on the machine and sign in.
- **pi.** Store your model provider's key as a secret, such as `ANTHROPIC_API_KEY`.

Instead of logging in to Claude Code, you can store a token from your laptop as a secret. Remote Control, connectors and Claude in Chrome then don't work.

```
claude setup-token
repose secrets set CLAUDE_CODE_OAUTH_TOKEN
```

## Your agent setup comes along

`run` and `attach` copy your Claude Code setup from your laptop's `~/.claude/`: `CLAUDE.md`, settings, skills, subagents, commands, output styles, keybindings, hooks and plugins. They also copy `~/.agents/skills`, where Codex, opencode, Gemini CLI and pi find your skills. Every agent gets your [MCP servers](#mcp-servers).

- Your `settings.json` is merged into the machine's. Your keys win.
- A symlinked skill or skills folder arrives as the files it points to, so skills you installed with `npx skills add` come along. `run` names a link it leaves behind: a broken one, or one to your home folder, a hidden folder in it, or a folder above the link.
- Never copied: your Claude Code login, conversation history, and anything that looks like a key or credential.

## Continue a conversation on the machine

Bring one Claude Code conversation from your laptop and pick it up on the machine:

```
$ repose sessions
$ repose run --session=907f3a2c
```

- Only that conversation travels. Its file paths point at the machine's checkout.
- A transcript over 64 MB doesn't travel.

## MCP servers

`run` and `attach` copy the MCP servers from your laptop's Claude Code config to every agent. Add, toggle or remove machine-wide MCP servers from **Workspace → Machine → Access → MCP servers** or with `repose-mcp add`, `repose-mcp enable`, `repose-mcp disable` and `repose-mcp remove`; repose syncs them to all six agents using each agent's secret-reference syntax.

- Tokens stay in Repose secrets (`${SECRET_NAME}`), never in agent configs. Set laptop tokens on the machine with `repose secrets import --mcp`, or add a named secret with `repose secrets set NAME`.
- A server that needs your laptop (a local app, files, your network) stays there. `repose mcp forward NAME` lends it to the machine while the command runs.
- A server that signs in with OAuth: run `/mcp` in Claude Code on the machine while you're attached.
- A running agent sees a new server or secret after a restart.

## Web search

Claude Code, Codex CLI, Gemini CLI and Antigravity CLI search the web out of the box. pi has no search tool.

opencode searches with a provider's key. Store one as a secret: `EXA_API_KEY`, `FIRECRAWL_API_KEY`, `PARALLEL_API_KEY`, `TAVILY_API_KEY` or `TINYFISH_API_KEY`.

```
repose secrets set TAVILY_API_KEY
```

## Send it a message

::: tabs
=== Dashboard
**Projects** → your project → **Messages** → type, then Enter

- With several agents, pick one in **To**.
=== CLI
```
$ repose say "run the tests before you commit"
```
:::

- The agent reads it as your next prompt. During a turn, it waits for the turn to end.
- A message isn't typed into a dialog, such as a permission prompt. Answer the dialog in the agent's terminal, then send again.
- The text of a message is never stored in an event, a log or a notification.

## Agents that talk to each other

Agents on one machine can hand each other work across Workspace threads and tmux windows, whatever their brand. Ask one: "give the tests to codex in w2, the docs to opencode in w3, and tell me when both are done."

Send to one peer by name, branch or id, or broadcast to `@all` (up to 8 peers) with loop protection. Messages stay on the machine, wait in order while a target works or sits in tmux scrollback, wake idle Workspace threads, and never displace `repose say`.

Agents can also start new top-level Workspace threads with `agent_spawn`, picking a brand, an existing worktree or a fresh git worktree (`new_worktree: true`), and an optional prompt. Spawned threads respect the caller's access mode and stay quiet unless `notify: true` is set.

Peer turns, `agent_send` calls, `agent_spawn` calls, `@all` broadcasts and `agent_wait` replies render inline in [Workspace](/docs/workspace#peer-agents-and-subagents) threads as collapsed disclosures, with clickable peer names that jump to their thread.

To turn it off:

::: tabs
=== Dashboard
**Projects** → your project → **Config** → untick **Let the agents on this machine message each other**
=== CLI
```
$ repose relay off
```
:::

## Drive it from the Claude app

With Claude Code's [Remote Control](https://code.claude.com/docs/en/remote-control), you read, prompt and answer a session on the machine from the Claude app on your phone or desktop, or at claude.ai/code.

::: tabs
=== Dashboard
**Projects** → your project → **Agents** → **Start agent** → Claude Code → tick **Remote Control for the Claude app** → **Start agent**
=== CLI
```toml
remote_control = true
```
:::

- It needs a claude.ai subscription. On a Team or Enterprise plan, an Owner turns Remote Control on first.
- Each session you start from the app gets its own git worktree.
- A session from the app runs with full permissions, so your claude.ai login can run commands on the machine. Turn on **Require trusted devices** in your Claude settings to limit it to your devices.
- A paused machine is offline in the app.

## Agent states

`repose ps` and the dashboard show each agent as `working`, `needs input`, `idle` or `running`.
