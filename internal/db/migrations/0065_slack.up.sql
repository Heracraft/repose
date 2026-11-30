-- Slack, a bot app (DECISIONS I-1800). One install per repose account:
-- the workspace, the Slack user who added the app (the only one whose
-- answers count), where messages go (null channel_id: a DM to that user),
-- and the bot token, a credential, held as ciphertext under the account's
-- data key the way a webhook route's token is (I-1110), never in a column
-- of its own shape. broken_at is set once when Slack refuses the token or
-- the channel, or the app is uninstalled, and nothing is sent while it is.
create table slack_installs (
  user_id        uuid primary key references users(id) on delete cascade,
  team_id        text not null,
  team_name      text not null,
  app_id         text not null,
  bot_user_id    text not null,
  installer      text not null,
  channel_id     text,
  channel_name   text,
  ciphertext     bytea not null,
  dek_wrapped    bytea not null,
  kv_key_version text not null,
  broken_at      timestamptz,
  created_at     timestamptz not null default now(),
  updated_at     timestamptz not null default now()
);
create index slack_installs_team on slack_installs (team_id);
create trigger slack_installs_updated_at before update on slack_installs for each row execute function set_updated_at();

-- Where a question's Slack message is, so the message can be updated in
-- place (chat.update) when the question closes by any route.
create table slack_messages (
  question_id uuid primary key references questions(id) on delete cascade,
  user_id     uuid not null references users(id) on delete cascade,
  channel     text not null,
  ts          text not null,
  created_at  timestamptz not null default now()
);
