-- The GitHub repository a machine clones at its first start (DECISIONS
-- I-1968): owner/repo as GitHub spells it, or null for a machine that
-- gets its checkout from a laptop's sync or has none.
alter table projects add column clone_repository text;
