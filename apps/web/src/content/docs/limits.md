---
title: Limits and acceptable use
description: What your plan runs at once, the network, webhook and SSH limits, and what gets a machine stopped.
section: Account
order: 31
---

## Your plan

| Plan | Running at once | Disk   | Egress a month |
| ---- | --------------- | ------ | -------------- |
| Solo | 8 GB            | 100 GB | 250 GB         |
| Plus | 16 GB           | 250 GB | 500 GB         |
| Pro  | 32 GB           | 500 GB | 1000 GB        |

- A machine counts its memory while it runs: a `tiny` 2 GB, an `xl` 16 GB. A start past the total is refused, and `repose run` offers to stop a machine.
- Disk counts every project, running or stopped. Over it, new projects and bigger disks are refused; your machines keep running.
- Machines on [hardware you own](/docs/billing#your-own-hardware) are limited by that host, not by the plan.

## Egress

Data your machines send to the internet counts against the month's allowance. Past four times the allowance, machines don't start until the period ends or you upgrade.

## Projects

An account can have 100 projects, running or stopped. Destroyed projects don't count. A temporary machine counts until it is destroyed.

## When repose is full

When repose's servers are full, choosing Solo, Plus or Pro puts you on the waitlist. You get an email when it's your turn; choose a plan within 72 hours or you leave the list. Your own hardware never waits.

## Cores

A size's cores are always yours. The extra **Up to** cores are lent while the server has them idle:

- A build or test run uses them without asking. When the server is busy, each machine still gets its own cores.
- They are not guaranteed, and they are not billed.
- Past your plan's share of lent cores in a billing period, machines keep to their own cores until the next period.

While a machine uses more than its own cores, its page shows how many under its name.

## Network

| Limit                     | Per machine                      |
| ------------------------- | -------------------------------- |
| Upload                    | 200 Mbit/s                       |
| Download                  | 1 Gbit/s                         |
| New outbound connections  | 200 a second                     |
| Open connections          | 16,384                           |

- Port 25 is blocked. Send mail through your provider's API, or port 587 or 465 with a login.
- Ping to the internet gets no reply. Check with `curl -sI https://example.com`.

## Webhooks

| Limit                       | Value                               |
| --------------------------- | ----------------------------------- |
| [Routes](/docs/webhooks)    | 20 per project                      |
| Request body                | 1 MB                                |
| Reply                       | 64 KB                               |
| Time to answer              | 30 seconds                          |
| Deliveries                  | 10 a second per route, 30 per project |

## SSH connections

| Limit                                         | Value |
| --------------------------------------------- | ----- |
| Connections at once, per account              | 32    |
| Shells, copies and port forwards at once      | 256   |

`repose logout`, or **Settings** → **Revoke certificates**, closes every connection within 30 seconds, on any device.

## Files you drop or paste

A file dropped or an image pasted on an attached terminal: up to 50 MB, and 20 files in one drop. [`repose cp`](/docs/sync#single-files) has no limit.

## Disk

<a id="disk-and-console"></a>Disk speed, reads and writes together:

| Size    | Operations a second | Throughput |
| ------- | ------------------- | ---------- |
| `tiny`  | 1,000               | 40 MB/s    |
| `small` | 2,000               | 80 MB/s    |
| `large` | 3,000               | 120 MB/s   |
| `xl`    | 4,000               | 150 MB/s   |

A disk can grow only as far as its server has room, even when your plan has more.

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

A machine running a known miner is stopped, with a snapshot first. The third stop in 24 hours puts the project on hold until we review it. Anything else is decided by a person.
