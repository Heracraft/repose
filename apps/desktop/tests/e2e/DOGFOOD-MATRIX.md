# Repose Desktop and Workspace Dogfood Test and Soak Matrix

This specification defines the complete functional, adversarial, latency, and multi-hour soak test suite for Repose Desktop (`apps/desktop`), its local Go sidecar (`internal/desktopd`), the shared Workspace UI (`apps/web/src/lib/workspace`), and the guest daemon (`internal/workspace`). Machine-readable scenarios live in [matrix.json](./matrix.json).

Five recursive passes over the codebase produced this matrix. Each pass audited real code paths and attacked the blind spots left by the previous pass.

## Pass 1: Ground-Truth Surface and Coverage Inventory

Code audit of `apps/desktop/src/**`, `apps/desktop/scripts/**`, `internal/desktopd/**`, `apps/web/src/lib/workspace/**`, `internal/workspace/**`, `apps/web/tests/*.spec.ts`, and existing unit tests established the exact surface area and baseline coverage.

| Subsystem | Code Roots | Key Mechanisms | Current E2E Coverage |
| --- | --- | --- | --- |
| Electron shell and security | `apps/desktop/src/main/**`, `src/preload/index.ts`, `scripts/optimize-renderer.mjs` | `repose-app://desktop` protocol, `RendererProtocolStore`, `MessagePort` IPC, `BootstrapPrefetcher`, `webRequest` auth and loopback iframe header hooks, `hardenWebContents`, `SidecarManager`, `DesktopTray`, `menu.ts`, `DaemonEventWatcher` | Unit tests plus 1 demo benchmark (`bench.mjs`); zero Playwright Electron E2E tests |
| Recovery and Linux GPU | `linuxGpu.ts`, `windowRecovery.ts`, `windowState.ts` | Hybrid Intel+NVIDIA XWayland selection, pre-ready GPU relaunch, `MidSessionGpuCrashTracker` (2 in 5m), `ReloadRateLimiter` (3 in 60s), `powerMonitor` repaint, monitor bounds clamp | Unit tests only; zero live crash or repaint E2E |
| Go desktop sidecar | `internal/desktopd/**` | `cloud`, `local`, `demo` modes; 26 `/desktop/v1/*` routes; Binary IPC v2 (`0xFF` cancel); `EventHub` SSE (128 buffer, 15s keepalive); lazy SSH Unix socket tunnel + `api.repose.run` fallback; idle reaper (`10m`/`45s`); `409` fast-fail on stopped/frozen VMs; `workspace-state` OIDC proxy | Strong Go unit tests; zero Electron-to-daemon E2E |
| Workspace UI shell and state | `apps/web/src/lib/workspace/**` | `workspaceHost` / `desktopBridge.ts`, `store.svelte.ts`, `workspaceThreadCache` (24 threads / 10 MiB), `fsBlobCache` (40 / 64 MiB), `hostedImagePreviewCache`, `sidebarOrg` (40 groups / 100 members), `workspaceStateSync` (3-way merge), `shortcuts.ts` | 13 Playwright web specs (hosted/mocked); zero runs inside Electron `repose-app://desktop` |
| Guest Workspace daemon | `internal/workspace/**` | 40+ `/api/v1/*` routes, `AttachmentStore` (50 MiB file, 512 MiB dir, 30d sweep, 1h grace), checkpoints/rewind, `!cmd`, `/aside`, PTY WS, Browser WS, relay bridge, `daemon.restarting` | Go unit tests; zero live multi-hour cloud soak |
| OTA updater | `apps/desktop/src/main/ota/**` | ECDSA P-256 signature verify, `seq` anti-rollback, `halt` kill-switch, 256 MiB cap, SHA-256 check, safe tar extract, atomic symlink swap, 2-boot rollback latch, Squirrel.Mac loopback feed | Unit tests cover crypto, tar, latch, and Squirrel; zero full Electron UI check |

## Pass 2: Combinatorial Workflow, Lifecycle, and Network Matrix

Pass 1 enumerated surfaces in isolation. Pass 2 crosses every surface against live machine states, multi-machine fleets, and network faults.

### Machine Lifecycle x Active Surface Matrix

| Machine State or Transition | Expected Transport Behavior | Expected UI and Cache Behavior | Scenarios |
| --- | --- | --- | --- |
| `running` -> `paused` -> `wake` | SSE closes; proxy returns `409` while paused; wake restores socket | Cached summaries stay intact; `normalizeRestingSummary` clears `working` spinners; passive polls skip wake | `DF-019`, `DF-027` |
| `running` -> `frozen` (1h/6h/24h) -> `thaw` | Fast-fail `409 machine_not_running`; stale ControlMaster and `wsTunnel` purged; fresh socket on thaw | Composer draft survives; custom groups keep keys; guest clock steps; persistent attachments under `~/.local/state/repose/workspace-attachments` load intact | `DF-020`, `DF-021`, `DF-074` |
| `running` -> `stopped` -> `start` | `queried_machines` omits stopped slug; tunnels tear down | Zero custom-group prune; cached summaries stay readable; start re-attaches ports and PTY | `DF-022`, `DF-074` |
| Transitional (`creating`, `building`, `starting`, `stopping`, `restoring`, `destroying`) and `error` | Control-plane ops poll via `waitForOp` (tolerates 4 transient 5xx/network faults) | Exact `machineStateLabel` (zero wrong "Starting" text); premature composer submit blocked | `DF-023`, `DF-024`, `DF-028` |
| Multi-machine fleet (`dogfood-a` running + `dogfood-b` running/frozen/paused/stopped) | Bounded `bgSSHGate` (4); colliding `:3000` remaps second machine to `:3001` (`NATIVE-1`); Solo plan triggers freeze-on-swap | Rapid `Cmd/Ctrl+1..4` switching aborts stale reads; Preview opens remapped port; thread writes scope per target | `DF-025`, `DF-026`, `DF-038`, `DF-039` |

### Transport, Daemon, and Sync Fault Matrix

