-- Whether an x86 server an account owns saves machines' memory to its disk
-- (DECISIONS I-2722). freeze_state is hostd's word: on, off, no_tpm,
-- no_tools or no_key; null from a host that has no such setting.
-- freeze_choice is the owner's, on or off, null for none. freeze_sent is
-- the choice the host last reported or was last sent, so the delivery loop
-- sends only a change. freeze_tpm is true when the host's wrapping key is
-- sealed to a TPM 2.0.
alter table hosts add column if not exists freeze_state text;
alter table hosts add column if not exists freeze_choice text;
alter table hosts add column if not exists freeze_sent text;
alter table hosts add column if not exists freeze_tpm boolean not null default false;
