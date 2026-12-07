update questions set state = 'cancelled', answer = null where state = 'rate_limited';
alter table questions drop constraint if exists questions_state;
alter table questions add constraint questions_state check (state in ('pending','answered','cancelled','expired','no_channel','no_connector','duplicate'));