| Fault Vector | Recovery Mechanism | Scenarios |
| --- | --- | --- |
| Cold SSH handshake at boot | Immediate `api.repose.run` cloud proxy fallback, then warm SSH Unix socket upgrade | `DF-003`, `DF-029` |
| Dead or blackholed SSH (sleep / Wi-Fi switch) | `12s` read / `15s` SSE timeout invalidates `wsTunnel`, backs off `[1m, 5m, 15m]`, falls back to cloud proxy | `DF-030` |
| `repose-desktopd` `SIGKILL` mid-session | `SidecarManager` respawns (max 3 in 60s), rotates token, rebinds `webRequest` auth hook, broadcasts `desktop:daemon-restarted` to main and popout windows | `DF-013`, `DF-014` |
| Guest `repose-workspace` hot-restart | `daemon.restarting` SSE triggers clean stream reconnect with zero lost turns | `DF-032` |
| Offline -> Online reconnect | Exponential SSE backoff; passive refresh avoids auto-waking resting machines | `DF-033` |
| OIDC `401` expiry and `REPOSE_TOKEN` split | `KeepTokenFresh` refreshes OIDC token; `/workspace-state` uses OIDC token source when `REPOSE_TOKEN` is set | `DF-034` |
| Concurrent Desktop + Web `409` on `workspace-state` | `threeWayMergeWorkspaceState` reconciles group edits, deletions, reorders, and unread timestamps without zombie resurrection; close-flush drains within 500ms/1500ms | `DF-010`, `DF-035` |

## Pass 3: Multi-Hour Soak, Accumulation, and Latency Stress

Pass 2 covered single-event transitions. Pass 3 attacks slow leaks, cache eviction bugs, high-volume DOM stress, and speed regressions that surface after 4 to 24 hours.

### Bounded Resource Invariants

| Resource | Hard Cap in Code | Soak Failure Threshold (4h / 12h / 24h) | Scenarios |
| --- | --- | --- | --- |
| Electron + sidecar total RSS | Target `<= 420 MiB` warm idle (`desktopd <= 60 MiB`) | Drift `> +25%` above 30-minute warm baseline or any monotonic rise across 6 consecutive 30-minute windows | `DF-094` |
| Renderer V8 JS heap | Bounded caches + Svelte cleanup | Post-GC heap drift `> +30%` over warm baseline | `DF-094`, `DF-096` |
| `repose-desktopd` goroutines and FDs | Bounded singleflights, `wsTunnel` idle reaper (`10m`/`45s`) | Goroutines `> +15` over warm baseline; open FDs `> +20`; orphan sockets in `wsSockDir` or `/tmp` `> 0` | `DF-031`, `DF-094` |
| Renderer `MessagePort` and intervals | 1 port per `WebContents`; 3 `store.svelte.ts` intervals (`#ttlTimer`, `#fleetPollTimer`, `#fallbackTimer`) | Active ports `> windowCount` or request rate rises after 50 `Cmd/Ctrl+R` reloads | `DF-095` |
| `fsBlobCache` | 40 entries / 64 MiB LRU | Live unrevoked `blob:` count exceeds cache size; stale image persists after ETag change | `DF-080`, `DF-096` |
| `hostedImagePreviewCache` | `MAX_IMAGE_PREVIEW_CACHE` LRU + bounded failure set | Unrevoked `blob:` URLs after eviction; permanent failure set grows past cap | `DF-096` |
| `workspaceThreadCache` | 24 memory threads / 10 MiB; 32 machines; 12 persisted previews | `localStorage` throws unhandled quota error or drops summaries before previews | `DF-096` |
| Guest attachment storage | 50 MiB/file; 512 MiB directory cap; 30d sweep; 1h grace window | Directory exceeds 512 MiB after sweep; in-flight file inside 1h grace deleted; `.tmp-att-*` older than 1h remains | `DF-097` |
| Diagnostic log and notif dedup | `desktop.log` + `desktop.log.1`; `seenNotifIds <= 500` | More than 2 log files or uncapped notification set | `DF-011`, `DF-094` |

### Hard Latency and Request-Storm Budgets (`DF-100`)

| Metric | Target | Hard Gate (Fail CI/Soak) | Measurement Method |
| --- | --- | --- | --- |
| Cold start to `dom_ready` | `<= 450 ms` | `<= 700 ms` | `REPOSE_DESKTOP_BENCH_LOG` `dom_ready` |
| Cold start to `workspace_ready` (TTI, demo/local) | `<= 950 ms` | `<= 1500 ms` | `REPOSE_DESKTOP_BENCH_LOG` `workspace_ready` |
| Cold start cached-first paint (cloud) | `<= 1000 ms` | `<= 1500 ms` | Electron Playwright shell visible |
| Binary IPC v2 roundtrip (`/health`, `/fleet`) | `<= 0.8 ms` median | `<= 1.0 ms` median, `<= 3.0 ms` p95 | 50-call loop via `__REPOSE_DESKTOP__.request` |
| Thread switch (cached in memory) | `<= 30 ms` | `<= 50 ms` | Click -> last turn painted |
| Thread switch (uncached, warm SSH) | `<= 180 ms` | `<= 250 ms` | Click -> full detail hydrated |
| Attachment upload (1 MiB PNG) optimistic thumb | `<= 50 ms` | `<= 80 ms` | Drop/paste -> thumb `<img>` visible |
| Attachment upload (1 MiB PNG) persisted render | `<= 500 ms` | `<= 800 ms` | Drop/paste -> persisted `att-*` ready |
| Markdown guest image paint (warm cache / cold warm-SSH) | `<= 16 ms` / `<= 250 ms` | `<= 25 ms` / `<= 350 ms` | `naturalWidth > 0` check |
| Chrome Bridge switch optimistic flip | `<= 32 ms` | `<= 50 ms` | Click -> `aria-checked` and `Connecting…` |
| SSE event delivery (daemon publish -> DOM) | `<= 40 ms` | `<= 80 ms` p95 | Timestamp delta on `EventHub.Publish` |
| Initial hydration request count | `<= 12` | `<= 15` | Count `/desktop/v1/*` requests in first 5s |
| Idle background poll ceiling | `<= 1 req/min` per machine | `<= 2 req/min` per machine | 10-minute idle network trace |

## Pass 4: Hostile, Off-Script, Electron-Only, and Blind-Spot Hunt

Pass 4 audited code details that standard functional suites miss. Five high-impact Electron and Workspace blind spots surfaced from direct source inspection:

