# Database schema

Postgres 16. Migrations in `internal/db/migrations/` numbered
`NNNN_name.up.sql` / `.down.sql`, applied by `api` at start (`--migrate`) and
by `repose-admin db migrate`. Every table has `created_at timestamptz not
null default now()`; mutable tables also have `updated_at` maintained by a
trigger. Ids are `uuid` (UUIDv7 generated in Go). Money is `bigint` cents.

```sql
users        (id pk, logto_sub text unique, handle text unique, email text,
              github_login text, tz text, notify_email bool, ntfy_url text,
              gchat_url text,              -- Google Chat webhook, canonical; a credential (0023, I-692)
              gchat_broken_at timestamptz, -- when Google refused it; no gchat delivery while set
              notify_hold_seconds int not null default 120,  -- 0045, I-1282: how long a report
                                           -- waits while the owner is at the machine; 0 is off,
                                           -- 3600 the most the CHECK and the api allow
              gh_login_copy bool not null default true,  -- 0047, I-1340: whether a laptop may
                                           -- copy this account's GitHub CLI login into its
                                           -- machines. A refusal only: a laptop that has turned
                                           -- the copy off in its own config.toml stays off
              gh_token_expires_at timestamptz,  -- 0047, I-1342: what GitHub said about the
                                           -- account's GH_TOKEN when it was stored, null when it
                                           -- said nothing; cleared when that secret goes
              github_mode text not null default 'login',  -- 0067, I-1872: login|app|none
              github_automatic bool not null default true,  -- 0068, I-1908: whether App mode gives
                                           -- each machine its own repository without asking
              billing_customer_id text unique,  -- Polar's customer id; was stripe_customer_id (0008, I-289),
                                               -- then paddle_customer_id (0020, I-604)
              billing_anchor timestamptz,   -- signup; unused since I-289, the period is the subscription's
              past_due_since timestamptz,   -- first failed payment; the 3-day stop reads it
              billing_status text,  -- none|trial|active|past_due|suspended|exempt (I-16, I-289): a
                                    -- projection of subscriptions.status; 'none' is no plan yet
              has_card bool, trial_credit_cents bigint, project_limit int, xl_limit int,
              suspended_at, suspended_reason text, cancelled_at, deleted_at,
              connectors_enabled bool not null default false)  -- 0062, I-1862: the per-account
                                    -- gate; connectors_not_enabled while false and CONNECTORS_GATE is on
              -- project_limit raises the account's project cap above 100 and
              -- never lowers it (I-569)
              -- trial_credit_cents is a projection of credit_ledger maintained by a
              -- trigger inside the same transaction as the ledger row; the balance of
              -- record is sum(credit_ledger.cents) (09 §5.3)

hosts        (id pk, name text, hostname text, sku text, provider text, region text,
                                    -- provider: an owned host's from hostd's os at Register/Rotate/Hello;
                                    -- an owned row is never 'azure' (0057, I-1746)
              mem_bytes bigint, vcpus int, pool_bytes bigint, guest_cidr cidr,  -- pool_bytes: registered, then the newest heartbeat's (I-586)
                                    -- mem_bytes, vcpus, cores: registered, then every Hello's when above 0 (I-1746)
              cores int not null default 0,  -- physical cores, what placement counts committed guest vCPUs
                                             -- against; vcpus is SMT threads. 0 is unknown (0027, I-735)
              wg_pubkey text, wg_ip inet, state text,  -- registering|ready|draining|unreachable|retired|lost
              draining bool, free_mem_bytes bigint, pool_free_bytes bigint, load1 float, running_guests int,
              pool_unavailable bool not null default false,  -- the thin pool cannot serve volumes, from Hello and
                                                             -- every Heartbeat; nothing is placed here (0021, I-644)
              session_locked bool not null default false,  -- a Mac logged in with its screen locked, from every
                                                           -- Heartbeat (0056, I-1726)
              last_heartbeat_at, cert_serial text, prev_cert_serial text (0012, I-432), cert_expires_at,
              nixos_system text, arch text, ch_version text,
                                                            -- arch (0050, I-1448): CPU architecture (`x86_64`, `aarch64`)
                                                            -- from HostInfo.arch / Hello.arch, separate from nixos_system
                                                            -- (which is the /nix/store/... closure path). Updated on Hello
                                                            -- and Rotate when non-empty so upgraded hosts populate it.
                                                            -- FROZEN AT REGISTRATION, with sku, hostname and mem_bytes:
                                                            -- Register runs once (single-use token), Rotate refreshes only
                                                            -- vcpus and cores, Hello and Heartbeat only the free/pool/load
                                                            -- fields. A switch does not update nixos_system, so it reports
                                                            -- the system from install day; mem_bytes keeps the old SKU's
                                                            -- memory after a resize, and it is the numerator of the seat
                                                            -- ceiling and of placement. `hosts add --reissue` and a
                                                            -- re-register are what refresh them (I-1076)
              features text[] not null default '{}',  -- Hello.features: local_clone (0025, I-701)
              join_token_hash text, join_token_expires_at, registered_at,   -- the token itself is never stored
              owner_account_id uuid fk users null)   -- the account that owns the machine (0048, I-1366);
                                                            -- null is a host repose runs, which every host was
                                                            -- before this. Set at the mint of the join token, so
                                                            -- there is no host_join_tokens table to carry it: the
                                                            -- single-use token has always been a column here.
                                                            -- Placement puts only that account's projects on it
                                                            -- and never anyone else's, and the seat count, the
                                                            -- waitlist and the host gauges leave it out.
              -- `name` is unique per owner from 0048, not globally: two accounts may
              -- both call their machine `mac-mini`. Two partial unique indexes, since
              -- Postgres counts nulls as distinct.

projects     (id pk, user_id fk, name text, slug text, remote_url text,
              checkout_remote text,  -- 0070, I-1918: a temporary project's checkout remote, GitHub reach only
              class text, state text, host_id fk null, guest_id uuid null,
              guest_ip inet null, vsock_cid int null,
              agent_default text, hold_base_updates bool, base_version text,
              config_revision_id uuid null, volume_bytes bigint,
              tz text, host_unreachable bool, last_error text,
              started_at, stopped_at, destroyed_at,
              expires_at null,  -- a temporary project's end (0010, I-347)
              personal_opt_out bool,  -- machine.nix kept off this project (0015, I-490)
              multiplexer text not null default 'tmux'
                check (multiplexer in ('tmux','herdr')),  -- what the next start runs (0017, I-502)
              guest_runtime text not null default 'nix'
                check (guest_runtime in ('nix','erofs')),  -- what the guest boots (0051, I-1462): a Nix
                -- closure, or an erofs base image. Fixed at create from the request (exempt
                -- accounts only) or settings.default_guest_runtime; a restore copies its
                -- source's. Never changed in place: the two volume layouts differ
              checkout text null,  -- the checkout's name under /home/dev as the CLI last found it
                -- (0053, I-1610): "" when the machine has none, null until a CLI has said;
                -- checkoutname.Valid. Read by the dashboard's Open in Claude link (I-1606)
              vm_size jsonb null,  -- what the running machine's VM was booted with and what it gets
                -- with its host to itself (0055, I-1680): {vcpus, mem_mib, full_vcpus,
                -- full_mem_mib}, from a host that sizes each start (a Mac without the appliance);
                -- null on every other host and whenever the project is not running
              pending_base_version text null,  -- the erofs base the next start boots (0051, I-1462),
                -- set by the base bump for an unheld erofs project behind the latest erofs
                -- base for its host's arch, cleared (and base_version set to it) when a
                -- start reports booted_base_version; null when none, and always null on a
                -- nix project
              placement text not null default 'own'
                check (placement in ('own','hosted')),  -- where the machine goes when it is
                -- placed (0048, I-1366): `own` is the account's own hardware when it owns
                -- any and the hosted fleet when it owns none, `hosted` the fleet whatever
                -- it owns. A project is pinned to its host for life, so this is read at a
                -- create and at a re-placement and never after
              resting_since timestamptz null,  -- when this machine's current rest began (0030, I-818):
                -- its vCPUs are stopped and its memory is resident, so every
                -- process survives. null while awake. The state stays 'running',
                -- which is what bills the minute and what the plan's memory counts.
                -- Written from hostd's GuestResting event, reconciled from Hello,
                -- and cleared by any state but running (store.SetProjectState)
              keep_awake bool not null default false,  -- kept out of the rest rule (0030, I-820);
                -- effective at once, since the api decides what rests
              agent_relay bool not null default true,  -- the agent relay's machine switch, in project_json (0059, I-1786)
              disk_held_bytes bigint null, disk_held_at timestamptz null,
                -- what the volume holds, which the plan's disk counts (0019, I-585):
                -- the newest sample's thin volume allocated blocks, or, with
                -- disk_held_at null, the estimate a new project starts with
                -- (1 GB; a restore's source figure); both null
                -- counts volume_bytes
              unique (user_id, slug) where destroyed_at is null,
              unique (user_id, remote_url) where destroyed_at is null,
              unique (guest_ip) where destroyed_at is null and guest_ip is not null)
                -- one live project per guest address (0026, I-723): each host
                -- allocates inside the disjoint /22 it was handed at
                -- registration, so two live rows holding one address would
                -- relay two users' logins to one guest. Destroyed rows keep
                -- their history and are outside it.

host_reservations (view: host_id, reserved_bytes, guests, vcpus)  -- class RAM, and class guest vCPUs, summed over projects placed on the host in a state that holds memory (vcpus: 0027, I-736; its per-class figures are 4 GB of class RAM per vCPU since 0028, I-784)

config_revisions (id pk, project_id fk, fragment text, menu jsonb null,
              base_version text, status text,  -- building|built|applied|failed
              system_closure text null, closure_bytes bigint null,
              kernel_changed bool, reboot_required bool,
              error text null, fragment_line int null, built_at, applied_at,
              personal text,  -- the machine.nix text it is built with, '' for none (0015, I-490)
              personal_revision_id fk null, personal_opt_out bool, personal_line int null)

personal_revisions (id pk, user_id fk, fragment text,  -- one save of an account's machine.nix (0015, I-490);
              source text, created_at)                  -- the newest row is current, '' means none; source cli|dashboard

ops          (id pk, project_id fk null, kind text, state text,  -- pending|running|done|error
              step int, command_id uuid unique, host_id fk,
              params jsonb,          -- {phases: [...], ...} fixed at enqueue (I-42)
              command_result jsonb,  -- the hostd Result for the current phase
              result jsonb, error jsonb null, revision_id uuid, snapshot_id uuid, audit_id uuid,
              reboot_required bool, sent_at, started_at, finished_at)

build_logs   (op_id fk, seq bigint, line text, ts timestamptz default now(),  -- ts: 0009, I-322
              primary key (op_id, seq))

secrets      (id pk, project_id fk, name text, ciphertext bytea,
              dek_wrapped bytea, kv_key_version text, unique (project_id, name))
              -- the three reserved names of I-10 hold the guest's sshd material (I-42);
              -- the platform pseudo-project 00000000-0000-7000-8000-000000000000 holds the CA keys

webhook_routes (id pk, project_id fk on delete cascade, name text, port int, path text,
              allow_start bool not null default false,
              token_sha256 bytea not null unique,   -- the edge's lookup form
              ciphertext bytea, dek_wrapped bytea, kv_key_version text,
              unique (project_id, name))            -- 0036, DECISIONS I-1110
              -- a public webhook URL into the machine. The token lives twice: as its
              -- sha256 here for the edge's in-memory table, and as ciphertext under the
              -- account's data key with the secrets envelope, so `repose webhooks url`
              -- can print it again. 20 rows per project

slack_installs (user_id pk fk on delete cascade, team_id text, team_name text, app_id text,
              bot_user_id text, installer text,     -- the Slack user who added the app; only
                                                    -- their presses and answers count
              channel_id text, channel_name text,   -- null: a DM to the installer
              ciphertext bytea, dek_wrapped bytea, kv_key_version text,  -- the bot token
              broken_at timestamptz)                -- 0065, DECISIONS I-1800
              -- the Slack app, one per account. The bot token is a credential under the
              -- secrets envelope (bound to "slack-install:<user id>"), as a webhook
              -- route's token is; broken_at is set once when Slack refuses the token or
              -- the channel or the app is uninstalled, and nothing goes to Slack while set

slack_messages (question_id pk fk on delete cascade, user_id fk, channel text, ts text)
              -- 0065, I-1800: where a question's Slack message is, so its close updates
              -- it in place (chat.update)

webhook_tombstones (token_sha256 bytea pk, project_id uuid, at timestamptz)
              -- a token rotated, removed or destroyed with its project. The edge answers
              -- 410 for 30 days from `at` and 404 after, so a sender that obeys the 410
              -- lets go of a URL repose can no longer route

webhook_deliveries (id pk, route_id fk on delete cascade, at timestamptz,
              status int, outcome text, duration_ms int, bytes_in bigint, bytes_out bigint)
              -- the newest 20 per route, pruned on insert. Never the path (it holds the
              -- token), the query, a header or a body byte

webhook_egress (project_id fk on delete cascade, hour timestamptz, bytes bigint,
              primary key (project_id, hour))
              -- reply bytes the edge sent for this project in the hour, which the
              -- billing rollup adds to egress (I-1120). Not read off
              -- webhook_deliveries: that keeps the newest 20 a route for the user to
              -- look at, so an hour with a thousand deliveries would bill twenty

webhook_starts (project_id pk fk on delete cascade, at timestamptz)
              -- when a delivery last started this project's stopped machine; the
              -- once-per-10-minutes rule of `--start` has to survive an api restart

browser_view_tickets (id pk, hash bytea not null unique, project_id fk on delete cascade,
              user_id fk on delete cascade, created_at, expires_at timestamptz,
              last_used_at timestamptz null, bytes bigint not null default 0)
              -- 0042, DECISIONS I-1216. One ticket authenticates one connect to the
              -- dashboard's browser view and lives 15 minutes; the page mints a fresh
              -- one through the authenticated POST on every reconnect, so expiry is the
              -- revocation. Only sha256 is held -- unlike a webhook token the user never
              -- needs it printed again -- so a dump gives no working ticket. `id` is the
              -- `ticket_id` of the two log lines; the ticket and its hash are never-log.
              -- `bytes` is the session budget, on the row so a reconnect cannot reset it

browser_view_wakes (project_id pk fk on delete cascade, at timestamptz)
              -- when a view mint last woke this project's resting machine; the
              -- once-per-10-minutes rule has to survive an api restart (I-1216)

certificates (serial bigint pk, user_id fk, project_ids uuid[], public_key_fp text,
              key_id text, kind text,  -- user|gateway|host
              issued_at, expires_at, revoked_at)

snapshots    (id pk, project_id fk, host_id fk, blob_path text unique, bytes bigint,
              reason text,  -- scheduled|stop|manual|fork (fork: 0025, I-703; no longer written since
                            -- I-1082 removed repose fork, and a later migration narrows the check)
              taken_at, expires_at, deleted_at, restoring_op_id uuid null,  -- set while a restore reads it; expiry skips it
              sha256 text null,  -- hex SHA-256 of the blob, checked on restore; null before 0013 (I-462)
              base_version text null,  -- the base the guest ran when it was taken (0051, I-1462);
                                       -- null before 0051
              gone_with_host text null)  -- the account's own host it was kept on, set when that
                                         -- host is removed, which deleted it (0052, I-1542)

events       (id pk, project_id fk null, user_id fk null,  -- one of them is set (0007, I-269):
              -- user_id alone for an account event (waitlist_invited, the plan emails of I-291)
              ts timestamptz, ts_second bigint, kind text, agent text null,
              tmux_window text null, summary text, source text,  -- host|http|api
              skew_seconds int null, host_event_id text unique,
              link_url text null, link_label text null,  -- an agent's --link (0033, I-931); tenant content
              agent_id text null,  -- the opaque id of an agent with no terminal the event came from
                                   -- (0060, I-1784); null for a window's agent and older rows
              delivered jsonb)  -- {email: ts|"held"|"dropped: resolved"|"error: <why>"|"failed: <why>", ntfy: ..., gchat: ...}; <why> is a few words, never a URL (I-689, I-691, I-692)
              -- unique (project_id, agent, kind, ts_second) for kinds completed|needs_input|error

events_outbox (event_id fk, channel text,  -- email|ntfy|gchat
              attempts int, next_at, last_error text,
              primary key (event_id, channel))

meter_samples (ts timestamptz, project_id, host_id, state text, class text,
              cpu_ns bigint, mem_rss bigint, net_tx bigint, net_rx bigint,
              disk_alloc bigint, disk_used bigint, ssh_sessions int,
              tmux_clients int, agents jsonb, docker_containers int, guestd_ok bool,
              cpu_pressure_us bigint, host_cpu_wait_us bigint, mem_used bigint,  -- 0014, I-493; 0 before it
              root_used bigint, root_size bigint,  -- 0018, I-567: the guest's root filesystem; 0 before it
              resting bool not null default false,  -- 0030, I-818: the guest was paused for this minute.
                -- state stays 'running' and guestd_ok stays true (guestd is paused with
                -- its guest, not lost); false for every row written before 0030 and for
                -- a guest on a hostd older than I-818
              net_egress bigint,  -- 0035, I-1063: what the guest sent the internet, from the
                -- host's nft counter, which is what the plan bills. net_tx stays the tap's
                -- figure (SSH, port forwards, hooks, the browser view included), which the
                -- idle rule and the abuse checks read. Null from a hostd older than I-1063,
                -- where billing reads net_tx
              last_input_at timestamptz,  -- 0045, I-1272: when somebody last typed in the
                -- guest's tmux, as the guest saw it (GuestSignals.last_input_unix). The
                -- notification hold reads this and not the two counts below it, which an
                -- attached-but-idle session satisfies all day. Null from a guest or a host
                -- from before I-1272, and from a guest whose tmux has never been readable;
                -- the hold falls back to tmux_clients + ssh_sessions > 0 for such a sample
              burst_cpu_ns bigint,  -- 0037, I-1126: nanoseconds the guest used above the base
                -- cores its class sells, counted per second by the host's controller. Null
                -- from a hostd older than I-1126 and from every host without the `burst`
                -- feature, which billing reads as no burst
              parked_waiting_since timestamptz,  -- 0054, I-1672: when a machine parked on a Mac
                -- was parked, while it waits for the Mac's user; null otherwise and from a fleet host
              waits_for text,  -- 0055, I-1682: what a machine's memory, in a save file on a Mac,
                -- waits for: 'unlock' (logged in, screen locked) or 'login'; null otherwise,
                -- and from a fleet host
              resting_tier text,  -- 0061, I-1818: the tier of a resting machine's rest:
                -- 'paused' (memory held) or 'frozen' (memory saved to disk, encrypted, RAM
                -- given back); null when not resting and from a hostd older than I-1818,
                -- which reads as 'paused'
              primary key (project_id, ts))  -- partitioned by month, 90-day retention

proc_samples (ts, project_id, comm text, cpu_ns bigint, rss bigint,
              primary key (project_id, ts, comm))  -- partitioned by month, 30-day retention

rest_verdicts (ts, project_id, host_id, sample_ts timestamptz,  -- 0038, I-1152
              would_rest bool,          -- every term of the rest rule (I-818) passed
              blocked_by text,          -- the one condition that kept the machine awake, lower_snake, '' when none:
                                        -- resting|host_unreachable|host_not_ready|keep_awake|op|question|session|
                                        -- too_young|samples_missing|attached|agent_working|guestd_down|cpu|net|
                                        -- not_quiet, plus host_no_pause and host_<why_not> past the rule
              host_pauses bool, keep_awake bool,
              ops_open int, sessions_open int, questions_open int,
              samples_seen int, samples_quiet int, attached_max int,
              agents_working int, guestd_down int, cpu_ns_max bigint, net_bytes_max bigint,
              why_not text,             -- hostd's own refusal word for the most recent pause, '' when none recent
              primary key (project_id, ts))  -- partitioned by month, 30-day retention
              -- One row per running machine per five minutes (resting.VerdictEvery), written by the
              -- rest rule's own tick. It copies nothing from inside a guest: sample_ts is the newest
              -- meter_samples row the verdict read, and the join key to meter_samples and proc_samples.

usage_hours  (project_id fk, hour timestamptz, class text, running_seconds int,
              gb_alloc bigint, egress_bytes bigint, cost_cents bigint,
              guest_cents bigint, storage_cents bigint, egress_cents bigint, storage_remainder bigint,
              period_start timestamptz, period_end timestamptz,  -- the billing period the hour falls in
              credit_cents bigint,          -- taken from credit_ledger; cost_cents - credit_cents is pushed
              price_version text,           -- PRICING.md "Changing prices"; rows are never repriced
              stripe_usage_record_id text null,  -- 'usage:<project_id>:<hour>', or 'exempt' (I-16)
              attended_seconds int,         -- seconds of the hour with an SSH session or a tmux client (0029, I-806)
              unattended_agent_seconds int, -- seconds with an agent working and nobody attached: the product's claim
              burst_cpu_ns bigint not null default 0,  -- 0037, I-1126: the hour's CPU time above
                -- the base cores, summed from the samples. A plan includes some of it per
                -- period (I-1128); past that the account's machines run on their base cores
                -- until the period ends. 0 on every host that does not burst
              gap bool, primary key (project_id, hour))

credit_ledger (id pk, user_id fk, cents bigint, reason text, ref text, created_at)
              -- reason: trial|usage|goodwill|refund|adjustment; ref is
              -- '<project_id>:<hour>' for a usage debit, unique among reason='usage'

subscriptions (id text pk,  -- the provider's subscription id (0008, I-289; Polar's since 0020, I-604)
              user_id fk, customer_id text,  -- was paddle_customer_id (0020)
              provider text not null default 'polar',  -- paddle|polar (0020, I-604); rows with Paddle's sub_ ids are 'paddle'
                                       -- 0020 ends every live 'paddle' row, sets its account's billing_status to none
                                       -- (lifting a billing suspension) and clears Paddle's ctm_ customer ids
              source_modified_at timestamptz null,  -- Polar's modified_at of the newest payload applied (0020, I-604);
                                       -- an older payload delivered late is skipped
              plan text,  -- solo|plus|pro (0011, I-362), own (0049, I-1364); the check constraint
                                       -- on plan and scheduled_plan lists them, so a new plan needs a migration
              status text,  -- trialing|active|past_due|paused|canceled; at most one live per user
              seats int, period_start, period_end, next_billed_at, trial_end,
              cancel_at null,          -- a scheduled cancellation takes effect here
              scheduled_plan text null, -- a downgrade waiting for period_end
              overage_charged_for timestamptz null,  -- period_start of the last period whose egress line was sent
              intro boolean,           -- carries the introductory discount (0016, I-497)
              intro_until timestamptz null,  -- the trial's end (or the start) plus the intro months (I-604)
              created_at, updated_at)

billing_events (id text pk, type text, occurred_at, received_at, processed_at, error text)
              -- was paddle_events (0020, I-604); the webhook-id is the dedupe key for replays

overage_charges (subscription_id fk, period_start, egress_gb numeric, cents bigint,
              sent_ref text null, created_at, primary key (subscription_id, period_start))
              -- one egress line per period, written before it is sent (I-289); sent_ref,
              -- was paddle_transaction_id (0020, I-604), is the external id
              -- 'overage:<subscription>:<period start unix>' Polar accepted the meter event under

invoices     (id pk, user_id fk, stripe_invoice_id text unique, period_start,
              period_end, total_cents, status text)  -- unused since I-289; invoices are read from Polar's orders (I-604)

audit_log    (id pk, ts, actor text, action text, target text, detail jsonb)
              -- every Exec, every admin action, every cert issue and revoke

abuse_events (id pk, project_id fk, user_id fk, ts, kind text,  -- miner
              detail jsonb,        -- {"process": "<name>"}: a process name, never arguments
              op_id uuid null,     -- the stop op
              hold bool,           -- set on the stop that makes three uncleared ones within 24 h
              cleared_at null, cleared_by text null)
              -- one row per guest the api stopped by itself (0005, I-239); a project
              -- with an uncleared held row cannot start until `repose-admin abuse clear`

questions    (id pk,               -- chosen by guestd (UUIDv7); a re-announcement inserts nothing
              project_id fk, guest_id uuid, event_id uuid,  -- the agent_question event that notified the owner
              agent text, tmux_window text null, text text, options text[],  -- 0..3
              state text,          -- pending|answered|cancelled|expired|no_channel|no_connector|duplicate (0062, I-1852)
              answer text null, answered_via text null,  -- dashboard|cli|ntfy|email|gchat|slack|terminal|agent|token (I-690, I-692, I-1800; token: a dismissal with an API token, I-1852)
              expires_at, answered_at null,
              delivered_at null, delivery text null,  -- ok|gone|given_up|guest: the close reached the guest, or why not
              deliver_command_id uuid null, deliver_attempts int, deliver_next_at null,
              secret_name text null,   -- the named secret the question asks for (0032, I-929);
                                       -- its value goes to `secrets`, never to `answer`
              secret_op_id uuid null,  -- the UpdateSecrets op the answer queued; the close is
                                       -- delivered once that op is done or error
              hold_pending bool not null default false,  -- a dashboard hold the worker has yet to
                                       -- send the guest (0058, I-1770)
              grant_connector_id uuid null, grant_scope text null, grant_duration_s int null,
              grant_op_id uuid null)   -- the UpdateConnectors a grant answer queued; the close waits for it
                                       -- a `repose-ask --grant` (0062, I-1852); its answer is
                                       -- "granted" or the question closes cancelled
              -- repose-ask (0006, I-244/I-245); text and answer are tenant content stored
              -- like events.summary: plain, shown to the owner, never logged

connector_proxy_keys (id pk, box_public bytea,   -- 32 bytes, X25519 (0062, I-1840)
              wrapped_seed bytea null,         -- wrapped by Key Vault's connector-wrap; null once retired
              chain_mac bytea null,            -- by the previous active seed; null for the pinned first
              kv_key_version text, created_at, active_at null, retired_at null)
              -- the connector proxy's keys, which the api stores and cannot open; new
              -- parents are sealed to the newest row with active_at set and no retired_at

connectors   (id pk, user_id fk, name text,     -- unique (user_id, name), ^[a-z][a-z0-9-]{1,31}$ (0062, I-1834)
              kind text,                         -- coolify|grafana|aws|github|cloudflare|azure|gcp
              inputs jsonb,                      -- non-secret: url, role ARNs and service account ids per scope, audience, region
              sealed bytea null,                 -- the parent sealed to the proxy; null for federate
              sealed_key_id uuid null fk,        -- connector_proxy_keys.id it is sealed to
              mcp_cache jsonb null,              -- initialize and tools/list, from connect and each check
              env_default bool,                  -- unique per (user_id, kind) where true
              status text, status_reason text null, status_at,  -- ok|expiring|broken; auth_failed|check_failed|setup
              notified_at null,                  -- the owner was told it broke; cleared when it works again
              checked_at null, created_at, updated_at,
              github_repos jsonb null)           -- 0063, GitHub only: [{id, name, push}], the installation's
                                                 -- repositories the connecting owner reaches; every token is
                                                 -- minted for these ids only (editor: those with push)

connector_projects (connector_id fk, project_id fk)   -- no rows: every project may use it (0062, I-1852)

connector_standing (connector_id fk, project_id fk, scope text, max_duration_s int, created_at)
              -- pk (connector_id, project_id): a grant issued at every start (0062, I-1852)

connector_grants (id pk, connector_id fk, project_id fk, guest_id uuid, scope text,
              starts_at, expires_at, ended_at null,
              end_reason text null,              -- expired|revoked|stopped|destroyed|restored|disconnected|replaced
              question_id uuid null,
              granted_via text,                  -- dashboard|link|cli|standing|automatic (I-1908)
              sealed_child bytea null, sealed_child_exp null,  -- relayed: the child sealed by the proxy
              mint_count int,                    -- n of the last repose-<connector id>-<grant id>-<n>, counted before the mint
              minted_at null,                    -- when mint_count moved: the sweep leaves that mint ten minutes
              pending_reason text null, next_try_at null,  -- the credential is not made yet, and why
                                                 -- ('creating' from the insert, so a crash is retried)
              token_pushed_at null,              -- federate: when the last token went to the machine
              created_at, updated_at)
              -- one live grant per (connector_id, guest_id) (0062, I-1852, I-1856)

connector_children (id pk, grant_id fk, connector_id fk,
              name text unique,                  -- repose-<connector id>-<grant id>-<n>
              handle text,                       -- the provider's id, never the value; unique per connector
              ciphertext bytea null, dek_wrapped bytea null, kv_key_version text null,
                                                 -- a minted child the guest needs in clear (slice D), under
                                                 -- the account's data key; null for one only the proxy holds
              expires_at, revoked_at null, created_at)
              -- every mint, recorded before anything else uses it (0062, I-1856)

connector_seals (sid pk, grant_id fk, guest_id uuid, expires_at, revoked_at null)
              -- every child's seal id; revoked ones not yet expired are the proxy's
              -- revocation list (0062, I-1838)

waitlist     (user_id pk fk, joined_at, invited_at null, hold_until null,
              invited_by text null,    -- auto | the operator's audit actor
              converted_at null,       -- the invited user's subscription arrived
              expired_invites int,     -- holds that ran out unconverted
              lapsed_at null,          -- the last hold ran out (0034, I-1033): no place,
                                       -- never invited by the tick, cleared by a join or an admit
              cooldown_until null)     -- I-902's cooldown (0031): still written on expiry and
                                       -- honoured, for rows cooling at 0034 and an older api
              -- the seats waitlist (0007 I-269, 0008 I-290): a row is kept after
              -- conversion for the count; invited_at with hold_until in the
              -- future holds one seat

guest_resumes (id pk, project_id fk, user_id fk, host_id fk, guest_id uuid,
              boot_id text,            -- the host boot whose start found the guest down
              host_boot_at null,       -- when that boot began (Hello.host_boot_at)
              interrupted_at,          -- when hostd marked the guest
              host_lost_at null,       -- the host's last heartbeat before the Hello
              hello_state text,        -- the guest's state in that Hello (stopped|error)
              outcome text,            -- pending|starting|started|already_running|user_stopped|
                                       -- destroyed|temp_expired|window_passed|refused|failed
              reason text null,        -- refused|failed: the sentence the user is shown
              op_id uuid null, attempts int, -- starts enqueued
              timeouts int,            -- of them, failed on a Ready timeout (one more try)
              created_at, decided_at null,
              unique (project_id, boot_id))
              -- one row per machine a host restart stopped (0022, I-645); the resume
              -- tick decides each once, in the transaction of the start it enqueues

resume_notices (user_id fk, host_id fk, boot_id text, event_id uuid null, sent_at,
              primary key (user_id, host_id, boot_id))
              -- the one machines_restarted notice per user per host restart (0022, I-645)

base_versions (version text pk, nix_rev text, changelog text, released_at,
              security bool,
              format text not null default 'nix'  -- nix|erofs (0051, I-1462): a nix/ revision hosts build
                check (format in ('nix','erofs')), -- from, or an Ubuntu image release hosts fetch
              image_amd64_url text, image_amd64_sha256 text,          -- rootfs.erofs per arch
              kernel_amd64_url text, kernel_amd64_sha256 text,        -- the kernel per arch
              initramfs_amd64_url text, initramfs_amd64_sha256 text,  -- the initramfs per arch
              image_arm64_url text, image_arm64_sha256 text,
              kernel_arm64_url text, kernel_arm64_sha256 text,
              initramfs_arm64_url text, initramfs_arm64_sha256 text,
              kernel_version text,   -- uname -r of the image's kernel; null for nix rows
              manifest_url text)     -- the release's manifest.json; null for nix rows
              -- An erofs row has all six amd64 fields (check constraint); the six
              -- arm64 fields are all set or all null, since the Mac path publishes
              -- later. nix_rev is '' on an erofs row. sha256 values are lower-case
              -- hex, checked by `repose-admin base publish` against the release's
              -- SHA256SUMS or manifest before the row is written (I-1464). "The
              -- latest base" is per format from 0051: a Nix project's builds, bumps
              -- and starts read the newest `nix` row, an erofs project's the newest
              -- `erofs` row with an image for its host's arch (amd64 for x86_64,
              -- arm64 for aarch64). Index (format, released_at desc).

host_sessions (host_id pk, replica_id text, since)          -- which api replica holds the host's stream
gateway_sessions (project_id fk, cert_serial bigint, session_id text default '', opened_at,
              primary key (project_id, cert_serial, session_id))   -- one row per gateway relay (0004, I-176)
settings     (key text pk, value text)                       -- edge_wg_pubkey, edge_wg_endpoint (repose-admin edge init);
              -- default_guest_runtime (I-1462): nix|erofs, the guest_runtime a project
              -- create gets when the request names none; absent means nix. Set with
              -- `repose-admin settings set default_guest_runtime erofs`, per environment
says         (id pk, project_id fk, user_id fk,   -- `repose say` (0039, I-1144)
              tmux_window text, text text, sender text, from_owner bool,
              state text,          -- pending|sending|delivered|waiting|replaced|failed;
                                   -- pending and sending are the hand-off between the api's
                                   -- two processes (0040, I-1162): the http one stores the row
                                   -- and waits on it, the grpc one claims it (sending),
                                   -- delivers it and writes the machine's answer back.
                                   -- A waiting row becomes delivered on the machine's
                                   -- agent_prompted event, and failed (error not_prompted,
                                   -- refusal the machine's sentence) on its
                                   -- agent_not_prompted event (I-1764)
              replaced bool,       -- a message was still waiting in that window (0040)
              error text null,     -- a few words on failed, never the machine's message
              refusal text null,   -- the machine's own sentence naming the agent windows,
                                   -- on not_found and invalid_argument only (0040)
              command_id uuid,     -- the SayToAgent command (idempotency)
              agent_id text null,  -- the agent_id a message to an agent with no terminal was sent to
                                   -- (0060, I-1784); null for a window and older rows
              created_at, updated_at)

triggers     (id pk, project_id fk, name text,     -- `repose triggers` (0043, I-1248)
              kind text,           -- route|schedule
              route_id fk null,    -- the webhook_routes row a route trigger fires on
              spec text null, zone text null,   -- the canonical spec and its IANA zone (I-1252)
              anchor_at null,      -- `every D` counts from here, never from the last fire
              next_at null,        -- the clock's claim point; null for a route trigger
              prompt_path text,    -- a path in the machine; the prompt's TEXT is never here
              workdir text, agent text null,
              timeout_s int, concurrency int,
              gate text null,      -- the admission command, as the user wrote it
              dedupe text null,    -- header:NAME or json:FIELD
              notify text,         -- failed|never
              enabled bool, allow_start bool, stop_after bool, catch_up bool,
              created_at, updated_at,
              unique (project_id, name),
              check (kind = 'schedule' and spec is not null and zone is not null
                     or kind = 'route' and spec is null))

trigger_prompts                                  -- a prompt typed in a browser,
             (project_id fk, trigger_name text,  -- in flight (0044, I-1266)
              workdir text, prompt_path text,    -- where in the machine it goes
              body text,           -- the prompt's TEXT, at most 64 KB. UNLOGGED: the
                                   -- table takes no WAL, so the text reaches no replica
                                   -- and no physical backup. The http process cannot
                                   -- reach a host (I-1162), so this row is the hand-off
                                   -- to the grpc one, which sends WriteTriggerPrompt and
                                   -- deletes the row; a row no machine took is swept
                                   -- after 10 minutes, delivered or not. `triggers` goes
                                   -- on holding a path and never the text
              created_at,
              primary key (project_id, trigger_name))

trigger_runs (id pk, project_id fk,              -- one run (0043, I-1256)
              trigger_id fk null,  -- null once the trigger is removed: a run outlives it,
                                   -- so `repose triggers runs` after an `rm` still shows
                                   -- what the thing did
              trigger_name text,   -- kept on the row for that case
              source text,         -- route|clock|hand
              state text,          -- pending|sending|working|done|failed|timeout|skipped;
                                   -- pending and sending are the hand-off between the api's
                                   -- two processes (I-1162, says' shape): the clock tick or
                                   -- the http process stores the row, the grpc one claims it
                                   -- (sending) and sends RunTrigger. Every surface draws
                                   -- both as `queued`
              reason text null,    -- the bounded enum of features/triggers.md §4; the only
                                   -- free text is a gate's last stderr line, tenant content
              summary text null,   -- 1 KB, the agent's own `repose-notify --done` words:
                                   -- tenant content, as events.summary is, never logged
              link_url text null, link_label text null,   -- the agent's --link (I-931)
              tmux_window text null, dedupe_key text null,
              delivery_id uuid null,  -- the webhook_deliveries row, for a route run
              payload_bytes bigint,  -- `fire --run` replays a run whose bytes are above 0:
                                     -- a payload lives as long as its run row (I-1262)
              skips int,           -- how many refusals this row stands for: an edge-side
                                   -- refusal coalesces into one row per trigger, reason
                                   -- and hour, so a week of them cannot evict the runs
                                   -- that ran (I-1254)
              started_machine bool,  -- this fire started the machine, so --stop-after may
                                     -- stop it again
              payload_path text null, dry_run bool, payload_run uuid null,
                                   -- what the fire asked for, on the row because the row
                                   -- IS the hand-off between the api's two processes;
                                   -- payload_run is shown as replay_of (I-1898)
              duplicate_of uuid null,  -- on a duplicate skip, the run that first let the
                                       -- event in; the hour's coalesced row keeps the
                                       -- latest one sent (0069, I-1898). No foreign key,
                                       -- as payload_run has none
              command_id uuid null,   -- the RunTrigger command (idempotency)
              started_at null, finished_at null, created_at)

schema_migrations (version int pk, name text, applied_at)
```

