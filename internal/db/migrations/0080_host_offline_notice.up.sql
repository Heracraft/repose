-- Offline notices for a host an account owns (DECISIONS I-2058).
-- offline_since is the last heartbeat before an outage whose host_offline
-- notice went out; it is cleared when the host_back notice goes out, or
-- without a notice when the host is retired or lost. offline_notice_at is
-- when the last host_offline went out, kept after the host is back, so a
-- flapping host is told at most once an hour. Both null on a host repose
-- runs.
alter table hosts add column if not exists offline_since timestamptz;
alter table hosts add column if not exists offline_notice_at timestamptz;
