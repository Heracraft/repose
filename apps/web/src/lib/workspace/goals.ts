// What a goal's page and the All goals list show, worked out from a goal and
// its threads (docs/interfaces/workspace-goals.md, DECISIONS I-2650).
//
// A goal carries no word for "working" or "waiting". Those are facts about
// its threads, so every live state here is read from a thread: its status,
// its holds and its pending approvals. A step's own state is the lead's
// word, and where the two disagree the thread wins.
import { agentName, limitWindowLabel, modelWindowCovers } from './usageLimits';
import type {
	AccountUsage,
	AgentKind,
	Goal,
	GoalDecision,
	GoalRuntime,
	GoalStep,
	GoalWaveState,
	PendingApproval,
	ThreadSummary
} from './types';

type GoalThread = Pick<
	ThreadSummary,
	'id' | 'machine' | 'title' | 'agent' | 'model' | 'status' | 'status_line' | 'settled' | 'hold' | 'goal_hold' | 'updated_at'
> &
	// A delegated child is hidden from the rail and bubbles its approvals to its parent (I-2645).
	Pick<Partial<ThreadSummary>, 'is_subagent' | 'parent_thread_id' | 'effort' | 'last_error'>;

// ---------------------------------------------------------------------------
// Names and progress

function cleanPromptForTitleMatch(text: string): string {
	let joined = text.replace(/\s+/g, ' ').trim();
	joined = joined.replace(/\*\*/g, '').replace(/__/g, '').replace(/`/g, '');
	joined = joined.replace(/^[ \t#>*_-]+/, '');
	return joined.replace(/\s+/g, ' ').trim();
}

/**
 * True when `candidate` is still a prefix or truncation of `goalText`
 * (from `goalGroupName` or the daemon's initial `cleanThreadTitle`)
 * rather than a generated or person-given title.
 */
export function isPromptDerivedGoalTitle(candidate: string | undefined, goalText: string): boolean {
	const raw = candidate?.trim() ?? '';
	if (!raw) return false;
	const normPrompt = goalText.replace(/\s+/g, ' ').trim();
	if (!normPrompt) return false;
	const cleanedPrompt = cleanPromptForTitleMatch(goalText);
	const normFirstLine = (goalText.trim().split(/\s*\n/, 1)[0] ?? '').replace(/\s+/g, ' ').trim();
	const normCand = raw.replace(/\s+/g, ' ').trim();
	const truncated = /(?:…|\.{3})$/.test(normCand);
	const base = normCand.replace(/(?:…|\.{3})$/, '').replace(/[\s,.;:!?]+$/, '');
	if (!base) return false;
	if (truncated) {
		return normPrompt.startsWith(base) || cleanedPrompt.startsWith(base);
	}
	const stripTrail = (s: string) => s.replace(/[\s,.;:!?]+$/, '');
	return (
		normCand === normPrompt ||
		normCand === cleanedPrompt ||
		normCand === normFirstLine ||
		base === stripTrail(normPrompt) ||
		base === stripTrail(cleanedPrompt) ||
		base === stripTrail(normFirstLine)
	);
}

/** True when a lead thread's title is a real title rather than a placeholder or raw prompt excerpt. */
export function isUsableGoalLeadTitle(leadTitle: string | undefined, goalText: string): boolean {
	const clean = leadTitle?.trim() ?? '';
	if (!clean) return false;
	const lower = clean.toLowerCase();
	if (lower === 'new thread' || lower === 'untitled thread') return false;
	return !isPromptDerivedGoalTitle(clean, goalText);
}

/** The lead's short name, generated thread title, or the goal's first words until named. */
export function goalTitle(goal: Pick<Goal, 'name' | 'text'>, max = 40, leadTitle?: string): string {
	const name = goal.name.trim();
	if (name) return name;
	const cleanLead = leadTitle?.trim() ?? '';
	if (isUsableGoalLeadTitle(cleanLead, goal.text)) {
		if (cleanLead.length <= max) return cleanLead;
		return `${cleanLead.slice(0, max).replace(/[\s,.;:]+$/, '')}…`;
	}
	const line = goal.text.trim().split(/\s*\n/, 1)[0] ?? '';
	if (line.length <= max) return line;
	const cut = line.slice(0, max + 1);
	const space = cut.lastIndexOf(' ');
	return `${(space > max * 0.5 ? cut.slice(0, space) : line.slice(0, max)).replace(/[\s,.;:]+$/, '')}…`;
}

export interface GoalProgress {
	done: number;
	total: number;
	/** "3/7"; empty while the lead has written no steps. */
	label: string;
	/** For a screen reader: "3 of 7 steps done". */
	spoken: string;
}

export function goalProgress(goal: Pick<Goal, 'steps'>): GoalProgress {
	const total = goal.steps.length;
	const done = goal.steps.filter((s) => s.state === 'done').length;
	return {
		done,
		total,
		label: total > 0 ? `${done}/${total}` : '',
		spoken: total > 0 ? `${done} of ${total} steps done` : ''
	};
}

// ---------------------------------------------------------------------------
// Ages

/** "now", "4m", "3h", "2d", "5w", then the date. Empty for no time. */
export function shortAge(iso: string | undefined, nowMs: number, opts: { locale?: string; timeZone?: string } = {}): string {
	if (!iso) return '';
	const ts = Date.parse(iso);
	if (!Number.isFinite(ts)) return '';
	const sec = Math.max(0, Math.floor((nowMs - ts) / 1000));
	if (sec < 60) return 'now';
	const min = Math.floor(sec / 60);
	if (min < 60) return `${min}m`;
	const hrs = Math.floor(min / 60);
	if (hrs < 24) return `${hrs}h`;
	const days = Math.floor(hrs / 24);
	if (days < 14) return `${days}d`;
	if (days < 70) return `${Math.floor(days / 7)}w`;
	const sameYear = new Date(ts).getUTCFullYear() === new Date(nowMs).getUTCFullYear();
	return new Intl.DateTimeFormat(opts.locale, {
		month: 'short',
		day: 'numeric',
		year: sameYear ? undefined : 'numeric',
		timeZone: opts.timeZone
	}).format(ts);
}

/** The same age said in full, for a title or a screen reader: "4 minutes ago". */
export function spokenAge(iso: string | undefined, nowMs: number): string {
	if (!iso) return '';
	const ts = Date.parse(iso);
	if (!Number.isFinite(ts)) return '';
	const sec = Math.max(0, Math.floor((nowMs - ts) / 1000));
	if (sec < 60) return 'just now';
	const plural = (n: number, unit: string) => `${n} ${unit}${n === 1 ? '' : 's'} ago`;
	const min = Math.floor(sec / 60);
	if (min < 60) return plural(min, 'minute');
	const hrs = Math.floor(min / 60);
	if (hrs < 24) return plural(hrs, 'hour');
	const days = Math.floor(hrs / 24);
	if (days < 14) return plural(days, 'day');
	return plural(Math.floor(days / 7), 'week');
}

// ---------------------------------------------------------------------------
// Threads

/** The goal's threads that still exist, in the goal's order: the lead first. */
export function goalThreads<T extends Pick<ThreadSummary, 'id' | 'machine'>>(
	goal: Pick<Goal, 'machine' | 'thread_ids' | 'lead_thread_id'>,
	threads: readonly T[]
): T[] {
	const byId = new Map<string, T>();
	for (const t of threads) if (t.machine === goal.machine) byId.set(t.id, t);
	const ids = goal.thread_ids.includes(goal.lead_thread_id) ? goal.thread_ids : [goal.lead_thread_id, ...goal.thread_ids];
	const out: T[] = [];
	const seen = new Set<string>();
	for (const id of ids) {
		if (seen.has(id)) continue;
		seen.add(id);
		const t = byId.get(id);
		if (t) out.push(t);
	}
	return out;
}

/**
 * One thread's state as the thread itself reports it.
 * - `waiting`: it asked the person something, or an approval is open
 * - `failed`: its last turn ended in an error
 * - `working`: a turn runs
 * - `paused`: its next turn waits for the goal to resume
 * - `kept`: its next turn waits because the rest of the limit is kept for the person
 * - `limit`: a usage limit holds it
 * - `idle`, `settled`: nothing runs
 * - `gone`: the thread was deleted
 */
export type ThreadFactKind = 'waiting' | 'failed' | 'working' | 'paused' | 'kept' | 'limit' | 'idle' | 'settled' | 'gone';

export interface ThreadFact {
	kind: ThreadFactKind;
	/** The agent's own line while it works ("Running the tests"). */
	line?: string;
	/** When the thread last changed. */
	at?: string;
}

function hasPending(thread: Pick<ThreadSummary, 'id' | 'machine'>, approvals: readonly PendingApproval[]): boolean {
	// A child's approval may arrive under its parent's id, with the child named beside it.
	// Parent-managed subagent tool approvals belong to the parent agent, not the user (I-3050).
	return approvals.some(
		(a) =>
			a.status === 'pending' &&
			!a.parent_managed &&
			a.machine === thread.machine &&
			(a.thread_id === thread.id || a.subagent_thread_id === thread.id)
	);
}

/**
 * Parents that wait only because a delegated child of theirs does. The child
 * asks; its parent carries the same card. One question is one thing waiting,
 * so the child speaks for both.
 */
function parentsOfWaitingChildren(mine: readonly GoalThread[], approvals: readonly PendingApproval[]): Set<string> {
	const out = new Set<string>();
	for (const t of mine) {
		if (!t.is_subagent || !t.parent_thread_id || t.settled) continue;
		if (t.status === 'needs_you' || hasPending(t, approvals)) out.add(t.parent_thread_id);
	}
	return out;
}

export function threadFact(thread: GoalThread | undefined, approvals: readonly PendingApproval[]): ThreadFact {
	if (!thread) return { kind: 'gone' };
	const at = thread.updated_at;
	if (thread.settled) return { kind: 'settled', at };
	if (thread.status === 'needs_you' || hasPending(thread, approvals)) return { kind: 'waiting', at };
	if (thread.status === 'error') {
		return { kind: 'failed', line: thread.last_error?.trim() || undefined, at };
	}
	// A turn that already runs finishes through a pause, so it still reads as working.
	if (thread.status === 'working') return { kind: 'working', line: thread.status_line?.trim() || undefined, at };
	if (thread.goal_hold === 'paused') return { kind: 'paused', at };
	if (thread.goal_hold === 'reserve') return { kind: 'kept', at };
	if (thread.hold) return { kind: 'limit', at };
	return { kind: 'idle', at };
}

// ---------------------------------------------------------------------------
// What waits on the person

export interface GoalWaiting<T extends GoalThread = GoalThread> {
	/** Open approvals and questions raised by the goal's threads, oldest first. */
	approvals: PendingApproval[];
	/** Threads that ask for the person with no card to answer: they said so in their own words. */
	asking: T[];
	/** Threads whose last turn failed. */
	failed: T[];
	count: number;
}

export function goalWaiting<T extends GoalThread>(
	goal: Pick<Goal, 'machine' | 'thread_ids' | 'lead_thread_id'>,
	threads: readonly T[],
	approvals: readonly PendingApproval[]
): GoalWaiting<T> {
	const mine = goalThreads(goal, threads);
	const ids = new Set(mine.map((t) => t.id));
	// One approval is one card, whether it came under the child's id, the parent's, or both.
	const seen = new Set<string>();
	const open = approvals
		.filter((a) => {
			if (
				a.status !== 'pending' ||
				a.parent_managed ||
				a.machine !== goal.machine ||
				!ids.has(a.thread_id) ||
				seen.has(a.id)
			) {
				return false;
			}
			seen.add(a.id);
			return true;
		})
		.sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at));
	// A card covers the thread it names, the child it came from, and that child's parent.
	const withCard = new Set<string>();
	for (const a of open) {
		withCard.add(a.thread_id);
		if (a.subagent_thread_id) withCard.add(a.subagent_thread_id);
	}
	for (const t of mine) {
		if (t.is_subagent && t.parent_thread_id && withCard.has(t.id)) withCard.add(t.parent_thread_id);
	}
	const spokenFor = parentsOfWaitingChildren(mine, approvals);
	const asking = mine.filter(
		(t) => !t.settled && t.status === 'needs_you' && !withCard.has(t.id) && !spokenFor.has(t.id)
	);
	const failed = mine.filter((t) => !t.settled && t.status === 'error' && !withCard.has(t.id));
	return { approvals: open, asking, failed, count: open.length + asking.length + failed.length };
}

// ---------------------------------------------------------------------------
// The goal's one state

/**
 * A goal has one state, worked out here and nowhere else: the rail, the
 * panel, All goals and the phone all show `label`. First match wins.
 * - `waiting`: a thread asks the person something or needs an approval; said with "Paused" when it is paused too
 * - `finished`: the lead said so
 * - `closed`: the lead thread is marked done before the goal finished, so nothing more starts
 * - `paused`: the person paused it; `finishing` turns still run
 * - `held`: nothing runs, and work waits at the part of a limit kept for the person, or at a usage limit
 * - `working`: a turn runs
 * - `failed`: nothing runs and a thread's last turn failed
 * - `blocked`: nothing runs and the lead calls a step blocked
 * - `idle`: none of those. With work left it is stalled: only the person can move it (`attention`).
 *
 * `attention` is true for every state that needs the person: waiting, failed,
 * blocked, and idle with work left. Surfaces draw those in the waiting colour.
 */
export type GoalStateKind =
	| 'waiting'
	| 'finished'
	| 'closed'
	| 'draining'
	| 'paused'
	| 'held'
	| 'working'
	| 'failed'
	| 'blocked'
	| 'idle';

/** What holds a goal's work, from the first held thread and its agent's account. */
export interface GoalHeld {
	by: 'reserve' | 'limit';
	agent: AgentKind;
	/** The fullest limit that covers the held thread's model, as its agent last said; absent when it has said nothing. */
	usedPercent?: number;
	/** Which limit that is: "weekly limit", "Fable limit". */
	limit?: string;
	/** When that window starts again. */
	opensAt?: string;
}

export interface GoalState {
	kind: GoalStateKind;
	/** The words every surface shows: "Waiting on you", "Draining, 2 turns finishing", "Held at 80%", "2 threads working". */
	label: string;
	working: number;
	waiting: number;
	failed: number;
	/** Threads whose next turn waits at the reserve or at a usage limit. */
	held: number;
	/** While paused/draining: turns that started before the pause and still run. */
	finishing: number;
	/** The person paused the goal, whatever the kind: a paused goal that waits is `waiting` and `paused`. */
	paused: boolean;
	/** Steps the lead calls blocked. A working goal says so in its label too. */
	blocked: number;
	/** The goal needs the person: it waits, failed, is blocked with nothing running, or stalled with work left. */
	attention: boolean;
	/** Set when `held` is above zero, whatever the kind. */
	heldBy?: GoalHeld;
	/** False once the lead thread is marked done. A lead not in the list yet counts as open. */
	leadOpen: boolean;
	/** Active wave barrier collecting parallel worker results, when armed. */
	wave?: GoalWaveState;
}

export interface GoalStateOptions {
	/** Open approvals: a thread with one waits even before its status says so. */
	approvals?: readonly PendingApproval[];
	/** Percent of each limit kept for the person (0, 10, 20, 30); names the line goals stop at. */
	reserve?: number;
}

type AccountLike = Pick<AccountUsage, 'agent' | 'windows'>;

function fullestWindow(
	accounts: readonly AccountLike[],
	agent: AgentKind,
	model: string | undefined
): { usedPercent?: number; opensAt?: string; limit?: string } {
	let best: AccountUsage['windows'][number] | undefined;
	for (const a of accounts) {
		if (a.agent !== agent) continue;
		for (const w of a.windows ?? []) {
			// One model's own limit holds back that model alone, as the daemon decides it.
			if (w.window === 'model' && !modelWindowCovers(w.model, model)) continue;
			if (!best || w.used_percent > best.used_percent) best = w;
		}
	}
	return best
		? { usedPercent: Math.round(best.used_percent), opensAt: best.resets_at, limit: limitWindowLabel(best.window, best.model) }
		: {};
}

export function goalState(
	goal: Pick<Goal, 'machine' | 'thread_ids' | 'lead_thread_id' | 'paused_at' | 'finished_at'> & {
		steps?: readonly Pick<GoalStep, 'state'>[];
		runtime?: GoalRuntime;
	},
	threads: readonly GoalThread[],
	accounts: readonly AccountLike[] = [],
	opts: GoalStateOptions = {}
): GoalState {
	const approvals = opts.approvals ?? [];
	const steps = goal.steps ?? [];
	const done = steps.filter((st) => st.state === 'done').length;
	const blockedSteps = steps.filter((st) => st.state === 'blocked').length;
	const paused = !!goal.paused_at;

	// Authoritative daemon runtime path (DECISIONS I-2768): never lets missing or
	// stale client thread summaries falsely paint a running goal as stalled/yellow.
	if (goal.runtime) {
		const rt = goal.runtime;
		const ids = new Set(goal.thread_ids);
		const clientPendingApprovals = approvals.filter(
			(a) => a.status === 'pending' && !a.parent_managed && a.machine === goal.machine && ids.has(a.thread_id)
		).length;
		const waiting = Math.max(rt.waiting_count, clientPendingApprovals);
		const working = rt.working_count + rt.queued_count;
		const failed = rt.failed_count;
		const held = rt.held_count;
		const finishing = rt.phase === 'draining' ? Math.max(rt.draining_count, rt.working_count) : paused ? rt.working_count : 0;
		const blocked = Math.max(rt.blocked_count, blockedSteps);
		const blockedWords = `${blocked} ${blocked === 1 ? 'step' : 'steps'} blocked`;
		const leadOpen = rt.lead_open;
		const reserve = opts.reserve === 10 || opts.reserve === 20 || opts.reserve === 30 ? opts.reserve : 0;

		let heldBy: GoalHeld | undefined;
		if (rt.held_by === 'reserve' || rt.held_by === 'limit') {
			const agent = (rt.held_agent || 'claude') as AgentKind;
			const window = fullestWindow(accounts, agent, undefined);
			heldBy = {
				by: rt.held_by,
				agent,
				usedPercent: window.usedPercent,
				limit: window.limit,
				opensAt: rt.held_opens_at ?? window.opensAt
			};
		}

		let kind: GoalStateKind;
		let label: string;
		let attention = false;
		if (waiting > 0 || rt.phase === 'waiting_you') {
			kind = 'waiting';
			label = paused ? 'Paused, waiting on you' : 'Waiting on you';
			attention = true;
		} else if (rt.phase === 'draining') {
			kind = 'draining';
			label =
				finishing > 0
					? `Draining, ${finishing} ${finishing === 1 ? 'turn' : 'turns'} finishing`
					: 'Draining';
		} else if (rt.phase === 'running') {
			kind = 'working';
			if (rt.wave && rt.wave.wait_for.length > 0) {
				label = `Working · Wave ${rt.wave.done_ids.length}/${rt.wave.wait_for.length}`;
			} else {
				label = rt.working_count > 1 ? `${rt.working_count} threads working` : 'Working';
			}
			if (blocked > 0) label += `, ${blockedWords}`;
		} else if (rt.phase === 'done') {
			kind = 'finished';
			label = 'Finished';
		} else if (rt.phase === 'closed') {
			kind = 'closed';
			label = steps.length > 0 ? `Closed at ${done}/${steps.length}` : 'Closed';
		} else if (rt.phase === 'held') {
			if (paused || rt.held_by === 'paused') {
				kind = 'paused';
				label = 'Paused';
			} else {
				kind = 'held';
				label =
					heldBy?.by === 'reserve' && reserve > 0
						? `Held at ${100 - reserve}%`
						: heldBy?.by === 'limit'
							? 'Held at a usage limit'
							: 'Held';
			}
		} else {
			// needs_attention
			switch (rt.attention_reason) {
				case 'failed':
					kind = 'failed';
					label = 'Stopped on an error';
					attention = true;
					break;
				case 'blocked':
					kind = 'blocked';
					label = blockedWords.charAt(0).toUpperCase() + blockedWords.slice(1);
					attention = true;
					break;
				default:
					kind = 'idle';
					label = 'Stalled';
					attention = true;
					break;
			}
		}

		return {
			kind,
			label,
			working,
			waiting,
			failed,
			held,
			finishing,
			paused,
			blocked,
			attention,
			heldBy,
			leadOpen,
			wave: rt.wave
		};
	}

	const mine = goalThreads(goal, threads);
	const lead = mine.find((t) => t.id === goal.lead_thread_id);
	const spokenFor = parentsOfWaitingChildren(mine, approvals);
	const facts = mine.map((t) => {
		const kind = threadFact(t, approvals).kind;
		// Its child's question is the one thing waiting; the parent itself is at rest.
		return { thread: t, kind: kind === 'waiting' && spokenFor.has(t.id) ? ('idle' as const) : kind };
	});
	const n = (...kinds: ThreadFactKind[]) => facts.filter((f) => kinds.includes(f.kind)).length;
	const working = n('working');
	const waiting = n('waiting');
	const failed = n('failed');
	const held = n('kept', 'limit');
	const finishing = goal.paused_at ? working : 0;
	// A deleted lead takes its goal with it, so a lead that is missing has not loaded yet.
	const leadOpen = !lead?.settled;

	let heldBy: GoalHeld | undefined;
	const first = facts.find((f) => f.kind === 'kept') ?? facts.find((f) => f.kind === 'limit');
	if (first) {
		const window = fullestWindow(accounts, first.thread.agent, first.thread.model);
		heldBy = {
			by: first.kind === 'kept' ? 'reserve' : 'limit',
			agent: first.thread.agent,
			usedPercent: window.usedPercent,
			limit: window.limit,
			opensAt: first.thread.hold?.resets_at ?? window.opensAt
		};
	}

	const blocked = blockedSteps;
	const blockedWords = `${blocked} ${blocked === 1 ? 'step' : 'steps'} blocked`;

	let kind: GoalStateKind;
	let label: string;
	let attention = false;
	if (waiting > 0) {
		kind = 'waiting';
		label = paused ? 'Paused, waiting on you' : 'Waiting on you';
		attention = true;
	} else if (goal.finished_at) {
		kind = 'finished';
		label = 'Finished';
	} else if (!leadOpen) {
		kind = 'closed';
		label = steps.length > 0 ? `Closed at ${done}/${steps.length}` : 'Closed';
	} else if (paused) {
		kind = 'paused';
		label = finishing > 0 ? `Paused, ${finishing} ${finishing === 1 ? 'turn' : 'turns'} finishing` : 'Paused';
	} else if (working === 0 && held > 0) {
		kind = 'held';
		const reserve = opts.reserve === 10 || opts.reserve === 20 || opts.reserve === 30 ? opts.reserve : 0;
		label = heldBy?.by === 'reserve' && reserve > 0 ? `Held at ${100 - reserve}%` : heldBy?.by === 'limit' ? 'Held at a usage limit' : 'Held';
	} else if (working > 0) {
		kind = 'working';
		label = working === 1 ? 'Working' : `${working} threads working`;
		if (blocked > 0) label += `, ${blockedWords}`;
	} else if (failed > 0) {
		kind = 'failed';
		label = 'Stopped on an error';
		attention = true;
	} else if (blocked > 0) {
		kind = 'blocked';
		label = blockedWords.charAt(0).toUpperCase() + blockedWords.slice(1);
		attention = true;
	} else {
		kind = 'idle';
		label = 'Nothing is running';
		// Stalled: work is left (or was never written down) and nothing will start it but the person.
		// Before the goal's threads have loaded nothing is known, so nothing is claimed.
		attention = mine.length > 0 && (done < steps.length || steps.length === 0);
	}

	return { kind, label, working, waiting, failed, held, finishing, paused, blocked, attention, heldBy, leadOpen };
}

/** The mark that goes with the state: the waiting mark for whatever needs the person, nothing for a closed or quiet goal. */
export type GoalMark = 'waiting' | 'failed' | 'paused' | 'working' | 'finished' | 'held' | 'none';

export function goalMark(state: GoalState): GoalMark {
	if (state.kind === 'failed') return 'failed';
	if (state.attention) return 'waiting';
	if (state.kind === 'draining') return 'paused';
	if (state.kind === 'closed' || state.kind === 'idle' || state.kind === 'blocked') return 'none';
	return state.kind;
}

/** Attention-first sort rank for open goals: needs you, failed, blocked, stalled, working, held, draining/paused, idle. */
export function goalSortRank(state: GoalState): number {
	switch (state.kind) {
		case 'waiting':
			return 0;
		case 'failed':
			return 1;
		case 'blocked':
			return 2;
		case 'idle':
			return state.attention ? 3 : 7;
		case 'working':
			return 4;
		case 'held':
			return 5;
		case 'draining':
		case 'paused':
			return 6;
		case 'finished':
		case 'closed':
			return 8;
	}
}

// ---------------------------------------------------------------------------
// Steps

/**
 * How a step's row reads. The lead writes `state`; the thread decides `live`.
 * - `done`, `todo`, `blocked`: the lead's word, shown as it is
 * - `working`: its thread runs, whatever the lead says
 * - `waiting`, `failed`: its thread needs the person, whatever the lead says
 * - `stalled`: the lead says doing and its thread does not run
 * - `doing`: the lead says doing and names no thread
 */
export type StepLook = 'done' | 'todo' | 'blocked' | 'working' | 'waiting' | 'failed' | 'stalled' | 'doing';

export interface StepView {
	step: GoalStep;
	look: StepLook;
	/** The thread's own state, when the step names a thread. */
	fact?: ThreadFact;
	thread?: GoalThread;
	proof?: Proof;
	/** Its thread has reported and the report sits in the lead's queue, behind a pause or a hold. */
	reportWaits?: boolean;
}

/** The threads whose messages wait in a queue: what agents sent, not what the person typed. */
export function reportsWaiting(queue: readonly { peer_origin?: { from_thread_id?: string; from_id?: string } }[] | undefined): string[] {
	const out: string[] = [];
	for (const q of queue ?? []) {
		const id = q.peer_origin?.from_thread_id || q.peer_origin?.from_id;
		if (id && !out.includes(id)) out.push(id);
	}
	return out;
}

export function stepView(
	step: GoalStep,
	threads: readonly GoalThread[],
	approvals: readonly PendingApproval[],
	machine: string,
	opts: { reportsFrom?: readonly string[]; repo?: string; runtime?: GoalRuntime } = {}
): StepView {
	const thread = step.thread_id ? threads.find((t) => t.id === step.thread_id && t.machine === machine) : undefined;
	let fact = step.thread_id ? threadFact(thread, approvals) : undefined;
	// If the client thread list is stale or missing this worker, trust the daemon's
	// authoritative lease so an actively running step never flashes stalled/amber (I-2768).
	if (step.thread_id && opts.runtime) {
		const lease = opts.runtime.leases.find((l) => l.thread_id === step.thread_id);
		if (lease && (!thread || fact?.kind === 'idle' || fact?.kind === 'gone')) {
			if (lease.kind === 'human') {
				fact = { kind: 'waiting', line: lease.status_line || undefined, at: lease.updated_at };
			} else if (lease.kind === 'execution' || lease.kind === 'queued' || lease.kind === 'verification') {
				fact = { kind: 'working', line: lease.status_line || undefined, at: lease.updated_at };
			} else if (lease.kind === 'failed') {
				fact = { kind: 'failed', line: lease.last_error || lease.status_line || undefined, at: lease.updated_at };
			} else if (lease.kind === 'cooldown') {
				fact = { kind: 'limit', line: lease.status_line || undefined, at: lease.updated_at };
			}
		}
	}
	// A step still pointing at a settled failed retry shows Failed instead of "Thread done".
	if (step.state !== 'done' && thread?.settled && thread.status === 'error') {
		fact = { kind: 'failed', line: thread.last_error?.trim() || undefined, at: thread.updated_at };
	}
	const proof = step.proof?.trim() ? parseProof(step.proof, opts.repo ? { repo: opts.repo } : undefined) : undefined;
	let look: StepLook;
	if (step.state === 'done') look = 'done';
	else if (fact?.kind === 'waiting') look = 'waiting';
	else if (fact?.kind === 'failed') look = 'failed';
	else if (fact?.kind === 'working') look = 'working';
	else if (step.state === 'doing') look = fact ? 'stalled' : 'doing';
	else look = step.state;
	const reportWaits = look !== 'done' && fact?.kind === 'idle' && !!step.thread_id && (opts.reportsFrom ?? []).includes(step.thread_id);
	return { step, look, fact, thread, proof, reportWaits };
}

export type StepRow = { kind: 'step'; view: StepView } | { kind: 'fold'; views: StepView[] };

/**
 * A long list opens on the work that is left: the done steps the lead put
 * first fold into one row, up to the first one done since the person looked
 * (`seenAt`). A short list shows every step.
 */
export function foldSteps(
	views: readonly StepView[],
	opts: { open?: boolean; min?: number; run?: number; seenAt?: string } = {}
): StepRow[] {
	const min = opts.min ?? 8;
	const run = opts.run ?? 4;
	let lead = 0;
	while (lead < views.length && views[lead].look === 'done' && !isNewlyDone(views[lead].step, opts.seenAt)) lead++;
	// A goal with every step done has nothing left to open on.
	if (opts.open || views.length < min || lead < run || lead === views.length) {
		return views.map((view) => ({ kind: 'step', view }));
	}
	return [{ kind: 'fold', views: views.slice(0, lead) }, ...views.slice(lead).map((view): StepRow => ({ kind: 'step', view }))];
}

// ---------------------------------------------------------------------------
// Proof

/**
 * What a step's proof points at.
 * - `commit`: a hash; `href` when the lead gave a link to it
 * - `pr`: a pull or merge request; `href` when it can be built
 * - `url`: any other web address
 * - `file`: a path on the machine, with its lines when given
 * - `verified`: a non-code verification proof (`verified:`, `report:`, `decision:`)
 * - `text`: none of those; shown as the lead wrote it
 */
export type Proof =
	| { kind: 'commit'; label: string; sha: string; href?: string }
	| { kind: 'pr'; label: string; number: number; href?: string }
	| { kind: 'url'; label: string; href: string }
	| { kind: 'file'; label: string; path: string; startLine?: number; endLine?: number }
	| { kind: 'verified'; tag: 'verified' | 'report' | 'decision'; label: string; detail: string }
	| { kind: 'text'; label: string };

const SHA = /^[0-9a-f]{7,40}$/i;
const FILE_EXT = /\.[A-Za-z0-9]{1,8}$/;
const REPO_SLUG_RE = /^[\w.-]+\/[\w.-]+$/;
const GITHUB_URL_REPO_RE = /^https?:\/\/(?:www\.)?github\.com\/([\w.-]+\/[\w.-]+)(?:\/|$)/i;

const VERIFIED_TAG_LABELS: Record<'verified' | 'report' | 'decision', string> = {
	verified: 'Verified',
	report: 'Report',
	decision: 'Decision'
};

/** Derives a GitHub "owner/repo" slug from explicit metadata, PR links, or goal links/proofs. */
export function inferGoalRepo(
	goal: Pick<Goal, 'machine' | 'steps' | 'links'>,
	threads: readonly Pick<ThreadSummary, 'machine' | 'pr_url'>[] = [],
	opts: { repo?: string; defaultRepo?: string } = {}
): string | undefined {
	if (opts.repo && REPO_SLUG_RE.test(opts.repo.trim())) return opts.repo.trim();
	const fromUrl = (raw: string | undefined): string | undefined => {
		if (!raw) return undefined;
		const m = GITHUB_URL_REPO_RE.exec(raw.trim());
		return m && REPO_SLUG_RE.test(m[1]) ? m[1] : undefined;
	};
	for (const link of goal.links ?? []) {
		const hit = fromUrl(link.url);
		if (hit) return hit;
	}
	for (const step of goal.steps) {
		const hit = fromUrl(step.proof);
		if (hit) return hit;
	}
	for (const t of threads) {
		if (t.machine !== goal.machine) continue;
		const hit = fromUrl(t.pr_url);
		if (hit) return hit;
	}
	const def = opts.defaultRepo?.trim();
	if (def && !def.startsWith('/') && REPO_SLUG_RE.test(def)) return def;
	return undefined;
}

function trimUrlLabel(u: URL): string {
	const host = u.host.replace(/^www\./, '');
	const path = u.pathname.replace(/\/+$/, '');
	const full = `${host}${path}`;
	return full.length > 48 ? `${full.slice(0, 47)}…` : full;
}

function parseFile(raw: string): Proof | undefined {
	if (/\s/.test(raw)) return undefined;
	let path = raw;
	let startLine: number | undefined;
	let endLine: number | undefined;
	const hash = /^(.*)#L(\d+)(?:-L?(\d+))?$/.exec(path);
	const colon = /^(.*?):(\d+)(?:-(\d+))?(?::\d+)?$/.exec(path);
	const m = hash ?? colon;
	if (m) {
		path = m[1];
		startLine = Number(m[2]);
		endLine = m[3] ? Number(m[3]) : undefined;
	}
	if (!path) return undefined;
	const looksLikePath = path.includes('/') || FILE_EXT.test(path);
	if (!looksLikePath) return undefined;
	const base = path.replace(/\/+$/, '').split('/').pop() || path;
	const lines = startLine ? `:${startLine}${endLine && endLine !== startLine ? `-${endLine}` : ''}` : '';
	return { kind: 'file', label: `${base}${lines}`, path, startLine, endLine };
}

/**
 * Reads a proof as the lead wrote it. `repo` is a GitHub "owner/name" that a
 * bare "#123" or a bare hash is taken to belong to; without it they get no link.
 */
export function parseProof(raw: string, opts: { repo?: string } = {}): Proof {
	const text = raw.trim();
	const repo = opts.repo && /^[\w.-]+\/[\w.-]+$/.test(opts.repo) ? opts.repo : undefined;

	if (/^https?:\/\//i.test(text) && !/\s/.test(text)) {
		let u: URL;
		try {
			u = new URL(text);
		} catch {
			return { kind: 'text', label: text };
		}
		const pr = /^\/[^/]+\/[^/]+\/(?:pull|pulls|-\/merge_requests|merge_requests)\/(\d+)/.exec(u.pathname);
		if (pr) {
			const mr = u.pathname.includes('merge_requests');
			return { kind: 'pr', label: `${mr ? '!' : '#'}${pr[1]}`, number: Number(pr[1]), href: text };
		}
		const commit = /\/(?:commit|commits|-\/commit)\/([0-9a-f]{7,40})(?:[/?#.]|$)/i.exec(u.pathname);
		if (commit) return { kind: 'commit', label: commit[1].slice(0, 7), sha: commit[1], href: text };
		return { kind: 'url', label: trimUrlLabel(u), href: text };
	}

	const pr = /^(?:(?:PR|pull request|pull)\s*)?(?:([\w.-]+\/[\w.-]+))?#(\d+)$/i.exec(text);
	if (pr) {
		const owner = pr[1] ?? repo;
		return {
			kind: 'pr',
			label: `#${pr[2]}`,
			number: Number(pr[2]),
			href: owner ? `https://github.com/${owner}/pull/${pr[2]}` : undefined
		};
	}

	const sha = /^(?:commit\s+)?([0-9a-f]{7,40})$/i.exec(text);
	// The daemon keeps a bare id only for a commit the project has, so one with no digit in it is one too.
	if (sha && SHA.test(sha[1])) {
		return {
			kind: 'commit',
			label: sha[1].slice(0, 7),
			sha: sha[1],
			href: repo ? `https://github.com/${repo}/commit/${sha[1]}` : undefined
		};
	}

	const verified = /^(verified|report|decision):\s*(.+)$/i.exec(text);
	if (verified) {
		const tag = verified[1].toLowerCase() as 'verified' | 'report' | 'decision';
		const detail = verified[2].trim();
		if (detail) {
			return { kind: 'verified', tag, label: VERIFIED_TAG_LABELS[tag], detail };
		}
	}

	return parseFile(text) ?? { kind: 'text', label: text };
}

