---
title: Goals
description: Give an agent a goal in Workspace. It runs the threads, and you see where each step stands and what waits on you.
section: Using repose
order: 12.3
---

Give an agent a goal in [Workspace](/docs/workspace) and it leads the work: it writes the steps, starts threads for the big ones, and reports where each one stands. You see what waits on you without opening a thread.

## Start a goal

Pick **New goal** from `+` in the rail's **Goals** section, from `…` at the top of the rail, from `⌘K`, or type `/new-goal` in the composer. Write what should get done and press **Start**.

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
| **Paused** | you paused it |
| **Held at 80%** | its threads wait because you keep part of a limit |
| **Working** | a thread runs; **Working, 1 step blocked** when a step is blocked |
| **Stopped on an error** | nothing runs and a thread's last turn failed |
| **1 step blocked** | nothing runs and a step is blocked; its row says why |
| **Nothing is running** | steps are open and no thread runs. **Continue** tells the lead to go on |

Each goal row in the rail shows its status mark and done count (`3/7`) in both **By machine** and **Groups** modes. Click anywhere on the row, or press `Enter`, to open the goal.

- A single top bar holds the goal's state, lead model, the **Overview / Log** switch, and the lifecycle action (**Pause**, **Resume**, **Continue**, or **Mark all done**).
- **Overview** opens with the goal's title, outcome summary, a single link button (with a dropdown when the lead gives several links), and quiet disclosures for **All changes**, **Context**, **Prompt**, and **Completion notes**, followed by **Waiting on you** cards, **Steps**, and **Decided**.
- **Log** shows the lead's transcript under the same bar. Workspace syncs each goal's **Overview** or **Log** view, fold states, and decision filter across devices.
- **Waiting on you** lists approvals and questions from the goal's threads under each agent's name. Answer in place; unfinished drafts stay intact when you visit another thread.
- **Steps** uses one single-line row layout across active and completed steps, with an expand chevron for notes and an inline model tag when a worker uses a different model from the lead. Single-click a step or nested worker thread to open the live thread and composer in a 50/50 split beside the goal; double-click to open it full-screen. Click inline proofs to open commits, files, or localhost previews inside Workspace (`⌘/Ctrl+click` or the dropdown `↗` opens a new window). Drag to copy text without navigating.
- **Decided** lists what the lead chose without asking, plus answers you gave, under **Steps** with **All**, **You**, or **Agent** filters. Dismissing a question tells the agent no answer is not a yes.

Write to the lead in the field at the bottom to ask a question or add more work to the goal. The latest exchange sits in a slim expandable and dismissible strip above it with **View in Log**. The lead answers while paused too.

A done step carries proof: a commit, PR, link, changed file, or a read-only verification note (`verified:`, `report:`, or `decision:`). Commits and files open beside the goal; merged worker commits keep opening after worktree cleanup.

The lead cannot mark a step done without proof or finish with steps open. For goals with code commits, **All changes** opens a syntax-highlighted diff pane with **Unified / Split** views, line wrap, and collapsible file cards.

**Goals** in the header and rail lists every goal with attention items first, finished last, and a **New goal** button. On a phone that list is **All goals** in `…`.

## Pause and resume

Press **Pause** and the goal starts nothing new. Turns running at that moment finish, and waiting worker reports queue above the field.

Your own messages run while paused. **Resume** starts waiting threads one after another. Stopping the lead pauses its goal.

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
