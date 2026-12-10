-- hostd's version and its updater's last install on each host, and the
-- owner's update hold (DECISIONS I-2065, I-2066). hostd_version comes from
-- every Hello of a hostd from I-2065 on, on every host. The update_*
-- columns are the last install repose-hostd-update reported on a host an
-- account owns: outcome updated, rolled_back or selftest_failed, the
-- version it tried and the one it replaced, and when. update_hold_until is
-- the owner's hold, null for none; the api sends it to the host whenever
-- the host's Hello reports another. update_hold_sent is the hold, in unix
-- seconds (0 for none), the host last reported or was last sent, so the
-- delivery loop sends only a change.
alter table hosts add column if not exists hostd_version text;
alter table hosts add column if not exists update_outcome text;
alter table hosts add column if not exists update_version text;
alter table hosts add column if not exists update_from text;
alter table hosts add column if not exists update_at timestamptz;
alter table hosts add column if not exists update_hold_until timestamptz;
alter table hosts add column if not exists update_hold_sent bigint;
