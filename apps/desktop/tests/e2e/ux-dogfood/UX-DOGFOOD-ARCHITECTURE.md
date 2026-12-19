# Autonomous UX Discovery Engine for Repose Desktop and Workspace

This document defines the architecture, telemetry contracts, black-box isolation rules, off-script scenario invention protocol, and severity rubric for autonomous UX dogfooding of Repose Desktop (`apps/desktop`) and Workspace (`apps/web/src/lib/workspace`). The 6 black-box personas live in [personas.json](./personas.json).

Three recursive passes (`recursive-pass` Mode 1) produced this design. Pass 1 measures what our current E2E and soak suites catch and miss against real regressions in this repo. Pass 2 attacks naive LLM UX testing for sycophancy, tunnel vision, temporal blindness, and source-code bias. Pass 3 rebuilds the engine around black-box isolation, perceptual feel telemetry, and active off-script scenario invention.

---

## Pass 1: Ground Truth (Why Scripted E2E and Static Screenshots Miss Real UX Pain)

### Current Harness Inventory

Repose Desktop already has a strong functional and soak foundation in `apps/desktop/tests/e2e/`:

| Harness File | Size / Scope | What It Verifies | What It Cannot Feel or Catch |
| --- | --- | --- | --- |
| `desktop.e2e.mjs` | 805 lines, real Electron + `repose-desktopd` + `fakeCloudServer.mjs` | Strict `Origin` checks, CORS stripping, live SSE deltas, PNG upload, narrow `500x800` `Enter`, inspector port dedup, pause/freeze/wake, reload rebind | 3-second dead toggles that pass once settled, visual clutter, top-bar crowding, confusing empty states, un-designed workflows |
| `soak.mjs` | 654 lines, multi-hour loop | RSS and V8 heap drift, FD and goroutine caps, reload bursts, sidecar kill recovery | Perceptual sluggishness between clicks, layout shifts during streaming, degraded ergonomics after 10 threads accumulate |
| `invariants.mjs` | 411 lines, passive page watchdog | Zero `console.error`, zero `pageerror`, zero CORS `TypeError`, zero HTTP `5xx`, zero `text/html` images, zero request storms (`> 20` hits / `2s`) | Silent eaten keystrokes, dead controls with HTTP `200`, scroll jumps, broken contrast, premature truncation |
| `matrix.json` + `DOGFOOD-MATRIX.md` | 100 cataloged scenarios (`50` A-PR, `37` B-Nightly, `8` C-Soak, `5` D-Hardware) | Known failure modes enumerated from source code audit | Unknown failure modes that emerge when users combine panes, shortcuts, or workflows nobody anticipated |
| `apps/web/tests/helpers/workspaceVisualAudit.ts` | 222 lines, Playwright DOM audit | Horizontal overflow, broken `<img>`, code-block surface separation (`>= 6` sRGB delta), button WCAG contrast (`>= 4.5:1`) | Temporal frame transitions, duplicate sections, bordered-card walls, information hierarchy, copy jargon |

### Six Real UX Bugs That Slipped Past Functional Checks

Every failure below shipped or reached manual dogfooding in this repository even when unit tests, typechecks, and happy-path checks stayed green:

