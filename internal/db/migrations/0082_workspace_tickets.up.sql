-- Hosted workspace stream tickets (DECISIONS I-2083): short-lived (2 minute)
-- cookie credentials authenticating SSE and PTY WebSocket connections to a
-- project's guest workspace daemon. Stored as sha256(ticket) only.
create table workspace_stream_tickets (
  id         uuid primary key,
  hash       bytea not null,
  project_id uuid not null references projects(id) on delete cascade,
  user_id    uuid not null references users(id) on delete cascade,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null
);
create unique index workspace_stream_tickets_hash on workspace_stream_tickets (hash);
create index workspace_stream_tickets_project on workspace_stream_tickets (project_id);
create index workspace_stream_tickets_expires_idx on workspace_stream_tickets (expires_at);
