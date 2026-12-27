import { describe, expect, it } from 'vitest';
import {
	buildTurnSegments,
	getTurnApprovals,
	turnHasApprovalId,
	turnHasPendingApproval,
	turnHasSettledApproval
} from './turnSegments';
import type { PendingApproval, ToolStep, Turn } from './types';

function makeStep(id: string, label: string, kind: ToolStep['kind'] = 'other', extra: Partial<ToolStep> = {}): ToolStep {
	return {
		id,
		kind,
		label,
		status: 'ok',
		...extra
	};
}

function makeApproval(overrides: Partial<PendingApproval> = {}): PendingApproval {
	return {
		id: 'apr-q-1',
		machine: 'kanali',
		thread_id: 'thr-1',
		kind: 'questionnaire',
		reason: 'Choose layout',
		status: 'granted',
		created_at: '2026-12-26T17:00:00Z',
		questions: [
			{
				id: 'q1',
				question: 'How should /download position Repose?',
				options: [{ value: 'both', label: 'Build both' }]
			}
		],
		answers: {
			q1: { selected: ['both'] }
		},
		answer: 'Build both',
		...overrides
	};
}

function makeTurn(overrides: Partial<Turn> = {}): Turn {
	return {
		id: 'turn-1',
		index: 0,
		prompt: 'Promote the desktop app',
		created_at: '2026-12-26T17:00:00Z',
		steps: [],
		assistant_md: '',
		streaming: false,
		edited_files: [],
		context_tokens: 1000,
		output_tokens: 400,
		...overrides
	};
}

