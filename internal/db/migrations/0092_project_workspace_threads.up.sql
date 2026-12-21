-- Workspace thread index per project (DECISIONS I-2609, amends I-2349): the
-- small list a browser needs to draw a resting machine's threads on a device
-- that never saw them live. Workspace clients write it from a live thread
-- list; one bounded row per project, removed when the project is destroyed.
-- Holds thread ids, titles, agent kinds, pinned/settled flags and timestamps.
-- Never holds prompts, turns, tool output, attachments or guest paths.
create table project_workspace_threads (
  project_id uuid primary key references projects(id) on delete cascade,
  threads    jsonb not null default '[]'::jsonb,
  updated_at timestamptz not null default now()
);