1. **Cross-platform shortcut divergence (`menu.ts` vs `shortcuts.ts`):** `apps/desktop/src/main/menu.ts` binds `CmdOrCtrl+Shift+B` to `open-browser` (Machine Browser) on macOS, while `apps/web/src/lib/workspace/shortcuts.ts` binds `mod+Shift+B` to `toggleInspector('preview')` (Preview Inspector) on Linux and Web. Tracked in `DF-012`.
2. **Stale tunnel map during `resolvePreview` on port collision (`desktopBridge.ts`):** `resolvePreview` refreshes tunnels when `stateSnapshot.tunnels === null`, not when a second machine starts a colliding port (`:3000` remapped to `:3001`). A stale snapshot falls back to `http://localhost:3000` and frames Machine A inside Machine B's Preview tab. Tracked in `DF-038` and `DF-039`.
3. **Zero live Electron CSP, CORS, and `webRequest` verification:** `optimize-renderer.mjs` rewrites CSP `frame-src` and inline script hashes post-build, and `index.ts` attaches `onBeforeSendHeaders` and `onHeadersReceived` at runtime. No E2E test boots the built `dist/renderer` bundle to confirm zero CSP blocks on `blob:` images, `FormData` multipart uploads, and `X-Frame-Options: DENY` loopback iframes. Tracked in `DF-005`, `DF-006`, `DF-007`, `DF-037`.
4. **Daemon restart mid-flight direct-URL rebind (`preload/index.ts`, `desktopBridge.ts`):** Binary IPC requests wait on `restartingPromise`, while `FormData` uploads, `/fs/raw` blob fetches, `EventSource`, PTY WebSockets, and RFB WebSockets connect to `http/ws://${daemonAddr}` over loopback TCP. A `SIGKILL` of `repose-desktopd` rotates both port and bearer token, requiring every live stream and hook to rebind. Tracked in `DF-013`, `DF-046`, `DF-083`.
5. **Narrow tiled desktop window `Enter`-to-send vs touch (`ComposerBar.svelte`):** `ComposerBar.svelte` gates Enter-to-send on `!isTouchDevice` (`pointer: coarse`), not `max-width: 767.98px`. Narrow desktop tiling (`380px`, `500px`, `767px`) with a fine pointer must still submit on `Enter` and wrap on `Shift+Enter`. Tracked in `DF-062`.

Additional hostile and off-script checks locked into Pass 4:
- **Attachment security:** private key filenames (`.pem`, `id_ed25519`, `.env`, `credentials.json`), PEM body sniffing, SVG blocked as raster upload, corrupt PNG bytes, >50 MiB size limit, >8 file limit, and `parseSafeAttachmentApiSubPath` path-traversal rejection (`DF-068`).
- **Loopback preview safety:** `X-Frame-Options` and `CSP frame-ancestors` stripped only for loopback `subFrame` on `mainWindow`, never for external HTTPS origins (`DF-037`).
- **Terminal shortcut isolation:** `Escape`, `Ctrl+B`, `Ctrl+D`, `Ctrl+N`, and `[` stay inside xterm PTY (`DF-084`).
- **Close-flush durability:** editing groups and quitting within 50ms must complete `desktop:flush-before-close` -> `PUT /desktop/v1/workspace-state` before `repose-desktopd` exits (`DF-010`).

## Pass 5: Top Uncaptured Gaps

Ranked by user impact and defect probability across all 100 scenarios:

| Rank | Gap | Risk | Tracking IDs |
| --- | --- | --- | --- |
| 1 | Zero Playwright Electron E2E runs against built `dist/renderer` and `repose-desktopd` | Build optimizer, CSP, preload IPC, and `webRequest` regressions ship undetected | `DF-001`, `DF-002`, `DF-005`, `DF-006`, `DF-007` |
| 2 | Zero multi-hour soak harness for Electron RSS, V8 heap, Go goroutines, FDs, and blob caches | Memory leaks, leaked SSH tunnels, and unrevoked `blob:` URLs degrade long sessions | `DF-094`, `DF-095`, `DF-096`, `DF-097` |
| 3 | Zero live cloud lifecycle E2E across pause, 1h/6h/24h freeze, thaw, and multi-machine fleet | Post-freeze dead sockets, stale spinners, or accidental group wipes break returning users | `DF-019`, `DF-020`, `DF-021`, `DF-025` |
| 4 | Multi-machine port collision (`NATIVE-1`) and stale tunnel snapshot in `resolvePreview` | Preview frames wrong machine's server when two machines bind `:3000` | `DF-038`, `DF-039` |
| 5 | `repose-desktopd` mid-session crash recovery across active SSE, PTY, RFB, and uploads | Sidecar crash orphans WebSockets or stalls uploads against dead port/token | `DF-013`, `DF-046`, `DF-083` |
| 6 | Cross-device `409` `workspace-state` conflict and close-flush race between Desktop and Web | Concurrent group edits overwrite or resurrect deleted groups on quit | `DF-010`, `DF-035` |
| 7 | Mac vs Linux `Cmd/Ctrl+Shift+B` shortcut split (`open-browser` vs `preview`) | Muscle memory opens wrong panel across platforms | `DF-012` |
| 8 | Live VNC/RFB viewer, popout browser window, and Chrome Bridge allowlist edits in Electron | Lazy `@novnc/novnc` chunk breakage or stuck optimistic bridge toggle | `DF-045`, `DF-046`, `DF-047`, `DF-048` |
| 9 | Narrow tiled window (`380px`/`500px`/`767px`) `Enter`-to-send and fine-pointer layout | Tiled desktop users lose Enter-to-send or hit mobile touch-target inflation | `DF-062`, `DF-090` |
| 10 | Linux Wayland/X11/macOS hardware repaint after minimize, workspace switch, and sleep | Blank black or white Electron canvas after OS resume | `DF-016`, `DF-017` |

## Complete Scenario Catalog (`DF-001` to `DF-100`)

