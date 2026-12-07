// An agent's words as the dashboard draws them (council r1). Agents write
// markdown, and the api hands it over with its newlines folded, so a list
// arrives as "Both are done. - **main:** `/home/dev/kanali` was ...". The
// dashboard showed the asterisks and backticks as text. This reads the
// small part of markdown agents use (bold, inline code, lists, headings)
// into parts a component draws as elements, never as HTML, so nothing an
// agent writes is parsed as markup. AgentText.svelte (lib/hk) draws them.

export type Inline = { kind: 'text' | 'strong' | 'code'; text: string };
export type Block = { kind: 'p'; parts: Inline[] } | { kind: 'ul' | 'ol'; items: Inline[][] };

const BULLET = /^\s*[-*•]\s+/;
const NUMBER = /^\s*\d{1,3}[.)]\s+/;
const HEADING = /^\s*#{1,6}\s+/;

/**
 * Puts a folded list back on its own lines: a "- " or "1. " that follows
 * the end of a sentence or a label (". ", ": ", ") ", "** ") starts an
 * item. A dash inside a sentence ("a - b") is left alone.
 */
function unfold(text: string): string {
	return text.replace(/([.:!?)]|\*\*|`)[ \t]+([-*•]|\d{1,3}[.)])[ \t]+(?=\S)/g, '$1\n$2 ');
}

/** Bold and inline code in one line of text; markers left unmatched are dropped. */
export function inline(line: string): Inline[] {
	const out: Inline[] = [];
	const push = (kind: Inline['kind'], text: string) => {
		if (!text) return;
		const last = out[out.length - 1];
		if (last && last.kind === kind && kind === 'text') last.text += text;
		else out.push({ kind, text });
	};
	// Links keep their words: complete [text](url) and API-truncated links
	// like [APK](htt… or [apps/login/svelte.config.js](../shule… or [path…
	let s = line.replace(/\[([^\]\n]+)\]\((?:[^)\s]+)\)/g, '$1');
	s = s.replace(/\[([^\]\n]+)\]\([^)\s]*(?:\.{3}|…)/g, '$1…');
	s = s.replace(/\[([^\]\n]+)\]\([^)\s]*$/g, '$1');
	s = s.replace(/\[([^\]\n]+(?:\.{3}|…))$/g, '$1');
	const code = /`([^`\n]+)`/g;
	let at = 0;
	for (const m of s.matchAll(code)) {
		strong(s.slice(at, m.index), push);
		push('code', m[1]);
		at = m.index + m[0].length;
	}
	strong(s.slice(at), push);
	return out;
}

function strong(s: string, push: (kind: Inline['kind'], text: string) => void) {
	const re = /\*\*(?=\S)([^*\n]+?)\*\*|__(?=\S)([^_\n]+?)__/g;
	let at = 0;
	for (const m of s.matchAll(re)) {
		push('text', loose(s.slice(at, m.index)));
		push('strong', m[1] ?? m[2]);
		at = m.index + m[0].length;
	}
	push('text', loose(s.slice(at)));
}

/** A marker with no partner (a text cut mid-span) is dropped, not shown. */
function loose(s: string): string {
	return s.replace(/\*\*|`/g, '');
}

/** The blocks of a message: paragraphs and lists. */
export function blocks(text: string): Block[] {
	const out: Block[] = [];
	let para: string[] = [];
	const flush = () => {
		if (para.length) out.push({ kind: 'p', parts: inline(para.join('\n')) });
		para = [];
	};
	for (const raw of unfold(text).split('\n')) {
		const line = raw.trimEnd();
		const kind = BULLET.test(line) ? 'ul' : NUMBER.test(line) ? 'ol' : undefined;
		if (kind) {
			flush();
			const item = inline(line.replace(kind === 'ul' ? BULLET : NUMBER, ''));
			const last = out[out.length - 1];
			if (last && last.kind === kind) last.items.push(item);
			else out.push({ kind, items: [item] });
		} else if (!line.trim()) {
			flush();
		} else if (HEADING.test(line)) {
			flush();
			out.push({
				kind: 'p',
				parts: [{ kind: 'strong', text: plainLine(line.replace(HEADING, '')) }]
			});
		} else {
			para.push(line);
		}
	}
	flush();
	return out;
}

function plainLine(s: string): string {
	return inline(s)
		.map((p) => p.text)
		.join('');
}

/**
 * One line for a preview (Recent activity, Events, a clamped message):
 * list items joined with " · ", headings and bold as plain words, inline
 * code kept as code.
 */
export function preview(text: string): Inline[] {
	const out: Inline[] = [];
	const add = (parts: Inline[]) => {
		for (const p of parts) {
			const part: Inline = p.kind === 'strong' ? { kind: 'text', text: p.text } : { ...p };
			const last = out[out.length - 1];
			if (last && last.kind === 'text' && part.kind === 'text') last.text += part.text;
			else out.push(part);
		}
	};
	const sep = (s: string) => {
		if (out.length) add([{ kind: 'text', text: s }]);
	};
	for (const b of blocks(text)) {
		if (b.kind === 'p') {
			sep(' ');
			add(b.parts.map((p) => ({ ...p, text: p.text.replace(/\s*\n\s*/g, ' ') })));
		} else {
			for (const item of b.items) {
				sep(' · ');
				add(item);
			}
		}
	}
	return out;
}

/** The words alone, every marker removed: for a title or an aria-label. */
export function plain(text: string): string {
	return preview(text)
		.map((p) => p.text)
		.join('');
}
