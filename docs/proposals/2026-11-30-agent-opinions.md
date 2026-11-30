# Proposal: opinions, opt-in ways of working that repose gives the machine's agents

**Status:** proposal for the owner's judgment. Docs only; no product code
and no decision entry. ai-opinions, agent integration batch, 2026-11-30,
card ENG-246 (owner 2026-11-26; batch decision 4 on ENG-295: "proposal
first, decision after"). Revised the same day after critic cr-opinions
(3 P1, 5 P2, 9 P3). Code and decision references are to `agent-int` at
`d1e05b6f`. Prior art was read on 2026-11-30 and is cited by URL.
Marks: **[measured]** means it was run on woker-1 today; **[read]** means
read in source or official docs; **[inferred]** means concluded and not
checked.

## Headline

- **An opinion is a short, named way of working that repose puts in front
  of the machine's agents when the user turns it on.** It is text the
  agent reads (an instruction fragment, sometimes a skill), and at most one
  tool from the machine. It is never the machine guide, which says what is
  true about the machine and which Claude Code cannot exclude (section 3.3).
- **Part of this already ships, through the laptop carry.** `run` and
  `attach` copy the laptop's Claude Code `CLAUDE.md`, `skills/`,
  `output-styles/` and `settings.json`, install its enabled plugins, and
  give every agent but agy the laptop's MCP servers with their tokens as
  named secrets (public docs `agents.md`, "Your agent setup comes along"
  and "MCP servers"). The owner's own `conducting` and `project-board`
  skills and Kaneo MCP server reach a machine today that way. An opinion
  is worth building only for what the carry does not give: one switch that
  reaches all six agents, and users whose laptop has no such setup.
- **The real pattern for shipping one is a namespaced package beside the
  user's files, with an off switch the user owns.** Claude Code plugins,
  Codex admin skills, beads' `bd setup`, Superpowers and Devin's pinned
  knowledge all do this (section 2). None of them edits the user's own
  `CLAUDE.md`; beads writes a marked block into the project's file, which
  repose must not copy (I-243).
- **Every always-on line costs, and the gain is not given.** The
  "Evaluating AGENTS.md" paper found that context files, the ones
  developers committed included, did not generally raise task success and
  raised inference cost by over 20%. Vercel's eval found always-on text
  beat an on-demand skill for documentation the model lacked, a different
  case from behaviour rules. So an opinion's always-on part is a few lines,
  against a rendered guide of 20,641 bytes (about 5,200 tokens).
- **Quiet agents reduce to one thing the machine does not already do: keep
  the state of the work in a file a fresh session can resume from.** Turn
  ends already notify nobody (I-688), the guide already says when to
  report (`repose-notify --done`, guide line 74), and the hold already
  keeps reports off the phone while the user types (I-1272, I-1274).
  Narration is a small share of what an agent spends: 5.2% of output
  tokens on this box's 117 main sessions, 3.8% with their 669 subagent
  transcripts **[measured]**.
- **Of the three candidates, the relay passes the owner's gimmick test
  best, quiet agents second, the built-in board worst.** Kaneo, Linear and
  beads ship boards already, and the carry already brings the user's board
  server to the machine.
- **Measure each opinion with and without it, per agent, before it ships,
  and remove it when the difference is gone** (section 3.5). That costs
  model money, which is a question of its own.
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
| The laptop's Claude Code setup is carried: `CLAUDE.md`, `settings.json` (merged), `skills/`, `agents/`, `commands/`, `output-styles/`, enabled plugins installed in the background; the laptop's MCP servers reach every agent but agy, tokens replaced by named secrets | public docs `agents.md` "Your agent setup comes along", "MCP servers"; I-196, I-556 |
| A finished turn notifies nobody; `repose-notify --done` is the one report, and the guide says when to send it | I-688; `images/guest/agent-guide.md` line 74 |
| Nothing reaches the phone while the user is at the machine; "at the machine" is having typed, in tmux or Claude Desktop, within 5 minutes, read when the notification is sent | I-689, I-1272, I-1274, I-1774 |
| An agent is a process with an `agent_id`, not a tmux window | `2026-11-26-agent-model.md`, I-1768, I-1772 |
| repose sets `crossSessionInbound: accept` on machines by default | ENG-295 owner decision 1 |
| The relay gets its own proposal and decision | ai-relay: `2026-11-30-agent-relay.md`, I-1786 |

The owner's own practice is candidates 1 and 2 already, as personal
files: the `conducting` skill's "When the owner steps away" section (no
narration, a progress `.md`, the board, one notify at the end) and the
`project-board` skill with Kaneo's MCP server. The carry brings both to
the owner's machines. An opinion would make that setup available to users
who did not write it, and to the five agents the carry does not dress.

