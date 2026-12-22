# Repose Desktop E2E, Dogfood, and Soak Harness

This suite runs the real compiled `repose-desktopd` Go binary, Electron main/preload bundles, and `repose-app://desktop` renderer under Xvfb on Linux (or a native display).

See [.agents/skills/desktop-ux-dogfood/SKILL.md](../../../../.agents/skills/desktop-ux-dogfood/SKILL.md) for the cross-agent Desktop E2E and black-box UX dogfood workflow.

## Prerequisites

Build all desktop artifacts once before running any harness command:

```bash
npm --prefix apps/desktop run build:all
```

Playwright loads from `apps/web/node_modules/@playwright/test`. On headless Linux, the scripts launch `xvfb-run` or `Xvfb` when `DISPLAY` is unset.

## Hermetic E2E Suite

Run the full real-Electron customer journey against the strict `fakeCloudServer.mjs` stub:

```bash
just desktop-e2e
# equivalent direct invocation:
npm --prefix apps/desktop run test:e2e
```

It starts with `npm run test:ota-electron` (under a second, no display): the updater's install path inside the Electron runtime, where `fs` reads a `.asar` path as an archive. The unit run (`npm test`) holds the same test; plain Node cannot see what it catches. `REPOSE_DESKTOP_ELECTRON_BIN=<packaged repose-desktop-bin>` runs it in a packaged build's runtime.

What the Electron journey verifies:
- Strict `Origin` validation (`403 Forbidden`) and ticket cookie checks on `/v1/workspace/stream/events` and `/v1/workspace/stream/pty`.
- Upstream `Access-Control-Allow-Origin: *` and `Set-Cookie` stripping by `repose-desktopd` on workspace proxy responses.
- Live SSE `thread.delta` and `thread.updated` delivery over cloud fallback.
- Multipart `FormData` PNG attachment upload, chat bubble render, markdown `/fs/raw` render, and live `ETag` overwrite refresh via `git.updated`.
- Narrow window (`500x800`) composer submission with `Enter`.
- `MachineInspector` ports list only the forwards Preview cannot show (`:5432` with its laptop address, noise ports filtered), `Auto-forward` toggle, and optimistic `Chrome bridge` toggle with zero request storms.
- Machine pause/freeze/wake lifecycle with custom sidebar group key preservation.
- Renderer `page.reload()` IPC v2 rebind and cold `GET /attachments/:id` hydration.

Artifacts land in `apps/desktop/out/e2e/` (gitignored):
- `desktop-e2e-main-1440.png`
- `desktop-e2e-inspector-1440.png`
- `desktop-e2e-narrow-500.png`
- `e2e-report.json`

## Interactive Dogfood Launcher

Launch real Electron with an isolated profile and a loopback CDP port for interactive QA agents:

```bash
# Hermetic stub mode (ephemeral profile)
npm --prefix apps/desktop run dogfood -- --mode stub --cdp-port 9233

# Live cloud mode with persistent isolated Smurf profile
npm --prefix apps/desktop run dogfood -- --mode cloud --cdp-port 9233

# Local repository mode
npm --prefix apps/desktop run dogfood -- --mode local --local-dir /path/to/repo --cdp-port 9233
```

`dogfood.mjs` prints one ready JSON object on stdout containing `cdpUrl`, `wsEndpoint`, `profileDir`, `homeDir`, `xdgConfigHome`, `xdgStateHome`, `desktopLog`, `mode`, and `pid`.

In `--mode cloud`, the profile defaults to `~/.local/state/repose-dogfood-profile`. `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`, and Electron `userData` all live inside that directory so a test account never touches `~/.config/repose`, `~/.ssh/repose`, or `~/.config/repose-desktop`. Sign in once inside the launched app (or set `REPOSE_DOGFOOD_TOKEN`) and reuse the profile across runs.

### Attaching Playwright Over CDP

```js
import { chromium } from '@playwright/test';

const browser = await chromium.connectOverCDP('http://127.0.0.1:9233');
const context = browser.contexts()[0];
const page = context.pages()[0];
```

