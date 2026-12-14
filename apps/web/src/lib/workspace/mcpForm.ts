import type {
	AgentKind,
	MCPServerItem,
	MCPServerSource,
	MCPTransport,
	MCPUpsertRequest
} from './types';

export type McpFormMode = 'remote' | 'stdio';
export type McpEnvKind = 'secret' | 'literal';

export interface McpHeaderRow {
	id: string;
	key: string;
	value: string;
}

export interface McpEnvRow {
	id: string;
	key: string;
	kind: McpEnvKind;
	value: string;
}

export interface McpFormDraft {
	name: string;
	mode: McpFormMode;
	remoteTransport: 'http' | 'sse';
	url: string;
	bearerSecret: string;
	headers: McpHeaderRow[];
	command: string;
	argsText: string;
	envRows: McpEnvRow[];
	enabled: boolean;
}

export const ALL_MCP_AGENTS: readonly AgentKind[] = [
	'claude',
	'codex',
	'gemini',
	'agy',
	'opencode',
	'pi'
];

const MCP_NAME_RE = /^[A-Za-z0-9_-]{1,64}$/;
const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const STRICT_REF_RE = /\$\{[A-Za-z_][A-Za-z0-9_]*\}/;
const STRICT_REF_GLOBAL_RE = /\$\{[A-Za-z_][A-Za-z0-9_]*\}/g;
const AUTH_REF_RE = /^(?:[A-Za-z][A-Za-z0-9_-]{0,31}\s+)?\$\{[A-Za-z_][A-Za-z0-9_]*\}$/;
const BEARER_REF_RE = /^Bearer \$\{([A-Za-z_][A-Za-z0-9_]*)\}$/;
const WHOLE_REF_RE = /^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$/;
const RAW_TOKEN_PREFIX_RE =
	/^(?:sk-[A-Za-z0-9_-]{8,}|sk_(?:live|test)_[A-Za-z0-9]{8,}|ghp_[A-Za-z0-9]{10,}|gho_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|glpat-[A-Za-z0-9_-]{10,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{20,}|AKIA[0-9A-Z]{16})$/;

const RESERVED_NAMES = new Set([
	'sync',
	'run',
	'status',
	'hold',
	'help',
	'relay',
	'add',
	'remove',
	'enable',
	'disable',
	'list',
	'connector',
	'git-credential'
]);

const SECRET_KEY_TOKENS = [
	'token',
	'secret',
	'password',
	'passwd',
	'credential',
	'cookie',
	'api_key',
	'apikey',
	'api-key',
	'auth'
];

/** Unique key for Svelte `#each` blocks, accounting for multi-checkout `.mcp.json` entries. */
export function mcpItemKey(item: Pick<MCPServerItem, 'name' | 'source' | 'checkout'>): string {
	return `${item.name}:${item.source}:${item.checkout ?? ''}`;
}

export function createEmptyMcpDraft(mode: McpFormMode = 'remote'): McpFormDraft {
	return {
		name: '',
		mode,
		remoteTransport: 'http',
		url: '',
		bearerSecret: '',
		headers: [],
		command: '',
		argsText: '',
		envRows: [],
		enabled: true
	};
}

export function validateMcpName(raw: string, managedNames?: ReadonlySet<string>): string | null {
	const name = raw.trim();
	if (!name) return 'Enter a server name.';
	if (!MCP_NAME_RE.test(name)) {
		return 'Use letters, digits, hyphens, or underscores (up to 64 characters).';
	}
	if (RESERVED_NAMES.has(name)) {
		return `"${name}" is reserved by repose-mcp.`;
	}
	if (managedNames?.has(name)) {
		return `"${name}" is managed by Repose and cannot be overwritten.`;
	}
	return null;
}

export function normalizeSecretNameInput(raw: string): string {
	const trimmed = raw.trim();
	const match = WHOLE_REF_RE.exec(trimmed);
	if (match) return match[1];
	return trimmed;
}

export function validateSecretName(raw: string): string | null {
	const cleaned = normalizeSecretNameInput(raw);
	if (!cleaned) return null;
	if (/\s/.test(cleaned) || /^bearer\s/i.test(cleaned) || RAW_TOKEN_PREFIX_RE.test(cleaned)) {
		return 'Enter a Repose secret name (like LINEAR_API_KEY), never a raw token.';
	}
	if (!ENV_NAME_RE.test(cleaned)) {
		return 'Secret names use uppercase letters, digits, and underscores (for example LINEAR_API_KEY).';
	}
	return null;
}

export function looksLikeSecretKey(key: string): boolean {
	const lower = key.toLowerCase();
	if (SECRET_KEY_TOKENS.some((tok) => lower.includes(tok))) return true;
	return lower.endsWith('_key') || lower.endsWith('-key');
}

function hasInvalidRefSyntax(val: string): boolean {
	if (!val.includes('${')) return false;
	return val.replace(STRICT_REF_GLOBAL_RE, '').includes('${');
}

function hasRawTokenOutsideRefs(val: string): boolean {
	const stripped = val.replace(STRICT_REF_GLOBAL_RE, ' ').trim();
	if (!stripped) return false;
	if (/^bearer\s+/i.test(stripped) && stripped.slice(7).trim() !== '') {
		return true;
	}
	for (const tok of stripped.split(/\s+/)) {
		if (RAW_TOKEN_PREFIX_RE.test(tok)) return true;
	}
	return false;
}

function hasNonTrivialLiteralOutsideRefs(val: string): boolean {
	const stripped = val.replace(STRICT_REF_GLOBAL_RE, '').trim().toLowerCase();
	if (!stripped) return false;
	return !['bearer', 'token', 'basic', 'apikey'].includes(stripped);
}

export function parseStdioArgs(input: string): string[] {
	const out: string[] = [];
	let cur = '';
	let quote: '"' | "'" | null = null;
	let inToken = false;

	for (let i = 0; i < input.length; i++) {
		const ch = input[i];
		if (quote) {
			if (ch === '\\' && quote === '"' && i + 1 < input.length) {
				cur += input[++i];
				continue;
			}
			if (ch === quote) {
				quote = null;
				continue;
			}
			cur += ch;
			continue;
		}
		if (ch === '"' || ch === "'") {
			quote = ch;
			inToken = true;
			continue;
		}
		if (/\s/.test(ch)) {
			if (inToken) {
				out.push(cur);
				cur = '';
				inToken = false;
			}
			continue;
		}
		cur += ch;
		inToken = true;
	}
	if (inToken) {
		out.push(cur);
	}
	return out;
}

export function formatStdioArgs(args?: string[]): string {
	if (!args || args.length === 0) return '';
	return args
		.map((arg) => {
			if (arg === '' || /[\s"'\\]/.test(arg)) {
				return `"${arg.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"`;
			}
			return arg;
		})
		.join(' ');
}

export function mcpItemToDraft(item: MCPServerItem): McpFormDraft {
	const isRemote = item.transport === 'http' || item.transport === 'sse';
	if (isRemote) {
		let bearerSecret = '';
		const headers: McpHeaderRow[] = [];
		let idx = 0;
		for (const [k, v] of Object.entries(item.headers ?? {})) {
			const bearerMatch = BEARER_REF_RE.exec(v);
			if (k.toLowerCase() === 'authorization' && bearerMatch && !bearerSecret) {
				bearerSecret = bearerMatch[1];
				continue;
			}
			headers.push({ id: `hdr-${idx++}`, key: k, value: v });
		}
		return {
			name: item.name,
			mode: 'remote',
			remoteTransport: item.transport === 'sse' ? 'sse' : 'http',
			url: item.url ?? '',
			bearerSecret,
			headers,
			command: '',
			argsText: '',
			envRows: [],
			enabled: item.enabled
		};
	}

	const envRows: McpEnvRow[] = [];
	let idx = 0;
	for (const [k, v] of Object.entries(item.env ?? {})) {
		const refMatch = WHOLE_REF_RE.exec(v);
		if (refMatch) {
			envRows.push({
				id: `env-${idx++}`,
				key: k,
				kind: 'secret',
				value: refMatch[1]
			});
		} else {
			envRows.push({
				id: `env-${idx++}`,
				key: k,
				kind: 'literal',
				value: v
			});
		}
	}
	return {
		name: item.name,
		mode: 'stdio',
		remoteTransport: 'http',
		url: '',
		bearerSecret: '',
		headers: [],
		command: item.command ?? '',
		argsText: formatStdioArgs(item.args),
		envRows,
		enabled: item.enabled
	};
}

export function buildMcpUpsertRequest(
	draft: McpFormDraft,
	managedNames?: ReadonlySet<string>
): { ok: true; request: MCPUpsertRequest } | { ok: false; error: string } {
	const nameErr = validateMcpName(draft.name, managedNames);
	if (nameErr) return { ok: false, error: nameErr };
	const name = draft.name.trim();

	if (draft.mode === 'remote') {
		const url = draft.url.trim();
		if (!url) return { ok: false, error: 'Enter the remote MCP server URL.' };
		if (hasInvalidRefSyntax(url)) {
			return {
				ok: false,
				error: 'Secret references in the URL must use strict ${SECRET_NAME} syntax without defaults.'
			};
		}
		try {
			const parsed = new URL(url.replace(STRICT_REF_GLOBAL_RE, 'placeholder'));
			if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
				return { ok: false, error: 'URL must start with https:// or http://.' };
			}
			if (parsed.username || parsed.password) {
				return {
					ok: false,
					error: 'Do not put credentials in the URL. Reference a Repose secret instead.'
				};
			}
			const qIdx = url.indexOf('?');
			if (qIdx >= 0) {
				const hashIdx = url.indexOf('#', qIdx);
				const rawQuery = hashIdx >= 0 ? url.slice(qIdx + 1, hashIdx) : url.slice(qIdx + 1);
				const params = new URLSearchParams(rawQuery);
				for (const [qk, qv] of params.entries()) {
					if (
						looksLikeSecretKey(qk) &&
						qv &&
						(!STRICT_REF_RE.test(qv) || hasNonTrivialLiteralOutsideRefs(qv))
					) {
						return {
							ok: false,
							error: `URL parameter "${qk}" must reference a Repose secret as \${SECRET_NAME}.`
						};
					}
					if (hasRawTokenOutsideRefs(qv)) {
						return {
							ok: false,
							error: `URL parameter "${qk}" looks like a raw token. Reference a Repose secret as \${SECRET_NAME}.`
						};
					}
				}
			}
		} catch {
			return { ok: false, error: 'Enter a valid http:// or https:// URL.' };
		}

		const headers: Record<string, string> = {};
		const bearerRaw = draft.bearerSecret.trim();
		if (bearerRaw) {
			const secErr = validateSecretName(bearerRaw);
			if (secErr) return { ok: false, error: secErr };
			headers['Authorization'] = `Bearer \${${normalizeSecretNameInput(bearerRaw)}}`;
		}

		for (const row of draft.headers) {
			const k = row.key.trim();
			const v = row.value.trim();
			if (!k && !v) continue;
			if (!k) return { ok: false, error: 'Header name is required.' };
			if (hasInvalidRefSyntax(v)) {
				return {
					ok: false,
					error: `Header "${k}" must use strict \${SECRET_NAME} syntax without defaults.`
				};
			}
			if (k.toLowerCase() === 'authorization' && v && !AUTH_REF_RE.test(v)) {
				return {
					ok: false,
					error: 'Authorization header must reference a Repose secret like Bearer ${SECRET_NAME}.'
				};
			}
			if (
				looksLikeSecretKey(k) &&
				v &&
				(!STRICT_REF_RE.test(v) || hasNonTrivialLiteralOutsideRefs(v))
			) {
				return {
					ok: false,
					error: `Header "${k}" must reference a Repose secret as \${SECRET_NAME}.`
				};
			}
			if (hasRawTokenOutsideRefs(v)) {
				return {
					ok: false,
					error: `Header "${k}" looks like a raw token. Reference a Repose secret as \${SECRET_NAME}.`
				};
			}
			headers[k] = v;
		}

		return {
			ok: true,
			request: {
				name,
				transport: draft.remoteTransport,
				url,
				headers: Object.keys(headers).length > 0 ? headers : undefined,
				enabled: draft.enabled
			}
		};
	}

	const command = draft.command.trim();
	if (!command) return { ok: false, error: 'Enter a command to launch the stdio server.' };
	if (hasInvalidRefSyntax(command)) {
		return {
			ok: false,
			error: 'Command references must use strict ${SECRET_NAME} syntax without defaults.'
		};
	}
	const args = parseStdioArgs(draft.argsText);
	for (const a of args) {
		if (hasInvalidRefSyntax(a)) {
			return {
				ok: false,
				error: 'Argument references must use strict ${SECRET_NAME} syntax without defaults.'
			};
		}
		if (hasRawTokenOutsideRefs(a)) {
			return {
				ok: false,
				error: 'Arguments must not contain raw tokens. Reference a Repose secret as ${SECRET_NAME}.'
			};
		}
	}

	const env: Record<string, string> = {};
	for (const row of draft.envRows) {
		const k = row.key.trim();
		const v = row.value.trim();
		if (!k && !v) continue;
		if (!k || !ENV_NAME_RE.test(k)) {
			return {
				ok: false,
				error: `Env key "${k || '(empty)'}" must use letters, digits, and underscores.`
			};
		}
		if (row.kind === 'secret') {
			if (!v) {
				return { ok: false, error: `Enter a Repose secret name for ${k}.` };
			}
			const secErr = validateSecretName(v);
			if (secErr) return { ok: false, error: secErr };
			env[k] = `\${${normalizeSecretNameInput(v)}}`;
		} else {
			if (hasInvalidRefSyntax(v)) {
				return {
					ok: false,
					error: `Env "${k}" must use strict \${SECRET_NAME} syntax without defaults.`
				};
			}
			if (
				looksLikeSecretKey(k) &&
				v &&
				(!STRICT_REF_RE.test(v) || hasNonTrivialLiteralOutsideRefs(v))
			) {
				return {
					ok: false,
					error: `Env "${k}" looks like a secret. Switch it to Secret mode and reference a Repose secret name.`
				};
			}
			if (hasRawTokenOutsideRefs(v)) {
				return {
					ok: false,
					error: `Env "${k}" looks like a raw token. Reference a Repose secret instead.`
				};
			}
			env[k] = v;
		}
	}

	return {
		ok: true,
		request: {
			name,
			transport: 'stdio',
			command,
			args: args.length > 0 ? args : undefined,
			env: Object.keys(env).length > 0 ? env : undefined,
			enabled: draft.enabled
		}
	};
}

export function mcpStatusLabel(status: MCPServerItem['status']): string {
	switch (status) {
		case 'ready':
			return 'Ready';
		case 'needs_grant':
			return 'Needs access';
		case 'needs_secret':
			return 'Missing secret';
		case 'disabled':
			return 'Disabled';
		default:
			return 'Unavailable';
	}
}

export function mcpSourceLabel(source: MCPServerSource): string {
	switch (source) {
		case 'connector':
			return 'Connector';
		case 'platform':
			return 'Built-in';
		case 'user':
			return 'User';
		case 'laptop':
			return 'Laptop';
		case 'forward':
			return 'Forwarded';
		case 'project':
			return 'Repo';
		default:
			return 'Local';
	}
}

export function mcpTransportLabel(transport: MCPTransport): string {
	switch (transport) {
		case 'http':
			return 'HTTP';
		case 'sse':
			return 'SSE';
		case 'stdio':
			return 'Stdio';
		default:
			return 'Connector';
	}
}

export function mcpAgentShortLabel(agent: AgentKind): string {
	switch (agent) {
		case 'claude':
			return 'Claude';
		case 'codex':
			return 'Codex';
		case 'gemini':
			return 'Gemini';
		case 'agy':
			return 'Agy';
		case 'opencode':
			return 'OpenCode';
		case 'pi':
			return 'pi';
	}
}
