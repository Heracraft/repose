# Agent integration batch: customer review, pass 1 (2026-11-30)

Program branch `agent-int` at a2d593d2 (ENG-295 batch plus ENG-297). Three reviewers, one surface each:
rv-cli (the commands), rv-web (the dashboard), rv-guest (the machine as its agents and user meet it).
Each reviewer's own report is kept beside its evidence: `/mnt/nixstore/sharing/rv-cli/report.md`,
`/mnt/nixstore/sharing/rv-web/report.md`, `/mnt/nixstore/sharing/rv-guest/report.md` (each filed by the
mini-conductor from the reviewer's final message, because the harness refused the reviewers' own writes).
This page merges them; every finding names whose measurement it is.

## What would make a user scream

1. **P1. A message to a freshly started Gemini CLI, Antigravity CLI, opencode or pi never arrives** (rv-guest P1-1).
   Those agents read `running` until their first prompt, so `repose say`, the Messages box and the relay all answer
   "waiting" and nothing is typed (400 s of reads). A waiting say then blocks every other sender.
2. **P1. Say at Claude Code's API key question answers "No" and saves the user's key as rejected** (rv-guest P1-3).
   Refused for the first 2 minutes, then typed: the Enter takes the default, the message is lost, the dashboard says delivered.
3. **P1. `agent_wait` misses the answer when the other agent was idle** (rv-guest P1-2, measured at a2d593d2, 2 of 2).
   The cause the relay critic found in pass 4 (the target's prompt hook arrives before the arm) is fixed in ai-relay
   8b226cf7, which is after the reviewed sha; re-measured in pass 2.
4. **P2. Codex at its sign-in screen: the message is "delivered" and starts a ChatGPT sign-in** (rv-guest P2-1).
5. **P2. A resent say after a guestd restart is typed a second time** (rv-guest P2-4): an instruction runs twice.
6. **P2. Claude Code's trust dialog still shows in every git repository under the home** (rv-guest P2-3); the docs and
   I-1782 say it does not. Say refuses it, so no message is lost; the dialog's default is "No, exit".
7. **P2. agy and Gemini first-run screens get "waiting", never the attach sentence** (rv-guest P2-2; follows from 1).
8. **P2. Two Claude Desktop sessions on one machine look the same everywhere on the dashboard** (rv-web P2-1).
9. **P2. The New project form offers Antigravity CLI where new machines run NixOS**, and the refusal speaks of "this
   machine" and reddens the Name field (rv-web P2-2); the api stores `agent_default: agy` on a NixOS project (rv-cli P3-1, rv-web P3-6).
10. **P2. A dialog refusal on the dashboard sends the user to a CLI command** shown as red prose with no copy (rv-web P2-3).
11. **P2. `repose relay` and the Config row said "on" for a NixOS machine, and "off" while the running machine still
    relayed** (rv-cli P2-1, P2-2). Fixed in ai-relay 16e7de53 (409 `no_relay`; the switch now reaches a running machine
    at once), after the reviewed sha; re-checked in pass 2.

P3s (21) are in each reviewer's report; each is assigned below.

## What is right, measured

- One machine guide reaches all six agents, and each agent reads the project and user files the docs say (rv-guest).
- `repose-agent-setup` keeps a user's own settings and is idempotent; the agy plugin is complete (rv-guest).
- The relay works end to end without a sign-in when the target is busy: `turn_ended` in 26.9 s (rv-guest).
- `repose say` sends, refuses and exits as documented; `repose relay` show/on/off/scopes work (rv-cli).
- The Messages box keeps the typed text on every refusal; the relay row, Start agent per base, the trigger form and the
  question hold (2m to 5m in 2.5 s) work at 1440 and 390 in both schemes; all 198 docs links on the changed pages resolve (rv-web).

## Assignments for pass 2

| Finding | Builder |
|---|---|
| rv-guest P1-1, P1-3, P2-1, P2-2, P2-3, P2-4; rv-cli P3-4, P3-5, P3-6, P3-10 | ai-say |
| rv-guest P1-2 re-measure on 8b226cf7; rv-web P3-1, P3-4 | ai-relay |
| rv-cli P3-1, P3-2, P3-3, P3-9; rv-web P2-2, P3-5, P3-6, P3-8; rv-guest P3-1, P3-2 | ai-agy |
| rv-web P2-1, P2-3, P3-2, P3-3, P3-7 | ai-web (new) |
| rv-guest P3-3, P3-4 | ai-registry |
| rv-cli P3-8 | ai-design1 |
| rv-web "text shows through the header at 390" (outside the batch) | board card, Open |

## Method

Reviewers worked from a fixed sha in their own worktrees, under the batch's rules (heavy work through the batch's
two lock slots, no host /dev binds, no sign-in, no e2e machine: none has this code). rv-guest built the Ubuntu root
from the sha and ran it as containers with recording model endpoints; rv-cli ran the CLI against the fake api with an
ssh stub into a container; rv-web drove the dashboard against the fake api with Playwright at 1x, 1440 and 390, both
schemes. Not run by anyone: a booted guest, any signed-in agent, a Claude Desktop session, Remote Control, herdr, a
real api or hostd, a Mac. The rules that bit: "declare what you could not run" (each list), "check a timing window
twice" (P1-1 read every 10 s for 200 s and 400 s; P1-2 2 of 2), "do not rank from the only state you could reach"
(rv-web P2-2 depends on production's default runtime, which no reviewer could read).
