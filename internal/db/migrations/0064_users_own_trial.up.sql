-- The Own hardware trial (DECISIONS I-1814): 14 days with no card, kept
-- in repose, once per account. own_trial_ends_at is set by the first
-- POST /hosts from an account with no plan and never cleared, so a second
-- trial cannot start. own_trial_closed_at is when the end was acted on
-- (machines on the account's own hosts stopped after a snapshot, unless a
-- plan was chosen by then), so the dunning tick does it once.
alter table users add column own_trial_ends_at timestamptz;
alter table users add column own_trial_closed_at timestamptz;
