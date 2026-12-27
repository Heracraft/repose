import { describe, expect, it } from 'vitest';
import {
	GOAL_CHANGED_NOTE,
	GOAL_CONTINUE_PROMPT,
	GOAL_STARTED_NOTE,
	goalCommandLine,
	heldMessagesLine,
	isGoalNoteTurn,
	lastExchange,
	queuedSender,
	splitQueue
} from './goalTranscript';
import type { QueuedMessage } from './types';

describe('a goal inside a thread', () => {
	it('knows the turns that carried a goal to its lead', () => {
		expect(isGoalNoteTurn({ system_note: 'Goal started' })).toBe(true);
		expect(isGoalNoteTurn({ system_note: 'Goal changed' })).toBe(true);
		expect(isGoalNoteTurn({ system_note: 'Continued after a usage limit' })).toBe(false);
		expect(isGoalNoteTurn({})).toBe(false);
	});

	it('reads the lead’s goal commands as what they did, and leaves other commands alone', () => {
		const steps = goalCommandLine('repose-workspace goal steps --thread g1-lead < steps.json');
		const decide = goalCommandLine(
			'/usr/local/bin/repose-workspace goal decide --thread g1-lead --what "Use the hosted Checkout page" --why "Less card data"'
		);
		const finish = goalCommandLine("cd /repo && repose-workspace goal finish --thread g1-lead --now 'All done'");
		expect(steps).toBeTruthy();
		expect(finish).toBeTruthy();
		// A decision says what was decided, and never the flags or the thread id.
		expect(decide).toContain('Use the hosted Checkout page');
		for (const line of [steps, decide, finish]) {
			expect(line).not.toContain('--');
			expect(line).not.toContain('g1-lead');
		}
		expect(new Set([steps, decide, finish]).size).toBe(3);
		expect(goalCommandLine('repose-workspace goal steps --thread x', true)).not.toBe(steps);
		expect(goalCommandLine('git status')).toBeUndefined();
		expect(goalCommandLine('echo repose-workspace goals')).toBeUndefined();
		expect(goalCommandLine(undefined)).toBeUndefined();
	});

	it('keeps an agent’s held message apart from what the person queued, in order', () => {
		const q = (id: string, from?: string): QueuedMessage => ({
			id,
			text: id,
			created_at: '2026-12-22T10:00:00Z',
			peer_origin: from ? { from_id: from, from_name: from } : undefined
		});
		const parts = splitQueue([q('a', 'worker-1'), q('mine'), q('b', 'worker-2')]);
		expect(parts.mine.map((x) => x.id)).toEqual(['mine']);
		expect(parts.fromAgents.map((x) => x.id)).toEqual(['a', 'b']);
		expect(queuedSender(parts.fromAgents[0])).toBe('worker-1');
		expect(queuedSender({ peer_origin: { from_id: 'x', from_name: 'x', from_label: 'Checkout endpoint' } })).toBe(
			'Checkout endpoint'
		);
	});

	it('counts the held messages in one line, and says a lead’s are reports', () => {
		expect(heldMessagesLine(2, 'Claude')).toContain('2');
		expect(heldMessagesLine(2, 'Claude')).not.toBe(heldMessagesLine(2));
		expect(heldMessagesLine(1, 'Claude')).not.toBe(heldMessagesLine(2, 'Claude'));
	});
});

describe('the last exchange with the lead', () => {
	const turn = (prompt: string, over: Record<string, unknown> = {}) => ({ prompt, ...over });

	it('is the last turn the person started, past the relay’s and the agents’', () => {
		const said = turn('Skip the receipt email for now.');
		const turns = [
			turn('Pay invoices by card', { system_note: GOAL_STARTED_NOTE }),
			said,
			turn('Step 3 is done.', { peer_origin: { from_thread_id: 'w1' } }),
			turn('', { system_note: 'Compacted' })
		];
		expect(lastExchange(turns)).toBe(said);
	});

	it('is nothing until the person says something after the goal', () => {
		expect(lastExchange([turn('Pay invoices by card', { system_note: GOAL_STARTED_NOTE })])).toBeUndefined();
		expect(lastExchange([])).toBeUndefined();
	});

	it('counts a message that rode with the changed goal, and skips what the caller says an agent sent', () => {
		const said = turn('Also email a receipt.', { system_note: GOAL_CHANGED_NOTE });
		expect(lastExchange([said])).toBe(said);
		const legacy = turn('[from worker] done');
		expect(lastExchange([said, legacy], (t) => t === legacy)).toBe(said);
	});

	it('skips synthetic Continue prompts and parses incremental goal CLI subcommands', () => {
		const real = turn('Use Neon for workers.');
		const synth = turn(GOAL_CONTINUE_PROMPT);
		expect(lastExchange([real, synth])).toBe(real);
		expect(lastExchange([synth])).toBeUndefined();
		expect(goalCommandLine('repose-workspace goal --socket /tmp/w.sock now --now "Testing"')).toBe('Updated status');
		expect(goalCommandLine('repose-workspace goal step --title "Auth" --state done')).toBe('Updated a step');
		expect(goalCommandLine('repose-workspace goal settle-worker --thread-id thr-1')).toBe('Closed a worker thread');
	});
});
