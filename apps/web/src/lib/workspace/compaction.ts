// What the Workspace says about a context compaction and about the context
// meter (docs/interfaces/workspace-compaction.md, DECISIONS I-2646). The row in
// the thread, the rail and find-in-thread all read from here, so they agree.
import type { Compaction, ThreadSummary, ToolStep, Turn } from './types';
import { turnHasSettledApproval } from './turnSegments';

/** The thread status line the daemon sets while a compaction runs. */
export const COMPACTING_STATUS_LINE = 'Compacting context';

const COMPACTION_NOTE_PREFIX = 'Context compact';

export function compactionOf(step: ToolStep | undefined | null): Compaction | undefined {
	if (!step || step.kind !== 'compaction') return undefined;
	const c = step.compaction;
	if (c && typeof c === 'object' && typeof c.state === 'string') return c;
	// A compaction step whose detail did not arrive: say only what its status says.
	return {
		state: step.status === 'running' ? 'running' : step.status === 'error' ? 'failed' : 'done',
		trigger: 'auto',
		started_at: ''
	};
}

/** A turn's system note that names a compaction, from this daemon or an older one. */
export function isCompactionNote(note: string | undefined): boolean {
	return Boolean(note && note.startsWith(COMPACTION_NOTE_PREFIX));
}

export function turnHasCompactionStep(turn: Turn): boolean {
	return Array.isArray(turn.steps) && turn.steps.some((s) => s.kind === 'compaction');
}

/** A turn that only compacts: no prompt of the person's, nothing for plan mode to approve. */
export function isCompactionTurn(turn: Turn | undefined | null): boolean {
	if (!turn) return false;
	if (isCompactionNote(turn.system_note)) return true;
	return (
		Array.isArray(turn.steps) && turn.steps.length === 1 && turn.steps[0].kind === 'compaction'
	);
}

/**
 * Whether the page draws `turn.system_note` as its own line. A compaction's
 * row replaces the compaction note; any other note that follows a resolved
 * approval is left out.
 */
export function showsSystemNote(turn: Turn, prevTurn?: Turn): boolean {
	if (!turn.system_note) return false;
	if (isCompactionNote(turn.system_note)) return !turnHasCompactionStep(turn);
	return !(prevTurn && turnHasSettledApproval(prevTurn));
}

