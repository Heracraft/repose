-- Opt-in host GPU speech-to-text via pinned headless Hex sidecar (DECISIONS I-2819).
-- voice_state is hostd's reported state: off, installing, on, no_room, or error;
-- null from hosts without host_voice capability. voice_choice is the owner's
-- setting (on or off, null for never set). voice_sent tracks the last choice
-- sent/reported so the delivery loop sends only changes.
alter table hosts add column if not exists voice_state text;
alter table hosts add column if not exists voice_choice text;
alter table hosts add column if not exists voice_sent text;
alter table hosts add column if not exists voice_model text;
alter table hosts add column if not exists voice_ready boolean not null default false;

-- Ephemeral cross-replica hand-off for API_MODE=http -> API_MODE=grpc voice
-- requests (DECISIONS I-2819). Privacy invariant: API_MODE=grpc clears
-- audio_wav immediately on claim, API_MODE=http deletes the row immediately
-- after reading the result, and a 2-minute reaper sweeps any abandoned rows.
create table if not exists voice_jobs (
    id            uuid primary key,
    user_id       uuid not null references users(id) on delete cascade,
    host_id       uuid not null references hosts(id) on delete cascade,
    kind          text not null check (kind in ('warm', 'transcribe')),
    model         text not null default '',
    language      text not null default '',
    audio_wav     bytea,
    state         text not null check (state in ('pending', 'sending', 'done', 'failed')),
    transcript    text not null default '',
    duration_ms   bigint not null default 0,
    inference_ms  bigint not null default 0,
    ready         boolean not null default false,
    warm_ms       bigint not null default 0,
    result_model  text not null default '',
    error_code    text not null default '',
    error_message text not null default '',
    created_at    timestamptz not null default now(),
    updated_at    timestamptz not null default now()
);

create index if not exists voice_jobs_pending_idx on voice_jobs (state, created_at);
