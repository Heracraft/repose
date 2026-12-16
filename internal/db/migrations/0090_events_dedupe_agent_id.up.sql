-- Include agent_id in the per-second dedupe index so a windowless agent event
-- and a same-named tmux window event (or two windowless agents) firing in the
-- same second never collide (DECISIONS I-2584).
drop index if exists events_dedupe;
create unique index events_dedupe on events(project_id, coalesce(agent,''), coalesce(tmux_window,''), coalesce(agent_id,''), kind, ts_second) where kind in ('completed','needs_input','error');
