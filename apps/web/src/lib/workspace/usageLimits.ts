// What the Workspace says about the usage limits of the account behind an
// agent (docs/interfaces/workspace-usage-limits.md, DECISIONS I-2647, I-2648).
// The turn's card, the queue, the composer, the picker, the rail and the phone
// inbox all read from here. Nothing here reads the agent's own sentence, and
// nothing infers a limit from a percentage.
import type {
	AccountUsage,
	AgentKind,
	ThreadSummary,
	Turn,
	UsageHold,
	UsageLimit,
	UsageWindow,
	UsageWindowName
} from './types';

/** A window this full is said beside the composer; below it, only in the picker. */
export const USAGE_NEAR_PERCENT = 80;

interface ClockOpts {
	locale?: string;
	timeZone?: string;
}

/**
 * One word per agent, wherever a limit is spoken of: the plan's name, as the
 * picker spells it. Known here, so nothing waits for a list to load.
 */
const AGENT_NAMES: Record<AgentKind, string> = {
	claude: 'Claude',
	codex: 'Codex',
	agy: 'Antigravity',
	gemini: 'Gemini',
	opencode: 'opencode',
	pi: 'pi'
};

export function agentName(kind: AgentKind | undefined): string {
	return (kind && AGENT_NAMES[kind]) || kind || 'Claude';
}

/** The daemon's note on the turn that goes on after a limit. Its `prompt` holds only the person's own words. */
export const CONTINUED_NOTE = 'Continued after a usage limit';

export function isContinuedTurn(turn: Pick<Turn, 'system_note'> | undefined): boolean {
	return (turn?.system_note ?? '').trim() === CONTINUED_NOTE;
}

/**
 * The one time a hold is spoken of. The daemon continues a little after the
 * reset (`continues_at` is `resets_at` plus some seconds); the card, the rows
 * and the picker all say the reset, so no two places differ by a minute.
 */
export function holdTime(hold: Pick<UsageHold, 'continues_at' | 'resets_at'>): string | undefined {
	const goes = parseMs(hold.continues_at);
	const resets = parseMs(hold.resets_at);
	if (goes === undefined) return undefined;
	return resets !== undefined && goes >= resets && goes - resets <= 120_000 ? hold.resets_at : hold.continues_at;
}

/** The limit that ended this turn, or undefined (an older daemon sends none). */
export function turnLimit(turn: Pick<Turn, 'error_code' | 'limit'> | undefined): UsageLimit | undefined {
	if (!turn || turn.error_code !== 'usage_limit') return undefined;
	const l = turn.limit;
	return l && typeof l === 'object' && typeof l.window === 'string' ? l : undefined;
}

/** The hold on a thread, or undefined (an older daemon sends none). */
export function threadHold(thread: Pick<ThreadSummary, 'hold'> | null | undefined): UsageHold | undefined {
	const h = thread?.hold;
	return h && typeof h === 'object' && typeof h.window === 'string' ? h : undefined;
}

/** "5-hour limit", inside a sentence. */
export function limitWindowLabel(window: UsageWindowName | string, model?: string): string {
	switch (window) {
		case 'five_hour':
			return '5-hour limit';
		case 'weekly':
			return 'weekly limit';
		case 'model':
			return model ? `${model} limit` : 'limit for this model';
		case 'credits':
			return 'credits';
		default:
			return 'usage limit';
	}
}

function capital(s: string): string {
	return s.charAt(0).toUpperCase() + s.slice(1);
}

function parseMs(iso: string | undefined): number | undefined {
	if (!iso) return undefined;
	const ms = Date.parse(iso);
	return Number.isFinite(ms) ? ms : undefined;
}

/** True once the reset time has passed. A limit with no time is never known to be over. */
export function limitIsOver(resetsAt: string | undefined, nowMs: number): boolean {
	const ms = parseMs(resetsAt);
	return ms !== undefined && ms <= nowMs;
}

/** The calendar day of an instant in a time zone, as a day count. */
function dayNumber(ms: number, timeZone: string | undefined): number {
	const parts = new Intl.DateTimeFormat('en-CA', {
		year: 'numeric',
		month: '2-digit',
		day: '2-digit',
		timeZone
	}).formatToParts(ms);
	const n = (type: string) => Number(parts.find((p) => p.type === type)?.value);
	return Math.round(Date.UTC(n('year'), n('month') - 1, n('day')) / 86_400_000);
}

/** Calendar days from now to a time, in the reader's time zone. A clock change moves nothing. */
export function daysUntil(iso: string | undefined, nowMs: number, timeZone?: string): number | undefined {
	const ms = parseMs(iso);
	return ms === undefined ? undefined : dayNumber(ms, timeZone) - dayNumber(nowMs, timeZone);
}

