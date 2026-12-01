---
title: Limits and acceptable use
description: What your plan allows at once, how many projects an account can have, what the network allows, and what gets a machine stopped.
section: Account
order: 31
---

## Your plan

Solo runs 8 GB of machines at once, Plus 16 GB, Pro 32 GB. Each machine counts its memory against your plan's total while it runs or is on its way up. A `tiny` takes 2 GB, so Solo runs four of them; an `xl` takes 16 GB on its own, so it needs Plus or Pro. The [Own hardware plan](/docs/billing#own-hardware) ($10 a month, 14 days free with up to three hosts) buys any number of hosts you own instead of memory on repose's servers, so your hardware's memory and disk are the limits: machines there have no size and share the host ([a Linux box](/docs/own-hardware#what-a-linux-box-needs), [a Mac](/docs/own-hardware#what-fits-on-a-mac)). Ten of your hosts at a time can be waiting to join on a plan with a price, one with no plan; one that joins, or whose 24-hour token runs out, stops counting.

Starting a machine, or growing one, that would pass the total is refused with exit code 7. On a terminal `repose run`, `start` and `attach` [ask to stop one](/docs/billing#what-a-plan-means) instead.

## Projects

An account can have 100 projects, running or stopped, on every plan. Past that, creating or restoring a project is refused with exit code 7: ``You have 100 of the 100 projects an account can have, running or stopped. Destroy one first with `repose rm PROJECT`.``

Destroyed projects don't count, for the 100 or for disk, and neither does one still being destroyed. A project whose destroy failed counts until `repose rm` succeeds. A [second machine for the same repository](/docs/lifecycle#a-second-machine-for-the-same-repository) is a project, and so is a [temporary machine](/docs/lifecycle#temporary-machines) until it's destroyed.

A project's own [disk](/docs/machine) is how far that project can grow.

While your projects hold more than [the plan's disk](/docs/billing#what-a-plan-means), creating or restoring a project, and growing a disk, are refused with exit code 7: `Your projects hold 104 GB and your Solo plan has 100 GB of disk. Destroy a project, or delete files in one (they stop counting within a day, or when it stops), or upgrade at https://repose.run/billing.` Your machines keep running, and a stopped one still starts, since starting it is how you delete the files that put you over. `repose ls`, `repose status` and the Billing page say you're over before anything refuses you.

## When repose is full

A seat is 8 GB of memory for running machines, so a plan takes one for each 8 GB it runs. Choosing a plan whose seats aren't free puts you on the waitlist instead: `repose is full right now. You're number 3 on the waitlist; we'll email you@example.com when there's a seat.` The Billing page shows your place and how many are waiting. The [Own hardware plan](/docs/billing#own-hardware) holds no seat, so you can choose it while repose is full.

We let people in, in the order they joined, one seat each, as plans end and as we add servers. You get one [email](/docs/notifications#emails-about-your-account) when it's your turn, and the seat is held for 72 hours. If you don't choose a plan in that time, the seat goes back and you're off the waitlist, with an email saying so. We don't offer you another seat until you ask: choose a plan on the Billing page, or join the waitlist again there, at the back.

Upgrading to a plan with more seats needs a free seat too, and is refused while there is none: each seat that frees goes to the oldest account on the waitlist.

## Cores

- A size's cores are always yours. The cores in a size's **Up to** column ([sizes](/docs/machine)) are the server's idle ones, lent while it has them; when the server is busy, machines share it in proportion to their sizes. Nothing is charged for them, and a machine never drops below its size's cores.

## Egress

Data your machines send to the internet, and what a [webhook route](/docs/webhooks) replies, counts against the plan's allowance for the billing period ([what counts](/docs/billing#what-a-plan-means)). Past four times it, starting a machine is refused with exit code 7: `Your machines are stopped until 1 November: this period's egress passed 1000 GB, four times the Solo plan's 250 GB allowance. Upgrade at https://repose.run/billing, or wait for the period to end.` An upgrade raises that ceiling to four times the new plan's allowance, and the refused start goes through.

## Network

- Outbound traffic is limited to 200 Mbit/s per machine, and downloads into it to 1 Gbit/s. Neither limit applies to the [caches on the server](/docs/machine#network).
- Outbound connections to port 25 are blocked. Use your email provider's API, or its submission port (587 or 465) with a login.
- Outbound connections to the ports mining pools use (3333, 5555, 7777, 14433 and 14444) are blocked.
- A machine can open 200 new outbound connections a second, in bursts of up to 2,000, and hold 16,384 open at once. Past that, new connections are dropped and open ones are never cut. Connections to the caches count toward the 16,384 and have their own 200 a second.
- Ping to the internet gets no reply. Check connectivity with `curl -sI https://example.com`.

## Webhooks

- A project can have 20 [webhook routes](/docs/webhooks).
- A request body is at most 1 MB; past it the delivery gets 413 and never reaches the machine. A reply is at most 64 KB and has to be JSON, XML, plain text or form data.
- An app has 30 seconds to answer a delivery.
- 10 deliveries a second per route, 30 per project, and 8 at once per project. Past them, 429.
- Reply bytes count as egress.

## SSH connections

- Your account can hold 32 SSH connections through the gateway at once, across all your projects.
- Those connections can carry 256 channels at once between them: each shell, `scp`, port forward and connection through a forward is one. Past that, a new one is refused with `resource shortage` and a line saying to close some port forwards.
- One address can have 4 connections logging in at the same moment, 64 open, and 20 new a second in bursts of up to 40. Past that, a new connection is closed before it logs in.
- A connection ends when the certificate it logged in with expires. The CLI keeps at least 12 hours of validity on the certificate it connects with, so a `repose` command or an `ssh` you start holds its connection that long.
- `repose logout`, or Revoke certificates in the dashboard's Settings, revokes your certificates, and the connections they opened close within 30 seconds, on any device.
- An update to the SSH gateway leaves open connections running. A restart ends them all at once, and `run`, `attach` and `open` [come back on their own](/docs/run-and-attach#detach-and-come-back).

## Files you drop or paste

- A file [dropped on an attached terminal](/docs/run-and-attach#drop-a-file-or-paste-an-image), or an image pasted there, is copied up to 50 MB, and 20 files in one drop. Over either, nothing is copied. [`repose cp`](/docs/sync#single-files) has no limit.

## Disk and console

- A machine's disk holds `/home/dev`, Docker's data and the services' data, and that is what counts toward [your plan's disk](/docs/billing#what-a-plan-means). The system comes from the base image, which the machines on a server share, and counts toward nobody's.
- Disk reads and writes together are limited by size: `tiny` 1,000 operations a second and 40 MB/s, `small` 2,000 and 80 MB/s, `large` 3,000 and 120 MB/s, `xl` 4,000 and 150 MB/s. A machine takes a new limit when it next starts.
- A disk can grow only as far as the server it runs on has room, even when your plan's disk has plenty. A [resize](/docs/machine#memory-and-disk) past that is refused with exit code 8 and `the host's disk pool is full, so the disk cannot grow until the operator grows the pool`, and so is starting a stopped project on a server whose disk is nearly full.
- The machine's serial console log ([`repose logs --kind console`](/docs/cli#repose-logs-project)) takes 1 MB at once and then 2 KB a second. Output past that is dropped, and the log gets a line saying how much went: `[repose: N bytes of console output dropped, over the limit of 2048 bytes a second]`. Your programs' own output in a terminal or a log file isn't affected.

## What isn't allowed

A machine is for development work. Don't use one to:

- mine cryptocurrency;
- send spam or bulk mail nobody asked for;
- scan, attack or flood systems you aren't allowed to test;
- host or run anything illegal.

<!-- Hidden for now (owner, 2026-09-28); the terms still carry it:
- host a live product for other people (showing someone work in progress is fine);
-->

The [terms](/terms) have the full list.

A machine running a process named as a known miner is stopped, with a snapshot first, so nothing on the disk is lost. The match is the process name and nothing else; repose doesn't read your files or your terminal ([what repose stores](/docs/secrets#what-repose-stores)). `repose status` and the dashboard say why: `stopped: a cryptocurrency miner (xmrig) was running; mining is not allowed on repose, see the terms at https://repose.run/terms`. The third stop within 24 hours puts the project on hold: it can't be started or restored into a new project until we've reviewed it; reply to the notification or write to the contact address on the site. No other abuse is acted on automatically; a person decides on it.
