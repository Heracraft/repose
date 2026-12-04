-- The tier of a resting machine's rest on its minute (DECISIONS I-1818):
-- 'paused' (its memory held, a wake in under a second) or 'frozen' (its
-- memory saved to disk, encrypted, and its RAM given back to the host; a
-- wake reads the save first). Null when the machine is not resting, and
-- from a hostd older than I-1818, which the api reads as 'paused'.
alter table meter_samples add column resting_tier text;
