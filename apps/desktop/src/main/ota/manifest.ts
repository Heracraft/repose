import crypto from 'node:crypto';
import { fs } from './originalFs';
import { RELEASE_PUBKEY_PEM } from './releaseKey';

export type UpdateChannel = 'stable' | 'nightly';
export type PlatformArchKey = 'linux-x64' | 'linux-arm64' | 'darwin-arm64' | 'darwin-x64';

export const ALLOWED_DOWNLOAD_PREFIX = 'https://github.com/Heracraft/repose-desktop/releases/download/';
export const ALLOWED_NOTES_PREFIX = 'https://github.com/Heracraft/repose-desktop/releases/';
export const MAX_OTA_ASSET_BYTES = 256 * 1024 * 1024; // 256 MiB hard cap

export interface OtaAsset {
	url: string;
	sha256: string;
	size: number;
}

export interface OtaManifest {
	schema: 1;
	channel: UpdateChannel;
	version: string;
	seq: number;
	publishedAt: string;
	halt?: boolean;
	minVersion?: string;
	notesUrl?: string;
	assets: Partial<Record<PlatformArchKey, OtaAsset>>;
}

export class OtaManifestError extends Error {
	constructor(
		readonly code:
			| 'invalid_json'
			| 'invalid_schema'
			| 'invalid_signature'
			| 'channel_mismatch'
			| 'rollback_rejected'
			| 'halted'
			| 'invalid_asset',
		message: string
	) {
		super(message);
		this.name = 'OtaManifestError';
	}
}

const VALID_PLATFORM_KEYS = new Set<string>([
	'linux-x64',
	'linux-arm64',
	'darwin-arm64',
	'darwin-x64'
]);
const HEX_SHA256_RE = /^[0-9a-f]{64}$/;
const SAFE_VERSION_RE = /^v?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/;
const NO_WS_RE = /\s/;

export function currentPlatformArchKey(
	platform: NodeJS.Platform = process.platform,
	arch: string = process.arch
): PlatformArchKey | null {
	const key = `${platform}-${arch}`;
	return VALID_PLATFORM_KEYS.has(key) ? (key as PlatformArchKey) : null;
}

/**
 * Canonical plain-text signing payload covering every security-relevant field
 * in deterministic order (matching internal/machost/manifest.go's SignedText
 * philosophy so signature verification never depends on JSON formatting).
 */
export function formatSignedText(manifest: OtaManifest): string {
	const lines: string[] = [
		'repose-desktop-manifest v1',
		`channel ${manifest.channel}`,
		`version ${manifest.version}`,
		`seq ${manifest.seq}`,
		`published ${manifest.publishedAt}`,
		`halt ${manifest.halt ? 'true' : 'false'}`,
		`min_version ${manifest.minVersion ?? ''}`
	];

	const keys = Object.keys(manifest.assets).sort();
	for (const k of keys) {
		const asset = manifest.assets[k as PlatformArchKey];
		if (!asset) continue;
		lines.push(`asset ${k} ${asset.size} ${asset.sha256} ${asset.url}`);
	}

	return `${lines.join('\n')}\n`;
}

/**
 * Decodes either a raw DER ECDSA signature Buffer or a base64-encoded DER string.
 */
function decodeSignature(sig: Buffer | string): Buffer {
	if (Buffer.isBuffer(sig)) {
		// Accept raw DER bytes directly; if it looks like ASCII base64 text of a DER sig, decode it.
		if (sig.length > 0 && sig[0] === 0x30) {
			return sig;
		}
		const asText = sig.toString('utf8').trim();
		if (/^[A-Za-z0-9+/=]+$/.test(asText) && asText.length >= 64) {
			return Buffer.from(asText, 'base64');
		}
		return sig;
	}
	const trimmed = sig.trim();
	return Buffer.from(trimmed, 'base64');
}