1. **Duplicate `Ports` and `Local tunnels` sections plus noisy internal ports (`d07e0cab5`, I-2602).** `MachineInspector.svelte` rendered two stacked sections with overlapping port data while `DesktopForwarder` ran `ss -Hltn` without `-p` and forwarded ephemeral internal agent ports (`agy`, `claude`, `codex`, `gemini`, `opencode`, `pi`, language servers). Functional assertions checked that port rows rendered. They never asked why a user faced a cluttered bordered wall of duplicate rows and internal noise.
2. **Three-second dead Chrome Bridge toggle (`d07e0cab5`, I-2602).** `HostChromeBridgeSnapshot` omitted intermediate state, `desktopBridge.ts` waited on the HTTP round-trip before updating `aria-checked`, `cloudBackend.BridgeStart` blocked its HTTP response on `resolveProject` plus `ensureSSHForProject`, and `runBridge` ran a synchronous `bridgeRelease` SSH round-trip before `holdBridge`. Clicking the switch left the UI frozen for 3 seconds. A scripted Playwright test using `await expect(toggle).toBeChecked()` passed without complaint.
3. **Stuck composer eating `Enter` with zero feedback (`1ac32c125`).** Stalled message sends and uploads lacked abort controllers and clear timeout recovery in `ComposerBar.svelte`. Users pressed `Enter`, watched nothing happen, and saw zero error banner or retry control. Passive console and `5xx` watchdogs saw no crash.
4. **Narrow `< 768px` tiled desktop window eating `Enter` (`1ac32c125`, `DF-062`).** `ComposerBar.svelte` gated `Enter`-to-send on `max-width: 767.98px` (`isMobile`) instead of `pointer: coarse` (`isTouchDevice`). Desktop users who tiled Electron to half-screen (`500px` or `720px`) hit `Enter` with a mouse and keyboard, got a newline instead of sending, and thought the app hung. Every `1440x900` E2E run missed it.
5. **Slow embedded chat images, scroll jumps, and stale overwritten screenshots (`1ac32c125`, `d07e0cab5`, `5667399b7`, I-2602).** Overwritten screenshots at the same guest path served stale `fsBlobCache` entries because `/fs` returned `"fs-..."` ETags while `/fs/raw` returned `"raw-..."` ETags. Transient attachment hydration errors latched inside `#settledUnhydratedAttachmentKeys`, leaving broken placeholders until reload. Images arriving late without stable framing kicked scroll containers out from under reading users. A single screenshot taken after `networkidle` missed the mid-stream jump and stale-image swap.
6. **Top-bar clutter, multi-pane squeezing, and dark-mode surface melting (`workspaceVisualAudit.ts`, `onboarding-ux-redesign`).** Code blocks melted into identical-luminance side panels, Copy buttons disappeared against dark headers, and opening sidebar plus inspector plus terminal squeezed the primary canvas into an unreadable column.

### Root Cause of the Coverage Gap

Scripted E2E suites verify **functional truth** (the final DOM matches an author-written assertion after an author-written click sequence). They fail on three dimensions that define real product quality:

- **Perceptual feel:** Sub-second responsiveness (`<= 100ms` click-to-paint), motion stability (zero unexpected scroll jumps), and zero silent dropped inputs.
- **Spatial and visual taste:** Information density, duplicate chrome, premature truncation, progressive disclosure, contrast, and copy clarity across tiled viewports and both color schemes.
- **Off-script discovery:** Workflows the author never put in `matrix.json` because the author built the app around a different mental model.

---

## Pass 2: Attack Pass 1 (How Naive LLM UX Agents Fail)

Pointing an LLM at Electron over CDP with a prompt like "explore the app and report UX issues" fails in six predictable ways. Pass 2 tears apart naive agentic UX testing so Pass 3 can close every leak.

### Failure Mode 1: Politeness and Sycophancy Bias

Base LLM priors reward diplomatic summaries. Even when prompted to "be critical", an unconstrained critic opens with "Overall the UI feels clean and modern", downgrades cluttered panels to "minor polish ideas", and hesitates to mark duplicate sections or awkward chrome as `P2` defects. Result: the report validates the developer's ego while customers still drown in borders, badges, and redundant labels.

### Failure Mode 2: Happy-Path Tunnel Vision

Given an open workspace, an unconstrained agent follows visual gravity: click the largest input, type `"hello"`, click Send, click one inspector tab, declare victory. It avoids messy states because messy states look like "user error". It never opens three panes at `1024px`, never drops a `.env` file and a corrupt PNG at the same time, never hits `Escape` three levels deep, and never switches threads mid-upload.

### Failure Mode 3: Still-Frame Temporal Blindness

Taking one screenshot after `waitForLoadState('networkidle')` blinds the critic to time. A toggle that freezes for `2800ms` before flipping looks identical to a `16ms` optimistic toggle once settled. A chat timeline that jumps `240px` while an image loads looks calm once the image finishes painting. A composer that swallows `Enter` leaves no stack trace in a static frame.

### Failure Mode 4: Context Contamination

An agent that reads `ComposerBar.svelte`, `MachineInspector.svelte`, `desktopBridge.ts`, or `docs/DECISIONS.md` stops reacting like a customer. When Chrome Bridge stalls, a code-aware agent thinks "SSH takes 2 seconds to negotiate, so that delay makes sense." When a jargon label says `Worktree` or `Sidecar`, a code-aware agent understands it and skips it. Reading source code destroys the primary value of a dogfood test: genuine confusion and impatience.

### Failure Mode 5: Unactionable Vibes

