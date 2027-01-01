drop table if exists voice_jobs;

alter table hosts drop column if exists voice_ready;
alter table hosts drop column if exists voice_model;
alter table hosts drop column if exists voice_sent;
alter table hosts drop column if exists voice_choice;
alter table hosts drop column if exists voice_state;
