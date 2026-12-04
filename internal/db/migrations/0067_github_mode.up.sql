-- GitHub on the machines is one mode per account, and the GitHub connector
-- acts as the user who connected it (DECISIONS I-1872, I-1874).

alter table users add column if not exists github_mode text not null default 'login';
update users set github_mode = case when gh_login_copy then 'login' else 'none' end;
alter table users add constraint users_github_mode check (github_mode in ('login','app','none'));

-- The connecting user's token and refresh token, sealed with the account's
-- data key (the connector_children envelope); github_refreshed_at is when
-- the pair last rotated, and every live child made before it is made again.
alter table connectors add column if not exists github_ciphertext bytea;
alter table connectors add column if not exists github_dek_wrapped bytea;
alter table connectors add column if not exists github_kv_key_version text;
alter table connectors add column if not exists github_refreshed_at timestamptz;

-- A grant narrowed to one repository (owner/repo): App mode's default.
alter table connector_grants add column if not exists github_repo text;

-- Connectors made before have no refresh token: connecting again fixes them.
update connectors set status = 'broken', status_reason = 'signin_needed', status_at = now()
  where kind = 'github' and github_ciphertext is null;
