drop view host_reservations;
create view host_reservations as
  select host_id,
         coalesce(sum(case class
                        when 'tiny' then 2::bigint<<30
                        when 'small' then 4::bigint<<30
                        when 'large' then 8::bigint<<30
                        else 16::bigint<<30 end), 0)::bigint as reserved_bytes,
         count(*)::integer as guests,
         coalesce(sum(case class
                        when 'tiny' then 500
                        when 'small' then 1000
                        when 'large' then 2000
                        else 4000 end), 0)::integer as vcpu_milli
    from projects
   where host_id is not null
     and state in ('creating','building','starting','running','stopping','restoring')
   group by host_id;
