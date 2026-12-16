alter table projects
  drop column if exists workspace_active_at;

drop table if exists cloud_trial_claims;

drop index if exists user_passes_open_kind_idx;

alter table user_passes
  drop column if exists egress_gb,
  drop column if exists disk_gb,
  drop column if exists kind;

drop index if exists users_github_user_id_idx;

alter table users
  drop column if exists github_checked_at,
  drop column if exists github_public_activity,
  drop column if exists github_public_repos,
  drop column if exists github_created_at,
  drop column if exists github_user_id;
