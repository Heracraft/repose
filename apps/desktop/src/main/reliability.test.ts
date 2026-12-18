import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import { DiagLogger, formatDiagnosticInfo, sanitizeLogText } from './diagLog';
import { reapStaleDaemonSockets, SidecarManager } from './sidecar';
import { resolveTrayIconSpec } from './tray';
import {
	DISABLED_CHROMIUM_FEATURES,
	MidSessionGpuCrashTracker,
	ReloadRateLimiter
} from './windowRecovery';
import { clampWindowBounds, readWindowState, writeWindowState } from './windowState';

describe('Brand icon & adaptive tray assets', () => {
	const assetsDir = path.resolve(__dirname, '../../assets');

	it('generates clean obsidian app-icon.svg with no prefers-color-scheme media query', () => {
		const svg = fs.readFileSync(path.join(assetsDir, 'app-icon.svg'), 'utf8');
		expect(svg).not.toContain('prefers-color-scheme');
		expect(svg).toContain('#141413');
		expect(svg).toContain('#2a2a28');
		expect(svg).toContain('#f3f3f1');
		expect(svg).toContain('#8aa4d8');
		expect(svg).toContain('M42.7 53.3A23 23 0 1 1 53.3 42.7');
		expect(svg).toContain('M60.6 50.3A21 21 0 1 1 50.3 60.6');
	});

	it('generates valid .icns container with all 7 PNG chunks and all hicolor + tray PNGs', () => {
		const icns = fs.readFileSync(path.join(assetsDir, 'icon.icns'));
		expect(icns.toString('ascii', 0, 4)).toBe('icns');
		expect(icns.readUInt32BE(4)).toBe(icns.length);

		const chunkTypes: string[] = [];
		let off = 8;
		while (off + 8 <= icns.length) {
			const type = icns.toString('ascii', off, off + 4);
			const len = icns.readUInt32BE(off + 4);
			expect(len).toBeGreaterThan(16);
			// Verify PNG signature inside each chunk.
			expect(icns.subarray(off + 8, off + 12).equals(Buffer.from([0x89, 0x50, 0x4e, 0x47]))).toBe(
				true
			);
			chunkTypes.push(type);
			off += len;
		}
		expect(chunkTypes).toEqual(['icp4', 'icp5', 'icp6', 'ic07', 'ic08', 'ic09', 'ic10']);

		const pngSig = Buffer.from([0x89, 0x50, 0x4e, 0x47]);
		for (const rel of [
			'icon.png',
			'trayTemplate.png',
			'trayTemplate@2x.png',
			'tray-light.png',
			'tray-light@2x.png',
			'tray-dark.png',
			'tray-dark@2x.png',
			'icons/hicolor/16x16/apps/repose-desktop.png',
			'icons/hicolor/24x24/apps/repose-desktop.png',
			'icons/hicolor/32x32/apps/repose-desktop.png',
			'icons/hicolor/48x48/apps/repose-desktop.png',
			'icons/hicolor/64x64/apps/repose-desktop.png',
			'icons/hicolor/128x128/apps/repose-desktop.png',
			'icons/hicolor/256x256/apps/repose-desktop.png',
			'icons/hicolor/512x512/apps/repose-desktop.png'
		]) {
			const buf = fs.readFileSync(path.join(assetsDir, rel));
			expect(buf.subarray(0, 4).equals(pngSig), `${rel} should be a PNG`).toBe(true);
		}
		expect(
			fs.existsSync(path.join(assetsDir, 'icons/hicolor/scalable/apps/repose-desktop.svg'))
		).toBe(true);
	});

	it('resolves adaptive tray icons per platform and dark/light panel theme', () => {
		const mac = resolveTrayIconSpec(assetsDir, 'darwin', true);
		expect(mac.path).toBe(path.join(assetsDir, 'trayTemplate.png'));
		expect(mac.isTemplate).toBe(true);

		const linuxDarkPanel = resolveTrayIconSpec(assetsDir, 'linux', true);
		expect(linuxDarkPanel.path).toBe(path.join(assetsDir, 'tray-light.png'));
		expect(linuxDarkPanel.isTemplate).toBe(false);

		const linuxLightPanel = resolveTrayIconSpec(assetsDir, 'linux', false);
		expect(linuxLightPanel.path).toBe(path.join(assetsDir, 'tray-dark.png'));
		expect(linuxLightPanel.isTemplate).toBe(false);
	});
});

