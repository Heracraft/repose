---
title: Goals
search_title: Track multi-step coding agent tasks with Goals
description: Give an agent a goal in Workspace. It runs the threads, and you see where each step stands and what waits on you.
section: Using repose
order: 12.3
---

Give an agent a goal in [Workspace](/docs/workspace) and it leads the work: it writes the steps, starts threads for the big ones, and reports where each one stands. You see what waits on you without opening a thread.

## Start a goal

Pick **New goal** from `+` in the rail's **Goals** section, a machine's menu, `…`, `⌘K`, or `/new-goal` in the composer. With multiple machines, pick **Machine** at the top (frozen and paused machines wake on start). Write what should get done and press **Start**.

Paste screenshots or drop files onto the prompt field. Open **+ Add context** to attach installed skills, repo files, prior threads, standing instructions shared with every worker, or an optional goal name.

**Lead** runs the goal and skips agents that reached a usage limit when another healthy agent is installed.

**Workers** defaults to **Any available**. The lead reads a live roster of installed harnesses, model tiers, effort ranges, and quota limits, then picks the model and effort for each step.

Pick one or more family or model tags (such as **Gemini (Antigravity)**, **Claude (Antigravity)**, and **Pi**) to guide which harnesses the lead mixes, or lock all workers to one model. Update the prompt, context, or worker pool at any time under **Edit goal**.

You get a row in the rail's **Goals** section, and the goal opens in the middle of the window. Every thread the lead starts joins the goal and inherits its context. An agent never changes your words; edit them with **Edit goal**.

To hand a goal to a thread you have, pick **Give it a goal** in its menu. **Give this group a goal** starts one inside a group.

Claude and Codex have a `/goal` command of their own. It keeps one agent going in its thread, with no steps, workers or page.

## Where a goal stands

A goal has one state across the rail, its page and the list of goals:

| State | You read it when |
|---|---|
| **Waiting on you** | a thread asks you something or needs an approval; **Paused, waiting on you** when paused too |
| **Finished** | the lead says every step is done |
| **Closed at 2/7** | you marked its threads done with steps open |
| **Draining, 2 turns finishing** | you paused it while turns are still finishing; pick **Stop now** to cancel them |
| **Paused** | you paused it and no turns run |
| **Held at 80%** | its threads wait because you keep part of a limit |
| **Working** | a thread runs; **Working · Wave 1/2** while a wave barrier collects parallel workers |
| **Stopped on an error** | nothing runs and a thread's last turn failed |
| **1 step blocked** | nothing runs and a step is blocked; its row says why |
| **Stalled** | steps are open and no thread runs. **Wake lead** checks live leases and wakes the lead only when nothing is active |

Each goal row in the rail shows its status mark and done count (`3/7`). Click anywhere on the row, or press `Enter`, to open the goal.

- The top bar holds the goal's state, lead model, **Overview / Log**, and one lifecycle action (**Pause** with **Drain** or **Stop all now**, **Resume**, **Wake lead**, or **Mark all done**).
- **Overview** shows the title, outcome summary, primary link button, and disclosures for **All changes**, **Context** (with live **Guardrails**), **Prompt**, and **Completion notes**, followed by **Waiting on you**, **Steps**, **Checks**, and **Decided**.
- **Log** shows the lead's transcript under the same bar. Workspace syncs each goal's view, folds, and decision filter across devices.
- **Waiting on you** lists approvals and questions from goal threads in place. Unfinished drafts stay intact across thread switches.
- **Steps** uses single-line rows with an expand chevron for notes and an inline model tag when a worker differs from the lead. Click a step or worker to open it in a split pane; double-click for full-screen. Click proofs to open commits, files, or previews inside Workspace.
- **Checks** lists daemon-run verification commands (`pass` or `fail`, exit code, duration, summary) with **Re-run**.
- **Decided** lists lead choices and your answers under **Steps** with **All**, **You**, or **Agent** filters.

Write to the lead below to ask a question or expand the goal. The latest reply sits in a dismissible strip above the field. The lead answers while paused too.

A done step requires proof: a commit, PR, URL, changed file, or `verified:`, `report:`, or `decision:`. **All changes** opens a diff pane with **Unified / Split** views. **Goals** lists every goal with attention items first and finished last.

## Guardrails and lead handoff

Set guardrails when starting a goal, in **Edit goal**, or live inside **Context**:

- **Block personal Chrome bridge**: keeps agents off your laptop Chrome bridge (`REPOSE_DISABLE_BROWSER_BRIDGE=1`).
- **Block git push**: blocks `git push` across the goal while keeping local commits working.
- **Isolated worktrees only**: requires isolated git worktrees for write-capable workers on spawn.
- **Base branch**: sets the default base branch for new worker worktrees.

Pick **Reset lead context** from `…` (or `repose-workspace goal handoff`) to clear context bloat without losing history. The daemon resets the lead's session and hydrates its next turn from a Blackboard of the goal, guardrails, steps, checks, and decisions.

## Pause, stop, and resume

Press **Pause** to drain: new agent work queues while active turns finish (**Draining**). Open the caret beside **Pause** and pick **Stop all now** (or **Stop now** while draining) to cancel every running turn and check at once.

Your messages still run while paused. **Resume** starts waiting threads one after another. Stopping the lead pauses its goal.

## When you are away

With [notifications](/docs/notifications) on, a goal alerts you when it asks something, finishes, or stalls with steps open. You get nothing for ordinary turns.

The lead is asked once to go on when nothing runs and steps are open. After a machine restart, unpaused goals resume on their own.

## Keep part of your limit for yourself

Beside the list of goals, **Keep for me** takes **Off**, **10%**, **20%** or **30%**. With **20%**, goals hold new turns once an account hits 80% and show **Held at 80%** with the reset time.

Your own messages still run in that last part. You set this once per machine.

## Finish or remove a goal

When the last step has proof, the lead finishes the goal. Worker threads stay indented under the goal in the rail until you archive it with **Mark all done**, and optional completion notes sit folded under **Completion notes**.

Ask a finished goal's lead a follow-up question without wiping its finished state, or write a new request to append steps and reopen the goal.

**Mark all done** settles its threads and moves the goal to **Finished**. With steps open the goal reads **Closed** until you pick **Reopen** from its menu or bottom bar.

**Remove goal** deletes the goal and keeps its threads. Waiting messages stay in their threads for you to remove.
