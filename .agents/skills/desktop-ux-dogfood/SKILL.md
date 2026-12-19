---
name: desktop-ux-dogfood
description: Verify Repose Desktop and Workspace UI in real Electron with deterministic E2E checks and black-box UX dogfooding. Load before shipping Desktop or Workspace UI changes, auditing real Electron ergonomics, or running CDP UX discovery.
---

# Desktop E2E and Black-Box UX Dogfooding

Verify Repose Desktop (`apps/desktop`) and Workspace (`apps/web/src/lib/workspace`) inside the real Electron app and compiled `repose-desktopd` sidecar before shipping UI changes.

## Two-Speed Workflow

Build desktop artifacts whenever Electron, `repose-desktopd`, or Workspace code changes:

```bash
npm --prefix apps/desktop run build:all
```

### 1. Deterministic PR Gate (`just desktop-e2e`)

Run the hermetic real-Electron customer journey against compiled `repose-desktopd`, real `repose-workspace` (`repose-app://desktop`), and the strict cloud envelope under `xvfb-run` when `DISPLAY` is unset:

```bash
just desktop-e2e
```

Artifacts write to `apps/desktop/out/e2e/` (`e2e-report.json` and 1x PNG captures).

### 2. Black-Box UX Discovery (`just desktop-ux-dogfood`)

Run the perceptual feel probe across four viewports and both color schemes (`1440x900` dark, `1440x900` light, `960x700` multi-pane squeeze, `500x800` narrow tiled desktop):

```bash
just desktop-ux-dogfood
```

`just desktop-ux-dogfood` selects `--mode cloud --profile "${REPOSE_DOGFOOD_PROFILE:-$HOME/.local/state/repose-dogfood-profile}"` when that profile contains `.config/repose/credentials.json` (unless `--mode` is passed), and falls back to `--mode stub` otherwise. Pass `--strict` to exit non-zero on `P0-Blocker` findings or invariant errors.

For deep exploratory discovery, launch Electron over loopback CDP with `dogfood.mjs` and delegate a fresh, zero-code-context **UX Critic and Scenario Inventor** subagent wired to `apps/desktop/tests/e2e/feelTelemetry.mjs` and a persona from `apps/desktop/tests/e2e/ux-dogfood/personas.json` (`impatient-power-user`, `fable-visual-critic`, `off-script-chaos-user`, `returning-after-hours`, `first-time-customer`, `scenario-inventor`):

```bash
npm --prefix apps/desktop run dogfood -- --mode cloud --cdp-port 9233
# or hermetic stub mode:
npm --prefix apps/desktop run dogfood -- --mode stub --cdp-port 9233
```

## Black-Box Isolation and Anti-Drift Rules

- **Zero source context for the critic:** Give the UX Critic subagent its persona from `personas.json`, the loopback `cdpUrl`, the artifact output directory, a plain behavioral summary of the PR's changed user-facing surfaces (no file paths), and the severity rubric. Forbid the critic from reading `apps/`, `internal/`, `docs/DECISIONS.md`, `git log`, or `apps/desktop/tests/e2e/matrix.json`.
- **Live Affordance Census first:** Before clicking controls, list every visible button, switch, tab, input, dropzone, keyboard shortcut hint, and panel on screen, giving focused depth to the PR's changed user-facing surfaces.
- **Invent `>= 5` off-script workflows per run:** Combine panes and inputs that scripted tests omit: sidebar + inspector + terminal open together at `960x700` and `500x800`, keyboard-only traversal (`Tab`, `Shift+Tab`, `Enter`, `Escape`), mid-flight cancellation during uploads or toggles, hostile file drops, rapid theme/resize swaps, and thread switching during active streams.
- **No generic praise:** Ban filler such as "clean modern UI", "looks solid", "intuitive layout", or "overall polished". Record passing surfaces with measured numbers (for example, `Chrome Bridge click-to-paint: 28ms at 1440x900 dark`).

## Severity Rubric and Mandatory Evidence

Every finding requires all five fields:

1. **Severity:**
   - `P0-Blocker`: broken primary flow, blank or crashed screen, lost draft or attachment, or dead control `> 1500ms`.
   - `P1-Painful`: `DEAD_CONTROL`, `SILENT_EATEN_INPUT`, `UNEXPECTED_SCROLL_JUMP`, `CLS_SPIKE`, `TRANSIENT_BROKEN_FLASH`, keyboard focus trap, un-cancellable in-flight action, or `invariants.mjs` breach.
   - `P2-Cluttered/Ugly`: `INTERACTIVE_OVERLAP`, `LOW_CONTRAST`, `CRUSHED_MAIN_CANVAS`, `HORIZONTAL_OVERFLOW`, `DUPLICATE_INFO`, `SEVERE_TRUNCATION`, `UNLABELED_CONTROL`, bordered-card wall, or jargon copy.
   - `P3-Polish`: minor spacing, alignment, or tooltip friction.
2. **Exact repro steps:** Ordered visible-UI actions plus viewport and theme.
3. **Perceptual feel metric:** Measured telemetry signal (`DEAD_CONTROL`, `SILENT_EATEN_INPUT`, `UNEXPECTED_SCROLL_JUMP`, `CLS_SPIKE`, `TRANSIENT_BROKEN_FLASH`, `INTERACTIVE_OVERLAP`, or `LOW_CONTRAST`) with observed values.
4. **1x visual proof:** Path to a 1x native viewport PNG or 4-frame filmstrip (`t0-before.png`, `t100ms.png`, `t400ms.png`, `t1200ms.png`) inspected by eye.
5. **Expected UX:** Observable customer behavior that resolves the defect without guessing source symbols.

## Regression Ratchet and Loop Bounds

- **Promote every confirmed fix:** When you fix a UX defect found during dogfooding, add a small deterministic assertion to `apps/desktop/tests/e2e/desktop.e2e.mjs` or `apps/desktop/tests/e2e/uxSession.mjs` so the regression stays caught.
- **Bound autonomous fix loops:** Cap autonomous fix -> rebuild -> re-dogfood cycles at `max_hops = 2`.
- **Auto-spawn on high severity:** Trigger follow-up fix passes on `P0-Blocker` and `P1-Painful` findings; queue verified fixes as PRs through `local-conductor` (`--base integrated --label queued`).

## Isolated Smurf Cloud Profile Safety

Live cloud dogfooding runs inside `HOME=/home/dev/.local/state/repose-dogfood-profile` (account handle `smurf-01`, test machines `dogfood-a` and `dogfood-b`). `dogfood.mjs` redirects `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`, and Electron `userData` inside that directory so runs never read or mutate `/home/dev/.config/repose`, `/home/dev/.ssh/repose`, or `/home/dev/.config/repose-desktop`. Never log or commit credentials, tokens, or emails from the profile.

## Mandatory Teardown Check

Stop `dogfood.mjs` with `SIGTERM` (or `SIGINT`) when the session ends and confirm zero orphaned Electron, `Xvfb`, or `repose-desktopd` processes remain:

```bash
pgrep -af 'repose-desktopd|apps/desktop/node_modules/electron|Xvfb' || true
```
