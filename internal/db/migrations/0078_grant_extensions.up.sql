-- Grant extensions (DECISIONS I-2048, I-2050). connectors.auto_extend: an
-- agent's ask for more time on the machine's live grant, at the same
-- scope, is granted without asking. questions.grant_live_*: the live grant
-- a grant question would replace, when it asked while one was live.
alter table connectors add column auto_extend boolean not null default false;
alter table questions add column grant_live_scope text null;
alter table questions add column grant_live_until timestamptz null;
