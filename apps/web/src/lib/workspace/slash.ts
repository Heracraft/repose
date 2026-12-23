import type { SlashCommandOption } from './types';

export type SlashCommandCategory = 'thread' | 'mode' | 'workspace' | 'command' | 'agent' | 'skill';

export interface SlashCommandMeta {
	name: string;
	aliases?: string[];
	/** Other tokens that find this in the menu and do not run it when they are sent. */
	matches?: string[];
	description: string;
	category: SlashCommandCategory;
	argHint?: string;
	source?: string;
	manualOnly?: boolean;
	/** When true, picking from the autocomplete inserts `name + ' '` so the user can type arguments. */
	insertOnPick?: boolean;
}

export interface ParsedSlashInput {
	/** Lowercased command token including leading slash, e.g. `/btw` or `/`. */
	cmdToken: string;
	/** Lowercased command name without leading slash, e.g. `btw` or `""`. */
	bare: string;
	/** Raw argument text after the first whitespace separator (preserves multiline newlines). */
	arg: string;
	/** True when any whitespace (space, tab, or newline) follows the command token. */
	hasSpace: boolean;
}

export interface DollarSkillTrigger {
	/** Index of the leading `$` character in the draft. */
	start: number;
	/** Exclusive end index of the active `$query` token in the draft. */
	end: number;
	/** Lowercased query text after `$` up to the caret (empty when just `$`). */
	query: string;
}

