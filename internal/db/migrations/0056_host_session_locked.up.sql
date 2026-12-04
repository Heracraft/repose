-- The Mac's user is logged in with the screen locked, from hostd's
-- heartbeat (DECISIONS I-1726): resting machines keep their memory until
-- the unlock. False on every other host and before this.
alter table hosts add column if not exists session_locked boolean not null default false;
