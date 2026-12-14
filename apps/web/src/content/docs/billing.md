---
title: Pricing
description: The plans, the free week, your own hardware, and what happens when you change, cancel or miss a payment.
section: Account
order: 30
---

A plan is a flat monthly price for memory that runs around the clock, however long your machines run. It also buys disk and egress. The first week is free, and you can cancel any time. Every plan also runs machines on [hosts of your own](/docs/own-hardware) at no extra price.

<!-- plans: the page draws lib/plans.ts here; this table is for /docs/billing.md -->

| Plan | A month                     | Running at once                        | Disk   | Egress a month |
| ---- | --------------------------- | -------------------------------------- | ------ | -------------- |
| Solo | $39 for 12 months, then $49 | 8 GB: one `large`, two `small`, or four `tiny` | 100 GB | 250 GB         |
| Plus | $89                         | 16 GB: one `xl`, two `large`, any mix  | 250 GB | 500 GB         |
| Pro  | $169                        | 32 GB: two `xl`, four `large`, any mix | 500 GB | 1 TB           |

<!-- /plans -->

$39 is Solo's founding price, for its first 30 subscribers' first 12 months. Prices are in USD, before tax ([terms](/terms)).

To choose a plan: **Billing** → **Choose Solo**, **Choose Plus** or **Choose Pro**.

If the page says **Payments are down**, Polar, the payment provider, failed to open the checkout. You paid nothing, and we get an alert. Try again in a few minutes.

## What a plan means

- **Memory** is how much runs at once. A start past it is refused, and at a terminal repose offers to stop another machine. [Frozen machines](/docs/lifecycle#paused-and-frozen-machines) use none of it, and **Billing** lists them under the figure. Waking one needs room, as a start does.
- **Disk** counts what your projects hold, running or stopped. Past it, you can't add a project or grow a disk, and your machines keep running. Snapshots are free.
- **Egress** is data your machines on repose's servers send to the internet. Past the allowance, $0.05 per GB goes on your next invoice. At four times the allowance those machines stop, and they can't start again until the period ends or you upgrade.

## The free week

Seven days free on Solo, Plus and Pro, once per email and card. The card is first charged on day eight. Cancel during the week and you pay nothing.

## Trial passes

An invite link (`/try/<code>`) gives you a hosted trial pass on Solo, Plus or Pro with no card.

- You get the plan's memory, disk and burst limits.
- Your machines on repose's servers stop at the plan's egress allowance, and you pay no overage.
- When your pass ends, repose stops your machines on its servers with a snapshot, keeps the snapshots for 30 days and charges you nothing. Machines on your own hosts keep running while your 14-day Own hardware trial is available or running.
- If you choose the same plan or a smaller one before your pass ends, billing starts on the pass's end date (at most 30 days later). If you choose a larger plan, or subscribe after your pass ends, billing starts that day.

## Your own hardware

If the machines are yours, Linux x86 boxes or Mac minis, the Your own hardware plan is **$10 a month** for any number of hosts you own, with **14 days free and no card** first. [Your own hardware](/docs/own-hardware) has the rest.

- You can't switch between Your own hardware and a hosted plan. Cancel one, and choose the other when it ends.

### The 14 days free

- They start when your first [host](/docs/own-hardware#adding-it) joins, with up to three hosts.
- You get an email before it ends. Choosing Your own hardware early keeps the days left.
- If it ends without a plan, your machines are snapshotted and stopped. Nothing is deleted.

## Changing and cancelling

**Billing** → **Change plan**, or **Cancel plan**

- An upgrade takes effect at once, prorated. It needs free [seats](/docs/limits#when-repose-is-full).
- A downgrade takes effect at your next renewal. Your running machines and your disk must fit the smaller plan.
- Cancelling ends the plan at the end of the month you paid for. Machines stop then, and their snapshots stay 30 days. **Resume plan** undoes it until then.

## If a payment fails

Polar retries the card for three weeks. Meanwhile:

| When   | What happens                                                          |
| ------ | --------------------------------------------------------------------- |
| day 0  | your machines keep running; starting one is refused; you get an email |
| day 2  | a second email                                                        |
| day 3  | every running machine is snapshotted and stopped; you get an email    |
| day 33 | the snapshots are deleted                                             |

Update your card under **Billing** → **Card and receipts**, then start your machines again.

If **Billing** shows no plan a minute after you paid, email [support@repose.run](mailto:support@repose.run).

## Refunds

The first charge after the free week is refunded on request within 14 days. Renewals aren't refunded for a part month ([refund policy](/refunds)).

## Deleting your account

**Settings** → **Delete account…**

Every machine stops, and everything, snapshots included, is deleted 30 days later.
