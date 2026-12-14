import { describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import { WorkspaceApiError } from './api';
import { parseWorkspaceErrorBody } from './hosted';
import {
	agentMarkFor,
	canSteerPeer,
	extractTurnSubagents,
	formatRelaySendError,
	formatRelayTimestamp,
	formatSubagentDuration,
	formatSubagentSummaryLabel,
	groupRelayMessages,
	peerStateLabel,
	RELAY_TEXT_MAX_BYTES,
	upsertRelayMessage,
	validateRelaySendDraft
} from './relayUi';
import type { RelayMessage, RelayPeerAgent, Turn } from './types';

function makeTurn(steps: Turn['steps']): Turn {
	return {
		id: 'turn-1',
		index: 0,
		prompt: 'Inspect the relay architecture',
		created_at: '2026-12-14T06:00:00Z',
		steps,
		assistant_md: '',
		streaming: false,
		edited_files: [],
		context_tokens: 0,
		output_tokens: 0
	};
}

describe('extractTurnSubagents', () => {
	it('extracts running, completed, and failed subagent steps plus SendMessage counts', () => {
		const turn = makeTurn([
			{
				id: 's-read',
				kind: 'read',
				label: 'Read relay.go',
				status: 'ok'
			},
			{
				id: 's-sub-1',
				kind: 'subagent',
				label: 'Explore relay hooks',
				subagent_id: 'sub-1',
				subagent_role: 'explore',
				subagent_status: 'ok',
				status: 'ok',
				duration_ms: 4200,
				output: 'Found /relay/agents route',
				substeps: [
					{ id: 'c1', kind: 'search', label: 'Search hooks.sock', status: 'ok' },
					{ id: 'c2', kind: 'other', label: 'SendMessage', status: 'ok' }
				]
			},
			{
				id: 's-sub-2',
				kind: 'subagent',
				label: 'Verify mobile viewport',
				subagent_id: 'sub-2',
				subagent_role: 'reviewer',
				subagent_status: 'running',
				status: 'running',
				duration_ms: 1500
			},
			{
				id: 's-sub-3',
				kind: 'subagent',
				label: 'Run race suite',
				subagent_role: 'tester',
				subagent_status: 'error',
				status: 'error',
				error_msg: 'test failed'
			},
			{
				id: 's-msg',
				kind: 'other',
				label: 'repose-agents: agent send',
				status: 'ok'
			}
		]);

		const summary = extractTurnSubagents(turn);
		expect(summary.items).toHaveLength(3);
		expect(summary.runningCount).toBe(1);
		expect(summary.doneCount).toBe(1);
		expect(summary.errorCount).toBe(1);
		expect(summary.messageCount).toBe(2);

		expect(summary.items[0]).toMatchObject({
			id: 'sub-1',
			role: 'explore',
			status: 'ok',
			stepCount: 2,
			messageCount: 1,
			durationMs: 4200
		});
		expect(summary.items[1]).toMatchObject({
			id: 'sub-2',
			role: 'reviewer',
			status: 'running'
		});
		expect(summary.items[2]).toMatchObject({
			role: 'tester',
			status: 'error',
			errorMsg: 'test failed'
		});
		expect(formatSubagentSummaryLabel(summary)).toBe('1 running · 2 done');
	});

	it('never misclassifies non-other tool steps as relay messages or subagents', () => {
		const turn = makeTurn([
			{ id: 'fp-1', kind: 'read', label: 'Read agent_send.go', status: 'ok' },
			{ id: 'fp-2', kind: 'edit', label: 'Edit send_message.ts', status: 'ok' },
			{ id: 'fp-3', kind: 'bash', label: 'Run pytest subagent tests', status: 'ok' },
			{ id: 'fp-4', kind: 'search', label: 'Search agent_send callers', status: 'ok' },
			{ id: 'fp-5', kind: 'think', label: 'Run explore subagent next', status: 'ok' },
			{ id: 'fp-6', kind: 'write', label: 'Write SendMessage helper', status: 'ok' }
		]);
		const summary = extractTurnSubagents(turn);
		expect(summary.items).toHaveLength(0);
		expect(summary.messageCount).toBe(0);
		expect(formatSubagentSummaryLabel(summary)).toBe('');
	});

	it('formats subagent durations cleanly across ms, seconds, and minutes', () => {
		expect(formatSubagentDuration(0)).toBe('');
		expect(formatSubagentDuration(450)).toBe('450ms');
		expect(formatSubagentDuration(3400)).toBe('3.4s');
		expect(formatSubagentDuration(18400)).toBe('18s');
		expect(formatSubagentDuration(125000)).toBe('2m 5s');
	});
});

describe('groupRelayMessages & upsertRelayMessage', () => {
	it('sorts chronologically, groups by calendar day, and flags expandable bodies', () => {
		const now = Date.parse('2026-12-14T12:00:00Z');
		const msgs: RelayMessage[] = [
			{
				id: 'm2',
				from: 'a2',
				from_name: 'codex-qa',
				to: 'a1',
				to_name: 'claude-api',
				timestamp: '2026-12-14T11:58:00Z',
				preview: 'All 42 race tests pass.',
				body: 'All 42 race tests pass.',
				reply_to: 'm1',
				status: 'delivered'
			},
			{
				id: 'm0',
				from: 'a1',
				from_name: 'claude-api',
				to: 'a2',
				to_name: 'codex-qa',
				timestamp: '2026-12-13T21:15:00Z',
				preview: 'Earlier handoff summary',
				body: 'Earlier handoff summary\nLine 2 with full details',
				status: 'observed'
			},
			{
				id: 'm1',
				from: 'workspace',
				from_name: 'You (Workspace)',
				to: 'a2',
				to_name: 'codex-qa',
				timestamp: '2026-12-14T11:55:00Z',
				preview: 'Please run the race tests now.',
				body: 'Please run the race tests now.',
				status: 'queued'
			}
		];

		const groups = groupRelayMessages(msgs, now);
		expect(groups).toHaveLength(2);
		expect(groups[0].items.map((i) => i.id)).toEqual(['m0']);
		expect(groups[0].items[0].hasFullBody).toBe(true);
		expect(groups[1].key).toBe('today');
		expect(groups[1].items.map((i) => i.id)).toEqual(['m1', 'm2']);
		expect(groups[1].items[0].statusLabel).toBe('Queued');
		expect(groups[1].items[1].statusLabel).toBe('Delivered');
		expect(groups[1].items[1].replyTo).toBe('m1');
		expect(formatRelayTimestamp('2026-12-14T11:58:00Z', now)).toBe('2m ago');
	});

	it('deduplicates messages by id on optimistic upsert', () => {
		const initial: RelayMessage[] = [
			{
				id: 'msg-1',
				from: 'workspace',
				from_name: 'You (Workspace)',
				to: 'a1',
				to_name: 'codex-qa',
				timestamp: '2026-12-14T12:00:00Z',
				preview: 'Run tests',
				status: 'waiting'
			}
		];
		const updated = upsertRelayMessage(initial, { ...initial[0], status: 'delivered' });
		expect(updated).toHaveLength(1);
		expect(updated[0].status).toBe('delivered');

		const appended = upsertRelayMessage(updated, {
			...initial[0],
			id: 'msg-2',
			preview: 'Follow up'
		});
		expect(appended.map((m) => m.id)).toEqual(['msg-1', 'msg-2']);
	});
});

describe('peer helpers, steer validation & WorkspaceApiError hint propagation', () => {
	it('aligns canSteerPeer strictly to tmux typed peers or linked Workspace threads', () => {
		const tmuxPeer: RelayPeerAgent = {
			id: 'a1',
			agent: 'claude',
			name: 'claude-main',
			terminal: 'tmux',
			state: 'working',
			reach: 'typed',
			can_send: true
		};
		const herdrPeer: RelayPeerAgent = {
			id: 'a2',
			agent: 'claude',
			name: 'claude-herdr',
			terminal: 'herdr',
			state: 'idle',
			reach: 'typed',
			can_send: true
		};
		const inboxOnlyPeer: RelayPeerAgent = {
			id: 'a3',
			agent: 'claude',
			name: 'claude-desktop',
			terminal: 'none',
			state: 'idle',
			reach: 'inbox',
			can_send: true
		};
		const threadLinkedPeer: RelayPeerAgent = {
			id: 'a4',
			agent: 'agy',
			name: 'agy-1',
			terminal: 'none',
			state: 'needs_input',
			reach: 'none',
			can_send: true,
			thread_id: 'thr-1'
		};

		expect(peerStateLabel(tmuxPeer.state)).toBe('Working');
		expect(peerStateLabel(threadLinkedPeer.state)).toBe('Needs input');
		expect(peerStateLabel(herdrPeer.state)).toBe('Idle');

		expect(canSteerPeer(tmuxPeer)).toBe(true);
		expect(canSteerPeer(herdrPeer)).toBe(false);
		expect(canSteerPeer(inboxOnlyPeer)).toBe(false);
		expect(canSteerPeer(threadLinkedPeer)).toBe(true);
		expect(agentMarkFor('claude')).toBeDefined();
		expect(agentMarkFor('codex')).toBeDefined();
	});

	it('validates steer drafts and preserves WorkspaceApiError hints', () => {
		expect(validateRelaySendDraft('', 'hi')).toContain('Choose a peer');
		expect(validateRelaySendDraft('a1', '   ')).toContain('Enter a message');
		expect(validateRelaySendDraft('a1', 'x'.repeat(RELAY_TEXT_MAX_BYTES + 1))).toContain(
			`${RELAY_TEXT_MAX_BYTES}`
		);
		expect(validateRelaySendDraft('a1', 'Run the tests')).toBeNull();

		const parsed = parseWorkspaceErrorBody(409, {
			code: 'in_copy_mode',
			error: 'codex-qa is in tmux scrollback (copy-mode)',
			hint: 'Exit scrollback in the agent terminal, then send again.'
		});
		expect(parsed.hint).toBe('Exit scrollback in the agent terminal, then send again.');

		const apiErr = new WorkspaceApiError(409, parsed.message, parsed.code, undefined, {
			hint: parsed.hint
		});
		expect(apiErr.hint).toBe('Exit scrollback in the agent terminal, then send again.');
		expect(formatRelaySendError(apiErr)).toBe(
			'codex-qa is in tmux scrollback (copy-mode) Exit scrollback in the agent terminal, then send again.'
		);

		const capErr = new WorkspaceApiError(
			413,
			'message is 4000 bytes; at most 3840 bytes allowed',
			'payload_too_large',
			undefined,
			{ hint: 'Write longer handoffs to a file in the checkout and send its path.' }
		);
		expect(formatRelaySendError(capErr)).toBe(
			'message is 4000 bytes; at most 3840 bytes allowed Write longer handoffs to a file in the checkout and send its path.'
		);

		expect(formatRelaySendError({ code: 'relay_off' })).toContain('turned off');
		expect(formatRelaySendError({ code: 'at_dialog', message: 'Claude is at a dialog' })).toBe(
			'Claude is at a dialog'
		);
		expect(formatRelaySendError(new Error('network timeout'))).toBe('network timeout');
	});
});