export function formatTokenCount(n: number): string {
	if (!Number.isFinite(n) || n <= 0) return '0';
	if (n >= 999_500) return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, '')}M`;
	if (n >= 1_000) return `${Math.round(n / 1_000)}k`;
	return String(Math.round(n));
}

/** A clock for a wait: 0:07, 1:32, 1:02:05. */
export function formatElapsedClock(ms: number): string {
	const total = Math.max(0, Math.floor((Number.isFinite(ms) ? ms : 0) / 1000));
	const h = Math.floor(total / 3600);
	const m = Math.floor((total % 3600) / 60);
	const s = total % 60;
	const ss = String(s).padStart(2, '0');
	if (h > 0) return `${h}:${String(m).padStart(2, '0')}:${ss}`;
	return `${m}:${ss}`;
}

/**
 * Milliseconds a running compaction has taken. `seenAtMs` is when this page
 * first saw it run: it bounds a daemon clock that is ahead of or far behind
 * this one, so the count never runs backwards or starts at hours.
 */
export function compactionElapsedMs(c: Compaction, nowMs: number, seenAtMs: number): number {
	const started = Date.parse(c.started_at);
	const sinceSeen = Math.max(0, nowMs - seenAtMs);
	if (!Number.isFinite(started)) return sinceSeen;
	const sinceStart = nowMs - started;
	if (sinceStart < sinceSeen || sinceStart > 6 * 3600_000) return sinceSeen;
	return sinceStart;
}

export function compactionHeadline(c: Compaction): string {
	switch (c.state) {
		case 'running':
			return 'Compacting context';
		case 'failed':
			return 'Compaction failed. Context unchanged.';
		case 'stopped':
			return 'Compaction stopped. Context unchanged.';
		default:
			return 'Context compacted';
	}
}

/** Before and after, with only the sizes the daemon measured. */
export function compactionSizes(c: Compaction): string {
	if (c.state !== 'done') return '';
	const before = c.before_tokens && c.before_tokens > 0 ? c.before_tokens : 0;
	const after = c.after_tokens && c.after_tokens > 0 ? c.after_tokens : 0;
	if (before && after) return `${formatTokenCount(before)} → ${formatTokenCount(after)}`;
	if (before) return `from ${formatTokenCount(before)}`;
	if (after) return `to ${formatTokenCount(after)}`;
	return '';
}

export function formatCompactionDuration(ms: number | undefined): string {
	if (!ms || ms <= 0) return '';
	const secs = Math.round(ms / 1000);
	if (secs < 1) return '';
	if (secs < 60) return `${secs}s`;
	const m = Math.floor(secs / 60);
	const s = secs % 60;
	return s ? `${m}m ${s}s` : `${m}m`;
}

/** The row opens when it has something more to show. */
export function compactionOpens(c: Compaction): boolean {
	return c.state === 'done' && Boolean((c.summary ?? '').trim() || (c.focus ?? '').trim());
}

/** The one line under an open row: what the person asked to keep, and how long it took. */
export function compactionDetail(c: Compaction): string {
	const focus = (c.focus ?? '').trim();
	const parts: string[] = [];
	if (focus) parts.push(`You asked to keep ${focus}`);
	else if (c.trigger !== 'manual') parts.push('Automatic');
	const took = formatCompactionDuration(c.duration_ms);
	if (took) parts.push(took);
	return parts.join(' · ');
}

/**
 * The text a compaction row shows, in the order it shows it: the line, then
 * what opens under it. Find-in-thread searches these and nothing else of the
 * step, so its count agrees with the page whether the row is open or shut.
 */
export function compactionSearchFields(step: ToolStep): string[] {
	const c = compactionOf(step);
	if (!c) return [];
	const out = [compactionHeadline(c)];
	const sizes = compactionSizes(c);
	if (sizes) out.push(sizes);
	if (c.state === 'failed' && c.error) out.push(c.error);
	if (compactionOpens(c)) {
		const detail = compactionDetail(c);
		if (detail) out.push(detail);
		if (c.summary) out.push(c.summary);
	}
	return out;
}

export interface ContextMeter {
	tokens: number;
	/** Absent when the agent has not said: show the count alone. */
	window?: number;
	/** 0..1 of the window. */
	ratio?: number;
	autoCompactAt?: number;
}

type MeterSource = Pick<ThreadSummary, 'context_tokens' | 'context_window' | 'auto_compact_at'>;

export function contextMeter(thread: MeterSource | null | undefined): ContextMeter | null {
	const tokens = thread?.context_tokens ?? 0;
	if (!thread || !Number.isFinite(tokens) || tokens <= 0) return null;
	const window =
		typeof thread.context_window === 'number' && thread.context_window > 0
			? thread.context_window
			: undefined;
	const auto =
		typeof thread.auto_compact_at === 'number' &&
		thread.auto_compact_at > 0 &&
		(!window || thread.auto_compact_at <= window)
			? thread.auto_compact_at
			: undefined;
	return {
		tokens,
		window,
		ratio: window ? Math.min(1, tokens / window) : undefined,
		autoCompactAt: auto
	};
}

export function contextMeterText(m: ContextMeter): string {
	return m.window
		? `${formatTokenCount(m.tokens)} of ${formatTokenCount(m.window)} tokens`
		: `${formatTokenCount(m.tokens)} tokens`;
}

type CompactSource = Pick<ThreadSummary, 'can_compact' | 'compact_focus'>;

/**
 * A daemon that knows this contract sends `can_compact` on every thread, true
 * or false. One from before it sends no such key and compacts as it did then.
 */
function fromOlderDaemon(thread: CompactSource): boolean {
	return thread.can_compact === undefined;
}

/** Whether compaction is on offer: the agent can, or an older daemon has not said. */
export function offersCompact(thread: CompactSource | null | undefined): boolean {
	if (!thread) return false;
	return thread.can_compact === true || fromOlderDaemon(thread);
}

/**
 * Whether to ask what to keep. Without `compact_focus` the daemon drops the
 * text, so the person is not asked for it. An older daemon took a focus.
 */
export function takesCompactFocus(thread: CompactSource | null | undefined): boolean {
	if (!thread) return false;
	if (fromOlderDaemon(thread)) return true;
	return thread.can_compact === true && thread.compact_focus === true;
}

type RailSource = Pick<ThreadSummary, 'machine' | 'id' | 'status' | 'status_line'>;

export function isCompacting(thread: RailSource): boolean {
	return thread.status === 'working' && (thread.status_line ?? '').trim() === COMPACTING_STATUS_LINE;
}
