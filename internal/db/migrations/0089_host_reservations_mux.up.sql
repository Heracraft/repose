-- Freeze-based host RAM multiplexing (DECISIONS I-2582): split
-- host_reservations into active (non-frozen) guests and frozen guests.
-- Frozen guests have exited their hypervisor and returned their RAM and
-- vCPUs to the host, so reserved_bytes, guests, and vcpu_milli count
-- only active guests while frozen_bytes and frozen_guests track frozen
-- guests for the scheduler's thaw headroom buffer.
create or replace view host_reservations as
  select host_id,
         coalesce(sum(case when not coalesce(resting_since is not null and resting_tier = 'frozen' and resting_tier_at >= resting_since, false)
                           then case class
                                  when 'tiny' then 2::bigint<<30
                                  when 'small' then 4::bigint<<30
                                  when 'large' then 8::bigint<<30
                                  else 16::bigint<<30 end
                           else 0 end), 0)::bigint as reserved_bytes,
         count(*) filter (where not coalesce(resting_since is not null and resting_tier = 'frozen' and resting_tier_at >= resting_since, false))::integer as guests,
         coalesce(sum(case when not coalesce(resting_since is not null and resting_tier = 'frozen' and resting_tier_at >= resting_since, false)
                           then case class
                                  when 'tiny' then 500
                                  when 'small' then 1000
                                  when 'large' then 2000
                                  else 4000 end
                           else 0 end), 0)::integer as vcpu_milli,
         coalesce(sum(case when coalesce(resting_since is not null and resting_tier = 'frozen' and resting_tier_at >= resting_since, false)
                           then case class
                                  when 'tiny' then 2::bigint<<30
                                  when 'small' then 4::bigint<<30
                                  when 'large' then 8::bigint<<30
                                  else 16::bigint<<30 end
                           else 0 end), 0)::bigint as frozen_bytes,
         count(*) filter (where coalesce(resting_since is not null and resting_tier = 'frozen' and resting_tier_at >= resting_since, false))::integer as frozen_guests
    from projects
   where host_id is not null
     and state in ('creating','building','starting','running','stopping','restoring')
   group by host_id;
