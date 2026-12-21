import type { ProjectWorkspaceThreads, WorkspaceThreadIndexEntry } from '$lib/api/types';
import type { AgentKind, ThreadSummary } from './types';

/**
 * The account's thread index (DECISIONS I-2609, amends I-2349). A device
 * that lists a machine's threads live saves the short list a sidebar row
 * needs; a device that never saw them reads it back while the machine rests
 * and cannot answer. The machine's own list replaces it at the next wake.
 */

export const MAX_INDEX_THREADS = 50;
export const MAX_INDEX_TITLE_CHARS = 200;
/** A new, renamed, pinned, settled or deleted thread reaches the account this soon. */
export const INDEX_PUSH_DELAY_MS = 4_000;
/** A thread that only moved its updated time waits this long, so a busy agent costs one save a minute. */
export const INDEX_TIME_PUSH_DELAY_MS = 60_000;
/** After a failed save a machine waits this long, doubling each time up to the cap. */
export const INDEX_RETRY_BASE_MS = 60_000;
export const INDEX_RETRY_MAX_MS = 30 * 60_000;

const KNOWN_AGENTS: ReadonlySet<string> = new Set([
	'claude',
	'codex',
	'opencode',
	'gemini',
	'agy',
	'pi'
]);

/** The index rows for one machine's live summaries, optimistic rows left out. */
export function toIndexEntries(summaries: readonly ThreadSummary[]): WorkspaceThreadIndexEntry[] {
	const out: WorkspaceThreadIndexEntry[] = [];
	for (const t of summaries) {
		if (out.length >= MAX_INDEX_THREADS) break;
		if (!t.id || t.id.startsWith('opt-thr-') || !t.updated_at) continue;
		const entry: WorkspaceThreadIndexEntry = {
			id: t.id,
			// eslint-disable-next-line no-control-regex -- titles must not carry control characters
			title: (t.title ?? '').replace(/[\s\u0000-\u001f\u007f]+/g, ' ').trim().slice(0, MAX_INDEX_TITLE_CHARS),
			agent: t.agent,
			pinned: Boolean(t.pinned),
			settled: Boolean(t.settled) || t.bucket === 'settled',
			updated_at: t.updated_at
		};
		if (t.created_at) entry.created_at = t.created_at;
		out.push(entry);
	}
	return out;
}

/** Changes when a row is added, removed, renamed, pinned or settled. */
export function indexShapeSignature(entries: readonly WorkspaceThreadIndexEntry[]): string {
	return [...entries]
		.sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
		.map((e) => `${e.id}\u0001${e.title}\u0001${e.agent}\u0001${e.pinned ? 1 : 0}${e.settled ? 1 : 0}`)
		.join('\u0002');
}

/** Changes when any row's updated time moves. */
export function indexTimeSignature(entries: readonly WorkspaceThreadIndexEntry[]): string {
	return [...entries]
		.sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
		.map((e) => `${e.id}\u0001${e.updated_at}`)
		.join('\u0002');
}

function sanitizeEntry(raw: unknown): WorkspaceThreadIndexEntry | null {
	if (!raw || typeof raw !== 'object') return null;
	const rec = raw as Record<string, unknown>;
	if (typeof rec.id !== 'string' || !rec.id) return null;
	if (typeof rec.agent !== 'string' || !KNOWN_AGENTS.has(rec.agent)) return null;
	if (typeof rec.updated_at !== 'string' || !Number.isFinite(Date.parse(rec.updated_at))) {
		return null;
	}
	const entry: WorkspaceThreadIndexEntry = {
		id: rec.id,
		title: typeof rec.title === 'string' ? rec.title.slice(0, MAX_INDEX_TITLE_CHARS) : '',
		agent: rec.agent,
		pinned: rec.pinned === true,
		settled: rec.settled === true,
		updated_at: rec.updated_at
	};
	if (typeof rec.created_at === 'string' && Number.isFinite(Date.parse(rec.created_at))) {
		entry.created_at = rec.created_at;
	}
	return entry;
}

export interface MachineThreadIndex {
	slug: string;
	updatedAtMs: number;
	threads: WorkspaceThreadIndexEntry[];
}

/** Reads a GET /me/workspace-threads answer, dropping rows this build cannot draw. */
export function parseThreadIndexes(
	projects: readonly ProjectWorkspaceThreads[] | null | undefined
): MachineThreadIndex[] {
	const out: MachineThreadIndex[] = [];
	for (const p of projects ?? []) {
		if (!p || typeof p.slug !== 'string' || !p.slug) continue;
		const updatedAtMs = Date.parse(p.updated_at);
		if (!Number.isFinite(updatedAtMs)) continue;
		const threads: WorkspaceThreadIndexEntry[] = [];
		const seen = new Set<string>();
		for (const raw of Array.isArray(p.threads) ? p.threads : []) {
			const entry = sanitizeEntry(raw);
			if (!entry || seen.has(entry.id) || threads.length >= MAX_INDEX_THREADS) continue;
			seen.add(entry.id);
			threads.push(entry);
		}
		out.push({ slug: p.slug, updatedAtMs, threads });
	}
	return out;
}

/** A sidebar summary for an index row this device has no richer copy of. */
export function summaryFromIndexEntry(
	machine: string,
	entry: WorkspaceThreadIndexEntry
): ThreadSummary {
	return {
		id: entry.id,
		machine,
		title: entry.title,
		agent: entry.agent as AgentKind,
		model: '',
		worktree: '',
		branch: '',
		access_mode: 'supervised',
		bucket: entry.settled ? 'settled' : 'ready',
		status: 'idle',
		pinned: entry.pinned,
		settled: entry.settled,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 0,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: entry.updated_at,
		created_at: entry.created_at
	};
}

