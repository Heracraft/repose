-- Include tmux_window in the per-second dedupe index so two events from
-- different windows of the same agent in the same second never collide.
drop index if exists events_dedupe;
create unique index events_dedupe on events(project_id, coalesce(agent,''), coalesce(tmux_window,''), kind, ts_second) where kind in ('completed','needs_input','error');
