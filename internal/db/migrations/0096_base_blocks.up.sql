-- The block list of an Ubuntu image, per arch (DECISIONS I-2678): with it a
-- host's first machine starts on the part of the image that is there. Null on
-- a base published without one, and on nix rows.
alter table base_versions
  add column blocks_amd64_url text, add column blocks_amd64_sha256 text,
  add column blocks_arm64_url text, add column blocks_arm64_sha256 text;