/** One commit as the machine answers it: `GET git/commits/{sha}` (docs/interfaces/workspace-goals.md). */
export interface CommitProof {
	sha: string;
	subject: string;
	author_time?: string;
	files: { path: string; additions: number; deletions: number; binary?: boolean }[];
	additions: number;
	deletions: number;
	/** The unified diff without the message. */
	patch: string;
	/** The patch or the file list was cut. */
	truncated?: boolean;
}

export interface PatchLine {
	kind: 'file' | 'hunk' | 'add' | 'del' | 'context' | 'meta';
	text: string;
}

/** A unified patch as lines to draw: file heads, hunk heads, added, removed and context lines. */
export function patchLines(patch: string, max = 4000): { lines: PatchLine[]; cut: boolean } {
	const raw = patch.replace(/\r\n/g, '\n').split('\n');
	if (raw[raw.length - 1] === '') raw.pop();
	const lines: PatchLine[] = [];
	for (const text of raw.slice(0, max)) {
		let kind: PatchLine['kind'] = 'context';
		if (text.startsWith('diff --git ')) {
			const m = / b\/(.+)$/.exec(text);
			lines.push({ kind: 'file', text: m ? m[1] : text.slice(11) });
			continue;
		}
		if (text.startsWith('@@')) kind = 'hunk';
		else if (/^(index |--- |\+\+\+ |new file|deleted file|similarity|rename |old mode|new mode|Binary files|\\ No newline)/.test(text)) kind = 'meta';
		else if (text.startsWith('+')) kind = 'add';
		else if (text.startsWith('-')) kind = 'del';
		// The file's head already names it; its plumbing lines add nothing a person reads.
		if (kind === 'meta' && !text.startsWith('Binary files') && !text.startsWith('rename ')) continue;
		lines.push({ kind, text });
	}
	return { lines, cut: raw.length > max };
}