Indexes: `projects(user_id)`, `projects(host_id) where state in ('running',
'starting')`, `projects(expires_at) where expires_at is not null and
destroyed_at is null` (0010), `events(project_id, ts desc)`, `snapshots(project_id, taken_at
desc)`, `certificates(user_id) where revoked_at is null`, `usage_hours(hour)`,
`usage_hours(project_id, period_start)`, `abuse_events(project_id, ts desc)`,
`questions(project_id, created_at desc)`, `questions(expires_at) where state
= 'pending'`, `questions(deliver_next_at) where state <> 'pending' and
delivered_at is null`, `questions(deliver_command_id)`, `questions(id) where hold_pending` (0058), `says(project_id, created_at desc)`,
`says(project_id, tmux_window) where state = 'waiting'` (0039),
`says(created_at) where state in ('pending', 'sending')` (0040),
`triggers(next_at) where enabled and next_at is not null`,
`triggers(route_id) where route_id is not null`,
`trigger_runs(trigger_id, created_at desc)`,
`trigger_runs(project_id, created_at desc)`,
`trigger_runs(created_at) where state in ('pending', 'sending')`,
`trigger_runs(project_id, finished_at desc) where state <> 'skipped'` (0043,
the unused notice reads it, I-1260), `usage_hours(hour) where
stripe_usage_record_id is null` (unused since I-289), `credit_ledger(user_id, created_at)`,
`subscriptions(user_id) where status in (live) unique`, `subscriptions(user_id,
created_at desc)`, `subscriptions(next_billed_at) where status in (live)`,
`billing_events(received_at desc)` (`billing_events_received`, 0020),
`ops(state) where state in ('pending','running')`, `events_outbox(next_at)`,
`events(user_id, ts desc) where user_id is not null`, `guest_resumes(host_id,
created_at) where decided_at is null` (0022), `waitlist(joined_at,
user_id) where invited_at is null`, `waitlist(hold_until) where invited_at
is not null and converted_at is null`, `hosts(owner_account_id)
where owner_account_id is not null` (0048, the placement filter and the
per-account listing), and the two partial unique indexes on host names,
`hosts(name) where owner_account_id is null` and `hosts(owner_account_id,
name) where owner_account_id is not null` (0048, I-1366).

