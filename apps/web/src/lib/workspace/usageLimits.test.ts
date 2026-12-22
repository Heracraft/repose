// What a person is told about usage limits: states and actions, never the
// sentences (docs/interfaces/workspace-usage-limits.md).
import { describe, expect, it } from 'vitest';
import { resolveThreadDetailLine, resolveThreadStatus } from './sidebarOrg';
import type { AccountUsage, AgentKind, ThreadSummary, UsageHold } from './types';
import {
	accountNote,
	agentName,
	daysUntil,
	dismissNote,
	formatLimitReset,
	heldRow,
	holdGoesItself,
	holdQueues,
	holdTime,
	holdView,
	isContinuedTurn,
	limitCovers,
	limitedTurnIndex,
	limitFor,
	limitIsOver,
	readDismissedNotes,
	readyAgents,
	turnLimit,
	formatAgeBrief,
	meterWords,
	rowFigures,
	usageAgeMinutes,
	usageSets,
	withoutLimitError
} from './usageLimits';

const NOW = Date.parse('2026-12-22T15:00:00Z');
const at = (h: number) => new Date(NOW + h * 3600_000).toISOString();
const NY = { locale: 'en-US', timeZone: 'America/New_York' };

function thread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 't1',
		machine: 'kanali',
		title: 'Thread',
		agent: 'claude',
		model: 'claude-opus-5',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'error',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: new Date(NOW).toISOString(),
		...overrides
	};
}

const hold = (o: Partial<UsageHold> = {}): UsageHold => ({
	agent: 'claude',
	window: 'five_hour',
	resets_at: at(3),
	since: at(-1),
	...o
});

function view(h: UsageHold | undefined, extra: Partial<Parameters<typeof holdView>[0]> = {}) {
	return holdView({ hold: h, threadAgent: 'claude', nowMs: NOW, clock: NY, ...extra })!;
}
const ids = (actions: { id: string; agent?: string }[]) => actions.map((a) => (a.agent ? `${a.id}:${a.agent}` : a.id));
const codex = [{ kind: 'codex' as const, label: 'Codex' }];

describe('a turn a usage limit ended', () => {
	it('is known by its code and limit, never by the text of an older daemon', () => {
		const limit = { agent: 'claude' as const, window: 'five_hour' as const };
		expect(turnLimit({ error_code: 'usage_limit', limit })).toEqual(limit);
		expect(turnLimit({ error_code: 'usage_limit' })).toBeUndefined();
		expect(turnLimit({ error_code: 'not_logged_in', limit })).toBeUndefined();
		expect(turnLimit({})).toBeUndefined();
	});

	it('cuts only the daemon’s last error line, and keeps a log the agent quoted', () => {
		expect(withoutLimitError("I read the callers.\n\nError: You've hit your limit")).toBe('I read the callers.');
		expect(withoutLimitError("Error: You've hit your limit")).toBe('');
		expect(withoutLimitError('No error here')).toBe('No error here');
		const quoted = 'The build log says:\nError: missing semicolon\n\nI fixed line 4 and ran it again.';
		expect(withoutLimitError(quoted)).toBe(quoted);
		expect(withoutLimitError(`${quoted}\n\nError: You've hit your limit`)).toBe(quoted);
	});

	it('reads as over once its time has passed, and never when no time was given', () => {
		expect(limitIsOver(at(-1), NOW)).toBe(true);
		expect(limitIsOver(at(1), NOW)).toBe(false);
		expect(limitIsOver(undefined, NOW)).toBe(false);
		expect(limitIsOver('not a date', NOW)).toBe(false);
	});
});

