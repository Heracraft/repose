import { diffWordsWithSpace, parsePatch, structuredPatch } from 'diff';
import type { StructuredPatchHunk } from 'diff';
import { escapeHtml, highlightLine } from './highlight';

export interface WordSpan {
	text: string;
	changed: boolean;
}

export type DiffLineKind = 'context' | 'add' | 'del';

export interface DiffLine {
	kind: DiffLineKind;
	oldLine: number | null;
	newLine: number | null;
	content: string;
	words?: WordSpan[];
}

export interface DiffHunk {
	header: string;
	oldStart: number;
	oldLines: number;
	newStart: number;
	newLines: number;
	lines: DiffLine[];
}

export interface ComputedDiff {
	hunks: DiffHunk[];
	additions: number;
	deletions: number;
}

export interface MultiFileDiffSection {
	path: string;
	oldPath?: string;
	hunks: DiffHunk[];
	additions: number;
	deletions: number;
}

export interface SplitDiffRow {
	left: DiffLine | null;
	right: DiffLine | null;
}

const MAX_WORD_DIFF_LINE_LEN = 1200;

function computeWordPair(
	oldText: string,
	newText: string
): { oldWords: WordSpan[]; newWords: WordSpan[] } | null {
	if (
		!oldText ||
		!newText ||
		oldText.length > MAX_WORD_DIFF_LINE_LEN ||
		newText.length > MAX_WORD_DIFF_LINE_LEN
	) {
		return null;
	}

	const parts = diffWordsWithSpace(oldText, newText);
	let unchangedChars = 0;
	let totalChars = 0;
	const oldWords: WordSpan[] = [];
	const newWords: WordSpan[] = [];

	for (const part of parts) {
		const len = part.value.length;
		if (part.removed) {
			oldWords.push({ text: part.value, changed: true });
			totalChars += len;
		} else if (part.added) {
			newWords.push({ text: part.value, changed: true });
			totalChars += len;
		} else {
			oldWords.push({ text: part.value, changed: false });
			newWords.push({ text: part.value, changed: false });
			unchangedChars += len;
			totalChars += len;
		}
	}

	// Skip intra-line highlighting when the two lines share almost nothing.
	if (totalChars === 0 || unchangedChars / totalChars < 0.2) {
		return null;
	}

	return { oldWords, newWords };
}

function enrichWordDiffs(lines: DiffLine[]): void {
	let i = 0;
	while (i < lines.length) {
		if (lines[i].kind !== 'del') {
			i += 1;
			continue;
		}

		const delStart = i;
		while (i < lines.length && lines[i].kind === 'del') {
			i += 1;
		}
		const delEnd = i;

		const addStart = i;
		while (i < lines.length && lines[i].kind === 'add') {
			i += 1;
		}
		const addEnd = i;

		const pairCount = Math.min(delEnd - delStart, addEnd - addStart);
		for (let k = 0; k < pairCount; k += 1) {
			const delLine = lines[delStart + k];
			const addLine = lines[addStart + k];
			const pair = computeWordPair(delLine.content, addLine.content);
			if (pair) {
				delLine.words = pair.oldWords;
				addLine.words = pair.newWords;
			}
		}
	}
}

function convertPatchHunk(raw: StructuredPatchHunk): {
	hunk: DiffHunk;
	additions: number;
	deletions: number;
} {
	const lines: DiffLine[] = [];
	let oldNo = raw.oldStart;
	let newNo = raw.newStart;
	let additions = 0;
	let deletions = 0;

	for (const entry of raw.lines) {
		if (entry.startsWith('\\')) continue;
		const prefix = entry[0];
		const content = entry.slice(1);

		if (prefix === '+') {
			lines.push({
				kind: 'add',
				oldLine: null,
				newLine: newNo,
				content
			});
			newNo += 1;
			additions += 1;
		} else if (prefix === '-') {
			lines.push({
				kind: 'del',
				oldLine: oldNo,
				newLine: null,
				content
			});
			oldNo += 1;
			deletions += 1;
		} else {
			lines.push({
				kind: 'context',
				oldLine: oldNo,
				newLine: newNo,
				content
			});
			oldNo += 1;
			newNo += 1;
		}
	}

	enrichWordDiffs(lines);

	return {
		hunk: {
			header: `@@ -${raw.oldStart},${raw.oldLines} +${raw.newStart},${raw.newLines} @@`,
			oldStart: raw.oldStart,
			oldLines: raw.oldLines,
			newStart: raw.newStart,
			newLines: raw.newLines,
			lines
		},
		additions,
		deletions
	};
}

