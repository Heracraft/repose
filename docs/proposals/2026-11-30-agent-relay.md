# Proposal: the agent relay, one agent talking to another on the same machine

**Status:** proposal, then decision I-1786 (agent integration batch, phase 4;
ENG-295). Builder ai-relay, 2026-11-30. Starting point: ENG-293's report
(`docs/research/2026-11-29-cross-agent-messaging.md` on `kanali/agent-messaging`,
§6). Code references are to `agent-int` at `c8959ee1`, plus ENG-256's inbox
client on branch `ai-say` (`8eae5b34`..`9219fbaa`), which this design reuses.
Evidence marks as in the report: **[measured]** run here today, **[read]** read
in a binary, source or doc, **[to measure]** a fact the build checks first.

## Headline

- **What the user gets.** An agent on a repose machine can list the other
  agents on that machine, send one of them a message, and wait for its answer
  or the end of its turn. The owner's case: Neon in Antigravity as the
  orchestrator, Claude Code, opencode and agy as workers, the channel kept open.
- **Where it lives.** In guestd, as a relay behind the hook socket
  (`/run/repose/hooks.sock`). Agents reach it through one new platform MCP
  server, `agents` (`repose-mcp relay`), listed in `/etc/repose/mcp.json`, so
  every agent gets it through the wiring it already has (I-246, I-553, I-555,
  I-1760). Three tools: `agents_list`, `agent_send`, `agent_wait`.
- **Addressing.** By the registry's `agent_id` (I-1676, I-1768, I-1772): the
  same opaque id `repose ps --json` prints, for a tmux window's agent and a
  windowless one alike.
- **One door per CLI, the native one first.** Claude Code: its inbox socket,
  through ENG-256's `internal/claudeinbox` and `guestd claude-inbox`, not a second
  client. opencode: its server's HTTP API. agy: its plugin's `PreInvocation` hook
  while a turn runs, and typing into its tmux window when it is idle, the one
  place with no native door (report §6.2). Codex, Gemini CLI and pi have no
  outside door: typing into their window, as `repose say` does.
- **Same machine, same user, nothing new to trust.** Every agent runs as `dev`.
  Any `dev` process can already type into tmux and read Claude's key files, so
  the relay adds no permission; it adds a sender that guestd names from the
  caller's process, not from what the caller claims.
- **No CLI or dashboard surface.** The user does not send these messages; their
  agents do. What the user sees: the docs, the machine guide, and a relay
  delivery in the agent's Messages thread (an `agent_prompted` event naming the
  sending agent), as a `say` shows today.

## 1. What exists today

| Piece | Where | What the relay takes from it |
|---|---|---|
| Agent registry: windowless agents by `pid:starttime`, `agent_id` on the wire | `internal/guestd/sample/registry.go` (I-1676) | the address book |
| A tmux window's agent process and `agent_id` | `windowState.agentID`, `AgentProc.agent_id` (`registry.go` `windowProc`; `tmux:<window>` before its process is found) | the same ids for windows |
| Remote Control sessions as their own records | I-1772 | each is addressable |
| Claude's inbox path per record (`Inbox`, from `CLAUDE_CODE_MESSAGING_SOCKET`) | `agentRecord.Inbox` | Claude's door |
| Posting one message into a Claude session as `dev` | `internal/claudeinbox`, `guestd claude-inbox` (I-1766, branch ai-say) | reused as is; only `From` differs |
| The delivery marker presence reads | `(*Watcher).TakeDelivered` (I-1766, ruled 2026-11-29 20:46Z) | every relay delivery to a record sets it |
| Typing into a window, guarded against dialogs | `agentprompt.Guard`, say's submit script (I-1144, I-1764) | the tmux fallback |
| Turn ends with a summary (`completed`, `needs_input`, `error` hooks) | `hooks.go`, every agent's hook | what `agent_wait` returns |
| Caller to agent: SO_PEERCRED, then the pane or the registry walk | `hooks.go` `windowOfCaller`, `agentOrAncestor`; the ask path (I-1768) | the sender's id |
| Platform MCP servers in every agent's config | `/etc/repose/mcp.json`; `repose-mcp sync`; Gemini system defaults; agy plugin `mcp_config.json`; pi extension | the tools reach all six agents |

## 2. The doors, per CLI

### 2.1 Claude Code (2.1.330, 2.1.332)