describe('the time a limit lifts, on the reader’s clock', () => {
	it('counts days in their time zone', () => {
		// 15:00 UTC is 10:00 in New York and 00:00 the next day in Tokyo.
		expect(daysUntil(at(3), NOW, 'America/New_York')).toBe(0);
		expect(daysUntil(at(20), NOW, 'America/New_York')).toBe(1);
		expect(daysUntil(at(-3), NOW, 'Asia/Tokyo')).toBe(-1);
		expect(daysUntil(undefined, NOW)).toBeUndefined();
		expect(formatLimitReset(undefined, NOW, NY)).toBe('');
	});

	it('counts calendar days, so the night the clocks change gets the right day', () => {
		// New York, Saturday 13 March 2027, 23:30 EST. The clocks go forward at 2:00.
		const now = Date.parse('2027-03-14T04:30:00Z');
		// Monday 15 March, 4:00 AM EDT: 27.5 hours on, the day after tomorrow.
		expect(daysUntil('2027-03-15T08:00:00Z', now, 'America/New_York')).toBe(2);
		// Sunday 14 March, 23:45 EDT: 23.25 hours on, and tomorrow.
		expect(daysUntil('2027-03-15T03:45:00Z', now, 'America/New_York')).toBe(1);
	});

	it('puts no "at" before a date, whatever the locale starts a date with', () => {
		const far = hold({ window: 'weekly', resets_at: at(24 * 9) });
		for (const locale of ['en-US', 'en-GB']) {
			const say = view(far, { clock: { locale, timeZone: 'America/New_York' } }).say;
			expect(say).not.toMatch(/continue at \d+ \w+|continue at [A-Z]/);
		}
	});
});

