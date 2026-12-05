-- The tier of a resting machine's rest, on its projects row (DECISIONS
-- I-1934): 'frozen' when its latest sample said its memory is saved to
-- disk, 'paused' when it said its memory is held, null when unknown.
-- resting_tier_at is that sample's time, or the time a thaw claimed the
-- plan's memory for the machine. A machine counts as frozen, and holds
-- none of the plan's memory, only while resting_tier = 'frozen' and
-- resting_tier_at is at or after resting_since: a tier from an earlier
-- rest never counts. Everything else counts, which is the safe side.
alter table projects add column resting_tier text,
	add column resting_tier_at timestamptz;