## 2. Prior art

### 2.1 How products ship agent defaults

| Product | What it ships | Where it lives | How it reaches the agent |
|---|---|---|---|
| Claude Code plugins | skills, subagents, hooks, MCP servers, output styles, as one unit | `~/.claude/plugins/`, or a read-only seed dir for containers (`CLAUDE_CODE_PLUGIN_SEED_DIR`) | enabled in settings (`enabledPlugins`); skill names and descriptions are in context every turn, bodies load when used ([plugins](https://code.claude.com/docs/en/plugins), [org](https://code.claude.com/docs/en/plugins/org.md)) |
| Claude Code managed memory | a `CLAUDE.md` for every user | `/etc/claude-code/CLAUDE.md` on Linux | always loaded; "you can't exclude a managed CLAUDE.md file with `claudeMdExcludes`" ([memory](https://code.claude.com/docs/en/memory)) |
| Claude Code skills | `SKILL.md` folders | enterprise (managed dir), `~/.claude/skills`, `.claude/skills`, plugins | "Enterprise over personal, and personal over project"; plugin skills are namespaced and do not collide ([skills](https://code.claude.com/docs/en/skills)) |
| Claude Code output styles | built-in Proactive, Concise, Explanatory, Learning; custom styles | `~/.claude/output-styles`, `.claude/output-styles`, managed, plugins (`force-for-plugin`) | sent with every request; Concise "leave[s] out the lead-in, the step-by-step narration, and the closing recap" ([output styles](https://code.claude.com/docs/en/output-styles)) |
| Codex skills | `SKILL.md` folders | `$CWD/.agents/skills` up to the repo root, `$HOME/.agents/skills`, admin `/etc/codex/skills`, bundled | name and description first, the body when used; the list defaults to at most 2% of the context window, raised with `skills.max_context_tokens` ([Codex skills](https://learn.chatgpt.com/docs/build-skills)) |
| Coder `claude-code` module, v4 | a "Task Reporting" system prompt ("Be granular ... report each step") and an MCP tool `coder_report_task` | Terraform variables `report_tasks` (default `true`) and `system_prompt` | wrapped in `<system>` and passed to Claude Code. v5 (2026-04-24) is "a major refactor that drops support for Coder Tasks and Boundary" (the module's README); that was a removal of Tasks and AgentAPI across Coder's agent modules, not a verdict on the prompt **[read]** |
| beads (29k stars) | a task graph, "a memory upgrade for your coding agent": a CLI, hooks, an MCP server for MCP-only clients | `bd setup claude` writes a `SessionStart` hook running `bd prime`, which "injects ~1-2k tokens of workflow context", plus a short marked section in `CLAUDE.md` or `AGENTS.md` ([ide-setup](https://github.com/steveyegge/beads/blob/main/docs/getting-started/ide-setup.md)) |
| Superpowers (330k stars) | "a complete software development methodology" as skills "and some initial instructions that make sure your agent uses them" | one package per harness, 16 harnesses listed, installed separately for each | "the skills trigger automatically" ([obra/superpowers](https://github.com/obra/superpowers)) |
| Devin | Knowledge, being migrated to Skills | the account | an item is used when its trigger matches, or always when pinned to a repo or to all repos ([Knowledge](https://docs.devin.ai/product-guides/knowledge)) |
| GitHub Copilot | organization, repository and personal instructions | org settings, `.github/copilot-instructions.md`, `AGENTS.md`, the user | on GitHub.com all are given together; personal first, then repository, organization last ([response customization](https://docs.github.com/en/copilot/concepts/prompting/response-customization)) |

What they agree on: the vendor's text lives in its own namespaced place
(a plugin, a skill folder, a system layer), not in the user's file; the
always-on part is short and points at what loads on demand; an
organization can switch a package on for everyone, and a user can switch
it off where the organization did not force it; and a package for several
harnesses is one package per harness (Superpowers, beads).

### 2.2 How users opt in

| Level | Real example | What it costs the user |
|---|---|---|
| Organization or account | Claude managed `enabledPlugins` (force on, or force off and hidden); Copilot organization instructions; Devin knowledge pinned to all repos | nothing; and a forced item cannot be turned off by the user ([org](https://code.claude.com/docs/en/plugins/org.md)) |
| Project | `.claude/settings.json` `enabledPlugins` for everyone in the repo (each still installs it); beads' `bd init`, which writes `AGENTS.md` unless `--skip-agents`; Devin pinned to one repo | a committed file, or one command |
| User, per machine | `/plugin` or `claude plugin disable`; Codex `[[skills.config]]` enable and disable; `/output-style` | one command |
| The user's laptop (repose's own) | the carry: what the laptop's Claude Code has, the machine gets | nothing more than the laptop setup; Claude Code only, apart from MCP servers |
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
  that the user has already carried in their own form (the owner's
  `conducting` skill beside a `quiet` opinion would be that case).
- Claude Code itself: "CLAUDE.md files ... aren't enforced configuration.
  To block an action regardless of what Claude decides, use a PreToolUse
  hook." An opinion is advice, never a guarantee.

### 2.4 How to measure that one helps

- **Two arms, the same tasks.** `claude plugin eval` repeats each case
  "with no plugin loaded, and you get two scores, `WITH` and `W/OUT`. Their
  difference, `Δ`, is what the plugin contributed", 3 runs per arm by
  default, with a list-price cost estimate and wall time per suite
  ([plugin evals](https://code.claude.com/docs/en/plugin-evals.md)).
- **Behaviour graders, no leakage.** Vercel's first suite was wrong
  (ambiguous prompts, tests of implementation details). After fixing it,
  on Next.js 16 APIs not in training data: baseline 53%, skill 53%, skill
  with an instruction to use it 79%, an `AGENTS.md` docs index 100%; "the
  skill was never invoked in 56% of eval cases"
  ([Vercel](https://vercel.com/blog/agents-md-outperforms-skills-in-our-agent-evals)).
  It measured missing knowledge, not a working habit.
- **Cost as a first-class result.** Gloaguen et al., "Evaluating
  AGENTS.md": context files "do not generally improve task success rates"
  and increase "inference cost by over 20% on average", for generated and
  developer-written files alike
  ([arXiv 2602.11988](https://arxiv.org/abs/2602.11988)).
- **Long tasks across fresh contexts.** Anthropic's long-running harness:
  a progress file plus git history is the key to "finding a way for agents
  to quickly understand the state of work when starting with a fresh
  context window"; a JSON feature list because "the model is less likely to
  inappropriately change or overwrite JSON files" than Markdown
  ([Anthropic](https://anthropic.com/engineering/effective-harnesses-for-long-running-agents)).
  The test that fits candidate 1: kill the session mid-task, start a fresh
  one, and time it to its first useful action.
- **Tokens without content.** Every transcript an agent writes carries
  per-message token counts (Claude Code's `usage` per `message.id`; the
  other agents' logs vary, unmeasured). On `e2e-*` runs repose owns the
  transcripts and can count them, as section 4 does here. In production,
  Claude Code's OpenTelemetry metrics are the only door, and they carry
  more than numbers (question 8).

## 3. The shape proposed for every opinion

### 3.1 What an opinion is

- A name (`quiet`, `board`), one plain sentence of what the user gets, and
  a version.
- An always-on fragment of at most about 1 KB (about 250 tokens) that
  carries only what the guide does not say. It yields to the user's own
  instructions in words.
- Optionally one skill for the long how-to, loaded on demand.
- Optionally one MCP entry.
- An eval suite and a removal rule (section 3.5).

### 3.2 How the user turns one on

The pattern in section 2.2 is account default plus project override, with
nothing on until chosen:

- **Settings > Opinions** on the dashboard (account default) and the
  project's **Config** page (this project: on, off, or the account
  default). The CLI gets the same, one command per level, named in the
  build. Dashboard parity is the rule, not an extra.
- Default for every opinion: off. Optionally, the first `repose run` of a
  new project offers them once (question 2).
- The user's own off switch inside the agent still works where the agent
  has one (`claude plugin disable` for a Claude plugin), so turning an
  opinion off never needs the dashboard.
- A change reaches a running agent at its next session start **[inferred:
  that is when each door in 3.3 is read; unmeasured]**.

### 3.3 Where it lives on the machine, under I-1758's layout

The guide's file is not a place for opinions. It is the machine's facts,
it is in the base image (fixed per base), and Claude Code's managed memory
cannot be excluded by the user. An opinion has to be on or off per
project, so its text sits beside the guide and is switched at run time.

| Part | Path | Written by |
|---|---|---|
| Opinion source, per base | `/etc/repose/opinions/<name>/AGENTS.md` (fragment), `skills/<skill>/SKILL.md`, `mcp.json` | `images/guest/scripts/configure.sh` |
| Which are on for this machine | `/run/repose/opinions/<name>`, a symlink into `/etc/repose/opinions/<name>` per active opinion | guestd, from the project's setting; reconciled at start, idempotent |
| Claude Code | one plugin, `repose-opinions`, in a read-only seed dir (`CLAUDE_CODE_PLUGIN_SEED_DIR=/etc/repose/claude-plugins`, the documented container path) whose `SessionStart` hook prints the active fragments, beads' `bd prime` pattern; its skills are namespaced `/repose-opinions:<skill>` | configure.sh; `repose-agent-setup claude` sets `enabledPlugins` beneath the user's value |
| Codex | skills in `/etc/codex/skills` (admin skills); the fragment through a `SessionStart` hook if the pinned Codex fires one. A wrapper `-c developer_instructions=...` would replace the guide's own value (I-1758), so a wrapper path must pass the guide and the fragments joined | configure.sh, the wrapper |
| opencode | `instructions` in repose's lower config layer gains `/run/repose/opinions/*/AGENTS.md` (an absolute glob) | configure.sh |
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

**The other way: a repose marketplace and the carry.** Each opinion can
instead be a Claude Code plugin in a marketplace repose publishes, which
the user enables on the laptop and the carry installs on every machine
(question 1, option B). It needs no machine code at all, and the user's
switch is Claude Code's own. Its limits: it reaches Claude Code only; the
other five agents get only the plugin's MCP servers, through the carry,
and nothing of its text or skills; the five would each need a package of
their own (Superpowers ships 16), which means writing and testing each
opinion up to six times, and their laptop config is not carried at all;
and it reaches only users who run Claude Code on the laptop, not one who
starts from the dashboard.

### 3.4 What an opinion costs

- **Context.** The fragment is in every request of every session where
  it is on: about 250 tokens against the rendered guide's about 5,200
  (20,641 bytes, I-1758, at 4 bytes a token). A skill costs its name and
  description every turn (Claude, Codex) and its body when used.
- **MCP tools.** Claude Code defers MCP tool definitions: "Only tool names
  and server instructions load at session start". Kaneo's own MCP server,
  0.1.14, run here: 41 tools, 21,855 bytes of schemas, about 5,500 tokens
  **[measured]**. Whether each of the other agents sends every schema in
  every request is **[inferred, not measured per agent]**.
- **Memory.** A stdio MCP server runs once per agent session. Kaneo's,
  idle after `tools/list`: 86 to 89 MB RSS over four runs (critic and
  builder) **[measured]**. Three sessions on a `tiny` (2 GB) is about
  260 MB, 13% of the machine; on `large` (8 GB), 3%. An HTTP MCP endpoint
  (Kaneo serves one at `/api/mcp`) costs the machine nothing.

### 3.5 How we know it helps, and when it goes

- **Before it ships:** a suite of at least five tasks run on `e2e-*`
  machines, with and without the opinion, three runs per arm, for Claude
  Code and Codex at least: 60 agent runs per opinion per suite run, paid
  at list price (question 10). Graders check behaviour (the test passes,
  the file exists, the session resumes), not the opinion's wording.
  Results per arm: pass rate, input and output tokens counted from the
  transcripts, wall time, notifications sent. `claude plugin eval` runs the
  Claude arm as is; the other agents need a small runner of the same
  shape.
- **After it ships:** what repose already records per project, compared
  between projects with the opinion on and off: `agent_done`,
  `agent_message` and `needs_input` events per task, held and dropped
  deliveries, questions answered against expired, and how many users turn
  it off within a week.
- **It goes** when its Δ is zero or negative on pass rate while it costs
  more than 10% in tokens; when more than half of the users who turned it
  on turn it off; or when a harness vendor ships the same behaviour. The
  numbers are a proposal (question 9).

## 4. Candidate 1: quiet agents

**What the user gets.** The agent keeps the state of the work in a
progress file in the checkout: what is done with its evidence, what is
running, what is next, each decision and why. It updates the file at each
change of state, commits it with the work, and reads it first when it
starts. When the user comes back, or a session ends, a fresh session
(theirs or another agent's) reads the file and goes on. The agent does not
narrate its progress in its replies.

**What it does not do, because the machine already does it.** It adds no
rule about notifications: a finished turn notifies nobody (I-688), the
guide already says when to run `repose-notify --done` and when not to
(line 74), and the hold keeps every agent report off the phone while the
user has typed in the last 5 minutes, read at send time (I-1272, I-1274,
I-1774). It reads no presence: an agent reads its instructions at the
start of a session, when the user has just typed, so a presence condition
in the fragment would read "attached" exactly when the agent decides how
to behave. The progress file is kept whether the user is there or not;
it is what Anthropic's harness keeps for every session.

**The owner's gimmick test.** Can the agent already do it? Yes, if the
user writes the instruction: the owner did, and the carry brings it.
Does a vendor ship it? The no-narration half, for Claude Code: the
built-in Concise output style leaves out "the lead-in, the step-by-step
narration, and the closing recap", per user or project, and the carry
copies `output-styles/` and `settings.json`'s `outputStyle`. No vendor
ships the progress file as a default. Harness-side or machine-side? The
text is harness-side. So what repose would add is narrow: the progress
file habit, one switch for the five agents that have no Concise style,
and a file name every agent on the machine agrees on, so that a Codex
session can resume what a Claude session wrote.

**The fragment** (draft; about 500 bytes, only what the guide lacks):

> Keep the state of your work in `PROGRESS.md` at the checkout's root,
> unless the user's instructions name another file: what is done with its
> evidence, what is running, what is next, each decision and why. Update
> it at each change of state and commit it with the work. Read it before
> anything else when you start. Do not narrate progress in your replies;
> the file is where it goes. The user's own instructions come first.

**Where it lives.** `/etc/repose/opinions/quiet/AGENTS.md`; no skill and
no MCP server.

**What it costs.** About 130 tokens per request where it is on, and the
writes to the file. No memory. What it saves in narration is small:
assistant text is 5.2% of output tokens on this box's 117 main Claude
Code sessions (3.94 M text characters against 18.96 M output tokens,
counted once per `message.id`), and 3.8% with their 669 subagent
transcripts **[measured; one user, mostly conductor and builder sessions,
characters divided by 4; script
`/mnt/nixstore/sharing/ai-opinions/scripts/narration2.py`, counts only]**.
Text in a reply stays in context for every later turn, so the input side
saves more, unmeasured. The expected gain is the resume.

**How we would know.** The kill-and-resume test of section 2.4 (time to
first useful action and tokens to finish, with and without), on a suite
of multi-step tasks, with the resuming session sometimes a different
agent from the one that started.

**What would make us remove it.** No difference in resume time or tokens
to finish; users turning it off because the file clutters their checkout;
or a vendor shipping a cross-session progress file of its own.

**Open risk.** A `PROGRESS.md` in the user's repository is a file of
repose's making in their tree. Options: the checkout root (visible,
committed, survives everything), `.repose/PROGRESS.md` (ignored by
default, lost to a fresh clone), or the board only (question 3).

## 5. Candidate 2: a built-in board over MCP

**What the user gets.** Agents put their work on a board the user can see:
a card per task, moved as it goes, with a pointer to the evidence, and the
user's "needs you" column filled by agents. On the owner's setup this is
Kaneo plus its MCP server plus the `project-board` skill.

**What ships today.** The carry: a board MCP server in the laptop's Claude
Code config (Kaneo's, Linear's) reaches every agent on the machine but
agy, its token a named secret (`repose secrets import --mcp`), and a board
skill in `~/.claude/skills/` reaches Claude Code. So the owner's setup
already runs on their machines, with no integrations work and no new home
for a credential.

**The owner's gimmick test.** Does a vendor ship it? Yes, three times
over: Kaneo has an MCP server and a built-in HTTP endpoint, Linear has
one, and beads is a board made for agents. Can the agent already do it?
Yes, once the user's server is carried. So a board built by repose fails
the test.

**Three shapes, from least to most repose:**

| Shape | What repose builds | Cost on the machine | Passes the test |
|---|---|---|---|
| A. The user's own board, carried | nothing for the connection (it ships); the `board` opinion's fragment and skill, so every agent uses the carried server the same way | none over HTTP; about 87 MB per session for a stdio server | yes |
| B. A file board in the checkout | the fragment points at beads (or a JSON task list, Anthropic's harness shape); repose installs nothing | none | yes, but it is beads' product, and the user can install it |
| C. A board in repose | a board in the api, a dashboard tab, an HTTP MCP endpoint, a card model | none on the machine; a product to maintain | no: a vendor ships it |

**Recommendation:** A. The fragment is the only new part, and only worth
it if the suite shows a gain over the carried server alone. C only if the
owner wants a board on the dashboard beside the agents as a product of its
own (question 5).

**The fragment** (A, draft): when a board server is connected, a task that
spans more than one session becomes a card; a question only the user can
answer goes on the board and to `repose-ask`; the board tracks work and
never defines it (the owner's skill's first rule). The long rules go in a
skill, `board`.

**Where it lives.** `/etc/repose/opinions/board/`: the fragment and the
skill. No MCP entry of its own: the server is the user's, carried and
rendered by `repose-mcp sync` like any other (I-555).

**What it costs.** The fragment and the skill's description every turn;
the carried server's schemas (about 5,500 tokens for Kaneo's 41 tools)
where an agent does not defer them; about 87 MB per session for a stdio
server, none for HTTP.

**How we would know.** On the suite, carried server alone against carried
server plus the opinion: share of tasks with a card that ends in the right
column with an evidence pointer, and tokens per task.

**What would make us remove it.** No gain over the carried server alone;
cards nobody opens.

## 6. Candidate 3: the cross-agent relay

The relay itself (a per-machine router in guestd, one transport per CLI,
MCP tools for an orchestrator) is ai-relay's proposal and decision
(`2026-11-30-agent-relay.md`, I-1786), not this one; its open questions
are there. One question belongs here, because it is about what counts as
an opinion: is the relay a platform service, on by default, or an opinion
the user turns on (question 6)?

**The owner's gimmick test.** Each vendor ships messaging inside its own
brand only (Claude's sessions bus, agy's `/swarm`, opencode's server);
nobody ships it across brands on one machine (ENG-293 report §5). It
needs the machine's processes, sockets and hooks. It passes.

**This proposal's view.** A platform service: it answers only when an
agent calls it, and owner decision 1 already opens Claude's inbox. The
opinion part, if any, is the orchestrator's how-to (split work, send to
one agent at a time, wait instead of polling, keep the plan in the
progress file), as an on-demand skill, since only the orchestrating
session needs it. Broadcasts multiply tokens (ENG-293 report §5: agent
teams about 7 times a single session in one estimate).

## 7. What is not proposed

- No opinion is on by default for anyone, existing or new, without the
  user's choice (the card's "opt-in so no existing workflow breaks").
- No opinion text goes into the machine guide or a user's file.
- No presence condition in any opinion's text; the hold stays where it is.
- No board built by repose until question 5 is answered.
- No telemetry collection until question 8 is answered.
- The NixOS guest base gets nothing; opinions are for the Ubuntu base.

## 8. Decisions for the owner

1. **How opinions ship.** A: only as recipes in the public docs (a page
   with the fragments, to paste into one's own files); no machine code,
   and the carry brings a Claude user's copy to the machine. B: each
   opinion a Claude Code plugin in a marketplace repose publishes, enabled
   on the laptop and installed on machines by the carry; no machine code,
   Claude Code only, the other five agents get the plugin's MCP servers
   and nothing else, one package per harness to reach them (up to six
   copies of each opinion to write and test), and nothing for a user who
   does not run Claude Code on the laptop. C: a machine-side switch
   (sections 3.2, 3.3); reaches all six agents and dashboard users, costs
   the per-agent doors and their tests.
2. **Where the switch is** (option C). Proposed: account default plus a
   project override, every opinion off until chosen. Should the first
   `repose run` of a new project also offer them once?
3. **Where quiet agents keep state.** `PROGRESS.md` at the checkout's root
   (committed), `.repose/PROGRESS.md` (not committed), or only the board?
4. **Is `quiet` worth building at all**, given Claude Code's Concise
   output style and the carry? The case left is the progress file and a
   shared file name across agents.
5. **The board.** The user's own board, carried, with an optional `board`
   opinion (A, recommended); point at a file board such as beads (B); or
   build a board in repose with a dashboard tab (C)? The card said
   "built-in".
6. **The relay.** A platform service on by default, or an opinion the user
   turns on? (ai-relay's proposal points here for this one question.)
7. **Which agents an opinion must reach before it ships.** All six, or
   Claude Code and Codex first, with the dashboard saying which agents get
   it?
8. **Token counts in production.** Claude Code's OpenTelemetry metrics
   carry, besides the counts: `user.email` (always, when signed in; no
   switch), `organization.id`, `user.account_uuid`, `user.account_id`,
   `session.id`, `terminal.type`, and, on the token and cost metrics,
   `skill.name`, `plugin.name`, `mcp_server.name` and `mcp_tool.name`
   (third-party and user-configured names redacted unless
   `OTEL_LOG_TOOL_DETAILS=1`) ([monitoring](https://code.claude.com/docs/en/monitoring-usage)).
   Collecting it means a collector on the machine that drops every one of
   those attributes and keeps only the token count by type (input, output,
   cache read, cache creation), the cost figure, the model, and repose's
   own project id and the opinion's name; and the privacy policy's list
   would have to name it. Or: no production telemetry, and tokens counted
   only from the transcripts of `e2e-*` eval runs, which repose owns. This
   proposal recommends the second.
9. **The removal rule.** Accept: remove an opinion when it shows no gain
   in pass rate and costs over 10% more tokens, when over half of the
   users who turn it on turn it off, or when a vendor ships it?
10. **The money for measuring.** A suite as in 3.5 is 60 agent runs per
    opinion per run of the suite (5 tasks, 3 runs, 2 arms, 2 agents), plus
    judge calls where a grader needs one, on the owner's model accounts,
    and again at each opinion change or model release. What budget per
    opinion, and whose login runs it? **[The cost per run is not measured
    here; a multi-step task is likely several dollars at list price,
    inferred.]**

The user-visible word ("opinions" is the card's) is fixed once chosen
(CLAUDE.md "Names are fixed"); it is decided with question 1.

## 9. If the owner says yes: the first steps

For option C:

1. Measure each agent's door for a run-time fragment (section 3.3's
   unmeasured rows) against the pinned binaries, and record it as the
   decision that settles the layout.
2. Build `quiet` alone end to end: the switch on the dashboard and in the
   CLI, guestd's `/run/repose/opinions/`, each agent's door, the fragment,
   the eval suite, the public docs page.
3. Run its suite; ship it only with a positive Δ.
4. `board` after `quiet`, measured against the carried server alone.

For option A or B: write the fragments and their suites first, run them
on `e2e-*` machines, and publish only the ones with a positive Δ.
