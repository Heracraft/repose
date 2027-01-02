/**
 * A tab is narrow, and two threads often share their first words ("Verify narrow connector
 * grant (#105)" and "... (#120)"). A label keeps the end that tells them apart: the head gives
 * way to an ellipsis and the tail stays whole.
 */
export interface TabLabel {
	head: string;
	/** Kept whole at the end of the tab. Empty when the title needs none. */
	tail: string;
}

const TAIL_MAX = 14;
/** A number at the end of a title: (#120), #120, v2, 3. */
const NUMBER_TAIL = /\s*(\(#?\d{1,6}\)|#\d{1,6}|\bv?\d{1,6})$/i;
/** Shared first letters that make two titles look alike in a tab. */
const ALIKE = 12;

function sharedPrefix(a: string, b: string): number {
	const n = Math.min(a.length, b.length);
	let i = 0;
	while (i < n && a[i].toLowerCase() === b[i].toLowerCase()) i += 1;
	return i;
}

function lastWord(title: string): string {
	const m = /\s(\S{2,})$/.exec(title);
	return m ? m[1] : '';
}

/**
 * Splits a title for a tab. `others` are the titles of the other open tabs. A title keeps its
 * end only when another open title starts with the same words and ends otherwise: then the
 * number at its end stays, or else its last word. Alone, a title gives all its room to its start.
 */
export function tabLabel(title: string, others: readonly string[] = []): TabLabel {
	const text = title.trim();
	const numbered = NUMBER_TAIL.exec(text);
	const word = numbered && numbered.index > 0 ? numbered[1] : lastWord(text);
	if (!word || word.length > TAIL_MAX || word.length >= text.length - 3) return { head: text, tail: '' };
	const end = (t: string) => {
		const n = NUMBER_TAIL.exec(t);
		return (n && n.index > 0 ? n[1] : lastWord(t)).toLowerCase();
	};
	for (const other of others) {
		const o = other.trim();
		if (!o || o === text) continue;
		if (sharedPrefix(text, o) >= ALIKE && end(o) !== word.toLowerCase()) {
			return { head: text.slice(0, text.length - word.length).trimEnd(), tail: word };
		}
	}
	return { head: text, tail: '' };
}

const NUMBER_MARK = /\(#?\d{1,6}\)|#\d{1,6}/g;

/** The words of a text, lower-cased, each with the place it ends at. */
function words(text: string): { word: string; end: number }[] {
	const plain = text.toLowerCase().replace(NUMBER_MARK, (m) => ' '.repeat(m.length));
	return Array.from(plain.matchAll(/[a-z0-9]+/g), (m) => ({ word: m[0], end: m.index + m[0].length }));
}

/** A row shows about this many letters of a line before it cuts it. */
const LINE_SHOWN = 48;

/**
 * A thread's line that says its title again ("Updated implementation for remove stale retry
 * loop ..." under "Remove stale retry loop (#102)") tells a reader of one row nothing. True
 * when the line opens with most of the title's words in a row, after at most three words of
 * its own, and what follows is at most three words or lies past what a row shows.
 */
export function lineRestatesTitle(line: string, title: string): boolean {
	const t = words(title).map((w) => w.word);
	const l = words(line);
	if (t.length < 2 || l.length === 0) return false;
	const need = Math.min(t.length, Math.max(3, Math.ceil(t.length * 0.6)));
	for (let at = 0; at < l.length && at <= 3; at += 1) {
		let run = 0;
		while (run < t.length && at + run < l.length && l[at + run].word === t[run]) run += 1;
		// A line cut short may end inside the title's next word.
		if (run < t.length && at + run === l.length - 1 && t[run].startsWith(l[at + run].word)) run += 1;
		if (run < need) continue;
		if (l.length - at - run <= 3 || l[at + run - 1].end >= LINE_SHOWN) return true;
	}
	return false;
}
