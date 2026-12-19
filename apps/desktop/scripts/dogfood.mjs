#!/usr/bin/env node
/**
 * Interactive Agent Dogfood Launcher for Repose Desktop.
 *
 * Launches the real Electron app + real repose-desktopd sidecar with:
 * - Isolated Chromium userData + isolated XDG_CONFIG_HOME (never collides with ~/.config/repose)
 * - Automatic Xvfb virtual display when $DISPLAY is unset on Linux
 * - Opt-in loopback CDP (--remote-debugging-port=<port>) for Playwright connectOverCDP
 * - Clean SIGINT/SIGTERM teardown leaving zero orphaned Electron/Xvfb/desktopd processes
 *
 * Usage:
 *   node apps/desktop/scripts/dogfood.mjs --mode <stub|cloud|local> \
 *     [--cdp-port 9233] [--profile <dir>] [--window-size 1440x900] \
 *     [--local-dir <dir>] [--api-url <url>]
 */
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { startFakeCloudServer } from '../tests/e2e/fakeCloudServer.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const desktopRoot = path.resolve(__dirname, '..');
const repoRoot = path.resolve(desktopRoot, '../..');
const electronBin = path.join(desktopRoot, 'node_modules/electron/dist/electron');
const daemonBin = path.join(desktopRoot, 'dist/bin/repose-desktopd');
const mainEntry = path.join(desktopRoot, 'dist/main/index.js');
const rendererIndex = path.join(desktopRoot, 'dist/renderer/index.html');

function parseArgs(argv) {
	const opts = {
		mode: 'stub',
		cdpPort: 9233,
		profile: '',
		windowSize: '1440x900',
		localDir: '',
		apiUrl: '',
		token: '',
		keepOpen: true
	};

	for (let i = 0; i < argv.length; i += 1) {
		const arg = argv[i];
		const next = () => {
			if (i + 1 >= argv.length) throw new Error(`Missing value for ${arg}`);
			i += 1;
			return argv[i];
		};
		if (arg === '--help' || arg === '-h') {
			printUsage();
			process.exit(0);
		} else if (arg === '--mode') {
			opts.mode = next();
		} else if (arg.startsWith('--mode=')) {
			opts.mode = arg.slice('--mode='.length);
		} else if (arg === '--cdp-port') {
			opts.cdpPort = Number(next());
		} else if (arg.startsWith('--cdp-port=')) {
			opts.cdpPort = Number(arg.slice('--cdp-port='.length));
		} else if (arg === '--profile') {
			opts.profile = next();
		} else if (arg.startsWith('--profile=')) {
			opts.profile = arg.slice('--profile='.length);
		} else if (arg === '--window-size') {
			opts.windowSize = next();
		} else if (arg.startsWith('--window-size=')) {
			opts.windowSize = arg.slice('--window-size='.length);
		} else if (arg === '--local-dir') {
			opts.localDir = next();
		} else if (arg.startsWith('--local-dir=')) {
			opts.localDir = arg.slice('--local-dir='.length);
		} else if (arg === '--api-url') {
			opts.apiUrl = next();
		} else if (arg.startsWith('--api-url=')) {
			opts.apiUrl = arg.slice('--api-url='.length);
		} else if (arg === '--token') {
			opts.token = next();
		} else if (arg.startsWith('--token=')) {
			opts.token = arg.slice('--token='.length);
		} else {
			throw new Error(`Unknown argument: ${arg}`);
		}
	}

	if (!['stub', 'cloud', 'local'].includes(opts.mode)) {
		throw new Error(`Invalid --mode "${opts.mode}". Expected stub, cloud, or local.`);
	}
	if (!Number.isInteger(opts.cdpPort) || opts.cdpPort < 1024 || opts.cdpPort > 65535) {
		throw new Error(`Invalid --cdp-port "${opts.cdpPort}". Expected integer 1024-65535.`);
	}
	const sizeMatch = /^(\d+)x(\d+)$/i.exec(opts.windowSize);
	if (!sizeMatch) {
		throw new Error(`Invalid --window-size "${opts.windowSize}". Expected WxH (e.g. 1440x900).`);
	}
	opts.width = Number(sizeMatch[1]);
	opts.height = Number(sizeMatch[2]);
	return opts;
}

