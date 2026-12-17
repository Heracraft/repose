#!/usr/bin/env node
/**
 * Generate and ECDSA P-256 sign a Repose Desktop OTA manifest (`manifest.json`
 * and `manifest.json.sig`).
 *
 * The signed canonical payload matches `formatSignedText` in
 * `apps/desktop/src/main/ota/manifest.ts` byte-for-byte.
 */
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const VALID_CHANNELS = new Set(['stable', 'nightly']);
const VALID_PLATFORM_KEYS = new Set(['linux-x64', 'linux-arm64', 'darwin-arm64', 'darwin-x64']);
const SAFE_VERSION_RE = /^v?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/;

export function formatSignedText(manifest) {
	const lines = [
		'repose-desktop-manifest v1',
		`channel ${manifest.channel}`,
		`version ${manifest.version}`,
		`seq ${manifest.seq}`,
		`published ${manifest.publishedAt}`,
		`halt ${manifest.halt ? 'true' : 'false'}`,
		`min_version ${manifest.minVersion ?? ''}`
	];
	for (const key of Object.keys(manifest.assets).sort()) {
		const asset = manifest.assets[key];
		if (!asset) continue;
		lines.push(`asset ${key} ${asset.size} ${asset.sha256} ${asset.url}`);
	}
	return `${lines.join('\n')}\n`;
}

export function sha256File(filePath) {
	const data = fs.readFileSync(filePath);
	const sha256 = crypto.createHash('sha256').update(data).digest('hex');
	return { sha256, size: data.length };
}

export function buildAndSignManifest(opts) {
	const channel = String(opts.channel || '').trim();
	if (!VALID_CHANNELS.has(channel)) {
		throw new Error(`Invalid --channel "${channel}" (want stable or nightly)`);
	}

	const rawVersion = String(opts.version || '').trim();
	if (!SAFE_VERSION_RE.test(rawVersion) || rawVersion.length > 64) {
		throw new Error(`Invalid --version "${rawVersion}"`);
	}
	const version = rawVersion.replace(/^v/, '');

	const seq = Number(opts.seq);
	if (!Number.isInteger(seq) || seq < 0) {
		throw new Error(`Invalid --seq "${String(opts.seq)}" (want non-negative integer)`);
	}

	const publishedAt = (opts.publishedAt || new Date().toISOString().replace(/\.\d{3}Z$/, 'Z')).trim();
	if (!publishedAt || /\s/.test(publishedAt)) {
		throw new Error(`Invalid --published-at "${publishedAt}"`);
	}

	if (opts.minVersion !== undefined && opts.minVersion !== '') {
		if (!SAFE_VERSION_RE.test(opts.minVersion)) {
			throw new Error(`Invalid --min-version "${opts.minVersion}"`);
		}
	}

	const assetEntries = opts.assets || [];
	if (assetEntries.length === 0) {
		throw new Error('At least one --asset <platform-arch>=<file>::<url> is required');
	}

	const sortedAssets = {};
	const orderedKeys = [];
	const tempAssets = {};
	for (const entry of assetEntries) {
		if (!VALID_PLATFORM_KEYS.has(entry.platform)) {
			throw new Error(`Unknown platform key "${entry.platform}"`);
		}
		if (!entry.url || /\s/.test(entry.url)) {
			throw new Error(`Invalid URL for ${entry.platform}: "${entry.url}"`);
		}
		const { sha256, size } = sha256File(entry.filePath);
		if (size <= 0) {
			throw new Error(`Asset file is empty: ${entry.filePath}`);
		}
		tempAssets[entry.platform] = { url: entry.url, sha256, size };
		orderedKeys.push(entry.platform);
	}
	for (const k of orderedKeys.sort()) {
		sortedAssets[k] = tempAssets[k];
	}

	const manifest = {
		schema: 1,
		channel,
		version,
		seq,
		publishedAt,
		...(opts.halt ? { halt: true } : {}),
		...(opts.minVersion ? { minVersion: opts.minVersion } : {}),
		...(opts.notesUrl ? { notesUrl: opts.notesUrl } : {}),
		assets: sortedAssets
	};

	const signedText = formatSignedText(manifest);
	const payload = Buffer.from(signedText, 'utf8');
	const signatureDer = crypto.sign('sha256', payload, opts.privateKeyPem);

	const verifyKey = opts.publicKeyPem || crypto.createPublicKey(opts.privateKeyPem);
	const ok = crypto.verify('sha256', payload, verifyKey, signatureDer);
	if (!ok) {
		throw new Error('Self-verification of ECDSA P-256 signature failed against public key');
	}

	const manifestJson = `${JSON.stringify(manifest, null, 2)}\n`;
	return { manifest, manifestJson, signedText, signatureDer };
}

