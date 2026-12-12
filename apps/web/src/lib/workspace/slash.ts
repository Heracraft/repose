export type SlashCommandCategory = 'thread' | 'mode' | 'workspace' | 'skill' | 'agent';

export interface SlashCommandMeta {
	name: string;
	aliases?: string[];
	description: string;
	category: SlashCommandCategory;
	argHint?: string;
	source?: string;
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

const ASIDE_TOKENS = new Set(['/btw', '/aside', '/side']);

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
		const aliases = (c.aliases ?? []).map((a) => a.slice(1).toLowerCase());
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

export const SLASH_CATEGORY_LABELS: Record<SlashCommandCategory, string> = {
	thread: 'Thread',
	mode: 'Mode',
	workspace: 'Workspace',
	skill: 'Skills',
	agent: 'Agent'
};
