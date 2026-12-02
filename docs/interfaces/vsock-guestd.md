# vsock: hostd ⇄ guestd

Inside a guest, `guestd` listens on vsock port 5000. hostd connects once per
guest (CID assigned at create) and keeps the connection; guestd accepts one
connection at a time and drops the older one. Framing: length-prefixed
protobuf (`proto/repose/guestd/v1/guestd.proto`), request/response with
`request_id`, plus unsolicited `Notify` messages from guestd.

No network listener exists in guestd. A fake for hosts without vsock (dev
machines) uses a Unix socket with the same
framing; hostd picks by flag.

## Requests (hostd → guestd)

| Request | Fields | Response | Notes |
|---|---|---|---|
| `Ping` | features (field 1, I-929: what this hostd relays that an older one does not; `question_secret` is `AgentQuestion.secret`, without which guestd refuses `repose-ask --secret`; `connectors` (I-1852) is `AgentQuestion.grant_*` and `WriteConnectors`, without which guestd refuses `repose-ask --grant`) | version, uptime_s, boot_id | also the readiness check after boot; `version` is the guestd *protocol* version (`1` today), which is what hostd compares before sending a request a guest may not know |
| `Freeze` | | | `fsfreeze -f /` on a Nix guest; on an erofs guest `fsfreeze -f /run/repose/rw`, the `vdb` ext4 mount (`/` is an overlayfs, which cannot be frozen; DECISIONS I-1460). guestd sets a 10 s watchdog that thaws if no `Thaw` arrives |
| `Thaw` | | | |
| `Switch` | system_closure, force_reboot, registration (bytes, I-67). **Nix guests only**: an erofs guest answers `unimplemented` (I-1460) | rebooted (bool), needs_reboot (bool), output (capped 32 KB) | loads `registration` (a `nix-store --dump-db` of the closure) into the guest's nix database when present, then runs `<closure>/bin/switch-to-configuration switch`; if the closure's kernel or initrd differ from the running one, responds `needs_reboot=true` and does nothing unless `force_reboot`. Before anything, a closure or registered path an overlayfs whiteout in the guest's upper store dir hides is refused with `store_path_hidden` (DECISIONS I-589; an older guestd said `not_found`) |
| `RegisterPaths` | registration (bytes). **Nix guests only**: an erofs guest answers `unimplemented` (I-1460) | | `nix-store --load-db` of a `nix-store --dump-db` listing, so paths the guest sees through the shared store are valid in its own database; hostd sends the booted closure's listing right after `Ready`, before `WriteSecrets`. Writes `/run/repose/paths-registered` (DECISIONS I-67) |
| `GrowFs` | | new_bytes | `resize2fs` after the host grew the volume: of `/` on a Nix guest, of `/dev/vdb` (mounted at `/run/repose/rw`) on an erofs guest (I-1460) |
| `WriteSecrets` | list {name, bytes} | | writes `/run/repose/secrets/<name>` 0400 dev on tmpfs, rewrites `/run/repose/secrets.env`, `/run/repose/secrets.refresh` and `/run/repose/secrets.state` (formats in `guest-conventions.md`), and pipes `set-environment -g`/`-gu` lines into dev's tmux server with `tmux source-file -`, never as arguments; no tmux server, or a tmux failure, does not fail the request (DECISIONS I-475, I-476). A name in `BASH_ENV`, `ENV`, `REPOSE_ENV_GEN` or `__repose_*` is written as a file and not exported. The list is the **whole set**: a secret present in the guest and absent from the list is removed, which is how `repose secrets rm` reaches a running guest. The three reserved names of DECISIONS I-10 are never removed this way. Validation is per request: one bad name or oversized value rejects the batch and writes nothing (DECISIONS I-30) |
| `WriteConnectors` | connectors (the whole set of `ConnectorDelivery`, shape in grpc-hostd.md "Connectors") | | DECISIONS I-1860. Writes `/run/repose/connectors/mcp.json` (`connectors.GuestFile`), `<name>/sealed` 0400 root and each file as `<name>/<file>` 0400 dev on tmpfs; joins the env of the entries with `env_default` set to the file `BASH_ENV` loads, a named secret of the same name winning (every live entry carries its env for its own shim; field 17, I-1860); sets the git helper (slice D); runs `repose-mcp sync`. A connector absent from the set is removed with its directory. Validation is per request: one bad entry (name outside `^[a-z][a-z0-9-]{1,31}$`, an unknown transport, grant or state, a sealed value over 8 KiB, a file over 16 KiB, an env name outside `[A-Z][A-Z0-9_]{0,63}`) rejects the batch and writes nothing. A guestd before it answers `unimplemented` |
| `SetPrincipals` | list | | writes `/etc/ssh/principals/dev`, reloads sshd |
| `SetupProject` | project_slug, remote_url, tz, lang, project_json | | starts the session unit `project_json`'s `multiplexer` names (`repose-tmux-session.service` for `tmux`, an absent key or any other value; `repose-herdr-server.service` for `herdr`; DECISIONS I-503, `guest-conventions.md` "Session units"), after writing `project.json`. For tmux that unit creates the tmux session named slug in the checkout (`guest-conventions.md` "The checkout"; since I-368 it makes no directory, and a machine with no checkout gets none), `/home/dev/<slug>` as a symlink to the previous slug's checkout on a volume from before I-368 restored under a new name (I-255), git init and `origin` only in a checkout it finds, writes `/home/dev/.repose/project.json` from project_json (the api's record, I-26; built from the other fields when empty, and refused as `invalid` when not JSON). The message is unchanged; `multiplexer` rides inside `project_json`, so an older hostd passes it through and an older api's file, without the key, starts tmux as before |
| `Sample` | | (on an erofs guest the root filesystem figures are statfs of `/run/repose/rw`, the `vdb` ext4 mount, not of the overlayfs `/`; I-1460) GuestSignals + repeated ProcSample (shapes in grpc-hostd.md) + partial (bool) + cpu_pressure_us_total + mem_used_bytes (I-493: the `/proc/pressure/cpu` "some" total since boot, and MemTotal less MemAvailable; 0 when unreadable, never a reason for `partial`) + root_used_bytes + root_size_bytes (I-567: statfs of `/`, blocks less those available to `dev` and blocks, in bytes; both 0 when statfs fails, and absent, so 0, from a guestd older than I-567, which hostd accepts; never a reason for `partial`) | hostd calls every 60 s. guestd walks `/proc` on the call and serves the tmux and Docker signals from a 5 s background refresh, so a sample costs under 20 ms and never forks (DECISIONS I-31). `partial` is set when a signal is missing rather than zero. The same 5 s refresh sets `oom_score_adj` (I-200): -800 for the tmux server and each agent window's agent process, -800 for the herdr server and each agent in its tree (I-505; by binary name, `node` left out, so Gemini CLI under herdr gets no -800, I-535), -800 for `dev`'s `sshd-session`, every `tmux: client` and every `herdr` process and -900 for `dev`'s user manager (I-576), 0 for any other `dev` process holding a negative value; and nice -5 on each herdr server thread, 0 for any other process in its tree below 0 (I-505). Agents come from both multiplexers' sources, unioned (I-504); `tmux_clients` stays tmux's count and is 0 on a herdr machine |
| `Exec` | argv, timeout_s, as_user | exit_code, stdout, stderr | operator only; hostd audits every call. hostd's **own** uses are not operator Execs and carry no `audit_id`: the write-back before a freeze or an idle pause (`sync`, and `sync; echo 3 > /proc/sys/vm/drop_caches` for a guest with the balloon), the clock step after a resume or a wake (`date -u -s @<unix>`), and the read of the next systemd timer elapse before a pause (`systemctl show '*.timer' --property=NextElapseUSecRealtime`, and the same through `systemctl --user -M dev@` for `dev`'s manager). The idle pause adds no guestd request for any of it (DECISIONS I-818): a new one would need the version negotiation line 17 promises and the code does not have, and a guest base rebuild on every machine, so the pause reaches machines that are already running |
| `Shutdown` | timeout_s | | `systemctl poweroff` after flushing |
| `AnswerQuestion` | question_id, status (`answered\|cancelled\|expired\|no_channel\|no_connector\|duplicate\|extended`; `no_connector` closes a `repose-ask --grant` whose connector does not exist or that the project may not use, exit 8; a grant is `answered` with answer `granted`, a deny `cancelled`; `duplicate` is a second grant question for the connector while one is open, exit 7; I-1852), answer, expires_unix (field 4, I-1242) | | closes a question a `repose-ask` is waiting on (DECISIONS I-244); a repeat for a question already closed is a no-op, an unknown question_id is `not_found` (the guest rebooted, and its questions with it). Status `extended` (DECISIONS I-1242) closes nothing: `expires_unix` (unix seconds) becomes the open question's deadline when it is later than the one it has, persisted with the question; `invalid_argument` without `expires_unix`, and from a guestd before the status. The waiting `repose-ask` polls until the question closes, so it needs no telling. The answer is tenant text and is never logged. For a secret question (I-929) guestd keeps no answer but `push_failed`: the secret is stored and its push failed |

