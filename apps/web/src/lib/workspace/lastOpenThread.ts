import type { Machine, ThreadSummary } from './types';

export const LAST_OPEN_THREAD_STORAGE_KEY = 'repose.ws.lastOpenThread.v1';
export const MAX_PERSISTED_LAST_THREAD_MACHINES = 64;

export interface LastOpenThreadRef {
	machine: string;
	threadId: string;
}

export interface PersistedLastOpenThreads {
	last?: LastOpenThreadRef;
	/** Most recently opened threadId per machine slug (LRU order, capped at 64). */
	byMachine: Record<string, string>;
}

export interface ResolveInitialTargetInput {
	requestedMachine?: string;
	requestedThreadId?: string;
	defaultMachine: string;
	machines: readonly Machine[];
	threads: readonly ThreadSummary[];
	reachableSlugs: ReadonlySet<string>;
	saved: PersistedLastOpenThreads;
}

export interface ResolveInitialTargetResult {
	targetMachine: string;
	targetThread?: ThreadSummary;
	/**
	 * True when initialization fell back away from a saved thread whose machine is
	 * currently resting or stopped so we never auto-wake it on a bare `/workspace`
	 * open. Callers avoid clobbering `saved.last` during that automatic fallback.
	 */
	preservedRestingSaved: boolean;
}

function getStorage(storage?: Storage | null): Storage | null {
	if (storage !== undefined) return storage;
	try {
		return typeof window !== 'undefined' && typeof window.localStorage !== 'undefined'
			? window.localStorage
			: null;
	} catch {
		return null;
	}
}

function isValidMachine(value: unknown): value is string {
	return typeof value === 'string' && value.trim().length > 0;
}

function isValidThreadId(value: unknown): value is string {
	return typeof value === 'string' && value.trim().length > 0 && !value.startsWith('opt-thr-');
}

function isSettledThread(thread: ThreadSummary): boolean {
	return Boolean(thread.settled || thread.bucket === 'settled');
}

export function loadLastOpenThreads(storage?: Storage | null): PersistedLastOpenThreads {
	const store = getStorage(storage);
	if (!store) return { byMachine: {} };
	try {
		const raw = store.getItem(LAST_OPEN_THREAD_STORAGE_KEY);
		if (!raw) return { byMachine: {} };
		const parsed = JSON.parse(raw) as unknown;
		if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
			return { byMachine: {} };
		}
		const obj = parsed as Record<string, unknown>;
		const byMachine: Record<string, string> = {};
		if (
			typeof obj.byMachine === 'object' &&
			obj.byMachine !== null &&
			!Array.isArray(obj.byMachine)
		) {
			const entries = Object.entries(obj.byMachine as Record<string, unknown>);
			for (const [slug, id] of entries.slice(-MAX_PERSISTED_LAST_THREAD_MACHINES)) {
				if (isValidMachine(slug) && isValidThreadId(id)) {
					byMachine[slug] = id;
				}
			}
		}
		let last: LastOpenThreadRef | undefined;
		if (typeof obj.last === 'object' && obj.last !== null && !Array.isArray(obj.last)) {
			const ref = obj.last as Record<string, unknown>;
			if (isValidMachine(ref.machine) && isValidThreadId(ref.threadId)) {
				last = { machine: ref.machine, threadId: ref.threadId };
				if (!byMachine[last.machine]) {
					byMachine[last.machine] = last.threadId;
				}
			}
		}
		return last ? { last, byMachine } : { byMachine };
	} catch {
		return { byMachine: {} };
	}
}

function writeLastOpenThreads(
	state: PersistedLastOpenThreads,
	storage?: Storage | null
): void {
	const store = getStorage(storage);
	if (!store) return;
	const entries = Object.entries(state.byMachine).slice(-MAX_PERSISTED_LAST_THREAD_MACHINES);
	const boundedByMachine: Record<string, string> = {};
	for (const [slug, id] of entries) {
		boundedByMachine[slug] = id;
	}
	const payload: PersistedLastOpenThreads = {
		...(state.last ? { last: state.last } : {}),
		byMachine: boundedByMachine
	};
	try {
		if (!payload.last && entries.length === 0) {
			store.removeItem(LAST_OPEN_THREAD_STORAGE_KEY);
		} else {
			store.setItem(LAST_OPEN_THREAD_STORAGE_KEY, JSON.stringify(payload));
		}
	} catch {
		// Ignore quota or privacy-mode storage errors.
	}
}

export function recordLastOpenThread(
	machine: string,
	threadId: string,
	storage?: Storage | null
): void {
	if (!isValidMachine(machine) || !isValidThreadId(threadId)) return;
	const state = loadLastOpenThreads(storage);
	const nextByMachine: Record<string, string> = {};
	for (const [slug, id] of Object.entries(state.byMachine)) {
		if (slug !== machine) nextByMachine[slug] = id;
	}
	nextByMachine[machine] = threadId;
	writeLastOpenThreads(
		{
			last: { machine, threadId },
			byMachine: nextByMachine
		},
		storage
	);
}