function printUsage() {
	console.error(
		[
			'Usage: node apps/desktop/scripts/dogfood.mjs [options]',
			'',
			'Options:',
			'  --mode <stub|cloud|local>   Backend mode (default: stub)',
			'  --cdp-port <port>           Loopback CDP debugging port (default: 9233)',
			'  --profile <dir>             Isolated profile dir (default: ~/.local/state/repose-dogfood-profile for cloud/local; temp dir for stub)',
			'  --window-size <WxH>         Initial window dimensions (default: 1440x900)',
			'  --local-dir <dir>           Repository directory for --mode local',
			'  --api-url <url>             Control-plane API URL override for --mode cloud',
			'  --token <token>             Optional bearer token for --mode cloud'
		].join('\n')
	);
}

function assertBuiltArtifacts() {
	for (const [label, filePath] of [
		['Electron binary', electronBin],
		['repose-desktopd binary', daemonBin],
		['Electron main bundle', mainEntry],
		['Renderer SPA bundle', rendererIndex]
	]) {
		if (!fs.existsSync(filePath)) {
			throw new Error(
				`${label} missing at ${filePath}. Run "npm --prefix apps/desktop run build:all" first.`
			);
		}
	}
}

function findFreeDisplayNum() {
	for (let n = 100; n < 250; n += 1) {
		if (!fs.existsSync(`/tmp/.X${n}-lock`) && !fs.existsSync(`/tmp/.X11-unix/X${n}`)) {
			return n;
		}
	}
	throw new Error('Could not find a free Xvfb display number');
}

async function startXvfb(width, height) {
	const screenW = Math.max(1440, width);
	const screenH = Math.max(900, height);
	const displayNum = findFreeDisplayNum();
	const display = `:${displayNum}`;

	const proc = spawn(
		'Xvfb',
		[display, '-screen', '0', `${screenW}x${screenH}x24`, '-nolisten', 'tcp', '-ac'],
		{
			stdio: ['ignore', 'ignore', 'pipe']
		}
	);

	let stderr = '';
	proc.stderr?.on('data', (chunk) => {
		stderr += chunk.toString('utf8');
	});

	const sockPath = `/tmp/.X11-unix/X${displayNum}`;
	const deadline = Date.now() + 8_000;
	while (Date.now() < deadline) {
		if (proc.exitCode !== null) {
			throw new Error(`Xvfb exited early (code=${proc.exitCode}): ${stderr.trim()}`);
		}
		if (fs.existsSync(sockPath)) {
			return { display, proc };
		}
		await new Promise((r) => setTimeout(r, 60));
	}
	proc.kill('SIGTERM');
	throw new Error(`Timed out waiting for Xvfb on ${display}: ${stderr.trim()}`);
}

async function ensurePortFree(port) {
	await new Promise((resolve, reject) => {
		const srv = net.createServer();
		srv.once('error', (err) => {
			reject(new Error(`CDP port 127.0.0.1:${port} is already in use (${err.message})`));
		});
		srv.listen(port, '127.0.0.1', () => {
			srv.close(() => resolve());
		});
	});
}

async function waitForCdpVersion(cdpPort, childProc, timeoutMs = 20_000) {
	const url = `http://127.0.0.1:${cdpPort}/json/version`;
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (childProc.exitCode !== null) {
			throw new Error(`Electron exited before CDP became ready (code=${childProc.exitCode})`);
		}
		try {
			const res = await fetch(url, { signal: AbortSignal.timeout(1500) });
			if (res.ok) {
				const body = await res.json();
				if (body.webSocketDebuggerUrl) {
					return body;
				}
			}
		} catch {
			// Retry until CDP listener binds.
		}
		await new Promise((r) => setTimeout(r, 120));
	}
	throw new Error(`Timed out waiting for Electron CDP at ${url}`);
}

function signalTarget(proc, sig, killGroup) {
	if (!proc || !proc.pid) return;
	if (killGroup && process.platform !== 'win32') {
		try {
			process.kill(-proc.pid, sig);
			return;
		} catch {
			// Fallback to direct child signal if process group already exited.
		}
	}
	try {
		proc.kill(sig);
	} catch {
		// Ignore already-exited process.
	}
}

