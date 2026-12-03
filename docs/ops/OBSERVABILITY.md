# Observability, for operators

Signal locations, how to look at one project, and the fields that must
never be in a log. The design rules and the full metric list are in
`../workstreams/10-observability.md`.

## Where things are

```
hosts (NixOS)          journald ─▶ Fluent Bit ─▶ Loki  (labels host, component, service_name; guest_id for console and guest@/virtiofsd@ units)
                       hostd :9101 /metrics, node_exporter :9100,
                       Fluent Bit :2021 /api/v1/metrics/prometheus  ◀─ Prometheus scrape over WireGuard
edge (NixOS)           gateway :9102 /metrics; journald ─▶ Fluent Bit ─▶ Loki
Coolify VM (Ubuntu)    api, web containers: stdout ─▶ Coolify log drain ─▶ Loki
                       api :9103 /metrics ◀─ Alloy on the Docker network ─▶ remote_write to Prometheus (I-960)
                       connector-proxy :9105 /metrics, published on 10.255.255.1 only (I-1864)
                       alloy :12345 /metrics, node_exporter :9100  ◀─ Prometheus scrape over WireGuard
Postgres               meter_samples, proc_samples, rest_verdicts, usage_hours, events, audit_log (read with psql, or a Grafana datasource the owner adds by hand)
personal server        Loki, Prometheus, Grafana (evaluates the alerts and notifies the owner)
```

Every exporter binds the host's WireGuard address and nothing else; a repose
binary refuses a metrics address that would bind every interface. The files
that configure the personal server are in `ops/` and its README has the
install order; `docker compose -f ops/dev/docker-compose.yml up -d` is the
same Grafana and the same dashboards locally, with no data.

Nothing observability-related runs on hosts beyond Fluent Bit and the two
exporters, and nothing is reachable from the internet: every scrape and
ship goes over the edge's WireGuard.

## Looking at one project

1. `repose-admin projects show <id-or-slug>`: state, host, class, last
   snapshot, current signals. Start here. It prints no cost: plan-v1
   prices nothing, so every cents column in `usage_hours` is zero, and
   the row that read them printed `$0.00` for every project (I-808). What
   an account owes is its plan, its egress against the allowance, and the
   disk its projects hold: `repose-admin billing show <handle>`.
2. Grafana "Per-guest resources", variable `project_id`: CPU, memory, net,
   disk, and the signals timeline (sessions, tmux clients, agent state)
   from `meter_samples`.
3. Logs. Loki queries:
   - hostd events for the guest: `{component="hostd"} | json | guest_id="<guest id>"`
   - the guest's console: `{component="console", guest_id="<guest id>"}`
   - api requests: `{component="api"} | json | project_id="<id>"`
   - gateway sessions: `{component="gateway"} | json | event=~"session_.*" | project_id="<id>"`
   - webhook deliveries: `{component="gateway"} | json | event="webhook_delivery" | project_id="<id>"` (DECISIONS I-1110). The line carries `route_id`, `status`, `outcome`, `ms`, `bytes_in`, `bytes_out` and `source_prefix` (the /24), and never the path, which holds the token, nor the query, a header value or a body byte
   - trigger runs: `{component=~"api|guestd"} | json | event="trigger_run" | project_id="<id>"` (DECISIONS I-1248..I-1262). The line carries `trigger_id`, `run_id`, `source` (`route|clock|hand`), `state`, `reason` (the bounded enum of `features/triggers.md` §4, or for a file failure one of `permission|missing|no_space|read_only|io`) and `ms`, and never the trigger's **name**, its prompt or prompt path, a payload byte, a gate's command or its stderr, or the agent's summary. A file error's own text is not logged either: every path under a trigger holds the trigger's name. A prompt the dashboard typed adds `bytes` to the same event when the api sends it and when the machine writes it (I-1268): the size is a number, and the text, the trigger's name and the path it went to are none of them log fields
4. Builds: `repose-admin ops list --project <id>` then `ops log <op id>`
   for the full Nix output (stored in `build_logs`, not Loki).
5. Events the user saw: `select ts, kind, agent, summary, delivered from
   events where project_id = ... order by ts desc`.

## Looking at one host

Grafana "Host capacity", variable `host_id`. Then on the host itself:
`systemctl list-units 'guest@*'`, `lvs vg-guests`, `nft list counters`,
`journalctl -u hostd -f`.

Capacity (DECISIONS I-738): `repose_host_mem_reserved_bytes` and
`repose_host_mem_free_bytes` are memory, and `repose_host_cpu_cores` with
`repose_host_load1` are CPU. `cpu_cores` is the host's physical cores, not
its SMT threads, because busy guest vCPUs per physical core is what
`HostCPUSaturated` divides and what the typing latency follows;
`sum(rate(repose_host_guest_cpu_seconds_total[5m]))` is the numerator.
`load1` is the same number the heartbeat puts in the `hosts.load1` column,
exported because Prometheus scrapes exporters, not the database.