function clockTime(ms: number, opts: ClockOpts): string {
	return new Intl.DateTimeFormat(opts.locale, { hour: 'numeric', minute: '2-digit', timeZone: opts.timeZone }).format(ms);
}

/**
 * A time as the person reads a clock: "4:00 AM" today, "tomorrow at 4:00 AM",
 * "Tuesday at 4:00 AM" this week, a date after that, in their own time zone
 * and locale. Empty when there is no time.
 */
export function formatLimitReset(resetsAt: string | undefined, nowMs: number, opts: ClockOpts = {}): string {
	const ms = parseMs(resetsAt);
	if (ms === undefined) return '';
	const { locale, timeZone } = opts;
	const at = clockTime(ms, opts);
	const days = dayNumber(ms, timeZone) - dayNumber(nowMs, timeZone);
	if (days === 0) return at;
	if (days === 1) return `tomorrow at ${at}`;
	if (days === -1) return `yesterday at ${at}`;
	const date = new Intl.DateTimeFormat(
		locale,
		days > 1 && days < 7 ? { weekday: 'long', timeZone } : { month: 'short', day: 'numeric', timeZone }
	).format(ms);
	return `${date} at ${at}`;
}

/** The same time for a narrow slot: the hour today, the day after that. */
export function formatLimitResetShort(resetsAt: string | undefined, nowMs: number, opts: ClockOpts = {}): string {
	const ms = parseMs(resetsAt);
	if (ms === undefined) return '';
	const { locale, timeZone } = opts;
	const days = dayNumber(ms, timeZone) - dayNumber(nowMs, timeZone);
	if (days === 0) return clockTime(ms, opts);
	return new Intl.DateTimeFormat(
		locale,
		days > 0 && days < 7 ? { weekday: 'short', timeZone } : { month: 'short', day: 'numeric', timeZone }
	).format(ms);
}

/**
 * The time inside a sentence: "at 4:00 AM" today, "tomorrow at 4:00 AM",
 * "Friday at 4:00 AM", "on Dec 31 at 4:00 AM". The day count decides the
 * word before it, never how the locale happens to start a date.
 */
function when(resetsAt: string | undefined, nowMs: number, opts: ClockOpts = {}): string {
	const text = formatLimitReset(resetsAt, nowMs, opts);
	const days = daysUntil(resetsAt, nowMs, opts.timeZone);
	if (!text || days === undefined) return '';
	if (days === 0) return `at ${text}`;
	return Math.abs(days) === 1 || (days > 1 && days < 7) ? text : `on ${text}`;
}

/** agy counts its model families apart, as its own /usage does. */
function agyFamily(model: string): string {
	const low = model.toLowerCase();
	return low.includes('claude') || low.includes('gpt') ? 'claude_gpt' : 'gemini';
}

/**
 * The account a model draws on, as the daemon's `limitAccount`: agy's model
 * family, the provider in an opencode or pi model's name, '' for an agent
 * with one account. Undefined when the model is not known.
 */
export function accountScope(agent: AgentKind | undefined, model: string | undefined): string | undefined {
	if (agent !== 'agy' && agent !== 'opencode' && agent !== 'pi') return '';
	if (!model) return undefined;
	return agent === 'agy' ? agyFamily(model) : model.split('/')[0];
}

/** A scope in words its users know: agy's own names for its families, a provider's as it is spelled. */
function scopeName(agent: AgentKind | undefined, scope: string | undefined): string {
	if (!scope) return '';
	if (agent === 'agy') return scope === 'claude_gpt' ? 'Claude and GPT' : scope === 'gemini' ? 'Gemini' : scope;
	return scope;
}

/** True when a model's own window counts for this model. One that names no model is taken to. */
export function modelWindowCovers(named: string | undefined, model: string | undefined): boolean {
	return !named || !model || model.toLowerCase().includes(named.toLowerCase());
}

/**
 * Whether a limit refuses this agent and model, as the daemon decides it
 * (`covers` in usage_holds.go): the same agent; for one model's limit, that
 * model; for the rest the same account, which for agy is the model's family
 * and for opencode and pi its provider. A Gemini limit in Antigravity does
 * not stop its Claude models.
 */
export function limitCovers(
	limit: Pick<UsageHold, 'agent' | 'window' | 'model' | 'on_model'> & { provider?: string },
	agent: AgentKind,
	model: string | undefined
): boolean {
	if (limit.agent !== agent) return false;
	const on = limit.on_model;
	if (limit.window === 'model') {
		if (limit.model && model && modelWindowCovers(limit.model, model)) return true;
		if (on && model) return on === model;
		if (limit.model && model) return false;
	}
	const scope = limit.provider ?? accountScope(agent, on);
	const mine = accountScope(agent, model);
	return !scope || mine === undefined || scope === mine;
}

