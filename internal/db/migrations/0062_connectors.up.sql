-- Connectors (DECISIONS I-1834 to I-1862; docs/proposals/2026-11-30-connectors.md
-- §12): a provider account connected once to a repose account, used by a
-- project's machine under a grant. No column here holds a plaintext
-- credential (I-1842): `sealed` and `sealed_child` are sealed to the
-- connector proxy's key, which the api cannot open; connector_children's
-- ciphertext is AES-GCM under the account's data key, the envelope named
-- secrets use; every other column is an id, a state or a non-secret input.

-- The per-account gate while the program runs (I-1862): connectors_not_enabled
-- for an account whose flag is false.
alter table users add column if not exists connectors_enabled boolean not null default false;

-- The proxy's keys (I-1840): the seed wrapped by Key Vault's connector-wrap
-- key, which the api cannot unwrap, and the chain MAC the proxy checks.
-- The row the api seals new parents to is the newest with active_at set
-- and retired_at null.
create table connector_proxy_keys (
  id             uuid primary key,
  box_public     bytea not null,
  wrapped_seed   bytea,                -- null once retired
  chain_mac      bytea,                -- by the previous key; null for the pinned first
  kv_key_version text not null default '',
  created_at     timestamptz not null default now(),
  active_at      timestamptz,
  retired_at     timestamptz,
  constraint connector_proxy_keys_public check (length(box_public) = 32)
);

create table connectors (
  id            uuid primary key,
  user_id       uuid not null references users(id) on delete cascade,
  name          text not null,
  kind          text not null,
  inputs        jsonb not null default '{}'::jsonb,
  sealed        bytea,                 -- the sealed parent; null for federate and github
  sealed_key_id uuid references connector_proxy_keys(id),
  mcp_cache     jsonb,                 -- initialize and tools/list, from connect and the daily check
  env_default   boolean not null default false,
  status        text not null default 'ok',
  status_reason text,
  status_at     timestamptz not null default now(),
  notified_at   timestamptz,           -- when the owner was told it broke; cleared when it is ok again
  checked_at    timestamptz,
  created_at    timestamptz not null default now(),
  updated_at    timestamptz not null default now(),
  unique (user_id, name),
  constraint connectors_name check (name ~ '^[a-z][a-z0-9-]{1,31}$'),
  constraint connectors_kind check (kind in ('github','aws','azure','gcp','cloudflare','grafana','coolify')),
  constraint connectors_status check (status in ('ok','expiring','broken'))
);
create index connectors_user on connectors(user_id);
create unique index connectors_env_default on connectors(user_id, kind) where env_default;
create trigger connectors_updated_at before update on connectors for each row execute function set_updated_at();

-- No rows: every project of the account may ask (I-1852).
create table connector_projects (
  connector_id uuid not null references connectors(id) on delete cascade,
  project_id   uuid not null references projects(id) on delete cascade,
  primary key (connector_id, project_id)
);

-- A standing grant: issued at every start of the project without asking.
create table connector_standing (
  connector_id   uuid not null references connectors(id) on delete cascade,
  project_id     uuid not null references projects(id) on delete cascade,
  scope          text not null,
  max_duration_s integer not null,
  created_at     timestamptz not null default now(),
  primary key (connector_id, project_id),
  constraint connector_standing_duration check (max_duration_s between 60 and 86400)
);

create table connector_grants (
  id               uuid primary key,
  connector_id     uuid not null references connectors(id) on delete cascade,
  project_id       uuid not null references projects(id) on delete cascade,
  guest_id         uuid not null,
  scope            text not null,
  starts_at        timestamptz not null default now(),
  expires_at       timestamptz not null,
  ended_at         timestamptz,
  end_reason       text,
  question_id      uuid,
  granted_via      text not null,
  sealed_child     bytea,              -- relay only: the child sealed by the proxy
  sealed_child_exp timestamptz,
  mint_count       integer not null default 0,  -- n of the last repose-<connector id>-<grant id>-<n>
  minted_at        timestamptz,        -- when mint_count last moved: the sweep leaves that mint alone 10 minutes
  pending_reason   text,               -- why the credential is not made yet (proxy_unreachable, ...)
  next_try_at      timestamptz,
  token_pushed_at  timestamptz,        -- federate: when the last token went to the guest
  created_at       timestamptz not null default now(),
  updated_at       timestamptz not null default now(),
  constraint connector_grants_via check (granted_via in ('dashboard','link','cli','standing')),
  constraint connector_grants_end check (end_reason is null or end_reason in ('expired','revoked','stopped','destroyed','restored','disconnected','replaced'))
);
create index connector_grants_live on connector_grants(project_id) where ended_at is null;
create index connector_grants_connector on connector_grants(connector_id, created_at desc);
create unique index connector_grants_one_live on connector_grants(connector_id, guest_id) where ended_at is null;
create trigger connector_grants_updated_at before update on connector_grants for each row execute function set_updated_at();

-- Every minted child, one row per mint (I-1856). handle is the provider's
-- id, never the value. ciphertext is null for a child only the proxy holds
-- (Grafana's, sealed into sealed_child).
create table connector_children (
  id             uuid primary key,
  grant_id       uuid not null references connector_grants(id) on delete cascade,
  connector_id   uuid not null references connectors(id) on delete cascade,
  name           text not null,
  handle         text not null,
  ciphertext     bytea,
  dek_wrapped    bytea,
  kv_key_version text,
  expires_at     timestamptz not null,
  revoked_at     timestamptz,
  created_at     timestamptz not null default now(),
  unique (connector_id, handle),
  unique (name)
);
create index connector_children_unrevoked on connector_children(grant_id) where revoked_at is null;

-- Every seal id the proxy made, so a grant's end can revoke them (I-1838).
create table connector_seals (
  sid        uuid primary key,
  grant_id   uuid not null references connector_grants(id) on delete cascade,
  guest_id   uuid not null,
  expires_at timestamptz not null,
  revoked_at timestamptz
);
create index connector_seals_revoked on connector_seals(expires_at) where revoked_at is not null;

-- Relayed bytes per project per minute, from the proxy (I-1864): bytes_out
-- is what the proxy sent the provider, bytes_in what it answered.
create table connector_egress (
  project_id uuid not null references projects(id) on delete cascade,
  minute     timestamptz not null,
  bytes_in   bigint not null default 0,
  bytes_out  bigint not null default 0,
  primary key (project_id, minute)
);

-- A grant question (I-1852): `repose-ask --grant CONNECTOR`. A question for a
-- connector that does not exist or that the project may not use closes at
-- once as no_connector, which repose-ask exits 8 on.
alter table questions add column if not exists grant_connector_id uuid;
alter table questions drop constraint if exists questions_state;
alter table questions add constraint questions_state check (state in ('pending','answered','cancelled','expired','no_channel','no_connector','duplicate'));
alter table questions add column if not exists grant_scope text;
alter table questions add column if not exists grant_duration_s integer;
-- The UpdateConnectors op a grant answer queued: the close reaches the
-- machine once that op has finished, so the grant is there first.
alter table questions add column if not exists grant_op_id uuid;
