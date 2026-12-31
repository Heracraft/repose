---
title: Webhooks
search_title: Receive Stripe and GitHub webhooks on a dev machine
description: A public URL that delivers a provider's events to a port inside your machine, body and signature headers unchanged.
section: Using repose
order: 12.5
---

A webhook route is a public URL that delivers a provider's events (Stripe, GitHub, Twilio and the rest) to a port and path inside your machine. The body and headers pass through unchanged, so your app's own signature check works. To have an event start an agent instead, use a [trigger](/docs/triggers).

## Add a route

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger**

- Pick **A webhook**, then **Forward to your app**, and enter the port and path.
=== CLI
```
$ repose webhooks add stripe 3000/api/webhooks/stripe
```
:::

Paste the URL into the provider's dashboard. The URL works within a second of the add. The URL is a credential: anyone who has it can deliver to your machine, so keep it out of public places.

A provider that signs the URL, such as Twilio, reads it from the `Repose-Webhook-URL` header.

## See and change routes

::: tabs
=== Dashboard
**Projects** → your project → **Triggers**

- Each route has **Copy**, **Edit**, **Rotate** and **Remove**. Open it to see its last 20 deliveries.
=== CLI
```
$ repose webhooks
```
:::

The status column of `repose webhooks` is what the provider saw, such as `502 no_listener` when nothing listens on that port. `body_dropped` after a status means your app's reply had a body of a type repose does not pass back, such as HTML: the provider got the status and an empty body.

**Rotate** (`repose webhooks rotate stripe`) gives a route a new URL, and the old one stops working within a second.

Destroying a project removes its routes, and restoring it doesn't bring them back.

## While the machine is stopped

A paused or [frozen](/docs/lifecycle#paused-and-frozen-machines) machine comes back for a delivery while your plan has memory free. A forward waits up to 25 seconds for the machine, and repose steps the guest's clock before forwarding so signed timestamps pass. If your plan has no room for a frozen machine, it stays frozen and answers 503.

A stopped one answers 503, and most providers retry until you start it again. GitHub doesn't retry, and Slack, Shopify and Polar can turn off a webhook that keeps failing.

You can let a delivery start the machine. That delivery still gets a 503, and the provider's retry finds the machine running. A [trigger](/docs/triggers#while-the-machine-is-stopped) that starts the machine runs the delivery itself, retry or not.

::: tabs
=== Dashboard
**Projects** → your project → **Triggers** → **Add trigger** → **A webhook** → **Forward to your app** → **Let a delivery start the machine while it is stopped**
=== CLI
```
$ repose webhooks add github 3000/api/webhooks/github --start
```
:::

## Limits

| | |
| --- | --- |
| Request body | 1 MB |
| Reply body | 64 KB, JSON, XML, plain text or form data |
| Reply time | 30 seconds |
| Rate | 10 deliveries a second per route, 30 per project |
| Routes | 20 per project |

repose never stores a delivery's body or headers, so there is nothing to replay: the provider's retry delivers it.