export function verifyManifestSignature(
	manifest: OtaManifest,
	signature: Buffer | string,
	pubKeyPem: string = RELEASE_PUBKEY_PEM
): boolean {
	try {
		const sigBuf = decodeSignature(signature);
		if (sigBuf.length === 0) return false;
		const payload = Buffer.from(formatSignedText(manifest), 'utf8');
		return crypto.verify('sha256', payload, pubKeyPem, sigBuf);
	} catch {
		return false;
	}
}

export interface VerifyManifestOptions {
	expectedChannel?: UpdateChannel;
	lastSeq?: number;
	pubKeyPem?: string;
	/** Allows localhost/custom origins strictly for automated tests. */
	allowCustomUrlOrigin?: boolean;
}

export function parseAndVerifyManifest(
	rawJson: string | Buffer,
	signature: Buffer | string,
	opts: VerifyManifestOptions = {}
): OtaManifest {
	let parsed: unknown;
	try {
		parsed = JSON.parse(Buffer.isBuffer(rawJson) ? rawJson.toString('utf8') : rawJson);
	} catch {
		throw new OtaManifestError('invalid_json', 'OTA manifest is not valid JSON');
	}

	if (!parsed || typeof parsed !== 'object') {
		throw new OtaManifestError('invalid_schema', 'OTA manifest must be an object');
	}

	const rec = parsed as Record<string, unknown>;
	if (rec.schema !== 1) {
		throw new OtaManifestError('invalid_schema', `Unsupported OTA manifest schema: ${String(rec.schema)}`);
	}
	if (rec.channel !== 'stable' && rec.channel !== 'nightly') {
		throw new OtaManifestError('invalid_schema', `Invalid OTA channel: ${String(rec.channel)}`);
	}
	if (typeof rec.version !== 'string' || !SAFE_VERSION_RE.test(rec.version) || rec.version.length > 64) {
		throw new OtaManifestError('invalid_schema', `Invalid OTA version: ${String(rec.version)}`);
	}
	if (typeof rec.seq !== 'number' || !Number.isInteger(rec.seq) || rec.seq < 0) {
		throw new OtaManifestError('invalid_schema', `Invalid OTA sequence number: ${String(rec.seq)}`);
	}
	if (typeof rec.publishedAt !== 'string' || rec.publishedAt.length === 0 || NO_WS_RE.test(rec.publishedAt)) {
		throw new OtaManifestError('invalid_schema', 'Invalid OTA publishedAt timestamp');
	}
	if (rec.halt !== undefined && typeof rec.halt !== 'boolean') {
		throw new OtaManifestError('invalid_schema', 'Invalid OTA halt flag');
	}
	if (rec.minVersion !== undefined) {
		if (typeof rec.minVersion !== 'string' || (rec.minVersion !== '' && !SAFE_VERSION_RE.test(rec.minVersion))) {
			throw new OtaManifestError('invalid_schema', 'Invalid OTA minVersion');
		}
	}
	let validatedNotesUrl: string | undefined;
	if (rec.notesUrl !== undefined) {
		if (typeof rec.notesUrl !== 'string') {
			throw new OtaManifestError('invalid_schema', 'Invalid OTA notesUrl');
		}
		if (rec.notesUrl.length > 0) {
			if (NO_WS_RE.test(rec.notesUrl) || !rec.notesUrl.startsWith(ALLOWED_NOTES_PREFIX)) {
				throw new OtaManifestError(
					'invalid_schema',
					`OTA notesUrl must start with ${ALLOWED_NOTES_PREFIX}`
				);
			}
			let parsedNotes: URL;
			try {
				parsedNotes = new URL(rec.notesUrl);
			} catch {
				throw new OtaManifestError('invalid_schema', 'Invalid OTA notesUrl');
			}
			if (
				parsedNotes.protocol !== 'https:' ||
				parsedNotes.origin !== 'https://github.com' ||
				!parsedNotes.pathname.startsWith('/Heracraft/repose-desktop/releases/')
			) {
				throw new OtaManifestError(
					'invalid_schema',
					`OTA notesUrl must start with ${ALLOWED_NOTES_PREFIX}`
				);
			}
			validatedNotesUrl = rec.notesUrl;
		}
	}
	if (!rec.assets || typeof rec.assets !== 'object' || Array.isArray(rec.assets)) {
		throw new OtaManifestError('invalid_schema', 'OTA manifest missing assets object');
	}

	const rawAssets = rec.assets as Record<string, unknown>;
	const assets: Partial<Record<PlatformArchKey, OtaAsset>> = {};
	for (const [k, v] of Object.entries(rawAssets)) {
		if (!VALID_PLATFORM_KEYS.has(k)) {
			throw new OtaManifestError('invalid_asset', `Unknown platform asset key: ${k}`);
		}
		if (!v || typeof v !== 'object') {
			throw new OtaManifestError('invalid_asset', `Malformed asset entry for ${k}`);
		}
		const a = v as Record<string, unknown>;
		if (typeof a.url !== 'string' || a.url.length === 0 || NO_WS_RE.test(a.url)) {
			throw new OtaManifestError('invalid_asset', `Invalid asset URL for ${k}`);
		}
		if (typeof a.sha256 !== 'string' || !HEX_SHA256_RE.test(a.sha256)) {
			throw new OtaManifestError('invalid_asset', `Invalid SHA-256 hex for ${k}`);
		}
		if (
			typeof a.size !== 'number' ||
			!Number.isInteger(a.size) ||
			a.size <= 0 ||
			a.size > MAX_OTA_ASSET_BYTES
		) {
			throw new OtaManifestError(
				'invalid_asset',
				`Asset size out of bounds for ${k} (max ${MAX_OTA_ASSET_BYTES} bytes)`
			);
		}
		if (!opts.allowCustomUrlOrigin) {
			if (!a.url.startsWith(ALLOWED_DOWNLOAD_PREFIX)) {
				throw new OtaManifestError(
					'invalid_asset',
					`Asset URL for ${k} must start with ${ALLOWED_DOWNLOAD_PREFIX}`
				);
			}
			let parsedAsset: URL;
			try {
				parsedAsset = new URL(a.url);
			} catch {
				throw new OtaManifestError('invalid_asset', `Invalid asset URL for ${k}`);
			}
			if (
				parsedAsset.protocol !== 'https:' ||
				parsedAsset.origin !== 'https://github.com' ||
				!parsedAsset.pathname.startsWith('/Heracraft/repose-desktop/releases/download/')
			) {
				throw new OtaManifestError(
					'invalid_asset',
					`Asset URL for ${k} must start with ${ALLOWED_DOWNLOAD_PREFIX}`
				);
			}
		}
		assets[k as PlatformArchKey] = {
			url: a.url,
			sha256: a.sha256,
			size: a.size
		};
	}

	const manifest: OtaManifest = {
		schema: 1,
		channel: rec.channel,
		version: rec.version.replace(/^v/, ''),
		seq: rec.seq,
		publishedAt: rec.publishedAt,
		...(rec.halt ? { halt: true } : {}),
		...(rec.minVersion ? { minVersion: rec.minVersion } : {}),
		...(validatedNotesUrl ? { notesUrl: validatedNotesUrl } : {}),
		assets
	};

	// Verify ECDSA P-256 signature BEFORE trusting or acting on any field.
	const signedManifestForVerify: OtaManifest = {
		...manifest,
		version: rec.version // preserve exact signed string representation
	};
	const sigOk = verifyManifestSignature(
		signedManifestForVerify,
		signature,
		opts.pubKeyPem ?? RELEASE_PUBKEY_PEM
	);
	if (!sigOk) {
		throw new OtaManifestError(
			'invalid_signature',
			'OTA manifest signature failed verification against pinned release key'
		);
	}

	if (opts.expectedChannel && manifest.channel !== opts.expectedChannel) {
		throw new OtaManifestError(
			'channel_mismatch',
			`OTA manifest channel ${manifest.channel} does not match expected ${opts.expectedChannel}`
		);
	}

	const minSeq = opts.lastSeq ?? 0;
	if (manifest.seq < minSeq) {
		throw new OtaManifestError(
			'rollback_rejected',
			`OTA manifest seq ${manifest.seq} is older than persisted seq ${minSeq}`
		);
	}

	if (manifest.halt) {
		throw new OtaManifestError('halted', `OTA rollout for ${manifest.version} is halted`);
	}

	return manifest;
}

