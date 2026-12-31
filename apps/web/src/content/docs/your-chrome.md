---
title: Lend the agents your Chrome
search_title: Let a remote coding agent use your own Chrome
description: Agents use your laptop's Chrome, only while the bridge is open. Name sites to keep them there.
section: Using repose
order: 14.5
---

Some jobs need your own browser: the admin tool behind your company's SSO, or an account with a hardware key. While the bridge is open, the agents' browser tools drive your laptop's Chrome. Close it, and they're back on the machine's own browser.

## Once: turn Chrome's switch on

In Chrome 144 or newer, open this page and turn remote debugging on:

```
chrome://inspect/#remote-debugging
```

Chrome then asks you to allow each new connection.

## Open the bridge

While you're attached:

```
$ repose run --bridge -p "test staging in my Chrome"
```

Or in a terminal of its own, which also lists each page the agents open:

```
$ repose browser bridge
```

The page list shows site and path only, and is stored nowhere.

## Keep the agents to some sites

`--allow` names the sites the agents may use. Every other site fails. On `run` and `attach` the same flag is `--bridge-allow`.

```
$ repose browser bridge --allow github.com,'*.vercel.app'
```

- The agents see only your tabs on those sites, and the tabs they open.
- When a login goes through another site, such as Google sign-in or your SSO, allow it too, or log in before you open the bridge.

## What the agents can and can't do in your Chrome

The agents act on pages as you, logged in wherever you are. They can run JavaScript in a page, so bridge only to sites you'd let an agent act on. While the bridge is open, any program on the machine can drive your Chrome.

They can never:

- read your cookies or sign-in headers, or the bodies of requests and responses.
- open Chrome's own pages (settings, passwords, extensions) or `file://` pages.
- upload a file from your laptop, or grant a site the camera, microphone or location.

## Stop it

`Ctrl-C` in the bridge's terminal, or detach if you used `--bridge`. Closing the laptop ends it within two minutes.

For browser work that carries on after you close the laptop, log in on [the machine's own browser](/docs/machine#browser) instead.

## When it doesn't connect

**The agent says the browser tool can't connect.** Chrome is waiting for you to allow the connection, in a window that may be behind your terminal.

**Another browser, or an older Chrome.** Start it on a profile of its own, then bridge it:

```
chromium --remote-debugging-port=9222 \
  --user-data-dir=$HOME/agent-chrome
repose browser bridge --cdp http://127.0.0.1:9222
```
