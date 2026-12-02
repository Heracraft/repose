# Working in this repo

repose is a multi-tenant service that gives each project a persistent NixOS
microVM on a shared host where coding agents keep running after the laptop
closes. The design is in `docs/DESIGN.md`; every settled decision and why is in
`docs/DECISIONS.md`; the component map is `docs/ARCHITECTURE.md`; the order of
work and its gates are `docs/MILESTONES.md`; the parallel split is
`docs/workstreams/`; contracts between components are `docs/interfaces/`;
user-visible behaviour is `docs/features/`; the global definition of done is
`docs/CHECKLIST.md`. Read `docs/README.md` first, then the doc for what you are
touching. For decisions, read `docs/DECISIONS-INDEX.md` first; open
`docs/DECISIONS.md` at the entries you need. The code follows the docs, not
the other way round.

## The nix work is for remote environments

Never run a direct install of anything from `nix/` on this
machine. Host, edge and guest configurations are built here and deployed
there. The dev shell (`nix develop`) is the only thing meant to run locally.
This box is an Azure `D8alds_v7`, not a host size (`docs/DESIGN.md` §4,
DECISIONS I-1894), so nothing measured here says anything about a host.

## Docs are the spec, and the spec changes through DECISIONS.md

When code and a doc disagree, fix the code, unless a `docs/DECISIONS.md`
entry under "Made during implementation" records why the doc is wrong. A
change to any file in `docs/interfaces/` ships in the same commit as the code
that changes the contract, and the old shape stays accepted for one release.
A doc edit without a decision entry is how two agents build against different
contracts and only find out at integration.

## Claim before you build, record when you stop

Add a line to `docs/workstreams/STATUS.md` before starting a workstream and
update it when you stop, with what is done and what is not. Sequential
sessions read that file first; without it, the next session repeats or
undoes work.

## A passing build is not a passing grade

Every workstream doc ends with a checklist whose items name the evidence that
closes them. Close an item with that evidence, pasted in the PR or commit
message, never with "tests pass". The failure this prevents is the workstream
that is 99 percent done: the migration written but not registered, the
systemd unit present but not enabled, the error path that panics, the
command that exists but prints "not implemented". `docs/CHECKLIST.md` lists
the greps that catch these; run them before saying done.

## Judge visuals at real size

A screenshot is evidence only at the size a visitor sees it. A full-page
capture of a long page, read after being scaled to a fifth, hides what is
wrong with a hero or a section (a lopsided landing hero got past a review
that way, 2026-09-27). Capture the viewport, or crop the region, at 1x, at
1440 wide and at 390, in both colour schemes, and look at that before
calling a visual change done. Use a full-page capture only to judge the
page's rhythm, never a section's layout. `docs/LANDING.md`, "Process".

## A feature without user docs is not done

Anything a user can see or do (a command, flag, config key, environment
variable, exit code, message, limit, price, dashboard action, guest
behaviour) ships with its update to the public docs in
`apps/web/src/content/docs/` in the same commit, and a removal takes its
docs with it. `internal/cli/docs_test.go` fails when the CLI and `cli.md`
disagree; the rest is on `docs/CHECKLIST.md` (DECISIONS I-242).

## Work in a worktree; main changes only through the release queue

Several agents work in this repository at once, so every change starts in
its own worktree: `git worktree add ../<checkout>-<slug> -b <slug> main`
(on this machine, `~/kanali-<slug>`), with no need to ask. The main checkout
stays on `main` and nobody edits in it. Reserve decision ids with
`ops/dev/release-queue id` before writing them. When the branch is done:
write the pull request body in the shape `docs/PR.md` gives, commit,
`git merge main`, run its checks, push the branch (`git push -u origin
HEAD`), then open the PR yourself: `gh pr create --base integrated --label
queued --title "<what the change does for its user>" --body-file <file>`
(`--base <branch>` stacks it on a queued one). The title is one line that
says what the change does for its user; it never starts with STATUS, Merge
or WIP. A check on the PR refuses a body or a title that breaks
`docs/PR.md` (DECISIONS I-1714). Never push `main`, merge a PR, or ask the owner to merge one; the
conductor merges the queue into `main` in verified batches, on this
machine only, and pushes and ships `main` when the owner asks for a
release (`docs/ops/RELEASE.md`, DECISIONS I-416, I-424, I-1352).
Switching an existing worktree to another branch, or deleting one that is
not yours, still needs the user's approval.
`git stash` is one stack for the whole repository, not one per worktree, so
a bare `push` here is popped by whoever pops next: on 2026-10-17 a bare
`pop` applied another session's security fix into the wrong worktree.
Commit to your branch instead; if you must stash, name it (`git stash push
-m "<branch>: <what>"`) and apply it by that name, never `pop` the top.

