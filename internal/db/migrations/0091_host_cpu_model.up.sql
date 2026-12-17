-- Host CPU model string ("Intel(R) Xeon(R) ...", "Apple M4", etc.) reported
-- via HostInfo.cpu_model and Hello.cpu_model (DECISIONS I-2592).
alter table hosts add column if not exists cpu_model text;
