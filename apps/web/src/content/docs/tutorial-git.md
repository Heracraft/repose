---
title: Git with repose
search_title: Get a remote agent's commits back with git fetch
description: Your checkout goes up as it is, uncommitted work included. The agent's commits come back with git fetch.
section: Tutorials
order: 20
---

The agent works in a copy of your checkout on the machine. Your side goes up with `repose sync`, which the first `repose run` does for you. The agent's commits come back with `git fetch`.

## Start with something small

```
mkdir hello && cd hello && git init -q
echo '# hello' > README.md && git add -A && git commit -qm init
repose run
```

You land in `~/hello` on the machine. Detach with `Ctrl-b` `d`.

## What went up

Your checkout as it is: the current branch with unpushed commits, uncommitted changes, untracked files and gitignored `.env` files. Build output and other gitignored files stay behind ([Sync](/docs/sync)).

Change something on the laptop, then send it:

```
echo 'hello from the laptop' > note.txt
repose sync
```

## What comes back

Give the agent something to commit:

```
repose run -p "add an MIT LICENSE file and commit it"
```

Detach, then fetch. `repose run` added a git remote called `repose` that points at the machine:

```
git fetch repose
git log --oneline main..repose/main
git merge repose/main
```

Only commits travel this way. A single file comes over with [`repose cp`](/docs/sync#single-files).

## When both sides changed

If you and the agent changed the same file, `repose sync` stops rather than overwrite the agent's edit, and names the file. If the agent left its edit uncommitted, `repose sync --stash-machine` moves the machine's changes to its git stash first.

If the agent committed it, commit or stash your changes, run `git fetch repose && git merge repose/main`, then sync again.

Ask agents to commit, so you can merge their work with git.

## Agents on their own branches

```
repose run --worktree -p "try another parser approach"
git fetch repose
git merge repose/worktree-1
```

[`--worktree`](/docs/run-and-attach#several-agents-separate-trees) gives the agent its own branch, which arrives on your laptop as `repose/worktree-1`.

## Pushing from the machine

[The machine pushes to GitHub](/docs/sync#pushing-from-the-machine) with your laptop's `gh` login, so an agent can open a pull request.

## Clean up

```
repose rm hello
```

This removes the machine and the `repose` remote.