describe('buildTurnSegments chronological approval placement', () => {
	it('places explicit approval blocks chronologically between pre-question and post-answer work', () => {
		const ap = makeApproval({ id: 'apr-q-1', status: 'granted' });
		const turn = makeTurn({
			steps: [
				makeStep('s1', 'Archive full showcase UI', 'bash'),
				makeStep('s2', 'Ask question', 'other'),
				makeStep('s3', 'Created download-v1', 'write'),
				makeStep('s4', 'Created download-v2', 'write')
			],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'step', step_id: 's2' },
				{ kind: 'approval', approval_id: 'apr-q-1' },
				{ kind: 'step', step_id: 's3' },
				{ kind: 'step', step_id: 's4' },
				{ kind: 'text', text: 'Done with the live research. Both variants are ready.' }
			],
			assistant_md: 'Done with the live research. Both variants are ready.',
			approval: ap,
			approvals: [ap]
		});

		const segments = buildTurnSegments(turn);
		expect(segments.map((s) => s.kind)).toEqual(['steps', 'approval', 'steps', 'text']);
		if (segments[0].kind === 'steps') {
			expect(segments[0].steps.map((s) => s.id)).toEqual(['s1']);
		}
		if (segments[1].kind === 'approval') {
			expect(segments[1].approval.id).toBe('apr-q-1');
		}
		if (segments[2].kind === 'steps') {
			expect(segments[2].steps.map((s) => s.id)).toEqual(['s3', 's4']);
		}
		if (segments[3].kind === 'text') {
			expect(segments[3].text).toContain('Both variants are ready.');
		}
	});

	it('preserves and interleaves multiple approvals in the same turn', () => {
		const q1 = makeApproval({ id: 'apr-q-1', status: 'granted' });
		const t2 = makeApproval({
			id: 'apr-tool-2',
			kind: 'tool_exec',
			tool_name: 'Bash',
			command: 'npm run build',
			reason: 'Build site',
			status: 'granted'
		});
		const turn = makeTurn({
			steps: [
				makeStep('s1', 'Research', 'read'),
				makeStep('s2', 'Write v1', 'write'),
				makeStep('s3', 'Build site', 'bash')
			],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'approval', approval_id: 'apr-q-1' },
				{ kind: 'step', step_id: 's2' },
				{ kind: 'text', text: 'Drafted v1, running build now.' },
				{ kind: 'approval', approval_id: 'apr-tool-2' },
				{ kind: 'step', step_id: 's3' },
				{ kind: 'text', text: 'Build succeeded.' }
			],
			assistant_md: 'Drafted v1, running build now.\nBuild succeeded.',
			approval: t2,
			approvals: [q1, t2]
		});

		const segments = buildTurnSegments(turn);
		expect(segments.map((s) => s.kind)).toEqual([
			'steps',
			'approval',
			'steps',
			'text',
			'approval',
			'steps',
			'text'
		]);
		expect(getTurnApprovals(turn).map((a) => a.id)).toEqual(['apr-q-1', 'apr-tool-2']);
		expect(turnHasApprovalId(turn, 'apr-q-1')).toBe(true);
		expect(turnHasApprovalId(turn, 'apr-tool-2')).toBe(true);
	});

	it('anchors legacy settled questionnaires right after the Ask question step instead of after the final reply', () => {
		const ap = makeApproval({ id: 'apr-legacy-q', status: 'granted' });
		const turn = makeTurn({
			steps: [
				makeStep('s1', 'Thought', 'think'),
				makeStep('s2', 'Archive full showcase UI for future reuse', 'bash'),
				makeStep('s3', 'Ask question', 'other'),
				makeStep('s4', 'Thought', 'think'),
				makeStep('s5', 'Created +page.server.ts', 'write')
			],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'step', step_id: 's2' },
				{ kind: 'step', step_id: 's3' },
				{ kind: 'step', step_id: 's4' },
				{ kind: 'step', step_id: 's5' },
				{ kind: 'text', text: 'Done with the live research. Three agents are now running.' }
			],
			assistant_md: 'Done with the live research. Three agents are now running.',
			approval: ap
		});

		const segments = buildTurnSegments(turn);
		expect(segments.map((s) => s.kind)).toEqual(['steps', 'approval', 'steps', 'text']);
		if (segments[0].kind === 'steps') {
			expect(segments[0].steps.map((s) => s.id)).toEqual(['s1', 's2']);
		}
		if (segments[2].kind === 'steps') {
			expect(segments[2].steps.map((s) => s.id)).toEqual(['s4', 's5']);
		}
	});

	it('places legacy settled questionnaires before trailing reply when no Ask question step exists', () => {
		const ap = makeApproval({ id: 'apr-legacy-no-step', status: 'granted' });
		const turn = makeTurn({
			steps: [makeStep('s1', 'Inspect repo', 'read')],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'text', text: 'Applied your preference and finished.' }
			],
			assistant_md: 'Applied your preference and finished.',
			approval: ap
		});

		const segments = buildTurnSegments(turn);
		expect(segments.map((s) => s.kind)).toEqual(['steps', 'approval', 'text']);
	});

	it('keeps pending legacy approvals at the bottom while waiting for the user', () => {
		const pending = makeApproval({ id: 'apr-pending', status: 'pending', answers: undefined, answer: undefined });
		const turn = makeTurn({
			streaming: true,
			steps: [
				makeStep('s1', 'Inspect repo', 'read'),
				makeStep('s2', 'Ask question', 'other', { status: 'running' })
			],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'step', step_id: 's2' }
			],
			approval: pending
		});

		const segments = buildTurnSegments(turn);
		expect(segments.map((s) => s.kind)).toEqual(['steps', 'approval']);
		expect(turnHasPendingApproval(turn)).toBe(true);
		expect(turnHasSettledApproval(turn)).toBe(false);
	});

	it('keeps settled connector grants below explanatory prose when no later steps ran in that turn', () => {
		const grant = makeApproval({
			id: 'apr-aws',
			kind: 'connector_grant',
			connector: 'aws',
			scope: 'cloudwatch:read',
			reason: 'Inspect ALB alarms',
			status: 'granted'
		});
		const turn = makeTurn({
			steps: [
				makeStep('s1', 'Read gateway.go', 'read'),
				makeStep('s2', 'Request aws read-only grant (4h)', 'grant')
			],
			assistant_md: 'Before proposing a timeout adjustment, I need temporary aws read-only access.',
			approval: grant
		});

		const segments = buildTurnSegments(turn);
		expect(segments.map((s) => s.kind)).toEqual(['steps', 'text', 'approval']);
	});

	it('invalidates segment cache when approval status settles in place', () => {
		const turn = makeTurn({
			steps: [makeStep('s1', 'Ask question', 'other')],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'approval', approval_id: 'apr-cache' }
			],
			approval: makeApproval({ id: 'apr-cache', status: 'pending' }),
			approvals: [makeApproval({ id: 'apr-cache', status: 'pending' })]
		});

		const before = buildTurnSegments(turn);
		expect(before.map((s) => s.kind)).toEqual(['approval']);
		expect(before[0].kind === 'approval' && before[0].approval.status).toBe('pending');

		const settled = makeApproval({ id: 'apr-cache', status: 'granted', answer: 'Option A' });
		turn.approval = settled;
		turn.approvals = [settled];

		const after = buildTurnSegments(turn);
		expect(after.map((s) => s.kind)).toEqual(['approval']);
		expect(after[0].kind === 'approval' && after[0].approval.status).toBe('granted');
	});

	it('never suppresses non-question tool steps or unmatched Ask question steps', () => {
		const ap = makeApproval({ id: 'apr-q-1', status: 'granted' });
		const withBashMention = makeTurn({
			steps: [
				makeStep('s1', 'Search ask_question in runner.go', 'bash'),
				makeStep('s2', 'AskUserQuestion', 'other')
			],
			blocks: [
				{ kind: 'step', step_id: 's1' },
				{ kind: 'step', step_id: 's2' },
				{ kind: 'approval', approval_id: 'apr-q-1' }
			],
			approval: ap,
			approvals: [ap]
		});
		const segs = buildTurnSegments(withBashMention);
		expect(segs.map((s) => s.kind)).toEqual(['steps', 'approval']);
		if (segs[0].kind === 'steps') {
			expect(segs[0].steps.map((s) => s.id)).toEqual(['s1']);
		}

		const withoutApproval = makeTurn({
			steps: [makeStep('s1', 'Ask question', 'other')],
			blocks: [{ kind: 'step', step_id: 's1' }]
		});
		const unmatched = buildTurnSegments(withoutApproval);
		expect(unmatched.map((s) => s.kind)).toEqual(['steps']);
		if (unmatched[0].kind === 'steps') {
			expect(unmatched[0].steps.map((s) => s.id)).toEqual(['s1']);
		}
	});
});