Reports like "the right sidebar looks busy" or "navigation could feel snappier" waste engineering time. Without a 1x native screenshot, measured latency or pixel-jump numbers, exact viewport and theme, and deterministic repro steps, no engineer can tell whether the bug is real, how bad it is, or when a fix closes it.

### Failure Mode 6: Viewport and Multi-Pane Collisions

Agents default to `1440x900` with one pane open. Real desktop developers tile Repose next to an editor or browser at `480px`, `720px`, or `960px`, bump zoom to `125%`, and keep the left rail, right inspector, and bottom terminal open at once. At those widths, top-bar buttons clip, tabs truncate to three letters, dialogs overflow, and the chat canvas collapses below usable width.

### Second-Order Operational Failure Modes

Two infrastructure traps can kill an autonomous UX engine even if the critic prompt is sharp:

- **Token burn and nit spam:** Open-ended exploration without step budgets, deduplication keys, or mandatory evidence gates burns context on repetitive clicks and floods triage with 30 speculative `P3` guesses.
- **Stub-only blindness:** Running only against `fakeCloudServer.mjs` hides real SSH latency variance, real multi-thread streaming bursts, real 10-thread sidebar clutter, and real cloud auth or thaw transitions. The discovery engine must speak pure CDP so the exact same persona runs against `--mode stub`, `--mode local`, and `--mode cloud`.

---

## Pass 3: Rebuild (The Autonomous UX Discovery Engine)

Pass 3 replaces naive LLM browsing with a deterministic four-layer discovery architecture:

```mermaid
flowchart LR
  Launcher["dogfood.mjs (stub / local / cloud)"] -->|CDP URL| Runner["UX Dogfood Runner (Orchestrator)"]
  Personas["personas.json (6 Black-Box Personas)"] --> Runner
  Runner -->|Strict Black-Box Brief + CDP URL| Critic["Isolated UX Critic Subagent"]
  Critic <-->|Actions + Probes| Telemetry["feelTelemetry + invariants.mjs"]
  Telemetry <-->|Playwright over CDP| App["Live Repose Desktop (Electron)"]
  Critic --> Report["ux-report.json + ux-report.md + 1x Filmstrips"]
  Report -->|proposedScenarios diff| Matrix["matrix.json Backlog"]
```

### 1. Strict Black-Box Isolation Protocol

The UX Critic subagent acts as an external customer with zero insider knowledge. The orchestrator enforces four hard boundaries:

1. **Allowed Inputs Only:** The critic receives (a) its single persona entry from [personas.json](./personas.json), (b) the loopback `cdpUrl` printed by `apps/desktop/scripts/dogfood.mjs`, (c) the `feelTelemetry` helper API and artifact output directory (`apps/desktop/out/e2e/ux-dogfood/<run-id>/<persona-id>/`), and (d) the Anti-Politeness Severity Rubric and report schema.
2. **Hard Source Prohibition:** The critic NEVER reads files under `apps/`, `internal/`, `docs/`, `git log`, `DECISIONS.md`, or `matrix.json`. The orchestrator runs the critic with a clean context, no repo paths in its prompt, and no codebase search tools.
3. **Post-Run Matrix Reconciliation:** Even the `scenario-inventor` persona explores the live app blind without seeing `matrix.json`. After the critic finishes and writes `proposedScenarios[]`, the orchestrator compares those proposals against `matrix.json` to flag net-new coverage.
4. **No Code Speculation in Findings:** Findings describe observable customer symptoms, measured telemetry, and desired UX outcomes. The critic never guesses component names, Svelte stores, or Go handlers.

### 2. Perceptual Feel Telemetry Contract (`feelTelemetry`)

Every action a critic takes runs through instrumentation that turns subjective "feel" into hard, timestamped evidence. `feelTelemetry` pairs with `invariants.mjs` on the same Playwright `Page` attached over CDP.

#### Core Perceptual Signals

