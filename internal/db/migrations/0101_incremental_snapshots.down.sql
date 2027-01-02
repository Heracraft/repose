drop index if exists snapshot_pack_refs_pack_idx;
drop table if exists snapshot_pack_refs;
drop index if exists snapshot_packs_gc_idx;
drop index if exists snapshot_packs_live_project_idx;
drop table if exists snapshot_packs;

alter table snapshots drop column if exists storage_backend;
alter table snapshots drop column if exists uploaded_bytes;
alter table snapshots drop column if exists format;