Tiers:
- `A-PR`: Fast deterministic Electron + sidecar E2E (demo and local modes) gated on every PR (`< 6 min`).
- `B-Nightly`: Real cloud fleet tests against isolated Smurf account (`dogfood-a` + `dogfood-b`), multi-machine collisions, and fault injection (`< 25 min`).
- `C-Soak`: Continuous 4h / 12h / 24h endurance and load stress harness (`soak.mjs`).
- `D-Hardware`: Real laptop OS matrix (Linux Wayland/XWayland hybrid GPU, macOS signed `.app`, real Chrome Bridge, tray/notifications).

Coverage states: `covered` (verified end-to-end or complete unit gate), `partial` (unit or web-only Playwright exists; Electron E2E missing), `gap` (zero automated coverage).

### 1. Electron Shell, Boot, and Security (`shell`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-001` | Cold start in `demo` mode over `repose-app://desktop` | `A-PR` | `partial` | `dom_ready <= 700ms`, `workspace_ready <= 1500ms`, zero console errors, warm cache released post-ready |
| `DF-002` | Cold start in `local` mode (embedded and `--workspace-url` Unix/HTTP) | `A-PR` | `gap` | Single local machine hydrates, `/workspace-state` returns `501` without error toast, zero orphan sockets |
| `DF-003` | Cold start in `cloud` mode with Wave 1 prefetch and cached-first paint | `B-Nightly` | `gap` | Cached fleet/threads paint in `<= 1500ms`; prefetch fires lightweight Wave 1 calls only |
| `DF-004` | Binary IPC v2 multiplexing, `0xFF` cancel, and zero head-of-line blocking | `A-PR` | `partial` | `/health` returns `< 3ms` while slow `/workspace-state` runs; aborted request sends `0xFF` cancel frame |
| `DF-005` | Built renderer CSP integrity (`img-src`, `frame-src`, `connect-src`) | `A-PR` | `partial` | Zero CSP console errors across `blob:` images, localhost iframes, WS streams, and lazy chunks; no `http://[::1]:*` |
| `DF-006` | `webRequest` daemon bearer auth hook isolation | `A-PR` | `partial` | `Authorization: Bearer` injected for trusted `WebContents` on `/desktop/v1/*`; absent on preview and external hosts |
| `DF-007` | CORS single-header contract, `OPTIONS` preflight, and `Set-Cookie` strip | `A-PR` | `partial` | Single `Access-Control-Allow-Origin` from `repose-app://desktop`, `OPTIONS` `204` with `Max-Age: 86400`, non-loopback origin `403`, zero leaked `Set-Cookie` |
| `DF-008` | External link safety and localhost click routing | `A-PR` | `partial` | `http`/`https`/`claude` allowed; `file`/`javascript`/`data` denied; plain localhost click opens Preview, `Cmd/Ctrl+click` opens OS browser |
| `DF-009` | Single-instance lock and `repose://` deep links | `B-Nightly` | `partial` | Second launch focuses primary window; `machine`, `browser`, `ask`, `thread` deep links route both pre- and post-`workspace_ready` |
| `DF-010` | Window bounds persistence and close-flush `workspace-state` drain | `B-Nightly` | `partial` | Off-screen bounds clamped into workArea; quit within 50ms of edit completes `desktop:flush-before-close` PUT before sidecar exit |
| `DF-011` | Native tray menu, Needs You badge, and OS notifications | `D-Hardware` | `partial` | Adaptive dark/light/template tray icon, badge count updates, notification click focuses target, `seenNotifIds <= 500` |
| `DF-012` | Cross-platform menu and keyboard shortcut parity | `A-PR` | `partial` | Tracks `Cmd/Ctrl+Shift+B` divergence (`menu.ts` vs `shortcuts.ts`); verifies `Ctrl+N/T/1-4/R/Q/zoom/F11/F12` without double-firing |

### 2. Crash Recovery, GPU, and Display (`recovery`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-013` | `repose-desktopd` mid-session `SIGKILL` recovery | `A-PR` | `partial` | Sidecar respawns with new port and token, auth hook updates, SSE reconnects, `desktop:daemon-restarted` reaches main and popout windows |
| `DF-014` | `repose-desktopd` crash rate-limit cap | `B-Nightly` | `partial` | 4th crash within 60s stops respawn loop and emits `daemon_crash_fatal` diagnostic |
| `DF-015` | Renderer `render-process-gone` reload and cap dialog | `B-Nightly` | `partial` | Crashes 1..3 reload; crash 4 within 60s stops auto-reload and opens recovery dialog |
| `DF-016` | Linux GPU crash fallback escalation | `D-Hardware` | `partial` | Pre-ready Wayland GPU crash relaunches X11/software; 2 mid-session crashes in 5m persist `gpuFallback: "software"` |
| `DF-017` | Minimize, hide, workspace switch, and OS sleep/unlock repaint | `D-Hardware` | `gap` | Non-blank frame painted within 250ms of restore/resume (`scheduleRepaint` + `CalculateNativeWinOcclusion` disabled) |
| `DF-018` | Stale `/tmp/repose-dd-<deadPid>-*.sock` cleanup | `A-PR` | `covered` | Dead-PID sockets unlinked at deferred init; live sibling sockets untouched |

### 3. Machine Lifecycle and Multi-Machine Fleet (`lifecycle`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-019` | Running -> Paused -> Wake roundtrip | `B-Nightly` | `partial` | Pause settles UI to `Paused`, clears `working` spinners; wake resumes threads and SSE without errors |
| `DF-020` | Running -> Frozen -> Thaw roundtrip | `B-Nightly` | `partial` | Frozen proxy calls fast-fail `409 machine_not_running`; thaw establishes fresh SSH tunnel; groups and drafts survive |
| `DF-021` | Post-freeze return after 1h / 6h / 24h | `C-Soak` | `gap` | Guest clock steps, stale ControlMaster purged, persisted attachments load from `~/.local/state/repose/workspace-attachments` |
| `DF-022` | Running -> Stopped -> Start roundtrip | `B-Nightly` | `partial` | Stopped machine drops from `queried_machines`, custom group keys stay intact, start restores services |
| `DF-023` | Transitional and error machine state labels | `A-PR` | `partial` | `creating`/`building`/`starting`/`stopping`/`restoring`/`destroying`/`error` render exact labels; never mislabelled `Starting` |
| `DF-024` | Create cloud machine via `NewMachineModal` | `B-Nightly` | `partial` | Repo pagination (>100), slug auto-suggestion, clone on start, Enter blocked during boot |
| `DF-025` | Multi-machine fleet simultaneous switching | `B-Nightly` | `gap` | `dogfood-a` running + `dogfood-b` paused/frozen/stopped; `Cmd/Ctrl+1..4` switches with zero cross-machine state bleed |
| `DF-026` | Solo plan memory cap freeze-on-swap | `B-Nightly` | `partial` | Starting/waking beyond 8 GB prompts swap-freeze of running machine and completes start |
| `DF-027` | Passive poll and focus restore non-wake guarantee | `A-PR` | `partial` | Window focus, reload, and background polls never call `/wake` or `/start` on resting machines |
| `DF-028` | Machine restart (`stop -> start`) via `ConfirmDialog` | `B-Nightly` | `gap` | Confirmation required, `waitForOp` tracks stop and start, workspace reconnects after boot |