/** A proof that opens outside the app. */
export function proofOpensOutside(proof: Proof): boolean {
	return proof.kind === 'url' || proof.kind === 'pr' || (proof.kind === 'commit' && !!proof.href);
}

// ---------------------------------------------------------------------------
// What the person can open

export interface GoalOpen {
	kind: 'page' | 'link' | 'pr';
	label: string;
	href: string;
}

const LOCAL_HOST = /^(?:localhost|127\.0\.0\.1|\[::1\])$/i;

/**
 * What a goal has to open, for its page's head: what the lead named, in its
 * order, then the newest pull requests its done steps carry as proof. Nothing
 * here is worked out from ports or commits.
 */
export function goalOpens(
	goal: Pick<Goal, 'steps' | 'links'>,
	max = 3,
	opts: { repo?: string } = {}
): GoalOpen[] {
	const out: GoalOpen[] = [];
	const add = (item: GoalOpen) => {
		if (out.length < max && !out.some((o) => o.href === item.href)) out.push(item);
	};
	for (const l of goal.links ?? []) {
		const label = l.label?.trim();
		let u: URL;
		try {
			u = new URL(l.url);
		} catch {
			continue;
		}
		if (!label || !/^https?:$/.test(u.protocol)) continue;
		const pr = parseProof(l.url).kind === 'pr';
		add({ kind: pr ? 'pr' : LOCAL_HOST.test(u.hostname) && u.port ? 'page' : 'link', label, href: l.url });
	}
	const prs = goal.steps.flatMap((s) => {
		const proof = s.state === 'done' && s.proof ? parseProof(s.proof, opts.repo ? { repo: opts.repo } : undefined) : undefined;
		return proof?.kind === 'pr' && proof.href ? [{ kind: 'pr' as const, label: `Pull request ${proof.label}`, href: proof.href }] : [];
	});
	for (const pr of prs.slice(-max)) add(pr);
	return out;
}