Migrations `0001_init`, `0002_outbox_sessions_settings`, `0003_billing`,
`0004_gateway_session_id`, `0005_abuse_events`, `0006_questions`, `0007_waitlist`, `0008_plans`, `0009_build_log_ts`, `0010_project_expires_at`, `0011_plan_plus`, `0012_host_prev_cert_serial`, `0013_snapshot_sha256` and the later numbered files in `internal/db/migrations` (through `0051_nonix_base_images`) create all of this; `repose-admin db migrate --down 1` reverts one. Partitions of the
sample tables are created for the current and next month at start and by
the daily job, which also drops partitions past retention.

Rules:

- No `delete` of `projects` rows; `destroyed_at` is set and the row stays for
  usage history. `users.deleted_at` likewise.
- The rest rule (DECISIONS I-818) is the one query that reads
  `meter_samples` on a schedule rather than once: every minute, the last
  15 samples of each project that passes the row's own terms, which the
  `projects(host_id) where state in ('running','starting')` index above
  already narrows. A frozen machine changes nothing about placement:
  `host_reservations` counts its class memory and cores while its state is
  `running`, which is what "the memory stays resident" means.
- `meter_samples`, `proc_samples` and `rest_verdicts` are append-only and
  never joined to
  from request paths; the hourly rollup reads the first two once. The one request
  path that reads them is `GET /projects/:id/samples` (I-492): one
  project, at most seven days, a range scan on each primary key. `rest_verdicts`
  is read by no request path at all: it is the analysis table of I-1152, read
  with psql through `ops/sql/launch.sql` Q13. All three are partitioned
  by month: the api creates the current and next month's partitions at start
  and in its daily job, which also drops the ones past retention and logs
  `partition_drop_fail` with `repose_api_partition_drop_fail_total` when it
  cannot. `ops/sql/partitions.sql` is the same maintenance as SQL functions,
  for an operator with psql and for the dashboard tests; either way a
  partition is dropped only once its whole month is past the retention period,
  so the effective retention is 90 or 30 days plus up to a month. A table added
  to `internal/db.partitionedTables` and left out of `DropExpiredPartitions`
  grows for ever and nothing else breaks, which is what
  `TestPartitions` now reads for all three.
- No connector column holds a plaintext credential (I-1842): `connectors.sealed`
  and `connector_grants.sealed_child` are sealed to the connector proxy, which
  the api cannot open; `connector_children.ciphertext` is the secrets envelope.
  `audit_log.detail` of a connector action carries ids, the kind, the scope and
  handles, never a token.
- Secrets values never appear in `audit_log.detail` or anywhere but
  `secrets.ciphertext` and `webhook_routes.ciphertext`. A webhook row's
  `audit_log.detail` carries the route's name and never its token.
- `credit_ledger` is append-only. A usage debit that has to change is
  corrected by an `adjustment` row referring to the same `ref`, never by
  updating or deleting the original; `usage_hours` is the ledger of record
  for what was used and is corrected the same way, with a `credit` row
  rather than an edit (`ops/RUNBOOK.md` "BillingMismatch").
