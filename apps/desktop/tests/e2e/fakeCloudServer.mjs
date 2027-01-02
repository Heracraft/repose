#!/usr/bin/env node
/**
 * Production-faithful strict cloud envelope (api.repose.run) backed by REAL
 * compiled `repose-workspace` Go binaries per fake machine.
 *
 * Mirrors real production contracts that web mocks historically missed:
 * - Runs the real `repose-workspace` binary (`go build ./cmd/repose-workspace`)
 *   over isolated Unix sockets with isolated temp git repos, temp threads dirs,
 *   and temp XDG_STATE_HOME (never touching the host developer's ~/.repose or
 *   ~/.local/state/repose/workspace-attachments).
 * - Enforces strict Origin + stream-ticket cookie validation (403 / 401) on
 *   /v1/workspace/stream/events and /v1/workspace/stream/pty (internal/api/http/workspace.go:555)
 *   before proxying live SSE directly from real `repose-workspace` /api/v1/events/stream.
 * - Always emits Access-Control-Allow-Origin: * + Set-Cookie on /v1/projects/:id/workspace/*
 *   responses (internal/api/http/server.go:656) while proxying every workspace REST
 *   endpoint verbatim to real `repose-workspace` so repose-desktopd must strip
 *   duplicate CORS and cookie headers cleanly.
 * - Implements full ETag / If-None-Match (304) and optimistic revision locking (409 Conflict)
 *   for /v1/me/workspace-state, while real `repose-workspace` handles /fs, /fs/raw
 *   (ETag + 304), multipart /attachments + immutable GET /attachments/:id, /git,
 *   /ports (probing real local fixture HTTP/TCP listeners), /commands, /threads,
 *   /threads/:id/fork, and /api/v1/events/stream.
 */