const ASIDE_TOKENS = new Set(['/btw', '/aside', '/side']);
const DOLLAR_BOUNDARY_RE = /[\s([{,:;]/;
const DOLLAR_QUERY_RE = /^[a-zA-Z][a-zA-Z0-9_-]{0,63}$/;
const DOLLAR_NAME_CHAR_RE = /[a-zA-Z0-9_-]/;
const DOLLAR_TOKEN_RE = /(^|[\s([{,:;])\$([a-zA-Z][a-zA-Z0-9_-]{0,63})(?![a-zA-Z0-9_-])/g;

/**
 * Parses slash command drafts from desktop and mobile composers.
 *
 * - Trims leading whitespace so mobile auto-spacing never breaks command detection.
 * - Supports multiline arguments (e.g. `/btw line 1\nline 2` or `/aside\nquestion`).
 * - Ignores filesystem paths or URL paths containing a second `/` in the first token
 *   (e.g. `/home/dev/file.ts` or `/api/v1/threads`).
 */
export function parseSlashInput(raw: string): ParsedSlashInput | null {
	const trimmedStart = raw.trimStart();
	if (!trimmedStart.startsWith('/')) return null;

	const wsIdx = trimmedStart.search(/\s/);
	if (wsIdx < 0) {
		const cmdToken = trimmedStart.toLowerCase();
		if (cmdToken.indexOf('/', 1) !== -1) return null;
		return {
			cmdToken,
			bare: cmdToken.slice(1),
			arg: '',
			hasSpace: false
		};
	}

	const cmdToken = trimmedStart.slice(0, wsIdx).toLowerCase();
	if (cmdToken.indexOf('/', 1) !== -1) return null;

	return {
		cmdToken,
		bare: cmdToken.slice(1),
		arg: trimmedStart.slice(wsIdx + 1),
		hasSpace: true
	};
}

export function isAsideCommandToken(token: string): boolean {
	return ASIDE_TOKENS.has(token.trim().toLowerCase());
}

/**
 * Detects when the composer draft is armed with `/btw `, `/aside `, or `/side `
 * (including multiline questions) so the composer can display the read-only
 * side-question indicator and route submission directly to the aside endpoint.
 */
export function getArmedAsideDraft(
	raw: string
): { token: string; question: string } | null {
	const parsed = parseSlashInput(raw);
	if (!parsed || !parsed.hasSpace || !isAsideCommandToken(parsed.cmdToken)) {
		return null;
	}
	return {
		token: parsed.cmdToken,
		question: parsed.arg.trim()
	};
}

export function findExactSlashCommand<T extends SlashCommandMeta>(
	commands: readonly T[],
	cmdToken: string
): T | undefined {
	const norm = cmdToken.trim().toLowerCase();
	if (!norm || norm === '/') return undefined;
	return commands.find(
		(c) =>
			c.name.toLowerCase() === norm ||
			(c.aliases?.some((a) => a.toLowerCase() === norm) ?? false)
	);
}

export function matchSlashCommands<T extends SlashCommandMeta>(
	commands: readonly T[],
	rawDraft: string
): T[] {
	const parsed = parseSlashInput(rawDraft);
	if (!parsed || parsed.hasSpace) return [];

	const q = parsed.bare;
	if (!q) return [...commands];

	const scored: { cmd: T; score: number; index: number }[] = [];
	for (let i = 0; i < commands.length; i += 1) {
		const c = commands[i];
		const bare = c.name.slice(1).toLowerCase();
		const aliases = [...(c.aliases ?? []), ...(c.matches ?? [])].map((a) => a.slice(1).toLowerCase());
		const desc = c.description.toLowerCase();
		const cat = c.category.toLowerCase();

		let score = -1;
		if (bare === q || aliases.includes(q)) score = 0;
		else if (bare.startsWith(q) || aliases.some((a) => a.startsWith(q))) score = 1;
		else if (bare.includes(q) || aliases.some((a) => a.includes(q))) score = 2;
		else if (desc.includes(q) || cat.includes(q)) score = 3;

		if (score >= 0) {
			scored.push({ cmd: c, score, index: i });
		}
	}

	scored.sort((a, b) => (a.score !== b.score ? a.score - b.score : a.index - b.index));
	return scored.map((s) => s.cmd);
}

/**
 * Replaces characters inside fenced code blocks (``` or ~~~) and inline backtick
 * spans with spaces while preserving exact string length and line indices.
 */
function maskCodeSpans(raw: string): string {
	const chars = Array.from(raw);
	let inFence = false;
	let fenceChar = '';
	let inlineTicks = 0;
	let lineStart = true;

	for (let i = 0; i < chars.length; i += 1) {
		const ch = chars[i];
		if (ch === '\n') {
			if (inlineTicks > 0 && inlineTicks < 3) {
				inlineTicks = 0;
			}
			lineStart = true;
			continue;
		}
		if (lineStart && inlineTicks === 0) {
			let j = i;
			while (j < chars.length && (chars[j] === ' ' || chars[j] === '\t')) {
				j += 1;
			}
			const marker = chars[j];
			if (
				(marker === '`' || marker === '~') &&
				chars[j + 1] === marker &&
				chars[j + 2] === marker
			) {
				if (!inFence) {
					inFence = true;
					fenceChar = marker;
				} else if (marker === fenceChar) {
					inFence = false;
					fenceChar = '';
				}
				while (i < chars.length && chars[i] !== '\n') {
					chars[i] = ' ';
					i += 1;
				}
				lineStart = true;
				continue;
			}
			lineStart = false;
		}
		if (inFence) {
			chars[i] = ' ';
			continue;
		}
		if (ch === '`') {
			let run = 1;
			while (i + run < chars.length && chars[i + run] === '`') {
				run += 1;
			}
			for (let k = 0; k < run; k += 1) {
				chars[i + k] = ' ';
			}
			if (inlineTicks === 0) {
				inlineTicks = run;
			} else if (run === inlineTicks) {
				inlineTicks = 0;
			}
			i += run - 1;
			continue;
		}
		if (inlineTicks > 0) {
			chars[i] = ' ';
		}
	}

	return chars.join('');
}

/**
 * Detects an active `$skill` trigger at `caretIndex` anywhere in the draft.
 *
 * Safety rules:
 * - Never triggers in inline shell mode (`!cmd`).
 * - Never triggers inside fenced code blocks or inline backticks.
 * - Never triggers for currency or numbers (`$5`, `$10k`, `$19.99`, `$5-10`,
 *   `$20/mo`, `$1,000`) or punctuation (`$$`, `$.`, `$_`).
 * - Requires start-of-string or a delimiter (`whitespace`, `(`, `[`, `{`, `,`, `:`, `;`)
 *   immediately before `$`.
 */
export function parseDollarSkillTrigger(
	draft: string,
	caretIndex: number
): DollarSkillTrigger | null {
	if (!draft || caretIndex <= 0) return null;
	if (draft.trimStart().startsWith('!')) return null;

	const caret = Math.min(draft.length, Math.max(0, caretIndex));
	const masked = maskCodeSpans(draft);

	// Find the start of the token ending at `caret`.
	let tokenStart = caret;
	while (tokenStart > 0 && !DOLLAR_BOUNDARY_RE.test(draft[tokenStart - 1])) {
		tokenStart -= 1;
	}

	if (tokenStart >= caret || draft[tokenStart] !== '$') return null;
	// Reject if the `$` itself was inside a code block or inline backtick span.
	if (masked[tokenStart] !== '$') return null;

	const rawQuery = draft.slice(tokenStart + 1, caret);
	if (rawQuery.length === 0) {
		// Reject inserting `$` directly before a digit or currency/punctuation char (e.g. `$|50`).
		if (caret < draft.length && /[0-9.$_-]/.test(draft[caret])) {
			return null;
		}
	} else {
		if (!DOLLAR_QUERY_RE.test(rawQuery)) {
			return null;
		}
	}

	// Extend `end` over any trailing skill-name characters if the caret is mid-token.
	let end = caret;
	while (end < draft.length && DOLLAR_NAME_CHAR_RE.test(draft[end])) {
		end += 1;
	}

	// If characters after the caret belong to a non-skill token (e.g. `$foo.bar` or `$foo/bar`),
	// check whether the next non-name character is a path/dot/dollar continuation.
	if (end < draft.length && /[.$/]/.test(draft[end])) {
		return null;
	}

	return {
		start: tokenStart,
		end,
		query: rawQuery.toLowerCase()
	};
}

/**
 * Ranks available skills against a `$` query: exact → prefix → substring → description.
 */
export function matchDollarSkills<T extends Pick<SlashCommandOption, 'name' | 'description'>>(
	skills: readonly T[],
	query: string
): T[] {
	const q = query.trim().toLowerCase();
	if (!q) return [...skills];

	const scored: { skill: T; score: number; index: number }[] = [];
	for (let i = 0; i < skills.length; i += 1) {
		const s = skills[i];
		const name = s.name.toLowerCase();
		const desc = (s.description ?? '').toLowerCase();

		let score = -1;
		if (name === q) score = 0;
		else if (name.startsWith(q)) score = 1;
		else if (name.includes(q)) score = 2;
		else if (desc.includes(q)) score = 3;

		if (score >= 0) {
			scored.push({ skill: s, score, index: i });
		}
	}

	scored.sort((a, b) => (a.score !== b.score ? a.score - b.score : a.index - b.index));
	return scored.map((s) => s.skill);
}

/**
 * Extracts unique matched skills referenced via `$name` in the draft,
 * ignoring inline shell mode (`!cmd`) and code spans.
 */
export function extractActiveDollarSkills<T extends Pick<SlashCommandOption, 'name'>>(
	draft: string,
	skills: readonly T[]
): T[] {
	if (!draft || skills.length === 0) return [];
	if (draft.trimStart().startsWith('!')) return [];

	const byName = new Map<string, T>();
	for (const sk of skills) {
		const key = sk.name.trim().toLowerCase();
		if (key && !byName.has(key)) {
			byName.set(key, sk);
		}
	}

	const masked = maskCodeSpans(draft);
	const seen = new Set<string>();
	const out: T[] = [];
	DOLLAR_TOKEN_RE.lastIndex = 0;
	let match: RegExpExecArray | null;
	while ((match = DOLLAR_TOKEN_RE.exec(masked)) !== null) {
		const key = (match[2] ?? '').toLowerCase();
		if (!key || seen.has(key)) continue;
		const sk = byName.get(key);
		if (sk) {
			seen.add(key);
			out.push(sk);
		}
	}
	return out;
}

/**
 * Replaces `[trigger.start, trigger.end)` with `$<skillName> ` and returns
 * the updated draft and caret offset.
 */
export function insertDollarSkillToken(
	draft: string,
	trigger: DollarSkillTrigger,
	skillName: string
): { nextDraft: string; nextCaret: number } {
	const clean = skillName.replace(/^\$/, '');
	const before = draft.slice(0, trigger.start);
	const after = draft.slice(trigger.end);
	const token = `$${clean}`;
	if (after.startsWith(' ')) {
		return {
			nextDraft: `${before}${token}${after}`,
			nextCaret: before.length + token.length + 1
		};
	}
	return {
		nextDraft: `${before}${token} ${after}`,
		nextCaret: before.length + token.length + 1
	};
}

/**
 * Removes all non-code-span occurrences of `$<skillName>` from the draft while
 * keeping surrounding text and newlines tidy.
 */
export function removeDollarSkillToken(draft: string, skillName: string): string {
	const target = skillName.replace(/^\$/, '').toLowerCase();
	if (!draft || !target) return draft;
	if (draft.trimStart().startsWith('!')) return draft;

	const masked = maskCodeSpans(draft);
	const ranges: { start: number; end: number }[] = [];
	DOLLAR_TOKEN_RE.lastIndex = 0;
	let match: RegExpExecArray | null;
	while ((match = DOLLAR_TOKEN_RE.exec(masked)) !== null) {
		const key = (match[2] ?? '').toLowerCase();
		if (key !== target) continue;
		const leadLen = (match[1] ?? '').length;
		const start = match.index + leadLen;
		const end = start + 1 + (match[2] ?? '').length;
		ranges.push({ start, end });
	}
	if (ranges.length === 0) return draft;

	let result = draft;
	for (let i = ranges.length - 1; i >= 0; i -= 1) {
		const { start, end } = ranges[i];
		let cutStart = start;
		let cutEnd = end;
		const hasLeadingSpace = cutStart > 0 && result[cutStart - 1] === ' ';
		const hasTrailingSpace = cutEnd < result.length && result[cutEnd] === ' ';
		if (hasLeadingSpace && hasTrailingSpace) {
			cutEnd += 1;
		} else if (!hasLeadingSpace && hasTrailingSpace && (cutStart === 0 || result[cutStart - 1] === '\n')) {
			cutEnd += 1;
		} else if (hasLeadingSpace && (cutEnd === result.length || result[cutEnd] === '\n')) {
			cutStart -= 1;
		}
		result = result.slice(0, cutStart) + result.slice(cutEnd);
	}
	return result;
}

export function formatSlashSourceLabel(source?: string): string {
	switch (source) {
		case 'repo':
			return 'repo';
		case 'user':
			return 'personal';
		default:
			return source ?? '';
	}
}

export const SLASH_CATEGORY_LABELS: Record<SlashCommandCategory, string> = {
	thread: 'Thread',
	mode: 'Mode',
	workspace: 'Workspace',
	command: 'Custom commands',
	agent: 'Agent',
	skill: 'Skills'
};
