import { describe, it, expect } from 'vitest';
import {
	EVENT_FILTERS,
	eventKind,
	eventSummary,
	noTerminalTurn,
	notSent,
	recentOOM
} from './events';

describe('eventKind', () => {
	it('names the agent kinds', () => {
		// A turn's end is not the work's end (I-688): only agent_done says done.
		expect(eventKind('agent_done', 'claude')).toEqual({
			label: 'done',
			tone: 'ok',
			group: 'agent'
		});
		expect(eventKind('completed', 'claude')).toEqual({
			label: 'turn ended',
			tone: 'neutral',
			group: 'agent'
		});
		expect(eventKind('needs_input', 'codex')).toEqual({
			label: 'needs input',
			tone: 'neutral',
			group: 'agent'
		});
		expect(eventKind('needs_input', 'codex', true).tone).toBe('attention');
		expect(eventKind('agent_question', 'claude').tone).toBe('neutral');
		expect(eventKind('agent_question', 'claude', true).tone).toBe('attention');
		expect(eventKind('agent_question', 'claude').label).toBe('question');
		expect(eventKind('agent_message', 'claude')).toEqual({
			label: 'message',
			tone: 'neutral',
			group: 'agent'
		});
		expect(eventKind('agent_not_prompted', 'agy')).toEqual({
			label: 'message not delivered',
			tone: 'attention',
			group: 'agent'
		});
	});
	it('puts an agent error in the error group', () => {
		expect(eventKind('error', 'claude')).toEqual({ label: 'error', tone: 'error', group: 'error' });
	});
	it('marks every failure as failed', () => {
		for (const kind of [
			'boot_failed',
			'snapshot_failed',
			'destroy_failed',
			'stop_failed',
			'freeze_failed',
			'base_update_failed',
			'personal_failed',
			'abuse_stopped'
		]) {
			expect(eventKind(kind), kind).toEqual({ label: 'failed', tone: 'error', group: 'error' });
		}
	});
	it('names the machine kinds', () => {
		expect(eventKind('guest_state_changed')).toEqual({
			label: 'machine',
			tone: 'neutral',
			group: 'machine'
		});
		expect(eventKind('snapshot_done').label).toBe('snapshot');
		expect(eventKind('base_updated').label).toBe('base');
		// The fixed word is "unused" (I-617, I-826): "idle" is an agent's
		// state, and the card showed it for a machine.
		expect(eventKind('idle_running')).toEqual({
			label: 'unused',
			tone: 'attention',
			group: 'machine'
		});
		expect(eventKind('temp_expiring').label).toBe('expiring');
		// The dotted kinds the api writes, as the CLI reads them.
		expect(eventKind('snapshot.created').label).toBe('snapshot');
		expect(eventKind('project.created').label).toBe('created');
		expect(eventKind('host_restarted')).toEqual({
			label: 'restarted',
			tone: 'attention',
			group: 'machine'
		});
		// The account's own host went offline and came back (I-2058): the
		// offline one waits on the owner, and both are machine events.
		expect(eventKind('host_offline').tone).toBe('attention');
		expect(eventKind('host_offline').group).toBe('machine');
		expect(eventKind('host_back').group).toBe('machine');
		expect(EVENT_FILTERS.machine).toContain('host_offline');
		expect(EVENT_FILTERS.machine).toContain('host_back');
	});
	it('shows an unknown kind by its own name, as words', () => {
		expect(eventKind('pool_high')).toEqual({
			label: 'pool high',
			tone: 'neutral',
			group: 'machine'
		});
		expect(eventKind('herdr_down', 'herdr').group).toBe('agent');
	});
});

describe('EVENT_FILTERS', () => {
	it('lists every failure under errors', () => {
		for (const kind of EVENT_FILTERS.errors) {
			expect(eventKind(kind, 'claude').group, kind).toBe('error');
		}
	});
	it('keeps machine kinds out of the agents filter', () => {
		for (const kind of EVENT_FILTERS.machine) {
			expect(EVENT_FILTERS.agents as readonly string[], kind).not.toContain(kind);
			expect(eventKind(kind).group, kind).toBe('machine');
		}
	});
	it('lists the agent kinds', () => {
		expect([...EVENT_FILTERS.agents].sort()).toEqual(
			[
				'agent_done',
				'agent_message',
				'agent_not_prompted',
				'agent_prompted',
				'agent_question',
				'completed',
				'error',
				'needs_input'
			].sort()
		);
	});
});

describe('notSent (I-1280)', () => {
	it('says nothing for a row that went out, failed on its own, or queued nothing', () => {
		expect(notSent(undefined)).toBeUndefined();
		expect(notSent({})).toBeUndefined();
		expect(notSent({ gchat: '2026-11-17T13:40:22Z' })).toBeUndefined();
		expect(notSent({ ntfy: 'failed: the server answered 403' })).toBeUndefined();
		// One channel sent is enough: the ping did arrive somewhere.
		expect(notSent({ gchat: '2026-11-17T13:40:22Z', email: 'held' })).toBeUndefined();
	});
	it('names the hold and the drop', () => {
		const held = notSent({ gchat: 'held' });
		const dropped = notSent({ gchat: 'dropped: resolved' });
		expect(held).toBeTruthy();
		expect(dropped).toBeTruthy();
		expect(held).not.toBe(dropped);
		// Held on one channel and dropped on another is still waiting.
		expect(notSent({ gchat: 'held', email: 'dropped: resolved' })).toBe(held);
	});
});