| Signal Code | What It Measures | Target | Warning / `P2` | Failure (`P1` / `P0`) |
| --- | --- | --- | --- | --- |
| `DEAD_CONTROL` | Elapsed ms from pointer `mousedown`/`click` or `keydown` to first visible feedback (`MutationObserver` DOM/text/`aria-*` change, computed style change, focus transition, or painted frame diff via `requestAnimationFrame`) | `<= 100ms` | `101ms - 300ms` (`P3`/`P2`) | `> 300ms` = `P1-Painful`; `> 1500ms` or zero change = `P0-Blocker` |
| `SILENT_EATEN_INPUT` | Enabled input, button, toggle, or shortcut (`Enter`, `Escape`, `Cmd/Ctrl+K`, typed chars) triggers zero DOM mutation, zero input value delta, zero focus change, zero toast/alert, and zero HTTP/IPC request within `250ms` | `0` occurrences | N/A | Any occurrence = `P1-Painful` (`P0-Blocker` on primary send/save) |
| `UNEXPECTED_SCROLL_JUMP` | Primary scroll container `scrollTop` shifts `> 40px` without user wheel, touch, or keyboard scroll input while streaming, hydrating attachments, or rendering markdown images | `<= 40px` and `0` jumps | `20px - 40px` micro-shift (`P3`) | `> 40px` jump = `P1-Painful` |
| `LAYOUT_SHIFT_CLS` | PerformanceObserver `layout-shift` entries without `hadRecentInput` during interaction window | `<= 0.05` | `0.05 - 0.10` (`P2`) | `> 0.10` = `P1-Painful` |
| `TEMPORAL_FILMSTRIP` | Automated 1x viewport PNG captures at `t=0ms` (pre-action), `t=80ms` (instant feedback gate), `t=350ms` (continuity gate), and `t=1200ms` (settled gate) | Distinct feedback visible by `t=80ms` | Feedback visible only at `t=350ms` | Identical frames at `t=0ms` and `t=350ms` for interactive click = `DEAD_CONTROL` |
| `INVARIANT_BREACH` | Bridged from `invariants.mjs`: `console.error`, `pageerror`, CORS `TypeError`, HTTP `5xx`, `text/html` images, `naturalWidth === 0`, request storms (`> 20` hits / `2s`) | `0` | N/A | Any breach = `P1-Painful` or `P0-Blocker` |

#### Live Layout, Clutter, Truncation, Overlap, Squeeze, and Contrast Scans

At every tested viewport (`480x800`, `720x800`, `960x700`, `1024x768`, `1440x900`) and color scheme (`dark`, `light`), `feelTelemetry` executes a live DOM and computed-style scan returning structured metrics:

- **Horizontal Overflow (`OVERFLOW_X`):** `document.documentElement.scrollWidth > window.innerWidth` or any clipped modal/drawer extending past viewport bounds.
- **Premature Truncation (`TRUNCATED_LABEL`):** Visible buttons, tabs, headers, or nav items with `scrollWidth > clientWidth + 1` where rendered text clips below `6` readable characters or hides an action label.
- **Interactive Overlap (`CONTROL_OVERLAP`):** Bounding-box intersection (`> 4px` overlap area) between two distinct visible interactive controls (`button`, `a`, `input`, `[role="tab"]`, `[role="switch"]`).
- **Multi-Pane Canvas Squeeze (`CANVAS_SQUEEZE`):** Main conversation/work canvas width `< 320px` while viewport width is `>= 960px` with sidebar and inspector open, or composer submit control pushed off-screen.
- **Clutter and Duplicate Density (`CLUTTER_DENSITY` / `DUPLICATE_CHROME`):**
  - Count of visible bordered panels/cards (`borderWidth >= 1px` with visible border alpha) inside the right inspector or top bar; flag `> 6` stacked bordered boxes per viewport pane as a bordered-wall candidate.
  - Count of visible interactive controls in the top header bar; flag `> 10` top-bar controls or `< 6px` gap between adjacent buttons as top-bar crowding.
  - Duplicate section headings or repeated port/machine/status strings across sibling sections (catches duplicate `Ports` + `Local tunnels`).
- **Contrast and Surface Separation (`CONTRAST_FAIL` / `SURFACE_MELT`):** Extends `workspaceVisualAudit.ts` WCAG math across all visible text, buttons, switches, badges, and code blocks:
  - Body and button text contrast `< 4.5:1` (`< 3.0:1` for large text or UI icons/borders).
  - Nested surface luminance/channel separation (`srgbChannelDistance < 6`) between code blocks, inputs, cards, and parent panels.
  - Broken or `0x0` visible `<img>` elements (`!img.complete || img.naturalWidth === 0`).

#### Screenshot Discipline (1x Native Evidence Only)