async function terminateProcess(proc, label, timeoutMs = 3000, { killGroup = false } = {}) {
	if (!proc || !proc.pid) return;
	if (proc.exitCode === null && !proc.killed) {
		signalTarget(proc, 'SIGTERM', killGroup);
		const deadline = Date.now() + timeoutMs;
		while (Date.now() < deadline && proc.exitCode === null) {
			await new Promise((r) => setTimeout(r, 60));
		}
		if (proc.exitCode === null) {
			signalTarget(proc, 'SIGKILL', killGroup);
		}
	} else if (killGroup && process.platform !== 'win32') {
		// Sweep any lingering descendants in the detached group (e.g. repose-desktopd after crash).
		try {
			process.kill(-proc.pid, 'SIGTERM');
		} catch {
			// Group already empty.
		}
	}
	void label;
}

async function main() {
	const opts = parseArgs(process.argv.slice(2));
	assertBuiltArtifacts();
	await ensurePortFree(opts.cdpPort);

	const realHome = os.homedir();
	let ephemeralProfile = false;
	let profileDir = opts.profile ? path.resolve(opts.profile) : '';
	if (!profileDir) {
		if (opts.mode === 'stub') {
			profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-dogfood-stub-'));
			ephemeralProfile = true;
		} else {
			profileDir = path.join(realHome, '.local/state/repose-dogfood-profile');
		}
	}

	const userDataDir = path.join(profileDir, 'electron');
	const xdgConfigHome = path.join(profileDir, '.config');
	const xdgDataHome = path.join(profileDir, '.local/share');
	const xdgStateHome = path.join(profileDir, '.local/state');
	const xdgCacheHome = path.join(profileDir, '.cache');
	const desktopLog =
		process.platform === 'linux'
			? path.join(xdgStateHome, 'repose-desktop', 'desktop.log')
			: path.join(userDataDir, 'logs', 'desktop.log');
	for (const dir of [userDataDir, xdgConfigHome, xdgDataHome, xdgStateHome, xdgCacheHome]) {
		fs.mkdirSync(dir, { recursive: true });
	}

	let fakeCloud = null;
	let xvfb = null;
	let electronProc = null;
	let logStream = null;
	let cleaningUp = false;

	const cleanup = async (exitCode) => {
		if (cleaningUp) return;
		cleaningUp = true;
		await terminateProcess(electronProc, 'electron', 3500, { killGroup: true });
		if (xvfb) {
			await terminateProcess(xvfb.proc, 'xvfb', 2000);
		}
		if (fakeCloud) {
			await fakeCloud.close().catch(() => {});
		}
		if (logStream) {
			await new Promise((resolve) => logStream.end(resolve));
			logStream = null;
		}
		if (ephemeralProfile) {
			fs.rmSync(profileDir, { recursive: true, force: true });
		}
		if (typeof exitCode === 'number') {
			process.exit(exitCode);
		}
	};

	process.on('SIGINT', () => {
		void cleanup(0);
	});
	process.on('SIGTERM', () => {
		void cleanup(0);
	});

	try {
		if (process.platform === 'linux' && !process.env.DISPLAY) {
			xvfb = await startXvfb(opts.width, opts.height);
		}

		const inheritedXauthority =
			process.platform === 'linux' && !xvfb && process.env.DISPLAY && !process.env.XAUTHORITY
				? path.join(realHome, '.Xauthority')
				: '';

		const childEnv = {
			...process.env,
			...(xvfb ? { DISPLAY: xvfb.display } : {}),
			...(inheritedXauthority && fs.existsSync(inheritedXauthority)
				? { XAUTHORITY: inheritedXauthority }
				: {}),
			HOME: profileDir,
			XDG_CONFIG_HOME: xdgConfigHome,
			XDG_DATA_HOME: xdgDataHome,
			XDG_STATE_HOME: xdgStateHome,
			XDG_CACHE_HOME: xdgCacheHome,
			REPOSE_DESKTOP_DATA_DIR: userDataDir,
			REPOSE_DESKTOP_ALLOW_MULTIPLE: '1',
			REPOSE_DESKTOP_NO_TRAY: '1',
			REPOSE_DESKTOP_E2E_METRICS: '1',
			REPOSE_DESKTOP_WIDTH: String(opts.width),
			REPOSE_DESKTOP_HEIGHT: String(opts.height),
			REPOSE_DESKTOPD_BIN: daemonBin
		};

		// Keep cloud mode isolated from ambient developer tokens unless explicitly requested.
		delete childEnv.REPOSE_TOKEN;
		delete childEnv.REPOSE_API_URL;
		delete childEnv.REPOSE_WORKSPACE_URL;
		delete childEnv.REPOSE_LOCAL_DIR;

		const electronArgs = [
			desktopRoot,
			'--no-sandbox',
			'--disable-gpu',
			'--disable-gpu-compositing',
			'--disable-gpu-sandbox',
			`--user-data-dir=${userDataDir}`,
			`--remote-debugging-port=${opts.cdpPort}`,
			'--remote-debugging-address=127.0.0.1',
			'--allow-multiple'
		];

		let effectiveApiUrl = opts.apiUrl || '';

		if (opts.mode === 'stub') {
			fakeCloud = await startFakeCloudServer();
			effectiveApiUrl = fakeCloud.apiUrl;
			childEnv.REPOSE_DESKTOP_MODE = 'cloud';
			childEnv.REPOSE_API_URL = fakeCloud.apiUrl;
			childEnv.REPOSE_TOKEN = fakeCloud.token;
			electronArgs.push('--mode', 'cloud', '--api-url', fakeCloud.apiUrl);
		} else if (opts.mode === 'cloud') {
			childEnv.REPOSE_DESKTOP_MODE = 'cloud';
			electronArgs.push('--mode', 'cloud');
			if (effectiveApiUrl) {
				childEnv.REPOSE_API_URL = effectiveApiUrl;
				electronArgs.push('--api-url', effectiveApiUrl);
			}
			const explicitToken = opts.token || process.env.REPOSE_DOGFOOD_TOKEN || '';
			if (explicitToken) {
				childEnv.REPOSE_TOKEN = explicitToken;
			}
		} else if (opts.mode === 'local') {
			const localDir = path.resolve(opts.localDir || repoRoot);
			childEnv.REPOSE_DESKTOP_MODE = 'local';
			childEnv.REPOSE_LOCAL_DIR = localDir;
			electronArgs.push('--mode', 'local', '--local-dir', localDir);
		}

		electronProc = spawn(electronBin, electronArgs, {
			env: childEnv,
			detached: process.platform !== 'win32',
			stdio: ['ignore', 'pipe', 'pipe']
		});

		logStream = fs.createWriteStream(path.join(profileDir, 'dogfood-stderr.log'), { flags: 'a' });
		electronProc.stderr?.pipe(logStream);
		electronProc.stdout?.pipe(logStream);

		const cdpInfo = await waitForCdpVersion(opts.cdpPort, electronProc, 20_000);
		const cdpUrl = `http://127.0.0.1:${opts.cdpPort}`;

		const readyPayload = {
			cdpUrl,
			wsEndpoint: cdpInfo.webSocketDebuggerUrl,
			profileDir,
			homeDir: profileDir,
			xdgConfigHome,
			xdgStateHome,
			desktopLog,
			stderrLog: path.join(profileDir, 'dogfood-stderr.log'),
			mode: opts.mode,
			...(effectiveApiUrl ? { apiUrl: effectiveApiUrl } : {}),
			pid: electronProc.pid,
			...(xvfb ? { display: xvfb.display, xvfbPid: xvfb.proc.pid } : {})
		};

		// Emit machine-readable JSON line so QA agents / callers can parse CDP endpoint cleanly.
		process.stdout.write(`${JSON.stringify(readyPayload)}\n`);

		// Keep running until Electron exits or a signal arrives.
		const exitCode = await new Promise((resolve) => {
			electronProc.once('exit', (code) => resolve(code ?? 0));
		});
		await cleanup(exitCode);
	} catch (err) {
		console.error('[dogfood] launch failed:', err instanceof Error ? err.message : err);
		await cleanup(1);
	}
}

void main();