describe('windowState persistence & workArea clamping', () => {
	it('clamps off-screen monitors and oversized dimensions back into visible workArea', () => {
		const workArea = { x: 0, y: 28, width: 1920, height: 1052 };
		const defaults = { width: 1440, height: 900, minWidth: 380, minHeight: 540 };

		// Window saved on a disconnected right-hand monitor at x=2500.
		const clampedRight = clampWindowBounds(
			{ x: 2500, y: 100, width: 1200, height: 800, maximized: false },
			workArea,
			defaults
		);
		expect(clampedRight.x).toBe(720); // 1920 - 1200
		expect(clampedRight.y).toBe(100);
		expect(clampedRight.width).toBe(1200);
		expect(clampedRight.height).toBe(800);

		// Window saved way above/left and larger than the laptop screen.
		const clampedSmallScreen = clampWindowBounds(
			{ x: -900, y: -200, width: 2560, height: 1440, maximized: true },
			{ x: 0, y: 0, width: 1280, height: 720 },
			defaults
		);
		expect(clampedSmallScreen).toEqual({
			x: 0,
			y: 0,
			width: 1280,
			height: 720,
			maximized: true
		});

		// Tiny corrupted dimensions respect minWidth/minHeight.
		const clampedMin = clampWindowBounds(
			{ x: 50, y: 50, width: 100, height: 100 },
			workArea,
			defaults
		);
		expect(clampedMin.width).toBe(380);
		expect(clampedMin.height).toBe(540);
	});

	it('round-trips window-state.json atomically', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-winstate-'));
		try {
			writeWindowState({ x: 120, y: 80, width: 1300, height: 820, maximized: true }, tmp);
			expect(readWindowState(tmp)).toEqual({
				x: 120,
				y: 80,
				width: 1300,
				height: 820,
				maximized: true
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('DiagLogger rotation & privacy redaction', () => {
	it('redacts tokens, secrets, JWTs, and emails from log text', () => {
		const sanitized = sanitizeLogText(
			'Authorization Bearer abc123.def456 user alice@example.com key ghp_1234567890abcdef token=supersecret'
		);
		expect(sanitized).not.toContain('abc123');
		expect(sanitized).not.toContain('alice@example.com');
		expect(sanitized).not.toContain('ghp_1234567890');
		expect(sanitized).not.toContain('supersecret');
		expect(sanitized).toContain('[REDACTED]');
	});

	it('rotates at maxBytes into desktop.log.1 keeping at most 2 files', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-diaglog-'));
		try {
			const logPath = path.join(tmp, 'desktop.log');
			const logger = new DiagLogger(logPath, 256);
			for (let i = 0; i < 20; i += 1) {
				logger.log('heartbeat', { seq: i, status: 'ok', detail: '0123456789abcdef' });
			}
			expect(fs.existsSync(logPath)).toBe(true);
			expect(fs.existsSync(`${logPath}.1`)).toBe(true);
			expect(fs.readdirSync(tmp).sort()).toEqual(['desktop.log', 'desktop.log.1']);
			expect(fs.statSync(logPath).size).toBeLessThanOrEqual(256);

			const summary = formatDiagnosticInfo({
				appVersion: '0.1.0',
				electronVersion: '35.0.0',
				chromeVersion: '134.0.0',
				nodeVersion: '22.0.0',
				platform: 'linux',
				arch: 'x64',
				osRelease: '6.12.0',
				gpuMode: 'x11',
				daemonMode: 'demo',
				daemonVersion: '0.1.0',
				installMode: 'portable',
				updateChannel: 'stable',
				updatePhase: 'up-to-date',
				recentLogLines: logger.readRecentLines(5)
			});
			expect(summary).toContain('Repose Desktop 0.1.0');
			expect(summary).toContain('Recent log:');
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('SidecarManager crash supervisor & stale socket reaper', () => {
	it('reaps stale repose-dd-<deadPid>-*.sock files without touching live PIDs or other files', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-reap-'));
		try {
			fs.writeFileSync(path.join(tmp, 'repose-dd-999991-deadbeef.sock'), '');
			fs.writeFileSync(path.join(tmp, 'repose-dd-888882-cafebabe.sock'), '');
			fs.writeFileSync(path.join(tmp, 'unrelated.sock'), '');

			const removed = reapStaleDaemonSockets(tmp, (pid) => pid === 888882);
			expect(removed).toBe(1);
			expect(fs.existsSync(path.join(tmp, 'repose-dd-999991-deadbeef.sock'))).toBe(false);
			expect(fs.existsSync(path.join(tmp, 'repose-dd-888882-cafebabe.sock'))).toBe(true);
			expect(fs.existsSync(path.join(tmp, 'unrelated.sock'))).toBe(true);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('auto-restarts a crashed sidecar mid-session with fresh token and enforces max restarts cap', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-sidecar-sup-'));
		const counterFile = path.join(tmp, 'count.txt');
		const stubBin = path.join(tmp, 'fake-desktopd.mjs');
		fs.writeFileSync(
			stubBin,
			`#!/usr/bin/env node
import fs from 'node:fs';
import http from 'node:http';
const countFile = ${JSON.stringify(counterFile)};
const n = fs.existsSync(countFile) ? Number(fs.readFileSync(countFile, 'utf8')) + 1 : 1;
fs.writeFileSync(countFile, String(n));
const srv = http.createServer((req, res) => {
  res.writeHead(200, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify({ ok: true, generation: n }));
});
srv.listen(0, '127.0.0.1', () => {
  const port = srv.address().port;
  process.stdout.write(JSON.stringify({
    addr: '127.0.0.1:' + port,
    socket: '',
    token: 'tok-gen-' + n,
    pid: process.pid,
    version: '0.1.0-test',
    mode: 'demo'
  }) + '\\n');
});
setInterval(() => {}, 1000);
`,
			{ mode: 0o755 }
		);

		const mgr = new SidecarManager();
		try {
			const restartedEvents: Array<{ token: string; pid: number; attempt: number }> = [];
			const fatalEvents: Array<{ restartsInWindow: number }> = [];

			mgr.onRestarted((ep, meta) => {
				restartedEvents.push({ token: ep.token, pid: ep.pid, attempt: meta.attempt });
			});
			mgr.onCrashFatal((meta) => {
				fatalEvents.push({ restartsInWindow: meta.restartsInWindow });
			});

			const first = await mgr.start({
				binaryPath: stubBin,
				mode: 'demo',
				maxRestartsPerWindow: 2,
				restartWindowMs: 60_000,
				restartBaseBackoffMs: 25
			});
			expect(first.token).toBe('tok-gen-1');

			// Crash generation 1 -> supervisor should auto-restart to generation 2.
			process.kill(first.pid, 'SIGKILL');
			await new Promise<void>((resolve, reject) => {
				const deadline = Date.now() + 5000;
				const poll = () => {
					if (restartedEvents.length >= 1) return resolve();
					if (Date.now() > deadline) return reject(new Error('Timed out waiting for restart #1'));
					setTimeout(poll, 25);
				};
				poll();
			});
			expect(restartedEvents[0].token).toBe('tok-gen-2');
			expect(restartedEvents[0].attempt).toBe(1);
			expect(mgr.info.token).toBe('tok-gen-2');

			// Verify requests work seamlessly against generation 2.
			const res = await mgr.request('/desktop/v1/health');
			expect(res.status).toBe(200);
			expect(JSON.parse(res.bodyText).generation).toBe(2);

			// Crash generation 2 -> auto-restart to generation 3 (attempt 2 of 2).
			process.kill(restartedEvents[0].pid, 'SIGKILL');
			await new Promise<void>((resolve, reject) => {
				const deadline = Date.now() + 5000;
				const poll = () => {
					if (restartedEvents.length >= 2) return resolve();
					if (Date.now() > deadline) return reject(new Error('Timed out waiting for restart #2'));
					setTimeout(poll, 25);
				};
				poll();
			});
			expect(restartedEvents[1].token).toBe('tok-gen-3');

			// Crash generation 3 -> exceeds maxRestartsPerWindow (2) -> fires onCrashFatal!
			process.kill(restartedEvents[1].pid, 'SIGKILL');
			await new Promise<void>((resolve, reject) => {
				const deadline = Date.now() + 5000;
				const poll = () => {
					if (fatalEvents.length >= 1) return resolve();
					if (Date.now() > deadline) return reject(new Error('Timed out waiting for fatal event'));
					setTimeout(poll, 25);
				};
				poll();
			});
			expect(fatalEvents[0].restartsInWindow).toBe(2);
		} finally {
			await mgr.stop();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('settles backoff sleep immediately when stop() is called during crash restart backoff', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-sidecar-stop-backoff-'));
		const stubBin = path.join(tmp, 'fake-desktopd.mjs');
		fs.writeFileSync(
			stubBin,
			`#!/usr/bin/env node
import http from 'node:http';
const srv = http.createServer((_req, res) => {
  res.writeHead(200, { 'Content-Type': 'application/json' });
  res.end('{"ok":true}');
});
srv.listen(0, '127.0.0.1', () => {
  const port = srv.address().port;
  process.stdout.write(JSON.stringify({
    addr: '127.0.0.1:' + port,
    socket: '',
    token: 'tok-backoff-1',
    pid: process.pid,
    version: '0.1.0-test',
    mode: 'demo'
  }) + '\\n');
});
setInterval(() => {}, 1000);
`,
			{ mode: 0o755 }
		);

		const mgr = new SidecarManager();
		try {
			const ep = await mgr.start({
				binaryPath: stubBin,
				mode: 'demo',
				maxRestartsPerWindow: 3,
				restartWindowMs: 60_000,
				restartBaseBackoffMs: 10_000 // Long backoff that would hang if stop() did not settle it.
			});

			process.kill(ep.pid, 'SIGKILL');
			// Wait briefly for exit handler to enter the 10s backoff sleep.
			await new Promise((r) => setTimeout(r, 80));

			const reqPromise = mgr.request('/desktop/v1/health');
			const startStop = Date.now();
			await mgr.stop();
			await expect(reqPromise).rejects.toThrow(/not started/i);
			expect(Date.now() - startStop).toBeLessThan(1000);
		} finally {
			await mgr.stop();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('does not fall through to HTTP when stop() rejects an in-flight IPC v2 request', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-sidecar-stop-ipc-'));
		const httpCountFile = path.join(tmp, 'http-count.txt');
		const stubBin = path.join(tmp, 'fake-desktopd-ipc.mjs');
		fs.writeFileSync(
			stubBin,
			`#!/usr/bin/env node
import fs from 'node:fs';
import http from 'node:http';
const countFile = ${JSON.stringify(httpCountFile)};
fs.writeFileSync(countFile, '0');
let httpCount = 0;
const srv = http.createServer((_req, res) => {
  httpCount += 1;
  fs.writeFileSync(countFile, String(httpCount));
  res.writeHead(200, { 'Content-Type': 'application/json' });
  res.end('{"ok":true}');
});
srv.on('upgrade', (req, socket) => {
  if (req.url === '/desktop/v1/ipc') {
    socket.write(
      'HTTP/1.1 101 Switching Protocols\\r\\n' +
      'Upgrade: repose-ipc-v2\\r\\n' +
      'Connection: Upgrade\\r\\n\\r\\n'
    );
    // Deliberately hold all IPC frames open without replying so stop() aborts them in-flight.
    socket.resume();
    return;
  }
  socket.destroy();
});
srv.listen(0, '127.0.0.1', () => {
  const port = srv.address().port;
  process.stdout.write(JSON.stringify({
    addr: '127.0.0.1:' + port,
    socket: '',
    token: 'tok-ipc-stop',
    pid: process.pid,
    version: '0.1.0-test',
    mode: 'demo'
  }) + '\\n');
});
setInterval(() => {}, 1000);
`,
			{ mode: 0o755 }
		);

		const mgr = new SidecarManager();
		try {
			await mgr.start({ binaryPath: stubBin, mode: 'demo' });
			// Wait for the IPC v2 channel to finish upgrading.
			await new Promise<void>((resolve, reject) => {
				const deadline = Date.now() + 3000;
				const poll = () => {
					if ((mgr as unknown as { ipcReady: boolean }).ipcReady) return resolve();
					if (Date.now() > deadline) return reject(new Error('IPC channel did not become ready'));
					setTimeout(poll, 15);
				};
				poll();
			});

			const reqPromise = mgr.request('/desktop/v1/health', { timeoutMs: 180_000 });
			const reqAssertion = expect(reqPromise).rejects.toThrow('Sidecar stopped');
			await new Promise((r) => setTimeout(r, 30));

			const stopStart = Date.now();
			await mgr.stop();
			await reqAssertion;
			expect(Date.now() - stopStart).toBeLessThan(1000);
			expect(Number(fs.readFileSync(httpCountFile, 'utf8'))).toBe(0);
		} finally {
			await mgr.stop();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('Window blanking & crash recovery hardening', () => {
	it('disables native occlusion in a single disable-features switch and disables backgroundThrottling', () => {
		const features = DISABLED_CHROMIUM_FEATURES.split(',');
		expect(features).toContain('CalculateNativeWinOcclusion');
		expect(new Set(features).size).toBe(features.length);

		const indexSrc = fs.readFileSync(path.resolve(__dirname, 'index.ts'), 'utf8');
		const disableFeatureCalls = indexSrc.match(/appendSwitch\(\s*['"]disable-features['"]/g) ?? [];
		expect(disableFeatureCalls).toHaveLength(1);
		expect(indexSrc).toContain("appendSwitch('disable-features', DISABLED_CHROMIUM_FEATURES)");
		expect(indexSrc).not.toContain('backgroundThrottling: true');
		expect(indexSrc).not.toContain('setBackgroundThrottling(true)');
	});

	it('escalates mid-session GPU crashes on non-software Linux after 2 crashes in 5 minutes', () => {
		const tracker = new MidSessionGpuCrashTracker();
		const t0 = 1_000_000;

		// 1st crash repaints open windows.
		expect(
			tracker.recordCrash({ platform: 'linux', isSoftwareMode: false, nowMs: t0 })
		).toEqual({ action: 'repaint', crashesInWindow: 1 });

		// 2nd crash within 5m escalates to persistent software relaunch once.
		expect(
			tracker.recordCrash({ platform: 'linux', isSoftwareMode: false, nowMs: t0 + 60_000 })
		).toEqual({ action: 'relaunch-software', crashesInWindow: 2 });

		// Subsequent crash does not re-trigger relaunch (1-shot guard).
		expect(
			tracker.recordCrash({ platform: 'linux', isSoftwareMode: false, nowMs: t0 + 65_000 })
		).toEqual({ action: 'repaint', crashesInWindow: 3 });

		// Crashes more than 5 minutes apart reset the sliding window.
		const spaced = new MidSessionGpuCrashTracker();
		expect(
			spaced.recordCrash({ platform: 'linux', isSoftwareMode: false, nowMs: t0 })
		).toEqual({ action: 'repaint', crashesInWindow: 1 });
		expect(
			spaced.recordCrash({ platform: 'linux', isSoftwareMode: false, nowMs: t0 + 5 * 60_000 + 1 })
		).toEqual({ action: 'repaint', crashesInWindow: 1 });

		// Already in software mode -> never relaunches.
		const soft = new MidSessionGpuCrashTracker();
		expect(
			soft.recordCrash({ platform: 'linux', isSoftwareMode: true, nowMs: t0 })
		).toEqual({ action: 'repaint', crashesInWindow: 1 });
		expect(
			soft.recordCrash({ platform: 'linux', isSoftwareMode: true, nowMs: t0 + 10_000 })
		).toEqual({ action: 'repaint', crashesInWindow: 2 });

		// Non-Linux or headless -> repaints only.
		const mac = new MidSessionGpuCrashTracker();
		expect(
			mac.recordCrash({ platform: 'darwin', isSoftwareMode: false, nowMs: t0 })
		).toEqual({ action: 'repaint', crashesInWindow: 1 });
		expect(
			mac.recordCrash({ platform: 'darwin', isSoftwareMode: false, nowMs: t0 + 10_000 })
		).toEqual({ action: 'repaint', crashesInWindow: 2 });

		const headless = new MidSessionGpuCrashTracker();
		expect(
			headless.recordCrash({ platform: 'linux', isSoftwareMode: false, isHeadless: true, nowMs: t0 })
		).toEqual({ action: 'repaint', crashesInWindow: 1 });
		expect(
			headless.recordCrash({
				platform: 'linux',
				isSoftwareMode: false,
				isHeadless: true,
				nowMs: t0 + 10_000
			})
		).toEqual({ action: 'repaint', crashesInWindow: 2 });
	});

	it('rate-limits renderer crash reloads to 3 attempts within 60s and resets after window', () => {
		const limiter = new ReloadRateLimiter(3, 60_000);
		const t0 = 5_000_000;

		expect(limiter.tryConsume(t0)).toEqual({ allowed: true, attemptsInWindow: 1 });
		expect(limiter.tryConsume(t0 + 10_000)).toEqual({ allowed: true, attemptsInWindow: 2 });
		expect(limiter.tryConsume(t0 + 20_000)).toEqual({ allowed: true, attemptsInWindow: 3 });
		expect(limiter.tryConsume(t0 + 30_000)).toEqual({ allowed: false, attemptsInWindow: 3 });

		// Once the oldest timestamp ages past 60s, a slot opens again.
		expect(limiter.tryConsume(t0 + 60_001)).toEqual({ allowed: true, attemptsInWindow: 3 });
		expect(limiter.tryConsume(t0 + 60_002)).toEqual({ allowed: false, attemptsInWindow: 3 });

		// Once all timestamps age out, count resets to 1.
		expect(limiter.tryConsume(t0 + 130_000)).toEqual({ allowed: true, attemptsInWindow: 1 });

		// Explicit reset clears the window immediately (e.g. manual Reload button).
		expect(limiter.tryConsume(t0 + 131_000)).toEqual({ allowed: true, attemptsInWindow: 2 });
		expect(limiter.tryConsume(t0 + 132_000)).toEqual({ allowed: true, attemptsInWindow: 3 });
		expect(limiter.tryConsume(t0 + 133_000)).toEqual({ allowed: false, attemptsInWindow: 3 });
		limiter.reset();
		expect(limiter.tryConsume(t0 + 134_000)).toEqual({ allowed: true, attemptsInWindow: 1 });
	});

	it('passes bash syntax check on build-linux.sh and configures --disable-gpu-compositing for hybrid XWayland', () => {
		const scriptPath = path.resolve(__dirname, '../../scripts/build-linux.sh');
		execFileSync('bash', ['-n', scriptPath]);
		const src = fs.readFileSync(scriptPath, 'utf8');
		const wrapperMatch = src.match(
			/cat > "\$\{STAGE_DIR\}\/repose-desktop" <<'EOF'\n([\s\S]*?)\nEOF\n/
		);
		expect(wrapperMatch).not.toBeNull();
		execFileSync('bash', ['-n'], { input: wrapperMatch![1] });
		expect(wrapperMatch![1]).toContain('--enable-gpu-compositing|--disable-gpu-compositing');
		expect(wrapperMatch![1]).toContain('extra_flags+=(--disable-gpu-compositing)');
	});
});