- Capture every screenshot at **1x viewport size** (`deviceScaleFactor: 1`, no full-page shrinking that hides layout defects).
- Store filmstrips under `<run-dir>/<persona-id>/filmstrips/<action-slug>-t0.png`, `-t80.png`, `-t350.png`, `-t1200.png`.
- Store state snapshots as `<run-dir>/<persona-id>/<viewport>-<theme>-<state>.png`.
- The critic MUST inspect its own 1x screenshots by eye before writing severity ratings, pairing pixel inspection with the numeric DOM scan.

### 3. Scenario Invention and Off-Script Workflow Protocol

Scripted suites test what engineers expect. The Autonomous UX Discovery Engine forces every run to **invent at least 5 brand-new scenarios** nobody wrote down, then execute them live over CDP.

#### Four-Step Invention Loop

1. **Live Affordance Census:** Before clicking a single button, the critic runs a DOM affordance census over the current screen to list every visible interactive control (`role`, accessible name, bounding box, region), openable drawer/tab, input/dropzone, keyboard shortcut hint, and status indicator.
2. **Apply the Nine Off-Script Attack Heuristics:** The critic crosses items from the census against nine un-designed workflow operators:
   - **H1. Multi-Pane Collision:** Open sidebar, right inspector, and bottom terminal at the same time at `1024x768`, `960x700`, and `720x800`. Type, attach a file, scroll history, and open a file diff inside the squeezed layout.
   - **H2. Side-by-Side Comparison:** Try to compare two agent threads, two file diffs, or a live preview beside a code file without losing scroll position or draft text.
   - **H3. Cross-App Muscle Memory:** Operate Repose Desktop as if it were Slack (`Cmd/Ctrl+K` quick jump, Up-arrow recall/edit, rapid unread triage), VS Code (`Cmd/Ctrl+P` file open, `Cmd/Ctrl+B` sidebar toggle, `Cmd/Ctrl+\`` terminal toggle, `Esc` dismiss), or a tiled terminal (`480px` split, keyboard-only submit).
   - **H4. Mid-Flight Interruption:** Trigger a slow or async action (streaming reply, file upload, Chrome Bridge toggle, machine pause/wake) and interrupt it halfway by switching threads, switching machines, opening a modal, or reloading.
   - **H5. Keyboard-Only Zero-Mouse Traversal:** Leave the pointer untouched. Use `Tab`, `Shift+Tab`, arrows, `Enter`, `Space`, `Escape`, and app shortcuts to navigate from rail to thread to composer to inspector and back. Flag focus traps, invisible focus rings, and dead `Escape` keys.
   - **H6. Hostile and Weird File Drops:** Drag, drop, and paste edge-case files into both the textarea and outer canvas: `0`-byte file, `180`-character filename, spaces and Unicode characters, `.svg`, `.env`, corrupt PNG bytes, and `10` files in one drop.
   - **H7. Returning After Hours to 10 Threads:** Inspect a workspace with `8` to `12` mixed-state threads (finished, waiting approval, errored, sleeping/frozen machine, unsent draft) after a pause or reload. Measure how many clicks and seconds it takes to answer: what finished, what needs me now, and where is my draft?
   - **H8. Rapid Theme, Zoom, and Resize Stress:** Toggle dark/light theme, zoom `90% -> 125% -> 100%`, and step viewport `1440 -> 960 -> 720 -> 480 -> 1440` mid-thread to expose stuck breakpoints, contrast breaks, and lost scroll offsets.
   - **H9. Undo and Cancel Every In-Flight Action:** Start an attachment upload, toggle Chrome Bridge, kick off a run, open a destructive dialog, or trigger a state change, then try to cancel or reverse it within `500ms`.
3. **Live Execution with Filmstrip Proof:** Execute each invented scenario end-to-end over CDP, attaching `feelTelemetry` and `invariants.mjs` to every step. Record both defects and unexpected friction (dead ends, missing affordances, unclear recovery).
4. **Matrix Feedback Loop (`proposedScenarios[]`):** Emit every invented scenario in `matrix.json`-compatible format inside `ux-report.json`:

```json
{
  "id": "DF-UX-001",
  "title": "Switch threads mid-PNG upload at 720x800 while inspector stays open",
  "surface": "composer-and-layout",
  "tier": "B-Nightly",
  "originPersona": "scenario-inventor",
  "heuristic": "H4-mid-flight-interruption + H1-multi-pane-collision",
  "combinations": [
    "viewport:720x800",
    "panes:sidebar+canvas+inspector",
    "action:upload-then-switch-thread"
  ],
  "invariants": [
    "Optimistic attachment thumbnail paints within 80ms",
    "Switching threads cancels or isolates upload without leaking chip into target thread",
    "Returning to original thread preserves draft and shows clear upload state"
  ],
  "triggeredFindingIds": ["UX-004"]
}
```

