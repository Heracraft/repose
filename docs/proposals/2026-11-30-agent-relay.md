# Proposal: the agent relay, one agent talking to another on the same machine

**Status:** proposal and decision I-1786 (agent integration batch, phase 4;
ENG-295). Builder ai-relay, 2026-11-30; revised the same day after critic
cr-relay (4 P1, 5 P2, 12 P3) and the mini-conductor's rulings. Starting point:
ENG-293's report (`docs/research/2026-11-29-cross-agent-messaging.md` on
`kanali/agent-messaging`, §6). Code references are to `agent-int` at
`c8959ee1`, plus ENG-256 on branch `ai-say` (`8eae5b34`..`9219fbaa`), which
this design reuses. Marks: **[measured]** run here today, **[read]** read in a
binary, source or doc, **[to measure]** checked first in the build.

## Headline

- **What the user gets.** An agent on a repose machine can list the other
  agents on that machine, send one a message, and hear back: the answer, or
  the end of the other agent's turn. The owner's case is Neon in Antigravity
  as the orchestrator, with Claude Code, opencode and agy as workers.
- **One delivery path: say's.** A relay message is a `repose say` whose sender
  is an agent: `Watcher.Say` with `Sender` set and `FromOwner` false, so it
  gets say's one prefix (`[from SENDER] text`), its inbox door for Claude
  (I-1766), its dialog guard (I-1764), its wait for the turn's end, and its
  idempotence by id (I-1144). No second queue, no second prefix, no second
  Claude client.
- **What is new.** A mailbox per sender in guestd, a waker that pushes the
  mailbox into an idle sender through the same say path, a hop budget, a
  machine switch, and one platform MCP server, `repose-agents`, with three
  tools: `agents_list`, `agent_send`, `agent_wait`.
- **Addressing** by the registry's `agent_id` (I-1676, I-1768, I-1772).
- **The sender is a session, named from the kernel's view of the caller.**
  guestd reads the caller's pid from the socket and walks its process tree to
  the agent process that started it. A process that serves several sessions
  (Codex's shared app-server daemon, opencode's background service) cannot be
  named, and guestd refuses its send rather than guess.
- **On by default, with one switch per machine** on the CLI and the dashboard,
  and a count of messages the user can see. Whether the relay is also one of
  ENG-246's opt-in opinions is that proposal's question 6, not this one.

## 1. What exists

| Piece | Where | Used for |
|---|---|---|
| Agent registry, `agent_id` | `internal/guestd/sample/registry.go` (I-1676); a window's id in `windowProc` | the address book |
| Remote Control sessions as records | I-1772 | each is addressable |
| `Watcher.Say`: window or inbox target, `[from X]` prefix, guard, wait for the turn's end, `saidAlready` | `internal/guestd/sample/say.go`, `inbox.go` (I-1144, I-1764, I-1766) | every delivery |
| The inbox client, run as `dev` | `internal/claudeinbox`, `guestd claude-inbox` (I-1766) | Claude's door, through Say |
| The delivery mark presence reads | `(*Watcher).TakeDelivered` (I-1766; ruled 2026-11-29 20:46Z) | relay deliveries are not presence |
| Turn ends with a summary | `completed`, `needs_input`, `error` hooks; `repose-ask` | what a sender hears back |
| SO_PEERCRED on the hook socket, process walks | `hooks.go` (`GetsockoptUcred`, `agentOrAncestor`), the ask path (I-1768) | the sender |
| Platform MCP servers in every agent's config | `/etc/repose/mcp.json` and the agents' system layers (I-246, I-553, I-555, I-1760) | the tools reach all six agents |

## 2. Delivery: say's path, per agent

`agent_send(to, text)` calls `Watcher.Say{ID: msg_id, Window: to, Text: text,
Sender: <the sender's name>, FromOwner: false}`. What Say does with it, per
agent, is what say does today:

| Target | Door | Idle | Mid-turn | At a dialog | Gone |
|---|---|---|---|---|---|
| Claude Code, no terminal or with an inbox | inbox socket (I-1766) | new turn at once | read at its next tool round (`priority: next`) | nothing is typed, so no dialog is answered | `not_found` |
| Claude Code in a window, no inbox yet | typed | typed, guarded | `waiting`, typed at the turn's end | refused `at_dialog` | `not_found` |
| opencode, Codex, Gemini CLI, pi, agy in a window | typed | typed, guarded | `waiting` | refused `at_dialog` | `not_found` |
| any agent with no terminal and no inbox | none | refused | refused | | |
| herdr pane | none (say does not write to herdr) | refused | | | |

- **opencode's HTTP door is not in v1** (ruling on P2-2). Its server answers
  401 without its password (`opencode serve` with `OPENCODE_SERVER_PASSWORD`:
  200 with `-u opencode:PW`, 401 without **[measured, 2.3.2]**), and with no
  password set it makes a random one that guestd must not read (cr-relay). The
  tmux door reaches every opencode window. The plugin door (the plugin runs in
  each opencode server's own process, and its 2.3.2 context has
  `session.prompt`, `session.synthetic`, `session.wait` **[measured]**) is the
  later shape for a windowless opencode, recorded as I-1788 when built.
- **agy's `injectSteps` mid-turn door is not in v1.** A message for a busy agy
  waits for its turn's end, as for every typed agent. One path first; the hook
  door is a later card.
- **Claude Code's own `SendMessage` reply** to the message's `from` address is
  not wired in v1 either: say's `from` is `uds:/run/repose/say.sock`, which
  nothing serves. Claude Code 2.1.330 and 2.1.332 send a reply only to a socket
  in the sender's own directory or, with the `reply_across_default_dirs` peer
  feature, to `<1-16 hex>.sock` in `/run/user/<uid>/cc-socks` of the peer's uid
  **[read in both binaries: the same rule in 2.1.330's `pIl`/`vv` as in 2.1.332's `u8l`/`kv`; re-measured by cr-relay]**, so a reply socket is
  possible later. In v1 a Claude answers like every other agent: with
  `agent_send`, which the prefix tells it to use.
