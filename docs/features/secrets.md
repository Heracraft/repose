# Secrets

Three kinds of secret, three treatments, and no fourth place. Each treatment
exists because the other two would be wrong for that kind.

## What the user sees

```
$ repose secrets set DATABASE_URL
Value for DATABASE_URL: **************************************
Set DATABASE_URL (pushed to running guest)

$ repose secrets list              # or: repose secrets list izma (I-566)
DATABASE_URL	2026-09-17 14:02
GEMINI_API_KEY	2026-09-15 09:41

$ repose secrets rm GEMINI_API_KEY
Removed GEMINI_API_KEY
```

On a stopped guest `set` prints `Set NAME (will be delivered at next
start)`. `--from-file PATH` and `--from-env` read the value without a
prompt. `list` prints name and last update, tab-separated, no header.

`repose secrets import [FILE]` (I-277) sets every `NAME=VALUE` of a dotenv
file (default `./.env`, `-` for stdin) through the same PUT, one per name,
replacing existing ones like `set`; the summary names names only
(`OLD (replaced)`), `--dry-run` sends nothing, and a file with any invalid
name or oversize value is refused whole before anything is sent. The file
is read, never written; the values go to the one home named secrets have.
`repose secrets import --mcp` (I-556) sets, the same way, the secrets the
MCP carry made from literal values in the laptop's Claude Code config: it
reads that config again, keeps each value in memory, prints names only,
and asks once before replacing a secret the project already has, since
the carry chose the names (`--yes` skips the question); `--dry-run` lists
the names. Secrets belong to one
project, so it sets them for the folder's project only.

Synced logins happen inside `repose run` with no output of their own.

## Kind 1: tool logins the laptop already has

Copied at every `repose run` over the SSH session into the guest, owned by
`dev`, mode 0600. The list is exact and lives in
`interfaces/guest-conventions.md`: gh's `hosts.yml`, Codex's `auth.json`,
opencode's `auth.json`, and the git identity (inside the carried git
config below, since I-195); when gh's login
travels, whatever the project's remote, the guest's git also gets gh as
its credential helper for github and rewrites `git@github.com:` and
`ssh://git@github.com/` to HTTPS, so an agent can push to an SSH remote (a gh
token the laptop keeps in its keyring is written into the copy of
`hosts.yml` that travels; DECISIONS I-150). All of it is one ssh, before
the checkout is synced. The platform never sees these; they travel laptop
to guest inside SSH.

Those four git keys also go when the gh row is turned off (I-1064), so a
machine whose GitHub reach is the `GH_TOKEN` secret of kind 3 can push to
an SSH remote too: `gh auth git-credential` answers with the
environment's token even with no login of its own, and the helper is
keyed by host, so one token serves every repository the machine reaches.
A machine with neither a login nor a token then meets the username git
asks for when no helper answers, which a non-interactive command fails on
and an attached pane waits at; that prompt is not new, since an HTTPS
remote on such a machine has always reached it. The rewrites are
not written for a laptop that never had a gh login and never turned the
row off, so a `gh auth login` made in the guest still covers HTTPS URLs
alone.

