# Releasing: the queue and the release session

Several agents build on this repository at once. Each one works on its own
worktree branch and queues the branch when it is done; one session, the
conductor, merges the queue into main in verified batches, and ships
what main holds when the owner asks for a release. DECISIONS I-416
records why. `ORCHESTRATION.md` covers the rest of the conductor's job and
`CONDUCTOR-HANDOFF.md` is where the last conductor left it; this file is
the part between "a branch is done" and "it is live".

## For an agent building a change

1. Start in a worktree, never in the main checkout:
   `git worktree add ../kanali-<slug> -b <slug> main` and work there. The
   `kanali-` prefix is the historical name of the checkout, not the box:
   the conductor's is woker-1 (I-763).
2. Claim the work in `docs/workstreams/STATUS.md` (CLAUDE.md).
3. Reserve decision ids before writing them:
   `ops/dev/release-queue id [N]`. It reads every local branch, every
   remote-tracking branch, every worktree's uncommitted
   `docs/DECISIONS.md` and the reservations, under one lock, and refuses
   to hand out a number that is already an entry id. `git fetch` before
   reserving (DECISIONS I-745).

   That still leaves a window: the reservations file never leaves its
   machine, so an id reserved on one box is invisible on the other until
   the branch is integrated. Give each machine a band and the window
   closes — `ops/dev/release-queue band 0/2` on woker-1,
   `band 1/2` on kanali — at the cost of gaps in the sequence. `band` with
   no argument says what this machine draws from, `band none` goes back to
   dense numbering (DECISIONS I-760).
4. Finish the change with the evidence its checklist names. Write the
   pull request body in the shape `docs/PR.md` gives (five sentences on
   what changes, three lines of why, the two folded parts, the record)
   into a file. Then commit, `git merge main`, rerun the checks the merge
   touches (`just done-check` runs the trust-the-reader and
   docs/agent-guide guards, DECISIONS I-242, I-243, I-484, I-485, I-1456;
   a branch that changes the CLI also runs `ops/dev/release-assets --cli
   none --install none --guest none --hostd none`, I-1398), push the
   branch and open its pull request yourself:

   ```
   git push -u origin HEAD
   gh pr create --base integrated --label queued \
     --title "repose start of a stopped project takes under 12 s" --body-file pr.md
   ```

   The title is one line that says what the change does for its user; it
   never starts with STATUS, Merge or WIP (`docs/PR.md`, "The title"). The
   `pr-record` check on the PR refuses a body or a title that breaks
   `docs/PR.md`, and names the rule. A later push updates the same PR;
   `gh pr edit --body-file` changes its body. A branch that builds on a
   queued branch not yet merged stacks on it: `--base <that branch>`, and
   GitHub moves the base to `integrated` when it merges. The conductor
   reads what the branch ships as from its diff (below); an agent sets no
   `ships:` label. From a box with no `gh` the conductor fetches the
   branch by hand (DECISIONS I-1352, I-1714).

   `ops/dev/release-queue add` still works for one release, with a
   required `--title`, for sessions that were told to use it; it prints
   the `gh pr create` line and goes in the next release.

   The **integration tip** is the newest integrated commit the branch was
   cut from, not `refs/heads/main`: the merge-base of `HEAD` with each of
   `refs/heads/main`, `origin/integrated` and `origin/main`, whichever is
   newest. On kanali that is the local `main`, which is integrated main; on
   woker-1 it is `origin/integrated`, whose `main` is usually behind.
   `needs`, the commit count and the conflict check all read it, and `cut`
   refuses while `main` is behind it (DECISIONS I-759).

   A `--live` or `--note` value is folded onto one line, and says so: the
   entry file is one line per field (I-758).
5. When the release has gone out, record what the `--live` check printed:
   `ops/dev/release-queue live <branch> --ran "<output>"`, or
   `--not-done "<why>"`. Until then `done` and `record` say the result is
   owed (I-760).
6. Stop there. Don't merge the PR, merge into `main`, push `main`, tag,
   publish a base or switch a host. The conductor merges; nobody asks the
   owner to merge a pull request unless the owner says so for that one.
   If the conductor sends the branch back, the PR loses `queued` and the
   reason is a comment on it: make the change on the same branch, push,
   and put the label back (`gh pr edit <n> --add-label queued`). `ops/dev/release-queue inbox` is where a message about
   this branch arrives on this machine; `ls` marks an entry that has one
   unread.