/** The limit that refuses this agent and model now, from what the accounts last said. */
export function limitFor(
	accounts: readonly AccountUsage[],
	agent: AgentKind | undefined,
	model: string | undefined,
	nowMs: number
): UsageLimit | undefined {
	if (!agent) return undefined;
	for (const acc of accounts) {
		const l = acc.limit;
		if (!l || limitIsOver(l.resets_at, nowMs)) continue;
		if (limitCovers({ ...l, agent: acc.agent, provider: acc.provider }, agent, model)) return l;
	}
	return undefined;
}

/** The last turn a limit ended, past any `!` shell commands run since, as the daemon's `limitedTurn`. */
export function limitedTurnIndex(turns: readonly Pick<Turn, 'error_code' | 'limit' | 'system_note'>[]): number {
	for (let i = turns.length - 1; i >= 0; i--) {
		if (turnLimit(turns[i])) return i;
		if ((turns[i].system_note ?? '').trim() !== 'Shell command') break;
	}
	return -1;
}

// ---------- A held thread ----------

export type HoldState =
	/** The daemon continues the thread at a time. */
	| 'continues'
	/** A known reset, and the thread waits for the person. */
	| 'waits'
	/** The reset time passed and nobody has confirmed the limit went. */
	| 'due'
	/** The agent gave no reset time. */
	| 'unknown'
	/** Paid usage is spent: no clock lifts it. */
	| 'credits'
	/** The daemon saw the limit go. */
	| 'lifted'
	/** The person moved the thread to another agent; it has not gone on yet. */
	| 'moved'
	/** An older daemon: the last turn carries a limit and the thread no hold. */
	| 'legacy'
	| 'legacy_over';

export type HoldActionId =
	/** POST continue, on the thread's own agent. */
	| 'continue'
	/** POST continue with `agent`. */
	| 'continue_with'
	/** PATCH continue_after_limit true. */
	| 'continue_then'
	/** PATCH continue_after_limit false. */
	| 'wait_for_me'
	/** An older daemon: run the turn again. */
	| 'rerun'
	/** An older daemon: open the model picker. */
	| 'switch';

export interface HoldAction {
	id: HoldActionId;
	label: string;
	agent?: AgentKind;
	primary?: boolean;
}

export interface HoldView {
	state: HoldState;
	/** What happened and what comes next, one or two short sentences. */
	say: string;
	/** Shown as buttons, at most two. */
	inline: HoldAction[];
	/** The rest, behind one menu. */
	menu: HoldAction[];
}

export interface AgentChoice {
	kind: AgentKind;
	label: string;
}

export interface HoldViewInput {
	/** The thread's hold, or undefined from an older daemon. */
	hold?: UsageHold;
	/** The last turn's limit: all an older daemon sends. */
	turnLimit?: UsageLimit;
	/** The agent and model the thread runs on now. */
	threadAgent: AgentKind;
	threadModel?: string;
	/** Defaults to the one-word names. */
	agentLabel?: (kind: AgentKind) => string;
	/** Other agents that can take the thread now, best first. */
	others?: AgentChoice[];
	/** A stopped machine continues nothing until the person starts it. */
	machineStopped?: boolean;
	nowMs: number;
	clock?: ClockOpts;
}

/** "Gemini weekly limit": the family or provider a limit belongs to goes before its name. A model's limit names the model. */
function scopedLimitLabel(limit: Pick<UsageLimit, 'agent' | 'window' | 'model'>, scope: string | undefined): string {
	const name = limitWindowLabel(limit.window, limit.model);
	const who = limit.window === 'model' ? '' : scopeName(limit.agent, scope);
	return who ? `${who} ${name}` : name;
}

function limitSentence(limit: UsageLimit & { on_model?: string }, agentLabel: string): string {
	const scope = accountScope(limit.agent, limit.on_model);
	if (limit.window === 'credits') {
		const who = scopeName(limit.agent, scope);
		return `You spent your ${who ? `${agentLabel} ${who}` : agentLabel} credits.`;
	}
	return `You reached ${agentLabel}'s ${scopedLimitLabel(limit, scope)}.`;
}

