update connector_grants set granted_via = 'standing' where granted_via = 'automatic';
alter table connector_grants drop constraint if exists connector_grants_via;
alter table connector_grants add constraint connector_grants_via
  check (granted_via in ('dashboard','link','cli','standing'));
alter table users drop column if exists github_automatic;