/**
 * The one name for the agent that leads a goal, wherever the person reads of
 * it: they picked Claude, so it is Claude (DECISIONS I-2657). "Lead" is a role,
 * and stands only where the person gives roles out.
 */
export function leadName(lead: Pick<ThreadSummary, 'agent'> | undefined, opts: { start?: boolean } = {}): string {
	return lead ? agentName(lead.agent) : opts.start ? 'The agent' : 'the agent';
}

/** A step the lead marked done after the person last looked. */
export function isNewlyDone(step: Pick<GoalStep, 'state' | 'changed_at'>, seenAt: string | undefined): boolean {
	return step.state === 'done' && isNewDecision({ at: step.changed_at }, seenAt);
}

// ---------------------------------------------------------------------------
// Decisions

type SeenDecision = Pick<GoalDecision, 'at'> & { by?: string };

/** A decision the lead made after the person last looked. The person's own answers are never news to them. */
export function isNewDecision(d: SeenDecision, seenAt: string | undefined): boolean {
	if (!seenAt || d.by === 'you') return false;
	const seen = Date.parse(seenAt);
	const at = Date.parse(d.at);
	return Number.isFinite(seen) && Number.isFinite(at) && at > seen;
}

/** How many decisions came after the person last looked. Zero on a first look. */
export function newSinceSeen(decisions: readonly SeenDecision[], seenAt: string | undefined): number {
	return decisions.filter((d) => isNewDecision(d, seenAt)).length;
}