describe('the card of a held thread', () => {
	it('offers no primary action while the thread goes on by itself', () => {
		const v = view(hold({ continues_at: at(3) }), { others: codex });
		expect(v.state).toBe('continues');
		expect(v.inline.some((a) => a.primary)).toBe(false);
		expect(ids(v.inline)).toEqual(['continue_with:codex']);
		expect(ids(v.menu)).toEqual(['continue', 'wait_for_me']);
	});

	it('keeps saying it continues once the time has passed, until the daemon starts it', () => {
		expect(view(hold({ continues_at: at(-0.01), resets_at: at(-0.01) })).state).toBe('continues');
	});

	it('offers to continue at a later reset when the thread waits for the person', () => {
		const v = view(hold({ window: 'weekly', resets_at: at(60) }));
		expect(v.state).toBe('waits');
		expect(ids(v.inline)).toEqual(['continue_then']);
		expect(ids(v.menu)).toEqual(['continue']);
	});

	it('offers no clock when the agent gave none or when credits are spent', () => {
		const unknown = view(hold({ agent: 'gemini', resets_at: undefined }), { threadAgent: 'gemini' });
		expect(unknown.state).toBe('unknown');
		expect(ids([...unknown.inline, ...unknown.menu])).not.toContain('continue_then');
		const credits = view(hold({ agent: 'codex', window: 'credits', resets_at: undefined }), {
			threadAgent: 'codex',
			others: [{ kind: 'claude', label: 'Claude' }]
		});
		expect(credits.state).toBe('credits');
		expect(ids(credits.inline)).toEqual(['continue_with:claude', 'continue']);
		expect(ids([...credits.inline, ...credits.menu])).not.toContain('continue_then');
	});

	it('shows a lifted thread with a time set as going on, with no Continue to press', () => {
		const t = thread({ hold: hold({ lifted: true, continues_at: at(3) }) });
		const v = view(t.hold);
		expect(v.state).toBe('continues');
		expect(v.inline.some((a) => a.primary)).toBe(false);
		expect(heldRow(t, NOW)).toEqual(heldRow(thread({ hold: hold({ continues_at: at(-0.01) }) }), NOW));
	});

	it('offers Continue once the daemon saw the limit go, and only tries after a passed reset', () => {
		expect(view(hold({ lifted: true })).state).toBe('lifted');
		expect(ids(view(hold({ lifted: true })).inline)).toEqual(['continue']);
		// The browser's clock alone never says "lifted".
		expect(view(hold({ resets_at: at(-1) })).state).toBe('due');
	});

	it('waits for the person after the daemon’s own continues, with the reset still ahead', () => {
		expect(view(hold({ tries: 4, resets_at: at(0.2) })).state).toBe('waits');
	});

	it('never offers the limited agent, the thread’s own, or one that cannot take it', () => {
		const accounts: AccountUsage[] = [
			{ agent: 'codex', windows: [], limit: { agent: 'codex', window: 'weekly' } }
		];
		const agents = [
			{ kind: 'claude' as const, label: 'Claude', installed: true },
			{ kind: 'codex' as const, label: 'Codex', installed: true },
			{ kind: 'gemini' as const, label: 'Gemini', installed: true },
			{ kind: 'pi' as const, label: 'pi', installed: false },
			{ kind: 'opencode' as const, label: 'opencode', installed: true }
		];
		const ready = readyAgents(agents, (k) => k === 'opencode', accounts, NOW);
		// A limit whose reset has passed no longer rules its agent out.
		const stale = [{ ...accounts[0], limit: { ...accounts[0].limit!, resets_at: at(-1) } }];
		expect(readyAgents(agents, () => false, stale, NOW).map((a) => a.kind)).toContain('codex');
		expect(ready.map((a) => a.kind)).toEqual(['claude', 'gemini']);
		const v = view(hold({ continues_at: at(3) }), { others: ready });
		expect(ids(v.inline)).toEqual(['continue_with:gemini']);
	});

	it('reads a switch the limit does not cover as moved, as the daemon’s covers() does', () => {
		const five = hold({ on_model: 'claude-opus-5' });
		expect(view(five, { threadAgent: 'codex', threadModel: 'gpt-5' }).state).toBe('moved');
		// An account-wide limit covers every model of the agent.
		expect(view(five, { threadModel: 'claude-sonnet-4-5' }).state).toBe('waits');
		// One model's limit does not cover another model.
		const opus = hold({ window: 'model', model: 'Opus', on_model: 'claude-opus-5' });
		expect(view(opus, { threadModel: 'claude-opus-5' }).state).toBe('waits');
		expect(view(opus, { threadModel: 'claude-sonnet-4-5' }).state).toBe('moved');
		// opencode and pi: the provider is the account.
		const prov = hold({ agent: 'opencode', window: 'other', resets_at: undefined, on_model: 'anthropic/claude-sonnet-4-5' });
		expect(view(prov, { threadAgent: 'opencode', threadModel: 'anthropic/claude-opus-5' }).state).toBe('unknown');
		expect(view(prov, { threadAgent: 'opencode', threadModel: 'openai/gpt-5' }).state).toBe('moved');
		const moved = view(five, { threadAgent: 'codex', threadModel: 'gpt-5', others: codex });
		expect(ids(moved.inline)).toEqual(['continue']);
		expect(ids(moved.menu)).toEqual([]);
	});

	it('puts the card on the last limited turn, past shell commands run since', () => {
		const limit = { agent: 'claude' as const, window: 'five_hour' as const };
		const limited = { error_code: 'usage_limit', limit };
		const shell = { system_note: 'Shell command' };
		expect(limitedTurnIndex([{}, limited])).toBe(1);
		expect(limitedTurnIndex([{}, limited, shell, shell])).toBe(1);
		expect(limitedTurnIndex([limited, {}])).toBe(-1);
		expect(limitedTurnIndex([limited, { system_note: 'Context compaction' }])).toBe(-1);
		expect(limitedTurnIndex([])).toBe(-1);
	});

	it('promises nothing and offers nothing on a stopped machine', () => {
		const v = view(hold({ continues_at: at(3) }), { machineStopped: true, others: codex });
		expect(v.inline).toEqual([]);
		expect(v.menu).toEqual([]);
		expect(v.say).not.toBe(view(hold({ continues_at: at(3) })).say);
	});

	it('keeps Rerun and Switch model for an older daemon that sends no hold', () => {
		const limit = { agent: 'claude' as const, window: 'five_hour' as const, resets_at: at(3) };
		const v = view(undefined, { turnLimit: limit });
		expect(v.state).toBe('legacy');
		expect(ids(v.inline)).toEqual(['switch', 'rerun']);
		expect(view(undefined, { turnLimit: { ...limit, resets_at: at(-1) } }).state).toBe('legacy_over');
		expect(holdView({ threadAgent: 'claude', nowMs: NOW })).toBeUndefined();
	});

	it('queues messages while the limit is known to hold, whoever continues the thread', () => {
		const itself = thread({ hold: hold({ continues_at: at(3) }) });
		const person = thread({ hold: hold({ window: 'weekly', resets_at: at(60) }) });
		expect(holdQueues(itself, NOW)).toBe(true);
		expect(holdQueues(person, NOW)).toBe(true);
		// Only the first goes on without the person: the queue must not say otherwise.
		expect(holdGoesItself(itself)).toBe(true);
		expect(holdGoesItself(person)).toBe(false);
		// Over, unknown or lifted: a send goes to the agent.
		expect(holdQueues(thread({ hold: hold({ resets_at: at(-1) }) }), NOW)).toBe(false);
		expect(holdQueues(thread({ hold: hold({ resets_at: undefined }) }), NOW)).toBe(false);
		expect(holdQueues(thread({ hold: hold({ lifted: true }) }), NOW)).toBe(false);
		expect(holdQueues(thread(), NOW)).toBe(false);
		expect(holdQueues(thread({ status: 'working', hold: hold({ continues_at: at(3) }) }), NOW)).toBe(false);
	});

	it('speaks of one time: the reset, when the daemon continues seconds after it', () => {
		const resets = at(3);
		const soonAfter = new Date(Date.parse(resets) + 45_000).toISOString();
		expect(holdTime({ resets_at: resets, continues_at: soonAfter })).toBe(resets);
		// A time the person or the daemon set apart from the reset is its own.
		expect(holdTime({ resets_at: resets, continues_at: at(4) })).toBe(at(4));
		expect(holdTime({ continues_at: at(4) })).toBe(at(4));
		expect(holdTime({ resets_at: resets })).toBeUndefined();
		const card = (continues_at: string) => view(hold({ resets_at: resets, continues_at })).say;
		expect(card(soonAfter)).toBe(card(resets));
	});

	it('names every agent with no list loaded, and knows the turn that went on', () => {
		for (const kind of ['claude', 'codex', 'agy', 'gemini', 'opencode', 'pi'] as const) {
			expect(agentName(kind)).toBeTruthy();
			expect(view(hold({ agent: kind }), { threadAgent: kind }).say).toContain(agentName(kind));
		}
		expect(isContinuedTurn({ system_note: 'Continued after a usage limit' })).toBe(true);
		expect(isContinuedTurn({ system_note: 'Shell command' })).toBe(false);
		expect(isContinuedTurn({})).toBe(false);
	});
});