`ops/dev/release-queue ls` shows the queue. A branch that moved after it
was queued is marked; queue it again or the release takes the old commit.
A row also says which machine queued it, when that is not this one, and
whether its commit is in this clone.

**The queue is the open pull requests labelled `queued`** (docs/PR.md,
DECISIONS I-1352), so a branch queued on any machine with `gh` is in the
one queue; `ls` and `cut` read the PRs first and keep this clone's
entries as the record under them. The entries are one machine's: with
no `gh` (a repose guest) the conductor takes a branch by fetching it. The cross-machine
question is `ops/dev/release-queue where <branch>`, which answers from
refs and the PR:
the local entry, else the merge commit `cut` wrote, else the branch's own
ref. It works for a branch this machine has never had — `where
test-hygiene` from woker-1 answers "merged in r20261015-4, on main, not
released". `where` is also the answer to "did this ship", which `ls` drops
once a branch is released, and `ops/dev/release-queue worktrees` lists the
worktrees whose branch is wholly released, which is finished work that
reads like unfinished work (DECISIONS I-760).

## What a branch ships as

`ls` and `cut` read a queued PR's diff against `integrated` and name the
deploy targets it reaches, once per commit (a PR that carries `ships:`
labels, which the compatibility `add` sets, keeps them). Go packages count through `go list -deps`: a change to
`internal/obs` reaches every server binary but not the CLI. A non-Go
file under `cmd/` or `internal/` (an embedded email template, a
migration) counts as a change to the nearest package above it, so an
email edit ships as `api`.

| Target | Reached by | Shipped by | Who may run it |
|---|---|---|---|
| `api` | `cmd/api`, `cmd/repose-admin` and what they import | push to main (Coolify, about 2 min) | conductor, with the owner's go-ahead for the release |
| `web` | `apps/web/` (the public docs included) | push to main | same |
| `cli` | `cmd/repose` and what it imports | a `v*` tag (`release.yml`) | same |
| `base` | `nix/guest/`, `cmd/guestd`, `cmd/repose-hook`, shared nix files | `repose-admin base publish --rev <sha on main>` | same |
| `host` | `nix/hosts/`, `cmd/hostd`, shared nix files | a switch of each host | the owner, or the conductor when the owner says so for that release |
| `edge` | `nix/edge/`, `cmd/gateway`, shared nix files | a switch of the edge (RUNBOOK "Switch the edge") | the owner (open sessions stay since I-471; the first switch onto it drops them once) |
| `infra` | `infra/` | `tofu apply` | the owner |
| `none` | docs outside `apps/web`, ops notes, tests | nothing | |

Three things narrow that list, because it used to name deploys a branch
could not reach (DECISIONS I-759):

- a **gate** installs nothing. `nix/guest/tests`, `nix/hosts/tests` and
  `nix/guest/checks.nix` are evaluated and deployed nowhere, so a branch
  that touches only those ships as `none`. **A batch that changes a VM
  test or a flake check runs it, whatever the batch ships as** — that is
  now the only thing keeping those gates honest, so it is a row in the
  verification below;
- a package whose changed Go files are all `_test.go` reaches no binary;
- `base`, `host` and `edge` are confirmed against the built systems by
  the compatibility `add`, which runs `ops/dev/closure-equiv.py` for each
  and drops the ones whose system does not change, about three seconds
  each. A PR read from its diff is not compared: its entry records
  `exact=no`, and the comparison below is run by hand before a switch or
  a base publish. `REPOSE_QUEUE_FAST=1` skips it and the entry records `exact=no`; a box
  with no nix, which is every repose guest, does the same. A comparison
  that fails keeps the target. A comparison that answers `none` for a
  branch that touches `nix/` is the one answer nothing else catches: it
  drops a deploy silently, and it did, until `structuredAttrs` was read
  (DECISIONS I-958). `ops/dev/closure-equiv-test` holds that answer in
  both directions and needs no nix.

