# Repose Desktop

Repose Desktop wraps the Svelte 5 Workspace UI from `apps/web` inside an Electron shell backed by the local `repose-desktopd` Go sidecar.

## What it adds on desktop

- Shared CLI and OS keychain sign-in via `repose-desktopd` (`cloud`, `local`, and `demo` modes)
- Background guest-to-laptop port forwarding (`http://localhost:PORT`) with OS browser link opening
- Reverse laptop-to-guest port lending (`adb :5037`, `ollama :11434`, custom ports) inside the Machine inspector
- One-click **Bridge my Chrome** toggle with host allowlist editing
- Floating pop-out windows for the machine's internal browser
- System tray with Needs You count, active machines, and forwarded localhost links
- OS notifications for asks and finished turns
- Local editor launchers (`VS Code`, `Cursor`, `Zed`)
- Signed ECDSA P-256 OTA updates with Stable and Nightly channels

## Install on Linux

### Universal portable installer (zero root, in-app OTA)

Install into `~/.local/opt/repose-desktop` with atomic version symlinks, a boot-health rollback launcher at `~/.local/bin/repose-desktop`, hicolor icons, desktop entry, and `repose://` URI registration:

```bash
curl -fsSL https://github.com/Heracraft/repose-desktop/releases/download/desktop-stable/install-desktop.sh | bash
```

Installer flags:

- `--channel stable|nightly`: pick the update channel (default `stable`)
- `--version <ver>`: pin a specific release tag (for example `0.2.0` or `desktop-v0.2.0`)
- `--dir <root>`: override the install root (default `~/.local/opt/repose-desktop`)
- `--local-tarball <path>`: install offline from a local portable `.tar.gz` archive

The script verifies `manifest.json.sig` against the pinned ECDSA P-256 release public key and checks the archive SHA-256 before unpacking.

### Arch Linux and AUR (`repose-desktop-bin`)

The Arch packages bundle Electron inside `/opt/repose-desktop`, install hicolor icons and `repose-desktop.desktop` (`StartupWMClass=repose-desktop`), set mode `4755 root:root` on `chrome-sandbox`, and write `install-meta.json` (`{"managedBy":"pacman"}`) so pacman owns upgrades.

Build from this checkout with `makepkg`:

```bash
cd apps/desktop/packaging/arch
makepkg -si
```

For AUR binary packaging from GitHub Releases, use `apps/desktop/packaging/arch/PKGBUILD.aur-bin`.

### Debian, Ubuntu, and Fedora (`.deb` and `.rpm`)

Build the portable `.tar.gz`, `.deb`, and `.rpm` packages (requires `nfpm` for `.deb` and `.rpm`):

```bash
./apps/desktop/scripts/build-linux-packages.sh
```

The `.deb` package installs `/etc/apparmor.d/repose-desktop` so Ubuntu 24.04 grants unprivileged user namespaces to the bundled Chromium sandbox. Both `.deb` and `.rpm` write `install-meta.json` (`apt` or `rpm`) so the system package manager owns upgrades, and `check-linux-packages.mjs` checks every built `.deb` and `.rpm` for expected version metadata, runtime binaries, and zero `.asar` paths.

## Install on macOS

Build `Repose.app`, `Repose-<ver>-macos-<arch>.dmg`, and `Repose-<ver>-macos-<arch>.zip`:

```bash
./apps/desktop/scripts/build-macos.sh
```

When `APPLE_SIGN_IDENTITY` is set, `build-macos.sh` clones `Electron.app` with `ditto`, verifies framework symlinks and Mach-O `@rpath` resolution with `check-macos-bundle.mjs`, clears extended attributes, signs `repose-desktopd`, native libraries, nested framework helpers (`chrome_crashpad_handler`, `ShipIt`), frameworks, helper apps, and `Repose.app` inside-out with Hardened Runtime entitlements (`apps/desktop/packaging/macos/entitlements.plist`), submits the `.zip` and `.dmg` to `xcrun notarytool`, and staples the tickets via `xcrun stapler`. When unset, it signs inside-out ad-hoc and runs `codesign --verify --deep --strict`. Both `.zip` and `.dmg` staging copies are verified before the build exits.

Homebrew Cask template: `apps/desktop/packaging/homebrew/repose-desktop.rb`.

## OTA update channels

Repose Desktop reads signed manifests from the release-only `Heracraft/repose-desktop` GitHub Releases repository (`desktop-stable` and `desktop-nightly` rolling channel pointers, while `desktop-v*` tags publish immutable stable releases). CLI releases stay on `Heracraft/repose`.

- Switch channels in the app or set `REPOSE_DESKTOP_UPDATE_CHANNEL=stable|nightly`.
- Portable Linux installs apply updates via atomic symlink flip (`current` / `previous`) with automatic rollback if a new build fails two startups before reaching `workspace-ready`.
- Writable macOS `.app` installs verify the `.zip` SHA-256 against the signed manifest and update in place: Developer ID signed builds hand off to Squirrel.Mac over a loopback feed, and ad-hoc signed builds extract with `ditto`, verify `CFBundleIdentifier`, `package.json` version, and `codesign --verify --deep --strict`, then atomically swap and relaunch via a detached helper. Mounted `/Volumes/` disk images, Gatekeeper-translocated bundles, and non-writable install directories fall back to the GitHub Releases link instead of failing after download.
- Package-manager installs (`pacman`, `apt`, `rpm`, `homebrew`) report available versions and show the matching package-manager upgrade command.
- The portable Linux tarball holds no path with `.asar` in it. `build-linux.sh` leaves Electron's `default_app.asar` out and runs `check-linux-tarball.sh`, which fails the build on one. Repose Desktop 0.1.4 and 0.1.5 cannot unpack such a path, so they could not update to that build.
- A failed update writes `ota_check_error` to the diagnostics log with a `code` (`network`, `verification`, `install`, `failed`, or the manifest's own code), the `step` it stopped at (`check`, `download`, `verify`, `extract`, `swap`, `handoff`) and, as `errno`, the code name of the error when it has one (`ENOSPC`, `EACCES`). `install` means the download arrived and the machine could not put it in place. The log holds no file path and no error text.

## Linux GPU and startup diagnostics

- `REPOSE_DESKTOP_GPU=auto|wayland|x11|software`: control the Linux Ozone backend. In `auto` mode, the launcher detects Intel+NVIDIA hybrid Wayland systems and selects X11 (or software Wayland when no `DISPLAY` exists) to avoid driver crash loops.
- `--trace-startup` (or `REPOSE_DESKTOP_TRACE=1`): print millisecond-stamped startup milestones to `stderr` for launch profiling.

## Development

Build the Go sidecar, the Electron main/preload scripts, and the static renderer bundle:

```bash
cd apps/desktop
npm install
npm run build:all
```

Run in demo mode (offline, seeded machines and threads):

```bash
REPOSE_DESKTOP_MODE=demo npm start
```

Run against the live `apps/web` Vite dev server with HMR:

```bash
# Terminal 1
cd apps/web && npm run dev

# Terminal 2
cd apps/desktop && REPOSE_DESKTOP_MODE=demo REPOSE_DESKTOP_DEV_URL=http://127.0.0.1:5173 npm run dev
```

## Tests and benchmarks

```bash
cd apps/desktop
npm run typecheck
npm test
npm run bench
```
