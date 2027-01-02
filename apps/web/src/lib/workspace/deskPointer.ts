/**
 * "this file" and "this page" in a message point at what stands beside the thread. An agent
 * cannot see your screen, so the composer offers the shown file (or the previewed address) as
 * a mention you can see and remove. This module only finds the phrase and says what to
 * insert; nothing here attaches anything.
 */

export interface DeskPointerDock {
	/** The file the dock shows, when it shows a file. */
	file?: { path: string; worktree?: string } | null;
	/** The port Preview shows, when the dock shows Preview on a port. */
	page?: { port: number; path?: string } | null;
}

export interface DeskPointer {
	kind: 'file' | 'page';
	/** What the chip reads: `@src/ledger.mjs`, or the address. */
	label: string;
	/** For a file: the path to send as a mention. */
	mention?: string;
	/** Where the phrase ends in the draft: the text goes in here. */
	at: number;
	/** The text that goes in, with its leading space. */
	insert: string;
}

const FILE_PHRASE = /\bthis\s+(?:file|document|doc|diff)\b/i;
const PAGE_PHRASE = /\bthis\s+(?:page|app|preview)\b/i;

function trimSlash(path: string): string {
	return path.replace(/\/+$/, '');
}

/**
 * A file's path as a mention names it: from the thread's checkout when the file is in it, else
 * from its own worktree when no checkout is known, else whole. A folder is no file: ''.
 */
export function deskMentionPath(path: string, worktree?: string, root?: string): string {
	const p = path.trim();
	if (!p) return '';
	const own = worktree ? trimSlash(worktree) : '';
	const full = p.startsWith('/') || !own ? p : `${own}/${p}`;
	const base = root ? trimSlash(root) : own;
	if (base && trimSlash(full) === base) return '';
	if (own && trimSlash(full) === own) return '';
	if (base && full.startsWith(`${base}/`)) return full.slice(base.length + 1);
	return full;
}

/** The address of a previewed port, as the agent on that machine reaches it. */
export function deskPageUrl(port: number, path?: string): string {
	const clean = path && path !== '/' ? (path.startsWith('/') ? path : `/${path}`) : '';
	return `http://localhost:${port}${clean}`;
}

/**
 * The suggestion for a draft, or null: no phrase, nothing of that kind beside the thread, or
 * the mention is in the draft already.
 */
export function deskPointerFor(
	draft: string,
	dock: DeskPointerDock,
	opts?: { root?: string }
): DeskPointer | null {
	if (!draft) return null;
	if (dock.file) {
		const m = FILE_PHRASE.exec(draft);
		const mention = m ? deskMentionPath(dock.file.path, dock.file.worktree, opts?.root) : '';
		if (m && mention && !draft.includes(`@${mention}`)) {
			const at = m.index + m[0].length;
			return { kind: 'file', label: `@${mention}`, mention, at, insert: tail(draft, at, `@${mention}`) };
		}
	}
	if (dock.page && Number.isInteger(dock.page.port) && dock.page.port > 0 && dock.page.port < 65536) {
		const m = PAGE_PHRASE.exec(draft);
		const url = deskPageUrl(dock.page.port, dock.page.path);
		if (m && !draft.includes(url)) {
			const at = m.index + m[0].length;
			return { kind: 'page', label: url, at, insert: tail(draft, at, url) };
		}
	}
	return null;
}

/** A space before, and one after when the phrase ends the draft, so typing goes on past it. */
function tail(draft: string, at: number, text: string): string {
	return draft.slice(at).trim() === '' ? ` ${text} ` : ` ${text}`;
}

/**
 * The draft with the suggestion in it. A caret at or after the phrase's end stays where it was
 * in the text that follows; one before the phrase does not move.
 */
export function applyDeskPointer(
	draft: string,
	caret: number,
	pointer: DeskPointer
): { draft: string; caret: number } {
	const at = Math.min(Math.max(pointer.at, 0), draft.length);
	// A draft that ends in spaces after the phrase keeps one space, not two.
	const rest = draft.slice(at);
	const after = pointer.insert.endsWith(' ') ? '' : rest;
	const next = `${draft.slice(0, at)}${pointer.insert}${after}`;
	const moved = caret >= at ? (after === '' ? next.length : caret + pointer.insert.length) : caret;
	return { draft: next, caret: Math.min(moved, next.length) };
}

/**
 * True while the caret sits right after a mention that is already whole (with or without
 * closing punctuation): the file list has nothing to add there.
 */
export function isWholeMention(query: string, mentioned: readonly string[]): boolean {
	return mentioned.some(
		(f) => query === f || (query.startsWith(f) && /^[.,;:!?)\]'"]+$/.test(query.slice(f.length)))
	);
}