describe('eventSummary', () => {
	// rv-web P3-4: a delivery says who sent it, with no opaque id and no
	// name twice (I-1786).
	it('names who a message came from', () => {
		const times = (s: string, word: string) => s.split(word).length - 1;
		const two = eventSummary('agent_prompted', 'codex w2 (a1b2c3d4e)');
		expect(two).toContain('codex');
		expect(two).toContain('w2');
		expect(two).not.toContain('a1b2c3d4e');
		const once = eventSummary('agent_prompted', 'claude claude (a1b2c3d4e)');
		expect(times(once, 'claude')).toBe(1);
		expect(once).not.toContain('a1b2c3d4e');
		expect(eventSummary('agent_prompted', 'claude (a1b2c3d4e)')).toBe(once);
		expect(eventSummary('agent_prompted', 'heracraft')).toContain('heracraft');
		expect(eventSummary('agent_prompted', 'heracraft', 'heracraft')).toBe('from you');
		expect(eventSummary('agent_prompted', 'user-c7fh26yzrl93')).toBe('from you');
		expect(eventSummary('agent_prompted', 'user-c7fh26yzrl93', 'user-c7fh26yzrl93')).toBe('from you');
		// Once myHandle is known, a different human handle starting with user- is not mislabeled.
		expect(eventSummary('agent_prompted', 'user-testing', 'alice')).toBe('from user-testing');
		expect(eventSummary('completed', 'codex w2 (a1b2c3d4e)')).toBe('codex w2 (a1b2c3d4e)');
	});
	it("drops a Workspace thread's id as it does an agent's (I-2615)", () => {
		const named = eventSummary('agent_prompted', 'claude local-conductor (ws-ceb980)');
		expect(named).toContain('local-conductor');
		expect(named).not.toContain('ws-ceb980');
		expect(eventSummary('agent_prompted', 'agy (ws-55bc99)')).not.toContain('ws-');
	});
});

describe('not_frozen and host disk events (I-2022, I-1992)', () => {
	it('classifies not_frozen, host_disk_high, disk_stopped, and disk_errors', () => {
		expect(eventKind('not_frozen').tone).toBe('attention');
		expect(eventKind('not_frozen').group).toBe('machine');
		expect(EVENT_FILTERS.machine).toContain('not_frozen');
		expect(eventKind('host_disk_high').tone).toBe('attention');
		expect(EVENT_FILTERS.machine).toContain('host_disk_high');
		expect(eventKind('disk_stopped').group).toBe('error');
		expect(EVENT_FILTERS.errors).toContain('disk_stopped');
		const diskErr = eventKind('disk_errors');
		expect(diskErr.tone).toBe('error');
		expect(diskErr.group).toBe('error');
		expect(diskErr.label).toContain('disk errors');
		expect(EVENT_FILTERS.errors).toContain('disk_errors');
	});
});

describe('oom_killed (I-1943)', () => {
	it("is an error, under Errors, in the CLI's words", () => {
		expect(eventKind('oom_killed')).toEqual({
			label: 'out of memory',
			tone: 'error',
			group: 'error'
		});
		expect(EVENT_FILTERS.errors).toContain('oom_killed');
	});

	it('shows on the machine card for an hour after the newest one', () => {
		const now = Date.parse('2026-12-04T12:00:00Z');
		const evs = [
			{ kind: 'agent_done', ts: '2026-12-04T11:59:00Z' },
			{ kind: 'oom_killed', ts: '2026-12-04T10:30:00Z' },
			{ kind: 'oom_killed', ts: '2026-12-04T11:48:00Z' }
		];
		expect(recentOOM(evs, now)).toBe('2026-12-04T11:48:00Z');
		expect(recentOOM(evs, Date.parse('2026-12-04T12:48:00Z'))).toBeUndefined();
		expect(recentOOM([{ kind: 'oom_stopped', ts: '2026-12-04T11:59:00Z' }], now)).toBeUndefined();
	});
});

// I-2615: Latest events and Recent activity leave a thread's turn output out.
describe('noTerminalTurn', () => {
	it('is turn output from an agent with no terminal, and nothing else', () => {
		expect(noTerminalTurn({ kind: 'completed', agent_id: 'a1' })).toBe(true);
		expect(noTerminalTurn({ kind: 'needs_input', agent_id: 'a1' })).toBe(true);
		expect(noTerminalTurn({ kind: 'error', agent_id: 'a1' })).toBe(true);
		expect(noTerminalTurn({ kind: 'completed' })).toBe(false);
		expect(noTerminalTurn({ kind: 'agent_done', agent_id: 'a1' })).toBe(false);
		expect(noTerminalTurn({ kind: 'agent_prompted', agent_id: 'a1' })).toBe(false);
	});
});
