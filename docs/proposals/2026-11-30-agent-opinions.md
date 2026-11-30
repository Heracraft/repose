# Proposal: opinions, opt-in ways of working that repose gives the machine's agents

**Status:** proposal for the owner's judgment. Docs only; no product code
and no decision entry. ai-opinions, agent integration batch, 2026-11-30,
card ENG-246 (owner 2026-11-26; batch decision 4 on ENG-295: "proposal
first, decision after"). Code and decision references are to `agent-int`
at `c8959ee1`. Prior art was read on 2026-11-30 and is cited by URL.
Marks: **[measured]** means it was run on woker-1 today; **[read]** means
read in source or official docs; **[inferred]** means concluded and not
checked.

## Headline

- **An opinion is a short, named way of working that repose puts in front
  of every agent on a machine when the user turns it on.** It is text the
  agent reads (an instruction fragment, sometimes a skill), and at most
  one tool or signal from the machine. It is never the machine guide,
  which says what is true about the machine and which Claude Code cannot
  exclude (section 3.3).
- **The real pattern for shipping one is a namespaced package beside the
  user's files, with an off switch the user owns.** Claude Code plugins,
  Codex admin skills, beads' `bd setup`, Superpowers and Devin's pinned
  knowledge all do this (section 2). None of them edits the user's own
  `CLAUDE.md`; beads writes a marked block into the project's file, which
  repose must not copy (I-243).
- **Always-on text beats on-demand skills for behaviour rules, and every
  extra line costs.** Vercel measured an `AGENTS.md` index at 100% against
  79% for a skill even when told to use it, and the skill went unused in
  56% of cases. AGENTbench measured context files at no gain in success
  and over 20% more inference cost. So an opinion's always-on part is a
  few lines, and the guide on the Ubuntu base is already 24,773 bytes.
- **Of the three candidates, the relay passes the owner's gimmick test
  best, quiet agents second, the built-in board worst.** The board is
  shipped by Kaneo, Linear and beads already; repose's part is to connect
  the user's board (the integrations proposal), not to build one.
- **Narration is a small share of what an agent spends.** On this box's
  corpus (106 Claude Code sessions, 2026-10-18 to 2026-11-30), assistant
  text is 14.5% of the visible output characters and about 2% of output
  tokens **[measured]**. The case for quiet agents is state that a fresh
  session can resume from and one notification instead of many, not tokens.
- **Measure each opinion with and without it, per agent, before it ships,
  and remove it when the difference is gone.** This is how
  `claude plugin eval` and Vercel's evals work (section 2.4).
- **Ten questions for the owner end the file** (section 8).

## 1. What the card asks and what is already settled

The card: repose "carries opinions on how to run agents that give users an
edge, injected because repose owns the machine, and opt-in so no existing
workflow breaks." First candidates: agents that keep state in `.md` files
and a board instead of narrating, tied to presence, and a built-in board
over MCP. The brief adds the cross-agent relay of ENG-293's report §6.

What this proposal builds on:

| Fact | Where |
|---|---|
| The machine guide is one file, `/etc/repose/AGENTS.md`; Claude Code reads it as managed memory through `/etc/claude-code/CLAUDE.md`, Codex as `developer_instructions`, opencode through `instructions`, Gemini CLI and pi through repose's extensions, agy through repose's plugin | I-1758, I-1760, I-1762 |
| Nothing is written into the user's `CLAUDE.md`, `AGENTS.md` or `GEMINI.md`; repose's layer sits beneath the user's file | I-243, I-553, I-555 |
| A finished turn notifies nobody; `repose-notify --done` is the one report | I-688 |
| Nothing reaches the phone while the user is at the machine; "at the machine" is having typed in tmux, or in Claude Desktop, within 5 minutes | I-689, I-1272, I-1774 |
| `repose-presence` answers a different question: is a session open, so that `localhost:PORT` reaches the laptop | I-1098, I-1272 |
| An agent is a process with an `agent_id`, not a tmux window | `2026-11-26-agent-model.md`, I-1768, I-1772 |
| repose sets `crossSessionInbound: accept` on machines by default | ENG-295 owner decision 1 |
| The relay gets its own proposal and decision | brief, ai-relay: `2026-11-30-agent-relay.md`, I-1786 |
| Integrations (Linear, Kaneo, ...) reach agents as MCP servers through a grant | `2026-11-26-integrations.md` |

The owner's own practice is candidate 1 and 2 already, as personal files:
the `conducting` skill's "When the owner steps away" section (no
narration, a progress `.md`, the board, one notify at the end) and the
`project-board` skill with Kaneo. An opinion turns a setup one person
wrote for themselves into one every user can switch on.

