drop index if exists snapshot_packs_store_idx;
drop index if exists snapshots_store_idx;

alter table snapshot_packs drop column if exists snapshot_store_id;
alter table snapshots drop column if exists snapshot_store_id;
alter table hosts drop column if exists snapshot_store_id;

drop table if exists snapshot_stores;
