---
title: Desktop app
search_title: repose desktop app for macOS and Linux
description: Run Workspace as a native app on macOS and Linux with localhost port forwarding, Chrome bridge and system notifications.
section: Start here
order: 2.5
---

## Install

::: tabs
=== macOS
Download the disk image for Apple Silicon or Intel from [repose.run/download](/download), open it and drag **Repose** to **Applications**. Requires macOS 13 or later.
=== Linux
```
curl -fsSL https://repose.run/install-desktop.sh | bash
```

The installer checks the release signature and archive SHA-256, then installs under `~/.local/opt/repose-desktop` with a launcher at `~/.local/bin/repose-desktop` and no root access.

`.deb`, `.rpm` and `.tar.gz` packages are on [repose.run/download](/download) and [GitHub Releases](https://github.com/Heracraft/repose-desktop/releases).
:::

In hosted Web Workspace on macOS and x86-64 Linux, a dismissible card in the top-right corner links to `/download` for your platform and active machine. Phones, tablets, Windows, ChromeOS and ARM Linux skip this card. You can also open `/download` from the rail footer or the command palette.

## Sign in

If you have run `repose login`, you are signed in when you open Repose. Otherwise, click **Sign in with browser** to sign in through your browser and save your login in your system keychain. You sign in to the CLI at the same time.

## What Desktop adds

- **Localhost ports:** reach dev servers on a running machine at `http://localhost:PORT` on your laptop, or lend local ports such as `adb` (`5037`) and `ollama` (`11434`) back into a machine from the Machine inspector.
- **Chrome bridge:** toggle **Bridge my Chrome** in one click to let agents use your laptop's Chrome logins and extensions behind a host allowlist.
- **Pop-out browser:** open a machine's shared Chromium in its own floating window.
- **Tray and alerts:** check active machines and pending asks in the menu bar or system tray, and get native notifications when an agent asks a question or pings you.
- **Local editors:** open VS Code, Cursor or Zed on a machine's checkout from the app.
- **Local thread archive:** search and read stopped, frozen and pruned Done threads from a local archive on your laptop (up to 250 MB, 90 days for Done threads, cleared on sign-out) without starting the machine.

## Updates

Portable Linux and macOS disk-image installs verify updates against the pinned release key and install them in place. Switch between **Stable** and **Nightly** in the app's Updates dialog.

If you installed with a package manager (`.deb`, `.rpm` or `pacman`), the app tells you when a new version is out and shows the upgrade command.

## Uninstall

::: tabs
=== macOS
Quit Repose and move **Repose** from **Applications** to Trash.
=== Linux
Remove the portable install and desktop entry:

```
rm -rf ~/.local/opt/repose-desktop ~/.local/bin/repose-desktop
rm -f ~/.local/share/applications/repose-desktop.desktop
```

If you installed with a package manager, remove `repose-desktop` with `apt`, `dnf` or `pacman`.
:::