Burst cores (DECISIONS I-1126, I-1798), on a host with
`repose.host.burst.enable` and nowhere else: `repose_host_burst_gate_open`
is 1 on every such host since I-1798 removed the gate, and goes with the
next release. `repose_host_burst_cap_millicores` is the cap the controller
last wrote, in thousandths of a core, 0 for none: guests allowed to burst
run uncapped, and a cap at the base marks an account past its allowance or
a resting guest. Throttling on a guest that should be uncapped shows in its
cgroup's `cpu.stat nr_throttled`.
`repose_host_burst_cpu_seconds_total{class}` is the CPU time guests took
above their base, which is the quantity a plan's allowance is in
(I-1128). None of the three carries a guest id; which guest is in the
`burst` log line.

Base images (DECISIONS I-1478, I-1500). A host that runs erofs guests
keeps their base bundles in `/var/lib/repose/images/`, and hostd exports
the cache and what kind of host it is. The Base images row of "Host
capacity" reads the first four. No series carries a guest id, a path
inside a guest or a URL; the fetch URL is in neither a label nor a log
field.

| Series | Labels | What it is |
|---|---|---|
| `repose_host_info` | `nix_mode` (`on`, `off`), `erofs` (`on`, `off`), `version` | 1 for each hostd, from hostd's flags at start (I-1484). `nix_mode` is off with `--nix-mode off` or no `nix` on PATH; `erofs` is off with an empty `--images-dir`. `StoreFull` and `BuildQueueStuck` skip a host with `nix_mode="off"` |
| `repose_host_base_image_bytes` | none | bytes the cache holds on disk. Over 8 GiB for an hour is `BaseImageDiskHigh` |
| `repose_host_base_image_versions` | none | bundles in the cache, one per base version and arch |
| `repose_host_base_image_fetch_duration_seconds` | none (histogram) | one bundle's whole fetch that finished, its three files together; a start on a base the host does not hold waits for it |
| `repose_host_base_image_fetch_errors_total` | `reason` (`checksum`, `status`, `stall`, `network`, `disk`) | file fetches that failed. Any increase in 30 minutes is `BaseImageFetchFailed` |

The "Builds" dashboard and the store panels read Nix guests only: an
erofs guest applies a menu and builds nothing.

Is the kernel one you can trust (DECISIONS I-1010)?
`repose_host_kernel_tainted{reason}` is the kernel's own latched verdict:
`die`, `machine_check` and `bad_page` page as `HostKernelTainted`, and
`soft_lockup` and `warn` are exported and alert on nothing. Read it
differently from `KernelOops`. KernelOops counts log lines in a 10-minute
window, so it goes green eight minutes after a fault while the host is
still faulting; a taint bit is set by the fault and stands until the box
reboots. On 2026-11-02 that difference was 8 minutes of alert against
3 h 48 m of host nobody should have trusted. **All five reasons reading 1
means hostd could not read the taint word**, not five faults: the gauge
says "latched, or cannot be ruled out", because a verdict nobody can read
is not a clean one. `repose_host_panic_on_oops` beside it is whether an
oops reboots this host or is survived (I-984), read back rather than
assumed, because I-988 was a knob that `/proc/cmdline` carried and the
kernel refused.

