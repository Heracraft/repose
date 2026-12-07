-- Why a machine resting paused past the freeze line is not frozen
-- (ENG-402, DECISIONS I-2022): the sample's GuestSample.freeze_held,
-- one of webhook|no_key|too_large|no_room|failed, kept only on a resting
-- minute; null otherwise and from a hostd older than it. The api's
-- resting.not_frozen and the not_frozen event read it.
alter table meter_samples add column freeze_held text;
