import { workspaceThreadIndexDb, workspaceThreadOpenDb } from './threadIndexDb';
import { isWhole, withTurnText } from './threadOpen';
import type {
	AttachmentRef,
	ThreadDetail,
	ThreadDigest,
	ThreadSummary,
	ToolStep,
	Turn
} from './types';

const STORAGE_KEY = 'repose.ws.threadCache.v1';
const DIGESTS_STORAGE_KEY = 'repose.ws.threadDigests.v1';
const FINDER_EXCLUDED_STORAGE_KEY = 'repose.ws.finderExcludedMachines.v1';
const CACHE_VERSION = 1;
const MAX_MEMORY_THREADS = 64;
const MAX_MEMORY_BYTES = 32 * 1024 * 1024; // 32 MiB soft budget
const MAX_CACHED_MACHINES = 32;
const MAX_SUMMARIES_PER_MACHINE = 200;
/** What each machine keeps when the browser's storage is full. */
const MAX_SUMMARIES_PER_MACHINE_LOW_STORAGE = 50;
const MAX_DIGESTS = 1000;
const MAX_DIGEST_OPENING_CHARS = 280;
const MAX_DIGEST_LAST_CHARS = 160;
const MAX_DIGEST_FILES = 12;
const MAX_PERSISTED_PREVIEWS = 12;
const SUMMARY_TTL_MS = 14 * 24 * 60 * 60 * 1000; // 14 days
const PREVIEW_TTL_MS = 7 * 24 * 60 * 60 * 1000; // 7 days
const MAX_PREVIEW_TURNS = 16;
const MAX_PREVIEW_TEXT_CHARS = 8000;
const MAX_PREVIEW_STEP_OUTPUT_CHARS = 500;

interface MemoryEntry {
	detail: ThreadDetail;
	cachedAt: number;
	approxBytes: number;
}

interface PersistedMachineBucket {
	updatedAt: number;
	threads: ThreadSummary[];
}

interface PersistedPreviewEntry {
	cachedAt: number;
	detail: ThreadDetail;
}

interface PersistedCacheEnvelope {
	version: number;
	summariesByMachine: Record<string, PersistedMachineBucket>;
	previews: Record<string, PersistedPreviewEntry>;
}

export interface CachedThreadLookup {
	detail: ThreadDetail;
	cachedAt: number;
	source: 'memory' | 'storage';
}

function hasStorage(): boolean {
	return typeof window !== 'undefined' && typeof localStorage !== 'undefined';
}

function cacheKey(machine: string, threadId: string): string {
	return `${machine}::${threadId}`;
}

function approxDetailBytes(detail: ThreadDetail): number {
	let bytes = 512 + (detail.title?.length ?? 0) * 2;
	for (const t of detail.turns ?? []) {
		bytes += 256 + (t.prompt?.length ?? 0) * 2 + (t.assistant_md?.length ?? 0) * 2;
		for (const s of t.steps ?? []) {
			bytes +=
				128 +
				(s.output?.length ?? 0) * 2 +
				(s.compaction?.summary?.length ?? 0) * 2 +
				(s.detail?.length ?? 0) * 2 +
				(s.old_string?.length ?? 0) * 2 +
				(s.new_string?.length ?? 0) * 2;
		}
	}
	return bytes;
}

function clipText(text: string | undefined, max: number): string {
	if (!text) return '';
	return text.length > max ? `${text.slice(0, max)}…` : text;
}

