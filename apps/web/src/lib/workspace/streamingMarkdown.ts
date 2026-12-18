/**
 * Splits a streaming markdown string at top-level blank-line boundaries
 * outside fenced code blocks (``` or ~~~).
 *
 * Completed leading blocks stay byte-identical as tokens arrive at the tail,
 * so each finished paragraph or code fence hits the markdown+highlight cache
 * in O(1) and keeps its DOM node stable (preserving text selection and
 * avoiding O(N^2) re-highlighting during long streamed replies).
 */
export function splitStableMarkdownBlocks(source: string): string[] {
	if (!source) return [];

	const lines = source.split('\n');
	const blocks: string[] = [];
	let startIdx = 0;
	let fenceChar = '';
	let fenceLen = 0;

	for (let i = 0; i < lines.length; i += 1) {
		const line = lines[i];
		const trimmed = line.trimStart();

		// Track CommonMark fenced code blocks (``` or ~~~, 3+ chars).
		const first = trimmed[0];
		if (first === '`' || first === '~') {
			let run = 0;
			while (run < trimmed.length && trimmed[run] === first) run += 1;
			if (run >= 3) {
				if (fenceChar === '') {
					// Backtick info strings cannot contain backticks.
					if (first !== '`' || !trimmed.slice(run).includes('`')) {
						fenceChar = first;
						fenceLen = run;
					}
				} else if (first === fenceChar && run >= fenceLen && trimmed.slice(run).trim() === '') {
					fenceChar = '';
					fenceLen = 0;
				}
			}
		}

		// Split on top-level blank lines outside code fences, only when there is
		// non-empty content before AND more lines after (so trailing newlines stay
		// attached to the active tail block).
		if (fenceChar === '' && trimmed === '' && i > startIdx && i + 1 < lines.length) {
			const chunk = lines.slice(startIdx, i).join('\n');
			if (chunk.trim().length > 0) {
				blocks.push(chunk);
				startIdx = i + 1;
			}
		}
	}

	const tail = lines.slice(startIdx).join('\n');
	if (tail.length > 0 || blocks.length === 0) {
		blocks.push(tail);
	}
	return blocks;
}

const LINK_REF_DEF_RE = /(?:^|\n)[ ]{0,3}\[[^\]]+\]:[ \t]/;
const LIST_ITEM_START_RE = /^[ \t]*(?:[-*+]|\d+[.)])[ \t]+/;
const TOP_LEVEL_LIST_ITEM_RE = /^[ ]{0,3}(?:[-*+]|\d+[.)])[ \t]+/;
const INDENTED_CONTINUATION_RE = /^[ \t]+/;
const DETAILS_TAG_PRESENCE_RE = /<\/?details\b/i;
const DETAILS_OPEN_RE = /<details\b/gi;
const DETAILS_CLOSE_RE = /<\/details\s*>/gi;

function stripCodeForDetailsScan(text: string): string {
	const lines = text.split('\n');
	const outside: string[] = [];
	let fenceChar = '';
	let fenceLen = 0;

	for (const line of lines) {
		const trimmed = line.trimStart();
		const first = trimmed[0];
		if (first === '`' || first === '~') {
			let run = 0;
			while (run < trimmed.length && trimmed[run] === first) run += 1;
			if (run >= 3) {
				if (fenceChar === '') {
					if (first !== '`' || !trimmed.slice(run).includes('`')) {
						fenceChar = first;
						fenceLen = run;
						continue;
					}
				} else if (first === fenceChar && run >= fenceLen && trimmed.slice(run).trim() === '') {
					fenceChar = '';
					fenceLen = 0;
					continue;
				}
			}
		}
		if (fenceChar === '') {
			outside.push(line);
		}
	}

	return outside.join('\n').replace(/(`+)[\s\S]*?\1/g, '');
}

function chunkEndsInList(chunk: string): boolean {
	const lines = chunk.split('\n');
	for (let i = lines.length - 1; i >= 0; i -= 1) {
		const line = lines[i];
		if (line.trim().length === 0) continue;
		if (TOP_LEVEL_LIST_ITEM_RE.test(line)) return true;
		if (INDENTED_CONTINUATION_RE.test(line)) continue;
		return false;
	}
	return false;
}

/**
 * Splits assistant Markdown into cache-friendly blocks while preserving
 * CommonMark semantics for link-reference definitions, loose/ordered lists,
 * indented list continuations, and multi-paragraph `<details>` disclosures.
 */
export function splitAssistantMarkdownBlocks(source: string): string[] {
	if (!source) return [];
	if (LINK_REF_DEF_RE.test(source)) return [source];

	const raw = splitStableMarkdownBlocks(source);
	if (raw.length <= 1) return raw;

	const merged: string[] = [];
	let openDetails = 0;
	let prevInList: boolean = false;

	for (const chunk of raw) {
		const firstNonEmpty = chunk.split('\n').find((line) => line.trim().length > 0) ?? '';
		const isIndentedContinuation = INDENTED_CONTINUATION_RE.test(firstNonEmpty);
		const isContinuingListItem: boolean = prevInList && LIST_ITEM_START_RE.test(firstNonEmpty);

		if (merged.length > 0 && (openDetails > 0 || isIndentedContinuation || isContinuingListItem)) {
			merged[merged.length - 1] += `\n\n${chunk}`;
			if (!isIndentedContinuation) {
				prevInList = isContinuingListItem || chunkEndsInList(chunk);
			}
		} else {
			merged.push(chunk);
			prevInList = chunkEndsInList(chunk);
		}

		if (openDetails > 0 || DETAILS_TAG_PRESENCE_RE.test(chunk)) {
			const clean = stripCodeForDetailsScan(chunk);
			const opens = clean.match(DETAILS_OPEN_RE)?.length ?? 0;
			const closes = clean.match(DETAILS_CLOSE_RE)?.length ?? 0;
			openDetails = Math.max(0, openDetails + opens - closes);
		}
	}

	return merged;
}
