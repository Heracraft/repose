-- Cardless 7-day Cloud Solo trials gated by immutable GitHub numeric user ID,
-- account age, and public activity (DECISIONS I-2361, I-2362).
alter table users
  add column github_user_id bigint,
  add column github_created_at timestamptz,
  add column github_public_repos integer,
  add column github_public_activity integer,
  add column github_checked_at timestamptz;

create index users_github_user_id_idx on users (github_user_id) where github_user_id is not null;

-- Extend user_passes with kind and optional per-grant disk/egress overrides
-- so cardless Cloud Solo trials reuse the hosted pass enforcement, dunning,
-- seat, and carryover pipeline without duplicating billing state.
alter table user_passes
  add column kind text not null default 'pass' check (kind in ('pass', 'cloud_trial')),
  add column disk_gb integer check (disk_gb is null or disk_gb > 0),
  add column egress_gb integer check (egress_gb is null or egress_gb > 0);

create index user_passes_open_kind_idx on user_passes (kind, ends_at) where closed_at is null;

-- Durable one-trial-per-GitHub-numeric-ID ledger. Survives handle renames,
-- account deletion, and re-signup under a new Logto subject.
create table cloud_trial_claims (
  github_user_id bigint primary key,
  user_id        uuid references users(id) on delete set null,
  pass_id        uuid references user_passes(id) on delete set null,
  claimed_at     timestamptz not null default now()
);

-- Interactive Workspace activity timestamp per project, separate from
-- gateway_sessions so open browser tabs never block idle resting while still
-- informing the unattended sustained-CPU guard (DECISIONS I-2362).
alter table projects
  add column workspace_active_at timestamptz;