interface ParsedSemver {
	major: number;
	minor: number;
	patch: number;
	prerelease: string[];
}

function parseSemver(raw: string): ParsedSemver | null {
	const cleaned = raw.trim().replace(/^v/, '');
	const [core, ...preParts] = cleaned.split('-');
	const nums = core.split('.');
	if (nums.length < 2 || nums.length > 3) return null;
	const major = Number(nums[0]);
	const minor = Number(nums[1]);
	const patch = nums.length === 3 ? Number(nums[2]) : 0;
	if (!Number.isInteger(major) || !Number.isInteger(minor) || !Number.isInteger(patch)) {
		return null;
	}
	const prerelease = preParts.length > 0 ? preParts.join('-').split('.') : [];
	return { major, minor, patch, prerelease };
}

/**
 * Compares two semver strings (with optional leading "v" and prerelease tags).
 * Returns >0 if a > b, <0 if a < b, 0 if equal.
 */
export function compareVersion(a: string, b: string): number {
	const pa = parseSemver(a);
	const pb = parseSemver(b);
	if (!pa || !pb) {
		return a.localeCompare(b);
	}
	if (pa.major !== pb.major) return pa.major > pb.major ? 1 : -1;
	if (pa.minor !== pb.minor) return pa.minor > pb.minor ? 1 : -1;
	if (pa.patch !== pb.patch) return pa.patch > pb.patch ? 1 : -1;

	const aPre = pa.prerelease;
	const bPre = pb.prerelease;
	if (aPre.length === 0 && bPre.length === 0) return 0;
	if (aPre.length === 0) return 1; // Release beats prerelease.
	if (bPre.length === 0) return -1;

	const len = Math.max(aPre.length, bPre.length);
	for (let i = 0; i < len; i += 1) {
		if (i >= aPre.length) return -1;
		if (i >= bPre.length) return 1;
		const x = aPre[i];
		const y = bPre[i];
		if (x === y) continue;
		const xNum = /^\d+$/.test(x);
		const yNum = /^\d+$/.test(y);
		if (xNum && yNum) {
			const diff = BigInt(x) - BigInt(y);
			return diff > 0n ? 1 : -1;
		}
		if (xNum !== yNum) return xNum ? -1 : 1;
		return x < y ? -1 : 1;
	}
	return 0;
}

export function sha256HexBuffer(buf: Buffer): string {
	return crypto.createHash('sha256').update(buf).digest('hex');
}

export function verifyFileSha256(filePath: string, expectedHex: string): Promise<boolean> {
	const normalizedExpected = expectedHex.trim().toLowerCase();
	if (!HEX_SHA256_RE.test(normalizedExpected)) {
		return Promise.resolve(false);
	}
	return new Promise<boolean>((resolve, reject) => {
		const hash = crypto.createHash('sha256');
		const stream = fs.createReadStream(filePath);
		stream.on('data', (chunk) => hash.update(chunk));
		stream.on('error', reject);
		stream.on('end', () => {
			const actual = hash.digest('hex');
			resolve(
				actual.length === normalizedExpected.length &&
					crypto.timingSafeEqual(Buffer.from(actual), Buffer.from(normalizedExpected))
			);
		});
	});
}
