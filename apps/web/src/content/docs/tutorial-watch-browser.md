---
title: Watch the agent's browser
search_title: Watch and take over your coding agent's browser
description: See the page the agent is on, live, and take over when it needs a human.
section: Tutorials
order: 21
---

Every machine has [one browser](/docs/machine#browser) for its agents, which you can watch and drive.

## Give the agent a browser job

```
repose run -p "start the dev server, open the signup page \
with playwright, fill the form with a test address and \
screenshot the result"
```

## Open the view

::: tabs
=== CLI
```
$ repose browser
```
=== Dashboard
**Projects** → your project → **Browser**
:::

The view on your laptop also shares your clipboard. In the dashboard you send your clipboard to the machine with **Paste**; the arrow beside it opens a box where you type text and press **Send**.

## Take over

Clicks in the view go to the agent's browser. Use it for what only a person can do:

- **A login.** Sign in once. The agent's next call is logged in, and so is every agent on the machine after it.
- **A captcha, a passkey, a 2FA prompt.** Do it, then tell the agent to carry on.

Agents ask you to open the view when a page needs a human.

## Close it

Close the tab, and the laptop view ends 10 minutes later. `repose browser stop` ends it at once.

## Things worth knowing

- **One browser, one profile.** Every agent on the machine shares what you log in to. Log in to no more than the job needs.
- **Your own Chrome instead.** For your laptop's logins or extensions, [lend the agents your Chrome](/docs/your-chrome).
