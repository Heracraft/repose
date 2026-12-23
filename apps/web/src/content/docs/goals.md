---
title: Goals
description: Give an agent a goal in Workspace. It runs the threads, and you see where each step stands and what waits on you.
section: Using repose
order: 12.3
---

Give an agent a goal in [Workspace](/docs/workspace) and it leads the work: it writes the steps, starts threads for the big ones, and reports where each one stands. You see what waits on you without opening a thread.

## Start a goal

Pick **New goal** from the `…` menu at the top of the rail or from `⌘K`, or type `/new-goal` in the composer. Write what should get done in your own words and press **Start**. **Lead** is the agent that runs the goal; the goal's page calls it by its name, such as Claude.

**Workers** says who does the work. Leave it at **Same as the lead**, or pick another model, or another agent: Claude can lead while Gemini writes the code. The lead cannot replace your pick. You change it for new workers under **Edit goal**.

You get a group in the rail, and the goal opens in the middle of the window. Until the lead has written its steps you watch it work there. Every thread the lead starts joins the group. An agent never changes the words you wrote; you edit them with **Edit goal**.

To hand a goal to a thread you have, pick **Give it a goal** in its menu. **Give this group a goal** in a group's menu starts one inside that group.

Claude and Codex have a `/goal` command of their own. It keeps one agent going in its thread, with no steps, workers or page.

## Where a goal stands

A goal has one state, and you read the same word on its group, on its page and in the list of goals:

| State | You read it when |
|---|---|
| **Waiting on you** | a thread asks you something or needs an approval; **Paused, waiting on you** when you also paused it |
| **Finished** | the lead says every step is done |
| **Closed at 2/7** | you marked its threads done with steps open |
| **Paused** | you paused it |
| **Held at 80%** | its threads wait because you keep part of a limit |
| **Working** | a thread runs; **Working, 1 step blocked** when the lead marked a step blocked |
| **Stopped on an error** | nothing runs and a thread's last turn failed |
| **1 step blocked** | nothing runs and a step is blocked; its row says why |
| **Nothing is running** | steps are open and no thread runs. **Continue** tells the lead to go on |

The group's row also counts the steps done, as `3/7`. Workers with nothing going on share one row, such as **5 more**.

Click the group's name to open the goal. You land on the same page from search, a link or a notification that names the lead.

- The state stands at the top. Under it you read your goal, and the lead's own line on where it stands, with its age. A long goal folds, and **Show** opens it. Beside the state you open what the lead has to show you, such as the page it built or its pull request. A page your machine serves opens in Preview.
- **Waiting on you** lists the approvals and questions from the goal's threads, each with the worker that asks. You answer them there.
- **Steps** shows each step, its state and what its thread is doing. A done step says what you got from it, in the lead's words, and **2 done since you looked** counts the new ones. Click a step to see its thread and its proof. In a worker's thread, on a wide window, the goal's steps stay beside it; on a narrow one you read the goal's name and state above it. Click the name to go back.
- **Decided** lists what the lead chose without asking you, and why. An answer you gave is kept there as yours, with its question. When you dismiss a question, you leave the choice to the agent, and it reads that as no answer, not as a yes. **New since you looked** marks the ones you have not seen.

You write to the lead in the field at the bottom, and you read what you wrote and the lead's answer above it. The lead answers while the goal is paused too.

**Log**, beside the state, shows everything the lead did. The same button takes you back.

A done step carries proof: a commit, a pull request, a link or a file. You open a commit (**Changes**) or a file on the right, beside the goal; a pull request or a link opens in your browser.

The lead cannot mark a step done without proof you can open, or call the goal finished while a step is open. To read the code, open **All changes** in the `…` menu.

**Goals** in the header lists every goal with its state and its count, finished ones last. On a phone that list is **All goals** in the `…` menu, and the row at the top of a goal's group opens the goal.

## Pause and resume

Press **Pause** and the goal starts nothing: no new thread, and no next turn by one of its agents. Turns that run at that moment finish. A report a worker sent the lead waits above the field on the goal's page, under the worker's name.

A message you type runs while the goal is paused. **Resume** starts the waiting threads one after another.

Stop the lead and you pause the goal; **Resume** sends the lead on.

## When you are away

With [notifications](/docs/notifications) on, you hear from a goal when it asks you something, when it finishes, and when it stops with steps open. You get nothing for each turn its agents take.

The lead is asked once to go on when nothing runs and steps are open. After your machine restarts, a goal goes on by itself unless you paused it.

## Keep part of your limit for yourself

Beside the list of goals, **Keep for me** takes **Off**, **10%**, **20%** or **30%**. With **20%**, your goals start nothing new on an agent's account once it has used 80% of a limit. The goal reads **Held at 80%** with the time the limit resets, and **Change** beside it opens the same control.

Your own messages run in that last part, in a goal's thread too. You set this once for each machine. An agent that reports no percentage is never held back.

## Finish or remove a goal

When the last step has its proof, the lead says the goal is finished, and you read what it **Tested** and what it **Left out** above the steps.

**Mark all done** settles its threads, and the group leaves the rail; **Goals** keeps it under **Finished**. With steps open the goal reads **Closed**, until you pick **Reopen** in its menu. A message you send a finished goal's lead opens it again.

**Remove goal** deletes the goal and keeps its threads and its group. Messages that waited at a pause stay in their threads for you to remove.
