# Problems we have once we are popular

**Internal. Not for the open-source repository.** This file lives in
`docs/ops/`, which the public export leaves out
(`docs/proposals/2026-11-27-open-source-and-repo-launch.md`, §3.1
and the deny-grep in §6). Do not move it to a path that the export
copies.

Every item here is real, but it hurts only at a number of users that we
do not have yet. Nobody builds an item from this file until its trigger
is met. When a trigger is met, the item becomes a board card, and
`DECISIONS.md` records the design. Each entry gives what breaks, the
trigger that makes it worth building, and where the plan is.

Started 2026-11-29 by the release conductor, from the owner's word while
picking the batch after design 2.

## Addresses for hosts

- **What breaks:** each `POST /hosts` takes one /22 guest range from
  `10.64.0.0/12` and one hub address from `10.255.0.0/22`. That is about
  1,000 hosts across the whole deployment. A host that registers once
  and never comes back keeps both. When none are left, `POST /hosts`
  answers 500 to every account, paying ones included.
- **Trigger:** registered hosts reach 500, or Free BYOH (ENG-283) opens
  cardless `host add` to the public.
- **Plan:** ENG-215; `docs/proposals/2026-11-27-own-hardware-free.md`
  §3.1. Smaller guest ranges for owned hosts (/26) alone do not lift the
  ceiling: the hub's /22 limits it to about 1,000 peers too, so the hub
  range must grow as well. Then: reclaim unregistered join slots after
  24 h, and reclaim the addresses of Free hosts offline for 30 days. An
  alert at 70 percent use. The address plan changes the edge, so it
  ships with an edge switch on the owner's word.
- **Not on this list (built now, in the batch of 2026-11-29):** a full
  pool answers with a plain refusal (`host_address_exhausted`), not a
  500. On Free, an account keeps one waiting (unregistered) host, not 10.

## Email volume and sender reputation

- **What breaks:** an agent hook in a loop sends mail through Resend for
  each event. On many free accounts, that uses up the quota and damages
  the sending domain's reputation for everyone.
- **Trigger:** Free accounts without a card exist, or Resend volume
  passes half of its plan.
- **Plan:** ENG-282 (Needs you), own-hardware-free proposal §2.4: email
  off by default except transactional mail, and a monthly limit for each
  account on Free.

## Relay bandwidth on the edge

- **What breaks:** SSH, browser view and webhook bytes for every account
  go through the one edge VM. One free account that relays without limit
  costs egress, and can starve the others.
- **Trigger:** monthly edge egress cost is noticeable, or the first
  account passes 100 GB in a month.
- **Plan:** own-hardware-free proposal §2 item 4: per-account byte
  counters on the gateway and an operator alert for outliers. It is
  never a limit that the user sees.

## Abuse lists that anyone can read

- **What breaks:** once the source is public, the miner and watch
  patterns in `internal/guestd/sample/watch.go` and `internal/abuse` can
  be read, and abusers rename their binaries around them.
- **Trigger:** the public repository is announced (ENG-285).
- **Plan:** ENG-284 item 1: load the lists from runtime operator config
  on repose.run. Built as DECISIONS I-1826: the source keeps the
  best-known miners only, everything else is `ABUSE_LIST` on api-grpc.
