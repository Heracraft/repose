alter table base_versions
  drop column if exists blocks_amd64_url, drop column if exists blocks_amd64_sha256,
  drop column if exists blocks_arm64_url, drop column if exists blocks_arm64_sha256;
