-- Hosted trial passes (DECISIONS I-2111, I-2112): invite-only, time-boxed
-- Solo, Plus or Pro access with no card, enforced by the compute gate and
-- separate from Polar subscriptions and billing-exempt accounts.
create table passes (
  id          uuid primary key default gen_random_uuid(),
  code        text not null unique,
  plan        text not null check (plan in ('solo', 'plus', 'pro')),
  days        integer not null check (days > 0 and days <= 365),
  max_uses    integer not null default 1 check (max_uses > 0),
  uses_count  integer not null default 0 check (uses_count >= 0 and uses_count <= max_uses),
  expires_at  timestamptz,
  revoked_at  timestamptz,
  note        text not null default '',
  created_by  text not null default '',
  created_at  timestamptz not null default now()
);

create table user_passes (
  id          uuid primary key default gen_random_uuid(),
  user_id     uuid not null references users(id) on delete cascade,
  pass_id     uuid references passes(id) on delete set null,
  plan        text not null check (plan in ('solo', 'plus', 'pro')),
  seats       integer not null check (seats > 0),
  starts_at   timestamptz not null,
  ends_at     timestamptz not null check (ends_at > starts_at),
  closed_at   timestamptz,
  granted_by  text not null default '',
  note        text not null default '',
  created_at  timestamptz not null default now()
);

create index user_passes_user_idx on user_passes (user_id, created_at desc);
create index user_passes_open_ends_idx on user_passes (ends_at) where closed_at is null;
create unique index user_passes_one_open_idx on user_passes (user_id) where closed_at is null;
create unique index user_passes_pass_user_idx on user_passes (pass_id, user_id) where pass_id is not null;