/** What the card on a turn that a limit ended says and offers. */
export function holdView(input: HoldViewInput): HoldView | undefined {
	const { hold, threadAgent, nowMs, clock } = input;
	const agentLabel = input.agentLabel ?? agentName;
	const limit = hold ?? input.turnLimit;
	if (!limit) return undefined;
	const limited = agentLabel(limit.agent ?? threadAgent);
	const own = agentLabel(threadAgent);
	const reached = limitSentence(limit, limited);
	const reset = when(limit.resets_at, nowMs, clock);

	if (!hold) {
		if (limitIsOver(limit.resets_at, nowMs)) {
			return {
				state: 'legacy_over',
				say: `${reached} You can try again now.`,
				inline: [{ id: 'rerun', label: 'Rerun', primary: true }],
				menu: []
			};
		}
		return {
			state: 'legacy',
			say: reset ? `${reached} You can continue ${reset}.` : reached,
			inline: [
				{ id: 'switch', label: 'Switch model' },
				{ id: 'rerun', label: 'Rerun', primary: true }
			],
			menu: []
		};
	}

	if (input.machineStopped) {
		return { state: stateOf(hold, threadAgent, input.threadModel, nowMs), say: `${reached} Start this machine to continue.`, inline: [], menu: [] };
	}

	const state = stateOf(hold, threadAgent, input.threadModel, nowMs);
	const others = (input.others ?? []).filter((a) => a.kind !== limit.agent && a.kind !== threadAgent);
	const withOther = (a: AgentChoice, primary = false): HoldAction => ({
		id: 'continue_with',
		agent: a.kind,
		label: `Continue with ${a.label}`,
		primary: primary || undefined
	});
	const first = others[0];
	const rest = others.slice(1).map((a) => withOther(a));
	const tryNow: HoldAction = { id: 'continue', label: `Try ${limited} now` };

	switch (state) {
		case 'moved':
			return {
				state,
				say: reached,
				inline: [{ id: 'continue', label: `Continue with ${own}`, primary: true }],
				menu: others.map((a) => withOther(a))
			};
		case 'lifted':
			return {
				state,
				say: `You can use ${limited} again.`,
				inline: [{ id: 'continue', label: 'Continue', primary: true }],
				menu: []
			};
		case 'continues': {
			// A lifted limit with a time set starts within seconds, whatever the time says.
			const due = hold.lifted || limitIsOver(hold.continues_at, nowMs);
			return {
				state,
				say: `${reached} ${own} continues ${due ? 'in a moment' : when(holdTime(hold), nowMs, clock)}.`,
				inline: first ? [withOther(first)] : [],
				menu: [...rest, tryNow, { id: 'wait_for_me', label: 'Wait for me' }]
			};
		}
		case 'waits':
			return {
				state,
				// The time is on the button: it says what a press does.
				say: reached,
				inline: [
					...(first ? [withOther(first)] : []),
					{ id: 'continue_then', label: `Continue ${reset}`, primary: true }
				],
				menu: [...rest, tryNow]
			};
		case 'due': {
			return {
				state,
				say: `${reached} You can try again now.`,
				inline: [
					...(first ? [withOther(first)] : []),
					{ id: 'continue', label: 'Continue', primary: true }
				],
				menu: rest
			};
		}
		case 'credits':
			return {
				state,
				say: `${reached} Add credits to continue with ${limited}.`,
				inline: first ? [withOther(first, true), tryNow] : [tryNow],
				menu: rest
			};
		default:
			return {
				state: 'unknown',
				say: `${reached} ${limited} did not say when you can continue.`,
				inline: first ? [withOther(first, true), tryNow] : [{ ...tryNow, primary: true }],
				menu: rest
			};
	}
}

function stateOf(hold: UsageHold, threadAgent: AgentKind, threadModel: string | undefined, nowMs: number): HoldState {
	if (!limitCovers(hold, threadAgent, threadModel)) return 'moved';
	if (hold.continues_at) return 'continues';
	if (hold.lifted) return 'lifted';
	if (hold.window === 'credits') return 'credits';
	if (!parseMs(hold.resets_at)) return 'unknown';
	return limitIsOver(hold.resets_at, nowMs) ? 'due' : 'waits';
}

/**
 * True while a message to the thread waits in its queue: the limit is known
 * to hold (the daemon continues it at a time, or its reset is ahead). `steer`
 * tries now all the same.
 */
export function holdQueues(thread: Pick<ThreadSummary, 'hold' | 'status'> | null | undefined, nowMs: number): boolean {
	const hold = threadHold(thread);
	if (!hold || thread?.status === 'working') return false;
	if (hold.continues_at) return true;
	return !hold.lifted && parseMs(hold.resets_at) !== undefined && !limitIsOver(hold.resets_at, nowMs);
}

/** True when the held thread goes on without the person. */
export function holdGoesItself(thread: Pick<ThreadSummary, 'hold' | 'status'> | null | undefined): boolean {
	return Boolean(threadHold(thread)?.continues_at) && thread?.status !== 'working';
}