function normalizeNewlines(text: string): string {
	return text.replace(/\r\n/g, '\n');
}

/**
 * Computes Myers line diff hunks with old/new line numbers and intra-line
 * word-level change spans between two file contents.
 */
export function computeFileHunks(
	oldContent: string,
	newContent: string,
	opts?: { context?: number; filePath?: string }
): ComputedDiff {
	const oldNorm = normalizeNewlines(oldContent ?? '');
	const newNorm = normalizeNewlines(newContent ?? '');
	if (oldNorm === newNorm) {
		return { hunks: [], additions: 0, deletions: 0 };
	}

	const name = opts?.filePath ?? 'file';
	const patch = structuredPatch(name, name, oldNorm, newNorm, '', '', {
		context: opts?.context ?? 3
	});

	const hunks: DiffHunk[] = [];
	let additions = 0;
	let deletions = 0;

	for (const raw of patch.hunks) {
		const converted = convertPatchHunk(raw);
		hunks.push(converted.hunk);
		additions += converted.additions;
		deletions += converted.deletions;
	}

	return { hunks, additions, deletions };
}

const MAX_INLINE_DIFF_CACHE = 400;
const MAX_INLINE_DIFF_CACHE_INPUT = 65_536;
const inlineEditDiffCache = new Map<string, ComputedDiff>();

/**
 * Computes a compact Myers line + word diff for an inline tool Edit/Write card.
 */
export function computeInlineEditDiff(
	oldStr: string,
	newStr: string,
	opts?: { context?: number; filePath?: string }
): ComputedDiff {
	const oldNorm = normalizeNewlines(oldStr ?? '');
	const newNorm = normalizeNewlines(newStr ?? '');
	if (!oldNorm && !newNorm) {
		return { hunks: [], additions: 0, deletions: 0 };
	}

	const cacheable = oldNorm.length + newNorm.length <= MAX_INLINE_DIFF_CACHE_INPUT;
	const cacheKey = cacheable
		? `${opts?.context ?? 2}\0${opts?.filePath ?? ''}\0${oldNorm.length}:${newNorm.length}\0${oldNorm}\0${newNorm}`
		: '';
	if (cacheable) {
		const hit = inlineEditDiffCache.get(cacheKey);
		if (hit) {
			inlineEditDiffCache.delete(cacheKey);
			inlineEditDiffCache.set(cacheKey, hit);
			return hit;
		}
	}

	const result = computeInlineEditDiffUncached(oldNorm, newNorm, opts);
	if (cacheable) {
		inlineEditDiffCache.set(cacheKey, result);
		if (inlineEditDiffCache.size > MAX_INLINE_DIFF_CACHE) {
			const oldest = inlineEditDiffCache.keys().next().value;
			if (oldest !== undefined) inlineEditDiffCache.delete(oldest);
		}
	}
	return result;
}

function computeInlineEditDiffUncached(
	oldNorm: string,
	newNorm: string,
	opts?: { context?: number; filePath?: string }
): ComputedDiff {
	// Brand-new content with no previous snippet: render clean additions.
	if (!oldNorm && newNorm) {
		const rawLines = newNorm.split('\n');
		if (rawLines.length > 1 && rawLines[rawLines.length - 1] === '') {
			rawLines.pop();
		}
		const lines: DiffLine[] = rawLines.map((content, idx) => ({
			kind: 'add',
			oldLine: null,
			newLine: idx + 1,
			content
		}));
		return {
			hunks: [
				{
					header: `@@ -0,0 +1,${lines.length} @@`,
					oldStart: 0,
					oldLines: 0,
					newStart: 1,
					newLines: lines.length,
					lines
				}
			],
			additions: lines.length,
			deletions: 0
		};
	}

	return computeFileHunks(oldNorm, newNorm, {
		context: opts?.context ?? 2,
		filePath: opts?.filePath
	});
}

/**
 * Parses a unified diff string (fallback when full old/new contents are omitted)
 * into structured hunks with intra-line word diff spans.
 */
export function parseUnifiedDiff(unified: string): ComputedDiff {
	if (!unified?.trim()) {
		return { hunks: [], additions: 0, deletions: 0 };
	}
	const patches = parsePatch(normalizeNewlines(unified));
	const hunks: DiffHunk[] = [];
	let additions = 0;
	let deletions = 0;

	for (const patch of patches) {
		for (const raw of patch.hunks) {
			const converted = convertPatchHunk(raw);
			hunks.push(converted.hunk);
			additions += converted.additions;
			deletions += converted.deletions;
		}
	}

	return { hunks, additions, deletions };
}