function parseAssetArg(raw, baseUrl) {
	const eq = raw.indexOf('=');
	if (eq <= 0) {
		throw new Error(`Malformed --asset "${raw}" (expected <platform-arch>=<file>[::<url>])`);
	}
	const platform = raw.slice(0, eq).trim();
	const rest = raw.slice(eq + 1);
	const sep = rest.indexOf('::');
	let filePath;
	let url;
	if (sep >= 0) {
		filePath = rest.slice(0, sep).trim();
		url = rest.slice(sep + 2).trim();
	} else {
		filePath = rest.trim();
		if (!baseUrl) {
			throw new Error(`--asset "${raw}" omits ::<url> and no --base-url was given`);
		}
		url = `${baseUrl.replace(/\/$/, '')}/${path.basename(filePath)}`;
	}
	return { platform, filePath, url };
}

function parseCliArgs(argv) {
	const parsed = {
		channel: '',
		version: '',
		seq: '',
		publishedAt: '',
		minVersion: '',
		notesUrl: '',
		halt: false,
		baseUrl: '',
		keyPath: '',
		pubkeyPath: '',
		outDir: '',
		outManifest: '',
		outSig: '',
		rawAssets: []
	};

	const nextVal = (flag, i) => {
		if (i + 1 >= argv.length) {
			throw new Error(`${flag} requires a value`);
		}
		return argv[i + 1];
	};

	for (let i = 0; i < argv.length; i += 1) {
		const arg = argv[i];
		switch (arg) {
			case '--channel':
				parsed.channel = nextVal(arg, i);
				i += 1;
				break;
			case '--version':
				parsed.version = nextVal(arg, i);
				i += 1;
				break;
			case '--seq':
				parsed.seq = nextVal(arg, i);
				i += 1;
				break;
			case '--published-at':
				parsed.publishedAt = nextVal(arg, i);
				i += 1;
				break;
			case '--min-version':
				parsed.minVersion = nextVal(arg, i);
				i += 1;
				break;
			case '--notes-url':
				parsed.notesUrl = nextVal(arg, i);
				i += 1;
				break;
			case '--halt':
				parsed.halt = true;
				break;
			case '--base-url':
				parsed.baseUrl = nextVal(arg, i);
				i += 1;
				break;
			case '--asset':
				parsed.rawAssets.push(nextVal(arg, i));
				i += 1;
				break;
			case '--key':
				parsed.keyPath = nextVal(arg, i);
				i += 1;
				break;
			case '--pubkey':
				parsed.pubkeyPath = nextVal(arg, i);
				i += 1;
				break;
			case '--out-dir':
				parsed.outDir = nextVal(arg, i);
				i += 1;
				break;
			case '--out-manifest':
				parsed.outManifest = nextVal(arg, i);
				i += 1;
				break;
			case '--out-sig':
				parsed.outSig = nextVal(arg, i);
				i += 1;
				break;
			default:
				throw new Error(`Unknown argument: ${arg}`);
		}
	}
	return parsed;
}

function main() {
	const args = parseCliArgs(process.argv.slice(2));
	if (!args.keyPath) {
		throw new Error('--key <private-key.pem> is required');
	}
	const privateKeyPem = fs.readFileSync(args.keyPath, 'utf8');
	const publicKeyPem = args.pubkeyPath ? fs.readFileSync(args.pubkeyPath, 'utf8') : undefined;
	const assets = args.rawAssets.map((raw) => parseAssetArg(raw, args.baseUrl));

	const result = buildAndSignManifest({
		channel: args.channel,
		version: args.version,
		seq: args.seq,
		publishedAt: args.publishedAt || undefined,
		minVersion: args.minVersion || undefined,
		notesUrl: args.notesUrl || undefined,
		halt: args.halt,
		assets,
		privateKeyPem,
		publicKeyPem
	});

	const outManifest =
		args.outManifest || (args.outDir ? path.join(args.outDir, 'manifest.json') : '');
	const outSig =
		args.outSig || (args.outDir ? path.join(args.outDir, 'manifest.json.sig') : '');
	if (!outManifest || !outSig) {
		throw new Error('Specify --out-dir or both --out-manifest and --out-sig');
	}

	fs.mkdirSync(path.dirname(outManifest), { recursive: true });
	fs.mkdirSync(path.dirname(outSig), { recursive: true });
	fs.writeFileSync(outManifest, result.manifestJson, { mode: 0o644 });
	fs.writeFileSync(outSig, result.signatureDer, { mode: 0o644 });

	process.stdout.write(
		`Signed manifest ${result.manifest.channel} v${result.manifest.version} (seq ${result.manifest.seq}) -> ${outManifest} + ${outSig}\n`
	);
}

const isMain =
	process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href;
if (isMain) {
	try {
		main();
	} catch (err) {
		process.stderr.write(`sign-manifest: ${err instanceof Error ? err.message : String(err)}\n`);
		process.exit(1);
	}
}