/** The agents that can take a held thread now: installed, logged in, and not at a limit on their default model. */
export function readyAgents(
	agents: readonly { kind: AgentKind; label: string; installed: boolean; default_model?: string }[],
	loggedOut: (kind: AgentKind) => boolean,
	accounts: readonly AccountUsage[],
	nowMs: number
): AgentChoice[] {
	return agents
		.filter((a) => a.installed && !loggedOut(a.kind) && !limitFor(accounts, a.kind, a.default_model, nowMs))
		.map((a) => ({ kind: a.kind, label: a.label }));
}

// ---------- The rail and the phone inbox ----------

export interface HeldRow {
	/** For a narrow slot beside the title: the time it goes on, or one word. */
	short: string;
	/** One line under the title, and the row's accessible status. */
	line: string;
	/** The thread waits for the person; one that goes on by itself needs only its time. */
	needsPerson: boolean;
}

/** How a row says that its thread is held. Undefined when no hold is on the summary. */
export function heldRow(
	thread: Pick<ThreadSummary, 'hold' | 'status' | 'agent' | 'model'> & Pick<Partial<ThreadSummary>, 'goal_hold'>,
	nowMs: number,
	opts: { clock?: ClockOpts; machineStopped?: boolean } = {}
): HeldRow | undefined {
	const hold = threadHold(thread);
	if (thread.status === 'working') return undefined;
	// A limit that refused the work says more than a goal's own gate, so it goes first.
	if (!hold) return goalHeldRow(thread.goal_hold);
	const { clock } = opts;
	// A row has no room for a model's name; the card gives it.
	const name = hold.window === 'model' ? 'Model limit' : capital(limitWindowLabel(hold.window));
	// A stopped machine continues nothing until the person starts it: no time is promised.
	if (opts.machineStopped) return { short: 'Limit', line: `${name}, start the machine to continue`, needsPerson: true };
	const state = stateOf(hold, thread.agent, thread.model, nowMs);
	if (state === 'continues') {
		// Many threads can wait on one account: each row says only when it goes on.
		if (hold.lifted || limitIsOver(hold.continues_at, nowMs)) {
			return { short: 'Soon', line: 'Continues in a moment', needsPerson: false };
		}
		return {
			short: formatLimitResetShort(holdTime(hold), nowMs, clock),
			line: `Continues ${when(holdTime(hold), nowMs, clock)}`,
			needsPerson: false
		};
	}
	if (state === 'lifted' || state === 'due') {
		return { short: 'Ready', line: `${name} lifted, ready to continue`, needsPerson: true };
	}
	if (state === 'credits') return { short: 'Credits', line: 'Credits spent, waiting for you', needsPerson: true };
	if (state === 'waits') {
		return {
			short: 'Limit',
			line: `${name} until ${formatLimitReset(hold.resets_at, nowMs, clock)}, waiting for you`,
			needsPerson: true
		};
	}
	return { short: 'Limit', line: `${name}, waiting for you`, needsPerson: true };
}

/**
 * A thread in a goal whose next turn waits at one of the goal's gates
 * (docs/interfaces/workspace-goals.md). Nothing refused the work, and it
 * goes on by itself when the gate opens, so the row carries no mark.
 */
export function goalHeldRow(goalHold: ThreadSummary['goal_hold']): HeldRow | undefined {
	if (goalHold === 'paused') {
		return { short: 'Paused', line: 'Paused with its goal', needsPerson: false };
	}
	if (goalHold === 'reserve') {
		return { short: 'Held', line: 'Held, because you keep part of this limit for yourself', needsPerson: false };
	}
	return undefined;
}

// ---------- Accounts, before the limit ----------

function liveWindows(windows: UsageWindow[] | undefined, nowMs: number): UsageWindow[] {
	if (!Array.isArray(windows)) return [];
	return windows.filter(
		(w) => w && typeof w.used_percent === 'number' && Number.isFinite(w.used_percent) && !limitIsOver(w.resets_at, nowMs)
	);
}

/** The accounts of one agent. opencode and pi can hold several, one per provider. */
export function accountsOf(accounts: readonly AccountUsage[], agent: AgentKind | undefined): AccountUsage[] {
	return agent ? accounts.filter((a) => a.agent === agent) : [];
}

export type AccountNoteKind =
	/** The account refuses work now. */
	| 'limit'
	/** The plan is used and paid usage carries on. */
	| 'paying'
	/** A window is nearly used. */
	| 'near';

export interface AccountNote {
	kind: AccountNoteKind;
	/** Beside the composer. */
	text: string;
	/** For a phone's narrow bar. */
	short: string;
	/** Names the window and its reset: a dismissed `near` note stays away until the next window. */
	key: string;
}

/**
 * What a person should know about an agent's account before they send: that
 * it refuses work, that work now costs money, or that a window is nearly
 * used. Undefined while there is plenty left or the agent has said nothing.
 */