function stripDiffPrefix(raw?: string): string {
	if (!raw) return '';
	const cleaned = raw.trim();
	if (cleaned === '/dev/null') return '';
	return cleaned.replace(/^[ab]\//, '');
}

/**
 * Parses a multi-file unified diff string into per-file sections so file headers
 * and per-file syntax highlighting stay accurate.
 */
export function parseMultiFileUnifiedDiff(unified: string): MultiFileDiffSection[] {
	if (!unified?.trim()) {
		return [];
	}
	const patches = parsePatch(normalizeNewlines(unified));
	const sections: MultiFileDiffSection[] = [];
	for (const patch of patches) {
		const newPath = stripDiffPrefix(patch.newFileName);
		const oldPath = stripDiffPrefix(patch.oldFileName);
		const path = newPath || oldPath || 'file';
		const hunks: DiffHunk[] = [];
		let additions = 0;
		let deletions = 0;
		for (const raw of patch.hunks) {
			const converted = convertPatchHunk(raw);
			hunks.push(converted.hunk);
			additions += converted.additions;
			deletions += converted.deletions;
		}
		sections.push({
			path,
			...(oldPath && oldPath !== path ? { oldPath } : {}),
			hunks,
			additions,
			deletions
		});
	}
	return sections;
}

/**
 * Converts a unified hunk into side-by-side rows for split diff view.
 */
export function toSplitRows(hunk: DiffHunk): SplitDiffRow[] {
	const rows: SplitDiffRow[] = [];
	const { lines } = hunk;
	let i = 0;

	while (i < lines.length) {
		const line = lines[i];
		if (line.kind === 'context') {
			rows.push({ left: line, right: line });
			i += 1;
			continue;
		}

		const dels: DiffLine[] = [];
		while (i < lines.length && lines[i].kind === 'del') {
			dels.push(lines[i]);
			i += 1;
		}
		const adds: DiffLine[] = [];
		while (i < lines.length && lines[i].kind === 'add') {
			adds.push(lines[i]);
			i += 1;
		}

		const count = Math.max(dels.length, adds.length);
		for (let k = 0; k < count; k += 1) {
			rows.push({
				left: dels[k] ?? null,
				right: adds[k] ?? null
			});
		}
	}

	return rows;
}

/**
 * Renders a single diff line as safe HTML: syntax-highlighted with highlight.js
 * when no intra-line word spans are attached, or with <mark> word highlights
 * on changed spans when paired with a counterpart line.
 */
export function renderDiffLineHtml(line: DiffLine, langOrPath?: string): string {
	if (line.words && line.words.length > 0 && line.kind !== 'context') {
		const cls = line.kind === 'add' ? 'ws-diff-word-add' : 'ws-diff-word-del';
		return line.words
			.map((span) =>
				span.changed
					? `<mark class="${cls}">${escapeHtml(span.text)}</mark>`
					: highlightLine(span.text, langOrPath)
			)
			.join('');
	}
	return highlightLine(line.content, langOrPath);
}

/**
 * Splits a repository-relative path into its directory prefix (always retaining
 * leading dots on hidden folders and the trailing '/') and basename.
 */
export function splitDiffPath(path: string): { dir: string; name: string } {
	const idx = path.lastIndexOf('/');
	if (idx < 0) return { dir: '', name: path };
	return { dir: path.slice(0, idx + 1), name: path.slice(idx + 1) };
}

/**
 * Shortens a directory prefix at clean path-segment boundaries ('…/anatomy/')
 * instead of mid-word or CSS RTL BiDi reordering (which scrambles leading dots
 * and trailing slashes into '..gitattributes').
 */
export function formatDiffDirPrefix(dir: string, maxChars?: number): string {
	if (!dir || maxChars === undefined || dir.length <= maxChars) return dir;
	const hasTrailingSlash = dir.endsWith('/');
	const trimmed = hasTrailingSlash ? dir.slice(0, -1) : dir;
	const segments = trimmed.split('/').filter((seg) => seg.length > 0);
	if (segments.length <= 1) return dir;

	const suffix = hasTrailingSlash ? '/' : '';
	const kept: string[] = [segments[segments.length - 1]];
	for (let i = segments.length - 2; i >= 0; i -= 1) {
		const next = [segments[i], ...kept];
		const candidate = `…/${next.join('/')}${suffix}`;
		if (candidate.length <= maxChars) {
			kept.unshift(segments[i]);
		} else {
			break;
		}
	}

	if (kept.length === segments.length) return dir;
	const shortened = `…/${kept.join('/')}${suffix}`;
	return shortened.length < dir.length ? shortened : dir;
}