export function getLastOpenThreadForMachine(
	machine: string,
	storage?: Storage | null
): string | undefined {
	if (!isValidMachine(machine)) return undefined;
	return loadLastOpenThreads(storage).byMachine[machine];
}

export function pruneLastOpenThread(
	machine: string,
	threadId: string,
	storage?: Storage | null
): void {
	if (!isValidMachine(machine) || !isValidThreadId(threadId)) return;
	const state = loadLastOpenThreads(storage);
	let changed = false;
	if (state.last && state.last.machine === machine && state.last.threadId === threadId) {
		delete state.last;
		changed = true;
	}
	if (state.byMachine[machine] === threadId) {
		delete state.byMachine[machine];
		changed = true;
	}
	if (changed) {
		writeLastOpenThreads(state, storage);
	}
}

export function pruneLastOpenMachines(
	liveSlugs: ReadonlySet<string>,
	storage?: Storage | null
): void {
	if (liveSlugs.size === 0) return;
	const state = loadLastOpenThreads(storage);
	let changed = false;
	if (state.last && !liveSlugs.has(state.last.machine)) {
		delete state.last;
		changed = true;
	}
	for (const slug of Object.keys(state.byMachine)) {
		if (!liveSlugs.has(slug)) {
			delete state.byMachine[slug];
			changed = true;
		}
	}
	if (changed) {
		writeLastOpenThreads(state, storage);
	}
}

/**
 * Picks the initial machine and thread for `WorkspaceStore.init()`.
 *
 * Precedence:
 * 1. Explicit `requestedThreadId` (URL `?thread=`, goal link, notification, deep link).
 * 2. Explicit `requestedMachine` without thread -> last open thread on that machine, else its top open thread.
 * 3. Bare `/workspace` open -> last open thread across reachable machines, without ever waking resting machines.
 */
export function resolveInitialWorkspaceTarget(
	input: ResolveInitialTargetInput
): ResolveInitialTargetResult {
	const {
		requestedMachine,
		requestedThreadId,
		defaultMachine,
		machines,
		threads,
		reachableSlugs,
		saved
	} = input;

	if (requestedThreadId) {
		const targetThread = threads.find(
			(t) =>
				t.id === requestedThreadId &&
				(!requestedMachine || t.machine === requestedMachine)
		);
		return {
			targetMachine: targetThread?.machine ?? defaultMachine,
			targetThread,
			preservedRestingSaved: false
		};
	}

	if (requestedMachine) {
		if (!reachableSlugs.has(defaultMachine)) {
			return {
				targetMachine: defaultMachine,
				targetThread: undefined,
				preservedRestingSaved: false
			};
		}
		const openOnMachine = threads.filter(
			(t) => t.machine === defaultMachine && !isSettledThread(t)
		);
		const savedId = saved.byMachine[defaultMachine];
		const targetThread =
			(savedId ? openOnMachine.find((t) => t.id === savedId) : undefined) ??
			openOnMachine[0];
		return {
			targetMachine: defaultMachine,
			targetThread,
			preservedRestingSaved: false
		};
	}

	// Bare `/workspace` launch: restore the last open thread on a reachable machine.
	const savedLast = saved.last;
	let preservedRestingSaved = false;
	if (savedLast) {
		if (reachableSlugs.has(savedLast.machine)) {
			const openMatch = threads.find(
				(t) =>
					t.machine === savedLast.machine &&
					t.id === savedLast.threadId &&
					!isSettledThread(t)
			);
			if (openMatch) {
				return {
					targetMachine: openMatch.machine,
					targetThread: openMatch,
					preservedRestingSaved: false
				};
			}
			const openOnSavedMachine = threads.filter(
				(t) => t.machine === savedLast.machine && !isSettledThread(t)
			);
			if (openOnSavedMachine.length > 0) {
				return {
					targetMachine: savedLast.machine,
					targetThread: openOnSavedMachine[0],
					preservedRestingSaved: false
				};
			}
		} else if (machines.some((m) => m.slug === savedLast.machine)) {
			// Saved machine still exists in the fleet but is paused/frozen/stopped.
			// Never auto-wake it; keep saved.last intact across the automatic fallback.
			preservedRestingSaved = true;
		}
	}

	const openOnDefault = threads.filter(
		(t) =>
			t.machine === defaultMachine &&
			!isSettledThread(t) &&
			reachableSlugs.has(t.machine)
	);
	const savedForDefault = defaultMachine ? saved.byMachine[defaultMachine] : undefined;
	const settledSavedLast =
		savedLast && reachableSlugs.has(savedLast.machine)
			? threads.find(
					(t) => t.machine === savedLast.machine && t.id === savedLast.threadId
				)
			: undefined;

	const targetThread =
		(savedForDefault ? openOnDefault.find((t) => t.id === savedForDefault) : undefined) ??
		openOnDefault[0] ??
		threads.find((t) => !isSettledThread(t) && reachableSlugs.has(t.machine)) ??
		settledSavedLast ??
		threads.find((t) => reachableSlugs.has(t.machine));

	return {
		targetMachine: targetThread?.machine ?? defaultMachine,
		targetThread,
		preservedRestingSaved
	};
}