describe('a held thread in the rail and the phone inbox', () => {
	const ctx = { nowMs: NOW, pendingApprovals: [], visitedAt: {}, workingSince: {}, completedUnseenAt: {} };

	it('reads as waiting, not failed, before and after the person looked', () => {
		const t = thread({ hold: hold({ continues_at: at(3) }), last_error: "You've hit your limit" });
		const unseen = resolveThreadStatus(t, ctx);
		const seen = resolveThreadStatus(t, { ...ctx, visitedAt: { 'kanali:t1': NOW + 1000 } });
		for (const status of [unseen, seen]) {
			expect(status.kind).toBe('idle');
			expect(status.held?.short).toBeTruthy();
			expect(resolveThreadDetailLine(t, status)).toBe(status.held?.line);
		}
	});

	it('still says so on a resting machine, where the daemon’s timer continues it', () => {
		const t = thread({ hold: hold({ continues_at: at(3) }) });
		expect(resolveThreadStatus(t, { ...ctx, isThreadResting: () => true }).held).toBeTruthy();
	});

	it('never reads a limit from a full window: a failure with extra usage on is a failure', () => {
		const t = thread({ usage: [{ window: 'five_hour', used_percent: 100, resets_at: at(3) }], last_error: 'HTTP 500' });
		const status = resolveThreadStatus(t, ctx);
		expect(status.kind).toBe('failed');
		expect(status.held).toBeUndefined();
		expect(resolveThreadDetailLine(t, status)).toBe('HTTP 500');
	});

	it('marks only the rows that wait for the person', () => {
		const row = (h: UsageHold) => heldRow(thread({ hold: h }), NOW)!;
		expect(row(hold({ continues_at: at(3) })).needsPerson).toBe(false);
		expect(row(hold({ window: 'weekly', resets_at: at(60) })).needsPerson).toBe(true);
		expect(row(hold({ lifted: true })).needsPerson).toBe(true);
		expect(row(hold({ window: 'credits', resets_at: undefined })).needsPerson).toBe(true);
	});

	it('promises no time on a stopped machine', () => {
		const t = thread({ hold: hold({ continues_at: at(3) }) });
		const running = resolveThreadStatus(t, ctx).held;
		const stopped = resolveThreadStatus(t, { ...ctx, isThreadStopped: () => true }).held;
		expect(stopped).toBeTruthy();
		expect(stopped?.short).not.toBe(running?.short);
		expect(stopped?.line).not.toBe(running?.line);
	});

	it('says nothing of a hold once the thread runs again', () => {
		expect(heldRow(thread({ status: 'working', hold: hold({ continues_at: at(3) }) }), NOW)).toBeUndefined();
	});
});