export interface DecisionWindow<T> {
	shown: T[];
	/** How many of `shown` are new since the person looked (`isNewDecision` says which). */
	fresh: number;
	/** Decisions not shown yet. */
	more: number;
}

/**
 * The newest decisions first: every new one (up to `cap`) and at least
 * `first` in all, then `step` more for each time the person asks.
 */
export function decisionWindow<T extends SeenDecision>(
	decisions: readonly T[],
	seenAt: string | undefined,
	opts: { first?: number; step?: number; cap?: number; pages?: number } = {}
): DecisionWindow<T> {
	const first = opts.first ?? 5;
	const step = opts.step ?? 50;
	const cap = opts.cap ?? 20;
	const sorted = [...decisions].sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
	// Every new one is in view: the window reaches down to the oldest of them, up to the cap.
	let reach = 0;
	sorted.forEach((d, i) => {
		if (isNewDecision(d, seenAt)) reach = i + 1;
	});
	const base = Math.max(first, Math.min(reach, cap));
	const count = Math.min(sorted.length, base + step * Math.max(0, opts.pages ?? 0));
	const shown = sorted.slice(0, count);
	return { shown, fresh: newSinceSeen(shown, seenAt), more: sorted.length - count };
}

// When the person last looked at each goal. Kept in this browser only.
const SEEN_KEY = 'repose.ws.goalSeen.v1';
const SEEN_CAP = 200;

