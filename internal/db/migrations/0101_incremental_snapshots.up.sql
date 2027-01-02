-- Block-level incremental snapshots and content-addressed pack tracking (DECISIONS I-3046).
alter table snapshots add column if not exists format text not null default 'extents';
alter table snapshots add column if not exists uploaded_bytes bigint;
alter table snapshots add column if not exists storage_backend text;

create table if not exists snapshot_packs (
    id              uuid primary key default gen_random_uuid(),
    project_id      uuid not null references projects(id) on delete cascade,
    blob_path       text not null unique,
    bytes           bigint not null default 0,
    sha256          text not null default '',
    storage_backend text,
    created_at      timestamptz not null default now(),
    deleted_at      timestamptz
);

create index if not exists snapshot_packs_live_project_idx
    on snapshot_packs (project_id) where deleted_at is null;

create index if not exists snapshot_packs_gc_idx
    on snapshot_packs (created_at) where deleted_at is null;

create table if not exists snapshot_pack_refs (
    snapshot_id uuid not null references snapshots(id) on delete cascade,
    pack_id     uuid not null references snapshot_packs(id) on delete cascade,
    primary key (snapshot_id, pack_id)
);

create index if not exists snapshot_pack_refs_pack_idx
    on snapshot_pack_refs (pack_id);
