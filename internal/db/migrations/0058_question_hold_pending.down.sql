drop index if exists questions_hold_pending;
alter table questions drop column if exists hold_pending;
