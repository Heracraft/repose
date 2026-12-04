-- The agent relay's machine switch (DECISIONS I-1786): false keeps a
-- machine's agents from messaging each other. Carried to the guest in
-- project.json at its next start; on by default.
alter table projects add column agent_relay boolean not null default true;