- **The prefix.** Say's `[from SENDER] ` with SENDER `codex w2 a1b2c3d4…, answer
  with agent_send`. guestd writes it; an agent cannot choose it (§4). It is the
  only text repose adds.
- **One message waits per window** (say's rule). A relay message for a busy
  window replaces a waiting relay message from the same sender, and is refused
  `busy` "w2 already has a message waiting from claude w1" when one from someone
  else waits, so a user's say is never replaced by an agent's and two agents do
  not overwrite each other. Say itself still replaces any waiting message, as
  today.
- **The refusal sentences are for the sender agent.** Say's at-dialog sentence
  tells a person to answer the dialog. To an agent the relay says what
  happened, not what to do in another terminal: "w2 is showing a dialog, so the
  message was not typed; its user has to answer it."

## 3. The tools

Served by `repose-mcp relay` over stdio (its process is the calling agent's
child), forwarding each call to guestd on the hook socket. The tool shape
follows herdr's `agent wait --until done` and mcp_agent_mail's
send-then-fetch (ENG-293 report §5).

| Tool | Arguments | Answer |
|---|---|---|
| `agents_list` | none | each agent: `id`, `agent`, `name` (window or Claude session name; a repeat gets `-2`), `terminal` (`tmux`, `none`), `state`, `reach` (`inbox`, `typed`, `none`), `self` |
| `agent_send` | `to` (id or listed name), `text` (4 KB), `msg_id` (optional) | `msg_id` and `state` (`delivered`, `waiting`), or a refusal sentence |
| `agent_wait` | `from` (optional id), `timeout_s` | the first event for the caller: `message` (`from`, `msg_id`, `text`), `turn_ended` / `needs_input` / `question` (`from`, `reply_to` = the msg_id that started that turn, `summary`), `not_delivered` (`from`, `reply_to`, sentence); or `timeout` |

**The wait limit is per client, below its own tool timeout** (P1-3). The MCP
`initialize` names the client. Codex's tool timeout is 60 s by default
(`tool_timeout_sec`) **[read: Codex docs; cr-relay]**, Gemini CLI's 600 s
(`MCP_DEFAULT_TIMEOUT_MSEC` in 0.70.0) **[read: cr-relay]**. The cap is 50 s
for Codex and any client not measured, 540 s for Gemini CLI, and for Claude
Code, opencode, pi and agy what the build measures, 50 s until then
**[to measure]**. A `timeout_s` above the cap is cut to it; a timed-out wait
returns `timeout` with nothing lost.

## 4. The sender: what guestd verifies, and what it cannot

- **Verified by the kernel.** The hook socket's peer credentials (SO_PEERCRED)
  give the pid and uid of `repose-mcp relay`. Its ancestors in `/proc` cannot
  be forged by a process of the same uid: a process cannot reparent itself.
  guestd walks up to the nearest agent process (the binary walk, I-690) and
  takes that process's window (the window whose agent process it is, I-1772)
  or registry record. `TMUX_PANE` is not used: any process can set it (P2-1).
- **Each CLI's session, named.**

  | CLI | Its MCP servers' parent | Session name |
  |---|---|---|
  | Claude Code | the `claude` process, one per session (a Remote Control session is its own process and record, I-1772) | that process's record or window; its `session_id` from hooks |
  | Gemini CLI | its relaunched `node` under the window's `gemini` | the window (I-1772's Gemini rule) |
  | pi | the `pi` process | the window |
  | agy | the `agy` process | the window; `conversationId` from hooks (I-1762) |
  | Codex | the shared app-server daemon, unless started with `--no-daemon` (I-547) | the daemon serves every Codex of that environment: named only when one Codex window uses it **[to measure: which TUIs a daemon serves]**, else refused |
  | opencode | the background service for a window started with no prompt; the TUI's own `--standalone` server otherwise (I-1562) | standalone: the window; the service serves every opencode session: named only when one opencode window uses it, else refused |

  Refused: "repose cannot tell which codex session is asking, since one
  process serves them all; send from a codex started on its own." A caller
  under no agent at all (a shell) is refused too: it has no turns to hear back
  in, and naming it by process would be a guess.
- **Not verifiable.** Any `dev` process can type into tmux, read Claude's key
  files, or start a program under an agent's own shell tool. Inside one uid the
  relay names who asked; it does not make a hostile process of the same user
  unable to pretend. That is the trust boundary repose already has (every agent
  runs as `dev`, I-250).
- **What the target is told.** The prefix comes from guestd, after the walk;
  text an agent sends cannot change it, and a `[from ...]` inside the text is
  text. The machine guide tells agents that a `[from AGENT ...]` message is a
  teammate's request, to weigh as such, not the owner's word. Claude Code adds
  its own framing to an inbox message ("Treat it as a teammate's request",
  I-1766).

### Trigger runs and prompt injection (P2-1)

A trigger run's agent reads text from outside (a webhook body, I-1248). So a
trigger run's agent (a `t-` window, I-1356) **may receive and may not send**:
its `agent_send` is refused "a trigger run cannot message other agents". A
trigger may allow it later with its own setting; not in v1 (owner question 2).

## 5. Hearing back: the mailbox and the waker

- **The mailbox.** guestd memory, per sender session, keyed by its process
  key (`pid:starttime`), not its `agent_id`, so a window whose agent process is
  found later keeps its mailbox (P3-4). At most 64 events, each kept 30
  minutes.
- **Subscribed when the door takes it** (P1-2). A sender is subscribed to the
  target's next `completed`, `needs_input`, `error` or open question only once
  Say reports `delivered`, at that moment; a `waiting` message subscribes when
  the watcher types it at the turn's end. So the turn reported is the one the
  message started, or for an inbox delivery mid-turn, the turn that read it.
  Each event carries `reply_to`.
- **A worker answers with `agent_send`** to the sender; that is a `message`
  event in the sender's mailbox and a delivery like any other.
- **The waker** (P1-3). An event goes to the sender's open `agent_wait` if
  there is one. Otherwise, after 15 s, if the sender is idle, guestd delivers it
  through Say as a message from the agent it came from (`[from claude w1 a…,
  answer with agent_send] finished: <summary>`), and it leaves the mailbox; a
  busy sender gets it at its turn's end, as any say. So an orchestrator that
  ended its turn is woken, and one inside `agent_wait` pays no turn for it.
- **One waiter per sender.** A second `agent_wait` from the same session ends
  the first with `replaced` (P3-1).

## 6. Loops (P1-4)

- **Hops count `agent_send` chains only** (cr-relay pass 2, ruling). A turn
  started by a person (a typed prompt, or an owner's say) is hop 0; a turn an
  `agent_send` delivery started is that delivery's hop; an `agent_send` is its
  sender's current hop plus one. A send past hop 6 is refused "this chain of
  agent messages is 6 long; a person has to start the next one". A woken
  turn-end, needs-input or question event is not a hop and does not change
  the sender's hop, so an orchestrator that hands out a task, is woken by its
  end and hands out the next stays at hop 1 however many tasks it runs; the
  pair budget below is what bounds orchestration. guestd knows which turn an
  `agent_send` started by a delivery mark (§7).
- **Budget per pair.** 30 deliveries an hour from one session to another, in
  either direction counted together; then refused "w1 and w2 have sent each
  other 30 messages this hour".
- **Rate per sender.** 30 sends a minute.
- **The machine switch** (§8) stops all of it at once.

## 7. Presence (ENG-257, I-1272)

- A delivery into a registry record (no terminal, a Remote Control session)
  sets I-1766's mark **only when the target was idle** (so the delivery starts
  a turn and its prompt hook will come). An inbox message read mid-turn fires
  no prompt hook, and a mark left by it would take the next prompt the user
  types in Desktop (cr-relay P3-9). This is a change to say's own marking,
  which has the same gap; it ships in the build with a test.
- A delivery into a window needs no mark: presence there is tmux's
  `client_activity`, which `send-keys` and a socket do not move.
- Note for the merge: `ai-registry-257` (`d3ea1bac`) still has
  `MarkDelivered`, against the 20:46Z ruling; that branch's merge takes
  `TakeDelivered`.

## 8. What the user sees, and the switch (P2-5)

- **The switch.** One per machine, on by default: `repose relay on|off
  [PROJECT]` (`repose relay` alone prints `on` or `off` and the count; `repose
  config set` exits 2 for project settings, so the relay gets its own command,
  as `notify` has) and the project's Settings on the dashboard, the same
  setting, kept by the api and carried to the machine in `project.json`
  (`agent_relay: false`; an absent key is on). Off: every tool answers "the
  agent relay is off for this machine" and nothing is delivered. How a change
  reaches a running machine (SetupProject again, or its own command) is the
  build's first check **[to measure]**; the contract change goes in
  `docs/interfaces/` with it, old shape accepted.
- **The count.** Each delivery emits say's existing `agent_prompted` event,
  whose summary is the sender's name (`codex w2`), never the text, so each one
  is a line in the agent's Messages thread. The Settings row shows "Agents on
  this machine sent each other N messages in the last 24 hours", counted from
  those events.
- **Docs.** `apps/web/src/content/docs/agents.md` "Agents that talk to each
  other": the tools, that it stays on the machine, which agents are reached at
  their prompt and which only between turns, the trigger rule, the limits, the
  switch. `cli.md` for `repose relay`. The machine guide gets four lines on the
  tools and the `[from ...]` rule.
- **The server name** is `repose-agents`, not `agents`, so a user's own server
  named `agents` keeps its name (P3-10).

## 9. Limits and restarts

- 4 KB a message (say's cap); one waiting per window (§2); the hop, pair and
  rate limits of §6; 4 KB per summary in an event.
- **msg_id is persisted** (P2-3): guestd keeps the last 1000 msg_ids and their
  answers (ids, states and codes, no text) in `/run/repose/relay-ids.json`
  (root 0600), so a resend after a guestd restart is answered from the record.
  There is no repeat check by text: an identical text is sent again (Claude
  Code drops its own repeats), and nothing is ever answered `delivered` that
  was not delivered.
- **A guestd restart** empties the mailboxes and drops waiting relay messages,
  which are tenant text and are not written to disk; an open `agent_wait`
  answers `relay_restarted`.

## 10. The contract

- **Hook socket** (`guest-conventions.md`): `GET /relay/agents`, `POST
  /relay/send`, `POST /relay/wait`. A guestd before this answers 404, which
  `repose-mcp relay` reports as "this machine's base is older than the agent
  relay; it comes with the next base update".
- **vsock and gRPC:** nothing new for delivery (`agent_prompted` as say has it,
  with the target's `agent_id`). The switch rides in `project_json`.
- **api:** `projects.agent_relay` (a migration, claimed in
  `~/briefs/sweep-2026-11-29.log` first), the settings route, the count;
  `api.md`, `db-schema.md`.
- **`/etc/repose/mcp.json`:** `repose-agents: {type: stdio, command:
  repose-mcp, args: [relay]}`; `relay` joins `repose-mcp`'s reserved names.
- **Ubuntu base only.** The NixOS base is left as it is.

## 11. Work items

| # | Item | Days |
|---|---|---|
| 1 | guestd: sender walk and refusals, mailbox, subscriptions on delivery, the waker, hops, pair and rate limits, msg_id record; the three routes; Say gains the relay's sender and busy rule; the idle-only mark | 1.5 |
| 2 | `repose-mcp relay`: MCP over stdio, per-client wait cap; `mcp.json`; reach each of the six agents in the built root; measure the caps and the RSS on small | 1 |
| 3 | The switch: api column and route, `repose relay`, dashboard Settings row with the count, `project.json`, reaching a running machine | 1 |
| 4 | Docs, DECISIONS evidence, live checks in `tmux -L` (Claude inbox, a typed agent, a refused daemon Codex) | 0.5 |
| | **Total** | **4** |

## 12. Counter-evidence, and the other P3s

- **Typing is the fragile door.** It is what most of the report's survey does.
  The guard (I-1764) stops an Enter from answering a dialog; a dialog drawn
  between the read and the Enter is still possible, as for say. agy's first
  start shows a colour-scheme screen (I-1762) the guard does not know yet
  (P3-8): the build captures it from 1.5.20 and adds it.
- **Claude's socket protocol is not public** (`peerProtocol` 1). The relay
  uses only what say already uses (ENG-256's client), so a change breaks say
  and the relay together, and one fix mends both.
- **Two Claudes in one folder** have the same session name; the list adds `-2`
  and the id is always unique (P3-10).
- **Memory.** One `repose-mcp relay` per agent session, a Go process; its RSS
  on a small machine is measured in item 2 (P3-11). If it is over 10 MB, the
  server moves into guestd behind the socket with a tiny stdio shim.
- **The guest pins Claude Code 2.1.330** (`images/guest/versions.json`); the
  reply rule was read in 2.1.330 and 2.1.332 alike (P3-12).
- **What would make us remove it.** Fewer than one machine in twenty sending a
  relay message a month after launch, or vendors shipping messaging across
  brands (ACP is the candidate).

## 13. Questions for the owner

Built with the recommended defaults; the questions are on the board (ENG-307) in Needs
you and do not block the build. Whether the relay is an opt-in opinion is
ENG-246's question 6.

1. **Does decision 1 (`crossSessionInbound: "accept"`) cover messages from
   other agents, not only say?** It removes Claude Code's own approval for
   both. Recommended: yes; the machine switch and the trigger rule are the
   limits. If no, the relay posts Claude messages only after the user's
   approval in that session.
2. **May a trigger run's agent send to other agents?** Recommended: no in v1
   (it reads outside text); a per-trigger setting later.
3. **The default loop budget.** Recommended: a chain of 6 `agent_send`s (wakes do not count), 30 a pair an hour, 30 a
   minute per sender.