- **Send.** `claudeinbox.Send` into the record's `Inbox`, run as `dev` by
  `guestd claude-inbox` with the request on stdin (I-1766). The relay passes
  `From: "uds:/run/user/<dev uid>/cc-socks/<16 hex>.sock"`, the 16 hex digits of
  the sender's `agent_id`, instead of say's `uds:/run/repose/say.sock`.
  `priority: "next"`: an idle session starts a turn; a busy one reads it at its
  next tool round **[read, report §2.2]**. A tmux window's Claude is reached the
  same way when its hooks gave an inbox: the inbox types nothing, so no dialog can
  take the Enter (ENG-232). The relay keeps the inbox of windowed Claudes too
  (the hook socket already reads `CLAUDE_CODE_MESSAGING_SOCKET` for every hook;
  only records keep it today).
- **The gate.** Machines set `crossSessionInbound: "accept"` (I-1766, owner
  decision 1), so a relay message is delivered, not held. A user's own `hold` or
  `refuse`, carried from the laptop, wins; then the message waits for their
  approval in that session or is refused, and Claude Code tells the sender
  nothing (I-1766 measured). The relay states no permission class it does not
  have.
- **Replies.** The session's model may answer with its own `SendMessage` to the
  `from` address. Claude Code 2.1.332 sends a reply only to a socket in its own
  socket's directory, or, with the `reply_across_default_dirs` peer feature, to
  `<1-16 hex>.sock` (or `<pid>.sock`) in a default directory
  (`/run/user/<uid>/cc-socks`, `/tmp/cc-socks[-<uid>]`) whose uid is the peer's
  **[read: `u8l`, `kv` and `N2` in the 2.1.332 binary]**. So guestd binds the
  sender's reply socket at `/run/user/<dev uid>/cc-socks/<16 hex>.sock` (dev
  0600), accepts a connection only from dev's uid (SO_PEERCRED), reads at most
  64 KB, and puts the reply in the sender's mailbox (§4). The report tested this
  path from Python on 2.1.330 **[read: report §2.4]**; the build tests it on
  2.1.332 **[to measure]**.
- **Protocol check.** The relay reads `peerProtocol` and `peerFeatures` from the
  session's `~/.claude/sessions/<pid>.json`. `peerProtocol` other than 1: no send,
  code `unsupported_version`, "claude X.Y.Z speaks a message protocol repose does
  not know yet". No `reply_across_default_dirs`: the send goes, `agents_list`
  marks the agent `replies: false`, and the waiter still gets the turn's end.

### 2.2 opencode (2.3.2 pinned; 2.4.2 upstream)

- **Send.** `POST /api/session/{id}/prompt` on the server that holds the session,
  `delivery: "steer"` when the session is busy (read at its next step) and a plain
  prompt when it is idle **[read: report §4]**. HTTP basic auth, user `opencode`,
  the server's password: measured on 2.3.2 here, `opencode serve` with
  `OPENCODE_SERVER_PASSWORD` answered `/api/session` 200 to `-u opencode:PW` and
  401 without **[measured]**. The prompt body's exact shape is **[to measure]**:
  `{"parts":[{"type":"text","text":...}]}` answered `Missing key at ["text"]`
  **[measured]**.
