-- Account-scoped BYO S3-compatible snapshot storage for owned hosts (DECISIONS I-3048).
-- Credentials are sealed with the account's existing KMS/DEK secret envelope (secrets.Store.SealValue)
-- so zero storage keys ever live on a host.
create table if not exists snapshot_stores (
    id                    uuid primary key default gen_random_uuid(),
    account_id            uuid not null unique references users(id) on delete cascade,
    bucket                text not null,
    region                text not null,
    endpoint              text not null default '',
    prefix                text not null default '',
    disable_sse           boolean not null default false,
    access_key_ciphertext bytea not null,
    secret_key_ciphertext bytea not null,
    wrapped_dek           bytea not null,
    dek_version           text not null,
    access_key_hint       text not null default '',
    created_at            timestamptz not null default now(),
    updated_at            timestamptz not null default now()
);

alter table hosts add column if not exists snapshot_store_id uuid references snapshot_stores(id) on delete set null;
alter table snapshots add column if not exists snapshot_store_id uuid references snapshot_stores(id) on delete set null;
alter table snapshot_packs add column if not exists snapshot_store_id uuid references snapshot_stores(id) on delete set null;

create index if not exists snapshots_store_idx on snapshots (snapshot_store_id) where snapshot_store_id is not null and deleted_at is null;
create index if not exists snapshot_packs_store_idx on snapshot_packs (snapshot_store_id) where snapshot_store_id is not null and deleted_at is null;