export function accountNote(
	accounts: readonly AccountUsage[],
	agent: AgentKind | undefined,
	model: string | undefined,
	nowMs: number,
	clock?: ClockOpts
): AccountNote | undefined {
	const agentLabel = agentName(agent);
	const mine = accountScope(agent, model);
	// Only the account this model draws on: another family's or provider's says nothing about it.
	const own = accountsOf(accounts, agent).filter((acc) => !acc.provider || mine === undefined || acc.provider === mine);
	for (const acc of own) {
		const refused = acc.limit;
		if (!refused || limitIsOver(refused.resets_at, nowMs)) continue;
		if (!limitCovers({ ...refused, agent: acc.agent, provider: acc.provider }, acc.agent, model)) continue;
		const who = scopeName(acc.agent, acc.provider);
		if (refused.window === 'credits') {
			return {
				kind: 'limit',
				text: `${who ? `${agentLabel} ${who}` : agentLabel} credits spent`,
				short: 'No credits',
				key: `${agent}:${acc.provider ?? ''}:credits`
			};
		}
		const reset = formatLimitReset(refused.resets_at, nowMs, clock);
		const name = scopedLimitLabel({ ...refused, agent: acc.agent }, acc.provider);
		return {
			kind: 'limit',
			text: reset ? `${agentLabel}'s ${name} lasts until ${reset}` : `${agentLabel} is at its ${name}`,
			short: reset ? `Limit until ${formatLimitResetShort(refused.resets_at, nowMs, clock)}` : 'At limit',
			key: `${agent}:${acc.provider ?? ''}:limit:${refused.window}:${refused.resets_at ?? ''}`
		};
	}
	for (const acc of own) {
		// Another model's window is not this model's.
		const fullest = liveWindows(acc.windows, nowMs)
			.filter((w) => w.window !== 'model' || modelWindowCovers(w.model, model))
			.sort((a, b) => b.used_percent - a.used_percent)[0];
		if (!fullest) continue;
		if (acc.extra && fullest.used_percent >= 100) {
			return { kind: 'paying', text: 'You pay for extra usage now', short: 'Extra usage', key: `${agent}:paying` };
		}
		if (fullest.used_percent >= USAGE_NEAR_PERCENT && fullest.used_percent < 100) {
			const pct = `${Math.round(fullest.used_percent)}%`;
			return {
				kind: 'near',
				text: `${pct} of the ${scopedLimitLabel({ ...fullest, agent: acc.agent }, acc.provider)} used`,
				// A bare figure reads as used or as left: the word settles it.
				short: `${pct} used`,
				key: `${agent}:${acc.provider ?? ''}:${fullest.window}:${fullest.model ?? ''}:${fullest.resets_at ?? ''}`
			};
		}
	}
	return undefined;
}

export type UsageMeterState =
	/** Room left: said quietly. */
	| 'plenty'
	/** Nearly used. */
	| 'near'
	/** The plan is used and paid usage carries on. */
	| 'paying'
	/** The account refuses work on this window. */
	| 'stopped';

/** One window of an account, always as how much of it is used. */
export interface UsageMeter {
	key: string;
	/** "Weekly", "5-hour", "Fable"; '' for a limit the agent did not name. */
	name: string;
	/** Whole percent used; undefined when the agent gave no figure. */
	percent: number | undefined;
	state: UsageMeterState;
	/** One model's own window (Claude's Fable limit), counted apart from the plan's. */
	own: boolean;
	/** No clock lifts it. */
	credits: boolean;
	/** "4h", "20m", "Sun", "Dec 31": '' when the agent gave no time. */
	resetShort: string;
	/** The exact time in little room: "4:00 AM" today, "Sun 2:00 AM" after. */
	resetExact: string;
	/** "at 4:00 AM", "Sunday at 2:00 AM", as inside a sentence. */
	resetFull: string;
	/** All of it in one sentence, for hover and the accessible name. */
	full: string;
}

/**
 * The windows that count together: an agent's one account, one of
 * Antigravity's two sets of models, or one provider of opencode or pi.
 */
export interface UsageSet {
	key: string;
	/** "Gemini models", "Claude and GPT models", a provider's name; '' for an agent with one account. */
	name: string;
	/** The model in play draws on this set. */
	inPlay: boolean;
	/** Fullest first, the window that refuses work before all. Never empty. */
	meters: UsageMeter[];
}

const WINDOW_SHORT: Record<string, string> = { five_hour: '5-hour', weekly: 'Weekly', other: '', credits: 'Credits' };

/** The time left as few letters: minutes and hours today, the day this week, a date after. */
export function formatResetBrief(resetsAt: string | undefined, nowMs: number, opts: ClockOpts = {}): string {
	const ms = parseMs(resetsAt);
	if (ms === undefined) return '';
	const mins = Math.ceil((ms - nowMs) / 60_000);
	if (mins <= 0) return '';
	if (mins < 60) return `${mins}m`;
	if (mins < 24 * 60) return `${Math.round(mins / 60)}h`;
	return formatLimitResetShort(resetsAt, nowMs, opts);
}

