---
title: Projects and lifecycle
description: Check on projects, stop and start them, take and restore snapshots, destroy and bring back.
section: Using repose
order: 17
---

A project is one machine plus its disk, snapshots, secrets and configuration. The first `repose run` in a checkout creates it. After that, any checkout of the same repository, on any laptop you're logged in on, finds it by its git remote.

To act on a project from elsewhere, name it: `repose attach todo-app`, `repose stop todo-app`, `repose run todo-app`.

## Make one in the browser

Signed in, repose.run opens the dashboard's **Projects** page; the logo shows the home page.

**New project** on the dashboard's **Projects** page, or the `n` key there, offers a name with the text selected. Press Enter or **Create** to make the machine as `repose run` would: `large`, kept until you destroy it. Type over the name to choose your own. An account with no machine opens on this form. When your plan's memory is partly in use, the form starts on the largest size that fits beside your running machines, up to `large`, and the line under the name says how much of the plan is free. When nothing fits, it says so before you press Enter and offers **Stop** for each running machine.

The line under the name shows the size, the agent the machine starts and how long the machine is kept. Click it for **Options**: the [size](/docs/machine), **Agent**, **Remote Control** for Claude Code, **Keep it** for a [temporary](#temporary-machines) machine, **Runs on** if you [own a host](/docs/own-hardware), and **Repository**. A link to `/projects?new` opens the form, and `size` and `name` fill it in: `/projects?new&size=small&name=spike`.

The machine comes up with no checkout, so you work in `/home/dev` until a [`repose sync`](/docs/sync) makes one, and its page says how to reach it. It starts its agent there once it's up: the agent your other machines use, or, on an account with no machine, the one you pick in **Agent** beside the name. **No agent** starts none. To start one later, see [Start one from the dashboard](/docs/agents#start-one-from-the-dashboard).

**Repository** is optional and nothing is cloned: it records the git remote the project is the machine for, so `repose run` in that checkout later finds this machine instead of making a second one for the same repository. Write it as `github.com/you/todo-app` or paste the URL you clone with. While the name is the one offered, the machine takes the repository's name. A temporary machine takes no repository.

## See what's running

```
$ repose ls
PROJECT     SIZE   STATE    UP     AGENTS
todo-app *  large  running  2h14m  claude: working
api         large  running  6h40m  codex: needs input 4h
web         small  stopped  -      -
Plus: 16 of 16 GB running, 41.3 of 250 GB disk, 212 of 500 GB egress
this month
```

`*` marks the project a command run in this folder acts on. AGENTS gives each agent its state and how long it has been waiting ([Agent states](/docs/agents#agent-states)). The last line is your plan ([Pricing](/docs/billing)). [`repose ls`](/docs/cli#repose-ls) has the rest: every column, and the lines that show under the table when something needs you.

[`repose status`](/docs/cli#repose-status-project) shows one project in detail: each agent by its window, the commits sitting on the machine that your laptop hasn't fetched, and what's listening on which port.

```
repose status todo-app
repose status todo-app -f
```

The dashboard's **Projects** page lists the same projects, with **Stop** on a running one's row and **Start** on a stopped one's, and **Recent activity** under the list. It leads with the projects an agent is waiting on or that failed, then the running machines, then the stopped ones, most recently used first, and a stopped row says when it last ran. Past 8 projects the list opens on **Running**: the projects that want you or are up, then the 5 stopped ones used last and a link to all the stopped ones. **Stopped** lists the stopped ones and **All** every project, 25 at a time with **Show all**; a project that failed is listed under **Running**, not **Stopped**. A search box finds a project by name or remote in every state; the filter and the search live in the page's address, so a reload keeps them. The sidebar lists the same running projects and folds the stopped ones into one link. A project's page has seven tabs: **Overview** with its questions, Connect, agents and machine; **Browser**, the machine's own browser, live; **[Triggers](/docs/triggers)**, which start an agent on a webhook or a schedule and show what each run did; **Events**, which filter to agents, errors or the machine; **Usage**; **Snapshots**; and **Config** with its packages and secrets. It lists no listening ports.

## Stop and start

```
$ repose stop todo-app
todo-app has claude (working). Stopping ends it. Stop todo-app?
[y/N] y
Stopping todo-app; 2 commits on main not fetched.
```

A stop ends every process on the machine. It asks first when the machine's last sample showed an agent working or waiting for an answer. Nothing is fetched: the snapshot holds the commits, and `git fetch repose` brings them to your laptop when you want them. The line ends with what stays behind: commits your checkouts haven't fetched, files nobody committed, or both. If the machine stopped answering before any of it could be read, it says that instead. [`repose stop`](/docs/cli#repose-stop-project) has the flags and the exact lines.

The dashboard asks the same question, in the same words, before a Stop that would end an agent's turn, on the project's page and on a row of **Projects**, with **Stop anyway** and **Keep it running**. A machine with no agent mid-turn or waiting on an answer stops on one click.

The command comes back once the stop is under way. The snapshot and the shutdown run on the server, so you can close the laptop. Most of a stop is its snapshot, which grows with what the disk holds; `--no-snapshot`, or unticking **Snapshot on stop** in the dashboard, stops without one. On a temporary machine the box starts unticked, because its snapshots go when it does. A stop that fails after the command returned leaves the project in `error` with the reason and [notifies you](/docs/notifications), and `repose stop` tries again. A stop whose snapshot could not be saved still stops the machine, its disk intact: the project is `stopped`, shows `snapshot_failed:` and the reason, and you are notified; its earlier snapshots are kept. On [your own hardware](/docs/own-hardware#snapshots-stay-on-its-disk) the reason can be that the host's snapshot space is full; the daily deletion of snapshots older than seven days, and of all but a project's newest seven, makes room.

Your plan's memory is given back the moment the project reads `stopping`. The disk is kept, and a stopped project keeps counting toward [your plan's disk](/docs/billing#what-a-plan-means) until `repose rm`. A [webhook route](/docs/webhooks) answers 503 while the machine is stopped, unless it was added with `--start`.

```text
$ repose start todo-app
todo-app is running (large), ready in 9s.
```

Each agent's window opens again with the conversation it was in ([When the machine stops](/docs/run-and-attach#when-the-machine-stops)). `attach`, `run`, `ssh` and `code` start a stopped machine too; during a stop they wait for it to finish, say so if it failed, and start the machine again. `rm`, `resize`, `snapshots create`, a restore and a config change wait the stop out and then do their work.

A start is when a machine takes a [new base](/docs/machine#base-updates): one published while it ran or was stopped boots at its next start, and nothing changes under a running machine.

`repose start` is also the way out of the `error` state: it restarts the machine on its newest configuration. A project in `error` has **Restart** on its own page.

## When a machine's server restarts

Servers restart for maintenance and after faults. A machine whose server restarts comes back as it was: programs, tmux windows and agents carry on where they were. It takes a few minutes, longer on a server with a lot of memory in use, however much your own machine is holding. An attached terminal reconnects itself; connections that were open drop, SSH sessions and forwarded ports included. The machine's clock is set when it comes back. While the server restarts, the machine's memory, [secrets](/docs/secrets) included, is kept as an encrypted image on that server. The image is removed once the machine is back, and after 6 hours either way. A machine on [a Linux box of your own](/docs/own-hardware#when-your-hardware-is-offline) starts fresh after the box restarts, with its disk as it was. A machine on [your own Mac](/docs/own-hardware#restart-your-mac-through-repose-and-your-machines-keep-their-memory) keeps its memory only when you restart the Mac through repose; any other restart of the Mac starts it fresh, with its disk as it was.

A machine that can't come back that way stops instead. Its disk is kept; processes and memory are lost, the agent's turn with them ([When the machine ends without a stop](/docs/run-and-attach#when-the-machine-ends-without-a-stop)). That's what happens if the server loses power or crashes, if there isn't time or room to keep the memory, or if the machine is changed while the server is down.

When the server is back, repose starts each machine that stopped and was running or starting when it went down, three at a time per server, so yours is usually running again within a few minutes. It boots the system the machine was running; a configuration built and waiting for the next start is applied at the one after.

A machine isn't started again when:

- you stopped, removed, restored or resized it while the server was down, or started it yourself since;
- more than 6 hours have passed since it stopped;
- it's [temporary](#temporary-machines) and its time ran out;
- a `repose start` of yours would be refused too: your account is suspended, your plan's memory is taken by the machines already running, or the machine is on hold ([Limits](/docs/limits#what-isnt-allowed)). A failed payment doesn't keep it stopped ([Billing](/docs/billing#if-a-payment-fails));
- its start fails, after one more try when the machine doesn't answer in time.

If any machine stopped, you get one [notification](/docs/notifications) per server restart, with a line for each:

```text
The server running your machines restarted; it was back at 05:46 UTC.
api: running again.
todo-app: running again; its last agent turn was interrupted.
```

A machine that wasn't started gets `not started:`, the reason, and `repose start NAME`. Machines you stopped or removed meanwhile aren't listed. One still waiting 10 minutes after the server came back is listed as `waiting to start`, and there's no second notification when it starts. `repose events` shows `server restarted` on each machine that stopped.

About 90 seconds after the server stops answering, repose marks it as down. From then on `repose run`, `attach`, `start`, `ssh` and `code` wait for it with `Waiting for api's server to come back`, then go on: a machine that was running is there as it was, and a stopped one starts. After 10 minutes they exit 5 with ``api's server has not answered for 10m. `repose status api` shows when it is back.`` In those first 90 seconds a connection to a machine that was running fails with `did not answer ssh`, and `start` says it is running; run the command again.

## Unused machines

A running machine is unused once 24 hours pass with no SSH session, no tmux client and no agent `working` or `running`. A [webhook delivery](/docs/webhooks) is not use either, so a machine that only receives them is announced as unused. The 24 hours run from the last of those, or from the boot if there's been none. An agent finished (`idle`) or waiting on you (`needs input`) doesn't count. The machine people forget is the one whose agent has sat at its prompt since `repose run` started it. An agent `running` counts, since repose can't tell whether it's mid-task. A laptop [herdr](/docs/run-and-attach#herdr-instead-of-tmux) counts too, since it keeps an SSH session open to every machine in its sidebar.

repose never stops an unused machine; it tells you instead, on every `repose ls`:

```
$ repose ls
PROJECT   SIZE   STATE    UP      AGENTS
todo-app  large  running  31h02m  claude: needs input 3h
todo-app: unused for 26h; claude needs input 3h
```

- `repose status` prints the line too, and the dashboard's project list puts `unused` and the time under the state.
- `repose run` and `repose attach` on another project print `Running and unused: todo-app (26h).`, once per unused stretch.
- One [notification](/docs/notifications#what-youll-get) per unused stretch. Use the machine and the next stretch gets its own.

An unused machine's memory still counts against what your plan runs at once, so a start elsewhere can be refused until you stop it ([Memory](/docs/billing#what-a-plan-means)). When the machine hasn't reported for 10 minutes, or its server isn't answering, repose can't tell and says nothing.

## Paused and frozen machines

A running machine nobody is using rests after about 15 minutes of quiet: no SSH session, no tmux or herdr client, every agent finished or waiting on you, and next to no CPU or network. A rest has two steps. First the machine is paused: its cores stop and its memory stays where it is. After an hour paused, it is frozen: its memory is saved to its server's disk, encrypted, and the server takes that memory back. `repose ls`, `repose status` and the dashboard mark it `paused` or `frozen`.

Its state is still `running`, and nothing is ended: every process, open file and socket stays as it was, so [what it holds against your plan](#unused-machines) doesn't change. A frozen machine's saved memory, [secrets](/docs/secrets) included, stays on its server until the machine wakes or you destroy it. A machine stays paused when its server's disk has no room for the save, when its memory would take more than a minute to save, and when it has a [webhook URL](/docs/webhooks), because a sender waits only a few seconds for an answer. A machine on [a Linux machine of your own](/docs/own-hardware) is never frozen, because that host has no key to encrypt its memory with: it stays paused. On [your own Mac](/docs/own-hardware#what-fits-on-a-mac), a machine is frozen after 30 minutes paused, and only while the Mac's screen is unlocked; macOS encrypts the file, and it is kept until the machine wakes or you destroy it.

Anything that reaches the machine wakes it first: `attach`, `run`, `ssh`, `code`, your editor, a forwarded port, the dashboard's **Browser** tab, a [secret](/docs/secrets) you set, a configuration change, a [webhook delivery](/docs/webhooks), a [scheduled job](/docs/machine#scheduled-jobs) on the machine coming due. A paused machine answers that first connection in a second or two. A frozen machine takes longer to wake, because its memory is read back from disk first; the CLI says `Thawing todo-app...` while it waits.

If a frozen machine's memory can't be read back, the machine stops and says so: `its saved memory could not be read back; it starts fresh`. `repose start` starts it with its disk as it was when it was paused. A frozen machine is backed up each night as it is, without waking it, and a destroy doesn't wake it either.

The machine's clock keeps time while it rests, so nothing of yours sees it jump. What a program does see is that time passed with none of its own code running: anything whose deadline fell inside the rest runs at the wake instead, late by the time the machine was away. A [scheduled job](/docs/machine#scheduled-jobs) is the exception, because a job coming due wakes the machine for it.

Connections the machine itself had open to the internet don't survive a long rest. The server drops an outbound connection idle for 30 minutes and the far end can drop one sooner, and the program on the machine sees the connection closed when it next uses it: one that reconnects carries on, one that doesn't has to be restarted. Keep the machine awake for a job that has to hold a connection open.

A machine that offers its Claude Code to the [Claude app](/docs/agents#drive-it-from-the-claude-app) is offline there while it rests, and nothing you do in the app wakes it.

To keep one machine out of this, [keep it awake](/docs/config#keeping-a-machine-awake).

## Snapshots

The disk is snapshotted every night while running, and whenever you stop. Take one yourself before something risky:

```
repose snapshots create
repose snapshots list
```

A snapshot holds the machine's own disk: the home directory with the checkout and logins made on the machine, Docker's data, the services' data, and the list of what you installed with `apt-get`. The system itself comes from the base, so it isn't in the snapshot; a restore onto a newer base installs that list again, as a [base update](/docs/machine#base-updates) does. Secrets are kept in memory, and your [Claude Code login](/docs/agents#log-in) outside the machines, so a snapshot holds neither. Snapshots from the last 7 days are kept, and the newest one always. A machine on [hardware of your own](/docs/own-hardware#snapshots-stay-on-its-disk) keeps its snapshots on that host's disk, so removing the host deletes them.

To put a project back to a snapshot, stop it first:

```
repose stop todo-app
repose snapshots restore todo-app SNAPSHOT_ID
```

The question names the snapshot it would write and whether anything keeps the disk as it is now. The stop's own snapshot does when it's the newest one and the machine hasn't started since, so the restore is itself undoable. After `repose stop --no-snapshot` or `repose resize --size`, whose stop takes none, it says instead that what changed since the newest snapshot is lost for good; a stopped project can still be snapshotted, which is the way back from that. The restore starts the machine on the restored disk and ends with `Restored todo-app; it is running (large).`

Or restore into a new project and leave the original alone:

```
repose snapshots restore SNAPSHOT_ID --as todo-app-old
```

The new project boots with its `shell` window alone; agent windows reopen only in the project they were recorded in.

The project's **Snapshots** tab has **Create snapshot** and, on each snapshot, **Restore…**, which restores over the project or, with **Restore as new**, into a new project that then opens. It shows the newest 8 with **Show all** for the rest. Restoring over the project wants it stopped and asks you to type its name, as **Destroy** does.

A restore checks what it reads against the SHA-256 recorded when the snapshot was taken. If they differ it stops with `snapshot checksum mismatch` and deletes the disk it was writing, so nothing boots on it. A snapshot taken before 2026-10-03 has no digest and restores unchecked.

A restore over a project destroys the old disk before writing the new one, so one that fails leaves the project in `error` with nothing to boot, and `repose start` refuses with `todo-app has no usable volume because the restore into it did not finish`. `repose stop todo-app` and restore over it again, or restore into a new project with `--as NAME`; `repose rm` removes it.

## Destroy and restore

```
$ repose rm todo-app
Destroy todo-app? A final snapshot is kept for 30 days. [y/N] y
Destroying todo-app.
```

`repose rm` deletes the machine and its disk. The command returns once the destroy is under way; the project reads `destroying` until it's gone.

A machine whose host is gone (your own host removed, or a server repose has marked lost) is destroyed at once, without the host, and a `repose rm` that failed while the host was not answering finishes on its own once the host is marked gone. No final snapshot is taken. A snapshot your own host kept goes with that host, and `repose ls --destroyed` shows it as `gone with removed host NAME`. A snapshot repose stored is kept, as for any destroy.

Within 30 days, bring it back, running, with its size, its configuration and its git remote, so your checkout finds it again:

```
repose ls --destroyed
repose restore todo-app
```

A destroy also removes the project's [webhook routes](/docs/webhooks), and their URLs answer 410 for 30 days. A restore does not bring them back: add them again and paste the new URLs into the providers.

`--as NEW-NAME` restores under another name. A restore started while the destroy is still running waits for its final snapshot. If a live project holds the name, the restore asks you for another. A live project holding the git remote keeps it, and the restored one is reached by name.

The dashboard's project list has the same under **Recently destroyed**, with the date each can be restored until, and **Show more** for the rest.

### Start over with a fresh machine

Destroy the machine, then run again in your checkout:

```
$ repose rm -y
Destroying todo-app. Its final snapshot is kept until 2026-11-07.
$ repose run
✓ Destroyed the old todo-app  14s
✓ Created todo-app (large)  6.0s
...
```

A machine on [hardware of your own](/docs/own-hardware) that you have removed keeps no final snapshot, and the line says `Destroying todo-app.` with nothing about one: the disk was on that machine and went with it, so there is nothing left to snapshot. The destroy finishes without the host.

The name stays taken until the destroy finishes, so a `repose run` started meanwhile waits for it (`Waiting for the old todo-app to finish destroying`) and then creates a new project with the same name. It waits the same way for a project being destroyed that holds the name it wants but isn't this checkout's, instead of creating `todo-app-2`. `repose rm --wait && repose run` does the same in one line. The old machine's final snapshot is kept, and `repose ls --destroyed` still lists it, as `todo-app (name in use)`. If the destroy fails, the project lands in `error` and `repose run` creates nothing; `repose rm` tries again.

## A second machine for the same repository

One repository can have several machines, one per name:

```
repose run todo-app-experiment
```

It gets your checkout, with its whole history and uncommitted work, like any first sync. Commands in the checkout still mean the original.

`repose run NAME` always means the project with that name: if it exists, `run` uses it, and if not, `run` creates it. A name that belongs to another repository's project is refused, so one repository is never synced into another's machine.

Your checkout's `repose` remote stays pointed at the original, and the run adds a remote named after the second machine, so its work comes back with:

```
git fetch todo-app-experiment
```

`repose rm todo-app-experiment` removes that remote; branches you fetched from it stay.

In a folder with no git remote, such as `~/Downloads/job search`, a plain `repose run` makes a machine named after the folder, and `repose run boxd` makes `boxd` there, or uses it if you have one. A later plain `repose run` in that folder uses the machine last made there, and says which: `Using boxd, the machine last made in this folder.` A folder that has no machine yet takes the one you sync into with `repose sync PROJECT`. `repose rm` forgets every folder that used the machine. `Ctrl-C` between a machine being created and the attach leaves the machine on your account without tying the folder to it, and names it: ``Interrupted. job-search was created and stays on your account; `repose rm job-search` removes it.``

### From your home folder

Your home folder, and every folder above it, belongs to no machine. There, `repose run NAME` creates NAME or uses it, starting it if it is stopped, and syncs nothing; `repose attach NAME` starts it too:

```
$ cd ~
$ repose run scratch -p "try the new API"
$ repose run notes
$ repose attach notes
$ repose run --temp
```

A plain `repose run` there stops with ``Your home folder is not a project. cd into one, or run `repose run NAME` or `repose run --temp`.`` Other commands need the machine's name there. `repose sync` and `run --on` stop with an error. A home folder that is a git repository, such as a dotfiles repository, is never synced and gets no `repose` git remote.

## Temporary machines

`--temp` makes a new machine that is destroyed after 24 hours, with no snapshot: It syncs your checkout, logins and Claude config like any machine, and installs none of [your laptop's tools](/docs/machine#your-laptops-tools-come-along) or Claude plugins.

```
$ cd ~/code/todo-app
$ repose run --temp
✓ Created tmp-k3f9 (large, temporary until Sep 29 14:02)  6.0s
Synced: 2 modified, 1 untracked (48 new commits)  0.4s
Ready in 7.2s.
tmp-k3f9 is temporary: destroyed in 24h.

$ cd ~/Downloads
$ repose run --temp spike
✓ Created spike (large, temporary until Sep 29 14:05)  6.0s
Not a git repository, so nothing was synced.
```

- `--temp` always makes a new machine, named `tmp-` and four characters unless you name it (`repose run --temp spike`). It never uses the checkout's project, and can't be combined with `--project`. Running it twice makes two machines.
- `--temp 3h` or `--temp 90m` gives it a shorter life, from 10 minutes to 24 hours (`1d` is 24 hours). It's counted from when the machine was made. A word after `--temp` that is a number and a unit is its duration wherever it stands, so `repose run spike --temp 3h` works. A word that isn't a duration is the project's name, so `repose run --temp 2x` makes a temporary project called `2x`. A duration spelled with a word is refused instead, so `--temp 3hr` exits 2 and names `3h`.
- In a checkout it syncs as usual, uncommitted work included. In a directory that isn't a git repository it makes an empty machine. The checkout gets no `repose` git remote; fetch an agent's work with `git fetch tmp-k3f9.repose:~/todo-app BRANCH`, where `todo-app` is your checkout folder's name (the run prints it as `Checkout: ~/todo-app on the machine`).
- `run` and `attach` say how long it has left: `tmp-k3f9 is temporary: destroyed in 5h.` `repose ls` shows it in a [`LEFT` column](/docs/cli#repose-ls); `repose status` says `temporary: destroyed in 5h`. The dashboard shows it as temporary.
- [**New project**](#make-one-in-the-browser) makes one too: **Keep it**, under **Options**, holds 1, 4, 12 and 24 hours. There is nothing to sync from a browser, so that machine starts empty.
- If you're attached, or an agent is working, when the time runs out, the machine waits until nobody is attached and no agent is working, checking each minute, for up to a day. An agent sitting at its prompt doesn't count as working. On herdr only a working agent holds it.
- You get a [notification](/docs/notifications) an hour before the end (for a machine made with more than an hour), and another when it's destroyed.
- On tmux, exiting the last window of its session destroys it at once: `tmp-k3f9 is temporary and its session has ended; destroying it.` Detaching (`Ctrl-b` `d`) doesn't. Before the destroy the CLI checks the machine's checkout, and keeps the machine until its time runs out when it holds work your laptop doesn't: changed or new files beyond what the sync wrote, in the checkout or one of its worktrees, or commits on any branch that are neither what the sync sent nor pushed. It says `tmp-k3f9 has 2 commits and 1 changed file your laptop does not; it stays until 14:02.` If the check can't run, the machine stays too. With `REPOSE_NO_INPUT_PROXY=1`, the CLI can't see the session end, and the machine waits for its time to run out.
- On herdr, closing its tabs doesn't destroy it. It goes when its time runs out.
- `repose rm` on it asks `tmp-k3f9 is temporary: destroying it keeps no snapshot and it cannot be restored. Destroy tmp-k3f9?` A temporary machine never appears in `repose ls --destroyed` and can't be restored. The dashboard's **Destroy** says the same for a temporary machine, in place of its usual line about the last snapshot being kept 30 days. Its **Snapshots** tab says each snapshot goes with the machine, and when.

To keep one after all:

```
$ repose keep tmp-k3f9
tmp-k3f9 is no longer temporary.
```

It's then a normal project, and its snapshots stop expiring with it. The dashboard has **Keep** beside **Expires** in the project's Details, which does the same thing. To give it more time and keep it temporary, add a duration, from `10m` to `24h`, counted from now:

```
$ repose keep tmp-k3f9 3h
tmp-k3f9 is temporary until Sep 29 17:02.
```

## Logs and events

```
repose logs               # what a boot that failed printed
repose logs --kind build  # the last configuration build
repose logs --kind ops    # every operation, and how it ended
repose events             # agent and project events, last 24 hours
```

Your applications' output isn't collected; it stays on the machine.

## States

| State                     | Meaning                                                                                     |
| ------------------------- | ------------------------------------------------------------------------------------------- |
| `creating`, `building`    | A new project's configuration and disk are being made.                                      |
| `starting`                | Booting.                                                                                    |
| `running`                 | On. A running machine nobody is using may also be [paused or frozen](#paused-and-frozen-machines). |
| `stopping`, `stopped`     | Shutting down, or off with the disk kept.                                                   |
| `restoring`               | A snapshot is being written to the disk. |
| `destroying`, `destroyed` | Being deleted, or gone ([Destroy and restore](#destroy-and-restore)).                       |
| `error`                   | Something failed. `repose status` says what ([Stop and start](#stop-and-start)).            |
