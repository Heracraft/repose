-- A temporary project's checkout remote (DECISIONS I-1918): the
-- repository its machine was made from, for GitHub reach only. remote_url
-- stays null for it (I-347), so it never takes the checkout's project.
alter table projects add column if not exists checkout_remote text;
