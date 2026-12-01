---
title: Pricing
description: Hosted plans and Own hardware, what each one buys, the free week, and what happens when you change, cancel or miss a payment.
section: Account
order: 30
---

Your plan buys memory for running machines, disk for what your projects hold, and egress for the month. The first week is free. If the machine is yours, [Own hardware](#own-hardware) is $10 a month instead, with 14 days free and no card. Every plan lets you add [hosts of your own](#hosts-of-your-own-on-a-hosted-plan).

<!-- plans: the page draws lib/plans.ts here; this table is for /docs/billing.md -->

| Plan | A month                     | Running at once                        | Disk   | Egress a month |
| ---- | --------------------------- | -------------------------------------- | ------ | -------------- |
| Solo | $39 for 12 months, then $49 | 8 GB: one `large`, two `small`, or four `tiny` | 100 GB | 250 GB         |
| Plus | $89                         | 16 GB: one `xl`, two `large`, any mix  | 250 GB | 500 GB         |
| Pro  | $169                        | 32 GB: two `xl`, four `large`, any mix | 500 GB | 1 TB           |

<!-- /plans -->

The $39 is the founding price: the first 30 subscribers to Solo pay it for Solo's first 12 months, then $49, on their first subscription only. The 12 months start after the free week, and the pricing page shows the founding price while places are left. If you had a subscription before, or you upgrade to Plus or Pro, you pay the list price. A price change reaches you by email at least 30 days ahead. A subscription keeps the list price it started on for 12 months ([terms](/terms)).

Prices are in USD and exclude tax, which Polar adds at checkout for your country. A machine's size is its [memory and cores](/docs/machine).

Your plan's memory is how much runs at once, around the clock: the month costs the same however many hours your machines run. An account can have [100 projects](/docs/limits#projects) on every plan, and a stopped one counts toward your disk. [`repose ls`](/docs/cli#repose-ls) ends with your plan and how much of it is in use, as the dashboard's **Billing** page and the foot of its side menu do. On a narrower screen the dashboard shows a line under its menu only when the plan needs you: a failed payment, a suspended account, no plan, the waitlist or a held seat. An account marked billing-exempt has no plan and nothing is refused it: **Billing** lists what it holds with no limit beside it, and `repose login --status` says `billing-exempt`.

## Own hardware

If you have machines of your own, Linux x86 boxes or Mac minis, the Own hardware plan is **$10 a month** for any number of hosts you own, with **14 days free and no card** first. Your projects run on them, and everything else is included: the dashboard, the CLI, SSH through the gateway, the browser view, triggers, notifications and snapshots.

The plan buys none of repose's compute, disk or egress, so you can't place machines on repose's servers on it and it doesn't limit your hardware. What may run at once is whatever your machines' memory holds, a project's disk is whatever its host's disk holds, and egress isn't counted, because your machines send their traffic over your own connection. A machine on your own host counts nothing under **Running** on the Billing page or in the memory running on the plan line under `repose ls`. There is no seat to wait for: you can choose it while repose is full.

The card at checkout, tax and what happens after a failed payment are the same as on any plan. Solo's founding price does not apply. Your snapshots stay on your own host's disk, and repose keeps no copy, so a dead disk loses them.

You can't change between Own hardware and a hosted plan: they sell different things. Cancel the one you have, and choose the other when it ends.

### The 14 days free

The trial starts when your first host, added with [`repose host add`](/docs/own-hardware) or the dashboard's **Add a host** on an account with no plan, has joined and runs a machine, or within the hour after it joins. For 14 days everything works on your hosts as on the plan, with up to three hosts; a fourth exits 7 with `Your trial includes 3 hosts of your own, and you have box, mac-mini and spare.` and the plan's price. Machines on repose's servers need Solo, Plus or Pro. **Billing** and `repose login --status` say when the trial ends, as a date in UTC. Each account gets it once, including an account that had hosts before the trial existed or whose plan has ended.

You get an email three days and one day before the end. Choosing Own hardware during the trial keeps the days left: the card goes in now and the first charge falls on the day the trial would have ended.

When it ends without a plan, nothing is deleted: your running machines are snapshotted and stopped, and you get an email. Until you choose a plan, starting or creating a machine exits 7 with `Your Own hardware trial ended on 14 December.` and the plan's price. Choose Own hardware on **Billing**, then `repose start` each machine: your hosts, projects and snapshots are where they were.

A host of an account with no plan that has not answered for 30 days and holds no machine is marked removed, which gives its network address back to repose. It leaves `repose host ls`, its snapshots stay on its disk, and running `repose host add NAME` on that box with the same name takes it back.

### Hosts of your own on a hosted plan

Solo, Plus and Pro include any number of hosts of your own at no extra price. Add one as on Own hardware ([Your own hardware](/docs/own-hardware)). A machine on your host counts nothing against your plan: not its memory, not its disk, not its egress. Your plan's memory, disk and egress are for the machines on repose's servers. Once you have a host, new machines go to it; `repose run --host repose`, or **Runs on** in the dashboard's new machine form, puts one on repose's servers instead.

## What a plan means

- **Memory.** Starting a machine that would put your running machines past the plan is refused: `Your Solo plan runs 8 GB at once and todo-app is using it. Stop it, or upgrade at https://repose.run/billing.` From a terminal, `repose run`, `start` and `attach` ask instead: `Stop todo-app to start api? [y/N]`. A yes stops it, fetching its commits first, and starts yours; a no, or no terminal, exits 7 with that refusal.
- **Disk.** Counts the data your projects hold, running or stopped. A new `large` has a 40 GB disk and counts the gigabyte or so it holds at first; a disk's size is only how far that project can grow, and one project's disk can be at most the plan's whole disk. Past the plan's disk, [anything that would add data is refused](/docs/limits#projects). You get one email about it. A file you delete stops counting within a day, or when its machine stops. Snapshots are free.
- **Egress.** Data your machines send to the internet, over the month. Incoming data and your own SSH traffic, port forwards included, don't count. Past the allowance, $0.05 per GB is added to your next invoice. At four times the allowance (1 TB on Solo, 2 TB on Plus, 4 TB on Pro) your machines stop until the period ends, and you get an email. The total is rolled up a few minutes past each hour, so it can trail by up to an hour.

## The free week

Seven days free on Solo, Plus and Pro, once per email and card: if either has had a free week before, the checkout has none and charges at once. Your card goes in at checkout and is first charged on day eight, unless you cancel before then. Nothing stops on day eight. Cancelling during the week ends the plan at the week's end.

## Changing and cancelling

Upgrading to a bigger plan takes effect at once, and Polar charges the prorated difference that day. It needs the extra [seats](/docs/limits#when-repose-is-full) free and never goes on the waitlist: without them it's refused with `no seat is free for the upgrade right now; try again later`, and you keep the plan you have. Downgrading takes effect at your next renewal. It's refused while your running machines or the disk your projects hold wouldn't fit the smaller plan: stop machines, or destroy projects or delete files in them, first. Cancelling ends the plan at the end of the month you have paid for: machines run until then, stop then, and their snapshots stay 30 days. You can undo a cancellation until it takes effect. On your own hosts nothing is deleted when a plan ends: their machines stop, and choosing a plan again starts them where they were.

## If a payment fails

Polar retries the card 2, 7, 14 and 21 days after the first failure. Meanwhile:

| When   | What happens                                                           |
| ------ | ---------------------------------------------------------------------- |
| day 0  | your machines keep running; starting one is refused; you get an email   |
| day 2  | a second email                                                         |
| day 3  | every running machine is snapshotted and stopped, and you get an email  |
| day 33 | the snapshots are deleted                                              |

The day-3 email's subject is `Your machines were stopped: a payment failed`.

A payment unblocks starts. It doesn't start your machines again; `repose start` does. Your card, billing address and receipts are in Polar's customer portal, behind **Card and receipts** on the **Billing** page.

## If the plan never arrives

Checkout happens on Polar's page, and the plan reaches your account a moment later. If **Billing** still shows no plan a minute after you paid, your payment went through and nothing is charged twice. Email [support@herakraft.co](mailto:support@herakraft.co) and we'll finish it by hand. The banner on the page links the same address.

## Refunds

Under the [refund policy](/refunds), the first charge after the free week is refunded on request within 14 days of it. Renewals aren't refunded for a part month; cancelling stops the next renewal.

## Deleting your account

The dashboard's **Settings** page has **Delete account** at the bottom. Any egress overage for the month is charged on a final invoice, the plan isn't renewed, every machine stops, and everything, snapshots included, is deleted 30 days later.