### 4. Anti-Politeness Severity Rubric and Evidence Format

#### Severity Definitions

| Severity | Meaning | Hard Qualification Criteria |
| --- | --- | --- |
| `P0-Blocker` | Broken, stuck, or data-losing experience | Unrecoverable dead-end, blank/crashed screen, lost draft or attachment, primary flow (`Enter` send, switch thread, open workspace) broken, or control dead `> 1500ms` with zero feedback |
| `P1-Painful` | Severe feel, latency, or ergonomic friction | `DEAD_CONTROL` (`> 300ms` click-to-paint), `SILENT_EATEN_INPUT`, `UNEXPECTED_SCROLL_JUMP` (`> 40px`), `CLS > 0.10`, keyboard focus trap, un-cancellable in-flight action, confusing dead-end requiring reload or guesswork, or `invariants.mjs` breach |
| `P2-Cluttered/Ugly` | Visual, structural, or clarity defect | Duplicate info across sections, bordered-card wall, premature label truncation, awkward visual hierarchy, WCAG contrast fail (`< 4.5:1` text / `< 3.0:1` chrome), surface melting (`delta < 6`), unhidden advanced controls on default views, top-bar crowding, canvas squeeze (`< 320px`), or stop-slop / jargon copy |
| `P3-Polish` | Minor craft gap | `2-4px` alignment drift, spacing inconsistency, `101-300ms` sluggishness on secondary control, minor tooltip phrasing tweak |

#### Mandatory Evidence Gate (Zero-Vibes Rule)

A finding without proof is invalid and fails report schema validation. Every finding MUST carry:

1. `id` (`UX-001`, sequential per run)
2. `severity` (`P0-Blocker` | `P1-Painful` | `P2-Cluttered/Ugly` | `P3-Polish`)
3. `category` (`feel` | `clarity` | `clutter` | `ergonomics` | `visual-taste` | `off-script` | `copy`)
4. `persona` (matching an ID in [personas.json](./personas.json)) and `scenarioId`
5. `viewport` (e.g. `480x800`) and `theme` (`dark` | `light`)
6. `reproSteps` (exact ordered customer steps from visible UI text, never internal selectors alone)
7. `perceptualMetric` (structured measurement: e.g. `{ "signal": "DEAD_CONTROL", "observedMs": 1420, "budgetMs": 100 }`)
8. `evidencePaths` (at least one 1x PNG path; temporal findings require filmstrip frames `t0`, `t80`, `t350`, `t1200`)
9. `customerImpact` (one plain active-voice sentence stating what failed or slowed the user)
10. `expectedUx` (observable UX behavior required to close the defect, with zero source-code guesses)

#### Banned Generic Praise Rule

The critic prompt and report validator reject sycophantic filler phrases:
- `"clean modern UI"` / `"clean, modern"`
- `"overall looks great"` / `"overall polished"` / `"looks solid"`
- `"nice minimalist"` / `"sleek design"`
- `"intuitive layout"` / `"great job"` / `"well-designed"`

When a surface passes every telemetry gate and visual check, record the check under `passedChecks[]` with exact numbers (for example: `"Chrome Bridge click-to-paint: 28ms at 1440x900 dark"`). Never pad a report with compliments.

#### Canonical Report Formats (`ux-report.json` and `ux-report.md`)

`ux-report.json` structure:

```json
{
  "version": 1,
  "runId": "2026-12-18T21-30-00Z-stub",
  "mode": "stub",
  "cdpUrl": "http://127.0.0.1:9233",
  "personaId": "impatient-power-user",
  "startedAt": "2026-12-18T21:30:00Z",
  "finishedAt": "2026-12-18T21:36:12Z",
  "summary": {
    "p0": 0,
    "p1": 2,
    "p2": 3,
    "p3": 1,
    "inventedScenariosCount": 5,
    "invariantViolations": 0
  },
  "telemetryTotals": {
    "deadControlCount": 1,
    "silentEatenInputCount": 1,
    "scrollJumpCount": 0,
    "maxCls": 0.02,
    "contrastFailures": 1,
    "truncationCount": 2,
    "overlapCount": 0
  },
  "findings": [],
  "proposedScenarios": [],
  "passedChecks": []
}
```

