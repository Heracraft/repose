import type { FindOptions, ThreadSearchScope, ToolStep, Turn } from './types';
import { compactionSearchFields, showsSystemNote } from './compaction';
import { getTurnApprovals } from './turnSegments';

export type MatchSource = 'prompt' | 'reply' | 'tool' | 'system';

export interface InThreadMatch {
	id: string;
	turnId: string;
	turnIdx: number;
	source: MatchSource;
	stepId?: string;
	parentStepId?: string;
	stepKind?: string;
	stepLabel?: string;
	/** 0-based index of this match within its turn + source (or specific step). */
	occurrenceInUnit: number;
	snippet: string;
	matchStart: number;
	matchEnd: number;
	inWorkLog: boolean;
}

export interface SearchTurnsResult {
	matches: InThreadMatch[];
	matchedTurnIds: Set<string>;
	/** Number of matches inside collapsed/work-log tool steps. */
	toolMatchCount: number;
	capped: boolean;
	error: string | null;
}

export interface HighlightSegment {
	text: string;
	match: boolean;
}

export interface CompiledSearchPattern {
	regex: RegExp | null;
	error: string | null;
}

export const DEFAULT_MAX_THREAD_MATCHES = 500;
const SNIPPET_CONTEXT_CHARS = 48;
const SNIPPET_MAX_CHARS = 132;