/**
 * The summaries to keep for a resting machine once an index arrives. The
 * index adds the threads this device lacks and never removes one it holds:
 * the index's save time and this device's clock cannot say which list is the
 * later one, and a thread shown that was since deleted is settled at the
 * wake, while a thread dropped is lost from view. A thread held here keeps
 * its richer copy and takes the index's title, flags and time only when the
 * index row is the later one by the machine's own timestamps.
 */
export function mergeIndexIntoSummaries(
	machine: string,
	local: readonly ThreadSummary[],
	entries: readonly WorkspaceThreadIndexEntry[]
): ThreadSummary[] {
	const entryById = new Map<string, WorkspaceThreadIndexEntry>();
	for (const entry of entries) entryById.set(entry.id, entry);
	const out: ThreadSummary[] = [];
	const held = new Set<string>();
	for (const mine of local) {
		if (mine.machine !== machine || held.has(mine.id)) continue;
		held.add(mine.id);
		const entry = entryById.get(mine.id);
		const mineMs = Date.parse(mine.updated_at) || 0;
		const entryMs = entry ? Date.parse(entry.updated_at) || 0 : 0;
		if (!entry || entryMs <= mineMs) {
			out.push(mine);
			continue;
		}
		out.push({
			...mine,
			title: entry.title || mine.title,
			pinned: entry.pinned,
			settled: entry.settled,
			bucket: entry.settled ? 'settled' : mine.bucket === 'settled' ? 'ready' : mine.bucket,
			updated_at: entry.updated_at
		});
	}
	for (const entry of entries) {
		if (!held.has(entry.id)) out.push(summaryFromIndexEntry(machine, entry));
	}
	return out;
}

type Timer = ReturnType<typeof setTimeout>;

interface PendingPush {
	entries: WorkspaceThreadIndexEntry[];
	timer: Timer;
	dueAt: number;
}

export type ThreadIndexPush = (
	machine: string,
	entries: WorkspaceThreadIndexEntry[],
	opts?: { keepalive?: boolean }
) => Promise<unknown>;

/**
 * Saves each machine's index a little after its live list changes: soon for
 * a change a reader would notice, once a minute for times alone, and never
 * for a list the account already holds. A failed save is dropped, and the
 * machine then waits a minute before the next try, doubling up to half an
 * hour, so an account or an api that refuses the save is not asked again
 * every few seconds.
 */
export class ThreadIndexPusher {
	#push: ThreadIndexPush;
	#pending = new Map<string, PendingPush>();
	#sentShape = new Map<string, string>();
	#sentTime = new Map<string, string>();
	#retryAfter = new Map<string, { at: number; waitMs: number }>();

	constructor(push: ThreadIndexPush) {
		this.#push = push;
	}

	/** Call with a machine's summaries each time they come from the machine itself. */
	note(machine: string, summaries: readonly ThreadSummary[]): void {
		if (!machine) return;
		const entries = toIndexEntries(summaries.filter((t) => t.machine === machine));
		const shapeChanged = indexShapeSignature(entries) !== this.#sentShape.get(machine);
		const timeChanged = indexTimeSignature(entries) !== this.#sentTime.get(machine);
		const pending = this.#pending.get(machine);
		if (!shapeChanged && !timeChanged) {
			if (pending) {
				clearTimeout(pending.timer);
				this.#pending.delete(machine);
			}
			return;
		}
		const wanted = shapeChanged ? INDEX_PUSH_DELAY_MS : INDEX_TIME_PUSH_DELAY_MS;
		const retryIn = (this.#retryAfter.get(machine)?.at ?? 0) - Date.now();
		const delay = Math.max(wanted, retryIn);
		const dueAt = Date.now() + delay;
		if (pending) {
			pending.entries = entries;
			if (pending.dueAt <= dueAt) return;
			clearTimeout(pending.timer);
		}
		const timer = setTimeout(() => void this.#fire(machine), delay);
		this.#pending.set(machine, { entries, timer, dueAt });
	}

	/** Records the index the account already holds, so the same list is not saved again. */
	prime(machine: string, entries: readonly WorkspaceThreadIndexEntry[]): void {
		this.#sentShape.set(machine, indexShapeSignature(entries));
		this.#sentTime.set(machine, indexTimeSignature(entries));
	}

	/** Sends every waiting save now, except to a machine whose last save failed. */
	async flush(opts?: { keepalive?: boolean }): Promise<void> {
		const now = Date.now();
		const due = Array.from(this.#pending.keys()).filter(
			(machine) => (this.#retryAfter.get(machine)?.at ?? 0) <= now
		);
		await Promise.all(due.map((machine) => this.#fire(machine, opts)));
	}

	dispose(): void {
		for (const pending of this.#pending.values()) clearTimeout(pending.timer);
		this.#pending.clear();
	}

	async #fire(machine: string, opts?: { keepalive?: boolean }): Promise<void> {
		const pending = this.#pending.get(machine);
		if (!pending) return;
		clearTimeout(pending.timer);
		this.#pending.delete(machine);
		try {
			await this.#push(machine, pending.entries, opts);
			this.#sentShape.set(machine, indexShapeSignature(pending.entries));
			this.#sentTime.set(machine, indexTimeSignature(pending.entries));
			this.#retryAfter.delete(machine);
		} catch {
			// The next live list notes the machine again, no sooner than the wait.
			const waitMs = Math.min(
				(this.#retryAfter.get(machine)?.waitMs ?? INDEX_RETRY_BASE_MS / 2) * 2,
				INDEX_RETRY_MAX_MS
			);
			this.#retryAfter.set(machine, { at: Date.now() + waitMs, waitMs });
		}
	}
}