Stop `dogfood.mjs` with `SIGINT` or `SIGTERM` to shut down Electron, `repose-desktopd`, and `Xvfb`.

## Continuous Soak Runner

Run looped workflows with invariant checks and RSS/FD leak detection:

```bash
# Fast smoke soak against stub cloud
npm --prefix apps/desktop run soak -- --mode stub --duration 20s

# Multi-hour soak against stub or isolated cloud profile
npm --prefix apps/desktop run soak -- --mode stub --duration 4h --report out/e2e/soak-4h
npm --prefix apps/desktop run soak -- --mode cloud --duration 12h --profile ~/.local/state/repose-dogfood-profile
```

Each run writes `.json` and `.md` telemetry reports plus failure screenshots on any invariant breach or RSS/FD growth threshold violation.

## Invariants Enforced (`invariants.mjs`)

- Zero `console.error`, uncaught `pageerror`, or CORS `TypeError` events.
- Zero unexpected `requestfailed` events or HTTP `5xx` responses.
- Zero visible `<img>` elements returning `text/html` or settling with `naturalWidth === 0`.
- Zero HTTP or IPC request storms (`> 20` calls to any endpoint in a 2-second sliding window).

## Perceptual UX Feel Probe (`uxSession.mjs`, `feelTelemetry.mjs`)

Run the exploratory UX ergonomics and feel probe against the real Electron app over CDP:

```bash
# Default runner (auto-selects --mode cloud when ~/.local/state/repose-dogfood-profile
# has credentials, else falls back to --mode stub; accepts --strict or --mode overrides)
just desktop-ux-dogfood

# Hermetic stub mode (writes reports and 1x screenshots to apps/desktop/out/ux-dogfood/)
npm --prefix apps/desktop run ux:probe

# Live cloud mode with an isolated profile
node apps/desktop/tests/e2e/uxSession.mjs --mode cloud --cdp-port 9241 --profile ~/.local/state/repose-dogfood-profile

# Fail with exit code 1 on P0 UX findings or baseline invariant errors
just desktop-ux-dogfood --mode stub --strict
```

`uxSession.mjs` launches Electron through `dogfood.mjs`, connects Playwright over CDP, attaches both `invariants.mjs` and `feelTelemetry.mjs`, and runs probes across four viewports and both color schemes (`1440x900` dark, `1440x900` light, `960x700` multi-pane squeeze, and `500x800` narrow tiled desktop).

What `feelTelemetry.mjs` measures:
- **Layout shifts and scroll jumps:** records CLS spikes (`>= 0.02`) and `UNEXPECTED_SCROLL_JUMP` events when a chat scroll container moves by `>= 24px` while the user sits `> 120px` above the bottom with no recent input.
- **Transient broken images:** catches `TRANSIENT_BROKEN_FLASH` when an `<img>` fires `error` or enters a broken state, even if it recovers later.
- **Interaction filmstrips (`traceAction`):** captures 1x frames (`t0-before`, `t100ms`, `t400ms`, `t1200ms`), measures `firstVisualChangeMs` on `requestAnimationFrame`, and flags `DEAD_CONTROL` (`> 120ms`) or `SILENT_EATEN_INPUT` (`> 300ms` with no DOM, focus, scroll, network, or alert response).
- **Live ergonomics and contrast (`scanUxFriction`):** checks `HORIZONTAL_OVERFLOW`, `CRUSHED_MAIN_CANVAS` (`< 340px`), `INTERACTIVE_OVERLAP`, `DUPLICATE_INFO`, `SEVERE_TRUNCATION`, `UNLABELED_CONTROL`, `LOW_CONTRAST` (`< 4.5:1`), and `BLANK_VIEW`.

Artifacts land in `apps/desktop/out/ux-dogfood/` (gitignored):
- `ux-telemetry.json` and `ux-summary.md`
- `ux-01-dark-1440.png`, `ux-02-light-1440.png`, `ux-03-multipane-960.png`, `ux-04-narrow-500.png`
- `filmstrips/<action>/t0-before.png`, `t100ms.png`, `t400ms.png`, `t1200ms.png`
