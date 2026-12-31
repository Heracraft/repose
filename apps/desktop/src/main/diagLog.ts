import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

export const DEFAULT_MAX_LOG_BYTES = 512 * 1024; // 512 KB per file, 2 files max (<= 1 MB total)

// Patterns that could accidentally carry credentials, tokens, or emails.
// Never log prompts, tokens, emails, file paths inside guests, or terminal contents.
const SECRET_PATTERNS: readonly RegExp[] = [
	/\bBearer\s+[A-Za-z0-9._~+/-]+=*/gi,
	/\b(?:sk|pk|rk|ghp|gho|ghu|ghs|ghr|glpat|github_pat|xox[baprs])[-_][A-Za-z0-9_-]{8,}\b/g,
	/\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b/g,
	/\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/g,
	/\b(?:token|secret|password|apikey|api_key|authorization)=([^\s,&]+)/gi
];

/**
 * Redacts potential secrets/tokens/emails and trims control characters so
 * diagnostic logs strictly obey docs/ops/OBSERVABILITY.md.
 */
export function sanitizeLogText(input: string, maxLen = 240): string {
	let out = input.replace(/[\r\n\t]+/g, ' ').trim();
	for (const re of SECRET_PATTERNS) {
		out = out.replace(re, '[REDACTED]');
	}
	if (out.length > maxLen) {
		out = `${out.slice(0, maxLen - 3)}...`;
	}
	return out;
}

export function resolveDiagLogPath(userDataDir?: string): string {
	if (process.platform === 'linux') {
		const stateHome =
			process.env.XDG_STATE_HOME?.trim() || path.join(os.homedir(), '.local', 'state');
		return path.join(stateHome, 'repose-desktop', 'desktop.log');
	}
	if (userDataDir) {
		return path.join(userDataDir, 'logs', 'desktop.log');
	}
	return path.join(os.homedir(), '.local', 'state', 'repose-desktop', 'desktop.log');
}

export class DiagLogger {
	private readonly rotatedPath: string;

	constructor(
		readonly logPath: string,
		private readonly maxBytes = DEFAULT_MAX_LOG_BYTES
	) {
		this.rotatedPath = `${logPath}.1`;
	}

	log(event: string, fields?: Record<string, string | number | boolean | null | undefined>): void {
		const ts = new Date().toISOString();
		const cleanEvent = sanitizeLogText(event, 64);
		let suffix = '';
		if (fields) {
			const parts: string[] = [];
			for (const [k, v] of Object.entries(fields)) {
				if (v === undefined || v === null) continue;
				const key = k.replace(/[^A-Za-z0-9_.-]/g, '');
				if (!key) continue;
				const val = typeof v === 'string' ? sanitizeLogText(v, 160) : String(v);
				parts.push(`${key}=${val}`);
			}
			if (parts.length > 0) {
				suffix = ` ${parts.join(' ')}`;
			}
		}
		const line = `${ts} ${cleanEvent}${suffix}\n`;
		this.appendLine(line);
	}

	private appendLine(line: string): void {
		try {
			fs.mkdirSync(path.dirname(this.logPath), { recursive: true, mode: 0o700 });
			this.rotateIfNeeded(Buffer.byteLength(line, 'utf8'));
			fs.appendFileSync(this.logPath, line, { encoding: 'utf8', mode: 0o600 });
		} catch {
			// Diagnostic logging must never break app execution.
		}
	}

	private rotateIfNeeded(incomingBytes: number): void {
		try {
			const st = fs.statSync(this.logPath);
			if (st.size + incomingBytes > this.maxBytes) {
				try {
					fs.rmSync(this.rotatedPath, { force: true });
				} catch {
					// Ignore missing previous rotated file.
				}
				fs.renameSync(this.logPath, this.rotatedPath);
			}
		} catch {
			// File does not exist yet.
		}
	}

	readRecentLines(maxLines = 30): string[] {
		try {
			if (!fs.existsSync(this.logPath)) return [];
			const raw = fs.readFileSync(this.logPath, 'utf8');
			const lines = raw.split('\n').filter((l) => l.length > 0);
			return lines.slice(-maxLines);
		} catch {
			return [];
		}
	}
}

export interface DiagnosticSummaryInput {
	appVersion: string;
	electronVersion: string;
	chromeVersion: string;
	nodeVersion: string;
	platform: string;
	arch: string;
	osRelease: string;
	gpuMode?: string;
	daemonMode?: string;
	daemonVersion?: string;
	installMode?: string;
	selfUpdatable?: boolean;
	updateChannel?: string;
	updatePhase?: string;
	/** A failed update's code and step. Codes only: an error's own text can hold a path. */
	updateErrorCode?: string;
	updateErrorStep?: string;
	recentLogLines?: string[];
}

export function formatDiagnosticInfo(input: DiagnosticSummaryInput): string {
	const header = [
		`Repose Desktop ${input.appVersion}`,
		`Platform: ${input.platform} ${input.arch} (${input.osRelease})`,
		`Runtime: Electron ${input.electronVersion} · Chrome ${input.chromeVersion} · Node ${input.nodeVersion}`,
		...(input.gpuMode ? [`GPU/Ozone: ${sanitizeLogText(input.gpuMode, 160)}`] : []),
		...(input.daemonMode
			? [`Daemon: mode=${input.daemonMode} version=${input.daemonVersion || 'unknown'}`]
			: []),
		...(input.installMode
			? [
					`Updater: install=${input.installMode}` +
						(typeof input.selfUpdatable === 'boolean' ? ` self_updatable=${input.selfUpdatable}` : '') +
						` channel=${input.updateChannel || 'stable'} status=${input.updatePhase || 'idle'}` +
						(input.updateErrorCode ? ` code=${input.updateErrorCode}` : '') +
						(input.updateErrorStep ? ` step=${input.updateErrorStep}` : '')
				]
			: [])
	];

	const lines = input.recentLogLines ?? [];
	if (lines.length === 0) {
		return header.join('\n');
	}
	return `${header.join('\n')}\n\nRecent log:\n${lines.join('\n')}`;
}
