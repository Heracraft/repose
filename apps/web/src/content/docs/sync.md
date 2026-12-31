---
title: Sync
search_title: Send uncommitted work to a remote coding agent
description: Your checkout goes to the machine as it is, uncommitted work included, and the agent's commits come back with git fetch.
section: Using repose
order: 11
---

The first `repose run` copies your checkout to the machine as it is: commits, uncommitted changes, untracked files and `.env` files. Later work goes up with `repose sync`. The agent's commits come back with `git fetch repose`.

Your code goes over SSH, straight to the machine. [repose never gets a copy](/docs/secrets#what-repose-stores).

## Where the checkout is

In the machine's home directory, under your folder's name: `~/todo-app`. The first sync prints it:

```text
Checkout: ~/todo-app on the machine
```

## What travels

- **Commits** on your current branch, pushed or not. Private repositories need no setup on the machine.
- **Uncommitted changes** to tracked files.
- **Untracked files** that git isn't ignoring.
- **`.env` files**, up to 1 MB each, anywhere in the checkout. [Turn them off](/docs/secrets#choose-what-is-copied) to keep them on your laptop.

Uploads past 1 MB or 1 second show a progress bar (`-v` adds size and commits) and resume if the connection drops or you cancel. On a large first sync from your laptop, repose sends the tip first and uploads older history in the background.

## What doesn't

- Other gitignored files: build output, caches, local databases.
- Dependency folders such as `node_modules` and `.venv`. Install dependencies on the machine.
- Untracked files over 100 MB each, or past 500 MB in one sync.

`sync.exclude` in [config.toml](/docs/cli#config-toml) leaves out more.

### Submodules

- Submodules you have checked out travel with the checkout.
- Git LFS files arrive as pointers. Run `git lfs pull` on the machine.

## Sending later work

```
$ repose sync
```

`repose run` doesn't sync an existing checkout. It tells you when your laptop has work the machine doesn't:

```text
Not synced: your laptop has work the machine doesn't (3 modified,
1 untracked, 2 commits). `repose sync` sends it.
```

## When the machine has changes of its own

A sync writes only the files your new work touches. The machine's changes to other files stay.

When both sides changed the same file since the last sync, the sync stops and asks which copy to keep. The other copy goes to the machine's git stash. Files your last sync from this checkout wrote count as yours, even after the agent commits them.

repose tells checkouts apart by a random id it keeps in `.git/repose-laptop-id`.

### When the agent has committed

The agent's commits stay on their branch. A sync puts your new work on top of them, and merges your new commits into that branch.

If you left a file alone since the last sync and the agent committed a change to it, the machine keeps the agent's version, and the sync names the file. `git fetch repose` brings it to your laptop.

When a commit of the agent's changed a file you changed too since the last sync, the sync stops and names the file. Commit or stash your changes, merge the agent's work on your laptop, then sync again:

```
$ git fetch repose
$ git merge repose/main
$ repose sync
```

## Getting work back

Your checkout gets a git remote named `repose`. Once the agent has committed:

```
$ git fetch repose
$ git log --oneline main..repose/main
```

- Nothing goes through GitHub, and the agent doesn't need to push.
- Only commits travel. Ask the agent to commit what it changed.
- The remote is fetch-only. Send your work with `repose sync`.

### Pushing from the machine

The machine's checkout has an `origin`: your project's remote, over HTTPS. A second machine for the same repository gets one too. `git push` there uses [the machine's GitHub credentials](/docs/secrets#what-the-machines-use-for-github).

### Single files

For a file that shouldn't go through git, use [`repose cp`](/docs/cli#repose-cp-src-dst). A path after `:` is on the machine:

```
$ repose cp :logs/app.log .
```

## Repositories the sync can't handle

The checkout needs at least one commit and its whole history:

- No commits yet: `git add -A && git commit -m init`
- A shallow clone: `git fetch --unshallow`

In a folder that isn't a git repository, `repose run` offers to make it one and commit it, with a `.gitignore` that leaves out keys and `node_modules`. If you answer no, `repose run` makes nothing; `repose run --no-sync` makes an empty machine.