function compactAttachment(att: AttachmentRef): AttachmentRef {
	const safePreview =
		att.preview_url && !att.preview_url.startsWith('data:') && !att.preview_url.startsWith('blob:')
			? att.preview_url
			: undefined;
	const safeUrl =
		att.url && !att.url.startsWith('data:') && !att.url.startsWith('blob:')
			? att.url
			: undefined;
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

function compactStep(step: ToolStep): ToolStep {
	return {
		...step,
		detail: step.detail ? clipText(step.detail, MAX_PREVIEW_STEP_OUTPUT_CHARS) : undefined,
		output: step.output ? clipText(step.output, MAX_PREVIEW_STEP_OUTPUT_CHARS) : undefined,
		old_string: step.old_string ? clipText(step.old_string, 400) : undefined,
		new_string: step.new_string ? clipText(step.new_string, 400) : undefined,
		// localStorage is small and a summary may be 64 KiB. A clipped one would
		// misstate what the agent kept, so the preview holds none.
		compaction: step.compaction ? { ...step.compaction, summary: undefined } : undefined,
		substeps: Array.isArray(step.substeps) ? step.substeps.slice(0, 8).map(compactStep) : undefined
	};
}

function compactTurn(turn: Turn): Turn {
	return {
		...turn,
		streaming: false,
		prompt: clipText(turn.prompt, MAX_PREVIEW_TEXT_CHARS),
		assistant_md: clipText(turn.assistant_md, MAX_PREVIEW_TEXT_CHARS),
		steps: Array.isArray(turn.steps) ? turn.steps.slice(0, 20).map(compactStep) : [],
		blocks: Array.isArray(turn.blocks)
			? turn.blocks.slice(0, 30).map((b) =>
					b.kind === 'text' && b.text ? { ...b, text: clipText(b.text, MAX_PREVIEW_TEXT_CHARS) } : b
				)
			: undefined,
		attachments: Array.isArray(turn.attachments)
			? turn.attachments.map(compactAttachment)
			: undefined
	};
}

function compactDetailForStorage(detail: ThreadDetail): ThreadDetail {
	const turns = Array.isArray(detail.turns) ? detail.turns : [];
	const slicedTurns =
		turns.length > MAX_PREVIEW_TURNS ? turns.slice(turns.length - MAX_PREVIEW_TURNS) : turns;
	return {
		...detail,
		status: detail.status === 'working' ? 'idle' : detail.status,
		bucket: detail.bucket === 'active' ? 'ready' : detail.bucket,
		waiting_background: false,
		turns: slicedTurns.map(compactTurn),
		// What waits behind a usage limit is the person's work: a resting
		// machine's cached thread still shows it.
		queue: Array.isArray(detail.queue)
			? detail.queue.map((q) => ({
					...q,
					attachments: Array.isArray(q.attachments) ? q.attachments.map(compactAttachment) : undefined
				}))
			: [],
		pending_approvals: [],
		// A clipped copy is not the turns that a mark names.
		light: undefined
	};
}

function capSummaries(
	threads: readonly ThreadSummary[],
	max = MAX_SUMMARIES_PER_MACHINE
): ThreadSummary[] {
	if (threads.length <= max) {
		return [...threads];
	}
	const sorted = [...threads].sort((a, b) => {
		if (Boolean(a.pinned) !== Boolean(b.pinned)) return a.pinned ? -1 : 1;
		return (Date.parse(b.updated_at) || 0) - (Date.parse(a.updated_at) || 0);
	});
	return sorted.slice(0, max);
}

function digestLine(text: string | undefined, max: number): string {
	return clipText((text ?? '').slice(0, max * 4).replace(/\s+/g, ' ').trim(), max);
}

function compactDigest(digest: ThreadDigest): ThreadDigest {
	return {
		machine: digest.machine,
		id: digest.id,
		title: digest.title ?? '',
		settled: Boolean(digest.settled),
		updated_at: digest.updated_at ?? '',
		opening_prompt: digestLine(digest.opening_prompt, MAX_DIGEST_OPENING_CHARS),
		last_prompt: digestLine(digest.last_prompt, MAX_DIGEST_LAST_CHARS),
		edited_files: Array.isArray(digest.edited_files)
			? digest.edited_files.filter((f) => typeof f === 'string').slice(0, MAX_DIGEST_FILES)
			: []
	};
}

/** The digest of a thread this browser holds in full; the files it edited last come first. */
export function digestFromDetail(detail: ThreadDetail): ThreadDigest {
	const turns = Array.isArray(detail.turns) ? detail.turns : [];
	const prompts = turns.filter((t) => t.prompt?.trim());
	const files = new Set<string>();
	for (let i = turns.length - 1; i >= 0 && files.size < MAX_DIGEST_FILES; i -= 1) {
		for (const file of turns[i].edited_files ?? []) files.add(file);
	}
	return compactDigest({
		machine: detail.machine,
		id: detail.id,
		title: detail.title,
		settled: Boolean(detail.settled),
		updated_at: detail.updated_at,
		// A clipped copy starts at a later turn and does not know how the thread opened.
		opening_prompt: (turns[0]?.index ?? 0) > 0 ? '' : (prompts[0]?.prompt ?? ''),
		last_prompt: prompts[prompts.length - 1]?.prompt ?? '',
		edited_files: Array.from(files)
	});
}

/**
 * Normalizes cached summaries for a resting (paused/frozen) machine so stale
 * in-flight `working` spinners never spin indefinitely while the VM is asleep.
 */
export function normalizeRestingSummary(summary: ThreadSummary): ThreadSummary {
	if (summary.status !== 'working' && summary.bucket !== 'active') {
		return summary;
	}
	return {
		...summary,
		status: 'idle',
		bucket: summary.settled ? 'settled' : 'ready',
		status_line: undefined,
		waiting_background: false
	};
}

/** Every compaction in the two lists says the same: a cached copy with no summary is not the thread. */
function sameCompactions(a: readonly Turn[], b: readonly Turn[]): boolean {
	for (let i = 0; i < a.length; i += 1) {
		const stepsA = a[i].steps ?? [];
		const stepsB = b[i]?.steps ?? [];
		for (let j = 0; j < stepsA.length; j += 1) {
			const ca = stepsA[j].compaction;
			const cb = stepsB[j]?.compaction;
			if (!ca && !cb) continue;
			if (
				ca?.state !== cb?.state ||
				ca?.before_tokens !== cb?.before_tokens ||
				ca?.after_tokens !== cb?.after_tokens ||
				(ca?.summary?.length ?? 0) !== (cb?.summary?.length ?? 0) ||
				(ca?.error ?? '') !== (cb?.error ?? '')
			) {
				return false;
			}
		}
	}
	return true;
}

/**
 * Fast equality check used after silent background revalidation so unchanged
 * threads do not trigger redundant reactive DOM updates.
 */
export function isThreadDetailEquivalent(
	a: ThreadDetail | undefined,
	b: ThreadDetail | undefined
): boolean {
	if (a === b) return true;
	if (!a || !b) return false;
	if (
		a.id !== b.id ||
		a.machine !== b.machine ||
		a.title !== b.title ||
		a.status !== b.status ||
		a.bucket !== b.bucket ||
		a.status_line !== b.status_line ||
		Boolean(a.waiting_background) !== Boolean(b.waiting_background) ||
		a.updated_at !== b.updated_at ||
		a.pinned !== b.pinned ||
		Boolean(a.subscribed) !== Boolean(b.subscribed) ||
		a.settled !== b.settled ||
		a.unsettled_at !== b.unsettled_at ||
		(a.rail_position ?? 0) !== (b.rail_position ?? 0) ||
		a.agent !== b.agent ||
		a.model !== b.model ||
		a.effort !== b.effort ||
		a.access_mode !== b.access_mode ||
		a.worktree !== b.worktree ||
		a.branch !== b.branch ||
		a.turn_count !== b.turn_count ||
		a.context_tokens !== b.context_tokens ||
		a.context_window !== b.context_window ||
		a.auto_compact_at !== b.auto_compact_at ||
		(a.usage?.length ?? 0) !== (b.usage?.length ?? 0) ||
		a.usage?.[0]?.used_percent !== b.usage?.[0]?.used_percent ||
		a.usage?.[0]?.resets_at !== b.usage?.[0]?.resets_at ||
		a.hold?.continues_at !== b.hold?.continues_at ||
		a.hold?.resets_at !== b.hold?.resets_at ||
		Boolean(a.hold?.lifted) !== Boolean(b.hold?.lifted) ||
		Boolean(a.hold) !== Boolean(b.hold) ||
		a.can_compact !== b.can_compact ||
		a.compact_focus !== b.compact_focus ||
		a.turns.length !== b.turns.length ||
		// The mark names every settled turn by its content.
		a.light?.mark.h !== b.light?.mark.h ||
		a.turns.filter((t) => t.stub).length !== b.turns.filter((t) => t.stub).length ||
		a.queue.length !== b.queue.length ||
		a.pending_approvals.length !== b.pending_approvals.length
	) {
		return false;
	}
	for (let i = 0; i < a.pending_approvals.length; i += 1) {
		const pa = a.pending_approvals[i];
		const pb = b.pending_approvals[i];
		if (pa.id !== pb.id || pa.status !== pb.status) {
			return false;
		}
	}
	const lastA = a.turns[a.turns.length - 1];
	const lastB = b.turns[b.turns.length - 1];
	if (lastA && lastB) {
		if (
			lastA.id !== lastB.id ||
			Boolean(lastA.streaming) !== Boolean(lastB.streaming) ||
			(lastA.error_code ?? '') !== (lastB.error_code ?? '') ||
			lastA.limit?.resets_at !== lastB.limit?.resets_at ||
			Boolean(lastA.plan_ready) !== Boolean(lastB.plan_ready) ||
			Boolean(lastA.plan_approved) !== Boolean(lastB.plan_approved) ||
			(lastA.approval?.id ?? '') !== (lastB.approval?.id ?? '') ||
			(lastA.approval?.status ?? '') !== (lastB.approval?.status ?? '') ||
			(lastA.approvals?.length ?? 0) !== (lastB.approvals?.length ?? 0) ||
			(lastA.blocks?.length ?? 0) !== (lastB.blocks?.length ?? 0) ||
			(lastA.assistant_md?.length ?? 0) !== (lastB.assistant_md?.length ?? 0) ||
			(lastA.steps?.length ?? 0) !== (lastB.steps?.length ?? 0) ||
			(lastA.system_note ?? '') !== (lastB.system_note ?? '') ||
			lastA.duration_ms !== lastB.duration_ms
		) {
			return false;
		}
		const stepsA = lastA.steps ?? [];
		const stepsB = lastB.steps ?? [];
		for (let i = 0; i < stepsA.length; i += 1) {
			if (
				stepsA[i].id !== stepsB[i].id ||
				stepsA[i].status !== stepsB[i].status ||
				stepsA[i].compaction?.state !== stepsB[i].compaction?.state ||
				(stepsA[i].output?.length ?? 0) !== (stepsB[i].output?.length ?? 0)
			) {
				return false;
			}
		}
	}
	if (!sameCompactions(a.turns, b.turns)) return false;
	for (let i = 0; i < a.turns.length; i++) {
		const attsA = a.turns[i].attachments;
		const attsB = b.turns[i].attachments;
		const lenA = attsA?.length ?? 0;
		const lenB = attsB?.length ?? 0;
		if (lenA !== lenB) return false;
		for (let j = 0; j < lenA; j++) {
			if (
				attsA![j].id !== attsB![j].id ||
				(attsA![j].preview_url ?? '') !== (attsB![j].preview_url ?? '')
			) {
				return false;
			}
		}
	}
	for (let i = 0; i < a.queue.length; i++) {
		const attsA = a.queue[i].attachments;
		const attsB = b.queue[i].attachments;
		const lenA = attsA?.length ?? 0;
		const lenB = attsB?.length ?? 0;
		if (lenA !== lenB) return false;
		for (let j = 0; j < lenA; j++) {
			if (
				attsA![j].id !== attsB![j].id ||
				(attsA![j].preview_url ?? '') !== (attsB![j].preview_url ?? '')
			) {
				return false;
			}
		}
	}
	return true;
}

export class WorkspaceThreadCache {
	#memory = new Map<string, MemoryEntry>();
	#memoryBytes = 0;
	#summariesByMachine = new Map<string, PersistedMachineBucket>();
	#previews = new Map<string, PersistedPreviewEntry>();
	/** Least recently updated first. */
	#digests = new Map<string, ThreadDigest>();
	#digestsDirty = false;
	#hydrated = false;
	#persistTimer: ReturnType<typeof setTimeout> | null = null;

	hydrate(): void {
		if (this.#hydrated) return;
		this.#hydrated = true;
		if (!hasStorage()) return;
		this.#hydrateDigests();
		try {
			const raw = localStorage.getItem(STORAGE_KEY);
			if (!raw) return;
			const parsed = JSON.parse(raw) as Partial<PersistedCacheEnvelope> | null;
			if (!parsed || parsed.version !== CACHE_VERSION) return;
			const now = Date.now();
			if (parsed.summariesByMachine && typeof parsed.summariesByMachine === 'object') {
				for (const [slug, bucket] of Object.entries(parsed.summariesByMachine)) {
					if (!slug || !bucket || !Array.isArray(bucket.threads)) continue;
					const updatedAt = typeof bucket.updatedAt === 'number' ? bucket.updatedAt : now;
					if (now - updatedAt > SUMMARY_TTL_MS) continue;
					this.#summariesByMachine.set(slug, {
						updatedAt,
						threads: capSummaries(bucket.threads)
					});
				}
			}
			if (parsed.previews && typeof parsed.previews === 'object') {
				for (const [key, entry] of Object.entries(parsed.previews)) {
					if (!key || !entry || !entry.detail || typeof entry.detail.id !== 'string') continue;
					const cachedAt = typeof entry.cachedAt === 'number' ? entry.cachedAt : now;
					if (now - cachedAt > PREVIEW_TTL_MS) continue;
					this.#previews.set(key, { cachedAt, detail: entry.detail });
				}
			}
		} catch {
			// Ignore corrupt storage or privacy mode errors.
		}
	}

	#hydrateDigests(): void {
		try {
			const raw = localStorage.getItem(DIGESTS_STORAGE_KEY);
			const parsed = raw ? (JSON.parse(raw) as unknown) : null;
			if (!Array.isArray(parsed)) return;
			for (const item of parsed as Partial<ThreadDigest>[]) {
				if (!item || typeof item.machine !== 'string' || typeof item.id !== 'string') continue;
				this.#digests.set(cacheKey(item.machine, item.id), compactDigest(item as ThreadDigest));
			}
		} catch {
			// Ignore corrupt storage or privacy mode errors.
		}
	}

	getDigest(machine: string, threadId: string): ThreadDigest | undefined {
		this.hydrate();
		return this.#digests.get(cacheKey(machine, threadId));
	}

	/** Stores digests a machine sent, or one derived from a thread this browser opened. */
	saveDigests(digests: readonly ThreadDigest[]): void {
		this.hydrate();
		let changed = false;
		for (const digest of digests) {
			if (!digest?.machine || !digest.id) continue;
			const key = cacheKey(digest.machine, digest.id);
			const prev = this.#digests.get(key);
			const next = compactDigest(digest);
			if (prev) {
				next.opening_prompt ||= prev.opening_prompt;
				if ((Date.parse(next.updated_at) || 0) < (Date.parse(prev.updated_at) || 0)) continue;
				if (JSON.stringify(prev) === JSON.stringify(next)) continue;
				this.#digests.delete(key);
			}
			this.#digests.set(key, next);
			changed = true;
		}
		if (!changed) return;
		if (this.#digests.size > MAX_DIGESTS) {
			const oldest = Array.from(this.#digests.entries()).sort(
				(a, b) => (Date.parse(a[1].updated_at) || 0) - (Date.parse(b[1].updated_at) || 0)
			);
			for (const [key] of oldest.slice(0, this.#digests.size - MAX_DIGESTS)) {
				this.#digests.delete(key);
			}
		}
		this.#digestsDirty = true;
		this.#schedulePersist();
	}

	#dropDigests(gone: (digest: ThreadDigest) => boolean): boolean {
		let dropped = false;
		for (const [key, digest] of Array.from(this.#digests.entries())) {
			if (!gone(digest)) continue;
			this.#digests.delete(key);
			dropped = true;
		}
		if (dropped) this.#digestsDirty = true;
		return dropped;
	}

	getMachineSummaries(machine: string, opts?: { resting?: boolean }): ThreadSummary[] {
		this.hydrate();
		const bucket = this.#summariesByMachine.get(machine);
		if (!bucket) return [];
		return opts?.resting ? bucket.threads.map(normalizeRestingSummary) : [...bucket.threads];
	}

	getAllCachedSummaries(restingSlugs?: ReadonlySet<string>): ThreadSummary[] {
		this.hydrate();
		const out: ThreadSummary[] = [];
		for (const [slug, bucket] of this.#summariesByMachine.entries()) {
			const isResting = Boolean(restingSlugs?.has(slug));
			for (const t of bucket.threads) {
				out.push(isResting ? normalizeRestingSummary(t) : t);
			}
		}
		return out;
	}

	/** When this device last stored a machine's summaries, in epoch ms. */
	getMachineUpdatedAt(machine: string): number | undefined {
		this.hydrate();
		return this.#summariesByMachine.get(machine)?.updatedAt;
	}

	/**
	 * Stores summaries that came from the account's thread index (DECISIONS
	 * I-2609) rather than from the machine. The bucket carries the index's own
	 * time, so a later index is still newer and this device's next live list
	 * wins over it. Cached previews stay: the index says nothing about them.
	 */
	seedMachineSummaries(
		machine: string,
		threads: readonly ThreadSummary[],
		updatedAtMs: number
	): void {
		if (!machine) return;
		this.hydrate();
		const mine = capSummaries(threads.filter((t) => t.machine === machine));
		if (mine.length === 0) {
			this.#summariesByMachine.delete(machine);
		} else {
			this.#summariesByMachine.set(machine, { updatedAt: updatedAtMs, threads: mine });
		}
		this.#enforceMachineCap();
		this.#schedulePersist();
	}

	replaceMachineSummaries(machine: string, threads: readonly ThreadSummary[]): void {
		if (!machine) return;
		this.hydrate();
		const mine = capSummaries(threads.filter((t) => t.machine === machine));
		if (mine.length === 0) {
			this.#summariesByMachine.delete(machine);
		} else {
			this.#summariesByMachine.set(machine, {
				updatedAt: Date.now(),
				threads: mine
			});
		}
		// Reconcile cached details/previews for threads removed on the guest.
		const liveIds = new Set(mine.map((t) => t.id));
		const prefix = `${machine}::`;
		for (const key of Array.from(this.#memory.keys())) {
			if (key.startsWith(prefix) && !liveIds.has(key.slice(prefix.length))) {
				this.#deleteMemoryKey(key);
			}
		}
		for (const key of Array.from(this.#previews.keys())) {
			if (key.startsWith(prefix) && !liveIds.has(key.slice(prefix.length))) {
				this.#previews.delete(key);
			}
		}
		const listedIds = new Set(threads.filter((t) => t.machine === machine).map((t) => t.id));
		this.#dropDigests((d) => d.machine === machine && !listedIds.has(d.id));
		void workspaceThreadIndexDb.reconcileMachine(machine, liveIds);
		void workspaceThreadOpenDb.reconcileMachine(machine, liveIds);
		this.#enforceMachineCap();
		this.#schedulePersist();
	}

	upsertSummary(summary: ThreadSummary): void {
		if (!summary.machine || !summary.id) return;
		this.hydrate();
		const existing = this.#summariesByMachine.get(summary.machine)?.threads ?? [];
		const next = existing.filter((t) => t.id !== summary.id);
		next.unshift(summary);
		this.#summariesByMachine.set(summary.machine, {
			updatedAt: Date.now(),
			threads: capSummaries(next)
		});
		this.#enforceMachineCap();
		this.#schedulePersist();
	}

	removeThread(machine: string, threadId: string): void {
		if (!machine || !threadId) return;
		this.hydrate();
		const key = cacheKey(machine, threadId);
		this.#deleteMemoryKey(key);
		this.#previews.delete(key);
		this.#dropDigests((d) => d.machine === machine && d.id === threadId);
		void workspaceThreadIndexDb.deleteThread(machine, threadId);
		void workspaceThreadOpenDb.deleteThread(machine, threadId);
		const bucket = this.#summariesByMachine.get(machine);
		if (bucket) {
			const next = bucket.threads.filter((t) => t.id !== threadId);
			if (next.length === 0) {
				this.#summariesByMachine.delete(machine);
			} else {
				this.#summariesByMachine.set(machine, { updatedAt: Date.now(), threads: next });
			}
		}
		this.#schedulePersist();
	}

	pruneMachines(validSlugs: ReadonlySet<string>): void {
		this.hydrate();
		let changed = false;
		for (const slug of Array.from(this.#summariesByMachine.keys())) {
			if (!validSlugs.has(slug)) {
				this.#summariesByMachine.delete(slug);
				changed = true;
			}
		}
		for (const key of Array.from(this.#memory.keys())) {
			const slug = key.split('::')[0];
			if (slug && !validSlugs.has(slug)) {
				this.#deleteMemoryKey(key);
			}
		}
		for (const key of Array.from(this.#previews.keys())) {
			const slug = key.split('::')[0];
			if (slug && !validSlugs.has(slug)) {
				this.#previews.delete(key);
				changed = true;
			}
		}
		if (this.#dropDigests((d) => !validSlugs.has(d.machine))) changed = true;
		if (changed) {
			this.#schedulePersist();
		}
		void workspaceThreadIndexDb.pruneMachines(validSlugs);
		void workspaceThreadOpenDb.pruneMachines(validSlugs);
	}

	getDetail(machine: string, threadId: string): CachedThreadLookup | undefined {
		if (!machine || !threadId) return undefined;
		this.hydrate();
		const key = cacheKey(machine, threadId);
		const mem = this.#memory.get(key);
		if (mem) {
			// Refresh LRU recency.
			this.#memory.delete(key);
			this.#memory.set(key, mem);
			return { detail: mem.detail, cachedAt: mem.cachedAt, source: 'memory' };
		}
		const stored = this.#previews.get(key);
		if (stored) {
			return { detail: stored.detail, cachedAt: stored.cachedAt, source: 'storage' };
		}
		return undefined;
	}

	setDetail(detail: ThreadDetail, opts?: { persistPreview?: boolean }): void {
		if (!detail.machine || !detail.id) return;
		this.hydrate();
		const key = cacheKey(detail.machine, detail.id);
		const now = Date.now();

		// Fast path for live streaming deltas: keep the memory entry reference
		// fresh without rescanning all historical turns/steps on every token.
		if (opts?.persistPreview === false) {
			const existing = this.#memory.get(key);
			if (existing) {
				existing.detail = detail;
				existing.cachedAt = now;
				this.#memory.delete(key);
				this.#memory.set(key, existing);
				return;
			}
		}

		const bytes = approxDetailBytes(detail);

		this.#deleteMemoryKey(key);
		this.#memory.set(key, { detail, cachedAt: now, approxBytes: bytes });
		this.#memoryBytes += bytes;
		this.#enforceMemoryBudget(key);

		if (opts?.persistPreview !== false) {
			this.#previews.delete(key);
			this.#previews.set(key, {
				cachedAt: now,
				detail: compactDetailForStorage(detail)
			});
			while (this.#previews.size > MAX_PERSISTED_PREVIEWS) {
				const oldest = this.#previews.keys().next().value;
				if (!oldest) break;
				this.#previews.delete(oldest);
			}
			// Search needs each word; opening needs each turn. A light thread is saved for
			// opening, and one with all its text for search.
			if (detail.light) workspaceThreadOpenDb.schedulePut(detail);
			if (isWhole(detail)) workspaceThreadIndexDb.schedulePut(detail);
			this.saveDigests([digestFromDetail(detail)]);
			this.#schedulePersist();
		}
	}

	/**
	 * Loads a cached thread detail asynchronously from memory, localStorage
	 * previews, or the deeper browser IndexedDB store.
	 */
	async getDetailAsync(machine: string, threadId: string): Promise<CachedThreadLookup | undefined> {
		const open = await this.getOpenDetail(machine, threadId);
		if (open) return open;
		const sync = this.getDetail(machine, threadId);
		if (sync) return sync;
		const fromIdb = await workspaceThreadIndexDb.getThread(machine, threadId);
		if (fromIdb) {
			return { detail: fromIdb, cachedAt: Date.now(), source: 'storage' };
		}
		return undefined;
	}

	/** The copy a thread opens from: from memory, or as this browser last saved it. */
	async getOpenDetail(machine: string, threadId: string): Promise<CachedThreadLookup | undefined> {
		if (!machine || !threadId) return undefined;
		this.hydrate();
		const mem = this.#memory.get(cacheKey(machine, threadId));
		if (mem) return { detail: mem.detail, cachedAt: mem.cachedAt, source: 'memory' };
		const saved = await workspaceThreadOpenDb.getThread(machine, threadId);
		return saved ? { detail: saved, cachedAt: Date.now(), source: 'storage' } : undefined;
	}

	/** Saves a thread with all its text for search. What is on screen or in memory stays. */
	saveWhole(detail: ThreadDetail): void {
		if (detail.machine && detail.id) workspaceThreadIndexDb.schedulePut(detail);
	}

	/** The saved copy with step text, for a machine that cannot be asked. */
	getWholeDetail(machine: string, threadId: string): Promise<ThreadDetail | undefined> {
		return workspaceThreadIndexDb.getThread(machine, threadId);
	}

	/** threadId -> updatedAtMs of the threads that open from this browser. */
	getOpenUpdatedAtMap(machine: string): Promise<Map<string, number>> {
		return workspaceThreadOpenDb.getUpdatedAtByMachine(machine);
	}

	async flushIndexDb(): Promise<void> {
		await Promise.all([workspaceThreadIndexDb.flushPending(), workspaceThreadOpenDb.flushPending()]);
	}

	getIndexedUpdatedAtMap(machine: string): Promise<Map<string, number>> {
		return workspaceThreadIndexDb.getUpdatedAtByMachine(machine);
	}

	/**
	 * Returns all locally cached ThreadDetails (memory + localStorage + IndexedDB)
	 * for the specified machines, deduplicated with freshest copy winning.
	 */
	async getSearchableDetailsForMachines(machines: readonly string[]): Promise<ThreadDetail[]> {
		this.hydrate();
		if (machines.length === 0) return [];
		const wanted = new Set(machines);
		const byKey = new Map<string, ThreadDetail>();

		const idbThreads = await workspaceThreadIndexDb.getThreadsForMachines(machines);
		for (const d of idbThreads) {
			if (wanted.has(d.machine)) {
				byKey.set(cacheKey(d.machine, d.id), d);
			}
		}
		// A preview is the clipped copy (no compaction summaries): it fills in only where IndexedDB has none.
		for (const [key, entry] of this.#previews.entries()) {
			if (wanted.has(entry.detail.machine) && !byKey.has(key)) {
				byKey.set(key, entry.detail);
			}
		}
		for (const [key, entry] of this.#memory.entries()) {
			if (!wanted.has(entry.detail.machine)) continue;
			const saved = byKey.get(key);
			if (!saved || isWhole(entry.detail)) {
				byKey.set(key, entry.detail);
				continue;
			}
			// The copy in memory is newer, and the saved one has the long step text.
			const had = new Map(saved.turns.map((t) => [t.id, t]));
			byKey.set(key, {
				...entry.detail,
				turns: entry.detail.turns.map((t) => {
					const whole = had.get(t.id);
					return t.stub && whole ? whole : withTurnText(t, whole);
				})
			});
		}
		return Array.from(byKey.values());
	}

	flush(): void {
		if (this.#persistTimer !== null) {
			clearTimeout(this.#persistTimer);
			this.#persistTimer = null;
		}
		if (!hasStorage() || !this.#hydrated) return;

		const buildPayload = (
			includePreviews: boolean,
			maxSummaries = MAX_SUMMARIES_PER_MACHINE
		): PersistedCacheEnvelope => {
			const summariesByMachine: Record<string, PersistedMachineBucket> = {};
			for (const [slug, bucket] of this.#summariesByMachine.entries()) {
				summariesByMachine[slug] =
					bucket.threads.length > maxSummaries
						? { ...bucket, threads: capSummaries(bucket.threads, maxSummaries) }
						: bucket;
			}
			const previews: Record<string, PersistedPreviewEntry> = {};
			if (includePreviews) {
				for (const [k, entry] of this.#previews.entries()) {
					previews[k] = entry;
				}
			}
			return { version: CACHE_VERSION, summariesByMachine, previews };
		};
		const store = (payload: PersistedCacheEnvelope): boolean => {
			try {
				localStorage.setItem(STORAGE_KEY, JSON.stringify(payload));
				return true;
			} catch {
				return false;
			}
		};

		// Quota exceeded: digests go first, then stored previews, then the older
		// summaries, so the sidebar's rows survive.
		if (!store(buildPayload(true))) {
			this.#removeStored(DIGESTS_STORAGE_KEY);
			if (!store(buildPayload(true))) {
				this.#previews.clear();
				if (!store(buildPayload(false))) {
					store(buildPayload(false, MAX_SUMMARIES_PER_MACHINE_LOW_STORAGE));
				}
			}
			return;
		}
		if (this.#digestsDirty) {
			this.#digestsDirty = false;
			try {
				localStorage.setItem(
					DIGESTS_STORAGE_KEY,
					JSON.stringify(Array.from(this.#digests.values()))
				);
			} catch {
				this.#removeStored(DIGESTS_STORAGE_KEY);
			}
		}
	}

	#removeStored(key: string): void {
		if (!hasStorage()) return;
		try {
			localStorage.removeItem(key);
		} catch {
			// Ignore storage errors.
		}
	}

	clear(): void {
		if (this.#persistTimer !== null) {
			clearTimeout(this.#persistTimer);
			this.#persistTimer = null;
		}
		this.#memory.clear();
		this.#memoryBytes = 0;
		this.#summariesByMachine.clear();
		this.#previews.clear();
		this.#digests.clear();
		this.#digestsDirty = false;
		this.#hydrated = false;
		void workspaceThreadIndexDb.clear();
		void workspaceThreadOpenDb.clear();
		this.#removeStored(STORAGE_KEY);
		this.#removeStored(DIGESTS_STORAGE_KEY);
		this.#removeStored(FINDER_EXCLUDED_STORAGE_KEY);
	}

	/**
	 * Sign-out: drop every thread saved on this device and wait for IndexedDB,
	 * so the redirect that follows cannot cut the delete short.
	 */
	async clearForSignOut(): Promise<void> {
		this.clear();
		await Promise.all([workspaceThreadIndexDb.clear(), workspaceThreadOpenDb.clear()]);
	}

	#deleteMemoryKey(key: string): void {
		const prev = this.#memory.get(key);
		if (prev) {
			this.#memoryBytes = Math.max(0, this.#memoryBytes - prev.approxBytes);
			this.#memory.delete(key);
		}
	}

	#enforceMemoryBudget(keepKey: string): void {
		for (const key of Array.from(this.#memory.keys())) {
			if (this.#memory.size <= MAX_MEMORY_THREADS && this.#memoryBytes <= MAX_MEMORY_BYTES) {
				break;
			}
			if (key === keepKey) continue;
			this.#deleteMemoryKey(key);
		}
	}

	#enforceMachineCap(): void {
		if (this.#summariesByMachine.size <= MAX_CACHED_MACHINES) return;
		const entries = Array.from(this.#summariesByMachine.entries()).sort(
			(a, b) => a[1].updatedAt - b[1].updatedAt
		);
		const excess = entries.length - MAX_CACHED_MACHINES;
		for (let i = 0; i < excess; i++) {
			this.#summariesByMachine.delete(entries[i][0]);
		}
	}

	#schedulePersist(): void {
		if (!hasStorage()) return;
		if (this.#persistTimer !== null) {
			clearTimeout(this.#persistTimer);
		}
		this.#persistTimer = setTimeout(() => {
			this.#persistTimer = null;
			this.flush();
		}, 200);
	}
}

export const workspaceThreadCache = new WorkspaceThreadCache();

/**
 * Machines whose threads stay out of Find by description. Their titles and
 * prompts are never sent to the machine that runs the search. Empty unless the
 * user excludes one; cleared at sign-out with the rest of the cache.
 */
export function getFinderExcludedMachines(): string[] {
	if (!hasStorage()) return [];
	try {
		const parsed = JSON.parse(localStorage.getItem(FINDER_EXCLUDED_STORAGE_KEY) ?? '[]') as unknown;
		return Array.isArray(parsed) ? parsed.filter((s): s is string => typeof s === 'string') : [];
	} catch {
		return [];
	}
}

export function setFinderMachineExcluded(machine: string, excluded: boolean): void {
	if (!hasStorage() || !machine) return;
	const next = getFinderExcludedMachines().filter((slug) => slug !== machine);
	if (excluded) next.push(machine);
	try {
		if (next.length === 0) localStorage.removeItem(FINDER_EXCLUDED_STORAGE_KEY);
		else localStorage.setItem(FINDER_EXCLUDED_STORAGE_KEY, JSON.stringify(next));
	} catch {
		// Ignore privacy-mode or quota errors.
	}
}
