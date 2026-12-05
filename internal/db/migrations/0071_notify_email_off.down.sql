-- The accounts 0071 turned off are not known, so they stay off; only the
-- default goes back.
alter table users alter column notify_email set default true;