| `SayToAgent` | say_id, window, text (4 KB), sender, from_owner | state (`delivered\|waiting`), window, replaced (bool) | puts a message the owner typed with `repose say` into the agent's own tmux window, with the submit script `repose run -w -p` uses (DECISIONS I-752, I-1144). It goes in at once when the agent's hook state is `idle` or `needs_input`, and otherwise waits for the end of the turn, which the watcher's 5 s refresh delivers at: `waiting` says which. `window` empty means the guest's one agent window, whatever it is named, less the windows the trigger registry says hold its own runs while an agent of the user's is running (I-1256, I-1356); `window` may also be the `agent_id` of a Claude Code with no terminal that the agent registry holds an inbox for (its hooks' `CLAUDE_CODE_MESSAGING_SOCKET`), or `claude` when no window has that name and one such Claude runs, and such a Claude counts as one of the user's agents in the empty-`window` pick (DECISIONS I-1766). That message is posted to the session's inbox socket at once, by `guestd claude-inbox` run as `dev` with the request as JSON on stdin (Claude Code refuses a sender of another uid, and the session's token is read there from `<the session's CLAUDE_CONFIG_DIR, else ~/.claude>/sessions/<pid>.*.key`), with `from` `uds:/run/repose/say-<say_id>.sock`, one per message, since Claude Code drops a repeat by sender and text: `delivered`, `window` the agent's name, the `agent_prompted` event carrying the agent's `agent_id`; `not_found` "claude is no longer running" when the session's key file or socket is gone; `internal` when the socket would not take it. Whether Claude Code then holds it for its user is its `crossSessionInbound` setting's, and Claude Code tells the sender nothing; `not_found` when no agent runs or the named window has none, after guestd reads the machine again for a window opened since its last refresh, `invalid_argument` when several run and none was named (the message names them), for empty text or text over 4 KB, and for an agent under herdr, whose panes guestd only reads; `at_dialog` (DECISIONS I-1764) when the bottom of the window's screen shows a dialog the message's Enter would answer (`agentprompt.Guard`: a dialog's footer, then folder trust, Claude Code's `.mcp.json` dialog, or any other such as AskUserQuestion, plan approval and permission prompts; or a setup screen), read in the same shell just before the typing, and when a Claude Code window this guestd saw open has sent no `SessionStart` yet, for 2 minutes after guestd first saw it (after that the screen decides); nothing is typed, nothing waits, and the message names the window, the dialog and `repose attach SLUG -w WINDOW`. One message waits per window: a second replaces it and `replaced` says so. A repeated `say_id` is answered from the record with the message's current state (`delivered` once a waiting one went in), not typed again, across a guestd restart too (`/run/repose/said.json`, the last 64 ids and outcomes, never a message). A window whose agent has sent no hook at all (`running` for that reason) is typed into at once through the guard, not held for a turn end. A delivery emits the `agent_prompted` AgentEvent, whose summary is the sender. The text is tenant content and is never logged |

| `ApplyMenu` | menu (`MenuSpec`, shape in grpc-hostd.md "erofs guests"), replay_after_base_upgrade (bool) | `ApplyMenuProgress {line, done, error_code}`, done true | **erofs guests only**; a Nix guest answers `unimplemented` (DECISIONS I-1460). Makes the guest's packages and services match `menu`: catalog entries by their recipe (`internal/menu/catalog.yaml`: runtimes and CLIs through `mise` or upstream binaries, services through apt and a systemd unit with data under `/var/lib/repose/services/<name>`), `package` items through `apt-get install -y`. It is a state, not a diff: an item an earlier menu had and this one does not is removed, and its service data under `/var/lib/repose/services` is kept. **Idempotent**: the same menu twice changes nothing and answers done. With `replay_after_base_upgrade` (hostd's call at every erofs boot) guestd works only when `/run/repose/rw/.base-upgraded` exists (the initramfs rotated the overlay's upper directory for a new base) or the menu differs from the one it last applied, which it keeps in `/run/repose/rw/menu-applied.json`; otherwise it answers done at once. It removes `.base-upgraded` after a replay that succeeded. **Streaming in this framing**: while it works guestd sends `Notify{apply_menu_progress}` frames whose `Envelope.request_id` is the ApplyMenu's own (the one Notify that carries one), each a line for the user of at most 1 KB, then the Response. The lines are, per item, `installing <item>`, then one `<item>: <step>` line as each step starts (`updating package lists`, `installing N packages (<size>)`, `unpacking`, `setting up` from apt's own output; `installing <tool> with mise`; `downloading <name> <version>`; `starting <unit>`), then the item's ready line or `<item> failed: <reason>` (DECISIONS I-1536); and, from guestd at once and every 30 s until the Response, a keepalive: an `apply_menu_progress` whose line is empty, which hostd shows nobody and which tells it guestd is alive through a step that prints nothing for minutes. hostd gives up on an ApplyMenu (`guest_unresponsive`, "the machine stopped answering while it applied the menu") after 2 minutes with no frame, once a keepalive has arrived; a guestd from before the keepalive sends none and is bounded only by hostd's 65 minutes, past guestd's own 60 (DECISIONS I-1558). guestd runs the apply's `apt-get` in a scope under `repose_menu.slice`, CPU and I/O weight 20 against `user.slice`'s 100, at nice 10 and I/O priority best-effort 7 (DECISIONS I-1560); nothing apt or mise prints is passed on as it is, except apt's last `E:` line in a reason. `error_code` empty is success; `menu_failed` (an item did not install or start; the line names it, and for apt carries apt's last `E:` line with the exit code after it, `ffmpeg-typo failed: E: Unable to locate package ffmpeg-typo (apt-get exited 100)`; another tool's reason is `<tool> exited <n>`; I-1536) and `invalid_argument` (an unknown catalog id or option, an item with both or neither of `id` and `package`, a package name outside `[a-z0-9][a-z0-9+.-]{0,127}`) come with `ok` false and the same code in `Error`. A failed item leaves the ones before it installed; the next ApplyMenu of the same menu tries it again. Package names and lines are tenant content: guestd logs the item count and the code, never a name or a line |
| `SetTriggers` | triggers (the project's whole set; shapes in grpc-hostd.md), agent_relay (field 2, optional, DECISIONS I-1786) | | the set the receiver on 9227 and the runner work from (DECISIONS I-1248). Kept in memory only, as secrets' values are, and re-sent by the api on every start. Each trigger's prompt is a path, never its text. `agent_relay`, when present, is the agent relay's machine switch: guestd writes it into `project.json` (`agent_relay`), keeping every other key, and the relay reads it at the next tool call; absent changes nothing, which is what a hostd or api before I-1786 sends |
| `RunTrigger` | trigger, run_id, source (`clock\|hand`), payload_run, payload_path, dry_run | state (`working\|skipped\|failed`), window, reason | runs the trigger now (I-1252, I-1256): admission (I-1254), then one tmux window `t-<trigger>` with the agent started on the prompt as its own argument (I-780); a run with a payload or headers gets a note after the prompt naming those files (I-1896). A repeat for a run_id already started is answered with that run's state and starts no second agent. `dry_run` runs the gate alone and starts no agent. `not_found` for a trigger this guest does not know |
| `WriteTriggerPrompt` | trigger, workdir, prompt_path, text (bytes) | | writes that trigger's prompt into the machine as `dev` (DECISIONS I-1266), at the path the runner reads it from: relative to the workdir, or absolute. Every directory it makes under dev's home is dev's, as a payload's are. `invalid_argument` for an empty name, path or text, or text over 64 KB, which is the cap the runner reads a prompt file at. This is the dashboard's half of `repose triggers add -p`, which writes the same file over SSH |

## Guest-initiated vsock (DECISIONS I-1844)

The one port a guest dials: CID 2 (the host), port 5300, for a relayed
connector request. guestd opens one connection per request and speaks
HTTP/1.1 on it: `<METHOD> /r/<connector id>/<path>`, with
`Repose-Sealed: <child>` from `/run/repose/connectors/<name>/sealed`,
`Repose-Connector: <name>` (the connector's name, which the proxy's errors
name and which it drops before the upstream and never logs) and none of the caller's `Authorization`, `Cookie`, `Proxy-*` or `Repose-*`
headers. hostd receives it on that guest's own socket
(`<guest dir>/vsock.sock_5300`), adds `Repose-Source: guest=<guest_id>` and
forwards it to the connector proxy (`docs/interfaces/connector-proxy.md`).
guestd retries the dial once a second for up to 10 s, then answers
`proxy_unreachable` to its caller.

## Notifications (guestd → hostd)

`ApplyMenuProgress` (I-1460) is the one Notify that carries a
`request_id`: the ApplyMenu it belongs to. A client that does not know an
ApplyMenu is in flight drops it. Every other Notify keeps `request_id`
empty.

| Notify | Fields | Origin |
|---|---|---|
| `Ready` | boot_id | after network up and sshd listening |
| `AgentEvent` | agent, tmux_window, kind (completed\|needs_input\|error\|agent_message\|agent_done\|agent_prompted\|agent_not_prompted), summary, link_url, link_label (fields 5 and 6, I-931: a `repose-notify --link URL --label TEXT`, checked by internal/msglink), agent_id (field 7, I-1676: the agent's opaque id, as `Sample`'s `AgentProc.agent_id`, for an agent outside any terminal; empty otherwise) | agent hooks via the unix socket `/run/repose/hooks.sock`; `agent_message` is `repose-notify` (DECISIONS I-244), whose agent may also be `shell`, and `agent_done` is `repose-notify --done` (I-688); `agent_prompted` is a `repose say` that reached the agent's terminal, whose summary is the sender's name and never the message (I-1144). `agent_not_prompted` is a `repose say` that waited for the end of a turn and was dropped without going in, because the screen showed a dialog, the window closed or tmux kept refusing; its summary is the sentence the sender reads, never the message (I-1764). Also `completed` for gemini and pi when herdr reports a finished turn (I-504). `tmux_window` carries the agent's key: a tmux window name or a herdr agent key (`guest-conventions.md` "herdr"), at most 64 bytes; the field keeps its name and number (I-504) |
| `AgentState` | agent, tmux_window, state (`working\|idle\|needs_input\|running\|unknown`), agent_id (field 4, I-1676) | on change, debounced 5 s; `tmux_window` as in `AgentEvent`, empty with `agent_id` set for an agent of the agent registry (below), whose end is announced as `unknown`. Since I-694 an agent with prompt hooks is `working` from a `prompt` or `resume` hook to its end-of-turn hook or 2 minutes without output in its tmux pane, `needs_input` from a `needs_input` hook, `idle` otherwise (also before its first hook, and kept across a guestd restart in `/run/repose/agent-hooks.json`); CPU no longer counts. claude and codex are hooked from the start; gemini, pi and opencode once a `prompt` hook from their window arrives; before that, and for any agent without hooks, the state is `running`. herdr's reported state is taken as before |
| `Question` | question_id (UUIDv7, chosen by guestd), agent, tmux_window, text (1 KB), options (0 to 3, 64 bytes each), timeout_s, state (`""` open, else `cancelled\|expired` when the asker gave up or timed out), reason (field 8, I-690: on a close, `terminal` (a prompt to the asking agent), `withdrawn` (`repose-ask --cancel`), `interrupted` (the asker caught a signal), `asker_gone` (no poll for 90 s); empty for an expiry), link_url, link_label (fields 10 and 11, I-931: the ask's `--link`), secret (field 9, I-929: the named secret a `repose-ask --secret` asks for; an AnswerQuestion for it carries no answer, and guestd stores none) | `repose-ask` through the hook socket; agent_id (field 12, I-1768): the asking agent's opaque id, as `AgentEvent`'s, empty for an ask under no agent process and from older guests. Sent when the ask opens, again for every open question on each new hostd connection (the api ignores a repeat), and once more when guestd closes it itself; that close is sent again on each new hostd connection for 10 minutes (the api applies a close only to a pending question). Open questions live in `/run/repose/questions/<id>.json` (root, 0600) so a guestd restart keeps them (DECISIONS I-244) grant_connector, grant_scope, grant_duration_s (fields 13 to 15, DECISIONS I-1852): a `repose-ask --grant CONNECTOR [--scope S] [--for D]`; empty for every other question, and the answer that closes it carries no value |
| `ConnectorAuthFailed` | connector_id | DECISIONS I-1850: a direct connector's provider answered 401 to the token guestd added; hostd relays it as the event `connector_auth_failed`. Ids only |
| `Warning` | kind, detail | kinds: `disk_high` (over 90 percent), `inotify_exhausted`, `docker_down`, `freeze_timeout`, `store_path_missing` (a path in the running system is absent from the share, which means the host GC'd it), `oom` (the kernel killed a process for memory; detail carries the process name), `tmux_down` (no tmux server for `dev`, sent only when `project.json` names tmux or has no `multiplexer`), `herdr_down` (`project.json` names herdr and its socket refused, or answered a protocol below 22, on two refreshes in a row; DECISIONS I-507). Neither is sent before this guestd has run SetupProject, which starts the session unit, or 60 s after guestd started (I-562). A hostd from before I-507 relays `herdr_down` as `guest_other`; hostd and the api take the kind first and the base that sends it ships after. Each kind is sent at most once per 10 minutes. See DECISIONS I-11 and I-29 |

| `TriggerRun` | run_id, trigger, state (`working\|done\|failed\|timeout\|skipped`), reason, summary (1 KB), link_url, link_label, window, started_unix, finished_unix, dedupe_key (128 B), payload_bytes, source, duplicate_of | the runner, at every change of a run's state (DECISIONS I-1256). Every row after the trigger is known carries the event's dedupe key, skips included; a `duplicate` skip also names, in duplicate_of, the run that first let the key in (empty when the key was remembered before I-1898). A run a delivery started is announced with `working` and its run_id, which is how the api learns of a run it did not ask for. Open runs are announced again on each new hostd connection for 10 minutes, as open questions are, so an api restart does not lose a run that is working |

hostd treats every notification as written by whoever is root in the guest
(DECISIONS I-445): `AgentEvent`, `Question` and `Warning` pass a per-guest
budget of 30 at once and one every 2 s after, and are bounded to the kinds,
states and sizes above before they become api events
(`docs/interfaces/grpc-hostd.md`, "Guest-raised events"). A `Warning`'s
detail is not forwarded as sent: hostd keeps the numbers of `disk_high` and
`inotify_exhausted` in the shape guestd writes them and the process name of
`oom`, and drops the rest. The same holds for a `SampleResult`: its agent
list, process list and process names are capped and cleaned (I-446).

## Hook socket

Agents (via their wrappers) POST JSON to the Unix socket
`/run/repose/hooks.sock` (HTTP over unix, group `dev`):
`{"agent":"claude","kind":"completed","summary":"...","window":"claude"}`.
guestd relays as `AgentEvent`. `agent` must be one of the six the platform
ships, `kind` one of `completed|needs_input|error|prompt|resume|session_start|session_end`, and `summary` is truncated
to 1 KB. Since I-1676 the payload may also carry `session_id` (the agent's
own conversation id, `[A-Za-z0-9][A-Za-z0-9_-]{0,127}`) and `inbox`
(Claude Code's `CLAUDE_CODE_MESSAGING_SOCKET` path, as `repose-hook` read
it from its own environment; never the token); an older guestd ignores
both. Since I-1774 a windowless Claude `prompt` from Claude Desktop's
CLI (the process found as the nearest non-shell ancestor, whose comm has
Desktop's `<version>-<build>` shape and whose binary, where its exe link
reads, is in a `ccd-cli` directory) moves `GuestSignals.last_input_unix`
to its time, as a tmux client's input does (I-1272), unless it is a
message guestd delivered to that process's inbox (`Watcher.TakeDelivered`,
I-1766: armed before the post, taken back if the post fails, kept in
`agents.json`, held while the session works and cleared by its turn
end). A prompt from any other process outside tmux (`claude -p` from a
script, a user's own install, the Agent SDK, a Remote Control session)
does not. On a machine whose tmux cannot be read (herdr), a Desktop
prompt in the last 5 minutes is sent as `last_input_unix`, and 0 ("no
answer") otherwise, as before. A `resume` (I-690) is a turn the agent started on its own: it marks
the window `working`, closes no question and is not relayed. A `prompt` (I-690) is not relayed: guestd closes the open questions
asked from the caller's agent process (or, where either has none, from its
window) with reason `terminal`, and marks the window `working`; its
`summary`, if any, is dropped unread. The api treats a guest's `AgentEvent` as guest-sourced whatever it
says (DECISIONS I-441): a kind outside `completed|needs_input|error|agent_message`
is stored as `error`, and an agent outside the six and `shell` as no agent. `window` is optional: without it guestd resolves the calling process's
`$TMUX_PANE` through `SO_PEERCRED`, and failing that relays the event under the
agent name and changes no tmux window's agent state (a herdr pane is not the
tmux window named after its agent). A `window` that starts `herdr:` names a
herdr pane (`herdr:<pane_id>`, sent by `repose-hook` from `$HERDR_PANE_ID`,
DECISIONS I-506): guestd resolves it through its herdr source to the
agent's key and records the hook there; one that resolves to no agent
(no herdr, an unknown pane, an id over 58 bytes or outside
`[A-Za-z0-9:_-]`) is relayed as a window-less hook is, with the agent
name as `tmux_window`, and changes no state. A guestd from before I-506 treats the
value as a tmux window name that matches none, with the same result. The
wrapper for each agent is in `guest-conventions.md`; the payload mapping per
agent is `internal/guestd/hooks` with a recorded fixture per shape in its
`testdata/`.

**The agent registry (I-1676).** A hook with no `window` from a caller in
no tmux pane is an agent outside any terminal repose can see, Claude
Desktop's session first among them (ENG-255). guestd names its process:
the nearest ancestor that is the agent's program (by comm or exe
basename, as for questions), else the nearest ancestor above the hook
that is neither a shell nor a wrapper (`sh`, `bash`, `env`, `timeout`,
`repose-hook` and the like; Claude Code runs a hook as `sh -c` without
exec, measured on 2.1.331). A login, a multiplexer or a service on the
way up (`sshd`, `systemd`, `tmux: server`, `herdr`, `su`, `sudo`,
`guestd`, `cron`) means no agent, and the hook is relayed as a window-less
hook was before. With a process, keyed `pid:starttime`, the hook goes to
the registry and not to the window path: `session_start` makes the
record (`idle`), any other hook makes it if absent and moves its state as
a window's hook does, `session_end` removes it; `completed`,
`needs_input` and `error` are still relayed, under the agent's name as
`tmux_window`, now with `agent_id`; a `prompt` closes the questions asked
from that process. A `repose-ask` from outside every window is recorded
under the same process (I-1768): the nearest ancestor the registry holds,
whose agent also names an ask that sent none or `shell`, else the walk
above; so that prompt closes it. The registry is kept in `/run/repose/agents.json`
(0600, at most 32 records) and read back at start. Each 5 s refresh
drops a record whose `/proc/<pid>/stat` start time no longer matches
(announced `unknown`) and one whose process sits in an agent window's
pane or is a window's own agent process (the window lists it), unless it
is `in_window` (I-1772), and turns a `working` record `idle` after 10
minutes with no hook and no CPU in its process tree. `Sample` lists the
records after the windows, with `agent_id` and no window, and, since
I-1784, `started_unix` (the `btime` of `/proc/stat` plus the record's start
ticks over USER_HZ) and `inbox` (the record holds an inbox socket). No process
number leaves the guest: every `agent_id` guestd sends (in `Sample`,
`AgentEvent`, `AgentState`) is `a` and the first 16 hex digits of
HMAC-SHA256(`pid:starttime`) under a random 32-byte key in
`/run/repose/agent-id.key` (root 0600, made at guestd's first start
after a boot), so an agent keeps its id across a guestd restart and a
reused pid gets a new one. A
`session_end` from a tmux window or herdr pane is answered 204 and
changes nothing; a `session_start` from one marks that window's agent at
its prompt (I-1764: Claude Code sends it after its trust dialog and setup
screens, and `SayToAgent` refuses a Claude Code window this guestd saw
open that has not sent it) and never leaves the guest. A Claude hook from a tmux window whose
caller's nearest `claude` is not the window's own agent process (a session
Remote Control's server spawned, which inherits the server's `TMUX_PANE`)
goes to the registry under that process like a windowless one, marked
`in_window` (I-1772), so the window keeps its own agent's state; the
refresh keeps such a record although it sits in the window's pane. A window hook's `session_id` is kept
with the window and the agent process that sent it, and written to
`/run/repose/agent-sessions` for the restart reopen (`guest-conventions.md`
"tmux"). `SayToAgent` reaches a Claude Code record with an inbox (I-1766);
with no agent window and no such record it answers `not_found` with `AGENT runs outside a
terminal repose can type into`.

The same socket serves `repose-notify` and `repose-ask` (DECISIONS I-244;
`guest-conventions.md` "Messages and questions"): `POST /notify {agent?,
window?, kind?, text, link?, link_label?}` → 204 (`link` and `link_label` are
`--link URL --label TEXT`, I-931; one internal/msglink refuses is `400
invalid_link`), relayed as an `AgentEvent` of kind `agent_message`,
or `agent_done` when `kind` is `agent_done` (any other kind is `400 unknown_kind`);
`POST /ask {agent?, window?, text, options?, timeout_s?, secret?, link?, link_label?}` → `201 {id, state:
open, expires_at, secret?}`, announced as a `Question`; `secret` (I-929) asks
for that named secret instead of a written answer, takes no `options`
(`400 invalid_question`), and is echoed so the caller knows guestd took it
as one. guestd answers `409 secret_not_relayed` until a hostd's Ping has
named `question_secret` in `features`; `GET /ask/<id>?wait=<s>` (at
most 25) → `{id, state, answer?, reason?, expires_at}` once the question closes or
the wait ends, and records the poll; `DELETE /ask/<id>?reason=interrupted|withdrawn`
(default `interrupted`) → 204, closes it `cancelled` with that reason, `409
question_closed` when it is closed already; `GET /ask?scope=mine|all&agent=&window=`
→ `{questions: [{id, state, text, expires_at}]}`, the open ones, the
caller's own by default (asked from its agent process, else its window);
`DELETE /ask?scope=mine|all&agent=&window=&reason=withdrawn` → `{closed: N}`. An agent not
among the six is recorded as `shell`. At most 16 questions may be open at
once (`429 too_many_questions`); guestd expires an open question at its
timeout (default 30 minutes, at most 24 hours). The hook POST to `/` is
unchanged.

**The agent relay (I-1786).** The same socket serves the tools of the
platform MCP server `repose-agents` (`repose-mcp relay`, an agent's own
child): `GET /relay/agents` → `{agents: [{id, agent, name, terminal,
state, reach (typed|inbox|none), can_send, self?}]}`; `POST /relay/send
{to, text, msg_id?}` → `{msg_id, to, state: delivered|waiting}`; `POST
/relay/wait {from?, timeout_s?}` → one event `{kind: message|turn_ended|
needs_input|error|question|not_delivered|timeout, from, from_name,
msg_id?, reply_to?, text?, summary?, message?}`, at most 600 s; `not_delivered` is a message say held for the turn's end and dropped (a dialog, its window closed, tmux kept refusing, a newer message took its place), with `message` the reason and `reply_to` its msg_id. A refusal
is `409 {code, message}`: `relay_off` (`project.json` `agent_relay:
false`), `no_sender`, `trigger_run`, `self`, `hop_budget`, `pair_budget`,
`rate`, `busy`, `no_reach`, `at_dialog`, `replaced` (a second wait from
the same agent), `msg_id_used` (a msg_id this sender already used for
another agent), `not_delivered` (a resent msg_id whose message was
dropped), `not_found`, `invalid_argument`. A wait whose caller goes away
(the MCP client's `notifications/cancelled`) leaves any event that
reached it in the mailbox. The caller is never
named by the body: guestd takes its pid from `SO_PEERCRED` and walks its
`/proc` ancestors (stat, comm, the exe link; the `cmdline` of a Codex or
opencode process only, to tell its shared `app-server` daemon or
`serve --service` from a session's own process) to the first agent
process it lists, a window's or a registry record's; `TMUX_PANE` is not
read. A send is `SayToAgent`'s delivery inside the guest (`Watcher.Say`,
`from_owner` false, the sender's name as `sender`, `say_id`
`relay-<random>`), so it is typed or posted as a say is (an inbox post
with its own `from`), emits the same `agent_prompted` with the sender's
name, and is refused `busy` when another sender's message waits on the
window, unless it answers an agent waiting to hear from this one, which
then gets it in its mailbox. A message handed straight to an open wait,
or brought by a wake, emits `agent_prompted` itself. The target's
turn is reported from the moment say starts typing the message (its SayTyping),
not from when it was queued. msg_ids are the sender's own: their answers,
never the text, are kept by sender and id in `/run/repose/relay-ids.json`
(root 0600, `version` 2, the last 1000; a version-1 file is dropped).
Mailboxes and waiting relay messages are memory only; a guestd restart
breaks every open wait, which `repose-mcp relay` answers as
`relay_restarted`. A guestd before this answers the GET 405 and the POSTs
`400 unknown_agent` (the hook catch-all), which `repose-mcp relay`
reports as a base without the relay.

## Failure behaviour

- If hostd loses the connection, it retries every 2 s; after 60 s the guest is
  marked `guestd_ok=false` in samples and an alert fires; the guest keeps
  running.
- A guest the idle pause has paused is **not** a guest that lost guestd
  (DECISIONS I-818): guestd is paused with it. hostd asks a resting guest
  for nothing, keeps `guestd_ok` true in its samples and raises no
  `guestd_lost`; every caller that needs an answer wakes the guest first,
  and the one caller that must not -- the sampler -- repeats what the
  guest last said. Nothing inside a paused guest produces a notification,
  so none is lost; one already in guestd's queue waits out the pause.
  hostd does not dial a resting guest either (DECISIONS I-1228): a
  connect to a paused VM is not refused, it waits in the hypervisor's
  socket backlog and lands on guestd at the resume, each one replacing
  the connection before it, so a hostd that restarted under a resting
  guest and retried for the length of the rest would hand guestd one
  dead connection per retry in the second the guest came back. A monitor
  without a session dials once the wake clears the mark, and a wake whose
  session ends under it takes the next session once before it fails.
- A `Freeze` without a `Thaw` within 10 s thaws itself and returns a
  `Warning{kind:"freeze_timeout"}`.
- `Switch` output is always returned, even on failure, and failure leaves
  the previous system active (switch-to-configuration semantics).
- A request this guest's protocol version does not know is answered
  `invalid_argument` with the version in the message, so a newer hostd
  degrades per request instead of failing outright.
- A request this guest's runtime does not have (`Switch` and
  `RegisterPaths` on an erofs guest, `ApplyMenu` on a Nix guest) is
  answered `unimplemented` (DECISIONS I-1460). hostd never sends one; the
  code is what a mistake reads as.

## Dev mode and the client

`guestd --dev-socket <path>` serves the same framing on a unix socket, for
tests and for machines without vsock. `guestd call <request> [json]` is the
client side of this document: it is what the NixOS VM test drives and what an
operator uses on a guest that has lost hostd (`ops/RUNBOOK.md`, "Guest
unresponsive"). hostd's own client is `internal/hostd/vsockrpc`, reached through the typed
`Session` of `internal/hostd/vsockclient`; `internal/vsockrpc` is the
guest's server and `guestd call`.