function seenId(goal: Pick<Goal, 'machine' | 'lead_thread_id'>): string {
	return `${goal.machine}/${goal.lead_thread_id}`;
}

function readSeenMap(storage: Pick<Storage, 'getItem'> | undefined): Record<string, string> {
	try {
		const parsed: unknown = JSON.parse(storage?.getItem(SEEN_KEY) ?? '{}');
		if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
		const out: Record<string, string> = {};
		for (const [k, v] of Object.entries(parsed)) if (typeof v === 'string') out[k] = v;
		return out;
	} catch {
		return {};
	}
}

export function readGoalSeen(storage: Pick<Storage, 'getItem'> | undefined, goal: Pick<Goal, 'machine' | 'lead_thread_id'>): string | undefined {
	return readSeenMap(storage)[seenId(goal)];
}

export function writeGoalSeen(
	storage: Pick<Storage, 'getItem' | 'setItem'> | undefined,
	goal: Pick<Goal, 'machine' | 'lead_thread_id'>,
	at: string
): void {
	if (!storage) return;
	const map = readSeenMap(storage);
	map[seenId(goal)] = at;
	// Removed goals leave their entry behind; the oldest go first.
	const entries = Object.entries(map).sort((a, b) => Date.parse(b[1]) - Date.parse(a[1])).slice(0, SEEN_CAP);
	try {
		storage.setItem(SEEN_KEY, JSON.stringify(Object.fromEntries(entries)));
	} catch {
		// A full or closed store: the divider shows again next time.
	}
}

