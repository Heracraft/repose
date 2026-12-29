import type { AttachmentRef, ThreadDetail, ToolStep, Turn } from './types';

const DB_NAME = 'repose.ws.threadIndex.v1';
const DB_VERSION = 1;
const STORE_NAME = 'threads';

const MAX_IDB_THREADS = 200;
const MAX_IDB_BYTES = 40 * 1024 * 1024; // 40 MiB soft budget per origin
const IDB_TTL_MS = 30 * 24 * 60 * 60 * 1000; // 30 days
const MAX_STORED_TURNS = 80;
const MAX_STORED_TEXT_CHARS = 32_000;
const MAX_STORED_STEP_OUTPUT_CHARS = 16_000;
const MAX_STORED_STEPS_PER_TURN = 60;
const MAX_STORED_SUMMARIES = 8;
const WRITE_DEBOUNCE_MS = 350;

export interface IndexedThreadRecord {
	key: string;
	machine: string;
	threadId: string;
	updatedAt: number;
	cachedAt: number;
	approxBytes: number;
	detail: ThreadDetail;
}

function makeKey(machine: string, threadId: string): string {
	return `${machine}::${threadId}`;
}

function hasIndexedDB(): boolean {
	return typeof indexedDB !== 'undefined' && indexedDB !== null;
}

function clipText(text: string | undefined, max: number): string {
	if (!text) return '';
	return text.length > max ? `${text.slice(0, max)}…` : text;
}

function compactAttachmentForIdb(att: AttachmentRef): AttachmentRef {
	const safePreview =
		att.preview_url && !att.preview_url.startsWith('data:') && !att.preview_url.startsWith('blob:')
			? att.preview_url
			: undefined;
	const safeUrl =
		att.url && !att.url.startsWith('data:') && !att.url.startsWith('blob:') ? att.url : undefined;
	return {
		id: att.id,
		name: att.name,
		kind: att.kind,
		mime: att.mime,
		size: att.size ?? att.size_bytes,
		size_bytes: att.size_bytes ?? att.size,
		is_image: att.is_image,
		preview_url: safePreview,
		url: safeUrl,
		width: att.width,
		height: att.height
	};
}

function compactStepForIdb(step: ToolStep): ToolStep {
	return {
		...step,
		detail: step.detail ? clipText(step.detail, MAX_STORED_STEP_OUTPUT_CHARS) : undefined,
		output: step.output ? clipText(step.output, MAX_STORED_STEP_OUTPUT_CHARS) : undefined,
		old_string: step.old_string ? clipText(step.old_string, 8_000) : undefined,
		new_string: step.new_string ? clipText(step.new_string, 8_000) : undefined,
		substeps: Array.isArray(step.substeps)
			? step.substeps.slice(0, 20).map(compactStepForIdb)
			: undefined
	};
}

function compactTurnForIdb(turn: Turn): Turn {
	return {
		...turn,
		streaming: false,
		prompt: clipText(turn.prompt, MAX_STORED_TEXT_CHARS),
		assistant_md: clipText(turn.assistant_md, MAX_STORED_TEXT_CHARS),
		steps: Array.isArray(turn.steps)
			? turn.steps.slice(0, MAX_STORED_STEPS_PER_TURN).map(compactStepForIdb)
			: [],
		blocks: Array.isArray(turn.blocks)
			? turn.blocks.slice(0, 80).map((b) =>
					b.kind === 'text' && b.text
						? { ...b, text: clipText(b.text, MAX_STORED_TEXT_CHARS) }
						: b
				)
			: undefined,
		attachments: Array.isArray(turn.attachments)
			? turn.attachments.map(compactAttachmentForIdb)
			: undefined
	};
}

/**
 * A summary may be 64 KiB and a long thread may hold a hundred. The stored
 * copy keeps the newest few whole and drops the rest: a clipped summary would
 * misstate what the agent kept, and the full thread has them all.
 */
function keepNewestSummaries(turns: Turn[]): Turn[] {
	let left = MAX_STORED_SUMMARIES;
	const out = turns.slice();
	for (let i = out.length - 1; i >= 0; i -= 1) {
		const steps = out[i].steps;
		if (!steps.some((s) => s.compaction?.summary)) continue;
		const next = steps.slice();
		for (let j = next.length - 1; j >= 0; j -= 1) {
			const c = next[j].compaction;
			if (!c?.summary) continue;
			if (left > 0) left -= 1;
			else next[j] = { ...next[j], compaction: { ...c, summary: undefined } };
		}
		out[i] = { ...out[i], steps: next };
	}
	return out;
}

