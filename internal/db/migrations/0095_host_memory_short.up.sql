-- A Mac that is swapping for want of memory (DECISIONS I-2698), from every
-- heartbeat, and what its programs other than its machines hold then; the
-- host list says so and who holds the most.
alter table hosts add column if not exists memory_short boolean not null default false;
alter table hosts add column if not exists other_programs_bytes bigint not null default 0;
