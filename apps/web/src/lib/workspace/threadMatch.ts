import type { ThreadSummary } from './types';

/** Words people say around the thing they are looking for. Dropped unless the query has nothing else. */
const STOP_WORDS: ReadonlySet<string> = new Set([
	'the',
	'that',
	'this',
	'thing',
	'where',
	'with',
	'from',
	'about',
	'for',
	'and',
	'when',
	'was',
	'were'
]);

const MIN_TYPO_LENGTH = 5;
/** Below this, a word has to be a whole part of a file name: "mac" is not machineState.ts. */
const MIN_FILE_PREFIX_LENGTH = 4;
const MIN_MID_WORD_LENGTH = 3;

const TITLE_PHRASE_BONUS = 10;
const TITLE_WORD_START = 100;
const TITLE_MID_WORD = 70;
const TITLE_TYPO = 60;
const META_MATCH = 40;
const META_TYPO = 25;
const FILE_MATCH = 20;

export type MatchableThread = Pick<ThreadSummary, 'title' | 'machine'> &
	Partial<
		Pick<
			ThreadSummary,
			| 'branch'
			| 'worktree'
			| 'agent'
			| 'model'
			| 'subagent_role'
			| 'status_line'
			| 'settled'
			| 'bucket'
			| 'updated_at'
		>
	>;

export interface ThreadMatchOptions {
	groupName?: string;
	editedFiles?: readonly string[];
}

export interface ThreadMatch {
	matched: boolean;
	/** How well the text matches; `compareThreadMatches` breaks ties by open, then newest. */
	score: number;
	/** The file that let this thread match, when no other field carried the word. */
	fileHint?: string;
}

const NO_MATCH: ThreadMatch = { matched: false, score: 0 };

function isWordChar(ch: string): boolean {
	return /[\p{L}\p{N}]/u.test(ch);
}

