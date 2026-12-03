-- 0072_push_subscriptions (DECISIONS I-1926): browser notifications. One
-- row per browser that turned them on from the dashboard: its push
-- service endpoint and the two keys the payload is encrypted to. The
-- endpoint is a capability URL (whoever holds it can post to the
-- browser's push queue, though only the platform's VAPID key is
-- accepted), so it is never returned or logged; the api returns
-- endpoint_hash to let a page find its own row.
create table push_subscriptions (
  id          uuid primary key,
  user_id     uuid not null references users(id) on delete cascade,
  endpoint    text not null unique,
  p256dh      text not null,
  auth        text not null,
  -- A few words naming the browser, from its User-Agent at subscribe
  -- time ("Chrome on macOS"); never the header itself.
  label       text not null default '',
  created_at  timestamptz not null default now(),
  last_ok_at  timestamptz
);
create index push_subscriptions_user on push_subscriptions (user_id);