### 4. Transport, SSH Tunnels, and Network Faults (`transport`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-029` | Cold SSH fallback to `api.repose.run` and warm SSH upgrade | `B-Nightly` | `partial` | Requests succeed via cloud proxy before SSH finishes, then route over warm Unix socket with lower latency |
| `DF-030` | Dead/blackhole SSH ControlMaster recovery | `B-Nightly` | `partial` | Timeout invalidates tunnel, applies `[1m, 5m, 15m]` backoff, falls back to cloud proxy without wedging IPC |
| `DF-031` | Idle SSH workspace tunnel reaper | `C-Soak` | `partial` | Idle tunnel reaped at `10m` (`45s` no auto-forward) when `activeSSE == 0 && activePTY == 0`; active streams spared; next call re-dials |
| `DF-032` | Guest `repose-workspace` hot-restart (`daemon.restarting`) | `B-Nightly` | `partial` | Stream reconnects after daemon restart with zero dropped messages or stuck spinners |
| `DF-033` | Offline -> Online network recovery | `B-Nightly` | `partial` | SSE reconnects with bounded backoff, `waitForOp` survives transient errors, zero request storm on reconnect |
| `DF-034` | OIDC `401` refresh and `REPOSE_TOKEN` dual-auth split | `B-Nightly` | `partial` | `KeepTokenFresh` refreshes OIDC; `/workspace-state` succeeds with OIDC even when `REPOSE_TOKEN` is exported |
| `DF-035` | Cross-device `409` `workspace-state` conflict (Desktop + Web) | `B-Nightly` | `partial` | `threeWayMergeWorkspaceState` preserves remote deletes, local moves, and newest timestamps; retries PUT to revision convergence |
| `DF-036` | Slow SSE subscriber `resync.required` recovery | `A-PR` | `partial` | Dropping frames past 128-entry buffer emits `resync.required` without blocking sibling subscribers |

### 5. Previews and Port Forwarding (`previews`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-037` | Localhost Preview iframe with `X-Frame-Options: DENY` and `frame-ancestors 'none'` | `A-PR` | `partial` | Headers stripped on loopback `subFrame` in `mainWindow`; external HTTPS subframes keep original headers |
| `DF-038` | Multi-machine port collision (`NATIVE-1`) remapping | `B-Nightly` | `gap` | Both machines bind `:3000`; second remaps to `:3001` (`remapped: true`); Preview renders second machine's `:3001` body |
| `DF-039` | Stale `stateSnapshot.tunnels` refresh in `resolvePreview` | `B-Nightly` | `gap` | Opening Preview after collision/remap refreshes tunnel map before constructing localhost URL |
| `DF-040` | Non-HTTP port exclusion and port `1355` pin | `A-PR` | `partial` | Ports `5432`, `3306`, `6379`, `27017`, `5672`, `9227` never appear as web Preview defaults; port `1355` never remapped |
| `DF-041` | Preview path/query/hash routing and unsafe-path block | `A-PR` | `partial` | Relative paths, queries, and hashes append without duplicate slashes; `//evil.com` and `javascript:` stripped to origin root |
| `DF-042` | Preview auto-reload on HTTP readiness and PID restart | `A-PR` | `partial` | Transition `http_ok: false -> true` or PID change reloads iframe out of stale `502` |
| `DF-043` | Preview screenshot capture to composer | `B-Nightly` | `gap` | `POST /preview/screenshot` persists PNG in `AttachmentStore` and attaches thumbnail in composer |
| `DF-044` | Per-machine auto-forward toggle OFF/ON | `B-Nightly` | `partial` | Disabling tears down forward listeners and hides forwards; re-enabling restores localhost tunnels |

### 6. Browser Inspector and Chrome Bridge (`browser`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-045` | Embedded VNC/RFB viewer stream and input | `B-Nightly` | `gap` | Lazy `@novnc/novnc` chunk loads, connects `ws://.../browser/rfb`, paints canvas, delivers pointer/key events |
| `DF-046` | Pop-out internal browser window lifecycle | `A-PR` | `gap` | `Cmd/Ctrl+T` opens popout, second invoke focuses existing window, survives `desktop:daemon-restarted`, releases map entry on close |
| `DF-047` | Chrome Bridge state machine and optimistic switch | `A-PR` | `partial` | Switch flips within `50ms` (`starting`); reconciles `waiting_chrome_approval`, `active`, `error`, and `inactive` |
| `DF-048` | Chrome Bridge live allowlist editing and `409 bridge_held` | `B-Nightly` | `partial` | Normalizes hosts (`https://GitHub.com:443/x` -> `github.com`, `*.vercel.app`); live add/remove persists; duplicate start returns `409` |
| `DF-049` | Chrome Bridge disconnect and reconnect recovery | `D-Hardware` | `gap` | Closing laptop Chrome or pausing machine transitions bridge to `inactive`/`error` and recovers on re-enable |
| `DF-050` | Browser tabs control and screenshot capture | `B-Nightly` | `gap` | Lists/mutates tabs and captures browser screenshot via `POST /browser/screenshot` |