export function escapeRegex(raw: string): string {
	return raw.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/**
 * Compiles a user query + find options into a global RegExp with safe error
 * reporting. Returns `{ regex: null, error: null }` for empty queries.
 */
export function compileSearchPattern(
	query: string,
	opts: FindOptions = {}
): CompiledSearchPattern {
	const trimmed = query.trim();
	if (!trimmed) {
		return { regex: null, error: null };
	}
	let pattern = opts.regex ? trimmed : escapeRegex(trimmed);
	if (opts.wholeWord) {
		pattern = `\\b(?:${pattern})\\b`;
	}
	const flags = opts.caseSensitive ? 'gu' : 'giu';
	try {
		return { regex: new RegExp(pattern, flags), error: null };
	} catch {
		// Retry without the unicode flag in case a user regex uses non-u escapes (e.g. \w or unescaped dashes).
		try {
			return { regex: new RegExp(pattern, opts.caseSensitive ? 'g' : 'gi'), error: null };
		} catch (err) {
			const msg = err instanceof Error ? err.message : 'Invalid regular expression';
			return { regex: null, error: simplifyRegexError(msg) };
		}
	}
}

function simplifyRegexError(raw: string): string {
	const colon = raw.lastIndexOf(':');
	if (colon >= 0 && colon < raw.length - 1) {
		return raw.slice(colon + 1).trim();
	}
	return 'Invalid regex';
}

/**
 * Executes a compiled global RegExp over `text` safely, guarding against
 * zero-width matches looping forever and capping at `limit`.
 */
export function findRegexSpans(
	text: string,
	regex: RegExp,
	limit = DEFAULT_MAX_THREAD_MATCHES
): [number, number][] {
	if (!text || limit <= 0) return [];
	const re = new RegExp(regex.source, regex.flags);
	const out: [number, number][] = [];
	let m: RegExpExecArray | null;
	while ((m = re.exec(text)) !== null) {
		if (m[0].length === 0) {
			if (re.lastIndex >= text.length) break;
			re.lastIndex += 1;
			continue;
		}
		out.push([m.index, m.index + m[0].length]);
		if (out.length >= limit) break;
	}
	return out;
}

/**
 * Builds a compact, single-line contextual snippet around `text.slice(start, end)`
 * along with exact UTF-16 highlight indices inside the snippet.
 */
export function buildSnippet(
	text: string,
	start: number,
	end: number
): { snippet: string; matchStart: number; matchEnd: number } {
	const safeStart = Math.max(0, Math.min(start, text.length));
	const safeEnd = Math.max(safeStart, Math.min(end, text.length));

	let winStart = Math.max(0, safeStart - SNIPPET_CONTEXT_CHARS);
	const prefixEllipsis = winStart > 0;
	if (prefixEllipsis) {
		const spaceIdx = text.slice(winStart, safeStart).search(/\s/);
		if (spaceIdx >= 0 && spaceIdx < 16) {
			winStart += spaceIdx + 1;
		}
	}

	const matchLen = safeEnd - safeStart;
	const afterBudget = Math.max(24, SNIPPET_MAX_CHARS - (safeStart - winStart) - matchLen);
	let winEnd = Math.min(text.length, safeEnd + afterBudget);
	const suffixEllipsis = winEnd < text.length;
	if (suffixEllipsis) {
		const tail = text.slice(safeEnd, winEnd);
		const lastSpace = tail.lastIndexOf(' ');
		if (lastSpace > 0 && tail.length - lastSpace < 16) {
			winEnd = safeEnd + lastSpace;
		}
	}

	const collapse = (s: string, trimLeft: boolean, trimRight: boolean): string => {
		let v = s.replace(/\s+/g, ' ');
		if (trimLeft) v = v.replace(/^\s+/, '');
		if (trimRight) v = v.replace(/\s+$/, '');
		return v;
	};

	const prefix = (prefixEllipsis ? '…' : '') + collapse(text.slice(winStart, safeStart), true, false);
	const matched = collapse(text.slice(safeStart, safeEnd), false, false);
	const suffix = collapse(text.slice(safeEnd, winEnd), false, true) + (suffixEllipsis ? '…' : '');

	const matchStart = prefix.length;
	const matchEnd = matchStart + matched.length;
	return {
		snippet: prefix + matched + suffix,
		matchStart,
		matchEnd
	};
}

/**
 * Splits a snippet string using exact `[matchStart, matchEnd]` offsets
 * (for backend-returned `ThreadSearchMatch` snippets).
 */
export function splitSnippetBySpan(
	snippet: string,
	matchStart: number,
	matchEnd: number
): HighlightSegment[] {
	if (!snippet) return [];
	const s = Math.max(0, Math.min(matchStart, snippet.length));
	const e = Math.max(s, Math.min(matchEnd, snippet.length));
	if (e <= s) return [{ text: snippet, match: false }];
	const out: HighlightSegment[] = [];
	if (s > 0) out.push({ text: snippet.slice(0, s), match: false });
	out.push({ text: snippet.slice(s, e), match: true });
	if (e < snippet.length) out.push({ text: snippet.slice(e), match: false });
	return out;
}

/**
 * Splits `text` into matched / unmatched segments for safe Svelte rendering
 * (zero `{@html}` injection).
 */
export function splitHighlightSegments(
	text: string,
	query: string,
	opts: FindOptions = {}
): HighlightSegment[] {
	if (!text) return [];
	const { regex } = compileSearchPattern(query, opts);
	if (!regex) return [{ text, match: false }];
	const spans = findRegexSpans(text, regex, 64);
	if (spans.length === 0) return [{ text, match: false }];
	const out: HighlightSegment[] = [];
	let cursor = 0;
	for (const [s, e] of spans) {
		if (s > cursor) out.push({ text: text.slice(cursor, s), match: false });
		out.push({ text: text.slice(s, e), match: true });
		cursor = e;
	}
	if (cursor < text.length) out.push({ text: text.slice(cursor), match: false });
	return out;
}

function rawStepFields(step: ToolStep): (string | undefined)[] {
	return [
		step.label,
		step.file_path,
		step.command,
		step.summary,
		step.detail,
		step.output,
		step.error_msg,
		step.old_string,
		step.new_string
	];
}

function stepDisplayLabel(step: ToolStep): string {
	const raw = (step.label || step.file_path || step.kind || 'Tool').trim();
	return raw.length > 56 ? `${raw.slice(0, 56)}…` : raw;
}

/**
 * Searches all structured fields of `turns` (prompts, replies, tool steps &
 * nested substeps, system notes, approvals) respecting scope and match options.
 */
export function searchTurns(
	turns: readonly Turn[],
	query: string,
	opts: FindOptions = {},
	maxMatches = DEFAULT_MAX_THREAD_MATCHES
): SearchTurnsResult {
	const matchedTurnIds = new Set<string>();
	const { regex, error } = compileSearchPattern(query, opts);
	if (error) {
		return { matches: [], matchedTurnIds, toolMatchCount: 0, capped: false, error };
	}
	if (!regex || turns.length === 0) {
		return { matches: [], matchedTurnIds, toolMatchCount: 0, capped: false, error: null };
	}

	const scope: ThreadSearchScope = opts.scope ?? 'all';
	const matches: InThreadMatch[] = [];
	let toolMatchCount = 0;
	let capped = false;
	const unitCounts = new Map<string, number>();

	const scanField = (
		text: string | undefined,
		meta: {
			turnId: string;
			turnIdx: number;
			source: MatchSource;
			stepId?: string;
			parentStepId?: string;
			stepKind?: string;
			stepLabel?: string;
			inWorkLog: boolean;
		}
	): void => {
		if (!text || capped) return;
		const remaining = maxMatches - matches.length;
		if (remaining <= 0) {
			capped = true;
			return;
		}
		const spans = findRegexSpans(text, regex, remaining + 1);
		if (spans.length === 0) return;

		const unitKey = `${meta.turnId}:${meta.source}:${meta.stepId ?? ''}`;
		let occ = unitCounts.get(unitKey) ?? 0;
		for (const [s, e] of spans) {
			if (matches.length >= maxMatches) {
				capped = true;
				break;
			}
			const { snippet, matchStart, matchEnd } = buildSnippet(text, s, e);
			matches.push({
				id: `${meta.turnId}:${meta.source}:${meta.stepId ?? ''}:${matches.length}`,
				turnId: meta.turnId,
				turnIdx: meta.turnIdx,
				source: meta.source,
				stepId: meta.stepId,
				parentStepId: meta.parentStepId,
				stepKind: meta.stepKind,
				stepLabel: meta.stepLabel,
				occurrenceInUnit: occ,
				snippet,
				matchStart,
				matchEnd,
				inWorkLog: meta.inWorkLog
			});
			occ += 1;
			matchedTurnIds.add(meta.turnId);
			if (meta.inWorkLog) toolMatchCount += 1;
		}
		unitCounts.set(unitKey, occ);
	};

	const scanStep = (
		turnId: string,
		turnIdx: number,
		step: ToolStep,
		parentStepId?: string
	): void => {
		if (capped) return;
		const label = stepDisplayLabel(step);
		// A compaction draws as its own row: search what that row shows, not the step's raw fields.
		const fields =
			step.kind === 'compaction' ? compactionSearchFields(step) : rawStepFields(step);
		for (const f of fields) {
			if (f) {
				scanField(f, {
					turnId,
					turnIdx,
					source: 'tool',
					stepId: step.id,
					parentStepId,
					stepKind: step.kind,
					stepLabel: label,
					inWorkLog: true
				});
			}
		}
		if (Array.isArray(step.substeps)) {
			for (const sub of step.substeps) {
				scanStep(turnId, turnIdx, sub, parentStepId ?? step.id);
			}
		}
	};

	for (let i = 0; i < turns.length; i += 1) {
		if (capped) break;
		const turn = turns[i];
		const turnIdx = typeof turn.index === 'number' && turn.index >= 0 ? turn.index : i;

		if (scope === 'all' && turn.system_note && showsSystemNote(turn, turns[i - 1])) {
			scanField(turn.system_note, {
				turnId: turn.id,
				turnIdx,
				source: 'system',
				inWorkLog: false
			});
		}

		// A turn with a system note draws the note (or a compaction row), never its prompt.
		if ((scope === 'all' || scope === 'prompts') && turn.prompt && !turn.system_note) {
			scanField(turn.prompt, {
				turnId: turn.id,
				turnIdx,
				source: 'prompt',
				inWorkLog: false
			});
		}

		if (scope === 'all' || scope === 'tools') {
			if (Array.isArray(turn.steps)) {
				for (const st of turn.steps) {
					scanStep(turn.id, turnIdx, st);
				}
			}
			for (const ap of getTurnApprovals(turn)) {
				if (ap.command) {
					scanField(ap.command, {
						turnId: turn.id,
						turnIdx,
						source: 'tool',
						stepKind: 'approval',
						stepLabel: 'Approval',
						inWorkLog: false
					});
				}
				if (ap.reason) {
					scanField(ap.reason, {
						turnId: turn.id,
						turnIdx,
						source: 'tool',
						stepKind: 'approval',
						stepLabel: 'Approval',
						inWorkLog: false
					});
				}
			}
		}

		if (scope === 'all' || scope === 'replies') {
			let scannedBlocks = false;
			if (Array.isArray(turn.blocks) && turn.blocks.length > 0) {
				for (const blk of turn.blocks) {
					if (blk.kind === 'text' && blk.text) {
						scannedBlocks = true;
						scanField(blk.text, {
							turnId: turn.id,
							turnIdx,
							source: 'reply',
							inWorkLog: false
						});
					}
				}
			}
			if (!scannedBlocks && turn.assistant_md) {
				scanField(turn.assistant_md, {
					turnId: turn.id,
					turnIdx,
					source: 'reply',
					inWorkLog: false
				});
			}
		}
	}

	return { matches, matchedTurnIds, toolMatchCount, capped, error: null };
}

/**
 * Splits a snippet around its match and trims the text before the match to
 * `maxLead` characters, so the matched word stays visible in a narrow
 * single-line row (sidebar, palette, matches list).
 */
export function compactSnippetSegments(
	snippet: string,
	matchStart: number,
	matchEnd: number,
	maxLead = 24
): HighlightSegment[] {
	const segments = splitSnippetBySpan(snippet, matchStart, matchEnd);
	const first = segments[0];
	if (segments.length > 1 && first && !first.match && first.text.length > maxLead) {
		const tail = first.text.slice(first.text.length - maxLead);
		const space = tail.indexOf(' ');
		const cut = space >= 0 && space < 10 ? tail.slice(space + 1) : tail;
		segments[0] = { text: `…${cut}`, match: false };
	}
	return segments;
}