function formatResetExact(resetsAt: string | undefined, nowMs: number, opts: ClockOpts = {}): string {
	const ms = parseMs(resetsAt);
	if (ms === undefined) return '';
	const at = clockTime(ms, opts);
	return daysUntil(resetsAt, nowMs, opts.timeZone) === 0 ? at : `${formatLimitResetShort(resetsAt, nowMs, opts)} ${at}`;
}

/** What a meter says in a model's row: the figure, always as used, and a reset only as long as it has to be. */
export function meterWords(m: UsageMeter): string {
	if (m.state === 'stopped') {
		if (m.credits) return 'Credits spent';
		return `Limit reached${m.resetExact ? `, resets ${m.resetExact}` : ''}`;
	}
	const used = `${m.percent}% used`;
	if (m.state === 'paying') return `${used}, you pay for extra`;
	// The exact time in the open only when it matters.
	if (m.state === 'near') return m.resetExact ? `${used}, resets ${m.resetExact}` : used;
	if (!m.resetShort) return used;
	return `${used}, resets ${/^\d/.test(m.resetShort) ? 'in ' : ''}${m.resetShort}`;
}

/**
 * What one agent's accounts say, a set per account, and nothing of any other
 * agent. A model's own window (Claude's Fable limit) counts only while that
 * model is in play. A window nothing was used of, with no reset, is left out;
 * a set among several that is untouched says so in one meter, since "the
 * other set is free" is what the person needs when one runs out.
 */
export function usageSets(
	accounts: readonly AccountUsage[],
	agent: AgentKind | undefined,
	model: string | undefined,
	nowMs: number,
	clock?: ClockOpts
): UsageSet[] {
	const mine = accountScope(agent, model);
	const sets: UsageSet[] = [];
	for (const acc of accountsOf(accounts, agent)) {
		const who = scopeName(acc.agent, acc.provider);
		const setName = who && acc.agent === 'agy' ? `${who} models` : who;
		const limit = acc.limit && !limitIsOver(acc.limit.resets_at, nowMs) ? acc.limit : undefined;
		const meter = (
			w: { window: string; model?: string; resets_at?: string },
			percent: number | undefined,
			state: UsageMeterState
		): UsageMeter => {
			const name = w.window === 'model' ? w.model || 'Model' : (WINDOW_SHORT[w.window] ?? '');
			const credits = w.window === 'credits';
			const resetFull = when(w.resets_at, nowMs, clock);
			const used = `${percent}% used${state === 'paying' ? ', you pay for usage past it' : ''}`;
			// "Weekly limit: 31% used", "Gemini models, weekly limit: 46% used", "anthropic: limit reached".
			const what = credits ? 'credits' : name ? `${name} limit` : 'limit';
			const said = state !== 'stopped' ? used : `${what} ${credits ? 'spent' : 'reached'}`;
			const lower = (t: string) => t.charAt(0).toLowerCase() + t.slice(1);
			const sentence =
				state === 'stopped' || !name
					? setName
						? `${setName}: ${lower(said)}`
						: capital(state === 'stopped' ? said : `Usage: ${said}`)
					: setName
						? `${setName}, ${lower(what)}: ${said}`
						: `${capital(what)}: ${said}`;
			return {
				key: `${w.window}:${w.model ?? ''}`,
				name,
				percent,
				state,
				own: w.window === 'model',
				credits,
				resetShort: formatResetBrief(w.resets_at, nowMs, clock),
				resetExact: formatResetExact(w.resets_at, nowMs, clock),
				resetFull,
				full: `${sentence}${resetFull && !credits ? `, resets ${resetFull}` : ''}`
			};
		};
		const meters: UsageMeter[] = [];
		const live = liveWindows(acc.windows, nowMs);
		let named = false;
		for (const w of live) {
			if (w.window === 'model' && !modelWindowCovers(w.model, model)) continue;
			const stopped = Boolean(limit && limit.window === w.window && (limit.model ?? '') === (w.model ?? ''));
			named ||= stopped;
			const percent = Math.round(w.used_percent);
			if (!stopped && percent <= 0 && !w.resets_at) continue;
			meters.push(
				meter(w, percent, stopped ? 'stopped' : percent >= 100 ? (acc.extra ? 'paying' : 'near') : percent >= USAGE_NEAR_PERCENT ? 'near' : 'plenty')
			);
		}
		if (limit && !named) meters.push(meter(limit, undefined, 'stopped'));
		if (meters.length === 0 && acc.provider && live.length > 0) meters.push(meter({ window: 'other' }, 0, 'plenty'));
		if (meters.length === 0) continue;
		const rank = (m: UsageMeter) => (m.state === 'stopped' ? 1000 : 0) + (m.percent ?? 0);
		sets.push({
			key: acc.provider ?? '',
			name: setName,
			inPlay: !acc.provider || mine === undefined || acc.provider === mine,
			meters: meters.sort((a, b) => rank(b) - rank(a))
		});
	}
	return sets;
}