### 7. Machine Inspector, Governance, and Approvals (`machine`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-051` | Machine Overview chrome, keep-awake, and local editors | `A-PR` | `partial` | Single 48px header, zero `.ws-dot-ok`, keep-awake persists, editor launch (`code`/`cursor`/`zed`) resolves host and dir |
| `DF-052` | Lent laptop ports (reverse tunnels) and denied port guard | `A-PR` | `partial` | Add/remove `5037`, `11434`, and custom mapped ports; denied system/reserved port returns `403 port_denied` |
| `DF-053` | Pending Approvals (`connector_grant`, `secret`, `tool_exec`) | `A-PR` | `partial` | Grant scope/duration works, secret posts base64 and never logs plaintext, `allow_once`/`allow_session`/`deny` settle card |
| `DF-054` | Interactive `QuestionCard` and `Alt+Y`/`Alt+N` focus guard | `A-PR` | `partial` | Multi-question selection, free-text, draft retention, and `Alt+Y`/`Alt+N` suppressed while typing in approval/question inputs |
| `DF-055` | Stale `409`/`404`/`410` closed-approval cleanup | `A-PR` | `partial` | Answering an approval settled elsewhere removes card with zero stuck spinner or permanent error banner |
| `DF-056` | Connectors list, grant, and revoke `ConfirmDialog` | `B-Nightly` | `partial` | Lists connectors, grants narrow scope, revokes through shared `ConfirmDialog` |
| `DF-057` | MCP Setup add, edit, toggle, remove, and secret guard | `A-PR` | `partial` | Supports URL and command servers with `${SECRET}`, rejects raw secrets, persists toggle and delete |
| `DF-058` | Automations schedules, filters, and webhooks | `B-Nightly` | `gap` | Create/toggle/fire/delete schedules, filter `all`/`failing`/`active`/`paused`, display webhook routes and run logs |
| `DF-059` | Snapshots create, restore, and delete | `B-Nightly` | `partial` | Manual snapshot appears in list; restore and delete require `ConfirmDialog` |
| `DF-060` | Machine preferences and away notifications | `B-Nightly` | `gap` | `PATCH /preferences` and `notify_when_away` persist across reload |

### 8. Threads, Composer, Streaming, and Agent Workflows (`threads`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-061` | Core thread lifecycle and streaming controls | `A-PR` | `gap` | Create thread, stream tokens and `WorkLogFold`, double-Esc cancel, regenerate title, pin, settle, delete |
| `DF-062` | Narrow tiled desktop window (`380px`/`500px`/`767px`) Enter-to-send | `A-PR` | `partial` | Fine pointer submits on `Enter` and wraps on `Shift+Enter` at 380px, 500px, and 767px widths |
| `DF-063` | Composer `@file`, `/slash`, `$skill`, model/effort, and access pickers | `A-PR` | `partial` | Autocomplete inserts/removes tokens; `Ctrl+Shift+E` cycles effort; `YOLO`/`Ask`/`Plan` persists per thread |
| `DF-064` | Queue follow-ups, steer strategy, and `Alt+ArrowUp` recall | `A-PR` | `gap` | Follow-up queues while working, switches steer/queue mode, `Alt+ArrowUp` recalls latest queued item into empty composer |
| `DF-065` | Thread `!cmd` shell execution and `/aside` side-questions | `B-Nightly` | `partial` | `!cmd` streams shell output inline; `/aside` opens `AsideCard` during active agent turn without interrupting stream |
| `DF-066` | Checkpoints, diff, `RewindDialog`, rerun, compact, and fork | `B-Nightly` | `partial` | Lists checkpoints, previews diff, rewinds state, reruns turn, compacts context, forks into independent thread |
| `DF-067` | Attachments upload parity (drag-drop, paste, picker) and lightbox | `A-PR` | `partial` | Multipart `FormData` uploads via Chromium fetch, renders optimistic thumb then persisted `att-*`, supports cancel/retry and lightbox |
| `DF-068` | Hostile attachment defenses | `A-PR` | `partial` | Rejects `.pem`/keys/`.env`/PEM body, blocks SVG as raster, rejects `>50 MiB`, `>8` files, corrupt PNG, and path-traversal URLs |
| `DF-069` | Agent Relay inline disclosures and jump-to-thread | `A-PR` | `partial` | `PeerDisclosure` starts collapsed, shows live SSE delivery state for `agent_send`/`@all`, jumps to peer thread |
| `DF-070` | Find-in-Thread (`Cmd/Ctrl+F`), font scaling, and thinking toggle | `A-PR` | `gap` | Highlights matches in active thread; `Cmd/Ctrl+Shift+=/−/0` clamps font 12..22px; `always_expand_thinking` persists |

### 9. Grouping, Sidebar, and Cross-Device State Sync (`sidebar`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-071` | Custom groups create, rename, pin, collapse, reorder, and delete | `A-PR` | `partial` | Creation order stays stable; drag and menu reorder persist across reload; exclusive thread membership enforced |
| `DF-072` | Group `+` new thread creation and `opt-thr-*` migration | `A-PR` | `partial` | New draft thread assigns to target group; real thread ID replaces optimistic key in one state update |
| `DF-073` | Rail modes, sort modes, working shelf, and unread dots | `A-PR` | `partial` | `machine`/`groups`/`recent` modes and `updated_at`/`created_at` sort work; visiting thread clears `completed_unseen_at` dot |
| `DF-074` | Stopped and frozen machine group non-wipe guarantee | `A-PR` | `partial` | Unqueried stopped/frozen machines preserve all custom group memberships while deleted threads on awake machines still prune |
| `DF-075` | Sidebar group scale limits and 128 KiB sync ceiling | `B-Nightly` | `partial` | Enforces `MAX_GROUPS = 40`, `MAX_MEMBERS_PER_GROUP = 100`, `MAX_VISITED_ENTRIES = 500`, and `<= 128 KiB` serialized PUT |