// ---------------------------------------------------------------------------
// Accounts and the reserve

export const RESERVE_CHOICES = [0, 10, 20, 30] as const;
export type ReserveChoice = (typeof RESERVE_CHOICES)[number];

/** An absent or unknown value reads as off. */
export function normalizeReserve(raw: number | undefined | null): ReserveChoice {
	return RESERVE_CHOICES.find((c) => c === raw) ?? 0;
}

export function reserveLabel(choice: ReserveChoice): string {
	return choice === 0 ? 'Off' : `${choice}%`;
}

/** Each agent the goals' threads run on, once, with the model of its first thread. */
export function goalAgents(
	goals: readonly Pick<Goal, 'machine' | 'thread_ids' | 'lead_thread_id'>[],
	threads: readonly Pick<ThreadSummary, 'id' | 'machine' | 'agent' | 'model'>[]
): { agent: AgentKind; model: string }[] {
	const out: { agent: AgentKind; model: string }[] = [];
	const seen = new Set<AgentKind>();
	for (const goal of goals) {
		for (const t of goalThreads(goal, threads)) {
			if (seen.has(t.agent)) continue;
			seen.add(t.agent);
			out.push({ agent: t.agent, model: t.model });
		}
	}
	return out;
}

// ---------------------------------------------------------------------------
// Short text the lead or the person wrote