## Every user-facing text passes stop-slop

Docs, landing and dashboard copy, CLI messages, emails, release notes and
PR titles follow the stop-slop rules (owner, 2026-12-02;
https://github.com/hardikpandya/stop-slop, installed as the `stop-slop`
skill). Load the skill before you write any of them and run its quick
checks before you commit: no adverbs, active voice with a human subject,
no "not X, it's Y", no em dashes, no throat-clearing, no pull-quote lines.
Name the feature plainly; a reader should know what it does from the
title alone.

## Trust the reader

Every line a user reads (CLI output, docs, landing and dashboard copy,
emails, the agent guide) says what is true, where they look for it,
once, and stops. Help they asked for is welcome: `--help`, a docs page,
a tutorial, an error. Help nobody asked for is cut: a next command after
a success, a footer explaining a table, reassurance, narrating what the
screen shows, "next, read X". Test each line against the user on their
fiftieth visit; if it gives them nothing, cut it, unless it prevents a
loss they cannot undo or unblocks them. Each such line looks kind in its
own diff, which is how they pile up (the landing's captions, 2026-09-27;
`repose ls` with a "`repose keep X` keeps it" line per temporary
machine, 2026-10-04). DECISIONS I-485, I-484.

## Names are fixed

The product, CLI binary, SSH login prefix, config directory, Go module path
and systemd unit prefix are all `repose`. Guest user is `dev`. Size classes
are `tiny`, `small`, `large`, `xl`. Guest states, error codes and id formats are
listed in `docs/interfaces/README.md`. Do not introduce a synonym for any of
them; a second name for the same thing is how a grep misses half the uses.

## Never log what a tenant typed

Log fields may carry ids, states, sizes, durations, error codes and process
names. They never carry prompts, terminal contents, process arguments,
environment variables, file paths inside a guest, secret values, tokens,
certificate bodies, or user email. `docs/ops/OBSERVABILITY.md` has the full
list. The privacy policy promises this in the same words, so a log line that
breaks it is a broken promise, not a style issue.

## Secrets have three homes and nothing else

Named secrets live as ciphertext in Postgres and as files on a tmpfs in the
guest. Tool logins the laptop already has are copied into the guest over SSH
and never touch the API. Claude Code credentials are never copied anywhere;
the user logs in inside a guest, and the file Claude Code writes lives on
that user's login share, which repose mounts but never opens (DECISIONS
I-278). `docs/features/secrets.md` explains why
each of these is where it is. Do not add a fourth place.

One exception, which the owner signed off (DECISIONS I-653, I-686): during
a host restart the guest's memory, secrets included, is kept as an encrypted
image on the host. dm-crypt, with the image's key wrapped by Key Vault and
unwrapped only by that host's identity -- or, on a host the customer owns,
by a non-exportable key in that Mac's Keychain, which holds the wrapping key
and never a secret of a tenant's (I-1386). The image is removed once it has
been read, and after 6 hours whether it is read or not. It never leaves the
host.

A frozen machine's memory is the same kind of image (owner, 2026-11-30,
I-1818): same encryption, never leaves the host, but kept until the machine
wakes or is destroyed, with no 6-hour limit.

## Every host and guest operation is idempotent and reconciles

hostd may restart at any time; the api may resend any command. A command
with a command_id already seen returns the stored result. Guest state is
reconciled from `systemctl list-units 'guest@*'`, LVM and the bbolt state at
start, and reported in `Hello`. Code that assumes a clean start is code that
loses a tenant's guest after a hostd upgrade.