`ux-report.md` renders the same run for human review with four mandatory sections and zero prose padding:
1. **Run Header and Counts:** Mode, persona, viewports, themes, P0/P1/P2/P3 totals, invariant status.
2. **Findings by Severity (`P0` -> `P3`):** Each item shows title, viewport/theme, measured perceptual metric, repro steps, customer impact, expected UX, and clickable links to 1x screenshots and filmstrip frames.
3. **Invented Scenarios:** Table of `DF-UX-###` proposals ready for `matrix.json` promotion.
4. **Measured Passes:** Compact table of checks that met all numeric budgets.

### 5. The Six Zero-Code-Context Personas

Full machine-readable briefs live in [personas.json](./personas.json):

| Persona ID | Core Focus | Viewports and Themes | Signature Traps It Hunts |
| --- | --- | --- | --- |
| `impatient-power-user` | Keyboard speed, `< 100ms` feel, narrow tiled splits | `480x800`, `720x800`, `960x700` (`dark`) | Dead controls `> 100ms`, `Enter` eaten below `768px`, mouse-only traps, slow thread switching |
| `fable-visual-critic` | Visual craft, clutter, contrast, progressive disclosure, copy | `1440x900`, `960x700` (`dark`, `light`) | Duplicate sections, bordered walls, surface melting, WCAG contrast fails, jargon, unhidden advanced controls |
| `off-script-chaos-user` | Un-designed workflows, multi-pane collisions, hostile inputs | `1024x768`, `720x800`, `1440x900` (`dark`) | 3-pane squeeze, scroll jumps during stream + images, weird file drops, mid-upload thread switch, double-clicks, nested `Esc` |
| `returning-after-hours` | Triage clarity across 8-12 threads after pause, freeze, or reload | `1440x900`, `960x700` (`dark`) | Unclear "what finished / what needs me", lost drafts, stale spinners on paused/frozen machines, broken reload hydration |
| `first-time-customer` | Zero-jargon onboarding, empty states, errors, discoverability | `1440x900`, `960x700` (`light`, `dark`) | Insider terms (`sidecar`, `worktree`, `bridge`), blank empty states, opaque error messages, unrecoverable dead ends |
| `scenario-inventor` | Meta-explorer: live affordance census + `>= 5` net-new workflows | `1440x900`, `1024x768`, `480x800` (`dark`, `light`) | Blind spots absent from `matrix.json`, unusual cross-feature collisions, emits both findings and `DF-UX-###` proposals |

### 6. Tradeoffs and Honest Caveats

#### Quantified Tradeoffs

- **Compute cost vs coverage depth:** Running all 6 personas across stub and cloud takes 15 to 25 minutes and captures 80 to 150 1x screenshots per full sweep. Run `impatient-power-user` and `fable-visual-critic` on UI PRs (fast 3 to 5 minute gate); run all 6 personas including `scenario-inventor` every night and before releases.
- **Strict black-box isolation vs triage speed:** Forbidding source access prevents the critic from citing file paths or line numbers. A separate implementation agent maps `ux-report.json` symptoms to code. That two-step handoff adds one hop, and it is the only way to keep customer-grade honesty intact.
- **Strict evidence gates vs subtle taste intuition:** Requiring numeric metrics or visible 1x pixel proof filters out vague complaints. Some genuine aesthetic discomfort ("the rhythm feels heavy") must be anchored to concrete observables (card count, border count, whitespace ratio, typography scale) before it qualifies as `P2`.

#### Remaining Honest Caveats

- **Xvfb software rendering variance:** Headless Linux under Xvfb adds `15-40ms` paint overhead compared to a native GPU desktop. Treat `101-140ms` warnings on Xvfb as advisory unless reproduced on native display or backed by an identical `t=80ms` filmstrip frame.
- **OS-level boundaries outside CDP:** CDP sees Electron `WebContents`, not native macOS menu bars, OS notification banners, laptop lid-close sleep transitions, or physical trackpad scroll inertia. Pair this engine with periodic native macOS and Linux desktop manual checks for OS-chrome feel.
- **Stub data richness:** In `--mode stub`, `returning-after-hours` and `off-script-chaos-user` need seeded multi-thread and mixed-machine fixtures (8 to 12 threads, mixed states, images, drafts). Until those fixtures exist or runs target `--mode cloud` with a populated Smurf profile, stub mode under-tests high-volume sidebar clutter.
