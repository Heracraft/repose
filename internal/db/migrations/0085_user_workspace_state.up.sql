-- Account-wide Workspace UI state synced across browsers, mobile, and desktop
-- (DECISIONS I-2349): custom thread groups, sidebar organization, sort/group
-- modes, collapsed machines, visited/unread timestamps, and global display and
-- default model preferences. Never stores prompt drafts or thread caches.
create table user_workspace_state (
  user_id    uuid primary key references users(id) on delete cascade,
  revision   bigint not null default 1 check (revision >= 1),
  state      jsonb not null default '{}'::jsonb,
  updated_at timestamptz not null default now()
);
