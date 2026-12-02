-- A duplicate skip names the run that first let its event in, so a
-- surface can say "same event as run X" and replay X's payload
-- (DECISIONS I-1898). On the hour's coalesced row of duplicates it is the
-- latest one. No foreign key, as payload_run has none: a run outlives the
-- 20 a trigger keeps only as this id.
alter table trigger_runs add column if not exists duplicate_of uuid;