## 2. Prior art

### 2.1 How products ship agent defaults

| Product | What it ships | Where it lives | How it reaches the agent |
|---|---|---|---|
| Claude Code plugins | skills, subagents, hooks, MCP servers, as one unit | `~/.claude/plugins/`, or a read-only seed dir for containers (`CLAUDE_CODE_PLUGIN_SEED_DIR`) | enabled in settings (`enabledPlugins`); skill names and descriptions are in context every turn, bodies load when used ([plugins](https://code.claude.com/docs/en/plugins), [org](https://code.claude.com/docs/en/plugins/org.md)) |
| Claude Code managed memory | a `CLAUDE.md` for every user | `/etc/claude-code/CLAUDE.md` on Linux | always loaded; "you can't exclude a managed CLAUDE.md file with `claudeMdExcludes`" ([memory](https://code.claude.com/docs/en/memory)) |
| Claude Code skills | `SKILL.md` folders | enterprise (managed dir), `~/.claude/skills`, `.claude/skills`, plugins | "Enterprise over personal, and personal over project"; plugin skills are namespaced and do not collide ([skills](https://code.claude.com/docs/en/skills)) |
| Codex skills | `SKILL.md` folders | `$CWD/.agents/skills` up to the repo root, `$HOME/.agents/skills`, admin `/etc/codex/skills`, bundled | name and description first, the body when used; the list is held to about 2% of the context window ([Codex skills](https://learn.chatgpt.com/docs/build-skills)) |
| Coder `claude-code` module, v4 | a "Task Reporting" system prompt and an MCP tool `coder_report_task` | Terraform variables `report_tasks` (default `true`) and `system_prompt` | the module wraps the text in `<system>` and passes it to Claude Code. v5 (2026-04-24) dropped it: "v5 is a major refactor that drops support for Coder Tasks" ([coder/registry #861](https://github.com/coder/registry/pull/861)) **[read]** |
| beads (29k stars) | a task graph "memory upgrade for your coding agent", a CLI, hooks, an MCP server for MCP-only clients | `bd setup claude` writes a `SessionStart` hook running `bd prime`, which "injects ~1-2k tokens of workflow context", plus a short marked section in `CLAUDE.md` or `AGENTS.md` ([ide-setup](https://github.com/steveyegge/beads/blob/main/docs/getting-started/ide-setup.md)) |
| Superpowers (330k stars) | "a complete software development methodology" as skills "and some initial instructions that make sure your agent uses them" | a plugin per harness, 16 harnesses listed | "the skills trigger automatically" ([obra/superpowers](https://github.com/obra/superpowers)) |
| Devin | Knowledge, now migrating to Skills | the account | an item is used when its trigger matches, or always when pinned to a repo or to all repos; Devin says which it used ([Knowledge](https://docs.devin.ai/product-guides/knowledge)) |
| GitHub Copilot | organization, repository and personal instructions | org settings, `.github/copilot-instructions.md`, `AGENTS.md`, the user | all given together; personal first, then repository, organization last ([response customization](https://docs.github.com/en/copilot/concepts/prompting/response-customization)) |

What they agree on: the vendor's text lives in its own namespaced place
(a plugin, a skill folder, a system layer), not in the user's file; the
always-on part is short and points at what loads on demand; and an
organization can switch a whole package on for everyone, while a user can
switch it off where the organization did not force it.

### 2.2 How users opt in

| Level | Real example | What it costs the user |
|---|---|---|
| Organization or account | Claude managed `enabledPlugins` (force on, or force off and hidden); Copilot organization instructions; Devin knowledge pinned to all repos | nothing; and a forced item cannot be turned off by the user ([org](https://code.claude.com/docs/en/plugins/org.md)) |
| Project | `.claude/settings.json` `enabledPlugins` for everyone in the repo (each still installs it); beads' `bd init`, which writes `AGENTS.md` unless `--skip-agents`; Devin pinned to one repo | a committed file, or one command |
| User, per machine | `/plugin` or `claude plugin disable`; Codex `[[skills.config]]` enable and disable | one command |
| First run | Claude Code adds Anthropic's marketplace "the first time you start an interactive terminal session"; plugin suggestions by `relevance` when a project matches | nothing, and nothing is enabled until the user chooses |

Nobody found here turns a behaviour package on for existing users without
a choice, apart from an organization admin. The first-run pattern offers
and does not enable.

### 2.3 How an opinion coexists with the user's own files

- Claude Code loads user rules before project rules and "neither set
  overrides the other: if a user rule and a project rule conflict, Claude
  may follow either one" ([memory](https://code.claude.com/docs/en/memory)).
  So an opinion that contradicts a user's `CLAUDE.md` gives a coin toss,
  not a precedence. The opinion's text has to yield in words ("unless the
  user's own instructions say otherwise").
- AGENTS.md: "the closest one takes precedence", and explicit chat prompts
  "override everything" ([agents.md](https://agents.md/)).
- opencode "combines the files and does not resolve conflicts between
  them"; configured `instructions` load after `AGENTS.md` and accept
  absolute paths and globs ([rules](https://opencode.ai/docs/rules/)).
- Codex: two skills with one name both appear; "Codex doesn't merge them".
- beads checks whether its own plugin is already enabled before it writes
  a hook, so `bd prime` does not run twice: the precedent for an opinion
  that the user has already installed in their own form (the owner's
  `conducting` skill and a `quiet` opinion would be that case).
- Claude Code itself: "CLAUDE.md files ... aren't enforced configuration.
  To block an action regardless of what Claude decides, use a PreToolUse
  hook." An opinion is advice, never a guarantee.

### 2.4 How to measure that one helps

- **Two arms, the same tasks.** `claude plugin eval` repeats each case
  "with no plugin loaded, and you get two scores, `WITH` and `W/OUT`. Their
  difference, `Δ`, is what the plugin contributed", 3 runs per arm by
  default, with `costUsd` and `durationSeconds` per suite
  ([plugin evals](https://code.claude.com/docs/en/plugin-evals.md)).
- **Behaviour graders, no leakage.** Vercel's first suite was wrong
  (ambiguous prompts, tests of implementation details); after fixing it:
  baseline 53%, skill 53%, skill with an instruction to use it 79%,
  `AGENTS.md` index 100%; "the skill was never invoked in 56% of eval
  cases" ([Vercel](https://vercel.com/blog/agents-md-outperforms-skills-in-our-agent-evals)).
- **Cost as a first-class result.** AGENTbench: context files "do not
  generally improve task success rates" and increase "inference cost by
  over 20% on average"
  ([arXiv 2602.11988](https://arxiv.org/abs/2602.11988)).
- **Long tasks across fresh contexts.** Anthropic's long-running harness:
  a progress file plus git history is the key to "finding a way for agents
  to quickly understand the state of work when starting with a fresh
  context window"; a JSON feature list because "the model is less likely to
  inappropriately change or overwrite JSON files" than Markdown
  ([Anthropic](https://anthropic.com/engineering/effective-harnesses-for-long-running-agents)).
  The measure that fits candidate 1 is therefore: kill the session
  mid-task, start a fresh one, and time how long it takes to its first
  useful action.
- **Tokens in production without content.** Claude Code exports
  `claude_code.token.usage` (input, output, cache read, cache creation) and
  `claude_code.cost.usage` over OpenTelemetry; prompt text is redacted
  unless `OTEL_LOG_USER_PROMPTS=1`
  ([monitoring](https://code.claude.com/docs/en/monitoring-usage)). That is a
  number per session, which repose's logging rule allows, but repose does
  not collect it today (question 8).

## 3. The shape proposed for every opinion

### 3.1 What an opinion is

- A name (`quiet`, `board`, `relay`), one plain sentence of what the user
  gets, and a version.
- An always-on fragment of at most about 1 KB (about 250 tokens), written
  the way the guide is written: short, factual, with the condition it
  applies under. It yields to the user's own instructions in words.
- Optionally one skill for the long how-to, loaded on demand.
- Optionally one machine part: a signal, a tool, an MCP entry.
- An eval suite and a removal rule (section 3.5).

### 3.2 How the user turns one on

The pattern in section 2.2 is account default plus project override, with
nothing on until chosen:

- **Settings > Opinions** on the dashboard (account default for new and
  existing projects) and the project's **Config** page (this project: on,
  off, or the account default). The CLI gets the same: one command per
  level, named in the build. Dashboard parity is the rule, not an extra.
- Default for every opinion: off. Optionally, the first `repose run` of a
  new project offers them once, as Claude Code's first run offers its
  marketplace (question 2).
- The user's own off switch inside the agent still works where the agent
  has one (`claude plugin disable` for a Claude plugin), so turning an
  opinion off never needs the dashboard.
- A change reaches a running machine without a restart; an agent picks it
  up at its next session start (fragments) or next tool list (MCP).

### 3.3 Where it lives on the machine, under I-1758's layout

The guide's file is not a place for opinions. It is the machine's facts,
it is in the base image (fixed per base), and Claude Code's managed memory
cannot be excluded by the user. An opinion has to be on or off per
project, so its text sits beside the guide and is switched at run time.

| Part | Path | Written by |
|---|---|---|
| Opinion source, per base | `/etc/repose/opinions/<name>/AGENTS.md` (fragment), `skills/<skill>/SKILL.md`, `mcp.json` | `images/guest/scripts/configure.sh` |
| Which are on for this machine | `/run/repose/opinions/<name>` (a symlink into `/etc/repose/opinions/<name>` per active opinion) | guestd, from the project's setting; reconciled at start, idempotent |
| Claude Code | one plugin, `repose-opinions`, in a read-only seed dir (`CLAUDE_CODE_PLUGIN_SEED_DIR=/etc/repose/claude-plugins`, the documented container path) whose `SessionStart` hook prints the active fragments, beads' `bd prime` pattern; its skills are namespaced `/repose-opinions:<skill>` | configure.sh; `repose-agent-setup claude` sets `enabledPlugins` beneath the user's value |
| Codex | the skills in `/etc/codex/skills` (admin skills); the fragment through a `SessionStart` hook if the pinned Codex fires one, else through the wrapper | configure.sh, the wrapper |
| opencode | `instructions` in repose's lower config layer gains `/run/repose/opinions/*/AGENTS.md` (absolute glob) | configure.sh |
| Gemini CLI, pi | repose's extensions read the active fragments at start | configure.sh |
| agy | repose's plugin (I-1760) gains a `SessionStart` hook, or a rule per opinion | configure.sh |
| Never | `/etc/repose/AGENTS.md`, the user's `CLAUDE.md`/`AGENTS.md`/`GEMINI.md`, `~/.gemini/config/AGENTS.md` | |

**Not measured:** every row except the guide's own paths. Each agent's
real behaviour (does Codex 0.171.0 fire `SessionStart`; does opencode 2.3.2
expand an absolute glob in a system layer; does Claude Code 2.1.330 load a
seed plugin that `enabledPlugins` names from the user layer; does a
`SessionStart` fragment survive compaction, as beads says it does for
Claude) is the first build step, measured against the pinned binaries the
way I-1758 measured the guide's lookup order. Where an agent has no such
door, that opinion does not reach that agent, and the dashboard says
which agents it reaches.

### 3.4 What an opinion costs

- **Context.** The fragment is in every request of every session where
  it is on: about 250 tokens against the guide's about 6,000 (24,773
  bytes at 4 bytes a token **[measured, file size]**). A skill costs its
  name and description every turn (Claude, Codex) and its body when used.
- **MCP tools.** Claude Code defers MCP tool definitions: "Only tool names
  and server instructions load at session start". Agents without that
  load every schema in every request. Kaneo's own MCP server, 0.1.14, run
  here: 41 tools, 21,855 bytes of schemas, about 5,500 tokens **[measured]**.
- **Memory.** A stdio MCP server runs once per agent session. Kaneo's,
  idle after `tools/list`: 88 MB RSS **[measured]**. Three sessions on a
  `tiny` (2 GB) is 264 MB, 13% of the machine; on `large` (8 GB), 3%. An
  HTTP MCP endpoint (Kaneo serves one at `/api/mcp`) costs the machine
  nothing.

### 3.5 How we know it helps, and when it goes

- **Before it ships:** a suite of at least five tasks run on `e2e-*`
  machines, with and without the opinion, three runs per arm, for Claude
  Code and Codex at least. Graders check behaviour (the test passes, the
  file exists, the notification count), not the opinion's own wording.
  Results per arm: pass rate, input and output tokens, wall time,
  notifications sent. Claude Code's `claude plugin eval` runs the Claude
  arm as is; the other agents need a small runner of the same shape.
- **After it ships:** what repose already records per project, compared
  between projects with the opinion on and off: `agent_done`,
  `agent_message` and `needs_input` events per task, held and dropped
  deliveries, questions answered against expired, and how many users turn
  it off within a week.
- **It goes** when its Δ is zero or negative on pass rate while it costs
  more than 10% in tokens; when more than half of the users who turned it
  on turn it off; or when a harness vendor ships the same behaviour
  (Coder dropped its own task-reporting prompt in v5). The numbers are a
  proposal (question 9).

## 4. Candidate 1: quiet agents

**What the user gets.** While they are away, the agent does not narrate.
It keeps the state of the work in a progress file in the checkout and on
the board if one is connected, commits as it goes, asks with `repose-ask`
only for what it cannot decide, and reports once with `repose-notify
--done` when the work is complete. When the user comes back, a fresh
session (theirs or another agent's) reads the progress file and goes on.

**The owner's gimmick test.** Can the agent already do it? Yes, if the user
writes the instruction: the owner did. Does a vendor ship it? Not as an
away mode. Harness-side or machine-side? The text is harness-side; what
only the machine has is the presence signal and the notification hold.
So the value repose adds is the signal and the one place to switch it on
for every agent, not the prose.

**The fragment** (draft; about 900 bytes):

> When the user is away (`repose-presence --typed` prints `away`), work
> without narrating: no progress messages in your replies. Keep a progress
> file, `PROGRESS.md` at the checkout's root unless the user's instructions
> name another: what is done with its evidence, what is running, what is
> next, each decision and why. Update it at each change of state, and
> commit it with the work. Read it first when you start. Ask with
> `repose-ask` only for what you cannot decide. When the work the user
> asked for is done, run `repose-notify --done` once. Your user's own
> instructions come first.

**The machine part.** The agent needs the same "away" the notification
hold uses (typed within 5 minutes, I-1272 and I-1774), not
`repose-presence`'s "a session is open" (I-1098), which is true for most of
the owner's day. That is a new answer on an existing command, for example
`repose-presence --typed`, from the `last_input_unix` guestd already has
(question 3). Without it the fragment would rest on the user saying "I'm
away", which is the owner's rule today and which works with no machine
change.

**Where it lives.** `/etc/repose/opinions/quiet/AGENTS.md`; no skill and
no MCP server.

**What it costs.** About 250 tokens per request where it is on. No memory.
What it saves: narration is 14.5% of the visible output characters on
this box's 106 sessions and about 2% of output tokens (3.93 M text
characters against 45.2 M output tokens) **[measured; one user, mostly
Claude Code conductor and builder sessions, characters divided by 4]**.
Text in a reply also stays in context for every later turn, so the input
side saves more than that, unmeasured. The bigger effect expected is one
`agent_done` instead of several `agent_message` events per task (I-688's
prod count was 81.7% turn ends before that fix), and a fresh session that
resumes in minutes.

**How we would know.** The kill-and-resume test of section 2.4 (time to
first useful action, with and without), the count of notifications per
task, and output tokens per task, on a suite of multi-step tasks run while
`--typed` says `away`.

**What would make us remove it.** No difference in resume time or
notifications per task; users turning it off because the file clutters
their checkout; or a vendor away mode.

**Open risk.** A `PROGRESS.md` in the user's repository is a file of
repose's making in their tree. Options: the checkout root (visible,
committed, survives everything), `.repose/PROGRESS.md` (ignored by default,
lost to a fresh clone), or the board only (question 4).

## 5. Candidate 2: a built-in board over MCP

**What the user gets.** Agents put their work on a board the user can see:
a card per task, moved as it goes, with a pointer to the evidence, and the
user's "needs you" column filled by agents. On the owner's setup this is
Kaneo plus its MCP plus the `project-board` skill.

**The owner's gimmick test.** Does a vendor ship it? Yes, three times
over: Kaneo has an MCP server and a built-in HTTP endpoint, Linear has one,
and beads is a board made for agents. Can the agent already do it? Yes,
once the user connects their board. So a board built by repose fails the
test. What repose can add without building a board: the connection (the
integrations proposal already lists Kaneo and Linear), and the opinion
text that tells every agent to use the connected board the way the
owner's skill does.

**Three shapes, from least to most repose:**

| Shape | What repose builds | Cost on the machine | Passes the test |
|---|---|---|---|
| A. Connect the user's board | an integration (Kaneo, Linear) and the `board` opinion's fragment and skill | none over HTTP; 88 MB per session for a stdio server | yes |
| B. A file board in the checkout | the fragment points at beads (or a JSON task list, Anthropic's harness shape); repose installs nothing | none | yes, but it is beads' product, and the user can install it |
| C. A board in repose | a board in the api, a dashboard tab, an HTTP MCP endpoint, a card model | none on the machine; a product to maintain | no: a vendor ships it |

**Recommendation:** A, after the integrations work lands; C only if the
owner wants the board on the dashboard beside the agents as a product of
its own (question 5).

**The fragment** (A, draft): which board is connected, that a task the
user gives becomes a card when it spans more than one session, that a
question only the user can answer goes on the board and to `repose-ask`,
and that the board tracks work and never defines it (the owner's skill's
first rule). The long rules go in a skill, `board`.

**Where it lives.** `/etc/repose/opinions/board/`: the fragment, the skill,
and no MCP entry of its own: the server is the integration's, rendered by
`repose-mcp sync` like any other (I-555).

**What it costs.** The fragment and the skill's description every turn; the
MCP schemas (5,500 tokens for Kaneo's 41 tools) every request for agents
without deferred tools; 88 MB per session for a stdio server, none for HTTP.

**How we would know.** On the suite: share of tasks with a card that ends
in the right column with an evidence pointer; questions answered from the
board against through `repose-ask` alone; tokens per task with and without.

**What would make us remove it.** Cards nobody opens (the board tracks
what the progress file already says); a cost per request that the
results do not pay for.

## 6. Candidate 3: the cross-agent relay

The relay itself (a per-machine router in guestd, one transport per CLI,
MCP tools `agents_list`, `agent_send`, `agent_wait`) is ai-relay's
proposal and decision (`2026-11-30-agent-relay.md`, I-1786), not this
one. What belongs here is whether it is an opinion.

**The owner's gimmick test.** Does a vendor ship it? Each vendor ships it
inside its own brand only (Claude's sessions bus, agy's `/swarm`,
opencode's server); nobody ships it across brands on one machine
(ENG-293 report §5). Machine-side? Yes: it needs the processes, sockets and
hooks of the machine. It passes.

**Split.** The relay as a guestd service is a platform feature, on by
default, because it only answers when an agent calls it, and owner
decision 1 already opens Claude's inbox. The opinion is the orchestrator
text: how a conductor agent splits work, sends it with `agent_send`, waits
with `agent_wait` instead of polling, and keeps the plan in the progress
file (candidate 1). That text is a skill (`conduct`), on demand, because
only the one orchestrating session needs it.

**What the user gets.** One agent, of any brand, can hand work to the
others on the machine and hear back, without tmux typing.

**Where it lives.** The service in guestd; the MCP entry in
`/etc/repose/mcp.json` beside the browser servers; the skill in
`/etc/repose/opinions/relay/skills/conduct/`.

**What it costs.** Three MCP tools (small, deferred in Claude Code); no
process per session if the MCP server is guestd's own endpoint
**[inferred: the relay proposal decides the transport]**. Broadcasts
multiply tokens (ENG-293 report §5: agent teams about 7 times a single
session in one estimate), so the skill says to send to one agent at a time.

**How we would know.** A two-agent task (one plans, one builds) with and
without the relay: wall time, tokens, and how often the orchestrator
polls instead of waiting.

**What would make us remove the opinion.** The vendors ship cross-brand
messaging (ACP is the candidate), or orchestrators do as well without the
skill as with it.

## 7. What is not proposed

- No opinion is on by default for anyone, existing or new, without the
  user's choice (the card's "opt-in so no existing workflow breaks").
- No opinion text goes into the machine guide or a user's file.
- No board built by repose until question 5 is answered.
- No token collection until question 8 is answered.
- The NixOS guest base gets nothing; opinions are for the Ubuntu base.

## 8. Decisions for the owner

1. **Ship opinions as a named, switchable feature?** Or only publish them
   as recipes in the public docs (a page with the fragments, for users to
   paste into their own files), with no machine code? The recipe costs
   nothing and passes every gimmick test; the feature gives one switch
   for six agents and the presence signal.
2. **Where the switch is.** Proposed: account default plus a project
   override, every opinion off until chosen. Should the first `repose run`
   of a new project also offer them once?
3. **What "away" means to an agent.** Give agents the notification hold's
   signal (typed in the last 5 minutes) as a new answer of
   `repose-presence`, or keep agents on "the user said they are away"?
4. **Where quiet agents keep state.** `PROGRESS.md` at the checkout's root
   (committed), `.repose/PROGRESS.md` (not committed), or only the board?
5. **The board.** Connect the user's board through integrations (A), point
   at a file board such as beads (B), or build a board in repose with a
   dashboard tab (C)? The card said "built-in"; this proposal recommends A.
6. **The relay.** Agree that the relay is a platform service on by default
   and only the orchestrator's skill is an opinion?
7. **Which agents an opinion must reach before it ships.** All six, or
   Claude Code and Codex first with the dashboard saying which agents get
   it?
8. **Token counts.** May repose collect token and cost counts (numbers
   only, Claude Code's OpenTelemetry metrics, prompts redacted) from
   machines where an opinion is on, to measure it? The privacy policy's
   list of what logs carry would need to name it. Without it, measurement
   is the offline suite only.
9. **The removal rule.** Accept: remove an opinion when it shows no gain
   in pass rate and costs over 10% more tokens, when over half of the
   users who turn it on turn it off, or when a vendor ships it?
10. **The word.** "Opinions" is the card's word. The user-visible name is
    fixed once chosen (CLAUDE.md "Names are fixed"): opinions, practices,
    or another word?

## 9. If the owner says yes: the first steps

1. Measure each agent's door for a run-time fragment (section 3.3's
   unmeasured rows) against the pinned binaries, and record it as the
   decision that settles the layout.
2. Build `quiet` alone end to end: the switch on the dashboard and in the
   CLI, guestd's `/run/repose/opinions/`, each agent's door, the fragment,
   the eval suite, the public docs page.
3. Run its suite; ship it only with a positive Δ.
4. `board` after the integrations work; the `conduct` skill after the
   relay.