`ops/dev/closure-equiv.py <flake attr> <revA> <revB>` also answers the
question on its own, which is what to run before a switch or a base
publish when the diff looks like it changes nothing:

```
ops/dev/closure-equiv.py nixosConfigurations.host-02.config.system.build.toplevel main origin/main
```

A plain `drvPath` comparison cannot answer it: `self.shortRev` is stamped
into hostd, guestd and the guest's base version, so every commit changes
every system's drvPath.

## For the conductor: integrating into main

Main moves in two steps (owner, 2026-10-03). Integrating merges verified
branches into main **on this machine only**: agents branch from it and
the owner sees it with `git fetch repose`, but nothing reaches users.
Releasing pushes main and ships it, when the owner asks. Nobody pushes
main between releases, the conductor included: GitHub's `main` is what
Coolify deploys, so any push ships every integrated change at once.
GitHub CI runs only on that push, so the verification below is the only
gate until then. Integrated main is also pushed to GitHub's `integrated`
branch, which deploys nothing ("The integrated branch" below).

Integrate whenever branches are queued; it needs no owner approval.

**A batch that ships nothing deployable waits for the next release, even
when a release has just happened.** A push to `main` cycles Coolify's
`api`, `api-grpc` and `web` whether or not their content changed, so a
batch whose diff touches no deploy target buys nothing and costs a
production restart. One cost of that restart is not obvious from the
outside: the api's container is replaced, and its logs go with it, which
is how the trigger for the two stop ops of 2026-11-19 at 20:30 became
unrecoverable (`docs/proposals/2026-11-19-azure-host-events.md` §4a).
`integrated` on GitHub already makes the batch durable and readable, so
nothing is lost by waiting. This was written after the release of
2026-11-20, whose own record was integrated and deliberately not pushed.

1. **See what is waiting.** `ops/dev/release-queue ls` reads the open
   PRs labelled `queued` against `integrated`, in stack order, and fetches
   each one's branch; a PR stacked on a branch that is not queued waits
   and is named. Ask each agent with a branch in flight (`ListAgents`,
   `SendMessage`) whether it is about to queue; a session on the other
   machine queues by opening its PR, and nothing else is needed from it. Sessions get renamed: a send that fails with "no agent
   named" means the name changed, not that the session ended. Run
   `ListAgents` again and match the `[ref]`, and tell agents your current
   name, since their replies to an old one are lost.
2. **Cut.** `ops/dev/release-queue cut` makes `~/kanali-r<date>-<n>` on
   branch `release/r<date>-<n>` from main and merges every queued branch
   in queue order, each with `--no-ff`. It refuses while `main` is behind
   the newest integration ref and names the fast-forward: a cut from a
   stale main re-merges everything integrated since, which is how a
   release loses a change quietly (DECISIONS I-759). A conflict that is only the
   decisions index is settled by regenerating it. Any other conflict
   stops the cut: resolve it in the batch worktree (or send it back to
   the branch's agent with `drop <branch> --why "<what to fix>"`, which
   takes `queued` off its PR and leaves the reason as a comment), commit,
   then `ops/dev/release-queue resume <batch>`. `abandon <batch>` undoes
   a cut and puts its branches back in the queue. **The conductor merges
   the PRs** by this cut and the `done` below; it never asks the owner to
   press merge on GitHub, and nobody merges a PR there by hand: a merge
   into `main` on GitHub is a deploy.
3. **Freeze when you verify.** Commits that arrive after the cut wait for
   the next batch unless they fix this one; each one taken in means
   verifying again.
