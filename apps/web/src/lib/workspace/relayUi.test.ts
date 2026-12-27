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
	applyRelayDeliveryUpdate,
	canSteerPeer,
	extractTurnSubagents,
	delegatedSubagentStep,
	formatRelaySendError,
	formatRelayTimestamp,
	formatSubagentDuration,
	formatSubagentSummaryLabel,
	groupRelayMessages,
	isPeerSendToolStep,
	isPeerSpawnToolStep,
	isPeerWaitToolStep,
	nestedSubagentKeys,
	partitionSubthreads,
	parsePeerSendStep,
	parsePeerWaitStep,
	parseTurnPeerMessage,
	peerReachLabel,
	peerStateLabel,
	RELAY_TEXT_MAX_BYTES,
	railChildThreads,
	threadsWithoutSubagents,
	upsertRelayMessage,
	validateRelaySendDraft
} from './relayUi';
import type { RelayMessage, RelayPeerAgent, ThreadSummary, Turn, ToolStep } from './types';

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

describe('Inline peer disclosures (PeerMessageCard, PeerSendCard & PeerWaitCard helpers)', () => {
	it('parses structured peer_origin turns and strips legacy [from ...] protocol boilerplate', () => {
		const structuredTurn: Turn = {
			...makeTurn([]),
			prompt: 'Run the race suite on fix/retry-backoff.',
			peer_origin: {
				msg_id: 'm-100',
				from_id: 'ws-conductor001',
				from_name: 'conductor',
				from_agent: 'agy',
				from_thread_id: 'thr-gateway-latency',
				from_branch: 'main',
				reply_to: 'm-099'
			}
		};
		const parsedStructured = parseTurnPeerMessage(structuredTurn);
		expect(parsedStructured).not.toBeNull();
		expect(parsedStructured?.isLegacy).toBe(false);
		expect(parsedStructured?.body).toBe('Run the race suite on fix/retry-backoff.');
		expect(parsedStructured?.origin.from_thread_id).toBe('thr-gateway-latency');
		expect(parsedStructured?.origin.reply_to).toBe('m-099');

		const legacyTurn: Turn = {
			...makeTurn([]),
			prompt:
				'[from claude reviewer (a1b2c3d4) · branch feat/auth] [broadcast] [reply_to m-050] Schema frozen for v2.\n\n(broadcast from a1b2c3d4; reply 1-to-1 with agent_send to=a1b2c3d4 reply_to=m-051)'
		};
		const parsedLegacy = parseTurnPeerMessage(legacyTurn);
		expect(parsedLegacy).not.toBeNull();
		expect(parsedLegacy?.isLegacy).toBe(true);
		expect(parsedLegacy?.body).toBe('Schema frozen for v2.');
		expect(parsedLegacy?.origin.from_agent).toBe('claude');
		expect(parsedLegacy?.origin.from_name).toBe('reviewer');
		expect(parsedLegacy?.origin.from_branch).toBe('feat/auth');
		expect(parsedLegacy?.origin.is_broadcast).toBe(true);
		expect(parsedLegacy?.origin.reply_to).toBe('m-050');
		expect(parsedLegacy?.origin.msg_id).toBe('m-051');

		const humanTurn: Turn = { ...makeTurn([]), prompt: 'Fix the failing build.' };
		expect(parseTurnPeerMessage(humanTurn)).toBeNull();
	});

	it('parses outgoing agent_send steps and merges live SSE delivery updates', () => {
		const step = {
			id: 'step-send-1',
			kind: 'other' as const,
			label: 'repose-agents: agent_send',
			detail: JSON.stringify({ to: 'codex-tests', text: 'Run integration tests' }),
			output: JSON.stringify({
				msg_id: 'msg-42',
				to: 'peer-codex',
				to_name: 'codex-tests',
				state: 'queued',
				queue_position: 1
			}),
			status: 'ok' as const
		};
		expect(isPeerSendToolStep(step)).toBe(true);
		expect(isPeerSendToolStep({ id: 's2', kind: 'bash', label: 'agent_send', status: 'ok' })).toBe(
			false
		);

		const peers: RelayPeerAgent[] = [
			{
				id: 'peer-codex',
				agent: 'codex',
				name: 'codex-tests',
				branch: 'fix/retry-backoff',
				terminal: 'workspace',
				state: 'working',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-retry-tests'
			}
		];
		const liveMessages: RelayMessage[] = [
			{
				id: 'msg-42',
				from: 'ws-conductor',
				from_name: 'conductor',
				to: 'peer-codex',
				to_name: 'codex-tests',
				timestamp: '2026-12-15T12:00:00Z',
				preview: 'Run integration tests',
				body: 'Run integration tests',
				status: 'woke'
			}
		];

		const parsed = parsePeerSendStep(step, liveMessages, peers);
		expect(parsed).not.toBeNull();
		expect(parsed?.targetName).toBe('codex-tests');
		expect(parsed?.targetThreadId).toBe('thr-retry-tests');
		expect(parsed?.targetBranch).toBe('fix/retry-backoff');
		expect(parsed?.status).toBe('woke');
		expect(parsed?.statusLabel).toBe('Woke');
		expect(peerReachLabel(peers[0].reach, peers[0].terminal)).toBe('Workspace');
		expect(canSteerPeer(peers[0])).toBe(true);

		const bcastStep = {
			id: 'step-bcast-1',
			kind: 'other' as const,
			label: 'repose-agents: agent_send',
			detail: JSON.stringify({ to: '@all', text: 'Schema frozen' }),
			output: JSON.stringify({
				msg_id: 'bcast-1',
				to: '@all',
				broadcast: true,
				recipients: [
					{ to: 'p1', to_name: 'ui-builder', state: 'delivered' },
					{ to: 'p2', to_name: 'codex-tests', state: 'queued' }
				]
			}),
			status: 'ok' as const
		};
		const parsedBcast = parsePeerSendStep(bcastStep, [], peers);
		expect(parsedBcast?.isBroadcast).toBe(true);
		expect(parsedBcast?.toAll).toBe(true);
		expect(parsedBcast?.recipients).toHaveLength(2);
	});

	it('applies live delivery updates cleanly across broadcast recipients', () => {
		const msgs: RelayMessage[] = [
			{
				id: 'm1',
				from: 'p-a',
				from_name: 'conductor',
				to: 'p-b',
				to_name: 'codex-tests',
				timestamp: '2026-12-15T12:00:00Z',
				preview: 'Run tests',
				body: 'Run tests',
				status: 'queued'
			},
			{
				id: 'm2',
				from: 'p-b',
				from_name: 'codex-tests',
				to: 'p-a',
				to_name: 'conductor',
				timestamp: '2026-12-15T12:01:00Z',
				preview: 'All green',
				body: 'All green',
				reply_to: 'm1',
				status: 'delivered'
			},
			{
				id: 'b1',
				broadcast_id: 'b1',
				is_broadcast: true,
				to_all: true,
				from: 'p-a',
				from_name: 'conductor',
				to: '@all',
				to_name: 'All peers (2)',
				recipients: [
					{ id: 'p-b', name: 'codex-tests', status: 'queued' },
					{ id: 'p-c', name: 'claude-ops', status: 'queued' }
				],
				timestamp: '2026-12-15T12:02:00Z',
				preview: 'Freeze schema',
				status: 'queued'
			}
		];

		// Updating one broadcast recipient while another stays queued keeps top-level status queued (P1-5).
		const partial = applyRelayDeliveryUpdate(msgs, {
			id: 'b1',
			recipient_id: 'p-b',
			status: 'delivered'
		});
		expect(partial[2].status).toBe('queued');
		expect(partial[2].recipients?.[0].status).toBe('delivered');
		expect(partial[2].recipients?.[1].status).toBe('queued');

		const updated = applyRelayDeliveryUpdate(partial, {
			id: 'b1',
			recipient_id: 'p-c',
			status: 'woke'
		});
		expect(updated[2].status).toBe('delivered');
		expect(updated[2].recipients?.[1].status).toBe('woke');
	});

	it('parses agent_wait message replies and turn_ended events while leaving timeouts and non-other tools in work log', () => {
		const peers: RelayPeerAgent[] = [
			{
				id: 'ws-auth01',
				agent: 'claude',
				name: 'auth-builder',
				branch: 'fix/oauth-refresh',
				terminal: 'workspace',
				state: 'idle',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-auth-builder'
			}
		];

		expect(
			isPeerWaitToolStep({ id: 'w-fp', kind: 'read', label: 'Read agent_wait.go', status: 'ok' })
		).toBe(false);
		expect(
			isPeerWaitToolStep({
				id: 'w-1',
				kind: 'other',
				label: 'repose-agents: agent wait',
				status: 'ok'
			})
		).toBe(true);

		const replyStep = {
			id: 'step-wait-reply',
			kind: 'other' as const,
			label: 'repose-agents: agent_wait',
			detail: JSON.stringify({ from: 'auth-builder', timeout_s: 30 }),
			output: JSON.stringify({
				kind: 'message',
				from: 'ws-auth01',
				from_name: 'auth-builder',
				msg_id: 'msg-202',
				reply_to: 'msg-201',
				text: 'Token refresh race fixed and all 28 auth tests pass.'
			}),
			status: 'ok' as const,
			duration_ms: 4120
		};
		const parsedReply = parsePeerWaitStep(replyStep, [], peers);
		expect(parsedReply).not.toBeNull();
		expect(parsedReply?.kind).toBe('message');
		expect(parsedReply?.fromName).toBe('auth-builder');
		expect(parsedReply?.fromThreadId).toBe('thr-auth-builder');
		expect(parsedReply?.fromBranch).toBe('fix/oauth-refresh');
		expect(parsedReply?.replyTo).toBe('msg-201');
		expect(parsedReply?.body).toBe('Token refresh race fixed and all 28 auth tests pass.');

		const turnEndedStep = {
			id: 'step-wait-ended',
			kind: 'other' as const,
			label: 'repose-agents: agent_wait',
			output: JSON.stringify({
				kind: 'turn_ended',
				from: 'ws-auth01',
				from_name: 'auth-builder',
				summary: 'Finished auth refresh patch.'
			}),
			status: 'ok' as const
		};
		const parsedEnded = parsePeerWaitStep(turnEndedStep, [], peers);
		expect(parsedEnded).not.toBeNull();
		expect(parsedEnded?.kind).toBe('turn_ended');
		expect(parsedEnded?.fromName).toBe('auth-builder');
		expect(parsedEnded?.fromThreadId).toBe('thr-auth-builder');
		expect(parsedEnded?.body).toBe('Finished auth refresh patch.');

		const timeoutStep = {
			id: 'step-wait-timeout',
			kind: 'other' as const,
			label: 'repose-agents: agent_wait',
			output: JSON.stringify({ kind: 'timeout', hint: 'no unread messages' }),
			status: 'ok' as const
		};
		expect(parsePeerWaitStep(timeoutStep, [], peers)).toBeNull();

		const runningWaitStep = {
			id: 'step-wait-running',
			kind: 'other' as const,
			label: 'repose-agents: agent_wait',
			output: JSON.stringify({ kind: 'message', from_name: 'auth-builder', text: 'partial' }),
			status: 'running' as const
		};
		expect(parsePeerWaitStep(runningWaitStep, [], peers)).toBeNull();
	});

	it('parses delegate_task steps into inline delegation disclosures without false positives', () => {
		expect(
			isPeerSpawnToolStep({ id: 'fp-1', kind: 'read', label: 'Read spawn.go', status: 'ok' })
		).toBe(false);
		expect(
			isPeerSpawnToolStep({
				id: 'fp-2',
				kind: 'bash',
				label: 'delegate_task',
				status: 'ok'
			})
		).toBe(false);

		const step = {
			id: 'step-delegate-1',
			kind: 'other' as const,
			label: 'repose-agents: delegate_task',
			detail: JSON.stringify({
				agent: 'codex',
				title: 'Fix auth race',
				role: 'builder',
				prompt: 'Investigate refresh race and add tests.',
				new_worktree: true,
				branch: 'feat/fix-auth-race'
			}),
			output: JSON.stringify({
				thread_id: 'thr-spawn-1',
				parent_thread_id: 'thr-lead',
				subagent: true,
				role: 'builder',
				peer_id: 'ws-spawn-1',
				name: 'fix-auth-race',
				title: 'Fix auth race',
				agent: 'codex',
				branch: 'feat/fix-auth-race',
				status: 'working',
				subscribed: true
			}),
			status: 'ok' as const,
			duration_ms: 420
		};

		expect(isPeerSpawnToolStep(step)).toBe(true);
		const parsed = parsePeerSendStep(step, [], []);
		expect(parsed).not.toBeNull();
		expect(parsed?.isSpawn).toBe(true);
		expect(parsed?.targetName).toBe('Fix auth race');
		expect(parsed?.targetThreadId).toBe('thr-spawn-1');
		expect(parsed?.targetAgent).toBe('codex');
		expect(parsed?.targetBranch).toBe('feat/fix-auth-race');
		expect(parsed?.statusLabel).toBe('feat/fix-auth-race');
		expect(parsed?.body).toBe('Investigate refresh race and add tests.');
	});

	describe('delegated subagents (I-2655)', () => {
		const make = (id: string, over: Partial<ThreadSummary> = {}): ThreadSummary => ({
			id,
			title: id,
			machine: 'alpha',
			agent: 'codex',
			model: 'gpt-5',
			worktree: '/home/dev/repo',
			branch: 'main',
			access_mode: 'full',
			status: 'idle',
			bucket: 'ready',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 0,
			output_tokens: 0,
			created_at: '2026-12-22T00:00:00Z',
			updated_at: '2026-12-22T00:01:00Z',
			...over
		});
		const child = (id: string, over: Partial<ThreadSummary> = {}) =>
			make(id, { parent_thread_id: 'parent', is_subagent: true, ...over });
		const working = { status: 'working', bucket: 'active' } as const;
		const keyOf = (machine: string, id: string) => `${machine}:${id}`;
		const ids = (list: ThreadSummary[] | undefined) => (list ?? []).map((t) => t.id);

		it('keeps every open subagent (working, waiting, failed, finished) under its parent until settled', () => {
			const threads = [
				make('parent'),
				child('late', { ...working, created_at: '2026-12-22T00:05:00Z' }),
				child('asks', { status: 'needs_you', bucket: 'needs_you', created_at: '2026-12-22T00:01:00Z' }),
				child('done', { status: 'idle', bucket: 'ready', created_at: '2026-12-22T00:02:00Z' }),
				child('failed', { status: 'error', bucket: 'ready', created_at: '2026-12-22T00:03:00Z' }),
				child('settled', { settled: true, bucket: 'settled', created_at: '2026-12-22T00:04:00Z' })
			];
			expect(ids(railChildThreads(threads, keyOf, 'alpha:parent')['alpha:parent'])).toEqual([
				'asks',
				'done',
				'failed',
				'late'
			]);
			// A settled subagent shows while open in the main canvas or split pane.
			expect(ids(railChildThreads(threads, keyOf, 'alpha:settled')['alpha:parent'])).toEqual([
				'asks',
				'done',
				'failed',
				'settled',
				'late'
			]);
			expect(
				ids(railChildThreads(threads, keyOf, 'alpha:parent', 'alpha:settled')['alpha:parent'])
			).toEqual(['asks', 'done', 'failed', 'settled', 'late']);
		});

		it('flattens depth-2 nested subagents under their root parent and never hides orphans or open children of settled parents', () => {
			const threads = [
				make('parent'),
				child('sub-1', { created_at: '2026-12-22T00:01:00Z' }),
				make('grandchild', {
					parent_thread_id: 'sub-1',
					is_subagent: true,
					created_at: '2026-12-22T00:02:00Z'
				}),
				make('orphan', { parent_thread_id: 'missing-parent', is_subagent: true }),
				make('settled-parent', { settled: true, bucket: 'settled' }),
				make('open-child-of-settled', {
					parent_thread_id: 'settled-parent',
					is_subagent: true,
					status: 'idle'
				})
			];

			expect(ids(railChildThreads(threads, keyOf, 'alpha:parent')['alpha:parent'])).toEqual([
				'sub-1',
				'grandchild'
			]);

			const nested = nestedSubagentKeys(threads, keyOf);
			expect(nested.has('alpha:sub-1')).toBe(true);
			expect(nested.has('alpha:grandchild')).toBe(true);
			expect(nested.has('alpha:orphan')).toBe(false);
			expect(nested.has('alpha:open-child-of-settled')).toBe(false);

			const flat = threadsWithoutSubagents(threads);
			expect(flat.map((t) => t.id)).toContain('orphan');
			expect(flat.map((t) => t.id)).toContain('open-child-of-settled');
			expect(flat.map((t) => t.id)).not.toContain('sub-1');
			expect(flat.map((t) => t.id)).not.toContain('grandchild');
		});

		it('keeps them out of a flat list, where an idle parent reads as working', () => {
			const list = threadsWithoutSubagents([
				make('parent'),
				make('other'),
				child('a', working),
				child('b')
			]);
			expect(list.map((t) => [t.id, t.status])).toEqual([
				['parent', 'working'],
				['other', 'idle']
			]);
		});

		it('turns a delegate_task call into a subagent step, except for a top-level thread', () => {
			const call = (output: object | undefined, input: object = {}): ToolStep => ({
				id: 's1',
				kind: 'other',
				label: 'repose-agents: Delegate task',
				status: 'ok',
				detail: JSON.stringify(input),
				output: output && JSON.stringify(output)
			});
			expect(
				delegatedSubagentStep(
					call({ thread_id: 'thr-1', subagent: true, title: 'Review', agent: 'agy' })
				)
			).toMatchObject({
				kind: 'subagent',
				label: 'Review',
				thread_id: 'thr-1',
				subagent_role: 'Antigravity'
			});
			expect(delegatedSubagentStep(call({ thread_id: 'thr-2', title: 'Own thread' }))).toBeUndefined();
			expect(delegatedSubagentStep(call(undefined, { top_level: true }))).toBeUndefined();
			expect(
				delegatedSubagentStep({ ...call(undefined), status: 'error', output: 'limit reached' })
			).toMatchObject({ kind: 'subagent', subagent_status: 'error', error_msg: 'limit reached' });
		});

		it('hides completed subagents while inactive, shows one quiet trigger on active parents, and reveals in place until click away', () => {
			const isLive = (t: ThreadSummary) => t.status === 'working' || t.status === 'error';

			const doneA = child('done-a', { created_at: '2026-12-27T11:40:00Z' });
			const doneB = child('done-b', { created_at: '2026-12-27T11:45:00Z' });
			const workingSub = child('work-1', { ...working, created_at: '2026-12-27T11:52:00Z' });

			// Inactive parent with only completed subagents: hidden completely.
			const inactiveAllDone = partitionSubthreads([doneA, doneB], {
				isParentEngaged: false,
				isLive
			});
			expect(inactiveAllDone.collapsed).toBe(true);
			expect(inactiveAllDone.showTray).toBe(false);
			expect(ids(inactiveAllDone.visible)).toEqual([]);
			expect(ids(inactiveAllDone.folded)).toEqual(['done-a', 'done-b']);

			// Inactive parent with mixed live + done: live stays visible, done folds into "2 done".
			const inactiveMixed = partitionSubthreads([doneA, doneB, workingSub], {
				isParentEngaged: false,
				isLive
			});
			expect(inactiveMixed.collapsed).toBe(false);
			expect(inactiveMixed.showTray).toBe(true);
			expect(ids(inactiveMixed.visible)).toEqual(['work-1']);
			expect(ids(inactiveMixed.folded)).toEqual(['done-a', 'done-b']);
			expect(inactiveMixed.foldLabel).toBe('2 done');

			// Active parent with a single completed subagent shows it directly.
			const activeSingle = partitionSubthreads([doneA], {
				isParentEngaged: true,
				isLive
			});
			expect(ids(activeSingle.visible)).toEqual(['done-a']);
			expect(activeSingle.folded).toEqual([]);

			// Active parent with multiple completed subagents shows one quiet "2 done" trigger (no big jump on click).
			const activeMulti = partitionSubthreads([doneA, doneB], {
				isParentEngaged: true,
				isLive
			});
			expect(activeMulti.showTray).toBe(true);
			expect(ids(activeMulti.visible)).toEqual([]);
			expect(ids(activeMulti.folded)).toEqual(['done-a', 'done-b']);
			expect(activeMulti.foldLabel).toBe('2 done');

			// Triggering "2 done" appends completed rows in place below live rows so rows above do not jump.
			const activeRevealed = partitionSubthreads([doneA, doneB, workingSub], {
				isParentEngaged: true,
				isLive,
				foldedRevealed: true
			});
			expect(ids(activeRevealed.visible)).toEqual(['work-1', 'done-a', 'done-b']);
			expect(activeRevealed.folded).toEqual([]);

			// Search always reveals every matching subagent regardless of collapsed state.
			const searchResult = partitionSubthreads([doneA, doneB], {
				isParentEngaged: false,
				isLive,
				manualState: 'collapsed',
				searchActive: true
			});
			expect(searchResult.collapsed).toBe(false);
			expect(ids(searchResult.visible)).toEqual(['done-a', 'done-b']);
		});
	});
});
