# Billing: the plan

The money a user sees: the plan they choose before the first machine
starts, the week that is free, the number in `repose status`, the invoice
each month, and the steps after a failed payment. The prices and
rules are in [`../PRICING.md`](../PRICING.md); the implementation is
[`../workstreams/09-billing.md`](../workstreams/09-billing.md) §5.11
(DECISIONS I-289, I-290, I-291).

## Choosing a plan

```
$ repose run --host repose
Machines on repose's servers need a cloud plan. Choose one at https://repose.run/billing.
```

The CLI prints the api's sentence for every `payment_required` and exits
7 (`internal/cli/payment.go`). A new account has no plan
(`billing.status = none`) and is on Free (DECISIONS I-1814): one host of
its own, on which everything runs. A machine on repose's servers, by
`repose run`, `repose start`, creating or restoring, answers
`payment_required` with `detail.reason = subscription_required` until a
plan is chosen; with no host of its own the sentence is `Choose a cloud
plan at https://repose.run/billing, or add a Linux box or Mac mini of
your own for free.`, and a first `repose run` asks which (I-1750).

The dashboard's billing page shows the plans the api lists, Solo at $49 (shown as
$39 "for 12 months, then $49" to an account that never had a
subscription while founding places are left, DECISIONS I-672), Plus at
$89 and Pro at $169 a month, and how many seats are left. "Choose" sends
the browser to Polar's hosted checkout (a session the api made, so the
seat is held and the account is stamped before the card form appears;
DECISIONS I-604). It shows the plan, "7 days free", the introductory line
on a first Solo checkout, "Additional metered charges may apply" for the
egress overage, and the tax for the buyer's country on top; the card and
the billing address go to Polar, never to the platform, and Polar adds
the tax as merchant of record. After paying, Polar returns the browser
to `/billing?checkout=done` and the page waits for the subscription. An
email or card that has had a trial before gets the checkout without one. The first
week is free: the card is taken at checkout and first charged on day
eight. The account is `trial` once the webhook arrives, and `active` from
the first real charge.

