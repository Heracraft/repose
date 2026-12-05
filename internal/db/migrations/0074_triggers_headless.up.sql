-- A trigger's headless setting (DECISIONS I-1941): true runs the agent's
-- one-shot form, and the run ends when the agent exits. false keeps the
-- interactive window every trigger had before it.
alter table triggers add column headless boolean not null default false;
