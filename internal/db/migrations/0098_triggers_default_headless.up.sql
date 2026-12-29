-- Triggers default to non-interactive (headless one-shot) runs, while
-- interactive runs open a Workspace thread (DECISIONS I-2771, amending I-1941).
-- Backfill existing non-agy triggers safely; agy has no one-shot CLI form.
alter table triggers alter column headless set default true;

update triggers t
set headless = true
from projects p
where t.project_id = p.id
  and t.headless = false
  and coalesce(nullif(t.agent, ''), p.agent_default, '') <> 'agy';
