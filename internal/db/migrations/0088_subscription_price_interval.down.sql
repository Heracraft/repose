alter table subscriptions
  drop column if exists scheduled_interval,
  drop column if exists billing_interval,
  drop column if exists price_cents;