function compactDetailForIdb(detail: ThreadDetail): ThreadDetail {
	const turns = Array.isArray(detail.turns) ? detail.turns : [];
	const sliced = turns.length > MAX_STORED_TURNS ? turns.slice(turns.length - MAX_STORED_TURNS) : turns;
	return {
		...detail,
		status: detail.status === 'working' ? 'idle' : detail.status,
		bucket: detail.bucket === 'active' ? 'ready' : detail.bucket,
		waiting_background: false,
		turns: keepNewestSummaries(sliced.map(compactTurnForIdb)),
		queue: [],
		pending_approvals: []
	};
}

function estimateBytes(detail: ThreadDetail): number {
	let bytes = 512 + (detail.title?.length ?? 0) * 2;
	for (const t of detail.turns ?? []) {
		bytes += 256 + (t.prompt?.length ?? 0) * 2 + (t.assistant_md?.length ?? 0) * 2;
		for (const s of t.steps ?? []) {
			bytes +=
				128 +
				(s.command?.length ?? 0) * 2 +
				(s.output?.length ?? 0) * 2 +
				(s.compaction?.summary?.length ?? 0) * 2 +
				(s.detail?.length ?? 0) * 2 +
				(s.old_string?.length ?? 0) * 2 +
				(s.new_string?.length ?? 0) * 2;
		}
	}
	return bytes;
}

function reqToPromise<T>(req: IDBRequest<T>): Promise<T> {
	return new Promise((resolve, reject) => {
		req.onsuccess = () => resolve(req.result);
		req.onerror = () => reject(req.error ?? new Error('IndexedDB request failed'));
	});
}

function txComplete(tx: IDBTransaction): Promise<void> {
	return new Promise((resolve, reject) => {
		tx.oncomplete = () => resolve();
		tx.onerror = () => reject(tx.error ?? new Error('IndexedDB transaction failed'));
		tx.onabort = () => reject(tx.error ?? new Error('IndexedDB transaction aborted'));
	});
}

/**
 * Bounded browser-local IndexedDB cache of full ThreadDetails.
 * Keeps up to 200 recently viewed threads (~40 MiB LRU, 30-day TTL) searchable
 * on this device even after their machines pause, freeze, or stop — without
 * waking resting VMs or sending tenant text to the control plane.
 */
export class WorkspaceThreadIndexDb {
	#dbPromise: Promise<IDBDatabase | null> | null = null;
	#pendingWrites = new Map<string, ThreadDetail>();
	#writeTimer: ReturnType<typeof setTimeout> | null = null;
	#writesSincePrune = 0;

