drop index if exists events_dedupe;
create unique index events_dedupe on events(project_id, coalesce(agent,''), coalesce(tmux_window,''), kind, ts_second) where kind in ('completed','needs_input','error');