### 10. File Viewer, Markdown Parity, and Diff Inspector (`files`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-076` | Markdown parity across Chat and File Preview | `A-PR` | `partial` | Frontmatter, headings TOC, alerts, carousels, task lists, `#L10-L25` links, guest images, Mermaid/Pele + `DiagramLightbox` |
| `DF-077` | Structured CSV/TSV and JSON/JSONL viewers | `A-PR` | `partial` | RFC-4180 CSV with quoted newlines and 2000-row cap; JSON/JSONL tree `<= 250 KiB`, raw fallback above cap, syntax error banner |
| `DF-078` | Media, PDF magic-header, and opaque-origin HTML sandbox | `A-PR` | `partial` | Raster/SVG/audio/video render; PDF checks `%PDF-` magic bytes before `blob:` iframe; HTML opens in opaque sandbox |
| `DF-079` | Non-git `/tmp` viewing and denied system-path breadcrumbs | `A-PR` | `partial` | `/tmp` files open and render; `/etc`/`/proc`/`/run` return 403 with zero clickable parent escape crumbs |
| `DF-080` | Rapid 10x guest image overwrite revalidation | `B-Nightly` | `partial` | `If-None-Match` handles `304` vs `200`, normalizes `fs-`/`raw-` ETags, deduplicates concurrent fetches, blocks aborted worktree writes |
| `DF-081` | Diff Inspector and Git Ship workflow | `B-Nightly` | `gap` | Lists dirty files, renders diff, stages/commits, switches branch, creates worktree, opens ship controls |

### 11. Terminal PTY (`terminal`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-082` | Terminal PTY attach, I/O, and resize | `A-PR` | `gap` | Connects `ws://.../ws/v1/pty`, echoes commands, renders ANSI colors, updates `cols`/`rows` on panel resize |
| `DF-083` | Multi-window tmux management and PTY reconnect | `B-Nightly` | `gap` | Create/switch/delete windows; PTY re-attaches after network drop or sidecar restart without losing shell session |
| `DF-084` | Terminal focus keyboard shortcut isolation | `A-PR` | `gap` | `Escape`, `Ctrl+B`, `Ctrl+D`, `Ctrl+N`, and `[` pass through to PTY while `.xterm` holds focus |

### 12. OTA Updater (`ota`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-085` | Valid ECDSA P-256 portable Linux OTA lifecycle | `B-Nightly` | `partial` | Verifies signature and SHA-256, extracts archive, swaps `current`/`previous` symlinks, clears latch 10s after `workspace_ready` |
| `DF-086` | Hostile OTA manifest and archive rejection | `A-PR` | `covered` | Rejects bad signature, tampered fields, downgrade `seq`, `halt: true`, untrusted host, `>256 MiB`, and tar traversal/symlink escape |
| `DF-087` | Crash-loop auto-rollback via boot health latch | `B-Nightly` | `covered` | 2 failed startups flip `current -> previous` and record `otaSkippedVersion` to block re-installing broken build |
| `DF-088` | OTA channel switch and offline check error handling | `A-PR` | `partial` | `stable` <-> `nightly` persists in `runtime-prefs.json`; offline check transitions to `error` without crashing main process |
| `DF-089` | Package-manager read-only mode and macOS Squirrel feed | `D-Hardware` | `covered` | `pacman`/`apt`/`rpm`/`homebrew` show upgrade command without writing system dirs; signed macOS serves 1-shot loopback feed |

### 13. Visual, Theme, Responsive, and Accessibility (`visual`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-090` | Light and Dark 1x visual audit at `1440x900` and `390x844` | `A-PR` | `partial` | `workspaceVisualAudit` passes WCAG AA contrast and surface separation in Electron dark and light modes |
| `DF-091` | Monochrome Workspace UI guardrails | `A-PR` | `covered` | `ui-guardrails.test.ts` passes with zero new raw colors, zero decorative green/purple, zero `.ws-dot-ok`, shared dialogs |
| `DF-092` | Keyboard-only navigation and `Cmd/Ctrl+K` Command Palette | `A-PR` | `gap` | Palette executes previews, bridge toggle, popout, auto-forward, and editors; `Alt+Down/Up`, `Alt+Shift+N`, and `Esc` unwind overlays |
| `DF-093` | Mobile `390x844` nav, sheets, and shallow-router history | `A-PR` | `partial` | Back closes file viewer, inspector subviews, and sheets before exiting Workspace inside Electron |

### 14. Multi-Hour Continuous Soak, Accumulation, and Load Stress (`soak`)

| ID | Title | Tier | Coverage | Key Invariants |
| --- | --- | --- | --- | --- |
| `DF-094` | 4h / 12h / 24h Electron + sidecar resource endurance soak | `C-Soak` | `partial` | RSS drift `<= +25%`, post-GC V8 heap `<= +30%`, goroutines `<= +15`, open FDs `<= +20`, zero unhandled rejections or crashes |
| `DF-095` | 50-reload IPC `MessagePort` and interval hygiene loop | `C-Soak` | `partial` | Active IPC ports remain 1 per window; `portControllers` drains to 0; idle poll rate stays constant across 50 reloads |
| `DF-096` | 200-image blob URL and LRU cache eviction soak | `C-Soak` | `partial` | `fsBlobCache`, `hostedImagePreviewCache`, `workspaceThreadCache`, `ComposerBar`, and `DiagramLightbox` revoke every evicted `blob:` URL |
| `DF-097` | Guest attachment 512 MiB cap and 30d sweep soak | `C-Soak` | `partial` | Cap evicts oldest unreferenced first, then oldest referenced, spares 1h grace window, deletes stale `.tmp-att-*` files |
| `DF-098` | Heavy scale stress (100+ turns, 50+ screenshots, 30+ groups, 100+ threads) | `C-Soak` | `gap` | Smooth scroll, Find-in-Thread `< 100ms`, sidebar group switch `< 50ms`, `workspace-state` stays `< 128 KiB` |
| `DF-099` | Concurrent multi-machine stream, rapid switch, and mutation storm | `C-Soak` | `gap` | Simultaneous streams across `dogfood-a` + `dogfood-b` with rapid `A->B->C->A`, upload, message, `!cmd`, `/aside`, queue, steer, rewind, and fork |
| `DF-100` | End-to-end latency and request-storm budget gate | `A-PR` | `partial` | Meets every hard gate in the Latency and Request-Storm table above |

## Multi-Hour Continuous Soak Profile (`soak.mjs`)

Three run profiles share one driver (`--duration 4h|12h|24h`, `--mode stub|cloud`):

