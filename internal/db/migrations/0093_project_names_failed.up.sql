-- Whether the running machine could look up no name (DECISIONS I-2680), as
-- its host last said. Only a host an account owns says it.
alter table projects add column names_failed boolean not null default false;