	async #open(): Promise<IDBDatabase | null> {
		if (!hasIndexedDB()) return null;
		if (this.#dbPromise) return this.#dbPromise;
		this.#dbPromise = new Promise<IDBDatabase | null>((resolve) => {
			try {
				const req = indexedDB.open(DB_NAME, DB_VERSION);
				req.onupgradeneeded = () => {
					const db = req.result;
					if (!db.objectStoreNames.contains(STORE_NAME)) {
						const store = db.createObjectStore(STORE_NAME, { keyPath: 'key' });
						store.createIndex('machine', 'machine', { unique: false });
						store.createIndex('cachedAt', 'cachedAt', { unique: false });
					}
				};
				req.onsuccess = () => {
					const db = req.result;
					db.onversionchange = () => {
						db.close();
						this.#dbPromise = null;
					};
					resolve(db);
				};
				req.onerror = () => {
					this.#dbPromise = null;
					resolve(null);
				};
				req.onblocked = () => {
					resolve(null);
				};
			} catch {
				this.#dbPromise = null;
				resolve(null);
			}
		});
		return this.#dbPromise;
	}

	/** Coalesced write for thread updates so rapid refreshes don't churn IDB. */
	schedulePut(detail: ThreadDetail): void {
		if (!hasIndexedDB() || !detail.machine || !detail.id) return;
		this.#pendingWrites.set(makeKey(detail.machine, detail.id), detail);
		if (this.#writeTimer !== null) return;
		this.#writeTimer = setTimeout(() => {
			this.#writeTimer = null;
			void this.flushPending();
		}, WRITE_DEBOUNCE_MS);
	}

	async flushPending(): Promise<void> {
		if (this.#writeTimer !== null) {
			clearTimeout(this.#writeTimer);
			this.#writeTimer = null;
		}
		if (this.#pendingWrites.size === 0) return;
		const batch = Array.from(this.#pendingWrites.values());
		this.#pendingWrites.clear();
		const db = await this.#open();
		if (!db) return;
		const now = Date.now();
		try {
			const tx = db.transaction(STORE_NAME, 'readwrite');
			const store = tx.objectStore(STORE_NAME);
			for (const raw of batch) {
				const compact = compactDetailForIdb(raw);
				const updatedMs = Date.parse(compact.updated_at);
				const rec: IndexedThreadRecord = {
					key: makeKey(compact.machine, compact.id),
					machine: compact.machine,
					threadId: compact.id,
					updatedAt: Number.isFinite(updatedMs) ? updatedMs : now,
					cachedAt: now,
					approxBytes: estimateBytes(compact),
					detail: compact
				};
				store.put(rec);
			}
			await txComplete(tx);
			this.#writesSincePrune += batch.length;
			if (this.#writesSincePrune >= 8) {
				this.#writesSincePrune = 0;
				await this.#enforceBudget(db, now);
			}
		} catch {
			// Ignore quota or private-mode errors; localStorage fallback stays intact.
		}
	}

	async getThread(machine: string, threadId: string): Promise<ThreadDetail | undefined> {
		if (!machine || !threadId) return undefined;
		const key = makeKey(machine, threadId);
		const pending = this.#pendingWrites.get(key);
		if (pending) return pending;
		const db = await this.#open();
		if (!db) return undefined;
		try {
			const tx = db.transaction(STORE_NAME, 'readonly');
			const rec = (await reqToPromise(tx.objectStore(STORE_NAME).get(key))) as
				| IndexedThreadRecord
				| undefined;
			if (!rec || !rec.detail) return undefined;
			if (Date.now() - rec.cachedAt > IDB_TTL_MS) return undefined;
			return rec.detail;
		} catch {
			return undefined;
		}
	}

	async getThreadsForMachines(machines: readonly string[]): Promise<ThreadDetail[]> {
		if (machines.length === 0) return [];
		const wanted = new Set(machines);
		const byKey = new Map<string, ThreadDetail>();
		const now = Date.now();

		const db = await this.#open();
		if (db) {
			try {
				const tx = db.transaction(STORE_NAME, 'readonly');
				const idx = tx.objectStore(STORE_NAME).index('machine');
				for (const slug of wanted) {
					const recs = (await reqToPromise(idx.getAll(slug))) as IndexedThreadRecord[] | undefined;
					if (!Array.isArray(recs)) continue;
					for (const rec of recs) {
						if (!rec?.detail || now - rec.cachedAt > IDB_TTL_MS) continue;
						byKey.set(rec.key, rec.detail);
					}
				}
			} catch {
				// Return any pending in-memory writes cleanly on IDB error.
			}
		}

		for (const [key, detail] of this.#pendingWrites.entries()) {
			if (wanted.has(detail.machine)) {
				byKey.set(key, detail);
			}
		}
		return Array.from(byKey.values());
	}

	/** Returns threadId -> updatedAtMs for non-expired entries cached for one machine. */
	async getUpdatedAtByMachine(machine: string): Promise<Map<string, number>> {
		const out = new Map<string, number>();
		if (!machine) return out;
		const now = Date.now();
		const db = await this.#open();
		if (db) {
			try {
				const tx = db.transaction(STORE_NAME, 'readonly');
				const recs = (await reqToPromise(
					tx.objectStore(STORE_NAME).index('machine').getAll(machine)
				)) as IndexedThreadRecord[] | undefined;
				if (Array.isArray(recs)) {
					for (const rec of recs) {
						if (!rec?.threadId || now - rec.cachedAt > IDB_TTL_MS) continue;
						out.set(rec.threadId, rec.updatedAt);
					}
				}
			} catch {
				// Return pending writes even when IndexedDB is unavailable.
			}
		}
		for (const detail of this.#pendingWrites.values()) {
			if (detail.machine !== machine) continue;
			const ms = Date.parse(detail.updated_at);
			out.set(detail.id, Number.isFinite(ms) ? ms : now);
		}
		return out;
	}

	async deleteThread(machine: string, threadId: string): Promise<void> {
		const key = makeKey(machine, threadId);
		this.#pendingWrites.delete(key);
		const db = await this.#open();
		if (!db) return;
		try {
			const tx = db.transaction(STORE_NAME, 'readwrite');
			tx.objectStore(STORE_NAME).delete(key);
			await txComplete(tx);
		} catch {
			// Ignore storage errors.
		}
	}

	async reconcileMachine(machine: string, liveIds: ReadonlySet<string>): Promise<void> {
		if (!machine) return;
		for (const [key, detail] of Array.from(this.#pendingWrites.entries())) {
			if (detail.machine === machine && !liveIds.has(detail.id)) {
				this.#pendingWrites.delete(key);
			}
		}
		const db = await this.#open();
		if (!db) return;
		try {
			const tx = db.transaction(STORE_NAME, 'readwrite');
			const store = tx.objectStore(STORE_NAME);
			const recs = (await reqToPromise(store.index('machine').getAll(machine))) as
				| IndexedThreadRecord[]
				| undefined;
			if (Array.isArray(recs)) {
				for (const rec of recs) {
					if (!liveIds.has(rec.threadId)) {
						store.delete(rec.key);
					}
				}
			}
			await txComplete(tx);
		} catch {
			// Ignore storage errors.
		}
	}

	async pruneMachines(validSlugs: ReadonlySet<string>): Promise<void> {
		for (const [key, detail] of Array.from(this.#pendingWrites.entries())) {
			if (!validSlugs.has(detail.machine)) {
				this.#pendingWrites.delete(key);
			}
		}
		const db = await this.#open();
		if (!db) return;
		try {
			const tx = db.transaction(STORE_NAME, 'readwrite');
			const store = tx.objectStore(STORE_NAME);
			const recs = (await reqToPromise(store.getAll())) as IndexedThreadRecord[] | undefined;
			if (Array.isArray(recs)) {
				for (const rec of recs) {
					if (!validSlugs.has(rec.machine)) {
						store.delete(rec.key);
					}
				}
			}
			await txComplete(tx);
		} catch {
			// Ignore storage errors.
		}
	}

	async clear(): Promise<void> {
		if (this.#writeTimer !== null) {
			clearTimeout(this.#writeTimer);
			this.#writeTimer = null;
		}
		this.#pendingWrites.clear();
		const db = await this.#open();
		if (!db) return;
		try {
			const tx = db.transaction(STORE_NAME, 'readwrite');
			tx.objectStore(STORE_NAME).clear();
			await txComplete(tx);
		} catch {
			// Ignore storage errors.
		}
	}

	async #enforceBudget(db: IDBDatabase, now: number): Promise<void> {
		const tx = db.transaction(STORE_NAME, 'readwrite');
		const store = tx.objectStore(STORE_NAME);
		const recs = (await reqToPromise(store.getAll())) as IndexedThreadRecord[] | undefined;
		if (!Array.isArray(recs) || recs.length === 0) return;

		const live: IndexedThreadRecord[] = [];
		for (const rec of recs) {
			if (now - rec.cachedAt > IDB_TTL_MS) {
				store.delete(rec.key);
			} else {
				live.push(rec);
			}
		}

		// Keep newest-cached threads first; evict oldest when over count or byte cap.
		live.sort((a, b) => b.cachedAt - a.cachedAt);
		let totalBytes = 0;
		for (let i = 0; i < live.length; i += 1) {
			const rec = live[i];
			const bytes = rec.approxBytes || 1024;
			if (i >= MAX_IDB_THREADS || totalBytes + bytes > MAX_IDB_BYTES) {
				store.delete(rec.key);
			} else {
				totalBytes += bytes;
			}
		}
		await txComplete(tx);
	}
}

export const workspaceThreadIndexDb = new WorkspaceThreadIndexDb();