Why copy rather than store: the user already has them, they rotate on the
laptop, and holding a copy of a GitHub token for every user in a database is
a liability with no benefit. Why copy at all: the agent must push while the
laptop is closed, and the laptop's ssh-agent is never forwarded
(DECISIONS I-247): with it, any process in the guest (an agent running
with every permission, a package's install script) could sign with the
laptop's keys while the user is attached, which is the exposure the
machine exists to remove. The generated `~/.ssh/repose/hosts` says
`ForwardAgent no` and the gateway refuses agent forwarding from any
client.

**What the machines use for GitHub, chosen once (I-1338).** Until I-1338
a laptop with a gh login copied it into every machine unless the user
found `repose secrets choose` or `repose github setup`, so the broadest
credential a developer owns was the default and the narrow one was the
thing you had to go looking for. The first `repose run` on a laptop that
has a gh login and has recorded no choice asks, on the terminal, one key:

```
This laptop has a GitHub CLI login.
What should your machines use for GitHub?
  c  copy this laptop's gh login: every repo it can reach
  t  a token for the repos you pick, made on github.com
  n  neither: agents on the machine cannot reach GitHub
Choose c, t or n, or Enter to be asked again:
```

- `c` writes `[logins] skip = []`, `n` writes `skip = ["gh"]`, and `t`
  runs `repose github setup` there and then, which stores the token and
  turns the gh row off itself. The record is the list I-422 already
  defined, so there is no second place to look and `repose secrets choose
  --reset` means "ask me again".
- It is asked before any login is copied, after the connect, since the
  question is about what is on its way, and the answer is applied to
  that same run (the config in memory was read before the question).
  Enter, `q` and Esc leave it unanswered, the login is copied this once
  and the question comes back next time, which the last line says. Off a
  terminal, under `--json`, and on a terminal that will not go raw,
  nothing is asked and the login is copied as before: a script's
  behaviour does not change. It is not asked at all when the account has
  turned the copy off (I-1340).
- `t` stores the token for the account whatever `$REPOSE_PROJECT` says:
  the choice is the laptop's. A setup that fails warns and the run goes
  on; only Ctrl-C ends it.
- `attach` never asks. Its carry runs detached beside tmux (I-195) and
  has no terminal to ask on, and a machine is always `run` before it is
  attached.

**The account can refuse the copy (I-1340).** `users.gh_login_copy`
(0047), true by default, is the dashboard's switch: Settings turns it off
and every laptop of the account stops copying its gh login. It is a
refusal and never a permission — a laptop whose own `config.toml` leaves
the login behind stays that way whatever the account says — which is what
keeps I-422's reasoning intact: the api still never sees a login, and no
laptop is ever told to send one. A laptop applies it at the next command
that would copy the login, from `account.json` (cli-config.md) refreshed
hourly, so the window is an hour and not a revocation; revoking the
login itself is `gh auth logout` or GitHub.

**The token's expiry (I-1342).** `repose github setup` asks GitHub, with
the token the user has just pasted and before it is stored, what its
expiration is (`github-authentication-token-expiration` on
`https://api.github.com/`, which needs no permission) and records it as
`users.gh_token_expires_at`. The laptop asks, never the api, which holds
the token as ciphertext and has no business spending it. The header is
documented for classic tokens and reported to answer the current time for
fine-grained ones, so a value that is not ahead of now is treated as no
answer: this feeds a warning, refuses nothing, and no answer is normal.
Removing the account's `GH_TOKEN` clears it, because a warning about a
token that is gone is worse than none. That closes the first of the two
items this doc deferred.

**`repose github status` (I-1344)**, the second deferred item: what the
machines reach GitHub with, which until now meant reading `repose secrets
choose` for the login and `repose secrets list` for the token, per scope.

```
$ repose github status
SCOPE          REACHES GITHUB WITH  EXPIRES
every project  GH_TOKEN             2027-11-18 (in 365 days)
izma           your laptop's gh login  -
```

The account's row, then one row per project whose answer differs from it
(its own `GH_TOKEN`, I-697, or its own logins list, I-422); a project that
follows the account says nothing, since twenty rows repeating one fact are
twenty lines nobody reads (I-485). Three answers only: `GH_TOKEN`, the
copied login, or nothing, which is the state where an HTTPS push meets
git's username prompt. In the week before an expiry, and after it, one
line says so, in `repose github status` and in `repose run`, which reads
it from `account.json` and costs no api call for it. Only the account's
token has a recorded expiry; a project's own shows `-`. `repose github`
alone runs status. The dashboard's Settings → General shows the same.

**One mode per account (I-1872, I-1874).** The three ways above stacked
badly: all three put a credential inside the machine, `gh` used the copied
login whatever else was there, and a `gh auth login` on the machine took a
connector out of git. `users.github_mode` (0067) is now `login`, `app` or
`none`, never two at once. `app` is the GitHub connector acting as the
user: the api keeps the user's GitHub App token and refresh token sealed
(the `connector_children` envelope, so the account's data key, which is
kind 3's home), mints a child narrowed to the grant's repositories, and
the machine gets that child in the connector's tmpfs directory, which
`git`, `gh` (dev's `hosts.yml` is a link to it) and the `github` MCP server
all use. A `GH_TOKEN` secret is held back from the machine in `app` mode.
Nothing is copied from the laptop: `login_copy` is `mode = login`. The
first-run question's `t` became `a`, which keeps the login home and opens
the dashboard's connect page; `repose github setup` still works but is no
longer offered. Each machine in `app` mode gets an automatic grant,
push to its project's own repository, for its first hour, and after it an
agent's ask for that repository is granted at once, unless the account
turns it off (I-1908, I-1910; none for a machine with no GitHub remote,
I-1882); an agent asks for more.

`repose github setup` (I-1064) is how a user gives the machines less than
the gh login's reach: it names GitHub's fine-grained token form with
`name`, `target_name`, `expires_in` and one query parameter per
permission filled in (Contents and Pull requests write, nothing else),
takes the token the user pastes, stores it as the account's `GH_TOKEN`
(or one project's, with `--project`), and turns the gh row off in the
same breath, since a broad token beside a narrow one protects nothing.
The repository list is the one thing the form cannot prefill, and it is
the one choice that is the user's. Widening is another `setup`, never an
edit: GitHub documents no way to edit a token's repository list, and that
form starts from every repository whatever the token holds now. An agent
refused a repository asks with `repose-ask --secret GH_TOKEN` (I-929), so
the ask, the paste and the storing are all machinery that already
shipped.

Other git hosts (GitLab, Bitbucket, self-hosted) have no copied login.
Two options, both in the public docs' secrets page ("Other git hosts"):
an HTTPS token stored as a named secret (kind 3) plus a per-host
`credential.<url>.helper` that echoes it, with an `insteadOf` for the
host's SSH URLs; or a deploy key generated in the guest and added to that
one repository with write access. The deploy key is the user's own file
on the guest disk (in snapshots), not a repose secret, the same as any
other file the user writes there.

The user chooses which of these travel, on the laptop (DECISIONS I-422):
`repose secrets choose` toggles `gh`, `codex`, `opencode`, `env` (the
gitignored `.env` files, I-197) and `mcp` (the Claude Code MCP servers,
I-556) and saves the list in the laptop's
`config.toml`, for every project or, with `--project`, for one. The api
never holds the choice, for the same reason it never holds the logins.
Everything is copied until the user chooses. A login turned off is not
sent, and the copy an earlier run left in the guest is removed while it is
still byte for byte the laptop's; one made in the guest stays.

The Vercel CLI's login is not copied (DECISIONS I-298): its `auth.json`
holds a token for the whole Vercel account, every team and project, where
an agent with full permissions could deploy, delete or read env vars of
projects that are not this one, and could take the token off the machine.
Two paths, both in the public docs' secrets page: `vercel login` on the
machine (the file lands on the guest disk, in snapshots, like the deploy
key above), or a token the user scopes to one team and gives an expiry,
stored as a named secret `VERCEL_TOKEN` (kind 3), which the Vercel CLI
reads from the environment. A copy an earlier CLI made is removed at the
next `run` while it is still byte for byte the laptop's file.

Rules that must hold:

- A file missing on the laptop is skipped silently; a file present is copied
  every run, so a rotated token reaches the guest on the next run.
- The copy never overwrites a guest file that is newer than the laptop's,
  because a login done inside the guest (Codex device auth, say) would be
  clobbered. Mtime decides; the CLI prints which side won when it skips.
- `~/.claude/.credentials.json`, `~/.gemini/oauth_creds.json`, and any SSH
  private key are never copied. A test feeds a laptop home containing all
  of them and asserts the tar stream contains none.

### Laptop config that travels the same way

Not secrets, but carried over the same SSH, laptop to guest, never through
the api (DECISIONS I-195..I-198; `interfaces/guest-conventions.md` "Laptop
config the CLI carries" has the exact paths):

- **git config** (I-195): the laptop's effective global config for the
  checkout (`git config --global --list --includes`, so an `includeIf`
  that picks a work email is flattened in), minus `credential.*`,
  `core.sshCommand`, `ssh.*`, `url.*`, signing (`user.signingkey`,
  `gpg.*`, `commit.gpgsign`, `tag.gpgsign`), proxies and TLS client
  settings, `core.hooksPath`, `init.templateDir`, `safe.directory`,
  includes, and diff and merge tools; and every key that holds a secret
  (DECISIONS I-211): `http.extraHeader` (also per URL, where PATs sit),
  `http.cookieFile`, `sendemail.smtpPass`, `github.token`,
  `hub.oauthtoken`, `core.gitProxy`, and any key whose name ends in
  `token`, `pass`, `password` or `secret`, or whose key or value holds a
  URL password or a known token prefix (counted in one line, never
  shown; I-211). A value that is a laptop path
  missing in the guest, and a `core.pager` or `core.editor` whose command
  is not on the guest's PATH, are dropped and named once. It lands whole
  in `~/.config/git/repose-carried`, included first from `~/.gitconfig`,
  so a key the user sets in the guest's `~/.gitconfig` wins; a key
  removed on the laptop disappears from the guest. `core.excludesFile`
  travels as its contents, to `~/.config/git/ignore`. Carried on `run`,
  and on `attach` when it is run from the project's checkout (the only
  place its `includeIf` rules resolve the way they do for this project).

- **Claude Code config** (I-196): `CLAUDE.md`, the merged
  `settings.json`, `skills/`, `agents/`, `commands/`, `output-styles/`,
  `keybindings.json` and the scripts `settings.json` runs; never
  `.credentials.json`, transcripts, history or any other state
  (`agents.md` has the list and the merge). `settings.json` leaves the
  laptop without `env` (API keys, MCP tokens), `apiKeyHelper`, the `aws*`
  and `gcp*` auth helpers, `otelHeadersHelper` and `forceLoginMethod`
  (DECISIONS I-211), and without any entry whose strings hold a URL
  password or a known token prefix; files named `.env*`, SSH identities
  (`id_ed25519`, `id_rsa.pub`, …),
  `*credentials*`, `*.pem`, `*.key`, `*.p12` never travel from the
  carried directories. `TestCarryClaudeNeverCarriesSecrets`
  plants `.credentials.json` (also inside `skills/`), `projects/`,
  `history.jsonl`, `todos/`, `shell-snapshots/`, `file-history/`,
  `plugins/`, `statsig/`, `~/.claude.json`, an SSH key and Gemini's
  OAuth file in the laptop home, and those settings keys in its
  `settings.json`, and asserts none of them is in the carry stream.

- **Claude Code MCP servers** (I-556): the `mcpServers` of the laptop's
  `~/.claude.json`, user scope and the repository's local scope, with
  every literal credential replaced by `${NAME}` before hashing or
  packing (`agents.md` "MCP" has the classifier). The value stays on the
  laptop; the server names a repose secret, which the user sets with
  `secrets set` or `secrets import --mcp`, so the value reaches the one
  home named secrets have. `TestCarryMCPServers`,
  `TestTemplateMCPSecrets` and `TestCarryClaudeNeverCarriesSecrets` plant
  NEVER- values and assert none reaches the stream, the hash or the guest.

- **`.env` files** (I-197): gitignored `.env` and `.env.*` files in the
  checkout, laptop to guest over the sync's SSH, mode 0600, newer side
  wins by mtime (`sync-at-launch.md`). This generalises the "copied over
  SSH" home to files the laptop holds; the count of homes stays at three.

A part that has not changed on the laptop since the guest last applied it
is not sent: the guest keeps one marker per carried item under
`~/.repose/carry/` (DECISIONS I-206), returned in the sync's first SSH.
The tool logins are one such item (`creds`, I-224): they go again when a
laptop file's content or mtime changes, or when a file they wrote in the
guest is gone (`~/.repose/creds-paths`, checked by the same SSH). A login
done inside the guest is still never overwritten; with nothing sent, it
is kept.

## Kind 2: Claude Code

Never copied, never read by repose. The user logs in inside any one of
their guests, with Claude Code's own `/login`; the file Claude Code writes
is on the user's login share, one directory per user on the host that
every guest of that user mounts (DECISIONS I-278), so every other project
of that user is signed in too. It is the same kind of secret in the same
treatment, the user's own login in the user's own machines; those machines
keep it on the share, and repose never puts it there:

- Where: `/var/lib/repose/users/<user_id>/claude-auth/.credentials.json`
  on the host, bind-mounted over `~/.claude/.credentials.json` in each
  guest. Only that file: `settings.json` and hooks stay per guest, so an
  agent in one project cannot run commands in another.
- Why not in the guest, as before: users open many projects and should
  log in once. Why not copied between guests: copying a Claude credential
  is what Anthropic's terms forbid a platform, and a copy does not follow
  the original's refresh.
- Who can read it: the user's guests, root and `repose-auth` on the host
  (SECURITY.md). Not in snapshots, not in any log, never sent to the api.
- How long: until 30 days after the user's last machine on that host is
  gone. `/logout` in any machine is Claude Code's own.
- One per host: machines of one user on two hosts need one login each.

The fallback is a setup token stored as a named secret. agents.md carries
the reasoning and the Anthropic policy behind it.

## Kind 3: named secrets

`repose secrets set NAME` and the dashboard's secrets page. Stored by the
API as ciphertext in Postgres, encrypted with a per-user data key that is
itself wrapped by an Azure Key Vault key (DECISIONS R3-10). Delivered to the
guest at start and on every change as `/run/repose/secrets/NAME` on a
tmpfs, mode 0400, owner `dev`, and exported into login shells and, through
`BASH_ENV`, into each non-interactive bash, so every command an agent runs
sees the current set (DECISIONS I-475). A value is kept when it differs
from every value guestd delivered for that name (the last 16 per name), so
an `.envrc` or per-command value different from the secret stays.

Why central: an unattended agent needs them when no laptop is connected, and
a stopped guest that restarts at 03:00 for a base bump needs them too. Why
envelope encryption in Postgres rather than one Key Vault secret per value:
Key Vault is priced and rate-limited per operation, and a guest start would
need one call per secret.

Rules that must hold:

- Names match `[A-Z][A-Z0-9_]{0,63}`, except `BASH_ENV`, `ENV` and
  `REPOSE_ENV_GEN`, which the guest uses to refresh secrets. Values up to
  64 KB. Binary values are
  base64 on the wire and raw in the file.
- The API never returns a value. `GET /secrets` lists names and timestamps
  only. The dashboard has no "reveal".
- A `set` on a running guest pushes `UpdateSecrets` and the file is updated
  within 5 seconds; `secrets.env` and `secrets.refresh` are regenerated
  and dev's tmux global environment updated (when tmux runs; herdr has
  no global environment, and a herdr pane's shells and agents get the
  new set the same way, through `BASH_ENV` and the wrappers, I-508).
  Already running processes are
  not restarted; the CLI says so. Their next bash command loads the new
  set, except a variable holding a value guestd did not deliver for that
  name (I-475). Commands run by `sh` rather than bash keep what their
  parent had.
- A `rm` reaches running processes the same way: `secrets.refresh` unsets
  the name where a process holds one of the values guestd delivered for it
  (I-476). Those values stay in `secrets.refresh` (dev 0400, tmpfs) until
  the guest restarts; the public docs tell the user to revoke a leaked key
  at its provider.
- A `rm` deletes the ciphertext row and the guest file. The audit log
  records the action, the name, and never the value.
- Secrets are per project, and per account (DECISIONS I-697; below).
  The same name in two projects is two secrets.
  Each ciphertext is bound to its project id and its name (AES-GCM
  additional data, DECISIONS I-433), so a row copied into another project
  or renamed does not decrypt. Rows written before I-474 were bound to
  the name alone; each api process rewrites them in the bound form in the
  background at start, retrying while Key Vault is unreachable, and the
  api reads the old form for one more release.
  Nothing copies a row between projects: `repose fork` was the only
  caller and is gone (I-1082, which drops the fork halves of I-433 and
  I-474). A project restored under another name gets the account's rows
  and the named rows it is given.
- Secrets appear in no log, no build log, no event summary, no error
  message. Build logs are scanned for every current secret value of that
  project before storage and matching substrings are replaced with
  `[redacted]`, because a Nix build that echoes an environment variable is a
  common way a token leaks into a log that lives 90 days. The scan looks for
  each value whole, its standard and URL-safe base64, and, for a value of
  several lines (a PEM key, a JSON credential), each line on its own except
  PEM armour lines, since logs are stored a line at a time. The error a
  failed build stores (it carries the builder's log tail) goes through the
  same scan, and a fragment holding any of those strings is refused before
  evaluation. Values under 4 bytes are not matched: they would turn
  ordinary words into `[redacted]` (DECISIONS I-440).
- Rotating the Key Vault key re-wraps every DEK without touching
  ciphertext; `repose-admin secrets rewrap` does it and is rehearsed before
  launch.

### An agent asks for one (I-929)

`repose-ask --secret NAME REASON` asks the owner for a named secret.
The owner pastes the value into the dashboard's dialog (the notification
links it; no channel takes a value) or into `repose reply`, and the api
stores it with the same `Secrets.Put`, audit row and UpdateSecrets op as
`repose secrets set`. Same home: the `questions` row keeps the name and
never the value, and the guest's AnswerQuestion carries none. The close
reaches the asker only after the push has finished, so its next command
has `$NAME`. DECISIONS I-929 has the rules and what was rejected.

### Account secrets (I-697)

`repose secrets set|list|rm|import --global` and the dashboard's Settings
page set a named secret once for every project of the account. It is the
same home: a row in Postgres (`account_secrets`, one per user and name),
sealed under the user's data key with the ciphertext bound to the user
and the name (`repose-account-secret-v1`), and delivered only as the
tmpfs files and environment above. Nothing new holds a value.

- A machine's set is its project's secrets plus each account secret the
  project has none of its own for: a project's own value wins on that
  machine. `DecryptForGuest` makes the merge, so create, start, restore,
  `UpdateSecrets`, the fragment refusal and build-log redaction all see
  the same set.
- A set or rm pushes `UpdateSecrets` to every running project of the
  account without its own secret of that name; a stopped one gets the
  set at its next start. The PUT answers how many it pushed to and names
  the projects whose own secret wins.
- `GET /projects/:id/secrets` lists the project's rows alone (its shape is
  unchanged); `GET /me/secrets` lists the account's. The CLI shows both
  on a terminal and marks a name the project overrides.
- Rewrap covers both tables, and one data key serves both.

## Where secrets are not

Not in the repo. Gitignored `.env` files do travel, over the sync's SSH and
never through the API (Kind 1 above, I-197; sync-at-launch.md). Not in the fragment (a Nix expression is a build input,
lands in the world-readable store, and shows in build logs; the pipeline
rejects a fragment containing a string that matches a current secret value
of that project). Not in tmux history the platform can see; the platform
cannot see tmux history.

Not on a host's disk in the clear, with one bounded exception (DECISIONS
I-653): on a host with the guest freeze turned on, a restart writes each
running guest's memory, secrets included, to an image on the host. The
image is encrypted with a key of its own that only the host's identity can
unwrap at Key Vault, never leaves the host, and is removed as soon as the
guest is restored or the image is found unusable, at most 6 hours later.

On a host the customer owns, the Mac appliance (I-1386, I-1394), the same
image is wrapped not by Key Vault, which that host has no identity for,
but by a key the launcher on the Mac keeps as one item in the user's
login keychain; the appliance asks the launcher to wrap and unwrap over a
vsock (`internal/parkkey`), the wrapping key never enters the VM, and the
keychain holds nothing else of repose's: no named secret, no tenant data,
no token, so the three homes stay three. What it covers and what it does
not, stated plainly: an attacker with the Mac's disk alone reads
ciphertext; an attacker with the unlocked Mac and root reads the keychain
item and therefore the image. That is weaker than the fleet's Key Vault
custody and is the price of the customer owning the machine. The item is
not hardware-backed; a Secure Enclave key is its own future decision. The
same six hours apply, and on a Mac they count against the user: hostd
exists there only once someone logs in, so a restart followed by no login
for six hours leaves the image past its age at the next start, and it is
discarded unread. The docs say "log in again within 6 hours" in the same
breath as the power-cut case.

A second exception, the owner's (DECISIONS I-1818): a machine that has
rested paused past its host's freeze line (1 h by default) is frozen, its
memory, secrets included, saved to an image of its own made exactly as a
restart's is (dm-crypt under a fresh key, wrapped by Key Vault or the
launcher's key, never leaving the host), kept until the machine wakes or
is destroyed, with no six-hour limit. A host with no wrapping key, an x86
host of the account's own, never freezes a machine: its rests stay paused,
and nothing is written. A Mac without the appliance freezes a machine as
VZ's save file, which macOS encrypts with a key only the user's unlocked
session can use; it too is kept until the machine wakes or is destroyed,
with no six-hour limit (the owner's ruling, DECISIONS I-1870).

## Depends on

Workstreams 05 (secrets routes, envelope encryption, Key Vault), 03
(`UpdateSecrets` delivery), 04 (`WriteSecrets`), 07 (`secrets` commands,
login sync), 08 (dashboard page), 12 (fragment scan, build log redaction).

## Deferred

The GitHub token's expiry warning and `repose github status` were here
until I-1342 and I-1344 built them ("What the machines use for GitHub"
above). The expiry is read on the laptop, once, from the token the user
pastes, and is used only to warn: the header is still unverified for a
fine-grained token, and a header that answers anything but a future time
is treated as no answer rather than as an expiry.
Per-project LUKS so an operator with root on a host cannot read a stopped
tenant's disk (R3-10 revisit). Keeping one account secret off one project
without a value of its own there (I-697). Copy between projects. Secret versions and rollback.
