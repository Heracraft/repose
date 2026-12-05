-- A GitHub connector's repositories (critic cr-cn-more P0-1, DECISIONS
-- I-1856): the repositories of the installation the connecting owner
-- reaches, read with their own GitHub login at connect, as
-- [{id, name, push}]. Every installation token is minted for these ids
-- only (the editor scope for those with push), so a token never reaches
-- further than the owner who connected it. Not a secret.
alter table connectors add column if not exists github_repos jsonb;

-- A connector whose provider's MCP server did not answer at the last
-- check (a Coolify with MCP off, owner ruling 2026-11-30): machines get no
-- MCP entry for it, and reach its REST API through the relay.
alter table connectors add column if not exists mcp_off boolean not null default false;