With no free seat in the fleet, "Choose" answers `503 waitlisted`:
`repose is full right now. You're number 3 on the waitlist; we'll email
you@example.com when there's a seat.` The user is on the waitlist from
then on and gets one email when a seat is theirs, held for 72 hours
(DECISIONS I-290). A hold that runs out unconverted lapses the user
(`waitlist.lapsed_at`): they hold no place, are not counted as waiting,
and are never invited by the tick, so with one or two people waiting
nobody gets the seat offered back every few days for as long as they
ignore it (I-1033, replacing I-902's 24-hour cooldown). Asking again
(`POST /billing/waitlist`, or a checkout that does not fit) puts them at
the back of the list, and so does an operator's `repose-admin waitlist
admit HANDLE`, which invites them at once. `GET /billing` only reads: it
joins nobody and ends no lapse. A billing-exempt account has no plan to
choose and no place to wait for: both routes refuse it and the queue
passes its row over (I-1090).

## What the plan buys

| Plan | Running at once | Disk | Egress a month |
|---|---|---|---|
| Solo | 8 GB: one `large`, two `small`, or four `tiny` | 100 GB | 250 GB |
| Plus | 16 GB: one `xl`, two `large`, any mix | 250 GB | 500 GB |
| Pro | 32 GB: two `xl`, four `large`, any mix | 500 GB | 1000 GB |
| Own hardware | the host's memory | the host's disk | not counted |

A plan sells no project count: projects cost nothing but their disk
while stopped, and every account may have 100, running or stopped
(`limits.md`, DECISIONS I-569). The month costs the same however
much runs, and nothing is metered by the hour. The other reasons
`payment_required` carries, each with the whole sentence as `message`:

| `detail.reason` | When | What the user reads |
|---|---|---|
| `plan_limit` | the running memory plus this machine's class would pass the plan's | `Your Solo plan runs 8 GB at once and todo-app is using it. Stop it, or upgrade at https://repose.run/billing.` (an `xl` on Solo: `an xl machine needs 16 GB. Upgrade to Plus`) |
| `disk_limit` | what the projects hold plus about what this adds (a create's first 1 GB, a restore's source figure; nothing for growing a disk) would pass the plan's disk, or one disk would be larger than the plan's whole disk (I-585) | `Your projects hold 99.5 GB and your Solo plan has 100 GB of disk; this needs about 1 GB more. Destroy a project, or delete files in one (they stop counting within a day, or when it stops), or upgrade at …` |
| `egress_limit` | this period's egress passed four times the allowance | `Your machines are stopped until 1 November: this period's egress passed 1000 GB, four times the Solo plan's 250 GB allowance. Upgrade at …, or wait for the period to end.` |
| `past_due` | the last payment failed | `Your last payment failed. Update your card at … to start machines again.` |
| `suspended` | three days past due, or an operator suspension | `Your account is suspended. Pay at … to lift it, or email support.` |

`detail` also carries `plan`, `limit_gb`, `used_gb` and, for
`plan_limit`, `projects` (the slugs using the memory), so a dashboard can
draw the sentence itself.

On a terminal, without `--json`, `repose run`, `start` and `attach` turn a
`plan_limit` refusal into stop's question: `api has claude (working).
Stopping ends it. Stop api to start todo-app? [y/N]`. The CLI picks the
fewest running machines that make room (those with no agent working or
waiting first, then unused ones, then the biggest), or the gate's
`projects` when its own count disagrees. A yes runs `repose stop` on them
(the fetch first, the stop lines) and asks for the start or create
again; a no prints the refusal and exits 7. Off a terminal the refusal
exits 7 as before (DECISIONS I-637).

Egress past the allowance raises no refusal; it adds $0.05 a GB to the
renewal order as one line, the plan's metered "Egress overage" price for
the period's GB over the allowance (50 units at $0.05 for 300 GB on Solo).
The api sends one event to Polar's meter within three hours of the
period's end, and Polar's customer portal shows the metered usage. The billing page shows the period's
egress and the overage so far; `repose-admin billing show` prints the
arithmetic to the cent.

An account an operator has marked billing-exempt (`repose-admin users
exempt`) passes all of these; it still records hours and egress, so the
numbers below are still real for it (DECISIONS I-16). It is measured
against no plan: GET /billing's `usage` for it, as for any account with
no subscription, carries 0 for `memory_gb`, `disk_gb` and
`egress_included_gb` and 0 overage, the dashboard's Billing page lists
what it holds with no limit beside it and no refusal, and `repose login
--status` says `billing-exempt` where it would name the plan (I-1396).
Until I-1396 the api sent Solo's figures there, and the page said such an
account was over and that creating was refused, then created.

## Own hardware

$10 a month for any number of hosts the user owns (I-1594): a Mac mini with the repose
appliance, or an x86 box with the host system (DECISIONS I-1364,
`../PRICING.md` "Own hardware"). It buys none of repose's compute, so
none of the refusals above can come from it: there is no memory figure
to pass, no disk figure, and egress is not counted at all, because a
guest on the user's own host sends its traffic over the user's own
connection. The host's memory is what may run at once, and `repose ls`
prints no plan line for such an account, because the plan has no figure
to print. The subscription holds no seat, so a checkout for it is never
waitlisted even while the fleet is full, and `limits.hosts` on `GET /me`
is 2147483647, any number (I-1594; a billing-exempt account has the
same, so an operator can add a machine of their own without buying a
plan from themselves).

A plan cannot be changed between Own hardware and the hosted plans:
`POST /billing/plan` answers `409 conflict`, `detail.reason =
plan_kind`, `the Own hardware plan and the hosted plans sell different
things; cancel this plan, then choose the other one when it ends`.
Everything else is the same plan machinery: the seven-day trial, the
card at checkout, Polar's tax, the invoice, and the three-day stop
after a failed payment, which snapshots and stops the machines on the
user's own host like any others.

### Hosts of your own on a hosted plan

Solo, Plus and Pro include any number of hosts of the user's own at no
extra price (DECISIONS I-1704): `POST /hosts` takes them and
`limits.hosts` is 2147483647 on every plan. A machine on such a host
counts nothing against the plan: the gate skips its memory, disk and
egress refusals for it (`billing.Request.OwnHost`, and the project's
host for an existing one), `HeldFleetDisk` leaves its disk out, and the
rollup leaves out the egress and burst of every sample from a host an
account owns. The plan's figures are for the machines on repose's
servers alone. Placement is unchanged: `own` puts a machine on the
user's host when they have one, `hosted` (`repose run --host repose`,
**Runs on** in the dashboard) on the fleet.

The plan is offered only where the api has a Polar product id for it
(`POLAR_PRODUCT_OWN`): elsewhere `GET /billing` does not list it and a
checkout for it is refused as an unknown plan, while a subscription that
already exists on it keeps working. The dashboard draws the plans the
api sends, so it follows that one variable.

## Seeing the plan

```
$ repose ls
...
Solo: 8 of 8 GB running, 41.3 of 100 GB disk, 212 of 250 GB egress this month
```

The line under `repose ls` is GET /billing's `usage` (DECISIONS I-616):
the memory the gate checks a start against, the disk the projects hold,
and egress against the allowance. `repose ls` and `repose status` print
a warning line past the plan's disk, past the egress allowance (with the
$0.05 a GB and the stop at four times it) and while the subscription is
`past_due`. The running hours they showed until I-616 are gone from the
CLI: they cost nothing on a plan and read as a meter.
`running_seconds_today` and `running_seconds_month` stay on the Project
for the dashboard and scripts; they come from the same `usage_hours` rows
the overage line is computed from. Usage is rolled up once an hour, at
five past, so the figures lag by up to an hour and a bit.

A gap in the host's samples under-counts that hour: the minutes it did not
hear about are not counted and are never estimated. A host outage then
shows as a short figure, and the user is not charged for egress the host
did not see.

## The invoice

Monthly, through Polar, charged to the card given at checkout: the plan's
price, tax for the buyer's country, and at most one egress overage line.
`GET /billing/invoices` and the dashboard list Polar's orders with the PDF
once Polar has generated it; Polar's customer portal (`POST
/billing/portal`) is where a user changes the card or the address,
cancels at period end and downloads receipts. Polar sends its own receipt
emails.

## Changing and cancelling

Upgrading to a bigger plan takes effect at once, with Polar charging the
prorated difference that day, and needs the extra seats free. Plan
changes go through the dashboard only; Polar's portal has them turned
off. Downgrading takes effect at
the next renewal and is refused (`409 conflict`, `detail.reason =
over_plan`) while the running memory or the disk the projects hold would not fit the
smaller plan; stop or
destroy first. Cancelling ends the plan at the period's end (during the
trial, at the trial's end): machines run until then, stop at it, and the
snapshots stay 30 days. A cancellation can be undone until it takes
effect. Every change sends one email (`plan_changed`,
`subscription_cancelled`, `subscription_ended`).

## A failed payment

Polar retries the card 2, 7, 14 and 21 days after the first failure, then
revokes the subscription. Meanwhile:

| When | What happens |
|---|---|
| day 0 | the payment fails; the account is `past_due`; machines keep running; starting one is refused; one `payment_failed` email |
| day 2 | a second `payment_failed` email |
| day 3 | every running machine is snapshotted and stopped, a `billing_stopped` notification goes out, the account becomes `suspended` |
| day 33 | the 30-day retention that started at suspension runs out and the snapshots go |

Nothing is deleted before day 33 (DECISIONS R4-11). Paying at any point
before then returns the account to `active` and unblocks starts; it does
not start the machines again. The user starts them with `repose start`.

## "I dispute this charge"

`repose-admin billing show <handle>` prints the subscription, the period,
what ran, the egress and the overage arithmetic; `repose-admin billing
explain <project> <hour>` prints one hour's inputs and the period's line.
A refund is made in Polar's dashboard and lands on the same card
(PRICING.md "Refunds"); nothing in `usage_hours` or `overage_charges` is
edited. `ops/RUNBOOK.md` "Customer disputes a charge" has the procedure.

## Deferred

- Per-seat or team pricing (no teams in the first release, DECISIONS R5-6).
- Currencies other than USD, annual plans, promotions beyond Polar's own
  discount codes.
- Idle auto-stop (R1-5); an idle machine holds its share of the plan's
  memory and the CLI says so.
