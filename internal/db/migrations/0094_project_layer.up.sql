-- The core layer each machine runs, as its host reports it (DECISIONS
-- I-2689). layer_version is what all of the machine runs, "base-..." for the
-- base image's own files; null before a host has looked. layer_features are
-- the words of what a machine on it can do. The attempt columns say how the
-- newest release ended there.
alter table projects
  add column layer_version         text,
  add column layer_target          text,
  add column layer_features        text[] not null default '{}',
  add column layer_attempt_version text,
  add column layer_result          text,
  add column layer_reason          text,
  add column layer_at              timestamptz;