4. **Verify the merge.** In the batch worktree, for
   everything the batch ships as:
   - always: `python3 ops/dev/decisions-index.py --check`; `go build ./...`,
     `go vet ./...`, `golangci-lint run ./...`; `go test -race -timeout 30m ./...`
     **with `DATABASE_URL` set** (on a repose guest, unset
     `REPOSE_PROJECT REPOSE REPOSE_HOOK_AGENT` first, and keep `TMPDIR`
     at `/tmp`: a longer one pushes the hostd fakes' unix sockets past the
     108-byte limit; internal/cli alone takes about 15 minutes with
     GOMAXPROCS=2, past go test's default 10-minute timeout); `go test ./internal/cli
     -run 'TestDocs|TestEvery|TestSuccessOutputNamesNoCommand|TestCLIReassures|AgentGuide'`
     (**`TestEvery` and `AgentGuide` matter**: without them the run misses
     `TestEveryDocsPageNamesRealCommands`, `TestEveryYesHasY` and the agent-guide parity tests, which is
     how a page shipped a flag the CLI does not have past two sessions'
     checks on 2026-11-20; `-run 'TestDocs'` does not match a name that
     merely contains `Docs`; `just fast-check` and the compatibility `release-queue add` run this same selector, DECISIONS I-1456); the
     `docs/CHECKLIST.md` greps; `ops/dev/release-assets`, which prints
     `200` for every URL the CLI fetches on a customer's machine (the
     Mac bundle the batch pins with its signed manifest (I-1686), the latest
     CLI release's six assets, `install.sh`) and what hosts fetch (the
     newest `guest-*` release's files, a file over 2 GiB in `.partN` parts and the newest
     `hostd-<version>` release's manifest, I-1500, I-1496), and exits 1 naming the one that does not
     (DECISIONS I-1398).
     `DATABASE_URL` is not a detail of convenience and "a real Postgres"
     was the wrong way to say it: `internal/db/testdb` starts a throwaway
     cluster **per test process** when the variable is unset, which is
     also a real Postgres and is a *different test*. CI sets
     `DATABASE_URL` at one service, so every package contends for one
     server; run it the way the thing you are gating runs (DECISIONS
     I-1054). Set it, and point it at a server nothing else is using.
     Of the three CI failures of 2026-11-04 this explains none on its
     own: `TestHelloRefusedClosesTheStream` was a test waiting on a proxy
     that a contended shared database widened (I-1058),
     `TestEndToEnd` was a `TempDir` cleanup race (I-1052), and
     `TestStopWindowScripts` is still open (I-1054, I-1060). **A batch that changes a VM test, a flake
     check or `nix/guest/checks.nix`: run that check, whatever the batch
     ships as** — those paths install nothing, so they no longer put
     `base`, `host` or `edge` in a branch's targets (DECISIONS I-759), and
     this is the only thing left that runs them. A batch that adds or changes CLI output:
     read its success lines and listings as a user on the hundredth run
     would, and send back any that teach a command (DECISIONS I-484);
     the test misses commands assembled at run time. A batch that adds
     or changes docs or copy: read the new paragraphs the same way and
     send back help nobody asked for (I-485);
   - `web`: `pnpm --filter web exec vitest run`, `svelte-check`, `eslint .`,
     `build`, and the playwright suites (on a repose guest, set
     `PLAYWRIGHT_CHROMIUM_PATH` to the base's
     `~/.cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell`,
     and run them alone: they serve on 127.0.0.1:4173, and another
     session's preview or a parallel `go test` there fails them all);
   - `base`: `nix build ./nix#guest-system` and the `guest-closure-size`
     check; the VM checks the merged change touches, on a box that boots
     them (they do not boot on a repose guest);
   - `host` / `edge`: `nix eval` of each configuration's toplevel and a
     `dry-activate` on the target before any switch.
   A failure is fixed in the batch worktree when it comes from the merge,
   or sent back to the branch's agent when it is the branch's own.
   **On woker-1, the always set means** (2026-11-11): a throwaway Postgres
   with `--network host` (`DEV-BOX.md`), `CGO_ENABLED=1` for `-race`,
   `TMPDIR=/tmp/rt` set inside the dev shell (`nix develop ./nix -c sh -c
   'TMPDIR=/tmp/rt go test ...'`; the shell replaces one set outside,
   `DEV-BOX.md`), playwright with `PLAYWRIGHT_CHROMIUM_PATH` from
   nixpkgs, the a11y suite skipped (no lighthouse here), and the VM checks
   run after the Go and playwright runs, one at a time, or the harness kills
   them for memory. Three checks that are red for reasons that are not the
   batch's, each seen on 2026-11-11: `TestNoticeAtTenMinutesListsWaiting` under
   full-suite load (fixed, I-1150), `guest-base`'s herdr subtest reading a
   restarting unit once (fixed in r20261111-5), and a fixture clock pinned to a
   date (I-1162's neighbour, fixed in r20261111-11). Two more on
   2026-11-12: `guest-keystroke-path`, which cannot pass on this box's
   single-user nix (`DEV-BOX.md`; CI is its gate), and `guest-base`'s
   I-264 keys probe writing nothing while another VM check or a test run
   loads the box (green alone). A red that is not in the
   batch's diff is reproduced on main before it is called a flake.

   **That family is now measured, so a re-run is read against numbers
   rather than against a hunch** (mac-mini, 2026-11-20). `internal/cli`
   holds four tests of the same shape -- a wall-clock capture of what
   tmux delivered -- and all four fail inside a full suite while **none
   fails alone**: 40 invocations, 20 per tree, alternating between the
   branch and a detached `main` worktree so each pair met the same load,
   zero failures, with the one that drives a real tmux window
   (`TestTypePromptResendsEnterIntoATmuxWindow`) at zero of eight per
   tree, across a window where load ran 19 to 98. `guest-base`'s probe
   writing nothing after a 7.45 s capture is that signature in the VM
   checks. **And the trap that makes a careful re-run lie:** `-count=N`
   on a `t.Parallel()` test runs N copies **concurrently**, each with its
   own tmux server, so "I ran it three times alone" is heavier than the
   full suite rather than lighter. Separate invocations with
   `-parallel 1 -p 1` is the only honest alone, and for a VM check
   "alone" means the box quiet, not the build lock held: the lock
   serialises nix and not the Go suites in other sessions.

   **Migration numbers.** Four branches queued on one day each added
   `0036_*.sql`. Before a cut with several branches: `for b in <queued>; do git
   ls-tree -r --name-only $b | grep migrations/; done` and renumber in the
   branch (with every reference: the down file's comment, `db-schema.md`,
   the decision entry), then push it again.

   **A branch finished on kanali** (its queue is frozen, I-763): `git fetch
   kanali.repose:kanali '+refs/heads/<b>:refs/remotes/kanali/<b>'`, `git branch
   <b> kanali/<b>`, a worktree, then push it and `gh pr create` from it.

5. **Move main, locally.** Read every result first. Never chain the
   fast-forward onto a check (`grep ... && git merge --ff-only ...`): a grep
   that prints nothing is not a pass, and r20261111-4 and r20261111-10 both
   moved main onto a red result that way on 2026-11-11. Then `git -C <the
   conductor checkout> merge --ff-only release/<batch>` (the main checkout
   must be clean), then
   `ops/dev/release-queue done <batch>`, which removes the batch
   worktree and pushes main to `origin integrated` (and nothing else):
   that push closes each PR in the batch as merged, and `done` takes
   `queued` off it and leaves the batch name as a comment. Do not push
   `main`. `ls` now lists those branches as `on-main` and ends with what
   the next release ships as. Tell each agent its branch is on main, so
   it merges main before its next push.

## For the conductor: releasing

A release is cut when the owner asks for one, not each time a batch
lands: it costs a deploy, a base publish, a CLI tag and live checks, so
main is meant to fill. A fix for something broken in production is the
exception; say so when asking, and remember the push takes everything
else integrated with it.

1. **Ask once.** `ops/dev/release-queue ls` says what main holds unreleased
   and what it ships as. Send the owner one summary (`repose-ask --options
   yes,no`, or ask in the session): the branches with one line each, the
   targets, and what each target's ship step does to tenants. A yes covers
   the push, the tag and the base publish. A host or edge switch still
   needs the owner's word for that switch.
2. **Push main.** Watch CI on the pushed commit; a push redeploys `api` and
   `web` whether CI passes or not, so a red run is fixed at once (as its
   own small batch, integrated and pushed).
2b. **Tag right after the push when the release adds a command, and ask a
   script whether it does.** The push deploys `web`, the public docs
   included, within minutes; the CLI ships only at the tag, 20 to 30
   minutes later. In that window the docs describe a command nobody has
   (v0.1.50, 2026-11-19, with a plan on sale). `gh release create
   --draft` makes no tag: push the annotated tag.
   `ops/dev/docs-ahead-of-cli` answers whether this release is one of
   those: it reads the command paths the public docs name at the newest
   `v*` tag and at `HEAD`, and exits 1 listing any the released CLI does
   not have. Exit 0 means the ordering does not matter this time. **Exit
   2 means it could not tell**, which a shallow clone with no tags gives,
   and is not a pass. Run it before the push, because after the push the
   window has already opened. `internal/cli/docs_test.go` cannot answer
   this: it holds the docs to this tree's CLI, which is the thing that has
   not shipped, and CI's `go` job checks out with no tags (ENG-43).
3. **Write the notes before the sign job runs.** `release.yml`'s sign job
   refuses a draft with under 400 bytes of notes (I-798). The tag creates the
   draft; `gh release edit v0.1.N --title "v0.1.N" --notes-file
   notes.md` on it; if the job already failed, `gh run rerun <id> --failed`.
   Notes: highlights first, plain, no AI tells (`release-notes` memory).

   **Coolify facts that cost time on 2026-11-11** (4.7.5): a second domain on
   an app gets Traefik's default port 3000 unless the domain carries its port
   (`https://api.repose.run:8080`), which answered 502 for four minutes; the
   api app's `fqdn` is a comma list; envs are `PATCH /applications/<uuid>/envs`
   with `{key,value,is_preview:false}` (404 → `POST`); a manual redeploy is
   `POST /deploy?uuid=<uuid>`; `GET /deployments` is a dict keyed by index and
   finished deployments drop out of it. Base publish: `docker exec <api
   container> repose-admin base publish --rev <40-hex sha on origin/main>
   --changelog "..."` on the control VM.

4. **Ship the rest**, in this order when present: `base` publish (the rev
   is the pushed main commit), `cli` tag (the next `v0.1.N`; **every
   artefact URL the CLI hard-codes must answer 200 anonymously before the
   tag**: `ops/dev/release-assets --cli none --guest none --hostd none` on the commit being tagged,
   and the sign job runs the same check and leaves the draft unpublished
   when it fails; after the job, `ops/dev/release-assets --cli v0.1.N`
   says the new release is what `releases/latest` resolves to and that
   its six assets answer. v0.1.51 was tagged pinning an appliance image
   whose release did not exist, DECISIONS I-1398), `host`
   switches (RUNBOOK "Switch a host to main"; host-01 is retired since
   2026-11-02, so that is host-02) and the `edge` switch (its first switch
   onto a unit that gained a `StateDirectory` needs a restart; the gateway's
   host certificate must name every SSH hostname users use: RUNBOOK "Switch
   the edge" and "Move the gateway to another name"; both were lived through
   on 2026-11-11 when repose.run went live).
   When the base sends a guest kind or field the running hostd refuses
   (`agent_done`, I-688), switch the hosts first and publish the base
   after them.
   A `cli` tag pushed before the owner has set up the `release`
   environment and its signing key stays an unpublished draft ("The
   release signing key" below).
5. **Check it live.** Run each released branch's `--live` check on
   throwaway `e2e-*` projects, never on the owner's projects, at most two
   alive at once. A check that needs a signed-in dashboard gets one from
   `ops/dev/dashboard-session` (`DEV-BOX.md`, "Things the 2026-11-18
   conductor had to find out"), as the owner, for an hour. Paste the output into the release record.
6. **Record.** `ops/dev/release-queue record <release>` prints the line for
   `docs/workstreams/STATUS.md` and the detail that does not fit in it,
   from what the queue already holds — the branches with the decision ids
   they add, the targets, the base and main commits, and each `--live`
   result recorded with `release-queue live`. The line goes in `STATUS.md`
   and the detail in `docs/releases/<release>.md`, because five release
   lines written by hand reached 2,142 to 3,989 characters in a file whose
   header asks for 600 (DECISIONS I-760). Both go into main with the next
   batch, not as a push of their own.

   Tell each agent whose branch shipped — `ops/dev/release-queue say
   <branch> "shipped in <release>"` leaves it where that lane will read it,
   and `where <branch>` is what anyone can ask later. It may then delete
   its worktree, or the owner does; `ops/dev/release-queue worktrees` lists
   the ones whose branch is wholly released.

## The integrated branch

DECISIONS I-651, as I-763 leaves it. The conductor's main lives on one
box — woker-1 since 2026-10-17, the kanali guest on host-01 before it — so
without a copy elsewhere the only integrated main stops with the machine
the conductor most needs to fix. `release-queue done` therefore
pushes main to the GitHub branch `integrated` after every integrate, as a
fast-forward; a refusal is printed and means someone moved the branch by
hand.

Nothing deploys from it:

- `ci.yml` and `infra.yml` run on pushes to `main` and on pull requests;
  `ci-heavy.yml` runs the GoReleaser matrix, `install.sh` on Linux and macOS,
  `nix run .#repose`, shell completions and the Lighthouse accessibility suite
  on pushes to `main`, daily at 03:00 UTC, and on pull requests touching
  `install.sh` or `.goreleaser.yaml` (DECISIONS I-1456);
  `release.yml` on `v*` tags; `bump-agents.yml` on its schedule. A push to
  `integrated` starts none of them.
- Coolify's `api`, `api-grpc` and `web` deploy pushes to `main` only
  (`coolify.md` fact 16).

Keep it that way: a workflow with an unfiltered `on: push`, a Coolify
application pointed at `integrated`, or a pull request opened from it
would make it something other than a copy. A release still pushes `main`;
after it `integrated` and `main` are the same commit until the next
integrate.

**`integrated` is public.** The GitHub repository is public, so every
integrated commit is readable there before it is deployed, often for days
(I-424). A fix for a vulnerability (the gateway, api auth, tenant
isolation, a host or guest escape) must not sit on `integrated` while prod
runs the vulnerable code. Queue such a branch only for the release that
ships it: when the owner has asked for that release, integrate it with
`REPOSE_INTEGRATED_REMOTE=none ops/dev/release-queue done <batch>` and ship
at once. Until main is pushed, every later `done` also runs with
`REPOSE_INTEGRATED_REMOTE=none`, and the copy off the conductor box is a
`git fetch` of woker-1's main from kanali instead (I-763; it was the other
way round while main lived on the guest).

When the ssh gateway has banned this box — 20 failed handshakes from a /24
in 10 minutes earns 10 minutes refused (DECISIONS I-435), and an expired
operator certificate counts (I-599 exempts only the user's own current
one) — run `ops/dev/operator-cert.sh --if-stale` before anything that
sshes, which stops the failures at the source, and reach a guest with
`ops/dev/guest-exec <guest-id> '<command>'`, the vsock route through the
control VM (DECISIONS I-760).

To work from it on another machine (RUNBOOK "Operating while host-01 is
down"): `git fetch origin integrated` and `git worktree add
../<checkout>-<slug> -b <slug> origin/integrated`. If the conductor box is
gone, its queue state in `.git/release-queue/` is gone with it; the
branches and their merges on `integrated` are not.

## The release signing key

A `v*` tag runs `release.yml`: GoReleaser uploads a draft, and the `sign`
job signs `checksums.txt`, attests the archives and publishes the draft
(DECISIONS I-430). A tag whose `sign` job fails leaves a draft that
install.sh never sees; fix the cause and re-run the job from the Actions
page. The job also fails before the publish when an asset the tag's code
fetches at run time (the Mac bundle it pins and its signed manifest)
does not answer 200 to an anonymous client, and after it when the
published release's own assets do not (`ops/dev/release-assets`, I-1398).
Between releases the owner's Uptime Kuma watches the same URLs (I-1748):
after a CLI release that moves `macHostVersion`, point its
`manifest-darwin.json` monitor at the new `hostd-<macHostVersion>`.

**The Mac's bundle comes before the CLI that pins it** (DECISIONS
I-1686). `repose host add` on a Mac installs the `hostd-<version>` release
that `macHostVersion` in `internal/cli/machost.go` names, so that release
is published first: push the tag `appliance-<macHostVersion>` on the
commit the batch ships (`.github/workflows/appliance-image.yml` builds the
bundle on a macOS runner, twice, to the same bytes, and publishes it with
hostd for Linux and both signed manifests as `hostd-<macHostVersion>`).
Until it is published, `ops/dev/release-assets` (and so `release-queue
add` and `release.yml`) fails naming that release; nothing else does. A
batch that changes nothing of the Mac's keeps the pin, and an
`appliance-*` tag with a newer version reaches every Mac through its
updater within 30 minutes with no CLI release at all.

**Only a CLI release is "latest".** `install.sh` and `repose version
update` turn "latest" into a tag by following `releases/latest`, so a
release of anything else (`appliance-<version>`) published as latest
sends every install to a tag with no archives: 26 minutes on 2026-11-19.
Publish such a release with `--latest=false`; `gh release edit <the
newest v0.1.N> --latest` is the repair.

**The notes are written before the tag is pushed** (DECISIONS I-798).
`release.yml` refuses to publish a release whose body is under 400 bytes,
so a tag with no notes stays a draft and `install.sh` never sees it.

Write the notes to a file before the push, then push the tag, then
`gh release edit <tag> --notes-file <file>` between the tag and the
`sign` job, and re-run the job from the Actions page.

**Do not create the draft yourself before the push** (DECISIONS I-860).
`gh release create <tag> --draft` and GoReleaser each make their own
release for the same tag, and GitHub holds both: one with the notes and
no assets, one with the four archives and an empty body. `gh release
view <tag>` then resolves to whichever it likes, `sign` fails on "no
assets to download", and the tag exists with no published release while
everything looks right. v0.1.40 shipped that way for ten minutes.

What the notes say, and how they read:

- Every change since the last tag that a user can see: a command, a flag,
  a message, a limit, a price, a default, a dashboard action, guest
  behaviour. A change nobody can see is left out.
- What a release does NOT fix, when a user would otherwise assume it does,
  with the numbers. v0.1.37's notes say the prompt race is not fixed and
  give 1 of 10, 2 of 10 and 0 of 9.
- What a change costs, when it costs something. v0.1.38's notes say a
  server shutdown now waits up to four minutes.
- Measured figures, never adjectives. "9.1 s for a 1.0 GB image", not
  "much faster".
- About 80 percent of the way to ASD-STE100, Simplified Technical English:
  the active voice, the simple present tense, one idea to a sentence,
  short sentences, no idioms and no metaphors. Product terms, command
  names and numbers stay exact. The owner asked for this on 2026-10-18.

The private key is `REPOSE_RELEASE_SIGNING_KEY`, a secret of the GitHub
environment `release`, which only `v*` tags may deploy to. The public half
is `RELEASE_PUBKEY` in `install.sh`; `sign` refuses to publish when the two
do not match. Nobody else keeps a copy of the private key.

To rotate it (a suspected leak, or a person who held it leaving):

```
openssl ecparam -name prime256v1 -genkey -noout -out key.pem
openssl ec -in key.pem -pubout                # paste into RELEASE_PUBKEY
gh secret set REPOSE_RELEASE_SIGNING_KEY --env release < key.pem
rm key.pem
```

Ship the new `install.sh` (a web deploy) before the next tag. Releases
signed with the old key then fail to verify; add their `checksums.txt`
hashes to `pinned_checksums` in `install.sh` in the same change, the way
v0.1.0 to v0.1.27 are pinned.

## Where the queue lives

In the repository's common git directory (`.git/release-queue/`), shared by
every worktree of the checkout and by no branch: `entries/` (one file per
branch, named after it percent-encoded), `releases/` (one per release: base
commit, merged commits, targets), `ids` (reservations), `band` (which ids
this machine may reserve, when it is set), and `tmp/` (writes in progress —
nothing in `entries/` is ever a temp file, because a reader took one for a
second entry of the same branch). Queueing never makes a commit on any
branch, so it cannot conflict.

An entry is `key=value` lines, one line per field, and a reader takes the
**last** line that sets a key: free text (`live=`, `note=`, `said=`) is
written before the fields the tool depends on, and a note whose own text
began `state=released` used to take the branch out of the queue
(DECISIONS I-758). `entries()` in the script is the only reader of the
directory and accepts a file when its own `branch=` encodes back to its
name, so a stray left by an older copy of the script is ignored.

This state is one machine's and does not cross to the other: `where` is
the cross-machine question, and a band keeps the two machines' id
reservations apart. The record that outlives the machine is the merge
commits on main, the STATUS line and `docs/releases/<release>.md`.