import { spawn, spawnSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import zlib from 'node:zlib';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const desktopRoot = path.resolve(__dirname, '../..');
const repoRoot = path.resolve(desktopRoot, '../..');
const defaultWorkspaceBin = path.join(desktopRoot, 'out/e2e/bin/repose-workspace');

/** What each size has: this many GB of memory, and a quarter as many cores. */
const SIZE_MEMORY_GB = { tiny: 2, small: 4, large: 8, xl: 16 };

// ---------- Minimal Spec-Compliant PNG Generator ----------

const CRC_TABLE = (() => {
	const table = new Uint32Array(256);
	for (let n = 0; n < 256; n += 1) {
		let c = n;
		for (let k = 0; k < 8; k += 1) {
			c = (c & 1) !== 0 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
		}
		table[n] = c >>> 0;
	}
	return table;
})();

function crc32(buf) {
	let c = 0xffffffff;
	for (let i = 0; i < buf.length; i += 1) {
		c = CRC_TABLE[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
	}
	return (c ^ 0xffffffff) >>> 0;
}

function pngChunk(type, data) {
	const typeBuf = Buffer.from(type, 'ascii');
	const lenBuf = Buffer.alloc(4);
	lenBuf.writeUInt32BE(data.length, 0);
	const crcInput = Buffer.concat([typeBuf, data]);
	const crcBuf = Buffer.alloc(4);
	crcBuf.writeUInt32BE(crc32(crcInput), 0);
	return Buffer.concat([lenBuf, typeBuf, data, crcBuf]);
}

export function createSolidPng(width, height, rgba = [36, 138, 255, 255]) {
	const w = Math.max(1, Math.floor(width));
	const h = Math.max(1, Math.floor(height));
	const [r, g, b, a = 255] = rgba;
	const signature = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

	const ihdr = Buffer.alloc(13);
	ihdr.writeUInt32BE(w, 0);
	ihdr.writeUInt32BE(h, 4);
	ihdr[8] = 8; // bit depth
	ihdr[9] = 6; // RGBA
	ihdr[10] = 0;
	ihdr[11] = 0;
	ihdr[12] = 0;

	const stride = 1 + w * 4;
	const raw = Buffer.alloc(stride * h);
	for (let y = 0; y < h; y += 1) {
		const rowOff = y * stride;
		raw[rowOff] = 0; // filter None
		for (let x = 0; x < w; x += 1) {
			const px = rowOff + 1 + x * 4;
			raw[px] = r;
			raw[px + 1] = g;
			raw[px + 2] = b;
			raw[px + 3] = a;
		}
	}
	const compressed = zlib.deflateSync(raw);
	return Buffer.concat([
		signature,
		pngChunk('IHDR', ihdr),
		pngChunk('IDAT', compressed),
		pngChunk('IEND', Buffer.alloc(0))
	]);
}

// ---------- Real `repose-workspace` Binary Builder / Locator ----------

function newestGoSourceMtimeMs(dirs) {
	let newest = 0;
	for (const dir of dirs) {
		if (!fs.existsSync(dir)) continue;
		const stack = [dir];
		while (stack.length > 0) {
			const cur = stack.pop();
			let entries;
			try {
				entries = fs.readdirSync(cur, { withFileTypes: true });
			} catch {
				continue;
			}
			for (const ent of entries) {
				const full = path.join(cur, ent.name);
				if (ent.isDirectory()) {
					stack.push(full);
				} else if (ent.isFile() && ent.name.endsWith('.go') && !ent.name.endsWith('_test.go')) {
					try {
						const st = fs.statSync(full);
						if (st.mtimeMs > newest) newest = st.mtimeMs;
					} catch {
						// Ignore transient file races.
					}
				}
			}
		}
	}
	return newest;
}

export function ensureWorkspaceBinary(overrideBin = '') {
	const explicit = String(overrideBin || process.env.REPOSE_WORKSPACE_BIN || '').trim();
	if (explicit) {
		const resolved = path.resolve(explicit);
		if (!fs.existsSync(resolved)) {
			throw new Error(`REPOSE_WORKSPACE_BIN does not exist: ${resolved}`);
		}
		return resolved;
	}

	const srcMtime = newestGoSourceMtimeMs([
		path.join(repoRoot, 'cmd/repose-workspace'),
		path.join(repoRoot, 'internal/workspace'),
		path.join(repoRoot, 'internal/mcpreg')
	]);

	let needsBuild = true;
	if (fs.existsSync(defaultWorkspaceBin)) {
		try {
			const binStat = fs.statSync(defaultWorkspaceBin);
			if (binStat.isFile() && binStat.size > 0 && binStat.mtimeMs >= srcMtime) {
				needsBuild = false;
			}
		} catch {
			needsBuild = true;
		}
	}

	if (!needsBuild) {
		return defaultWorkspaceBin;
	}

	fs.mkdirSync(path.dirname(defaultWorkspaceBin), { recursive: true });
	const tmpBin = `${defaultWorkspaceBin}.tmp.${process.pid}.${Date.now()}`;
	const res = spawnSync('go', ['build', '-o', tmpBin, './cmd/repose-workspace'], {
		cwd: repoRoot,
		encoding: 'utf8',
		env: { ...process.env }
	});
	if (res.status !== 0) {
		try {
			fs.rmSync(tmpBin, { force: true });
		} catch {
			// Ignore.
		}
		throw new Error(
			`Failed to build cmd/repose-workspace (exit ${res.status}):\n${res.stderr || res.stdout || ''}`
		);
	}
	fs.chmodSync(tmpBin, 0o755);
	fs.renameSync(tmpBin, defaultWorkspaceBin);
	return defaultWorkspaceBin;
}

// ---------- Deterministic Hermetic Shims for `repose-workspace` Child ----------

function writeHermeticBinShims(binDir, { httpPort, tcpPort }) {
	fs.mkdirSync(binDir, { recursive: true });

	// 1. Deterministic `ss` shim reporting ONLY our real fixture listeners + noise port 9227.
	// Real `repose-workspace` ports.go parses this output, filters out platform noise port 9227,
	// and performs real HTTP GET probing against 127.0.0.1:<httpPort> and 127.0.0.1:<tcpPort>.
	const ssScript = `#!/bin/sh
printf 'LISTEN 0 511 127.0.0.1:${httpPort} 0.0.0.0:* users:(("vite",pid=0,fd=10))\\n'
printf 'LISTEN 0 511 127.0.0.1:${tcpPort} 0.0.0.0:* users:(("postgres",pid=0,fd=11))\\n'
printf 'LISTEN 0 511 127.0.0.1:9227 0.0.0.0:* users:(("repose-workspace",pid=0,fd=12))\\n'
`;
	const ssPath = path.join(binDir, 'ss');
	fs.writeFileSync(ssPath, ssScript, { mode: 0o755 });

	// 2. Deterministic `claude` shim speaking real Claude Code stream-json (interactive turns)
	// and json (aside / title generation) protocols with zero external LLM API calls.
	const claudeScript = `#!/usr/bin/env node
'use strict';
const crypto = require('node:crypto');
const readline = require('node:readline');

const args = process.argv.slice(2);
const outFmtIdx = args.indexOf('--output-format');
const outFmt = outFmtIdx >= 0 ? args[outFmtIdx + 1] : '';
const inFmtIdx = args.indexOf('--input-format');
const inFmt = inFmtIdx >= 0 ? args[inFmtIdx + 1] : '';

const repoDir = process.env.REPOSE_DOGFOOD_REPO_DIR || process.cwd();
const machine = process.env.REPOSE_DOGFOOD_MACHINE || 'dogfood-a';

if (outFmt === 'json' && inFmt !== 'stream-json') {
	const ddIdx = args.indexOf('--');
	const prompt = ddIdx >= 0 ? String(args[ddIdx + 1] || '') : String(args[args.length - 1] || '');
	const isTitle = /generate a title|regenerate the title/i.test(prompt);
	const resultText = isTitle
		? JSON.stringify({ title: 'Dogfood verified thread', needsRefinement: false })
		: 'Quick side answer from deterministic dogfood Claude shim.';
	process.stdout.write(
		JSON.stringify({
			type: 'result',
			subtype: 'success',
			is_error: false,
			result: resultText
		}) + '\\n'
	);
	process.exit(0);
}

const sessionId = 'sess-dogfood-' + crypto.randomBytes(6).toString('hex');

function emit(obj) {
	process.stdout.write(JSON.stringify(obj) + '\\n');
}

function buildChunks(promptText, hasImage) {
	const clean = String(promptText || '').trim();
	const liveMarker = '[live-echo] ';
	const liveIdx = clean.indexOf(liveMarker);
	if (liveIdx >= 0) {
		const echo = clean.slice(liveIdx + liveMarker.length);
		const mid = Math.max(1, Math.floor(echo.length / 2));
		return [echo.slice(0, mid), echo.slice(mid)];
	}
	if (hasImage || /screenshot|attachment/i.test(clean)) {
		return [
			'Received your attachment and verified the upload through \`repose-desktopd\`. ',
			'Here is the latest rendered preview from disk:\\n\\n',
			'![Live Screenshot](' + repoDir + '/shot.png)\\n'
		];
	}
	return [
		'Processed on \`' + machine + '\`: "' + clean.slice(0, 80) + '". ',
		'All live SSE frames delivered over strict cloud fallback.\\n'
	];
}

async function handleUserMessage(msgObj) {
	const content = Array.isArray(msgObj?.message?.content) ? msgObj.message.content : [];
	let promptText = '';
	let hasImage = false;
	for (const block of content) {
		if (block?.type === 'text' && typeof block.text === 'string') {
			promptText += (promptText ? '\\n' : '') + block.text;
		} else if (block?.type === 'image') {
			hasImage = true;
		}
	}

	const msgId = 'msg-' + crypto.randomBytes(4).toString('hex');
	const chunks = buildChunks(promptText, hasImage);
	const fullText = chunks.join('');

	emit({ type: 'system', subtype: 'init', session_id: sessionId });
	emit({
		type: 'stream_event',
		session_id: sessionId,
		event: { type: 'message_start', message: { id: msgId } }
	});
	emit({
		type: 'stream_event',
		session_id: sessionId,
		event: { type: 'content_block_start', index: 0, content_block: { type: 'text' } }
	});

	for (const chunk of chunks) {
		if (!chunk) continue;
		await new Promise((r) => setTimeout(r, 20));
		emit({
			type: 'stream_event',
			session_id: sessionId,
			event: { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: chunk } }
		});
	}

	emit({
		type: 'stream_event',
		session_id: sessionId,
		event: { type: 'content_block_stop', index: 0 }
	});
	emit({
		type: 'assistant',
		session_id: sessionId,
		message: {
			id: msgId,
			usage: { input_tokens: 1200, output_tokens: 48 },
			content: [{ type: 'text', text: fullText }]
		}
	});
	emit({
		type: 'result',
		subtype: 'success',
		is_error: false,
		session_id: sessionId,
		usage: { input_tokens: 1200, output_tokens: 48 },
		result: fullText
	});
}

let handled = false;
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on('line', (line) => {
	const trimmed = line.trim();
	if (!trimmed) return;
	let parsed;
	try {
		parsed = JSON.parse(trimmed);
	} catch {
		return;
	}
	if (parsed.type === 'control_request') {
		emit({
			type: 'control_response',
			response: { subtype: 'success', request_id: parsed.request_id }
		});
		return;
	}
	if (parsed.type === 'user' && !handled) {
		handled = true;
		handleUserMessage(parsed)
			.then(() => {
				rl.close();
				process.exit(0);
			})
			.catch((err) => {
				process.stderr.write(String(err) + '\\n');
				process.exit(1);
			});
	}
});
`;
	const claudePath = path.join(binDir, 'claude');
	fs.writeFileSync(claudePath, claudeScript, { mode: 0o755 });
}

// ---------- Real Fixture Listeners (HTTP + Non-HTTP TCP) ----------

async function listenOnPreferredPorts(createServerFn, preferredPorts) {
	const candidates = [...preferredPorts, 0];
	let lastErr = null;
	for (const port of candidates) {
		const srv = createServerFn();
		try {
			await new Promise((resolve, reject) => {
				srv.once('error', reject);
				srv.listen(port, '127.0.0.1', () => {
					srv.off('error', reject);
					resolve();
				});
			});
			const addr = srv.address();
			const boundPort = typeof addr === 'object' && addr ? addr.port : port;
			return { server: srv, port: boundPort };
		} catch (err) {
			lastErr = err;
			try {
				srv.close();
			} catch {
				// Ignore.
			}
		}
	}
	throw lastErr || new Error('Failed to bind fixture listener');
}

async function startFixtureListeners() {
	const httpFixture = await listenOnPreferredPorts(
		() =>
			http.createServer((_req, res) => {
				res.writeHead(200, {
					'Content-Type': 'text/html; charset=utf-8',
					'X-Powered-By': 'Vite'
				});
				res.end(
					'<!doctype html><html><head><title>Dogfood App</title></head><body><h1>Dogfood App</h1></body></html>'
				);
			}),
		[4180]
	);

	// Prefer canonical NON_HTTP_PREVIEW_PORTS so MachinePortsSection lists the forward
	// with its laptop address, while real repose-workspace HTTP probe confirms HTTPOK=false.
	const tcpFixture = await listenOnPreferredPorts(
		() =>
			net.createServer((socket) => {
				socket.destroy();
			}),
		[5432, 6379, 3306, 27017, 5672]
	);

	return {
		httpServer: httpFixture.server,
		httpPort: httpFixture.port,
		tcpServer: tcpFixture.server,
		tcpPort: tcpFixture.port,
		async close() {
			for (const srv of [httpFixture.server, tcpFixture.server]) {
				try {
					srv.closeAllConnections?.();
				} catch {
					// Ignore.
				}
				await new Promise((resolve) => srv.close(() => resolve()));
			}
		}
	};
}

// ---------- Per-Machine Fixture Repo + Persisted Threads + Real `repose-workspace` ----------

function initFixtureGitRepo(repoDir, slug, initialShotBytes) {
	fs.mkdirSync(repoDir, { recursive: true });
	const readmePath = path.join(repoDir, 'README.md');
	const shotPath = path.join(repoDir, 'shot.png');
	fs.writeFileSync(readmePath, `# ${slug}\n\nDogfood workspace repository.\n`, 'utf8');
	fs.writeFileSync(shotPath, initialShotBytes);

	const runGit = (args) => {
		const res = spawnSync('git', args, {
			cwd: repoDir,
			encoding: 'utf8',
			env: {
				PATH: '/usr/bin:/bin',
				HOME: path.dirname(repoDir),
				GIT_AUTHOR_NAME: 'Dogfood',
				GIT_AUTHOR_EMAIL: 'dogfood@repose.test',
				GIT_COMMITTER_NAME: 'Dogfood',
				GIT_COMMITTER_EMAIL: 'dogfood@repose.test'
			}
		});
		if (res.status !== 0) {
			throw new Error(`git ${args.join(' ')} failed: ${res.stderr || res.stdout}`);
		}
	};

	runGit(['init', '-b', 'main']);
	runGit(['config', 'user.name', 'Dogfood']);
	runGit(['config', 'user.email', 'dogfood@repose.test']);
	runGit(['add', 'README.md', 'shot.png']);
	runGit(['commit', '-m', 'Initial dogfood fixture']);
	// Leave one real unstaged edit on README.md so GET /git & /git/diff show live diff data.
	fs.appendFileSync(readmePath, 'Verified live working tree.\n', 'utf8');
}

function seedPersistedThreads(threadsDir, threadDetails) {
	fs.mkdirSync(threadsDir, { recursive: true });
	const summaries = [];
	for (const detail of threadDetails) {
		const record = {
			version: 1,
			detail,
			title_manual: true
		};
		fs.writeFileSync(
			path.join(threadsDir, `${detail.id}.json`),
			JSON.stringify(record, null, 2),
			{ mode: 0o600 }
		);
		const { turns: _t, queue: _q, pending_approvals: _p, ...summary } = detail;
		summaries.push(summary);
	}
	fs.writeFileSync(
		path.join(threadsDir, 'index.json'),
		JSON.stringify({ version: 1, threads: summaries }, null, 2),
		{ mode: 0o600 }
	);
}

function unixHttpRequest(socketPath, { method = 'GET', reqPath = '/', headers = {}, body = null } = {}) {
	return new Promise((resolve, reject) => {
		const req = http.request(
			{
				socketPath,
				method,
				path: reqPath,
				headers
			},
			(res) => {
				const chunks = [];
				res.on('data', (c) => chunks.push(c));
				res.on('end', () => {
					resolve({
						status: res.statusCode || 0,
						headers: res.headers,
						body: Buffer.concat(chunks)
					});
				});
			}
		);
		req.on('error', reject);
		if (body !== null && body !== undefined) {
			req.write(body);
		}
		req.end();
	});
}

async function waitForWorkspaceHealthy(sockPath, childProc, getStderr, timeoutMs = 15_000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (childProc.exitCode !== null) {
			throw new Error(
				`repose-workspace exited early (code=${childProc.exitCode}):\n${getStderr()}`
			);
		}
		if (fs.existsSync(sockPath)) {
			try {
				const res = await unixHttpRequest(sockPath, { method: 'GET', reqPath: '/api/v1/health' });
				if (res.status === 200) {
					return JSON.parse(res.body.toString('utf8'));
				}
			} catch {
				// Socket still binding; retry shortly.
			}
		}
		await new Promise((r) => setTimeout(r, 40));
	}
	throw new Error(`Timed out waiting for repose-workspace health on ${sockPath}:\n${getStderr()}`);
}

async function stopChildProcess(proc, timeoutMs = 2500) {
	if (!proc || !proc.pid) return;
	if (proc.exitCode === null && !proc.killed) {
		try {
			proc.kill('SIGTERM');
		} catch {
			// Ignore.
		}
		const deadline = Date.now() + timeoutMs;
		while (Date.now() < deadline && proc.exitCode === null) {
			await new Promise((r) => setTimeout(r, 40));
		}
		if (proc.exitCode === null) {
			try {
				proc.kill('SIGKILL');
			} catch {
				// Ignore.
			}
		}
	}
}

async function startMachineWorkspaceBackend({
	workspaceBin,
	tmpRoot,
	binDir,
	slug,
	sizeClass,
	initialShotBytes,
	buildThreads
}) {
	const machineRoot = path.join(tmpRoot, 'm', slug);
	const homeDir = path.join(machineRoot, 'home');
	const repoDir = path.join(homeDir, slug);
	const threadsDir = path.join(machineRoot, 'threads');
	const xdgStateDir = path.join(machineRoot, 'state');
	const xdgConfigDir = path.join(machineRoot, 'config');
	const xdgCacheDir = path.join(machineRoot, 'cache');
	const childTmpDir = path.join(machineRoot, 'tmp');
	const sockPath = path.join(tmpRoot, `${slug}.sock`);
	const relaySockPath = path.join(tmpRoot, `${slug}-relay.sock`);

	for (const d of [
		path.join(homeDir, '.repose'),
		path.join(homeDir, '.claude'),
		threadsDir,
		xdgStateDir,
		xdgConfigDir,
		xdgCacheDir,
		childTmpDir
	]) {
		fs.mkdirSync(d, { recursive: true });
	}

	fs.writeFileSync(
		path.join(homeDir, '.repose', 'project.json'),
		JSON.stringify({ slug, name: slug, class: sizeClass }, null, 2)
	);
	fs.writeFileSync(
		path.join(homeDir, '.claude', 'settings.json'),
		JSON.stringify({ model: 'claude-sonnet-4-5' }, null, 2)
	);

	initFixtureGitRepo(repoDir, slug, initialShotBytes);
	seedPersistedThreads(threadsDir, buildThreads(repoDir));

	const proc = spawn(
		workspaceBin,
		[
			'-addr',
			'',
			'-preview-addr',
			'',
			'-socket',
			sockPath,
			'-relay-bridge-socket',
			relaySockPath,
			'-mode',
			'hosted',
			'-demo=false',
			'-idle-timeout',
			'0',
			'-repo',
			repoDir,
			'-threads-dir',
			threadsDir
		],
		{
			cwd: repoDir,
			env: {
				HOME: homeDir,
				USER: 'dev',
				PATH: `${binDir}:/usr/bin:/bin`,
				XDG_STATE_HOME: xdgStateDir,
				XDG_CONFIG_HOME: xdgConfigDir,
				XDG_CACHE_HOME: xdgCacheDir,
				TMPDIR: childTmpDir,
				REPOSE_DOGFOOD_REPO_DIR: repoDir,
				REPOSE_DOGFOOD_MACHINE: slug
			},
			stdio: ['ignore', 'pipe', 'pipe']
		}
	);

	let stderrTail = '';
	const appendErr = (chunk) => {
		stderrTail += chunk.toString('utf8');
		if (stderrTail.length > 12_000) {
			stderrTail = stderrTail.slice(-12_000);
		}
	};
	proc.stderr?.on('data', appendErr);
	proc.stdout?.on('data', appendErr);

	const health = await waitForWorkspaceHealthy(sockPath, proc, () => stderrTail);
	return {
		slug,
		homeDir,
		repoDir,
		threadsDir,
		xdgStateDir,
		sockPath,
		relaySockPath,
		proc,
		health,
		getStderr: () => stderrTail
	};
}

// ---------- HTTP Helpers ----------

function parseCookies(cookieHeader) {
	const out = {};
	if (!cookieHeader) return out;
	for (const part of cookieHeader.split(';')) {
		const idx = part.indexOf('=');
		if (idx <= 0) continue;
		const k = part.slice(0, idx).trim();
		const v = part.slice(idx + 1).trim();
		if (k) out[k] = v;
	}
	return out;
}

function etagMatches(ifNoneMatch, etag) {
	if (!ifNoneMatch || !etag) return false;
	for (const part of String(ifNoneMatch).split(',')) {
		const cand = part.trim();
		if (cand === '*' || cand === etag || cand === `W/${etag}`) {
			return true;
		}
	}
	return false;
}

function readBodyBuffer(req, limitBytes = 64 * 1024 * 1024) {
	return new Promise((resolve, reject) => {
		const chunks = [];
		let total = 0;
		req.on('data', (chunk) => {
			total += chunk.length;
			if (total > limitBytes) {
				reject(new Error('Body too large'));
				req.destroy();
				return;
			}
			chunks.push(chunk);
		});
		req.on('end', () => resolve(Buffer.concat(chunks)));
		req.on('error', reject);
	});
}

// ---------- Strict Production-Faithful Fake Cloud Server ----------

export async function startFakeCloudServer(options = {}) {
	const token = options.token || 'repose-dogfood-token-v1';
	const host = options.host || '127.0.0.1';
	const listenPort = typeof options.port === 'number' ? options.port : 0;

	const workspaceBin = ensureWorkspaceBinary(options.workspaceBin);
	// Keep temp root short so Unix socket paths (<tmpRoot>/<slug>.sock) stay well under 108 bytes.
	const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ws-e2e-'));
	const binDir = path.join(tmpRoot, 'bin');

	const fixtureListeners = await startFixtureListeners();
	writeHermeticBinShims(binDir, {
		httpPort: fixtureListeners.httpPort,
		tcpPort: fixtureListeners.tcpPort
	});

	const nowIso = () => new Date().toISOString();
	const startedAt = new Date(Date.now() - 3600_000).toISOString();
	const frozenSince = new Date(Date.now() - 1800_000).toISOString();

	const userId = '0194e000-0000-7000-8000-0000000000aa';
	const projAId = '0194e000-0000-7000-8000-000000000001';
	const projBId = '0194e000-0000-7000-8000-000000000002';

	const threadA1Id = '0194e100-0000-7000-8000-000000000001';
	const threadA2Id = '0194e100-0000-7000-8000-000000000002';
	const threadB1Id = '0194e100-0000-7000-8000-000000000003';

	const backends = new Map();

	const emergencyCleanup = () => {
		for (const b of backends.values()) {
			try {
				if (b.proc.exitCode === null) b.proc.kill('SIGKILL');
			} catch {
				// Ignore.
			}
		}
		try {
			fs.rmSync(tmpRoot, { recursive: true, force: true });
		} catch {
			// Ignore.
		}
	};
	process.once('exit', emergencyCleanup);

	try {
		const backendA = await startMachineWorkspaceBackend({
			workspaceBin,
			tmpRoot,
			binDir,
			slug: 'dogfood-a',
			sizeClass: 'large',
			initialShotBytes: createSolidPng(48, 48, [235, 87, 87, 255]),
			buildThreads: (repoDir) => [
				{
					id: threadA1Id,
					machine: 'dogfood-a',
					title: 'Dogfood live SSE & image checks',
					agent: 'claude',
					model: 'claude-sonnet-4-5',
					effort: 'high',
					worktree: repoDir,
					branch: 'main',
					access_mode: 'supervised',
					bucket: 'active',
					status: 'idle',
					status_line: '',
					pinned: true,
					settled: false,
					diff_additions: 14,
					diff_deletions: 3,
					turn_count: 1,
					context_tokens: 4200,
					output_tokens: 320,
					updated_at: new Date(Date.now() - 60_000).toISOString(),
					queue: [],
					pending_approvals: [],
					turns: [
						{
							id: 'turn-a1-0',
							index: 0,
							prompt: 'Check the current screenshot in the repo.',
							access_mode: 'supervised',
							created_at: new Date(Date.now() - 800_000).toISOString(),
							duration_ms: 950,
							executed_model: 'claude-sonnet-4-5',
							agent: 'claude',
							context_tokens: 4200,
							output_tokens: 320,
							edited_files: ['README.md'],
							steps: [
								{
									id: 'step-a1-1',
									kind: 'read',
									label: 'Inspect shot.png',
									file_path: path.join(repoDir, 'shot.png'),
									status: 'ok',
									duration_ms: 42
								}
							],
							assistant_md: `Ready on \`dogfood-a\`. Latest capture:\n\n![Dogfood Screenshot](${path.join(repoDir, 'shot.png')})\n`,
							streaming: false
						}
					]
				},
				{
					id: threadA2Id,
					machine: 'dogfood-a',
					title: 'Investigate port forwarding rules',
					agent: 'claude',
					model: 'claude-sonnet-4-5',
					effort: 'medium',
					worktree: repoDir,
					branch: 'main',
					access_mode: 'supervised',
					bucket: 'active',
					status: 'idle',
					status_line: '',
					pinned: false,
					settled: false,
					diff_additions: 0,
					diff_deletions: 0,
					turn_count: 1,
					context_tokens: 1800,
					output_tokens: 120,
					updated_at: new Date(Date.now() - 120_000).toISOString(),
					queue: [],
					pending_approvals: [],
					turns: [
						{
							id: 'turn-a2-0',
							index: 0,
							prompt: 'Verify listening ports.',
							access_mode: 'supervised',
							created_at: new Date(Date.now() - 550_000).toISOString(),
							duration_ms: 400,
							executed_model: 'claude-sonnet-4-5',
							agent: 'claude',
							context_tokens: 1800,
							output_tokens: 120,
							edited_files: [],
							steps: [],
							assistant_md: `Ports \`:${fixtureListeners.httpPort}\` (HTTP) and \`:${fixtureListeners.tcpPort}\` (TCP) are listening on \`dogfood-a\`.`,
							streaming: false
						}
					]
				}
			]
		});
		backends.set('dogfood-a', backendA);

		const backendB = await startMachineWorkspaceBackend({
			workspaceBin,
			tmpRoot,
			binDir,
			slug: 'dogfood-b',
			sizeClass: 'small',
			initialShotBytes: createSolidPng(48, 48, [72, 187, 120, 255]),
			buildThreads: (repoDir) => [
				{
					id: threadB1Id,
					machine: 'dogfood-b',
					title: 'Frozen worker queue audit',
					agent: 'claude',
					model: 'claude-sonnet-4-5',
					effort: 'high',
					worktree: repoDir,
					branch: 'main',
					access_mode: 'supervised',
					bucket: 'active',
					status: 'idle',
					status_line: '',
					pinned: false,
					settled: false,
					diff_additions: 5,
					diff_deletions: 1,
					turn_count: 1,
					context_tokens: 2100,
					output_tokens: 150,
					updated_at: new Date(Date.now() - 300_000).toISOString(),
					queue: [],
					pending_approvals: [],
					turns: [
						{
							id: 'turn-b1-0',
							index: 0,
							prompt: 'Check worker health after wake.',
							access_mode: 'supervised',
							created_at: new Date(Date.now() - 1100_000).toISOString(),
							duration_ms: 520,
							executed_model: 'claude-sonnet-4-5',
							agent: 'claude',
							context_tokens: 2100,
							output_tokens: 150,
							edited_files: [],
							steps: [],
							assistant_md: 'Worker `dogfood-b` is awake and healthy.',
							streaming: false
						}
					]
				}
			]
		});
		backends.set('dogfood-b', backendB);
	} catch (err) {
		for (const b of backends.values()) {
			await stopChildProcess(b.proc, 1000);
		}
		await fixtureListeners.close().catch(() => {});
		fs.rmSync(tmpRoot, { recursive: true, force: true });
		process.off('exit', emergencyCleanup);
		throw err;
	}

	const projects = new Map([
		[
			projAId,
			{
				id: projAId,
				name: 'dogfood-a',
				slug: 'dogfood-a',
				remote_url: 'https://github.com/Heracraft/dogfood-a.git',
				class: 'large',
				state: 'running',
				placement: 'hosted',
				guest_runtime: 'erofs',
				base_version: '2026-12-18',
				agent_default: 'claude',
				hold_base_updates: false,
				config_revision_id: 'rev-1',
				volume_bytes: 50 * 1024 * 1024 * 1024,
				root_size_bytes: 50 * 1024 * 1024 * 1024,
				root_used_bytes: 12 * 1024 * 1024 * 1024,
				mem_used_bytes: 2048 * 1024 * 1024,
				guest_ip: '10.99.0.11',
				vm: { mem_bytes: 8192 * 1024 * 1024, vcpus: 4 },
				created_at: new Date(Date.now() - 7 * 86400_000).toISOString(),
				started_at: startedAt,
				resting: null,
				keep_awake: false
			}
		],
		[
			projBId,
			{
				id: projBId,
				name: 'dogfood-b',
				slug: 'dogfood-b',
				remote_url: 'https://github.com/Heracraft/dogfood-b.git',
				class: 'small',
				state: 'running',
				placement: 'hosted',
				guest_runtime: 'erofs',
				base_version: '2026-12-18',
				agent_default: 'claude',
				hold_base_updates: false,
				config_revision_id: 'rev-1',
				volume_bytes: 40 * 1024 * 1024 * 1024,
				root_size_bytes: 40 * 1024 * 1024 * 1024,
				root_used_bytes: 8 * 1024 * 1024 * 1024,
				mem_used_bytes: 0,
				guest_ip: '10.99.0.12',
				vm: { mem_bytes: 4096 * 1024 * 1024, vcpus: 2 },
				created_at: new Date(Date.now() - 5 * 86400_000).toISOString(),
				started_at: startedAt,
				resting: { since: frozenSince, tier: 'frozen' },
				keep_awake: false
			}
		]
	]);

	function findProject(idOrSlug) {
		if (projects.has(idOrSlug)) return projects.get(idOrSlug);
		const lower = String(idOrSlug || '').toLowerCase();
		for (const p of projects.values()) {
			if (p.slug.toLowerCase() === lower) return p;
		}
		return null;
	}

	let fsMtimeBumpSec = 1;
	function setFsRawFile(slug, filePath, data) {
		const backend = backends.get(slug);
		if (!backend) throw new Error(`Unknown machine backend: ${slug}`);

		const clean = String(filePath || '').trim();
		const legacyPrefix = `/home/dev/${slug}/`;
		let targetPath;
		if (clean.startsWith(legacyPrefix)) {
			targetPath = path.join(backend.repoDir, clean.slice(legacyPrefix.length));
		} else if (path.isAbsolute(clean) && clean.startsWith(backend.repoDir)) {
			targetPath = clean;
		} else {
			targetPath = path.join(backend.repoDir, clean.replace(/^\.\/+/, '').replace(/^\/+/, ''));
		}

		fs.mkdirSync(path.dirname(targetPath), { recursive: true });
		const buf = Buffer.from(data);
		fs.writeFileSync(targetPath, buf);
		// Ensure mtime strictly advances so real repose-workspace buildFSETag always changes
		// even when two overwrites occur within the same millisecond with identical byte sizes.
		const bumped = new Date(Date.now() + fsMtimeBumpSec * 1000);
		fsMtimeBumpSec += 1;
		fs.utimesSync(targetPath, bumped, bumped);
		return { path: targetPath, size: buf.length };
	}

	// Workspace thread index per project (GET /v1/me/workspace-threads,
	// PUT /v1/projects/{id}/workspace-threads), keyed by project id.
	const workspaceThreads = new Map();

	// Synced account workspace state (GET/PUT /v1/me/workspace-state)
	let workspaceState = {
		revision: 1,
		updated_at: nowIso(),
		state: {
			version: 1,
			rail_group_mode: 'groups',
			sort_mode: 'recent',
			show_working_shelf: true,
			groups: [
				{
					id: 'grp-dogfood-core',
					name: 'Dogfood Core',
					pinned: false,
					collapsed: false,
					thread_keys: [`dogfood-a:${threadA1Id}`, `dogfood-b:${threadB1Id}`],
					created_at: nowIso(),
					updated_at: nowIso()
				}
			],
			collapsed_machines: {},
			visited_at: {},
			completed_unseen_at: {},
			always_expand_thinking: false,
			chat_font_size: 14,
			default_model: {
				by_machine: {}
			}
		}
	};

	// Stream tickets: token -> { projectId, slug, expiresAt }
	const streamTickets = new Map();

	// Active proxied SSE clients: slug -> Set<{ res, upReq, projectId, connectedAt }>
	const sseClients = new Map();
	const sseWaiters = new Map(); // slug -> Array<resolve>
	const sseEventListeners = new Set(); // Array<(slug, eventType, rawData) => void>

	function notifySSEWaiters(slug) {
		const list = sseWaiters.get(slug);
		if (!list || list.length === 0) return;
		sseWaiters.delete(slug);
		for (const resolve of list) resolve();
	}

	function pushSSEEvent(slug, type, payload = {}) {
		const set = sseClients.get(slug);
		const envelope = {
			type,
			machine: slug,
			ts: nowIso(),
			payload
		};
		const frame = `event: ${type}\ndata: ${JSON.stringify(envelope)}\n\n`;
		let delivered = 0;
		if (set) {
			for (const client of set) {
				try {
					client.res.write(frame);
					delivered += 1;
				} catch {
					set.delete(client);
				}
			}
		}
		return delivered;
	}

	/** Closes a machine's open SSE streams, which end when it rests or stops. */
	function endStreams(slug) {
		const set = sseClients.get(slug);
		if (!set) return;
		for (const client of set) {
			try {
				client.upReq.destroy();
			} catch {
				// Ignore.
			}
			try {
				client.res.end();
			} catch {
				// Ignore.
			}
		}
		set.clear();
	}

	// Metrics & request tracking
	const stats = {
		totalRequests: 0,
		byRoute: {},
		originRejections: 0,
		corsHeadersEmitted: 0,
		sseConnections: 0,
		sseActive: 0,
		attachmentsUploaded: 0,
		attachmentsServed: 0,
		fsRawServed: 0,
		fsRawNotModified: 0,
		workspaceStateGets: 0,
		workspaceStatePuts: 0,
		workspaceStateConflicts: 0,
		wakes: 0,
		freezes: 0,
		/** The bodies of POST /v1/projects, as the daemon's relay sent them. */
		projectCreates: []
	};

	function recordRoute(method, pathname) {
		stats.totalRequests += 1;
		const key = `${method} ${pathname}`;
		stats.byRoute[key] = (stats.byRoute[key] || 0) + 1;
	}

	let boundOrigin = '';
	const wakeBehaviors = new Map(); // slug -> { delayMs, postWakeDialFailures }
	const pendingPostWakeDialFailures = new Map(); // slug -> remaining 503 workspace_dial_failed count

	function applyGlobalApiHeaders(req, res, isWorkspaceProxy = false) {
		const reqOrigin = req.headers.origin;
		if (isWorkspaceProxy) {
			// Mirror internal/api/http/server.go:668 + upstream cookies:
			// always emit wildcard ACAO + Set-Cookie to verify repose-desktopd strips them.
			res.setHeader('Access-Control-Allow-Origin', '*');
			res.setHeader('Set-Cookie', '__repose_edge=1; Path=/; HttpOnly');
			stats.corsHeadersEmitted += 1;
		} else if (reqOrigin && reqOrigin === boundOrigin) {
			res.setHeader('Access-Control-Allow-Origin', reqOrigin);
			res.setHeader('Access-Control-Allow-Credentials', 'true');
			res.setHeader('Vary', 'Origin');
		} else {
			res.setHeader('Access-Control-Allow-Origin', '*');
			stats.corsHeadersEmitted += 1;
		}
		res.setHeader('Access-Control-Allow-Methods', 'GET, POST, PUT, PATCH, DELETE, OPTIONS');
		res.setHeader(
			'Access-Control-Allow-Headers',
			'Authorization, Content-Type, If-None-Match, If-Modified-Since, Range'
		);
		res.setHeader(
			'Access-Control-Expose-Headers',
			'Repose-Event-Count, X-Request-Id, ETag, Content-Disposition, Accept-Ranges, Content-Range'
		);
		res.setHeader('X-Request-Id', `req-${crypto.randomBytes(6).toString('hex')}`);
	}

	function sendJson(res, status, body, extraHeaders = {}) {
		const payload = JSON.stringify(body);
		res.statusCode = status;
		res.setHeader('Content-Type', 'application/json; charset=utf-8');
		for (const [k, v] of Object.entries(extraHeaders)) {
			res.setHeader(k, v);
		}
		res.end(payload);
	}

	function sendApiError(res, status, code, message, detail) {
		const errObj = { code, message };
		if (detail !== undefined) errObj.detail = detail;
		sendJson(res, status, { error: errObj });
	}

	function checkBearerAuth(req, res) {
		const auth = String(req.headers.authorization || '').trim();
		if (auth !== `Bearer ${token}`) {
			sendApiError(res, 401, 'unauthenticated', 'Missing or invalid bearer token.');
			return false;
		}
		return true;
	}

	function checkStrictStreamAuth(req, res, urlObj) {
		// Exact contract of internal/api/http/workspace.go:555
		const origin = String(req.headers.origin || '').trim();
		if (!origin || origin !== boundOrigin) {
			stats.originRejections += 1;
			sendApiError(res, 403, 'forbidden', 'that origin may not open a workspace stream');
			return null;
		}
		const cookies = parseCookies(req.headers.cookie);
		const projectId = (urlObj.searchParams.get('project_id') || '').trim();
		const cookieName = projectId ? `repose_ws_stream_${projectId}` : 'repose_ws_stream';
		const rawTicket = cookies[cookieName] || cookies.repose_ws_stream;
		const entry = rawTicket ? streamTickets.get(rawTicket) : null;
		if (!entry || Date.now() > entry.expiresAt) {
			sendApiError(res, 401, 'workspace_expired', 'mint a workspace stream ticket first');
			return null;
		}
		if (projectId && entry.projectId !== projectId) {
			sendApiError(res, 401, 'workspace_expired', 'the workspace stream ticket does not match this project');
			return null;
		}
		const proj = projects.get(entry.projectId);
		if (!proj || proj.state !== 'running' || proj.resting) {
			sendJson(res, 409, {
				error: `${proj?.slug || 'machine'} is not running`,
				code: 'machine_not_running',
				state: proj?.state || 'stopped',
				resting_tier: proj?.resting?.tier || null
			});
			return null;
		}
		return { ticket: entry, project: proj };
	}

	function proxyWorkspaceToRealBackend(req, res, urlObj, proj, wsRest) {
		const slug = proj.slug;
		if (proj.state !== 'running' || proj.resting) {
			sendJson(res, 409, {
				error: `${slug} is not running`,
				code: 'machine_not_running',
				state: proj.state,
				resting_tier: proj.resting?.tier || null
			});
			return;
		}
		const remainingDialBlips = pendingPostWakeDialFailures.get(slug) || 0;
		if (remainingDialBlips > 0) {
			pendingPostWakeDialFailures.set(slug, remainingDialBlips - 1);
			sendApiError(
				res,
				503,
				'workspace_dial_failed',
				'Could not reach Workspace on this machine. Try again shortly.'
			);
			return;
		}

		const backend = backends.get(slug);
		if (!backend) {
			sendApiError(res, 503, 'workspace_unavailable', `No workspace backend running for ${slug}`);
			return;
		}

		const cleanRel = wsRest.replace(/^\/+/, '');
		const targetPath = `/api/v1/${cleanRel}${urlObj.search || ''}`;

		const fwdHeaders = {};
		for (const [k, v] of Object.entries(req.headers)) {
			const low = k.toLowerCase();
			if (
				low === 'host' ||
				low === 'authorization' ||
				low === 'cookie' ||
				low === 'origin' ||
				low === 'connection' ||
				low === 'keep-alive' ||
				low === 'upgrade'
			) {
				continue;
			}
			if (v !== undefined) fwdHeaders[k] = v;
		}
		fwdHeaders.host = 'localhost';

		const upReq = http.request(
			{
				socketPath: backend.sockPath,
				method: req.method,
				path: targetPath,
				headers: fwdHeaders
			},
			(upRes) => {
				const status = upRes.statusCode || 502;
				for (const [k, v] of Object.entries(upRes.headers)) {
					const low = k.toLowerCase();
					if (
						low.startsWith('access-control-') ||
						low === 'set-cookie' ||
						low === 'connection' ||
						low === 'keep-alive' ||
						low === 'transfer-encoding'
					) {
						continue;
					}
					if (v !== undefined) res.setHeader(k, v);
				}

				// Observe real upstream status codes for telemetry assertions.
				if (req.method === 'POST' && /^machines\/[^/]+\/attachments$/.test(cleanRel) && status === 201) {
					stats.attachmentsUploaded += 1;
				} else if (req.method === 'GET' && /^machines\/[^/]+\/attachments\/[^/]+$/.test(cleanRel) && status === 200) {
					stats.attachmentsServed += 1;
				} else if (req.method === 'GET' && /^machines\/[^/]+\/fs\/raw$/.test(cleanRel)) {
					if (status === 200) stats.fsRawServed += 1;
					else if (status === 304) stats.fsRawNotModified += 1;
				}

				res.statusCode = status;
				upRes.pipe(res);
			}
		);

		upReq.on('error', (err) => {
			if (!res.headersSent) {
				sendApiError(res, 502, 'workspace_unavailable', `Upstream workspace error: ${err.message}`);
			} else {
				try {
					res.end();
				} catch {
					// Ignore.
				}
			}
		});

		req.on('aborted', () => {
			upReq.destroy();
		});

		req.pipe(upReq);
	}

	function proxySSEStreamToRealBackend(req, res, auth) {
		const slug = auth.project.slug;
		const backend = backends.get(slug);
		if (!backend) {
			sendApiError(res, 503, 'workspace_unavailable', `No workspace backend running for ${slug}`);
			return;
		}

		const upHeaders = {
			Accept: 'text/event-stream',
			Host: 'localhost'
		};
		if (req.headers['last-event-id']) {
			upHeaders['Last-Event-ID'] = req.headers['last-event-id'];
		}

		let registered = false;
		let client = null;

		const cleanupClient = () => {
			if (!registered || !client) return;
			registered = false;
			const set = sseClients.get(slug);
			if (set && set.delete(client)) {
				stats.sseActive = Math.max(0, stats.sseActive - 1);
			}
		};

		const upReq = http.request(
			{
				socketPath: backend.sockPath,
				method: 'GET',
				path: '/api/v1/events/stream',
				headers: upHeaders
			},
			(upRes) => {
				if ((upRes.statusCode || 500) !== 200) {
					res.statusCode = upRes.statusCode || 502;
					upRes.pipe(res);
					return;
				}

				res.writeHead(200, {
					'Content-Type': 'text/event-stream; charset=utf-8',
					'Cache-Control': 'no-cache, no-transform',
					Connection: 'keep-alive',
					'X-Accel-Buffering': 'no'
				});

				client = { res, upReq, projectId: auth.project.id, connectedAt: Date.now() };
				if (!sseClients.has(slug)) sseClients.set(slug, new Set());
				sseClients.get(slug).add(client);
				registered = true;
				stats.sseConnections += 1;
				stats.sseActive += 1;
				notifySSEWaiters(slug);

				let sseBuf = '';
				let curEventType = '';
				upRes.on('data', (chunk) => {
					try {
						res.write(chunk);
					} catch {
						upReq.destroy();
						return;
					}
					if (sseEventListeners.size > 0) {
						sseBuf += chunk.toString('utf8');
						let nlIdx;
						while ((nlIdx = sseBuf.indexOf('\n')) >= 0) {
							const line = sseBuf.slice(0, nlIdx).replace(/\r$/, '');
							sseBuf = sseBuf.slice(nlIdx + 1);
							if (line.startsWith('event:')) {
								curEventType = line.slice('event:'.length).trim();
							} else if (line.startsWith('data:')) {
								const rawData = line.slice('data:'.length).trim();
								for (const listener of sseEventListeners) {
									try {
										listener(slug, curEventType, rawData);
									} catch {
										// Ignore observer errors.
									}
								}
							} else if (line === '') {
								curEventType = '';
							}
						}
					}
				});

				upRes.on('end', () => {
					cleanupClient();
					try {
						res.end();
					} catch {
						// Ignore.
					}
				});

				upRes.on('error', () => {
					cleanupClient();
					try {
						res.end();
					} catch {
						// Ignore.
					}
				});
			}
		);

		upReq.on('error', (err) => {
			cleanupClient();
			if (!res.headersSent) {
				sendApiError(res, 502, 'workspace_unavailable', `Upstream SSE error: ${err.message}`);
			} else {
				try {
					res.end();
				} catch {
					// Ignore.
				}
			}
		});

		req.on('close', () => {
			cleanupClient();
			upReq.destroy();
		});

		upReq.end();
	}

	const server = http.createServer(async (req, res) => {
		try {
			const urlObj = new URL(req.url || '/', `http://${req.headers.host || '127.0.0.1'}`);
			const pathname = urlObj.pathname;
			const isWsProxy = /^\/v1\/projects\/[^/]+\/workspace\//.test(pathname);
			applyGlobalApiHeaders(req, res, isWsProxy);

			if (req.method === 'OPTIONS') {
				res.setHeader('Access-Control-Max-Age', '86400');
				res.statusCode = 204;
				res.end();
				return;
			}

			recordRoute(req.method || 'GET', pathname);

			// Strict Origin + cookie gated SSE stream endpoint -> proxied to real repose-workspace
			if (req.method === 'GET' && pathname === '/v1/workspace/stream/events') {
				const auth = checkStrictStreamAuth(req, res, urlObj);
				if (!auth) return;
				proxySSEStreamToRealBackend(req, res, auth);
				return;
			}

			// Strict Origin + cookie gated PTY stream endpoint (non-upgrade check)
			if (pathname === '/v1/workspace/stream/pty') {
				const auth = checkStrictStreamAuth(req, res, urlObj);
				if (!auth) return;
				sendApiError(res, 400, 'invalid', 'this route takes a websocket upgrade');
				return;
			}

			// Control-plane auth required for all remaining /v1/* routes
			if (!checkBearerAuth(req, res)) return;

			// GET /v1/me
			if (req.method === 'GET' && pathname === '/v1/me') {
				sendJson(res, 200, {
					id: userId,
					handle: 'dogfood',
					email: 'dogfood@repose.test',
					github_login: 'repose-dogfood',
					tz: 'UTC',
					created_at: new Date(Date.now() - 30 * 86400_000).toISOString(),
					billing: {
						status: 'active',
						plan: 'pro',
						seats: 1,
						has_card: true
					},
					limits: {
						projects: 12,
						xl: 2,
						memory_gb: 32,
						disk_gb: 200,
						egress_gb: 4000,
						hosts: 2
					},
					notify: {
						email: true
					},
					github: {
						mode: 'app',
						login_copy: false
					},
					new_machine_runtime: 'erofs'
				});
				return;
			}

			// GET /v1/me/workspace-state
			if (req.method === 'GET' && pathname === '/v1/me/workspace-state') {
				stats.workspaceStateGets += 1;
				const etag = `"ws-rev-${workspaceState.revision}"`;
				res.setHeader('Cache-Control', 'no-store');
				res.setHeader('ETag', etag);
				if (etagMatches(req.headers['if-none-match'], etag)) {
					res.statusCode = 304;
					res.end();
					return;
				}
				sendJson(res, 200, {
					user_id: userId,
					revision: workspaceState.revision,
					updated_at: workspaceState.updated_at,
					state: workspaceState.state
				});
				return;
			}

			// PUT /v1/me/workspace-state
			if (req.method === 'PUT' && pathname === '/v1/me/workspace-state') {
				stats.workspaceStatePuts += 1;
				const raw = await readBodyBuffer(req, 128 * 1024);
				const body = raw.length ? JSON.parse(raw.toString('utf8')) : {};
				if (typeof body.base_revision !== 'number' || body.base_revision < 0 || !body.state) {
					sendApiError(res, 400, 'invalid', 'base_revision and state are required');
					return;
				}
				if (body.base_revision !== workspaceState.revision) {
					stats.workspaceStateConflicts += 1;
					sendApiError(res, 409, 'conflict', 'workspace state changed on another device', {
						user_id: userId,
						revision: workspaceState.revision,
						updated_at: workspaceState.updated_at,
						state: workspaceState.state
					});
					return;
				}
				const unchanged = JSON.stringify(body.state) === JSON.stringify(workspaceState.state);
				if (!unchanged) {
					workspaceState = {
						revision: workspaceState.revision + 1,
						updated_at: nowIso(),
						state: body.state
					};
				}
				const etag = `"ws-rev-${workspaceState.revision}"`;
				sendJson(
					res,
					200,
					{
						user_id: userId,
						revision: workspaceState.revision,
						updated_at: workspaceState.updated_at,
						state: workspaceState.state
					},
					{ 'Cache-Control': 'no-store', ETag: etag }
				);
				return;
			}

			// GET /v1/me/workspace-threads
			if (req.method === 'GET' && pathname === '/v1/me/workspace-threads') {
				const out = [];
				for (const p of projects.values()) {
					const idx = workspaceThreads.get(p.id);
					if (idx) {
						out.push({ project_id: p.id, slug: p.slug, updated_at: idx.updated_at, threads: idx.threads });
					}
				}
				sendJson(res, 200, { projects: out }, { 'Cache-Control': 'no-store' });
				return;
			}

			// PUT /v1/projects/{id}/workspace-threads
			const threadIndexMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace-threads$/);
			if (req.method === 'PUT' && threadIndexMatch) {
				const ref = decodeURIComponent(threadIndexMatch[1]);
				const p = projects.get(ref) ?? Array.from(projects.values()).find((item) => item.slug === ref);
				if (!p) {
					sendApiError(res, 404, 'not_found', `Project ${ref} not found.`);
					return;
				}
				const raw = await readBodyBuffer(req, 64 * 1024);
				const body = raw.length ? JSON.parse(raw.toString('utf8')) : {};
				if (!Array.isArray(body.threads)) {
					sendApiError(res, 400, 'invalid', 'threads is required');
					return;
				}
				const threads = body.threads.slice(0, 50);
				const cur = workspaceThreads.get(p.id);
				if (!cur || JSON.stringify(cur.threads) !== JSON.stringify(threads)) {
					workspaceThreads.set(p.id, { updated_at: nowIso(), threads });
				}
				const saved = workspaceThreads.get(p.id);
				sendJson(
					res,
					200,
					{ project_id: p.id, slug: p.slug, updated_at: saved.updated_at, threads: saved.threads },
					{ 'Cache-Control': 'no-store' }
				);
				return;
			}

			// GET /v1/projects
			if (req.method === 'GET' && pathname === '/v1/projects') {
				sendJson(res, 200, Array.from(projects.values()));
				return;
			}

			// GET /v1/questions
			if (req.method === 'GET' && pathname === '/v1/questions') {
				sendJson(res, 200, []);
				return;
			}

			// The routes the New machine dialog reads and writes through the
			// daemon's control relay (docs/interfaces/desktop-daemon.md).
			if (req.method === 'GET' && pathname === '/v1/billing') {
				const now = Date.now();
				sendJson(res, 200, {
					subscription: {
						plan: 'pro',
						status: 'active',
						seats: 1,
						period_start: new Date(now - 10 * 86400_000).toISOString(),
						period_end: new Date(now + 20 * 86400_000).toISOString(),
						next_billed_at: new Date(now + 20 * 86400_000).toISOString(),
						trial_end: null,
						cancel_at: null,
						scheduled_plan: null
					},
					usage: {
						running_gb: 8,
						memory_gb: 32,
						disk_allocated_gb: 90,
						disk_gb: 200,
						egress_gb: 1,
						egress_included_gb: 4000,
						overage_cents: 0,
						projects: projects.size
					},
					plans: [],
					seats: { total: 30, held: 1, free: 29, waiting: 0 },
					waitlist: null,
					pass: null,
					cloud_trial: null
				});
				return;
			}
			if (req.method === 'GET' && pathname === '/v1/hosts') {
				sendJson(res, 200, []);
				return;
			}
			if (req.method === 'GET' && pathname === '/v1/connectors/github/repos') {
				const all = [
					{ owner: 'Heracraft', repo: 'dogfood-a', private: true, push: true },
					{ owner: 'Heracraft', repo: 'dogfood-b', private: false, push: true },
					{ owner: 'repose-dogfood', repo: 'notes', private: false, push: false }
				].map((r) => ({ ...r, name: `${r.owner}/${r.repo}` }));
				const q = (urlObj.searchParams.get('q') || '').toLowerCase();
				const repositories = q ? all.filter((r) => r.name.toLowerCase().includes(q)) : all;
				sendJson(res, 200, {
					connected: true,
					automatic: true,
					mode: 'app',
					accounts: ['Heracraft', 'repose-dogfood'],
					repositories,
					total: repositories.length,
					page: 1,
					per_page: 50,
					has_more: false
				});
				return;
			}
			if (req.method === 'POST' && pathname === '/v1/projects') {
				let body;
				try {
					body = JSON.parse((await readBodyBuffer(req, 64 * 1024)).toString('utf8') || '{}');
				} catch {
					sendApiError(res, 400, 'invalid_argument', 'The body is not JSON.');
					return;
				}
				const name = String(body.name || '').trim().toLowerCase();
				if (!/^[a-z0-9][a-z0-9-]{0,30}[a-z0-9]$/.test(name)) {
					sendApiError(res, 400, 'invalid_argument', 'A name is 2 to 32 lowercase letters, digits and hyphens.');
					return;
				}
				if (findProject(name)) {
					sendApiError(res, 409, 'conflict', `You already have a project named ${name}.`);
					return;
				}
				const mem = SIZE_MEMORY_GB[body.class];
				if (!mem) {
					sendApiError(res, 400, 'invalid_argument', 'class is tiny, small, large or xl.');
					return;
				}
				// The api refuses remote_url beside expires_in_s (api.md).
				if (body.remote_url && body.expires_in_s) {
					sendApiError(res, 400, 'invalid_argument', 'A temporary project takes no remote_url.');
					return;
				}
				const id = `0194e000-0000-7000-8000-${crypto.randomBytes(6).toString('hex')}`;
				const proj = {
					id,
					name,
					slug: name,
					remote_url: body.remote_url || '',
					class: body.class,
					state: 'creating',
					placement: 'hosted',
					guest_runtime: 'erofs',
					base_version: '2026-12-18',
					agent_default: body.agent_default || '',
					hold_base_updates: false,
					config_revision_id: 'rev-1',
					volume_bytes: 40 * 1024 * 1024 * 1024,
					root_size_bytes: 40 * 1024 * 1024 * 1024,
					root_used_bytes: 0,
					mem_used_bytes: 0,
					vm: { mem_bytes: mem * 1024 * 1024 * 1024, vcpus: mem / 4 },
					created_at: nowIso(),
					started_at: null,
					resting: null,
					keep_awake: false,
					...(body.expires_in_s
						? { expires_at: new Date(Date.now() + body.expires_in_s * 1000).toISOString() }
						: {})
				};
				projects.set(id, proj);
				stats.projectCreates.push(body);
				sendJson(res, 201, { ...proj, op_id: `op-${id.slice(-6)}` });
				return;
			}

			// /v1/projects/:id[/...]
			const projMatch = /^\/v1\/projects\/([^/]+)(?:\/(.*))?$/.exec(pathname);
			if (projMatch) {
				const pid = decodeURIComponent(projMatch[1]);
				const rest = projMatch[2] || '';
				const proj = findProject(pid);
				if (!proj) {
					sendApiError(res, 404, 'not_found', `Project ${pid} not found.`);
					return;
				}

				if (req.method === 'GET' && rest === '') {
					sendJson(res, 200, proj);
					return;
				}
				// A size, and only while the machine is stopped (internal/api/http/projects.go).
				if (req.method === 'PATCH' && rest === '') {
					const body = JSON.parse((await readBodyBuffer(req, 64 * 1024)).toString('utf8') || '{}');
					const mem = SIZE_MEMORY_GB[body.class];
					if (!mem) {
						sendApiError(res, 400, 'invalid', 'class must be tiny, small, large or xl');
						return;
					}
					if (proj.state !== 'stopped') {
						sendApiError(res, 409, 'conflict', 'changing the class requires the project to be stopped');
						return;
					}
					proj.class = body.class;
					proj.vm = { mem_bytes: mem * 1024 * 1024 * 1024, vcpus: mem / 4 };
					sendJson(res, 200, proj);
					return;
				}
				if (req.method === 'GET' && rest === 'questions') {
					sendJson(res, 200, []);
					return;
				}
				if (req.method === 'POST' && rest === 'wake') {
					stats.wakes += 1;
					const behavior = wakeBehaviors.get(proj.slug);
					if (behavior?.delayMs > 0) {
						await new Promise((r) => setTimeout(r, behavior.delayMs));
					}
					if (behavior?.postWakeDialFailures > 0) {
						pendingPostWakeDialFailures.set(proj.slug, behavior.postWakeDialFailures);
					}
					proj.state = 'running';
					proj.resting = null;
					proj.mem_used_bytes = 1536 * 1024 * 1024;
					sendJson(res, 200, { ok: true, state: proj.state });
					return;
				}
				if (req.method === 'POST' && rest === 'freeze') {
					stats.freezes += 1;
					proj.state = 'running';
					proj.resting = { since: nowIso(), tier: 'frozen' };
					proj.mem_used_bytes = 0;
					sendJson(res, 200, { frozen: true, state: 'running' });
					return;
				}
				if (req.method === 'POST' && rest === 'pause') {
					proj.state = 'running';
					proj.resting = { since: nowIso(), tier: 'paused' };
					proj.mem_used_bytes = 128 * 1024 * 1024;
					sendJson(res, 200, { paused: true, state: 'running' });
					return;
				}
				if (req.method === 'POST' && rest === 'start') {
					proj.state = 'running';
					proj.resting = null;
					proj.started_at = nowIso();
					sendJson(res, 200, { op_id: '' });
					return;
				}
				if (req.method === 'POST' && rest === 'stop') {
					proj.state = 'stopped';
					proj.resting = null;
					proj.mem_used_bytes = 0;
					endStreams(proj.slug);
					sendJson(res, 200, { op_id: '' });
					return;
				}
				if (req.method === 'GET' && rest.startsWith('ops/')) {
					sendJson(res, 200, { id: rest.slice(4), state: 'done', project_state: proj.state });
					return;
				}
				if (req.method === 'POST' && (rest === 'workspace/stream-ticket' || rest === 'workspace/ticket')) {
					if (proj.state !== 'running' || proj.resting) {
						sendJson(res, 409, {
							error: `${proj.slug} is not running`,
							code: 'machine_not_running',
							state: proj.state,
							resting_tier: proj.resting?.tier || null
						});
						return;
					}
					const ticketVal = crypto.randomBytes(24).toString('hex');
					const expiresAt = Date.now() + 10 * 60_000;
					streamTickets.set(ticketVal, { projectId: proj.id, slug: proj.slug, expiresAt });
					res.setHeader('Set-Cookie', [
						`repose_ws_stream=${ticketVal}; Path=/v1/workspace/stream; HttpOnly; SameSite=Strict`,
						`repose_ws_stream_${proj.id}=${ticketVal}; Path=/v1/workspace/stream; HttpOnly; SameSite=Strict`
					]);
					sendJson(res, 200, {
						ok: true,
						events_path: `/v1/workspace/stream/events?project_id=${encodeURIComponent(proj.id)}`,
						pty_path: `/v1/workspace/stream/pty?project_id=${encodeURIComponent(proj.id)}`,
						expires_at: new Date(expiresAt).toISOString()
					});
					return;
				}
				if (rest.startsWith('workspace/')) {
					proxyWorkspaceToRealBackend(req, res, urlObj, proj, rest.slice('workspace/'.length));
					return;
				}
			}

			// SSH cert endpoints: fail fast cleanly (no SSH server in hermetic stub)
			if (pathname === '/v1/certs' || pathname.startsWith('/v1/ssh') || pathname.includes('/ssh')) {
				sendApiError(res, 503, 'ssh_unavailable', 'SSH is unavailable in stub mode');
				return;
			}

			sendApiError(res, 404, 'not_found', `Route not found: ${req.method} ${pathname}`);
		} catch (err) {
			sendApiError(res, 500, 'internal', err instanceof Error ? err.message : String(err));
		}
	});

	// Enforce Origin check on WebSocket upgrade to /v1/workspace/stream/pty as well.
	server.on('upgrade', (req, socket) => {
		const urlObj = new URL(req.url || '/', `http://${req.headers.host || '127.0.0.1'}`);
		const origin = String(req.headers.origin || '').trim();
		if (urlObj.pathname !== '/v1/workspace/stream/pty' || !origin || origin !== boundOrigin) {
			stats.originRejections += 1;
			socket.write('HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\nForbidden origin\n');
			socket.destroy();
			return;
		}
		socket.write('HTTP/1.1 501 Not Implemented\r\nConnection: close\r\n\r\n');
		socket.destroy();
	});

	await new Promise((resolve, reject) => {
		server.once('error', reject);
		server.listen(listenPort, host, () => {
			server.off('error', reject);
			resolve();
		});
	});

	const addr = server.address();
	const boundPort = typeof addr === 'object' && addr ? addr.port : listenPort;
	const baseUrl = `http://${host}:${boundPort}`;
	boundOrigin = baseUrl;

	let closed = false;

	return {
		host,
		port: boundPort,
		url: baseUrl,
		origin: boundOrigin,
		apiUrl: `${baseUrl}/v1`,
		token,
		workspaceBin,
		fixturePorts: {
			http: fixtureListeners.httpPort,
			tcp: fixtureListeners.tcpPort
		},
		repos: {
			'dogfood-a': backends.get('dogfood-a').repoDir,
			'dogfood-b': backends.get('dogfood-b').repoDir
		},
		ids: {
			userId,
			projAId,
			projBId,
			threadA1Id,
			threadA2Id,
			threadB1Id
		},
		pushSSEEvent,
		waitForSSEClient(slug, timeoutMs = 15_000) {
			if ((sseClients.get(slug)?.size || 0) > 0) return Promise.resolve();
			return new Promise((resolve, reject) => {
				const timer = setTimeout(() => {
					const list = sseWaiters.get(slug);
					if (list) {
						const idx = list.indexOf(onReady);
						if (idx >= 0) list.splice(idx, 1);
					}
					reject(new Error(`Timed out after ${timeoutMs}ms waiting for SSE client on ${slug}`));
				}, timeoutMs);
				const onReady = () => {
					clearTimeout(timer);
					resolve();
				};
				if (!sseWaiters.has(slug)) sseWaiters.set(slug, []);
				sseWaiters.get(slug).push(onReady);
			});
		},
		setWakeBehavior(slug, { delayMs = 0, postWakeDialFailures = 0 } = {}) {
			wakeBehaviors.set(slug, { delayMs, postWakeDialFailures });
		},
		setMachineResting(slug, tier) {
			const proj = findProject(slug);
			if (!proj) throw new Error(`Unknown machine: ${slug}`);
			if (!tier) {
				proj.state = 'running';
				proj.resting = null;
				proj.mem_used_bytes = 2048 * 1024 * 1024;
			} else {
				proj.state = 'running';
				proj.resting = { since: nowIso(), tier };
				proj.mem_used_bytes = 0;
				endStreams(slug);
			}
			return structuredClone(proj);
		},
		setFsRawFile,
		async getThread(tid, slug = 'dogfood-a') {
			const backend = backends.get(slug);
			if (!backend) return null;
			const res = await unixHttpRequest(backend.sockPath, {
				method: 'GET',
				reqPath: `/api/v1/machines/${encodeURIComponent(slug)}/threads/${encodeURIComponent(tid)}`
			});
			if (res.status !== 200) return null;
			const parsed = JSON.parse(res.body.toString('utf8'));
			return parsed.thread || parsed;
		},
		/**
		 * Triggers a REAL message turn directly against the compiled `repose-workspace`
		 * binary so real `EventBroker` streams `thread.delta` + `thread.updated` frames
		 * over the live SSE connection and persists the turn in `ThreadStore`.
		 */
		async pushLiveThreadUpdate(slug, tid, deltaText, { timeoutMs = 10_000 } = {}) {
			const backend = backends.get(slug);
			if (!backend) throw new Error(`Unknown machine backend: ${slug}`);

			let deliveredDelta = 0;
			let deliveredUpdate = 0;
			let doneResolve = null;
			const donePromise = new Promise((resolve) => {
				doneResolve = resolve;
			});

			const observer = (evSlug, evType, rawData) => {
				if (evSlug !== slug) return;
				if (evType === 'thread.delta') {
					if (!rawData || rawData.includes(tid)) {
						deliveredDelta += 1;
					}
				} else if (evType === 'thread.updated') {
					if (!rawData || rawData.includes(tid)) {
						deliveredUpdate += 1;
						try {
							const parsed = JSON.parse(rawData);
							const status = parsed?.payload?.status || parsed?.payload?.summary?.status;
							if (status === 'idle' && deliveredDelta >= 1 && doneResolve) {
								doneResolve();
							}
						} catch {
							// Keep waiting for idle update.
						}
					}
				}
			};
			sseEventListeners.add(observer);

			try {
				const payload = JSON.stringify({ text: `[live-echo] ${deltaText}` });
				const res = await unixHttpRequest(backend.sockPath, {
					method: 'POST',
					reqPath: `/api/v1/machines/${encodeURIComponent(slug)}/threads/${encodeURIComponent(tid)}/messages?view=delta`,
					headers: {
						'Content-Type': 'application/json',
						'Content-Length': String(Buffer.byteLength(payload))
					},
					body: payload
				});
				if (res.status < 200 || res.status >= 300) {
					throw new Error(
						`Real repose-workspace rejected pushLiveThreadUpdate (${res.status}): ${res.body.toString('utf8')}`
					);
				}
				const parsed = JSON.parse(res.body.toString('utf8'));
				const turnId = parsed?.turn?.id || '';

				await Promise.race([
					donePromise,
					new Promise((_, reject) =>
						setTimeout(
							() =>
								reject(
									new Error(
										`Timed out waiting for real repose-workspace SSE frames (delta=${deliveredDelta}, update=${deliveredUpdate})`
									)
								),
							timeoutMs
						)
					)
				]);

				return { deliveredDelta, deliveredUpdate, turnId };
			} finally {
				sseEventListeners.delete(observer);
			}
		},
		getWorkspaceState() {
			return structuredClone(workspaceState);
		},
		setWorkspaceState(revision, state) {
			workspaceState = {
				revision,
				updated_at: nowIso(),
				state: structuredClone(state)
			};
		},
		getStats() {
			return structuredClone(stats);
		},
		resetStats() {
			stats.totalRequests = 0;
			stats.byRoute = {};
			stats.originRejections = 0;
			stats.corsHeadersEmitted = 0;
			stats.attachmentsUploaded = 0;
			stats.attachmentsServed = 0;
			stats.fsRawServed = 0;
			stats.fsRawNotModified = 0;
			stats.workspaceStateGets = 0;
			stats.workspaceStatePuts = 0;
			stats.workspaceStateConflicts = 0;
			stats.wakes = 0;
			stats.freezes = 0;
			stats.projectCreates = [];
		},
		async close() {
			if (closed) return;
			closed = true;
			process.off('exit', emergencyCleanup);

			for (const set of sseClients.values()) {
				for (const client of set) {
					try {
						client.upReq.destroy();
					} catch {
						// Ignore.
					}
					try {
						client.res.end();
					} catch {
						// Ignore.
					}
				}
				set.clear();
			}

			try {
				server.closeAllConnections?.();
			} catch {
				// Ignore.
			}
			await new Promise((resolve) => server.close(() => resolve()));
			await fixtureListeners.close().catch(() => {});

			await Promise.all(Array.from(backends.values()).map((b) => stopChildProcess(b.proc, 2500)));
			fs.rmSync(tmpRoot, { recursive: true, force: true });
		}
	};
}

// Standalone CLI execution (used by `dogfood.mjs --mode stub` or manual debugging).
if (process.argv[1] && fileURLToPath(import.meta.url) === path.resolve(process.argv[1])) {
	const portIdx = process.argv.indexOf('--port');
	const port = portIdx >= 0 ? Number(process.argv[portIdx + 1] || 0) : 0;
	const tokenIdx = process.argv.indexOf('--token');
	const token = tokenIdx >= 0 ? process.argv[tokenIdx + 1] : undefined;

	startFakeCloudServer({ port, token })
		.then((srv) => {
			console.log(
				JSON.stringify({
					url: srv.url,
					apiUrl: srv.apiUrl,
					origin: srv.origin,
					token: srv.token,
					port: srv.port,
					workspaceBin: srv.workspaceBin,
					fixturePorts: srv.fixturePorts
				})
			);
			const shutdown = () => {
				void srv.close().finally(() => process.exit(0));
			};
			process.on('SIGINT', shutdown);
			process.on('SIGTERM', shutdown);
		})
		.catch((err) => {
			console.error(err);
			process.exit(1);
		});
}
