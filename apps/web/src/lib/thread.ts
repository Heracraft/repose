// The conversation on a project's page (DECISIONS I-1604): the messages
// the owner sent (`GET /projects/:id/says`) and what the agents said
// back (their events), in one list, oldest first. A leaf module, so the
// merge and the words are tested without a page.
import type { AgentSignal, ProjectEvent, Question, Say } from '$lib/api/types';
import { TURN_KINDS } from '$lib/events';

/**
 * The event kinds that are an agent speaking: the end of a turn with its
 * last message (`completed`, the agent's own Stop hook), `repose-notify`
 * (`agent_message`, and `agent_done` with --done), a `repose-ask`
 * question, a permission prompt (`needs_input`) and an agent's error.
 * `agent_prompted` is not one: it is the machine saying a message went
 * in, which the message's own state already says.
 */
export const AGENT_KINDS = [
	'completed',
	'agent_message',
	'agent_done',
	'agent_question',
	'needs_input',
	'error'
] as const;

/** The kinds an agent chose to send: `repose-notify` and `repose-ask`. */
export const SAID_KINDS = ['agent_message', 'agent_done', 'agent_question'] as const;

/**
 * The agents' half of the thread, through `read` (one page of the
 * project's events of the kinds given, newest first). One read of every
 * agent kind, as before. When that page holds turn output from an agent
 * with no terminal, a second read asks for the notices alone: a Workspace
 * thread ends a turn far more often than it sends a notice, and a page of
 * 30 turn ends, which Messages leaves out (withoutUnreachable), would
 * push every notice off it (I-2615). A machine of terminal agents costs
 * one read. The second read is extra: when it fails, the first stands.
 * `notices: false` leaves it out, for a poll while Messages is not the
 * side on screen; the caller keeps the notices it has (keepNotices).
 */
export async function readAgentEvents(
	read: (kinds: readonly string[]) => Promise<ProjectEvent[]>,
	notices = true
): Promise<ProjectEvent[]> {
	const all = await read(AGENT_KINDS);
	if (!notices || !all.some((e) => e.agent_id && TURN_KINDS.includes(e.kind))) return all;
	const said = await read(SAID_KINDS).catch(() => [] as ProjectEvent[]);
	const have = new Set(all.map((e) => e.id));
	return [...all, ...said.filter((e) => !have.has(e.id))];
}

/** `fresh`, with the notices of the last full read that it does not hold. */
export function keepNotices(fresh: ProjectEvent[], had: ProjectEvent[]): ProjectEvent[] {
	const have = new Set(fresh.map((e) => e.id));
	const said: readonly string[] = SAID_KINDS;
	return [...fresh, ...had.filter((e) => said.includes(e.kind) && !have.has(e.id))];
}

/** How many of each half one read asks for. */
export const THREAD_READ = 30;
/** Items drawn before "Earlier messages": the latest 3 (the owner,
 * 2026-11-26, ENG-254). */
export const THREAD_SHOWN = 3;
/** How many more each press of "Earlier messages" draws. */
export const THREAD_MORE = 10;

/** A message's state as the thread shows it: the say's, or `sending`. */
export type SayState = Say['state'] | 'sending';

export type ThreadItem =
	| {
			from: 'you';
			id: string;
			at: string;
			text: string;
			window: string;
			/** The say's state, or `sending` while the POST is out. */
			state: SayState;
			/** The agent with no terminal it went to (I-1784). */
			agentId?: string;
			/** Why a failed one failed (GET /says, I-1784). */
			reason?: string;
			detail?: string;
	  }
	| {
			from: 'agent';
			id: string;
			at: string;
			/** The agent's name, or its window when the event has no agent. */
			who: string;
			window: string;
			kind: string;
			text: string;
			/** The agent with no terminal it came from (I-1784). */
			agentId?: string;
	  };

/**
 * One list from the two reads, oldest first, the newest `cap` of them.
 * An event with no agent and no window is the machine's or the api's
 * own (a stop, a start), not an agent's, and stays out.
 */
export function mergeThread(
	says: Say[],
	events: ProjectEvent[],
	cap = THREAD_READ * 3
): ThreadItem[] {
	const items: ThreadItem[] = [
		...says.map(
			(s): ThreadItem => ({
				from: 'you',
				id: s.id,
				at: s.created_at,
				text: s.text,
				window: s.window,
				state: s.state,
				agentId: s.agent_id,
				reason: s.reason,
				detail: s.detail
			})
		),
		...events
			.filter((e) => (AGENT_KINDS as readonly string[]).includes(e.kind) && (e.agent || e.window))
			.map(
				(e): ThreadItem => ({
					from: 'agent',
					id: e.id,
					at: e.ts,
					who: e.agent || e.window || 'agent',
					window: e.window ?? '',
					kind: e.kind,
					text: e.summary,
					agentId: e.agent_id
				})
			)
	];
	items.sort((a, b) => (a.at < b.at ? -1 : a.at > b.at ? 1 : a.id < b.id ? -1 : 1));
	return items.slice(-cap);
}

/** The line under one of the owner's messages: what became of it. */
export function sayLine(item: { state: SayState; window: string }): string {
	const who = item.window || 'the agent';
	switch (item.state) {
		case 'sending':
			return 'Sending…';
		case 'waiting':
			return `Waiting for ${who} to finish its turn`;
		case 'replaced':
			return 'Replaced by a later message';
		case 'failed':
			return 'Not delivered';
		default:
			return `Delivered to ${who}`;
	}
}

