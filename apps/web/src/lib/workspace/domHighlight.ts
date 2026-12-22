import {
	compileSearchPattern,
	DEFAULT_MAX_THREAD_MATCHES,
	findRegexSpans,
	type MatchSource
} from './threadSearch';
import type { FindOptions, ThreadSearchScope } from './types';

export const FIND_MATCH_HIGHLIGHT = 'ws-find-match';
export const FIND_ACTIVE_HIGHLIGHT = 'ws-find-active';

export interface DomSearchRange {
	range: Range;
	turnId: string;
	source: MatchSource;
	stepId?: string;
	/** 0-based index of this DOM match within its (turnId, source, stepId) unit. */
	occurrenceInUnit: number;
	/** Normalized vertical position [0..1] inside the scroll container (for Overview Ruler). */
	ratio: number;
}

export interface DomHighlightResult {
	ranges: DomSearchRange[];
	capped: boolean;
	supported: boolean;
}

const SKIP_ELEMENT_SELECTOR = [
	'[data-find-ignore]',
	'.user-turn-actions',
	'.turn-foot',
	'.turn-info-pop',
	'.code-head',
	'.code-copy',
	'.worklog-head',
	'.step-copy',
	'.step-dur',
	'.step-chev',
	'.ws-kbd',
	'svg',
	'.mermaid',
	'.pele-diagram',
	'script',
	'style',
	'textarea',
	'input'
].join(', ');

/**
 * Block-level containers whose descendant text nodes are concatenated into a
 * single contiguous virtual string so matches spanning inline elements
 * (e.g. syntax-highlighted `<span>` tokens inside `<pre><code>` or `<strong>`
 * inside Markdown paragraphs) highlight seamlessly as one Range.
 */
const SEARCHABLE_UNIT_SELECTORS: Record<MatchSource, string[]> = {
	prompt: ['.user-text', '.peer-body'],
	reply: ['.ws-md-block p', '.ws-md-block li', '.ws-md-block h1', '.ws-md-block h2', '.ws-md-block h3', '.ws-md-block h4', '.ws-md-block h5', '.ws-md-block h6', '.ws-md-block blockquote', '.ws-md-block td', '.ws-md-block th', '.ws-md-block pre code'],
	tool: ['.step-item', '.inline-approval-wrap'],
	system: ['.system-note-line']
};

interface TextSegment {
	node: Text;
	start: number;
	end: number;
}

export function supportsCssHighlights(): boolean {
	return (
		typeof window !== 'undefined' &&
		typeof CSS !== 'undefined' &&
		'highlights' in CSS &&
		typeof (globalThis as unknown as { Highlight?: unknown }).Highlight === 'function'
	);
}

function isSkippedElement(el: Element | null, boundary: Element): boolean {
	let cur: Element | null = el;
	while (cur && cur !== boundary) {
		if (cur.matches(SKIP_ELEMENT_SELECTOR)) return true;
		cur = cur.parentElement;
	}
	return false;
}

/**
 * Collects descendant text nodes of `root` in document order while skipping
 * UI chrome (buttons, copy labels, SVGs, diagrams) and avoiding nested block
 * duplication when `nestedStopSelector` is supplied.
 */
function collectTextSegments(
	root: Element,
	skipNestedBlockSelector?: string
): { text: string; segments: TextSegment[] } {
	const segments: TextSegment[] = [];
	let text = '';
	const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
		acceptNode(node) {
			if (!node.nodeValue) return NodeFilter.FILTER_REJECT;
			const parent = node.parentElement;
			if (!parent) return NodeFilter.FILTER_REJECT;
			if (isSkippedElement(parent, root)) return NodeFilter.FILTER_REJECT;
			if (skipNestedBlockSelector) {
				let cur: Element | null = parent;
				while (cur && cur !== root) {
					if (cur.matches(skipNestedBlockSelector)) return NodeFilter.FILTER_REJECT;
					cur = cur.parentElement;
				}
			}
			return NodeFilter.FILTER_ACCEPT;
		}
	});

	let current = walker.nextNode();
	while (current) {
		const t = current as Text;
		const val = t.nodeValue ?? '';
		if (val.length > 0) {
			const start = text.length;
			text += val;
			segments.push({ node: t, start, end: text.length });
		}
		current = walker.nextNode();
	}
	return { text, segments };
}

