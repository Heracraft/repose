-- A hold the dashboard took on the api's http process, waiting for the
-- grpc process's questions worker to tell the machine its new deadline
-- (DECISIONS I-1770): the http process holds no host's stream (I-1162).
alter table questions add column if not exists hold_pending boolean not null default false;
create index if not exists questions_hold_pending on questions (id) where hold_pending;