The boot-time facts (DECISIONS I-1010): `repose_kernel_check{check}` comes
from node_exporter's textfile collector, written every minute by
`repose-kernel-check`. `large_hash_linear` is this boot's `Dentry cache
hash table ... linear` line, read positively; `cmdline_recognised` is the
absence of `Unknown kernel command line parameters`.
`HostKernelAssertFailed` also fires when the series is absent on a scraped
host or the file stops being written, because an absent series is green by
default and `/var/lib` outlives a boot.

The guest park (DECISIONS I-652, I-796): a park that leaves a running
guest skipped costs that guest everything it was running, because a host
restart then boots it cold. Every path that does so counts
`repose_host_guest_park_skipped_total{reason}` and logs at Error with
the event `guest_park`. `reason` is `estimate` (the snapshot would have
outlasted `repose.host.park.deadline` at the host's
`writeRateMBs`), `deadline` (the deadline passed before the snapshot
started), `no_room` (the thin pool), `failed`, `no_key` (Key Vault),
`busy` (another park or unpark held the lock) or `locked` (a Mac whose
screen is locked, where a save fails and can end the VM, I-1682). `GuestNotParked` reads
it over 6 hours and names the reason; the runbook's section is the
arithmetic to check before raising the deadline. The
`guests parked` line carries `parked`, `skipped`, `guests` and
`duration_ms`, which is what says whether the deadline was the limit.

`repose_host_guest_unpark_discarded_total{reason}` is the other half of the
same loss: a guest the park saved whose image the next start could not
give back cold boots with its agents gone exactly as a guest the park
skipped does. `reason` is `incomplete`, `too_old`, `changed`, `no_key`, `failed`
or `window`; `GuestImageDiscarded` reads it and the event is
`guest_unpark`. A guest that stopped, moved host or came back running on
its own is not counted: nothing was owed to it.

Both are *running totals*, not what one hostd saw. A shutdown park's
counter is never scraped, because the host goes down behind it, and a
unpark's is raised before the metrics listener is up, so either one counted
per process would publish the same number after every reboot -- and
`increase()` reads a repeat as no rise, which is how the same guest lost
at every restart alerts once and then never again. hostd keeps the totals
beside its park records (`/var/lib/repose/hostd/freeze/.tally.json`, a
path that keeps the pre-I-1002 name on purpose)
and publishes them at each start, so the series only ever rises.

The idle pause (DECISIONS I-818): a running guest nobody is using has its
vCPUs paused, and `repose_host_guests_resting` is how many on the host are
in that state. `repose_host_guest_pause_total{reason,result}` counts
`PauseGuest` commands alone: its `reason` is what asked for the *pause*
(`idle` for the api's rule, `operator` for `hostd pause`) and its
`result` what came of it (`paused`, `refused` for a `why_not` the api
retries, `failed`). The reason enum is shared with the wake side, so the
wake words (`connect`, `op`, `answer`, `keep_awake`, `timer`, `command`,
`other`) exist on this counter at zero and must not be read as wakes.
A wake's reason and result are the api's
`repose_api_resting_wake_total{reason,result}`: `reason` is what reached
the machine (`connect` a session through the gateway, `op` an op's wake
phase, `answer` an answer carried to a waiting agent, `keep_awake` the
switch being turned on) and `result` is `woken`, `awake` (nothing to
wake) or `failed`, so
`sum by (reason) (increase(repose_api_resting_wake_total[1h]))` is the
breakdown of wakes by what asked for them.
`repose_host_guest_wake_seconds` is
the wake hostd measured and `repose_host_guest_wake_failed_total{reason}`
the step a wake failed at (`resume`, `guestd`, `state`, and `save_lost`
for a frozen guest whose save could not be read back, I-1818), which hostd
sees only for a wake that reached it. `repose_host_guest_freeze_total{result}`
counts freezes of guests resting past the freeze line (`frozen`,
`no_room`, `failed`; I-1818), and `guest frozen` logs `save_ms`,
`total_ms` and `image_bytes`. The event is
`guest_resting`, and a failed wake logs at Error with the step as
`phase`. Two things to know before
reading anything else about a frozen guest: its sample keeps `guestd_ok`
true and repeats the last signals hostd read, so it is never in
`repose_host_guestd_lost` and `GuestdLost` cannot fire for one; and its
state stays `running`, so `repose_host_guests{state}` and the billing
rollup count it exactly as a busy guest. A frozen guest's CPU series goes
to about zero while its memory series does not move, which is the pair to
look for in "Per-guest resources" before concluding a machine is wedged.

Before a host is switched on, the rule still runs for its machines and
says what it would have done (I-844):
`repose_api_resting_candidates{result="would_rest"}` is how many machines
it picked this minute and left alone, and
`increase(repose_api_resting_candidate_minutes_total{result="would_rest"}[7d]) / 60`
is the machine-hours a week of them adds up to. That is the number the
feature is argued from -- the proposal estimated 29 to 48 percent of
running time from three accounts -- so read it for a week before asking
for `repose.host.pauseIdle` on a host that carries anyone. Loki
`{component="api"} | json | event="resting_rule"` writes one line each
time the picture changes.

Why one machine stayed warm (DECISIONS I-1152). The two counters above
say how much of a fleet would rest; they do not say what held any
machine back, and the rule kept no record of it, so "I'm not attached,
the agent is idle, but the machine is still running and not frozen" had
no answer after the fact. The rule now writes its verdict down. One row
in `rest_verdicts` per running machine per five minutes, from the rule's
own tick (no second timer): `blocked_by` is the column to read, the one
condition that kept the machine awake, and `would_rest` is the rule's own
yes or no beside it.

`blocked_by` is lower_snake and bounded. The rule's own terms are
`resting` (the machine IS frozen; the launch query leaves it out of the
warm minutes), `host_unreachable`, `host_not_ready`, `keep_awake`, `op`,
`question`, `session` (a gateway session, which is what an attach, a held
forward and a browser viewer all are), `too_young`, `samples_missing`
(the sampler, not the machine), `attached`, `agent_working`,
`guestd_down`, `cpu`, `net` and the catch-all `not_quiet`. Past the rule
there are two more: `host_no_pause`, the rule saying yes on a host that
does not take pauses (I-844's dry run), and `host_<why_not>`, the rule
saying yes and hostd refusing the pause with its own word
(`host_timer_due`, `host_command_in_flight`). Several terms can be true
at once; `blocked_by` names the first in that order and the counts beside
it say what else was true -- `samples_seen`, `samples_quiet`,
`attached_max`, `agents_working`, `guestd_down`, `cpu_ns_max`,
`net_bytes_max`, `ops_open`, `sessions_open`, `questions_open`,
`host_pauses`, `keep_awake`, `why_not`.

The row copies nothing from inside a guest. The signals stay in
`meter_samples` and the process names in `proc_samples`; `sample_ts` is
the newest sample the verdict read, so a join on `(project_id,
sample_ts)` gives both. `ops/sql/launch.sql` Q13 is that join: for the
last 14 days, the running-but-not-frozen minutes per machine by
`blocked_by`, with the three processes that spent the most CPU in those
minutes. A failure to read or write a verdict logs `resting_verdict_fail`
at Error and never delays a pause; no dashboard panel reads the table,
because the question it answers is per-project and Prometheus may not
carry `project_id`.

## The launch numbers

Liveness was instrumented and margin was not: before I-800 no dashboard
and no alert read `repose_api_seats_total`, and no revenue figure existed
anywhere. Three places answer the money questions now.

1. Grafana "Billing", row **The money**. MRR and what is in trial; seat
   **fill** (`seats_held / seats_total`, the margin number: ladder C
   clears an AX162-2 at 22 of its 30 Solo seats, so 75 percent is break
   even) and seat **use** (the memory actually running over the memory the
   sold seats may run, which is capacity bought and idle); and the three
   seat lines, delivered, sold and running.
2. `ops/sql/launch.sql` (I-804). Thirteen queries for what cannot be a
   Prometheus series because it is per-account: signups and how many ever
   ran a machine, the trial funnel by plan, activation in the product's own
   terms, the subscribers who have gone quiet, cohort retention, the
   founding offer's burn, the plan mix with its waiting downgrades, MRR
   that left, the dunning list, the waitlist's throughput and what it
   wasted, disk against the plan, the ops still open, and the
   running-but-not-frozen minutes by what kept each machine awake (I-1152).
   Run them with `psql "$DATABASE_URL" -f ops/sql/launch.sql`, as
   `grafana_ro`.
3. The daily digest (I-810): `ops/digest/digest.py`, a timer on the
   personal server, one email at 08:00 with the eight numbers worth
   reading every day in the launch window. It sends through the same SMTP
   password Grafana's alerting uses, so it adds no secret. A source that is down
   prints `?` and the rest of the message still goes.

Activation is the one of these the product is sold on: `usage_hours` keeps
`attended_seconds` and `unattended_agent_seconds` per project-hour (I-806),
so "the agent kept working after the laptop closed" is a number. It cannot
be backfilled -- `meter_samples` is kept 90 days and `usage_hours` for
ever -- which is why it shipped before launch rather than after.

Triggers (DECISIONS I-1248..I-1262):
`repose_trigger_runs_total{kind,state}` counts every run the api
records, where `kind` is the door it came in by (`route`, `clock`,
`hand`) and `state` how it ended, and `repose_trigger_run_seconds` is a
histogram of a finished run's duration. The label is `kind` and not
`source` because §5's low-cardinality list is fixed and `source` is not
on it. Both are registered beside the webhook metrics. There is
no third metric for a queue depth, because there is no queue: a queue in
the guest had no row the api could read, so nothing could have exported
it (I-1254).

Billing (DECISIONS I-289, I-604): `repose_api_billing_webhook_total{kind,result}`
counts Polar webhook deliveries (`ok`, `duplicate`, `ignored` for an
event about a customer or product repose does not know (I-678),
`bad_signature`, `error`), `repose_api_billing_overage_charges_total{result}` the egress
overage events sent to Polar's meter, `repose_api_billing_gate_refused_total{reason,plan}` the
`payment_required` refusals (the plan since I-802, which separates an
upgrade from a plan shape that is wrong), `repose_api_billing_subscriptions_total{plan,status}`
the subscription events applied and `repose_api_billing_stops_total{reason}`
the machines the api stopped for billing. The log lines are
`webhook_received` (kind, result), `overage_charged` (user_id, result,
cents, gb), `gate_refused` (user_id, reason, plan) and `disk_over_plan`
(user_id, plan; once a period, with its email, I-585): never the body of a
webhook, an email, a card or an amount a tenant typed.

The dashboard's browser view (DECISIONS I-1216):
`repose_api_browser_views_total{result}` counts the streams the api
carried by the outcome they closed with (`closed`, `idle`, `cap`,
`budget`, `too_large`, `error`, `refused`) and
`repose_gateway_view_requests_total{result}` the edge relay's answers
(`relayed`, or one of the `view_*` refusals). Neither carries a
`project_id`: this registry refuses that label at registration, so the
per-project figures live in the `browser_view_open` and
`browser_view_close` log lines and nowhere else.

`repose_api_subscriptions{plan,status}` is the live subscriptions and
`repose_api_mrr_cents{status}` the plan revenue a month they stand for
(I-802). Both are set from the minute tick, which runs in `api-grpc` alone (the
ticks live in the grpc arm of `App.Run`), so they are scraped on its
published port and not through the HTTP process's Traefik route. Read
them with `max()`, never `sum()`, so a second instance cannot double
them. MRR is the api's reading of the `subscriptions` table at
the plan table's prices, with the founding discount taken off while it
runs; Polar is the ledger of what was actually charged, and the two are
reconciled by hand. It is right only while one list price per plan is
live, because no price is stored per subscription
(`proposals/2026-10-11-price-level.md` §6).

The fleet as a whole: `repose_api_seats_total` and `repose_api_seats_held`
are the seats (8 GB running at once each, DECISIONS I-290; per ready host
the smaller of its 8 GB blocks and what its cores can serve, I-739,
I-784) and those held by live subscriptions and unexpired invitations; `repose_api_waitlist_waiting`
is the users waiting for one, `repose_api_waitlist_joined_total`,
`_invited_total`, `_converted_total` and `_expired_total` the traffic
through the list. The api logs `waitlist_join` (user_id, position),
`waitlist_invite` (count) and `waitlist_expire` (count), never an email
address. `repose-admin seats` and `repose-admin waitlist list` name them.

Named secrets: at start every api process rewrites the secret rows still
bound to their name alone in the project-bound form (DECISIONS I-474) and
logs `secrets_reseal` (resealed, refused, failed, pass) after each pass,
`secrets_reseal_fail` (code, err; and resealed, refused, failed when the
pass got as far as the rows) before a retry, and at the end one of two
lines. `secrets_name_only_none` (refused): a pass at least 15 minutes
after start found no row left to rewrite and none it could not read,
which is the signal that step 3 of I-433 (dropping the name-only read
path) can ship. `secrets_reseal_incomplete` (failed, refused, warn): two
passes in a row skipped the same number of rows because Key Vault would
not unwrap their data key (a disabled or purged key version, a corrupt
`dek_wrapped`); step 3 waits until those rows are repaired or deleted and
an api restart logs `secrets_name_only_none`. `code` is
`key_service_unavailable` when Key Vault does not answer
`CurrentVersion` or three distinct data keys in a row fail to unwrap, and
`db` when Postgres fails, including when the pass cannot take its lock.
`refused` counts rows left as they are: name-only rows under the
platform's data key outside the platform project, and rows that open in
neither form. `failed` counts rows skipped because their data key did not
unwrap. No line carries a name, a project or a value.

## Looking for abuse

Grafana "Abuse": fleet-wide top `comm` by CPU over 24 hours, top projects
by egress, guests at 100 percent CPU with zero sessions for over 24
hours, blocked outbound attempts by reason, and the api's automatic stops.
A miner is a `comm` you do not recognise at the top of the first
panel. Confirm with `repose-admin exec <id> -- ps -o comm,pcpu --sort
-pcpu | head` (audited), then the runbook's "Suspend a user".

Some of it is automatic (DECISIONS I-238..I-240). The host drops a
guest's tcp 25, the mining-pool ports and new flows over 200 a second,
and counts each per guest: `repose_host_egress_blocked_total{reason}`,
`repose_host_egress_blocked_guests{reason}` (the EgressBlocked alert), and
an `egress_blocked` hostd log line naming the guest, never an address. A
sample naming a known miner stops the guest with a snapshot
(`repose_api_abuse_stops_total`, MinerStopped, `abuse_stop` in the api's
log, `repose-admin abuse list`); a third stop in 24 hours holds the
project until `repose-admin abuse clear`. Six hours at full CPU with no
session, tmux client or agent is BusyUnattended. The user is never
suspended automatically.

## The connector proxy

The connector proxy (`component=connector-proxy`, DECISIONS I-1836,
I-1864) is the one process that sees a relayed connector's credential,
for one request at a time. Its lines and hostd's forward lines carry ids,
outcomes, sizes and durations, never the request.

| Line (`event`) | Where | Fields |
|---|---|---|
| `connector_proxy_request` | proxy, every relayed request | `outcome`, `status`, `host_id`, `guest_id`, `connector_id`, `project_id`, `grant_id`, `sid`, `bytes_out` (sent to the provider), `bytes_in` (its answer), `duration_ms` |
| `connector_proxy_manage` | proxy, every management call from the api | `route` (`/v1/check`, `/v1/mint`, ...), `outcome` (`ok` or the error code) |
| `connector_proxy_key` | proxy, start and rotation | `outcome` (`created`, `unwrapped`, `rotated`, `retry`, `rotate_failed`), `key_id`, `cert_fingerprint` (the public key's) |
| `connector_proxy_state` | proxy, the 5 s pull of the api's lists | `outcome` (`pull_failed` once when it starts failing, `fresh` when it recovers) |
| `connector_proxy_event` | proxy, an `auth_failed` or a minute's egress it could not post | `outcome` (`post_failed`, `egress_post_failed`, `egress_posted`), `connector_id` |
| `connector_forward` | hostd, per guest | `guest_id`, `outcome` (`bound`, `closed`, `relayed`, `proxy_unreachable`, `busy`, `bad_request`, `bind_failed`), `status`, bytes, `duration_ms` |
| `connector_auth_failed` | hostd | `connector_id`: a direct connector's provider refused guestd's token |

The request outcomes say which check failed: `allowed`, `stale` (the
api's lists are over 30 s old: every relayed request is refused until
the api answers again), `wrong_guest`, `wrong_connector`, `no_seal`,
`bad_seal`, `bad_mac` (a blob the proxy did not make: someone sealed
their own), `expired`, `revoked`, `discovery` (an OAuth path, answered
404), `upstream_401` (the connector's token stopped working; the api
marks it broken), `upstream_401_path` (a provider 401 moments after the same credential worked: the path's refusal, answered 403, nothing marked broken), `not_placed` (the guest is not in the api's placements yet: `grant_pending`), `bad_method` (CONNECT, TRACE, TRACK), `host_refused` (a lost or retired host, or a certificate serial the api no longer lists for it), `upstream_error` (the provider did not answer, or its
address is not public), `bad_request`, `forbidden` (a certificate that
may not use the route).

Each project's relayed bytes go to the api once a minute as `egress` events and count toward its egress (I-1864).

**Never in these lines:** the request's path or query (a path can name a
tenant's resources), any header, the body, the connector's name (the
user chose it) or its URL.

Metrics (`internal/obs/metrics`): `repose_connector_proxy_requests_total{result}`,
`repose_connector_proxy_bytes_total{direction}`, `repose_connector_proxy_discovery_total`
(what proposal §8.5's per-agent test reads), `repose_connector_proxy_forbidden_total`,
`repose_connector_proxy_manage_total{route,result}`, `repose_connector_proxy_mints_total{kind}`,
`repose_connector_proxy_revokes_total{kind}`, `repose_connector_proxy_sweeps_total{kind}`,
`repose_connector_proxy_key_events_total{kind}` (one `unwrapped` per key at each start,
matching Key Vault's audit log) and `repose_connector_proxy_state_age_seconds`, which
is the number to alert on: above 30, relayed connectors are down.

## Log field rules

Every line: `ts`, `level`, `component`, `event`, `msg`. Context when it
exists: `request_id`, `command_id`, `op_id`, `project_id`, `guest_id`,
`host_id`, `user_id`, and bounded enums (`state`, `reason`, `kind`,
`class`, `result`), counts, byte sizes, durations in milliseconds.

**Never in a log field, a metric label, a trace attribute, or a build log
line stored by us:**

- prompts, agent output, terminal contents, anything typed in a guest
- process command-line arguments or environment variables (process
  *names* are fine, that is the documented sample)
- file paths inside a guest (`/home/dev/todo-app/src/secret.ts` is a
  tenant's business)
- secret names together with values; values ever
- tokens, JWTs, refresh tokens, certificate bodies, private keys, join
  tokens
- user email, GitHub login, handle (use `user_id`)
- git remote URLs (they can carry embedded tokens); log `project_id`
- user IP addresses and user agents (the gateway may keep a per-IP
  counter in memory for rate limiting; it does not log the address)
- card details of any kind, including last four (Polar holds the card; the api never sees it)
- a webhook URL's path or query: the path holds the route's token, which
  is a credential (I-1110). Log `route_id`
- a browser's push endpoint, its `p256dh` or `auth` key, or the VAPID
  private key: the endpoint is a capability URL anyone can post to
  (I-1926). Log `device_id`
- a trigger's name, its prompt, its prompt path, its gate command, a
  gate's stderr, a payload byte or a run's summary (I-1248). The name is
  the user's own word and the rest is what they wrote or what a stranger
  sent: log `trigger_id` and `run_id`, and keep the gate's line and the
  summary in the run row, which is tenant content the owner reads
- a browser view's ticket, or its sha256: it is a bearer credential for a
  live desktop (I-1216). Log `ticket_id`, the row's opaque id
- the guest's per-boot VNC password, in any form, on any leg of the view.
  It exists in the edge relay's memory for one handshake and nowhere else
- any byte of the view's RFB stream. A framebuffer rectangle is the
  contents of a tenant's screen: no hexdump on an error path, no first-N
  bytes in a parse failure, no frame in a trace attribute
- clipboard text. The dashboard view moves it only on a click, through
  its panel (I-1216), and RFB cut-text messages are literally what a
  tenant typed or copied, so they are never logged, buffered to disk, or
  counted by content -- in either direction, the watcher's paste
  included, which crosses the relay like any other frame

`internal/obs` enforces the rules in code (in three packages, so that guestd links a logger and not an exporter:
DECISIONS I-59):

- Every logger comes from `obs.NewLogger`, which puts `component` on the line
  itself, so a call site cannot omit it, and replaces the value of any field
  named `token`, `secret`, `password`, `authorization`, `cert`, `key`,
  `email`, `handle`, `remote_url`, `prompt`, `args`, `argv`, `env`,
  `cmdline`, `command_line`, `user_agent` or `ticket` with `[redacted]`.
  Matching is on a *substring* of the field name, so `access_token` and
  `user_email` are caught without being listed; an exact-name allow list
  beside it keeps the bounded ids readable, which is why `cert_serial`,
  `key_id`, `token_used` and `ticket_id` still read. (This paragraph said
  "the exact name" until I-1216, where the difference mattered: adding
  `ticket` to the list redacts `ticket_id` too unless the allow list
  carries it.)
- Every metric comes from a registry `internal/obs/metrics` built, which
  refuses a name outside `repose_` and any label outside the low-cardinality
  list, at registration: a series labelled by `project_id` stops the binary
  at startup instead of filling Prometheus.
- `internal/obs/obslint`, run by a unit test over `cmd/` and `internal/`,
  refuses the standard library's `log`, a logger or registry built outside
  `obs`, a log call that does not name its `event`, and a never-log field
  name at a call site, including the wider list (`path`, `output`,
  `transcript`, `ip`, `jwt` and the rest) that redaction does not cover.

None of that replaces the reviewer: redaction covers only the names listed
above. The privacy policy promises the process-sample boundary in plain
words, so a log line that crosses it breaks that promise, and the line
stays in the logs after the incident is fixed.

## Retention

| Store | Keeps |
|---|---|
| Loki console logs | 30 days |
| Loki component logs | 90 days |
| Prometheus | 90 days |
| `meter_samples` | 90 days (monthly partitions) |
| `proc_samples` | 30 days |
| `rest_verdicts` | 30 days (monthly partitions) |
| `usage_hours`, `events`, `audit_log`, `build_logs` | indefinite (`build_logs` trimmed to the last 20 ops per project) |

Loki's retention is `ops/loki/retention.yaml` and does nothing unless the
compactor runs with `retention_enabled`. Prometheus's is the flag
`--storage.tsdb.retention.time=90d`, not a config key. The three Postgres
sample tables are partitioned by month and dropped by
`repose_partitions_maintain()` (`ops/sql/partitions.sql`), which the api
calls hourly and logs `partition_drop_fail` when it fails; because a whole
month has to age out, the real retention is 90 or 30 days plus up to a
month. `rest_verdicts` is kept as long as `proc_samples` and not as long
as `meter_samples`, because a verdict whose process names have aged out
is half an answer: `cpu` as the condition and nothing to say what spent
it.

## Alerts

**A rule in this repository is not a rule in Grafana.** Grafana-managed
rules exist only once `ops/grafana/push.py` has run against the owner's
instance with a token, and nothing here knows whether `ops/alerts.yaml`
and `ops/alerts-loki.yaml` are what Grafana is evaluating. The gap between
a rule merging and a rule existing is unbounded and unchecked (DECISIONS
I-1044).

That is not hypothetical. `KernelOops` merged on 2026-11-02 at 18:18, a
host kernel fault of exactly the kind it was written for happened on
2026-11-03 at 10:52 in silence, the owner's token arrived at 15:25, and
the rule paged on the next occurrence at 2026-11-04 04:21. Eighteen hours
in which the alert existed in `main` and nowhere that could fire it.

So after any release that adds or changes a rule, the rule is not live
until somebody runs `push.py` and says so. And when an alert did not fire
for something it should have caught, **"the alert did not fire" and "the
alert did not exist" look identical afterwards** -- the first is a broken
pipeline and the second is a missing push, and only one is reassuring.
What separates them is inside Grafana: an alert rule carries its own
`updated` timestamp, and state history reaches back further than the rule
does. Neither Loki nor this repository can answer it -- Grafana's own logs
are not shipped here, and `push.py` keeps no receipt, because Grafana's
state is in its own Postgres. Ask Grafana.

Three of the host alerts ask the api, not the host (DECISIONS I-786). Every
other per-host signal in this stack comes from the host's own exporters,
reached through a target file a human copies to this server, so the two
failures that file cannot show had no alert at all: a host that was
created and never registered has no exporter to scrape, and a host
missing from the file has no series under its id. The api knows every
host row by id and is always scraped, and
`repose_api_host_state{host_id,state}` is that table: 1 for the state each
host is in, 0 for its others. `HostUnregistered` reads `registering`,
`HostUnreachable` reads `unreachable` (one alert per host, which the
Alertmanager route held back behind *that* host's HostdDown and no other;
Grafana has no inhibitions, so both now arrive),
and `HostNotInTargets` compares the ready ids against the `host_id`
labels of the `hostd` job. The sweep that sets it runs in api-grpc, every
15 seconds; `ApiHostsAbsent` is what says the series are gone.

The rules are written once in `ops/alerts.yaml`, as Prometheus rules, and
`ops/grafana/alerts-gen.py` turns them into Grafana's own alert rules under
`ops/grafana/provisioning/alerting/`. Grafana evaluates them, by querying
Prometheus, and notifies through its own contact point; `ops/grafana/push.py`
puts them in over Grafana's HTTP API (I-942: the personal server has no
Alertmanager, so the routing of I-648 and I-848 was never installed, and
Grafana was already running. I-944: no mount, and no routing of ours).
Prometheus itself has no `rule_files:` and no `alerting:` block and needs
neither. Azure's own view of the three VMs (a platform reboot, planned
maintenance, a VM not running) is emailed by Azure Monitor and needs none of
this (RUNBOOK "Azure alert", DECISIONS I-648). Each alert name is a heading
in `RUNBOOK.md`, and `ops/check.sh` fails if one is missing. Each also has a
`promtool` test case, because an alert with a wrong expression looks like a
quiet system until the incident it was written for.

Four things are different from the Alertmanager routing the rest of these
docs grew up with.

**The datasources are the target's, not ours.** `ops/grafana/push.py` creates
none: it finds that Grafana's Prometheus and Loki by type and rewrites the
uids in the rules and panels to them, because only the target knows its own
addresses (I-944). So 21 of the 83 dashboard panels read "no data" unless
that Grafana also has a Postgres datasource: the per-account and per-project
figures, which live in Postgres precisely because `project_id` and `user_id`
are refused as metric labels and cannot be Prometheus series at all. Nothing
is broken, and no alert is affected -- every rule queries Prometheus, except
`KernelOops`, which queries Loki (I-980).
`ops/sql/launch.sql` answers the same questions through `psql`, and the owner
can add the datasource by hand with the uid `repose-postgres` if they want
the panels (`ops/README.md` step 3).

**A rule whose query fails reads OK, and one rule is the exception.** Every
rule is `execErrState: OK`, measured to mean that a datasource answering
nothing leaves all of them green with health "ok" -- there is no signal in
Grafana to distinguish that from a quiet fleet. `Error` on all of them would send
53 notifications per Prometheus restart, so exactly one carries it:
`MonitoringPathDown`, which was already the single alert for a broken
monitoring path. That is the whole of what notices a dead query path, and it
needs Grafana to be alive. `ops/grafana/verify.py` is the deliberate check:
it has Grafana test the datasource and reports any rule the engine cannot
evaluate.

**Who gets told is set up in Grafana, not here.** One contact point, with
the default notification policy pointed at it, both in the UI. repose
provisions no contact point and no policy, so it holds no SMTP password and
no address, and whether notifications arrive by email or Google Chat is the
owner's choice. A fresh Grafana delivers nothing until both of those are
done (`ops/README.md` step 3).

**There are no inhibitions, and no grouping of ours either.** Grafana cannot
express `inhibit_rules`, so nothing holds HostUnreachable back behind
HostdDown, or the four pool alerts behind PoolUnavailable, and the default
policy groups by folder and alert name: a host that goes away sends HostdDown,
HostUnreachable and MonitoringPathDown as three notifications, not one. Each
names its own runbook heading. Grouping the pages into one message is one
field in the UI (group by `stack`), and is the owner's call to make.

The seven relationships the Alertmanager configuration used to hold, kept
here because that file is gone (I-956) and because each one is still true
about which alert is the cause and which the consequence. When several
arrive at once, read them in this order:

| The cause | Holds back, for the same host | Why |
|---|---|---|
| `MonitoringPathDown` | `GatewayDown`, `HostdDown`, `ApiDown`, `ApiHostsAbsent` | every scrape goes through the edge's WireGuard, so a dead edge or tunnel fails them together; this one fires a minute earlier |
| `HostScrapeDown` | every other `warn` and `page` of that host, except `HostdDown` and `HostUnreachable` | a host Prometheus cannot reach produces all of its alerts at once as the series go stale |
| `HostWgDown` | `HostdDown`, `HostScrapeDown`, `FluentBitLogShipperDown` of that host | the host is alive and only its tunnel to the edge is down, so every alert that reads the host *through* the edge fires while hostd and the host are healthy. This one names the cause; `HostdDown` says the opposite of what is true, and did on 2026-11-10 (I-1070) |
| `HostdDown` | `HostUnreachable`, and every `warn` of that host | `HostdDown` names the host; `HostUnreachable` is the api's count and names none |
| `PoolUnavailable` | `PoolHigh`, `PoolFull`, `PoolMetadataHigh`, `PoolUnmonitored` | a pool that is down sets off every pool alert it has (I-644) |
| `HostUnreachable` | `GuestdLost` | the same loss seen from the api rather than the host |
| `ApiDown` | `ApiHostsAbsent` | `api-grpc` being down takes `repose_api_hosts` with it |

**There is no heartbeat.** `Watchdog` is the one alert of `ops/alerts.yaml`
that Grafana does not get (I-944). A dead-man's switch has to be watched from
somewhere the failure cannot reach, and this server's Uptime Kuma is on this
server, so it would have gone down with the thing it was watching. A
Prometheus or Grafana that is wholly down therefore says nothing, and Azure's
VM alert is what is left.

**Silences are Grafana's**, not `amtool`'s: Alerting -> Silences, or the
**Silence** button on a firing rule. Say why in the comment; a silence with
no comment is deleted by a nightly job.