function locateInSegments(
	segments: TextSegment[],
	offset: number,
	isEnd: boolean
): { node: Text; offset: number } | null {
	let lo = 0;
	let hi = segments.length - 1;
	while (lo <= hi) {
		const mid = (lo + hi) >> 1;
		const seg = segments[mid];
		if (isEnd ? offset <= seg.start : offset < seg.start) {
			hi = mid - 1;
		} else if (isEnd ? offset > seg.end : offset >= seg.end) {
			lo = mid + 1;
		} else {
			return { node: seg.node, offset: offset - seg.start };
		}
	}
	return null;
}

function scopeAllowsSource(scope: ThreadSearchScope, source: MatchSource): boolean {
	if (scope === 'all') return true;
	if (scope === 'prompts') return source === 'prompt';
	if (scope === 'replies') return source === 'reply';
	if (scope === 'tools') return source === 'tool';
	return true;
}

/**
 * Scans rendered turns inside `scrollEl`, creates exact DOM `Range` objects
 * for every word/substring occurrence, and computes normalized vertical tick
 * positions `[0..1]` for the scrollbar Overview Ruler.
 *
 * Zero DOM mutation: leaves Svelte nodes, Markdown HTML, code blocks, and
 * event listeners completely untouched.
 */
export function collectDomSearchRanges(
	scrollEl: HTMLElement | null,
	query: string,
	opts: FindOptions = {},
	maxRanges = DEFAULT_MAX_THREAD_MATCHES
): DomHighlightResult {
	const supported = supportsCssHighlights();
	if (!scrollEl || typeof document === 'undefined') {
		return { ranges: [], capped: false, supported };
	}
	const { regex, error } = compileSearchPattern(query, opts);
	if (!regex || error) {
		return { ranges: [], capped: false, supported };
	}

	const scope: ThreadSearchScope = opts.scope ?? 'all';
	const scrollRect = scrollEl.getBoundingClientRect();
	const scrollTop = scrollEl.scrollTop;
	const scrollHeight = Math.max(1, scrollEl.scrollHeight);

	const turns = scrollEl.querySelectorAll<HTMLElement>('[data-turn-id]');
	const ranges: DomSearchRange[] = [];
	const unitCounts = new Map<string, number>();
	let capped = false;

	const scanContainer = (
		el: Element,
		turnId: string,
		source: MatchSource,
		stepId?: string,
		skipNestedSelector?: string
	): void => {
		if (capped) return;
		const { text, segments } = collectTextSegments(el, skipNestedSelector);
		if (!text || segments.length === 0) return;

		const remaining = maxRanges - ranges.length;
		if (remaining <= 0) {
			capped = true;
			return;
		}
		const spans = findRegexSpans(text, regex, remaining + 1);
		if (spans.length === 0) return;

		const unitKey = `${turnId}:${source}:${stepId ?? ''}`;
		let occ = unitCounts.get(unitKey) ?? 0;

		for (const [start, end] of spans) {
			if (ranges.length >= maxRanges) {
				capped = true;
				break;
			}
			const startPos = locateInSegments(segments, start, false);
			const endPos = locateInSegments(segments, end, true);
			if (!startPos || !endPos) continue;
			const range = document.createRange();
			try {
				range.setStart(startPos.node, startPos.offset);
				range.setEnd(endPos.node, endPos.offset);
			} catch {
				continue;
			}
			const rect =
				typeof range.getBoundingClientRect === 'function'
					? range.getBoundingClientRect()
					: (startPos.node.parentElement?.getBoundingClientRect() ?? { top: 0, height: 0 });
			const contentY = rect.top - scrollRect.top + scrollTop + rect.height / 2;
			const ratio = Math.max(0, Math.min(1, contentY / scrollHeight));
			ranges.push({
				range,
				turnId,
				source,
				stepId,
				occurrenceInUnit: occ,
				ratio
			});
			occ += 1;
		}
		unitCounts.set(unitKey, occ);
	};

	const replyNestedStop = 'p, li, blockquote, pre, td, th, h1, h2, h3, h4, h5, h6';

	for (const turnEl of turns) {
		if (capped) break;
		const turnId = turnEl.dataset.turnId;
		if (!turnId) continue;

		if (scopeAllowsSource(scope, 'system')) {
			for (const el of turnEl.querySelectorAll(SEARCHABLE_UNIT_SELECTORS.system.join(', '))) {
				scanContainer(el, turnId, 'system');
			}
		}

		if (scopeAllowsSource(scope, 'prompt')) {
			for (const el of turnEl.querySelectorAll(SEARCHABLE_UNIT_SELECTORS.prompt.join(', '))) {
				scanContainer(el, turnId, 'prompt');
			}
		}

		if (scopeAllowsSource(scope, 'tool')) {
			// Scan each visible .step-item individually so stepId stays exact.
			for (const stepEl of turnEl.querySelectorAll<HTMLElement>('.step-item')) {
				// Avoid double-scanning nested step-items inside parent step-items.
				scanContainer(stepEl, turnId, 'tool', stepEl.dataset.stepId || undefined, '.step-item');
			}
			for (const apprEl of turnEl.querySelectorAll('.inline-approval-wrap')) {
				scanContainer(apprEl, turnId, 'tool');
			}
		}

		if (scopeAllowsSource(scope, 'reply')) {
			const replyBlocks = turnEl.querySelectorAll(SEARCHABLE_UNIT_SELECTORS.reply.join(', '));
			for (const blk of replyBlocks) {
				// Markdown inside a step (a compaction's summary) belongs to that step.
				if (blk.closest('.step-item')) continue;
				scanContainer(blk, turnId, 'reply', undefined, replyNestedStop);
			}
		}
	}

	// Ensure matches always step strictly top-to-bottom in visual DOM reading order
	// (important when assistant prose and tool folds interleave within a single turn).
	if (ranges.length > 1) {
		ranges.sort((a, b) => {
			try {
				return a.range.compareBoundaryPoints(Range.START_TO_START, b.range);
			} catch {
				return a.ratio - b.ratio;
			}
		});
	}

	return { ranges, capped, supported };
}