describe('an account before the limit', () => {
	const acct = (o: Partial<AccountUsage> = {}): AccountUsage => ({ agent: 'claude', windows: [], said_at: at(-0.1), ...o });
	const note = (accounts: AccountUsage[], agent: AgentKind = 'claude', model?: string) =>
		accountNote(accounts, agent, model, NOW, NY);

	it('says nothing while there is plenty left, the window is out of date, or the agent said nothing', () => {
		expect(note([acct({ windows: [{ window: 'five_hour', used_percent: 34, resets_at: at(2) }] })])).toBeUndefined();
		expect(note([acct({ windows: [{ window: 'five_hour', used_percent: 95, resets_at: at(-1) }] })])).toBeUndefined();
		expect(note([])).toBeUndefined();
		expect(note([acct({ windows: [{ window: 'weekly', used_percent: 95 }] })], 'codex')).toBeUndefined();
	});

	it('names the fullest window that is nearly used, with a key for that window only', () => {
		const windows = [
			{ window: 'weekly' as const, used_percent: 83, resets_at: at(90) },
			{ window: 'five_hour' as const, used_percent: 92, resets_at: at(2) }
		];
		const near = note([acct({ windows })]);
		expect(near?.kind).toBe('near');
		expect(near?.key).toContain('five_hour');
		const next = note([acct({ windows: [{ ...windows[1], resets_at: at(7) }] })]);
		expect(next?.key).not.toBe(near?.key);
	});

	it('says the agent refuses work before a send, for every thread of the account', () => {
		const refused = note([acct({ limit: { agent: 'claude', window: 'weekly', resets_at: at(50) } })]);
		expect(refused?.kind).toBe('limit');
		// The reset has passed: the note goes without waiting for the daemon.
		expect(note([acct({ limit: { agent: 'claude', window: 'weekly', resets_at: at(-1) } })])).toBeUndefined();
	});

	it('says that work costs money, never that it stops, when paid usage takes over', () => {
		const paying = note([acct({ extra: true, windows: [{ window: 'five_hour', used_percent: 104, resets_at: at(2) }] })]);
		expect(paying?.kind).toBe('paying');
		const full = note([acct({ windows: [{ window: 'five_hour', used_percent: 100, resets_at: at(2) }] })]);
		expect(full).toBeUndefined();
	});

	it('judges a limit by provider, model and reset time', () => {
		const accounts = [
			acct({ agent: 'opencode', provider: 'anthropic', limit: { agent: 'opencode', window: 'other' } }),
			acct({ agent: 'opencode', provider: 'openai' }),
			acct({ limit: { agent: 'claude', window: 'model', model: 'Opus', resets_at: at(5) } })
		];
		expect(note(accounts, 'opencode', 'openai/gpt-5')).toBeUndefined();
		expect(note(accounts, 'opencode', 'anthropic/claude-sonnet-4-5')?.kind).toBe('limit');
		expect(limitFor(accounts, 'claude', 'claude-opus-5', NOW)).toBeTruthy();
		expect(limitFor(accounts, 'claude', 'claude-sonnet-4-5', NOW)).toBeUndefined();
		expect(limitFor(accounts, 'claude', 'claude-opus-5', NOW + 6 * 3600_000)).toBeUndefined();
		expect(limitCovers({ agent: 'claude', window: 'weekly' }, 'codex', 'gpt-5')).toBe(false);
	});

	it('shows a tab its own agent and no other', () => {
		const accounts = [
			acct({ windows: [{ window: 'weekly', used_percent: 31, resets_at: at(90) }] }),
			acct({ agent: 'agy', provider: 'gemini', windows: [{ window: 'weekly', used_percent: 46, resets_at: at(8) }] }),
			acct({ agent: 'opencode', provider: 'anthropic', limit: { agent: 'opencode', window: 'other' } })
		];
		const of = (agent: AgentKind, model?: string) => usageSets(accounts, agent, model, NOW, NY);
		expect(of('claude').flatMap((s) => s.meters.map((m) => m.percent))).toEqual([31]);
		expect(of('agy').map((s) => s.key)).toEqual(['gemini']);
		expect(of('opencode').map((s) => s.key)).toEqual(['anthropic']);
		// Agents that have said nothing: no placeholder.
		expect(of('codex')).toEqual([]);
		expect(of('pi')).toEqual([]);
		expect(usageSets(accounts, undefined, undefined, NOW)).toEqual([]);
	});

	it("keeps Antigravity's two sets of models apart, and says the untouched one is free", () => {
		const accounts = [
			acct({ agent: 'agy', provider: 'claude_gpt', windows: [{ window: 'five_hour', used_percent: 0 }, { window: 'weekly', used_percent: 0 }] }),
			acct({
				agent: 'agy',
				provider: 'gemini',
				windows: [{ window: 'weekly', used_percent: 93, resets_at: at(8) }, { window: 'five_hour', used_percent: 4, resets_at: at(4) }]
			})
		];
		const sets = (model: string) => usageSets(accounts, 'agy', model, NOW, NY);
		const onGemini = sets('gemini-4-neon-high');
		expect(onGemini.map((s) => [s.key, s.inPlay])).toEqual([['claude_gpt', false], ['gemini', true]]);
		expect(onGemini[1].meters.map((m) => [m.percent, m.state])).toEqual([[93, 'near'], [4, 'plenty']]);
		// Never one figure for both, never only the tighter set's.
		expect(onGemini[0].meters.map((m) => m.percent)).toEqual([0]);
		expect(sets('claude-opus-5-5-high').map((s) => s.inPlay)).toEqual([true, false]);
		expect(sets('gemini-pro-orchestrator').map((s) => s.inPlay)).toEqual([false, true]);
		expect(new Set(onGemini.map((s) => s.name)).size).toBe(2);
	});

	it('a Gemini limit in Antigravity does not stop its Claude models, here or on a held thread', () => {
		const accounts = [acct({ agent: 'agy', provider: 'gemini', limit: { agent: 'agy', window: 'other', resets_at: at(5) } })];
		expect(limitFor(accounts, 'agy', 'gemini-helium-high', NOW)).toBeTruthy();
		expect(limitFor(accounts, 'agy', 'claude-sonnet-5-5-low', NOW)).toBeUndefined();
		expect(note(accounts, 'agy', 'claude-sonnet-5-5-low')).toBeUndefined();
		expect(note(accounts, 'agy', 'gemini-helium-high')?.kind).toBe('limit');
		const held = { agent: 'agy' as const, window: 'other' as const, on_model: 'gemini-4-neon-high' };
		expect(limitCovers(held, 'agy', 'gemini-4-carbon-low')).toBe(true);
		expect(limitCovers(held, 'agy', 'claude-opus-5-5-high')).toBe(false);
		// The nearly used note is the set's too.
		const near = [acct({ agent: 'agy', provider: 'gemini', windows: [{ window: 'weekly', used_percent: 93, resets_at: at(8) }] })];
		expect(note(near, 'agy', 'gemini-4-neon-high')?.kind).toBe('near');
		expect(note(near, 'agy', 'claude-opus-5-5-high')).toBeUndefined();
	});

	it("counts a model's own window only for that model, and lets the fullest window lead", () => {
		const accounts = [
			acct({
				windows: [
					{ window: 'model', model: 'Fable', used_percent: 52, resets_at: at(90) },
					{ window: 'weekly', used_percent: 31, resets_at: at(90) },
					{ window: 'five_hour', used_percent: 0 }
				]
			})
		];
		const pcts = (model?: string) => usageSets(accounts, 'claude', model, NOW, NY)[0].meters.map((m) => m.percent);
		expect(pcts('claude-opus-5-6')).toEqual([31]);
		expect(pcts('claude-fable-5-2')).toEqual([52, 31]);
		// A row can tell that its model draws on a limit of its own.
		const own = (model: string) => usageSets(accounts, 'claude', model, NOW, NY)[0].meters.map((m) => m.own);
		expect(own('claude-opus-5-6')).toEqual([false]);
		expect(own('claude-fable-5-2')).toEqual([true, false]);
	});

	it('marks the window that refuses work, and says reached only on a limit the daemon sent', () => {
		const stoppedSet = usageSets(
			[
				acct({
					windows: [
						{ window: 'weekly', used_percent: 100, resets_at: at(90) },
						{ window: 'five_hour', used_percent: 41, resets_at: at(2) }
					],
					limit: { agent: 'claude', window: 'weekly', resets_at: at(90) }
				})
			],
			'claude',
			undefined,
			NOW,
			NY
		)[0];
		expect(stoppedSet.meters.map((m) => m.state)).toEqual(['stopped', 'plenty']);
		// A full window with no limit from the daemon is not a refusal.
		const full = usageSets([acct({ windows: [{ window: 'weekly', used_percent: 100, resets_at: at(90) }] })], 'claude', undefined, NOW)[0];
		expect(full.meters[0].state).not.toBe('stopped');
		// opencode and pi give no figures: a provider shows only once it refused a request.
		const providers = [
			acct({ agent: 'opencode', provider: 'anthropic', limit: { agent: 'opencode', window: 'other' } }),
			acct({ agent: 'opencode', provider: 'openai' }),
			acct({ agent: 'opencode', provider: 'google', limit: { agent: 'opencode', window: 'other', resets_at: at(-1) } })
		];
		const shown = usageSets(providers, 'opencode', 'openai/gpt-5', NOW);
		expect(shown.map((s) => [s.key, s.inPlay, s.meters[0].state, s.meters[0].percent])).toEqual([['anthropic', false, 'stopped', undefined]]);
		// A model limit that names no model stays with its provider.
		const unnamed = [acct({ agent: 'opencode', provider: 'anthropic', limit: { agent: 'opencode', window: 'model' } })];
		expect(limitFor(unnamed, 'opencode', 'openai/gpt-5', NOW)).toBeUndefined();
		expect(limitFor(unnamed, 'opencode', 'anthropic/claude-sonnet-4-5', NOW)).toBeTruthy();
	});

	it('gives a reset as few letters and keeps the whole time behind it', () => {
		const m = (hours: number) =>
			usageSets([acct({ windows: [{ window: 'weekly', used_percent: 40, resets_at: at(hours) }] })], 'claude', undefined, NOW, NY)[0].meters[0];
		expect(m(0.3).resetShort).toMatch(/^\d+m$/);
		expect(m(4).resetShort).toBe('4h');
		expect(m(90).resetShort).not.toMatch(/\d/);
		expect(m(90).resetFull.length).toBeGreaterThan(m(90).resetShort.length);
		expect(m(90).full).toContain(m(90).resetFull);
	});

	it('says a figure as used, and the exact time in the open only near or at the limit', () => {
		const one = (o: Partial<AccountUsage>) => usageSets([acct(o)], 'claude', undefined, NOW, NY)[0].meters[0];
		const plenty = one({ windows: [{ window: 'weekly', used_percent: 31, resets_at: at(90) }] });
		const near = one({ windows: [{ window: 'weekly', used_percent: 93, resets_at: at(90) }] });
		const stopped = one({ windows: [], limit: { agent: 'claude', window: 'weekly', resets_at: at(90) } });
		for (const m of [plenty, near]) expect(meterWords(m)).toContain(`${m.percent}% used`);
		expect(meterWords(plenty)).not.toContain(plenty.resetExact);
		expect(meterWords(near)).toContain(near.resetExact);
		expect(meterWords(stopped)).toContain(stopped.resetExact);
		expect(meterWords(stopped)).not.toContain('%');
		// The whole time stays behind the figure.
		expect(plenty.full).toContain(plenty.resetFull);
		// A note on a phone never shows a bare figure.
		const short = note([acct({ windows: [{ window: 'five_hour', used_percent: 92, resets_at: at(2) }] })])?.short;
		expect(short).not.toMatch(/^\d+%$/);
	});

	it('shows each limit once in a tab: on the selected model that draws on it, else on the first that does', () => {
		const week = at(90);
		const claude = [
			acct({
				windows: [
					{ window: 'model', model: 'Fable', used_percent: 64, resets_at: week },
					{ window: 'weekly', used_percent: 37, resets_at: week }
				]
			})
		];
		const models = ['claude-opus-5-6', 'claude-opus-5-5', 'claude-fable-5-2', 'claude-sonnet-5-6', 'claude-fable-5-1'];
		const shown = (accounts: AccountUsage[], agent: AgentKind, ids: string[], selected?: string) => {
			const figures = rowFigures(accounts, agent, ids.map((id) => ({ key: id, model: id, selected: id === selected })), NOW, NY);
			return Object.fromEntries(Object.entries(figures).map(([row, f]) => [row, f.meter.percent]));
		};
		// Nothing selected here: the first row of each limit.
		expect(shown(claude, 'claude', models)).toEqual({ 'claude-opus-5-6': 37, 'claude-fable-5-2': 64 });
		// Sonnet shares the plan's limit with Opus: the figure moves to it, and Fable keeps its own.
		expect(shown(claude, 'claude', models, 'claude-sonnet-5-6')).toEqual({ 'claude-sonnet-5-6': 37, 'claude-fable-5-2': 64 });
		expect(shown(claude, 'claude', models, 'claude-fable-5-1')).toEqual({ 'claude-opus-5-6': 37, 'claude-fable-5-1': 64 });
		// A filtered list: the same rule over the rows that are left.
		expect(shown(claude, 'claude', ['claude-opus-5-5', 'claude-sonnet-5-6'])).toEqual({ 'claude-opus-5-5': 37 });

		const agy = [
			acct({ agent: 'agy', provider: 'claude_gpt', windows: [{ window: 'weekly', used_percent: 0 }] }),
			acct({ agent: 'agy', provider: 'gemini', windows: [{ window: 'weekly', used_percent: 46, resets_at: at(8) }] })
		];
		const agyModels = ['gemini-4-neon-high', 'gemini-pro-orchestrator', 'gemini-4-carbon-medium', 'claude-opus-5-5-high', 'claude-sonnet-5-5-high'];
		expect(shown(agy, 'agy', agyModels)).toEqual({ 'gemini-4-neon-high': 46, 'claude-opus-5-5-high': 0 });
		expect(shown(agy, 'agy', agyModels, 'gemini-4-carbon-medium')).toEqual({ 'gemini-4-carbon-medium': 46, 'claude-opus-5-5-high': 0 });
		expect(shown(agy, 'agy', agyModels, 'claude-sonnet-5-5-high')).toEqual({ 'gemini-4-neon-high': 46, 'claude-sonnet-5-5-high': 0 });

		// An agent that said nothing, and a provider nobody refused: no row speaks.
		expect(shown(claude, 'codex', ['gpt-6'])).toEqual({});
		const refused = [acct({ agent: 'opencode', provider: 'anthropic', limit: { agent: 'opencode', window: 'other' } })];
		expect(Object.keys(shown(refused, 'opencode', ['deepseek/flash', 'anthropic/a', 'anthropic/b'], 'deepseek/flash'))).toEqual(['anthropic/a']);
	});

	it('ages only an agent that gave a figure, and only its own', () => {
		const accounts = [
			acct({ said_at: at(-0.1), windows: [{ window: 'weekly', used_percent: 31, resets_at: at(90) }] }),
			acct({ agent: 'codex', said_at: at(-3), windows: [{ window: 'weekly', used_percent: 3, resets_at: at(90) }] }),
			acct({ agent: 'opencode', provider: 'anthropic', said_at: at(-1), limit: { agent: 'opencode', window: 'other' } })
		];
		expect(usageAgeMinutes(accounts, 'claude', NOW)).toBe(6);
		expect(usageAgeMinutes(accounts, 'codex', NOW)).toBe(180);
		expect(usageAgeMinutes(accounts, 'opencode', NOW)).toBeUndefined();
		expect(usageAgeMinutes(accounts, 'pi', NOW)).toBeUndefined();
		expect(formatAgeBrief(0)).toBe('');
		expect(formatAgeBrief(6).length).toBeLessThanOrEqual(3);
		expect(formatAgeBrief(180)).not.toBe(formatAgeBrief(6));
	});

	it('remembers a closed note and keeps the list short', () => {
		const data = new Map<string, string>();
		const storage = { getItem: (k: string) => data.get(k) ?? null, setItem: (k: string, v: string) => void data.set(k, v) };
		expect(readDismissedNotes(storage)).toEqual([]);
		for (let i = 0; i < 40; i++) dismissNote(storage, `k${i}`);
		const kept = readDismissedNotes(storage);
		expect(kept).toContain('k39');
		expect(kept.length).toBeLessThan(40);
		expect(readDismissedNotes({ getItem: () => '{broken' })).toEqual([]);
	});
});