- **Which server.** A repose machine has two kinds (I-1562): the background
  service on `127.0.0.1:49374` (an opencode typed in a shell, a window started
  with no prompt, the restore's `--continue`), and a `--standalone` server per
  TUI started with a prompt (`repose run -p`, triggers), on a port of its own.
  The relay learns which server and session from opencode's hooks: the repose
  plugin (`opencode-plugin.js`) adds `session_id` (the event's `sessionID`) to
  every hook it sends, which it does not today. The server's address and
  password: the service's from `~/.local/state/opencode/service.json`
  **[to measure]**; a standalone server's from its process (its listening socket
  in `/proc/<pid>/net/tcp`, the password its TUI gave it) **[to measure]**.
- **Fallback, if a standalone server's password cannot be had without reading a
  process environment.** The plugin is in every server's own process, and its V2
  context has `session.prompt`, `session.synthetic`, `session.wait`,
  `event.subscribe` and `rpc.register` **[measured: the keys of `setup(ctx)` on
  2.3.2]**. The plugin then listens on `/run/user/<uid>/repose-oc/<pid>.sock`
  (dev 0600) and calls `ctx.session.prompt` itself. That is a second shape; if the
  build takes it, it is recorded as I-1788.
- **Done.** The plugin's existing `completed` / `error` / `needs_input` hooks,
  now with the session id. The SSE stream (`/api/event`) is not needed for v1:
  the hooks already carry turn ends to guestd, and the stream keeps nothing across
  a reconnect **[read: report §4]**.
- **2.4.2.** ENG-194 moves the pin. The build is against 2.3.2; 2.4.2 must
  re-check the prompt body, `delivery`, basic auth, `service.json` and the plugin
  context keys, each a test against the captured shape.
- **One service, many sessions.** The service is one process for every
  opencode session of the user, and its MCP servers are its children, so a
  message sent from an opencode session on the service has no session to name:
  its sender is the service record, and a reply goes to the session that last
  sent through the relay from that service **[to measure: whether opencode passes
  the calling session to an MCP server in any form]**.

### 2.3 Antigravity CLI (`agy` 1.5.20, I-1760, I-1762)

- **While a turn runs.** The plugin's `PreInvocation` hook (`repose-hook --agent
  agy`) asks guestd for messages waiting for its process and prints them as
  `injectSteps` with a `userMessage`; agy puts them in front of the model at its
  next call **[read: agy hooks docs, report §3.2]**. Today `repose-hook` prints
  nothing there (I-1762). The output shape is **[to measure]** against the real
  1.5.20.
- **At its prompt.** No outside door: an idle agy TUI starts no model call, so
  no hook runs (report §6.2). The relay types the message into its tmux window
  with say's submit script, behind `agentprompt.Guard` (I-1764).
- **`agy acp`, not in v1.** ACP is a door only into an agy that the relay starts
  itself, as a child with no terminal the user can attach to. That is a new kind
  of agent (a worker repose owns), not a door to the user's agents; it is owner
  question 3.

### 2.4 Codex, Gemini CLI, pi

No door into a running TUI from outside (report §5: Codex's app-server owns its
sessions; Gemini and pi have none). The relay types into their window, behind
the guard, when their hook state is `idle` or `needs_input`, and otherwise waits
for the turn's end, as say does. A windowless one is listed with `door: "none"`
and refuses a send.

## 3. The tools

Served by `repose-mcp relay` over stdio (the MCP server process is a child of
the agent that calls it), which forwards each call to guestd on the hook socket.

| Tool | Arguments | Answer |
|---|---|---|
| `agents_list` | none | each agent on the machine: `id` (`agent_id`), `agent` (`claude`, `opencode`, `agy`, `codex`, `gemini`, `pi`), `name` (the window, or Claude's session name), `terminal` (`tmux`, `none`), `state` (`working`, `idle`, `needs_input`, `running`, `unknown`), `door` (`inbox`, `http`, `hook`, `typed`, `none`), `replies` (bool), `self` (the caller) |
| `agent_send` | `to` (an id, or a name `agents_list` gave once), `text` (4 KB, as say), `msg_id` (optional) | `state`: `delivered` (the door took it), `waiting` (typed agent mid-turn; goes in at its turn's end); or a refusal sentence (§5) |
| `agent_wait` | `from` (optional id), `timeout_s` (default 120, at most 600) | the first event for the caller: a `message` (`from`, `text`), a `turn_ended` (`from`, `summary`), `needs_input` (`from`, `summary`), `question` (`from`, the `repose-ask` text), `not_delivered` (`from`, sentence); or `timeout` |

Each tool's description is two lines. Measured cost of the three schemas is a
build item (owner question 1 depends on it).

## 4. How a reply comes back

Three ways, all into the sender's **mailbox**: in guestd's memory, keyed by the
sender's `agent_id`, at most 64 events, each kept 30 minutes.

1. **The worker sends back.** Every agent has the same tools, so a worker
   answers with `agent_send(to: <sender>)`. Every relay message starts with one
   line naming the sender and its id, so the model knows whom to answer:
   `[message from codex (window w2, id a1b2...); answer with agent_send]`. For a
   Claude target that line is not added: Claude Code wraps the message and names
   the `from` socket itself.
2. **Claude's own `SendMessage`** to the `from` socket (§2.1).
3. **The turn's end.** After a delivery, the sender is subscribed to the target
   until the target's next `completed`, `needs_input` or `error` hook, or an
   open `repose-ask` from it. That event goes into the sender's mailbox with the
   hook's summary (the agent's last reply, up to 1000 bytes, as the hooks already
   carry). This is the "done or needs input" event every design that works has
   (report §5).

`agent_wait` returns the first event in the caller's mailbox, filtered by `from`
when given. An orchestrator keeps the channel open by ending its turn inside
`agent_wait` (report §6.2 option 1): a long tool call, not tokens.

## 5. Rules

### Who may send to whom

- **Same machine only.** The relay is in guestd. Two machines, even of one
  account, do not reach each other in v1 (owner question 4).
- **Any `dev` process may send.** The hook socket is `0660 root:dev`. The trust
  boundary is the `dev` user, as it already is for tmux and Claude's key files.
- **The sender is named by guestd.** SO_PEERCRED gives the caller's pid; guestd
  walks up as the ask path does (I-1768): the pane's agent through `TMUX_PANE`,
  else the nearest registry record, else `agentOrAncestor`. A caller under no
  agent is `shell`, with its own process as its mailbox key, and gets no
  `turn_ended` (it has no turns).
- **Any listed agent may be a target,** trigger runs included (`t-` windows,
  I-1356), except the caller itself (a message to oneself is refused, so no agent
  loops on itself).

### Presence (ENG-257, I-1272)

A relay delivery is not the user at the machine.

- Into a registry record (no terminal, or a Remote Control session): the relay
  sets the record's delivery mark, so `TakeDelivered(proc, at)` answers true once
  for the prompt hook it starts (I-1766's marker, one definition, ruled
  2026-11-29 20:46Z). An opencode or agy record is marked the same way.
- Into a tmux window, typed or through the inbox: presence is tmux's
  `client_activity` (I-1272), which `send-keys` and a socket do not move; a
  window's prompt hook is not presence. Nothing to mark.
- agy's `injectSteps` lands inside a running turn: no prompt hook
  (`invocationNum` above 0, I-1762).

### What is logged

One line per send and per wait end: `event` (`relay_send`, `relay_wait`),
`from_id`, `to_id`, `agent`, `door`, `outcome` (`delivered`, `waiting`, a refusal
code), `bytes`, `duration_ms`. Never the text, the summary, a reply, a session
name, a folder or a token (CLAUDE.md "Never log what a tenant typed";
`docs/ops/OBSERVABILITY.md`). The mailbox is memory only; nothing goes to disk.

### The target is mid-turn, at a dialog, or gone

| Target | Claude (inbox) | opencode (http) | agy | Codex, Gemini, pi (typed) |
|---|---|---|---|---|
| idle | new turn at once | prompt | typed, guarded | typed, guarded |
| mid-turn | read at its next tool round (`priority: next`) | `delivery: steer` | `injectSteps` at its next model call | `waiting`: typed at the turn's end |
| at a dialog | nothing is typed, so no dialog is answered; Claude reads it after the user answers | the dialog is opencode's own (`permission.asked`); the prompt queues | idle: refused `at_dialog` (the guard) | refused `at_dialog`; a waiting message that meets one is dropped and the sender gets `not_delivered` with the guard's sentence (I-1764) |
| gone | `not_found` "claude is no longer running" | `not_found` | `not_found` | `not_found`; a waiting message whose window closes: `not_delivered` |

Refusal sentences are plain and short, in the user's words, as say's are: "w2
is asking whether you trust the folder it started in, so the message was not
typed. Answer it in its terminal, then send again."

### Limits

- Text 4 KB (say's `SayTextCap`).
- Per target, 8 messages waiting at once; a ninth is refused `busy` "w2 has 8
  messages waiting; wait for it". Typed messages queue in order, apart from say's
  one-per-window slot, which a user's `say` keeps.
- Per sender, 30 sends a minute; per pair, an identical text within 10 minutes is
  answered from the first send, not sent again (Claude Code drops repeats too).
- `msg_id` makes a resend one message (say's `saidAlready` rule): the second
  call gets the first one's answer.
- `agent_wait` at most 600 s a call; at most 4 waiters per sender.
- A guestd restart empties every mailbox and waiting relay message; a waiter
  gets `relay_restarted` and calls again. Undelivered messages are not kept on
  disk: they are tenant text.

## 6. The contract

- **Hook socket** (`guest-conventions.md`, `vsock-guestd.md`'s hook socket
  section): `GET /relay/agents`, `POST /relay/send`, `POST /relay/wait`, JSON,
  HTTP over the unix socket. New routes; an older guestd answers 404, which
  `repose-mcp relay` reports as "this machine's base is older than the agent
  relay; it comes with the next base update".
- **Nothing new on vsock or gRPC.** A delivery emits the existing
  `agent_prompted` AgentEvent with the target's `agent_id` and, as summary, the
  sender's name (`codex (w2)`), never the text, so the dashboard's Messages
  thread shows it as it shows a say. Whether the api's say ingest needs a change
  for a prompt it has no `says` row for is **[to measure]** at build; if it does,
  the api change and `api.md` ship with it.
- **`/etc/repose/mcp.json`** gains `agents: {type: stdio, command: repose-mcp,
  args: [relay]}`; `relay` joins the names `repose-mcp` reserves (`sync`, `run`,
  `status`, `hold`, `help`).
- **opencode plugin:** hooks gain `session_id`; the plugin's sha256 joins the
  list of earlier copies it replaces (I-481).
- **repose-hook for agy:** prints `injectSteps` on `PreInvocation` when guestd
  has a message for its process.
- **Ubuntu base only.** The NixOS base is left as it is (brief); its machines
  get no `agents` server and `agents_list` is never offered there.

## 7. The user's docs

- `apps/web/src/content/docs/agents.md`: a section "Agents that talk to each
  other": what the tools do, that it stays on the machine, the doors per agent,
  what an idle agy, Codex, Gemini or pi does with a message (typed at its
  prompt), and how to turn the server off for an agent (its own MCP config).
- The machine guide (`images/guest/agent-guide.md`, I-1758): four lines naming
  the three tools and when to use them. It costs every agent those tokens, on
  every request.
- `docs/features/agents.md`, the interface docs above.

## 8. Work items

| # | Item | Days |
|---|---|---|
| 1 | guestd relay: address book from windows and records, mailbox, subscriptions, limits, the three hook-socket routes; unit tests per row of §5's table | 1.5 |
| 2 | Claude door: windowed Claudes' inbox kept, reply socket in `cc-socks`, `peerProtocol` check; live test on 2.1.332 in `tmux -L` | 1 |
| 3 | opencode door: plugin sends `session_id`, server discovery, prompt and steer; measured on 2.3.2; I-1788 if the plugin fallback is taken | 1.5 |
| 4 | agy door: `injectSteps` from `repose-hook`; typed at idle; measured on 1.5.20 in the built root | 1 |
| 5 | `repose-mcp relay` (MCP over stdio), `mcp.json`, the reserved name; the tools reach each agent in the built root | 1 |
| 6 | Docs (public, guide, features, interfaces), DECISIONS evidence | 0.5 |
| | **Total** | **6.5** |

## 9. Counter-evidence and what would make us remove it

- **Claude's socket protocol is not public.** `peerProtocol` 1 today. A change
  breaks Claude sends until repose follows it; the check in §2.1 makes that a
  sentence, not silence.
- **Typing is the fragile door.** It is what Gas Town and NTM do and what the
  report calls fragile. The guard (I-1764) removes the worst failure (an Enter
  answering a dialog); a dialog drawn between the read and the Enter is still
  possible, as for say.
- **Agents answering each other forever.** Rate and repeat limits bound it;
  the relay does not carry Claude's `hop-chain`. A loop is visible in the logs
  as a burst of `relay_send` between one pair.
- **Tokens.** Three tool schemas in every agent's every request, and the guide's
  lines, for users who never orchestrate. Remove or make opt-in if the measured
  cost is a visible share of a small machine's requests, or if, a month after
  launch, `relay_send` lines show almost no machine using it.
- **Someone else ships it.** Claude Code's agent teams, agy's `/swarm` and
  opencode's own sessions solve this within one brand. The relay's case is
  across brands on one machine, the owner's Neon-and-workers plan.

## 10. Questions for the owner

1. **On by default, or one of ENG-246's opt-in opinions?** Recommendation: on
   by default on the Ubuntu base, as the browser tools are, with the measured
   token cost in the docs; opt-in only if that cost turns out visible.
2. **Typing into an idle agy, Codex, Gemini or pi window.** Recommendation:
   yes, behind the guard, because without it those agents can be sent to only
   mid-turn (agy) or never (the others).
3. **Workers repose starts headless (`agy acp`, opencode sessions with no
   TUI).** Not in v1. They would be agents with no terminal to attach to and
   their own lifecycle. Say if you want them; it is its own card.
4. **Across machines of one account.** Not in v1: the relay is one machine's.
   A message between machines would go through the api and needs its own design.
