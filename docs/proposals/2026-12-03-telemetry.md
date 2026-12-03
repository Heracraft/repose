# Telemetry: find savings and product paths (post-launch)

Status: proposal, post-launch. Owner asked for it on 2026-12-03 ("we need
extensive telemetry ... the idea is to find savings and find product
paths"). Board card: see "Board" at the end. This document is the spec
until it grows into its own project; decisions it needs go to
`docs/DECISIONS.md` with reserved ids, not here.

## What exists today (measured 2026-12-03)

- `meter_samples` (partitioned by month, about 290 MB a month): per machine
  every few seconds: state, class, cpu_ns, mem_rss, mem_used, net_tx/rx,
  net_egress, disk_alloc/used, root_used/size, ssh_sessions, tmux_clients,
  agents (count), docker_containers, guestd_ok, cpu_pressure_us,
  host_cpu_wait_us, resting, resting_tier (paused|frozen), burst_cpu_ns,
  last_input_at, parked_waiting_since, waits_for.
- `GuestSignals.agents[]` (`AgentProc`: agent, tmux_window, state, agent_id,
  terminal, started_unix): the harness name and state already arrive.
- `proc_samples` (about 1 GB a month, the largest table): top 50 processes
  by CPU per sample (comm, cpu_ns, rss, watched), for the abuse watch.
- ops, trigger runs, connector grants, questions, events (agent events),
  subscriptions and billing_events (Polar), audit.
- api request logs in Loki through Alloy, with `client` (dashboard, cli)
  and user agent.
- Prometheus on hosts and the edge; the owner's Grafana has Prometheus and
  Loki datasources.
- GA4 on repose.run through the owner's Tag Manager container (I-1214).
- Not there: the `grafana_ro` role (the Postgres datasource in
  `ops/grafana/provisioning/datasources/repose.yaml` is defined but cannot
  connect); any retention on raw samples (kept since 2026-09-20); any
  product event stream; any cost data; any self-host signal.
- Prod database 2.9 GB; control VM 4 vCPU, 15 GB, shared by Postgres, api,
  api-grpc, web, connector-proxy.

## Rules every part keeps

- No content. The CLAUDE.md log rule: ids, states, sizes, durations,
  error codes and process names may be collected; prompts, terminal
  contents, process arguments, environment variables, paths inside a guest,
  secret values, tokens and user email may not. The privacy policy promises
  this in the same words.
- The schema is public: every field is in the repository and on a docs page
  "What repose measures", generated from the schema.
- Hosted: metering is part of the service (billing needs it); product events
  have an off switch per account.
- Self-host: off until the operator says yes; the exact payload is printable;
  the aggregates are public.
- Analytics never loads prod (below).

## Five approaches

1. **Read the control plane.** Views and a nightly rollup over the tables
   that exist. Nothing new collected.
2. **Sharper metering.** A few fields hostd and the api do not report yet.
3. **Typed product events** from the api (most), the CLI and the dashboard
   (the few things the api cannot see). Enum and id properties only.
4. **Unit economics.** The cloud bill joined to usage per account per day:
   margin per plan.
5. **Self-host heartbeat.** Daily, anonymous, opt-in; aggregates public.

## Signals

Have = data exists, needs a query or rollup. New = needs code.

| # | Signal | Decision it serves | Source | Approach |
|---|---|---|---|---|
| 1 | Machine-hours running with no input and no agent working | Idle stop, freeze line; GB-hours wasted | Have: last_input_at, agents | 1 |
| 2 | Hours active/paused/frozen; thaws a day; thaw p95 | The freeze line (1 h); RAM recovered per host | Have: resting_tier; New: thaw latency on the wake op | 1, 2 |
| 3 | Memory used vs class size, p95 per machine | Class sizes, overcommit, the tiny class | Have: mem_used, mem_rss | 1 |
| 4 | CPU and burst-seconds per class | Host SKU; whether burst is sold | Have: cpu_ns, burst_cpu_ns | 1 |
| 5 | Host memory committed vs used; guests per host | When to buy a host; cost per seat | Have: Prometheus, projects | 1 |
| 6 | Disk held vs allocated; snapshot bytes per account; frozen save size | Blob cost, snapshot retention, plan disk | Have: disk_used, snapshots; New: save size from hostd | 1, 2 |
| 7 | Egress per account vs plan | Bandwidth cost; egress limits | Have: net_egress | 1 |
| 8 | Bytes and seconds per base publish and host warm | Base cadence (four bases in two days) and its cost | New: hostd metric | 2 |
| 9 | Cloud cost per account per day | Margin per plan; losing accounts | New: cost import + allocation | 4 |
| 10 | Compute spent creating and building (op step durations) | Cost of first runs and cold starts | Have: ops | 1 |
| 11 | Agent-hours while away: an agent working with no ssh or tmux client | North-star metric: the pitch, measured | Have: agents, ssh_sessions, tmux_clients | 1 |
| 12 | Harness mix and hours | Which integrations to deepen or drop | Have: agents[].agent | 1 |
| 13 | Funnel: signup, CLI install, login, first machine, first attach, first agent turn, day-7 return | Where new users drop | New: product events | 3 |
| 14 | Trigger runs by source, duration, outcome | The always-on thesis; next trigger sources | Have: trigger runs | 1 |
| 15 | Grant asks: approved, denied, ignored; time to answer; channel; provider; scope | Approval friction; next connector; standing grants | Have: grants, questions | 1 |
| 16 | Channel chosen; time to answer per channel | Web push vs Slack vs email | Have: settings; New: answer latency | 1, 3 |
| 17 | Adoption: snapshots/restore, secrets, temporary machines, own hardware, browser view, say, questions | What to promote or cut | Have: tables | 1 |
| 18 | CLI vs dashboard vs phone per action | Dashboard parity priorities | Have: Loki `client` | 1 |
| 19 | Errors and refusals users hit (api codes, CLI exit codes, plan_limit, no_grant) | Friction ranking; copy to fix | Have: api logs; New: CLI exit event | 3 |
| 20 | Plan-limit hit, then upgrade, stop or leave | Pricing; which limit sells | New: join gate refusals to billing | 3 |
| 21 | Churn signals; cancel reason | Who leaves and why | Have: activity; New: cancel reason (check whether Polar carries one; else one question before the portal) | 3 |
| 22 | Docs searches with no result; docs page to signup | Missing features and docs (aggregate, never per account) | New | 3 |
| 23 | Landing source to signup to paid | Channel spend | Have: GA4 (or C5) | 3 |
| 24 | Start, wake, thaw, attach latency p50/p95; failures per op | SLOs; fix order | Have: ops | 1 |
| 25 | Host restarts, parks, lost machines, edge reconnects | Incident cost; second host | Have: Prometheus, events | 1 |
| 26 | CLI version spread and update lag | When old api shapes can go | Have: Loki user agent | 1 |
| 27 | Self-host heartbeat: version, arch, host and machine count buckets, features on | Size of the self-host base; versions to support | New | 5 |
| 28 | Own-hardware host specs (cores, RAM, Mac or x86) | Appliance sizing; Mac path use | Have: hosts | 1 |

## Connections to make (outside the code)

| # | Connection | For | Who |
|---|---|---|---|
| C1 | `grafana_ro` role on prod Postgres (SELECT on schema `metrics` only; CONNECTION LIMIT 3; statement_timeout 10s; work_mem 16MB; default_transaction_read_only on) and a network path from the owner's Grafana to it (Postgres on the WireGuard or tailnet address only, TLS) | 1, 4 | Conductor runs the SQL; owner approves the path |
| C2 | Azure Cost Management scheduled export (daily, actual cost) into a Blob container the api's identity can read | 4 | Owner (Azure portal) |
| C3 | Revenue per account from Polar | 4 | Exists (subscriptions, billing_events) |
| C4 | Public heartbeat receiver `POST /v1/public/telemetry`: rate-limited, stores no IP, random instance id | 5 | Code |
| C5 | Optional: cookieless page counts served by the web app instead of GA4 | 23 | Owner decides |
| C6 | Analytics Postgres on the owner's Coolify server (not the control VM), restored nightly from the R2 backup | Raw-data questions; daily proof that backups restore (closes CHECKLIST "Release (M5)": Postgres backup and restore) | Owner creates the resource; code runs the restore |
| C7 | R2 and GitHub costs as fixed monthly lines (no useful daily API) | 4 | Owner, once |

## Analytics never loads prod

A raw-table panel (for example 90 days of memory p95) scans 1 to 3 GB on the
VM that runs the api; ten panels on a 30-second refresh would slow starts
and dashboard pages. So:

1. Grafana reads only the rollup schema `metrics` (a few MB), written once a
   night by the rollup job at a quiet hour. `grafana_ro` cannot read raw
   tables at all.
2. The role limits in C1 stop a bad query; dashboards refresh hourly or by
   hand.
3. Raw or exploratory questions go to the C6 copy, a day old, with no load
   on prod.

Savings on the way: drop raw `proc_samples` partitions after 30 days and
`meter_samples` after 90, once rolled up (a partition drop is instant;
about 1.3 GB a month); store the top 10 processes per sample, or the
watched ones, instead of 50 (the largest table shrinks by about 80
percent; check the abuse watch's needs first).

## Code, by approach

**1. Control plane (about 2 builder-days).** Migration: schema `metrics`;
views; a nightly rollup in api-grpc's tick loop writing `usage_daily` (per
machine: idle hours, hours per rest tier, memory p95 vs class, CPU and
burst, egress, disk) and `host_daily` (memory committed vs used, guests).
Retention job for raw partitions. Grafana dashboards as JSON under
`ops/grafana/`, pushed with `push.py`. Loki panels for signals 18 and 26.

**2. Metering (about 1 day).** hostd: frozen save bytes on the sample;
base download bytes and seconds as a Prometheus metric. api: thaw latency on
the wake op. A proto field is a contract change: `docs/interfaces/` in the
same commit.

**3. Product events (3 to 4 days).** Migration: `product_events` (ts,
account, project, name, props jsonb). `internal/telemetry`: one constructor
per event, enum or id properties only, and a test that fails on a free-text
property. Server-side emits at api handlers (funnel, refusals, plan-limit
hits, answer latency). `POST /v1/me/events`, batched, for what only the CLI
or dashboard knows (install, a CLI error before any api call, version
update; command names and exit codes, never arguments; dashboard page views;
docs searches with no result, aggregated, never per account). Account
setting to turn product events off (dashboard toggle, `repose telemetry
off`). Docs page "What repose measures" generated from the schema. Cancel
reason (signal 21).

**4. Unit economics (about 2 days, after C2).** Importer for the daily cost
file into `cost_daily`. Allocation: host cost by guest memory-hours, Blob by
snapshot bytes, egress by net_egress, control plane evenly across paying
accounts, C7's fixed lines. `margin_daily` per account (Polar revenue minus
allocated cost); a Grafana panel; `repose-admin billing margin`.

**5. Self-host heartbeat (about 2 days, before the repository is public).**
Daily sender in a self-hosted api; off until `repose-admin settings set
telemetry on` or one yes at the self-host install; `repose-admin telemetry
show` prints the payload; receiver C4; a public aggregates page on
repose.run; docs.

Total about 10 to 11 builder-days; two builders in parallel (1, 4, 2 and
3, 5) about a week.

## Order

1. Approach 1 + C1 (+ retention): savings dashboards.
2. Approach 4 + C2, C7: margin per plan.
3. Approach 2: rides the next base and hostd release.
4. Approach 3: product paths.
5. Approach 5: with the public repository.
6. C6 when the first question needs raw data, or before launch for the
   backup-restore proof.

## Open for the owner

1. Product events on hosted accounts: on with an off switch (recommended),
   or off by default.
2. Self-host: opt-in (recommended) or opt-out.
3. Privacy policy wording for product events, the heartbeat and cost
   allocation.
4. GA4: keep, or C5.
5. C1's network path; C2's Azure export; C6's resource on Coolify.

## Board

One card, post-launch, links here. It grows into its own Kaneo project
when the owner starts it: one card per approach and per connection then.
