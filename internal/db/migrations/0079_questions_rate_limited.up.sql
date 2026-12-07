-- A grant ask over the machine's limit (DECISIONS I-2051) is stored closed
-- as rate_limited, its answer the seconds to wait; repose-ask exits 9.
alter table questions drop constraint if exists questions_state;
alter table questions add constraint questions_state check (state in ('pending','answered','cancelled','expired','no_channel','no_connector','duplicate','rate_limited'));