/** One run of a sentence: plain text, `code`, or a web link. */
export type InlinePart = { kind: 'text'; text: string } | { kind: 'code'; text: string } | { kind: 'link'; text: string; href: string };

const INLINE = /`([^`\n]+)`|\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)|(https?:\/\/[^\s<>`]+)/g;

/**
 * Splits a sentence into text, inline code and links, as GitHub would read
 * them: `code`, [label](https://...) and a bare https address, whose closing
 * punctuation stays with the sentence. Only http and https make a link.
 */
export function inlineParts(text: string): InlinePart[] {
	const out: InlinePart[] = [];
	const push = (t: string) => {
		if (!t) return;
		const last = out[out.length - 1];
		if (last?.kind === 'text') last.text += t;
		else out.push({ kind: 'text', text: t });
	};
	let at = 0;
	for (const m of text.matchAll(INLINE)) {
		const start = m.index ?? 0;
		push(text.slice(at, start));
		at = start + m[0].length;
		if (m[1] !== undefined) {
			out.push({ kind: 'code', text: m[1] });
		} else if (m[3] !== undefined) {
			out.push({ kind: 'link', text: m[2], href: m[3] });
		} else {
			let href = m[4];
			let tail = '';
			// "…/pull/402." ends the sentence, not the address; "(see https://x.y/z)" closes the bracket.
			for (;;) {
				const last = href[href.length - 1];
				if (/[.,;:!?'"]/.test(last) || (last === ')' && !href.includes('('))) {
					tail = last + tail;
					href = href.slice(0, -1);
				} else break;
			}
			let label = href;
			try {
				const proof = parseProof(href);
				label = proof.kind === 'text' ? href : proof.kind === 'pr' || proof.kind === 'commit' ? proof.label : trimUrlLabel(new URL(href));
				out.push({ kind: 'link', text: label, href });
			} catch {
				push(href);
			}
			push(tail);
		}
	}
	push(text.slice(at));
	return out;
}
