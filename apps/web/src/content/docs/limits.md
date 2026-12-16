---
title: Limits and acceptable use
description: What your plan runs at once, the network, webhook and SSH limits, and what gets a machine stopped.
section: Account
order: 31
---

## Your plan

| Plan | Running at once | Disk   | Egress a month |
| ---- | --------------- | ------ | -------------- |
| Solo | 8 GB            | 100 GB | 1 TB           |
| Plus | 16 GB           | 250 GB | 2 TB           |
| Pro  | 32 GB           | 500 GB | 4 TB           |

- A machine counts its memory while it runs or is paused: a `tiny` 2 GB, an `xl` 16 GB. A frozen machine counts none. A start or wake past the total is refused, and `repose run`, `repose start`, the dashboard, and Workspace offer to freeze a running machine and open the target (or stop one when freezing is unavailable).
- Disk counts every project, running or stopped. Past it, you can't add a project or grow a disk, and your machines keep running.
- Machines on [hardware you own](/docs/billing#your-own-hardware) are limited by that host, not by the plan.
- Unpaid [cardless Solo trials](/docs/billing#cardless-solo-trial) use 8 GB running memory, 50 GB disk, and a 25 GB hard egress cap. Free trials share up to 20% of fleet seats so paying subscribers keep capacity.

## Egress

Data your machines on repose's servers send to the internet counts against the month's allowance. At four times the allowance those machines stop, and they can't start again until the month resets or you upgrade. Unpaid cardless trials stop at 25 GB with no overage charge.

## Projects

An account can have 100 projects, running or stopped. Destroyed projects don't count. A temporary machine counts until it is destroyed.

## When repose is full

When repose's servers are full, choosing Solo, Plus or Pro puts you on the waitlist. You get an email when it's your turn; choose a plan within 72 hours or you leave the list. Your own hardware never waits.

## Cores

A size's cores are always yours; the extra **Up to** cores are lent free while the server has them idle.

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

`repose logout --all-devices`, or **Settings** → **Revoke certificates**, closes every connection within 30 seconds, on any device.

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

A machine running a known miner is stopped, with a snapshot first. The third stop in 24 hours puts the project on hold until we review it.

On unpaid cardless trials, a machine that holds above 90% CPU for 30 minutes with no SSH or Workspace session is frozen, and the third incident in 24 hours stops and holds it. Anything else is decided by a person.
