-- 0071_notify_email_off (DECISIONS I-1924): email notifications are off
-- for a new account.
alter table users alter column notify_email set default false;

-- An existing account keeps an explicit off. An "on" cannot be told apart
-- from the old default, so it is read as never chosen and goes off too,
-- unless email is the account's only working channel: then it stays on,
-- so no account loses every notification at once. Account mail
-- (payments, plan, waitlist) ignores notify_email and is unaffected.
update users u set notify_email = false
 where u.notify_email
   and (coalesce(u.ntfy_url, '') <> ''
        or (coalesce(u.gchat_url, '') <> '' and u.gchat_broken_at is null)
        or exists (select 1 from slack_installs s where s.user_id = u.id and s.broken_at is null));
