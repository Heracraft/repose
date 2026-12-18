export interface ParsedFileHref {
	path: string;
	startLine?: number;
	endLine?: number;
}

export interface FrontmatterEntry {
	key: string;
	value: string;
}

export interface ParsedMarkdownFrontmatter {
	entries: FrontmatterEntry[];
	body: string;
}

export interface MarkdownHeading {
	level: number;
	text: string;
	slug: string;
}

export interface DelimitedTableResult {
	headers: string[];
	rows: string[][];
	totalRows: number;
	truncated: boolean;
}

export type StructuredJsonResult =
	| { ok: true; value: unknown; isJsonl: boolean }
	| { ok: false; reason: 'too_large' | 'invalid'; message: string };

const MAX_STRUCTURED_JSON_BYTES = 250 * 1024;
const DEFAULT_MAX_DELIMITED_ROWS = 2000;

/**
 * Parses file:// URLs, workspace paths, and line range anchors:
 * - file:///a/b.ts#L10
 * - file:///a/b.ts#L10-L25
 * - file:///a/b.ts#10-25
 * - a/b.ts:10
 * - a/b.ts:10-25
 * - a/b.ts:10:4
 */
export function parseFileHref(rawHref: string): ParsedFileHref {
	let cleaned = (rawHref ?? '').trim();
	if (!cleaned) return { path: '' };

	if (/^file:\/\//i.test(cleaned)) {
		cleaned = cleaned.replace(/^file:\/\//i, '');
		if (/^localhost\//i.test(cleaned)) {
			cleaned = cleaned.slice('localhost'.length);
		}
		try {
			cleaned = decodeURIComponent(cleaned);
		} catch {
			// Preserve raw value if malformed percent-encoding.
		}
	}

	let startLine: number | undefined;
	let endLine: number | undefined;

	// 1. Hash anchor: #L10, #L10-L25, #L10-25, #10-25
	const hashIdx = cleaned.indexOf('#');
	if (hashIdx >= 0) {
		const frag = cleaned.slice(hashIdx + 1);
		cleaned = cleaned.slice(0, hashIdx);
		const m = /^L?(\d+)(?:-L?(\d+))?$/i.exec(frag.trim());
		if (m) {
			const s = Number(m[1]);
			const e = m[2] ? Number(m[2]) : undefined;
			if (Number.isInteger(s) && s > 0) {
				startLine = s;
				if (e !== undefined && Number.isInteger(e) && e > 0) {
					endLine = e;
				}
			}
		}
	}

	// 2. Colon anchor when no hash line anchor was found: path:10, path:10-25, path:10:4
	if (startLine === undefined) {
		const colonMatch = /:(\d+)(?:-(\d+)|:(\d+))?$/.exec(cleaned);
		if (colonMatch) {
			const candidatePath = cleaned.slice(0, colonMatch.index);
			if (candidatePath.length > 0) {
				const s = Number(colonMatch[1]);
				const e = colonMatch[2] ? Number(colonMatch[2]) : undefined;
				if (Number.isInteger(s) && s > 0) {
					cleaned = candidatePath;
					startLine = s;
					if (e !== undefined && Number.isInteger(e) && e > 0) {
						endLine = e;
					}
				}
			}
		}
	}

	if (startLine !== undefined && endLine !== undefined && endLine < startLine) {
		const tmp = startLine;
		startLine = endLine;
		endLine = tmp;
	}

	return {
		path: cleaned,
		...(startLine !== undefined ? { startLine } : {}),
		...(endLine !== undefined ? { endLine } : {})
	};
}

export function formatFileAnchor(path: string, startLine?: number, endLine?: number): string {
	if (!startLine || startLine <= 0) return path;
	if (endLine && endLine > startLine) {
		return `${path}#L${startLine}-L${endLine}`;
	}
	return `${path}#L${startLine}`;
}

export function formatFileQuote(displayPath: string, startLine?: number, endLine?: number): string {
	if (!startLine || startLine <= 0) return `@${displayPath} `;
	if (endLine && endLine > startLine) {
		return `@${displayPath}:L${startLine}-L${endLine} `;
	}
	return `@${displayPath}:L${startLine} `;
}

function unquoteYamlScalar(raw: string): string {
	const trimmed = raw.trim();
	if (trimmed.length >= 2) {
		const first = trimmed[0];
		const last = trimmed[trimmed.length - 1];
		if ((first === '"' && last === '"') || (first === "'" && last === "'")) {
			const inner = trimmed.slice(1, -1);
			return first === '"' ? inner.replace(/\\"/g, '"').replace(/\\\\/g, '\\') : inner;
		}
	}
	return trimmed;
}

function formatFrontmatterKey(key: string): string {
	const clean = key.trim().replace(/[_-]+/g, ' ');
	if (!clean) return key;
	return clean.charAt(0).toUpperCase() + clean.slice(1);
}

/**
 * Extracts a leading YAML frontmatter block (`---\n...\n---`) into a flat
 * key/value metadata table and returns the remaining Markdown body.
 */
export function parseMarkdownFrontmatter(md: string): ParsedMarkdownFrontmatter {
	if (!md) return { entries: [], body: '' };
	const normalized = md.replace(/^\uFEFF/, '');
	const match = /^---[ \t]*\r?\n([\s\S]*?)\r?\n---[ \t]*(?:\r?\n|$)/.exec(normalized);
	if (!match) {
		return { entries: [], body: md };
	}

	const rawYaml = match[1];
	const body = normalized.slice(match[0].length);
	const lines = rawYaml.split(/\r?\n/);
	const entries: FrontmatterEntry[] = [];

	let currentKey: string | null = null;
	let currentItems: string[] = [];

	const flushCurrent = () => {
		if (currentKey !== null) {
			const val = currentItems.join(', ').trim();
			if (val) {
				entries.push({ key: formatFrontmatterKey(currentKey), value: val });
			}
			currentKey = null;
			currentItems = [];
		}
	};

	for (const line of lines) {
		const trimmed = line.trim();
		if (!trimmed || trimmed.startsWith('#')) continue;

		// Indented list item or continuation line for the active key.
		if (/^[ \t]+/.test(line) && currentKey !== null) {
			if (trimmed.startsWith('- ')) {
				currentItems.push(unquoteYamlScalar(trimmed.slice(2)));
			} else {
				currentItems.push(unquoteYamlScalar(trimmed));
			}
			continue;
		}

		const kv = /^([A-Za-z0-9_.-]+)\s*:\s*(.*)$/.exec(line);
		if (!kv) {
			// Not valid simple YAML frontmatter; bail gracefully and leave original md untouched.
			if (entries.length === 0 && currentKey === null) {
				return { entries: [], body: md };
			}
			continue;
		}

		flushCurrent();
		const key = kv[1];
		const rawVal = kv[2].trim();
		if (rawVal === '' || rawVal === '|' || rawVal === '>') {
			currentKey = key;
			currentItems = [];
		} else if (rawVal.startsWith('[') && rawVal.endsWith(']')) {
			const inner = rawVal
				.slice(1, -1)
				.split(',')
				.map((part) => unquoteYamlScalar(part))
				.filter(Boolean)
				.join(', ');
			entries.push({ key: formatFrontmatterKey(key), value: inner });
		} else {
			entries.push({ key: formatFrontmatterKey(key), value: unquoteYamlScalar(rawVal) });
		}
	}

	flushCurrent();

	if (entries.length === 0) {
		return { entries: [], body: md };
	}

	return { entries, body };
}

export function slugifyHeading(text: string): string {
	const slug = text
		.toLowerCase()
		.replace(/[`*_~]/g, '')
		.replace(/[^a-z0-9\s-]/g, '')
		.trim()
		.replace(/\s+/g, '-')
		.replace(/-+/g, '-');
	return slug || 'section';
}

function stripInlineMarkdown(raw: string): string {
	return raw
		.replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
		.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
		.replace(/`([^`]+)`/g, '$1')
		.replace(/\*\*([^*]+)\*\*/g, '$1')
		.replace(/__([^_]+)__/g, '$1')
		.replace(/\*([^*]+)\*/g, '$1')
		.replace(/_([^_]+)_/g, '$1')
		.replace(/~~([^~]+)~~/g, '$1')
		.replace(/\s+#+\s*$/, '')
		.trim();
}

/**
 * Extracts ATX headings (`#` .. `####`) outside fenced code blocks and YAML
 * frontmatter with deterministic deduplicated slugs.
 */
export function extractMarkdownHeadings(md: string): MarkdownHeading[] {
	if (!md) return [];
	const { body } = parseMarkdownFrontmatter(md);
	const lines = body.replace(/\r\n/g, '\n').split('\n');
	const headings: MarkdownHeading[] = [];
	const seenSlugs = new Map<string, number>();

	let fenceChar: string | null = null;
	let fenceLen = 0;

	for (const line of lines) {
		const fenceMatch = /^\s{0,3}(`{3,}|~{3,})(.*)$/.exec(line);
		if (fenceMatch) {
			const marker = fenceMatch[1];
			const rest = fenceMatch[2] ?? '';
			if (!fenceChar) {
				if (marker[0] !== '`' || !rest.includes('`')) {
					fenceChar = marker[0];
					fenceLen = marker.length;
				}
			} else if (marker[0] === fenceChar && marker.length >= fenceLen && rest.trim() === '') {
				fenceChar = null;
				fenceLen = 0;
			}
			continue;
		}
		if (fenceChar) continue;

		const hMatch = /^\s{0,3}(#{1,4})\s+(.+?)\s*$/.exec(line);
		if (!hMatch) continue;
		const level = hMatch[1].length;
		const text = stripInlineMarkdown(hMatch[2]);
		if (!text) continue;

		const baseSlug = slugifyHeading(text);
		const prevCount = seenSlugs.get(baseSlug) ?? 0;
		seenSlugs.set(baseSlug, prevCount + 1);
		const slug = prevCount === 0 ? baseSlug : `${baseSlug}-${prevCount + 1}`;
		headings.push({ level, text, slug });
	}

	return headings;
}

/**
 * RFC-4180 CSV/TSV parser supporting quoted fields, escaped double-quotes (`""`),
 * embedded newlines inside quoted values, and row caps for large files.
 */
export function parseDelimitedTable(
	text: string,
	delimiter: ',' | '\t' = ',',
	maxRows = DEFAULT_MAX_DELIMITED_ROWS
): DelimitedTableResult {
	if (!text) {
		return { headers: [], rows: [], totalRows: 0, truncated: false };
	}

	const input = text.replace(/^\uFEFF/, '');
	const allRecords: string[][] = [];
	let row: string[] = [];
	let field = '';
	let inQuotes = false;
	let i = 0;
	const len = input.length;

	while (i < len) {
		const ch = input[i];
		if (inQuotes) {
			if (ch === '"') {
				if (i + 1 < len && input[i + 1] === '"') {
					field += '"';
					i += 2;
				} else {
					inQuotes = false;
					i += 1;
				}
			} else {
				field += ch;
				i += 1;
			}
			continue;
		}

		if (ch === '"' && field.length === 0) {
			inQuotes = true;
			i += 1;
		} else if (ch === delimiter) {
			row.push(field);
			field = '';
			i += 1;
		} else if (ch === '\r') {
			row.push(field);
			allRecords.push(row);
			row = [];
			field = '';
			i += i + 1 < len && input[i + 1] === '\n' ? 2 : 1;
		} else if (ch === '\n') {
			row.push(field);
			allRecords.push(row);
			row = [];
			field = '';
			i += 1;
		} else {
			field += ch;
			i += 1;
		}
	}

	// Flush trailing field/row unless completely empty after a trailing newline.
	if (field.length > 0 || row.length > 0) {
		row.push(field);
		allRecords.push(row);
	}

	// Remove trailing empty record if present.
	while (
		allRecords.length > 0 &&
		allRecords[allRecords.length - 1].length === 1 &&
		allRecords[allRecords.length - 1][0] === ''
	) {
		allRecords.pop();
	}

	if (allRecords.length === 0) {
		return { headers: [], rows: [], totalRows: 0, truncated: false };
	}

	const rawHeaders = allRecords[0];
	const colCount = Math.max(
		rawHeaders.length,
		...allRecords.slice(1, Math.min(allRecords.length, 50)).map((r) => r.length)
	);
	const headers = Array.from({ length: colCount }, (_, idx) => {
		const val = rawHeaders[idx]?.trim();
		return val || `Column ${idx + 1}`;
	});

	const dataRecords = allRecords.slice(1);
	const totalRows = dataRecords.length;
	const truncated = totalRows > maxRows;
	const capped = truncated ? dataRecords.slice(0, maxRows) : dataRecords;

	const rows = capped.map((rec) => {
		if (rec.length === colCount) return rec;
		if (rec.length < colCount) {
			return [...rec, ...Array.from({ length: colCount - rec.length }, () => '')];
		}
		return rec.slice(0, colCount);
	});

	return { headers, rows, totalRows, truncated };
}

/**
 * Safely parses JSON or JSONL up to 250 KiB for structured tree display.
 */
export function parseStructuredJson(text: string, isJsonl = false): StructuredJsonResult {
	if (text.length > MAX_STRUCTURED_JSON_BYTES) {
		return {
			ok: false,
			reason: 'too_large',
			message: 'Large JSON files open in raw code view for fast scrolling.'
		};
	}

	const trimmed = text.trim();
	if (!trimmed) {
		return {
			ok: false,
			reason: 'invalid',
			message: 'Empty JSON file.'
		};
	}

	if (isJsonl) {
		const lines = trimmed
			.split(/\r?\n/)
			.map((l) => l.trim())
			.filter(Boolean);
		const items: unknown[] = [];
		for (let i = 0; i < lines.length; i += 1) {
			try {
				items.push(JSON.parse(lines[i]));
			} catch {
				return {
					ok: false,
					reason: 'invalid',
					message: `Invalid JSON on line ${i + 1}.`
				};
			}
		}
		return { ok: true, value: items, isJsonl: true };
	}

	try {
		return { ok: true, value: JSON.parse(trimmed), isJsonl: false };
	} catch {
		return {
			ok: false,
			reason: 'invalid',
			message: 'Invalid JSON syntax.'
		};
	}
}

/**
 * Resolves a relative link (`./foo.md`, `../bar.png`, `sub/a.ts`) against the
 * currently viewed file path, normalizing `.` and `..` segments.
 */
export function resolveRelativeFsPath(currentFilePath: string, href: string): string {
	const raw = (href ?? '').trim();
	if (!raw) return currentFilePath;

	const parsed = parseFileHref(raw);
	const target = parsed.path;
	if (!target) return currentFilePath;

	if (target.startsWith('/') || target === '~' || target.startsWith('~/')) {
		return normalizePosixPath(target);
	}

	const curClean = currentFilePath.replace(/\/+$/, '');
	const slashIdx = curClean.lastIndexOf('/');
	const baseDir = slashIdx > 0 ? curClean.slice(0, slashIdx) : slashIdx === 0 ? '/' : '';

	const combined = baseDir ? (baseDir === '/' ? `/${target}` : `${baseDir}/${target}`) : target;
	return normalizePosixPath(combined);
}

/**
 * Resolves a relative link (`./foo.md`, `../bar.png`, `sub/a.ts`) against a
 * directory path (such as a thread's worktree root), normalizing `.` and `..`.
 */
export function resolveRelativeFsDirPath(baseDir: string, href: string): string {
	const raw = (href ?? '').trim();
	if (!raw) return baseDir;

	const parsed = parseFileHref(raw);
	const target = parsed.path;
	if (!target) return baseDir;

	if (target.startsWith('/') || target === '~' || target.startsWith('~/')) {
		return normalizePosixPath(target);
	}

	const dirClean = baseDir.replace(/\/+$/, '');
	const combined = dirClean ? (dirClean === '/' ? `/${target}` : `${dirClean}/${target}`) : target;
	return normalizePosixPath(combined);
}

function normalizePosixPath(input: string): string {
	const isAbs = input.startsWith('/');
	const isHome = input === '~' || input.startsWith('~/');
	const stripped = isHome ? input.slice(2) : input;
	const parts = stripped.split('/');
	const stack: string[] = [];

	for (const part of parts) {
		if (!part || part === '.') continue;
		if (part === '..') {
			if (stack.length > 0 && stack[stack.length - 1] !== '..') {
				stack.pop();
			} else if (!isAbs && !isHome) {
				stack.push('..');
			}
		} else {
			stack.push(part);
		}
	}

	if (isHome) {
		return stack.length > 0 ? `~/${stack.join('/')}` : '~';
	}
	if (isAbs) {
		return `/${stack.join('/')}`;
	}
	return stack.join('/') || '.';
}

/**
 * Verifies the `%PDF-` magic header before rendering a PDF `blob:` iframe.
 */
export function isPdfMagicBytes(buf: Uint8Array | ArrayBuffer): boolean {
	const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
	if (bytes.byteLength < 5) return false;
	return (
		bytes[0] === 0x25 && // %
		bytes[1] === 0x50 && // P
		bytes[2] === 0x44 && // D
		bytes[3] === 0x46 && // F
		bytes[4] === 0x2d // -
	);
}

export function formatFileBytes(bytes?: number): string {
	if (bytes === undefined || bytes === null || bytes < 0 || !Number.isFinite(bytes)) return '';
	if (bytes < 1024) return `${bytes} B`;
	if (bytes < 1024 * 1024) {
		const kb = bytes / 1024;
		return kb >= 100 ? `${Math.round(kb)} KB` : `${kb.toFixed(1)} KB`;
	}
	if (bytes < 1024 * 1024 * 1024) {
		const mb = bytes / (1024 * 1024);
		return mb >= 100 ? `${Math.round(mb)} MB` : `${mb.toFixed(1)} MB`;
	}
	return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

export function formatFileMtime(iso?: string, nowMs = Date.now()): string {
	if (!iso) return '';
	const ts = Date.parse(iso);
	if (!Number.isFinite(ts)) return '';
	const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
	if (diffSec < 60) return 'now';
	const mins = Math.floor(diffSec / 60);
	if (mins < 60) return `${mins}m ago`;
	const hrs = Math.floor(mins / 60);
	if (hrs < 24) return `${hrs}h ago`;
	const days = Math.floor(hrs / 24);
	if (days < 30) return `${days}d ago`;
	const d = new Date(ts);
	return d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
}

function shellQuoteIfNeeded(arg: string): string {
	if (/^[A-Za-z0-9_./:@~-]+$/.test(arg)) return arg;
	return `'${arg.replace(/'/g, `'\\''`)}'`;
}

export function buildReposeCpCommand(machineSlug: string, path: string): string {
	const slug = (machineSlug || '').trim();
	const target = slug ? `${slug}:${path}` : `:${path}`;
	return `repose cp ${shellQuoteIfNeeded(target)} .`;
}

export function fileBaseName(path: string): string {
	const clean = (path || '').replace(/\/+$/, '');
	if (!clean || clean === '/') return '/';
	if (clean === '~') return '~';
	const idx = clean.lastIndexOf('/');
	return idx >= 0 && idx < clean.length - 1 ? clean.slice(idx + 1) : clean;
}

export function isCsvOrTsvName(name: string): ',' | '\t' | null {
	const lower = (name || '').toLowerCase();
	if (lower.endsWith('.csv')) return ',';
	if (lower.endsWith('.tsv')) return '\t';
	return null;
}

export function isJsonOrJsonlName(name: string): 'json' | 'jsonl' | null {
	const lower = (name || '').toLowerCase();
	if (lower.endsWith('.jsonl') || lower.endsWith('.ndjson')) return 'jsonl';
	if (lower.endsWith('.json')) return 'json';
	return null;
}

/**
 * Splits a long filename into head and tail so CSS can apply middle-ellipsis
 * (`desktop-d…chips.png`) while preserving the distinguishing suffix & extension.
 */
export function splitMiddleEllipsis(
	name: string,
	tailChars = 10
): { head: string; tail: string } {
	if (!name || name.length <= tailChars + 4) {
		return { head: name, tail: '' };
	}
	return {
		head: name.slice(0, name.length - tailChars),
		tail: name.slice(name.length - tailChars)
	};
}

/**
 * Detects numeric columns in a delimited table (integers, floats, currency,
 * percentages, or thousands-separated numbers) so headers & cells right-align.
 */
export function detectNumericColumns(rows: string[][], colCount: number): boolean[] {
	const sample = rows.slice(0, 200);
	return Array.from({ length: colCount }, (_, colIdx) => {
		let seen = 0;
		for (const row of sample) {
			const raw = (row[colIdx] ?? '').trim();
			if (!raw || raw === '-' || raw === '—' || raw.toLowerCase() === 'n/a') continue;
			seen += 1;
			const cleaned = raw
				.replace(/^[+-]?[$€£¥]/, '')
				.replace(/%$/, '')
				.replace(/,/g, '')
				.trim();
			if (!/^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$/.test(cleaned)) {
				return false;
			}
		}
		return seen > 0;
	});
}

export interface FallbackBreadcrumbInfo {
	displayPath: string;
	crumbs: Array<{ name: string; path: string }>;
	parentPath: string | null;
}

const HARD_DENIED_PREFIX_RE = /^\/(?:etc|proc|sys|dev|var|root|run)(?:\/|$)/;

/**
 * Builds ~-shortened display paths and interactive clickable parent breadcrumbs
 * when /fs returns 403 or 404 (so error screens never dump raw /home/dev or /tmp
 * paths when inside $HOME or the active repo).
 */
export function buildFallbackBreadcrumbs(
	rawPath: string,
	opts?: { homeDir?: string; worktreePath?: string; outsideAllowed?: boolean }
): FallbackBreadcrumbInfo {
	const trimmed = (rawPath || '').trim().replace(/\/+$/, '');
	const worktree = (opts?.worktreePath || '').trim().replace(/\/+$/, '');
	const inferredHome =
		(opts?.homeDir || '').trim().replace(/\/+$/, '') ||
		(trimmed.startsWith('/home/dev/') || trimmed === '/home/dev'
			? '/home/dev'
			: worktree.startsWith('/home/dev/') || worktree === '/home/dev'
				? '/home/dev'
				: '');

	if (!trimmed) {
		return {
			displayPath: worktree ? shortenDisplayPath(worktree, inferredHome) : '~',
			crumbs: [],
			parentPath: null
		};
	}

	// Resolve relative paths against active worktree if available.
	let resolved = trimmed;
	if (!resolved.startsWith('/') && resolved !== '~' && !resolved.startsWith('~/')) {
		resolved = worktree ? normalizePosixPath(`${worktree}/${resolved}`) : normalizePosixPath(resolved);
	} else {
		resolved = normalizePosixPath(resolved);
	}

	const blockedRoot = Boolean(opts?.outsideAllowed) || HARD_DENIED_PREFIX_RE.test(resolved);

	// 1. Inside $HOME -> render ~-rooted breadcrumbs.
	if (inferredHome && (resolved === inferredHome || resolved.startsWith(`${inferredHome}/`))) {
		const rel = resolved === inferredHome ? '' : resolved.slice(inferredHome.length + 1);
		const parts = rel ? rel.split('/').filter(Boolean) : [];
		const crumbs: Array<{ name: string; path: string }> = [{ name: '~', path: inferredHome }];
		let acc = inferredHome;
		for (const part of parts) {
			acc = `${acc}/${part}`;
			crumbs.push({ name: part, path: acc });
		}
		const displayPath = parts.length > 0 ? `~/${parts.join('/')}` : '~';
		const parentPath = !blockedRoot && crumbs.length > 1 ? crumbs[crumbs.length - 2].path : null;
		return { displayPath, crumbs: blockedRoot ? [] : crumbs, parentPath };
	}

	// 2. Explicit ~/ path.
	if (resolved === '~' || resolved.startsWith('~/')) {
		const rel = resolved === '~' ? '' : resolved.slice(2);
		const parts = rel ? rel.split('/').filter(Boolean) : [];
		const homeTarget = inferredHome || '~';
		const crumbs: Array<{ name: string; path: string }> = [{ name: '~', path: homeTarget }];
		let acc = homeTarget;
		for (const part of parts) {
			acc = acc === '~' ? `~/${part}` : `${acc}/${part}`;
			crumbs.push({ name: part, path: acc });
		}
		const parentPath = !blockedRoot && crumbs.length > 1 ? crumbs[crumbs.length - 2].path : null;
		return { displayPath: resolved, crumbs: blockedRoot ? [] : crumbs, parentPath };
	}

	// 3. Inside active worktree (e.g. a repo under /tmp/...) -> root crumbs at repo folder name.
	if (worktree && (resolved === worktree || resolved.startsWith(`${worktree}/`))) {
		const rootLabel = fileBaseName(worktree);
		const rel = resolved === worktree ? '' : resolved.slice(worktree.length + 1);
		const parts = rel ? rel.split('/').filter(Boolean) : [];
		const crumbs: Array<{ name: string; path: string }> = [{ name: rootLabel, path: worktree }];
		let acc = worktree;
		for (const part of parts) {
			acc = `${acc}/${part}`;
			crumbs.push({ name: part, path: acc });
		}
		const displayPath = parts.length > 0 ? `${rootLabel}/${parts.join('/')}` : rootLabel;
		const parentPath = !blockedRoot && crumbs.length > 1 ? crumbs[crumbs.length - 2].path : null;
		return { displayPath, crumbs: blockedRoot ? [] : crumbs, parentPath };
	}

	// 4. Other allowed absolute paths (e.g. /tmp/foo/bar).
	if (resolved.startsWith('/')) {
		if (blockedRoot) {
			return { displayPath: resolved, crumbs: [], parentPath: null };
		}
		const parts = resolved.slice(1).split('/').filter(Boolean);
		const crumbs: Array<{ name: string; path: string }> = [];
		let acc = '';
		for (let i = 0; i < parts.length; i += 1) {
			const part = parts[i];
			acc = `${acc}/${part}`;
			crumbs.push({ name: i === 0 ? `/${part}` : part, path: acc });
		}
		const parentPath = crumbs.length > 1 ? crumbs[crumbs.length - 2].path : null;
		return { displayPath: resolved, crumbs, parentPath };
	}

	// 5. Fallback relative path without worktree.
	const parts = resolved.split('/').filter(Boolean);
	const crumbs: Array<{ name: string; path: string }> = [];
	let acc = '';
	for (const part of parts) {
		acc = acc ? `${acc}/${part}` : part;
		crumbs.push({ name: part, path: acc });
	}
	const parentPath = !blockedRoot && crumbs.length > 1 ? crumbs[crumbs.length - 2].path : null;
	return { displayPath: resolved, crumbs: blockedRoot ? [] : crumbs, parentPath };
}

function shortenDisplayPath(absPath: string, homeDir: string): string {
	if (homeDir && absPath === homeDir) return '~';
	if (homeDir && absPath.startsWith(`${homeDir}/`)) {
		return `~/${absPath.slice(homeDir.length + 1)}`;
	}
	return absPath;
}

/**
 * Normalizes a file path into a canonical deduplication key for a turn's
 * edited-files bar (collapsing `./`, trailing `/`, and worktree-relative vs
 * worktree-absolute duplicates).
 */
export function canonicalizeEditedFileKey(fp: string, worktreePath?: string): string {
	let clean = (fp || '').trim().replace(/\/+$/, '');
	if (!clean) return '';
	clean = clean.replace(/^(?:\.\/)+/, '');
	const wt = (worktreePath || '').trim().replace(/\/+$/, '');
	if (wt && clean.startsWith(`${wt}/`)) {
		return clean.slice(wt.length + 1);
	}
	return clean;
}

/**
 * Computes display labels for edited-file pills: uses bare basename when unique,
 * or prepends the shortest distinguishing parent segments when two distinct
 * paths share a basename (e.g. `src/gateway.go` vs `cmd/gateway.go`).
 */
export function disambiguateFileLabels(paths: string[]): string[] {
	const splitList = paths.map((p) => {
		const clean = (p || '').trim().replace(/\/+$/, '').replace(/^(?:\.\/)+/, '');
		return clean.split('/').filter(Boolean);
	});

	const depths = splitList.map(() => 1);
	const maxSteps = 8;
	for (let step = 0; step < maxSteps; step += 1) {
		const counts = new Map<string, number[]>();
		for (let i = 0; i < splitList.length; i += 1) {
			const parts = splitList[i];
			const d = Math.min(depths[i], Math.max(1, parts.length));
			const label = parts.length > 0 ? parts.slice(-d).join('/') : paths[i];
			const bucket = counts.get(label);
			if (bucket) {
				bucket.push(i);
			} else {
				counts.set(label, [i]);
			}
		}
		let anyCollision = false;
		for (const indices of counts.values()) {
			if (indices.length <= 1) continue;
			for (const idx of indices) {
				if (depths[idx] < splitList[idx].length) {
					depths[idx] += 1;
					anyCollision = true;
				}
			}
		}
		if (!anyCollision) break;
	}

	return splitList.map((parts, i) => {
		if (parts.length === 0) return paths[i];
		const d = Math.min(depths[i], parts.length);
		return parts.slice(-d).join('/');
	});
}

export interface FsBlobCacheEntry {
	url: string;
	bytes: number;
	etag?: string;
	mime: string;
	stale?: boolean;
}

export type FsBlobCacheEvent =
	| { type: 'stale'; prefix: string }
	| { type: 'updated'; key: string; entry: FsBlobCacheEntry };

/**
 * Normalizes Workspace `/fs` (`"fs-<ino>-<size>-<mtime>"`) and `/fs/raw`
 * (`"raw-<ino>-<size>-<mtime>"`) ETags to a canonical comparison key so
 * cross-endpoint cache validation works across all guest daemon versions.
 */
export function normalizeFsEtag(etag?: string): string {
	if (!etag) return '';
	let s = etag.trim();
	if (s.startsWith('W/') || s.startsWith('w/')) {
		s = s.slice(2).trim();
	}
	if (s.length >= 2 && s.startsWith('"') && s.endsWith('"')) {
		s = s.slice(1, -1);
	}
	if (s.startsWith('fs-')) {
		s = s.slice(3);
	} else if (s.startsWith('raw-')) {
		s = s.slice(4);
	}
	return s;
}

/**
 * Bounded LRU object-URL cache (40 entries / 64 MiB) that revokes every
 * `blob:` URL on eviction, key replacement, machine switch, or `clear()`.
 */
export class FsBlobCache {
	readonly #maxEntries: number;
	readonly #maxBytes: number;
	readonly #entries = new Map<string, FsBlobCacheEntry>();
	readonly #listeners = new Set<(event: FsBlobCacheEvent) => void>();
	#totalBytes = 0;

	constructor(opts?: { maxEntries?: number; maxBytes?: number }) {
		this.#maxEntries = opts?.maxEntries ?? 40;
		this.#maxBytes = opts?.maxBytes ?? 64 * 1024 * 1024;
	}

	subscribe(listener: (event: FsBlobCacheEvent) => void): () => void {
		this.#listeners.add(listener);
		return () => {
			this.#listeners.delete(listener);
		};
	}

	#emit(event: FsBlobCacheEvent): void {
		for (const fn of this.#listeners) {
			try {
				fn(event);
			} catch {
				// Isolate subscriber errors.
			}
		}
	}

	get(key: string): FsBlobCacheEntry | undefined {
		const entry = this.#entries.get(key);
		if (!entry) return undefined;
		// Refresh LRU order.
		this.#entries.delete(key);
		this.#entries.set(key, entry);
		return entry;
	}

	/** Reads an entry without modifying LRU order (safe for visibility/stale checks). */
	peek(key: string): FsBlobCacheEntry | undefined {
		return this.#entries.get(key);
	}

	set(key: string, blob: Blob, etag?: string): FsBlobCacheEntry {
		const existing = this.#entries.get(key);
		let oldUrlToRevoke: string | undefined;
		if (existing) {
			const normNew = normalizeFsEtag(etag);
			const normOld = normalizeFsEtag(existing.etag);
			if (normNew && normOld && normNew === normOld) {
				existing.stale = false;
				if (etag) existing.etag = etag;
				this.#entries.delete(key);
				this.#entries.set(key, existing);
				return existing;
			}
			oldUrlToRevoke = existing.url;
			this.#totalBytes -= existing.bytes;
			this.#entries.delete(key);
		}

		const url = URL.createObjectURL(blob);
		const entry: FsBlobCacheEntry = {
			url,
			bytes: blob.size,
			etag,
			mime: blob.type || '',
			stale: false
		};

		this.#entries.set(key, entry);
		this.#totalBytes += entry.bytes;
		this.#emit({ type: 'updated', key, entry });
		if (oldUrlToRevoke) {
			this.#revoke(oldUrlToRevoke);
		}
		this.#evict(key);
		return entry;
	}

	markFresh(key: string, etag?: string): FsBlobCacheEntry | undefined {
		const existing = this.#entries.get(key);
		if (!existing) return undefined;
		existing.stale = false;
		if (etag) existing.etag = etag;
		this.#entries.delete(key);
		this.#entries.set(key, existing);
		return existing;
	}

	markStale(prefix = ''): void {
		let touched = false;
		for (const [key, entry] of this.#entries.entries()) {
			if (!prefix || key.startsWith(prefix)) {
				entry.stale = true;
				touched = true;
			}
		}
		if (touched || !prefix) {
			this.#emit({ type: 'stale', prefix });
		}
	}

	markKeyStale(key: string): void {
		const existing = this.#entries.get(key);
		if (existing) {
			existing.stale = true;
			this.#emit({ type: 'stale', prefix: key });
		}
	}

	delete(key: string): void {
		const existing = this.#entries.get(key);
		if (!existing) return;
		this.#revoke(existing.url);
		this.#totalBytes -= existing.bytes;
		this.#entries.delete(key);
	}

	clearPrefix(prefix: string): void {
		for (const key of Array.from(this.#entries.keys())) {
			if (key.startsWith(prefix)) {
				this.delete(key);
			}
		}
	}

	clear(): void {
		for (const entry of this.#entries.values()) {
			this.#revoke(entry.url);
		}
		this.#entries.clear();
		this.#totalBytes = 0;
	}

	stats(): { entries: number; bytes: number } {
		return { entries: this.#entries.size, bytes: this.#totalBytes };
	}

	#evict(protectedKey: string): void {
		while (
			this.#entries.size > 1 &&
			(this.#entries.size > this.#maxEntries || this.#totalBytes > this.#maxBytes)
		) {
			const oldestKey = this.#entries.keys().next().value;
			if (!oldestKey || oldestKey === protectedKey) break;
			this.delete(oldestKey);
		}
	}

	#revoke(url: string): void {
		try {
			URL.revokeObjectURL(url);
		} catch {
			// Ignore revoke errors in non-DOM test environments.
		}
	}
}

export const fsBlobCache = new FsBlobCache();

export interface FsRawBlobFetchResult {
	blob: Blob;
	contentType: string;
	etag?: string;
	notModified?: boolean;
}

interface InFlightFsBlobWaiter {
	resolve: (val: FsRawBlobFetchResult) => void;
	reject: (err: unknown) => void;
	cleanup: () => void;
}

interface InFlightFsBlobEntry {
	controller: AbortController;
	waiters: Set<InFlightFsBlobWaiter>;
}

const inFlightFsBlobByFn = new WeakMap<object, Map<string, InFlightFsBlobEntry>>();

export function fsBlobInFlightKey(
	machine: string,
	worktree: string | undefined,
	relPath: string,
	ifNoneMatch?: string
): string {
	return `${machine}:${worktree ?? ''}:${relPath}:${ifNoneMatch ?? ''}`;
}

function createAbortError(): Error {
	const err = new Error('The operation was aborted.');
	err.name = 'AbortError';
	return err;
}

/**
 * Deduplicates concurrent `/fs/raw` blob downloads sharing the same
 * `(machine, worktree, relPath, ifNoneMatch)` tuple across `<img>` elements
 * and streaming re-renders. Aborting one waiter only cancels the underlying
 * fetch once all waiters have aborted.
 */
export function dedupFsBlobFetch(
	fnScope: object,
	key: string,
	start: (signal: AbortSignal) => Promise<FsRawBlobFetchResult>,
	signal?: AbortSignal
): Promise<FsRawBlobFetchResult> {
	if (signal?.aborted) {
		return Promise.reject(createAbortError());
	}

	let map = inFlightFsBlobByFn.get(fnScope);
	if (!map) {
		map = new Map<string, InFlightFsBlobEntry>();
		inFlightFsBlobByFn.set(fnScope, map);
	}

	let entry = map.get(key);
	if (!entry) {
		const controller = new AbortController();
		const created: InFlightFsBlobEntry = {
			controller,
			waiters: new Set()
		};
		map.set(key, created);
		entry = created;

		let rawPromise: Promise<FsRawBlobFetchResult>;
		try {
			rawPromise = start(controller.signal);
		} catch (err) {
			rawPromise = Promise.reject(err);
		}
		rawPromise.then(
			(val) => {
				if (map!.get(key) === created) {
					map!.delete(key);
				}
				const snapshot = Array.from(created.waiters);
				created.waiters.clear();
				for (const w of snapshot) {
					w.cleanup();
					w.resolve(val);
				}
			},
			(err) => {
				if (map!.get(key) === created) {
					map!.delete(key);
				}
				const snapshot = Array.from(created.waiters);
				created.waiters.clear();
				for (const w of snapshot) {
					w.cleanup();
					w.reject(err);
				}
			}
		);
	}

	const active = entry;
	return new Promise<FsRawBlobFetchResult>((resolve, reject) => {
		const waiter: InFlightFsBlobWaiter = {
			resolve,
			reject,
			cleanup: () => {
				if (signal) {
					signal.removeEventListener('abort', onAbort);
				}
			}
		};
		const onAbort = () => {
			if (!active.waiters.delete(waiter)) return;
			waiter.cleanup();
			if (active.waiters.size === 0) {
				if (map!.get(key) === active) {
					map!.delete(key);
				}
				active.controller.abort();
			}
			reject(createAbortError());
		};
		active.waiters.add(waiter);
		if (signal) {
			signal.addEventListener('abort', onAbort, { once: true });
		}
	});
}
