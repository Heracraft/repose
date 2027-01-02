-- Track when a scheduled snapshot check found zero changed blocks so the active
-- off-site snapshot scheduler does not re-check the same unchanged project
-- every tick (DECISIONS I-3047).
alter table projects add column if not exists last_snapshot_check_at timestamptz;