/** The few words an agent's item opens with, by kind; '' for a plain reply. */
export function agentVerb(kind: string): string {
	switch (kind) {
		case 'agent_question':
			return 'asks';
		case 'needs_input':
			return 'needs input';
		case 'agent_done':
			return 'done';
		case 'error':
			return 'error';
		default:
			return '';
	}
}

/**
 * Whether an `agent_question` thread item matches one of the project's
 * still-pending questions. Only open questions link to `#questions` above;
 * answered, dismissed, and expired ones are no longer in WaitingCard.
 */
export function isQuestionOpen(
	item: Extract<ThreadItem, { from: 'agent' }>,
	openQuestions: readonly Question[]
): boolean {
	if (item.kind !== 'agent_question' || openQuestions.length === 0) return false;
	const evText = item.text.trim();
	const itemMs = Date.parse(item.at);
	return openQuestions.some((q) => {
		if (q.state !== 'pending') return false;
		const agentMatches =
			q.agent === item.who ||
			(!!q.window && (q.window === item.window || q.window === item.who));
		if (!agentMatches) return false;
		const qText = q.text.trim();
		const textMatches =
			evText === qText ||
			(qText.length > 0 && evText.endsWith(`\n\n${qText}`)) ||
			(q.grant !== undefined && qText.length > 0 && evText.includes(`\n\n${qText.slice(0, 64)}`)) ||
			(evText.length >= 64 && qText.startsWith(evText));
		if (!textMatches) return false;
		const qMs = Date.parse(q.created_at);
		if (Number.isFinite(itemMs) && Number.isFinite(qMs)) {
			return Math.abs(itemMs - qMs) <= 5_000;
		}
		return true;
	});
}

/**
 * What a message to agent `a` is addressed by (POST /projects/:id/say's
 * `agent`): its window, or for a Claude Code with no terminal, its
 * `agent_id`, since the machine posts to that session's inbox (DECISIONS
 * I-1766) and it has no window name.
 */
export function sayKey(a: AgentSignal): string {
	return !a.window && a.agent_id ? a.agent_id : a.window || a.agent;
}

/**
 * Whether the box can send to `a`: an agent in a terminal, or a Claude
 * Code outside one, through its inbox (I-1766). Any other agent outside
 * a terminal (I-1676) cannot take a message.
 */
export function sayable(a: AgentSignal): boolean {
	// A Claude Code whose hooks gave the machine no inbox socket (`inbox`
	// false, I-1784) cannot take one either, so it is not offered
	// (rv-web P3-3); an api older than that says nothing, and it is.
	return !!a.window || !a.agent_id || (a.agent === 'claude' && a.inbox !== false);
}

/**
 * A machine's agents in the two groups the project page draws (DECISIONS
 * I-2615): `listed` are the ones the page can attach to or message
 * (sayable), `outside` the rest, Workspace threads among them.
 */
export function splitAgents(agents: readonly AgentSignal[] = []): {
	listed: AgentSignal[];
	outside: AgentSignal[];
} {
	const listed: AgentSignal[] = [];
	const outside: AgentSignal[] = [];
	for (const a of agents) (sayable(a) ? listed : outside).push(a);
	return { listed, outside };
}

/**
 * The thread without turn output from an agent the field cannot reach
 * (I-2615): a Workspace thread's turn end, prompt or error names an agent
 * with no terminal that takes messages in Workspace, not here. What an
 * agent chose to tell the owner (`repose-notify`, `repose-ask`) stays for
 * every agent. An item with an `agentId` came from an agent with no
 * terminal (I-1784; its `window` is then the agent's name, as the machine
 * sends it, never a terminal). Such an agent counts as reached while it
 * runs and is sayable, or once the owner has sent it a message from this
 * page.
 */
export function withoutUnreachable(
	items: ThreadItem[],
	agents: readonly AgentSignal[] = []
): ThreadItem[] {
	const reached = new Set<string>();
	for (const a of agents) if (a.agent_id && !a.window && sayable(a)) reached.add(a.agent_id);
	for (const it of items) if (it.from === 'you' && it.agentId) reached.add(it.agentId);
	return items.filter(
		(it) =>
			it.from === 'you' || !it.agentId || !TURN_KINDS.includes(it.kind) || reached.has(it.agentId)
	);
}

/**
 * The agent a message goes to, as sayKey names it: the one the owner
 * picked while it still runs, else the agent that spoke last, else the
 * first running. undefined when no agent runs. The thread names an agent
 * by its window, and a windowless one by its agent's name, so a name
 * goes to the window of that name first.
 */
export function pickWindow(
	agents: AgentSignal[],
	thread: ThreadItem[],
	chosen?: string
): string | undefined {
	const keys = agents.map(sayKey);
	if (keys.length === 0) return undefined;
	if (chosen && keys.includes(chosen)) return chosen;
	const byName = (w: string): string | undefined => {
		const a =
			agents.find((x) => x.window && x.window === w) ??
			agents.find((x) => !x.window && x.agent === w);
		return a && sayKey(a);
	};
	for (let i = thread.length - 1; i >= 0; i--) {
		const it = thread[i];
		// An item from or to an agent with no terminal names it exactly
		// (I-1784), where its name may be another session's too.
		if (it.agentId && keys.includes(it.agentId)) return it.agentId;
		const w = it.from === 'agent' ? it.window || it.who : it.window;
		const k = w ? byName(w) : undefined;
		if (k) return k;
	}
	return keys[0];
}
