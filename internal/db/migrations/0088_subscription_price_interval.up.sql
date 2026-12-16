-- Legacy price preservation and annual billing intervals (DECISIONS I-2358, I-2360).
-- price_cents stores the subscription's own recurring list price in cents as
-- reported by Polar, so a price change never rewrites what existing subscribers
-- are shown or emailed; null for rows written before this migration until their
-- next webhook updates them.
-- billing_interval is 'month' or 'year' (Polar's recurring_interval).
-- scheduled_interval carries the target interval of a pending_update alongside
-- scheduled_plan (including a same-plan annual-to-monthly switch).
alter table subscriptions
  add column price_cents bigint,
  add column billing_interval text not null default 'month'
    check (billing_interval in ('month', 'year')),
  add column scheduled_interval text
    check (scheduled_interval in ('month', 'year'));
