alter table connector_grants drop column if exists github_repo;
alter table connectors drop column if exists github_refreshed_at;
alter table connectors drop column if exists github_kv_key_version;
alter table connectors drop column if exists github_dek_wrapped;
alter table connectors drop column if exists github_ciphertext;
alter table users drop constraint if exists users_github_mode;
alter table users drop column if exists github_mode;