/** Lower-cased words with surrounding punctuation removed; `.env` and `c++` keep theirs. */
export function splitQueryWords(rawQuery: string): string[] {
	const out: string[] = [];
	for (const raw of rawQuery.toLowerCase().split(/\s+/)) {
		const word = raw.replace(/^["'`“”‘’([{<,;:!?]+/u, '').replace(/["'`“”‘’)\]}>.,;:!?…]+$/u, '');
		if (word && !out.includes(word)) out.push(word);
	}
	return out;
}

/** The words a thread has to contain: the query's words without filler, or all of them when it is only filler. */
export function effectiveQueryWords(rawQuery: string): string[] {
	const words = splitQueryWords(rawQuery);
	const kept = words.filter((w) => !STOP_WORDS.has(w));
	return kept.length > 0 ? kept : words;
}

/** True when the two differ by at most one inserted, removed or replaced character. */
export function withinOneEdit(a: string, b: string): boolean {
	if (a === b) return true;
	const [short, long] = a.length <= b.length ? [a, b] : [b, a];
	if (long.length - short.length > 1) return false;
	let i = 0;
	while (i < short.length && short[i] === long[i]) i += 1;
	return short.length === long.length
		? short.slice(i + 1) === long.slice(i + 1)
		: short.slice(i) === long.slice(i + 1);
}

function tokensOf(text: string): string[] {
	return text.split(/[^\p{L}\p{N}]+/u).filter(Boolean);
}

type Placement = 'start' | 'mid' | null;

/** Where `word` sits in `text`; both lower-cased. */
function placementOf(text: string, word: string): Placement {
	let at = text.indexOf(word);
	if (at < 0) return null;
	while (at >= 0) {
		if (at === 0 || !isWordChar(text[at - 1]) || !isWordChar(word[0])) return 'start';
		at = text.indexOf(word, at + 1);
	}
	// Scripts written without spaces have no word starts to find, so any place counts.
	return word.length >= MIN_MID_WORD_LENGTH || /[^ -~]/.test(word) ? 'mid' : null;
}

function typoIn(text: string, word: string): boolean {
	// One digit off is another number, not a typo.
	if (word.length < MIN_TYPO_LENGTH || /\d/.test(word)) return false;
	return tokensOf(text).some((token) => withinOneEdit(token, word));
}

/** `LeftRail.search.test.ts` gives left, rail, search, test, ts. */
function filePartsOf(segment: string): string[] {
	return tokensOf(segment.replace(/([\p{Ll}\p{N}])(\p{Lu})/gu, '$1 $2').toLowerCase());
}

function wordMatchesFile(path: string, word: string): boolean {
	const lower = path.toLowerCase();
	if (/[/.]/.test(word)) {
		const at = `/${lower}`.indexOf(`/${word.replace(/^\/+/, '')}`);
		if (at >= 0) return true;
	}
	const prefixOk = word.length >= MIN_FILE_PREFIX_LENGTH;
	for (const segment of path.split('/')) {
		const name = segment.toLowerCase();
		const stem = name.replace(/(?<=.)\..*$/, '');
		if (name === word || stem === word) return true;
		if (prefixOk && name.startsWith(word)) return true;
		for (const part of filePartsOf(segment)) {
			if (part === word || (prefixOk && part.startsWith(word))) return true;
		}
	}
	return false;
}

function fileNameOf(path: string): string {
	return path.replace(/\/+$/, '').split('/').pop() || path;
}

/**
 * Matches a thread against what somebody typed, word by word and in any order:
 * "mac freeze" finds "Freeze on the Mac mini". Each word has to be somewhere,
 * in the title, in what the row says about the thread, or in a file it edited.
 */
export function matchThreadQuery(
	thread: MatchableThread,
	rawQuery: string,
	opts?: ThreadMatchOptions
): ThreadMatch {
	const query = rawQuery.trim().toLowerCase().replace(/\s+/g, ' ');
	if (!query) return { matched: true, score: 0 };
	const words = effectiveQueryWords(query);
	const title = (thread.title ?? '').toLowerCase();
	const meta = [
		thread.machine,
		thread.branch,
		thread.worktree,
		thread.agent,
		thread.model,
		thread.subagent_role,
		thread.status_line,
		opts?.groupName
	]
		.filter(Boolean)
		.join('\n')
		.toLowerCase();
	// Nothing but punctuation: look for it as it was typed.
	if (words.length === 0) {
		if (title.includes(query)) return { matched: true, score: TITLE_MID_WORD };
		return meta.includes(query) ? { matched: true, score: META_MATCH } : NO_MATCH;
	}

	let total = 0;
	let fileHint: string | undefined;
	for (const word of words) {
		const inTitle = placementOf(title, word);
		if (inTitle === 'start') {
			total += TITLE_WORD_START;
			continue;
		}
		if (inTitle === 'mid') {
			total += TITLE_MID_WORD;
			continue;
		}
		if (placementOf(meta, word)) {
			total += META_MATCH;
			continue;
		}
		const file = opts?.editedFiles?.find((path) => wordMatchesFile(path, word));
		if (file) {
			total += FILE_MATCH;
			fileHint ??= fileNameOf(file);
			continue;
		}
		if (typoIn(title, word)) {
			total += TITLE_TYPO;
			continue;
		}
		if (typoIn(meta, word)) {
			total += META_TYPO;
			continue;
		}
		return NO_MATCH;
	}
	let score = total / words.length;
	if (words.length > 1 && title.includes(query)) score += TITLE_PHRASE_BONUS;
	return fileHint ? { matched: true, score, fileHint } : { matched: true, score };
}

export interface RankedThread<T extends MatchableThread = ThreadSummary> {
	thread: T;
	score: number;
	fileHint?: string;
}

function isDone(thread: MatchableThread): boolean {
	return Boolean(thread.settled) || thread.bucket === 'settled';
}

/** Best text match first, then open above Done, then newest. */
export function compareThreadMatches(a: RankedThread<MatchableThread>, b: RankedThread<MatchableThread>): number {
	if (a.score !== b.score) return b.score - a.score;
	const aDone = isDone(a.thread);
	if (aDone !== isDone(b.thread)) return aDone ? 1 : -1;
	return (Date.parse(b.thread.updated_at ?? '') || 0) - (Date.parse(a.thread.updated_at ?? '') || 0);
}

/**
 * Fills `cap` places from a ranked list and keeps up to `reserve` of them for
 * Done threads, so a page of open matches does not hide last week's.
 */
export function pickWithDoneReserve<T extends RankedThread<MatchableThread>>(
	ranked: readonly T[],
	cap: number,
	reserve: number
): T[] {
	const done = ranked.filter((r) => isDone(r.thread));
	const open = ranked.filter((r) => !isDone(r.thread));
	const openPicked = open.slice(0, cap - Math.min(reserve, done.length));
	const picked = new Set<T>([...openPicked, ...done.slice(0, cap - openPicked.length)]);
	return ranked.filter((r) => picked.has(r));
}

/**
 * Keeps rows where they are while one query is on screen: keys already shown
 * hold their place as long as their thread exists, and later matches go last.
 */
export function mergeFrozenOrder(
	shown: readonly string[],
	ranked: readonly string[],
	exists: (key: string) => boolean
): string[] {
	const kept = shown.filter(exists);
	const seen = new Set(kept);
	return [...kept, ...ranked.filter((key) => !seen.has(key))];
}

/** Common words of a described thread that say nothing about which one it is. */
const DESCRIPTION_FILLER: ReadonlySet<string> = new Set([
	...STOP_WORDS,
	...(
		'a an i in on of to it its is be been are at by as or if so we my me you our us they them he she do did does ' +
		'done has have had not but what which who how why than then there here into out over some any one ones ' +
		'thread threads chat conversation agent session find look looking worked working work asked talked ' +
		'something stuff ago last week day yesterday today'
	).split(' ')
]);

function stemOf(word: string): string {
	const stem = word.replace(/(?:ing|ed|es|s)$/, '');
	return stem.length >= 3 ? stem : word;
}

export interface DescribedThread {
	title: string;
	machine: string;
	updated_at: string;
	opening_prompt?: string;
	last_prompt?: string;
	edited_files?: readonly string[];
}

function textHasStem(text: string | undefined, word: string, stem: string): boolean {
	if (!text) return false;
	return tokensOf(text.toLowerCase()).some((token) =>
		stem.length < MIN_FILE_PREFIX_LENGTH ? stemOf(token) === stem || token === word : token.startsWith(stem)
	);
}

/**
 * Ranks threads by the words they share with a description, rarer words
 * counting more. Used where no machine is awake to ask a model. A thread that
 * shares one word of a long description is left out: it is not an answer.
 */
export function rankBySharedWords<T extends DescribedThread>(
	query: string,
	candidates: readonly T[],
	limit: number
): T[] {
	const all = splitQueryWords(query);
	const useful = all.filter((w) => !DESCRIPTION_FILLER.has(w));
	const words = useful.length > 0 ? useful : all;
	if (words.length === 0) return [];

	const hits = candidates.map((c) => {
		const weights = words.map((word) => {
			const stem = stemOf(word);
			let weight = 0;
			if (textHasStem(c.title, word, stem)) weight += 3;
			if (textHasStem(c.opening_prompt, word, stem)) weight += 2;
			if (textHasStem(c.last_prompt, word, stem)) weight += 1.5;
			if (c.edited_files?.some((path) => wordMatchesFile(path, word))) weight += 1.5;
			if (textHasStem(c.machine, word, stem)) weight += 1;
			return weight;
		});
		return { c, weights };
	});
	const rarity = words.map((_, i) => {
		const n = hits.reduce((sum, h) => sum + (h.weights[i] > 0 ? 1 : 0), 0);
		return Math.log(1 + candidates.length / Math.max(1, n));
	});
	const needed = words.length >= 3 ? 2 : 1;
	return hits
		.filter((h) => h.weights.filter((w) => w > 0).length >= needed)
		.map((h) => ({ c: h.c, score: h.weights.reduce((sum, w, i) => sum + w * rarity[i], 0) }))
		.sort(
			(a, b) =>
				b.score - a.score || (Date.parse(b.c.updated_at) || 0) - (Date.parse(a.c.updated_at) || 0)
		)
		.slice(0, limit)
		.map((r) => r.c);
}