/** The figure one model row carries. */
export interface RowFigure {
	meter: UsageMeter;
	/** Every window the row's model draws on, each a sentence, for the tooltip and the accessible name. */
	full: string;
}

/**
 * Which rows of a tab's model list say a figure. Each limit shows once: on
 * the selected model when it draws on that limit, else on the first row that
 * does. Antigravity's two sets are two limits, and so are Claude's plan and
 * its Fable limit. Every other row says nothing.
 */
export function rowFigures(
	accounts: readonly AccountUsage[],
	agent: AgentKind | undefined,
	rows: readonly { key: string; model: string; selected?: boolean }[],
	nowMs: number,
	clock?: ClockOpts
): Record<string, RowFigure> {
	const byLimit: Record<string, { row: string; selected: boolean; figure: RowFigure }> = {};
	for (const row of rows) {
		const set = usageSets(accounts, agent, row.model, nowMs, clock).find((x) => x.inPlay);
		if (!set) continue;
		const limit = [set.key, ...set.meters.filter((m) => m.own).map((m) => m.key)].join('|');
		const held = byLimit[limit];
		if (held && (held.selected || !row.selected)) continue;
		byLimit[limit] = {
			row: row.key,
			selected: Boolean(row.selected),
			figure: { meter: set.meters[0], full: set.meters.map((m) => m.full).join('. ') }
		};
	}
	const out: Record<string, RowFigure> = {};
	for (const pick of Object.values(byLimit)) out[pick.row] = pick.figure;
	return out;
}

/** Minutes since one agent last said a figure; undefined when it has said none. */
export function usageAgeMinutes(accounts: readonly AccountUsage[], agent: AgentKind | undefined, nowMs: number): number | undefined {
	const said = accountsOf(accounts, agent)
		.filter((a) => Array.isArray(a.windows) && a.windows.length > 0)
		.map((a) => parseMs(a.said_at))
		.filter((ms): ms is number => ms !== undefined);
	if (said.length === 0) return undefined;
	return Math.max(0, Math.floor((nowMs - Math.max(...said)) / 60_000));
}

/** "2m", "3h", "2d"; '' under a minute. */
export function formatAgeBrief(mins: number | undefined): string {
	if (!mins || mins < 1) return '';
	if (mins < 60) return `${mins}m`;
	return mins < 24 * 60 ? `${Math.floor(mins / 60)}h` : `${Math.floor(mins / (24 * 60))}d`;
}

/**
 * A limited turn's text with the agent's error line cut: the card stands in
 * its place. The daemon appends that line last, so only the last one goes;
 * an `Error:` the agent quoted earlier stays with all that follows it.
 */
export function withoutLimitError(text: string): string {
	const at = Math.max(text.lastIndexOf('\nError:'), text.startsWith('Error:') ? 0 : -1);
	if (at < 0) return text;
	// A line the agent wrote after its quote is the agent's, not the daemon's.
	if (/\n\s*\n/.test(text.slice(at + 1).trimEnd())) return text;
	return text.slice(0, at).trimEnd();
}

/** The quiet line an older turn keeps: only that the limit was reached. */
export function pastLimitView(limit: UsageLimit): HoldView {
	return { state: 'legacy', say: limitSentence(limit, agentName(limit.agent)), inline: [], menu: [] };
}

const DISMISSED_KEY = 'repose.workspace.usageNotesDismissed';

/** The `near` notes the person closed on this browser, newest last. */
export function readDismissedNotes(storage: Pick<Storage, 'getItem'> | undefined): string[] {
	try {
		const raw = JSON.parse(storage?.getItem(DISMISSED_KEY) ?? '[]');
		return Array.isArray(raw) ? raw.filter((k): k is string => typeof k === 'string') : [];
	} catch {
		return [];
	}
}

/** Remembers a closed note. The list is capped: each window's key is new, and old ones never match again. */
export function dismissNote(storage: Pick<Storage, 'getItem' | 'setItem'> | undefined, key: string): string[] {
	const next = [...readDismissedNotes(storage).filter((k) => k !== key), key].slice(-24);
	try {
		storage?.setItem(DISMISSED_KEY, JSON.stringify(next));
	} catch {
		// A blocked storage: the note stays closed until the page reloads.
	}
	return next;
}
