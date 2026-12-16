-- Short-lived opaque tokens for Azure connector onboarding (DECISIONS I-2357):
-- `azure_template` serves a connector's compiled ARM template and portal wizard
-- JSON to portal.azure.com without exposing connector UUIDs; `azure_callback`
-- is a single-use token letting Cloud Shell post non-secret identity IDs back
-- while the connector is still in `setup` state.
create table connector_setup_tokens (
    token_hash   bytea primary key,
    connector_id uuid not null references connectors(id) on delete cascade,
    purpose      text not null check (purpose in ('azure_template', 'azure_callback')),
    expires_at   timestamptz not null,
    used_at      timestamptz,
    created_at   timestamptz not null default now()
);

create index connector_setup_tokens_connector_idx
    on connector_setup_tokens (connector_id, purpose, created_at desc);
