-- App mode's grant of a machine's own GitHub repository is recorded as
-- automatic, not standing, and each account may turn it off (DECISIONS
-- I-1908).

alter table users add column if not exists github_automatic boolean not null default true;

alter table connector_grants drop constraint if exists connector_grants_via;
alter table connector_grants add constraint connector_grants_via
  check (granted_via in ('dashboard','link','cli','standing','automatic'));

-- Until now App mode's grants were recorded as standing: a GitHub grant
-- recorded so on a project with no standing grant of that connector.
update connector_grants g set granted_via = 'automatic'
  from connectors c
 where c.id = g.connector_id and c.kind = 'github' and g.granted_via = 'standing'
   and not exists (select 1 from connector_standing st where st.connector_id = g.connector_id and st.project_id = g.project_id);