| Cadence | Action Executed | Assertions Checked |
| --- | --- | --- |
| Every 1 min | Cycle threads across active machines, send `!cmd` or demo/cloud message, open Markdown + CSV + image in `FileInspector`, toggle Preview and Machine tabs | Thread switch `<= 250ms`, zero console errors, zero broken `<img>` (`naturalWidth > 0`) |
| Every 5 min | Sample telemetry: `/proc` RSS breakdown (`main`, `renderer`, `gpu`, `desktopd`), V8 `performance.memory` / CDP `Runtime.getHeapUsage`, Go goroutines + open FDs, `fsBlobCache` stats, `repose-dd-*.sock` and `wsSockDir` socket counts, IPC v2 20-call p95 | Appends JSONL metric row; fails fast if 3 consecutive samples breach RSS/FD/goroutine/IPC ceilings |
| Every 15 min | Upload 2 PNGs, overwrite guest image 5x (`If-None-Match` check), run `/aside`, queue + `Alt+Up` recall, create/rename/reorder/delete scratch group, trigger `PUT /workspace-state` (plus simulated `409` conflict in cloud/demo) | Zero unrevoked `blob:` drift, `workspace-state` revision monotonic, zero group corruption |
| Every 30 min | Trigger 5x renderer reloads (`Cmd/Ctrl+R`) and 1x popout browser open/close; let one idle machine hit `wsTunnelIdleTTL` (`10m` / `45s`) | Active `MessagePort` count stays 1, idle poll rate unchanged, reaped tunnel re-dials on next read |
| Every 60 min (cloud) | Pause `dogfood-b` for 2m then wake; every 3rd hour freeze `dogfood-b` for 15m (and 1h/6h windows on 12h/24h runs) then thaw; every 4th hour `SIGKILL` `repose-desktopd` once | Fast-fail `409` while frozen, zero group wipe on `dogfood-b`, clean token/SSE/PTY rebind after sidecar respawn |

### Failure Artifact Bundle

On any invariant violation, crash, or threshold breach, the harness writes `<artifact-dir>/soak-failure-<timestamp>/`:
1. `metrics.jsonl` and `summary.json` (full 5-minute time series and breach delta).
2. `console.log` and `network-errors.jsonl` (last 500 renderer console lines, CSP violations, failed HTTP/IPC calls).
3. `desktop.log` (sanitized Electron main `DiagLogger` plus `repose-desktopd` stderr tail).
4. `screenshots/` (`1440x900` 1x viewport captures of main and popout windows).
5. `heap-meta.json` (process tree `/proc/<pid>/status`, open FD listing, socket directory listing).

## Smurf / Dogfood Account Provisioning Spec

Dedicated cloud dogfood testing requires an isolated account that never touches the owner's credentials, machines, or personal `HOME`.

### Account and Plan

| Field | Specification |
| --- | --- |
| Account identity | 1 dedicated Smurf email (for example `dogfood-ci@repose.run` or dedicated GitHub test identity) |
| Plan tier | **Plus ($55/month, 16 GB running RAM, 250 GB disk, 2 TB egress)** for simultaneous dual-`large` or 3-machine runs; **Solo ($29/month, 8 GB running RAM, 100 GB disk, 1 TB egress)** suffices when running two `small` (4 GB) machines plus freeze-on-swap testing (`DF-026`) |
| Auth credential | OIDC login via `repose login` inside the isolated profile (`REPOSE_TOKEN` alone returns `403` on `/v1/me/workspace-state`) |
| Optional secondary check | Second Playwright browser context logged into `app.repose.run` under the same Smurf account for live cross-device `409` sync tests (`DF-035`) |

### Cloud Machines and Seeded Fixtures

Provision 2 cloud machines under the Smurf account:

1. **`dogfood-a`** (`small` 4 GB, stays `running` with `keep_awake: true` during suite):
   - Sample git repo (`~/dogfood-fixture`) with clean + dirty files, Markdown kitchen-sink doc (alerts, carousels, Mermaid/Pele diagrams, relative PNGs), CSV (2500 rows), JSON (>300 KiB and small valid/invalid), SVG, PDF, HTML, and a mutable `~/dogfood-fixture/live-chart.png`.
   - Listening servers: HTTP server on `:3000` returning `X-Frame-Options: DENY`, `CSP: frame-ancestors 'none'`, and machine marker `dogfood-a:3000`; secondary HTTP server on `:4173`; TCP dummy listener on `:5432` (verifies DB port exclusion).
   - Pre-seeded state: 10 threads (including 1 heavy 100-turn fixture with 50 inline screenshots), 5 custom groups, and 1 persistent attachment under `~/.local/state/repose/workspace-attachments`.
2. **`dogfood-b`** (`small` 4 GB, cycled through `running`, `paused`, `frozen`, and `stopped` by tests):
   - Same fixture repo plus colliding HTTP server on `:3000` returning machine marker `dogfood-b:3000` (proves `NATIVE-1` auto-remap to `:3001`).
   - Pre-seeded state: 5 threads assigned into shared custom groups (verifies stopped/frozen non-wipe guarantee `DF-074`).

### Isolated VM Profile Layout (Zero Contamination)

Every cloud E2E or soak command runs inside an isolated profile directory on the test machine so it never reads or overwrites `/home/dev/.config/repose`, `/home/dev/.ssh/repose`, or personal Electron `userData`:

```bash
export DOGFOOD_HOME="/home/dev/.local/state/repose-dogfood-profile"
export HOME="$DOGFOOD_HOME"
export XDG_CONFIG_HOME="$DOGFOOD_HOME/.config"
export XDG_DATA_HOME="$DOGFOOD_HOME/.local/share"
export XDG_STATE_HOME="$DOGFOOD_HOME/.local/state"
export XDG_CACHE_HOME="$DOGFOOD_HOME/.cache"
export REPOSE_DESKTOP_ALLOW_MULTIPLE=1
```

One-time setup by the owner:
1. Provision the Smurf account (Solo or Plus) and create `dogfood-a` and `dogfood-b`.
2. Run `HOME=$DOGFOOD_HOME repose login` once to store the Smurf OIDC session inside `$DOGFOOD_HOME/.config/repose`.
3. Run the fixture seed script on `dogfood-a` and `dogfood-b`, then trigger `npm --prefix apps/desktop run dogfood -- --mode cloud` or `node apps/desktop/tests/e2e/soak.mjs --mode cloud --duration 4h`.