/**
 * Registers all match Ranges and the single active Range with the browser's
 * CSS Custom Highlight API (`::highlight(ws-find-match)` and `::highlight(ws-find-active)`).
 */
export function applyCssHighlights(
	ranges: readonly DomSearchRange[],
	activeIndex: number
): boolean {
	if (!supportsCssHighlights()) return false;
	const HighlightCtor = (
		globalThis as unknown as { Highlight: new (...r: AbstractRange[]) => Highlight }
	).Highlight;
	const registry = (CSS as unknown as { highlights: Map<string, Highlight> }).highlights;

	if (ranges.length === 0) {
		registry.delete(FIND_MATCH_HIGHLIGHT);
		registry.delete(FIND_ACTIVE_HIGHLIGHT);
		return true;
	}

	const inactiveRanges: Range[] = [];
	let activeRange: Range | null = null;
	const safeActive =
		activeIndex >= 0 && activeIndex < ranges.length ? activeIndex : -1;

	for (let i = 0; i < ranges.length; i += 1) {
		if (i === safeActive) {
			activeRange = ranges[i].range;
		} else {
			inactiveRanges.push(ranges[i].range);
		}
	}

	if (inactiveRanges.length > 0) {
		const hAll = new HighlightCtor(...inactiveRanges);
		hAll.priority = 1;
		registry.set(FIND_MATCH_HIGHLIGHT, hAll);
	} else {
		registry.delete(FIND_MATCH_HIGHLIGHT);
	}

	if (activeRange) {
		const hActive = new HighlightCtor(activeRange);
		hActive.priority = 2;
		registry.set(FIND_ACTIVE_HIGHLIGHT, hActive);
	} else {
		registry.delete(FIND_ACTIVE_HIGHLIGHT);
	}
	return true;
}

export function clearCssHighlights(): void {
	if (!supportsCssHighlights()) return;
	const registry = (CSS as unknown as { highlights: Map<string, Highlight> }).highlights;
	registry.delete(FIND_MATCH_HIGHLIGHT);
	registry.delete(FIND_ACTIVE_HIGHLIGHT);
}

/**
 * Smoothly scrolls `scrollEl` so the exact matched `Range` sits comfortably
 * centered inside the viewport (respecting floating find bar clearance).
 */
export function scrollRangeIntoView(
	scrollEl: HTMLElement | null,
	range: Range | null,
	behavior: ScrollBehavior = 'smooth'
): void {
	if (!scrollEl || !range) return;
	const rect =
		typeof range.getBoundingClientRect === 'function'
			? range.getBoundingClientRect()
			: { top: 0, width: 0, height: 0 };
	if (rect.width === 0 && rect.height === 0) {
		// Fallback to parent element if Range rect collapsed.
		const container =
			range.startContainer instanceof Element
				? range.startContainer
				: range.startContainer.parentElement;
		container?.scrollIntoView({ block: 'center', behavior });
		return;
	}
	const scrollRect = scrollEl.getBoundingClientRect();
	const currentOffsetInContainer = rect.top - scrollRect.top + scrollEl.scrollTop;
	const targetTop = Math.max(
		0,
		currentOffsetInContainer - scrollEl.clientHeight * 0.42 + rect.height / 2
	);
	scrollEl.scrollTo({ top: targetTop, behavior });
}
