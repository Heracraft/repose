-- The agent a message went to and an event came from, by its opaque
-- agent_id (DECISIONS I-1676, I-1784), so the dashboard can tell two
-- agents of the same name with no terminal apart (two Claude Desktop
-- sessions are both "claude" in tmux_window and agent). Null for an
-- agent in a window, which its window already names, and for rows from
-- before this.
alter table says add column agent_id text;
alter table events add column agent_id text;
