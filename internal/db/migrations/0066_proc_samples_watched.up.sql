-- A process name stored only because the abuse list watches it, below
-- the sample's top 50 by CPU (DECISIONS I-1826). The user's own samples
-- leave these rows out, so a tenant cannot learn the operator's list by
-- running candidate names and reading which come back (cr-sec P2-1);
-- the operator's Abuse panel still reads them.
alter table proc_samples add column watched boolean not null default false;
