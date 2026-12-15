-- Auto-approve safe read-only narrow connector grants (DECISIONS I-2344).
-- connectors.auto_read: when on, an agent's ask for a safe narrow :read scope
-- is granted immediately without waking the owner. questions.grant_auto_read:
-- marks an automatically granted safe-read question so host resends emit its
-- quiet event notice idempotently.
alter table connectors add column if not exists auto_read boolean not null default false;
alter table questions add column if not exists grant_auto_read boolean not null default false;
