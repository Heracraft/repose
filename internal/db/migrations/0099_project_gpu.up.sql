-- Opt-in Apple Silicon GPU passthrough (DECISIONS I-2808).
alter table projects add column gpu boolean not null default false;
